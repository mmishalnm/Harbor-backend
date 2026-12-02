package store

import (
	"strings"
	"testing"
	"time"
)

func TestWeightedAverageCost(t *testing.T) {
	cases := []struct {
		onHand   int64
		current  float64
		qty      int64
		unitCost float64
		want     float64
	}{
		{0, 0, 100, 90, 90},      // first purchase
		{0, 80, 10, 90, 90},      // nothing on hand: new price
		{50, 0, 50, 90, 90},      // legacy stock without cost takes new price
		{100, 90, 100, 100, 95},  // simple blend
		{3, 10, 1, 11.11, 10.28}, // (30 + 11.11) / 4 = 10.2775 -> 10.28
		{10, 50, 0, 70, 50},      // nothing received
		{-5, 40, 10, 60, 60},     // negative on-hand treated as empty
		{1, 0.01, 2, 0.02, 0.02}, // (1 + 4) / 3 = 1.67 cents -> 0.02
	}
	for _, c := range cases {
		if got := WeightedAverageCost(c.onHand, c.current, c.qty, c.unitCost); got != c.want {
			t.Fatalf("WeightedAverageCost(%d, %v, %d, %v) = %v, want %v", c.onHand, c.current, c.qty, c.unitCost, got, c.want)
		}
	}
}

func TestPurchaseNumber(t *testing.T) {
	at := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
	no, err := PurchaseNumber(at, 7)
	if err != nil || no != "PO/26-27/00007" {
		t.Fatalf("got %q %v", no, err)
	}
	if _, err := PurchaseNumber(at, 100000); err == nil {
		t.Fatal("expected series exhaustion")
	}
}

func TestValidatePurchaseInput(t *testing.T) {
	line := PurchaseLineInput{VariantID: "MVN-000001", Quantity: 10, UnitCost: 90, MRP: 130, SellingPrice: 120}
	ok := PurchaseOrderInput{StockType: StockDistribution, SupplierID: "SUP-000001", Lines: []PurchaseLineInput{line}}
	if err := validatePurchaseInput(ok); err != nil {
		t.Fatal(err)
	}
	production := PurchaseOrderInput{StockType: StockProduction, LocationID: "LOC-000001", ReceiveNow: true, Lines: []PurchaseLineInput{line}}
	if err := validatePurchaseInput(production); err != nil {
		t.Fatalf("production without supplier should be valid: %v", err)
	}
	bad := map[string]PurchaseOrderInput{
		"stockType":         {StockType: "retail", Lines: []PurchaseLineInput{line}},
		"supplierId":        {StockType: StockDistribution, Lines: []PurchaseLineInput{line}},
		"locationId":        {StockType: StockProduction, ReceiveNow: true, Lines: []PurchaseLineInput{line}},
		"between 1 and 200": {StockType: StockProduction},
		"Duplicate":         {StockType: StockProduction, Lines: []PurchaseLineInput{line, line}},
		"quantity":          {StockType: StockProduction, Lines: []PurchaseLineInput{{VariantID: "MVN-1", Quantity: 0, UnitCost: 1}}},
		"unitCost":          {StockType: StockProduction, Lines: []PurchaseLineInput{{VariantID: "MVN-1", Quantity: 1, UnitCost: -1}}},
		"more than mrp":     {StockType: StockProduction, Lines: []PurchaseLineInput{{VariantID: "MVN-1", Quantity: 1, UnitCost: 1, MRP: 100, SellingPrice: 101}}},
		"expectedDate":      {StockType: StockProduction, ExpectedDate: "05-12-2026", Lines: []PurchaseLineInput{line}},
	}
	for want, in := range bad {
		err := validatePurchaseInput(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: got %v", want, err)
		}
	}
}

func TestPlanReceiptAndStatus(t *testing.T) {
	lines := []PurchaseLine{{VariantID: "MVN-1", Quantity: 10}, {VariantID: "MVN-2", Quantity: 5, ReceivedQuantity: 5}}
	all, err := planReceipt(lines, nil)
	if err != nil || len(all) != 1 || all[0] != (Item{"MVN-1", 10}) {
		t.Fatalf("receive all: %v %v", all, err)
	}
	if _, err := planReceipt(lines, []Item{{"MVN-1", 11}}); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("over receipt: %v", err)
	}
	if _, err := planReceipt(lines, []Item{{"MVN-2", 1}}); err == nil {
		t.Fatal("fully received line must reject more")
	}
	if _, err := planReceipt(lines, []Item{{"MVN-9", 1}}); err == nil {
		t.Fatal("unknown variant must be rejected")
	}
	if got := purchaseStatus(lines); got != POPartiallyReceived {
		t.Fatalf("status %s", got)
	}
	lines[0].ReceivedQuantity = 10
	if got := purchaseStatus(lines); got != POReceived {
		t.Fatalf("status %s", got)
	}
	if _, err := planReceipt(lines, nil); err == nil {
		t.Fatal("nothing pending must be rejected")
	}
	if got := purchaseStatus([]PurchaseLine{{Quantity: 3}}); got != POOrdered {
		t.Fatalf("status %s", got)
	}
}

