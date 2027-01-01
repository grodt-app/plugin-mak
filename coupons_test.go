package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
)

// TestCouponAgreesWithAKK is the check of the coupon amount per unit (couponRate, perUnit) against ÁKK's: for every
// coupon of every supported series of the recorded catalogue whose rate is known, the amount the plugin computes from
// its stored periods must be ÁKK's interestPayed for that coupon date. FixMÁP and MÁP Plusz are checked against
// testdata/akk, the cash flows their periods come from, with their stored amounts set aside; PMÁP, BMÁP, EMÁP and
// PEMÁP against testdata/akk-floating, ÁKK's cash flows of the same series recorded on 2026-11-23, whose periods the
// plugin takes from MÁK's rate feed instead. Where the offering states another amount than ÁKK's (offering, the 13
// N-series), the computed amount must be the offering's.
func TestCouponAgreesWithAKK(t *testing.T) {
	m := stored(t)
	list, err := all[Series](m, colSeries, query{})
	if err != nil {
		t.Fatal(err)
	}
	checked, offerings, perThousand := map[string]int{}, 0, 0
	for _, x := range list {
		if !x.Supported || x.Type == DKJ {
			continue
		}
		sc, err := scheduleOf(m, x)
		if err != nil {
			t.Errorf("%s %s: %v", x.Type, x.Name, err)
			continue
		}
		var akkTerms Terms
		if fromAKK(x.Type) {
			if _, err := m.get(colTerms, x.Code, &akkTerms); err != nil {
				t.Fatal(err)
			}
		} else {
			akkTerms = cashflowFile(t, filepath.Join("testdata", "akk-floating", x.Code+".json"), x.Code)
		}
		paid := map[string]TermPeriod{}
		for _, p := range akkTerms.Periods {
			paid[p.End] = p
		}
		for _, p := range sc.periods {
			if p.rate == nil || !p.end.After(sc.issue) {
				continue
			}
			end := p.end.Format(time.DateOnly)
			a, ok := paid[end]
			if !ok || a.Paid == nil {
				if !fromAKK(x.Type) && p.end.Before(mustDay(t, "2026-11-23")) {
					t.Errorf("%s %s: ÁKK pays no coupon on %s", x.Type, x.Name, end)
				}
				continue
			}
			want := *akkTerms.amounts()[end]
			if !want.Equal(*a.Paid) {
				offerings++
			}
			if want.GreaterThanOrEqual(decimal.NewFromInt(1)) {
				// ÁKK gives the coupons of the PMÁP series of 2022 per 1,000 Ft of face: 77.2 is 7.72 %.
				want = want.Shift(-3)
				perThousand++
			}
			if halfYears[x.Code][end] {
				// Its first two half-years end on 2023-03-01, for a 29 February 2023 that does not exist, and on
				// 2023-08-29: not whole months apart, so the plugin counts them as broken periods (1.76 %, 1.98 %),
				// where ÁKK pays them as regular ones, 3.5 % ÷ 2 and 4 % ÷ 2. For a MÁP Plusz the coupons job pays
				// ÁKK's amount, so only this computation, which it does not use, differs.
				if got := perUnit(sc, p, nil); got.Equal(want) {
					t.Errorf("%s %s, coupon of %s: now agrees with ÁKK; take it out of halfYears", x.Type, x.Name, end)
				}
				continue
			}
			if got := perUnit(sc, p, nil); !got.Equal(want) {
				t.Errorf("%s %s (%s), coupon of %s at %s %%: %s per unit, ÁKK's %s (rate %s %%)", x.Type, x.Name,
					x.Code, end, p.rate, got, want, couponRate(sc, p))
			}
			checked[x.Type]++
		}
	}
	for _, typ := range []string{FixMAP, PMAP, BMAP, EMAP, PEMAP, MAPPlusz} {
		t.Logf("%s: %d coupons checked", typ, checked[typ])
		if checked[typ] == 0 {
			t.Errorf("no %s coupon checked", typ)
		}
	}
	if offerings == 0 {
		t.Error("no coupon of the 13 N-series checked against its offering")
	}
	if perThousand != 20 {
		t.Errorf("%d coupons given per 1,000 Ft, want 20", perThousand)
	}
}

// halfYears are the coupons whose computed amount differs from ÁKK's, by series code and coupon date.
var halfYears = map[string]map[string]bool{"N270829": {"2023-03-01": true, "2023-08-29": true}}

// cashflowFile is the schedule of the series code in ÁKK's recorded answer path.
func cashflowFile(t *testing.T, path, code string) Terms {
	t.Helper()
	var answer struct {
		Data []cashflowRow `json:"data"`
	}
	if err := json.Unmarshal(mustRead(t, path), &answer); err != nil {
		t.Fatal(err)
	}
	terms, err := readCashflow(code, answer.Data)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return terms
}

