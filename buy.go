package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
	"github.com/grodt-app/grodt/sdk/wire"
)

// Buying a series: the view series is its buy form, live, with MÁK's quote or the user's statement figures
// over it, and its submit runs the action buy. The action creates the series' instrument of the kind hu-gov-bond when
// the user has none yet, then commits one batch: the buy, and its purchase details in the owner collection purchases,
// under the buy's batch key, so that the valuation finds them from a lot's Key.
//
// After the buy is written, the coupons job runs at once (Call.Jobs().Enqueue), so that the coupons follow it.
//
// The buy's quantity is the face amount, in units of 1 of the currency (1 Ft, 1 EUR); its price the clean price per
// unit of face (99.852 % is 0.99852), to 8 decimals; its amount the cash paid, face × (clean + accrued) ÷ 100 rounded
// to the currency's minor unit, or the statement's total exactly as the user typed it.

// bondKind is the plugin's instrument kind (manifest.json).
const bondKind = "hu-gov-bond"

const colPurchases = "purchases"

// Purchase is a document of the owner collection purchases, under the batch key of the buy it details: what the buy
// does not hold. Clean and Accrued are in % of par: the buy's price is Clean ÷ 100. Amount is the buy's amount, the
// cash paid, in Currency.
//
// Source is "quote", MÁK's quote, or "statement", the user's MÁK statement. Price says where Clean comes from: "mak",
// MÁK's sale price that day; "manual", the user's own price of the day (manual.go); "estimated", interpolated between
// the prices of PriceDates, MÁK's or the user's; "statement", typed from it;
// "derived", the statement's total less the accrued interest. AccruedFrom says where Accrued comes from: "mak", MÁK's
// figure that day; "computed", the plugin's (accrual.go); "statement", the statement's total less its clean price.
type Purchase struct {
	V           int             `json:"v"`
	Code        string          `json:"code"`
	Date        string          `json:"date"`
	Face        decimal.Decimal `json:"face"`
	Currency    string          `json:"currency"`
	Clean       decimal.Decimal `json:"clean"`
	Accrued     decimal.Decimal `json:"accrued"`
	Amount      decimal.Decimal `json:"amount"`
	Source      string          `json:"source"`
	Price       string          `json:"price"`
	PriceDates  []string        `json:"priceDates,omitempty"`
	AccruedFrom string          `json:"accruedFrom"`
	Settlement  string          `json:"settlement"`
}

// ledgerWriter is the owner's ledger, as buying and selling write to it: the core's, or a fake in tests.
type ledgerWriter interface {
	// today is the owner's today, "" while they have no time zone.
	today() (string, error)
	// commit commits the operations as one batch.
	commit(ops []wire.BatchOperation) ([]sdk.Result, error)
	// enqueue queues a run of the plugin's own job, for the owner.
	enqueue(job string) error
}

// ledger is the owner's ledger, as buying uses it: the core's, or a fake in tests.
type ledger interface {
	ledgerWriter
	// instrument creates the instrument, or returns the one that exists, and returns its id.
	instrument(i sdk.NewInstrument) (string, error)
}

// callLedger is the ledger of a call of the core.
type callLedger struct{ c *sdk.Call }

func (l callLedger) today() (string, error) { return l.c.Today() }

func (l callLedger) instrument(i sdk.NewInstrument) (string, error) { return l.c.CreateInstrument(i) }

func (l callLedger) commit(ops []wire.BatchOperation) ([]sdk.Result, error) {
	b := &sdk.Batch{}
	for _, op := range ops {
		switch op.Op {
		case "createTransaction":
			b.CreateTransaction(op.Key, *op.Transaction)
		case "putDocument":
			b.PutDocument(op.Collection, op.DocumentKey, op.Document)
		default:
			return nil, fmt.Errorf("a buy or a sale writes no %s", op.Op)
		}
	}
	return l.c.Commit(b)
}

func (l callLedger) enqueue(job string) error {
	_, _, err := l.c.Jobs().Enqueue(job, nil)
	return err
}

