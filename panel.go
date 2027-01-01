package main

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
)

// The Holding panel of a bond (manifest.json: instrumentKinds.hu-gov-bond.panel), which the core draws on the
// Holding screen under its figures, for the holding in the screen's scope: an account, a portfolio, or everything.
// It computes no rule of its own: each figure comes from the code that pays, values or quotes it.
//
//   - The buy-back amount: what a sale to MÁK would pay today, for the face held today: face × (MÁK's buy-back price + the accrued interest of
//     today) ÷ 100, rounded as a purchase is (cash). The price is today's by the day's price rule (priceOn): the user's own for today, MÁK's for today, a euro series' for the next business day, MÁP
//     Plusz's 100 % in its par window, else an estimate between two days or from one within 5 days, marked so, each
//     end the user's or MÁK's; none in the last 2 business days before maturity. Buttons lead to the user's prices
//     (manual.go): "Your prices", and "Enter a price" when MÁK has none within 5 days. For MÁP Plusz it names the par window that runs, or the next. Its dates are rows' values, never
//     in a text. The accrued interest is what a sale pays today, never another day's (saleAccruedOn:
//     nothing after a coupon's record date until its payment, else MÁK's figure, else the plugin's). It sits beside
//     the value, which stays pulled to par.
//   - The terms: the series' type, currency, issue date and maturity from the catalogue, the rate basis of its type,
//     and the coupon frequency of its own periods.
//   - The coupon schedule: each coupon paid, as the ledger holds it, row for row, from the plugin's own rows (the
//     coupons job's, under their keys); each coming one as expected, on its rolled payment date, for the face held at
//     its record date, or today when that is still to come, in the amount the coupons job will post for it (couponRows,
//     per account and rounded as it pays), at the period's announced rate, or "rate pending" and no amount; a coupon
//     paid that the ledger does not hold says so. Then the redemption at par on the rolled maturity, posted or
//     expected. A DKJ has only its redemption.

// panelView is the name of the Holding panel's view, as the manifest declares it.
const panelView = "holding"

// rateBases is how each type's coupon rate is set, as its terms say.
var rateBases = map[string]string{
	FixMAP:   "Fixed",
	PMAP:     "Inflation-linked: Hungarian inflation plus a premium",
	BMAP:     "DKJ yield: 3-month DKJ auction yields plus a premium",
	EMAP:     "EURIBOR: the 3-month EURIBOR",
	PEMAP:    "Inflation-linked: euro-area inflation plus a premium",
	MAPPlusz: "Step-up: a higher rate each year, set at issue",
	DKJ:      "Discount: bought below par, redeemed at par",
}

// frequencies names a coupon period's length in months.
var frequencies = map[int]string{1: "Monthly", 3: "Quarterly", 6: "Half-yearly", 12: "Yearly"}

// panelScope is the Holding screen's scope, as its parameters give it: an account, a portfolio, both, or every one.
// brokerage is a brokerage's scope, which the plugin cannot tell apart from every account's: the SDK gives no
// account's brokerage.
type panelScope struct {
	account, portfolio string
	brokerage          bool
}

// holds says whether a row or a position of account and portfolio is in the scope.
func (s panelScope) holds(account, portfolio string) bool {
	return (s.account == "" || s.account == account) && (s.portfolio == "" || s.portfolio == portfolio)
}

