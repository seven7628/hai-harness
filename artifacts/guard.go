package artifacts

// guard.go —— 写守卫的纯函数部分（V2 §8.2 / N14）。
//
// 守卫限制的是**写入范围**，不是"选区范围"：选区任务激活期间，引擎执行前闸
// （tools/engine.go execute → WithWriteGuard）把每一次写型调用交给这里的 Check，
// 只有目标路径落在本次选区产物的文件集合（`Version.Files` 全集）里才放行。
//
// 三条容易搞反的地方（§8.2 逐条钉死）：
//  1. 不是只有 artifact_edit 才校验 —— write_file / edit_file 也必须过；
//     否则模型绕过守卫直接写。
//  2. bash 没有结构化路径 ⇒ 选区任务期间**整体拒绝**（无法逐个判定就不能放行）。
//  3. run_python 只在**声明的 outputs 全部 ⊆ allowed** 时放行；未声明 outputs
//     与 bash 同等对待。
//
// 本文件只做判定，不含任何装配（装配在引擎侧）：纯函数才好测，也才不会在
// "谁激活守卫"这件事上出现第二个真相源（唯一 activator = bridge 的选区提交）。

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Scope 一次选区任务的写范围（§8.2 生命周期表的 `{active, allowedPaths}`）。
//
// allowedPaths 的键统一是**工作区根相对 posix** 路径：绝对路径一律先归一化再比较，
// 否则 `/ws/a.css` 与 `a.css` 会被判成两个不同的文件（同一路径的两种写法就是
// 守卫最大的漏点）。
type Scope struct {
	Active  bool
	Allowed map[string]bool // 键 = 工作区根相对 posix
}

// Guard 写守卫的会话级状态（per-session：A 会话的守卫绝不影响 B 会话）。
//
// 零值不可用（map 需要初始化），一律经 NewGuard 构造。
type Guard struct {
	mu     sync.Mutex
	scopes map[string]Scope  // sid → 范围
	roots  map[string]string // sid → 工作区根（Check 归一化绝对路径时唯一依据）
}

// NewGuard 构造一个所有会话都未激活的守卫。
func NewGuard() *Guard {
	return &Guard{
		scopes: map[string]Scope{},
		roots:  map[string]string{},
	}
}

// Activate 激活 sess 的选区守卫：root 是工作区根（绝对路径），allowed 是允许写入的
// 路径集合（相对 posix 或 root 内的绝对路径，两种写法都会归一化）。
//
// 归一化不了的条目（`..` 逃逸、无法落在 root 内的绝对路径）**丢弃并保留其余**：
// 激活路径没有 error 返回值，而"一个坏条目让整次激活失败"会让守卫静默变成
// 未激活（= 全放行），那是更糟的失败方向。
func (g *Guard) Activate(sid, root string, allowed []string) {
	if g == nil {
		return
	}
	allowedSet := g.normalize(root, allowed)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.scopes[sid] = Scope{Active: true, Allowed: allowedSet}
	g.roots[sid] = root
}

// Extend 把一批路径并入 sess 现有范围（同一 run 内追加选区）。
//
// 会话此前没有激活过 → 以本次集合建一个激活范围（"追加选区"的语义就是激活写范围）；
// root 沿用该会话最后一次 Activate 的值（Extend 没有 root 参数），因此绝对路径在
// 从未激活过的会话里无法归一化、会被丢弃 —— 调用方应直接给相对 posix。
func (g *Guard) Extend(sid string, allowed []string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	root := g.roots[sid]
	g.mu.Unlock()

	extra := g.normalize(root, allowed)

	g.mu.Lock()
	defer g.mu.Unlock()
	scope := g.scopes[sid]
	if scope.Allowed == nil {
		scope.Allowed = map[string]bool{}
	}
	for p := range extra {
		scope.Allowed[p] = true
	}
	scope.Active = true
	g.scopes[sid] = scope
}