func num(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// books is the owner's ledger as the core keeps it, in memory, with the SDK's converge function's rules: the owner's
// rows and the plugin's, the plugin's rows the owner edited or deleted, and a refusal to give a write of a key.
type books struct {
	t       *testing.T
	day     string
	rows    []row
	deleted map[string]bool   // keys of the plugin's rows the owner deleted
	refuse  map[string]string // the reason the core refuses a write of the row with the key
	fail    map[string]error  // the error a converge under a prefix that starts with the key fails with
	seq     int
	asked   []string // the dates positions were asked for
	// refused refuses every batch (commit, sell_test.go); enqueued is the jobs enqueued, enqueueErr what enqueuing
	// fails with.
	refused    *sdk.Refusal
	enqueued   []string
	enqueueErr error
}

// row is a transaction of the ledger: the plugin's when Key is set.
type row struct{ sdk.Transaction }

func newBooks(t *testing.T, today string) *books {
	return &books{t: t, day: today, deleted: map[string]bool{}, refuse: map[string]string{}, fail: map[string]error{}}
}

func (b *books) today() (string, error) { return b.day, nil }

// instrument is the id of the instrument of the series code: the code in lower case, as an id is compared.
func instrument(code string) string { return "inst-" + code }

func (b *books) positions(date string) ([]sdk.OpenPosition, error) {
	b.asked = append(b.asked, date)
	date = min(date, b.day) // a date after today answers today's positions
	type at struct{ instrument, account, portfolio string }
	units := map[at]decimal.Decimal{}
	for _, r := range b.rows {
		if r.Date > date || r.InstrumentID == "" || r.Quantity == nil {
			continue
		}
		k := at{r.InstrumentID, r.AccountID, r.PortfolioID}
		switch r.Type {
		case "buy":
			units[k] = units[k].Add(*r.Quantity)
		case "sell":
			units[k] = units[k].Sub(*r.Quantity)
		}
	}
	var out []sdk.OpenPosition
	for k, q := range units {
		if q.IsPositive() {
			out = append(out, sdk.OpenPosition{Position: sdk.Position{InstrumentID: k.instrument,
				Symbol: strings.TrimPrefix(k.instrument, "inst-"), AccountID: k.account, PortfolioID: k.portfolio},
				Quantity: q})
		}
	}
	slices.SortFunc(out, func(a, b sdk.OpenPosition) int {
		return cmp.Or(cmp.Compare(a.InstrumentID, b.InstrumentID), cmp.Compare(a.AccountID, b.AccountID),
			cmp.Compare(a.PortfolioID, b.PortfolioID))
	})
	return out, nil
}

func (b *books) own() ([]sdk.Transaction, error) {
	var out []sdk.Transaction
	for _, r := range b.rows {
		if r.Key != "" {
			out = append(out, r.Transaction)
		}
	}
	slices.SortStableFunc(out, func(a, b sdk.Transaction) int { return cmp.Compare(b.Date, a.Date) })
	return out, nil
}

// held is the SDK's Call.HeldInstruments, from the ledger's buys and sells: each instrument ever bought, with the date
// of its first buy and, once no units are left, of its last sale; by symbol.
func (b *books) held() ([]sdk.HeldInstrument, error) {
	spans := map[string]*sdk.HeldInstrument{}
	units := map[string]decimal.Decimal{}
	for _, r := range b.rows {
		if r.InstrumentID == "" || r.Quantity == nil {
			continue
		}
		h := spans[r.InstrumentID]
		if h == nil {
			h = &sdk.HeldInstrument{InstrumentID: r.InstrumentID, Kind: "hu-gov-bond",
				Symbol: strings.TrimPrefix(r.InstrumentID, "inst-")}
			spans[r.InstrumentID] = h
		}
		switch r.Type {
		case "buy":
			h.FirstHeld = cmp.Or(min(h.FirstHeld, r.Date), r.Date)
			units[r.InstrumentID] = units[r.InstrumentID].Add(*r.Quantity)
		case "sell":
			h.LastHeld = max(h.LastHeld, r.Date)
			units[r.InstrumentID] = units[r.InstrumentID].Sub(*r.Quantity)
		}
	}
	var out []sdk.HeldInstrument
	for id, h := range spans {
		if h.FirstHeld == "" {
			continue // never bought
		}
		if units[id].IsPositive() {
			h.LastHeld = ""
		}
		out = append(out, *h)
	}
	slices.SortFunc(out, func(a, b sdk.HeldInstrument) int { return cmp.Compare(a.Symbol, b.Symbol) })
	return out, nil
}

// converge is the SDK's Call.Converge, by its rules: creates, then updates, then deletes; a row the owner edited is
// left as it is, one the owner deleted stays deleted, one dated after today is not yet, and a refused write is left
// undone and reported.
func (b *books) converge(prefix string, expected []sdk.Expected) (sdk.Converged, error) {
	var out sdk.Converged
	for p, err := range b.fail {
		if strings.HasPrefix(prefix, p) {
			return out, err
		}
	}
	seen := map[string]bool{}
	for _, e := range expected {
		if !strings.HasPrefix(e.Key, prefix) || seen[e.Key] {
			b.t.Fatalf("converge %q: the key %q", prefix, e.Key)
		}
		seen[e.Key] = true
		t := e.Transaction
		if t.Amount == nil || t.Settlement != "cash" || t.InstrumentID == "" || t.AccountID == "" ||
			(t.Type == "income") != (t.Quantity == nil) || len(e.Key) > 255 {
			b.t.Fatalf("converge %q: the row %q: %+v", prefix, e.Key, t)
		}
	}
	posted := map[string]int{}
	for i, r := range b.rows {
		if strings.HasPrefix(r.Key, prefix) {
			posted[r.Key] = i
			if r.UserModified {
				out.Edited++
			}
		}
	}
	refused := func(key, write string) bool {
		if why, ok := b.refuse[key]; ok {
			out.Refused = append(out.Refused, sdk.RefusedRow{Key: key, Write: write, Code: "insufficient_cash", Reason: why})
			return true
		}
		return false
	}
	due := map[string]bool{}
	for _, e := range expected {
		if e.Transaction.Date > b.day {
			out.NotYet++
			continue
		}
		due[e.Key] = true
		i, found := posted[e.Key]
		switch {
		case !found && b.deleted[e.Key]:
			out.DeletedByOwner++
		case !found:
			if !refused(e.Key, "create") {
				b.seq++
				b.rows = append(b.rows, row{transaction(fmt.Sprint("t", b.seq), e.Key, e.Transaction)})
				out.Created++
			}
		case !b.rows[i].UserModified && differs(e.Transaction, b.rows[i].Transaction):
			if !refused(e.Key, "update") {
				b.rows[i].Transaction = transaction(b.rows[i].ID, e.Key, e.Transaction)
				out.Updated++
			}
		}
	}
	b.rows = slices.DeleteFunc(b.rows, func(r row) bool {
		if !strings.HasPrefix(r.Key, prefix) || due[r.Key] || r.UserModified || refused(r.Key, "delete") {
			return false
		}
		out.Deleted++
		return true
	})
	return out, nil
}

// transaction is t as the core keeps it, with its id and key.
func transaction(id, key string, t sdk.NewTransaction) sdk.Transaction {
	return sdk.Transaction{ID: id, Key: key, Type: t.Type, AccountID: t.AccountID, PortfolioID: t.PortfolioID,
		Date: t.Date, InstrumentID: t.InstrumentID, Quantity: t.Quantity, Price: t.Price, Fees: t.Fees,
		Amount: *t.Amount, Settlement: t.Settlement, Note: strings.TrimSpace(t.Note)}
}

// differs says whether updating p to e changes it, as the SDK's converge function compares them.
func differs(e sdk.NewTransaction, p sdk.Transaction) bool {
	same := func(a, b *decimal.Decimal) bool { return a == nil && b == nil || a != nil && b != nil && a.Equal(*b) }
	return e.Type != p.Type || e.Date != p.Date || strings.TrimSpace(e.Note) != p.Note || e.AccountID != p.AccountID ||
		e.PortfolioID != p.PortfolioID || e.InstrumentID != p.InstrumentID || !same(e.Quantity, p.Quantity) ||
		!same(e.Price, p.Price) || !same(e.Fees, p.Fees) || !e.Amount.Amount.Equal(p.Amount.Amount) ||
		e.Amount.Currency != p.Amount.Currency || e.Settlement != p.Settlement
}

// transact records the owner's buy or sell of face units of the series code, in account and portfolio, on date.
func (b *books) transact(typ, code, account, portfolio, date, face string) {
	q := num(face)
	b.seq++
	b.rows = append(b.rows, row{sdk.Transaction{ID: fmt.Sprint("t", b.seq), Type: typ, AccountID: account,
		PortfolioID: portfolio, Date: date, InstrumentID: instrument(code), Quantity: &q}})
}

// buy records the plugin's buy of the series code, as the action buy writes it, under its key.
func (b *books) buy(code, account, portfolio, date, face string) {
	b.transact("buy", code, account, portfolio, date, face)
	b.rows[len(b.rows)-1].Key = buyKey(code, fmt.Sprint("flow", b.seq))
}

// edit edits the plugin's row under key as the owner, with change.
func (b *books) edit(key string, change func(t *sdk.Transaction)) {
	for i := range b.rows {
		if b.rows[i].Key == key {
			change(&b.rows[i].Transaction)
			b.rows[i].UserModified = true
			return
		}
	}
	b.t.Fatalf("no row %s", key)
}

// remove deletes the plugin's row under key as the owner.
func (b *books) remove(key string) {
	n := len(b.rows)
	b.rows = slices.DeleteFunc(b.rows, func(r row) bool { return r.Key == key })
	if len(b.rows) == n {
		b.t.Fatalf("no row %s", key)
	}
	b.deleted[key] = true
}

// posted is the plugin's rows the coupons job posted, one line each, in the order of their date and key: the date,
// the type, the account and portfolio, the units for a buy or a sell, the amount, and "edited" for one the owner
// edited.
func (b *books) posted() []string {
	var rows []row
	for _, r := range b.rows {
		if strings.HasPrefix(r.Key, payPrefix) {
			rows = append(rows, r)
		}
	}
	slices.SortFunc(rows, func(a, b row) int { return cmp.Or(cmp.Compare(a.Date, b.Date), cmp.Compare(a.Key, b.Key)) })
	var out []string
	for _, r := range rows {
		line := fmt.Sprintf("%s %s %s/%s", r.Date, r.Type, r.AccountID, cmp.Or(r.PortfolioID, "-"))
		if r.Quantity != nil {
			line += " " + r.Quantity.String() + " at " + r.Price.String()
		}
		line += " " + r.Amount.Amount.String() + " " + r.Amount.Currency
		if r.UserModified {
			line += " edited"
		}
		out = append(out, line)
	}
	return out
}

// runPay runs the coupons job on m and b to its end, as the core calls it, and returns its summary.
func runPay(t *testing.T, m *memory, b *books) string {
	t.Helper()
	var cur payCursor
	for range 10 {
		next, done, summary, err := pay(context.Background(), m, b, cur)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			return summary
		}
		raw, err := json.Marshal(next)
		if err != nil {
			t.Fatal(err)
		}
		cur = payCursor{}
		if err := json.Unmarshal(raw, &cur); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("the run did not end in 10 calls")
	return ""
}

func checkLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got  %s\n want %s", what, strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
}

