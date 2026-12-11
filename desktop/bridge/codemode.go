package main

// codemode.go —— codemode（脚本编排工具）的**宿主装配**（Wave 3）。
//
// 这一层只做三件事，别在这里塞第四件：
//
//  1. 读 settings.json 的 codemode 段（`loadCodemodeSettings`）：默认**关闭**
//     （对齐 pi `defaultActive:false`），非法值一律退化到默认并留可读警告 ——
//     一个写错的配置项不该让桥起不来，但也不许静默生效。
//  2. 按设置注册工具本体（`registerCodemode`）：enabled=false **完全不注册**
//     （不是「注册成 hidden」—— 模型会在工具表里看到 hidden 与看不到是同一件事，
//     但注册了就等于留了一个可被脚本摸到的入口，而 enabled=false 的语义是「没有」）。
//  3. 给 MCP 的「未声明档位」定默认落点（`mcpDefaultExposure`）：codemode 激活时
//     deferred（激活通道是它的 searchTools()），未激活时 direct（否则 MCP 工具对模型
//     **整体不可达** —— 既不在 ToolParams，也没有任何东西能把它加载回来，§7.11）。
//
// # 配置形状（settings.json 顶层，自由 JSON 加顶层字段的先例：browser_engine/cron/mesh）
//
//	{"codemode": {"enabled": true, "mode": "only", "outer_tools": ["bash","read_file"],
//	              "inline_budget": 3000, "budget_seconds": 60}}
//
// 字段语义见 codemodeSettings 的注释与 §7.17 的配置表；缺失 → 默认（不报错）。
//
// # mode:"only"（2026-11）：只把 outer_tools 里的工具声明给模型
//
// 其余工具**全部**对模型隐藏、只能经脚本触达；外侧工具反过来也**脚本不可达**（不进目录、
// searchTools / describeTool 也找不到）—— 两侧互斥，同一份 schema 不会被注入两遍。
// 出厂外层名单见 defaultCodemodeOuterTools()（20 个名字：文件/命令/交互（ask_user、
// render_ui、ui_catalog）/子智能体/会话状态；视觉工具已移除）。
//
// 项目 / Hub / 插件虚拟项目**同一口径**（2026-12 用户决定）：都只注册 only。
// 旧 mode:"on" 仅为兼容保留在 codemode 包内（MCP/工具层测试用），桥不再选择它。
//
// # 热读的边界（诚实交代）
//
// 工具注册跟着 loop 重建走（`reload_settings` → `rebuildAll` → `newSessionEngine`），
// 所以 codemode.enabled/inline_budget/budget_seconds 改完发一次 reload_settings 即生效。
// **MCP 默认档位不是**：它在「服务器连接、工具适配器建立」的那一刻被读走
// （`Manager.Tools` → `newAdapterWithDefault`），故 `applyMCPDefaultExposure` 在启动与
// reload_settings 两处调用，把两侧拉齐；除此之外没有热重注册通道（本波次明确不做）。
// 单台服务器仍可用面板的「模型可见性」即时覆盖。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/execproc"
	"github.com/seven7628/hai-harness/mcp"
	"github.com/seven7628/hai-harness/runtime"
	"github.com/seven7628/hai-harness/sandbox"
	"github.com/seven7628/hai-harness/session"
	"github.com/seven7628/hai-harness/tools"
	"github.com/seven7628/hai-harness/tools/builtin"
	"github.com/seven7628/hai-harness/tools/builtin/codemode"
	"github.com/seven7628/hai-harness/workdir"
)

const (
	// maxCodemodeInlineBudget inline_budget 上限（估算 token）。超了不是「更好」而是单位
	// 写错（3000 是 token，30 万 token ≈ 1.2 MB 描述，装不进任何模型的上下文）——
	// 与「越界即退化默认」同一条纪律，宁可不生效也不要按字节数去撑爆工具 schema。
	maxCodemodeInlineBudget = 100_000
	// codemodeStoreDirName 会话目录下的 codemode 目录（store 文件落在它下面）。
	// 与 session 层的 `<sessions>/<wsKey>/<sid>/agents/` 同构：一个功能一个子目录。
	codemodeStoreDirName = "codemode"
)

