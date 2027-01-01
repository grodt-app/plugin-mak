package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
)

// The coupons job (an owner job, daily and on "Run now"): it keeps the owner's coupons, MÁP Plusz
// reinvestments and redemptions in their ledger equal to what MÁK pays them, through the SDK's converge function
// (Call.Converge). Each run computes every row anew from the owner's positions and the stored schedules, so a
// back-dated buy, sale, edit or delete, or a rate the source corrects, reaches the posted rows on the next run.
//
//   - A coupon goes to the holder at the close of the record date, the recordDays-th business day before its payment
//     (E-2, conventions.go): one income row per account, series and period, on the account's total face then, dated
//     on the payment date, the period's end rolled to a business day, and settled to cash.
//   - Its amount follows the type's terms: the period's coupon rate, rounded to the type's rateDecimals of a percent
//     (couponRate), as an amount per unit of face, 1 Ft or 1 EUR, to its unitDecimals (perUnit); times the account's
//     units; rounded half away from zero to whole forints or cents. FixMÁP and MÁP Plusz take the amount per unit
//     from ÁKK's schedule, or the offering's where it differs (Terms.amounts), the others compute it from the rate
//     feed's periods. The account's amount is split across its portfolios by largest remainder (split), so that the
//     parts add up to it.
//   - A MÁP Plusz coupon before maturity is paid in new units of the series: the income row, and a buy of the same
//     amount at par, in the same portfolio. Its last coupon is paid in cash.
//   - At maturity every unit still held the day before is redeemed: a sell at par on the rolled maturity date,
//     settled to cash. A DKJ has only this.
//   - Gross: no tax at source is modelled.
//
// A row's key is made from the source's data only: "pay/<series code>/<period
// end>/<coupon|reinvest|redemption>/<account>/<portfolio>", the period's end as its source gives it (ÁKK's coupon
// date, or the rate feed's validTo), the maturity for a redemption, and "-" for no portfolio. So a corrected rate or
// holding updates the row, and the key stays.

// payPrefix starts the key of every row the coupons job posts. A buy's key starts buyPrefix, a sale's sellPrefix.
const payPrefix = "pay/"

// payments is the owner's ledger, as the coupons job uses it: the core's, or a fake in tests.
type payments interface {
	// today is the owner's today, "" while they have no time zone.
	today() (string, error)
	// positions is the owner's open positions in bonds at the end of date.
	positions(date string) ([]sdk.OpenPosition, error)
	// own is the plugin's own rows of the owner.
	own() ([]sdk.Transaction, error)
	// held is every bond the owner ever held, now or in the past, with the first and last dates held.
	held() ([]sdk.HeldInstrument, error)
	// converge makes the plugin's rows under prefix equal to expected.
	converge(prefix string, expected []sdk.Expected) (sdk.Converged, error)
}

func (l callLedger) positions(date string) ([]sdk.OpenPosition, error) { return l.c.Positions(date) }

func (l callLedger) own() ([]sdk.Transaction, error) {
	return l.c.OwnTransactions(sdk.TransactionFilter{})
}

func (l callLedger) held() ([]sdk.HeldInstrument, error) { return l.c.HeldInstruments() }

func (l callLedger) converge(prefix string, expected []sdk.Expected) (sdk.Converged, error) {
	return l.c.Converge(prefix, expected)
}

// payCursor is what a run of the coupons job carries from one call to the next.
type payCursor struct {
	Calls int `json:"calls"`
	// Started is true once the first call has listed the series to post: Queue, those left, in order; Seen, every
	// series queued, done or not, so that a series is done once a run.
	Started bool     `json:"started"`
	Queue   []string `json:"queue"`
	Seen    []string `json:"seen"`
	// Series is how many series were converged, Converged what that did, in sum.
	Series    int           `json:"series"`
	Converged sdk.Converged `json:"converged"`
	// Failed says why each series that was not converged was not, by its name, or code when it has none: its rows
	// stay as they were.
	Failed map[string]string `json:"failed"`
}

