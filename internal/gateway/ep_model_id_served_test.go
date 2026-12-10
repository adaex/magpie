package gateway

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/usage"
)

// endpointUp is a custom inference-endpoint provider: the model is listed by
// a user-chosen id (deepseek-v4.1-flash) and requested through a deployment id
// (ep-…), while the reply names the model's dated version with hyphens for
// dots (deepseek-v4-1-flash-261017) or another model altogether.
type endpointUp struct {
	mu     sync.Mutex
	served string
	got    string
}

func (a *endpointUp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	m := modelOf(b)
	a.mu.Lock()
	a.got = m
	served := a.served
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"id":"x","object":"chat.completion","model":"`+served+
		`","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],`+
		`"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`)
}

func (a *endpointUp) lastModel() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.got
}

func csvSwappedColumn(t *testing.T, rows []usage.Row) []string {
	t.Helper()
	var buf bytes.Buffer
	if err := usage.WriteCSV(&buf, rows); err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := slices.Index(recs[0], "swapped")
	if col < 0 {
		t.Fatalf("CSV header missing swapped column: %v", recs[0])
	}
	var out []string
	for _, rec := range recs[1:] {
		out = append(out, rec[col])
	}
	return out
}

// A model listed by an id of the user's own and served through a deployment id
// is not swapped when its reply names its dated version: the deployment id can
// never equal a model version, but magpie's own name for the model does. The
// live route, usage ledger, Requests page and CSV export all agree.
func TestEndpointIDServedByDatedModelNameIsNoSwap(t *testing.T) {
	fresh(t)
	up := &endpointUp{served: "deepseek-v4-1-flash-261017"}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)

	if err := provider.Save(provider.Provider{
		ID:     "example",
		Name:   "Example",
		Key:    "k",
		Chat:   srv.URL + "/v1",
		Models: []string{"ep-20260101000000-abcde"},
	}); err != nil {
		t.Fatal(err)
	}
	s := settings.Load()
	s.ModelIDs = map[string]string{"example/deepseek-v4.1-flash": "ep-20260101000000-abcde"}
	if err := settings.Save(s); err != nil {
		t.Fatal(err)
	}

	gw := New()
	rec := httptest.NewRecorder()
	gw.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(
		`{"model":"example/deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := up.lastModel(); got != "ep-20260101000000-abcde" {
		t.Fatalf("request went out as %q, want the endpoint id", got)
	}
	gw.trace.mu.Lock()
	r := *gw.trace.routes[len(gw.trace.routes)-1]
	gw.trace.mu.Unlock()
	if r.Swapped || len(r.Tries) == 0 || r.Tries[len(r.Tries)-1].Swapped {
		b, _ := json.Marshal(r)
		t.Errorf("dated reply to an endpoint id marked swapped: %s", b)
	}
	rows, _, _ := usage.Ledger(usage.All, usage.Filter{})
	if len(rows) != 1 {
		t.Fatalf("ledger rows = %d, want 1", len(rows))
	}
	if rows[0].Swapped {
		t.Errorf("usage ledger row marked swapped: model %q wire %q served %q", rows[0].Model, rows[0].Wire, rows[0].Served)
	}
	if got := csvSwappedColumn(t, rows); !slices.Equal(got, []string{"false"}) {
		t.Errorf("CSV swapped column = %v, want [false]", got)
	}
	page := usage.QueryPage(usage.All, usage.Filter{}, 0, 20)
	if len(page.Rows) != 1 {
		t.Fatalf("request page rows = %d, want 1", len(page.Rows))
	}
	if page.Rows[0].Swapped {
		t.Errorf("request page row marked swapped: model %q wire %q served %q", page.Rows[0].Model, page.Rows[0].Wire, page.Rows[0].Served)
	}
}

// A reply naming another model altogether is still a swap behind a deployment
// id: the internal name catches it even though the deployment id matches
// nothing the vendor names. Live route, ledger, Requests page and CSV export
// all mark it swapped.
func TestEndpointIDAnsweredByAnotherModelIsSwap(t *testing.T) {
	fresh(t)
	up := &endpointUp{served: "kimi-k3.1-pro-261105"}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)

	if err := provider.Save(provider.Provider{
		ID:     "example",
		Name:   "Example",
		Key:    "k",
		Chat:   srv.URL + "/v1",
		Models: []string{"ep-20260101000000-abcde"},
	}); err != nil {
		t.Fatal(err)
	}
	s := settings.Load()
	s.ModelIDs = map[string]string{"example/deepseek-v4.1-flash": "ep-20260101000000-abcde"}
	if err := settings.Save(s); err != nil {
		t.Fatal(err)
	}

	gw := New()
	rec := httptest.NewRecorder()
	gw.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(
		`{"model":"example/deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := up.lastModel(); got != "ep-20260101000000-abcde" {
		t.Fatalf("request went out as %q, want the endpoint id", got)
	}
	gw.trace.mu.Lock()
	r := *gw.trace.routes[len(gw.trace.routes)-1]
	gw.trace.mu.Unlock()
	if !r.Swapped || len(r.Tries) == 0 || !r.Tries[len(r.Tries)-1].Swapped {
		b, _ := json.Marshal(r)
		t.Errorf("another model answering an endpoint id not marked swapped: %s", b)
	}
	rows, _, _ := usage.Ledger(usage.All, usage.Filter{})
	if len(rows) != 1 || !rows[0].Swapped {
		t.Errorf("usage ledger row not marked swapped: %+v", rows)
	}
	if got := csvSwappedColumn(t, rows); !slices.Equal(got, []string{"true"}) {
		t.Errorf("CSV swapped column = %v, want [true]", got)
	}
	page := usage.QueryPage(usage.All, usage.Filter{}, 0, 20)
	if len(page.Rows) != 1 || !page.Rows[0].Swapped {
		t.Errorf("request page row not marked swapped: %+v", page.Rows)
	}
}

