package main

import (
	"strings"
	"testing"
	"time"
)

func day(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestEaster(t *testing.T) {
	for _, want := range []string{"2000-04-23", "2001-04-15", "2008-03-23", "2011-04-24", "2019-04-21", "2024-03-31",
		"2025-04-20", "2026-04-05", "2038-04-25", "2043-03-29", "2100-03-28"} {
		d := day(t, want)
		if got := easter(d.Year()).Format(time.DateOnly); got != want {
			t.Errorf("easter(%d) = %s, want %s", d.Year(), got, want)
		}
	}
	for y := 2000; y <= 2100; y++ {
		e := easter(y)
		first, last := time.Date(y, time.March, 22, 0, 0, 0, 0, time.UTC), time.Date(y, time.April, 25, 0, 0, 0, 0, time.UTC)
		if e.Weekday() != time.Sunday || e.Before(first) || e.After(last) {
			t.Errorf("easter(%d) = %s, a %s", y, e.Format(time.DateOnly), e.Weekday())
		}
	}
}

func TestIsBusinessDay(t *testing.T) {
	tests := []struct {
		day  string
		want bool
		why  string
	}{
		// The fixed holidays, 2025 and 2026.
		{"2025-01-01", false, "New Year's Day"},
		{"2025-03-15", false, "15 March"},
		{"2025-05-01", false, "1 May"},
		{"2025-08-20", false, "20 August"},
		{"2025-10-23", false, "23 October"},
		{"2025-11-01", false, "All Saints' Day"},
		{"2025-12-25", false, "Christmas"},
		{"2025-12-26", false, "Christmas"},
		{"2026-01-01", false, "New Year's Day"},
		{"2026-03-15", false, "15 March"},
		{"2026-05-01", false, "1 May"},
		{"2026-08-20", false, "20 August"},
		{"2026-10-23", false, "23 October"},
		{"2026-11-01", false, "All Saints' Day"},
		{"2026-12-25", false, "Christmas"},
		{"2026-12-26", false, "Christmas"},

		// 24 December.
		{"2022-12-24", false, "a Saturday"},
		{"2023-12-24", false, "a Sunday"},
		{"2024-12-24", false, "a decree rest day"},
		{"2025-12-24", false, "a decree rest day"},
		{"2026-12-24", false, "a holiday by law"},
		{"2027-12-24", false, "a Friday, a holiday by law"},

		// The Easter-based days.
		{"2016-03-25", true, "Good Friday before 2017"},
		{"2017-04-14", false, "Good Friday"},
		{"2025-04-18", false, "Good Friday"},
		{"2025-04-21", false, "Easter Monday"},
		{"2025-06-09", false, "Whit Monday"},
		{"2026-05-25", false, "Whit Monday"},
		{"2026-04-06", false, "Easter Monday"},
		{"2025-04-17", true, "Maundy Thursday"},

		// The decrees.
		{"2024-08-19", false, "rest day"},
		{"2024-12-24", false, "rest day"},
		{"2024-12-27", false, "rest day"},
		{"2024-08-03", true, "working Saturday"},
		{"2024-12-07", true, "working Saturday"},
		{"2024-12-14", true, "working Saturday"},
		{"2025-05-02", false, "rest day"},
		{"2025-10-24", false, "rest day"},
		{"2025-12-24", false, "rest day"},
		{"2025-05-17", true, "working Saturday"},
		{"2025-10-18", true, "working Saturday"},
		{"2025-12-13", true, "working Saturday"},
		{"2026-01-02", false, "rest day"},
		{"2026-08-21", false, "rest day"},
		{"2026-01-10", true, "working Saturday"},
		{"2026-08-08", true, "working Saturday"},
		{"2026-12-12", false, "a Saturday: its swap was cancelled with the 2026 law"},

		// Plain days.
		{"2025-11-24", true, "a Monday"},
		{"2025-11-22", false, "a Saturday"},
		{"2025-11-23", false, "a Sunday"},
	}
	for _, tt := range tests {
		if got := IsBusinessDay(day(t, tt.day)); got != tt.want {
			t.Errorf("IsBusinessDay(%s) = %t, want %t: %s", tt.day, got, tt.want, tt.why)
		}
	}
}

func TestRoll(t *testing.T) {
	tests := []struct{ day, want string }{
		{"2025-04-17", "2025-04-17"}, // a business day
		{"2025-04-18", "2025-04-22"}, // Good Friday, the weekend, Easter Monday
		{"2025-12-24", "2025-12-29"}, // rest day, Christmas, the weekend
		{"2026-12-24", "2026-12-28"}, // holiday, Christmas, the weekend
		{"2025-05-17", "2025-05-17"}, // a working Saturday
		{"2027-04-25", "2027-04-26"}, // a Sunday, a coupon date of FixMÁP 2029/Q2
	}
	for _, tt := range tests {
		if got := Roll(day(t, tt.day)).Format(time.DateOnly); got != tt.want {
			t.Errorf("Roll(%s) = %s, want %s", tt.day, got, tt.want)
		}
	}
}

func TestReadDecrees(t *testing.T) {
	tests := []struct {
		name  string
		entry decree
		err   string
	}{
		{"not a date", decree{year: 2025, restDays: []string{"2025-13-01"}}, "not a date"},
		{"another year", decree{year: 2025, restDays: []string{"2024-08-19"}}, "not in 2025"},
		{"rest day on a weekend", decree{year: 2025, restDays: []string{"2025-05-03"}}, "not a working day"},
		{"rest day on a holiday", decree{year: 2026, restDays: []string{"2026-12-24"}}, "not a working day"},
		{"working Saturday not a Saturday", decree{year: 2025, workingSaturdays: []string{"2025-05-16"}}, "is a Friday"},
		{"listed twice", decree{year: 2025, restDays: []string{"2025-05-02", "2025-05-02"}}, "listed twice"},
	}
	for _, tt := range tests {
		_, _, err := readDecrees([]decree{tt.entry})
		if err == nil || !strings.Contains(err.Error(), tt.err) {
			t.Errorf("%s: err = %v, want one saying %q", tt.name, err, tt.err)
		}
	}
	if _, _, err := readDecrees(decrees); err != nil {
		t.Errorf("the shipped decrees: %v", err)
	}
}
