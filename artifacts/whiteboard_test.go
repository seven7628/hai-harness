package artifacts

// whiteboard_test.go —— whiteboard 类型与场景校验（Whiteboard Slice 2，计划 §2 / §6）。
//
// 要钉住的三件事：
//  1. **类型推断认文件名**：`whiteboard.json` → whiteboard，而其它 `.json` 仍是 html
//     （既有行为，改了会让"发布一份 data.json"变成白板产物）；
//  2. **根目录 = 入口父目录**，不是 design 的「boards/ 父目录」——两者混用会把别的
//     产物目录圈进闭包；
//  3. **场景校验的每一条拒绝理由**都能被单独触发（schema / 重复 id / 未知 type /
//     悬空箭头 / 体积），且错误里说得出是第几个元素。

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// wbScene 造一份最小合法场景（测试里只改需要坏掉的那一个字段）。
func wbScene(elements ...string) string {
	els := strings.Join(elements, ",")
	if els == "" {
		els = `{"id":"a","type":"card","x":0,"y":0,"w":100,"h":60,"title":"卡片"}`
	}
	return `{"schema":1,"title":"白板","elements":[` + els + `],"arrows":[]}`
}

func TestInferTypeWhiteboard(t *testing.T) {
	cases := []struct {
		entry string
		want  string
	}{
		{"artifacts/wb/whiteboard.json", TypeWhiteboard},
		{"artifacts/wb/Whiteboard.JSON", TypeWhiteboard}, // 大小写不敏感（文件系统可能保留用户写法）
		{"whiteboard.json", TypeWhiteboard},
		{`artifacts\wb\whiteboard.json`, TypeWhiteboard}, // 反斜杠归一化
		{"artifacts/wb/data.json", TypeHTML},             // 其它 .json 仍走默认 html（既有行为）
		{"artifacts/wb/index.html", TypeHTML},
		{"artifacts/wb/notes.md", TypeMarkdown},
		{"artifacts/wb/whiteboard.json.bak", TypeHTML}, // 只有整名相等才算
	}
	for _, tc := range cases {
		if got := InferType(tc.entry); got != tc.want {
			t.Fatalf("InferType(%q) = %q，want %q", tc.entry, got, tc.want)
		}
	}
	if !ValidType(TypeWhiteboard) {
		t.Fatal("ValidType(whiteboard) 应为 true（否则 publish 会以「type 不在枚举内」拒绝）")
	}
}

func TestIsWhiteboardEntry(t *testing.T) {
	cases := []struct {
		entry string
		want  bool
	}{
		{"artifacts/wb/whiteboard.json", true},
		{"artifacts/wb/WHITEBOARD.json", true},
		{`artifacts\wb\whiteboard.json`, true},
		{"whiteboard.json", true},
		{"artifacts/wb/index.html", false},
		{"artifacts/wb/whiteboard.json.tmp", false},
		{"artifacts/wb/my-whiteboard.json", false},
		{"", false},
		{".", false},
	}
	for _, tc := range cases {
		if got := IsWhiteboardEntry(tc.entry); got != tc.want {
			t.Fatalf("IsWhiteboardEntry(%q) = %v，want %v", tc.entry, got, tc.want)
		}
	}
}

func TestWhiteboardRootFor(t *testing.T) {
	cases := []struct {
		entry string
		want  string
	}{
		{"artifacts/wb/whiteboard.json", "artifacts/wb"},
		{"artifacts/a/b/whiteboard.json", "artifacts/a/b"},
		{"whiteboard.json", ""}, // 工作区根（与 ArtifactRootFor 同一约定："" = 工作区根）
		{`artifacts\wb\whiteboard.json`, "artifacts/wb"},
		{"artifacts/wb/../wb/whiteboard.json", "artifacts/wb"}, // 归一化后再取父目录
		{"", ""},
	}
	for _, tc := range cases {
		if got := WhiteboardRootFor(tc.entry); got != tc.want {
			t.Fatalf("WhiteboardRootFor(%q) = %q，want %q", tc.entry, got, tc.want)
		}
	}
}

