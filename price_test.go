package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// said is what priceOn answers for code on date, on side, as one line: the price, where it comes from and the dates
// it is from; or "none: " and why.
func said(t *testing.T, m *memory, code, date string, side side) string {
	t.Helper()
	x, err := seriesOf(m, code)
	if err != nil {
		t.Fatal(err)
	}
	p, err := priceOn(m, x, mustDay(t, date), side)
	var no noQuote
	var none buysNone
	switch {
	case errors.As(err, &none):
		return "none: " + none.Error()
	case errors.As(err, &no):
		return "none: " + no.why
	case err != nil:
		t.Fatal(err)
	}
	line := p.Value.String() + " " + string(p.From)
	for i, d := range p.Dates {
		line += " " + d
		if p.Own[i] {
			line += " (yours)"
		}
	}
	if w := p.Window; w != nil {
		line += fmt.Sprintf(" from %s to %s", w.First.Format(time.DateOnly), w.Last.Format(time.DateOnly))
	}
	return line
}

// bid stores MÁK's buy-back price of code for the settle date, as the catalog job stores it; "" for none.
func bid(t *testing.T, m *memory, code, date, price string) {
	t.Helper()
	p := Price{V: 1, Code: code, Date: date, Bid: optionalDecimal(price)}
	if err := m.put(colPrices, p.key(), p); err != nil {
		t.Fatal(err)
	}
}

// unpublish takes MÁK's price of code for the settle date out of m.
func unpublish(m *memory, code, date string) { delete(m.docs[colPrices], code+"@"+date) }

func TestTheDaysPublishedPrice(t *testing.T) {
	m := stored(t)
	bid(t, m, "C270922U24", "2026-11-24", "99.1")
	bid(t, m, "C270922U24", "2026-11-27", "99.2")
	bid(t, m, "C270922U24", "2026-11-30", "99.3")
	for _, tt := range []struct {
		name, code, date string
		side             side
		want             string
	}{
		{"a forint series' buy-back price", "A270722Q24", "2026-11-23", buyBack, "99 published 2026-11-23"},
		{"its sale price", "A291025Q26", "2026-11-23", sale, "100 published 2026-11-23"},
		// Rule 13: a euro series is bought back at the next business day's price, settled on the day.
		{"a euro series' buy-back price: the next business day's", "C270922U24", "2026-11-23", buyBack,
			"99.1 published 2026-11-24"},
		{"on a Friday, the Monday's", "C270922U24", "2026-11-27", buyBack, "99.3 published 2026-11-30"},
		{"on a Sunday, the Monday's", "C270922U24", "2026-11-29", buyBack, "99.3 published 2026-11-30"},
		{"its sale price is the day's own", "C291025U26", "2026-11-23", sale, "100 published 2026-11-23"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := said(t, m, tt.code, tt.date, tt.side); got != tt.want {
				t.Errorf("%s on %s: %q, want %q", tt.code, tt.date, got, tt.want)
			}
		})
	}
}

// TestADayWithoutMAKsPriceIsEstimated: a day MÁK published no price for is interpolated by days between its prices on
// both sides, else, for a buy-back price, the nearest within 5 days on one side; else there is none (rule 13).
func TestADayWithoutMAKsPriceIsEstimated(t *testing.T) {
	m := stored(t)
	bid(t, m, "A270722Q24", "2026-11-27", "99.5")    // FixMÁP 2027/Q3: 99 on 2026-11-23 in the recorded feed
	bid(t, m, "A280824R25", "2026-11-26", "99.0002") // BMÁP 2028/R: 99 on 2026-11-23
	for _, tt := range []struct {
		name, code, date string
		side             side
		want             string
	}{
		{"between two days", "A270722Q24", "2026-11-25", buyBack, "99.25 interpolated 2026-11-23 2026-11-27"},
		{"a day after the first", "A270722Q24", "2026-11-24", buyBack, "99.125 interpolated 2026-11-23 2026-11-27"},
		// 99 + 0.0002 × 2 ÷ 3 = 99.000133…, to the feed's 4 decimals.
		{"rounded to 4 decimals", "A280824R25", "2026-11-25", buyBack, "99.0001 interpolated 2026-11-23 2026-11-26"},
		{"5 days after the last", "A270722Q24", "2026-12-02", buyBack, "99.5 nearby 2026-11-27"},
		{"6 days after the last", "A270722Q24", "2026-12-03", buyBack,
			"none: MÁK published no buy-back price of 2027/Q3 for 2026-12-03, nor one within 5 days of it."},
		{"5 days before the first", "A270722Q24", "2026-11-18", buyBack, "99 nearby 2026-11-23"},
		{"6 days before the first", "A270722Q24", "2026-11-17", buyBack,
			"none: MÁK published no buy-back price of 2027/Q3 for 2026-11-17, nor one within 5 days of it."},
		{"a sale price between two days", "D270120", "2026-11-25", sale, "99.291643 interpolated 2026-11-23 2026-11-30"},
		{"a sale price on one side only: none", "D270120", "2026-11-20", sale,
			"none: MÁK published no sale price of D270120 for 2026-11-20, nor on both sides of it."},
		{"a series MÁK no longer sells", "A270127J22", "2026-11-23", sale,
			"none: MÁK did not sell 2027/J on 2026-11-23: it published only its buy-back price."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.code == "D270120" {
				priced(t, m, "D270120", "2026-11-30", "99.3600", "0")
			}
			if got := said(t, m, tt.code, tt.date, tt.side); got != tt.want {
				t.Errorf("%s on %s: %q, want %q", tt.code, tt.date, got, tt.want)
			}
		})
	}
}

