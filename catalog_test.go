package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// check is the accrual check of the recorded answers, which ends the summary of a run that stores them all.
const check = " Accrual check on 2026-11-23: 221 of 221 supported series agree with MÁK's accrued interest."

// run runs the catalog job to its end, call after call, as the core does, and returns its summary.
func run(t *testing.T, ctx context.Context, s *site, m *memory) (string, cursor) {
	t.Helper()
	var c cursor
	for range 100 {
		next, done, summary, err := catalog(ctx, s.feed(), s.akk(), m, c)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			return summary, next
		}
		if next.Calls != c.Calls+1 {
			t.Fatalf("a call that did not finish left %+v", next)
		}
		c = next
	}
	t.Fatal("the job never finished")
	return "", c
}

func TestCatalogStoresBothFeedsAndIsSafeToRepeat(t *testing.T) {
	s, m := newSite(t), newMemory(t)
	summary, _ := run(t, context.Background(), s, m)
	want := "Settle date 2026-11-23: 259 series listed, 259 stored; 259 prices, 259 stored; 1599 rate periods " +
		"published, 1599 stored, 0 with a corrected rate. Coupon schedules from ÁKK: 175 FixMÁP and MÁP Plusz series, " +
		"175 stored, none missing. Accrual check on 2026-11-23: 221 of 221 supported series agree with MÁK's accrued " +
		"interest."
	if summary != want {
		t.Errorf("summary:\n%s\nwant\n%s", summary, want)
	}
	if len(m.docs[colSeries]) != 259 || len(m.docs[colPrices]) != 259 || len(m.docs[colRates]) != 1599 ||
		len(m.docs[colTerms]) != 175 {
		t.Errorf("%d series, %d prices, %d rates, %d terms", len(m.docs[colSeries]), len(m.docs[colPrices]),
			len(m.docs[colRates]), len(m.docs[colTerms]))
	}

	// A coupon schedule for every FixMÁP and MÁP Plusz series (MÁPP_T included), and for no other.
	for _, x := range must(all[Series](m, colSeries, query{})) {
		var terms Terms
		ok, _ := m.get(colTerms, x.Code, &terms)
		if ok != fromAKK(x.Type) || (ok && (terms.Type != x.Type || terms.Name != x.Name ||
			terms.IssueDate != x.IssueDate || terms.Maturity != x.Maturity || len(terms.Periods) == 0)) {
			t.Errorf("%s, %s %s: terms %v %+v", x.Code, x.SecurityType, x.Name, ok, terms)
		}
	}
	if calls := s.akkCalls(); len(calls) != 175 {
		t.Errorf("%d calls to ÁKK", len(calls))
	}

	// Prices are stored under the feed's settle date, whatever day the job runs.
	var p Price
	if ok, _ := m.get(colPrices, "C291025U26@2026-11-23", &p); !ok || p.Accrued.String() != "0.2128" ||
		p.Ask.String() != "100" || p.Bid.String() != "99" || p.Coupon != nil {
		t.Errorf("price of C291025U26: %+v", p)
	}

	// The series, each with the rate the catalogue shows.
	for code, want := range map[string]string{
		"C291025U26": "rates 2.642 from 2026-10-25", // EMÁP: the rate feed's period that holds the settle date
		"A360221I26": "rates 4.5 from 2026-07-17",   // PMÁP: its first period, from before the issue date
		"C261127X21": "rates 3.05 from 2026-05-27",  // PEMÁP: no coupon in the price feed, a rate in the rate feed
		"A320622R26": "rates 5.47 from 2026-09-22",  // BMÁP
		"A291025Q26": "coupon 5.5",                  // FixMÁP: the price feed's coupon
		"A311127M26": "coupon 5",                    // MÁP Plusz: the price feed's coupon, the current step
		"D261223":    "none",                        // DKJ: no coupon
		"A321202S13": "rates 6.7 from 2025-12-02",   // Babakötvény, not supported: no coupon, so the rate feed
		"A261222D17": "coupon 2.75",                 // KTV, not supported: the coupon
	} {
		var x Series
		if ok, _ := m.get(colSeries, code, &x); !ok || x.Seen != "2026-11-23" || x.Price.Date != "2026-11-23" {
			t.Errorf("%s: %+v", code, x)
			continue
		}
		got := "none"
		if r := x.CurrentRate; r != nil {
			got = r.Source + " " + r.Rate.String()
			if r.From != nil {
				got += " from " + *r.From
			}
		}
		if got != want {
			t.Errorf("%s: current rate %s, want %s", code, got, want)
		}
	}

	// A second run finds everything stored, writes nothing, and asks ÁKK nothing.
	before, puts := m.snapshot(), m.puts
	summary, _ = run(t, context.Background(), s, m)
	if !strings.Contains(summary, "259 series listed, 0 stored; 259 prices, 0 stored; 1599 rate periods published, "+
		"0 stored") || !strings.Contains(summary, "175 FixMÁP and MÁP Plusz series, 0 stored, none missing.") ||
		m.puts != puts || m.snapshot() != before || len(s.akkCalls()) != 175 {
		t.Errorf("a repeated run: %s, %d puts, %d calls to ÁKK", summary, m.puts-puts, len(s.akkCalls())-175)
	}
}

