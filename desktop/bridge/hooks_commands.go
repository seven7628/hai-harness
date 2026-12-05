// hooks_commands.go —— 设置面板「钩子」页的三个 bridge 命令（契约 §5.3/§5.4/§5.5）。
//
//	hooks_list   汇总三类来源（用户 / Claude 兼容 / 各项目）+ 合并视角 + 信任状态 + 告警
//	hooks_set    写某一层（用户级 → ~/.go-code/settings.json 的 hooks 段；
//	             项目级 → {ws}/.go-code/hooks.json），严格校验 + 热替换到该层涉及的会话
//	hooks_trust  记录命令信任（~/.go-code/hooks-state.json）——**即刻生效**，不重建会话
//
// 两条纪律：
//  1. **不创建运行态**（契约 §2）：打开设置页不得建会话/连 MCP/起 watcher。有运行态 →
//     读它的加载视角，没有 → 纯读文件（peekRuntime，绝不 runtime()）。
//  2. 生效语义是「下一次派发」（v2，2026-12）：Session 的钩子包装每次调用读当前快照，
//     每个会话长期持有一个 Dispatcher，保存只 SetConfig。配置改了不打断正在跑的一轮，
//     下一次工具调用/输入用新配置；一次派发内部不会新旧混用。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/hooks"
	"github.com/seven7628/hai-harness/owner"
)

// hookSourceView 一个 hooks 配置来源（契约 §5.3；字段名与前端 HookSourceView 一一对齐）。
type hookSourceView struct {
	Id          string           `json:"id"`
	Kind        string           `json:"kind"` // user | claude-user | project
	Title       string           `json:"title"`
	Path        string           `json:"path"`
	Workspace   string           `json:"workspace,omitempty"`   // 仅项目来源
	Exists      *bool            `json:"exists,omitempty"`      // 仅项目来源（目录还在不在；前端过滤）
	Present     bool             `json:"present"`               // 文件存在且读到了内容
	OK          bool             `json:"ok"`                    // 内容有效（能解析）
	Error       string           `json:"error,omitempty"`       // 解析/读取失败原因
	Editable    bool             `json:"editable"`              // 只有 go-code 自己的文件可写（.claude/* 只读）
	UnknownKeys []string         `json:"unknownKeys,omitempty"` // 顶层未识别键（保存后不保留）
	Body        *hooks.Section   `json:"body"`                  // hooks 段模型（编辑与回写用）
	Claude      []hookClaudeFile `json:"claude,omitempty"`      // 仅项目来源：.claude 兼容层（只读）
	// Owner 该来源的信任归属（项目 → workspace:<path>；用户级 → 当前会话 owner）。
	// 信任是**按 owner** 存与判的：同一条命令在不同归属下各自确认，互不继承。
	Owner string `json:"owner"`
	// Trust 该来源命令在本来源 owner 下的信任状态（命令 → managed|trusted|untrusted|modified）。
	Trust map[string]string `json:"trust"`
	// OwnerLabel 归属的人类可读短标签（设置页展示「这条确认给谁」）。
	OwnerLabel string `json:"ownerLabel"`
}

// hookClaudeFile 项目里的 Claude Code 兼容层文件（只读，存在时才列出）。
type hookClaudeFile struct {
	Path    string         `json:"path"`
	Present bool           `json:"present"`
	OK      bool           `json:"ok"`
	Error   string         `json:"error,omitempty"`
	Body    *hooks.Section `json:"body"`
}

// hooksEffective 合并视角的全局开关 + 实际读到的来源文件（契约 §5.3 effective）。
type hooksEffective struct {
	DisableAllHooks    bool     `json:"disableAllHooks"`
	AllowProjectHooks  bool     `json:"allowProjectHooks"`
	RequireTrust       bool     `json:"requireTrust"`
	ReadClaudeSettings bool     `json:"readClaudeSettings"`
	Sources            []string `json:"sources"`
}

