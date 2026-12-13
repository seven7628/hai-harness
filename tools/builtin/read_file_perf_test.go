package builtin

// read_file 的**有界化**测试（2026-11-17，第 2 步）。
//
// 三个契约：
//  1. **扫描到窗口就停**：读 500 行不该把整个文件读完（改造前为了报一句
//     「N lines total」读全文 ⇒ 读 500 行 = O(N) 磁盘读）。
//  2. **窗口硬钳**：模型显式给 start_line/end_line 也只给 maxLines 行
//     （改造前**没有任何上限** ⇒ 一次调用把整个文件收进内存，99.9% 被引擎扔掉）。
//  3. **超长行不失败**：> 4 MB 的单行（minified bundle / base64 blob）——
//     改造前 bufio.Scanner 报 ErrTooLong ⇒ **整个 read_file 失败**
//     （连前 500 行都看不到）；现在只截断那一行。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/tools"
)

// rfCall 直接调 read_file（不经引擎，输出即模型看到的东西）。
func rfCall(t *testing.T, tool *readFileTool, args string) string {
	t.Helper()
	out, err := tool.Call(context.Background(), "read_file", args)
	if err != nil {
		t.Fatalf("read_file failed: %v", err)
	}
	return out
}

// TestReadFileStopsAtWindow 窗口之后的**超长行**不该被碰到。
//
// 这是「扫描到 end 就停」的**确定性**证据：改造前会一路扫到文件尾，
// 撞上 > 4 MB 的单行 ⇒ ErrTooLong ⇒ 整个 read_file 失败。
func TestReadFileStopsAtWindow(t *testing.T) {
	dir := t.TempDir()
	// 前 650 行正常（第 501 行之后），之后是一行 5 MB 的超长行（改造前必失败）。
	var b strings.Builder
	for i := 1; i <= 650; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	b.WriteString(strings.Repeat("z", 5*1024*1024))
	b.WriteString("\n")
	p := filepath.Join(dir, "late-long.txt")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := newReadFileTool(NewFileTools(dir))
	out := rfCall(t, tool, `{"path":"late-long.txt"}`)
	if !strings.Contains(out, "1: line 1") {
		t.Errorf("应读到窗口内的内容:\n%s", out[:min(len(out), 300)])
	}
	if !strings.Contains(out, "500: line 500") {
		t.Errorf("应读到窗口的最后一行:\n%s", out[:min(len(out), 300)])
	}
	if strings.Contains(out, "zzzzz") {
		t.Errorf("不该读到窗口之外的超长行")
	}
}

// TestReadFileLongLineTruncatedNotFailed 窗口**之内**的超长行：截断后继续，不是失败。
// 32 KB 内容预算下，5 MB 的第一行会占满本次预算；第二行由表头的续读位置给出，
// 而不是硬塞进同一次结果（那会突破预算并让引擎打洞）。
func TestReadFileLongLineTruncatedNotFailed(t *testing.T) {
	dir := t.TempDir()
	// 第 1 行超长（5 MB），后面还有正常行。
	var b strings.Builder
	b.WriteString(strings.Repeat("y", 5*1024*1024))
	b.WriteString("\nafter\n")
	p := filepath.Join(dir, "long.txt")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := newReadFileTool(NewFileTools(dir))
	out := rfCall(t, tool, `{"path":"long.txt"}`)
	// 改造前：整个 read_file 失败（ErrTooLong）⇒ 这里必然是失败。
	if !strings.Contains(out, "1: yyyy") {
		t.Errorf("超长行应被截断后保留前缀:\n%s", out[:min(len(out), 120)])
	}
	if !strings.Contains(out, "use start_line=2 to continue") {
		t.Errorf("预算被第一行占满时应给出续读位置:\n%s", out[:min(len(out), 300)])
	}
	// 续读第二行：证明文件没有被读坏，只是分页。
	out2 := rfCall(t, tool, `{"path":"long.txt","start_line":2}`)
	if !strings.Contains(out2, "2: after") {
		t.Errorf("续读应拿到超长行之后的内容:\n%s", out2[:min(len(out2), 300)])
	}
}

// TestReadFileWindowIsClamped 显式给 end_line 也只给 maxLines 行，并报出续读位置。
func TestReadFileWindowIsClamped(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 1000; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	p := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := newReadFileTool(NewFileTools(dir))
	// 模型要 1..1000000 行 ⇒ 只给 500 行 + 续读指引
	out := rfCall(t, tool, `{"path":"big.txt","start_line":1,"end_line":1000000}`)
	lines := strings.Count(out, "\n:")
	if lines > 510 {
		t.Errorf("窗口应被钳到 500 行，实际约 %d 行", lines)
	}
	if !strings.Contains(out, "at most 500 lines per call; use start_line=501 to continue") {
		t.Errorf("应报出续读位置:\n%s", out[:min(len(out), 300)])
	}
	if !strings.Contains(out, "500: line 500") {
		t.Errorf("应读到第 500 行:\n%s", out[:min(len(out), 300)])
	}
	if strings.Contains(out, "501: line 501") {
		t.Errorf("不该越过窗口:\n%s", out[:min(len(out), 300)])
	}
}

