package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestModelIconDoubaoAndMakers(t *testing.T) {
	cases := []struct {
		model, want string
	}{
		{"doubao-1-5-pro", "doubao-color"},
		{"ark/doubao-seed-2.0-pro", "doubao-color"},
		{"relay/vendor/doubao-pro-32k", "doubao-color"},
		{"hunyuan-turbo", "hunyuan-color"},
		{"ernie-4.5", "wenxin-color"},
		{"wenxin-4", "wenxin-color"},
		{"longcat-2.5", "longcat"},
		{"gemini-2.5-pro", "gemini-color"},
		{"google/gemini-2.5-flash", "gemini-color"},
		{"claude-sonnet-4-5", "claude-color"},
		{"gpt-5", "openai"},
		{"deepseek-chat", "deepseek-color"},
		{"custom-unknown-llm", ""},
		{"relay/", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ModelIcon(tc.model); got != tc.want {
			t.Errorf("ModelIcon(%q) = %q, want %q", tc.model, got, tc.want)
		}
	}
}

func TestResolveGroupIcon(t *testing.T) {
	all := []Group{
		{ID: "gemini-sub", Name: "Gemini Sub", Members: []string{"relay-a/gemini-2.5-flash", "relay-b/google/gemini-2.5-pro:high:fast#work"}},
		{ID: "mixed-sub", Name: "Mixed Sub", Members: []string{"relay-a/gemini-2.5-pro", "relay-b/claude-sonnet-4-5"}},
		{ID: "cyc-a", Name: "Cycle A", Members: []string{"group/cyc-b", "relay-a/gemini-2.5-pro"}},
		{ID: "cyc-b", Name: "Cycle B", Members: []string{"group/cyc-a", "relay-b/gemini-2.5-flash"}},
		{ID: "empty-cyc-a", Name: "Empty Cycle A", Members: []string{"group/empty-cyc-b"}},
		{ID: "empty-cyc-b", Name: "Empty Cycle B", Members: []string{"group/empty-cyc-a"}},
	}
	cases := []struct {
		name      string
		g         Group
		wantAuto  string
		wantFinal string
	}{
		{
			name:      "explicit overrides auto",
			g:         Group{ID: "g1", Icon: "claude-color", Members: []string{"relay-a/gemini-2.5-pro", "relay-b/gemini-2.5-flash"}},
			wantAuto:  "gemini-color",
			wantFinal: "claude-color",
		},
		{
			name:      "explicit file icon overrides auto",
			g:         Group{ID: "g2", Icon: "file:0123456789abcdef.png", Members: []string{"relay-a/gemini-2.5-pro"}},
			wantAuto:  "gemini-color",
			wantFinal: "file:0123456789abcdef.png",
		},
		{
			name:      "same maker across relays with modifiers and blank items",
			g:         Group{ID: "gemini-pool", Members: []string{"", "relay-a/", "relay-a/gemini-2.5-pro:high", "relay-b/google/gemini-2.5-flash:fast#work"}},
			wantAuto:  "gemini-color",
			wantFinal: "gemini-color",
		},
		{
			name:      "doubao auto match",
			g:         Group{ID: "doubao-pool", Members: []string{"relay-a/doubao-1-5-pro", "relay-b/doubao-seed-2.0-pro"}},
			wantAuto:  "doubao-color",
			wantFinal: "doubao-color",
		},
		{
			name:      "mixed makers falls back empty",
			g:         Group{ID: "mixed", Members: []string{"relay-a/gemini-2.5-pro", "relay-b/claude-sonnet-4-5"}},
			wantAuto:  "",
			wantFinal: "",
		},
		{
			name:      "unknown model falls back empty",
			g:         Group{ID: "unknown", Members: []string{"relay-a/gemini-2.5-pro", "relay-b/my-custom-llm"}},
			wantAuto:  "",
			wantFinal: "",
		},
		{
			name:      "only empty or provider-only items falls back empty",
			g:         Group{ID: "empty", Members: []string{"", "   ", "relay-a/"}},
			wantAuto:  "",
			wantFinal: "",
		},
		{
			name:      "nested same maker subgroup resolves",
			g:         Group{ID: "parent-ok", Members: []string{"group/gemini-sub", "relay-c/gemini-2.5-pro"}},
			wantAuto:  "gemini-color",
			wantFinal: "gemini-color",
		},
		{
			name:      "nested mixed subgroup falls back empty",
			g:         Group{ID: "parent-mix", Members: []string{"group/mixed-sub", "relay-c/gemini-2.5-pro"}},
			wantAuto:  "",
			wantFinal: "",
		},
		{
			name:      "cycle with same maker does not loop and resolves",
			g:         all[2],
			wantAuto:  "gemini-color",
			wantFinal: "gemini-color",
		},
		{
			name:      "pure cycle without models does not loop and returns empty",
			g:         all[4],
			wantAuto:  "",
			wantFinal: "",
		},
		{
			name:      "matched models from pattern are resolved too",
			g:         Group{ID: "pat", Match: []string{"relay-a/claude-*"}, Matched: []string{"relay-a/claude-sonnet-4-5", "relay-a/claude-opus-4-5"}},
			wantAuto:  "claude-color",
			wantFinal: "claude-color",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AutoGroupIcon(tc.g, all); got != tc.wantAuto {
				t.Errorf("AutoGroupIcon = %q, want %q", got, tc.wantAuto)
			}
			if got := ResolveGroupIcon(tc.g, all); got != tc.wantFinal {
				t.Errorf("ResolveGroupIcon = %q, want %q", got, tc.wantFinal)
			}
		})
	}
}

