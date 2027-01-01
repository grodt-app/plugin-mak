package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/grodt-app/grodt/sdk"
)

// The catalog job (a system job, daily and on "Run now"): it fetches both feeds and stores what they say in the
// shared collections, so that every user's catalogue, quotes and values read the same data.
//
//   - It fetches everything before it stores anything. A fetch that fails fails the run with its reason, and leaves
//     what is stored as it was: yesterday's catalogue stays. So does a feed that lists no series or no rates.
//   - It never deletes: a series, a price or a rate period that the feeds leave out keeps its document, and a field a
//     feed leaves out keeps its stored value. A field the feed gives replaces it: a
//     corrected rate replaces the old one.
//   - A rate period that has ended is final: the feed can no longer change its end or its rate (in December
//     2026 MÁK started publishing each series' first period merged with the next, with the next one's rate). A record
//     merged with the period after it gives that next period back (nextOfMerged); the feed's own record of a period
//     wins over a recovered one.
//   - The plugin also carries the rate periods of PMÁP, BMÁP, EMÁP and PEMÁP that had ended by 2026-11-22, and
//     2036/I1's first period, still running then, as the rate feed published them (`baseline-rates.json`), and stores
//     each one it has not stored yet, so that a new install knows the first periods MÁK's feed no longer gives.
//     A first period that ends after that date is as MÁK publishes it, unless it is merged: its next
//     period is recovered and it is kept as stored.
//   - It writes only documents that change, so a repeated run writes nothing, and says so.
//   - It writes the rates first, then the prices, then the series, whose newest settle date makes them the catalogue.
//     When its call runs out of time, it stops and continues in the next call, which fetches again and writes what
//     is still missing.
//   - Then it fetches from ÁKK the coupon schedule of each FixMÁP and MÁP Plusz series that has none stored
//     (terms.go), while the call has time and ÁKK's limit allows; the calls after the catalogue is stored fetch only
//     these. A series whose schedule fails is named in the summary and asked again next run; the catalogue stays
//     stored.
//   - Last, it checks its own accrual against MÁK's accrued interest of the settle date, for every supported series
//     listed then, and its summary says how many agree and names each that differs (checkAccrual).

// cursor is what a run carries from one call to the next: what its earlier calls stored.
type cursor struct {
	Calls     int `json:"calls"`
	Series    int `json:"series"`
	Prices    int `json:"prices"`
	Rates     int `json:"rates"`
	Corrected int `json:"corrected"`
	// Stored is true once both feeds are stored, and Summary says what that stored. The calls after it fetch only
	// coupon schedules from ÁKK.
	Stored  bool   `json:"stored"`
	Summary string `json:"summary"`
	// Scheduled is how many series take their schedule from ÁKK, Terms how many schedules the run stored, Empty the
	// codes ÁKK has no cash flow for, and Failed why each other series' schedule failed, by code. Each is asked
	// again next run, not in this one.
	Scheduled int               `json:"scheduled"`
	Terms     int               `json:"terms"`
	Empty     []string          `json:"empty"`
	Failed    map[string]string `json:"failed"`
	// retryAt is when ÁKK's limit allows a call again, when the call stopped for it. Not carried to the next call.
	retryAt time.Time
}

// fetcher is the feeds, as the job uses them: feed, or a fake in tests.
type fetcher interface {
	allPrices(ctx context.Context) ([]priceSheet, error)
	rates(ctx context.Context) ([]rateRecord, error)
}

// margin is how much of a call's time is left when the job stops writing and continues in the next call.
const margin = 15 * time.Second

// now is the time, replaced in tests.
var now = time.Now

//go:embed baseline-rates.json
var baselineRates []byte

// parseBaseline reads baseline-rates.json once: the rate feed's records of every PMÁP, BMÁP, EMÁP and PEMÁP period
// that had ended by 2026-11-22, and of 2036/I1's first period, still running then, as it published them. A file that
// cannot be read is a programming error.
var parseBaseline = sync.OnceValue(func() []RatePeriod {
	var records []rateRecord
	if err := json.Unmarshal(baselineRates, &records); err != nil {
		panic("baseline-rates.json cannot be read: " + err.Error())
	}
	var n notes
	return readRates(records, &n)
})

