package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/apperr"
	"harbor/internal/database"
)

// Batch records a received or produced lot with its expiry. Stock quantities
// stay per location; batches are tracked alongside to show which lot to hand
// out first and what is about to expire.
type Batch struct {
	BatchKey   string    `json:"batchKey" bson:"batchKey"`
	VariantID  string    `json:"variantId" bson:"variantId"`
	BatchNo    string    `json:"batchNo" bson:"batchNo"`
	ExpiryDate string    `json:"expiryDate,omitempty" bson:"expiryDate,omitempty"`
	Quantity   int64     `json:"quantity" bson:"quantity"`
	Source     string    `json:"source" bson:"source"`
	Reference  string    `json:"reference" bson:"reference"`
	CreatedAt  time.Time `json:"createdAt" bson:"createdAt"`
}
type BatchInput struct {
	VariantID  string `json:"variantId"`
	BatchNo    string `json:"batchNo"`
	ExpiryDate string `json:"expiryDate"`
}

func batchesByVariant(in []BatchInput) (map[string]BatchInput, error) {
	out := map[string]BatchInput{}
	for _, b := range in {
		b.BatchNo, b.ExpiryDate = strings.TrimSpace(b.BatchNo), strings.TrimSpace(b.ExpiryDate)
		if b.VariantID == "" || len(b.BatchNo) > 60 {
			return nil, apperr.Validation("Each batch needs a variantId and a batch number of at most 60 characters")
		}
		if b.ExpiryDate != "" {
			if _, err := time.Parse("2006-01-02", b.ExpiryDate); err != nil {
				return nil, apperr.Validation("expiryDate must be a valid YYYY-MM-DD date")
			}
		}
		if b.BatchNo == "" && b.ExpiryDate == "" {
			continue
		}
		if _, dup := out[b.VariantID]; dup {
			return nil, apperr.Validation("Give one batch per variant in a receipt")
		}
		out[b.VariantID] = b
	}
	return out, nil
}

func (s *Store) recordBatch(sc mongo.SessionContext, variantID string, b BatchInput, quantity int64, source, ref string) error {
	id, err := s.next(sc, "batch", "BAT-")
	if err != nil {
		return err
	}
	if b.BatchNo == "" {
		b.BatchNo = id
	}
	return insert(sc, s.col("batches"), Batch{id, variantID, b.BatchNo, b.ExpiryDate, quantity, source, ref, s.now().UTC()})
}

// Outbound movement kinds that consume sellable stock.
var outboundKinds = map[string]bool{"delivery": true, "customerPickup": true, "adjustment": true, "productionConsume": true, "supplierReturn": true}

type BatchStatus struct {
	Batch
	Remaining int64 `json:"remaining"`
	DaysLeft  *int  `json:"daysLeft,omitempty"`
	Expired   bool  `json:"expired"`
}
type VariantBatches struct {
	VariantID   string        `json:"variantId"`
	Name        string        `json:"name"`
	OnHand      int64         `json:"onHandQuantity"`
	PickFirst   *BatchStatus  `json:"pickFirst,omitempty"`
	Batches     []BatchStatus `json:"batches"`
	NearExpiry  int64         `json:"nearExpiryQuantity"`
	ExpiredQty  int64         `json:"expiredQuantity"`
	ExpiryValue float64       `json:"atRiskCostValue"`
}

