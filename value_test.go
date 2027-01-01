package main

import (
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
)

// lot is a lot of face face bought at price (per unit of face) on opened, held in the position since since ("" for
// opened), with its sales: date and face, in turn.
func lot(opened, since, price, face string, closes ...string) sdk.Lot {
	l := sdk.Lot{Transaction: "t-" + opened, Opened: opened, Since: since, Quantity: decimal.RequireFromString(face),
		Price: decimal.RequireFromString(price)}
	if since == "" {
		l.Since = opened
	}
	l.Cost = l.Quantity.Mul(l.Price)
	for i := 0; i+1 < len(closes); i += 2 {
		l.Closes = append(l.Closes, sdk.LotClose{Date: closes[i], Quantity: decimal.RequireFromString(closes[i+1])})
	}
	return l
}

// position is a position of the series code, in its catalogue currency, holding lots.
func position(t *testing.T, m *memory, code string, lots ...sdk.Lot) sdk.Position {
	t.Helper()
	x, err := seriesOf(m, code)
	if err != nil {
		t.Fatal(err)
	}
	return sdk.Position{InstrumentID: "i-" + code, Symbol: code, Currency: x.Currency, AccountID: "a", Lots: lots}
}

// valued is the value of each position on each date, as text: the amount, or "cannot value: " and why.
func valued(t *testing.T, m *memory, dates []string, positions ...sdk.Position) [][]string {
	t.Helper()
	res, err := value(m, sdk.ValuationRequest{Dates: dates, Positions: positions})
	if err != nil {
		t.Fatal(err)
	}
	out := make([][]string, len(positions))
	for i := range positions {
		out[i] = make([]string, len(dates))
		for j := range dates {
			switch v := res.Values[i][j]; {
			case v != nil:
				out[i][j] = v.String()
			case res.Errors[i] != "":
				out[i][j] = "cannot value: " + res.Errors[i]
			default:
				out[i][j] = "null"
			}
		}
	}
	return out
}