// holdingPanel is the view holding: the panel of the holding of the parameter instrumentId in its scope.
func holdingPanel(s store, l payments, req sdk.ViewRequest) (sdk.View, error) {
	id := req.Params["instrumentId"]
	scope := panelScope{account: req.Params["accountId"], portfolio: req.Params["portfolioId"],
		brokerage: req.Params["brokerageId"] != ""}
	today, err := l.today()
	switch {
	case err != nil:
		return sdk.View{}, err
	case today == "":
		return sdk.View{Nodes: []sdk.Element{paragraph(noTimeZone("see this bond's buy-back amount and " +
			"coupons"))}}, nil
	}
	r := &payRun{s: s, l: l, today: today, cur: &payCursor{}, cache: map[string][]sdk.OpenPosition{}}
	now, err := r.positions(today)
	if err != nil {
		return sdk.View{}, err
	}
	own, err := l.own()
	if err != nil {
		return sdk.View{}, err
	}
	// The series' code: the symbol of a position of the instrument, else the code in the key of one of the plugin's
	// rows of it.
	code := ""
	for _, p := range now {
		if strings.EqualFold(p.InstrumentID, id) {
			code = p.Symbol
		}
	}
	var mine []sdk.Transaction // the plugin's rows of the instrument
	for _, t := range own {
		if strings.EqualFold(t.InstrumentID, id) {
			mine = append(mine, t)
			code = cmp.Or(code, keyCode(t.Key))
		}
	}
	if code == "" {
		return sdk.View{Nodes: []sdk.Element{paragraph("Nothing of this bond is held today, and the MÁK " +
			"plugin has written no row of it: it has no terms or coupons to show.")}}, nil
	}
	vs, err := seriesToValue(s, code, nil)
	if err != nil {
		return sdk.View{}, err
	}
	if vs.x.Code == "" {
		return sdk.View{Nodes: []sdk.Element{paragraph("The catalogue has no series " + code + ": the MÁK " +
			"plugin's catalog job has not stored it.")}}, nil
	}
	p := &panel{s: s, r: r, vs: vs, x: vs.x, scope: scope, today: today, mine: mine, instrument: id}
	if p.face, err = p.faceOn(today); err != nil {
		return sdk.View{}, err
	}
	var nodes []sdk.Element
	if scope.brokerage {
		nodes = append(nodes, paragraph("Shown for this bond in all your accounts: the MÁK plugin "+
			"cannot tell which of them are at this brokerage."))
	}
	back, err := p.buyBack()
	if err != nil {
		return sdk.View{}, err
	}
	nodes = append(nodes, back...)
	nodes = append(nodes, p.terms()...)
	schedule, err := p.schedule()
	if err != nil {
		return sdk.View{}, err
	}
	return sdk.View{Nodes: append(nodes, schedule...)}, nil
}

// panel is what the Holding panel of one holding is drawn from.
type panel struct {
	s     store
	r     *payRun
	vs    *valuedSeries
	x     Series
	scope panelScope
	today string
	// mine is the plugin's rows of the instrument, in every scope.
	mine []sdk.Transaction
	// face is the face held today in the scope.
	face decimal.Decimal
	// instrument is the holding's instrument id.
	instrument string
}

// faceOn is the face of the series held in the scope at the end of date.
func (p *panel) faceOn(date string) (decimal.Decimal, error) {
	hs, err := p.r.holdings(p.x.Code, date)
	if err != nil {
		return decimal.Zero, err
	}
	face := decimal.Zero
	for _, h := range hs {
		for _, pt := range h.parts {
			if p.scope.holds(h.account, pt.portfolio) {
				face = face.Add(pt.units)
			}
		}
	}
	return face, nil
}

// scoped is the sum of the amounts of the rows in the scope.
func (p *panel) scoped(rows []sdk.Expected) decimal.Decimal {
	sum := decimal.Zero
	for _, e := range rows {
		if p.scope.holds(e.Transaction.AccountID, e.Transaction.PortfolioID) {
			sum = sum.Add(e.Transaction.Amount.Amount)
		}
	}
	return sum
}

// buyBackQuote is what a sale of a face of a series to MÁK on a day would pay: the day's buy-back price, the accrued
// interest a sale pays that day, and the amount, face × (price + accrued interest) ÷ 100, rounded as a purchase is.
type buyBackQuote struct {
	price   dayPrice
	accrued accrued
	amount  decimal.Decimal
}

// priced says whether q has its price: a buy-back amount without the day's accrued interest still has.
func (q buyBackQuote) priced() bool { return q.price.From != "" }

// matured is why there is no buy-back amount on or after a series' maturity: MÁK redeems it at par.
type matured struct{}

func (matured) Error() string { return "it has matured" }

// noMinorUnit is why there is no buy-back amount in a currency whose minor unit is not known (minorUnit).
type noMinorUnit struct{ err error }

func (n noMinorUnit) Error() string { return n.err.Error() }

// buyBackOn is the buy-back amount of face of x on d, as the Holding panel and the sales list show it for the face
// a scope holds today: the day's buy-back price (priceOn) and the accrued interest a sale pays (saleAccruedOn). An
// error says why there is none: matured, noMinorUnit, buysNone, a noQuote for the price, or one for the accrued
// interest, with the quote's price set; any other is the store's.
func buyBackOn(s store, x Series, face decimal.Decimal, d time.Time) (buyBackQuote, error) {
	if d.Format(time.DateOnly) >= x.Maturity {
		return buyBackQuote{}, matured{}
	}
	if _, err := minorUnit(x); err != nil {
		return buyBackQuote{}, noMinorUnit{err}
	}
	price, err := priceOn(s, x, d, buyBack)
	if err != nil {
		return buyBackQuote{}, err
	}
	q := buyBackQuote{price: price}
	if q.accrued, err = saleAccruedOn(s, x, d); err != nil {
		return q, err
	}
	q.amount = cash(face, price.Value, q.accrued.Value, x.Currency)
	return q, nil
}

