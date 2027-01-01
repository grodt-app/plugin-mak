package main

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/grodt-app/grodt/sdk"
	"github.com/grodt-app/grodt/sdk/ui"
)

// mine stores a user's manual price of code on date in m, as the action price-save keeps it: ask the sale price, bid
// the buy-back price, "" for none.
func mine(t *testing.T, m *memory, code, date, ask, bid string) {
	t.Helper()
	p := ManualPrice{V: 1, Code: code, Date: date, Ask: optionalDecimal(ask), Bid: optionalDecimal(bid)}
	if err := m.put(colManualPrices, p.key(), p); err != nil {
		t.Fatal(err)
	}
}

// TestAManualPriceIsTheDaysPrice: a user's own price of a day comes before MÁK's price of that day, on either side;
// the other side is still MÁK's.
func TestAManualPriceIsTheDaysPrice(t *testing.T) {
	m := stored(t)
	u := m.as("user-1")
	mine(t, u, "A270722Q24", "2026-11-23", "", "98.5")
	mine(t, u, "A291025Q26", "2026-11-23", "99.75", "")
	for _, tt := range []struct {
		name, code string
		side       side
		want       string
	}{
		{"a buy-back price before MÁK's", "A270722Q24", buyBack, "98.5 manual 2026-11-23 (yours)"},
		{"a sale price before MÁK's", "A291025Q26", sale, "99.75 manual 2026-11-23 (yours)"},
		{"the other side is still MÁK's", "A291025Q26", buyBack, "99 published 2026-11-23"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := said(t, u, tt.code, "2026-11-23", tt.side); got != tt.want {
				t.Errorf("%q, want %q", got, tt.want)
			}
		})
	}
	// Another owner never sees it.
	if got, want := said(t, m.as("user-2"), "A270722Q24", "2026-11-23", buyBack), "99 published 2026-11-23"; got != want {
		t.Errorf("another owner: %q, want %q", got, want)
	}
}

// TestAManualPriceEndsAnInterpolation: a day with no price of its own is interpolated between the nearest prices on
// both sides, the user's or MÁK's, the user's when as near; and taken from one within 5 days, for a buy-back price.
func TestAManualPriceEndsAnInterpolation(t *testing.T) {
	m := stored(t)
	u := m.as("user-1")
	// FixMÁP 2027/Q3: MÁK's 99 on 2026-11-23; the user's 99.5 on 2026-11-27.
	mine(t, u, "A270722Q24", "2026-11-27", "", "99.5")
	// DKJ D270120: MÁK's sale price 99.2643 on 2026-11-23; the user's 99.36 on 2026-11-30, and MÁK's 99.5 then too.
	mine(t, u, "D270120", "2026-11-30", "99.36", "")
	priced(t, m, "D270120", "2026-11-30", "99.5", "0")
	for _, tt := range []struct {
		name, code, date string
		side             side
		want             string
	}{
		{"between MÁK's and the user's", "A270722Q24", "2026-11-25", buyBack,
			"99.25 interpolated 2026-11-23 2026-11-27 (yours)"},
		{"the user's within 5 days", "A270722Q24", "2026-12-02", buyBack, "99.5 nearby 2026-11-27 (yours)"},
		{"not past 5 days", "A270722Q24", "2026-12-03", buyBack,
			"none: MÁK published no buy-back price of 2027/Q3 for 2026-12-03, nor one within 5 days of it."},
		// 99.2643 + (99.36 − 99.2643) × 2 ÷ 7: the user's price of 2026-11-30 before MÁK's of the same day.
		{"a sale price, the user's before MÁK's of the same day", "D270120", "2026-11-25", sale,
			"99.291643 interpolated 2026-11-23 2026-11-30 (yours)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := said(t, u, tt.code, tt.date, tt.side); got != tt.want {
				t.Errorf("%q, want %q", got, tt.want)
			}
		})
	}
	// Another owner interpolates between MÁK's alone.
	if got, want := said(t, m.as("user-2"), "D270120", "2026-11-25", sale),
		"99.331643 interpolated 2026-11-23 2026-11-30"; got != want {
		t.Errorf("another owner: %q, want %q", got, want)
	}
}

