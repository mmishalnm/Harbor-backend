package store

import "testing"

func TestOrderAmountMatchesInvoiceDiscountRules(t *testing.T) {
	variants := map[string]Variant{"MVN-1": {VariantID: "MVN-1", Name: "5kg", Price: 120}, "MVN-2": {VariantID: "MVN-2", Name: "2.5kg", Price: 65.05}}
	items := []Item{{"MVN-1", 3}, {"MVN-2", 2}}
	plain := orderAmount(Order{Status: "open", Items: items}, variants, nil)
	if plain.Subtotal != 490.1 || plain.DiscountAmount != 0 || plain.Total != 490.1 || len(plain.Lines) != 2 || plain.Lines[1].Amount != 130.1 {
		t.Fatalf("%+v", plain)
	}
	pct := orderAmount(Order{Status: "open", Items: items, Discount: &Discount{Type: "percentage", Value: 10}}, variants, nil)
	if pct.DiscountAmount != 49.01 || pct.Total != 441.09 {
		t.Fatalf("%+v", pct)
	}
	fixed := orderAmount(Order{Status: "assigned", Items: items, Discount: &Discount{Type: "fixed", Value: 1000}}, variants, nil)
	if fixed.DiscountAmount != 490.1 || fixed.Total != 0 {
		t.Fatalf("fixed discount is capped at the subtotal: %+v", fixed)
	}
	if orderAmount(Order{Status: "collected", Items: items}, variants, nil) != nil {
		t.Fatal("closed orders are charged by their invoice")
	}
}

func TestInvoiceFileName(t *testing.T) {
	for in, want := range map[string]string{"INV/26-27/00001": "INV-26-27-00001.pdf", "": "Invoice.pdf", "../x": "x.pdf"} {
		if got := invoiceFileName(in); got != want {
			t.Fatalf("%q: %q want %q", in, got, want)
		}
	}
}