// buyInput is a purchase as the form's values give it.
type buyInput struct {
	account, portfolio string
	date               time.Time
	face               decimal.Decimal
	settlement         string
	statement          bool
	clean, total       *decimal.Decimal // the statement's, nil when not given
}

// readBuy reads the form's values for x, with the owner's today ("" while unknown), into a purchase, or says what is
// wrong with each field that is, by its name. A field left empty that is required says so. The errors hold no date:
// the series' terms over the form show its issue date and maturity.
func readBuy(x Series, values map[string]string, today string) (buyInput, map[string]string) {
	in := buyInput{account: values["accountId"], portfolio: values["portfolioId"]}
	errs := map[string]string{}
	in.date = readDate(values, "Pick the purchase date.", errs, func(date string) string {
		switch {
		case date < x.IssueDate:
			return "Before the series' issue date."
		case date >= x.Maturity:
			return "On or after the series' maturity."
		case today != "" && date > today:
			return "After today."
		}
		return ""
	})
	in.face = readFace(x, values, errs)
	in.settlement = readSettlement(values, errs)
	in.statement, in.clean, in.total = readSource(x, values, purchaseStatement, errs)
	return in, errs
}

// readDate reads the value date into errs' field date: missing says required, and wrong says what is wrong with a
// date that is one, "" for nothing.
func readDate(values map[string]string, required string, errs map[string]string,
	wrong func(date string) string) time.Time {
	v := values["date"]
	d, err := parseDay(v)
	switch {
	case v == "":
		errs["date"] = required
	case err != nil:
		errs["date"] = "Not a date."
	default:
		if why := wrong(v); why != "" {
			errs["date"] = why
		} else {
			return d
		}
	}
	return time.Time{}
}

// readFace reads the value face, a positive multiple of a unit of x's face, into errs' field face when it is not one.
func readFace(x Series, values map[string]string, errs map[string]string) decimal.Decimal {
	unit := decimal.NewFromInt(max(1, faceUnit[x.Type]))
	switch f, err := decimal.NewFromString(values["face"]); {
	case values["face"] == "":
		errs["face"] = "Enter the face amount."
	case err != nil:
		errs["face"] = "Not a number."
	case !f.IsPositive():
		errs["face"] = "Must be more than zero."
	case !f.Mod(unit).IsZero():
		if unit.Equal(decimal.NewFromInt(1)) {
			errs["face"] = "A whole number of " + x.Currency + ": the face of one unit is 1 " + x.Currency + "."
		} else {
			errs["face"] = fmt.Sprintf("A multiple of %s %s: the face of one %s is %s %s.", unit, x.Currency,
				typeLabel(x.Type), unit, x.Currency)
		}
	default:
		return f
	}
	return decimal.Zero
}

// readSettlement reads the value cash: true is the account's cash, false, empty or missing is outside Grodt.
func readSettlement(values map[string]string, errs map[string]string) string {
	switch v := values["cash"]; v {
	case "true":
		return "cash"
	case "false", "":
		return "external"
	}
	errs["cash"] = "Choose whether it uses the account's cash."
	return ""
}

// statementFields is how a form names a statement's figures, a purchase's or a sale's: the price's field and the word
// naming the price in errors, and the day's accrued interest the figures take when the statement gives one of them
// alone.
type statementFields struct {
	price, priceWord string
	accrued          func(s store, x Series, d time.Time) (accrued, error)
}

// purchaseStatement is a purchase's statement figures: its clean price, and the day's accrued interest.
var purchaseStatement = statementFields{price: "statementClean", priceWord: "clean price", accrued: accruedOn}

