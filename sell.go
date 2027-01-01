package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
	"github.com/grodt-app/grodt/sdk/wire"
)

// Selling back: the Holding panel's Sell button opens the view sell, the
// live sale form of the parameter series, with MÁK's buy-back quote or the user's statement figures over it, whose
// submit runs the action sell. The action commits one batch: one sell row, nothing else. The core closes the oldest
// lots first and computes the realised gain; the plugin stores no document for a sale and creates no instrument.
//
// The sell's quantity is the face sold, in units of 1 of the currency; its price the buy-back price per unit of face
// (99 % is 0.99), to 8 decimals; its amount the cash received, face × (buy-back price + the day's accrued interest) ÷
// 100 rounded half away from zero to the currency's minor unit (cash), or the statement's total exactly as typed, which
// the core takes as given for a plugin-valued kind. After the sale is written, the coupons job runs at once, so that
// the coupons and the redemption follow it; a sale dated after a coupon's record date keeps that coupon (rule 2).

// seller is the owner's ledger, as selling uses it: the core's, or a fake in tests.
type seller interface {
	ledgerWriter
	// positions is the owner's open positions in bonds at the end of date.
	positions(date string) ([]sdk.OpenPosition, error)
}

// couponsJobKey is the job a buy or a sale enqueues, so that the coupons and the redemption follow it at once.
const couponsJobKey = "coupons"

// sellPrefix starts the batch key of every sale (sellKey).
const sellPrefix = "sell/"

// sellKey is the batch key of the sell of the series code in the flow flowKey.
func sellKey(code, flowKey string) string { return sellPrefix + code + "/" + flowKey }

// sellTarget opens the view sell of the series code, in the instrument, for the scope's account and portfolio, each
// when it has one.
func sellTarget(code, instrument string, scope panelScope) sdk.Target {
	params := map[string]string{"series": code, "instrumentId": instrument}
	for k, v := range map[string]string{"accountId": scope.account, "portfolioId": scope.portfolio} {
		if v != "" {
			params[k] = v
		}
	}
	return sdk.ViewTarget("sell", params)
}

// sellInput is a sale as the form's values give it.
type sellInput struct {
	account, portfolio string
	date               time.Time
	face               decimal.Decimal
	settlement         string
	statement          bool
	price, total       *decimal.Decimal // the statement's, nil when not given
}

// redeemedOn is the date x is redeemed at par: its maturity rolled to a business day, or the maturity as stored when
// it cannot be read.
func redeemedOn(x Series) string {
	maturity, err := parseDay(x.Maturity)
	if err != nil {
		return x.Maturity
	}
	return Roll(maturity).Format(time.DateOnly)
}

// readSell reads the form's values for x, with the owner's today ("" while unknown), into a sale, or says what is
// wrong with each field that is, by its name. The errors hold no date: the view shows the series' dates as values.
func readSell(x Series, values map[string]string, today string) (sellInput, map[string]string) {
	in := sellInput{account: values["accountId"], portfolio: values["portfolioId"]}
	errs := map[string]string{}
	redeemed := redeemedOn(x)
	in.date = readDate(values, "Pick the sale date.", errs, func(date string) string {
		switch {
		case date < x.IssueDate:
			return "Before the series' issue date."
		case date >= redeemed:
			return "On or after the day MÁK redeems the series at par."
		case today != "" && date > today:
			return "After today."
		}
		return ""
	})
	in.face = readFace(x, values, errs)
	in.settlement = readSettlement(values, errs)
	in.statement, in.price, in.total = readSource(x, values, saleStatement, errs)
	return in, errs
}

// heldOn is the face of x that the account and portfolio of in hold at the end of its date, and the instrument it is
// in, "" when they hold none: of the instrument instrumentID when it is not "", else of any whose symbol is the code.
func heldOn(l seller, x Series, instrumentID string, in sellInput) (decimal.Decimal, string, error) {
	ps, err := l.positions(in.date.Format(time.DateOnly))
	if err != nil {
		return decimal.Zero, "", err
	}
	face, instrument := decimal.Zero, ""
	for _, p := range ps {
		if p.Symbol != x.Code || p.AccountID != in.account || p.PortfolioID != in.portfolio ||
			instrumentID != "" && !strings.EqualFold(p.InstrumentID, instrumentID) ||
			instrument != "" && !strings.EqualFold(p.InstrumentID, instrument) {
			continue
		}
		face, instrument = face.Add(p.Quantity), p.InstrumentID
	}
	return face, instrument, nil
}