// TestAManualPriceInTheRulesOfTheDay: the user's price of a day comes before the par window, as the spec orders the
// rule; not in the last 2 business days before maturity, when MÁK buys none back; and for a euro series it
// is the buy-back price of its own day only, standing, as an end of an estimate, where MÁK's price for the next
// business day does (rule 16).
func TestAManualPriceInTheRulesOfTheDay(t *testing.T) {
	m := stored(t)
	u := m.as("user-1")
	mine(t, u, "N271114", "2026-11-23", "", "99.8")    // N2027/46, in its par window until 2026-11-23
	mine(t, u, "A270122Q24", "2027-01-20", "", "99.9") // FixMÁP 2027/Q1, its second business day before maturity
	mine(t, u, "C270922U24", "2026-11-23", "", "98.7") // EMÁP: MÁK's price for 2026-11-24 is next
	bid(t, m, "C270922U24", "2026-11-24", "99.1")
	mine(t, u, "C270922U24", "2026-11-27", "", "98.9") // a Friday: it stands for Monday 2026-11-30
	mine(t, u, "C270922U24", "2026-12-05", "", "99.3") // a Saturday: it stands for Monday 2026-12-07
	for _, tt := range []struct {
		name, code, date, want string
	}{
		{"before the par window", "N271114", "2026-11-23", "99.8 manual 2026-11-23 (yours)"},
		{"the par window's other days are still 100 %", "N271114", "2026-11-20",
			"100 par window from 2026-11-17 to 2026-11-23"},
		{"not in the last 2 business days", "A270122Q24", "2027-01-20",
			"none: MÁK buys none back from 2027-01-20: it redeems it at par on 2027-01-22."},
		{"a euro series: the user's of the day", "C270922U24", "2026-11-23", "98.7 manual 2026-11-23 (yours)"},
		// Settled on Thursday 2026-11-26: between the user's price of Monday, which stands for Tuesday as MÁK's 99.1
		// does, and theirs of Friday, which stands for the Monday after: 98.7 + 0.2 × 2 ÷ 6.
		{"a euro series: the user's prices where their settle dates stand", "C270922U24", "2026-11-25",
			"98.7667 interpolated 2026-11-23 (yours) 2026-11-27 (yours)"},
		// Rule 16: a manual price is its own day's price only. Another day's settled the same business day is an
		// estimate, the nearest there can be.
		{"a euro series on a Saturday: the user's of the Friday, settled the same Monday, an estimate", "C270922U24",
			"2026-11-28", "98.9 nearby 2026-11-27 (yours)"},
		{"a euro series on a Friday: the user's of the Saturday, settled the same Monday, an estimate", "C270922U24",
			"2026-12-04", "99.3 nearby 2026-12-05 (yours)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := said(t, u, tt.code, tt.date, buyBack); got != tt.want {
				t.Errorf("%q, want %q", got, tt.want)
			}
		})
	}
}

// TestAManualPriceNeverEntersAValue: a bond's value on any date is the same with the user's prices as without them;
// it stays pulled to par (rule 16, rule 9).
func TestAManualPriceNeverEntersAValue(t *testing.T) {
	m := stored(t)
	u := m.as("user-1")
	dates := []string{"2026-10-02", "2026-11-23", "2026-11-25", "2027-01-22"}
	p := position(t, u, "A291025Q26", lot("2026-10-02", "", "1", "1000000"))
	before := valued(t, u, dates, p)
	for _, d := range dates {
		mine(t, u, "A291025Q26", d, "90", "80")
	}
	if after := valued(t, u, dates, p); !slices.Equal(after[0], before[0]) {
		t.Errorf("valued %v with the user's prices, %v without", after[0], before[0])
	}
}