// TestCouponsPerType posts one holding of each type, from the recorded catalogue, and checks its rows against amounts
// worked by hand from the terms: the coupon rate of the period, per unit of face, × the units, rounded to the
// currency's minor unit; dated on the period's end rolled to a business day.
func TestCouponsPerType(t *testing.T) {
	m := stored(t)
	for _, tt := range []struct {
		name, code, bought, face, today string
		want                            []string
	}{
		{"FixMÁP 2027/Q3: a long first quarter, 1.75 % + 1.75 % × 20 ÷ 91 = 2.13 %, then 7 % ÷ 4", "A270722Q24",
			"2024-07-02", "1000000", "2025-05-01", []string{
				"2024-10-22 income acc-1/pf-a 21300 HUF",
				"2025-01-22 income acc-1/pf-a 17500 HUF",
				"2025-04-22 income acc-1/pf-a 17500 HUF", // E-2 is 2025-04-16: Good Friday and Easter Monday between
			}},
		{"PMÁP 2032/J: a long first year, 7.9 % + 7.9 % × 74 ÷ 366 = 9.50 %, then 4.2 %", "A320422J24",
			"2024-02-08", "1000000", "2026-05-01", []string{
				"2025-04-22 income acc-1/pf-a 95000 HUF",
				"2026-04-22 income acc-1/pf-a 42000 HUF",
			}},
		{"BMÁP 2028/R: Act/360, 7.25 % × 86 ÷ 360 = 1.73 %, 7.57 % × 92 ÷ 360 = 1.93 %", "A280824R25",
			"2025-02-27", "1000000", "2025-09-01", []string{
				"2025-05-26 income acc-1/pf-a 17300 HUF", // 2025-05-24 is a Saturday
				"2025-08-25 income acc-1/pf-a 19300 HUF",
			}},
		{"EMÁP 2027/U_EUR: Act/360 to 0.001 %, 1,333 × 0.0104 = 13.8632, 1,333 × 0.00948 = 12.63684", "C270922U24",
			"2024-03-19", "1333", "2024-10-01", []string{
				"2024-06-24 income acc-1/pf-a 13.86 EUR",
				"2024-09-23 income acc-1/pf-a 12.64 EUR",
			}},
		{"PEMÁP 2028/X_EUR: a long first year, 3.1 % + 3.1 % × 6 ÷ 365 = 3.15 %, then 8.9 %", "C280223X22",
			"2022-02-17", "10000", "2024-03-01", []string{
				"2023-02-23 income acc-1/pf-a 315 EUR",
				"2024-02-23 income acc-1/pf-a 890 EUR",
			}},
		{"DKJ D261223: no coupon, redeemed at par", "D261223",
			"2026-01-05", "1000000", "2027-01-05", []string{
				"2026-12-23 sell acc-1/pf-a 1000000 at 1 1000000 HUF",
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBooks(t, tt.today)
			b.buy(tt.code, "acc-1", "pf-a", tt.bought, tt.face)
			runPay(t, m, b)
			checkLines(t, "posted", b.posted(), tt.want)
		})
	}
}

