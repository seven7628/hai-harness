import { useEffect, useMemo, useRef, useState } from 'react'
import type { ClipboardEvent as ReactClipboardEvent, DragEvent as ReactDragEvent } from 'react'
import { cacheHit, currentContextHit } from '../lib/cache'
import { ctxEstimatedOf, ctxTokensOf, ctxWindowOf } from '../lib/ctxScope'
import { fmtDuration } from '../lib/duration'
import { useNow } from '../lib/useNow'
import { useAppStore, modelWindowOf, QUEUE_CAP, queuedText, queuedHasAttach, modelSupportsImage, inputTypesForProvider, BUILTIN_SLASH, mainRunActive, isSubAgentRun, agentQueueKey, widgetDraftKey } from '../store/useAppStore'
import type { QueuedContent, QueuedInput } from '../store/useAppStore'
import { encodeWidgetAction } from '../lib/widgetSpec'
import { WidgetActionStrip } from './WidgetActionStrip'
import { agentRunStateFromView } from '../lib/agentTree'
import type { ViewAgentBlock, ViewRunNode } from '../lib/agentTree'
import { useScopedCompression } from './sessionScope'
import { SendIcon, StopIcon, ChevronDown, ChevronLeft, ChevronRight, ImageIcon, AccessIcon, EffortIcon, TierIcon, Sparkles, MicIcon, PaperclipIcon, FileIcon, LayersIcon, PlugIcon, QuoteIcon } from './icons'
import { CtxRing, fmtTokens, ChipMenu } from './ui'
import { AgentPickerChip } from './AgentPickerChip'
import { AgentGlyph } from './agents/AgentGlyph'
import {
  BUILTIN_AGENT_ID,
  agentDisplayName,
  agentUnavailableReasonKey,
  isAgentSelectable,
} from '../lib/externalAgents'
import CompactConfirm from './CompactConfirm'
import CtxBreakdownPanel from './CtxBreakdown'
import FileRefPanel from './FileRefPanel'
import './runtime/pop/pop.css'
import './runtime/fan/fan.css'
import { CapsPop, capsCountOf } from './runtime/prompt/CapsPop'
import './runtime/prompt/caps.css'
import TodoPanel from './TodoPanel'
import { useT } from '../i18n'
import { shortReason } from '../lib/shortReason'
import { mcpRefToken, pluginRefToken, slashTokenMatches } from '../lib/slashRef'
import {
  adoptInputHistory, findHistoryImages, historyDirection, historyItem, imageFingerprints, imageKey,
  inputHistoryScope, mergeInputHistories, readInputHistory, recallNewer, recallOlder,
  recordInputHistory, replaceInputHistory,
  type HistoryImageFingerprint, type HistoryNavigation, type InputHistoryItem,
} from '../lib/inputHistory'
import { getTransport } from '../transport'
import { useVoiceStore } from '../voice/voiceStore'
import { VOICE_GLOBAL_SESSION_ID } from '../voice/voiceRpc'
import { appendDraftText, composerPreviewOf, stabilizeTranscript, voiceEchoOf } from '../lib/voiceEcho'
import { MicRealtimeSession, micRealtimeUrl } from '../lib/micRealtime'
import {
  MIC_PARTIAL_INTERVAL_CLOUD_MS, MIC_PARTIAL_INTERVAL_LOCAL_MS, MIC_PARTIAL_TICK_MS,
  MIC_SAMPLE_RATE, concatInt16, downmixToInt16, int16Bytes, pcm16ToWav, shouldSendMicPartial,
} from '../lib/micPcm'
import { sttIsLocalService } from '../lib/sttConfig'
import { subscribeUI } from '../lib/uiBus'
import {
  acceptImages, dataUrlBytes, fmtBytes,
  MAX_IMAGE_ATTACHMENTS, MAX_IMAGE_DATA_URL_BYTES,
} from '../lib/imageAttach'
import {
  composeUserMessage, messagePreview, parseMessageQuotes, quotesSignature,
  type MessageQuote,
} from '../lib/userQuote'

const EFFORTS = [
  { key: 'none', label: 'None' },
  { key: 'minimal', label: 'Minimal' },
  { key: 'low', label: 'Low' },
  { key: 'medium', label: 'Medium' },
  { key: 'high', label: 'High' },
  { key: 'xhigh', label: 'XHigh' },
  { key: 'max', label: 'Max' },
]

// 斜杠命令（/ 前缀即命令）：/技能名 → 加载技能；/summary → 压缩；/clear → 清空上下文；
// /reload_skills → 重扫 .agents/skills + .go-code/skills 技能注册表（无需重启）。
// 命令列表 = 启用技能（/技能名）+ summary + clear + reload_skills；输入框首字符 / 时自动展示 + 前缀过滤。
// hasFileDrag 判定拖拽是否携带文件：只处理 files 类拖拽，文本/链接/页内元素拖拽
// 不拦截（保持浏览器默认行为——拖文本进输入框是正常操作）。
// 文档附件（本地文件）不复制、不上传：只记路径，发送时拼成既有 @引用 语法，
// 由服务端 fileref 机制展开内容给模型（展开/截断检测/二进制检测/敏感路径闸门都已实现）。
// 这里只保留展示所需的最小字段（name/size 仅用于附件条渲染）。
type DocRef = { path: string; name: string; size: number }
/** 单条消息的文档引用数量上限（再多模型也读不完；与图片附件同样给出明确提示）。 */
const MAX_DOC_REFS = 10
/**
 * ↑/↓ 历史回溯的运行期图片缓存预算（data URL 字符数）。
 * 图片字节不写 localStorage（100 张 × 3MiB 会撑爆配额）；这里只缓存最近用过的，
 * 超出预算按插入顺序淘汰。重启后仍可从会话转录的 user 块按指纹找回（见 resolveHistoryImages）。
 */
const HISTORY_IMAGE_CACHE_CHARS = 32 * 1024 * 1024
/** 无附件时的稳定空数组：避免 `?? []` 每次渲染都产生新引用，把历史签名 effect 变成每帧跑。 */
const NO_ATTACHMENTS: QueuedContent[] = []
/** 进入历史前的完整草稿：正文 + 文档引用 chips + 图片原图 + 引用/评论（↓ 越过最新 / Esc 时原样恢复）。 */
type HistoryDraft = { text: string; refs: DocRef[]; attachments: QueuedContent[]; quotes: DraftQuote[] }
/** 回填后的状态签名：用于区分「历史回填触发的渲染」与「用户真的改了输入」。 */
type HistoryShown = { text: string; refsKey: string; imagesKey: string; quotesKey: string }
/**
 * 一条引用（来源 + 原文 + 可选的用户评论）。
 *
 * 输入框里**只显示来源 chip**，原文不再塞进 textarea（用户 2027-01 决策：标签更清楚；
 * 正文发送时由 lib/userQuote 拼回消息前缀，照样发给 Agent / 落进事件日志）。
 * key = `来源 id ␀ 文本`：同一来源的同一段文本**只挂一个 chip**（连点/面板重挂载的重复
 * 投递在这里被吃掉）。chips 按 draftKey 存 —— 引用属于那份草稿，切会话不应该跟着漂。
 */
type DraftQuote = { key: string; title: string; text: string; comment?: string }
const NO_QUOTES: DraftQuote[] = []
/** 引用 chip 的稳定 key（同一来源 + 同一段文本只挂一枚）。 */
function draftQuoteKey(sourceId: string, text: string): string {
  return `${sourceId}\u0000${text}`
}
/** 「添加文件」/拖拽目标的类型过滤（引用不复制，所以放宽到常用文档而非全类型）。 */
const DOC_ACCEPT = 'image/*,.pdf,.docx,.xlsx,.xlsm,.xls,.pptx,.csv,.html,.htm,.txt,.md,.json'
/** DOC_ACCEPT 的扩展名部分（原生对话框 filters 用；不带 * 与点）。 */
const DOC_EXTENSIONS = DOC_ACCEPT.split(',').filter((s) => s.startsWith('.')).map((s) => s.slice(1))

export function hasFileDrag(dt: DataTransfer | null): boolean {
  if (!dt) return false
  return Array.from(dt.types ?? []).includes('Files')
}

// 拖拽内容分类（决定提示文案）：image=全是图片；doc=全是非图片（含文件夹：其 type 为空串）；
// mix=图片与非图片混拖。DataTransferItem.type 在 dragenter 阶段即可读，不必等 drop。
function dragKindOf(dt: DataTransfer | null): 'image' | 'doc' | 'mix' {
  const items = Array.from(dt?.items ?? []).filter((i) => i.kind === 'file')
  if (items.length === 0) return 'doc'
  const hasImage = items.some((i) => i.type.startsWith('image/'))
  const hasDoc = items.some((i) => !i.type.startsWith('image/'))
  return hasImage && hasDoc ? 'mix' : hasImage ? 'image' : 'doc'
}

export function insertTextAtSelection(value: string, inserted: string, start: number, end: number) {
  const next = value.slice(0, start) + inserted + value.slice(end)
  return { value: next, caret: start + inserted.length }
}

// 输入框高亮 token 化：/命令（第一行行首）渲染为命令徽章；@引用（词边界起始的 @xxx）渲染为
// 引用徽章；其余原样（含换行）——textarea 透明文字 + 背景 overlay 显徽章。
type HL = { t: string; k: 'plain' | 'cmd' | 'ref' }
function tokenizeInput(text: string, commands: string[]): HL[] {
  const out: HL[] = []
  // 第一行行首 /命令 → 命令徽章
  const nl = text.indexOf('\n')
  const first = nl >= 0 ? text.slice(0, nl) : text
  const m = first.match(/^(\/\S*)/)
  let cmdPrefix = ''
  if (m && m[1] && commands.some((c) => c.toLowerCase() === m[1].toLowerCase())) {
    cmdPrefix = m[1]
    out.push({ t: m[1], k: 'cmd' })
  }
  const rest = text.slice(cmdPrefix.length)
  // @引用：仅词边界（行首或前导空白）后的 @xxx（邮箱 foo@bar 不误伤）
  const re = /(^|[\s])@[^\s]+/g
  let i = 0
  let mm: RegExpExecArray | null
  while ((mm = re.exec(rest))) {
    if (mm.index > i) out.push({ t: rest.slice(i, mm.index), k: 'plain' })
    if (mm[1]) out.push({ t: mm[1], k: 'plain' }) // 前导空白保持普通文本
    out.push({ t: mm[0].slice(mm[1].length), k: 'ref' })
    i = mm.index + mm[0].length
  }
  if (i < rest.length) out.push({ t: rest.slice(i), k: 'plain' })
  return out.filter((s) => s.t !== '')
}
function highlightInput(text: string, commands: string[]): React.ReactNode {
  return (
    <>
      {tokenizeInput(text, commands).map((s, i) =>
        s.k === 'cmd' ? (
          <span className="input-cmd" key={i}>{s.t}</span>
        ) : s.k === 'ref' ? (
          <span className="input-ref" key={i}>{s.t}</span>
        ) : (
          <span key={i}>{s.t}</span>
        ),
      )}
    </>
  )
}