// codemodeSettings settings.json 的 codemode 段（**已校验、已补齐默认**的形态）。
//
// 字段与默认值（都由 loadCodemodeSettings 保证不会出现第三种值）：
//
//	Enabled      默认 false（出厂关闭）
//	Mode         "only"（**唯一生效档**：只保留 OuterTools 声明给模型，其余全部经脚本触达）
//	             | "off"（与 enabled=false 同义）；旧 "on" 仅解析兼容，降级为 only + 警告
//	OuterTools   仍声明给模型的工具（raw 名）；默认见 defaultCodemodeOuterTools()
//	InlineBudget 估算 token：0 = 用 codemode 的 DefaultInlineBudget（**装配时必须翻成
//	             Options 的 nil**，不能给 0 —— 在 codemode 的契约里 0 是「一条都不列」）；
//	             <0 = 不限；>0 覆盖
//	ScriptTimeout >0，默认 codemode.DefaultScriptTimeoutMs（30s）
type codemodeSettings struct {
	Enabled       bool
	Mode          codemode.Mode
	OuterTools    []string
	InlineBudget  int
	ScriptTimeout time.Duration
}

// defaultCodemodeOuterTools mode:"only" 的出厂外侧名单（20 个名字；未注册的静默忽略）。
//
// 判据（改动前先读，它决定了「哪些工具不该被包进脚本」）：
//
//	A. 硬约束：① 返回图片块（脚本通道只回文本，得靠 image(path) 绕）；② HITL/宿主交互；
//	   ③ 改会话状态且顺序敏感（cwd）；④ 系统提示词/协议里点名要直接调；⑤ 异步长任务。
//	B. 收益规则：单步高频的「手」留外侧；价值来自多步/循环/聚合/筛选的进脚本。
//
// 逐族理由：
//   - 文件/命令 6：B（单步高频）；bash 自己的描述就写着「别把单条命令包进
//     codemode 脚本」；read_file 另有 A①（读图）。
//   - ask_user / render_ui / ui_catalog / todo_* / load_skill：A②④（HITL；base.go 与技能清单直接点名；
//     todo 快照按轮注入）。render_ui 是**宿主交互**：块树靠 tool_use 事件上屏，而脚本里的
//     嵌套调用刻意不发工具事件（tools/nested.go）—— 包进脚本 = 校验成功、模型以为画了、
//     读者什么也看不到（2026-12 复核 B2）。它与 ask_user 同一类，必须留外侧。
//     ui_catalog 是同一个模型的**发现**入口（它不渲染，所以没有「假成功」问题）：留在外侧的
//     理由是一致性与可发现性 —— 「我该写什么类型」那一刻模型要能看到它，而不是先去写脚本。
//     agent_* + TaskList/TaskOutput + subagent_explore：A④⑤（异步、结果回传、Prompt 点名）。
//   - computer 的语义操作（snapshot/press/…）是 act 循环，进内侧；看图工具
//     （computer_screenshot）已移除（2026-12：用户确认无用，视觉校验走产物/文件图片）。
//   - git_worktree：A③（切会话 cwd，后续每条命令都受影响）。
//
// 刻意**不在**名单里的（即 only 模式下进脚本的那批）：**产物全族 14**（artifact_* /
// source_* / designsystem_get / preview_locate / preview_inspect / **preview_screenshot** /
// board_apply / board_propose —— 用户口径：产物工具数量太大，一律不外放；脚本里可用
// image(path) 把截图带回来）、ui_inspect、surface_*、memory_dream、office_*、Cron*、
// session_*（mesh）、computer 语义工具、browser_*、MCP（deferred，靠 searchTools 现查）。
//
// 未注册的名字静默忽略：同一份名单要能喂给 Work（无 bash）/code 两种 profile。
//
// 改这份名单时注意 DESCRIPTION_INTRO 里点名了 bash/read_file/grep/todo_*（"are called
// directly, never through a script"）：出厂名单与那句教学正文是**成对**的。用户自定义
// 把其中某个挪进脚本不会坏，但正文就不再准确 —— 另一条纪律是那句正文属于前缀缓存，
// 不做「按配置改写描述」的动态拼接。
func defaultCodemodeOuterTools() []string {
	return []string{
		// 手：文件/命令/执行通道
		"read_file", "write_file", "edit_file", "grep", "glob", "bash",
		// 交互与协议（提示词点名 / HITL / 按轮快照）
		"ask_user", "render_ui", "ui_catalog", "todo_add", "todo_update", "load_skill",
		// 异步子智能体（结果回传、Prompt 点名）
		"agent_spawn", "agent_send", "agent_interrupt", "agent_resume",
		"TaskList", "TaskOutput", "subagent_explore",
		// 会话状态（cwd）
		"git_worktree",
	}
}

