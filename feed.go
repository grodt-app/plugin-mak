package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"time"
)

// The client of allampapir.hu's two unofficial JSON feeds. Both are POST requests with
// a JSON body. Since 2026 the site guards them with a CSRF token: GET /api/csrf sets the cookie csrf_cookie_name and
// answers the same token, which every POST sends back in the header X-CSRF-TOKEN beside the cookie; without both the
// answer is 403 with the message csrf_failed. The site's own script fetches a new token once when a POST answers so,
// and so does this client.

const (
	feedBase  = "https://www.allampapir.hu/api"
	userAgent = "grodt-plugin-mak/1"
)

// groups are the price feed's groups the catalogue fetches. 1MAP is not among them: the feed answers it 404 "Nem
// található a keresett állampapír" (no such security; checked 2026-11-22), as no 1MÁP series is sold or outstanding.
var groups = []string{"MAP", "MAPP", "EMAP", "DKJ", "BABA"}

// take is sdk.Limit.Take of the provider allampapir: one before every request.
type take func() (ok bool, retryAt time.Time, err error)

// limited is the provider's request limit, reached: the job waits until retryAt.
type limited struct{ retryAt time.Time }

func (l *limited) Error() string { return "allampapir.hu's request limit is reached" }

// feed is the client, for one job call: its cookie jar holds the CSRF cookie, token the token.
type feed struct {
	base   string
	client *http.Client
	take   take
	token  string
}

func newFeed(base string, t take) *feed {
	jar, _ := cookiejar.New(nil) // never fails without options
	return &feed{base: base, client: &http.Client{Timeout: 30 * time.Second, Jar: jar}, take: t}
}

// answer is the envelope of every answer: message "ok" (in any case) and data, or another message.
type answer struct {
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// do sends the request, after taking a limit token, and returns the answer's status and its envelope. A body that is
// not a JSON envelope is an error that quotes its start.
func (f *feed) do(ctx context.Context, method, path string, body any) (int, answer, error) {
	ok, retryAt, err := f.take()
	if err != nil {
		return 0, answer{}, err
	}
	if !ok {
		return 0, answer{}, &limited{retryAt}
	}
	var in io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, answer{}, err
		}
		in = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, f.base+path, in)
	if err != nil {
		return 0, answer{}, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-TOKEN", f.token)
	}
	res, err := f.client.Do(req)
	if err != nil {
		return 0, answer{}, fmt.Errorf("allampapir.hu %s: %w", path, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return 0, answer{}, fmt.Errorf("allampapir.hu %s: %w", path, err)
	}
	var a answer
	if err := json.Unmarshal(b, &a); err != nil {
		return 0, answer{}, fmt.Errorf("allampapir.hu %s answered %d with no JSON: %.80q", path, res.StatusCode, b)
	}
	return res.StatusCode, a, nil
}

// csrf fetches a new token, and with it the cookie.
func (f *feed) csrf(ctx context.Context) error {
	status, a, err := f.do(ctx, http.MethodGet, "/csrf", nil)
	if err != nil {
		return err
	}
	var t struct {
		Token string `json:"token"`
	}
	if status != http.StatusOK || !strings.EqualFold(a.Message, "ok") || json.Unmarshal(a.Data, &t) != nil || t.Token == "" {
		return fmt.Errorf("allampapir.hu /csrf answered %d %q with no token", status, a.Message)
	}
	f.token = t.Token
	return nil
}

// post sends body to path and decodes the answer's data into out. It fetches a token first, and once more when the
// answer is csrf_failed. A status other than 200, or a message other than ok, is an error that names both.
func (f *feed) post(ctx context.Context, path string, body, out any) error {
	if f.token == "" {
		if err := f.csrf(ctx); err != nil {
			return err
		}
	}
	status, a, err := f.do(ctx, http.MethodPost, path, body)
	if err == nil && status == http.StatusForbidden && a.Message == "csrf_failed" {
		if err := f.csrf(ctx); err != nil {
			return err
		}
		status, a, err = f.do(ctx, http.MethodPost, path, body)
	}
	if err != nil {
		return err
	}
	if status != http.StatusOK || !strings.EqualFold(a.Message, "ok") {
		return fmt.Errorf("allampapir.hu %s answered %d %q", path, status, a.Message)
	}
	if err := json.Unmarshal(a.Data, out); err != nil {
		return fmt.Errorf("allampapir.hu %s: its data cannot be read: %w", path, err)
	}
	return nil
}

