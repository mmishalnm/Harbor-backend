package store

import (
	"context"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"harbor/internal/apperr"
	"harbor/internal/database"
)

type ProfitSummary struct {
	SalesAmount     float64 `json:"salesAmount"`
	CostOfGoodsSold float64 `json:"costOfGoodsSold"`
	GrossProfit     float64 `json:"grossProfit"`
	MarginPercent   float64 `json:"marginPercent"`
	UnitsSold       int64   `json:"unitsSold"`
	InvoiceCount    int     `json:"invoiceCount"`
	// EstimatedUnits were sold on invoices issued before cost tracking; their
	// cost uses the variant's current average cost.
	EstimatedUnits int64 `json:"estimatedUnits"`
	// UncostedUnits have no purchase cost at all and count as zero cost.
	UncostedUnits int64 `json:"uncostedUnits"`
	// ReturnsAmount is customer-return credit in the period, already deducted from sales.
	ReturnsAmount float64 `json:"returnsAmount"`
	// Expenses and NetProfit are omitted (zero) when a product filter is used.
	Expenses  float64 `json:"expenses"`
	NetProfit float64 `json:"netProfit"`
}
type PurchaseTotals struct {
	Total        float64 `json:"total"`
	Production   float64 `json:"production"`
	Distribution float64 `json:"distribution"`
	ReceiptCount int     `json:"receiptCount"`
}
type StockValuation struct {
	OnHandQuantity  int64   `json:"onHandQuantity"`
	CostValue       float64 `json:"costValue"`
	SellingValue    float64 `json:"sellingValue"`
	MRPValue        float64 `json:"mrpValue"`
	PotentialProfit float64 `json:"potentialProfit"`
}
type ProfitVariant struct {
	ProductID       string  `json:"productId"`
	ProductName     string  `json:"productName"`
	VariantID       string  `json:"variantId"`
	VariantName     string  `json:"variantName"`
	UnitsSold       int64   `json:"unitsSold"`
	SalesAmount     float64 `json:"salesAmount"`
	CostOfGoodsSold float64 `json:"costOfGoodsSold"`
	GrossProfit     float64 `json:"grossProfit"`
	MarginPercent   float64 `json:"marginPercent"`
	CostPrice       float64 `json:"costPrice"`
	SellingPrice    float64 `json:"sellingPrice"`
	MRP             float64 `json:"mrp"`
	OnHandQuantity  int64   `json:"onHandQuantity"`
}
type ProfitPoint struct {
	Date            string  `json:"date"`
	SalesAmount     float64 `json:"salesAmount"`
	CostOfGoodsSold float64 `json:"costOfGoodsSold"`
	GrossProfit     float64 `json:"grossProfit"`
}
type ProfitReport struct {
	Period      SalesPeriod         `json:"period"`
	Filters     map[string]string   `json:"filters"`
	GroupBy     string              `json:"groupBy"`
	Summary     ProfitSummary       `json:"summary"`
	Purchases   PurchaseTotals      `json:"purchases"`
	Stock       StockValuation      `json:"stock"`
	Products    List[ProfitVariant] `json:"products"`
	Trend       List[ProfitPoint]   `json:"trend"`
	Expenses    map[string]float64  `json:"expensesByCategory"`
	Note        string              `json:"note"`
	GeneratedAt time.Time           `json:"generatedAt"`
}

func marginPercent(sales, profit int64) float64 {
	if sales == 0 {
		return 0
	}
	return float64((profit*10000+sales/2)/sales) / 100
}

type profitRow struct {
	row         ProfitVariant
	sales, cost int64
}
type profitPoint struct{ sales, cost int64 }

type profitAccumulator struct {
	filters                 salesFilters
	variants                map[string]Variant
	products                map[string]Product
	sales, cost, units      int64
	estimated, uncosted     int64
	invoices                int
	rows                    map[string]*profitRow
	points                  map[string]*profitPoint
	purchases, prod, distrb int64
	receipts                int
	returns                 int64
}

