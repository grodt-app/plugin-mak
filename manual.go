package main

import (
	"fmt"
	"slices"
	"time"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
)

// Manual prices: a user's own sale price, buy-back price, or both, of a series on a day,
// such as their bank's, in % of par. They are kept in the owner collection manual-prices, so only that user's calls
// read and write them, never in the shared catalogue. In that user's quotes a manual price is its day's price, before
// MÁK's, and an end of an interpolation (priceOn); it never enters a value (value.go reads none).

const colManualPrices = "manual-prices"

// ManualPrice is a document of the owner collection manual-prices, under "<code>@<date>", as the shared prices are:
// the user's sale price Ask and buy-back price Bid of the series Code on Date, each in % of par to at most
// manualDecimals, nil when not given; at least one is.
type ManualPrice struct {
	V    int              `json:"v"`
	Code string           `json:"code"`
	Date string           `json:"date"`
	Ask  *decimal.Decimal `json:"ask"`
	Bid  *decimal.Decimal `json:"bid"`
}

func (p ManualPrice) key() string { return p.Code + "@" + p.Date }

// of is p's price on side, nil for none.
func (p ManualPrice) of(side side) *decimal.Decimal {
	if side == sale {
		return p.Ask
	}
	return p.Bid
}

// manualDecimals is the decimals of a percent of par a manual price may have, as MÁK's feed publishes a price.
const manualDecimals = 4

// manualPrices is the owner's manual prices of a series on one side, oldest first, each at the settle date it stands
// for.
type manualPrices []storedPrice

// manualPricesOf is the manual prices of x on side of the owner of s, oldest first.
func manualPricesOf(s store, x Series, side side) (manualPrices, error) {
	list, err := listManualPrices(s, x.Code)
	if err != nil {
		return nil, err
	}
	var out manualPrices
	for i := len(list) - 1; i >= 0; i-- {
		p := list[i]
		d, err := parseDay(p.Date)
		if v := p.of(side); v != nil && err == nil {
			out = append(out, storedPrice{at: settleOf(x, d, side).Format(time.DateOnly), date: p.Date, value: v,
				own: true})
		}
	}
	return out, nil
}

// listManualPrices is the owner's manual prices of the series code, newest first.
func listManualPrices(s store, code string) ([]ManualPrice, error) {
	return all[ManualPrice](s, colManualPrices, query{where: []cond{{"code", "eq", code}}, orderBy: "date", desc: true})
}

// on is the price of day itself, nil for none: a manual price is its own day's price only (rule 16), never that of
// another day settled on the same business day.
func (o manualPrices) on(day string) *storedPrice {
	for i := range o {
		if e := &o[i]; e.date == day {
			return e
		}
	}
	return nil
}

// before is the price of the latest settle date before settle, or on it, of its latest day; nil for none. One on
// settle is another day's settled the same business day, as a euro series' buy-back price can be, the day's own being
// the day's price (on).
func (o manualPrices) before(settle string) *storedPrice {
	var best *storedPrice
	for i := range o {
		if e := &o[i]; e.at <= settle && (best == nil || e.at >= best.at) {
			best = e
		}
	}
	return best
}

// after is the price of the earliest settle date after settle, of its earliest day; nil for none.
func (o manualPrices) after(settle string) *storedPrice {
	for i := range o {
		if e := &o[i]; e.at > settle {
			return e
		}
	}
	return nil
}

// clock is the owner's today, "" while they have no time zone: the core's, or a fake in tests.
type clock interface {
	today() (string, error)
}

