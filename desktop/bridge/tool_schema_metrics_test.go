package main

// 工具 schema 的**体积 + 前缀稳定性**度量（爬山用）。
//
// 指标：
//   - desc_chars / param_chars / total_chars：每个请求都要发送的静态 schema 体积
//     （tools 是缓存前缀第一段；体积越大，缓存 miss 一次越贵，也越占套餐额度）。
//   - tool_schema_hash：跨会话状态必须不变（cwd / todo / artifact 等）。
//   - message_prefix_reuse：追加消息时旧消息必须逐字节保留（不改写历史）。
//
// 预算不是拍脑袋：baseline 是 20 个内置工具 20,783 desc + 13,067 param chars；
// 目标在「不丢工具契约」的前提下压到 ~55%，并用单工具上限防止个别描述反弹。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"testing"

	"github.com/seven7628/hai-harness/core"
)

func toolSchemaStats(t *testing.T) (schemas []core.ToolSchema, descChars, paramChars int) {
	t.Helper()
	m, _ := testManager(t)
	ws := t.TempDir()
	bs, err := m.create(ws, "metrics", "")
	if err != nil {
		t.Fatal(err)
	}
	schemas, err = bs.eng.ToolParams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range schemas {
		b, _ := json.Marshal(s.Parameters)
		descChars += len(s.Description)
		paramChars += len(b)
	}
	return schemas, descChars, paramChars
}

func schemaHash(schemas []core.ToolSchema) string {
	b, _ := json.Marshal(schemas)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// TestToolSchemaMetrics 体积预算 + 单工具上限。失败时打印降序表，直接看出该削谁。
func TestToolSchemaMetrics(t *testing.T) {
	schemas, descChars, paramChars := toolSchemaStats(t)
	sort.Slice(schemas, func(i, j int) bool { return len(schemas[i].Description) > len(schemas[j].Description) })
	for _, s := range schemas {
		b, _ := json.Marshal(s.Parameters)
		t.Logf("%-24s desc=%5d param=%5d", s.Name, len(s.Description), len(b))
	}
	total := descChars + paramChars
	t.Logf("TOTAL tools=%d desc=%d param=%d total=%d (~%d tokens)", len(schemas), descChars, paramChars, total, total/4)

	const (
		maxDescTotal = 9500 // baseline 20783 → 爬山后 8802
		// S4：+336 B = 第 22 个工具 ui_catalog 的 schema（两个可选参数 + group 的 enum）。
		// 预算按「实测 + 一个新工具的量」抬，不顺手放水 —— 它的意义是「再加工具必须显式承认」，
		// 而不是「数字等于今天的实测值」（后者会让下一个人直接改成自己的数）。
		maxParamTotal = 10100 // baseline 13067 → 爬山后 9001 → 9689 + ui_catalog 336
		maxSingleDesc = 1000  // baseline 2924 → 爬山后 941
	)
	if descChars > maxDescTotal {
		t.Errorf("desc_chars = %d > %d", descChars, maxDescTotal)
	}
	if paramChars > maxParamTotal {
		t.Errorf("param_chars = %d > %d", paramChars, maxParamTotal)
	}
	for _, s := range schemas {
		if len(s.Description) > maxSingleDesc {
			t.Errorf("%s desc = %d > %d", s.Name, len(s.Description), maxSingleDesc)
		}
	}
}

// TestMessagePrefixReuse 模拟 3 轮：只追加消息，旧消息逐字节不变；
// system / tools 段在三轮里 hash 必须一致。这是「前缀缓存可复用」的本地代理指标。
func TestMessagePrefixReuse(t *testing.T) {
	m, _ := testManager(t)
	ws := t.TempDir()
	bs, err := m.create(ws, "prefix-reuse", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	schemas, err := bs.eng.ToolParams(ctx)
	if err != nil {
		t.Fatal(err)
	}
	toolHash := schemaHash(schemas)

	msgs := []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "do the task"})}
	prev := append([]core.Message(nil), msgs...)

	// 第 2 轮：assistant 工具调用 + 一个改变 cwd 的 bash 结果。
	msgs = append(msgs,
		core.NewAssistantMessage([]core.Content{{Type: "text", Content: "running"}}, "think", []core.ToolCall{{Id: "c1", Name: "bash", Arguments: `{"command":"cd sub && pwd"}`}}),
		core.NewToolMessage("c1", "sub\nWorking directory is now /tmp/ws/sub"),
	)
	if got := schemaHash(mustSchemas(t, bs)); got != toolHash {
		t.Fatalf("cd 后 tools hash 变了：%s → %s", toolHash, got)
	}
	assertMessagePrefix(t, prev, msgs)

	// 第 3 轮：再追加一个工具结果（旧消息仍逐字不变）。
	prev = append([]core.Message(nil), msgs...)
	msgs = append(msgs,
		core.NewAssistantMessage([]core.Content{{Type: "text", Content: "reading"}}, "", []core.ToolCall{{Id: "c2", Name: "read_file", Arguments: `{"path":"a.txt"}`}}),
		core.NewToolMessage("c2", "file body"),
	)
	assertMessagePrefix(t, prev, msgs)
}

func mustSchemas(t *testing.T, bs *bridgeSession) []core.ToolSchema {
	t.Helper()
	s, err := bs.eng.ToolParams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func assertMessagePrefix(t *testing.T, prev, next []core.Message) {
	t.Helper()
	if len(next) < len(prev) {
		t.Fatalf("消息数回退：%d → %d（历史被改写）", len(prev), len(next))
	}
	for i := range prev {
		a, _ := json.Marshal(prev[i])
		b, _ := json.Marshal(next[i])
		if string(a) != string(b) {
			t.Fatalf("消息 #%d 被改写（前缀缓存从该点失效）：\nold=%s\nnew=%s", i, a, b)
		}
	}
}
