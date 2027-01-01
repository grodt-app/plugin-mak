package main

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/shopspring/decimal"
)

// Accrued interest: what a series has accrued on a day since its coupon before, in % of par, from its own coupon
// periods and its type's conventions (conventions.go). The periods of PMÁP, BMÁP, EMÁP and PEMÁP
// come from MÁK's rate feed (the collection rates), those of FixMÁP and MÁP Plusz from ÁKK's cash flow (the collection
// terms); DKJ has none, and accrues nothing.

// period is one coupon period: from start, included, to end, not included, end the coupon date as the source gives
// it, not rolled. rate is its annual rate in %, nil while it is not announced. months is its length in months: its
// own when it is a regular period, else that of the regular period next to it.
type period struct {
	start, end time.Time
	rate       *decimal.Decimal
	months     int
}

// schedule is a series' coupon periods, sorted, with what accrual needs of the series.
type schedule struct {
	name, typ string
	conv      convention
	issue     time.Time
	maturity  time.Time
	periods   []period
	// whole is true for a schedule given whole at issue (ÁKK's). The rate feed announces each period as it starts, so
	// a day after its last period and before maturity is in a period not announced yet: rate pending.
	whole bool
}

// accrual is what a series accrued on a day: Accrued in % of par, not rounded, and why it is what it is. Period is the
// coupon period that holds the day, nil when the day is in a period not announced yet. Pending is a period whose rate
// is not announced: it accrues nothing. ExCoupon is a day after the record date of its period's
// coupon, which goes to the holder of that date: nothing has accrued for a buyer.
type accrual struct {
	Accrued  decimal.Decimal
	Period   *period
	Pending  bool
	ExCoupon bool
}

// parseDay reads a stored date.
func parseDay(s string) (time.Time, error) { return time.Parse(time.DateOnly, s) }

// days is the calendar days from a to b.
func days(a, b time.Time) int64 { return int64(b.Sub(a).Hours() / 24) }

// addMonths is t moved by n months, on the same day of the month, or the month's last day when it has fewer.
func addMonths(t time.Time, n int) time.Time {
	y, m, d := t.Date()
	first := time.Date(y, m+time.Month(n), 1, 0, 0, 0, 0, t.Location())
	last := first.AddDate(0, 1, -1).Day()
	return time.Date(first.Year(), first.Month(), min(d, last), 0, 0, 0, 0, t.Location())
}

// regularMonths is the length of [start, end) in months when it is a whole number of them, as a coupon period is;
// else 0.
func regularMonths(start, end time.Time) int {
	for _, m := range []int{1, 3, 6, 12} {
		if addMonths(start, m).Equal(end) {
			return m
		}
	}
	return 0
}

// scheduleOf reads the coupon periods of x from what the catalog job stored. An error says why they cannot be read:
// a series whose accrual cannot be computed, which is not one whose rate is pending.
func scheduleOf(s store, x Series) (schedule, error) {
	if conv, ok := conventions[x.Type]; !ok || !x.Supported || !conv.coupons {
		return scheduleFrom(x, nil, nil) // no document to read
	}
	if fromAKK(x.Type) {
		var t Terms
		found, err := s.get(colTerms, x.Code, &t)
		switch {
		case err != nil:
			return schedule{}, err
		case !found:
			return scheduleFrom(x, nil, nil)
		}
		return scheduleFrom(x, &t, nil)
	}
	records, err := all[RatePeriod](s, colRates, query{where: []cond{{"name", "eq", x.Name}}})
	if err != nil {
		return schedule{}, err
	}
	return scheduleFrom(x, nil, records)
}