// hooksInfo hooks_list 的 data（契约 §5.3）。
type hooksInfo struct {
	User       hookSourceView    `json:"user"`
	ClaudeUser *hookSourceView   `json:"claudeUser"` // 文件不存在 → null（前端据此隐藏卡片）
	Projects   []hookSourceView  `json:"projects"`
	Effective  hooksEffective    `json:"effective"`
	Trust      map[string]string `json:"trust"` // 命令 → managed|trusted|untrusted|modified（当前 owner）
	Warnings   []string          `json:"warnings"`
	// Owner/OwnerKind/OwnerLabel 本次请求的**当前归属**（用户级来源的信任判定按它）。
	// 前端必须把它回传进 hooks_trust —— 没有归属的确认在服务端会被拒绝（不写全局）。
	Owner      string `json:"owner"`
	OwnerKind  string `json:"ownerKind"`
	OwnerLabel string `json:"ownerLabel"`
	// LegacyTrust 当前 owner 下「只靠迁移前全局条目生效」的命令（UI 提示重新确认用）。
	// 只对 workspace owner 可能出现（agent/group 不继承旧全局条目）。
	LegacyTrust []string `json:"legacyTrust,omitempty"`
	// Owners 已登记过确认的归属清单（诊断/展示：让人看见信任库不是全局一件事）。
	Owners []string `json:"owners,omitempty"`
}

// projectHooksPath 项目级 hooks 文件（{ws}/.go-code/hooks.json，整文件即 hooks 段）。
func projectHooksPath(ws string) string {
	return filepath.Join(ws, ".go-code", "hooks.json")
}

// claudeUserHooksPath 用户级 Claude 兼容层（只读）。
func claudeUserHooksPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".claude", "settings.json")
}

