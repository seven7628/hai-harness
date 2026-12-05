package hooks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func writeExecutable(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestHookBinDirResolvesPythonAndNode 用户场景：解释器不在全局 PATH，靠
// binDir 让 `python3 run.py` / `node hook.mjs` 优先解析到自定义 bin。
func TestHookBinDirResolvesPythonAndNode(t *testing.T) {
	dir := t.TempDir()
	bin := t.TempDir()
	pyMarker := filepath.Join(dir, "python.marker")
	nodeMarker := filepath.Join(dir, "node.marker")
	writeExecutable(t, bin, "python3", "#!/bin/sh\nprintf py > "+shQuote(pyMarker)+"\n")
	writeExecutable(t, bin, "node", "#!/bin/sh\nprintf node > "+shQuote(nodeMarker)+"\n")

	cases := []struct {
		name    string
		command string
		marker  string
		want    string
	}{
		{"python", "python3 run.py", pyMarker, "py"},
		{"node", "node hook.mjs", nodeMarker, "node"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := NewDispatcher(&Config{Events: map[Event][]Group{
				EventPreToolUse: {{scope: scopeUser, Hooks: []Handler{{
					Type: "command", Command: c.command, BinDir: bin,
				}}}},
			}}, nil, func(string, string) {})
			t.Cleanup(d.Close)
			d.ToolHooks(dir, "s1").PreToolUse(context.Background(), events.PreToolUseContext{
				Call: core.ToolCall{Id: "c1", Name: "bash", Arguments: `{}`}, Arguments: `{}`,
			})
			got, err := os.ReadFile(c.marker)
			if err != nil || string(got) != c.want {
				t.Fatalf("marker = %q, err=%v (binDir did not resolve interpreter)", got, err)
			}
		})
	}
}

// TestHookBinDirPrependsNotReplacesPath BinDir 只前置，全局 PATH 仍可用；
// 子进程看到的 PATH 第一段就是 binDir。
func TestHookBinDirPrependsNotReplacesPath(t *testing.T) {
	dir := t.TempDir()
	bin := t.TempDir()
	out := filepath.Join(dir, "path.txt")
	d := NewDispatcher(&Config{Events: map[Event][]Group{
		EventPreToolUse: {{scope: scopeUser, Hooks: []Handler{{
			Type: "command", Command: "printf '%s' \"$PATH\" > " + shQuote(out), BinDir: bin,
		}}}},
	}}, nil, func(string, string) {})
	t.Cleanup(d.Close)
	d.ToolHooks(dir, "s1").PreToolUse(context.Background(), events.PreToolUseContext{
		Call: core.ToolCall{Id: "c1", Name: "bash", Arguments: `{}`}, Arguments: `{}`,
	})
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(string(raw), string(os.PathListSeparator))
	if len(parts) < 2 || parts[0] != filepath.Clean(bin) {
		t.Fatalf("PATH = %q, want %q first", raw, bin)
	}
}

// TestHookBinDirEmptyUsesGlobalPath 未指定 binDir 时保持旧行为：只用全局 PATH。
func TestHookBinDirEmptyUsesGlobalPath(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "path.txt")
	d := NewDispatcher(&Config{Events: map[Event][]Group{
		EventPreToolUse: {{scope: scopeUser, Hooks: []Handler{{
			Type: "command", Command: "printf '%s' \"$PATH\" > " + shQuote(out),
		}}}},
	}}, nil, func(string, string) {})
	t.Cleanup(d.Close)
	d.ToolHooks(dir, "s1").PreToolUse(context.Background(), events.PreToolUseContext{
		Call: core.ToolCall{Id: "c1", Name: "bash", Arguments: `{}`}, Arguments: `{}`,
	})
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(raw)) != os.Getenv("PATH") {
		t.Fatalf("PATH = %q, want global %q", raw, os.Getenv("PATH"))
	}
}

