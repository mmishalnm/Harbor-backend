package store

import (
	"archive/zip"
	"bytes"
	"testing"
	"time"
)

func TestGSTSplitInclusive(t *testing.T) {
	// ₹105 at 5%: taxable 100, tax 5 split 2.50 / 2.50.
	if tx, c, s, i := GSTSplit(10500, 5, false); tx != 10000 || c != 250 || s != 250 || i != 0 {
		t.Fatal(tx, c, s, i)
	}
	if tx, c, s, i := GSTSplit(10500, 5, true); tx != 10000 || c+s != 0 || i != 500 {
		t.Fatal(tx, c, s, i)
	}
	// Odd paisa goes to CGST; parts always add back to the net amount.
	tx, c, s, i := GSTSplit(24800, 18, false)
	if tx+c+s+i != 24800 || c-s > 1 || tx != 21017 {
		t.Fatal(tx, c, s, i)
	}
	if tx, _, _, _ := GSTSplit(999, 0, false); tx != 999 {
		t.Fatal("zero rate keeps the amount taxable")
	}
}

func TestSchemesAndInterState(t *testing.T) {
	for _, c := range []struct{ buy, free, qty, want int64 }{{10, 1, 10, 0}, {10, 1, 11, 1}, {10, 1, 22, 2}, {10, 1, 21, 1}, {2, 1, 9, 3}, {0, 0, 50, 0}} {
		if got := SchemeFreeUnits(c.buy, c.free, c.qty); got != c.want {
			t.Fatalf("%+v got %d", c, got)
		}
	}
	price, free, amount := lineCharge(Variant{VariantID: "MVN-1", Price: 120, VariantSettings: VariantSettings{SchemeBuy: 10, SchemeFree: 1}}, map[string]float64{"MVN-1": 110}, 22)
	if price != 110 || free != 2 || amount != 220000 {
		t.Fatal(price, free, amount)
	}
	biz := BusinessProfileInput{GSTIN: "32ABCDE1234F1Z5", Address: BusinessAddress{State: "Kerala"}}
	if inter, _ := interState(biz, Customer{CustomerTerms: CustomerTerms{GSTIN: "33ABCDE1234F1Z5"}}); !inter {
		t.Fatal("Tamil Nadu GSTIN is inter-state")
	}
	if inter, place := interState(biz, Customer{CustomerTerms: CustomerTerms{State: "kerala"}}); inter || place != "kerala" {
		t.Fatal("same state is intra-state")
	}
	if inter, place := interState(biz, Customer{}); inter || place != "Kerala" {
		t.Fatal("unknown customer state is a local sale")
	}
	if !ValidGSTIN("32abcde1234f1z5") || ValidGSTIN("32ABCDE1234F1X5") || ValidGSTIN("") {
		t.Fatal("gstin validation")
	}
	if validateVariantSettings(VariantSettings{TaxRate: 7}) == nil || validateVariantSettings(VariantSettings{SchemeBuy: 10}) == nil || validateVariantSettings(VariantSettings{HSN: "22A1"}) == nil {
		t.Fatal("variant settings validation")
	}
}

func TestApplyInvoiceGST(t *testing.T) {
	inv := Invoice{}
	lines := []InvoiceLine{{VariantID: "MVN-1", Name: "5kg", Quantity: 1, Amount: 105}, {VariantID: "MVN-2", Name: "Cup", Quantity: 1, Amount: 118}}
	variants := map[string]Variant{"MVN-1": {VariantSettings: VariantSettings{HSN: "2201", TaxRate: 5}}, "MVN-2": {VariantSettings: VariantSettings{HSN: "4823", TaxRate: 18}}}
	applyInvoiceGST(&inv, lines, variants, BusinessProfileInput{}, Customer{})
	if inv.GST != nil {
		t.Fatal("no GSTIN means no tax breakup")
	}
	applyInvoiceGST(&inv, lines, variants, BusinessProfileInput{GSTIN: "32ABCDE1234F1Z5", Address: BusinessAddress{State: "Kerala"}}, Customer{})
	if inv.GST == nil || inv.GST.TaxableTotal != 200 || inv.GST.TaxTotal != 23 || inv.GST.CGST != 11.5 || lines[1].HSN != "4823" || lines[1].TaxableValue != 100 {
		t.Fatalf("%+v %+v", inv.GST, lines)
	}
}

