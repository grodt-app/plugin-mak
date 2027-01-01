package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
	"github.com/grodt-app/grodt/sdk/ui"
	"github.com/grodt-app/grodt/sdk/wire"
)

// book is the owner's ledger in the core, as buying sees it: the instruments, created once each as the core does,
// and the batches, all or nothing, a create's key a duplicate while its transaction is there, any other operation's
// key a duplicate when sent again with the same operation and refused with another.
type book struct {
	t           *testing.T
	day         string
	instruments map[string]string // id by kind, symbol and currency
	creates     int               // instrument calls
	ops         map[string]wire.BatchOperation
	txs         []sdk.NewTransaction
	docs        map[string]json.RawMessage
	refuse      *sdk.Refusal
	enqueued    []string // the jobs enqueued
}

func newBook(t *testing.T) *book {
	return &book{t: t, day: "2026-11-25", instruments: map[string]string{}, ops: map[string]wire.BatchOperation{},
		docs: map[string]json.RawMessage{}}
}

func (b *book) today() (string, error) { return b.day, nil }

func (b *book) enqueue(job string) error {
	b.enqueued = append(b.enqueued, job)
	return nil
}

func (b *book) instrument(i sdk.NewInstrument) (string, error) {
	b.creates++
	if i.Kind != bondKind || i.Exchange != "" || i.Symbol == "" || i.Name == "" {
		b.t.Errorf("an instrument %+v", i)
	}
	k := i.Kind + "/" + i.Symbol + "/" + i.Currency
	if _, ok := b.instruments[k]; !ok {
		b.instruments[k] = fmt.Sprintf("ins-%d", len(b.instruments)+1)
	}
	return b.instruments[k], nil
}

func (b *book) commit(ops []wire.BatchOperation) ([]sdk.Result, error) {
	if b.refuse != nil {
		return nil, b.refuse
	}
	results := make([]sdk.Result, len(ops))
	for i, op := range ops {
		if old, ok := b.ops[op.Key]; ok {
			x, _ := json.Marshal(old)
			y, _ := json.Marshal(op)
			if op.Op != "createTransaction" && string(x) != string(y) {
				return nil, &sdk.Refusal{Operation: i, Key: op.Key, Code: "key_reused", Reason: "the key was used"}
			}
			results[i].Duplicate = true
		}
	}
	for i, op := range ops {
		if results[i].Duplicate {
			continue
		}
		b.ops[op.Key] = op
		switch op.Op {
		case "createTransaction":
			b.txs = append(b.txs, *op.Transaction)
		case "putDocument":
			if op.Collection != colPurchases {
				b.t.Errorf("a document in %s", op.Collection)
			}
			b.docs[op.DocumentKey] = op.Document
		default:
			b.t.Errorf("an operation %s", op.Op)
		}
	}
	return results, nil
}

// buyView is the view series of code with values, as the core reads it, and what it shows.
func buyView(t *testing.T, m *memory, b *book, code string, values map[string]string) (string, *ui.ReadTree) {
	t.Helper()
	req := sdk.ViewRequest{Params: map[string]string{"series": code, "accountId": "acc-1"}, Values: values}
	v := reader{t}.view(seriesView(m, b, req))
	noDateInView(t, v)
	lines, _ := shown(v)
	return strings.Join(lines, "\n"), v
}

// act runs the action buy for code with values in the flow flow, as the core reads its result.
func act(t *testing.T, m *memory, b *book, code, flow string, values map[string]string) sdk.ActionResult {
	t.Helper()
	req := sdk.ActionRequest{Params: map[string]string{"series": code, "accountId": "acc-1"}, Values: values,
		FlowKey: &flow}
	r, err := buy(m, b, req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ui.ReadActionResult(raw)
	if err != nil {
		t.Fatalf("the core refuses the result %s: %v", raw, err)
	}
	return got
}

// values is the form's values: account acc-1, and those of kv, "name=value" each.
func values(kv ...string) map[string]string {
	v := map[string]string{"accountId": "acc-1"}
	for _, s := range kv {
		k, val, _ := strings.Cut(s, "=")
		v[k] = val
	}
	return v
}

func contains(t *testing.T, all string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(all, w) {
			t.Errorf("no %q in\n%s", w, all)
		}
	}
}

