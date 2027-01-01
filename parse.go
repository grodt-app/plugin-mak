package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/shopspring/decimal"
)

// The series types, as the plugin names them. A series of any
// other type is kept in the catalogue as "not supported yet", under the feed's own word.
const (
	FixMAP   = "FixMÁP"
	PMAP     = "PMÁP"
	BMAP     = "BMÁP"
	EMAP     = "EMÁP"
	PEMAP    = "PEMÁP"
	MAPPlusz = "MÁP Plusz"
	DKJ      = "DKJ"
)

// types are the supported types in the order the catalogue lists them.
var types = []string{FixMAP, PMAP, BMAP, EMAP, PEMAP, MAPPlusz, DKJ}

// typeWords maps the feeds' words for a supported type, folded (fold), to the type. Both feeds use the same words,
// but for MÁP Plusz: the price feed calls the series sold since 2024 MÁPP_T, the rate feed MÁP Plusz.
var typeWords = map[string]string{
	"fixmap":    FixMAP,
	"pmap":      PMAP,
	"bmap":      BMAP,
	"emap":      EMAP,
	"pemap":     PEMAP,
	"map plusz": MAPPlusz,
	"mapp_t":    MAPPlusz,
	"dkj":       DKJ,
}

// unsupportedLabels names the types not supported yet whose feed word is not what a user knows them by.
var unsupportedLabels = map[string]string{"baba": "Babakötvény"}

// classify returns the type of a series whose feed calls its type word, and whether it is supported. A type not
// supported keeps the feed's word, trimmed.
func classify(word string) (typ string, supported bool) {
	if t, ok := typeWords[fold(word)]; ok {
		return t, true
	}
	return strings.TrimSpace(word), false
}

// typeLabel is how a user knows the type typ.
func typeLabel(typ string) string {
	if l, ok := unsupportedLabels[fold(typ)]; ok {
		return l
	}
	return typ
}

// fold is s in lower case, without the accents of Hungarian letters and with its spaces collapsed, so that "PEMÁP",
// "pemap" and a decomposed "PEMÁP" are the same.
func fold(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case unicode.Is(unicode.Mn, r): // a combining accent
			continue
		case unicode.IsSpace(r):
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		switch r {
		case 'á':
			r = 'a'
		case 'é':
			r = 'e'
		case 'í':
			r = 'i'
		case 'ó', 'ö', 'ő':
			r = 'o'
		case 'ú', 'ü', 'ű':
			r = 'u'
		}
		b.WriteRune(r)
	}
	return b.String()
}

var (
	plainDecimal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
	dottedDate   = regexp.MustCompile(`^[0-9]{4}\.[0-9]{2}\.[0-9]{2}$`)
	isoDate      = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	seriesCode   = regexp.MustCompile(`^[A-Z0-9]{4,32}$`)
	currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)
)

// errAbsent is a field that is null, empty or blank: absent, not wrong.
var errAbsent = errors.New("absent")

// number reads a number as the feeds write it, exactly: "99,0000", "5,50 %", "2.90", " 1 234,5", or a JSON number
// such as 0. Spaces (also non-breaking ones) and a "%" are left out, and a decimal comma is a point. A blank value is
// errAbsent; anything else that is not a plain decimal, such as "1e5" or "1.234,5", is an error.
func number(l loose) (decimal.Decimal, error) {
	s := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == ' ' || r == ' ' || r == '%' {
			return -1
		}
		return r
	}, l.text)
	if !l.set || s == "" {
		return decimal.Decimal{}, errAbsent
	}
	if strings.Contains(s, ",") {
		if strings.Contains(s, ".") {
			return decimal.Decimal{}, fmt.Errorf("%q is not a number", l.text)
		}
		s = strings.Replace(s, ",", ".", 1)
	}
	if !plainDecimal.MatchString(s) {
		return decimal.Decimal{}, fmt.Errorf("%q is not a number", l.text)
	}
	return decimal.NewFromString(s)
}

// rate reads a rate as the rate feed writes it: one number ("4,90 %", "2.60"), or a range "6,25 - 7,25 %", which the
// feed gives for a MÁP Plusz series, from its first step's rate to its last. Exactly one of one and low with high is
// set. A blank value is errAbsent.
func rate(l loose) (one, low, high *decimal.Decimal, err error) {
	if before, after, ok := strings.Cut(l.text, " - "); ok && l.set {
		lo, err1 := number(loose{before, true})
		hi, err2 := number(loose{after, true})
		if err1 != nil || err2 != nil {
			return nil, nil, nil, fmt.Errorf("%q is not a rate", l.text)
		}
		return nil, &lo, &hi, nil
	}
	d, err := number(l)
	if err != nil {
		return nil, nil, nil, err
	}
	return &d, nil, nil, nil
}

// date reads a date as the feeds write it, "2026.11.23" or "2026-11-23", into YYYY-MM-DD. A blank value is errAbsent.
func date(l loose) (string, error) {
	s := strings.TrimSpace(l.text)
	if !l.set || s == "" {
		return "", errAbsent
	}
	if !dottedDate.MatchString(s) && !isoDate.MatchString(s) {
		return "", fmt.Errorf("%q is not a date", l.text)
	}
	s = strings.ReplaceAll(s, ".", "-")
	if _, err := time.Parse(time.DateOnly, s); err != nil {
		return "", fmt.Errorf("%q is not a date", l.text)
	}
	return s, nil
}

