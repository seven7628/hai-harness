package artifacts

// board_test.go —— board 类型与 BoardDoc 校验（Design Workbench Phase 1，计划 §3.1/§3.2）。
//
// 要钉住的四件事：
//  1. **类型推断认文件名**：`board.json` → board，而其它 `.json` 仍是 html、白板仍是
//     whiteboard（改了会让"发布一份 data.json"变成画布文档）；
//  2. **根目录 = 入口父目录**，与 whiteboard 同口径、与 design 的「boards/ 父目录」不同；
//  3. **每一条拒绝理由都能被单独触发**（schema / 重复 id / 坏 frame / 未知 kind /
//     artifact 引用缺失 / 悬空 edge / 体积 / 尾随数据），且错误里说得出是第几个节点；
//  4. **可缺省项真的能省**（title / edges / viewport），否则 Agent 写一份最小文档就被
//     拒绝，"先建板、后填内容"的正常序列在保存时失败。
//
// 表驱动：每个用例只坏掉一处，失败时 wantMsg 说明是"该拒的没拒"还是"拒错了理由"。

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// bdDoc 拼一份 board.json（测试里只改需要坏掉的那一段）。
//
// nodes/edges 传的是**数组元素**（用逗号连起来的对象），空串 = 空数组：这样每个用例
// 只写自己关心的那一段，不必重复 schema/title 的外壳。
func bdDoc(nodes, edges string) string {
	if edges == "" {
		edges = "[]"
	} else {
		edges = "[" + edges + "]"
	}
	return `{"schema":1,"title":"画布","nodes":[` + nodes + `],"edges":` + edges + `}`
}

const (
	bdFrameOK     = `{"x":10,"y":20,"w":480,"h":320}`
	bdArtifactRef = `{"artifactId":"art_0123abcd","version":3,"entry":"artifacts/landing/index.html","display":"snapshot"}`
)

// bdArtifactNode 一个合法的 artifact 节点。
func bdArtifactNode(id string) string {
	return `{"id":"` + id + `","kind":"artifact","frame":` + bdFrameOK + `,"artifact":` + bdArtifactRef + `}`
}

// bdCardNode 一个合法的 card 节点。
func bdCardNode(id string) string {
	return `{"id":"` + id + `","kind":"card","frame":{"x":0,"y":0,"w":196,"h":104},"title":"卡片","body":"正文","tone":"blue"}`
}

