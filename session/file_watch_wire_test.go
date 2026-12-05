package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/hooks"
)

// TestFileChangedWiredFromSession FileChanged 全链路：hooks 配置 → Dispatcher
// FileWatchNames → Session 的 fsnotify → 外部命令。只测「配置了但没派发」这类
// 静默失效，不重复测去抖（file_watch_test.go）。
func TestFileChangedWiredFromSession(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	marker := filepath.Join(dir, "file-changed.marker")
	cfgBody := map[string]any{"hooks": map[string]any{
		"FileChanged": []any{map[string]any{
			"matcher": ".env",
			"hooks": []any{map[string]any{
				"type":    "command",
				"command": "printf ok > '" + marker + "'",
			}},
		}},
	}}
	raw, _ := json.Marshal(cfgBody)
	settings := filepath.Join(home, ".go-code", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := hooks.Load(hooks.LoadOptions{HomeDir: home, WorkspaceDir: dir})
	if len(warnings) != 0 {
		t.Fatalf("hook config warnings: %v", warnings)
	}
	d := hooks.NewDispatcher(cfg, nil, func(name, msg string) { t.Logf("%s: %s", name, msg) })
	t.Cleanup(d.Close)
	s, err := NewSession("s1", nil, nil,
		WithHookCwd(dir),
		WithHooks(d.ToolHooks(dir, "s1")),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("FileChanged hook never ran (watcher not wired)")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
