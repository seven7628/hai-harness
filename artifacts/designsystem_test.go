package artifacts

// designsystem_test.go —— 设计系统文件（D3-A Slice 3，实施计划 §2 / §17.4 / §17.9）的契约。
//
// 断言的是**文件格式与发布语义**，不是内部实现：
//   - 形状：六个分类、单标量、token 名正则、组件条目；坏输入一律 ErrDesignSystemInvalid；
//   - fail closed：design 发布遇到坏文件就整次失败（不落版本、不动镜像）；
//   - 镜像：版本无关、原子写、源码删掉就跟着删；非 design 完全不碰；
//   - 读取：源码优先、镜像兜底；两处都没有 → ErrDesignSystemNotFound；
//   - 读模型：六分类恒在、空数组是 []、超预算如实回报 truncated + warnings。

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// designSystemFixture §17.4 的示例（外加 z 分类，实施计划 §2）。
const designSystemFixture = `{
  "schema": 1,
  "tokens": {
    "color":   { "bg": "#0f1115", "fg": "#e6e9ef", "accent": "#7aa2ff" },
    "spacing": { "xs": "4px", "sm": "8px", "md": "16px" },
    "radius":  { "sm": "4px", "md": "8px" },
    "font":    { "body": "14px/1.6 -apple-system", "h1": "26px/1.2 -apple-system" },
    "shadow":  { "card": "0 1px 2px rgba(0,0,0,.2)" },
    "z":       { "modal": 100 }
  },
  "components": [
    { "id": "card", "name": "卡片", "usage": "容器；不要嵌套超过 2 层", "props": ["title", "cover"] }
  ]
}`

// designSystemFiles 在 design fixture 上加一份合法的设计系统文件。
func designSystemFiles(raw string) map[string][]byte {
	files := designPublishFiles("Hello", "")
	files["artifacts/demo/design-system.json"] = []byte(raw)
	return files
}

func TestParseDesignSystemOK(t *testing.T) {
	ds, err := ParseDesignSystem([]byte(designSystemFixture))
	if err != nil {
		t.Fatalf("ParseDesignSystem: %v", err)
	}
	if ds.Schema != 1 {
		t.Fatalf("schema = %d, want 1", ds.Schema)
	}
	if got := ds.TokenCount(); got != 12 {
		t.Fatalf("token 总数 = %d, want 12", got)
	}
	counts := ds.TokenCounts()
	for cat, want := range map[string]int{"color": 3, "spacing": 3, "radius": 2, "font": 2, "shadow": 1, "z": 1} {
		if counts[cat] != want {
			t.Fatalf("token_counts[%s] = %d, want %d", cat, counts[cat], want)
		}
	}
	if len(ds.Components) != 1 || ds.Components[0].ID != "card" || ds.Components[0].Name != "卡片" {
		t.Fatalf("components = %+v", ds.Components)
	}
	tok, ok := ds.Token("color", "bg")
	if !ok || string(tok.Value) != `"#0f1115"` || tok.Var != "--color-bg" {
		t.Fatalf("token color.bg = %+v (ok=%v)", tok, ok)
	}
	// z 是数字：原样保留（不转成字符串）。
	if z, ok := ds.Token("z", "modal"); !ok || string(z.Value) != "100" {
		t.Fatalf("token z.modal = %+v (ok=%v)", z, ok)
	}
}

// 选择器三种写法都要能用（§17.9 的 `color.fg`、裸名、CSS 变量原文）。
func TestDesignSystemLookupToken(t *testing.T) {
	ds, err := ParseDesignSystem([]byte(designSystemFixture))
	if err != nil {
		t.Fatal(err)
	}
	for _, sel := range []string{"color.bg", "--color-bg", "bg"} {
		lk := ds.LookupToken(sel)
		if !lk.Found || lk.Token.Name != "bg" || lk.Token.Category != "color" {
			t.Fatalf("LookupToken(%q) = %+v", sel, lk)
		}
	}
	// 跨分类同名（color.sm 与 spacing.sm）→ 歧义，候选要回给调用方而不是猜一个。
	if lk := ds.LookupToken("sm"); lk.Found || len(lk.Candidates) != 2 {
		t.Fatalf("LookupToken(sm) 应报歧义，得到 %+v", lk)
	}
	if lk := ds.LookupToken("color.nope"); lk.Found || len(lk.Candidates) != 0 {
		t.Fatalf("不存在的 token 不该有候选: %+v", lk)
	}
	if _, ok := ds.Component("card"); !ok {
		t.Fatalf("Component(card) 不存在")
	}
	if _, ok := ds.Component("nope"); ok {
		t.Fatalf("Component(nope) 不该存在")
	}
}