// readSource reads the value source, MÁK's quote or the user's statement, and with the statement its two figures: the
// price under sf's field, named in its errors, and the total under statementTotal, nil each when not given; at least
// one is.
func readSource(x Series, values map[string]string, sf statementFields,
	errs map[string]string) (statement bool, price, total *decimal.Decimal) {
	priceField, priceWord := sf.price, sf.priceWord
	switch values["source"] {
	case "", "quote":
		return false, nil, nil
	case "statement":
	default:
		errs["source"] = "Choose MÁK's quote or your statement."
		return false, nil, nil
	}
	minor := minorUnits[x.Currency]
	for _, f := range []struct {
		name string
		to   **decimal.Decimal
	}{{priceField, &price}, {"statementTotal", &total}} {
		v := values[f.name]
		if v == "" {
			continue
		}
		d, err := decimal.NewFromString(v)
		switch {
		case err != nil:
			errs[f.name] = "Not a number."
		case !d.IsPositive():
			errs[f.name] = "Must be more than zero."
		case f.name == "statementTotal" && d.Exponent() < -minor && !d.Equal(d.Round(minor)):
			errs[f.name] = fmt.Sprintf("%s has %d decimals: enter the total as on the statement.", x.Currency, minor)
		default:
			*f.to = &d
		}
	}
	if price == nil && total == nil && errs[priceField] == "" && errs["statementTotal"] == "" {
		errs[priceField] = "Enter the " + priceWord + " or the total from your statement, or both."
	}
	return true, price, total
}

// figures is a purchase's figures as the buy and its details hold them, and the quote they come from, if any.
type figures struct {
	Purchase
	quote   *quote
	accrued *accrued // the accrued interest MÁK's or the plugin's, when the figures use it
}

// figuresOf works out the purchase in of x: from MÁK's quote, or from the statement's figures. An error on a field
// is one the user mends there, by its name; any other error is the store's.
func figuresOf(s store, x Series, in buyInput) (figures, map[string]string, error) {
	f := figures{Purchase: Purchase{V: 1, Code: x.Code, Date: in.date.Format(time.DateOnly), Face: in.face,
		Currency: x.Currency, Settlement: in.settlement}}
	var nq noQuote
	if !in.statement {
		q, err := quoteOn(s, x, in.date)
		if errors.As(err, &nq) {
			return figures{}, map[string]string{"source": short(nq.text() + " Enter the figures from your MÁK statement.")},
				nil
		}
		if err != nil {
			return figures{}, nil, err
		}
		f.quote, f.accrued = &q, &q.Accrued
		f.Source, f.Clean, f.Accrued, f.PriceDates = "quote", q.Clean, q.Accrued.Value, q.PriceDates
		f.Price, f.AccruedFrom = "mak", from(q.Accrued)
		switch {
		case q.Manual:
			f.Price = "manual"
		case q.Estimated:
			f.Price = "estimated"
		}
		f.Amount = cash(in.face, f.Clean, f.Accrued, x.Currency)
		return f, nil, nil
	}
	f.Source = "statement"
	st, errs, err := fromStatement(s, x, in.date, in.face, in.clean, in.total, purchaseStatement)
	if err != nil || len(errs) > 0 {
		return figures{}, errs, err
	}
	f.Clean, f.Accrued, f.Amount, f.Price, f.AccruedFrom, f.accrued = st.price, st.accrued, st.amount, st.priceFrom,
		st.accruedFrom, st.acc
	return f, nil, nil
}

// stated is a purchase's or a sale's figures from the user's statement: the price (a purchase's clean price, a sale's
// buy-back price) and the accrued interest in % of par, and the amount, with where the price comes from, "statement"
// or "derived" (the total less the accrued interest), and the accrued interest, "statement" (the total less the
// price), "mak" or "computed"; acc is the day's accrued interest when it is used.
type stated struct {
	price, accrued, amount decimal.Decimal
	priceFrom, accruedFrom string
	acc                    *accrued
}