func TestValidateBoardDoc(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr bool
		// wantMsg 是错误里必须出现的片段：只断言"报错了"会让"因为别的原因报错"也算通过。
		wantMsg string
	}{
		// —— 合法 ——
		{name: "合法空板（最小文档）", raw: `{"schema":1,"nodes":[]}`},
		{name: "title 缺省", raw: `{"schema":1,"nodes":[]}`},
		{name: "title 是空串", raw: `{"schema":1,"title":"","nodes":[]}`},
		{name: "subtitle 保留（旧白板兼容）", raw: `{"schema":1,"title":"画布","subtitle":"本周评审","nodes":[]}`},
		{name: "edges 缺省", raw: `{"schema":1,"title":"画布","nodes":[` + bdCardNode("n1") + `]}`},
		{name: "edges 是空数组", raw: bdDoc("", "")},
		{name: "viewport 缺省", raw: bdDoc(bdCardNode("n1"), "")},
		{name: "viewport 存在", raw: `{"schema":1,"viewport":{"x":12,"y":34,"k":0.75},"nodes":[]}`},
		{name: "artifact 节点", raw: bdDoc(bdArtifactNode("n-art"), "")},
		{name: "artifact 节点无 display（渲染提示可省）", raw: bdDoc(`{"id":"n-art","kind":"artifact","frame":`+bdFrameOK+`,"artifact":{"artifactId":"art_0123abcd","version":1,"entry":"index.html"}}`, "")},
		{name: "四种 element 节点", raw: bdDoc(strings.Join([]string{
			bdCardNode("n-card"),
			`{"id":"n-text","kind":"text","frame":{"x":0,"y":0,"w":300,"h":40},"text":"标题","tone":"neutral"}`,
			`{"id":"n-note","kind":"note","frame":{"x":0,"y":0,"w":180,"h":120},"text":"便签","author":"me"}`,
			`{"id":"n-shape","kind":"shape","frame":{"x":0,"y":0,"w":120,"h":120},"shape":"ellipse","label":"圆"}`,
		}, ","), "")},
		{name: "element 节点只有 id/kind/frame", raw: bdDoc(`{"id":"n1","kind":"card","frame":`+bdFrameOK+`}`, "")},
		{name: "artifact 与 element 混排", raw: bdDoc(bdArtifactNode("n-art")+","+bdCardNode("n-card"), "")},
		{name: "一条 edge", raw: bdDoc(bdArtifactNode("n-art")+","+bdCardNode("n-card"),
			`{"id":"e1","from":"n-art","to":"n-card","label":"说明","dashed":true}`)},
		{name: "edge 引用同一个节点（自连）", raw: bdDoc(bdCardNode("n1"), `{"id":"e1","from":"n1","to":"n1"}`)},
		{name: "负坐标合法（画布向四周无限）", raw: bdDoc(`{"id":"n1","kind":"card","frame":{"x":-900,"y":-400,"w":10,"h":10}}`, "")},

		// —— 空 / 非对象 ——
		{name: "空字节", raw: "", wantErr: true, wantMsg: "board 为空"},
		{name: "只有空白", raw: "  \n\t ", wantErr: true, wantMsg: "board 为空"},
		{name: "不是 JSON", raw: "not json", wantErr: true, wantMsg: "不是合法 JSON"},
		{name: "是数组不是对象", raw: `[]`, wantErr: true, wantMsg: "必须是 JSON 对象"},
		{name: "是字符串不是对象", raw: `"board"`, wantErr: true, wantMsg: "必须是 JSON 对象"},
		{name: "是 null", raw: `null`, wantErr: true, wantMsg: "必须是 JSON 对象"},

		// —— schema ——
		{name: "schema 缺失", raw: `{"nodes":[]}`, wantErr: true, wantMsg: "board.schema = 0"},
		{name: "schema 是 2", raw: `{"schema":2,"nodes":[]}`, wantErr: true, wantMsg: "board.schema = 2"},
		{name: "schema 是字符串", raw: `{"schema":"1","nodes":[]}`, wantErr: true, wantMsg: "结构不合法"},

		// —— nodes 形状 ——
		{name: "nodes 缺失", raw: `{"schema":1}`, wantErr: true, wantMsg: "board.nodes 缺失"},
		{name: "nodes 是 null", raw: `{"schema":1,"nodes":null}`, wantErr: true, wantMsg: "board.nodes 缺失"},
		{name: "nodes 是对象", raw: `{"schema":1,"nodes":{}}`, wantErr: true, wantMsg: "结构不合法"},
		{name: "nodes 里是 null", raw: `{"schema":1,"nodes":[null]}`, wantErr: true, wantMsg: "id 为空"},

		// —— node id ——
		{name: "node id 缺失", raw: bdDoc(`{"kind":"card","frame":`+bdFrameOK+`}`, ""), wantErr: true, wantMsg: "id 为空"},
		{name: "node id 是空白", raw: bdDoc(`{"id":"   ","kind":"card","frame":`+bdFrameOK+`}`, ""), wantErr: true, wantMsg: "id 为空"},
		{name: "node id 重复", raw: bdDoc(bdCardNode("n1")+","+bdCardNode("n1"), ""), wantErr: true, wantMsg: `"n1" 与前面的节点重复`},
		{name: "node id 大小写不同不算重复", raw: bdDoc(bdCardNode("n1")+","+bdCardNode("N1"), "")},

		// —— frame ——
		{name: "frame 缺失", raw: bdDoc(`{"id":"n1","kind":"card"}`, ""), wantErr: true, wantMsg: "frame 非法"},
		{name: "frame.w = 0", raw: bdDoc(`{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":0,"h":100}}`, ""), wantErr: true, wantMsg: "frame 非法"},
		{name: "frame.h 是负数", raw: bdDoc(`{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":100,"h":-1}}`, ""), wantErr: true, wantMsg: "frame 非法"},
		{name: "frame.x 是字符串", raw: bdDoc(`{"id":"n1","kind":"card","frame":{"x":"a","y":0,"w":100,"h":100}}`, ""), wantErr: true, wantMsg: "结构不合法"},

		// —— kind ——
		{name: "kind 缺失", raw: bdDoc(`{"id":"n1","frame":`+bdFrameOK+`}`, ""), wantErr: true, wantMsg: `kind = "" 不认识`},
		{name: "kind 未知", raw: bdDoc(`{"id":"n1","kind":"video","frame":`+bdFrameOK+`}`, ""), wantErr: true, wantMsg: `kind = "video" 不认识`},

		// —— artifact 引用 ——
		{name: "artifact 节点没有引用", raw: bdDoc(`{"id":"n1","kind":"artifact","frame":`+bdFrameOK+`}`, ""), wantErr: true, wantMsg: "缺少 artifact 引用"},
		{name: "artifact.artifactId 为空", raw: bdDoc(`{"id":"n1","kind":"artifact","frame":`+bdFrameOK+`,"artifact":{"artifactId":"","version":1,"entry":"index.html"}}`, ""), wantErr: true, wantMsg: "artifactId 为空"},
		// P0-4：0 = follow latest，是显式语义而不是坏数据；负版本仍然非法。
		{name: "artifact.version = 0（跟随最新）", raw: bdDoc(`{"id":"n1","kind":"artifact","frame":`+bdFrameOK+`,"artifact":{"artifactId":"art_0123abcd","version":0,"entry":"index.html"}}`, "")},
		{name: "artifact.version 是负数", raw: bdDoc(`{"id":"n1","kind":"artifact","frame":`+bdFrameOK+`,"artifact":{"artifactId":"art_0123abcd","version":-2,"entry":"index.html"}}`, ""), wantErr: true, wantMsg: "不能为负"},
		{name: "artifact.entry 为空", raw: bdDoc(`{"id":"n1","kind":"artifact","frame":`+bdFrameOK+`,"artifact":{"artifactId":"art_0123abcd","version":1,"entry":"  "}}`, ""), wantErr: true, wantMsg: "entry 为空"},

		// —— edges ——
		{name: "edge id 缺失", raw: bdDoc(bdCardNode("n1"), `{"from":"n1","to":"n1"}`), wantErr: true, wantMsg: "edges[0].id 为空"},
		{name: "edge id 重复", raw: bdDoc(bdCardNode("n1"), `{"id":"e1","from":"n1","to":"n1"},{"id":"e1","from":"n1","to":"n1"}`), wantErr: true, wantMsg: `"e1" 与前面的连线重复`},
		{name: "edge.from 缺失", raw: bdDoc(bdCardNode("n1"), `{"id":"e1","to":"n1"}`), wantErr: true, wantMsg: "edges[0].from 为空"},
		{name: "edge.to 是空白", raw: bdDoc(bdCardNode("n1"), `{"id":"e1","from":"n1","to":" "}`), wantErr: true, wantMsg: "edges[0].to 为空"},
		{name: "edge.from 悬空", raw: bdDoc(bdCardNode("n1"), `{"id":"e1","from":"ghost","to":"n1"}`), wantErr: true, wantMsg: `引用了不存在的节点 id "ghost"`},
		{name: "edge.to 悬空", raw: bdDoc(bdCardNode("n1"), `{"id":"e1","from":"n1","to":"ghost"}`), wantErr: true, wantMsg: `引用了不存在的节点 id "ghost"`},
		{name: "空白板上没有 edge 可连", raw: bdDoc("", `{"id":"e1","from":"a","to":"b"}`), wantErr: true, wantMsg: "引用了不存在的节点 id"},
		{name: "edges 是对象", raw: `{"schema":1,"nodes":[],"edges":{}}`, wantErr: true, wantMsg: "结构不合法"},

		// —— fail closed：未知字段 ——
		{name: "顶层未知字段", raw: `{"schema":1,"nodes":[],"frames":[]}`, wantErr: true, wantMsg: `unknown field "frames"`},
		{name: "node 未知字段", raw: bdDoc(`{"id":"n1","kind":"card","frame":`+bdFrameOK+`,"radius":8}`, ""), wantErr: true, wantMsg: `unknown field "radius"`},
		{name: "edge 带旧白板的 type=arrow", raw: bdDoc(bdCardNode("n1"), `{"id":"e1","from":"n1","to":"n1","type":"arrow"}`), wantErr: true, wantMsg: `unknown field "type"`},

		// —— 尾随数据 ——
		{name: "两个 JSON 值", raw: bdDoc("", "") + `{"schema":1,"nodes":[]}`, wantErr: true, wantMsg: "尾随数据"},
		{name: "JSON 后面跟着垃圾", raw: bdDoc("", "") + "garbage", wantErr: true, wantMsg: "尾随数据"},
		{name: "JSON 后面跟着一个逗号", raw: bdDoc("", "") + ",", wantErr: true, wantMsg: "尾随数据"},
		{name: "尾随换行与空白合法", raw: bdDoc("", "") + "\n\n  \n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBoardDoc([]byte(tc.raw))
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("应当放过，却报错: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("应当拒绝，却通过了: %s", tc.raw)
			}
			// 所有拒绝都必须是 ErrBoardInvalid：调用方按它翻 BAD_REQUEST。
			if !errors.Is(err, ErrBoardInvalid) {
				t.Fatalf("错误必须包住 ErrBoardInvalid（调用方按它翻 BAD_REQUEST）: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("错误理由不对\n  想要包含: %s\n  实际错误: %v", tc.wantMsg, err)
			}
		})
	}
}

