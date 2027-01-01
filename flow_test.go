package main

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/grodt-app/grodt/sdk"
	"github.com/grodt-app/grodt/sdk/ui"
)

// stored is the catalogue the catalog job stores from the recorded answers.
func stored(t *testing.T) *memory {
	m := newMemory(t)
	run(t, context.Background(), newSite(t), m)
	return m
}

// view is v as the core reads it: strictly, with the SDK's reader of views.
type reader struct{ t *testing.T }

func (r reader) view(v sdk.View, err error) *ui.ReadTree {
	t := r.t
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ui.ReadView(b)
	if err != nil {
		t.Fatalf("the core refuses the view: %v", err)
	}
	return got
}

// shownValue is x as the core writes it once, in the tests' lines: its text, its date, "ratio " and its ratio, its
// number, or its amount with its currency; "" for none.
func shownValue(x *sdk.Value) string {
	switch {
	case x == nil:
		return ""
	case x.Text != nil:
		return *x.Text
	case x.Date != nil:
		return *x.Date
	case x.Ratio != nil:
		return "ratio " + x.Ratio.String()
	case x.Number != nil:
		return x.Number.String()
	case x.Amount != nil:
		return x.Amount.String() + " " + *x.Currency
	}
	return ""
}

// shownWords is w as one line's words: each part as shownValue, joined.
func shownWords(w sdk.Words) string {
	var s string
	for _, p := range w {
		v := p
		s += shownValue(&v)
	}
	return s
}

// nodeWords is n's children as words.
func nodeWords(n sdk.Node) sdk.Words {
	w, _ := n.Props["children"].(sdk.Words)
	return w
}

// nodeValue is the one value of a text or figure node n: the text's first words, or the figure's text's first words.
func nodeValue(n sdk.Node) *sdk.Value {
	var w sdk.Words
	switch n.Type {
	case "Text":
		w = nodeWords(n)
	case "Figure":
		if f, ok := n.Props["figure"].(map[string]any); ok {
			w, _ = f["text"].(sdk.Words)
		}
	}
	if len(w) == 0 {
		return nil
	}
	v := w[0]
	return &v
}

// shownRow is an item of a list node, as a row: its title, detail, value (a stack's first text, a figure, or a text)
// and second value (a stack's second, or a label text alone), and its target.
func shownRow(item map[string]any) listRow {
	var r listRow
	if w, ok := item["title"].(sdk.Words); ok && len(w) > 0 {
		r.Title = w[0]
	}
	if w, ok := item["detail"].(sdk.Words); ok && len(w) > 0 {
		v := w[0]
		r.Detail = &v
	}
	if t, ok := item["onPress"].(sdk.Target); ok {
		r.Target = &t
	}
	vn, ok := item["value"].(sdk.Node)
	if !ok {
		return r
	}
	switch vn.Type {
	case "Stack":
		if ch, ok := vn.Props["children"].([]sdk.Node); ok {
			if len(ch) > 0 {
				r.Value = nodeValue(ch[0])
			}
			if len(ch) > 1 {
				r.SecondValue = nodeValue(ch[1])
			}
		}
	case "Text":
		if vn.Props["variant"] == "label" {
			r.SecondValue = nodeValue(vn)
		} else {
			r.Value = nodeValue(vn)
		}
	case "Figure":
		r.Value = nodeValue(vn)
	}
	return r
}

