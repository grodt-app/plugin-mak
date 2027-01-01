package main

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
)

// The flow of the Add-transaction entry "Government bond" (manifest.json): the view catalog lists today's catalogue,
// the series of the newest settle date the catalog job stored, grouped by type, each on sale or not, and searched
// live by series code, name or type. A supported series opens the view series, its buy form (buy.go). A series of a
// type not supported yet is listed under its own heading, with its type and "Not supported yet", and opens nothing.

var hundred = decimal.NewFromInt(100)

// percent is a percentage as MÁK writes it, 5.5 for 5.50 %, as a ratio value, which the core writes to 2 decimals.
func percent(d decimal.Decimal) sdk.Value { return sdk.RatioValue(d.Div(hundred)) }

// catalogView is the view catalog.
func catalogView(s store, req sdk.ViewRequest) (sdk.View, error) {
	head := []sdk.Element{headingNode("Government bonds")}
	newest, err := s.query(colSeries, query{orderBy: "seen", desc: true, limit: 1})
	if err != nil {
		return sdk.View{}, err
	}
	if len(newest.Documents) == 0 {
		return sdk.View{Nodes: append(head, paragraph("The catalogue is empty: the MÁK plugin's catalog "+
			"job has not stored it yet. An admin runs it with \"Run now\" on the Data and jobs page."))}, nil
	}
	var top Series
	if err := newest.Documents[0].Decode(&top); err != nil {
		return sdk.View{}, err
	}
	list, err := all[Series](s, colSeries, query{where: []cond{{"seen", "eq", top.Seen}}})
	if err != nil {
		return sdk.View{}, err
	}
	search := strings.TrimSpace(req.Values["query"])
	head = append(head,
		paragraph("Each series shows its maturity under it, and on the right its current rate a year and "+
			"its price as a percentage of par: MÁK's sale price for a series on sale, its buy-back price for one no "+
			"longer sold. Search by series code, name or type."),
		statNode("MÁK's prices for", sdk.DateValue(top.Seen), nil),
		sdk.Form{OnChange: true, Children: []sdk.Element{sdk.TextField{Name: "query",
			Label: sdk.W("Series code, name or type"), DefaultValue: search}}},
	)
	found := slices.DeleteFunc(list, func(x Series) bool { return !matches(x, search) })
	if len(found) == 0 {
		return sdk.View{Nodes: append(head, paragraph(fmt.Sprintf("No series matches %q.", search)))}, nil
	}
	slices.SortFunc(found, func(a, b Series) int {
		return cmp.Or(cmp.Compare(a.Maturity, b.Maturity), cmp.Compare(a.Code, b.Code))
	})
	params := map[string]string{}
	for _, k := range []string{"accountId", "portfolioId"} {
		if v := req.Params[k]; v != "" {
			params[k] = v
		}
	}
	nodes := head
	add := func(heading string, rows []listRow) {
		if len(rows) > 0 {
			nodes = append(nodes, headingNode(heading), sdk.List{Items: listItems(rows)})
		}
	}
	for _, typ := range types {
		for _, onSale := range []bool{true, false} {
			var group []Series
			for _, x := range found {
				if x.Supported && x.Type == typ && (x.Price.Ask != nil) == onSale {
					group = append(group, x)
				}
			}
			if len(group) == 0 {
				continue
			}
			state := "on sale"
			if !onSale {
				state = "no longer sold"
			}
			rows := make([]listRow, len(group))
			for i, x := range group {
				rows[i] = listRow{Title: sdk.TextValue(x.Name + " · " + x.Code), Detail: new(sdk.DateValue(x.Maturity)),
					Value: new(rateValue(x)), SecondValue: priceValue(x),
					Target: new(sdk.ViewTarget("series", with(params, "series", x.Code)))}
			}
			add(typeLabel(typ)+" · "+currencies(group)+" · "+state, rows)
		}
	}
	var rows []listRow
	slices.SortStableFunc(found, func(a, b Series) int { return cmp.Compare(typeLabel(a.Type), typeLabel(b.Type)) })
	for _, x := range found {
		if !x.Supported {
			rows = append(rows, listRow{Title: sdk.TextValue(x.Name + " · " + x.Code), Detail: new(sdk.DateValue(x.Maturity)),
				Value: new(sdk.TextValue(typeLabel(x.Type))), SecondValue: new(sdk.TextValue("Not supported yet"))})
		}
	}
	add("Not supported yet", rows)
	return sdk.View{Nodes: nodes}, nil
}

// matches says whether every word of search is in the series code, name, type or currency of x, whatever their
// case and accents; an empty search matches all.
func matches(x Series, search string) bool {
	hay := fold(strings.Join([]string{x.Code, x.Name, x.Type, typeLabel(x.Type), x.SecurityType, x.Currency}, " "))
	for _, w := range strings.Fields(fold(search)) {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// rateValue is the current rate of x as the catalogue shows it.
func rateValue(x Series) sdk.Value {
	r := x.CurrentRate
	switch {
	case x.Type == DKJ:
		return sdk.TextValue("No coupon")
	case r == nil:
		return sdk.TextValue("No rate yet")
	case r.Pending:
		return sdk.TextValue("Rate pending")
	case r.Rate != nil:
		return percent(*r.Rate)
	}
	return sdk.TextValue(r.Low.String() + "–" + r.High.String() + " %")
}

// priceValue is the price of x as the catalogue shows it: its sale price, else its buy-back price; nil for none.
func priceValue(x Series) *sdk.Value {
	switch {
	case x.Price.Ask != nil:
		return new(percent(*x.Price.Ask))
	case x.Price.Bid != nil:
		return new(percent(*x.Price.Bid))
	}
	return nil
}

// currencies are the currencies of group, in order, joined.
func currencies(group []Series) string {
	set := map[string]bool{}
	for _, x := range group {
		set[x.Currency] = true
	}
	return strings.Join(slices.Sorted(maps.Keys(set)), ", ")
}

// with is params and key with value.
func with(params map[string]string, key, value string) map[string]string {
	out := maps.Clone(params)
	out[key] = value
	return out
}
