package store

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/apperr"
	"harbor/internal/database"
)

type GSTR1Invoice struct {
	InvoiceNo     string  `json:"invoiceNo"`
	Date          string  `json:"date"`
	CustomerName  string  `json:"customerName"`
	CustomerGSTIN string  `json:"customerGstin"`
	PlaceOfSupply string  `json:"placeOfSupply"`
	InvoiceValue  float64 `json:"invoiceValue"`
	TaxRate       float64 `json:"taxRate"`
	TaxableValue  float64 `json:"taxableValue"`
	IGST          float64 `json:"igst"`
	CGST          float64 `json:"cgst"`
	SGST          float64 `json:"sgst"`
}
type GSTR1Summary struct {
	PlaceOfSupply string  `json:"placeOfSupply"`
	TaxRate       float64 `json:"taxRate"`
	TaxableValue  float64 `json:"taxableValue"`
	IGST          float64 `json:"igst"`
	CGST          float64 `json:"cgst"`
	SGST          float64 `json:"sgst"`
}
type GSTR1HSN struct {
	HSN          string  `json:"hsn"`
	Description  string  `json:"description"`
	TaxRate      float64 `json:"taxRate"`
	Quantity     int64   `json:"quantity"`
	TotalValue   float64 `json:"totalValue"`
	TaxableValue float64 `json:"taxableValue"`
	IGST         float64 `json:"igst"`
	CGST         float64 `json:"cgst"`
	SGST         float64 `json:"sgst"`
}
type GSTR1Note struct {
	NoteNo        string  `json:"creditNoteNo"`
	Date          string  `json:"date"`
	InvoiceNo     string  `json:"invoiceNo"`
	CustomerName  string  `json:"customerName"`
	CustomerGSTIN string  `json:"customerGstin"`
	PlaceOfSupply string  `json:"placeOfSupply"`
	NoteValue     float64 `json:"noteValue"`
	TaxRate       float64 `json:"taxRate"`
	TaxableValue  float64 `json:"taxableValue"`
	IGST          float64 `json:"igst"`
	CGST          float64 `json:"cgst"`
	SGST          float64 `json:"sgst"`
}
type GSTR1Report struct {
	Month         string         `json:"month"`
	BusinessGSTIN string         `json:"businessGstin"`
	B2B           []GSTR1Invoice `json:"b2b"`
	B2CS          []GSTR1Summary `json:"b2cs"`
	CreditNotes   []GSTR1Note    `json:"creditNotes"`
	HSN           []GSTR1HSN     `json:"hsn"`
	TaxableTotal  float64        `json:"taxableTotal"`
	TaxTotal      float64        `json:"taxTotal"`
	NonGSTCount   int            `json:"invoicesWithoutGst"`
}

type gstAmounts struct{ taxable, igst, cgst, sgst int64 }

func (g *gstAmounts) add(l GSTLine) {
	g.taxable += cents(l.TaxableValue)
	g.igst += cents(l.IGST)
	g.cgst += cents(l.CGST)
	g.sgst += cents(l.SGST)
}

