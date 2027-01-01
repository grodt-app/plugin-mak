package main

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/shopspring/decimal"
)

func TestNumber(t *testing.T) {
	for _, c := range []struct {
		in   string // as JSON
		want string // "" absent, "!" error
	}{
		{`"99,0000"`, "99"},
		{`"5,50 %"`, "5.5"},
		{`"2.90"`, "2.9"},
		{`"2,408 %"`, "2.408"},
		{`" 1 234,5 "`, "1234.5"},
		{"\"1 234,5\"", "1234.5"},
		{`0`, "0"},
		{`99.4984`, "99.4984"},
		{`"-0,5"`, "-0.5"},
		{`""`, ""},
		{`"   "`, ""},
		{`null`, ""},
		{`"abc"`, "!"},
		{`"1e5"`, "!"},
		{`1e5`, "!"},
		{`"1.234,5"`, "!"},
		{`"1,2,3"`, "!"},
		{`true`, "!"},
	} {
		var l loose
		if err := json.Unmarshal([]byte(c.in), &l); err != nil {
			t.Fatal(err)
		}
		d, err := number(l)
		switch {
		case c.want == "" && !errors.Is(err, errAbsent), c.want == "!" && (err == nil || errors.Is(err, errAbsent)):
			t.Errorf("number(%s) = %v, %v", c.in, d, err)
		case c.want != "" && c.want != "!" && (err != nil || !d.Equal(decimal.RequireFromString(c.want))):
			t.Errorf("number(%s) = %v, %v; want %s", c.in, d, err, c.want)
		}
	}
}

func TestDate(t *testing.T) {
	for in, want := range map[string]string{
		`"2026.11.23"`: "2026-11-23",
		`"2025-04-22"`: "2025-04-22",
		`""`:           "",
		`null`:         "",
		`"2026.13.01"`: "!",
		`"2026.02.30"`: "!",
		`"23.11.2026"`: "!",
		`"2026/11/23"`: "!",
	} {
		var l loose
		json.Unmarshal([]byte(in), &l)
		got, err := date(l)
		switch want {
		case "":
			if !errors.Is(err, errAbsent) {
				t.Errorf("date(%s) = %q, %v", in, got, err)
			}
		case "!":
			if err == nil || errors.Is(err, errAbsent) {
				t.Errorf("date(%s) = %q, %v", in, got, err)
			}
		default:
			if err != nil || got != want {
				t.Errorf("date(%s) = %q, %v", in, got, err)
			}
		}
	}
}

func TestRate(t *testing.T) {
	one, lo, hi, err := rate(loose{"6,25 - 7,25 %", true})
	if err != nil || one != nil || lo.String() != "6.25" || hi.String() != "7.25" {
		t.Errorf("range: %v %v %v %v", one, lo, hi, err)
	}
	one, lo, _, err = rate(loose{"4,90 %", true})
	if err != nil || lo != nil || one.String() != "4.9" {
		t.Errorf("one: %v %v %v", one, lo, err)
	}
	if _, _, _, err := rate(loose{"6,25 - x %", true}); err == nil {
		t.Error("a range with no number read")
	}
}

func TestClassify(t *testing.T) {
	for word, want := range map[string]string{
		"FixMÁP": FixMAP, "PMÁP": PMAP, "BMÁP": BMAP, "EMÁP": EMAP, "PEMÁP": PEMAP, "MÁP Plusz": MAPPlusz,
		"MÁPP_T": MAPPlusz, "DKJ": DKJ, "PEMÁP": PEMAP, " máp  plusz ": MAPPlusz, "pemap": PEMAP,
	} {
		if typ, ok := classify(word); !ok || typ != want {
			t.Errorf("classify(%q) = %q, %v; want %q", word, typ, ok, want)
		}
	}
	for _, word := range []string{"BABA", "KTV", "1MÁP", "2MÁP", "nyomdai MÁP Plusz", "KTJ I", ""} {
		if typ, ok := classify(word); ok {
			t.Errorf("classify(%q) = %q, supported", word, typ)
		}
	}
	if l := typeLabel("BABA"); l != "Babakötvény" {
		t.Errorf("BABA is %q", l)
	}
}

