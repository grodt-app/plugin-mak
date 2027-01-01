package main

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"

	"github.com/grodt-app/grodt/sdk"
	"github.com/grodt-app/grodt/sdk/manifest"
	"github.com/grodt-app/grodt/sdk/ui"
)

// TestEveryManifestHandlerIsRegistered is the check sdk.Serve refuses to start the plugin with: every handler the
// manifest names is one register registers.
func TestEveryManifestHandlerIsRegistered(t *testing.T) {
	if err := sdk.Run(register, nil).CheckManifest("."); err != nil {
		t.Fatal(err)
	}
}

func TestManifest(t *testing.T) {
	b, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Read("mak", b)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "mak" {
		t.Errorf("id = %q, want mak", m.ID)
	}
	// The version is released by a tag that must equal it (release.yml); here it only has to be one.
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(m.Version) {
		t.Errorf("version = %q, want MAJOR.MINOR.PATCH", m.Version)
	}
	if j := m.Jobs["catalog"]; j.Scope != "system" || j.Schedule == nil {
		t.Errorf("the catalog job: %+v", j)
	}
	if j := m.Jobs["coupons"]; j.Scope != "owner" || j.Schedule == nil {
		t.Errorf("the coupons job: %+v", j)
	}
	for _, col := range []string{colSeries, colPrices, colRates, colTerms} {
		if c, ok := m.Collections[col]; !ok || c.Shared == nil || !*c.Shared {
			t.Errorf("the collection %s is not shared: %+v", col, c)
		}
	}
	for _, col := range []string{colPurchases, colManualPrices} {
		if c, ok := m.Collections[col]; !ok || c.Shared != nil && *c.Shared {
			t.Errorf("the collection %s is not the owner's: %+v", col, c)
		}
	}
	if k, ok := m.InstrumentKinds[bondKind]; !ok || k.Valuation != "plugin" {
		t.Errorf("the kind %s: %+v", bondKind, k)
	}
	for _, p := range []string{"allampapir", "akk"} {
		if l, ok := m.Providers[p]; !ok || l.PerMinute == nil || l.PerDay == nil {
			t.Errorf("the provider %s: %+v", p, l)
		}
	}
	if e := m.TransactionEntries["government-bond"]; e.Label != "Government bond" || e.View != "catalog" {
		t.Errorf("the entry: %+v", e)
	}
	if e := m.TransactionEntries["bond-sale"]; e.Label != "Government bond sale" || e.View != "sales" {
		t.Errorf("the sale's entry: %+v", e)
	}
}

// TestEveryViewIsReadByTheCore: every view the plugin registers, called with the requests the other tests use, is
// read by ui.ReadView as the core reads it, with nodes to draw.
func TestEveryViewIsReadByTheCore(t *testing.T) {
	m := stored(t)
	b := newBook(t)
	books := newBooks(t, "2026-11-23")
	books.buy("A270722Q24", "acc-1", "", "2026-11-02", "1000000")
	books.buy("A291025Q26", "acc-1", "", "2026-11-02", "1000000")
	views := []struct {
		name string
		view func() (sdk.View, error)
	}{
		{"catalog", func() (sdk.View, error) {
			return catalogView(m, sdk.ViewRequest{Params: kv("accountId=acc-1", "portfolioId=pf-1")})
		}},
		{"series", func() (sdk.View, error) {
			return seriesView(m, b, sdk.ViewRequest{Params: kv("series=A291025Q26", "accountId=acc-1"),
				Values: values("date=2026-11-23", "face=1000000")})
		}},
		{"sales", func() (sdk.View, error) {
			return salesView(m, books, sdk.ViewRequest{Params: kv("accountId=acc-1")})
		}},
		{"sell", func() (sdk.View, error) {
			return sellView(m, books, sdk.ViewRequest{Params: sellParams("A291025Q26"),
				Values: values("date=2026-11-23", "face=500000")})
		}},
		{"prices", func() (sdk.View, error) {
			return pricesView(m.as("user-1"), b, sdk.ViewRequest{Params: kv("series=A270722Q24")})
		}},
		{"holding", func() (sdk.View, error) {
			return holdingPanel(m, books, sdk.ViewRequest{Params: map[string]string{"instrumentId": instrument("A270722Q24")}})
		}},
	}
	for _, tt := range views {
		t.Run(tt.name, func(t *testing.T) {
			v, err := tt.view()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			tree, err := ui.ReadView(raw)
			if err != nil {
				t.Fatalf("the core refuses the view %s: %v", tt.name, err)
			}
			if len(tree.Nodes) == 0 {
				t.Errorf("the view %s has no nodes", tt.name)
			}
		})
	}
}