// fefoBatches estimates what is left of each batch: units leaving since the
// first batch are taken from the earliest expiry first (first-expiry,
// first-out), and batch stock can never exceed physical stock on hand.
func fefoBatches(batches []Batch, outbound, onHand int64, today time.Time, within int) []BatchStatus {
	sort.SliceStable(batches, func(i, j int) bool {
		ei, ej := batches[i].ExpiryDate, batches[j].ExpiryDate
		if ei == "" {
			ei = "9999-12-31"
		}
		if ej == "" {
			ej = "9999-12-31"
		}
		if ei != ej {
			return ei < ej
		}
		return batches[i].CreatedAt.Before(batches[j].CreatedAt)
	})
	var total int64
	for _, b := range batches {
		total += b.Quantity
	}
	// Stock beyond on-hand was consumed too (e.g. older unbatched stock is gone).
	if excess := total - outbound - onHand; excess > 0 {
		outbound += excess
	}
	out := []BatchStatus{}
	for _, b := range batches {
		use := b.Quantity
		if outbound < use {
			use = outbound
		}
		outbound -= use
		st := BatchStatus{Batch: b, Remaining: b.Quantity - use}
		if b.ExpiryDate != "" {
			if exp, err := time.ParseInLocation("2006-01-02", b.ExpiryDate, tripTimezone); err == nil {
				d := int(exp.Sub(today).Hours() / 24)
				st.DaysLeft = &d
				st.Expired = d < 0
			}
		}
		if st.Remaining > 0 {
			out = append(out, st)
		}
	}
	return out
}

type ExpiryReport struct {
	List[VariantBatches]
	WithinDays      int     `json:"withinDays"`
	NearExpiryQty   int64   `json:"nearExpiryQuantity"`
	ExpiredQty      int64   `json:"expiredQuantity"`
	AtRiskCostValue float64 `json:"atRiskCostValue"`
}

// Expiry lists batches still in stock per variant, earliest expiry first.
// onlyAtRisk keeps variants with expired or near-expiry stock.
func (s *Store) Expiry(ctx context.Context, a Actor, p Page, within int, onlyAtRisk bool, variantID string) (ExpiryReport, error) {
	out := ExpiryReport{List: List[VariantBatches]{Items: []VariantBatches{}, Page: p.Page, Limit: p.Limit}, WithinDays: within}
	if err := allow(a, Admin, Manager, WarehouseStaff, DeliveryPartner); err != nil {
		return out, err
	}
	if within < 0 || within > 3650 {
		return out, apperr.Validation("withinDays must be between 0 and 3650")
	}
	if err := ValidatePage(p); err != nil {
		return out, err
	}
	ctx = database.WithAccount(ctx, a.AccountID)
	err := s.db.WithTx(ctx, func(sc mongo.SessionContext) error {
		filter := bson.M{}
		if variantID != "" {
			filter["variantId"] = variantID
		}
		batches, err := readAll[Batch](sc, s.col("batches"), filter, bson.D{})
		if err != nil {
			return err
		}
		byVariant := map[string][]Batch{}
		first := map[string]time.Time{}
		for _, b := range batches {
			byVariant[b.VariantID] = append(byVariant[b.VariantID], b)
			if f, ok := first[b.VariantID]; !ok || b.CreatedAt.Before(f) {
				first[b.VariantID] = b.CreatedAt
			}
		}
		today := dayStart(s.now())
		rows := []VariantBatches{}
		var near, expired, risk int64
		ids := []string{}
		for id := range byVariant {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			var v Variant
			if err := s.find(sc, "variants", "variantId", id, &v); err != nil {
				continue
			}
			onHand, err := s.variantOnHand(sc, id)
			if err != nil {
				return err
			}
			moves, err := readAll[Movement](sc, s.col("stockMovements"), bson.M{"variantId": id, "createdAt": bson.M{"$gte": first[id]}}, bson.D{})
			if err != nil {
				return err
			}
			var outbound int64
			for _, m := range moves {
				if outboundKinds[m.Kind] && m.ToLocationID == "" {
					outbound += m.Quantity
				}
			}
			st := fefoBatches(byVariant[id], outbound, onHand, today, within)
			row := VariantBatches{VariantID: id, Name: v.Name, OnHand: onHand, Batches: st}
			for i := range st {
				if row.PickFirst == nil {
					row.PickFirst = &st[i]
				}
				if st[i].DaysLeft != nil {
					if st[i].Expired {
						row.ExpiredQty += st[i].Remaining
					} else if *st[i].DaysLeft <= within {
						row.NearExpiry += st[i].Remaining
					}
				}
			}
			row.ExpiryValue = money(cents(v.CostPrice) * (row.NearExpiry + row.ExpiredQty))
			if onlyAtRisk && row.NearExpiry+row.ExpiredQty == 0 {
				continue
			}
			near, expired, risk = near+row.NearExpiry, expired+row.ExpiredQty, risk+cents(row.ExpiryValue)
			rows = append(rows, row)
		}
		sort.SliceStable(rows, func(i, j int) bool {
			return rows[i].ExpiredQty+rows[i].NearExpiry > rows[j].ExpiredQty+rows[j].NearExpiry
		})
		out.List = salesPage(rows, p)
		out.NearExpiryQty, out.ExpiredQty, out.AtRiskCostValue = near, expired, money(risk)
		return nil
	})
	return out, err
}

