package agents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// 产出文件采集器（Artifacts，2026-09-15）：per-Run 收集**本 run 自己写下的文件**，
// 供 AgentEnd.Artifacts 携带给宿主渲染「本次产出」卡片（本地客户端：路径可直接打开）。
//
// 两条来源，归属判据相同（只认本 AgentRun）：
//   - **归因**：write_file/edit_file/run_python 回传的结构化 Diff（tools.ToolDiffProvider
//     → engine 填入 events.ToolResponse.Diff，见 tools/types.go）。Diff.Path 由工具在自己
//     写盘/执行后算出，是唯一可靠的路径来源（工具 args 可能是脚本源码、result 可能是
//     stdout，字符串解析必然误报）；白名单是第二道闸门 —— 未来某个工具若无意中带上
//     Diff，不会悄悄混进产出卡；新工具接入时在此登记。
//   - **发现**：开始快照 ↔ 收尾快照的 diff（bash / 构建 / 脚本 / 外部写入都只在这里
//     可见）。快照是工作区级的，**没有写入者身份**，所以只吸收 mtime 落在本 run 写工具
//     执行窗口内、且未被别的 session/run 认领的路径（见 attributable）。
//
// 只读操作（read_file / grep / 只读 bash）不产生产出：没有写工具窗口，快照里的一切
// 都被 attributable 挡掉 —— 用户 2026-11 报障「只读 run 的产出卡里冒出 50 个 .go」。
//
// 为什么必须**运行中捕获**而不是结束后盘点：
//
//	core.ToolResult 不含 Diff 字段（core/tool.go）——Diff 只存在于事件层的
//	events.ToolResponse（engine 经 ToolDiffProvider 填入）。AgentEnd 组装时无法
//	从 ac 的任何既有状态反推 ± 行数，故必须在 ToolResponse 经过时截获。
//
// 归因通道零额外 IO：size/lines/指纹已由**工具侧**算好（write/edit 在写入时从内存
// 内容算，tools/builtin/diff.go finalizeDiff；run_python 在执行后按声明的 outputs 读回
// 文件算），事件回调里只做内存聚合。发现通道的收尾 stat 是单次 lstat（mtime/size），
// 不在 watcher 回调里，也不会读文件内容 —— 不存在「IO 阻塞事件流」或「大文件拖慢收尾」。
const maxArtifacts = 50 // 单轮产出上限（超出置 ArtifactsTruncated）

// artifactDelta 一次工具调用对某文件的变更记录（原始累积项，未合并）。
type artifactDelta struct {
	path    string
	created bool
	added   int
	removed int
	size    int64
	lines   int64
	sha256  string
}

// artifactCollector 输出累积器（per-Run，AgentContext 持有）。
//
// 并发：并行工具批会由各自 goroutine 并发调用事件 handler（tools/engine.go 每个
// 调用一个 goroutine，handler 在 execute 内被调用），故累积必须加锁。锁只保护
// 累积；最终顺序在 collect 时统一重排（不依赖 goroutine 调度，保证确定性）。
//
// 归属（2026-11 用户报障「跨 Session / 跨 AgentRun 串台」）：
//
//	采集器只认**本 run 自己的写工具窗口**。三条判据缺一不可：
//	  ① 事件自带的 RunId 必须等于本 run（子 run 的 ToolResponse 会经 subagent
//	     把 tc.Handler 原样流进父 handler —— 不判 RunId，子 run 的 write_file
//	     会同时记进父 run 的清单，用户看到的就是「前一轮的结果汇总到后一轮」）；
//	  ② 快照 diff 发现的落盘，其 mtime 必须落在本 run 的某个写工具窗口内
//	     （bash / run_python / write_file / edit_file 的执行区间）。快照是工作区
//	     级的：别的会话、后台任务、用户自己的 git checkout 都会出现在 diff 里，
//	     没有窗口判据就会被算成本轮产出（用户 2026-11 截图：只读 run 出现 50 个 .go）；
//	  ③ bash 窗口再按**实际工作目录**（core.ExecStatus.Cwd）收紧：目录之外的
//	     落盘必须在命令文本里精确点名（`pandoc -o ../out.html`）才算数。
//	     只读命令（`cd worktree && rg ...`）即使窗口恰好罩住别的进程的写盘，
//	     工作目录判据也能把它挡掉。
type artifactCollector struct {
	root      string // 工作区根（显示路径归一化用；空 = SDK 独立使用，不做相对化）
	sessionID string // 会话 id（跨会话归属；空 = 未注入，只按 run 归属）
	runID     string // 本 run id（空 = 旧/测试路径，不做归属过滤）
	startAt   time.Time

	mu      sync.Mutex
	acc     []artifactDelta
	windows []toolWindow         // 本 run 的写工具执行区间（start → end）
	open    map[string]time.Time // 已 Start 未 Response 的写工具调用：call id → start
}

