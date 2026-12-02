package store

import (
	"context"
	"regexp"
	"strings"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/apperr"
)

var gstinPattern = regexp.MustCompile(`^[0-9]{2}[A-Z0-9]{10}[0-9A-Z]Z[0-9A-Z]$`)

// ValidGSTIN checks the 15-character GSTIN shape (state code + PAN + entity + Z + check).
func ValidGSTIN(v string) bool {
	return gstinPattern.MatchString(strings.ToUpper(strings.TrimSpace(v)))
}

var validTaxRates = map[float64]bool{0: true, 0.25: true, 3: true, 5: true, 12: true, 18: true, 28: true}

// SchemeFreeUnits applies a buy-X-get-Y scheme in whole blocks: with 10+1,
// 11 units carry 1 free, 22 carry 2, 15 carry 1.
func SchemeFreeUnits(buy, free, quantity int64) int64 {
	if buy <= 0 || free <= 0 || quantity <= 0 {
		return 0
	}
	return quantity / (buy + free) * free
}

// GSTSplit extracts tax from a GST-inclusive net amount (paise). Intra-state
// tax is split CGST/SGST with any odd paisa on CGST; inter-state is IGST.
func GSTSplit(net int64, rate float64, interState bool) (taxable, cgst, sgst, igst int64) {
	r := int64(rate*100 + 0.5) // basis points
	if r <= 0 || net <= 0 {
		return net, 0, 0, 0
	}
	taxable = (net*10000*2 + (10000 + r)) / (2 * (10000 + r))
	tax := net - taxable
	if interState {
		return taxable, 0, 0, tax
	}
	sgst = tax / 2
	return taxable, tax - sgst, sgst, 0
}

// interState compares GSTIN state codes when both exist, otherwise state names.
// Unknown customer state is treated as intra-state (local sale).
func interState(business BusinessProfileInput, c Customer) (bool, string) {
	bs, cs := strings.ToUpper(strings.TrimSpace(business.GSTIN)), strings.ToUpper(strings.TrimSpace(c.GSTIN))
	place := strings.TrimSpace(c.State)
	if len(cs) >= 2 && place == "" {
		place = cs[:2]
	}
	if len(bs) >= 2 && len(cs) >= 2 {
		return bs[:2] != cs[:2], place
	}
	if place == "" {
		return false, business.Address.State
	}
	return !strings.EqualFold(place, strings.TrimSpace(business.Address.State)), place
}

func (s *Store) checkCustomerTerms(sc mongo.SessionContext, t *CustomerTerms) error {
	t.GSTIN, t.State = strings.ToUpper(strings.TrimSpace(t.GSTIN)), strings.TrimSpace(t.State)
	if t.GSTIN != "" && !ValidGSTIN(t.GSTIN) {
		return apperr.Validation("gstin must be a valid 15-character GSTIN")
	}
	if len(t.State) > 100 {
		return apperr.Validation("state must be at most 100 bytes")
	}
	if err := validMoney(t.CreditLimit, true); err != nil {
		return apperr.Validation("creditLimit must be zero or positive")
	}
	if t.CreditDays < 0 || t.CreditDays > 365 {
		return apperr.Validation("creditDays must be between 0 and 365")
	}
	if t.PriceListID != "" {
		var pl PriceList
		if err := s.find(sc, "priceLists", "priceListId", t.PriceListID, &pl); err != nil {
			return err
		}
		if !pl.IsActive {
			return apperr.Validation("Price list is archived")
		}
	}
	t.CreditLimit = RoundMoney(t.CreditLimit)
	return nil
}

