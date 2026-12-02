package api

import (
	"testing"
	"time"

	"harbor/internal/store"
)

func TestMongoPurchaseOrdersReceiptsCostAndProfit(t *testing.T) {
	c := testBackend(t)
	f := setupFixture(t, c)
	loc, variant := f.location.LocationID, f.variant.VariantID
	sup := must[store.Supplier](t, c, "POST", "/api/v1/suppliers", store.SupplierInput{Name: "Kerala Ice Works", Phone: "9000000010"}, 201)

	// Distribution needs a supplier; selling price cannot exceed MRP.
	line := store.PurchaseLineInput{VariantID: variant, Quantity: 10, UnitCost: 90, MRP: 130, SellingPrice: 125}
	wantError(t, c, "POST", "/api/v1/purchase-orders", store.PurchaseOrderInput{StockType: store.StockDistribution, Lines: []store.PurchaseLineInput{line}}, 400, "VALIDATION_ERROR")
	wantError(t, c, "POST", "/api/v1/purchase-orders", store.PurchaseOrderInput{StockType: store.StockDistribution, SupplierID: sup.SupplierID, Lines: []store.PurchaseLineInput{{VariantID: variant, Quantity: 1, UnitCost: 1, MRP: 100, SellingPrice: 101}}}, 400, "VALIDATION_ERROR")

	po := must[store.PurchaseOrder](t, c, "POST", "/api/v1/purchase-orders", store.PurchaseOrderInput{StockType: store.StockDistribution, SupplierID: sup.SupplierID, LocationID: loc, Lines: []store.PurchaseLineInput{line}}, 201)
	if po.Status != store.POOrdered || po.Total != 900 || po.SupplierName != "Kerala Ice Works" || stockAt(t, c, loc, variant) != 0 {
		t.Fatal("created PO must not move stock", po)
	}
	// Edit before any receipt.
	line.Quantity = 12
	po = must[store.PurchaseOrder](t, c, "PUT", "/api/v1/purchase-orders/"+po.PurchaseOrderID, store.PurchaseOrderInput{StockType: store.StockDistribution, SupplierID: sup.SupplierID, LocationID: loc, Lines: []store.PurchaseLineInput{line}}, 200)
	if po.Total != 1080 {
		t.Fatal(po)
	}
	// Partial delivery, then over-receipt is rejected.
	po = must[store.PurchaseOrder](t, c, "POST", "/api/v1/purchase-orders/"+po.PurchaseOrderID+"/receive", store.PurchaseReceiveInput{Items: []store.Item{{VariantID: variant, Quantity: 4}}, Note: "First truck"}, 200)
	if po.Status != store.POPartiallyReceived || po.Lines[0].ReceivedQuantity != 4 || po.ReceivedAmount != 360 || len(po.Receipts) != 1 || stockAt(t, c, loc, variant) != 4 {
		t.Fatal(po)
	}
	wantError(t, c, "POST", "/api/v1/purchase-orders/"+po.PurchaseOrderID+"/receive", store.PurchaseReceiveInput{Items: []store.Item{{VariantID: variant, Quantity: 9}}}, 409, "RECEIPT_EXCEEDS_ORDER")
	wantError(t, c, "PUT", "/api/v1/purchase-orders/"+po.PurchaseOrderID, store.PurchaseOrderInput{StockType: store.StockDistribution, SupplierID: sup.SupplierID, Lines: []store.PurchaseLineInput{line}}, 409, "PURCHASE_NOT_EDITABLE")
	v := must[store.List[store.Variant]](t, c, "GET", "/api/v1/variants?variantId="+variant, nil, 200).Items[0]
	if v.CostPrice != 90 || v.MRP != 130 || v.Price != 125 {
		t.Fatal("variant prices after receipt", v)
	}
	// Receive the rest with an empty item list.
	po = must[store.PurchaseOrder](t, c, "POST", "/api/v1/purchase-orders/"+po.PurchaseOrderID+"/receive", store.PurchaseReceiveInput{}, 200)
	if po.Status != store.POReceived || stockAt(t, c, loc, variant) != 12 {
		t.Fatal(po)
	}
	wantError(t, c, "POST", "/api/v1/purchase-orders/"+po.PurchaseOrderID+"/cancel", store.PurchaseCancelInput{Reason: "late"}, 409, "PURCHASE_NOT_OPEN")

	// Production stock entry received immediately blends the average cost.
	prod := must[store.PurchaseOrder](t, c, "POST", "/api/v1/purchase-orders", store.PurchaseOrderInput{StockType: store.StockProduction, LocationID: loc, ReceiveNow: true, Lines: []store.PurchaseLineInput{{VariantID: variant, Quantity: 12, UnitCost: 70}}}, 201)
	if prod.Status != store.POReceived || stockAt(t, c, loc, variant) != 24 {
		t.Fatal(prod)
	}
	v = must[store.List[store.Variant]](t, c, "GET", "/api/v1/variants?variantId="+variant, nil, 200).Items[0]
	if v.CostPrice != 80 || v.Price != 125 {
		t.Fatal("weighted average", v)
	}
	moves := must[store.List[store.Movement]](t, c, "GET", "/api/v1/stockMovements?kind=purchaseReceipt", nil, 200)
	if moves.Total != 3 {
		t.Fatal(moves)
	}

	// Cancel vs short-close.
	open := must[store.PurchaseOrder](t, c, "POST", "/api/v1/purchase-orders", store.PurchaseOrderInput{StockType: store.StockDistribution, SupplierID: sup.SupplierID, Lines: []store.PurchaseLineInput{{VariantID: variant, Quantity: 5, UnitCost: 90}}}, 201)
	wantError(t, c, "POST", "/api/v1/purchase-orders/"+open.PurchaseOrderID+"/receive", store.PurchaseReceiveInput{}, 400, "VALIDATION_ERROR")
	if got := must[store.PurchaseOrder](t, c, "POST", "/api/v1/purchase-orders/"+open.PurchaseOrderID+"/cancel", store.PurchaseCancelInput{Reason: "Not needed"}, 200); got.Status != store.POCancelled {
		t.Fatal(got)
	}
	short := must[store.PurchaseOrder](t, c, "POST", "/api/v1/purchase-orders", store.PurchaseOrderInput{StockType: store.StockDistribution, SupplierID: sup.SupplierID, LocationID: loc, Lines: []store.PurchaseLineInput{{VariantID: variant, Quantity: 5, UnitCost: 80}}}, 201)
	must[store.PurchaseOrder](t, c, "POST", "/api/v1/purchase-orders/"+short.PurchaseOrderID+"/receive", store.PurchaseReceiveInput{Items: []store.Item{{VariantID: variant, Quantity: 1}}}, 200)
	if got := must[store.PurchaseOrder](t, c, "POST", "/api/v1/purchase-orders/"+short.PurchaseOrderID+"/cancel", store.PurchaseCancelInput{Reason: "Supplier short"}, 200); got.Status != store.POClosed {
		t.Fatal(got)
	}
	list := must[store.List[store.PurchaseOrder]](t, c, "GET", "/api/v1/purchase-orders?stockType=distribution&status=closed", nil, 200)
	if list.Total != 1 || list.Items[0].PurchaseOrderID != short.PurchaseOrderID {
		t.Fatal(list)
	}

	// Sell 2 units: invoice snapshots cost 80 per unit (25 on hand after short-close).
	f.deliver(t, f.customer.CustomerID, 2, 0)
	now := time.Now().UTC().Add(5*time.Hour + 30*time.Minute)
	path := "/api/v1/analytics/profit?dateFrom=" + now.AddDate(0, 0, -1).Format("2006-01-02") + "&dateTo=" + now.AddDate(0, 0, 1).Format("2006-01-02")
	report := must[store.ProfitReport](t, c, "GET", path, nil, 200)
	s := report.Summary
	if s.SalesAmount != 250 || s.CostOfGoodsSold != 160 || s.GrossProfit != 90 || s.UncostedUnits != 0 || s.EstimatedUnits != 0 {
		t.Fatal(s)
	}
	if report.Purchases.Production != 840 || report.Purchases.Distribution != 1160 || report.Stock.OnHandQuantity != 23 {
		t.Fatal(report.Purchases, report.Stock)
	}

	// Costs stay private: riders see costPrice 0 and cannot reach purchasing or profit.
	rider := loginAs(t, c, "driver")
	if rv := must[store.List[store.Variant]](t, rider, "GET", "/api/v1/variants?variantId="+variant, nil, 200).Items[0]; rv.CostPrice != 0 {
		t.Fatal("cost leaked to rider")
	}
	wantError(t, rider, "GET", path, nil, 403, "FORBIDDEN")
	wantError(t, rider, "GET", "/api/v1/purchase-orders", nil, 403, "FORBIDDEN")
	foreign, _ := signupBusiness(t, c, "purchaseforeign", "Another business")
	wantError(t, foreign, "GET", "/api/v1/purchase-orders/"+po.PurchaseOrderID, nil, 404, "NOT_FOUND")
	if other := must[store.List[store.PurchaseOrder]](t, foreign, "GET", "/api/v1/purchase-orders", nil, 200); other.Total != 0 {
		t.Fatal("cross-business purchase orders", other)
	}
}