// fromStatement works out a purchase or a sale of face of x on d from the statement's price and total, either nil
// when not given: with both, the accrued interest is what the total holds beyond the price; with the price alone, the
// total is face × (price + the day's accrued interest, by sf) ÷ 100, rounded (cash); with the total alone, the price
// is what it holds beyond the day's accrued interest. An error on a field is one the user mends there, by its name,
// sf's for the price; any other error is the store's.
func fromStatement(s store, x Series, d time.Time, face decimal.Decimal, price, total *decimal.Decimal,
	sf statementFields) (stated, map[string]string, error) {
	priceField, priceWord := sf.price, sf.priceWord
	if price != nil && total != nil {
		st := stated{price: price.Round(priceDecimals), amount: *total, priceFrom: "statement", accruedFrom: "statement"}
		if total.LessThan(leastTotal(x, face, st.price)) {
			// No amount in the error: the view shows the least total as a value (leastTotalNodes).
			return stated{}, map[string]string{"statementTotal": "Less than the face amount at the " + priceWord + "."},
				nil
		}
		st.accrued = total.Shift(2).DivRound(face, 20).Sub(st.price).Round(priceDecimals)
		return st, nil, nil
	}
	a, err := sf.accrued(s, x, d)
	var nq noQuote
	if errors.As(err, &nq) {
		field := priceField
		if price == nil {
			field = "statementTotal"
		}
		return stated{}, map[string]string{field: short(nq.text() + " Enter both the " + priceWord + " and the total.")},
			nil
	}
	if err != nil {
		return stated{}, nil, err
	}
	st := stated{accrued: a.Value, accruedFrom: from(a), acc: &a}
	if price != nil {
		st.price, st.priceFrom = price.Round(priceDecimals), "statement"
		st.amount = cash(face, st.price, st.accrued, x.Currency)
		return st, nil, nil
	}
	// The total alone: the price is what it holds beyond the accrued interest.
	st.amount, st.priceFrom = *total, "derived"
	st.price = total.Shift(2).DivRound(face, 20).Sub(st.accrued).Round(priceDecimals)
	if !st.price.IsPositive() {
		return stated{}, map[string]string{"statementTotal": "Not more than the accrued interest of the face amount."}, nil
	}
	return st, nil, nil
}

// leastTotal is the least total a statement's price allows for face of x: the face amount at the price, face × price
// ÷ 100, rounded to the currency's minor unit.
func leastTotal(x Series, face, price decimal.Decimal) decimal.Decimal {
	return face.Mul(price.Round(priceDecimals)).Shift(-2).Round(minorUnits[x.Currency])
}

// leastTotalNodes is, when the statement's price and total of face of x are both given and the total is less than the
// price allows, the least total as a money value, beside the field's error, which holds no amount; else
// none.
func leastTotalNodes(x Series, face decimal.Decimal, price, total *decimal.Decimal, sf statementFields) []sdk.Element {
	if price == nil || total == nil || !face.IsPositive() {
		return nil
	}
	least := leastTotal(x, face, *price)
	if !total.LessThan(least) {
		return nil
	}
	return []sdk.Element{sdk.List{Items: listItems([]listRow{{Title: sdk.TextValue("Least total at that " + sf.priceWord),
		Detail: new(sdk.TextValue("The face amount at it, rounded")), Value: new(sdk.MoneyValue(least, x.Currency))}})}}
}

// from is AccruedFrom for a.
func from(a accrued) string {
	if a.FromMAK {
		return "mak"
	}
	return "computed"
}

// short is s cut to what a field's error may hold.
func short(s string) string {
	if r := []rune(s); len(r) > sdk.MaxLabel {
		return string(r[:sdk.MaxLabel-1]) + "…"
	}
	return s
}

// buyPrefix starts the batch key of every buy (buyKey).
const buyPrefix = "buy/"

// buyKey is the batch key of the buy of the series code in the flow flowKey, and of its purchase details' document.
func buyKey(code, flowKey string) string { return buyPrefix + code + "/" + flowKey }