// TestValueByType values a lot of a recorded series of every type on the days its rules turn on: the purchase date,
// a day in mid-period, the days around a coupon's record date (E-2) and payment, a long or short first period, a
// period whose rate is not announced, and maturity. Each want is worked by hand in its comment, in % of par: the clean
// price on the straight line from the price paid to par on the rolled maturity, plus the interest owed. A coupon owed
// is the one the coupons job pays per unit: its rate rounded to 0.01 % (EMÁP 0.001 %), or ÁKK's amount.
func TestValueByType(t *testing.T) {
	m := stored(t)
	type at struct{ date, want string }
	for _, tt := range []struct {
		name, code string
		lot        sdk.Lot
		at         []at
	}{
		// FixMÁP 2027/Q1, 7 % a year paid quarterly on the 22nd, Act/Act: a quarter pays 1.75 %. Bought at 99.5 % on
		// 2025-10-01; the line to par runs 478 days, to 2027-01-22.
		{"FixMÁP", "A270122Q24", lot("2025-10-01", "", "0.995", "1000000"), []at{
			// 99.5 + accrued 1.75 × 71 ÷ 92 = 1.3505434783.
			{"2025-10-01", "1008505"},
			// 99.5 + 0.5 × 61 ÷ 478 + 1.75 × 40 ÷ 92 (from 2025-10-22).
			{"2025-12-01", "1003247"},
			// The coupon of 2026-01-22 is recorded at the close of Tuesday 2026-01-20, E-2: up to then it accrues.
			{"2026-01-19", "1013080"}, // 99.5 + 0.5 × 110 ÷ 478 + 1.75 × 89 ÷ 92
			{"2026-01-20", "1013281"}, // 99.5 + 0.5 × 111 ÷ 478 + 1.75 × 90 ÷ 92
			// From the day after, the whole coupon is owed to the holder of that close, until it is paid.
			{"2026-01-21", "1013672"}, // 99.5 + 0.5 × 112 ÷ 478 + 1.75
			// Paid on 2026-01-22: the coupons job posts it; the new quarter has accrued nothing.
			{"2026-01-22", "996182"},  // 99.5 + 0.5 × 113 ÷ 478
			{"2027-01-21", "1017490"}, // 99.5 + 0.5 × 477 ÷ 478 + the last coupon, 1.75
			{"2027-01-22", "1000000"}, // par, redeemed: the coupons job sells it at par and posts the last coupon
		}},
		// FixMÁP 2029/Q2's long first period, 5.5 %: from the issue on 2026-10-02 to 2027-01-25, over the notional
		// quarters 2026-07-25 to 2026-10-25 (92 days) and 2026-10-25 to 2027-01-25 (92 days). Bought at par.
		{"FixMÁP, long first period", "A291025Q26", lot("2026-10-02", "", "1", "1000000"), []at{
			{"2026-10-02", "1000000"},
			{"2026-11-23", "1007772"}, // 1.375 × (23 ÷ 92 + 29 ÷ 92)
			{"2027-01-21", "1016590"}, // record date: 1.375 × (23 ÷ 92 + 88 ÷ 92)
			{"2027-01-22", "1017200"}, // the whole first coupon: 1.375 × (23 ÷ 92 + 1) = 1.71875, ÁKK's 1.72
			{"2027-01-25", "1000000"},
		}},
		// PMÁP 2027/I, yearly, Act/Act; its coupon of Sunday 2024-03-24 at 16 % is paid on Monday 2024-03-25, record
		// date Thursday 2024-03-21. Bought at 101 % on 2023-06-01; the line to par runs 1392 days, to 2027-03-24.
		{"PMÁP", "A270324I22", lot("2023-06-01", "", "1.01", "500000"), []at{
			{"2023-06-01", "520082"}, // 101 + 16 × 69 ÷ 366 (the year 2023-03-24 to 2024-03-24 has 29 February)
			{"2023-12-01", "559425"}, // 101 − 1 × 183 ÷ 1392 + 16 × 252 ÷ 366
			{"2024-03-20", "583073"}, // 101 − 1 × 293 ÷ 1392 + 16 × 362 ÷ 366
			{"2024-03-21", "583288"}, // 101 − 1 × 294 ÷ 1392 + 16 × 363 ÷ 366: the record date
			{"2024-03-22", "583940"}, // 101 − 1 × 295 ÷ 1392 + 16, owed
			{"2024-03-24", "583933"}, // Sunday, in the new period, which accrues 0 on its first day; 16 still owed
			{"2024-03-25", "504191"}, // paid: 101 − 1 × 298 ÷ 1392 + 19.1 × 1 ÷ 365
			{"2027-03-24", "500000"}, // maturity
		}},
		// PMÁP 2027/I's first period is long: from the issue on 2022-01-21 to 2023-03-24, at 6.6 %, over the notional
		// years 2021-03-24 to 2022-03-24 and 2022-03-24 to 2023-03-24, both of 365 days. Bought at par.
		{"PMÁP, long first period", "A270324I22", lot("2022-01-21", "", "1", "1000000"), []at{
			{"2022-06-01", "1023688"}, // 6.6 × (62 ÷ 365 + 69 ÷ 365)
			{"2023-03-23", "1077200"}, // 6.6 × (62 ÷ 365 + 1) = 7.7211, owed as 7.72 from the day after the record date
			{"2023-03-24", "1000000"},
		}},
		// PMÁP 2032/J's periods are announced up to 2027-04-22: the next one accrues nothing until MÁK announces its
		// rate. Bought at par.
		{"PMÁP, rate pending", "A320422J24", lot("2026-05-04", "", "1", "1000000"), []at{
			{"2027-04-21", "1049000"}, // the 4.90 % coupon, owed
			{"2027-04-22", "1000000"},
			{"2027-06-01", "1000000"}, // rate pending
		}},
		// BMÁP 2028/P, quarterly, Act/360; its period to Sunday 2025-05-25 at 7.5 % is paid on Monday 2025-05-26,
		// record date Thursday 2025-05-22. Bought at par on its issue date, 2024-11-15, a day into its first period.
		{"BMÁP", "A280525P24", lot("2024-11-15", "", "1", "1000000"), []at{
			{"2024-11-15", "1000000"},
			{"2025-04-01", "1007292"}, // 7.5 × 35 ÷ 360, from 2025-02-25
			{"2025-05-21", "1017708"}, // 7.5 × 85 ÷ 360
			{"2025-05-22", "1017917"}, // 7.5 × 86 ÷ 360: the record date
			{"2025-05-23", "1018500"}, // the coupon owed: 7.5 × 89 ÷ 360 = 1.8542, as 1.85
			{"2025-05-25", "1018500"}, // Sunday: the new period accrues 0 on its first day
			{"2025-05-26", "1000217"}, // paid: 7.82 × 1 ÷ 360
			{"2026-11-24", "1017400"}, // the last announced coupon owed: 6.82 × 92 ÷ 360 = 1.7429, as 1.74
			{"2026-12-01", "1000000"}, // rate pending
			{"2028-05-25", "1000000"}, // maturity
		}},
		// EMÁP 2027/U_EUR, quarterly, Act/360, in euros to the cent; its first period, from the issue on 2024-03-19
		// (the feed's starts on the 18th), ends on Saturday 2024-06-22 at 3.94 %, paid Monday 2024-06-24, record date
		// Thursday 2024-06-20. Bought at par on its issue date.
		{"EMÁP", "C270922U24", lot("2024-03-19", "", "1", "10000"), []at{
			{"2024-03-19", "10000"},
			{"2024-05-01", "10047.06"}, // 3.94 × 43 ÷ 360
			{"2024-06-19", "10100.69"}, // 3.94 × 92 ÷ 360
			{"2024-06-20", "10101.78"}, // 3.94 × 93 ÷ 360: the record date
			{"2024-06-21", "10104"},    // the coupon owed: 3.94 × 95 ÷ 360 = 1.03972, as 1.040
			{"2024-06-22", "10104"},    // Saturday: the new period starts
			{"2024-06-24", "10002.06"}, // paid: 3.711 × 2 ÷ 360
			{"2027-01-04", "10000"},    // rate pending: the feed's last period ends on 2026-12-22
			{"2027-09-22", "10000"},    // maturity
		}},
		// PEMÁP 2026/X_EUR, half-yearly, Act/Act: its last half-year at 3.05 % pays 1.525 %; maturity Friday 2026-11-27,
		// record date Wednesday 2026-11-25. Bought at 99 % on 2025-06-02; the line to par runs 543 days.
		{"PEMÁP", "C261127X21", lot("2025-06-02", "", "0.99", "20000"), []at{
			{"2025-06-02", "19811.25"}, // 99 + 3.45 ÷ 2 × 6 ÷ 184
			{"2026-08-03", "20069.99"}, // 99 + 1 × 427 ÷ 543 + 1.525 × 68 ÷ 184
			{"2026-11-24", "20298.92"}, // 99 + 1 × 540 ÷ 543 + 1.525 × 181 ÷ 184
			{"2026-11-25", "20300.95"}, // 99 + 1 × 541 ÷ 543 + 1.525 × 182 ÷ 184: the record date
			{"2026-11-26", "20305.63"}, // 99 + 1 × 542 ÷ 543 + 1.525 as 1.53, owed
			{"2026-11-27", "20000"},    // maturity
		}},
		// PEMÁP 2027/X_EUR's periods are announced up to 2027-03-17: the next half-year accrues nothing until its rate
		// is. Bought at par.
		{"PEMÁP, rate pending", "C270917X21", lot("2026-11-23", "", "1", "20000"), []at{
			{"2027-03-18", "20000"},
		}},
		// PEMÁP 2026/X_EUR's first period is short: from the issue on 2021-06-08 to 2021-11-27, at 2.05 %, within the
		// notional half-year from 2021-05-27 (184 days). Bought at par.
		{"PEMÁP, short first period", "C261127X21", lot("2021-06-08", "", "1", "20000"), []at{
			{"2021-09-01", "20094.7"}, // 1.025 × 85 ÷ 184
			{"2021-11-26", "20192"},   // 1.025 × 172 ÷ 184 = 0.9582, owed whole as 0.96
		}},
		// MÁP Plusz 2030/M10's first period is long: from the issue on 2025-10-02 to Saturday 2026-11-21, at 6.5 %, over
		// the notional years 2024-11-21 to 2025-11-21 (365 days) and 2025-11-21 to 2026-11-21 (365 days); paid on
		// Monday 2026-11-23, record date Thursday 2026-11-19. Bought at par.
		{"MÁP Plusz, long first period", "A301121M25", lot("2025-10-02", "", "1", "1000000"), []at{
			{"2025-10-02", "1000000"},
			{"2026-05-04", "1038110"}, // 6.5 × (50 ÷ 365 + 164 ÷ 365)
			{"2026-11-18", "1073370"}, // 6.5 × (50 ÷ 365 + 362 ÷ 365)
			{"2026-11-19", "1073548"}, // 6.5 × (50 ÷ 365 + 363 ÷ 365): the record date
			{"2026-11-20", "1073900"}, // 6.5 × (50 ÷ 365 + 1) = 7.3904, owed as ÁKK's 7.39
			{"2026-11-21", "1073900"}, // Saturday: the next year, at 6.75 %, accrues 0 on its first day
			{"2026-11-23", "1000370"}, // paid: 6.75 × 2 ÷ 365
		}},
		// MÁP Plusz N2026/48 matures on Sunday 2026-11-29 and is redeemed on Monday 2026-11-30; its last year at 6 %
		// is recorded on Thursday 2026-11-26. Bought at par.
		{"MÁP Plusz, maturity on a Sunday", "N261129", lot("2024-01-02", "", "1", "1000000"), []at{
			{"2026-11-26", "1059507"}, // 6 × 362 ÷ 365
			{"2026-11-27", "1060000"}, // the last coupon owed
			{"2026-11-29", "1060000"}, // matured, not yet paid
			{"2026-11-30", "1000000"}, // redeemed
		}},
		// DKJ D270120, a discount bill: bought at 98 % on its issue date, 2026-09-23, and pulled to par by 2027-01-20,
		// 119 days on; nothing accrues.
		{"DKJ", "D270120", lot("2026-09-23", "", "0.98", "1000000"), []at{
			{"2026-09-23", "980000"},
			{"2026-11-23", "990252"}, // 98 + 2 × 61 ÷ 119
			{"2027-01-19", "999832"}, // 98 + 2 × 118 ÷ 119
			{"2027-01-20", "1000000"},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var dates []string
			for _, a := range tt.at {
				dates = append(dates, a.date)
			}
			got := valued(t, m, dates, position(t, m, tt.code, tt.lot))[0]
			for j, a := range tt.at {
				if got[j] != a.want {
					t.Errorf("%s: %s, want %s", a.date, got[j], a.want)
				}
			}
		})
	}
}

