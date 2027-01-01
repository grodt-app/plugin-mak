package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// The client of ÁKK's public data API (ÁKK is Hungary's government debt management agency), for one query: a series'
// cash flow, the source of the coupon periods of FixMÁP and MÁP Plusz. MÁK's rate feed has real per-period records only for PMÁP, BMÁP, EMÁP and PEMÁP; for FixMÁP it has
// the sale window, for MÁP Plusz a range of rates, and for the old N-series nothing.
//
//	GET https://www.akk.hu/api/data/xpose3-dwh/data?query=getCashflow&longName=A270722Q24
//
// It needs no token. The answer is {"meta": {"status": "OK", ...}, "fields": [...], "data": [rows]}, one row per day
// that moves money for one unit of face (1 Ft): the issue (principal -1), each coupon (isInterest, interest the
// period's annual rate in %, interestPayed what it pays per unit, to four decimals), and the redemption (principal 1,
// on the day of the last coupon). Its dates are the coupon dates as the offering sets them, not rolled to a business
// day. The rows are not always in date order (N2027/35's last coupon comes second). A code ÁKK does not know answers
// "OK" with no rows; a query it does not know answers 200 with status "ERROR".

const akkBase = "https://www.akk.hu/api/data/xpose3-dwh/data"

// akk is the client, for one job call.
type akk struct {
	base   string
	client *http.Client
	take   take
}

func newAKK(base string, t take) *akk {
	return &akk{base: base, client: &http.Client{Timeout: 30 * time.Second}, take: t}
}

// cashflowRow is one row of a cash flow, as sent. Every number is read from its JSON text (loose), never through a
// float.
type cashflowRow struct {
	Date             loose `json:"date"`
	LongName         loose `json:"longName"`
	Name             loose `json:"name"`
	ISIN             loose `json:"isin"`
	MaturityDate     loose `json:"maturityDate"`
	Principal        loose `json:"principal"`
	IsPrincipal      loose `json:"isPrincipal"`
	IsInterest       loose `json:"isInterest"`
	Interest         loose `json:"interest"`
	InterestPayed    loose `json:"interestPayed"`
	InterestNotPayed loose `json:"interestNotPayed"`
}

// cashflow fetches the cash flow of the series code (the price feed's longName), after taking a limit token: its rows
// as sent, none when ÁKK does not know the code. A status other than 200, or an answer whose meta.status is not OK or
// that holds no list of rows, is an error that says so.
func (a *akk) cashflow(ctx context.Context, code string) ([]cashflowRow, error) {
	ok, retryAt, err := a.take()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &limitedAKK{retryAt}
	}
	q := url.Values{"query": {"getCashflow"}, "longName": {code}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	res, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ÁKK: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("ÁKK: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ÁKK answered %d", res.StatusCode)
	}
	var answer struct {
		Meta struct {
			Status  string  `json:"status"`
			Message *string `json:"message"`
		} `json:"meta"`
		Data *[]cashflowRow `json:"data"`
	}
	if err := json.Unmarshal(b, &answer); err != nil {
		return nil, fmt.Errorf("ÁKK answered with no JSON: %.80q", b)
	}
	if answer.Meta.Status != "OK" {
		msg := ""
		if answer.Meta.Message != nil {
			msg = ": " + *answer.Meta.Message
		}
		return nil, fmt.Errorf("ÁKK answered status %q%s", answer.Meta.Status, msg)
	}
	if answer.Data == nil {
		return nil, errors.New("ÁKK's answer holds no list of rows")
	}
	return *answer.Data, nil
}

// limitedAKK is the provider akk's request limit, reached: the job continues once it allows one again, at retryAt.
type limitedAKK struct{ retryAt time.Time }

func (l *limitedAKK) Error() string { return "ÁKK's request limit is reached" }

// errNoSchedule is a cash flow with no rows: ÁKK does not know the series. It is no schedule, never a schedule of
// zero coupons.
var errNoSchedule = errors.New("ÁKK has no cash flow for it")

// jsonNumber is a JSON number as written: ÁKK sends its doubles as 7.0 or 0.0175, and could send 1.0E-4.
var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// exact reads a number of ÁKK's from its JSON text, exactly: decimal parses the digits and the exponent as written,
// with no float between. Null is errAbsent; anything that is not a JSON number is an error.
func exact(l loose) (decimal.Decimal, error) {
	s := strings.TrimSpace(l.text)
	if !l.set || s == "" {
		return decimal.Decimal{}, errAbsent
	}
	if !jsonNumber.MatchString(s) {
		return decimal.Decimal{}, fmt.Errorf("%q is not a number", l.text)
	}
	return decimal.NewFromString(s)
}

