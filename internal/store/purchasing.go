package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/apperr"
	"harbor/internal/database"
)

// Stock types recorded on every purchase/stock entry.
const (
	StockProduction   = "production"
	StockDistribution = "distribution"
)

// Purchase order statuses.
const (
	POOrdered           = "ordered"
	POPartiallyReceived = "partiallyReceived"
	POReceived          = "received"
	POCancelled         = "cancelled"
	POClosed            = "closed"
)

type Supplier struct {
	Base       `bson:",inline"`
	SupplierID string `json:"supplierId" bson:"supplierId"`
	Name       string `json:"name" bson:"name"`
	Phone      string `json:"phone" bson:"phone"`
	Email      string `json:"email" bson:"email"`
	Address    string `json:"address" bson:"address"`
	TaxID      string `json:"taxId" bson:"taxId"`
	// CreditDays after a delivery before the supplier bill is due.
	CreditDays int `json:"creditDays" bson:"creditDays"`
}
type SupplierInput struct {
	Name       string `json:"name"`
	Phone      string `json:"phone"`
	Email      string `json:"email"`
	Address    string `json:"address"`
	TaxID      string `json:"taxId"`
	CreditDays int    `json:"creditDays"`
}

// PurchaseLine keeps the purchase price per unit (unitCost), the line purchase
// amount, and the MRP / selling price that become the variant's prices when
// the goods are received.
type PurchaseLine struct {
	VariantID        string  `json:"variantId" bson:"variantId"`
	Name             string  `json:"name" bson:"name"`
	Quantity         int64   `json:"quantity" bson:"quantity"`
	ReceivedQuantity int64   `json:"receivedQuantity" bson:"receivedQuantity"`
	UnitCost         float64 `json:"unitCost" bson:"unitCost"`
	Amount           float64 `json:"amount" bson:"amount"`
	MRP              float64 `json:"mrp" bson:"mrp"`
	SellingPrice     float64 `json:"sellingPrice" bson:"sellingPrice"`
}
type PurchaseReceipt struct {
	ReceiptID  string    `json:"receiptId" bson:"receiptId"`
	LocationID string    `json:"locationId" bson:"locationId"`
	Items      []Item    `json:"items" bson:"items"`
	Amount     float64   `json:"amount" bson:"amount"`
	Note       string    `json:"note" bson:"note"`
	ReceivedBy string    `json:"receivedBy" bson:"receivedBy"`
	ReceivedAt time.Time `json:"receivedAt" bson:"receivedAt"`
}
type PurchaseOrder struct {
	Base            `bson:",inline"`
	PurchaseOrderID string            `json:"purchaseOrderId" bson:"purchaseOrderId"`
	PONo            string            `json:"poNo" bson:"poNo"`
	StockType       string            `json:"stockType" bson:"stockType"`
	SupplierID      string            `json:"supplierId,omitempty" bson:"supplierId"`
	SupplierName    string            `json:"supplierName,omitempty" bson:"supplierName"`
	LocationID      string            `json:"locationId,omitempty" bson:"locationId"`
	ExpectedDate    string            `json:"expectedDate,omitempty" bson:"expectedDate"`
	Notes           string            `json:"notes" bson:"notes"`
	Lines           []PurchaseLine    `json:"lines" bson:"lines"`
	Total           float64           `json:"total" bson:"total"`
	ReceivedAmount  float64           `json:"receivedAmount" bson:"receivedAmount"`
	Status          string            `json:"status" bson:"status"`
	Receipts        []PurchaseReceipt `json:"receipts" bson:"receipts"`
	CancelReason    string            `json:"cancelReason,omitempty" bson:"cancelReason,omitempty"`
	CreatedBy       string            `json:"createdBy" bson:"createdBy"`
}

type PurchaseLineInput struct {
	VariantID    string  `json:"variantId"`
	Quantity     int64   `json:"quantity"`
	UnitCost     float64 `json:"unitCost"`
	MRP          float64 `json:"mrp"`
	SellingPrice float64 `json:"sellingPrice"`
	// Optional batch details used when the line is received with receiveNow.
	BatchNo    string `json:"batchNo,omitempty"`
	ExpiryDate string `json:"expiryDate,omitempty"`
}
type PurchaseOrderInput struct {
	StockType    string              `json:"stockType"`
	SupplierID   string              `json:"supplierId"`
	LocationID   string              `json:"locationId"`
	ExpectedDate string              `json:"expectedDate"`
	Notes        string              `json:"notes"`
	Lines        []PurchaseLineInput `json:"lines"`
	// ReceiveNow creates the entry and moves every line into LocationID at once.
	// Use it for in-house production output or a counter purchase.
	ReceiveNow bool `json:"receiveNow"`
}
type PurchaseReceiveInput struct {
	LocationID string `json:"locationId"`
	// Items to receive now. Empty means every remaining quantity.
	Items []Item `json:"items"`
	Note  string `json:"note"`
	// Optional batch number / expiry per received variant.
	Batches []BatchInput `json:"batches,omitempty"`
}
type PurchaseCancelInput struct {
	Reason string `json:"reason"`
}

