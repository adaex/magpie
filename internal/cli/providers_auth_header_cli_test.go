package cli

import (
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// auth-header= configures Provider.AuthHeader for third-party Anthropic and
// Gemini relays (#9234), rejects unknown values, and refuses signed-in
// accounts.
func TestProviderAuthHeaderPair(t *testing.T) {
	p := provider.Provider{ID: "gem", Name: "Gemini Relay", Gemini: "https://relay.example.com/google/v1beta", Key: "sk-gem"}
	if err := applyPairs(&p, []string{"auth-header=bearer"}); err != nil || p.AuthHeader != provider.AuthBearer {
		t.Fatalf("bearer: %q %v", p.AuthHeader, err)
	}
	if err := applyPairs(&p, []string{"auth-header=x-goog-api-key"}); err != nil || p.AuthHeader != provider.AuthBoth {
		t.Fatalf("x-goog-api-key: %q %v", p.AuthHeader, err)
	}
	if err := applyPairs(&p, []string{"auth-header=x-api-key"}); err != nil || p.AuthHeader != provider.AuthXAPIKey {
		t.Fatalf("x-api-key: %q %v", p.AuthHeader, err)
	}
	if err := applyPairs(&p, []string{"auth-header=default"}); err != nil || p.AuthHeader != provider.AuthBoth {
		t.Fatalf("default: %q %v", p.AuthHeader, err)
	}
	if err := applyPairs(&p, []string{"auth-header=cookie"}); err == nil || !strings.Contains(err.Error(), "bearer") {
		t.Fatalf("unknown value: %v", err)
	}
	a := provider.Provider{ID: "codex", Name: "Codex", Account: &provider.Account{Agent: "codex"}}
	if err := applyPairs(&a, []string{"auth-header=bearer"}); err == nil || a.AuthHeader != "" {
		t.Fatalf("account took auth-header: %q %v", a.AuthHeader, err)
	}
}
