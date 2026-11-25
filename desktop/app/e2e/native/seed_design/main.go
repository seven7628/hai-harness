// seed_design 给 Electron 原生 e2e 造一个**两块板**的已发布 design 产物
// （D3-A Slice 7：画板切换器 + tokens lint 徽标）。
//
// 为什么不复用 e2e/native/seed：那份种子是"单页 HTML 产物"，而这里要的是
// design 形状（design.json 标注两块板、design-system.json 提供 tokens、
// boards/ 下两块板 + 共用 CSS），并且必须走 **stamping** 发布路径
// （PublishStamped）—— 没有 data-nid 的版本会让 lint 报 L5，画板身份也断掉。
//
// 与真实发布同一条链路：
//  1. 源码先落盘（模型/工具写的就是这些文件，产物区是磁盘契约）；
//  2. 用 artifacts.CollectClosure 收递归闭包（design 的产物根 = boards/ 的父目录），
//     少收一个文件的表现是"打开画板后 CSS 404"；
//  3. PublishStamped 走版本库唯一的写序（stamp → 注册表 → blob → manifest → nidmap）；
//  4. 输出 {id, version, entry, boards}，e2e 拿它当断言的期望值（而不是自己再猜一遍）。
//
// 用法：go run ./desktop/app/e2e/native/seed_design <workspace>
// 输出：一行 JSON 到 stdout（失败走 stderr + 非 0 退出码）。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/seven7628/hai-harness/artifacts"
)

// 产物布局（工作区相对 posix，与 manifest 键同一坐标系）。
const (
	designEntry = "studio/boards/home.html"
	designTitle = "Studio E2E"
)

// 两块板 + 封面页 + 清单 + 设计系统 + 共用 CSS。
//
// home.html 里的 `style="color: #ff0000"` 是**故意**留的 lint 问题：
// L1_COLOR_LITERAL（error，值不是任何 color token）+ L4_INLINE_STYLE（warn）。
// e2e 断言"错误数 >= 1"与"某一行含 color + 文件:行号"就靠它。
// body 上的 data-board 是给 e2e 的页面标记：切板后从**页面自己**读它，
// 证明屏幕上真的是那块板，而不是只看 URL。
var seedFiles = map[string]string{
	"studio/index.html": `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Studio E2E</title>
<link rel="stylesheet" href="boards/assets/app.css">
</head>
<body>
<main id="cover">
<h1>Studio E2E</h1>
<p>Two boards: Home and Pricing.</p>
</main>
</body>
</html>
`,
	"studio/design.json": `{"schema":1,"default_board":"home","boards":[{"id":"home","title":"Home"},{"id":"pricing","title":"Pricing"}]}
`,
	"studio/design-system.json": `{"schema":1,"tokens":{"color":{"bg":"#0d1117","fg":"#e6edf3","accent":"#7aa2f7","danger":"#f85149"},"spacing":{"sm":"8px","md":"16px"},"radius":{"md":"8px"},"font":{"body":"14px/1.6 -apple-system, sans-serif"}}}
`,
	"studio/boards/home.html": `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Home</title>
<link rel="stylesheet" href="assets/app.css">
</head>
<body data-board="home">
<main class="board">
<h1 class="hero">Home board</h1>
<p class="lede">Seeded home board for the Electron-native e2e.</p>
<p class="warn" style="color: #ff0000">This inline colour is a lint issue (L1).</p>
</main>
</body>
</html>
`,
	"studio/boards/pricing.html": `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Pricing</title>
<link rel="stylesheet" href="assets/app.css">
</head>
<body data-board="pricing">
<main class="board">
<h1 class="hero">Pricing board</h1>
<p class="price">$9 / seat</p>
<p class="note">Colours and spacing come from design-system.json tokens.</p>
</main>
</body>
</html>
`,
	"studio/boards/assets/app.css": `body { margin: 0; font-family: var(--font-body); background: var(--color-bg); color: var(--color-fg); }
.board { padding: var(--spacing-md); }
.hero { color: var(--color-accent); }
`,
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: seed_design <workspace>")
		os.Exit(2)
	}
	ws, err := filepath.Abs(os.Args[1])
	if err != nil {
		fail(err)
	}
	wsKey := ws
	if real, err := filepath.EvalSymlinks(ws); err == nil {
		wsKey = real
	}
	// 全局产物库（e2e 的 HOME 是临时的，天然隔离到 $TMP/.go-code/artifacts）。
	root, err := artifacts.DefaultGlobalRoot()
	if err != nil {
		fail(err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		fail(err)
	}
	// ① 源码落盘（顺序不重要：闭包收集读的是磁盘）。
	for rel, body := range seedFiles {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			fail(err)
		}
		if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
			fail(err)
		}
	}
	// ② 递归闭包（design = 产物根下递归；boards/assets/ 与两个 json 必须在同一版里）。
	files, info, err := artifacts.CollectClosure(root, designEntry, artifacts.TypeDesign)
	if err != nil {
		fail(err)
	}
	st, err := artifacts.Open(root)
	if err != nil {
		fail(err)
	}
	defer st.Close()
	// ③ 唯一写序：stamping 在版本号确定之后、任何 blob 之前（PublishStamped 内部）。
	art, ver, err := st.PublishStamped(artifacts.PublishRequest{
		WSKey:      wsKey,
		Scope:      artifacts.ScopeGlobal,
		Entry:      designEntry,
		Type:       artifacts.TypeDesign,
		Title:      designTitle,
		Files:      files,
		DeclaredBy: "e2e",
	}, artifacts.StampPublishOptions{Root: info.Root})
	if err != nil {
		fail(err)
	}
	// ④ 画板列表：文件是事实（BoardsFromFiles），design.json 只是标题/顺序标注
	//    （MergeDesignManifest）—— 与 bridge 给 UI 的是同一条合并。
	fileSet := make(map[string]string, len(files))
	for p := range files {
		fileSet[p] = ""
	}
	boards := artifacts.BoardsFromFiles(fileSet)
	if m, err := artifacts.ParseDesignManifest([]byte(seedFiles["studio/design.json"])); err == nil {
		boards = artifacts.MergeDesignManifest(boards, m)
	} else {
		fail(err)
	}
	out, _ := json.Marshal(map[string]any{
		"id":      string(art.ID),
		"version": ver.Version,
		"entry":   designEntry,
		"boards":  boards,
	})
	fmt.Println(string(out))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "seed_design:", err)
	os.Exit(1)
}