// flag reads true or false. Anything else, null included, is an error.
func flag(l loose) (bool, error) {
	switch {
	case !l.set:
		return false, errors.New("null, not true or false")
	case l.text == "true":
		return true, nil
	case l.text == "false":
		return false, nil
	}
	return false, fmt.Errorf("%q is not true or false", l.text)
}

// readCashflow reads the cash flow rows of the series code into its schedule, sorted by date: one period per coupon,
// from the issue date or the coupon before it (included) to its own coupon date (not included), each date as ÁKK
// gives it, unadjusted. No rows is errNoSchedule. Anything it cannot read in full is an error that names it, and no
// schedule: a row's date, a number, a flag; a row of another series; two rows on one day; no issue or no redemption,
// or more than one; a coupon on or before the issue date or after the redemption. A coupon whose rate or amount is
// null has none (nil), not zero.
func readCashflow(code string, rows []cashflowRow) (Terms, error) {
	if len(rows) == 0 {
		return Terms{}, errNoSchedule
	}
	type coupon struct {
		date                string
		rate, paid, notPaid *decimal.Decimal
	}
	t := Terms{V: 1, Code: code}
	var coupons []coupon
	seen := map[string]bool{}
	for _, r := range rows {
		day, err := date(r.Date)
		if err != nil {
			return Terms{}, fmt.Errorf("a row's date: %w", err)
		}
		if seen[day] {
			return Terms{}, fmt.Errorf("two rows on %s", day)
		}
		seen[day] = true
		if ln := text(r.LongName); ln != code {
			return Terms{}, fmt.Errorf("the row on %s is of %q", day, ln)
		}
		t.Name = cmp.Or(t.Name, text(r.Name))
		t.ISIN = cmp.Or(t.ISIN, text(r.ISIN))
		interest, err := flag(r.IsInterest)
		if err != nil {
			return Terms{}, fmt.Errorf("the row on %s, isInterest: %w", day, err)
		}
		principal, err := exact(r.Principal)
		moves := err == nil && !principal.IsZero() // moves principal
		switch {
		case errors.Is(err, errAbsent):
		case err != nil:
			return Terms{}, fmt.Errorf("the row on %s, principal: %w", day, err)
		case principal.IsNegative():
			if t.IssueDate != "" {
				return Terms{}, fmt.Errorf("two issue dates, %s and %s", t.IssueDate, day)
			}
			t.IssueDate = day
		case principal.IsPositive():
			if t.Maturity != "" {
				return Terms{}, fmt.Errorf("two redemptions, %s and %s", t.Maturity, day)
			}
			t.Maturity = day
		}
		if !interest {
			if !moves {
				return Terms{}, fmt.Errorf("the row on %s moves neither interest nor principal", day)
			}
			continue
		}
		c := coupon{date: day}
		for _, f := range []struct {
			name string
			l    loose
			to   **decimal.Decimal
		}{{"interest", r.Interest, &c.rate}, {"interestPayed", r.InterestPayed, &c.paid},
			{"interestNotPayed", r.InterestNotPayed, &c.notPaid}} {
			d, err := exact(f.l)
			switch {
			case errors.Is(err, errAbsent):
			case err != nil:
				return Terms{}, fmt.Errorf("the coupon on %s, %s: %w", day, f.name, err)
			default:
				*f.to = &d
			}
		}
		coupons = append(coupons, c)
	}
	switch {
	case t.IssueDate == "":
		return Terms{}, errors.New("no issue date (a row with principal -1)")
	case t.Maturity == "":
		return Terms{}, errors.New("no redemption (a row with principal 1)")
	}
	slices.SortFunc(coupons, func(a, b coupon) int { return cmp.Compare(a.date, b.date) })
	start := t.IssueDate
	for _, c := range coupons {
		if c.date <= t.IssueDate || c.date > t.Maturity {
			return Terms{}, fmt.Errorf("a coupon on %s, outside the issue date %s and the redemption %s", c.date,
				t.IssueDate, t.Maturity)
		}
		p := TermPeriod{Start: start, End: c.date, Rate: c.rate, Paid: c.paid}
		if c.notPaid != nil && !c.notPaid.IsZero() {
			p.NotPaid = c.notPaid
		}
		t.Periods = append(t.Periods, p)
		start = c.date
	}
	if len(t.Periods) == 0 {
		return Terms{}, errors.New("no coupon")
	}
	return t, nil
}
