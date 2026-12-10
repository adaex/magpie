package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
)

type customGeminiCall struct {
	path, query, key, auth string
	body                   []byte
}

func customGeminiServer(t *testing.T, reply func(n int, r *http.Request, body []byte) (string, string)) (*httptest.Server, func() []customGeminiCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []customGeminiCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		mu.Lock()
		n := len(calls)
		calls = append(calls, customGeminiCall{
			path:  r.URL.Path,
			query: r.URL.RawQuery,
			key:   r.Header.Get("x-goog-api-key"),
			auth:  r.Header.Get("Authorization"),
			body:  b,
		})
		mu.Unlock()
		ct, body := "text/event-stream", aiStudioGrounded
		if reply != nil {
			ct, body = reply(n, r, b)
		}
		w.Header().Set("Content-Type", ct)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []customGeminiCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]customGeminiCall(nil), calls...)
	}
}

// A custom Gemini-compatible provider with Searches: true (#9330) runs
// native googleSearch on its Gemini API for Gemini models when no function
// tools are declared (or tool_choice is none), across /v1/messages,
// /v1/responses, and /v1beta/models/<model>:generateContent /
// :streamGenerateContent, returning grounding results to the client.
func TestCustomGeminiSearchesByGoogleSearch(t *testing.T) {
	check := func(t *testing.T, what string, c customGeminiCall) {
		t.Helper()
		if c.path != "/google/v1beta/models/gemini-2.5-pro:streamGenerateContent" || c.query != "alt=sse" {
			t.Errorf("%s: upstream path=%q query=%q", what, c.path, c.query)
		}
		if c.key != "sk-test" || c.auth != "" {
			t.Errorf("%s: key=%q auth=%q", what, c.key, c.auth)
		}
		if tools := gjson.GetBytes(c.body, "tools").Raw; tools != `[{"googleSearch":{}}]` {
			t.Errorf("%s: tools = %s, want [{\"googleSearch\":{}}]", what, tools)
		}
	}

	setup := func(t *testing.T) (*Server, func() []customGeminiCall) {
		t.Helper()
		fresh(t)
		up, calls := customGeminiServer(t, nil)
		if err := provider.Save(provider.Provider{
			ID:       "relay",
			Name:     "Relay",
			Gemini:   up.URL + "/google/v1beta",
			Key:      "sk-test",
			Models:   []string{"gemini-2.5-pro"},
			Searches: true,
		}); err != nil {
			t.Fatal(err)
		}
		return New(), calls
	}

	t.Run("messages", func(t *testing.T) {
		s, calls := setup(t)
		code, _, raw, _ := request(t, s, "POST", "/v1/messages", "application/json",
			`{"model":"relay/gemini-2.5-pro","max_tokens":1024,"messages":[{"role":"user","content":"Who won Euro 2024?"}],"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":8}]}`)
		body := string(raw)
		if code != 200 || !strings.Contains(body, "Spain won Euro 2024") {
			t.Fatalf("messages: %d %s", code, body)
		}
		if !strings.Contains(body, `"web_search_tool_result"`) || !strings.Contains(body, "aljazeera.com") || !strings.Contains(body, "grounding-api-redirect/uefa") {
			t.Errorf("grounding result missing from Anthropic reply: %s", body)
		}
		got := calls()
		if len(got) != 1 {
			t.Fatalf("upstream calls = %d, want 1", len(got))
		}
		check(t, "messages", got[0])
	})

	t.Run("gemini_stream", func(t *testing.T) {
		s, calls := setup(t)
		code, _, raw, _ := request(t, s, "POST", "/v1beta/models/relay/gemini-2.5-pro:streamGenerateContent?alt=sse", "application/json",
			`{"contents":[{"role":"user","parts":[{"text":"Who won Euro 2024?"}]}],"tools":[{"googleSearch":{}}]}`)
		body := string(raw)
		if code != 200 || !strings.Contains(body, "Spain won Euro 2024") || !strings.Contains(body, "groundingMetadata") {
			t.Fatalf("gemini stream: %d %s", code, body)
		}
		got := calls()
		if len(got) != 1 {
			t.Fatalf("upstream calls = %d, want 1", len(got))
		}
		check(t, "gemini_stream", got[0])
	})

	t.Run("gemini_whole", func(t *testing.T) {
		s, calls := setup(t)
		code, _, raw, _ := request(t, s, "POST", "/v1beta/models/relay/gemini-2.5-pro:generateContent", "application/json",
			`{"contents":[{"role":"user","parts":[{"text":"Who won Euro 2024?"}]}],"tools":[{"googleSearch":{}}]}`)
		body := string(raw)
		if code != 200 || !strings.Contains(body, "Spain won Euro 2024") || !strings.Contains(body, "groundingMetadata") || !strings.Contains(body, "grounding-api-redirect/aljazeera") {
			t.Fatalf("gemini whole: %d %s", code, body)
		}
		got := calls()
		if len(got) != 1 {
			t.Fatalf("upstream calls = %d, want 1", len(got))
		}
		check(t, "gemini_whole", got[0])
	})

	t.Run("responses", func(t *testing.T) {
		s, calls := setup(t)
		code, _, raw, _ := request(t, s, "POST", "/v1/responses", "application/json",
			`{"model":"relay/gemini-2.5-pro","stream":false,"input":"Who won Euro 2024?","tools":[{"type":"web_search"}]}`)
		body := string(raw)
		if code != 200 || !strings.Contains(body, "Spain won Euro 2024") {
			t.Fatalf("responses: %d %s", code, body)
		}
		if !strings.Contains(body, `"type":"web_search_call"`) || !strings.Contains(body, "grounding-api-redirect/uefa") {
			t.Errorf("web_search_call missing from Responses reply: %s", body)
		}
		got := calls()
		if len(got) != 1 {
			t.Fatalf("upstream calls = %d, want 1", len(got))
		}
		check(t, "responses", got[0])
	})

	t.Run("tool_choice_none", func(t *testing.T) {
		s, calls := setup(t)
		code, _, raw, _ := request(t, s, "POST", "/v1/messages", "application/json",
			`{"model":"relay/gemini-2.5-pro","max_tokens":1024,"messages":[{"role":"user","content":"Who won Euro 2024?"}],"tool_choice":{"type":"none"},"tools":[{"name":"Bash","description":"Run a command","input_schema":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}},{"type":"web_search_20250305","name":"web_search","max_uses":8}]}`)
		if code != 200 || !strings.Contains(string(raw), "Spain won Euro 2024") {
			t.Fatalf("tool_choice none: %d %s", code, raw)
		}
		got := calls()
		if len(got) != 1 {
			t.Fatalf("upstream calls = %d, want 1", len(got))
		}
		check(t, "tool_choice_none", got[0])
	})
}