// buyBack is the buy-back amount's nodes: what a sale of the face held today would pay.
func (p *panel) buyBack() ([]sdk.Element, error) {
	x := p.x
	nodes := []sdk.Element{headingNode("Buy-back today")}
	say := func(text string) ([]sdk.Element, error) { return append(nodes, paragraph(text)), nil }
	d, err := parseDay(p.today)
	if err != nil {
		return nil, err
	}
	if !p.face.IsPositive() {
		return say("Nothing of it is held today here, so there is nothing to sell back.")
	}
	q, err := buyBackOn(p.s, x, p.face, d)
	var none buysNone
	var no noQuote
	var unit noMinorUnit
	switch {
	case errors.As(err, &matured{}):
		return say("It has matured: MÁK redeems it at par, and buys none of it back.")
	case errors.As(err, &unit):
		return say("No buy-back amount: " + unit.Error() + ".")
	case errors.As(err, &none):
		nodes = append(nodes,
			paragraph(fmt.Sprintf("MÁK buys none back in the last %d business days before maturity: it "+
				"redeems the series at par.", noBuyBackDays)),
			sdk.List{Items: listItems([]listRow{
				{Title: sdk.TextValue("No buy-back from"), Value: new(sdk.DateValue(none.From.Format(time.DateOnly)))},
				{Title: sdk.TextValue("Redeemed at par on"),
					Value: new(sdk.DateValue(none.Redeemed.Format(time.DateOnly)))},
			})})
		return p.buttons(nodes, d, nil)
	case errors.As(err, &no) && !q.priced():
		nodes = append(nodes, reasonNodes("No buy-back amount: "+lower(no.text()), no.dates)...)
		return p.buttons(nodes, d, nil)
	case errors.As(err, &no):
		nodes = append(nodes, reasonNodes("No buy-back amount: "+lower(no.text()), no.dates)...)
		return p.buttons(nodes, d, &q.price)
	case err != nil:
		return nil, err
	}
	price, a := q.price, q.accrued
	label := "Buy-back amount"
	text := "What MÁK would pay if you sold it today: face × (buy-back price + accrued interest) ÷ 100. The value " +
		"above stays pulled to par."
	if price.From == manual {
		text = "What a sale today would pay at your price: face × (buy-back price + accrued interest) ÷ 100. The " +
			"value above stays pulled to par."
	}
	if price.estimated() {
		label += ", estimated"
		switch {
		case slices.Contains(price.Own, true):
			text += " Estimated: neither you nor MÁK have a buy-back price for today."
		case price.Settle != price.Date:
			text += " Estimated: MÁK has published no buy-back price for the next business day, whose price a euro " +
				"series is sold back at."
		default:
			text += " Estimated: MÁK has published no buy-back price for today."
		}
	}
	rows := []listRow{{Title: sdk.TextValue("Buy-back price, % of par"),
		Detail: new(sdk.TextValue(priceSource(price, "for today"))), Value: new(sdk.NumberValue(price.Value))}}
	rows = append(rows, priceDateRows(price)...)
	rows = append(rows, p.parWindowRows(d)...)
	rows = append(rows, accruedRows("Accrued interest today, % of par", a, x.Type)...)
	rows = append(rows, listRow{Title: sdk.TextValue("Face amount"), Value: new(sdk.MoneyValue(p.face, x.Currency))})
	nodes = append(nodes,
		statNode(label, sdk.MoneyValue(q.amount, x.Currency), nil),
		paragraph(text),
		sdk.List{Items: listItems(rows)},
	)
	return p.buttons(nodes, d, &price)
}

