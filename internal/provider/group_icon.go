package provider

import (
	"fmt"
	"strings"

	"github.com/yetone/magpie/internal/lazyre"
)

// ModelFamily pairs a model id prefix with the vendor logo it belongs to.
type ModelFamily struct {
	Prefix, Icon string
}

// modelFamilies pairs a model id prefix with the bundled vendor logo it
// belongs to. Every icon here is named in internal/gui/assets/modelorder.js's
// MAKERS (checked by internal/agent's TestEveryModelMakerIsNamedInTheEditor)
// and exists under internal/gui/assets/icons/.
var modelFamilies = []ModelFamily{
	{"claude", "claude-color"},
	{"gpt", "openai"}, {"o1", "openai"}, {"o3", "openai"}, {"o4", "openai"}, {"codex", "openai"},
	{"gemini", "gemini-color"}, {"gemma", "gemini-color"},
	{"deepseek", "deepseek-color"},
	{"grok", "xai"},
	{"kimi", "kimi"}, {"moonshot", "kimi"},
	{"glm", "zhipu-color"},
	{"qwen", "qwen-color"}, {"qwq", "qwen-color"},
	{"mistral", "mistral-color"}, {"codestral", "mistral-color"}, {"devstral", "mistral-color"}, {"magistral", "mistral-color"},
	{"minimax", "minimax-color"},
	{"mimo", "mimocode"}, {"xiaomi", "mimocode"},
	{"step", "stepfun"},
	{"doubao", "doubao-color"},
	{"hunyuan", "hunyuan-color"},
	{"ernie", "wenxin-color"}, {"wenxin", "wenxin-color"},
	{"longcat", "longcat"},
}

// ModelFamilies returns a copy of the model family prefix table.
func ModelFamilies() []ModelFamily {
	out := make([]ModelFamily, len(modelFamilies))
	copy(out, modelFamilies)
	return out
}

// ModelIcon is the logo of a model's maker, known by its id's (or name's)
// family alone; "" when it isn't one of them.
func ModelIcon(model string) string {
	id := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndexByte(id, '/'); i >= 0 { // "vendor/model" or deeper paths on relays
		id = id[i+1:]
	}
	if id == "" {
		return ""
	}
	for _, f := range modelFamilies {
		if strings.HasPrefix(id, f.Prefix) {
			return f.Icon
		}
	}
	return ""
}

// groupIconName matches a built-in icon's filename stem (assets/icons/*.svg),
// the same alphabet catalog's localLogo accepts.
var groupIconName = lazyre.New("^[a-z0-9][a-z0-9-]{0,47}$")

// CleanGroupIcon validates and normalises a routing group's explicit Icon
// field. Empty clears the icon (automatic resolution / fallback). A value
// starting with "file:" (in any case) must refer to a stored icon filename
// accepted by IconFile (preventing path traversal and forged prefixes). Any
// other value must be a plain built-in icon name ([a-z0-9-], at most 48
// characters).
func CleanGroupIcon(icon string) (string, error) {
	icon = strings.TrimSpace(icon)
	if icon == "" {
		return "", nil
	}
	if len(icon) >= len(iconPrefix) && strings.EqualFold(icon[:len(iconPrefix)], iconPrefix) {
		if !strings.HasPrefix(icon, iconPrefix) || IconFile(icon[len(iconPrefix):]) == "" {
			return "", fmt.Errorf("invalid group icon %q", icon)
		}
		return icon, nil
	}
	if !groupIconName.MatchString(icon) {
		return "", fmt.Errorf("invalid group icon %q", icon)
	}
	return icon, nil
}

// BuiltinGroupIcon returns icon when it is a valid built-in icon name (not
// empty and not a local "file:" upload); "" otherwise. Used when sharing a
// group or exposing its logo to a remote magpie.
func BuiltinGroupIcon(icon string) string {
	ic, err := CleanGroupIcon(icon)
	if err != nil || ic == "" || strings.HasPrefix(ic, iconPrefix) {
		return ""
	}
	return ic
}

