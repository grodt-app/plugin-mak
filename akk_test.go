package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

// readRecorded reads the cash flow recorded in testdata/akk for code, or the answer for a code ÁKK does not know.
func readRecorded(t *testing.T, code string) (Terms, error) {
	t.Helper()
	path := "testdata/akk/" + code + ".json"
	if code == "unknown" {
		path = "testdata/akk-unknown.json"
	}
	var a struct {
		Data []cashflowRow `json:"data"`
	}
	if err := json.Unmarshal(mustRead(t, path), &a); err != nil {
		t.Fatal(err)
	}
	return readCashflow(code, a.Data)
}

// periods writes the periods of terms one a line: start, end, rate, ÁKK's amount, and the offering's where it
// differs (Terms.amounts).
func periods(terms Terms) string {
	amounts := terms.amounts()
	var lines []string
	for _, p := range terms.Periods {
		l := fmt.Sprintf("%s %s %s %s", p.Start, p.End, p.Rate, p.Paid)
		if offered(p, amounts) {
			l += " offering " + amounts[p.End].String()
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

// offered says whether amounts, the amounts of p's terms, pay p as its offering states, not as ÁKK does.
func offered(p TermPeriod, amounts map[string]*decimal.Decimal) bool {
	a := amounts[p.End]
	return a != nil && (p.Paid == nil || !a.Equal(*p.Paid))
}

// disagreeing is how many periods of terms the offering pays otherwise than ÁKK.
func disagreeing(terms Terms) int {
	amounts, n := terms.amounts(), 0
	for _, p := range terms.Periods {
		if offered(p, amounts) {
			n++
		}
	}
	return n
}

func TestReadCashflowOfTheRecordedSeries(t *testing.T) {
	for _, tc := range []struct {
		code, name, issue, maturity string
		periods                     []string // the first periods, and the last
		count                       int
		disagrees                   bool
	}{
		// 2027/Q3, FixMÁP: a long first period from the issue date to the first coupon, then quarters on the
		// maturity's day of the month; 0.0213 is 7 % for 112 days, Act/Act (7 % ÷ 4 × 112 ÷ 92).
		{"A270722Q24", "2027/Q3", "2024-07-02", "2027-07-22", []string{
			"2024-07-02 2024-10-22 7 0.0213",
			"2024-10-22 2025-01-22 7 0.0175",
			"2027-04-22 2027-07-22 7 0.0175",
		}, 12, false},
		// 2029/Q2, FixMÁP: the same, and its coupon dates as ÁKK gives them, not rolled: 2027-04-25 is a Sunday.
		{"A291025Q26", "2029/Q2", "2026-10-02", "2029-10-25", []string{
			"2026-10-02 2027-01-25 5.5 0.0172",
			"2027-01-25 2027-04-25 5.5 0.0138",
			"2029-07-25 2029-10-25 5.5 0.0138",
		}, 12, false},
		// N2026/48, an old MÁP Plusz: two half-years at 3.50 % and 4.00 %, then yearly steps.
		{"N261129", "N2026/48", "2021-11-29", "2026-11-29", []string{
			"2021-11-29 2022-05-29 3.5 0.0175",
			"2022-05-29 2022-11-29 4 0.02",
			"2025-11-29 2026-11-29 6 0.06",
		}, 6, false},
		// N2027/35: ÁKK sends its last coupon second; sorted. Its first half-year ends on 03-01, as 02-29 does not
		// exist in 2023, and the next starts there.
		{"N270829", "N2027/35", "2022-08-29", "2027-08-29", []string{
			"2022-08-29 2023-03-01 3.5 0.0175",
			"2023-03-01 2023-08-29 4 0.02",
			"2026-08-29 2027-08-29 6 0.06",
		}, 6, false},
		// 2031/M6, a MÁP Plusz sold since 2024: a long first period, 421 days at 5 % (0.0577), then yearly steps.
		{"A311127M26", "2031/M6", "2026-10-02", "2031-11-27", []string{
			"2026-10-02 2027-11-27 5 0.0577",
			"2027-11-27 2028-11-27 5.25 0.0525",
			"2030-11-27 2031-11-27 6 0.06",
		}, 5, false},
		// N2024/01, matured: ÁKK still gives its cash flow.
		{"N240611", "N2024/01", "2019-06-11", "2024-06-11", []string{
			"2019-06-11 2019-12-11 3.5 0.0175",
			"2019-12-11 2020-06-11 4 0.02",
			"2023-06-11 2024-06-11 6 0.06",
		}, 6, false},
		// N2028/01, one of the 13: ÁKK pays its half-years 1.74 % and 2.02 %, the offering 1.75 % and 2.00 %.
		{"N280102", "N2028/01", "2023-01-02", "2028-01-02", []string{
			"2023-01-02 2023-07-02 3.5 0.0174 offering 0.0175",
			"2023-07-02 2024-01-02 4 0.0202 offering 0.02",
			"2024-01-02 2025-01-02 4.5 0.045",
			"2027-01-02 2028-01-02 6 0.06",
		}, 6, true},
	} {
		terms, err := readRecorded(t, tc.code)
		if err != nil {
			t.Errorf("%s: %v", tc.code, err)
			continue
		}
		if terms.Code != tc.code || terms.Name != tc.name || terms.IssueDate != tc.issue || terms.Maturity != tc.maturity ||
			!strings.HasPrefix(terms.ISIN, "HU") || (disagreeing(terms) > 0) != tc.disagrees ||
			len(terms.Periods) != tc.count {
			t.Errorf("%s: %+v", tc.code, terms)
			continue
		}
		ps := terms.Periods
		got := periods(Terms{Code: terms.Code, Periods: append(ps[:len(tc.periods)-1:len(tc.periods)-1], ps[len(ps)-1])})
		if want := strings.Join(tc.periods, "\n"); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", tc.code, got, want)
		}
		for i, p := range ps {
			if i > 0 && p.Start != ps[i-1].End || p.Start >= p.End || p.NotPaid != nil {
				t.Errorf("%s: period %d, %+v", tc.code, i, p)
			}
		}
		if ps[0].Start != terms.IssueDate || ps[len(ps)-1].End != terms.Maturity {
			t.Errorf("%s: from %s to %s", tc.code, ps[0].Start, ps[len(ps)-1].End)
		}
	}

	// N2028/01's amounts as the plugin counts them until the owner's statement says otherwise.
	terms, _ := readRecorded(t, "N280102")
	var amounts []string
	for _, p := range terms.Periods {
		amounts = append(amounts, terms.amounts()[p.End].String())
	}
	if got := strings.Join(amounts, " "); got != "0.0175 0.02 0.045 0.05 0.055 0.06" {
		t.Errorf("N2028/01's amounts: %s", got)
	}

	// A code ÁKK does not know: no schedule, not one of no coupons.
	if terms, err := readRecorded(t, "unknown"); !errors.Is(err, errNoSchedule) || terms.Periods != nil {
		t.Errorf("unknown: %v %+v", err, terms)
	}
}

func TestTheOfferingDisagreesWithAKKInThe13SeriesOnly(t *testing.T) {
	names, _ := filepath.Glob("testdata/akk/*.json")
	var disagree []string
	for _, name := range names {
		code := strings.TrimSuffix(filepath.Base(name), ".json")
		terms, err := readRecorded(t, code)
		if err != nil {
			t.Errorf("%s: %v", code, err)
			continue
		}
		marked := disagreeing(terms)
		if marked != len(offering[code]) {
			t.Errorf("%s: %d periods marked, the table has %d", code, marked, len(offering[code]))
		}
		if marked > 0 {
			disagree = append(disagree, terms.Name)
		}
	}
	if len(names) != 176 {
		t.Errorf("%d recorded cash flows", len(names))
	}
	want := []string{"N2026/50", "N2026/52", "N2027/01", "N2027/02", "N2027/18", "N2027/34", "N2027/43", "N2027/52",
		"N2028/01", "N2028/18", "N2028/34", "N2029/01", "N2029/19"}
	slices.Sort(disagree)
	if !slices.Equal(disagree, want) {
		t.Errorf("disagree: %v", disagree)
	}
}

func TestExactReadsNumbersAsWritten(t *testing.T) {
	for in, want := range map[string]string{
		"7.0":                   "7",
		"0.0175":                "0.0175",
		"-1.0":                  "-1",
		"0":                     "0",
		"1.0E-4":                "0.0001", // as Java writes a small double
		"5.25e+1":               "52.5",
		"0.30000000000000004":   "0.30000000000000004", // through a float, this would be 0.3
		"0.0175000000000000001": "0.0175000000000000001",
	} {
		var l loose
		if err := json.Unmarshal([]byte(in), &l); err != nil {
			t.Fatal(err)
		}
		d, err := exact(l)
		if err != nil || d.String() != want {
			t.Errorf("%s: %v %v, want %s", in, d, err, want)
		}
	}
	for _, in := range []string{`"4,5"`, `"abc"`, `true`, `"01"`, `"1."`, `".5"`, `"NaN"`, `"Infinity"`, `"1 000"`, `{}`} {
		var l loose
		if err := json.Unmarshal([]byte(in), &l); err != nil {
			t.Fatal(err)
		}
		if d, err := exact(l); err == nil || errors.Is(err, errAbsent) {
			t.Errorf("%s: %v %v", in, d, err)
		}
	}
	var l loose
	json.Unmarshal([]byte("null"), &l)
	if _, err := exact(l); !errors.Is(err, errAbsent) {
		t.Errorf("null: %v", err)
	}
}

func TestReadCashflowRefusesWhatItCannotReadInFull(t *testing.T) {
	row := func(date, principal, interest, rate, paid string) string {
		return fmt.Sprintf(`{"date":%q,"principal":%s,"isInterest":%s,"interest":%s,"interestPayed":%s,`+
			`"interestNotPayed":0.0,"maturityDate":"2025-01-02","name":"T","isin":"HU0","longName":"T1","isPrincipal":%v}`,
			date, principal, interest, rate, paid, principal != "null")
	}
	issue := row("2024-01-02", "-1.0", "false", "null", "null")
	mid := row("2024-07-02", "null", "true", "5.0", "0.025")
	last := row("2025-01-02", "1.0", "true", "5.0", "0.025")
	read := func(rows ...string) (Terms, error) {
		var r []cashflowRow
		if err := json.Unmarshal([]byte("["+strings.Join(rows, ",")+"]"), &r); err != nil {
			t.Fatal(err)
		}
		return readCashflow("T1", r)
	}
	if terms, err := read(last, issue, mid); err != nil ||
		periods(terms) != "2024-01-02 2024-07-02 5 0.025\n2024-07-02 2025-01-02 5 0.025" {
		t.Errorf("%v\n%s", err, periods(terms))
	}
	// A coupon whose rate ÁKK does not give yet has none, not zero.
	if terms, err := read(issue, row("2024-07-02", "null", "true", "null", "null"), last); err != nil ||
		terms.Periods[0].Rate != nil || terms.Periods[0].Paid != nil || terms.amounts()["2024-07-02"] != nil {
		t.Errorf("%v %+v", err, terms)
	}
	for why, rows := range map[string][]string{
		"two rows on 2024-07-02":                   {issue, mid, mid, last},
		`the row on 2024-07-02 is of "T2"`:         {issue, strings.Replace(mid, "T1", "T2", 1), last},
		"no issue date":                            {mid, last},
		"no redemption":                            {issue, mid},
		"two issue dates":                          {issue, row("2024-03-01", "-1.0", "false", "null", "null"), last},
		"a coupon on 2025-07-02, outside":          {issue, mid, last, row("2025-07-02", "null", "true", "5", "0.025")},
		`interestPayed: "0,025" is not a number`:   {issue, row("2024-07-02", "null", "true", "5", `"0,025"`), last},
		"isInterest: null, not true or false":      {issue, row("2024-07-02", "null", "null", "5", "0.025"), last},
		"the row on 2024-03-01 moves neither":      {issue, row("2024-03-01", "null", "false", "null", "null"), last},
		`a row's date: "2024/07/02" is not a date`: {issue, row("2024/07/02", "null", "true", "5", "0.025"), last},
		"no coupon":                        {issue, row("2025-01-02", "1.0", "false", "null", "null")},
		`principal: "1,0" is not a number`: {issue, mid, row("2025-01-02", `"1,0"`, "true", "5", "0.025")},
	} {
		if _, err := read(rows...); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", why, err)
		}
	}
}

func TestAKKClient(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		rows   int
		err    string
	}{
		"a cash flow":   {200, string(mustRead(t, "testdata/akk/A270722Q24.json")), 13, ""},
		"unknown code":  {200, string(mustRead(t, "testdata/akk-unknown.json")), 0, ""},
		"unknown query": {200, string(mustRead(t, "testdata/akk-error.json")), 0, `ÁKK answered status "ERROR": An error`},
		"down":          {502, "<html>Bad Gateway</html>", 0, "ÁKK answered 502"},
		"not JSON":      {200, "<html>maintenance</html>", 0, "ÁKK answered with no JSON"},
		"no rows":       {200, `{"meta":{"status":"OK"},"data":null}`, 0, "holds no list of rows"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "longName=A270722Q24&query=getCashflow" || r.Header.Get("User-Agent") != userAgent {
				t.Errorf("%s: asked %s by %q", name, r.URL, r.Header.Get("User-Agent"))
			}
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
		}))
		a := newAKK(srv.URL, func() (bool, time.Time, error) { return true, time.Time{}, nil })
		rows, err := a.cashflow(context.Background(), "A270722Q24")
		srv.Close()
		if len(rows) != tc.rows || (tc.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: %d rows, %v", name, len(rows), err)
		}
	}

	// Its limit, reached: no request.
	retryAt := time.Now().Add(time.Minute)
	a := newAKK("http://127.0.0.1:1", func() (bool, time.Time, error) { return false, retryAt, nil })
	var l *limitedAKK
	if _, err := a.cashflow(context.Background(), "A270722Q24"); !errors.As(err, &l) || !l.retryAt.Equal(retryAt) {
		t.Errorf("limited: %v", err)
	}
}
