package main

import (
	"fmt"
	"time"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
)

// Valuing a holding: every lot is worth its face ×
// (a clean price pulled to par + what the face is owed in interest), in the series' currency.
//
//   - The clean price goes in a straight line, by calendar days, from the clean price the lot was bought at, on the
//     day it was bought (the lot's Price and Opened, which a transfer keeps), to par on the maturity rolled to a
//     business day, the day MÁK redeems it. From that day it is par. A DKJ is pulled to par the same way.
//   - The interest is the accrued interest of the day's coupon period (accrual.go), and, from the day after a
//     coupon's record date (E-2) until the day before it is paid, that coupon whole, per unit exactly as the coupons
//     job pays it (coupons.go: perUnit, ÁKK's amount or the rate rounded as the terms say): it goes to whoever held the lot
//     at the close of the record date, so a lot that came into the position later (Since) gets none of it. From the
//     rolled payment date the coupon is the ledger's: the coupons job posts it, so the value does not hold
//     it. So the value never drops by a whole coupon before it is paid, nor counts one
//     twice. A period whose rate is not announced accrues nothing and owes nothing (rule 6).
//   - A series whose periods cannot be read, for missing rates or terms or a gap or overlap between them
//     (schedule.contiguous), cannot be valued: the position is "cannot value" with the reason, never valued with no
//     interest. So is a
//     position whose series is not in the catalogue, is of a type not supported, is in a currency the plugin has no
//     minor unit for, or holds a lot priced in a way that is not a clean price per unit of face.
//
// A position's value on a date is the sum of its lots' values, rounded once, half away from zero, to the currency's
// minor unit. It reads only stored documents, never the network: the series and its periods, once per series.

// valueDecimals is the decimals the division of the straight line is carried to before the value is rounded.
const valueDecimals = 20

// maxPrice is the highest clean price per unit of face a lot may have: a price above it is a percentage typed as a
// price (99.5 for 99.5 %), which would value the lot a hundred times over.
var maxPrice = decimal.NewFromInt(2)

// value answers the valuation call req from what s holds. An error is the store's: no position can be valued.
func value(s store, req sdk.ValuationRequest) (sdk.ValuationResult, error) {
	res := req.NewResult()
	dates := make([]time.Time, len(req.Dates))
	for j, d := range req.Dates {
		t, err := parseDay(d)
		if err != nil {
			return sdk.ValuationResult{}, fmt.Errorf("the date %q cannot be read", d)
		}
		dates[j] = t
	}
	bySeries := map[string]*valuedSeries{}
	for i, p := range req.Positions {
		held := make([]bool, len(dates))
		some := false
		for j, d := range req.Dates {
			held[j] = p.QuantityAt(d).IsPositive()
			some = some || held[j]
		}
		if !some { // no units on any date: nothing to value, whatever the series' data
			for j := range dates {
				res.Set(i, j, decimal.Zero)
			}
			continue
		}
		vs, ok := bySeries[p.Symbol]
		if !ok {
			var err error
			if vs, err = seriesToValue(s, p.Symbol, dates); err != nil {
				return sdk.ValuationResult{}, err
			}
			bySeries[p.Symbol] = vs
		}
		values, why := vs.value(p, req.Dates, dates, held)
		if why != "" {
			res.CannotValue(i, why)
			continue
		}
		for j, v := range values {
			res.Set(i, j, v)
		}
	}
	return res, nil
}

// valuedSeries is a series as valuing needs it: its schedule, and what a unit of face is owed in interest on each
// date asked, worked out once for all the positions of the series. why says why it cannot be valued at all.
type valuedSeries struct {
	x   Series
	sc  schedule
	why string
	// undated says why without a date, and dates are the dates it names, for a view (datedError).
	undated  string
	dates    []dated
	redeemed time.Time // the maturity, rolled
	minor    int32     // the decimals of its currency
	days     []*owed   // by date, nil until worked out
	// akk is the amount per unit of face of each FixMÁP and MÁP Plusz coupon, by its coupon date, as the coupons job
	// pays it: ÁKK's, or the offering's where it differs (Terms.amounts).
	akk map[string]*decimal.Decimal
}

// owed is what one unit of face is owed in interest at the end of a day, in % of par: accrued, the running period's
// accrued interest, and each coupon past its record date and not yet paid. why says why it cannot be worked out.
type owed struct {
	accrued     decimal.Decimal
	receivables []receivable
	why         string
}

// receivable is a coupon owed to the holder at the close of its record date, paid later: coupon in % of par.
type receivable struct {
	record string
	coupon decimal.Decimal
}