// TestTheRecordDateHolderGetsTheCoupon: the coupon of FixMÁP 2027/Q3 paid on Wednesday
// 2025-01-22 goes to the holder at the close of its record date, Monday 2025-01-20 (E-2). The old rule counted the
// holder at the end of the payment day: a buy on it took the coupon, a sale on it lost the whole coupon.
func TestTheRecordDateHolderGetsTheCoupon(t *testing.T) {
	m := stored(t)
	for _, tt := range []struct {
		name, typ, date string
		first           bool   // the transaction is the first buy
		want, old       string // the coupon, "" for none; and that of the old rule
	}{
		{"a buy on E-2 gets it", "buy", "2025-01-20", false, "35000", "35000"},
		{"a buy on E-1 does not", "buy", "2025-01-21", false, "17500", "17500"},
		{"a buy on the payment day does not", "buy", "2025-01-22", false, "17500", "35000"},
		{"a first buy on the payment day gets none", "buy", "2025-01-22", true, "", ""},
		{"a sale on E-2 sells it", "sell", "2025-01-20", false, "8750", "8750"},
		{"a sale on E-1 keeps it", "sell", "2025-01-21", false, "17500", "17500"},
		{"a sale on the payment day keeps it", "sell", "2025-01-22", false, "17500", "8750"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBooks(t, "2025-02-01")
			if !tt.first {
				b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
			}
			face := map[string]string{"buy": "1000000", "sell": "500000"}[tt.typ]
			b.transact(tt.typ, "A270722Q24", "acc-1", "pf-a", tt.date, face)
			runPay(t, m, b)
			var want []string
			if tt.want != "" {
				want = []string{"2025-01-22 income acc-1/pf-a " + tt.want + " HUF"}
			}
			checkLines(t, "posted", b.posted(), want)
			if tt.date == "2025-01-22" && tt.old == tt.want && tt.want != "" {
				t.Error("the case does not tell the rules apart")
			}
		})
	}
}

// TestCouponsAreRoundedToTheMinorUnit: every currency is rounded to its minor unit, half away
// from zero, on the account's total; the old rule left euros unrounded. A half is rounded up, never to even.
func TestCouponsAreRoundedToTheMinorUnit(t *testing.T) {
	m := stored(t)
	for _, tt := range []struct {
		name, code, bought, face, today, want, old string
	}{
		{"EMÁP: 1,333 EUR × 0.00948 = 12.63684 EUR", "C270922U24", "2024-07-01", "1333", "2024-10-01",
			"2024-09-23 income acc-1/pf-a 12.64 EUR", "12.63684"},
		{"PEMÁP: 30 EUR × 0.0315 = 0.945 EUR, a half", "C280223X22", "2022-02-17", "30", "2023-03-01",
			"2023-02-23 income acc-1/pf-a 0.95 EUR", "0.945"},
		{"FixMÁP: 600 Ft × 0.0175 = 10.5 Ft, a half", "A270722Q24", "2024-11-01", "600", "2025-02-01",
			"2025-01-22 income acc-1/pf-a 11 HUF", "11"},
		{"FixMÁP: 1,000,030 Ft × 0.0175 = 17,500.525 Ft", "A270722Q24", "2024-11-01", "1000030", "2025-02-01",
			"2025-01-22 income acc-1/pf-a 17501 HUF", "17501"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBooks(t, tt.today)
			b.buy(tt.code, "acc-1", "pf-a", tt.bought, tt.face)
			runPay(t, m, b)
			checkLines(t, "posted", b.posted(), []string{tt.want})
			if strings.HasSuffix(tt.want, "EUR") && strings.Contains(tt.want, " "+tt.old+" ") {
				t.Error("the case does not tell the rules apart")
			}
		})
	}
}

// TestCouponsArePerAccount: a coupon is computed and rounded per account, on its total
// face, then split across its portfolios by largest remainder; each account of a portfolio gets its own. The old rule
// rounded per portfolio: 100,360 Ft × 1.75 % = 1,756.3 Ft twice is 3,512 Ft, where MÁK pays 3,513 Ft on 200,720 Ft.
func TestCouponsArePerAccount(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2025-02-01")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-01", "100360")
	b.buy("A270722Q24", "acc-1", "pf-b", "2024-11-01", "100360")
	b.buy("A270722Q24", "acc-2", "pf-a", "2024-11-01", "50000")
	runPay(t, m, b)
	checkLines(t, "posted", b.posted(), []string{
		"2025-01-22 income acc-1/pf-a 1757 HUF",
		"2025-01-22 income acc-1/pf-b 1756 HUF",
		"2025-01-22 income acc-2/pf-a 875 HUF",
	})
}

func TestSplitByLargestRemainder(t *testing.T) {
	for _, tt := range []struct {
		amount string
		minor  int32
		units  []string
		want   []string
	}{
		{"3513", 0, []string{"100360", "100360"}, []string{"1757", "1756"}}, // equal remainders: the first first
		{"10", 0, []string{"1", "1", "1"}, []string{"4", "3", "3"}},
		{"0.05", 2, []string{"1", "2"}, []string{"0.02", "0.03"}},       // 1.67 and 3.33 cents
		{"100", 0, []string{"1", "2", "7"}, []string{"10", "20", "70"}}, // exact
		{"1001", 0, []string{"3", "3", "4"}, []string{"300", "300", "401"}},
		{"7", 0, []string{"0.5", "0.25", "0.25"}, []string{"3", "2", "2"}}, // 3.5, 1.75, 1.75: .75 before .5
		{"0", 0, []string{"1", "1"}, []string{"0", "0"}},
		{"17500", 0, []string{"1000000"}, []string{"17500"}},
	} {
		var parts []part
		for _, u := range tt.units {
			parts = append(parts, part{units: num(u)})
		}
		var got []string
		sum := decimal.Zero
		for _, p := range split(num(tt.amount), tt.minor, parts) {
			got = append(got, p.String())
			sum = sum.Add(p)
		}
		if !slices.Equal(got, tt.want) || !sum.Equal(num(tt.amount)) {
			t.Errorf("split(%s, %v) = %v, want %v", tt.amount, tt.units, got, tt.want)
		}
	}
}