func TestSupplierLedgerSettlesOldestBills(t *testing.T) {
	now := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	sup := Supplier{SupplierID: "SUP-1", CreditDays: 7}
	pos := []PurchaseOrder{{PONo: "PO/1", Receipts: []PurchaseReceipt{{ReceiptID: "GRN-1", Amount: 1000, ReceivedAt: now.AddDate(0, 0, -20)}, {ReceiptID: "GRN-2", Amount: 500, ReceivedAt: now.AddDate(0, 0, -3)}}}}
	l := buildSupplierLedger(sup, pos, []SupplierPayment{{PaymentID: "SPY-1", Amount: 600, Method: "bank", CreatedAt: now}}, []SupplierReturn{{ReturnID: "SRT-1", Amount: 100, CreatedAt: now}}, now)
	if l.Billed != 1500 || l.Paid != 600 || l.Returned != 100 || l.Balance != 800 {
		t.Fatalf("%+v", l)
	}
	if len(l.OpenBills) != 2 || l.OpenBills[0].Outstanding != 300 || l.OpenBills[0].DaysOverdue != 13 || l.Overdue != 300 || l.DueThisWeek != 500 || len(l.Entries) != 4 {
		t.Fatalf("%+v", l)
	}
}

func TestReceivableOverdue(t *testing.T) {
	now := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	c := Customer{CustomerID: "CUS-1", Name: "Sunrise", CustomerTerms: CustomerTerms{CreditDays: 10, CreditLimit: 1000}}
	state := ledgerState{Invoices: []Invoice{{InvoiceID: "INV-1", Total: 800, Status: "issued", Base: Base{CreatedAt: now.AddDate(0, 0, -15)}}, {InvoiceID: "INV-2", Total: 500, Status: "issued", Base: Base{CreatedAt: now.AddDate(0, 0, -2)}}}, Paid: map[string]int64{"INV-1": 30000}}
	r := receivableRow(c, state, now)
	if r.Outstanding != 1000 || r.Overdue != 500 || r.OldestDays != 5 || !r.OverLimit || len(r.OverdueBills) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestFefoBatchesAndReorder(t *testing.T) {
	today := time.Date(2026, 12, 1, 0, 0, 0, 0, tripTimezone)
	at := today.AddDate(0, 0, -10)
	batches := []Batch{{BatchNo: "LATE", ExpiryDate: "2027-06-01", Quantity: 50, CreatedAt: at}, {BatchNo: "SOON", ExpiryDate: "2026-12-10", Quantity: 30, CreatedAt: at}, {BatchNo: "NOEXP", Quantity: 20, CreatedAt: at}}
	st := fefoBatches(batches, 40, 60, today, 30)
	if len(st) != 2 || st[0].BatchNo != "LATE" || st[0].Remaining != 40 || st[1].BatchNo != "NOEXP" || st[1].Remaining != 20 {
		t.Fatalf("%+v", st)
	}
	st = fefoBatches([]Batch{{BatchNo: "A", ExpiryDate: "2026-11-30", Quantity: 10, CreatedAt: at}}, 0, 4, today, 30)
	if len(st) != 1 || st[0].Remaining != 4 || !st[0].Expired {
		t.Fatalf("on-hand caps batches: %+v", st)
	}
	if suggestReorder(50, 200, 10, 0) != 200 || suggestReorder(50, 0, 10, 20) != 70 || suggestReorder(5, 0, 20, 0) != 1 {
		t.Fatal("reorder suggestion")
	}
	needs, err := RecipeNeeds(Recipe{OutputQuantity: 2, Materials: []Item{{"MVN-P", 10}, {"MVN-C", 1}}}, 6)
	if err != nil || needs[0].Quantity != 30 || needs[1].Quantity != 3 {
		t.Fatal(needs, err)
	}
	if _, err := RecipeNeeds(Recipe{OutputQuantity: 4}, 6); err == nil {
		t.Fatal("must be a whole number of batches")
	}
}

func TestGSTR1GroupsAndZips(t *testing.T) {
	at := time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
	gst := func(cust string) *InvoiceGST {
		return &InvoiceGST{BusinessGSTIN: "32ABCDE1234F1Z5", CustomerGSTIN: cust, PlaceOfSupply: "Kerala"}
	}
	line := func(amount float64, rate float64, taxable float64, half float64) InvoiceLine {
		return InvoiceLine{VariantID: "MVN-1", Name: "5kg", Quantity: 1, Amount: amount, GSTLine: GSTLine{HSN: "2201", TaxRate: rate, TaxableValue: taxable, CGST: half, SGST: half}}
	}
	invoices := []Invoice{
		{InvoiceNo: "INV/1", CustomerID: "CUS-1", Status: "issued", Total: 105, GST: gst("32ZZZZZ9999Z1Z5"), Base: Base{CreatedAt: at}, Lines: []InvoiceLine{line(105, 5, 100, 2.5)}},
		{InvoiceNo: "INV/2", CustomerID: "CUS-2", Status: "issued", Total: 210, GST: gst(""), Base: Base{CreatedAt: at}, Lines: []InvoiceLine{line(105, 5, 100, 2.5), line(105, 5, 100, 2.5)}},
		{InvoiceNo: "INV/3", CustomerID: "CUS-2", Status: "issued", Total: 50, Base: Base{CreatedAt: at}},
	}
	returns := []CustomerReturn{{CreditNoteNo: "CN/1", InvoiceNo: "INV/2", CustomerID: "CUS-2", Amount: 105, GST: gst(""), CreatedAt: at, Lines: []CustomerReturnLine{{VariantID: "MVN-1", Quantity: 1, Amount: 105, GSTLine: GSTLine{TaxRate: 5, TaxableValue: 100, CGST: 2.5, SGST: 2.5}}}}}
	r := buildGSTR1("2026-12", "32ABCDE1234F1Z5", invoices, returns, map[string]Customer{"CUS-1": {Name: "Big Mart"}, "CUS-2": {Name: "Walk-in"}})
	if len(r.B2B) != 1 || r.B2B[0].CustomerName != "Big Mart" || len(r.B2CS) != 1 || r.B2CS[0].TaxableValue != 200 || r.B2CS[0].PlaceOfSupply != "Kerala" || r.B2CS[0].TaxRate != 5 {
		t.Fatalf("%+v", r)
	}
	if len(r.HSN) != 1 || r.HSN[0].Quantity != 3 || r.HSN[0].TaxableValue != 300 || len(r.CreditNotes) != 1 || r.TaxableTotal != 200 || r.TaxTotal != 10 || r.NonGSTCount != 1 {
		t.Fatalf("%+v", r)
	}
	data, err := GSTR1Zip(r)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) != 4 {
		t.Fatal("zip", err)
	}
}

