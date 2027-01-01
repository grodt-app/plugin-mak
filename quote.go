package main

import (
	"cmp"
	"time"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
)

// The figures of a purchase: MÁK's quote for a day, or the user's MÁK statement, and what the buy stores from them.
//
// The quote's clean price is the sale price (ask) of that day by the day's price rule (price.go): the user's manual
// price of the day, else the price feed's when it published one; otherwise interpolated by days between the sale
// prices on both sides of the day, the user's or MÁK's, and marked estimated. Its accrued
// interest belongs to the same day, never to another: MÁK's own figure when it published
// a price that day, else the plugin's, computed from the series' periods (accrual.go). A day MÁK did not sell the
// series on, or without a sale price on both sides, has no quote: the user enters their statement's figures.

// quote is MÁK's quote for a series on Date: Clean and Accrued in % of par, Clean to priceDecimals, Accrued to
// accruedDecimals. Estimated is a clean price interpolated between the published prices of PriceDates; otherwise
// PriceDates is Date alone. Own says, for each of PriceDates, whether it is the owner's manual price; Manual that the
// clean price is the owner's manual price of the day. Accrued says where the accrued interest comes from.
type quote struct {
	Date       string
	Clean      decimal.Decimal
	Estimated  bool
	Manual     bool
	PriceDates []string
	Own        []bool
	Accrued    accrued
}

// accrued is a series' accrued interest on a day, in % of par, to accruedDecimals: MÁK's figure (FromMAK), or the
// plugin's (accrual.go), with why it is what it is.
type accrued struct {
	Value   decimal.Decimal
	FromMAK bool
	accrual
}

// noQuote is why there is no quote, or no accrued interest, for a day: a sentence the user reads. undated, when not
// "", says the same without a date, for a view's text or a field's error, which hold no date: dates are typed values
// the core writes in the user's locale. The day asked for is "that day" in it; dates are the other
// dates it names, which a view shows as rows (reasonNodes).
type noQuote struct {
	why, undated string
	dates        []dated
}

func (n noQuote) Error() string { return n.why }

// text is n's sentence without a date.
func (n noQuote) text() string { return cmp.Or(n.undated, n.why) }

// headingNode is a heading of level 3 with the words text.
func headingNode(text string) sdk.Heading { return sdk.Heading{Level: 3, Children: sdk.W(text)} }

// paragraph is a text with the words text.
func paragraph(text string) sdk.Text { return sdk.Text{Children: sdk.W(text)} }

// buttonNode is a secondary button with the words label, leading to target.
func buttonNode(label string, target sdk.Target) sdk.Button {
	return sdk.Button{Variant: "secondary", OnPress: target, Children: sdk.W(label)}
}

// statNode is a figure with its label: the label on the left, and the value on the right, coloured by direction
// when it has one.
func statNode(label string, value sdk.Value, direction *string) sdk.Inline {
	right := sdk.Element(sdk.Text{Variant: "body-strong", Children: sdk.Words{value}})
	if direction != nil {
		right = sdk.Figure{Figure: &sdk.FigureFigure{Text: sdk.Words{value}, Direction: *direction}}
	}
	return sdk.Inline{Justify: "between", Children: []sdk.Element{
		sdk.Text{Children: sdk.W(label)}, right}}
}

// listRow is one row of a list: its title, under it its detail, on the right its value and under it its second
// value, coloured by direction when it has one, leading to its target when it has one. Only Title is required.
type listRow struct {
	Title       sdk.Value
	Detail      *sdk.Value
	Value       *sdk.Value
	SecondValue *sdk.Value
	Direction   *string
	Target      *sdk.Target
}

// listItems is rows as the items of a list.
func listItems(rows []listRow) []sdk.ListItem {
	items := make([]sdk.ListItem, len(rows))
	for i, r := range rows {
		items[i] = listItem(r)
	}
	return items
}

// listItem is r as an item of a list: its value on the right, its second value under it, as a stack when it has
// both, a figure coloured by its direction when it has one and no second value, and its second value alone, as
// the label under an empty first line, when it has no value.
func listItem(r listRow) sdk.ListItem {
	item := sdk.ListItem{Title: sdk.Words{r.Title}}
	if r.Detail != nil {
		item.Detail = sdk.Words{*r.Detail}
	}
	if r.Target != nil {
		item.OnPress = *r.Target
	}
	first := func() sdk.Element {
		return sdk.Text{Inline: true, Variant: "body-strong", Children: sdk.Words{*r.Value}}
	}
	second := func() sdk.Element {
		if r.Direction != nil {
			return sdk.Figure{Size: "small", Figure: &sdk.FigureFigure{
				Text: sdk.Words{*r.SecondValue}, Direction: *r.Direction}}
		}
		return sdk.Text{Inline: true, Variant: "label", Tone: "muted", Children: sdk.Words{*r.SecondValue}}
	}
	switch {
	case r.Value != nil && r.SecondValue != nil:
		item.Value = sdk.Stack{Gap: "hair", Align: "end", Children: []sdk.Element{first(), second()}}
	case r.Value != nil && r.Direction != nil:
		item.Value = sdk.Figure{Figure: &sdk.FigureFigure{Text: sdk.Words{*r.Value}, Direction: *r.Direction}}
	case r.Value != nil:
		item.Value = first()
	case r.SecondValue != nil:
		item.Value = second()
	}
	return item
}