// handleHooksList hooks_list：多来源汇总（用户 / Claude 兼容 / 项目）。
//
// 不创建运行态：所有数据都来自"读文件 + 纯函数合并视角"，与项目是否打开无关；
// 项目目录已删（exists=false）也照常返回，由前端过滤（前端要能解释"为什么没显示"）。
func (m *manager) handleHooksList(c command) {
	info := hooksInfo{Projects: []hookSourceView{}, Trust: map[string]string{}, Warnings: []string{}}

	// 当前归属：payload.owner（设置页显式给）→ session_id（Hub 会话按 agent/group）→ workspace。
	// 没有归属时**不**落回全局：用户级来源的信任状态标成 unbound（前端会提示"未绑定归属"）。
	curOwner, curOwnerErr := ownerFromPayload(c)
	// 显式给了非法 owner → **整条命令失败**。曾试过「带 warning 返回 200 + 空归属」，
	// 但前端会据此把确认按钮接到空/别的归属上（或者以为已经给了归属）——
	// 「显示了但写错人」比「明确报错」糟得多。缺省（不带 owner）仍照常聚合，只是归因为空。
	if curOwnerErr != nil {
		m.resp(c, false, curOwnerErr.Error(), nil)
		return
	}
	info.Owner = curOwner
	info.OwnerKind = owner.Kind(curOwner)
	info.OwnerLabel = owner.Label(curOwner)

	// 用户级：~/.go-code/settings.json 的 hooks 段（可编辑）。
	userSrc := hooks.ReadSource(homeCfgPath("settings.json"), "hooks")
	info.User = sourceView("user", "user", "用户配置", "", true, userSrc)
	info.User.Owner, info.User.OwnerLabel = curOwner, owner.Label(curOwner)

	// Claude 兼容层（只读）：文件不存在 → null（卡片只在文件存在时出现）。
	if cs := hooks.ReadSource(claudeUserHooksPath(), "hooks"); cs.Present {
		v := sourceView("claude-user", "claude-user", "Claude 兼容（只读）", "", false, cs)
		v.Owner, v.OwnerLabel = curOwner, owner.Label(curOwner)
		info.ClaudeUser = &v
	}

	workspaces := dedupePaths(strSlice(c.Payload, "workspaces"))

	// 项目级：每个前端发来的工作区一项（前端按"已绑定 + 目录还在"过滤）。
	for _, ws := range workspaces {
		p := sourceView("project:"+ws, "project", filepath.Base(ws), ws, true, hooks.ReadSource(projectHooksPath(ws), ""))
		// 项目来源的归属**恒为该项目**（与当前打开哪个会话无关）：项目级 hooks 只在该
		// 工作区的会话里派发，信任也应当落在它自己的 owner 上。
		p.Owner, p.OwnerLabel = projectHookOwner(ws), owner.Label(projectHookOwner(ws))
		exists := false
		if st, err := os.Stat(ws); err == nil && st.IsDir() {
			exists = true
		}
		p.Exists = &exists
		// 项目里的 .claude 兼容层（只读；存在时才列出 —— 与 claude-user 卡片同规则）。
		for _, cp := range []string{
			filepath.Join(ws, ".claude", "settings.json"),
			filepath.Join(ws, ".claude", "settings.local.json"),
		} {
			if cs := hooks.ReadSource(cp, "hooks"); cs.Present {
				p.Claude = append(p.Claude, hookClaudeFile{Path: cs.Path, Present: cs.Present, OK: cs.OK, Error: cs.Err, Body: cs.Body})
			}
		}
		info.Projects = append(info.Projects, p)
	}

	// 合并视角（用户级 + 兼容层；项目层按项目各自的开关/信任单独判定，前端按 §4 规则算）。
	// 用工作区无关的一次 Load：effective 是**全局单值**，而项目文件里的开关只影响它自己。
	cfg, warnings := hooks.Load(hooks.LoadOptions{})
	info.Effective = hooksEffective{
		DisableAllHooks:    cfg.DisableAll,
		AllowProjectHooks:  cfg.AllowProjectHooks,
		RequireTrust:       cfg.RequireTrust,
		ReadClaudeSettings: cfg.ReadClaudeSettings == nil || *cfg.ReadClaudeSettings, // 缺省 = 读
		Sources:            cfg.Sources,
	}
	reqTrust := info.Effective.RequireTrust
	info.Warnings = dedupeStrings(warnings)
	// 项目层告警（非法正则、未知事件、allowProjectHooks 未开而项目 hooks 存在…）也汇总进来：
	// 它们是"配了却不跑"的第一现场，且消息本身带路径，能区分是哪个项目。
	for _, ws := range workspaces {
		_, wsWarnings := hooks.Load(hooks.LoadOptions{WorkspaceDir: ws})
		info.Warnings = dedupeStrings(append(info.Warnings, wsWarnings...))
	}

	// 信任状态：覆盖所有返回 body 里出现的命令（含只读兼容层，用户要能查到"为什么没跑"）。
	// **按来源自己的 owner 判定**（项目 → workspace:<该项目>；用户级 → 当前会话归属），
	// 顶层 trust 只放当前 owner 的视图（前端用户级卡片用它），项目卡片读各自的 src.trust。
	trust := m.hookTrustStore()
	info.Owners = trust.Owners()
	collect := func(src *hookSourceView, scope string) {
		if src.Trust == nil {
			src.Trust = map[string]string{}
		}
		for _, cmd := range commandsOf(src.Body) {
			st := trustStatusOf(trust, src.Owner, cmd, scope, reqTrust)
			src.Trust[cmd] = st
			if src.Owner == curOwner {
				info.Trust[cmd] = st
				if trust.LegacyOnly(src.Owner, cmd) {
					info.LegacyTrust = append(info.LegacyTrust, cmd)
				}
			}
		}
	}
	info.LegacyTrust = dedupeStrings(info.LegacyTrust)
	collect(&info.User, "user")
	if info.ClaudeUser != nil {
		collect(info.ClaudeUser, "claude-user")
	}
	for i := range info.Projects {
		p := &info.Projects[i]
		collect(p, "project")
		for _, cf := range p.Claude {
			for _, cmd := range commandsOf(cf.Body) {
				st := trustStatusOf(trust, p.Owner, cmd, "claude-project", reqTrust)
				p.Trust[cmd] = st
				if p.Owner == curOwner {
					info.Trust[cmd] = st
				}
			}
		}
	}
	m.resp(c, true, "", map[string]any{
		"user":        info.User,
		"claudeUser":  info.ClaudeUser, // nil → JSON null（前端据此隐藏卡片）
		"projects":    info.Projects,
		"effective":   info.Effective,
		"trust":       info.Trust,
		"owner":       info.Owner,
		"ownerKind":   info.OwnerKind,
		"ownerLabel":  info.OwnerLabel,
		"legacyTrust": info.LegacyTrust,
		"owners":      info.Owners,
		"warnings":    info.Warnings,
	})
}