// buildGSTR1 groups issued GST invoices of one month: B2B per invoice and
// rate (customer has GSTIN), B2C summarised by place of supply and rate, HSN
// summary, and credit notes from customer returns.
func buildGSTR1(month string, gstin string, invoices []Invoice, returns []CustomerReturn, customers map[string]Customer) GSTR1Report {
	out := GSTR1Report{Month: month, BusinessGSTIN: gstin, B2B: []GSTR1Invoice{}, B2CS: []GSTR1Summary{}, CreditNotes: []GSTR1Note{}, HSN: []GSTR1HSN{}}
	b2cs := map[string]*gstAmounts{}
	hsn := map[string]*GSTR1HSN{}
	hsnAmt := map[string]*gstAmounts{}
	var taxable, tax int64
	for _, inv := range invoices {
		if inv.Status != "issued" {
			continue
		}
		if inv.GST == nil {
			out.NonGSTCount++
			continue
		}
		c := customers[inv.CustomerID]
		date := inv.CreatedAt.In(tripTimezone).Format("02-01-2006")
		byRate := map[float64]*gstAmounts{}
		for _, l := range inv.Lines {
			if byRate[l.TaxRate] == nil {
				byRate[l.TaxRate] = &gstAmounts{}
			}
			byRate[l.TaxRate].add(l.GSTLine)
			key := fmt.Sprintf("%s|%v", l.HSN, l.TaxRate)
			if hsn[key] == nil {
				hsn[key] = &GSTR1HSN{HSN: l.HSN, Description: l.Name, TaxRate: l.TaxRate}
				hsnAmt[key] = &gstAmounts{}
			}
			hsn[key].Quantity += l.Quantity
			hsn[key].TotalValue = money(cents(hsn[key].TotalValue) + cents(l.Amount))
			hsnAmt[key].add(l.GSTLine)
		}
		rates := []float64{}
		for r := range byRate {
			rates = append(rates, r)
		}
		sort.Float64s(rates)
		for _, r := range rates {
			g := byRate[r]
			taxable += g.taxable
			tax += g.igst + g.cgst + g.sgst
			if inv.GST.CustomerGSTIN != "" {
				out.B2B = append(out.B2B, GSTR1Invoice{inv.InvoiceNo, date, c.Name, inv.GST.CustomerGSTIN, inv.GST.PlaceOfSupply, inv.Total, r, money(g.taxable), money(g.igst), money(g.cgst), money(g.sgst)})
				continue
			}
			key := fmt.Sprintf("%s|%v", inv.GST.PlaceOfSupply, r)
			if b2cs[key] == nil {
				b2cs[key] = &gstAmounts{}
			}
			b2cs[key].taxable += g.taxable
			b2cs[key].igst += g.igst
			b2cs[key].cgst += g.cgst
			b2cs[key].sgst += g.sgst
		}
	}
	for key, g := range b2cs {
		var place string
		var rate float64
		for i := len(key) - 1; i >= 0; i-- {
			if key[i] == '|' {
				place = key[:i]
				fmt.Sscanf(key[i+1:], "%g", &rate)
				break
			}
		}
		out.B2CS = append(out.B2CS, GSTR1Summary{place, rate, money(g.taxable), money(g.igst), money(g.cgst), money(g.sgst)})
	}
	sort.Slice(out.B2CS, func(i, j int) bool {
		if out.B2CS[i].PlaceOfSupply != out.B2CS[j].PlaceOfSupply {
			return out.B2CS[i].PlaceOfSupply < out.B2CS[j].PlaceOfSupply
		}
		return out.B2CS[i].TaxRate < out.B2CS[j].TaxRate
	})
	for _, r := range returns {
		if r.GST == nil {
			continue
		}
		c := customers[r.CustomerID]
		byRate := map[float64]*gstAmounts{}
		for _, l := range r.Lines {
			if byRate[l.TaxRate] == nil {
				byRate[l.TaxRate] = &gstAmounts{}
			}
			byRate[l.TaxRate].add(l.GSTLine)
		}
		for rate, g := range byRate {
			taxable -= g.taxable
			tax -= g.igst + g.cgst + g.sgst
			out.CreditNotes = append(out.CreditNotes, GSTR1Note{r.CreditNoteNo, r.CreatedAt.In(tripTimezone).Format("02-01-2006"), r.InvoiceNo, c.Name, r.GST.CustomerGSTIN, r.GST.PlaceOfSupply, r.Amount, rate, money(g.taxable), money(g.igst), money(g.cgst), money(g.sgst)})
		}
	}
	sort.Slice(out.CreditNotes, func(i, j int) bool { return out.CreditNotes[i].NoteNo < out.CreditNotes[j].NoteNo })
	for key, h := range hsn {
		g := hsnAmt[key]
		h.TaxableValue, h.IGST, h.CGST, h.SGST = money(g.taxable), money(g.igst), money(g.cgst), money(g.sgst)
		out.HSN = append(out.HSN, *h)
	}
	sort.Slice(out.HSN, func(i, j int) bool {
		if out.HSN[i].HSN != out.HSN[j].HSN {
			return out.HSN[i].HSN < out.HSN[j].HSN
		}
		return out.HSN[i].TaxRate < out.HSN[j].TaxRate
	})
	out.TaxableTotal, out.TaxTotal = money(taxable), money(tax)
	return out
}

