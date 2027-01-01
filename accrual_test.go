package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

// TestAccrualAgreesWithMAKsAccruedInterest is the check of the conventions table (conventions.go) against MÁK's own
// figures: for every supported series of the recorded price feed, the accrual computed from its stored periods on the
// snapshot's settle date, rounded to the feed's 4 decimals, must be the feed's accruedInterest.
func TestAccrualAgreesWithMAKsAccruedInterest(t *testing.T) {
	m := stored(t)
	list, err := all[Series](m, colSeries, query{})
	if err != nil {
		t.Fatal(err)
	}
	checked := map[string]int{}
	var exCoupon, pending []string
	for _, x := range list {
		if !x.Supported {
			continue
		}
		if x.Price.Accrued == nil {
			t.Errorf("%s %s: the feed gives no accrued interest", x.Type, x.Name)
			continue
		}
		sc, err := scheduleOf(m, x)
		if err != nil {
			t.Errorf("%s %s: %v", x.Type, x.Name, err)
			continue
		}
		a, err := sc.accrue(mustDay(t, x.Price.Date))
		if err != nil {
			t.Errorf("%s %s: %v", x.Type, x.Name, err)
			continue
		}
		got := a.Accrued.Round(accruedDecimals)
		if !got.Equal(*x.Price.Accrued) {
			t.Errorf("%s %s (%s) on %s: accrued %s %%, MÁK's %s %% (%s)", x.Type, x.Name, x.Code, x.Price.Date,
				got.StringFixed(accruedDecimals), x.Price.Accrued.StringFixed(accruedDecimals), describe(a))
		}
		checked[x.Type]++
		if a.ExCoupon {
			exCoupon = append(exCoupon, x.Name)
		}
		if a.Pending {
			pending = append(pending, x.Name)
		}
	}
	for _, typ := range types {
		t.Logf("%s: %d series checked", typ, checked[typ])
		if checked[typ] == 0 {
			t.Errorf("no %s series checked", typ)
		}
	}
	slices.Sort(exCoupon)
	// After the record date of a coupon paid on 2026-11-24, MÁK's accrued interest is 0.
	if got := strings.Join(exCoupon, ", "); got != "2028/Q13, 2028/R" {
		t.Errorf("ex-coupon on 2026-11-23: %s", got)
	}
	// Its last period ended on 2026-11-22, and the next one is not announced in the recording.
	if got := strings.Join(pending, ", "); got != "2028/U_EUR" {
		t.Errorf("rate pending on 2026-11-23: %s", got)
	}
}

func describe(a accrual) string {
	if a.Period == nil {
		return "no period"
	}
	return fmt.Sprintf("period %s to %s at %v %%, %d months, pending %v, ex-coupon %v", a.Period.start.Format(time.DateOnly),
		a.Period.end.Format(time.DateOnly), a.Period.rate, a.Period.months, a.Pending, a.ExCoupon)
}

