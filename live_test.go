package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// TestLive asks the real allampapir.hu, with seven requests (a token, five price groups, the rates), and ÁKK, with one
// (the cash flow of 2027/Q3): run by hand with MAK_LIVE=1 (README), never in CI. It checks that the parser still
// reads every record and field of both feeds, that every supported type is still in them, that ÁKK's cash flow
// still reads into the schedule recorded on 2026-11-22, and that every MÁP Plusz series the par window rule puts in
// its window on the feed's settle date has a buy-back price of 100, and no other does (rule 15; checkParWindows).
func TestLive(t *testing.T) {
	if os.Getenv("MAK_LIVE") == "" {
		t.Skip("set MAK_LIVE=1 to ask the real allampapir.hu")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	f := newFeed(feedBase, func() (bool, time.Time, error) { return true, time.Time{}, nil })
	sheets, err := f.allPrices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	records, err := f.rates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var n notes
	list := readPrices(sheets, &n)
	periods := readRates(records, &n)
	for _, s := range n.skipped {
		t.Errorf("left out: %s", s)
	}
	for _, s := range n.unreadable {
		t.Errorf("unreadable: %s", s)
	}
	inPrices, inRates, words, dates := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	for _, l := range list {
		inPrices[l.series.Type]++
		dates[l.price.Date]++
		if !l.series.Supported {
			words[l.series.SecurityType]++
		}
	}
	for _, p := range periods {
		inRates[p.Type]++
	}
	t.Logf("%d series on settle dates %v, by type %v; not supported: %v", len(list), dates, inPrices, words)
	t.Logf("%d rate periods, by type %v", len(periods), inRates)
	for _, typ := range types {
		if inPrices[typ] == 0 {
			t.Errorf("the price feed lists no %s", typ)
		}
	}
	for _, typ := range []string{FixMAP, PMAP, BMAP, EMAP, PEMAP, MAPPlusz} {
		if inRates[typ] == 0 {
			t.Errorf("the rate feed publishes no %s", typ)
		}
	}

	a := newAKK(akkBase, func() (bool, time.Time, error) { return true, time.Time{}, nil })
	rows, err := a.cashflow(ctx, "A270722Q24")
	if err != nil {
		t.Fatal(err)
	}
	live, err := readCashflow("A270722Q24", rows)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := readRecorded(t, "A270722Q24")
	if err != nil {
		t.Fatal(err)
	}
	if !same(live, recorded) {
		t.Errorf("ÁKK's cash flow of 2027/Q3:\n%+v\nrecorded\n%+v", live, recorded)
	}
	t.Logf("ÁKK: 2027/Q3 (%s) from %s to %s, %d periods", live.ISIN, live.IssueDate, live.Maturity, len(live.Periods))

	w := checkParWindows(t, list)
	for _, d := range w.differ {
		t.Errorf("par window: %s", d)
	}
	t.Logf("par window: %d MÁP Plusz series checked, in their window: %v; %d differ; not checked, with no recorded "+
		"ÁKK schedule: %v", w.checked, w.in, len(w.differ), w.unchecked)
}

// parWindowCheck is what checkParWindows found: how many series it checked, those in their window, each that
// differs from the rule, and those it could not check.
type parWindowCheck struct {
	checked   int
	in        []string
	differ    []string
	unchecked []string
}

// checkParWindows checks the MÁP Plusz series of list against the par window rule: on its settle date, a series in
// its window has a buy-back price of 100, and one outside it does not. Each series' coupon dates come from ÁKK's cash
// flow recorded in testdata/akk, which does not change, so the check sends no request of its own; a series with none
// recorded is not checked.
func checkParWindows(t *testing.T, list []listed) parWindowCheck {
	t.Helper()
	var c parWindowCheck
	for _, l := range list {
		x := l.series
		if x.Type != MAPPlusz || l.price.Bid == nil {
			continue
		}
		if _, err := os.Stat("testdata/akk/" + x.Code + ".json"); err != nil {
			c.unchecked = append(c.unchecked, x.Name)
			continue
		}
		terms, err := readRecorded(t, x.Code)
		if err != nil {
			t.Fatal(err)
		}
		sc, err := scheduleFrom(x, &terms, nil)
		if err != nil {
			c.unchecked = append(c.unchecked, x.Name+": "+err.Error())
			continue
		}
		settle, err := parseDay(l.price.Date)
		if err != nil {
			t.Fatal(err)
		}
		in := false
		for _, w := range parWindows(sc) {
			in = in || w.holds(settle)
		}
		c.checked++
		if in {
			c.in = append(c.in, x.Name)
		}
		if at100 := l.price.Bid.Equal(hundred); at100 != in {
			c.differ = append(c.differ, fmt.Sprintf("%s (%s) on %s: buy-back price %s, in its window by the rule: %t",
				x.Name, x.Code, l.price.Date, l.price.Bid, in))
		}
	}
	return c
}