func (s *Store) GSTR1(ctx context.Context, a Actor, month string) (GSTR1Report, error) {
	var out GSTR1Report
	if err := allow(a, Admin, Manager); err != nil {
		return out, err
	}
	start, err := time.ParseInLocation("2006-01", month, tripTimezone)
	if err != nil {
		return out, apperr.Validation("month must be YYYY-MM")
	}
	end := start.AddDate(0, 1, 0)
	ctx = database.WithAccount(ctx, a.AccountID)
	err = s.db.WithTx(ctx, func(sc mongo.SessionContext) error {
		var account BusinessAccount
		if err := s.find(sc, "accounts", "accountId", a.AccountID, &account); err != nil {
			return err
		}
		period := bson.M{"$gte": start.UTC(), "$lt": end.UTC()}
		invoices, err := readAll[Invoice](sc, s.col("invoices"), bson.M{"status": "issued", "createdAt": period}, bson.D{{Key: "createdAt", Value: 1}, {Key: "invoiceNo", Value: 1}})
		if err != nil {
			return err
		}
		returns, err := readAll[CustomerReturn](sc, s.col("customerReturns"), bson.M{"createdAt": period}, bson.D{})
		if err != nil {
			return err
		}
		list, err := readAll[Customer](sc, s.col("customers"), bson.M{}, bson.D{})
		if err != nil {
			return err
		}
		customers := map[string]Customer{}
		for _, c := range list {
			customers[c.CustomerID] = c
		}
		out = buildGSTR1(month, account.GSTIN, invoices, returns, customers)
		return nil
	})
	return out, err
}

func num(v float64) string { return fmt.Sprintf("%.2f", v) }

// GSTR1Zip packs the report as CSV files an accountant can import or check.
func GSTR1Zip(r GSTR1Report) ([]byte, error) {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	write := func(name string, rows [][]string) error {
		f, err := z.Create(name)
		if err != nil {
			return err
		}
		w := csv.NewWriter(f)
		if err := w.WriteAll(rows); err != nil {
			return err
		}
		return w.Error()
	}
	b2b := [][]string{{"GSTIN of Recipient", "Receiver Name", "Invoice Number", "Invoice date", "Invoice Value", "Place Of Supply", "Rate", "Taxable Value", "Integrated Tax", "Central Tax", "State/UT Tax"}}
	for _, v := range r.B2B {
		b2b = append(b2b, []string{v.CustomerGSTIN, v.CustomerName, v.InvoiceNo, v.Date, num(v.InvoiceValue), v.PlaceOfSupply, num(v.TaxRate), num(v.TaxableValue), num(v.IGST), num(v.CGST), num(v.SGST)})
	}
	b2cs := [][]string{{"Type", "Place Of Supply", "Rate", "Taxable Value", "Integrated Tax", "Central Tax", "State/UT Tax"}}
	for _, v := range r.B2CS {
		b2cs = append(b2cs, []string{"OE", v.PlaceOfSupply, num(v.TaxRate), num(v.TaxableValue), num(v.IGST), num(v.CGST), num(v.SGST)})
	}
	cdn := [][]string{{"GSTIN of Recipient", "Receiver Name", "Note Number", "Note date", "Original Invoice", "Note Value", "Place Of Supply", "Rate", "Taxable Value", "Integrated Tax", "Central Tax", "State/UT Tax"}}
	for _, v := range r.CreditNotes {
		cdn = append(cdn, []string{v.CustomerGSTIN, v.CustomerName, v.NoteNo, v.Date, v.InvoiceNo, num(v.NoteValue), v.PlaceOfSupply, num(v.TaxRate), num(v.TaxableValue), num(v.IGST), num(v.CGST), num(v.SGST)})
	}
	hsn := [][]string{{"HSN", "Description", "Rate", "Total Quantity", "Total Value", "Taxable Value", "Integrated Tax", "Central Tax", "State/UT Tax"}}
	for _, v := range r.HSN {
		hsn = append(hsn, []string{v.HSN, v.Description, num(v.TaxRate), fmt.Sprint(v.Quantity), num(v.TotalValue), num(v.TaxableValue), num(v.IGST), num(v.CGST), num(v.SGST)})
	}
	for name, rows := range map[string][][]string{"b2b.csv": b2b, "b2cs.csv": b2cs, "cdnr.csv": cdn, "hsn.csv": hsn} {
		if err := write(name, rows); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *Store) ExportGSTR1(ctx context.Context, a Actor, month string) (LedgerDocument, error) {
	r, err := s.GSTR1(ctx, a, month)
	if err != nil {
		return LedgerDocument{}, err
	}
	data, err := GSTR1Zip(r)
	if err != nil {
		return LedgerDocument{}, err
	}
	return LedgerDocument{FileName: "GSTR1-" + month + ".zip", MIMEType: "application/zip", Data: data}, nil
}
