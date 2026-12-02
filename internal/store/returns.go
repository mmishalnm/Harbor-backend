package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/apperr"
)

// CreditNoteMethod marks a customer "payment" that is really a return credit.
// It settles invoices like a receipt but is never counted as money collected.
const CreditNoteMethod = "creditNote"

type CustomerReturnLine struct {
	VariantID string  `json:"variantId" bson:"variantId"`
	Name      string  `json:"name" bson:"name"`
	Quantity  int64   `json:"quantity" bson:"quantity"`
	Condition string  `json:"condition" bson:"condition"` // good: back to stock, damaged: written off
	UnitPrice float64 `json:"unitPrice" bson:"unitPrice"`
	Amount    float64 `json:"amount" bson:"amount"`
	UnitCost  float64 `json:"-" bson:"unitCost"`
	GSTLine   `bson:",inline"`
}
type CustomerReturn struct {
	ReturnID     string               `json:"returnId" bson:"returnId"`
	CreditNoteNo string               `json:"creditNoteNo" bson:"creditNoteNo"`
	CustomerID   string               `json:"customerId" bson:"customerId"`
	InvoiceID    string               `json:"invoiceId" bson:"invoiceId"`
	InvoiceNo    string               `json:"invoiceNo" bson:"invoiceNo"`
	LocationID   string               `json:"locationId" bson:"locationId"`
	Lines        []CustomerReturnLine `json:"lines" bson:"lines"`
	Amount       float64              `json:"amount" bson:"amount"`
	PaymentID    string               `json:"creditPaymentId" bson:"paymentId"`
	Reason       string               `json:"reason" bson:"reason"`
	GST          *InvoiceGST          `json:"gst,omitempty" bson:"gst,omitempty"`
	CreatedBy    string               `json:"createdBy" bson:"createdBy"`
	CreatedAt    time.Time            `json:"createdAt" bson:"createdAt"`
}
type CustomerReturnItem struct {
	VariantID string `json:"variantId"`
	Quantity  int64  `json:"quantity"`
	Condition string `json:"condition"`
}
type CustomerReturnInput struct {
	InvoiceID  string               `json:"invoiceId"`
	LocationID string               `json:"locationId"`
	Items      []CustomerReturnItem `json:"items"`
	Reason     string               `json:"reason"`
}