// tooMuch is the face field's error when face is more than held, "" when it is not.
func tooMuch(face, held decimal.Decimal) string {
	switch {
	case !face.GreaterThan(held):
		return ""
	case !held.IsPositive():
		return "You hold none of it in this account and portfolio at the end of that day."
	}
	// No amount in the error: the view shows the face held as a value.
	return "More than you hold in this account and portfolio at the end of that day."
}

// sold is a sale's figures, as the sell row holds them, and the quote they come from, if any.
type sold struct {
	Date     string
	Face     decimal.Decimal
	Price    decimal.Decimal // the buy-back price, % of par
	Accrued  decimal.Decimal // % of par
	Amount   decimal.Decimal // the cash received
	Currency string
	// Source is "quote" or "statement"; PriceFrom is "quote", "statement" or "derived"; AccruedFrom "mak",
	// "computed" or "statement", as a purchase's.
	Source, PriceFrom, AccruedFrom string
	quote                          *dayPrice // MÁK's quote's price, nil with the statement
	accrued                        *accrued  // the day's accrued interest, when the figures use it
	// kept is the payment date of the coupon whose record date the sale's date is after: it stays the seller's.
	kept *time.Time
}

// saleFigures works out the sale in of x: from MÁK's quote, the buy-back price by the day's price rule (priceOn) and
// the day's accrued interest, or from the statement's figures, as a purchase's. An error on a field is one the user
// mends there, by its name; any other error is the store's.
func saleFigures(s store, x Series, in sellInput) (sold, map[string]string, error) {
	f := sold{Date: in.date.Format(time.DateOnly), Face: in.face, Currency: x.Currency, kept: keptCoupon(s, x, in.date)}
	if in.statement {
		st, errs, err := fromStatement(s, x, in.date, in.face, in.price, in.total, saleStatement)
		if err != nil || len(errs) > 0 {
			return sold{}, errs, err
		}
		f.Source, f.Price, f.Accrued, f.Amount, f.PriceFrom, f.AccruedFrom, f.accrued = "statement", st.price, st.accrued,
			st.amount, st.priceFrom, st.accruedFrom, st.acc
		return f, nil, nil
	}
	p, err := priceOn(s, x, in.date, buyBack)
	var none buysNone
	var nq noQuote
	switch {
	case errors.As(err, &none):
		return sold{}, map[string]string{"date": fmt.Sprintf("MÁK buys none back in the last %d business days before "+
			"maturity: enter the figures from your statement.", noBuyBackDays)}, nil
	case errors.As(err, &nq):
		return sold{}, map[string]string{"source": short(nq.text() + " Enter the figures from your statement.")}, nil
	case err != nil:
		return sold{}, nil, err
	}
	a, err := saleAccruedOn(s, x, in.date)
	switch {
	case errors.As(err, &nq):
		return sold{}, map[string]string{"source": short(nq.text() + " Enter the figures from your statement.")}, nil
	case err != nil:
		return sold{}, nil, err
	}
	f.Source, f.PriceFrom, f.quote, f.accrued = "quote", "quote", &p, &a
	f.Price, f.Accrued, f.AccruedFrom = p.Value, a.Value, from(a)
	f.Amount = cash(in.face, f.Price, f.Accrued, x.Currency)
	return f, nil, nil
}

// saleStatement is a sale's statement figures: its buy-back price, and the accrued interest a sale pays that day.
var saleStatement = statementFields{price: "statementPrice", priceWord: "buy-back price", accrued: saleAccruedOn}

// keptCoupon is the payment date of the coupon of x whose record date d is after, before it is paid: a sale on d
// pays no accrued interest, and the coupon stays the seller's; nil when there is none, or
// when the periods cannot be read, which the quote's accrued interest then says.
func keptCoupon(s store, x Series, d time.Time) *time.Time {
	if p := keptPeriod(s, x, d); p != nil {
		return new(Roll(p.end))
	}
	return nil
}

// keptPeriod is the coupon period of x whose coupon a sale on d keeps (keptCoupon), nil for none.
func keptPeriod(s store, x Series, d time.Time) *period {
	if !x.Supported || !conventions[x.Type].coupons {
		return nil
	}
	sc, err := scheduleOf(s, x)
	if err != nil {
		return nil
	}
	for i, p := range sc.periods {
		if !p.end.After(sc.issue) || p.end.After(sc.maturity) {
			continue
		}
		if recordDate(p.end).Before(d) && d.Before(Roll(p.end)) {
			return &sc.periods[i]
		}
	}
	return nil
}