// couponsJob is the job coupons.
func couponsJob(c *sdk.Call, raw, _ json.RawMessage) (sdk.JobResult, error) {
	var cur payCursor
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &cur); err != nil {
			return sdk.JobResult{}, err
		}
	}
	next, done, summary, err := pay(c, callStore{c}, callLedger{c}, cur)
	switch {
	case err != nil:
		return sdk.JobResult{}, err
	case !done:
		return sdk.Continue(next, 0), nil
	}
	return sdk.Done(summary), nil
}

// payRun is one call of the coupons job.
type payRun struct {
	ctx   context.Context
	s     store
	l     payments
	today string
	cur   *payCursor
	// cache holds the positions of each date asked for in this call, until a write changes them.
	cache map[string][]sdk.OpenPosition
	// edited is the keys of the plugin's rows the owner edited.
	edited map[string]bool
	// posted is the keys of the plugin's rows.
	posted map[string]bool
	// spans is the dates each series the owner ever held was held between, by its code (heldSpans). A series not in
	// it is asked about on every record date.
	spans map[string]span
}

// span is the dates a series was held between, both included: from the day units of it first came into one of the
// owner's positions to the day the last of them left, or today while some are held. The owner may have held none for
// a while between the two.
type span struct{ first, last string }

// heldSpans is the span of each series code the owner ever held, from the core's list held: the code is the
// instrument's symbol. Two instruments of one code share one span, which covers both.
func heldSpans(held []sdk.HeldInstrument, today string) map[string]span {
	out := map[string]span{}
	for _, h := range held {
		s := span{first: h.FirstHeld, last: cmp.Or(h.LastHeld, today)}
		if o, ok := out[h.Symbol]; ok {
			s = span{first: min(o.first, s.first), last: max(o.last, s.last)}
		}
		out[h.Symbol] = s
	}
	return out
}

// mayHold says whether the owner may have held units of the series code at the end of date: false only when date is
// outside the series' span, so that no positions need be asked for it.
func (r *payRun) mayHold(code, date string) bool {
	s, ok := r.spans[code]
	return !ok || s.first <= date && date <= s.last
}

// pay runs one call of the coupons job: cur is the run's cursor so far. done is false when it stopped for time, with
// the cursor to continue from; else summary says what the run did.
func pay(ctx context.Context, s store, l payments, cur payCursor) (next payCursor, done bool, summary string, err error) {
	cur.Calls++
	today, err := l.today()
	if err != nil {
		return cur, false, "", err
	}
	if today == "" {
		return cur, true, "Nothing posted: you have no time zone yet, which says which day is today.", nil
	}
	own, err := l.own()
	if err != nil {
		return cur, false, "", err
	}
	held, err := l.held()
	if err != nil {
		return cur, false, "", err
	}
	r := &payRun{ctx: ctx, s: s, l: l, today: today, cur: &cur, cache: map[string][]sdk.OpenPosition{},
		edited: map[string]bool{}, posted: map[string]bool{}, spans: heldSpans(held, today)}
	for _, t := range own {
		r.posted[t.Key] = true
		if t.UserModified {
			r.edited[t.Key] = true
		}
	}
	if !cur.Started {
		// The series to post: every series the owner ever held, those held today, and those the plugin's
		// rows are of, its buys' and its own posted rows'. Positions at the record dates add the series held then
		// (payRun.positions).
		cur.Started = true
		codes := map[string]bool{}
		for code := range r.spans {
			codes[code] = true
		}
		for _, t := range own {
			if code := keyCode(t.Key); code != "" {
				codes[code] = true
			}
		}
		for code := range codes {
			r.enqueue(code)
		}
		if _, err := r.positions(today); err != nil {
			return cur, false, "", err
		}
	}
	deadline, timed := ctx.Deadline()
	for len(cur.Queue) > 0 {
		if timed && deadline.Sub(now()) < margin {
			return cur, false, "", nil
		}
		slices.Sort(cur.Queue)
		code := cur.Queue[0]
		if err := r.series(code); err != nil {
			return cur, false, "", err
		}
		cur.Queue = cur.Queue[1:]
	}
	return cur, true, paySummary(cur), nil
}