// priced adds MÁK's price of code on date to m, as the catalog job stores it.
func priced(t *testing.T, m *memory, code, date, ask, accrued string) {
	t.Helper()
	p := Price{V: 1, Code: code, Date: date, Ask: optionalDecimal(ask), Accrued: optionalDecimal(accrued)}
	if err := m.put(colPrices, p.key(), p); err != nil {
		t.Fatal(err)
	}
}

func optionalDecimal(s string) *decimal.Decimal {
	if s == "" {
		return nil
	}
	return pct(s)
}

// TestReadSettlement: cash true is the account's cash, false, empty or missing is outside Grodt, and anything else
// is an error on cash.
func TestReadSettlement(t *testing.T) {
	for _, tt := range []struct {
		name   string
		values map[string]string
		want   string
		err    string
	}{
		{"true", map[string]string{"cash": "true"}, "cash", ""},
		{"false", map[string]string{"cash": "false"}, "external", ""},
		{"empty", map[string]string{"cash": ""}, "external", ""},
		{"missing", map[string]string{}, "external", ""},
		{"card", map[string]string{"cash": "card"}, "", "Choose whether it uses the account's cash."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			errs := map[string]string{}
			if got := readSettlement(tt.values, errs); got != tt.want {
				t.Errorf("settlement %q, want %q", got, tt.want)
			}
			if got := errs["cash"]; got != tt.err {
				t.Errorf("error %q, want %q", got, tt.err)
			}
			wantErrs := 0
			if tt.err != "" {
				wantErrs = 1
			}
			if len(errs) != wantErrs {
				t.Errorf("errors %v", errs)
			}
		})
	}
}

// TestABuyWithoutTheSwitchIsExternal: a purchase saved without touching the cash switch is paid from outside Grodt.
func TestABuyWithoutTheSwitchIsExternal(t *testing.T) {
	m, b := stored(t), newBook(t)
	r := act(t, m, b, "A291025Q26", "flow-1", values("date=2026-11-23", "face=1000000"))
	if _, ok := r.(sdk.CloseResult); !ok {
		t.Fatalf("%#v", r)
	}
	if len(b.txs) != 1 || b.txs[0].Settlement != "external" {
		t.Errorf("%d transactions, %+v", len(b.txs), b.txs)
	}
}

func TestTheQuoteOfADayWithMAKsPrice(t *testing.T) {
	m, b := stored(t), newBook(t)
	all, _ := buyView(t, m, b, "A291025Q26", values("date=2026-11-23", "face=1000000"))
	contains(t, all,
		"# MÁK's quote",
		"field Face amount · HUF",
		"Purchase date |  | 2026-11-23 | ",
		"Clean price, % of par | MÁK's sale price that day | 100 | ",
		"Accrued interest, % of par | MÁK's figure that day | 0.7772 | ",
		"Face amount |  | 1000000 HUF | ",
		"Total | Rounded to whole forints | 1007772 HUF | ",
	)
	if strings.Contains(all, "Estimated") {
		t.Errorf("a published price is estimated:\n%s", all)
	}

	// A series MÁK no longer sells: its buy-back price is no quote.
	all, _ = buyView(t, m, b, "A270127J22", values("date=2026-11-23", "face=1000000"))
	contains(t, all, "MÁK did not sell 2027/J that day: it published only its buy-back price. Enter the figures "+
		"from your MÁK statement.")
}