func mustDay(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := parseDay(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func pct(s string) *decimal.Decimal { return new(decimal.RequireFromString(s)) }

// TestAccrualByTheTerms checks the day counts on the cases the terms define, against figures worked by hand.
func TestAccrualByTheTerms(t *testing.T) {
	type p struct {
		start, end, rate string // rate "" is not announced
	}
	for _, tt := range []struct {
		name, typ, issue, maturity string
		periods                    []p
		whole                      bool
		on, want                   string // want "pending", "ex-coupon" or an accrual in %, to 10 decimals
	}{
		{"a regular FixMÁP quarter: 7 % ÷ 4 × 31 ÷ 92", FixMAP, "2024-01-09", "2027-01-22",
			[]p{{"2026-07-22", "2026-10-22", "7"}, {"2026-10-22", "2027-01-22", "7"}}, true,
			"2026-11-22", "0.5896739130"},
		{"its first day accrues nothing", FixMAP, "2024-01-09", "2027-01-22",
			[]p{{"2026-07-22", "2026-10-22", "7"}, {"2026-10-22", "2027-01-22", "7"}}, true,
			"2026-10-22", "0"},
		{"a long first FixMÁP period: 5.5 % ÷ 4 × (23 ÷ 92 + 29 ÷ 92)", FixMAP, "2026-10-02", "2029-10-25",
			[]p{{"2026-10-02", "2027-01-25", "5.5"}, {"2027-01-25", "2027-04-25", "5.5"}}, true,
			"2026-11-23", "0.7771739130"},
		{"a long first period before its notional coupon date: 5.5 % ÷ 4 × 10 ÷ 92", FixMAP, "2026-10-02", "2029-10-25",
			[]p{{"2026-10-02", "2027-01-25", "5.5"}, {"2027-01-25", "2027-04-25", "5.5"}}, true,
			"2026-10-12", "0.1494565217"},
		{"a short first PMÁP period, yearly: 4.5 % × 126 ÷ 365", PMAP, "2026-07-20", "2036-02-21",
			[]p{{"2026-07-17", "2027-02-21", "4.5"}}, false,
			"2026-11-23", "1.5534246575"},
		{"a PMÁP year with 29 February: 5 % × 60 ÷ 366", PMAP, "2022-01-21", "2029-01-21",
			[]p{{"2027-12-31", "2028-12-31", "5"}}, false,
			"2028-02-29", "0.8196721311"},
		{"a PEMÁP half-year: 3.05 % ÷ 2 × 180 ÷ 184", PEMAP, "2021-06-08", "2026-11-27",
			[]p{{"2025-11-27", "2026-05-27", "3"}, {"2026-05-27", "2026-11-27", "3.05"}}, false,
			"2026-11-23", "1.4918478261"},
		{"BMÁP, Act/360: 6.80 % × 89 ÷ 360", BMAP, "2023-11-09", "2027-05-26",
			[]p{{"2026-08-26", "2026-11-26", "6.80"}}, false,
			"2026-11-23", "1.6811111111"},
		{"EMÁP, Act/360 from the issue in the first period: 2.027 % × 10 ÷ 360", EMAP, "2026-01-27", "2029-10-25",
			[]p{{"2026-01-26", "2026-04-25", "2.027"}}, false,
			"2026-02-06", "0.0563055556"},
		{"after the record date, E-2: paid on Tuesday 2026-11-24, record date Friday 2026-11-20", FixMAP, "2025-02-24",
			"2028-02-24", []p{{"2026-08-24", "2026-11-24", "6.5"}}, true,
			"2026-11-23", "ex-coupon"},
		{"on the record date itself, still accruing: paid on Wednesday 2026-11-25", BMAP, "2024-11-15", "2028-05-25",
			[]p{{"2026-08-25", "2026-11-25", "6.82"}}, false,
			"2026-11-23", "1.7050000000"},
		{"a coupon date on a Sunday is paid on Monday 2026-11-30, record date Thursday 2026-11-26", MAPPlusz,
			"2021-11-29", "2027-11-29", []p{{"2025-11-29", "2026-11-29", "6"}, {"2026-11-29", "2027-11-29", "6"}}, true,
			"2026-11-27", "ex-coupon"},
		{"the next period accrues from the unrolled coupon date", MAPPlusz,
			"2021-11-29", "2027-11-29", []p{{"2025-11-29", "2026-11-29", "6"}, {"2026-11-29", "2027-11-29", "6"}}, true,
			"2026-11-30", "0.0164383562"},
		{"a period whose rate is not announced", PMAP, "2022-01-21", "2029-01-21",
			[]p{{"2026-01-21", "2027-01-21", ""}}, false,
			"2026-11-23", "pending"},
		{"a day after the rate feed's last period", EMAP, "2025-01-27", "2028-11-23",
			[]p{{"2026-08-23", "2026-11-23", "2.511"}}, false,
			"2026-11-25", "pending"},
		{"MÁP Plusz's half-year first periods: 3.5 % ÷ 2 × 90 ÷ 181", MAPPlusz, "2023-01-02", "2028-01-02",
			[]p{{"2023-01-02", "2023-07-02", "3.5"}, {"2023-07-02", "2024-01-02", "4"}, {"2024-01-02", "2025-01-02", "4.5"}},
			true, "2023-04-02", "0.8701657459"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sc := schedule{name: tt.name, typ: tt.typ, conv: conventions[tt.typ], issue: mustDay(t, tt.issue),
				maturity: mustDay(t, tt.maturity), whole: tt.whole}
			for _, x := range tt.periods {
				var r *decimal.Decimal
				if x.rate != "" {
					r = pct(x.rate)
				}
				sc.periods = append(sc.periods, period{start: mustDay(t, x.start), end: mustDay(t, x.end), rate: r})
			}
			sc = withMonths(sc)
			a, err := sc.accrue(mustDay(t, tt.on))
			if err != nil {
				t.Fatal(err)
			}
			got := a.Accrued.StringFixed(10)
			switch {
			case a.Pending:
				got = "pending"
			case a.ExCoupon:
				got = "ex-coupon"
			}
			if tt.want == "0" {
				tt.want = "0.0000000000"
			}
			if got != tt.want {
				t.Errorf("got %s, want %s (%s)", got, tt.want, describe(a))
			}
		})
	}
}

func TestAccrualRefusesADayOutsideTheSeries(t *testing.T) {
	sc := schedule{name: "2027/Q1", typ: FixMAP, conv: conventions[FixMAP], issue: mustDay(t, "2024-01-09"),
		maturity: mustDay(t, "2027-01-22"), whole: true,
		periods: []period{{start: mustDay(t, "2026-10-22"), end: mustDay(t, "2027-01-22"), rate: pct("7"), months: 3}}}
	for _, d := range []string{"2024-01-08", "2027-01-22", "2027-02-01", "2026-10-21"} {
		if a, err := sc.accrue(mustDay(t, d)); err == nil {
			t.Errorf("%s: %s", d, describe(a))
		}
	}
	dkj := schedule{name: "D270120", typ: DKJ, conv: conventions[DKJ], issue: mustDay(t, "2026-09-23"),
		maturity: mustDay(t, "2027-01-20")}
	if a, err := dkj.accrue(mustDay(t, "2026-11-23")); err != nil || !a.Accrued.IsZero() {
		t.Errorf("DKJ: %v %v", a.Accrued, err)
	}
}