func PurchaseNumber(t time.Time, sequence int64) (string, error) {
	if sequence < 1 || sequence > 99999 {
		return "", apperr.Conflict("PURCHASE_SERIES_EXHAUSTED", "Financial year purchase order series is exhausted")
	}
	return fmt.Sprintf("PO/%s/%05d", FinancialYear(t), sequence), nil
}

// WeightedAverageCost blends existing stock at its current cost with newly
// received units at their purchase price. Stock that predates cost tracking
// (current cost zero) is valued at the new purchase price.
func WeightedAverageCost(onHand int64, current float64, quantity int64, unitCost float64) float64 {
	if quantity <= 0 {
		return RoundMoney(current)
	}
	if onHand <= 0 || cents(current) <= 0 {
		return RoundMoney(unitCost)
	}
	total := onHand*cents(current) + quantity*cents(unitCost)
	units := onHand + quantity
	return money((total + units/2) / units)
}

func validatePurchaseInput(in PurchaseOrderInput) error {
	if in.StockType != StockProduction && in.StockType != StockDistribution {
		return apperr.Validation("stockType must be production or distribution")
	}
	if in.StockType == StockDistribution && strings.TrimSpace(in.SupplierID) == "" {
		return apperr.Validation("supplierId is required for distribution purchases")
	}
	if in.ReceiveNow && strings.TrimSpace(in.LocationID) == "" {
		return apperr.Validation("locationId is required to receive stock now")
	}
	if in.ExpectedDate != "" {
		if _, err := time.Parse("2006-01-02", in.ExpectedDate); err != nil {
			return apperr.Validation("expectedDate must be a valid YYYY-MM-DD date")
		}
	}
	if err := validText(in.Notes); err != nil {
		return err
	}
	if len(in.Lines) == 0 || len(in.Lines) > 200 {
		return apperr.Validation("Provide between 1 and 200 lines")
	}
	seen := map[string]bool{}
	var total int64
	for _, l := range in.Lines {
		if l.VariantID == "" || l.Quantity < 1 || l.Quantity > 1000000 {
			return apperr.Validation("Each line needs a variantId and quantity between 1 and 1,000,000")
		}
		if seen[l.VariantID] {
			return apperr.Validation("Duplicate variantId in lines")
		}
		seen[l.VariantID] = true
		if err := validMoney(l.UnitCost, true); err != nil {
			return apperr.Validation("unitCost must be zero or positive and at most 1,000,000,000")
		}
		if err := validMoney(l.MRP, true); err != nil {
			return apperr.Validation("mrp must be zero or positive and at most 1,000,000,000")
		}
		if err := validMoney(l.SellingPrice, true); err != nil {
			return apperr.Validation("sellingPrice must be zero or positive and at most 1,000,000,000")
		}
		if cents(l.MRP) > 0 && cents(l.SellingPrice) > cents(l.MRP) {
			return apperr.Validation("sellingPrice cannot be more than mrp")
		}
		total += cents(l.UnitCost) * l.Quantity
		if total > 100000000000 {
			return apperr.Validation("Purchase total must be at most 1,000,000,000")
		}
	}
	return nil
}

// purchaseStatus derives the status from received quantities.
func purchaseStatus(lines []PurchaseLine) string {
	some, all := false, true
	for _, l := range lines {
		if l.ReceivedQuantity > 0 {
			some = true
		}
		if l.ReceivedQuantity < l.Quantity {
			all = false
		}
	}
	switch {
	case all:
		return POReceived
	case some:
		return POPartiallyReceived
	}
	return POOrdered
}

