package artifacts

// selection.go —— 选区引用（SelectionRef）的会话级存储（V2 §5.4 / §9.3）。
//
// 一条 SelectionRef = 用户在某次预览里选中的一个元素/一段文本/一个矩形。它的三条
// 产品约束（改这个文件前先读）：
//  1. **去重键不含 version**：(artifact, kind, selector|range|rect) 相同即「同一个元素」。
//     用户改了页面、版本 +1，再选同一个元素必须**替换**旧值，否则模型会看到同一元素
//     的两个版本（一个已失效），照着旧 version_id 去编辑必然 VERSION_GONE。
//  2. **Payload ≤ 2KB**：`outer_html`/`text` 一律截断并打 `trimmed:true`。超限进模型
//     上下文是上下文爆炸的第一来源（§9.2 规则 3）。
//  3. **只清 sent**：AgentEnd 只丢**已注入**的引用；用户在这次运行期间新选、还没发送
//     的 chip 必须留着 —— 清了之后 Composer 上 chip 还在、bridge 里没有，发送时注入
//     空块，用户看到「我明明选了却没生效」（§12.2 M11）。
//
// 这里是唯一的引用表：bridge 的 `artifact_cmd_selection` 写、`injectSelection` 读并
// 标记 sent。第二个写点 = 双份注入（§9.3 D7 已定）。

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// SelectionMaxPayloadBytes 单条引用 Payload 的硬上限（§9.2 规则 3：outer_html ≤ 2KB）。
	SelectionMaxPayloadBytes = 2 * 1024
	// SelectionMaxPerSend 单次发送最多携带多少条引用（§9.3：超 8 条替换最早的一条）。
	SelectionMaxPerSend = 8
	// selectionTextLimit `text` 字段的字数上限（§9.2 规则 3：text ≤ 300 字）。
	selectionTextLimit = 300
)

// ErrSelectionSession 会话 id 为空（引用表是按会话隔离的，没有 sid 就没有归属）。
var ErrSelectionSession = errors.New("selection: session id is empty")

// SelectionRef 一条选区引用（§5.4 逐字段对齐）。
type SelectionRef struct {
	RefID     string          `json:"ref_id"`
	WSKey     string          `json:"ws_key"`
	SessionID string          `json:"session_id"`
	Artifact  ArtifactID      `json:"artifact"`
	Version   int             `json:"version"`
	VersionID string          `json:"version_id"` // 失效判定基准
	Kind      string          `json:"kind"`       // §14.9 的 8 种之一
	Payload   json.RawMessage `json:"payload"`    // ≤2KB 裁剪后
	Label     string          `json:"label"`      // chip 文案
	Sent      bool            `json:"sent"`       // 已注入过（不可重复注入）
	CreatedAt time.Time       `json:"created_at"`
}

// DedupKey 去重键：(artifact, kind, selector|range|rect)。
//
// **刻意不含 version / version_id**：同一个元素的新版本必须替换旧引用（见文件头第 1 条）。
// 三个定位字段的优先级 = 选择方式的精度（元素 > 文本区间 > 矩形）：`selector` 在，
// 就是同一个 DOM 元素，即使 rect 因滚动变了也仍是它。
func (r SelectionRef) DedupKey() string {
	kind := strings.TrimSpace(r.Kind)
	base := string(r.Artifact) + "\x00" + kind + "\x00"
	if loc, v := payloadLocator(r.Payload); loc != "" {
		return base + loc + "=" + v
	}
	// 没有可定位字段（例如整页引用/自定义 kind）：退化为「整份 payload 相同即同一引用」，
	// 仍不带 version —— 同内容重复上报必须收敛成一条。
	return base + "payload=" + compactJSON(r.Payload)
}

// payloadLocator 取定位字段（selector / range / rect）与它的规范化值。
func payloadLocator(payload json.RawMessage) (field, value string) {
	if len(payload) == 0 {
		return "", ""
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(payload, &obj); err != nil {
		return "", ""
	}
	for _, k := range []string{"selector", "range", "rect"} {
		raw, ok := obj[k]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			continue
		}
		return k, compactJSON(raw)
	}
	return "", ""
}