// addReturn deducts a customer return: its credit from sales and, for goods
// back in stock, their cost from cost of goods sold. Damaged goods stay a cost.
func (a *profitAccumulator) addReturn(r CustomerReturn) {
	if !a.filters.dates.matches(r.CreatedAt) {
		return
	}
	for _, l := range r.Lines {
		if !a.included(l.VariantID) {
			continue
		}
		row := a.row(l.VariantID, l.Name)
		cost := int64(0)
		if l.Condition == "good" {
			cost = cents(l.UnitCost) * l.Quantity
		}
		row.sales -= cents(l.Amount)
		row.cost -= cost
		row.row.UnitsSold -= l.Quantity
		a.sales -= cents(l.Amount)
		a.cost -= cost
		a.units -= l.Quantity
		a.returns += cents(l.Amount)
		key := salesBucket(r.CreatedAt, a.filters.groupBy)
		p := a.points[key]
		if p == nil {
			p = &profitPoint{}
			a.points[key] = p
		}
		p.sales -= cents(l.Amount)
		p.cost -= cost
	}
}

func newProfitAccumulator(f salesFilters, variants map[string]Variant, products map[string]Product) *profitAccumulator {
	return &profitAccumulator{filters: f, variants: variants, products: products, rows: map[string]*profitRow{}, points: map[string]*profitPoint{}}
}
func (a *profitAccumulator) included(variantID string) bool {
	v := a.variants[variantID]
	return (a.filters.variantID == "" || variantID == a.filters.variantID) && (a.filters.productID == "" || v.ProductID == a.filters.productID)
}
func (a *profitAccumulator) row(variantID, fallbackName string) *profitRow {
	r := a.rows[variantID]
	if r == nil {
		v := a.variants[variantID]
		name := v.Name
		if name == "" {
			name = fallbackName
		}
		productName := a.products[v.ProductID].Name
		if productName == "" {
			productName = "Product unavailable"
		}
		r = &profitRow{row: ProfitVariant{ProductID: v.ProductID, ProductName: productName, VariantID: variantID, VariantName: name, CostPrice: v.CostPrice, SellingPrice: v.Price, MRP: v.MRP}}
		a.rows[variantID] = r
	}
	return r
}

// addInvoice counts net line revenue and the cost snapshotted on the line.
func (a *profitAccumulator) addInvoice(inv Invoice) {
	if inv.Status != "issued" || !a.filters.dates.matches(inv.CreatedAt) {
		return
	}
	var sales, cost int64
	counted := false
	for _, line := range inv.Lines {
		if !a.included(line.VariantID) {
			continue
		}
		counted = true
		unit := int64(0)
		switch {
		case line.UnitCost != nil:
			unit = cents(*line.UnitCost)
		case cents(a.variants[line.VariantID].CostPrice) > 0:
			unit = cents(a.variants[line.VariantID].CostPrice)
			a.estimated += line.Quantity
		default:
			a.uncosted += line.Quantity
		}
		r := a.row(line.VariantID, line.Name)
		r.sales += cents(line.Amount)
		r.cost += unit * line.Quantity
		r.row.UnitsSold += line.Quantity
		sales += cents(line.Amount)
		cost += unit * line.Quantity
		a.units += line.Quantity
	}
	if !counted {
		return
	}
	a.sales += sales
	a.cost += cost
	a.invoices++
	key := salesBucket(inv.CreatedAt, a.filters.groupBy)
	p := a.points[key]
	if p == nil {
		p = &profitPoint{}
		a.points[key] = p
	}
	p.sales += sales
	p.cost += cost
}

