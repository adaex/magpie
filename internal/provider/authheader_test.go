package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/yetone/magpie/internal/catalog"
)

// What Aloha's service answered on Discord when sent both key headers.
const bothRefusedZH = `{"error":{"type":"authentication_error","message":"鉴权 header， x-api-key 和 Authorization 不可以同时存在"}}`

// oneHeaderOnly is a vendor that turns away a request carrying the key in
// both x-api-key and Authorization with the body it is given, and takes
// either alone; asked records the headers of each request.
func oneHeaderOnly(t *testing.T, refusal string) (*httptest.Server, func() [][2]string) {
	t.Helper()
	var mu sync.Mutex
	var asked [][2]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x, a := r.Header.Get("x-api-key"), r.Header.Get("Authorization")
		mu.Lock()
		asked = append(asked, [2]string{x, a})
		mu.Unlock()
		switch {
		case x != "" && a != "":
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(refusal))
		case x != "k" && a != "Bearer k":
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":{"message":"invalid key"}}`))
		case strings.HasSuffix(r.URL.Path, "/models"):
			w.Write([]byte(`{"data":[{"id":"claude-haiku-4-5"}]}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() [][2]string { mu.Lock(); defer mu.Unlock(); return append([][2]string(nil), asked...) }
}

// A third-party Anthropic API is sent both headers unless the provider says
// one; Anthropic's own and Bedrock's get x-api-key alone, whatever it says.
func TestAuthHeaderChoice(t *testing.T) {
	relay := Provider{ID: "relay", Anthropic: "https://relay.example.com", Key: "k"}
	if h := AuthHeaders(relay, Anthropic); len(h) != 2 || h["x-api-key"] != "k" || h["Authorization"] != "Bearer k" {
		t.Errorf("default: %v", h)
	}
	relay.AuthHeader = AuthXAPIKey
	if h := AuthHeaders(relay, Anthropic); len(h) != 1 || h["x-api-key"] != "k" {
		t.Errorf("x-api-key: %v", h)
	}
	relay.AuthHeader = AuthBearer
	if h := AuthHeaders(relay, Anthropic); len(h) != 1 || h["Authorization"] != "Bearer k" {
		t.Errorf("bearer: %v", h)
	}
	// Chat is Bearer as ever
	relay.Chat = "https://relay.example.com/v1"
	if h := AuthHeaders(relay, Chat); len(h) != 1 || h["Authorization"] != "Bearer k" {
		t.Errorf("chat: %v", h)
	}
	for _, choice := range AuthChoices {
		official := Provider{ID: "anthropic", Preset: "anthropic", Anthropic: "https://api.anthropic.com", Key: "k", AuthHeader: choice}
		if h := AuthHeaders(official, Anthropic); len(h) != 1 || h["x-api-key"] != "k" {
			t.Errorf("official with %q: %v", choice, h)
		}
		if official.BothAuth() {
			t.Errorf("official counted as sending both")
		}
		bedrock, _ := FromPreset("bedrock")
		bedrock.Key, bedrock.AuthHeader = "k", choice
		if h := AuthHeaders(bedrock, Anthropic); len(h) != 1 || h["x-api-key"] != "k" {
			t.Errorf("bedrock with %q: %v", choice, h)
		}
	}
	if !(Provider{Anthropic: "https://relay.example.com", Key: "k", AuthHeader: AuthBearer}).BothAuth() {
		t.Error("a relay with a pick still counts as one that sends both by default")
	}
	if p := normalize(Provider{ID: "x", Anthropic: "https://relay.example.com", AuthHeader: "both-please"}); p.AuthHeader != AuthBoth {
		t.Errorf("unknown pick kept: %q", p.AuthHeader)
	}
}

// The refusal is told by its words, in Chinese and English, and only on a
// 401 naming both headers.
func TestBothAuthRefused(t *testing.T) {
	for _, b := range []string{
		bothRefusedZH,
		`{"error":"x-api-key 和 Authorization 不能同时存在"}`,
		`{"error":{"message":"x-api-key and Authorization cannot both be present"}}`,
		`{"message":"Only one of x-api-key or Authorization header may be provided"}`,
		`{"message":"Headers x-api-key and Authorization are mutually exclusive"}`,
	} {
		if !catalog.BothAuthRefused(401, []byte(b)) {
			t.Errorf("not told: %s", b)
		}
	}
	for _, c := range []struct {
		status int
		body   string
	}{
		{401, `{"error":{"message":"invalid x-api-key"}}`},
		{401, `{"error":{"message":"Authorization failed"}}`},
		{400, bothRefusedZH},
		{403, bothRefusedZH},
	} {
		if catalog.BothAuthRefused(c.status, []byte(c.body)) {
			t.Errorf("told: %d %s", c.status, c.body)
		}
	}
}

// Aloha's case: a test of a relay that refuses both headers together asks
// again with x-api-key alone, passes, and the provider keeps x-api-key;
// its next requests go so from the first.
func TestRetryOneAuthLearns(t *testing.T) {
	azureHome(t)
	srv, asked := oneHeaderOnly(t, bothRefusedZH)
	if err := Save(Provider{ID: "relay", Name: "Relay", Anthropic: srv.URL, Key: "k", Models: []string{"claude-haiku-4-5"}}); err != nil {
		t.Fatal(err)
	}
	p, _ := Find("relay")
	rs := p.TestModels(context.Background(), []string{"claude-haiku-4-5"})
	if len(rs) != 1 || !rs[0].OK {
		t.Fatalf("test: %+v", rs)
	}
	got := asked()
	if len(got) != 2 || got[0] != [2]string{"k", "Bearer k"} || got[1] != [2]string{"k", ""} {
		t.Errorf("asked %v", got)
	}
	q, _ := Find("relay")
	if q.AuthHeader != AuthXAPIKey {
		t.Fatalf("kept %q", q.AuthHeader)
	}
	// the model list goes with it too
	if _, err := q.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := asked()[2:]; len(got) == 0 || got[0] != [2]string{"k", ""} {
		t.Errorf("list asked %v", got)
	}
}

// One taking Bearer alone: x-api-key alone is tried first, then Bearer,
// which is kept. One the user picked is never changed.
func TestRetryOneAuthBearer(t *testing.T) {
	azureHome(t)
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		mu.Unlock()
		x, a := r.Header.Get("x-api-key"), r.Header.Get("Authorization")
		if x != "" && a != "" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":{"message":"x-api-key and Authorization headers cannot both be sent"}}`))
			return
		}
		if a != "Bearer k" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":{"message":"missing bearer"}}`))
			return
		}
		w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"hi"}]}`))
	}))
	defer srv.Close()
	if err := Save(Provider{ID: "relay", Name: "Relay", Anthropic: srv.URL, Key: "k", Models: []string{"claude-haiku-4-5"}}); err != nil {
		t.Fatal(err)
	}
	p, _ := Find("relay")
	if rs := p.TestModels(context.Background(), []string{"claude-haiku-4-5"}); !rs[0].OK {
		t.Fatalf("test: %+v", rs)
	}
	if n != 3 {
		t.Errorf("asked %d times", n)
	}
	if q, _ := Find("relay"); q.AuthHeader != AuthBearer {
		t.Errorf("kept %q", q.AuthHeader)
	}

	// LearnAuthHeader leaves a pick of the user's alone
	q, _ := Find("relay")
	q.AuthHeader = AuthXAPIKey
	if err := Save(*q); err != nil {
		t.Fatal(err)
	}
	LearnAuthHeader("relay", AuthBearer)
	if q, _ := Find("relay"); q.AuthHeader != AuthXAPIKey {
		t.Errorf("user's pick changed to %q", q.AuthHeader)
	}
}

// The model list is the first thing asked of a new provider: refused for
// the two headers, it is asked again with x-api-key alone, and that is kept.
func TestListLearnsOneAuth(t *testing.T) {
	azureHome(t)
	srv, asked := oneHeaderOnly(t, bothRefusedZH)
	if err := Save(Provider{ID: "relay", Name: "Relay", Anthropic: srv.URL, Key: "k"}); err != nil {
		t.Fatal(err)
	}
	p, _ := Find("relay")
	ms, err := p.Fetch(context.Background())
	if err != nil || len(ms) == 0 {
		t.Fatalf("list: %v %v", ms, err)
	}
	if got := asked(); len(got) < 2 || got[0][1] == "" || got[1] != [2]string{"k", ""} {
		t.Errorf("asked %v", got)
	}
	if q, _ := Find("relay"); q.AuthHeader != AuthXAPIKey {
		t.Errorf("kept %q", q.AuthHeader)
	}
}

// Another 401 is handed on as it came, asked once; so is a 401 to a request
// whose Authorization is the user's own header.
func TestRetryOneAuthOnlyOnThatRefusal(t *testing.T) {
	azureHome(t)
	srv, asked := oneHeaderOnly(t, `{"error":{"message":"invalid api key"}}`)
	if err := Save(Provider{ID: "relay", Name: "Relay", Anthropic: srv.URL, Key: "k", Models: []string{"claude-haiku-4-5"}}); err != nil {
		t.Fatal(err)
	}
	p, _ := Find("relay")
	rs := p.TestModels(context.Background(), []string{"claude-haiku-4-5"})
	if rs[0].OK || !strings.Contains(rs[0].Error, "invalid api key") {
		t.Errorf("test: %+v", rs)
	}
	if got := asked(); len(got) != 1 {
		t.Errorf("asked %v", got)
	}
	if q, _ := Find("relay"); q.AuthHeader != AuthBoth {
		t.Errorf("kept %q", q.AuthHeader)
	}

	srv2, asked2 := oneHeaderOnly(t, bothRefusedZH)
	own := Provider{ID: "own", Name: "Own", Anthropic: srv2.URL, Key: "k", Headers: map[string]string{"Authorization": "Bearer theirs"}, Models: []string{"claude-haiku-4-5"}}
	if err := Save(own); err != nil {
		t.Fatal(err)
	}
	q, _ := Find("own")
	q.TestModels(context.Background(), []string{"claude-haiku-4-5"})
	if got := asked2(); len(got) != 1 {
		t.Errorf("own header asked %v", got)
	}
}

// A third-party Gemini API defaults to x-goog-api-key (both "" and x-api-key)
// and switches to Authorization: Bearer when AuthHeader == AuthBearer (#9234).
// Google's own Gemini API (googleapis.com), Vertex AI, Azure, Bedrock,
// OpenCode, Factory's sign-in and signed-in accounts keep their own auth
// regardless of AuthHeader.
func TestGeminiBearerAuthHeadersAndSign(t *testing.T) {
	relay := Provider{ID: "gem", Gemini: "https://relay.example.com/google/v1beta", Key: "sk-gem"}
	if relay.BothAuth() {
		t.Fatalf("pure Gemini relay counted as BothAuth")
	}
	if h := AuthHeaders(relay, Gemini); len(h) != 1 || h["x-goog-api-key"] != "sk-gem" || h["Authorization"] != "" {
		t.Errorf("default: %v", h)
	}
	relay.AuthHeader = AuthXAPIKey
	if h := AuthHeaders(relay, Gemini); len(h) != 1 || h["x-goog-api-key"] != "sk-gem" || h["Authorization"] != "" {
		t.Errorf("x-api-key: %v", h)
	}
	relay.AuthHeader = AuthBearer
	if h := AuthHeaders(relay, Gemini); len(h) != 1 || h["Authorization"] != "Bearer sk-gem" || h["x-goog-api-key"] != "" {
		t.Errorf("bearer: %v", h)
	}
	// Sign sets Authorization: Bearer and no x-goog-api-key on the relay
	req, _ := http.NewRequest(http.MethodPost, "https://relay.example.com/google/v1beta/models/gemini-2.5-pro:generateContent", nil)
	if err := relay.Sign(context.Background(), req, Gemini, nil); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get("Authorization") != "Bearer sk-gem" || req.Header.Get("x-goog-api-key") != "" {
		t.Errorf("relay Sign: auth=%q goog=%q", req.Header.Get("Authorization"), req.Header.Get("x-goog-api-key"))
	}

	// Defense in depth: even on a provider whose Gemini base is a third-party
	// relay with AuthBearer, a Gemini-protocol request targeting Google's own
	// host (e.g. Google Decisions API) never sends an API key as Bearer.
	greq, _ := http.NewRequest(http.MethodPost, AIStudioGemini+"/decisions", nil)
	if err := relay.Sign(context.Background(), greq, Gemini, nil); err != nil {
		t.Fatal(err)
	}
	if greq.Header.Get("x-goog-api-key") != "sk-gem" || greq.Header.Get("Authorization") != "" {
		t.Errorf("google target Sign: goog=%q auth=%q", greq.Header.Get("x-goog-api-key"), greq.Header.Get("Authorization"))
	}

	// Google official Gemini hosts never switch to Bearer
	for _, base := range []string{
		AIStudioGemini,
		"https://generativelanguage.googleapis.com:443/v1beta",
		"generativelanguage.googleapis.com",
		"https://googleapis.com/v1beta",
		"https://custom.googleapis.com/v1beta",
	} {
		official := Provider{ID: "google", Chat: "https://relay.example.com/v1", Gemini: base, Key: "AIza-test", AuthHeader: AuthBearer}
		if h := AuthHeaders(official, Gemini); len(h) != 1 || h["x-goog-api-key"] != "AIza-test" || h["Authorization"] != "" {
			t.Errorf("google host %q: %v", base, h)
		}
	}

	// Non-google lookalike domain IS a third-party relay
	lookalike := Provider{ID: "look", Gemini: "https://mygoogleapis.com/v1beta", Key: "sk-1", AuthHeader: AuthBearer}
	if h := AuthHeaders(lookalike, Gemini); len(h) != 1 || h["Authorization"] != "Bearer sk-1" {
		t.Errorf("mygoogleapis.com: %v", h)
	}

	// Vertex AI, Azure, FactoryGemini, OpenCode, and signed-in accounts keep their own auth
	vertex := Provider{ID: "google-vertex", Preset: VertexPreset, Key: "AQ.express", AuthHeader: AuthBearer}
	if len(AuthHeaders(vertex, Gemini)) != 0 {
		t.Errorf("vertex: headers=%v", AuthHeaders(vertex, Gemini))
	}
	azure := Provider{ID: "az", Chat: "https://my.openai.azure.com/openai/v1", Gemini: "https://my.openai.azure.com/gemini", Key: "k", AuthHeader: AuthBearer}
	if h := AuthHeaders(azure, Gemini); len(h) != 1 || h["api-key"] != "k" {
		t.Errorf("azure: %v", h)
	}
	factory := Provider{ID: "factory", Key: "tok", Account: &Account{}, AuthHeader: AuthBearer}
	if h := AuthHeaders(factory, Gemini); len(h) != 1 || h["Authorization"] != "Bearer tok" {
		t.Errorf("factory: %v", h)
	}
	signedIn := Provider{ID: "acct", Account: &Account{Agent: "gemini"}, Gemini: "https://relay.example.com/v1beta", Key: "k", AuthHeader: AuthBearer}
	if h := AuthHeaders(signedIn, Gemini); len(h) != 1 || h["x-goog-api-key"] != "k" {
		t.Errorf("signed-in account: %v", h)
	}
	opencode := Provider{ID: "opencode-go", Preset: "opencode-go", Gemini: OpenCodeGoGemini, Key: "k", AuthHeader: AuthBearer}
	if h := AuthHeaders(opencode, Gemini); len(h) != 1 || h["x-goog-api-key"] != "k" {
		t.Errorf("opencode: %v", h)
	}
}

func TestGeminiAuthPredicate(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    Provider
		want bool
	}{
		{"third-party relay", Provider{Gemini: "https://relay.example.com/google/v1beta"}, true},
		{"lookalike domain", Provider{Gemini: "https://mygoogleapis.com/v1beta"}, true},
		{"empty gemini", Provider{Chat: "https://relay.example.com/v1"}, false},
		{"google official", Provider{Gemini: AIStudioGemini}, false},
		{"google with port", Provider{Gemini: "https://generativelanguage.googleapis.com:443/v1beta"}, false},
		{"google subdomain", Provider{Gemini: "https://custom.googleapis.com/v1beta"}, false},
		{"vertex", Provider{Preset: VertexPreset, Gemini: "https://relay.example.com/v1beta"}, false},
		{"azure", Provider{Chat: "https://my.openai.azure.com/openai/v1", Gemini: "https://my.openai.azure.com/gemini"}, false},
		{"factory", Provider{ID: "factory", Account: &Account{}}, false},
		{"signed-in account", Provider{Account: &Account{Agent: "gemini"}, Gemini: "https://relay.example.com/v1beta"}, false},
		{"opencode", Provider{Preset: "opencode-go", Gemini: OpenCodeGoGemini}, false},
		{"remote magpie", Provider{Preset: RemoteMagpiePreset, Gemini: "https://office.example.com/v1beta"}, false},
	} {
		if got := tc.p.GeminiAuth(); got != tc.want {
			t.Errorf("%s: GeminiAuth() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A third-party Gemini relay that rejects x-goog-api-key with 401 and requires
// Authorization: Bearer works end-to-end across model listing (List/Fetch),
// endpoint/model probes (Test/TestModels), protocol detection (Detect), and
// multi-key signing (WithKey) (#9234).
func TestGeminiBearerListTestDetect(t *testing.T) {
	azureHome(t)
	type seenReq struct{ path, goog, auth string }
	var mu sync.Mutex
	var seen []seenReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goog, auth := r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, seenReq{r.URL.Path, goog, auth})
		mu.Unlock()
		if goog != "" || (auth != "Bearer sk-gem-1" && auth != "Bearer sk-gem-2") {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":{"message":"Bearer token required"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/google/v1beta/models":
			w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro","displayName":"Gemini 2.5 Pro","supportedGenerationMethods":["generateContent"]}]}`))
		case "/google/v1beta/models/gemini-2.5-pro:generateContent":
			w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	base := srv.URL + "/google/v1beta"
	if err := Save(Provider{
		ID:         "gem-bearer",
		Name:       "Gemini Bearer",
		Gemini:     base,
		Key:        "sk-gem-1",
		Keys:       []KeyAccount{{Key: "sk-gem-2"}},
		AuthHeader: AuthBearer,
		Models:     []string{"gemini-2.5-pro"},
	}); err != nil {
		t.Fatal(err)
	}
	p, err := Find("gem-bearer")
	if err != nil {
		t.Fatal(err)
	}
	// List and Fetch both authenticate with Bearer
	ms, err := p.List(context.Background())
	if err != nil || len(ms) != 1 || ms[0].ID != "gemini-2.5-pro" {
		t.Fatalf("List: %v %v", ms, err)
	}
	if _, err := p.Fetch(context.Background()); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	// Multi-key WithKey preserves AuthHeader and signs with the second key's Bearer
	p2 := p.WithKey(KeyAccount{Key: "sk-gem-2"})
	if h := AuthHeaders(p2, Gemini); len(h) != 1 || h["Authorization"] != "Bearer sk-gem-2" {
		t.Fatalf("WithKey auth: %v", h)
	}
	if ms2, err := p2.List(context.Background()); err != nil || len(ms2) != 1 {
		t.Fatalf("second key List: %v %v", ms2, err)
	}
	// Test and TestModels succeed via Bearer
	if rs := p.Test(context.Background()); len(rs) != 1 || !rs[0].OK || rs[0].Protocol != Gemini {
		t.Fatalf("Test: %+v", rs)
	}
	if rs := p.TestModels(context.Background(), []string{"gemini-2.5-pro"}); len(rs) != 1 || !rs[0].OK {
		t.Fatalf("TestModels: %+v", rs)
	}
	// Detect (with no saved ID, auto-fetching the Gemini model list first) succeeds on Gemini
	unsaved := Provider{Gemini: base, Key: "sk-gem-1", AuthHeader: AuthBearer}
	ds, err := unsaved.Detect(context.Background(), base, "")
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	gemOK := false
	for _, d := range ds {
		if d.Protocol == Gemini && d.OK {
			gemOK = true
		}
	}
	if !gemOK {
		t.Fatalf("Detect did not succeed on Gemini: %+v", ds)
	}

	mu.Lock()
	got := append([]seenReq(nil), seen...)
	mu.Unlock()
	var sawKey2 bool
	for _, r := range got {
		if r.goog != "" {
			t.Errorf("unexpected x-goog-api-key on %s: %+v", r.path, r)
		}
		if r.auth == "Bearer sk-gem-2" {
			sawKey2 = true
		}
	}
	if !sawKey2 {
		t.Errorf("expected second key Bearer request in %+v", got)
	}
}

