package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events"
)

func testFileWatcher(t *testing.T, dir string) (*fileWatcher, <-chan events.FileChangedContext) {
	t.Helper()
	ch := make(chan events.FileChangedContext, 8)
	fw, err := newFileWatcher(dir, func(fc events.FileChangedContext) {
		select {
		case ch <- fc:
		default:
		}
	}, func(string) {})
	if err != nil {
		t.Skipf("fsnotify unavailable in this environment: %v", err)
	}
	fw.start()
	t.Cleanup(fw.Close)
	return fw, ch
}

func waitFileEvent(t *testing.T, ch <-chan events.FileChangedContext, wantPath string, wantOps ...string) events.FileChangedContext {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case fc := <-ch:
			if filepath.Clean(fc.Path) != filepath.Clean(wantPath) {
				continue
			}
			for _, op := range wantOps {
				if fc.Event == op {
					return fc
				}
			}
			t.Fatalf("event for %s = %q, want one of %v", fc.Path, fc.Event, wantOps)
		case <-deadline:
			t.Fatalf("timed out waiting for FileChanged on %s", wantPath)
		}
	}
}

func TestFileWatcherEmitsChange(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, ".env")
	if err := os.WriteFile(target, []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	fw, ch := testFileWatcher(t, dir)
	fw.Refresh([]string{".env"})
	if err := os.WriteFile(target, []byte("A=2"), 0o600); err != nil {
		t.Fatal(err)
	}
	fc := waitFileEvent(t, ch, target, "change")
	if fc.Event != "change" {
		t.Fatalf("event = %q", fc.Event)
	}
}

func TestFileWatcherNestedMatcher(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "config", ".env")
	if err := os.WriteFile(target, []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	fw, ch := testFileWatcher(t, dir)
	fw.Refresh([]string{"config/.env"})
	if err := os.WriteFile(target, []byte("A=2"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFileEvent(t, ch, target, "change")
}

func TestFileWatcherAtomicReplace(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, ".env")
	if err := os.WriteFile(target, []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	fw, ch := testFileWatcher(t, dir)
	fw.Refresh([]string{".env"})
	tmp := filepath.Join(dir, ".env.tmp")
	if err := os.WriteFile(tmp, []byte("A=2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, target); err != nil {
		t.Fatal(err)
	}
	// 原子替换的事件序列因平台而异（rename 可能只给 Create）：合并后应为 change。
	waitFileEvent(t, ch, target, "change")
}

func TestFileWatcherRejectsOutsideWorkspace(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	fw, ch := testFileWatcher(t, dir)
	fw.Refresh([]string{filepath.Join(outside, "secret")})
	target := filepath.Join(outside, "secret")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case fc := <-ch:
		t.Fatalf("outside-workspace event leaked: %+v", fc)
	case <-time.After(400 * time.Millisecond):
	}
}

func TestFileWatcherCloseStopsEvents(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "watched")
	if err := os.WriteFile(target, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	fw, ch := testFileWatcher(t, dir)
	fw.Refresh([]string{"watched"})
	fw.Close()
	if err := os.WriteFile(target, []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case fc := <-ch:
		t.Fatalf("event after Close: %+v", fc)
	case <-time.After(300 * time.Millisecond):
	}
}
func TestFileWatcherAddAndUnlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "created.txt")
	fw, ch := testFileWatcher(t, dir)
	fw.Refresh([]string{"created.txt"})
	if err := os.WriteFile(target, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFileEvent(t, ch, target, "add")
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	waitFileEvent(t, ch, target, "unlink")
}