// TestAPurchaseTakesTheUsersPrice: the purchase quote of a day the user has a sale price of takes theirs, marked as
// theirs, and an estimate says which of its ends is theirs.
func TestAPurchaseTakesTheUsersPrice(t *testing.T) {
	m, b := stored(t), newBook(t)
	u := m.as("user-1")
	mine(t, u, "A291025Q26", "2026-11-23", "99.75", "")
	all, _ := buyView(t, u, b, "A291025Q26", values("date=2026-11-23", "face=1000000"))
	contains(t, all,
		"Clean price, % of par | Your price that day | 99.75 | ",
		"Accrued interest, % of par | MÁK's figure that day | 0.7772 | ",
		"Total | Rounded to whole forints | 1005272 HUF | ", // 1,000,000 × (99.75 + 0.7772) ÷ 100
	)
	if r := act(t, u, b, "A291025Q26", "f1", values("date=2026-11-23", "face=1000000")); r.ResultType() != "close" {
		t.Fatalf("%+v", r)
	}
	var p Purchase
	if err := json.Unmarshal(b.docs[buyKey("A291025Q26", "f1")], &p); err != nil {
		t.Fatal(err)
	}
	if p.Price != "manual" || !p.Clean.Equal(num("99.75")) || !p.Amount.Equal(num("1005272")) {
		t.Errorf("the purchase's details: %+v", p)
	}

	// Another owner's quote is MÁK's.
	all, _ = buyView(t, m.as("user-2"), b, "A291025Q26", values("date=2026-11-23", "face=1000000"))
	contains(t, all, "Clean price, % of par | MÁK's sale price that day | 100 | ")

	// An estimate between MÁK's price and the user's.
	priced(t, m, "D270120", "2026-11-30", "99.5", "0")
	mine(t, u, "D270120", "2026-11-30", "99.36", "")
	all, _ = buyView(t, u, b, "D270120", values("date=2026-11-25", "face=1000000"))
	contains(t, all,
		"Clean price, % of par | Estimated | 99.291643 | ",
		"Estimated: no price was published or entered for that day. The clean price is interpolated by days "+
			"between the sale prices of the two dates below, yours or MÁK's; the accrued interest is computed for "+
			"that day.",
		"Price published before |  | 2026-11-23 | ",
		"Your price after |  | 2026-11-30 | ",
	)
}

// pricesOf is the view prices with params, as the core reads it, and what it shows, none of its words with a date.
func pricesOf(t *testing.T, s *memory, b *book, params map[string]string) ([]string, []listRow, *ui.ReadTree) {
	t.Helper()
	v := reader{t}.view(pricesView(s, b, sdk.ViewRequest{Params: params}))
	lines, rows := shown(v)
	noDateInText(t, lines)
	return lines, rows, v
}