// buy is the action buy: it buys the parameter series as the form's values say, in one batch. A value the user can
// mend is answered as a field error; a batch the core refuses, as a message.
func buy(s store, l ledger, req sdk.ActionRequest) (sdk.ActionResult, error) {
	x, err := seriesOf(s, req.Params["series"])
	if err != nil {
		return nil, err
	}
	if !x.Supported {
		return sdk.MessageResult{Text: "Its type, " + typeLabel(x.Type) + ", is not supported yet: it cannot be bought."}, nil
	}
	if _, err := minorUnit(x); err != nil {
		return sdk.MessageResult{Text: "It cannot be bought: " + err.Error() + "."}, nil
	}
	if req.FlowKey == nil {
		return nil, errors.New("the action has no flow key")
	}
	today, err := l.today()
	if err != nil {
		return nil, err
	}
	in, errs := readBuy(x, req.Values, today)
	if len(errs) > 0 {
		return sdk.FieldErrorsResult{Fields: errs}, nil
	}
	f, errs, err := figuresOf(s, x, in)
	if err != nil {
		return nil, err
	}
	if len(errs) > 0 {
		return sdk.FieldErrorsResult{Fields: errs}, nil
	}
	id, err := l.instrument(sdk.NewInstrument{Kind: bondKind, Symbol: x.Code, Currency: x.Currency,
		Name: typeLabel(x.Type) + " " + x.Name})
	if err != nil {
		return nil, err
	}
	key := buyKey(x.Code, *req.FlowKey)
	doc, err := json.Marshal(f.Purchase)
	if err != nil {
		return nil, err
	}
	price := f.Clean.Shift(-2)
	results, err := l.commit([]wire.BatchOperation{
		{Op: "createTransaction", Key: key, Transaction: &sdk.NewTransaction{
			Type: "buy", AccountID: in.account, PortfolioID: in.portfolio, Date: f.Date, InstrumentID: id,
			Quantity: &in.face, Price: &price, Amount: &sdk.Money{Amount: f.Amount, Currency: x.Currency},
			Settlement: in.settlement,
		}},
		{Op: "putDocument", Key: "purchase/" + x.Code + "/" + *req.FlowKey, Collection: colPurchases, DocumentKey: key,
			Document: doc},
	})
	var refusal *sdk.Refusal
	switch {
	case errors.As(err, &refusal) && refusal.Code == "key_reused":
		return sdk.MessageResult{Text: "This purchase was added already, with other figures. Close Add transaction " +
			"and open it again to add another."}, nil
	case errors.As(err, &refusal):
		return sdk.MessageResult{Text: short("Not added: " + refusal.Reason)}, nil
	case err != nil:
		return nil, err
	case len(results) > 0 && results[0].DeletedByOwner:
		return sdk.MessageResult{Text: "Not added: you deleted this purchase. Close Add transaction and open it " +
			"again to add it anew."}, nil
	}
	if len(results) > 0 && !results[0].Duplicate {
		// The coupons follow the buy at once; the daily run catches up when this fails, so the buy stands.
		_ = l.enqueue(couponsJobKey)
	}
	return sdk.CloseResult{}, nil
}

// seriesOf is the catalogue's series code.
func seriesOf(s store, code string) (Series, error) {
	var x Series
	found, err := s.get(colSeries, code, &x)
	if err != nil {
		return Series{}, err
	}
	if !found {
		return Series{}, fmt.Errorf("the catalogue has no series %q", code)
	}
	return x, nil
}

// seriesView is the view series: the buy form of the parameter series, with its quote over it as the user types, its
// terms, the user's newest manual prices of it, and the rates MÁK publishes for it. A series of a type not supported yet shows its terms and says so.
func seriesView(s store, l ledger, req sdk.ViewRequest) (sdk.View, error) {
	x, err := seriesOf(s, req.Params["series"])
	if err != nil {
		return sdk.View{}, err
	}
	nodes := []sdk.Element{headingNode(x.Name + " · " + x.Code)}
	_, unknown := minorUnit(x)
	switch {
	case !x.Supported:
		nodes = append(nodes, paragraph("Its type, "+typeLabel(x.Type)+", is not supported yet: "+
			"it cannot be bought."))
	case unknown != nil:
		nodes = append(nodes, paragraph("It cannot be bought: "+unknown.Error()+"."))
	}
	nodes = append(nodes, termsList(x))
	if x.Supported && unknown == nil {
		today, err := l.today()
		if err != nil {
			return sdk.View{}, err
		}
		values := req.Values
		if values == nil {
			// The form as it opens: the date starts on today when today is a day the series can be bought.
			values = map[string]string{}
			if today != "" && today >= x.IssueDate && today < x.Maturity {
				values["date"] = today
			}
		}
		quoted, err := quoteNodes(s, x, values, today)
		if err != nil {
			return sdk.View{}, err
		}
		req.Values = values
		nodes = append(nodes, buyForm(x, req, quoted))
		manualBlocks, err := manualPricesNodes(s, x)
		if err != nil {
			return sdk.View{}, err
		}
		nodes = append(nodes, manualBlocks...)
	}
	rates, err := rateNodes(s, x)
	if err != nil {
		return sdk.View{}, err
	}
	return sdk.View{Nodes: append(nodes, rates...)}, nil
}