// scheduleFrom is the coupon periods of x from its stored documents: terms, ÁKK's schedule of a FixMÁP or MÁP Plusz
// series (nil when none is stored), or records, the rate feed's records of its name for the other types.
func scheduleFrom(x Series, terms *Terms, records []RatePeriod) (schedule, error) {
	conv, ok := conventions[x.Type]
	if !ok || !x.Supported {
		return schedule{}, fmt.Errorf("%s is of a type not supported yet", x.Name)
	}
	issue, err1 := parseDay(x.IssueDate)
	maturity, err2 := parseDay(x.Maturity)
	if err1 != nil || err2 != nil {
		return schedule{}, fmt.Errorf("the issue date or maturity of %s cannot be read", x.Name)
	}
	sc := schedule{name: x.Name, typ: x.Type, conv: conv, issue: issue, maturity: maturity}
	if !conv.coupons {
		return sc, nil
	}
	if fromAKK(x.Type) {
		if terms == nil || len(terms.Periods) == 0 {
			return schedule{}, fmt.Errorf("ÁKK's coupon schedule of %s is not stored yet: the catalog job fetches it", x.Name)
		}
		sc.whole = true
		for _, p := range terms.Periods {
			start, err1 := parseDay(p.Start)
			end, err2 := parseDay(p.End)
			if err1 != nil || err2 != nil {
				return schedule{}, fmt.Errorf("a coupon period of %s cannot be read", x.Name)
			}
			sc.periods = append(sc.periods, period{start: start, end: end, rate: p.Rate})
		}
	} else {
		for _, r := range records {
			if r.Name != x.Name || r.Type != x.Type || (r.Maturity != nil && *r.Maturity != x.Maturity) {
				continue // a series long gone under the same name
			}
			start, err := parseDay(r.From)
			if err != nil {
				return schedule{}, fmt.Errorf("a rate period of %s cannot be read", x.Name)
			}
			if r.To == nil {
				return schedule{}, datedError{
					msg:     fmt.Sprintf("MÁK's rate feed gives the period of %s from %s no last day", x.Name, r.From),
					undated: fmt.Sprintf("MÁK's rate feed gives a period of %s no last day", x.Name),
					dates:   []dated{{"The period without a last day starts on", r.From}},
				}
			}
			to, err := parseDay(*r.To)
			if err != nil {
				return schedule{}, fmt.Errorf("a rate period of %s cannot be read", x.Name)
			}
			sc.periods = append(sc.periods, period{start: start, end: to.AddDate(0, 0, 1), rate: r.Rate})
		}
		if len(sc.periods) == 0 {
			return schedule{}, fmt.Errorf("MÁK's rate feed publishes no rate period of %s", x.Name)
		}
	}
	return withMonths(sc), nil
}

// contiguous says why the periods of sc cannot be read when one does not start where the one before it ends: a gap
// between them, or an overlap, such as a period MÁK republished with another validFrom beside the old record the
// catalog job keeps (it never deletes), so that two end on the same day. Valuing and the coupons job both refuse it.
func (sc schedule) contiguous() error {
	for i := 1; i < len(sc.periods); i++ {
		if a, b := sc.periods[i-1].end, sc.periods[i].start; !a.Equal(b) {
			return datedError{
				msg: fmt.Sprintf("the coupon periods of %s leave a gap or overlap between %s and %s", sc.name,
					a.Format(time.DateOnly), b.Format(time.DateOnly)),
				undated: fmt.Sprintf("the coupon periods of %s leave a gap or overlap", sc.name),
				dates: []dated{{"A period ends on", a.Format(time.DateOnly)},
					{"The next period starts on", b.Format(time.DateOnly)}},
			}
		}
	}
	return nil
}

// withMonths is sc with its periods sorted, each with its length in months: its own when it is a regular period, else
// that of the regular period after it, else before it, else the type's.
func withMonths(sc schedule) schedule {
	slices.SortFunc(sc.periods, func(a, b period) int { return a.start.Compare(b.start) })
	for i := range sc.periods {
		sc.periods[i].months = regularMonths(sc.periods[i].start, sc.periods[i].end)
	}
	for i := range sc.periods {
		if sc.periods[i].months != 0 {
			continue
		}
		sc.periods[i].months = sc.conv.months
		for _, j := range []int{i + 1, i - 1} {
			if j >= 0 && j < len(sc.periods) && regularMonths(sc.periods[j].start, sc.periods[j].end) != 0 {
				sc.periods[i].months = sc.periods[j].months
				break
			}
		}
	}
	return sc
}

