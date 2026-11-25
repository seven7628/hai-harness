package main

// artifact_export_test.go —— 导出命令面（X2，§6.6 / §16）的契约测试。
//
// 覆盖"发布 → 三种格式各导一次"的落点与内容，以及三条错误分支。断言的都是文档里
// 的可观测承诺：
//   - §16.2 约束 1：只基于版本快照（发布后改源码，导出仍是发布时的内容）；
//   - §16.2 约束 2：HTML 剥离 data-src / data-nid / __inspector.js；
//   - §16.2 约束 3：Markdown 有损 → warnings 非空；
//   - §16.2 约束 8：落点 <ws>/.artifacts/exports/，回执给绝对路径；
//   - §16.2 约束 10：ZIP 只含 manifest 的 Files（无截图/封面/注入脚本）。

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// exportFixture 写一个"被预览宿主注入过"的产物目录并发布它。
func exportFixture(t *testing.T, m *manager, buf *syncBuf, ws string) string {
	t.Helper()
	root := artifactTestRoot(t)
	writeArtifactFile(t, root, "landing/index.html", `<!doctype html>
<html><head>
<base href="/preview/">
<link rel="stylesheet" href="style.css">
<script src="/__inspector.js?v=7"></script>
<script src="app.js"></script>
</head>
<body><h1>Landing</h1>
<div data-src="landing/index.html" data-nid="n_ab12cd">
<img src="logo.png" data-nid="n_zz99zz" alt="logo">
</div>
</body></html>`)
	writeArtifactFile(t, root, "landing/style.css", "h1{color:#333}")
	writeArtifactFile(t, root, "landing/app.js", `console.log("ok");`)
	writeArtifactFile(t, root, "landing/logo.png", "PNG-LOGO")
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "landing/index.html",
	}))
	id, _ := pub["artifact_id"].(string)
	if id == "" {
		t.Fatalf("publish 没有返回 artifact_id: %v", pub)
	}
	return id
}