// pricesView is the view prices: the owner's prices of the parameter series, newest first, each a row opening its own
// form, and a form to enter one. With the parameter date, the form is that day's: its price's, with Save and Delete,
// when the owner has one, else a new price's, starting on the day.
func pricesView(s store, l clock, req sdk.ViewRequest) (sdk.View, error) {
	x, err := seriesOf(s, req.Params["series"])
	if err != nil {
		return sdk.View{}, err
	}
	list, err := listManualPrices(s, x.Code)
	if err != nil {
		return sdk.View{}, err
	}
	nodes := []sdk.Element{
		headingNode("Your prices · " + seriesName(x)),
		paragraph("Your own prices of this series, such as your bank's, in % of par. In your quotes, for " +
			"buying, selling and the buy-back amount, a price of yours is its day's price, before MÁK's, and an end " +
			"of an estimate between two days. Only you see them, and they never change the bond's value, which stays " +
			"pulled to par."),
	}
	params := map[string]string{"series": x.Code}
	day := req.Params["date"]
	i := slices.IndexFunc(list, func(p ManualPrice) bool { return p.Date == day })
	if i >= 0 {
		p := list[i]
		params["date"] = day
		nodes = append(nodes,
			headingNode("Your price of the day"),
			sdk.List{Items: listItems([]listRow{{Title: sdk.TextValue("Day"), Value: new(sdk.DateValue(p.Date))}})},
			sdk.Form{OnSubmit: sdk.ActionTarget("price-save", params),
				Children: append(priceFields(p.Ask, p.Bid), sdk.Submit{Children: sdk.W("Save")})},
			buttonNode("Delete", sdk.ActionTarget("price-delete", params)),
		)
	} else {
		fields := append([]sdk.Element{sdk.DateField{Name: "date", Label: sdk.W("Day"), DefaultValue: day,
			Required: true}}, priceFields(nil, nil)...)
		nodes = append(nodes,
			headingNode("Enter a price"),
			sdk.Form{OnSubmit: sdk.ActionTarget("price-save", params),
				Children: append(fields, sdk.Submit{Children: sdk.W("Save")})},
		)
	}
	nodes = append(nodes, headingNode("Your prices, newest first"))
	if len(list) == 0 {
		return sdk.View{Nodes: append(nodes, paragraph("You have entered no price of "+x.Name+"."))}, nil
	}
	nodes = append(nodes, paragraph("On the right each day's sale price, under it its buy-back price. "+
		"Open one to change or delete it."))
	return sdk.View{Nodes: append(nodes, sdk.List{Items: listItems(priceRows(x, list))})}, nil
}

// priceRows is a row of each of the owner's prices of x in list, each opening its form: the day, on the right its
// sale price, under it its buy-back price.
func priceRows(x Series, list []ManualPrice) []listRow {
	price := func(d *decimal.Decimal, none string) *sdk.Value {
		if d == nil {
			return new(sdk.TextValue(none))
		}
		return new(sdk.NumberValue(*d))
	}
	rows := make([]listRow, len(list))
	for i, p := range list {
		rows[i] = listRow{Title: sdk.DateValue(p.Date), Value: price(p.Ask, "No sale price"),
			SecondValue: price(p.Bid, "No buy-back price"),
			Target:      new(sdk.ViewTarget("prices", map[string]string{"series": x.Code, "date": p.Date}))}
	}
	return rows
}

// priceFields is the fields of a manual price's two prices, starting on ask and bid, nil for none.
func priceFields(ask, bid *decimal.Decimal) []sdk.Element {
	dec := func(d *decimal.Decimal) string {
		if d == nil {
			return ""
		}
		return d.String()
	}
	return []sdk.Element{
		sdk.MoneyField{Name: "sale", Label: sdk.W("Sale price, % of par"), DefaultValue: dec(ask)},
		sdk.MoneyField{Name: "buyBack", Label: sdk.W("Buy-back price, % of par"), DefaultValue: dec(bid)},
	}
}

// readPrice reads a manual price of x from the form's values, on the day date ("" when the form gives it, as
// values["date"]), with the owner's today ("" while unknown), or says what is wrong with each field that is, by its
// name. The texts hold no date: the series' terms show its issue date and maturity.
func readPrice(x Series, date string, values map[string]string, today string) (ManualPrice, map[string]string) {
	p := ManualPrice{V: 1, Code: x.Code, Date: date}
	errs := map[string]string{}
	if date == "" {
		p.Date = values["date"]
		switch _, err := parseDay(p.Date); {
		case p.Date == "":
			errs["date"] = "Pick the day."
		case err != nil:
			errs["date"] = "Not a date."
		case p.Date < x.IssueDate:
			errs["date"] = "Before the series' issue date."
		case p.Date >= x.Maturity:
			errs["date"] = "On or after the series' maturity."
		case today != "" && p.Date > today:
			errs["date"] = "After today."
		}
	}
	limit := decimal.NewFromInt(200)
	for _, f := range []struct {
		name string
		to   **decimal.Decimal
	}{{"sale", &p.Ask}, {"buyBack", &p.Bid}} {
		v := values[f.name]
		if v == "" {
			continue
		}
		d, err := decimal.NewFromString(v)
		switch {
		case err != nil:
			errs[f.name] = "Not a number."
		case !d.IsPositive():
			errs[f.name] = "Must be more than 0."
		case !d.LessThan(limit):
			errs[f.name] = "Must be less than 200."
		case !d.Equal(d.Round(manualDecimals)):
			errs[f.name] = fmt.Sprintf("At most %d decimals.", manualDecimals)
		default:
			*f.to = new(d.Round(manualDecimals))
		}
	}
	if p.Ask == nil && p.Bid == nil && errs["sale"] == "" && errs["buyBack"] == "" {
		errs["sale"] = "Enter a sale price, a buy-back price or both."
	}
	return p, errs
}

