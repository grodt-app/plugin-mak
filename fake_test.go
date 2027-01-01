package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/grodt-app/grodt/sdk"
	"github.com/grodt-app/grodt/sdk/manifest"
)

// site is allampapir.hu answering with the answers recorded in testdata on 2026-11-22, as the real site does: GET
// /api/csrf sets the cookie and answers the token, and a POST without both is 403 csrf_failed. Under /akk it is also
// ÁKK's data API, answering getCashflow with the cash flows recorded in testdata/akk the same night, and a code with
// none as ÁKK answers a code it does not know.
type site struct {
	t         *testing.T
	mu        sync.Mutex
	files     map[string][]byte // the answer of each POST, by "prices-<group>" or "rates"
	status    map[string]int    // a status other than 200 for one
	token     string            // the token /csrf answers; "" is the recorded one
	reject    int               // how many POSTs to answer csrf_failed even with the token
	requests  []string
	akkFiles  map[string][]byte // the cash flow of each series code
	akkStatus map[string]int    // a status other than 200 for one
	akkTake   take              // ÁKK's limit; nil always allows
}

const recordedToken = "recordedtokenreplacedrecordedtok"

func newSite(t *testing.T) *site {
	s := &site{t: t, files: map[string][]byte{}, status: map[string]int{}, akkFiles: map[string][]byte{},
		akkStatus: map[string]int{}}
	names, err := filepath.Glob("testdata/akk/*.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		s.akkFiles[strings.TrimSuffix(filepath.Base(name), ".json")] = mustRead(t, name)
	}
	for _, name := range []string{"prices-MAP", "prices-MAPP", "prices-EMAP", "prices-DKJ", "prices-BABA", "rates"} {
		b, err := os.ReadFile("testdata/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		s.files[name] = b
	}
	return s
}

// feed is a client of s, whose limit always allows.
func (s *site) feed() *feed {
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	s.t.Cleanup(srv.Close)
	return newFeed(srv.URL+"/api", func() (bool, time.Time, error) { return true, time.Time{}, nil })
}

// akk is an ÁKK client of s.
func (s *site) akk() *akk {
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	s.t.Cleanup(srv.Close)
	t := s.akkTake
	if t == nil {
		t = func() (bool, time.Time, error) { return true, time.Time{}, nil }
	}
	return newAKK(srv.URL+"/akk", t)
}

// akkCalls is the codes ÁKK was asked for, in order.
func (s *site) akkCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var codes []string
	for _, r := range s.requests {
		if code, ok := strings.CutPrefix(r, "GET akk "); ok {
			codes = append(codes, code)
		}
	}
	return codes
}

