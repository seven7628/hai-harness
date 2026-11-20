package artifacts

import (
	"strings"
	"testing"
)

// guard_test.go —— 写守卫的判定矩阵（V2 §8.2 / §20.3「守卫（direct）/（bash）/（嵌套）」
// 三条端到端断言在引擎侧的对照用例）。
//
// 这里只测纯函数：激活/解除的生命周期在 bridge，装配在 tools/engine.go（WithWriteGuard）。

const guardWS = "/ws/demo"

func TestGuardInactivePassesEverything(t *testing.T) {
	g := NewGuard()
	cases := []struct {
		name string
		args string
	}{
		{"write_file", `{"path":"anywhere/else.html","content":"x"}`},
		{"edit_file", `{"path":"other.css","old_string":"a","new_string":"b"}`},
		{"bash", `{"command":"rm -rf /"}`},
		{"run_python", `{"script":"open('x','w')"}`}, // 未声明 outputs
	}
	for _, c := range cases {
		if blocked, reason := g.Check("s1", c.name, []byte(c.args)); blocked {
			t.Fatalf("未激活守卫不得拦截 %s: %s", c.name, reason)
		}
	}
	if g.Active("s1") {
		t.Fatal("未激活的会话 Active 应为 false")
	}
}

func TestGuardFileWriteScope(t *testing.T) {
	g := NewGuard()
	g.Activate("s1", guardWS, []string{
		"artifacts/landing/index.html",
		"artifacts/landing/site.css",
	})

	allowed := []string{
		`{"path":"artifacts/landing/index.html"}`,
		`{"path":"./artifacts/landing/site.css"}`,
		`{"path":"artifacts/landing/../landing/site.css"}`,
		`{"path":"/ws/demo/artifacts/landing/index.html"}`,
	}
	for _, args := range allowed {
		if blocked, reason := g.Check("s1", "write_file", []byte(args)); blocked {
			t.Fatalf("选区内路径应放行 %s: %s", args, reason)
		}
	}

	blocked := []struct {
		tool string
		args string
	}{
		{"write_file", `{"path":"artifacts/landing/other.js"}`},
		{"edit_file", `{"path":"src/main.go"}`},
		{"write_file", `{"path":"../outside.txt"}`},
		{"write_file", `{"path":"artifacts/landing/../../escape.txt"}`},
		{"write_file", `{"path":"/ws/other/index.html"}`}, // 绝对路径在工作区外
		{"write_file", `{"path":""}`},                     // 拿不到路径 → fail closed
		{"edit_file", `{}`},
	}
	for _, c := range blocked {
		if ok, _ := g.Check("s1", c.tool, []byte(c.args)); !ok {
			t.Fatalf("越界写入必须被拒: %s %s", c.tool, c.args)
		}
	}
}

func TestGuardBashAlwaysBlocked(t *testing.T) {
	g := NewGuard()
	g.Activate("s1", guardWS, []string{"artifacts/landing/index.html"})
	blocked, reason := g.Check("s1", "bash", []byte(`{"command":"ls"}`))
	if !blocked {
		t.Fatal("选区任务期间 bash 必须整体拒绝")
	}
	if !strings.Contains(reason, "先结束选区任务") {
		t.Fatalf("bash 的 reason 必须说明「先结束选区任务」: %q", reason)
	}
	// 外来命名同样拦（不能被别名绕过）。
	if ok, _ := g.Check("s1", "Bash", []byte(`{"command":"ls"}`)); !ok {
		t.Fatal("别名 Bash 也必须被拒")
	}
	if ok, _ := g.Check("s1", "Write", []byte(`{"path":"x.html"}`)); !ok {
		t.Fatal("别名 Write 也必须按 write_file 判定")
	}
}

func TestGuardRunPythonOutputs(t *testing.T) {
	g := NewGuard()
	g.Activate("s1", guardWS, []string{"artifacts/landing/index.html", "artifacts/landing/site.css"})

	blocked, reason := g.Check("s1", "run_python", []byte(`{"script":"..."}`))
	if !blocked || !strings.Contains(reason, "outputs") {
		t.Fatalf("未声明 outputs 的 run_python 必须被拒: blocked=%v reason=%q", blocked, reason)
	}
	if ok, _ := g.Check("s1", "run_python", []byte(`{"script":"...","outputs":[]}`)); !ok {
		t.Fatal("outputs 为空数组等同未声明 → 必须被拒")
	}
	if ok, _ := g.Check("s1", "run_python", []byte(
		`{"script":"...","outputs":["artifacts/landing/index.html","/ws/demo/artifacts/landing/site.css"]}`)); ok {
		t.Fatal("全部 outputs ⊆ Allowed 时应放行")
	}
	if ok, _ := g.Check("s1", "run_python", []byte(
		`{"script":"...","outputs":["artifacts/landing/index.html","artifacts/landing/evil.js"]}`)); !ok {
		t.Fatal("有一个 output 越界就必须整体拒绝")
	}
	// 语法坏掉的参数：无从判定 ⇒ 拒（fail closed）。
	if ok, _ := g.Check("s1", "run_python", []byte(`{"outputs":`)); !ok {
		t.Fatal("参数非法 JSON 时必须拒绝")
	}
}