// 坏输入一律 ErrDesignSystemInvalid（调用方靠 errors.Is 分流，不解析文案）。
func TestParseDesignSystemRejects(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"malformed", `{"schema":1,`, "malformed"},
		{"not object", `[]`, "expected a JSON object"},
		{"trailing", `{"schema":1} {"schema":1}`, "trailing"},
		{"newer schema", `{"schema":2,"tokens":{}}`, "newer"},
		{"negative schema", `{"schema":-1}`, "not valid"},
		{"non-integer schema", `{"schema":"1"}`, "must be an integer"},
		{"unknown top-level", `{"schema":1,"palette":{}}`, "unknown top-level field"},
		{"unknown category", `{"schema":1,"tokens":{"grid":{"x":"1px"}}}`, "unknown category"},
		{"bad token name", `{"schema":1,"tokens":{"color":{"BG":"#fff"}}}`, "does not match"},
		{"long token name", `{"schema":1,"tokens":{"color":{"` + strings.Repeat("a", 33) + `":"#fff"}}}`, "does not match"},
		{"duplicate token", `{"schema":1,"tokens":{"color":{"bg":"#000","bg":"#fff"}}}`, "duplicate key"},
		{"object value", `{"schema":1,"tokens":{"color":{"bg":{"hex":"#fff"}}}}`, "one scalar"},
		{"array value", `{"schema":1,"tokens":{"color":{"bg":["#fff"]}}}`, "one scalar"},
		{"null value", `{"schema":1,"tokens":{"color":{"bg":null}}}`, "one scalar"},
		{"bool value", `{"schema":1,"tokens":{"color":{"bg":true}}}`, "one scalar"},
		{"empty value", `{"schema":1,"tokens":{"color":{"bg":"  "}}}`, "empty"},
		{"important", `{"schema":1,"tokens":{"color":{"bg":"#fff !important"}}}`, "!important"},
		{"component missing id", `{"schema":1,"components":[{"name":"x"}]}`, "id is required"},
		{"component bad id", `{"schema":1,"components":[{"id":"Card"}]}`, "does not match"},
		{"component dup id", `{"schema":1,"components":[{"id":"card"},{"id":"card"}]}`, "duplicates"},
		{"component unknown field", `{"schema":1,"components":[{"id":"card","variant":"x"}]}`, "unknown field"},
		{"component bad props", `{"schema":1,"components":[{"id":"card","props":[""]}]}`, "props[0]"},
		{"component not object", `{"schema":1,"components":["card"]}`, "expected a JSON object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseDesignSystem([]byte(tc.raw))
			if err == nil {
				t.Fatalf("应当拒绝: %s", tc.raw)
			}
			if !errors.Is(err, ErrDesignSystemInvalid) {
				t.Fatalf("错误必须包 ErrDesignSystemInvalid，得到 %v", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误文案应包含 %q，得到 %q", tc.want, err.Error())
			}
		})
	}
}

// 缺文件是合法状态：ok=false，不是错误（§17.4）。
func TestDesignSystemFromFilesAbsent(t *testing.T) {
	files := designPublishFiles("Hello", "")
	if _, _, ok, err := DesignSystemFromFiles(files, designRoot); ok || err != nil {
		t.Fatalf("没有文件时应 (ok=false, err=nil)，得到 ok=%v err=%v", ok, err)
	}
	files["artifacts/demo/design-system.json"] = []byte(`{"schema":9}`)
	if _, _, _, err := DesignSystemFromFiles(files, designRoot); !errors.Is(err, ErrDesignSystemInvalid) {
		t.Fatalf("坏文件必须 ErrDesignSystemInvalid，得到 %v", err)
	}
}