// buttons is nodes and the section's buttons: Sell, which opens the view sell with the series and the screen's
// scope (sell.go), as the scope holds face today and the series has not matured; then those to the user's prices of
// the series: "Enter a price", for today, when MÁK has no buy-back price within nearDays of today's settle date and the
// day's price is neither the user's nor the par window's, nor is there none to have (price nil with MÁK buying none
// back); and "Your prices" when the user has any.
func (p *panel) buttons(nodes []sdk.Element, d time.Time, price *dayPrice) ([]sdk.Element, error) {
	x := p.x
	nodes = append(nodes, buttonNode("Sell", sellTarget(x.Code, p.instrument, p.scope)))
	none := price == nil && !d.Before(noBuyBackFrom(x))
	if !none && (price == nil || price.From != manual && price.From != parWindowPrice) {
		near, err := makNear(p.s, x, settleOf(x, d, buyBack))
		if err != nil {
			return nil, err
		}
		if !near {
			nodes = append(nodes, buttonNode("Enter a price", sdk.ViewTarget("prices", map[string]string{"series": x.Code, "date": p.today})))
		}
	}
	list, err := listManualPrices(p.s, x.Code)
	if err != nil {
		return nil, err
	}
	if len(list) > 0 {
		nodes = append(nodes, buttonNode("Your prices", sdk.ViewTarget("prices", map[string]string{"series": x.Code})))
	}
	return nodes, nil
}

// priceDateRows is the dates of the prices p comes from, each named as the user's or MÁK's, as rows: none for MÁK's
// par window or the user's price of the day, which is of the day itself.
func priceDateRows(p dayPrice) []listRow {
	of := func(i int, own, mak string) []listRow {
		title := mak
		if p.Own[i] {
			title = own
		}
		return []listRow{{Title: sdk.TextValue(title), Value: new(sdk.DateValue(p.Dates[i]))}}
	}
	switch p.From {
	case published, nearby:
		return of(0, "Your price of", "Price published for")
	case interpolated:
		return estimateRows(p.Dates, p.Own)
	}
	return nil
}

// priceSource says where a buy-back price comes from, for the day it is the price of, as day says it: "for today"
// on the Holding panel, "for that day" in a sale's quote.
func priceSource(p dayPrice, day string) string {
	switch p.From {
	case parWindowPrice:
		return "The par window: MÁK buys it back at 100 %"
	case manual:
		return "Your price " + day
	case interpolated:
		whose := map[[2]bool]string{{false, false}: "MÁK's prices", {true, true}: "your prices",
			{true, false}: "your price and MÁK's", {false, true}: "MÁK's price and yours"}[[2]bool{p.Own[0], p.Own[1]}]
		return "Estimated: by days between " + whose + " of the two dates below"
	case nearby:
		if p.Own[0] {
			return "Estimated: your price of a day within " + fmt.Sprint(nearDays) + " days"
		}
		return "Estimated: MÁK's price of a day within " + fmt.Sprint(nearDays) + " days"
	case published:
		if p.Settle != p.Date {
			return "MÁK's price for the next business day, as the Treasury settles a euro series"
		}
	}
	return "MÁK's price " + day
}

// parWindowRows is, for MÁP Plusz, the par window d is in, or the next one, as rows whose dates are values; none for
// another type, or when there is no window to come.
func (p *panel) parWindowRows(d time.Time) []listRow {
	if p.x.Type != MAPPlusz || p.vs.why != "" {
		return nil
	}
	day := func(t time.Time) *sdk.Value { return new(sdk.DateValue(t.Format(time.DateOnly))) }
	for _, w := range parWindows(p.vs.sc) {
		switch {
		case w.holds(d):
			return []listRow{{Title: sdk.TextValue("Par window: MÁK buys it back at 100 % until"), Value: day(w.Last)}}
		case w.First.After(d):
			return []listRow{
				{Title: sdk.TextValue("Next par window, first day"), Value: day(w.First)},
				{Title: sdk.TextValue("Next par window, last day"), Value: day(w.Last)},
			}
		}
	}
	return nil
}

// terms is the terms' nodes.
func (p *panel) terms() []sdk.Element {
	x := p.x
	return []sdk.Element{
		headingNode("Terms"),
		sdk.List{Items: listItems([]listRow{
			{Title: sdk.TextValue("Series"), Value: new(sdk.TextValue(seriesName(x)))},
			{Title: sdk.TextValue("Type"), Value: new(sdk.TextValue(typeLabel(x.Type)))},
			{Title: sdk.TextValue("Currency"), Value: new(sdk.TextValue(x.Currency))},
			{Title: sdk.TextValue("Issue date"), Value: new(sdk.DateValue(x.IssueDate))},
			{Title: sdk.TextValue("Maturity"), Value: new(sdk.DateValue(x.Maturity))},
			{Title: sdk.TextValue("Rate basis"), Value: new(sdk.TextValue(rateBases[x.Type]))},
			{Title: sdk.TextValue("Coupons"), Value: new(sdk.TextValue(p.frequency()))},
		})},
	}
}