func TestTheQuoteOfADayBetweenMAKsPricesIsEstimated(t *testing.T) {
	m, b := stored(t), newBook(t)
	// DKJ D270120: 99.2643 on 2026-11-23, 99.3600 on 2026-11-30; on 2026-11-25, 99.2643 + 0.0957 × 2 ÷ 7.
	priced(t, m, "D270120", "2026-11-30", "99.3600", "0")
	all, _ := buyView(t, m, b, "D270120", values("date=2026-11-25", "face=1000000"))
	contains(t, all,
		"# MÁK's quote",
		"Estimated: MÁK published no price for that day. The clean price is interpolated by days between its sale "+
			"prices of the two dates below; the accrued interest is computed for that day.",
		"Purchase date |  | 2026-11-25 | ",
		"Clean price, % of par | Estimated | 99.291643 | ",
		"Price published before |  | 2026-11-23 | ",
		"Price published after |  | 2026-11-30 | ",
		"Accrued interest, % of par | None: a discount bill pays no interest | 0 | ",
		"Total | Rounded to whole forints | 992916 HUF | ",
	)

	// EMÁP 2029/U_EUR, 100 on both days: its accrued interest is the plugin's, Act/360, for the day itself.
	priced(t, m, "C291025U26", "2026-11-30", "100.0000", "0.2569")
	all, _ = buyView(t, m, b, "C291025U26", values("date=2026-11-25", "face=10000"))
	contains(t, all,
		"Clean price, % of par | Estimated | 100 | ",
		// 2.642 × 31 ÷ 360
		"Accrued interest, % of par | Act/360, at the period's rate since its first day, below | 0.2275 | ",
		"Period's rate a year |  | ratio 0.02642 | ",
		"Period's first day |  | 2026-10-25 | ",
		"Total | Rounded to the cent | 10022.75 EUR | ",
	)

	// A day before MÁK's first price has no price on both sides.
	all, _ = buyView(t, m, b, "D270120", values("date=2026-11-20", "face=1000000"))
	contains(t, all, "MÁK published no sale price of D270120 for that day, nor on both sides of it. Enter the "+
		"figures from your MÁK statement.")
	if strings.Contains(all, "Total") {
		t.Errorf("a quote outside MÁK's prices:\n%s", all)
	}

	// A day after the newest price, which has none after it.
	b.day = "2026-12-05"
	all, _ = buyView(t, m, b, "D270120", values("date=2026-12-02", "face=1000000"))
	contains(t, all, "MÁK published no sale price of D270120 for that day, nor on both sides of it.")
}

func TestTheQuoteNeverTakesTheAccruedInterestOfAnotherDay(t *testing.T) {
	m, b := stored(t), newBook(t)
	// 2029/Q2's prices: 2026-11-23 (accrued 0.7772) and 2026-11-30 (0.8668); on 2026-11-26, 5.5 % ÷ 4 over its long
	// first period: 23 ÷ 92 + 32 ÷ 92 of a quarter's 1.375 %.
	priced(t, m, "A291025Q26", "2026-11-30", "100", "0.8668")
	b.day = "2026-11-30"
	all, _ := buyView(t, m, b, "A291025Q26", values("date=2026-11-26", "face=1000000"))
	contains(t, all, "Accrued interest, % of par | Act/Act, at the period's rate since its first day, below | 0.822 | ",
		"Period's rate a year |  | ratio 0.055 | ",
		"Period's first day |  | 2026-10-02 | ")
}

// TestTheBuyFormOpensOnToday: as the form opens, the date starts on the owner's today when today is on or after the
// issue date and before maturity, else empty; values the form sends are taken as sent, a cleared date staying empty.
func TestTheBuyFormOpensOnToday(t *testing.T) {
	m := stored(t)
	b := newBook(t) // today 2026-11-25
	opens := func() (string, map[string]string) {
		req := sdk.ViewRequest{Params: map[string]string{"series": "A291025Q26", "accountId": "acc-1"}}
		v := reader{t}.view(seriesView(m, b, req))
		lines, _ := shown(v)
		start, _ := startsOn(formOf(t, v))
		return strings.Join(lines, "\n"), start
	}

	// As the form opens, the date is today, and what is missing is the face amount.
	all, start := opens()
	if start["date"] != "2026-11-25" {
		t.Errorf("date starts %q, want 2026-11-25", start["date"])
	}
	contains(t, all, "To work out the purchase: enter the face amount.")
	if strings.Contains(all, "pick the purchase date") {
		t.Errorf("the form as it opens asks for the date:\n%s", all)
	}

	// Values sent without a date, or with the date cleared, keep it empty and ask for it.
	for _, v := range []map[string]string{values(), values("date=")} {
		lines, tree := buyView(t, m, b, "A291025Q26", v)
		startVals, _ := startsOn(formOf(t, tree))
		if startVals["date"] != "" {
			t.Errorf("values %v: date starts %q, want empty", v, startVals["date"])
		}
		contains(t, lines, "To work out the purchase: pick the purchase date.")
	}

	// Before the issue date, the date starts empty.
	b.day = "2026-01-01"
	all, start = opens()
	if start["date"] != "" {
		t.Errorf("before the issue date: date starts %q, want empty", start["date"])
	}
	contains(t, all, "To work out the purchase: pick the purchase date.")

	// From maturity on, the date starts empty.
	b.day = "2029-10-25"
	_, start = opens()
	if start["date"] != "" {
		t.Errorf("on maturity: date starts %q, want empty", start["date"])
	}

	// Without a time zone, the date starts empty.
	b.day = ""
	all, start = opens()
	if start["date"] != "" {
		t.Errorf("without a time zone: date starts %q, want empty", start["date"])
	}
	contains(t, all, "To work out the purchase: pick the purchase date.")
}

