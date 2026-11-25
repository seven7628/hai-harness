// seed_global 给「跨工作区」原生 e2e（global_artifacts_e2e.cjs）造一个**指定 slug** 的
// 已发布 HTML 产物，并且可以从**任意工作区**再发布一版同一个 entry。
//
// 与 seed 的差别只有两点，其余完全相同（同一套源码落盘 → Publish 写序）：
//
//  1. slug 由调用方给：跨工作区用例要证明「ws A 发布、ws B 看得到」，两次调用必须落在
//     同一个 entry 上；
//  2. --body 可以换正文：第二次调用（ws B）用它造出 v2，断言「切回 A 看到新版本」时
//     比较的是**内容**，而不是只比版本号。
//
// 为什么这件事必须由一个 Go 工具做：ScopeGlobal 的 id 只由 entry 派生，WSKey 只是
// provenance —— 如果 e2e 自己拼 meta.json，就会造出"看着像全局库、其实索引里没有"的
// 假数据（产物在列表里不出现，失败点跑到 UI 上去了）。
//
// 用法：
//
//	seed_global <workspace> <slug> [--title T] [--body HTML] [--root DIR]
//
// 输出一行 JSON：{root, workspace, id, version, entry, title}。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/desktop/app/e2e/native/internal/seedkit"
)

func main() {
	// --title/--body 是本工具私有的选项，seedkit 只认 --root：先摘出来，再把剩下的交给
	// 公共解析（公共解析对未知选项报错，正是为了不让拼错的 --root 静默落到真实 HOME）。
	rest, title, body := takeOwnFlags(os.Args[1:])
	args, err := seedkit.Parse(rest)
	if err != nil {
		fail(err)
	}
	positional := args.Positional
	if len(positional) != 2 {
		fail(fmt.Errorf("usage: seed_global <workspace> <slug> [--title T] [--body HTML] [--root DIR]"))
	}
	wsKey, err := seedkit.Workspace(positional[0])
	if err != nil {
		fail(err)
	}
	slug := strings.TrimSpace(positional[1])
	entry := slug + "/index.html"
	// 入口坐标由库自己校验（slug 规则、保留名、不许带 artifacts/ 前缀）：
	// 种子写坏了要在种子这一步失败，而不是让 e2e 在"列表里没有这张卡"上耗时间。
	if err := artifacts.ValidateArtifactEntry(entry); err != nil {
		fail(err)
	}
	if strings.TrimSpace(body) == "" {
		body = defaultPage(slug)
	}
	root := args.Root
	if err := seedkit.WriteSource(root, entry, []byte(body)); err != nil {
		fail(err)
	}
	st, err := artifacts.Open(root)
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
		Files:      map[string][]byte{entry: []byte(body)},
		DeclaredBy: "e2e",
	})
	if err != nil {
		fail(err)
	}
	out, err := json.Marshal(map[string]any{
		"root":      root,
		"workspace": wsKey,
		"id":        string(art.ID),
		"version":   ver.Version,
		"entry":     entry,
		"title":     title,
	})
	if err != nil {
		fail(err)
	}
	fmt.Println(string(out))
}

// defaultPage 是最小页面：跨工作区用例要断言的是"卡片能打开、内容来自哪个版本"，
// 页面本身越少越好（e2e 从 `<h1 id="hero">` 的文案读版本标记）。
func defaultPage(slug string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="zh">
<head><meta charset="utf-8"><title>Global E2E · %s</title>
<style>body{margin:0;padding:48px;font-family:system-ui,sans-serif;background:#fff;color:#111}
h1{font-size:32px;margin:0 0 12px}p{color:#555}</style>
</head>
<body><h1 id="hero">Global Artifact · %s</h1><p>seed_global fixture</p></body>
</html>
`, slug, slug)
}

// takeOwnFlags 摘掉 --title/--body（支持 `--x V` 与 `--x=V`），其余原样返回。
func takeOwnFlags(argv []string) (rest []string, title, body string) {
	title = "Global Artifacts E2E"
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--title" && i+1 < len(argv):
			i++
			title = argv[i]
		case strings.HasPrefix(arg, "--title="):
			title = strings.TrimPrefix(arg, "--title=")
		case arg == "--body" && i+1 < len(argv):
			i++
			body = argv[i]
		case strings.HasPrefix(arg, "--body="):
			body = strings.TrimPrefix(arg, "--body=")
		default:
			rest = append(rest, arg)
		}
	}
	return rest, title, body
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "seed_global:", err)
	os.Exit(1)
}