func TestCatalogKeepsWhatIsStoredWhenAFetchFails(t *testing.T) {
	s, m := newSite(t), newMemory(t)
	run(t, context.Background(), s, m)
	before := m.snapshot()
	for name, fail := range map[string]func(s *site){
		"group EMAP": func(s *site) { s.status["prices-EMAP"] = 503 },
		"rate feed":  func(s *site) { s.files["rates"] = []byte(`{"message":"error","data":null}`) },
		"listed no series": func(s *site) {
			for _, g := range groups {
				s.edit("prices-"+g, "", func(map[string]any) map[string]any { return nil })
			}
		},
		"published no rates": func(s *site) { s.edit("rates", "", func(map[string]any) map[string]any { return nil }) },
	} {
		s := newSite(t)
		fail(s)
		_, _, _, err := catalog(context.Background(), s.feed(), s.akk(), m, cursor{})
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
		if m.snapshot() != before {
			t.Errorf("%s: the stored documents changed", name)
		}
	}
}

func TestCatalogNeverWipesWhatADayLeavesOut(t *testing.T) {
	s, m := newSite(t), newMemory(t)
	run(t, context.Background(), s, m)

	// The next day's snapshot gives no coupon for a FixMÁP series, and lists no
	// 2026/X_EUR; the rate feed gives one period no rate and no last day.
	s.edit("prices-MAP", "2026.11.24", func(r map[string]any) map[string]any {
		if r["longName"] == "A291025Q26" {
			r["coupon"] = nil
		}
		return r
	})
	for _, g := range []string{"MAPP", "DKJ", "BABA"} {
		s.edit("prices-"+g, "2026.11.24", func(r map[string]any) map[string]any { return r })
	}
	s.edit("prices-EMAP", "2026.11.24", func(r map[string]any) map[string]any {
		if r["longName"] == "C261127X21" {
			return nil
		}
		return r
	})
	s.edit("rates", "", func(r map[string]any) map[string]any {
		if r["name"] == "2032/J" && r["validFrom"] == "2026.04.22" {
			r["rate"], r["validTo"] = "", nil
		}
		return r
	})
	summary, _ := run(t, context.Background(), s, m)
	if !strings.HasPrefix(summary, "Settle date 2026-11-24: 258 series listed, 258 stored; 258 prices, 258 stored; "+
		"1599 rate periods published, 0 stored") {
		t.Errorf("summary: %s", summary)
	}
	var x Series
	m.get(colSeries, "A291025Q26", &x)
	if x.Coupon == nil || x.Coupon.String() != "5.5" || x.CurrentRate.Rate.String() != "5.5" || x.Seen != "2026-11-24" {
		t.Errorf("A291025Q26 after a day without its coupon: %+v", x)
	}
	var p Price
	if ok, _ := m.get(colPrices, "A291025Q26@2026-11-24", &p); !ok || p.Coupon != nil {
		t.Errorf("the day's price, as published: %+v", p)
	}
	if ok, _ := m.get(colPrices, "A291025Q26@2026-11-23", &p); !ok || p.Coupon.String() != "5.5" {
		t.Errorf("the day before's price: %+v", p)
	}
	m.get(colSeries, "C261127X21", &x)
	if x.Seen != "2026-11-23" || x.Price.Accrued.String() != "1.4918" {
		t.Errorf("a series the day leaves out: %+v", x)
	}
	var r RatePeriod
	m.get(colRates, "2032/J@2026-04-22", &r)
	if r.Rate.String() != "4.9" || r.RateText != "4,90 %" || *r.To != "2027-04-21" {
		t.Errorf("a period the feed gives without its rate: %+v", r)
	}

	// The same settle date fetched again, without an accrued interest, keeps the one stored.
	s.edit("prices-EMAP", "", func(r map[string]any) map[string]any {
		r["accruedInterest"] = ""
		return r
	})
	run(t, context.Background(), s, m)
	if ok, _ := m.get(colPrices, "C291025U26@2026-11-24", &p); !ok || p.Accrued.String() != "0.2128" {
		t.Errorf("a price fetched again without its accrued interest: %+v", p)
	}
}