func TestTheFormSaysWhatIsMissing(t *testing.T) {
	m, b := stored(t), newBook(t)
	for _, tt := range []struct {
		code   string
		values map[string]string
		want   string
	}{
		{"A291025Q26", values(), "To work out the purchase: pick the purchase date."},
		{"A291025Q26", values("date=2026-11-23"), "To work out the purchase: enter the face amount."},
		{"A291025Q26", values("date=2026-10-01", "face=1"), "To work out the purchase: before the series' issue date."},
		{"A291025Q26", values("date=2026-11-26", "face=1"), "To work out the purchase: after today."},
		{"A270122Q24", values("date=2027-01-22", "face=1"), "To work out the purchase: on or after the series' maturity."},
		{"A291025Q26", values("date=2026-11-23", "face=1000.5"), "a whole number of HUF"},
		{"D270120", values("date=2026-11-23", "face=15000"), "a multiple of 10000 HUF: the face of one DKJ is 10000 HUF."},
		{"A291025Q26", values("date=2026-11-23", "face=1", "source=statement"),
			"enter the clean price or the total from your statement, or both."},
		{"A291025Q26", values("date=2026-11-23", "face=1000", "source=statement", "statementTotal=1007.5"),
			"To work out the purchase: HUF has 0 decimals: enter the total as on the statement."},
	} {
		all, _ := buyView(t, m, b, tt.code, tt.values)
		contains(t, all, tt.want)
	}
}

func TestTheStatementsFigures(t *testing.T) {
	m, b := stored(t), newBook(t)
	// The total alone is the amount, exactly; the clean price is what it holds beyond MÁK's accrued interest.
	all, _ := buyView(t, m, b, "A291025Q26", values("date=2026-11-23", "face=1000000", "source=statement",
		"statementTotal=1007780"))
	contains(t, all,
		"# Your statement's purchase",
		"field Clean price · %",
		"field Total paid · HUF",
		"Purchase date |  | 2026-11-23 | ",
		"Clean price, % of par | Your total less the accrued interest | 100.0008 | ",
		"Accrued interest, % of par | MÁK's figure that day | 0.7772 | ",
		"Total | As on your statement | 1007780 HUF | ",
	)
	// The clean price alone: the total is worked out with the day's accrued interest.
	all, _ = buyView(t, m, b, "A291025Q26", values("date=2026-11-23", "face=1000000", "source=statement",
		"statementClean=99.5"))
	contains(t, all,
		"Clean price, % of par | From your statement | 99.5 | ",
		"Total | Rounded to whole forints | 1002772 HUF | ",
	)
	// Both: the accrued interest is what the total holds beyond the clean price.
	all, _ = buyView(t, m, b, "A291025Q26", values("date=2026-11-23", "face=1000000", "source=statement",
		"statementClean=100", "statementTotal=1007773"))
	contains(t, all,
		"Accrued interest, % of par | Your total less the clean price | 0.7773 | ",
		"Total | As on your statement | 1007773 HUF | ",
	)
	// A total less than the face amount at the clean price: the error holds no amount, and the least total is a
	// money value beside it.
	all, _ = buyView(t, m, b, "A291025Q26", values("date=2026-11-23", "face=1000000", "source=statement",
		"statementClean=99", "statementTotal=989999"))
	contains(t, all,
		"Less than the face amount at the clean price.",
		"Least total at that clean price | The face amount at it, rounded | 990000 HUF | ",
	)
	r := act(t, m, b, "A291025Q26", "flow-least", values("date=2026-11-23", "face=1000000", "source=statement",
		"statementClean=99", "statementTotal=989999"))
	if fe, ok := r.(sdk.FieldErrorsResult); !ok || fe.Fields["statementTotal"] != "Less than the face amount at the "+
		"clean price." {
		t.Errorf("%#v", r)
	}
	// A day without MÁK's price, and a series whose accrual it can compute: PEMÁP, no longer sold.
	all, _ = buyView(t, m, b, "C280223X22", values("date=2025-06-02", "face=5000", "source=statement",
		"statementTotal=5048.17"))
	contains(t, all,
		// 2.9 × 99 ÷ 365
		"Accrued interest, % of par | Act/Act, at the period's rate since its first day, below | 0.7866 | ",
		"Period's rate a year |  | ratio 0.029 | ",
		"Period's first day |  | 2025-02-23 | ",
		"Total | As on your statement | 5048.17 EUR | ",
	)
	// The statement form has its two fields.
	_, v := buyView(t, m, b, "A291025Q26", values("source=statement"))
	start, got := startsOn(formOf(t, v))
	if got != "face source statementClean statementTotal date portfolioId accountId cash" {
		t.Errorf("fields %s", got)
	}
	if start["cash"] != "false" {
		t.Errorf("cash starts %q, want false", start["cash"])
	}
}