// 合法场景：四种元素 + 一条箭头 + 缺省 arrows。
func TestValidateWhiteboardSceneOK(t *testing.T) {
	full := `{"schema":1,"title":"白板","subtitle":"副标题","viewport":{"x":0,"y":0,"k":1},
		"elements":[
			{"id":"c1","type":"card","x":10,"y":20,"w":220,"h":120,"title":"卡片","body":"正文","tone":"blue"},
			{"id":"t1","type":"text","x":10,"y":200,"w":200,"h":40,"text":"一段文字","size":18},
			{"id":"n1","type":"note","x":300,"y":20,"w":180,"h":180,"text":"便签"},
			{"id":"s1","type":"shape","x":300,"y":240,"w":200,"h":120,"shape":"ellipse","label":"框"}
		],
		"arrows":[{"id":"a1","type":"arrow","from":"c1","to":"t1","label":"然后"},{"from":"c1","to":"s1"}]}`
	if err := ValidateWhiteboardScene([]byte(full)); err != nil {
		t.Fatalf("合法场景被拒: %v", err)
	}
	// 空白板：没有元素、没有 arrows 也是合法的（用户删光了所有卡片）。
	if err := ValidateWhiteboardScene([]byte(`{"schema":1,"title":"空","elements":[]}`)); err != nil {
		t.Fatalf("空白板被拒: %v", err)
	}
	// 未知顶层字段不拒绝：场景是前端的文档格式，加字段不该升后端。
	if err := ValidateWhiteboardScene([]byte(`{"schema":1,"meta":{"x":1},"elements":[]}`)); err != nil {
		t.Fatalf("未知顶层字段不该被拒: %v", err)
	}
	// id 按**逐字节**匹配（前端也是这么比的）：带空白的 id 只要箭头写的也是同一串
	// 就合法 —— 校验层不做任何"看起来一样"的归一化。
	if err := ValidateWhiteboardScene([]byte(`{"schema":1,"elements":[{"id":"a ","type":"card"}],"arrows":[{"from":"a ","to":"a "}]}`)); err != nil {
		t.Fatalf("带空白的 id 应逐字节匹配: %v", err)
	}
}