// shown is what a view shows: its headings, texts and stats, each row, each button ("button " and its label), and
// each form's fields ("field " and its label, a select's with its options' labels after a colon) and submit ("submit "
// and its label), as one line each. The lines of buttons and fields hold only their words, never a value or a target,
// so that noDateInText checks them; targets (targets).
func shown(v *ui.ReadTree) (lines []string, rows []listRow) {
	var walk func(nodes []sdk.Node)
	walk = func(nodes []sdk.Node) {
		for _, n := range nodes {
			switch n.Type {
			case "Heading":
				lines = append(lines, "# "+shownWords(nodeWords(n)))
			case "Text":
				lines = append(lines, shownWords(nodeWords(n)))
			case "Inline":
				if ch, ok := n.Props["children"].([]sdk.Node); ok && len(ch) == 2 {
					lines = append(lines, shownWords(nodeWords(ch[0]))+": "+shownValue(nodeValue(ch[1])))
				}
			case "List":
				if items, ok := n.Props["items"].([]map[string]any); ok {
					for _, item := range items {
						r := shownRow(item)
						lines = append(lines, strings.Join([]string{shownValue(&r.Title), shownValue(r.Detail),
							shownValue(r.Value), shownValue(r.SecondValue)}, " | "))
						rows = append(rows, r)
					}
				}
			case "Button":
				lines = append(lines, "button "+shownWords(nodeWords(n)))
			case "Submit":
				lines = append(lines, "submit "+shownWords(nodeWords(n)))
			case "AccountField", "TextField", "MoneyField", "AmountField", "DateField", "PortfolioField", "SelectField", "Switch":
				lines = append(lines, "field "+fieldLabel(n))
			case "Form", "Group":
				if ch, ok := n.Props["children"].([]sdk.Node); ok {
					walk(ch)
				}
			}
		}
	}
	walk(v.Nodes)
	return lines, rows
}

// fieldLabel is f's label, and a select's options' labels after a colon.
func fieldLabel(f sdk.Node) string {
	label := shownWords(propWords(f, "label"))
	if f.Type == "SelectField" {
		var opts []string
		if o, ok := f.Props["options"].([]sdk.Option); ok {
			for _, x := range o {
				opts = append(opts, x.Label)
			}
		}
		return label + ": " + strings.Join(opts, " / ")
	}
	return label
}

// propWords is n's prop prop as words.
func propWords(n sdk.Node, prop string) sdk.Words {
	w, _ := n.Props[prop].(sdk.Words)
	return w
}

// targets is where each button and submit of v leads, by its label: "view <name>" or "action <name>", then each
// parameter as key=value, in key order.
func targets(v *ui.ReadTree) map[string]string {
	out := map[string]string{}
	say := func(t sdk.Target) string {
		s := "view " + deref(t.View)
		if t.Action != nil {
			s = "action " + *t.Action
		}
		for _, k := range slices.Sorted(maps.Keys(t.Params)) {
			s += " " + k + "=" + t.Params[k]
		}
		return s
	}
	for _, n := range v.Nodes {
		switch n.Type {
		case "Button":
			if t, ok := n.Props["onPress"].(sdk.Target); ok {
				out[shownWords(nodeWords(n))] = say(t)
			}
		case "Form":
			t, _ := n.Props["onSubmit"].(sdk.Target)
			var walk func(nodes []sdk.Node)
			walk = func(nodes []sdk.Node) {
				for _, f := range nodes {
					if f.Type == "Submit" {
						out[shownWords(nodeWords(f))] = say(t)
					} else if ch, ok := f.Props["children"].([]sdk.Node); ok {
						walk(ch)
					}
				}
			}
			if ch, ok := n.Props["children"].([]sdk.Node); ok {
				walk(ch)
			}
		}
	}
	return out
}

// deref is *s, "" for nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestCatalogViewListsTodaysCatalogue(t *testing.T) {
	m := stored(t)
	req := sdk.ViewRequest{Params: map[string]string{"accountId": "acc-1", "portfolioId": "pf-1"}}
	lines, rows := shown(reader{t}.view(catalogView(m, req)))
	if len(rows) != 259 {
		t.Errorf("%d rows", len(rows))
	}
	all := strings.Join(lines, "\n")
	for _, want := range []string{
		"MÁK's prices for: 2026-11-23",
		"# FixMÁP · HUF · on sale",
		"2029/Q2 · A291025Q26 | 2029-10-25 | ratio 0.055 | ratio 1",
		"# FixMÁP · HUF · no longer sold",
		"2027/Q1 · A270122Q24 | 2027-01-22 | ratio 0.07 | ratio 0.99", // the buy-back price
		"# PMÁP · HUF · on sale",
		"# BMÁP · HUF · on sale",
		"# EMÁP · EUR · on sale",
		"2029/U_EUR · C291025U26 | 2029-10-25 | ratio 0.02642 | ratio 1",
		"# PEMÁP · EUR · no longer sold",
		"2026/X_EUR · C261127X21 | 2026-11-27 | ratio 0.0305 | ratio 0.99",
		"# MÁP Plusz · HUF · on sale",
		"2031/M6 · A311127M26 | 2031-11-27 | ratio 0.05 | ratio 1",
		"# DKJ · HUF · on sale",
		"D261223 · D261223 | 2026-12-23 | No coupon | ratio 0.996181",
		"# Not supported yet",
		"2032/S_BABA · A321202S13 | 2032-12-02 | Babakötvény | Not supported yet",
		"2026/D · A261222D17 | 2026-12-22 | KTV | Not supported yet",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in\n%s", want, all)
		}
	}
	for _, r := range rows {
		title := *r.Title.Text
		unsupported := r.SecondValue != nil && r.SecondValue.Text != nil && *r.SecondValue.Text == "Not supported yet"
		switch {
		case unsupported && r.Target != nil:
			t.Errorf("%s, not supported, can be chosen", title)
		case !unsupported && (r.Target == nil || *r.Target.View != "series" || r.Target.Params["accountId"] != "acc-1" ||
			r.Target.Params["portfolioId"] != "pf-1" || !strings.HasSuffix(title, " · "+r.Target.Params["series"])):
			t.Errorf("%s opens %+v", title, r.Target)
		}
	}
}

