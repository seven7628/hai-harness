package artifacts

// read_test.go —— 导出读路径 ReadVersionFile 的契约（P2 的宿主完全依赖它）。
//
// 三条要守住的性质：
//   - 只读：读文件不改变索引/版本（连 journal 都不该多一行）；
//   - 键是**manifest 键**：不做入口目录相对的猜测（那是宿主的路由职责）；
//   - 不是 404 语义的三件事分开：文件不在 → ErrFileNotFound，版本不在 → ErrVersionNotFound，
//     blob 丢了 → ErrVersionCorrupt（调用方据此给 404 / 410 / 告警）。

import (
	"errors"
	"os"
	"testing"
)

func TestArtifactReadVersionFile(t *testing.T) {
	s := newStore(t)
	a, v := publish(t, s, "ws_read", "artifacts/land/app.html", map[string]string{
		"artifacts/land/app.html":  "<h1>x</h1>",
		"artifacts/land/app.css":   "h1{}",
		"artifacts/land/sub/a.txt": "deep",
	})

	cases := []struct{ rel, want string }{
		{"artifacts/land/app.html", "<h1>x</h1>"},
		{"artifacts/land/app.css", "h1{}"},
		{"artifacts/land/sub/a.txt", "deep"},
	}
	for _, c := range cases {
		got, err := s.ReadVersionFile(a.ID, v.Version, c.rel)
		if err != nil {
			t.Fatalf("ReadVersionFile(%q): %v", c.rel, err)
		}
		if string(got) != c.want {
			t.Fatalf("ReadVersionFile(%q) = %q, want %q", c.rel, got, c.want)
		}
	}

	// 文件不在：ErrFileNotFound（不是 VERSION_CORRUPT —— 别让宿主把"没有这张图"报成"版本坏了"）。
	if _, err := s.ReadVersionFile(a.ID, v.Version, "artifacts/land/nope.css"); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("缺文件应返回 ErrFileNotFound，实际 %v", err)
	}
	// 入口目录相对的写法**不**被接受（归一化是宿主的活，库只认 manifest 键）。
	if _, err := s.ReadVersionFile(a.ID, v.Version, "app.css"); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("非 manifest 键应返回 ErrFileNotFound，实际 %v", err)
	}
	// 路径穿越：直接被 NormalizeRel 拒掉。
	if _, err := s.ReadVersionFile(a.ID, v.Version, "../etc/passwd"); err == nil {
		t.Fatal("路径穿越应被拒绝")
	}
	// 版本不在。
	if _, err := s.ReadVersionFile(a.ID, 99, "artifacts/land/app.css"); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("缺版本应返回 ErrVersionNotFound，实际 %v", err)
	}

	// blob 丢了 → 版本损坏（不是"文件不存在"）。
	hash := v.Files["artifacts/land/app.css"]
	if err := os.Remove(s.blobPath(hash)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadVersionFile(a.ID, v.Version, "artifacts/land/app.css"); !errors.Is(err, ErrVersionCorrupt) {
		t.Fatalf("blob 丢失应返回 ErrVersionCorrupt，实际 %v", err)
	}
}