func TestProfitDeductsReturns(t *testing.T) {
	now := time.Date(2026, 11, 20, 6, 0, 0, 0, time.UTC)
	f, _ := parseSalesFilters(map[string]string{"dateFrom": "2026-11-20", "dateTo": "2026-11-20"}, now)
	cost := 90.0
	a := newProfitAccumulator(f, map[string]Variant{"MVN-1": {VariantID: "MVN-1", Name: "5kg"}}, map[string]Product{})
	a.addInvoice(Invoice{Status: "issued", Base: Base{CreatedAt: now}, Lines: []InvoiceLine{{VariantID: "MVN-1", Quantity: 3, Amount: 360, UnitCost: &cost}}})
	a.addReturn(CustomerReturn{CreatedAt: now, Lines: []CustomerReturnLine{{VariantID: "MVN-1", Quantity: 1, Condition: "good", Amount: 120, UnitCost: 90}, {VariantID: "MVN-1", Quantity: 1, Condition: "damaged", Amount: 120, UnitCost: 90}}})
	r := a.result(nil, Page{1, 20}, Page{1, 31}, now)
	// Sales 360-240 = 120; cost 270-90 = 180 (damaged unit is a loss).
	if r.Summary.SalesAmount != 120 || r.Summary.CostOfGoodsSold != 180 || r.Summary.GrossProfit != -60 || r.Summary.ReturnsAmount != 240 || r.Summary.UnitsSold != 1 {
		t.Fatalf("%+v", r.Summary)
	}
}