func TestValidateWhiteboardSceneRejects(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string // 错误串里必须出现的关键字（说得出"哪一条不合法"）
	}{
		{"空字节", ``, "空"},
		{"不是 JSON", `not json`, "不是合法 JSON"},
		{"顶层是数组", `[{"id":"a","type":"card"}]`, "必须是 JSON 对象"},
		{"顶层是字符串", `"whiteboard"`, "必须是 JSON 对象"},
		{"顶层是 null", `null`, "必须是 JSON 对象"},
		{"缺 schema", `{"elements":[]}`, "schema 缺失"},
		{"schema 非 1", `{"schema":2,"elements":[]}`, "schema = 2"},
		{"schema 是字符串", `{"schema":"1","elements":[]}`, "schema 必须是整数"},
		{"title 不是字符串", `{"schema":1,"title":7,"elements":[]}`, "title 必须是字符串"},
		{"title 是 null", `{"schema":1,"title":null,"elements":[]}`, "title 必须是字符串"},
		{"subtitle 不是字符串", `{"schema":1,"subtitle":[],"elements":[]}`, "subtitle 必须是字符串"},
		{"缺 elements", `{"schema":1}`, "elements 缺失"},
		{"elements 不是数组", `{"schema":1,"elements":{}}`, "elements 必须是数组"},
		{"elements 是 null", `{"schema":1,"elements":null}`, "elements 必须是数组"},
		{"元素不是对象", wbScene(`"card"`), "elements[0] 必须是对象"},
		{"元素是 null", wbScene(`null`), "elements[0] 是 null"},
		{"id 缺失", wbScene(`{"type":"card"}`), "elements[0].id 缺失"},
		{"id 为空", wbScene(`{"id":"  ","type":"card"}`), "elements[0].id 为空"},
		{"id 不是字符串", wbScene(`{"id":7,"type":"card"}`), "elements[0].id 必须是字符串"},
		{"重复 id", wbScene(`{"id":"a","type":"card"}`, `{"id":"a","type":"note"}`), "elements[1].id \"a\" 与 elements[0] 重复"},
		{"type 缺失", wbScene(`{"id":"a"}`), "elements[0].type 缺失"},
		{"未知 type", wbScene(`{"id":"a","type":"sticky"}`), "type = \"sticky\" 不认识"},
		{"arrow 不是对象", `{"schema":1,"elements":[],"arrows":["a"]}`, "arrows[0] 必须是对象"},
		{"arrows 不是数组", `{"schema":1,"elements":[],"arrows":{}}`, "arrows 必须是数组"},
		{"arrow 缺 to", `{"schema":1,"elements":[{"id":"a","type":"card"}],"arrows":[{"from":"a"}]}`, "arrows[0].to 缺失"},
		{"arrow 悬空 from", `{"schema":1,"elements":[{"id":"a","type":"card"}],"arrows":[{"from":"zz","to":"a"}]}`, `from 引用了不存在的元素 id "zz"`},
		{"arrow 悬空 to", `{"schema":1,"elements":[{"id":"a","type":"card"}],"arrows":[{"from":"a","to":"zz"}]}`, `to 引用了不存在的元素 id "zz"`},
		{"arrow 引用修剪后的 id", `{"schema":1,"elements":[{"id":"a ","type":"card"}],"arrows":[{"from":"a","to":"a"}]}`, `不存在的元素 id "a"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateWhiteboardScene([]byte(tc.raw))
			if err == nil {
				t.Fatalf("%s：应当拒绝", tc.name)
			}
			// 哨兵必须包住：bridge 靠 errors.Is 把它翻成 BAD_REQUEST，而不是匹配文案。
			if !errors.Is(err, ErrWhiteboardInvalid) {
				t.Fatalf("%s：错误没有包住 ErrWhiteboardInvalid: %v", tc.name, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s：错误串里没有 %q: %v", tc.name, tc.want, err)
			}
		})
	}
}

// 超大场景：2 MiB 是硬上限（每次保存都是一次全量落盘 + 快照，不能无界）。
func TestValidateWhiteboardSceneTooLarge(t *testing.T) {
	body := strings.Repeat("x", whiteboardSceneMaxBytes)
	raw := fmt.Sprintf(`{"schema":1,"elements":[{"id":"a","type":"text","text":%q}]}`, body)
	if err := ValidateWhiteboardScene([]byte(raw)); !errors.Is(err, ErrWhiteboardInvalid) {
		t.Fatalf("超过 2 MiB 应当拒绝: %v", err)
	} else if !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("错误串应说明超限: %v", err)
	}
	// 边界：刚好 2 MiB 以内必须放行（不能因为填充字段就误判）。
	ok := `{"schema":1,"elements":[{"id":"a","type":"text","text":"` +
		strings.Repeat("x", whiteboardSceneMaxBytes-64) + `"}]}`
	if err := ValidateWhiteboardScene([]byte(ok)); err != nil {
		t.Fatalf("2 MiB 以内的场景被拒: %v", err)
	}
}

// 原样字节：校验不能改写调用方的 JSON（get 返回的就是这份字节，前端做 diff 用）。
func TestValidateWhiteboardSceneDoesNotMutate(t *testing.T) {
	raw := []byte(`{"schema":1, "elements": [ {"id":"a","type":"card"} ]}`)
	before := string(raw)
	if err := ValidateWhiteboardScene(raw); err != nil {
		t.Fatal(err)
	}
	if string(raw) != before {
		t.Fatalf("校验改写了输入字节: %q → %q", before, string(raw))
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("输入仍是合法 JSON: %v", err)
	}
}

// TestWhiteboardSceneContract 前后端场景契约（P1-3）。
//
// 生产者和消费者必须认同一个"最小合法形状"：Go 的 ValidateWhiteboardScene 放过的
// 场景，前端 parseSceneValue 必须能解析。曾经 Go 允许省略 title/arrows，前端却要求
// 两者都在 —— Agent 合法发布、桌面端打不开。这里钉住 Go 侧的放行集合与默认值语义
// （title 缺失 == ""，arrows 缺失 == []，elements 必填），前端在
// desktop/app/scripts/test-whiteboard.mjs 用同一组输入断言 parseSceneValue。
func TestWhiteboardSceneContract(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantTitl string
		wantArrs int
	}{
		{"title 可省", `{"schema":1,"elements":[]}`, "", 0},
		{"title 是空串", `{"schema":1,"title":"","elements":[]}`, "", 0},
		{"arrows 可省", `{"schema":1,"title":"白板","elements":[{"id":"c1","type":"card","x":0,"y":0,"w":196,"h":104,"title":"卡片"}]}`, "白板", 0},
		{"完整场景", `{"schema":1,"title":"白板","elements":[{"id":"c1","type":"card"}],"arrows":[{"from":"c1","to":"c1"}]}`, "白板", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateWhiteboardScene([]byte(tc.raw)); err != nil {
				t.Fatalf("Go 校验器应放过这个形状（否则前端不会有机会解析）: %v", err)
			}
			var doc map[string]any
			if err := json.Unmarshal([]byte(tc.raw), &doc); err != nil {
				t.Fatalf("测试输入不是 JSON: %v", err)
			}
			// elements 必填且是数组：前端 isWhiteboardScene 的唯一硬条件。
			if _, ok := doc["elements"].([]any); !ok {
				t.Fatalf("elements 必须是数组: %T", doc["elements"])
			}
			// title 缺失与空串等价：前端 parseSceneValue 会补 ""。
			title, _ := doc["title"].(string)
			if title != tc.wantTitl {
				t.Fatalf("title = %q，want %q", title, tc.wantTitl)
			}
			// arrows 缺失与空数组等价：前端补 []，不能因为"没有箭头"整块白板打不开。
			arrows := 0
			if v, ok := doc["arrows"]; ok {
				arr, ok := v.([]any)
				if !ok {
					t.Fatalf("arrows 若出现必须是数组: %T", v)
				}
				arrows = len(arr)
			}
			if arrows != tc.wantArrs {
				t.Fatalf("arrows 数量 = %d，want %d", arrows, tc.wantArrs)
			}
		})
	}
}