// planReceipt validates requested quantities against what is still pending and
// returns the quantities to receive in line order. Empty items means all.
func planReceipt(lines []PurchaseLine, items []Item) ([]Item, error) {
	pending := map[string]int64{}
	for _, l := range lines {
		pending[l.VariantID] = l.Quantity - l.ReceivedQuantity
	}
	if len(items) == 0 {
		out := []Item{}
		for _, l := range lines {
			if q := pending[l.VariantID]; q > 0 {
				out = append(out, Item{l.VariantID, q})
			}
		}
		if len(out) == 0 {
			return nil, apperr.Conflict("PURCHASE_ALREADY_RECEIVED", "Every line of this purchase order is already received")
		}
		return out, nil
	}
	if err := validItems(items, false); err != nil {
		return nil, err
	}
	for _, it := range items {
		left, ok := pending[it.VariantID]
		if !ok {
			return nil, apperr.Validation("Item " + it.VariantID + " is not on this purchase order")
		}
		if it.Quantity > left {
			return nil, apperr.Conflict("RECEIPT_EXCEEDS_ORDER", fmt.Sprintf("Only %d units of %s are pending on this purchase order", left, it.VariantID))
		}
	}
	return items, nil
}

func (s *Store) CreateSupplier(ctx context.Context, a Actor, in SupplierInput) (Supplier, error) {
	var out Supplier
	if err := validName(in.Name); err != nil {
		return out, err
	}
	if len(in.Phone) > 30 || len(in.Email) > 200 || len(in.TaxID) > 50 {
		return out, apperr.Validation("phone, email or taxId is too long")
	}
	if err := validText(in.Address); err != nil {
		return out, err
	}
	if in.CreditDays < 0 || in.CreditDays > 365 {
		return out, apperr.Validation("creditDays must be between 0 and 365")
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, _ Actor) error {
		id, err := s.next(sc, "supplier", "SUP-")
		if err != nil {
			return err
		}
		out = Supplier{s.base(), id, strings.TrimSpace(in.Name), strings.TrimSpace(in.Phone), strings.TrimSpace(in.Email), in.Address, strings.TrimSpace(in.TaxID), in.CreditDays}
		return insert(sc, s.col("suppliers"), out)
	})
	return out, err
}

// purchaseLines resolves variants and builds stored lines.
func (s *Store) purchaseLines(sc mongo.SessionContext, in []PurchaseLineInput) ([]PurchaseLine, int64, error) {
	lines := []PurchaseLine{}
	var total int64
	for _, l := range in {
		var v Variant
		if err := s.find(sc, "variants", "variantId", l.VariantID, &v); err != nil {
			return nil, 0, err
		}
		if !v.IsActive {
			return nil, 0, apperr.Validation("Variant " + l.VariantID + " is archived")
		}
		mrp := l.MRP
		if cents(mrp) == 0 {
			mrp = v.MRP
		}
		if cents(mrp) > 0 && cents(l.SellingPrice) > cents(mrp) {
			return nil, 0, apperr.Validation("sellingPrice for " + v.Name + " cannot be more than its MRP")
		}
		amount := cents(l.UnitCost) * l.Quantity
		total += amount
		lines = append(lines, PurchaseLine{VariantID: v.VariantID, Name: v.Name, Quantity: l.Quantity, UnitCost: RoundMoney(l.UnitCost), Amount: money(amount), MRP: RoundMoney(l.MRP), SellingPrice: RoundMoney(l.SellingPrice)})
	}
	return lines, total, nil
}

func (s *Store) purchaseParty(sc mongo.SessionContext, in PurchaseOrderInput) (string, error) {
	if in.LocationID != "" {
		if _, err := s.storage(sc, in.LocationID); err != nil {
			return "", err
		}
	}
	if in.SupplierID == "" {
		return "", nil
	}
	var sup Supplier
	if err := s.find(sc, "suppliers", "supplierId", in.SupplierID, &sup); err != nil {
		return "", err
	}
	if !sup.IsActive {
		return "", apperr.Validation("Supplier is archived")
	}
	return sup.Name, nil
}

