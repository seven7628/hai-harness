import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import CollapsibleMarkdown from './CollapsibleMarkdown'
import { AccessIcon, Bot, ImageIcon, LayersIcon, MoreIcon, PaperclipIcon, Plus, SendIcon, TerminalIcon } from '../components/icons'
import { useLang, useT } from '../i18n'
import { useHubStore } from './useHubStore'
import { useHostPanels } from '../host/panels'
import { alertSeverity } from './alerts'
import GroupView from './GroupView'
import HubErrorBanner from './HubErrorBanner'
import AgentSigil from './AgentSigil'
import { AgentMessage, DayDivider, UserMessage } from './ConversationMessage'
import { dayKey, dayLabel } from './conversationDay'
import { liveDraftIds } from './groupStream'
import { formatClockTime } from './conversation'
import { agentSigilLabel } from './avatarLabels'
import { useAgentState } from './useAgentState'
import { isImeComposing, type MentionAgent } from './mentions'
import { useScrollbarWidth } from './useScrollbarWidth'
import { useHeaderMenu } from './useHeaderMenu'
import { useComposerAutoGrow } from './useComposerAutoGrow'
import { canAutoFollow, highlightClass, scrollToSeq, seqDataAttr, seqJumpPlan } from './seqJump'
import type { HubMessage, HubRunEntry } from './types'
import { useClearSentAttachments, useHubAttachments } from './useHubAttachments'
import { withFileRefs } from './attachments'
import AttachmentStrip from './AttachmentStrip'
import HubMedia from './HubMedia'
import HubInlineNeeds from './HubInlineNeeds'
import HubInlineTodos from './HubInlineTodos'
import HubAttachments from './HubAttachments'
import HubActivityChip from './HubActivityChip'
import { useDmActivitySummary } from './useHubActivity'
import { ActivityRing } from '../components/activity/ActivityRing'
import { activityText, activityTooltip } from '../lib/agentActivity'
import { useResolvedTheme } from '../lib/useTheme'
import './hub.css'