// addPurchase counts receipts dated in the period, split by stock type.
func (a *profitAccumulator) addPurchase(po PurchaseOrder) {
	cost := map[string]int64{}
	for _, l := range po.Lines {
		cost[l.VariantID] = cents(l.UnitCost)
	}
	for _, r := range po.Receipts {
		if !a.filters.dates.matches(r.ReceivedAt) {
			continue
		}
		var amount int64
		for _, it := range r.Items {
			if a.included(it.VariantID) {
				amount += cost[it.VariantID] * it.Quantity
			}
		}
		if amount == 0 && (a.filters.variantID != "" || a.filters.productID != "") {
			continue
		}
		a.receipts++
		a.purchases += amount
		if po.StockType == StockProduction {
			a.prod += amount
		} else {
			a.distrb += amount
		}
	}
}

func (a *profitAccumulator) result(onHand map[string]int64, p, trendPage Page, now time.Time) ProfitReport {
	f := a.filters
	out := ProfitReport{Period: f.period, Filters: map[string]string{}, GroupBy: f.groupBy, GeneratedAt: now.UTC()}
	out.Note = "Gross profit = net invoice sales (after returns) minus the average purchase cost of the units sold. Net profit = gross profit minus recorded expenses. Cancelled invoices are excluded."
	for key, value := range map[string]string{"productId": f.productID, "variantId": f.variantID} {
		if value != "" {
			out.Filters[key] = value
		}
	}
	out.Summary = ProfitSummary{SalesAmount: money(a.sales), CostOfGoodsSold: money(a.cost), GrossProfit: money(a.sales - a.cost), MarginPercent: marginPercent(a.sales, a.sales-a.cost), UnitsSold: a.units, InvoiceCount: a.invoices, EstimatedUnits: a.estimated, UncostedUnits: a.uncosted, ReturnsAmount: money(a.returns), NetProfit: money(a.sales - a.cost)}
	out.Expenses = map[string]float64{}
	out.Purchases = PurchaseTotals{Total: money(a.purchases), Production: money(a.prod), Distribution: money(a.distrb), ReceiptCount: a.receipts}
	var qty, costV, sellV, mrpV int64
	for id, n := range onHand {
		if n <= 0 || !a.included(id) {
			continue
		}
		v, ok := a.variants[id]
		if !ok {
			continue
		}
		qty += n
		costV += cents(v.CostPrice) * n
		sellV += cents(v.Price) * n
		mrpV += cents(v.MRP) * n
		if v.IsActive {
			a.row(id, v.Name).row.OnHandQuantity = n
		}
	}
	out.Stock = StockValuation{OnHandQuantity: qty, CostValue: money(costV), SellingValue: money(sellV), MRPValue: money(mrpV), PotentialProfit: money(sellV - costV)}
	rows := []ProfitVariant{}
	for _, r := range a.rows {
		v := r.row
		v.SalesAmount, v.CostOfGoodsSold, v.GrossProfit = money(r.sales), money(r.cost), money(r.sales-r.cost)
		v.MarginPercent = marginPercent(r.sales, r.sales-r.cost)
		rows = append(rows, v)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].GrossProfit != rows[j].GrossProfit {
			return rows[i].GrossProfit > rows[j].GrossProfit
		}
		if rows[i].OnHandQuantity != rows[j].OnHandQuantity {
			return rows[i].OnHandQuantity > rows[j].OnHandQuantity
		}
		return rows[i].VariantID < rows[j].VariantID
	})
	out.Products = salesPage(rows, p)
	points := []ProfitPoint{}
	start := f.dates.From.In(tripTimezone)
	if f.groupBy == "month" {
		start = time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, tripTimezone)
	}
	for at := start; at.Before(f.dates.Until); {
		key := salesBucket(at, f.groupBy)
		pt := ProfitPoint{Date: key}
		if v := a.points[key]; v != nil {
			pt.SalesAmount, pt.CostOfGoodsSold, pt.GrossProfit = money(v.sales), money(v.cost), money(v.sales-v.cost)
		}
		points = append(points, pt)
		if f.groupBy == "month" {
			at = at.AddDate(0, 1, 0)
		} else {
			at = at.AddDate(0, 0, 1)
		}
	}
	out.Trend = salesPage(points, trendPage)
	return out
}

