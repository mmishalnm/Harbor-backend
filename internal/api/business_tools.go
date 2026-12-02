package api

import (
	"net/http"
	"strconv"

	"harbor/internal/apperr"
	"harbor/internal/store"
)

// registerBusinessTools adds GST, payables, returns, pricing, credit control,
// production, expenses, stock alerts and batches.
func (s *Server) registerBusinessTools() {
	s.add("PUT", "/api/v1/customers/{id}", admins, 200, body(func(a store.Actor, r *http.Request, in store.CustomerInput) (any, error) {
		return s.Store.UpdateCustomer(r.Context(), a, r.PathValue("id"), in)
	}))
	s.add("PUT", "/api/v1/variants/{id}/settings", admins, 200, body(func(a store.Actor, r *http.Request, in store.VariantSettings) (any, error) {
		return s.Store.SetVariantSettings(r.Context(), a, r.PathValue("id"), in)
	}))
	s.add("POST", "/api/v1/priceLists", admins, 201, body(func(a store.Actor, r *http.Request, in store.PriceListInput) (any, error) {
		return s.Store.SavePriceList(r.Context(), a, "", in)
	}))
	s.add("PUT", "/api/v1/priceLists/{id}", admins, 200, body(func(a store.Actor, r *http.Request, in store.PriceListInput) (any, error) {
		return s.Store.SavePriceList(r.Context(), a, r.PathValue("id"), in)
	}))
	s.add("GET", "/api/v1/receivables", admins, 200, func(a store.Actor, r *http.Request) (any, error) {
		p, err := pagination(r)
		if err != nil {
			return nil, err
		}
		return s.Store.Receivables(r.Context(), a, p, r.URL.Query().Get("overdueOnly") == "true")
	})
	s.add("GET", "/api/v1/payables", admins, 200, func(a store.Actor, r *http.Request) (any, error) {
		p, err := pagination(r)
		if err != nil {
			return nil, err
		}
		return s.Store.Payables(r.Context(), a, p)
	})
	s.add("GET", "/api/v1/suppliers/{id}/ledger", admins, 200, func(a store.Actor, r *http.Request) (any, error) {
		return s.Store.GetSupplierLedger(r.Context(), a, r.PathValue("id"))
	})
	s.add("POST", "/api/v1/suppliers/{id}/payments", admins, 201, body(func(a store.Actor, r *http.Request, in store.SupplierPaymentInput) (any, error) {
		return s.Store.PaySupplier(r.Context(), a, r.PathValue("id"), in)
	}))
	s.add("POST", "/api/v1/purchase-orders/{id}/returns", admins, 201, body(func(a store.Actor, r *http.Request, in store.SupplierReturnInput) (any, error) {
		return s.Store.ReturnToSupplier(r.Context(), a, r.PathValue("id"), in)
	}))
	s.add("POST", "/api/v1/customerReturns", admins, 201, body(func(a store.Actor, r *http.Request, in store.CustomerReturnInput) (any, error) {
		return s.Store.ReturnFromCustomer(r.Context(), a, in)
	}))
	s.add("POST", "/api/v1/expenses", admins, 201, body(func(a store.Actor, r *http.Request, in store.ExpenseInput) (any, error) {
		return s.Store.RecordExpense(r.Context(), a, in)
	}))
	s.add("PUT", "/api/v1/variants/{id}/recipe", admins, 200, body(func(a store.Actor, r *http.Request, in store.RecipeInput) (any, error) {
		return s.Store.SaveRecipe(r.Context(), a, r.PathValue("id"), in)
	}))
	s.add("POST", "/api/v1/productionRuns", admins, 201, body(func(a store.Actor, r *http.Request, in store.ProductionRunInput) (any, error) {
		return s.Store.RunProduction(r.Context(), a, in)
	}))
	s.add("GET", "/api/v1/inventory/low-stock", admins, 200, func(a store.Actor, r *http.Request) (any, error) {
		p, err := pagination(r)
		if err != nil {
			return nil, err
		}
		return s.Store.LowStock(r.Context(), a, p)
	})
	s.add("GET", "/api/v1/inventory/expiry", everyone, 200, func(a store.Actor, r *http.Request) (any, error) {
		p, err := pagination(r)
		if err != nil {
			return nil, err
		}
		within := 30
		if v := r.URL.Query().Get("withinDays"); v != "" {
			if within, err = strconv.Atoi(v); err != nil {
				return nil, apperr.Validation("withinDays must be an integer")
			}
		}
		return s.Store.Expiry(r.Context(), a, p, within, r.URL.Query().Get("atRiskOnly") == "true", r.URL.Query().Get("variantId"))
	})
	s.add("GET", "/api/v1/reports/gstr1", admins, 200, func(a store.Actor, r *http.Request) (any, error) {
		return s.Store.GSTR1(r.Context(), a, r.URL.Query().Get("month"))
	})
	s.add("GET", "/api/v1/reports/gstr1/export", admins, 200, func(a store.Actor, r *http.Request) (any, error) {
		return s.Store.ExportGSTR1(r.Context(), a, r.URL.Query().Get("month"))
	})
}
