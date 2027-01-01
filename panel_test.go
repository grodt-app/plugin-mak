package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/grodt-app/grodt/sdk"
	"github.com/grodt-app/grodt/sdk/ui"
)

// panelLines is the Holding panel of the series code in the scope params (instrumentId added), as the core reads it,
// one line each (shown), none of its texts with a date.
func panelLines(t *testing.T, m *memory, b *books, code string, params map[string]string) []string {
	t.Helper()
	req := sdk.ViewRequest{Params: map[string]string{"instrumentId": instrument(code)}}
	for k, v := range params {
		req.Params[k] = v
	}
	v := reader{t}.view(holdingPanel(m, b, req))
	noDateInView(t, v)
	lines, _ := shown(v)
	return lines
}

// section is the lines of lines under the heading, up to the next heading.
func section(lines []string, heading string) []string {
	i := slices.Index(lines, "# "+heading)
	if i < 0 {
		return nil
	}
	out := lines[i+1:]
	for j, l := range out {
		if strings.HasPrefix(l, "# ") {
			return out[:j]
		}
	}
	return out
}

// scheduleRows is the panel's rows of coupons and the redemption: the lines of its last section but its text.
func scheduleRows(lines []string) []string {
	var out []string
	for _, h := range []string{"Coupon schedule", "Redemption"} {
		for _, l := range section(lines, h) {
			if strings.Contains(l, " | ") {
				out = append(out, l)
			}
		}
	}
	return out
}

// postedOnPanel is the schedule's posted coupons, "date amount currency" each.
func postedOnPanel(lines []string) []string {
	var out []string
	for _, l := range scheduleRows(lines) {
		f := strings.Split(l, " | ")
		if strings.HasPrefix(f[1], "Posted") && !strings.Contains(f[1], "redeemed") {
			out = append(out, f[0]+" "+f[2])
		}
	}
	return out
}

// ledgerCoupons is the coupons of the series code in b's ledger, in account and portfolio ("" for any), "date amount
// currency" each, in date order: the rows the coupons job posted, as they are now.
func ledgerCoupons(b *books, code, account, portfolio string) []string {
	var out []string
	for _, r := range b.rows {
		if r.Type != "income" || !strings.HasPrefix(r.Key, payPrefix+code+"/") || !strings.Contains(r.Key, "/coupon/") ||
			!(panelScope{account: account, portfolio: portfolio}).holds(r.AccountID, r.PortfolioID) {
			continue
		}
		out = append(out, r.Date+" "+r.Amount.Amount.String()+" "+r.Amount.Currency)
	}
	slices.Sort(out)
	return out
}