// TestValueDoesNotDropByACouponBeforeItIsPaid: 1,000,000 Ft of PMÁP
// 2032/J, bought at par on its issue date, 2024-02-08. Its first period is long, to 2025-04-22, at 7.90 %. Its
// value never drops by a whole coupon before it is paid, nor counts one twice: it falls from 1,078,784 Ft on
// 2025-02-06 to 1,000,000 Ft on 2025-02-07 and comes back only on 2025-04-22.
// Now the value rises every day up to the record date, 2025-04-16 (Good Friday and Easter Monday fall between), holds
// the whole coupon until the payment, and gives it up on 2025-04-22, when the coupons job posts it.
func TestValueDoesNotDropByACouponBeforeItIsPaid(t *testing.T) {
	m := stored(t)
	p := position(t, m, "A320422J24", lot("2024-02-08", "", "1", "1000000"))
	var dates []string
	for d := mustDay(t, "2025-02-01"); !d.After(mustDay(t, "2025-04-22")); d = d.AddDate(0, 0, 1) {
		dates = append(dates, d.Format(time.DateOnly))
	}
	got := valued(t, m, dates, p)[0]
	at := map[string]string{}
	for j, d := range dates {
		at[d] = got[j]
		if j > 0 && d < "2025-04-22" && decimal.RequireFromString(got[j]).LessThan(decimal.RequireFromString(got[j-1])) {
			t.Errorf("%s: %s, less than %s the day before", d, got[j], got[j-1])
		}
	}
	for d, want := range map[string]string{
		"2025-02-06": "1078740", // 7.9 × (74 ÷ 366 + 290 ÷ 365): the notional years 2023-04-22 and 2024-04-22 on
		"2025-02-07": "1078956", // 7.9 × (74 ÷ 366 + 291 ÷ 365): no drop
		"2025-04-16": "1093674", // 7.9 × (74 ÷ 366 + 359 ÷ 365): the record date
		"2025-04-17": "1095000", // 7.9 × (74 ÷ 366 + 1) = 9.4973: the whole coupon, as 9.50, 95,000 Ft, owed
		"2025-04-21": "1095000",
		"2025-04-22": "1000000", // paid: the ledger holds it; the 4.20 % year accrues 0 on its first day
	} {
		if at[d] != want {
			t.Errorf("%s: %s, want %s", d, at[d], want)
		}
	}
}