// termsList is the terms of x and its prices on the newest settle date.
func termsList(x Series) sdk.Element {
	num := func(d *decimal.Decimal, none string) *sdk.Value {
		if d == nil {
			return new(sdk.TextValue(none))
		}
		return new(sdk.NumberValue(*d))
	}
	rate := listRow{Title: sdk.TextValue("Current rate, % a year")}
	switch r := x.CurrentRate; {
	case x.Type == DKJ:
		rate.Value = new(sdk.TextValue("No coupon: a discount bill"))
	case r == nil:
		rate.Value = new(sdk.TextValue("No rate yet"))
	case r.Pending:
		rate.Value = new(sdk.TextValue("Rate pending"))
	case r.Rate != nil:
		rate.Value = new(sdk.NumberValue(*r.Rate))
	default:
		rate.Value = new(sdk.TextValue(r.Low.String() + "–" + r.High.String()))
	}
	return sdk.List{Items: listItems([]listRow{
		{Title: sdk.TextValue("Type"), Value: new(sdk.TextValue(typeLabel(x.Type)))},
		{Title: sdk.TextValue("Currency"), Value: new(sdk.TextValue(x.Currency))},
		{Title: sdk.TextValue("Issue date"), Value: new(sdk.DateValue(x.IssueDate))},
		{Title: sdk.TextValue("Maturity"), Value: new(sdk.DateValue(x.Maturity))},
		rate,
		{Title: sdk.TextValue("MÁK's prices for"), Value: new(sdk.DateValue(x.Price.Date))},
		{Title: sdk.TextValue("Sale price, % of par"), Value: num(x.Price.Ask, "Not on sale")},
		{Title: sdk.TextValue("Buy-back price, % of par"), Value: num(x.Price.Bid, "None published")},
		{Title: sdk.TextValue("Accrued interest, % of par"), Value: num(x.Price.Accrued, "None published")},
	})}
}