// TestHoldingPanelPerType draws the panel of a holding of each type, bought from a statement two years back, after
// the coupons job ran: the buy-back amount, the terms, and the schedule, whose posted coupons are the ledger's rows
// exactly, and whose coming ones are expected, worked by hand from the terms: the period's coupon rate per unit of
// face × the face, rounded to the minor unit, on the period's end rolled to a business day.
func TestHoldingPanelPerType(t *testing.T) {
	m := stored(t)
	for _, tt := range []struct {
		name, code, bought, face, today string
		buyBack                         string
		terms                           []string
		want                            []string
	}{
		{"PMÁP 2032/J: yearly, the next period's rate pending", "A320422J24", "2024-11-25", "1000000", "2026-11-23",
			"Buy-back amount: 1018863 HUF", // 1,000,000 × (99 + 2.8863) ÷ 100
			[]string{
				"Series |  | 2032/J · A320422J24 | ",
				"Type |  | PMÁP | ",
				"Currency |  | HUF | ",
				"Issue date |  | 2024-02-08 | ",
				"Maturity |  | 2032-04-22 | ",
				"Rate basis |  | Inflation-linked: Hungarian inflation plus a premium | ",
				"Coupons |  | Yearly | ",
			}, []string{
				"2025-04-22 | Posted | 95000 HUF | ratio 0.079", // the long first year: 9.50 %
				"2026-04-22 | Posted | 42000 HUF | ratio 0.042",
				"2027-04-22 | Expected | 49000 HUF | ratio 0.049", // 4.90 % of 1,000,000
				"Later coupons | MÁK announces each period as it starts |  | Rate pending",
				"2032-04-22 | Redemption at par, expected | 1000000 HUF | ",
			}},
		{"FixMÁP 2027/Q3: quarterly at 7 %, the last coupon with the redemption", "A270722Q24", "2024-11-25", "1000000",
			"2026-11-23",
			"Buy-back amount: 996087 HUF", // 1,000,000 × (99 + 0.6087) ÷ 100
			[]string{"Rate basis |  | Fixed | ", "Coupons |  | Quarterly | "},
			[]string{
				"2025-01-22 | Posted | 17500 HUF | ratio 0.07", // bought after the first coupon's record date
				"2025-04-22 | Posted | 17500 HUF | ratio 0.07",
				"2025-07-22 | Posted | 17500 HUF | ratio 0.07",
				"2025-10-22 | Posted | 17500 HUF | ratio 0.07",
				"2026-01-22 | Posted | 17500 HUF | ratio 0.07",
				"2026-04-22 | Posted | 17500 HUF | ratio 0.07",
				"2026-07-22 | Posted | 17500 HUF | ratio 0.07",
				"2026-10-22 | Posted | 17500 HUF | ratio 0.07",
				"2027-01-22 | Expected | 17500 HUF | ratio 0.07",
				"2027-04-22 | Expected | 17500 HUF | ratio 0.07",
				"2027-07-22 | Expected | 17500 HUF | ratio 0.07",
				"2027-07-22 | Redemption at par, expected | 1000000 HUF | ",
			}},
		{"BMÁP 2028/R: past its record date, the coupon is still expected", "A280824R25", "2025-02-27", "1000000",
			"2026-11-23",
			"Buy-back amount: 990000 HUF", // MÁK's accrued interest is 0 after the record date, 2026-11-20
			[]string{"Rate basis |  | DKJ yield: 3-month DKJ auction yields plus a premium | ", "Coupons |  | Quarterly | "},
			[]string{
				"2025-05-26 | Posted | 17300 HUF | ratio 0.0725",
				"2025-08-25 | Posted | 19300 HUF | ratio 0.0757",
				"2025-11-24 | Posted | 18800 HUF | ratio 0.0737",
				"2026-02-24 | Posted | 19100 HUF | ratio 0.0748",
				"2026-05-26 | Posted | 18200 HUF | ratio 0.0735",
				"2026-08-24 | Posted | 18200 HUF | ratio 0.0713",
				"2026-11-24 | Expected | 16800 HUF | ratio 0.0657", // 6.57 % × 92 ÷ 360 = 1.68 %
				"Later coupons | MÁK announces each period as it starts |  | Rate pending",
				"2028-08-24 | Redemption at par, expected | 1000000 HUF | ",
			}},
		{"EMÁP 2027/U_EUR: Act/360 in euros to the cent", "C270922U24", "2024-11-25", "10000", "2026-11-23",
			// 10,000 × (99 + 0.4619) ÷ 100: the next business day's price, 2026-11-24, is not recorded, so the
			// day's own, one day off, estimated.
			"Buy-back amount, estimated: 9946.19 EUR",
			[]string{"Currency |  | EUR | ", "Rate basis |  | EURIBOR: the 3-month EURIBOR | ", "Coupons |  | Quarterly | "},
			[]string{
				"2024-12-23 | Posted | 88.2 EUR | ratio 0.03488",
				"2025-03-24 | Posted | 71.6 EUR | ratio 0.02863",
				"2025-06-23 | Posted | 62.8 EUR | ratio 0.02456",
				"2025-09-22 | Posted | 51.1 EUR | ratio 0.02001",
				"2025-12-22 | Posted | 51.4 EUR | ratio 0.02033",
				"2026-03-23 | Posted | 51.8 EUR | ratio 0.02072",
				"2026-06-22 | Posted | 55.1 EUR | ratio 0.02157",
				"2026-09-22 | Posted | 61.5 EUR | ratio 0.02407",
				"2026-12-22 | Expected | 67.8 EUR | ratio 0.02682", // 2.682 % × 91 ÷ 360 = 0.678 %
				"Later coupons | MÁK announces each period as it starts |  | Rate pending",
				"2027-09-22 | Redemption at par, expected | 10000 EUR | ",
			}},
		{"PEMÁP 2028/X_EUR: yearly, the next period's rate pending", "C280223X22", "2024-11-25", "10000", "2026-11-23",
			"Buy-back amount, estimated: 10094.47 EUR", // 10,000 × (99 + 1.9447) ÷ 100, as EMÁP
			[]string{"Rate basis |  | Inflation-linked: euro-area inflation plus a premium | ", "Coupons |  | Yearly | "},
			[]string{
				"2025-02-24 | Posted | 590 EUR | ratio 0.059",
				"2026-02-23 | Posted | 290 EUR | ratio 0.029",
				"2027-02-23 | Expected | 260 EUR | ratio 0.026",
				"Later coupons | MÁK announces each period as it starts |  | Rate pending",
				"2028-02-23 | Redemption at par, expected | 10000 EUR | ",
			}},
		{"MÁP Plusz 2030/M10: paid in new units, the steps expected on today's face", "A301121M25", "2025-10-02",
			"1000000", "2026-11-23",
			// The face is 1,073,900 with the first coupon's new units: × (99 + 0) ÷ 100, the coupon of the day
			// paid, the next year accruing from 2026-11-21: MÁK's figure is 0.0370 on 2026-11-23.
			"Buy-back amount: 1063558 HUF",
			[]string{"Rate basis |  | Step-up: a higher rate each year, set at issue | ", "Coupons |  | Yearly | "},
			[]string{
				"2026-11-23 | Posted, paid in new units | 73900 HUF | ratio 0.065", // ÁKK's 7.39 % of the long first year
				"2027-11-22 | Expected, paid in new units | 72488 HUF | ratio 0.0675",
				"2028-11-21 | Expected, paid in new units | 75173 HUF | ratio 0.07",
				"2029-11-21 | Expected, paid in new units | 77858 HUF | ratio 0.0725",
				"2030-11-21 | Expected | 80543 HUF | ratio 0.075", // the last one in cash
				"2030-11-21 | Redemption at par, expected | 1073900 HUF | ",
			}},
		{"DKJ D270120: no coupons, its redemption at par", "D270120", "2026-09-23", "1000000", "2026-11-23",
			"Buy-back amount: 990347 HUF", // 1,000,000 × 99.0347 ÷ 100, no interest
			[]string{"Series |  | D270120 | ", "Type |  | DKJ | ", "Rate basis |  | Discount: bought below par, redeemed at par | ",
				"Coupons |  | None: a discount bill | "},
			[]string{
				"2027-01-20 | Redemption at par, expected | 1000000 HUF | ",
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBooks(t, tt.today)
			b.buy(tt.code, "acc-1", "pf-a", tt.bought, tt.face)
			runPay(t, m, b)
			lines := panelLines(t, m, b, tt.code, map[string]string{"accountId": "acc-1"})
			all := strings.Join(lines, "\n")
			if !slices.Contains(lines, tt.buyBack) {
				t.Errorf("no %q in\n%s", tt.buyBack, all)
			}
			for _, want := range tt.terms {
				if !slices.Contains(section(lines, "Terms"), want) {
					t.Errorf("no %q in the terms:\n%s", want, all)
				}
			}
			checkLines(t, "the schedule", scheduleRows(lines), tt.want)
			got := postedOnPanel(lines)
			slices.Sort(got)
			checkLines(t, "posted against the ledger", got, ledgerCoupons(b, tt.code, "acc-1", ""))
		})
	}
}