// baseline is those recorded periods, so that a fresh install stores the periods MÁK's feed no longer gives.
func baseline() []RatePeriod { return parseBaseline() }

// catalog runs one call of the job: c is the run's cursor so far. done is false when it stopped for time or for
// ÁKK's limit, with the cursor to continue from; else summary says what the run did.
func catalog(ctx context.Context, f fetcher, a cashflows, s store, c cursor) (next cursor, done bool, summary string,
	err error) {
	c.Calls++
	if !c.Stored {
		if c, done, err = storeFeeds(ctx, f, s, c); err != nil || !done {
			return c, false, "", err
		}
	}
	if c, done, err = fetchTerms(ctx, a, s, c); err != nil || !done {
		return c, false, "", err
	}
	check, err := checkAccrual(s)
	if err != nil {
		return c, false, "", err
	}
	return c, true, c.Summary + termsSummary(c) + check, nil
}

// checkAccrual is the daily check of the plugin's own accrual against MÁK's: for every supported
// series the catalogue lists, with MÁK's price on its settle date, the accrual the plugin computes for that day
// (scheduleFrom, as scheduleOf reads it, and accrue), rounded to MÁK's accruedDecimals, against the price feed's
// accruedInterest of the day. Its summary says how many agree, and names each that differs, with both figures, and
// each it cannot check, with why: the first five of each, and how many more. It reads only what is stored, every
// rate period and schedule once; an error is the store's.
func checkAccrual(s store) (string, error) {
	list, err := all[Series](s, colSeries, query{})
	if err != nil {
		return "", err
	}
	settle := ""
	for _, x := range list {
		settle = max(settle, x.Seen)
	}
	d, err := parseDay(settle)
	if err != nil {
		return " Accrual check: no settle date is stored.", nil
	}
	slices.SortFunc(list, func(a, b Series) int { return strings.Compare(a.Name, b.Name) })
	// Every rate period and schedule, read once for all the series, not once for each.
	rates, err := all[RatePeriod](s, colRates, query{})
	if err != nil {
		return "", err
	}
	byName := map[string][]RatePeriod{}
	for _, r := range rates {
		byName[r.Name] = append(byName[r.Name], r)
	}
	stored, err := all[Terms](s, colTerms, query{})
	if err != nil {
		return "", err
	}
	terms := map[string]*Terms{}
	for i, t := range stored {
		terms[t.Code] = &stored[i]
	}
	checked, agree := 0, 0
	var differ, unchecked []string
	for _, x := range list {
		if !x.Supported || x.Seen != settle || x.Price.Date != settle {
			continue
		}
		checked++
		if x.Price.Accrued == nil {
			unchecked = append(unchecked, x.Name+" (MÁK published no accrued interest)")
			continue
		}
		sc, err := scheduleFrom(x, terms[x.Code], byName[x.Name])
		if err != nil {
			unchecked = append(unchecked, x.Name+" ("+err.Error()+")")
			continue
		}
		a, err := sc.accrue(d)
		if err != nil {
			unchecked = append(unchecked, x.Name+" ("+err.Error()+")")
			continue
		}
		mine, theirs := a.Accrued.Round(accruedDecimals), *x.Price.Accrued
		if !mine.Equal(theirs) {
			differ = append(differ, fmt.Sprintf("%s (computed %s %%, MÁK's %s %%)", x.Name,
				mine.StringFixed(accruedDecimals), theirs.StringFixed(accruedDecimals)))
			continue
		}
		agree++
	}
	if checked == 0 {
		return " Accrual check: no supported series has MÁK's price on the settle date.", nil
	}
	out := fmt.Sprintf(" Accrual check on %s: %d of %d supported series agree with MÁK's accrued interest", settle,
		agree, checked)
	if len(differ) > 0 {
		out += fmt.Sprintf("; %d differ: %s", len(differ), upTo(differ, 5))
	}
	if len(unchecked) > 0 {
		out += fmt.Sprintf("; %d could not be checked: %s", len(unchecked), upTo(unchecked, 5))
	}
	return out + ".", nil
}