// ReturnFromCustomer credits the customer for goods returned against an
// invoice, at the net price they paid per unit. Good units go back into the
// chosen storage location; damaged units are written off. The credit settles
// the customer's oldest dues (or becomes advance) through the normal ledger.
func (s *Store) ReturnFromCustomer(ctx context.Context, a Actor, in CustomerReturnInput) (CustomerReturn, error) {
	var out CustomerReturn
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Reason == "" {
		return out, apperr.Validation("A return reason is required")
	}
	if err := validText(in.Reason); err != nil {
		return out, err
	}
	if len(in.Items) == 0 || len(in.Items) > 200 {
		return out, apperr.Validation("Provide between 1 and 200 items")
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, a Actor) error {
		var inv Invoice
		if err := s.lock(sc, "invoices", "invoiceId", in.InvoiceID, &inv); err != nil {
			return err
		}
		if inv.Status != "issued" {
			return apperr.Conflict("INVOICE_NOT_ISSUED", "Returns can only be made against an issued invoice")
		}
		var c Customer
		if err := s.lockCustomerLedger(sc, inv.CustomerID, &c); err != nil {
			return err
		}
		earlier, err := readAll[CustomerReturn](sc, s.col("customerReturns"), bson.M{"invoiceId": inv.InvoiceID}, bson.D{})
		if err != nil {
			return err
		}
		returned := map[string]int64{}
		for _, r := range earlier {
			for _, l := range r.Lines {
				returned[l.VariantID] += l.Quantity
			}
		}
		good := false
		for _, it := range in.Items {
			if it.Condition == "good" {
				good = true
			}
		}
		if good {
			if _, err := s.storage(sc, in.LocationID); err != nil {
				return err
			}
		}
		id, err := s.next(sc, "customerReturn", "CRN-")
		if err != nil {
			return err
		}
		now := s.now().UTC()
		seq, err := s.sequence(sc, "creditNoteNo:"+FinancialYear(now))
		if err != nil {
			return err
		}
		out = CustomerReturn{ReturnID: id, CreditNoteNo: fmt.Sprintf("CN/%s/%05d", FinancialYear(now), seq), CustomerID: inv.CustomerID, InvoiceID: inv.InvoiceID, InvoiceNo: inv.InvoiceNo, LocationID: in.LocationID, Reason: in.Reason, CreatedBy: a.UserID, CreatedAt: now, Lines: []CustomerReturnLine{}}
		seen := map[string]bool{}
		var total, taxable, cg, sg, ig int64
		for _, it := range in.Items {
			if it.Quantity < 1 || it.Quantity > 1000000 || seen[it.VariantID+it.Condition] {
				return apperr.Validation("Each item needs a quantity between 1 and 1,000,000, once per condition")
			}
			seen[it.VariantID+it.Condition] = true
			if it.Condition != "good" && it.Condition != "damaged" {
				return apperr.Validation("condition must be good or damaged")
			}
			var line *InvoiceLine
			for i := range inv.Lines {
				if inv.Lines[i].VariantID == it.VariantID {
					line = &inv.Lines[i]
				}
			}
			if line == nil {
				return apperr.Validation("Item " + it.VariantID + " is not on this invoice")
			}
			if returned[it.VariantID]+it.Quantity > line.Quantity {
				return apperr.Conflict("RETURN_EXCEEDS_INVOICE", fmt.Sprintf("Only %d units of %s can still be returned", line.Quantity-returned[it.VariantID], line.Name))
			}
			returned[it.VariantID] += it.Quantity
			// Net paid per unit, spread over every unit (free units included).
			amount := roundedRatio(cents(line.Amount), it.Quantity, line.Quantity)
			cost := 0.0
			if line.UnitCost != nil {
				cost = *line.UnitCost
			}
			rl := CustomerReturnLine{VariantID: it.VariantID, Name: line.Name, Quantity: it.Quantity, Condition: it.Condition, UnitPrice: money(roundedRatio(cents(line.Amount), 1, line.Quantity)), Amount: money(amount), UnitCost: cost}
			if inv.GST != nil {
				t, c1, s1, i1 := GSTSplit(amount, line.TaxRate, inv.GST.InterState)
				rl.GSTLine = GSTLine{HSN: line.HSN, TaxRate: line.TaxRate, TaxableValue: money(t), CGST: money(c1), SGST: money(s1), IGST: money(i1)}
				taxable, cg, sg, ig = taxable+t, cg+c1, sg+s1, ig+i1
			}
			total += amount
			out.Lines = append(out.Lines, rl)
			if it.Condition == "good" {
				if _, err := s.move(sc, a, it.VariantID, it.Quantity, "", in.LocationID, "customerReturn", id, "", "Customer return "+out.CreditNoteNo); err != nil {
					return err
				}
			}
		}
		out.Amount = money(total)
		if inv.GST != nil {
			g := *inv.GST
			g.TaxableTotal, g.CGST, g.SGST, g.IGST, g.TaxTotal = money(taxable), money(cg), money(sg), money(ig), money(cg+sg+ig)
			out.GST = &g
		}
		if total > 0 {
			pid, err := s.next(sc, "payment", "PAY-")
			if err != nil {
				return err
			}
			out.PaymentID = pid
			if err := insert(sc, s.col("payments"), Payment{PaymentID: pid, CustomerID: inv.CustomerID, Amount: out.Amount, Method: CreditNoteMethod, ReceivedBy: a.UserID, CreatedAt: now}); err != nil {
				return err
			}
		}
		if err := insert(sc, s.col("customerReturns"), out); err != nil {
			return err
		}
		return s.allocateCredit(sc, inv.CustomerID)
	})
	return out, err
}
