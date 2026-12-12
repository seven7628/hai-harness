package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/tools"
)

// 这张表就是「bash 什么时候可以并发」的**决定本身**，所以它比实现更值得钉住：
// 放行一条会写盘的命令，代价是两个工具交错改同一个工作区；误判一条只读命令成串行，
// 代价只是少并行几十毫秒。两边不对称 ⇒ 每个新增的放行都必须有一个用例说明理由。
func TestParallelSafeCommand(t *testing.T) {
	safe := []string{
		"ls -la",
		"/bin/ls src",                   // 绝对路径与裸名同权（取 basename）
		"git status --short",            // 只读子命令
		"git -C /repo log --oneline -5", // -C 带值，不能当成子命令
		"git diff HEAD~1 --stat",
		"git remote -v",
		"git branch -l",
		"git stash list",
		"git config --get user.name",
		"grep -rn TODO ./tools",
		"rg -n 'func main' --max-count 5",
		"find . -name '*.go' -type f",
		"cat go.mod | head -20",          // 管道逐段判定：两段都只读
		"wc -l agents/*.go",              // 通配展开只是读
		"sort -u names.txt",              // 不带 -o
		"go list ./...",                  // 只查依赖图，不写产物
		"GOFLAGS=-mod=mod go env GOPATH", // 前置环境变量是合法只读形态
		"jq '.name' package.json",
		"date +%Y-%m-%d",
		// 引号内的结构字符是**字面量**：这是最常见的只读形态，按字符一刀切会让
		// 功能等于没上线（2026-12 自测发现的第一版就是那样）。
		"grep -n 'func main()' agents/agent_loop.go",
		"git log --format='%h %s' -5",
		"echo 'a;b|c'",
		`rg 'panic\\(' tools`,
		// 真机上 92% 的命令以 `cd … && ` 开头（自测数据）：目标 == 当前目录时那条 cd 是
		// no-op，剩下的只读命令应当照常并行。
		"cd /ws && git status --short",
		"cd /ws && grep -rn 'func main()' tools | head -20",
		"cd /ws && ls tools/builtin",
		// 无害重定向（真实命令里 37% 带）：丢弃到 /dev/null、fd 复制。
		"grep -rn x . 2>/dev/null",
		"grep -rn x . 2>&1 | head -5",
		"cat 2>/dev/null go.mod",
		// sed 的只读形态：-n + 数字地址 + p。
		"sed -n '1,120p' tools/builtin/builtin.go",
		"sed -n 1,60p x.go",
		// 段内顺序由 shell 自己保证（短路语义不变），整条只读 ⇒ 命令之间可并发。
		"cat a && ls",
		"cat a; ls",
		"cat a || ls",
		"ls\ngit status",
	}
	for _, cmd := range safe {
		if !parallelSafeCommand(cmd, "/ws") {
			t.Errorf("应当允许并行：%q", cmd)
		}
	}

	unsafe := []struct{ cmd, why string }{
		{"", "空命令没有可并行的东西"},
		{"rm -rf dist", "写盘"},
		{"mv a b", "写盘"},
		{"cp a b", "写盘"},
		{"git commit -m x", "改 refs"},
		{"git checkout main", "改工作区"},
		{"git branch -D old", "删分支（同名程序的写形态）"},
		{"git diff --output=x.patch", "git 里少数直接写文件的选项"},
		{"sed -i s/a/b/ x.go", "编辑器"},
		{"python3 x.py", "解释器：能执行任意代码"},
		{"node -e 'x'", "解释器"},
		{"awk '{print}' f", "解释器（system() 可执行任意命令）"},
		{"xargs rm", "能把上游结果变成任意命令"},
		{"echo hi > f", "重定向"},
		{"cat a < b", "输入重定向（同属结构字符）"},
		{"cat a &", "后台"},
		{"echo $(whoami)", "命令替换"},
		{"cat `ls`", "命令替换"},
		{"find . -delete", "find 的写形态"},
		{"find . -exec ls +", "find 的执行形态"},
		{"rg --pre ./hook needle", "rg 的执行入口"},
		{"fd -x rm", "fd 的执行入口"},
		{"sort -o out in", "sort 的写入口"},
		{"tree -o out", "tree 的写入口"},
		{"tail -f log", "永不返回，会占死并行槽"},
		{"cd src", "改会话 cwd（共享状态）"},
		{"npm test", "包管理器/构建器"},
		{"go build ./...", "写构建产物"},
		{"go test ./...", "会跑被测代码"},
		{"curl https://example.com", "网络 + 可能写盘"},
		{"echo \"$(rm -rf x)\"", "双引号里的命令替换照样会被 shell 执行"},
		{"echo ${HOME:-/tmp}", "参数展开可能内含命令（保守）"},
		{"ls 'unclosed", "引号没闭合：说不清哪些是字面量"},
		{"go env -w GOPATH=/tmp/x", "go env -w 会写环境配置"},
		{"tail --follow=name log", "tail 的 follow 长选项（永不返回）"},
		{"cd /other && git status", "cd 会改会话 cwd（共享状态）"},
		{"cd /ws && rm -rf dist", "前缀无害，但后半段写盘"},
		{"cd /ws; ls", "分号 = 多语句"},
		{"cd /ws", "只有 cd：没有可并行的部分，且改状态"},
		{"cd $HOME && ls", "目标不是字面量"},
		{"echo hi > /tmp/out.txt", "写到真实文件"},
		{"cat a && grep b . || ls; rm x", "链里只要有一段写盘，整条就不安全"},
		{"cat a & ", "单个 & 是后台"},
		{"git status && git commit -m x", "链里出现写 refs 的子命令"},
		{"echo hi >/dev/nullx", "目标是别的文件（不是 /dev/null）"},
		{"cat < a.txt", "输入重定向/heredoc 一律不安全"},
		{"sed -i 's/a/b/' x.go", "sed 原地改写"},
		{"sed -n '1,5w out.txt' x", "sed 的 w 命令会写文件"},
		{"grep x . 2>&1 > out.txt", "剥掉无害的那半之后仍有写盘重定向"},
	}
	for _, c := range unsafe {
		if parallelSafeCommand(c.cmd, "/ws") {
			t.Errorf("不该允许并行（%s）：%q", c.why, c.cmd)
		}
	}
}

