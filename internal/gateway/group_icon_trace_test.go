package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

func TestGatewayTraceGroupIcon(t *testing.T) {
	fresh(t)
	ra, rb := &keyed{}, &keyed{}
	serveOn(t, "relay-a", "ka", []string{"gemini-2.5-pro", "doubao-1-5-pro"}, ra)
	serveOn(t, "relay-b", "kb", []string{"gemini-2.5-flash", "doubao-seed-2.0-pro", "claude-sonnet-4-5"}, rb)

	groups := []provider.Group{
		// Explicit icon overrides automatic maker match
		{ID: "explicit-pool", Name: "Explicit Pool", Icon: "claude-color", Members: []string{"relay-a/gemini-2.5-pro", "relay-b/gemini-2.5-flash"}, Routing: provider.Ordered},
		// Auto-matched Doubao vendor icon
		{ID: "doubao-pool", Name: "Doubao Pool", Members: []string{"relay-a/doubao-1-5-pro", "relay-b/doubao-seed-2.0-pro"}, Routing: provider.Ordered},
		// Mixed makers fall back to empty (FAN)
		{ID: "mixed-pool", Name: "Mixed Pool", Members: []string{"relay-a/gemini-2.5-pro", "relay-b/claude-sonnet-4-5"}, Routing: provider.Ordered},
		// Subgroups for nested trace check
		{ID: "sub-auto", Name: "Sub Auto", Members: []string{"relay-b/gemini-2.5-flash"}, Routing: provider.Ordered},
		{ID: "sub-explicit", Name: "Sub Explicit", Icon: "minimax-color", Members: []string{"relay-a/gemini-2.5-pro"}, Routing: provider.Ordered},
		{ID: "sub-mixed", Name: "Sub Mixed", Members: []string{"relay-a/gemini-2.5-pro", "relay-b/claude-sonnet-4-5"}, Routing: provider.Ordered},
		// Parent combining subgroups of Gemini (auto -> gemini-color)
		{ID: "nested-gemini", Name: "Nested Gemini", Members: []string{"group/sub-auto", "group/sub-explicit"}, Routing: provider.Ordered},
		// Parent combining mixed subgroup (auto -> "")
		{ID: "nested-mixed", Name: "Nested Mixed", Members: []string{"group/sub-auto", "group/sub-mixed"}, Routing: provider.Ordered},
	}
	for _, g := range groups {
		if err := provider.SaveGroup(g); err != nil {
			t.Fatalf("save %s: %v", g.ID, err)
		}
	}

	s := New()
	ask := func(model string) *GroupRef {
		t.Helper()
		code, body := postAs(t, s, "sess-"+model, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
		if code != 200 {
			t.Fatalf("%s: status %d %s", model, code, body)
		}
		r := s.trace.routes[len(s.trace.routes)-1]
		if r.Group == nil {
			t.Fatalf("%s: trace missing GroupRef", model)
		}
		return r.Group
	}

	if g := ask("group/explicit-pool"); g.Icon != "claude-color" {
		t.Errorf("explicit-pool GroupRef.Icon = %q, want claude-color", g.Icon)
	}
	if g := ask("group/doubao-pool"); g.Icon != "doubao-color" {
		t.Errorf("doubao-pool GroupRef.Icon = %q, want doubao-color", g.Icon)
	}
	if g := ask("group/mixed-pool"); g.Icon != "" {
		t.Errorf("mixed-pool GroupRef.Icon = %q, want empty", g.Icon)
	}

	nested := ask("group/nested-gemini")
	if nested.Icon != "gemini-color" {
		t.Errorf("nested-gemini GroupRef.Icon = %q, want gemini-color", nested.Icon)
	}
	subIcons := map[string]string{}
	for _, sub := range nested.Subs {
		subIcons[sub.ID] = sub.Icon
	}
	if subIcons["sub-auto"] != "gemini-color" {
		t.Errorf("sub-auto SubGroup.Icon = %q, want gemini-color (subs=%+v)", subIcons["sub-auto"], nested.Subs)
	}
	if subIcons["sub-explicit"] != "minimax-color" {
		t.Errorf("sub-explicit SubGroup.Icon = %q, want minimax-color (subs=%+v)", subIcons["sub-explicit"], nested.Subs)
	}

	nestedMix := ask("group/nested-mixed")
	if nestedMix.Icon != "" {
		t.Errorf("nested-mixed GroupRef.Icon = %q, want empty", nestedMix.Icon)
	}
	mixSubIcons := map[string]string{}
	for _, sub := range nestedMix.Subs {
		mixSubIcons[sub.ID] = sub.Icon
	}
	if mixSubIcons["sub-auto"] != "gemini-color" || mixSubIcons["sub-mixed"] != "" {
		t.Errorf("nested-mixed SubGroups = %+v", nestedMix.Subs)
	}

	// Legacy trace JSON without "icon" unmarshals cleanly with empty Icon
	var legacy GroupRef
	if err := json.Unmarshal([]byte(`{"id":"old","name":"Old","routing":"order","members":["relay-a/gemini-2.5-pro"],"subs":[{"id":"sub","name":"Sub","routing":"order","in":"old"}]}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Icon != "" || len(legacy.Subs) != 1 || legacy.Subs[0].Icon != "" {
		t.Fatalf("legacy trace unmarshal: %+v", legacy)
	}
}

// Remote magpie (#2920): another magpie's /v1/models exposes a routing group's
// built-in logo as magpie_icon (never a local file: upload, never to a shared
// non-magpie caller), and a downstream magpie carries it onto Entry.Icons while
// ignoring forged/invalid values and remaining compatible with older peers.
func TestRemoteMagpieGroupIconPassthrough(t *testing.T) {
	fresh(t)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"object":"list","data":[`+
			`{"id":"group/gemini-remote","object":"model","owned_by":"office","magpie_by":"routing group","magpie_icon":"gemini-color"},`+
			`{"id":"group/forged","object":"model","owned_by":"office","magpie_by":"routing group","magpie_icon":"file:../secret.png"},`+
			`{"id":"group/old-peer","object":"model","owned_by":"office","magpie_by":"routing group"}]}`)
	}))
	t.Cleanup(remote.Close)

	if _, err := provider.Add(provider.Provider{ID: "office", Name: "Office", Key: "magpie", Preset: provider.RemoteMagpiePreset, Chat: remote.URL}); err != nil {
		t.Fatal(err)
	}
	p, _ := provider.Find("office")
	if _, err := p.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Local providers and groups on this magpie (ra has an explicit provider icon so
	// local-mixed proves a single-provider fallback logo is never emitted as magpie_icon)
	if err := provider.Save(provider.Provider{ID: "ra", Name: "Relay A", Icon: "openai", Key: "k", Chat: "http://127.0.0.1:1/v1", Models: []string{"gemini-2.5-pro", "claude-sonnet-4-5"}}); err != nil {
		t.Fatal(err)
	}
	fileIcon, err := provider.StoreIcon([]byte("\x89PNG\r\n\x1a\n00000000remote"))
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{ID: "local-auto", Name: "Local Auto", Members: []string{"ra/gemini-2.5-pro"}}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{ID: "local-file", Name: "Local File", Icon: fileIcon, Members: []string{"ra/gemini-2.5-pro"}}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{ID: "local-mixed", Name: "Local Mixed", Members: []string{"ra/gemini-2.5-pro", "ra/claude-sonnet-4-5"}}); err != nil {
		t.Fatal(err)
	}

	// Downstream entries reflect remote magpie_icon cleanly
	entries := map[string]provider.Entry{}
	for _, e := range provider.Catalog() {
		entries[e.ID] = e
	}
	if got := entries["office/group/gemini-remote"].Icons; !slices.Equal(got, []string{"gemini-color"}) {
		t.Errorf("office/group/gemini-remote Icons = %v, want [gemini-color]", got)
	}
	if got := entries["office/group/forged"].Icons; len(got) != 0 {
		t.Errorf("office/group/forged Icons = %v, want empty", got)
	}
	if got := entries["office/group/old-peer"].Icons; len(got) != 0 {
		t.Errorf("office/group/old-peer Icons = %v, want empty", got)
	}

	// /v1/models for another magpie carries magpie_icon for local-auto and chained remote group, not for local-file or local-mixed
	fetchList := func(ua string, remoteAddr string) map[string]string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/v1/models", nil)
		req.RemoteAddr = remoteAddr
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		if strings.HasPrefix(ua, "magpie") {
			req.Header.Set(provider.DrawersHeader, "1")
		}
		New().Handler().ServeHTTP(rec, req)
		var out struct {
			Data []struct {
				ID   string `json:"id"`
				Icon string `json:"magpie_icon"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, row := range out.Data {
			m[row.ID] = row.Icon
		}
		return m
	}

	asMagpie := fetchList("magpie", "127.0.0.1:50000")
	if asMagpie["group/local-auto"] != "gemini-color" {
		t.Errorf("magpie list group/local-auto magpie_icon = %q, want gemini-color", asMagpie["group/local-auto"])
	}
	if asMagpie["office/group/gemini-remote"] != "gemini-color" {
		t.Errorf("magpie list chained office/group/gemini-remote magpie_icon = %q, want gemini-color", asMagpie["office/group/gemini-remote"])
	}
	if asMagpie["group/local-file"] != "" {
		t.Errorf("magpie list leaked file icon: %q", asMagpie["group/local-file"])
	}
	if asMagpie["group/local-mixed"] != "" {
		t.Errorf("magpie list mixed group magpie_icon = %q, want empty", asMagpie["group/local-mixed"])
	}

	// Non-magpie remote/shared caller receives no magpie_icon
	asShared := fetchList("Cursor-CLI/1.0", "192.168.1.50:50000")
	for id, ic := range asShared {
		if ic != "" {
			t.Errorf("shared caller received magpie_icon %q on %s", ic, id)
		}
	}
}