// quoteNodes is what the purchase the values describe costs, as the user types: MÁK's quote, or the statement's
// figures, with where each comes from; or what is still missing.
func quoteNodes(s store, x Series, values map[string]string, today string) ([]sdk.Element, error) {
	in, errs := readBuy(x, values, today)
	for _, field := range []string{"date", "face", "cash", "source", "statementClean", "statementTotal"} {
		if why := errs[field]; why != "" {
			return []sdk.Element{paragraph("To work out the purchase: " + lower(why))}, nil
		}
	}
	f, errs, err := figuresOf(s, x, in)
	if err != nil {
		return nil, err
	}
	for _, field := range []string{"source", "statementClean", "statementTotal"} {
		if why := errs[field]; why != "" {
			return append([]sdk.Element{paragraph(why)},
				leastTotalNodes(x, in.face, in.clean, in.total, purchaseStatement)...), nil
		}
	}
	heading := "MÁK's quote"
	switch {
	case f.Source == "statement":
		heading = "Your statement's purchase"
	case f.Price == "manual":
		heading = "The quote at your price"
	}
	nodes := []sdk.Element{headingNode(heading)}
	var estimate []listRow
	if q := f.quote; q != nil && q.Estimated {
		text := "Estimated: MÁK published no price for that day. The clean price is interpolated by days between its " +
			"sale prices of the two dates below; the accrued interest is computed for that day."
		if slices.Contains(q.Own, true) {
			text = "Estimated: no price was published or entered for that day. The clean price is interpolated by days " +
				"between the sale prices of the two dates below, yours or MÁK's; the accrued interest is computed for " +
				"that day."
		}
		nodes = append(nodes, paragraph(text))
		estimate = estimateRows(q.PriceDates, q.Own)
	}
	cleanFrom := map[string]string{"mak": "MÁK's sale price that day", "manual": "Your price that day",
		"estimated": "Estimated",
		"statement": "From your statement", "derived": "Your total less the accrued interest"}[f.Price]
	accruedRow := []listRow{{Title: sdk.TextValue("Accrued interest, % of par"),
		Detail: new(sdk.TextValue("Your total less the clean price")), Value: new(sdk.NumberValue(f.Accrued))}}
	if f.accrued != nil {
		accruedRow = accruedRows("Accrued interest, % of par", *f.accrued, x.Type)
	}
	totalFrom := "As on your statement"
	if f.Source == "quote" || f.Price == "statement" && f.AccruedFrom != "statement" {
		totalFrom = roundedTo(x.Currency)
	}
	rows := []listRow{
		{Title: sdk.TextValue("Purchase date"), Value: new(sdk.DateValue(f.Date))},
		{Title: sdk.TextValue("Clean price, % of par"), Detail: new(sdk.TextValue(cleanFrom)),
			Value: new(sdk.NumberValue(f.Clean))},
	}
	rows = append(append(rows, estimate...), accruedRow...)
	rows = append(rows,
		listRow{Title: sdk.TextValue("Face amount"), Value: new(sdk.MoneyValue(f.Face, x.Currency))},
		listRow{Title: sdk.TextValue("Total"), Detail: new(sdk.TextValue(totalFrom)),
			Value: new(sdk.MoneyValue(f.Amount, x.Currency))},
	)
	return append(nodes, sdk.List{Items: listItems(rows)}), nil
}

// estimateRows is the dates an estimate between two days is from, each named as the user's price or MÁK's, as rows.
func estimateRows(dates []string, own []bool) []listRow {
	var rows []listRow
	for i, side := range []string{"before", "after"} {
		if i >= len(dates) {
			break
		}
		title := "Price published " + side
		if own[i] {
			title = "Your price " + side
		}
		rows = append(rows, listRow{Title: sdk.TextValue(title), Value: new(sdk.DateValue(dates[i]))})
	}
	return rows
}

// describeAccrued says where a's figure comes from, for a series of the type typ, without a date: accruedRows gives
// the date it names.
func describeAccrued(a accrued, typ string) string {
	switch {
	case a.FromMAK:
		return "MÁK's figure that day"
	case a.Pending:
		return "Rate pending: the period's rate is not announced, so nothing has accrued"
	case a.ExCoupon:
		return "Nothing: after the record date of the coupon paid on the date below, which goes to the seller"
	case a.Period != nil:
		return string(conventions[typ].dayCount) + ", at the period's rate since its first day, below"
	}
	return "None: a discount bill pays no interest"
}

// accruedRows is the row of the accrued interest a, titled title, with where it comes from, and the rows of the date
// and rate that names, if any: the coupon a record date passed gives away, or the rate a year, as a ratio, and the
// first day of the period it accrues in.
func accruedRows(title string, a accrued, typ string) []listRow {
	rows := []listRow{{Title: sdk.TextValue(title), Detail: new(sdk.TextValue(describeAccrued(a, typ))),
		Value: new(sdk.NumberValue(a.Value))}}
	switch {
	case a.FromMAK || a.Pending || a.Period == nil:
	case a.ExCoupon:
		rows = append(rows, listRow{Title: sdk.TextValue("Coupon paid on"),
			Value: new(sdk.DateValue(Roll(a.Period.end).Format(time.DateOnly)))})
	default:
		rows = append(rows,
			listRow{Title: sdk.TextValue("Period's rate a year"), Value: new(percent(*a.Period.rate))},
			listRow{Title: sdk.TextValue("Period's first day"),
				Value: new(sdk.DateValue(a.Period.start.Format(time.DateOnly)))})
	}
	return rows
}

