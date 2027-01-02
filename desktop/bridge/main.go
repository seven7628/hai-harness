// hai-bridge：桌面端宿主层（Go stdio NDJSON 宿主，多工作区；SDK 纯库零改动）。
//
// 单进程多 workspace：一个 bridge 进程承载所有工作区 × 所有会话。
// workspace 是协议的一等维度（会话级命令 payload 带 workspace + session_id），
// 会话在同一进程内按工作区隔离（storeDir/FileTools 根均按 workspace）。
//
// 协议（stdio NDJSON）：
//
//	stdin  一行一个命令 {"id": int, "type": string, "payload": {...}}
//	stdout 一行一个事件（SDK Event 平铺 + session_id + workspace 路由键），以及命令响应
//	       {"event_type":"command_response", "id", "ok", "error", "data", "workspace"}
//
// 命令集：new_session / list / ask / ask_batch / interrupt / approve / answer_question / compact /

//	external_skills_status / external_skills_import /
//
//	switch_mode / switch_effort / switch_persona / switch_model / set_provider /
//
//	set_goal_alignment_rounds / set_max_subagents / set_compress_threshold / set_first_chunk_timeout / list_models / reload_settings / file_preview / media_probe / skills / skill_toggle / skill_get / load_skill /
//	skill_install / skill_browse / skill_update / skill_uninstall /
//	market_add / market_remove / market_list / skill_update_market /
//	mcp_list / mcp_set / mcp_refresh / plugin_list / plugin_install / plugin_uninstall /
//	plugin_enable / plugin_disable / browser_status / browser_pages / browser_screenshot /
//	browser_close /
//	command / metrics / delete_session /
//	delete_workspace / shutdown
//	git_snapshot / git_file_diff / git_history / git_commit_diff（只读）
//	git_stage / git_unstage / git_discard / git_commit（P1 写操作；路径限制在 workspace 内）
//	（会话级命令均要求 payload.workspace；command = 斜杠命令 /xxx 解析执行）
//
// 运行：go run ./desktop/bridge（--workspace 已废弃，随命令 payload 传入）
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/seven7628/hai-harness/eventslog"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seven7628/hai-harness/agenthub"
	"github.com/seven7628/hai-harness/agents"
	"github.com/seven7628/hai-harness/agents/prompt"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/cron"
	"github.com/seven7628/hai-harness/desktop/bridge/jsonwire"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/hooks"
	"github.com/seven7628/hai-harness/mcp"
	"github.com/seven7628/hai-harness/memory"
	"github.com/seven7628/hai-harness/platform"
	"github.com/seven7628/hai-harness/plugin"
	"github.com/seven7628/hai-harness/plugin/browser"
	computerplugin "github.com/seven7628/hai-harness/plugin/computer"
	implugin "github.com/seven7628/hai-harness/plugin/im"
	"github.com/seven7628/hai-harness/provider"
	goruntime "github.com/seven7628/hai-harness/runtime"
	"github.com/seven7628/hai-harness/sandbox"
	"github.com/seven7628/hai-harness/session"
	meshremote "github.com/seven7628/hai-harness/session/remote"
	"github.com/seven7628/hai-harness/skills"
	"github.com/seven7628/hai-harness/skills/remote"
	"github.com/seven7628/hai-harness/subagent"
	"github.com/seven7628/hai-harness/todo"
	"github.com/seven7628/hai-harness/tools"
	"github.com/seven7628/hai-harness/tools/builtin"
	"github.com/seven7628/hai-harness/tools/question"
	renderui "github.com/seven7628/hai-harness/tools/render_ui"
	"github.com/seven7628/hai-harness/workdir"
)

const (
	// 桌面端 persona 系统提示词（英文、分节）见 agents/prompt/product.go。
	// Code：2026-08-25 起用唯一简洁的 DesktopCodePromptV2（自带 Harness/Background
	// Tasks 契约），注入时停用 SDK Base 防条款重复拼接（见 profiles.replaceBase）。
	// Work：仍为 DefaultSystemPrompt + DesktopWork 双层拼接。
	// 注：agent_spawn 子 Agent 与主会话共用 DesktopCodePromptV2（WithBaseSystemPrompt
	// 注入，见 buildSpawnLoop），角色/任务由主 agent 的 task 参数动态生成。
	systemPrompt = prompt.DesktopCodePromptV2
	workPrompt   = prompt.DesktopWork
)

// disableAllDiskSweep 全局关停「应用自行在后台删除磁盘文件」的所有自动清扫。
//
// 2026-11-20 起置 true（用户决定，不再保留）。
//
// 背景：2026-11-19 一次误删事故（整个 git 仓库 + ~/.go-code + 用户桌面目录被删）
// 后，用户要求「把自动清理的脚本清除掉，不要保留了」。
//
// 审计结论（见 docs/RECOVERY_2026-11-19.md）：被关停的这些清扫，其 root 都锚在
// ~/.go-code/* 与 $TMPDIR/*，**不会**触及工作区源码。但「应用在后台悄悄删磁盘文件」
// 本身不可预期 —— 用户无法预知它删了什么、何时删、删掉是否可逆。
// 明文事件日志 → .gz 封存（eventslog.Archive 会 os.Remove 明文）尤其如此：
// 内容虽在 .gz 里，但明文文件确实消失了，且此前**没有独立开关**。
//
// 这里只关**触发器**：删除函数本身留在代码里（将来需要时可显式调用），
// 便于复查与回滚。影响范围：
//   - sweepSessionFilesInBackground（会话清扫 + events gzip 封存 + sidecar 死字节回收 + record 清扫）
//   - cron.autoClean（cron 派生会话 30 天保留期清理，见 cron.go）
//   - sweepSpillResources（工具输出 spill 的 TTL 回收，见 main.go）
//
// 不受影响（不删磁盘文件）：applyMemoryLimit（纯内存软上限）、
// sandbox.StartOrphanSweeper（只杀逃逸进程）、cron 调度本身（跑任务，不删文件）。
const disableAllDiskSweep = true

// computerPromptGuide Computer Use 插件启用时追加的系统提示词段（§8 落地）。
// 真机 LLM E2E 教训（2026-09）：模型自由决策时会固执重试失败调用、用 bash 越界
// 自救（open/osascript/killall）、不听任务里的路径提示、点添加按钮后不知键入——
// 用行为准则约束，把隐含 UI 状态（选中列表/输入框出现）变显式。
//
// 授权清单动态注入（2026-09 补）：已授权 App（settings.json
// permissions.computer_approved_apps）随提示词列出——模型 open_app/activate
// 只在这些 App 上放行，清单内用的是授权时记录的准确名字（如 "WPS Office"），
// 避免模型拿用户口语简称（"WPS"）去猜。清单为空 = 全部拒绝，明示引导。
const computerPromptGuide = `
## Desktop control (Computer Use)
- computer_* tools control the real macOS desktop. Work in small steps: computer_snapshot → act → verify via snapshot.
- Prefer semantic targets (uid / menu path / text) from the snapshot; never invent coordinates or menu names — read them from the snapshot (‹› = accessibility description, [selected]/[focused] = selection/focus state).
- After any action, uid can go stale — take a fresh snapshot before the next action.
- If a tool fails or the UI looks different than expected: take a fresh snapshot and adapt. Do NOT blindly retry the same call, and do NOT switch to bash (open/osascript/killall/pkill) to operate apps or the system — that bypasses the controlled desktop tooling and is disallowed for desktop tasks.
- When the user names an app that is not open, use computer_open_app (it resolves localized names); if it reports not found, try the English name once, then report back rather than looping.
- Text entry goes to the focused field; click the field first when needed, and verify the typed text appears in the next snapshot before submitting.
- Platform habits: menu bars (computer_press with app+menuPath) are the most reliable path for commands like New/Save. Shortcuts like cmd+n often require a list/item to be selected first ([selected]) — select a target from the snapshot, then press. After pressing an "add/new" control, an input field usually appears — type into it right away (a tool result may say "New input field detected").
- If the frontmost app is not the one you want (snapshot header shows another app), call computer_open_app / computer_activate to bring yours forward, then snapshot again before acting.
`

// computerAppsGuide 已授权 App 动态清单段（追加在 computerPromptGuide 之后）。
// 目的（真机教训 2026-09）：用户说「打开 WPS」时模型不知道授权名是 "WPS Office"，
// 清单把授权时记录的准确显示名给模型 —— 唤起/激活时优先用清单内的名字，而不是
// 用户口语简称或猜英文名。每次 buildLoop 现读 settings.json（热更新即时生效）。
func computerAppsGuide() string {
	apps := loadComputerApprovedApps()
	names := make([]string, 0, len(apps))
	for a := range apps {
		names = append(names, a)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("\n- Approved apps for computer_open_app / computer_activate: ")
	if len(names) == 0 {
		b.WriteString("none yet — desktop control is currently denied for all apps. If the user wants a desktop task, tell them to add the app under Settings → Plugins → Computer Use → Approved Apps (or ask them to do so), then retry.")
		return b.String()
	}
	b.WriteString(strings.Join(names, ", ") + ".")
	b.WriteString(` Only these apps can be opened/activated; anything else is rejected with guidance. When the user names an app in conversation, map it to the exact approved name above (e.g. user says "WPS" but the approved name is "WPS Office" — use "WPS Office").`)
	return b.String()
}

// personaProfile 会话 Persona：系统提示词 + 工具集（同一内核不同 profile，见 DESKTOP.md §5.6）。
type personaProfile struct {
	name         string
	systemPrompt string
	withBash     bool // Work 无 bash（办公助理不跑命令）
	withAgent    bool // Work 无 agent_*/plan_submit（不派子 agent / 不规划）
	replaceBase  bool // systemPrompt 自带行为契约时停用 SDK DefaultSystemPrompt（防重复拼接）
	// voiceFront 实时语音前台（voice.global）：附加语音对话提示词与 voice_background 工具。
	voiceFront bool
}

var profiles = map[string]personaProfile{
	"code": {name: "code", systemPrompt: systemPrompt, withBash: true, withAgent: true, replaceBase: true},
	"work": {name: "work", systemPrompt: workPrompt, withBash: false, withAgent: false},
}

// workBinaryHint read_file 拒绝二进制文件（docx/xlsx/pdf 等）时 Work persona 的尾句。
//
// Work 没有 shell，也没有任何脚本执行通道。SDK 默认尾句
// 指向 shell，会建议模型去用一个不存在的工具；这里只写本会话真有的能力：文件工具。
// 对二进制格式如实说明无法读取，并给出用户可执行的替代（用桌面应用导出文本，或粘贴内容）。
// 不点名任何本会话没有注册的工具/技能，避免模型照着提示白耗轮次。
func workBinaryHint() string {
	return "There is no shell or script execution channel in this session, so this binary format cannot be read or converted here. " +
		"Tell the user plainly that this file cannot be read in this session, and ask them to open it with a desktop app and export it as text (txt/md/csv), or paste the content."
}

// 输出：带锁行缓冲写 stdout（多会话并发事件行不交错）。
// 微批量 flush：普通事件攒缓冲（bufio 4KB 自动 + 定时 5ms），减少系统调用；
// 关键行（command_response 等同步点）经 writeLine 立即 flush，保证保序与实时性。
// 流式 chunk 延迟 ≤5ms（人眼无感），系统调用从每事件 1 次降到每秒 ~200 次。
const (
	flushInterval = 5 * time.Millisecond
	flushMinBytes = 4 << 10 // bufio 默认 4KB 自动 flush 阈值
)

type out struct {
	mu sync.Mutex
	w  *bufio.Writer
	// isFile 标记底层是否为 os.File（生产 stdout）：是 → 批量 flush（定时）；
	// 否（测试内存 buffer）→ 每行立即 flush，避免测试读空。
	isFile bool

	flushTimer *time.Timer // 定时 flush（懒启动；有未 flush 数据时重置）
	stopCh     chan struct{}
	stopOnce   sync.Once

	// lineTap 行观察钩子（手机端 hub_* 事件扇出；见 mobile_hub.go）。
	// 在写锁内调用以保持与 stdout 相同的事件顺序；钩子只做非阻塞投递，
	// 不得回调 out/dispatch/Ask。nil = 未接线。
	tapMu   sync.RWMutex
	lineTap func([]byte)
}

func newOut(w io.Writer) *out {
	_, isFile := w.(*os.File)
	return &out{w: bufio.NewWriterSize(w, flushMinBytes), isFile: isFile, stopCh: make(chan struct{})}
}

// writeLine 写一行并立即 flush（命令响应 / 同步点：保序 + 前端依赖它作同步锚）。
func (o *out) writeLine(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	o.mu.Lock()
	_, _ = o.w.Write(b)
	_ = o.w.WriteByte('\n')
	_ = o.w.Flush()
	// 钩子在写锁内执行：Hub 事件（hub_*）与 stdout 保持同一顺序；
	// 钩子只做非阻塞 channel 投递，不允许回调 out（见 mobile_hub.go）。
	o.tapLine(b)
	o.mu.Unlock()
}

// setLineTap 安装行观察钩子（nil = 关闭）。只在启动/关停时调用。
func (o *out) setLineTap(fn func([]byte)) {
	o.tapMu.Lock()
	o.lineTap = fn
	o.tapMu.Unlock()
}

// tapLine 调用行观察钩子。调用方持 o.mu，钩子必须非阻塞。
func (o *out) tapLine(line []byte) {
	o.tapMu.RLock()
	fn := o.lineTap
	o.tapMu.RUnlock()
	if fn != nil {
		fn(line)
	}
}

// writeRaw 原样写一行（事件行已完整 JSON，emit 直接输出不重新 marshal/注入）。
// 不立即 flush：bufio 4KB 自动 + 定时 5ms 兜底（流式 chunk 延迟 ≤5ms）。
// 测试场景（底层为内存 buffer）立即 flush，避免测试读空（syncBuf 非 os.File）。
func (o *out) writeRaw(line []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = o.w.Write(line)
	_ = o.w.WriteByte('\n')
	if !o.isFile {
		_ = o.w.Flush() // 内存 buffer（测试）：立即可见
		return
	}
	o.scheduleFlushLocked()
}

// flushNow 立即冲刷缓冲（进程退出 / 测试同步点用）。
func (o *out) flushNow() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.flushTimer != nil {
		o.flushTimer.Stop()
		o.flushTimer = nil
	}
	_ = o.w.Flush()
}

// Close 停止定时 flush 并冲刷剩余（进程退出调用）。
func (o *out) Close() {
	o.stopOnce.Do(func() { close(o.stopCh) })
	o.flushNow()
}

// scheduleFlushLocked 确保定时 flush 已启动（持锁调用）。
func (o *out) scheduleFlushLocked() {
	if o.flushTimer != nil {
		return // 已有定时器在途
	}
	o.flushTimer = time.AfterFunc(flushInterval, o.flushTick)
}

// flushTick 定时 flush：冲刷缓冲并复位定时器（若期间有新数据）。
func (o *out) flushTick() {
	o.mu.Lock()
	o.flushTimer = nil
	_ = o.w.Flush()
	// 检查是否有新数据（写回时 scheduleFlushLocked 会重建定时器）
	o.mu.Unlock()
	select {
	case <-o.stopCh:
	default:
	}
}

// bridgeSession：一个会话 + 常驻 run goroutine（消费队列，队列空即返回）
type bridgeSession struct {
	id string
	// wd 是**会话级**的 cwd 状态（workdir.State）。
	//
	// 为什么挂在会话上而不是引擎上：引擎（连同工具集）会随 **rebuildLoop** 重建
	//（切模型 / 切人格 / 切 provider）⇒ 状态若在引擎里，切一次模型就丢 cwd
	//（模型于是又开始每次 `cd X && ...`）。挂在会话上 ⇒ 跨重建存活。
	wd *workdir.State
	// eng 本会话当前的工具引擎（rebuildLoop 会换）。
	//
	// 为什么留着：工具引擎持有**会话级 cwd 状态**（workdir.State）⇒ 想回答
	// 「这个会话现在的工作目录是哪个」只能问引擎（工具描述里就带着它）。
	// 留着引用也让「重建后 cwd 是否还在」这类不变量**可被测试直接断言**。
	eng *tools.Engine
	// voiceFront 实时语音前台会话（voice.global）：rebuildLoop 后需重挂 voice_background 工具。
	voiceFront bool
	// voiceBgKey 上次装配 voice_background 时的 voice.background.llm 指纹（热更新检测）。
	voiceBgKey string
	// runtime 本会话所属的工作区运行态（rebuildLoop 用它取技能/插件/MCP/子代理）。
	// nil = 旧会话（按 bs.workspace 兜底 re-resolve）。
	runtime *workspaceRuntime
	s       *session.Session
	loop    *agents.AgentLoop // per-session loop（model/effort 运行时可切；persona 切换重建）
	// cfgMu 保护 provider/model/effort/providerExplicit：dispatch goroutine（资料页保存、
	// switch_*）写，run goroutine（emit/metrics/checkpoint）每条事件读 —— 不加锁就是
	// data race（P1-10 复审 B-2）。
	cfgMu  sync.RWMutex
	effort string
	// serviceTier 服务档位（"priority"/"flex"/端点自定义；"" = 不发）。
	// 与 effort 同为「下轮生效」的请求级参数：switch_service_tier 改它 + 同步 loop。
	serviceTier string
	model       string // 当前模型（switch_model 设置；下一次请求生效）
	provider    string // 当前 provider（set_provider 重建时更新；emit 打标价表用）
	// subagentEffort 子 agent 档位持有者（spawn/explore/文件化人设 loop）：switch_effort
	// 时与主 loop 同步 —— 子 agent 追随主 loop（2026-09 决策）。rebuildLoop 换代。
	subagentEffort *subagentEffortRef
	// skillCaps 本会话的技能能力面（装配期算好后随 loop 换代一起替换；见
	// skill_capability.go）。宿主 UI 与 skills 命令读它，**不重算** —— 重算会让
	// 「面板显示可用的技能」与「loop 实际注入的清单」变成两个事实源。
	skillCaps *skills.Capabilities
	// hookDisp 本会话长期持有的 hooks 派发器（v2，2026-12）。
	//
	// 为什么不是每次 hooks_set 重建：Dispatcher 是在途 async hook 的回调归属
	//（结果要回到这个会话），重建会把旧 Dispatcher 的异步结果变成孤儿。
	// 配置变更走 Dispatcher.SetConfig（下一次派发生效），本字段不变。
	hookDisp *hooks.Dispatcher
	// providerExplicit 本会话 Provider 是否由用户显式指定（switch_model 携带 provider /
	// 新会话 UI 指定）。true 时 rebuildAll 不再按模型名全局字母序重解析归属——
	// 避免「glm-5.3-flash 同时存在于 opencode+zhipu 时被字母序改写到 opencode」
	//（2026-09 修复：会话 Provider 归属以用户选择为准，不用模型名猜）。
	providerExplicit bool // guarded by cfgMu
	mode             *agents.Mode
	persona          string // 当前 Persona（"code"/"work"；switch_persona 重建 loop）
	ctx              context.Context
	cancel           context.CancelFunc
	wake             chan struct{}
	out              *out

	// hubOnAgentEnd Hub 会话的本轮收尾钩子（nil = 未接线）。RunStream 层事件只经
	// bs.emit 发出（Session 的 WithEventHandler 收不到 agent_*），所以钩子必须挂在 emit。
	// 传整个 AgentEnd 而不只是正文：结果回推触发的群 run 要按 FinishReason 决定
	// 是否落账（被中断的运行不写半截总结）。segs 是按 LLM 轮次分段的正文。
	hubOnAgentEnd func(ae *events.AgentEnd, segs []hubSegment)
	// hubOnRunEnd 群会话根 run **真正**收尾（running/闩都已放开）之后的推进钩子
	// （P3b-04：自动对话串行泵 + 忙目标任务泵）。nil = 非群会话。
	hubOnRunEnd func()
	// hubGroupWake 当前群 run 绑定的轮次（UserInputsConsumed 从 hidden 块解析）。
	// 只在 emit（dispatchMu 内）读写；finishHubRound 用完后清空。
	hubGroupWake *agenthub.GroupWakeHeader
	// hubGroupRunWakeID 是刚收尾那一轮投递的 wake id（P6-09）：hubOnRunEnd 用它
	// 精确收口账本，而不是把该目标所有 running 记录都标 done。emit 内写，
	// hubOnRunEnd 读（同一 goroutine）。
	hubGroupRunWakeID string
	// hubGroupRunNoFinish 标记「这一轮不该由 AgentEnd 收口账本」（B2：429 已把
	// 投递退回队列）。emit 内写，hubOnRunEnd 读（同一 goroutine）。
	hubGroupRunNoFinish bool
	// hubWakeDepth/hubWakeTurn 是 hubGroupWake.Depth/Turn 的原子镜像（P3b-04）：
	// group_say 在工具 goroutine 里要算「下一跳深度」，不能直接读 emit 独占的指针。
	hubWakeDepth atomic.Int64
	// hubWakeConvMu/hubWakeConvID 是 hubGroupWake.ConversationID 的镜像（P6-04）：
	// group_say 要用「发起者那一轮所属的对话 id」去校验换代路由，而工具 goroutine
	// 不能直接读 hubGroupWake（emit 线程会改它）。
	hubWakeConvMu sync.Mutex
	hubWakeConvID string
	hubWakeTurn   atomic.Int64
	// hubGroupBusy 该群会话已投递但尚未 AgentEnd 的唤醒。忙时不投第二个快照，
	// 避免两个 round 共用一次 AgentEnd。
	hubGroupBusy atomic.Bool
	// hubRunMedia 本轮根 run 产出的媒体引用（P3 Hub 时间线卡片，见 hub_media.go）。
	// AgentStart 清空、emit 里收集、AgentEnd 收尾时挂到回复消息上。
	hubRunMedia []core.MediaRef
	// hubDelta Hub 流式草稿的生产侧（nil = 项目会话）：群/DM 都按 LLM 轮次分段，
	// 每段一条草稿、一次 LLMEnd 收口一段。只在 emit 的 run goroutine 写。
	hubDelta *hubDeltaSink
	// hubDeltaAgentID/hubDeltaDM 是 hubDelta 的段归属：DM 没有群唤醒头，AgentStart
	// 只有它能告诉 sink「这些 delta 属于哪个智能体」；群会话由 wake 覆盖（同值）。
	hubDeltaAgentID string
	hubDeltaDM      bool
	// hubGroupSeq 单调发号（永不回 0）；hubGroupOwner 是当前 busy 轮的代号
	// （0 = idle）；hubGroupRunSeq 是正在跑的 run 绑定的代号。runLoop 在
	// 「没有 AgentEnd」的终止路径上也要清闩，但旧 run 不能清掉新轮次的闩。
	hubGroupSeq    atomic.Uint64
	hubGroupOwner  atomic.Uint64
	hubGroupRunSeq atomic.Uint64
	// hubTaskResultTask 本次根 run 是「Hub 任务结果回推」唤起的群 run（Project/工作区
	// 任务 AgentEnd → pushHubTaskResult → PushTaskResultUsage → Ask）。这类 run 没有
	// hub_group_wake，但正文必须落成发起者的一条群气泡（不路由/@/唤醒旁人），否则
	// 模型「收到项目结果，我来总结」只存在于会话历史里，群里只剩一张结果卡。
	// 空 = 普通 run（没有 wake 就保持原来的静默语义）。只在 emit（dispatchMu 内）读写：
	// AgentStart 认领、finishHubReply 消费后清空。
	hubTaskResultTask agenthub.TaskID
	// hubTaskResultPending 已回推、还没有 run 认领的 task id（值 = 登记时间，只用于
	// 过期清理）。pushHubTaskResult 在 Ask **之前**登记、Ask 失败撤回；AgentStart 用
	// 起始正文的固定前缀严格匹配认领。跨 goroutine（通知簿 ↔ emit），用锁保护。
	hubTaskResultMu      sync.Mutex
	hubTaskResultPending map[agenthub.TaskID]time.Time
	// hubEngine Hub 会话的工具引擎（记忆/人格变更后重建 loop 时复用：
	// 重建引擎会丢掉正在运行的工具任务与审批等待，没必要）。
	hubEngine *tools.Engine
	// resumeTask 用户对**已结束**子 agent 发送消息时的原地续跑入口（nil = 本会话
	// 没有装配 agent_resume，例如 Work 模式或旧会话）。agent_send 命令在
	// Registry.Send 返回 ErrTaskFinished 时调用它，而不是让用户先手动恢复。
	resumeTask func(ctx context.Context, taskID, message string) (string, error)
	// hubPumpQueue 根 run 结束时推进 Hub 派发队列（nil = 未接线）。
	hubPumpQueue func(workspace, sessionID string)
	// hubTaskIDs 本批 UserInputsConsumed 里的 hub_task id（P2-04 相关性）。
	// 只在 emit（run goroutine）读写；AgentEnd 结算后清空。跨 goroutine 读
	//（task_ack 工具）必须走 hubTaskMu 保护的访问器，否则 -race 会报数据竞争。
	hubTaskIDs []agenthub.TaskID
	hubTaskMu  sync.Mutex
	// hubRunNames 子 run 的展示名（AgentStart.Name）：审批/Ask 事件只有 RunId，
	// 场景2 的 Need 卡要显示「哪个子智能体」就得在这里按 run 建表。只在 emit
	// （dispatchMu 内）写，recordHubNeed 同 goroutine 读；上限 256，防长会话无限增长。
	hubRunNameMu sync.Mutex
	hubRunNames  map[string]string
	// P2.5-04：目标会话运行中的预算硬停。LLMEnd 累计本任务花费，超限时
	// Interrupt 当前 run；finishHubTask 据此把终态落 blocked_budget。
	hubTaskSpentMicro atomic.Int64
	hubBudgetStop     atomic.Bool
	hubBudgetReason   atomic.Value // string
	// hubFinishTask 根 AgentEnd 时结算 hub_task（nil = 非项目会话/未接线）。
	hubFinishTask func(ae *events.AgentEnd)
	// surfaceAgent 本会话当前在投递的插件 run（nil = 没有；09 §6.6，P1c）。
	// emit 是唯一的生产侧（dispatchMu 内读写 seq），dispatch 侧的 cancel/超时
	// 也先拿 dispatchMu 再动它 —— 所以这里用原子指针即可，不需要另加锁。
	surfaceAgentRun atomic.Pointer[surfaceAgentRun]
	// P3a：插件会话的只读状态投影（snapshot/agent.state 共用）。
	// emit 与 dispatch（snapshot）都会读；用独立锁，避免把会话状态塞进 dispatchMu
	// 或 surfaceAgentRun 的锁里。只存状态/run id/错误文案，不存任何正文。
	surfaceStateMu sync.Mutex
	surfaceState   surfaceSessionState
	// hubTaskRunning 根 AgentStart：dispatched → running（P3b-08 B3；nil = 未接线）。
	hubTaskRunning func(runID string)
	// hubBudgetCheck 目标会话 LLMEnd 的预算检查；true = 立即中断本 run。
	hubBudgetCheck func(taskID agenthub.TaskID, spentUSD float64) (bool, string)
	// hubInterrupt 预算硬停时中断当前 run（默认 bs.s.Interrupt；测试可注入计数）。
	hubInterrupt func()
	// hubFailTask 把指定 hub_task 标 failed（注入/坏 header 的静默丢任务兜底）。
	hubFailTask func(ids []agenthub.TaskID, reason string)
	// hubAlert 通用 hub_alert（nil = 未接线）。
	hubAlert func(code, message string)
	// hubNeed 审批/提问事件的 Needs you 钩子（nil = 未接线）。
	hubNeed func(e events.Event)
	// hubExpireNeeds 根 run 结束时收掉该会话挂起的 need。
	hubExpireNeeds func()
	workspace      string     // 工作区根（审批 diff 读取原文件用）
	mobile         *mobileHub // 手机端事件扇出（nil = 未启用；emit 尾部投递）
	// lastUsed 最近一次被宿主访问（open/切回）的时间，供空闲会话 LRU 淘汰。
	lastUsed atomic.Int64 // unix nanos
	// running 主 run 是否在跑（**根** agent_start → true / 根 agent_end → false）。
	// 子 agent 的 agent_end 也走同一个 emit，过滤 ParentRunId/Depth，否则根 run 还在跑
	// 就被标成空闲，Hub 闸门会把任务直派进正在跑的会话（P2-03 复审 B1）。
	// 只供会话列表显示状态点 + Hub 空闲闸门；进程重启后为 false，等下一次事件纠正。
	running atomic.Bool
	// hubSettling 根 AgentEnd 已到、结算尚未完成。emit 会先清 running（main.go 的
	// 运行态分支），再落盘并调 finishHubTask；若 cancel 在这个窗口看到「空闲」，
	// 会把已完成的任务抢成 canceled，而迟到的结算只能静默丢弃（P2-06 复审 B-2）。
	// 覆盖整个 emit，闸门与取消在结算期间都仍算 busy。
	hubSettling atomic.Bool
	// hubHumanIntervened 本轮 hub_task 运行期间被用户插话（P2-09 阶段验收
	// §6.7.5）。只在当前 batch 内有效：新 batch 开口清零，结算时写入账本并
	// 在回推文本里提醒模型先确认人的最新意图。
	hubHumanIntervened atomic.Bool
	// hubDispatchPending 已 Ask 但该任务的根 run 还没开始（takeBatch→AgentStart 窗口）。
	// 闸门据此仍算 busy，避免「检查时空闲、Ask 前 run 已经起来」的并批（P2-03 B1）。
	hubDispatchPending atomic.Bool
	// liveText/liveThink 当前 run 已产出的正文与思考（手机端流式快照）。
	// 流式 chunk 不落盘、hub 也只丢不补：手机弱网丢帧或 WS 重连后，屏幕上
	// 「正在流的那一段」只能靠这份内存快照补回来（见 mobile_server.liveFrame）。
	liveMu    sync.Mutex
	liveText  strings.Builder
	liveThink strings.Builder
	metrics   *FileMetricsStore // 跨会话 usage/成本指标（每 llm_end 记录一条；全局共享）
	// im IM 事件桥（IM 插件启用后装配；emit 全事件漏斗里转发给 Renderer → 飞书推送）
	im *imBridge
	// 注意：字段用具体类型而非 MetricsStore 接口 —— m.metrics（*FileMetricsStore）为 nil 时
	// 赋值进接口会变成「类型非 nil 的 nil 指针」，`bs.metrics != nil` 判空失效 → Record 崩。
	eventsDir string     // 事件日志目录（{ws}/.go-code/events/）
	eventsMu  sync.Mutex // 保护事件日志文件（子 agent 并发事件流写同一文件）
	eventsF   *os.File   // 懒打开的事件日志文件（O_APPEND）

	questions *events.QuestionWaiter // ask_user 提问等待器（工具与 Session 共享；answer_question 命令注入）
	// speech 本会话的语音播报运行时（仅 text_speech/realtime_voice 装配；nil = 未装配）。
	speech *speechSession
	// voice 本会话的实时语音运行时（仅 realtime_voice 且 voice_session_create 后装配）。
	voiceMu sync.Mutex
	voice   *bridgeVoiceSession
	// m 宿主 manager 引用（Voice/Speech 适配器按需取进程级资源）。
	m *manager

	// ViewReducer + checkpoint commit coordinator（目标恢复架构，见 checkpoint.go）：
	// emit 是所有 SDK 事件的唯一漏斗——observe 先 Apply 进 reducer，再发 stdout/IPC；
	// 语义边界触发异步 CommitRecord（SessionRecord = sdk_state + view_checkpoint）。
	reducer *ViewReducer
	coord   *checkpointCoordinator
	// recordCorrupt 本会话的 record 存在但读不出来（块存储计数/摘要对不上）。
	//
	// 为什么必须显式记：create 里 LoadRecord 失败只让 reducer 保持空，而打开会话
	// （new_session）只看 LoadRecordMetadata（只读头部，永远成功）→ 会直接回一份
	// **0 块**的 checkpoint，用户看到的就是「刷新后会话和左栏子智能体全没了」
	//（2026-10-21 实测两份真实会话：块数差 3 / 630）。
	// 置位后：打开路径改走事件重放自愈，且空 reducer 期间不许提交（否则用一份空视图
	// 覆盖掉还能从事件日志重建的历史）。
	recordCorrupt bool
	wsKey         string // workspaceKey（record 路径维度）

	// 序列化缓存：session_id/workspace 的 JSON 字节（会话级不变，emit 高频复用，
	// 避免每个事件（尤其流式 chunk）重复 json.Marshal 这两个常量键值）。
	sidKV []byte
	wsKV  []byte

	// dispatchMu 把「Apply → marshal → stdout → 事件日志 → 提交请求」串行化为
	// per-session 单一序列（docs §3.1.3 step 3-5 的 ordered dispatcher）：
	// 否则并发事件（子 agent / PushTaskResult 与主 run）会在 observe 之后交错写 stdout，
	// 导致前端事件顺序与 reducer/checkpoint 顺序不一致。
	dispatchMu sync.Mutex

	// cron 派生会话标记：非空 = 本会话是某定时任务触发时新建的。
	// 该会话结束时（AgentEnd）据此回写运行账本并推 cron_run_status 事件。
	cronRun     string       // 触发 run_id（账本主键）
	cronLedger  *cron.Ledger // 共享运行账本（nil = 未启用）
	cronStore   *cron.Store  // 共享任务库（finishCronRun 回写 LastStatus 用）
	cronFiredAt time.Time    // 触发时间（Finish 计算耗时用）
	cronJobID   string       // 所属任务 id（事件打标用）
	cronEvDir   string       // 非空 = 事件日志独立目录（cron_sessions/<wsKey>/<jobID>；不落工作区 events）

	// AgentEnd 快照归档暂存：emit 的 AgentEnd 分支先记录状态/结果，待事件落盘后
	//（logEventLine 之后）调用 finishCronRun 归档（保证 ExtractMessages 读到完整对话）。
	cronEndStatus  cron.RunStatus
	cronEndErr     string
	cronEndContent string

	// isCron 标记本会话为定时任务派生会话：不出现在 workspace 会话列表，
	// 不被 workspace 级操作（中断全部/删除工作区/重建）误伤，独立归 Cron 管理。
	isCron bool
	// isDream 标记本会话为 Dream 巡检派生会话：与 cron 同类（不出列表、不参与
	// workspace 级操作），但收口走 dreamSessionDone（见 dream_scheduler.go）。
	isDream bool
	// dreamTally Dream 巡检台账（nil = 非 Dream 会话）：收口时写进运行记录的 repos。
	dreamTally *dreamTally
	// dreamSessionDone Dream 派生会话的 AgentEnd 钩子（nil = 非 Dream 会话）。
	// 与 cronEnd* 一样在 emit 的 AgentEnd 分支先暂存状态，等事件落盘后再调用。
	dreamSessionDone func(errMsg, final string)

	// 注：沙箱放行确认已抽象到工具层审批通道（askSandboxApproval → ToolApprovalRequested
	// + approve 命令，见 sandboxReleaseGate），不再有独立的 sandbox_blocked 模态。

	lastActive atomic.Int64 // 最近活跃 unix ms（list updated_at 排序依据；run goroutine 写入、主 goroutine 读，用 atomic 免锁）
}

// isStreamingChunkType 流式增量事件（content_chunk / reasoning_chunk）——不落盘。
// 按**事件类型**判定（emit 手上就是 typed event），不扫描序列化后的行：
// 事件行的 JSON key 按字母序排列（content 在 event_type 之前），长 chunk 会把
// event_type 推到很后面，靠行首子串匹配会漏判；反过来在工具结果里搜子串又会误判。
func isStreamingChunkType(t events.EventType) bool {
	switch t {
	case events.ContentChunkType, events.ReasoningChunkType:
		return true
	// 工具运行中的输出尾巴（tail -f）：同一类「可重建的展示层增量」——
	// 最终结果一定由 tool_run_end 携带，尾巴只是等待时的窗口。落盘只会让事件日志
	// 按「命令跑了多久」线性膨胀（一条 10 分钟的命令 ≈ 2400 帧）。
	case events.ToolOutputType:
		return true
	// 媒体预览帧（llm_media_preview）：展示层增量，终图由 llm_media_end 携带引用。
	// 与 chunk 同一条纪律 —— 一次 3 帧的生成不该往事件日志里落几百 KB 的 data URL。
	case events.MediaPreviewType:
		return true
	// 语音/播报 UI 状态（voice_event）：高频短命，不进事件日志/checkpoint（03 §7.3）。
	case events.VoiceEventType:
		return true
	}
	return false
}

// logEventLine 把转发给前端的事件行旁路追加到该会话事件日志（展示时间线，可重放重建链路）。
// 定时任务派生会话的事件日志重定向到 cronEvDir（独立记录，不进工作区会话历史）。
// 不 fsync：可重建的展示层数据，丢最新几行不致命；fsync 每行会拖慢事件转发。
//
// 流式增量不落盘（2026-09-10，见 docs/SESSION_JSONL_STATE_O2_FIX.md）：
// content_chunk / reasoning_chunk 是**可重建**的增量——实测占事件日志体积 78.5%
// （某会话 330,613 行 / 83 MB），而最终文本已由 llm_end.content / llm_end.reasoning
// 携带（reducer 有显式兜底 `b.Text == "" && e.Content != ""`；cron ExtractMessages
// 主用 agent_end.content）。落盘只保留事件**时间线**（run_id + timestamp + 工具起止
// + usage/cost），既省 78% 体积，又保住历史 trace 的唯一数据源。
func (bs *bridgeSession) logEventLine(line []byte) {
	// 落盘的那一份去掉 agent_end 的 tool_calls（2026-11-11）：
	//
	// 子智能体的完整流水在**它自己的 journal** 里（agents/<taskId>.jsonl，
	// agent_history 命令按页取），事件流这一份是纯重复 —— 实测占事件日志 10.2%
	// （一个会话 114.5MB / 1585 条）。全仓库无消费方：前端只在 mock 里出现
	// tool_calls，reducer 不看它，后端读的是 journal 的 state.messages。
	//
	// stdout 那一份**保留**（实时流不变）。
	if bytes.Contains(line, []byte(`"event_type":"agent_end"`)) {
		line = stripTopLevelField(line, "tool_calls")
	}
	// llm_end 的 tool_calls（2026-11-19，爬 2）：**模型本轮请求的工具调用**。
	//
	// 为什么它是纯冗余：它与 `tool_run_start.arguments` **同源**（同一批调用的参数，
	// 逐字相同 —— provider 原文 vs SDK 重序列化），而 tool_run_start 那份**被 reducer
	// 消费**（工具块的参数展示）⇒ 只能裁 llm_end 这一份。
	//
	// 全仓库零消费方（2026-11-19 逐处核对）：reducer 对 `.ToolCalls` **零引用**；
	// trace / memory / cron 零引用；前端只读 `typeof raw.tool_calls === 'number'`
	//（那是 AgentEnd 的**计数**字段，不是数组）。
	// 实测体量：最近 6 个会话的事件文件（1.6GB）里，llm_end.tool_calls 占
	// **153.6MB = 9.4%** ⇒ 裁掉即止住事件日志 9% 的增速。
	//
	// **不影响 checkpoint / 会话恢复**：落盘裁剪只动文件；reducer 吃的是实时流
	// （stdout 那一份**保留**），且本来就不看这个字段。
	// 等价性由 events_toolcalls_equivalence_test.go 钉住（重放两条路 ⇒ checkpoint
	// 字节必须相同）。
	//
	// 成本：每条 llm_end 多一次顶层扫描（实测 1867ns / 365MB/s，见
	// events_strip_bench_test.go）—— 落盘路径，可接受。
	if bytes.Contains(line, []byte(`"event_type":"llm_end"`)) {
		line = stripTopLevelField(line, "tool_calls")
	}
	dir := bs.eventsDir
	if bs.cronEvDir != "" {
		dir = bs.cronEvDir
	}
	if dir == "" {
		return
	}
	bs.eventsMu.Lock()
	defer bs.eventsMu.Unlock()
	if bs.eventsF == nil {
		evPath := filepath.Join(dir, bs.id+".jsonl")
		// 会话被**重新激活**（用户打开旧会话继续聊）时，它的事件日志可能已被
		// 后台封存成 `.gz` ⇒ 追加前先解压还原成明文（原子）。
		// 不还原就会**新建一个空的 .jsonl** ⇒ 旧事件留在 .gz 里，而新事件进了
		// 空文件 ⇒ 事件流被劈成两半（trace 面板只看到后半截）。
		if _, err := os.Stat(evPath); os.IsNotExist(err) {
			if _, rerr := eventslog.Restore(evPath); rerr != nil {
				fmt.Fprintf(os.Stderr, "[events] 还原封存日志失败 sid=%s: %v\n", bs.id, rerr)
			}
		}
		f, err := os.OpenFile(evPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // 事件日志含敏感内容，0600
		if err != nil {
			return
		}
		bs.eventsF = f
	}
	_, _ = bs.eventsF.Write(append(line, '\n'))
}

// sandboxReleaseGate 沙箱拦截放行门（装配期注入 WithRelease）。
// 决策统一抽象到工具层审批通道（2026-08-28 用户决策）：沙箱层不弹独立确认框，
// 命中拦截时按会话权限模式分派：
//   - full-access / all-pass：无沙箱直通（防御分支，正常不经本门——后端已切换直通）；
//   - bash 本就在工具层审批的模式（accept-edits/manual/hitl/normal/未设模式：
//     bash 自声明 RequiresApproval + 注入 approver → 执行前已预审）→ 自动放行重跑，
//     不重复打扰用户；
//   - 其余（auto 等 bash 全自动模式，无预审）→ 发起工具层审批请求
//     （ToolApprovalRequested 事件，UI 展示命令 + 被拒路径；用户经 approve 命令
//     决策；超时 /= 会话关闭 = 拒绝，安全默认）。
type sandboxReleaseGate struct {
	m  *manager
	ws string
	id string
}

func (g *sandboxReleaseGate) Release(ctx context.Context, spec sandbox.ExecSpec, blockHint string) bool {
	bs := g.m.get(g.ws, g.id)
	if bs == nil {
		return false
	}
	// full-access/all-pass：无沙箱直通，不弹审批
	if bs.mode != nil {
		switch modeName(bs.mode) {
		case "full-access", "all-pass":
			return true
		}
	}
	// bash 在工具层已预审（ApprovalRequired / 未设模式走工具自声明 + 注入 approver）
	// → 不重复问，自动放行重跑（用户已在执行前审过该命令）。
	if bs.mode == nil || bs.mode.Approve == nil ||
		bs.mode.Approve(core.ToolCall{Name: "bash"}) != agents.ApprovalAuto {
		return true
	}
	// auto 等 bash 全自动模式：沙箱拦截 → 工具层审批通道
	return bs.askSandboxApproval(ctx, g.m, spec, blockHint)
}

// askSandboxApproval 沙箱拦截 → 工具层审批通道：先注册审批请求（注册先行语义，
// 拿到 wait 再发事件）→ 发 ToolApprovalRequested（携带命令 + 被拒路径 hint）→
// 阻塞等用户决策（approve 命令经 Session.Approve 注入；超时/取消 = 拒绝）。
func (bs *bridgeSession) askSandboxApproval(ctx context.Context, m *manager, spec sandbox.ExecSpec, blockHint string) bool {
	cmdJSON, _ := json.Marshal(spec.Command)
	args := `{"command":` + string(cmdJSON) + `}`
	call := core.ToolCall{Name: "bash", Id: "sbx-" + bs.id + "-" + fmt.Sprint(time.Now().UnixNano()), Arguments: args}
	wait, err := bs.s.RequestApproval(ctx, call)
	if err != nil {
		return false // 审批通道不可用/会话关闭：安全默认拒绝
	}
	bs.out.writeLine(map[string]any{
		"event_type": events.ToolApprovalType,
		"id":         call.Id,
		"name":       call.Name,
		"arguments":  args,
		"hint":       blockHint, // 被拒路径/操作详情（UI 审批弹窗展示）
		"timestamp":  time.Now(),
		"session_id": bs.id,
		"workspace":  bs.workspace,
	})
	ok, err := wait(ctx)
	return err == nil && ok
}

// derived 本会话是否由宿主派生（cron 定时任务 / Dream 巡检）。
//
// 派生会话不是"用户的会话"：不进会话列表、不参与 workspace 级操作（中断全部 /
// 关闭 / 删除工作区 / 配置重建），也不做自动标题这类只给用户看的事。
func (bs *bridgeSession) derived() bool { return bs.isCron || bs.isDream }

func (bs *bridgeSession) wakeRun() {
	select {
	case bs.wake <- struct{}{}:
	default:
	}
}

// emit SDK 事件 → stdout（注入 session_id + workspace 路由键，事件自包含）
func (bs *bridgeSession) emit(e events.Event) {
	// per-session ordered dispatcher：Apply、marshal、stdout、日志、commit 请求
	// 必须按同一序列执行（并发子 agent / 任务结果事件不得与主 run 交错）。
	bs.dispatchMu.Lock()
	defer bs.dispatchMu.Unlock()
	// 结算窗口：从根 AgentEnd 进入 emit（下面会清 running）到 finishHubTask 完成，
	// 取消/队列闸门都必须仍看到 busy。defer 兜底所有提前 return；正常路径在结算
	// 完成后、触发下一次泵之前显式清除（否则泵可能趁 latch 未清看到忙而漏派发）。
	// 项目会话与 Hub 智能体会话（群内 agent 目标任务，P3b-05）同口径：群轮闩在
	// finishHubReply 里已经放开，没有这把 latch 的话，结算窗口里的取消会把
	// 「已经跑完、正在回推」的任务抢成 canceled。
	settling := false
	if ae, ok := e.(*events.AgentEnd); ok && ae.ParentRunId == "" && ae.Depth == 0 &&
		bs.runtime != nil {
		settling = true
		bs.hubSettling.Store(true)
		defer func() {
			if settling {
				bs.hubSettling.Store(false)
			}
		}()
	}
	prov, _, _, _ := bs.cfgSnapshot() // 价表/指标打标（run goroutine 与资料页写并发）

	// Hub DM：本轮最终回复进 DM 索引（左栏预览/搜索/未读）。上下文仍以 session jsonl
	// 为准 —— 两份数据分工见 §6.1.3。空回复（纯工具轮/中断）由 appendHubReply 跳过。
	// 只认**根 run** 的收尾：子 agent 的事件走同一个 handler（subagent 直接把
	// tc.Handler 交给子 loop），不过滤就会把子 agent 的内部答复写进 DM 索引
	//（左栏预览/历史里冒出「智能体说的话」）。
	if ae, ok := e.(*events.AgentEnd); ok && bs.hubOnAgentEnd != nil &&
		ae.ParentRunId == "" && ae.Depth == 0 {
		var segs []hubSegment
		if bs.hubDelta != nil {
			// 先收口流式草稿：每一段的 delta 都必须早于它的 final hub_message
			//（前端按 message_id 用 final 替换草稿，先 final 后 delta 会被当迟到丢弃）。
			segs = bs.hubDelta.finish()
		}
		bs.hubOnAgentEnd(ae, segs)
	}

	// IM 镜像推送：会话事件 → Renderer → 飞书（有镜像关联的会话）。
	// 必须在 dispatchMu 内：与 stdout/日志同序（IM 消息不早于对应 UI 事件）。
	// 注意：RunStream 层事件（agent_start/content_chunk/llm_end）只经 emit 发出，
	// WithEventHandler（Session 层）收不到它们——IM 推送必须挂在这里（原挂在
	// main.go WithEventHandler，导致回复内容永远到不了 Renderer → IM 无回复）。
	if bs.im != nil {
		bs.im.OnSessionEvent(bs.workspace, bs.id, e)
	}

	// checkpoint 漏斗先行：reducer.Apply（稳定视图）+ 提交边界检测。
	// 必须在 marshal/写 stdout 之前——checkpoint 与实时事件保持同一顺序。
	bs.observe(e)
	// 性能：避免 marshal→unmarshal→marshal 三次序列化。直接 marshal 一次，
	// 在原始字节上注入 session_id/workspace（JSON 对象首部插入键），
	// 宿主附加字段（cost_usd/todos/diff）用 map 只对"需要注入"的事件构造。
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	// 在 {"event_type":"...","run_id":"..."} 首部注入 session_id/workspace
	//（保持合法 JSON：在第一个 { 后插入键值对）。键值字节已缓存（会话级不变）。
	//
	// **先删后注入**（2026-11 用户报障的真实事故）：events.TaskPromoted 等结构自己带
	// `session_id`（无 omitempty，值为空串），注入是前置的，而 JSON 重复键**后者胜** ——
	// 后端读到空串，就把「已摘为后台任务」路由到当前打开的会话（cybertron-gogroup 的一行
	// 出现在 agent-server-g 的转录里）。Envelope 把「删 + 注入」合成一个入口：每行顶层
	// 恰好一份，调用方没有「只做一半」的余地。热路径仍然只有一次 Contains。
	hostKVs := []jsonwire.KV{
		{Key: "session_id", Value: bs.sidKV},
		{Key: "workspace", Value: bs.wsKV},
	}
	injected, err := jsonwire.Envelope(b, hostKVs)
	if err != nil {
		// 结构异常（非对象 / 无法安全扫描）：绝不能带着事件自带的空 session_id 出门。
		// 解码→覆盖→重编码（键顺序变成字典序，归属是确定的）；仍失败就丢弃这一行并
		// 留诊断 —— 少一条事件可以接受，落进错误会话不可接受。
		injected, err = jsonwire.ForceKeys(b, hostKVs)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[envelope] 丢弃无法修正的事件行 sid=%s ws=%s err=%v\n", bs.id, bs.workspace, err)
			return
		}
	}
	// 宿主附加字段（按事件类型）
	var extras map[string]any
	switch ev := e.(type) {
	case *events.ContentChunk:
		bs.appendLiveText(ev.Content)
		if bs.hubDelta != nil {
			bs.hubDelta.feed(ev.RunId, ev.RequestId, ev.Content)
		}
	case *events.ReasoningChunk:
		bs.appendLiveThink(ev.Content)
	case *events.AgentStart:
		if ev.RunId != "" && ev.Name != "" && (ev.ParentRunId != "" || ev.Depth > 0) {
			bs.rememberHubRunName(ev.RunId, ev.Name)
		}
		if ev.ParentRunId == "" && ev.Depth == 0 {
			if bs.hubGroupWake != nil {
				// 记住这一轮群 run 的 busy 代号：runLoop 的兜底清理只能清自己那一代。
				bs.hubGroupRunSeq.Store(bs.hubGroupOwner.Load())
			}
			if bs.hubDelta != nil {
				if wake := bs.hubGroupWake; wake != nil {
					// 第一段的 message_id 在这里预分配（final 复用同一个 ID，
					// 保留 P3a-09 的「AgentStart 分配 → final 同 ID」语义）。
					if wake.MessageID == "" {
						wake.MessageID = agenthub.NewID(agenthub.PrefixMessage)
					}
					bs.hubDelta.bindRun(ev.RunId, string(wake.GroupID), string(wake.AgentID), wake.RoundID, wake.MessageID)
				} else if bs.hubDeltaDM {
					bs.hubDelta.bindRun(ev.RunId, "", bs.hubDeltaAgentID, "", "")
				}
			}
			// Hub 任务结果回推触发的群 run：没有 hub_group_wake，但起始正文就是那条
			// task_result。认领后由 finishHubReply 把正文落成发起者的一条群气泡
			// （不路由/@/唤醒）。只有群会话有 hubOnRunEnd —— DM/项目会话不走这条路径。
			if bs.hubOnRunEnd != nil {
				if bs.hubGroupWake == nil {
					bs.claimHubTaskResultPush(ev.Content)
				} else {
					// 混合批（wake + 结果回推）：本轮归 wake，标记不得外溢到下一轮。
					bs.takeHubTaskResultTask()
				}
			}
		}
		bs.resetLive() // 新 run：旧 run 的残留文本不能串到这一轮
		if ev.ParentRunId == "" && ev.Depth == 0 {
			bs.hubRunMedia = nil // 新一轮根 run：清掉上一轮的媒体收集
		}
	case *events.UserInputsConsumed:
		// 相关性（§6.7.2）：只认 batch 开口（Injected=插话不算新任务）。
		// 注入路径消费到的 hub_task 不能静默丢：闸门失效 → 任务 failed + 告警。
		ids, bad := hubTaskIDsOf(ev.UserContents)
		if bad > 0 && bs.hubAlert != nil {
			bs.hubAlert("bad_header", fmt.Sprintf("有 %d 个 hub_task header 无法解析", bad))
		}
		// 群唤醒绑定（P3b-01a）：同一批里的 hidden 块决定 AgentEnd 归哪一轮。
		wakes, badWakes := hubGroupWakesOf(ev.UserContents)
		if badWakes > 0 && bs.hubAlert != nil {
			bs.hubAlert("bad_header", fmt.Sprintf("有 %d 个 hub_group_wake header 无法解析", badWakes))
		}
		if ev.Injected {
			if bs.hubTaskCount() > 0 {
				bs.hubHumanIntervened.Store(true)
			}
			if len(ids) > 0 && bs.hubFailTask != nil {
				bs.hubFailTask(ids, "injected_conflict: 任务消息被运行中插话消费（空闲闸门失效）")
			}
		} else {
			bs.bindHubTasks(ids)
			bs.hubTaskSpentMicro.Store(0)
			bs.hubBudgetStop.Store(false)
			bs.hubBudgetReason.Store("")
			bs.hubHumanIntervened.Store(false) // 新 batch 开口：上一轮介入不外溢
			bs.setHubGroupWake(nil)
			if len(wakes) > 0 {
				if len(wakes) > 1 && bs.hubAlert != nil {
					bs.hubAlert("bad_header", fmt.Sprintf("一批用户输入里有 %d 个群唤醒，取最后一个", len(wakes)))
				}
				bs.setHubGroupWake(wakes[len(wakes)-1])
			}
		}
	case *events.LLMEnd:
		bs.lastActive.Store(time.Now().UnixMilli()) // 有产出 → 更新最近活跃
		bs.setLiveText(ev.Content)                  // 与手机端一致：最终文本覆盖累计增量
		// 收口这一段草稿：段正文以 LLMEnd.Content 为权威（草稿只用于流式），
		// Content 为空就是空段 —— 落账时过滤（纯工具轮不产生空气泡）。
		if bs.hubDelta != nil {
			bs.hubDelta.closeSegment(ev.RunId, ev.Content)
		}
		if ev.Usage != nil {
			// 成本金额已由 provider 填充进 Usage.Cost（µUSD，上游自报优先、缺失才按价表
			// 折算，见 provider.ApplyUsageCost）并随 MetricsEntry 持久化；
			// cost_usd 浮点字段仅供前端展示（USD）。
			costUSD := costUsd(prov, ev.Model, *ev.Usage)
			// P2.5-04：日预算/单任务预算的运行中硬停。只对当前 hub_task 生效；
			// 花费累计用 LLMEnd 的每次调用来近似（最终以 AgentEnd 结算为准）。
			curTaskID := bs.currentHubTaskID()
			if bs.hubBudgetCheck != nil && curTaskID != "" {
				spent := float64(bs.hubTaskSpentMicro.Add(int64(costUSD*1e6))) / 1e6
				if !bs.hubBudgetStop.Load() {
					if stop, reason := bs.hubBudgetCheck(curTaskID, spent); stop {
						bs.hubBudgetStop.Store(true)
						bs.hubBudgetReason.Store(reason)
						if bs.hubInterrupt != nil {
							bs.hubInterrupt()
						} else {
							bs.s.Interrupt()
						}
					}
				}
			}
			if bs.metrics != nil {
				_ = bs.metrics.Record(MetricsEntry{
					Timestamp: ev.Timestamp, Workspace: bs.workspace,
					SessionID: bs.id, Provider: prov, Model: ev.Model, Usage: *ev.Usage,
				})
			}
			extras = map[string]any{"cost_usd": costUSD}
			// 清单价（按价目表应付）与实收不同时才下发：订阅/额度端点每笔实收 0，
			// 前端据此显示「≈$x」，而不是让用户以为自己配的价目没生效。
			if list := listCostUsd(*ev.Usage); list > costUSD {
				extras["list_cost_usd"] = list
			}
		}
	case *events.LLMStart:
		// 一次 LLM 调用 = 一段草稿（场景2b）：新 RequestId → 新 message_id。
		if bs.hubDelta != nil {
			bs.hubDelta.beginSegment(ev.RunId, ev.RequestId)
		}
	case *events.LLMError:
		// 失败尝试也要进账（2026-09-23 决策）：metrics 以 Kind=attempt_failed 单列
		// （调用数只数 call，重试浪费看 RetryCostUsd）；cost_usd 供前端会话成本累计 +
		// 重试块展示。用量可能为 nil（OpenAI 系协议 usage 只在收尾帧 → 中途失败拿不到）
		// —— 此时仍记一行（FailedAttempts 计数用），不污染 token/成本合计。
		//
		// 2026-12（03 §7.1）：取消类（aborted/canceled）不计 attempt_failed/failed；
		// 取消只计一次 —— 以 LLMCancelled（kind=attempt_aborted）为 Response 取消终态。
		// 这里仍下发 cost_usd（旧客户端/重试块兼容），但不写 metrics 行。
		cancelAttempt := ev.ErrorKind == "aborted" || ev.ErrorKind == "canceled"
		if !cancelAttempt {
			entry := MetricsEntry{
				Timestamp: ev.Timestamp, Workspace: bs.workspace, SessionID: bs.id,
				Provider: prov, Model: ev.Model, Kind: MetricsKindAttemptFailed,
			}
			if ev.Usage != nil {
				entry.Usage = *ev.Usage
				attemptCost := costUsd(prov, ev.Model, *ev.Usage)
				extras = map[string]any{"cost_usd": attemptCost}
				// 清单价与实收不同时一并下发（与 llm_end 同口径）：失败轮也要记「这些 token
				// 值多少」，否则每次重试浪费都会让清单价与用量对不上，刷新后还会往回跳。
				if list := listCostUsd(*ev.Usage); list > attemptCost {
					extras["list_cost_usd"] = list
				}
			}
			if bs.metrics != nil {
				_ = bs.metrics.Record(entry)
			}
		} else if ev.Usage != nil {
			// 保留旧客户端的成本展示（新客户端带 response_id 时跳过本次记账，等 LLMCancelled）。
			attemptCost := costUsd(prov, ev.Model, *ev.Usage)
			extras = map[string]any{"cost_usd": attemptCost}
			if list := listCostUsd(*ev.Usage); list > attemptCost {
				extras["list_cost_usd"] = list
			}
		}
		// 重试会换 RequestId：丢弃失败那次已流出的半截正文（不冻成气泡），
		// 成功的那次由新的 LLMStart 开新段、新 message_id。
		if ev.WillRetry && bs.hubDelta != nil {
			bs.hubDelta.discardSegment(ev.RunId)
		}
	case *events.LLMCancelled:
		// Response 级取消终态（不是失败）：metrics 单列 attempt_aborted（取消只计一次），
		// 用量/成本以本事件为准（同一次取消的 llm_error{aborted} 已跳过 metrics）。
		bs.lastActive.Store(time.Now().UnixMilli())
		_, model, _ := bs.modelCfg()
		entry := MetricsEntry{
			Timestamp: ev.Timestamp, Workspace: bs.workspace, SessionID: bs.id,
			Provider: prov, Model: model, Kind: MetricsKindAttemptAborted,
		}
		if model != "" {
			// LLMCancelled 本身不带 model 字段（03 §7.1 契约）；宿主把本轮实际模型作为
			// UI extras 下发，前端 Turn 指标才有归因（与 llm_end 的 model 同口径）。
			extras = map[string]any{"model": model}
		}
		if ev.Usage != nil {
			entry.Usage = *ev.Usage
			costUSD := costUsd(prov, entry.Model, *ev.Usage)
			if extras == nil {
				extras = map[string]any{}
			}
			extras["cost_usd"] = costUSD
			if list := listCostUsd(*ev.Usage); list > costUSD {
				extras["list_cost_usd"] = list
			}
		}
		if bs.metrics != nil {
			_ = bs.metrics.Record(entry)
		}
		if bs.hubDelta != nil {
			// 取消的段落不进 Hub 最终回复（与 abort 语义一致）：丢弃流式草稿段。
			bs.hubDelta.discardSegment(ev.RunId)
		}
	case *events.ToolApprovalResolved:
		// 审批收口：Hub need 由 AgentEnd/ToolResponse 兜底清理；这里仅更新活跃时间，
		// 让会话列表不会因长时间等审批后被误判空闲。
		bs.lastActive.Store(time.Now().UnixMilli())
	case *events.ToolStart:
		if bs.hubDelta != nil {
			bs.hubDelta.flush()
		}
	case *events.ToolResponse:
		bs.lastActive.Store(time.Now().UnixMilli()) // 有产出 → 更新最近活跃
		// 工具产出的媒体（image_gen）：收集给 Hub 回复消息（P3 时间线卡片）。
		// 子 agent 的工具不进主时间线（AgentTaskId 非空跳过）。
		if ev.AgentTaskId == "" {
			for i := range ev.Media {
				if ev.Media[i].Ref != nil {
					bs.addHubRunMedia(*ev.Media[i].Ref)
				}
			}
		}
		if todoResponseCarriesSnapshot(ev) {
			// 快照属主 = 发出本次调用的运行（事件携带；见 events.ToolResponse.Todos）：
			// 子 agent 的 todo_* 带它自己那份清单，主会话清单不得被顶掉。
			// 判据同时覆盖**编排型工具**（codemode）：脚本里的 todo_* 是嵌套调用、不发
			// 事件，快照由外层响应代发（见 todoResponseCarriesSnapshot）。
			extras = map[string]any{"todos": todosOf(bs, ev.Todos)}
		}
		if strings.HasPrefix(ev.Name, "Cron") {
			bs.out.writeLine(map[string]any{"event_type": "cron_changed", "workspace": bs.workspace, "session_id": bs.id})
		}
	case *events.MediaEnd:
		// 模型原生产出的媒体终图（Responses hosted image_generation）：终态完成后
		// 收集引用给 Hub 回复消息；失败/拒答没有可挂的资产（错误已在流里显示）。
		if ev.Status == "completed" && ev.Media != nil && ev.Media.SHA256 != "" && ev.AgentTaskId == "" {
			bs.addHubRunMedia(*ev.Media)
		}
	case *events.AgentEnd:
		// 选区引用收尾（V2 §12.2 M11）：只清**已注入**的 refs —— 用户在这次运行期间
		// 新选、还没发送的 chip 必须留着（清了就是「我明明选了却没生效」）。会话删除
		// 才无条件全清（见 case CmdDeleteSession）。
		//
		// 只认根 run 的收尾：子 agent 的 AgentEnd 也走同一个 handler（subagent 直接把
		// tc.Handler 交给子 loop），不过滤会在子任务结束时把主会话的待发 chip 清掉。
		// 注意：快照归档（finishCronRun 内 ExtractMessages 读事件日志）必须在本事件
		// 写入日志之后执行，否则 agent_end 尚未落盘，最后一条助手回复会丢失。
		// 因此这里只记录状态，归档推迟到 logEventLine 之后（见 emit 尾部）。
		bs.resetLive() // run 结束：手机端已清空 live，快照不能留旧文本（否则重连会重影）
		bs.cronEndStatus = cron.StatusSuccess
		bs.cronEndErr = ""
		if ev.FinishReason == core.FinishReasonError || ev.Error != "" {
			bs.cronEndStatus = cron.StatusError
			bs.cronEndErr = ev.Error
		}
		bs.cronEndContent = ev.Content
	case *events.ToolApprovalRequested:
		// RunId 已由 SDK 携带（事件自包含）；再补审批预演 diff（文件变更预览）
		extras = bs.approvalExtras(ev)
	case *events.CompressEnd:
		// 压缩调用用量/成本计入跨会话指标（llm_end 不覆盖压缩轮；压缩成本此前在
		// 指标层缺失）。仅记录成功压缩（Usage 非 nil；失败降级无产出不计费）。
		if ev.Usage != nil && ev.Usage.Cost.Total > 0 && bs.metrics != nil {
			_ = bs.metrics.Record(MetricsEntry{
				Timestamp: time.Now(), Workspace: bs.workspace,
				SessionID: bs.id, Provider: prov, Model: ev.Model, Usage: *ev.Usage,
			})
		}
		extras = map[string]any{"todos": todosOf(bs, ev.Todos)}
	}
	if len(extras) > 0 {
		// 直接构造 jsonwire.KV（避免 marshal→unmarshal 中间 map）。
		// 同样走 Envelope：宿主字段（cost_usd/todos/diff）与事件自带的同名字段并存时，
		// 后者胜的解析规则会让宿主的修正值被原值盖掉 —— 与 BR-03 是同一类信封缺陷。
		exKVs := make([]jsonwire.KV, 0, len(extras))
		for k, v := range extras {
			vb, err := json.Marshal(v)
			if err != nil {
				continue
			}
			exKVs = append(exKVs, jsonwire.KV{Key: k, Value: vb})
		}
		withExtras, eerr := jsonwire.Envelope(injected, exKVs)
		if eerr != nil {
			withExtras, eerr = jsonwire.ForceKeys(injected, exKVs)
		}
		if eerr != nil {
			fmt.Fprintf(os.Stderr, "[envelope] 丢弃无法注入附加字段的事件行 sid=%s err=%v\n", bs.id, eerr)
			return
		}
		injected = withExtras
	}

	// 运行态（会话列表状态点；重启后由下一次事件纠正）
	switch e.Type() {
	case events.AgentStartType:
		if as, ok := e.(*events.AgentStart); !ok || (as.ParentRunId == "" && as.Depth == 0) {
			bs.running.Store(true)
			bs.hubDispatchPending.Store(false) // 根 run 已启动：交给 running 表达忙
			// 任务板：dispatched → running（P3b-08 B3）。只在根 run 真正起来时推进，
			// 且只做 store 投影（emit 正持 dispatchMu，绝不能再拿别的会话锁）。
			if ok && as.ParentRunId == "" && as.Depth == 0 && bs.hubTaskRunning != nil {
				bs.hubTaskRunning(as.RunId)
			}
		}
	case events.AgentEndType:
		if ae, ok := e.(*events.AgentEnd); !ok || (ae.ParentRunId == "" && ae.Depth == 0) {
			bs.running.Store(false)
			bs.hubDispatchPending.Store(false)
		}
	}
	// Needs you：Hub 智能体/正在执行 hub_task 的会话，审批与提问落成 need（§6.10）。
	if bs.hubNeed != nil {
		bs.hubNeed(e)
	}
	// 写 stdout 与事件日志用同一行（事件自包含，含注入的 session_id/workspace/run_id/diff/todos）
	bs.out.writeRaw(injected)
	// 手机端扇出：复用同一行字节（非阻塞；订阅者慢只丢 chunk，见 mobile_hub.go）
	if bs.mobile != nil {
		bs.mobile.broadcast(bs.workspace, bs.id, injected)
	}
	// 流式增量只走 stdout（前端实时渲染），不落盘：可重建（llm_end 携带最终文本），
	// 实测占事件日志体积 78.5%。落盘只保留时间线（run_id/timestamp/工具起止/usage）。
	if !isStreamingChunkType(e.Type()) {
		bs.logEventLine(injected)
	}
	// 插件 Agent 通道（09 §6.6 / D9）：本会话若有插件 run 在投递，把**根 run** 的
	// 正文增量 / 用量 / 工具状态 / 终态派生到 surface_agent_event。
	// 必须在这里而不是另起 goroutine 读事件流：emit 已持 dispatchMu，插件事件与
	// stdout 事件行同序，也不会与 run goroutine 争 writer（delta 的 50ms 合并同样
	// 拿 dispatchMu 再写，见 surface_agent.go）。
	bs.observeSurfaceAgentEvent(e)
	// 语音/播报旁路（P1 text_speech）：只做 O(1) 非阻塞入队；text_only 时 bs.speech == nil。
	// 必须在 dispatchMu 内、stdout 之后（顺序与现有事件一致，不阻塞 emit）。
	bs.observeSpeech(e)
	// 实时语音旁路（P2）：仅 realtime_voice 活跃会话有 bs.voice；同样 O(1) 非阻塞入队。
	bs.observeVoice(e)
	// AgentEnd 快照归档推迟到这里：事件已落盘，ExtractMessages 能读到完整对话
	//（含本条 agent_end 的最终回复）。只对定时任务派生会话生效（cronLedger 非空）。
	if e.Type() == events.AgentEndType && bs.cronLedger != nil && bs.cronRun != "" {
		bs.finishCronRun(bs.cronEndStatus, bs.cronEndErr, bs.cronEndContent)
	}
	// Dream 巡检台账：每次工具结果都记下来（运行记录的 repos 字段 + 详情视图的时间线）。
	// 必须在下面的 AgentEnd 分支之前：收口时要立刻读台账，晚一步就少最后一次调用。
	if e.Type() == events.ToolRunEndType && bs.dreamTally != nil {
		if tr, ok := e.(*events.ToolResponse); ok && tr != nil {
			bs.dreamTally.observe(tr)
		}
	}
	// Dream 巡检收口：同一时机（事件已落盘），把运行记录补成"已完成"。
	// 钩子是**一次性**的：清掉再调，重入（重试/续跑再发 AgentEnd）不会写第二遍。
	if e.Type() == events.AgentEndType && bs.dreamSessionDone != nil {
		done := bs.dreamSessionDone
		bs.dreamSessionDone = nil
		done(bs.cronEndErr, bs.cronEndContent)
	}
	// Hub 任务结算：**根 run** 的 AgentEnd、且事件已落盘（transcript 完整）。
	// 项目会话（工作区目标）与 Hub 智能体会话（群内 agent 目标，P3b-05）共用
	// 同一结算入口：hubTaskIDs 为空时 finishHubTask 立即返回，不改既有路径。
	if e.Type() == events.AgentEndType && bs.hubFinishTask != nil && bs.runtime != nil {
		if ae, ok := e.(*events.AgentEnd); ok && ae.ParentRunId == "" && ae.Depth == 0 {
			bs.hubFinishTask(ae)
		}
	}
	// 结算已完成：先解除 busy，再触发下面的泵（泵看到的是真实空闲）。defer 只兜底
	// 提前 return 的路径，避免 latch 泄漏让队列永久卡住。
	if settling {
		bs.hubSettling.Store(false)
		settling = false
	}
	// 根 run 结束：挂起的审批/提问已失效（等待窗口随 run 结束），
	// 从 Needs you 里收掉，避免永久 pending（Hub DM 与项目会话都要收）。
	if e.Type() == events.AgentEndType && bs.hubExpireNeeds != nil {
		if ae, ok := e.(*events.AgentEnd); ok && ae.ParentRunId == "" {
			// 异步：emit 返回前要交还 run goroutine 记账（session_closed 的 consumed
			// 在 handler 返回后才 +1），同步扫 need 磁盘会把 shutdown 的快照拖到前面。
			go bs.hubExpireNeeds()
		}
	}
	// Hub 派发队列：项目会话的**根 run** 结束后推进一步（AgentEnd 已落盘、
	// bs.running 已置 false，闸门看到的是真实空闲状态）。
	// 注意顺序：上面的 hubSettling 必须已清除，否则泵会看到忙而漏掉这次派发，
	// 且没有补泵（P2-06 复审）。此泵是结算后的唯一推进点，不要把它提前。
	if e.Type() == events.AgentEndType && bs.hubPumpQueue != nil && bs.runtime != nil &&
		bs.runtime.kind == runtimeProject {
		if ae, ok := e.(*events.AgentEnd); ok && ae.ParentRunId == "" && ae.Depth == 0 {
			// 异步：emit 持有 dispatchMu，同步泵会在 Ask→persist 失败→emit
			// 的路径上重入同一把锁（P2-03 复审 N-1 自死锁）。与上面
			// hubExpireNeeds 同款，泵内部自己看队列长度。
			go bs.hubPumpQueue(bs.workspace, bs.id)
		}
	}
	// 群会话根 run 真正收尾（AgentEnd 已落盘、running 与群轮闩都已放开、hubSettling
	// 已清）：推进自动对话的串行泵与忙目标任务泵。放在 emit 末尾而不是
	// finishHubReply 的 defer —— 那个时点 running 还是 true，AgentDispatch 的闸门会把
	// 派发判成「忙」，队列永远不动（P3b-04 / D-agent-task-pump）。两个泵都异步
	// （emit 持有 dispatchMu），且内部自己看队列长度。
	if e.Type() == events.AgentEndType && bs.hubOnRunEnd != nil {
		if ae, ok := e.(*events.AgentEnd); ok && ae.ParentRunId == "" && ae.Depth == 0 {
			bs.hubOnRunEnd()
		}
	}
}

// cfgSnapshot 一次性读出 provider/model/effort/providerExplicit（run goroutine 用）。
func (bs *bridgeSession) cfgSnapshot() (provider, model, effort string, explicit bool) {
	bs.cfgMu.RLock()
	defer bs.cfgMu.RUnlock()
	return bs.provider, bs.model, bs.effort, bs.providerExplicit
}

// modelCfg 只读 provider/model/effort。
func (bs *bridgeSession) modelCfg() (provider, model, effort string) {
	bs.cfgMu.RLock()
	defer bs.cfgMu.RUnlock()
	return bs.provider, bs.model, bs.effort
}

// serviceTierOf 当前会话的服务档位（"" = 不发）。
func (bs *bridgeSession) serviceTierOf() string {
	bs.cfgMu.RLock()
	defer bs.cfgMu.RUnlock()
	return bs.serviceTier
}

// setServiceTier 改服务档位并同步到运行中的 loop（下一次 LLM 请求生效）。
func (bs *bridgeSession) setServiceTier(tier string) {
	bs.cfgMu.Lock()
	bs.serviceTier = tier
	bs.cfgMu.Unlock()
	if bs.loop != nil {
		bs.loop.SetServiceTier(tier)
	}
}

// editModelCfg 在写锁内修改 provider/model/effort（空串 = 不改）。
func (bs *bridgeSession) editModelCfg(provider, model, effort string) {
	bs.cfgMu.Lock()
	defer bs.cfgMu.Unlock()
	if provider != "" {
		bs.provider = provider
	}
	if model != "" {
		bs.model = model
	}
	if effort != "" {
		bs.effort = effort
	}
}

// setProviderExplicit 写 providerExplicit（与 modelCfg 同一把锁）。
func (bs *bridgeSession) setProviderExplicit(v bool) {
	bs.cfgMu.Lock()
	bs.providerExplicit = v
	bs.cfgMu.Unlock()
}

// approvalWindow 审批等待窗口（与提问窗口 events.MaxQuestionTimeout 同值：最长 30 分钟）。
// 单一事实来源：既用于 session.WithApprovalTimeout，也作为 timeout_ms 注入审批事件（UI 倒计时口径）。
const approvalWindow = 30 * time.Minute

// mcpInstructionsTimeout 装配期取 MCP server instructions 的等待预算（构建系统提示词时）。
// 取短值：它只影响"这一轮能不能拿到引导文本"，而 MCP 服务器可能在冷启动（首次 spawn），
// 不该为了它阻塞首字延迟；没赶上的服务器下次 loop 重建时补上。
const mcpInstructionsTimeout = 2 * time.Second

func (bs *bridgeSession) approvalExtras(e *events.ToolApprovalRequested) map[string]any {
	// timeout_ms：UI（审批面板）据此显示「剩余决策时间」倒计时，与后端等待窗口同源。
	extras := map[string]any{"timeout_ms": approvalWindow.Milliseconds()}
	if e.Name != "write_file" && e.Name != "edit_file" {
		return extras
	}
	var a struct {
		Path      string `json:"path"`
		Content   string `json:"content"`
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
	}
	if json.Unmarshal([]byte(e.Arguments), &a) != nil || a.Path == "" {
		return extras // 参数不可解析：不预演 diff，倒计时照旧
	}
	oldBytes, _ := os.ReadFile(filepath.Join(bs.workspace, a.Path))
	oldStr := string(oldBytes)
	newStr := a.Content
	if e.Name == "edit_file" {
		if a.OldString == "" {
			return extras
		}
		newStr = strings.Replace(oldStr, a.OldString, a.NewString, 1)
	}
	added, removed, unified, truncated := unifiedDiff(a.Path, oldStr, newStr)
	extras["diff"] = map[string]any{
		"path":      a.Path,
		"added":     added,
		"removed":   removed,
		"unified":   unified,
		"truncated": truncated,
	}
	return extras
}

const maxPreviewBytes = 1 << 20

// hubTaskIDsOf 从一批用户内容块里收集 hub_task id（§6.7.2）。
// 一个正常 batch 只应有一个；多个是闸门 bug，由结算侧按 batch_conflict 处理。
func hubTaskIDsOf(contents [][]core.Content) ([]agenthub.TaskID, int) {
	var ids []agenthub.TaskID
	bad := 0
	for _, blocks := range contents {
		for _, c := range blocks {
			if c.Type != core.ContentTypeHubTask {
				continue
			}
			h, err := agenthub.ParseTaskHeader(c.Content)
			if err != nil || h.TaskID == "" {
				bad++
				continue
			}
			ids = append(ids, h.TaskID)
		}
	}
	return ids, bad
}

// hubGroupWakesOf 从一批用户内容块里收集群唤醒 header（P3b-01a）。
// 正常一次唤醒只有一个；多个说明群忙闸门失效，由调用方告警并取最后一个。
func hubGroupWakesOf(contents [][]core.Content) ([]*agenthub.GroupWakeHeader, int) {
	var out []*agenthub.GroupWakeHeader
	bad := 0
	for _, blocks := range contents {
		for _, c := range blocks {
			if c.Type != core.ContentTypeHubGroupWake {
				continue
			}
			h, _, err := agenthub.ParseGroupWake(c.Content)
			if err != nil || h == nil {
				bad++
				continue
			}
			out = append(out, h)
		}
	}
	return out, bad
}

func (bs *bridgeSession) handler() events.EventHandler {
	return func(_ context.Context, e events.Event) { bs.emit(e) }
}

func (bs *bridgeSession) runLoop() {
	go func() {
		// 退出时清掉当前持有者（关停后不再接新轮次）。
		defer func() { bs.clearHubGroupBusy(bs.hubGroupOwner.Load()) }()
		for {
			select {
			case <-bs.ctx.Done():
				return
			case <-bs.wake:
			}
			err := bs.s.Run(bs.ctx, bs.handler())
			// 即使 Run 在 AgentStart 前失败（快照落盘/锁错误），也要清群闩；
			// 否则这个智能体在所有群里永久静音（P3b-01a 复审 B2）。
			// PendingCount>0 表示还有下一批没处理，不能把它的闩清掉。
			bs.clearHubGroupBusyAfterRun(bs.s.PendingCount())
			if err != nil {
				if errors.Is(err, session.ErrSessionClosed) || bs.ctx.Err() != nil {
					return
				}
				// 运行异常：SDK 已发 SessionRunError；继续等待新输入（可重试）
			}
		}
	}()
}

// clearHubGroupBusyAfterRun 是 Run 返回后的兜底：还有下一批输入（PendingCount>0）
// 时不能清闩，否则第二个快照会在同一轮里插队。
func (bs *bridgeSession) clearHubGroupBusyAfterRun(pending int) {
	if pending == 0 {
		bs.clearHubGroupBusy(bs.hubGroupOwner.Load())
	}
}

// clearHubGroupBusy 只清当前持有者：代号单调发号，旧 run 的兜底清理不会
// 误清新轮次（ABA 安全；P3b-01a 复审 N1）。
func (bs *bridgeSession) clearHubGroupBusy(seq uint64) {
	if bs == nil || seq == 0 {
		return
	}
	if bs.hubGroupOwner.CompareAndSwap(seq, 0) {
		bs.hubGroupBusy.Store(false)
	}
}

// setHubGroupWake 记住本轮绑定的群唤醒，并把 Depth/Turn 镜像到原子字段
// （P3b-04：group_say 要在工具 goroutine 里读下一跳深度）。只在 emit 的
// dispatchMu 内调用。
func (bs *bridgeSession) setHubGroupWake(h *agenthub.GroupWakeHeader) {
	if bs == nil {
		return
	}
	bs.hubGroupWake = h
	if h == nil {
		bs.hubWakeDepth.Store(0)
		bs.hubWakeTurn.Store(0)
		bs.setHubWakeConvID("")
		return
	}
	bs.hubWakeDepth.Store(int64(h.Depth))
	bs.hubWakeTurn.Store(int64(h.Turn))
	bs.setHubWakeConvID(h.ConversationID)
}

// setHubWakeConvID 写「当前 run 所属对话 id」镜像（P6-04）。
func (bs *bridgeSession) setHubWakeConvID(id string) {
	if bs == nil {
		return
	}
	bs.hubWakeConvMu.Lock()
	bs.hubWakeConvID = id
	bs.hubWakeConvMu.Unlock()
}

// hubWakeConversationID 读当前 run 所属对话 id（空 = 未知/人类首轮）。
func (bs *bridgeSession) hubWakeConversationID() string {
	if bs == nil {
		return ""
	}
	bs.hubWakeConvMu.Lock()
	defer bs.hubWakeConvMu.Unlock()
	return bs.hubWakeConvID
}

// hubTaskResultPushTTL 是「已回推、还没被 run 认领」标记的存活上限。正常情况下
// 回推入队后毫秒级就被下一轮 run 认领；留在表里说明那条 task_result 被**插话**
// 消费进了别的 run（Injected，没有自己的 AgentStart），不会再有 run 认领它。
const hubTaskResultPushTTL = 10 * time.Minute

// markHubTaskResultPush 登记「这条 task_result 即将回推进本会话」。必须在 Ask
// **之前**调用：Ask 一入队 run 就可能起来，晚了 AgentStart 就认领不到。
func (bs *bridgeSession) markHubTaskResultPush(id agenthub.TaskID) {
	if bs == nil || id == "" {
		return
	}
	bs.hubTaskResultMu.Lock()
	if bs.hubTaskResultPending == nil {
		bs.hubTaskResultPending = make(map[agenthub.TaskID]time.Time, 2)
	}
	now := time.Now()
	for pid, at := range bs.hubTaskResultPending {
		if now.Sub(at) > hubTaskResultPushTTL {
			delete(bs.hubTaskResultPending, pid)
		}
	}
	bs.hubTaskResultPending[id] = now
	bs.hubTaskResultMu.Unlock()
}

// unmarkHubTaskResultPush 撤回登记（Ask 失败：这条 task_result 从没进过会话）。
func (bs *bridgeSession) unmarkHubTaskResultPush(id agenthub.TaskID) {
	if bs == nil || id == "" {
		return
	}
	bs.hubTaskResultMu.Lock()
	delete(bs.hubTaskResultPending, id)
	bs.hubTaskResultMu.Unlock()
}

// claimHubTaskResultPush 根 AgentStart 认领回推标记：只有本轮起始正文**就是**
// 某条已登记的 task_result（固定前缀 + 同 id）时才认领，并把该 id 从待认领表里
// 摘掉（一次性：重试/并发的第二个 run 不会再认领同一条）。
//
// 为什么用 AgentStart.Content 严格匹配、而不是「wake == nil 就落账」：
// 群会话里还有别的无 wake run（普通 API 调用、群任务批次、被插话消费的结果），
// 它们的正文同样不该变成群气泡。起始正文是 task_result 的完整消息头（task id
// 唯一），配上「只有 pushHubTaskResult 登记过的 id 才可能命中」就是双重证据。
// 认领失败一律清空本轮标记（上一轮残留不得外溢到新 run）。
func (bs *bridgeSession) claimHubTaskResultPush(startContent string) bool {
	if bs == nil {
		return false
	}
	bs.hubTaskResultMu.Lock()
	defer bs.hubTaskResultMu.Unlock()
	bs.hubTaskResultTask = ""
	for id := range bs.hubTaskResultPending {
		if strings.HasPrefix(startContent, core.TaskResultMessagePrefix(string(id))) {
			delete(bs.hubTaskResultPending, id)
			bs.hubTaskResultTask = id
			return true
		}
	}
	return false
}

// takeHubTaskResultTask 取走并清空本轮回推标记（finishHubReply 消费）。
func (bs *bridgeSession) takeHubTaskResultTask() agenthub.TaskID {
	if bs == nil {
		return ""
	}
	bs.hubTaskResultMu.Lock()
	id := bs.hubTaskResultTask
	bs.hubTaskResultTask = ""
	bs.hubTaskResultMu.Unlock()
	return id
}

// hubTaskIDs 的跨 goroutine 访问器（P3b-05）：结算/绑定发生在 emit（dispatchMu
// 内），而 task_ack 工具在工具 goroutine 里读「我这一轮绑定的任务」，必须走同一把
// hubTaskMu。锁只包住 slice 赋值/拷贝，绝不在持锁时做 I/O。
func (bs *bridgeSession) bindHubTasks(ids []agenthub.TaskID) {
	if bs == nil {
		return
	}
	bs.hubTaskMu.Lock()
	bs.hubTaskIDs = ids
	bs.hubTaskMu.Unlock()
}

// takeHubTasks 取走并清空本批任务绑定（AgentEnd 结算入口）。
func (bs *bridgeSession) takeHubTasks() []agenthub.TaskID {
	if bs == nil {
		return nil
	}
	bs.hubTaskMu.Lock()
	ids := bs.hubTaskIDs
	bs.hubTaskIDs = nil
	bs.hubTaskMu.Unlock()
	return ids
}

// currentHubTaskID 本批绑定的第一个任务（无绑定返回空）。只读。
func (bs *bridgeSession) currentHubTaskID() agenthub.TaskID {
	if bs == nil {
		return ""
	}
	bs.hubTaskMu.Lock()
	defer bs.hubTaskMu.Unlock()
	if len(bs.hubTaskIDs) == 0 {
		return ""
	}
	return bs.hubTaskIDs[0]
}

func (bs *bridgeSession) hubTaskCount() int {
	if bs == nil {
		return 0
	}
	bs.hubTaskMu.Lock()
	defer bs.hubTaskMu.Unlock()
	return len(bs.hubTaskIDs)
}

// rememberHubRunName 记一次子 run 的展示名（事件里只有 RunId，Need 卡要显示名字）。
// 只记子 run：根 run 的名字不是「子智能体」，不能拿来冒充。
func (bs *bridgeSession) rememberHubRunName(runID, name string) {
	if bs == nil {
		return
	}
	runID = strings.TrimSpace(runID)
	name = strings.TrimSpace(name)
	if runID == "" || name == "" {
		return
	}
	bs.hubRunNameMu.Lock()
	defer bs.hubRunNameMu.Unlock()
	if bs.hubRunNames == nil {
		bs.hubRunNames = map[string]string{}
	}
	if len(bs.hubRunNames) >= 256 {
		bs.hubRunNames = map[string]string{}
	}
	bs.hubRunNames[runID] = name
}

// hubRunName 取子 run 的展示名；空 = 未知/主 run（前端据此不冒充子智能体）。
func (bs *bridgeSession) hubRunName(runID string) string {
	if bs == nil || runID == "" {
		return ""
	}
	bs.hubRunNameMu.Lock()
	defer bs.hubRunNameMu.Unlock()
	return bs.hubRunNames[runID]
}

// manager：进程内多 workspace 注册表（一个进程承载所有工作区的会话）
type manager struct {
	mu         sync.Mutex
	workspaces map[string]*workspaceRuntime // key = workspace 绝对路径
	// 语音/播报宿主（settings.json voice 段 + 进程级 TTS/AudioStore/信号量；懒创建）。
	// text_only 模式下只读配置、不建 store/provider/goroutine（P1 零开销）。
	speechMu sync.Mutex
	speech   *speechHost
	// 实时语音宿主（本地回环 WS + ticket + 会话表；仅 realtime_voice 首次 create 懒启动）。
	voiceMu sync.Mutex
	voice   *voiceHost
	// 全局语音智能体（桌宠）：不绑工作区的固定会话运行时（懒装配，见 voice_global.go）。
	globalVoiceRT *workspaceRuntime
	voiceGlobalMu sync.Mutex
	// 轻量语音指标（08 §7.3；内存计数，不落高频事件/日志）。
	voiceMetrics voiceMetricsState
	// sbxWarnMu/sbxWarned 「系统沙箱开着但没有可用后端」的**每工作区一次**告警簿
	// （Linux 缺 bubblewrap / macOS 缺 sandbox-exec）。不记的话每个会话都刷一条事件。
	sbxWarnMu sync.Mutex
	sbxWarned map[string]bool
	// sessionConfigStore 会话级模式/强度选择（见 session_mode.go）：switch_mode /
	// switch_effort 对**未物化**会话不再丢弃，而是记在这里作为物化初值；已物化会话
	// 也留一份，执行器淘汰重建后模式不会悄悄退回 auto。
	sessionConfigStore
	// hubRuntimes Agent Hub 智能体的运行时，key = agentID（方案 §6.1.1）。
	// 刻意不放进 workspaces：那些遍历是项目语义（workspace_list / reload / MCP 重放）。
	hubRuntimes map[string]*workspaceRuntime
	// pluginRuntimes 插件虚拟 Project 的运行时，key = pluginID（09-agent-bridge §4.1）。
	// 同上：不放进 workspaces —— 一个插件变成一个项目，左栏/清单/workspaces.json 全会跟着错。
	pluginRuntimes map[string]*workspaceRuntime
	// surfaceAgents 插件 Agent 通道的进程级状态（run 表 / per-surface 并发闸门 /
	// 每小时计数；懒开，见 surfaceAgentHub()）。与 pluginRuntimes 分开：那是装配，
	// 这是配额与事件投递，生命周期不同（run 结束不撤装配）。
	surfaceAgentMu sync.Mutex
	surfaceAgents  *surfaceAgentHub
	// surfaceWeb 插件服务的进程表（scope=global 的工具直连 web.tool_api 时用；懒开，
	// 见 surface_web_server.go）。与 pluginRuntimes 分开：那是会话装配，这是服务进程。
	surfaceWeb surfaceWebServers
	// hubFS Hub 领域存储（~/.go-code/hub，懒开；见 hubStore）。
	hubFS *agenthub.FileStore
	// hubQueue Hub 派发队列（账本 + 空闲闸门；懒开，见 hubQueueFor）。
	hubQueue *agenthub.Queue
	// hubFinishMu 串行化任务结算的「检查已通知 → Finish → 结果卡」。
	// **绝不**在这把锁内回推/唤醒其它会话（P3b-08 B1：emit 持 dispatchMu，
	// 同步回推会 A↔B 互等死锁）；回推统一走 hubNotify（见 hub_notify.go）。
	hubFinishMu sync.Mutex
	// hubNotify 任务终态回推的 per-task 通知簿（异步 + 串行，P3b-08 B1）。
	hubNotify hubNotifier
	// hubGroupSendMu 串行化群发送的「限流检查 → 消息 + 回执写入」。
	// bridge 的 agent 工具并发调用不会经过 dispatchMu（P3a-03 B-4）。
	hubGroupSendMu sync.Mutex
	// hubNeedMu 串行化 need 的「load → 决策 → save」，避免 resolve 与异步
	// expiry 的读改写竞态互相覆盖（P2-06 B3）。
	hubNeedMu sync.Mutex
	// mcpToolChangeMu/mcpToolChangeTimers MCP notifications/tools/list_changed 的
	// per-workspace debounce（见 mcp_watch.go 的 scheduleMCPRebuild）。
	mcpToolChangeMu     sync.Mutex
	mcpToolChangeTimers map[string]*time.Timer
	// hubRecovered 进程内只做一次崩溃恢复（在首次 hub_open 时）。
	// 只有恢复成功才置位；失败保持 false，下一次 hub_open 重试（P2-08 复审 B-2）。
	hubRecovered bool
	// hubRecovering 正在恢复（串行化并发 hub_open；失败后可再次进入）。
	hubRecovering bool
	// hubBg* 管理 Hub 的后台泵/过期 goroutine（P2.5-06）：
	// 统一 ctx + WaitGroup，shutdown 时有界等待，关闭后不再启动新任务。
	hubBgMu      sync.Mutex
	hubBgCtx     context.Context
	hubBgCancel  context.CancelFunc
	hubBgWG      *sync.WaitGroup // generation 私有：reset 时换新，旧 waiter 只等旧 WG
	hubBgDone    chan struct{}
	hubBgClosing bool
	// hubShutdown 进程/测试彻底关停：此后禁止重建 hub runtime/DM 会话/后台任务。
	// 与 hubBgClosing（单代后台闸门）分开，避免迟到结算把已关闭的 runtime 复活。
	hubShutdown atomic.Bool
	// hubArchive* 冷归档后台 ticker（P4-04b-2b）。interval 零值 = 5 分钟；
	// lastErr 按错误字符串去重 hub_alert，避免每个 tick 刷屏。
	hubArchiveMu       sync.Mutex
	hubArchiveRunning  bool
	hubArchiveLastErr  string
	hubArchiveInterval time.Duration
	// hubMsgDedup 派发幂等表：key = workspace\x00session\x00client_msg_id（进程内）。
	hubMsgDedup map[string]string
	// —— 对话控制器（P3b-04，见 hub_conversation.go） ——
	// hubConv 每群自动对话状态机（懒开）；hubConvLimits 供测试注入限额（生产 nil）。
	hubConv       *agenthub.ConversationController
	hubConvLimits *agenthub.ConversationLimits
	// hubConvMu 保护下面四张表：换代（人类消息作废旧冷却定时器）、定时器、终态通知去重、终态事件去重。
	hubConvMu    sync.Mutex
	hubConvGen   map[agenthub.GroupID]uint64
	hubConvTimer map[agenthub.GroupID]*time.Timer
	// hubConvDispatch 按群串行化自动对话的「取 wake → 投递 → 记账」与停止/人类插话（B2）。
	hubConvDispatch hubConvDispatchGate
	hubConvNotified map[agenthub.GroupID]string
	hubConvEmitted  map[agenthub.GroupID]string
	// hubRunTimerMu/hubRunTimers 是「每 (group, agent) 一个在跑 run 的超时定时器」
	//（P6-08）：run 收尾/按 agent 停止时撤掉，到点则中断这一轮并继续队列。
	hubRunTimerMu sync.Mutex
	hubRunTimers  map[string]*hubRunTimer
	// hubRestoreOnce 保证对话状态重启恢复只跑一次（P6-09）。
	hubRestoreOnce sync.Once
	// hubProvSem 是进程级 provider 并发信号量（P6-03，懒建一次）；所有 hub loop 共享。
	hubProvSem     *agents.ProviderSemaphore
	hubProvSemOnce sync.Once
	// hubUnpricedWarned 每个智能体只告警一次「用量无价，预算无法计入」（P2.5-04）。
	hubUnpricedWarned map[agenthub.AgentID]bool
	// hubSessionLocks 每个智能体一把装配锁（见 lockHubAgent）。
	hubSessionLocks map[string]*sync.Mutex
	// platform Open Artifact 平台接线（P0-08，见 platform_wire.go）。
	platform    *platformWire
	provCfg     *providerConfig  // 全局 provider 配置（热切换；set_provider 更新）
	memPrefs    *memoryPrefStore // Project Memory 用户开关（设置面板；下一个会话生效）
	out         *out
	metrics     *FileMetricsStore // 全局指标（跨 workspace，~/.go-code/metrics.jsonl）
	seq         atomic.Int64      // 会话 id 序号。atomic：cronTick 与 dreamTick 两个 goroutine 都会调 genID
	embed       embedBridge       // M2：嵌入式浏览器 CDP 转发器（跨工作区共享单个内嵌视图）
	cron        *cron.Store       // 全局定时任务库（跨会话；~/.go-code/cron.json + 运行账本）
	cronCtx     context.Context
	cronCancel  context.CancelFunc
	oauthWaiter oauthPromptWaiter // OAuth 登录 manual 输入等待表（oauth_prompt_answer 命令回填）
	// imPlugin IM 集成插件 —— **连接面进程级共享 + 归属面（agent/group/workspace）隔离**。
	//
	// 两层要分清（BR-21 修法，与 hookTrust 同一口径）：
	//   - 连接面（Enable/Disable/Runtime）：进程级一份。IM 是「一个账号一条连接」，按
	//     工作区/归属各造一份会变成同一账号多条长连接（同一条消息被多个实例收到 →
	//     重复回复、重复派发），而 ~/.go-code/im-config.json 也只有一份。所以每个工作区
	//     的 registry **共享同一个实例**（buildPlugins(m.imPlugin)）。
	//   - 归属面（OwnerEnabled/SetOwnerEnabled/OwnerView/RoutesForOwner）：启用状态与
	//     路由按 owner 分。A 群关闭只停 A 群的投递，B 智能体照常收发；plugin_list /
	//     im_status / im_routes 读的是**当前 owner 的视图**（plugins.go annotateIMOwner），
	//     不是进程总开关。归属由路由投递目标派生（im/config.go RouteConfig.EffectiveOwner，
	//     群 > 智能体 > 工作区），不另存一份真相。
	//
	// 生命周期：工作区级 Close 被 implugin.Plugin.ClosePreserve 挡掉（否则删掉别的项目 /
	// 改一次浏览器配置就会掐断正在用的 IM 连接），进程退出走 closeIMPlugin。
	imPlugin *implugin.Plugin
	// imBridge IM 事件桥（插件 Enable 后装配：事件流→IM 推送；IM 消息→会话驱动）。
	// 用 atomic.Pointer：装配在 Enable/命令路径写，Gateway 回调与 cron 触发在别的
	// goroutine 读 —— 裸指针是 data race（-race UB）。读一律走 imBridgeRef()。
	imBridge atomic.Pointer[imBridge]
	// lastModel 最近一次 switch_model 的模型（IM 发起会话的默认模型来源；
	// 与前端 globalPrefs「最近一次选择」语义一致——IM 会话应复用桌面端当前选择）。
	lastModel string
	// hub Session Mesh Hub（本机会话注册表 + 远程多节点寻址；settings mesh 段开启后注册工具）。
	hub *session.Hub
	// meshGW Session Mesh 远程网关（remote_enabled 时启动；nil = 未开启）。启停见 applyMeshSettings。
	meshGW *meshremote.Gateway
	// meshWired Hub 宿主侧回调是否已接线（唤醒/标题；进程内一次）。
	meshWired bool

	// mobile 手机端接入（HTTP 命令代理 + WS 事件流；nil = 未启动）。
	// 见 mobile_server.go / docs/mobile-remote/TECH_PLAN.md。
	mobile *mobileServer
	// pty 右栏终端（PTY 控制面 + /pty WS 数据面；懒初始化，见 pty.go）。
	// ptyMu 只保护指针本身；会话/ticket 表由 ptyManager.mu 保护。
	ptyMu sync.Mutex
	pty   *ptyManager
	// respTap 命令响应拦截：手机端 HTTP 请求等同一个 id 的响应。
	// 返回 true = 已被消费，不再写 stdout（桌面端看不到这条响应，符合预期）。
	respTap func(map[string]any) bool
	// dispatchMu 命令分发串行化。stdin 循环本来是单线程的；手机 HTTP 进来后
	// 有了第二个来源，而 manager.dispatch 不是并发安全的（读改写共享 map）。
	dispatchMu sync.Mutex
	// wsReg 工作区清单（~/.go-code/workspaces.json）——桌面与手机共用的真相源。
	wsReg *workspaceRegistry
	// wsPick 「让电脑选目录」的待回填请求（5 分钟 TTL；见 mobile_workspace_pick.go）。
	wsPick *workspacePickTable
	// lastMeshCfg 最近一次成功启动网关用的 remote 配置（meshCfgEquals 对比用）。
	lastMeshCfg meshremote.Settings
	// titleGenMu 保护 titleInFlight（AI 标题生成去重：同一会话只允许一个在途任务）。
	titleGenMu    sync.Mutex
	titleInFlight map[string]bool // sid → 生成中（防并发首次输入重复触发）
	// browserEngine 浏览器引擎开关（mcp|ego；settings.json 顶层 browser_engine，
	// 独立 browserEngineMu 保护——见 browser_engine.go）。启动/热读刷新。
	browserEngine BrowserEngine
	// pyRT 受管 Python 运行时（refextract 的解释器来源；懒创建——New 只解析配置
	// 不做 I/O，建 venv 是首次调用时 Ensure 的职责）。全局单例：运行时根在 home
	// （~/.go-code/runtime/python），与工作区无关；Ensure 自身按 Root 串行 + flock 去重。
	pyRT *goruntime.Runtime
	// hookTrust hooks 信任库 —— **实例 = 进程级一份**（一个文件、即刻生效），
	// **条目 = 按归属（owner）隔离**：workspace:<path> / agent:<id> / group:<id>。
	//
	// 两层要分清（这正是审计 BR-21 的修法）：
	//   - 共享实例：信任判定发生在每次派发时（Runner.Dispatch → TrustStore.Check），
	//     面板的 hooks_trust 写的必须是同一个实例，否则新确认要重建会话才生效（契约
	//     §5.5 要求即刻生效）；多份副本还会互相覆盖 ~/.go-code/hooks-state.json。
	//   - 隔离归属：每条确认记在「哪个 owner 点过」名下。A 智能体/群的确认不得让
	//     B 免确认；同一 agent 的 DM 与群聊也不共享（产品决策：选最安全的不共享）。
	//     项目会话按 workspace 归属；Hub DM 按 agent；Hub 群聊按 group。
	// 迁移：旧版全局条目落在 legacy 名下，只对 workspace 维兼容生效（见 hooks/trust.go）。
	// 归属派生：bridge/owner_wire.go 的 ownerFromPayload / ownerOfSession（唯一入口）。
	// orphanSweeper 逃逸者兜底清扫器（2026-11-18 资源有界化第 5 步）：扫出
	// 「父进程已死 + 带我们执行标记」的孤儿并收掉（组杀够不着的那一类）。
	// 零值可用 —— nil = 没起兜底清扫。
	orphanSweeper *sandbox.OrphanSweeper
	// hookTrust 进程内共享的 hooks 信任库（~/.go-code/hooks-state.json；懒读一次，
	// 见 hookTrustStore）。**必须共享同一实例**：信任判定发生在每次派发时，面板的
	// hooks_trust 写的就是它 —— 否则新信任要重建会话才生效（契约 §5.5 要求即刻生效）。
	hookTrustMu sync.Mutex
	hookTrust   *hooks.TrustStore
	// fileEd 内嵌编辑器的打开集合 + 目录监听（进程级单例；懒建，见 file_edit.go）。
	// fileEdMu 只保护这一个指针 —— 不用 m.mu（watcher 的 emit 路径也会碰 m.mu）。
	fileEdMu sync.Mutex
	fileEd   *fileEditor
	// ui 渲染层最近一次自述的快照（PR-12，见 ui_state.go）。
	// 零值可用（内嵌结构体，自带 mutex）：不进事件流、不落盘，只服务 ui_inspect。
	ui uiState
	// surfaces ~/.go-code/surfaces/ 持久层（PR-13，见 surfaces.go）。
	// 零值可用（root 为空时按 appDataDir() 解析）：同上一条纪律 —— manager 由多处
	// 字面量构造，要求显式初始化必然会漏一处，而那处会装到别的目录去。
	surfaces surfaceStore
	// surfaceWatch CreateMode dev 插件的热加载监听（fsnotify，见 surface_watch.go）。
	// 懒启动（serve 里 startSurfaceWatch）；安装/卸载成功后 Sync 一次以对齐监听集合。
	surfaceWatch *surfaceWatcher
	// surfaceToolsForced 仅测试注入：非 nil 时覆盖 settings.features.surfaceTools
	//（生产恒 nil）。做成字段而不是全局变量，是为了让并发跑的用例互不污染。
	surfaceToolsForced *bool
	// Dream 调度（记忆生命周期巡检，见 dream_scheduler.go）：ctx/cancel 与 cron 同形态。
	// dreamMu/dreamBusy 把「ticker 到点」与「设置页立即运行」串行化 —— 两轮同时跑，
	// 就是两份互不相见的证据，归档决策会互相打脸。
	dreamCtx    context.Context
	dreamCancel context.CancelFunc
	dreamMu     sync.Mutex
	dreamBusy   bool
	// dreamSince 本轮起跑时刻 / dreamRunSID 本轮会话 id：看门狗据这两个值判断
	// "是不是卡住了"与"卡住的是哪一轮"（见 dream_scheduler.go 的 dreamWatchdog）。
	dreamSince  time.Time
	dreamRunSID string
}

// workspaceRuntime：单个工作区的会话集合 + 持久化目录 + 技能注册表 + 自定义 subagent 注册表 + MCP 管理器（按工作区隔离）
// runtimeKind 运行时类型（workspaceRuntime.kind，零值 = 项目工作区）。
//
// Hub 智能体的虚拟工作区与项目工作区走同一套 createIn 装配，但只吃全局层：
// 智能体不属于任何仓库，项目级技能/MCP/插件只在「任务派发到该项目、由该项目自己跑」
// 时才有意义（方案 §6.1.1）。两者分开登记（manager.workspaces vs hubRuntimes），
// 免得 workspace_list / reload / MCP 重放这些遍历 m.workspaces 的路径看到智能体。
type runtimeKind int

const (
	runtimeProject  runtimeKind = iota // 现有工作区：项目上下文 + 工具面
	runtimeHubAgent                    // Agent Hub 智能体：全局层 + 工具面，无项目上下文
	runtimePlugin                      // 插件虚拟 Project：全局层 + denylist，home 在 plugin-sessions/（09 §4）
	runtimeArtifact                    // 产物会话（P0-08）：全局层 + 产物根，不读项目 hooks
	runtimeGlobal                      // 全局实时语音智能体：全局层 + 自有 home，不绑工作区
)

type workspaceRuntime struct {
	kind            runtimeKind // 零值 = runtimeProject（既有构造点不必改）
	agentID         string      // kind=runtimeHubAgent 时非空
	pluginID        string      // kind=runtimePlugin 时非空（surface id，也是 plugin-sessions/<id> 的一段）
	path            string
	storeDir        string
	eventsDir       string
	skills          *skills.Registry             // 分层技能注册表（全局 .agents/.go-code + 工作区 .agents/.go-code，工作区优先）
	subagents       *subagent.DefinitionRegistry // 自定义 subagent 定义注册表（全局 ~/.go-code/agents + 工作区 agents，工作区优先）
	mcp             *mcp.Manager                 // MCP 服务器管理器（每工作区共享连接；配置分层：用户 settings.json + 项目 .mcp.json/.go-code/settings.json）
	mcpCfg          *mcp.Loader                  // 分层加载器（每层 last-good：坏文件沿用上次有效，见 mcp/loader.go）
	mcpLayers       []mcp.LayerState             // 最近一次分层加载状态（mcp_list 展示：stale/err/skipped）
	mcpApplied      map[string]mcp.ServerConfig  // 已应用的合并配置（watcher 变化检测：相同则零副作用）
	mcpWatch        *mcpWatcher                  // 配置文件监听（fsnotify；delete_workspace/shutdown 停止）
	mcpHealthCancel context.CancelFunc           // MCP 低频探活（Ping + 断线重连；见 mcp_health.go）
	mcpHealthDone   chan struct{}                // 探活 goroutine 退出信号（stop 等它）
	plugins         *plugin.Registry             // 插件注册表（每工作区：Browser Use 私有连接隔离；组件目录全局共享）
	// pluginsAuto 本次进程内是否已做过「自动恢复启用」判定（每工作区一次，避免每次会话创建重复尝试）。
	pluginsAuto bool
	mu          sync.Mutex
	sessions    map[string]*bridgeSession
}

// ── 手机端流式快照 ──────────────────────────────────────────────
// 语义与手机端 state.live 完全对齐：chunk 累加、llm_end 用最终文本覆盖、
// agent_start 重置、agent_end 清空。快照是「重连自愈」的唯一数据来源。

func (bs *bridgeSession) resetLive() {
	bs.liveMu.Lock()
	bs.liveText.Reset()
	bs.liveThink.Reset()
	bs.liveMu.Unlock()
}

func (bs *bridgeSession) appendLiveText(s string) {
	if s == "" {
		return
	}
	bs.liveMu.Lock()
	bs.liveText.WriteString(s)
	bs.liveMu.Unlock()
}

func (bs *bridgeSession) appendLiveThink(s string) {
	if s == "" {
		return
	}
	bs.liveMu.Lock()
	bs.liveThink.WriteString(s)
	bs.liveMu.Unlock()
}

func (bs *bridgeSession) setLiveText(s string) {
	bs.liveMu.Lock()
	bs.liveText.Reset()
	bs.liveText.WriteString(s)
	bs.liveMu.Unlock()
}

func (bs *bridgeSession) liveSnapshot() (text, think string) {
	bs.liveMu.Lock()
	defer bs.liveMu.Unlock()
	return bs.liveText.String(), bs.liveThink.String()
}

func (m *manager) get(wsPath, id string) *bridgeSession {
	if strings.TrimSpace(wsPath) == "" || strings.TrimSpace(id) == "" {
		return nil
	}
	// 全局语音智能体：固定 home 不是工作区，直接命中已装配的全局语音会话。
	if isVoiceAgentHomePath(wsPath) {
		if id == voiceGlobalSessionID {
			return m.globalVoiceSessionIfExists()
		}
		return nil
	}
	// Hub 智能体的 home 不是工作区：直接走 m.runtime(wsPath) 会**造出**一个项目 kind 的
	// runtime（读项目层、并混进 m.workspaces）。按 home 命中已有 hub runtime 时先查它，
	// 让 interrupt/compact/blocks_page//clear 这些按 workspace+session_id 寻址的命令
	// 对 DM 会话同样成立。
	if ws := m.hubRuntimeByPath(wsPath); ws != nil {
		ws.mu.Lock()
		defer ws.mu.Unlock()
		return ws.sessions[id]
	}
	if isHubHomePath(wsPath) {
		// 未装配过 hub runtime：hub home 不是工作区，落到 m.runtime(wsPath) 会**造出**
		// 一个项目 kind 的 runtime（读项目层、混进 m.workspaces）。blocks_page/compact
		// 这类按 workspace+session_id 寻址的命令会因此留下幻影 runtime，直接判「没有会话」。
		return nil
	}
	// 产物会话（runtimeArtifact）同理：产物根不是工作区，m.runtime(wsPath) 会为它造
	// 一个项目 runtime（沙箱 release gate 就会走到这里）。先查平台运行态。
	if bs := m.platformSession(wsPath, id); bs != nil {
		return bs
	}
	ws := m.runtime(wsPath)
	if ws == nil {
		// 插件虚拟 home 未装配（09 §4.4 第 1 条）：m.runtime 返回 nil 而不是造项目
		// runtime。按 workspace+session_id 寻址的命令一律判「没有会话」，由 dispatch
		// 的插件入口决定要不要先装配（绝不在只读寻址里顺手创建）。
		return nil
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return ws.sessions[id]
}

// interruptAllIn 中断指定工作区全部会话（Session.Interrupt 幂等：无运行中 run 时无事发生）。
// 返回「当前确有运行中 run」的会话数（无运行 = 0，前端据此判断是否为纯兜底命中）。
// 用途：interrupt 命令路由失配（session_id/workspace 对不上）时的兜底，杜绝静默 no-op。
func (m *manager) interruptAllIn(wsPath string) int {
	if isHubHomePath(wsPath) {
		// 智能体 home 不是工作区：这里 m.runtime(wsPath) 会造出项目 kind 的 runtime
		// （读项目层、混进 m.workspaces）。hub 会话按 m.get 的 hubRuntimeByPath 寻址，
		// 走到这个兜底分支说明本来就没有会话，直接 no-op。
		return 0
	}
	ws := m.runtime(wsPath)
	if ws == nil {
		return 0 // 插件 home 未装配：没有内存会话可中断（见 m.get 同款判空）
	}
	ws.mu.Lock()
	sessions := make([]*bridgeSession, 0, len(ws.sessions))
	for _, bs := range ws.sessions {
		if bs.derived() {
			continue // 派生会话（cron / Dream）不受用户「中断全部」影响
		}
		sessions = append(sessions, bs)
	}
	ws.mu.Unlock()
	n := 0
	for _, bs := range sessions {
		if bs.s.IsRunning() {
			bs.s.Interrupt()
			n++
		}
	}
	return n
}

// workspaceList 当前全部已创建 workspace 运行态（快照切片；引擎级命令遍历用）。
func (m *manager) workspaceList() []*workspaceRuntime {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*workspaceRuntime, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		out = append(out, ws)
	}
	return out
}

// pythonRuntime 取受管 Python 运行时单例（refextract 的解释器来源）。
//
// 为什么放 manager 而不是每次 newSessionEngine 现造：运行时根在 home（与工作区无关）、
// Ensure 自身幂等（进程内按 Root 串行 + 跨进程 flock），但**每次会话重建都 new 一个
// Runtime 会让「同一进程内共享 lock 表」的意图落空**，也没必要——Runtime 只含配置，无状态。
//
// 放 manager 而非 workspaceRuntime：运行时不按工作区隔离（~/.go-code/runtime/python 是
// home 级单例，所有工作区共用一份 venv，与 skills/subagents 的按工作区分层不同）。
//
// 注入方式：manager 字段（懒创建），经 buildLoop → newSessionEngine 的装配链传入。
// 不新加 newSessionEngine 参数的原因是它已有 18 个参数、10 处调用点（含 6 个测试文件），
// 加参会让每个调用点都要造一个假运行时；改由 m.buildLoop（唯一的会话装配入口）就地取。
func (m *manager) pythonRuntime() *goruntime.Runtime {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pyRT == nil {
		m.pyRT = goruntime.New(goruntime.Config{}) // 零值 = 生产默认（Root/超时/解释器探测）
	}
	return m.pyRT
}

// needsExecSandbox 本会话是否需要执行通道的沙箱后端：有 bash（code）或装配了受管
// Python 运行时（work 的 codemode / refextract 仍可能走执行通道）即需要。
// 但运行时仍是执行能力的装配信号；沙箱宁可多建，不能在该拦的地方落到 NoSandbox。
func needsExecSandbox(profile personaProfile, pyRT *goruntime.Runtime) bool {
	return profile.withBash || pyRT != nil
}

// execSandbox 构造本会话执行通道的沙箱后端（bash / codemode 等共用；nil = 降级 NoSandbox）。
//
// 形态：settings 沙箱模式 = seatbelt（历史值，语义 = 开启系统沙箱）且本平台有后端
// → 平台沙箱（macOS Seatbelt / Linux bubblewrap）+ WithRelease 放行门 + 运行期后端切换；
// 构造失败（缺 sandbox-exec/bwrap、策略探测失败）→ 降级 NoSandbox + sandbox_status 事件
// （命令不中断）。放行分派（2026-08-28）：沙箱拦截的确认决策统一走工具层审批通道
// （sandboxReleaseGate → ToolApprovalRequested + approve），沙箱层不弹独立框。
//
// 运行期切换（每次 Run 重选）：full-access/all-pass 会话直通 —— 不进沙箱、无拦截、无标注；
// 其余模式（auto/accept-edits/manual/normal）走系统沙箱，拦截经放行门 → 工具层审批通道。
func (m *manager) execSandbox(workspace, sid string, profile personaProfile, gate sandbox.ReleaseGate, pyRT *goruntime.Runtime) sandbox.Sandbox {
	if !needsExecSandbox(profile, pyRT) {
		return nil
	}
	// TEMP-STARTUP A7：loadSandboxSettings
	sbStart := time.Now()
	ss := loadSandboxSettings()
	startupLog("A7.loadSandboxSettings", sbStart)
	if ss.Mode != "seatbelt" {
		return nil
	}
	if !sandbox.Available() {
		m.warnSandboxUnavailable(workspace)
		return nil
	}
	var opts []sandbox.Option
	if len(ss.SensitivePaths) > 0 {
		opts = append(opts, sandbox.WithSensitivePaths(ss.SensitivePaths))
	}
	// 用户级包安装放行（pip/npm/go/cargo）：home 可写；敏感路径仍 deny 读写兜底
	if ss.WriteHome == nil || *ss.WriteHome {
		opts = append(opts, sandbox.WithHomeWrite())
	}
	// 产物会话（runtimeArtifact）：把该产物根重开为可写子树。平台产物是普通文件夹，
	// 不在工作区里，沙箱默认看不见 —— 不重开这一棵，产物会话里的 bash 写不进自己的根。
	if root := m.platformArtifactRoot(workspace); root != "" {
		opts = append(opts, sandbox.WithOpenSubpaths(root))
	}
	// TEMP-STARTUP A7：新建平台沙箱（含 true 子进程探测：/usr/bin/true / bwrap true）
	seatStart := time.Now()
	sb, err := sandbox.New(workspace, opts...)
	if err != nil {
		startupLog("A7.sandbox.New(失败)", seatStart)
		m.out.writeLine(map[string]any{"event_type": "sandbox_status", "status": "degraded", "backend": sandbox.BackendName(), "error": err.Error(), "workspace": workspace})
		return nil
	}
	startupLog("A7.sandbox.New", seatStart)
	strict := sandbox.WithRelease(sb, gate)
	return sandbox.WithBackendSelector(func() sandbox.Sandbox {
		if bs := m.get(workspace, sid); bs != nil && bs.mode != nil {
			switch modeName(bs.mode) {
			case "full-access", "all-pass":
				return sandbox.NoSandbox{}
			}
		}
		return strict
	})
}

// warnSandboxUnavailable 用户开着「系统沙箱」但本平台没有可用后端：落一条
// sandbox_status 事件（每工作区一次）。**不静默降级** —— 安全能力看起来在工作、
// 实际没有，是最难排查的一类问题（典型：Linux 没装 bubblewrap）。
func (m *manager) warnSandboxUnavailable(workspace string) {
	m.sbxWarnMu.Lock()
	if m.sbxWarned == nil {
		m.sbxWarned = map[string]bool{}
	}
	if m.sbxWarned[workspace] {
		m.sbxWarnMu.Unlock()
		return
	}
	m.sbxWarned[workspace] = true
	m.sbxWarnMu.Unlock()
	m.out.writeLine(map[string]any{
		"event_type": "sandbox_status", "status": "unavailable",
		"backend": sandbox.BackendName(), "workspace": workspace,
		"error": sandbox.UnavailableReason(),
	})
}

// readOnlyConvertSandbox 「命令级只读转换」共用的沙箱后端（@引用与 PDF 文本抽取）。
// scope 只用于 sandbox_status 事件标注，便于区分是哪条通路降级的。
//
// 为什么两者共用一条边界：它们的性质完全相同 —— 进程是我们自己的固定脚本（无模型/
// 用户输入）、输入是用户明确的单个文件、需要读工作区外的位置（预览/引用的文件常在
// ~/Desktop、~/Downloads）。会话级执行通道（execSandbox）那条边界不适用：它随权限
// 模式切换、带放行门，而这两条通路与模式无关（不体现在对话里、用户点一下就要看到结果）。
func (m *manager) readOnlyConvertSandbox(workspace, scope string) sandbox.Sandbox {
	ss := loadSandboxSettings()
	if ss.Mode != "seatbelt" {
		return nil
	}
	if !sandbox.Available() {
		m.warnSandboxUnavailable(workspace)
		return nil
	}
	var opts []sandbox.Option
	if len(ss.SensitivePaths) > 0 {
		opts = append(opts, sandbox.WithSensitivePaths(ss.SensitivePaths))
	}
	// 故意不继承 WithHomeWrite（execSandbox 为 pip/npm 而开 home 可写）：这两条通路只读
	// 输入文件 + 写自己的临时目录，没有「写 home」的需要。不开这一项，即使脚本出事也
	// 改不了 home 下任何东西 —— 比会话执行通道更紧的边界，这才配得上「只读转换」。
	sb, err := sandbox.New(workspace, opts...)
	if err != nil {
		m.out.writeLine(map[string]any{"event_type": "sandbox_status", "status": "degraded", "backend": sandbox.BackendName(), "error": err.Error(), "workspace": workspace, "scope": scope})
		return nil
	}
	return sb
}

// runtime 取（或懒创建）workspace 运行态：storeDir 与会话均按工作区隔离
// restoreWindowBlocks 是冷恢复默认解码的尾部块数。
//
// 500 块 ≈ 3.5MB，解码 ~5ms；其余留在 sidecar 按页取（ReadBlockPage）。
// 不能更小：首屏一次要渲染的块（含正在跑的工具输出）基本都在这个范围内。
const restoreWindowBlocks = 500

func (m *manager) runtime(path string) *workspaceRuntime {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if ws, ok := m.workspaces[path]; ok {
		return ws
	}
	// 插件虚拟 Project 的守卫（09 §4.4 第 1 条）：插件 home **不是**项目工作区。
	// 命中插件表 → 返回该运行时；未命中 → 返回 nil，绝不往下走项目装配
	//（那会读 {home}/.go-code 的项目层配置、并把虚拟路径塞进 m.workspaces，
	//  于是 workspace_list / 配置监听 / MCP 重放全都把一个插件当成一个项目）。
	// 调用方必须判空 —— 装配入口是 pluginRuntime()，不是这里。
	if isPluginHomePath(path) {
		id := pluginIDFromHomePath(path)
		if id == "" {
			return nil
		}
		return m.pluginRuntimes[id]
	}
	// 全局语音智能体 home：不是项目工作区（不读项目层、不进 workspaces）。
	// 命中已装配的全局语音运行时返回它，未装配返回 nil。
	if isVoiceAgentHomePath(path) {
		return m.globalVoiceRT
	}
	// 产物根（P1.5）：产物会话的运行时不在 m.workspaces 里，但它自己的根就是它的工作区。
	// 不在这里命中，按 workspace 走的命令会为产物根造一个**新的项目运行时**（历史为空）。
	if w := m.platformWire(); w != nil {
		w.mu.Lock()
		ws := w.runtimeByRoot[path]
		w.mu.Unlock()
		if ws != nil {
			return ws
		}
	}
	// 随包技能同步（2026-09 起）：内置技能集合目录下的每个技能子目录 → ~/.agents/skills/<name>
	//（按 frontmatter version 决定是否覆盖用户副本）。集合：视觉/UI（GO_CODE_VISUAL_SKILLS_DIR）、
	// CreateMode（GO_CODE_CREATE_MODE_SKILLS_DIR）。
	// ⚠ 位置必须在下方的 buildSkillsRegistry **之前**：注册表只扫一次目录，若先建表
	// 再同步，首次启动技能已落盘却不在清单里（E2E 实测：registry skills = []），
	// 用户得手动 /reload_skills 才能 load_skill。失败不阻断启动。
	skillsSyncStart := time.Now()
	if err := ensureVisualSkillsSynced(); err != nil {
		fmt.Fprintf(os.Stderr, "⚠ 视觉技能同步失败: %v\n", err)
	}
	if err := ensureCreateModeSkillsSynced(); err != nil {
		fmt.Fprintf(os.Stderr, "⚠ CreateMode 技能同步失败: %v\n", err)
	}
	// 已退役的内置技能（docx/xlsx/pptx/pdf/screenshot-to-ui）：老用户的
	// ~/.agents/skills 里还留着副本，不清掉技能面板会继续列出一堆已经没人维护的技能。
	if err := retireBundledSkills(retiredBundledSkills); err != nil {
		fmt.Fprintf(os.Stderr, "⚠ 退役技能清理失败: %v\n", err)
	}
	startupLog("A5.bundledSkillsSynced", skillsSyncStart)
	// ego-browser skill 随包分发同步（2026-09）：内置 skill（Resources/ego-browser-skill）
	// → ~/.agents/skills/ego-browser（不存在才复制）。保证未装 ego lite 的机器上
	// 打包版也能在技能面板看到 ego-browser（对齐 browser/computer 的 vendor 同步）。
	// ⚠ 与上方内置技能同步同理，必须在下方的 buildSkillsRegistry **之前**：注册表只扫
	// 一次目录，晚于建表则首次启动技能已落盘却不在清单里（E2E 实测：registry skills = []），
	// 而未装 ego lite 的机器正是唯一要走这条分发的场景。
	egoSyncStart := time.Now()
	if err := ensureEgoSkillSynced(); err != nil {
		fmt.Fprintf(os.Stderr, "⚠ ego-browser skill 同步失败: %v\n", err)
	}
	startupLog("A5.egoSkillSynced", egoSyncStart)
	// TEMP-STARTUP A5：runtime 懒初始化分段打点
	skillsStart := time.Now()
	skillsReg := buildSkillsRegistry(path)
	startupLog("A5.buildSkillsRegistry", skillsStart)
	subagentsStart := time.Now()
	subagentsReg := buildSubagentRegistry(path)
	startupLog("A5.buildSubagentRegistry", subagentsStart)
	mcpStart := time.Now()
	// MCP 配置分层（低 → 高）：用户 ~/.go-code/settings.json < 项目 {ws}/.mcp.json
	// < 项目 {ws}/.go-code/settings.json —— 详见 mcpConfigLayers。
	// Loader（有状态）：坏 JSON / 半写 / 读失败沿用上次有效内容（mcp/loader.go），恢复后切回。
	mcpLoader := &mcp.Loader{}
	mcpRes := mcpLoader.Load(mcpConfigLayers(path)...)
	mcpm := mcp.NewManagerWithSource(mcpRes.Config, mcpRes.Source)
	// 暴露档位默认值 = **按设置条件化**（Wave 3 §7.11 收尾）：
	//   codemode 激活（searchTools 是 deferred 的激活通道）→ deferred：MCP 工具不占
	//     模型工具表，改成脚本里 searchTools() 按需现查（这才是不撑爆描述的原因）；
	//   codemode 关闭 → direct：保持既有产品口径（模型直接看到 MCP 工具）。
	// 为什么不能无条件 deferred：通道不在时 deferred = MCP 工具对模型**整体不可达**
	//（既不在 ToolParams，也没有任何东西能把它加载回来）—— 那是把已装好的 MCP 功能
	// 对用户悄悄关掉。
	//
	// 生效时机：本值在「服务器连接、工具适配器建立」时被读走（Manager.Tools →
	// newAdapterWithDefault），故这里（启动）+ reload_settings（紧挨 rebuildAll 之前）
	// 两处设置它。**没有**热重注册通道（本波次明确不做）：改 codemode 段需要
	// reload_settings 或重启桥才影响 MCP 档位；单台服务器仍可用面板的「模型可见性」
	// 即时覆盖（mcpSet → 重连该 server）。
	applyMCPDefaultExposure(mcpm) // 读 codemode 段 → 定档 + 打印被拒配置的警告
	logMCPNameWarnings(mcpm)      // 存量名字含 "__" 等：只告警（mcp_list 的 name_warning 同源）
	// server 主动通知工具清单变化（notifications/tools/list_changed）：重拉成功后由这里
	// 触发一次 debounce 的 loop 重建 —— 下一次运行生效，正在跑的 run 用旧快照跑完。
	mcpm.SetToolsChangedHook(func(server string) {
		fmt.Fprintf(os.Stderr, "· MCP 工具清单变更: %s（%s；下一次运行生效）\n", server, path)
		m.scheduleMCPRebuild(path)
	})
	startupLog("A5.mcp.NewManager", mcpStart)
	plgStart := time.Now()
	plg := buildPlugins(m.imPlugin) // 插件注册表（内建 Browser Use + 全局 IM 单例）
	startupLog("A5.buildPlugins", plgStart)
	// 启动预置内置组件（2026-09）：Browser Use 组件随应用分发（vendor），启动即从
	// 资源复制到 ~/.go-code/plugins/browser/ —— 用户无需「安装」，只需 node 环境
	//（启用时检测）。失败不阻断启动：插件 State 报 error，UI 可见原因。
	browserSyncStart := time.Now()
	if cap, ok := plg.Get(browser.ID); ok {
		if syncer, ok2 := cap.(interface{ EnsureSynced() error }); ok2 {
			if err := syncer.EnsureSynced(); err != nil {
				fmt.Fprintf(os.Stderr, "⚠ browser 内置组件同步失败（UI 插件卡可见原因）: %v\n", err)
			}
		}
	}
	startupLog("A5.browserEnsureSynced", browserSyncStart)
	// Computer Use helper 同步（2026-09 补分发缺口）：dev/打包都从源目录复制
	// computer-helper 到 ~/.go-code/plugins/computer/。此前 helper 只在仓库相对路径
	// 命中——应用打包/重启后 cwd 变化 → 「computer-helper 不存在」。失败不阻断启动
	//（State 报 error，UI 可见原因 + 构建引导）。
	cuSyncStart := time.Now()
	if cap, ok := plg.Get(computerplugin.ID); ok {
		if syncer, ok2 := cap.(interface{ EnsureSynced() error }); ok2 {
			if err := syncer.EnsureSynced(); err != nil {
				fmt.Fprintf(os.Stderr, "⚠ computer helper 同步失败（UI 插件卡可见原因）: %v\n", err)
			}
		}
	}
	startupLog("A5.computerEnsureSynced", cuSyncStart)
	ws := &workspaceRuntime{
		kind:       runtimeProject,
		path:       path,
		storeDir:   wsSessionsDir(path), // APP 级：~/.go-code/sessions/<wsKey>（跨 workspace，工作区下只留 skills）
		eventsDir:  wsEventsDir(path),   // APP 级：~/.go-code/events/<wsKey>
		skills:     skillsReg,
		subagents:  subagentsReg,
		mcp:        mcpm,
		mcpCfg:     mcpLoader,     // 分层加载器（含每层 last-good 快照）
		mcpLayers:  mcpRes.Layers, // 逐层状态（mcp_list 展示 stale/err）
		mcpApplied: mcpRes.Config, // 已应用配置（watcher 变化检测基准）
		plugins:    plg,
		sessions:   map[string]*bridgeSession{},
	}
	mkStart := time.Now()
	_ = os.MkdirAll(ws.storeDir, 0o700) // 会话/事件目录含敏感内容，0700
	_ = os.MkdirAll(ws.eventsDir, 0o700)
	startupLog("A5.MkdirAll", mkStart)
	m.workspaces[path] = ws
	// 配置监听（fsnotify）：登记进 m.workspaces 之后再启动——watcher 的 apply 回调会经
	// m.runtime(path) 取运行态，早于登记会新建一份（重复运行态）。
	m.startMCPWatch(ws)
	// MCP 低频探活（Ping + 断线重连）：与配置监听同生命周期，见 mcp_health.go。
	m.startMCPHealth(ws)
	return ws
}

func (m *manager) create(wsPath, id, effort string) (*bridgeSession, error) {
	return m.createOpts(wsPath, id, effort, sessionOpts{})
}

// sessionOpts 会话创建附加选项（定时任务派生会话用：事件/会话存储独立目录）。
type sessionOpts struct {
	storeDir  string // 非空 = 会话存储独立目录（cron_sessions/<wsKey>/<jobID>）
	eventsDir string // 非空 = 事件日志独立目录（同上；不进工作区 events）
	cronEvDir string // 同 eventsDir（cron 语义别名，供快照归档用）
	wsKey     string // workspaceKey（快照路径维度）
	noRecord  bool   // true = 不装配 checkpoint record（触发即跑、跑完归档，无需崩溃恢复）
	// hub 非 nil = 本次装配的是 Agent Hub 智能体会话（§6.1.2）：
	// loop 走 buildHubLoop（L1/L2 提示词、显式 provider），事件回写 DM 索引。
	// 项目会话保持 nil，装配路径逐字不变。
	hub *hubSessionSpec
	// voiceLLM 非 nil = 语音助手专用 LLM（settings.voice.llm，只给全局语音会话用）：
	// provider/model/effort 显式装配，不读全局 active / preferredModel。
	// 为什么不能只改调用方传的 effort：buildLoop 的 provider/model 是写死的全局值，
	// 而 bs.provider/model 又要与 loop 一致（否则 rebuildLoop 掉回全局 active）。
	voiceLLM *voiceLLMConfig
}

// createOpts 项目路径入口：先把工作区运行态取出来（必要时装配），再交给 createIn。
// 保持既有签名不变——调用点很多（create / cron / 手机端），行为与拆分前完全一致。
func (m *manager) createOpts(wsPath, id, effort string, opts sessionOpts) (*bridgeSession, error) {
	// 防御纵深（P4-04a N7）：Hub 智能体 home 不是项目工作区。若从这里装配项目
	// runtime，会读 {home}/.go-code/hooks.json 等"项目层"并混进 m.workspaces。
	// 明确拒绝，让调用方改走 hubDMSession / hubGroupSession（各自有用户级装配）。
	if isHubHomePath(wsPath) {
		return nil, fmt.Errorf("create session: %q 是 Hub 智能体 home，不是项目工作区（Hub 会话请走 hubDMSession/hubGroupSession）", wsPath)
	}
	// 负向守卫（09 §4.4 第 1 条）：插件虚拟 home 同样不是项目工作区。
	// 走这里会造出 kind=runtimeProject 的 runtime（读 {home}/.go-code 项目层、
	// 混进 m.workspaces、写 workspaces.json）。插件会话的唯一入口是
	// createPluginSession（装配 runtimePlugin + 全局层 + denylist）。
	if isPluginHomePath(wsPath) {
		return nil, fmt.Errorf("%w: %q 是插件虚拟 Project 的 home（会话请走 createPluginSession）", errPluginWorkspace, wsPath)
	}
	return m.createIn(m.runtime(wsPath), id, effort, opts)
}

// createIn 会话装配主体（方案 §6.1.2）：runtime 由调用方决定 —— 项目路径传
// m.runtime(wsPath)，Hub 智能体传 m.hubRuntime(agentID)。除了 ws 的来源与下面
// 三处按 ws.kind 分流，其余（FileStore/record/reducer/questionWaiter/approval/
// hooks/wake loop）与拆分前逐字一致。
func (m *manager) createIn(ws *workspaceRuntime, id, effort string, opts sessionOpts) (*bridgeSession, error) {
	if effort == "" {
		effort = string(provider.ReasoningEffortLevelLow)
	}
	if ws == nil {
		return nil, errors.New("create session: nil workspace runtime")
	}
	if opts.hub != nil && m.hubShutdown.Load() {
		return nil, errors.New("create hub session: manager is shutting down")
	}
	wsPath := ws.path
	// 用户在这个会话上选过的思考强度（switch_effort 在它还没物化时落在这里）→ 作为初值：
	// 会话的第一条命令/第一次请求就是用户选的档位，不存在"先按默认档跑一会儿再切"。
	storedCfg, hasStoredCfg := m.sessionConfigStore.get(wsPath, id)
	if hasStoredCfg && storedCfg.effort != "" {
		effort = storedCfg.effort
	}
	// 语音助手专用 LLM（opts.voiceLLM = settings.voice.llm，只给全局语音会话）：
	// provider/model/effort 在这里一次性解析，装配 loop 与 bridgeSession.provider/model
	// 都用同一组值 —— 否则 rebuildLoop 会按 bs.provider 掉回全局 active。
	// 配错（provider 已删/模型不属于它/档位非法）不静默：回退到能用的值，并把原因存进
	// voiceLLMProblems，bs 装配好后发 voice_event error 让用户看见。
	llmProv, llmModel := m.provCfg.providerName(), m.preferredModel()
	var voiceLLMProblems []string
	if opts.voiceLLM != nil {
		p, md, e, probs := m.resolveVoiceLLM(*opts.voiceLLM, llmProv, llmModel)
		llmProv, llmModel = p, md
		voiceLLMProblems = probs
		// 会话级 switch_effort 优先于 voice.llm.effort（用户对这个会话的直接选择）
		if e != "" && !(hasStoredCfg && storedCfg.effort != "") {
			effort = e
		}
	}
	// 会话首次创建前自动恢复「上次已启用」的插件（持久化标记；本进程每工作区一次）。
	// 未安装/启用失败仅记日志，不阻断会话创建。
	// TEMP-STARTUP A6：插件启用（同步，头号嫌疑——Enable ≤15s + embed 2s）
	// 项目级自动装配：Hub 智能体的运行时只吃全局层，不做「按工作区恢复已启用插件」
	//（方案 §6.1.1 列明的跳过项之一）。
	plgStart := time.Now()
	if ws.kind == runtimeProject {
		m.autoEnablePlugins(ws)
	}
	startupLog("A6.autoEnablePlugins", plgStart)
	// 会话已在进程内（切走再切回 / 后台仍活跃）→ 复用，不重建：避免丢内存态与 goroutine 泄漏
	ws.mu.Lock()
	if existing, ok := ws.sessions[id]; ok {
		existing.lastUsed.Store(time.Now().UnixNano())
		ws.mu.Unlock()
		return existing, nil
	}
	ws.mu.Unlock()

	storeDir := ws.storeDir
	eventsDir := ws.eventsDir
	if opts.storeDir != "" {
		storeDir = opts.storeDir
	}
	if opts.eventsDir != "" {
		eventsDir = opts.eventsDir
	}
	_ = os.MkdirAll(storeDir, 0o700) // 会话/事件目录含敏感内容，0700
	_ = os.MkdirAll(eventsDir, 0o700)

	// 全新会话（无磁盘持久化）→ 落 lastActive=now（updated_at 排序依据）。
	// 冷恢复会话不刷新：排序回退 events/sessions 文件 mtime（真实最后活跃时间）。
	_, statErr := os.Stat(filepath.Join(storeDir, id+".jsonl"))
	isNewSession := os.IsNotExist(statErr)

	storeStart := time.Now()
	// keep_history=false（默认）→ 会话 jsonl 只保留「最后一个压缩点及其之后」
	// + 首行（标题来源）。恢复只用最后一条 state 行；完整消息在 events.jsonl 里。
	// settings.checkpoint.keep_history=true 可完全回退。
	//
	// P5'：默认**连 history 行都不写**（只留第一条给标题）——
	// 桌面端有 events.jsonl 这个唯一事实来源兜底，而磁盘上的 history 行
	// 没有任何读取方（实测占会话文件的 30%）。
	// keep_history=true 同时回退这一项（写全部 history 行 + 不裁剪）。
	keepHistory := loadCheckpointSettings().keepHistory()
	storeOpts := []session.FileStoreOption{session.WithKeepHistory(keepHistory)}
	if !keepHistory {
		storeOpts = append(storeOpts, session.WithHistoryLogTitleOnly())
	}
	store, err := session.NewFileStore(storeDir, storeOpts...)
	if err != nil {
		return nil, fmt.Errorf("file store: %w", err)
	}
	startupLog("A6.NewFileStore", storeStart)

	// checkpoint 装配（必须先于 NewSession：record.sdk_state 是 SDK 恢复源，
	// view_checkpoint 用于 hydrate reducer）。磁盘有合法 record → 冷恢复；
	// 无 record = 新会话/旧数据 → 空 reducer + legacy store 恢复。
	// 定时任务派生会话（opts.noRecord）跳过装配：触发即跑、跑完归档，无需崩溃恢复。
	recStart := time.Now()
	wsKey := sessionRecordKey(ws, wsPath, opts)
	reducer := NewViewReducer()
	var recoveryState *session.State // 冷恢复时从 record.sdk_state 注入 SDK 恢复源
	var recordStore *session.FileStorage
	var recordSetupErr error
	recordCorrupt := false // record 在但读不出来 → 打开时要靠事件重放自愈（见字段注释）
	if !opts.noRecord {
		if recordStore, recordSetupErr = recordStoreFor(ws, wsKey); recordSetupErr == nil {
			// sidecar 回收默认放后台（见 session/compact_scheduler.go）：
			// settings.checkpoint.background_compact=false 可回退到同步回收。
			recordStore.SetBackgroundCompact(loadCheckpointSettings().backgroundCompact())
			// LoadRecordForView 不拼装 blocks（spans 指向 sidecar 只读映射），
			// 省掉 ReadAt(209MB)+sha256+拼 buffer+二次复制（实测 347ms）；
			// payload 完整性下沉到并行解码时逐块校验（见 decodeBlocksParallel）。
			if rec, lerr := recordStore.LoadRecordForView(context.Background(), wsKey, id); lerr == nil {
				// 快路径：sidecar 引用形态走「骨架 + 并行块解码」（210MB 单线程
				// 1.1~2.2s → 实测 ~250ms）；旧格式内嵌 blocks 自动回退整份解析。
				// 窗口恢复：只解尾部 + 卡片块，其余按需分页（Marshal 无 limit 时
				// 会自动物化全量，旧 UI 的「历史消息看不到」红线不受影响）。
				cp, perr := parseCheckpointFromRecordWindow(rec, restoreWindowBlocks)
				switch {
				case perr != nil || cp == nil:
					// 解析失败不能当空会话：metaOK 路径会直接回一份 0 块 checkpoint，
					// 前端 hydrate 后标成「已恢复」→ 历史永远不出来且无报错。
					// 标记 recordCorrupt，交给 new_session 的事件日志重放自愈。
					rec.ReleaseView()
					recordCorrupt = true
					fmt.Fprintf(os.Stderr, "✗ checkpoint 解析失败 sid=%s: %v\n", id, perr)
				case len(cp.Blocks) == 0 && len(rec.LoadedBlockIDs) > 0:
					// 骨架能读、record 也引用了块，却解出 0 块：同样不能回空视图。
					rec.ReleaseView()
					recordCorrupt = true
					fmt.Fprintf(os.Stderr, "✗ checkpoint 空视图 sid=%s（record 引用 %d 块）\n", id, len(rec.LoadedBlockIDs))
				default:
					if cp.PagedBlocks == nil {
						rec.ReleaseView() // 没有分页句柄 → 解码完即可释放映射
					}
					// 旧 record 的 usage 归一迁移（历史「已含缓存」误标行 → EffectiveInput）。
					// 新快照写 usage_input_normalized=true，迁移只发生一次；必须在
					// RestoreOwned 之前改写 cp.Usage / cp.Turns。
					if !cp.UsageInputNormalized {
						rp, rerr := recordStore.RecordPath(wsKey, id)
						if rerr != nil {
							rp = ""
						}
						repairLegacyCheckpointUsage(cp, rp)
					}
					// RestoreOwned：cp 是刚解出来的、随后就丢弃 ⇒ 不必深拷贝
					// （真实大会话实测省下 ~120MB 常驻）。
					if err := reducer.RestoreOwned(cp); err != nil {
						recordCorrupt = true
						fmt.Fprintf(os.Stderr, "✗ checkpoint restore 失败 sid=%s: %v\n", id, err)
					} else {
						reducer.NormalizeForRestore() // 重启后 running → 终态（done/abandoned）
					}
				}
				// SDK 恢复源（P3-1）：**会话 jsonl 的最后一条 state 行**才是权威。
				//
				// record 的 sdk_state 从此只带标量（messages 不再进 record）——
				// 那份副本在 447 个真实会话里有 19 个比 jsonl 旧（丢掉最新轮次）
				// 或停在压缩点之前（绕开压缩、把未压缩上下文灌回模型）。
				// jsonl 的 state 行则由 SDK 在**每个轮次检查点**落盘
				// （session.checkpoint → persist），压缩后写的就是压缩后的上下文。
				//
				// 读法是尾扫（tailLastState）：只读文件尾，代价与 state 行大小
				// 成正比（~16MB），与会话总长无关 —— 比读整条 record 更省。
				//
				// 没有 state 行（新会话 / 旧数据）→ 用 record 的标量兜底。
				stateCopy := rec.SDKState
				if data, lerr := store.Load(context.Background(), id); lerr == nil && data != nil && data.State != nil {
					st := data.State
					stateCopy.Messages = st.Messages
					stateCopy.Usage = st.Usage
					stateCopy.Cost = st.Cost
					stateCopy.Pending = st.Pending
					stateCopy.Todo = st.Todo
					stateCopy.UpdatedAt = st.UpdatedAt
				}
				recoveryState = &stateCopy
			} else if !errors.Is(lerr, session.ErrRecordNotFound) {
				// record 存在但读不出来：**不能**当作空会话处理（那会让打开会话回一份
				// 0 块 checkpoint —— 用户看到「刷新后全没了」，且下一次提交会用空视图
				// 盖掉还能从事件日志重建的历史）。标记后由打开路径重放自愈。
				recordCorrupt = true
				startupLog("A6.recordCorrupt: "+lerr.Error(), time.Now())
			}
		}
	}
	startupLog("A6.record恢复", recStart)

	// 后台任务注册表 + 会话级 ctx 闭包：agent_* 工具与 Session 共享同一实例
	// （bgCtx 闭包引用 s，NewSession 赋值前不调用——工具运行时 s 已就绪）。
	reg := subagent.NewRegistry()
	// 已结束任务的对象不再留在注册表里（只留终态摘要，见 subagent.Registry.reclaimTask）
	// → 按 id 查历史任务时从 journal 还原。journal 路径只是 task id 的函数
	// （<sessionsRoot>/<sid>/agents/<taskId>.jsonl），跨进程同样成立。
	// sessionsRoot 由 runtime 决定（09 §4.3 第 3 点）：插件虚拟 Project 锚在
	// plugin-sessions/<id>/sessions，项目/Hub 保持 wsSessionsDir 的既有口径。
	sessionsRoot := ws.sessionsRoot()
	reg.SetTaskRehydrator(func(taskID string) (*subagent.Task, bool) {
		path, perr := journalPathFor(sessionsRoot, id, taskID)
		if perr != nil {
			return nil, false
		}
		return subagent.RehydrateTaskFromJournal(taskID, path)
	})
	// 并发槽上限（settings.json agent 段，缺省 subagent.DefaultConcurrency = 1000）：
	// 主池给 agent_spawn（写型子 agent），辅池给只读的 subagent_explore（分池 = 两者互不饿死）。
	// 2026-09-20 加固：此前硬编码 4，槽满时 agent_spawn 在工具调用栈上同步阻塞
	// （ToolTimeout=-1 + 批超时豁免 + 自动摘离默认关 → 任何超时都解不开），主 Agent 整批挂死。
	ag := loadAgentSettings()
	reg.SetConcurrency(ag.maxSubagents())
	reg.SetAuxConcurrency(ag.maxExploreSubagents())
	// 后台子 agent 任务执行上限：默认 12h（subagent.defaultAsyncTaskTimeout）。
	// 长时运行任务需要更大空间时在此放大——reg.SetAsyncTimeout(d)；
	// 超时按「时限到点」上报（非普通失败），并保留已完成轮次的 journal 供 TaskOutput 复查。
	// （2026-09-18：上限原硬编码 1h，仍在推进的长任务会被砍，与长时运行定位矛盾。）
	// ask_user 提问等待器：桌面端 UI 强制「必须全部作答才能继续」（面板按钮禁用直到全答）。
	// 等待窗口 = 上限 30 分钟（events.MaxQuestionTimeout）——UI 显示「剩余决策时间」倒计时，
	// 到点工具结果**明确告知模型「用户未作答」**，模型按最佳判断继续（不再无限期挂住本轮）。
	// （2026-08-17 曾置 -1 无限制；2026-09-20 用户拍板：延长到 30 分钟上限 + 倒计时 + 超时告知。
	//  恢复「无限等待」= 这一行改回 events.NewQuestionWaiter(-1)。）
	qw := events.NewQuestionWaiter(events.MaxQuestionTimeout)
	var bs *bridgeSession // WithEventHandler 闭包引用（emit 依赖 bs.s，Run 期间已赋值）
	var s *session.Session
	sk := ws.skills // 本 runtime 的技能注册表（WithSkills + load_skill 共享）——不能按路径重查：
	// hub 的 path 是智能体 home，按路径重查会造出一个项目 kind 的 runtime（读项目层）。
	loopStart := time.Now()
	var loop *agents.AgentLoop
	var effortRef *subagentEffortRef
	var skillCaps *skills.Capabilities
	var hubEng *tools.Engine
	var eng *tools.Engine
	// 会话级 cwd 状态（跨 rebuildLoop 存活；见 bridgeSession.wd 的注释）。
	wd := workdir.New(wsPath)
	if opts.hub != nil {
		// Hub 智能体：工具面 + 提示词都按 Profile 装配（§6.2），与项目会话共用内核。
		var eRef *subagentEffortRef
		eng, eRef = m.buildHubEngine(ws, id, opts.hub, wd, reg, qw, func() context.Context { return s.Context() })
		loop = m.buildHubLoop(ws, id, opts.hub, eng)
		effortRef = eRef
		skillCaps = skillCapabilitiesFor(m.provCfg, opts.hub.Agent.Provider, opts.hub.Agent.Model, eng)
		hubEng = eng
	} else {
		prof := profiles["code"] // 默认 Persona = code
		if opts.voiceLLM != nil {
			// 全局语音会话：语音前台 profile（追加语音提示词 + voice_background 工具）。
			prof = voiceProfile
		}
		loop, effortRef, skillCaps, eng = m.buildLoop(ws, id, llmProv, llmModel, effort, wd,
			func() context.Context { return s.Context() }, reg, qw, sk, prof, &sandboxReleaseGate{m: m, ws: wsPath, id: id})
	}
	startupLog("A6.buildLoop", loopStart)
	nsStart := time.Now()
	// AI 标题恢复：冷启动从会话 jsonl meta 尾扫（进程内 titles store 未命中时兜底；
	// 与 titles.json 双写保持同步——jsonl 是权威源，重启后 titles.json 丢失也可恢复）
	restoredTitle := ""
	if mr, rerr := store.ReadMeta(context.Background(), id); rerr == nil && mr != nil {
		restoredTitle = mr.Title
	}
	// hooks 能力（外部命令 hook，2026-09-20）：装配配置 + 信任库 + 派发器。
	// 无配置 / disableAllHooks → nil → session.WithHooks(nil) → 行为与接线前完全一致
	// （内核所有扩展钩子为 nil）。设计见 docs/graft-integration/05-hooks-能力设计规范.md。
	// 2026-09-21：抽成 hooksOption —— 与 hooks_set 的热替换（reloadWorkspaceHooks）共用
	// 同一条装配链，避免"新建的会话"和"改过配置的会话"拿到不同 hooks。
	// P4-04a：Hub 智能体会话只装用户级来源。home 是智能体自己的数据目录，把它当
	// WorkspaceDir 会让"打开智能体"读入 {home}/.go-code/hooks.json / .claude 项目配置
	//（等于执行该目录里的命令）。项目会话仍走原路径，逐字不变。
	// 注意必须**二选一**地调用：先调 hooksOption 再丢弃也会读一遍项目层配置，
	// "不读"是安全边界的一部分，不只是"不用"。
	// 显式默认 nil 选项：两条分支都必须覆盖（NewSession 会对每个 option 解引用，
	// 漏赋值不是"没钩子"而是 panic），同时保证默认关路径就是 WithHooks(nil)。
	// warnHook 用闭包而不是直接取 bs.warnHook：构造期 bs 仍是 nil，方法值会把
	// nil 接收者固化进去，运行期 hook 告警就永远到不了事件流（只能落 stderr）。
	// 闭包捕获变量本身，首次 Run 前 bs 已赋值，告警才能经 bs.emit 到达 UI。
	warnHook := func(name, message string) { bs.warnHook(name, message) }
	hookOpt := session.WithHooks(nil)
	var hookDisp *hooks.Dispatcher
	if ws.kind == runtimeHubAgent || ws.kind == runtimePlugin || ws.kind == runtimeArtifact || ws.kind == runtimeGlobal {
		// 插件虚拟 Project 与 Hub 同规（09 §4.3 第 1 点）：插件 home 是**插件自己**
		// 可写的目录，把它当 WorkspaceDir 就等于「插件写 hooks.json、宿主执行命令」。
		// 产物会话（P0-08）同规：产物根是产物源码目录，不是工作区，不读项目 hooks。
		hookOpt, hookDisp = m.hooksOptionUser(wsPath, id, warnHook)
	} else {
		hookOpt, hookDisp = m.hooksOption(wsPath, id, warnHook)
	}
	s, err = session.NewSession(id, loop, store,
		// 启用 HITL 审批并设置等待窗口：与提问窗口同值（30 分钟上限）。
		// 2026-09-20（用户拍板）：原 60s → 30min —— 审批面板已改成停靠（用户会边翻对话历史/
		// 读 diff 边决定），60 秒根本来不及；窗口同上限，前端据 approvalExtras 的 timeout_ms 显示倒计时。
		session.WithApprovalTimeout(approvalWindow),
		session.WithRegistry(reg),                // 与工具注册共享（异步多 agent）
		session.WithQuestionWaiter(qw),           // 与 ask_user 工具注册共享
		session.WithRecoveryState(recoveryState), // checkpoint-first SDK 恢复源（nil = legacy）
		// hooks：cwd 供外部命令拿项目根（同时导出 GOCODE_PROJECT_DIR，兼容 CLAUDE_PROJECT_DIR）；
		// 派发器为 nil 时不装配（零开销路径）。SessionStart/UserPromptSubmit 由 Session 内部
		// 从同一 ToolHooks 取用，无需在此额外传参。
		session.WithHookCwd(wsPath),
		hookOpt,
		session.WithAITitle(restoredTitle), // 恢复 AI 标题（空 = 未生成/新会话）
		// 摘离工具任务完成 → 语音会话走 background_report 轮播报（无活跃语音运行时回落默认路径）。
		session.WithTaskResultIntercept(func(taskID, name, result, status string, usage core.Usage, err error) bool {
			return bs.reportTaskResultToVoice(taskID, name, result, status, usage, err)
		}),
		session.WithEventHandler(func(_ context.Context, e events.Event) {
			bs.emit(e) // 转发会话级事件（session_closed 等）
			// 摘离工具任务完成 → TaskResultDelivered（toolTaskSink → PushTaskResult 发出）：
			// 唤醒 run loop 消费 task_result 消息（模型下轮续跑）。与 reg.SetOnTaskDone 的
			// wakeRun 同效（后者保留无害——异步子 agent 结果同样走这里）。
			if _, ok := e.(*events.TaskResultDelivered); ok {
				bs.wakeRun()
			}
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("new session: %w", err)
	}
	startupLog("A6.NewSession", nsStart)
	ctx, cancel := context.WithCancel(context.Background())
	bs = &bridgeSession{m: m, id: id, wd: wd, eng: eng, runtime: ws, s: s, hookDisp: hookDisp, loop: loop, effort: effort, subagentEffort: effortRef, skillCaps: skillCaps, model: llmModel, provider: llmProv, persona: "code", ctx: ctx, cancel: cancel, wake: make(chan struct{}, 1), out: m.out, workspace: wsPath, metrics: m.metrics, eventsDir: eventsDir, questions: qw, mobile: m.mobileHub(), hubPumpQueue: m.scheduleHubPump, hubBudgetCheck: m.hubBudgetCheck, hubFinishTask: func(ae *events.AgentEnd) { m.finishHubTask(bs, ae) }, hubTaskRunning: func(runID string) { m.markHubTaskRunning(bs, runID) }}
	if opts.voiceLLM != nil && opts.hub == nil {
		// 实时语音前台：persona=voice（rebuildLoop 读 voiceProfile），挂 voice_background 工具。
		bs.persona = voiceProfile.name
		bs.voiceFront = true
		m.attachVoiceBackgroundTool(bs, eng)
	}
	// hooks 可观测/异步结果出口（bs 已赋值：observer 走 bs.emit，sink 走宿主回注）。
	m.attachHookRuntime(bs, hookDisp)
	bs.hubInterrupt = func() { bs.s.Interrupt() }
	bs.hubNeed = func(e events.Event) { m.recordHubNeed(bs, e) }
	bs.hubExpireNeeds = func() { m.scheduleHubExpire(bs) }
	bs.hubFailTask = m.failHubTasksByReason
	bs.hubAlert = func(code, message string) {
		m.emitHubAlert(hubAlertEvent{Code: code, Message: message})
	}
	// 用户对已结束子 agent 说话：agent_send 命令在 ErrTaskFinished 时走这里自动续跑。
	wireAgentResume(bs, eng)
	if opts.hub != nil {
		// Hub 会话的 provider/model 来自 Profile（不是全局 active），persona 标记为 hub：
		// rebuildLoop 据此走 buildHubLoop，而不会被当成项目会话的 code persona 重建。
		bs.editModelCfg(opts.hub.Agent.Provider, opts.hub.Agent.Model, "")
		bs.persona = "hub"
		hubSpec := opts.hub
		bs.hubOnAgentEnd = func(ae *events.AgentEnd, segs []hubSegment) { m.finishHubReply(bs, hubSpec, ae, segs) }
		bs.hubEngine = hubEng
		bs.hubDeltaAgentID = string(hubSpec.Agent.ID)
		bs.hubDeltaDM = hubSpec.Scope.Kind == agenthub.ScopeDM
		// 群与 DM 都要按 LLM 轮次分段流式（DM 的多段落账先做，前端 delta 后续接）。
		bs.hubDelta = newHubDeltaSink(m.out)
		if hubSpec.Scope.Kind == agenthub.ScopeGroup {
			gid, aid := hubSpec.Scope.GroupID, hubSpec.Agent.ID
			bs.hubOnRunEnd = func() {
				// 先收口投递账本（running → done），再推进泵：泵看到的是
				// 「这一轮已结束」的账本，不会把同一条 wake 当成还在跑。
				// 按 wake id 收口（P6-09）：只标这一轮，不碰已经投给同一目标的下一轮。
				// B2：429 退回队列的那一轮已经自己收过口（queued + 退避），这里一条都不碰。
				if !bs.hubGroupRunNoFinish {
					m.finishHubGroupDelivery(gid, aid, bs.hubGroupRunWakeID)
				}
				bs.hubGroupRunNoFinish = false
				m.scheduleAgentTaskPump(gid, aid)
				m.scheduleHubConversationPump(gid)
			}
		}
	}
	if opts.cronEvDir != "" {
		bs.cronEvDir = opts.cronEvDir
	}
	// 序列化缓存：session_id/workspace 的 JSON 字节（emit 高频复用）
	bs.sidKV, _ = json.Marshal(id)
	bs.wsKV, _ = json.Marshal(wsPath)

	// checkpoint 装配段：bs 装配 reducer/coord（record 已提前解析）
	if !opts.noRecord && recordStore != nil {
		bs.reducer = reducer
		bs.wsKey = wsKey
		bs.recordCorrupt = recordCorrupt
		// 测试隔离环境（appDataDirOverride 非空）用同步提交，避免异步 worker
		// 与测试 TempDir 清理竞态；生产保持异步 + 关闭时 drain。
		bs.coord = newCheckpointCoordinator(wsKey, id, recordStore, reducer, s, ctx.Done(), appDataDirOverride != "")
		// 持久化失败可观察（V2 P1-PERSIST-04）：提交失败发结构化事件行（前端可提示
		// "保存失败"），而不是静默吞掉（用户会误以为已保存）。
		bs.coord.onError = func(err error) {
			bs.out.writeLine(map[string]any{
				"event_type": "session_persist_error",
				"session_id": id,
				"workspace":  wsKey,
				"error":      err.Error(),
				"timestamp":  time.Now().UnixMilli(),
			})
		}
		// 2026-09-29：原 TEMP-DEBUG 对**任何** LoadRecord 失败都打一行 stderr，结果每次
		// 新会话（record 尚未首次提交 → ErrRecordNotFound）都刷一条
		// "session record not found: session not found"，被当成异常排查半天。语义上
		// 「还没有 record」是正常路径（main.go 上方装配处本就忽略该错误），只有
		// 损坏 / 校验和不符 / 路径错才值得打印。
		if rec, lerr := recordStore.LoadRecord(context.Background(), wsKey, id); lerr != nil {
			if !errors.Is(lerr, session.ErrRecordNotFound) {
				fmt.Fprintf(os.Stderr, "[checkpoint] LoadRecord 失败 sid=%s wsKey=%s err=%v\n", id, wsKey, lerr)
			}
		} else if rec != nil {
			fmt.Fprintf(os.Stderr, "[checkpoint] record 存在 sid=%s rev=%d\n", id, rec.Revision)
		}
	} else if recordSetupErr != nil {
		// TEMP-DEBUG: record 装配失败诊断
		fmt.Fprintf(os.Stderr, "[checkpoint-debug] newRecordStore 失败: %v\n", recordSetupErr)
	}
	// 默认模式 = auto（全自动：bash/write/edit 不弹审批、沙箱拦截自动放行）——
	// 与前端默认 mode='auto' 对齐，避免「UI 显示 auto、bridge 实为 nil(normal 语义)」脱节
	//（此前导致默认场景仍弹审批/沙箱确认）。用户在**会话物化之前**就拨过芯片的话，
	// sessionConfigStore 里那份选择就是本会话的初值 —— 见 session_mode.go：UI 的
	// 「完全访问」必须让这个会话的第一条命令就直通，而不是等下一次 switch_mode。
	bs.mode = parseMode("auto")
	if hasStoredCfg && storedCfg.mode != nil {
		bs.mode = storedCfg.mode
	}
	s.SetMode(bs.mode)
	// 后台任务完成 → 自动回传主 Runtime：结果推入主会话（模型下轮可见续跑）+ 发事件（客户端渲染）。
	// 队列内消息按 FIFO 消费；与 interrupt 同时触发时 abort 立即生效（对运行中 ctx 直接作用），
	// 推送只入队、无竞争——无需特殊排序代码。
	reg.SetOnTaskDone(func(taskID, name, result string, status subagent.TaskStatus, usage core.Usage, err error) {
		// 语音会话：后台任务终态先交给语音 actor（background_report 轮口语播报）；
		// 无活跃语音运行时/actor 队列满 → 返回 false，回落默认结果投递（不静默丢）。
		if bs.reportTaskResultToVoice(taskID, name, result, string(status), usage, err) {
			return
		}
		// usage 随结果一并回传（TaskResultDelivered.Usage）：任务卡片展示 tokens + 成本，
		// 会话级累计另经 Registry.TotalUsage 合成（不重复记账）。
		if perr := s.PushTaskResultUsage(taskID, name, result, string(status), usage, err); perr != nil {
			// inbox 满 / 预算超 / 会话关闭：结果仍在 Registry，宿主 Wait 可补取；仅记日志不中断
			fmt.Fprintln(os.Stderr, "✗ push task result", taskID, perr)
		}
		bs.wakeRun() // 空闲续跑：run loop 已回（队列空）→ 唤醒再跑取走任务结果
	})
	bs.lastUsed.Store(time.Now().UnixNano())
	ws.mu.Lock()
	ws.sessions[id] = bs
	victims := m.evictIdleSessionsLocked(ws, id)
	ws.mu.Unlock()
	// Close evicted sessions outside ws.mu: closeVoice/closeSpeech may wait up
	// to 2s for runtime shutdown; holding the workspace lock would stall every
	// command/session lookup for the whole workspace.
	for _, victim := range victims {
		victim.closeVoice()
		victim.closeSpeech()
		victim.cancel()
		if m.hub != nil {
			m.hub.Unregister(victim.id)
		}
		startupLog("A7.evict: "+victim.id, time.Now())
	}
	// Session Mesh 注册（本机会话入 Hub 注册表；重复注册幂等忽略——进程内复用路径已挡）
	// Hub 智能体会话**不注册**（方案 §6.1.2 第 3 点）：一旦进 mesh，工作区主会话的
	// session_list 就会列出智能体，等于默认打开一条跨层投递通道。P4 要「工作区反问
	// 智能体」时再引入带 kind 过滤的 RegisterEx。
	if m.hub != nil && ws.kind == runtimeProject {
		if err := m.hub.Register(s); err != nil {
			// M3：跨工作区同 sid 碰撞（极罕见：genID 纳秒+序号进程内唯一，但磁盘
			// 冷恢复可能复用旧 sid）。不静默——记录诊断，避免 session_send 寻址歧义难查。
			fmt.Fprintf(os.Stderr, "✗ mesh register session %s: %v（同 id 会话已注册，跨工作区寻址可能歧义）\n", id, err)
		} else {
			m.pushMeshSessions() // 新会话注册 → 立即同步对端 session_list（不等 30s 周期）
		}
	}
	// IM 事件桥回填：IM 已启用时新会话直接挂上（emit 全事件漏斗转发用）。
	// 插件虚拟 Project 按 kind **硬排除**（09 §4.3 第 6 点的同类判定）：插件会话不是
	// 用户的对话，把它的全事件漏斗接到 IM 上等于「插件里跑的一轮发到用户手机」。
	// 不能靠「随机 sid 没有 mirror」兜底 —— imBridge 的回填逻辑会随版本变化，
	// 而这里是一条不变式：runtimePlugin 的会话桥恒为 nil。
	if ws.kind == runtimePlugin {
		bs.im = nil
	} else {
		bs.im = m.imBridgeRef()
	}
	// voice.llm 配错（provider 已删/模型不属于它/档位非法）已回退到可用的值，但必须说出来：
	// 静默回退会让用户以为配置生效（语音还在用全局强模型/默认档）。
	for _, p := range voiceLLMProblems {
		bs.emitVoiceError("voice_llm_invalid", p)
	}
	rlStart := time.Now()
	m.attachSpeech(bs, ws, opts)
	bs.runLoop()
	startupLog("A6.runLoop", rlStart)
	if isNewSession {
		bs.lastActive.Store(time.Now().UnixMilli())
	}
	return bs, nil
}

func (m *manager) genID() string {
	return fmt.Sprintf("s-%d-%d", time.Now().UnixNano(), m.seq.Add(1))
}

// 命令响应（回填 workspace，前端按活跃 workspace 门禁，防跨工作区响应串台）
func (m *manager) resp(c command, ok bool, errMsg string, data map[string]any) {
	m.respCode(c, ok, errMsg, "", data)
}

// respCode 同 resp，但携带稳定错误码（V2 P2-PROTOCOL-05）：前端可据 code 区分
// 认证失败/配置错误/超时/限流/永久错误，而非解析 error 字符串。code 为空 = 兼容旧行为。
// 高频语义错误（认证/超时/配置/限流/not_found）在调用点显式传 code。
// sendErrCode 把 Registry.Send 的三种失败翻成可区分的错误码：
// 前端据此给不同的说法（「已结束且无法自动续跑」/「队列满 → 稍后再发」/「找不到任务」）。
// 都回同一个 "failed" 的话，用户只会看到「发送失败」，无从判断该做什么。
func sendErrCode(err error) string {
	switch {
	case errors.Is(err, subagent.ErrTaskFinished):
		return "task_finished"
	case errors.Is(err, subagent.ErrTaskInboxFull):
		return "inbox_full"
	default:
		return "task_not_found"
	}
}

func (m *manager) respCode(c command, ok bool, errMsg, code string, data map[string]any) {
	if c.internal {
		return
	}
	if data == nil {
		data = map[string]any{}
	}
	line := map[string]any{"event_type": "command_response", "id": c.Id, "ok": ok, "error": errMsg, "data": data}
	if code != "" {
		line["code"] = code
	}
	if ws := str(c.Payload, "workspace"); ws != "" {
		line["workspace"] = ws
	}
	// 手机端在等这条响应 → 投递并终止（不写 stdout，避免桌面端收到别人的响应）
	if m.respTap != nil && m.respTap(line) {
		return
	}
	m.out.writeLine(line)
}

func (m *manager) dispatch(c command) {
	// 右栏终端控制面（pty_create/pty_ticket/pty_close；见 pty.go）。
	if m.handlePtyCommand(c) {
		return
	}
	// Hub 命令分派集中在新文件里（命令面会持续变长，不往这个 switch 里再塞 20 个 case）。
	if m.dispatchHub(c) {
		return
	}
	// 平台命令（platform_*，P0-08）。flag=false 时 dispatchPlatformCommands 恒 false，
	// 未知命令仍落到既有 default。
	if m.dispatchPlatformCommands(c) {
		return
	}
	if m.dispatchSpeech(c) {
		return
	}
	if m.dispatchVoice(c) {
		return
	}
	if m.dispatchExternalAgentCommands(c) {
		return
	}
	// TEMP-STARTUP A9：命令耗时（仅启动相关命令，避免全量噪音）
	cmdStart := time.Now()
	defer func() {
		switch c.Type {
		case "new_session", "workspace_list", "browser_embed_start", "browser_embed_attach", "plugin_list", "plugin_enable", "session_list":
			startupLog("A9."+c.Type.String(), cmdStart)
		}
	}()
	ws := str(c.Payload, "workspace")
	sid := str(c.Payload, "session_id")
	// 插件虚拟 Project 的 dispatch 前置（09 §4.2 / §4.3 / §4.4）。
	//
	//  1. 形状不对 → 拒绝：虚拟 home 反解不出 pluginID 时，任何按 workspace 解析的
	//     handler 都只能拿到 nil runtime。
	//  2. **只有 new_session 会按需装配运行态**（「打开会话 = 装配」）。其余命令一律
	//     不动运行态：装配意味着建 home/sessions 目录、连 MCP、起探活 goroutine，
	//     「打开技能页/插件页看一眼」不该产生这种副作用（09 §4.1 同一条纪律）。
	//     未装配时各入口由自己的前置判空拒绝（respPluginNotReady：denied/plugin_not_ready），
	//     读类命令（list/trace/session_rename/session_pin）走磁盘回退照常可用。
	//
	// 关键点：m.runtime 对插件 home **只判定不装配**，所以「谁装配」必须有唯一答案。
	// 答案就是 new_session（以及 pluginRuntimeForHome 的显式调用点），其余路径拿到 nil
	// 后必须判空 —— 绝不因为某个 handler 顺手 m.runtime 就造出项目 runtime。
	if isPluginHomePath(ws) {
		if pluginIDFromHomePath(ws) == "" {
			m.respCode(c, false, "workspace 不是合法的插件虚拟 Project 路径", "plugin_workspace_invalid", nil)
			return
		}
		if c.Type == CmdNewSession {
			if _, perr := m.pluginRuntimeForHome(ws); perr != nil {
				m.respCode(c, false, perr.Error(), "plugin_workspace_invalid", nil)
				return
			}
		}
	}
	switch c.Type {
	case CmdUI:
		// 渲染层自述（快照 / 面板状态）：只有内存写入，没有回执、没有事件（见 ui_state.go）。
		// 放在 switch 最前是刻意的：这条通道与 workspace/session 无关，不该受下面
		// 那些「先查 workspace 为空就报错」的分支影响。
		m.handleUI(c)
		return

	case CmdSurfaceCommand:
		// 插件 → 宿主只读命令（PR-14 D）：白名单（manifest.commands ∩ 宿主表）+ 审计。
		// 同样放在最前：它自带 `workspace` 解析，不该被下面的「workspace 为空」分支拦掉
		//（workspace_list / ui_inspect 不需要 workspace）。
		m.handleSurfaceCommand(c)
		return

	case CmdSurfaceAgent:
		// 插件 → Agent（09 §6.2 / §6.6，P1c）：入口校验链 + 配额 + 审计在
		// surface_agent.go。与 surface_command 同样放在最前：它自带 surface 身份与
		// 虚拟 home 解析（payload 里没有 workspace，不该被下面「workspace 为空」的分支拦掉）。
		m.handleSurfaceAgent(c)
		return

	case CmdSurfaceSetEnabled, CmdSurfaceRemove, CmdSurfaceAudit:
		// 插件页（PR-14b）：启用开关 / 卸载 / 审计尾部。与上面两条同层级 —— 它们描述的是
		// `~/.go-code/surfaces/` 这份**应用级**状态，与 workspace、会话都没有关系。
		switch c.Type {
		case CmdSurfaceSetEnabled:
			m.handleSurfaceSetEnabled(c)
		case CmdSurfaceRemove:
			m.handleSurfaceRemove(c)
		default:
			m.handleSurfaceAudit(c)
		}
		return

	case "external_skills_status": // 检测 ~/.codex / ~/.claude 外部 Skills 来源
		home, err := os.UserHomeDir()
		if err != nil {
			m.resp(c, false, fmt.Errorf("获取用户主目录: %w", err).Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"status": skills.DetectExternalSkills(home)})

	case "external_skills_import": // 导入外部 Skills 到全局 ~/.agents/skills（主路径）
		home, err := os.UserHomeDir()
		if err != nil {
			m.resp(c, false, fmt.Errorf("获取用户主目录: %w", err).Error(), nil)
			return
		}
		report, err := skills.ImportExternalSkills(home, agentSkillsDir())
		if err != nil {
			m.resp(c, false, err.Error(), map[string]any{"status": report.Status, "imported": report.Imported})
			return
		}
		// 全局目录变化后，所有已存在工作区都要重新扫描，确保当前及后台工作区
		// 的会话 loop 与 Skills UI 立即看到导入结果。
		m.rebuildAllSkills()
		m.resp(c, true, "", map[string]any{"status": report.Status, "imported": report.Imported})

	case "git_snapshot":
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		snap, err := gitSnapshot(context.Background(), ws)
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		parseAheadBehind(context.Background(), ws, &snap)
		if snap.Files == nil {
			snap.Files = []gitFile{} // 干净仓库返回空数组而非 null，协议更干净
		}
		m.resp(c, true, "", map[string]any{"session_id": sid, "git": snap, "files": snap.Files})
	case "git_file_diff":
		if ws == "" || str(c.Payload, "path") == "" {
			m.resp(c, false, "workspace/path 为空", nil)
			return
		}
		diff, err := gitDiff(context.Background(), ws, str(c.Payload, "path"), c.Payload["staged"] == true)
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"path": str(c.Payload, "path"), "diff": diff})

	case "git_history":
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		commits, err := gitLog(context.Background(), ws, intNum(c.Payload, "limit", 30), intNum(c.Payload, "skip", 0))
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		// has_more 粗判：返回条数 == limit 视为可能还有更多（恰好整除时多一次空页点击，可接受）
		limit := intNum(c.Payload, "limit", 30)
		if limit < 1 || limit > 100 {
			limit = 30
		}
		if commits == nil {
			commits = []gitCommit{} // 空历史（如 unborn HEAD）返回空数组而非 null，协议更干净
		}
		m.resp(c, true, "", map[string]any{"session_id": sid, "commits": commits, "has_more": len(commits) == limit})
	case "git_stage": // 暂存文件（P1 写操作；路径经 sanitizePaths 限制在 workspace 内）
		n, err := gitStage(context.Background(), ws, strSlice(c.Payload, "paths"))
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"session_id": sid, "staged": n})
	case "git_unstage": // 取消暂存（无 HEAD 时报错，前端提示）
		n, err := gitUnstage(context.Background(), ws, strSlice(c.Payload, "paths"))
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"session_id": sid, "unstaged": n})
	case "git_discard": // 丢弃变更（破坏性：前端必须二次确认）
		n, err := gitDiscard(context.Background(), ws, strSlice(c.Payload, "paths"), c.Payload["untracked"] == true)
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"session_id": sid, "discarded": n})
	case "git_commit": // 提交（message 必填 ≤2000 字符；stage_all=true 先 add -A）
		hash, err := gitCommitWorktree(context.Background(), ws, str(c.Payload, "message"), c.Payload["stage_all"] == true)
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"session_id": sid, "hash": hash})
	case "git_branch_list": // 本地分支清单（P2 分支切换器；unborn HEAD 返回空数组）
		branches, err := gitBranchList(context.Background(), ws)
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		if branches == nil {
			branches = []gitBranchInfo{}
		}
		m.resp(c, true, "", map[string]any{"session_id": sid, "branches": branches})
	case "git_checkout": // 切换本地分支（分支名经校验，防 flag 注入；由前端走 gitWriteOp 统一 busy/重拉）
		name, err := gitCheckoutBranch(context.Background(), ws, str(c.Payload, "branch"))
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"session_id": sid, "branch": name})
	case "git_init": // 在工作区初始化仓库（已是仓库时报错；非仓库空态引导入口）
		created, err := gitInitRepo(context.Background(), ws)
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"session_id": sid, "created": created})
	case "git_commit_diff":
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		diff, err := gitCommitDiff(context.Background(), ws, str(c.Payload, "hash"))
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"session_id": sid, "hash": str(c.Payload, "hash"), "diff": diff})

	case CmdWorkspaceList: // 工作区清单（桌面左栏 + 手机共用；见 workspace_registry.go）
		m.resp(c, true, "", map[string]any{"workspaces": m.workspaceEntries()})

	case CmdWorkspaceAdd: // 手机端添加工作区（输入绝对路径；P1 改为让桌面弹选择器）
		entry, err := m.workspaceAdd(str(c.Payload, "path"))
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"workspace": entry, "workspaces": m.workspaceEntries()})

	case CmdWorkspaceRemove:
		ok := m.workspaceRemove(str(c.Payload, "path"))
		m.resp(c, true, "", map[string]any{"removed": ok, "workspaces": m.workspaceEntries()})

	case CmdWorkspaceUpdate: // 重命名 / 置顶工作区（手机端与桌面共用同一份清单）
		path := str(c.Payload, "path")
		var title *string
		if v, ok := c.Payload["title"]; ok {
			t := ""
			if sv, isStr := v.(string); isStr {
				t = strings.TrimSpace(sv)
			}
			title = &t
		}
		var pinned *bool
		if v, ok := c.Payload["pinned"]; ok {
			b := boolVal(v)
			pinned = &b
		}
		entry, ok := m.workspaceUpdate(path, title, pinned)
		if !ok {
			m.resp(c, false, "工作区不存在", nil)
			return
		}
		m.resp(c, true, "", map[string]any{"workspace": entry, "workspaces": m.workspaceEntries()})

	case CmdPluginProjectsList: // 插件虚拟 Project 清单（surface 注册表 ∪ 有历史会话的插件目录）
		m.resp(c, true, "", map[string]any{"projects": m.pluginProjectsData()})

	case CmdWorkspaceSync: // 渲染进程首次迁移：把 localStorage 里的项目列表灌进来（只增不减）
		// 含插件虚拟路径 → 整批拒绝（09 §4.4 第 2 条；sync 不校验目录，必须显式拦）。
		list, err := m.workspaceSync(strSlice(c.Payload, "paths"))
		if err != nil {
			m.respCode(c, false, err.Error(), "workspace_invalid", map[string]any{"workspaces": list})
			return
		}
		m.resp(c, true, "", map[string]any{"workspaces": list})

	case CmdWorkspacePick: // 手机请求桌面弹目录选择器（结果异步经事件回传）
		if m.wsPick == nil {
			m.wsPick = newWorkspacePickTable()
		}
		id := m.wsPick.begin(time.Now())
		m.emitApp(map[string]any{
			"event_type": "workspace_pick_request",
			"request_id": id,
			"timestamp":  time.Now().UnixMilli(),
		})
		m.resp(c, true, "", map[string]any{"request_id": id})

	case CmdWorkspacePickResult: // Electron 回填（桌面主进程；手机白名单外）
		if m.wsPick == nil || !m.wsPick.consume(str(c.Payload, "request_id"), time.Now()) {
			m.resp(c, false, "请求已过期或不存在", nil)
			return
		}
		rid := str(c.Payload, "request_id")
		path := str(c.Payload, "path")
		if path == "" {
			m.emitApp(map[string]any{"event_type": "workspace_pick_canceled", "request_id": rid})
			m.resp(c, true, "", nil)
			return
		}
		entry, err := m.workspaceAdd(path)
		if err != nil {
			m.emitApp(map[string]any{"event_type": "workspace_pick_canceled", "request_id": rid, "error": err.Error()})
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.emitApp(map[string]any{
			"event_type": "workspace_picked",
			"request_id": rid,
			"workspace":  entry,
			"workspaces": m.workspaceEntries(),
		})
		m.resp(c, true, "", nil)

	case CmdMobileStatus: // 手机连接面板：端口 / 配对码 / 已配对设备
		if m.mobile == nil {
			m.resp(c, true, "", map[string]any{"enabled": false})
			return
		}
		m.resp(c, true, "", m.mobile.status())

	case CmdMobileSetListen: // 切换监听范围：回环 ↔ 局域网（手机不能调，白名单外）
		if m.mobile == nil {
			m.resp(c, false, "手机端未启用", nil)
			return
		}
		if err := m.mobile.setLan(boolVal(c.Payload["lan"])); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", m.mobile.status())

	case CmdMobileRevoke: // 撤销一台手机（丢失/换机）
		if m.mobile == nil {
			m.resp(c, false, "手机端未启用", nil)
			return
		}
		ok := m.mobile.pair.revoke(str(c.Payload, "device_id"))
		m.resp(c, true, "", map[string]any{"revoked": ok})

	case "list":
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		m.resp(c, true, "", map[string]any{"sessions": m.listSessions(ws)})

	case "metrics": // 全局聚合指标（不要求 session_id；payload: from/to/project 可选过滤）
		// 注意不用 payload.workspace 做过滤：send() 会给所有命令注入活跃 workspace，
		// 用它过滤会把看板锁死到当前项目。过滤用独立 key `project`（前端显式传）。
		q := MetricsQuery{Workspace: str(c.Payload, "project")}
		if f := str(c.Payload, "from"); f != "" {
			if t, err := time.Parse("2006-01-02", f); err == nil {
				q.From = &t
			}
		}
		if t := str(c.Payload, "to"); t != "" {
			if t, err := time.Parse("2006-01-02", t); err == nil {
				q.To = &t
			}
		}
		rep, err := m.metrics.Aggregate(q)
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"report": rep, "voice": m.voiceMetrics.snapshot()})

	case "refresh_prices": // 实时价源补价（不需 session_id；payload: provider?/source?/overwrite?）
		// 内置价表是编译期快照（go:embed），网关新模型/改价不发版就是 0 成本 ——
		// 本命令拉实时价目补「当前无价」的已配置模型（详见 price_refresh.go）。
		m.refreshPrices(c)

	case "trace": // 历史执行链路投影（链路 tab 数据源；见 trace.go）
		// 不带 id → 摘要列表（~150 B/条）；带 id → 该 trace 的完整 span 列表。
		// 数据源 = 事件日志（零新增存储），无日志 → 空列表（前端回退现有渲染）。
		limit := 0
		if v, ok := c.Payload["limit"].(float64); ok {
			limit = int(v)
		}
		// latest=1：列表请求顺带回最新一条 trace 的详情（前端刷新兜底，见 trace.go）
		wantLatest := c.Payload["latest"] == float64(1) || c.Payload["latest"] == true
		m.resp(c, true, "", m.traceData(ws, sid, str(c.Payload, "run_id"), limit, wantLatest))

	case "new_session":
		// 恢复会话用 id（历史协议）；兼容只传 session_id 的客户端（手机端早期版本
		// 传错字段时会被当成"新建"，用户每点一次历史会话就多一个 New Chat）。
		id := str(c.Payload, "id")
		if id == "" {
			id = str(c.Payload, "session_id")
		}
		// 产物会话（P1.5）：它的运行时不在 m.workspaces 里，调用方（渲染层/手机）通常
		// 只知道 session id —— 按 id 就能定出它的工作区（产物根），不该要求它知道路径。
		if ws == "" && id != "" {
			if bs := m.platformSessionByID(id); bs != nil {
				ws = bs.workspace
			}
		}
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		if id == "" {
			id = m.genID()
		}
		// 前端显式携带 Provider（2026-09：新建会话归属以 UI 选择的 Provider 为准，
		// 不再依赖全局 active 猜测——多 Provider 同名模型时避免会话发到错误 Provider）。
		newProv := str(c.Payload, "provider")
		if newProv != "" && m.provCfg.providerName() != newProv {
			m.provCfg.setActive(newProv)
		}
		// 区分进程内复用（后台任务仍真实运行）与磁盘冷恢复。客户端快照只能在冷恢复时
		// 收敛残留 running 状态；warm session 必须保留 agent/tool/task 的运行态。
		wasLive := id != "" && m.get(ws, id) != nil
		// restore 协议标识（问题四）：renderer 据此丢弃陈旧响应（迟到的旧 new_session
		// 响应不得覆盖新会话）。缺失（旧 renderer）时前端回退请求 id 校验。
		restoreID := str(c.Payload, "restore_id")
		attempt := int64(0)
		if a, ok := c.Payload["attempt"].(float64); ok {
			attempt = int64(a)
		}
		// 插件虚拟 Project：createOpts 会硬拒绝（09 §4.4 第 1 条），这里走显式入口。
		var bs *bridgeSession
		var err error
		if isPluginHomePath(ws) {
			bs, err = m.createPluginSession(ws, id, "")
		} else {
			bs, err = m.create(ws, id, "") // 进程内已存在 → 复用；新从磁盘载入 → 恢复有效上下文
		}
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		respData := map[string]any{
			"session_id": id,
			// owner path 的回执源（09 §4.5）：前端据此把 sid 的归属钉在这个 workspace 上，
			// 之后 send() 不需再猜（虚拟 Project 与项目会话同形，多一个字段不影响旧前端）。
			"workspace": ws,
			"sessions":  m.listSessions(ws),
			"todos":     bs.s.TodoItems(), // 恢复会话时带当前待办（宿主 TODO 面板）
			"live":      wasLive,          // true=进程内复用，后台运行态仍有效；false=磁盘冷恢复
		}
		// 当前轮已产出、但还没进 blocks 的文本：中途打开会话或 WS 重连时，
		// 手机靠它把「正在流的那一轮」补上（blocks 只到上一个轮次边界）。
		if liveText, liveThink := bs.liveSnapshot(); liveText != "" || liveThink != "" {
			respData["live_text"] = liveText
			respData["live_thinking"] = liveThink
			respData["live_running"] = bs.running.Load()
		}
		if restoreID != "" {
			respData["restore_id"] = restoreID // 回显：前端按 会话+请求+attempt 校验
		}
		if attempt > 0 {
			respData["attempt"] = attempt
		}
		// checkpoint-first 恢复（目标主路径）：优先用进程内 reducer 快照直接 hydrate，
		// 不再扫描 raw events。冷恢复（wasLive=false）从磁盘 record hydrate reducer；
		// warm（wasLive=true，进程内已有）直接用内存 reducer 快照（秒出，不扫 events）。
		// 仅当 reducer 无内容（新会话/无 record/旧数据）才回退 legacy 分支。
		if bs.coord != nil {
			// 快路径：本进程刚提交过，三个标量在内存里，无需碰磁盘。
			// 慢路径（进程刚启动/尚未提交）：只读 record 头部元数据。
			//
			// 原实现调 Load 整条 record（线上 24~128MB）再 parseCheckpoint，
			// 却只用 Rec.Revision/ReducerSeq/ClearGeneration 三个标量 ——
			// payload 解析完即丢弃（返回给 UI 的视图来自下面的 reducer.Marshal）。
			// 实测：636ms(全量 Load) → 202ms(读头部) → ~0ms(内存命中)。
			meta, metaOK := bs.coord.Metadata()
			// noRecord 严格区分「确实没有 record」与「record 存在但不可用」：
			// 只有前者允许走懒迁移（迁移会重放 events 并**覆盖** record）。
			// 原实现用 Load 成功与否二分：Load 失败（含 checksum/结构损坏）才迁移；
			// Load 成功但 payload 不可解析时**不动磁盘**、回退 legacy 快照。
			// 元数据路径必须保留这条边界，否则一个损坏的 record 会被「迁移」覆盖，
			// 把尚可恢复的数据毁掉（V2 P1-PERSIST-03 的同一条红线）。
			noRecord := false
			if !metaOK {
				loaded, lerr := bs.coord.MetadataFromStore(context.Background())
				switch {
				case lerr == nil:
					meta, metaOK = loaded, true
				case errors.Is(lerr, session.ErrRecordNotFound):
					noRecord = true // 真没有 record → 允许懒迁移
				default:
					// 存在但不可用：不迁移、不覆盖，落到下面的 legacy 分支。
				}
			}
			// 损坏自愈**优先于**「按元数据回 checkpoint」：record 读不出来时 create 的
			// reducer 是空的，而元数据只读头部（永远成功）—— 直接按元数据回，就是一份
			// 0 块视图，用户看到「刷新后会话和左栏子智能体全没了」（2026-10-21 事故）。
			// 救不回来（没有事件日志/重放失败）时把 metaOK 打掉，落到下方的快照重放分支，
			// 同样不会回空视图；本进程内已存在的会话（wasLive）不走这条路。
			if metaOK && bs.recordCorrupt {
				if !wasLive && bs.migrateLegacyToCheckpoint() {
					if m2, merr2 := bs.coord.MetadataFromStore(context.Background()); merr2 == nil {
						meta = m2
					}
				} else {
					metaOK = false
				}
			}
			// blocks_limit（payload，可选）：只返回最近 N 个 block，其余按需分页。
			//
			// 为什么默认关闭：旧 UI 拿到的是完整 blocks，**没有「加载更早」入口**，
			// 一旦默认截断就会「历史消息看不到」——正是用户明确的红线。
			// 因此只有 UI 显式传 blocks_limit 才走截断投影，并把游标一并带回。
			//
			// 实测（2026-10-20，22269 块）：全量 Marshal 138ms / 67MB；
			// 尾部 200 块只需序列化 200 块，传输量降到 KB 级。
			tailLimit := int(floatNum(c.Payload, "blocks_limit", 0))

			// respondView 用「尾部投影优先」的规则回 checkpoint。
			//
			// 抽出来是为了让**自愈路径**和正常路径走同一套投影：刚修好的长会话
			// （实测 2500+ 块）若一次吐全量，等于把分页优化在最需要它的时刻关掉 ——
			// 而窗口外的子智能体卡片也必须照常由 agents 字段带回（否则树又空了）。
			respondView := func(rev, seq, gen uint64) bool {
				if tailLimit > 0 {
					if pv, merr := bs.reducer.MarshalTail(tailLimit); merr == nil {
						respData["restored"] = "checkpoint"
						respData["checkpoint_version"] = checkpointSchemaVersion
						respData["revision"] = rev
						respData["reducer_seq"] = seq
						respData["clear_generation"] = gen
						respData["degraded"] = bs.reducer.IsDegraded()
						respData["view_checkpoint"] = json.RawMessage(pv.View)
						// 游标与总量：UI 据此显示「加载更早」并按 blocks_cursor 翻页。
						respData["blocks_cursor"] = pv.Cursor
						respData["blocks_total"] = pv.Total
						respData["blocks_has_more"] = pv.HasMore
						// 窗口外的子智能体/任务卡片（树的数据源，见 PartialView.Agents）。
						// 与 blocks 分开带：它们不进对话流（那是历史里的卡片，混进
						// 首屏会让会话开头凭空多几张旧卡），只供左栏树 + 打开子会话。
						if len(pv.Agents) > 0 {
							if raw, aerr := json.Marshal(pv.Agents); aerr == nil {
								respData["agents"] = json.RawMessage(raw)
							}
						}
						m.resp(c, true, "", respData)
						return true
					}
				}
				if viewRaw, merr := bs.reducer.Marshal(); merr == nil {
					respData["restored"] = "checkpoint"
					respData["checkpoint_version"] = checkpointSchemaVersion
					respData["revision"] = rev
					respData["reducer_seq"] = seq
					respData["clear_generation"] = gen
					respData["degraded"] = bs.reducer.IsDegraded()
					respData["view_checkpoint"] = json.RawMessage(viewRaw)
					respData["blocks_total"] = bs.reducer.BlockCount()
					m.resp(c, true, "", respData)
					return true
				}
				return false
			}
			if metaOK {
				// 进程内 reducer 已 hydrate（create 时 Restore + NormalizeForRestore）；
				// 响应使用同一归一化快照，保证响应与进程内状态一致。
				if respondView(meta.Revision, meta.ReducerSeq, meta.ClearGeneration) {
					return
				}
			} else if noRecord || bs.recordCorrupt {
				// 无 record / record 读不出来：懒迁移——读 events 重放生成 checkpoint。
				// 同步完成（首次一次性成本），成功后响应 checkpoint；失败回退 legacy。
				//
				// recordCorrupt 分支是**自愈**：block store 计数对不上（块集合变小后索引
				// 残留，见 session/block_store.go 的 pruneTo）会让整条 record 不可读。
				// 若在这里当作空会话返回，UI 拿到 0 块 checkpoint —— 用户看到「刷新后
				// 会话和左栏子智能体全没了」。事件日志是完整的历史源：重放一遍既能救回
				// 视图，也能重写一份自洽的 record。
				if !wasLive && bs.migrateLegacyToCheckpoint() {
					if rec2, rerr2 := bs.coord.Load(context.Background()); rerr2 == nil {
						if respondView(rec2.Revision, rec2.ReducerSeq, rec2.ClearGeneration) {
							return
						}
					}
				}
			}
		}
		// 有事件日志 → 聚合为单行 command_response 内的有序快照（替代逐行重放：
		// 前端单次同步遍历事件数组重建视图，避免 stdout 洪峰与逐行驱动状态）。
		// 无日志（新会话/旧会话）降级 messages 文本；两者皆空 → 空视图（新会话）。
		if snap, ok := m.buildSnapshot(ws, id); ok {
			respData["restored"] = "snapshot"
			respData["snapshot"] = snap
		} else if msgs := restoredMessages(bs.s); len(msgs) > 0 {
			respData["restored"] = "messages"
			respData["messages"] = msgs
		}
		m.resp(c, true, "", respData)

	case CmdAsk:
		// 插件停用/卸载后前置拒绝（09 §4.2）：run 一旦跑起来，读全局 MCP/技能到一半
		// 才发现插件已停用，用户看到的是「发了消息没反应」。code=denied（§4.2 的用词），
		// data.reason 给封闭集合 plugin_disabled / plugin_uninstalled。
		if reason := m.pluginAskDenyReason(ws); reason != "" {
			m.respCode(c, false, "插件已停用或卸载，不能发起对话", "denied", map[string]any{"reason": reason})
			return
		}
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		rawText := str(c.Payload, "text")
		if err := bs.s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: rawText})); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		bs.lastActive.Store(time.Now().UnixMilli()) // 用户输入 → 更新最近活跃
		bs.wakeRun()
		m.maybeGenSessionTitle(ws, bs, rawText) // 首次用户输入 → 异步生成 AI 标题（用原文，别把 <selection> 当标题）
		m.resp(c, true, "", nil)

	case CmdAskBatch:
		// 插件停用/卸载后前置拒绝：与 CmdAsk 同一条闸门（ask_batch 是同一个能力，
		// 手机端与暂存队列都走它 —— 只拦 ask 等于留了一条旁路）。
		if reason := m.pluginAskDenyReason(ws); reason != "" {
			m.respCode(c, false, "插件已停用或卸载，不能发起对话", "denied", map[string]any{"reason": reason})
			return
		}
		// 批量推送用户输入（客户端暂存队列一次性推送）。每条输入是一条 user 消息，
		// 消息 = 内容块数组（对齐 core.Content：text / image，图文可混排，可携带文件/图片附件）。
		// 逐条经 Session.Ask 入 inbox —— 下一轮 takeBatch / 插话 Poll 一起成批消费，
		// 并以 UserInputsConsumed 事件确认（前端据此把多条输入移入对话页）。
		// payload: { "messages": [ { "content": [ {"type":"text","content":"..."} | {"type":"image","content":"data:...","mime_type":"..."} ] }, ... ] }
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		rawMsgs, ok := c.Payload["messages"].([]any)
		if !ok {
			m.resp(c, false, "messages must be an array", nil)
			return
		}
		sent := 0
		var firstText string
		for mi, it := range rawMsgs {
			mObj, ok := it.(map[string]any)
			if !ok {
				continue
			}
			rawBlocks, _ := mObj["content"].([]any)
			var blocks []core.Content
			for _, b := range rawBlocks {
				bm, ok := b.(map[string]any)
				if !ok {
					continue
				}
				blocks = append(blocks, core.Content{
					Type:     str(bm, "type"),
					Content:  str(bm, "content"),
					MimeType: str(bm, "mime_type"),
				})
			}
			// 用户贴的图登记进媒体库（P2 图生图）：挂 Ref/Placeholder/Wire（保留 Content），
			// 模型才能在 image_gen 的 reference 里用 med_<id> 指向它（见 media.go）。
			importUserImageBlocks(blocks)
			// 图片体积闸门（P0）：单条消息的图片总量必须留在 stdin 单行上限内，
			// 否则整批 ask_batch 会被「command line too long」拒绝——那条错误
			// 用户完全无法行动（不知道是图太大还是消息太多）。此处按条精确报错 + 专属
			// code（前端据 code 提示「图片过大，请压缩后重发」并保留该条待发送）。
			if over, detail := imageBudgetExceeded(blocks, maxImageBlockBytes); over {
				m.respCode(c, false, fmt.Sprintf(
					"message %d: images total %s, exceeds the per-message limit %s; compress or remove images and resend",
					mi+1, humanBytes(detail), humanBytes(maxImageBlockBytes)),
					"image_too_large", map[string]any{"message_index": mi})
				return
			}
			// 空消息（无内容块 / 全是纯空文本）跳过：与单条 ask 的空文本语义一致
			if len(blocks) == 0 || isEmptyContent(blocks) {
				continue
			}
			if err := bs.s.Ask(context.Background(), core.NewUserMessage(blocks...)); err != nil {
				m.resp(c, false, err.Error(), nil)
				return
			}
			if firstText == "" {
				firstText = firstTextOf(blocks) // 首条有效文本（AI 标题输入）
			}
			sent++
		}
		if sent > 0 {
			bs.lastActive.Store(time.Now().UnixMilli()) // 有实际输入 → 更新最近活跃
			bs.wakeRun()
			m.maybeGenSessionTitle(ws, bs, firstText) // 首次用户输入 → 异步生成 AI 标题
			m.resp(c, true, "", nil)
			return
		}
		// sent==0（全部被跳过：payload 形状不识别 / 纯空消息）必须显式失败——
		// 假成功会让客户端把消息标成「已推送」且不可编辑，消息从此滞留暂存队列
		// 无任何消费路径（问题十死局形态之一）。
		m.resp(c, false, "no valid messages in ask_batch payload (all skipped)", nil)

	case CmdInterrupt:
		bs := m.get(ws, sid)
		if bs == nil {
			// 路由兜底（2026-08-17 修复）：session_id/workspace 失配时绝不能静默 no-op——
			// 否则用户点「停止」无效果、LLM 一路流式输出到结束（线上实证：多会长 run
			// 全部 finish_reason=stop 自然结束、无一条 abort）。兜底中断该工作区全部
			// 会话（Session.Interrupt 幂等：无运行中 run 时无事发生）。响应 ok=true
			//（请求已处理），interrupted=中断的会话数，error 仅信息性提示。
			n := m.interruptAllIn(ws)
			// 响应带 code=interrupt_fallback：前端可区分「精确中断」与「兜底全停」
			//（错误/过期 session_id 时的安全兜底，V2 #5：不静默 no-op 也不误伤）。
			m.respCode(c, true, fmt.Sprintf("session %q not found; interrupted %d running session(s) in workspace", sid, n), "interrupt_fallback", map[string]any{"interrupted": n, "fallback": true})
			return
		}
		// 硬停（2026-08-17）：只 abort 当前 run，不入队"请停止"消息、不开新 run ——
		// 此前软停语义下模型把中断消息当普通输入继续执行工具（事件日志实证），
		// 用户看到"点了停止还在输出"。中断后会话 idle，下一条用户输入才恢复。
		bs.s.Interrupt()
		// 用户「停止」= 只 abort 当前主 run。后台异步任务（agent_spawn 派生的子 agent、
		// promoted 的后台工具任务）设计上脱离主 run 存活，**不受主停止影响**——这是
		// 无条件规则，没有开关可翻转（2026-08-30 用户决策：停止对话不影响异步任务）；
		// 停单个任务只走 interrupt_task / agent_interrupt 按 taskId 精确中断，与对话页/
		// 右栏任务卡同一入口。
		bs.wakeRun() // 保险：run loop 若正阻塞在 Run 入口的 takeBatch 之外，唤醒后自然退出
		m.resp(c, true, "", nil)

	case CmdInterruptTask:
		// 按 taskId 精确中断异步任务（右侧任务栏「停止」）：Session 统一路由
		// task-* → 子 agent 注册表；tooltask-* → 工具批控制器（promoted 长工具）。
		// 只影响该任务自身（取消其执行 ctx），不中断主会话、不影响其他任务。
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		taskID := str(c.Payload, "task_id")
		if err := bs.s.InterruptTask(taskID); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"task_id": taskID})

	case CmdBlocksPage:
		// 主对话历史分页（UI「加载更早」）。
		//
		// 数据来源是**进程内 reducer**：打开会话时若带了 blocks_limit，UI 只拿到
		// 最近一屏 + blocks_cursor；更早的从这里按 before_id 向前取。
		//
		// 为什么走进程内而不是磁盘：reducer 已经持有全部 block（Restore 过），
		// 且 blockBytes 缓存让「同一块只序列化一次」。磁盘 sidecar 分页
		// （session.ReadPage）留给「不开会话也能读历史」的场景。
		//
		// 游标语义：before_id==0 → 最新一页；否则取 id < before_id 的最后一页。
		// 幂等：同一游标重复请求返回同一批块，UI 重试不会重复插入。
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		beforeID := uint64(0)
		if v := floatNum(c.Payload, "before_id", 0); v > 0 {
			beforeID = uint64(v)
		}
		limit := int(floatNum(c.Payload, "limit", 50))
		if limit <= 0 {
			limit = 50
		}
		if limit > 500 {
			limit = 500 // 单页上限：防止一次拉爆 stdout
		}
		blocks, nextCursor, hasMore, total, berr := bs.reducer.ReadBlockPage(beforeID, limit)
		if berr != nil {
			m.resp(c, false, berr.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{
			"blocks":   blocks,
			"cursor":   nextCursor, // 下一页的 before_id（0 = 没有更早的了）
			"has_more": hasMore,
			"total":    total,
		})

	case CmdAgentHistory:
		// 子智能体完整历史分页（agent 卡片「加载更早记录」）。
		//
		// 安全边界：只读当前会话自己目录下的 agents/<taskId>.jsonl，taskId 经
		// subagent.ValidTaskID 校验（拒路径穿越），workspace/sid 都会拼进路径并被
		// 校验 —— 与 journalPathFor 同一套约束，不额外放宽。
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		taskID := str(c.Payload, "task_id")
		if taskID == "" {
			m.respCode(c, false, "task_id 为空", "invalid_argument", nil)
			return
		}
		// 会话子树根跟着 runtime 走（插件虚拟 Project 的 journal 在 plugin-sessions/<id>/sessions）。
		agentHistRoot := wsSessionsDir(bs.workspace)
		if bs.runtime != nil {
			agentHistRoot = bs.runtime.sessionsRoot()
		}
		path, perr := journalPathFor(agentHistRoot, bs.id, taskID)
		if perr != nil {
			m.respCode(c, false, perr.Error(), "invalid_argument", nil)
			return
		}
		offset, limit := 0, defaultAgentHistoryPage
		if v, ok := c.Payload["offset"]; ok {
			offset = int(toInt64(v))
		}
		if v, ok := c.Payload["limit"]; ok {
			limit = int(toInt64(v))
		}
		page, herr := readAgentHistoryPage(path, offset, limit)
		if herr != nil {
			// 无 journal（任务太老/未落盘）不是错误：返回空页让 UI 显示「无更早记录」。
			if os.IsNotExist(herr) {
				m.resp(c, true, "", map[string]any{
					"entries": []agentHistoryEntry{}, "total": 0,
					"offset": offset, "limit": limit, "has_more": false,
				})
				return
			}
			m.resp(c, false, herr.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{
			"entries":  page.Entries,
			"total":    page.Total,
			"offset":   page.Offset,
			"limit":    page.Limit,
			"has_more": page.HasMore,
		})

	case CmdApprove:
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		toolID := str(c.Payload, "id")
		approve := boolVal(c.Payload["approve"])
		if err := bs.s.Approve(toolID, approve); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", nil)

	case "agent_send": // 用户直接对某个子智能体说话（子会话视图的输入框）
		//
		// 与模型的 agent_send 工具同一条通道（Registry.Send → Task.inbox）：子智能体是
		// 独立上下文，用户「让它改一下」和模型再派它一次不是同一件事。
		// 运行中直接投；已结束则**自动原地续跑**再投（用户不需要先手动恢复）——
		// 这句话作为普通 inbox 消息在续跑第一次 Poll 前送达，前端照常收到
		// AgentUserMessage 并出队。未知 id / 无 checkpoint 仍明确报错。
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		reg := bs.s.Registry()
		if reg == nil {
			m.respCode(c, false, "subagent registry unavailable", "no_registry", nil)
			return
		}
		taskID := str(c.Payload, "task_id")
		text := str(c.Payload, "text")
		if taskID == "" || text == "" {
			m.respCode(c, false, "task_id and text are required", "bad_request", nil)
			return
		}
		if err := reg.Send(taskID, text); err != nil {
			if errors.Is(err, subagent.ErrTaskFinished) && bs.resumeTask != nil {
				ctx := bs.ctx
				if ctx == nil {
					ctx = context.Background()
				}
				resumedID, rerr := bs.resumeTask(ctx, taskID, text)
				if rerr != nil {
					m.respCode(c, false, rerr.Error(), "resume_failed", nil)
					return
				}
				m.resp(c, true, "", map[string]any{"resumed": true, "task_id": resumedID})
				return
			}
			// ErrTaskFinished（本会话没有 resume 入口）/ ErrTaskInboxFull / 未知任务：
			// 原样回传，前端据此给不同的说法。
			m.respCode(c, false, err.Error(), sendErrCode(err), nil)
			return
		}
		m.resp(c, true, "", nil)

	case "promote_task": // 把运行中的工具调用摘离为后台任务（主 loop 立即拿占位继续；后台完成自动回传）
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		taskID := str(c.Payload, "task_id")
		if err := bs.s.PromoteTask(taskID); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", nil)

	case "answer_question": // 用户回答 ask_user 提问批次（batch_id 为 AskUserQuestion 事件携带的锚）
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		batchID := str(c.Payload, "batch_id")
		var answers []events.QuestionAnswer
		if raw, ok := c.Payload["answers"].([]any); ok {
			for _, it := range raw {
				item, ok := it.(map[string]any)
				if !ok {
					continue
				}
				// 两个回答通道并存（docs/agentic-ui/10-protocol.md §3.3）：answer 是 v1 的
				// 纯文本，value 是结构化回答（如 {"option":"b"}）。两者都校验上限，超限
				// **明确报错**而不是截断——截断后模型会收到一段谁也没写过的答案。
				answer := str(item, "answer")
				if len(answer) > events.MaxQuestionAnswerBytes {
					m.respCode(c, false, fmt.Sprintf("answer for question %q is too large (%d bytes, max %d) — send a shorter text, or a structured value",
						str(item, "question_id"), len(answer), events.MaxQuestionAnswerBytes), "answer_too_large", nil)
					return
				}
				var value json.RawMessage
				if v, ok := item["value"]; ok && v != nil {
					// value 必须是对象：数组/标量会让渲染层与工具对不上形状（协议 §2 的 value 表）。
					if _, isObj := v.(map[string]any); !isObj {
						m.respCode(c, false, fmt.Sprintf("value for question %q must be a JSON object (e.g. {\"option\":\"b\"})", str(item, "question_id")), "value_invalid", nil)
						return
					}
					// 序列化口径与前端 JSON.stringify 一致：不转义 HTML（\u003c 会让同一份
					// value 在两端量出不同大小），也不带 Encoder 补的那个换行。
					var buf bytes.Buffer
					enc := json.NewEncoder(&buf)
					enc.SetEscapeHTML(false)
					if err := enc.Encode(v); err != nil {
						m.respCode(c, false, fmt.Sprintf("value for question %q is not serializable: %v", str(item, "question_id"), err), "value_invalid", nil)
						return
					}
					b := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
					if len(b) > events.MaxQuestionValueBytes {
						m.respCode(c, false, fmt.Sprintf("value for question %q is too large (%d bytes, max %d) — send the selection itself, not the rendered content",
							str(item, "question_id"), len(b), events.MaxQuestionValueBytes), "value_too_large", nil)
						return
					}
					value = b
				}
				answers = append(answers, events.QuestionAnswer{QuestionId: str(item, "question_id"), Answer: answer, Value: value})
			}
		}
		if err := bs.s.AnswerQuestions(batchID, answers); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		bs.lastActive.Store(time.Now().UnixMilli()) // 用户作答 → 更新最近活跃
		m.resp(c, true, "", nil)

	case CmdCompact:
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		if err := bs.s.Command(context.Background(), "compact", ""); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		bs.wakeRun()
		m.resp(c, true, "", nil)

	case CmdSwitchMode:
		// 模式是**会话属性**，必须与 UI 芯片实时一致（见 session_mode.go）。
		// 未知/空串不再静默退化成 normal 语义：那等于"审批全免 + 沙箱照旧"，
		// 一个 UI 上不存在、用户也无法察觉的状态。
		name := str(c.Payload, "mode")
		mode, ok := parseModeChecked(name)
		if !ok {
			m.respCode(c, false, "unknown mode "+fmt.Sprintf("%q", name)+"（可选 auto / hitl / full-access）", "invalid_mode", nil)
			return
		}
		// 先记住：会话未物化 ⇒ 它是物化初值；已物化 ⇒ 保证被淘汰重建后模式不退回 auto。
		m.sessionConfigStore.set(ws, sid, func(cfg *sessionConfig) { cfg.mode = mode })
		if bs := m.get(ws, sid); bs != nil {
			bs.mode = mode
			bs.s.SetMode(mode) // 快照语义：下一次 Run 生效；命令级看 bs.mode（沙箱后端每次 Run 重选）
		}
		m.resp(c, true, "", map[string]any{"mode": modeName(mode)})

	case CmdSwitchEffort:
		eff := str(c.Payload, "effort")
		if eff == "" {
			m.resp(c, false, "effort 为空", nil)
			return
		}
		// 与 switch_mode 同一套「会话属性」语义：先记住（未物化会话物化即生效），
		// 再对已物化会话立即写进 loop（下一次 LLM 请求生效）。
		m.sessionConfigStore.set(ws, sid, func(cfg *sessionConfig) { cfg.effort = eff })
		bs := m.get(ws, sid)
		if bs == nil {
			m.resp(c, true, "", map[string]any{"effort": eff, "pending": true})
			return
		}
		bs.loop.SetReasoningEffort(provider.ReasoningEffortLevel(eff)) // 下一次 LLM 请求生效
		bs.editModelCfg("", "", eff)
		// 子 agent 追随主 loop（2026-09 决策）：共享 spawn/explore loop 就地同步，
		// 之后派生的文件化 subagent 由工厂读新档位（见 subagentEffortRef）。
		if bs.subagentEffort != nil {
			bs.subagentEffort.set(provider.ReasoningEffortLevel(eff))
		}
		m.resp(c, true, "", map[string]any{"effort": eff})

	case CmdSwitchServiceTier:
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		tier := strings.TrimSpace(str(c.Payload, "service_tier"))
		prov, model, _ := bs.modelCfg()
		reg := m.provCfg.registry
		if reg == nil {
			reg = provider.NewRegistry()
		}
		allowed := reg.ServiceTiersFor(prov, model)
		if len(allowed) == 0 {
			allowed = m.provCfg.compatServiceTiers(prov)
		}
		if tier != "" {
			if len(allowed) == 0 {
				m.respCode(c, false,
					"该模型/端点未声明支持服务档位（service_tier）：可在 Provider 兼容项里声明 service_tiers 后重试",
					"service_tier_unsupported", nil)
				return
			}
			matched := ""
			for _, a := range allowed {
				if strings.EqualFold(strings.TrimSpace(a), tier) {
					matched = strings.TrimSpace(a)
					break
				}
			}
			if matched == "" {
				m.respCode(c, false,
					fmt.Sprintf("档位 %q 不在该模型的可选值（%s）里", tier, strings.Join(allowed, "/")),
					"service_tier_invalid", nil)
				return
			}
			tier = matched
		}
		bs.setServiceTier(tier) // "" = 清除（回默认档，不发字段）
		m.resp(c, true, "", map[string]any{"service_tier": tier, "allowed": allowed})

	case CmdSwitchPersona:
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		name := str(c.Payload, "persona")
		if _, ok := profiles[name]; !ok {
			m.respCode(c, false, "unknown persona: "+name, "unknown_persona", nil)
			return
		}
		// 重建 loop（新提示词/工具集）；保留当前 effort/model 与历史
		bs.persona = name
		m.rebuildLoop(bs)
		m.resp(c, true, "", map[string]any{"persona": name})

	case CmdSwitchModel:
		bs := m.get(ws, sid)
		if bs == nil {
			// 模型切换要落到 loop（压缩器/工具集/窗口都随它重建），没有会话对象就无处可落 ——
			// 与模式/强度不同，这里**不能**只记一个初值（模型还牵扯 provider 归属与窗口解析）。
			// 前端在会话物化后会重发（applySessionPrefs 在 new_session 回执里发），所以这里
			// 只回可识别错误码，不提示用户（见 useAppStore 的 switch_model 分支）。
			m.respCode(c, false, "session not yet materialized: model switch applies after the session is opened", "session_not_found", nil)
			return
		}
		name := str(c.Payload, "model")
		// 模型可来自任意已配置 Provider（对话窗口的模型列表不受「活跃 Provider」限制）：
		// 1) payload 显式 provider 优先（前端跨 Provider 选中时连带切）；
		// 2) 否则在所有 Provider 的模型表里按名解析（providerForModel），自动以该 Provider 为准。
		prov := str(c.Payload, "provider")
		if prov != "" && !m.provCfg.hasModelIn(prov, name) {
			// 显式 provider 下暂时查无此模型：先重载 settings.json（用户刚 add provider /
			// 拉模型列表落盘，bridge 内存可能滞后于落盘），再查一次。
			m.provCfg.loadSettings()
			m.provCfg.syncRegistry()
			if !m.provCfg.hasModelIn(prov, name) {
				// 本地 vLLM/Ollama 等端点可能还没拉模型表：只要 provider 有 base URL/key
				// 且模型表为空，就允许显式指定模型（否则「能建 provider 不能用」）。
				// 表非空仍严格拒绝，绝不静默回退按名全局解析（字母序会把 zhipu 的
				// glm-5.3-flash 猜成 opencode → 请求打到错误 Provider 401/429，2026-09）。
				if !m.provCfg.allowUnlistedModel(prov) {
					m.respCode(c, false, "provider "+prov+" has no model "+name, "unknown_model", nil)
					return
				}
			}
		}
		// 显式 provider（前端跨 Provider 分组选中模型连带切）→ 会话归属以用户选择为准，
		// 置 providerExplicit 防 rebuildAll 字母序改写（2026-09：多 Provider 同名模型
		// 如 glm-5.3-flash 存在于 opencode+zhipu，不能按字母序猜归属）。
		if prov == "" {
			prov = m.provCfg.providerForModel(name)
		}
		if prov == "" {
			m.respCode(c, false, "unknown model: "+name, "unknown_model", nil)
			return
		}
		// Hub 会话（persona=hub）用**显式 provider** 装配 loop：`applyHubSessionLoop`
		// 用 bs.provider/model，window/maxTokens 也接受显式 provider。切 Hub 模型
		// 绝不能改全局 active / lastModel —— 那会让「新建工作区会话」跟着换 provider
		//（P1-10 评审 B6 实测：Hub 切 gpt-5 后新项目会话变成 openai）。
		isHub := bs.persona == "hub" || bs.hubEngine != nil
		if !isHub {
			// 目标 Provider ≠ 当前活跃 → 自动把活跃 Provider 切到该模型所属 Provider
			//（模型窗口/输出上限/压缩器都按它解析），无需依赖前端 set_provider 时序。
			if prov != m.provCfg.providerName() {
				m.provCfg.setActive(prov)
			}
			// model/provider/max_tokens/contextWindow 一起切：窗口与输出上限按目标模型重解析
			// （Provider 设置已持久化；重载 settings.json 拿最新值）。
			m.provCfg.loadSettings()
			// settings.json 的 active 可能仍是旧值（客户端 provider:save 异步落盘，与
			// 命令到达存在竞态）—— 重载后无条件把活跃 Provider 固定回本会话模型所属
			// Provider，避免会话 loop 用错 Provider 表/地址（跨 Provider 切模型时）。
			m.provCfg.setActive(prov)
			// 记录全局"最近一次模型选择"：IM 发起的新会话用它（而非 defaultModel）
			m.mu.Lock()
			m.lastModel = name
			m.mu.Unlock()
		}
		// provider key 随命令下发（BR-08）：客户端不再把 key 持久化到 settings.json，key 由
		// Electron（keys.json）保管，切模型时按目标 provider 注入（非活跃 provider 无 env 兜底）。
		// payload 显式带空串 = 清除（回退 env 兜底）；不带该键 = 不动内存现有值。
		m.provCfg.applyPayloadKey(c.Payload, prov)
		bs.editModelCfg(prov, name, "")
		if str(c.Payload, "provider") != "" {
			bs.setProviderExplicit(true) // 用户显式选定 Provider → 后续 rebuildAll 保留归属
		}
		// 下一轮 LLM 生效：当前 loop 就地切 model/max_tokens/contextWindow ——
		// 运行中的 Run 下一轮 LLM 立即读到新值（streamOnce/maybeCompact 按 current 取）。
		// 窗口/输出上限按目标 Provider 显式解析（问题六：不依赖 active 漂移）
		bs.loop.SetModel(name)
		bs.loop.SetMaxTokens(m.provCfg.maxTokensForIn(prov, name))
		bs.loop.SetContextWindow(m.provCfg.windowForIn(prov, name))
		m.rebuildLoop(bs) // 下一次 Run 生效：新模型绑定的压缩器/工具集重建
		m.resp(c, true, "", map[string]any{"model": name, "provider": prov})

	case CmdSetProvider: // 热切换：Provider 设置面板 → 更新配置 + 重建全部会话 loop（不重启 bridge）
		providerName := str(c.Payload, "provider")
		baseURL := str(c.Payload, "base_url")
		protocol := str(c.Payload, "protocol")
		// 仅当 payload 显式携带 active（前端「设为当前」/ providerSave active 字段）才切换
		// 全局活跃 Provider。纯「保存配置」（改 key/协议/模型窗口）不切 active——
		// 2026-09：此前无条件 setActive 导致「添加/编辑 Provider 保存」就全局跳 active，
		// 新建会话默认 Provider 跟着变，多 Provider 场景下请求串到刚保存的 Provider。
		if a := str(c.Payload, "active"); a != "" {
			if err := m.provCfg.setActive(a); err != nil {
				m.resp(c, false, err.Error(), nil)
				return
			}
		} else if providerName != "" && m.provCfg.active == "" {
			// 兜底：无 active 记录（异常初始态）且明确保存某 provider → 设为该 provider
			if err := m.provCfg.setActive(providerName); err != nil {
				m.resp(c, false, err.Error(), nil)
				return
			}
		}
		// 预设初始化：用户从下拉选中内置预设添加（新 provider 且未配置 base_url/protocol 时，
		// 从预设自动补官方端点/协议/模型清单——前端只需传 name+key 即可生效）。
		if preset := provider.FindProviderPreset(providerName); preset != nil {
			if baseURL == "" && m.provCfg.baseURL[providerName] == "" {
				baseURL = preset.BaseURL
			}
			if protocol == "" && m.provCfg.protocol[providerName] == "" {
				protocol = string(preset.Protocol)
			}
			// 模型清单：新 provider 且前端未传 models 时，从预设（注册表真实窗口）初始化
			if _, ok := c.Payload["models"]; !ok && len(m.provCfg.models[providerName]) == 0 {
				reg := m.provCfg.registry
				if reg == nil {
					reg = provider.NewRegistry()
				}
				init := make(map[string]int64, len(preset.Models))
				for _, mid := range preset.Models {
					if w := reg.ContextWindowFor(providerName, mid); w > 0 {
						init[mid] = w
					}
				}
				if len(init) > 0 {
					m.provCfg.setModels(providerName, init)
				}
			}
		}
		if baseURL != "" {
			m.provCfg.setBaseURL(providerName, baseURL)
		}
		// provider key（BR-08）：key 不再进 settings.json，只随命令 payload 下发；
		// 应用点在本 case 末尾的 loadSettings 之后（applyPayloadKey）——loadSettings 会按
		// settings 重算内存 key，先写会被重算逻辑影响。
		if protocol != "" {
			m.provCfg.setProtocol(providerName, protocol) // payload 兜底 settings.json 落盘时序
		}
		if authType := str(c.Payload, "auth_type"); authType != "" {
			m.provCfg.setAuthType(providerName, authType) // OAuth 鉴权方式（payload 兜底落盘时序）
		}
		// usage 口径标注（2026-09-21）：payload 显式带该键才动 —— bool = 标注
		//（true = input_tokens 已含缓存 / false = 未含），null = 清除回自动判定。
		// 未带键（改价格/窗口等其它保存路径）保持现状，避免误清用户标注。
		if raw, ok := c.Payload["usage_input_includes_cache"]; ok {
			if v, isBool := raw.(bool); isBool {
				m.provCfg.setUsageIncl(providerName, &v)
			} else {
				m.provCfg.setUsageIncl(providerName, nil)
			}
		}
		// 缓存 TTL 标注（同三态）：bool = 标注（true 1h / false 5m），null = 清除回端点默认。
		if raw, ok := c.Payload["cache_ttl_1h"]; ok {
			if v, isBool := raw.(bool); isBool {
				m.provCfg.setCacheTTL1h(providerName, &v)
			} else {
				m.provCfg.setCacheTTL1h(providerName, nil)
			}
		}
		// 重载 settings.json（模型窗口/max_tokens/input_types/协议/删除标记）。
		// 顺序：loadSettings 在前（基础值 + 其它 provider 的最新落盘值），payload 显式字段
		// 随后覆盖 —— payload 是「本次操作的期望值」，永远胜出；loadSettings 只补 payload
		// 未涉及的字段（如其它 provider 的改动）。前端 saveProvider 已改为 await 落盘后
		// 发送，落盘值 = payload 值，两轮覆盖结果一致。
		m.provCfg.loadSettings()
		if raw, ok := c.Payload["openai_compat"].(map[string]any); ok {
			m.provCfg.setCompat(providerName, parseCompatCapabilities(raw))
		}
		// models（窗口）与 max_tokens 直接经 payload 覆盖：客户端已持久化，payload 兜底
		// settings.json 落盘时序（窗口/输出上限即时生效，不依赖 IPC 写盘完成）
		if raw, ok := c.Payload["models"].(map[string]any); ok {
			parsed := make(map[string]int64, len(raw))
			for name, v := range raw {
				if n, ok := int64Val(v); ok {
					parsed[name] = n
				}
			}
			if len(parsed) > 0 {
				m.provCfg.setModels(providerName, parsed)
			}
		}
		if raw, ok := c.Payload["max_tokens"].(map[string]any); ok {
			parsed := make(map[string]int64, len(raw))
			for name, v := range raw {
				if n, ok := int64Val(v); ok {
					parsed[name] = n
				}
			}
			if len(parsed) > 0 {
				m.provCfg.setMaxTokens(providerName, parsed)
			}
		}
		// input_types（前端 Provider 面板逐模型勾选图片 → ["text","image"]）：bridge 现开始消费
		if raw, ok := c.Payload["input_types"].(map[string]any); ok {
			parsed := make(map[string][]string, len(raw))
			for model, v := range raw {
				if types, ok := v.([]any); ok {
					ss := make([]string, 0, len(types))
					for _, t := range types {
						if s, ok := t.(string); ok {
							ss = append(ss, s)
						}
					}
					parsed[model] = ss
				}
			}
			if len(parsed) > 0 {
				m.provCfg.setInputTypes(providerName, parsed)
			}
		}
		// prices（前端 Provider 面板每模型单价 → USD/1M tokens）：payload 兜底 settings.json
		// 落盘时序。写入全局价表 + 注册表覆盖（setProviderPrices 内做），随后 syncRegistry
		// 会把新价注入全部模型 override（info.Cost）。
		if raw, ok := c.Payload["prices"].(map[string]any); ok {
			parsed := map[string]provider.ModelPrice{}
			for model, v := range raw {
				if pm, ok := v.(map[string]any); ok {
					price := func(k string) float64 {
						if f, ok := pm[k].(float64); ok {
							return f
						}
						if i, ok := int64Val(pm[k]); ok {
							return float64(i) // 整数值（JSON 解码可能走 int64 分支的兜底）
						}
						return 0
					}
					parsed[model] = provider.ModelPrice{Input: price("input"), CacheRead: price("cache_read"), CacheWrite: price("cache_write"), Output: price("output")}
				}
			}
			if len(parsed) > 0 {
				m.provCfg.setPrices(providerName, parsed)
			}
		}
		// 顺序要点（BR-08）：loadSettings 已按 settings 重算内存 key（settings 无 api_key），
		// 这里再落 payload 的 api_key —— 显式空串 = 清除（回退 env 兜底），不带 = 不动。
		m.provCfg.applyPayloadKey(c.Payload, providerName)
		m.provCfg.syncRegistry() // 热更新注册表（窗口/上限/价/input_types 覆盖）
		m.rebuildAll()
		m.resp(c, true, "", map[string]any{"active": m.provCfg.providerName()})

	case CmdOAuthLogin: // OAuth 订阅登录（P2）：发起登录流程（事件推送 + manual 通道）。
		// 必须异步执行：flow.Login 的 Prompt 会阻塞等待 oauth_prompt_answer 命令，
		// 而该命令要靠 dispatch 循环处理——同步执行会死锁（桌面端整体卡死直到超时）。
		go m.handleOAuthLogin(c)

	case CmdOAuthLogout: // OAuth 登出：删除凭证 + 回退 api_key
		m.handleOAuthLogout(c)

	case CmdOAuthStatus: // OAuth 登录状态查询（前端面板展示；不含 token）
		m.handleOAuthStatus(c)

	case CmdOAuthPromptAnswer: // 前端回填 manual 输入（粘贴授权码/重定向 URL）
		providerName := str(c.Payload, "provider")
		value := str(c.Payload, "value")
		requestID := str(c.Payload, "request_id")
		if providerName != "" && m.answerOAuthPrompt(requestID, providerName, value) {
			m.resp(c, true, "", nil)
		} else {
			m.respCode(c, false, "no pending OAuth input (may have timed out or been cancelled)", "oauth_no_pending", nil)
		}

	case CmdSetUILang: // 界面语言热通知：只刷新 Hub mesh 文案语言（不重建 loop）
		if m.hub != nil {
			m.hub.SetUILang(str(c.Payload, "lang"))
		}
		m.resp(c, true, "", nil)

	case CmdReloadSettings: // 重载 settings.json 并重建全部会话 loop（沙箱模式等顶层设置变更后热切换，不重启）
		m.provCfg.loadSettings()
		m.provCfg.syncRegistry()
		m.refreshComputerApprovedApps() // Computer Use 已授权 App 热更新（无需重启插件）
		m.applyMeshSettings()           // Session Mesh 开关热更新（Hub 门 + 远程网关 + rebuildAll 对齐工具）
		m.refreshBrowserEngine()        // Browser 引擎开关热更新（browser_engine: mcp|ego）
		m.reloadSpeechSettings()        // 语音/播报配置热更新（voice 段；下一次 Task 生效）
		// MCP 未声明档位的默认落点随 codemode 开关走（§7.11）：必须排在 rebuildAll 之前
		// —— 适配器在 newSessionEngine → Manager.Tools 时按这个值定型。
		m.applyMCPDefaultExposureAllWorkspaces()
		m.applySubagentConcurrency() // 子 agent 并发槽上限热更新（settings.json agent 段）
		// 压缩阈值热更新（settings.json agent.compress_threshold）：rebuildAll 会按
		// settings 值重建 loop，此处先就地 set 一遍是为了「手改配置但 rebuild 未覆盖到
		// 的路径」也立即生效（幂等：同值重复 set 无副作用）。
		m.applyCompressThreshold()
		// 首字预算热更新（settings.json agent.first_chunk_timeout，2026-10-11）：同上
		// 就地 set 一遍兜底。与压缩阈值不同，本项**没有** rebuild 兜底也无妨 ——
		// rebuildAll 建的也是新 loop（装配时读同一份 settings），两者同源不会漂移。
		m.applyFirstChunkTimeout()
		m.rebuildAll() // 现有：重建全部 loop（兜底对齐 system 工具清单）
		// P7-04：对话限额（hub.conversation）热更新后立即刷新状态条 —— 重播每个已有
		// 对话的 hub_conversation 事件并按新 run_timeout 重挂超时定时器，不必等群里
		// 下一次有人说话才看到新分母。
		m.refreshHubConversationLimits()
		m.resp(c, true, "", nil)

	case CmdMeshStatus: // 查询 Session Mesh 状态（设置页「别人怎么连我」/ 排障）
		// 先主动向对端拉取最新在线会话（list_req；错过推送也能立即对齐），
		// 再短暂等待回帧落地（≤500ms），让本次响应就带上新会话/标题。
		if m.meshGW != nil {
			m.meshGW.RequestPeerSessions()
			time.Sleep(400 * time.Millisecond)
		}
		m.resp(c, true, "", m.meshStatus())

	case CmdMeshPing: // 主动 ping 一个节点（连接检测：已连直连 / 配置出站 peer）
		target := str(c.Payload, "node_id")
		if target == "" {
			m.respCode(c, false, "node_id 为空", "mesh_ping_no_target", nil)
			return
		}
		if m.meshGW == nil {
			m.respCode(c, false, "远程网关未运行（remote 未开启或启动失败）", "mesh_disabled", nil)
			return
		}
		rtt, err := m.meshGW.PingNode(context.Background(), target)
		if err != nil {
			m.resp(c, false, err.Error(), map[string]any{"node_id": target, "ok": false})
			return
		}
		m.resp(c, true, "", map[string]any{"node_id": target, "ok": true, "rtt_ms": rtt.Milliseconds()})

	case "set_goal_alignment_rounds": // 仅更新现有会话 AgentLoop 的提醒阈值，不重建 loop/会话
		rounds := intNum(c.Payload, "reminder_rounds", -1)
		if rounds < 0 {
			m.resp(c, false, "reminder_rounds 必须是非负整数", nil)
			return
		}
		m.setGoalAlignmentReminderRounds(rounds)
		m.resp(c, true, "", map[string]any{"reminder_rounds": rounds})

	case "set_max_subagents": // 子 agent 并发槽上限热更新（主池/辅池）：只改容量，不动在途任务
		spawn := intNum(c.Payload, "max_subagents", -1)
		explore := intNum(c.Payload, "max_explore_subagents", -1)
		if spawn < 1 || explore < 1 {
			m.resp(c, false, "max_subagents / max_explore_subagents 必须是正整数", nil)
			return
		}
		m.setSubagentConcurrency(spawn, explore)
		m.resp(c, true, "", map[string]any{"max_subagents": spawn, "max_explore_subagents": explore})

	case "set_compress_threshold": // 自动压缩触发阈值热更新（占窗口比例）：不重建 loop/会话
		t := floatNum(c.Payload, "compress_threshold", -1)
		if !(t > 0) || t > 1 {
			m.resp(c, false, "compress_threshold 必须是 (0, 1] 的比例值", nil)
			return
		}
		m.setCompressThreshold(t)
		m.resp(c, true, "", map[string]any{"compress_threshold": t})

	case "set_first_chunk_timeout": // 首事件闸热更新（秒；0 = 关）：不重建 loop/会话，下一次 attempt 生效
		// 为何单独一条命令（2026-10-11）：首事件闸与「重试机制总是异常」直接相关。
		// 2026-12 客户端类口径：默认 0 = 关（空闲由 StreamStallTimeout 3min 兜底），
		// 此命令留给需要「比 3min 更早发现上游完全无响应」的用户/OPS 显式开启。
		sec := intNum(c.Payload, "first_chunk_timeout", -1)
		// 合法区间 [0, MaxFirstChunkTimeoutSec]：0 = 关闭（默认，客户端类口径：不设
		// 激进 TTFT 闸，空闲交给 StreamStallTimeout）；>900 视为误配（重新变回无反馈的
		// 长等待）。与 agentSettings.firstChunkTimeout() 同口径钳制。
		if sec < 0 || sec > MaxFirstChunkTimeoutSec {
			m.resp(c, false, fmt.Sprintf("first_chunk_timeout 必须是 0-%d 之间的秒数（0 = 关闭）", MaxFirstChunkTimeoutSec), nil)
			return
		}
		d := time.Duration(sec) * time.Second
		m.setFirstChunkTimeout(d)
		m.resp(c, true, "", map[string]any{"first_chunk_timeout": sec})

	case CmdListModels: // 拉取某 provider 模型列表（Provider 设置面板「拉取模型列表」）
		providerName := str(c.Payload, "provider")
		if providerName == "" {
			providerName = m.provCfg.providerName()
		}
		// BR-08：env 里只有活跃 provider 的 key，非活跃 provider 的 key 随命令下发
		//（设置页对任意一家点「拉取模型列表」都得能用，不要求先保存/先切过去）。
		m.provCfg.applyPayloadKey(c.Payload, providerName)
		entries, err := m.provCfg.listModels(providerName)
		if err != nil {
			code := "provider_error"
			switch {
			case strings.Contains(err.Error(), "no API key"):
				code = "provider_no_key"
			case strings.Contains(err.Error(), "OAuth"):
				code = "provider_oauth_not_logged_in"
			}
			m.respCode(c, false, err.Error(), code, nil)
			return
		}
		models := make([]string, 0, len(entries))
		for _, e := range entries {
			models = append(models, e.ID)
		}
		// 端点自描述的价/窗口/上限先落到 providerConfig（记账即刻生效），再据此出 capabilities
		m.provCfg.setEndpointCatalog(providerName, entries)
		// 落快照：端点价带条件倍率（Rules），settings.json 存不下 —— 不回灌就重启即丢。
		if ep := m.provCfg.endpointPricesOf(providerName); len(ep) > 0 {
			saveEndpointSnapshot(providerName, m.provCfg.baseURLOf(providerName), "endpoint", ep)
		}
		// 附带模型能力（注册表真实 inputs/窗口/上限/reasoning）—— 前端渲染「支持图片」标记
		caps := m.provCfg.modelCapabilities(providerName, models)
		payload := map[string]any{"provider": providerName, "models": models, "capabilities": caps}
		// 端点自报价落盘（与 refresh_prices 同一路径）：前端 providerSave 写 settings.prices。
		// 有它就**不需要再走 models.dev** —— 端点自己报的价永远比目录猜的准
		// （同一 host 多条产品线，价不同）。
		if prices := m.provCfg.endpointPricePayload(providerName); len(prices) > 0 {
			payload["prices"] = prices
			payload["price_source"] = "endpoint"
		}
		// 端点自报覆盖到哪些模型：前端据此决定还要不要落回目录补价（只报了一部分时补，
		// 全报了就不再拉 4.7MB 的目录）。
		priced := make([]string, 0, len(entries))
		unmodeled := make([]string, 0)
		for _, e := range entries {
			if e.Cost != nil {
				priced = append(priced, e.ID)
			}
			if e.Unmodeled != "" {
				unmodeled = append(unmodeled, e.ID)
			}
		}
		if len(priced) > 0 {
			payload["endpoint_priced"] = priced
		}
		// 端点报了本 Harness 不认识的定价条件（按模态分档、未知谓词…）：这些模型的成本
		// 只能按基础价估算。**不静默** —— 计数随响应下发（UI/报表可用），并落一行日志。
		if len(unmodeled) > 0 {
			payload["unmodeled_count"] = len(unmodeled)
			// 再给一份 id 清单（封顶 50）：UI 要说清「哪些模型」只能按基础价估，
			// 只说个数字等于让用户自己去翻日志。
			shown := unmodeled
			if len(shown) > 50 {
				shown = shown[:50]
			}
			payload["unmodeled_models"] = shown
			fmt.Fprintf(os.Stderr, "prices: %s 有 %d 个模型的定价条件未建模（成本按基础价估算）: %v\n",
				providerName, len(unmodeled), unmodeled)
		}
		m.resp(c, true, "", payload)

	case CmdTestConnection: // 测试连接（Provider 面板：GET /models 探活，瞬态——用待保存的
		// base_url + key 直接探测，不落盘、不修改 providerConfig）
		providerName := str(c.Payload, "provider")
		baseURL := str(c.Payload, "base_url")
		apiKey := str(c.Payload, "api_key")
		if baseURL == "" {
			m.resp(c, false, "base_url 为空", nil)
			return
		}
		models, err := m.provCfg.testConnection(baseURL, apiKey)
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"provider": providerName, "base_url": baseURL, "models": models, "count": len(models)})

	case CmdProviderBilling: // 余额 / 配额窗口（Provider 设置页计量区；见 billing_commands.go）
		m.providerBilling(c)

	case CmdListProviderPresets: // 内置 Provider 预设列表（前端下拉可选；用户添加后才生效）
		// 返回全部预设（含已配置的默认 5 家 + P1 可选）；前端据此渲染「添加 Provider」下拉。
		// 每个预设带 name/base_url/protocol/models（模型清单来自注册表内置真实数据）。
		// 2026-09：presets 数据源统一为 provider/providers.json（embed 单一事实源），
		// 前端不再硬编码预设表；oauth 声明一并下发（登录入口渲染）。
		// 2026-10：models_cost 一并下发 —— 预设各模型的内置价（$USD/1M tokens，注册表
		// providers.json + 用户覆盖的生效价）。纯本地注册表读取（无网络），前端打开设置
		// 即能回显内置价；此前只有 list_models（拉取模型列表，依赖网络与用户点击）才带价。
		presets := provider.BuiltinProviderPresets
		out := make([]map[string]any, 0, len(presets))
		modelsCost := map[string]map[string]any{}
		for _, p := range presets {
			entry := map[string]any{
				"name": p.Name, "id": p.ID, "base_url": p.BaseURL,
				"protocol": string(p.Protocol), "models": p.Models,
			}
			if p.OAuth != nil {
				oauth := map[string]any{"name": p.OAuth.Name, "flow": p.OAuth.Flow}
				if p.OAuth.IsSubscription {
					oauth["is_subscription"] = true
				}
				if p.OAuth.LoginLabel != "" {
					oauth["login_label"] = p.OAuth.LoginLabel
				}
				if p.OAuth.KeyInstead {
					oauth["key_instead"] = true
				}
				entry["oauth"] = oauth
			}
			out = append(out, entry)
			// 预设模型内置价（注册表 Lookup：用户覆盖优先、内置兜底 —— 与运行时
			// 价表回退路径同源）。未知模型/无价 → 不下发（前端保持空覆盖占位）。
			costs := map[string]any{}
			reg := m.provCfg.registry
			if reg == nil {
				reg = provider.NewRegistry()
			}
			for _, mid := range p.Models {
				if info, ok := reg.Lookup(p.ID, mid); ok &&
					(info.Cost.Input > 0 || info.Cost.Output > 0 || info.Cost.CacheRead > 0 || info.Cost.CacheWrite > 0) {
					costs[mid] = map[string]any{
						"input": info.Cost.Input, "cache_read": info.Cost.CacheRead,
						"cache_write": info.Cost.CacheWrite, "output": info.Cost.Output,
					}
				}
			}
			if len(costs) > 0 {
				modelsCost[p.ID] = costs
			}
		}
		// 已配置但**不是预设**的 provider（自定义名，如 opencodeq）：同样下发生效价 + 来源。
		// 价格编辑器此前只靠 presets / list_models 回显 → 自定义 provider 恒为空，用户看到
		// 占位「默认」以为价表丢了（实际记账一直用的是注册表兜底价）。纯本地读取，无网络。
		for _, pid := range m.provCfg.configuredProviders() {
			if _, done := modelsCost[pid]; done {
				continue
			}
			if rp := m.provCfg.resolvedPrices(pid); len(rp) > 0 {
				modelsCost[pid] = rp
			}
		}
		m.resp(c, true, "", map[string]any{"presets": out, "models_cost": modelsCost})

	case "media_path": // 媒体引用（sha）→ 磁盘绝对路径（渲染层据此向主进程要 hai-media:// URL）
		sha := strings.TrimSpace(str(c.Payload, "sha"))
		if sha == "" {
			m.resp(c, false, "sha 为空", nil)
			return
		}
		st := sharedMediaStore()
		if st == nil {
			m.respCode(c, false, "媒体库不可用", "media_unsupported", nil)
			return
		}
		p, err := st.Path(sha)
		if err != nil {
			m.respCode(c, false, err.Error(), "media_missing", nil)
			return
		}
		m.resp(c, true, "", map[string]any{"path": p})

	case "media_save": // 卡片动作「保存到工作区」：媒体库图 → <workspace>/assets/（见 media_actions.go）
		m.handleMediaSave(c, ws)

	case "media_save_artifact": // 卡片动作「保存为产物」：经 platform 的 Artifact 工具建 page 产物
		m.handleMediaSaveArtifact(c, ws)

	case "file_preview":
		path := str(c.Payload, "path")
		if path == "" {
			m.resp(c, false, "path 为空", nil)
			return
		}
		// 绝对路径不依赖 workspace（工作区外统一 open-file）；仅相对路径需要锚定。
		if ws == "" && !filepath.IsAbs(path) {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		content, lines, truncated, binary, err := readFilePreview(ws, path)
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		// binary=true 时 content 为空串：前端据此改为「该格式不适用文本预览」提示，
		// 而不是把二进制喂给 shiki（乱码 + 白耗渲染）。
		m.resp(c, true, "", map[string]any{"path": path, "content": content, "lines": lines, "truncated": truncated, "binary": binary})

	case CmdFileOpen: // 内嵌编辑器：读原文 + sha256 + 登记打开集合（见 file_edit.go）
		m.handleFileOpen(c, ws)
	case CmdFileSave: // 内嵌编辑器：锁内比对 baseHash → 原子替换
		m.handleFileSave(c, ws)
	case CmdFileClose: // 内嵌编辑器：只退订（关标签），无写副作用
		m.handleFileClose(c, ws)

	case CmdMediaProbe: // 音视频元信息 + 直放判断（ffprobe 可选；缺失/超时都只是降级，不是错误）
		m.handleMediaProbe(c, ws)

	case CmdContextBreakdown: // 上下文构成面板（Composer ctx 环 hover 数据源）
		// 静态分区（系统提示词/技能/工具/MCP/其他）按请求组装字节固定展示，消息分区
		// 取「锚点 − 静态合计」残差 —— 静态块不随会话内容涨落，总量与 ctx 环逐字一致。
		// 锚点口径（真实 usage / 压缩后估算）由 reducer 给出，面板照实标注。
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		bd := bs.s.ContextBreakdown(context.Background())
		tokens, estimated := bs.reducer.CtxAnchor()
		m.resp(c, true, "", ctxBreakdownPayload(bd, ctxAnchor{Tokens: tokens, Estimated: estimated}))

	case "skills": // 技能清单（SkillsPage + /skill 面板数据源；全部技能含启用标志）
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		// 插件虚拟 Project 未装配 → 明确拒绝（skillList 要读运行态技能注册表）。
		if m.runtime(ws) == nil {
			m.respPluginNotReady(c)
			return
		}
		// 带 session_id 时按该会话的**选中模型**给出能力面：面板能标出「当前模型用不了」
		// 及其原因（而不是把所有技能都显示成可用、等用户点了才发现加载失败）。
		// 不带（老前端/技能页未选会话）→ nil = 不过滤，与历史行为一致。
		var caps *skills.Capabilities
		if sid != "" {
			caps = m.sessionSkillCapabilities(ws, sid)
		}
		m.resp(c, true, "", map[string]any{"skills": m.skillList(ws, caps)})

	case CmdMemorySettings: // 读取 Project Memory 开关（设置面板打开时）
		p := m.memPrefs.load()
		// 目录路径一并给前端：面板要显示"记忆存在哪里"，用户才能自己找到/备份/删除。
		dir, dirErr := memory.MemoryRoot()
		resp := map[string]any{
			"enabled":      p.enabled(),
			"explicit":     p.Enabled != nil, // false = 用户从未设置过（默认开）
			"applies_to":   "next_session",
			"memory_dir":   dir,
			"env_override": os.Getenv(memory.EnvAutoMemoryEnabled) != "",
		}
		if dirErr != nil {
			resp["memory_dir_error"] = dirErr.Error()
		}
		m.resp(c, true, "", resp)

	case CmdMemorySetEnabled: // 改 Project Memory 开关（下一个会话生效）
		raw, present := c.Payload["enabled"]
		if !present {
			m.resp(c, false, "缺少 enabled 字段", nil)
			return
		}
		on, ok := raw.(bool)
		if !ok {
			m.resp(c, false, "enabled 必须是布尔值", nil)
			return
		}
		// 落盘失败必须回传给前端让它回滚开关：面板显示"已关闭"但重启后又开着，
		// 比报错更难排查。
		if err := m.memPrefs.set(memoryPrefs{Enabled: &on}); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"enabled": on, "applies_to": "next_session"})

	case CmdDreamGet: // Dream 设置 + 最近运行记录（设置面板打开/收到 dream_changed）
		m.handleDreamGet(c)
		return

	case CmdDreamSet: // 改 Dream 设置（开关/provider/model/时刻）；不动 LastRunDate
		m.handleDreamSet(c)
		return

	case CmdDreamRunNow: // 立刻巡检一次（忽略时刻与"今天跑过"，仍写 LastRunDate）
		m.handleDreamRunNow(c)
		return

	case CmdDreamDetail: // 某一轮运行记录的详情（点开列表某一行；不限于最近 20 条）
		m.handleDreamDetail(c)
		return

	case CmdMemoryBrowse: // 浏览 Project Memory 文件（官方 §2.7 的 `/memory`）
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		// 复用会话装配那套身份解析（同一个 host，git 只跑一次）：面板看到的目录
		// 必须与注入/补戳用的是同一个，否则用户会看到一个"存在但没人用"的目录。
		mctx, mcancel := context.WithTimeout(context.Background(), memoryResolveTimeout)
		dir, derr := newMemoryHost(m.memoryConfig()).resolve(mctx, ws)
		mcancel()
		if derr != nil {
			m.resp(c, false, derr.Error(), nil)
			return
		}
		if dir == nil {
			// 开关关闭 / 取不到目录：不是错误，面板据此显示"未启用"而不是报错。
			m.resp(c, true, "", map[string]any{"available": false})
			return
		}
		listing, lerr := m.memoryConfig().List(*dir)
		if lerr != nil {
			m.resp(c, false, lerr.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{
			"available": true,
			"listing":   listing,
		})

	case CmdSkillToggle: // 启用/禁用技能（真过滤：发现清单 + load_skill 立即生效）
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		name := str(c.Payload, "name")
		on := boolVal(c.Payload["enabled"])
		// 插件虚拟 Project 未装配 → 明确拒绝（绝不在命令路径里顺手造 runtime）。
		rt := m.runtime(ws)
		if rt == nil {
			m.respPluginNotReady(c)
			return
		}
		if err := rt.skills.SetEnabled(name, on); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.persistSkillsDisabled(ws)
		m.resp(c, true, "", nil)

	case "skill_get": // 技能详情（SKILL.md 指令 + 资源清单；SkillsPage 预览，不过滤禁用）
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		rt := m.runtime(ws)
		if rt == nil {
			m.respPluginNotReady(c)
			return
		}
		s, err := rt.skills.Skill(str(c.Payload, "name"))
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		data := map[string]any{"name": s.Name, "instructions": s.Instructions, "resources": s.Resources}
		if src, ok := m.remoteSources()[s.Name]; ok {
			data["source"] = src
		}
		m.resp(c, true, "", data)

	case "skill_install": // 远程技能下载（exec git）：payload {url, scope: global|workspace, name?}；
		// name 可选：市场浏览后精确安装单个技能（缺省 = 全部）；装完重建技能注册表
		// （新技能进发现清单 + 会话工具集）。安装只复制文件，不执行。
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		url := str(c.Payload, "url")
		scope := str(c.Payload, "scope")
		if scope == "" {
			scope = "global"
		}
		name := str(c.Payload, "name")
		results, err := remote.Install(context.Background(), url, remote.InstallOptions{Scope: scope, Workspace: ws, Select: name}, m.remoteEnv())
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		items := []map[string]any{}
		for _, r := range results {
			items = append(items, map[string]any{"name": r.Name, "scope": r.Scope, "target": r.Target})
		}
		if scope == "global" {
			m.rebuildAllSkills() // 全局技能：所有工作区可见
		} else {
			m.rebuildSkills(ws)
		}
		m.resp(c, true, "", map[string]any{"skills": items})

	case "skill_browse": // 浏览远程仓库技能（只读，不安装）：payload {url}；返回技能名/描述/已装标记
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		url := str(c.Payload, "url")
		items, err := remote.Browse(context.Background(), url, m.remoteEnv())
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		list := []map[string]any{}
		for _, it := range items {
			list = append(list, map[string]any{"name": it.Name, "description": it.Description, "installed": it.Installed, "update_available": it.UpdateAvailable})
		}
		m.resp(c, true, "", map[string]any{"skills": list})

	case "skill_update": // 重拉最新 ref 更新已安装技能（清单来源原样重解析）
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		name := str(c.Payload, "name")
		if err := remote.Update(context.Background(), name, m.remoteEnv()); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.rebuildAllSkills()
		m.resp(c, true, "", nil)

	case "skill_uninstall": // 卸载已安装远程技能（删目录 + 清单条目）
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		name := str(c.Payload, "name")
		if err := remote.Uninstall(name, m.remoteEnv()); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.rebuildAllSkills()
		m.resp(c, true, "", nil)

	case "market_add": // 保存市场 URL（免手填；幂等）：payload {url}；返回 {market}
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		mk, err := remote.AddMarketplace(str(c.Payload, "url"), m.remoteEnv())
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", map[string]any{"market": map[string]any{"name": mk.Name, "url": mk.URL, "added_at": mk.AddedAt}})

	case "market_remove": // 移除已保存市场：payload {url}
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		if err := remote.RemoveMarketplace(str(c.Payload, "url"), m.remoteEnv()); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.resp(c, true, "", nil)

	case "market_list": // 已保存市场清单：{markets: [{name,url,added_at}]}
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		markets := []map[string]any{}
		for _, mk := range remote.ListMarketplaces(m.remoteEnv()) {
			markets = append(markets, map[string]any{"name": mk.Name, "url": mk.URL, "added_at": mk.AddedAt})
		}
		m.resp(c, true, "", map[string]any{"markets": markets})

	case "skill_update_market": // 按市场更新该市场全部已装技能：payload {url}；返回 {updated:[names]}
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		updated, err := remote.UpdateMarket(context.Background(), str(c.Payload, "url"), m.remoteEnv())
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.rebuildAllSkills()
		m.resp(c, true, "", map[string]any{"updated": updated})

	case "load_skill": // 产品主动加载技能进上下文（/skill 面板）：走 SDK 命令框架 skills load（下一轮生效）
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		name := str(c.Payload, "name")
		if err := bs.s.Command(context.Background(), "skills", "load "+name); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		bs.wakeRun()
		m.resp(c, true, "", nil)

	case "command": // 斜杠命令（/xxx）：/技能名→加载技能；/summary→压缩；/clear→清空上下文；/reload_skills→重扫技能；其余→SDK unknown
		bs := m.get(ws, sid)
		if bs == nil {
			m.respCode(c, false, "session not found", "session_not_found", nil)
			return
		}
		raw := strings.TrimPrefix(str(c.Payload, "line"), "/")
		if raw == "" {
			m.resp(c, false, "命令为空", nil)
			return
		}
		// 插件虚拟 Project 未装配 → 拒绝：本 case 的每个分支都要读技能/子代理注册表
		// （/reload_skills、/技能名），没有运行态时只能拒绝，不能顺手造一个。
		rt := m.runtime(ws)
		if rt == nil {
			m.respPluginNotReady(c)
			return
		}
		// /mcp:<server> [正文…] → 引用一台 MCP 服务器（见 mcp_ref.go）：模型面提示尾插
		// 历史 + CommandResult 让转录画出 MCP 块。与 /技能名 同一通道、同一约定
		// （正文跟在命令后面）。服务器不存在/已禁用 → 与未知命令同一条回退（整行按
		// 普通文本进上下文），不造死局。
		if server, margs, ok := parseMCPRef(raw); ok {
			line := str(c.Payload, "line")
			fallback := func() {
				if err := bs.s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: line})); err != nil {
					m.resp(c, false, err.Error(), nil)
					return
				}
				bs.wakeRun()
				m.resp(c, true, "", nil)
			}
			st, found := mcp.ServerStatus{}, false
			if rt.mcp != nil {
				st, found = mcpRefStatus(rt.mcp.Status(), server)
			}
			if !found || !st.Enabled {
				fallback()
				return
			}
			// 工具名清单：单台服务器的惰性连接，2s 预算内没连上就不列（提示本身不依赖它）。
			// 连上后重读一次状态 —— 工具数与 state 才是「此刻」的，UI 文案据此如实呈现。
			tctx, tcancel := context.WithTimeout(context.Background(), mcpInstructionsTimeout)
			names := rt.mcp.ServerToolNames(tctx, server)
			tcancel()
			if fresh, ok2 := mcpRefStatus(rt.mcp.Status(), server); ok2 {
				st = fresh
			}
			codemodeOn, _ := loadCodemodeSettings()
			if err := bs.s.Ask(context.Background(), core.NewMCPRefMessage(mcpRefModelHint(server, st, names, codemodeOn.Enabled))); err != nil {
				m.resp(c, false, err.Error(), nil)
				return
			}
			// MCP 块先于用户气泡落地：转录里的读法是「这一轮的引用挂上了 → 然后是要办的事」。
			bs.emit(&events.CommandResult{
				Name:      mcpRefPrefix + server, // view_reducer 按此前缀渲染 MCP 块
				Result:    mcpRefUIText(server, st),
				Timestamp: time.Now(),
				EventType: events.CommandResultType,
			})
			if margs != "" {
				// 引用 + 同行的正文：把**用户原话**（含 /mcp:<server> token）作为普通用户
				// 消息跟在提示后面。带 token 而不是只带正文，理由有两条：转录里的用户气泡
				// 要能画出 MCP 徽章（引用这件事对用户可见），且模型看到的就是用户打的那句。
				if err := bs.s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: strings.TrimSpace(line)})); err != nil {
					m.resp(c, false, err.Error(), nil)
					return
				}
				// 有正文才有活要干 → 起跑。**纯引用不起跑**：`/mcp:<server>` 单独回车时
				// 模型只会看到一句「本轮引用某服务器」然后凭空回一句客套话（技能命令今天
				// 就是这个形态，白跑一轮）。引用已经尾插进历史，下一条真正的任务会带着它一起
				// 进上下文 —— 语义完全一样，少一次空转的模型调用。
				bs.wakeRun()
			}
			m.resp(c, true, "", nil)
			return
		}
		// /plugin:<id> [正文…] → 引用一个插件的全局工具（见 plugin_ref.go）。与 MCP 同一条
		// 通道与同一套回退：插件不存在 / 已停用 / 没有全局工具 → 整行按普通文本进上下文。
		// 为什么这里**不**要求插件有活动 run：工具是 scope=global 的，执行走宿主直连
		// 插件服务（web.tool_api），引用只是一段提示，与 run 无关。
		if pluginID, pargs, ok := parsePluginRef(raw); ok {
			line := str(c.Payload, "line")
			fallback := func() {
				if err := bs.s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: line})); err != nil {
					m.resp(c, false, err.Error(), nil)
					return
				}
				bs.wakeRun()
				m.resp(c, true, "", nil)
			}
			if !m.surfaces.Enabled(pluginID) {
				fallback()
				return
			}
			mf, mferr := m.surfaces.Manifest(pluginID)
			if mferr != nil {
				fallback()
				return
			}
			tools := pluginGlobalTools(mf)
			if len(tools) == 0 {
				fallback()
				return
			}
			name := manifestDisplayName(mf, pluginID)
			codemodeOn := loadCodemodeSettingsQuiet().Enabled
			deferred := pluginToolsDeferred(mf, codemodeOn)
			if err := bs.s.Ask(context.Background(), core.NewMCPRefMessage(pluginRefModelHint(pluginID, name, mf, tools, m.surfaceToolsEnabled(), deferred))); err != nil {
				m.resp(c, false, err.Error(), nil)
				return
			}
			// 引用块先于用户气泡落地（读法同 MCP）：这一轮的引用挂上了 → 然后是要办的事。
			bs.emit(&events.CommandResult{
				Name:      pluginRefPrefix + pluginID, // view_reducer 按此前缀渲染 PLUGIN 块
				Result:    pluginRefUIText(pluginID, name, tools),
				Timestamp: time.Now(),
				EventType: events.CommandResultType,
			})
			if pargs != "" {
				if err := bs.s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: strings.TrimSpace(line)})); err != nil {
					m.resp(c, false, err.Error(), nil)
					return
				}
				bs.wakeRun()
			}
			m.resp(c, true, "", nil)
			return
		}
		var cmdErr error
		switch raw {
		case "summary": // 会话摘要 = 压缩（自动/主动压缩统一 LLMCompressor）
			cmdErr = bs.s.Command(context.Background(), "compact", "")
		case "clear": // 清空上下文（SDK 内核命令：清历史保留 system + Stop）
			cmdErr = bs.s.Command(context.Background(), "clear", "")
		case "reload_skills": // 重扫工作区技能目录 + 自定义 subagent 目录 + 重建会话 loop（新增/修改无需重启生效）
			m.rebuildSkills(ws)
			m.rebuildSubagents(ws)
			n := len(rt.skills.All())
			na := len(rt.subagents.List())
			bs.emit(&events.CommandResult{
				Name:      "reload_skills",
				Result:    fmt.Sprintf("已重载技能与子代理注册表（全局 ~/.agents/skills + ~/.go-code/skills + 工作区 .agents/skills + .go-code/skills + 全局 ~/.agents/agents + ~/.go-code/agents + ~/.claude/agents + 工作区 .agents/agents + agents + .claude/agents），技能 %d 个、子代理 %d 个", n, na),
				Timestamp: time.Now(),
				EventType: events.CommandResultType,
			})
			cmdErr = nil
		default: // /技能名 [正文...] → 加载技能；正文作为普通消息进上下文；未识别 → 文本回退
			// 切分命令名与参数（问题十一）：此前用「去 / 整行」查技能表，带正文的
			// /技能名 args 必然 miss → unknown command。现按首个空白切分。
			name, args := raw, ""
			if i := strings.IndexAny(raw, " \t"); i >= 0 {
				name, args = raw[:i], strings.TrimSpace(raw[i+1:])
			}
			fallbackText := func() error {
				// 命令识别失败 → 按普通用户文本进上下文（约定回退）：模型看到原文
				// 自行处理（如经 load_skill 工具加载技能后执行正文）。
				return bs.s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: str(c.Payload, "line")}))
			}
			if _, skerr := rt.skills.Skill(name); skerr == nil {
				cmdErr = bs.s.Command(context.Background(), "skills", "load "+name)
				if cmdErr != nil {
					// 加载失败（禁用技能等）→ 文本回退，不报错死局
					cmdErr = fallbackText()
				} else if args != "" {
					// 技能已加载 + 有正文 → 正文作为普通用户消息进上下文（模型带技能干活）
					if aerr := bs.s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: args})); aerr != nil {
						cmdErr = aerr
					}
				}
			} else {
				cmdErr = fallbackText() // 未识别命令 → 文本回退（问题十一约定）
			}
		}
		if cmdErr != nil {
			m.resp(c, false, cmdErr.Error(), nil)
			return
		}
		bs.wakeRun()
		m.resp(c, true, "", nil)

	case "mcp_list": // MCP 服务器清单 + 连接状态（SettingsModal MCP tab；每工作区连接，须 workspace）
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		// 插件虚拟 Project 未装配 → 拒绝；已装配时读它自己的（全局层）MCP 状态。
		rt := m.runtime(ws)
		if rt == nil {
			m.respPluginNotReady(c)
			return
		}
		servers := []map[string]any{}
		for _, st := range rt.mcp.Status() {
			servers = append(servers, map[string]any{
				"name": st.Name, "type": st.Type, "command": st.Command,
				"enabled": st.Enabled, "state": st.State,
				"tool_count": st.ToolCount, "error": st.Error,
				"source":       st.Source,      // 分层来源（"user"/"project"；空 = 未标注）
				"name_warning": st.NameWarning, // 存量名字不合规（含 "__" 等）：只告警
				"tools_digest": st.ToolsDigest, // 最近一次 tools/list 摘要（观测）
			})
		}
		// 逐层状态（含 stale/err/skipped）：配置文件坏掉时「沿用上次有效」这件事对用户可见。
		m.resp(c, true, "", map[string]any{
			"servers":        servers,
			"layers":         m.mcpLayerStates(ws),
			"tool_conflicts": rt.mcp.ToolConflicts(), // 引擎名撞名（后者被跳过）
		})

	case "mcp_set": // 全量更新 MCP 配置（payload.servers = 期望的完整**用户层** map）：叠加各工作区项目层后应用
		// 管理器 + 重建会话 loop（工具集变化立即生效）。持久化由 Electron mcpSave 负责
		// （bridge 不写 settings.json，遵循 set_provider 模式：客户端已落盘，payload 兜底热应用）。
		cfg, err := parseMCPConfig(c.Payload["servers"])
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.applyMCPConfig(cfg)
		m.rebuildAll()
		m.resp(c, true, "", nil)

	case "mcp_refresh": // 强制重连单个 MCP 服务器（断线重试/手动刷新）；重建本工作区会话
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		name := str(c.Payload, "name")
		rt := m.runtime(ws)
		if rt == nil {
			m.respPluginNotReady(c)
			return
		}
		if err := rt.mcp.Refresh(context.Background(), name); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		m.rebuildWorkspace(ws)
		m.resp(c, true, "", nil)

	case CmdMCPReload: // 重读 MCP 配置分层（用户 settings.json + 项目 .mcp.json/.go-code/settings.json）
		// 用途：手动重读（配置文件监听失败时的兜底 / 免等 debounce）。内容无变化则零副作用。
		// 只作用于该工作区（项目层本就是每工作区独立）。
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		// 插件虚拟 Project 未装配 → 拒绝（reloadMCP 要读运行态分层，见 mcpLayerStates 同款）。
		if m.runtime(ws) == nil {
			m.respPluginNotReady(c)
			return
		}
		if boolVal(c.Payload["force"]) {
			// 配置没变时 reloadMCP 是零副作用（也**不重拉** tools/list）。force 是显式的
			// 「工具面刷新」：先对已连接 server 在同一连接上重拉，再重读配置；配置没变
			// 就手动重建一次 loop（变了 reloadMCP 内部已重建，且重连本身会拉新清单）。
			refreshed := 0
			if rt := m.runtime(ws); rt != nil {
				refreshed = rt.mcp.RefreshAllTools(context.Background())
			}
			changed := m.reloadMCP(ws)
			if !changed {
				m.rebuildWorkspace(ws)
			}
			m.resp(c, true, "", map[string]any{"changed": changed, "refreshed": refreshed})
			return
		}
		m.resp(c, true, "", map[string]any{"changed": m.reloadMCP(ws)})

	case CmdMCPProjects: // 多项目项目层 MCP 汇总（MCP 页「项目」区；payload.workspaces = 前端绑定的项目）
		// 为什么不走 mcp_list：mcp_list 服务"当前工作区 + 连接状态"，必须先有运行态；
		// 本命令服务"任意多个已绑定项目"，**打开设置页不得产生副作用**（不建会话、不连
		// MCP、不起 watcher）——有运行态的项目才附连接状态/工具数（见 mcp_projects.go）。
		// 目录已删的项目也返回（exists=false），由前端过滤：面板要能解释"为什么没显示"。
		m.resp(c, true, "", map[string]any{"projects": m.mcpProjectsData(strSlice(c.Payload, "workspaces"))})

	case CmdMCPProjectSet: // 写某项目的项目层 MCP（{ws}/.go-code/settings.json 的 mcpServers 段）
		// 校验同 mcp_set（parseMCPConfig，非法拒绝）；空 map → 删键；有运行态 → 热应用。
		m.handleMCPProjectSet(c)

	case CmdHooksList: // hooks 来源汇总（钩子页数据源；payload.workspaces = 前端绑定的项目）
		// 同 mcp_projects：不创建运行态；钩子页与"项目是否打开"无关（纯读文件 + 合并视角）。
		m.handleHooksList(c)

	case CmdHooksSet: // 写钩子配置（user → ~/.go-code/settings.json 的 hooks 段；project → {ws}/.go-code/hooks.json）
		// 严格校验（未知事件/非 command 类型/负超时/非法 matcher 正则一律拒绝）+ 热替换
		// （Session.SetHooks，下一次 Run 生效）。
		m.handleHooksSet(c)

	case CmdHooksTrust: // 记录命令信任（~/.go-code/hooks-state.json；内容哈希）
		// 即刻生效：信任判定在每次派发时查共享的信任库实例，不需要重建会话。
		m.handleHooksTrust(c)

	case CmdHooksRuns: // 只读执行日志：最近执行 + 每条规则的 p50/p95/超时数
		m.handleHooksRuns(c)

	case "plugin_list", "plugin_install", "plugin_uninstall", "plugin_enable", "plugin_disable":
		// 插件命令（通用，按 id 寻址）：插件列表/受管安装/卸载/启用/禁用（Browser Use 首个实例）
		m.handlePluginCommand(c)

	case "im_status", "im_chat_list", "im_schema_list", "im_config_get", "im_config_set",
		"im_route_list", "im_route_set", "im_route_del",
		"im_mirror_list", "im_mirror_set", "im_mirror_del",
		"im_bind_confirm":
		// IM 集成命令（外部 IM Gateway 管理面：状态/配置/路由/镜像/绑定确认）
		m.handleIMCommand(c)

	case "browser_status", "browser_pages", "browser_screenshot", "browser_close", "browser_config_get", "browser_config_set":
		// 浏览器命令（web tab 数据源 + 插件配置：状态/页列表/截图/关闭页面/配置读改写；走浏览器插件私有连接）
		m.handleBrowserCommand(c)

	case "browser_embed_start", "browser_embed_attach", "browser_embed_stop":
		// M2/M6：内嵌浏览器端点生命周期（起转发器 ws 端点 / attach 视图调试代理 / 停止）。
		// 注意：三个 case 实现在 handleBrowserCommand（与 browser_pages 同族），勿改路由到
		// handlePluginCommand——其 switch 无此类型又无 default，会静默吞命令（历史 bug）。
		m.handleBrowserCommand(c)

	case "browser_engine_get": // 查询浏览器引擎开关（引擎级，不依赖 ws）
		// payload.refresh_ego=true（安装完成后）→ 先清检测缓存，立即反映磁盘现状并落持久化记录。
		if b, ok := c.Payload["refresh_ego"].(bool); ok && b {
			resetEgoInstallCache()
		}
		m.resp(c, true, "", map[string]any{
			"browser_engine": string(m.getBrowserEngine()),
			"ego":            egoStatusToMap(checkEgoStatus()),
		})
		return

	case "browser_engine_set": // 切换浏览器引擎（mcp|ego）——引擎级互斥：切 ego 禁用 browser
		// 插件（工具不注册），切 mcp 恢复。落盘由客户端负责（payload 兜底热应用，对齐
		// set_provider 模式）；bridge 只在内存切 + 编排插件启停。
		eng := normalizeBrowserEngine(str(c.Payload, "engine"))
		changed := m.getBrowserEngine() != eng
		m.setBrowserEngine(eng)
		// 引擎变更 → 编排受影响工作区的 browser 插件：
		//   - 切 ego：禁用已启用的 browser（工具从 agent 摘除）
		//   - 切 mcp：恢复自动启用（有 WasEnabled 标记则 Enable——异步，不阻塞切换响应）
		ctx := context.Background()
		for _, ws := range m.workspaceList() {
			plg := ws.plugins
			cap, ok := plg.Get(browser.ID)
			if !ok {
				continue
			}
			isEnabled := false
			if ec, ok := cap.(interface{ IsEnabled() bool }); ok {
				isEnabled = ec.IsEnabled()
			}
			if eng == EngineEgo && isEnabled {
				// 引擎切换是编排性停用，非用户显式禁用：Registry.ClosePreserve
				// （摘工具缓存 + 释放连接，保留 .enabled 持久标记）——切回 mcp 可自动恢复。
				if err := plg.ClosePreserve(ctx, browser.ID); err != nil {
					fmt.Fprintf(os.Stderr, "✗ 切 ego ClosePreserve browser 插件(%s): %v\n", ws.path, err)
					continue
				}
				m.rebuildWorkspace(ws.path)
				m.emitPluginStatus(ws.path)
			}
			if eng == EngineMCP && !isEnabled {
				if we, ok := cap.(interface{ WasEnabled() bool }); ok && we.WasEnabled() {
					wsPath := ws.path
					go func() {
						if _, err := ws.plugins.Enable(ctx, browser.ID); err != nil {
							fmt.Fprintf(os.Stderr, "✗ 切 mcp 恢复 browser 插件(%s): %v\n", wsPath, err)
							return
						}
						m.rebuildWorkspace(wsPath)
						m.emitPluginStatus(wsPath)
					}()
				}
			}
		}
		m.resp(c, true, "", map[string]any{
			"browser_engine": string(eng),
			"changed":        changed,
		})
		return

	case "ego_status": // ego lite 可用性检测（pgrep + CLI --version；秒级，无网络）
		m.resp(c, true, "", egoStatusToMap(checkEgoStatus()))
		return

	case "cron_list": // 定时任务清单 + 开关态（CronPage 数据源；上游为宿主级，不要求 session_id）
		m.resp(c, true, "", m.cronListData())

	case "cron_runs": // 运行账本历史（payload.job_id 可选过滤；CronPage「运行历史」）
		m.resp(c, true, "", map[string]any{"runs": m.cronRunsData(str(c.Payload, "job_id"))})

	case "cron_runs_detail": // 某次运行的本地化历史快照（CronPage → 详情页数据源）
		m.resp(c, true, "", m.cronRunDetailData(str(c.Payload, "job_id"), str(c.Payload, "run_id")))

	case "cron_create": // 宿主侧新建（桌面页手动添加；复用 Store.Add，编辑后可改成 host 表单）
		if m.cron == nil {
			m.resp(c, false, "cron 不可用", nil)
			return
		}
		ws = str(c.Payload, "workspace")
		expr := str(c.Payload, "cron")
		prm := str(c.Payload, "prompt")
		rec := true
		if v, ok := c.Payload["recurring"].(bool); ok {
			rec = v
		}
		j, err := m.cron.Add(expr, prm, rec, ws, str(c.Payload, "session_id"), time.Now())
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		// IM 推送目标（可选）：cron_create 带 im_chat 时绑定
		if ic := parseCronIMChat(c.Payload["im_chat"]); ic != nil {
			if _, err := m.cron.SetIMChat(j.ID, ic); err != nil {
				m.resp(c, false, err.Error(), nil)
				return
			}
		}
		m.emitCronEvent("cron_changed", nil)
		m.resp(c, true, "", map[string]any{"id": j.ID})

	case "cron_update": // 宿主侧编辑（prompt/cron/recurring/paused 可选）
		if m.cron == nil {
			m.resp(c, false, "cron 不可用", nil)
			return
		}
		var (
			prm *string
			exp *string
			r   *bool
			p   *bool
		)
		if v := str(c.Payload, "prompt"); v != "" {
			prm = &v
		}
		if v := str(c.Payload, "cron"); v != "" {
			exp = &v
		}
		if v, ok := c.Payload["recurring"].(bool); ok {
			r = &v
		}
		if v, ok := c.Payload["paused"].(bool); ok {
			p = &v
		}
		j, err := m.cron.Update(str(c.Payload, "id"), prm, exp, r, p, time.Now())
		if err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		// IM 推送目标（可选）：payload 有 im_chat 键时设置/清除
		if raw, ok := c.Payload["im_chat"]; ok {
			ic := parseCronIMChat(raw)
			if j, err = m.cron.SetIMChat(j.ID, ic); err != nil {
				m.resp(c, false, err.Error(), nil)
				return
			}
		}
		m.emitCronEvent("cron_changed", nil)
		m.resp(c, true, "", map[string]any{"id": j.ID, "next_run": j.NextRun})

	case "cron_delete": // 宿主侧删除（CronPage 删除按钮；连带清理该任务独立历史目录）
		if m.cron == nil {
			m.resp(c, false, "cron 不可用", nil)
			return
		}
		if err := m.cron.Delete(str(c.Payload, "id")); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		// 独立历史目录清理由 Store.OnDelete 钩子完成（工具与宿主命令共用同一路径）
		m.emitCronEvent("cron_changed", nil)
		m.resp(c, true, "", nil)

	case "cron_clean": // 手动触发一次派生会话清理（返回清理数）
		m.resp(c, true, "", map[string]any{"cleaned": m.cronClean(time.Now())})

	case CmdDeleteSession: // 删除单个会话：停进程内会话 + 删磁盘 sessions/events 日志
		if ws == "" || sid == "" {
			m.resp(c, false, "workspace/session_id 为空", nil)
			return
		}
		if isHubHomePath(ws) {
			// DM 只有一个会话（§6.4）：删掉它等于把「它」的上下文抹了，
			// 恢复语义不存在；要清空上下文用 /clear（保留记忆与索引）。
			m.resp(c, false, "智能体 DM 会话不可删除，请用 /clear 清空上下文", nil)
			return
		}
		m.deleteSession(ws, sid)
		// 会话没了，它名下的终端进程也收掉：PTY 不随面板卸载结束（切会话只断 WS），
		// 删会话是桥侧唯一能兜住孤儿 shell 的地方。
		if pm := m.ptyManagerIfAny(); pm != nil {
			pm.closeBySession(sid)
		}
		m.resp(c, true, "", map[string]any{"sessions": m.listSessions(ws)})

	case CmdSessionRename: // 重命名会话（手动标题，跨端共享；空标题 = 清除覆盖）
		if ws == "" || sid == "" {
			m.resp(c, false, "workspace/session_id 为空", nil)
			return
		}
		if err := session.ValidateSessionID(sid); err != nil {
			m.resp(c, false, err.Error(), nil)
			return
		}
		title := strings.TrimSpace(str(c.Payload, "title"))
		if len([]rune(title)) > 80 {
			m.resp(c, false, "标题过长（≤80 字）", nil)
			return
		}
		changed := sessionManualTitles.set(workspaceKey(ws), sid, title)
		m.resp(c, true, "", map[string]any{"changed": changed, "sessions": m.listSessions(ws)})

	case CmdSessionPin: // 置顶/取消置顶会话（持久化到 ~/.go-code/sessions/<wsKey>/sessions.json）
		if ws == "" || sid == "" {
			m.resp(c, false, "workspace/session_id 为空", nil)
			return
		}
		if err := session.ValidateSessionID(sid); err != nil { // 统一入口校验（防异常 sid 进入 pin 存储）
			m.resp(c, false, err.Error(), nil)
			return
		}
		pinned := c.Payload["pinned"] == true
		pins, ok := sessionPins.set(workspaceKey(ws), sid, pinned)
		if !ok {
			m.resp(c, false, "置顶会话已达上限（5 个）", map[string]any{"pinned": pins})
			return
		}
		m.resp(c, true, "", map[string]any{"pinned": pins})

	case "delete_workspace": // 删除工作区：停全部会话 + 删 harness 元数据（skills.json；用户文件与项目配置保留）
		if ws == "" {
			m.resp(c, false, "workspace 为空", nil)
			return
		}
		// 插件虚拟 Project 不是工作区（09 §4.4）：这里会 RemoveAll plugin-sessions/<id>，
		// 而「卸载不删会话」是设计前提。要清会话用 delete_session。
		if isPluginHomePath(ws) {
			m.respCode(c, false, "插件虚拟 Project 不是工作区，不能用 delete_workspace 删除（会话请用 delete_session）", "plugin_workspace_invalid", nil)
			return
		}
		m.deleteWorkspace(ws)
		if pm := m.ptyManagerIfAny(); pm != nil {
			pm.closeByWorkspace(ws) // 工作区没了：名下所有终端进程一并回收
		}
		if m.wsReg != nil {
			m.wsReg.remove(ws)
		}
		m.resp(c, true, "", nil)

	case CmdShutdown:
		if ws != "" {
			m.shutdownWorkspace(ws) // 关闭该工作区全部会话（状态落盘）
		} else {
			m.shutdownAll()     // 兜底：全部工作区
			m.stopFileWatches() // 进程级：停编辑器目录监听（等 goroutine 退出）
			m.stopSurfaceWatch()
			m.orphanSweeper.Stop() // 进程级：停逃逸者兜底清扫（等 goroutine 退出）
		}
		m.resp(c, true, "", nil)

	default:
		m.resp(c, false, "unknown command: "+c.Type.String(), nil)
	}
}

// shutdownWorkspace：优雅关闭该工作区全部会话（状态落盘）。
// 幂等守卫：已 cancel 的会话（上一次 shutdown 已关 / 进程内已取消）跳过——
// shutdown 命令 + stdin EOF 兜底（shutdownAll）会重复调用，不重复 Shutdown
// （SDK Shutdown 幂等但会再次发 SessionClosed 事件）。
func (m *manager) shutdownWorkspace(wsPath string) {
	// 已从 manager 摘除的 workspace（deleteWorkspace 后）不重建 runtime——
	// m.runtime 会新建空 workspace（nil mcp/plugins），cleanup 调用时 panic。
	m.mu.Lock()
	_, registered := m.workspaces[wsPath]
	m.mu.Unlock()
	if !registered {
		// 插件虚拟 Project 不在 m.workspaces（09 §4.3 第 5 点）：关闭路径必须也能遍历到它，
		// 否则 shutdown_workspace / shutdown 之后插件会话的 run goroutine 仍在跑。
		if pid := pluginIDFromHomePath(wsPath); pid != "" {
			m.closePluginRuntime(pid)
		}
		return
	}
	ws := m.runtime(wsPath)
	if ws == nil {
		return // 防御：注册表里已摘除（并发 delete_workspace），不造 runtime
	}
	ws.mu.Lock()
	items := make([]*bridgeSession, 0, len(ws.sessions))
	for _, bs := range ws.sessions {
		if bs.derived() {
			continue // 派生会话（cron / Dream）独立管理，不随 workspace 关闭
		}
		items = append(items, bs)
	}
	ws.mu.Unlock()
	for _, bs := range items {
		if bs.ctx.Err() != nil {
			continue // 已关闭，跳过（避免重复 SessionClosed）
		}
		// 先取消语音/播报（fence/停播），再 Shutdown 会话（04 §4.2 顺序）。
		bs.closeVoice()
		bs.closeSpeech()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = bs.s.Shutdown(ctx)
		cancel()
		bs.cancel()
		if m.hub != nil {
			m.hub.Unregister(bs.id) // Session Mesh 注销
		}
	}
	if m.hub != nil {
		m.pushMeshSessions() // 会话批量注销 → 对端 session_list 立即剔除
	}
	ws.mcp.Close()                         // 关闭工作区 MCP 服务器连接（子进程清理；会话复用按需重连）
	ws.plugins.Close(context.Background()) // 关闭插件私有连接（Browser Use 子进程清理）
	// 预览槽位随会话一起收尾（下次预览按需重建；见 workspace_slots.go）
	// 工作区关闭 ⇒ 会话作用域的落盘资源也清一次（见 sweepSpillResources）。
	sweepSpillResources()
}

// shutdownAll：stdin EOF 兜底，全部工作区优雅关闭
func (m *manager) shutdownAll() {
	m.mu.Lock()
	paths := make([]string, 0, len(m.workspaces))
	for p := range m.workspaces {
		paths = append(paths, p)
	}
	m.mu.Unlock()
	for _, p := range paths {
		m.shutdownWorkspace(p)
	}
	if host := m.voiceHostIfAny(); host != nil {
		host.shutdown()
	}
	// MCP 配置监听停止（进程退出前显式收尾：watcher goroutine + fd）。
	// 此处不持 m.mu（stop 会等 apply 收尾，而 apply 要取 m.mu）。
	m.mu.Lock()
	wss := make([]*workspaceRuntime, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		wss = append(wss, ws)
	}
	m.mu.Unlock()
	for _, ws := range wss {
		ws.stopMCPWatch()
		ws.stopMCPHealth() // 探活 goroutine 收尾（Refresh 会取 Manager 锁：不得持锁调用）
	}
	// 全局语音智能体运行时（不在 m.workspaces 里，单独收尾）
	m.shutdownGlobalVoiceRuntime()
	// Hub 智能体运行时同理（不在 m.workspaces 里，单独收尾）
	m.shutdownHubRuntimes()
	// 插件虚拟 Project 同样单独收尾（09 §4.3 第 5 点）：停 run goroutine、关 MCP 与
	// 插件私有连接；home/sessions/events 不删（卸载不删，进程退出更不删）。
	m.closePluginRuntimes()
	// 插件服务收尾：scope=global 工具直连的 web 服务由我们拉起，就由我们负责杀干净
	// （留着 = 端口被占 + 下次 spawn EADDRINUSE）。外部起的服务不在表里，不会被误伤。
	m.stopSurfaceWebServers()
	// Open Artifact 平台客户端收尾（P0-08；flag=false 时是空操作）。
	m.stopPlatform()
	// 沙箱作用域收尾（进程退出）：在飞的执行组 + 后台常驻进程（run_in_background
	// 起的那些）⇒ 我们起的进程由我们负责，不留孤儿（PPID=1、继续烧 CPU）。
	sandbox.Shutdown()
	// 逃逸者兜底清扫协程收尾（进程级）。
	m.orphanSweeper.Stop()
	// 进程级单例的显式收尾（IM 连接不随工作区关闭而停，只能在这里停一次）
	m.closeIMPlugin()
	// Session Mesh 远程网关关闭（mesh 常驻 manager 级，不随工作区）
	if m.meshGW != nil {
		m.meshGW.Stop()
		m.meshGW = nil
		m.hub.SetRemote(false, nil)
	}
	// 右栏终端收尾：杀掉全部 PTY 子进程并关 /pty WS 服务器（不留孤儿 shell）。
	m.ptyMu.Lock()
	pm := m.pty
	m.ptyMu.Unlock()
	if pm != nil {
		pm.shutdown()
	}
}

// deleteSession 删除一个会话：停进程内会话（不泄漏 goroutine）+ 删磁盘 sessions/events 日志
// + 清理子任务输出 journal（<sid>/agents，docs/SUBAGENT_OUTPUT_JOURNAL_TASKOUTPUT.md §3.6）。
// 工作区可能从未在此进程注册（冷启动后直接删），用 m.workspaces 查而非 runtime()（后者会建目录）。
func (m *manager) deleteSession(wsPath, id string) {
	// 路径安全（V2 SECURITY-02）：id 参与文件删除路径拼接，必须校验（防 `..`/绝对路径穿越）。
	if err := session.ValidateSessionID(id); err != nil {
		m.out.writeLine(map[string]any{"event_type": "command_response", "id": -1, "ok": false, "error": err.Error()})
		return
	}
	// 平台产物会话：通知 daemon 解绑（失败只记日志；删会话不能被网络状态拖住）。
	m.platformCloseSession(id)
	// 会话级模式/强度选择随会话一起清掉（会话 id 不保证永不复用，残留会串到新会话上）。
	m.sessionConfigStore.forget(wsPath, id)
	m.mu.Lock()
	ws, ok := m.workspaces[wsPath]
	if !ok {
		// 插件虚拟 Project 不在 m.workspaces（09 §4.3 第 4 点）：按 pluginID 找运行态。
		if pid := pluginIDFromHomePath(wsPath); pid != "" {
			ws, ok = m.pluginRuntimes[pid]
		}
	}
	m.mu.Unlock()
	// 删对目录：插件会话在 plugin-sessions/<id>/{sessions,events}，项目会话在
	// {appData}/{sessions,events}/<wsKey>。**不能用 m.runtime 兜底推导**——它会给
	// 从未注册过的项目路径造一份 runtime（这里刻意只做无副作用的查表）。
	storeDir, eventsDir := wsSessionsDir(wsPath), wsEventsDir(wsPath)
	if ok && ws != nil && ws.kind == runtimePlugin {
		storeDir, eventsDir = ws.storeDir, ws.eventsDir
	} else if !ok {
		if sd, ed, dok := pluginSessionDirsForHome(wsPath); dok {
			// 插件已卸载（无运行态）：历史会话仍要能删（09 §4.2）。
			storeDir, eventsDir = sd, ed
		}
	}
	if ok {
		ws.mu.Lock()
		bs := ws.sessions[id]
		delete(ws.sessions, id)
		ws.mu.Unlock()
		// mesh 只登记项目会话（createIn 的 Register 同样只对 runtimeProject）：
		// 插件 / Hub 会话从来没进 mesh，注销一次是无害的空操作，但也不必打扰对端。
		if m.hub != nil && ws.kind == runtimeProject {
			m.hub.Unregister(id) // Session Mesh 注销
			m.pushMeshSessions() // 会话删除 → 对端 session_list 立即剔除
		}
		if bs != nil {
			stopSession(bs)
		}
	}
	_ = os.Remove(filepath.Join(storeDir, id+".jsonl"))
	_ = os.Remove(filepath.Join(eventsDir, id+".jsonl"))
	// 封存的 .gz 也要删（2026-11-19 爬 4）：否则删了会话却留着 1GB 事件日志。
	_ = os.Remove(filepath.Join(eventsDir, id+".jsonl"+eventslog.GzSuffix))
	// record 文件（checkpoint-first 目标恢复源）+ 其 .bak 一并删除；coord 已 drain 完毕
	// record 目录跟着 record store 的根走（插件虚拟 Project 在 plugin-sessions/<id>/sessions
	// 下的同名子目录里）。recordKey 与 sessionRecordKey 同源，否则删不掉写的那一份。
	recDir := recordDirFor(ws, workspaceKey(wsPath))
	if pid := pluginIDFromHomePath(wsPath); pid != "" {
		recDir = filepath.Join(pluginSessionsDir(pid), "plugin-"+pid)
	}
	_ = os.Remove(filepath.Join(recDir, id+".record.json"))
	_ = os.Remove(filepath.Join(recDir, id+".record.json.bak"))
	_ = os.Remove(filepath.Join(recDir, id+".record.json.blocks"))
	_ = os.Remove(filepath.Join(recDir, id+".record.json.blocks.idx"))
	removeSubagentJournals(storeDir, id)
	removeVoiceSessionData(wsPath, id)
	// 清理该会话的置顶标记与手动标题（防残留文件把已删会话又「复活」）
	sessionPins.set(workspaceKey(wsPath), id, false)
	sessionManualTitles.set(workspaceKey(wsPath), id, "")
	diskTitles.Delete(diskTitleKey(workspaceKey(wsPath), id))
	// 会话结束 ⇒ 清一次落盘资源（会话作用域的收尾点；见 sweepSpillResources）。
	// 注意：只删**过期**的文件（TTL 24h）⇒ 会话刚结束时它的 spill 文件仍可读
	//（路径是交给模型的承诺，承诺窗口 = 模型读完之前）。
	sweepSpillResources()
}

// subagentsBase 子任务输出 journal 根目录（D1 路径规则：sessions/<wsKey>/<sid>/agents）。
// 子目录命名空间（与 record 文件 <sid>.record.json 平级、互不冲突）：
//   - listSessions 只扫 storeDir 顶层 *.jsonl，<sid>/ 是目录 → 跳过不误列
//   - delete_session 删 <sid>/agents 连代清理，不影响 <sid>.record.json
//   - 工作区级 RemoveAll(wsSessionsDir) 自动连带清理
func subagentsBase(storeDir, sid string) string {
	return filepath.Join(storeDir, sid, "agents")
}

// journalPathFor 解析子任务 journal 路径并确保父目录存在。
// 布局：sessions/<wsKey>/<sid>/agents/<taskId>.jsonl。
// taskId 强校验（^task-[a-z0-9]{8}$）为防路径穿越的第二道保险（第一道在 SDK 生成侧）；
// sid 同样校验（与 record 路径同源 validatePathComponent）。
func journalPathFor(storeDir, sid, taskID string) (string, error) {
	if !subagent.ValidTaskID(taskID) {
		return "", fmt.Errorf("invalid task id %q", taskID)
	}
	if err := session.ValidateSessionID(sid); err != nil {
		return "", fmt.Errorf("journal path: %w", err)
	}
	dir := subagentsBase(storeDir, sid)
	if err := os.MkdirAll(dir, 0o700); err != nil { // subagent journal 含敏感内容，0700
		return "", fmt.Errorf("mkdir subagent journal dir: %w", err)
	}
	return filepath.Join(dir, taskID+".jsonl"), nil
}

// removeSubagentJournals 删除某会话的全部子任务 journal（幂等；delete_session 与 cron 清理共用）。
// 只删 <sid>/agents 子目录，绝不动 <sid>.record.json 与 <sid>.jsonl（会话主体数据）。
func removeSubagentJournals(storeDir, sid string) {
	if err := session.ValidateSessionID(sid); err != nil {
		return
	}
	_ = os.RemoveAll(subagentsBase(storeDir, sid))
}

// subagentStateStore 构造子任务状态持久化端口（subagent.StateStore）：把**主会话同一套**
// session.FileStore 复用为子任务的存储 —— 目录 `<sid>/agents/`、会话 id = taskId，
// 于是落盘文件 `<sid>/agents/<taskId>.jsonl` 与 journal 同文件，且格式与主会话逐字段同构
// （history/state 行）。这就是「子智能体的文件日志与主智能体一样，只是目录不同」。
//
// 恢复语义因此与主会话一致：每轮 checkpoint 落一条 state（有效上下文 + 用量），
// agent_resume 读最后一条 state 原地续跑。
//
// DataDir 覆盖（appDataDirOverride，测试用）通过 wsSessionsDir 已生效；FileStore 构造的
// MkdirAll 与 journalPathFor 的 MkdirAll 幂等，两者可自由先后。
func subagentStateStore(workspace, sid string) subagent.StateStore {
	return subagentStateStoreAt(wsSessionsDir(workspace), sid)
}

// subagentStateStoreAt 同 subagentStateStore，但会话子树根由调用方给（插件虚拟 Project
// 传 plugin-sessions/<id>/sessions，见 ws.sessionsRoot）。
func subagentStateStoreAt(sessionsRoot, sid string) subagent.StateStore {
	base := subagentsBase(sessionsRoot, sid)
	fs, err := session.NewFileStore(base)
	if err != nil {
		// 目录不可建（权限/磁盘）→ 降级为端口零值（no-op）：子任务照跑，只是不可恢复。
		// 与 journal 同一防线：落盘是旁路，绝不阻断派发。
		return subagent.StateStore{}
	}
	return subagent.StateStore{
		Load: func(ctx context.Context, taskID string) (*subagent.RunState, error) {
			data, err := fs.Load(ctx, taskID)
			if err != nil {
				if errors.Is(err, session.ErrNotFound) {
					return nil, nil // 新任务/尚无 checkpoint：按「无历史可续」处理
				}
				return nil, err
			}
			if data == nil || data.State == nil {
				return nil, nil
			}
			return &subagent.RunState{Messages: data.State.Messages, Usage: data.State.Usage}, nil
		},
		Save: func(ctx context.Context, taskID string, st *subagent.RunState) error {
			if st == nil {
				return nil
			}
			return fs.SaveState(ctx, taskID, &session.State{
				Messages:  st.Messages,
				Usage:     st.Usage,
				Cost:      st.Usage.Cost, // 成本内嵌于 Usage；State.Cost 是权威副本（与主会话同口径）
				UpdatedAt: time.Now(),
			})
		},
		AppendHistory: func(ctx context.Context, taskID string, msgs []core.Message) error {
			return fs.AppendHistory(ctx, taskID, msgs)
		},
	}
}

// deleteWorkspace 删除一个工作区的全部 HAI 元数据（{ws}/.go-code），保留用户工作区文件本身
// （那是用户真实项目，绝不代删）。停全部会话 → 摘除运行态 → 删元数据目录。
func (m *manager) deleteWorkspace(wsPath string) {
	// 负向守卫（09 §4.4）：插件虚拟 home 不是工作区。走到这里会把 plugin-sessions/<id>
	// 整棵删掉（下面 RemoveAll 会话/事件目录），而「卸载不删会话」是设计前提。
	// 真拒绝发生在 dispatch（workspace_delete_payload 之前），这里是纵深防御。
	if isPluginHomePath(wsPath) {
		return
	}
	m.mu.Lock()
	ws, ok := m.workspaces[wsPath]
	if ok {
		delete(m.workspaces, wsPath) // 先摘除运行态，阻止新命令路由到该工作区
	}
	m.mu.Unlock()
	if ok {
		ws.mu.Lock()
		items := make([]*bridgeSession, 0, len(ws.sessions))
		kept := map[string]*bridgeSession{}
		for id, bs := range ws.sessions {
			if bs.derived() {
				kept[id] = bs // 派生会话保留：独立存储（cron_sessions / dream_sessions）
				continue
			}
			items = append(items, bs)
		}
		ws.sessions = kept
		ws.mu.Unlock()
		for _, bs := range items {
			stopSession(bs)
			if m.hub != nil {
				m.hub.Unregister(bs.id) // Session Mesh 注销
			}
		}
		if m.hub != nil {
			m.pushMeshSessions() // 工作区删除 → 对端 session_list 立即剔除
		}
		ws.mcp.Close()                         // 关闭工作区 MCP 服务器连接（子进程清理）
		ws.plugins.Close(context.Background()) // 关闭插件私有连接（Browser Use 子进程清理）
		ws.stopMCPWatch()                      // 停止配置监听（goroutine + fd 收尾；不得持锁调用）
		ws.stopMCPHealth()                     // 停止 MCP 低频探活（同上）
	}
	// 预览槽位随工作区一起回收（BR-21 的回收路径之一：登记表不能只增不减）
	// 只删 harness 自有元数据（工作区 .go-code 下的 skills.json），**保留**用户文件：
	// 项目级配置 {ws}/.go-code/settings.json（手写的 MCP 等）、skills/ 项目技能、
	// worktrees/ 都是用户数据。目录仅在清空后为空时移除（原实现 RemoveAll 整目录会把
	// 用户手写的项目配置一起删掉——分层加载引入项目级配置文件后这成了数据丢失）。
	wsMeta := filepath.Join(wsPath, ".go-code")
	_ = os.Remove(filepath.Join(wsMeta, "skills.json"))
	_ = os.Remove(wsMeta) // 非空 → 失败即保留（忽略：保留用户文件是预期结果）
	// 清理 APP 级（跨 workspace）的该工作区会话/事件数据
	_ = os.RemoveAll(wsSessionsDir(wsPath))
	_ = os.RemoveAll(wsEventsDir(wsPath))
	removeVoiceWorkspaceData(wsPath)
}

// stopSession 优雅停止单个会话：Shutdown 落盘（随后即删，无碍）+ cancel 停 runLoop +
// 关闭事件日志句柄（防 fd 泄漏）+ 等待 checkpoint coordinator drain（防止删除后
// 异步 commit 又把 record 写回）。幂等：已 cancel 的跳过 Shutdown。
func stopSession(bs *bridgeSession) {
	// 群闩是进程内 liveness 状态：会话关闭后必须释放，不能把智能体永久标忙。
	bs.closeVoice()
	bs.closeSpeech()
	bs.hubGroupBusy.Store(false)
	bs.hubGroupOwner.Store(0)
	bs.hubGroupRunSeq.Store(0)
	if bs.hubDelta != nil {
		bs.hubDelta.close()
	}
	if bs.ctx.Err() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = bs.s.Shutdown(ctx)
		cancel()
		bs.cancel()
	}
	// 会话关闭：取消在途 async hook（结果不再回注；journal 记 cancelled）。
	if bs.hookDisp != nil {
		bs.hookDisp.Close()
	}
	if bs.coord != nil {
		<-bs.coord.done // 等待剩余 checkpoint commit 完成（drain）
	}
	bs.eventsMu.Lock()
	if bs.eventsF != nil {
		_ = bs.eventsF.Close()
		bs.eventsF = nil
	}
	bs.eventsMu.Unlock()
}

// 扫描 store 目录：会话列表（磁盘 + 进程内活跃会话并集）
// 活跃会话可能尚未落盘（新建未跑 / 切走未关），必须并集否则 list 丢会话。
// 每条带 updated_at（unix ms，最近活跃），按 updated_at 降序、id 降序兜底 —— 最新在最上。
func (m *manager) listSessions(wsPath string) []map[string]any {
	ws := m.runtime(wsPath)
	seen := map[string]bool{}
	out := []map[string]any{}
	wsKey := workspaceKey(wsPath)

	// storeDir/eventsDir：运行态给了就用它的（插件虚拟 Project 有自己的子树），
	// 没有运行态时——插件**已卸载**、会话保留可读可删（09 §4.2）——按 pluginID
	// 直接推目录。项目路径不会走到这里：m.runtime 对它们恒定返回非 nil。
	storeDir, eventsDir := "", ""
	if ws != nil {
		storeDir, eventsDir = ws.storeDir, ws.eventsDir
	} else if s, e, ok := pluginSessionDirsForHome(wsPath); ok {
		storeDir, eventsDir = s, e
	} else {
		return out
	}

	live := map[string]*bridgeSession{}
	if ws != nil {
		ws.mu.Lock()
		for id, bs := range ws.sessions {
			live[id] = bs
		}
		ws.mu.Unlock()
	}
	for id, bs := range live {
		if seen[id] {
			continue
		}
		if bs.derived() {
			continue // 派生会话（cron / Dream）独立管理，不出现在 workspace 会话列表
		}
		seen[id] = true
		out = append(out, map[string]any{
			"id":         id,
			"title":      resolveLiveSessionTitle(wsKey, bs, id),
			"updated_at": sessionUpdatedAt(storeDir, eventsDir, id, bs.lastActive.Load()),
			"pinned":     sessionPins.isPinned(wsKey, id),
			"running":    bs.running.Load() || bs.hubDispatchPending.Load(),
		})
	}

	entries, err := os.ReadDir(storeDir)
	if err == nil {
		type diskTitleJob struct {
			idx         int
			path        string
			id          string
			modNs, size int64
		}
		var jobs []diskTitleJob
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			id := strings.TrimSuffix(name, ".jsonl")
			if seen[id] {
				continue
			}
			seen[id] = true
			path := filepath.Join(storeDir, name)
			// 标题缓存按文件 mtime+size 失效；Info() 对符号链接返回链接自身，
			// 测试/迁移目录里会话文件可能是软链 → 再 Stat 一次跟随到真实 inode。
			var modNs, size int64
			if fi, ferr := e.Info(); ferr == nil {
				if fi.Mode()&os.ModeSymlink != 0 {
					if real, rerr := os.Stat(path); rerr == nil {
						fi = real
					}
				}
				modNs, size = fi.ModTime().UnixNano(), fi.Size()
			}
			out = append(out, map[string]any{
				"id":         id,
				"title":      defaultSessionTitle,                          // 先占位；下方并行解析后原地填
				"updated_at": sessionUpdatedAt(storeDir, eventsDir, id, 0), // 冷磁盘会话：lastActive 无 → 文件 mtime 回退
				"pinned":     sessionPins.isPinned(wsKey, id),
			})
			jobs = append(jobs, diskTitleJob{idx: len(out) - 1, path: path, id: id, modNs: modNs, size: size})
		}
		// 标题解析并行做：每个无缓存会话要读 256KB 尾部；199 个会话串行在冷页缓存
		// + checkpoint 写盘时实测 5.3s，是 new_session 响应 6–10s 的主项。
		// 8 worker 把首次扫描压到亚秒级；之后的 list 直接命中 diskTitles（~ms）。
		if len(jobs) > 0 {
			workers := 8
			if len(jobs) < workers {
				workers = len(jobs)
			}
			sem := make(chan struct{}, workers)
			var wg sync.WaitGroup
			for _, job := range jobs {
				job := job
				wg.Add(1)
				sem <- struct{}{}
				go func() {
					defer wg.Done()
					defer func() { <-sem }()
					out[job.idx]["title"] = resolveDiskSessionTitle(wsKey, job.path, job.id, job.modNs, job.size)
				}()
			}
			wg.Wait()
		}
	}
	// updated_at 降序；相同 → id 降序（前端只防御性再排）
	sort.Slice(out, func(i, j int) bool {
		ui := toInt64(out[i]["updated_at"])
		uj := toInt64(out[j]["updated_at"])
		if ui != uj {
			return ui > uj
		}
		return str(out[i], "id") > str(out[j], "id")
	})
	return out
}

// sessionUpdatedAt 会话最近活跃时刻：内存值优先，否则回退事件/会话文件的 mtime。
//
// 目录由调用方给（而不是 runtime）：插件已卸载时没有 runtime，但磁盘上的会话
// 仍要能列出并显示时间（09 §4.2「会话保留、只读、可手动删」）。
func sessionUpdatedAt(storeDir, eventsDir, id string, lastActive int64) int64 {
	if lastActive > 0 {
		return lastActive
	}
	if fi, err := os.Stat(filepath.Join(eventsDir, id+".jsonl")); err == nil {
		return fi.ModTime().UnixMilli()
	}
	// 封存的（.gz）：mtime = 压缩时刻 ≈ 最后一次写入时刻（够用）。
	if fi, err := os.Stat(filepath.Join(eventsDir, id+".jsonl"+eventslog.GzSuffix)); err == nil {
		return fi.ModTime().UnixMilli()
	}
	if fi, err := os.Stat(filepath.Join(storeDir, id+".jsonl")); err == nil {
		return fi.ModTime().UnixMilli()
	}
	return 0
}

// resolveLiveSessionTitle 活跃会话标题（优先级：Session 内存 AI 标题（含恢复注入）
// > titles.json 缓存 > 首条 user 文本截断 > "New Chat"）。供 listSessions 与 mesh
// 标题桥共用。
func resolveLiveSessionTitle(wsKey string, bs *bridgeSession, id string) string {
	// 用户手动重命名优先（跨端共享；桌面端仍可用 localStorage 覆盖）
	if manual := sessionManualTitles.get(wsKey, id); manual != "" {
		return manual
	}
	if bs != nil && bs.s != nil {
		if ai := bs.s.AITitle(); ai != "" {
			return ai
		}
	}
	if ai := sessionTitles.get(wsKey, id); ai != "" {
		return ai
	}
	if bs == nil {
		return defaultSessionTitle
	}
	first := firstUserText(bs.s.Messages())
	if first != "" {
		return truncateTitle(first)
	}
	return defaultSessionTitle
}

// diskTitleEntry 磁盘会话标题缓存项（mtime+size 变化即失效）。
//
// 为什么不写进 titles.json：titles.json 的语义是「AI 标题是否存在」，是标题生成
// 门控（见 sessionTitles.set / 标题生成触发）；把「首条 user 文本」写进去会让生成器
// 误以为已有 AI 标题而永久不生成。所以 fallback 标题只放进程内缓存。
type diskTitleEntry struct {
	modNs int64
	size  int64
	title string
}

var diskTitles sync.Map // key: wsKey+"\x00"+sessionID

func diskTitleKey(wsKey, id string) string { return wsKey + "\x00" + id }

// resolveDiskSessionTitle 冷磁盘会话标题（无进程内 Session；读 jsonl 首条 user 文本
// 与 meta 里的 AI 标题）。优先级同 resolveLiveSessionTitle：AI 标题（缓存 → jsonl meta）
// > 首条 user 文本截断 > "New Chat"。
//
// modNs/size 来自 listSessions 的 DirEntry.Info()：标题是展示用的弱一致数据，但
// 每次 list 重读 199×256KB 尾部在 checkpoint 写盘期实测 5.3s（new_session 响应
// 6–10s 的主项）。文件没变（mtime+size 相同）就直接用上次结果。
func resolveDiskSessionTitle(wsKey, path, id string, modNs, size int64) string {
	if manual := sessionManualTitles.get(wsKey, id); manual != "" {
		return manual
	}
	if ai := sessionTitles.get(wsKey, id); ai != "" {
		return ai
	}
	key := diskTitleKey(wsKey, id)
	if v, ok := diskTitles.Load(key); ok {
		if e, ok := v.(diskTitleEntry); ok && e.modNs == modNs && e.size == size {
			return e.title
		}
	}
	// jsonl meta 尾扫（AI 标题权威源；titles.json 缓存丢失/未同步时兜底）
	title := ""
	if t := readMetaTitleFromFile(path); t != "" {
		title = t
	} else if first := firstUserTextFromFile(path); first != "" {
		title = truncateTitle(first)
	} else {
		title = defaultSessionTitle
	}
	diskTitles.Store(key, diskTitleEntry{modNs: modNs, size: size, title: title})
	return title
}

// readMetaTitleFromFile 读 jsonl meta 里的 AI 标题（session 包导出实现）。
func readMetaTitleFromFile(path string) string {
	return session.ReadMetaFromFile(path)
}

// liveTitle 进程内活跃会话标题（读内存不读盘）。保留签名供 mesh 标题桥使用；
// 标题优先 AI 生成（wsKey 从 bs.workspace 反推）。
func liveTitle(bs *bridgeSession, id string) string {
	if bs == nil {
		return defaultSessionTitle
	}
	return resolveLiveSessionTitle(workspaceKey(bs.workspace), bs, id)
}

// firstUserText 取消息列表里第一条非空 user 文本（AI 标题触发判定与标题回退共用）。
func firstUserText(msgs []core.Message) string {
	for _, m := range msgs {
		if m.Role != core.User {
			continue
		}
		for _, c := range m.Content {
			if c.Type == core.ContentTypeText {
				if t := titleTextFromUserInput(c.Content); t != "" {
					return t
				}
			}
		}
	}
	return ""
}

// truncateTitle 标题截断（24 字符 + 省略号；AI 标题由生成侧限 15 字符）。
func truncateTitle(t string) string {
	if len(t) > 24 {
		t = t[:24] + "…"
	}
	return t
}

// restoredMessages：恢复会话时把 Messages() 转成 UI 可渲染形状（user/assistant 文本轮 +
// 图片内容块）。2026-08-22：携带完整图片块（type/content/mime_type）—— 此前只拼文本，
// 纯图片消息还会被整条丢弃（Text==""），导致「历史恢复时图片丢失」。
func restoredMessages(s *session.Session) []map[string]any {
	var out []map[string]any
	for _, m := range s.Messages() {
		if m.Role != core.User && m.Role != core.Assistant {
			continue
		}
		var text string
		var contents []map[string]any
		for _, c := range m.Content {
			switch c.Type {
			case core.ContentTypeText:
				text += c.Content
			case core.ContentTypeImage:
				contents = append(contents, map[string]any{"type": "image", "content": c.Content, "mime_type": c.MimeType})
			}
		}
		if len(m.ToolCalls) > 0 {
			continue
		}
		if strings.TrimSpace(text) == "" && len(contents) == 0 {
			continue
		}
		msg := map[string]any{"role": string(m.Role), "text": text}
		if len(contents) > 0 {
			msg["contents"] = contents
		}
		out = append(out, msg)
	}
	return out
}

// buildSubagentRegistry 构建工作区自定义 subagent 注册表（低 → 高，同名高层覆盖）：
//
//	~/.claude/agents        Claude Code 兼容层（宽松解析，最低：外部产品只读）
//	~/.go-code/agents       全局 go-code 命名空间（兼容旧路径）
//	~/.agents/agents        全局通用 Agent Skills 命名空间（跨工作区）
//	{ws}/.claude/agents     工作区 Claude Code 兼容层（宽松解析）
//	{ws}/agents             工作区 go-code 命名空间（兼容旧路径）
//	{ws}/.agents/agents     工作区通用 Agent Skills 命名空间（最高）
//
// 优先级：工作区 > 全局；同作用域内通用协议（.agents）> 自家旧路径（.go-code）>
// 外部兼容层（.claude，永不覆盖自家定义）。
func buildSubagentRegistry(ws string) *subagent.DefinitionRegistry {
	reg, err := subagent.NewLayeredDefinitionRegistry(
		subagent.Layer{Dir: claudeSubagentsDir(), Lenient: true},
		subagent.Layer{Dir: globalSubagentsDir()},
		subagent.Layer{Dir: globalAgentSubagentsDir()},
		subagent.Layer{Dir: filepath.Join(ws, ".claude", "agents"), Lenient: true},
		subagent.Layer{Dir: filepath.Join(ws, "agents")},
		subagent.Layer{Dir: filepath.Join(ws, skills.AgentDirName, "agents")},
	)
	if err != nil {
		return reg // 目录不可读：空注册表（功能降级，不影响其他命令）
	}
	return reg
}

// skillList 取工作区注册表全部技能元数据（含 Enabled 标志，宿主 UI 展示；远端技能附来源）。
//
// caps 非 nil 时额外给出 unavailable_reason（按**会话选中模型**判定的能力不足原因）：
// 面板要能区分「用户禁用」和「当前模型用不了」—— 后者写成"已禁用"会让用户
// 去技能面板反复开关，而真正要换的是模型。nil = 旧口径（只看启用集）。
func (m *manager) skillList(wsPath string, caps *skills.Capabilities) []map[string]any {
	wsRT := m.runtime(wsPath)
	if wsRT == nil {
		// 插件虚拟 Project 未装配：命令层已前置拒绝（respPluginNotReady），这里是纵深防御
		// ——本函数也被 /command 与面板复用，任何一条路径都不该在这里 nil 解引用。
		return []map[string]any{}
	}
	reg := wsRT.skills
	src := m.remoteSources()
	out := []map[string]any{}
	for _, d := range reg.AllFor(caps) {
		item := map[string]any{"name": d.Name, "description": d.Description, "enabled": d.Enabled}
		if !d.Requires.Empty() {
			item["requires"] = map[string]any{"input": d.Requires.Input, "tools": d.Requires.Tools}
		}
		if why := reg.UnavailableFor(d.Name, caps); why != "" {
			item["unavailable_reason"] = why
		}
		if s, ok := src[d.Name]; ok {
			item["source"] = s // 远程安装的技能：展示来源（SkillsPage 区分远端）
		}
		out = append(out, item)
	}
	return out
}

// sessionSkillCapabilities 某会话当前的能力面（skills 命令用；会话不存在 → nil = 不过滤）。
// 与 loop 里的那份**同源同算法**（skillCapabilitiesFor），只是这里按会话读 model/provider。
func (m *manager) sessionSkillCapabilities(wsPath, sid string) *skills.Capabilities {
	bs := m.get(wsPath, sid)
	if bs == nil {
		return nil
	}
	// 读装配期存下的那份（buildLoop 里算完立刻写入）：与 loop 注入清单的**同一对象**。
	// 重算会引入第二个事实源（persona → 工具集的映射、MCP/插件是否启用都要重判一次），
	// 而漂移的表现是「面板说可用、模型加载失败」，最难排查。
	return bs.skillCaps
}

// persistSkillsDisabled 从注册表当前状态同步持久化禁用集（skill_toggle 后调用）。
// 写盘失败（目录权限等）只记日志：开关本身已生效，不该因为持久化问题回滚用户操作；
// 但必须可见——静默失败会让「禁用」在重启后失效且无从排查。
func (m *manager) persistSkillsDisabled(wsPath string) {
	wsRT := m.runtime(wsPath)
	if wsRT == nil {
		return // 未装配：没有可持久化的注册表状态（命令层已前置拒绝）
	}
	reg := wsRT.skills
	var disabled []string
	for _, d := range reg.All() {
		if !d.Enabled {
			disabled = append(disabled, d.Name)
		}
	}
	if err := saveSkillsDisabled(wsPath, disabled); err != nil {
		fmt.Fprintf(os.Stderr, "⚠ 技能禁用集持久化失败（%s）: %v\n", skillsEnabledPath(wsPath), err)
	}
}

// —— 远程技能下载（2026-08-15）：exec git 拉取 + 全局/工作区双作用域 ——
// remoteEnv 远程技能安装环境（全局技能根双路径 + 来源清单 + 市场清单）。
func (m *manager) remoteEnv() remote.Env {
	return remote.Env{
		AgentSkillsDir:  agentSkillsDir(),
		GlobalSkillsDir: globalSkillsDir(),
		ManifestPath:    homeCfgPath("remote-skills.json"),
		MarketplacePath: homeCfgPath("marketplaces.json"),
	}
}

// remoteSources 已安装远程技能名 → 来源 URL（skillList/skill_get 展示来源）。
func (m *manager) remoteSources() map[string]string {
	out := map[string]string{}
	for _, it := range remote.List(m.remoteEnv()) {
		out[it.Name] = it.Source
	}
	return out
}

// rebuildSkills 重建单工作区技能注册表 + 会话 loop（工作区作用域安装/卸载后生效）。
func (m *manager) rebuildSkills(wsPath string) {
	ws := m.runtime(wsPath)
	if ws == nil {
		return // 插件虚拟 Project 未装配：没有注册表可重建（见 respPluginNotReady）
	}
	ws.mu.Lock()
	ws.skills = buildSkillsRegistry(wsPath)
	ws.mu.Unlock()
	m.rebuildWorkspace(wsPath)
}

// rebuildSubagents 重建单工作区自定义 subagent 注册表 + 会话 loop
// （工作区新增/修改定义文件后生效，/reload_skills 触发）。
func (m *manager) rebuildSubagents(wsPath string) {
	ws := m.runtime(wsPath)
	if ws == nil {
		return // 同上：未装配的虚拟 Project 没有可重建的定义表
	}
	ws.mu.Lock()
	ws.subagents = buildSubagentRegistry(wsPath)
	ws.mu.Unlock()
	m.rebuildWorkspace(wsPath)
}

// rebuildAllSubagents 全局自定义 subagent 变更：全部工作区重新扫描 + 重建。
func (m *manager) rebuildAllSubagents() {
	m.mu.Lock()
	paths := make([]string, 0, len(m.workspaces))
	for p := range m.workspaces {
		paths = append(paths, p)
	}
	m.mu.Unlock()
	for _, p := range paths {
		m.rebuildSubagents(p)
	}
}

// rebuildAllSkills 全局技能安装/卸载：全部工作区重新扫描 + 重建（新技能全局可见）。
func (m *manager) rebuildAllSkills() {
	m.mu.Lock()
	paths := make([]string, 0, len(m.workspaces))
	for p := range m.workspaces {
		paths = append(paths, p)
	}
	m.mu.Unlock()
	for _, p := range paths {
		m.rebuildSkills(p)
	}
}

// —— MCP（2026-08-15）：每工作区 Manager + mcp_list/set/refresh ——
// parseMCPConfig 解析 mcp_set 的 servers payload（map[string]any → 配置表，校验归一化）。
func parseMCPConfig(raw any) (map[string]mcp.ServerConfig, error) {
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("mcp: servers 解析失败: %w", err)
	}
	var cfg map[string]mcp.ServerConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("mcp: servers 非法 JSON: %w", err)
	}
	out := make(map[string]mcp.ServerConfig, len(cfg))
	for name, c := range cfg {
		// 名字是引擎工具名的分隔段（mcp__<server>__<tool>）：禁 "__" 才能保证
		// (server, tool) → 引擎名 是单射的（见 mcp.ValidateServerName）。
		if err := mcp.ValidateServerName(name); err != nil {
			return nil, err
		}
		norm, err := c.Validate()
		if err != nil {
			return nil, err
		}
		out[name] = norm
	}
	return out, nil
}

// MCP 配置来源标签（Layer.Source → ServerStatus.Source → mcp_list 的 source 字段）。
const (
	mcpLayerUser    = "user"    // 用户级：~/.go-code/settings.json（MCP tab 管理，跨工作区）
	mcpLayerProject = "project" // 项目级：{ws}/.mcp.json 与 {ws}/.go-code/settings.json
)

// mcpConfigLayers MCP 配置分层（低 → 高优先级，同名后层覆盖前层）：
//  1. 用户级 ~/.go-code/settings.json（Electron main 写盘；MCP tab 全量保存的来源）
//  2. 项目级 {ws}/.mcp.json（Claude Code 项目级约定，跨工具可复用）
//  3. 项目级 {ws}/.go-code/settings.json（go-code 原生项目配置，最高优先；
//     为将来项目级 settings 打底——后续新增段（hooks/plugins 等）沿用这条读取链）
//
// 项目层既能整体覆盖用户层同名服务器，也能用 "enabled": false 关闭用户层某台服务器。
//
// 变更自动生效：三层文件由 fsnotify 监听（mcp_watch.go）——新建/改写/原子替换都热应用；
// 坏文件沿用上次有效内容（mcp/loader.go 的 Loader）。
//
// ⚠ 安全语义：项目层配置文件随仓库分发，其中的 stdio command 会在连接时**直接执行**
// 且继承本进程环境变量（含 provider key）。当前**无 project trust 门禁**——打开某仓库
// 即接受其 MCP 配置（用户决策 2026-09：v1 先打通分层；门禁/批准 UI 留作后续）。
// 与 Claude Code 的 `.mcp.json` 需批准不同，此处是「clone 即可执行」；同理 agent 的文件
// 工具也能写这两个文件 → 下轮会话即生效（配置变更无「需再批准」这道闸）。改进先于此处增门禁。
func mcpConfigLayers(ws string) []mcp.Layer {
	layers := []mcp.Layer{{Path: homeCfgPath("settings.json"), Source: mcpLayerUser}}
	return append(layers, projectMCPLayers(ws)...)
}

// projectMCPLayers 单个工作区的项目层（低 → 高：.mcp.json < .go-code/settings.json）。
func projectMCPLayers(ws string) []mcp.Layer {
	return []mcp.Layer{
		{Path: filepath.Join(ws, ".mcp.json"), Source: mcpLayerProject},
		{Path: filepath.Join(ws, ".go-code", "settings.json"), Source: mcpLayerProject},
	}
}

// applyMCPConfig 把新配置应用到全部已存在工作区的管理器：payload = **用户层**全量
// （MCP tab 保存内容），每工作区再叠加该项目自己的分层——项目层依旧覆盖用户层。
// 不可直接 SetConfig(payload)：那会把项目层服务器从活管理器里抹掉（要重启才回来）。
// 新工作区由 runtime() 读同一套分层获得。
//
// 走 Loader（同 watcher 一条链）：项目层坏文件沿用上次有效；内容与上次相同时不碰连接。
// 调用方随后 rebuildAll（工具面变更立即生效）。
func (m *manager) applyMCPConfig(cfg map[string]mcp.ServerConfig) {
	m.mu.Lock()
	wss := make([]*workspaceRuntime, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		wss = append(wss, ws)
	}
	m.mu.Unlock()
	for _, ws := range wss {
		m.syncMCPLayers(ws, cfg, mcpLayerUser, projectMCPLayers(ws.path)...)
	}
}

// buildSpawnLoop 子 agent 运行时（agent_spawn 的后台执行器）：
// 继承主 Agent 的全部工具（共享同一 ToolEngine 实例 eng——任何注册进主引擎的工具，
// 包括 bash/write/edit/agent_*/todo 等，子任务同样可见可用）。不再构建独立只读工具集，
// 对齐"Spawn 继承主 Agent 所有工具"。model/effort 复用主会话当前配置：
// SubAgent 与主 Agent 同模型同强度（switch_model/switch_effort/set_provider
// 重建时随 buildLoop 同步跟随）。
//
// 子 agent 的"人设/任务"完全由主 agent 生成的 agent_spawn task 参数承载（任务即 Prompt，
// 工具描述强制其自包含、含角色/约束/输出格式）。2026-08-25 起系统提示词与主会话统一：
// WithBaseSystemPrompt(DesktopCodePromptV2) 替换 SDK DefaultSystemPrompt——即
// "简洁契约（Harness/Background Tasks/Change discipline/Reporting）+ 动态 TaskPrompt"，
// 子 agent 的 system = DesktopCodePromptV2 + 工作目录/AGENTS.md/技能 + task（第一条 User 消息）。
//
// 2026-08-29：等价重构为 buildPersonaLoop(persona="")——agent_spawn 无 persona
// 参数，行为逐字节不变（见 buildPersonaLoop）。
// 2026-08-30：注入技能清单（sk）——子 agent 可用技能（load_skill 工具已在共享主引擎）；
// 不注入 subagent 清单（防递归：子 agent 不派生子 agent）。
func buildSpawnLoop(eng *tools.Engine, workspace, sid string, pc *providerConfig, prov, model, effort string, sk *skills.Registry) *agents.AgentLoop {
	return buildPersonaLoop(eng, workspace, sid, pc, prov, model, effort, "", sk)
}

// codeAgentHost 三个 loop 装配点的可寻址标识（C7 装配断言按宿主逐个断言，缺一即红）。
type codeAgentHost string

const (
	hostMainLoop    codeAgentHost = "buildLoop"
	hostSpawnLoop   codeAgentHost = "buildPersonaLoop"
	hostExploreLoop codeAgentHost = "buildExploreLoop"
)

// codeAgentCompressThreshold 自动压缩触发阈值（占上下文窗口比例）的**默认值**。
// 默认 0.8：2026-08-30 D1/D2 曾试 0.8→0.72 提前压缩，实测子 Agent 高频压缩 + 重读循环，
// 已回退；用户 2026-09-18 再次明确「压缩阈值不改，就保持」。三宿主共用同一常量
// ——C7 的装配断言钉住它：谁想再动，必须先让测试红起来，而不是悄悄改一处。
//
// 2026-10 起该值可在设置面板改（settings.json agent.compress_threshold）：
// 常量退化为「用户未配置时的默认」，三宿主的**未配置**行为逐字节不变。
const codeAgentCompressThreshold = 0.8

// codeAgentCompressThresholdFor 三宿主共用的生效阈值：读 settings 的
// agent.compress_threshold，未配置/非法 → 默认。
func codeAgentCompressThresholdFor() float64 {
	return loadAgentSettings().compressThreshold()
}

// compressTorOptions 三宿主（buildLoop / buildPersonaLoop / buildExploreLoop）共用的
// LLMCompressor 选项集 —— 压缩器配置的**单一事实源**。
//
// 为什么提取（2026-10）：这三处的压缩器参数原本各写一遍（窗口、档位、重试策略、
// 输出上限、关思考判定注册表…）。"三宿主一致"靠人眼维持，而漏一项的后果不在单元
// 测试里暴露（Explore/子 agent 的上下文会无限增长、或压缩判定读不到宿主的模型
// 标注）。合成一个函数 + 一条装配断言（TestCompressorOptionsWiredForAllHosts）
// 把「谁改漏了谁先让测试红」落到实处。
//
// 参数语义：
//   - prov/model/sid：压缩调用同主会话的 provider 归属、模型与会话 id
//     （网关要求辅助/子请求同样带 x-opencode-session，同 id 才能复用路由与缓存前缀）
//   - reg：关思考判定的注册表，**必须是 bridge 那一个实例**（pc.registry）——
//     用户为自建模型补的 thinking_force_on / toggle-only 标注只存在于它里面。
func compressTorOptions(prov, model, sid string, pc *providerConfig) []agents.LLMCompressorOption {
	return []agents.LLMCompressorOption{
		// 2026-12 客户端类：压缩与主会话同策略 —— 不限总时限（0）+ 首事件闸默认关
		//（settings 显式 >0 才开）+ 空闲预算 3min（agents.LLMCompressor.StallTimeout，
		// 从请求发出即计时）+ 最多 3 次尝试、阶梯退避 1s/2s
		//（HTTP 层 ResponseHeaderTimeout=60s 仅等响应头的传输层兜底）。
		agents.WithCompressTimeout(0), agents.WithCompressMaxRetries(3), agents.WithCompressBackoff(agents.SteppedBackoff(time.Second, 2*time.Second)), agents.WithKeepRecentMessages(10),
		agents.WithSummaryVersion(3), agents.WithCompressorRetryOnMissingSection(true),
		// 首字预算（2026-10-11）：与主对话**同一份** settings 值 —— 三宿主的压缩器都经
		// 本函数构造，故在此注入即可全覆盖（无需逐个装配点接线，也就不会漏）。对齐
		// codeAgentTuning.firstChunkTimeout（主对话侧同源同值）。
		compressFirstChunkTimeout(),
		// 摘要输出上限 = 模型真实 max_tokens（与主对话一致）：默认 8192 对
		// 1M 窗口 / 560K 输入的手动 summary 必然 finish_reason=length 截断失败。
		agents.WithSummaryMaxTokens(pc.maxTokensForIn(prov, model)),
		agents.WithSummaryContextWindow(pc.windowForIn(prov, model)),
		agents.WithCompressProviderName(prov), agents.WithCompressSessionID(sid),
		// 关思考判定（2026-10）：读**同一个**注册表 —— 用户对自定义模型补的
		// thinking_force_on / toggle-only 标注只在 bridge 这个实例里，另建注册表
		// 读不到 → 把关不掉的模型判成「可关」→ 发 disabled 被上游 400。
		agents.WithCompressRegistry(pc.registry),
	}
}

// codeAgentTuning 三宿主 loop 装配点上「易失的可调项」值类型（C7）。纯值 + 纯函数：
// 装配点只经 options() 生成 agents.Option，测试可直接断言字段与应用结果（无需
// agents 暴露 getter —— AgentLoop 的 Config 私有持有，装配后读不回来）。
//
// 为何把这三项单独提出来（它们都是「曾经在生产悄悄失效」的类型）：
//   - postToolNudge：agents.WithPostToolNudgeEnabled 入库后**只有测试接线、生产从未开启**
//     （2026-09-18 第三批 C1/A1a 才接上）⇒「看起来有、实际失效」的第三类样本本身
//     （2026-09-18 第三批的教训：宁可少一个开关，也不要一个「看起来有、实际失效」的
//     开关；B4 收尾门控正因它的前车之鉴而拒绝加
//     Config 开关）。触发条件极窄：仅「刚发生工具轮 + 本回归模型内容为空」时注入一次
//     （per-Run 仅一次）；空回复轮在任何宿主都不是合法结果 ⇒ 不给正常 run 增加轮次。
//   - goalAlignmentRounds：主会话接线到 settings 的 loadAgentSettings().ReminderRounds
//     （值随设置变）；子宿主**刻意不接线**（保持 agents 缺省 0 = 禁用）。
//   - compressThreshold：见 codeAgentCompressThreshold 注释。
//   - firstChunkTimeout（2026-10-11 新增，2026-12 改为默认关）：WithFirstChunkTimeout
//     曾与 postToolNudge 同病 —— **零生产接线**，桌面端三宿主全吃 agents 默认值，用户
//     无法覆盖。2026-12 客户端类口径：默认 0 = 不设激进 TTFT 闸（空闲由
//     StreamStallTimeout 3min 统一兜底），只有用户显式配置 >0 才启用更早的首事件闸。
//     走本结构 = 单一事实源生成选项 + assembly_wiring_test.go 钉住三宿主接线。
//     取值 = loadAgentSettings().firstChunkTimeout()（默认 0；显式 >0 才生效）。
//     三宿主同值（含压缩器，见 compressFirstChunkTimeout：run 内第二个 LLM 调用点）。
type codeAgentTuning struct {
	postToolNudge bool
	// goalAlignmentRounds 非 nil = 本宿主接线 WithGoalAlignmentReminderRounds(该值)；
	// nil = 不传该选项（保持 agents 缺省 0 = 禁用）。用指针而非 0 值哨兵：0 本身是
	// 合法取值（显式禁用），与「本宿主不接线」必须可区分。
	goalAlignmentRounds *int
	compressThreshold   float64
	// firstChunkTimeout >0 = 本宿主接线 WithFirstChunkTimeout(该值)。恒 >0
	// （firstChunkTimeout() 对缺失/0/负/越界一律兜底 90s）—— 0 值 = 「立即超时」，
	// 绝不是合法策略，故不需要指针区分「未配置」。
	firstChunkTimeout time.Duration
	// asyncPromoteAfter 长工具自动摘离阈值（0 = 关；settings 的
	// agent.async_promote_after_seconds，见 providers.go asyncPromoteAfterOf）。
	asyncPromoteAfter time.Duration
}

// asyncPromoteOption 自动摘离阈值的装配项：0 = 不接线（引擎/loop 两级的默认都是「关」）。
//
// 这一项改变的是**回合结构**（一次调用 → 占位 + 稍后回传），必须由用户显式打开，
// 不能混进默认开的那一组。
func (c codeAgentTuning) asyncPromoteOption() []agents.Option {
	if c.asyncPromoteAfter <= 0 {
		return nil
	}
	return []agents.Option{agents.WithAsyncPromoteAfter(c.asyncPromoteAfter)}
}

// codeAgentTuningFor 返回某宿主的可调项取值（单一事实源）。
// 与提取前逐项一致：postToolNudge 三宿主全开；goalAlignmentRounds 仅主会话（值 =
// 装配时读 settings 的 loadAgentSettings().ReminderRounds，与提取前同一时点）；
// 压缩阈值三宿主同一来源（settings 的 agent.compress_threshold，未配置 → 默认）；
// firstChunkTimeout 三宿主同源同值（settings 的 agent.first_chunk_timeout，未配置 → 90s）。
func codeAgentTuningFor(host codeAgentHost) codeAgentTuning {
	t := codeAgentTuning{
		postToolNudge:     true,
		compressThreshold: codeAgentCompressThresholdFor(),
		firstChunkTimeout: loadAgentSettings().firstChunkTimeout(),
		asyncPromoteAfter: asyncPromoteAfterOf(loadAgentSettings().AsyncPromoteAfterSec),
	}
	if host == hostMainLoop {
		rounds := loadAgentSettings().ReminderRounds
		t.goalAlignmentRounds = &rounds
	}
	return t
}

// options 把可调项值翻译成 agents.Option —— 装配点生成这几项选项的唯一入口。
// 提炼安全性（重构等价性）：agents 的每个 With* 都是纯 setter（只写自己的 Config
// 字段、不读其它字段），故选项在切片中的先后次序不影响最终 Config；与其余 With*
// 的相对位置同样无关。逐项对应关系：postToolNudge → WithPostToolNudgeEnabled()；
// goalAlignmentRounds → WithGoalAlignmentReminderRounds(n)（仅接线时）；
// compressThreshold → WithCompressThreshold(t)；
// firstChunkTimeout → WithFirstChunkTimeout(d)（恒接线；压缩器侧另经
// compressFirstChunkTimeout 注入同一值）；
// asyncPromoteAfter → WithAsyncPromoteAfter(d)（仅接线时）。
//
// 放在这里而不是各 build*Loop 里逐个 append：主会话与两个子 agent（spawn /
// explore）走同一套装配入口，漏掉任何一个就意味着该 loop 的上下文不受治理
// （子 agent 同样会读文件、跑命令、截图）。
func (t codeAgentTuning) options() []agents.Option {
	opts := make([]agents.Option, 0, 5)
	if t.postToolNudge {
		opts = append(opts, agents.WithPostToolNudgeEnabled())
	}
	if t.goalAlignmentRounds != nil {
		opts = append(opts, agents.WithGoalAlignmentReminderRounds(*t.goalAlignmentRounds))
	}
	opts = append(opts, agents.WithCompressThreshold(t.compressThreshold))
	if t.firstChunkTimeout > 0 {
		opts = append(opts, agents.WithFirstChunkTimeout(t.firstChunkTimeout))
	}
	opts = append(opts, t.asyncPromoteOption()...)
	return opts
}

// compressFirstChunkTimeout 压缩器侧的首字预算选项：与主对话**同一份值**注入
// （LLMCompressor 是 run 内的第二个 LLM 调用点，自动压缩无首字挂死 = 整个会话静默，
// 策略必须与主对话同源，否则会出现「主对话 90s 被切 / 压缩没人管」的漂移）。
// 当前不按 provider 区分（首字预算是全局 agent 段设置），故不取 prov/model 形参；
// 未来若改成 per-provider 覆盖，在此函数内接参即可，调用点不受影响。
func compressFirstChunkTimeout() agents.LLMCompressorOption {
	return agents.WithCompressFirstChunkTimeout(loadAgentSettings().firstChunkTimeout())
}

// buildPersonaLoop 子 agent 运行时（spawn_agent 的按定义执行器）：
// 在 buildSpawnLoop 全部配置基础上，persona 非空时经 WithSystemPrompt 注入
// 产品层（自定义 subagent 定义文件正文 = 人设）。Base 层仍为
// DesktopCodePromptV2（简洁契约）——与 agent_spawn 完全同构，仅多一层人设；
// persona="" 时与旧 buildSpawnLoop 逐字节等价（不追加任何 Option）。
// sk 为技能注册表（与主会话同一实例）：注入技能发现清单（渐进披露），
// 子 agent 经 load_skill 激活技能；不注入 subagent 清单（防递归）。
//
// mem（可选，最多一个）：给「声明了 memory: true」的子 agent 注入**它自己那份**
// auto memory。官方 memory#how-it-works：
//
//	"The main conversation's auto memory isn't loaded into subagents …
//	 A subagent's own auto memory, enabled with the subagent `memory` field,
//	 is a separate directory."
//
// 用可变参数而不是加位置参数：两个既有调用点里只有一个需要它，加位置参数会让另一个
// 也变成 `nil, ""` 的噪音。mem.Name == "" 即不注入。
func buildPersonaLoop(eng *tools.Engine, workspace, sid string, pc *providerConfig, prov, model, effort, persona string, sk *skills.Registry, mem ...personaMemory) *agents.AgentLoop {
	if effort == "" {
		effort = string(provider.ReasoningEffortLevelLow)
	}
	opts := []agents.Option{
		agents.WithProvider(pc.newProvider(prov)),
		agents.WithProviderName(prov),
		agents.WithModel(model),
		agents.WithToolEngine(eng),                              // 共享主 Agent 引擎 → 继承其全部工具
		agents.WithBaseSystemPrompt(prompt.DesktopCodePromptV2), // 与主会话共用简洁契约
		agents.WithReasoningEffort(provider.ReasoningEffortLevel(effort)),
		// 2026-12 客户端类超时/重试（与主 loop 一致）：首事件闸默认关，空闲预算 3min
		//（从请求发出即计时），HTTP 层 60s 仅等响应头；不限总时限（LLMTimeout 0）；
		// 最多 3 次尝试、阶梯退避 1s/2s；已产出内容后不自动重试。见 buildLoop 注释。
		agents.WithLLMTimeout(0),
		agents.WithMaxRetries(3),
		agents.WithRetryBackoff(agents.SteppedBackoff(time.Second, 2*time.Second)),
		agents.WithAgentMDDir(workspace),              // 子任务共享工作区 AGENTS.md/CLAUDE.md
		agents.WithUserAgentMDDir(globalAgentMDDir()), // 用户级 ~/.agents/AGENTS.md（优先级低于工作区层）
		agents.WithWorkingDir(workspace),              // Current Workspace 环境层：声明子任务文件操作根目录
		agents.WithSkills(sk),                         // 技能发现清单注入 system（渐进披露；与主会话同实例，启用过滤一致）
		// 能力面按**共享引擎的实际工具集**算（子 agent 继承主 Agent 全部工具，所以与主
		// 会话通常同结果；但 keep it computed —— 引擎是可变的，凭"应该一样"写死会在
		// 将来给子 agent 裁工具时静默错位）。模型同为父会话选中的那个。
		agents.WithSkillCapabilities(skillCapabilitiesFor(pc, prov, model, eng)),
		// 2026-08-22：拷贝主 Agent 的上下文窗口与压缩配置（**拷贝而非共享**）——
		// 此前子 loop 缺省（无窗口/无压缩器），长任务上下文无限增长、必然撞超限。
		// 独立 NewLLMCompressor 实例：与主 loop 的压缩器互不影响（各自状态/调用互不干扰）。
		agents.WithMaxTokens(pc.maxTokensForIn(prov, model)),
		agents.WithContextWindow(pc.windowForIn(prov, model)),
		// 压缩配置（V2 的 A/B 对照见 docs/summary/压缩PromptV2优化分析-2026-08-30.md
		// 附录 C）：参数集与主会话/Explore 共用 compressTorOptions（单一事实源，
		// 装配断言见 TestCompressorOptionsWiredForAllHosts）。
		agents.WithCompressor(agents.NewLLMCompressor(pc.newProvider(prov), model,
			compressTorOptions(prov, model, sid, pc)...)),
		// 子 agent 的会话标识（与父会话同 id；Responses prompt cache key +
		// OpenCode Go 网关 x-opencode-session 用）。
		agents.WithSessionID(sid),
	}
	// C7：易失可调项（postToolNudge / 压缩阈值）——装配点只经该值类型生成选项，
	// 装配断言（assembly_wiring_test.go）钉住「机制不会被悄悄关掉」。理由见 codeAgentTuning。
	opts = append(opts, codeAgentTuningFor(hostSpawnLoop).options()...)
	// 产品层：人设 + Computer Use 准则（若共享引擎含 computer_snapshot = 插件已启用，
	// 子 agent 继承全部工具 → 与主会话 buildLoop 对齐注入同一段桌面操控契约。
	// 2026-09 教训：子 agent 无契约时越界 bash 自救/盲试）。合并为单层 WithSystemPrompt。
	systemLayer := persona
	if eng != nil {
		if _, err := eng.GetTool(context.Background(), "computer_snapshot"); err == nil {
			systemLayer += computerPromptGuide + computerAppsGuide()
		}
	}
	if systemLayer != "" {
		opts = append(opts, agents.WithSystemPrompt(systemLayer))
	}
	// 子 agent 的独立 auto memory（官方：启用 memory 字段的那份是 separate directory）。
	// 惰性取 ctx：装配期 session 变量还为 nil（与 Step 4 钩子同一约束）。
	if len(mem) > 0 && mem[0].Host != nil && mem[0].Name != "" {
		mctx, mcancel := context.WithTimeout(mem[0].bgCtxOrBackground(), memoryResolveTimeout)
		inj := mem[0].Host.subagentInjection(mctx, workspace, mem[0].Name)
		mcancel()
		if inj != "" {
			opts = append(opts, agents.WithMemoryInjection(inj))
		}
	}
	// 采样默认（宿主决策 2026-08）：DeepSeek 显式 top_p=0.95 / temperature=1.0；OpenAI 厂商默认
	if temperature, topP := pc.samplingDefaults(); temperature != nil {
		opts = append(opts, agents.WithTemperature(*temperature), agents.WithTopP(*topP))
	}
	return agents.NewAgentLoop(opts...)
}

// exploreToolDescription subagent_explore 工具描述（专职用户问题分析）。
const exploreToolDescription = "Run a read-only Explore subagent to analyze a question against the workspace (read_file/grep/glob/bash; no edits). " +
	"Use it to understand/research before deciding — codebase questions, tracing a feature, gathering facts. " +
	"Returns task_id immediately; the analysis is pushed back when done, so keep working. " +
	"Use agent_spawn when the subagent must edit files or needs the full toolset."

// exploreToolEngine Explore 子 agent 的受限工具引擎：注入 read_file / grep / glob / bash
// + load_skill（技能渐进披露激活；2026-08-30 起 Explore 也能用技能，清单经 WithSkills 注入）。
// 不注入写变更工具（专职问题分析，不落写变更）。暴露为函数便于单测守卫工具集。
// exploreAllowedTools Explore 子 agent 允许的工具名（单一事实源：下面的装配循环与
// 能力面计算都读它，两处各写一份会漂移成「能力面以为有 bash、实际没注册」）。
var exploreAllowedTools = []string{"read_file", "grep", "glob", "bash"}

// exploreToolEngine Explore 子 agent 的窄工具集（read_file/grep/glob/bash + load_skill）。
// caps 由调用方按**本会话模型 + 本窄工具集**算好传入（能力面与清单必须同源，
// 见 skill_capability.go）。sk == nil 时不注册 load_skill。
func exploreToolEngine(workspace string, wd *workdir.State, sk *skills.Registry, caps *skills.Capabilities) *tools.Engine {
	// wd 为 nil 时（独立/测试用法）退化为「按本引擎新建」：与 newSessionEngineAt 同款兜底。
	// 不兜底的话，下面的 NewFileToolsWithWorkdir(nil) 会把文件工具锚到**进程 cwd**
	//（而不是本 explore 的工作区）⇒ 相对路径解析到别处。
	if wd == nil {
		wd = workdir.New(workspace)
	}
	allowed := make(map[string]bool, len(exploreAllowedTools))
	for _, n := range exploreAllowedTools {
		allowed[n] = true
	}
	eng := tools.NewToolEngine(tools.WithSpillDir(toolSpillDir("")))
	// 与主会话**共用**同一个 workdir.State ⇒ explore 子 agent 的 cd 落在
	// **自己的分区**（分区键 = 它的 task id）⇒ 不影响主 agent。
	for _, t := range builtin.NewFileToolsWithWorkdir(wd).Tools() {
		if allowed[t.Name()] {
			eng.RegisterTool(context.Background(), t)
		}
	}
	registerLoadSkill(context.Background(), eng, sk, caps, nil)
	return eng
}

// buildExploreLoop Explore 子 agent 运行时（subagent_explore 的执行器）：独立 SystemPrompt +
// 受限工具集（read_file / grep / bash / glob + load_skill，仅分析不落写变更）。model/effort
// 复用主会话当前配置。sk 为技能注册表（与主会话同一实例）：注入技能发现清单（渐进披露）。
func buildExploreLoop(workspace string, wd *workdir.State, sid string, pc *providerConfig, prov, model, effort string, sk *skills.Registry) *agents.AgentLoop {
	if effort == "" {
		effort = string(provider.ReasoningEffortLevelLow)
	}
	// 能力面用**窄工具集**（不是主会话那份）：Explore 只有四个只读/执行工具，
	// 声明 requires.tools: [bash] 的技能对它必须不可见（它确实跑不了）。
	// 同一份对象同时喂给清单（WithSkillCapabilities）与 load_skill（registerLoadSkill），
	// 保证「清单里没有的，工具也取不到」。
	exploreSkillCaps := skillCapabilitiesForTools(pc, prov, model, exploreAllowedTools)
	opts := []agents.Option{
		agents.WithProvider(pc.newProvider(prov)),
		agents.WithProviderName(prov),
		agents.WithModel(model),
		agents.WithToolEngine(exploreToolEngine(workspace, wd, sk, exploreSkillCaps)),
		agents.WithReasoningEffort(provider.ReasoningEffortLevel(effort)),
		// 2026-12 客户端类超时/重试（与主 loop 一致）：首事件闸默认关，空闲预算 3min
		//（从请求发出即计时），HTTP 层 60s 仅等响应头；不限总时限（LLMTimeout 0）；
		// 最多 3 次尝试、阶梯退避 1s/2s；已产出内容后不自动重试。
		agents.WithLLMTimeout(0),
		agents.WithMaxRetries(3),
		agents.WithRetryBackoff(agents.SteppedBackoff(time.Second, 2*time.Second)),
		agents.WithSystemPrompt(prompt.DesktopExploreV2),
		agents.WithAgentMDDir(workspace),               // 共享工作区 AGENTS.md/CLAUDE.md
		agents.WithUserAgentMDDir(globalAgentMDDir()),  // 用户级 ~/.agents/AGENTS.md（优先级低于工作区层）
		agents.WithWorkingDir(workspace),               // Current Workspace 环境层
		agents.WithSkills(sk),                          // 技能发现清单注入 system（渐进披露；与主会话同实例）
		agents.WithSkillCapabilities(exploreSkillCaps), // 与 load_skill 同一份能力面（窄工具集 + 本会话模型）
		// 2026-08-22：拷贝主 Agent 的上下文窗口与压缩配置（**拷贝而非共享**）——
		// 此前 Explore 子 loop 缺省（无窗口/无压缩器），长分析（大 grep/多文件）上下文
		// 无限增长、必然撞模型窗口。独立 NewLLMCompressor 实例：与主 loop 互不影响。
		agents.WithMaxTokens(pc.maxTokensForIn(prov, model)),
		agents.WithContextWindow(pc.windowForIn(prov, model)),
		// 压缩器参数与主会话/子 agent 共用 compressTorOptions（单一事实源，
		// 装配断言见 TestCompressorOptionsWiredForAllHosts）。
		agents.WithCompressor(agents.NewLLMCompressor(pc.newProvider(prov), model,
			compressTorOptions(prov, model, sid, pc)...)),
		// Explore 与父会话同会话 id（OpenCode Go 网关 x-opencode-session 用）。
		agents.WithSessionID(sid),
	}
	// C7：易失可调项（postToolNudge / 压缩阈值）——同上，装配断言钉住，理由见 codeAgentTuning。
	opts = append(opts, codeAgentTuningFor(hostExploreLoop).options()...)
	if temperature, topP := pc.samplingDefaults(); temperature != nil {
		opts = append(opts, agents.WithTemperature(*temperature), agents.WithTopP(*topP))
	}
	return agents.NewAgentLoop(opts...)
}

// newSessionEngine 主会话工具引擎：文件工具 + todo + agent_* + plan_submit + ask_user。
// bgCtx 提供 Session 级 ctx（后台任务生命周期），reg 为 Session 共享的任务注册表
// （NewAgentTools 与 session.WithRegistry 必须同一实例），qw 为 ask_user 提问等待器
// （与 session.WithQuestionWaiter 同一实例）。按 persona profile 决定工具集：
// Work 无 bash（办公助理不跑命令）、无 agent_*/plan_submit（不派子 agent / 不规划）。
// newSessionEngine 主会话工具引擎：文件工具 + todo + agent_* + plan_submit + ask_user + load_skill。
// bgCtx 提供 Session 级 ctx（后台任务生命周期），reg 为 Session 共享的任务注册表
// （NewAgentTools 与 session.WithRegistry 必须同一实例），qw 为 ask_user 提问等待器
// （与 session.WithQuestionWaiter 同一实例），sk 为工作区技能注册表（load_skill 激活；
// subagentEffortRef 会话内子 agent 的档位持有者（2026-09 用户决策：子 agent 追随主 loop）。
//
// 为什么需要单独持有：switch_effort 只作用于主 loop（不重建会话），而子 agent 的 loop
// 是装配期创建的 —— 共享 loop（agent_spawn / subagent_explore 各一个，被所有派生任务复用）
// 可以就地 SetReasoningEffort；文件化 subagent 的 per-def loop 是每次调用时新建的，
// 由工厂读 current() 构造，天然拿到新档位。
//
// 装配点：newSessionEngine（track 共享 loop）→ buildLoop 返回给 bridgeSession →
// switch_effort 调 set 同步全部；loop 重建（切 model/persona/provider）时随新引擎换新实例。
type subagentEffortRef struct {
	mu    sync.RWMutex
	level provider.ReasoningEffortLevel
	loops []*agents.AgentLoop
}

func newSubagentEffortRef(level provider.ReasoningEffortLevel) *subagentEffortRef {
	return &subagentEffortRef{level: level}
}

// current 当前档位（新建 per-def loop 时读）。
func (r *subagentEffortRef) current() provider.ReasoningEffortLevel {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.level
}

// track 登记共享子 agent loop：登记即按当前档位对齐（构建期传值可能滞后）。
func (r *subagentEffortRef) track(loops ...*agents.AgentLoop) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range loops {
		if l == nil {
			continue
		}
		l.SetReasoningEffort(r.level) // 幂等：与构建期档位一致时不改变行为
		r.loops = append(r.loops, l)
	}
}

// set 切换档位：登记过的共享 loop 立即同步（各自下一次 LLM 请求生效）。
func (r *subagentEffortRef) set(level provider.ReasoningEffortLevel) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.level = level
	for _, l := range r.loops {
		l.SetReasoningEffort(level)
	}
}

// 与 agents.WithSkills 同一实例，启用过滤一致）。subagentsReg 为工作区自定义 subagent
// 定义注册表（spawn_agent 派发；与 agents.WithSubagents 同一实例）。mcpm 为工作区 MCP
// 管理器（跨会话共享连接；nil = 不注册 MCP 工具）。pyRT 为受管 Python 运行时
// （受管 Python 运行时；nil = 未装配运行时的 SDK 用法
// 不注册比注册一个必然失败的工具更好，诊断留给宿主）。按 persona profile 决定工具集：
// Work 无 bash（办公助理不跑命令）、无 agent_*/plan_submit（不派子 agent / 不规划）。
// toolSpillDir 工具结果「截断即落盘」的目录（见 tools.WithSpillDir）。
//
// 落点选**系统临时目录**而不是工作区或 ~/.go-code：工作区会被 git status / grep 扫到，
// 而 ~/.go-code 是宿主配置区（沙箱与敏感路径策略对它另有说法）。这正是 bash 结构化
// spill（builtin.BashTool.spillFile）与 codemode 输出 spill 的既有约定 —— 三处同一种
// 「不在工作区内、用绝对路径读」的语义，模型只需要学一次。
//
// 按会话分目录：便于人排查「这个会话的原始输出在哪」，也避免同名调用 id 互相覆盖。
// 会话 id 不可用时退到 adhoc 桶（引擎会懒建目录，失败也只是不落盘）。
func toolSpillDir(sid string) string {
	safe := "adhoc"
	if sid != "" {
		if err := session.ValidateSessionID(sid); err == nil {
			safe = sid
		}
	}
	return filepath.Join(toolSpillRoot(), safe)
}

// toolSpillRoot 工具结果落盘的**根目录**（各会话目录建在它下面）。
func toolSpillRoot() string {
	return filepath.Join(os.TempDir(), "hai-harness-toolspill")
}

// sweepSpillResources 清扫落盘资源（会话开始/结束各调一次）。
//
// 两族：
//   - **引擎级**：各会话的截断落盘（$TMPDIR/hai-harness-toolspill/<sid>/）——
//     按 TTL + 总量回收，空目录不留；
//   - **工具级**：bash / codemode 的输出落盘（$TMPDIR/hai-harness-*-spill-*）
//     —— 同样按 TTL 回收，空壳目录不留（改造前每次调用都建目录 ⇒ 87% 空壳）。
//
// 触发点挂在**会话**上（不是挂在 Engine 上，也不是挂在「产生资源的那次调用」上）：
// 后者只会在「又写了一个新文件」时才触发 ⇒ 会话一死，最后一次清扫永远不发生。
func sweepSpillResources() {
	// 2026-11-20：随 disableAllDiskSweep 一并停用 spill 的 TTL 回收。
	// spill 目录在 $TMPDIR 下（不经 appDataDir），原本由系统临时目录机制兜底清理，
	// 不回收的代价只是占用一点临时空间 —— 换来的是「应用不自行删文件」的一致性。
	if disableAllDiskSweep {
		return
	}
	tools.SweepSpillRoot(toolSpillRoot())
	builtin.SweepToolSpillDirs()
}

// wireAgentResume 把本会话的 agent_resume 工具接到 bridgeSession.resumeTask。
// 只在工具确实存在时接线（Work 模式 / 旧会话 / 插件 denylist 可能没有 agent 家族）：
// agent_send 命令据此决定「已结束 → 自动续跑」还是「回 task_finished」。
func wireAgentResume(bs *bridgeSession, eng *tools.Engine) {
	if bs == nil || eng == nil || bs.s == nil {
		return
	}
	t, err := eng.GetTool(context.Background(), "agent_resume")
	if err != nil {
		return
	}
	rt, ok := t.(interface {
		ResumeWithMessage(ctx context.Context, taskID, message string) (string, error)
	})
	if !ok {
		return
	}
	bs.resumeTask = func(ctx context.Context, taskID, message string) (string, error) {
		handler := func(_ context.Context, e events.Event) { bs.emit(e) }
		// 父 run 必须带上：模型的 agent_resume 由 agent_loop 注入「发起调用的 run」，
		// 而用户从子会话发消息时没有任何 run 在跑 —— 传空串会让这一轮 AgentStart 的
		// parent_run_id 为空，两侧 reducer 都判成「新顶层 run」：清 trace、整段子会话
		// 过程写进主转录（2026-11 用户报障）。ResumeParentRunID 从视图里取真实归属。
		parentRun := bs.ResumeParentRunID(taskID)
		tctx := events.WithToolContextForRunTask(ctx, parentRun, "", "", 0, handler, nil, bs.s.Hooks())
		return rt.ResumeWithMessage(tctx, taskID, message)
	}
}

// ResumeParentRunID 用户对已结束子 agent 说话时，新一轮运行的父 run（见
// ViewReducer.ResumeParentRunID 的判据与理由）。reducer 未装配（no-record 会话/测试）
// 时返回空串：reducer 侧的 depth 兜底仍会把这一轮留在子卡片里。
func (bs *bridgeSession) ResumeParentRunID(taskID string) string {
	if bs == nil || bs.reducer == nil {
		return ""
	}
	return bs.reducer.ResumeParentRunID(taskID)
}

// newSessionEngine 项目 / Hub 会话的工具引擎（record/journal 的会话子树根 = wsSessionsDir(workspace)）。
//
// 插件虚拟 Project 走 newSessionEngineAt（sessionsRoot 由 runtime 提供，见 09 §4.3 第 3 点）；
// 本函数是它的薄包装，保持既有 ~16 处调用点逐字不变。
func newSessionEngine(workspace, sid string, wd *workdir.State, cs *cron.Store, pc *providerConfig, prov, model, effort string, bgCtx func() context.Context, reg *subagent.Registry, qw *events.QuestionWaiter, sk *skills.Registry, subagentsReg *subagent.DefinitionRegistry, mcpm *mcp.Manager, plg *plugin.Registry, profile personaProfile, sbx sandbox.Sandbox, hub *session.Hub, pyRT *goruntime.Runtime, egoOnLoad func(string), egoBashBeforeExec func(string), memCfg ...memory.Config) (*tools.Engine, *subagentEffortRef) {
	return newSessionEngineAt(wsSessionsDir(workspace), workspace, sid, wd, cs, pc, prov, model, effort, bgCtx, reg, qw, sk, subagentsReg, mcpm, plg, profile, sbx, hub, pyRT, egoOnLoad, egoBashBeforeExec, memCfg...)
}

// newSessionEngineAt 同 newSessionEngine，但会话子树根（journal / codemode store）由调用方给：
// 项目 / Hub 传 wsSessionsDir(workspace)（= ws.sessionsRoot()），插件虚拟 Project 传
// plugin-sessions/<id>/sessions。空值回退 wsSessionsDir(workspace)（测试/旧调用兜底）。
//
// codemode 统一 only（2026-12）：项目 / Hub / 插件虚拟项目不再有作用域差异。
func newSessionEngineAt(sessionsRoot, workspace, sid string, wd *workdir.State, cs *cron.Store, pc *providerConfig, prov, model, effort string, bgCtx func() context.Context, reg *subagent.Registry, qw *events.QuestionWaiter, sk *skills.Registry, subagentsReg *subagent.DefinitionRegistry, mcpm *mcp.Manager, plg *plugin.Registry, profile personaProfile, sbx sandbox.Sandbox, hub *session.Hub, pyRT *goruntime.Runtime, egoOnLoad func(string), egoBashBeforeExec func(string), memCfg ...memory.Config) (*tools.Engine, *subagentEffortRef) {
	if effort == "" {
		effort = string(provider.ReasoningEffortLevelLow)
	}
	if sessionsRoot == "" {
		sessionsRoot = wsSessionsDir(workspace)
	}
	// 子 agent 档位持有者：装配期与主 loop 同档，之后由 switch_effort 同步（见类型注释）。
	effortRef := newSubagentEffortRef(provider.ReasoningEffortLevel(effort))
	// 会话开始 ⇒ 清一次落盘资源（会话作用域的收尾点，2026-11-18 资源有界化第 2 步）。
	// 为什么不挂在 Engine 上：Engine 随模型/人格切换重建 ⇒ 活得比资源短 ⇒
	// 会话一死，最后一次清扫永远不发生（实测 72 个会话目录 / 43MB 永久留下）。
	sweepSpillResources()
	eng := tools.NewToolEngine(tools.WithSpillDir(toolSpillDir(sid)))
	// 重名注册可见化（2026-12）：引擎对同名**不同实例**是「后注册者胜出」且不报错。
	// MCP 内部已由 Manager.Tools 按引擎名去重（mcp_list.tool_conflicts 可查），这里兜底
	// 跨来源撞名（插件/内置 vs MCP）：至少让日志说出「谁覆盖了谁」，不再静默。
	// 不改成报错：hidden 档依赖「同名重注册」，且既有插件热更新路径会重注册。
	eng.SetRegisterConflictHook(func(c tools.RegisterConflict) {
		fmt.Fprintf(os.Stderr, "⚠ 工具重名: %s（先 %s → 后 %s，后注册者生效；%s）\n",
			c.Name, c.Previous, c.Incoming, workspace)
	})
	// 会话级 cwd 状态（唯一真值源）：bash / 文件工具 **共用**它
	// ⇒ 两者的「当前目录」永远是同一个值，不会各走各的。
	// 分区键 = 子 agent 的 task id ⇒ 主/子 agent 的目录互不干扰。
	//
	// wd 由**会话**持有（bridgeSession.wd）⇒ 跨 rebuildLoop（切模型/切人格）存活；
	// 这里传 nil 时（独立/测试用法）退化为「按本引擎新建」。
	if wd == nil {
		wd = workdir.New(workspace)
	}
	ft := builtin.NewFileToolsWithWorkdir(wd)
	// Project Memory 的 Step 4 钩子：记忆文件由模型用标准 write_file / edit_file
	// 写入，官方规定写入时补 `modified`，没有别的入口。宿主钩子在**写成功之后**触发。
	// 闸门（开关 / 路径是否记忆 / 目录解析）全在宿主侧，工具层不认识"记忆"这个概念。
	// 未开启记忆时钩子第一次调用就返回空，零开销。
	//
	// 返回值分两路（2026-09-30）：err 是真失败（补戳失败、索引超限），notice 是
	// "写已成功、顺带提醒"（索引接近限额）。官方对后者用词是 reminds 而非 error，
	// 混进 err 会诱使模型重试——重试只会让索引更长。
	// memHost 提到装配期作用域：子 agent 声明 memory: true 时注入它自己那份记忆，
	// 用的是**同一个** host，于是主目录只解析一次（每次 spawn 各建一个 host 的话，
	// 每个子 agent 都要重跑一次 git）。
	memHost := newMemoryHost(memCfgValue(memCfg))
	{
		mh := memHost
		postWrite := func(ctx context.Context, absPath string) (string, error) {
			return mh.postWrite(ctx, workspace, absPath)
		}
		// 产物会话：write_file / edit_file 写成功后上报平台（agent.wrote）。P0 只接这个
		// 统一写后钩子；bash 的写入不在本批范围（见交付说明）。只上报
		// 产物根下的路径，失败不影响写入结果。
		if cl := platformClientForEngine(); cl != nil {
			if root := platformSessionRoot(sid); root != "" {
				prev := postWrite
				postWrite = func(ctx context.Context, absPath string) (string, error) {
					notice, err := prev(ctx, absPath)
					reportPlatformAgentWrote(ctx, cl, sid, workspace, root, absPath)
					return notice, err
				}
			}
		}
		ft = ft.WithPostWrite(postWrite).
			// 读取侧的同一套判定，用来发 "Recalled N memories"（官方 §2.7）。
			WithPostRead(func(ctx context.Context, absPath string) (string, error) {
				return mh.postRead(ctx, workspace, absPath)
			})
	}
	if sbx != nil {
		// bash 沙箱后端（macOS Seatbelt + WithRelease 放行门）：注入后 bash 命令在沙箱内执行。
		ft = ft.WithBashSandbox(sbx)
	}
	if !profile.withBash {
		// Work（无 bash）：read_file 拒绝二进制文件时的提示改走本会话真有的路径 ——
		// 工具集是 per-profile 装配的，只有这一层知道「本会话有没有执行通道」。
		ft = ft.WithBinaryHint(func(string) string { return workBinaryHint() })
	}
	for _, t := range ft.Tools() {
		if bt, isBash := t.(*builtin.BashTool); isBash {
			if !profile.withBash {
				continue // Work：不注册 bash
			}
			// ego lite 激活钩子（2026-09）：bash 执行 ego-browser CLI 且 app 刚被自拉起
			// → 请求激活窗口（覆盖「用户中途关 app，技能已加载不再触发 load_skill」场景）。
			if egoBashBeforeExec != nil {
				bt.BeforeExec = egoBashBeforeExec
			}
		}
		eng.RegisterTool(context.Background(), t)
	}
	// 平台工具代理（P0-06/P0-08）：tools.list 的三个受管工具（Artifact/ArtifactData/
	// ArtifactComments），schema 与 actions 全部来自平台，不在代码里枚举产物类型。
	// catalog 尚未拉到（未连上/daemon 没列）时不注册，避免注册一批必然失败的壳。
	if cl := platformClientForEngine(); cl != nil {
		for _, t := range platform.NewTools(cl, func(context.Context) platform.Caller {
			return platform.Caller{Session: sid, Workspace: workspace}
		}) {
			eng.RegisterTool(context.Background(), t)
		}
	}
	// 产物 Agent 工具（Artifacts V2 §6.1 / §6.5 第 1 道闸门）：与 write_file **同一装配处**。
	//
	// 缺 store（SDK 直接装配 / 单元测试）就不注册：注册一批必然 STORE_UNAVAILABLE 的
	// 工具只会让模型白耗轮次。其余四道闸门各管一段——plan 可见性在 agents.PlanMode
	// （读类 ReadOnly_+PlanSafe，写类两者皆否）、可编排在 artifactTool.Exposure（direct）、
	// 手机端 allowlist 默认拒绝（artifact 工具不进白名单）。
	//
	// flag=true 时**不**注册旧工具：平台三工具已覆盖同一能力，两套并存会让模型
	// 在同一个动作上有两个名字、两套存储（P0_IMPL §5 的替换关系）。
	for _, t := range todo.Tools() { // 会话级待办（todo_add/update/list）；Store 由 Session 注入
		eng.RegisterTool(context.Background(), t)
	}
	// 脚本执行通道统一走 bash（code）或 codemode；Work 是纯文件工具助手。
	//（code）或平台/办公工具；Work 是纯文件工具助手。保留下面的 pyRT 参数只是为了避免
	// 一次大范围改签名（它仍供 refextract 与沙箱装配使用）。
	if profile.withAgent {
		// Spawn 子 agent 继承主 Agent 的全部工具：共享同一 ToolEngine 实例（而非独立只读
		// 工具集），子任务可读可写可执行，对齐"继承全部工具"（见 docs/DESKTOP.md §5.6）。
		spawnLoop := buildSpawnLoop(eng, workspace, sid, pc, prov, model, effort, sk)
		effortRef.track(spawnLoop) // 主 loop 切档时同步（子 agent 追随主 loop）
		// 子任务输出 journal 路径解析器（D1）：sessions/<wsKey>/<sid>/agents/<taskId>.jsonl。
		// 解析失败（含 taskId 非法）降级不落盘——journal 是尽力而为的旁路，绝不影响 spawn。
		journalPath := func(taskID string) (string, error) {
			return journalPathFor(sessionsRoot, sid, taskID)
		}
		// 子任务状态存储（与主会话同一套 FileStore，只是目录不同）：每轮 checkpoint 落
		// 有效上下文 + 用量，agent_resume 据此原地续跑（见 subagentStateStore）。
		subStore := subagentStateStoreAt(sessionsRoot, sid)
		for _, t := range subagent.NewAgentTools(spawnLoop, bgCtx, reg, journalPath, subagentsReg,
			func(def *subagent.AgentDefinition) *agents.AgentLoop {
				// 每次调用新建 → 读当前档位（switch_effort 后派生的子 agent 立即同档）。
				//
				// `memory: true` 的定义拿到**自己那份** auto memory（官方：主会话记忆不进
				// 子 agent，子 agent 自己的是 separate directory）。Host 与主会话共用同一个，
				// 于是已解析的主目录只付一次 git 代价；目录归属由 postWrite 按**路径**判定
				// （两个目录不相交），钩子不需要知道调用者是谁。
				var pm []personaMemory
				if def.Memory {
					pm = append(pm, personaMemory{Host: memHost, Name: def.Name, Ctx: bgCtx})
				}
				return buildPersonaLoop(eng, workspace, sid, pc, prov, model, string(effortRef.current()), def.Instructions, sk, pm...)
			}, subagent.WithAgentStateStore(subStore)) {
			eng.RegisterTool(context.Background(), t) // agent_spawn（动态 + 文件化双模式）/send/interrupt/list/output
		}
		// Explore 子 agent：专职用户问题分析，仅 read_file/grep/bash/glob 四个工具。
		// Slots = 注册表辅池（只读子 agent 独立上限）：explore 占满不饿死主池的 agent_spawn。
		exploreLoop := buildExploreLoop(workspace, wd, sid, pc, prov, model, effort, sk)
		effortRef.track(exploreLoop) // 主 loop 切档时同步
		eng.RegisterTool(context.Background(), subagent.NewBackgroundTool(subagent.Spec{
			Name: "subagent_explore", Description: exploreToolDescription, Loop: exploreLoop, Background: true,
			JournalPath: journalPath, Slots: reg.AuxSlots(), Store: subStore,
		}, bgCtx, reg))
		// plan_submit 不再注册：计划/文档使用 write_file，任务拆分使用 todo 工具。
	}
	// Git Worktree 工具：仅在 Code 模式（withBash）引入；worktree 统一放 {workspace}/.go-code/worktrees，
	// 目录自动创建，创建时需指定 worktree 名字（name）。
	if profile.withBash {
		eng.RegisterTool(context.Background(), builtin.NewGitWorktreeToolWithWorkdir(wd))
	}
	// memory_dream：记忆盘点的证据与执行。模型负责判断，宿主负责护栏与落盘。
	// 不在 FileTools.Tools() 里注册（那份清单被 Explore 白名单与 schema 巡检复用），
	// 也不给子 agent——记忆归档是会话级动作，不该被并行子任务各提一份。
	if !memCfgValue(memCfg).Disabled() {
		eng.RegisterTool(context.Background(), newMemoryDreamTool(memHost, workspace))
	}
	eng.RegisterTool(context.Background(), question.NewTool(qw)) // ask_user：模型→用户提问（HITL 反方向）
	// render_ui：模型→读者的**展示**通道（通道 ② 的积木形态，只读、不阻塞、不出消息）。
	// schema 只有 version+blocks（组件清单进 schema 就毁前缀缓存，见 tools/render_ui 的包注释）；
	// 渲染完全在客户端（工具结果只是一行确认，所以界面不进模型上下文）。
	eng.RegisterTool(context.Background(), renderui.NewTool())
	// ui_catalog：块类型的**按需目录**（S4）。常驻只留 8 个名字（render_ui 的 description），
	// 完整 28 条在 catalog.json 里，模型不确定类型名/props 形状时查一次（结果 ~570 token，
	// 是工具结果不是提示词 —— 这条是「加组件 0 字节常驻」的前提）。
	// 与 render_ui 同一落点：声明给模型（外侧），不进脚本目录（可发现性 + 一致性）。
	eng.RegisterTool(context.Background(), renderui.NewCatalogTool())
	// load_skill 的注册**必须在本函数末尾**（见结尾 registerLoadSkill）：它的能力面
	// 需要「本会话完整的工具集」——MCP / 插件 / codemode / cron / mesh 工具都在它之后
	// 注册，提前注册会让「依赖 mcp__x__y 的技能」被判成不可用（见 skill_capability.go）。
	if mcpm != nil {
		// MCP 工具（mcp__<server>__<tool>）：惰性连接（connectTimeout 内），连接失败
		// 的服务器跳过（状态经 mcp_list 暴露，retryCooldown 防反复阻塞）。
		for _, t := range mcpm.Tools(context.Background()) {
			eng.RegisterTool(context.Background(), t)
		}
	}
	if plg != nil {
		// 已启用插件的工具面（Browser Use：私有连接，browser 包 Enable 时建立）。
		for _, t := range plg.EnabledTools(context.Background()) {
			eng.RegisterTool(context.Background(), t)
		}
	}
	// 定时任务工具门控：设置 cron.enabled=true 才注册（CronCreate/CronList/CronUpdate/CronDelete）。
	// 任务定义/账本在宿主级 Store；本会话绑定自己的 workspace/sid 作为触发目标。
	if cs != nil && loadCronSettings().enabledOn() {
		for _, t := range cron.NewTools(cs, cron.ToolBound{Workspace: workspace, SessionID: sid}) {
			eng.RegisterTool(context.Background(), t)
		}
	}
	// Session Mesh 工具门控：设置 mesh.session_enabled=true 才注册（session_send/session_list）。
	// 默认关闭 = 零侵入；开关热更新见 applyMeshSettings（rebuildAll 兜底移除）。
	if hub != nil && loadMeshSettings().SessionEnabled {
		for _, t := range session.NewMeshTools(hub, func() *session.Session { return hub.Get(sid) }) {
			eng.RegisterTool(context.Background(), t)
		}
	}
	// codemode（脚本编排工具，Wave 3 装配）：settings.json 的 codemode.enabled=true 才注册，
	// 默认关闭（对齐 pi defaultActive:false）。**完全不注册**而不是注册成 hidden —— 见
	// codemode.go 文件头。沙箱/解释器/store/工具表都在 registerCodemode 里接（与 bash、
	// codemode 同一个 sbx 实例、同一个工作区锚）。开关热更新走 reload_settings（rebuildAll）。
	registerCodemode(eng, workspace, sessionsRoot, sid, sbx, wd, loadCodemodeSettingsQuiet())
	// load_skill：技能渐进披露激活。**放在最后**——它的能力面（skillCapabilitiesFor）
	// 要读 eng 的完整工具集，提前注册会漏掉 MCP/插件/codemode/cron/mesh 工具，
	// 于是声明 requires.tools 的技能会被误判不可用。
	registerLoadSkill(context.Background(), eng, sk,
		skillCapabilitiesFor(pc, prov, model, eng), egoOnLoad)
	return eng, effortRef
}

// 组装：指定 provider + 文件工具（workspace 为根）+ agent loop（per-session，effort 构建期）。
// profile 决定系统提示词 + 工具集（Persona 切换重建 loop 时复用）；qw 与 Session 共享提问等待器；
// sk 与 newSessionEngine 同一实例（技能发现清单注入 system + /skills 命令；启用过滤一致）。
// 模型窗口（WithContextWindow）与输出上限（WithMaxTokens）按 prov 显式解析（问题六：
// 不随全局活跃 Provider 漂移——跨 Provider 会话重建时窗口/端点/价表保持本会话归属）。
// Provider 面板标记 1M / 配置 max_tokens 的模型 → 真 1M 上下文 + 对应单次输出上限。
// buildLoop 用**调用方给的 runtime** 装配 loop（方案 §6.1.2）：技能/插件/MCP/子代理
// 全部取 ws 上的实例，绝不按路径再查一次 —— m.runtime(ws.path) 在 Hub 智能体的 home
// 上会造出一个「项目 kind」的运行时，把项目层重新读进来（P0-08 复审的设计要点）。
func (m *manager) buildLoop(ws *workspaceRuntime, sid, prov, model, effort string, wd *workdir.State, bgCtx func() context.Context, reg *subagent.Registry, qw *events.QuestionWaiter, sk *skills.Registry, profile personaProfile, gate sandbox.ReleaseGate) (*agents.AgentLoop, *subagentEffortRef, *skills.Capabilities, *tools.Engine) {
	if effort == "" {
		effort = string(provider.ReasoningEffortLevelLow)
	}
	workspace := ws.path
	// 受管 Python 运行时（refextract 的解释器来源；manager 级单例，见 pythonRuntime 注释）。
	// 在此就地取而不加 newSessionEngine 参数：buildLoop 是唯一的会话装配入口。
	pyRT := m.pythonRuntime()
	// Computer Use 插件启用 → 系统提示词追加桌面操控行为准则 + 已授权 App 清单
	// （§8 落地）：引导模型「语义快照优先、失败重新观察而非 bash 自救、只给文本
	// 目标」；清单让模型用授权时记录的准确显示名唤起/激活（而非用户口语简称猜名）。
	// 模型自由决策时易固执重试失败调用/蔓延 bash（真机 LLM E2E 教训 2026-09）。
	sysPrompt := profile.systemPrompt
	if plg := ws.plugins; plg != nil {
		if cap, ok := plg.Get(computerplugin.ID); ok {
			if ec, ok2 := cap.(interface{ IsEnabled() bool }); ok2 && ec.IsEnabled() {
				sysPrompt = sysPrompt + computerPromptGuide + computerAppsGuide()
			}
		}
	}
	// MCP servers 自述的 instructions（"什么时候该用哪个工具"）→ 系统提示词。
	// 背景：MCP 的 initialize 响应可携带 instructions，Claude Code / Codex 都会把它注入
	// 系统提示词；本仓库早期把它丢掉了（mcp/server.go 的 `if _, err := c.Initialize(...)`），
	// 模型因此只看到一堆同名工具。例：graft 的 instructions 有 953 字符，说明"一次调用通常
	// 就够、不要链式调用"——丢掉它，第三方工具的会用率会明显下降。
	// 装配期取一次（会触发服务器惰性首连）；2s 预算内没连上的服务器本轮不贡献该层，
	// 下次 loop 重建时补上（其工具本来也尚不可用）。
	if mm := ws.mcp; mm != nil {
		ictx, icancel := context.WithTimeout(context.Background(), mcpInstructionsTimeout)
		if txt := mcp.InstructionsText(mm.Instructions(ictx)); txt != "" {
			sysPrompt = sysPrompt + "\n\n## MCP servers\n" + txt
		}
		icancel()
	}

	// 执行通道沙箱装配（见 execSandbox 注释）。
	sbx := m.execSandbox(workspace, sid, profile, gate, pyRT)
	if ws.kind == runtimePlugin {
		// 插件虚拟 Project：沙箱 root = 虚拟 home，且**不**放开整个 ~（见 pluginSandbox）。
		// 项目会话的 execSandbox 会 WithHomeWrite（pip/npm 需要），插件不该有那个写面。
		sbx = m.pluginSandbox(workspace, sid, gate)
	}

	// TEMP-STARTUP A7：newSessionEngine（工具注册）
	engStart := time.Now()
	// 合并 main 的 ws 运行时签名（subagents/mcp/plugins 走 ws.*，不再每次 m.runtime(workspace)），
	// 保留 R08d 的办公工具注册。
	var eng *tools.Engine
	var effortRef *subagentEffortRef
	if ws.kind == runtimePlugin {
		// 分流点 3 + 工具面（09 §4.3 / §7）：journal/codemode 落 plugin-sessions/<id>/sessions，
		// 工具面 = 全局层 + denylist（cron/mesh 传 nil，surface/ui 不注册）。
		eng, effortRef = m.buildPluginEngine(ws, sid, prov, model, effort, wd, reg, qw, bgCtx)
	} else {
		eng, effortRef = newSessionEngineAt(ws.sessionsRoot(), workspace, sid, wd, m.cron, m.provCfg, prov, model, effort, bgCtx, reg, qw, sk, ws.subagents, ws.mcp, ws.plugins, profile, sbx, m.hub, pyRT, m.loadSkillOnLoadHook(), m.bashEgoBeforeExec(), m.memoryConfig())
		// 图像生成工具（2026-12-10）：后端没配（无可生图模型 / 无 ComfyUI）则不注册 ——
		// 注册一个注定 media_unsupported 的工具只白耗模型轮次。
		m.registerImageGenTool(eng, workspace)
		// UI 快照查询工具（PR-12）：**无条件**注册 —— 渲染层没连上时它回答
		// {ok:false, reason:"no_snapshot"}，那是状态而不是失败（见 ui_tools.go）。
		m.registerUITools(eng)
		// Surface 插件安装器（PR-13/PR-14）：受 settings.features.surfaceTools 控制
		//（缺省 **false**，见 surface_settings.go —— 常驻 schema 的成本纪律）。
		// 开关判定在注册函数内部：调用点只有这一处，摆在外面就成了两处各自解释同一个开关。
		m.registerSurfaceTools(eng)
		// 全局 surface 工具：scope=global 的插件工具注册到所有项目会话（发现不启动 runtime）。
		m.registerGlobalSurfaceTools(eng, sid)
		// 外部智能体（ACP）模型侧工具：仅当设置里至少启用了一个外部智能体时注册
		//（未启用 = 零常驻 schema；external_agents_set 保存后 rebuildAll 对齐工具面）。
		m.registerExternalAgentTools(eng, workspace, sid)
	}
	startupLog("A7.newSessionEngine", engStart)
	// TEMP-STARTUP A7：newProvider
	pvStart := time.Now()
	p := m.provCfg.newProvider(prov)
	startupLog("A7.newProvider", pvStart)
	opts := []agents.Option{
		agents.WithProvider(p),
		agents.WithProviderName(prov),
		agents.WithModel(model),
		agents.WithToolEngine(eng),
		agents.WithReasoningEffort(provider.ReasoningEffortLevel(effort)),
		agents.WithMaxTokens(m.provCfg.maxTokensForIn(prov, model)),
		// 2026-12 客户端类超时/重试口径（用户决策；简化成三段，勿再加层）：
		//   - 首事件闸：agents.FirstChunkTimeout 默认 **0 = 关**（本装配不覆盖）——
		//     不设激进 TTFT；想更早发现「上游完全无响应」时由 settings
		//     agent.first_chunk_timeout 显式开启（>0 秒）。
		//   - 空闲预算：agents.StreamStallTimeout（默认 3min，本装配不覆盖）—— **从请求
		//     发出即计时**，任意两个 provider 事件之间（含首个事件）的最大静默；命中 =
		//     上游挂死/静默 → 记一次失败并重试。只界静默、不界总时长。
		//   - HTTP 层 ResponseHeaderTimeout=60s（providers.go llmHTTPClient）：等响应头
		//     的传输层兜底。
		//   - 重试：最多 3 次尝试（含首次），阶梯退避 1s/2s；**已产出内容后不自动重试**
		//     （见 streamWithRetry 的 partial 判定）。
		agents.WithLLMTimeout(0), // 不限整轮总时限（长生成不受切）
		agents.WithMaxRetries(3),
		agents.WithRetryBackoff(agents.SteppedBackoff(time.Second, 2*time.Second)),
		agents.WithContextWindow(m.provCfg.windowForIn(prov, model)),
		agents.WithSystemPrompt(sysPrompt),
	}
	if st := sharedMediaStore(); st != nil {
		opts = append(opts, agents.WithMediaStore(st))
	}
	// 图像输出门控（会话级）：模型声明/推测可生图时，Requests 带 hosted image_generation
	// （Responses 路径）；chat 协议由 image_gen 工具承担，Output 不影响它的请求。
	// 会话中途换模型会重建 loop —— 那时 Output 随之改变（前缀边界由 divider 明示）。
	opts = append(opts, agents.WithImageOutput(m.provCfg.modelOutputsImage(prov, model)))
	// C7：易失可调项（postToolNudge / goalAlignmentRounds / 压缩阈值）——装配点只经该值
	// 类型生成选项，装配断言（assembly_wiring_test.go）钉住「机制不会被悄悄关掉」；
	// 三者各自的失效史与理由见 codeAgentTuning。
	opts = append(opts, codeAgentTuningFor(hostMainLoop).options()...)
	// Code（DesktopCodePromptV2 自带 Harness/Background Tasks 契约）：停用 SDK Base，
	// 避免同一条款在 system 首条重复出现；Work 保留 DefaultSystemPrompt + DesktopWork 双层。
	if profile.replaceBase {
		opts = append(opts, agents.WithBaseSystemPrompt(""))
	}
	// 技能能力面：按**本会话选中的模型** + 本 persona 的工具集算（见 skill_capability.go）。
	// 放在 newSessionEngine 之后才能拿到已注册的工具集；Explore/子 agent 各用自己那份引擎。
	// 返回值交给 rebuildLoop 存进 bridgeSession.skillCaps —— 宿主 UI 的 skills 命令读同一份，
	// 保证「面板显示可用的」== 「loop 实际注入清单的」。
	skillCaps := skillCapabilitiesFor(m.provCfg, prov, model, eng)
	// 上面这一份是**最终**工具集（含 buildLoop 补注册的 ui_inspect / surface_*）。
	// load_skill 在 newSessionEngineAt 末尾绑的是残缺版 —— 不回写，requires.tools 点名
	// 这些工具的技能（create-mode）会被误判成"本会话没有该工具"。
	refreshLoadSkillCapabilities(eng, skillCaps)
	opts = append(opts,
		agents.WithSkills(sk),                         // 技能发现清单注入 system（渐进披露）+ /skills 命令
		agents.WithSkillCapabilities(skillCaps),       // 清单/命令/load_skill 三处同源过滤（按选中模型）
		agents.WithSubagents(ws.subagents),            // 自定义 subagent 清单注入 system（渐进披露）+ spawn_agent
		agents.WithAgentMDDir(workspace),              // 工作区 AGENTS.md/CLAUDE.md 递归发现（工作记忆层）
		agents.WithUserAgentMDDir(globalAgentMDDir()), // 用户级 ~/.agents/AGENTS.md（跨工作区，优先级最低）
		agents.WithWorkingDir(workspace),              // Current Workspace 环境层：声明本会话文件操作根目录
		// @引用 PDF 文本抽取（2026-09）：PDF 结构层是纯 ASCII，agents 侧的二进制判定
		// 读不出正文（压缩流 → 报「二进制不读内容」；未压缩 → 把 PDF 源码当正文注入）。
		// 抽取要 pypdf + 受管运行时 + 沙箱，属宿主能力面 → 经钩子注入（agents 包不
		// import tools/runtime）。pyRT 恒非 nil（pythonRuntime 懒创建），未 bootstrap
		// 时闭包内 Ensure 报错 → 调用方回退既有行为，不影响其它格式的引用展开。
		agents.WithRefExtractor(newPDFExtractor(pyRT, func(ws string) sandbox.Sandbox {
			return m.readOnlyConvertSandbox(ws, "pdf_extract")
		}, workspace)),
		// 自动压缩 + 主动压缩（compact / summary 命令）统一走 LLMCompressor。
		// KeepRecentMessages=10（问题三）：滚动近窗原文保留最近交换，工具回执
		// 不再只靠摘要转述；splitMessages 按完整 assistant→tool 组截断防悬空配对。
		// 阈值与 SummaryPromptV3（2026-08-30 GPN 交接单重构）+ 缺节带反馈重试 +
		// C5 近窗裁剪窗口注入；阈值取值见 codeAgentTuningFor（默认 codeAgentCompressThreshold）。
		//
		// 参数集与子 agent/Explore 共用 compressTorOptions（单一事实源，装配断言见
		// TestCompressorOptionsWiredForAllHosts）。
		//
		// 关思考（默认策略，可在 agents.WithCompressThinkingOff 逃生）：摘要是忠实压缩
		// 任务，思考链不改变它的输入却显著拉长首包 + 烧输出 token。判定由压缩器按
		// (prov, model) 读注册表完成（forced-on / 非推理模型不发开关），宿主侧无需
		// 按模型配白名单。
		agents.WithCompressor(agents.NewLLMCompressor(p, model,
			compressTorOptions(prov, model, sid, m.provCfg)...)),
	)
	// D3（方案 B2/C3.2）：自动压缩失败退避 3min（防失控重试，实测 211k/231k 样本）。
	// 注：原装配的 agents.WithPendingTasksNudge()（stop 检查点在途任务提醒）已于 2026-10
	// 随该门控整体删除 —— 判据错（全量台账当在途）+ 冗余（结果经 OnTaskDone → wakeRun
	// 起新 Run，投递不依赖 loop 存活）。见 agents/agent_loop.go 收尾分支注释。
	opts = append(opts,
		agents.WithCompactBackoff(3*time.Minute),
		// 会话稳定标识：Responses prompt cache key + session affinity 头（对齐 pi
		// options.sessionId —— 同一会话多轮共享缓存前缀；空 sid 不启用）。
		agents.WithSessionID(sid),
	)
	// 上下文预算只由压缩（compress_threshold）治理：不再装配滚动瘦身 ——
	// 改写旧消息会打断前缀缓存，每轮替换的代价远大于省下的 token。
	// 采样默认（宿主决策 2026-08）：DeepSeek 显式 top_p=0.95 / temperature=1.0；OpenAI 厂商默认
	// 按**本会话显式 provider** 取（不是全局 active）：voice.llm 会让语音会话的 provider
	// 与全局不同，按 active 取会把 A 的采样默认发给 B。
	if temperature, topP := m.provCfg.samplingDefaultsFor(prov); temperature != nil {
		opts = append(opts, agents.WithTemperature(*temperature), agents.WithTopP(*topP))
	}
	// 推理内容全量回传（宿主决策 2026-08-18）：OpenCode Go 网关对全部思考模型要求
	// reasoning_content 原样回传（工具调用轮缺失即 400）。autoRetainReasoning 只按
	// 模型名覆盖 deepseek/kimi/glm/qwen…，对网关未知/边缘模型（如 gpt-5.6-luna）会漏，
	// 此处按 provider 全量强制回传兜底。
	if m.provCfg.isOpenCodeGatewayFor(prov) {
		opts = append(opts, agents.WithRetainReasoning(true))
	}
	// Project Memory 启动注入（Step 3）。装配期算一次：composeSystemPrompt 每轮
	// 循环都会重跑，而解析记忆目录要跑 git 读索引，放进去等于每轮重复一次。
	// 空串 = 无记忆 / 无 git 身份 / 开关关闭，三者都不注入（memory_wiring.go 有解释）。
	// 解析成功的结果不跨装配点共享：newSessionEngine 的 Step 4 钩子持有自己的
	// memoryHost，所以这里最多多一次 git 调用，换来装配层零状态。
	// 开关在**会话装配期**取值（下一个会话生效，运行中的会话不变，见 memory_prefs.go）。
	// 身份解析要跑 git，给一个有界 context：不让一个挂住的 git 阻塞会话创建。
	// 这里不能用 bgCtx()——buildLoop 阶段它捕获的 session 变量还是 nil。
	mctx, mcancel := context.WithTimeout(context.Background(), memoryResolveTimeout)
	if inj := newMemoryHost(m.memoryConfig()).injection(mctx, workspace); inj != "" {
		opts = append(opts, agents.WithMemoryInjection(inj))
	}
	mcancel()
	// TEMP-STARTUP A7：NewAgentLoop
	loopStart := time.Now()
	loop := agents.NewAgentLoop(opts...)
	startupLog("A7.NewAgentLoop", loopStart)
	// 同时返回子 agent 档位持有者：bridgeSession 保存它，switch_effort 据此同步
	// 子 agent（spawn/explore/文件化人设 loop）—— 子 agent 追随主 loop。
	//
	// 第三项 = 本次装配用的技能能力面：调用方（rebuildLoop / 会话创建）存进
	// bridgeSession.skillCaps，宿主 UI 的 skills 命令读同一对象 ——
	// 保证「面板显示可用的」与「loop 实际注入清单的」是同一份判定，不是两次重算。
	return loop, effortRef, skillCaps, eng
}

// rebuildLoop 按当前 persona/model/effort 重建会话 loop（switch_model/switch_persona/set_provider 共用）。
// loop 构建期捕获 provider + 模型窗口 + 输出上限（按 bs.provider 显式解析，问题六：
// 跨 Provider 会话不随全局活跃漂移），重建即应用新配置（热切换不重启 bridge）。
func (m *manager) rebuildLoop(bs *bridgeSession) {
	// Hub 会话（persona=hub）不在 profiles 表里：必须走 Hub 装配，否则拿到零值
	// personaProfile —— L1/L2 丢失、工具面按项目重装（P1-05 复审实测）。
	if bs.persona == "hub" && bs.hubEngine != nil && m.rebuildHubLoop(bs) {
		wireAgentResume(bs, bs.hubEngine)
		return
	}
	profile := profiles[bs.persona]
	if bs.persona == voiceProfile.name {
		profile = voiceProfile
	}
	ws := bs.runtime
	if ws == nil {
		ws = m.runtime(bs.workspace) // 兜底：本提交之前创建的会话没有 runtime 快照
	}
	if ws == nil {
		// 插件虚拟 Project 未装配（已停用/卸载后运行态被摘除）：没有装配输入可重建。
		// 保留旧 loop —— 会话已不在运行态，下一次 createPluginSession 会重新装配。
		fmt.Fprintf(os.Stderr, "· rebuildLoop: %s 的运行态未装配，跳过重建\n", bs.workspace)
		return
	}
	prov, model, effort := bs.modelCfg()
	// 传 bs.wd ⇒ **cwd 跨重建存活**（切模型/切人格不该把工作目录清零）。
	loop, effortRef, caps, eng := m.buildLoop(ws, bs.id, prov, model, effort, bs.wd,
		func() context.Context { return bs.s.Context() }, bs.s.Registry(), bs.questions, ws.skills, profile, &sandboxReleaseGate{m: m, ws: bs.workspace, id: bs.id})
	bs.s.SetLoop(loop)
	bs.loop = loop
	loop.SetServiceTier(bs.serviceTierOf()) // 重建不丢档位（与 effort 同一条重建路径）
	bs.eng = eng
	bs.subagentEffort = effortRef // 子 agent 档位持有者随新引擎换代（旧引擎的 loop 已废弃）
	bs.skillCaps = caps           // 与本次 loop 注入清单的**同一对象**（skills 命令读它）
	if bs.voiceFront {
		m.attachVoiceBackgroundTool(bs, eng)
	}
	wireAgentResume(bs, eng)
}

// setGoalAlignmentReminderRounds 把运行中的提醒阈值同步到所有已创建会话。
// 只调用 AgentLoop setter，不替换 Session loop；当前运行下一次 Provider 请求读取新值，
// 会话历史、AgentContext、后台任务和上下文均保持不变。
func (m *manager) setGoalAlignmentReminderRounds(rounds int) {
	if rounds < 0 {
		rounds = 0
	}
	m.mu.Lock()
	wsList := make([]*workspaceRuntime, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		wsList = append(wsList, ws)
	}
	m.mu.Unlock()
	for _, ws := range wsList {
		ws.mu.Lock()
		sessions := make([]*bridgeSession, 0, len(ws.sessions))
		for _, bs := range ws.sessions {
			sessions = append(sessions, bs)
		}
		ws.mu.Unlock()
		for _, bs := range sessions {
			if bs.loop != nil {
				bs.loop.SetGoalAlignmentReminderRounds(rounds)
			}
		}
	}
}

// setSubagentConcurrency 把子 agent 并发槽上限同步到所有已创建会话（主池 + 辅池）。
// 只改容量（SlotPool.SetCapacity）：在途任务继续持有旧池的槽并归还给旧池，此后新派发
// 立即按新上限；不重建 loop/会话，不打断任何正在跑的子 agent。
func (m *manager) setSubagentConcurrency(spawn, explore int) {
	m.mu.Lock()
	wsList := make([]*workspaceRuntime, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		wsList = append(wsList, ws)
	}
	m.mu.Unlock()
	for _, ws := range wsList {
		ws.mu.Lock()
		sessions := make([]*bridgeSession, 0, len(ws.sessions))
		for _, bs := range ws.sessions {
			sessions = append(sessions, bs)
		}
		ws.mu.Unlock()
		for _, bs := range sessions {
			if bs.s == nil {
				continue
			}
			reg := bs.s.Registry()
			if reg == nil {
				continue
			}
			reg.SetConcurrency(spawn)
			reg.SetAuxConcurrency(explore)
		}
	}
}

// applySubagentConcurrency 从 settings.json（agent 段）重读并发槽上限并热应用：
// reload_settings 用（手改配置文件后无需重启；前端设置面板走 set_max_subagents 命令）。
func (m *manager) applySubagentConcurrency() {
	ag := loadAgentSettings()
	m.setSubagentConcurrency(ag.maxSubagents(), ag.maxExploreSubagents())
}

// setCompressThreshold 把自动压缩触发阈值同步到所有已创建会话的主 loop。
// 只调 AgentLoop setter，不重建 loop/会话：下一次压缩判定按新触发线
// （ContextWindow × Threshold）生效，上下文、历史、后台任务均不变。
// 改大会「更晚压缩」（上下文更长才触发），改小则「更早压缩」—— 两侧都不丢数据。
func (m *manager) setCompressThreshold(t float64) {
	m.mu.Lock()
	wsList := make([]*workspaceRuntime, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		wsList = append(wsList, ws)
	}
	m.mu.Unlock()
	for _, ws := range wsList {
		ws.mu.Lock()
		sessions := make([]*bridgeSession, 0, len(ws.sessions))
		for _, bs := range ws.sessions {
			sessions = append(sessions, bs)
		}
		ws.mu.Unlock()
		for _, bs := range sessions {
			if bs.loop != nil {
				bs.loop.SetCompressThreshold(t)
			}
		}
	}
}

// applyCompressThreshold 从 settings.json（agent 段）重读压缩阈值并热应用：
// reload_settings 用（手改配置文件后无需重启；前端设置面板走 set_compress_threshold）。
func (m *manager) applyCompressThreshold() {
	m.setCompressThreshold(loadAgentSettings().compressThreshold())
}

// setFirstChunkTimeout 把首字预算同步到所有已创建会话的主 loop。
// 只调 AgentLoop setter，不重建 loop/会话：**下一次 attempt** 按新预算生效（正在跑的
// 那次尝试仍用旧值 —— streamOnce 在 attempt 开头读一次），上下文/历史/后台任务均不变。
//
// 为什么必须可热更（2026-10-11 用户反馈）：弱网/长首字模型（GLM、Claude 长思考、跨境
// 链路、企业代理）在 30s 预算下每次尝试都被切成「上游故障」，重试 10 次全废 —— 首字
// 预算每次尝试独立计时，而重试不会让同一个慢模型变快。默认值已调宽到 90s，此处让
// 用户改完配置立即生效（不必重启、不必重开会话）。
//
// 子 agent / explore 的 loop 不在此列：它们按需构造、生命周期短（构建期读同一份
// settings），热改只影响之后新建的子 loop —— 与 setCompressThreshold 同一边界
// （那里也只推主 loop；子 loop 的压缩阈值同样是构建期注入）。
func (m *manager) setFirstChunkTimeout(d time.Duration) {
	m.mu.Lock()
	wsList := make([]*workspaceRuntime, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		wsList = append(wsList, ws)
	}
	m.mu.Unlock()
	for _, ws := range wsList {
		ws.mu.Lock()
		sessions := make([]*bridgeSession, 0, len(ws.sessions))
		for _, bs := range ws.sessions {
			sessions = append(sessions, bs)
		}
		ws.mu.Unlock()
		for _, bs := range sessions {
			if bs.loop != nil {
				bs.loop.SetFirstChunkTimeout(d)
			}
		}
	}
}

// applyFirstChunkTimeout 从 settings.json（agent 段）重读首字预算并热应用：
// reload_settings 用（手改配置文件后无需重启；前端设置面板走 set_first_chunk_timeout）。
func (m *manager) applyFirstChunkTimeout() {
	m.setFirstChunkTimeout(loadAgentSettings().firstChunkTimeout())
}

// applyMeshSettings 热应用 Session Mesh 设置（CmdReloadSettings 调用；不重启进程）。
// 流程：Hub 能力门（C1/C2）→ 远程网关启停 → rebuildAll（重建 loop 时 newSessionEngine
// 按新开关决定注册/移除 mesh 工具——Engine 无 UnregisterTool，移除工具靠重建 loop）。
// 幂等：同配置重复调用无副作用（Hub 门/网关启停幂等，rebuildAll 本就重建）。
func (m *manager) applyMeshSettings() {
	if m.hub == nil {
		return
	}
	ms := loadMeshSettings()
	// 界面语言（reload_settings 热切换时刷新 mesh_from 文案语言）
	if m.hub != nil {
		m.hub.SetUILang(loadUILang())
	}
	// C1：Hub 工具门（session_* 可用性；工具注册由 rebuildAll → newSessionEngine 决定）
	m.hub.SetToolsEnabled(ms.SessionEnabled)
	// 接线（幂等）：投递成功 → 唤醒目标会话 run loop；会话标题 → session_list Name
	m.wireMeshHub()
	// C2：远程网关启停（remote_enabled=true 才启动；幂等：同配置重复调用无副作用）。
	// peers/监听配置变化（保存节点后热生效）：网关在跑且配置已变 → Stop 重建
	//（dialLoop 只在 Start 时按 cfg.Peers 起拨号，旧网关不会连新增 peer——原缺陷）。
	if ms.RemoteEnabled && m.meshGW != nil && !m.meshCfgEquals(ms.Remote) {
		m.meshGW.Stop()
		m.meshGW = nil
		m.hub.SetRemote(false, nil)
	}
	if ms.RemoteEnabled && m.meshGW == nil {
		// 收到远程事件 → 投递到本机会话（hub.Send 统一寻址：SessionId 即本机 sid）。
		// SessionId 为空（node://<node> 不带 sid 的自动建会话请求）→ 在默认工作区新建会话
		// 并把消息投进去；新建的 sid 经 msg.SessionId 回填，由网关 ack 带回发送方。
		onEvent := func(ctx context.Context, fromNodeID string, msg *meshremote.InboundMessage) {
			if msg == nil {
				return
			}
			if msg.SessionId == "" {
				ws := m.firstWorkspace()
				if ws == "" {
					return // 无任何工作区：无处建会话（发送方将 ack 超时）
				}
				bs, err := m.create(ws, m.genID(), "") // 显式生成新会话 id
				if err != nil {
					return
				}
				msg.SessionId = bs.id // 回填：网关 ack 据此带 created_session
				_, _ = m.hub.Send(ctx, bs.id, msg.Body, *msg)
				// 自动建会话也走 AI 标题生成（与用户首条 query 同路径；正文纯净不含来源前缀）
				m.maybeGenSessionTitle(ws, bs, msg.Body)
				return
			}
			_, _ = m.hub.Send(ctx, msg.SessionId, msg.Body, *msg)
		}
		gw := meshremote.NewGateway(ms.Remote, m.hub.NodeID(), onEvent)
		// N7 宿主接线：本机会话摘要广播给远程（对端 session_list 可见本机会话）
		gw.SetSessionProvider(func() []meshremote.SessionInfo {
			if m.hub == nil {
				return nil
			}
			// Hub.List 含远程部分，这里只需本机——Hub 无独立本机查询，直接用 List 后滤远程
			items := m.hub.List(context.Background())
			out := make([]meshremote.SessionInfo, 0, len(items))
			for _, it := range items {
				if it.Node == m.hub.NodeID() {
					out = append(out, it)
				}
			}
			return out
		})
		if err := gw.Start(context.Background()); err != nil {
			m.hub.SetRemote(false, nil) // 明确：网关未起，node:// 走 ErrRemoteDisabled（防误导）
			m.out.writeLine(map[string]any{
				"event_type": "mesh_status", "ok": false,
				"error": err.Error(), "workspace": "", "session_id": "",
			})
			m.meshGW = nil
		} else {
			m.meshGW = gw
			m.lastMeshCfg = ms.Remote // 记录本次生效配置（peers 变化对比基线）
			m.hub.SetRemote(true, gw)
			m.out.writeLine(map[string]any{"event_type": "mesh_status", "ok": true})
		}
	} else if !ms.RemoteEnabled && m.meshGW != nil {
		m.meshGW.Stop()
		m.meshGW = nil
		m.hub.SetRemote(false, nil)
		m.lastMeshCfg = meshremote.Settings{} // 清基线：下次开启按全新配置启动
	}
	// 注：hub.SetRemote(true, gw) 幂等（同网关重复注入无害）；开关翻转见上。
}

// meshCfgEquals 判断本次 remote 配置与上次启动网关时是否一致（只比较影响拨号/监听的
// 字段：peers 增删/地址、监听、token、TLS；NodeID 参与握手不变不重启）。
func (m *manager) meshCfgEquals(cur meshremote.Settings) bool {
	if m.meshGW == nil {
		return false
	}
	return reflect.DeepEqual(cur.Peers, m.lastMeshCfg.Peers) &&
		cur.ListenAddr == m.lastMeshCfg.ListenAddr &&
		cur.AuthToken == m.lastMeshCfg.AuthToken &&
		cur.TLSCert == m.lastMeshCfg.TLSCert &&
		cur.TLSKey == m.lastMeshCfg.TLSKey
}

// wireMeshHub 把 Hub 的宿主侧回调接线（唤醒 + 标题）。幂等（重复调用只覆盖闭包）。
//   - onDelivered：消息入队成功 → 按 sid 全工作区找 bridgeSession → wakeRun（空闲续跑）。
//   - titleFn：取会话第一条 user 文本作 Name（与桌面列表 liveTitle 同逻辑；跨包借由
//     Session.Messages 实现，避免 desktop→session 反向依赖问题——Hub 回调本就是注入面）。
func (m *manager) wireMeshHub() {
	if m.hub == nil || m.meshWired {
		return
	}
	m.hub.SetOnDelivered(func(sid string) {
		if bs := m.sessionByID(sid); bs != nil {
			bs.wakeRun() // 关键修复：mesh 消息送达后唤醒空闲会话 run loop（原只 Ask 入队）
		}
	})
	m.hub.SetTitleProvider(func(sid string) string {
		if bs := m.sessionByID(sid); bs != nil {
			return liveTitle(bs, sid)
		}
		return ""
	})
	m.meshWired = true
}

// sessionByID 全工作区按 sid 找 bridgeSession（mesh 唤醒/标题用；sid 进程内唯一）。
func (m *manager) sessionByID(sid string) *bridgeSession {
	if sid == "" {
		return nil
	}
	m.mu.Lock()
	wss := make([]*workspaceRuntime, 0, len(m.workspaces)+len(m.hubRuntimes)+1)
	for _, ws := range m.workspaces {
		wss = append(wss, ws)
	}
	// Hub 智能体会话不在 m.workspaces（hubRuntimes 单独登记）：审批/提问
	// 的 need.Need.SessionID 是 hub.<agent>.dm，只扫项目工作区会永远找不到（P2-06 B1）。
	for _, ws := range m.hubRuntimes {
		wss = append(wss, ws)
	}
	// 全局语音智能体同样不在 workspaces（voice.global 不绑工作区）。
	if ws := m.globalVoiceRT; ws != nil {
		wss = append(wss, ws)
	}
	m.mu.Unlock()
	for _, ws := range wss {
		ws.mu.Lock()
		bs := ws.sessions[sid]
		ws.mu.Unlock()
		if bs != nil {
			return bs
		}
	}
	return nil
}

// firstWorkspace 取第一个注册的工作区路径（mesh 自动建会话的默认归属；无 → ""）。
func (m *manager) firstWorkspace() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for p := range m.workspaces {
		return p // map 无序：任一工作区即可（自动建会话无强归属语义）
	}
	return ""
}

// firstTextOf 取内容块里第一段非空文本（AI 标题输入；无文本返回 ""——纯图片消息不触发）。
func firstTextOf(blocks []core.Content) string {
	for _, b := range blocks {
		if b.Type == core.ContentTypeText {
			if t := titleTextFromUserInput(b.Content); t != "" {
				return t
			}
		}
	}
	return ""
}

// maybeGenSessionTitle 会话首次用户输入后触发异步 AI 标题生成（仅一次，进程内并发安全）：
//   - 仅桌面用户输入（CmdAsk/ask_batch）触发；IM/mesh 消息不算「用户首发 query」。
//   - 已有 AI 标题（Session 内存/恢复注入/jsonl meta）/ 会话历史已有 user 文本（非首条）
//     → 跳过；生成中（in-flight）→ 跳过（防并发双发）。
//   - 异步执行：不阻塞命令响应、不打断会话主 run；LLM 失败静默降级（标题保持现状）。
//
// 标题约束（prompt 侧 + 后处理双侧保证）：≤15 字符；跟随用户输入语言。
func (m *manager) maybeGenSessionTitle(wsPath string, bs *bridgeSession, firstText string) {
	if bs == nil || bs.derived() || strings.TrimSpace(firstText) == "" {
		return
	}
	wsKey := workspaceKey(wsPath)
	// 已生成（内存恢复/jsonl meta/titles 缓存任一命中）→ 不再调用
	if bs.s.AITitle() != "" || sessionTitles.get(wsKey, bs.id) != "" {
		return
	}
	// 非首次输入（历史已有 user 文本：冷恢复会话 / 消息已消费进 Messages）→ 不生成
	if firstUserText(bs.s.Messages()) != "" {
		return
	}
	// 会话绑定的 provider/model（异步期间快照）
	provName, model, effort := bs.modelCfg()
	if provName == "" || model == "" {
		return
	}
	// 在途去重：同一会话只允许一个生成任务（首次输入并发双发 / 重连重放）
	m.titleGenMu.Lock()
	if m.titleInFlight == nil {
		m.titleInFlight = map[string]bool{}
	}
	if m.titleInFlight[bs.id] {
		m.titleGenMu.Unlock()
		return
	}
	m.titleInFlight[bs.id] = true
	m.titleGenMu.Unlock()
	go func() {
		defer func() {
			m.titleGenMu.Lock()
			delete(m.titleInFlight, bs.id)
			m.titleGenMu.Unlock()
		}()
		m.genSessionTitle(wsPath, bs.id, wsKey, provName, model, effort, firstText)
	}()
}

// genSessionTitle 异步执行标题生成（goroutine；调用方已确认首次输入、无既有标题、
// 无在途任务）。
func (m *manager) genSessionTitle(wsPath, sid, wsKey, provName, model, effort, firstText string) {
	// 输入过长截断（只取前 200 字符作标题依据，省 token + 防异常输入）
	text := firstText
	if r := []rune(text); len(r) > 200 {
		text = string(r[:200])
	}
	sys := "You are a session title generator. Based on the user's first message, produce a concise title for this chat session. " +
		"Rules: at most 15 characters; use the SAME language as the user's message; output only the title — no quotes, punctuation, or explanation."
	req := &provider.StreamRequest{
		Model:    model,
		Provider: provName,
		// 同会话 id：标题生成属辅助请求，OpenCode Go 网关要求同样带
		// x-opencode-session（缺失 400；同 id 复用会话路由）。
		SessionID: sid,
		Config: &provider.RequestConfig{
			MaxTokens: 32,
			Thinking:  boolPtr(false), // 标题生成无需思考：省时省 token，非推理厂商亦兼容
			Effort:    provider.ReasoningEffortLevelLow,
		},
		Messages: []core.Message{
			core.NewSystemMessage(sys),
			core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: text}),
		},
	}
	// 独立超时：标题生成尽力而为，不能长期占用连接/资源
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p := m.provCfg.newProvider(provName)
	if p == nil {
		return
	}
	var out string
	if err := p.Stream(ctx, req, func(e provider.StreamEvent) error {
		if ev, ok := e.(provider.LLMEndEvent); ok {
			out = ev.Content
		}
		return nil
	}); err != nil || strings.TrimSpace(out) == "" {
		return // 失败/空 → 静默降级（下次不会再触发，标题维持 New Chat/首条文本）
	}
	title := normalizeGeneratedTitle(out)
	if title == "" {
		return
	}
	bs := m.sessionByID(sid)
	if bs == nil {
		return // 会话已删除：不写
	}
	// 1) 持久化到会话 jsonl meta（权威源，跨重启恢复）+ 内存
	wrote := bs.s.SetAITitle(context.Background(), title)
	// 2) titles.json 查询缓存同步（无论 SetAITitle 是否幂等跳过，缓存都要有值）
	sessionTitles.set(wsKey, sid, title)
	// 3) 广播 → 前端左栏即时更新（新标题才广播；恢复同值/重复生成不打扰）
	if wrote {
		m.broadcastSessionTitle(wsPath, sid, title)
	}
}

// normalizeGeneratedTitle 清洗 LLM 输出的标题：去引号/首尾空白/换行，限 15 字符。
func normalizeGeneratedTitle(raw string) string {
	t := strings.TrimSpace(raw)
	t = strings.Trim(t, "\"'「」『』“”‘’`（）()【】[]<>《》")
	t = strings.TrimSpace(t)
	// 折叠内部换行为空格
	t = strings.Join(strings.Fields(t), " ")
	if r := []rune(t); len(r) > maxGeneratedTitleRunes {
		t = string(r[:maxGeneratedTitleRunes])
	}
	return strings.TrimSpace(t)
}

// pushMeshSessions 本机会话集合变化（注册/注销/删除）→ 立即同步对端 session_list。
// 幂等：meshGW nil（remote 未开）时 no-op；对端会在握手/周期广播时自然补齐。
func (m *manager) pushMeshSessions() {
	if m.meshGW != nil {
		m.meshGW.PushSessions()
	}
}

// broadcastSessionTitle 标题生成完成 → 前端左栏即时更新（不必等下一次 list）；
// 远程 mesh 已连时立即 PushSessions 同步对端 session_list（不等 30s 周期广播）。
func (m *manager) broadcastSessionTitle(wsPath, sid, title string) {
	m.out.writeLine(map[string]any{
		"event_type": "session_title",
		"workspace":  wsPath,
		"session_id": sid,
		"title":      title,
	})
	m.pushMeshSessions() // 标题/摘要变化 → 即时推给对端（对端 session_list 秒级可见）
}

// meshStatus 本机 Session Mesh 状态（mesh_status 命令响应；设置页展示 + 排障）。
// 含：开关状态、node_id、监听地址、可连接地址（本机网卡非回环 IP，best-effort）、
// TLS 模式、已连节点、网关错误。
func (m *manager) meshStatus() map[string]any {
	st := map[string]any{
		"session_enabled": false,
		"remote_enabled":  false,
	}
	if m.hub == nil {
		return st
	}
	ms := loadMeshSettings()
	st["session_enabled"] = ms.SessionEnabled
	st["remote_enabled"] = ms.RemoteEnabled && m.meshGW != nil
	st["node_id"] = m.hub.NodeID()

	if m.meshGW != nil {
		addr := ms.Remote.ListenAddr
		st["listen_addr"] = addr
		// TLS 模式（cert+key 齐全 = wss；否则 ws）
		tlsOn := ms.Remote.TLSCert != "" && ms.Remote.TLSKey != ""
		st["tls"] = tlsOn
		scheme := "ws"
		if tlsOn {
			scheme = "wss"
		}
		// 可连接地址：监听是回环 → 补局域网/外网候选（网卡探测 best-effort）
		host, _, _ := net.SplitHostPort(addr)
		urls := []string{fmt.Sprintf("%s://%s", scheme, addr)}
		if host == "127.0.0.1" || host == "::1" || host == "" || host == "localhost" {
			for _, ip := range lanIPs() {
				urls = append(urls, fmt.Sprintf("%s://%s:%s", scheme, ip, portOf(addr)))
			}
		}
		st["connect_urls"] = urls
		// 已连节点
		links := m.meshGW.DirectLinks(context.Background())
		nodes := make([]map[string]any, 0, len(links))
		for _, l := range links {
			nodes = append(nodes, map[string]any{
				"node_id":      l.NodeID,
				"inbound":      l.Inbound,
				"connected_at": l.ConnectedAt,
				"last_seen":    l.LastSeen,
			})
		}
		st["links"] = nodes
		// 出站节点拨号状态（排障：为什么没连上 / ping RTT）
		peers := m.meshGW.PeerStatuses(context.Background())
		peerOut := make([]map[string]any, 0, len(peers))
		for _, p := range peers {
			peerOut = append(peerOut, map[string]any{
				"node_id":      p.ID,
				"addr":         p.Addr,
				"connected":    p.Connected,
				"last_error":   p.LastError,
				"last_attempt": p.LastAttempt,
				"last_success": p.LastSuccess,
				"rtt_ms":       p.RTTMs,
			})
		}
		st["peers"] = peerOut
		// 对端节点在线会话摘要（session_list 的远程部分；设置页「对端在线会话」展示）
		remoteSessions := make([]map[string]any, 0)
		for _, n := range m.meshGW.KnownNodes(context.Background()) {
			for _, si := range n.Sessions {
				remoteSessions = append(remoteSessions, map[string]any{
					"node":      si.Node,
					"id":        si.ID,
					"name":      si.Name,
					"status":    si.Status,
					"last_seen": si.LastSeen,
				})
			}
		}
		st["remote_sessions"] = remoteSessions
	} else {
		st["reason"] = "gateway not running (remote disabled or start failed)"
	}
	return st
}

// lanIPs 本机非回环 IPv4 地址（best-effort；供「别人怎么连我」展示）。
func lanIPs() []string {
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.To4() == nil {
				continue
			}
			out = append(out, ip.String())
		}
	}
	return out
}

// portOf 取 addr 的端口（缺省 17890）。
func portOf(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return "17890"
	}
	return port
}

// rebuildAll 热切换后重建全部会话 loop（set_provider）；模型在活跃 provider 缺失时回退默认。
func (m *manager) rebuildAll() {
	m.mu.Lock()
	wsList := make([]*workspaceRuntime, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		wsList = append(wsList, ws)
	}
	m.mu.Unlock()
	for _, ws := range wsList {
		ws.mu.Lock()
		sessions := make([]*bridgeSession, 0, len(ws.sessions))
		for _, bs := range ws.sessions {
			sessions = append(sessions, bs)
		}
		ws.mu.Unlock()
		for _, bs := range sessions {
			// 模型归属解析（问题六 + 2026-09）：会话模型属于哪个 Provider 以用户选择为准。
			// 1) providerExplicit（switch_model 显式 provider / UI 指定）→ 保留 bs.provider，
			//    仅当原 Provider 已删除/不再含该模型才回退全局解析（防字母序改写：glm-5.3-flash
			//    同时存在于 opencode+zhipu 时曾因 o<z 被改到 opencode，请求打到错误网关）。
			// 2) 否则（旧会话无显式归属）按模型名解析一次并记录归属，后续不再漂移。
			provName, model, effort, explicit := bs.cfgSnapshot()
			keep := explicit && m.provCfg.hasModelIn(provName, model)
			if !keep && provName != "" && m.provCfg.hasModelIn(provName, model) {
				keep = true // 会话已有归属且模型仍在该 Provider → 保留（不因 rebuildAll 漂移）
			}
			if !keep {
				if prov := m.provCfg.providerForModel(model); prov != "" {
					provName = prov
				} else {
					provName = m.provCfg.providerName()
					if !m.provCfg.hasModel(model) {
						model = m.provCfg.defaultModel()
					}
				}
				bs.editModelCfg(provName, model, "")
			}
			// 旧 loop 保活：in-flight Run 持旧 loop 引用直到本轮结束，就地推送运行时值，
			// 其后续轮次即按新窗口判定压缩（rebuildLoop 只换引用，覆盖不到在跑的 Run）。
			if bs.loop != nil {
				bs.loop.SetModel(model)
				bs.loop.SetMaxTokens(m.provCfg.maxTokensForIn(provName, model))
				bs.loop.SetContextWindow(m.provCfg.windowForIn(provName, model))
			}
			_ = effort
			m.rebuildLoop(bs)
		}
	}
}

// autoEnablePlugins 自动恢复「上次已启用」的插件（启用状态持久化到组件目录标记）。
// 本进程每工作区只执行一次（pluginsAuto 保护）：用户显式禁用后不会再被恢复；
// 未安装/启用失败仅记日志，不阻断。必须在持 ws.mu 之外调用（Enable 会建子进程连接）。
// 阻塞预算：embedded 的 ensureBrowserEmbed 已去 8s 同步等待（§7.2），此处仅剩 Enable 建连
// （≤15s connectTimeout）；启动路径的 runtime() 内调用保持同步（测试契约 + 避免锁内竞态）。
func (m *manager) autoEnablePlugins(ws *workspaceRuntime) {
	ws.mu.Lock()
	if ws.pluginsAuto {
		ws.mu.Unlock()
		return
	}
	ws.pluginsAuto = true
	ws.mu.Unlock()

	// §启动优化：异步执行（原同步阻塞 create()/会话创建——Enable ≤15s + embed 2s 是
	// 启动头号嫌疑）。异步后 create() 立即返回；Enable 完成时补 rebuildWorkspace 注册
	// 工具 + emitPluginStatus 通知 UI。竞态安全：pluginsAuto 提前置位防重入；goroutine
	// 在 Unlock 后启动，不持 m.mu（无死锁）。
	go m.autoEnablePluginsAsync(ws.path)
}

// autoEnablePluginsAsync 后台执行插件自动恢复（不阻塞会话创建/启动路径）。
func (m *manager) autoEnablePluginsAsync(wsPath string) {
	ctx := context.Background()
	ws := m.runtime(wsPath)
	if ws == nil {
		return // 运行态已摘除（关闭/删除）：没有插件要自动恢复
	}
	restored := false
	for _, cap := range ws.plugins.List() {
		we, ok := cap.(interface{ WasEnabled() bool })
		if !ok || !we.WasEnabled() {
			continue
		}
		// Browser 引擎开关（2026-09）：引擎=ego 时跳过 browser（MCP）插件自动启用——
		// 工具不注册进 Agent（互斥：ego 引擎下 agent 走 ego-browser skill）。
		// 用户显式切回 mcp 引擎后（browser_engine_set 或 settings 落盘 + 重启）恢复。
		if cap.ID() == browser.ID && m.getBrowserEngine() == EngineEgo {
			fmt.Fprintf(os.Stderr, "· 引擎=ego：跳过 browser 插件自动启用（browser_engine_set 切回 mcp 恢复）\n")
			continue
		}
		// Browser Use presentation=embedded：先起内嵌端点并注入插件，再 Enable，使
		// chrome-devtools-mcp 连接内嵌视图而非自启系统 Chrome 窗口（否则启动恢复会双开浏览器、
		// 内嵌视图白屏——enable 时没有端点导致 serverArgs 不发 --ws-endpoint 的根因）。
		// TEMP-STARTUP A6 异步子段：ensureBrowserEmbed（事件驱动等 attach，≤2s 超时）
		embStart := time.Now()
		if bp, isB := cap.(*browser.Plugin); isB && bp.Config().Presentation == browser.PresentationEmbedded {
			if _, err := m.ensureBrowserEmbed(); err != nil {
				fmt.Fprintf(os.Stderr, "✗ 自动启用 browser 前起内嵌端点失败: %v\n", err)
			}
		}
		startupLog("A6.async.ensureBrowserEmbed", embStart)
		// TEMP-STARTUP A6 异步子段：Enable 建连（≤15s）
		enStart := time.Now()
		if _, err := ws.plugins.Enable(ctx, cap.ID()); err != nil {
			fmt.Fprintf(os.Stderr, "✗ 自动启用插件 %s: %v\n", cap.ID(), err)
			continue
		}
		startupLog("A6.async.plugins.Enable("+cap.ID()+")", enStart)
		// IM 插件自动恢复后装配全局事件桥（与 enablePlugin 路径一致——否则消息/审批不路由）
		if cap.ID() == implugin.ID {
			m.attachIMBridge(wsPath)
		}
		restored = true
	}
	// 确有插件被自动恢复：重建工作区（注册工具进引擎）+ 推 plugin_status（UI 反映已启用）
	if restored {
		m.rebuildWorkspace(wsPath)
		m.emitPluginStatus(wsPath)
	}
}

// rebuildWorkspace 重建单个工作区的全部会话 loop（mcp_refresh 后工具集/连接状态更新）。
func (m *manager) rebuildWorkspace(wsPath string) {
	ws := m.runtime(wsPath)
	if ws == nil {
		// 插件虚拟 Project 未装配（已停用/已卸载）：没有会话 loop 可重建。
		// 这里**不**顺手装配 —— rebuild 是「让已存在的运行态跟上新配置」，不是打开会话。
		return
	}
	ws.mu.Lock()
	sessions := make([]*bridgeSession, 0, len(ws.sessions))
	for _, bs := range ws.sessions {
		if bs.derived() {
			continue // 派生会话保持原 loop（触发即跑、跑完归档）
		}
		sessions = append(sessions, bs)
	}
	ws.mu.Unlock()
	for _, bs := range sessions {
		m.rebuildLoop(bs)
	}
}

// parseMode 权限模式映射（客户端三模式 + 兼容旧名）：
// hitl=用户确认（write/edit/bash 执行前需审批）、auto=全自动执行（write/edit/bash
// 均不审批；bash 工具层静态拦截/沙箱仍生效）、full-access=完全访问（全部自动放行）。
// 旧名（plan/all-pass/manual/accept-edits）保留：兼容既有会话与测试。
// 只读工具（read_file/grep/glob/todo_*）恒 Auto —— 审批只门控变更类（write/edit/bash）。
func parseMode(name string) *agents.Mode {
	switch name {
	// plan_submit 已移除；plan 模式也不再作为客户端能力暴露。
	case "all-pass", "full-access":
		return &agents.Mode{Name: name, Approve: func(core.ToolCall) agents.ApprovalDecision { return agents.ApprovalAuto }}
	case "manual", "hitl":
		return &agents.Mode{Name: name, Approve: func(c core.ToolCall) agents.ApprovalDecision {
			switch c.Name {
			// 执行类工具能写文件；漏列 = 模型可绕过审批写任意文件。
			case "write_file", "edit_file", "bash":
				return agents.ApprovalRequired
			default:
				return agents.ApprovalAuto
			}
		}}
	case "accept-edits":
		return &agents.Mode{Name: "accept-edits", Approve: func(c core.ToolCall) agents.ApprovalDecision {
			switch c.Name {
			case "write_file", "edit_file":
				return agents.ApprovalAuto
			case "bash":
				return agents.ApprovalRequired
			default:
				return agents.ApprovalAuto
			}
		}}
	case "auto":
		// 全自动放行：bash/write/edit 均不弹审批（此前"自动判断"下 bash 自声明
		// 需审批，每次执行都弹窗等 60s，用户无感知即表现为"卡在工具调用"）。
		// 安全底线不变：bash 静态高危命令拦截 + 沙箱 + open 白名单在工具层仍生效。
		// 需要逐命令确认用 hitl/manual。
		return &agents.Mode{Name: "auto", Approve: func(core.ToolCall) agents.ApprovalDecision { return agents.ApprovalAuto }}
	default:
		return agents.NormalMode()
	}
}

func modeName(m *agents.Mode) string {
	if m == nil {
		return "normal"
	}
	return m.Name
}

// startupLog 启动耗时打点（TEMP-STARTUP：测量后移除）。
// **已停用**：不再写 ~/.go-code/startup.log、不写 stderr（启动诊断已完成，避免日志占用磁盘）。
// 保留 API 签名兼容调用点；如需重新诊断，恢复 msg 构造 + 双写逻辑即可。
func startupLog(_ string, _ time.Time) {}

// serve：stdio 事件循环（单进程承载所有工作区，workspace 随命令 payload 传入）
func serve() error {
	// TEMP-STARTUP A1：Go 二进制自身启动（main → serve 间隔）
	startupLog("A1.二进制启动(main→serve)", mainStart)
	serveStart := time.Now()
	// 不再要求启动即有 token：多 provider 配置（settings.json + env）缺 key 时
	// 首个 LLM 请求报错，前端设置里可填 key 热切换（set_provider）。
	pcStart := time.Now()
	pc := loadProviderConfig()
	startupLog("A2.loadProviderConfig", pcStart)
	m := &manager{
		workspaces:     map[string]*workspaceRuntime{},
		hubRuntimes:    map[string]*workspaceRuntime{},
		pluginRuntimes: map[string]*workspaceRuntime{},
		hubMsgDedup:    map[string]string{},
		provCfg:        pc,
		out:            newOut(os.Stdout),
		metrics:        NewFileMetricsStore(filepath.Join(metricsHomeDir(), "metrics.jsonl")),
		imPlugin:       implugin.New(implugin.DefaultConfigPath()), // 全局 IM 单例（跨 workspace 共享）
		hub:            session.NewHub(meshNodeID()),               // Session Mesh Hub（node id 持久化解析）
		memPrefs:       newMemoryPrefStore(),                       // Project Memory 开关（面板读写；会话装配期取值）
	}
	// 会话文件维护清扫（后台）：把「已结束、不会再被写入」的会话文件里
	// 攒下的 O(N²) 一次性收掉（实测子智能体 journal 13.4GB / 主会话 jsonl 6.8GB）。
	//
	// 为什么需要：自压缩是**被动**的（只在 SaveState 时检查）→ 已经死掉的文件
	// 永远等不到压缩。清扫复用同一套原子压缩逻辑，内容不变、恢复逐字节一致。
	// 限速执行，不与正常使用抢 IO；settings.checkpoint.sweep_journals=false 可关。
	//
	// 堆软上限必须在清扫**之前**设好：清扫那 5 分钟的 IO 风暴会把堆冲到
	// 3 GB（2026-11-12 实测），其中 2.8 GB 被系统换出到 swap 且再也回不来。
	applyMemoryLimit()
	// 2026-11-20：磁盘自动清扫**全部停用**。
	//
	// 为什么：2026-11-19 一次误删事故后，用户要求「把自动清理的脚本清除掉，不要保留」。
	// 审计结论（docs/RECOVERY_2026-11-19.md）：这些清扫的 root 虽然都锚在
	// ~/.go-code/* 与 $TMPDIR/*（不会碰工作区源码），但「应用在后台自行删除磁盘文件」
	// 这件事本身就是不可预期的风险源 —— 用户无法预知它删了什么、什么时候删。
	//
	// 停用的是**触发器**，不是删除函数本身：
	//   - sweepSessionFilesInBackground（会话清扫 + events gzip 封存 + sidecar 死字节回收）
	// 这些函数仍留在代码里（便于将来需要时手动调用），只是不再自动跑。
	//
	// 保留的：applyMemoryLimit（纯内存，不删文件）、sandbox.StartOrphanSweeper（只杀进程）。
	if loadCheckpointSettings().sweepJournals() && !disableAllDiskSweep {
		go sweepSessionFilesInBackground()
	}
	// 逃逸者兜底清扫（第 5 步）：setsid / 双重 fork 逃出进程组的残留 ⇒ 组杀够不着
	// ⇒ 靠「执行标记 + 父进程已死」认领并收掉（周期 60s）。
	m.orphanSweeper = sandbox.StartOrphanSweeper()
	// Browser 引擎开关：启动时读 settings.json 顶层 browser_engine（mcp|ego）。
	m.refreshBrowserEngine()
	startupLog("A2.5.browserEngine("+string(m.getBrowserEngine())+")", serveStart)
	// Session Mesh 启动自愈：settings 已持久化的 mesh 配置（开关/peers/监听）在 bridge
	// 重启后立即生效——不再依赖前端再触发一次 reload_settings（原缺陷：重启后网关静默停，
	// 保存的节点列表不拨号，跨机 session_list 为空）。
	m.applyMeshSettings()
	// 工作区清单（桌面左栏与手机共用）。文件缺失时由渲染进程首次 workspace_sync 灌入。
	m.wsReg = newWorkspaceRegistry(filepath.Join(appDataDir(), "workspaces.json"))
	// 手机端接入：默认只绑回环；HAI_MOBILE=off 可整体关闭（测试/排障）。
	if os.Getenv("HAI_MOBILE") != "off" {
		ms := newMobileServer(m, appDataDir())
		if err := ms.start("127.0.0.1:47800"); err != nil {
			fmt.Fprintln(os.Stderr, "mobile: 启动失败:", err)
			m.respTap = nil
		} else {
			m.mobile = ms
			fmt.Fprintf(os.Stderr, "mobile: http://%s/m/\n", ms.addr)
		}
	}
	cronStart := time.Now()
	m.startCron()
	startupLog("A3.startCron", cronStart)
	// 随包插件分发（2026-12）：内置插件集合目录（GO_CODE_BUILTIN_SURFACES_DIR，Electron
	// main 注入）→ ~/.go-code/surfaces/。放在 startSurfaceWatch 之前：安装只写一次 index，
	// 不需要 watcher 再为同一份变更补一条 push；也必须在 bridge_ready 之前 —— 渲染层首轮
	// surface:index 就要读到「上下文洞察 / 排行榜」。失败只打日志，不阻断启动。
	builtinSurfaceStart := time.Now()
	m.ensureBuiltinSurfaces()
	startupLog("A3.ensureBuiltinSurfaces", builtinSurfaceStart)
	// CreateMode 热加载：dev 安装的插件目录监听（没有 dev 插件时只挂一个 store 根，成本≈0）。
	surfaceWatchStart := time.Now()
	m.startSurfaceWatch()
	startupLog("A3.startSurfaceWatch", surfaceWatchStart)
	// Dream：记忆生命周期的定时巡检（与 cron 同一条触发链路，见 dream_scheduler.go）。
	dreamStart := time.Now()
	m.startDreamScheduler()
	startupLog("A3.startDreamScheduler", dreamStart)
	// Open Artifact 平台接线（P0-08）。flag=false 时 startPlatform 直接返回：
	// m.platform 恒 nil，旧工具/旧命令路径逐字不变。放在 cron/dream 之后：启动恢复
	// 若立即装配产物会话，createIn 拿到的 m.cron 等依赖已经就位。
	m.startPlatform()

	// P6-09：把磁盘上的群对话状态装回控制器（未投递的恢复排队、已投递未完成的标
	// interrupted 并写系统说明、坏文件只告警不覆盖）。放在 ready 之前：前端一打开
	// 群就该看到真实状态。
	m.restoreHubConversations()
	// P0/P1（§4.4/§4.6）：bridge 启动完成 → 发一次 ready 事件。
	// 前端 embed 自举以此为准（不再靠任意 command response 猜测 bridge 就绪）。
	startupLog("A4.bridge_ready(总启动)", serveStart)
	m.out.writeLine(map[string]any{"event_type": "bridge_ready"})

	// stdin 逐行读取：不用 Scanner（4MiB 行上限遇超长行会 ErrTooLong 终止整个服务）。
	// 用 Reader 逐行读 + 单行长度上限：超长行报错拒绝、继续服务（V2 资源边界观察项）。
	reader := bufio.NewReaderSize(os.Stdin, 64*1024)
	for {
		line, err := reader.ReadString('\n')
		if err == io.EOF {
			if line == "" {
				break
			}
			// 最后一行无换行：照常处理
		} else if err != nil {
			m.out.writeLine(map[string]any{"event_type": "command_response", "id": 0, "ok": false, "error": "stdin read: " + err.Error()})
			break
		}
		line = strings.TrimSpace(line)
		if line == "" {
			if err == io.EOF {
				break
			}
			continue
		}
		if len(line) > maxCommandLineBytes {
			m.out.writeLine(map[string]any{"event_type": "command_response", "id": 0, "ok": false, "error": fmt.Sprintf("command line too long (%d bytes, max %d)", len(line), maxCommandLineBytes)})
			if err == io.EOF {
				break
			}
			continue
		}
		var c command
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			m.out.writeLine(map[string]any{"event_type": "command_response", "id": 0, "ok": false, "error": "bad json: " + err.Error(), "code": "bad_json"})
			if err == io.EOF {
				break
			}
			continue
		}
		m.dispatchMu.Lock()
		m.dispatch(c)
		m.dispatchMu.Unlock()
		if err == io.EOF {
			break
		}
	}
	// stdin EOF → 优雅 Shutdown 全部会话（状态落盘）+ 停定时调度器 + 停文件监听
	m.stopCron()
	m.stopDreamScheduler()
	m.shutdownAll()
	m.stopFileWatches()
	return nil
}

// maxCommandLineBytes stdin 单条命令上限（4 MiB，与原 Scanner 上限一致；超限拒绝不终止服务）。
const maxCommandLineBytes = 4 * 1024 * 1024

// maxImageBlockBytes 单条 ask_batch 消息的图片 data URL 总量上限。
// 取值依据（P0 核心约束）：整条命令序列化成一行经 stdin 传输，受
// maxCommandLineBytes（4MiB）硬限 —— 图片 base64 膨胀 4/3，故单条消息的图片
// 必须留在「4MiB − JSON 转义与文本开销」以内。取 3MiB 留 ~1MiB 余量给文本块、
// JSON 转义（base64 无特殊字符，开销小）与命令封装。
// 注意：这是**传输层**闸门，与前端单图上限（压缩后 ≤2.5MiB）、工具结果内嵌图
// 上限（tools.defaultMaxImageBytes=3MiB）同口径收敛 —— 三者取同一个 3MiB 量级，
// 任何一层放行都不该让下一层静默失败。
const maxImageBlockBytes = 3 * 1024 * 1024

// imageBudgetExceeded 判断一组内容块的图片总量是否超限，返回 (超限, 实际字节数)。
// 只统计 image 块（text 体积由 maxCommandLineBytes 兜底；此处专盯图片——
// 它是唯一会因 base64 膨胀而意外撞线的内容）。
func imageBudgetExceeded(blocks []core.Content, limit int) (bool, int) {
	total := 0
	for _, b := range blocks {
		if b.Type == core.ContentTypeImage {
			total += len(b.Content)
		}
	}
	return total > limit, total
}

// humanBytes 人类可读字节数（错误信息用，与 tools.builtin 同款措辞）。
func humanBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0fKB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}

type command struct {
	Id      int            `json:"id"`
	Type    Command        `json:"type"` // 类型化命令名（V2 P2-PROTOCOL-03：编译期拼写检查）
	Payload map[string]any `json:"payload"`
	// internal 仅供 bridge 内部复用命令处理路径（IM 入向 → hub_send/hub_group_send）：
	// 不向 stdout 写 command_response —— 没有前端在等这个 id，写了只会污染事件流。
	internal bool
}

func strSlice(m map[string]any, k string) []string {
	v, _ := m[k].([]any)
	out := make([]string, 0, len(v))
	for _, x := range v {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func intNum(m map[string]any, k string, fallback int) int {
	if m == nil {
		return fallback
	}
	switch v := m[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	}
	return fallback
}

func str(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

// floatNum 从命令 payload 取浮点值（缺字段/类型不符 → fallback）。
//
// 只认 float64：bridge 的 stdin 主循环用标准 `json.Unmarshal` 解命令（无 UseNumber），
// 数字恒为 float64。刻意不做 int/int64/json.Number 分支 —— 那些在生产中不可达，
// 而 json.Number("abc").Float64() 会静默返回 0，正是"阈值 0 = 永不压缩"这类误配值
// 最危险的入口。与 str / boolVal 一样只做单类型断言，宽度靠调用方传 fallback 兜底。
func floatNum(m map[string]any, k string, fallback float64) float64 {
	if m == nil {
		return fallback
	}
	if v, ok := m[k].(float64); ok {
		return v
	}
	return fallback
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}

// boolPtr 返回 bool 指针（RequestConfig.Thinking 等可选字段用）。
func boolPtr(b bool) *bool {
	return &b
}

// parseCronIMChat 解析 cron 任务的 IM 推送目标（payload.im_chat）。
// 结构：{"gateway":"feishu","chat_id":"oc_xxx"}；nil/空对象 → nil（清除绑定）。
func parseCronIMChat(v any) *cron.IMChat {
	if v == nil {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	gw := str(m, "gateway")
	cid := str(m, "chat_id")
	if gw == "" || cid == "" {
		return nil
	}
	return &cron.IMChat{Gateway: gw, ChatID: cid}
}

// isEmptyContent 判断一组内容块是否为空：全部为空白文本、且无任何非文本块（如图片附件）。
// 用于 ask_batch 跳过「发了但没内容」的占位消息。
func isEmptyContent(blocks []core.Content) bool {
	hasMeaning := false
	for _, c := range blocks {
		if c.Type != core.ContentTypeText {
			return false // 有非文本块（图片等）→ 非空
		}
		if strings.TrimSpace(c.Content) != "" {
			hasMeaning = true
		}
	}
	return !hasMeaning
}

// int64Val payload 数字统一解析：JSON 解码 → float64；Go 测试/直传 → int / json.Number。
// 返回 (值, 是否为正数)。模型窗口/输出上限只接受正数。
func int64Val(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return int64(n), true
		}
	case int:
		if n > 0 {
			return int64(n), true
		}
	case json.Number:
		if f, err := n.Float64(); err == nil && f > 0 {
			return int64(f), true
		}
	}
	return 0, false
}

// resolveToken：环境变量优先，否则解析仓库根 .env
func resolveToken() string {
	if v := os.Getenv("DEEPSEEK_API_TOKEN"); v != "" {
		return strings.TrimSpace(v)
	}
	for _, p := range []string{".env", "../.env"} {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "DEEPSEEK_API_TOKEN=") {
				_ = f.Close()
				return strings.TrimSpace(strings.TrimPrefix(line, "DEEPSEEK_API_TOKEN="))
			}
		}
		_ = f.Close()
	}
	return ""
}

// mainStart 进程启动时刻（TEMP-STARTUP A1：二进制加载 → serve 间隔）。
var mainStart = time.Now()

func main() {
	flag.String("workspace", "", "（已废弃）工作区根目录：现在随命令 payload 传入")
	flag.Parse()
	if err := serve(); err != nil {
		fmt.Fprintln(os.Stderr, "✗", err)
		os.Exit(1)
	}
}

// 空闲会话 LRU。
//
// ## 预算怎么来的（2026-11-13 重测，**旧值是错的**）
//
// 旧注释写的是「20 个真实会话并存仅 5.6MB（≈0.3MB/会话）… mmap 是虚拟地址 +
// page cache，多会话共享，不按会话倍增」。**这个测量错了**，错在两处：
//
//  1. **压缩块让 mmap 不再免费** —— sidecar 里 90% 的块是 zlib 压缩的，
//     mmap 窗口在读取时必须解压成**堆缓冲**。当时没有解压 ⇒ 逐块解压
//     **259MB/会话**（2026-11-13 实测：pprof inuse_space 里 io.ReadAll 占 64%）。
//     已修（session/block_span.go 惰性解压），但**窗口本身**仍是实打实的堆。
//  2. 窗口解码后的结构（2063 块 + 975 张 agent 卡片及其 items）**本来就要占堆**，
//     它不属于「映射头」，属于数据本身。
//
// 重测（同一实验台，真实 40,819 块会话）：
//
//	改前：422.6MB/会话（20 会话 8.45GB）
//	改后：152.3MB/会话（20 会话 3.05GB）
//
// 剩下这 152MB 是**真正要显示的数据**（窗口文本 + 卡片 items + 索引表），
// 不是浪费。按它定预算。
//
// 推论：旧的 `maxLiveSessions()=64` 实际允许 64 × 420MB = **27GB** 同时驻留
// —— 这就是「应用把机器吃满」的机制。新的上限是 5 个会话（≈750MB 最坏），
// 与 GOMEMLIMIT（2GB）相称。
// sessionMemBudgetBytes 是「同时驻留的会话」内存预算（512MB，真实堆口径）。
//
// **var 而不是 const**：淘汰判据要能被测试注入（生产恒为这个值）。
var sessionMemBudgetBytes int64 = 512 << 20

const (
	// sessionLiveCostBytes 是保守的单会话成本（96MB）：实测 152MB/会话
	// （含窗口 2063 块 + 卡片 items），留 1/3 余量给尚未测到的大会话。
	sessionLiveCostBytes = 96 << 20
	maxLiveSessionsHard  = 64 // 句柄/映射上限，正常不会先于内存预算触发
	// sessionEvictGrace 是「最近被访问过就不淘汰」的窗口：新会话首提交的 debounce
	// 是 800ms，留 10s 足够让 coordinator 把最后一次提交落盘，避免淘汰丢改动。
	sessionEvictGrace = 10 * time.Second
)

// maxLiveSessions 是同时驻留的空闲会话上限。
func maxLiveSessions() int {
	n := int(sessionMemBudgetBytes / sessionLiveCostBytes)
	if n > maxLiveSessionsHard {
		n = maxLiveSessionsHard
	}
	if n < 1 {
		n = 1
	}
	return n
}

// evictIdleSessionsLocked 在新增会话后按 LRU 淘汰空闲会话（调用方持 ws.mu）。
//
// 绝不淘汰：刚创建的 keepID、有 run 在跑的、10s 内被访问过的。
// 若候选都不满足（全在跑），**允许超预算** —— 不为了守预算打断运行中的 run。
//
// 口径（2026-11-18 改）：在「会话数上限」之外**叠加一个字节预算**。
// 为什么：会话成本按事件数缩放（预算假设 96MB/会话，实测真实值 248MB，2.6 倍），
// 只按个数记账等于「1 个大会话顶掉 5 个普通会话的额度」——
// 实测 bridge 曾同时驻留 6 个会话 ≈ 1.2GB，把 16G 机器的 swap 撑到 91%。
// 字节预算取 reducer 的估算值（ApproxBytes）：口径稳定即可，淘汰本来就是启发式。
//
// 会话数上限**保留**：小会话场景行为不变（≤5 个不淘汰），
// 只是字节账算不过来时**额外**淘汰。
func (m *manager) evictIdleSessionsLocked(ws *workspaceRuntime, keepID string) []*bridgeSession {
	limit := maxLiveSessions()
	var victims []*bridgeSession
	for {
		overCount := len(ws.sessions) > limit
		overBytes := false
		if !overCount {
			var total int64
			for _, bs := range ws.sessions {
				total += sessionCostBytes(bs)
			}
			overBytes = total > sessionMemBudgetBytes
		}
		if !overCount && !overBytes {
			return victims
		}
		var victim *bridgeSession
		var oldest int64
		now := time.Now()
		for id, bs := range ws.sessions {
			if id == keepID {
				continue
			}
			// 不只 running：Hub 任务可能已 Ask 未开跑（hubDispatchPending）、
			// 群轮已投递未回复（hubGroupBusy）、AgentEnd 未结算（hubSettling），
			// 或输入还在 inbox 里（PendingCount>0），或仍有活跃 VoiceSession。
			// 这些会话被淘汰 = 任务/语音直接丢失，LRU 必须与这些忙口径一致。
			if hubSessionBusy(bs) || (bs.s != nil && bs.s.PendingCount() > 0) || bs.voiceBusy() {
				continue
			}
			if now.Sub(time.Unix(0, bs.lastUsed.Load())) < sessionEvictGrace {
				continue
			}
			if victim == nil || bs.lastUsed.Load() < oldest {
				victim, oldest = bs, bs.lastUsed.Load()
			}
		}
		if victim == nil {
			startupLog("A7.evictSkip: 无空闲会话可淘汰，超过上限继续运行", now)
			return victims
		}
		delete(ws.sessions, victim.id)
		victims = append(victims, victim)
	}
}

// sessionCostBytes 估算一个驻留会话的堆占用（0 = 没有 reducer 或还没加载）。
func sessionCostBytes(bs *bridgeSession) int64 {
	if bs == nil || bs.reducer == nil {
		return 0
	}
	return bs.reducer.ApproxBytes()
}

// sweepSessionFilesInBackground 后台清扫会话文件（限速）。
//
// 参数与判据见 session.SweepSessionFiles 的注释。默认阈值 4MB：
// 实测 2258 个子智能体 journal 里 997 个 > 4MB（合计 13.4GB），压完约 1.3GB。
//
// 顺带做 **P3-1 的 record 清扫**（record 瘦身为 manifest + 标量 + 块引用）：
// 实测全量 447 个会话的 record + .bak 共 4.0GB，其中 1.22GB 是 SDK 上下文的
// 冗余副本、2.59GB 是内嵌块（formal/.bak 各一份）—— 搬进 sidecar 后只存一份。
// 实测单个工作区 710MB → 75.5MB（省 89%）。
func sweepSessionFilesInBackground() {
	root := filepath.Join(appDataDir(), "sessions")
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintln(os.Stderr, "sweep: panic:", r)
		}
	}()
	// 清扫索引：记「哪些文件已经清过、且自那时起没动过」。
	//
	// 清扫本质是**一次性形态迁移**，不是常驻工序 —— P0–P5' 落地后会话文件
	// 已经是新形态，每次启动再全量扫一遍是纯浪费（实测每次启动固定烧
	// ~105 秒限速 sleep + 1.5 GB 读 + 487 次 fsync）。
	//
	// 索引只用于**跳过**（连文件都不打开），不参与任何写入决策 ⇒ 索引算错
	// 最多多扫一遍，不会写坏数据。版本变了（清扫逻辑改了）→ 旧指纹全部
	// 作废 → 触发一次全量。
	ix := session.OpenSweepIndex(filepath.Join(appDataDir(), "checkpoint_sweep.json"), session.SweepIndexVersion)
	// 死字节回收用**独立索引**（见下面的说明：两者都按 sidecar 路径记指纹）。
	cix := session.OpenSweepIndex(filepath.Join(appDataDir(), "checkpoint_sweep_compact.json"), session.SweepIndexVersion)
	defer func() {
		if err := cix.Flush(); err != nil {
			fmt.Fprintln(os.Stderr, "sweep compact index: 落盘失败:", err)
		}
	}()
	// 清扫结束把内存还给 OS。
	//
	// 这一轮是启动期**唯一的堆峰值来源**（实测冲到 3 GB，其中 2.8 GB 被系统
	// 换出到 swap —— Go 的 scavenger 慢慢还，但机器颠簸时它宁可换出也不释放）。
	// FreeOSMemory = 一次完整 GC + 立刻归还 ⇒ 高水位当场消掉，而不是留着
	// 等系统慢慢换出。
	//
	// 顺序：先落索引（defers 是后进先出），再还内存。
	defer debug.FreeOSMemory()
	defer func() {
		if err := ix.Flush(); err != nil {
			fmt.Fprintln(os.Stderr, "sweep index: 落盘失败:", err)
		}
	}()

	res, err := session.SweepSessionFiles(root, sweepMinFileBytes, session.DefaultCompactKeepStates, false, sweepPause, ix)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sweep: 失败:", err)
	} else {
		fmt.Fprintf(os.Stderr, "[checkpoint] 清扫会话文件: %d 个超阈（%d 个压缩，跳过 %d）%.1fMB → %.1fMB，用时 %s\n",
			res.Files, res.Compacted, res.Skipped, float64(res.Before)/1e6, float64(res.After)/1e6, res.Elapsed.Round(time.Millisecond))
	}
	// sidecar 压缩清扫（P4）：存量 sidecar 里未压缩的块就地压一遍。
	// 实测 6 个最大的 sidecar：2256MB → 395MB（省 82.5%）。
	// 只动 sidecar、不碰 record（摘要算逻辑内容 ⇒ Sum 不变）。
	cres, cerr := session.SweepBlockStores(root, sweepPause, ix)
	if cerr != nil {
		fmt.Fprintln(os.Stderr, "sweep blocks: 失败:", cerr)
	} else if cres.Rewritten > 0 || cres.Skipped > 0 {
		fmt.Fprintf(os.Stderr, "[checkpoint] 压缩 sidecar: %d 个文件（%d 个重写，跳过 %d）%.1fMB → %.1fMB（压缩 %d/%d 块），用时 %s\n",
			cres.Files, cres.Rewritten, cres.Skipped, float64(cres.Before)/1e6, float64(cres.After)/1e6,
			cres.Blocks, cres.BlocksTotal, cres.Elapsed.Round(time.Millisecond))
	}
	// sidecar 死字节回收（2026-11-19，爬 3）：把「同一 id 的历史版本」扔掉。
	//
	// 实测：一个大会话 828.7MB 里只有 111.2MB 是活的（**死字节 86.6%**）。
	// 回收机制本来就有（needsCompactAt），但**只在提交时触发** ⇒ 冷会话没人管。
	//
	// 用**独立索引**（不与压缩清扫共用）：两者都按 sidecar 路径记指纹，
	// 共用会互相「清过且没动过 ⇒ 跳过」⇒ 一方刚标过，另一方就再也不会碰这个文件。
	cres2, cerr2 := session.SweepBlockStoreDeadBytes(root, session.SweepCompactMinBytesDefault, sweepPause, cix)
	if cerr2 != nil {
		fmt.Fprintln(os.Stderr, "sweep compact: 失败:", cerr2)
	} else if cres2.Files > 0 || cres2.OrphanTmp > 0 || cres2.VerifyErr > 0 {
		fmt.Fprintf(os.Stderr, "[checkpoint] 回收 sidecar 死字节: %d 个文件 %.1fMB → %.1fMB（省 %.1fMB），孤儿 tmp %d 个，校验失败 %d 个，用时 %s\n",
			cres2.Files, float64(cres2.Before)/1e6, float64(cres2.After)/1e6, float64(cres2.Saved())/1e6,
			cres2.OrphanTmp, cres2.VerifyErr, cres2.Elapsed.Round(time.Millisecond))
	}
	// events 日志 gzip 封存（2026-11-19，爬 4）：**不删内容**，只换编码。
	//
	// 实测 528 个事件文件 / 6.7GB / 最早 8-29，**全仓库无任何保留期逻辑**
	// ⇒ 只涨不消。JSON 文本 gzip 压缩比 6–7× ⇒ 6.7GB → 约 1GB。
	//
	// 放在启动清扫的最后：它最慢（1–2 分钟 CPU），前面几项先做完。
	ares, aerr := archiveEventsFiles(filepath.Join(appDataDir(), "events"), eventsArchiveMinAge, eventsArchiveMaxBytesPerRun, sweepPause)
	if aerr != nil {
		fmt.Fprintln(os.Stderr, "events archive: 失败:", aerr)
	} else if ares.Files > 0 {
		fmt.Fprintf(os.Stderr, "[events] 封存 %d 个事件日志 %.1fMB → %.1fMB（省 %.1fMB），跳过 %d，放弃 %d，用时 %s\n",
			ares.Files, float64(ares.Before)/1e6, float64(ares.After)/1e6, float64(ares.Saved())/1e6,
			ares.Skipped, ares.Aborted, ares.Elapsed.Round(time.Millisecond))
	}
	// record 清扫（P3-1）：与上面同一把限速思路，独立失败互不影响。
	rres, rerr := session.SweepRecordFiles(root, sweepPause, ix)
	if rerr != nil {
		fmt.Fprintln(os.Stderr, "sweep record: 失败:", rerr)
		return
	}
	if rres.Stripped > 0 || rres.Skipped > 0 {
		fmt.Fprintf(os.Stderr, "[checkpoint] 清扫 record: %d 个（%d 个搬进 sidecar，跳过 %d）%.1fMB → %.1fMB，用时 %s\n",
			rres.Stripped, rres.Migrated, rres.Skipped, float64(rres.Before)/1e6, float64(rres.After)/1e6, rres.Elapsed.Round(time.Millisecond))
	}
}

// 清扫参数。
const (
	// sweepMinFileBytes 是「值得压缩」的体积下限（4MB）。
	sweepMinFileBytes = 4 << 20
	// sweepPause 是每个文件之间的间隔（限速：避免 12GB 的重写把 IO 打满）。
	sweepPause = 100 * time.Millisecond
)

// bridgeMemLimitDefaultMB 是堆软上限的默认值（MB）。
//
// 为什么是 2 GiB（2026-11-12 实测）：Go 默认 GOGC=100 ⇒ 堆目标 = 活堆 × 2。
// 启动清扫处理 28 GB 时堆冲到 3 GB，2.8 GB 被系统换出到 swap 且**再也回不来**
// （Go 的 scavenger 慢慢还，但机器在颠簸时把它换出而不是释放）。
// 2 GiB 给日常负载（常驻实测 90–330 MB）留了 6 倍以上余量，
// 又能把清扫那一下的峰值压掉三分之一。
const bridgeMemLimitDefaultMB = 2048

// applyMemoryLimit 设堆软上限。
//
// 优先级：GOMEMLIMIT 环境变量 > settings.checkpoint.mem_limit_mb > 默认 2 GiB。
// 环境变量优先是因为它是运行时的显式设置，debug.SetMemoryLimit 会**覆盖**它。
// 配置为 0 或负数 → 不设上限（回到 Go 默认行为）。
func applyMemoryLimit() {
	if v := os.Getenv("GOMEMLIMIT"); v != "" {
		fmt.Fprintf(os.Stderr, "[checkpoint] 堆上限：GOMEMLIMIT=%s（环境变量优先）\n", v)
		return
	}
	mb, explicit := loadCheckpointSettings().memLimitMB()
	if !explicit {
		mb = bridgeMemLimitDefaultMB
	}
	if mb <= 0 {
		fmt.Fprintln(os.Stderr, "[checkpoint] 堆上限：不设限（settings 显式关闭）")
		return
	}
	debug.SetMemoryLimit(mb << 20)
	fmt.Fprintf(os.Stderr, "[checkpoint] 堆上限：%d MB（软上限，GC 提前介入）\n", mb)
}
