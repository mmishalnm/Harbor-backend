package api

import (
	"testing"

	"harbor/internal/store"
)

func TestMongoPlatformResetsBusinessDataKeepingOwner(t *testing.T) {
	c := testBackend(t)
	biz, signup := signupBusiness(t, c, "resetowner", "Reset Foods")
	id := signup.Account.AccountID
	f := setupFixture(t, biz, "reset")
	must[store.Movement](t, biz, "POST", "/api/v1/stock/receive", store.ReceiveInput{LocationID: f.location.LocationID, VariantID: f.variant.VariantID, Quantity: 5}, 201)
	f.deliver(t, f.customer.CustomerID, 2, 100)
	sup := must[store.Supplier](t, biz, "POST", "/api/v1/suppliers", store.SupplierInput{Name: "Supplier"}, 201)
	must[store.PurchaseOrder](t, biz, "POST", "/api/v1/purchase-orders", store.PurchaseOrderInput{StockType: store.StockDistribution, SupplierID: sup.SupplierID, Lines: []store.PurchaseLineInput{{VariantID: f.variant.VariantID, Quantity: 3, UnitCost: 50}}}, 201)
	// Another business must be untouched.
	keep := must[store.Product](t, c, "POST", "/api/v1/products", store.ProductInput{Name: "Untouched"}, 201)

	path := "/api/v1/platform/businesses/" + id + "/reset"
	wantError(t, biz, "POST", path, store.BusinessResetInput{ConfirmBusinessName: "Reset Foods", Reason: "x"}, 403, "FORBIDDEN")
	owner := loginAs(t, c, "platformowner")
	wantError(t, owner, "POST", path, store.BusinessResetInput{ConfirmBusinessName: "Wrong name", Reason: "Fresh start"}, 400, "VALIDATION_ERROR")
	wantError(t, owner, "POST", path, store.BusinessResetInput{ConfirmBusinessName: "Reset Foods"}, 400, "VALIDATION_ERROR")
	wantError(t, owner, "POST", "/api/v1/platform/businesses/ACC-999999/reset", store.BusinessResetInput{ConfirmBusinessName: "Reset Foods", Reason: "x"}, 404, "NOT_FOUND")

	result := must[store.BusinessResetResult](t, owner, "POST", path, store.BusinessResetInput{ConfirmBusinessName: "reset foods", Reason: "Customer asked for a fresh start"}, 200)
	if result.OwnerUserID != signup.User.UserID || result.UsersDeleted != 1 || result.Deleted["products"] != 1 || result.Deleted["invoices"] != 1 || result.Deleted["purchaseOrders"] != 1 || result.TotalDeleted == 0 {
		t.Fatal(result)
	}
	// Owner keeps working with the same token; everything else is gone.
	for _, resource := range []string{"products", "variants", "warehouses", "locations", "customers", "orders", "trips", "stocks", "stockMovements", "invoices", "payments", "suppliers"} {
		if rows := must[store.List[map[string]any]](t, biz, "GET", "/api/v1/"+resource, nil, 200); rows.Total != 0 {
			t.Fatalf("%s not reset: %d", resource, rows.Total)
		}
	}
	if users := must[store.List[store.User]](t, biz, "GET", "/api/v1/users", nil, 200); users.Total != 1 || users.Items[0].UserID != signup.User.UserID {
		t.Fatal(users)
	}
	if access := must[store.SubscriptionAccess](t, biz, "GET", "/api/v1/subscription", nil, 200); !access.HasAccess {
		t.Fatal("subscription lost", access)
	}
	if code, _ := biz.call("POST", "/api/v1/auth/login", map[string]string{"username": "resetdriver", "password": "Integration-password-123"}); code != 401 {
		t.Fatalf("deleted rider can still log in: %d", code)
	}
	// Deleted usernames are free again and new records work.
	createUser(t, biz, "resetdriver", store.DeliveryPartner)
	must[store.Product](t, biz, "POST", "/api/v1/products", store.ProductInput{Name: "Fresh"}, 201)
	if other := must[store.List[store.Product]](t, c, "GET", "/api/v1/products?productId="+keep.ProductID, nil, 200); other.Total != 1 {
		t.Fatal("other business data was deleted")
	}
	list := must[store.List[store.BusinessRegistration]](t, owner, "GET", "/api/v1/platform/businesses", nil, 200)
	for _, b := range list.Items {
		if b.AccountID == id && (b.DataResetAt == nil || b.ResetInProgress) {
			t.Fatal("reset status not shown", b)
		}
	}
}