func TestGuardReadsAndOtherToolsPass(t *testing.T) {
	g := NewGuard()
	g.Activate("s1", guardWS, []string{"artifacts/landing/index.html"})
	for _, name := range []string{"read_file", "grep", "glob", "artifact_get", "todo_add", "agent_spawn"} {
		if blocked, reason := g.Check("s1", name, []byte(`{"path":"src/main.go"}`)); blocked {
			t.Fatalf("非写型工具 %s 必须放行: %s", name, reason)
		}
	}
}

func TestGuardEmptyAllowedDeniesAllWrites(t *testing.T) {
	g := NewGuard()
	g.Activate("s1", guardWS, nil)
	if !g.Active("s1") {
		t.Fatal("空 allowed 也是激活状态")
	}
	for _, c := range []struct{ tool, args string }{
		{"write_file", `{"path":"artifacts/landing/index.html"}`},
		{"edit_file", `{"path":"a.css"}`},
		{"run_python", `{"script":"x","outputs":["a.css"]}`},
		{"bash", `{"command":"ls"}`},
	} {
		if ok, _ := g.Check("s1", c.tool, []byte(c.args)); !ok {
			t.Fatalf("空 Allowed = 全拒，%s 却放行了", c.tool)
		}
	}
}

func TestGuardDeactivateRestoresWrites(t *testing.T) {
	g := NewGuard()
	g.Activate("s1", guardWS, []string{"artifacts/landing/index.html"})
	if ok, _ := g.Check("s1", "write_file", []byte(`{"path":"src/main.go"}`)); !ok {
		t.Fatal("激活期间越界写应被拒")
	}
	g.Deactivate("s1")
	if g.Active("s1") {
		t.Fatal("Deactivate 后 Active 应为 false")
	}
	if blocked, reason := g.Check("s1", "write_file", []byte(`{"path":"src/main.go"}`)); blocked {
		t.Fatalf("解除后同一会话的越界写应恢复放行: %s", reason)
	}
	if blocked, _ := g.Check("s1", "bash", []byte(`{"command":"ls"}`)); blocked {
		t.Fatal("解除后 bash 应恢复放行")
	}
	// allowedPaths 保留到下次激活（审计用）。
	if got := g.AllowedPaths("s1"); len(got) != 1 || got[0] != "artifacts/landing/index.html" {
		t.Fatalf("Deactivate 后应保留 allowedPaths 以便审计: %v", got)
	}
}

func TestGuardExtendMergesUnion(t *testing.T) {
	g := NewGuard()
	g.Activate("s1", guardWS, []string{"artifacts/landing/index.html"})
	g.Extend("s1", []string{"/ws/demo/artifacts/landing/site.css", "artifacts/landing/index.html"})
	if got := g.AllowedPaths("s1"); len(got) != 2 {
		t.Fatalf("Extend 应是并集（去重）: %v", got)
	}
	if blocked, reason := g.Check("s1", "write_file", []byte(`{"path":"artifacts/landing/site.css"}`)); blocked {
		t.Fatalf("追加选区的文件应放行: %s", reason)
	}
	// 从未激活的会话：Extend 即激活（相对路径可归一化）。
	g.Extend("s2", []string{"docs/a.md"})
	if !g.Active("s2") {
		t.Fatal("Extend 到未激活会话应建立激活范围")
	}
	if blocked, reason := g.Check("s2", "write_file", []byte(`{"path":"docs/a.md"}`)); blocked {
		t.Fatalf("s2 选区内写应放行: %s", reason)
	}
	if blocked, _ := g.Check("s2", "write_file", []byte(`{"path":"docs/b.md"}`)); !blocked {
		t.Fatal("s2 的越界写应被拒")
	}
}

func TestGuardPerSessionIsolation(t *testing.T) {
	g := NewGuard()
	g.Activate("s1", guardWS, []string{"artifacts/landing/index.html"})
	if blocked, _ := g.Check("s2", "write_file", []byte(`{"path":"src/main.go"}`)); blocked {
		t.Fatal("A 会话的守卫不得影响 B 会话")
	}
	if blocked, _ := g.Check("s2", "bash", []byte(`{"command":"ls"}`)); blocked {
		t.Fatal("A 会话的 bash 拦截不得外溢到 B 会话")
	}
}

func TestGuardNormalizeAgainstRoot(t *testing.T) {
	cases := []struct {
		root, in, want string
		wantErr        bool
	}{
		{guardWS, "/ws/demo/artifacts/a/index.html", "artifacts/a/index.html", false},
		{guardWS, "artifacts/a/index.html", "artifacts/a/index.html", false},
		{guardWS, "./artifacts/./a/index.html", "artifacts/a/index.html", false},
		{guardWS, "artifacts/a/../a/index.html", "artifacts/a/index.html", false},
		{guardWS, "/ws/demo", "", true}, // root 自身不是文件
		{guardWS, "/ws/other/index.html", "", true},
		{guardWS, "../x", "", true},
		{guardWS, "artifacts/../../x", "", true},
		{guardWS, "", "", true},
		{"", "a.css", "a.css", false}, // 无 root：相对路径照常
		{"", "/abs/a.css", "", true},  // 无 root：绝对路径无锚点可比 → 拒
	}
	for _, c := range cases {
		got, err := normalizeAgainstRoot(c.root, c.in)
		if c.wantErr {
			if err == nil {
				t.Fatalf("normalizeAgainstRoot(%q, %q) 应报错，却得到 %q", c.root, c.in, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Fatalf("normalizeAgainstRoot(%q, %q) = (%q, %v), want %q", c.root, c.in, got, err, c.want)
		}
	}
}