// TestCatalogKeepsAPeriodThatHasEndedAsStored: in December 2026 MÁK published each series' first rate
// period merged with the next one, with the next one's rate; a period that has ended keeps what was stored.
func TestCatalogKeepsAPeriodThatHasEndedAsStored(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }
	defer func() { now = time.Now }()
	s, m := newSite(t), newMemory(t)
	run(t, context.Background(), s, m)

	// 2027/N's first period now runs to 2024.05.25 at the next one's rate, and its record from 2024.02.26 is gone;
	// 2032/J's first period now runs to 2026.04.21 at the next one's rate, and its record from 2025.04.22 is gone.
	s.edit("rates", "", func(r map[string]any) map[string]any {
		switch {
		case r["name"] == "2027/N" && r["validFrom"] == "2023.11.08":
			r["validTo"], r["rate"] = "2024.05.25", "8,37 %"
		case r["name"] == "2027/N" && r["validFrom"] == "2024.02.26":
			return nil
		case r["name"] == "2032/J" && r["validFrom"] == "2024.02.07":
			r["validTo"], r["rate"] = "2026.04.21", "4,20 %"
		case r["name"] == "2032/J" && r["validFrom"] == "2025.04.22":
			return nil
		}
		return r
	})
	summary, _ := run(t, context.Background(), s, m)
	if !strings.Contains(summary, "1597 rate periods published, 0 stored, 0 with a corrected rate.") {
		t.Errorf("summary: %s", summary)
	}
	var r RatePeriod
	if ok, _ := m.get(colRates, "2027/N@2023-11-08", &r); !ok || r.To == nil || *r.To != "2024-02-25" ||
		r.Rate == nil || r.Rate.String() != "9.31" || r.RateText != "9,31 %" {
		t.Errorf("a period that has ended: %+v", r)
	}
	if ok, _ := m.get(colRates, "2027/N@2024-02-26", &r); !ok {
		t.Errorf("the period after a period that has ended is not stored")
	}
	if ok, _ := m.get(colRates, "2032/J@2024-02-07", &r); !ok || r.To == nil || *r.To != "2025-04-21" ||
		r.Rate == nil || r.Rate.String() != "7.9" {
		t.Errorf("a period that has ended: %+v", r)
	}
	if ok, _ := m.get(colRates, "2032/J@2025-04-22", &r); !ok {
		t.Errorf("the period after a period that has ended is not stored")
	}
	for _, name := range []string{"2027/N", "2032/J"} {
		var x Series
		for _, y := range must(all[Series](m, colSeries, query{})) {
			if y.Name == name {
				x = y
			}
		}
		sc, err := scheduleOf(m, x)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := sc.contiguous(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestNextOfMerged: a record MÁK merged with the period after it gives that next period back, when the end is a
// whole coupon period after the stored one's; an end corrected by some days is not a merged period.
func TestNextOfMerged(t *testing.T) {
	day := func(s string) *string { return &s }
	period := func(name, typ string, supported bool, from string, to *string, rate string) RatePeriod {
		p := RatePeriod{V: 1, Name: name, FeedType: typ, Type: typ, Supported: supported, From: from, To: to, RateText: rate}
		if rate != "" {
			p.Rate = pct(strings.ReplaceAll(strings.TrimSuffix(rate, " %"), ",", "."))
		}
		return p
	}
	annualOld := period("2035/I1", PMAP, true, "2025-04-23", day("2026-05-23"), "6,50 %")
	annualMerged := period("2035/I1", PMAP, true, "2025-04-23", day("2027-05-23"), "4,90 %")
	annualNext := period("2035/I1", PMAP, true, "2026-05-24", day("2027-05-23"), "4,90 %")
	quarterlyOld := period("2027/N", PMAP, true, "2023-11-08", day("2024-02-25"), "9,31 %")
	quarterlyMerged := period("2027/N", PMAP, true, "2023-11-08", day("2024-05-25"), "8,37 %")
	quarterlyNext := period("2027/N", PMAP, true, "2024-02-26", day("2024-05-25"), "8,37 %")
	for _, tt := range []struct {
		name     string
		old, r   RatePeriod
		want     RatePeriod
		wantNext bool
	}{
		{"annual", annualOld, annualMerged, annualNext, true},
		{"quarterly", quarterlyOld, quarterlyMerged, quarterlyNext, true},
		{"same end", annualOld, period("2035/I1", PMAP, true, "2025-04-23", day("2026-05-23"), "4,90 %"),
			RatePeriod{}, false},
		{"earlier end", annualOld, period("2035/I1", PMAP, true, "2025-04-23", day("2026-04-23"), "4,90 %"),
			RatePeriod{}, false},
		{"end moved by 10 days", annualOld, period("2035/I1", PMAP, true, "2025-04-23", day("2026-06-02"), "4,90 %"),
			RatePeriod{}, false},
		{"no To on old", period("2035/I1", PMAP, true, "2025-04-23", nil, "6,50 %"), annualMerged,
			RatePeriod{}, false},
		{"no To on r", annualOld, period("2035/I1", PMAP, true, "2025-04-23", nil, "4,90 %"),
			RatePeriod{}, false},
		{"no To on either", period("2035/I1", PMAP, true, "2025-04-23", nil, "6,50 %"),
			period("2035/I1", PMAP, true, "2025-04-23", nil, "4,90 %"), RatePeriod{}, false},
		{"FixMÁP sale window moved by 3 months", period("2031/M6", FixMAP, true, "2025-10-01", day("2026-03-31"), "5,00 %"),
			period("2031/M6", FixMAP, true, "2025-10-01", day("2026-06-30"), "5,50 %"), RatePeriod{}, false},
		{"unsupported type", period("2032/S", "Babakötvény", false, "2025-04-23", day("2026-05-23"), "6,50 %"),
			period("2032/S", "Babakötvény", false, "2025-04-23", day("2027-05-23"), "4,90 %"), RatePeriod{}, false},
		{"unreadable old To", period("2035/I1", PMAP, true, "2025-04-23", day("2026-13-40"), "6,50 %"), annualMerged,
			RatePeriod{}, false},
		{"unreadable r To", annualOld, period("2035/I1", PMAP, true, "2025-04-23", day("soon"), "4,90 %"),
			RatePeriod{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := nextOfMerged(tt.old, tt.r)
			if ok != tt.wantNext || !same(got, tt.want) {
				t.Errorf("nextOfMerged = %+v, %v; want %+v, %v", got, ok, tt.want, tt.wantNext)
			}
		})
	}
}

// TestCatalogRecoversMergedPeriodsOnAFreshInstall: a feed whose 2035/I1 and 2035/I2 first periods are merged with
// the next ones, and without the next ones' own records, stores the next periods with their rates, leaves the first
// periods as the baseline has them, and stores nothing on the second run.
func TestCatalogRecoversMergedPeriodsOnAFreshInstall(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }
	defer func() { now = time.Now }()
	s, m := newSite(t), newMemory(t)
	s.edit("rates", "", func(r map[string]any) map[string]any {
		switch {
		case r["name"] == "2035/I1" && r["validFrom"] == "2025.04.23":
			r["validTo"], r["rate"] = "2027.05.23", "4,90 %"
		case r["name"] == "2035/I2" && r["validFrom"] == "2025.10.01":
			r["validTo"], r["rate"] = "2027.05.22", "4,50 %"
		case r["name"] == "2035/I1" && r["validFrom"] == "2026.05.24":
			return nil
		case r["name"] == "2035/I2" && r["validFrom"] == "2026.05.23":
			return nil
		}
		return r
	})
	summary, _ := run(t, context.Background(), s, m)
	if !strings.Contains(summary, "1597 rate periods published, 1599 stored, 0 with a corrected rate.") {
		t.Errorf("summary: %s", summary)
	}
	if !strings.HasSuffix(summary, check) {
		t.Errorf("summary:\n%s\nwant it to end\n%s", summary, check)
	}

	// The first periods are as the baseline has them.
	for _, key := range []string{"2035/I1@2025-04-23", "2035/I2@2025-10-01"} {
		var stored RatePeriod
		want := RatePeriod{}
		for _, b := range baseline() {
			if b.key() == key {
				want = b
			}
		}
		if ok, _ := m.get(colRates, key, &stored); !ok || !same(stored, want) {
			t.Errorf("%s: %+v, want the baseline's %+v", key, stored, want)
		}
	}
	// The next periods are recovered, with their rates.
	for _, tt := range []struct{ key, from, to, rate, text string }{
		{"2035/I1@2026-05-24", "2026-05-24", "2027-05-23", "4.9", "4,90 %"},
		{"2035/I2@2026-05-23", "2026-05-23", "2027-05-22", "4.5", "4,50 %"},
	} {
		var r RatePeriod
		if ok, _ := m.get(colRates, tt.key, &r); !ok || r.From != tt.from || r.To == nil || *r.To != tt.to ||
			r.Rate == nil || r.Rate.String() != tt.rate || r.RateText != tt.text {
			t.Errorf("%s: %+v", tt.key, r)
		}
	}
	// The catalogue's current rate of each series is the recovered period's.
	for code, want := range map[string]string{
		"A350524I25": "rates 4.9 from 2026-05-24",
		"A350523I25": "rates 4.5 from 2026-05-23",
	} {
		var x Series
		if ok, _ := m.get(colSeries, code, &x); !ok || x.CurrentRate == nil || x.CurrentRate.Source != "rates" ||
			x.CurrentRate.Rate == nil {
			t.Errorf("%s: current rate %+v", code, x.CurrentRate)
			continue
		}
		got := x.CurrentRate.Source + " " + x.CurrentRate.Rate.String() + " from " + deref(x.CurrentRate.From)
		if got != want {
			t.Errorf("%s: current rate %s, want %s", code, got, want)
		}
	}

	// A second run stores nothing.
	before, puts := m.snapshot(), m.puts
	summary, _ = run(t, context.Background(), s, m)
	if !strings.Contains(summary, "1597 rate periods published, 0 stored, 0 with a corrected rate.") ||
		m.puts != puts || m.snapshot() != before {
		t.Errorf("a repeated run: %s, %d writes", summary, m.puts-puts)
	}
}

// TestCatalogRecoversTheNextPeriodOfARunningFirstPeriod: when the first period is still running, it keeps its end
// and rate, the recovered next period gets the feed's new rate, and no corrected rate is counted.
func TestCatalogRecoversTheNextPeriodOfARunningFirstPeriod(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }
	defer func() { now = time.Now }()
	s, m := newSite(t), newMemory(t)
	s.edit("rates", "", func(r map[string]any) map[string]any {
		if r["name"] == "2036/I1" && r["validFrom"] == "2026.07.17" {
			r["validTo"], r["rate"] = "2028.02.20", "5,20 %"
		}
		return r
	})
	summary, _ := run(t, context.Background(), s, m)
	if !strings.Contains(summary, "1599 rate periods published, 1600 stored, 0 with a corrected rate.") {
		t.Errorf("summary: %s", summary)
	}
	var r RatePeriod
	if ok, _ := m.get(colRates, "2036/I1@2026-07-17", &r); !ok || r.To == nil || *r.To != "2027-02-20" ||
		r.Rate == nil || r.Rate.String() != "4.5" || r.RateText != "4,50 %" {
		t.Errorf("the first period: %+v", r)
	}
	if ok, _ := m.get(colRates, "2036/I1@2027-02-21", &r); !ok || r.From != "2027-02-21" || r.To == nil ||
		*r.To != "2028-02-20" || r.Rate == nil || r.Rate.String() != "5.2" || r.RateText != "5,20 %" {
		t.Errorf("the recovered period: %+v", r)
	}
}