// TestMAPPluszIsPaidInNewUnits holds MÁP Plusz N2026/48 from its issue to its maturity: each coupon before maturity is
// an income and a buy of as many new units at par, which earn the coupons after it; the last coupon is paid in cash,
// and every unit is redeemed at par. The amounts per unit are ÁKK's: 1.75 % and 2.00 % for the first two half-years,
// then the yearly steps 4.5 %, 5 %, 5.5 % and 6 %. The first run posts them right: it creates every row and updates
// none.
func TestMAPPluszIsPaidInNewUnits(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-12-05")
	b.buy("N261129", "acc-1", "pf-a", "2021-11-29", "1000000")
	summary := runPay(t, m, b)
	checkLines(t, "posted", b.posted(), []string{
		"2022-05-30 income acc-1/pf-a 17500 HUF", // 1,000,000 × 1.75 %; 2022-05-29 is a Sunday
		"2022-05-30 buy acc-1/pf-a 17500 at 1 17500 HUF",
		"2022-11-29 income acc-1/pf-a 20350 HUF", // 1,017,500 × 2 %
		"2022-11-29 buy acc-1/pf-a 20350 at 1 20350 HUF",
		"2023-11-29 income acc-1/pf-a 46703 HUF", // 1,037,850 × 4.5 % = 46,703.25
		"2023-11-29 buy acc-1/pf-a 46703 at 1 46703 HUF",
		"2024-11-29 income acc-1/pf-a 54228 HUF", // 1,084,553 × 5 % = 54,227.65
		"2024-11-29 buy acc-1/pf-a 54228 at 1 54228 HUF",
		"2025-12-01 income acc-1/pf-a 62633 HUF", // 1,138,781 × 5.5 % = 62,632.955; 2025-11-29 a Saturday
		"2025-12-01 buy acc-1/pf-a 62633 at 1 62633 HUF",
		"2026-11-30 income acc-1/pf-a 72085 HUF",              // 1,201,414 × 6 % = 72,084.84, in cash
		"2026-11-30 sell acc-1/pf-a 1201414 at 1 1201414 HUF", // every unit, at par
	})
	if !strings.HasPrefix(summary, "Coupons and redemptions of 1 series: 12 created, 0 updated, 0 deleted") {
		t.Errorf("summary: %s", summary)
	}
	if got := runPay(t, m, b); !strings.Contains(got, ": 0 created, 0 updated, 0 deleted") {
		t.Errorf("the second run: %s", got)
	}
}

// TestFloatingCouponsCountDays: a coupon is the period's rate by the type's day count, not
// the annual rate ÷ coupons a year, which the old rule paid for every period alike.
func TestFloatingCouponsCountDays(t *testing.T) {
	m := stored(t)
	for _, tt := range []struct {
		name, code, bought, face, today, want, old string
	}{
		{"BMÁP, Act/360: 7.25 % × 86 ÷ 360, not 7.25 % ÷ 4", "A280824R25", "2025-02-27", "1000000", "2025-06-01",
			"2025-05-26 income acc-1/pf-a 17300 HUF", "18125"},
		{"EMÁP, Act/360: 3.711 % × 92 ÷ 360, not 3.711 % ÷ 4", "C270922U24", "2024-07-01", "10000", "2024-10-01",
			"2024-09-23 income acc-1/pf-a 94.8 EUR", "92.775"},
		{"PMÁP, a long first year: 9.50 %, not 7.90 %", "A320422J24", "2024-02-08", "1000000", "2025-05-01",
			"2025-04-22 income acc-1/pf-a 95000 HUF", "79000"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBooks(t, tt.today)
			b.buy(tt.code, "acc-1", "pf-a", tt.bought, tt.face)
			runPay(t, m, b)
			checkLines(t, "posted", b.posted(), []string{tt.want})
		})
	}
}