// UpdateCustomer edits contact details, GST identity, credit terms and price list.
func (s *Store) UpdateCustomer(ctx context.Context, a Actor, id string, in CustomerInput) (Customer, error) {
	var out Customer
	if err := validName(in.Name); err != nil {
		return out, err
	}
	if len(in.Phone) > 30 {
		return out, apperr.Validation("phone must be at most 30 bytes")
	}
	if err := validText(in.Address); err != nil {
		return out, err
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, _ Actor) error {
		if err := s.lockCustomerLedger(sc, id, &out); err != nil {
			return err
		}
		if err := s.checkCustomerTerms(sc, &in.CustomerTerms); err != nil {
			return err
		}
		out.Name, out.Phone, out.Address, out.CustomerTerms = strings.TrimSpace(in.Name), in.Phone, in.Address, in.CustomerTerms
		return s.update(sc, "customers", "customerId", id, bson.M{"name": out.Name, "phone": out.Phone, "address": out.Address, "gstin": out.GSTIN, "state": out.State, "creditLimit": out.CreditLimit, "creditDays": out.CreditDays, "priceListId": out.PriceListID})
	})
	return out, err
}

func validateVariantSettings(in VariantSettings) error {
	if len(in.HSN) > 8 || (in.HSN != "" && !regexp.MustCompile(`^[0-9]{4,8}$`).MatchString(in.HSN)) {
		return apperr.Validation("hsn must be 4 to 8 digits")
	}
	if !validTaxRates[in.TaxRate] {
		return apperr.Validation("taxRate must be one of 0, 0.25, 3, 5, 12, 18 or 28")
	}
	if in.ReorderLevel < 0 || in.ReorderLevel > 1000000 || in.ReorderQuantity < 0 || in.ReorderQuantity > 1000000 {
		return apperr.Validation("reorderLevel and reorderQuantity must be between 0 and 1,000,000")
	}
	if in.SchemeBuy < 0 || in.SchemeFree < 0 || in.SchemeBuy > 10000 || in.SchemeFree > 10000 || (in.SchemeBuy == 0) != (in.SchemeFree == 0) {
		return apperr.Validation("A scheme needs both schemeBuy and schemeFree (for example 10 and 1), or neither")
	}
	return nil
}

// SetVariantSettings updates GST, reorder and scheme settings of one variant.
func (s *Store) SetVariantSettings(ctx context.Context, a Actor, id string, in VariantSettings) (Variant, error) {
	var out Variant
	in.HSN = strings.TrimSpace(in.HSN)
	if err := validateVariantSettings(in); err != nil {
		return out, err
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, _ Actor) error {
		if err := s.lock(sc, "variants", "variantId", id, &out); err != nil {
			return err
		}
		if in.PreferredSupplierID != "" {
			var sup Supplier
			if err := s.find(sc, "suppliers", "supplierId", in.PreferredSupplierID, &sup); err != nil {
				return err
			}
		}
		out.VariantSettings = in
		return s.update(sc, "variants", "variantId", id, bson.M{"hsn": in.HSN, "taxRate": in.TaxRate, "reorderLevel": in.ReorderLevel, "reorderQuantity": in.ReorderQuantity, "preferredSupplierId": in.PreferredSupplierID, "schemeBuy": in.SchemeBuy, "schemeFree": in.SchemeFree})
	})
	return out, err
}

// PriceList holds special selling prices for the customers assigned to it.
type PriceList struct {
	Base        `bson:",inline"`
	PriceListID string           `json:"priceListId" bson:"priceListId"`
	Name        string           `json:"name" bson:"name"`
	Prices      []PriceListPrice `json:"prices" bson:"prices"`
}
type PriceListPrice struct {
	VariantID string  `json:"variantId" bson:"variantId"`
	Price     float64 `json:"price" bson:"price"`
}
type PriceListInput struct {
	Name   string           `json:"name"`
	Prices []PriceListPrice `json:"prices"`
}