// reasonNodes is text, a reason without a date, and the dates it names, as rows whose values are dates.
func reasonNodes(text string, dates []dated) []sdk.Element {
	nodes := []sdk.Element{paragraph(text)}
	if len(dates) == 0 {
		return nodes
	}
	rows := make([]listRow, len(dates))
	for i, d := range dates {
		rows[i] = listRow{Title: sdk.TextValue(d.label), Value: new(sdk.DateValue(d.date))}
	}
	return append(nodes, sdk.List{Items: listItems(rows)})
}

// cannotCompute is the noQuote of accrued interest that cannot be computed, as err says.
func cannotCompute(err error) noQuote {
	undated, dates := undatedOf(err)
	return noQuote{why: "The accrued interest cannot be computed: " + err.Error() + ".",
		undated: "The accrued interest cannot be computed: " + undated + ".", dates: dates}
}

// accruedOn is the accrued interest of x on d: MÁK's, when the price feed published one for the day, else the
// plugin's. An error is a noQuote when the plugin cannot compute it.
func accruedOn(s store, x Series, d time.Time) (accrued, error) {
	var p Price
	found, err := s.get(colPrices, x.Code+"@"+d.Format(time.DateOnly), &p)
	if err != nil {
		return accrued{}, err
	}
	if found && p.Accrued != nil {
		return accrued{Value: *p.Accrued, FromMAK: true}, nil
	}
	sc, err := scheduleOf(s, x)
	if err != nil {
		return accrued{}, cannotCompute(err)
	}
	a, err := sc.accrue(d)
	if err != nil {
		return accrued{}, cannotCompute(err)
	}
	return accrued{Value: a.Accrued.Round(accruedDecimals), accrual: a}, nil
}

// quoteOn is MÁK's quote for x on d, which is on or after its issue date and before its maturity: its sale price by
// the day's price rule (priceOn), which interpolates and never takes one side alone for a sale price, with the day's
// accrued interest.
func quoteOn(s store, x Series, d time.Time) (quote, error) {
	p, err := priceOn(s, x, d, sale)
	if err != nil {
		return quote{}, err
	}
	q := quote{Date: p.Date, Clean: p.Value, Estimated: p.estimated(), Manual: p.From == manual, PriceDates: p.Dates,
		Own: p.Own}
	if q.Accrued, err = accruedOn(s, x, d); err != nil {
		return quote{}, err
	}
	return q, nil
}

// nearest is the price of the series code nearest to date before it (op lt, desc) or after it (op gt), nil for none.
func nearest(s store, code, op, date string, desc bool) (*Price, error) {
	page, err := s.query(colPrices, query{where: []cond{{"code", "eq", code}, {"date", op, date}}, orderBy: "date",
		desc: desc, limit: 1})
	if err != nil || len(page.Documents) == 0 {
		return nil, err
	}
	var p Price
	if err := page.Documents[0].Decode(&p); err != nil {
		return nil, err
	}
	return &p, nil
}

// cmpErr is the first of errs that is not nil.
func cmpErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// cash is what face of a series in currency costs at clean + accrued, in % of par: face × (clean + accrued) ÷ 100,
// rounded half away from zero to the currency's minor unit.
func cash(face, clean, accrued decimal.Decimal, currency string) decimal.Decimal {
	return face.Mul(clean.Add(accrued)).Shift(-2).Round(minorUnits[currency])
}

// roundedTo says how cash rounds an amount in currency, for a quote's total: "Rounded to whole forints" or "Rounded to
// the cent".
func roundedTo(currency string) string {
	return "Rounded to " + map[int32]string{0: "whole forints", 2: "the cent"}[minorUnits[currency]]
}

// noTimeZone is what a view says while the owner has no time zone, which says which day is today: set it in Settings
// to do what they would.
func noTimeZone(to string) string {
	return "You have no time zone yet, which says which day is today: set it in Settings to " + to + "."
}