// TestBashCanParallelCall 调用级判定必须经过参数（这正是 2026-12 报障要的那一层：
// 「看具体命令」，而不是看工具名）。
func TestBashCanParallelCall(t *testing.T) {
	tool := NewBashTool("", 0, nil, nil)
	cases := []struct {
		args string
		want bool
	}{
		{`{"command":"git status --short"}`, true},
		{`{"command":"go build ./..."}`, false},
		{`{"command":"ls","run_in_background":true}`, false},
		{`{"command":""}`, false},
		{`not json`, false},
	}
	for _, c := range cases {
		got := tool.CanParallelCall(context.Background(), core.ToolCall{Name: "bash", Arguments: c.args})
		if got != c.want {
			t.Errorf("CanParallelCall(%s) = %v, want %v", c.args, got, c.want)
		}
	}
	// 工具级声明仍是 false：调用级接口是**更细**的判定，不是把 bash 整体改成并行
	// （任何没实现接口的调度点、或没命中 allowlist 的命令，都还落在串行上）。
	if tool.CanParallel() {
		t.Fatal("bash 的工具级声明必须保持 false（保守兜底）")
	}
}

// TestParallelHitRateOnRealCommands 真实命令样本的**命中率回归**。
//
// 为什么需要这条：判据收窄到「等于没上线」时，单测全绿也发现不了 —— 第一版在 1249 条
// 真实命令上只有 0.4% 命中（因为 92% 的命令以 `cd … &&` 开头）。样本来自
// `~/.go-code/events` 的 tool_run_start arguments（脱敏抽样 200 条，见 fixtures/）。
//
// 阈值取 35%：当前实测 41.8%，留出余量；低于它说明判据又回到了「只认理想形态」。
func TestParallelHitRateOnRealCommands(t *testing.T) {
	raw, err := os.ReadFile("fixtures/bash_commands_real.json")
	if err != nil {
		t.Fatalf("读样本失败: %v", err)
	}
	var fixture struct {
		Cwd      string   `json:"cwd"`
		Commands []string `json:"commands"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("样本不是预期 JSON: %v", err)
	}
	if len(fixture.Commands) < 100 {
		t.Fatalf("样本太少（%d 条），判据回归没有意义", len(fixture.Commands))
	}
	safe := 0
	for _, c := range fixture.Commands {
		if parallelSafeCommand(c, fixture.Cwd) {
			safe++
		}
	}
	rate := float64(safe) * 100 / float64(len(fixture.Commands))
	t.Logf("真实命令命中率 %.1f%%（%d/%d）", rate, safe, len(fixture.Commands))
	if rate < 35 {
		t.Fatalf("命中率掉到 %.1f%%（阈值 35%%）—— 判据被收窄成「等于没上线」，检查 cd 前缀/无害重定向/分隔符处理", rate)
	}
}

// TestRealWriteToolsDeclareResources 真写类工具必须声明资源键（否则资源调度对它们无效，
// 两个写不同文件的 write_file 又会互相排队）。
func TestRealWriteToolsDeclareResources(t *testing.T) {
	dir := t.TempDir()
	ft := NewFileTools(dir)
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")

	var w tools.CallResourceKeyer = newWriteFileTool(ft)
	keys := w.WriteResourceKeys(context.Background(), core.ToolCall{Name: "write_file",
		Arguments: fmt.Sprintf(`{"path":%q,"content":"x"}`, a)})
	if len(keys) != 1 || keys[0] != a {
		t.Fatalf("write_file 的资源键 = %v, want [%s]", keys, a)
	}

	var e tools.CallResourceKeyer = newEditFileTool(ft)
	keys = e.WriteResourceKeys(context.Background(), core.ToolCall{Name: "edit_file",
		Arguments: fmt.Sprintf(`{"path":%q,"old_string":"x","new_string":"y"}`, b)})
	if len(keys) != 1 || keys[0] != b {
		t.Fatalf("edit_file 的资源键 = %v, want [%s]", keys, b)
	}

	// 越界路径解析失败 ⇒ nil（通配，保守）
	keys = w.WriteResourceKeys(context.Background(), core.ToolCall{Name: "write_file",
		Arguments: `{"path":"../../etc/passwd","content":"x"}`})
	if keys != nil {
		t.Fatalf("越界路径应当不给资源键（通配），实际 %v", keys)
	}
}
