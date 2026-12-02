package api

import (
	"bytes"
	"strings"
	"testing"

	"harbor/internal/store"
)

func TestMongoInvoicePDFForDeliveryAndPickup(t *testing.T) {
	c := testBackend(t)
	f := setupFixture(t, c)
	must[store.Movement](t, c, "POST", "/api/v1/stock/receive", store.ReceiveInput{LocationID: f.location.LocationID, VariantID: f.variant.VariantID, Quantity: 10}, 201)
	closed, _ := f.deliver(t, f.customer.CustomerID, 2, 100)
	path := "/api/v1/invoices/" + closed.Invoice.InvoiceID + "/export"
	doc := must[store.LedgerDocument](t, c, "GET", path, nil, 200)
	if doc.MIMEType != "application/pdf" || !bytes.HasPrefix(doc.Data, []byte("%PDF-")) || doc.FileName != strings.ReplaceAll(closed.Invoice.InvoiceNo, "/", "-")+".pdf" {
		t.Fatal(doc.FileName, doc.MIMEType, len(doc.Data))
	}
	// The rider who delivered can share it; unassigned warehouse staff cannot.
	must[store.LedgerDocument](t, loginAs(t, c, "driver"), "GET", path, nil, 200)
	createUser(t, c, "invoicestaff", store.WarehouseStaff)
	wantError(t, loginAs(t, c, "invoicestaff"), "GET", path, nil, 403, "FORBIDDEN")

	// Customer pickup invoice.
	order := must[store.Order](t, c, "POST", "/api/v1/orders", store.OrderInput{CustomerID: f.customer.CustomerID, Source: "counter", FulfillmentType: "customerPickup", PickupLocationID: f.location.LocationID, Items: []store.Item{{VariantID: f.variant.VariantID, Quantity: 1}}}, 201)
	if order.Amount == nil || order.Amount.Total != 120 {
		t.Fatal("pickup order amount", order.Amount)
	}
	collected := must[store.CustomerCollectionResult](t, c, "POST", "/api/v1/orders/"+order.OrderID+"/collect", store.CustomerCollectionInput{Items: order.Items, CollectedAmount: 120, PaymentMethod: "cash"}, 200)
	pickup := must[store.LedgerDocument](t, c, "GET", "/api/v1/invoices/"+collected.Invoice.InvoiceID+"/export", nil, 200)
	if !bytes.HasPrefix(pickup.Data, []byte("%PDF-")) {
		t.Fatal("pickup invoice pdf")
	}
	foreign, _ := signupBusiness(t, c, "invoiceforeign", "Another business")
	wantError(t, foreign, "GET", path, nil, 404, "NOT_FOUND")
}
