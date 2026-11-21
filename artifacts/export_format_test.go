package artifacts_test

// export_format_test.go 命令面/工具面共用的导出入口（X2）。
//
// 这一层存在的意义是"两个入口对同一个 format 给出同一个文件名与落点"，所以测试
// 钉住的也是这两件事：格式归一化，以及 ExportSnapshot 的落点 == ExportFileName。

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

func TestParseExportFormat(t *testing.T) {
	ok := []struct {
		raw  string
		want artifacts.ExportFormat
		ext  string
	}{
		{"html", artifacts.ExportFormatHTML, "html"},
		{" HTML ", artifacts.ExportFormatHTML, "html"},
		{"markdown", artifacts.ExportFormatMarkdown, "md"},
		{"Markdown", artifacts.ExportFormatMarkdown, "md"},
		{"zip", artifacts.ExportFormatZip, "zip"},
	}
	for _, tc := range ok {
		got, known := artifacts.ParseExportFormat(tc.raw)
		if !known || got != tc.want {
			t.Fatalf("ParseExportFormat(%q) = %q,%v want %q", tc.raw, got, known, tc.want)
		}
		if ext := got.Ext(); ext != tc.ext {
			t.Fatalf("%q.Ext() = %q, want %q", got, ext, tc.ext)
		}
	}
	for _, raw := range []string{"", "pdf", "png", "handoff"} {
		if _, known := artifacts.ParseExportFormat(raw); known {
			t.Fatalf("ParseExportFormat(%q) should be unknown", raw)
		}
	}
}

func TestExportDirUnderStoreRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".artifacts")
	st, err := artifacts.Open(root)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	want := filepath.Join(root, "exports")
	if got := st.ExportDir(); !filepath.IsAbs(got) || got != want {
		t.Fatalf("ExportDir() = %q, want absolute %q", got, want)
	}
}

func TestExportSnapshotDispatchesByFormat(t *testing.T) {
	art, ver, src := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML, "Demo 页面", htmlFixture())
	dir := t.TempDir()
	for _, tc := range []struct {
		format artifacts.ExportFormat
		ext    string
	}{
		{artifacts.ExportFormatHTML, "html"},
		{artifacts.ExportFormatMarkdown, "md"},
		{artifacts.ExportFormatZip, "zip"},
	} {
		res, err := artifacts.ExportSnapshot(src, art, ver, tc.format, dir)
		if err != nil {
			t.Fatalf("ExportSnapshot(%s): %v", tc.format, err)
		}
		want := filepath.Join(dir, artifacts.ExportFileName(art, ver, tc.ext))
		if res.Path != want {
			t.Fatalf("path = %q, want %q", res.Path, want)
		}
		info, serr := os.Stat(res.Path)
		if serr != nil || info.Size() != res.Bytes {
			t.Fatalf("stat %s: %v (bytes=%d)", res.Path, serr, res.Bytes)
		}
	}
}

func TestExportSnapshotRejectsUnknownFormat(t *testing.T) {
	art, ver, src := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML, "Demo", htmlFixture())
	_, err := artifacts.ExportSnapshot(src, art, ver, artifacts.ExportFormat("pdf"), t.TempDir())
	if !errors.Is(err, artifacts.ErrUnsupported) {
		t.Fatalf("error = %v, want ErrUnsupported", err)
	}
}