// TestTheRecordDateSaysWhoIsOwedTheCoupon: the coupon of FixMÁP 2027/Q1 paid on 2026-01-22 is recorded at the close
// of 2026-01-20. A lot held then is owed it until it is paid, wherever it was bought or moved before; a lot that came
// after is not, and was bought without accrued interest. A transfer keeps the lot's purchase date and price.
func TestTheRecordDateSaysWhoIsOwedTheCoupon(t *testing.T) {
	m := stored(t)
	dates := []string{"2026-01-20", "2026-01-21", "2026-01-22"}
	got := valued(t, m, dates,
		position(t, m, "A270122Q24", lot("2026-01-20", "", "1", "1000000")),               // bought on the record date
		position(t, m, "A270122Q24", lot("2026-01-21", "", "1", "1000000")),               // bought the day after
		position(t, m, "A270122Q24", lot("2025-10-01", "2026-01-20", "0.995", "1000000")), // moved here on the record date
		position(t, m, "A270122Q24", lot("2025-10-01", "2026-01-21", "0.995", "1000000")), // moved here the day after
		// Half sold the day after the record date: the half left is owed its coupon.
		position(t, m, "A270122Q24", lot("2025-10-01", "", "0.995", "1000000", "2026-01-21", "500000")),
	)
	want := [][]string{
		{"1017120", "1017500", "1000000"}, // 1.75 × 90 ÷ 92; then the coupon, 1.75
		{"0", "1000000", "1000000"},       // none owed: the coupon is the seller's
		{"1013281", "1013672", "996182"},  // as the lot of TestValueByType, on the same days
		{"0", "996172", "996182"},         // 99.5 + 0.5 × 112 ÷ 478: the line from 2025-10-01
		{"1013281", "506836", "498091"},   // half of 1,013,672, and of 996,182
	}
	for i := range want {
		for j := range dates {
			if got[i][j] != want[i][j] {
				t.Errorf("position %d on %s: %s, want %s", i, dates[j], got[i][j], want[i][j])
			}
		}
	}
}