// saleAccruedOn is the accrued interest a sale of x on d pays, in % of par: none from the day after a coupon's record
// date to its payment, whose coupon the seller keeps (keptCoupon), even on the days of a coupon date on a weekend that
// are in the next period already; else the day's (accruedOn).
func saleAccruedOn(s store, x Series, d time.Time) (accrued, error) {
	if p := keptPeriod(s, x, d); p != nil {
		return accrued{Value: decimal.Zero, accrual: accrual{Accrued: decimal.Zero, Period: p, ExCoupon: true}}, nil
	}
	return accruedOn(s, x, d)
}

// sell is the action sell: it sells the parameter series as the form's values say, in one batch, then enqueues the
// coupons job. A value the user can mend is answered as a field error; a batch the core refuses, as a message.
func sell(s store, l seller, req sdk.ActionRequest) (sdk.ActionResult, error) {
	x, err := seriesOf(s, req.Params["series"])
	if err != nil {
		return nil, err
	}
	if !x.Supported {
		return sdk.MessageResult{Text: "Its type, " + typeLabel(x.Type) + ", is not supported yet: it cannot be sold."}, nil
	}
	if _, err := minorUnit(x); err != nil {
		return sdk.MessageResult{Text: short("It cannot be sold: " + err.Error() + ".")}, nil
	}
	if req.FlowKey == nil {
		return nil, errors.New("the action has no flow key")
	}
	today, err := l.today()
	if err != nil {
		return nil, err
	}
	in, errs := readSell(x, req.Values, today)
	if len(errs) > 0 {
		return sdk.FieldErrorsResult{Fields: errs}, nil
	}
	held, instrument, err := heldOn(l, x, req.Params["instrumentId"], in)
	if err != nil {
		return nil, err
	}
	if why := tooMuch(in.face, held); why != "" {
		return sdk.FieldErrorsResult{Fields: map[string]string{"face": why}}, nil
	}
	f, errs, err := saleFigures(s, x, in)
	if err != nil {
		return nil, err
	}
	if len(errs) > 0 {
		return sdk.FieldErrorsResult{Fields: errs}, nil
	}
	price := f.Price.Shift(-2)
	results, err := l.commit([]wire.BatchOperation{{Op: "createTransaction", Key: sellKey(x.Code, *req.FlowKey),
		Transaction: &sdk.NewTransaction{Type: "sell", AccountID: in.account, PortfolioID: in.portfolio, Date: f.Date,
			InstrumentID: instrument, Quantity: &in.face, Price: &price,
			Amount: &sdk.Money{Amount: f.Amount, Currency: x.Currency}, Settlement: in.settlement}}})
	var refusal *sdk.Refusal
	switch {
	case errors.As(err, &refusal) && refusal.Code == "key_reused":
		return sdk.MessageResult{Text: "This sale was recorded already, with other figures. Open Sell again to " +
			"record another."}, nil
	case errors.As(err, &refusal):
		return sdk.MessageResult{Text: short("Not sold: " + refusal.Reason)}, nil
	case err != nil:
		return nil, err
	case len(results) > 0 && results[0].DeletedByOwner:
		return sdk.MessageResult{Text: "Not sold: you deleted this sale. Open Sell again to record it anew."}, nil
	}
	if len(results) > 0 && !results[0].Duplicate {
		// The daily run catches up when this fails, so the sale stands.
		_ = l.enqueue(couponsJobKey)
	}
	return sdk.CloseResult{}, nil
}

