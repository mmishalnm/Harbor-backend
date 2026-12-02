package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/apperr"
	"harbor/internal/database"
)

type SupplierPayment struct {
	PaymentID  string    `json:"paymentId" bson:"paymentId"`
	SupplierID string    `json:"supplierId" bson:"supplierId"`
	Amount     float64   `json:"amount" bson:"amount"`
	Method     string    `json:"method" bson:"method"`
	Reference  string    `json:"reference" bson:"reference"`
	Note       string    `json:"note" bson:"note"`
	PaidBy     string    `json:"paidBy" bson:"paidBy"`
	CreatedAt  time.Time `json:"createdAt" bson:"createdAt"`
}
type SupplierPaymentInput struct {
	Amount    float64 `json:"amount"`
	Method    string  `json:"method"`
	Reference string  `json:"reference"`
	Note      string  `json:"note"`
}

// SupplierReturn sends received goods back; its value is a debit note that
// reduces what is owed to the supplier.
type SupplierReturn struct {
	ReturnID        string    `json:"returnId" bson:"returnId"`
	SupplierID      string    `json:"supplierId" bson:"supplierId"`
	PurchaseOrderID string    `json:"purchaseOrderId" bson:"purchaseOrderId"`
	LocationID      string    `json:"locationId" bson:"locationId"`
	Items           []Item    `json:"items" bson:"items"`
	Amount          float64   `json:"amount" bson:"amount"`
	Reason          string    `json:"reason" bson:"reason"`
	CreatedBy       string    `json:"createdBy" bson:"createdBy"`
	CreatedAt       time.Time `json:"createdAt" bson:"createdAt"`
}
type SupplierReturnInput struct {
	LocationID string `json:"locationId"`
	Items      []Item `json:"items"`
	Reason     string `json:"reason"`
}

func (s *Store) PaySupplier(ctx context.Context, a Actor, supplierID string, in SupplierPaymentInput) (SupplierPayment, error) {
	var out SupplierPayment
	if err := validMoney(in.Amount, false); err != nil {
		return out, err
	}
	if !validMethod(in.Method) {
		return out, apperr.Validation("method must be cash, upi, or bank")
	}
	if len(in.Reference) > 200 {
		return out, apperr.Validation("reference must be at most 200 bytes")
	}
	if err := validText(in.Note); err != nil {
		return out, err
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, a Actor) error {
		var sup Supplier
		if err := s.lockMatching(sc, "suppliers", "supplierId", supplierID, false, &sup); err != nil {
			return err
		}
		id, err := s.next(sc, "supplierPayment", "SPY-")
		if err != nil {
			return err
		}
		out = SupplierPayment{id, supplierID, RoundMoney(in.Amount), in.Method, strings.TrimSpace(in.Reference), strings.TrimSpace(in.Note), a.UserID, s.now().UTC()}
		return insert(sc, s.col("supplierPayments"), out)
	})
	return out, err
}

// ReturnToSupplier moves received goods out of storage at the order's unit cost.
func (s *Store) ReturnToSupplier(ctx context.Context, a Actor, poID string, in SupplierReturnInput) (SupplierReturn, error) {
	var out SupplierReturn
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Reason == "" {
		return out, apperr.Validation("A return reason is required")
	}
	if err := validText(in.Reason); err != nil {
		return out, err
	}
	if err := validItems(in.Items, false); err != nil {
		return out, err
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, a Actor) error {
		var po PurchaseOrder
		if err := s.lock(sc, "purchaseOrders", "purchaseOrderId", poID, &po); err != nil {
			return err
		}
		if po.SupplierID == "" {
			return apperr.Validation("This entry has no supplier to return goods to")
		}
		if _, err := s.storage(sc, in.LocationID); err != nil {
			return err
		}
		earlier, err := readAll[SupplierReturn](sc, s.col("supplierReturns"), bson.M{"purchaseOrderId": poID}, bson.D{})
		if err != nil {
			return err
		}
		returned := map[string]int64{}
		for _, r := range earlier {
			for _, it := range r.Items {
				returned[it.VariantID] += it.Quantity
			}
		}
		id, err := s.next(sc, "supplierReturn", "SRT-")
		if err != nil {
			return err
		}
		var amount int64
		for _, it := range in.Items {
			var line *PurchaseLine
			for i := range po.Lines {
				if po.Lines[i].VariantID == it.VariantID {
					line = &po.Lines[i]
				}
			}
			if line == nil {
				return apperr.Validation("Item " + it.VariantID + " is not on this purchase order")
			}
			if it.Quantity > line.ReceivedQuantity-returned[it.VariantID] {
				return apperr.Conflict("RETURN_EXCEEDS_RECEIVED", fmt.Sprintf("Only %d units of %s can still be returned", line.ReceivedQuantity-returned[it.VariantID], line.Name))
			}
			if _, err := s.move(sc, a, it.VariantID, it.Quantity, in.LocationID, "", "supplierReturn", id, "", "Return to supplier: "+in.Reason); err != nil {
				return err
			}
			amount += cents(line.UnitCost) * it.Quantity
		}
		out = SupplierReturn{id, po.SupplierID, poID, in.LocationID, in.Items, money(amount), in.Reason, a.UserID, s.now().UTC()}
		return insert(sc, s.col("supplierReturns"), out)
	})
	return out, err
}