// A hybrid provider (third-party Anthropic + third-party Gemini) whose
// Anthropic endpoint learns x-api-key via RetryOneAuth still sends
// x-goog-api-key on Gemini.
func TestHybridAnthropicLearnedXAPIKeyKeepsGeminiGoogHeader(t *testing.T) {
	azureHome(t)
	srv, _ := oneHeaderOnly(t, bothRefusedZH)
	if err := Save(Provider{
		ID:        "hybrid",
		Name:      "Hybrid",
		Anthropic: srv.URL,
		Gemini:    "https://relay.example.com/google/v1beta",
		Key:       "k",
		Models:    []string{"claude-haiku-4-5", "gemini-2.5-pro"},
	}); err != nil {
		t.Fatal(err)
	}
	p, _ := Find("hybrid")
	if rs := p.TestModels(context.Background(), []string{"claude-haiku-4-5"}); len(rs) != 1 || !rs[0].OK {
		t.Fatalf("anthropic test: %+v", rs)
	}
	q, _ := Find("hybrid")
	if q.AuthHeader != AuthXAPIKey {
		t.Fatalf("learned %q, want %q", q.AuthHeader, AuthXAPIKey)
	}
	if h := AuthHeaders(*q, Gemini); len(h) != 1 || h["x-goog-api-key"] != "k" || h["Authorization"] != "" {
		t.Fatalf("gemini after learning x-api-key: %v", h)
	}
}
