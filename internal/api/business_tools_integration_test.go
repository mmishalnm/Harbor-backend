package api

import (
	"strings"
	"testing"
	"time"

	"harbor/internal/store"
)

func TestMongoBusinessToolsEndToEnd(t *testing.T) {
	c := testBackend(t)
	f := setupFixture(t, c)
	v, loc := f.variant.VariantID, f.location.LocationID
	ist := time.Now().UTC().Add(5*time.Hour + 30*time.Minute)
	today := ist.Format("2006-01-02")

	// 1. GST identity and item settings.
	account := must[store.BusinessAccount](t, c, "GET", "/api/v1/account", nil, 200)
	profile := account.BusinessProfileInput
	profile.GSTIN, profile.Address.State, profile.Address.Country = "32ABCDE1234F1Z5", "Kerala", "IN"
	wantError(t, c, "PUT", "/api/v1/account", store.BusinessProfileInput{BusinessName: "x", GSTIN: "BAD"}, 400, "VALIDATION_ERROR")
	must[store.BusinessAccount](t, c, "PUT", "/api/v1/account", profile, 200)
	must[store.Variant](t, c, "PUT", "/api/v1/variants/"+v+"/settings", store.VariantSettings{HSN: "2201", TaxRate: 5, SchemeBuy: 10, SchemeFree: 1, ReorderLevel: 50, ReorderQuantity: 100}, 200)

	// 2. Stock in with a batch, from a supplier on 7-day credit.
	sup := must[store.Supplier](t, c, "POST", "/api/v1/suppliers", store.SupplierInput{Name: "Ice Works", CreditDays: 7}, 201)
	po := must[store.PurchaseOrder](t, c, "POST", "/api/v1/purchase-orders", store.PurchaseOrderInput{StockType: store.StockDistribution, SupplierID: sup.SupplierID, LocationID: loc, ReceiveNow: true, Lines: []store.PurchaseLineInput{{VariantID: v, Quantity: 30, UnitCost: 90, BatchNo: "B1", ExpiryDate: ist.AddDate(0, 0, 10).Format("2006-01-02")}}}, 201)

	// 3. Price list, customer GST and credit limit.
	pl := must[store.PriceList](t, c, "POST", "/api/v1/priceLists", store.PriceListInput{Name: "Wholesale", Prices: []store.PriceListPrice{{VariantID: v, Price: 110}}}, 201)
	terms := store.CustomerTerms{GSTIN: "32ZZZZZ9999Z1Z5", State: "Kerala", CreditLimit: 1000, CreditDays: 15, PriceListID: pl.PriceListID}
	must[store.Customer](t, c, "PUT", "/api/v1/customers/"+f.customer.CustomerID, store.CustomerInput{Name: "Sunrise Stores", CustomerTerms: terms}, 200)
	order := store.OrderInput{CustomerID: f.customer.CustomerID, Source: "phone", Items: []store.Item{{VariantID: v, Quantity: 11}}}
	wantError(t, c, "POST", "/api/v1/orders", order, 409, "CREDIT_LIMIT_EXCEEDED")
	wantError(t, loginAs(t, c, "driver"), "POST", "/api/v1/orders", store.OrderInput{CustomerID: f.customer.CustomerID, Source: "phone", Items: order.Items, OverrideCreditLimit: true}, 409, "CREDIT_LIMIT_EXCEEDED")
	terms.CreditLimit = 5000
	must[store.Customer](t, c, "PUT", "/api/v1/customers/"+f.customer.CustomerID, store.CustomerInput{Name: "Sunrise Stores", CustomerTerms: terms}, 200)

	// 4. Deliver 11 with 10+1 scheme at the wholesale price: bills 10 x 110 incl. 5% GST.
	closed, _ := f.deliver(t, f.customer.CustomerID, 11, 0)
	inv := closed.Invoice
	if inv.Total != 1100 || inv.Lines[0].FreeQuantity != 1 || inv.Lines[0].UnitPrice != 110 || inv.GST == nil || inv.GST.TaxableTotal != 1047.62 || inv.GST.CGST+inv.GST.SGST != 52.38 || inv.GST.InterState {
		t.Fatalf("invoice %+v gst %+v", inv, inv.GST)
	}

	// 5. Customer returns 2 good units: credit note at the net paid price.
	ret := must[store.CustomerReturn](t, c, "POST", "/api/v1/customerReturns", store.CustomerReturnInput{InvoiceID: inv.InvoiceID, LocationID: loc, Reason: "Leaking", Items: []store.CustomerReturnItem{{VariantID: v, Quantity: 2, Condition: "good"}}}, 201)
	if ret.Amount != 200 || !strings.HasPrefix(ret.CreditNoteNo, "CN/") || stockAt(t, c, loc, v) != 21 {
		t.Fatal(ret, stockAt(t, c, loc, v))
	}
	wantError(t, c, "POST", "/api/v1/customerReturns", store.CustomerReturnInput{InvoiceID: inv.InvoiceID, LocationID: loc, Reason: "x", Items: []store.CustomerReturnItem{{VariantID: v, Quantity: 10, Condition: "good"}}}, 409, "RETURN_EXCEEDS_INVOICE")
	recv := must[store.ReceivablesReport](t, c, "GET", "/api/v1/receivables", nil, 200)
	if recv.TotalOutstanding != 900 || recv.TotalOverdue != 0 {
		t.Fatal(recv)
	}

	// 6. Supplier payables: pay part, return 5 units.
	must[store.SupplierPayment](t, c, "POST", "/api/v1/suppliers/"+sup.SupplierID+"/payments", store.SupplierPaymentInput{Amount: 1000, Method: "bank", Reference: "UTR1"}, 201)
	must[store.SupplierReturn](t, c, "POST", "/api/v1/purchase-orders/"+po.PurchaseOrderID+"/returns", store.SupplierReturnInput{LocationID: loc, Reason: "Damaged", Items: []store.Item{{VariantID: v, Quantity: 5}}}, 201)
	ledger := must[store.SupplierLedger](t, c, "GET", "/api/v1/suppliers/"+sup.SupplierID+"/ledger", nil, 200)
	if ledger.Billed != 2700 || ledger.Paid != 1000 || ledger.Returned != 450 || ledger.Balance != 1250 || ledger.DueThisWeek != 1250 {
		t.Fatal(ledger)
	}
	if pay := must[store.PayablesReport](t, c, "GET", "/api/v1/payables", nil, 200); pay.TotalBalance != 1250 {
		t.Fatal(pay)
	}

	// 7. Production: 1 box = 2 x 5kg, plus 30 labour per run.
	product := must[store.Product](t, c, "POST", "/api/v1/products", store.ProductInput{Name: "Gift box"}, 201)
	box := must[store.Variant](t, c, "POST", "/api/v1/variants", store.VariantInput{ProductID: product.ProductID, Name: "Box", Price: 300}, 201)
	wantError(t, c, "POST", "/api/v1/productionRuns", store.ProductionRunInput{VariantID: box.VariantID, Quantity: 3, LocationID: loc}, 409, "RECIPE_REQUIRED")
	must[store.Recipe](t, c, "PUT", "/api/v1/variants/"+box.VariantID+"/recipe", store.RecipeInput{OutputQuantity: 1, Materials: []store.Item{{VariantID: v, Quantity: 2}}}, 200)
	run := must[store.ProductionRun](t, c, "POST", "/api/v1/productionRuns", store.ProductionRunInput{VariantID: box.VariantID, Quantity: 3, LocationID: loc, ExtraCost: 30}, 201)
	if run.MaterialCost != 540 || run.UnitCost != 190 || stockAt(t, c, loc, v) != 10 || stockAt(t, c, loc, box.VariantID) != 3 {
		t.Fatal(run)
	}

	// 8. Low stock and expiry.
	low := must[store.List[store.LowStockRow]](t, c, "GET", "/api/v1/inventory/low-stock", nil, 200)
	if low.Total != 1 || low.Items[0].VariantID != v || low.Items[0].SuggestedQuantity != 100 {
		t.Fatal(low)
	}
	exp := must[store.ExpiryReport](t, c, "GET", "/api/v1/inventory/expiry?withinDays=30&atRiskOnly=true", nil, 200)
	if exp.Total != 1 || exp.Items[0].PickFirst == nil || exp.Items[0].PickFirst.BatchNo != "B1" || exp.NearExpiryQty == 0 {
		t.Fatal(exp)
	}

	// 9. Expenses reduce net profit.
	must[store.Expense](t, c, "POST", "/api/v1/expenses", store.ExpenseInput{Category: "fuel", Amount: 300, Method: "cash", SpentOn: today}, 201)
	wantError(t, c, "POST", "/api/v1/expenses", store.ExpenseInput{Category: "salary", Amount: 100, Method: "cash", SpentOn: today}, 400, "VALIDATION_ERROR")
	salary := must[store.Expense](t, c, "POST", "/api/v1/expenses", store.ExpenseInput{Category: "salary", Amount: 100, Method: "bank", SpentOn: today, StaffID: f.driver.UserID, VehicleID: "VEH-ignored"}, 201)
	if salary.StaffID != f.driver.UserID || salary.VehicleID != "" {
		t.Fatal(salary)
	}
	if paid := must[store.List[store.Expense]](t, c, "GET", "/api/v1/expenses?staffId="+f.driver.UserID, nil, 200); paid.Total != 1 {
		t.Fatal(paid)
	}
	profit := must[store.ProfitReport](t, c, "GET", "/api/v1/analytics/profit?dateFrom="+today+"&dateTo="+today, nil, 200)
	if profit.Summary.ReturnsAmount != 200 || profit.Summary.Expenses != 400 || profit.Summary.NetProfit != profit.Summary.GrossProfit-400 || profit.Expenses["fuel"] != 300 || profit.Expenses["salary"] != 100 {
		t.Fatal(profit.Summary)
	}
	sales := must[store.SalesAnalytics](t, c, "GET", "/api/v1/analytics/sales?dateFrom="+today+"&dateTo="+today, nil, 200)
	if sales.Collections == nil || sales.Collections.Total != 0 {
		t.Fatal("credit notes must not count as collections", sales.Collections)
	}

	// 10. GSTR-1.
	g := must[store.GSTR1Report](t, c, "GET", "/api/v1/reports/gstr1?month="+ist.Format("2006-01"), nil, 200)
	if len(g.B2B) != 1 || g.B2B[0].CustomerGSTIN != "32ZZZZZ9999Z1Z5" || len(g.CreditNotes) != 1 || len(g.HSN) != 1 {
		t.Fatal(g)
	}
	zip := must[store.LedgerDocument](t, c, "GET", "/api/v1/reports/gstr1/export?month="+ist.Format("2006-01"), nil, 200)
	if zip.MIMEType != "application/zip" || len(zip.Data) < 100 {
		t.Fatal(zip.FileName)
	}
}