// loose is a JSON value read as text, whatever it is: a string as it is, a number as it is written (so that no
// float is involved), true or false. Null is not set. The feeds send the same field as a string one day and a number
// another (the DKJ group sends accruedInterest 0, the others "0,7123").
type loose struct {
	text string
	set  bool
}

func (l *loose) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case bytes.Equal(b, []byte("null")):
		*l = loose{}
	case len(b) > 0 && b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*l = loose{s, true}
	case len(b) > 0 && (b[0] == '{' || b[0] == '['):
		*l = loose{string(b), true} // never a value of these feeds; read as text, it is unreadable as any field
	default:
		*l = loose{string(b), true}
	}
	return nil
}

// priceSheet is the price feed's answer for one group: a snapshot of its series for one settle date.
type priceSheet struct {
	Group      string        `json:"-"`
	SettleDate loose         `json:"settle_date"`
	Records    []priceRecord `json:"data"`
}

// priceRecord is one series of the price feed, as sent. Fields not read here (yields, maturityInDays…) are left out.
type priceRecord struct {
	LongName        loose `json:"longName"`
	Name            loose `json:"name"`
	SecurityType    loose `json:"securityType"`
	Currency        loose `json:"currency"`
	IssueDate       loose `json:"issueDate"`
	MaturityDate    loose `json:"maturityDate"`
	SettleDate      loose `json:"settleDate"`
	BidPrice        loose `json:"bidPrice"`
	AskPrice        loose `json:"askPrice"`
	AccruedInterest loose `json:"accruedInterest"`
	Coupon          loose `json:"coupon"`
}

// rateRecord is one record of the rate feed, as sent: a series' rate from validFrom to validTo, both included.
type rateRecord struct {
	Type       loose `json:"type"`
	Name       loose `json:"name"`
	ValidFrom  loose `json:"validFrom"`
	ValidTo    loose `json:"validTo"`
	Rate       loose `json:"rate"`
	Maturity   loose `json:"maturity"`
	Tenor      loose `json:"tenor"`
	UnderIssue loose `json:"underIssue"`
}

// prices fetches the price feed's group: {"paper": group}.
func (f *feed) prices(ctx context.Context, group string) (priceSheet, error) {
	var s struct {
		SettleDate loose          `json:"settle_date"`
		Records    *[]priceRecord `json:"data"`
	}
	if err := f.post(ctx, "/networkRate/get_prices", map[string]string{"paper": group}, &s); err != nil {
		return priceSheet{}, fmt.Errorf("price feed, group %s: %w", group, err)
	}
	if s.Records == nil {
		return priceSheet{}, fmt.Errorf("price feed, group %s: the answer holds no list of series", group)
	}
	return priceSheet{Group: group, SettleDate: s.SettleDate, Records: *s.Records}, nil
}

// allPrices fetches every group of groups. One that fails fails them all, so that a run stores a whole snapshot or
// nothing.
func (f *feed) allPrices(ctx context.Context) ([]priceSheet, error) {
	var sheets []priceSheet
	for _, g := range groups {
		s, err := f.prices(ctx, g)
		if err != nil {
			return nil, err
		}
		sheets = append(sheets, s)
	}
	return sheets, nil
}

// rates fetches the rate feed: every series' whole history of announced rates, on every call.
func (f *feed) rates(ctx context.Context) ([]rateRecord, error) {
	var s struct {
		Records *[]rateRecord `json:"data"`
	}
	if err := f.post(ctx, "/retailInterest/get_all_data", map[string]string{}, &s); err != nil {
		return nil, fmt.Errorf("rate feed: %w", err)
	}
	if s.Records == nil {
		return nil, errors.New("rate feed: the answer holds no list of rates")
	}
	return *s.Records, nil
}