// compactJSON 压掉空白，作为键的一部分（同一对象的两种排版必须收敛成同一个键）。
func compactJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw)
	}
	return buf.String()
}

// SelectionStore 引用表的会话级存储（零值可用）。
//
// 零值可用的理由：bridge 的 manager 有多处字面量构造（含测试），一个必须显式初始化的
// 指针字段会在某条路径上悄悄是 nil —— 那时 Add 变成 no-op、发送时静默丢选区，
// 是「用户明明选了却没生效」的同一个坑。锁内惰性建 map 就没有这个失败面。
type SelectionStore struct {
	mu        sync.Mutex
	bySession map[string][]SelectionRef
}

// Add 写入一条引用；返回 added=false 表示这条**没有留下**（被更早的引用挤出上限）。
//
// 语义（§9.3）：
//   - 去重键命中 → 替换旧值（保留新版本/新 payload，清 Sent —— 新内容还没注入过）；
//   - 超过 SelectionMaxPerSend 条 → 淘汰 created_at 最早的一条（含本条自己，
//     那时 added=false，调用方据此给 warnings）。
func (s *SelectionStore) Add(sid string, ref SelectionRef) (bool, error) {
	if strings.TrimSpace(sid) == "" {
		return false, ErrSelectionSession
	}
	if strings.TrimSpace(string(ref.Artifact)) == "" {
		return false, errors.New("selection: artifact id is empty")
	}
	if strings.TrimSpace(ref.Kind) == "" {
		return false, errors.New("selection: kind is empty")
	}
	if len(ref.Payload) > 0 && !json.Valid(ref.Payload) {
		return false, fmt.Errorf("selection: payload is not valid JSON (%d bytes)", len(ref.Payload))
	}

	ref.SessionID = sid
	if ref.RefID == "" {
		ref.RefID = newSelectionRefID()
	}
	if ref.CreatedAt.IsZero() {
		ref.CreatedAt = time.Now()
	}
	ref.Payload = TrimSelectionPayload(ref.Payload)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bySession == nil {
		s.bySession = map[string][]SelectionRef{}
	}
	list := s.bySession[sid]
	key := ref.DedupKey()
	replaced := -1
	for i := range list {
		if list[i].DedupKey() == key {
			replaced = i
			break
		}
	}
	if replaced >= 0 {
		list[replaced] = ref
	} else {
		list = append(list, ref)
	}

	added := true
	if len(list) > SelectionMaxPerSend {
		earliest := 0
		for i := 1; i < len(list); i++ {
			if list[i].CreatedAt.Before(list[earliest].CreatedAt) {
				earliest = i
			}
		}
		evicted := list[earliest]
		list = append(list[:earliest], list[earliest+1:]...)
		added = evicted.RefID != ref.RefID
	}
	s.bySession[sid] = list
	return added, nil
}

// Pending 返回该会话**尚未注入**的引用，按 created_at 升序（§9.3：同一轮多个引用
// 按时间顺序拼接）。返回副本：调用方排序/标记不得改到表内的值。
func (s *SelectionStore) Pending(sid string) []SelectionRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.bySession[sid]
	out := make([]SelectionRef, 0, len(list))
	for _, r := range list {
		if !r.Sent {
			out = append(out, r)
		}
	}
	sortByCreatedAt(out)
	return out
}

// Refs 返回该会话的全部引用（含已发送），按 created_at 升序。
//
// 已发送的也要留着：它们是「本次运行注入过什么」的审计依据，直到 ClearSent。
func (s *SelectionStore) Refs(sid string) []SelectionRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.bySession[sid]
	out := make([]SelectionRef, len(list))
	copy(out, list)
	sortByCreatedAt(out)
	return out
}

