// seed 给 Electron 原生 e2e 造一个已发布的 HTML 产物。
//
// 为什么不走 UI 发布：产物发布需要一次真实的 Agent 轮次（模型 + 工具），
// e2e 不该为此花 token；而版本库本身是磁盘契约，直接 Publish 造出来的数据与工具
// 发布出来的是同一份。
//
// 落点（全局产物库，Phase 2 口径）：源码 `<root>/<slug>/index.html`，版本库同根。
// 工作区只作为**来源**（Artifact.WSKey）——它不再有自己的 `artifacts/` 或 `.artifacts/`。
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/desktop/app/e2e/native/internal/seedkit"
)

// defaultSlug 是**全局根相对**的目录名：入口 = `<slug>/index.html`（没有 `artifacts/` 前缀）。
// 一个 e2e 里要造两个互不相干的产物时用 --slug 区分（同一个 slug 在全局坐标系里是同一份
// 产物，第二次发布只会推进它的版本号）。
const defaultSlug = "e2e"

const html = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Design E2E</title>
<style>
  body { margin: 0; font-family: -apple-system, sans-serif; background: #0d1117; color: #e6edf3; }
  main { padding: 48px; }
  h1 { font-size: 42px; margin: 0 0 16px; }
  p { color: #8b949e; max-width: 560px; line-height: 1.6; }
</style>
</head>
<body>
<main>
  <h1 id="hero">Hello Design</h1>
  <p>Click the heading in Design mode; the inspector should turn it into a composer chip.</p>
  <!-- 整页截图判据：内容高度必须超过预览视口（~765 DIP），否则 capturePage 与
       captureBeyondViewport 的结果一样，测不出 full_page 真的生效。 -->
  <div style="height:1600px"></div>
</main>
</body>
</html>
`

func main() {
	args, err := seedkit.Parse(os.Args[1:], "--slug", "--title")
	if err != nil {
		fail(err)
	}
	if err := args.Need(1, "seed <workspace> [--slug S] [--title T] [--root DIR]"); err != nil {
		fail(err)
	}
	wsKey, err := seedkit.Workspace(args.Positional[0])
	if err != nil {
		fail(err)
	}
	slug := args.LocalOr("--slug", defaultSlug)
	entry := slug + "/index.html"
	if err := artifacts.ValidateArtifactEntry(entry); err != nil {
		fail(err)
	}
	title := args.LocalOr("--title", "Design E2E")
	// ① 源码落盘：与工具发布后的目录形态一致（`<root>/<slug>/`），也是 UI 打开时读的那份。
	if err := seedkit.WriteSource(args.Root, entry, []byte(html)); err != nil {
		fail(err)
	}
	st, err := artifacts.Open(args.Root)
	if err != nil {
		fail(err)
	}
	defer st.Close()

	art, ver, err := st.Publish(artifacts.PublishRequest{
		WSKey:      wsKey,
		Scope:      artifacts.ScopeGlobal,
		Entry:      entry,
		Type:       artifacts.TypeHTML,
		Title:      title,
		Files:      map[string][]byte{entry: []byte(html)},
		DeclaredBy: "e2e",
	})
	if err != nil {
		fail(err)
	}
	out, _ := json.Marshal(map[string]any{
		"root":      args.Root,
		"workspace": wsKey,
		"id":        string(art.ID),
		"version":   ver.Version,
		"entry":     entry,
	})
	fmt.Println(string(out))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "seed:", err)
	os.Exit(1)
}
