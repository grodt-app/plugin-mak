package main

import (
	"fmt"
	"time"

	"github.com/shopspring/decimal"
)

// One rule for a series' price on a day: its sale price, which a purchase pays,
// and its buy-back price, which a sale to MÁK is paid at and the Holding panel's buy-back amount takes. The purchase
// quote, the sale and the panel all ask priceOn, a function of the store, the series, the day and the side alone. The
// store is the owner's: their manual prices (manual.go) are in their quotes alone.

// side is which of a series' two prices: MÁK's sale price (the feed's ask) or its buy-back price (the bid).
type side string

const (
	sale    side = "sale"
	buyBack side = "buy-back"
)

// priceFrom says where a day's price comes from.
type priceFrom string

const (
	// published is MÁK's price for the settle date, from the price feed.
	published priceFrom = "published"
	// interpolated is between MÁK's prices on both sides of the settle date, by days: estimated.
	interpolated priceFrom = "interpolated"
	// parWindowPrice is 100 %, a MÁP Plusz buy-back price in its par window, whatever the feed holds (rule 15).
	parWindowPrice priceFrom = "par window"
	// nearby is the price of the nearest settle date within nearDays on one side, for a buy-back price: estimated.
	nearby priceFrom = "nearby"
	// manual is the owner's own price of the day (rule 16).
	manual priceFrom = "manual"
)

// nearDays is how many days from the settle date a buy-back price on one side of it may be, at most (rule 13).
const nearDays = 5

// dayPrice is a series' price on Date, on Side, in % of par: a sale price to priceDecimals, a buy-back price to the
// feed's 4 decimals (bidDecimals). Settle is the settle date it is the price of: Date, or for a euro series' buy-back
// price the next business day (rule 13). Dates are the dates of the prices it comes from, MÁK's settle dates and the
// days of the owner's manual prices; Own says, for each, whether it is the owner's.
type dayPrice struct {
	Side   side
	Date   string
	Settle string
	Value  decimal.Decimal
	From   priceFrom
	Dates  []string
	Own    []bool
	// Window is the par window that holds Date, when From is parWindow.
	Window *parWindow
}

// estimated says whether p is an estimate: interpolated, or another day's.
func (p dayPrice) estimated() bool { return p.From == interpolated || p.From == nearby }

// parWindow is one of a MÁP Plusz series' par windows (rule 15): after its coupon paid on Paid, rolled, the
// windowDays business days from First to Last, both included, a decree working Saturday not counted.
type parWindow struct{ Paid, First, Last time.Time }

// windowDays is how many business days a par window holds.
const windowDays = 5

// holds says whether d is in w.
func (w parWindow) holds(d time.Time) bool { return !d.Before(w.First) && !d.After(w.Last) }

// parWindows is the par windows of the MÁP Plusz schedule sc, in order: one after each coupon paid before maturity.
func parWindows(sc schedule) []parWindow {
	var out []parWindow
	for _, per := range sc.periods {
		if !per.end.After(sc.issue) || !per.end.Before(sc.maturity) {
			continue // no coupon, or the last one, paid with the redemption
		}
		w := parWindow{Paid: Roll(per.end)}
		d := w.Paid
		for n := 0; n < windowDays; {
			d = d.AddDate(0, 0, 1)
			if IsBusinessDay(d) && !workingSaturdays[civilOf(d)] {
				if n++; n == 1 {
					w.First = d
				}
			}
		}
		w.Last = d
		out = append(out, w)
	}
	return out
}

// bidDecimals is the decimals of a percent of par a buy-back price is kept to: MÁK's feed publishes it to 4, and a
// sale is computed from it to 4 (rule 12).
const bidDecimals = 4

// buysNone is why there is no buy-back price on a day: the last 2 business days before the series' rolled maturity,
// from From, in which MÁK buys none back, as it redeems it at par on Redeemed (rule 14).
type buysNone struct{ From, Redeemed time.Time }

func (b buysNone) Error() string {
	return fmt.Sprintf("MÁK buys none back from %s: it redeems it at par on %s.", b.From.Format(time.DateOnly),
		b.Redeemed.Format(time.DateOnly))
}

// noBuyBackDays is how many business days before a series' rolled maturity MÁK buys none of it back (rule 14).
const noBuyBackDays = 2