// seriesToValue reads the series code and its periods. An error is the store's; a series that cannot be valued says
// why in its why.
func seriesToValue(s store, code string, dates []time.Time) (*valuedSeries, error) {
	vs := &valuedSeries{days: make([]*owed, len(dates))}
	found, err := s.get(colSeries, code, &vs.x)
	if err != nil {
		return nil, err
	}
	switch {
	case !found:
		vs.why = fmt.Sprintf("the catalogue has no series %s: the catalog job has not stored it", code)
		return vs, nil
	case !vs.x.Supported:
		vs.why = fmt.Sprintf("%s is of a type not supported yet, %s", vs.x.Name, typeLabel(vs.x.Type))
		return vs, nil
	}
	if vs.minor, err = minorUnit(vs.x); err != nil {
		vs.why = err.Error()
		return vs, nil
	}
	sc, err := scheduleOf(s, vs.x)
	if err != nil {
		// scheduleOf fails for missing data, or for the store: either way the series cannot be valued now.
		vs.why = err.Error()
		vs.undated, vs.dates = undatedOf(err)
		return vs, nil
	}
	if err := sc.contiguous(); err != nil {
		vs.why = err.Error()
		vs.undated, vs.dates = undatedOf(err)
		return vs, nil
	}
	if fromAKK(sc.typ) {
		var t Terms
		if _, err := s.get(colTerms, vs.x.Code, &t); err != nil {
			return nil, err
		}
		vs.akk = t.amounts()
	}
	vs.sc, vs.redeemed = sc, Roll(sc.maturity)
	return vs, nil
}

// value is the value of the position p of the series on each date, or why it cannot be valued. held says which
// dates it holds units on; it is worth zero on the others.
func (vs *valuedSeries) value(p sdk.Position, names []string, dates []time.Time, held []bool) ([]decimal.Decimal, string) {
	if vs.why != "" {
		return nil, vs.why
	}
	if p.Currency != vs.x.Currency {
		return nil, fmt.Sprintf("the instrument is in %s, its series %s in %s", p.Currency, vs.x.Name, vs.x.Currency)
	}
	opened := make([]time.Time, len(p.Lots))
	for k, l := range p.Lots {
		t, err := parseDay(l.Opened)
		if err != nil {
			return nil, fmt.Sprintf("a lot's purchase date %q cannot be read", l.Opened)
		}
		if !l.Price.IsPositive() || l.Price.GreaterThan(maxPrice) {
			return nil, fmt.Sprintf("the lot bought on %s has the price %s, not a clean price per unit of face "+
				"(99.5 %% is 0.995)", l.Opened, l.Price)
		}
		opened[k] = t
	}
	out := make([]decimal.Decimal, len(dates))
	for j, d := range dates {
		if !held[j] {
			out[j] = decimal.Zero
			continue
		}
		o := vs.owedOn(j, d)
		if o.why != "" {
			return nil, o.why
		}
		total := decimal.Zero
		for k, l := range p.Lots {
			q := l.QuantityAt(names[j])
			if !q.IsPositive() {
				continue
			}
			interest := o.accrued
			for _, r := range o.receivables {
				if l.Since <= r.record {
					interest = interest.Add(r.coupon)
				}
			}
			total = total.Add(q.Mul(vs.clean(l.Price, opened[k], d).Add(interest.Shift(-2))))
		}
		out[j] = total.Round(vs.minor)
	}
	return out, ""
}

// clean is the clean price per unit of face, on d, of a lot bought at price on opened: the straight line from price
// on opened to par on the rolled maturity; par from that day.
func (vs *valuedSeries) clean(price decimal.Decimal, opened, d time.Time) decimal.Decimal {
	if !d.Before(vs.redeemed) || !opened.Before(vs.redeemed) {
		return decimal.NewFromInt(1)
	}
	if d.Before(opened) {
		d = opened
	}
	gap := decimal.NewFromInt(1).Sub(price)
	return price.Add(gap.Mul(decimal.NewFromInt(days(opened, d))).
		DivRound(decimal.NewFromInt(days(opened, vs.redeemed)), valueDecimals))
}

// owedOn is what a unit of face of the series is owed in interest at the end of d, the j-th date asked.
func (vs *valuedSeries) owedOn(j int, d time.Time) *owed {
	if vs.days[j] != nil {
		return vs.days[j]
	}
	o := &owed{accrued: decimal.Zero}
	vs.days[j] = o
	sc := vs.sc
	if d.Before(sc.maturity) {
		a, err := sc.accrue(d)
		if err != nil {
			o.why = err.Error()
			return o
		}
		if !a.Pending && !a.ExCoupon {
			o.accrued = a.Accrued
		}
	}
	for _, p := range sc.periods {
		if p.rate == nil || !p.end.After(sc.issue) || !d.Before(Roll(p.end)) {
			continue
		}
		record := recordDate(p.end)
		if !d.After(record) {
			break // the periods are sorted: the later ones are not past their record dates either
		}
		o.receivables = append(o.receivables, receivable{record: record.Format(time.DateOnly),
			coupon: vs.coupon(p)})
	}
	return o
}

// coupon is the whole coupon of the period p, in % of par: what the coupons job pays per unit of face (perUnit), so
// that the value gives up on the payment date exactly what the ledger then holds, but for the rounding of an
// account's coupon to the minor unit.
func (vs *valuedSeries) coupon(p period) decimal.Decimal {
	return perUnit(vs.sc, p, vs.akk[p.end.Format(time.DateOnly)]).Shift(2)
}