// toolWindow 一次写工具调用的执行区间。落盘 mtime 落在这个区间内 = 本 run 干的。
//
// cwd/cmd 只对 bash 有值（core.ExecStatus.Cwd + 命令文本）：时间窗口单独用太粗
// —— 一个 100ms 的 `echo && grep` 窗口也能罩住别的进程恰好在写的那两个文件。
// 有了实际工作目录，归属收紧到「这次调用能写到的那棵树」：目录之外的落盘必须
// 在命令文本里点名（`pandoc -o ../out.html`）才算数。cwd 为空（旧事件 / 非 bash）
// 时退回纯时间窗口，行为与 2026-09 版本一致。
type toolWindow struct {
	start time.Time
	end   time.Time
	cwd   string // 命令实际工作目录（空 = 未上报）
	cmd   string // bash 命令文本（空 = 非 bash / 未上报）
}

// artifactWriteTools 会产生工作区落盘的工具。只有这些工具的**执行窗口**能让快照
// diff 的变更获得归因；窗口外的变更一律视为「别人改的」，不进产出卡。
//
// 为什么 bash 在表里：`pandoc -o out.html` / 构建 / 脚本写入没有结构化 Diff，
// 只能靠快照发现（§8.3.1）。窗口把「发现」收紧到「本 run 正在执行命令的那段时间」，
// 这是没有 OS 级写入者归属时能做到的最强判据。
var artifactWriteTools = map[string]bool{
	"write_file": true,
	"edit_file":  true,
	"run_python": true,
	"bash":       true,
}

// newArtifactCollector 创建不带 run 身份的采集器（测试 / 旧调用兼容）。
// runID 为空 ⇒ 不做 RunId / 窗口归属过滤（行为与 2026-09 版本一致）。
func newArtifactCollector(root string) *artifactCollector {
	return &artifactCollector{root: root, startAt: time.Now(), open: make(map[string]time.Time, 4)}
}

// newArtifactCollectorForRun 创建生产采集器：sessionID/runID 用于归属过滤。
func newArtifactCollectorForRun(root, sessionID, runID string) *artifactCollector {
	c := newArtifactCollector(root)
	c.sessionID, c.runID = sessionID, runID
	return c
}

// wrap 包装事件 handler：旁路观测 ToolStart / ToolResponse（只累积，不修改、不拦截、
// 不阻塞）。返回的 handler 语义与入参完全一致——调用方无感。
func (c *artifactCollector) wrap(next events.EventHandler) events.EventHandler {
	if c == nil {
		return next
	}
	return func(ctx context.Context, e events.Event) {
		switch ev := e.(type) {
		case *events.ToolStart:
			c.observeStart(ev)
		case *events.ToolResponse:
			c.observe(ev)
		}
		next(ctx, e)
	}
}

// ownsRun 判定事件是否属于本 run。空 runID（旧调用/测试）按「属于」处理：
// 归属过滤只在宿主注入了身份时生效，不能让未接线的 SDK 调用丢掉产出。
func (c *artifactCollector) ownsRun(runID string) bool {
	return c.runID == "" || runID == "" || runID == c.runID
}

// observeStart 记下一次写工具调用的开始时刻（窗口左端）。
func (c *artifactCollector) observeStart(ts *events.ToolStart) {
	if c == nil || ts == nil || !artifactWriteTools[ts.Name] || !c.ownsRun(ts.RunId) {
		return
	}
	at := ts.Timestamp
	if at.IsZero() {
		at = time.Now()
	}
	c.mu.Lock()
	if c.open == nil {
		c.open = make(map[string]time.Time, 4)
	}
	c.open[ts.Id] = at
	c.mu.Unlock()
}