// 发布 design → 镜像落盘（逐字节等于规范文件）+ Artifact 摘要正确。
func TestPublishDesignSystemMirror(t *testing.T) {
	s := newStore(t)
	files := designSystemFiles(designSystemFixture)
	a, _ := stampPublish(t, s, files)

	mirror, err := s.ReadDesignSystemMirror(a.ID)
	if err != nil {
		t.Fatalf("ReadDesignSystemMirror: %v", err)
	}
	if !bytes.Equal(mirror, files["artifacts/demo/design-system.json"]) {
		t.Fatalf("镜像字节与规范文件不一致:\n%s", mirror)
	}
	// 镜像在版本目录之外（版本无关、不 GC）：与 meta.json 同级。
	wantPath := filepath.Join(s.root, string(a.ID), DesignSystemFile)
	if got := s.DesignSystemMirrorPath(a.ID); got != wantPath {
		t.Fatalf("镜像路径 = %q, want %q", got, wantPath)
	}
	if _, err := os.Stat(filepath.Join(s.root, string(a.ID), "v1", DesignSystemFile)); !os.IsNotExist(err) {
		t.Fatalf("镜像不该写进版本目录")
	}
	// 摘要：schema/path/counts/hash 都要对得上。
	ref := a.DesignSystem
	if ref == nil {
		t.Fatalf("Artifact.DesignSystem 为空")
	}
	if ref.Schema != 1 || ref.Path != "artifacts/demo/design-system.json" || ref.Tokens != 12 || ref.Components != 1 {
		t.Fatalf("摘要字段不对: %+v", ref)
	}
	if ref.Hash != DesignSystemHash(files["artifacts/demo/design-system.json"]) {
		t.Fatalf("摘要 hash 不对: %s", ref.Hash)
	}
	if ref.TokenCounts["color"] != 3 || ref.TokenCounts["z"] != 1 {
		t.Fatalf("摘要 token_counts 不对: %+v", ref.TokenCounts)
	}
	// 摘要要活过 meta.json 往返（读路径不会重算它）。
	got, err := s.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DesignSystem == nil || got.DesignSystem.Hash != ref.Hash {
		t.Fatalf("meta 往返后摘要丢失: %+v", got.DesignSystem)
	}
}

// 源码删掉 design-system.json 再发布 → 旧镜像必须一起消失（同一个事实）。
func TestPublishDesignSystemMirrorRemoved(t *testing.T) {
	s := newStore(t)
	a, _ := stampPublish(t, s, designSystemFiles(designSystemFixture))
	if _, err := s.ReadDesignSystemMirror(a.ID); err != nil {
		t.Fatalf("首次发布应有镜像: %v", err)
	}
	files := designPublishFiles("Hello v2", "")
	files["artifacts/demo/design-system.json"] = nil
	delete(files, "artifacts/demo/design-system.json")
	a2, _ := stampPublish(t, s, files)
	if a2.DesignSystem != nil {
		t.Fatalf("没有文件时摘要必须为 nil: %+v", a2.DesignSystem)
	}
	if _, err := s.ReadDesignSystemMirror(a.ID); !errors.Is(err, ErrDesignSystemNotFound) {
		t.Fatalf("源码删掉后镜像应被删除，得到 %v", err)
	}
}

// 非 design 产物完全不碰设计系统（不看、不校验、不写镜像）。
func TestPublishNonDesignIgnoresDesignSystem(t *testing.T) {
	s := newStore(t)
	files := map[string][]byte{
		"artifacts/plain/index.html":         []byte(`<h1>hi</h1>`),
		"artifacts/plain/design-system.json": []byte(`{"schema":99,"tokens":"not even close"}`),
	}
	a, v, err := s.Publish(PublishRequest{
		WSKey: "ws", Entry: "artifacts/plain/index.html", Type: TypeHTML, Files: files,
	})
	if err != nil {
		t.Fatalf("非 design 发布不该被设计系统文件影响: %v", err)
	}
	if v.Kind != KindSnapshot || a.DesignSystem != nil {
		t.Fatalf("非 design 不该有设计系统: kind=%s ref=%+v", v.Kind, a.DesignSystem)
	}
	if _, err := s.ReadDesignSystemMirror(a.ID); !errors.Is(err, ErrDesignSystemNotFound) {
		t.Fatalf("非 design 不该写镜像，得到 %v", err)
	}
}

