package artifacts

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// selection_test.go —— 选区引用表（V2 §5.4 / §9.3）的四条产品约束：
// 去重键不含 version、Payload 裁剪不破 JSON、AgentEnd 只清 sent、并发安全。

func selRef(artifact string, version int, kind, selector string) SelectionRef {
	return SelectionRef{
		Artifact:  ArtifactID(artifact),
		Version:   version,
		VersionID: fmt.Sprintf("sha256:v%d", version),
		Kind:      kind,
		Payload:   json.RawMessage(fmt.Sprintf(`{"selector":%q,"text":"hello"}`, selector)),
		Label:     "chip " + selector,
	}
}

func TestSelectionAddAndDedupIgnoresVersion(t *testing.T) {
	var s SelectionStore
	added, err := s.Add("s1", selRef("art_1", 1, "element", "#hero"))
	if err != nil || !added {
		t.Fatalf("首次写入应成功: added=%v err=%v", added, err)
	}
	// 同一元素的新版本：去重键不含 version ⇒ 替换旧值，条数仍是 1。
	ref := selRef("art_1", 2, "element", "#hero")
	ref.VersionID = "sha256:v2-changed"
	if added, err := s.Add("s1", ref); err != nil || !added {
		t.Fatalf("替换应成功: added=%v err=%v", added, err)
	}
	list := s.Refs("s1")
	if len(list) != 1 {
		t.Fatalf("同一元素必须收敛成一条，得到 %d 条: %+v", len(list), list)
	}
	if list[0].Version != 2 || list[0].VersionID != "sha256:v2-changed" {
		t.Fatalf("替换后应保留新版本（失效判定基准必须是最新版）: %+v", list[0])
	}

	// 不同 kind / 不同 selector = 不同元素 ⇒ 各自一条。
	if _, err := s.Add("s1", selRef("art_1", 2, "text", "#hero")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("s1", selRef("art_1", 2, "element", "#nav")); err != nil {
		t.Fatal(err)
	}
	if n := len(s.Refs("s1")); n != 3 {
		t.Fatalf("kind/selector 任一不同都应是独立条目，得到 %d 条", n)
	}

	// 同元素连续两次上报（桥重放/重试）仍是一条。
	if _, err := s.Add("s1", selRef("art_1", 2, "element", "#nav")); err != nil {
		t.Fatal(err)
	}
	if n := len(s.Refs("s1")); n != 3 {
		t.Fatalf("重复上报必须收敛，得到 %d 条", n)
	}
}

func TestSelectionLocatorPriority(t *testing.T) {
	base := SelectionRef{Artifact: "art_1", Kind: "element"}
	rangeOnly := base
	rangeOnly.Payload = json.RawMessage(`{"range":{"start":1,"end":4},"text":"abc"}`)
	rectOnly := base
	rectOnly.Payload = json.RawMessage(`{"rect":{"x":1,"y":2,"w":3,"h":4}}`)
	both := base
	both.Payload = json.RawMessage(`{"rect":{"x":1,"y":2,"w":3,"h":4},"range":{"start":1,"end":4}}`)
	if rangeOnly.DedupKey() == rectOnly.DedupKey() {
		t.Fatal("range 与 rect 是不同的定位方式，键必须不同")
	}
	if rangeOnly.DedupKey() != both.DedupKey() {
		t.Fatal("同时带 range 与 rect 时应按 range 定位（精度优先）")
	}
	// 空白排版不同但语义相同 → 同一个键。
	a := base
	a.Payload = json.RawMessage(`{"selector":"#a","text":"x"}`)
	b := base
	b.Payload = json.RawMessage("{ \"selector\" : \"#a\" , \"text\" : \"y\" }")
	if a.DedupKey() != b.DedupKey() {
		t.Fatal("payload 排版差异不得影响去重键")
	}
}

func TestSelectionPendingAndMarkSent(t *testing.T) {
	var s SelectionStore
	now := time.Now()
	for i, sel := range []string{"#a", "#b", "#c"} {
		r := selRef("art_1", 1, "element", sel)
		r.CreatedAt = now.Add(time.Duration(i) * time.Second)
		if _, err := s.Add("s1", r); err != nil {
			t.Fatal(err)
		}
	}
	pending := s.Pending("s1")
	if len(pending) != 3 {
		t.Fatalf("pending = %d, want 3", len(pending))
	}
	if pending[0].Label != "chip #a" || pending[2].Label != "chip #c" {
		t.Fatalf("pending 必须按 created_at 升序（§9.3 拼接顺序）: %+v", pending)
	}
	s.MarkSent("s1", []string{pending[0].RefID})
	if got := s.Pending("s1"); len(got) != 2 {
		t.Fatalf("标记 sent 后 pending = %d, want 2", len(got))
	}
	// 未知 id 不得误标。
	s.MarkSent("s1", []string{"sel_nope"})
	if got := s.Pending("s1"); len(got) != 2 {
		t.Fatalf("未知 id 不得改变 pending: %d", len(got))
	}
}

func TestSelectionClearSentKeepsPending(t *testing.T) {
	var s SelectionStore
	a := selRef("art_1", 1, "element", "#a")
	b := selRef("art_1", 1, "element", "#b")
	if _, err := s.Add("s1", a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("s1", b); err != nil {
		t.Fatal(err)
	}
	s.MarkSent("s1", []string{s.Refs("s1")[0].RefID})

	s.ClearSent("s1") // AgentEnd
	left := s.Refs("s1")
	if len(left) != 1 {
		t.Fatalf("ClearSent 只清已发送的，剩 %d 条", len(left))
	}
	if left[0].Sent {
		t.Fatal("留下的必须是未发送的待引用")
	}
	if len(s.Pending("s1")) != 1 {
		t.Fatal("pending 必须保留（清了就是「我明明选了却没生效」）")
	}

	// 会话删除才无条件全清。
	s.ClearSession("s1")
	if len(s.Refs("s1")) != 0 || len(s.Pending("s1")) != 0 {
		t.Fatal("ClearSession 应清空该会话的全部引用")
	}
	// 其它会话不受影响。
	if _, err := s.Add("s2", selRef("art_1", 1, "element", "#a")); err != nil {
		t.Fatal(err)
	}
	s.ClearSession("s1")
	if len(s.Pending("s2")) != 1 {
		t.Fatal("清 A 会话不得动 B 会话")
	}
}

func TestSelectionMaxPerSendEvictsEarliest(t *testing.T) {
	var s SelectionStore
	base := time.Now()
	for i := 0; i < SelectionMaxPerSend; i++ {
		r := selRef("art_1", 1, "element", fmt.Sprintf("#n%d", i))
		r.CreatedAt = base.Add(time.Duration(i) * time.Second)
		if _, err := s.Add("s1", r); err != nil {
			t.Fatal(err)
		}
	}
	if s.MaxPerSend() != 8 {
		t.Fatalf("MaxPerSend = %d, want 8", s.MaxPerSend())
	}
	// 第 9 条（最新）应挤掉 created_at 最早的那条，而不是拒收新的。
	newest := selRef("art_1", 1, "element", "#n9")
	newest.CreatedAt = base.Add(time.Hour)
	if added, err := s.Add("s1", newest); err != nil || !added {
		t.Fatalf("第 9 条应写入成功并淘汰最早一条: added=%v err=%v", added, err)
	}
	list := s.Refs("s1")
	if len(list) != SelectionMaxPerSend {
		t.Fatalf("上限后条数 = %d, want %d", len(list), SelectionMaxPerSend)
	}
	for _, r := range list {
		if r.Label == "chip #n0" {
			t.Fatal("created_at 最早的引用应被淘汰")
		}
	}
	if list[len(list)-1].Label != "chip #n9" {
		t.Fatalf("最新引用必须在表里: %+v", list[len(list)-1])
	}
}

func TestSelectionTrimPayloadKeepsValidJSON(t *testing.T) {
	big := `{"selector":"#hero","text":"` + strings.Repeat("改", 2000) +
		`","outer_html":"<div class=\"hero\">` + strings.Repeat("x", 4000) + `</div>","label":"Hero"}`
	if !json.Valid([]byte(big)) {
		t.Fatal("测试数据本身必须是合法 JSON")
	}
	out := TrimSelectionPayload(json.RawMessage(big))
	if len(out) > SelectionMaxPayloadBytes {
		t.Fatalf("裁剪后 = %d 字节，超上限 %d", len(out), SelectionMaxPayloadBytes)
	}
	if !json.Valid(out) {
		t.Fatalf("裁剪不得破坏 JSON: %q", string(out[:min(200, len(out))]))
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatal(err)
	}
	if string(obj["trimmed"]) != "true" {
		t.Fatal("裁剪后必须带 trimmed:true（前端/模型据此知道内容不全）")
	}
	var selector string
	if err := json.Unmarshal(obj["selector"], &selector); err != nil || selector != "#hero" {
		t.Fatalf("身份字段 selector 必须保留: %q err=%v", selector, err)
	}
	var text string
	if err := json.Unmarshal(obj["text"], &text); err != nil {
		t.Fatalf("text 必须是合法 JSON 字符串: %v", err)
	}
	if n := len([]rune(text)); n > selectionTextLimit {
		t.Fatalf("text = %d 字，超 %d 字上限", n, selectionTextLimit)
	}

	// 小 payload 原样透传（零成本）。
	small := json.RawMessage(`{"selector":"#a","text":"hi"}`)
	if got := TrimSelectionPayload(small); string(got) != string(small) {
		t.Fatalf("不需要裁剪时应原样返回: %s", got)
	}

	// 极端 payload：字段不多但单个 selector 就超限 → 仍必须是合法 JSON。
	hugeSel := `{"selector":"` + strings.Repeat("a", 8000) + `"}`
	out = TrimSelectionPayload(json.RawMessage(hugeSel))
	if len(out) > SelectionMaxPayloadBytes || !json.Valid(out) {
		t.Fatalf("极端 payload 也必须裁到上限内且合法: %d bytes, valid=%v", len(out), json.Valid(out))
	}

	// 非对象 payload（前端塞了个字符串）：兜底信封，仍是合法 JSON。
	out = TrimSelectionPayload(json.RawMessage(`"` + strings.Repeat("z", 5000) + `"`))
	if len(out) > SelectionMaxPayloadBytes || !json.Valid(out) {
		t.Fatalf("非对象 payload 的兜底必须是合法 JSON 且 ≤4KB: %d bytes", len(out))
	}
	// 数组 payload 同理。
	out = TrimSelectionPayload(json.RawMessage(`["` + strings.Repeat("z", 5000) + `"]`))
	if len(out) > SelectionMaxPayloadBytes || !json.Valid(out) {
		t.Fatalf("数组 payload 的兜底必须是合法 JSON 且 ≤4KB: %d bytes", len(out))
	}
}

func TestSelectionAddValidates(t *testing.T) {
	var s SelectionStore
	if _, err := s.Add("", selRef("art_1", 1, "element", "#a")); err == nil {
		t.Fatal("空 sid 必须报错")
	}
	if _, err := s.Add("s1", SelectionRef{Kind: "element"}); err == nil {
		t.Fatal("空 artifact 必须报错")
	}
	if _, err := s.Add("s1", SelectionRef{Artifact: "art_1"}); err == nil {
		t.Fatal("空 kind 必须报错")
	}
	bad := SelectionRef{Artifact: "art_1", Kind: "element", Payload: json.RawMessage(`{"a":`)}
	if _, err := s.Add("s1", bad); err == nil {
		t.Fatal("非法 JSON payload 必须报错（否则会在桥的解析层炸）")
	}
	// 未给 RefID/CreatedAt 时自动补齐（前端只上报语义字段）。
	if added, err := s.Add("s1", selRef("art_1", 1, "element", "#a")); err != nil || !added {
		t.Fatal(err)
	}
	list := s.Refs("s1")
	if list[0].RefID == "" || list[0].CreatedAt.IsZero() || list[0].SessionID != "s1" {
		t.Fatalf("RefID/SessionID/CreatedAt 必须由 store 补齐: %+v", list[0])
	}
}

func TestSelectionConcurrentAccess(t *testing.T) {
	var s SelectionStore
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		g := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				r := selRef("art_1", i, "element", fmt.Sprintf("#g%d-%d", g, i%3))
				if _, err := s.Add("s1", r); err != nil {
					t.Errorf("Add: %v", err)
					return
				}
				pending := s.Pending("s1")
				if len(pending) > 0 {
					s.MarkSent("s1", []string{pending[0].RefID})
				}
				_ = s.Refs("s1")
				if i%10 == 0 {
					s.ClearSent("s1")
				}
			}
		}()
	}
	wg.Wait()
	if n := len(s.Refs("s1")); n > SelectionMaxPerSend {
		t.Fatalf("并发写入后条数 = %d，超上限 %d", n, SelectionMaxPerSend)
	}
}

