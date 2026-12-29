package externalagent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinCatalog(t *testing.T) {
	cat := BuiltinCatalog()
	want := []struct {
		id          string
		name        string
		icon        string
		command     string
		args        []string
		description string
	}{
		{
			id: "claude-code", name: "Claude Code", icon: "claude", command: "npx",
			args: []string{"-y", "@agentclientprotocol/claude-agent-acp"},
		},
		{
			id: "codex", name: "Codex", icon: "codex", command: "npx",
			args: []string{"-y", "@zed-industries/codex-acp"},
		},
		{
			id: "antigravity", name: "Antigravity", icon: "antigravity", command: "agy",
			args: []string{"acp", "--process-per-session"},
		},
		{
			id: "opencode", name: "OpenCode", icon: "opencode", command: "opencode",
			args: []string{"acp"},
		},
		{
			id: "gemini", name: "Gemini CLI", icon: "gemini", command: "gemini",
			args: []string{"--acp"},
		},
		{
			id: "dsh", name: "DSH (DeepSeek Harness)", icon: "dsh", command: "dsh",
			args: []string{"acp"},
		},
	}
	if len(cat) != len(want) {
		t.Fatalf("catalog size = %d, want %d", len(cat), len(want))
	}
	for i, w := range want {
		got := cat[i]
		if got.ID != w.id || got.Name != w.name || got.Icon != w.icon || got.Command != w.command || got.Source != "builtin" {
			t.Fatalf("catalog[%d] = %+v, want %s/%s/%s/%s source=builtin", i, got, w.id, w.name, w.icon, w.command)
		}
		if strings.TrimSpace(got.Description) == "" {
			t.Fatalf("catalog[%d] (%s) has empty description", i, got.ID)
		}
		if strings.Join(got.Args, "\x00") != strings.Join(w.args, "\x00") {
			t.Fatalf("catalog[%d] args = %v, want %v", i, got.Args, w.args)
		}
	}
	// Deep copy: mutating returned catalog must not affect the builtin table.
	idBefore := cat[0].ID
	cat[0].Args[0] = "mutated"
	got, ok := LookupBuiltin(idBefore)
	if !ok {
		t.Fatalf("LookupBuiltin(%q) not found", idBefore)
	}
	if got.Args[0] == "mutated" {
		t.Fatal("BuiltinCatalog returned shared args slice")
	}
	if _, ok := LookupBuiltin("no-such-agent"); ok {
		t.Fatal("LookupBuiltin found unknown agent")
	}
}

func TestDetectLookPathAndVersion(t *testing.T) {
	ClearDetectCache()
	defer ClearDetectCache()

	dir := t.TempDir()
	bin := filepath.Join(dir, "fakeagent-cli-test")
	script := "#!/bin/sh\necho 'fakeagent 1.2.3'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	installed, version, err := Detect("fakeagent-cli-test")
	if err != nil {
		t.Fatalf("Detect error: %v", err)
	}
	if !installed {
		t.Fatal("Detect installed = false, want true")
	}
	if version != "fakeagent 1.2.3" {
		t.Fatalf("version = %q, want fakeagent 1.2.3", version)
	}

	// Absolute path works too.
	ClearDetectCache()
	installed, version, err = Detect(bin)
	if err != nil || !installed || version != "fakeagent 1.2.3" {
		t.Fatalf("Detect(abs) = %v %q %v", installed, version, err)
	}

	// Missing command: not installed, no error.
	installed, version, err = Detect("definitely-not-a-real-binary-xyz")
	if err != nil {
		t.Fatalf("Detect(missing) error: %v", err)
	}
	if installed || version != "" {
		t.Fatalf("Detect(missing) = %v %q, want false empty", installed, version)
	}

	// Empty command: not installed, no error.
	if installed, _, err := Detect("   "); err != nil || installed {
		t.Fatalf("Detect(empty) = %v %v", installed, err)
	}
}

func TestDetectSkipsNpxVersionProbe(t *testing.T) {
	ClearDetectCache()
	defer ClearDetectCache()

	dir := t.TempDir()
	marker := filepath.Join(dir, "npx-probed")
	npx := filepath.Join(dir, "npx")
	script := "#!/bin/sh\ntouch '" + marker + "'\necho 'npx 10.0.0'\n"
	if err := os.WriteFile(npx, []byte(script), 0o755); err != nil {
		t.Fatalf("write npx: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	installed, version, err := Detect("npx")
	if err != nil {
		t.Fatalf("Detect(npx) error: %v", err)
	}
	if !installed || version != "" {
		t.Fatalf("Detect(npx) = %v %q, want true with empty version", installed, version)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("Detect ran `npx --version` (would trigger downloads)")
	}
}

// Bare command names not on PATH must still be found in the fallback dirs:
// the DSH desktop app installs its `dsh` launcher into ~/.local/bin, which a
// Finder/Dock-launched bridge does not have on PATH.
func TestDetectFallsBackToSearchDirs(t *testing.T) {
	ClearDetectCache()
	defer ClearDetectCache()

	prev := fallbackSearchDirs
	dir := t.TempDir()
	fallbackSearchDirs = func() []string { return []string{dir} }
	defer func() { fallbackSearchDirs = prev }()

	bin := filepath.Join(dir, "fakeagent-fallback-test")
	script := "#!/bin/sh\necho 'fakeagent 9.9.9'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	// A non-executable file of the same name in another dir must not count.
	nonExecDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonExecDir, "fakeagent-noexec-test"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write non-exec: %v", err)
	}
	t.Setenv("PATH", t.TempDir())

	installed, version, err := Detect("fakeagent-fallback-test")
	if err != nil {
		t.Fatalf("Detect(fallback) error: %v", err)
	}
	if !installed || version != "fakeagent 9.9.9" {
		t.Fatalf("Detect(fallback) = %v %q, want true/9.9.9", installed, version)
	}

	// Hosts spawn through the same resolution (PATH alone would ENOENT).
	if got := ResolveCommand("fakeagent-fallback-test"); got != bin {
		t.Fatalf("ResolveCommand = %q, want %q", got, bin)
	}

	// Only executable files in a fallback dir qualify.
	fallbackSearchDirs = func() []string { return []string{nonExecDir} }
	installed, _, err = Detect("fakeagent-noexec-test")
	if err != nil || installed {
		t.Fatalf("Detect(non-exec) = %v %v, want false nil", installed, err)
	}

	// Explicit paths are never guessed into another directory.
	fallbackSearchDirs = func() []string { return []string{dir} }
	installed, _, err = Detect(filepath.Join(nonExecDir, "fakeagent-fallback-test"))
	if err != nil || installed {
		t.Fatalf("Detect(explicit missing path) = %v %v, want false nil", installed, err)
	}
}