// TestValueCannotValueWithoutTheSeriesPeriods: a series whose periods cannot be read is "cannot value", with why,
// never valued without its interest; another position in the same call is valued.
func TestValueCannotValueWithoutTheSeriesPeriods(t *testing.T) {
	m := stored(t)
	// PMÁP 2032/J's rates are lost; FixMÁP 2027/Q1's ÁKK schedule is not stored; BMÁP 2028/P's third period is gone.
	for k := range m.docs[colRates] {
		if strings.HasPrefix(k, "2032/J@") || k == "2028/P@2025-05-25" {
			delete(m.docs[colRates], k)
		}
	}
	delete(m.docs[colTerms], "A270122Q24")
	dates := []string{"2026-11-20"}
	percent := lot("2026-01-21", "", "99.5", "1000000") // a percentage typed as the price
	got := valued(t, m, dates,
		position(t, m, "A320422J24", lot("2025-01-02", "", "1", "1000000")),
		position(t, m, "A270122Q24", lot("2025-01-02", "", "1", "1000000")),
		position(t, m, "A280525P24", lot("2025-01-02", "", "1", "1000000")),
		sdk.Position{Symbol: "A999999Q99", Currency: "HUF", Lots: []sdk.Lot{lot("2025-01-02", "", "1", "1000")}},
		position(t, m, "A280120Q25", percent),
		sdk.Position{Symbol: "D270120", Currency: "EUR", Lots: []sdk.Lot{lot("2026-09-23", "", "0.98", "10000")}},
		position(t, m, "A280120Q25", lot("2025-01-03", "", "1", "1000000")),
	)
	for i, want := range []string{
		"cannot value: MÁK's rate feed publishes no rate period of 2032/J",
		"cannot value: ÁKK's coupon schedule of 2027/Q1 is not stored yet: the catalog job fetches it",
		"cannot value: the coupon periods of 2028/P leave a gap or overlap between 2025-05-25 and 2025-08-25",
		"cannot value: the catalogue has no series A999999Q99: the catalog job has not stored it",
		"cannot value: the lot bought on 2026-01-21 has the price 99.5, not a clean price per unit of face (99.5 % is 0.995)",
		"cannot value: the instrument is in EUR, its series D270120 in HUF",
	} {
		if got[i][0] != want {
			t.Errorf("position %d: %s, want %s", i, got[i][0], want)
		}
	}
	if v := got[6][0]; strings.HasPrefix(v, "cannot") {
		t.Errorf("FixMÁP 2028/Q1: %s", v)
	}
}