// Hub 中栏（P4-UI-1）：可嵌入 App 三栏布局的会话视图（不再自带 rail/inspector）。
//
// 左栏列表在 HubSidebar，右栏详情在 HubInspector；这里只管「当前 DM/群的对话」。
// 工作区 CenterPanel 在 App 里保持挂载（display:none），草稿与本地状态不因进出 Hub 丢失。
export default function HubSurface() {
  const t = useT()
  const lang = useLang()
  const activeId = useHubStore((s) => s.activeId)
  const profile = useHubStore((s) => s.profile)
  const messages = useHubStore((s) => s.messages)
  const loading = useHubStore((s) => s.loading)
  const sending = useHubStore((s) => s.sending)
  const error = useHubStore((s) => s.error)
  const live = useHubStore((s) => s.live)
  const running = useHubStore((s) => s.running)
  const agents = useHubStore((s) => s.agents)
  const select = useHubStore((s) => s.select)
  const send = useHubStore((s) => s.send)
  const refresh = useHubStore((s) => s.refresh)
  const clearError = useHubStore((s) => s.clearError)
  const drafts = useHubStore((s) => s.drafts)
  const groupDrafts = useHubStore((s) => s.groupDrafts)
  const setDraft = useHubStore((s) => s.setDraft)
  const failed = useHubStore((s) => s.failed)
  const retry = useHubStore((s) => s.retry)
  const notice = useHubStore((s) => s.notice)
  const clearNotice = useHubStore((s) => s.clearNotice)
  const jump = useHubStore((s) => s.jump)
  const copyDeepLink = useHubStore((s) => s.copyDeepLink)
  const openEditor = useHubStore((s) => s.openEditor)
  const closeHub = useHubStore((s) => s.closeHub)
  const inspector = useHubStore((s) => s.inspector)
  const setInspector = useHubStore((s) => s.setInspector)
  const { setRightExpanded, rightExpanded } = useHostPanels()
  // 右栏折叠时，中栏的 Context / composer「+」也必须把右栏展开 —— 只改 inspector
  // 会让内容落在 44px 图标条后面（用户看不到任何变化）。
  // 折叠态下 Context 是「打开」而不是「关掉已选中的 Context」。
  const toggleContext = (): void => {
    setInspector(rightExpanded && inspector === 'context' ? null : 'context')
    setRightExpanded(true)
  }
  const showContext = (): void => {
    setInspector('context')
    setRightExpanded(true)
  }
  const draft = activeId ? (drafts[activeId] ?? '') : ''
  // composer 单行垂直居中 + 最多 4 行自动增高（高度由内容量真值决定）。
  const composerRef = useRef<HTMLTextAreaElement>(null)
  useComposerAutoGrow(composerRef, draft)
  const view = useHubStore((s) => s.view)
  const setView = useHubStore((s) => s.setView)
  const runLog = useHubStore((s) => s.runLog)
  const actions = useHubStore((s) => s.actions)
  const tasks = useHubStore((s) => s.tasks)
  const alerts = useHubStore((s) => s.alerts)
  const dismissAlert = useHubStore((s) => s.dismissAlert)
  const retryTask = useHubStore((s) => s.retryTask)
  const groups = useHubStore((s) => s.groups)
  const activeGroupId = useHubStore((s) => s.activeGroupId)
  const groupSending = useHubStore((s) => s.groupSending)
  const activeGroup = groups.find((g) => g.id === activeGroupId) ?? null
  // DM 多气泡流式（场景2b）：一轮 LLM 正文一条草稿 —— 同一份 groupDrafts 里
  // groupId 为空的是单聊、非空的是群聊，这里只取当前 DM 的那些。
  // 顺序 = 首块 delta 的到达顺序 = 轮次顺序；final 只删自己那条，后面的气泡不换位。
  const dmDrafts = useMemo(
    () => groupDrafts.filter((d) => !d.groupId && d.agentId === activeId),
    [groupDrafts, activeId],
  )
  // 谁在真的流：一轮里每个 LLM 轮次一条草稿，只有最后一条还在收 delta。DM 的光标
  // 是 .hub-live 上的伪元素、「正在输入」是气泡头标签，两者共用这一份口径 —— 否则
  // 一次回复里老段跟着闪、三条草稿各说一句「正在输入」（用户 2026-11 报障的截图）。
  const dmLiveDrafts = useMemo(() => liveDraftIds(dmDrafts), [dmDrafts])
  // 草稿文本增长也要贴底跟随（live 的长度变化原本靠 live 这个依赖项触发）。
  const dmDraftChars = dmDrafts.reduce((n, d) => n + d.text.length, 0)
  // 有 delta 时草稿就是真身：content_chunk 拼出的 live 是同一段正文的第二份，
  // 两个都渲染 = 双气泡。live 只留作「还没收到 delta」的兜底。
  const showLive = dmDrafts.length === 0
  // 贴底依赖用「真正会渲染出来的正文长度」，不是 live 对象本身：
  // 草稿模式下 live 根本不画（showLive=false），可 content_chunk 每来一块都会换 live 引用 ——
  // 依赖 live 就等于每个 chunk 都跑一次读 scrollHeight / 写 scrollTop 的强制布局。
  // 草稿模式固定 0，正文增长由 dmDraftChars 负责触发。
  const liveChars = showLive ? live.length : 0
  // 重试只对「当前目标的那次失败」开放：失败记录跨会话留着会把消息发错人。
  const canRetryFailed = !!failed && (failed.kind === 'group'
    ? failed.groupId === activeGroupId
    : failed.agentId === activeId)

  const listRef = useRef<HTMLDivElement>(null)
  // onScroll 的 rAF 合并句柄（0 = 没有 pending 帧）。惯性滚动每帧都会派发 scroll，
  // 而 scrollHeight/scrollTop/clientHeight 都是强制布局的读 —— 逐事件读会在长历史上
  // 把主线程吃满，所以一帧最多算一次。
  const scrollRaf = useRef(0)
  // 隐藏的图片选择器：按钮只负责触发 click（<input> 保留在可访问树里，e2e 可 setInputFiles）。
  const imageInputRef = useRef<HTMLInputElement>(null)
  // DM 会话视图根节点：--hub-scrollbar-w 写在这里，composer 外层继承后补右内边距。
  const dmRootRef = useRef<HTMLElement | null>(null)
  useScrollbarWidth(listRef, dmRootRef)
  const stickBottom = useRef(true)
  const [highlightSeq, setHighlightSeq] = useState<number | null>(null)
  // 头部「更多操作」：外点/Esc 关闭 + 键盘导航（P6-16，与 GroupView 共用同一份行为）。
  const headerMenu = useHeaderMenu()
  const theme = useResolvedTheme()
  const highlightTimer = useRef<number | null>(null)
  // 每个实例只消费每个 nonce 一次（同 GroupView：store 的 jump 留 TTL 给 StrictMode 第二实例）。
  const handledJump = useRef(0)

  useEffect(() => {
    void refresh()
    // 中途离开再回来：重开当前 target —— 回复可能是在没有订阅时落定的（B3），
    // 只 refresh() 会留下半截流式气泡与常亮运行点；群还要重新水合 conversation/
    // 已读游标（B7）。Hub 关闭期间 activeGroupId 仍保留，但事件按「未打开」计未读。
    // 深链刚打开 Hub 时这次重开会与深链自己的 select 换代（复审 B1）：
    // 是否重开由 store 的 deepLinkOwnedOpen 判定，组件不再自己看 activeGroupId/activeId。
    useHubStore.getState().resumeOpenTarget()
    // 只在挂载时跑一次（refresh 自身的引用变化不需要重开）。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // 滚到底：只有用户本来就在底部时才自动跟随（翻历史时别把视图拽走）。
  useEffect(() => {
    const el = listRef.current
    if (!el || !stickBottom.current) return
    // 待执行的深链跳转优先：先贴底再跳会闪一下（跳转 effect 会接管滚动）。
    if (!canAutoFollow(jump, activeId)) return
    el.scrollTop = el.scrollHeight
  }, [messages.length, liveChars, dmDraftChars, jump, activeId])

  // 深链 / Context 面板的触发 seq（P4-02）：只消费落在当前 DM 且消息已加载的请求。
  // 群走 GroupView 的同一条路径（targetId 不匹配时这里直接跳过）。
  useEffect(() => {
    const plan = seqJumpPlan(jump, { targetId: activeId, messages })
    if (!plan || handledJump.current === plan.nonce) return
    stickBottom.current = false // 别让「跟随最新」把定位顶回底部
    if (!scrollToSeq(listRef.current, plan.seq)) return
    handledJump.current = plan.nonce
    setHighlightSeq(plan.seq)
    if (highlightTimer.current != null) window.clearTimeout(highlightTimer.current)
    highlightTimer.current = window.setTimeout(() => setHighlightSeq(null), 1800)
    // 不在消费后立刻 clearJump：见 GroupView 同处注释（StrictMode 双跑会丢高亮）。
  }, [jump, activeId, messages])

  useEffect(() => () => {
    if (highlightTimer.current != null) window.clearTimeout(highlightTimer.current)
  }, [])

  // 卸载/切目标时撤掉还没跑的帧：回调里会读 listRef，卸载后读到的已是 null。
  useEffect(() => () => cancelAnimationFrame(scrollRaf.current), [])

  const activeAgent = useMemo(
    () => agents.find((a) => a.id === activeId) ?? profile ?? null,
    [agents, activeId, profile],
  )
  const isRunning = activeId ? running[activeId] === true : false
  // 当前 DM 的活动摘要（工具/思考/等待审批…）；running 为真但没有 tracker 时给兜底
  // 的「思考中」。等待态（approval/question）rank 最高，盖过工具。
  const dmActivity = useDmActivitySummary(activeId, isRunning)
  const activeState = useAgentState(activeId, activeAgent?.deleted)
  // 深链指向「最新一条」：seq 最大的已落盘消息（跳转高亮由深链的 seq 决定）。
  const latestSeq = useMemo(
    () => messages.reduce((max, m) => (Number(m.seq) > max ? Number(m.seq) : max), 0),
    [messages],
  )

  function onScroll(): void {
    // 已有 pending 帧就直接返回（合并同一帧内的多次 scroll 事件）。
    if (scrollRaf.current) return
    scrollRaf.current = requestAnimationFrame(() => {
      scrollRaf.current = 0
      const el = listRef.current
      if (!el) return
      stickBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80
      if (el.scrollTop >= 60) return
      // 分页状态读 store 现值，而不是闭包里捕获的 hasMore/loadingOlder：
      // rAF 回调比触发它的那次渲染晚一帧，旧值会让顶部重复请求（或该请求时不请求）。
      const s = useHubStore.getState()
      if (s.hasMore && !s.loadingOlder) void s.loadOlder()
    })
  }

  // 待发附件（图片 data URL + 文件引用）。按会话重置：换 DM 时不把上一人的图带过去。
  const attach = useHubAttachments()
  const attachScope = useRef<string | null>(null)
  useEffect(() => {
    if (attachScope.current === activeId) return
    attachScope.current = activeId
    attach.reset()
    // attach.reset 是稳定引用（useCallback([])），只在换目标时跑。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeId])
  // 失败气泡的行内重试成功后，条带里那张图也该消失（否则再点发送会重复发图）。
  useClearSentAttachments(attach, 'dm', activeId)

  async function submit(): Promise<void> {
    if (sending || !activeId) return
    if (!draft.trim() && attach.total === 0) return
    // 文件引用拼进正文（每个文件一行 @path），图片走 attachments —— 后端不读文件。
    const text = withFileRefs(draft, attach.files)
    const atts = attach.all
    stickBottom.current = true
    // 第 4 个参数是拼 @path 之前的草稿：失败重试成功后据此清输入框（见 store.clearsDraft）。
    const ok = await send(text, undefined, atts.length > 0 ? atts : undefined, draft)
    // 正文由 store 在**发送那一刻**乐观清空（失败时它按需放回），这里不再 setDraft('')：
    // 响应回来时用户可能已经输入了新内容，无条件清会把那段字抹掉。
    // 附件仍只在成功分支收尾：失败时留着，重试还能再发一次（store 的失败记录也带指纹）。
    if (ok) attach.reset()
  }

  // 时间线节点：日期分隔线按本地自然日切段（与群共用 conversationDay.ts 的口径）。
  // actions 是运行时动作回执；没有 created_at 时不分段，不造时间。
  const dmThread = useMemo(() => {
    if (!activeAgent) return []
    const nodes: ReactNode[] = []
    let lastDay = ''
    const pushDay = (m: HubMessage): void => {
      const key = dayKey(m.created_at)
      if (!key || key === lastDay) return
      lastDay = key
      nodes.push(<DayDivider key={`day-${key}`} label={dayLabel(m.created_at, lang)} />)
    }
    for (const m of messages) {
      pushDay(m)
      nodes.push(
        <HubBubble
          key={`${m.seq}-${m.clientMsgId ?? ''}`}
          msg={m}
          agent={activeAgent}
          highlightSeq={highlightSeq}
        />,
      )
    }
    for (const m of actions) {
      pushDay(m)
      nodes.push(<HubBubble key={`action-${m.seq}-${m.text ?? ''}`} msg={m} agent={activeAgent} highlightSeq={highlightSeq} />)
    }
    return nodes
  }, [messages, actions, activeAgent, highlightSeq, lang])

  return (
    <div className="hub-center">
      {alerts.length > 0 ? (
        <div className="hub-alert-stack hub-center-alerts" role="region" aria-label="Hub 告警">
          {alerts.map((a) => {
            const task = tasks.find((t) => t.id === a.task_id)
            // 全局恢复失败没有 task/agent：退回当前 DM 或任务板上任一发起者，
            // 让 hub_open 再触发一次恢复（不是空动作，P2.5-05 复审 B3）。
            const agentID = a.agent_id || task?.origin?.agent_id || activeId || tasks[0]?.origin?.agent_id
            return (
              <div key={a.id} className={`hub-alert-row ${alertSeverity(a.severity)}`}>
                <span className="hub-alert-dot" title={a.severity ?? 'warning'} />
                <span className="hub-alert-text" title={a.message}>{a.message || a.code}</span>
                {a.task_id ? <span className="hub-sub">{a.task_id}</span> : null}
                {a.code === 'recovery_failed' ? (
                  a.task_id ? (
                    <button className="hub-link" onClick={() => void retryTask(a.task_id!)}>重试</button>
                  ) : agentID ? (
                    <button className="hub-link" onClick={() => void select(agentID)}>重试</button>
                  ) : null
                ) : null}
                <button className="hub-link" onClick={() => dismissAlert(a.id)} aria-label="忽略告警">×</button>
              </div>
            )
          })}
        </div>
      ) : null}
      {error ? (
        <HubErrorBanner
          message={error}
          canRetry={canRetryFailed}
          busy={sending || groupSending}
          onRetry={() => void retry()}
          onDismiss={clearError}
        />
      ) : null}
      {notice ? (
        <div className="hub-notice hub-center-banner" role="status">
          <span>{notice}</span>
          <button className="hub-link" onClick={clearNotice} aria-label={t('hub.dismiss')}>×</button>
        </div>
      ) : null}

      {activeGroup ? (
        <GroupView key={activeGroup.id} group={activeGroup} />
      ) : (
        <section ref={dmRootRef} className="main hub-dm hub-demo" data-theme={theme === 'paper' ? 'light' : 'dark'}>
          {!activeAgent ? (
            <div className="hub-empty hub-empty-pick">
              <Bot size={30} />
              <p>{activeId ? t('hub.loading') : t('hub.pickAgent')}</p>
              {!activeId ? (
                <span className="hub-empty-actions">
                  <button className="hub-link" onClick={() => openEditor(null)}>
                    <Plus size={12} /> {t('hub.newAgent')}
                  </button>
                  <button className="hub-link" onClick={closeHub}>{t('hub.backToWorkspaces')}</button>
                </span>
              ) : null}
            </div>
          ) : (
            <>
              <header className="chat-header">
                <AgentSigil
                  agentId={activeAgent.id}
                  name={activeAgent.name}
                  responsibility={activeAgent.role}
                  state={activeState}
                  size={52}
                  label={agentSigilLabel(t, activeAgent.name, activeState)}
                />
                <div className="chat-title-wrap">
                  <div className="chat-title">
                    <span className="name">{activeAgent.name}</span>
                    {dmActivity ? (
                      <HubActivityChip summary={dmActivity} size={18} short detail className="chat-activity-chip" />
                    ) : null}
                  </div>
                  <div className="chat-sub">
                    {activeAgent.role ? <span>{activeAgent.role}</span> : null}
                    {activeAgent.role ? <span className="sep">·</span> : null}
                    <span>{[activeAgent.provider, activeAgent.model].filter(Boolean).join(' · ') || t('hub.idle')}</span>
                    <span className="sep">·</span>
                    <span className="lock" title={t('hub.dm.lockedHint')}>
                      <AccessIcon size={11} /> {t('hub.dm.locked')}
                    </span>
                  </div>
                </div>
                <div className="header-actions">
                  <button
                    type="button"
                    className={`icon-btn${inspector === 'context' ? ' active' : ''}`}
                    onClick={toggleContext}
                    title="上下文（只读）：触发上下文与提示词分层"
                    aria-label="上下文"
                  >
                    <LayersIcon size={15} />
                  </button>
                  <button
                    type="button"
                    className="icon-btn"
                    ref={headerMenu.triggerRef}
                    onClick={headerMenu.toggle}
                    aria-label="更多操作"
                    aria-haspopup="menu"
                    aria-expanded={headerMenu.open}
                  >
                    <MoreIcon size={15} />
                  </button>
                  {headerMenu.open ? (
                    <div className="header-menu" role="menu" ref={headerMenu.menuRef}>
                      <button type="button" role="menuitemradio" aria-checked={view === 'chat'} onClick={() => { setView('chat'); headerMenu.close() }}>{t('hub.header.chat')}</button>
                      <button type="button" role="menuitemradio" aria-checked={view === 'run'} onClick={() => { setView('run'); headerMenu.close() }}>{t('hub.header.run')}</button>
                      <span className="header-menu-sep" />
                      <button type="button" role="menuitem" onClick={() => { headerMenu.close(); toggleContext() }}>{t('hub.header.context')}</button>
                      <button type="button" role="menuitem" onClick={() => { headerMenu.close(); void copyDeepLink('dm', activeAgent.id, latestSeq) }}>{t('hub.header.link')}</button>
                      <button type="button" role="menuitem" onClick={() => { headerMenu.close(); openEditor(activeAgent) }}>{t('hub.edit')}</button>
                    </div>
                  ) : null}
                </div>
              </header>

              <div className={`messages dm ${view === 'run' ? 'run' : ''}`} ref={listRef} onScroll={onScroll}>
                {view === 'run' ? (
                  <RunView entries={runLog} running={isRunning} />
                ) : (
                <>
                {loading ? <div className="hub-muted">{t('hub.loading')}</div> : null}
                {!loading && messages.length === 0 && !live && dmDrafts.length === 0 ? (
                  <div className="hub-intro">
                    <p>
                      {activeAgent.description || activeAgent.role || t('hub.introFallback')}
                    </p>
                    <span className="hub-muted">{t('hub.introHint')}</span>
                  </div>
                ) : null}
                <div className="messages-inner">
                  {dmThread}
                  {live && showLive ? (
                    <AgentMessage
                      agent={activeAgent}
                      name={activeAgent.name}
                      role={activeAgent.role}
                      tags={<span className="agent-tag reply">{t('hub.streaming')}</span>}
                      // hub-live：CSS 伪元素光标的唯一开关（见 hub.css）。群草稿不走它。
                      className="streaming hub-live"
                    >
                      <CollapsibleMarkdown text={live} streaming ariaLabel={activeAgent.name} />
                    </AgentMessage>
                  ) : null}
                  {dmDrafts.map((d) => (
                    <AgentMessage
                      key={d.messageId}
                      agent={activeAgent}
                      name={activeAgent.name}
                      role={activeAgent.role}
                      tags={dmLiveDrafts.has(d.messageId) ? <span className="agent-tag reply">{t('hub.streaming')}</span> : undefined}
                      // dm-draft：这是「每轮一条」的草稿气泡（场景2b），与 content_chunk
                      // 兜底出来的 live 气泡不是同一件事 —— 浏览器回归靠它区分两条路径。
                      // hub-live：光标只挂在还在收 delta 的那一段（多段并存时老段不再闪）。
                      className={`streaming dm-draft${dmLiveDrafts.has(d.messageId) ? ' hub-live' : ''}`}
                    >
                      <CollapsibleMarkdown text={d.text} streaming ariaLabel={activeAgent.name} />
                    </AgentMessage>
                  ))}
                  {/* 「思考中」只在完全没有任何流式内容时出现：有草稿时活草稿已经自带
                      「正在输入」标签，再来一行就会重复。有活动摘要时把环 + 当前动作画出来
                      （等待审批/运行 Python 等）；否则退回原来的思考文案。 */}
                  {isRunning && !live && dmDrafts.length === 0 ? (
                    dmActivity ? (
                      <div className="system-line" title={activityTooltip(dmActivity.top, t, dmActivity)}>
                        <span className="hub-activity-line">
                          <ActivityRing activity={dmActivity.top} size={16} />
                          <span>{activityText(dmActivity.top, t)}</span>
                        </span>
                      </div>
                    ) : (
                      <div className="system-line"><span>{t('hub.thinking')}</span></div>
                    )
                  ) : null}
                </div>
                </>
                )}
              </div>

              {view === 'chat' ? (
                <div className="composer-wrap"><div className="composer-inner">
                  <HubInlineNeeds scope={{ kind: 'dm', agentId: activeId }} />
                  {/* 场景2：Project 待办（只读，与上面同一 scope）。放在 need 之后：
                      需要人处理的卡在上、纯进度在下。 */}
                  <HubInlineTodos scope={{ kind: 'dm', agentId: activeId }} />
                  <AttachmentStrip
                    images={attach.images}
                    files={attach.files}
                    notice={attach.notice}
                    busy={attach.busy}
                    onRemove={attach.remove}
                  />
                  <div className="composer">
                    <input
                      ref={imageInputRef}
                      type="file"
                      accept="image/*"
                      multiple
                      className="hub-attach-input"
                      data-testid="hub-image-input"
                      aria-label="选择图片"
                      onChange={(e) => {
                        const picked = Array.from(e.target.files ?? [])
                        // 清 value：同一张图连选两次也要能再次触发 change。
                        e.target.value = ''
                        if (picked.length > 0) void attach.addImageFiles(picked)
                      }}
                    />
                    <button
                      className="icon-btn"
                      onClick={() => void attach.pickFiles()}
                      title="引用文件（发送时写成 @路径，不读文件内容）"
                      aria-label="引用文件"
                    >
                      <PaperclipIcon size={15} />
                    </button>
                    <button
                      type="button"
                      className="icon-btn"
                      onClick={() => imageInputRef.current?.click()}
                      title="添加图片"
                      aria-label="添加图片"
                    >
                      <ImageIcon size={15} />
                    </button>
                    <textarea
                      ref={composerRef}
                      value={draft}
                      placeholder={t('hub.sendTo').replace('{name}', activeAgent.name)}
                      onChange={(e) => activeId && setDraft(activeId, e.target.value)}
                      onPaste={attach.onPaste}
                      onDrop={attach.onDrop}
                      onDragOver={(e) => {
                        // 不拦 dragover 浏览器会当成「打开文件」而不是 drop。
                        if (e.dataTransfer?.types?.includes('Files')) e.preventDefault()
                      }}
                      onKeyDown={(e) => {
                        // DM 与群 composer 同口径：IME 合成中的 Enter 属于输入法（B2）。
                        if (isImeComposing(e.nativeEvent, e.keyCode)) return
                        if (e.key === 'Enter' && !e.shiftKey) {
                          e.preventDefault()
                          submit()
                        }
                      }}
                      rows={1}
                    />
                    <button
                      className="send-btn"
                      onClick={() => void submit()}
                      disabled={sending || attach.busy || (!draft.trim() && attach.total === 0)}
                      title={t('hub.send')}
                      aria-label={t('hub.send')}
                    >
                      <SendIcon />
                    </button>
                  </div>
                  <div className="composer-meta">
                    <span className="composer-hint">
                      <kbd>Enter</kbd> {t('hub.composer.enter')} · <kbd>Shift</kbd>+<kbd>Enter</kbd> {t('hub.composer.newline')}
                    </span>
                    <span className="meta-links">
                      <button type="button" onClick={showContext}>它看到了什么</button>
                    </span>
                  </div>
                </div>
                </div>
              ) : null}
            </>
          )}
        </section>
      )}
    </div>
  )
}

function HubBubble({
  msg,
  agent,
  highlightSeq,
}: {
  msg: HubMessage
  agent?: MentionAgent | null
  highlightSeq?: number | null
}) {
  const t = useT()
  // 失败气泡的行内「重试」只认这条自己的 cid：两条失败时点 A 必须发 A，不能被
  // 「最新一条失败」顶掉（复审 B1）。按布尔订阅，别的消息不因失败表变化而重渲染。
  const canRetryThis = useHubStore((s) => !!msg.clientMsgId && !!s.failedByCid[msg.clientMsgId])
  const retry = useHubStore((s) => s.retry)
  // 正在发送时行内「重试」置灰：横幅同一时刻已是 busy，气泡按钮不能还显示可点
  // （P1 复审非阻塞）。store.retry 本身也会拒绝并发重试，这里只对齐视觉与指针。
  const sending = useHubStore((s) => s.sending)
  const kind = msg.sender?.kind ?? 'system'
  const seq = seqDataAttr(msg.seq)
  const hl = highlightClass(msg.seq, highlightSeq)
  if (kind === 'system') {
    // 系统动作行：refs.action 存在时按「动作 × 文本」渲染，与普通系统提示区分开。
    const action = typeof msg.refs?.action === 'string' ? msg.refs.action : ''
    if (action) {
      return (
        <div className={`system-line hub-system-action ${action}${hl}`} role="status" data-seq={seq}>
          <span className="hub-system-kind">{actionLabel(action)}</span>
          <span>{msg.text}</span>
        </div>
      )
    }
    return <div className={`system-line${hl}`} data-seq={seq} role="status"><span>{msg.text}</span></div>
  }
  const time = formatClockTime(msg.created_at)
  if (kind === 'human') {
    return (
      <UserMessage
        dataSeq={seq}
        className={hl}
        ownerOnly={msg.visibility === 'owner'}
        pending={msg.pending}
        failed={msg.failed}
        onRetry={msg.failed && canRetryThis ? () => void retry(msg.clientMsgId) : undefined}
        retryDisabled={sending}
        time={time}
        dateTime={msg.created_at}
      >
        <CollapsibleMarkdown text={msg.text ?? ''} variant="prompt" ariaLabel={t('hub.message.you')} />
        <HubAttachments attachments={msg.attachments} />
      </UserMessage>
    )
  }
  return (
    <AgentMessage
      agent={agent}
      name={agent?.name || '智能体'}
      role={agent?.role}
      tags={msg.visibility === 'owner' ? <span className="agent-tag owner">{t('hub.ownerOnly')}</span> : null}
      time={time}
      dateTime={msg.created_at}
      dataSeq={seq}
      className={hl}
    >
      <CollapsibleMarkdown text={msg.text ?? ''} ariaLabel={agent?.name || t('hub.message.agentFallback')} />
      <HubAttachments attachments={msg.attachments} />
      <HubMedia media={msg.media} />
    </AgentMessage>
  )
}


/** Run 视图：同一会话的工具/压缩运行日志（Chat 之外的运行态落地）。 */
function RunView({ entries, running }: { entries: HubRunEntry[]; running: boolean }) {
  if (entries.length === 0) {
    return (
      <div className="hub-empty">
        <p>{running ? '正在运行…' : '还没有运行记录'}</p>
        <span className="hub-muted">工具调用与上下文压缩会显示在这里</span>
      </div>
    )
  }
  return (
    <div className="hub-run">
      {entries.map((e) => (
        <div key={e.id} className={`hub-run-row ${e.status ?? ''}`}>
          <span className="hub-run-icon" aria-hidden="true">
            {e.kind === 'compress' ? <LayersIcon size={12} /> : <TerminalIcon size={12} />}
          </span>
          <span className="hub-run-copy">
            <span className="hub-run-kicker">{e.kind === 'compress' ? 'Compress' : 'Tool'}</span>
            <span className="hub-run-line">
              <span className="hub-run-name">{e.name || e.kind}</span>
              {e.summary ? <span className="hub-run-detail">{e.summary}</span> : null}
            </span>
          </span>
          <span className="hub-run-status">
            {e.status === 'running' ? '运行中' : e.status === 'error' ? '失败' : e.ms ? `${(e.ms / 1000).toFixed(1)}s` : '完成'}
          </span>
        </div>
      ))}
    </div>
  )
}

function actionLabel(action: string): string {
  const map: Record<string, string> = {
    compress: '压缩', clear: '清空', retry: '重试', interrupt: '中断', task: '任务',
  }
  return map[action] ?? action
}
