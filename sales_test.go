package main

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/grodt-app/grodt/sdk"
)

// salesLines is the view sales of b's owner with the parameters params, as the core reads it, one line each (shown),
// none of its words holding a date; and where each row leads, by its title: "view <name>" then each parameter as
// key=value, in key order.
func salesLines(t *testing.T, m *memory, b *books, params map[string]string) ([]string, map[string]string) {
	t.Helper()
	v := reader{t}.view(salesView(m, b, sdk.ViewRequest{Params: params}))
	noDateInView(t, v)
	lines, rows := shown(v)
	leads := map[string]string{}
	for _, r := range rows {
		if r.Target == nil {
			continue
		}
		s := "view " + deref(r.Target.View)
		for _, k := range slices.Sorted(maps.Keys(r.Target.Params)) {
			s += " " + k + "=" + r.Target.Params[k]
		}
		leads[deref(r.Title.Text)] = s
	}
	return lines, leads
}

// rowLines is the lines of lines that are rows.
func rowLines(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !strings.Contains(l, " | ") })
}

// TestTheSalesListTheSeriesTheAccountHoldsToday: Add transaction's "Government bond sale" lists each series the
// opened account holds today, in all its portfolios, with the face held and what MÁK would pay for it today, face ×
// (buy-back price + accrued interest) ÷ 100, rounded; not another account's, nor one the account sold off. Each opens
// the view sell of the series, for the account.
func TestTheSalesListTheSeriesTheAccountHoldsToday(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-23")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-25", "1000000")
	b.buy("A270722Q24", "acc-1", "pf-b", "2024-11-25", "200000")
	b.buy("D270120", "acc-1", "", "2026-09-23", "1000000")
	b.buy("C270922U24", "acc-1", "", "2024-11-25", "10000")
	b.buy("A291025Q26", "acc-1", "", "2026-11-02", "500000")
	b.transact("sell", "A291025Q26", "acc-1", "", "2026-11-20", "500000") // sold off
	b.buy("A291025Q26", "acc-2", "", "2026-11-02", "300000")              // another account's

	lines, leads := salesLines(t, m, b, kv("accountId=acc-1"))
	contains(t, strings.Join(lines, "\n"), "# Government bond sale")
	checkLines(t, "rows", rowLines(lines), []string{
		"D270120 | DKJ | 1000000 HUF | 990347 HUF",                                                // 1,000,000 × 99.0347 ÷ 100
		"2027/Q3 · A270722Q24 | FixMÁP | 1200000 HUF | 1195304 HUF",                               // 1,200,000 × (99 + 0.6087) ÷ 100
		"2027/U_EUR · C270922U24 | EMÁP, the buy-back amount estimated | 10000 EUR | 9946.19 EUR", // as the panel's
	})
	want := map[string]string{
		"D270120":                 "view sell accountId=acc-1 instrumentId=inst-D270120 series=D270120",
		"2027/Q3 · A270722Q24":    "view sell accountId=acc-1 instrumentId=inst-A270722Q24 series=A270722Q24",
		"2027/U_EUR · C270922U24": "view sell accountId=acc-1 instrumentId=inst-C270922U24 series=C270922U24",
	}
	if !maps.Equal(leads, want) {
		t.Errorf("the rows lead to\n%v\nwant\n%v", leads, want)
	}
}

// TestTheSalesOfAPortfolio: opened for a portfolio, the list holds only what the account holds in it, and each row
// opens the view sell for the account and the portfolio, whose form starts on them.
func TestTheSalesOfAPortfolio(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-23")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-25", "1000000")
	b.buy("A270722Q24", "acc-1", "pf-b", "2024-11-25", "200000")
	b.buy("D270120", "acc-1", "", "2026-09-23", "1000000")
	b.buy("D270120", "acc-2", "pf-b", "2026-09-23", "1000000")

	lines, leads := salesLines(t, m, b, kv("accountId=acc-1", "portfolioId=pf-b"))
	checkLines(t, "rows", rowLines(lines), []string{
		"2027/Q3 · A270722Q24 | FixMÁP | 200000 HUF | 199217 HUF", // 200,000 × (99 + 0.6087) ÷ 100 = 199,217.4
	})
	want := map[string]string{"2027/Q3 · A270722Q24": "view sell accountId=acc-1 instrumentId=inst-A270722Q24 " +
		"portfolioId=pf-b series=A270722Q24"}
	if !maps.Equal(leads, want) {
		t.Errorf("the rows lead to %v, want %v", leads, want)
	}

	// The sale form it opens starts on pf-b, though pf-a holds more.
	_, rows := shown(reader{t}.view(salesView(m, b, sdk.ViewRequest{Params: kv("accountId=acc-1", "portfolioId=pf-b")})))
	_, v := saleView(t, m, b, rows[0].Target.Params, nil)
	start, _ := startsOn(formOf(t, v))
	checkLines(t, "the sale form", []string{start["accountId"], start["portfolioId"]}, []string{"acc-1", "pf-b"})
}

// TestTheSalesWithNoneHeld: an account that holds no bond today, one sold off included, has a line that says so and
// no rows; so has one without a time zone, which says how to set it.
func TestTheSalesWithNoneHeld(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-23")
	b.buy("A291025Q26", "acc-1", "", "2026-11-02", "500000")
	b.transact("sell", "A291025Q26", "acc-1", "", "2026-11-20", "500000")
	b.buy("A291025Q26", "acc-2", "", "2026-11-02", "300000")
	for _, tt := range []struct {
		name   string
		params map[string]string
		want   string
	}{
		{"sold off", kv("accountId=acc-1"),
			"You hold no government bond in this account today, so there is nothing to sell back."},
		{"another portfolio", kv("accountId=acc-2", "portfolioId=pf-a"),
			"You hold no government bond in this account and portfolio today, so there is nothing to sell back."},
	} {
		lines, _ := salesLines(t, m, b, tt.params)
		checkLines(t, tt.name, lines, []string{"# Government bond sale", tt.want})
	}
	b.day = ""
	lines, _ := salesLines(t, m, b, kv("accountId=acc-2"))
	checkLines(t, "no time zone", lines, []string{"# Government bond sale",
		"You have no time zone yet, which says which day is today: set it in Settings to sell a bond."})
}

// TestTheSalesWithoutABuyBackAmount: a series MÁK buys none back today, in the last 2 business days before its
// maturity, is listed with its face, says so, and still opens the view sell, where the statement's figures sell it.
// A series the catalogue does not have is listed by its code, says so, and opens nothing.
func TestTheSalesWithoutABuyBackAmount(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2027-01-19")
	b.buy("D270120", "acc-1", "", "2026-09-23", "1000000")
	b.buy("X999999", "acc-1", "", "2026-09-23", "1000")
	lines, leads := salesLines(t, m, b, kv("accountId=acc-1"))
	checkLines(t, "rows", rowLines(lines), []string{
		"D270120 | DKJ | 1000000 HUF | MÁK buys none back",
		"X999999 |  | 1000 | Not in the catalogue",
	})
	want := map[string]string{"D270120": "view sell accountId=acc-1 instrumentId=inst-D270120 series=D270120"}
	if !maps.Equal(leads, want) {
		t.Errorf("the rows lead to %v, want %v", leads, want)
	}
}