func (s *Store) CreatePurchaseOrder(ctx context.Context, a Actor, in PurchaseOrderInput) (PurchaseOrder, error) {
	var out PurchaseOrder
	in.SupplierID, in.LocationID, in.Notes = strings.TrimSpace(in.SupplierID), strings.TrimSpace(in.LocationID), strings.TrimSpace(in.Notes)
	if err := validatePurchaseInput(in); err != nil {
		return out, err
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, a Actor) error {
		supplierName, err := s.purchaseParty(sc, in)
		if err != nil {
			return err
		}
		lines, total, err := s.purchaseLines(sc, in.Lines)
		if err != nil {
			return err
		}
		id, err := s.next(sc, "purchaseOrder", "PUR-")
		if err != nil {
			return err
		}
		now := s.now().UTC()
		seq, err := s.sequence(sc, "purchaseNo:"+FinancialYear(now))
		if err != nil {
			return err
		}
		no, err := PurchaseNumber(now, seq)
		if err != nil {
			return err
		}
		out = PurchaseOrder{Base: s.base(), PurchaseOrderID: id, PONo: no, StockType: in.StockType, SupplierID: in.SupplierID, SupplierName: supplierName, LocationID: in.LocationID, ExpectedDate: in.ExpectedDate, Notes: in.Notes, Lines: lines, Total: money(total), Status: POOrdered, Receipts: []PurchaseReceipt{}, CreatedBy: a.UserID}
		if in.ReceiveNow {
			batches := []BatchInput{}
			for _, l := range in.Lines {
				if l.BatchNo != "" || l.ExpiryDate != "" {
					batches = append(batches, BatchInput{VariantID: l.VariantID, BatchNo: l.BatchNo, ExpiryDate: l.ExpiryDate})
				}
			}
			if err := s.receivePurchase(sc, a, &out, PurchaseReceiveInput{LocationID: in.LocationID, Note: "Received on entry", Batches: batches}); err != nil {
				return err
			}
		}
		return insert(sc, s.col("purchaseOrders"), out)
	})
	return out, err
}

func (s *Store) UpdatePurchaseOrder(ctx context.Context, a Actor, id string, in PurchaseOrderInput) (PurchaseOrder, error) {
	var out PurchaseOrder
	in.SupplierID, in.LocationID, in.Notes = strings.TrimSpace(in.SupplierID), strings.TrimSpace(in.LocationID), strings.TrimSpace(in.Notes)
	if in.ReceiveNow {
		return out, apperr.Validation("receiveNow is only supported when creating; use the receive action")
	}
	if err := validatePurchaseInput(in); err != nil {
		return out, err
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, a Actor) error {
		if err := s.lock(sc, "purchaseOrders", "purchaseOrderId", id, &out); err != nil {
			return err
		}
		if out.Status != POOrdered || len(out.Receipts) > 0 {
			return apperr.Conflict("PURCHASE_NOT_EDITABLE", "Only purchase orders with nothing received can be edited")
		}
		supplierName, err := s.purchaseParty(sc, in)
		if err != nil {
			return err
		}
		lines, total, err := s.purchaseLines(sc, in.Lines)
		if err != nil {
			return err
		}
		out.StockType, out.SupplierID, out.SupplierName, out.LocationID = in.StockType, in.SupplierID, supplierName, in.LocationID
		out.ExpectedDate, out.Notes, out.Lines, out.Total = in.ExpectedDate, in.Notes, lines, money(total)
		out.UpdatedAt = s.now().UTC()
		return s.update(sc, "purchaseOrders", "purchaseOrderId", id, bson.M{"stockType": out.StockType, "supplierId": out.SupplierID, "supplierName": out.SupplierName, "locationId": out.LocationID, "expectedDate": out.ExpectedDate, "notes": out.Notes, "lines": out.Lines, "total": out.Total})
	})
	return out, err
}

// variantOnHand totals physical stock of a variant across storage and vehicles.
func (s *Store) variantOnHand(sc mongo.SessionContext, variantID string) (int64, error) {
	rows, err := readAll[Stock](sc, s.col("stocks"), bson.M{"variantId": variantID}, bson.D{})
	if err != nil {
		return 0, err
	}
	var n int64
	for _, r := range rows {
		n += r.Quantity
	}
	return n, nil
}

