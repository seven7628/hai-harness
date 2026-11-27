package platform

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newTestRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "platform", "artifact_sessions.json")
	return NewRegistry(path), path
}

func TestRegistryPutAndIndexes(t *testing.T) {
	reg, path := newTestRegistry(t)
	it := reg.NewItem(ArtifactKeyOf("art_abc"), "s_1", ArtifactRecord{
		ID: "art_abc", Title: "Q4 路演", Type: "slides", Root: "/home/art/q4", Project: "/work/acme",
	})
	it.OriginSessionID = "s_origin"
	if err := reg.Put(it); err != nil {
		t.Fatalf("Put: %v", err)
	}

	// 文件是 0600（产物标题/路径不该给同机其它用户）。
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat registry: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("registry mode = %o, want 600", perm)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read registry: %v", err)
	}
	if !strings.Contains(string(data), `"version": 1`) {
		t.Fatalf("registry has no version: %s", data)
	}
	// 原子写不能留下临时文件。
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".atomic-") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}

	// 双向索引。
	got, ok := reg.ByKey(ArtifactKeyOf("art_abc"))
	if !ok || got.SessionID != "s_1" || got.OriginSessionID != "s_origin" {
		t.Fatalf("ByKey = %+v ok=%v", got, ok)
	}
	if byS, ok := reg.BySession("s_1"); !ok || byS.ArtifactID != "art_abc" {
		t.Fatalf("BySession = %+v ok=%v", byS, ok)
	}
	if byA, ok := reg.ByArtifact("art_abc"); !ok || byA.SessionID != "s_1" {
		t.Fatalf("ByArtifact = %+v ok=%v", byA, ok)
	}
	if all := reg.All(); len(all) != 1 || all[0].Key != it.Key {
		t.Fatalf("All = %+v", all)
	}

	// 重载：索引必须从文件重建。
	reg2 := NewRegistry(path)
	if err := reg2.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, ok := reg2.BySession("s_1"); !ok || got.Title != "Q4 路演" || got.Type != "slides" {
		t.Fatalf("reloaded BySession = %+v ok=%v", got, ok)
	}
	if reg2.Issue() != "" {
		t.Fatalf("healthy registry reported issue: %s", reg2.Issue())
	}
}