// TestThePanelShowsTheLedgersRows: a posted coupon is the ledger's row as it is, edited by the owner too; one the owner
// deleted is said to be missing, with what MÁK paid; and the scope picks the rows of its account or portfolio.
func TestThePanelShowsTheLedgersRows(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-23")
	b.buy("A320422J24", "acc-1", "pf-a", "2024-11-25", "600000")
	b.buy("A320422J24", "acc-1", "pf-b", "2024-11-25", "400000")
	b.buy("A320422J24", "acc-2", "", "2025-06-02", "300000")
	runPay(t, m, b)
	b.edit("pay/A320422J24/2026-04-21/coupon/acc-1/pf-a", func(t *sdk.Transaction) { t.Amount.Amount = num("25000") })
	b.remove("pay/A320422J24/2026-04-21/coupon/acc-1/pf-b")

	for _, tt := range []struct {
		name   string
		params map[string]string
		want   []string
	}{
		{"an account with two portfolios", map[string]string{"accountId": "acc-1"}, []string{
			"2025-04-22 | Posted | 57000 HUF | ratio 0.079", // 95,000 split 57,000 + 38,000
			"2025-04-22 | Posted | 38000 HUF | ratio 0.079",
			"2026-04-22 | Posted, edited by you | 25000 HUF | ratio 0.042",
			"2027-04-22 | Expected | 49000 HUF | ratio 0.049",
			"Later coupons | MÁK announces each period as it starts |  | Rate pending",
			"2032-04-22 | Redemption at par, expected | 1000000 HUF | ",
		}},
		{"a portfolio: its deleted coupon is missing", map[string]string{"portfolioId": "pf-b"}, []string{
			"2025-04-22 | Posted | 38000 HUF | ratio 0.079",
			"2026-04-22 | Paid by MÁK, not in your ledger: the coupons job posts it on its next run, unless you " +
				"deleted it | 16800 HUF | ratio 0.042", // 42,000 split 25,200 + 16,800
			"2027-04-22 | Expected | 19600 HUF | ratio 0.049",
			"Later coupons | MÁK announces each period as it starts |  | Rate pending",
			"2032-04-22 | Redemption at par, expected | 400000 HUF | ",
		}},
		{"another account, bought after the first coupon", map[string]string{"accountId": "acc-2"}, []string{
			"2026-04-22 | Posted | 12600 HUF | ratio 0.042",
			"2027-04-22 | Expected | 14700 HUF | ratio 0.049",
			"Later coupons | MÁK announces each period as it starts |  | Rate pending",
			"2032-04-22 | Redemption at par, expected | 300000 HUF | ",
		}},
		{"everything", nil, []string{
			"2025-04-22 | Posted | 57000 HUF | ratio 0.079",
			"2025-04-22 | Posted | 38000 HUF | ratio 0.079",
			"2026-04-22 | Posted, edited by you | 25000 HUF | ratio 0.042",
			"2026-04-22 | Posted | 12600 HUF | ratio 0.042",
			"2027-04-22 | Expected | 63700 HUF | ratio 0.049", // 49,000 + 14,700
			"Later coupons | MÁK announces each period as it starts |  | Rate pending",
			"2032-04-22 | Redemption at par, expected | 1300000 HUF | ",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lines := panelLines(t, m, b, "A320422J24", tt.params)
			checkLines(t, "the schedule", scheduleRows(lines), tt.want)
			got := postedOnPanel(lines)
			slices.Sort(got)
			checkLines(t, "posted against the ledger", got,
				ledgerCoupons(b, "A320422J24", tt.params["accountId"], tt.params["portfolioId"]))
		})
	}

	lines := panelLines(t, m, b, "A320422J24", map[string]string{"brokerageId": "br-1"})
	if !slices.Contains(lines, "Shown for this bond in all your accounts: the MÁK plugin cannot tell which of them are "+
		"at this brokerage.") || !slices.Contains(lines, "Face amount |  | 1300000 HUF | ") {
		t.Errorf("a brokerage:\n%s", strings.Join(lines, "\n"))
	}
}