// storeFeeds fetches both feeds and stores what changed, while the call has time. done is false when it stopped for
// time; else c is Stored, with its Summary.
func storeFeeds(ctx context.Context, f fetcher, s store, c cursor) (next cursor, done bool, err error) {
	sheets, err := f.allPrices(ctx)
	if err != nil {
		return c, false, err
	}
	records, err := f.rates(ctx)
	if err != nil {
		return c, false, err
	}
	var n notes
	list := readPrices(sheets, &n)
	periods := readRates(records, &n)
	if len(list) == 0 {
		return c, false, errors.New("the price feed listed no series that could be read; nothing was stored")
	}
	if len(periods) == 0 {
		return c, false, errors.New("the rate feed published no rates that could be read; nothing was stored")
	}

	// The rates, merged into those stored.
	storedRates, err := all[RatePeriod](s, colRates, query{})
	if err != nil {
		return c, false, err
	}
	rates := map[string]RatePeriod{}
	for _, r := range storedRates {
		rates[r.key()] = r
	}
	var writes []write
	// The baseline's periods the store does not have yet: a fresh install learns the periods the merged feed no
	// longer gives. One already stored is skipped, never merged or rewritten.
	for _, r := range baseline() {
		if _, ok := rates[r.key()]; ok {
			continue
		}
		rates[r.key()] = r
		writes = append(writes, write{colRates, r.key(), r})
	}
	corrected := 0
	day := now().UTC().Format(time.DateOnly)
	// The keys the feed publishes itself, worked out before the loop so that a record of its own wins over a period
	// recovered from a merged record, whatever order the feed lists them in.
	published := map[string]bool{}
	for _, r := range periods {
		published[r.key()] = true
	}
	for _, r := range periods {
		old, ok := rates[r.key()]
		skip := false
		for ok {
			next, isNext := nextOfMerged(old, r)
			if !isNext {
				break
			}
			if published[next.key()] {
				skip = true
				break
			}
			r = next
			old, ok = rates[r.key()]
		}
		if skip {
			continue
		}
		merged := r
		if ok {
			if old.To != nil && *old.To < day {
				merged = old // a period that has ended is final: the feed can no longer change it
			} else {
				merged = mergeRate(old, r)
				if old.RateText != "" && r.RateText != "" && !sameRate(old, merged) {
					corrected++
				}
			}
		}
		if !ok || !same(old, merged) {
			writes = append(writes, write{colRates, merged.key(), merged})
		}
		rates[r.key()] = merged
	}
	byName := map[string][]RatePeriod{}
	for _, r := range rates {
		byName[r.Name] = append(byName[r.Name], r)
	}

	// The prices, merged into those stored for the same settle date.
	dates := map[string]map[string]Price{}
	for _, l := range list {
		if dates[l.price.Date] != nil {
			continue
		}
		stored, err := all[Price](s, colPrices, query{where: []cond{{"date", "eq", l.price.Date}}})
		if err != nil {
			return c, false, err
		}
		dates[l.price.Date] = map[string]Price{}
		for _, p := range stored {
			dates[l.price.Date][p.Code] = p
		}
	}
	prices := map[string]Price{}
	for _, l := range list {
		old, ok := dates[l.price.Date][l.price.Code]
		merged := l.price
		if ok {
			merged = mergePrice(old, l.price)
		}
		if !ok || !same(old, merged) {
			writes = append(writes, write{colPrices, merged.key(), merged})
		}
		dates[l.price.Date][l.price.Code] = merged
		prices[merged.key()] = merged
	}

	// The series, merged into those stored.
	storedSeries, err := all[Series](s, colSeries, query{})
	if err != nil {
		return c, false, err
	}
	series := map[string]Series{}
	for _, x := range storedSeries {
		series[x.Code] = x
	}
	settles := map[string]int{}
	for _, l := range list {
		old, ok := series[l.series.Code]
		merged := l.series
		if ok {
			merged = mergeSeries(old, l.series)
		}
		if merged.Seen == l.series.Seen { // not when the feed went back to an older snapshot than the stored one
			merged.Price = prices[l.price.key()]
		}
		merged.CurrentRate = currentRate(merged, byName[merged.Name])
		if !ok || !same(old, merged) {
			writes = append(writes, write{colSeries, merged.Code, merged})
		}
		series[merged.Code] = merged
		settles[l.series.Seen]++
	}

	// The writes, in order, while there is time.
	if c.Calls == 1 {
		c.Corrected = corrected // what a later call finds corrected, the first call has written already
	}
	deadline, timed := ctx.Deadline()
	for _, w := range writes {
		if timed && deadline.Sub(now()) < margin {
			return c, false, nil
		}
		if err := s.put(w.collection, w.key, w.doc); err != nil {
			return c, false, fmt.Errorf("storing %s %s: %w", w.collection, w.key, err)
		}
		switch w.collection {
		case colSeries:
			c.Series++
		case colPrices:
			c.Prices++
		case colRates:
			c.Rates++
		}
	}
	c.Stored, c.Summary = true, summarize(c, len(list), len(periods), settles, n)
	return c, true, nil
}