// TestValidateBoardDocSizeLimit 4 MiB 边界：**恰好** 4 MiB 合法，多一个字节就拒。
//
// 为什么卡在字节而不是节点数：文档是整份重写的（一次保存 = 一次哈希 + 一次快照），
// 成本由字节决定。边界取闭区间（≤ boardMaxBytes）与 whiteboard 一致，避免"刚好压线
// 的文件在不同实现下结论相反"。
func TestValidateBoardDocSizeLimit(t *testing.T) {
	const skeleton = `{"schema":1,"title":"","nodes":[]}`
	pad := boardMaxBytes - len(skeleton)
	at := `{"schema":1,"title":"` + strings.Repeat("a", pad) + `","nodes":[]}`
	if len(at) != boardMaxBytes {
		t.Fatalf("构造失败：%d 字节，want %d", len(at), boardMaxBytes)
	}
	if err := ValidateBoardDoc([]byte(at)); err != nil {
		t.Fatalf("恰好 %d 字节必须合法（边界是闭区间）: %v", boardMaxBytes, err)
	}

	over := `{"schema":1,"title":"` + strings.Repeat("a", pad+1) + `","nodes":[]}`
	err := ValidateBoardDoc([]byte(over))
	if !errors.Is(err, ErrBoardInvalid) || !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("超 1 字节必须报体积错误，实际: %v", err)
	}
}