// TestARatePendingShowsNoAmount: a period MÁK's rate feed publishes without its rate yet is expected with "Rate
// pending" and no amount, and so is every period after the feed's last.
func TestARatePendingShowsNoAmount(t *testing.T) {
	m := stored(t)
	to := "2028-04-21"
	pending := RatePeriod{V: 1, Name: "2032/J", FeedType: "PMÁP", Type: PMAP, Supported: true, From: "2027-04-22",
		To: &to, RateText: "", Maturity: new("2032-04-22")}
	if err := m.put(colRates, pending.key(), pending); err != nil {
		t.Fatal(err)
	}
	b := newBooks(t, "2026-11-23")
	b.buy("A320422J24", "acc-1", "", "2026-05-04", "1000000")
	runPay(t, m, b)
	checkLines(t, "the schedule", scheduleRows(panelLines(t, m, b, "A320422J24", nil)), []string{
		"2027-04-22 | Expected | 49000 HUF | ratio 0.049",
		"2028-04-24 | Expected |  | Rate pending", // 2028-04-22 is a Saturday
		"Later coupons | MÁK announces each period as it starts |  | Rate pending",
		"2032-04-22 | Redemption at par, expected | 1000000 HUF | ",
	})
}

// dateInText is a date as the plugin stores it, YYYY-MM-DD, anywhere in a text.
var dateInText = regexp.MustCompile(`\d{4}-\d{2}-\d{2}`)

