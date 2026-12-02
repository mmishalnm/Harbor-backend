package store

import (
	"context"

	"go.mongodb.org/mongo-driver/bson"
)

// OrderAmount is the amount payable for an open order at current variant
// prices, with the order discount applied exactly as the invoice will apply it
// for a full delivery or collection. It is computed on read and never stored;
// the invoice remains the record of what was charged.
type OrderAmount struct {
	Lines          []OrderAmountLine `json:"lines"`
	Subtotal       float64           `json:"subtotal"`
	DiscountAmount float64           `json:"discountAmount"`
	Total          float64           `json:"total"`
}
type OrderAmountLine struct {
	VariantID string  `json:"variantId"`
	Name      string  `json:"name"`
	Quantity  int64   `json:"quantity"`
	UnitPrice float64 `json:"unitPrice"`
	Amount    float64 `json:"amount"`
	// FreeQuantity of Quantity is free under the item's scheme (SchemeBuy + SchemeFree).
	FreeQuantity int64 `json:"freeQuantity"`
	SchemeBuy    int64 `json:"schemeBuy,omitempty"`
	SchemeFree   int64 `json:"schemeFree,omitempty"`
}

func orderAmount(o Order, variants map[string]Variant, prices map[string]float64) *OrderAmount {
	if o.Status != "open" && o.Status != "assigned" {
		return nil
	}
	out := &OrderAmount{Lines: []OrderAmountLine{}}
	var subtotal int64
	for _, it := range o.Items {
		v := variants[it.VariantID]
		v.VariantID = it.VariantID
		price, free, amount := lineCharge(v, prices, it.Quantity)
		subtotal += amount
		out.Lines = append(out.Lines, OrderAmountLine{VariantID: it.VariantID, Name: v.Name, Quantity: it.Quantity, UnitPrice: price, Amount: money(amount), FreeQuantity: free, SchemeBuy: v.SchemeBuy, SchemeFree: v.SchemeFree})
	}
	discount := discountCents(o.Discount, subtotal, subtotal)
	out.Subtotal, out.DiscountAmount, out.Total = money(subtotal), money(discount), money(subtotal-discount)
	return out
}

func (s *Store) enrichOrderAmounts(ctx context.Context, orders []Order) error {
	ids := orderVariantIDs(orders)
	if len(ids) == 0 {
		return nil
	}
	rows, err := readAll[Variant](ctx, s.col("variants"), bson.M{"variantId": bson.M{"$in": ids}}, bson.D{})
	if err != nil {
		return err
	}
	byID := map[string]Variant{}
	for _, v := range rows {
		byID[v.VariantID] = v
	}
	priceBook := map[string]map[string]float64{}
	for i := range orders {
		id := orders[i].CustomerID
		if _, ok := priceBook[id]; !ok {
			var c Customer
			prices := map[string]float64{}
			if err := s.find(ctx, "customers", "customerId", id, &c); err == nil {
				if prices, err = s.customerPrices(ctx, c); err != nil {
					return err
				}
			}
			priceBook[id] = prices
		}
		orders[i].Amount = orderAmount(orders[i], byID, priceBook[id])
	}
	return nil
}