// TestResolveBinDir 相对路径按项目根解析，~ 扩成 home。
func TestResolveBinDir(t *testing.T) {
	dir := t.TempDir()
	if got := resolveBinDir(".venv/bin", dir); got != filepath.Join(dir, ".venv/bin") {
		t.Fatalf("relative = %q", got)
	}
	if got := resolveBinDir("~/tools/bin", dir); !filepath.IsAbs(got) || strings.HasPrefix(got, "~") {
		t.Fatalf("tilde = %q", got)
	}
	if got := resolveBinDir("", dir); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

// TestBinDirConfigRoundTrip 保存/加载不能丢 binDir。
func TestBinDirConfigRoundTrip(t *testing.T) {
	sec := &Section{Events: map[string][]Group{
		"PreToolUse": {{Matcher: "bash", Hooks: []Handler{{
			Type: "command", Command: "python3 run.py", BinDir: "/usr/tmp/bin",
		}}}},
	}}
	out, err := validateSection(sec)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.Events["PreToolUse"][0].Hooks[0].BinDir; got != "/usr/tmp/bin" {
		t.Fatalf("BinDir = %q after save validation", got)
	}
}

// TestBinDirLoadFromSettings 用户 settings.json 里的 binDir 必须加载到运行配置。
func TestBinDirLoadFromSettings(t *testing.T) {
	home := t.TempDir()
	settings := filepath.Join(home, ".go-code", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"hooks":{"events":{"PreToolUse":[{"matcher":"bash","hooks":[{"type":"command","command":"python3 run.py","binDir":"/usr/tmp/bin"}]}]}}}`
	if err := os.WriteFile(settings, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := Load(LoadOptions{HomeDir: home})
	if len(warnings) != 0 {
		t.Fatalf("warnings: %v", warnings)
	}
	h := cfg.Events[EventPreToolUse][0].Hooks[0]
	if h.BinDir != "/usr/tmp/bin" || h.Command != "python3 run.py" {
		t.Fatalf("loaded handler = %+v", h)
	}
}

// TestHookRunsRealPythonAndNodeScripts 真实解释器可用时，验证 Python/Node 脚本
// 能收到 stdin payload（不是只验证 PATH 解析）。解释器缺失则跳过。
func TestHookRunsRealPythonAndNodeScripts(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name    string
		bin     string
		ext     string
		script  string
		command func(script, marker string) string
	}{
		{
			name: "python", bin: "python3", ext: ".py",
			script: "import sys\ndata=sys.stdin.read()\nopen(sys.argv[1],'w').write(data)\n",
			command: func(script, marker string) string {
				return "python3 " + shQuote(script) + " " + shQuote(marker)
			},
		},
		{
			name: "node", bin: "node", ext: ".mjs",
			script: "import fs from 'node:fs';\nconst chunks=[];\nfor await (const c of process.stdin) chunks.push(c);\nfs.writeFileSync(process.argv[2], Buffer.concat(chunks).toString('utf8'));\n",
			command: func(script, marker string) string {
				return "node " + shQuote(script) + " " + shQuote(marker)
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := exec.LookPath(c.bin); err != nil {
				t.Skipf("%s not installed", c.bin)
			}
			script := filepath.Join(dir, c.name+c.ext)
			marker := filepath.Join(dir, c.name+".json")
			if err := os.WriteFile(script, []byte(c.script), 0o644); err != nil {
				t.Fatal(err)
			}
			d := NewDispatcher(&Config{Events: map[Event][]Group{
				EventPreToolUse: {{scope: scopeUser, Hooks: []Handler{{
					Type: "command", Command: c.command(script, marker),
				}}}},
			}}, nil, func(string, string) {})
			t.Cleanup(d.Close)
			d.ToolHooks(dir, "s1").PreToolUse(context.Background(), events.PreToolUseContext{
				Call: core.ToolCall{Id: "c1", Name: "bash", Arguments: `{}`}, Arguments: `{}`,
			})
			raw, err := os.ReadFile(marker)
			if err != nil {
				t.Fatalf("script did not write marker: %v", err)
			}
			if !strings.Contains(string(raw), `"hook_event_name":"PreToolUse"`) {
				t.Fatalf("stdin payload not received: %s", raw)
			}
		})
	}
}