// recordDate is the record date of a coupon whose period ends on end: the close of the recordDays-th business day
// before its payment, which is end rolled to a business day.
func recordDate(end time.Time) time.Time {
	d := Roll(end)
	for n := 0; n < recordDays; {
		d = d.AddDate(0, 0, -1)
		if IsBusinessDay(d) {
			n++
		}
	}
	return d
}

// accrue is what sc has accrued on d, which is on or after its issue date and before its maturity.
func (sc schedule) accrue(d time.Time) (accrual, error) {
	switch {
	case d.Before(sc.issue):
		return accrual{}, datedError{msg: fmt.Sprintf("%s is before the issue date of %s", d.Format(time.DateOnly),
			sc.name), undated: "that day is before the issue date of " + sc.name}
	case !d.Before(sc.maturity):
		return accrual{}, datedError{msg: fmt.Sprintf("%s is not before the maturity of %s", d.Format(time.DateOnly),
			sc.name), undated: "that day is not before the maturity of " + sc.name}
	case !sc.conv.coupons:
		return accrual{Accrued: decimal.Zero}, nil
	}
	var hold *period
	for i, p := range sc.periods {
		if !p.start.After(d) && d.Before(p.end) && (hold == nil || p.start.After(hold.start)) {
			hold = &sc.periods[i]
		}
	}
	if hold == nil {
		last := sc.periods[len(sc.periods)-1]
		if !sc.whole && !d.Before(last.end) {
			return accrual{Accrued: decimal.Zero, Pending: true}, nil
		}
		return accrual{}, datedError{msg: fmt.Sprintf("no coupon period of %s holds %s", sc.name,
			d.Format(time.DateOnly)), undated: "no coupon period of " + sc.name + " holds that day"}
	}
	a := accrual{Accrued: decimal.Zero, Period: hold}
	switch {
	case hold.rate == nil:
		a.Pending = true
		return a, nil
	case d.After(recordDate(hold.end)):
		a.ExCoupon = true
		return a, nil
	}
	start := hold.start
	if start.Before(sc.issue) { // the rate feed's first period starts a day or a few before the issue
		start = sc.issue
	}
	if sc.conv.dayCount == act360 {
		a.Accrued = hold.rate.Mul(decimal.NewFromInt(days(start, d))).DivRound(decimal.NewFromInt(360), 20)
		return a, nil
	}
	// Act/Act: over the notional regular periods back from the coupon date, each paying rate × months ÷ 12 over its
	// own days; a regular period is the one notional period.
	hi := hold.end
	for k := 1; hi.After(start); k++ {
		lo := addMonths(hold.end, -k*hold.months)
		from, to := later(lo, start), earlier(hi, d)
		if to.After(from) {
			part := hold.rate.Mul(decimal.NewFromInt(int64(hold.months)*days(from, to))).
				DivRound(decimal.NewFromInt(12*days(lo, hi)), 20)
			a.Accrued = a.Accrued.Add(part)
		}
		hi = lo
	}
	return a, nil
}

// datedError is an error whose sentence names dates. Error is the sentence, for a job's summary or a valuation's
// reason; a view's text holds no date, as dates are typed values the core writes in the user's locale, so undated says the same without them, the day asked for being "that day", and dates are the others it names,
// each with its label, for a view to show as rows (reasonBlocks).
type datedError struct {
	msg, undated string
	dates        []dated
}

func (e datedError) Error() string { return e.msg }

// dated is a date a reason names, as a row: its label, and the date, YYYY-MM-DD.
type dated struct{ label, date string }

// undatedOf is err's sentence without dates, and the dates it names.
func undatedOf(err error) (string, []dated) {
	var d datedError
	if errors.As(err, &d) {
		return d.undated, d.dates
	}
	return err.Error(), nil
}

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// earlier is the earlier of a and b.
func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