// TestNoBuyBackInTheLastTwoBusinessDays: in the last 2 business days before a series' rolled maturity MÁK quotes no
// buy-back price, whatever it published (rule 14); its sale price is not touched.
func TestNoBuyBackInTheLastTwoBusinessDays(t *testing.T) {
	m := stored(t)
	// FixMÁP 2027/Q1 matures on Friday 2027-01-22; MÁP Plusz N2027/46 on Sunday 2027-11-14, paid Monday 2027-11-15.
	for _, d := range []string{"2027-01-19", "2027-01-20", "2027-01-21"} {
		bid(t, m, "A270122Q24", d, "99.9")
	}
	for _, d := range []string{"2027-11-10", "2027-11-11", "2027-11-12"} {
		bid(t, m, "N271114", d, "99.9")
	}
	priced(t, m, "A270122Q24", "2027-01-20", "100", "1.6")
	for _, tt := range []struct {
		name, code, date string
		side             side
		want             string
	}{
		{"the third business day before", "A270122Q24", "2027-01-19", buyBack, "99.9 published 2027-01-19"},
		{"the second", "A270122Q24", "2027-01-20", buyBack,
			"none: MÁK buys none back from 2027-01-20: it redeems it at par on 2027-01-22."},
		{"the last", "A270122Q24", "2027-01-21", buyBack,
			"none: MÁK buys none back from 2027-01-20: it redeems it at par on 2027-01-22."},
		{"its sale price is not touched", "A270122Q24", "2027-01-20", sale, "100 published 2027-01-20"},
		{"a maturity on a Sunday: before the window", "N271114", "2027-11-10", buyBack, "99.9 published 2027-11-10"},
		{"a maturity on a Sunday: the Thursday", "N271114", "2027-11-11", buyBack,
			"none: MÁK buys none back from 2027-11-11: it redeems it at par on 2027-11-15."},
		{"a maturity on a Sunday: the Saturday", "N271114", "2027-11-13", buyBack,
			"none: MÁK buys none back from 2027-11-11: it redeems it at par on 2027-11-15."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := said(t, m, tt.code, tt.date, tt.side); got != tt.want {
				t.Errorf("%s on %s: %q, want %q", tt.code, tt.date, got, tt.want)
			}
		})
	}
}