// TestPublishTypeChangeRemovesDesignSystemMirror 从 design 改成非 design 时，
// 旧镜像必须一起删掉。镜像按 artifact id 存，不随类型自动清；留着它会让下一次
// designsystem_get 读到一个已经不属于这个产物的设计系统。
func TestPublishTypeChangeRemovesDesignSystemMirror(t *testing.T) {
	s := newStore(t)
	a, _ := stampPublish(t, s, designSystemFiles(designSystemFixture))
	if _, err := s.ReadDesignSystemMirror(a.ID); err != nil {
		t.Fatalf("首次发布应有镜像: %v", err)
	}
	files := designPublishFiles("plain", "")
	a2, _, err := s.Publish(PublishRequest{
		WSKey: "ws", Entry: designEntry, Type: TypeHTML, Files: files,
	})
	if err != nil {
		t.Fatalf("type change publish: %v", err)
	}
	if a2.Type != TypeHTML || a2.DesignSystem != nil {
		t.Fatalf("类型切换后不该再有设计系统: %+v", a2)
	}
	if _, err := s.ReadDesignSystemMirror(a.ID); !errors.Is(err, ErrDesignSystemNotFound) {
		t.Fatalf("类型切换后旧镜像应被删除，得到 %v", err)
	}
}

// fail closed：坏文件让整次发布失败，且不留下版本/镜像。
func TestPublishDesignSystemInvalidFailsClosed(t *testing.T) {
	s := newStore(t)
	files := designSystemFiles(`{"schema":1,"tokens":{"color":{"bg":["#fff"]}}}`)
	_, _, err := s.PublishStamped(PublishRequest{
		WSKey: "ws", Entry: designEntry, Type: TypeDesign, Files: files,
	}, StampPublishOptions{Root: designRoot})
	if !errors.Is(err, ErrDesignSystemInvalid) {
		t.Fatalf("坏设计系统必须让发布失败（DESIGN_SYSTEM_INVALID），得到 %v", err)
	}
	if !strings.Contains(err.Error(), "artifacts/demo/design-system.json") {
		t.Fatalf("错误里必须带文件路径: %v", err)
	}
	id := NewArtifactID("ws", designEntry)
	if _, gerr := s.Get(id); !errors.Is(gerr, ErrArtifactNotFound) {
		t.Fatalf("失败的发布不该留下产物，得到 %v", gerr)
	}
	if _, rerr := s.ReadDesignSystemMirror(id); !errors.Is(rerr, ErrDesignSystemNotFound) {
		t.Fatalf("失败的发布不该写镜像，得到 %v", rerr)
	}
	if _, serr := os.Stat(filepath.Join(s.root, string(id))); !os.IsNotExist(serr) {
		t.Fatalf("失败的发布不该留下产物目录")
	}
}

