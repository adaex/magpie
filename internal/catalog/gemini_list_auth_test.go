package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// FetchGemini sends x-goog-api-key by default (and when AuthXAPIKey is set),
// and sends Authorization: Bearer alone when ctx carries WithListAuth with
// AuthBearer (#9234).
func TestFetchGeminiAuthHeader(t *testing.T) {
	type seenReq struct{ goog, auth string }
	var mu sync.Mutex
	var seen []seenReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, seenReq{r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization")})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent"]}]}`))
	}))
	defer srv.Close()

	// default: x-goog-api-key alone
	ms, _, err := FetchGemini(context.Background(), srv.URL+"/google/v1beta", "sk-gem", nil)
	if err != nil || len(ms) != 1 || ms[0].ID != "gemini-2.5-pro" {
		t.Fatalf("default list: %v %v", ms, err)
	}
	// AuthXAPIKey still sends x-goog-api-key alone
	if _, _, err := FetchGemini(WithListAuth(context.Background(), AuthXAPIKey, nil), srv.URL+"/google/v1beta", "sk-gem", nil); err != nil {
		t.Fatalf("x-api-key list: %v", err)
	}
	// AuthBearer sends Authorization: Bearer alone (no x-goog-api-key)
	if _, _, err := FetchGemini(WithListAuth(context.Background(), AuthBearer, nil), srv.URL+"/google/v1beta", "sk-gem", nil); err != nil {
		t.Fatalf("bearer list: %v", err)
	}
	// User's own Authorization header still overrides
	if _, _, err := FetchGemini(WithListAuth(context.Background(), AuthBearer, nil), srv.URL+"/google/v1beta", "sk-gem", map[string]string{"Authorization": "Bearer custom"}); err != nil {
		t.Fatalf("custom header list: %v", err)
	}

	mu.Lock()
	got := append([]seenReq(nil), seen...)
	mu.Unlock()
	want := []seenReq{
		{"sk-gem", ""},
		{"sk-gem", ""},
		{"", "Bearer sk-gem"},
		{"", "Bearer custom"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d requests: %+v", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("req %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}