func TestGroupIconPersistValidatePruneShareAndLegacy(t *testing.T) {
	fastHome(t)
	if err := Save(Provider{ID: "ra", Name: "Relay A", Icon: "openai", Key: "k1", Chat: "http://127.0.0.1:1/v1", Models: []string{"gemini-2.5-pro", "custom-a"}}); err != nil {
		t.Fatal(err)
	}
	if err := Save(Provider{ID: "rb", Name: "Relay B", Icon: "deepseek-color", Key: "k2", Chat: "http://127.0.0.1:1/v1", Models: []string{"gemini-2.5-flash", "claude-sonnet-4-5"}}); err != nil {
		t.Fatal(err)
	}

	// Reject forged/traversal/invalid icons
	bad := []string{
		"file:../secret.png",
		"file:../../etc/passwd",
		"FILE:0123456789abcdef.png",
		"file:bad.png",
		"file:0123456789abcdef.exe",
		"https://example.com/icon.png",
		"../gemini-color",
		"Gemini-Color",
		"-leading-dash",
		strings.Repeat("a", 49),
	}
	for _, ic := range bad {
		if err := SaveGroup(Group{ID: "bad", Name: "Bad", Icon: ic, Members: []string{"ra/gemini-2.5-pro"}}); err == nil {
			t.Errorf("SaveGroup accepted invalid icon %q", ic)
		}
	}

	// Built-in icon persists (whitespace trimmed) and overrides auto-match in catalog entries
	if err := SaveGroup(Group{ID: "custom", Name: "Custom", Icon: "  claude-color  ", Members: []string{"ra/gemini-2.5-pro", "rb/gemini-2.5-flash"}}); err != nil {
		t.Fatal(err)
	}
	g, _, ok := FindGroup(GroupPrefix + "custom")
	if !ok || g.Icon != "claude-color" {
		t.Fatalf("saved icon = %q (ok=%v), want claude-color", g.Icon, ok)
	}

	// Auto-matched group uses single vendor logo in catalog entries; mixed group keeps stacked provider logos
	if err := SaveGroup(Group{ID: "gemini-pool", Name: "Gemini Pool", Members: []string{"ra/gemini-2.5-pro", "rb/gemini-2.5-flash"}}); err != nil {
		t.Fatal(err)
	}
	if err := SaveGroup(Group{ID: "mixed-pool", Name: "Mixed Pool", Members: []string{"ra/gemini-2.5-pro", "rb/claude-sonnet-4-5"}}); err != nil {
		t.Fatal(err)
	}
	byGroup := map[string][]string{}
	for _, e := range Catalog() {
		if e.Group != "" {
			byGroup[e.Group] = e.Icons
		}
	}
	if !slices.Equal(byGroup["custom"], []string{"claude-color"}) {
		t.Errorf("custom Entry.Icons = %v, want [claude-color]", byGroup["custom"])
	}
	if !slices.Equal(byGroup["gemini-pool"], []string{"gemini-color"}) {
		t.Errorf("gemini-pool Entry.Icons = %v, want [gemini-color]", byGroup["gemini-pool"])
	}
	if !slices.Equal(byGroup["mixed-pool"], []string{"openai", "deepseek-color"}) {
		t.Errorf("mixed-pool Entry.Icons = %v, want [openai deepseek-color]", byGroup["mixed-pool"])
	}

	// CopyGroup keeps Icon; ShareGroup keeps built-in icon
	cp, err := CopyGroup("custom", "Custom Copy")
	if err != nil || cp.Icon != "claude-color" {
		t.Fatalf("CopyGroup icon = %q, err = %v", cp.Icon, err)
	}
	sharedBuiltin, err := ShareGroup("custom")
	if err != nil || !strings.Contains(sharedBuiltin, `"icon":"claude-color"`) {
		t.Fatalf("ShareGroup built-in icon missing: %v %s", err, sharedBuiltin)
	}

	// Uploaded file: icon persists, survives pruneIcons, and is stripped when shared
	keptPNG := []byte("\x89PNG\r\n\x1a\n0000000000000001")
	stalePNG := []byte("\x89PNG\r\n\x1a\n0000000000000002")
	keptIcon, err := StoreIcon(keptPNG)
	if err != nil {
		t.Fatal(err)
	}
	staleIcon, err := StoreIcon(stalePNG)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	keptPath := IconFile(strings.TrimPrefix(keptIcon, iconPrefix))
	stalePath := IconFile(strings.TrimPrefix(staleIcon, iconPrefix))
	if err := os.Chtimes(keptPath, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(stalePath, old, old); err != nil {
		t.Fatal(err)
	}
	g.Icon = keptIcon
	if err := SaveGroup(g); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keptPath); err != nil {
		t.Fatalf("pruneIcons deleted file icon still referenced by Group.Icon: %v", err)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("pruneIcons did not delete unreferenced stale icon: %v", err)
	}

	// ShareGroup drops local file: icon; ImportGroup rejects forged file: icon
	sharedFile, err := ShareGroup("custom")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sharedFile, "file:") {
		t.Fatalf("ShareGroup leaked local file icon: %s", sharedFile)
	}
	forged := strings.Replace(sharedBuiltin, `"icon":"claude-color"`, `"icon":"file:0123456789abcdef.png"`, 1)
	imp, err := ImportGroup(forged)
	if err != nil {
		t.Fatal(err)
	}
	impG, _, ok := FindGroup(GroupPrefix + imp.ID)
	if !ok || impG.Icon != "" {
		t.Fatalf("ImportGroup kept forged file icon %q (ok=%v)", impG.Icon, ok)
	}

	// Clearing icon works
	g.Icon = ""
	if err := SaveGroup(g); err != nil {
		t.Fatal(err)
	}
	g, _, _ = FindGroup(GroupPrefix + "custom")
	if g.Icon != "" {
		t.Fatalf("cleared icon = %q, want empty", g.Icon)
	}

	// Legacy providers.json without "icon" field loads cleanly
	raw, err := os.ReadFile(Path())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, x := range doc["groups"].([]any) {
		delete(x.(map[string]any), "icon")
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Clean(Path()), out, 0o600); err != nil {
		t.Fatal(err)
	}
	reload, err := StoredGroups()
	if err != nil || len(reload) == 0 {
		t.Fatalf("legacy reload: %v (%d)", err, len(reload))
	}
	for _, rg := range reload {
		if rg.Icon != "" {
			t.Errorf("legacy group %s has unexpected icon %q", rg.ID, rg.Icon)
		}
	}
}