// keyCode is the series code of the plugin's row under key: a buy's, a sale's or a posted row's; "" for another.
func keyCode(key string) string {
	for _, p := range []string{buyPrefix, sellPrefix, payPrefix} {
		if rest, ok := strings.CutPrefix(key, p); ok {
			code, _, _ := strings.Cut(rest, "/")
			return code
		}
	}
	return ""
}

// enqueue adds the series code to the run, unless it was added before.
func (r *payRun) enqueue(code string) {
	if code == "" || slices.Contains(r.cur.Seen, code) {
		return
	}
	r.cur.Seen = append(r.cur.Seen, code)
	r.cur.Queue = append(r.cur.Queue, code)
}

// positions is the owner's positions at the end of date, asked once per call until a write changes them. Each series
// they hold joins the run.
func (r *payRun) positions(date string) ([]sdk.OpenPosition, error) {
	if p, ok := r.cache[date]; ok {
		return p, nil
	}
	p, err := r.l.positions(date)
	if err != nil {
		return nil, err
	}
	r.cache[date] = p
	for _, x := range p {
		r.enqueue(x.Symbol)
	}
	return p, nil
}

// fail notes in the run that the series x, or code when it is not in the catalogue, was not converged, and why.
func (r *payRun) fail(code string, x *Series, why string) {
	if r.cur.Failed == nil {
		r.cur.Failed = map[string]string{}
	}
	name := code
	if x != nil {
		name = x.Name
	}
	r.cur.Failed[name] = why
}

// convergeFailed notes the converge function's error err for the series x as its failure, not the run's, so that the
// series after it are still posted: such as a key expected twice. The rows it wrote before err stay written. When the
// call has run out of time, err is the run's, and the next call tries the series again.
func (r *payRun) convergeFailed(code string, x *Series, err error) error {
	if r.ctx.Err() != nil {
		return err
	}
	r.fail(code, x, err.Error())
	clear(r.cache) // what it wrote before err changed the positions
	return nil
}

// holding is the units of a series one account holds at the end of a day, by portfolio, in the order of their ids.
type holding struct {
	account    string
	instrument string
	parts      []part
}

// part is the units held in one portfolio ("" for none).
type part struct {
	portfolio string
	units     decimal.Decimal
}

// total is the units the account holds.
func (h holding) total() decimal.Decimal {
	t := decimal.Zero
	for _, p := range h.parts {
		t = t.Add(p.units)
	}
	return t
}

// holdings is what each account holds of the series code at the end of date, in the order of their ids: none,
// without asking, on a date outside the series' span. An error says that two instruments have its code.
func (r *payRun) holdings(code, date string) ([]holding, error) {
	if !r.mayHold(code, date) {
		return nil, nil
	}
	ps, err := r.positions(date)
	if err != nil {
		return nil, err
	}
	var out []holding
	instrument := ""
	for _, p := range ps {
		if p.Symbol != code || !p.Quantity.IsPositive() {
			continue
		}
		if instrument != "" && !strings.EqualFold(instrument, p.InstrumentID) {
			return nil, fmt.Errorf("two instruments have its code, %s", code)
		}
		instrument = p.InstrumentID
		if len(out) == 0 || out[len(out)-1].account != p.AccountID {
			out = append(out, holding{account: p.AccountID, instrument: p.InstrumentID})
		}
		h := &out[len(out)-1]
		h.parts = append(h.parts, part{portfolio: p.PortfolioID, units: p.Quantity})
	}
	slices.SortStableFunc(out, func(a, b holding) int { return cmp.Compare(a.account, b.account) })
	return out, nil
}

