package api

import (
	"net/http"
	"strconv"

	"harbor/internal/apperr"
	"harbor/internal/store"
)

// registerPurchasing adds suppliers, purchase orders / stock entries and the
// profit report. Costs are business-sensitive, so every route is admin/manager.
func (s *Server) registerPurchasing() {
	s.add("POST", "/api/v1/suppliers", admins, 201, body(func(a store.Actor, r *http.Request, in store.SupplierInput) (any, error) {
		return s.Store.CreateSupplier(r.Context(), a, in)
	}))
	s.add("POST", "/api/v1/purchase-orders", admins, 201, body(func(a store.Actor, r *http.Request, in store.PurchaseOrderInput) (any, error) {
		return s.Store.CreatePurchaseOrder(r.Context(), a, in)
	}))
	s.add("GET", "/api/v1/purchase-orders", admins, 200, func(a store.Actor, r *http.Request) (any, error) {
		p, err := pagination(r)
		if err != nil {
			return nil, err
		}
		f := map[string]string{}
		for _, key := range []string{"status", "stockType", "supplierId", "dateFrom", "dateTo"} {
			f[key] = r.URL.Query().Get(key)
		}
		return s.Store.ListResources(r.Context(), a, "purchaseOrders", p, f)
	})
	s.add("GET", "/api/v1/purchase-orders/{id}", admins, 200, func(a store.Actor, r *http.Request) (any, error) {
		return s.Store.GetPurchaseOrder(r.Context(), a, r.PathValue("id"))
	})
	s.add("PUT", "/api/v1/purchase-orders/{id}", admins, 200, body(func(a store.Actor, r *http.Request, in store.PurchaseOrderInput) (any, error) {
		return s.Store.UpdatePurchaseOrder(r.Context(), a, r.PathValue("id"), in)
	}))
	s.add("POST", "/api/v1/purchase-orders/{id}/receive", admins, 200, body(func(a store.Actor, r *http.Request, in store.PurchaseReceiveInput) (any, error) {
		return s.Store.ReceivePurchaseOrder(r.Context(), a, r.PathValue("id"), in)
	}))
	s.add("POST", "/api/v1/purchase-orders/{id}/cancel", admins, 200, body(func(a store.Actor, r *http.Request, in store.PurchaseCancelInput) (any, error) {
		return s.Store.CancelPurchaseOrder(r.Context(), a, r.PathValue("id"), in)
	}))
	s.add("GET", "/api/v1/analytics/profit", admins, 200, func(a store.Actor, r *http.Request) (any, error) {
		p, err := pagination(r)
		if err != nil {
			return nil, err
		}
		trend := store.Page{Page: 1, Limit: 31}
		for key, ptr := range map[string]*int{"trendPage": &trend.Page, "trendLimit": &trend.Limit} {
			if value := r.URL.Query().Get(key); value != "" {
				n, err := strconv.Atoi(value)
				if err != nil {
					return nil, apperr.Validation("trendPage and trendLimit must be integers")
				}
				*ptr = n
			}
		}
		filters := map[string]string{}
		for _, key := range []string{"dateFrom", "dateTo", "productId", "variantId", "groupBy"} {
			filters[key] = r.URL.Query().Get(key)
		}
		return s.Store.ProfitReport(r.Context(), a, filters, p, trend)
	})
}