// TestValidateBoardDocDoesNotMutate 校验器是只读的：入参字节与"能不能再解一次"都不变。
//
// 这不是洁癖：bridge 先校验、再把**同一份**字节写盘，任何一次改写都会让"校验的字节"
// 与"发布的字节"不是同一份。
func TestValidateBoardDocDoesNotMutate(t *testing.T) {
	raw := []byte(bdDoc(bdArtifactNode("n-art"), `{"id":"e1","from":"n-art","to":"n-art"}`))
	before := string(raw)
	if err := ValidateBoardDoc(raw); err != nil {
		t.Fatalf("样例应当合法: %v", err)
	}
	if string(raw) != before {
		t.Fatal("校验器不得修改入参字节")
	}
	if err := ValidateBoardDoc(raw); err != nil {
		t.Fatalf("同一份字节必须能重复校验（幂等）: %v", err)
	}
}

// TestBoardArtifactRefVersionZeroRoundTrip P0-4：0 = follow latest 必须原样往返。
//
// 只钉校验不够：save 走原始字节，但 board_apply / 工具侧是 decode → 改 → 重编码。
// 若重编码把 0 当成"没填"丢掉（omitempty），文档就从"跟随最新"退化成"缺引用"，
// 前端只能按坏文档处理。所以这里钉住 re-marshal 后**显式**带 version:0。
func TestBoardArtifactRefVersionZeroRoundTrip(t *testing.T) {
	raw := []byte(bdDoc(`{"id":"n1","kind":"artifact","frame":`+bdFrameOK+
		`,"artifact":{"artifactId":"art_1","version":0,"entry":"index.html"}}`, ""))
	if err := ValidateBoardDoc(raw); err != nil {
		t.Fatalf("version=0（跟随最新）必须合法: %v", err)
	}
	var doc BoardDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	ref := doc.Nodes[0].Artifact
	if ref == nil || ref.Version != 0 {
		t.Fatalf("0 必须被读成 0（不能当成缺省丢掉）: %+v", ref)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("重编码失败: %v", err)
	}
	if !bytes.Contains(out, []byte(`"version":0`)) {
		t.Fatalf("重编码必须显式带 version:0（omitempty 会把它吞掉）: %s", out)
	}
	if err := ValidateBoardDoc(out); err != nil {
		t.Fatalf("重编码后的文档必须仍然合法: %v", err)
	}
}