// sellView is the view sell: the live sale form of the parameter series, with the quote over it as the user types.
// The account and portfolio start on the position of the screen's scope (the parameters accountId and portfolioId)
// that holds the most face today.
func sellView(s store, l seller, req sdk.ViewRequest) (sdk.View, error) {
	x, err := seriesOf(s, req.Params["series"])
	if err != nil {
		return sdk.View{}, err
	}
	nodes := []sdk.Element{headingNode("Sell back · " + seriesName(x))}
	say := func(text string) (sdk.View, error) {
		return sdk.View{Nodes: append(nodes, paragraph(text))}, nil
	}
	if !x.Supported {
		return say("Its type, " + typeLabel(x.Type) + ", is not supported yet: it cannot be sold.")
	}
	if _, err := minorUnit(x); err != nil {
		return say("It cannot be sold: " + err.Error() + ".")
	}
	today, err := l.today()
	switch {
	case err != nil:
		return sdk.View{}, err
	case today == "":
		return say(noTimeZone("sell this bond"))
	}
	values := req.Values
	if values == nil {
		// The form as it opens: the position of the scope holding the most face today, and today.
		values = map[string]string{"date": today}
		ps, err := l.positions(today)
		if err != nil {
			return sdk.View{}, err
		}
		scope := panelScope{account: req.Params["accountId"], portfolio: req.Params["portfolioId"]}
		ps = slices.DeleteFunc(ps, func(p sdk.OpenPosition) bool {
			return p.Symbol != x.Code || !scope.holds(p.AccountID, p.PortfolioID)
		})
		if len(ps) > 0 {
			most := slices.MaxFunc(ps, func(a, b sdk.OpenPosition) int { return a.Quantity.Cmp(b.Quantity) })
			values["accountId"] = most.AccountID
			if most.PortfolioID != "" {
				values["portfolioId"] = most.PortfolioID
			}
		}
	}
	dates := []listRow{{Title: sdk.TextValue("Issue date"), Value: new(sdk.DateValue(x.IssueDate))}}
	if maturity, err := parseDay(x.Maturity); err == nil {
		none := noBuyBack(maturity)
		dates = append(dates,
			listRow{Title: sdk.TextValue("MÁK buys none back from"),
				Value: new(sdk.DateValue(none.From.Format(time.DateOnly)))},
			listRow{Title: sdk.TextValue("Redeemed at par on"),
				Value: new(sdk.DateValue(none.Redeemed.Format(time.DateOnly)))})
	}
	nodes = append(nodes,
		paragraph("The Treasury (Magyar Államkincstár) buys it back at MÁK's buy-back price of the day plus "+
			"the day's accrued interest, with no fee. A sale through a bank, or one MÁK quotes no price for: enter "+
			"the figures from your statement."),
		sdk.List{Items: listItems(dates)},
	)
	quoted, err := saleQuoteBlocks(s, l, x, req.Params["instrumentId"], values, today)
	if err != nil {
		return sdk.View{}, err
	}
	return sdk.View{Nodes: append(nodes, saleForm(x, req.Params, values, quoted))}, nil
}

