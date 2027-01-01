package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/shopspring/decimal"
)

// Terms is a document of the collection terms, under the series code (the price feed's longName, "A270722Q24"): the
// coupon schedule of a FixMÁP or MÁP Plusz series (MÁPP_T included), as ÁKK's cash flow gives it (akk.go), and only
// as ÁKK gives it: the offering's amounts that differ from ÁKK's are the table offering's, applied when the terms are
// read (amounts), so that a corrected table reaches every series on the next run. The catalog job fetches
// it once per series, and again only while none is stored: ÁKK's schedule is set at issue. A series ÁKK has no cash
// flow for has no document, never one with no periods.
//
// Each period runs from Start, included, to End, not included, as the offerings say ("a kamatperiódus első napját
// beleértve, az utolsó napját nem beleértve"): Start is the issue date or the coupon date before. End is the coupon
// date exactly as ÁKK gives it, not rolled to a business day: the coupon is paid on End rolled forward to the next
// business day, with no interest for the days it moves (the FixMÁP offering's terms), and the code that pays or
// accrues it rolls it. The floating types, PMÁP, BMÁP, EMÁP and PEMÁP, keep their periods
// from MÁK's rate feed (the collection rates).
//
// A document stored earlier may also hold, in a period, the offering's amount as it was then (offeringPaid),
// and "disagrees": both are left unread, and the table decides.
type Terms struct {
	V    int    `json:"v"`
	Code string `json:"code"`
	// Name is the series' name as ÁKK gives it, "2027/Q3" or "N2028/01", the same as MÁK's.
	Name string `json:"name"`
	// Type is the catalogue's type of the series: FixMÁP or MÁP Plusz.
	Type      string `json:"type"`
	ISIN      string `json:"isin"`
	IssueDate string `json:"issueDate"`
	// Maturity is the day ÁKK redeems it, its last coupon's End.
	Maturity string       `json:"maturity"`
	Periods  []TermPeriod `json:"periods"`
}

// TermPeriod is one coupon period of Terms. Rate is its annual rate in % (7 is 7.00 % a year). Paid is ÁKK's
// interestPayed, what the coupon pays per unit of face, to four decimals as the offering computes it (0.0175 is
// 1.75 % of face); for a long or short first period it already counts the period's days. Either is nil when ÁKK gives
// none, never zero. NotPaid is ÁKK's interestNotPayed when it is not zero, which it is in every cash flow seen
// (2026-11-22).
type TermPeriod struct {
	Start   string           `json:"start"`
	End     string           `json:"end"`
	Rate    *decimal.Decimal `json:"rate"`
	Paid    *decimal.Decimal `json:"paid"`
	NotPaid *decimal.Decimal `json:"notPaid,omitempty"`
}

// amounts is what each coupon of t pays per unit of face, by its coupon date (End), as the plugin counts it until the
// owner's statement settles the 13 series: the offering's amount where the table offering states one, else
// ÁKK's. Nil for a coupon neither gives.
func (t Terms) amounts() map[string]*decimal.Decimal {
	out := map[string]*decimal.Decimal{}
	for _, p := range t.Periods {
		out[p.End] = p.Paid
		if o, ok := offering[t.Code][p.End]; ok {
			out[p.End] = new(decimal.RequireFromString(o).Shift(-2))
		}
	}
	return out
}

const colTerms = "terms"

// offering holds the coupons, in % of face, that a series' offering states differently from ÁKK's interestPayed, by
// series code and coupon date, which the plugin pays instead of ÁKK's (Terms.amounts, when the terms are read, so
// that a change here reaches the next run): every difference found between ÁKK's cash flows and the 175 offerings of
// the FixMÁP and MÁP Plusz series in the catalogue, compared on 2026-11-22. All are in old MÁP Plusz N-series, whose
// offering pays 3.50 % a year as 1.75 % for the first half-year and 4.00 % as 2.00 % for the second, then the yearly
// steps. The dates and rates of all 175 agree.
var offering = map[string]map[string]string{
	"N261213": {"2022-12-13": "2.00"},                                             // N2026/50
	"N261227": {"2022-12-27": "2.00"},                                             // N2026/52
	"N270103": {"2022-07-03": "1.75", "2023-01-03": "2.00"},                       // N2027/01
	"N270110": {"2022-07-10": "1.75", "2023-01-10": "2.00"},                       // N2027/02
	"N270502": {"2022-11-02": "1.75", "2023-05-02": "2.00", "2024-05-02": "4.50"}, // N2027/18
	"N270822": {"2023-02-22": "1.75", "2023-08-22": "2.00"},                       // N2027/34
	"N271024": {"2023-10-24": "2.00"},                                             // N2027/43
	"N271227": {"2023-12-27": "2.00"},                                             // N2027/52
	"N280102": {"2023-07-02": "1.75", "2024-01-02": "2.00"},                       // N2028/01
	"N280502": {"2023-11-02": "1.75", "2024-05-02": "2.00"},                       // N2028/18
	"N280821": {"2024-02-21": "1.75"},                                             // N2028/34
	"N290102": {"2024-07-02": "1.75", "2025-01-02": "2.00"},                       // N2029/01
	"N290506": {"2024-11-06": "1.75"},                                             // N2029/19
}

