package store

import (
	"bytes"
	"testing"
	"time"
)

func TestInvoicePDFHeaderPagesAndCancelled(t *testing.T) {
	inv := Invoice{InvoiceNo: "INV/26-27/00001", OrderID: "ORD-000001", Subtotal: 9000, DiscountAmount: 900, Discount: &Discount{Type: "percentage", Value: 10, Code: "WELCOME10"}, Total: 8100, Status: "issued", Base: Base{CreatedAt: time.Now()}, GST: &InvoiceGST{BusinessGSTIN: "32ABCDE1234F1Z5", CustomerGSTIN: "33ABCDE1234F1Z5", PlaceOfSupply: "Tamil Nadu", InterState: true, TaxableTotal: 7714.29, IGST: 385.71, TaxTotal: 385.71}}
	for i := 0; i < 60; i++ {
		inv.Lines = append(inv.Lines, InvoiceLine{Name: "Packaged ice 5kg with a very long descriptive name", Quantity: 1, UnitPrice: 150, Subtotal: 150, DiscountAmount: 15, Amount: 135, FreeQuantity: 1, GSTLine: GSTLine{HSN: "2201", TaxRate: 5}})
	}
	sheet := InvoiceSheet{Invoice: inv, Business: BusinessProfileInput{BusinessName: "Arun Frozen Foods", BusinessPhone: "9000000001", Address: BusinessAddress{Line1: "Main Road", City: "Thrissur"}}, Customer: Customer{Name: "Sunrise Stores"}, Paid: 3000, GeneratedAt: time.Now()}
	pdf, err := renderInvoicePDF(sheet)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(pdf, []byte("%PDF-")) || bytes.Count(pdf, []byte("/Type /Page")) < 3 {
		t.Fatal("invalid/missing PDF pages", len(pdf))
	}
	sheet.Invoice.Status, sheet.Invoice.CancelReason, sheet.Invoice.Lines = "cancelled", "Entered in error", inv.Lines[:1]
	if pdf, err := renderInvoicePDF(sheet); err != nil || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		t.Fatal("cancelled invoice", err)
	}
}