// TestCatalogPrefersTheFeedsOwnRecordToARecoveredOne: when the feed publishes a merged record and the next period's
// own record of 2036/I1, whose first period still runs, the own record is stored and the first period keeps its end
// and rate, whichever record comes first in the feed; no corrected rate is counted and a second run stores nothing.
func TestCatalogPrefersTheFeedsOwnRecordToARecoveredOne(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }
	defer func() { now = time.Now }()
	for _, tt := range []struct {
		name     string
		ownFirst bool
	}{
		{"merged record first", false},
		{"own record first", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, m := newSite(t), newMemory(t)
			s.edit("rates", "", func(r map[string]any) map[string]any {
				if r["name"] == "2036/I1" && r["validFrom"] == "2026.07.17" {
					r["validTo"], r["rate"] = "2028.02.20", "5,20 %"
				}
				return r
			})
			var feed struct {
				Message string `json:"message"`
				Data    struct {
					Data []map[string]any `json:"data"`
				} `json:"data"`
			}
			if err := json.Unmarshal(s.files["rates"], &feed); err != nil {
				t.Fatal(err)
			}
			merged := -1
			for i, r := range feed.Data.Data {
				if r["name"] == "2036/I1" && r["validFrom"] == "2026.07.17" {
					merged = i
				}
			}
			if merged < 0 {
				t.Fatal("the merged record is not in the feed")
			}
			own := map[string]any{}
			for k, v := range feed.Data.Data[merged] {
				own[k] = v
			}
			own["validFrom"], own["validTo"], own["rate"], own["tenor"] = "2027.02.21", "2028.02.20", "5,20 %", "9Y"
			if tt.ownFirst {
				feed.Data.Data = append([]map[string]any{own}, feed.Data.Data...)
			} else {
				feed.Data.Data = append(feed.Data.Data, own)
			}
			b, err := json.Marshal(&feed)
			if err != nil {
				t.Fatal(err)
			}
			s.files["rates"] = b

			summary, _ := run(t, context.Background(), s, m)
			if !strings.Contains(summary, "1600 rate periods published, 1600 stored, 0 with a corrected rate.") {
				t.Errorf("summary: %s", summary)
			}
			if !strings.HasSuffix(summary, check) {
				t.Errorf("summary:\n%s\nwant it to end\n%s", summary, check)
			}
			var r RatePeriod
			if ok, _ := m.get(colRates, "2036/I1@2026-07-17", &r); !ok || r.To == nil || *r.To != "2027-02-20" ||
				r.Rate == nil || r.Rate.String() != "4.5" || r.RateText != "4,50 %" {
				t.Errorf("the first period: %+v", r)
			}
			if ok, _ := m.get(colRates, "2036/I1@2027-02-21", &r); !ok || r.From != "2027-02-21" || r.To == nil ||
				*r.To != "2028-02-20" || r.Rate == nil || r.Rate.String() != "5.2" || r.RateText != "5,20 %" ||
				r.Tenor == nil || *r.Tenor != "9Y" {
				t.Errorf("the next period: %+v, want the feed's own record", r)
			}

			// A second run stores nothing.
			before, puts := m.snapshot(), m.puts
			summary, _ = run(t, context.Background(), s, m)
			if !strings.Contains(summary, "1600 rate periods published, 0 stored, 0 with a corrected rate.") ||
				m.puts != puts || m.snapshot() != before {
				t.Errorf("a repeated run: %s, %d writes", summary, m.puts-puts)
			}
		})
	}
}