// TestCouponsConverge runs the job again and again on a FixMÁP 2027/Q3 holding as the owner's ledger changes: a
// back-dated buy or sale corrects the posted coupons, a coupon the owner edited or deleted, a
// write the core refuses, and a coupon whose record date is past but whose payment is not.
func TestCouponsConverge(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2025-08-01")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	key := func(end string) string { return payKey("A270722Q24", end, "coupon", "acc-1", "pf-a") }
	step := func(name, summary string, want ...string) {
		t.Helper()
		got := runPay(t, m, b)
		if want := "Coupons and redemptions of 1 series: " + summary; got != want {
			t.Errorf("%s:\n got  %s\n want %s", name, got, want)
		}
		checkLines(t, name, b.posted(), want)
	}
	step("the first run", "3 created, 0 updated, 0 deleted, 0 left as edited, 0 left as deleted, 0 refused, 0 not yet.",
		"2025-01-22 income acc-1/pf-a 17500 HUF",
		"2025-04-22 income acc-1/pf-a 17500 HUF",
		"2025-07-22 income acc-1/pf-a 17500 HUF")
	step("running again", "0 created, 0 updated, 0 deleted, 0 left as edited, 0 left as deleted, 0 refused, 0 not yet.",
		"2025-01-22 income acc-1/pf-a 17500 HUF",
		"2025-04-22 income acc-1/pf-a 17500 HUF",
		"2025-07-22 income acc-1/pf-a 17500 HUF")

	// A back-dated buy or sale corrects a posted coupon.
	b.transact("buy", "A270722Q24", "acc-1", "pf-a", "2025-02-01", "1000000")
	step("a back-dated buy", "0 created, 2 updated, 0 deleted, 0 left as edited, 0 left as deleted, 0 refused, 0 not yet.",
		"2025-01-22 income acc-1/pf-a 17500 HUF",
		"2025-04-22 income acc-1/pf-a 35000 HUF",
		"2025-07-22 income acc-1/pf-a 35000 HUF")

	b.edit(key("2025-07-22"), func(t *sdk.Transaction) { t.Amount.Amount = num("34000") })
	b.transact("sell", "A270722Q24", "acc-1", "pf-a", "2025-03-01", "500000")
	step("a back-dated sale, and a coupon the owner edited",
		"0 created, 1 updated, 0 deleted, 1 left as edited, 0 left as deleted, 0 refused, 0 not yet.",
		"2025-01-22 income acc-1/pf-a 17500 HUF",
		"2025-04-22 income acc-1/pf-a 26250 HUF",
		"2025-07-22 income acc-1/pf-a 34000 HUF edited")

	b.remove(key("2025-04-22"))
	step("a coupon the owner deleted", "0 created, 0 updated, 0 deleted, 1 left as edited, 1 left as deleted, 0 refused, 0 not yet.",
		"2025-01-22 income acc-1/pf-a 17500 HUF",
		"2025-07-22 income acc-1/pf-a 34000 HUF edited")

	b.day = "2025-11-01"
	b.refuse[key("2025-10-22")] = "Not enough cash."
	step("a write the core refuses", "0 created, 0 updated, 0 deleted, 1 left as edited, 1 left as deleted, 1 refused, "+
		"0 not yet. Refused: the creation of pay/A270722Q24/2025-10-22/coupon/acc-1/pf-a: Not enough cash.",
		"2025-01-22 income acc-1/pf-a 17500 HUF",
		"2025-07-22 income acc-1/pf-a 34000 HUF edited")
	delete(b.refuse, key("2025-10-22"))
	step("tried again", "1 created, 0 updated, 0 deleted, 1 left as edited, 1 left as deleted, 0 refused, 0 not yet.",
		"2025-01-22 income acc-1/pf-a 17500 HUF",
		"2025-07-22 income acc-1/pf-a 34000 HUF edited",
		"2025-10-22 income acc-1/pf-a 26250 HUF")

	b.day = "2026-01-21" // the coupon of 2026-01-22 has its record date, 2026-01-20, behind it
	step("after the record date, before the payment", "0 created, 0 updated, 0 deleted, 1 left as edited, "+
		"1 left as deleted, 0 refused, 1 not yet.",
		"2025-01-22 income acc-1/pf-a 17500 HUF",
		"2025-07-22 income acc-1/pf-a 34000 HUF edited",
		"2025-10-22 income acc-1/pf-a 26250 HUF")
	b.day = "2026-01-22"
	step("on the payment day", "1 created, 0 updated, 0 deleted, 1 left as edited, 1 left as deleted, 0 refused, 0 not yet.",
		"2025-01-22 income acc-1/pf-a 17500 HUF",
		"2025-07-22 income acc-1/pf-a 34000 HUF edited",
		"2025-10-22 income acc-1/pf-a 26250 HUF",
		"2026-01-22 income acc-1/pf-a 26250 HUF")

	// Every unit sold, back-dated: the coupons after the sale go; the edited one stays.
	b.transact("sell", "A270722Q24", "acc-1", "pf-a", "2025-06-02", "1500000")
	step("a back-dated sale of everything", "0 created, 0 updated, 2 deleted, 1 left as edited, 1 left as deleted, "+
		"0 refused, 0 not yet.",
		"2025-01-22 income acc-1/pf-a 17500 HUF",
		"2025-07-22 income acc-1/pf-a 34000 HUF edited")
}

// TestAnEditedCouponIsNotDoubled: the owner moved a coupon to another portfolio, and then
// the holding too. The coupon is now expected under the other portfolio's key, beside the row the owner edited; the
// plugin creates no second coupon for the account and period.
func TestAnEditedCouponIsNotDoubled(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2025-02-01")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	runPay(t, m, b)
	b.edit(payKey("A270722Q24", "2025-01-22", "coupon", "acc-1", "pf-a"), func(t *sdk.Transaction) {
		t.PortfolioID = "pf-b"
	})
	for i := range b.rows {
		if strings.HasPrefix(b.rows[i].Key, buyPrefix) {
			b.rows[i].PortfolioID = "pf-b"
		}
	}
	got := runPay(t, m, b)
	checkLines(t, "posted", b.posted(), []string{"2025-01-22 income acc-1/pf-b 17500 HUF edited"})
	if !strings.Contains(got, ": 0 created, 0 updated, 0 deleted, 1 left as edited") {
		t.Errorf("summary: %s", got)
	}
}