// observe 记录一次成功且带回结构化 Diff 的工具调用（无 IO，仅内存累积）。
func (c *artifactCollector) observe(tr *events.ToolResponse) {
	if c == nil || tr == nil {
		return
	}
	c.closeWindow(tr)
	if tr.IsError || tr.Diff == nil || tr.Diff.Path == "" {
		return // 失败调用 / 未回传 Diff 的工具 → 不产生产出
	}
	// 先登记归属（任何 run 的 diff 都登记）：别的 run 收尾时靠这张表认出
	// 「这个文件是它的，不是我的」。
	claimArtifactPath(c.absArtifactPath(tr.Diff.Path), c.sessionID, runIDOr(tr.RunId, c.runID), time.Now())
	if !c.ownsRun(tr.RunId) {
		return // 子 run 的产出归它自己的卡片（见 AgentSessionView / TaskCard）
	}
	switch tr.Name {
	case "write_file", "edit_file", "run_python":
	default:
		return // 白名单外（含 bash）不采集：没有结构化路径，字符串解析会误报
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.acc = append(c.acc, artifactDelta{
		path:    c.canonArtifactPath(tr.Diff.Path),
		created: tr.Diff.Created,
		added:   tr.Diff.Added,
		removed: tr.Diff.Removed,
		size:    tr.Diff.Size,
		lines:   tr.Diff.Lines,
		sha256:  tr.Diff.SHA256,
	})
}

// closeWindow 把一次工具调用从「进行中」移进已完成的窗口表（右端 = 回执时刻）。
func (c *artifactCollector) closeWindow(tr *events.ToolResponse) {
	if c == nil || tr == nil || !c.ownsRun(tr.RunId) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	start, ok := c.open[tr.Id]
	if !ok {
		return
	}
	delete(c.open, tr.Id)
	end := tr.Timestamp
	if end.IsZero() {
		end = time.Now()
	}
	w := toolWindow{start: start, end: end}
	if tr.Exec != nil {
		w.cwd = tr.Exec.Cwd
	}
	if tr.Name == "bash" || tr.Name == "run_python" {
		// 用完整 arguments 而不是只取 command：run_python 的**声明产物**在
		// outputs 里（不在命令行里），它们同样可能落在工作目录之外；归属判断
		// 需要能看到这些路径（commandMentionsPath 只做精确路径匹配）。
		w.cmd = capArtifactWindowCmd(tr.Arguments)
	}
	c.windows = append(c.windows, w)
}

// maxArtifactWindowCmd 窗口里保存的命令/参数上限（头尾各一半）。
// 一次 run 可能有几百次 bash/run_python 调用；heredoc / 脚本源码动辄几十 KB，
// 全量留在窗口表里是纯浪费。头尾各留 8KB：命令头（cd / 工具名 / 重定向）和
// 尾部（run_python 的 outputs 常在 JSON 末尾）都能覆盖，中间正文对路径匹配无意义。
const maxArtifactWindowCmd = 16 << 10

func capArtifactWindowCmd(s string) string {
	if len(s) <= maxArtifactWindowCmd {
		return s
	}
	half := maxArtifactWindowCmd / 2
	return s[:half] + "\n...\n" + s[len(s)-half:]
}

// runIDOr 返回事件自带 run id；缺省（旧事件）用采集器自己的。
func runIDOr(eventRunID, own string) string {
	if eventRunID != "" {
		return eventRunID
	}
	return own
}

// absArtifactPath 把工具给出的路径归一成绝对路径（归属表键）。
func (c *artifactCollector) absArtifactPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	clean := filepath.Clean(p)
	if !filepath.IsAbs(clean) && c.root != "" {
		clean = filepath.Join(c.root, clean)
	}
	if abs, err := filepath.Abs(clean); err == nil {
		return abs
	}
	return clean
}

// absChangePath 把快照变更的根相对路径拼成绝对路径。
func (c *artifactCollector) absChangePath(p string, root string) string {
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return c.absArtifactPath(p)
	}
	base := root
	if base == "" {
		base = c.root
	}
	if base == "" {
		return c.absArtifactPath(p)
	}
	return c.absArtifactPath(filepath.Join(base, filepath.FromSlash(p)))
}