type SupplierLedgerEntry struct {
	EntryID   string     `json:"entryId"`
	Type      string     `json:"type"` // bill, payment, return
	Reference string     `json:"reference"`
	Amount    float64    `json:"amount"` // + increases what you owe
	DueDate   *time.Time `json:"dueDate,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
}
type SupplierBill struct {
	ReceiptID   string    `json:"receiptId"`
	PONo        string    `json:"poNo"`
	ReceivedAt  time.Time `json:"receivedAt"`
	DueDate     time.Time `json:"dueDate"`
	Amount      float64   `json:"amount"`
	Outstanding float64   `json:"outstanding"`
	DaysOverdue int       `json:"daysOverdue"`
}
type SupplierLedger struct {
	Supplier    Supplier              `json:"supplier"`
	Billed      float64               `json:"billed"`
	Returned    float64               `json:"returned"`
	Paid        float64               `json:"paid"`
	Balance     float64               `json:"balance"` // positive: you owe the supplier
	Overdue     float64               `json:"overdue"`
	DueThisWeek float64               `json:"dueThisWeek"`
	OpenBills   []SupplierBill        `json:"openBills"`
	Entries     []SupplierLedgerEntry `json:"entries"`
	GeneratedAt time.Time             `json:"generatedAt"`
}

func dayStart(t time.Time) time.Time {
	t = t.In(tripTimezone)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, tripTimezone)
}

// buildSupplierLedger settles payments and returns against bills oldest first.
func buildSupplierLedger(sup Supplier, pos []PurchaseOrder, payments []SupplierPayment, returns []SupplierReturn, now time.Time) SupplierLedger {
	out := SupplierLedger{Supplier: sup, OpenBills: []SupplierBill{}, Entries: []SupplierLedgerEntry{}, GeneratedAt: now.UTC()}
	bills := []SupplierBill{}
	var billed, credits int64
	for _, po := range pos {
		for _, r := range po.Receipts {
			if cents(r.Amount) == 0 {
				continue
			}
			due := dayStart(r.ReceivedAt).AddDate(0, 0, sup.CreditDays)
			bills = append(bills, SupplierBill{ReceiptID: r.ReceiptID, PONo: po.PONo, ReceivedAt: r.ReceivedAt, DueDate: due, Amount: r.Amount})
			billed += cents(r.Amount)
			d := due
			out.Entries = append(out.Entries, SupplierLedgerEntry{r.ReceiptID, "bill", po.PONo, r.Amount, &d, r.ReceivedAt})
		}
	}
	var paid, returned int64
	for _, p := range payments {
		paid += cents(p.Amount)
		out.Entries = append(out.Entries, SupplierLedgerEntry{p.PaymentID, "payment", joinNonEmpty(" · ", p.Method, p.Reference), -p.Amount, nil, p.CreatedAt})
	}
	for _, r := range returns {
		returned += cents(r.Amount)
		out.Entries = append(out.Entries, SupplierLedgerEntry{r.ReturnID, "return", r.Reason, -r.Amount, nil, r.CreatedAt})
	}
	credits = paid + returned
	sort.Slice(bills, func(i, j int) bool { return bills[i].ReceivedAt.Before(bills[j].ReceivedAt) })
	today := dayStart(now)
	week := today.AddDate(0, 0, 7)
	var overdue, dueWeek int64
	for _, b := range bills {
		amount := cents(b.Amount)
		use := amount
		if credits < use {
			use = credits
		}
		credits -= use
		left := amount - use
		if left <= 0 {
			continue
		}
		b.Outstanding = money(left)
		if today.After(b.DueDate) {
			b.DaysOverdue = int(today.Sub(b.DueDate).Hours() / 24)
			overdue += left
		} else if !b.DueDate.After(week) {
			dueWeek += left
		}
		out.OpenBills = append(out.OpenBills, b)
	}
	sort.Slice(out.Entries, func(i, j int) bool { return out.Entries[i].CreatedAt.After(out.Entries[j].CreatedAt) })
	out.Billed, out.Paid, out.Returned = money(billed), money(paid), money(returned)
	out.Balance = money(billed - paid - returned)
	out.Overdue, out.DueThisWeek = money(overdue), money(dueWeek)
	return out
}

func (s *Store) supplierLedger(sc mongo.SessionContext, sup Supplier) (SupplierLedger, error) {
	pos, err := readAll[PurchaseOrder](sc, s.col("purchaseOrders"), bson.M{"supplierId": sup.SupplierID}, bson.D{})
	if err != nil {
		return SupplierLedger{}, err
	}
	payments, err := readAll[SupplierPayment](sc, s.col("supplierPayments"), bson.M{"supplierId": sup.SupplierID}, bson.D{})
	if err != nil {
		return SupplierLedger{}, err
	}
	returns, err := readAll[SupplierReturn](sc, s.col("supplierReturns"), bson.M{"supplierId": sup.SupplierID}, bson.D{})
	if err != nil {
		return SupplierLedger{}, err
	}
	return buildSupplierLedger(sup, pos, payments, returns, s.now()), nil
}

func (s *Store) GetSupplierLedger(ctx context.Context, a Actor, id string) (SupplierLedger, error) {
	var out SupplierLedger
	if err := allow(a, Admin, Manager); err != nil {
		return out, err
	}
	ctx = database.WithAccount(ctx, a.AccountID)
	err := s.db.WithTx(ctx, func(sc mongo.SessionContext) error {
		var sup Supplier
		if err := s.find(sc, "suppliers", "supplierId", id, &sup); err != nil {
			return err
		}
		var err error
		out, err = s.supplierLedger(sc, sup)
		return err
	})
	return out, err
}

type PayableRow struct {
	SupplierID  string  `json:"supplierId"`
	Name        string  `json:"name"`
	Phone       string  `json:"phone"`
	Balance     float64 `json:"balance"`
	Overdue     float64 `json:"overdue"`
	DueThisWeek float64 `json:"dueThisWeek"`
}
type PayablesReport struct {
	List[PayableRow]
	TotalBalance     float64 `json:"totalBalance"`
	TotalOverdue     float64 `json:"totalOverdue"`
	TotalDueThisWeek float64 `json:"totalDueThisWeek"`
}

// Payables lists suppliers you owe, overdue first.
func (s *Store) Payables(ctx context.Context, a Actor, p Page) (PayablesReport, error) {
	out := PayablesReport{List: List[PayableRow]{Items: []PayableRow{}, Page: p.Page, Limit: p.Limit}}
	if err := allow(a, Admin, Manager); err != nil {
		return out, err
	}
	if err := ValidatePage(p); err != nil {
		return out, err
	}
	ctx = database.WithAccount(ctx, a.AccountID)
	err := s.db.WithTx(ctx, func(sc mongo.SessionContext) error {
		suppliers, err := readAll[Supplier](sc, s.col("suppliers"), bson.M{}, bson.D{{Key: "supplierId", Value: 1}})
		if err != nil {
			return err
		}
		rows := []PayableRow{}
		var total, overdue, week int64
		for _, sup := range suppliers {
			l, err := s.supplierLedger(sc, sup)
			if err != nil {
				return err
			}
			if cents(l.Balance) == 0 {
				continue
			}
			rows = append(rows, PayableRow{sup.SupplierID, sup.Name, sup.Phone, l.Balance, l.Overdue, l.DueThisWeek})
			total, overdue, week = total+cents(l.Balance), overdue+cents(l.Overdue), week+cents(l.DueThisWeek)
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Overdue != rows[j].Overdue {
				return rows[i].Overdue > rows[j].Overdue
			}
			return rows[i].Balance > rows[j].Balance
		})
		out.List = salesPage(rows, p)
		out.TotalBalance, out.TotalOverdue, out.TotalDueThisWeek = money(total), money(overdue), money(week)
		return nil
	})
	return out, err
}
