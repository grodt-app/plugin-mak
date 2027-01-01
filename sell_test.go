package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
	"github.com/grodt-app/grodt/sdk/ui"
	"github.com/grodt-app/grodt/sdk/wire"
)

// commit is the core's batch on b's ledger, as selling sends it: each create a row of the plugin under its key, a
// duplicate while a row has the key, nothing for a key whose row the owner deleted; and the core's quantity guard,
// which refuses a sell that leaves its position below zero on its date or any later one. refused, when set, refuses
// every batch.
func (b *books) commit(ops []wire.BatchOperation) ([]sdk.Result, error) {
	if b.refused != nil {
		return nil, b.refused
	}
	results := make([]sdk.Result, len(ops))
	for i, op := range ops {
		if op.Op != "createTransaction" {
			b.t.Fatalf("selling sends %s", op.Op)
		}
		if b.has(op.Key) {
			results[i].Duplicate = true
			continue
		}
		if b.deleted[op.Key] {
			results[i].DeletedByOwner = true
			continue
		}
		t := *op.Transaction
		if t.Amount == nil || t.InstrumentID == "" || t.AccountID == "" || t.Quantity == nil || t.Price == nil ||
			(t.Settlement != "cash" && t.Settlement != "external") || t.Date > b.day || len(op.Key) > 255 {
			b.t.Fatalf("the row %q: %+v", op.Key, t)
		}
		b.seq++
		b.rows = append(b.rows, row{transaction(fmt.Sprint("t", b.seq), op.Key, t)})
		for _, r := range b.rows {
			if r.Date >= t.Date && b.units(t.InstrumentID, t.AccountID, t.PortfolioID, r.Date).IsNegative() {
				b.rows = b.rows[:len(b.rows)-1]
				return nil, &sdk.Refusal{Operation: i, Key: op.Key, Code: "insufficient_quantity",
					Reason: "The position would hold less than nothing."}
			}
		}
		results[i].Transaction = &b.rows[len(b.rows)-1].Transaction
	}
	return results, nil
}

// has says whether a row of b has the key.
func (b *books) has(key string) bool {
	for _, r := range b.rows {
		if r.Key == key {
			return true
		}
	}
	return false
}

// units is what the position of instrument, account and portfolio holds at the end of date.
func (b *books) units(instrument, account, portfolio, date string) decimal.Decimal {
	u := decimal.Zero
	for _, r := range b.rows {
		if r.InstrumentID != instrument || r.AccountID != account || r.PortfolioID != portfolio || r.Date > date ||
			r.Quantity == nil {
			continue
		}
		switch r.Type {
		case "buy":
			u = u.Add(*r.Quantity)
		case "sell":
			u = u.Sub(*r.Quantity)
		}
	}
	return u
}

func (b *books) enqueue(job string) error {
	b.enqueued = append(b.enqueued, job)
	return b.enqueueErr
}

// sales is the plugin's sell rows of b, one line each: key, account/portfolio, date, quantity at price, amount,
// settlement.
func (b *books) sales() []string {
	var out []string
	for _, r := range b.rows {
		if strings.HasPrefix(r.Key, sellPrefix) {
			out = append(out, fmt.Sprintf("%s %s/%s %s %s at %s %s %s %s %s", r.Key, r.AccountID, r.PortfolioID, r.Date,
				r.Quantity, r.Price, r.Amount.Amount, r.Amount.Currency, r.Settlement, r.InstrumentID))
		}
	}
	return out
}

// sellParams is the view sell's parameters for code, as the panel's Sell button gives them, with the screen's scope.
func sellParams(code string, scope ...string) map[string]string {
	p := map[string]string{"series": code, "instrumentId": instrument(code)}
	for k, v := range kv(scope...) {
		p[k] = v
	}
	return p
}

// saleView is the view sell of code in the scope params with values, as the core reads it: what it shows, and the
// view, none of its words holding a date.
func saleView(t *testing.T, m *memory, b *books, params, values map[string]string) (string, *ui.ReadTree) {
	t.Helper()
	v := reader{t}.view(sellView(m, b, sdk.ViewRequest{Params: params, Values: values}))
	noDateInView(t, v)
	lines, _ := shown(v)
	return strings.Join(lines, "\n"), v
}