// TestTheSeriesToPost finds the series to post: one sold before today, by the plugin's own buy; and one the owner
// bought and sold themselves, by the core's list of the series they ever held and by the positions at another series'
// record date.
func TestTheSeriesToPost(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2025-10-01")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	b.transact("sell", "A270722Q24", "acc-1", "pf-a", "2025-03-03", "1000000")
	b.buy("A271022Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	b.transact("buy", "A280824R25", "acc-2", "", "2025-02-27", "1000000")
	b.transact("sell", "A280824R25", "acc-2", "", "2025-09-01", "1000000")
	got := runPay(t, m, b)
	checkLines(t, "posted", b.posted(), []string{
		"2025-01-22 income acc-1/pf-a 17500 HUF", // 2027/Q3
		"2025-01-22 income acc-1/pf-a 19800 HUF", // 2027/Q4: its long first quarter, 1.98 %, all to the holder
		"2025-04-22 income acc-1/pf-a 16300 HUF",
		"2025-05-26 income acc-2/- 17300 HUF", // 2028/R
		"2025-07-22 income acc-1/pf-a 16300 HUF",
		"2025-08-25 income acc-2/- 19300 HUF",
	})
	if !strings.HasPrefix(got, "Coupons and redemptions of 3 series: 6 created") {
		t.Errorf("summary: %s", got)
	}
	if !slices.Contains(b.asked, "2025-01-20") {
		t.Errorf("positions asked for %v, not on the record date 2025-01-20", b.asked)
	}
}

// TestASeriesSoldBeforeTodayIsPosted: the owner bought BMÁP 2028/R and
// sold it themselves, both before today, and no other series' record date finds it. The core's list of the series
// the owner ever held does: its two coupons are posted. Positions are asked for only on the record dates it was held
// on, and today.
func TestASeriesSoldBeforeTodayIsPosted(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2025-10-01")
	b.transact("buy", "A280824R25", "acc-2", "", "2025-02-27", "1000000")
	b.transact("sell", "A280824R25", "acc-2", "", "2025-09-01", "1000000")
	got := runPay(t, m, b)
	checkLines(t, "posted", b.posted(), []string{
		"2025-05-26 income acc-2/- 17300 HUF",
		"2025-08-25 income acc-2/- 19300 HUF",
	})
	if !strings.HasPrefix(got, "Coupons and redemptions of 1 series: 2 created") {
		t.Errorf("summary: %s", got)
	}

	// Later, its record dates after the sale are not asked about.
	b.day, b.asked = "2026-06-01", nil
	got = runPay(t, m, b)
	if !strings.HasPrefix(got, "Coupons and redemptions of 1 series: 0 created, 0 updated, 0 deleted") {
		t.Errorf("the run later: %s", got)
	}
	checkLines(t, "positions asked for", b.asked, []string{"2026-06-01", "2025-05-22", "2025-08-21"})
}

// TestASeriesStillHeld is posted from the day it was first held: the record date before the owner's buy is not asked
// about.
func TestASeriesStillHeld(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2025-08-01")
	b.transact("buy", "A270722Q24", "acc-1", "pf-a", "2025-02-01", "1000000")
	runPay(t, m, b)
	checkLines(t, "posted", b.posted(), []string{
		"2025-04-22 income acc-1/pf-a 17500 HUF",
		"2025-07-22 income acc-1/pf-a 17500 HUF",
	})
	checkLines(t, "positions asked for", b.asked, []string{"2025-08-01", "2025-04-16", "2025-07-18"})
}

// TestASeriesHeldWithinADay: bought and sold on one day between two record dates, a series gets nothing, and no
// positions are asked for on its record dates.
func TestASeriesHeldWithinADay(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2025-10-01")
	b.transact("buy", "A280824R25", "acc-2", "", "2025-07-01", "1000000")
	b.transact("sell", "A280824R25", "acc-2", "", "2025-07-01", "1000000")
	got := runPay(t, m, b)
	checkLines(t, "posted", b.posted(), nil)
	if !strings.HasPrefix(got, "Coupons and redemptions of 1 series: 0 created, 0 updated, 0 deleted") {
		t.Errorf("summary: %s", got)
	}
	checkLines(t, "positions asked for", b.asked, []string{"2025-10-01"})
}

// TestNewUnitsOutliveTheSpan: the owner sold all their MÁP Plusz N2026/48 after the record date of its first coupon
// and before its payment. The coupon's new units are held after the last day the core said the series was held, and
// earn every coupon after it, and are redeemed, in the first run.
func TestNewUnitsOutliveTheSpan(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-12-05")
	b.transact("buy", "N261129", "acc-1", "pf-a", "2021-11-29", "1000000")
	b.transact("sell", "N261129", "acc-1", "pf-a", "2022-05-27", "1000000") // the record date is 2022-05-26
	runPay(t, m, b)
	checkLines(t, "posted", b.posted(), []string{
		"2022-05-30 income acc-1/pf-a 17500 HUF", // 1,000,000 × 1.75 %
		"2022-05-30 buy acc-1/pf-a 17500 at 1 17500 HUF",
		"2022-11-29 income acc-1/pf-a 350 HUF", // 17,500 × 2 %
		"2022-11-29 buy acc-1/pf-a 350 at 1 350 HUF",
		"2023-11-29 income acc-1/pf-a 803 HUF", // 17,850 × 4.5 % = 803.25
		"2023-11-29 buy acc-1/pf-a 803 at 1 803 HUF",
		"2024-11-29 income acc-1/pf-a 933 HUF", // 18,653 × 5 % = 932.65
		"2024-11-29 buy acc-1/pf-a 933 at 1 933 HUF",
		"2025-12-01 income acc-1/pf-a 1077 HUF", // 19,586 × 5.5 % = 1,077.23
		"2025-12-01 buy acc-1/pf-a 1077 at 1 1077 HUF",
		"2026-11-30 income acc-1/pf-a 1240 HUF", // 20,663 × 6 % = 1,239.78, in cash
		"2026-11-30 sell acc-1/pf-a 20663 at 1 20663 HUF",
	})
	if got := runPay(t, m, b); !strings.Contains(got, ": 0 created, 0 updated, 0 deleted") {
		t.Errorf("the second run: %s", got)
	}
}

// TestASeriesThatCannotBePosted leaves the rows of a series whose schedule is not stored as they are, says why, and
// posts the others.
func TestASeriesThatCannotBePosted(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2025-02-01")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	b.buy("A271022Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	runPay(t, m, b)
	delete(m.docs[colTerms], "A270722Q24")
	b.transact("buy", "A270722Q24", "acc-1", "pf-a", "2024-12-02", "1000000")
	got := runPay(t, m, b)
	checkLines(t, "posted", b.posted(), []string{
		"2025-01-22 income acc-1/pf-a 17500 HUF", // 2027/Q3, as it was before the buy of 2024-12-02
		"2025-01-22 income acc-1/pf-a 19800 HUF",
	})
	want := "Coupons and redemptions of 1 series: 0 created, 0 updated, 0 deleted, 0 left as edited, 0 left as deleted, " +
		"0 refused, 0 not yet. Not posted, their rows left as they were, and tried again next run: 2027/Q3 (ÁKK's coupon " +
		"schedule of 2027/Q3 is not stored yet: the catalog job fetches it)."
	if got != want {
		t.Errorf("summary:\n got  %s\n want %s", got, want)
	}
}

// TestNothingToPost says so.
func TestNothingToPost(t *testing.T) {
	if got := runPay(t, stored(t), newBooks(t, "2025-02-01")); got != "No MÁK bonds held: nothing to post." {
		t.Errorf("summary: %s", got)
	}
}

// TestARunContinues stops a call that runs out of time before its next series, and the next call goes on from its
// cursor.
func TestARunContinues(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2025-02-01")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	b.buy("A271022Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(margin-time.Second))
	defer cancel()
	cur, done, _, err := pay(ctx, m, b, payCursor{})
	if err != nil || done || len(cur.Queue) != 2 || len(b.posted()) != 0 {
		t.Fatalf("the first call: done %v, %+v, %v, posted %v", done, cur, err, b.posted())
	}
	cur, done, summary, err := pay(context.Background(), m, b, cur)
	if err != nil || !done || cur.Calls != 2 || len(b.posted()) != 2 ||
		!strings.HasPrefix(summary, "Coupons and redemptions of 2 series: 2 created") {
		t.Fatalf("the second call: done %v, %+v, %v, %s, posted %v", done, cur, err, summary, b.posted())
	}
}

