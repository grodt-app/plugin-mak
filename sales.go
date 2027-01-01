package main

import (
	"cmp"
	"errors"
	"slices"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
)

// The flow of the Add-transaction entry "Government bond sale" (manifest.json): the view sales lists the
// series the account Add transaction was opened from holds today (the parameter accountId), in the portfolio it was
// opened for (portfolioId) or in all of them, each with the face held and its buy-back amount today, as the Holding
// panel works it out (panel.go). Each opens the view sell (sell.go) for the series, the account and the portfolio.

// salesView is the view sales.
func salesView(s store, l seller, req sdk.ViewRequest) (sdk.View, error) {
	nodes := []sdk.Element{headingNode("Government bond sale")}
	say := func(text string) (sdk.View, error) {
		return sdk.View{Nodes: append(nodes, paragraph(text))}, nil
	}
	account, portfolio := req.Params["accountId"], req.Params["portfolioId"]
	today, err := l.today()
	switch {
	case err != nil:
		return sdk.View{}, err
	case today == "":
		return say(noTimeZone("sell a bond"))
	}
	ps, err := l.positions(today)
	if err != nil {
		return sdk.View{}, err
	}
	// The face of each instrument held in the account and portfolio, in the order first seen.
	type holding struct {
		instrument, code string
		face             decimal.Decimal
	}
	var held []holding
	scope := panelScope{account: account, portfolio: portfolio}
	for _, p := range ps {
		if account == "" || !scope.holds(p.AccountID, p.PortfolioID) || !p.Quantity.IsPositive() {
			continue
		}
		i := slices.IndexFunc(held, func(h holding) bool { return strings.EqualFold(h.instrument, p.InstrumentID) })
		if i < 0 {
			held = append(held, holding{instrument: p.InstrumentID, code: p.Symbol})
			i = len(held) - 1
		}
		held[i].face = held[i].face.Add(p.Quantity)
	}
	where := "this account"
	if portfolio != "" {
		where = "this account and portfolio"
	}
	if len(held) == 0 {
		return say("You hold no government bond in " + where + " today, so there is nothing to sell back.")
	}
	type listed struct {
		x     Series
		row   listRow
		known bool // the catalogue has the series
	}
	var list []listed
	for _, h := range held {
		x, found := Series{}, false
		if found, err = s.get(colSeries, h.code, &x); err != nil {
			return sdk.View{}, err
		}
		row := listRow{Title: sdk.TextValue(h.code), Value: new(sdk.MoneyValue(h.face, x.Currency))}
		if !found {
			row.Value = new(sdk.NumberValue(h.face))
			row.SecondValue = new(sdk.TextValue("Not in the catalogue"))
			list = append(list, listed{x: Series{Code: h.code}, row: row})
			continue
		}
		row.Title = sdk.TextValue(seriesName(x))
		detail, amount, err := buyBackToday(s, x, h.face, today)
		if err != nil {
			return sdk.View{}, err
		}
		row.Detail, row.SecondValue = new(sdk.TextValue(typeLabel(x.Type)+detail)), &amount
		row.Target = new(sellTarget(x.Code, h.instrument, scope))
		list = append(list, listed{x: x, row: row, known: true})
	}
	// The catalogue's series by maturity, then those it does not have, each by code.
	slices.SortFunc(list, func(a, b listed) int {
		known := func(l listed) int {
			if l.known {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(known(a), known(b)), cmp.Compare(a.x.Maturity, b.x.Maturity),
			cmp.Compare(a.x.Code, b.x.Code))
	})
	nodes = append(nodes, paragraph("The government bonds you hold in "+where+" today. On the right "+
		"the face held, under it what MÁK would pay if you sold it all back today: face × (buy-back price + accrued "+
		"interest) ÷ 100. Choose one to sell it back, to MÁK or through a bank."))
	items := make([]listRow, len(list))
	for i, r := range list {
		items[i] = r.row
	}
	return sdk.View{Nodes: append(nodes, sdk.List{Items: listItems(items)})}, nil
}

// buyBackToday is what MÁK would pay today for face of x, as the Holding panel's buy-back amount (buyBackOn): the
// amount, with a note to add to the series' type ("" for none); or why there is none, as a text value.
func buyBackToday(s store, x Series, face decimal.Decimal, today string) (string, sdk.Value, error) {
	d, err := parseDay(today)
	if err != nil {
		return "", sdk.Value{}, err
	}
	if !x.Supported {
		return "", sdk.TextValue("Not supported yet"), nil
	}
	q, err := buyBackOn(s, x, face, d)
	var none buysNone
	var no noQuote
	var unit noMinorUnit
	switch {
	case errors.As(err, &matured{}):
		return "", sdk.TextValue("Matured"), nil
	case errors.As(err, &unit):
		return "", sdk.TextValue("No buy-back amount"), nil
	case errors.As(err, &none):
		return "", sdk.TextValue("MÁK buys none back"), nil
	case errors.As(err, &no) && !q.priced():
		return "", sdk.TextValue("No buy-back price today"), nil
	case errors.As(err, &no):
		return "", sdk.TextValue("No accrued interest today"), nil
	case err != nil:
		return "", sdk.Value{}, err
	}
	note := ""
	switch {
	case q.price.estimated():
		note = ", the buy-back amount estimated"
	case q.price.From == manual:
		note = ", the buy-back amount at your price"
	}
	return note, sdk.MoneyValue(q.amount, x.Currency), nil
}