func TestBuyingWritesTheBuyAndItsDetailsInOneBatch(t *testing.T) {
	m, b := stored(t), newBook(t)
	r := act(t, m, b, "A291025Q26", "flow-1", values("portfolioId=pf-1", "date=2026-11-23", "face=1000000",
		"cash=false", "source=quote"))
	if _, ok := r.(sdk.CloseResult); !ok {
		t.Fatalf("%#v", r)
	}
	if len(b.txs) != 1 || len(b.docs) != 1 {
		t.Fatalf("%d transactions, %d documents", len(b.txs), len(b.docs))
	}
	key := "buy/A291025Q26/flow-1"
	create, ok := b.ops[key]
	if !ok || create.Op != "createTransaction" {
		t.Fatalf("no buy under %s: %v", key, slices.Sorted(maps.Keys(b.ops)))
	}
	tx, _ := json.Marshal(create.Transaction)
	want := `{"type":"buy","accountId":"acc-1","portfolioId":"pf-1","date":"2026-11-23","instrumentId":"ins-1",` +
		`"quantity":"1000000","price":"1","amount":{"amount":"1007772","currency":"HUF"},"settlement":"external"}`
	if string(tx) != want {
		t.Errorf("the buy\n%s\nwant\n%s", tx, want)
	}
	doc, ok := b.docs[key]
	if !ok {
		t.Fatalf("no purchase document under the buy's key")
	}
	want = `{"v":1,"code":"A291025Q26","date":"2026-11-23","face":"1000000","currency":"HUF","clean":"100",` +
		`"accrued":"0.7772","amount":"1007772","source":"quote","price":"mak","priceDates":["2026-11-23"],` +
		`"accruedFrom":"mak","settlement":"external"}`
	if string(doc) != want {
		t.Errorf("the document\n%s\nwant\n%s", doc, want)
	}
	if err := m.put(colPurchases, key, json.RawMessage(doc)); err != nil {
		t.Errorf("the collection refuses the document: %v", err)
	}
	if put := b.ops["purchase/A291025Q26/flow-1"]; put.Op != "putDocument" || put.DocumentKey != key {
		t.Errorf("the put %+v", put)
	}
}

func TestBuyingTwiceInOneFlowBuysOnceAndInTwoFlowsTwice(t *testing.T) {
	m, b := stored(t), newBook(t)
	v := values("date=2026-11-23", "face=500000", "cash=true")
	for _, flow := range []string{"flow-1", "flow-1", "flow-2"} {
		if r := act(t, m, b, "A291025Q26", flow, v); r.ResultType() != "close" {
			t.Fatalf("%s: %#v", flow, r)
		}
	}
	if len(b.txs) != 2 || len(b.docs) != 2 {
		t.Fatalf("%d transactions, %d documents", len(b.txs), len(b.docs))
	}
	if b.txs[0].InstrumentID != b.txs[1].InstrumentID || len(b.instruments) != 1 {
		t.Errorf("two buys of one series in %d instruments: %s, %s", len(b.instruments), b.txs[0].InstrumentID,
			b.txs[1].InstrumentID)
	}
	if b.txs[0].Settlement != "cash" || b.txs[0].Amount.Amount.String() != "503886" { // 500,000 × 1.007772
		t.Errorf("%+v", b.txs[0])
	}

	// The same flow with other figures, after the first was bought: said, not written.
	r := act(t, m, b, "A291025Q26", "flow-2", values("date=2026-11-23", "face=600000"))
	if msg, ok := r.(sdk.MessageResult); !ok || !strings.Contains(msg.Text, "added already") {
		t.Errorf("%#v", r)
	}
	if len(b.txs) != 2 {
		t.Errorf("%d transactions", len(b.txs))
	}
}