// handleHooksSet hooks_set：写某一层的 hooks 配置（严格校验，拒绝式）。
//
// 写盘位置（契约 §5.4）：user → ~/.go-code/settings.json 的 hooks 段（保留文件其他键）；
// project → {ws}/.go-code/hooks.json（整文件）。两者都走 hooks.WriteSource：
// 事件名/handler type/timeout/matcher 正则严格校验 —— 运行期才告警太晚（用户会以为配好了）。
//
// 热应用：user → 全部已有运行态工作区的会话；project → 该工作区的会话（下一次 Run 生效）。
func (m *manager) handleHooksSet(c command) {
	scope := strings.TrimSpace(str(c.Payload, "scope"))
	body, err := hooksSectionFromPayload(c.Payload["body"])
	if err != nil {
		m.resp(c, false, err.Error(), nil)
		return
	}
	var path, key, ws string
	switch scope {
	case "user":
		path, key = homeCfgPath("settings.json"), "hooks"
	case "project":
		ws = strings.TrimSpace(str(c.Payload, "workspace"))
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		if st, err := os.Stat(ws); err != nil || !st.IsDir() {
			// 拒绝式：不为"不存在的项目"凭空造目录树（项目被删/未挂载时要让用户看见原因）。
			m.resp(c, false, "工作区不存在或不是目录: "+ws, nil)
			return
		}
		path, key = projectHooksPath(ws), "" // 整文件 = hooks 段
	default:
		m.resp(c, false, fmt.Sprintf("未知 scope %q（支持 user|project）", scope), nil)
		return
	}

	// prev = 当前磁盘内容：条目级未识别字段按位置保留（第三方/未来字段不因一次保存丢失）。
	prev := hooks.ReadSource(path, key)
	if err := hooks.WriteSource(path, key, body, prev); err != nil {
		m.resp(c, false, err.Error(), nil)
		return
	}

	if scope == "user" {
		m.reloadHooksAllWorkspaces()
	} else {
		m.reloadWorkspaceHooks(ws)
	}
	m.resp(c, true, "", map[string]any{"changed": true})
}

// handleHooksTrust hooks_trust：把命令记入**指定归属**的信任库（内容哈希；
// ~/.go-code/hooks-state.json，v2 格式按 owner 分表）。
//
// 归属来源（payload）：owner 显式给出 → 否则由 session_id 派生（Hub DM→agent、群→group、
// 其余→workspace）→ 否则由 workspace 派生。**三者都没有就报错**，绝不默认写成全局：
// 「不知道确认给谁」的信任只会变成下一次跨 owner 越权的入口（这正是本条要修的东西）。
//
// **即刻生效**：信任判定发生在每次派发时（Runner.Dispatch → TrustStore.Check），而这里
// 写的是进程内共享的同一个实例（manager.hookTrustStore）—— 不需要重建会话，也不需要
// 热替换 hooks（契约 §5.5）。命令内容换了字符 → 哈希不匹配 → 自动回到 modified（需重新确认）。
func (m *manager) handleHooksTrust(c command) {
	scope := strings.TrimSpace(str(c.Payload, "scope"))
	if scope == "" {
		scope = "project" // 缺省按更严格的一方（前端默认也是 project）
	}
	ownerID, err := ownerFromPayload(c)
	if err != nil || ownerID == "" {
		m.resp(c, false, "缺少归属（owner）：请在请求里给出 owner（agent:/group:/workspace:）或 session_id/workspace；拒绝把确认写成全局", nil)
		return
	}
	reason := str(c.Payload, "reason")
	trust := m.hookTrustStore()
	n := 0
	for _, cmd := range strSlice(c.Payload, "commands") {
		cmd = strings.TrimSpace(cmd)
		if cmd == "" {
			continue // 空命令不是可信任对象（空命令在运行期也必被跳过）
		}
		if err := trust.Trust(ownerID, cmd, scope, reason); err != nil {
			m.resp(c, false, "信任库写入失败: "+err.Error(), nil)
			return
		}
		n++
	}
	m.resp(c, true, "", map[string]any{"trusted": n, "owner": ownerID, "ownerLabel": owner.Label(ownerID)})
}

