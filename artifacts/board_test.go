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
	"fmt"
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

// bdSchema2Doc 一份 schema 2 文档：nodes / groups 传的是**数组元素**（逗号连起来的
// 对象），空串 = 该字段缺省。
func bdSchema2Doc(nodes, groups string) string {
	s := `{"schema":2,"title":"画布","nodes":[` + nodes + `]`
	if groups != "" {
		s += `,"groups":[` + groups + `]`
	}
	return s + `}`
}

// bdArtifactNode2 artifact 节点，extraRef 拼进 artifact 对象（viewport / label），
// extraNode 拼进节点对象（variant）。
func bdArtifactNode2(id, extraRef, extraNode string) string {
	fields := []string{`"artifactId":"art_0123abcd"`, `"version":3`,
		`"entry":"artifacts/landing/index.html"`, `"display":"snapshot"`}
	if extraRef != "" {
		fields = append(fields, extraRef)
	}
	ref := "{" + strings.Join(fields, ",") + "}"
	node := `{"id":"` + id + `","kind":"artifact","frame":` + bdFrameOK + `,"artifact":` + ref
	if extraNode != "" {
		node += "," + extraNode
	}
	return node + "}"
}

// bdVariantNode 属于 vg1 的 artifact 节点，coords 是除 groupId 外的坐标
// （`"style":"warm"` / `"breakpoint":390` / 两者都给）；空串 = 只有 groupId（用来钉
// "坐标与轴不匹配"）。
func bdVariantNode(id, coords string) string {
	inner := `"groupId":"vg1"`
	if coords != "" {
		inner += "," + coords
	}
	return bdArtifactNode2(id, "", `"variant":{`+inner+`}`)
}