// MarkSent 把 ids 命中的引用标记为已注入（不可重复注入；§9.3「拼接后把 refs 标 sent」）。
func (s *SelectionStore) MarkSent(sid string, ids []string) {
	if len(ids) == 0 {
		return
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.bySession[sid]
	for i := range list {
		if want[list[i].RefID] {
			list[i].Sent = true
		}
	}
}

// ClearSent 只清**已发送**的引用（AgentEnd 的收尾，§12.2 M11）。
//
// 绝不能顺手清 pending：用户在这次运行期间新选、还没发送的 chip 清了之后，
// Composer 上 chip 还在、bridge 里没有 → 发送时注入空块。
func (s *SelectionStore) ClearSent(sid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.bySession[sid]
	if len(list) == 0 {
		return
	}
	kept := make([]SelectionRef, 0, len(list))
	for _, r := range list {
		if !r.Sent {
			kept = append(kept, r)
		}
	}
	if len(kept) == 0 {
		delete(s.bySession, sid)
		return
	}
	s.bySession[sid] = kept
}

// TakeSent 取走并清空**已发送**的引用（AgentEnd 的收尾），返回被取走的那批。
//
// 与 ClearSent 的区别只在返回值：bridge 需要知道"这一轮到底引用过哪些版本"，
// 才能把它们的 pin 释放掉（§5.6 保留策略：被引用的版本不回收）。只删不留会让 pin
// 永久累积；而回读 Refs 再清空有两步竞态（中间可能又被标记 sent）。
func (s *SelectionStore) TakeSent(sid string) []SelectionRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.bySession[sid]
	if len(list) == 0 {
		return nil
	}
	taken := make([]SelectionRef, 0, len(list))
	kept := make([]SelectionRef, 0, len(list))
	for _, r := range list {
		if r.Sent {
			taken = append(taken, r)
		} else {
			kept = append(kept, r)
		}
	}
	if len(kept) == 0 {
		delete(s.bySession, sid)
	} else {
		s.bySession[sid] = kept
	}
	if len(taken) == 0 {
		return nil // 没有已发送的 → nil（调用方据此跳过 pin 释放，不做空循环）
	}
	return taken
}

// ClearSession 删会话时无条件清空该会话的引用表（§12.2 M11 第 3 处清理点）。
func (s *SelectionStore) ClearSession(sid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.bySession, sid)
}

// MaxPerSend 单次发送最多携带多少条引用（§9.3 = 8）。
func (s *SelectionStore) MaxPerSend() int { return SelectionMaxPerSend }

// sortByCreatedAt 按 created_at 升序；同一时刻用 RefID 兜底，保证顺序确定
// （同一轮两个引用的拼接顺序抖动会让模型看到的上下文不可复现）。
func sortByCreatedAt(list []SelectionRef) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].RefID < list[j].RefID
		}
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
}

// newSelectionRefID 生成 sel_<12 hex>（crypto/rand；失败回退时间戳）。
func newSelectionRefID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "sel_" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("sel_%012x", time.Now().UnixNano()&0xffffffffffff)
}