// series converges the rows of the series code: each coupon whose record date is on or before today, and its
// redemption once its record date is. A series whose schedule cannot be read, whose periods leave a gap or overlap,
// or whose converge fails, is noted, and its rows stay as they were. An error is the core's.
func (r *payRun) series(code string) error {
	var x Series
	found, err := r.s.get(colSeries, code, &x)
	switch {
	case err != nil:
		return err
	case !found:
		r.fail(code, nil, "it is not in the catalogue")
		return nil
	case !x.Supported:
		r.fail(code, &x, "its type, "+typeLabel(x.Type)+", is not supported yet")
		return nil
	}
	minor, err := minorUnit(x)
	if err != nil {
		r.fail(code, &x, err.Error())
		return nil
	}
	sc, err := scheduleOf(r.s, x)
	if err == nil {
		err = sc.contiguous()
	}
	if err != nil {
		r.fail(code, &x, err.Error())
		return nil
	}
	var amounts map[string]*decimal.Decimal // the amount per unit of ÁKK or the offering, by coupon date
	if fromAKK(x.Type) {
		var t Terms
		if _, err := r.s.get(colTerms, x.Code, &t); err != nil {
			return err
		}
		amounts = t.amounts()
	}
	prefix := payPrefix + x.Code + "/"
	var all []sdk.Expected
	for _, p := range sc.periods {
		if p.rate == nil || !p.end.After(sc.issue) || p.end.After(sc.maturity) {
			continue // a rate pending pays nothing yet
		}
		record := recordDate(p.end)
		if record.Format(time.DateOnly) > r.today {
			break
		}
		end := sourceEnd(sc, p)
		u := perUnit(sc, p, amounts[p.end.Format(time.DateOnly)])
		hs, err := r.holdings(x.Code, record.Format(time.DateOnly))
		if err != nil {
			r.fail(code, &x, err.Error())
			return nil
		}
		reinvest := x.Type == MAPPlusz && p.end.Before(sc.maturity)
		rows := r.unblocked(couponRows(x, minor, sc, p, end, u, reinvest, hs))
		if reinvest {
			// The units it buys earn the coupons after it: converge it before the next one's holdings are read.
			c, err := r.l.converge(prefix+end+"/", rows)
			if err != nil {
				return r.convergeFailed(code, &x, err)
			}
			r.cur.Converged.Created += c.Created
			r.cur.Converged.Updated += c.Updated
			r.cur.Converged.Deleted += c.Deleted
			if c.Created+c.Updated+c.Deleted > 0 {
				clear(r.cache)
				// The units it bought may be held after the span the core gave at the start of the call, such as
				// when the owner sold everything between the record date and the payment.
				if sp, ok := r.spans[x.Code]; ok {
					r.spans[x.Code] = span{first: sp.first, last: r.today}
				}
			}
		}
		all = append(all, rows...)
	}
	maturity := Roll(sc.maturity)
	if recordDate(sc.maturity).Format(time.DateOnly) <= r.today {
		hs, err := r.holdings(x.Code, maturity.AddDate(0, 0, -1).Format(time.DateOnly))
		if err != nil {
			r.fail(code, &x, err.Error())
			return nil
		}
		all = append(all, r.unblocked(redemptionRows(x, minor, maturity, hs))...)
	}
	c, err := r.l.converge(prefix, all)
	if err != nil {
		return r.convergeFailed(code, &x, err)
	}
	r.cur.Series++
	sum := &r.cur.Converged
	sum.Created += c.Created
	sum.Updated += c.Updated
	sum.Deleted += c.Deleted
	sum.Edited += c.Edited
	sum.DeletedByOwner += c.DeletedByOwner
	sum.NotYet += c.NotYet
	sum.Refused = append(sum.Refused, c.Refused...)
	if c.Created+c.Updated+c.Deleted > 0 {
		clear(r.cache)
	}
	return nil
}

// sourceEnd is the end of p as its source gives it, for its rows' keys: ÁKK's coupon date, or the rate feed's
// validTo, the day before the coupon date.
func sourceEnd(sc schedule, p period) string {
	if fromAKK(sc.typ) {
		return p.end.Format(time.DateOnly)
	}
	return p.end.AddDate(0, 0, -1).Format(time.DateOnly)
}