// cashflows is ÁKK, as the job uses it: akk, or a fake in tests.
type cashflows interface {
	cashflow(ctx context.Context, code string) ([]cashflowRow, error)
}

// fromAKK says whether the coupon periods of the type typ come from ÁKK.
func fromAKK(typ string) bool { return typ == FixMAP || typ == MAPPlusz }

// failuresInARow is how many of ÁKK's calls may fail in a row before a run leaves the rest for the next run.
const failuresInARow = 3

// fetchTerms stores the coupon schedule of each FixMÁP and MÁP Plusz series in the catalogue that has none stored,
// one ÁKK call each, in the order of their codes, while the call has time. A series whose call fails, or whose
// answer cannot be read, is noted in c with why and left for the next run, and the others still store; so is one ÁKK
// has no cash flow for. After failuresInARow failed calls in a row, the rest are left for the next run too. done is
// false when it stopped for time, or for ÁKK's limit (c.retryAt).
func fetchTerms(ctx context.Context, a cashflows, s store, c cursor) (next cursor, done bool, err error) {
	var want []Series
	for _, typ := range []string{FixMAP, MAPPlusz} {
		list, err := all[Series](s, colSeries, query{where: []cond{{"type", "eq", typ}}})
		if err != nil {
			return c, false, err
		}
		want = append(want, slices.DeleteFunc(list, func(x Series) bool { return !x.Supported })...)
	}
	slices.SortFunc(want, func(a, b Series) int { return cmp.Compare(a.Code, b.Code) })
	stored, err := all[Terms](s, colTerms, query{})
	if err != nil {
		return c, false, err
	}
	have := map[string]bool{}
	for _, t := range stored {
		have[t.Code] = len(t.Periods) > 0
	}
	c.Scheduled = len(want)
	deadline, timed := ctx.Deadline()
	inARow := 0
	for _, x := range want {
		if have[x.Code] || slices.Contains(c.Empty, x.Code) || c.Failed[x.Code] != "" {
			continue
		}
		if inARow >= failuresInARow {
			c.failed(x.Code, fmt.Sprintf("not asked: ÁKK's last %d calls failed", failuresInARow))
			continue
		}
		if timed && deadline.Sub(now()) < margin {
			return c, false, nil
		}
		rows, err := a.cashflow(ctx, x.Code)
		var l *limitedAKK
		switch {
		case errors.As(err, &l):
			c.retryAt = l.retryAt
			return c, false, nil
		case err != nil && ctx.Err() != nil: // the call ran out of time: not the series' failure
			return c, false, nil
		case err != nil:
			inARow++
			c.failed(x.Code, err.Error())
			continue
		}
		inARow = 0
		t, err := readCashflow(x.Code, rows)
		switch {
		case errors.Is(err, errNoSchedule):
			c.Empty = append(c.Empty, x.Code)
			continue
		case err != nil:
			c.failed(x.Code, "its cash flow cannot be read: "+err.Error())
			continue
		}
		t.Type = x.Type
		if err := s.put(colTerms, t.Code, t); err != nil {
			return c, false, fmt.Errorf("storing %s %s: %w", colTerms, t.Code, err)
		}
		c.Terms++
	}
	return c, true, nil
}

// failed notes in c that the schedule of the series code failed, and why.
func (c *cursor) failed(code, why string) {
	if c.Failed == nil {
		c.Failed = map[string]string{}
	}
	c.Failed[code] = why
}

// termsSummary says what a run's fetchTerms did, as c holds it.
func termsSummary(c cursor) string {
	s := fmt.Sprintf(" Coupon schedules from ÁKK: %d FixMÁP and MÁP Plusz series, %d stored", c.Scheduled, c.Terms)
	if len(c.Empty)+len(c.Failed) == 0 {
		return s + ", none missing."
	}
	s += fmt.Sprintf(", %d missing, asked again next run.", len(c.Empty)+len(c.Failed))
	if len(c.Empty) > 0 {
		s += fmt.Sprintf(" ÁKK has no cash flow for %s.", strings.Join(c.Empty, ", "))
	}
	if len(c.Failed) > 0 {
		codes := slices.Sorted(maps.Keys(c.Failed))
		var why []string
		for _, code := range codes {
			why = append(why, code+": "+c.Failed[code])
		}
		s += fmt.Sprintf(" Failed for %s (%s).", strings.Join(codes, ", "), few(why))
	}
	return s
}