// receivePurchase moves goods into storage through move(), re-averages the
// variant cost, applies the line MRP / selling price and updates po in memory.
func (s *Store) receivePurchase(sc mongo.SessionContext, a Actor, po *PurchaseOrder, in PurchaseReceiveInput) error {
	if po.Status != POOrdered && po.Status != POPartiallyReceived {
		return apperr.Conflict("PURCHASE_NOT_OPEN", "This purchase order is "+po.Status+" and cannot receive stock")
	}
	locationID := strings.TrimSpace(in.LocationID)
	if locationID == "" {
		locationID = po.LocationID
	}
	if locationID == "" {
		return apperr.Validation("locationId is required to receive stock")
	}
	if _, err := s.storage(sc, locationID); err != nil {
		return err
	}
	items, err := planReceipt(po.Lines, in.Items)
	if err != nil {
		return err
	}
	batches, err := batchesByVariant(in.Batches)
	if err != nil {
		return err
	}
	rid, err := s.next(sc, "purchaseReceipt", "GRN-")
	if err != nil {
		return err
	}
	var amount int64
	for _, it := range items {
		idx := -1
		for i := range po.Lines {
			if po.Lines[i].VariantID == it.VariantID {
				idx = i
			}
		}
		line := &po.Lines[idx]
		var v Variant
		if err := s.lock(sc, "variants", "variantId", it.VariantID, &v); err != nil {
			return err
		}
		onHand, err := s.variantOnHand(sc, it.VariantID)
		if err != nil {
			return err
		}
		reason := fmt.Sprintf("%s %s (%s)", po.PONo, po.StockType, rid)
		if _, err := s.move(sc, a, it.VariantID, it.Quantity, "", locationID, "purchaseReceipt", po.PurchaseOrderID, "", reason); err != nil {
			return err
		}
		fields := bson.M{"costPrice": WeightedAverageCost(onHand, v.CostPrice, it.Quantity, line.UnitCost)}
		if cents(line.MRP) > 0 {
			fields["mrp"] = line.MRP
		}
		if cents(line.SellingPrice) > 0 {
			fields["price"] = line.SellingPrice
		}
		if err := s.update(sc, "variants", "variantId", it.VariantID, fields); err != nil {
			return err
		}
		if b, ok := batches[it.VariantID]; ok {
			if err := s.recordBatch(sc, it.VariantID, b, it.Quantity, "purchase", po.PurchaseOrderID); err != nil {
				return err
			}
		}
		line.ReceivedQuantity += it.Quantity
		amount += cents(line.UnitCost) * it.Quantity
	}
	now := s.now().UTC()
	po.Receipts = append(po.Receipts, PurchaseReceipt{ReceiptID: rid, LocationID: locationID, Items: items, Amount: money(amount), Note: strings.TrimSpace(in.Note), ReceivedBy: a.UserID, ReceivedAt: now})
	po.ReceivedAmount = money(cents(po.ReceivedAmount) + amount)
	po.Status = purchaseStatus(po.Lines)
	po.UpdatedAt = now
	return nil
}

func (s *Store) ReceivePurchaseOrder(ctx context.Context, a Actor, id string, in PurchaseReceiveInput) (PurchaseOrder, error) {
	var out PurchaseOrder
	if err := validText(in.Note); err != nil {
		return out, err
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, a Actor) error {
		if err := s.lock(sc, "purchaseOrders", "purchaseOrderId", id, &out); err != nil {
			return err
		}
		if out.Receipts == nil {
			out.Receipts = []PurchaseReceipt{}
		}
		if err := s.receivePurchase(sc, a, &out, in); err != nil {
			return err
		}
		return s.update(sc, "purchaseOrders", "purchaseOrderId", id, bson.M{"lines": out.Lines, "receipts": out.Receipts, "receivedAmount": out.ReceivedAmount, "status": out.Status})
	})
	return out, err
}

// CancelPurchaseOrder cancels an order with nothing received, or short-closes a
// partially received one. Received stock is never reversed here; use a stock
// adjustment for returns to the supplier.
func (s *Store) CancelPurchaseOrder(ctx context.Context, a Actor, id string, in PurchaseCancelInput) (PurchaseOrder, error) {
	var out PurchaseOrder
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Reason == "" {
		return out, apperr.Validation("A cancellation reason is required")
	}
	if err := validText(in.Reason); err != nil {
		return out, err
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, _ Actor) error {
		if err := s.lock(sc, "purchaseOrders", "purchaseOrderId", id, &out); err != nil {
			return err
		}
		switch out.Status {
		case POOrdered:
			out.Status = POCancelled
		case POPartiallyReceived:
			out.Status = POClosed
		default:
			return apperr.Conflict("PURCHASE_NOT_OPEN", "This purchase order is "+out.Status+" and cannot be cancelled")
		}
		out.CancelReason = in.Reason
		return s.update(sc, "purchaseOrders", "purchaseOrderId", id, bson.M{"status": out.Status, "cancelReason": out.CancelReason})
	})
	return out, err
}

func (s *Store) GetPurchaseOrder(ctx context.Context, a Actor, id string) (PurchaseOrder, error) {
	var out PurchaseOrder
	if err := allow(a, Admin, Manager); err != nil {
		return out, err
	}
	ctx = database.WithAccount(ctx, a.AccountID)
	err := s.find(ctx, "purchaseOrders", "purchaseOrderId", id, &out)
	if out.Receipts == nil {
		out.Receipts = []PurchaseReceipt{}
	}
	return out, err
}