// recorded reads the recorded answers of both feeds.
func recorded(t *testing.T) ([]priceSheet, []rateRecord) {
	var sheets []priceSheet
	for _, g := range groups {
		var a struct {
			Data struct {
				SettleDate loose         `json:"settle_date"`
				Records    []priceRecord `json:"data"`
			} `json:"data"`
		}
		b, err := os.ReadFile("testdata/prices-" + g + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &a); err != nil {
			t.Fatal(err)
		}
		sheets = append(sheets, priceSheet{Group: g, SettleDate: a.Data.SettleDate, Records: a.Data.Records})
	}
	var r struct {
		Data struct {
			Records []rateRecord `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(mustRead(t, "testdata/rates.json"), &r); err != nil {
		t.Fatal(err)
	}
	return sheets, r.Data.Records
}

// dec is s as a decimal, nil for "".
func dec(s string) *decimal.Decimal {
	if s == "" {
		return nil
	}
	d := decimal.RequireFromString(s)
	return &d
}

// eqDec says whether a and b are both nil, or equal.
func eqDec(a, b *decimal.Decimal) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Equal(*b))
}

func TestReadPrices(t *testing.T) {
	sheets, _ := recorded(t)
	var n notes
	list := readPrices(sheets, &n)
	if len(list) != 259 || len(n.skipped) > 0 || len(n.unreadable) > 0 {
		t.Fatalf("%d series; skipped %v; unreadable %v", len(list), n.skipped, n.unreadable)
	}
	byCode := map[string]listed{}
	for _, l := range list {
		byCode[l.series.Code] = l
		if l.price.Date != "2026-11-23" || l.series.Seen != "2026-11-23" {
			t.Errorf("%s: settle date %s", l.series.Code, l.price.Date)
		}
	}
	// One series of every type in the recordings; the price feed gives no coupon for PMÁP, BMÁP, EMÁP and PEMÁP.
	for _, c := range []struct {
		code, name, securityType, typ string
		supported                     bool
		currency, issue, maturity     string
		coupon, ask, bid, accrued     string
	}{
		{"A291025Q26", "2029/Q2", "FixMÁP", FixMAP, true, "HUF", "2026-10-02", "2029-10-25", "5.5", "100", "99", "0.7772"},
		{"A270122Q24", "2027/Q1", "FixMÁP", FixMAP, true, "HUF", "2024-01-09", "2027-01-22", "7", "", "99", "0.6087"},
		{"A360221I26", "2036/I1", "PMÁP", PMAP, true, "HUF", "2026-07-20", "2036-02-21", "", "100", "99", "1.5534"},
		{"A270127J22", "2027/J", "PMÁP", PMAP, true, "HUF", "2022-09-30", "2027-01-27", "", "", "99", "4.2329"},
		{"A320622R26", "2032/R1", "BMÁP", BMAP, true, "HUF", "2026-06-16", "2032-06-22", "", "100", "99", "0.9421"},
		{"C291025U26", "2029/U_EUR", "EMÁP", EMAP, true, "EUR", "2026-01-27", "2029-10-25", "", "100", "99", "0.2128"},
		{"C261127X21", "2026/X_EUR", "PEMÁP", PEMAP, true, "EUR", "2021-06-08", "2026-11-27", "", "", "99", "1.4918"},
		{"N261129", "N2026/48", "MÁP Plusz", MAPPlusz, true, "HUF", "2021-11-29", "2026-11-29", "6", "", "99", "5.9014"},
		{"A311127M26", "2031/M6", "MÁPP_T", MAPPlusz, true, "HUF", "2026-10-02", "2031-11-27", "5", "100", "99", "0.7123"},
		{"D261223", "D261223", "DKJ", DKJ, true, "HUF", "2025-12-23", "2026-12-23", "0", "99.6181", "99.4984", "0"},
		{"A321202S13", "2032/S_BABA", "BABA", "BABA", false, "HUF", "2013-12-02", "2032-12-02", "", "100", "100", "6.5348"},
		{"A261222D17", "2026/D", "KTV", "KTV", false, "HUF", "2017-05-24", "2026-12-22", "2.75", "99.852", "99.7401", "2.5315"},
	} {
		l, ok := byCode[c.code]
		if !ok {
			t.Errorf("no %s", c.code)
			continue
		}
		s, p := l.series, l.price
		if s.Name != c.name || s.SecurityType != c.securityType || s.Type != c.typ || s.Supported != c.supported ||
			s.Currency != c.currency || s.IssueDate != c.issue || s.Maturity != c.maturity {
			t.Errorf("%s: %+v", c.code, s)
		}
		if !eqDec(s.Coupon, dec(c.coupon)) || !eqDec(p.Coupon, dec(c.coupon)) || !eqDec(p.Ask, dec(c.ask)) ||
			!eqDec(p.Bid, dec(c.bid)) || !eqDec(p.Accrued, dec(c.accrued)) {
			t.Errorf("%s: coupon %v, ask %v, bid %v, accrued %v", c.code, s.Coupon, p.Ask, p.Bid, p.Accrued)
		}
	}
	// Every PEMÁP and EMÁP record has no coupon, and is in euros.
	for _, l := range list {
		if (l.series.Type == PEMAP || l.series.Type == EMAP) && (l.series.Coupon != nil || l.series.Currency != "EUR") {
			t.Errorf("%s: %+v", l.series.Code, l.series)
		}
	}
}

func TestReadPricesLeavesOutWhatItCannotRead(t *testing.T) {
	sheet := priceSheet{Group: "MAP", SettleDate: loose{"", true}, Records: []priceRecord{
		{LongName: loose{"A291025Q26", true}, SecurityType: loose{"FixMÁP", true}, Currency: loose{"HUF", true},
			IssueDate: loose{"2026.10.02", true}, MaturityDate: loose{"2029.10.25", true}, SettleDate: loose{"", true}},
		{LongName: loose{"A291025Q27", true}, SecurityType: loose{"FixMÁP", true}, Currency: loose{"HUF", true},
			IssueDate: loose{"2026.10.02", true}, MaturityDate: loose{"soon", true}, SettleDate: loose{"2026.11.23", true}},
		{LongName: loose{"A291025Q28", true}, SecurityType: loose{"FixMÁP", true}, Currency: loose{"HUF", true},
			IssueDate: loose{"2026.10.02", true}, MaturityDate: loose{"2029.10.25", true}, SettleDate: loose{"2026.11.23", true},
			BidPrice: loose{"99,x", true}, AskPrice: loose{"", true}},
	}}
	var n notes
	list := readPrices([]priceSheet{sheet}, &n)
	if len(list) != 1 || list[0].series.Code != "A291025Q28" || list[0].price.Bid != nil || list[0].price.Ask != nil {
		t.Fatalf("%+v", list)
	}
	if len(n.skipped) != 2 || len(n.unreadable) != 1 {
		t.Errorf("skipped %q, unreadable %q", n.skipped, n.unreadable)
	}
}

func TestReadRates(t *testing.T) {
	_, records := recorded(t)
	var n notes
	periods := readRates(records, &n)
	if len(periods) != 1599 || len(n.skipped) > 0 || len(n.unreadable) > 0 {
		t.Fatalf("%d periods; skipped %v; unreadable %v", len(periods), n.skipped, n.unreadable)
	}
	byKey := map[string]RatePeriod{}
	for _, p := range periods {
		if _, dup := byKey[p.key()]; dup {
			t.Errorf("two records %s", p.key())
		}
		byKey[p.key()] = p
	}
	str := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	for _, c := range []struct {
		key, typ, to, rate, low, high, maturity string
		underIssue                              bool
	}{
		{"2032/J@2026-04-22", PMAP, "2027-04-21", "4.9", "", "", "2032-04-22", false},       // "4,90 %"
		{"2036/I1@2026-07-17", PMAP, "2027-02-20", "4.5", "", "", "2036-02-21", true},       // starts before the issue
		{"2029/R1@2026-10-26", BMAP, "2027-01-25", "6.17", "", "", "2029-04-26", false},     // quarterly
		{"2029/U_EUR@2026-10-25", EMAP, "2027-01-24", "2.642", "", "", "2029-10-25", true},  // three decimals
		{"2028/X_EUR@2026-02-23", PEMAP, "2027-02-22", "2.6", "", "", "2028-02-23", false},  // "2.60", ISO dates
		{"2029/Q2@2026-10-01", FixMAP, "", "5.5", "", "", "2029-10-25", true},               // sale window, still open
		{"2031/M6@2026-10-01", MAPPlusz, "", "", "5", "6", "2031-11-27", true},              // a range of steps
		{"2032/S_BABA@2025-12-02", "BABA", "2026-12-01", "6.7", "", "", "2032-12-02", true}, // not supported
		{"K2025/23@2024-05-27", "1MÁP", "2024-05-31", "6", "", "", "2025-06-04", false},     // not supported
	} {
		p, ok := byKey[c.key]
		if !ok {
			t.Errorf("no %s", c.key)
			continue
		}
		if p.Type != c.typ || str(p.To) != c.to || !eqDec(p.Rate, dec(c.rate)) || !eqDec(p.Low, dec(c.low)) ||
			!eqDec(p.High, dec(c.high)) || str(p.Maturity) != c.maturity || p.UnderIssue == nil ||
			*p.UnderIssue != c.underIssue {
			t.Errorf("%s: %+v", c.key, p)
		}
	}
}