// absorbChanges 把「快照 diff」发现的变更吸收进累积表（§8.3.2 的合并规则）。
//
// 这是**发现**通道与**归因**通道唯一的汇合点：
//   - deleted 不进清单：卡片回答的是「本轮生成了什么」，删除属于变更日志（§8.3.2/§8.3.7）。
//     删除仍需参与判定（入口文件没了 → 产物标 entry_missing），那属于版本库一侧的事，
//     不写进 AgentEnd.Artifacts（schema 不变，见 §8.3.6 的注）。
//   - moved 折成「删除 + 新增」：旧路径不出现，新路径按 created 记。**不新增 movedFrom
//     字段** —— core.Artifact 里没有它，往 delta 上挂一个下游没人读的字段只会误导后来人；
//     「算 1 次变更而不是 2 次」在 Change 层（DiffSnapshots 已折叠）就已经成立。
//   - lines 记 0（未知）：快照没有行数，填 0 而不是瞎猜。mergeArtifactDeltas 里
//     0 不覆盖非 0，所以 hook 若算过行数就保留 hook 的。
//   - created 取并集：mergeArtifactDeltas 对同路径做 `created = created || d.created`，
//     本函数追加在 hook delta **之后**，因此「hook 新建」与「快照新建」任一为真即 created。
//   - size/hash 以盘为准：同样因为本函数最后追加，非零值会覆盖 hook 从内存算出的值。
//
// path 口径：快照键与写成相对路径（posix）对齐 —— 只有相对与相对才能和 hook delta
// 命中同一行（见 canonArtifactPath）。root 只用于「手工构造的 Change 缺 size」时兜底 stat。
//
// 归属过滤（2026-11）：快照 diff 只提供「变了什么」，不提供「谁改的」。本函数用两条
// 判据把别人的落盘剔掉（判据与理由见 attributable）：
//   - hook 已认领的路径 → 一定是本 run 的；
//   - 其余路径 → mtime 必须落在本 run 的写工具窗口内，且未被别的 session/run 认领。
func (c *artifactCollector) absorbChanges(changes []Change, root string) {
	if c == nil || len(changes) == 0 {
		return
	}
	// 快照一份归属上下文：窗口 + 已认领路径。收尾路径不再进锁区做 IO。
	c.mu.Lock()
	windows := append([]toolWindow(nil), c.windows...)
	now := time.Now()
	for _, start := range c.open {
		windows = append(windows, toolWindow{start: start, end: now}) // 未收尾的调用按到现在为止
	}
	claimed := make(map[string]bool, len(c.acc))
	for _, d := range c.acc {
		claimed[d.path] = true
	}
	c.mu.Unlock()

	deltas := make([]artifactDelta, 0, len(changes))
	for _, ch := range changes {
		if ch.Kind == ChangeDeleted {
			continue
		}
		p := c.canonArtifactPath(ch.Path)
		if p == "" {
			continue
		}
		if !claimed[p] && !c.attributable(p, ch, root, windows) {
			continue // 别的会话 / 别的 run / 外部进程的落盘：不是本轮的产出
		}
		size, hash := ch.size, ch.hash
		if size == 0 && hash == "" && root != "" {
			// 快照没带属性（手工构造的 Change，或 partial 快照的边界条目）→ 盘上值兜底。
			// 这是收尾路径上的单次 lstat，不在 watcher 回调里，不会拖慢事件流。
			disk := filepath.Join(root, filepath.FromSlash(p))
			if info, err := os.Stat(disk); err == nil && info.Mode().IsRegular() {
				size = info.Size()
			}
		}
		deltas = append(deltas, artifactDelta{
			path:    p,
			created: ch.Kind == ChangeCreated || ch.Kind == ChangeMoved,
			size:    size,
			sha256:  hash,
		})
	}
	if len(deltas) == 0 {
		return
	}
	c.mu.Lock()
	c.acc = append(c.acc, deltas...)
	c.mu.Unlock()
}

// attributable 判定一条快照变更是否属于本 run（无归属身份的旧路径一律放行）。
//
// 三条判据，按代价从低到高：
//  1. **无窗口**：本 run 一次写工具都没跑 → 快照里的一切都是别人的，直接排除
//     （只读 run 的常见形态；用户 2026-11 截图：4 次 bash cat 却出现 50 个 .go）。
//  2. **他人认领**：归属表里该路径已被别的 session/run 在本次 run 开始后登记
//     （别的会话的 write_file/edit_file 与自己的 bash 窗口重叠时，这是唯一证据）。
//  3. **窗口**：文件 mtime 落在本 run 某个写工具调用的 [start,end] 内。窗口是
//     「本 run 正在执行写命令」的时间证据 —— 窗口外的落盘进不来。
//
// 为什么用 mtime 而不是「快照里变了」：快照只说两个时刻之间变了，两个时刻之间
// 可能有几十次别的会话写入；mtime 把范围收紧到「这次写入发生的瞬间」。
func (c *artifactCollector) attributable(p string, ch Change, root string, windows []toolWindow) bool {
	if c.runID == "" {
		return true // 旧调用 / 测试：没有 run 身份，保持 2026-09 的全量行为
	}
	if len(windows) == 0 {
		return false
	}
	abs := c.absChangePath(p, root)
	if abs == "" {
		return false
	}
	if artifactClaimedByOther(abs, c.sessionID, c.runID, c.startAt) {
		return false
	}
	mtime := ch.mtime
	if mtime == 0 {
		info, err := os.Stat(abs)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		mtime = info.ModTime().UnixNano()
	}
	at := time.Unix(0, mtime)
	for _, w := range windows {
		if at.Before(w.start) || at.After(w.end) {
			continue
		}
		// 有工作目录：目录之外的落盘只有在命令文本里点名才算本 run 的。
		if w.cwd != "" && !pathWithinDir(w.cwd, abs) && !commandMentionsPath(w.cmd, w.cwd, abs) {
			continue
		}
		return true
	}
	return false
}