// TestBaselineParses: baseline-rates.json holds the rate feed's records of every PMÁP, BMÁP, EMÁP and
// PEMÁP period that had ended by 2026-11-22, and of 2036/I1's first period, still running then, as it published them.
func TestBaselineParses(t *testing.T) {
	periods := baseline()
	if len(periods) != 606 {
		t.Fatalf("%d baseline periods, want 606", len(periods))
	}
	byKey := map[string]RatePeriod{}
	for _, p := range periods {
		byKey[p.key()] = p
	}
	if r, ok := byKey["2027/N@2023-11-08"]; !ok || r.To == nil || *r.To != "2024-02-25" || r.Rate == nil ||
		r.Rate.String() != "9.31" {
		t.Errorf("2027/N@2023-11-08: %+v", r)
	}
	if r, ok := byKey["2032/J@2024-02-07"]; !ok || r.To == nil || *r.To != "2025-04-21" || r.Rate == nil ||
		r.Rate.String() != "7.9" {
		t.Errorf("2032/J@2024-02-07: %+v", r)
	}
}

// TestCatalogStoresTheBaselineOnAFreshInstall: a fresh install stores the baseline's period that the
// merged feed no longer gives, and the merged feed then leaves it as the baseline has it.
func TestCatalogStoresTheBaselineOnAFreshInstall(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }
	defer func() { now = time.Now }()
	s, m := newSite(t), newMemory(t)

	// 2027/N's first period now runs to 2024.05.25 at the next one's rate, and its record from 2024.02.26 is gone;
	// 2032/J's first period now runs to 2026.04.21 at the next one's rate, and its record from 2025.04.22 is gone.
	s.edit("rates", "", func(r map[string]any) map[string]any {
		switch {
		case r["name"] == "2027/N" && r["validFrom"] == "2023.11.08":
			r["validTo"], r["rate"] = "2024.05.25", "8,37 %"
		case r["name"] == "2027/N" && r["validFrom"] == "2024.02.26":
			return nil
		case r["name"] == "2032/J" && r["validFrom"] == "2024.02.07":
			r["validTo"], r["rate"] = "2026.04.21", "4,20 %"
		case r["name"] == "2032/J" && r["validFrom"] == "2025.04.22":
			return nil
		}
		return r
	})
	run(t, context.Background(), s, m)
	var r RatePeriod
	if ok, _ := m.get(colRates, "2027/N@2023-11-08", &r); !ok || r.To == nil || *r.To != "2024-02-25" ||
		r.Rate == nil || r.Rate.String() != "9.31" {
		t.Errorf("2027/N@2023-11-08: %+v", r)
	}
	if ok, _ := m.get(colRates, "2027/N@2024-02-26", &r); !ok {
		t.Errorf("2027/N@2024-02-26 is not stored")
	}
	if ok, _ := m.get(colRates, "2032/J@2024-02-07", &r); !ok || r.To == nil || *r.To != "2025-04-21" ||
		r.Rate == nil || r.Rate.String() != "7.9" {
		t.Errorf("2032/J@2024-02-07: %+v", r)
	}
	if ok, _ := m.get(colRates, "2032/J@2025-04-22", &r); !ok {
		t.Errorf("2032/J@2025-04-22 is not stored")
	}
	for _, name := range []string{"2027/N", "2032/J"} {
		var x Series
		for _, y := range must(all[Series](m, colSeries, query{})) {
			if y.Name == name {
				x = y
			}
		}
		sc, err := scheduleOf(m, x)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := sc.contiguous(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestCatalogLeavesAStoredPeriodToTheBaseline: the baseline fills a period that is not stored, and never
// overwrites one that is.
func TestCatalogLeavesAStoredPeriodToTheBaseline(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }
	defer func() { now = time.Now }()
	s, m := newSite(t), newMemory(t)
	run(t, context.Background(), s, m)

	var p RatePeriod
	for _, b := range baseline() {
		if b.key() == "2027/N@2024-05-26" {
			p = b
		}
	}
	if p.Name == "" {
		t.Fatal("the baseline holds no 2027/N@2024-05-26")
	}
	p.RateText = "8,40 %" // differs from the baseline's, same key
	if err := m.put(colRates, p.key(), p); err != nil {
		t.Fatal(err)
	}
	run(t, context.Background(), s, m)
	var r RatePeriod
	if ok, _ := m.get(colRates, p.key(), &r); !ok || !same(p, r) {
		t.Errorf("a stored period the baseline also holds: %+v, want %+v", r, p)
	}
}

func TestCatalogReplacesACorrectedRate(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }
	defer func() { now = time.Now }()
	s, m := newSite(t), newMemory(t)
	run(t, context.Background(), s, m)
	s.edit("rates", "", func(r map[string]any) map[string]any {
		if r["name"] == "2032/J" && r["validFrom"] == "2026.04.22" {
			r["rate"] = "5,10 %"
		}
		return r
	})
	summary, _ := run(t, context.Background(), s, m)
	if !strings.Contains(summary, "1599 rate periods published, 1 stored, 1 with a corrected rate.") {
		t.Errorf("summary: %s", summary)
	}
	var r RatePeriod
	m.get(colRates, "2032/J@2026-04-22", &r)
	if r.Rate.String() != "5.1" || r.RateText != "5,10 %" {
		t.Errorf("%+v", r)
	}
}