// noBuyBack is the days before maturity MÁK buys none of a series back: from the noBuyBackDays-th business day before
// its rolled maturity.
func noBuyBack(maturity time.Time) buysNone {
	redeemed := Roll(maturity)
	from := redeemed
	for n := 0; n < noBuyBackDays; {
		from = from.AddDate(0, 0, -1)
		if IsBusinessDay(from) {
			n++
		}
	}
	return buysNone{From: from, Redeemed: redeemed}
}

// priceOn is the price of x on d, on side, in the quotes of the owner of s: an error is a noQuote or a buysNone when
// there is none, with why, or the store's. In this order:
//
//  1. a buy-back price in the last 2 business days before maturity: none (rule 14);
//  2. the owner's manual price of the day (rule 16);
//  3. a MÁP Plusz buy-back price in its par window: 100 % (rule 15);
//  4. MÁK's published price for the settle date (rule 13);
//  5. interpolated by days between the prices on both sides, the owner's or MÁK's, never across a par window's edge;
//  6. for a buy-back price, the nearest of them within nearDays on one side;
//  7. none, with why.
func priceOn(s store, x Series, d time.Time, side side) (dayPrice, error) {
	date := d.Format(time.DateOnly)
	if side == buyBack {
		if maturity, err := parseDay(x.Maturity); err != nil {
			return dayPrice{}, err
		} else if none := noBuyBack(maturity); !d.Before(none.From) {
			return dayPrice{}, none
		}
	}
	p := dayPrice{Side: side, Date: date, Settle: settleOf(x, d, side).Format(time.DateOnly)}
	take := func(e *storedPrice, from priceFrom) dayPrice {
		p.Value, p.From, p.Dates, p.Own = e.value.Round(decimalsOf(side)), from, []string{e.date}, []bool{e.own}
		return p
	}
	manuals, err := manualPricesOf(s, x, side)
	if err != nil {
		return dayPrice{}, err
	}
	if e := manuals.on(date); e != nil {
		return take(e, manual), nil
	}
	// The bounds an estimate keeps within, exclusive: the par windows next to the day, "" for none.
	lo, hi := "", ""
	if side == buyBack && x.Type == MAPPlusz {
		sc, err := scheduleOf(s, x)
		if err != nil {
			undated, dates := undatedOf(err)
			return dayPrice{}, noQuote{why: "The par windows of " + x.Name + " cannot be worked out: " + err.Error() + ".",
				undated: "The par windows of " + x.Name + " cannot be worked out: " + undated + ".", dates: dates}
		}
		for _, w := range parWindows(sc) {
			switch {
			case w.holds(d):
				p.Value, p.From, p.Window = hundred, parWindowPrice, &w
				return p, nil
			case w.Last.Before(d):
				lo = w.Last.Format(time.DateOnly)
			case hi == "":
				hi = w.First.Format(time.DateOnly)
			}
		}
	}
	mak := makPrices{s: s, code: x.Code}
	exact, err := mak.on(p.Settle)
	if err != nil {
		return dayPrice{}, err
	}
	switch v := exact.of(side); {
	case v != nil:
		return take(&storedPrice{at: p.Settle, date: p.Settle, value: v}, published), nil
	case exact != nil && side == sale:
		return dayPrice{}, noQuote{why: fmt.Sprintf("MÁK did not sell %s on %s: it published only its buy-back price.",
			x.Name, date), undated: "MÁK did not sell " + x.Name + " that day: it published only its buy-back price."}
	}
	makBefore, err1 := nearest(s, x.Code, "lt", p.Settle, true)
	makAfter, err2 := nearest(s, x.Code, "gt", p.Settle, false)
	if err := cmpErr(err1, err2); err != nil {
		return dayPrice{}, err
	}
	// The nearest price on each side, the owner's when theirs is as near as MÁK's.
	before := nearer(manuals.before(p.Settle), makStored(makBefore, side), func(a, b string) bool { return a >= b })
	after := nearer(manuals.after(p.Settle), makStored(makAfter, side), func(a, b string) bool { return a <= b })
	if before != nil && lo != "" && before.at <= lo {
		before = nil
	}
	if after != nil && hi != "" && after.at >= hi {
		after = nil
	}
	settle, err := parseDay(p.Settle)
	if err != nil {
		return dayPrice{}, err
	}
	switch {
	case before.priced() && before.at == p.Settle:
		// The owner's price of another day settled on the same business day: not the day's price (rule 16), but the
		// nearest estimate there is.
		return take(before, nearby), nil
	case before.priced() && after.priced():
		from, err1 := parseDay(before.at)
		to, err2 := parseDay(after.at)
		if err := cmpErr(err1, err2); err != nil {
			return dayPrice{}, err
		}
		// before + (after − before) × days from before ÷ days between, rounded half away from zero.
		b, a := *before.value, *after.value
		step := a.Sub(b).Mul(decimal.NewFromInt(days(from, settle))).DivRound(decimal.NewFromInt(days(from, to)), 20)
		p.Value, p.From = b.Add(step).Round(decimalsOf(side)), interpolated
		p.Dates, p.Own = []string{before.date, after.date}, []bool{before.own, after.own}
		return p, nil
	case side == sale:
		return dayPrice{}, noQuote{why: fmt.Sprintf("MÁK published no sale price of %s for %s, nor on both sides of it.",
			x.Name, date), undated: "MÁK published no sale price of " + x.Name + " for that day, nor on both sides of it."}
	}
	for _, near := range []*storedPrice{before, after} {
		if near.priced() {
			if on, err := parseDay(near.at); err == nil && abs(days(on, settle)) <= nearDays {
				return take(near, nearby), nil
			}
		}
	}
	day := "that day"
	if p.Settle != p.Date {
		day = "the next business day"
	}
	why := "MÁK published no buy-back price of %s for %s, nor one within %d days of it."
	return dayPrice{}, noQuote{why: fmt.Sprintf(why, x.Name, p.Settle, nearDays),
		undated: fmt.Sprintf(why, x.Name, day, nearDays)}
}