// seriesName is the name and code of x, the name alone when it is the code, as a DKJ's is.
func seriesName(x Series) string {
	if x.Name == x.Code {
		return x.Name
	}
	return x.Name + " · " + x.Code
}

// frequency is how often the series pays a coupon: by its last period's length, as the source gives its periods, or
// by its type's when they cannot be read.
func (p *panel) frequency() string {
	conv := conventions[p.x.Type]
	if !conv.coupons {
		return "None: a discount bill"
	}
	months := conv.months
	if ps := p.vs.sc.periods; p.vs.why == "" && len(ps) > 0 {
		months = ps[len(ps)-1].months
	}
	return cmp.Or(frequencies[months], "Irregular")
}

// scheduled is one row of the coupon schedule, on date.
type scheduled struct {
	date string
	row  listRow
}

// schedule is the coupon schedule's nodes: the coupons, paid and coming, and the redemption.
func (p *panel) schedule() ([]sdk.Element, error) {
	x, vs := p.x, p.vs
	coupons := conventions[x.Type].coupons
	nodes := []sdk.Element{headingNode("Coupon schedule")}
	if !coupons {
		nodes[0] = headingNode("Redemption")
		nodes = append(nodes, paragraph("A discount bill pays no coupons: MÁK redeems it at par on its "+
			"maturity, rolled to a business day."))
	} else {
		nodes = append(nodes, paragraph("Coupons paid, as your ledger holds them, and the coming ones "+
			"as expected for the face held at their record date, or today when that is still to come. On the right "+
			"the amount, under it the period's rate a year."))
	}
	// The plugin's posted rows in the scope: coupons by their period's end as the key gives it, and redemptions.
	posted := map[string][]sdk.Transaction{}
	var redeemed []sdk.Transaction
	earliest := "" // the first day the plugin's rows or today's lots show the series held, in any scope
	for _, t := range p.mine {
		if earliest == "" || t.Date < earliest {
			earliest = t.Date
		}
		rest, ok := strings.CutPrefix(t.Key, payPrefix+x.Code+"/")
		if !ok || !p.scope.holds(t.AccountID, t.PortfolioID) {
			continue
		}
		end, what, _ := strings.Cut(rest, "/")
		what, _, _ = strings.Cut(what, "/")
		switch what {
		case "coupon":
			posted[end] = append(posted[end], t)
		case "redemption":
			redeemed = append(redeemed, t)
		}
	}
	for _, q := range p.r.cache[p.today] {
		if q.Symbol == x.Code {
			for _, l := range q.Lots {
				if earliest == "" || l.Since < earliest {
					earliest = l.Since
				}
			}
		}
	}
	if vs.why != "" {
		nodes = append(nodes, reasonNodes("The coming coupons cannot be worked out: "+cmp.Or(vs.undated, vs.why)+".",
			vs.dates)...)
	}
	var rows []scheduled
	postedRow := func(t sdk.Transaction, what string, rate *sdk.Value) scheduled {
		detail := "Posted"
		if what != "" {
			detail += ", " + what
		}
		if t.UserModified {
			detail += ", edited by you"
		}
		return scheduled{t.Date, listRow{Title: sdk.DateValue(t.Date), Detail: new(sdk.TextValue(detail)),
			Value: new(sdk.MoneyValue(t.Amount.Amount, t.Amount.Currency)), SecondValue: rate}}
	}
	if vs.why == "" && coupons {
		sc := vs.sc
		for _, per := range sc.periods {
			if !per.end.After(sc.issue) || per.end.After(sc.maturity) {
				continue // as the coupons job: no coupon
			}
			end := sourceEnd(sc, per)
			paid := Roll(per.end).Format(time.DateOnly)
			record := recordDate(per.end).Format(time.DateOnly)
			reinvest := ""
			if x.Type == MAPPlusz && per.end.Before(sc.maturity) {
				reinvest = "paid in new units"
			}
			rate := new(sdk.TextValue("Rate pending"))
			if per.rate != nil {
				rate = new(percent(*per.rate))
			}
			if ts := posted[end]; len(ts) > 0 {
				slices.SortFunc(ts, func(a, b sdk.Transaction) int {
					return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.PortfolioID, b.PortfolioID))
				})
				for _, t := range ts {
					rows = append(rows, postedRow(t, reinvest, rate))
				}
				delete(posted, end)
				continue
			}
			due := paid <= p.today
			switch {
			case due && (earliest == "" || record < earliest):
				continue // before the series was held
			case !due && record > p.today && !p.face.IsPositive():
				continue // nothing held today
			}
			row := listRow{Title: sdk.DateValue(paid), SecondValue: rate}
			detail := "Expected"
			if due {
				detail = "Paid by MÁK, not in your ledger: the coupons job posts it on its next run, unless you " +
					"deleted it"
			}
			if per.rate != nil {
				on := min(record, p.today)
				hs, err := p.r.holdings(x.Code, on)
				if err != nil {
					return nil, err
				}
				u := perUnit(sc, per, vs.akk[per.end.Format(time.DateOnly)])
				amount := p.scoped(couponRows(x, p.vs.minor, sc, per, end, u, false, hs))
				if !amount.IsPositive() {
					continue // not held here at its record date
				}
				row.Value = new(sdk.MoneyValue(amount, x.Currency))
			} else if face, err := p.faceOn(min(record, p.today)); err != nil {
				return nil, err
			} else if !face.IsPositive() {
				continue
			}
			if reinvest != "" && !due {
				detail += ", " + reinvest
			}
			row.Detail = new(sdk.TextValue(detail))
			rows = append(rows, scheduled{paid, row})
		}
	}
	// Posted coupons of a period the schedule no longer has, as the ledger holds them.
	for _, ts := range posted {
		for _, t := range ts {
			rows = append(rows, postedRow(t, "", nil))
		}
	}
	slices.SortStableFunc(rows, func(a, b scheduled) int { return cmp.Compare(a.date, b.date) })
	if vs.why == "" && coupons && !vs.sc.whole && len(vs.sc.periods) > 0 && p.face.IsPositive() {
		if last := vs.sc.periods[len(vs.sc.periods)-1]; last.end.Before(vs.sc.maturity) {
			rows = append(rows, scheduled{"", listRow{Title: sdk.TextValue("Later coupons"),
				Detail:      new(sdk.TextValue("MÁK announces each period as it starts")),
				SecondValue: new(sdk.TextValue("Rate pending"))}})
		}
	}
	// The redemption.
	slices.SortFunc(redeemed, func(a, b sdk.Transaction) int {
		return cmp.Or(cmp.Compare(a.Date, b.Date), cmp.Compare(a.AccountID, b.AccountID),
			cmp.Compare(a.PortfolioID, b.PortfolioID))
	})
	for _, t := range redeemed {
		rows = append(rows, postedRow(t, "redeemed at par", nil))
	}
	if len(redeemed) == 0 && vs.why == "" {
		row, err := p.redemption()
		if err != nil {
			return nil, err
		}
		if row != nil {
			rows = append(rows, *row)
		}
	}
	if len(rows) == 0 {
		return append(nodes, paragraph("Nothing of it is held here: no coupon or redemption to show.")), nil
	}
	items := make([]listRow, len(rows))
	for i, r := range rows {
		items[i] = r.row
	}
	return append(nodes, sdk.List{Items: listItems(items)}), nil
}

// redemption is the expected redemption's row, at par on the rolled maturity, of the units held the day before, or
// today when that is still to come; nil when none are held. A redemption due that the ledger does not hold says so.
func (p *panel) redemption() (*scheduled, error) {
	x := p.x
	paid := Roll(p.vs.sc.maturity)
	date := paid.Format(time.DateOnly)
	due := date <= p.today
	hs, err := p.r.holdings(x.Code, min(paid.AddDate(0, 0, -1).Format(time.DateOnly), p.today))
	if err != nil {
		return nil, err
	}
	amount := p.scoped(redemptionRows(x, p.vs.minor, paid, hs))
	if !amount.IsPositive() {
		return nil, nil
	}
	detail := "Redemption at par, expected"
	if due {
		detail = "Redemption at par, not in your ledger: the coupons job posts it on its next run, unless you " +
			"deleted it"
	}
	return &scheduled{date, listRow{Title: sdk.DateValue(date), Detail: new(sdk.TextValue(detail)),
		Value: new(sdk.MoneyValue(amount, x.Currency))}}, nil
}
