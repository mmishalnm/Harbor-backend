package store

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/signintech/gopdf"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/database"
)

// InvoiceSheet is everything printed on a shareable invoice PDF.
type InvoiceSheet struct {
	Invoice     Invoice
	Business    BusinessProfileInput
	Customer    Customer
	Paid        float64
	GeneratedAt time.Time
}

// ExportInvoice renders one invoice as a PDF headed by the business name. It
// uses GetInvoice for access, so delivery partners, warehouse staff and office
// users can share exactly the invoices they can already open: delivery
// invoices on their trips and customer-pickup (collection) invoices.
func (s *Store) ExportInvoice(ctx context.Context, a Actor, id string) (LedgerDocument, error) {
	invoice, err := s.GetInvoice(ctx, a, id)
	if err != nil {
		return LedgerDocument{}, err
	}
	sheet := InvoiceSheet{Invoice: invoice, GeneratedAt: s.now()}
	ctx = database.WithAccount(ctx, a.AccountID)
	err = s.db.WithTx(ctx, func(sc mongo.SessionContext) error {
		var account BusinessAccount
		if err := s.find(sc, "accounts", "accountId", a.AccountID, &account); err != nil {
			return err
		}
		sheet.Business = account.BusinessProfileInput
		if err := s.find(sc, "customers", "customerId", invoice.CustomerID, &sheet.Customer); err != nil {
			return err
		}
		allocations, err := readAll[Allocation](sc, s.col("paymentAllocations"), bson.M{"invoiceId": invoice.InvoiceID}, bson.D{})
		if err != nil {
			return err
		}
		var paid int64
		for _, al := range allocations {
			paid += cents(al.Amount)
		}
		sheet.Paid = money(paid)
		return nil
	})
	if err != nil {
		return LedgerDocument{}, err
	}
	data, err := renderInvoicePDF(sheet)
	if err != nil {
		return LedgerDocument{}, err
	}
	return LedgerDocument{FileName: invoiceFileName(invoice.InvoiceNo), MIMEType: "application/pdf", Data: data}, nil
}

func invoiceFileName(no string) string {
	name := strings.TrimSuffix(ledgerFileName(strings.ReplaceAll(no, "/", "-")), "-ledger.pdf")
	if name == "Customer" {
		name = "Invoice"
	}
	return name + ".pdf"
}

