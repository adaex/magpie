package usage

import (
	"bytes"
	"encoding/csv"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
)

// A model listed under a user-chosen id and sent upstream under a provider's
// deployment id (ModelIDs: example/deepseek-v4.1-flash -> ep-…) is not marked
// swapped across the ledger, CSV export, Requests page, block pricer, or
// session row pricer when the reply names that model (dated, hyphenated,
// region-tailed, or echoing the deployment id). A reply naming another model
// is still marked swapped on every path.
func TestEndpointIDLedgerPageAndCSVNotSwapped(t *testing.T) {
	pageHome(t)
	if err := provider.Save(provider.Provider{
		ID:     "example",
		Name:   "Example",
		Key:    "k",
		Chat:   "https://example.invalid/v1",
		Models: []string{"ep-20260101000000-abcde", "ep-20260101000000-fghij"},
	}); err != nil {
		t.Fatal(err)
	}
	cfg := settings.Settings{
		ModelIDs: map[string]string{
			"example/deepseek-v4.1-flash":    "ep-20260101000000-abcde",
			"example/deepseek-v4.1-flash-sg": "ep-20260101000000-fghij",
		},
	}
	if err := settings.Save(cfg); err != nil {
		t.Fatal(err)
	}

	os.MkdirAll(filepath.Dir(Path()), 0o755)
	now := time.Now().Truncate(time.Second)
	cases := []struct {
		name   string
		model  string
		wire   string
		served string
		want   bool
	}{
		{"dated hyphenated reply", "deepseek-v4.1-flash", "ep-20260101000000-abcde", "deepseek-v4-1-flash-261017", false},
		{"echoed endpoint id", "deepseek-v4.1-flash", "ep-20260101000000-abcde", "ep-20260101000000-abcde", false},
		{"region tail on internal model", "deepseek-v4.1-flash-sg", "ep-20260101000000-fghij", "deepseek-v4.1-flash", false},
		{"another model answered", "deepseek-v4.1-flash", "ep-20260101000000-abcde", "kimi-k3.1-pro-261105", true},
	}
	wantByServed := map[string]bool{}
	for i, c := range cases {
		wantByServed[c.served] = c.want
		Append(Record{
			Time:     now.Add(time.Duration(i) * time.Second),
			Agent:    "codex",
			Provider: "example",
			Host:     "example.invalid",
			Model:    c.model,
			Wire:     c.wire,
			Served:   c.served,
			Input:    100,
			Output:   20,
			Millis:   500,
			TTFT:     100,
			Status:   200,
		})
	}

	// 1. Ledger (also backs CLI `magpie usage --csv` and GUI CSV routes).
	rows, _, _ := Ledger(All, Filter{})
	if len(rows) != len(cases) {
		t.Fatalf("ledger rows = %d, want %d", len(rows), len(cases))
	}
	for _, row := range rows {
		if want := wantByServed[row.Served]; row.Swapped != want {
			t.Errorf("Ledger row model=%q served=%q: Swapped=%v, want %v", row.Model, row.Served, row.Swapped, want)
		}
	}

	// 2. CSV export (WriteCSV).
	var buf bytes.Buffer
	if err := WriteCSV(&buf, rows); err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != len(cases)+1 {
		t.Fatalf("csv rows = %d, want %d", len(recs)-1, len(cases))
	}
	servedCol := slices.Index(recs[0], "served_model")
	swappedCol := slices.Index(recs[0], "swapped")
	sentCol := slices.Index(recs[0], "sent_model")
	if servedCol < 0 || swappedCol < 0 || sentCol < 0 {
		t.Fatalf("missing expected CSV columns in %v", recs[0])
	}
	for _, rec := range recs[1:] {
		want := "false"
		if wantByServed[rec[servedCol]] {
			want = "true"
		}
		if rec[swappedCol] != want {
			t.Errorf("CSV served=%q sent_model=%q: swapped=%q, want %q", rec[servedCol], rec[sentCol], rec[swappedCol], want)
		}
	}

	// 3. Requests page (QueryPage) and provider speed swapped count.
	page := QueryPage(All, Filter{}, 0, 100)
	if len(page.Rows) != len(cases) {
		t.Fatalf("QueryPage rows = %d, want %d", len(page.Rows), len(cases))
	}
	for _, row := range page.Rows {
		if want := wantByServed[row.Served]; row.Swapped != want {
			t.Errorf("QueryPage row model=%q served=%q: Swapped=%v, want %v", row.Model, row.Served, row.Swapped, want)
		}
	}
	swappedSpeeds := map[string]int{}
	for _, ps := range page.ProviderSpeeds {
		if ps.Provider == "example" {
			swappedSpeeds[ps.Model] = ps.Swapped
		}
	}
	if swappedSpeeds["deepseek-v4.1-flash"] != 1 || swappedSpeeds["deepseek-v4.1-flash-sg"] != 0 {
		t.Errorf("ProviderSpeeds swapped counts = %v, want flash=1 flash-sg=0", swappedSpeeds)
	}

	// 4. blockPricer.as directly (catches missing exemptions like RegionTail
	//    even before rowChunk.row's legacy fixup runs).
	bp := newBlockPricer(provider.Renames{}, cfg.Wires(), func(Record) *catalog.Price { return nil })
	for _, c := range cases {
		a := bp.as("example", c.model, c.served, "", "", "", billedAt{})
		if got := a.flags&2 != 0; got != c.want {
			t.Errorf("blockPricer.as(%s: model=%q served=%q): swapped=%v, want %v", c.name, c.model, c.served, got, c.want)
		}
	}

	// 5. sessionRowPricer directly (shared-computer gateway rows pass source="").
	priceRow := sessionRowPricer(cfg)
	for _, c := range cases {
		row := priceRow(Record{Provider: "example", Model: c.model, Served: c.served}, "")
		if row.Swapped != c.want {
			t.Errorf("sessionRowPricer(%s: model=%q served=%q): Swapped=%v, want %v", c.name, c.model, c.served, row.Swapped, c.want)
		}
	}
}

