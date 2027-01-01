package main

import "fmt"

// The conventions of each type: how MÁK counts its interest. They are kept in this one table, so that a rule the
// owner's MÁK statement corrects changes here and nowhere else.
//
// The table starts from the official terms of each type, read on 2026-11-22 (each type's Ismertető, its offerings, and
// KELER's rule 9-04), and was then checked against the price feed's own accruedInterest for every series of the
// recorded answers (accrual_test.go: every one agrees, to the feed's 4 decimals). Where the terms and the feed's figures
// agree, so does the table; nowhere did they disagree. Two things the terms say are followed because the feed shows
// them too:
//
//   - The day count is not "days ÷ 365 for the HUF types": FixMÁP, PMÁP, PEMÁP and MÁP Plusz count Act/Act (a regular
//     period pays the annual rate × its months ÷ 12, spread over its actual days), BMÁP, EMÁP and DKJ Act/360. The
//     feed shows it: a FixMÁP quarter of 92 days accrues 1.75 % × 31 ÷ 92, not 7 % × 31 ÷ 365; a BMÁP quarter 6.80 %
//     × 89 ÷ 360; a half-year of PEMÁP 2026/X_EUR 3.05 % ÷ 2 × 180 ÷ 184.
//   - Accrual stops at the record date: the coupon goes to the holder at the close of the second business day before
//     its payment (E-2, KELER 9-04 §2.3.1), and from the day after, the feed's accrued interest is 0 (2028/Q13 and
//     BMÁP 2028/R on 2026-11-23, both paying on 2026-11-24).
//
// Accrual uses the annual rate as announced, never the period's rounded rate: FixMÁP 2027/Q32's 6.75 % accrues as
// 6.75 % ÷ 4 = 1.6875 % a quarter, which the feed shows, not its rounded coupon of 1.69 %. The rounding is the coupon's.

// dayCount is how a type counts a period's interest.
type dayCount string

const (
	// actAct is Act/Act as the terms define it: a regular period of m months pays the annual rate × m ÷ 12, accrued by
	// the period's actual days; a broken first period is counted over the notional regular periods it spans, back from
	// its coupon date (the terms' dt1 and dt0).
	actAct dayCount = "Act/Act"
	// act360 is the annual rate × actual days ÷ 360, whatever the period's length.
	act360 dayCount = "Act/360"
)

// convention is one type's row of the table.
type convention struct {
	dayCount dayCount
	// months is a coupon period's length, in months, for a series whose own periods do not say: one with a single,
	// broken first period. Otherwise each period's length comes from the series' own periods (accrual.go).
	months int
	// rateDecimals is the decimals of a percent a period's coupon rate is rounded to (2 is 0.01 %): the terms'. The
	// coupon is the coupons job's; accrual does not round.
	rateDecimals int32
	// unitDecimals is the decimals a coupon per unit of face (1 Ft or 1 EUR) is computed to before it is multiplied by
	// the units, as the terms say. EMÁP's terms say "three decimals", which in euros would round 0.678 % to 0.7 %: ÁKK's
	// cash flows pay it to five (0.00678 EUR, 2027/U_EUR's coupon of 2026-12-22), three decimals of a percent, as its
	// rateDecimals.
	unitDecimals int32
	// coupons is whether the type pays any: DKJ is a discount bill, bought below par and redeemed at par.
	coupons bool
}

// conventions is the table, by type.
var conventions = map[string]convention{
	FixMAP:   {dayCount: actAct, months: 3, rateDecimals: 2, unitDecimals: 4, coupons: true},
	PMAP:     {dayCount: actAct, months: 12, rateDecimals: 2, unitDecimals: 4, coupons: true},
	BMAP:     {dayCount: act360, months: 3, rateDecimals: 2, unitDecimals: 4, coupons: true},
	EMAP:     {dayCount: act360, months: 3, rateDecimals: 3, unitDecimals: 5, coupons: true},
	PEMAP:    {dayCount: actAct, months: 12, rateDecimals: 2, unitDecimals: 4, coupons: true},
	MAPPlusz: {dayCount: actAct, months: 12, rateDecimals: 2, unitDecimals: 4, coupons: true},
	DKJ:      {dayCount: act360, coupons: false},
}

// accruedDecimals is the decimals of a percent of par that MÁK publishes accrued interest to, and that a computed one
// is rounded to: 0.6087 is 0.6087 % of par.
const accruedDecimals = 4

// recordDays is how many business days before a coupon's payment its record date is (E-2).
const recordDays = 2

// faceUnit is the face of one unit of a type, in its currency, where it is not 1: a DKJ is 10,000 Ft (its Ismertető).
var faceUnit = map[string]int64{DKJ: 10000}

// minorUnits is the decimals of each currency a series is in: whole forints, euro cents.
var minorUnits = map[string]int32{"HUF": 0, "EUR": 2}

// minorUnit is the decimals of the currency of x, or why the plugin rounds no amount in it: a currency missing from
// minorUnits is refused, never rounded to whole units. Valuing, the coupons job, buying and the Holding
// panel ask it before they round an amount of x.
func minorUnit(x Series) (int32, error) {
	minor, ok := minorUnits[x.Currency]
	if !ok {
		return 0, fmt.Errorf("%s is in %s, a currency the MÁK plugin has no minor unit for, so it rounds no amount "+
			"in it", x.Name, x.Currency)
	}
	return minor, nil
}

// priceDecimals is the decimals of a percent of par a buy's clean price is kept to: 8 decimals of the price per unit
// of face, which the buy stores.
const priceDecimals = 6