func TestCatalogContinuesInTheNextCallWhenOutOfTime(t *testing.T) {
	// Each write takes a second of a call of 60 s, of which the last 15 s are left unused: 45 writes a call. The fake
	// clock starts at the real time and only runs ahead of it, because each call's context carries a real deadline
	// taken from it: a fixed start lets the deadline pass in real time, and the feed's HTTP calls then fail at once.
	clock := time.Now()
	now = func() time.Time { clock = clock.Add(time.Second); return clock }
	defer func() { now = time.Now }()
	s, m := newSite(t), newMemory(t)
	var c cursor
	calls := 0
	for {
		ctx, cancel := context.WithDeadline(context.Background(), clock.Add(60*time.Second))
		next, done, summary, err := catalog(ctx, s.feed(), s.akk(), m, c)
		cancel()
		calls++
		if err != nil {
			t.Fatal(err)
		}
		if done {
			if !strings.HasPrefix(summary, "Settle date 2026-11-23: 259 series listed, 259 stored; 259 prices, 259 "+
				"stored; 1599 rate periods published, 1599 stored") || next.Calls != calls {
				t.Errorf("after %d calls: %s", calls, summary)
			}
			break
		}
		c = next
	}
	if calls < 2 || m.puts != 259+259+1599+175 {
		t.Errorf("%d calls, %d writes", calls, m.puts)
	}
}