// A dated reply behind a deployment id keeps the requested model's price; a
// genuine swap to another model behind the same deployment id is still priced
// as the model that answered (servedInstead).
func TestEndpointIDPricingAndRealSwap(t *testing.T) {
	pageHome(t)
	os.MkdirAll(filepath.Dir(catalog.CachePath()), 0o755)
	if err := os.WriteFile(catalog.CachePath(), []byte(`{"deepseek":{"id":"deepseek","models":{"deepseek-v4.1-flash":{"id":"deepseek-v4.1-flash","cost":{"input":1,"output":4}},"deepseek-v4-1-flash-261017":{"id":"deepseek-v4-1-flash-261017","cost":{"input":9,"output":90}}}},`+
		`"moonshotai":{"id":"moonshotai","models":{"kimi-k3.1-pro":{"id":"kimi-k3.1-pro","cost":{"input":5,"output":20}}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	catalog.Reset()
	if err := provider.Save(provider.Provider{
		ID:     "example",
		Name:   "Example",
		Key:    "k",
		Chat:   "https://example.invalid/v1",
		Models: []string{"ep-20260101000000-abcde"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := settings.Save(settings.Settings{
		ModelIDs: map[string]string{"example/deepseek-v4.1-flash": "ep-20260101000000-abcde"},
	}); err != nil {
		t.Fatal(err)
	}

	os.MkdirAll(filepath.Dir(Path()), 0o755)
	now := time.Now().Truncate(time.Second)
	Append(Record{
		Time: now, Provider: "example", Model: "deepseek-v4.1-flash", Wire: "ep-20260101000000-abcde",
		Served: "deepseek-v4-1-flash-261017", Input: 1_000_000, Output: 1_000_000, Status: 200,
	})
	Append(Record{
		Time: now.Add(time.Second), Provider: "example", Model: "deepseek-v4.1-flash", Wire: "ep-20260101000000-abcde",
		Served: "kimi-k3.1-pro", Input: 1_000_000, Output: 1_000_000, Status: 200,
	})

	rows, _, _ := Ledger(All, Filter{})
	page := QueryPage(All, Filter{}, 0, 20)
	for _, list := range [][]Row{rows, page.Rows} {
		if len(list) != 2 {
			t.Fatalf("rows = %d, want 2", len(list))
		}
		for _, r := range list {
			switch r.Served {
			case "deepseek-v4-1-flash-261017":
				if r.Swapped || !r.Priced || math.Abs(r.Cost-5) > 1e-9 {
					t.Errorf("dated reply: swapped=%v priced=%v cost=%v, want false true 5", r.Swapped, r.Priced, r.Cost)
				}
			case "kimi-k3.1-pro":
				if !r.Swapped || !r.Priced || math.Abs(r.Cost-25) > 1e-9 {
					t.Errorf("real swap reply: swapped=%v priced=%v cost=%v, want true true 25", r.Swapped, r.Priced, r.Cost)
				}
			default:
				t.Errorf("unexpected served %q", r.Served)
			}
		}
	}
}