func TestRegistryCorruptFileIsBackedUp(t *testing.T) {
	reg, path := newTestRegistry(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	garbage := []byte("{not json at all")
	if err := os.WriteFile(path, garbage, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reg.Load(); err != nil {
		t.Fatalf("Load on corrupt file returned %v, want nil (rebuild from empty)", err)
	}
	if reg.Issue() == "" {
		t.Fatal("corrupt file was swallowed silently")
	}
	backup := reg.LastBackup()
	if backup == "" {
		t.Fatal("no backup path recorded")
	}
	if !strings.Contains(backup, ".bad.") {
		t.Fatalf("backup path = %q, want .bad.<ts>", backup)
	}
	if data, err := os.ReadFile(backup); err != nil || string(data) != string(garbage) {
		t.Fatalf("backup content = %q err=%v", data, err)
	}
	if len(reg.All()) != 0 {
		t.Fatal("corrupt registry must start empty")
	}
	// 还能继续写。
	it := reg.NewItem(ArtifactKeyOf("art_new"), "s_new", ArtifactRecord{ID: "art_new"})
	if err := reg.Put(it); err != nil {
		t.Fatalf("Put after recovery: %v", err)
	}
	if _, ok := reg.BySession("s_new"); !ok {
		t.Fatal("registry unusable after recovery")
	}
}

func TestRegistryVersionMismatchIsBackedUp(t *testing.T) {
	reg, path := newTestRegistry(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"version":99,"items":{"open-artifact://artifact/art_x":{"artifactId":"art_x","key":"open-artifact://artifact/art_x","sessionId":"s1"}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if reg.Issue() == "" || reg.LastBackup() == "" {
		t.Fatalf("version mismatch not reported: issue=%q backup=%q", reg.Issue(), reg.LastBackup())
	}
	if len(reg.All()) != 0 {
		t.Fatal("unknown version must not be partially adopted")
	}
}

func TestRegistryClearSessionKeepsArtifact(t *testing.T) {
	reg, path := newTestRegistry(t)
	key := ArtifactKeyOf("art_abc")
	if err := reg.Put(reg.NewItem(key, "s_1", ArtifactRecord{ID: "art_abc", Title: "T"})); err != nil {
		t.Fatal(err)
	}
	if err := reg.ClearSession("s_1"); err != nil {
		t.Fatalf("ClearSession: %v", err)
	}
	it, ok := reg.ByKey(key)
	if !ok {
		t.Fatal("item disappeared when its session was deleted")
	}
	if it.SessionID != "" {
		t.Fatalf("sessionId = %q, want empty", it.SessionID)
	}
	if it.ArtifactMissing {
		t.Fatal("deleting a session must not mark the artifact missing")
	}
	if _, ok := reg.BySession("s_1"); ok {
		t.Fatal("stale session index survived ClearSession")
	}
	// 落盘也要同步。
	reg2 := NewRegistry(path)
	if err := reg2.Load(); err != nil {
		t.Fatal(err)
	}
	if got, ok := reg2.ByKey(key); !ok || got.SessionID != "" {
		t.Fatalf("reloaded item = %+v ok=%v", got, ok)
	}
}

func TestRegistryRebindDropsOldSessionIndex(t *testing.T) {
	reg, _ := newTestRegistry(t)
	key := ArtifactKeyOf("art_abc")
	if err := reg.Put(reg.NewItem(key, "s_1", ArtifactRecord{ID: "art_abc"})); err != nil {
		t.Fatal(err)
	}
	it, _ := reg.ByKey(key)
	it.SessionID = "s_2"
	if err := reg.Put(it); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.BySession("s_1"); ok {
		t.Fatal("old session still indexed after rebind")
	}
	if got, ok := reg.BySession("s_2"); !ok || got.Key != key {
		t.Fatalf("new session index = %+v ok=%v", got, ok)
	}
}

func TestRegistryBindAndMarkMissing(t *testing.T) {
	reg, _ := newTestRegistry(t)
	key := ArtifactKeyOf("art_abc")
	got, err := reg.Bind(key, "s_1", ArtifactRecord{ID: "art_abc", Title: "Deck", Root: "/r", Project: "/p"})
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if got.Title != "Deck" || got.Root != "/r" || got.Project != "/p" {
		t.Fatalf("Bind item = %+v", got)
	}
	if err := reg.MarkMissing(key); err != nil {
		t.Fatal(err)
	}
	it, _ := reg.ByKey(key)
	if !it.ArtifactMissing {
		t.Fatal("MarkMissing did not set artifactMissing")
	}
	if it.SessionID != "s_1" {
		t.Fatal("MarkMissing must keep the session binding")
	}
	if err := reg.Delete(key); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.ByKey(key); ok {
		t.Fatal("Delete did not remove the item")
	}
}

func TestRegistrySetKeyMovesBinding(t *testing.T) {
	reg, _ := newTestRegistry(t)
	oldKey := ArtifactKeyOf("art_abc")
	if err := reg.Put(reg.NewItem(oldKey, "s_1", ArtifactRecord{ID: "art_abc"})); err != nil {
		t.Fatal(err)
	}
	// attach 回了平台权威 key（比如带版本后缀）：条目要改键，旧 key 不能留着。
	newKey := "open-artifact://artifact/art_abc@2"
	if err := reg.SetKey("s_1", newKey); err != nil {
		t.Fatalf("SetKey: %v", err)
	}
	if _, ok := reg.ByKey(oldKey); ok {
		t.Fatal("old key still present after SetKey")
	}
	if got, ok := reg.ByKey(newKey); !ok || got.SessionID != "s_1" {
		t.Fatalf("new key = %+v ok=%v", got, ok)
	}
}

func TestRegistryConcurrentPuts(t *testing.T) {
	reg, _ := newTestRegistry(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := "art_" + strings.Repeat("x", i+1)
			_ = reg.Put(reg.NewItem(ArtifactKeyOf(id), "s_"+strings.Repeat("y", i+1), ArtifactRecord{ID: id}))
		}(i)
	}
	wg.Wait()
	if len(reg.All()) != 20 {
		t.Fatalf("items = %d, want 20", len(reg.All()))
	}
}

func TestArtifactIDAndKey(t *testing.T) {
	cases := map[string]string{
		"open-artifact://artifact/art_abc": "art_abc",
		"art_abc":                          "art_abc",
		"http://127.0.0.1:4711/a/art_xyz?oa_view=ticket": "art_xyz",
		"http://127.0.0.1:4711/a/art_xyz#slide-2":        "art_xyz",
		"https://example.com/not-an-artifact":            "",
		"":                                               "",
	}
	for in, want := range cases {
		if got := ArtifactIDOf(in); got != want {
			t.Errorf("ArtifactIDOf(%q) = %q, want %q", in, got, want)
		}
	}
	if got := ArtifactKeyOf("art_abc"); got != "open-artifact://artifact/art_abc" {
		t.Fatalf("ArtifactKeyOf = %q", got)
	}
	if got := ArtifactKeyOf(""); got != "" {
		t.Fatalf("ArtifactKeyOf(empty) = %q", got)
	}
	if got := ArtifactKeyOf(ArtifactKeyOf("art_abc")); got != ArtifactKeyOf("art_abc") {
		t.Fatalf("ArtifactKeyOf is not idempotent: %q", got)
	}
}

func TestReadArtifactRecord(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := ArtifactRecord{
		ID: "art_abc", Title: "T", Type: "slides", Root: "/r", Project: "/p",
		Owner: &ArtifactOwner{Session: "s_owner", Harness: "hai-harness"},
	}
	b, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(home, "artifacts", "art_abc.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadArtifactRecord(home, "art_abc")
	if err != nil {
		t.Fatalf("ReadArtifactRecord: %v", err)
	}
	if got.Root != "/r" || got.Owner == nil || got.Owner.Session != "s_owner" {
		t.Fatalf("record = %+v", got)
	}
	if got.Key != ArtifactKeyOf("art_abc") {
		t.Fatalf("record key = %q, want derived key", got.Key)
	}

	_, err = ReadArtifactRecord(home, "art_missing")
	if !IsCode(err, CodeNotFound) {
		t.Fatalf("missing record = %v (%s), want NOT_FOUND", err, CodeOf(err))
	}
}