// noDateInText fails when a heading, text or stat of lines holds a date: dates are typed values, which the core
// writes in the user's locale, so only a row's values may hold one.
func noDateInText(t *testing.T, lines []string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains(l, " | ") && dateInText.MatchString(l) {
			t.Errorf("a date in text: %q", l)
		}
	}
}

// noDateInView fails when any words of v hold a date: a heading, a text, a stat's label, a text value of a stat or a
// row, a button's label, a form's field, option or submit label. Dates are typed values, which the core writes in the
// user's locale.
func noDateInView(t *testing.T, v *ui.ReadTree) {
	t.Helper()
	check := func(what, s string) {
		if dateInText.MatchString(s) {
			t.Errorf("a date in %s: %q", what, s)
		}
	}
	var walkValue func(x any)
	walkValue = func(x any) {
		switch x := x.(type) {
		case sdk.Words:
			for _, p := range x {
				if p.Text != nil {
					check("words", *p.Text)
				}
			}
		case sdk.Node:
			for _, p := range x.Props {
				walkValue(p)
			}
		case []sdk.Node:
			for _, n := range x {
				walkValue(n)
			}
		case map[string]any:
			for _, y := range x {
				walkValue(y)
			}
		case []map[string]any:
			for _, m := range x {
				walkValue(m)
			}
		case []sdk.Option:
			for _, o := range x {
				check("an option", o.Label)
			}
		}
	}
	for _, n := range v.Nodes {
		walkValue(n)
	}
}