// TestValueOfAPositionWithoutUnits: a position is worth zero on a date it holds no units, and one that holds none on
// any date asked is not looked up at all, so a series the catalogue lacks does not make it "cannot value".
func TestValueOfAPositionWithoutUnits(t *testing.T) {
	m := stored(t)
	got := valued(t, m, []string{"2025-01-02", "2026-01-21", "2026-06-01"},
		position(t, m, "D270120", lot("2026-09-23", "", "0.98", "10000")),
		sdk.Position{Symbol: "GONE", Currency: "HUF", Lots: []sdk.Lot{lot("2020-01-02", "", "1", "1000", "2021-01-04", "1000")}},
	)
	if strings.Join(got[0], " ") != "0 0 0" || strings.Join(got[1], " ") != "0 0 0" {
		t.Errorf("%v", got)
	}
}

// TestValueAnswersAChartInTime values 20 lots, in 10 positions of 7 series of every type, on 400 days, as a chart
// asks, and must answer well within the 5 s the core waits for a valuation call.
func TestValueAnswersAChartInTime(t *testing.T) {
	m := stored(t)
	var positions []sdk.Position
	for _, p := range []struct{ code, opened string }{
		{"A270122Q24", "2025-10-01"}, {"A320422J24", "2024-02-08"}, {"A280525P24", "2024-11-15"},
		{"C270922U24", "2024-03-19"}, {"C261127X21", "2025-06-02"}, {"A301121M25", "2025-10-02"},
		{"N261129", "2024-01-02"}, {"A270324I22", "2023-06-01"}, {"A291025Q26", "2026-10-02"}, {"D270120", "2026-09-23"},
	} {
		later := mustDay(t, p.opened).AddDate(0, 3, 0).Format(time.DateOnly)
		positions = append(positions, position(t, m, p.code, lot(p.opened, "", "0.99", "1000000"),
			lot(later, "", "1.01", "500000", later, "100000")))
	}
	var dates []string
	for d := mustDay(t, "2025-10-20"); len(dates) < 400; d = d.AddDate(0, 0, 1) {
		dates = append(dates, d.Format(time.DateOnly))
	}
	start := time.Now()
	res, err := value(m, sdk.ValuationRequest{Dates: dates, Positions: positions})
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range res.Errors {
		if e != "" {
			t.Errorf("position %d: %s", i, e)
		}
	}
	t.Logf("400 dates × 20 lots in %d positions: %v", len(positions), took)
	if took > time.Second {
		t.Errorf("took %v", took)
	}
}

