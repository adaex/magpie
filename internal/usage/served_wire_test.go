package usage

import "testing"

// A model listed by an id of the user's own goes out under a provider's
// deployment id (a Volcengine Ark ep-… endpoint), and its reply names the
// model's dated version: the deployment id can never equal it, but magpie's
// own name for the model does. Another model answering still reads as swapped.
func TestSwappedOnWire(t *testing.T) {
	for _, c := range []struct {
		name                string
		sent, model, served string
		want                bool
	}{
		{"endpoint id, dated hyphenated reply", "ep-20260101000000-abcde", "deepseek-v4.1-flash", "deepseek-v4-1-flash-261017", false},
		{"endpoint id, latest-tail reply", "ep-20260101000000-abcde", "doubao-seed-evolving", "doubao-seed-evolving-latest", false},
		{"endpoint id, vendor prefix and context tail", "ep-20260101000000-abcde", "claude-opus-5[1m]", "anthropic/claude-opus-5-20260101", false},
		{"endpoint id, region tail on model", "ep-20260101000000-abcde", "deepseek-v4.1-flash-sg", "deepseek-v4.1-flash", false},
		{"endpoint id, vendor alias reply", "ep-20260101000000-abcde", "deepseek-v4.1-flash", "deepseek-flash", false},
		{"endpoint id, echoed deployment id", "ep-20260101000000-abcde", "deepseek-v4.1-flash", "ep-20260101000000-abcde", false},
		{"endpoint id, another model answered", "ep-20260101000000-abcde", "deepseek-v4.1-flash", "kimi-k3.1-pro-261105", true},
		{"endpoint id, sibling variant answered", "ep-20260101000000-abcde", "deepseek-v4.1-flash", "deepseek-v4.1-pro-261017", true},
		{"unmapped, dated reply", "deepseek-v4.1-flash", "deepseek-v4.1-flash", "deepseek-v4-1-flash-261017", false},
		{"unmapped, another model answered", "deepseek-v4.1-flash", "deepseek-v4.1-flash", "kimi-k3.1-pro", true},
		{"empty model, same model reply", "deepseek-v4.1-flash", "", "deepseek-v4-1-flash-261017", false},
		{"empty model, another model answered", "deepseek-v4.1-flash", "", "kimi-k3.1-pro", true},
		{"empty served", "ep-20260101000000-abcde", "deepseek-v4.1-flash", "", false},
		{"empty sent", "", "deepseek-v4.1-flash", "kimi-k3.1-pro", false},
		{"effort variant, family reply", "gemini-3.8-flash-high", "gemini-3.8-flash", "gemini-3.8-flash", false},
		{"effort variant, another effort reply", "gemini-3.8-flash-high", "gemini-3.8-flash", "gemini-3.8-flash-low", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := SwappedOnWire(c.sent, c.model, c.served); got != c.want {
				t.Errorf("SwappedOnWire(%q, %q, %q) = %v, want %v", c.sent, c.model, c.served, got, c.want)
			}
		})
	}
}
