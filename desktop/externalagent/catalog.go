// Package externalagent drives external coding agents (ACP v1) as host-side
// sub-agents. It depends only on the standard library so it can be imported by
// the desktop host without pulling in product packages.
package externalagent

// CatalogEntry is one built-in external agent description. The catalog is only
// a set of defaults: users can override command/args/env/enabled per entry via
// settings, and add custom agents.
type CatalogEntry struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Icon        string   `json:"icon"`
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	Source      string   `json:"source"`
}

// builtinCatalog is ordered for display (settings page / picker).
var builtinCatalog = []CatalogEntry{
	{
		ID:          "claude-code",
		Source:      "builtin",
		Name:        "Claude Code",
		Description: "Claude Code via the ACP adapter (claude-agent-acp, run through npx).",
		Icon:        "claude",
		Command:     "npx",
		Args:        []string{"-y", "@agentclientprotocol/claude-agent-acp"},
	},
	{
		ID:          "codex",
		Source:      "builtin",
		Name:        "Codex",
		Description: "Codex via the ACP adapter (codex-acp, run through npx).",
		Icon:        "codex",
		Command:     "npx",
		Args:        []string{"-y", "@zed-industries/codex-acp"},
	},
	{
		ID:          "antigravity",
		Source:      "builtin",
		Name:        "Antigravity",
		Description: "Antigravity CLI (agy) with native ACP support.",
		Icon:        "antigravity",
		Command:     "agy",
		Args:        []string{"acp", "--process-per-session"},
	},
	{
		ID:          "opencode",
		Source:      "builtin",
		Name:        "OpenCode",
		Description: "OpenCode with native ACP support.",
		Icon:        "opencode",
		Command:     "opencode",
		Args:        []string{"acp"},
	},
	{
		ID:          "gemini",
		Source:      "builtin",
		Name:        "Gemini CLI",
		Description: "Gemini CLI with native ACP support.",
		Icon:        "gemini",
		Command:     "gemini",
		Args:        []string{"--acp"},
	},
	{
		ID:          "dsh",
		Source:      "builtin",
		Name:        "DSH (DeepSeek Harness)",
		Description: "DeepSeek Harness (dsh) with its ACP profile.",
		Icon:        "dsh",
		Command:     "dsh",
		Args:        []string{"acp"},
	},
}

// BuiltinCatalog returns a deep copy of the built-in catalog.
func BuiltinCatalog() []CatalogEntry {
	out := make([]CatalogEntry, len(builtinCatalog))
	for i, e := range builtinCatalog {
		out[i] = cloneCatalogEntry(e)
	}
	return out
}

// LookupBuiltin returns the built-in entry for id (deep copy).
func LookupBuiltin(id string) (CatalogEntry, bool) {
	for _, e := range builtinCatalog {
		if e.ID == id {
			return cloneCatalogEntry(e), true
		}
	}
	return CatalogEntry{}, false
}

func cloneCatalogEntry(e CatalogEntry) CatalogEntry {
	if e.Args != nil {
		args := make([]string, len(e.Args))
		copy(args, e.Args)
		e.Args = args
	}
	return e
}