// must is v, failing the test on err.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestCatalogFailsOnlyTheScheduleOfASeriesWhoseCallFails(t *testing.T) {
	s, m := newSite(t), newMemory(t)
	s.akkStatus["A270722Q24"] = http.StatusServiceUnavailable                     // 2027/Q3
	s.akkFiles["A291025Q26"] = mustRead(t, "testdata/akk-error.json")             // 2029/Q2: status ERROR
	s.akkFiles["N261129"] = []byte(strings.Replace(string(s.akkFiles["N261129"]), // N2026/48: a rate not a number
		`"interest":4.5`, `"interest":"4,5"`, 1))
	s.akkFiles["N280102"] = mustRead(t, "testdata/akk-unknown.json") // N2028/01: no cash flow
	summary, _ := run(t, context.Background(), s, m)
	want := " Coupon schedules from ÁKK: 175 FixMÁP and MÁP Plusz series, 171 stored, 4 missing, asked again next " +
		"run. ÁKK has no cash flow for N280102. Failed for A270722Q24, A291025Q26, N261129 (A270722Q24: ÁKK answered " +
		"503; A291025Q26: ÁKK answered status \"ERROR\": An error has occurred - Please contact the system " +
		"administrator.; N261129: its cash flow cannot be read: the coupon on 2023-11-29, interest: \"4,5\" is not a " +
		"number). Accrual check on 2026-11-23: 217 of 221 supported series agree with MÁK's accrued interest; 4 could " +
		"not be checked: 2027/Q3 (ÁKK's coupon schedule of 2027/Q3 is not stored yet: the catalog job fetches it); " +
		"2029/Q2 (ÁKK's coupon schedule of 2029/Q2 is not stored yet: the catalog job fetches it); N2026/48 (ÁKK's " +
		"coupon schedule of N2026/48 is not stored yet: the catalog job fetches it); N2028/01 (ÁKK's coupon schedule " +
		"of N2028/01 is not stored yet: the catalog job fetches it)."
	if !strings.HasPrefix(summary, "Settle date 2026-11-23: 259 series listed, 259 stored;") ||
		!strings.HasSuffix(summary, want) {
		t.Errorf("summary:\n%s\nwant it to end\n%s", summary, want)
	}
	if len(m.docs[colSeries]) != 259 || len(m.docs[colTerms]) != 171 {
		t.Errorf("%d series, %d terms", len(m.docs[colSeries]), len(m.docs[colTerms]))
	}
	for _, code := range []string{"A270722Q24", "A291025Q26", "N261129", "N280102"} {
		if ok, _ := m.get(colTerms, code, &Terms{}); ok {
			t.Errorf("%s has terms", code)
		}
	}

	// The next run asks again for those four only, and stores them.
	s2 := newSite(t)
	summary, _ = run(t, context.Background(), s2, m)
	if calls := s2.akkCalls(); !slices.Equal(calls, []string{"A270722Q24", "A291025Q26", "N261129", "N280102"}) {
		t.Errorf("the next run asks ÁKK for %v", calls)
	}
	if !strings.HasSuffix(summary, "175 FixMÁP and MÁP Plusz series, 4 stored, none missing."+check) ||
		len(m.docs[colTerms]) != 175 {
		t.Errorf("the next run: %s", summary)
	}
}