// TestTheCouponOwedIsTheCouponPaid: for every coupon of each type's example series, the value of 1,000,000 of face
// bought at par on the issue date gives up, on the rolled payment date, exactly the income the coupons job posts for
// it then (coupons.go), so the value and the ledger fit to the minor unit. On the day before the payment, the value
// is par, the coupon owed, and what the next period has accrued (when its coupon date was not a business day).
func TestTheCouponOwedIsTheCouponPaid(t *testing.T) {
	m := stored(t)
	face := decimal.NewFromInt(1000000)
	for _, code := range []string{"A270122Q24", "A291025Q26", "A270324I22", "A320422J24", "A280525P24", "C270922U24",
		"C261127X21", "A301121M25", "N261129"} {
		x, err := seriesOf(m, code)
		if err != nil {
			t.Fatal(err)
		}
		sc, err := scheduleOf(m, x)
		if err != nil {
			t.Fatal(err)
		}
		var amounts map[string]*decimal.Decimal // as the coupons job reads them
		if fromAKK(x.Type) {
			var terms Terms
			if _, err := m.get(colTerms, code, &terms); err != nil {
				t.Fatal(err)
			}
			amounts = terms.amounts()
		}
		p0 := position(t, m, code, lot(x.IssueDate, "", "1", face.String()))
		checked := 0
		for _, p := range sc.periods {
			if p.rate == nil || !p.end.After(sc.issue) {
				continue
			}
			u := perUnit(sc, p, amounts[p.end.Format(time.DateOnly)])
			rows := couponRows(x, minorUnits[x.Currency], sc, p, sourceEnd(sc, p), u, false,
				[]holding{{account: "a", instrument: "i", parts: []part{{units: face}}}})
			if len(rows) != 1 {
				t.Fatalf("%s %s: %d coupon rows", x.Name, p.end.Format(time.DateOnly), len(rows))
			}
			posted := rows[0].Transaction.Amount.Amount
			before := Roll(p.end).AddDate(0, 0, -1)
			next := decimal.Zero // what the next period has accrued on the day before the payment
			if !before.Before(p.end) && before.Before(sc.maturity) {
				a, err := sc.accrue(before)
				if err != nil {
					t.Fatal(err)
				}
				next = a.Accrued
			}
			want := face.Add(face.Mul(next).Shift(-2)).Add(posted).Round(minorUnits[x.Currency]).String()
			if got := valued(t, m, []string{before.Format(time.DateOnly)}, p0)[0][0]; got != want {
				t.Errorf("%s %s, coupon of %s paid on %s: the day before, %s, want %s (par, %s accrued, %s posted)",
					x.Type, x.Name, p.end.Format(time.DateOnly), rows[0].Transaction.Date, got, want, next.StringFixed(6),
					posted)
			}
			checked++
		}
		if checked == 0 {
			t.Errorf("%s: no coupon checked", x.Name)
		}
	}
}