// TrimSelectionPayload 把一条引用的 payload 裁到 SelectionMaxPayloadBytes 以内。
//
// 裁剪顺序（都要保住「合法 JSON」这条硬约束 —— 前端会把 payload 原样回传，
// 破 JSON 会让整条命令在桥的解析层就被拒）：
//  1. text → ≤300 字（§9.2 规则 3）；
//  2. outer_html / outerHTML / html → 反复对半砍最长的可截断字段；
//  3. 还超 → 按体积从大到小丢掉非身份字段（selector/kind/artifact/version_id 等保留）；
//  4. 再超（核心字段自己就超了）→ 退化成 {trimmed, truncated, raw} 包一封，
//     raw 保留前缀（诊断用），仍然是合法 JSON。
func TrimSelectionPayload(p json.RawMessage) json.RawMessage {
	if len(p) == 0 {
		return nil
	}
	if len(p) <= SelectionMaxPayloadBytes && json.Valid(p) {
		return p
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(p, &obj); err != nil || obj == nil {
		return truncatedPayloadEnvelope(p)
	}

	obj["trimmed"] = json.RawMessage("true")
	shrinkStringField(obj, "text", selectionTextLimit)

	out := marshalPayload(obj)
	for len(out) > SelectionMaxPayloadBytes {
		if !halveLongestString(obj) {
			break
		}
		out = marshalPayload(obj)
	}
	if len(out) <= SelectionMaxPayloadBytes {
		return out
	}

	for _, k := range droppableFields(obj) {
		delete(obj, k)
		out = marshalPayload(obj)
		if len(out) <= SelectionMaxPayloadBytes {
			return out
		}
	}
	return truncatedPayloadEnvelope(p)
}

// selectionKeepFields 裁到「丢字段」这一步仍必须保留的身份字段（少了它们前端
// 无法把引用对回 artifact/元素）。
var selectionKeepFields = map[string]bool{
	"trimmed":     true,
	"truncated":   true,
	"artifact":    true,
	"artifact_id": true,
	"version":     true,
	"version_id":  true,
	"kind":        true,
	"selector":    true,
	"range":       true,
	"rect":        true,
}

// marshalPayload 序列化（失败返回 nil，调用方据此走兜底信封）。
func marshalPayload(obj map[string]json.RawMessage) json.RawMessage {
	b, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	return b
}

// shrinkStringField 把 obj[key] 的字符串值截到 maxRunes 个 rune（非字符串/缺字段则不动）。
func shrinkStringField(obj map[string]json.RawMessage, key string, maxRunes int) {
	raw, ok := obj[key]
	if !ok {
		return
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return
	}
	if r := []rune(s); len(r) > maxRunes {
		s = string(r[:maxRunes])
	}
	if b, err := json.Marshal(s); err == nil {
		obj[key] = b
	}
}

// halveLongestString 对半砍「最长的字符串字段」，返回是否真的砍了。
//
// 对半砍（而不是一次砍到某个预算）保证迭代次数是 log 级：payload 再大，几轮就收敛，
// 且尽量保住短字段（label/kind 之类）不被误伤。
func halveLongestString(obj map[string]json.RawMessage) bool {
	longestKey := ""
	longestLen := 0
	for k, raw := range obj {
		if k == "trimmed" || k == "truncated" {
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			continue
		}
		if n := len([]rune(s)); n > longestLen {
			longestKey, longestLen = k, n
		}
	}
	if longestKey == "" || longestLen <= 1 {
		return false
	}
	shrinkStringField(obj, longestKey, longestLen/2)
	return true
}

// droppableFields 非身份字段按体积从大到小（丢最大的先，少的轮次就够）。
func droppableFields(obj map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		if selectionKeepFields[k] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(obj[keys[i]]) == len(obj[keys[j]]) {
			return keys[i] < keys[j]
		}
		return len(obj[keys[i]]) > len(obj[keys[j]])
	})
	return keys
}

// truncatedPayloadEnvelope 最后兜底：保住 JSON 合法性与一段可诊断的前缀。
func truncatedPayloadEnvelope(p json.RawMessage) json.RawMessage {
	raw := string(p)
	for budget := SelectionMaxPayloadBytes / 2; budget >= 0; budget -= 64 {
		env, err := json.Marshal(map[string]any{
			"trimmed":   true,
			"truncated": true,
			"raw":       truncateRunesToBytes(raw, budget),
		})
		if err == nil && len(env) <= SelectionMaxPayloadBytes {
			return env
		}
	}
	return json.RawMessage(`{"trimmed":true,"truncated":true}`)
}

// truncateRunesToBytes 在 rune 边界上截断（不切碎中文/emoji），结果长度 ≤ maxBytes。
func truncateRunesToBytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	prev := 0
	for i := range s {
		if i > maxBytes {
			return s[:prev]
		}
		prev = i
	}
	if len(s) > maxBytes {
		return s[:prev]
	}
	return s
}