// —— 组装与查询小工具 ——

// sourceView 把一次 ReadSource 的结果转成响应视图（含 id/kind/title/editable 等展示字段）。
func sourceView(id, kind, title, workspace string, editable bool, src hooks.Source) hookSourceView {
	return hookSourceView{
		Id:          id,
		Kind:        kind,
		Title:       title,
		Path:        src.Path,
		Workspace:   workspace,
		Present:     src.Present,
		OK:          src.OK,
		Error:       src.Err,
		Editable:    editable,
		UnknownKeys: src.UnknownKeys,
		Body:        src.Body,
	}
}

// commandsOf 一个 hooks 段里出现的全部命令（信任状态覆盖用；含被禁用/未信任的条目 ——
// 面板要能对每条都显示"为什么没跑"）。
func commandsOf(s *hooks.Section) []string {
	if s == nil {
		return nil
	}
	var out []string
	for name := range s.Events {
		for _, g := range s.Events[name] {
			for _, h := range g.Hooks {
				if cmd := strings.TrimSpace(h.Command); cmd != "" {
					out = append(out, cmd)
				}
			}
		}
	}
	sort.Strings(out) // 确定顺序（同一条重复出现无妨：map 赋值幂等）
	return out
}

// trustStatusOf 命令在**指定 owner** 下的信任状态（与 hooks 包运行期判定同口径，契约 §4）。
// owner 为空/非法 → hooks 侧一律未信任（不猜归属）。
//   - project / claude-project：严格按信任库 —— 随仓库分发的配置默认**未信任**，
//     攻击者让你 clone 一个仓库就能执行命令正是这条要防的；
//   - user / claude-user：**默认可信**（写这个文件本身就是用户行为），只有 requireTrust
//     时才按信任库；库里已登记时如实回报（managed 显示"托管"，让人看得见来源）。
func trustStatusOf(trust *hooks.TrustStore, ownerID, cmd, scope string, requireTrust bool) string {
	st := trust.Check(ownerID, cmd)
	switch scope {
	case "project", "claude-project":
		return string(st)
	default:
		if requireTrust {
			return string(st)
		}
		if st == hooks.TrustManaged {
			return string(st)
		}
		return string(hooks.TrustTrusted) // 用户级默认可信（会执行），不显示"未信任"误导用户
	}
}

// hooksSectionFromPayload 把 payload.body 解析成可编辑模型（严格类型；空/缺省 = 空段）。
func hooksSectionFromPayload(raw any) (*hooks.Section, error) {
	if raw == nil {
		return &hooks.Section{}, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("body 序列化失败: %v", err)
	}
	var section hooks.Section
	if err := json.Unmarshal(b, &section); err != nil {
		return nil, fmt.Errorf("body 不是合法的 hooks 段: %v", err)
	}
	return &section, nil
}