func TestCatalogLeavesTheRestForTheNextRunWhenAKKFailsThreeTimesInARow(t *testing.T) {
	s, m := newSite(t), newMemory(t)
	for code := range s.akkFiles {
		s.akkStatus[code] = http.StatusBadGateway
	}
	summary, _ := run(t, context.Background(), s, m)
	if calls := s.akkCalls(); len(calls) != 3 {
		t.Errorf("ÁKK was asked %d times: %v", len(calls), calls)
	}
	if !strings.Contains(summary, "175 FixMÁP and MÁP Plusz series, 0 stored, 175 missing, asked again next run. "+
		"Failed for A270122Q24, A270422Q24, ") || !strings.Contains(summary, "N290603 (A270122Q24: ÁKK answered 502; "+
		"A270422Q24: ÁKK answered 502; A270722Q24: ÁKK answered 502; and 172 more).") ||
		len(m.docs[colSeries]) != 259 {
		t.Errorf("summary: %s", summary)
	}
	var c cursor
	_, c = run(t, context.Background(), s, m)
	if c.Failed["N290603"] != "not asked: ÁKK's last 3 calls failed" {
		t.Errorf("%+v", c.Failed)
	}
}

func TestCatalogWaitsForAKKsLimit(t *testing.T) {
	// ÁKK's limit allows 60 calls, then none until a minute later: the call stops, keeps what it stored, and the run
	// continues after that minute, asking only for what is still missing.
	s, m := newSite(t), newMemory(t)
	left := 60
	retryAt := time.Now().Add(time.Minute)
	s.akkTake = func() (bool, time.Time, error) {
		if left == 0 {
			return false, retryAt, nil
		}
		left--
		return true, time.Time{}, nil
	}
	next, done, _, err := catalog(context.Background(), s.feed(), s.akk(), m, cursor{})
	if err != nil || done || !next.retryAt.Equal(retryAt) || next.Terms != 60 || len(m.docs[colTerms]) != 60 ||
		!next.Stored || len(m.docs[colSeries]) != 259 {
		t.Fatalf("%v %v %+v, %d terms", err, done, next, len(m.docs[colTerms]))
	}
	b, _ := json.Marshal(next)
	var carried cursor
	json.Unmarshal(b, &carried)
	left = 1000
	next, done, summary, err := catalog(context.Background(), s.feed(), s.akk(), m, carried)
	if err != nil || !done || next.Calls != 2 || !strings.HasPrefix(summary, "Settle date 2026-11-23: 259 series "+
		"listed, 259 stored;") || !strings.HasSuffix(summary, "175 FixMÁP and MÁP Plusz series, 175 stored, none missing."+check) {
		t.Errorf("%v %v %s", err, done, summary)
	}
	if calls := s.akkCalls(); len(calls) != 175 || len(slices.Compact(slices.Sorted(slices.Values(calls)))) != 175 {
		t.Errorf("%d calls to ÁKK", len(calls))
	}
	if n := strings.Count(strings.Join(s.requests, "\n"), "get_all_data"); n != 1 {
		t.Errorf("the rate feed fetched %d times", n)
	}
}

// TestCatalogChecksItsAccrualAgainstMAKs is the daily check: the catalog job computes the accrual of
// every supported series the price feed lists, on its settle date, and compares it with MÁK's accrued interest. A
// wrong convention makes it name each series that differs, with both figures.
func TestCatalogChecksItsAccrualAgainstMAKs(t *testing.T) {
	s, m := newSite(t), newMemory(t)
	summary, _ := run(t, context.Background(), s, m)
	if !strings.HasSuffix(summary, check) {
		t.Errorf("summary:\n%s\nwant it to end\n%s", summary, check)
	}

	// BMÁP counted Act/Act, as FixMÁP is, not Act/360.
	saved := conventions[BMAP]
	wrong := saved
	wrong.dayCount = actAct
	conventions[BMAP] = wrong
	t.Cleanup(func() { conventions[BMAP] = saved })
	summary, _ = run(t, context.Background(), s, m)
	want := " Accrual check on 2026-11-23: 209 of 221 supported series agree with MÁK's accrued interest; 12 differ: " +
		"2027/N (computed 1.6446 %, MÁK's 1.6811 %); 2028/N (computed 6.0792 %, MÁK's 6.1637 %); 2028/O (computed " +
		"6.0792 %, MÁK's 6.1637 %); 2028/P (computed 1.6679 %, MÁK's 1.7050 %); 2028/R1 (computed 1.5457 %, MÁK's " +
		"1.5800 %); and 7 more."
	if !strings.HasSuffix(summary, want) {
		t.Errorf("summary:\n%s\nwant it to end\n%s", summary, want)
	}
}