// storedPrice is a price priceOn may take, MÁK's or the owner's manual price: value on its side, nil for none, stored
// under date, standing for the settle date at; own when it is the owner's. A manual price's settle date is its day's,
// so that, as an end of an estimate, a euro series' buy-back price of a day stands where MÁK's price for the next
// business day does.
type storedPrice struct {
	at, date string
	value    *decimal.Decimal
	own      bool
}

// priced says whether e is a price on its side.
func (e *storedPrice) priced() bool { return e != nil && e.value != nil }

// makStored is MÁK's price p on side as a storedPrice, nil when p is nil.
func makStored(p *Price, side side) *storedPrice {
	if p == nil {
		return nil
	}
	return &storedPrice{at: p.Date, date: p.Date, value: p.of(side)}
}

// nearer is the nearer of the owner's price own and MÁK's mak, own when as near: closer(a, b) says whether the
// settle date a is at least as near as b.
func nearer(own, mak *storedPrice, closer func(a, b string) bool) *storedPrice {
	if own != nil && (mak == nil || closer(own.at, mak.at)) {
		return own
	}
	return mak
}

// makPrices is MÁK's prices of the series code, from the shared collection prices, by settle date.
type makPrices struct {
	s    store
	code string
}

// on is the price for the settle date, nil for none.
func (m makPrices) on(date string) (*Price, error) {
	var p Price
	found, err := m.s.get(colPrices, m.code+"@"+date, &p)
	if err != nil || !found {
		return nil, err
	}
	return &p, nil
}

// abs is n without its sign.
func abs(n int64) int64 { return max(n, -n) }

// settleOf is the settle date whose price is x's price on d, on side: d, or for a euro series' buy-back price the next
// business day (rule 13; the Treasury names it for EMÁP, and the plugin applies it to PEMÁP, the other euro type).
func settleOf(x Series, d time.Time, side side) time.Time {
	if side == buyBack && (x.Type == EMAP || x.Type == PEMAP) {
		return Roll(d.AddDate(0, 0, 1))
	}
	return d
}

// of is p's price on side, nil when p is nil or gives none.
func (p *Price) of(side side) *decimal.Decimal {
	switch {
	case p == nil:
		return nil
	case side == sale:
		return p.Ask
	}
	return p.Bid
}

// decimalsOf is the decimals of a percent of par a price on side is kept to.
func decimalsOf(side side) int32 {
	if side == sale {
		return priceDecimals
	}
	return bidDecimals
}