// 读取顺序：源码优先（镜像落后于源码是正常状态），源码缺失才回退镜像。
func TestLoadDesignSystemSourceThenMirror(t *testing.T) {
	s := newStore(t)
	ws := t.TempDir()
	files := designSystemFiles(designSystemFixture)
	for rel, b := range files {
		abs := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := stampPublish(t, s, files)

	// 源码领先：改一处 token，读到的必须是源码里的那份。
	edited := strings.Replace(designSystemFixture, `"#0f1115"`, `"#101010"`, 1)
	if err := os.WriteFile(filepath.Join(ws, "artifacts/demo/design-system.json"), []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	ds, src, err := LoadDesignSystem(ws, s, a)
	if err != nil {
		t.Fatalf("LoadDesignSystem: %v", err)
	}
	if src.Mirror || src.Path != "artifacts/demo/design-system.json" {
		t.Fatalf("应读源码: %+v", src)
	}
	if tok, ok := ds.Token("color", "bg"); !ok || string(tok.Value) != `"#101010"` {
		t.Fatalf("读到的不是源码里的 token: %+v", tok)
	}

	// 源码没了 → 镜像兜底（镜像仍是发布时那份）。
	if err := os.Remove(filepath.Join(ws, "artifacts/demo/design-system.json")); err != nil {
		t.Fatal(err)
	}
	ds2, src2, err := LoadDesignSystem(ws, s, a)
	if err != nil {
		t.Fatalf("LoadDesignSystem(mirror): %v", err)
	}
	if !src2.Mirror {
		t.Fatalf("源码缺失时应读镜像: %+v", src2)
	}
	if tok, ok := ds2.Token("color", "bg"); !ok || string(tok.Value) != `"#0f1115"` {
		t.Fatalf("镜像里的 token 不对: %+v", tok)
	}

	// 两处都没有 → NotFound；不是 design → NotFound。
	if err := os.Remove(s.DesignSystemMirrorPath(a.ID)); err != nil {
		t.Fatal(err)
	}
	if _, _, lerr := LoadDesignSystem(ws, s, a); !errors.Is(lerr, ErrDesignSystemNotFound) {
		t.Fatalf("两处都没有应 ErrDesignSystemNotFound，得到 %v", lerr)
	}
	htmlArt := a
	htmlArt.Type = TypeHTML
	if _, _, lerr := LoadDesignSystem(ws, s, htmlArt); !errors.Is(lerr, ErrDesignSystemNotFound) {
		t.Fatalf("非 design 应 ErrDesignSystemNotFound，得到 %v", lerr)
	}
}

// 读模型：六分类恒在、空数组是 []、超预算如实截断。
func TestBuildDesignSystemSnapshot(t *testing.T) {
	ds, err := ParseDesignSystem([]byte(designSystemFixture))
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(designSystemFixture)
	file := DesignSystemSource{Path: "artifacts/demo/design-system.json", Bytes: raw, Hash: DesignSystemHash(raw)}
	snap := BuildDesignSystemSnapshot("art_1", file, ds, DesignSystemBudgetChars)
	if snap.Truncated || len(snap.Warnings) != 0 {
		t.Fatalf("小文件不该被截断: %+v", snap)
	}
	for _, cat := range DesignTokenCategories {
		if snap.Tokens[cat] == nil {
			t.Fatalf("分类 %s 必须存在（空也是 {}）", cat)
		}
	}
	if snap.TokenCount != 12 || snap.ComponentCount != 1 || len(snap.Components) != 1 {
		t.Fatalf("计数不对: %+v", snap.DesignSystemEnvelope)
	}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"components":[`)) {
		t.Fatalf("components 必须是数组: %s", b)
	}

	// 空组件列表 → []（不是 null）。
	empty, err := ParseDesignSystem([]byte(`{"schema":1,"tokens":{"color":{"bg":"#fff"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	snapEmpty := BuildDesignSystemSnapshot("art_2", file, empty, DesignSystemBudgetChars)
	eb, err := json.Marshal(snapEmpty)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(eb, []byte(`"components":[]`)) || !bytes.Contains(eb, []byte(`"warnings":[]`)) {
		t.Fatalf("空数组必须是 []: %s", eb)
	}

	// 预算压到 600 字符：先丢组件、再丢 token，且如实回报。
	tiny := BuildDesignSystemSnapshot("art_1", file, ds, 600)
	if !tiny.Truncated || len(tiny.Warnings) == 0 {
		t.Fatalf("超预算必须 truncated + warnings: %+v", tiny)
	}
	if len(tiny.Components) != 0 {
		t.Fatalf("预算不足时先丢组件: %+v", tiny.Components)
	}
	tb, err := json.Marshal(tiny)
	if err != nil {
		t.Fatal(err)
	}
	if len(tb) > 600 {
		t.Fatalf("裁剪后仍超预算: %d", len(tb))
	}
	if tiny.TokenCount != 12 || tiny.ComponentCount != 1 {
		t.Fatalf("总数必须保留原值（它描述的是文件，不是本次输出）: %+v", tiny.DesignSystemEnvelope)
	}
	if len(tiny.Tokens["color"]) == 0 {
		t.Fatalf("颜色是骨架，最后才丢: %+v", tiny.Tokens)
	}
}