func TestCatalogViewSearches(t *testing.T) {
	m := stored(t)
	for search, want := range map[string]int{
		"C291025U26":   1,
		"c291025u26":   1,
		"pemap":        4, // without its accent
		"PEMÁP":        4,
		"emáp eur":     7,  // EMÁP and PEMÁP: every word must match
		"mápp_t":       23, // the price feed's word for the new MÁP Plusz series
		"babakötvény":  14, // not supported, still listed
		"2029/q2":      1,
		"dkj":          8,
		"nothing-like": 0,
	} {
		lines, rows := shown(reader{t}.view(catalogView(m, sdk.ViewRequest{Values: map[string]string{"query": search}})))
		if len(rows) != want {
			t.Errorf("%q: %d rows, want %d:\n%s", search, len(rows), want, strings.Join(lines, "\n"))
		}
		if want == 0 && !strings.Contains(strings.Join(lines, "\n"), "No series matches") {
			t.Errorf("%q: %s", search, lines)
		}
	}
}

func TestCatalogViewBeforeTheJobRan(t *testing.T) {
	lines, _ := shown(reader{t}.view(catalogView(newMemory(t), sdk.ViewRequest{})))
	if !strings.Contains(strings.Join(lines, "\n"), "The catalogue is empty") {
		t.Errorf("%q", lines)
	}
}

func TestSeriesView(t *testing.T) {
	m := stored(t)
	lines, _ := shown(reader{t}.view(seriesView(m, newBook(t), sdk.ViewRequest{Params: map[string]string{"series": "A270127J22"}})))
	all := strings.Join(lines, "\n")
	for _, want := range []string{
		"# 2027/J · A270127J22",
		"Type |  | PMÁP | ",
		"Currency |  | HUF | ",
		"Issue date |  | 2022-09-30 | ",
		"Maturity |  | 2027-01-27 | ",
		"MÁK's prices for |  | 2026-11-23 | ",
		"Sale price, % of par |  | Not on sale | ",
		"Buy-back price, % of par |  | 99 | ",
		"Accrued interest, % of par |  | 4.2329 | ",
		"# Rates MÁK publishes",
		"2026-01-27 | 2027-01-26 | ",
		"To work out the purchase: enter the face amount.",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in\n%s", want, all)
		}
	}

	lines, _ = shown(reader{t}.view(seriesView(m, newBook(t), sdk.ViewRequest{Params: map[string]string{"series": "A321202S13"}})))
	if all := strings.Join(lines, "\n"); !strings.Contains(all, "Its type, Babakötvény, is not supported yet") ||
		strings.Contains(all, "To work out the purchase") {
		t.Errorf("a series not supported:\n%s", all)
	}

	lines, _ = shown(reader{t}.view(seriesView(m, newBook(t), sdk.ViewRequest{Params: map[string]string{"series": "N261129"}})))
	if all := strings.Join(lines, "\n"); !strings.Contains(all, "publishes no rate for N2026/48") {
		t.Errorf("a series without rates:\n%s", all)
	}

	if _, err := seriesView(m, newBook(t), sdk.ViewRequest{Params: map[string]string{"series": "X"}}); err == nil {
		t.Error("an unknown series")
	}
}