// sellAct runs the action sell of code with values in the flow flow, as the core reads its result.
func sellAct(t *testing.T, m *memory, b *books, code, flow string, values map[string]string) sdk.ActionResult {
	t.Helper()
	r, err := sell(m, b, sdk.ActionRequest{Params: sellParams(code), Values: values, FlowKey: &flow})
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

// TestSellingRecordsOneSellRow: Sell commits one batch, one sell of the face at the buy-back price ÷ 100, its amount
// the total, face × (buy-back price + accrued interest) ÷ 100 rounded, under sell/<code>/<flow key>, settled as chosen,
// in the position's instrument; it answers close and enqueues the coupons job.
func TestSellingRecordsOneSellRow(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-25")
	b.buy("A291025Q26", "acc-1", "pf-1", "2026-11-02", "1000000")
	r := sellAct(t, m, b, "A291025Q26", "flow-1", values("portfolioId=pf-1", "date=2026-11-23", "face=500000",
		"cash=false", "source=quote"))
	if _, ok := r.(sdk.CloseResult); !ok {
		t.Fatalf("%#v", r)
	}
	// 500,000 × (99 + 0.7772) ÷ 100 = 498,886: MÁK's buy-back price and accrued interest of 2026-11-23.
	checkLines(t, "sales", b.sales(), []string{
		"sell/A291025Q26/flow-1 acc-1/pf-1 2026-11-23 500000 at 0.99 498886 HUF external inst-A291025Q26",
	})
	checkLines(t, "enqueued", b.enqueued, []string{"coupons"})
}

// TestASaleWithoutTheSwitchIsExternal: a sale saved without touching the cash switch is paid into outside Grodt.
func TestASaleWithoutTheSwitchIsExternal(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-25")
	b.buy("A291025Q26", "acc-1", "", "2026-11-02", "1000000")
	if r := sellAct(t, m, b, "A291025Q26", "flow-1", values("date=2026-11-23", "face=100000")); r.ResultType() != "close" {
		t.Fatalf("%#v", r)
	}
	checkLines(t, "sales", b.sales(), []string{
		"sell/A291025Q26/flow-1 acc-1/ 2026-11-23 100000 at 0.99 99777 HUF external inst-A291025Q26",
	})
}

// startsOn is the values the form's fields start on, by name, and its fields' names in order.
func startsOn(form sdk.Node) (map[string]string, string) {
	out := map[string]string{}
	var names []string
	var walk func(nodes []sdk.Node)
	walk = func(nodes []sdk.Node) {
		for _, f := range nodes {
			switch f.Type {
			case "Group":
				if ch, ok := f.Props["children"].([]sdk.Node); ok {
					walk(ch)
				}
			case "Submit":
			case "Switch":
				name, _ := f.Props["name"].(string)
				names = append(names, name)
				checked, _ := f.Props["checked"].(bool)
				out[name] = fmt.Sprint(checked)
			default:
				name, _ := f.Props["name"].(string)
				if name == "" {
					continue
				}
				names = append(names, name)
				if dv, ok := f.Props["defaultValue"].(string); ok && dv != "" {
					out[name] = dv
				}
			}
		}
	}
	if ch, ok := form.Props["children"].([]sdk.Node); ok {
		walk(ch)
	}
	return out, strings.Join(names, " ")
}

// priceDoc stores MÁK's price of code for the settle date with its buy-back price and accrued interest, "" for none.
func priceDoc(t *testing.T, m *memory, code, date, bid, accrued string) {
	t.Helper()
	p := Price{V: 1, Code: code, Date: date, Bid: optionalDecimal(bid), Accrued: optionalDecimal(accrued)}
	if err := m.put(colPrices, p.key(), p); err != nil {
		t.Fatal(err)
	}
}

// TestTheSaleFormStartsOnThePositionHoldingTheMost: the account and portfolio start on the position of the screen's
// scope holding the most face today, the date on today; the form says the face held there on the sale date.
func TestTheSaleFormStartsOnThePositionHoldingTheMost(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-25")
	b.buy("A291025Q26", "acc-1", "pf-1", "2026-11-02", "300000")
	b.buy("A291025Q26", "acc-2", "", "2026-11-02", "700000")
	b.buy("A270722Q24", "acc-1", "", "2026-11-02", "900000") // another series

	all, v := saleView(t, m, b, sellParams("A291025Q26"), nil)
	start, names := startsOn(formOf(t, v))
	checkLines(t, "everything", []string{start["accountId"], start["portfolioId"], start["date"]},
		[]string{"acc-2", "", "2026-11-25"})
	if start["cash"] != "false" {
		t.Errorf("cash starts %q, want false", start["cash"])
	}
	if names != "face source date portfolioId accountId cash" {
		t.Errorf("fields %s", names)
	}
	contains(t, all,
		"# Sell back · 2029/Q2 · A291025Q26",
		"The Treasury (Magyar Államkincstár) buys it back at MÁK's buy-back price of the day plus the day's accrued "+
			"interest, with no fee. A sale through a bank, or one MÁK quotes no price for: enter the figures from your "+
			"statement.",
		"Face you hold here | In this account and portfolio, at the end of the sale date | 700000 HUF | ",
		"field Face amount · HUF",
		"To work out the sale: enter the face amount.",
		"field Keep the money in the account",
		"field Price: MÁK's quote / My statement",
		"submit Add sale",
	)
	if got := targets(v)["Add sale"]; got != "action sell instrumentId=inst-A291025Q26 series=A291025Q26" {
		t.Errorf("submit %s", got)
	}

	// The screen of acc-1: its position.
	all, v = saleView(t, m, b, sellParams("A291025Q26", "accountId=acc-1"), nil)
	start, _ = startsOn(formOf(t, v))
	checkLines(t, "acc-1", []string{start["accountId"], start["portfolioId"]}, []string{"acc-1", "pf-1"})
	contains(t, all, "Face you hold here | In this account and portfolio, at the end of the sale date | 300000 HUF | ")

	// More than held: the error holds no amount, the face held is a money value over it.
	all, _ = saleView(t, m, b, sellParams("A291025Q26", "accountId=acc-1"), values("accountId=acc-1",
		"portfolioId=pf-1", "date=2026-11-23", "face=300001"))
	contains(t, all,
		"Face you hold here | In this account and portfolio, at the end of the sale date | 300000 HUF | ",
		"To work out the sale: more than you hold in this account and portfolio at the end of that day.",
	)

	// As the user types: their account and no portfolio, which holds none; the statement's two fields.
	all, v = saleView(t, m, b, sellParams("A291025Q26"), values("date=2026-11-23", "face=1000", "source=statement"))
	_, names = startsOn(formOf(t, v))
	if names != "face source statementPrice statementTotal date portfolioId accountId cash" {
		t.Errorf("fields %s", names)
	}
	contains(t, all,
		"Face you hold here | In this account and portfolio, at the end of the sale date | 0 HUF | ",
		"To work out the sale: you hold none of it in this account and portfolio at the end of that day.",
		"field Buy-back price · %",
		"field Total received · HUF",
	)
}

// TestTheSaleQuote: MÁK's buy-back price of the day by the price rule, the accrued interest of the day, the face and
// the total, face × (buy-back price + accrued interest) ÷ 100 rounded half away from zero, each with where it comes
// from.
func TestTheSaleQuote(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-25")
	b.buy("A291025Q26", "acc-1", "", "2026-11-02", "1000000")
	b.buy("C291025U26", "acc-1", "", "2026-11-02", "5000")
	b.buy("N271114", "acc-1", "", "2025-11-02", "100000")

	all, _ := saleView(t, m, b, sellParams("A291025Q26"), values("date=2026-11-23", "face=500000"))
	contains(t, all,
		"# MÁK's buy-back quote",
		"Sale date |  | 2026-11-23 | ",
		"Buy-back price, % of par | MÁK's price for that day | 99 | ",
		"Price published for |  | 2026-11-23 | ",
		"Accrued interest, % of par | MÁK's figure that day | 0.7772 | ",
		"Face amount |  | 500000 HUF | ",
		"Total | Rounded to whole forints | 498886 HUF | ", // 500,000 × 99.7772 ÷ 100
	)

	// The Swift app's recorded case (BondPurchasePricingTests): 1,001 Ft at 99.123 with 0.456 is 996.78579, 997 Ft.
	priceDoc(t, m, "A291025Q26", "2026-11-24", "99.123", "0.456")
	all, _ = saleView(t, m, b, sellParams("A291025Q26"), values("date=2026-11-24", "face=1001"))
	contains(t, all, "Total | Rounded to whole forints | 997 HUF | ")

	// A euro series at the next business day's buy-back price, with the sale day's accrued interest, to the cent.
	priceDoc(t, m, "C291025U26", "2026-11-24", "", "0.456")
	priceDoc(t, m, "C291025U26", "2026-11-25", "99.123", "")
	all, _ = saleView(t, m, b, sellParams("C291025U26"), values("date=2026-11-24", "face=1001"))
	contains(t, all,
		"Buy-back price, % of par | MÁK's price for the next business day, as the Treasury settles a euro series | "+
			"99.123 | ",
		"Price published for |  | 2026-11-25 | ",
		"Accrued interest, % of par | MÁK's figure that day | 0.456 | ",
		"Total | Rounded to the cent | 996.79 EUR | ",
	)

	// A day without a price, within 5 days of one: estimated, with the day's own accrued interest.
	b2 := newBooks(t, "2026-11-27")
	b2.buy("A291025Q26", "acc-1", "", "2026-11-02", "1000000")
	all, _ = saleView(t, stored(t), b2, sellParams("A291025Q26"), values("date=2026-11-26", "face=1000000"))
	contains(t, all,
		"Estimated: there is no buy-back price for that day, so it is taken from the dates below.",
		"Buy-back price, % of par | Estimated: MÁK's price of a day within 5 days | 99 | ",
		"Price published for |  | 2026-11-23 | ",
		"Accrued interest, % of par | Act/Act, at the period's rate since its first day, below | 0.822 | ",
		"Period's rate a year |  | ratio 0.055 | ",
	)

	// MÁP Plusz N2027/46 in its par window: 100 % plus the day's accrued interest.
	all, _ = saleView(t, m, b, sellParams("N271114"), values("date=2026-11-23", "face=100000"))
	contains(t, all,
		"In MÁP Plusz's par window: MÁK buys it back at 100 % plus the accrued interest, whatever its daily price.",
		"Buy-back price, % of par | The par window: MÁK buys it back at 100 % | 100 | ",
		"Par window's last day |  | 2026-11-23 | ",
	)
}

// TestTheSalesStatementFigures: the statement's three cases, as a purchase's: the total alone, the buy-back price
// alone, or both; and the action records the total exactly.
func TestTheSalesStatementFigures(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-25")
	b.buy("A291025Q26", "acc-1", "", "2026-11-02", "1000000")
	all, _ := saleView(t, m, b, sellParams("A291025Q26"), values("date=2026-11-23", "face=1000000",
		"source=statement", "statementTotal=990000"))
	contains(t, all,
		"# Your statement's sale",
		"Buy-back price, % of par | Your total less the accrued interest | 98.2228 | ", // 99 − 0.7772
		"Accrued interest, % of par | MÁK's figure that day | 0.7772 | ",
		"Total | As on your statement | 990000 HUF | ",
	)
	all, _ = saleView(t, m, b, sellParams("A291025Q26"), values("date=2026-11-23", "face=1000000",
		"source=statement", "statementPrice=98.5"))
	contains(t, all,
		"Buy-back price, % of par | From your statement | 98.5 | ",
		"Total | Rounded to whole forints | 992772 HUF | ", // 1,000,000 × 99.2772 ÷ 100
	)
	all, _ = saleView(t, m, b, sellParams("A291025Q26"), values("date=2026-11-23", "face=1000000",
		"source=statement", "statementPrice=99", "statementTotal=997773"))
	contains(t, all,
		"Accrued interest, % of par | Your total less the buy-back price | 0.7773 | ",
		"Total | As on your statement | 997773 HUF | ",
	)

	// A total less than the face amount at the buy-back price: the error holds no amount, and the least total is a
	// money value beside it.
	all, _ = saleView(t, m, b, sellParams("A291025Q26"), values("date=2026-11-23", "face=1000000",
		"source=statement", "statementPrice=99", "statementTotal=989999"))
	contains(t, all,
		"Less than the face amount at the buy-back price.",
		"Least total at that buy-back price | The face amount at it, rounded | 990000 HUF | ",
	)
	if r := sellAct(t, m, b, "A291025Q26", "flow-least", values("date=2026-11-23", "face=1000000",
		"source=statement", "statementPrice=99", "statementTotal=989999")); r.ResultType() != "fieldErrors" {
		t.Errorf("%#v", r)
	}

	r := sellAct(t, m, b, "A291025Q26", "flow-1", values("date=2026-11-23", "face=1000000", "cash=true",
		"source=statement", "statementTotal=990000"))
	if r.ResultType() != "close" {
		t.Fatalf("%#v", r)
	}
	checkLines(t, "sales", b.sales(), []string{
		"sell/A291025Q26/flow-1 acc-1/ 2026-11-23 1000000 at 0.982228 990000 HUF cash inst-A291025Q26",
	})
}

// TestSellingRefusesWhatTheUserCanMend: each wrong value is an error beside its field, nothing is written and the
// coupons job is not enqueued.
func TestSellingRefusesWhatTheUserCanMend(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2027-01-22")
	b.buy("A291025Q26", "acc-1", "", "2026-11-02", "1000000")
	b.buy("A270122Q24", "acc-1", "", "2026-11-02", "1000000")
	b.buy("D270120", "acc-1", "", "2026-11-02", "100000")
	for _, tt := range []struct {
		code   string
		values map[string]string
		field  string
		want   string
	}{
		{"A291025Q26", values("face=1000"), "date", "Pick the sale date."},
		{"A291025Q26", values("date=2026-10-01", "face=1000"), "date", "Before the series' issue date."},
		{"A291025Q26", values("date=2027-01-23", "face=1000"), "date", "After today."},
		// FixMÁP 2027/Q1 matures on Friday 2027-01-22.
		{"A270122Q24", values("date=2027-01-22", "face=1000"), "date",
			"On or after the day MÁK redeems the series at par."},
		// MÁK buys none back from Wednesday 2027-01-20, the second business day before.
		{"A270122Q24", values("date=2027-01-20", "face=1000"), "date",
			"MÁK buys none back in the last 2 business days before maturity: enter the figures from your statement."},
		{"A291025Q26", values("date=2026-11-23", "face=1000001"), "face",
			"More than you hold in this account and portfolio at the end of that day."},
		{"A291025Q26", values("date=2026-11-01", "face=1"), "face",
			"You hold none of it in this account and portfolio at the end of that day."},
		{"A291025Q26", values("portfolioId=pf-1", "date=2026-11-23", "face=1"), "face",
			"You hold none of it in this account and portfolio at the end of that day."},
		{"D270120", values("date=2026-11-23", "face=15000"), "face",
			"A multiple of 10000 HUF: the face of one DKJ is 10000 HUF."},
		{"A291025Q26", values("date=2026-11-23", "face=-5"), "face", "Must be more than zero."},
		{"A291025Q26", values("date=2026-11-23", "face=1000", "cash=card"), "cash",
			"Choose whether it uses the account's cash."},
		// D270120's newest buy-back price is of 2026-11-23, 8 days before.
		{"D270120", values("date=2026-12-01", "face=10000"), "source",
			"MÁK published no buy-back price of D270120 for that day, nor one within 5 days of it. Enter the figures " +
				"from your statement."},
		{"A291025Q26", values("date=2026-11-23", "face=1000", "source=statement"), "statementPrice",
			"Enter the buy-back price or the total from your statement, or both."},
		{"A291025Q26", values("date=2026-11-23", "face=1000", "source=statement", "statementTotal=990.5"),
			"statementTotal", "HUF has 0 decimals: enter the total as on the statement."},
	} {
		r := sellAct(t, m, b, tt.code, "flow", tt.values)
		fe, ok := r.(sdk.FieldErrorsResult)
		if !ok || fe.Fields[tt.field] != tt.want {
			t.Errorf("%v: %#v", tt.values, r)
		}
		if dateInText.MatchString(fe.Fields[tt.field]) {
			t.Errorf("a date in the error %q", fe.Fields[tt.field])
		}
	}
	if len(b.sales()) != 0 || len(b.enqueued) != 0 {
		t.Errorf("sold %v, enqueued %v", b.sales(), b.enqueued)
	}

	// From the statement, a sale in the last 2 business days is taken: after the last coupon's record date, at
	// the total less no accrued interest.
	r := sellAct(t, m, b, "A270122Q24", "flow", values("date=2027-01-21", "face=1000000", "cash=true",
		"source=statement", "statementTotal=999500"))
	if r.ResultType() != "close" {
		t.Fatalf("%#v", r)
	}
	checkLines(t, "sales", b.sales(), []string{
		"sell/A270122Q24/flow acc-1/ 2027-01-21 1000000 at 0.9995 999500 HUF cash inst-A270122Q24",
	})
}

// TestASaleIsRecordedOnceAFlow: the same flow key twice is one row and one enqueue, two flows two; the core's
// refusals are messages and enqueue nothing; an enqueue that fails still closes.
func TestASaleIsRecordedOnceAFlow(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-25")
	b.buy("A291025Q26", "acc-1", "", "2026-11-02", "1000000")
	v := values("date=2026-11-23", "face=100000", "cash=true")
	for _, flow := range []string{"flow-1", "flow-1", "flow-2"} {
		if r := sellAct(t, m, b, "A291025Q26", flow, v); r.ResultType() != "close" {
			t.Fatalf("%s: %#v", flow, r)
		}
	}
	checkLines(t, "sales", b.sales(), []string{
		"sell/A291025Q26/flow-1 acc-1/ 2026-11-23 100000 at 0.99 99777 HUF cash inst-A291025Q26",
		"sell/A291025Q26/flow-2 acc-1/ 2026-11-23 100000 at 0.99 99777 HUF cash inst-A291025Q26",
	})
	checkLines(t, "enqueued", b.enqueued, []string{"coupons", "coupons"})

	// The core's quantity guard: the owner sold 850,000 on 2026-11-24, so 100,000 more on 2026-11-23 leaves the
	// position below zero then.
	b.transact("sell", "A291025Q26", "acc-1", "", "2026-11-24", "750000")
	r := sellAct(t, m, b, "A291025Q26", "flow-3", v)
	if msg, ok := r.(sdk.MessageResult); !ok || msg.Text != "Not sold: The position would hold less than nothing." {
		t.Errorf("%#v", r)
	}

	// A sale the owner deleted stays deleted.
	b.deleted["sell/A291025Q26/flow-4"] = true
	r = sellAct(t, m, b, "A291025Q26", "flow-4", values("date=2026-11-23", "face=1000"))
	if msg, ok := r.(sdk.MessageResult); !ok || msg.Text != "Not sold: you deleted this sale. Open Sell again to "+
		"record it anew." {
		t.Errorf("%#v", r)
	}
	b.refused = &sdk.Refusal{Code: "key_reused", Reason: "the key was used"}
	r = sellAct(t, m, b, "A291025Q26", "flow-5", values("date=2026-11-23", "face=1000"))
	if msg, ok := r.(sdk.MessageResult); !ok || !strings.Contains(msg.Text, "recorded already, with other figures") {
		t.Errorf("%#v", r)
	}
	checkLines(t, "enqueued after refusals", b.enqueued, []string{"coupons", "coupons"})

	b.refused, b.enqueueErr = nil, fmt.Errorf("the core is down")
	if r := sellAct(t, m, b, "A291025Q26", "flow-6", values("date=2026-11-23", "face=1000")); r.ResultType() != "close" {
		t.Errorf("%#v", r)
	}
	if len(b.sales()) != 3 {
		t.Errorf("%v", b.sales())
	}
}

// TestASaleAfterTheRecordDateKeepsTheCoupon: a sale between a coupon's record date (E-2) and its payment pays no
// accrued interest, and the coupons job still posts that coupon to the seller, and the next one to nobody.
func TestASaleAfterTheRecordDateKeepsTheCoupon(t *testing.T) {
	m := stored(t)
	// FixMÁP 2027/Q3 pays Thursday 2026-10-22; its record date is Tuesday 2026-10-20.
	bid(t, m, "A270722Q24", "2026-10-21", "99.5")
	b := newBooks(t, "2026-10-21")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-25", "1000000")
	values := values("portfolioId=pf-a", "date=2026-10-21", "face=1000000")
	all, _ := saleView(t, m, b, sellParams("A270722Q24"), values)
	contains(t, all,
		"After the record date of a coupon: the sale pays no accrued interest, and the coupon paid on the date below "+
			"stays yours.",
		"Accrued interest, % of par | Nothing: after the record date of the coupon paid on the date below, which "+
			"goes to the seller | 0 | ",
		"Coupon paid on |  | 2026-10-22 | ",
		"Total | Rounded to whole forints | 995000 HUF | ",
	)
	if r := sellAct(t, m, b, "A270722Q24", "flow-1", values); r.ResultType() != "close" {
		t.Fatalf("%#v", r)
	}
	b.day = "2027-02-01"
	runPay(t, m, b)
	got := ledgerCoupons(b, "A270722Q24", "acc-1", "pf-a")
	if last := got[len(got)-1]; last != "2026-10-22 17500 HUF" {
		t.Errorf("coupons %v", got)
	}

	// BMÁP 2028/R on 2026-11-23, after its record date of 2026-11-20: nothing, as MÁK's own figure says too.
	b = newBooks(t, "2026-11-23")
	b.buy("A280824R25", "acc-1", "", "2025-02-27", "1000000")
	all, _ = saleView(t, m, b, sellParams("A280824R25"), map[string]string{"accountId": "acc-1",
		"date": "2026-11-23", "face": "1000000"})
	contains(t, all,
		"Accrued interest, % of par | Nothing: after the record date of the coupon paid on the date below, which "+
			"goes to the seller | 0 | ",
		"Coupon paid on |  | 2026-11-24 | ",
	)
}

// TestASaleOnTheWeekendBeforeAPaymentPaysNoAccruedInterest: a coupon date on a Saturday is paid on the Monday, so a
// sale on the Sunday is after the record date and before the payment: it pays no accrued interest, though the day is
// in the next period, and the coupon stays the seller's. So does the panel's buy-back amount.
func TestASaleOnTheWeekendBeforeAPaymentPaysNoAccruedInterest(t *testing.T) {
	m := stored(t)
	// FixMÁP 2029/Q1's coupon date Saturday 2026-10-24 is paid Monday 2026-10-26; its record date is Wednesday
	// 2026-10-21, Friday 2026-10-23 being a holiday.
	bid(t, m, "A290724Q26", "2026-10-25", "99.5")
	b := newBooks(t, "2026-10-25")
	b.buy("A290724Q26", "acc-1", "", "2026-10-01", "1000000")
	v := values("date=2026-10-25", "face=1000000", "cash=true")
	all, _ := saleView(t, m, b, sellParams("A290724Q26"), v)
	contains(t, all,
		"After the record date of a coupon: the sale pays no accrued interest, and the coupon paid on the date below "+
			"stays yours.",
		"Accrued interest, % of par | Nothing: after the record date of the coupon paid on the date below, which "+
			"goes to the seller | 0 | ",
		"Coupon paid on |  | 2026-10-26 | ",
		"Total | Rounded to whole forints | 995000 HUF | ",
	)
	// From the statement's price alone, the same.
	all, _ = saleView(t, m, b, sellParams("A290724Q26"), values("date=2026-10-25", "face=1000000",
		"source=statement", "statementPrice=99.4"))
	contains(t, all, "Total | Rounded to whole forints | 994000 HUF | ")

	panel := strings.Join(section(panelLines(t, m, b, "A290724Q26", nil), "Buy-back today"), "\n")
	contains(t, panel,
		"Buy-back amount: 995000 HUF",
		"Accrued interest today, % of par | Nothing: after the record date of the coupon paid on the date below, "+
			"which goes to the seller | 0 | ",
	)

	if r := sellAct(t, m, b, "A290724Q26", "flow-1", v); r.ResultType() != "close" {
		t.Fatalf("%#v", r)
	}
	checkLines(t, "sales", b.sales(), []string{
		"sell/A290724Q26/flow-1 acc-1/ 2026-10-25 1000000 at 0.995 995000 HUF cash inst-A290724Q26",
	})
}

// TestBuyingEnqueuesTheCouponsJob: a committed buy enqueues the coupons job once; a refused one does not.
func TestBuyingEnqueuesTheCouponsJob(t *testing.T) {
	m, b := stored(t), newBook(t)
	v := values("date=2026-11-23", "face=1000")
	for _, flow := range []string{"flow-1", "flow-1"} {
		if r := act(t, m, b, "A291025Q26", flow, v); r.ResultType() != "close" {
			t.Fatalf("%#v", r)
		}
	}
	act(t, m, b, "A291025Q26", "flow-2", values("face=1000"))
	b.refuse = &sdk.Refusal{Code: "insufficient_cash", Reason: "No cash."}
	act(t, m, b, "A291025Q26", "flow-3", v)
	checkLines(t, "enqueued", b.enqueued, []string{"coupons"})
}

// TestThePanelsSellButton: the buy-back section's Sell opens the view sell with the series and the screen's scope,
// while the scope holds face today and the series has not matured.
func TestThePanelsSellButton(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-23")
	b.buy("A270722Q24", "acc-1", "pf-a", "2024-11-25", "1000000")
	panel := func(code string, scope ...string) (*ui.ReadTree, []string) {
		params := map[string]string{"instrumentId": instrument(code)}
		for k, v := range kv(scope...) {
			params[k] = v
		}
		v := reader{t}.view(holdingPanel(m, b, sdk.ViewRequest{Params: params}))
		lines, _ := shown(v)
		return v, section(lines, "Buy-back today")
	}
	v, lines := panel("A270722Q24", "accountId=acc-1", "portfolioId=pf-a")
	contains(t, strings.Join(lines, "\n"), "button Sell")
	if got := targets(v)["Sell"]; got != "view sell accountId=acc-1 instrumentId=inst-A270722Q24 "+
		"portfolioId=pf-a series=A270722Q24" {
		t.Errorf("Sell %s", got)
	}
	if v, _ = panel("A270722Q24"); targets(v)["Sell"] != "view sell instrumentId=inst-A270722Q24 series=A270722Q24" {
		t.Errorf("Sell %s", targets(v)["Sell"])
	}
	if _, lines = panel("A270722Q24", "accountId=acc-2"); strings.Contains(strings.Join(lines, "\n"), "button Sell") {
		t.Errorf("Sell where nothing is held:\n%s", strings.Join(lines, "\n"))
	}

	// In the last 2 business days MÁK buys none back, but a sale from the statement is taken.
	b = newBooks(t, "2027-01-21")
	b.buy("A270122Q24", "acc-1", "", "2026-11-02", "1000000")
	_, lines = panel("A270122Q24")
	contains(t, strings.Join(lines, "\n"), "button Sell")
	b.day = "2027-01-22"
	if _, lines = panel("A270122Q24"); strings.Contains(strings.Join(lines, "\n"), "button Sell") {
		t.Errorf("Sell after maturity:\n%s", strings.Join(lines, "\n"))
	}
}

// TestThePanelOfASeriesSoldBack: once the owner's own buy is sold back whole with the plugin's sale, the panel still
// finds the series from the sale's key, and shows its terms, with nothing to sell.
func TestThePanelOfASeriesSoldBack(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-25")
	b.transact("buy", "A291025Q26", "acc-1", "", "2026-11-02", "1000")
	if r := sellAct(t, m, b, "A291025Q26", "flow-1", values("date=2026-11-23", "face=1000")); r.ResultType() != "close" {
		t.Fatalf("%#v", r)
	}
	all := strings.Join(panelLines(t, m, b, "A291025Q26", nil), "\n")
	contains(t, all, "Nothing of it is held today here, so there is nothing to sell back.", "# Terms")
}