// q3 is what FixMÁP 2027/Q3 bought on 2024-11-01 posts to 2026-05-01: 7 % ÷ 4 a quarter.
var q3 = []string{
	"2025-01-22 income acc-1/pf-a 17500 HUF",
	"2025-04-22 income acc-1/pf-a 17500 HUF",
	"2025-07-22 income acc-1/pf-a 17500 HUF",
	"2025-10-22 income acc-1/pf-a 17500 HUF",
	"2026-01-22 income acc-1/pf-a 17500 HUF",
	"2026-04-22 income acc-1/pf-a 17500 HUF",
}

// TestAStaleRatePeriodFailsOnlyItsSeries: MÁK republished the first period of PMÁP 2032/J
// with another validFrom, and the catalog job, which never deletes, kept the old record beside it, so two periods
// end on the same day. The series is not posted, and says why; the others still are.
func TestAStaleRatePeriodFailsOnlyItsSeries(t *testing.T) {
	m := stored(t)
	to, maturity, rate := "2025-04-21", "2032-04-22", num("7.90")
	if err := m.put(colRates, "2032/J@2024-02-05", RatePeriod{V: 1, Name: "2032/J", FeedType: "PMÁP", Type: PMAP,
		Supported: true, From: "2024-02-05", To: &to, Rate: &rate, RateText: "7,90 %", Maturity: &maturity}); err != nil {
		t.Fatal(err)
	}
	b := newBooks(t, "2026-05-01")
	b.buy("A320422J24", "acc-1", "pf-a", "2024-02-08", "1000000")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	got := runPay(t, m, b)
	checkLines(t, "posted", b.posted(), q3)
	want := "Coupons and redemptions of 1 series: 6 created, 0 updated, 0 deleted, 0 left as edited, 0 left as deleted, " +
		"0 refused, 0 not yet. Not posted, their rows left as they were, and tried again next run: 2032/J (the coupon " +
		"periods of 2032/J leave a gap or overlap between 2025-04-22 and 2024-02-07)."
	if got != want {
		t.Errorf("summary:\n got  %s\n want %s", got, want)
	}
}

// TestAConvergeErrorFailsOnlyItsSeries: the converge function's error for one series is that series' failure, not
// the run's.
func TestAConvergeErrorFailsOnlyItsSeries(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-05-01")
	b.buy("A320422J24", "acc-1", "pf-a", "2024-02-08", "1000000")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	b.fail[payPrefix+"A320422J24/"] = errors.New("converge: the key pay/A320422J24/x is there twice")
	got := runPay(t, m, b)
	checkLines(t, "posted", b.posted(), q3)
	want := "tried again next run: 2032/J (converge: the key pay/A320422J24/x is there twice)."
	if !strings.HasSuffix(got, want) {
		t.Errorf("summary:\n got  %s\n want …%s", got, want)
	}
}

// TestAnOldNoteIsCleared: a posted coupon row that still has the old note is updated once, its note now expected
// empty, and the next run updates nothing.
func TestAnOldNoteIsCleared(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2025-02-01")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-01", "1000000")
	runPay(t, m, b)
	key := payKey("A270722Q24", "2025-01-22", "coupon", "acc-1", "pf-a")
	for i := range b.rows {
		if b.rows[i].Key == key {
			b.rows[i].Note = "Coupon of FixMÁP 2027/Q3, 2024-10-22 to 2025-01-22"
		}
	}
	got := runPay(t, m, b)
	if !strings.Contains(got, ": 0 created, 1 updated, 0 deleted") {
		t.Errorf("the run with the old note: %s", got)
	}
	for i := range b.rows {
		if b.rows[i].Key == key && b.rows[i].Note != "" {
			t.Errorf("the note after the update: %q", b.rows[i].Note)
		}
	}
	if got := runPay(t, m, b); !strings.Contains(got, ": 0 created, 0 updated, 0 deleted") {
		t.Errorf("the next run: %s", got)
	}
}

// TestTheOfferingTableDecidesOnEveryRun: the offering table is applied when the coupons job
// reads the stored terms, not when they are stored, so that a corrected table reaches the coupons posted already, of a
// series whose terms are stored. An offeringPaid a document stored before keeps is ignored.
func TestTheOfferingTableDecidesOnEveryRun(t *testing.T) {
	m := stored(t)
	// N2028/01's terms as stored before the offering table was applied, with an amount of the offering of their own in the first period.
	var doc map[string]any
	if err := json.Unmarshal(m.docs[colTerms]["N280102"], &doc); err != nil {
		t.Fatal(err)
	}
	first := doc["periods"].([]any)[0].(map[string]any)
	if first["end"] != "2023-07-02" || first["paid"] != "0.0174" {
		t.Fatalf("N2028/01's first period: %v", first)
	}
	first["offeringPaid"], doc["disagrees"] = "0.03", true
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	m.docs[colTerms]["N280102"] = raw

	b := newBooks(t, "2023-08-01")
	b.buy("N280102", "acc-1", "pf-a", "2023-01-02", "1000000")
	runPay(t, m, b)
	// The table's 1.75 %, paid on Monday 2023-07-03 in new units.
	checkLines(t, "posted", b.posted(), []string{
		"2023-07-03 income acc-1/pf-a 17500 HUF",
		"2023-07-03 buy acc-1/pf-a 17500 at 1 17500 HUF",
	})

	// The owner's statement says ÁKK's 1.74 % was paid: the table changes, and the next run follows it.
	saved := offering["N280102"]
	offering["N280102"] = map[string]string{"2024-01-02": "2.00"}
	t.Cleanup(func() { offering["N280102"] = saved })
	got := runPay(t, m, b)
	checkLines(t, "posted", b.posted(), []string{
		"2023-07-03 income acc-1/pf-a 17400 HUF",
		"2023-07-03 buy acc-1/pf-a 17400 at 1 17400 HUF",
	})
	if !strings.Contains(got, ": 0 created, 2 updated") {
		t.Errorf("summary: %s", got)
	}
}