// pathWithinDir 判定 p 是否在 dir 之内（含 dir 自身；不解析软链接）。
func pathWithinDir(dir, p string) bool {
	dir, p = filepath.Clean(dir), filepath.Clean(p)
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// commandMentionsPath 判定命令文本是否点名了 abs（相对路径按 cwd 解析后比较）。
//
// 为什么需要它：bash 的工作目录之外也可能是本 run 的合法产物 ——
// `pandoc a.md -o ../dist/out.html`、`cp x /abs/y`、`git -C other checkout`。
// 这些路径会以参数形式出现在命令里；反过来，别的进程在主树里新建的 50 个 .go
// 文件不会出现在一条 `cd worktree && rg ...` 的命令里（用户 2026-11 截图）。
//
// 只做**精确路径匹配**（解析后与 abs 全等），不做子串猜测：`out` 这种子串会
// 命中 `stdout` / `about`，误报比漏报更糟（方向：宁可少报，不可把别人的算进来）。
func commandMentionsPath(cmd, cwd, abs string) bool {
	if cmd == "" || abs == "" {
		return false
	}
	if strings.Contains(cmd, abs) {
		return true // 绝对路径直接点名
	}
	// 把 shell 分隔符/引号/重定向符换成空格后按词取候选路径。
	repl := strings.NewReplacer(
		";", " ", "|", " ", "&", " ", "(", " ", ")", " ", "{", " ", "}", " ",
		"\"", " ", "'", " ", "`", " ", ",", " ", "=", " ", ">", " ", "<", " ",
	)
	for _, tok := range strings.Fields(repl.Replace(cmd)) {
		tok = strings.Trim(tok, "\"'`:;,()[]{}")
		if tok == "" || strings.HasPrefix(tok, "-") {
			continue // 选项不是路径
		}
		cand := tok
		if !filepath.IsAbs(cand) {
			if cwd == "" {
				continue
			}
			cand = filepath.Join(cwd, cand)
		}
		if filepath.Clean(cand) == filepath.Clean(abs) {
			return true
		}
	}
	return false
}

// canonArtifactPath 归并键：工作区**内** → 工作区根相对 posix；工作区外 → 绝对 posix。
//
// 为什么必须归一：hook 侧的路径是「模型写的那个字符串」（可能是 out/x.html、
// ./out/x.html、甚至绝对路径），快照侧键恒为根相对 posix。不归一，同一文件就会
// 落成两条 delta —— 一条带 ±行数、一条带 size，合并规则也就无从谈起，
// 用户看到卡片里同一个文件出现两次。
func (c *artifactCollector) canonArtifactPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	clean := filepath.Clean(p)
	if c.root != "" && filepath.IsAbs(clean) {
		if rel, err := filepath.Rel(c.root, clean); err == nil && rel != ".." &&
			!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return strings.TrimPrefix(filepath.ToSlash(clean), "./")
}

// logArtifactDetect 检测通道的诊断日志（只在降级/失败时调用，正常路径不产生输出）。
// agents 包没有日志依赖，不为一行诊断引入 logger；写 stderr 是因为「本轮生成了什么」
// 这张卡片不完整时，除了这行日志没有第二处线索可查。
func logArtifactDetect(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[artifacts/detect] "+format+"\n", args...)
}

// collect 汇总产出清单：合并同路径 → 过滤噪声 → 排序 → 截断 → 归一化。
// 全程纯内存（size/lines/指纹已由工具算好）。返回 nil 表示无产出（AgentEnd 不带字段）。
func (c *artifactCollector) collect() (items []core.Artifact, truncated bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	acc := append([]artifactDelta(nil), c.acc...)
	c.mu.Unlock()
	if len(acc) == 0 {
		return nil, false
	}
	merged := mergeArtifactDeltas(acc)
	merged = filterNoiseArtifacts(merged)
	if len(merged) == 0 {
		return nil, false
	}
	// created 优先（新建更可能是「本轮成果」），其余保持首次出现序
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].created && !merged[j].created
	})
	if len(merged) > maxArtifacts {
		merged, truncated = merged[:maxArtifacts], true
	}
	items = make([]core.Artifact, 0, len(merged))
	for _, m := range merged {
		items = append(items, core.Artifact{
			Name:    filepath.Base(m.path),
			Path:    c.displayPath(m.path),
			Kind:    artifactKind(m.created),
			Added:   m.added,
			Removed: m.removed,
			Size:    m.size,
			Lines:   m.lines,
			SHA256:  m.sha256,
		})
	}
	return items, truncated
}