func joinNonEmpty(sep string, parts ...string) string {
	out := []string{}
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

func rupees(v float64) string { return fmt.Sprintf("₹ %.2f", v) }

func renderInvoicePDF(sheet InvoiceSheet) ([]byte, error) {
	inv, biz := sheet.Invoice, sheet.Business
	var pdf gopdf.GoPdf
	pdf.Start(gopdf.Config{PageSize: *gopdf.PageSizeA4})
	if err := pdf.AddTTFFontByReader("regular", bytes.NewReader(ledgerFont)); err != nil {
		return nil, err
	}
	if err := pdf.AddTTFFontByReader("bold", bytes.NewReader(ledgerBoldFont)); err != nil {
		return nil, err
	}
	var drawErr error
	text := func(x, y, w, size float64, value string, bold bool, right bool) {
		if drawErr != nil {
			return
		}
		font := "regular"
		if bold {
			font = "bold"
		}
		if drawErr = pdf.SetFont(font, "", size); drawErr != nil {
			return
		}
		value = pdfText(value)
		width := 0.0
		for {
			var err error
			width, err = pdf.MeasureTextWidth(value)
			if err != nil {
				drawErr = err
				return
			}
			if width <= w || len([]rune(value)) <= 1 {
				break
			}
			r := []rune(strings.TrimSuffix(value, "…"))
			value = string(r[:len(r)-1]) + "…"
		}
		if right {
			x += w - width
		}
		pdf.SetXY(x, y)
		drawErr = pdf.Cell(&gopdf.Rect{W: w, H: size + 5}, value)
	}
	ink := func() { pdf.SetTextColor(21, 37, 60) }
	muted := func() { pdf.SetTextColor(111, 124, 145) }
	rule := func(y float64) {
		pdf.SetStrokeColor(231, 234, 242)
		pdf.SetLineWidth(.5)
		pdf.Line(36, y, 559, y)
	}
	page := 0
	addr := biz.Address
	address := joinNonEmpty(", ", addr.Line1, addr.Line2, addr.City, addr.State, addr.PostalCode)
	fulfillment := "Delivery"
	if inv.TripID == "" {
		fulfillment = "Customer pickup"
	}
	header := func() float64 {
		pdf.AddPage()
		page++
		// Business name is the document header.
		pdf.SetTextColor(91, 67, 241)
		text(36, 34, 340, 22, biz.BusinessName, true, false)
		muted()
		text(36, 66, 340, 10, biz.BusinessType, false, false)
		text(36, 82, 340, 9, address, false, false)
		text(36, 97, 340, 9, joinNonEmpty(" · ", biz.BusinessPhone, biz.BusinessEmail), false, false)
		if inv.GST != nil {
			ink()
			text(36, 110, 340, 9, "GSTIN: "+inv.GST.BusinessGSTIN, true, false)
		}
		ink()
		title := "INVOICE"
		if inv.GST != nil {
			title = "TAX INVOICE"
		}
		text(330, 34, 229, 18, title, true, true)
		text(380, 62, 179, 11, inv.InvoiceNo, true, true)
		muted()
		text(380, 80, 179, 9, inv.CreatedAt.In(tripTimezone).Format("02 Jan 2006, 03:04 PM")+" IST", false, true)
		text(380, 95, 179, 9, fulfillment, false, true)
		pdf.SetStrokeColor(91, 67, 241)
		pdf.SetLineWidth(1.5)
		pdf.Line(36, 126, 559, 126)
		if page > 1 {
			return 140
		}
		muted()
		text(36, 132, 250, 9, "BILL TO", true, false)
		text(320, 132, 239, 9, "ORDER", true, false)
		ink()
		text(36, 147, 270, 12, sheet.Customer.Name, true, false)
		muted()
		text(36, 165, 270, 9, sheet.Customer.Phone, false, false)
		text(36, 179, 270, 9, sheet.Customer.Address, false, false)
		if inv.GST != nil && inv.GST.CustomerGSTIN != "" {
			ink()
			text(36, 193, 270, 9, "GSTIN: "+inv.GST.CustomerGSTIN, true, false)
		}
		ink()
		text(320, 147, 239, 10, inv.OrderID, false, false)
		if inv.GST != nil {
			muted()
			supply := "Place of supply: " + inv.GST.PlaceOfSupply
			if inv.GST.InterState {
				supply += " (inter-state)"
			}
			text(320, 165, 239, 9, supply, false, false)
		}
		if inv.Status == "cancelled" {
			pdf.SetFillColor(251, 236, 238)
			pdf.RectFromUpperLeftWithStyle(36, 208, 523, 30, "F")
			pdf.SetTextColor(182, 72, 74)
			text(46, 215, 503, 11, joinNonEmpty(" · ", "CANCELLED", inv.CancelReason), true, false)
			return 252
		}
		return 218
	}
	cols := []struct {
		x, w  float64
		label string
		right bool
	}{{43, 236, "Item", false}, {283, 50, "Qty", true}, {337, 70, "Rate", true}, {411, 66, "Discount", true}, {481, 72, "Amount", true}}
	tableHeader := func(y float64) float64 {
		pdf.SetFillColor(246, 247, 251)
		pdf.RectFromUpperLeftWithStyle(36, y, 523, 24, "F")
		muted()
		for _, c := range cols {
			text(c.x, y+5, c.w, 9, c.label, true, c.right)
		}
		return y + 30
	}
	footer := func() {
		muted()
		text(36, 806, 430, 8, joinNonEmpty(" · ", biz.BusinessName, "Thank you for your business", "Generated with Harbor by Code Wayne"), false, false)
		text(470, 806, 89, 8, fmt.Sprintf("Page %d", page), false, true)
	}
	y := tableHeader(header())
	for _, l := range inv.Lines {
		if y+26 > 700 {
			footer()
			y = tableHeader(header())
		}
		ink()
		name := l.Name
		if l.HSN != "" {
			name += " · HSN " + l.HSN
		}
		if l.TaxRate > 0 {
			name += fmt.Sprintf(" · %g%%", l.TaxRate)
		}
		if l.FreeQuantity > 0 {
			name += fmt.Sprintf(" (incl. %d free)", l.FreeQuantity)
		}
		values := []string{name, fmt.Sprintf("%d", l.Quantity), fmt.Sprintf("%.2f", l.UnitPrice), "", fmt.Sprintf("%.2f", l.Amount)}
		if l.DiscountAmount > 0 {
			values[3] = fmt.Sprintf("-%.2f", l.DiscountAmount)
		}
		for i, c := range cols {
			text(c.x, y, c.w, 10, values[i], i == 4, c.right)
		}
		rule(y + 20)
		y += 26
	}
	if y+210 > 780 {
		footer()
		y = header()
	}
	y += 10
	row := func(label, value string, strong bool) {
		if strong {
			ink()
		} else {
			muted()
		}
		size := 10.0
		if strong {
			size = 13
		}
		text(330, y, 140, size, label, strong, false)
		ink()
		text(470, y, 83, size, value, strong, true)
		y += size + 10
	}
	if inv.DiscountAmount > 0 {
		row("Subtotal", rupees(inv.Subtotal), false)
		label := "Discount"
		if inv.Discount != nil && inv.Discount.Code != "" {
			label += " (" + inv.Discount.Code + ")"
		}
		row(label, "- "+rupees(inv.DiscountAmount), false)
	}
	if g := inv.GST; g != nil {
		row("Taxable value", rupees(g.TaxableTotal), false)
		if g.InterState {
			row("IGST", rupees(g.IGST), false)
		} else {
			row("CGST", rupees(g.CGST), false)
			row("SGST", rupees(g.SGST), false)
		}
	}
	pdf.SetStrokeColor(91, 67, 241)
	pdf.SetLineWidth(1)
	pdf.Line(330, y-2, 559, y-2)
	y += 6
	row("Total", rupees(inv.Total), true)
	if inv.Status != "cancelled" {
		row("Paid", rupees(sheet.Paid), false)
		due := RoundMoney(inv.Total - sheet.Paid)
		if due < 0 {
			due = 0
		}
		row("Balance due", rupees(due), true)
	}
	footer()
	if drawErr != nil {
		return nil, drawErr
	}
	return pdf.GetBytesPdfReturnErr()
}
