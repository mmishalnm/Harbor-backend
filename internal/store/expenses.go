package store

import (
	"context"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/apperr"
)

var ExpenseCategories = []string{"fuel", "salary", "rent", "electricity", "maintenance", "transport", "packaging", "loading", "communication", "other"}

type Expense struct {
	Base      `bson:",inline"`
	ExpenseID string    `json:"expenseId" bson:"expenseId"`
	Category  string    `json:"category" bson:"category"`
	Amount    float64   `json:"amount" bson:"amount"`
	Method    string    `json:"method" bson:"method"`
	SpentOn   string    `json:"spentOn" bson:"spentOn"`
	SpentAt   time.Time `json:"-" bson:"spentAt"`
	VehicleID string    `json:"vehicleId,omitempty" bson:"vehicleId,omitempty"`
	// StaffID is the team member a salary was paid to.
	StaffID string `json:"staffId,omitempty" bson:"staffId,omitempty"`
	// SourceID links an automatic expense to what created it, e.g. the
	// partner cash salary adjustment (PAY-…).
	SourceID   string `json:"sourceId,omitempty" bson:"sourceId,omitempty"`
	Note       string `json:"note" bson:"note"`
	RecordedBy string `json:"recordedBy" bson:"recordedBy"`
}
type ExpenseInput struct {
	Category  string  `json:"category"`
	Amount    float64 `json:"amount"`
	Method    string  `json:"method"`
	SpentOn   string  `json:"spentOn"`
	VehicleID string  `json:"vehicleId"`
	StaffID   string  `json:"staffId"`
	Note      string  `json:"note"`
}

func validExpenseCategory(c string) bool {
	for _, v := range ExpenseCategories {
		if v == c {
			return true
		}
	}
	return false
}

// RecordExpense saves a business expense. Archive it to remove it from reports.
func (s *Store) RecordExpense(ctx context.Context, a Actor, in ExpenseInput) (Expense, error) {
	var out Expense
	if !validExpenseCategory(in.Category) {
		return out, apperr.Validation("category must be one of " + strings.Join(ExpenseCategories, ", "))
	}
	if err := validMoney(in.Amount, false); err != nil {
		return out, err
	}
	if !validMethod(in.Method) {
		return out, apperr.Validation("method must be cash, upi, or bank")
	}
	if err := validText(in.Note); err != nil {
		return out, err
	}
	day := in.SpentOn
	if day == "" {
		day = s.now().In(tripTimezone).Format("2006-01-02")
	}
	at, err := time.ParseInLocation("2006-01-02", day, tripTimezone)
	if err != nil {
		return out, apperr.Validation("spentOn must be a valid YYYY-MM-DD date")
	}
	if in.Category == "salary" {
		if in.StaffID == "" {
			return out, apperr.Validation("Choose the staff member this salary is for")
		}
		in.VehicleID = ""
	} else {
		in.StaffID = ""
	}
	err = s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, a Actor) error {
		if in.StaffID != "" {
			var u User
			if err := s.find(sc, "users", "userId", in.StaffID, &u); err != nil {
				return err
			}
		}
		if in.VehicleID != "" {
			var v Vehicle
			if err := s.find(sc, "vehicles", "vehicleId", in.VehicleID, &v); err != nil {
				return err
			}
		}
		id, err := s.next(sc, "expense", "EXP-")
		if err != nil {
			return err
		}
		out = Expense{Base: s.base(), ExpenseID: id, Category: in.Category, Amount: RoundMoney(in.Amount), Method: in.Method, SpentOn: day, SpentAt: at.UTC(), VehicleID: in.VehicleID, StaffID: in.StaffID, Note: strings.TrimSpace(in.Note), RecordedBy: a.UserID}
		return insert(sc, s.col("expenses"), out)
	})
	return out, err
}

// expenseTotals sums active expenses in the period by category (paise).
func (s *Store) expenseTotals(sc mongo.SessionContext, dates dateBounds) (map[string]int64, int64, error) {
	rows, err := readAll[Expense](sc, s.col("expenses"), bson.M{"isActive": true, "spentAt": dates.query()}, bson.D{})
	if err != nil {
		return nil, 0, err
	}
	out, total := map[string]int64{}, int64(0)
	for _, e := range rows {
		out[e.Category] += cents(e.Amount)
		total += cents(e.Amount)
	}
	return out, total, nil
}

// salaryAdjustmentExpense records the cash a delivery partner kept against
// salary as a salary expense paid in cash, dated today (IST). It runs inside
// the settlement transaction, so the two always exist together; a replayed
// settlement request returns the original entry and creates nothing new.
func (s *Store) salaryAdjustmentExpense(sc mongo.SessionContext, a Actor, partner User, entry PartnerCashEntry) (Expense, error) {
	id, err := s.next(sc, "expense", "EXP-")
	if err != nil {
		return Expense{}, err
	}
	day := s.now().In(tripTimezone).Format("2006-01-02")
	at, _ := time.ParseInLocation("2006-01-02", day, tripTimezone)
	note := "Salary adjusted against cash held by " + partner.Name
	if entry.Reference != "" {
		note += " · " + entry.Reference
	}
	out := Expense{Base: s.base(), ExpenseID: id, Category: "salary", Amount: entry.Amount, Method: "cash", SpentOn: day, SpentAt: at.UTC(), StaffID: partner.UserID, SourceID: entry.EntryID, Note: note, RecordedBy: a.UserID}
	return out, insert(sc, s.col("expenses"), out)
}