// TestTheBuyBackAmount: today's buy-back price by the day's price rule (priceOn), with today's accrued interest: MÁK's
// price for today, a euro series' for the next business day, MÁP Plusz's par window, an estimate between two days or
// from one within 5 days; none past 5 days, in the last 2 business days before maturity, for a holding sold, nor
// after maturity.
func TestTheBuyBackAmount(t *testing.T) {
	m := stored(t)
	bid(t, m, "A270722Q24", "2026-11-25", "99.5")
	bid(t, m, "C270922U24", "2026-11-24", "99.5")
	bid(t, m, "A270122Q24", "2027-01-19", "99.9")

	for _, tt := range []struct {
		name, code, today string
		sell              bool
		want              []string
		none              bool // no amount
	}{
		{"MÁK's price for today", "A270722Q24", "2026-11-23", false, []string{
			"Buy-back amount: 996087 HUF",
			"Buy-back price, % of par | MÁK's price for today | 99 | ",
			"Price published for |  | 2026-11-23 | ",
			"Accrued interest today, % of par | MÁK's figure that day | 0.6087 | ",
			"Face amount |  | 1000000 HUF | ",
		}, false},
		{"between two days, estimated, with today's accrued interest", "A270722Q24", "2026-11-24", false, []string{
			"Buy-back amount, estimated: 998777 HUF", // 99.25 + 7 ÷ 4 × 33 ÷ 92 = 0.6277
			"Buy-back price, % of par | Estimated: by days between MÁK's prices of the two dates below | 99.25 | ",
			"Price published before |  | 2026-11-23 | ",
			"Price published after |  | 2026-11-25 | ",
			"Accrued interest today, % of par | Act/Act, at the period's rate since its first day, below | 0.6277 | ",
			"Period's rate a year |  | ratio 0.07 | ",
			"Period's first day |  | 2026-10-22 | ",
		}, false},
		{"one day after the newest price", "A270722Q24", "2026-11-26", false, []string{
			"Buy-back amount, estimated: 1001658 HUF", // 99.5 + 7 ÷ 4 × 35 ÷ 92 = 0.6658
			"Buy-back price, % of par | Estimated: MÁK's price of a day within 5 days | 99.5 | ",
			"Price published for |  | 2026-11-25 | ",
			"Accrued interest today, % of par | Act/Act, at the period's rate since its first day, below | 0.6658 | ",
			"Period's rate a year |  | ratio 0.07 | ",
			"Period's first day |  | 2026-10-22 | ",
		}, false},
		{"3 days before the oldest", "A270722Q24", "2026-11-20", false, []string{
			"Buy-back amount, estimated: 995516 HUF", // 99 + 7 ÷ 4 × 29 ÷ 92 = 0.5516
			"Price published for |  | 2026-11-23 | ",
		}, false},
		{"6 days after the newest: none", "A270722Q24", "2026-12-01", false, []string{
			"No buy-back amount: MÁK published no buy-back price of 2027/Q3 for that day, nor one within 5 days of it.",
		}, true},
		{"a euro series: the next business day's price", "C270922U24", "2026-11-23", false, []string{
			"Buy-back amount: 999619 EUR", // 1,000,000 × (99.5 + 0.4619) ÷ 100
			"Buy-back price, % of par | MÁK's price for the next business day, as the Treasury settles a euro " +
				"series | 99.5 | ",
			"Price published for |  | 2026-11-24 | ",
			"Accrued interest today, % of par | MÁK's figure that day | 0.4619 | ",
		}, false},
		{"MÁP Plusz in its par window", "N271114", "2026-11-23", false, []string{
			"Buy-back amount: 1001479 HUF", // 1,000,000 × (100 + 0.1479) ÷ 100
			"Par window: MÁK buys it back at 100 % until |  | 2026-11-23 | ",
			"Buy-back price, % of par | The par window: MÁK buys it back at 100 % | 100 | ",
			"Accrued interest today, % of par | MÁK's figure that day | 0.1479 | ",
		}, false},
		{"MÁP Plusz the day after its window", "N281113", "2026-11-23", false, []string{
			"Buy-back amount: 991507 HUF",                   // 1,000,000 × (99 + 0.1507) ÷ 100
			"Next par window, first day |  | 2027-11-16 | ", // paid Monday 2027-11-15, the 13th rolled
			"Next par window, last day |  | 2027-11-22 | ",
			"Buy-back price, % of par | MÁK's price for today | 99 | ",
		}, false},
		{"the third business day before maturity", "A270122Q24", "2027-01-19", false, []string{
			"Buy-back price, % of par | MÁK's price for today | 99.9 | ",
		}, false},
		{"the second business day before maturity", "A270122Q24", "2027-01-20", false, []string{
			"MÁK buys none back in the last 2 business days before maturity: it redeems the series at par.",
			"No buy-back from |  | 2027-01-20 | ",
			"Redeemed at par on |  | 2027-01-22 | ",
		}, true},
		{"the last business day before maturity", "A270122Q24", "2027-01-21", false, []string{
			"MÁK buys none back in the last 2 business days before maturity: it redeems the series at par.",
			"No buy-back from |  | 2027-01-20 | ",
			"Redeemed at par on |  | 2027-01-22 | ",
		}, true},
		{"nothing held today", "A270722Q24", "2026-11-23", true, []string{
			"Nothing of it is held today here, so there is nothing to sell back.",
		}, true},
		{"a matured series", "A270722Q24", "2027-08-02", false, []string{
			"It has matured: MÁK redeems it at par, and buys none of it back.",
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBooks(t, tt.today)
			b.buy(tt.code, "acc-1", "", "2026-11-02", "1000000")
			if tt.sell {
				b.transact("sell", tt.code, "acc-1", "", tt.today, "1000000")
			}
			lines := section(panelLines(t, m, b, tt.code, nil), "Buy-back today")
			all := strings.Join(lines, "\n")
			for _, want := range tt.want {
				if !slices.Contains(lines, want) {
					t.Errorf("no %q in\n%s", want, all)
				}
			}
			if tt.none && strings.Contains(all, "Buy-back amount") {
				t.Errorf("an amount:\n%s", all)
			}
		})
	}

	// A series MÁK has published no buy-back price of.
	m2 := stored(t)
	for _, p := range must(all[Price](m2, colPrices, query{where: []cond{{"code", "eq", "D270120"}}})) {
		p.Bid = nil
		if err := m2.put(colPrices, p.key(), p); err != nil {
			t.Fatal(err)
		}
	}
	b := newBooks(t, "2026-11-23")
	b.buy("D270120", "acc-1", "", "2026-09-23", "1000000")
	if lines := section(panelLines(t, m2, b, "D270120", nil), "Buy-back today"); !slices.Contains(lines,
		"No buy-back amount: MÁK published no buy-back price of D270120 for that day, nor one within 5 days of it.") {
		t.Errorf("no price:\n%s", strings.Join(lines, "\n"))
	}
}