// write is a document to put.
type write struct {
	collection, key string
	doc             any
}

// summarize is the summary of a run that stored c, from a snapshot of listed series and published rate periods
// whose settle dates are settles, with the notes n.
func summarize(c cursor, listed, published int, settles map[string]int, n notes) string {
	var dates []string
	for _, d := range slices.Sorted(maps.Keys(settles)) {
		dates = append(dates, d)
	}
	s := fmt.Sprintf("Settle date %s: %d series listed, %d stored; %d prices, %d stored; %d rate periods published, "+
		"%d stored, %d with a corrected rate.", strings.Join(dates, " and "), listed, c.Series, listed, c.Prices,
		published, c.Rates, c.Corrected)
	if len(n.skipped) > 0 {
		s += fmt.Sprintf(" Left out %d records: %s.", len(n.skipped), few(n.skipped))
	}
	if len(n.unreadable) > 0 {
		s += fmt.Sprintf(" Could not read %d fields, kept as stored: %s.", len(n.unreadable), few(n.unreadable))
	}
	return s
}

// few is the first three of list, joined, and how many more.
func few(list []string) string { return upTo(list, 3) }

// upTo is the first n of list, joined, and how many more.
func upTo(list []string, n int) string {
	if len(list) <= n {
		return strings.Join(list, "; ")
	}
	return fmt.Sprintf("%s; and %d more", strings.Join(list[:n], "; "), len(list)-n)
}

// nextOfMerged recovers the period MÁK merged into r: from December 2026 MÁK publishes a series' first coupon period
// as one record under the first period's validFrom, with the next period's validTo and rate, and drops the next
// period's own record. When old is the stored period under r's key and r ends whole coupon periods later, next is r
// from the day after old's end. A whole coupon period is asked for because an end corrected by some days is a
// correction, handled as any other change of the feed. FixMÁP and MÁP Plusz records are sale windows, whose end may
// move, and never match.
func nextOfMerged(old, r RatePeriod) (next RatePeriod, ok bool) {
	if !r.Supported || fromAKK(r.Type) || old.To == nil || r.To == nil {
		return RatePeriod{}, false
	}
	oldTo, err := parseDay(*old.To)
	if err != nil {
		return RatePeriod{}, false
	}
	rTo, err := parseDay(*r.To)
	if err != nil {
		return RatePeriod{}, false
	}
	if !rTo.After(oldTo) {
		return RatePeriod{}, false
	}
	from := oldTo.AddDate(0, 0, 1)
	if regularMonths(from, rTo.AddDate(0, 0, 1)) == 0 {
		return RatePeriod{}, false
	}
	r.From = from.Format(time.DateOnly)
	return r, true
}