// saleQuoteBlocks is the face held and what the sale the values describe pays, as the user types: MÁK's quote, or
// the statement's figures, with where each comes from; or what is still missing.
func saleQuoteBlocks(s store, l seller, x Series, instrumentID string, values map[string]string,
	today string) ([]sdk.Element, error) {
	in, errs := readSell(x, values, today)
	var nodes []sdk.Element
	if errs["date"] == "" && in.account != "" {
		held, _, err := heldOn(l, x, instrumentID, in)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, sdk.List{Items: listItems([]listRow{{Title: sdk.TextValue("Face you hold here"),
			Detail: new(sdk.TextValue("In this account and portfolio, at the end of the sale date")),
			Value:  new(sdk.MoneyValue(held, x.Currency))}})})
		if why := tooMuch(in.face, held); why != "" && errs["face"] == "" {
			errs["face"] = why
		}
	}
	for _, field := range []string{"date", "face", "cash", "source", "statementPrice", "statementTotal"} {
		if why := errs[field]; why != "" {
			return append(nodes, paragraph("To work out the sale: "+lower(why))), nil
		}
	}
	f, errs, err := saleFigures(s, x, in)
	if err != nil {
		return nil, err
	}
	for _, field := range []string{"date", "source", "statementPrice", "statementTotal"} {
		if why := errs[field]; why != "" {
			nodes = append(nodes, paragraph(why))
			return append(nodes, leastTotalNodes(x, in.face, in.price, in.total, saleStatement)...), nil
		}
	}
	heading := "MÁK's buy-back quote"
	switch {
	case f.Source == "statement":
		heading = "Your statement's sale"
	case f.quote.From == manual:
		heading = "The quote at your price"
	}
	nodes = append(nodes, headingNode(heading))
	rows := []listRow{{Title: sdk.TextValue("Sale date"), Value: new(sdk.DateValue(f.Date))}}
	priceRow := listRow{Title: sdk.TextValue("Buy-back price, % of par"), Value: new(sdk.NumberValue(f.Price))}
	if p := f.quote; p != nil {
		priceRow.Detail = new(sdk.TextValue(priceSource(*p, "for that day")))
		rows = append(rows, priceRow)
		rows = append(rows, priceDateRows(*p)...)
		switch {
		case p.From == parWindowPrice:
			nodes = append(nodes, paragraph("In MÁP Plusz's par window: MÁK buys it back at 100 % plus "+
				"the accrued interest, whatever its daily price."))
			rows = append(rows, listRow{Title: sdk.TextValue("Par window's last day"),
				Value: new(sdk.DateValue(p.Window.Last.Format(time.DateOnly)))})
		case p.estimated():
			nodes = append(nodes, paragraph("Estimated: there is no buy-back price for that day, so it "+
				"is taken from the dates below."))
		}
	} else {
		priceRow.Detail = new(sdk.TextValue(map[string]string{"statement": "From your statement",
			"derived": "Your total less the accrued interest"}[f.PriceFrom]))
		rows = append(rows, priceRow)
	}
	if f.accrued != nil {
		rows = append(rows, accruedRows("Accrued interest, % of par", *f.accrued, x.Type)...)
	} else {
		rows = append(rows, listRow{Title: sdk.TextValue("Accrued interest, % of par"),
			Detail: new(sdk.TextValue("Your total less the buy-back price")), Value: new(sdk.NumberValue(f.Accrued))})
	}
	if f.kept != nil {
		nodes = append(nodes, paragraph("After the record date of a coupon: the sale pays no accrued "+
			"interest, and the coupon paid on the date below stays yours."))
		named := func(r listRow) bool { return r.Title.Text != nil && *r.Title.Text == "Coupon paid on" }
		if !slices.ContainsFunc(rows, named) {
			rows = append(rows, listRow{Title: sdk.TextValue("Coupon paid on"),
				Value: new(sdk.DateValue(f.kept.Format(time.DateOnly)))})
		}
	}
	totalFrom := "As on your statement"
	if f.Source == "quote" || f.PriceFrom == "statement" && f.AccruedFrom != "statement" {
		totalFrom = roundedTo(x.Currency)
	}
	rows = append(rows,
		listRow{Title: sdk.TextValue("Face amount"), Value: new(sdk.MoneyValue(f.Face, x.Currency))},
		listRow{Title: sdk.TextValue("Total"), Detail: new(sdk.TextValue(totalFrom)),
			Value: new(sdk.MoneyValue(f.Amount, x.Currency))},
	)
	return append(nodes, sdk.List{Items: listItems(rows)}), nil
}

// saleForm is the form of the sale, live, starting on values, whose submit runs the action sell with params.
func saleForm(x Series, params, v map[string]string, quote []sdk.Element) sdk.Form {
	dec := func(name string) string {
		if d, err := decimal.NewFromString(v[name]); err == nil {
			return d.String()
		}
		return ""
	}
	price := []sdk.Element{
		sdk.SelectField{Name: "source", Label: sdk.W("Price"), DefaultValue: v["source"], Options: []sdk.Option{
			{Value: "quote", Label: "MÁK's quote"}, {Value: "statement", Label: "My statement"}}},
	}
	if v["source"] == "statement" {
		price = append(price,
			sdk.MoneyField{Name: "statementPrice", Label: sdk.W("Buy-back price · %"),
				DefaultValue: dec("statementPrice")},
			sdk.MoneyField{Name: "statementTotal", Label: sdk.W("Total received · " + x.Currency),
				DefaultValue: dec("statementTotal")},
		)
	}
	children := []sdk.Element{
		sdk.AmountField{Name: "face", Label: sdk.W("Face amount · " + x.Currency), DefaultValue: dec("face"), Required: true},
		sdk.Group{Children: price},
	}
	children = append(children, quote...)
	children = append(children, sdk.Group{Children: []sdk.Element{
		sdk.DateField{Name: "date", Label: sdk.W("Sale date"), DefaultValue: v["date"], Required: true},
		sdk.PortfolioField{Name: "portfolioId", Label: sdk.W("Portfolio"), DefaultValue: v["portfolioId"]},
		sdk.AccountField{Name: "accountId", Label: sdk.W("Account"), DefaultValue: v["accountId"]},
		sdk.Switch{Name: "cash", Label: sdk.W("Keep the money in the account"), Checked: v["cash"] == "true"},
	}})
	children = append(children, sdk.Submit{Children: sdk.W("Add sale")})
	return sdk.Form{OnChange: true, OnSubmit: sdk.ActionTarget("sell", params), Children: children}
}
