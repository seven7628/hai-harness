package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/tools"
)

// 这一组用**真引擎**（tools.NewToolEngine + RunBatch）验两件事：
//   1. 引擎的串行判定真的问到了调用级（CallParallelizer），而不是只看工具级声明；
//   2. 判定结果真的落实为并发（峰值 > 1）与独占（峰值 == 1），结果仍按 Id 对齐。
//
// 为什么不用 bash 本身做这件事：解析器/调度器分开测才定位得到问题；bash 的真实
// 耗时冒烟见文件末尾的 manual 用例。

type engineProbe struct {
	tools.BaseTool
	sleep time.Duration

	mu       sync.Mutex
	inflight int
	maxInfl  int
	order    []string
}

func newEngineProbe() *engineProbe {
	return &engineProbe{
		BaseTool: tools.BaseTool{
			Name_:        "probe",
			Description_: "per-call parallelism probe",
			Params_:      tools.Obj(map[string]any{"x": tools.Str("marker")}),
			CanParallel_: false, // 工具级：串行（bash 的保守兜底）
		},
		sleep: 70 * time.Millisecond,
	}
}

// CanParallelCall 只有参数里带 read 的那次调用才允许并行。
func (p *engineProbe) CanParallelCall(_ context.Context, call core.ToolCall) bool {
	return strings.Contains(call.Arguments, "read")
}

func (p *engineProbe) ValidParams(context.Context, string, string) error { return nil }
func (p *engineProbe) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}
func (p *engineProbe) AfterCall(context.Context, core.ToolCall) {}

func (p *engineProbe) Call(_ context.Context, _ string, args string) (string, error) {
	p.mu.Lock()
	p.inflight++
	if p.inflight > p.maxInfl {
		p.maxInfl = p.inflight
	}
	p.order = append(p.order, args)
	p.mu.Unlock()
	time.Sleep(p.sleep)
	p.mu.Lock()
	p.inflight--
	p.mu.Unlock()
	return "ok " + args, nil
}

func (p *engineProbe) peak() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxInfl
}

func (p *engineProbe) reset() {
	p.mu.Lock()
	p.maxInfl, p.order = 0, nil
	p.mu.Unlock()
}

func runProbeBatch(t *testing.T, eng *tools.Engine, marker string, n int) (time.Duration, []core.ToolResult) {
	t.Helper()
	calls := make([]core.ToolCall, 0, n)
	decisions := make(map[string]bool, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s-%d", marker, i)
		calls = append(calls, core.ToolCall{Id: id, Name: "probe", Arguments: fmt.Sprintf(`{"x":%q}`, marker)})
		decisions[id] = true
	}
	start := time.Now()
	res, err := eng.RunBatch(context.Background(), calls, nil, decisions, nil, 0)
	if err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	return time.Since(start), res
}

func TestEngineHonorsPerCallParallelism(t *testing.T) {
	eng := tools.NewToolEngine()
	probe := newEngineProbe()
	eng.RegisterTool(context.Background(), probe)

	// ① 参数判为可并行：三次调用必须重叠（峰值 ≥ 2），而不是排队。
	parMs, parRes := runProbeBatch(t, eng, "read", 3)
	if got := probe.peak(); got < 2 {
		t.Fatalf("调用级放行的批没有并发（峰值 %d）—— 引擎仍在看工具级声明", got)
	}
	if len(parRes) != 3 {
		t.Fatalf("结果条数 = %d, want 3", len(parRes))
	}
	// 结果按 Id 对齐（并发回填最容易错的地方）。
	for i, r := range parRes {
		if want := fmt.Sprintf("read-%d", i); r.Id != want {
			t.Fatalf("第 %d 条结果 id = %q, want %q（并发回填错位）", i, r.Id, want)
		}
	}

	// ② 参数判为独占：三次调用必须串行（峰值 == 1），且明显比并行批更慢。
	probe.reset()
	serMs, serRes := runProbeBatch(t, eng, "write", 3)
	if got := probe.peak(); got != 1 {
		t.Fatalf("调用级判为独占的批并发峰值 = %d, want 1", got)
	}
	if len(serRes) != 3 {
		t.Fatalf("结果条数 = %d, want 3", len(serRes))
	}
	if serMs <= parMs {
		t.Fatalf("独占批（%s）没有比并行批（%s）慢—— 判定没落实到调度", serMs, parMs)
	}
	t.Logf("并行批 %s / 独占批 %s（3 × %s 的探针）", parMs, serMs, probe.sleep)
}

