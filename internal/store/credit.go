package store

import (
	"context"
	"fmt"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/apperr"
	"harbor/internal/database"
)

// checkCreditLimit blocks an order that would take the customer's balance
// (invoiced - paid, plus this order) above their credit limit. Admins and
// managers may override explicitly.
func (s *Store) checkCreditLimit(sc mongo.SessionContext, a Actor, c Customer, orderAmount int64, override bool) error {
	if cents(c.CreditLimit) <= 0 {
		return nil
	}
	owed, err := s.customerOwes(sc, c.CustomerID)
	if err != nil {
		return err
	}
	if owed+orderAmount <= cents(c.CreditLimit) {
		return nil
	}
	if override && (a.Role == Admin || a.Role == Manager) {
		return nil
	}
	return apperr.Conflict("CREDIT_LIMIT_EXCEEDED", fmt.Sprintf("%s owes ₹%.2f; this order of ₹%.2f exceeds the credit limit of ₹%.2f. Collect payment first, or ask an admin or manager to approve", c.Name, money(owed), money(orderAmount), c.CreditLimit))
}

type OverdueInvoice struct {
	InvoiceID   string    `json:"invoiceId"`
	InvoiceNo   string    `json:"invoiceNo"`
	CreatedAt   time.Time `json:"createdAt"`
	DueDate     time.Time `json:"dueDate"`
	DaysOverdue int       `json:"daysOverdue"`
	Outstanding float64   `json:"outstanding"`
}
type ReceivableRow struct {
	CustomerID   string           `json:"customerId"`
	Name         string           `json:"name"`
	Phone        string           `json:"phone"`
	CreditLimit  float64          `json:"creditLimit"`
	CreditDays   int              `json:"creditDays"`
	Outstanding  float64          `json:"outstanding"`
	Overdue      float64          `json:"overdue"`
	OldestDays   int              `json:"oldestDaysOverdue"`
	OverLimit    bool             `json:"overLimit"`
	OverdueBills []OverdueInvoice `json:"overdueInvoices"`
}
type ReceivablesReport struct {
	List[ReceivableRow]
	TotalOutstanding float64 `json:"totalOutstanding"`
	TotalOverdue     float64 `json:"totalOverdue"`
}

// receivableRow derives overdue invoices from allocations: an issued invoice
// is due creditDays after it was issued (IST calendar days).
func receivableRow(c Customer, state ledgerState, now time.Time) ReceivableRow {
	row := ReceivableRow{CustomerID: c.CustomerID, Name: c.Name, Phone: c.Phone, CreditLimit: c.CreditLimit, CreditDays: c.CreditDays, OverdueBills: []OverdueInvoice{}}
	var outstanding, overdue, owed int64
	today := now.In(tripTimezone)
	for _, inv := range state.Invoices {
		if inv.Status != "issued" {
			continue
		}
		owed += cents(inv.Total)
		due := cents(inv.Total) - state.Paid[inv.InvoiceID]
		if due <= 0 {
			continue
		}
		outstanding += due
		issued := inv.CreatedAt.In(tripTimezone)
		dueDate := time.Date(issued.Year(), issued.Month(), issued.Day(), 0, 0, 0, 0, tripTimezone).AddDate(0, 0, c.CreditDays)
		days := int(time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, tripTimezone).Sub(dueDate).Hours() / 24)
		if days > 0 {
			overdue += due
			row.OverdueBills = append(row.OverdueBills, OverdueInvoice{inv.InvoiceID, inv.InvoiceNo, inv.CreatedAt, dueDate, days, money(due)})
			if days > row.OldestDays {
				row.OldestDays = days
			}
		}
	}
	for _, p := range state.Payments {
		owed -= cents(p.Amount)
	}
	row.Outstanding, row.Overdue = money(outstanding), money(overdue)
	row.OverLimit = cents(c.CreditLimit) > 0 && owed > cents(c.CreditLimit)
	return row
}

// Receivables lists customers with unpaid invoices, most overdue first.
// overdueOnly limits the list to customers with overdue invoices.
func (s *Store) Receivables(ctx context.Context, a Actor, p Page, overdueOnly bool) (ReceivablesReport, error) {
	out := ReceivablesReport{List: List[ReceivableRow]{Items: []ReceivableRow{}, Page: p.Page, Limit: p.Limit}}
	if err := allow(a, Admin, Manager); err != nil {
		return out, err
	}
	if err := ValidatePage(p); err != nil {
		return out, err
	}
	ctx = database.WithAccount(ctx, a.AccountID)
	err := s.db.WithTx(ctx, func(sc mongo.SessionContext) error {
		customers, err := readAll[Customer](sc, s.col("customers"), bson.M{}, bson.D{{Key: "customerId", Value: 1}})
		if err != nil {
			return err
		}
		rows := []ReceivableRow{}
		var total, overdue int64
		for _, c := range customers {
			state, err := s.ledgerState(sc, c.CustomerID)
			if err != nil {
				return err
			}
			row := receivableRow(c, state, s.now())
			if cents(row.Outstanding) == 0 || (overdueOnly && cents(row.Overdue) == 0) {
				continue
			}
			total += cents(row.Outstanding)
			overdue += cents(row.Overdue)
			rows = append(rows, row)
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Overdue != rows[j].Overdue {
				return rows[i].Overdue > rows[j].Overdue
			}
			if rows[i].Outstanding != rows[j].Outstanding {
				return rows[i].Outstanding > rows[j].Outstanding
			}
			return rows[i].CustomerID < rows[j].CustomerID
		})
		out.List = salesPage(rows, p)
		out.TotalOutstanding, out.TotalOverdue = money(total), money(overdue)
		return nil
	})
	return out, err
}
