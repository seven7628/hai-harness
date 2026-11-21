package artifacts

// selection_design_test.go —— Design Mode 对选区引用的四处改造（§6.1/§6.2/§6.9 / §17.3）。
//
// 每条都能翻译成一句用户能看见的话：
//   - 两页同名选择器不撞键 → 多页产物里选第二页的卡片，不会顶掉第一页的 chip；
//   - 跨版本同元素命中 → 改完再看同一个元素，是替换而不是叠加两个版本；
//   - 4KB 裁剪不丢身份字段 → chip 还在，模型仍知道「哪个页面、哪一行源码」；
//   - 子预算 → 一张大卡片的 outerHTML 吃不掉样式快照。

import (
	"encoding/json"
	"strings"
	"testing"
)

// designRef 造一条 Inspector 形状的引用（camelCase，与 inspector.js 的 elementRef 同形）。
func designRef(page, selector, nid, src string) SelectionRef {
	p, _ := json.Marshal(map[string]any{
		"page":          page,
		"selector":      selector,
		"data_nid":      nid,
		"data_src":      src,
		"leaf_selector": "",
		"text":          "hello",
	})
	return SelectionRef{
		Artifact: "art_1",
		Version:  1,
		Kind:     "element",
		Payload:  p,
	}
}

// 多页产物：同一条结构选择器在每一页都存在。
func TestSelectionDedupSeparatesPages(t *testing.T) {
	p1 := designRef("index.html", "body > section:nth-of-type(2)", "", "")
	p2 := designRef("pricing.html", "body > section:nth-of-type(2)", "", "")
	if p1.DedupKey() == p2.DedupKey() {
		t.Fatal("两页上的同名 selector 必须是两条引用（键里要含 page）")
	}
	var s SelectionStore
	if _, err := s.Add("s1", p1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("s1", p2); err != nil {
		t.Fatal(err)
	}
	if n := len(s.Refs("s1")); n != 2 {
		t.Fatalf("两页各一条，得到 %d 条", n)
	}
	// 同一页上的同一元素重复上报仍收敛成一条。
	if _, err := s.Add("s1", designRef("pricing.html", "body > section:nth-of-type(2)", "", "")); err != nil {
		t.Fatal(err)
	}
	if n := len(s.Refs("s1")); n != 2 {
		t.Fatalf("同页重复上报必须收敛，得到 %d 条", n)
	}
	if s.Refs("s1")[1].Version != 1 {
		t.Fatal("替换后应保留最新版本")
	}
}

// 跨版本：同一个元素、版本 +1，键不变 ⇒ 替换（VERSION_GONE 的根源就在这里）。
func TestSelectionDedupCrossVersionSameElement(t *testing.T) {
	v1 := selRef("art_1", 1, "element", "#hero")
	v2 := selRef("art_1", 9, "element", "#hero")
	v2.VersionID = "sha256:newer"
	if v1.DedupKey() != v2.DedupKey() {
		t.Fatalf("跨版本的同元素必须同键（不含 version/version_id）: %s != %s", v1.DedupKey(), v2.DedupKey())
	}
	var s SelectionStore
	if _, err := s.Add("s1", v1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("s1", v2); err != nil {
		t.Fatal(err)
	}
	list := s.Refs("s1")
	if len(list) != 1 || list[0].Version != 9 || list[0].VersionID != "sha256:newer" {
		t.Fatalf("跨版本同元素应替换成最新版本: %+v", list)
	}
}

// 定位字段的优先级：data_nid > selector > data_src > range > rect。
func TestSelectionLocatorPriorityDesign(t *testing.T) {
	base := SelectionRef{Artifact: "art_1", Kind: "element"}
	cases := []struct {
		name string
		a, b string
	}{
		{"data_nid 优先于 selector", `{"data_nid":"n1","selector":"#a"}`, `{"data_nid":"n1","selector":"#b"}`},
		{"selector 优先于 data_src", `{"selector":"#a","data_src":"i.html:3:5"}`, `{"selector":"#a","data_src":"i.html:9:9"}`},
		{"data_src 优先于 rect", `{"data_src":"i.html:3:5","rect":{"left":1}}`, `{"data_src":"i.html:3:5","rect":{"left":9}}`},
	}
	for _, tc := range cases {
		a, b := base, base
		a.Payload = json.RawMessage(tc.a)
		b.Payload = json.RawMessage(tc.b)
		if a.DedupKey() != b.DedupKey() {
			t.Fatalf("%s：低优先级字段不该影响键", tc.name)
		}
	}
	// 反过来：优先级更高的字段不同，就必须是两条。
	a, b := base, base
	a.Payload = json.RawMessage(`{"data_nid":"n1","selector":"#a"}`)
	b.Payload = json.RawMessage(`{"data_nid":"n2","selector":"#a"}`)
	if a.DedupKey() == b.DedupKey() {
		t.Fatal("不同 data_nid 是不同元素")
	}
	// 空串不算身份：Inspector 每条引用都带 dataNid 字段，没值的时候是空串。
	c, d := base, base
	c.Payload = json.RawMessage(`{"data_nid":"","selector":"#a"}`)
	d.Payload = json.RawMessage(`{"dataNid":"","selector":"#b"}`)
	if c.DedupKey() == d.DedupKey() {
		t.Fatalf("空的 data_nid 不该盖过 selector（%s）", c.DedupKey())
	}
}

// 没有 page 的引用必须生成**旧格式**的键（§6.9 兼容条款）：老路径写下的引用与新路径
// 写下的同一份引用要能收敛成一条，否则灰度期间会平白多出一条 chip。
func TestSelectionDedupKeyLegacyCompat(t *testing.T) {
	r := SelectionRef{Artifact: "art_1", Kind: "element", Payload: json.RawMessage(`{"selector":"#hero","text":"hi"}`)}
	want := "art_1" + "\x00" + "element" + "\x00" + `selector="#hero"`
	if got := r.DedupKey(); got != want {
		t.Fatalf("无 page 时必须退回旧键:\n got=%q\nwant=%q", got, want)
	}
	// 带 page 时才插入 page 段。
	r.Payload = json.RawMessage(`{"page":"index.html","selector":"#hero"}`)
	wantPage := `art_1` + "\x00" + `element` + "\x00" + `index.html` + "\x00" + `selector="#hero"`
	if got := r.DedupKey(); got != wantPage {
		t.Fatalf("带 page 的键格式不对:\n got=%q\nwant=%q", got, wantPage)
	}
}

// 4KB 裁剪：身份字段一个都不能丢，且三个子预算各自生效。
func TestSelectionTrimKeepsIdentityFields(t *testing.T) {
	styles := map[string]string{}
	for _, k := range []string{
		"font-size", "font-weight", "color", "background-color", "margin", "padding",
		"border-radius", "line-height", "display", "gap", "max-width", "text-align",
	} {
		styles[k] = strings.Repeat("9", 30) // 每项都撑到 32B，总数远超 600B
	}
	payload, err := json.Marshal(map[string]any{
		"page":          "pages/pricing.html",
		"selector":      "body > section:nth-of-type(2) > div:nth-of-type(3)",
		"data_src":      "pages/pricing.html:120:5",
		"data_nid":      "nid_price_card",
		"leaf_selector": "div:nth-of-type(3) > span:nth-of-type(2)",
		"source":        strings.Repeat("12: <div class=\"card\">…\n", 200),
		"text":          strings.Repeat("改", 900),
		"outer_html":    `<div class="card">` + strings.Repeat("x", 6000) + `</div>`,
		"styles":        styles,
		"label":         "价格卡片",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(payload) <= SelectionMaxPayloadBytes {
		t.Fatalf("样例只有 %d 字节，没超过 4KB 门槛", len(payload))
	}
	out := TrimSelectionPayload(payload)
	if len(out) > SelectionMaxPayloadBytes {
		t.Fatalf("裁剪后 = %d 字节，超上限 %d", len(out), SelectionMaxPayloadBytes)
	}
	if !json.Valid(out) {
		t.Fatalf("裁剪不得破坏 JSON: %s", out)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatal(err)
	}
	if string(obj["trimmed"]) != "true" {
		t.Fatal("裁剪后必须带 trimmed:true")
	}
	for k, want := range map[string]string{
		"page":          "pages/pricing.html",
		"selector":      "body > section:nth-of-type(2) > div:nth-of-type(3)",
		"data_src":      "pages/pricing.html:120:5",
		"data_nid":      "nid_price_card",
		"leaf_selector": "div:nth-of-type(3) > span:nth-of-type(2)",
	} {
		got := payloadStringValue(obj[k])
		if got != want {
			t.Fatalf("身份字段 %q 被裁掉了: %q", k, got)
		}
	}
	// text ≤300 字（按 rune 算，不切碎中文）。
	var text string
	if err := json.Unmarshal(obj["text"], &text); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(text)); n > selectionTextLimit {
		t.Fatalf("text = %d 字，超 %d 字上限", n, selectionTextLimit)
	}
	// outer_html ≤2KB。
	var html string
	if err := json.Unmarshal(obj["outer_html"], &html); err != nil {
		t.Fatalf("outer_html 必须是合法 JSON 字符串: %v", err)
	}
	if len(html) > selectionOuterHTMLLimit {
		t.Fatalf("outer_html = %d 字节，超 %d 子预算", len(html), selectionOuterHTMLLimit)
	}
	// source ≤800B（§6.2 子预算）。
	if raw, ok := obj["source"]; ok {
		var src string
		if err := json.Unmarshal(raw, &src); err == nil && len(src) > selectionSourceLimit {
			t.Fatalf("source = %d 字节，超 %d 子预算", len(src), selectionSourceLimit)
		}
	}
	// styles ≤600B（对象形态：按 key 排序收，超预算的键不进）。
	if raw, ok := obj["styles"]; ok {
		if len(compactJSON(raw)) > selectionStylesLimit {
			t.Fatalf("styles = %d 字节，超 %d 子预算", len(compactJSON(raw)), selectionStylesLimit)
		}
		if !json.Valid(raw) {
			t.Fatalf("裁剪后的 styles 必须是合法 JSON: %s", raw)
		}
	}
}

// 对象形态的 styles 单独测：确定性（两次裁剪同结果）+ 不超预算。
func TestSelectionTrimStylesObjectBudget(t *testing.T) {
	styles := map[string]string{"color": "#111", "padding": strings.Repeat("1", 400), "gap": "8px"}
	p, _ := json.Marshal(map[string]any{"selector": "#a", "styles": styles})
	out := TrimSelectionPayload(p)
	if len(out) > SelectionMaxPayloadBytes || !json.Valid(out) {
		t.Fatalf("必须裁到上限内且合法: %d bytes valid=%v", len(out), json.Valid(out))
	}
	out2 := TrimSelectionPayload(p)
	if string(out) != string(out2) {
		t.Fatal("同一份 payload 两次裁剪必须一致（否则引用键会漂移）")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatal(err)
	}
	if raw, ok := obj["styles"]; ok && len(compactJSON(raw)) > selectionStylesLimit {
		t.Fatalf("styles 超预算: %d", len(compactJSON(raw)))
	}
	// 字符串形态的 styles（bridge 归一后）也要被裁。
	big, _ := json.Marshal(map[string]any{"selector": "#a", "styles": strings.Repeat("s", 5000)})
	out3 := TrimSelectionPayload(big)
	var obj3 map[string]json.RawMessage
	if err := json.Unmarshal(out3, &obj3); err != nil {
		t.Fatal(err)
	}
	if raw, ok := obj3["styles"]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatalf("styles 应是字符串: %v", err)
		}
		if len(s) > selectionStylesLimit {
			t.Fatalf("字符串 styles = %d 字节，超 %d", len(s), selectionStylesLimit)
		}
	}
}

// 4KB 是常量的数值契约：前端/bridge 的文档与测试都按它写。
func TestSelectionPayloadBudgetConstants(t *testing.T) {
	if SelectionMaxPayloadBytes != 4096 {
		t.Fatalf("SelectionMaxPayloadBytes = %d，设计稿 §6.2 定的是 4096", SelectionMaxPayloadBytes)
	}
	if selectionOuterHTMLLimit != 2048 || selectionStylesLimit != 600 || selectionTextLimit != 300 ||
		selectionSourceLimit != 800 {
		t.Fatalf("子预算不符 §6.2: outer_html=%d styles=%d text=%d source=%d",
			selectionOuterHTMLLimit, selectionStylesLimit, selectionTextLimit, selectionSourceLimit)
	}
}
