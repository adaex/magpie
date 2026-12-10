package gui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

func TestGroupIconAPI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	if err := provider.Save(provider.Provider{
		ID: "relay-a", Name: "Relay A", Icon: "openai", Key: "ka",
		Chat: "http://127.0.0.1:1/v1", Models: []string{"gemini-2.5-pro", "doubao-1-5-pro"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := provider.Save(provider.Provider{
		ID: "relay-b", Name: "Relay B", Icon: "deepseek-color", Key: "kb",
		Chat: "http://127.0.0.1:1/v1", Models: []string{"gemini-2.5-flash", "claude-sonnet-4-5"},
	}); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	providerRoutes(mux, nil)

	callGroups := func(method, path, body string) (int, groupsJSON, string) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		var out groupsJSON
		if w.Code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("%s %s: decode: %v (%s)", method, path, err, w.Body.String())
			}
		}
		return w.Code, out, w.Body.String()
	}
	findGroup := func(out groupsJSON, id string) groupJSON {
		t.Helper()
		for _, g := range out.Groups {
			if g.ID == id {
				return g
			}
		}
		t.Fatalf("group %q not found in %+v", id, out.Groups)
		return groupJSON{}
	}

	// 1. Auto-matched Gemini pool & Doubao pool, plus mixed pool
	if code, _, raw := callGroups("POST", "/api/groups/save", `{"id":"gemini-pool","name":"Gemini Pool","members":["relay-a/gemini-2.5-pro","relay-b/gemini-2.5-flash"]}`); code != 200 {
		t.Fatalf("save gemini-pool: %d %s", code, raw)
	}
	if code, _, raw := callGroups("POST", "/api/groups/save", `{"id":"doubao-pool","name":"Doubao Pool","members":["relay-a/doubao-1-5-pro"]}`); code != 200 {
		t.Fatalf("save doubao-pool: %d %s", code, raw)
	}
	if code, _, raw := callGroups("POST", "/api/groups/save", `{"id":"mixed-pool","name":"Mixed Pool","members":["relay-a/gemini-2.5-pro","relay-b/claude-sonnet-4-5"]}`); code != 200 {
		t.Fatalf("save mixed-pool: %d %s", code, raw)
	}
	if code, _, raw := callGroups("POST", "/api/groups/save", `{"id":"parent-pool","name":"Parent Pool","members":["group/gemini-pool","relay-a/gemini-2.5-pro"]}`); code != 200 {
		t.Fatalf("save parent-pool: %d %s", code, raw)
	}

	_, state, _ := callGroups("GET", "/api/groups", "")
	gp := findGroup(state, "gemini-pool")
	if gp.Icon != "" || gp.AutoIcon != "gemini-color" || gp.ResolvedIcon != "gemini-color" {
		t.Errorf("gemini-pool icons = (%q, auto=%q, resolved=%q), want ('', gemini-color, gemini-color)", gp.Icon, gp.AutoIcon, gp.ResolvedIcon)
	}
	dp := findGroup(state, "doubao-pool")
	if dp.AutoIcon != "doubao-color" || dp.ResolvedIcon != "doubao-color" {
		t.Errorf("doubao-pool icons = (auto=%q, resolved=%q), want doubao-color", dp.AutoIcon, dp.ResolvedIcon)
	}
	mp := findGroup(state, "mixed-pool")
	if mp.Icon != "" || mp.AutoIcon != "" || mp.ResolvedIcon != "" {
		t.Errorf("mixed-pool icons = (%q, auto=%q, resolved=%q), want all empty", mp.Icon, mp.AutoIcon, mp.ResolvedIcon)
	}
	pp := findGroup(state, "parent-pool")
	if pp.ResolvedIcon != "gemini-color" || len(pp.Info) < 1 || pp.Info[0].Icon != "gemini-color" {
		t.Errorf("parent-pool resolved=%q memberInfo=%+v", pp.ResolvedIcon, pp.Info)
	}

	// 2. Explicit built-in icon override via /api/groups/save
	if code, state, raw := callGroups("POST", "/api/groups/save", `{"id":"gemini-pool","from":"gemini-pool","name":"Gemini Pool","icon":"claude-color","members":["relay-a/gemini-2.5-pro","relay-b/gemini-2.5-flash"]}`); code != 200 {
		t.Fatalf("save override: %d %s", code, raw)
	} else {
		gp = findGroup(state, "gemini-pool")
		if gp.Icon != "claude-color" || gp.AutoIcon != "gemini-color" || gp.ResolvedIcon != "claude-color" {
			t.Errorf("override icons = (%q, auto=%q, resolved=%q)", gp.Icon, gp.AutoIcon, gp.ResolvedIcon)
		}
	}

	// 3. Omitting "icon" on save preserves the existing icon (backward compatibility)
	if code, state, raw := callGroups("POST", "/api/groups/save", `{"id":"gemini-pool","from":"gemini-pool","name":"Gemini Pool","note":"kept","members":["relay-a/gemini-2.5-pro","relay-b/gemini-2.5-flash"]}`); code != 200 {
		t.Fatalf("save omitting icon: %d %s", code, raw)
	} else {
		gp = findGroup(state, "gemini-pool")
		if gp.Icon != "claude-color" || gp.ResolvedIcon != "claude-color" {
			t.Errorf("omitting icon overwrote it: (%q, resolved=%q)", gp.Icon, gp.ResolvedIcon)
		}
	}

	// 4. Explicit empty "icon":"" clears custom icon and falls back to AutoIcon
	if code, state, raw := callGroups("POST", "/api/groups/save", `{"id":"gemini-pool","from":"gemini-pool","name":"Gemini Pool","icon":"","members":["relay-a/gemini-2.5-pro","relay-b/gemini-2.5-flash"]}`); code != 200 {
		t.Fatalf("clear icon: %d %s", code, raw)
	} else {
		gp = findGroup(state, "gemini-pool")
		if gp.Icon != "" || gp.AutoIcon != "gemini-color" || gp.ResolvedIcon != "gemini-color" {
			t.Errorf("cleared icon = (%q, auto=%q, resolved=%q)", gp.Icon, gp.AutoIcon, gp.ResolvedIcon)
		}
	}

	// 5. Invalid/traversal icon rejected with 400
	if code, _, _ := callGroups("POST", "/api/groups/save", `{"id":"gemini-pool","from":"gemini-pool","name":"Gemini Pool","icon":"file:../evil.png","members":["relay-a/gemini-2.5-pro"]}`); code == 200 {
		t.Fatalf("expected error saving traversal icon, got 200")
	}

	// 6. Upload custom picture via POST /api/icons and assign to group
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	pngBytes := pngBuf.Bytes()
	upW := httptest.NewRecorder()
	upReq := httptest.NewRequest("POST", "/api/icons", strings.NewReader(`{"data":"`+base64.StdEncoding.EncodeToString(pngBytes)+`"}`))
	upReq.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(upW, upReq)
	if upW.Code != 200 {
		t.Fatalf("upload icon: %d %s", upW.Code, upW.Body.String())
	}
	var up struct {
		Icon string `json:"icon"`
	}
	if err := json.Unmarshal(upW.Body.Bytes(), &up); err != nil || !strings.HasPrefix(up.Icon, "file:") {
		t.Fatalf("upload response: %v %s", err, upW.Body.String())
	}
	if code, state, raw := callGroups("POST", "/api/groups/save", `{"id":"mixed-pool","from":"mixed-pool","name":"Mixed Pool","icon":"`+up.Icon+`","members":["relay-a/gemini-2.5-pro","relay-b/claude-sonnet-4-5"]}`); code != 200 {
		t.Fatalf("save uploaded icon: %d %s", code, raw)
	} else {
		mp = findGroup(state, "mixed-pool")
		if mp.Icon != up.Icon || mp.ResolvedIcon != up.Icon {
			t.Errorf("uploaded icon not stored: %+v", mp)
		}
	}
	getW := httptest.NewRecorder()
	mux.ServeHTTP(getW, httptest.NewRequest("GET", "/api/icons/"+strings.TrimPrefix(up.Icon, "file:"), nil))
	if getW.Code != 200 || !bytes.Equal(getW.Body.Bytes(), pngBytes) {
		t.Fatalf("GET /api/icons: %d len=%d", getW.Code, getW.Body.Len())
	}
}