func TestProfitAccumulator(t *testing.T) {
	now := time.Date(2026, 11, 20, 6, 0, 0, 0, time.UTC)
	f, err := parseSalesFilters(map[string]string{"dateFrom": "2026-11-20", "dateTo": "2026-11-20"}, now)
	if err != nil {
		t.Fatal(err)
	}
	variants := map[string]Variant{
		"MVN-1": {Base: Base{IsActive: true}, VariantID: "MVN-1", ProductID: "MPN-1", Name: "5kg", Price: 120, MRP: 130, CostPrice: 95},
		"MVN-2": {Base: Base{IsActive: true}, VariantID: "MVN-2", ProductID: "MPN-1", Name: "2.5kg", Price: 65, CostPrice: 50},
		"MVN-3": {Base: Base{IsActive: true}, VariantID: "MVN-3", ProductID: "MPN-2", Name: "Cup", Price: 10},
	}
	products := map[string]Product{"MPN-1": {ProductID: "MPN-1", Name: "ICE"}, "MPN-2": {ProductID: "MPN-2", Name: "Cups"}}
	cost := 90.0
	a := newProfitAccumulator(f, variants, products)
	// Snapshotted cost 90 x 2, net amount after discount 216.
	a.addInvoice(Invoice{Status: "issued", Base: Base{CreatedAt: now}, Lines: []InvoiceLine{{VariantID: "MVN-1", Quantity: 2, Amount: 216, UnitCost: &cost}}})
	// Legacy invoice: no snapshot, falls back to current cost 50; and an uncosted line.
	a.addInvoice(Invoice{Status: "issued", Base: Base{CreatedAt: now}, Lines: []InvoiceLine{{VariantID: "MVN-2", Quantity: 1, Amount: 65}, {VariantID: "MVN-3", Quantity: 3, Amount: 30}}})
	a.addInvoice(Invoice{Status: "cancelled", Base: Base{CreatedAt: now}, Lines: []InvoiceLine{{VariantID: "MVN-1", Quantity: 50, Amount: 6000, UnitCost: &cost}}})
	a.addInvoice(Invoice{Status: "issued", Base: Base{CreatedAt: now.AddDate(0, 0, -3)}, Lines: []InvoiceLine{{VariantID: "MVN-1", Quantity: 50, Amount: 6000, UnitCost: &cost}}})
	a.addPurchase(PurchaseOrder{StockType: StockDistribution, Lines: []PurchaseLine{{VariantID: "MVN-1", UnitCost: 90}}, Receipts: []PurchaseReceipt{{ReceivedAt: now, Items: []Item{{"MVN-1", 10}}}, {ReceivedAt: now.AddDate(0, 0, -5), Items: []Item{{"MVN-1", 99}}}}})
	a.addPurchase(PurchaseOrder{StockType: StockProduction, Lines: []PurchaseLine{{VariantID: "MVN-2", UnitCost: 40}}, Receipts: []PurchaseReceipt{{ReceivedAt: now, Items: []Item{{"MVN-2", 5}}}}})
	r := a.result(map[string]int64{"MVN-1": 4, "MVN-2": 0, "MVN-3": 2}, Page{1, 20}, Page{1, 31}, now)
	s := r.Summary
	if s.SalesAmount != 311 || s.CostOfGoodsSold != 230 || s.GrossProfit != 81 || s.UnitsSold != 6 || s.InvoiceCount != 2 {
		t.Fatalf("summary %+v", s)
	}
	if s.EstimatedUnits != 1 || s.UncostedUnits != 3 || s.MarginPercent != 26.05 {
		t.Fatalf("summary flags %+v", s)
	}
	if r.Purchases.Total != 1100 || r.Purchases.Distribution != 900 || r.Purchases.Production != 200 || r.Purchases.ReceiptCount != 2 {
		t.Fatalf("purchases %+v", r.Purchases)
	}
	if r.Stock.OnHandQuantity != 6 || r.Stock.CostValue != 380 || r.Stock.SellingValue != 500 || r.Stock.MRPValue != 520 || r.Stock.PotentialProfit != 120 {
		t.Fatalf("stock %+v", r.Stock)
	}
	if r.Products.Total != 3 || r.Products.Items[0].VariantID != "MVN-1" || r.Products.Items[0].GrossProfit != 36 || r.Products.Items[0].OnHandQuantity != 4 {
		t.Fatalf("rows %+v", r.Products.Items)
	}
	if len(r.Trend.Items) != 1 || r.Trend.Items[0].GrossProfit != 81 {
		t.Fatalf("trend %+v", r.Trend.Items)
	}
	// Product filter narrows sales, purchases and stock to that product.
	f.productID = "MPN-2"
	b := newProfitAccumulator(f, variants, products)
	b.addInvoice(Invoice{Status: "issued", Base: Base{CreatedAt: now}, Lines: []InvoiceLine{{VariantID: "MVN-1", Quantity: 2, Amount: 216, UnitCost: &cost}, {VariantID: "MVN-3", Quantity: 1, Amount: 10}}})
	b.addPurchase(PurchaseOrder{StockType: StockDistribution, Lines: []PurchaseLine{{VariantID: "MVN-1", UnitCost: 90}}, Receipts: []PurchaseReceipt{{ReceivedAt: now, Items: []Item{{"MVN-1", 10}}}}})
	rb := b.result(map[string]int64{"MVN-1": 4, "MVN-3": 2}, Page{1, 20}, Page{1, 31}, now)
	if rb.Summary.SalesAmount != 10 || rb.Purchases.ReceiptCount != 0 || rb.Stock.OnHandQuantity != 2 {
		t.Fatalf("filtered %+v %+v %+v", rb.Summary, rb.Purchases, rb.Stock)
	}
}