// TestTakeSentReturnsAndClears 只取已发送的、留下未发送的（§5.6 pin 释放依赖它）。
//
// 为什么不是"先 Refs 再 ClearSent"：两步之间可能又有引用被标 sent（并发发送路径），
// 取走的那批与清掉的那批就不一致 —— pin 会泄漏或多释放。取与清必须原子。
func TestTakeSentReturnsAndClears(t *testing.T) {
	var st SelectionStore
	const sid = "s1"
	r1 := SelectionRef{Artifact: "art_" + sid + "1", Version: 3, Kind: "element", Payload: []byte(`{"selector":"#a"}`)}
	r2 := SelectionRef{Artifact: "art_" + sid + "2", Version: 1, Kind: "text", Payload: []byte(`{"text":"b"}`)}
	if _, err := st.Add(sid, r1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Add(sid, r2); err != nil {
		t.Fatal(err)
	}
	refs := st.Pending(sid)
	if len(refs) != 2 {
		t.Fatalf("前置：pending = %d, want 2", len(refs))
	}
	st.MarkSent(sid, []string{refs[0].RefID})

	taken := st.TakeSent(sid)
	if len(taken) != 1 || taken[0].RefID != refs[0].RefID {
		t.Fatalf("TakeSent 应只取走已发送的那条：%+v", taken)
	}
	if taken[0].Version != 3 || taken[0].Artifact != r1.Artifact {
		t.Fatalf("取走的必须是原样（pin 释放要用 artifact+version）：%+v", taken[0])
	}
	left := st.Pending(sid)
	if len(left) != 1 || left[0].RefID != refs[1].RefID {
		t.Fatalf("未发送的那条必须留下：%+v", left)
	}
	// 没有 sent 时返回 nil，且不动 pending（幂等）。
	if got := st.TakeSent(sid); got != nil {
		t.Fatalf("没有已发送引用时应返回 nil，得到 %+v", got)
	}
	if n := len(st.Pending(sid)); n != 1 {
		t.Fatalf("空取不该动 pending，剩 %d", n)
	}
}