// text is l trimmed, "" when it is not set.
func text(l loose) string { return strings.TrimSpace(l.text) }

// notes collects what a run could not read, for its summary.
type notes struct {
	skipped    []string // records left out, with why
	unreadable []string // fields read as absent because they could not be read, with where
}

// optional reads an optional decimal field: nil when it is absent, and nil with a note when it cannot be read.
func (n *notes) optional(where, field string, l loose) *decimal.Decimal {
	d, err := number(l)
	if errors.Is(err, errAbsent) {
		return nil
	}
	if err != nil {
		n.unreadable = append(n.unreadable, fmt.Sprintf("%s %s: %v", where, field, err))
		return nil
	}
	return &d
}

// listed is one series a price sheet lists, and its price on the sheet's settle date.
type listed struct {
	series Series
	price  Price
}

// readPrices reads the price feed's sheets. A record is left out, with a note, when its series code, type, currency,
// issue date, maturity date or settle date cannot be read: it then changes nothing that is stored. The settle date is
// the record's own, else the sheet's (the DKJ sheet's is empty, its records' are not); never the day of the run.
func readPrices(sheets []priceSheet, n *notes) []listed {
	var out []listed
	for _, sh := range sheets {
		sheetDate, sheetErr := date(sh.SettleDate)
		for i, r := range sh.Records {
			code := text(r.LongName)
			where := fmt.Sprintf("%s series %d", sh.Group, i+1)
			if code != "" {
				where = code
			}
			skip := func(why string) { n.skipped = append(n.skipped, where+": "+why) }
			issue, err1 := date(r.IssueDate)
			maturity, err2 := date(r.MaturityDate)
			settle, err3 := date(r.SettleDate)
			if err3 != nil {
				settle, err3 = sheetDate, sheetErr
			}
			switch {
			case !seriesCode.MatchString(code):
				skip(fmt.Sprintf("the series code %q cannot be read", code))
				continue
			case text(r.SecurityType) == "":
				skip("no type")
				continue
			case !currencyCode.MatchString(text(r.Currency)):
				skip(fmt.Sprintf("the currency %q cannot be read", text(r.Currency)))
				continue
			case err1 != nil:
				skip("issue date: " + err1.Error())
				continue
			case err2 != nil:
				skip("maturity date: " + err2.Error())
				continue
			case err3 != nil:
				skip("no settle date")
				continue
			}
			typ, supported := classify(text(r.SecurityType))
			p := Price{
				V: 1, Code: code, Date: settle,
				Bid:     n.optional(where, "bidPrice", r.BidPrice),
				Ask:     n.optional(where, "askPrice", r.AskPrice),
				Accrued: n.optional(where, "accruedInterest", r.AccruedInterest),
				Coupon:  n.optional(where, "coupon", r.Coupon),
			}
			name := text(r.Name)
			if name == "" {
				name = code
			}
			out = append(out, listed{
				series: Series{
					V: 1, Code: code, Name: name, SecurityType: text(r.SecurityType), Type: typ, Supported: supported,
					Group: sh.Group, Currency: text(r.Currency), IssueDate: issue, Maturity: maturity,
					Coupon: p.Coupon, Seen: settle,
				},
				price: p,
			})
		}
	}
	return out
}

// readRates reads the rate feed's records. A record is left out, with a note, when its type, name or first day cannot
// be read. Its other fields are optional: a last day, a rate, a maturity that cannot be read is absent, with a note.
func readRates(records []rateRecord, n *notes) []RatePeriod {
	var out []RatePeriod
	for i, r := range records {
		name := text(r.Name)
		where := fmt.Sprintf("rate %d", i+1)
		if name != "" {
			where = fmt.Sprintf("rate of %s from %s", name, text(r.ValidFrom))
		}
		from, err := date(r.ValidFrom)
		switch {
		case name == "" || text(r.Type) == "":
			n.skipped = append(n.skipped, where+": no name or type")
			continue
		case err != nil:
			n.skipped = append(n.skipped, where+": validFrom: "+err.Error())
			continue
		}
		typ, supported := classify(text(r.Type))
		p := RatePeriod{V: 1, Name: name, FeedType: text(r.Type), Type: typ, Supported: supported, From: from,
			RateText: text(r.Rate)}
		if to, err := date(r.ValidTo); err == nil {
			p.To = &to
		} else if !errors.Is(err, errAbsent) {
			n.unreadable = append(n.unreadable, where+" validTo: "+err.Error())
		}
		if one, lo, hi, err := rate(r.Rate); err == nil {
			p.Rate, p.Low, p.High = one, lo, hi
		} else if !errors.Is(err, errAbsent) {
			n.unreadable = append(n.unreadable, where+" rate: "+err.Error())
		}
		if m, err := date(r.Maturity); err == nil {
			p.Maturity = &m
		} else if !errors.Is(err, errAbsent) {
			n.unreadable = append(n.unreadable, where+" maturity: "+err.Error())
		}
		if t := text(r.Tenor); t != "" {
			p.Tenor = &t
		}
		switch text(r.UnderIssue) {
		case "true", "1":
			p.UnderIssue = new(true)
		case "false", "0":
			p.UnderIssue = new(false)
		}
		out = append(out, p)
	}
	return out
}
