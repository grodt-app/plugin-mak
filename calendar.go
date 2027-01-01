package main

import (
	"fmt"
	"time"
)

// The Hungarian business calendar: which days MÁK pays on. A coupon or redemption date that is not a business day is
// paid on the next one (Roll). A date is a time.Time whose calendar day, read in its own location, is the date: a
// stored date "2026-12-24" read with time.Parse(time.DateOnly, ...), midnight UTC.
//
// The rules, in this order:
//  1. a decree working Saturday is a business day;
//  2. otherwise Saturday and Sunday are not;
//  3. the fixed public holidays are not: 1 January, 15 March, 1 May, 20 August, 23 October, 1 November, 25 and
//     26 December;
//  4. 24 December is not, from 2026 on, by the law Parliament passed on 3 November 2026; before, it is a business
//     day unless a decree makes it a rest day;
//  5. Easter Monday and Whit Monday are not, nor Good Friday from 2017 on;
//  6. a decree rest day is not;
//  7. any other day is.

// civil is a calendar day, without a time or a location.
type civil struct {
	year  int
	month time.Month
	day   int
}

func civilOf(t time.Time) civil {
	y, m, d := t.Date()
	return civil{y, m, d}
}

// fixedHolidays are the public holidays on the same day every year.
var fixedHolidays = map[[2]int]bool{
	{1, 1}: true, {3, 15}: true, {5, 1}: true, {8, 20}: true, {10, 23}: true, {11, 1}: true, {12, 25}: true,
	{12, 26}: true,
}

// decrees are the rest days ("pihenőnap") and working Saturdays ("áthelyezett munkanap") the minister for the
// economy sets for each year, by a decree published in Magyar Közlöny the year before. Years before 2024 are not
// listed: only the fixed rules apply to them, and a decree rest day of those years counts as a business day. A later
// change can read further years from the plugin's shared storage. akk.hu answers
// GET https://www.akk.hu/api/holidays?year=YYYY with a year's holidays, without its working Saturdays: a possible
// future source, not called.
//
// Each entry is checked at init, and a malformed one panics: a date that does not parse or is not of its year, a
// working Saturday that is not a Saturday, a rest day on a weekend or a public holiday, or a day listed twice.
var decrees = []decree{
	{
		year:             2024,
		source:           "the 2024 decree, Magyar Közlöny",
		restDays:         []string{"2024-08-19", "2024-12-24", "2024-12-27"},
		workingSaturdays: []string{"2024-08-03", "2024-12-07", "2024-12-14"},
	},
	{
		year:             2025,
		source:           "11/2024. (IV. 8.) NGM",
		restDays:         []string{"2025-05-02", "2025-10-24", "2025-12-24"},
		workingSaturdays: []string{"2025-05-17", "2025-10-18", "2025-12-13"},
	},
	{
		// As amended when the 2026 law made 24 December a public holiday: its rest day and its working Saturday,
		// 12 December, were cancelled.
		year:             2026,
		source:           "10/2025. (IV. 30.) NGM",
		restDays:         []string{"2026-01-02", "2026-08-21"},
		workingSaturdays: []string{"2026-01-10", "2026-08-08"},
	},
}

// decree is one year's decree: its source, rest days and working Saturdays, as YYYY-MM-DD.
type decree struct {
	year             int
	source           string
	restDays         []string
	workingSaturdays []string
}

// restDays and workingSaturdays are decrees, read at init.
var restDays, workingSaturdays map[civil]bool

func init() {
	var err error
	if restDays, workingSaturdays, err = readDecrees(decrees); err != nil {
		panic(err)
	}
}

// readDecrees reads the table decrees into its rest days and working Saturdays, or says what is wrong in it.
func readDecrees(table []decree) (rest, working map[civil]bool, err error) {
	rest, working = map[civil]bool{}, map[civil]bool{}
	read := func(year int, s string) (time.Time, error) {
		t, err := time.Parse(time.DateOnly, s)
		if err != nil {
			return time.Time{}, fmt.Errorf("decree of %d: %q is not a date", year, s)
		}
		if t.Year() != year {
			return time.Time{}, fmt.Errorf("decree of %d: %s is not in %d", year, s, year)
		}
		if rest[civilOf(t)] || working[civilOf(t)] {
			return time.Time{}, fmt.Errorf("decree of %d: %s is listed twice", year, s)
		}
		return t, nil
	}
	for _, d := range table {
		for _, s := range d.restDays {
			t, err := read(d.year, s)
			if err != nil {
				return nil, nil, err
			}
			if wd := t.Weekday(); wd == time.Saturday || wd == time.Sunday || publicHoliday(t) {
				return nil, nil, fmt.Errorf("decree of %d: rest day %s is not a working day", d.year, s)
			}
			rest[civilOf(t)] = true
		}
		for _, s := range d.workingSaturdays {
			t, err := read(d.year, s)
			if err != nil {
				return nil, nil, err
			}
			if t.Weekday() != time.Saturday {
				return nil, nil, fmt.Errorf("decree of %d: working Saturday %s is a %s", d.year, s, t.Weekday())
			}
			working[civilOf(t)] = true
		}
	}
	return rest, working, nil
}

// IsBusinessDay says whether MÁK pays on d's calendar day.
func IsBusinessDay(d time.Time) bool {
	c := civilOf(d)
	if workingSaturdays[c] {
		return true
	}
	if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	if publicHoliday(d) {
		return false
	}
	return !restDays[c]
}

// publicHoliday says whether d's calendar day is a public holiday: rules 3 to 5.
func publicHoliday(d time.Time) bool {
	c := civilOf(d)
	if fixedHolidays[[2]int{int(c.month), c.day}] {
		return true
	}
	if c.month == time.December && c.day == 24 && c.year >= 2026 {
		return true
	}
	day := time.Date(c.year, c.month, c.day, 0, 0, 0, 0, time.UTC)
	switch int(day.Sub(easter(c.year)).Hours() / 24) {
	case 1, 50: // Easter Monday, Whit Monday
		return true
	case -2: // Good Friday
		return c.year >= 2017
	}
	return false
}

// Roll is d when it is a business day, else the next business day, at the same time of day in d's location.
func Roll(d time.Time) time.Time {
	for !IsBusinessDay(d) {
		d = d.AddDate(0, 0, 1)
	}
	return d
}

// easter is Easter Sunday of the Gregorian year, at midnight UTC, by the anonymous Gregorian algorithm (Meeus, Jones,
// Butcher).
func easter(year int) time.Time {
	a := year % 19
	b, c := year/100, year%100
	d, e := b/4, b%4
	f := (b + 8) / 25
	g := (b - f + 1) / 3
	h := (19*a + b - d - g + 15) % 30
	i, k := c/4, c%4
	l := (32 + 2*e + 2*i - h - k) % 7
	m := (a + 11*h + 22*l) / 451
	n := h + l - 7*m + 114
	return time.Date(year, time.Month(n/31), n%31+1, 0, 0, 0, 0, time.UTC)
}