// TestThePanelOfAHoldingRedeemed: the redemption posted is the ledger's row; the coupons paid stay listed.
func TestThePanelOfAHoldingRedeemed(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2027-01-25")
	b.buy("D270120", "acc-1", "", "2026-09-23", "1000000")
	runPay(t, m, b)
	checkLines(t, "the schedule", scheduleRows(panelLines(t, m, b, "D270120", nil)), []string{
		"2027-01-20 | Posted, redeemed at par | 1000000 HUF | ",
	})

	// Not posted yet: the job has not run since.
	b = newBooks(t, "2027-01-25")
	b.buy("D270120", "acc-1", "", "2026-09-23", "1000000")
	checkLines(t, "the schedule", scheduleRows(panelLines(t, m, b, "D270120", nil)), []string{
		"2027-01-20 | Redemption at par, not in your ledger: the coupons job posts it on its next run, unless you " +
			"deleted it | 1000000 HUF | ",
	})
}

// TestThePanelWithoutTheSeries: an instrument the plugin knows nothing of, and one whose series the catalogue lacks.
func TestThePanelWithoutTheSeries(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-23")
	if lines := panelLines(t, m, b, "A270722Q24", nil); !slices.Equal(lines, []string{"Nothing of this bond is held " +
		"today, and the MÁK plugin has written no row of it: it has no terms or coupons to show."}) {
		t.Errorf("%q", lines)
	}
	b.buy("X0", "acc-1", "", "2026-11-02", "1000")
	if lines := panelLines(t, m, b, "X0", nil); !slices.Equal(lines, []string{"The catalogue has no series X0: the " +
		"MÁK plugin's catalog job has not stored it."}) {
		t.Errorf("%q", lines)
	}
}