// dedupePaths 原序去重 + 去空白（前端可能重复发同一路径）。
func dedupePaths(paths []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// dedupeStrings 原序去重（同一份文件被多个项目视角读到时告警会重复）。
func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// ── hooks_runs：执行日志的只读视图（v2，2026-12）──────────────────────────

// hookRunView 一条执行记录（去掉 command：日志里可能有用户脚本里的密钥，
// 面板只需要 name/event/状态/耗时）。
type hookRunView struct {
	Event         string `json:"event"`
	Name          string `json:"name,omitempty"`
	Status        string `json:"status"`
	DurationMs    int64  `json:"durationMs"`
	Async         bool   `json:"async,omitempty"`
	TimedOut      bool   `json:"timedOut,omitempty"`
	ExitCode      int    `json:"exitCode,omitempty"`
	InjectedBytes int    `json:"injectedBytes,omitempty"`
	At            int64  `json:"at,omitempty"` // unix ms
	Session       string `json:"session,omitempty"`
}

// hookStatView 一条规则的聚合（最近窗口内）。
type hookStatView struct {
	Name           string `json:"name"`
	Count          int    `json:"count"`
	P50Ms          int64  `json:"p50Ms"`
	P95Ms          int64  `json:"p95Ms"`
	Timeouts       int    `json:"timeouts"`
	Failures       int    `json:"failures"`
	LastAt         int64  `json:"lastAt,omitempty"`
	LastStatus     string `json:"lastStatus,omitempty"`
	LastDurationMs int64  `json:"lastDurationMs,omitempty"`
}

// hooksRunsInfo hooks_runs 的 data。
type hooksRunsInfo struct {
	Path  string         `json:"path"`
	Runs  []hookRunView  `json:"runs"`
	Stats []hookStatView `json:"stats"`
}

// handleHooksRuns hooks_runs：只读 ~/.go-code/hooks-runs.jsonl。
//
// 统计窗口固定为最近 500 条（够看趋势，又不会把 1MiB 日志全量塞给前端）；
// 返回的 runs 按 limit 截断（默认 50，最大 500）。不读 command。
func (m *manager) handleHooksRuns(c command) {
	path := hooksJournalPath()
	limit := int(numberOr(c.Payload, "limit", 50))
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	all, err := hooks.ReadJournal(path, 500)
	if err != nil {
		m.resp(c, false, "读取执行日志失败: "+err.Error(), nil)
		return
	}
	info := hooksRunsInfo{Path: path, Runs: []hookRunView{}, Stats: []hookStatView{}}
	start := 0
	if len(all) > limit {
		start = len(all) - limit
	}
	for _, r := range all[start:] {
		info.Runs = append(info.Runs, hookRunView{
			Event: string(r.Event), Name: r.Name, Status: r.Status, DurationMs: r.DurationMs,
			Async: r.Async, TimedOut: r.TimedOut, ExitCode: r.ExitCode,
			InjectedBytes: r.InjectedBytes, At: unixMilliOrZero(r.At), Session: r.Session,
		})
	}
	info.Stats = hookStatsOf(all)
	m.resp(c, true, "", map[string]any{
		"path": info.Path, "runs": info.Runs, "stats": info.Stats,
	})
}

// hookStatsOf 按 name 聚合：p50/p95（最近窗口）、超时/失败数、最后一次。
// name 为空（命令首行）也归到 "(unnamed)"，避免面板里出现空标题。
func hookStatsOf(runs []hooks.HookRun) []hookStatView {
	type acc struct {
		durations []int64
		timeouts  int
		failures  int
		last      hooks.HookRun
	}
	byName := map[string]*acc{}
	for _, r := range runs {
		name := r.Name
		if name == "" {
			name = "(unnamed)"
		}
		a := byName[name]
		if a == nil {
			a = &acc{}
			byName[name] = a
		}
		a.durations = append(a.durations, r.DurationMs)
		if r.TimedOut || r.Status == "timeout" {
			a.timeouts++
		}
		switch r.Status {
		case "ok", "ok_no_output", "cancelled", "dropped_queue_full":
		default:
			a.failures++
		}
		if r.At.After(a.last.At) {
			a.last = r
		}
	}
	out := make([]hookStatView, 0, len(byName))
	for name, a := range byName {
		sort.Slice(a.durations, func(i, j int) bool { return a.durations[i] < a.durations[j] })
		out = append(out, hookStatView{
			Name: name, Count: len(a.durations),
			P50Ms: percentile(a.durations, 0.50), P95Ms: percentile(a.durations, 0.95),
			Timeouts: a.timeouts, Failures: a.failures,
			LastAt: unixMilliOrZero(a.last.At), LastStatus: a.last.Status, LastDurationMs: a.last.DurationMs,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// unixMilliOrZero 零值时间 → 0（旧 journal 行没有 at 时，别把 1969 显示给用户）。
func unixMilliOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// percentile 排序后取最近秩（nearest-rank）；空切片返回 0。
func percentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted))*p + 0.9999)
	if idx < 1 {
		idx = 1
	}
	if idx > len(sorted) {
		idx = len(sorted)
	}
	return sorted[idx-1]
}

// numberOr 从 payload 读一个数字（JSON 解码后是 float64）；缺失/非法返回 def。
func numberOr(payload map[string]any, key string, def float64) float64 {
	v, ok := payload[key]
	if !ok {
		return def
	}
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return def
	}
}