func (s *Store) SavePriceList(ctx context.Context, a Actor, id string, in PriceListInput) (PriceList, error) {
	var out PriceList
	if err := validName(in.Name); err != nil {
		return out, err
	}
	if len(in.Prices) > 2000 {
		return out, apperr.Validation("A price list can hold at most 2,000 prices")
	}
	seen := map[string]bool{}
	for i, p := range in.Prices {
		if p.VariantID == "" || seen[p.VariantID] {
			return out, apperr.Validation("Each price needs a unique variantId")
		}
		seen[p.VariantID] = true
		if err := validMoney(p.Price, false); err != nil {
			return out, err
		}
		in.Prices[i].Price = RoundMoney(p.Price)
	}
	if in.Prices == nil {
		in.Prices = []PriceListPrice{}
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, _ Actor) error {
		for _, p := range in.Prices {
			var v Variant
			if err := s.find(sc, "variants", "variantId", p.VariantID, &v); err != nil {
				return err
			}
		}
		if id == "" {
			nid, err := s.next(sc, "priceList", "PRL-")
			if err != nil {
				return err
			}
			out = PriceList{Base: s.base(), PriceListID: nid, Name: strings.TrimSpace(in.Name), Prices: in.Prices}
			return insert(sc, s.col("priceLists"), out)
		}
		if err := s.lock(sc, "priceLists", "priceListId", id, &out); err != nil {
			return err
		}
		out.Name, out.Prices = strings.TrimSpace(in.Name), in.Prices
		return s.update(sc, "priceLists", "priceListId", id, bson.M{"name": out.Name, "prices": out.Prices})
	})
	return out, err
}

// customerPrices returns the customer's price-list prices by variant.
func (s *Store) customerPrices(ctx context.Context, c Customer) (map[string]float64, error) {
	out := map[string]float64{}
	if c.PriceListID == "" {
		return out, nil
	}
	var pl PriceList
	if err := s.find(ctx, "priceLists", "priceListId", c.PriceListID, &pl); err != nil {
		if apperr.Public(err).Code == "NOT_FOUND" {
			return out, nil
		}
		return nil, err
	}
	if !pl.IsActive {
		return out, nil
	}
	for _, p := range pl.Prices {
		out[p.VariantID] = p.Price
	}
	return out, nil
}

// lineCharge prices delivered/collected units: customer price-list price or
// the variant price, with scheme units free. Returns unit price, free units
// and the charged amount in paise.
func lineCharge(v Variant, prices map[string]float64, quantity int64) (float64, int64, int64) {
	price := v.Price
	if p, ok := prices[v.VariantID]; ok {
		price = p
	}
	free := SchemeFreeUnits(v.SchemeBuy, v.SchemeFree, quantity)
	return price, free, cents(price) * (quantity - free)
}

// customerOwes is invoiced minus paid (negative means advance credit).
func (s *Store) customerOwes(sc mongo.SessionContext, customerID string) (int64, error) {
	state, err := s.ledgerState(sc, customerID)
	if err != nil {
		return 0, err
	}
	var owed int64
	for _, i := range state.Invoices {
		if i.Status == "issued" {
			owed += cents(i.Total)
		}
	}
	for _, p := range state.Payments {
		owed -= cents(p.Amount)
	}
	return owed, nil
}

// applyInvoiceGST fills the tax breakup on net (post-discount) GST-inclusive lines.
func applyInvoiceGST(inv *Invoice, lines []InvoiceLine, variants map[string]Variant, business BusinessProfileInput, c Customer) {
	if strings.TrimSpace(business.GSTIN) == "" {
		return
	}
	inter, place := interState(business, c)
	g := &InvoiceGST{BusinessGSTIN: strings.ToUpper(business.GSTIN), CustomerGSTIN: c.GSTIN, PlaceOfSupply: place, InterState: inter}
	var taxable, cg, sg, ig int64
	for i := range lines {
		v := variants[lines[i].VariantID]
		t, c1, s1, i1 := GSTSplit(cents(lines[i].Amount), v.TaxRate, inter)
		lines[i].GSTLine = GSTLine{HSN: v.HSN, TaxRate: v.TaxRate, TaxableValue: money(t), CGST: money(c1), SGST: money(s1), IGST: money(i1)}
		taxable, cg, sg, ig = taxable+t, cg+c1, sg+s1, ig+i1
	}
	g.TaxableTotal, g.CGST, g.SGST, g.IGST, g.TaxTotal = money(taxable), money(cg), money(sg), money(ig), money(cg+sg+ig)
	inv.GST = g
}