func TestAStatementsTotalIsTheAmountExactly(t *testing.T) {
	m, b := stored(t), newBook(t)
	r := act(t, m, b, "C280223X22", "flow-1", values("date=2025-06-02", "face=5000", "source=statement",
		"statementTotal=5048.17"))
	if r.ResultType() != "close" {
		t.Fatalf("%#v", r)
	}
	tx := b.txs[0]
	// 5,048.17 ÷ 5,000 × 100 − 0.7866 = 100.1768 % of par: a price of 1.001768 a euro of face.
	if tx.Amount.Amount.String() != "5048.17" || tx.Amount.Currency != "EUR" || tx.Price.String() != "1.001768" ||
		tx.Quantity.String() != "5000" {
		t.Errorf("%+v %v %v", tx.Amount, tx.Price, tx.Quantity)
	}
	var p Purchase
	json.Unmarshal(b.docs["buy/C280223X22/flow-1"], &p)
	if p.Source != "statement" || p.Price != "derived" || p.AccruedFrom != "computed" || p.Accrued.String() != "0.7866" {
		t.Errorf("%+v", p)
	}
}

func TestBuyingRefusesWhatTheUserCanMend(t *testing.T) {
	m, b := stored(t), newBook(t)
	for _, tt := range []struct {
		code   string
		values map[string]string
		field  string
	}{
		{"A291025Q26", values("face=1000"), "date"},
		{"A291025Q26", values("date=2026-11-26", "face=1000"), "date"},
		{"A291025Q26", values("date=2026-11-23", "face=-5"), "face"},
		{"D270120", values("date=2026-11-23", "face=5000"), "face"},
		{"A291025Q26", values("date=2026-11-23", "face=1000", "cash=card"), "cash"},
		{"A270127J22", values("date=2026-11-23", "face=1000"), "source"}, // not sold that day
		{"A291025Q26", values("date=2026-11-23", "face=1000", "source=statement", "statementTotal=5"), "statementTotal"},
		{"A291025Q26", values("date=2026-11-23", "face=1000", "source=statement", "statementClean=100",
			"statementTotal=990"), "statementTotal"},
	} {
		r := act(t, m, b, tt.code, "flow", tt.values)
		fe, ok := r.(sdk.FieldErrorsResult)
		if !ok || fe.Fields[tt.field] == "" {
			t.Errorf("%v: %#v", tt.values, r)
		}
	}
	if len(b.txs) != 0 || b.creates != 0 {
		t.Errorf("wrote %d transactions, %d instrument calls", len(b.txs), b.creates)
	}

	b.refuse = &sdk.Refusal{Code: "insufficient_cash", Reason: "The account has 1,000 Ft of cash."}
	r := act(t, m, b, "A291025Q26", "flow", values("date=2026-11-23", "face=1000"))
	if msg, ok := r.(sdk.MessageResult); !ok || msg.Text != "Not added: The account has 1,000 Ft of cash." {
		t.Errorf("%#v", r)
	}
}

// TestEveryTypeCanBeBought buys a series of each supported type: by MÁK's quote when it sold one that day, else by
// the statement's total.
func TestEveryTypeCanBeBought(t *testing.T) {
	m, b := stored(t), newBook(t)
	for _, tt := range []struct{ typ, code, face, want string }{
		{FixMAP, "A291025Q26", "100000", "100777 HUF"},
		{PMAP, "A360221I26", "100000", ""},
		{BMAP, "A320622R26", "100000", ""},
		{EMAP, "C291025U26", "1000", "1002.13 EUR"},
		{PEMAP, "C270917X21", "1000", ""},
		{MAPPlusz, "A311127M26", "100000", ""},
		{DKJ, "D270120", "100000", "99264 HUF"},
	} {
		x, err := seriesOf(m, tt.code)
		if err != nil || x.Type != tt.typ {
			t.Fatalf("%s is %s: %v", tt.code, x.Type, err)
		}
		v := values("date=2026-11-23", "face="+tt.face)
		if x.Price.Ask == nil {
			v["source"], v["statementTotal"] = "statement", "1000"
		}
		if r := act(t, m, b, tt.code, "flow", v); r.ResultType() != "close" {
			t.Errorf("%s %s: %#v", tt.typ, tt.code, r)
			continue
		}
		got := b.txs[len(b.txs)-1]
		if tt.want != "" && got.Amount.Amount.String()+" "+got.Amount.Currency != tt.want {
			t.Errorf("%s: %s %s", tt.typ, got.Amount.Amount, got.Amount.Currency)
		}
	}
	if len(b.txs) != 7 || len(b.instruments) != 7 {
		t.Errorf("%d buys in %d instruments", len(b.txs), len(b.instruments))
	}
}