// bdGroupDoc 带 groups 的 schema 2 文档（groups / nodes 都是数组元素，空串 = 缺省）。
func bdGroupDoc(groups, nodes string) string {
	return bdSchema2Doc(nodes, groups)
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
		{name: "schema 是 1（旧板照读）", raw: `{"schema":1,"nodes":[]}`},
		{name: "schema 是 2", raw: `{"schema":2,"nodes":[]}`},
		{name: "schema 是 0", raw: `{"schema":0,"nodes":[]}`, wantErr: true, wantMsg: "board.schema = 0"},
		{name: "schema 是负数", raw: `{"schema":-2,"nodes":[]}`, wantErr: true, wantMsg: "board.schema = -2"},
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
		// schema 1 文档不许带 schema 2 字段：新客户端把 2 的字段写进 1 的文档，正是
		// "旧构建读新板"的坏形态 —— 用 v1 形状严格解码就会变成未知字段（fail closed）。
		{name: "schema 1 带 groups", raw: `{"schema":1,"nodes":[],"groups":[]}`, wantErr: true, wantMsg: `unknown field "groups"`},
		{name: "schema 1 节点带 artifact.viewport", raw: bdDoc(`{"id":"n1","kind":"artifact","frame":`+bdFrameOK+`,"artifact":{"artifactId":"art_1","version":1,"entry":"index.html","viewport":{"w":393,"h":852}}}`, ""), wantErr: true, wantMsg: `unknown field "viewport"`},
		{name: "schema 1 节点带 artifact.label", raw: bdDoc(`{"id":"n1","kind":"artifact","frame":`+bdFrameOK+`,"artifact":{"artifactId":"art_1","version":1,"entry":"index.html","label":"暖色"}}`, ""), wantErr: true, wantMsg: `unknown field "label"`},
		{name: "schema 1 节点带 variant", raw: bdDoc(`{"id":"n1","kind":"artifact","frame":`+bdFrameOK+`,"artifact":{"artifactId":"art_1","version":1,"entry":"index.html"},"variant":{"groupId":"vg"}}`, ""), wantErr: true, wantMsg: `unknown field "variant"`},
		{name: "schema 1 带 artifact.viewport = null（写了就不行）", raw: bdDoc(`{"id":"n1","kind":"artifact","frame":`+bdFrameOK+`,"artifact":{"artifactId":"art_1","version":1,"entry":"index.html","viewport":null}}`, ""), wantErr: true, wantMsg: `unknown field "viewport"`},

		// —— schema 2：节点视口规格（§2.2）——
		{name: "viewport 只有 w/h", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":852}`, ""), "")},
		{name: "viewport 全字段（手机整页）", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":852,"dpr":1,"fit":"responsive","capture":"full","scrollY":0}`, ""), "")},
		{name: "viewport dpr = 0 视为未填（按 capture 取缺省）", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":852,"dpr":0,"capture":"viewport"}`, ""), "")},
		{name: "viewport 桌面整页", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":1440,"h":900,"capture":"full","fit":"fit"}`, ""), "")},
		{name: "viewport w 小于下限", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":159,"h":852}`, ""), ""), wantErr: true, wantMsg: "必须是 160..4096"},
		{name: "viewport w 超过上限", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":4097,"h":852}`, ""), ""), wantErr: true, wantMsg: "必须是 160..4096"},
		{name: "viewport h 小于下限", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":119}`, ""), ""), wantErr: true, wantMsg: "必须是 120..8192"},
		{name: "viewport h 超过上限", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":8193}`, ""), ""), wantErr: true, wantMsg: "必须是 120..8192"},
		{name: "viewport w 不是整数（不裁剪，直接拒）", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393.5,"h":852}`, ""), ""), wantErr: true, wantMsg: "必须是 160..4096 的整数"},
		{name: "viewport 缺 w", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"h":852}`, ""), ""), wantErr: true, wantMsg: "必须是 160..4096"},
		{name: "viewport 是空对象（w/h 无法缺省）", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{}`, ""), ""), wantErr: true, wantMsg: "必须是 160..4096"},
		{name: "viewport dpr 超范围", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":852,"dpr":4}`, ""), ""), wantErr: true, wantMsg: "只支持 1|2|3"},
		{name: "viewport dpr 是小数", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":852,"dpr":1.5}`, ""), ""), wantErr: true, wantMsg: "结构不合法"},
		{name: "viewport fit 未知", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":852,"fit":"cover"}`, ""), ""), wantErr: true, wantMsg: "只支持 responsive|fit|fill"},
		{name: "viewport capture 未知", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":852,"capture":"screen"}`, ""), ""), wantErr: true, wantMsg: "只支持 full|viewport"},
		{name: "viewport scrollY 是负数", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":852,"scrollY":-1}`, ""), ""), wantErr: true, wantMsg: "scrollY"},
		{name: "viewport 里有未知字段", raw: bdSchema2Doc(bdArtifactNode2("n1", `"viewport":{"w":393,"h":852,"zoom":2}`, ""), ""), wantErr: true, wantMsg: `unknown field "zoom"`},

		// —— schema 2：artifact.label（§2.3）——
		{name: "label 是空串", raw: bdSchema2Doc(bdArtifactNode2("n1", `"label":""`, ""), "")},
		{name: "label 80 个字符", raw: bdSchema2Doc(bdArtifactNode2("n1", `"label":"`+strings.Repeat("暖", boardMaxLabelRunes)+`"`, ""), "")},
		{name: "label 81 个字符", raw: bdSchema2Doc(bdArtifactNode2("n1", `"label":"`+strings.Repeat("暖", boardMaxLabelRunes+1)+`"`, ""), ""), wantErr: true, wantMsg: "超过上限 80"},

		// —— schema 2：groups 一致性（§2.3 规则 1-8）——
		{name: "一个空的风格组（刚建组，还没落成员）", raw: bdSchema2Doc("", `{"id":"vg1","title":"首页 · 风格","axis":"style","members":[]}`)},
		{name: "风格组 + 两个成员", raw: bdGroupDoc(`{"id":"vg1","axis":"style","members":["n1","n2"]}`,
			bdVariantNode("n1", `"style":"warm"`)+","+bdVariantNode("n2", `"style":"cool"`))},
		{name: "断点组", raw: bdGroupDoc(`{"id":"vg1","axis":"breakpoint","members":["n1","n2"]}`,
			bdVariantNode("n1", `"breakpoint":390`)+","+bdVariantNode("n2", `"breakpoint":768`))},
		{name: "矩阵组（一个组两个坐标）", raw: bdGroupDoc(`{"id":"vg1","axis":"matrix","layout":{"mode":"matrix","gap":24},"members":["n1","n2"]}`,
			bdVariantNode("n1", `"style":"warm","breakpoint":390`)+","+bdVariantNode("n2", `"style":"cool","breakpoint":768`))},
		{name: "组带 base 引用", raw: bdGroupDoc(`{"id":"vg1","axis":"style","base":{"artifactId":"art_1","version":7,"entry":"index.html","viewport":{"w":393,"h":852}},"members":["n1"]}`,
			bdVariantNode("n1", `"style":"warm"`))},
		{name: "members 里是悬空 id", raw: bdGroupDoc(`{"id":"vg1","axis":"style","members":["n1","ghost"]}`,
			bdVariantNode("n1", `"style":"warm"`)), wantErr: true, wantMsg: "悬空成员"},
		{name: "组 id 重复", raw: bdGroupDoc(`{"id":"vg1","axis":"style","members":[]},{"id":"vg1","axis":"style","members":[]}`, ""), wantErr: true, wantMsg: "与前面的组重复"},
		{name: "组 id 为空", raw: bdGroupDoc(`{"id":"  ","axis":"style","members":[]}`, ""), wantErr: true, wantMsg: "groups[0].id 为空"},
		{name: "组成员重复登记", raw: bdGroupDoc(`{"id":"vg1","axis":"style","members":["n1","n1"]}`,
			bdVariantNode("n1", `"style":"warm"`)), wantErr: true, wantMsg: "重复"},
		{name: "同一节点属于两个组", raw: bdGroupDoc(`{"id":"vg1","axis":"style","members":["n1"]},{"id":"vg2","axis":"style","members":["n1"]}`,
			bdVariantNode("n1", `"style":"warm"`)), wantErr: true, wantMsg: "同时属于"},
		{name: "幽灵分组（variant 指向不存在的组）", raw: bdSchema2Doc(bdArtifactNode2("n1", "", `"variant":{"groupId":"vg_ghost","style":"warm"}`), ""), wantErr: true, wantMsg: "幽灵分组"},
		{name: "幽灵变体（有 variant 但不在 members 里）", raw: bdGroupDoc(`{"id":"vg1","axis":"style","members":[]}`,
			bdVariantNode("n1", `"style":"warm"`)), wantErr: true, wantMsg: "幽灵变体"},
		{name: "variant.groupId 为空", raw: bdSchema2Doc(bdArtifactNode2("n1", "", `"variant":{"style":"warm"}`), ""), wantErr: true, wantMsg: "variant.groupId 为空"},
		{name: "组里成员缺坐标（axis=style）", raw: bdGroupDoc(`{"id":"vg1","axis":"style","members":["n1"]}`,
			bdVariantNode("n1", "")), wantErr: true, wantMsg: "坐标与轴不匹配"},
		{name: "style 组里出现 breakpoint", raw: bdGroupDoc(`{"id":"vg1","axis":"style","members":["n1"]}`,
			bdVariantNode("n1", `"style":"warm","breakpoint":390`)), wantErr: true, wantMsg: "坐标与轴不匹配"},
		{name: "breakpoint 组里出现 style", raw: bdGroupDoc(`{"id":"vg1","axis":"breakpoint","members":["n1"]}`,
			bdVariantNode("n1", `"style":"warm","breakpoint":390`)), wantErr: true, wantMsg: "坐标与轴不匹配"},
		{name: "breakpoint 组的成员缺断点", raw: bdGroupDoc(`{"id":"vg1","axis":"breakpoint","members":["n1"]}`,
			bdVariantNode("n1", "")), wantErr: true, wantMsg: "必须是 > 0 的整数"},
		{name: "matrix 组成员缺一个坐标", raw: bdGroupDoc(`{"id":"vg1","axis":"matrix","layout":{"mode":"matrix"},"members":["n1"]}`,
			bdVariantNode("n1", `"style":"warm"`)), wantErr: true, wantMsg: "style 与 > 0 的 breakpoint 都要有"},
		{name: "breakpoint 是负数", raw: bdGroupDoc(`{"id":"vg1","axis":"breakpoint","members":["n1"]}`,
			bdVariantNode("n1", `"breakpoint":-1`)), wantErr: true, wantMsg: "不能为负"},
		{name: "style 超 40 字符", raw: bdGroupDoc(`{"id":"vg1","axis":"style","members":["n1"]}`,
			bdVariantNode("n1", `"style":"`+strings.Repeat("w", boardMaxStyleRunes+1)+`"`)), wantErr: true, wantMsg: "超过上限 40"},
		{name: "axis 未知", raw: bdGroupDoc(`{"id":"vg1","axis":"density","members":[]}`, ""), wantErr: true, wantMsg: "axis = \"density\" 不认识"},
		{name: "axis=style 但 layout.mode=matrix", raw: bdGroupDoc(`{"id":"vg1","axis":"style","layout":{"mode":"matrix"},"members":[]}`, ""), wantErr: true, wantMsg: "只允许与 axis = matrix 同时出现"},
		{name: "axis=matrix 但 layout.mode=row", raw: bdGroupDoc(`{"id":"vg1","axis":"matrix","layout":{"mode":"row"},"members":[]}`, ""), wantErr: true, wantMsg: "layout.mode 必须是 matrix"},
		{name: "layout.gap 超上限", raw: bdGroupDoc(`{"id":"vg1","axis":"style","layout":{"mode":"row","gap":201},"members":[]}`, ""), wantErr: true, wantMsg: "0..200"},
		{name: "layout.mode 未知", raw: bdGroupDoc(`{"id":"vg1","axis":"style","layout":{"mode":"grid"},"members":[]}`, ""), wantErr: true, wantMsg: "layout.mode = \"grid\" 不认识"},
		{name: "组的 base 非法（负版本）", raw: bdGroupDoc(`{"id":"vg1","axis":"style","base":{"artifactId":"art_1","version":-1,"entry":"index.html"},"members":[]}`, ""), wantErr: true, wantMsg: "不能为负"},
		{name: "组的 base 视口超范围", raw: bdGroupDoc(`{"id":"vg1","axis":"style","base":{"artifactId":"art_1","version":1,"entry":"index.html","viewport":{"w":9000,"h":852}},"members":[]}`, ""), wantErr: true, wantMsg: "base.viewport.w"},
		{name: "groups 是对象", raw: `{"schema":2,"nodes":[],"groups":{}}`, wantErr: true, wantMsg: "结构不合法"},
		{name: "element 节点带 variant", raw: bdGroupDoc(`{"id":"vg1","axis":"style","members":["n1"]}`,
			`{"id":"n1","kind":"card","frame":`+bdFrameOK+`,"variant":{"groupId":"vg1","style":"warm"}}`), wantErr: true, wantMsg: "只能出现在 artifact 节点上"},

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

// ——————————————————— schema 1 / 2 → 3（计划 §2.10 / §4.10，契约 §2） ———————————————————

// bdSchema2FullDoc 一份"用到了 schema 2 全部新字段"的文档（视口 + 标签 + 变体组）。
//
// 这份样例同时是 TS 侧 lib/board.ts 的 wire 样例（字段名一字不差）：两边任何一边把
// 字段名改了，另一边的测试就该红。
// bdDocJSON 文档的规范字节：比较"语义相同"用它而不是 reflect.DeepEqual ——
// 空数组与缺省在 JSON 里是两种写法、同一种语义（omitempty 会把 [] 省掉）。
func bdDocJSON(t *testing.T, doc BoardDoc) []byte {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	return b
}

func bdSchema2FullDoc() string {
	return `{"schema":2,"title":"首页风格探索","subtitle":"2026-11-23 · 3 风格 × 手机",` +
		`"viewport":{"x":120,"y":80,"k":1},"nodes":[` +
		`{"id":"n_7f3a1c","kind":"artifact","frame":{"x":0,"y":0,"w":236,"h":3000},` +
		`"artifact":{"artifactId":"art_1a2b3c4d","version":7,"entry":"artifacts/landing/index.html",` +
		`"viewport":{"w":393,"h":852,"dpr":1,"fit":"responsive","capture":"full"},` +
		`"display":"snapshot","label":"暖色 · 卡片流"},` +
		`"variant":{"groupId":"vg_home","style":"warm"}},` +
		`{"id":"n_9b2e04","kind":"artifact","frame":{"x":260,"y":0,"w":236,"h":3000},` +
		`"artifact":{"artifactId":"art_5c6d7e8f","version":0,"entry":"artifacts/landing-v2/index.html",` +
		`"viewport":{"w":393,"h":852,"dpr":1,"fit":"responsive","capture":"full"},` +
		`"label":"冷色 · 大图"},"variant":{"groupId":"vg_home","style":"cool"}}],` +
		`"groups":[{"id":"vg_home","title":"首页 · 风格","axis":"style",` +
		`"layout":{"mode":"row","gap":24},` +
		`"base":{"artifactId":"art_1a2b3c4d","version":7,"entry":"artifacts/landing/index.html",` +
		`"viewport":{"w":393,"h":852,"dpr":1,"fit":"responsive","capture":"full"}},` +
		`"members":["n_7f3a1c","n_9b2e04"]}],"edges":[]}`
}

// TestBoardSchema1RoundTrip schema 1 板：能读、能升、内容零变化，写出去是当前 schema（3）。
//
// 这条钉的是"旧板打开无差异"（P0 验收标准里的渲染 diff 为空）在数据层的等价物：
// 升级只能动 schema 这个数字，任何节点/边/画布视口的内容都必须一模一样。
func TestBoardSchema1RoundTrip(t *testing.T) {
	raw := []byte(bdDoc(bdArtifactNode("n-art")+","+bdCardNode("n-card"),
		`{"id":"e1","from":"n-art","to":"n-card","label":"说明","dashed":true}`))

	if err := ValidateBoardDoc(raw); err != nil {
		t.Fatalf("schema 1 必须仍然合法（旧板照读）: %v", err)
	}
	if schema, err := BoardDocSchema(raw); err != nil || schema != BoardSchemaLegacy {
		t.Fatalf("BoardDocSchema = %d, %v，want 1", schema, err)
	}

	doc, err := DecodeBoardDoc(raw)
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	// 内存里已经升级成当前 schema：groups/comments 为空、节点视口/标签/坐标缺省。
	if doc.Schema != BoardSchema {
		t.Fatalf("解码后 schema = %d，want %d（内存升级）", doc.Schema, BoardSchema)
	}
	if doc.Groups != nil {
		t.Fatalf("schema 1 升级后 Groups 必须是 nil: %+v", doc.Groups)
	}
	if doc.Comments != nil {
		t.Fatalf("schema 1 升级后 Comments 必须是 nil: %+v", doc.Comments)
	}
	if ref := doc.Nodes[0].Artifact; ref == nil || ref.Viewport != nil || ref.Label != "" {
		t.Fatalf("schema 1 的引用不该凭空长出 viewport/label: %+v", ref)
	}

	// 写盘字节：当前 schema，且内容与原文档逐字段相同。
	out, err := BoardDocToCurrentSchema(raw)
	if err != nil {
		t.Fatalf("升级失败: %v", err)
	}
	if schema, err := BoardDocSchema(out); err != nil || schema != BoardSchema {
		t.Fatalf("升级后 schema = %d, %v，want %d", schema, err, BoardSchema)
	}
	upgraded, err := DecodeBoardDoc(out)
	if err != nil {
		t.Fatalf("升级后的文档必须合法: %v", err)
	}
	if !bytes.Equal(bdDocJSON(t, doc), bdDocJSON(t, upgraded)) {
		t.Fatalf("升级只能改 schema 这一个值\nschema1: %s\n升级后: %s",
			bdDocJSON(t, doc), bdDocJSON(t, upgraded))
	}

	// 已是当前 schema 的输入**原样返回**：保存一份没变的文档不该产生假 diff。
	again, err := BoardDocToCurrentSchema(out)
	if err != nil {
		t.Fatalf("二次升级失败: %v", err)
	}
	if !bytes.Equal(again, out) {
		t.Fatalf("当前 schema 输入必须原样返回（不重编码）:\n%s\nvs\n%s", again, out)
	}
}

// TestBoardSchema2RoundTrip schema 2 全字段（旧板）：能读、内存升到 3、重编码不丢语义。
func TestBoardSchema2RoundTrip(t *testing.T) {
	raw := []byte(bdSchema2FullDoc())
	if err := ValidateBoardDoc(raw); err != nil {
		t.Fatalf("样例应当合法（schema 2 是旧板，仍要能读）: %v", err)
	}
	// BoardDocSchema 报的是**源字节**的版本（2），不是内存归一后的版本。
	if schema, err := BoardDocSchema(raw); err != nil || schema != boardSchemaGroups {
		t.Fatalf("BoardDocSchema = %d, %v，want %d（源字节版本）", schema, err, boardSchemaGroups)
	}
	doc, err := DecodeBoardDoc(raw)
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if doc.Schema != BoardSchema {
		t.Fatalf("解码后 schema = %d，want %d（内存归一）", doc.Schema, BoardSchema)
	}
	if doc.Comments != nil {
		t.Fatalf("schema 2 板不该凭空长出 comments: %+v", doc.Comments)
	}
	ref := doc.Nodes[0].Artifact
	if ref == nil || ref.Viewport == nil || ref.Label != "暖色 · 卡片流" {
		t.Fatalf("viewport/label 没有解出来: %+v", ref)
	}
	if ref.Viewport.W != 393 || ref.Viewport.H != 852 || ref.Viewport.DPR != 1 ||
		ref.Viewport.Fit != "responsive" || ref.Viewport.Capture != "full" {
		t.Fatalf("viewport 字段解错: %+v", ref.Viewport)
	}
	if doc.Nodes[0].Variant == nil || doc.Nodes[0].Variant.GroupID != "vg_home" ||
		doc.Nodes[0].Variant.Style != "warm" || doc.Nodes[0].Variant.Breakpoint != 0 {
		t.Fatalf("variant 解错: %+v", doc.Nodes[0].Variant)
	}
	if len(doc.Groups) != 1 || doc.Groups[0].Axis != "style" || doc.Groups[0].Layout == nil ||
		doc.Groups[0].Layout.Mode != "row" || doc.Groups[0].Layout.Gap != 24 ||
		doc.Groups[0].Base == nil || doc.Groups[0].Base.Version != 7 {
		t.Fatalf("groups 解错: %+v", doc.Groups)
	}
	if len(doc.Groups[0].Members) != 2 {
		t.Fatalf("members 解错: %+v", doc.Groups[0].Members)
	}

	// 重编码（board_apply / 存盘都会走到）必须仍然合法，且再解一次语义相同。
	b, merr := json.Marshal(doc)
	if merr != nil {
		t.Fatalf("重编码失败: %v", merr)
	}
	if err := ValidateBoardDoc(b); err != nil {
		t.Fatalf("重编码后必须仍然合法: %v\n%s", err, b)
	}
	doc2, err := DecodeBoardDoc(b)
	if err != nil {
		t.Fatalf("再解码失败: %v", err)
	}
	if !bytes.Equal(bdDocJSON(t, doc), bdDocJSON(t, doc2)) {
		t.Fatalf("重编码往返丢语义\nbefore: %s\nafter:  %s", bdDocJSON(t, doc), bdDocJSON(t, doc2))
	}
}

// TestBoardSchema2UpgradesToSchema3 schema 2 → 3 的写盘升级：只改 schema 这个数字。
//
// 这条钉的是「升级路径必须显式设置 doc.Schema」那个坑：如果只把常量改成 3，而升级
// 分支把解码出来的 doc（Schema 仍是 2）重编码出去，保存一次旧板还是 schema 2 ——
// 界面上"已升级"的提示与磁盘上的字节就对不上了。
func TestBoardSchema2UpgradesToSchema3(t *testing.T) {
	raw := []byte(bdSchema2FullDoc())
	out, err := BoardDocToCurrentSchema(raw)
	if err != nil {
		t.Fatalf("schema 2 升级失败: %v", err)
	}
	if schema, serr := BoardDocSchema(out); serr != nil || schema != BoardSchema {
		t.Fatalf("升级后 schema = %d, %v，want %d", schema, serr, BoardSchema)
	}
	before, err := DecodeBoardDoc(raw)
	if err != nil {
		t.Fatalf("解码原文档失败: %v", err)
	}
	after, err := DecodeBoardDoc(out)
	if err != nil {
		t.Fatalf("解码升级文档失败: %v", err)
	}
	if !bytes.Equal(bdDocJSON(t, before), bdDocJSON(t, after)) {
		t.Fatalf("schema 2 → 3 只能改 schema 这一个值\nbefore: %s\nafter:  %s",
			bdDocJSON(t, before), bdDocJSON(t, after))
	}
	// 幂等：升级后的字节再走一次必须原样返回。
	again, err := BoardDocToCurrentSchema(out)
	if err != nil {
		t.Fatalf("二次升级失败: %v", err)
	}
	if !bytes.Equal(again, out) {
		t.Fatalf("已是当前 schema 必须原样返回:\n%s\nvs\n%s", again, out)
	}
}

// TestBoardSchema2RejectsComments schema < 3 的文档里出现 comments 必须拒绝。
//
// schema 2 与 schema 3 共用 BoardDoc 解码，comments 是**已知**字段 —— 不单独探头部
// 字段的话，一份"声明自己是 2、内容却是 3"的文档会静默通过（正是最该拦下的形态）。
// 空数组与 null 一样要拒：判据是"键存在"，不是"值非空"。
func TestBoardSchema2RejectsComments(t *testing.T) {
	comment := `{"id":"c1","x":10,"y":20,"body":"这里再紧一点","createdAt":1700000000000}`
	for _, tc := range []struct{ name, raw string }{
		{name: "schema 2 带一条评论", raw: `{"schema":2,"nodes":[],"comments":[` + comment + `]}`},
		{name: "schema 2 带空 comments 数组", raw: `{"schema":2,"nodes":[],"comments":[]}`},
		{name: "schema 2 带 comments = null", raw: `{"schema":2,"nodes":[],"comments":null}`},
		{name: "schema 1 带 comments（未知字段）", raw: `{"schema":1,"nodes":[],"comments":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBoardDoc([]byte(tc.raw))
			if err == nil {
				t.Fatalf("必须拒绝: %s", tc.raw)
			}
			if !errors.Is(err, ErrBoardInvalid) {
				t.Fatalf("必须是 ErrBoardInvalid（不是 schema newer）: %v", err)
			}
			if _, derr := DecodeBoardDoc([]byte(tc.raw)); !errors.Is(derr, ErrBoardInvalid) {
				t.Fatalf("DecodeBoardDoc 也要拒: %v", derr)
			}
			if out, uerr := BoardDocToCurrentSchema([]byte(tc.raw)); uerr == nil || out != nil {
				t.Fatalf("升级写盘绝不能收下: %q, %v", out, uerr)
			}
		})
	}
}

// TestBoardSchema3Comments schema 3 评论：读 → 写 → 再读，字段一字不差。
func TestBoardSchema3Comments(t *testing.T) {
	raw := []byte(`{"schema":3,"title":"评审","nodes":[],"comments":[` +
		`{"id":"c_1","x":120.5,"y":-40,"body":"这里留白太多","author":"阿珂","createdAt":1700000000000},` +
		`{"id":"c_2","x":0,"y":0,"body":"已改","createdAt":1700000000001,"resolvedAt":1700000000002}]}`)
	if err := ValidateBoardDoc(raw); err != nil {
		t.Fatalf("样例应当合法: %v", err)
	}
	doc, err := DecodeBoardDoc(raw)
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if doc.Schema != BoardSchema || len(doc.Comments) != 2 {
		t.Fatalf("解码结果不对: schema=%d comments=%+v", doc.Schema, doc.Comments)
	}
	c := doc.Comments[0]
	if c.ID != "c_1" || c.X != 120.5 || c.Y != -40 || c.Body != "这里留白太多" ||
		c.Author != "阿珂" || c.CreatedAt != 1700000000000 || c.ResolvedAt != nil {
		t.Fatalf("第一条评论解错: %+v", c)
	}
	if doc.Comments[1].ResolvedAt == nil || *doc.Comments[1].ResolvedAt != 1700000000002 {
		t.Fatalf("resolvedAt 解错: %+v", doc.Comments[1].ResolvedAt)
	}
	// 当前 schema 输入原样返回（不重编码）：评论不会被重排/丢字段。
	if out, uerr := BoardDocToCurrentSchema(raw); uerr != nil || !bytes.Equal(out, raw) {
		t.Fatalf("schema 3 输入必须原样返回: %v\n%s", uerr, out)
	}
}

// TestBoardSchema3OmitsEmptyComments 空 comments 不写进字节：删掉最后一条评论后，
// 文档必须与"从来没有评论"逐字节相同（契约 §2.2 空数组归一化）。
func TestBoardSchema3OmitsEmptyComments(t *testing.T) {
	raw := []byte(`{"schema":3,"nodes":[],"comments":[]}`)
	if err := ValidateBoardDoc(raw); err != nil {
		t.Fatalf("空 comments 数组是合法的: %v", err)
	}
	doc, err := DecodeBoardDoc(raw)
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if doc.Comments != nil {
		t.Fatalf("空数组必须归一化成 nil: %#v", doc.Comments)
	}
	out, merr := json.Marshal(doc)
	if merr != nil {
		t.Fatalf("序列化失败: %v", merr)
	}
	if bytes.Contains(out, []byte(`"comments"`)) {
		t.Fatalf("空 comments 不该写进字节: %s", out)
	}
}

// TestBoardCommentsValidation 评论字段的每一条限制都要能单独触发（契约 §2.2）。
//
// 判据是"错在哪一条"而不是"有没有报错"：模型/前端要根据错误串知道该改哪个字段，
// 所以每条都断言 wantMsg。
func TestBoardCommentsValidation(t *testing.T) {
	// bdCommentDoc 用给定的 comments 数组元素拼一份 schema 3 文档。
	bdCommentDoc := func(items string) string {
		return `{"schema":3,"nodes":[],"comments":[` + items + `]}`
	}
	// okComment 一条合法评论，字段用参数覆盖（空串 = 用缺省）。
	okComment := func(id, body string, extra string) string {
		out := `{"id":"` + id + `","x":12,"y":34,"body":"` + body + `","createdAt":1700000000000`
		if extra != "" {
			out += "," + extra
		}
		return out + `}`
	}
	many := make([]string, 0, boardMaxComments+1)
	for i := 0; i <= boardMaxComments; i++ {
		many = append(many, okComment(fmt.Sprintf("c_%d", i), "正文", ""))
	}

	cases := []struct {
		name    string
		raw     string
		wantErr bool
		wantMsg string
	}{
		{name: "合法：一条最小评论", raw: bdCommentDoc(okComment("c1", "这里再紧一点", ""))},
		{name: "合法：带作者与解决时间", raw: bdCommentDoc(okComment("c_1", "已改", `"author":"阿珂","resolvedAt":1700000000001`))},
		{name: "合法：body 恰好 2000 字符", raw: bdCommentDoc(okComment("c1", strings.Repeat("字", boardMaxCommentBodyRunes), ""))},
		{name: "合法：author 恰好 80 字符", raw: bdCommentDoc(okComment("c1", "正文", `"author":"`+strings.Repeat("a", boardMaxCommentAuthorRunes)+`"`))},
		{name: "合法：id 恰好 64 字符", raw: bdCommentDoc(okComment(strings.Repeat("a", boardMaxCommentIDLen), "正文", ""))},
		{name: "合法：坐标取上界 1e7", raw: bdCommentDoc(`{"id":"c1","x":1e7,"y":-1e7,"body":"正文","createdAt":1}`)},
		{name: "合法：恰好 200 条", raw: bdCommentDoc(strings.Join(many[:boardMaxComments], ","))},
		{name: "合法：nodeId 指向已删除的节点（悬空锚点不拦）", raw: bdCommentDoc(okComment("c1", "正文", `"nodeId":"n_gone"`))},

		{name: "id 为空", raw: bdCommentDoc(okComment("", "正文", "")), wantErr: true, wantMsg: "不合法（1..64"},
		{name: "id 65 字符", raw: bdCommentDoc(okComment(strings.Repeat("a", boardMaxCommentIDLen+1), "正文", "")), wantErr: true, wantMsg: "不合法（1..64"},
		{name: "id 带空格", raw: bdCommentDoc(okComment("c 1", "正文", "")), wantErr: true, wantMsg: "不合法（1..64"},
		{name: "id 带中文", raw: bdCommentDoc(okComment("评论1", "正文", "")), wantErr: true, wantMsg: "不合法（1..64"},
		{name: "id 重复", raw: bdCommentDoc(okComment("c1", "正文", "") + "," + okComment("c1", "另一条", "")), wantErr: true, wantMsg: "重复"},
		{name: "坐标超上限", raw: bdCommentDoc(`{"id":"c1","x":10000001,"y":0,"body":"正文","createdAt":1}`), wantErr: true, wantMsg: "钉点坐标非法"},
		{name: "坐标缺省（0 也是合法值，但缺 x 是 0 —— 这里测的是 NaN 不可能出现在 JSON 里，改测 y 越界）", raw: bdCommentDoc(`{"id":"c1","x":0,"y":-10000001,"body":"正文","createdAt":1}`), wantErr: true, wantMsg: "钉点坐标非法"},
		{name: "body 为空", raw: bdCommentDoc(okComment("c1", "", "")), wantErr: true, wantMsg: "body 为空"},
		{name: "body 全是空白", raw: bdCommentDoc(okComment("c1", "   ", "")), wantErr: true, wantMsg: "body 为空"},
		{name: "body 2001 字符", raw: bdCommentDoc(okComment("c1", strings.Repeat("字", boardMaxCommentBodyRunes+1), "")), wantErr: true, wantMsg: "超过上限 2000"},
		{name: "author 81 字符", raw: bdCommentDoc(okComment("c1", "正文", `"author":"`+strings.Repeat("a", boardMaxCommentAuthorRunes+1)+`"`)), wantErr: true, wantMsg: "超过上限 80"},
		{name: "createdAt 缺省", raw: bdCommentDoc(`{"id":"c1","x":0,"y":0,"body":"正文"}`), wantErr: true, wantMsg: "createdAt = 0"},
		{name: "createdAt 负数", raw: bdCommentDoc(`{"id":"c1","x":0,"y":0,"body":"正文","createdAt":-1}`), wantErr: true, wantMsg: "createdAt = -1"},
		{name: "createdAt 不是整数", raw: bdCommentDoc(`{"id":"c1","x":0,"y":0,"body":"正文","createdAt":1.5}`), wantErr: true, wantMsg: "结构不合法"},
		{name: "resolvedAt 为 0", raw: bdCommentDoc(okComment("c1", "正文", `"resolvedAt":0`)), wantErr: true, wantMsg: "resolvedAt = 0"},
		{name: "comments 是对象", raw: `{"schema":3,"nodes":[],"comments":{}}`, wantErr: true, wantMsg: "结构不合法"},
		{name: "comments 里有 null", raw: `{"schema":3,"nodes":[],"comments":[null]}`, wantErr: true, wantMsg: "不合法（1..64"},
		{name: "201 条超上限", raw: bdCommentDoc(strings.Join(many, ",")), wantErr: true, wantMsg: "超过上限 200"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBoardDoc([]byte(tc.raw))
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("应当合法: %v\n%s", err, tc.raw)
				}
				return
			}
			if err == nil {
				t.Fatalf("必须拒绝: %s", tc.raw)
			}
			if !errors.Is(err, ErrBoardInvalid) {
				t.Fatalf("必须是 ErrBoardInvalid: %v", err)
			}
			if tc.wantMsg != "" && !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("错误串要提到 %q: %v", tc.wantMsg, err)
			}
		})
	}
}

// TestBoardSchema2DoesNotWriteEmptyGroups 空 groups 不写进字节（§2.10：少一个字段少一处
// 兼容坑）。空数组与缺省在语义上必须等价。
func TestBoardSchema2DoesNotWriteEmptyGroups(t *testing.T) {
	var doc BoardDoc
	if err := json.Unmarshal([]byte(`{"schema":2,"nodes":[],"groups":[]}`), &doc); err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	if bytes.Contains(out, []byte(`"groups"`)) {
		t.Fatalf("空 groups 不该写进字节: %s", out)
	}
	if err := ValidateBoardDoc(out); err != nil {
		t.Fatalf("写出的字节必须合法: %v", err)
	}
}

// TestBoardSchemaNewer 比本进程新的 schema 必须**单独**报错（计划 §4.6.5 / I6）。
//
// 两条都要钉：
//  1. 可区分（ErrBoardSchemaNewer，不是 ErrBoardInvalid）：修法是升级客户端，不是改
//     JSON —— bridge 据此回 BOARD_SCHEMA_NEWER，前端提示"这块板由更新版本创建"；
//  2. **不降级**：三条入口（校验/解码/升级写盘）都拒绝，绝不能把它写成当前 schema
//     （那会把新版本的字段静默删掉）。
func TestBoardSchemaNewer(t *testing.T) {
	for _, raw := range []string{
		`{"schema":4,"nodes":[]}`,
		`{"schema":99,"nodes":[],"whatever":true}`,
		// schema 4 带 comments：新版本字段我们完全不认识，必须按"太新"拒，而不是
		// 按"坏文档"拒 —— 用户要做的动作是升级客户端，不是改 JSON。
		`{"schema":4,"nodes":[],"comments":[{"id":"c1"}]}`,
	} {
		err := ValidateBoardDoc([]byte(raw))
		if err == nil {
			t.Fatalf("schema 比本进程新必须拒绝: %s", raw)
		}
		if !errors.Is(err, ErrBoardSchemaNewer) {
			t.Fatalf("必须包住 ErrBoardSchemaNewer（bridge 按它回 BOARD_SCHEMA_NEWER）: %v", err)
		}
		if errors.Is(err, ErrBoardInvalid) {
			t.Fatalf("不能同时算 ErrBoardInvalid（两者修法不同）: %v", err)
		}
		if !strings.Contains(err.Error(), "board.schema = ") || !strings.Contains(err.Error(), "更新版本") {
			t.Fatalf("错误串要说清版本与修法: %v", err)
		}
		if _, derr := DecodeBoardDoc([]byte(raw)); !errors.Is(derr, ErrBoardSchemaNewer) {
			t.Fatalf("DecodeBoardDoc 也要报 schema newer: %v", derr)
		}
		if _, serr := BoardDocSchema([]byte(raw)); !errors.Is(serr, ErrBoardSchemaNewer) {
			t.Fatalf("BoardDocSchema 也要报 schema newer: %v", serr)
		}
		if out, uerr := BoardDocToCurrentSchema([]byte(raw)); uerr == nil || out != nil {
			t.Fatalf("升级写盘绝不能收下更新的 schema（会静默丢字段）: %q, %v", out, uerr)
		}
	}
}

// TestBoardViewportFor 视口缺省值（计划 §2.2）：缺省是**约定**，不是实现细节。
//
// 尤其是 dpr 按 capture 分档这一条：整页默认 1x（9 张 1440×4000 的 2x 解码就是数百
// MB），首屏/live 默认 2x（要 Retina 清晰度）。用一个全局默认值做不到这件事。
func TestBoardViewportFor(t *testing.T) {
	frame := BoardFrame{X: 0, Y: 0, W: 236, H: 3000}
	ptr := func(v BoardViewportSpec) *BoardViewportSpec { return &v }

	cases := []struct {
		name string
		in   *BoardViewportSpec
		want BoardViewportSpec
	}{
		{
			// 旧板升级后的样子：等于 frame 尺寸、1x、responsive、整页。
			name: "viewport 缺省 = 等于 frame 尺寸",
			in:   nil,
			want: BoardViewportSpec{W: 236, H: 3000, DPR: 1, Fit: "responsive", Capture: "full"},
		},
		{
			name: "capture=full 时 dpr 缺省 1",
			in:   ptr(BoardViewportSpec{W: 393, H: 852}),
			want: BoardViewportSpec{W: 393, H: 852, DPR: 1, Fit: "responsive", Capture: "full"},
		},
		{
			name: "capture=viewport 时 dpr 缺省 2（首屏要清晰度）",
			in:   ptr(BoardViewportSpec{W: 393, H: 852, Capture: "viewport"}),
			want: BoardViewportSpec{W: 393, H: 852, DPR: 2, Fit: "responsive", Capture: "viewport"},
		},
		{
			name: "显式 dpr 不被档位默认值覆盖",
			in:   ptr(BoardViewportSpec{W: 393, H: 852, DPR: 3, Capture: "viewport"}),
			want: BoardViewportSpec{W: 393, H: 852, DPR: 3, Fit: "responsive", Capture: "viewport"},
		},
		{
			name: "fit 缺省 responsive",
			in:   ptr(BoardViewportSpec{W: 1440, H: 900, Capture: "full"}),
			want: BoardViewportSpec{W: 1440, H: 900, DPR: 1, Fit: "responsive", Capture: "full"},
		},
		{
			name: "显式 fit/capture/scrollY 原样保留",
			in:   ptr(BoardViewportSpec{W: 1440, H: 900, DPR: 2, Fit: "fill", Capture: "viewport", ScrollY: 480}),
			want: BoardViewportSpec{W: 1440, H: 900, DPR: 2, Fit: "fill", Capture: "viewport", ScrollY: 480},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := BoardViewportFor(tc.in, frame); got != tc.want {
				t.Fatalf("BoardViewportFor = %+v，want %+v", got, tc.want)
			}
		})
	}
}