// savePrice is the action price-save: it keeps the owner's price of the parameter series on the parameter date, or,
// without one, on the form's day, replacing their price of that day, and answers refresh. A value the user can mend
// is answered as a field error.
func savePrice(s store, l clock, req sdk.ActionRequest) (sdk.ActionResult, error) {
	x, err := seriesOf(s, req.Params["series"])
	if err != nil {
		return nil, err
	}
	date := req.Params["date"]
	if _, err := parseDay(date); date != "" && err != nil {
		return nil, fmt.Errorf("the date %q is not a date", date)
	}
	today, err := l.today()
	if err != nil {
		return nil, err
	}
	p, errs := readPrice(x, date, req.Values, today)
	if len(errs) > 0 {
		return sdk.FieldErrorsResult{Fields: errs}, nil
	}
	if err := s.put(colManualPrices, p.key(), p); err != nil {
		return nil, err
	}
	return sdk.RefreshResult{}, nil
}

// deletePrice is the action price-delete: it deletes the owner's price of the parameter series on the parameter date,
// and answers refresh.
func deletePrice(s store, req sdk.ActionRequest) (sdk.ActionResult, error) {
	code, date := req.Params["series"], req.Params["date"]
	if _, err := parseDay(date); code == "" || err != nil {
		return nil, fmt.Errorf("no series and date to delete the price of: %q, %q", code, date)
	}
	if err := s.del(colManualPrices, ManualPrice{Code: code, Date: date}.key()); err != nil {
		return nil, err
	}
	return sdk.RefreshResult{}, nil
}

// shownPrices is how many of the owner's newest prices of a series the series view shows.
const shownPrices = 5

// manualPricesNodes is the series view's section of the owner's prices of x: the newest, each opening its form, and a
// button to the view prices.
func manualPricesNodes(s store, x Series) ([]sdk.Element, error) {
	list, err := listManualPrices(s, x.Code)
	if err != nil {
		return nil, err
	}
	target := sdk.ViewTarget("prices", map[string]string{"series": x.Code})
	nodes := []sdk.Element{headingNode("Your prices")}
	if len(list) == 0 {
		return append(nodes, paragraph("You have entered no price of "+x.Name+"."),
			buttonNode("Enter a price", target)), nil
	}
	return append(nodes,
		paragraph("In your quote a price of yours comes before MÁK's of its day. The newest, each day's "+
			"sale price on the right, under it its buy-back price:"),
		sdk.List{Items: listItems(priceRows(x, list[:min(len(list), shownPrices)]))},
		buttonNode("All your prices", target),
	), nil
}

// noBuyBackFrom is the first of the days before x's maturity on which MÁK buys none of it back, the zero time when its
// maturity cannot be read.
func noBuyBackFrom(x Series) time.Time {
	maturity, err := parseDay(x.Maturity)
	if err != nil {
		return time.Time{}
	}
	return noBuyBack(maturity).From
}

// makNear says whether MÁK published a buy-back price of x for a settle date within nearDays of settle.
func makNear(s store, x Series, settle time.Time) (bool, error) {
	from, to := settle.AddDate(0, 0, -nearDays).Format(time.DateOnly), settle.AddDate(0, 0, nearDays).Format(time.DateOnly)
	near, err := all[Price](s, colPrices, query{where: []cond{{"code", "eq", x.Code}, {"date", "gte", from},
		{"date", "lte", to}}})
	return slices.ContainsFunc(near, func(p Price) bool { return p.Bid != nil }), err
}