// Kept routes loaded from history re-judge swaps using both the wire id and
// the internal model id: a dated reply, an echoed wire id, or a relay rename
// is cleared, while another model answering stays swapped.
func TestRouteKeptEndpointIDNotSwapped(t *testing.T) {
	for _, c := range []struct {
		name              string
		model, wire, srvd string
		want              bool
	}{
		{"dated reply to endpoint id", "deepseek-v4.1-flash", "ep-20260101000000-abcde", "deepseek-v4-1-flash-261017", false},
		{"echoed endpoint id", "deepseek-v4.1-flash", "ep-20260101000000-abcde", "ep-20260101000000-abcde", false},
		{"relay rename behind endpoint id", "moonshot-kimi-k3", "ep-20260101000000-abcde", "kimi-k3", false},
		{"another model behind endpoint id", "deepseek-v4.1-flash", "ep-20260101000000-abcde", "kimi-k3.1-pro-261105", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &Route{
				Swapped: true,
				Served:  c.srvd,
				Tries: []Try{{
					ID:      "example",
					Model:   c.model,
					Wire:    c.wire,
					Served:  c.srvd,
					Swapped: true,
				}},
			}
			r.routedAgain()
			if r.Swapped != c.want || r.Tries[0].Swapped != c.want {
				t.Errorf("routedAgain(%s): route.Swapped=%v try.Swapped=%v, want %v", c.name, r.Swapped, r.Tries[0].Swapped, c.want)
			}
		})
	}
}

// CheckRelay judges replies against both the wire deployment id and the
// internal model name: neither a dated version reply nor an echoed deployment
// id is reported as another model, while a different model still is.
func TestCheckRelayEndpointID(t *testing.T) {
	for _, c := range []struct {
		name       string
		served     string
		wantServed string
	}{
		{"dated version reply", "deepseek-v4-1-flash-261017", ""},
		{"echoed endpoint id", "ep-20260101000000-abcde", ""},
		{"another model", "kimi-k3.1-pro-261105", "kimi-k3.1-pro-261105"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fresh(t)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Model    string `json:"model"`
					Messages []struct {
						Content any `json:"content"`
					} `json:"messages"`
					Tools []any `json:"tools"`
				}
				b, _ := io.ReadAll(r.Body)
				json.Unmarshal(b, &req)
				prompt := ""
				for _, m := range req.Messages {
					prompt += fmt.Sprint(m.Content)
				}
				text, tool := relayRight(prompt, len(req.Tools) > 0)
				w.Header().Set("Content-Type", "text/event-stream")
				ev := func(v any) {
					j, _ := json.Marshal(v)
					fmt.Fprintf(w, "data: %s\n\n", j)
				}
				if tool != "" {
					i := strings.Index(tool, "{")
					ev(map[string]any{"id": "c", "model": c.served, "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "t1", "type": "function", "function": map[string]any{"name": tool[:i], "arguments": tool[i:]}}}}}}})
				} else {
					ev(map[string]any{"id": "c", "model": c.served, "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": text}}}})
				}
				finish := "stop"
				if tool != "" {
					finish = "tool_calls"
				}
				ev(map[string]any{"id": "c", "model": c.served, "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}})
				ev(map[string]any{"id": "c", "model": c.served, "choices": []any{}, "usage": map[string]any{"prompt_tokens": 20, "completion_tokens": 10, "total_tokens": 30}})
				io.WriteString(w, "data: [DONE]\n\n")
			}))
			t.Cleanup(up.Close)
			if err := provider.Save(provider.Provider{
				ID:     "example",
				Name:   "Example",
				Key:    "k",
				Chat:   up.URL + "/v1",
				Models: []string{"ep-20260101000000-abcde"},
			}); err != nil {
				t.Fatal(err)
			}
			s := settings.Load()
			s.ModelIDs = map[string]string{"example/deepseek-v4.1-flash": "ep-20260101000000-abcde"}
			if err := settings.Save(s); err != nil {
				t.Fatal(err)
			}
			res := New().CheckRelay(context.Background(), "example", "deepseek-v4.1-flash")
			if len(res.Parts) == 0 {
				t.Fatal("CheckRelay returned no parts")
			}
			for _, p := range res.Parts {
				if !p.OK {
					t.Fatalf("part %s %s failed: %+v", p.Kind, p.Ask, p)
				}
				if p.Served != c.wantServed {
					t.Errorf("part %s %s: Served=%q, want %q", p.Kind, p.Ask, p.Served, c.wantServed)
				}
			}
		})
	}
}