// couponRate is the coupon of p in % of face, as the terms of its type count it and round it to the type's
// rateDecimals:
//
//   - Act/360: the annual rate × the period's days ÷ 360, from the issue date for the first period;
//   - Act/Act: the annual rate × the period's months ÷ 12 for a regular period; for a broken first one, that over each
//     notional regular period it spans back from its coupon date, × the days it holds of it ÷ the days of it (the
//     terms' gp = ga + ga × (dt1 − d0) ÷ (dt1 − dt0) for a long one, ga × (d1 − d0) ÷ (d1 − dt1) for a short one).
func couponRate(sc schedule, p period) decimal.Decimal {
	start := later(p.start, sc.issue) // the rate feed's first period starts a day or a few before the issue
	rate := *p.rate
	if sc.conv.dayCount == act360 {
		return rate.Mul(decimal.NewFromInt(days(start, p.end))).DivRound(decimal.NewFromInt(360), 20).
			Round(sc.conv.rateDecimals)
	}
	sum := decimal.Zero
	hi := p.end
	for k := 1; hi.After(start); k++ {
		lo := addMonths(p.end, -k*p.months)
		if from := later(lo, start); hi.After(from) {
			sum = sum.Add(rate.Mul(decimal.NewFromInt(int64(p.months)*days(from, hi))).
				DivRound(decimal.NewFromInt(12*days(lo, hi)), 20))
		}
		hi = lo
	}
	return sum.Round(sc.conv.rateDecimals)
}

// perUnit is the coupon of p per unit of face (1 Ft or 1 EUR), to the type's unitDecimals: ÁKK's amount when it gives
// one, else the coupon rate's.
func perUnit(sc schedule, p period, akk *decimal.Decimal) decimal.Decimal {
	if akk != nil {
		return akk.Round(sc.conv.unitDecimals)
	}
	return couponRate(sc, p).Shift(-2).Round(sc.conv.unitDecimals)
}

// payKey is the key of a row the coupons job posts.
func payKey(code, end, what, account, portfolio string) string {
	return payPrefix + code + "/" + end + "/" + what + "/" + account + "/" + cmp.Or(portfolio, "-")
}

// couponRows is the rows of the coupon of p, paid per unit u, to the holdings hs at its record date: per account, its
// amount on its total units, rounded to minor, the decimals of its currency (minorUnit), split across its portfolios;
// each part an income row, and when reinvest, a buy of new units for it at par.
func couponRows(x Series, minor int32, sc schedule, p period, end string, u decimal.Decimal, reinvest bool,
	hs []holding) []sdk.Expected {
	paid := Roll(p.end).Format(time.DateOnly)
	var out []sdk.Expected
	for _, h := range hs {
		amount := u.Mul(h.total()).Round(minor)
		parts := split(amount, minor, h.parts)
		for i, pt := range h.parts {
			if !parts[i].IsPositive() {
				continue
			}
			out = append(out, sdk.Expected{Key: payKey(x.Code, end, "coupon", h.account, pt.portfolio),
				Transaction: sdk.NewTransaction{Type: "income", AccountID: h.account, PortfolioID: pt.portfolio,
					Date: paid, InstrumentID: h.instrument, Amount: &sdk.Money{Amount: parts[i], Currency: x.Currency},
					Settlement: "cash"}})
		}
		if !reinvest {
			continue
		}
		for i, pt := range h.parts {
			if !parts[i].IsPositive() {
				continue
			}
			units, price := parts[i], decimal.NewFromInt(1)
			out = append(out, sdk.Expected{Key: payKey(x.Code, end, "reinvest", h.account, pt.portfolio),
				Transaction: sdk.NewTransaction{Type: "buy", AccountID: h.account, PortfolioID: pt.portfolio,
					Date: paid, InstrumentID: h.instrument, Quantity: &units, Price: &price,
					Amount: &sdk.Money{Amount: parts[i], Currency: x.Currency}, Settlement: "cash"}})
		}
	}
	return out
}

