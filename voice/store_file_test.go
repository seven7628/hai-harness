package voice

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFileStoreAppendLoadAndTornLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws1")
	st, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := st.Append(ctx, "vs_1", PersistedRecord{Type: "voice_session", At: time.Now(), Data: json.RawMessage(`{"id":"vs_1"}`)}); err != nil {
		t.Fatal(err)
	}
	if err := st.Append(ctx, "vs_1", PersistedRecord{Type: "turn", At: time.Now(), Data: json.RawMessage(`{"id":"t1"}`)}); err != nil {
		t.Fatal(err)
	}
	recs, err := st.Load(ctx, "vs_1")
	if err != nil || len(recs) != 2 || recs[1].Type != "turn" {
		t.Fatalf("load = %+v err=%v", recs, err)
	}
	// Append a torn trailing line; Load must return the valid prefix.
	f, err := os.OpenFile(filepath.Join(dir, "vs_1.jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"broken","at":`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	recs, err = st.Load(ctx, "vs_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("torn line must be skipped, got %d records", len(recs))
	}
	info, err := os.Stat(filepath.Join(dir, "vs_1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o, want 600", info.Mode().Perm())
	}
	// Load missing session is empty, not an error.
	recs, err = st.Load(ctx, "missing")
	if err != nil || len(recs) != 0 {
		t.Fatalf("missing load = %+v err=%v", recs, err)
	}
}

func TestFileStoreLoadsLineLargerThan4MiB(t *testing.T) {
	dir := t.TempDir()
	st, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	big := strings.Repeat("x", 5*1024*1024)
	rec := PersistedRecord{Type: "ledger_snapshot", At: time.Now(), Data: json.RawMessage(`{"blob":"` + big + `"}`)}
	if err := st.Append(ctx, "vs_big", rec); err != nil {
		t.Fatal(err)
	}
	recs, err := st.Load(ctx, "vs_big")
	if err != nil || len(recs) != 1 || recs[0].Type != "ledger_snapshot" {
		t.Fatalf("large line load = %d records, err=%v", len(recs), err)
	}
}

func TestFileStoreSanitizesSessionID(t *testing.T) {
	st, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(st.root, st.fileFor("../evil"))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		t.Fatalf("session id escaped root: %s (rel=%s err=%v)", st.fileFor("../evil"), rel, err)
	}
	if !strings.HasSuffix(st.fileFor("vs_1"), "vs_1.jsonl") {
		t.Fatalf("fileFor = %s", st.fileFor("vs_1"))
	}
}