// Boundary cases for custom Gemini provider search (#9330):
//   - Searches: false keeps googleSearch off
//   - function tools with tool_choice != "none" never mix googleSearch with
//     functionDeclarations (and when provider search is on, the provider's own
//     Gemini answers magpie's web_search via a separate googleSearch call)
//   - Chat-only custom provider with Searches: true stays unchanged
//   - image and non-Gemini models, Vertex AI, plugins and signed-in accounts
//     stay unchanged.
func TestCustomGeminiSearchesBoundaries(t *testing.T) {
	t.Run("searches_false_never_sends_googleSearch", func(t *testing.T) {
		fresh(t)
		up, calls := customGeminiServer(t, func(_ int, _ *http.Request, _ []byte) (string, string) {
			return "text/event-stream", sse(
				`data: {"candidates":[{"content":{"parts":[{"text":"No search."}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3,"totalTokenCount":8}}`,
			)
		})
		p := provider.Provider{
			ID:       "relay",
			Name:     "Relay",
			Gemini:   up.URL + "/google/v1beta",
			Key:      "sk-test",
			Models:   []string{"gemini-2.5-pro"},
			Searches: false,
		}
		if err := provider.Save(p); err != nil {
			t.Fatal(err)
		}
		if searchesItself(p, provider.Gemini) || geminiKeySearches(p) {
			t.Fatal("custom Gemini provider with Searches: false reported native search")
		}
		s := New()
		code, _, _, _ := request(t, s, "POST", "/v1/messages", "application/json",
			`{"model":"relay/gemini-2.5-pro","max_tokens":1024,"messages":[{"role":"user","content":"Who won Euro 2024?"}],"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":8}]}`)
		if code != 200 {
			t.Fatalf("messages: %d", code)
		}
		code, _, _, _ = request(t, s, "POST", "/v1beta/models/relay/gemini-2.5-pro:generateContent", "application/json",
			`{"contents":[{"role":"user","parts":[{"text":"Who won Euro 2024?"}]}],"tools":[{"googleSearch":{}}]}`)
		if code != 200 {
			t.Fatalf("gemini whole: %d", code)
		}
		got := calls()
		if len(got) != 2 {
			t.Fatalf("calls = %d, want 2", len(got))
		}
		for i, c := range got {
			if strings.Contains(string(c.body), "googleSearch") {
				t.Errorf("call %d unexpectedly sent googleSearch: %s", i, c.body)
			}
		}
	})

	t.Run("with_function_tools_never_mixes_googleSearch_when_searcher_off", func(t *testing.T) {
		fresh(t)
		st := settings.Load()
		st.Searcher = "off"
		if err := settings.Save(st); err != nil {
			t.Fatal(err)
		}
		up, calls := customGeminiServer(t, func(_ int, _ *http.Request, _ []byte) (string, string) {
			return "text/event-stream", sse(
				`data: {"candidates":[{"content":{"parts":[{"text":"Done."}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3,"totalTokenCount":8}}`,
			)
		})
		if err := provider.Save(provider.Provider{
			ID:       "relay",
			Name:     "Relay",
			Gemini:   up.URL + "/google/v1beta",
			Key:      "sk-test",
			Models:   []string{"gemini-2.5-pro"},
			Searches: true,
		}); err != nil {
			t.Fatal(err)
		}
		code, _, raw, _ := request(t, New(), "POST", "/v1/messages", "application/json",
			`{"model":"relay/gemini-2.5-pro","max_tokens":1024,"messages":[{"role":"user","content":"Check news"}],"tools":[{"name":"Bash","description":"Run a command","input_schema":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}},{"type":"web_search_20250305","name":"web_search","max_uses":8}]}`)
		if code != 200 || !strings.Contains(string(raw), "Done.") {
			t.Fatalf("messages: %d %s", code, raw)
		}
		got := calls()
		if len(got) != 1 {
			t.Fatalf("calls = %d, want 1", len(got))
		}
		body := string(got[0].body)
		if strings.Contains(body, "googleSearch") {
			t.Errorf("mixed googleSearch with functionDeclarations: %s", body)
		}
		if !strings.Contains(body, `"functionDeclarations"`) || !strings.Contains(body, `"Bash"`) {
			t.Errorf("functionDeclarations missing: %s", body)
		}
	})

	t.Run("with_function_tools_uses_separate_own_googleSearch_round", func(t *testing.T) {
		fresh(t)
		up, calls := customGeminiServer(t, func(n int, _ *http.Request, body []byte) (string, string) {
			if strings.Contains(string(body), `"googleSearch"`) {
				return "text/event-stream", aiStudioGrounded
			}
			if n == 0 {
				return "text/event-stream", sse(
					`data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"web_search","args":{"query":"who won euro 2024"}}}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":6,"totalTokenCount":16}}`,
				)
			}
			if !strings.Contains(string(body), "Spain won Euro 2024") {
				t.Errorf("search result missing in follow-up round: %s", body)
			}
			return "text/event-stream", sse(
				`data: {"candidates":[{"content":{"parts":[{"text":"Spain won."}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":3,"totalTokenCount":23}}`,
			)
		})
		if err := provider.Save(provider.Provider{
			ID:       "relay",
			Name:     "Relay",
			Gemini:   up.URL + "/google/v1beta",
			Key:      "sk-test",
			Models:   []string{"gemini-2.5-pro"},
			Searches: true,
		}); err != nil {
			t.Fatal(err)
		}
		code, _, raw, _ := request(t, New(), "POST", "/v1/messages", "application/json",
			`{"model":"relay/gemini-2.5-pro","max_tokens":1024,"messages":[{"role":"user","content":"Who won Euro 2024? Search the web."}],"tools":[{"name":"Bash","description":"Run a command","input_schema":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}},{"type":"web_search_20250305","name":"web_search","max_uses":8}]}`)
		if code != 200 || !strings.Contains(string(raw), "Spain won.") {
			t.Fatalf("messages: %d %s", code, raw)
		}
		got := calls()
		if len(got) != 3 {
			t.Fatalf("calls = %d, want 3 (tool turn + own googleSearch + final turn)", len(got))
		}
		// Turn 1: functionDeclarations only (Bash + magpie's web_search), no googleSearch
		if strings.Contains(string(got[0].body), "googleSearch") || !strings.Contains(string(got[0].body), `"functionDeclarations"`) {
			t.Errorf("round 1 mixed tools: %s", got[0].body)
		}
		// Turn 2: separate own googleSearch request, no functionDeclarations
		if gjson.GetBytes(got[1].body, "tools").Raw != `[{"googleSearch":{}}]` || strings.Contains(string(got[1].body), "functionDeclarations") {
			t.Errorf("own search call = %s", got[1].body)
		}
		// Turn 3: final answer turn, still no googleSearch mixed with functionDeclarations
		if strings.Contains(string(got[2].body), "googleSearch") {
			t.Errorf("round 3 mixed googleSearch: %s", got[2].body)
		}
	})

	t.Run("predicates_for_chat_only_models_vertex_plugin_account", func(t *testing.T) {
		plain := &Request{WebSearch: true, Messages: []Message{{Role: "user", Parts: []Part{{Kind: Text, Text: "news?"}}}}}
		tools := &Request{WebSearch: true, Messages: plain.Messages, Tools: []Tool{{Name: "Bash"}}}
		none := &Request{WebSearch: true, Messages: plain.Messages, Tools: tools.Tools, ToolChoice: "none"}

		// Custom Gemini provider with Searches: true
		relay := provider.Provider{ID: "relay", Gemini: "https://relay.example.com/google/v1beta", Key: "sk-test", Searches: true}
		if !searchesItself(relay, provider.Gemini) || !geminiKeySearches(relay) {
			t.Fatal("custom Gemini provider with Searches: true should search via Gemini")
		}
		if !searchesFor(relay, provider.Gemini, "gemini-2.5-pro", plain) || !searchesFor(relay, provider.Gemini, "gemini-2.5-pro", none) {
			t.Error("custom Gemini provider without function tools should satisfy searchesFor")
		}
		if searchesFor(relay, provider.Gemini, "gemini-2.5-pro", tools) {
			t.Error("custom Gemini provider with function tools must not satisfy searchesFor")
		}
		if searchesFor(relay, provider.Gemini, "gemini-2.5-flash-image", plain) {
			t.Error("image model on custom Gemini provider must not satisfy searchesFor")
		}
		if searchesFor(relay, provider.Gemini, "claude-haiku-4-5", plain) {
			t.Error("non-Gemini model on custom Gemini provider must not satisfy searchesFor")
		}

		// Chat-only custom provider with Searches: true stays unchanged
		chatOnly := provider.Provider{ID: "chatonly", Chat: "https://relay.example.com/v1", Key: "sk-test", Searches: true}
		for _, proto := range []provider.Protocol{provider.Chat, provider.Gemini, provider.Anthropic, provider.Responses} {
			if searchesItself(chatOnly, proto) {
				t.Errorf("chat-only custom provider reported searchesItself on %s", proto)
			}
		}
		if geminiKeySearches(chatOnly) {
			t.Error("chat-only custom provider reported geminiKeySearches")
		}
		if r, manual := namedSearcherRank(chatOnly); r >= 0 || manual {
			t.Errorf("chat-only custom provider namedSearcherRank = (%d, %v), want (-1, false)", r, manual)
		}

		// Vertex AI stays unchanged even with Searches: true
		vertex := provider.Provider{
			ID:       "google-vertex",
			Preset:   provider.VertexPreset,
			Key:      "k",
			Vertex:   &provider.Vertex{Location: "global"},
			Searches: true,
		}
		if searchesItself(vertex, provider.Gemini) || geminiKeySearches(vertex) || searchesFor(vertex, provider.Gemini, "gemini-2.5-pro", plain) {
			t.Error("Vertex AI must not enable Gemini native search via Searches: true")
		}

		// Signed-in Google account and plugin provider stay unchanged on provider.Gemini
		signin := provider.Provider{ID: "gemini", Account: &provider.Account{Agent: "gemini", User: "u@example.com"}, Gemini: "https://relay.example.com/google/v1beta", Searches: true}
		if searchesItself(signin, provider.Gemini) || geminiKeySearches(signin) {
			t.Error("signed-in Google account must not match geminiKeySearches")
		}
		plug := provider.PluginForTest("plug", "plug")
		plug.Gemini = "https://relay.example.com/google/v1beta"
		plug.Searches = true
		if !plug.IsPlugin() || searchesItself(plug, provider.Gemini) || geminiKeySearches(plug) {
			t.Error("plugin provider must not match key+URL Gemini search")
		}
	})
}