type LowStockRow struct {
	VariantID           string  `json:"variantId"`
	ProductID           string  `json:"productId"`
	Name                string  `json:"name"`
	AvailableQuantity   int64   `json:"availableQuantity"`
	OnOrderQuantity     int64   `json:"onOrderQuantity"`
	ReorderLevel        int64   `json:"reorderLevel"`
	SuggestedQuantity   int64   `json:"suggestedQuantity"`
	PreferredSupplierID string  `json:"preferredSupplierId,omitempty"`
	CostPrice           float64 `json:"costPrice"`
	Price               float64 `json:"price"`
	MRP                 float64 `json:"mrp"`
}

// suggestReorder tops stock up by the reorder quantity, or to twice the level.
func suggestReorder(level, reorderQty, available, onOrder int64) int64 {
	if reorderQty > 0 {
		return reorderQty
	}
	q := 2*level - available - onOrder
	if q < 1 {
		q = 1
	}
	return q
}

// LowStock lists variants whose available storage stock plus open purchase
// quantity is at or below their reorder level.
func (s *Store) LowStock(ctx context.Context, a Actor, p Page) (List[LowStockRow], error) {
	out := List[LowStockRow]{Items: []LowStockRow{}, Page: p.Page, Limit: p.Limit}
	if err := allow(a, Admin, Manager); err != nil {
		return out, err
	}
	if err := ValidatePage(p); err != nil {
		return out, err
	}
	ctx = database.WithAccount(ctx, a.AccountID)
	err := s.db.WithTx(ctx, func(sc mongo.SessionContext) error {
		variants, err := readAll[Variant](sc, s.col("variants"), bson.M{"isActive": true, "reorderLevel": bson.M{"$gt": 0}}, bson.D{{Key: "variantId", Value: 1}})
		if err != nil {
			return err
		}
		if len(variants) == 0 {
			return nil
		}
		ids := []string{}
		for _, v := range variants {
			ids = append(ids, v.VariantID)
		}
		plan, err := s.reservationSnapshot(sc, ids)
		if err != nil {
			return err
		}
		open, err := readAll[PurchaseOrder](sc, s.col("purchaseOrders"), bson.M{"status": bson.M{"$in": []string{POOrdered, POPartiallyReceived}}}, bson.D{})
		if err != nil {
			return err
		}
		onOrder := map[string]int64{}
		for _, po := range open {
			for _, l := range po.Lines {
				onOrder[l.VariantID] += l.Quantity - l.ReceivedQuantity
			}
		}
		rows := []LowStockRow{}
		for _, v := range variants {
			available := plan.OnHand[v.VariantID] - plan.Reserved[v.VariantID]
			if available+onOrder[v.VariantID] > v.ReorderLevel {
				continue
			}
			rows = append(rows, LowStockRow{v.VariantID, v.ProductID, v.Name, available, onOrder[v.VariantID], v.ReorderLevel, suggestReorder(v.ReorderLevel, v.ReorderQuantity, available, onOrder[v.VariantID]), v.PreferredSupplierID, v.CostPrice, v.Price, v.MRP})
		}
		sort.SliceStable(rows, func(i, j int) bool {
			return rows[i].AvailableQuantity-rows[i].ReorderLevel < rows[j].AvailableQuantity-rows[j].ReorderLevel
		})
		out = salesPage(rows, p)
		return nil
	})
	return out, err
}