// maxCodemodeOuterTools outer_tools 的条数上限（防手写配置把整张表塞回来）。
// 超限不是「更好」而是配错了 —— 与 inline_budget 同一条纪律：退默认 + 可读警告。
const maxCodemodeOuterTools = 64

// defaultCodemodeSettings 出厂默认：关闭 + **ModeOnly** + 默认外侧名单 + 目录用默认预算
// + 墙钟 30s。
//
// 为什么默认是 "only"（2026-11-27 用户决定）：设置面板只有一个「codemode 开关」，
// 开关打开 = 用户期望的 codemode 形态就是「只留外侧工具、其余进脚本」。此前默认 "on"
// 让开关打开了却仍把全部 direct 工具摆在模型面前（用户实测：开了 codemode，模型还是
// 直接调 artifact_edit）—— 开关与预期不一致才是更糟的"静默"。
// 旧 "mode":"on" 仍能解析，但会降级为 only 并打警告（2026-12：禁止同一工具
// 既在 tools 列表又在 CodeMode 下）。
func defaultCodemodeSettings() codemodeSettings {
	return codemodeSettings{
		Enabled:       false,
		Mode:          codemode.ModeOnly,
		OuterTools:    defaultCodemodeOuterTools(),
		InlineBudget:  0,
		ScriptTimeout: codemode.DefaultScriptTimeoutMs * time.Millisecond,
	}
}