// TestManualBashParallelSmoke 用**真 bash 工具**做一次墙钟冒烟：只读命令并行、写类串行。
// 默认跳过（受机器负载影响），需要时显式开：
//
//	HAI_PARALLEL_SMOKE=1 go test ./tools/builtin/ -run TestManualBashParallelSmoke -v
func TestManualBashParallelSmoke(t *testing.T) {
	if os.Getenv("HAI_PARALLEL_SMOKE") == "" {
		t.Skip("manual smoke：设 HAI_PARALLEL_SMOKE=1 才跑（墙钟受负载影响）")
	}
	dir := t.TempDir()
	// 造一份足够大的只读负载：20 万行让 `sort | wc` 稳定跑到 ~100ms 量级，
	// 不然机器太快、并行与串行的差值淹在调度抖动里（第一版 200 个文件只差 7ms）。
	var buf strings.Builder
	for i := 0; i < 200_000; i++ {
		fmt.Fprintf(&buf, "%08d needle line %d\n", (i*7919)%200_000, i)
	}
	big := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(big, []byte(buf.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	eng := tools.NewToolEngine()
	bash := NewBashTool(dir, 60*time.Second, nil, nil)
	eng.RegisterTool(context.Background(), bash)

	run := func(cmd string, n int) time.Duration {
		calls := make([]core.ToolCall, 0, n)
		decisions := make(map[string]bool, n)
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("c%d", i)
			calls = append(calls, core.ToolCall{Id: id, Name: "bash",
				Arguments: fmt.Sprintf(`{"command":%q}`, cmd)})
			decisions[id] = true
		}
		start := time.Now()
		res, err := eng.RunBatch(context.Background(), calls, nil, decisions, nil, 0)
		if err != nil {
			t.Fatalf("RunBatch: %v", err)
		}
		for _, r := range res {
			if r.IsError {
				t.Fatalf("命令失败：%s", r.Result)
			}
		}
		return time.Since(start)
	}

	readCmd := "sort big.txt | wc -l"
	if !bash.CanParallelCall(context.Background(), core.ToolCall{Name: "bash",
		Arguments: fmt.Sprintf(`{"command":%q}`, readCmd)}) {
		t.Fatalf("只读命令被判成串行：%q", readCmd)
	}
	if bash.CanParallelCall(context.Background(), core.ToolCall{Name: "bash",
		Arguments: `{"command":"touch marker.txt"}`}) {
		t.Fatal("写类命令被判成可并行")
	}

	// 同一命令：1 次的耗时是「单份成本」，4 次并发应当仍在那一个量级的 2.5 倍以内；
	// 若串行（旧行为）会是 4 倍左右。
	one := run(readCmd, 1)
	four := run(readCmd, 4)
	t.Logf("1 次 %s / 4 次并发 %s（串行应 ≈ 4×）", one, four)
	if four >= one*5/2 {
		t.Fatalf("4 次只读命令耗时 %s，接近串行（≈4×%s）—— 真机并行没生效", four, one)
	}
}

// TestManualParallelAudit 用**真实会话里的 bash 命令**回放分类器，回答一个实际问题：
// 这套 allowlist 在真机上到底命中多少（命中率太低 = 功能等于没上线）。
// 默认跳过；需要时显式开：
//
//	python3 -c '...' > /tmp/bash_cmds.json   # JSON 数组，元素是命令字符串
//	HAI_PARALLEL_AUDIT=/tmp/bash_cmds.json go test ./tools/builtin -run TestManualParallelAudit -v
func TestManualParallelAudit(t *testing.T) {
	path := os.Getenv("HAI_PARALLEL_AUDIT")
	if path == "" {
		t.Skip("manual audit：设 HAI_PARALLEL_AUDIT=<commands.json> 才跑")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cmds []string
	if err := json.Unmarshal(raw, &cmds); err != nil {
		t.Fatal(err)
	}
	auditCwd := os.Getenv("HAI_PARALLEL_AUDIT_CWD")
	if auditCwd == "" {
		auditCwd = "/ws"
	}
	safeCount := 0
	rejected := make(map[string]int)
	for _, c := range cmds {
		if parallelSafeCommand(c, auditCwd) {
			safeCount++
			continue
		}
		first := strings.TrimSpace(strings.Fields(c)[0])
		rejected[filepath.Base(first)]++
	}
	t.Logf("命令总数 %d，可并行 %d（%.1f%%）", len(cmds), safeCount, float64(safeCount)*100/float64(len(cmds)))
	type kv struct {
		k string
		v int
	}
	var top []kv
	for k, v := range rejected {
		top = append(top, kv{k, v})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v })
	for i, e := range top {
		if i >= 12 {
			break
		}
		t.Logf("  拒绝 %-24s %d", e.k, e.v)
	}
}

// resProbe 写资源探针：静态串行（写类），但声明本次调用的写资源键。
// 用它验引擎的**资源键调度**：写不同键可并发、同键必须串行、未声明（通配）与谁都不并发。
type resProbe struct {
	tools.BaseTool
	sleep time.Duration
	mu    sync.Mutex
	peak  int
	cur   int
	trace []string
}

func newResProbe() *resProbe {
	return &resProbe{
		BaseTool: tools.BaseTool{
			Name_: "res_probe", Description_: "resource-keyed write probe",
			Params_:      tools.Obj(map[string]any{"path": tools.Str("path"), "wild": tools.Str("wildcard marker")}),
			CanParallel_: false,
		},
		sleep: 60 * time.Millisecond,
	}
}

func (p *resProbe) WriteResourceKeys(_ context.Context, call core.ToolCall) []string {
	var a struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(call.Arguments), &a); err != nil || a.Path == "" {
		return nil // 通配
	}
	return []string{a.Path}
}