// TestTheExpectedCouponGoesToTheRecordDateHolder: BMÁP 2028/R's coupon of Tuesday 2026-11-24 goes to the holder at the
// close of Friday 2026-11-20 (E-2), so it is expected for a holding sold since, and not for one bought since.
func TestTheExpectedCouponGoesToTheRecordDateHolder(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-23")
	b.buy("A280824R25", "acc-1", "", "2026-09-01", "1000000")
	b.transact("sell", "A280824R25", "acc-1", "", "2026-11-23", "1000000")
	b.buy("A280824R25", "acc-2", "", "2026-11-23", "500000")
	runPay(t, m, b)
	checkLines(t, "sold after the record date", scheduleRows(panelLines(t, m, b, "A280824R25",
		map[string]string{"accountId": "acc-1"})), []string{
		"2026-11-24 | Expected | 16800 HUF | ratio 0.0657",
	})
	checkLines(t, "bought after the record date", scheduleRows(panelLines(t, m, b, "A280824R25",
		map[string]string{"accountId": "acc-2"})), []string{
		"Later coupons | MÁK announces each period as it starts |  | Rate pending",
		"2028-08-24 | Redemption at par, expected | 500000 HUF | ",
	})
}

// TestTheHoldingPanelOf20LotsIsQuick draws the panel of a MÁP Plusz holding of 20 lots, bought a month apart, with its
// coupons posted, on a day in its par window, and says how long the plugin's own work took, against the fake ledger
// and store: a view waits 5 s, and this is far within it (README, Holding panel).
func TestTheHoldingPanelOf20LotsIsQuick(t *testing.T) {
	m := stored(t)
	b := newBooks(t, "2026-11-23")
	for i := range 20 {
		b.buy("N271114", "acc-1", "", mustDay(t, "2024-12-02").AddDate(0, i, 0).Format(time.DateOnly), "100000")
	}
	runPay(t, m, b)
	req := sdk.ViewRequest{Params: map[string]string{"instrumentId": instrument("N271114"), "accountId": "acc-1"}}
	start := time.Now()
	lines, _ := shown(reader{t}.view(holdingPanel(m, b, req)))
	took := time.Since(start)
	if !slices.Contains(lines, "Face amount |  | 2173300 HUF | ") { // 20 × 100,000 and two coupons' new units
		t.Errorf("the panel:\n%s", strings.Join(lines, "\n"))
	}
	if took > time.Second {
		t.Errorf("the panel took %s", took)
	}
	t.Logf("the panel of 20 lots took %s", took)
}

// TestReasonsNameTheirDatesAsValues: a reason that names dates says them as rows' values, never in its text: the coupon schedule's line when the periods cannot be read, and the accrued interest that cannot be
// computed.
func TestReasonsNameTheirDatesAsValues(t *testing.T) {
	m := stored(t)
	to, maturity, rate := "2025-04-21", "2032-04-22", num("7.90")
	if err := m.put(colRates, "2032/J@2024-02-05", RatePeriod{V: 1, Name: "2032/J", FeedType: "PMÁP", Type: PMAP,
		Supported: true, From: "2024-02-05", To: &to, Rate: &rate, RateText: "7,90 %", Maturity: &maturity}); err != nil {
		t.Fatal(err)
	}
	b := newBooks(t, "2026-11-23")
	b.buy("A320422J24", "acc-1", "", "2024-02-08", "1000000")
	lines := panelLines(t, m, b, "A320422J24", nil)
	contains(t, strings.Join(section(lines, "Coupon schedule"), "\n"),
		"The coming coupons cannot be worked out: the coupon periods of 2032/J leave a gap or overlap.",
		"A period ends on |  | 2025-04-22 | ",
		"The next period starts on |  | 2024-02-07 | ",
	)

	// A rate period without a last day: the accrued interest of a day without MÁK's price cannot be computed.
	if err := m.put(colRates, "2032/J@2024-02-05", RatePeriod{V: 1, Name: "2032/J", FeedType: "PMÁP", Type: PMAP,
		Supported: true, From: "2024-02-05", Rate: &rate, RateText: "7,90 %", Maturity: &maturity}); err != nil {
		t.Fatal(err)
	}
	all, _ := buyView(t, m, newBook(t), "A320422J24", values("date=2026-11-20", "face=1000", "source=statement",
		"statementClean=99"))
	contains(t, all, "The accrued interest cannot be computed: MÁK's rate feed gives a period of 2032/J no last day. "+
		"Enter both the clean price and the total.")
}
