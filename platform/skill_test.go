package platform

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSkillCacheRefreshCachesToDisk(t *testing.T) {
	d := newTestDaemon(t)
	var calls atomic.Int32
	d.respond = func(_ context.Context, m rpcMessage) (any, *rpcError) {
		if m.Method != "skill.get" {
			return map[string]any{"ok": true}, nil
		}
		calls.Add(1)
		return SkillResult{Name: "artifact", Version: "1.0.0", Content: "# Artifact skill\n\n用 Artifact 工具发布。"}, nil
	}

	cl, _ := d.runTestClient(Options{})
	path := filepath.Join(t.TempDir(), "platform", "skill.md")
	cache := NewSkillCache(cl, path)

	sk, err := cache.Get(context.Background())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !strings.Contains(sk.Content, "Artifact skill") {
		t.Fatalf("skill content = %q", sk.Content)
	}
	if calls.Load() != 1 {
		t.Fatalf("skill.get calls = %d, want 1", calls.Load())
	}
	if cache.Content() != sk.Content {
		t.Fatal("memory cache not populated")
	}

	// 第二次 Get 命中内存：不再打平台。
	if _, err := cache.Get(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("skill.get calls = %d, want 1 (cached)", calls.Load())
	}

	// 落盘 0600，重启后（新 cache）能离线读到。
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat skill.md: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("skill.md mode = %o, want 600", perm)
	}
	fresh := NewSkillCache(nil, path) // client 为 nil：只能读盘
	sk2, err := fresh.Get(context.Background())
	if err != nil {
		t.Fatalf("offline Get: %v", err)
	}
	if sk2.Content != sk.Content {
		t.Fatalf("offline content = %q", sk2.Content)
	}

	// Invalidate 只丢内存，Get 先读盘（离线可用，不无谓打平台）。
	cache.Invalidate()
	if _, err := cache.Get(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("skill.get calls = %d, want 1 (disk cache used)", calls.Load())
	}
	// types/changed 走的是 Refresh（强制拉），不是 Get。
	if _, err := cache.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("skill.get calls = %d, want 2 after Refresh", calls.Load())
	}
}

func TestSkillRefreshEmptyContentIsError(t *testing.T) {
	d := newTestDaemon(t)
	d.respond = func(_ context.Context, m rpcMessage) (any, *rpcError) {
		return SkillResult{}, nil
	}
	cl, _ := d.runTestClient(Options{})
	cache := NewSkillCache(cl, "")
	if _, err := cache.Refresh(context.Background()); !IsCode(err, CodeNotFound) {
		t.Fatalf("Refresh empty = %v (%s), want NOT_FOUND", err, CodeOf(err))
	}
}

func TestSkillGetUnsupportedMapsCode(t *testing.T) {
	d := newTestDaemon(t)
	d.respond = func(_ context.Context, m rpcMessage) (any, *rpcError) {
		return nil, &rpcError{Code: rpcMethodNotFound, Message: "method not found"}
	}
	cl, _ := d.runTestClient(Options{})
	cache := NewSkillCache(cl, "")
	_, err := cache.Refresh(context.Background())
	if !IsCode(err, CodeUnsupported) {
		t.Fatalf("Refresh unsupported = %v (%s), want PLATFORM_UNSUPPORTED", err, CodeOf(err))
	}
}