// priceAct runs the action name with params and values, as the core reads its result.
func priceAct(t *testing.T, s *memory, b *book, name string, params, values map[string]string) sdk.ActionResult {
	t.Helper()
	req := sdk.ActionRequest{Params: params, Values: values, FlowKey: new("flow-1")}
	var r sdk.ActionResult
	var err error
	switch name {
	case "price-save":
		r, err = savePrice(s, b, req)
	case "price-delete":
		r, err = deletePrice(s, req)
	default:
		t.Fatalf("no action %s", name)
	}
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

// kv is a map of "key=value" each.
func kv(pairs ...string) map[string]string {
	out := map[string]string{}
	for _, p := range pairs {
		k, v, _ := strings.Cut(p, "=")
		out[k] = v
	}
	return out
}

// TestTheViewPricesEntersChangesAndDeletes: the view prices lists the user's prices of a series, newest first, each
// opening its own form, and has a form to enter one; price-save and price-delete each answer refresh.
func TestTheViewPricesEntersChangesAndDeletes(t *testing.T) {
	m, b := stored(t), newBook(t) // today is 2026-11-25
	u := m.as("user-1")
	series := kv("series=A270722Q24")
	// Only the user's own collection is written: the shared ones, which u refuses to write as the core does, and the
	// system's, stay as they are.
	before := m.snapshot()
	defer func() {
		if m.snapshot() != before {
			t.Error("a shared collection was written")
		}
	}()

	lines, rows, v := pricesOf(t, u, b, series)
	checkLines(t, "no price yet", lines, []string{
		"# Your prices · 2027/Q3 · A270722Q24",
		"Your own prices of this series, such as your bank's, in % of par. In your quotes, for buying, selling and " +
			"the buy-back amount, a price of yours is its day's price, before MÁK's, and an end of an estimate " +
			"between two days. Only you see them, and they never change the bond's value, which stays pulled to par.",
		"# Enter a price",
		"field Day",
		"field Sale price, % of par",
		"field Buy-back price, % of par",
		"submit Save",
		"# Your prices, newest first",
		"You have entered no price of 2027/Q3.",
	})
	if len(rows) != 0 || targets(v)["Save"] != "action price-save series=A270722Q24" {
		t.Errorf("rows %v, targets %v", rows, targets(v))
	}

	for _, values := range []map[string]string{
		kv("date=2026-11-24", "buyBack=98.5"),
		kv("date=2026-11-20", "sale=99.75", "buyBack=98.25"),
		kv("date=2026-11-23", "sale=99.5"),
	} {
		if r := priceAct(t, u, b, "price-save", series, values); r.ResultType() != "refresh" {
			t.Fatalf("%v: %+v", values, r)
		}
	}
	lines, rows, _ = pricesOf(t, u, b, series)
	checkLines(t, "the list", section(lines, "Your prices, newest first"), []string{
		"On the right each day's sale price, under it its buy-back price. Open one to change or delete it.",
		"2026-11-24 |  | No sale price | 98.5",
		"2026-11-23 |  | 99.5 | No buy-back price",
		"2026-11-20 |  | 99.75 | 98.25",
	})
	if got := *rows[0].Target; *got.View != "prices" || !maps.Equal(got.Params, kv("series=A270722Q24", "date=2026-11-24")) {
		t.Errorf("a row opens %+v", got)
	}
	if got, want := said(t, u, "A270722Q24", "2026-11-24", buyBack), "98.5 manual 2026-11-24 (yours)"; got != want {
		t.Errorf("the price saved: %q, want %q", got, want)
	}

	// Another owner sees none of them.
	if lines, _, _ := pricesOf(t, m.as("user-2"), b, series); !slices.Contains(lines, "You have entered no price of 2027/Q3.") {
		t.Errorf("another owner:\n%s", strings.Join(lines, "\n"))
	}

	// A row's form: the day, its prices, Save and Delete.
	day := kv("series=A270722Q24", "date=2026-11-20")
	lines, _, v = pricesOf(t, u, b, day)
	checkLines(t, "a price's form", section(lines, "Your price of the day"), []string{
		"Day |  | 2026-11-20 | ",
		"field Sale price, % of par",
		"field Buy-back price, % of par",
		"submit Save",
		"button Delete",
	})
	form := formOf(t, v)
	if got := fieldValues(form); !maps.Equal(got, kv("sale=99.75", "buyBack=98.25")) {
		t.Errorf("the form starts on %v", got)
	}
	if got := targets(v); got["Save"] != "action price-save date=2026-11-20 series=A270722Q24" ||
		got["Delete"] != "action price-delete date=2026-11-20 series=A270722Q24" {
		t.Errorf("targets %v", got)
	}
	if r := priceAct(t, u, b, "price-save", day, kv("buyBack=98.3")); r.ResultType() != "refresh" {
		t.Fatalf("%+v", r)
	}
	if lines, _, _ := pricesOf(t, u, b, series); !slices.Contains(lines, "2026-11-20 |  | No sale price | 98.3") {
		t.Errorf("changed:\n%s", strings.Join(lines, "\n"))
	}
	if r := priceAct(t, u, b, "price-delete", day, nil); r.ResultType() != "refresh" {
		t.Fatalf("%+v", r)
	}
	// Deleted: the view of that day enters a price anew, starting on the day.
	lines, _, v = pricesOf(t, u, b, day)
	if slices.Contains(lines, "# Your price of the day") || slices.ContainsFunc(lines, func(l string) bool {
		return strings.HasPrefix(l, "2026-11-20 |")
	}) {
		t.Errorf("deleted:\n%s", strings.Join(lines, "\n"))
	}
	if got := fieldValues(formOf(t, v)); !maps.Equal(got, kv("date=2026-11-20")) {
		t.Errorf("the form starts on %v", got)
	}
	if got, want := said(t, u, "A270722Q24", "2026-11-20", buyBack), "99 nearby 2026-11-23"; got != want {
		t.Errorf("after the delete: %q, want %q", got, want)
	}
}

// formOf is v's one form.
func formOf(t *testing.T, v *ui.ReadTree) sdk.Node {
	t.Helper()
	for _, n := range v.Nodes {
		if n.Type == "Form" {
			return n
		}
	}
	t.Fatal("no form")
	return sdk.Node{}
}

// fieldValues is the values form's date and money fields start on, by name, none for a field without one.
func fieldValues(form sdk.Node) map[string]string {
	out := map[string]string{}
	if ch, ok := form.Props["children"].([]sdk.Node); ok {
		for _, f := range ch {
			if f.Type != "DateField" && f.Type != "MoneyField" {
				continue
			}
			if dv, ok := f.Props["defaultValue"].(string); ok && dv != "" {
				out[f.Props["name"].(string)] = dv
			}
		}
	}
	return out
}

// TestAPriceTheUserCanMend: each wrong value is an error beside its field, and nothing is stored.
func TestAPriceTheUserCanMend(t *testing.T) {
	m, b := stored(t), newBook(t) // today is 2026-11-25
	u := m.as("user-1")
	// FixMÁP 2029/Q2, issued 2026-10-02; FixMÁP 2027/Q1 matures on 2027-01-22.
	for _, tt := range []struct {
		code   string
		values map[string]string
		field  string
		want   string
	}{
		{"A291025Q26", kv("buyBack=99"), "date", "Pick the day."},
		{"A291025Q26", kv("date=yesterday", "buyBack=99"), "date", "Not a date."},
		{"A291025Q26", kv("date=2026-10-01", "buyBack=99"), "date", "Before the series' issue date."},
		{"A291025Q26", kv("date=2026-11-26", "buyBack=99"), "date", "After today."},
		{"A291025Q26", kv("date=2026-11-24"), "sale", "Enter a sale price, a buy-back price or both."},
		{"A291025Q26", kv("date=2026-11-24", "sale=0"), "sale", "Must be more than 0."},
		{"A291025Q26", kv("date=2026-11-24", "sale=-1"), "sale", "Must be more than 0."},
		{"A291025Q26", kv("date=2026-11-24", "buyBack=200"), "buyBack", "Must be less than 200."},
		{"A291025Q26", kv("date=2026-11-24", "buyBack=98.12345"), "buyBack", "At most 4 decimals."},
		{"A291025Q26", kv("date=2026-11-24", "sale=ninety"), "sale", "Not a number."},
	} {
		r := priceAct(t, u, b, "price-save", kv("series="+tt.code), tt.values)
		fe, ok := r.(sdk.FieldErrorsResult)
		if !ok || fe.Fields[tt.field] != tt.want {
			t.Errorf("%v: %+v, want %s: %q", tt.values, r, tt.field, tt.want)
		}
	}
	b.day = "2027-02-01"
	r := priceAct(t, u, b, "price-save", kv("series=A270122Q24"), kv("date=2027-01-22", "buyBack=99"))
	if fe, ok := r.(sdk.FieldErrorsResult); !ok || fe.Fields["date"] != "On or after the series' maturity." {
		t.Errorf("on the maturity: %+v", r)
	}
	if n := len(u.docs[colManualPrices]); n != 0 {
		t.Errorf("%d prices stored", n)
	}

	// Trailing zeros past 4 decimals are no more decimals.
	if r := priceAct(t, u, b, "price-save", kv("series=A291025Q26"), kv("date=2026-11-24", "buyBack=98.12340",
		"sale=199.9999")); r.ResultType() != "refresh" {
		t.Errorf("%+v", r)
	}
}

// TestTheSeriesViewShowsTheUsersPrices: the catalogue's series view, the buy flow, shows the user's newest prices of
// the series, each opening its form, and a button to the view prices.
func TestTheSeriesViewShowsTheUsersPrices(t *testing.T) {
	m, b := stored(t), newBook(t)
	u := m.as("user-1")
	view := func(s *memory) ([]string, []listRow, *ui.ReadTree) {
		v := reader{t}.view(seriesView(s, b, sdk.ViewRequest{Params: kv("series=A291025Q26", "accountId=acc-1")}))
		lines, rows := shown(v)
		return lines, rows, v
	}
	lines, _, v := view(u)
	checkLines(t, "none yet", section(lines, "Your prices"), []string{
		"You have entered no price of 2029/Q2.",
		"button Enter a price",
	})
	if got := targets(v)["Enter a price"]; got != "view prices series=A291025Q26" {
		t.Errorf("Enter a price opens %q", got)
	}
	for _, d := range []string{"2026-11-17", "2026-11-18", "2026-11-19", "2026-11-20", "2026-11-23", "2026-11-24"} {
		mine(t, u, "A291025Q26", d, "99.5", "")
	}
	lines, rows, v := view(u)
	checkLines(t, "the newest 5", section(lines, "Your prices"), []string{
		"In your quote a price of yours comes before MÁK's of its day. The newest, each day's sale price on the " +
			"right, under it its buy-back price:",
		"2026-11-24 |  | 99.5 | No buy-back price",
		"2026-11-23 |  | 99.5 | No buy-back price",
		"2026-11-20 |  | 99.5 | No buy-back price",
		"2026-11-19 |  | 99.5 | No buy-back price",
		"2026-11-18 |  | 99.5 | No buy-back price",
		"button All your prices",
	})
	if got := targets(v)["All your prices"]; got != "view prices series=A291025Q26" {
		t.Errorf("All your prices opens %q", got)
	}
	if i := slices.IndexFunc(rows, func(r listRow) bool { return r.Target != nil && *r.Target.View == "prices" }); i < 0 ||
		!maps.Equal(rows[i].Target.Params, kv("series=A291025Q26", "date=2026-11-24")) {
		t.Errorf("no row opens the newest price's form")
	}
	// Another owner's view has none.
	if lines, _, _ := view(m.as("user-2")); !slices.Contains(section(lines, "Your prices"), "You have entered no price of 2029/Q2.") {
		t.Errorf("another owner:\n%s", strings.Join(lines, "\n"))
	}
}

// TestThePanelTakesTheUsersPrice: the Holding panel's buy-back amount takes the user's price of today, marked as
// theirs, and MÁK's again once it is deleted; the section has "Your prices", and "Enter a price" when MÁK has no
// buy-back price within 5 days.
func TestThePanelTakesTheUsersPrice(t *testing.T) {
	m := stored(t)
	u := m.as("user-1")
	buyBackOf := func(s *memory, today string) ([]string, map[string]string) {
		t.Helper()
		b := newBooks(t, today)
		b.buy("A270722Q24", "acc-1", "", "2026-11-02", "1000000")
		req := sdk.ViewRequest{Params: map[string]string{"instrumentId": instrument("A270722Q24")}}
		v := reader{t}.view(holdingPanel(s, b, req))
		lines, _ := shown(v)
		noDateInText(t, lines)
		return section(lines, "Buy-back today"), targets(v)
	}
	has := func(what string, lines []string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !slices.Contains(lines, w) {
				t.Errorf("%s: no %q in\n%s", what, w, strings.Join(lines, "\n"))
			}
		}
	}
	hasNot := func(what string, lines []string, unwanted ...string) {
		t.Helper()
		for _, w := range unwanted {
			if slices.Contains(lines, w) {
				t.Errorf("%s: %q in\n%s", what, w, strings.Join(lines, "\n"))
			}
		}
	}

	// MÁK's price of 2026-11-23, 99, and the user's, 98.5.
	lines, _ := buyBackOf(u, "2026-11-23")
	has("MÁK's", lines, "Buy-back amount: 996087 HUF")
	hasNot("MÁK's", lines, "button Your prices", "button Enter a price")
	priceAct(t, u, newBook(t), "price-save", kv("series=A270722Q24"), kv("date=2026-11-23", "buyBack=98.5"))
	lines, to := buyBackOf(u, "2026-11-23")
	has("the user's", lines,
		"Buy-back amount: 991087 HUF", // 1,000,000 × (98.5 + 0.6087) ÷ 100
		"What a sale today would pay at your price: face × (buy-back price + accrued interest) ÷ 100. The value "+
			"above stays pulled to par.",
		"Buy-back price, % of par | Your price for today | 98.5 | ",
		"button Your prices",
	)
	hasNot("the user's", lines, "button Enter a price", "Price published for |  | 2026-11-23 | ")
	if to["Your prices"] != "view prices series=A270722Q24" {
		t.Errorf("Your prices opens %q", to["Your prices"])
	}
	lines, _ = buyBackOf(m.as("user-2"), "2026-11-23")
	has("another owner", lines, "Buy-back amount: 996087 HUF")
	priceAct(t, u, newBook(t), "price-delete", kv("series=A270722Q24", "date=2026-11-23"), nil)
	lines, _ = buyBackOf(u, "2026-11-23")
	has("deleted", lines, "Buy-back amount: 996087 HUF", "Buy-back price, % of par | MÁK's price for today | 99 | ")

	// 2026-12-01: MÁK's newest price is 8 days old. Enter a price, starting on today.
	lines, to = buyBackOf(u, "2026-12-01")
	has("no price", lines,
		"No buy-back amount: MÁK published no buy-back price of 2027/Q3 for that day, nor one within 5 days of it.",
		"button Enter a price")
	if to["Enter a price"] != "view prices date=2026-12-01 series=A270722Q24" {
		t.Errorf("Enter a price opens %q", to["Enter a price"])
	}
	// The user's price of 2026-11-30 is within 5 days: an estimate from it, and MÁK still has none.
	mine(t, u, "A270722Q24", "2026-11-30", "", "99.2")
	lines, _ = buyBackOf(u, "2026-12-01")
	has("the user's nearby", lines,
		"Buy-back price, % of par | Estimated: your price of a day within 5 days | 99.2 | ",
		"Your price of |  | 2026-11-30 | ",
		"button Enter a price",
		"button Your prices",
	)
	// Between the user's price of 2026-11-30 and MÁK's of 2026-12-02.
	bid(t, m, "A270722Q24", "2026-12-02", "99.4")
	lines, _ = buyBackOf(u, "2026-12-01")
	has("between the user's and MÁK's", lines,
		"Buy-back price, % of par | Estimated: by days between your price and MÁK's of the two dates below | 99.3 | ",
		"Your price before |  | 2026-11-30 | ",
		"Price published after |  | 2026-12-02 | ",
		"button Your prices",
	)
	hasNot("between the user's and MÁK's", lines, "button Enter a price")
}