// normalizeOuterTools 外侧名单的归一：去空白、去空串、去重（保序）。
//
// 为什么去重而不是报错：这份名单常被从旧配置/文档整段复制（"bash" 出现两次），重复对
// 语义无影响（工具名是集合），为此拒绝整条配置只会制造「我明明配了却不生效」。
// 顺序保持用户写法：它只影响诊断输出，不影响行为（工具侧用 map 索引）。
func normalizeOuterTools(names []string) []string {
	out := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// loadCodemodeSettings 读 settings.json 的 codemode 段。
//
// 第二个返回值是**给宿主日志的可读警告**（每个被拒的字段一条，调用方负责打印）：
// 让「配置被拒」这件事在桥的 stderr 上看得见，而不是变成「我明明开了却没生效」。
// 本函数**永不返回 error**：配置错误只影响它自己那一项，其余照常生效。
//
// 逐字段解码（而不是整体 Unmarshal 进结构体）：一个字段类型写错（"enabled": "yes"）
// 不该连累同一节里其它正确的字段 —— 整体解析失败会把整段退化成默认。
func loadCodemodeSettings() (codemodeSettings, []string) {
	out := defaultCodemodeSettings()
	raw, err := os.ReadFile(homeCfgPath("settings.json"))
	if err != nil {
		return out, nil // 没配置文件 = 全默认（不是错误）
	}
	var outer struct {
		Codemode json.RawMessage `json:"codemode"`
	}
	if err := json.Unmarshal(raw, &outer); err != nil {
		return out, []string{fmt.Sprintf("settings.json 不是合法 JSON（%v），codemode 段按默认关闭处理", err)}
	}
	if len(outer.Codemode) == 0 {
		return out, nil // 整段缺失 = 全默认
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(outer.Codemode, &fields); err != nil {
		return out, []string{fmt.Sprintf("codemode 段不是对象（%v），按默认关闭处理", err)}
	}
	var warns []string
	warn := func(format string, args ...any) { warns = append(warns, fmt.Sprintf(format, args...)) }

	// enabled：唯一决定「注册 / 不注册」的开关。类型不对 → 默认关闭（安全侧），
	// 不按「能解析出真值就当 true」的模糊规则来。
	if v, ok := fields["enabled"]; ok {
		var b bool
		if err := json.Unmarshal(v, &b); err != nil {
			warn("codemode.enabled 不是布尔值（%s），按关闭处理", strings.TrimSpace(string(v)))
		} else {
			out.Enabled = b
		}
	}

	// mode：认 "only"/"off"；"on" 保留解析但**不再生效**（2026-12 用户决定：
	// 所有引擎统一 only，禁止同一工具既在 tools 列表又在 CodeMode 里）。
	//
	// "only" = 只把 outer_tools 声明给模型、其余全部经脚本触达（工具侧见
	// codemode.Options.OuterTools）。项目 / Hub / 插件虚拟项目同一口径：
	// 外层工具脚本不可达，内层工具不声明给模型。
	if v, ok := fields["mode"]; ok {
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			warn("codemode.mode 不是字符串（%s），按默认 %q 处理", strings.TrimSpace(string(v)), codemode.ModeOnly)
		} else {
			// 大小写不敏感（"ON"/"Only" 与 "on"/"only" 同一语义）：配置是人手写的，
			// 大小写不该改变「开 / 关 / 档位」的判定（MCP exposure 同一口径）。
			switch strings.ToLower(strings.TrimSpace(s)) {
			case string(codemode.ModeOn):
				warn("codemode.mode=\"on\" 已停用（统一 only：工具不能同时在 tools 与 CodeMode 下），按 only 处理")
				out.Mode = codemode.ModeOnly
			case string(codemode.ModeOnly):
				out.Mode = codemode.ModeOnly
			case "off":
				out.Enabled = false // 显式关：与 enabled=false 同义（两个开关都关才算关）
			case "":
				out.Mode = codemode.ModeOnly // 空串 = 没写 → 默认
			default:
				warn("codemode.mode=%q 无法识别（只接受 \"only\"/\"off\"），按默认 %q 处理",
					strings.TrimSpace(s), codemode.ModeOnly)
			}
		}
	}

	// outer_tools：mode:"only" 时仍声明给模型的工具（raw 名，大小写敏感 ——
	// TaskList/TaskOutput 是大写的）。空数组是合法配置（= 只留 codemode），
	// 但那是极端档：写错一个字段就会让模型看不到任何文件工具，故只做结构性校验，
	// 不做「看起来像 typo 就改」的猜测。
	if v, ok := fields["outer_tools"]; ok {
		var names []string
		if err := json.Unmarshal(v, &names); err != nil {
			warn("codemode.outer_tools 不是字符串数组（%s），用默认外侧名单",
				strings.TrimSpace(string(v)))
		} else if len(names) > maxCodemodeOuterTools {
			warn("codemode.outer_tools 条数 %d 越界（上限 %d），用默认外侧名单",
				len(names), maxCodemodeOuterTools)
		} else {
			out.OuterTools = normalizeOuterTools(names)
		}
	}

	// inline_budget：目录描述的估算 token 上限。>0 覆盖；<0 = 不限；0/缺省 = 用默认。
	if v, ok := fields["inline_budget"]; ok {
		var n int
		if err := json.Unmarshal(v, &n); err != nil {
			warn("codemode.inline_budget 不是整数（%s），用默认预算", strings.TrimSpace(string(v)))
		} else if n > maxCodemodeInlineBudget {
			warn("codemode.inline_budget=%d 越界（上限 %d，单位是估算 token），用默认预算",
				n, maxCodemodeInlineBudget)
		} else {
			out.InlineBudget = n
		}
	}

	// budget_seconds：脚本未在首行 @options 声明 timeout_ms 时的默认墙钟上限（秒）。
	// 取值域与 @options.timeout_ms 对齐（>0 且 ≤ 1 小时）——两层同一口径，模型与宿主
	// 看到的边界不会打架。
	if v, ok := fields["budget_seconds"]; ok {
		var f float64
		if err := json.Unmarshal(v, &f); err != nil {
			warn("codemode.budget_seconds 不是数字（%s），用默认 %s",
				strings.TrimSpace(string(v)), defaultCodemodeDurationText())
		} else if ms := f * 1000; ms < 1 || ms > codemode.MaxScriptTimeoutMs {
			warn("codemode.budget_seconds=%v 越界（须在 (0, %d] 秒内），用默认 %s",
				f, codemode.MaxScriptTimeoutMs/1000, defaultCodemodeDurationText())
		} else {
			out.ScriptTimeout = time.Duration(ms) * time.Millisecond
		}
	}
	return out, warns
}

// defaultCodemodeDurationText 默认墙钟上限的可读文本（日志用；不引入第二个数字来源）。
func defaultCodemodeDurationText() string {
	return (codemode.DefaultScriptTimeoutMs * time.Millisecond).String()
}

// loadCodemodeSettingsQuiet loadCodemodeSettings 的日志封装：把被拒字段的警告打到
// stderr 后返回设置。装配点用这个（它们只需要值，不想每处都写两行）。
func loadCodemodeSettingsQuiet() codemodeSettings {
	cs, warns := loadCodemodeSettings()
	logCodemodeWarnings(warns)
	return cs
}

// codemodeNodeRuntime 进程级 node 探测器（与 execproc 内部的默认探测器同款：只解析配置，
// 探测发生在首次 Ensure，结果在实例内按锁缓存）。
//
// 放在这里而不是每个会话建一个：探测会 spawn `node --version`，多个会话各建一个实例
// 就等于冷启动时反复探测（execproc 的实例缓存救不了跨 Executor 的重复探测）。
var codemodeNodeRuntime = runtime.NewNodeRuntime(runtime.NodeConfig{})

// codemodeStore 打开会话级 store。
//
// 路径：<sessionsRoot>/<sid>/codemode/codemode-store.jsonl（与 subagent journal 的
// <sid>/agents/ 同构）。sessionsRoot 由 runtime 提供：项目 / Hub = <appData>/sessions/<wsKey>，
// 插件虚拟 Project = ~/.go-code/plugin-sessions/<id>/sessions（09 §4.3 第 3 点）。
// 目录不存在时由**本函数**建（codemode.OpenStore 刻意
// 不建目录：store 不住在别人的目录所有权里，装配方才是目录 owner）。
//
// 拿不到合适路径时（sid 非法/空、建目录失败、OpenStore 失败）退化为**进程内内存 store**
// 并返回一条可读说明：不落盘也要能用（跨调用可见），但绝不允许静默半残 —— 调用方必须
// 把说明写进日志。第二个返回值 "" 表示正常落盘。
func codemodeStore(sessionsRoot, sid string) (*codemode.Store, string) {
	degrade := func(why string) (*codemode.Store, string) {
		st, err := codemode.OpenStore("") // "" = 纯内存
		if err != nil {
			// OpenStore("") 只可能是「不会发生」的构造失败；真发生时也不能 panic 装配。
			return nil, fmt.Sprintf("codemode store 初始化失败（%v），store 不可用: %s", err, why)
		}
		return st, fmt.Sprintf("codemode store 退化为内存 store（跨调用可见、重启即失）: %s", why)
	}
	if err := session.ValidateSessionID(sid); err != nil {
		return degrade(fmt.Sprintf("会话 id 不可用（%v）", err))
	}
	dir := filepath.Join(sessionsRoot, sid, codemodeStoreDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil { // 会话数据含脚本产物，0700（同 session 层）
		return degrade(fmt.Sprintf("创建会话目录 %s 失败（%v）", dir, err))
	}
	st, err := codemode.OpenStore(codemode.StorePath(dir))
	if err != nil {
		return degrade(fmt.Sprintf("打开 %s 失败（%v）", dir, err))
	}
	return st, ""
}

// mcpDefaultExposure MCP「未声明档位」的默认落点：codemode 激活 → deferred，否则 direct。
//
// 为什么必须条件化（§7.11 反复强调的坑）：deferred 的**激活通道**是 codemode 的
// searchTools()/tool_search。通道不在（codemode 关掉）而默认落 deferred，等于把 MCP
// 工具对模型整体关闭 —— 既不进 ToolParams，也没有任何东西能把它加载回来。
func mcpDefaultExposure(codemodeEnabled bool) tools.ToolExposure {
	if codemodeEnabled {
		return tools.ExposureDeferred
	}
	return tools.ExposureDirect
}

// applyMCPDefaultExposure 读 codemode 设置并写进**这个** MCP 管理器（装配决策）。
//
// 调用点：新工作区运行态建立时（紧跟在 mcp.NewManagerWithSource 之后）—— 每个工作区
// 一个 Manager，各自都要定档。
// 这样两侧永远一致：codemode 关掉后如果 MCP 还停在 deferred，就是上面那条「整体不可达」。
func applyMCPDefaultExposure(mcpm *mcp.Manager) {
	if mcpm == nil {
		return
	}
	cs, warns := loadCodemodeSettings()
	mcpm.DefaultExposure = mcpDefaultExposure(cs.Enabled)
	logCodemodeWarnings(warns)
}

// applyMCPDefaultExposureAllWorkspaces reload_settings 用：读一次设置，应用到**全部**
// 已建工作区的 Manager（与 refreshComputerApprovedApps 同款：设置是全局的，运行态是按
// 工作区一份），再打一轮警告。必须在 rebuildAll **之前**调用 —— 适配器在
// newSessionEngine → Manager.Tools 时按这个值定型。
func (m *manager) applyMCPDefaultExposureAllWorkspaces() {
	cs, warns := loadCodemodeSettings()
	exp := mcpDefaultExposure(cs.Enabled)
	m.mu.Lock()
	wss := make([]*workspaceRuntime, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		wss = append(wss, ws)
	}
	m.mu.Unlock()
	for _, ws := range wss {
		if ws != nil && ws.mcp != nil {
			ws.mcp.DefaultExposure = exp
		}
	}
	logCodemodeWarnings(warns)
}

// inlineBudgetFunc 把设置里的 inline_budget 翻成 Options.InlineBudget。
//
// 关键：值 0（= 缺省/用默认）必须翻成 **nil**（= codemode 的 DefaultInlineBudget），
// 不能翻成「返回 0 的函数」—— 在 codemode 的契约里 0 是「一条都不列」的极端档
// （SelectCatalog：预算 0 时连组标题都不渲染，描述只剩一句「用 searchTools 找」），
// 于是「用户没配这一项」会被装配成「目录永远是空的」。>0 覆盖；<0 = 不限。
func inlineBudgetFunc(v int) func() int {
	if v == 0 {
		return nil
	}
	return func() int { return v }
}

// registerCodemode 注册 codemode 工具本体（在 newSessionEngineAt 里调用，Wave 3 装配）。
//
// enabled=false → **完全不注册**（不注册成 hidden，见文件头）；返回 false。
//
// 所有引擎统一 only（2026-12 用户决定）：不再有 Hub/插件虚拟项目的 on 特例。
// 同名不同义的工具（session_list/session_send）由各自的 AgentProfile.tools 与 denylist
// 决定是否注册；注册了就走同一套 outer/inner 分层，绝不同时出现在 tools 与 CodeMode。
//
// 装配的四个必需项（Options 的注释是契约）：
//   - Engine：正在装配的引擎（嵌套调用走完整管线：审批 → 校验 → 时限 → 记录 → 用量）；
//   - Tools：返回**全部**已注册工具（用闭包读引擎，注册顺序无关；分层是 BuildCatalog
//     的职责，这里不许过滤）。本工具自己会被 snapshot 跳过，无需特判；
//   - Exec：与 bash **同一个** sandbox 实例（同一套 Seatbelt 策略）+ 进程级
//     node 探测器；Cwd = 工作区根（与 bash 同锚）；
//   - Store：会话级 append-only store（拿不到路径则内存 store + 日志）。
//
// 只在这里注册一次：profile 不参与门控（与 bash 同款口径 —— 它是执行通道而不是
// shell，Work 档也要能编排）；真正的门是用户显式打开的 codemode.enabled。
func registerCodemode(eng *tools.Engine, workspace, sessionsRoot, sid string, sbx sandbox.Sandbox, wd *workdir.State, cfg codemodeSettings) bool {
	if eng == nil || !cfg.Enabled {
		return false
	}
	if sessionsRoot == "" {
		sessionsRoot = wsSessionsDir(workspace)
	}
	mode := codemode.ModeOnly // 所有引擎统一 only；cfg.Mode 只为兼容保留解析
	st, note := codemodeStore(sessionsRoot, sid)
	if note != "" {
		logCodemodeWarnings([]string{note})
	}
	eng.RegisterTool(context.Background(), codemode.New(codemode.Options{
		Engine: eng,
		Tools:  func() []tools.Tool { return eng.VisibleTools() },
		// Mode/InlineBudget/ScriptTimeout 都接装配时读到的设置值：本工具实例随 loop
		// 重建而重建（reload_settings → rebuildAll），故捕获值不会比设置旧。
		Mode:          func() codemode.Mode { return mode },
		OuterTools:    cfg.OuterTools,
		InlineBudget:  inlineBudgetFunc(cfg.InlineBudget),
		ScriptTimeout: func() time.Duration { return cfg.ScriptTimeout },
		// Namespaces 传 nil：分组标题与 describeTool 的 instructions 由**工具自己**的
		// NamespaceProvider 提供（MCP 工具就实现了它：名字 = server 名、说明 = server 自述；
		// 连接上的服务器还给 instructions）。这一层的缺口只影响「宿主额外注入的 namespace」
		// 这种用法（目前没有），而补它要调 Manager.Instructions（会触发惰性连接、最长 15s
		// 的 initialize），不值得在每次描述生成里做。
		Namespaces: nil,
		Store:      st,
		Exec:       execproc.New(sbx, codemodeNodeRuntime),
		Cwd:        workspace,
		// 脚本工作目录跟着会话的**当前工作目录**走（模型 cd 之后）——
		// 与 bash / 文件工具同一口径。
		CwdFunc: func(ctx context.Context) string {
			if wd == nil {
				return workspace // 没接会话级状态 ⇒ 沿用工作区根（与 Cwd 同口径）
			}
			return wd.Current(builtin.CwdKey(ctx))
		},
	}))
	return true
}

// logCodemodeWarnings 打印设置警告（沿用桥的 stderr 告警形态）。
//
// 为什么不去重：同一进程里 loadCodemodeSettings 会被调用两次（启动定 MCP 默认档 +
// 每个会话装配各一次），把「配置写错了」重复说三遍的代价，远小于「用户以为开了却没开」
// 的排查成本；何况这些行只在配置真有错时出现。
func logCodemodeWarnings(warns []string) {
	for _, w := range warns {
		fmt.Fprintf(os.Stderr, "⚠ codemode 设置: %s\n", w)
	}
}