// redemptionRows is the redemption of x on paid, its rolled maturity date, of the units hs each account holds the day
// before: a sell of the units of each portfolio at par, for the account's amount, rounded to minor, the decimals of its
// currency, split across its portfolios.
func redemptionRows(x Series, minor int32, paid time.Time, hs []holding) []sdk.Expected {
	var out []sdk.Expected
	for _, h := range hs {
		parts := split(h.total().Round(minor), minor, h.parts)
		for i, pt := range h.parts {
			units, price := pt.units, decimal.NewFromInt(1)
			out = append(out, sdk.Expected{Key: payKey(x.Code, x.Maturity, "redemption", h.account, pt.portfolio),
				Transaction: sdk.NewTransaction{Type: "sell", AccountID: h.account, PortfolioID: pt.portfolio,
					Date: paid.Format(time.DateOnly), InstrumentID: h.instrument,
					Quantity: &units, Price: &price, Amount: &sdk.Money{Amount: parts[i], Currency: x.Currency},
					Settlement: "cash"}})
		}
	}
	return out
}

// split is amount, in a currency of minor decimals, split across parts by their units, by largest remainder: each
// part gets its share's whole minor units, and the minor units left go one each to the parts with the largest
// remainders, the first of equal ones first. The parts add up to amount.
func split(amount decimal.Decimal, minor int32, parts []part) []decimal.Decimal {
	out := make([]decimal.Decimal, len(parts))
	units := amount.Shift(minor) // whole minor units
	total := decimal.Zero
	for _, p := range parts {
		total = total.Add(p.units)
	}
	if !total.IsPositive() {
		return out
	}
	rem := make([]decimal.Decimal, len(parts))
	left := units
	for i, p := range parts {
		// units × p.units = total × q + r: q is the part's whole minor units, r ÷ total its remainder.
		out[i], rem[i] = units.Mul(p.units).QuoRem(total, 0)
		left = left.Sub(out[i])
	}
	order := make([]int, len(parts))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return rem[b].Cmp(rem[a]) })
	for k := 0; left.IsPositive() && k < len(order); k++ {
		out[order[k]] = out[order[k]].Add(decimal.NewFromInt(1))
		left = left.Sub(decimal.NewFromInt(1))
	}
	for i := range out {
		out[i] = out[i].Shift(-minor)
	}
	return out
}

// unblocked is rows without those whose create the owner's edit blocks: once the owner
// edited a row of a series, period and account, such as moving a coupon to another portfolio, the plugin creates no
// other row of that coupon and account beside it. Its rows that are posted are still kept right.
func (r *payRun) unblocked(rows []sdk.Expected) []sdk.Expected {
	blocked := map[string]bool{}
	for key := range r.edited {
		if g, ok := group(key); ok {
			blocked[g] = true
		}
	}
	return slices.DeleteFunc(rows, func(e sdk.Expected) bool {
		g, _ := group(e.Key)
		return blocked[g] && !r.posted[e.Key]
	})
}

// group is the series, period, kind and account of a posted row's key: the key without its portfolio.
func group(key string) (string, bool) {
	if !strings.HasPrefix(key, payPrefix) {
		return "", false
	}
	i := strings.LastIndex(key, "/")
	return key[:i], true
}

// paySummary is the summary of a run that did cur.
func paySummary(cur payCursor) string {
	if cur.Series == 0 && len(cur.Failed) == 0 {
		return "No MÁK bonds held: nothing to post."
	}
	// A refusal's reason is a sentence, which ends the converge function's summary with its full stop.
	s := fmt.Sprintf("Coupons and redemptions of %d series: %s.", cur.Series,
		strings.TrimSuffix(cur.Converged.Summary(), "."))
	if len(cur.Failed) > 0 {
		var why []string
		for _, name := range slices.Sorted(maps.Keys(cur.Failed)) {
			why = append(why, name+" ("+cur.Failed[name]+")")
		}
		s += " Not posted, their rows left as they were, and tried again next run: " + few(why) + "."
	}
	return s
}