// TestReadFilePagingCoversWholeFile 分页读（start_line 续读）能覆盖整个文件。
func TestReadFilePagingCoversWholeFile(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 1200; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	p := filepath.Join(dir, "mid.txt")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := newReadFileTool(NewFileTools(dir))
	seen := map[int]bool{}
	for start := 1; start <= 1200; start += 500 {
		out := rfCall(t, tool, fmt.Sprintf(`{"path":"mid.txt","start_line":%d}`, start))
		for _, line := range strings.Split(out, "\n") {
			if !strings.Contains(line, ": line ") {
				continue
			}
			n := 0
			if _, err := fmt.Sscanf(line, "%d: line %d", &n, &n); err != nil {
				continue
			}
			if n > 0 {
				seen[n] = true
			}
		}
	}
	if len(seen) != 1200 {
		t.Errorf("分页读应覆盖 1200 行，实际 %d 行", len(seen))
	}
}

// TestReadFileSingleOpenReusesFD 三次文件系统往返 → 一次（结构性改动，行为等价）。
// 这里钉住**行为**：同一次调用仍能正确处理「头是魔数但后面是文本」等边界。
func TestReadFileHeadProbeStillWorks(t *testing.T) {
	dir := t.TempDir()
	// 极短文件（头不足 512 B）
	if err := os.WriteFile(filepath.Join(dir, "tiny.txt"), []byte("ab"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newReadFileTool(NewFileTools(dir))
	out := rfCall(t, tool, `{"path":"tiny.txt"}`)
	if !strings.Contains(out, "1: ab") {
		t.Errorf("短文件应正常读出:\n%s", out)
	}
}

// TestReadFileByteBudgetKeepsContiguousWindow：500 行上限与 32 KB 内容预算**同时生效**时，
// 工具必须返回一段**连续**的行并在表头给出真实的续读位置 —— 不能把 500 行交给引擎去
// 做「头尾保留、中间打洞」（那样模型拿到的首尾行号是断开的，续读提示也对不上）。
func TestReadFileByteBudgetKeepsContiguousWindow(t *testing.T) {
	dir := t.TempDir()
	line := strings.Repeat("a", 180)
	var b strings.Builder
	for i := 1; i <= 500; i++ {
		fmt.Fprintf(&b, "%s%03d\n", line, i) // 每行 ~184 字节 ⇒ 500 行约 92 KB
	}
	p := filepath.Join(dir, "dense.txt")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newReadFileTool(NewFileTools(dir))
	out := rfCall(t, tool, `{"path":"dense.txt"}`)
	if !strings.Contains(out, "content truncated at 32768 bytes") {
		t.Fatalf("应报出 32 KB 内容截断:\n%s", out[:min(len(out), 300)])
	}
	if strings.Contains(out, "bytes omitted from the middle") {
		t.Fatal("工具自身不得让引擎打洞：应返回连续行 + 续读位置")
	}
	// 解析表头里的续读位置。
	var next int
	re := regexp.MustCompile(`use start_line=(\d+) to continue`)
	if m := re.FindStringSubmatch(out); len(m) == 2 {
		next, _ = strconv.Atoi(m[1])
	}
	if next <= 1 || next > 500 {
		t.Fatalf("续读位置非法: %d\n%s", next, out[:min(len(out), 300)])
	}
	if strings.Contains(out, fmt.Sprintf("%d: ", next)) {
		t.Fatalf("第一页不该包含续读位置 %d", next)
	}
	// 第二页必须从 next 开始，且是第一页之后的第一行（连续）。
	out2 := rfCall(t, tool, fmt.Sprintf(`{"path":"dense.txt","start_line":%d}`, next))
	if !strings.Contains(out2, fmt.Sprintf("%d: %s%03d", next, line, next)) {
		t.Fatalf("第二页没有从第 %d 行开始:\n%s", next, out2[:min(len(out2), 300)])
	}
}

// TestReadFileThroughEngineKeepsToolBudget：走引擎（默认 20 KB 头尾截断）时，
// read_file 的 32 KB 连续预算必须优先 —— 结果里不能出现引擎的「中间省略」，
// 否则工具报的 500 行窗口与实际拿到的内容对不上。
func TestReadFileThroughEngineKeepsToolBudget(t *testing.T) {
	dir := t.TempDir()
	line := strings.Repeat("b", 180)
	var b strings.Builder
	for i := 1; i <= 300; i++ { // ~55 KB：超过引擎默认 20 KB，但工具按 32 KB 截断
		fmt.Fprintf(&b, "%s%03d\n", line, i)
	}
	if err := os.WriteFile(filepath.Join(dir, "dense.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	eng := tools.NewToolEngine()
	for _, tl := range NewFileTools(dir).Tools() {
		eng.RegisterTool(context.Background(), tl)
	}
	res := eng.ExecuteOne(context.Background(), core.ToolCall{
		Id: "1", Name: "read_file", Arguments: `{"path":"dense.txt"}`,
	}, tools.ExecuteOpts{})
	if res.IsError {
		t.Fatalf("read_file failed: %s", res.Result)
	}
	if !strings.Contains(res.Result, "content truncated at 32768 bytes") {
		t.Fatalf("工具级 32 KB 预算没生效:\n%s", res.Result[:min(len(res.Result), 300)])
	}
	if strings.Contains(res.Result, "bytes omitted from the middle") {
		t.Fatalf("引擎仍对 read_file 做了头尾截断（ResponseLimitProvider 没接线）")
	}
}