// Deactivate 解除 sess 的守卫（AgentEnd / 用户停止 / 出错结束）。
//
// allowedPaths **保留**到下次 Activate 以便审计（§8.2 生命周期表最后一行）：
// 只把 Active 置 false，零成本（无激活 = 放行）。
func (g *Guard) Deactivate(sid string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	scope := g.scopes[sid]
	scope.Active = false
	g.scopes[sid] = scope
}

// Active 报告 sess 的守卫当前是否激活。
func (g *Guard) Active(sid string) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.scopes[sid].Active
}

// AllowedPaths 返回 sess 允许写入的路径（排序后的快照，供审计/日志/测试）。
// 未激活的会话同样返回已保留的集合（可能为空）。
func (g *Guard) AllowedPaths(sid string) []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	scope := g.scopes[sid]
	out := make([]string, 0, len(scope.Allowed))
	for p := range scope.Allowed {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// Check 判定一次工具调用是否被守卫拦下（§8.2 的四条规则）。
//
// 返回 (blocked, reason)：blocked=true 时 reason 是给模型看的 tool_result 正文
// （模型据此改路径或结束选区任务，而不是盲试)。
func (g *Guard) Check(sid, toolName string, args []byte) (blocked bool, reason string) {
	if g == nil {
		return false, ""
	}
	g.mu.Lock()
	scope := g.scopes[sid]
	root := g.roots[sid]
	allowed := make(map[string]bool, len(scope.Allowed))
	for p := range scope.Allowed {
		allowed[p] = true
	}
	g.mu.Unlock()

	if !scope.Active {
		return false, "" // 规则 1：无激活范围 → 放行
	}

	switch canonicalWriteTool(toolName) {
	case toolWriteFile, toolEditFile:
		return checkFileWrite(allowed, root, args)
	case toolRunPython:
		return checkRunPython(allowed, root, args)
	case toolBash:
		// 规则 4：bash 没有结构化路径，无法逐个判定 ⇒ 整体拒绝。
		return true, "选区任务只允许修改选中的文件；需要跑命令请先结束选区任务（bash 在选区任务期间一律被拒绝）"
	}
	// 规则 5：非写型工具（read_file/grep/artifact_* 等）放行 —— 守卫只限制写入范围。
	return false, ""
}

// 守卫认得的工具名（canonical 形态）。
const (
	toolWriteFile = "write_file"
	toolEditFile  = "edit_file"
	toolRunPython = "run_python"
	toolBash      = "bash"
)

// canonicalWriteTool 把模型常用的外来命名（Claude Code 风格 Write/Edit/Bash）
// 归一到本 harness 的工具名。
//
// 为什么守卫自己也要归一化（引擎 GetTool 已经做过别名解析）：守卫是**安全边界**，
// 不能依赖"上游一定解析过"——别名漏一次就是一条静默绕过路径（`Write` 会被当成
// 未知工具放行）。大小写不敏感，且 `Bash`/`bash` 同义。
func canonicalWriteTool(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "write", "write_file", "create_file":
		return toolWriteFile
	case "edit", "edit_file", "str_replace", "str_replace_editor":
		return toolEditFile
	case "bash", "shell", "run_shell", "exec":
		return toolBash
	case "run_python", "python":
		return toolRunPython
	}
	return n
}

// fileWriteArgs write_file / edit_file 里与路径有关的字段（file_path 是外部命名习惯）。
type fileWriteArgs struct {
	Path     string `json:"path"`
	FilePath string `json:"file_path"`
}

// checkFileWrite 规则 2：write_file / edit_file 的目标路径（归一化后）必须在 Allowed。
func checkFileWrite(allowed map[string]bool, root string, args []byte) (bool, string) {
	var a fileWriteArgs
	_ = json.Unmarshal(args, &a) // 语法错误交给引擎的 ValidParams 报；这里只判路径
	p := a.Path
	if strings.TrimSpace(p) == "" {
		p = a.FilePath
	}
	if strings.TrimSpace(p) == "" {
		// 拿不到目标路径就无从判定 ⇒ 拒（fail closed）。
		return true, "选区任务只允许修改选中的文件，但本次调用没有给出 path，无法判定写入范围；需要写别的文件请先结束选区任务"
	}
	rel, err := normalizeAgainstRoot(root, p)
	if err != nil {
		return true, fmt.Sprintf(
			"选区任务只允许修改选中的文件：%q 不在本次选区范围内（%v）；需要写别的文件请先结束选区任务",
			p, err)
	}
	if !allowed[rel] {
		return true, fmt.Sprintf(
			"选区任务只允许修改选中的文件：%q 不在本次选区范围内；需要写别的文件请先结束选区任务",
			rel)
	}
	return false, ""
}

