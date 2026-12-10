package gui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// Saving a pure third-party Gemini custom provider with authHeader "bearer"
// persists it and reports geminiAuth=true, bothAuth=false on /api/providers;
// Google's own Gemini API and Chat-only providers report geminiAuth=false.
// Unsaved /api/provider/detect and /api/provider/list honour the form's
// authHeader when probing a Bearer-only Gemini relay (#9234).
func TestProviderGeminiAuthHeaderSaveAndProbe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	type seenReq struct{ path, goog, auth string }
	var mu sync.Mutex
	var seen []seenReq
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		goog, auth := r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, seenReq{r.URL.Path, goog, auth})
		mu.Unlock()
		if goog != "" || auth != "Bearer sk-gem" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"message":"Bearer token required"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/google/v1beta/models":
			io.WriteString(w, `{"models":[{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent"]}]}`)
		case "/google/v1beta/models/gemini-2.5-pro:generateContent":
			io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	mux := http.NewServeMux()
	providerRoutes(mux, nil)
	post := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return w
	}

	gemBase := up.URL + "/google/v1beta"

	// Unsaved detect with authHeader:"bearer" succeeds on Gemini
	dw := post("/api/provider/detect", `{"base":`+jsonString(gemBase)+`,"key":"sk-gem","model":"gemini-2.5-pro","authHeader":"bearer"}`)
	if dw.Code != 200 {
		t.Fatalf("detect: %d %s", dw.Code, dw.Body)
	}
	var det struct {
		Results []provider.Detection `json:"results"`
	}
	if err := json.Unmarshal(dw.Body.Bytes(), &det); err != nil {
		t.Fatal(err)
	}
	gemOK := false
	for _, r := range det.Results {
		if r.Protocol == provider.Gemini && r.OK {
			gemOK = true
		}
	}
	if !gemOK {
		t.Fatalf("unsaved detect with bearer failed on Gemini: %+v", det.Results)
	}

	// Unsaved list with authHeader:"bearer" fetches Gemini models via Bearer
	lw := post("/api/provider/list", `{"gemini":`+jsonString(gemBase)+`,"key":"sk-gem","authHeader":"bearer"}`)
	if lw.Code != 200 || !strings.Contains(lw.Body.String(), "gemini-2.5-pro") {
		t.Fatalf("unsaved list: %d %s", lw.Code, lw.Body)
	}

	// Save pure third-party Gemini provider with authHeader:"bearer"
	sw := post("/api/provider/save", `{"id":"gem-relay","name":"Gemini Relay","key":"sk-gem","gemini":`+jsonString(gemBase)+`,"baseAPI":"gemini","authHeader":"bearer","icon":"generic","new":true}`)
	if sw.Code != 200 {
		t.Fatalf("save: %d %s", sw.Code, sw.Body)
	}
	saved, err := provider.Find("gem-relay")
	if err != nil || saved.AuthHeader != provider.AuthBearer {
		t.Fatalf("saved provider: %+v %v", saved, err)
	}

	// Also save Google official and Chat-only providers to check /api/providers flags
	if err := provider.Save(provider.Provider{ID: "google", Name: "Google Gemini", Preset: "google", Chat: provider.AIStudioChat, Gemini: provider.AIStudioGemini, Key: "AIza-official"}); err != nil {
		t.Fatal(err)
	}
	if err := provider.Save(provider.Provider{ID: "chat-only", Name: "Chat Only", Chat: "https://chat.example.com/v1", Key: "sk-chat"}); err != nil {
		t.Fatal(err)
	}

	gw := httptest.NewRecorder()
	mux.ServeHTTP(gw, httptest.NewRequest(http.MethodGet, "/api/providers", nil))
	if gw.Code != 200 {
		t.Fatalf("get providers: %d %s", gw.Code, gw.Body)
	}
	type wireProvider struct {
		ID         string `json:"id"`
		AuthHeader string `json:"authHeader"`
		BothAuth   bool   `json:"bothAuth"`
		GeminiAuth bool   `json:"geminiAuth"`
	}
	var list struct {
		Providers []wireProvider `json:"providers"`
	}
	if err := json.Unmarshal(gw.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	byID := map[string]wireProvider{}
	for _, p := range list.Providers {
		byID[p.ID] = p
	}
	if p := byID["gem-relay"]; p.AuthHeader != "bearer" || p.BothAuth || !p.GeminiAuth {
		t.Errorf("gem-relay flags: authHeader=%q bothAuth=%v geminiAuth=%v", p.AuthHeader, p.BothAuth, p.GeminiAuth)
	}
	if p := byID["google"]; p.BothAuth || p.GeminiAuth {
		t.Errorf("google flags: bothAuth=%v geminiAuth=%v", p.BothAuth, p.GeminiAuth)
	}
	if p := byID["chat-only"]; p.BothAuth || p.GeminiAuth {
		t.Errorf("chat-only flags: bothAuth=%v geminiAuth=%v", p.BothAuth, p.GeminiAuth)
	}

	mu.Lock()
	got := append([]seenReq(nil), seen...)
	mu.Unlock()
	for _, r := range got {
		if r.goog != "" {
			t.Errorf("unexpected x-goog-api-key on %s: %+v", r.path, r)
		}
	}
}