// TestAReinvestmentLotIsValuedAtParWithTheSeriesAccrual: a MÁP Plusz coupon paid in new units is a buy at par on the
// rolled payment date (key pay/<code>/<end>/reinvest/…, no purchases document). Its lot stays at par, its
// price, and accrues with the rest of the holding: the coupons job pays the next coupon on every unit held at its
// record date, for the whole period. MÁP Plusz 2030/M10's first coupon, 73,900 Ft on 1,000,000, is paid on Monday
// 2026-11-23 in 73,900 new units; the next year, at 6.75 %, started on Saturday 2026-11-21.
func TestAReinvestmentLotIsValuedAtParWithTheSeriesAccrual(t *testing.T) {
	m := stored(t)
	bought := lot("2025-10-02", "", "1", "1000000")
	reinvest := lot("2026-11-23", "", "1", "73900")
	reinvest.Key = "pay/A301121M25/2026-11-21/reinvest/a/-"
	got := valued(t, m, []string{"2026-11-20", "2026-11-23", "2027-05-03"},
		position(t, m, "A301121M25", bought, reinvest))[0]
	for j, want := range []string{
		"1073900", // 1,000,000 at par + its coupon owed, 7.39 %
		"1074297", // 1,073,900 × (1 + 6.75 % × 2 ÷ 365): the coupon is now the reinvested units
		"1106271", // 1,073,900 × (1 + 6.75 % × 163 ÷ 365)
	} {
		if got[j] != want {
			t.Errorf("%d: %s, want %s", j, got[j], want)
		}
	}
}

// TestAnUnknownCurrencyIsRefused: a series in a currency the plugin has no minor unit for is
// refused, with the reason, by valuing, the coupons job, buying and the Holding panel, never rounded to whole units.
func TestAnUnknownCurrencyIsRefused(t *testing.T) {
	m := stored(t)
	x, err := seriesOf(m, "C270922U24") // EMÁP 2027/U_EUR
	if err != nil {
		t.Fatal(err)
	}
	x.Currency = "USD"
	if err := m.put(colSeries, x.Code, x); err != nil {
		t.Fatal(err)
	}
	why := "2027/U_EUR is in USD, a currency the MÁK plugin has no minor unit for, so it rounds no amount in it"

	got := valued(t, m, []string{"2024-10-01"}, position(t, m, x.Code, lot("2024-03-19", "", "1", "1333")))
	if want := "cannot value: " + why; got[0][0] != want {
		t.Errorf("valued: %s, want %s", got[0][0], want)
	}

	b := newBooks(t, "2024-10-01")
	b.buy(x.Code, "acc-1", "pf-a", "2024-03-19", "1333")
	summary := runPay(t, m, b)
	checkLines(t, "posted", b.posted(), nil)
	if want := "tried again next run: 2027/U_EUR (" + why + ")."; !strings.HasSuffix(summary, want) {
		t.Errorf("summary:\n got  %s\n want …%s", summary, want)
	}

	lines := panelLines(t, m, b, x.Code, nil)
	if back := strings.Join(section(lines, "Buy-back today"), "\n"); back != "No buy-back amount: "+why+"." {
		t.Errorf("buy-back:\n%s", back)
	}

	r := act(t, m, newBook(t), x.Code, "flow-1", values("portfolioId=pf-1", "date=2026-11-23", "face=1000",
		"cash=false", "source=quote"))
	if msg, ok := r.(sdk.MessageResult); !ok || msg.Text != "It cannot be bought: "+why+"." {
		t.Errorf("buying: %#v", r)
	}
	req := sdk.ViewRequest{Params: map[string]string{"series": x.Code}}
	view, _ := shown(reader{t}.view(seriesView(m, newBook(t), req)))
	if all := strings.Join(view, "\n"); !strings.Contains(all, "It cannot be bought: "+why+".") ||
		strings.Contains(all, "To work out the purchase") {
		t.Errorf("the buy form:\n%s", all)
	}
}
