package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// Aloha on Discord: a relay answering 401 "鉴权 header， x-api-key 和
// Authorization 不可以同时存在" to the two key headers magpie sends a
// third-party Anthropic API. The agent's turn goes through: asked again with
// x-api-key alone, the same body, and the provider keeps x-api-key, so the
// next turn is sent one header from the first (Anthropic's own API is
// TestAuthHeaderChoice's, in internal/provider).
func TestOneAuthHeaderRelay(t *testing.T) {
	fresh(t)
	var mu sync.Mutex
	type ask struct{ x, a, model string }
	var asked []ask
	up := &adaptiveVendor{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Model string `json:"model"`
		}
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &b)
		x, a := r.Header.Get("x-api-key"), r.Header.Get("Authorization")
		mu.Lock()
		asked = append(asked, ask{x, a, b.Model})
		mu.Unlock()
		if x != "" && a != "" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"type":"authentication_error","message":"鉴权 header， x-api-key 和 Authorization 不可以同时存在"}}`)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		up.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	if err := provider.Save(provider.Provider{ID: "relay", Name: "Relay", Key: "k", Anthropic: srv.URL, Models: []string{"claude-sonnet-4-5"}}); err != nil {
		t.Fatal(err)
	}
	code, body := post(t, "/v1/messages", `{"model":"relay/claude-sonnet-4-5","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`)
	if code != 200 {
		t.Fatalf("status %d: %s", code, body)
	}
	mu.Lock()
	got := append([]ask(nil), asked...)
	mu.Unlock()
	if len(got) != 2 || got[0].a == "" || got[1] != (ask{"k", "", "claude-sonnet-4-5"}) {
		t.Fatalf("asked %+v", got)
	}
	if p, _ := provider.Find("relay"); p.AuthHeader != provider.AuthXAPIKey {
		t.Fatalf("kept %q", p.AuthHeader)
	}
	// the next turn, from Chat Completions too, goes with one header first
	code, body = post(t, "/v1/chat/completions", `{"model":"relay/claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`)
	if code != 200 {
		t.Fatalf("status %d: %s", code, body)
	}
	mu.Lock()
	got = append([]ask(nil), asked[2:]...)
	mu.Unlock()
	if len(got) != 1 || got[0].x != "k" || got[0].a != "" {
		t.Errorf("next turn asked %+v", got)
	}
}

// A third-party Gemini custom provider configured with AuthBearer forwards
// /v1/messages (and /v1/chat/completions) to Gemini generateContent using
// Authorization: Bearer <key> with no x-goog-api-key, rotating each key with
// its own Bearer token (#9234); one left at the default still sends
// x-goog-api-key alone.
func TestCustomGeminiBearerThroughGateway(t *testing.T) {
	fresh(t)
	type seenReq struct{ uri, goog, auth string }
	var mu sync.Mutex
	var seen []seenReq
	bearerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		goog, auth := r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, seenReq{r.URL.RequestURI(), goog, auth})
		mu.Unlock()
		if goog != "" || (auth != "Bearer sk-gem-1" && auth != "Bearer sk-gem-2") {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"message":"Bearer token required"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sse(
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"ok-bearer"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}`,
		))
	}))
	t.Cleanup(bearerSrv.Close)

	if err := provider.Save(provider.Provider{
		ID:         "gem-bearer",
		Name:       "Gemini Bearer",
		Key:        "sk-gem-1",
		Keys:       []provider.KeyAccount{{Key: "sk-gem-2"}},
		Routing:    provider.Rotate,
		Gemini:     bearerSrv.URL + "/google/v1beta",
		AuthHeader: provider.AuthBearer,
		Models:     []string{"gemini-2.5-pro"},
	}); err != nil {
		t.Fatal(err)
	}

	for i := range 2 {
		code, body := post(t, "/v1/messages", `{"model":"gem-bearer/gemini-2.5-pro","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)
		if code != 200 || !bytes.Contains([]byte(body), []byte("ok-bearer")) {
			t.Fatalf("turn %d: status %d: %s", i, code, body)
		}
	}

	mu.Lock()
	got := append([]seenReq(nil), seen...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("expected 2 upstream requests, got %+v", got)
	}
	wantAuths := map[string]bool{"Bearer sk-gem-1": false, "Bearer sk-gem-2": false}
	for _, r := range got {
		if r.uri != "/google/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse" {
			t.Errorf("unexpected uri %q", r.uri)
		}
		if r.goog != "" {
			t.Errorf("unexpected x-goog-api-key %q on bearer relay", r.goog)
		}
		if _, ok := wantAuths[r.auth]; !ok {
			t.Errorf("unexpected Authorization %q", r.auth)
		}
		wantAuths[r.auth] = true
	}
	for k, ok := range wantAuths {
		if !ok {
			t.Errorf("key %q was not rotated", k)
		}
	}

	// Default (AuthHeader == "") still sends x-goog-api-key alone
	var defMu sync.Mutex
	var defGot []seenReq
	defaultSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		defMu.Lock()
		defGot = append(defGot, seenReq{r.URL.RequestURI(), r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization")})
		defMu.Unlock()
		if r.Header.Get("x-goog-api-key") != "AIza-def" || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sse(
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"ok-default"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}}`,
		))
	}))
	t.Cleanup(defaultSrv.Close)

	if err := provider.Save(provider.Provider{
		ID:     "gem-default",
		Name:   "Gemini Default",
		Key:    "AIza-def",
		Gemini: defaultSrv.URL + "/google/v1beta",
		Models: []string{"gemini-2.5-pro"},
	}); err != nil {
		t.Fatal(err)
	}
	code, body := post(t, "/v1/messages", `{"model":"gem-default/gemini-2.5-pro","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)
	if code != 200 || !bytes.Contains([]byte(body), []byte("ok-default")) {
		t.Fatalf("default status %d: %s", code, body)
	}
	defMu.Lock()
	dg := append([]seenReq(nil), defGot...)
	defMu.Unlock()
	if len(dg) != 1 || dg[0].goog != "AIza-def" || dg[0].auth != "" {
		t.Errorf("default signed %+v", dg)
	}
}