// mergeSeries is the stored series old as the newer listing n says. The newer settle date wins: a listing from an
// older snapshot than the stored one changes nothing but a coupon it gives that is still unknown. A coupon the listing
// leaves out keeps the stored one.
func mergeSeries(old, n Series) Series {
	if n.Seen < old.Seen {
		if old.Coupon == nil {
			old.Coupon = n.Coupon
		}
		return old
	}
	if n.Coupon == nil {
		n.Coupon = old.Coupon
	}
	return n
}

// mergePrice is the stored price old as the same settle date's snapshot n says: each field n gives replaces old's,
// and each it leaves out keeps old's.
func mergePrice(old, n Price) Price {
	if n.Bid == nil {
		n.Bid = old.Bid
	}
	if n.Ask == nil {
		n.Ask = old.Ask
	}
	if n.Accrued == nil {
		n.Accrued = old.Accrued
	}
	if n.Coupon == nil {
		n.Coupon = old.Coupon
	}
	return n
}

// mergeRate is the stored rate period old as the feed now publishes it, n: each field n gives replaces old's, and each
// it leaves out keeps old's. A rate is one field: one number, or a range.
func mergeRate(old, n RatePeriod) RatePeriod {
	if n.To == nil {
		n.To = old.To
	}
	if n.RateText == "" || (n.Rate == nil && n.Low == nil) {
		n.Rate, n.Low, n.High, n.RateText = old.Rate, old.Low, old.High, old.RateText
	}
	if n.Maturity == nil {
		n.Maturity = old.Maturity
	}
	if n.Tenor == nil {
		n.Tenor = old.Tenor
	}
	if n.UnderIssue == nil {
		n.UnderIssue = old.UnderIssue
	}
	return n
}

// sameRate says whether a and b have the same rate.
func sameRate(a, b RatePeriod) bool {
	return same(a.Rate, b.Rate) && same(a.Low, b.Low) && same(a.High, b.High)
}

// currentRate is the rate of x on its settle date, for the catalogue to show: from the rate feed's record of its name
// that holds the date, for PMÁP, BMÁP, EMÁP and PEMÁP; else from the price feed's coupon, for FixMÁP and MÁP Plusz (the
// rate feed has only their sale window); nil for DKJ, which pays none. A type not supported takes the coupon, else
// the record. Nil when neither is known.
func currentRate(x Series, periods []RatePeriod) *CurrentRate {
	coupon := func() *CurrentRate {
		if x.Coupon == nil {
			return nil
		}
		return &CurrentRate{Source: "coupon", Rate: x.Coupon}
	}
	record := func() *CurrentRate {
		var hold *RatePeriod
		for i, p := range periods {
			if p.From <= x.Seen && (p.To == nil || x.Seen <= *p.To) && (hold == nil || p.From > hold.From) {
				hold = &periods[i]
			}
		}
		if hold == nil {
			return nil
		}
		return &CurrentRate{Source: "rates", Rate: hold.Rate, Low: hold.Low, High: hold.High, From: &hold.From,
			To: hold.To, Pending: hold.Rate == nil && hold.Low == nil}
	}
	switch {
	case x.Type == DKJ:
		return nil
	case x.Type == FixMAP || x.Type == MAPPlusz:
		return coupon()
	case x.Supported:
		return record()
	}
	if r := coupon(); r != nil {
		return r
	}
	return record()
}

// catalogJob is the job's handler.
func catalogJob(c *sdk.Call, raw, _ json.RawMessage) (sdk.JobResult, error) {
	var cur cursor
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &cur); err != nil {
			return sdk.JobResult{}, err
		}
	}
	f := newFeed(feedBase, c.Limit("allampapir").Take)
	a := newAKK(akkBase, c.Limit("akk").Take)
	next, done, summary, err := catalog(c, f, a, callStore{c}, cur)
	var l *limited
	switch {
	case errors.As(err, &l):
		return sdk.NotReady(l.retryAt, l.Error()), nil
	case err != nil:
		return sdk.JobResult{}, err
	case !done:
		return sdk.Continue(next, max(0, time.Until(next.retryAt))), nil
	}
	return sdk.Done(summary), nil
}