// TestArtifactCmdExportFormats 三种格式的成功路径：文件真的落在 exports/ 下，
// 内容符合各自格式的契约。
func TestArtifactCmdExportFormats(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := t.TempDir()
	id := exportFixture(t, m, buf, ws)
	exportsDir := filepath.Join(root, "exports")
	// 全局库：每个产物版本一个子目录（跨工作区同名标题不互相覆盖）。
	versionDir := filepath.Join(exportsDir, id+"-v1")

	// §16.2 约束 1：导出只读版本快照 —— 发布后改源码，导出内容不变。
	writeArtifactFile(t, root, "landing/index.html", "<h1>CHANGED-AFTER-PUBLISH</h1>")

	t.Run("html", func(t *testing.T) {
		data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_export", map[string]any{
			"workspace": ws, "id": id, "format": "html",
		}))
		path, _ := data["path"].(string)
		if !filepath.IsAbs(path) || filepath.Dir(path) != versionDir {
			t.Fatalf("path = %q, want absolute path under %q", path, versionDir)
		}
		if base := filepath.Base(path); !strings.HasPrefix(base, "landing-") || filepath.Ext(base) != ".html" {
			t.Fatalf("文件名不符 <title>-<versionShort>.html: %q", base)
		}
		if data["format"] != "html" || data["version"] != float64(1) {
			t.Fatalf("回执字段不对: %v", data)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read export: %v", err)
		}
		if data["bytes"] != float64(len(b)) || len(b) == 0 {
			t.Fatalf("bytes = %v, file = %d", data["bytes"], len(b))
		}
		got := string(b)
		if !strings.Contains(got, "Landing") || strings.Contains(got, "CHANGED-AFTER-PUBLISH") {
			t.Fatalf("导出的不是发布时的快照:\n%s", got)
		}
		// 约束 2：注入痕迹一个都不能留；本地资源必须已内联。
		for _, banned := range []string{"data-src", "data-nid", "__inspector", "<base"} {
			if strings.Contains(got, banned) {
				t.Fatalf("导出的 HTML 仍含注入痕迹 %q:\n%s", banned, got)
			}
		}
		for _, want := range []string{"h1{color:#333", `console.log("ok")`, "data:image/png;base64,"} {
			if !strings.Contains(got, want) {
				t.Fatalf("导出的 HTML 缺少内联资源 %q:\n%s", want, got)
			}
		}
	})

	t.Run("markdown", func(t *testing.T) {
		data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_export", map[string]any{
			"workspace": ws, "id": id, "format": "markdown",
		}))
		path, _ := data["path"].(string)
		if filepath.Ext(path) != ".md" || filepath.Dir(path) != versionDir {
			t.Fatalf("markdown 落点不对: %q", path)
		}
		// 约束 3：HTML 入口转 Markdown 是有损的，warnings 必须非空（且是数组，不是 null）。
		warns, ok := data["warnings"].([]any)
		if !ok || len(warns) == 0 {
			t.Fatalf("markdown 导出必须返回 warnings: %#v", data["warnings"])
		}
		if joined := joinAny(warns); !strings.Contains(joined, "有损转换") {
			t.Fatalf("warnings 应说明有损转换: %v", warns)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read export: %v", err)
		}
		if !strings.Contains(string(b), "Landing") {
			t.Fatalf("markdown 少了正文:\n%s", b)
		}
	})

	t.Run("zip", func(t *testing.T) {
		data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_export", map[string]any{
			"workspace": ws, "id": id, "format": "zip",
		}))
		path, _ := data["path"].(string)
		if filepath.Ext(path) != ".zip" || filepath.Dir(path) != versionDir {
			t.Fatalf("zip 落点不对: %q", path)
		}
		zr, err := zip.OpenReader(path)
		if err != nil {
			t.Fatalf("不是合法 zip: %v", err)
		}
		defer zr.Close()
		names := make([]string, 0, len(zr.File))
		for _, f := range zr.File {
			names = append(names, f.Name)
		}
		// 约束 10：只打 manifest 的 Files；目录结构以入口目录为根。
		want := []string{"app.js", "index.html", "logo.png", "style.css"}
		if strings.Join(names, ",") != strings.Join(want, ",") {
			t.Fatalf("zip 条目 = %v, want %v", names, want)
		}
		for _, f := range zr.File {
			if f.Name == "index.html" {
				rc, err := f.Open()
				if err != nil {
					t.Fatal(err)
				}
				b, rerr := io.ReadAll(rc)
				rc.Close()
				if rerr != nil {
					t.Fatal(rerr)
				}
				if !strings.Contains(string(b), `data-nid="n_ab12cd"`) {
					t.Fatalf("zip 的 index.html 应是**快照原样**（不做注入剥离）:\n%s", b)
				}
			}
		}
	})
}

// TestArtifactCmdExportErrors 三条错误分支的 code 必须稳定（前端只按 code 分支）。
func TestArtifactCmdExportErrors(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := t.TempDir()
	id := exportFixture(t, m, buf, ws)

	cases := []struct {
		name    string
		payload map[string]any
		code    string
	}{
		{
			name:    "未知 id",
			payload: map[string]any{"workspace": ws, "id": "art_00000000", "format": "html"},
			code:    "NOT_FOUND",
		},
		{
			name:    "版本已回收",
			payload: map[string]any{"workspace": ws, "id": id, "version": 99, "format": "html"},
			code:    "VERSION_GONE",
		},
		{
			name:    "不支持的格式",
			payload: map[string]any{"workspace": ws, "id": id, "format": "pdf"},
			code:    "UNSUPPORTED",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := artifactCall(t, m, buf, "artifact_cmd_export", tc.payload)
			if resp["ok"] == true {
				t.Fatalf("应失败却成功了: %v", resp)
			}
			if got := artifactCode(resp); got != tc.code {
				t.Fatalf("code = %q, want %q (resp=%v)", got, tc.code, resp)
			}
		})
	}
	// 失败路径不得留下半成品：exports/ 在成功导出前不该有任何文件。
	entries, err := os.ReadDir(filepath.Join(root, "exports"))
	if err == nil && len(entries) != 0 {
		t.Fatalf("失败分支留下了文件: %v", entries)
	}
}

// joinAny 把 []any 的字符串元素拼起来（JSON 解出来的数组元素是 any）。
func joinAny(vals []any) string {
	parts := make([]string, 0, len(vals))
	for _, v := range vals {
		if s, ok := v.(string); ok {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}