func (p *resProbe) ValidParams(context.Context, string, string) error { return nil }
func (p *resProbe) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}
func (p *resProbe) AfterCall(context.Context, core.ToolCall) {}

func (p *resProbe) Call(_ context.Context, _ string, args string) (string, error) {
	p.mu.Lock()
	p.cur++
	if p.cur > p.peak {
		p.peak = p.cur
	}
	p.trace = append(p.trace, args)
	p.mu.Unlock()
	time.Sleep(p.sleep)
	p.mu.Lock()
	p.cur--
	p.mu.Unlock()
	return "ok", nil
}

func (p *resProbe) reset() {
	p.mu.Lock()
	p.peak, p.trace = 0, nil
	p.mu.Unlock()
}

func (p *resProbe) peakInflight() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peak
}

func TestEngineSchedulesByResourceKeys(t *testing.T) {
	eng := tools.NewToolEngine()
	probe := newResProbe()
	eng.RegisterTool(context.Background(), probe)

	batch := func(args ...string) []core.ToolResult {
		calls := make([]core.ToolCall, 0, len(args))
		decisions := make(map[string]bool, len(args))
		for i, a := range args {
			id := fmt.Sprintf("r%d", i)
			calls = append(calls, core.ToolCall{Id: id, Name: "res_probe", Arguments: a})
			decisions[id] = true
		}
		res, err := eng.RunBatch(context.Background(), calls, nil, decisions, nil, 0)
		if err != nil {
			t.Fatalf("RunBatch: %v", err)
		}
		return res
	}

	// ① 写不同文件：应当并发（旧规则：一律串行）
	probe.reset()
	batch(`{"path":"/w/a.txt"}`, `{"path":"/w/b.txt"}`)
	if got := probe.peakInflight(); got < 2 {
		t.Fatalf("写不同文件的并发峰值 = %d, want ≥2（资源键没生效，仍在按「写类一律串行」排队）", got)
	}

	// ② 写同一个文件：必须串行
	probe.reset()
	batch(`{"path":"/w/a.txt"}`, `{"path":"/w/a.txt"}`)
	if got := probe.peakInflight(); got != 1 {
		t.Fatalf("写同一文件的并发峰值 = %d, want 1", got)
	}

	// ③ 通配（未声明资源，如 bash）与写类：必须串行，且顺序不倒
	probe.reset()
	res := batch(`{"path":"/w/a.txt"}`, `{"path":""}`)
	if got := probe.peakInflight(); got != 1 {
		t.Fatalf("通配写与具体写的并发峰值 = %d, want 1（通配必须与任何写冲突）", got)
	}
	if len(res) != 2 || res[0].Id != "r0" || res[1].Id != "r1" {
		t.Fatalf("结果顺序/对齐错：%+v", res)
	}
}
