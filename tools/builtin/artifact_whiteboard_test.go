package builtin

// 白板发布必须 fail closed：Agent 可以直接 write_file 出一份坏 JSON，
// 若放它进版本库，桌面端打开只会得到一块空板/错误占位。

import (
	"strings"
	"testing"
)

func TestArtifactPublishWhiteboardValidatesScene(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "artifacts/wb/whiteboard.json", `{"schema":1,"title":"ok","elements":[{"id":"c1","type":"card","x":0,"y":0,"w":200,"h":120,"title":"卡片"}],"arrows":[]}`)
	res := h.call(t, "artifact_publish", map[string]any{"entry": "artifacts/wb/whiteboard.json"})
	if res["ok"] != true {
		t.Fatalf("合法白板应发布成功: %v", res)
	}
	if res["closure"] != "phase1-dir" {
		t.Fatalf("whiteboard 走非 design 闭包: %v", res["closure"])
	}
}

func TestArtifactPublishWhiteboardRejectsInvalidScene(t *testing.T) {
	cases := []struct {
		name  string
		scene string
		want  string
	}{
		{"elements null", `{"schema":1,"title":"bad","elements":null,"arrows":[]}`, "elements"},
		{"missing id", `{"schema":1,"title":"bad","elements":[{"type":"card"}],"arrows":[]}`, "id"},
		{"dangling arrow", `{"schema":1,"title":"bad","elements":[{"id":"c1","type":"card","x":0,"y":0,"w":1,"h":1,"title":"x"}],"arrows":[{"id":"a1","type":"arrow","from":"c1","to":"nope"}]}`, "to"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newArtifactHarness(t)
			h.write(t, "artifacts/wb/whiteboard.json", tc.scene)
			res := h.call(t, "artifact_publish", map[string]any{"entry": "artifacts/wb/whiteboard.json"})
			if res["ok"] == true {
				t.Fatalf("坏场景不应发布成功: %v", res)
			}
			msg, _ := res["message"].(string)
			if msg == "" || !strings.Contains(strings.ToLower(msg), strings.ToLower(tc.want)) {
				t.Fatalf("错误串应提到 %q: %v", tc.want, res)
			}
		})
	}
}

// TestArtifactPublishWhiteboardRejectsTypeMismatch P2-8：白板闸门认**入口文件名**，不只 type。
//
// 只看 type 的漏洞：模型写 whiteboard.json 却传 type=html 时，校验整段被跳过，版本库里
// 留下一份没校验过的"HTML 白板"；前端按 type 分流到 WebContentsView，打开是 JSON 文本。
// 反方向（type=whiteboard + 非 whiteboard.json 入口）同样要拒：bridge 按文件名找场景，
// 这种产物发布出去就是个打不开的卡片。
func TestArtifactPublishWhiteboardRejectsTypeMismatch(t *testing.T) {
	cases := []struct {
		name  string
		entry string
		typ   string
		want  string
	}{
		{"whiteboard.json 传 html", "artifacts/wb/whiteboard.json", "html", "must be published with type=whiteboard"},
		{"type=whiteboard 传 index.html", "artifacts/wb/index.html", "whiteboard", "requires the entry to be named whiteboard.json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newArtifactHarness(t)
			h.write(t, "artifacts/wb/whiteboard.json", `{"schema":1,"title":"ok","elements":[],"arrows":[]}`)
			h.write(t, "artifacts/wb/index.html", "<html><body>hi</body></html>")
			res := h.call(t, "artifact_publish", map[string]any{"entry": tc.entry, "type": tc.typ})
			if res["ok"] == true {
				t.Fatalf("类型与入口不匹配不应发布成功: %v", res)
			}
			msg, _ := res["message"].(string)
			if !strings.Contains(msg, tc.want) {
				t.Fatalf("错误串应提到 %q: %v", tc.want, res)
			}
		})
	}
}