// lower is s with its first letter in lower case, unless it begins a word in capitals, such as HUF.
func lower(s string) string {
	r := []rune(s)
	if len(r) < 2 || unicode.IsUpper(r[1]) {
		return s
	}
	return string(unicode.ToLower(r[0])) + string(r[1:])
}

// buyForm is the form of the purchase, live, whose submit runs the action buy.
func buyForm(x Series, req sdk.ViewRequest, quote []sdk.Element) sdk.Form {
	v := req.Values
	dec := func(name string) string {
		if d, err := decimal.NewFromString(v[name]); err == nil {
			return d.String()
		}
		return ""
	}
	price := []sdk.Element{
		sdk.SelectField{Name: "source", Label: sdk.W("Price"), DefaultValue: v["source"], Options: []sdk.Option{
			{Value: "quote", Label: "MÁK's quote"}, {Value: "statement", Label: "My MÁK statement"}}},
	}
	if v["source"] == "statement" {
		price = append(price,
			sdk.MoneyField{Name: "statementClean", Label: sdk.W("Clean price · %"),
				DefaultValue: dec("statementClean")},
			sdk.MoneyField{Name: "statementTotal", Label: sdk.W("Total paid · " + x.Currency),
				DefaultValue: dec("statementTotal")},
		)
	}
	children := []sdk.Element{
		sdk.AmountField{Name: "face", Label: sdk.W("Face amount · " + x.Currency), DefaultValue: dec("face"), Required: true},
		sdk.Group{Children: price},
	}
	children = append(children, quote...)
	children = append(children, sdk.Group{Children: []sdk.Element{
		sdk.DateField{Name: "date", Label: sdk.W("Purchase date"), DefaultValue: v["date"], Required: true},
		sdk.PortfolioField{Name: "portfolioId", Label: sdk.W("Portfolio"), DefaultValue: v["portfolioId"]},
		sdk.AccountField{Name: "accountId", Label: sdk.W("Account"), DefaultValue: v["accountId"]},
		sdk.Switch{Name: "cash", Label: sdk.W("Use the account's cash"), Checked: v["cash"] == "true"},
	}})
	children = append(children, sdk.Submit{Children: sdk.W("Add buy")})
	return sdk.Form{OnChange: true, OnSubmit: sdk.ActionTarget("buy", req.Params), Children: children}
}

// rateNodes is the rates MÁK publishes for x, the newest last.
func rateNodes(s store, x Series) ([]sdk.Element, error) {
	periods, err := all[RatePeriod](s, colRates, query{where: []cond{{"name", "eq", x.Name}}, orderBy: "validFrom"})
	if err != nil {
		return nil, err
	}
	nodes := []sdk.Element{headingNode("Rates MÁK publishes")}
	if len(periods) == 0 {
		return append(nodes, paragraph("MÁK's rate feed publishes no rate for "+x.Name+".")), nil
	}
	nodes = append(nodes, paragraph("As MÁK's rate feed publishes them for "+x.Name+": each from its "+
		"first day, its last day under it, and its rate in % a year."))
	rows := make([]listRow, len(periods))
	for i, p := range periods {
		to := sdk.TextValue("No last day published")
		if p.To != nil {
			to = sdk.DateValue(*p.To)
		}
		v := sdk.TextValue("Rate pending")
		switch {
		case p.Rate != nil:
			v = sdk.NumberValue(*p.Rate)
		case p.Low != nil:
			v = sdk.TextValue(p.Low.String() + "–" + p.High.String())
		}
		rows[i] = listRow{Title: sdk.DateValue(p.From), Detail: &to, Value: &v}
	}
	return append(nodes, sdk.List{Items: listItems(rows)}), nil
}