// mergeArtifactDeltas 合并同路径（保持首次出现序）：
//   - Added/Removed 累加（同文件多次编辑的总变更量）
//   - once created → 恒 created（本轮创建过就是新建，后续 edit 不改性质）
//   - size/lines/sha256 取**最后一次**（代表最终落盘状态）
//
// 注意 append 的 size/lines 可能为 0（增量语义，见 tools/builtin writeFileTool.Call）；
// 0 不覆盖已有的非 0 值——否则「先覆盖写、后 append」会把精确值抹成空。
func mergeArtifactDeltas(acc []artifactDelta) []artifactDelta {
	idx := make(map[string]int, len(acc))
	out := make([]artifactDelta, 0, len(acc))
	for _, d := range acc {
		if i, ok := idx[d.path]; ok {
			m := &out[i]
			m.added += d.added
			m.removed += d.removed
			m.created = m.created || d.created
			if d.size > 0 {
				m.size = d.size
			}
			if d.lines > 0 {
				m.lines = d.lines
			}
			if d.sha256 != "" {
				m.sha256 = d.sha256
			}
			continue
		}
		idx[d.path] = len(out)
		out = append(out, d)
	}
	return out
}

// artifactNoiseDirs 依赖/构建产物目录（不是「本轮成果」，见设计文档 §2.5）。
var artifactNoiseDirs = []string{
	".git/", "node_modules/", "vendor/", "dist/", "build/", ".cache/", ".next/", "__pycache__/",
}

// artifactNoiseSuffixes 工具自身临时文件/备份/日志后缀。
var artifactNoiseSuffixes = []string{".tmp", ".bak", ".log", ".swp"}

// filterNoiseArtifacts 过滤噪声路径：依赖/构建目录、临时/备份文件、隐藏文件、
// 工具自身的原子写临时文件（.atomic-*，见 tools/builtin/lock.go）。
// 不做「智能筛选」（不猜用户意图）——产出了就是事实，是否值得看交给宿主 UI。
func filterNoiseArtifacts(in []artifactDelta) []artifactDelta {
	out := in[:0]
	for _, d := range in {
		p := d.path
		lower := strings.ToLower(filepath.ToSlash(p))
		if isNoiseArtifactPath(lower) {
			continue
		}
		if strings.HasPrefix(filepath.Base(p), ".") {
			continue // 隐藏文件（.DS_Store 等）
		}
		out = append(out, d)
	}
	return out
}

// isNoiseArtifactPath 判定小写、斜杠分隔的路径是否为噪声。
func isNoiseArtifactPath(p string) bool {
	for _, dir := range artifactNoiseDirs {
		if strings.Contains(p, "/"+dir) || strings.HasPrefix(p, dir) {
			return true
		}
	}
	base := p
	if i := strings.LastIndex(p, "/"); i >= 0 {
		base = p[i+1:]
	}
	if strings.HasPrefix(base, ".atomic-") {
		return true // 工具原子写临时文件
	}
	for _, suf := range artifactNoiseSuffixes {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	return false
}

// displayPath 展示路径归一化：绝对且位于工作区内 → 相对（可读性好）；
// 否则原样返回（工作区外产物保留绝对路径，宿主可直接使用）。
// root 为空（SDK 独立使用未注入 WorkingDir）→ 原样返回，客户端本地路径能力降级但不破。
func (c *artifactCollector) displayPath(p string) string {
	if c.root == "" || !filepath.IsAbs(p) {
		return p
	}
	rel, err := filepath.Rel(c.root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return p // 工作区外：保留绝对路径
	}
	return rel
}

// artifactKind 从 created 标志映射 Kind 取值。
func artifactKind(created bool) string {
	if created {
		return core.ArtifactKindCreated
	}
	return core.ArtifactKindModified
}