// runPythonArgs run_python 的产物声明（只有 outputs 参与守卫判定）。
type runPythonArgs struct {
	Outputs []string `json:"outputs"`
}

// checkRunPython 规则 3：声明的 outputs **全部** ⊆ Allowed；未声明（或声明为空）→ 拒。
func checkRunPython(allowed map[string]bool, root string, args []byte) (bool, string) {
	var a runPythonArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return true, "选区任务只允许修改选中的文件，但 run_python 的参数不是合法 JSON，无法判定 outputs；需要跑脚本请先结束选区任务"
	}
	if len(a.Outputs) == 0 {
		return true, "选区任务只允许修改选中的文件：run_python 必须声明 outputs，且每一项都落在本次选区内；未声明 outputs 的脚本无法判定写入范围，请先结束选区任务"
	}
	for _, raw := range a.Outputs {
		rel, err := normalizeAgainstRoot(root, raw)
		if err != nil {
			return true, fmt.Sprintf(
				"选区任务只允许修改选中的文件：run_python 的 output %q 不在本次选区范围内（%v）；需要写别的文件请先结束选区任务",
				raw, err)
		}
		if !allowed[rel] {
			return true, fmt.Sprintf(
				"选区任务只允许修改选中的文件：run_python 的 output %q 不在本次选区范围内；需要写别的文件请先结束选区任务",
				rel)
		}
	}
	return false, ""
}

// normalize 把一批路径归一化成 root 相对 posix 集合；归一化失败的条目丢弃。
func (g *Guard) normalize(root string, paths []string) map[string]bool {
	out := make(map[string]bool, len(paths))
	for _, p := range paths {
		rel, err := normalizeAgainstRoot(root, p)
		if err != nil {
			continue
		}
		out[rel] = true
	}
	return out
}

// normalizeAgainstRoot 把绝对/相对路径统一成「工作区根相对 posix」。
//
// 三条规则（与 §1.4 的路径身份归一化同一约定）：
//   - root 内的绝对路径 → 相对 posix；
//   - 相对路径（含 `./x`、`a/../b`）→ 按 root 解析后取相对，`..` 逃逸即拒绝；
//   - root 外的绝对路径 → 拒绝（ErrInvalidPath 家族：守卫不接受工作区外的写）。
func normalizeAgainstRoot(root, p string) (string, error) {
	raw := strings.TrimSpace(p)
	if raw == "" {
		return "", fmt.Errorf("%w: empty path", ErrInvalidPath)
	}
	if strings.Contains(raw, "\x00") {
		return "", fmt.Errorf("%w: path contains NUL", ErrInvalidPath)
	}
	slash := strings.ReplaceAll(raw, "\\", "/")
	if root != "" && filepath.IsAbs(filepath.FromSlash(slash)) {
		rootClean := filepath.Clean(root)
		abs := filepath.Clean(filepath.FromSlash(slash))
		relOS, err := filepath.Rel(rootClean, abs)
		if err != nil {
			return "", fmt.Errorf("%w: %q is outside the workspace", ErrInvalidPath, p)
		}
		if relOS == "." || relOS == ".." || strings.HasPrefix(relOS, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("%w: %q is outside the workspace", ErrInvalidPath, p)
		}
		return NormalizeRel(filepath.ToSlash(relOS))
	}
	// 相对路径：NormalizeRel 会清掉 `./`、折叠 `a/../b`，并拒绝 `..` 逃逸与绝对路径
	// （root 为空时也要拒绝绝对路径 —— 那时没有锚点可比，宁可拒绝）。
	rel, err := NormalizeRel(slash)
	if err != nil {
		return "", err
	}
	return path.Clean(rel), nil
}