// TestMAPPluszsParWindow: in the 5 business days after each coupon's payment day, not counting the day itself nor a
// decree working Saturday, MÁP Plusz is bought back at 100 %, whatever the feed holds; and no estimate crosses a
// window's edge (rule 15). The recorded feed, settle date 2026-11-23, shows the window's bounds.
func TestMAPPluszsParWindow(t *testing.T) {
	m := stored(t)
	for _, tt := range []struct {
		name, code string
		want       string
	}{
		// N2027/46 paid Monday 2026-11-16 (the 14th rolled): 2026-11-23 is the fifth business day after.
		{"N2027/46, its fifth day", "N271114", "100 par window from 2026-11-17 to 2026-11-23"},
		// N2028/47 paid Friday 2026-11-20: the first day after.
		{"N2028/47, its first day", "N281120", "100 par window from 2026-11-23 to 2026-11-27"},
		// N2028/46 paid Friday 2026-11-13: its fifth day was 2026-11-20.
		{"N2028/46, the day after its window", "N281113", "99 published 2026-11-23"},
		// N2027/47 paid Monday 2026-11-23 (the 21st rolled): the day itself is not in its window.
		{"N2027/47, its payment day", "N271121", "99 published 2026-11-23"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := said(t, m, tt.code, "2026-11-23", buyBack); got != tt.want {
				t.Errorf("%q, want %q", got, tt.want)
			}
		})
	}

	// With the feed's prices taken away, the window alone says it; the others have no price.
	for _, code := range []string{"N271114", "N281120", "N281113", "N271121"} {
		unpublish(m, code, "2026-11-23")
	}
	for code, want := range map[string]string{
		"N271114": "100 par window from 2026-11-17 to 2026-11-23",
		"N281120": "100 par window from 2026-11-23 to 2026-11-27",
		"N281113": "none: MÁK published no buy-back price of N2028/46 for 2026-11-23, nor one within 5 days of it.",
		"N271121": "none: MÁK published no buy-back price of N2027/47 for 2026-11-23, nor one within 5 days of it.",
	} {
		if got := said(t, m, code, "2026-11-23", buyBack); got != want {
			t.Errorf("%s without the feed's price: %q, want %q", code, got, want)
		}
	}

	// Whatever the feed holds: a price of 99.5 in the window is still 100 %.
	bid(t, m, "N271114", "2026-11-20", "99.5")
	if got, want := said(t, m, "N271114", "2026-11-20", buyBack), "100 par window from 2026-11-17 to 2026-11-23"; got != want {
		t.Errorf("a feed's price in the window: %q, want %q", got, want)
	}

	// A decree working Saturday does not count: N2027/31 paid Monday 2026-08-03 (the 1st rolled), its window runs
	// over Saturday 2026-08-08 to Monday 2026-08-10.
	bid(t, m, "N270801", "2026-08-11", "99")
	for date, want := range map[string]string{
		"2026-08-03": "none: MÁK published no buy-back price of N2027/31 for 2026-08-03, nor one within 5 days of it.",
		"2026-08-04": "100 par window from 2026-08-04 to 2026-08-10",
		"2026-08-10": "100 par window from 2026-08-04 to 2026-08-10",
		"2026-08-11": "99 published 2026-08-11",
	} {
		if got := said(t, m, "N270801", date, buyBack); got != want {
			t.Errorf("N2027/31 on %s: %q, want %q", date, got, want)
		}
	}

	// No estimate crosses a window's edge. N2027/46's window ended on 2026-11-23, where the feed holds 100: on
	// 2026-11-25 the price is the one after alone. N2028/47's window starts on 2026-11-23: on 2026-11-19 the price is
	// the one before alone.
	bid(t, m, "N271114", "2026-11-23", "100")
	bid(t, m, "N271114", "2026-11-27", "99.2")
	bid(t, m, "N281120", "2026-11-17", "99.1")
	bid(t, m, "N281120", "2026-11-24", "100")
	for _, tt := range []struct{ code, date, want string }{
		{"N271114", "2026-11-25", "99.2 nearby 2026-11-27"},
		{"N281120", "2026-11-19", "99.1 nearby 2026-11-17"},
	} {
		if got := said(t, m, tt.code, tt.date, buyBack); got != tt.want {
			t.Errorf("%s on %s: %q, want %q", tt.code, tt.date, got, tt.want)
		}
	}
	// Across a whole window: N2027/46's prices of 2026-11-13 and 2026-11-27 are on either side of it.
	bid(t, m, "N271114", "2026-11-13", "99")
	unpublish(m, "N271114", "2026-11-23")
	if got, want := said(t, m, "N271114", "2026-11-25", buyBack), "99.2 nearby 2026-11-27"; got != want {
		t.Errorf("across a whole window: %q, want %q", got, want)
	}
	// Outside the windows, an estimate between two days as for any series.
	bid(t, m, "N271114", "2026-12-01", "99.4")
	if got, want := said(t, m, "N271114", "2026-11-30", buyBack), "99.35 interpolated 2026-11-27 2026-12-01"; got != want {
		t.Errorf("between two days outside a window: %q, want %q", got, want)
	}
}

// TestTheRecordedFeedShowsTheParWindow: the par window rule, run over the recorded feed as the live check runs it over
// the live one, puts exactly the two series MÁK priced at 100 in their window, and agrees with all 155.
func TestTheRecordedFeedShowsTheParWindow(t *testing.T) {
	var a struct{ Data priceSheet }
	if err := json.Unmarshal(mustRead(t, "testdata/prices-MAPP.json"), &a); err != nil {
		t.Fatal(err)
	}
	a.Data.Group = "MAPP"
	var n notes
	c := checkParWindows(t, readPrices([]priceSheet{a.Data}, &n))
	if c.checked != 155 || len(c.differ) != 0 || len(c.unchecked) != 0 || !slices.Equal(c.in, []string{"N2027/46", "N2028/47"}) {
		t.Errorf("%+v", c)
	}
}
