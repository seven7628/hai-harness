package builtin

// artifact_board_test.go —— Board 发布闸门（Design Workbench Phase 1，计划 §3.5）。
//
// 与白板同一条纪律：Agent 可以直接 write_file 出一份坏 board.json，若放它进版本库，
// 桌面端打开只会得到一块空板/错误占位。所以 publish 必须：
//  1. 认**入口文件名**，不只认 type（board.json + type=html 也要拒）；
//  2. type=board 的入口必须叫 board.json（否则 artifact_cmd_board_get/save 找不到文档）；
//  3. 发布前过 ValidateBoardDoc，错误串带上具体原因（模型据此改 JSON）。

import (
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

func TestArtifactPublishBoardValid(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "artifacts/bd/board.json",
		`{"schema":1,"title":"画布","nodes":[{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":200,"h":120},"title":"卡片"}],"edges":[]}`)
	res := h.call(t, "artifact_publish", map[string]any{"entry": "artifacts/bd/board.json"})
	if res["ok"] != true {
		t.Fatalf("合法 Board 应发布成功: %v", res)
	}
	if res["closure"] != "phase1-dir" {
		t.Fatalf("board 走非 design 闭包: %v", res["closure"])
	}
	// 没传 type 时 InferType 必须推断成 board（否则 bridge 的 board 命令打不开它）。
	id, _ := res["artifact_id"].(string)
	a, err := h.store.Get(artifacts.ArtifactID(id))
	if err != nil {
		t.Fatalf("读回产物失败: %v", err)
	}
	if a.Type != artifacts.TypeBoard {
		t.Fatalf("type = %q，want %q（InferType 必须认 board.json）", a.Type, artifacts.TypeBoard)
	}
	if a.Entry != "artifacts/bd/board.json" {
		t.Fatalf("entry = %q", a.Entry)
	}
}

func TestArtifactPublishBoardExplicitType(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "artifacts/bd/board.json", `{"schema":1,"nodes":[]}`)
	res := h.call(t, "artifact_publish", map[string]any{
		"entry": "artifacts/bd/board.json", "type": artifacts.TypeBoard,
	})
	if res["ok"] != true {
		t.Fatalf("显式 type=board 应发布成功: %v", res)
	}
	id, _ := res["artifact_id"].(string)
	a, err := h.store.Get(artifacts.ArtifactID(id))
	if err != nil {
		t.Fatal(err)
	}
	if a.Type != artifacts.TypeBoard {
		t.Fatalf("type = %q，want board", a.Type)
	}
}

func TestArtifactPublishBoardRejectsInvalidDoc(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want string
	}{
		{"schema 缺失", `{"nodes":[]}`, "schema"},
		{"nodes 为 null", `{"schema":1,"nodes":null}`, "nodes 缺失"},
		{"重复 id", `{"schema":1,"nodes":[{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":1,"h":1}},{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":1,"h":1}}]}`, "重复"},
		{"坏 frame", `{"schema":1,"nodes":[{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":0,"h":1}}]}`, "frame 非法"},
		{"artifact 缺引用", `{"schema":1,"nodes":[{"id":"n1","kind":"artifact","frame":{"x":0,"y":0,"w":1,"h":1}}]}`, "缺少 artifact 引用"},
		{"悬空 edge", `{"schema":1,"nodes":[{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":1,"h":1}}],"edges":[{"id":"e1","from":"n1","to":"zz"}]}`, "不存在的节点 id"},
		{"未知 kind", `{"schema":1,"nodes":[{"id":"n1","kind":"sticky","frame":{"x":0,"y":0,"w":1,"h":1}}]}`, "不认识"},
		{"未知字段", `{"schema":1,"nodes":[],"lanes":[]}`, "结构不合法"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newArtifactHarness(t)
			h.write(t, "artifacts/bd/board.json", tc.doc)
			res := h.call(t, "artifact_publish", map[string]any{"entry": "artifacts/bd/board.json"})
			if res["ok"] == true {
				t.Fatalf("坏 Board 不应发布成功: %v", res)
			}
			if res["code"] != codeInvalidArg {
				t.Fatalf("坏 Board 应 %s: %v", codeInvalidArg, res)
			}
			msg, _ := res["message"].(string)
			if !strings.Contains(msg, tc.want) {
				t.Fatalf("错误串应提到 %q: %v", tc.want, res)
			}
		})
	}
}

// TestArtifactPublishBoardRejectsTypeMismatch 闸门认**入口文件名**，不只 type。
//
// 只看 type 的漏洞：模型写 board.json 却传 type=html 时，校验整段被跳过，版本库里
// 留下一份没校验过的"HTML Board"；前端按 type 分流，打开是 JSON 文本。反方向
// （type=board + 非 board.json 入口）同样要拒：bridge 按文件名找文档，发布出去就是
// 一个打不开的卡片。
func TestArtifactPublishBoardRejectsTypeMismatch(t *testing.T) {
	cases := []struct {
		name  string
		entry string
		typ   string
		want  string
	}{
		{"board.json 传 html", "artifacts/bd/board.json", "html", "must be published with type=board"},
		{"type=board 传 index.html", "artifacts/bd/index.html", "board", "requires the entry to be named board.json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newArtifactHarness(t)
			h.write(t, "artifacts/bd/board.json", `{"schema":1,"nodes":[]}`)
			h.write(t, "artifacts/bd/index.html", "<html><body>hi</body></html>")
			res := h.call(t, "artifact_publish", map[string]any{"entry": tc.entry, "type": tc.typ})
			if res["ok"] == true {
				t.Fatalf("类型与入口不匹配不应发布成功: %v", res)
			}
			if res["code"] != codeInvalidArg {
				t.Fatalf("类型与入口不匹配应 %s: %v", codeInvalidArg, res)
			}
			msg, _ := res["message"].(string)
			if !strings.Contains(msg, tc.want) {
				t.Fatalf("错误串应提到 %q: %v", tc.want, res)
			}
		})
	}
}

// 白板闸门不能被 Board 改动带坏：whiteboard.json 仍然只能以 type=whiteboard 发布，
// 且 type=board 不能借用 whiteboard.json 的入口名。
func TestArtifactPublishBoardDoesNotRelaxWhiteboardGate(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "artifacts/wb/whiteboard.json", `{"schema":1,"elements":[],"arrows":[]}`)
	res := h.call(t, "artifact_publish", map[string]any{
		"entry": "artifacts/wb/whiteboard.json", "type": artifacts.TypeBoard,
	})
	if res["ok"] == true {
		t.Fatalf("whiteboard.json 不许以 type=board 发布: %v", res)
	}
	if res["code"] != codeInvalidArg {
		t.Fatalf("应 %s: %v", codeInvalidArg, res)
	}
	msg, _ := res["message"].(string)
	if !strings.Contains(msg, "must be published with type=whiteboard") {
		t.Fatalf("错误串应指出 whiteboard 的类型要求: %v", res["message"])
	}
}