// ProfitReport reads one snapshot and never stores totals.
func (s *Store) ProfitReport(ctx context.Context, a Actor, values map[string]string, p, trendPage Page) (ProfitReport, error) {
	var out ProfitReport
	if err := allow(a, Admin, Manager); err != nil {
		return out, err
	}
	values = map[string]string{"dateFrom": values["dateFrom"], "dateTo": values["dateTo"], "productId": values["productId"], "variantId": values["variantId"], "groupBy": values["groupBy"]}
	f, err := parseSalesFilters(values, s.now())
	if err != nil {
		return out, err
	}
	if err := ValidatePage(p); err != nil {
		return out, err
	}
	if err := ValidatePage(trendPage); err != nil {
		return out, err
	}
	ctx = database.WithAccount(ctx, a.AccountID)
	err = s.db.WithTx(ctx, func(sc mongo.SessionContext) error {
		catalog, err := readAll[Product](sc, s.col("products"), bson.M{}, bson.D{})
		if err != nil {
			return err
		}
		variants, err := readAll[Variant](sc, s.col("variants"), bson.M{}, bson.D{})
		if err != nil {
			return err
		}
		byProduct, byVariant := map[string]Product{}, map[string]Variant{}
		for _, v := range catalog {
			byProduct[v.ProductID] = v
		}
		for _, v := range variants {
			byVariant[v.VariantID] = v
		}
		if f.productID != "" {
			if _, ok := byProduct[f.productID]; !ok {
				return apperr.NotFound()
			}
		}
		if f.variantID != "" {
			v, ok := byVariant[f.variantID]
			if !ok {
				return apperr.NotFound()
			}
			if f.productID != "" && v.ProductID != f.productID {
				return apperr.Validation("Selected variant does not belong to the selected product")
			}
		}
		acc := newProfitAccumulator(f, byVariant, byProduct)
		cur, err := s.col("invoices").Find(sc, bson.M{"status": "issued", "createdAt": f.dates.query()}, options.Find().SetBatchSize(500))
		if err != nil {
			return err
		}
		for cur.Next(sc) {
			var inv Invoice
			if err := cur.Decode(&inv); err != nil {
				_ = cur.Close(sc)
				return err
			}
			acc.addInvoice(inv)
		}
		err = cur.Err()
		_ = cur.Close(sc)
		if err != nil {
			return err
		}
		pos, err := readAll[PurchaseOrder](sc, s.col("purchaseOrders"), bson.M{"receipts.receivedAt": f.dates.query()}, bson.D{})
		if err != nil {
			return err
		}
		for _, po := range pos {
			acc.addPurchase(po)
		}
		returns, err := readAll[CustomerReturn](sc, s.col("customerReturns"), bson.M{"createdAt": f.dates.query()}, bson.D{})
		if err != nil {
			return err
		}
		for _, r := range returns {
			acc.addReturn(r)
		}
		stocks, err := readAll[Stock](sc, s.col("stocks"), bson.M{"quantity": bson.M{"$gt": 0}}, bson.D{})
		if err != nil {
			return err
		}
		onHand := map[string]int64{}
		for _, row := range stocks {
			onHand[row.VariantID] += row.Quantity
		}
		out = acc.result(onHand, p, trendPage, s.now())
		if f.productID == "" && f.variantID == "" {
			byCategory, total, err := s.expenseTotals(sc, f.dates)
			if err != nil {
				return err
			}
			for k, v := range byCategory {
				out.Expenses[k] = money(v)
			}
			out.Summary.Expenses = money(total)
			out.Summary.NetProfit = money(cents(out.Summary.GrossProfit) - total)
		}
		return nil
	})
	return out, err
}