export default function Composer({ variant = 'desktop' }: { variant?: 'desktop' | 'mobile' } = {}) {
  const t = useT()
  // 手机（P8-02）：会话面整体复用，但**桌面专属入口按能力隐藏** —— 不是 CSS 藏起来
  // 留一个点得动的死按钮，而是不渲染：
  //   · 模型/思考强度/模式芯片 → 手机 bridge 的 allowlist 没有 switch_model/mode/effort，
  //     点了只会 403（desktop/bridge/mobile_server.go）；
  //   · 上下文环（→ 压缩确认）与斜杠命令菜单 → 走 compact / command，同样未放行；
  //   · 图片/文件选择器 → 手机 transport 的 pickFsFiles 返回空（没有 Electron 对话框）；
  //     粘贴图片仍可用（onPaste 与按钮无关）；
  //   · @ 文件引用面板 → 走 fs_list，未放行。
  // 保留：输入、发送、停止、暂存队列、粘贴附件、运行态条 —— 这些是 allowlist 内的能力。
  const mobile = variant === 'mobile'
  // 正在看子智能体时：输入走 agent_send（后台任务 inbox），不再发主会话。
  // 只有同步子智能体（没有 task_id、协议上没有独立收件箱）会明确提示「无独立通道」，
  // 绝不静默改道主会话 —— 那正是用户看到「发了没反应」的原因。
  const focused = useAppStore((s) => s.focusedAgent)
  const sendToAgent = useAppStore((s) => s.sendToAgent)
  const agentSendError = useAppStore((s) => s.agentSendError)
  const clearAgentSendError = useAppStore((s) => s.clearAgentSendError)
  const focusAgent = useAppStore((s) => s.focusAgent)
  const ask = useAppStore((s) => s.ask)
  const interrupt = useAppStore((s) => s.interrupt)
  const interruptTask = useAppStore((s) => s.interruptTask)
  // 主 run 运行中（agent_start→agent_end 全程：流式/工具/压缩/审批/重试）。
  // 与 AgentRunningBar 同源（mainRunActive）：停止按钮与运行指示共用同一事实源。
  // 排除 aborted：点击停止后 interrupt() 乐观置位 aborted，按钮立即回「发送」态
  //（不等 agent_end 往返）；agent_end(abort) 到达后幂等覆盖。
  const runActive = useAppStore((s) => (s.activeSessionId ? mainRunActive(s.views[s.activeSessionId]) && !s.views[s.activeSessionId]?.aborted : false))
  // 压缩态：按**当前作用域**取 —— 子会话压缩它自己的上下文，不能拿主会话的 compressing
  // 卡住子会话输入，也不能反过来让子会话的压缩显示在主会话。
  const scopedComp = useScopedCompression()
  const compressing = scopedComp.active
  // 当前上下文占用：**看谁报谁** —— 聚焦子智能体时用那个 run 自己的轮与窗口
  //（用户 2026-10 报障：子会话里显示的窗口/占比是主智能体的）
  const ctxTokens = useAppStore(ctxTokensOf)
  const ctxBreakdown = useAppStore((s) => s.ctxBreakdown) // 上下文构成分区（ctx 环 hover 面板）
  const fetchCtxBreakdown = useAppStore((s) => s.fetchCtxBreakdown)
  const usage = useAppStore((s) => s.usage) // 会话累计用量（缓存命中率两个口径都取它 + turns）
  const turns = useAppStore((s) => s.turns) // 每轮指标（llm_end 一条）：当前上下文命中率取末条
  const activeView = useAppStore((s) => (s.activeSessionId ? s.views[s.activeSessionId] : undefined))
  // 子会话当前这一轮：焦点 runId 在 agent_resume 后会过期，按 taskId 解析最新卡。
  // 停止/运行态/队列/标签都以它为准，不读主会话的 runActive。
  const focusedRun = useMemo(() => {
    if (!focused || !activeView) return undefined
    return agentRunStateFromView(
      [...activeView.blocks, ...(activeView.agentDetached ?? [])].filter((b) => b.kind === 'agent') as ViewAgentBlock[],
      activeView.runNodes as ViewRunNode[],
      focused,
    )
  }, [focused, activeView])
  const focusedRunning = Boolean(focused && focusedRun?.running)
  const focusedIsAgent = Boolean(focusedRun?.isAgent)
  // 后台工具任务（tooltask-*）不是子智能体：没有 agent_send 收件箱。把 taskId 置空，
  // 走「无独立通道」提示，而不是让输入框看起来能发给一个工具任务。
  const focusedTaskId = focusedRun?.isAgent ? (focusedRun.taskId || focused?.taskId) : undefined
  // 提示条里显示子智能体的**名字**（不是 task id）：用户认的是名字
  const focusedLabel = focusedRun?.label || focused?.taskId || ''
  const effort = useAppStore((s) => s.effort)
  // 服务档位（OpenAI service_tier）：可选值来自端点自报的 capabilities.service_tier ——
  // 没声明就不显示入口（bridge 那边也不会发，见 provider/service_tier.go 的门控）。
  const serviceTier = useAppStore((s) => s.serviceTier)
  const switchServiceTier = useAppStore((s) => s.switchServiceTier)
  const modelServiceTiers = useAppStore((s) => s.modelServiceTiers)
  const switchEffort = useAppStore((s) => s.switchEffort)
  // Effort 菜单项：'none' 的说明文案走 i18n（其余为英文品牌名，无需翻译）
  const effortItems = EFFORTS.map((e) =>
    e.key === 'none' ? { ...e, desc: t('composer.effort.none') } : e,
  )
  const mode = useAppStore((s) => s.mode)
  const switchMode = useAppStore((s) => s.switchMode)
  const model = useAppStore((s) => s.model)
  // 服务档位菜单项：第一项「默认」= 不发字段（显式可回退），其余来自端点声明。
  // 只在**当前模型**声明了可选值时出现（没声明 = bridge 也不会发，见 provider/service_tier.go）。
  const activeProvKey = useAppStore((s) => s.settings.provider.active as string)
  const tierValues = modelServiceTiers[activeProvKey]?.[model] ?? []
  const tierItems = tierValues.length > 0
    ? [
        { key: '', label: t('composer.tier.default'), desc: t('composer.tier.defaultDesc') },
        ...tierValues.map((v) => ({ key: v, label: v, desc: t('composer.tier.valueDesc') })),
      ]
    : []
  const switchModel = useAppStore((s) => s.switchModel)
  // 外部智能体（External Agents）：选择器选中的外部 agent 会把下一条任务交给它执行。
  const externalAgents = useAppStore((s) => s.externalAgents)
  const externalAgentPick = useAppStore((s) => s.externalAgentPick)
  const startExternalAgentTask = useAppStore((s) => s.startExternalAgentTask)
  const extPickActive = externalAgentPick !== BUILTIN_AGENT_ID
  const extPickedAgent = extPickActive ? externalAgents.find((a) => a.id === externalAgentPick) : undefined
  const extPickName = extPickActive ? (extPickedAgent ? agentDisplayName(extPickedAgent) : externalAgentPick) : 'HAI'
  const mainPendingQueue = useAppStore((s) => s.pendingQueue) // 暂存队列（未推送 / 已推送待确认；逐条可编辑）
  const mainPendingQueueError = useAppStore((s) => s.pendingQueueError) // 推送失败提示（ask_batch ok:false 回滚，问题十）
  // 主智能体的非工具 hook：UserPromptSubmit 检查输入 / SessionStart 启动自动化。
  // 两者都发生在 AgentStart 之前，LivePanel 还没挂载 —— 输入框是唯一稳定的可见位置。
  const activeHook = useAppStore((s) => s.views[s.activeSessionId ?? '']?.activeHook)
  const hookBusy = activeHook?.event === 'UserPromptSubmit' || activeHook?.event === 'SessionStart'
  const checkNow = useNow(Boolean(hookBusy), 100)
  const updateMainPending = useAppStore((s) => s.updatePending)
  const removeMainPending = useAppStore((s) => s.removePending)
  // 【立即发送】= 不打断正在跑的工具，把暂存队列立刻推到服务端 inbox。
  // 与「默认排队」走同一个 flushPending：区别只是**什么时候**推，不是推什么。
  const flushMainPending = useAppStore((s) => s.flushPending)
  // 子会话自己的队列（agent_send 逐条 inbox），与主会话 ask_batch 队列完全分开。
  const agentQueues = useAppStore((s) => s.agentQueues)
  const agentQueueErrors = useAppStore((s) => s.agentQueueErrors)
  const updateAgentPending = useAppStore((s) => s.updateAgentPending)
  const removeAgentPending = useAppStore((s) => s.removeAgentPending)
  const flushAgentPending = useAppStore((s) => s.flushAgentPending)
  const activeSid = useAppStore((s) => s.activeSessionId)
  const agentQueue = focusedTaskId && activeSid ? (agentQueues[agentQueueKey(activeSid, focusedTaskId)] ?? []) : []
  const pendingQueue = focused ? agentQueue : mainPendingQueue
  const pendingQueueError = focused
    ? (focusedTaskId && activeSid ? (agentQueueErrors[agentQueueKey(activeSid, focusedTaskId)] || agentSendError) : agentSendError)
    : mainPendingQueueError
  const updatePending = focusedTaskId
    ? (id: number, next: string) => updateAgentPending(focusedTaskId, id, next)
    : updateMainPending
  const removePending = focusedTaskId
    ? (id: number) => removeAgentPending(focusedTaskId, id)
    : removeMainPending
  const flushPending = focusedTaskId
    ? (_sid?: string) => flushAgentPending(focusedTaskId)
    : flushMainPending
  const queueFull = pendingQueue.length >= QUEUE_CAP
  // 队列里还有没推送的消息 → 显示【立即发送】（已推送的等待下一轮消费，催也没用）
  const hasUnpushed = pendingQueue.some((q) => !q.pushed)
  const [editingId, setEditingId] = useState<number | null>(null) // 正在编辑的暂存队列项 id
  const [editText, setEditText] = useState('')
  // 暂存队列编辑：队列项正文里带着 <quote>/<comment> 块（发送时拼的），编辑时只让用户改
  // 自己打的正文，保存时再把原引用块拼回去 —— 否则 editText 里全是标签、一保存引用就没了。
  const editQuotesRef = useRef<MessageQuote[]>([])
  const startPendingEdit = (q: QueuedInput) => {
    const parsed = parseMessageQuotes(queuedText(q))
    editQuotesRef.current = parsed.quotes
    setEditingId(q.id)
    setEditText(parsed.rest)
  }
  const commitPendingEdit = (id: number) => {
    updatePending(id, composeUserMessage(editQuotesRef.current, editText))
    editQuotesRef.current = []
    setEditingId(null)
  }
  const cancelPendingEdit = () => {
    editQuotesRef.current = []
    setEditingId(null)
  }
  const skills = useAppStore((s) => s.skills)
  // 灯箱：图片附件的放大视图（设计 .cy-lb）。null = 关。
  const [zoom, setZoom] = useState<number | null>(null)
  useEffect(() => {
    if (zoom == null) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setZoom(null)
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [zoom])
  const fetchSkills = useAppStore((s) => s.fetchSkills)
  // MCP 服务器清单：`/` 菜单第三组的数据源（与 SettingsModal 的 MCP tab 同一份 store
  // 状态，mcp_list）。首开跟着技能一起拉；拉不到（未装配/未配置）就是空组，不显示。
  const mcpServers = useAppStore((s) => s.mcpServers)
  // 声明了 scope=global 工具的插件：`/` 菜单里一行一个（同 MCP 服务器的心智）。
  const pluginSurfaces = useAppStore((s) => s.pluginSurfaces)
  const fetchMCPServers = useAppStore((s) => s.fetchMCPServers)
  // 权限/行为模式（三种）：会话中可随时切换，下一轮生效。
  // hitl=用户确认（带风险的工具执行前需确认）；auto=自动执行（不弹确认，工具层
  // 静态拦截/沙箱仍生效）；full-access=完全访问（无需任何确认，所有工具直接执行）。
  const modes = [
    { key: 'hitl', label: t('composer.mode.hitl'), desc: t('composer.mode.hitl.desc') },
    { key: 'auto', label: t('composer.mode.auto'), desc: t('composer.mode.auto.desc') },
    { key: 'full-access', label: t('composer.mode.full-access'), desc: t('composer.mode.full-access.desc') },
  ]
  const activeSessionId = useAppStore((s) => s.activeSessionId)
  const workspace = useAppStore((s) => s.workspace) ?? ''
  // 草稿属于 session，而不是 Composer 组件。Composer 在切换会话时不会卸载，因此用
  // session key 保存各自的文本和附件；尚未创建会话时则按 workspace 隔离。
  // 子会话再分一层：主会话的草稿不能出现在子智能体输入框里，反之亦然（用户 2026-11
  // 报障的「组件不一致」之一）。
  const focusKey = focused ? `agent:${focused.taskId || focused.runId}` : ''
  // 公式只有一份（store 的 widgetDraftKey）：原生组件的动作要在**组件侧**找到「这份草稿」，
  // 两处各写一遍就会漂成「点了组件，条不出现」。
  const draftKey = `${widgetDraftKey(workspace, activeSessionId)}${focusKey ? `\0${focusKey}` : ''}`
  // 输入历史作用域：主会话按会话隔离；正在看子智能体时按 taskId/runId 再分一份
  //（发给子智能体的消息不该出现在主会话的 ↑ 里，反之亦然）。
  const historyScope = inputHistoryScope(workspace, activeSessionId, focused?.taskId || focused?.runId)
  const [draftTexts, setDraftTexts] = useState<Record<string, string>>({})
  const text = draftTexts[draftKey] ?? ''
  // 桌宠实时语音的识别文本回显（用户 2026-12 决策 A：只回显，**不写草稿、不参与发送**——
  // 发送仍走语音会话）。语音唯一入口是桌宠，所以主窗口只读 voice.global 这一条实时状态；
  // 说话中显示 partial（呼吸点），停顿后落到 final；回答开始（speaking/ready）即隐去。
  const voiceRt = useVoiceStore((s) => s.sessions[VOICE_GLOBAL_SESSION_ID]?.realtime)
  const setText = (next: string | ((prev: string) => string)) => {
    setDraftTexts((drafts) => {
      const current = drafts[draftKey] ?? ''
      const value = typeof next === 'function' ? next(current) : next
      if (value === current && Object.prototype.hasOwnProperty.call(drafts, draftKey)) return drafts
      return { ...drafts, [draftKey]: value }
    })
  }
  const [menu, setMenu] = useState(false)
  const [providerFilter, setProviderFilter] = useState('all')
  const [cmdMenu, setCmdMenu] = useState(false)
  // @ 引用面板：atOpen=展开；atStart=输入框中 @ 的位置（替换 token 起点）；atFilter=@ 后已输入的前缀过滤
  const [atOpen, setAtOpen] = useState(false)
  const [atStart, setAtStart] = useState(0)
  const [atFilter, setAtFilter] = useState('')
  // 图片附件（模型支持图片输入时允许上传；随消息一起发送，块结构对齐 ask_batch image 块）
  const [draftAttachments, setDraftAttachments] = useState<Record<string, QueuedContent[]>>({})
  const attachments = draftAttachments[draftKey] ?? NO_ATTACHMENTS
  // 插件引用的来源 chips（与上面几份草稿同构：按 draftKey 分域，切会话各自恢复）。
  const [draftQuotes, setDraftQuotes] = useState<Record<string, DraftQuote[]>>({})
  const quotes = draftQuotes[draftKey] ?? NO_QUOTES
  // 停止态 = 主 run 运行中（且草稿为空——防误触：有草稿时按钮是「发送」，点按不中断）
  // 或压缩中：压缩时同样允许终止（用户此前只要求压缩期间禁止【输入】，并未禁止
  // 【终止】——不提供停止会把 5 分钟超时的压缩卡死）。
  // 回车永远走 submit()（入暂存队列，不中断）；Abort 只经「草稿为空时的停止按钮」。
  // 停止态按**当前作用域**：看子会话时只停子智能体（interrupt_task），
  // 草稿为空才显示停止；同步子智能体没有 task_id → 不提供停止，绝不停主会话。
  // 草稿 = 正文 / 图片 / 文档引用 / 引用 的判据在 docRefs 声明之后（见下方 hasDraft/stopping）。
  const stopCurrent = () => {
    if (focused) {
      if (focusedTaskId) interruptTask(focusedTaskId)
      return
    }
    interrupt()
  }
  const setAttachments = (next: QueuedContent[] | ((prev: QueuedContent[]) => QueuedContent[])) => {
    setDraftAttachments((drafts) => {
      const current = drafts[draftKey] ?? []
      const value = typeof next === 'function' ? next(current) : next
      if (value === current) return drafts
      return { ...drafts, [draftKey]: value }
    })
  }
  const [attachmentNotice, setAttachmentNotice] = useState('')
  // 引用评论编辑器：正在编辑哪枚引用 + 未保存的评论草稿。null = 关闭。
  const [quoteEditor, setQuoteEditor] = useState<{ key: string; comment: string } | null>(null)
  const quoteEditorRef = useRef<HTMLDivElement>(null)
  const quoteCommentRef = useRef<HTMLTextAreaElement>(null)
  // 外部智能体提交失败的就地提示（未就绪/无会话/桥拒绝）—— 不清空输入，也不改道 HAI。
  const [agentNotice, setAgentNotice] = useState('')
  const [attachmentBusy, setAttachmentBusy] = useState(false) // 图片压缩中（大图降采样耗时）
  // 文档引用（本地文件路径 → @引用，不复制内容）：与图片 attachments 并列。
  // 不复用 QueuedContent（它直接对齐服务端 core.Content，加新 type 会动协议层）。
  const [docRefs, setDocRefs] = useState<DocRef[]>([])
  // 草稿 = 正文 / 图片 / 文档引用 / 引用（引用只显示 chip、正文框可以是空的 —— 只按
  // text 判会把「只有引用 chip」的草稿当成空草稿，发送钮变停止钮、点一下把正在跑的一轮停掉）。
  const hasDraft = text.trim().length > 0 || attachments.length > 0 || docRefs.length > 0 || quotes.length > 0
  const stopping = focused
    ? (focusedRunning && !hasDraft) || (compressing && Boolean(focusedTaskId))
    : (runActive && !hasDraft) || compressing
  const [expanding, setExpanding] = useState(false)
  const [confirmCompact, setConfirmCompact] = useState(false)
  const fileInputRef = useRef<HTMLInputElement>(null)
  const dragDepthRef = useRef(0) // 拖拽进入/离开计数（子元素穿梭不闪烁）
  const [dragActive, setDragActive] = useState(false)
  // 拖拽内容类型（提示文案按内容区分：图片 → 内联张数；文档 → @引用；混合 → 两者都可能）
  const [dragKind, setDragKind] = useState<'image' | 'doc' | 'mix'>('doc')
  const textareaRef = useRef<HTMLTextAreaElement>(null)
  // ↑/↓ 历史浏览状态（null = 没在浏览）。用 ref 而不是 state：它只影响键盘判定与
  // 当前文本，不直接渲染任何东西，避免每次 ↑ 都多一次无意义的渲染。
  // shown = 回填后的实际状态签名。effect 只在「当前状态 ≠ 选中项」时退出历史模式 ——
  // 比一次性的 applying 标志可靠：StrictMode 下 effect 跑两遍也不会误清导航。
  const histNavRef = useRef<{ nav: HistoryNavigation; draft: HistoryDraft; shown: HistoryShown } | null>(null)
  // 图片原图缓存：key = 图片指纹（见 lib/inputHistory 的 imageKey），只活在本进程。
  const histImagesRef = useRef<Map<string, QueuedContent[]>>(new Map())
  const histImageCharsRef = useRef(0)
  const refPanelRef = useRef<HTMLDivElement>(null)
  const chipRef = useRef<HTMLDivElement>(null)
  const cmdRef = useRef<HTMLDivElement>(null)
  const hlRef = useRef<HTMLDivElement>(null)
  const popupBodyRef = useRef<HTMLDivElement>(null) // 模型下拉滚动容器
  const filterRef = useRef<HTMLDivElement>(null) // Provider 筛选横向滚动条（展开时定位选中 Provider）
  const ctxUsed = ctxTokens ?? 0 // 无事件（旧会话/新会话）→ 0
  // ctx 占用口径：true = 压缩后的字符估算（尚无新一轮真实 usage）→ 读数前缀 ≈，
  // 与 hover 面板底部的口径说明同源（bridge CtxAnchor / checkpoint ctx_tokens_estimated）。
  const ctxEstimated = useAppStore(ctxEstimatedOf)
  const settings = useAppStore((s) => s.settings)
  const contextWindow = useAppStore(ctxWindowOf)
  // 当前模型上下文窗口：优先 harness 上报，本地表兜底（Provider 面板可标 1M；问题六）
  const window = modelWindowOf(settings, model, contextWindow)
  const pct = Math.round((ctxUsed / window) * 100)
  // 缓存命中率两个口径（ctx 面板同时展示，用户 2026-09-18 明确「两个都要」）：
  //  · 当前上下文 = 最近一轮主 agent 调用的 cacheRead/input（turns 末条，跳过子 agent 轮）
  //    —— 面板其余内容（容量/构成）描述的都是「当前上下文」，这个数才与之同源：
  //       成熟会话通常 95~99%（缓存命中的就是系统提示词+工具+历史这一整段前缀）。
  //  · 会话累计   = 会话累计 cacheRead/input（= 状态栏「缓存」同一个数）
  //    —— 含全部历史轮次，会被「早期冷启动轮 / 缓存过期轮 / 子 agent 冷前缀 / 曾用不支持
  //       缓存的模型」拉低，因此可能远低于当前上下文的命中率（用户反馈的「不对」即此）。
  // 两个口径都走唯一实现（lib/cache）：无数据 undefined、异常计数夹到 100（不输出 >100%）
  const sessionCachePct = cacheHit(usage.cacheRead, usage.input).pct
  // 本轮写入缓存量（最近一轮主 agent 调用 cache_write；与命中率同一条 turn 数据源）——
  // 诊断「缓存没命中」时它与命中率配对看：命中 0 + 写入=整段上下文 ⇒ 前缀被重写。
  const ctxCacheWrite = (() => {
    for (let i = turns.length - 1; i >= 0; i--) {
      const tn = turns[i]
      if (activeView && isSubAgentRun(activeView, tn.runId ?? '')) continue
      return tn.cacheWrite
    }
    return undefined
  })()
  // 子 agent 轮不属于「当前上下文」（lib/cache 里是唯一实现，状态栏悬停用同一个）
  const ctxCachePct = currentContextHit(turns, (runId) => Boolean(activeView && isSubAgentRun(activeView, runId ?? '')))
  // ctx 环 hover：上下文构成面板。140ms 延迟——快速划过（如去点发送）不弹面板；
  // 面板是 ctx 的同级兄弟节点（不是 .ctx 的子节点），所以点面板不会误触「点击压缩」。
  const [ctxPanelOpen, setCtxPanelOpen] = useState(false)
  // 「能力」弹层：设计里点它是打开一份「本轮可用」的清单（技能/MCP/记忆/钩子/子智能体），
  // 不是把 `/` 塞进输入框再让补全菜单顶上来 —— 那是两个不同的东西
  const [capsOpen, setCapsOpen] = useState(false)
  // 按钮上的数 = 弹层里那个「N 项」：同源（capsCountOf），否则同一个按钮会报两个数
  const capsN = useAppStore(capsCountOf)
  const ctxHoverTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  // 移开后的宽限：设计口径是「慢半拍收」，不是「一离开就断」（2026-10 用户口径 0.5s）。
  // 用两个定时器而不是一个：进场 140ms（快速划过不弹）、退场 500ms（手抖/移到面板上不闪）。
  const ctxCloseTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  useEffect(
    () => () => {
      if (ctxHoverTimer.current) clearTimeout(ctxHoverTimer.current)
      if (ctxCloseTimer.current) clearTimeout(ctxCloseTimer.current)
    },
    [],
  )
  const openCtxPanel = () => {
    if (ctxCloseTimer.current) clearTimeout(ctxCloseTimer.current) // 半秒内回到环上 = 继续显示
    if (ctxHoverTimer.current) clearTimeout(ctxHoverTimer.current)
    ctxHoverTimer.current = setTimeout(() => {
      setCtxPanelOpen(true)
      fetchCtxBreakdown() // 每次悬停刷新（一次毫秒级往返）：占比不展示陈旧值
    }, 140)
  }
  const closeCtxPanel = () => {
    if (ctxHoverTimer.current) clearTimeout(ctxHoverTimer.current)
    if (ctxCloseTimer.current) clearTimeout(ctxCloseTimer.current)
    ctxCloseTimer.current = setTimeout(() => setCtxPanelOpen(false), 500)
  }
  // 面板数据只认当前会话（切会话后迟到的响应已在 store 丢弃，此处再兜一层）
  const ctxPanelData = ctxBreakdown && ctxBreakdown.sessionId === activeSessionId ? ctxBreakdown : undefined
  // 模型下拉数据源：全部 Provider × 模型（分组渲染，组头 = Provider 名）。
  // 多 Provider 生效（设置里配置的都在此列出）；选中其他 Provider 的模型会连带切 Provider。
  // 显示名对齐 SettingsModal PROVIDER_DISPLAY（19 家内置 + 自定义回退原始 key）。
  const PROVIDER_LABELS: Record<string, string> = {
    deepseek: t('composer.providerDisplay.deepseek'), openai: t('composer.providerDisplay.openai'), opencode: t('composer.providerDisplay.opencode'), kimi: t('composer.providerDisplay.kimi'), zhipu: t('composer.providerDisplay.zhipu'),
    anthropic: 'Anthropic', groq: 'Groq', xai: 'xAI (Grok)', mistral: 'Mistral', minimax: 'MiniMax',
    'minimax-token-plan': 'MiniMax Token Plan',
    google: 'Google',
    qwen: t('composer.providerDisplay.qwen'), xiaomi: t('composer.providerDisplay.xiaomi'), together: t('composer.providerDisplay.together'), fireworks: t('composer.providerDisplay.fireworks'),
    cerebras: 'Cerebras', baseten: 'Baseten', nvidia: 'NVIDIA NIM', huggingface: 'Hugging Face', openrouter: 'OpenRouter',
    opendesign: 'OpenDesign',
  }
  const activeProv = settings.provider.active
  // 模型下拉数据源：全部 Provider × 模型（分组渲染，组头 = Provider 名）。
  // 对缺 models（含纯字符串/畸形条目）的 Provider 容错：跳过或当空模型处理，
  // 避免 Object.entries(undefined) 抛错拖垮整个 Composer（模式/模型/Effort 一起失效）。
  const providers = (Object.entries(settings.provider) as [string, { base_url?: string; models?: Record<string, number> } | string][])
    .filter(([key]) => key !== 'active')
    .map(([key, cfg]) => ({
      key,
      label: PROVIDER_LABELS[key] ?? key,
      models: Object.entries((cfg && typeof cfg === 'object' && cfg.models) || {}).map(([name, w]) => ({
        name,
        cap: fmtTokens(w),
        image: inputTypesForProvider(settings, key, name).includes('image'),
      })),
    }))
  const activeProvLabel = PROVIDER_LABELS[activeProv] ?? activeProv
  // 模型搜索：真实用户手里十几家渠道、上百个模型，靠滚动找不到东西。
  // 命中渠道名也算命中（"deepseek" 时整个渠道都留着），与设计 #m-prompt 的筛选框同义。
  const [modelQ, setModelQ] = useState('')
  const modelTerm = modelQ.trim().toLowerCase()
  const visibleProviders = (providerFilter === 'all' ? providers : providers.filter((provider) => provider.key === providerFilter))
    .map((prov) => {
      if (!modelTerm) return prov
      const provHit = prov.key.toLowerCase().includes(modelTerm) || prov.label.toLowerCase().includes(modelTerm)
      return { ...prov, models: provHit ? prov.models : prov.models.filter((m) => m.name.toLowerCase().includes(modelTerm)) }
    })
    .filter((prov) => prov.models.length > 0)
  // 当前模型是否支持图片输入（Provider 设置里该模型 input_types 含 image）→ 控制上传按钮显隐
  const canImage = modelSupportsImage(settings, model)
  // 拖拽/粘贴落图的统一前置条件（模型支持 + 未满 + 队列未满 + 非压缩中 + 未在压图中）
  const canAcceptImageDrop = canImage && attachments.length < MAX_IMAGE_ATTACHMENTS && !queueFull && !compressing && !attachmentBusy
  // 拖拽落地总闸门（2026-09-17 扩展文档引用）：图片可收 或 文档引用未满，都算可落地
  //（模型不支持图片时仍可拖入文档——文档走 @引用，与模型输入类型无关）。
  const canAcceptDrop = canAcceptImageDrop || (!queueFull && !compressing && docRefs.length < MAX_DOC_REFS)

  // —— 语音输入（话筒）：录音 → STT 转写 → 文本插入输入框 ——
  // 配置齐全（enabled + base_url + model + key）才显示话筒；录音用 MediaRecorder，
  // 转写经主进程转发 OpenAI 兼容端点（Electron net.fetch，无 CORS、key 不进网页层）。
  // 本机 mlx_audio 服务无密钥：key 只在**非本机** provider 时才是必需项
  // （判据 sttIsLocalService 与主进程 electron/stt.ts 的 planSttTranscription 同口径）。
  const sttCfg = settings.stt
  const sttLocal = sttIsLocalService(sttCfg)
  const sttEnabled = Boolean(sttCfg?.enabled && sttCfg?.base_url?.trim() && sttCfg?.model?.trim() && (sttLocal || sttCfg?.api_key?.trim()))
  const [recording, setRecording] = useState(false)
  const [sttBusy, setSttBusy] = useState(false)
  const [sttError, setSttError] = useState('')
  const mediaRecorderRef = useRef<MediaRecorder | null>(null)
  const mediaChunksRef = useRef<Blob[]>([])
  const mediaMimeRef = useRef('audio/webm')
  // 增量转写（用户 2026-12：打开话筒就边说话边出字，不发送；**不要分两层**——
  // 识别文本直接画在输入框里，盒子复用运行中那套呼吸动效）：
  // 录音期间另采一路 PCM（16k 单声道），每 ~700ms 把**当前累计的音频**送 STT 一次，
  // 增量文本接管输入框显示（= 录音前草稿 + 增量）；停止时立刻把已识别到的文本提交进
  // 草稿（不等整段转写，否则「关闭话筒」要等好几秒），整段转写回来后在不被用户改动的
  // 前提下把这段替换成终稿。
  const [micLive, setMicLive] = useState('')
  const micLiveRef = useRef('')
  const micBaseRef = useRef('')
  type PcmCapture = {
    ctx: AudioContext
    src: MediaStreamAudioSourceNode
    proc: ScriptProcessorNode
    gain: GainNode
    chunks: Int16Array[]
    total: number
    timer?: ReturnType<typeof setInterval>
    inFlight: boolean
    lastAt: number
    lastText: string
    /** 这一轮的节流间隔（本地 350ms / 云端 700ms，录完不变） */
    intervalMs: number
    /** 真流式会话（本机 mlx_audio /v1/realtime）：非空 = 增量回显走模型级增量解码，
     *  不再发快照重转；失败（onFail）置回 null，原快照节流立刻接手。 */
    rt: MicRealtimeSession | null
  }
  const pcmRef = useRef<PcmCapture | null>(null)
  // 输入框只有一个面：话筒增量（录音中）优先，其次是桌宠实时语音的识别文本，都没有就是草稿。
  const preview = composerPreviewOf({
    micBase: micBaseRef.current, micLive, recording,
    petEcho: voiceEchoOf(voiceRt, Boolean(focused)),
  })
  const displayText = preview.show ? preview.text : text
  // 增量文本越写越长会超出输入框高度（.input 的 max-height 180px）：每来一段就滚到底，
  // 让最新的一句始终看得见（滚动事件由 onScroll 同步背景高亮层，两处不会错位）。
  useEffect(() => {
    if (!preview.show) return
    const el = textareaRef.current
    if (!el) return
    el.scrollTop = el.scrollHeight
  }, [preview.show, preview.text])

  const stopPcmCapture = () => {
    const p = pcmRef.current
    if (!p) return
    pcmRef.current = null // 先摘引用：在途的增量结果回来时会发现自己是过期的一发
    if (p.rt) {
      const rt = p.rt
      p.rt = null
      try { rt.close() } catch { /* ignore */ }
    }
    if (p.timer !== undefined) clearInterval(p.timer)
    try { p.proc.onaudioprocess = null } catch { /* ignore */ }
    try { p.src.disconnect() } catch { /* ignore */ }
    try { p.proc.disconnect() } catch { /* ignore */ }
    try { p.gain.disconnect() } catch { /* ignore */ }
    void p.ctx.close().catch(() => undefined)
  }

  const sendMicPartial = async () => {
    const p = pcmRef.current
    // 真流式会话在线时不发快照重转：两套 partial 会互相打架，且真流式是 append-only
    //（确认过的字不会再变）；会话失败后 p.rt 被清空，原节拍立刻接手。
    if (!p || p.rt || p.inFlight) return
    const now = Date.now()
    if (!shouldSendMicPartial({ totalSamples: p.total, lastAt: p.lastAt, inFlight: p.inFlight, now, intervalMs: p.intervalMs })) return
    p.inFlight = true
    p.lastAt = now
    try {
      const wav = pcm16ToWav(int16Bytes(concatInt16(p.chunks, p.total)), MIC_SAMPLE_RATE)
      const r = await getTransport().sttTranscribe(await wav.arrayBuffer(), 'audio/wav')
      // 这一发已被停止/重开取代：结果作废（否则停止后回显会再冒出来）
      if (pcmRef.current !== p) return
      if (!r.ok) return
      const text = (r.text ?? '').trim()
      if (!text || text === p.lastText) return
      p.lastText = text
      // 已经显示出去的前缀不再被重转结果改写（否则每次刷新都在「跳字」，看着卡）
      const stable = stabilizeTranscript(micLiveRef.current, text)
      micLiveRef.current = stable
      setMicLive(stable)
    } catch {
      /* 增量失败静默：整段转写仍在停止时进行，绝不打断录音 */
    } finally {
      p.inFlight = false
    }
  }

  // 卸载时收尾（热麦克风 + 定时器都不能留在后台）
  useEffect(() => () => stopPcmCapture(), [])

  const toggleRecording = async () => {
    if (recording) {
      // 停止录音 → 转写
      try { mediaRecorderRef.current?.stop() } catch { /* ignore */ }
      return
    }
    setSttError('')
    micLiveRef.current = ''
    setMicLive('')
    micBaseRef.current = text
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true })
      // 优先选浏览器/Electron 支持的编码；webm 为 Chromium 系（Electron）通用
      const mime = ['audio/webm;codecs=opus', 'audio/webm', 'audio/ogg;codecs=opus', 'audio/mp4'].find((m) => MediaRecorder.isTypeSupported(m)) ?? ''
      mediaMimeRef.current = mime || 'audio/webm'
      const mr = new MediaRecorder(stream, mime ? { mimeType: mime } : undefined)
      mediaChunksRef.current = []
      mr.ondataavailable = (e) => { if (e.data.size > 0) mediaChunksRef.current.push(e.data) }
      mr.onstop = () => {
        // 停止后释放麦克风
        for (const t of stream.getTracks()) t.stop()
        stopPcmCapture()
        const base = micBaseRef.current
        const live = micLiveRef.current.trim()
        // 先落已识别到的文本（用户感知的「关闭话筒」= 这一下，不再等整段转写）
        if (live) setText(() => appendDraftText(base, live))
        setRecording(false)
        micLiveRef.current = ''
        setMicLive('')
        const blob = new Blob(mediaChunksRef.current, { type: mediaMimeRef.current })
        if (blob.size === 0) return
        void transcribeBlob(blob, base, live)
      }
      mr.start()
      mediaRecorderRef.current = mr
      // 同一路麦克风再采一份 PCM：只为增量回显（MediaRecorder 的 webm 仍在停止时才拿到）
      const ctx = new AudioContext()
      void ctx.resume().catch(() => undefined)
      const src = ctx.createMediaStreamSource(stream)
      const proc = ctx.createScriptProcessor(2048, 1, 1)
      const gain = ctx.createGain()
      gain.gain.value = 0
      const ratio = ctx.sampleRate / MIC_SAMPLE_RATE
      const capture: PcmCapture = {
        ctx, src, proc, gain, chunks: [], total: 0, inFlight: false, lastAt: 0, lastText: '',
        intervalMs: sttLocal ? MIC_PARTIAL_INTERVAL_LOCAL_MS : MIC_PARTIAL_INTERVAL_CLOUD_MS,
        rt: null,
      }
      pcmRef.current = capture
      // 真流式增量显示（本机 mlx_audio 配了 realtime_model 才启用）：每采集到一帧就
      // 直接喂 /v1/realtime，模型增量解码、delta 是 append-only 的（不会反复改写已显示的字）。
      // 建连失败/非流式模型在 onFail 里把 rt 置空 → 回落原来的快照重转节拍。
      const rtUrl = micRealtimeUrl(sttCfg, sttLocal)
      if (rtUrl) {
        try {
          const rt = new MicRealtimeSession(rtUrl, {
            onText: (text) => {
              if (pcmRef.current !== capture) return
              const next = stabilizeTranscript(micLiveRef.current, text)
              micLiveRef.current = next
              capture.lastText = next
              setMicLive(next)
            },
            onFail: () => {
              if (pcmRef.current !== capture) return
              capture.rt = null
              capture.lastAt = 0 // 让快照重转立刻发第一发，不等下一整拍
            },
          })
          capture.rt = rt
        } catch {
          /* 建连失败静默：回落快照重转节拍 */
        }
      }
      proc.onaudioprocess = (ev: AudioProcessingEvent) => {
        const out = downmixToInt16(ev.inputBuffer.getChannelData(0), ratio)
        capture.chunks.push(out)
        capture.total += out.length
        if (capture.rt) capture.rt.sendPcm(int16Bytes(out))
      }
      src.connect(proc)
      proc.connect(gain)
      gain.connect(ctx.destination)
      capture.timer = setInterval(() => { void sendMicPartial() }, MIC_PARTIAL_TICK_MS)
      setRecording(true)
    } catch (e) {
      setSttError(t('composer.mic.denied'))
      console.warn('mic getUserMedia failed:', e)
    }
  }

  // 整段转写（停止话筒后）：`base` = 录音前的草稿，`liveAtStop` = 停止那一刻已经提交进草稿的
  // 增量文本。增量有字时这里只是**把那段替换成终稿**（用户已经改过/发出去就不动它）；
  // 没有增量（说得太短）时仍按老语义把文本追加进草稿。
  const transcribeBlob = async (blob: Blob, base: string, liveAtStop: string) => {
    setSttBusy(true)
    setSttError('')
    try {
      const buf = await blob.arrayBuffer()
      const r = await getTransport().sttTranscribe(buf, blob.type || 'audio/webm')
      if (!r.ok) {
        // 已经有增量文本在输入框里 → 不把它抹掉、也不摆红字（那一份就是可用结果）
        if (!liveAtStop) setSttError(r.error ?? t('composer.mic.failed'))
        return
      }
      const finalText = (r.text ?? '').trim()
      if (!finalText) {
        if (!liveAtStop) setSttError(t('composer.mic.empty'))
        return
      }
      const committed = liveAtStop ? appendDraftText(base, liveAtStop) : base
      setText((prev) => (prev === committed ? appendDraftText(base, finalText) : prev))
      requestAnimationFrame(() => {
        textareaRef.current?.focus()
        const el = textareaRef.current
        if (el) el.setSelectionRange(el.value.length, el.value.length)
      })
    } catch (e) {
      if (!liveAtStop) setSttError(e instanceof Error ? e.message : String(e))
    } finally {
      setSttBusy(false)
    }
  }

  // 原生组件的动作 → **待发送条**（协议 §7）。与上面那个 iframe 回复是两条路：
  //   · iframe 回复（`__haireply`）= 一句话，直接进草稿；
  //   · 原生组件动作 = 正文 + 一份结构化 payload，读者还要再看一眼、可能改正文，
  //     所以停在条上，按「发送」才成为一条普通 user 消息（**绝不自动发送**）。
  //
  // 条按 draftKey 取：动作属于那一份草稿，切会话不跟着漂（与附件/引用 chips 同一条约定）。
  const stagedWidgetActions = useAppStore((s) => s.stagedWidgetActions)
  /* 一份草稿上可以同时停着几个组件的动作（B-3：按 uiId 分槽）。条上只显示**最新的一条**
     （读者最后点的那个），其余的留在 store 里等自己那一格被发送/丢弃 —— 谁也不顶掉谁。 */
  const stagedActions = stagedWidgetActions[draftKey] ?? []
  const stagedAction = stagedActions.length ? stagedActions[stagedActions.length - 1] : undefined
  const editStagedAction = useAppStore((s) => s.editStagedAction)
  const discardStagedAction = useAppStore((s) => s.discardStagedAction)
  const clearStagedWidgetAction = useAppStore((s) => s.clearStagedWidgetAction)

  // 沙箱 UI 回复 → 草稿（协议：vendor/visual-skills/visual-ui/references/reply-protocol.md）。
  // 约定：**追加到现有草稿末尾**（不覆盖用户已经打了一半的字），然后聚焦并移动光标到末尾。
  // 消费后立刻 clearWidgetReply()：store 里的是**一次性信号**，不清就会在下次挂载时
  // 重复注入同一句话（Composer 切会话不卸载，但重新挂载会重放）。
  const widgetReply = useAppStore((s) => s.widgetReply)
  const clearWidgetReply = useAppStore((s) => s.clearWidgetReply)
  useEffect(() => {
    if (!widgetReply) return
    const text = widgetReply.text
    clearWidgetReply()
    if (!text) return
    // 草稿已含同一句（用户手动贴过/连点）：不再重复追加
    setText((prev) => (prev.includes(text) ? prev : prev + (prev && !/\s$/.test(prev) ? ' ' : '') + text))
    requestAnimationFrame(() => {
      const el = textareaRef.current
      if (!el) return
      el.focus()
      el.setSelectionRange(el.value.length, el.value.length)
    })
    // draftKey 必须进依赖：setText 内部写的是**渲染时捕获的** draftKey，
    // 不重跑就会把回复写进切换前的那个会话草稿（跨会话串扰）。这里读的是
    // widgetReply，而它一被消费就被清空，所以加 draftKey 不会造成重复注入。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [widgetReply, clearWidgetReply, draftKey])

  // 图像卡片「用这张图继续改」→ 草稿（P2 图生图，2026-12-16）：图片进附件区 +
  // 预填一句「用这张图继续改：」让人补完指令再发（绝不自动发送）。
  // 与 widgetReply 同一形态：一次性信号，消费后立刻 clear；写的是**当前** draftKey。
  const composerInject = useAppStore((s) => s.composerInject)
  const clearComposerInject = useAppStore((s) => s.clearComposerInject)
  useEffect(() => {
    if (!composerInject) return
    const { images, text: injectText } = composerInject
    clearComposerInject()
    if (images.length) {
      setDraftAttachments((drafts) => {
        const cur = drafts[draftKey] ?? NO_ATTACHMENTS
        const next = [...cur]
        for (const img of images) {
          if (next.some((x) => x.type === 'image' && x.content === img.content)) continue
          if (next.length >= MAX_IMAGE_ATTACHMENTS) break
          next.push(img)
        }
        if (next.length === cur.length) return drafts
        return { ...drafts, [draftKey]: next }
      })
    }
    if (injectText) {
      setText((prev) => (prev.includes(injectText) ? prev : prev + (prev && !/\s$/.test(prev) ? ' ' : '') + injectText))
    }
    requestAnimationFrame(() => {
      const el = textareaRef.current
      if (!el) return
      el.focus()
      el.setSelectionRange(el.value.length, el.value.length)
    })
    // draftKey 必须进依赖（同 widgetReply：setText / setDraftAttachments 写的是渲染时捕获的键）。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [composerInject, clearComposerInject, draftKey])

  // 插件面板的引用 → 当前草稿（09-agent-bridge §6.2，D7：**只插草稿，绝不自动发送**）。
  //
  // 到达路径：插件 `host.command('composer.quote', {text, source})` → loader 校验
  // （8 KiB / 非空 / 有无活动会话）→ `emitUI('composer_quote', …)` → 这里。
  // 订阅只建一次：回调经 ref 转一手，才能每次渲染都拿到**当前**的 draftKey/setText
  //（直接在 effect 里捕获会写进挂载那一刻的草稿，切会话后串台）。
  const quoteRef = useRef<(data: unknown) => void>(() => {})
  quoteRef.current = (data: unknown) => {
    const d = (data && typeof data === 'object' ? data : {}) as { text?: unknown; comment?: unknown; source?: { id?: string; title?: string } }
    const body = typeof d.text === 'string' ? d.text.trim() : ''
    if (!body) return
    const src = d.source
    const title = (src && typeof src.title === 'string' && src.title ? src.title : t('composer.quote.source'))
      .replace(/\s+/g, ' ').trim().slice(0, 200) || t('composer.quote.source')
    const comment = typeof d.comment === 'string' ? d.comment.trim() : ''
    const key = draftQuoteKey(src && typeof src.id === 'string' ? src.id : '', body)
    // 去重（与 receiveWidgetReply 同一条思路）：同一来源的同一段文本已经有 chip ⇒ 这次投递是
    // 重复动作（连点 / 面板重挂载），什么都不做。
    // 只挂来源 chip、**不把原文塞进输入框**（用户 2027-01 决策：标签清楚，正文发送时由
    // lib/userQuote 拼回消息）；焦点回输入框 —— 下一步是写自己的话，或点 chip 补评论。
    setDraftQuotes((all) => {
      const cur = all[draftKey] ?? NO_QUOTES
      // 同一段文本只挂一枚 chip（不管来源 id 是否相同）：引用正文在 chip 里，两枚同文 chip
      // = 同一段话被发两遍。已有那枚的评论原样保留。
      if (cur.some((q) => q.key === key || q.text === body)) return all
      return { ...all, [draftKey]: [...cur, { key, title, text: body, ...(comment ? { comment } : {}) }] }
    })
    requestAnimationFrame(() => {
      const el = textareaRef.current
      if (!el) return
      el.focus()
      el.setSelectionRange(el.value.length, el.value.length)
    })
  }
  useEffect(() => subscribeUI('composer_quote', (data) => quoteRef.current(data)), [])

  // 引用评论：点 chip 打开编辑器（看原文 + 写评论 + 保存）；保存进草稿里的引用对象，
  // 发送时随引用一起进消息正文（<comment> 块），回显由 UserBlock 解析还原。
  const openQuoteEditor = (q: DraftQuote) => {
    if (quoteEditor?.key === q.key) {
      quoteCommentRef.current?.focus()
      return
    }
    setQuoteEditor({ key: q.key, comment: q.comment ?? '' })
  }
  const saveQuoteComment = () => {
    if (!quoteEditor) return
    const key = quoteEditor.key
    const comment = quoteEditor.comment.trim()
    setDraftQuotes((all) => ({
      ...all,
      [draftKey]: (all[draftKey] ?? NO_QUOTES).map((q) => {
        if (q.key !== key) return q
        if (!comment) {
          const next: DraftQuote = { key: q.key, title: q.title, text: q.text }
          return next
        }
        return { ...q, comment }
      }),
    }))
    setQuoteEditor(null)
    focusComposerIfClosed()
  }
  const quoteSaveRef = useRef<() => void>(() => {})
  quoteSaveRef.current = saveQuoteComment
  // 编辑器是否开着（保存/关闭后下一帧要不要把焦点还给主输入框）。
  // 点另一枚 chip 时会先「保存上一条」再「打开下一条」—— 那一下不能把焦点从新编辑器的
  // 评论框抢回主输入框：只有这一刻没人开着编辑器才回焦。
  const quoteEditorOpenRef = useRef(false)
  quoteEditorOpenRef.current = quoteEditor != null
  const focusComposerIfClosed = () => {
    requestAnimationFrame(() => {
      if (quoteEditorOpenRef.current) return
      textareaRef.current?.focus()
    })
  }
  const removeDraftQuote = (key: string) => {
    setDraftQuotes((all) => ({ ...all, [draftKey]: (all[draftKey] ?? NO_QUOTES).filter((x) => x.key !== key) }))
    setQuoteEditor((cur) => (cur?.key === key ? null : cur))
  }
  const clearDraftQuotes = () => {
    setDraftQuotes((all) => {
      if (!all[draftKey]?.length) return all
      return { ...all, [draftKey]: [] }
    })
    setQuoteEditor(null)
  }
  // 打开编辑器时把焦点放到评论框末尾。
  useEffect(() => {
    if (!quoteEditor) return
    const el = quoteCommentRef.current
    if (!el) return
    el.focus()
    el.setSelectionRange(el.value.length, el.value.length)
    // 只在切换编辑对象/首次打开时抢焦点；每次输入都重设光标会打断编辑。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [quoteEditor?.key])
  // 点编辑器外部 = 保存并关闭：评论是用户打的字，不能因为顺手点了输入框就丢；
  // Esc /「取消」才是明确放弃。点**正在编辑的这枚**引用 chip 不算外部（chip 自己保持编辑态，
  // 评论草稿不重设）；点另一枚 chip 先保存这一条，再由它的 onClick 切过去。
  useEffect(() => {
    if (!quoteEditor) return
    const onDown = (e: MouseEvent) => {
      const target = e.target
      if (!(target instanceof Node)) return
      if (quoteEditorRef.current?.contains(target)) return
      const chip = target instanceof Element ? target.closest('[data-quote-chip]') : null
      if (chip && chip.getAttribute('data-quote-key') === quoteEditor.key) return
      quoteSaveRef.current()
    }
    document.addEventListener('mousedown', onDown, true)
    return () => document.removeEventListener('mousedown', onDown, true)
    // 只在切换编辑对象时重装监听（评论输入触发的 quoteEditor 变化不该反复重装；
    // 保存动作经 quoteSaveRef 取最新闭包）。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [quoteEditor?.key])
  // 引用被移除（× / 发送清空 / 切草稿）后编辑器不再有对象 → 关掉，避免挂着已删引用的编辑器。
  useEffect(() => {
    if (quoteEditor && !quotes.some((q) => q.key === quoteEditor.key)) setQuoteEditor(null)
  }, [quoteEditor, quotes])

  useEffect(() => {
    // 会话切换时关闭只对原草稿有意义的临时面板；草稿正文和附件由 draftKey 自动恢复。
    setCmdMenu(false)
    setAtOpen(false)
    setAttachmentNotice('')
    setQuoteEditor(null)
  }, [draftKey])  // 历史作用域切换（切会话 / 从主会话点进子智能体）→ 立刻退出历史浏览：
  // 否则继续按 ↑ 会把主会话的历史条目插进子智能体的输入框（作用域串台）。
  useEffect(() => {
    histNavRef.current = null
  }, [historyScope])

  // 无活跃会话时发出的第一条消息先记在 workspace 作用域（那时还没有 session id）——
  // 会话建好后并进该会话，否则「新工作区的第一条消息」在 ↑ 里永远不出现。
  useEffect(() => {
    if (!activeSessionId) return
    adoptInputHistory(inputHistoryScope(workspace), inputHistoryScope(workspace, activeSessionId))
    // 并进会话后把「无会话工作区」那份也清掉（本地 adopt 已删；文件/远端同步删，防两份）
    void getTransport().inputHistoryForget(inputHistoryScope(workspace)).catch(() => { /* 旧主进程/文件不可用 */ })
  }, [activeSessionId, workspace])

  // 本地文件对齐（Electron：~/.go-code/input-history.json；mock：独立 localStorage 键）。
  // localStorage 只是**同步镜像**：启动/切会话时用文件结果补齐；文件落后时把合并结果推回去。
  // 这样「清站点数据 / 换安装 / dev 与打包版 origin 不同」也不会丢历史。
  useEffect(() => {
    let cancelled = false
    const tr = getTransport()
    void tr.inputHistoryGet(historyScope)
      .then((r) => {
        if (cancelled || !r.ok) return
        const remote = r.items ?? []
        const local = readInputHistory(historyScope)
        const merged = mergeInputHistories(remote, local)
        const mergedJson = JSON.stringify(merged)
        if (JSON.stringify(local) !== mergedJson) replaceInputHistory(historyScope, merged)
        if (JSON.stringify(remote) !== mergedJson) {
          void tr.inputHistorySet(historyScope, merged).catch(() => { /* 落盘失败仍可用本地镜像 */ })
        }
      })
      .catch(() => { /* 旧版主进程/桥未运行时保持 localStorage 镜像 */ })
    return () => { cancelled = true }
  }, [historyScope])

  // 历史浏览期间用户改了正文/引用/图片（粘贴、拖入、语音、点选删除）→ 退出历史模式，
  // 否则下一次 ↑ 会把刚加的东西丢掉。判据是「当前状态 ≠ 回填时的状态签名」，
  // 历史回填自身触发的渲染会命中签名，不会被误清。
  useEffect(() => {
    const cur = histNavRef.current
    if (!cur) return
    const refsKey = JSON.stringify(docRefs)
    const imagesKey = imageKey(imageFingerprints(attachments))
    if (text === cur.shown.text && refsKey === cur.shown.refsKey && imagesKey === cur.shown.imagesKey
      && quotesSignature(quotes) === cur.shown.quotesKey) return
    histNavRef.current = null
  }, [text, docRefs, attachments, quotes])

  useEffect(() => {
    if (!menu) return
    const close = (e: MouseEvent) => {
      if (chipRef.current && !chipRef.current.contains(e.target as Node)) setMenu(false)
    }
    document.addEventListener('click', close)
    return () => document.removeEventListener('click', close)
  }, [menu])
  // 进入子会话时模型菜单变只读；不主动收掉的话，回主会话会残留一个已打开的弹层。
  useEffect(() => {
    if (focused) setMenu(false)
  }, [focused])
  // 切到外部智能体时收起 HAI 的模型菜单（模型/Effort 芯片已被只读「由 X 管理」替换）。
  useEffect(() => {
    if (extPickActive) setMenu(false)
  }, [extPickActive])
  // 换智能体时清掉上一次的就地错误提示（避免旧原因挂在新选择上）。
  useEffect(() => {
    setAgentNotice('')
  }, [externalAgentPick])

  // @ 引用面板：点击外部 / Esc 关闭
  useEffect(() => {
    if (!atOpen) return
    const close = (e: MouseEvent) => {
      if (refPanelRef.current && !refPanelRef.current.contains(e.target as Node)) setAtOpen(false)
    }
    const esc = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setAtOpen(false)
    }
    document.addEventListener('mousedown', close)
    document.addEventListener('keydown', esc)
    return () => {
      document.removeEventListener('mousedown', close)
      document.removeEventListener('keydown', esc)
    }
  }, [atOpen])

  // 模型下拉展开时：把当前选中的那一行固定到滚动容器顶部（列表固定高度可滚动，选中项不会丢在视野外）
  useEffect(() => {
    if (!menu) return
    const body = popupBodyRef.current
    if (!body) return
    const cur = body.querySelector<HTMLElement>('.mi.cur')
    if (cur) body.scrollTop = cur.offsetTop // offsetTop 相对 .popup-body（position:relative）→ 选中项固定到顶部
  }, [menu])

  // Provider 筛选条：展开时把「当前活跃 Provider」的 tab 滚动定位到条内可见位置
  //（左右滑动条 + 自动定位；19 家时选中项可能被裁在视野外）
  useEffect(() => {
    if (!menu) return
    const bar = filterRef.current
    if (!bar) return
    const tab = bar.querySelector<HTMLElement>('button.cur')
    if (!tab) return
    const barRect = bar.getBoundingClientRect()
    const tabRect = tab.getBoundingClientRect()
    if (tabRect.left < barRect.left) {
      bar.scrollLeft += tabRect.left - barRect.left - 4 // 左侧被裁 → 向左滚回
    } else if (tabRect.right > barRect.right) {
      bar.scrollLeft += tabRect.right - barRect.right + 4 // 右侧被裁 → 向右滚出
    }
  }, [menu])

  // Provider 筛选条：滚动位置 → wrap 上的 has-left/has-right 类（驱动 ‹ › 箭头显隐与两侧渐隐）
  useEffect(() => {
    if (!menu) return
    const bar = filterRef.current
    const wrap = bar?.parentElement
    if (!bar || !wrap) return
    const sync = () => {
      const max = bar.scrollWidth - bar.clientWidth
      wrap.classList.toggle('has-left', bar.scrollLeft > 2)
      wrap.classList.toggle('has-right', bar.scrollLeft < max - 2)
    }
    sync()
    bar.addEventListener('scroll', sync, { passive: true })
    const ro = new ResizeObserver(sync)
    ro.observe(bar)
    return () => {
      bar.removeEventListener('scroll', sync)
      ro.disconnect()
    }
  }, [menu])

  // Provider 筛选条：鼠标拖拽滑动（按住左右拖；grab/grabbing 光标由 CSS 提供）。
  // 与箭头/滚动共存：pointerdown 记录起点，move 时 scrollLeft 跟随，超过阈值才视为拖拽
  //（避免误吞 tab 的 click）。
  useEffect(() => {
    if (!menu) return
    const bar = filterRef.current
    if (!bar) return
    let down = false
    let startX = 0
    let startLeft = 0
    let moved = false
    const onDown = (e: PointerEvent) => {
      if (e.button !== 0) return
      down = true
      moved = false
      startX = e.clientX
      startLeft = bar.scrollLeft
    }
    const onMove = (e: PointerEvent) => {
      if (!down) return
      const dx = e.clientX - startX
      if (Math.abs(dx) > 3) moved = true
      bar.scrollLeft = startLeft - dx
    }
    const onUp = (e: PointerEvent) => {
      down = false
      // 拖拽过的本次按下不再触发 tab 点击（click 在 pointerup 后派发）
      if (moved) {
        e.preventDefault()
        const cancel = (ev: MouseEvent) => {
          ev.stopPropagation()
          ev.preventDefault()
          document.removeEventListener('click', cancel, true)
        }
        document.addEventListener('click', cancel, true)
      }
    }
    bar.addEventListener('pointerdown', onDown)
    bar.addEventListener('pointermove', onMove)
    bar.addEventListener('pointerup', onUp)
    bar.addEventListener('pointerleave', onUp)
    return () => {
      bar.removeEventListener('pointerdown', onDown)
      bar.removeEventListener('pointermove', onMove)
      bar.removeEventListener('pointerup', onUp)
      bar.removeEventListener('pointerleave', onUp)
    }
  }, [menu])

  useEffect(() => {
    if (!cmdMenu) return
    const close = (e: MouseEvent) => {
      if (cmdRef.current && !cmdRef.current.contains(e.target as Node)) setCmdMenu(false)
    }
    document.addEventListener('click', close)
    return () => document.removeEventListener('click', close)
  }, [cmdMenu])

  // 斜杠命令列表：启用技能（/技能名）+ MCP 服务器引用（/mcp:<server>）+ 内置（/summary…）。
  // 补全只在「正在输命令前缀」时展示：第一行首个词是某命令的严格前缀（未完整、后无内容）。
  // 命令完整（/code-review）或命令后已跟正文（/code-review 帮我…）→ 菜单关闭，不误报「无匹配」。
  // 每行两段：命令名（.k，mono）+ 一句话说明（.m）。技能用注册表里的 description，
  // MCP 用「几个工具 / 连接状态」，内置命令用固定短句 —— `.m` 是设计给的「这一行是做
  // 什么的」，空着等于把承诺撤了。
  //
  // MCP 引用的匹配走 alias（裸服务器名）：用户记的是 github，不是我们插入的 mcp: 前缀
  //（打 /git 也能找到 /mcp:github，插入的仍是完整 token）。判定同源于 lib/slashRef。
  const slashItems = [
    ...skills.filter((s) => s.enabled).map((s) => ({ kind: 'skill' as const, cmd: `/${s.name}`, alias: undefined, desc: s.description || '', full: s.description || '' })),
    ...mcpServers.filter((s) => s.enabled).map((s) => {
      const state = s.state === 'error' ? t('composer.mcpState.error') : s.state === 'connected' ? '' : t('composer.mcpState.idle')
      const tools = s.tool_count > 0 ? t('composer.mcpTools').replace('{n}', String(s.tool_count)) : ''
      return {
        kind: 'mcp' as const,
        cmd: mcpRefToken(s.name),
        alias: s.name,
        desc: [tools, state].filter(Boolean).join(' · '),
        // title：引用这件事到底做了什么（模型面提示不进转录，用户只能从这里知道）
        full: `${mcpRefToken(s.name)} — ${[tools || t('composer.mcpToolsUnknown'), state].filter(Boolean).join(' · ')}`,
      }
    }),
    // 插件工具：一行一个插件（同 MCP 服务器），插的是 `/plugin:<id> ` —— 引用这件事
    // 对模型的意义是「这一轮该用它的工具」，工具名 plugin__<id>__<tool> 由 bridge 在
    // 提示里列出来（模型据此直呼，不改工具表）。
    ...pluginSurfaces.map((p) => ({
      kind: 'plugin' as const,
      cmd: pluginRefToken(p.id),
      alias: p.id,
      desc: t('composer.pluginTools').replace('{n}', String(p.tools.length)),
      full: `${pluginRefToken(p.id)} — ${p.name} · ${p.tools.join(' / ')}`,
    })),
    ...BUILTIN_SLASH.map((c) => ({ kind: 'builtin' as const, cmd: c, alias: undefined, desc: t(`composer.cmdHint.${c.slice(1)}`), full: t(`composer.cmdHint.${c.slice(1)}`) })),
  ]
  // 一行一行的说明：`.m` 是设计给「它管什么」的**一行短语**槽位，不是描述正文。
  // 技能注册表给的是整段 description → 取第一句 + 截断（见 lib/shortReason.ts）；
  // 全文进 title，鼠标停一下就够读。
  const descOf = (cmd: string) => slashItems.find((x) => x.cmd === cmd) ?? { desc: '', full: '' }
  const slashCommands = slashItems.map((i) => i.cmd)
  const firstLine = text.split('\n')[0]
  const firstToken = (firstLine.split(/\s/)[0] ?? '').trim()
  const completing = firstToken.startsWith('/') && slashItems.some((i) => slashTokenMatches(i.cmd, i.alias, firstToken) && i.cmd.toLowerCase() !== firstToken.toLowerCase())
  const filtered = slashItems.filter((i) => slashTokenMatches(i.cmd, i.alias, firstToken))
  // 只有存在匹配项且仍在输入命令前缀时显示补全菜单；未知的 /path
  //（例如 /api-test/xxx）保持普通文本，不显示“未识别 command”。
  const cmdOpen = cmdMenu && completing && filtered.length > 0 && !mobile && !focused
  // 弹层里的搜索框：镜像第一行已输入的 `/x`，改它就是改正文（单一数据源）
  const slashQuery = firstToken.slice(1)
  const [slashActive, setSlashActive] = useState(0)
  // 前缀变了 → 光标回第一行（否则停在上一份列表的第 3 行上，读起来像随机）
  useEffect(() => setSlashActive(0), [firstToken])

  const acceptCommand = (cmd: string) => {
    const prefixLen = firstToken.length
    // MCP 引用必须与后文用空白分开才解析得出来（`/mcp:github帮我查` 里的服务器名会变成
    // 「github帮我查」，查不到 → 静默退化成普通文本）。所以插入时补一个分隔空格，
    // 光标落在空格之后 —— 技能/内置命令保持原样（它们的命令体本来就能直接跟正文）。
    const insert = cmd.startsWith('/mcp:') || cmd.startsWith('/plugin:') ? `${cmd} ` : cmd
    setText((prev) => insert + prev.slice(prefixLen))
    setCmdMenu(false)
    requestAnimationFrame(() => {
      const input = textareaRef.current
      if (input) {
        input.focus()
        const pos = insert.length
        input.setSelectionRange(pos, pos)
      }
    })
  }

  // 数字键直选第 n 行（kbd 列给出的承诺）。只在菜单打开时生效。
  const pickDigit = (e: React.KeyboardEvent) => {
    if (!cmdOpen || e.metaKey || e.ctrlKey || e.altKey) return false
    const n = Number(e.key)
    if (!Number.isInteger(n) || n < 1 || n > Math.min(9, filtered.length)) return false
    e.preventDefault()
    acceptCommand(filtered[n - 1].cmd)
    return true
  }

  const completeCommand = () => {
    if (!cmdOpen || filtered.length === 0) return false
    // 与点击行同一套插入语义（含 MCP 的分隔空格）—— 两条路径各写一份必然漂移。
    acceptCommand((filtered[Math.min(slashActive, filtered.length - 1)] ?? filtered[0]).cmd)
    return true
  }

  // —— @ 引用工具：token → 绝对路径 / 展示路径；提交时展开为 FilePath / Dir 文本块 ——
  // @xxx（相对）以工作区为基准解析；绝对路径（/ 或 X:\）原样；%20 解码为空格
  const resolveRef = (pathTok: string): string => {
    const tok = pathTok.replace(/%20/g, ' ')
    if (tok.startsWith('/') || /^[A-Za-z]:[\\/]/.test(tok)) return tok.replace(/\/$/, '')
    return (workspace ? `${workspace.replace(/\/+$/, '')}/` : '') + tok.replace(/^\.\//, '')
  }
  // 展示路径：工作区内 → ./相对；工作区外 → 绝对。路径含空格时 %20 转义（@token 以空白为界）
  const displayPath = (abs: string): string => {
    let p: string
    if (workspace && abs.startsWith(`${workspace}/`)) {
      const rel = abs.slice(workspace.length).replace(/^\/+/, '')
      p = rel ? `./${rel}` : '.'
    } else {
      p = abs
    }
    return p.replace(/ /g, '%20')
  }

  // 面板选中文件/目录 → 在 atStart 处替换成 @展示路径，并自动在 token 后补一个空格
  //（防止后续继续输入时与前边的 @引用 合并成一个 token：@./src文件名 → @./src 文件名）
  const pickRef = (abs: string, _isDir: boolean) => {
    const target = `@${displayPath(abs)}`
    setText((prev) => {
      // token 结束：@ 之后直到空白
      let end = atStart + 1
      while (end < prev.length && !/\s/.test(prev[end])) end++
      // 已有分隔空白则复用；否则补单一空格
      const sep = end < prev.length && /\s/.test(prev[end]) ? '' : ' '
      return prev.slice(0, atStart) + target + sep + prev.slice(end)
    })
    setAtOpen(false)
    requestAnimationFrame(() => textareaRef.current?.focus())
  }

  // 文件选择 / 剪贴板粘贴 / 拖拽共用同一条校验+压缩+读取链。
  // 体积口径集中在 lib/imageAttach（与 bridge/tools 三层闸门同口径）：超限图在
  // 采集入口即降采样压缩，避免整批 ask_batch 撞 stdin 单行上限而失败。
  const addImageFiles = async (files: File[]) => {
    if (queueFull || files.length === 0) return
    histNavRef.current = null // 用户加/换图片 → 退出历史浏览
    if (!canImage) {
      setAttachmentNotice(t('composer.attach.noImage'))
      return
    }
    const images = files.filter((f) => f.type.startsWith('image/'))
    const skipped = files.length - images.length
    const existingBytes = attachments.reduce((n, a) => n + dataUrlBytes(a.content), 0)
    const currentCount = attachments.length
    setAttachmentBusy(true)
    let res: Awaited<ReturnType<typeof acceptImages>>
    try {
      res = await acceptImages(images, existingBytes, MAX_IMAGE_ATTACHMENTS, currentCount)
    } finally {
      setAttachmentBusy(false)
    }
    if (res.accepted.length) {
      setAttachments((prev) => {
        const room = Math.max(0, MAX_IMAGE_ATTACHMENTS - prev.length)
        return [...prev, ...res.accepted.slice(0, room).map((a) => ({ type: 'image' as const, content: a.dataUrl, mimeType: a.mimeType }))]
      })
    }
    // 提示优先级：数量满 > 压缩过 > 部分被拒（含体积超限）。
    const compressed = res.accepted.filter((a) => a.compressed)
    if (currentCount >= MAX_IMAGE_ATTACHMENTS) {
      setAttachmentNotice(t('composer.attach.max').replace('{n}', String(MAX_IMAGE_ATTACHMENTS)))
    } else if (res.tooLarge > 0) {
      setAttachmentNotice(t('composer.attach.tooLarge').replace('{n}', fmtBytes(MAX_IMAGE_DATA_URL_BYTES)))
    } else if (compressed.length > 0) {
      const total = compressed.reduce((n, a) => n + a.originalBytes, 0)
      setAttachmentNotice(t('composer.attach.compressed').replace('{n}', fmtBytes(total)))
    } else if (skipped > 0 || res.rejected > 0) {
      setAttachmentNotice(t('composer.attach.someFailed'))
    } else {
      setAttachmentNotice('')
    }
  }

  // <input> 的 onChange：图片走内联（data URL），其余类型走 @引用（不复制）。
  const onFiles = (files: FileList | null) => {
    const all = Array.from(files ?? [])
    if (all.length) {
      const images = all.filter((f) => f.type.startsWith('image/'))
      const docs = all.filter((f) => !f.type.startsWith('image/'))
      if (images.length) void addImageFiles(images)
      if (docs.length) void addDocFiles(docs)
    }
    if (fileInputRef.current) fileInputRef.current.value = ''
  }

  // —— 文档附件（本地文件引用，不复制、不上传）——
  // 单一路径入口：所有来源（「添加文件」按钮 / <input> / 拖拽）都先拿到**绝对路径**，
  // 再经 displayPath() 拼成 @token（工作区内 → ./相对；外 → 绝对；空格 → %20）。
  // 这样工作区外的 ~/Desktop、~/Downloads 文件也能被 fileref 展开（闸门 1 已放开）。
  const docTokenOf = (abs: string): string => `@${displayPath(abs)}`
  const basenameOf = (abs: string): string => abs.split(/[\\/]/).filter(Boolean).pop() ?? abs

  // —— 输入历史（↑/↓）的图片/引用回填 ——
  // 图片只存指纹：先查本进程缓存（刚发过的原图），再回查「待发送队列 + 当前会话转录」的
  // user 块（bridge 已持久化完整 contents，含图片）。返回 undefined = 原图确实找不到了。
  const rememberHistoryImages = (contents: QueuedContent[]) => {
    const images = contents.filter((c) => c.type === 'image')
    if (!images.length) return
    const key = imageKey(imageFingerprints(images))
    if (!key || histImagesRef.current.has(key)) return
    histImagesRef.current.set(key, images)
    histImageCharsRef.current += images.reduce((n, c) => n + c.content.length, 0)
    while (histImageCharsRef.current > HISTORY_IMAGE_CACHE_CHARS) {
      const oldest = histImagesRef.current.keys().next()
      if (oldest.done) break
      const evicted = histImagesRef.current.get(oldest.value)
      if (evicted) histImageCharsRef.current -= evicted.reduce((n, c) => n + c.content.length, 0)
      histImagesRef.current.delete(oldest.value)
    }
  }

  const resolveHistoryImages = (images?: HistoryImageFingerprint[]): QueuedContent[] | undefined => {
    if (!images?.length) return undefined
    const key = imageKey(images)
    const cached = histImagesRef.current.get(key)
    if (cached) return cached
    // 不在缓存里（例如重启后）：按指纹回查已持久化的输入。pendingQueue 在前（尚未消费）。
    const state = useAppStore.getState()
    const candidates: QueuedContent[][] = []
    for (let i = state.pendingQueue.length - 1; i >= 0; i--) candidates.push(state.pendingQueue[i].contents)
    for (let i = state.blocks.length - 1; i >= 0; i--) {
      const b = state.blocks[i]
      if (b.kind === 'user' && b.contents?.length) candidates.push(b.contents)
    }
    const found = findHistoryImages(images, candidates)
    if (found) rememberHistoryImages(found)
    return found
  }

  const captureHistoryDraft = (): HistoryDraft => ({
    text,
    refs: [...docRefs],
    attachments: [...attachments],
    quotes: [...quotes],
  })

  const restoreHistoryDraft = (draft: HistoryDraft) => {
    setText(draft.text)
    setDocRefs([...draft.refs])
    setAttachments([...draft.attachments])
    setDraftQuotes((all) => ({ ...all, [draftKey]: [...draft.quotes] }))
    setQuoteEditor(null)
    setAttachmentNotice('')
  }

  const applyHistoryItem = (item: InputHistoryItem): HistoryShown => {
    setText(item.text)
    // 手打的 @token 与 chips 同时存在时不要再拼一行 @引用（否则发送时重复）
    const refs = (item.refs ?? []).filter((r) => !item.text.includes(docTokenOf(r.path)))
    setDocRefs(refs)
    const images = resolveHistoryImages(item.images) ?? []
    setAttachments(images)
    // 引用 + 评论随条目一起回填：引用正文不在 text 里（输入框只显示 chip），不还原就丢了。
    const restoredQuotes: DraftQuote[] = (item.quotes ?? [])
      .filter((q) => q && typeof q.text === 'string' && q.text.trim())
      .map((q) => ({
        key: draftQuoteKey(`hist:${q.title ?? ''}`, q.text),
        title: q.title || t('composer.quote.source'),
        text: q.text,
        ...(typeof q.comment === 'string' && q.comment.trim() ? { comment: q.comment.trim() } : {}),
      }))
    setDraftQuotes((all) => ({ ...all, [draftKey]: restoredQuotes }))
    setQuoteEditor(null)
    // 附件丢失必须明说：否则用户以为原图被一起重新选上了
    setAttachmentNotice(item.images?.length && !images.length ? t('composer.history.attachLost') : '')
    // 记录**实际回填**的状态（refs 可能被过滤、图片可能没找回），effect 据此判断是否用户改动
    return {
      text: item.text,
      refsKey: JSON.stringify(refs),
      imagesKey: imageKey(imageFingerprints(images)),
      quotesKey: quotesSignature(restoredQuotes),
    }
  }

  // 批量加入文档引用：去重（同路径不重复引）、截断到 MAX_DOC_REFS，逐条取 size 展示。
  // 提示优先级（都不静默）：数量超限 > 已加入过（重复）> stat 失败（大小显示 —）。
  const addDocPaths = async (paths: string[]) => {
    histNavRef.current = null // 用户加/换引用 → 退出历史浏览，避免下一次 ↑ 丢掉它
    const clean = paths.filter((p) => typeof p === 'string' && p.trim())
    if (clean.length === 0) return
    const existing = new Set(docRefs.map((d) => d.path))
    const fresh: string[] = []
    let dup = 0
    for (const p of clean) {
      if (existing.has(p)) { dup++; continue }
      existing.add(p)
      fresh.push(p)
    }
    const room = Math.max(0, MAX_DOC_REFS - docRefs.length)
    const take = fresh.slice(0, room)
    if (take.length === 0) {
      setAttachmentNotice(
        docRefs.length >= MAX_DOC_REFS
          ? t('composer.attach.docMax').replace('{n}', String(MAX_DOC_REFS))
          : t('composer.attach.docDupe'),
      )
      return
    }
    const stats = await Promise.all(take.map(async (p) => {
      try {
        const r = await getTransport().fsStat(p)
        return { path: p, name: basenameOf(p), size: r.ok && typeof r.size === 'number' ? r.size : -1 }
      } catch {
        return { path: p, name: basenameOf(p), size: -1 } // stat 不可用不阻断引用（大小显示 —）
      }
    }))
    setDocRefs((prev) => [...prev, ...stats.slice(0, Math.max(0, MAX_DOC_REFS - prev.length))])
    if (fresh.length > take.length || docRefs.length + take.length >= MAX_DOC_REFS) {
      setAttachmentNotice(t('composer.attach.docMax').replace('{n}', String(MAX_DOC_REFS)))
    } else if (dup > 0) {
      setAttachmentNotice(t('composer.attach.docDupe'))
    } else {
      setAttachmentNotice('')
    }
  }

  // File（拖拽 / <input>）→ 绝对路径：Electron 的 webUtils.getPathForFile 只对**磁盘文件**
  // 返回路径（JS 构造的 File 返回空串）。空串必须提示而不是静默丢弃（旧实现只收图片、
  // 非图片静默丢弃，用户无从知道为什么没反应）。
  const addDocFiles = async (files: File[]) => {
    const tr = getTransport()
    const paths: string[] = []
    let noPath = ''
    for (const f of files) {
      let p: string
      try { p = tr.getPathForFile(f) ?? '' } catch { p = '' }
      if (p) paths.push(p)
      else noPath = f.name || 'file'
    }
    if (paths.length) await addDocPaths(paths)
    if (noPath) setAttachmentNotice(t('composer.attach.noPath').replace('{name}', noPath))
  }

  // 「添加文件」按钮：原生多选对话框（fs:pick-file + multiSelections）。
  const pickDocFiles = async () => {
    if (queueFull || compressing) return
    let picked: string[]
    try {
      picked = await getTransport().pickFsFiles({ filters: [{ name: 'Documents', extensions: DOC_EXTENSIONS }] })
    } catch (e) {
      setAttachmentNotice(t('composer.attach.docFailed'))
      console.warn('pickFsFiles failed:', e)
      return
    }
    if (picked.length) await addDocPaths(picked)
  }

  const onPaste = (event: ReactClipboardEvent<HTMLTextAreaElement>) => {
    const imageFiles = Array.from(event.clipboardData.items)
      .filter((item) => item.kind === 'file' && item.type.startsWith('image/'))
      .map((item) => item.getAsFile())
      .filter((file): file is File => Boolean(file))
    if (imageFiles.length === 0) return // 纯文本保持浏览器原生粘贴

    const pastedText = event.clipboardData.getData('text/plain')
    const canAcceptImage = canImage && attachments.length < MAX_IMAGE_ATTACHMENTS && !queueFull && !compressing
    if (!canAcceptImage) {
      if (!canImage) setAttachmentNotice(t('composer.attach.noImage'))
      else if (attachments.length >= MAX_IMAGE_ATTACHMENTS) setAttachmentNotice(t('composer.attach.max').replace('{n}', String(MAX_IMAGE_ATTACHMENTS)))
      // 有文本时不阻止原生粘贴；纯图片无可插入内容，阻止浏览器产生无意义内容。
      if (!pastedText) event.preventDefault()
      return
    }

    event.preventDefault()
    if (pastedText) {
      const input = event.currentTarget
      const start = input.selectionStart ?? text.length
      const end = input.selectionEnd ?? start
      const inserted = insertTextAtSelection(text, pastedText, start, end)
      setText(inserted.value)
      requestAnimationFrame(() => {
        textareaRef.current?.focus()
        textareaRef.current?.setSelectionRange(inserted.caret, inserted.caret)
      })
    }
    void addImageFiles(imageFiles)
  }

  // —— 拖拽上传（P2-6）：窗口内任意位置拖入图片即添加为附件 ——
  // 拖拽态用计数器（dragenter/dragleave 在子元素间穿梭会成对抖动，布尔量会闪）。
  // 只接受含文件的拖拽（拖文本/链接不拦截，保持浏览器默认行为）。
  const onDragEnter = (event: ReactDragEvent<HTMLDivElement>) => {
    if (!hasFileDrag(event.dataTransfer)) return
    event.preventDefault()
    dragDepthRef.current += 1
    setDragKind(dragKindOf(event.dataTransfer))
    setDragActive(true)
  }
  const onDragOver = (event: ReactDragEvent<HTMLDivElement>) => {
    if (!hasFileDrag(event.dataTransfer)) return
    // 必须 preventDefault：否则浏览器把拖入当导航（直接打开本地文件、丢掉当前页面）。
    event.preventDefault()
    event.dataTransfer.dropEffect = canAcceptDrop ? 'copy' : 'none'
  }
  const onDragLeave = (event: ReactDragEvent<HTMLDivElement>) => {
    if (!hasFileDrag(event.dataTransfer)) return
    dragDepthRef.current = Math.max(0, dragDepthRef.current - 1)
    if (dragDepthRef.current === 0) setDragActive(false)
  }
  const onDrop = (event: ReactDragEvent<HTMLDivElement>) => {
    if (!hasFileDrag(event.dataTransfer)) return
    event.preventDefault()
    dragDepthRef.current = 0
    setDragActive(false)
    const all = Array.from(event.dataTransfer.files ?? [])
    if (all.length === 0) return
    const images = all.filter((f) => f.type.startsWith('image/'))
    const docs = all.filter((f) => !f.type.startsWith('image/'))
    // 图片与文档分别校验（两者额度独立）：图片不行不代表文档也不行，反之亦然。
    // 旧实现在这里把非图片**静默丢弃**，用户拖了文件却毫无反馈——现在非图片走 @引用，
    // 只有在真的收不下（额度满/处理中）时才提示。
    if (images.length && !canAcceptImageDrop) {
      setAttachmentNotice(!canImage ? t('composer.attach.noImage') : t('composer.attach.busy'))
    } else if (images.length) {
      void addImageFiles(images)
    }
    if (docs.length) {
      if (queueFull || compressing) setAttachmentNotice(t('composer.attach.busy'))
      else void addDocFiles(docs)
    }
  }

  /* 待发送条的「发送」：把组件动作变成**一条普通 user 消息**（协议 §7）。
     - 正文未被编辑 → 末尾追加 `encodeWidgetAction(...)` 的 json 围栏（模型侧看到原文）；
     - 正文被编辑过 → 不带 payload（正文与 data 不能各说各话）；
     - 草稿里已经打了字 → 接在前面（两段之间空一行），不丢读者正在写的东西。
     走 `ask()` 与输入框发送同一条路径：排队、user_inputs_consumed、回放、计数全部复用，
     **零新事件**。 */
  const sendStagedWidgetAction = () => {
    if (!stagedAction) return
    const body = stagedAction.text.trim()
    if (!body) return
    if (queueFull || compressing) return
    const payload = stagedAction.edited || stagedAction.data === undefined
      ? ''
      : '\n\n' + encodeWidgetAction({
        uiId: stagedAction.uiId,
        // 动作 id 来自那条动作本身（组件恒为 `submit`，块树 = `Button.action`）：
        // 写死 `submit` 会让块树的两个按钮在消息里长成同一个动作，去重/关联全错。
        action: stagedAction.action,
        kind: stagedAction.kind,
        data: stagedAction.data,
      })
    const lead = text.trim()
    ask([lead, body].filter(Boolean).join('\n\n') + payload)
    if (lead) setText('')
    // 清空条（去重记录保留：同一条动作不该再发第二遍）。组件立刻显示「已发送」。
    // 按**行 key** 定位（同树的两个按钮各占一条，不能用树的 uiId 一并清掉）。
    clearStagedWidgetAction(draftKey, stagedAction.key)
  }

  const submit = async () => {
    // 输入框正被语音识别文本接管（话筒录音中 / 桌宠在说话）：那是**显示**，不是用户要发的内容
    // —— 此刻回车发送草稿会把「看得见的字」和「发出去的字」分开，宁可不发。
    if (preview.show) return
    const raw = text
    const trimmed = raw.trim()
    if (!trimmed && attachments.length === 0 && docRefs.length === 0 && quotes.length === 0) return
    if (queueFull || expanding || compressing) return
    const attach = attachments.length ? [...attachments] : undefined
    if (attach && !canImage) return // 模型不支持图片输入：图被禁掉后的兜底（按钮已隐藏）
    // 引用 + 评论快照（发送时快照，发送后草稿里的 chips 会被清掉）。
    const sentQuotes: MessageQuote[] = quotes.map((q) => ({
      title: q.title, text: q.text, ...(q.comment ? { comment: q.comment } : {}),
    }))
    // 文档引用拼成一行 @引用（既有语法，服务端 fileref 会自动展开内容给模型）。
    // 为什么用 @引用 而不是新协议块：fileref 已实现展开 + 截断检测 + 二进制检测 +
    // 敏感路径闸门，复用即零协议改动；且用户能在历史里看到自己引了什么（可读、可编辑）。
    const refsLine = docRefs.map((d) => docTokenOf(d.path)).join(' ')
    const withDocRefs = (message: string) => {
      const body = message.trim()
      if (!refsLine) return body
      return body ? `${body}\n${refsLine}` : refsLine
    }
    // 引用（+评论）拼在消息最前面：文本块是唯一同时满足「模型读得到 + 事件日志持久化 +
    // 刷新后 UserBlock 还能还原成引用卡」的载体（格式契约见 lib/userQuote）。
    const withQuotes = (message: string) => composeUserMessage(sentQuotes, withDocRefs(message))
    // 图文/文档消息必须把展开后的文本块与图片块放在同一条消息中；ask 的 contents 参数
    // 表示完整内容块，不能只传附件，否则文本会被附件块替换掉。
    const withAttachments = (message: string, imageBlocks?: QueuedContent[]) => {
      const body = withQuotes(message)
      if (!imageBlocks?.length) {
        // 无图片：只有「本次真有文档引用」才需要显式传 contents（否则保持 undefined 的既有链路）
        return refsLine && body ? [{ type: 'text' as const, content: body }] : undefined
      }
      return [
        ...(body ? [{ type: 'text' as const, content: body }] : []),
        ...imageBlocks,
      ]
    }
    // 输入历史：记**发送前的完整输入快照** —— 正文（含 /命令）+ 文档 chips + 图片指纹 + 引用/评论。
    // 空输入不记；重复输入由 recordInputHistory 移到最新。发送走主会话还是子智能体都记，
    // 但作用域不同（historyScope 已按 focused.taskId 分域）。
    const rememberInput = () => {
      const imageBlocks = attachments.filter((a) => a.type === 'image')
      rememberHistoryImages(imageBlocks) // 原图进运行期缓存，↑ 时才能原样回填
      const items = recordInputHistory(historyScope, {
        text: raw,
        refs: docRefs.map((d) => ({ path: d.path, name: d.name, size: d.size })),
        images: imageFingerprints(imageBlocks),
        ...(sentQuotes.length ? { quotes: sentQuotes } : {}),
      })
      // 异步落本地文件；失败不回滚本地镜像（历史不是关键路径，下一次写会重试）
      void getTransport().inputHistorySet(historyScope, items).catch(() => { /* keep local */ })
      histNavRef.current = null
    }
    // —— 子会话：这条消息发给**正在看的那个子智能体**（用户 2026-10 要求）——
    //
    // agent_send 的决策锚是后台任务 id（Registry 的键）。同步子智能体（in-loop，
    // 没有后台任务）在协议上没有独立收件箱 —— 这时明确提示「无独立通道」，
    // **绝不静默改道主会话**（那正是「子会话里发了没反应」的根因）。
    if (focused) {
      if (!focusedTaskId) {
        setAttachmentNotice(t('composer.agent.noChannel'))
        return
      }
      // 子智能体通道（agent_send）只收文本：历史也只记**实际发出去的正文**（含 @引用）。
      // 图片不在这个通道上，不能记进历史 —— 否则 ↑ 会回填一张从没发出去的附件。
      const body = withQuotes(raw)
      if (!body) {
        // 纯图片：agent_send 没有内容可发。不能让附件静默消失（旧实现会清空且什么都不发）。
        if (attachments.length) setAttachmentNotice(t('composer.agent.textOnly'))
        return
      }
      sendToAgent(focusedTaskId, body)
      const items = recordInputHistory(historyScope, {
        text: withDocRefs(raw),
        ...(sentQuotes.length ? { quotes: sentQuotes } : {}),
      })
      void getTransport().inputHistorySet(historyScope, items).catch(() => { /* keep local */ })
      histNavRef.current = null
      setText('')
      setCmdMenu(false)
      clearDraftQuotes()
      // 文本已发出；图片不在该通道上，清掉但明确告知，而不是让它无声消失
      setAttachmentNotice(attachments.length ? t('composer.agent.imagesDropped') : '')
      setAttachments([])
      setDocRefs([])
      return
    }
    // —— 外部智能体：这条消息交给所选外部智能体执行（external_agent_task）——
    // 未就绪 / 无会话 / 桥拒绝都**就地说明**：不清空输入、不改道 HAI、不写全局错误。
    if (extPickActive) {
      const agent = extPickedAgent
      if (!agent || !isAgentSelectable(agent)) {
        const reasonKey = agent ? agentUnavailableReasonKey(agent) : 'externalAgents.reason.error'
        setAgentNotice(
          t('externalAgents.error.notReady')
            .replace('{name}', agent ? agentDisplayName(agent) : externalAgentPick)
            .replace('{reason}', t(reasonKey ?? 'externalAgents.reason.error')),
        )
        return
      }
      if (!activeSessionId) {
        setAgentNotice(t('externalAgents.error.noSession'))
        return
      }
      const body = withQuotes(raw)
      if (!body) {
        if (attachments.length) setAttachmentNotice(t('composer.agent.textOnly'))
        return
      }
      setAgentNotice('')
      setExpanding(true)
      try {
        const res = await startExternalAgentTask({
          sessionId: activeSessionId,
          agentId: agent.id,
          prompt: body,
        })
        if (!res.ok) {
          setAgentNotice(res.error || t('externalAgents.error.taskFailed'))
          return
        }
        rememberInput()
        setText('')
        setCmdMenu(false)
        clearDraftQuotes()
        setAttachmentNotice('')
        setAttachments([])
        setDocRefs([])
      } finally {
        setExpanding(false)
      }
      return
    }
    setExpanding(true)
    const lines = raw.split('\n')
    const first = lines[0].trim()
    try {
      if (slashCommands.some((c) => c.toLowerCase() === first.toLowerCase())) {
        // 仅完整匹配已知命令时才按命令发送；未知 /path 一律作为普通文本。
        ask(first)
        const body = lines.slice(1).join('\n').trim()
        if (body || attach || refsLine || sentQuotes.length) {
          const follow = body ? body : (attach || refsLine ? t('composer.attach.pleaseView') : '')
          ask(withQuotes(follow), withAttachments(follow, attach))
        }
      } else {
        // @引用展开已下沉到 AgentHarness 层（Go agents）：此处保留原文（@./path）发送，
        // 历史回显即原文；展开由服务端在拼接 LLM Messages 前完成（refs_loaded 事件反馈）。
        ask(withQuotes(raw), withAttachments(raw, attach))
      }
    } finally {
      rememberInput()
      setExpanding(false)
      setText('')
      setCmdMenu(false)
      setAttachments([])
      setDocRefs([]) // 与图片附件一致：发出即清空（引用已进消息正文，不再重复携带）
      clearDraftQuotes() // 引用 chip 也是发出即清空（发送后还挂着是 2027-01 报障）
      setAttachmentNotice('') // 黄色提示（图片已压缩等）说的是上一份附件，发出后必须消失
    }
  }

  // 正在编辑评论的那条引用（找不到 = 已被移除/清空，由上面的 effect 收掉编辑器）。
  const quoteEditing = quoteEditor ? quotes.find((q) => q.key === quoteEditor.key) : undefined

  // 拖拽提示的正文：能不能放、为什么不能放，判据全在这里，两档皮肤只是画法不同
  const dropText = dragKind === 'image'
    ? (canAcceptImageDrop
      ? t('composer.attach.drop').replace('{n}', String(MAX_IMAGE_ATTACHMENTS - attachments.length))
      : !canImage ? t('composer.attach.noImage') : t('composer.attach.busy'))
    // 文档（或混合）拖拽：@引用与模型输入类型无关，只要队列/压缩态允许就收
    : (queueFull || compressing)
      ? t('composer.attach.busy')
      : docRefs.length >= MAX_DOC_REFS
        ? t('composer.attach.docMax').replace('{n}', String(MAX_DOC_REFS))
        : t('composer.attach.docDrop')

  return (
    <div className="composer-wrap">
      {/* 运行状态 + 待办页签 = 输入框上沿的那一行（左运行 / 右待办，见 TodoPanel）。
          运行条不再单独居中一条：两行叠着会让视线在「谁在跑」和「还要做什么」之间来回跳。 */}
      <TodoPanel />
      {/* 正在看子智能体：这里就是**对它的输入框**（用户 2026-10 要求「打字发送应该发给
          子智能体」）。同时给一条明确的回程 —— 用户此刻的注意力在输入框，把「返回主会话」
          只放在顶部一行的话，切回来要找。 */}
      {focused && (
        <div className="composer-target-hint" role="status">
          <span>
            {focusedTaskId
              ? t('agentTree.composerToSub').replace('{name}', focusedLabel)
              : t('agentTree.composerNoChannel')}
          </span>
          <button className="cth-back" onClick={() => focusAgent(undefined)}>
            {t('agentTree.backToMain')}
          </button>
        </div>
      )}
      {agentSendError && (
        <div className="composer-target-hint err" role="alert" onClick={clearAgentSendError}>
          {t('agentTree.sendFailed').replace('{err}', agentSendError)}
        </div>
      )}
      {/* 原生组件的动作停靠在这里（输入框正上方、运行条之下）。
          只在**主会话草稿**上出现：正在看子智能体时 `draftKey` 带 focusKey，条自然消失
          —— 动作属于主会话那条草稿，不该跟着跑到子智能体输入框下面。 */}
      {stagedAction ? (
        <>
          <WidgetActionStrip
            action={stagedAction}
            disabled={queueFull || compressing}
            onEdit={(next) => editStagedAction(draftKey, stagedAction.key, next)}
            onSend={sendStagedWidgetAction}
            onDiscard={() => discardStagedAction(draftKey, stagedAction.key)}
          />
          {/* 还有别的组件在排队：条上只出现最新一条，这里必须说清楚「剩下的还在」，
              否则读者会以为先点的那条已经被顶掉了（B-3 的原始报障形态）。 */}
          {stagedActions.length > 1 ? (
            <div className="w-strip-hint" role="status" style={{ fontFamily: 'var(--font-ui)', fontSize: 12, color: 'var(--ink-3)', padding: '2px 2px 0' }}>
              另有 {stagedActions.length - 1} 条待发送动作排队中（发送或丢弃当前这条后显示下一条）
            </div>
          ) : null}
        </>
      ) : null}
      <div
        className={`composer${compressing ? ' compressing' : ''}${dragActive ? ' drag-active' : ''}`}
        // 设计 .prompt-box[data-live]：跑起来时盒子自己会呼吸（两道 4.6s 的环，错开 2.3s）
        data-live={preview.live || (focused ? focusedRunning : runActive) ? '' : undefined}
        aria-busy={compressing}
        onDragEnter={onDragEnter}
        onDragOver={onDragOver}
        onDragLeave={onDragLeave}
        onDrop={onDrop}
      >
        {dragActive && (
          /* 设计 .p-drop（ui.components.css:2492）：虚线强调边 + 28px 图标块 + 粗体标题 +
             mono 说明，落在整张输入卡上（inset -1px） */
          <div className="p-drop" role="status" aria-live="polite">
            <span className="pd-ic">{dragKind === 'image' ? <ImageIcon size={15} /> : <PaperclipIcon size={15} />}</span>
            <b>{t(dragKind === 'image' ? 'composer.drop.titleImage' : 'composer.drop.titleDoc')}</b>
            <span className="pd-what">{dropText}</span>
          </div>
        )}
        {compressing && (
          <div className="composer-status" role="status" aria-live="polite">
            <span className="composer-status-spinner" aria-hidden="true" />
            <strong>{t('composer.compressing')}</strong>
            <span className="composer-status-detail">{t('composer.compressing.detail')}</span>
          </div>
        )}
        {pendingQueue.length > 0 && (
          <div className="pending-queue" role="status" aria-label={t('composer.pending')}>
            <div className={`pq-head ${queueFull ? 'full' : ''}`}>
              <span>{t('composer.pending')} {pendingQueue.length}/{QUEUE_CAP}</span>
              <span className="pq-tail">
                <span className="pq-sub">{queueFull ? t('composer.pq.full') : focused ? t('composer.agent.queued') : t('composer.pq.busy')}</span>
                {/* 只在**还没推上去**的时候出现：推完就没什么可催的了（下一轮起点自动带进去）。 */}
                {hasUnpushed && (
                  <button
                    type="button"
                    className="pq-send"
                    title={t('composer.pq.sendNowHint')}
                    onClick={() => flushPending(activeSid ?? undefined)}
                  >
                    {t('composer.pq.sendNow')}
                  </button>
                )}
              </span>
            </div>
            {pendingQueueError && (
              <div className="pq-error" role="alert" style={{ color: 'var(--error, #e5484d)', padding: '2px 8px', fontSize: 12 }}>
                {pendingQueueError}{focused ? '' : t('composer.pq.returned')}
              </div>
            )}
            <div className="pq-list">
              {pendingQueue.map((q, i) => {
                const qRaw = queuedText(q)
                const qPreview = messagePreview(qRaw, { quote: t('composer.quote.label'), comment: t('composer.quote.comment') }) || t('composer.pq.attach')
                return (
                <div className={`pq-item ${editingId === q.id ? 'editing' : ''}`} key={q.id}>
                  <span className="pq-no">{i + 1}</span>
                  {editingId === q.id ? (
                    <>
                      <textarea
                        className="pq-edit-input"
                        rows={2}
                        value={editText}
                        autoFocus
                        onChange={(e) => setEditText(e.target.value)}
                        onKeyDown={(e) => {
                          if (e.key === 'Escape') {
                            // Esc = 放弃这条的改动，队列其他条不受影响
                            e.preventDefault()
                            cancelPendingEdit()
                            return
                          }
                          if (e.key === 'Enter' && !e.shiftKey) {
                            // 输入法组合态（中文等用 Enter 选字/上屏）不得提交编辑
                            if (e.nativeEvent.isComposing || e.keyCode === 229) return
                            e.preventDefault()
                            commitPendingEdit(q.id)
                          }
                        }}
                      />
                      <span className="pq-actions">
                        <button className="pq-btn primary" onClick={() => commitPendingEdit(q.id)}>{t('composer.pq.confirm')}</button>
                        <button className="pq-btn" onClick={cancelPendingEdit}>{t('composer.pq.cancel')}</button>
                      </span>
                    </>
                  ) : (
                    <>
                      {/* 点正文即进入这条的编辑态（比只靠右侧「编辑」按钮小字更好用；
                          推送到服务端的那条不可编辑，与 updatePending 的 pushed 守卫同口径） */}
                      <button
                        type="button"
                        className="pq-text"
                        title={qPreview}
                        disabled={q.pushed}
                        onClick={() => startPendingEdit(q)}
                      >
                        {queuedHasAttach(q) && <span className="pq-attach">📎</span>}
                        {qPreview}
                      </button>
                      <span className="pq-actions">
                        {q.pushed ? (
                          <span className="pq-pushed" title={t('composer.pq.pushedHint')}>{t('composer.pq.pushed')}</span>
                        ) : (
                          <>
                            <button className="pq-btn" onClick={() => startPendingEdit(q)}>{t('composer.pq.edit')}</button>
                            <button className="pq-btn" onClick={() => removePending(q.id)} title={t('composer.pq.remove')}>×</button>
                          </>
                        )}
                      </span>
                    </>
                  )}
                </div>
                )
              })}
            </div>
          </div>
        )}
        <div ref={cmdRef}>
          {cmdOpen && (
            <div
              className="pop"
              data-pop="cmd"
              role="listbox"
              aria-label={t('composer.cmdMenuAria')}
              onClick={(e) => e.stopPropagation()}
            >
              {/* 搜索框镜像正文第一行的 `/x`：在这里改就是改正文（单一数据源） */}
              <div className="pop-search">
                <Sparkles size={12} />
                <input
                  value={slashQuery}
                  onChange={(e) => {
                    const v = e.target.value.replace(/^\//, '')
                    setText((prev) => '/' + v + prev.slice(firstToken.length))
                  }}
                  placeholder={t('composer.cmdSearch')}
                  aria-label={t('composer.cmdSearch')}
                  spellCheck={false}
                  onKeyDown={(e) => {
                    // 搜索框里同样受这套键位管：↑↓ 移、⏎ 插入、数字直选、esc 收起
                    if (pickDigit(e)) return
                    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
                      e.preventDefault()
                      setSlashActive((i) => {
                        const n = filtered.length
                        if (!n) return 0
                        return (i + (e.key === 'ArrowDown' ? 1 : -1) + n) % n
                      })
                      return
                    }
                    if (e.key === 'Enter') {
                      e.preventDefault()
                      completeCommand()
                      return
                    }
                    if (e.key === 'Escape') {
                      e.preventDefault()
                      setCmdMenu(false)
                      textareaRef.current?.focus()
                    }
                  }}
                />
              </div>
              {filtered.length === 0 ? (
                <div className="pop-row"><span className="k">{t('composer.noCmd')}</span></div>
              ) : null}
              {[
                { label: t('composer.cmdGroupSkills'), rows: filtered.filter((x) => x.kind === 'skill') },
                { label: t('composer.cmdGroupMcp'), rows: filtered.filter((x) => x.kind === 'mcp') },
                { label: t('composer.cmdGroupPlugin'), rows: filtered.filter((x) => x.kind === 'plugin') },
                { label: t('composer.cmdGroupBuiltin'), rows: filtered.filter((x) => x.kind === 'builtin') },
              ].filter((g) => g.rows.length > 0).map((g) => (
                <div key={g.label}>
                  <div className="pop-label">{g.label}<b>{g.rows.length}</b></div>
                  {g.rows.map((row) => {
                    const c = row.cmd
                    const i = filtered.indexOf(row)
                    return (
                      <button
                        key={c}
                        type="button"
                        className={`pop-row sk${i === slashActive ? ' is-active' : ''}`}
                        role="option"
                        aria-selected={i === slashActive}
                        onClick={() => acceptCommand(c)}
                        onMouseEnter={() => setSlashActive(i)}
                        title={descOf(c).full ? `${c} — ${descOf(c).full}` : c}
                      >
                        {row.kind === 'mcp' || row.kind === 'plugin' ? <PlugIcon size={12} /> : <Sparkles size={12} />}
                        <span className="k">{c}</span>
                        <span className="m">{shortReason(descOf(c).desc)}</span>
                        {i < 9 ? <kbd aria-hidden="true">{i + 1}</kbd> : null}
                      </button>
                    )
                  })}
                </div>
              ))}
              <div className="pop-foot">{t('composer.cmdFoot')}</div>
            </div>
          )}
        </div>
        {!mobile && atOpen && workspace && (
          <div ref={refPanelRef}>
            <FileRefPanel
              workspace={workspace}
              filter={atFilter}
              onPick={pickRef}
              onClose={() => setAtOpen(false)}
            />
          </div>
        )}
        {attachments.length > 0 && (
          /* 扇形：一张图不是一叠牌（data-n='1' 走设计的大缩略图），多张按
             --i/--mid 叠成一手牌，悬停抽出来，点击开全屏 */
          <div className="cy-imgs" data-n={attachments.length} role="list" aria-label={t('composer.attach.strip')}>
            {attachments.map((a, i) =>
              a.type === 'image' ? (
                <button
                  type="button"
                  className="cy-im"
                  role="listitem"
                  key={i}
                  style={{ ['--i' as string]: i, ['--mid' as string]: (attachments.length - 1) / 2 }}
                  onClick={() => setZoom(i)}
                  aria-label={t('composer.attach.zoom').replace('{i}', String(i + 1)).replace('{n}', String(attachments.length))}
                >
                  <img src={a.content} alt="" />
                </button>
              ) : null,
            )}
          </div>
        )}
        {(docRefs.length > 0 || quotes.length > 0) && (
          <div className="attach-strip" role="list" aria-label={t('composer.attach.strip')}>
            {/* 文档附件：文件名 + 大小 + 移除（不复制，仅记路径 → 发送时进 @引用）。
                size < 0 = stat 不可用，显示 — 而不是假造 0B。 */}
            {docRefs.map((d, i) => (
              <div className="attach-chip doc-chip" role="listitem" key={`doc-${d.path}`} title={`${d.path}\n${t('composer.attach.docHint')}`}>
                <FileIcon size={11} className="att-i" />
                <span className="doc-chip-name">{d.name}</span>
                <span className="doc-chip-size">{d.size >= 0 ? fmtBytes(d.size) : '—'}</span>
                <button
                  className="attach-x"
                  onClick={() => setDocRefs((prev) => prev.filter((_, j) => j !== i))}
                  aria-label={t('composer.attach.docRemove')}
                >×</button>
              </div>
            ))}
            {/* 引用（composer.quote / 对话选中 / 终端）：输入框里**只显示来源 chip**，原文不再
                塞进 textarea（用户 2027-01 决策：标签更清楚，正文发送时由 lib/userQuote 拼回
                消息前缀）。点 chip 主体打开评论编辑器（有评论时 chip 上直接带评论摘要）；
                × 移除这条引用（引用正文不在输入框里，所以移除 = 这条不再随消息发送）。 */}
            {quotes.map((q) => (
              <div
                className={`attach-chip doc-chip quote-chip${q.comment ? ' has-comment' : ''}`}
                role="listitem"
                key={`quote-${q.key}`}
                data-quote-chip={q.title}
                data-quote-key={q.key}
                data-has-comment={q.comment ? '1' : undefined}
                title={`${q.title}${q.comment ? `\n${t('composer.quote.comment')}：${q.comment}` : ''}\n${t('composer.quote.hint')}`}
              >
                <button
                  type="button"
                  className="quote-chip-main"
                  data-quote-edit="1"
                  aria-haspopup="dialog"
                  aria-label={t('composer.quote.editAria').replace('{title}', q.title)}
                  onClick={() => openQuoteEditor(q)}
                >
                  <QuoteIcon size={11} className="att-i quote-ico" />
                  <span className="doc-chip-name">{q.title}</span>
                  {q.comment
                    ? <span className="quote-chip-comment">{q.comment}</span>
                    : <span className="quote-chip-add">{t('composer.quote.commentAdd')}</span>}
                </button>
                <button
                  className="attach-x"
                  onClick={() => removeDraftQuote(q.key)}
                  aria-label={t('composer.quote.remove')}
                  title={t('composer.quote.remove')}
                >×</button>
              </div>
            ))}
          </div>
        )}
        {quoteEditing && quoteEditor && (
          /* 引用评论编辑器：看原文 + 写评论 + 保存。保存后评论随引用一起发（<comment> 块），
             对话里由 UserBlock 还原成引用卡（原文 + 评论）。点外部 = 保存并关闭（评论是用户
             打的字，不能因为点了一下输入框就丢）；Esc /「取消」= 放弃未保存的改动。 */
          <div
            className="quote-editor"
            ref={quoteEditorRef}
            role="dialog"
            aria-label={t('composer.quote.editorTitle')}
            data-quote-editor={quoteEditing.key}
          >
            <div className="quote-editor-head">
              <QuoteIcon size={12} className="quote-editor-ico" />
              <span className="quote-editor-title">{quoteEditing.title || t('composer.quote.source')}</span>
              <span className="quote-editor-sub">{t('composer.quote.editorHint')}</span>
              <button
                type="button"
                className="quote-editor-close"
                aria-label={t('composer.quote.editorClose')}
                title={t('composer.quote.editorClose')}
                onClick={() => { setQuoteEditor(null); requestAnimationFrame(() => textareaRef.current?.focus()) }}
              >×</button>
            </div>
            <div className="quote-editor-text" tabIndex={0}>{quoteEditing.text}</div>
            <textarea
              ref={quoteCommentRef}
              className="quote-editor-comment"
              data-quote-comment-input="1"
              rows={2}
              value={quoteEditor.comment}
              onChange={(e) => setQuoteEditor((cur) => (cur ? { ...cur, comment: e.target.value } : cur))}
              placeholder={t('composer.quote.commentPlaceholder')}
              onKeyDown={(e) => {
                if (e.key === 'Escape') {
                  e.preventDefault()
                  e.stopPropagation()
                  setQuoteEditor(null)
                  requestAnimationFrame(() => textareaRef.current?.focus())
                  return
                }
                if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
                  e.preventDefault()
                  saveQuoteComment()
                }
              }}
            />
            <div className="quote-editor-actions">
              {quoteEditing.comment
                ? (
                  <button
                    type="button"
                    className="quote-editor-btn"
                    data-quote-comment-clear="1"
                    onClick={() => setQuoteEditor((cur) => (cur ? { ...cur, comment: '' } : cur))}
                  >{t('composer.quote.commentClear')}</button>
                )
                : null}
              <span className="quote-editor-spacer" />
              <button
                type="button"
                className="quote-editor-btn"
                data-quote-comment-cancel="1"
                onClick={() => { setQuoteEditor(null); requestAnimationFrame(() => textareaRef.current?.focus()) }}
              >{t('composer.quote.cancel')}</button>
              <button
                type="button"
                className="quote-editor-btn primary"
                data-quote-comment-save="1"
                onClick={saveQuoteComment}
              >{t('composer.quote.save')}</button>
            </div>
          </div>
        )}
        {zoom != null && attachments[zoom] ? (
          <div className="cy-lb" role="dialog" aria-modal="true" aria-label={t('composer.attach.zoomTitle')} onClick={() => setZoom(null)}>
            <figure onClick={(e) => e.stopPropagation()}>
              <button
                className="cy-lb-x"
                style={{ right: 34 }}
                onClick={() => {
                  setAttachments((prev) => prev.filter((_, j) => j !== zoom))
                  setAttachmentNotice('')
                  setZoom(null)
                }}
                aria-label={t('composer.attach.remove')}
                title={t('composer.attach.remove')}
              >×</button>
              <button className="cy-lb-x" onClick={() => setZoom(null)} aria-label={t('narrative.zoomClose')}>✕</button>
              <img src={attachments[zoom].content} alt="" />
              <figcaption>{t('composer.attach.zoomTitle')} · {zoom + 1}/{attachments.length}</figcaption>
            </figure>
          </div>
        ) : null}
        {attachmentNotice && <div className="attach-notice" role="status" aria-live="polite">{attachmentNotice}</div>}
        {agentNotice && <div className="attach-notice" role="alert">{agentNotice}</div>}
        <div className="input-wrap">
          <div className="input-hl" aria-hidden>
            <div className="input-hl-inner" ref={hlRef}>{displayText ? highlightInput(displayText, slashCommands) : ''}</div>
          </div>
          <textarea
            ref={textareaRef}
            name="message"
            className="input"
            rows={1}
            placeholder={
              hookBusy && activeHook
                ? t(activeHook.event === 'SessionStart' ? 'composer.starting' : 'composer.checking')
                    .replace('{d}', fmtDuration(Math.max(0, checkNow - activeHook.startedAt)))
                : compressing ? t('composer.compressing.wait')
                  : queueFull ? t('composer.queueFull').replace('{n}', String(QUEUE_CAP))
                    : focused ? t('composer.placeholderSub')
                      : extPickActive ? t('composer.placeholderExternal').replace('{name}', extPickName)
                        : t(mobile ? 'composer.placeholderMobile' : 'composer.placeholder')
            }
            value={displayText}
            readOnly={queueFull || compressing || preview.show}
            disabled={compressing}
            onPaste={onPaste}
            onChange={(e) => {
              const v = e.target.value
              const pos = e.target.selectionStart ?? v.length
              histNavRef.current = null // 用户开始编辑 → 退出历史浏览（当前文本成为新草稿）
              setText(v)
              if (!mobile && !focused && v.trim().startsWith('/')) {
                if (!cmdMenu) { // 数据源（启用过滤；仅首开拉取）：技能清单 + MCP 服务器清单
                  fetchSkills()
                  fetchMCPServers()
                }
                setCmdMenu(true)
              } else {
                setCmdMenu(false)
              }
              // @ 引用（2026-08-30 正则化，输入与删除对称）：基于光标前文本识别
              // 「正在输入的 @token」——词边界（行首/空白）起始的 @ + 其后无空白。
              // 覆盖：输入 @ 打开（token 空）、token 内继续过滤、空白关闭；
              // 新增：面板关闭后回删 token 中间（@./doc → @./do）也重新唤醒
              //（旧实现只认光标紧贴 @，删除场景无法重开）。
              const m = v.slice(0, pos).match(/(^|[\s])@([^\s]*)$/)
              if (m && !mobile) {
                const atIdx = pos - (m[2]?.length ?? 0) - 1 // @ 恒在 token 前 1 位（(^|[\s]) 前导不影响索引）
                if (!atOpen || atStart !== atIdx) setAtStart(atIdx)
                setAtFilter(m[2] ?? '')
                setAtOpen(true)
              } else {
                setAtOpen(false)
              }
            }}
            onKeyDown={(e) => {
              // Tab：/ 命令菜单 → 选中第一个补全（completeCommand 此前从未接线，
              // 2026-08-30 恢复）；@ 面板 → FileRefPanel 的 document capture 监听处理。
              if (e.key === 'Tab') {
                if (completeCommand()) {
                  e.preventDefault()
                  e.stopPropagation()
                  return
                }
                if (atOpen) {
                  e.preventDefault()
                  e.stopPropagation()
                  return
                }
                return
              }
              // 斜杠菜单打开时：↑↓ 移光标（行的 kbd 序号是承诺，得能按）、
              // Enter 接受补全而不是发送、Esc 收起。
              if (cmdOpen && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
                e.preventDefault()
                setSlashActive((i) => {
                  const n = filtered.length
                  if (!n) return 0
                  return (i + (e.key === 'ArrowDown' ? 1 : -1) + n) % n
                })
                return
              }
              if (pickDigit(e)) return
              if (cmdOpen && e.key === 'Escape') {
                e.preventDefault()
                setCmdMenu(false)
                return
              }
              if (cmdOpen && e.key === 'Enter' && !e.shiftKey) {
                if (e.nativeEvent.isComposing || e.keyCode === 229) return
                e.preventDefault()
                completeCommand()
                return
              }
              // ↑/↓ 历史回溯（用户 2026-11）：菜单/输入法/组合键时不抢键。
              // ↑ 未进入历史时只在光标位于开头生效（多行正文里 ↑ 必须能移光标）；
              // 进入后 ↑↓ 就是选择，Esc 退出并恢复进入前的草稿。
              if (!cmdOpen && !atOpen && !queueFull && !compressing && !expanding && !attachmentBusy) {
                const dir = historyDirection(
                  e.key,
                  e,
                  e.nativeEvent.isComposing || e.keyCode === 229,
                  e.currentTarget.selectionStart ?? 0,
                  e.currentTarget.selectionEnd ?? 0,
                  histNavRef.current != null,
                )
                if (dir === 'older') {
                  const cur = histNavRef.current
                  const history = cur ? cur.nav.items : readInputHistory(historyScope)
                  const next = recallOlder(cur?.nav ?? null, history)
                  if (next) {
                    e.preventDefault()
                    // 已到最旧：只吞掉按键，不重复回填 / 移动光标
                    if (!cur || next.index !== cur.nav.index) {
                      // 第一次进入历史时保存完整草稿（正文 + 引用 + 图片），↓/Esc 原样恢复
                      const draft = cur ? cur.draft : captureHistoryDraft()
                      const shown = applyHistoryItem(historyItem(next))
                      histNavRef.current = { nav: next, draft, shown }
                      requestAnimationFrame(() => {
                        const el = textareaRef.current
                        if (el) el.setSelectionRange(el.value.length, el.value.length)
                      })
                    }
                    return
                  }
                } else if (dir === 'newer' && histNavRef.current) {
                  const cur = histNavRef.current
                  e.preventDefault()
                  const next = recallNewer(cur.nav)
                  if (next) {
                    const shown = applyHistoryItem(historyItem(next))
                    histNavRef.current = { nav: next, draft: cur.draft, shown }
                  } else {
                    // 越过最新：恢复进入历史前的草稿，退出历史模式
                    histNavRef.current = null
                    restoreHistoryDraft(cur.draft)
                  }
                  requestAnimationFrame(() => {
                    const el = textareaRef.current
                    if (el) el.setSelectionRange(el.value.length, el.value.length)
                  })
                  return
                }
              }
              if (e.key === 'Escape' && histNavRef.current) {
                e.preventDefault()
                restoreHistoryDraft(histNavRef.current.draft)
                histNavRef.current = null
                requestAnimationFrame(() => {
                  const el = textareaRef.current
                  if (el) el.setSelectionRange(el.value.length, el.value.length)
                })
                return
              }
              if (e.key === 'Enter' && !e.shiftKey) {
                // 输入法组合态（中文等用 Enter 选字/上屏）不得触发发送；
                // isComposing + keyCode 229 双保险兼容各平台 IME。
                if (e.nativeEvent.isComposing || e.keyCode === 229) return
                e.preventDefault()
                void submit()
              }
            }}
            onScroll={(e) => {
              // 背景 overlay 滚动同步（textarea 透明文字 + 徽章高亮）
              if (hlRef.current) hlRef.current.style.transform = `translateY(${-e.currentTarget.scrollTop}px)`
            }}
          />
        </div>
        {/* 底部工具条：服务档位 / 话筒这类「额外控件」在场时（dense）才允许模式 /
            智能体 / Effort / 能力收成省略号兜底；平常只有模型名收缩（见 index.css）。 */}
        <div className={`row2${tierItems.length > 0 || sttEnabled ? ' dense' : ''}`}>
          {/* 模式恒在最左（P 布局决策）；模型/思考强度/上下文/发送归右组 */}
          {!mobile && (
            <>
              <ChipMenu
                className="mode-chip"
                label={<><span className="compact-chip-icon"><AccessIcon size={14} /></span><span className="chip-full-label"><span style={{ color: 'var(--text-3)' }}>{t('composer.mode')}</span> <span className="mono">{modes.find((m) => m.key === mode)?.label ?? mode}</span></span></>}
                items={modes}
                value={mode}
                disabled={compressing || Boolean(focused)}
                title={focused ? t('composer.subInherited') : undefined}
                onSelect={compressing ? () => undefined : switchMode}
              />
              {/* 智能体选择器：内置 HAI / 外部智能体（紧挨模式 chip，窄档只留图标） */}
              <AgentPickerChip
                disabled={compressing || Boolean(focused)}
                title={focused ? t('composer.subInherited') : undefined}
              />
            </>
          )}
          {!mobile && capsOpen && !extPickActive && (
            <CapsPop
              onClose={() => setCapsOpen(false)}
              onInsert={(cmd) => {
                setCapsOpen(false)
                setText((prev) => (prev.trim() ? cmd + prev : cmd))
                requestAnimationFrame(() => textareaRef.current?.focus())
              }}
            />
          )}
          <div className="row2-right">
            {/* 手机不渲染这一整段（模型/Effort/能力/上下文环）：allowlist 里没有
                switch_model/effort/mode 与 compact，点了只会 403 —— 见函数头的 variant 注释。 */}
            {!mobile && (
              <>
            {/* 选中外部智能体时：模型 / Effort / 服务档位由该外部智能体管理 —— 不展示
                可点的 HAI 芯片，替换为一枚只读的「由 <Agent> 管理」芯片（§6.2）。 */}
            {extPickActive ? (
              <span
                className="model-chip agent-managed-chip"
                role="note"
                aria-label={t('composer.agentManagedBy').replace('{name}', extPickName)}
                title={t('composer.agentManagedByTitle')}
              >
                <span className="compact-chip-icon"><AgentGlyph id={externalAgentPick} name={extPickName} icon={extPickedAgent?.icon} size={14} /></span>
                <span className="chip-full-label agent-pick-full">
                  <AgentGlyph id={externalAgentPick} name={extPickName} icon={extPickedAgent?.icon} size={14} />
                  <span className="agent-pick-name">{t('composer.agentManagedBy').replace('{name}', extPickName)}</span>
                </span>
              </span>
            ) : (
              <>
            <div
              ref={chipRef}
              className={`model-chip${focused ? ' is-disabled' : ''}`}
              role="combobox"
              aria-expanded={menu && !focused}
              aria-haspopup="listbox"
              aria-disabled={compressing || Boolean(focused)}
              /* 子会话沿用主会话的模型/档位：保留同款控件与当前值，但不在这里改主会话 */
              title={focused ? t('composer.subInherited') : `${activeProvLabel} · ${model}`} /* label 过长时省略号截断 → hover 可见全名 */
              onClick={() => { if (!compressing && !focused) setMenu((v) => !v) }}
            >
              <span className="spark"><Sparkles size={14} /></span><span className="model-chip-label">{activeProvLabel} · {model}</span><ChevronDown size={12} />
              {menu && !focused && (
                <div className="popup open pop model-pop" role="listbox" onClick={(e) => e.stopPropagation()}>
                  {/* 筛选框：设计 #m-prompt 的 .pop-search（与 / 命令、@ 引用同一套外壳语言） */}
                  <div className="pop-search">
                    <input
                      type="text"
                      value={modelQ}
                      autoFocus
                      placeholder={t('composer.modelFilter')}
                      aria-label={t('composer.modelFilter')}
                      onChange={(e) => setModelQ(e.target.value)}
                      onKeyDown={(e) => {
                        if (e.key === 'Escape') {
                          e.stopPropagation()
                          setModelQ('')
                          setMenu(false)
                        }
                      }}
                    />
                  </div>
                  <div className="model-provider-filter-wrap" id="provider-filter-wrap">
                    {/* Provider 筛选条：横向滑动（滚轮/拖拽/‹ › 箭头），19 家不溢出；
                        选中 Provider 自动滚动定位（useEffect 按 activeProv 对齐） */}
                    <button
                      className="provider-scroll-cue cue-left"
                      aria-label={t('common.scrollLeft')}
                      onClick={(e) => {
                        e.stopPropagation()
                        const el = filterRef.current
                        if (el) el.scrollBy({ left: -140, behavior: 'smooth' })
                      }}
                    >
                      <ChevronLeft size={12} />
                    </button>
                    <div className="model-provider-filter" ref={filterRef}>
                      <button className={providerFilter === 'all' ? 'on' : ''} onClick={() => setProviderFilter('all')}>{t('common.all')}</button>
                      {providers.map((provider) => (
                        <button
                          key={provider.key}
                          className={`${providerFilter === provider.key ? 'on' : ''} ${activeProv === provider.key ? 'cur' : ''}`}
                          onClick={() => setProviderFilter(providerFilter === provider.key ? 'all' : provider.key)}
                        >
                          {provider.label}
                        </button>
                      ))}
                    </div>
                    <button
                      className="provider-scroll-cue cue-right"
                      aria-label={t('common.scrollRight')}
                      onClick={(e) => {
                        e.stopPropagation()
                        const el = filterRef.current
                        if (el) el.scrollBy({ left: 140, behavior: 'smooth' })
                      }}
                    >
                      <ChevronRight size={12} />
                    </button>
                  </div>
                  <div className="popup-body" ref={popupBodyRef}>
                    {visibleProviders.map((prov) => (
                      <div className="model-provider-group" key={prov.key}>
                        <div className="popup-group-hd">{prov.label}</div>
                        {prov.models.map((m) => {
                          const current = activeProv === prov.key && m.name === model
                          return <div
                            key={m.name}
                            className={`mi model-option ${current ? 'cur' : ''}`}
                            onClick={() => {
                              switchModel(m.name, prov.key)
                              setMenu(false)
                            }}
                          >
                            <span className="model-check">{current ? '✓' : ''}</span>
                            <span className="nm">{m.name}</span>
                            {m.image && <span className="model-vision" title={t('common.imageInput')}><ImageIcon size={12} /> {t('common.image')}</span>}
                            <span className="cap">{m.cap}</span>
                          </div>
                        })}
                      </div>
                    ))}
                  </div>
                  {visibleProviders.length === 0 ? <div className="pop-empty">{t('composer.modelNone')}</div> : null}
                  <div className="hint pop-foot">{t('composer.modelHint')}</div>
                </div>
              )}
            </div>
            <ChipMenu
              className="effort-chip"
              label={<><span className="compact-chip-icon"><EffortIcon size={14} /></span><span className="chip-full-label"><span style={{ color: 'var(--text-3)' }}>Effort</span> <span className="mono">{EFFORTS.find((e) => e.key === effort)?.label ?? effort}</span></span></>}
              items={effortItems}
              value={effort}
              disabled={compressing || Boolean(focused)}
              title={focused ? t('composer.subInherited') : undefined}
              onSelect={compressing ? () => undefined : switchEffort}
            />
            {/* 服务档位：端点声明了可选值才出现。与 Effort 分开 —— 一个管思考强度
                （模型行为），一个管延迟/价格档（端点行为 + 计费倍率）。 */}
            {tierItems.length > 0 && (
              <ChipMenu
                className="effort-chip"
                label={<><span className="compact-chip-icon"><TierIcon size={14} /></span><span className="chip-full-label"><span style={{ color: 'var(--text-3)' }}>{t('composer.tier')}</span> <span className="mono">{serviceTier || t('composer.tier.default')}</span></span></>}
                items={tierItems}
                value={serviceTier}
                disabled={compressing || Boolean(focused)}
                title={focused ? t('composer.subInherited') : t('composer.tier.hint')}
                onSelect={compressing ? () => undefined : switchServiceTier}
              />
            )}
              </>
            )}
            {/* 能力入口（设计 index.html:901）：图标 + 「能力」+ 数量 + chevron，落在
                Effort 之后。数量 = 启用技能 + 内置斜杠命令（这个输入框真能触发的清单），
                点它写入 `/` 打开**同一份**菜单 —— 不另造一份能力表。 */}
            <button
              type="button"
              className="ptool caps-btn"
              onClick={() => setCapsOpen((v) => !v)}
              aria-expanded={capsOpen}
              aria-haspopup="dialog"
              disabled={queueFull || compressing || Boolean(focused) || extPickActive}
              title={focused ? t('composer.subInherited') : extPickActive ? t('composer.agentManagedByTitle') : t('composer.caps.hint').replace('{n}', String(slashItems.length))}
              aria-label={t('composer.caps.aria').replace('{n}', String(slashItems.length))}
            >
              <LayersIcon size={12} />
              <span className="lbl">{t('composer.caps')}</span>
              <b>{slashItems.length}</b>
              <ChevronDown size={11} className="chev" />
            </button>
            {/* hover / 键盘聚焦都能展开构成面板（focus 走同一条路径：键盘用户也能看到占比）。
                后台工具任务不是子智能体，没有自己的上下文环 —— 不借主会话的读数。 */}
            {(!focused || focusedIsAgent) && (
            <div
              className="ctx-wrap"
              onMouseEnter={openCtxPanel}
              onMouseLeave={closeCtxPanel}
              onFocus={openCtxPanel}
              onBlur={closeCtxPanel}
            >
              <div
                className={`ctx ${pct >= 95 ? 'red' : pct >= 90 ? 'amber' : ''}`}
                role="button"
                tabIndex={0}
                aria-label={t('composer.ctxAria').replace('{used}', fmtTokens(ctxUsed)).replace('{total}', fmtTokens(window)).replace('{pct}', String(pct))}
                title={focused ? t('composer.ctxSubTip') : ctxEstimated ? t('composer.ctxTipEstimate') : pct >= 90 ? t('composer.ctxNear') : t('composer.ctxTip')}
                aria-disabled={compressing || Boolean(focused)}
                onClick={() => {
                  if (compressing || focused) return
                  // 点这一下 = 问「要不要压缩上下文」（用户 2026-10 口径；运行时皮肤也一样）。
                  // 构成面板仍归 hover 管（见 openCtxPanel/closeCtxPanel），点击不再兼作展开
                  // —— 一个控件两种意图，用户永远猜不到点下去会发生哪件。
                  setCtxPanelOpen(false)
                  setConfirmCompact(true)
                }}
                onKeyDown={(e) => {
                  if (compressing || focused) return
                  if (e.key !== 'Enter' && e.key !== ' ') return
                  e.preventDefault()
                  // 键盘与鼠标同一语义（与 onClick 一致）
                  setCtxPanelOpen(false)
                  setConfirmCompact(true)
                }}
              >
                <CtxRing pct={pct} />
                <span>{ctxEstimated ? '≈' : ''}{fmtTokens(ctxUsed)}/{fmtTokens(window)}</span>
                <span className="pct">{pct}%</span>
              </div>
              {/* hover 面板：上下文构成分区（Tools/Skills/MCP/系统提示词/消息/其他） */}
              {ctxPanelOpen && !focused && (
                <CtxBreakdownPanel
                  {...(!focused ? {
                    onCompact: () => {
                      setCtxPanelOpen(false)
                      setConfirmCompact(true)
                    },
                  } : {})}
                  used={ctxUsed}
                  window={window}
                  pct={pct}
                  data={ctxPanelData}
                  ctxCachePct={ctxCachePct}
                  sessionCachePct={sessionCachePct}
                  ctxCacheWrite={ctxCacheWrite}
                  sessionCacheWrite={usage.cacheWrite}
                />
              )}
            </div>
            )}
              </>
            )}
            {/* 图片上传 / 添加文件：图片走内联 data URL（当前模型支持 image 才显示按钮）；
                其他类型一律走 @引用（不复制）——引用与模型输入类型无关，所以「添加文件」恒可见。 */}
            {!mobile && canImage && (
              <>
                <input
                  ref={fileInputRef}
                  type="file"
                  accept={DOC_ACCEPT}
                  multiple
                  hidden
                  onChange={(e) => onFiles(e.target.files)}
                />
                <button
                  className={`attach-btn${attachmentBusy ? ' busy' : ''}`}
                  onClick={() => fileInputRef.current?.click()}
                  disabled={queueFull || compressing || attachmentBusy || Boolean(focused)}
                  title={focused ? t('composer.agent.textOnly') : attachmentBusy ? t('composer.attach.compressing') : compressing ? t('composer.compressing.wait') : t('composer.attach.hint')}
                  aria-label={t('composer.attach.hint')}
                >
                  <ImageIcon size={15} />
                </button>
              </>
            )}
            {/* 添加文件（本地文件引用）：原生多选对话框 → @引用进消息，不复制、不上传 */}
            {!mobile && (
              <button
                className="attach-btn doc-btn"
                onClick={() => void pickDocFiles()}
                disabled={queueFull || compressing}
                title={t('composer.attach.docHint')}
                aria-label={t('composer.attach.addFile')}
              >
                <PaperclipIcon size={15} />
              </button>
            )}
            {/* 语音输入（话筒）：设置里配置了语音模型才显示；点一下开始（识别文本边说边显示在
                输入框里，框复用运行中呼吸动效；不发送），再点一下结束 → 文本留作草稿，
                整段转写回来后再润色成终稿 */}
            {!mobile && sttEnabled && (
              <button
                className={`mic-btn ${recording ? 'recording' : ''}`}
                onClick={() => void toggleRecording()}
                disabled={sttBusy || queueFull || compressing}
                title={recording ? t('composer.mic.stop') : sttBusy ? t('composer.mic.transcribing') : t('composer.mic.hint')}
                aria-label={recording ? t('composer.mic.stop') : t('composer.mic.hint')}
                aria-pressed={recording}
              >
                {sttBusy ? <span className="mic-spinner" aria-hidden="true" /> : <MicIcon size={15} />}
              </button>
            )}
            {sttError && <span className="mic-error" role="alert">{sttError}</span>}
            <button
              className={`send-btn${stopping ? ' is-stop' : ''}`}
              onClick={stopping ? stopCurrent : () => void submit()}
              disabled={expanding || (queueFull && !stopping) || (preview.show && !stopping)}
              title={compressing ? t('composer.compressing.abort') : expanding ? t('composer.expanding') : stopping ? t('composer.stop') : t('composer.send')}
              aria-label={compressing ? t('composer.compressing.abort') : expanding ? t('composer.expanding') : stopping ? t('composer.stop') : t('composer.send')}
            >
              {stopping ? <StopIcon /> : <SendIcon />}
            </button>
          </div>
        </div>
      </div>
      {confirmCompact && <CompactConfirm onClose={() => setConfirmCompact(false)} />}
    </div>
  )
}
