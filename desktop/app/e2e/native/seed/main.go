// seed 给 Electron 原生 e2e 造一个已发布的 HTML 产物。
//
// 为什么不走 UI 发布：产物发布需要一次真实的 Agent 轮次（模型 + 工具），
// e2e 不该为此花 token；而版本库本身是磁盘契约，直接 Publish 造出来的
// `.artifacts` 与工具发布出来的是同一份数据。入口文件同时写回工作区，
// 让「入口存在」这条前提与真实项目一致。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/seven7628/hai-harness/artifacts"
)

const entry = "artifacts/e2e/index.html"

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
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: seed <workspace>")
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
	st, err := artifacts.Open(filepath.Join(ws, ".artifacts"))
	if err != nil {
		fail(err)
	}
	defer st.Close()

	files := map[string][]byte{entry: []byte(html)}
	art, ver, err := st.Publish(artifacts.PublishRequest{
		WSKey:      wsKey,
		Entry:      entry,
		Type:       artifacts.TypeHTML,
		Title:      "Design E2E",
		Files:      files,
		DeclaredBy: "e2e",
	})
	if err != nil {
		fail(err)
	}
	// 工作区里的入口文件：与工具发布后的目录形态一致（产物库仍以版本 blob 为准）。
	absEntry := filepath.Join(ws, filepath.FromSlash(entry))
	if err := os.MkdirAll(filepath.Dir(absEntry), 0o755); err != nil {
		fail(err)
	}
	if err := os.WriteFile(absEntry, []byte(html), 0o644); err != nil {
		fail(err)
	}
	out, _ := json.Marshal(map[string]any{"id": string(art.ID), "version": ver.Version, "entry": entry})
	fmt.Println(string(out))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "seed:", err)
	os.Exit(1)
}
