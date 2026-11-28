package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/tools"
)

func TestEditFileMatchesCRLF(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "crlf.txt")
	if err := os.WriteFile(p, []byte("line1\r\nline2\r\nline3\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := NewFileTools(root)
	var edit tools.Tool
	for _, tl := range f.Tools() {
		if tl.Name() == "edit_file" {
			edit = tl
		}
	}
	if edit == nil {
		t.Fatal("edit_file 未注册")
	}
	if _, err := edit.Call(context.Background(), "", `{"path":"`+p+`","old_string":"line2","new_string":"LINE2"}`); err != nil {
		t.Fatalf("CRLF 文件上的 LF old_string 应能匹配: %v", err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !strings.Contains(got, "line1\r\nLINE2\r\nline3\r\n") {
		t.Fatalf("替换后换行/内容不对: %q", got)
	}
}

func TestMatchEditStringsKeepsLFFileLF(t *testing.T) {
	old, new, n := matchEditStrings("a\nb\n", "a\nb", "A\nB")
	if n != 1 || old != "a\nb" || new != "A\nB" {
		t.Fatalf("LF 文件匹配结果 = (%q,%q,%d)", old, new, n)
	}
}