func (s *site) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.t
	if ua := r.Header.Get("User-Agent"); ua != userAgent {
		t.Errorf("User-Agent %q", ua)
	}
	if r.URL.Path == "/akk" {
		q := r.URL.Query()
		code := q.Get("longName")
		s.requests = append(s.requests, "GET akk "+code)
		if r.Method != http.MethodGet || q.Get("query") != "getCashflow" || len(q) != 2 {
			t.Errorf("ÁKK asked %s %s", r.Method, r.URL)
		}
		b, ok := s.akkFiles[code]
		if !ok {
			b = mustRead(t, "testdata/akk-unknown.json")
		}
		if st := s.akkStatus[code]; st != 0 {
			w.WriteHeader(st)
		}
		w.Write(b)
		return
	}
	token := cmp.Or(s.token, recordedToken)
	if r.Method == http.MethodGet && r.URL.Path == "/api/csrf" {
		s.requests = append(s.requests, "GET /csrf")
		http.SetCookie(w, &http.Cookie{Name: "csrf_cookie_name", Value: token, Path: "/"})
		b := []byte(strings.Replace(string(mustRead(t, "testdata/csrf.json")), recordedToken, token, 1))
		w.Write(b)
		return
	}
	body, _ := io.ReadAll(r.Body)
	s.requests = append(s.requests, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api")+" "+string(body))
	cookie, err := r.Cookie("csrf_cookie_name")
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("%s %s with Content-Type %q", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
	}
	if err != nil || cookie.Value != token || r.Header.Get("X-CSRF-TOKEN") != token || s.reject > 0 {
		s.reject = max(0, s.reject-1)
		w.WriteHeader(http.StatusForbidden)
		w.Write(mustRead(t, "testdata/csrf-failed.json"))
		return
	}
	var name string
	switch r.URL.Path {
	case "/api/networkRate/get_prices":
		var p struct{ Paper string }
		json.Unmarshal(body, &p)
		name = "prices-" + p.Paper
	case "/api/retailInterest/get_all_data":
		if string(body) != "{}" {
			t.Errorf("rates asked with %s", body)
		}
		name = "rates"
	}
	b, ok := s.files[name]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"message":"Nem található a keresett állampapír","data":null,"code":404,"status":false}`))
		return
	}
	if st := s.status[name]; st != 0 {
		w.WriteHeader(st)
	}
	w.Write(b)
}

func mustRead(t *testing.T, path string) []byte {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// edit changes the answer name: change is given each record of its list, as decoded JSON, and returns it changed, or
// nil to leave it out. settle, when not "", replaces the settle dates of a price sheet.
func (s *site) edit(name, settle string, change func(r map[string]any) map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var a map[string]any
	if err := json.Unmarshal(s.files[name], &a); err != nil {
		s.t.Fatal(err)
	}
	data := a["data"].(map[string]any)
	out := []any{}
	for _, r := range data["data"].([]any) {
		rec := r.(map[string]any)
		if settle != "" {
			rec["settleDate"] = settle
		}
		if rec = change(rec); rec != nil {
			out = append(out, rec)
		}
	}
	data["data"] = out
	if settle != "" {
		data["settle_date"] = settle
	}
	b, err := json.Marshal(a)
	if err != nil {
		s.t.Fatal(err)
	}
	s.files[name] = b
}

// memory is the core's storage of the plugin's collections, in memory, as the manifest declares them: it refuses a
// document without one of its collection's indexed fields, or with one of another type. The memory newMemory makes is
// a system job's call, and of the owner ""; as(owner) is the same storage as an owner's call sees it, which keeps
// the owners' collections apart and refuses to write a shared one, as the core does.
type memory struct {
	t       *testing.T
	indexed map[string]map[string]string
	shared  map[string]bool
	docs    map[string]map[string]json.RawMessage
	owners  map[string]map[string]map[string]json.RawMessage // each owner's collections, by owner
	owner   string                                           // "" for a system job's call
	puts    int
}

func newMemory(t *testing.T) *memory {
	m, err := manifest.Read("mak", mustRead(t, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	mem := &memory{t: t, indexed: map[string]map[string]string{}, shared: map[string]bool{},
		docs: map[string]map[string]json.RawMessage{}, owners: map[string]map[string]map[string]json.RawMessage{}}
	own := map[string]map[string]json.RawMessage{}
	for name, c := range m.Collections {
		mem.indexed[name] = c.Indexed
		mem.shared[name] = c.Shared != nil && *c.Shared
		mem.docs[name] = map[string]json.RawMessage{}
		if !mem.shared[name] {
			own[name] = mem.docs[name]
		}
	}
	mem.owners[""] = own
	return mem
}

// as is m as a call of owner sees it: the shared collections, and owner's own.
func (m *memory) as(owner string) *memory {
	v := *m
	v.owner, v.docs = owner, map[string]map[string]json.RawMessage{}
	own := m.owners[owner]
	if own == nil {
		own = map[string]map[string]json.RawMessage{}
		for name, shared := range m.shared {
			if !shared {
				own[name] = map[string]json.RawMessage{}
			}
		}
		m.owners[owner] = own
	}
	for name, d := range m.docs {
		if m.shared[name] {
			v.docs[name] = d
		}
	}
	for name, d := range own {
		v.docs[name] = d
	}
	return &v
}

func (m *memory) put(col, key string, doc any) error {
	idx, ok := m.indexed[col]
	if !ok {
		return fmt.Errorf("no collection %s", col)
	}
	if m.shared[col] && m.owner != "" {
		return fmt.Errorf("%s is shared: only a system job's call writes it", col)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}
	for f, typ := range idx {
		v, ok := fields[f].(string)
		if _, err := time.Parse(time.DateOnly, v); !ok || (typ == "date" && err != nil) {
			return fmt.Errorf("%s %s: the indexed field %s is not a %s: %v", col, key, f, typ, fields[f])
		}
	}
	m.docs[col][key] = b
	m.puts++
	return nil
}

func (m *memory) del(col, key string) error {
	if _, ok := m.indexed[col]; !ok {
		return fmt.Errorf("no collection %s", col)
	}
	if m.shared[col] && m.owner != "" {
		return fmt.Errorf("%s is shared: only a system job's call deletes from it", col)
	}
	delete(m.docs[col], key)
	return nil
}

func (m *memory) get(col, key string, doc any) (bool, error) {
	b, ok := m.docs[col][key]
	if !ok {
		return false, nil
	}
	return true, sdk.Document{JSON: b}.Decode(doc)
}

func (m *memory) query(col string, q query) (sdk.Page, error) {
	idx := m.indexed[col]
	field := func(b json.RawMessage, f string) string {
		var fields map[string]any
		json.Unmarshal(b, &fields)
		s, _ := fields[f].(string)
		return s
	}
	compare := func(f, a, b string) int {
		if idx[f] == "decimal" {
			return decimal.RequireFromString(a).Cmp(decimal.RequireFromString(b))
		}
		return strings.Compare(a, b)
	}
	var keys []string
	for _, k := range slices.Sorted(maps.Keys(m.docs[col])) {
		ok := true
		for _, w := range q.where {
			if _, declared := idx[w.field]; !declared {
				return sdk.Page{}, fmt.Errorf("%s is not indexed in %s", w.field, col)
			}
			c := compare(w.field, field(m.docs[col][k], w.field), w.value)
			ok = ok && map[string]bool{"eq": c == 0, "lt": c < 0, "lte": c <= 0, "gt": c > 0, "gte": c >= 0}[w.op]
		}
		if ok {
			keys = append(keys, k)
		}
	}
	if q.orderBy != "" {
		if _, declared := idx[q.orderBy]; !declared {
			return sdk.Page{}, fmt.Errorf("%s is not indexed in %s", q.orderBy, col)
		}
		slices.SortStableFunc(keys, func(a, b string) int {
			return compare(q.orderBy, field(m.docs[col][a], q.orderBy), field(m.docs[col][b], q.orderBy))
		})
	}
	if q.desc {
		slices.Reverse(keys)
	}
	from, _ := strconv.Atoi(q.cursor)
	limit := cmp.Or(q.limit, 100)
	if limit > 1000 {
		return sdk.Page{}, fmt.Errorf("limit %d", limit)
	}
	var page sdk.Page
	for i := from; i < len(keys) && i < from+limit; i++ {
		page.Documents = append(page.Documents, sdk.Document{Key: keys[i], JSON: m.docs[col][keys[i]]})
	}
	if from+limit < len(keys) {
		page.Next = strconv.Itoa(from + limit)
	}
	return page, nil
}

// snapshot is every document stored, as JSON, to compare.
func (m *memory) snapshot() string {
	b, _ := json.Marshal(m.docs)
	return string(b)
}