func TestInferTypeBoard(t *testing.T) {
	cases := []struct {
		entry string
		want  string
	}{
		{"artifacts/board/board.json", TypeBoard},
		{"artifacts/board/Board.JSON", TypeBoard}, // 大小写不敏感（文件系统可能保留用户写法）
		{"board.json", TypeBoard},
		{`artifacts\board\board.json`, TypeBoard},           // 反斜杠归一化
		{"artifacts/board/data.json", TypeHTML},             // 其它 .json 仍走默认 html（既有行为）
		{"artifacts/board/whiteboard.json", TypeWhiteboard}, // 白板仍是白板（兼容不改）
		{"artifacts/board/board.json.bak", TypeHTML},        // 只有整名相等才算
		{"artifacts/board/my-board.json", TypeHTML},
		{"artifacts/board/index.html", TypeHTML},
		{"artifacts/board/notes.md", TypeMarkdown},
		{"", TypeHTML},
	}
	for _, tc := range cases {
		if got := InferType(tc.entry); got != tc.want {
			t.Fatalf("InferType(%q) = %q，want %q", tc.entry, got, tc.want)
		}
	}
}

func TestValidTypeBoard(t *testing.T) {
	if !ValidType(TypeBoard) {
		t.Fatal("ValidType(board) 应为 true（否则 publish 会以「type 不在枚举内」拒绝）")
	}
	if TypeBoard == TypeWhiteboard {
		t.Fatal("board 与 whiteboard 必须是两个类型：前者是版本化文档，后者是 Slice 1 兼容场景")
	}
	// 既有类型不能因为加枚举而失效。
	for _, typ := range []string{TypeHTML, TypeMarkdown, TypeSVG, TypePDF, TypeSlides, TypeDesign, TypeReact, TypeWhiteboard} {
		if !ValidType(typ) {
			t.Fatalf("ValidType(%q) 应为 true", typ)
		}
	}
	if ValidType("board2") || ValidType("") {
		t.Fatal("枚举之外的 type 必须为 false")
	}
}

func TestIsBoardEntry(t *testing.T) {
	cases := []struct {
		entry string
		want  bool
	}{
		{"artifacts/board/board.json", true},
		{"artifacts/board/BOARD.json", true},
		{`artifacts\board\board.json`, true},
		{"board.json", true},
		{"artifacts/board/index.html", false},
		{"artifacts/board/board.json.tmp", false},
		{"artifacts/board/my-board.json", false},
		{"artifacts/board/whiteboard.json", false}, // 白板入口不是 Board 入口
		{"", false},
		{".", false},
	}
	for _, tc := range cases {
		if got := IsBoardEntry(tc.entry); got != tc.want {
			t.Fatalf("IsBoardEntry(%q) = %v，want %v", tc.entry, got, tc.want)
		}
	}
}

func TestBoardRootFor(t *testing.T) {
	cases := []struct {
		entry string
		want  string
	}{
		{"artifacts/board/board.json", "artifacts/board"},
		{"artifacts/board/nested/board.json", "artifacts/board/nested"},
		{"board.json", ""},
		{`artifacts\board\board.json`, "artifacts/board"},
		{"./artifacts/board/board.json", "artifacts/board"},
		{"artifacts/board/../other/board.json", "artifacts/other"},
	}
	for _, tc := range cases {
		if got := BoardRootFor(tc.entry); got != tc.want {
			t.Fatalf("BoardRootFor(%q) = %q，want %q", tc.entry, got, tc.want)
		}
	}
}