// A custom Gemini provider with Searches: true is never auto-picked to search
// for other providers' models, can be named manually in Settings, excludes
// image models when Gemini is its only searching API, and does not hide
// non-Gemini models on a multi-protocol relay that also serves Anthropic or
// Responses.
func TestCustomGeminiSearchesManualSearcherAndMultiProto(t *testing.T) {
	fresh(t)
	up, calls := customGeminiServer(t, nil)
	relay := provider.Provider{
		ID:       "gemrelay",
		Name:     "Gemini Relay",
		Gemini:   up.URL + "/google/v1beta",
		Key:      "sk-test",
		Models:   []string{"gemini-2.5-pro", "gemini-2.5-flash-image"},
		Searches: true,
	}
	multi := provider.Provider{
		ID:        "multirelay",
		Name:      "Multi Relay",
		Anthropic: "https://relay.example.com",
		Gemini:    "https://relay.example.com/google/v1beta",
		Key:       "sk-test",
		Models:    []string{"claude-haiku-4-5", "gemini-2.5-pro"},
		Searches:  true,
	}
	plain := provider.Provider{
		ID:     "plain",
		Name:   "Plain",
		Chat:   "https://plain.example.com/v1",
		Key:    "sk-plain",
		Models: []string{"m1"},
	}
	for _, p := range []provider.Provider{relay, multi, plain} {
		if err := provider.Save(p); err != nil {
			t.Fatal(err)
		}
	}

	if r := searchRank(relay); r >= 0 {
		t.Fatalf("searchRank(gemrelay) = %d, want -1", r)
	}
	if p, _, ok := autoSearcher(); ok {
		t.Fatalf("autoSearcher picked %s, want none", p.ID)
	}
	if r, manual := namedSearcherRank(relay); r != manualRelayRank || !manual {
		t.Fatalf("namedSearcherRank(gemrelay) = (%d, %v), want (%d, true)", r, manual, manualRelayRank)
	}
	if !slices.ContainsFunc(RelaysSaidToSearch(), func(p provider.Provider) bool { return p.ID == "gemrelay" }) {
		t.Error("gemrelay missing from RelaysSaidToSearch()")
	}

	var gemChoice, multiChoice *SearcherChoice
	for _, c := range Searchers() {
		switch c.Provider.ID {
		case "gemrelay":
			cc := c
			gemChoice = &cc
		case "multirelay":
			cc := c
			multiChoice = &cc
		}
	}
	if gemChoice == nil || !gemChoice.ManualOnly || !gemChoice.Own || gemChoice.Small != "gemini-2.5-pro" {
		t.Fatalf("gemrelay SearcherChoice = %+v", gemChoice)
	}
	if len(gemChoice.Models) != 1 || gemChoice.Models[0].ID != "gemini-2.5-pro" {
		t.Errorf("gemrelay models = %+v, want only gemini-2.5-pro", gemChoice.Models)
	}
	if multiChoice == nil || !multiChoice.ManualOnly || multiChoice.Own {
		t.Fatalf("multirelay SearcherChoice = %+v", multiChoice)
	}
	if !searchableModel(multi, "claude-haiku-4-5") || !searchableModel(multi, "gemini-2.5-pro") {
		t.Error("multirelay must keep both Claude and Gemini models searchable")
	}
	if len(multiChoice.Models) != 2 {
		t.Errorf("multirelay models = %+v, want 2 models", multiChoice.Models)
	}

	// Remote magpie list marks Gemini models native and image models magpie.
	if got := webSearchOf(provider.Entry{Provider: &relay, Model: "gemini-2.5-pro"}, true); got != searchNative {
		t.Errorf("webSearchOf(gemini-2.5-pro) = %q, want %q", got, searchNative)
	}
	if got := webSearchOf(provider.Entry{Provider: &relay, Model: "gemini-2.5-flash-image"}, true); got != searchMagpie {
		t.Errorf("webSearchOf(gemini-2.5-flash-image) = %q, want %q", got, searchMagpie)
	}

	// Explicitly named in Settings, gemrelay searches for plain/m1 via googleSearch.
	st := settings.Load()
	st.Searcher = "gemrelay/gemini-2.5-pro"
	if err := settings.Save(st); err != nil {
		t.Fatal(err)
	}
	said, hits, err := New().webSearch(searchingOn(t.Context(), plain), "who won euro 2024")
	if err != nil || !strings.Contains(said, "Spain won Euro 2024") || len(hits) == 0 {
		t.Fatalf("manual search via gemrelay: %q %v %v", said, hits, err)
	}
	got := calls()
	if len(got) != 1 || gjson.GetBytes(got[0].body, "tools").Raw != `[{"googleSearch":{}}]` {
		t.Fatalf("manual search upstream calls = %+v", got)
	}
}