// AutoGroupIcon resolves a vendor logo automatically from g's member models
// (recursively expanding nested subgroups with cycle protection and ignoring
// blank/no-model items and unexpanded patterns). It returns the shared vendor
// logo only when at least one member model is present and every member model
// resolves to the same non-empty logo via ModelIcon; otherwise "".
func AutoGroupIcon(g Group, all []Group) string {
	visited := map[string]bool{}
	if id := strings.ToLower(strings.TrimSpace(g.ID)); id != "" {
		visited[id] = true
	}
	var shared string
	count := 0
	var walk func(cur Group, depth int) bool
	walk = func(cur Group, depth int) bool {
		if depth > maxNest {
			return true
		}
		seenRaw := map[string]bool{}
		visit := func(raw string) bool {
			raw = strings.TrimSpace(raw)
			if raw == "" || seenRaw[raw] {
				return true
			}
			seenRaw[raw] = true
			if gid, ok := GroupIDOf(raw); ok {
				key := strings.ToLower(strings.TrimSpace(gid))
				if key == "" || visited[key] {
					return true
				}
				visited[key] = true
				for _, sub := range all {
					if strings.EqualFold(sub.ID, key) {
						return walk(sub, depth+1)
					}
				}
				return true
			}
			if IsPattern(raw) {
				return true
			}
			model := groupMemberModel(raw)
			if model == "" {
				return true
			}
			ic := ModelIcon(model)
			if ic == "" {
				return false
			}
			if shared == "" {
				shared = ic
			} else if shared != ic {
				return false
			}
			count++
			return true
		}
		for _, raw := range cur.Members {
			if !visit(raw) {
				return false
			}
		}
		for _, raw := range cur.Matched {
			if !visit(raw) {
				return false
			}
		}
		return true
	}
	if !walk(g, 0) || count == 0 {
		return ""
	}
	return shared
}

// ResolveGroupIcon returns g's effective icon: its explicit g.Icon when valid
// and non-empty, otherwise AutoGroupIcon(g, all). Empty falls back to stacked
// provider icons (lists/pickers) or the default fan glyph (live routing view).
func ResolveGroupIcon(g Group, all []Group) string {
	if ic, err := CleanGroupIcon(g.Icon); err == nil && ic != "" {
		return ic
	}
	return AutoGroupIcon(g, all)
}

// GroupIcon resolves g's icon for request-path callers (such as gateway
// trace). Explicit icons return in O(1) without reading group state; flat
// groups avoid reading sharedGroups; nested groups load the cached shared
// group list to expand subgroups.
func GroupIcon(g Group) string {
	if ic, err := CleanGroupIcon(g.Icon); err == nil && ic != "" {
		return ic
	}
	nested := false
	for _, raw := range g.Members {
		if IsGroupRef(strings.TrimSpace(raw)) {
			nested = true
			break
		}
	}
	if !nested {
		for _, raw := range g.Matched {
			if IsGroupRef(strings.TrimSpace(raw)) {
				nested = true
				break
			}
		}
	}
	if !nested {
		return AutoGroupIcon(g, nil)
	}
	return AutoGroupIcon(g, sharedGroups())
}

// groupMemberModel strips routing modifiers (magpie/ prefix, #account, :fast,
// :effort) and the leading provider id from a group member entry, returning
// "" when no model name is present (such as "" or "relay/").
func groupMemberModel(raw string) string {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "magpie/")
	s, _ = MemberAccount(s)
	s, _ = MemberFast(s)
	if i := strings.LastIndexByte(s, ':'); i > 0 && memberLevelsSpelled(s[i+1:]) != "" {
		s = s[:i]
		s, _ = MemberFast(s)
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if _, rest, ok := strings.Cut(s, "/"); ok {
		return strings.TrimSpace(rest)
	}
	return s
}
