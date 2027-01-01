package main

import (
	"encoding/json"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
)

// The catalogue's documents, in the plugin's three shared collections (manifest.json), which only the catalog job
// writes and every call reads. Every rate and price is a percentage, as MÁK publishes it (a rate of 5.5 is 5.50 % a
// year; a price of 99.852 is 99.852 % of par), kept as an exact decimal. Dates are YYYY-MM-DD. Each document carries
// "v", its shape's version.

// Series is a document of the collection series, under the series code (the price feed's longName, "A291025Q26"): a
// series as the newest price snapshot that listed it says. A series that leaves the feed keeps its document as it
// last was.
type Series struct {
	V    int    `json:"v"`
	Code string `json:"code"`
	// Name is MÁK's name of the series, "2029/Q2" or "2029/U_EUR": the name the rate feed gives its rates under.
	Name string `json:"name"`
	// SecurityType is the price feed's word for its type, as sent: "FixMÁP", "MÁPP_T", "BABA".
	SecurityType string `json:"securityType"`
	// Type is one of types when Supported, else SecurityType.
	Type      string `json:"type"`
	Supported bool   `json:"supported"`
	// Group is the price feed's group that lists it: MAP, MAPP, EMAP, DKJ or BABA.
	Group     string `json:"group"`
	Currency  string `json:"currency"`
	IssueDate string `json:"issueDate"`
	Maturity  string `json:"maturity"`
	// Coupon is the price feed's coupon, the annual rate, as it last gave one: a day without it keeps it. Nil while the feed never gave one, as for PMÁP, BMÁP, EMÁP and PEMÁP.
	Coupon *decimal.Decimal `json:"coupon"`
	// Seen is the settle date of the newest snapshot that listed it. The catalogue is the series seen on the newest
	// settle date.
	Seen string `json:"seen"`
	// Price is the newest snapshot's price: the document of prices under Seen.
	Price Price `json:"price"`
	// CurrentRate is the rate on Seen, for the catalogue to show; nil when none is known. The rules use the rates.
	CurrentRate *CurrentRate `json:"currentRate"`
}

// CurrentRate is a series' rate on a day: the price feed's coupon (Source "coupon"), or that of the rate feed's
// record that holds the day (Source "rates"), whose From and To it gives. Pending is a record that holds the day
// without a rate yet (Grodt's "rate pending"). A MÁP Plusz record gives a range, Low to High, not one Rate.
type CurrentRate struct {
	Source  string           `json:"source"`
	Rate    *decimal.Decimal `json:"rate"`
	Low     *decimal.Decimal `json:"low"`
	High    *decimal.Decimal `json:"high"`
	From    *string          `json:"from"`
	To      *string          `json:"to"`
	Pending bool             `json:"pending"`
}

// Price is a document of the collection prices, under "<code>@<date>": a series' prices in the price feed's
// snapshot for the settle date Date, as published. Bid is MÁK's buy-back price, Ask its sale price (nil when MÁK no
// longer sells the series), Accrued the accrued interest on Date, all clean, as % of par; Coupon the snapshot's
// coupon. A snapshot fetched again for the same settle date replaces what it gives, and keeps what it leaves out.
type Price struct {
	V       int              `json:"v"`
	Code    string           `json:"code"`
	Date    string           `json:"date"`
	Bid     *decimal.Decimal `json:"bid"`
	Ask     *decimal.Decimal `json:"ask"`
	Accrued *decimal.Decimal `json:"accrued"`
	Coupon  *decimal.Decimal `json:"coupon"`
}

func (p Price) key() string { return p.Code + "@" + p.Date }

// RatePeriod is a document of the collection rates, under "<name>@<validFrom>": one record of the rate feed, as
// published: the series Name's rate from From to To, both included (To nil while the feed gives none). Name is the
// series' name, not its code: the rate feed gives no code, and keeps the records of series long gone. A record
// published again replaces what it gives and keeps what it leaves out; a corrected rate replaces the old one.
//
// What a record is differs by type (checked in the feed on 2026-11-22): for PMÁP, BMÁP, EMÁP and PEMÁP, one record
// per coupon period, the first starting a day or a few before the issue date; for FixMÁP and MÁP Plusz, one record
// per series, its sale window (To nil while it is sold) with its rate, for MÁP Plusz a range of its steps; DKJ none.
type RatePeriod struct {
	V int `json:"v"`
	// Name is the series' name, "2032/J".
	Name string `json:"name"`
	// FeedType is the rate feed's word for its type, as sent; Type and Supported are as a Series'.
	FeedType   string           `json:"feedType"`
	Type       string           `json:"type"`
	Supported  bool             `json:"supported"`
	From       string           `json:"validFrom"`
	To         *string          `json:"validTo"`
	Rate       *decimal.Decimal `json:"rate"`
	Low        *decimal.Decimal `json:"low"`
	High       *decimal.Decimal `json:"high"`
	RateText   string           `json:"rateText"` // the rate as sent, "4,90 %"
	Maturity   *string          `json:"maturity"`
	Tenor      *string          `json:"tenor"`
	UnderIssue *bool            `json:"underIssue"`
}

func (r RatePeriod) key() string { return r.Name + "@" + r.From }

// The collections, as the manifest declares them.
const (
	colSeries = "series"
	colPrices = "prices"
	colRates  = "rates"
)

// store is the plugin's storage, as the catalogue uses it: sdk.Documents of a call, or a fake in tests.
type store interface {
	put(collection, key string, doc any) error
	get(collection, key string, doc any) (bool, error)
	query(collection string, q query) (sdk.Page, error)
	del(collection, key string) error
}

// query is an sdk.Query whose filters a fake store can read: sdk.Filter keeps its own unexported.
type query struct {
	where   []cond
	orderBy string
	desc    bool
	limit   int
	cursor  string
}

// cond is a filter: field op value, op one of eq, lt, lte, gt, gte.
type cond struct{ field, op, value string }

// callStore is the store of a call of the core.
type callStore struct{ c *sdk.Call }

func (s callStore) put(col, key string, doc any) error { return s.c.Collection(col).Put(key, doc) }

func (s callStore) get(col, key string, doc any) (bool, error) {
	return s.c.Collection(col).Get(key, doc)
}

func (s callStore) del(col, key string) error {
	_, err := s.c.Collection(col).Delete(key)
	return err
}

func (s callStore) query(col string, q query) (sdk.Page, error) {
	ops := map[string]func(string, any) sdk.Filter{"eq": sdk.Eq, "lt": sdk.Lt, "lte": sdk.Lte, "gt": sdk.Gt, "gte": sdk.Gte}
	var where []sdk.Filter
	for _, w := range q.where {
		where = append(where, ops[w.op](w.field, w.value))
	}
	return s.c.Collection(col).Query(sdk.Query{Where: where, OrderBy: q.orderBy, Desc: q.desc, Limit: q.limit,
		Cursor: q.cursor})
}

// all returns every document q finds, page by page, decoded as T.
func all[T any](s store, col string, q query) ([]T, error) {
	q.limit = 1000
	var out []T
	for {
		page, err := s.query(col, q)
		if err != nil {
			return nil, err
		}
		for _, d := range page.Documents {
			var v T
			if err := d.Decode(&v); err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		if page.Next == "" {
			return out, nil
		}
		q.cursor = page.Next
	}
}

// same says whether a and b are the same document.
func same(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}
