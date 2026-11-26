// Board 的 Ask Agent 输入条（Design Workbench Phase 4，计划 §6.3 / 规格 §7、§16.7）。
//
// 与白板 Ask 的产品口径一致（硬超时 / 可关闭 / 失败不静默），但**只保留 artifact 模式**：
// Board 的写入口是 bridge 工具 `board_propose` / `board_apply` / `artifact_design_apply`，
// 前端不解析回复里的 JSON ops（那会和 Agent 抢同一个 board.json，形成双写 —— P1-6 的结论）。
//
// P0-3 起 Ask 走**提案流**：模型调 board_propose，工具只算不写（不落盘、不发布、不发
// published），回执里带 preview board + ops；这里把它变成一条提案条（data-board-proposal），
// 用户点「应用」才走 useBoardStore.applyOps —— 与用户拖拽**同一条**写序（进历史、排保存、
// 发布新版本），应用之后给「撤销」入口。取消 = 清空提案，画布与磁盘一个字节都不动。
//
// 闭环信号有三个，缺一不可：
//   ① `artifact_published`（store 的 published handler 清 busy）：Agent 真的落地了；
//   ② `board_propose` 回执到达：提案成立（等用户确认），此时清 busy、不再判失败；
//   ③ run 收尾仍没发布也没提案：提示「没有发布新版本」并弹 toast，不许静默。
//
// 提案状态是**本地 state**（不进 useBoardStore）：它属于这一块输入条的交互，不是 Board
// 文档的一部分；放 store 会让"关掉 Ask 再打开"看起来像一次持久化，也会和并行改动打架。
//
// 布局契约（P0-3 回归）：提案条/撤销条会让面板变高，而选区条（.board-selbar.is-ask-open）
// 是贴底浮层。面板高度必须由**这里**告诉 CSS —— ResizeObserver 把自身高度写成
// `--board-ask-h`，boardProposal.css 用它算选区条的 bottom。写死一个 156px 的固定值
// 必然在提案条出现时不够，选区条会被面板压住（真机截图确认过的回归）。
//
// 订阅放在这里而不是 Page：输入条收起时组件仍挂载（返回 null），Agent 跑完时用户可能已经
// 把条子收了，结果照样要落到 store 上。
import { useEffect, useRef, useState } from 'react'
import { t as i18nT, useT } from '../../i18n'
import { mainRunActive, useAppStore, type MsgBlock, type SessionView } from '../../store/useAppStore'
import { useBoardStore, type BoardAskDraft } from '../../store/useBoardStore'
import {
  buildBoardAskPrompt,
  parseBoardProposal,
  type BoardAskArtifactMeta,
} from '../../lib/boardAsk'
import {
  buildGenerationPrompt,
  clampGenCount,
  GEN_COUNT_DEFAULT,
  GEN_COUNT_MAX,
  GEN_COUNT_MIN,
  type GenerationErrorCode,
  type GenerationIntent,
} from '../../lib/boardGenerate'
import { selectionRefsForBoard, type SelectionRef } from '../../lib/boardSelection'
import { artifactIdOfSrc } from '../../lib/artifactTab'
import { canvasSessionTitle } from '../../lib/canvasSession'
import { isArtifactNode, latestVersionOf, type BoardDoc } from '../../lib/board'
import { SparkleIcon } from '../whiteboard/icons'
import './boardProposal.css'

type AssistantBlock = Extract<MsgBlock, { kind: 'assistant' }>
type ToolBlock = Extract<MsgBlock, { kind: 'tool' }>

function lastAssistantId(view: SessionView | undefined): number {
  let id = -1
  for (const b of view?.blocks ?? []) if (b.kind === 'assistant' && b.id > id) id = b.id
  return id
}

/** 视图里最大的 block id（提交时记下来当提案基线：只认这之后的回执）。 */
function lastBlockId(view: SessionView | undefined): number {
  let id = 0
  for (const b of view?.blocks ?? []) {
    const bid = (b as { id?: number }).id
    if (typeof bid === 'number' && bid > id) id = bid
  }
  return id
}

/**
 * 本轮 Ask 里**最新**的一条 board_propose 回执。
 *
 * 三个过滤条件都不能省：`after` 挡住上一轮的旧提案（同一会话里连问两次，旧提案不许
 * 诈尸）；`seen` 挡住同一条回执被重复消费（tool_response 可能多次触发 store 更新）；
 * `status === 'running'` 挡住还没有结果的工具行（那是"提案进行中"，不是提案）。
 */
function findProposalReceipt(
  view: SessionView | undefined,
  after: number,
  seen: number,
): ToolBlock | null {
  let hit: ToolBlock | null = null
  for (const b of view?.blocks ?? []) {
    if (b.kind !== 'tool' || b.name !== 'board_propose') continue
    if (b.status === 'running' || !b.result) continue
    if (b.id <= after || b.id <= seen) continue
    hit = b
  }
  return hit
}

/** 可选的生成数量（2/3/4）：控件是三个小按钮，不引入新的输入形态。 */
const GEN_COUNTS = Array.from({ length: GEN_COUNT_MAX - GEN_COUNT_MIN + 1 }, (_, i) => GEN_COUNT_MIN + i)

/** 起跑宽限：ask() 之后主 run 还没置位，太早判失败会把「刚发出」误判成「没返回」。 */
const FAIL_GRACE_MS = 1400
const FAIL_SETTLE_MS = 700
/** 硬超时（与白板同一口径）：纯工具轮/会话切换可能永远等不到收尾信号。 */
const ASK_HARD_TIMEOUT_MS = 90_000

function clearTimer(ref: { current: ReturnType<typeof setTimeout> | undefined }): void {
  if (!ref.current) return
  clearTimeout(ref.current)
  ref.current = undefined
}

/**
 * 产物标签里的 Ask（没有 Board 文档）的上下文块。
 *
 * 页面工具条的 Ask/评论是从**预览页**发起的，宿主的 Board 文档可能压根没加载；
 * 那时模型唯一能用的定位是"用户眼前这个产物的这一版 + 页面当前选区"。
 * `lastPreviewSrcPath` 就是"用户眼前那个产物标签"（与 preview_eval 的兜底同一条判据）。
 * 没有它，prompt 里只剩一句"你在编辑一块 Board（未命名）"，模型只能瞎猜。
 */
function artifactAskContext(): string {
  const app = useAppStore.getState()
  const srcPath = app.lastPreviewSrcPath[app.activeSessionId ?? ''] ?? ''
  if (!srcPath) return ''
  const ident = artifactIdOfSrc(srcPath)
  const info = app.artifactSelectionInfo[srcPath]
  const where = [
    ident
      ? `${i18nT('bd.ask.comment.artifact')}: ${ident.id}${ident.version ? ` v${ident.version}` : ''}`
      : '',
    info
      ? (info.count ?? 1) > 1
        ? i18nT('bd.ask.selectedHtml').replace('{n}', String(info.count ?? 1))
        : [info.tag, info.selector].filter(Boolean).join(' ')
      : '',
    info?.dataSrc ? `${i18nT('bd.ask.comment.source')}: ${info.dataSrc}` : '',
  ].filter(Boolean)
  return where.length ? `${i18nT('bd.ask.comment.target')}：${where.join(' · ')}` : ''
}

/**
 * 这次 Ask 归属哪个产物（= 哪个画布会话）。
 *
 * 三档，顺序不能换：
 *   ① 有 Board 文档 → 就是这块画布（最常见）；
 *   ② 页面工具条带来的草稿里有产物 id → 用它（产物标签里的 Ask/评论没有板文档）；
 *   ③ 兜底用"用户眼前那个预览标签"解析出来的产物 id（与 artifactAskContext 同一判据）。
 * 都拿不到 → 空串：调用方拒绝发送并给出可行动提示，绝不悄悄落到项目会话上。
 */
function canvasAskArtifactId(boardId: string, draftArtifactId?: string): string {
  if (boardId) return boardId
  if (draftArtifactId) return draftArtifactId
  const app = useAppStore.getState()
  const srcPath = app.lastPreviewSrcPath[app.activeSessionId ?? ''] ?? ''
  return artifactIdOfSrc(srcPath)?.id ?? ''
}

/** 板上引用到的产物元数据（type/editable 决定 Agent 能不能走元素级改稿）。 */
function artifactMetaOf(): BoardAskArtifactMeta[] {
  const board = useBoardStore.getState().board
  const items = useAppStore.getState().artifacts.items
  const byId = new Map(items.map((it) => [it.id, it]))
  const out = new Map<string, BoardAskArtifactMeta>()
  for (const node of board.nodes) {
    if (!isArtifactNode(node)) continue
    const id = node.artifact.artifactId
    if (!id || out.has(id)) continue
    const it = byId.get(id)
    // editable 只认 html/svg：其余类型（pdf/image/react/board/whiteboard）元素级改稿没有意义，
    // 让 prompt 直接告诉 Agent「不可编辑」，比让它试一次失败再解释省一轮。
    const type = it?.type || ''
    out.set(id, {
      artifactId: id,
      ...(it?.latest ? { version: it.latest } : {}),
      ...(type ? { type } : {}),
      editable: type === 'html' || type === 'svg',
      ...(node.artifact.entry ? { entry: node.artifact.entry } : {}),
      ...(it?.title ? { title: it.title } : {}),
    })
  }
  return [...out.values()]
}

export default function BoardAsk({ dock = false }: { dock?: boolean } = {}) {
  const t = useT()
  const open = useBoardStore((s) => s.askOpen)
  // P1-3：Ask 是**非模态的停靠条**，开着也能继续编辑画布，所以它**不登记**浮层
  // （useOverlayOpen）—— 登记会让 BoardCanvas 的 `overlayCount() > 0` 提前返回，
  // Cmd+Z / Cmd+A / Delete / 方向键 / 空格全部失效，等于开一条条子就把画布锁死。
  // 在输入框里打字仍然安全：画布的 keydown 有 isTyping（textarea/input）闸门，
  // Esc 也由下面的 textarea onKeyDown 自己处理（关掉 Ask）。
  const busy = useBoardStore((s) => s.agentBusy)
  const note = useBoardStore((s) => s.agentNote)
  const selection = useBoardStore((s) => s.selection)
  const board = useBoardStore((s) => s.board)
  const source = useBoardStore((s) => s.source)
  // FocusView 里的 DOM 选区（Phase 3 接线）：有它就优先 —— 那是用户"眼前的元素"。
  const htmlRefs = useAppStore((s) => s.boardSelectionRefs)

  const [input, setInput] = useState('')
  // P2-C：生成数量（2/3/4，默认 3）。只影响下一次发起，不是文档状态。
  const [genCount, setGenCount] = useState(GEN_COUNT_DEFAULT)
  const generation = useBoardStore((s) => s.generation)
  // 提案（等用户确认）与「已应用，可撤销」是两种互斥的收尾状态：同时只显示一个。
  //
  // 提案取自 **store**（不是组件 state）：输入条收起/组件重挂载之后，"还有一个提案在等
  // 你点应用"仍然是文档级事实 —— 放本地 state 会让它随面板一起消失，用户对着没变的
  // 画布以为 Agent 没干活。「可撤销」只在刚应用完的那一小段时间成立，留在本地即可。
  const proposal = useBoardStore((s) => s.proposal)
  const setProposal = useBoardStore((s) => s.setProposal)
  const [undoable, setUndoable] = useState<{ applied: number } | null>(null)
  const inputRef = useRef<HTMLTextAreaElement>(null)
  const panelRef = useRef<HTMLDivElement>(null)
  const watchRef = useRef<{ sid: string | null; baseline: number; at: number } | null>(null)
  const hardRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  /** 提交时的最大 block id：只认这之后的 board_propose 回执（旧提案不许诈尸）。 */
  const proposalBaseRef = useRef(0)
  /** 已经消费过的回执 block id（同一条回执只处理一次）。 */
  const proposalSeenRef = useRef(0)
  /**
   * 是否还在等这一轮的提案。
   *
   * 提交时置位、应用/取消后复位 —— 不用 agentBusy 当闸门：模型可能在一轮里先提一个
   * 案、发现某些 op 被跳过再提一个（第二个要能覆盖第一个），而 agentBusy 在第一个
   * 提案到达时就已经清了。
   */
  const proposalArmedRef = useRef(false)
  /** 提案落地后的那份文档：它一变，「撤销」就不再指向这次提案（见下面的 effect）。 */
  const appliedBoardRef = useRef<BoardDoc | null>(null)

  useEffect(() => {
    if (open) inputRef.current?.focus()
  }, [open])

  // 收尾监听：只处理「run 结束了但没有任何发布」这一种失败，发布由 store 的 handler 清 busy。
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    const unsub = useAppStore.subscribe((state) => {
      const b = useBoardStore.getState()
      if (!b.agentBusy) {
        // 已经有结果（published / 硬超时 / 关闭）：不再判失败。
        clearTimer(hardRef)
        return
      }
      const watch = watchRef.current
      if (!watch) return
      // 只认这一轮解析出的**画布会话**。绝不能回退到 activeSessionId：会话解析是异步的
      // （要先向 bridge 取/建），这个窗口里用户的项目会话恰好就是 activeSessionId ——
      // 拿它判"Agent 有没有回答"，等于又回到旧实现那条错误的路。
      const sid = watch.sid
      if (!sid) return
      const view = state.views[sid]
      if (mainRunActive(view)) return
      const fresh = (view?.blocks ?? []).filter(
        (bl): bl is AssistantBlock => bl.kind === 'assistant' && bl.id > watch.baseline,
      )
      if (fresh.length && fresh[fresh.length - 1].streaming) return
      if (Date.now() - watch.at < FAIL_GRACE_MS) return
      if (timer) clearTimeout(timer)
      timer = setTimeout(() => {
        const cur = useBoardStore.getState()
        if (!cur.agentBusy || watchRef.current !== watch) return
        const app = useAppStore.getState()
        if (watch.sid && mainRunActive(app.views[watch.sid])) return
        watchRef.current = null
        clearTimer(hardRef)
        // P2-C：生成意图有自己的收尾口径（bd.gen.none / bd.gen.partial），
        // 「没有发布新版本」这句话会把"已落位 N 个"说成什么都没发生。
        if (cur.generation) {
          cur.finishGeneration('ask-end')
          cur.setAgentBusy(false)
          return
        }
        cur.setAgentBusy(false)
        cur.setAgentNote(i18nT('bd.ask.noPublish'))
        app.showToast(i18nT('bd.ask.noPublish'), 'error')
      }, FAIL_SETTLE_MS)
    })
    return () => {
      unsub()
      if (timer) clearTimeout(timer)
      clearTimer(hardRef)
    }
  }, [])

  // 提案回执监听（P0-3）：board_propose 只算不写，回执随会话事件到达。这里把它变成
  // 一条提案条 —— 画布不动、磁盘不动，等用户点「应用」才落地。
  //
  // 为什么放在 BoardAsk 而不是 store：提案是"这一块输入条的交互"，不是 Board 文档；
  // 而且它必须能在面板收起时照样被收下（组件仍挂载，只是返回 null）。
  useEffect(() => {
    const unsub = useAppStore.subscribe((state) => {
      if (!proposalArmedRef.current) return
      // 只认这次 Ask 解析出的**画布会话**：没有 sid 说明会话还没建出来（或已放弃），
      // 这时回退到 activeSessionId 会去读用户的项目会话 —— 正是我们要切断的那条路。
      const sid = watchRef.current?.sid ?? null
      if (!sid) return
      const hit = findProposalReceipt(state.views[sid], proposalBaseRef.current, proposalSeenRef.current)
      if (!hit) return
      proposalSeenRef.current = hit.id
      const parsed = parseBoardProposal(hit.result ?? '', hit.args ?? '')
      if (!parsed) return
      // 提案到达 = 这一轮 Ask 的收尾信号：不再走「没有发布新版本」的失败提示
      // （提案本来就不发布 —— 那不是失败，是等用户确认）。
      watchRef.current = null
      clearTimer(hardRef)
      setProposal(parsed)
      setUndoable(null)
      const b = useBoardStore.getState()
      b.setAgentBusy(false)
      b.setAgentNote('')
      // 提案是**结果**，不是输入条的附属物：用户中途把面板收起来了，也要把结果摆到
      // 他眼前（否则画布没变、面板也空的，用户只能以为 Agent 没干活）。
      b.setAskOpen(true)
    })
    return unsub
    // setProposal 是 store 的稳定 setter（不是每帧新函数），放进来只为满足 lint 的
    // exhaustive-deps；不会造成重复订阅。
  }, [setProposal])

  // 面板高度 → CSS 变量（P0-3 布局回归）。提案条/撤销条是条件渲染的，高度变化发生在
  // 提交之后好几秒（Agent 跑完才有回执）—— 渲染后量一次必然量到旧高度，所以用
  // ResizeObserver 跟着面板自己的尺寸走。
  //
  // 写在最近的 .wb-stage 上（选区条与面板是同一个 stage 的两个绝对定位子元素）；
  // 关掉/卸载时清掉，让 board.css 的默认值重新生效（面板都不在了，不该继续给选区条
  // 留一个空档）。dock 形态在右栏里、没有 stage → 什么都不做。
  useEffect(() => {
    const el = panelRef.current
    if (!open || !el) return
    const stage = el.closest('.wb-stage')
    if (!(stage instanceof HTMLElement)) return
    const sync = (): void => {
      const h = Math.round(el.getBoundingClientRect().height)
      if (h > 0) stage.style.setProperty('--board-ask-h', `${h}px`)
    }
    sync()
    const ro = new ResizeObserver(sync)
    ro.observe(el)
    return () => {
      ro.disconnect()
      stage.style.removeProperty('--board-ask-h')
    }
  }, [open])

  // 「撤销」只在"提案刚落地"这一小段时间里成立：用户接着拖动/加卡片之后，undo() 撤的是
  // 那一步而不是这次提案 —— 一个写着「撤销」却撤掉别的操作的按钮比没有按钮更糟。
  useEffect(() => {
    const unsub = useBoardStore.subscribe((s) => {
      if (!appliedBoardRef.current || s.board === appliedBoardRef.current) return
      appliedBoardRef.current = null
      setUndoable(null)
    })
    return unsub
  }, [])

  const applyProposal = (): void => {
    const p = proposal
    if (!p || !p.ok) return
    const b = useBoardStore.getState()
    // 与用户拖拽同一条写入口：进历史 + 标脏 + 排保存（保存才会发布新版本）。
    const res = b.applyOps(p.ops)
    proposalArmedRef.current = false
    setProposal(null)
    if (!res.applied) {
      // 一条都没落地（Board 已变 / 还没加载好）：不假装成功，也不给撤销入口。
      b.setAgentNote(t('bd.ask.proposal.applyFailed'))
      useAppStore.getState().showToast(t('bd.ask.proposal.applyFailed'), 'error')
      return
    }
    appliedBoardRef.current = useBoardStore.getState().board
    setUndoable({ applied: res.applied })
    b.setAgentNote('')
    useAppStore.getState().showToast(t('bd.ask.proposal.appliedNote').replace('{n}', String(res.applied)), 'ok')
  }

  const cancelProposal = (): void => {
    // 取消 = 清空提案：画布、历史、磁盘都不动（提案从来没有落过地）。
    proposalArmedRef.current = false
    setProposal(null)
    useBoardStore.getState().setAgentNote('')
  }

  const undoProposal = (): void => {
    appliedBoardRef.current = null
    useBoardStore.getState().undo()
    setUndoable(null)
    useAppStore.getState().showToast(t('bd.ask.proposal.undone'), 'ok')
  }

  const refs: SelectionRef[] = htmlRefs.length
    ? htmlRefs
    : selectionRefsForBoard(
      board,
      selection,
      source?.artifactId ?? '',
      // follow latest 节点的 version 是 0：Ask 的 SelectionRef 必须带**当前有效版本**，
      // 否则模型会收到 v0，或在提示里把一个跟随节点当成失效引用。
      (id) => latestVersionOf(useAppStore.getState().artifacts.items, id),
    )

  /**
   * 一条请求的唯一提交实现（手打 Ask / 页面工具条的「评论」都走这里）。
   *
   * 为什么评论不另起一条发送路径：Ask 的收尾信号（published / 提案回执 / 硬超时）、
   * 提案基线、busy 与 note 全部挂在这一段上；复制一份 = 两条会分叉的收尾逻辑。
   */
  const submitInstruction = (
    instruction: string,
    opts?: { allowNoBoard?: boolean; generation?: GenerationIntent; artifactId?: string },
  ): void => {
    const text = instruction.trim()
    // 生成模式允许空 brief（用户没写风格要求也合法：模型自己给方向）。
    if (busy) return
    if (!text && !opts?.generation) return
    const app = useAppStore.getState()
    if (!app.workspace) {
      app.showToast(t('bd.ask.noWorkspace'), 'error')
      return
    }
    const b = useBoardStore.getState()
    const src = b.source
    // 没有 Board 文档 = 用户是从**产物标签**里点的 Ask/评论（Phase 5 的页面工具条）：
    // 那时选区来自预览页的 DOM refs，prompt 里没有板级上下文可用，改用"产物 + 当前选区"
    // 这一段补上定位。只有"既没有板、也没有 DOM 选区、连产物都定位不到"才拒绝 ——
    // 那才是真正的"什么都没加载好"。
    // 页面工具条带来草稿时**不再补 ctx**：那条草稿的 instruction 里已经写了
    // 产物 id / version / selector / dataSrc（见 submitText / submitPageAsk）。
    // 两段都拼进去 = 同一份定位信息在 prompt 里出现两遍（用户反馈"信息太多、重复"）。
    const ctx = src || opts?.artifactId ? '' : artifactAskContext()
    if (!src && !htmlRefs.length && !ctx && !opts?.allowNoBoard) {
      app.showToast(t('bd.notLoaded'), 'error')
      return
    }
    const ctxInstruction = ctx ? `${ctx}\n${text}` : text
    // 生成模式 = 普通 Ask prompt + 追加一段「生成 N 个风格」的说明（契约 §1.3）：
    // 普通 Ask 的 prompt 一个字都没改，回归测试仍然只钉原来那份文本。
    const prompt = opts?.generation
      ? buildGenerationPrompt({
        board: b.board,
        boardId: src?.artifactId ?? '',
        selection: refs,
        artifacts: artifactMetaOf(),
        instruction: ctxInstruction,
        intent: opts.generation,
      })
      : buildBoardAskPrompt({
        board: b.board,
        boardId: src?.artifactId ?? '',
        selection: refs,
        artifacts: artifactMetaOf(),
        instruction: ctxInstruction,
      })
    // —— 会话归属：**这块画布/产物自己的会话**，不是用户眼前选中的项目会话 ——
    //
    // 旧实现直接 `app.ask(prompt)`：整段板级 prompt 作为用户气泡写进当前选中会话，
    // 项目会话被画布请求污染，而画布真正想要的"改稿历史"却散落在别的对话里。
    // 现在归属跟着文档走（artifactId → 专属会话，bridge 侧绑定表跨重启/跨项目有效）。
    //
    // 顺序：先置 busy（挡住连点）→ 再解析会话 → 最后发消息。解析失败要能干净退回未 busy。
    const busyWatch = { sid: null as string | null, baseline: -1, at: Date.now() }
    watchRef.current = busyWatch
    // 新一轮提问 = 旧提案作废：提案是"这一轮的结果"，留着会让用户把上一轮的 op
    // 应用到已经变过的板上（applyOps 会跳过，但摘要数字会骗人）。
    proposalBaseRef.current = 0
    proposalSeenRef.current = 0
    proposalArmedRef.current = true
    appliedBoardRef.current = null
    setProposal(null)
    setUndoable(null)
    b.setAgentBusy(true)
    b.setAgentNote('')
    setInput('')
    const askArtifactId = canvasAskArtifactId(src?.artifactId ?? '', opts?.artifactId)
    const askWorkspace = src?.workspace ?? app.workspace
    void (async () => {
      const sess = askArtifactId
        ? await useAppStore.getState().canvasSessionFor(askArtifactId, {
          ...(askWorkspace ? { workspace: askWorkspace } : {}),
          title: canvasSessionTitle(src?.title ?? '', askArtifactId),
        })
        : null
      // 这一轮可能已经被用户取消/新的一轮顶掉：迟到的解析结果不许再发。
      if (watchRef.current !== busyWatch) return
      if (!sess) {
        proposalArmedRef.current = false
        watchRef.current = null
        clearTimer(hardRef)
        const cur = useBoardStore.getState()
        // 生成意图必须先收尾：它已经排好了占位格，只把 busy 关掉会留下一排永远不落位的
        // 空骨架（用户点不动、也撤不掉）。'ask-end' 用的是同一句 partial/none 文案。
        if (cur.generation) cur.finishGeneration('ask-end')
        cur.setAgentBusy(false)
        cur.setAgentNote(i18nT('bd.ask.noSession'))
        cur.setAskOpen(true)
        useAppStore.getState().showToast(i18nT('bd.ask.noSession'), 'error')
        return
      }
      const appNow = useAppStore.getState()
      busyWatch.sid = sess.sid
      busyWatch.baseline = lastAssistantId(appNow.views[sess.sid])
      // 提案基线按**画布会话**的 block id 记：旧提案来自同一个会话，基线错了会让上一轮
      // 的回执"诈尸"成这一轮的提案。
      proposalBaseRef.current = lastBlockId(appNow.views[sess.sid])
      appNow.askTo(sess.sid, prompt)
    })()
    clearTimer(hardRef)
    hardRef.current = setTimeout(() => {
      hardRef.current = undefined
      const cur = useBoardStore.getState()
      if (!cur.agentBusy || watchRef.current !== busyWatch) return
      watchRef.current = null
      // P2-C：生成意图的硬超时由 store 的同一口径收尾（提示 bd.gen.partial / bd.gen.none），
      // 这里只负责解除 busy —— 两句话都说一遍等于把同一个失败报两次。
      if (cur.generation) {
        cur.finishGeneration('timeout')
        cur.setAgentBusy(false)
        return
      }
      cur.setAgentBusy(false)
      cur.setAgentNote(i18nT('bd.ask.noPublish'))
      cur.setAskOpen(true)
      useAppStore.getState().showToast(i18nT('bd.ask.noPublish'), 'error')
    }, ASK_HARD_TIMEOUT_MS)
  }

  const submit = (): void => submitInstruction(input)

  /** 生成意图的失败码 → 用户能看懂的一句话（不许静默，也不许只说"失败了"）。 */
  const genErrorText = (code: GenerationErrorCode): string => {
    switch (code) {
      case 'need-source': return t('bd.gen.needSource')
      case 'no-version': return t('bd.gen.noVersion')
      case 'self-reference': return t('bd.gen.selfRef')
      case 'busy': return t('bd.ask.busy')
      default: return t('bd.notLoaded')
    }
  }

  /**
   * 「生成 N 个风格」的唯一入口（契约 §1.2）。
   *
   * 顺序很重要：**先** startGeneration（校验源节点/基线版本、排好占位格），**再**提交
   * prompt。反过来的话，prompt 已经发出去、意图却被拒（没选中/没版本），模型会照样
   * 发布版本，而画布上没有任何东西接住它们。
   */
  const runGeneration = (): void => {
    const b = useBoardStore.getState()
    const r = b.startGeneration({ count: genCount, brief: input })
    if (!r.ok) {
      useAppStore.getState().showToast(genErrorText(r.error), 'error')
      return
    }
    submitInstruction(input, { generation: r.intent })
  }

  /**
   * 页面工具条「评论」的自动提交：评论正文 + 当前选区 → 与手打 Ask 同一条管线。
   *
   * prompt 前缀必须说清"这是一条针对选中区域的评论"：模型看不到宿主的面板，也看不到
   * 用户点的是哪一块 —— selector / tag / 源码位置 / 区域文案就是评论对象本身。
   */
  const submitText = (text: string, draft?: BoardAskDraft): void => {
    const body = text.trim()
    if (!body) return
    const sel = draft?.selection
    const where = [
      sel?.selector ? `selector: ${sel.selector}` : '',
      sel?.tag ? `tag: ${sel.tag}` : '',
      draft?.artifactId
        ? `${i18nT('bd.ask.comment.artifact')}: ${draft.artifactId}${draft.version ? ` v${draft.version}` : ''}`
        : '',
      sel?.dataSrc ? `${i18nT('bd.ask.comment.source')}: ${sel.dataSrc}` : '',
    ].filter(Boolean).join(' · ')
    const areaText = String(sel?.elementText ?? '').replace(/\s+/g, ' ').trim().slice(0, 80)
    const instruction = [
      `${i18nT('bd.ask.comment.prefix')}${where ? `（${where}）` : ''}`,
      areaText ? `${i18nT('bd.ask.comment.areaText')}: ${areaText}` : '',
      body,
    ].filter(Boolean).join('\n')
    // 带了目标（selector/tag/源码）就是一条有对象的请求：没有 Board 文档也照发。
    submitInstruction(instruction, { allowNoBoard: !!where, ...(draft?.artifactId ? { artifactId: draft.artifactId } : {}) })
  }

  /**
   * 页面工具条 Ask composer 的**隐藏提交**：正文 + 这次作用在哪个产物的哪一版 + 选区身份。
   *
   * 与评论同一条 submitInstruction 管线，但语义不同：这是"请你改这块"的要求，不是对某块
   * 区域下的评论 —— 所以前缀单独一套文案（模型对两种话的理解不一样）。没有选区也允许
   * （整块页面是合法目标）；带了目标就不要求先加载 Board 文档：产物标签里压根没有板。
   *
   * 这里**不**碰 askOpen：输入框是页面内那张浮层（已经关了），宿主的顶部输入条不出现。
   */
  const submitPageAsk = (text: string, draft?: BoardAskDraft): void => {
    const body = text.trim()
    if (!body) return
    const sel = draft?.selection
    const where = [
      sel?.selector ? `selector: ${sel.selector}` : '',
      sel?.tag ? `tag: ${sel.tag}` : '',
      draft?.artifactId
        ? `${i18nT('bd.ask.comment.artifact')}: ${draft.artifactId}${draft.version ? ` v${draft.version}` : ''}`
        : '',
      sel?.dataSrc ? `${i18nT('bd.ask.comment.source')}: ${sel.dataSrc}` : '',
    ].filter(Boolean).join(' · ')
    const areaText = String(sel?.elementText ?? '').replace(/\s+/g, ' ').trim().slice(0, 80)
    const instruction = [
      `${where ? i18nT('bd.ask.page.prefix') : i18nT('bd.ask.page.prefixAll')}${where ? `（${where}）` : ''}`,
      areaText ? `${i18nT('bd.ask.comment.areaText')}: ${areaText}` : '',
      body,
    ].filter(Boolean).join('\n')
    submitInstruction(instruction, { allowNoBoard: !!where, ...(draft?.artifactId ? { artifactId: draft.artifactId } : {}) })
  }

  // 页面工具条「评论」→ 自动提交（Phase 5 收口）。草稿由 store 的 design_action handler
  // 写进 useBoardStore，这里消费一次就清空：`at` 是去重键（effect 重跑 / StrictMode
  // 双调用都不许发两条）。busy 时**排队**而不是丢弃 —— 上一轮没跑完就再发一条会把
  // 收尾信号搅在一起。
  //
  // `kind` 分流：comment = 评论（带"评论"前缀）；ask = 页面内 Ask composer 的要求。
  // 两条都走 submitInstruction，所以 run / 提案 / 失败 toast 的行为完全一致。
  const askDraft = useBoardStore((s) => s.boardAskDraft)
  const draftAtRef = useRef(0)
  // 评论的目标（selector/tag）：产物标签里的 Ask 没有 Board 选区，chip 若退回"整块 Board"
  // 就是在骗人 —— 用户明明对着 h1 写的评论。这里把页面那条 design_action 带过来的
  // 目标留在本地，只用于 chip 与 scope 的回显。
  const [commentTarget, setCommentTarget] = useState<{ selector?: string; tag?: string; count?: number } | null>(null)
  useEffect(() => {
    if (!askDraft || askDraft.at <= draftAtRef.current) return
    if (askDraft.autoSubmit && busy) return
    draftAtRef.current = askDraft.at
    useBoardStore.getState().setBoardAskDraft(undefined)
    const sel = askDraft.selection
    if (sel && (sel.selector || sel.tag)) {
      setCommentTarget({ selector: sel.selector, tag: sel.tag, count: sel.count || 1 })
    }
    if (askDraft.autoSubmit) {
      if (askDraft.kind === 'ask') submitPageAsk(askDraft.text, askDraft)
      else submitText(askDraft.text, askDraft)
    } else setInput(askDraft.text)
    // submitText / submitInstruction 每帧都是新函数（读的是这一帧的 busy/refs）：
    // 去重靠 draftAtRef，不靠依赖数组的稳定性。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [askDraft, busy])

  if (!open) return null

  // chip 文案：评论带来的页面选区 → 「已选 N 个页面元素 · selector」；ArtifactNode 显示
  // 「Artifact vN」，普通元素显示 BoardElement，未选中显示整块板。
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const picked = selection.map((id) => byId.get(id)).filter((n) => !!n)
  const artifactNodes = picked.filter((n) => n && isArtifactNode(n))
  // 生成意图的源节点：**恰好**一个 artifact 节点（契约 §1.2）。多选/混选一律不给入口。
  const genSource = picked.length === 1 && picked[0] && isArtifactNode(picked[0]) ? picked[0] : null
  const commentChip = commentTarget
    ? `${t('bd.ask.selectedHtml').replace('{n}', String(commentTarget.count || 1))}${
      commentTarget.selector || commentTarget.tag ? ` · ${commentTarget.selector || commentTarget.tag}` : ''
    }`
    : ''
  const chip = htmlRefs.length
    ? t('bd.ask.selectedHtml').replace('{n}', String(htmlRefs.length))
    : commentChip
      ? commentChip
      : artifactNodes.length && artifactNodes.length === picked.length
        ? t('bd.ask.selectedArtifact')
            .replace('{n}', String(artifactNodes.length))
            .replace('{version}', artifactNodes.map((n) => {
              if (!isArtifactNode(n!)) return ''
              const v = n.artifact.version || latestVersionOf(useAppStore.getState().artifacts.items, n.artifact.artifactId)
              return v ? `v${v}` : ''
            }).join(' / '))
        : picked.length
          ? t('bd.ask.selectedElement').replace('{n}', String(picked.length))
          : t('bd.ask.scopeAll')
  // 提案摘要：生效条数 + 变更节点/连线/标题 + 跳过的条数（全量原因在 title 里）。
  const summary = proposal
    ? [
        t('bd.ask.proposal.applied').replace('{n}', String(proposal.applied)),
        ...(proposal.changed.nodes ? [t('bd.ask.proposal.nodes').replace('{n}', String(proposal.changed.nodes))] : []),
        ...(proposal.changed.edges ? [t('bd.ask.proposal.edges').replace('{n}', String(proposal.changed.edges))] : []),
        ...(proposal.changed.title ? [t('bd.ask.proposal.titleChange')] : []),
        ...(proposal.skipped.length ? [t('bd.ask.proposal.skipped').replace('{n}', String(proposal.skipped.length))] : []),
      ].join(' · ')
    : ''

  const scope = htmlRefs.length || commentChip
    ? 'html_element'
    : artifactNodes.length && artifactNodes.length === picked.length
      ? 'artifact'
      : picked.length
        ? 'element'
        : 'board'

  // P1-C1：Ask 条非模态（不抢键），但它压住原生视图时就点不动了 —— 几何上算遮挡。
  return (
    <div
      ref={panelRef}
      className={`wb-ask board-ask${dock ? ' is-dock' : ''}`}
      role="dialog"
      aria-label={t('bd.ask')}
      data-board-ask-panel="1"
      data-board-occluder="1"
      style={dock ? { position: 'static', width: 'auto', margin: '8px 12px', transform: 'none', flex: '0 0 auto' } : undefined}
    >
      <div className="wb-ask-top">
        <span className="wb-ask-chip" title={chip} data-board-ask-chip={scope}>
          <SparkleIcon size={12} />
          {chip}
        </span>
        <span className="wb-ask-spacer" />
        {generation ? (
          // 生成意图跑着的时候，状态条说的是**进度**（已落位 N/M），并给「取消生成」。
          // 取消只清临时态：已落位的节点是文档内容，一条都不回收。
          <span
            className="wb-ask-busy is-gen"
            data-board-gen-state="1"
            data-board-gen-done={generation.landed.length}
            data-board-gen-count={generation.count}
          >
            <span className="wb-pulse" aria-hidden="true" />
            {t('bd.gen.pending')
              .replace('{done}', String(generation.landed.length))
              .replace('{total}', String(generation.count))}
            <button
              type="button"
              className="wb-ask-gen-cancel"
              data-board-gen-cancel="1"
              title={t('bd.gen.cancel')}
              aria-label={t('bd.gen.cancel')}
              onClick={() => useBoardStore.getState().cancelGeneration()}
            >
              {t('bd.gen.cancel')}
            </button>
          </span>
        ) : busy ? (
          <span className="wb-ask-busy">
            <span className="wb-pulse" aria-hidden="true" />
            {t('bd.ask.busy')}
          </span>
        ) : null}
        {/* busy 时关闭按钮仍在：Agent 卡住也要能收条子（P1-5）。 */}
        <button
          type="button"
          className="wb-ico-btn"
          data-board-ask-close="1"
          title={t('bd.ask.close')}
          aria-label={t('bd.ask.close')}
          onClick={() => useBoardStore.getState().setAskOpen(false)}
        >
          ✕
        </button>
      </div>

      <div className="wb-ask-row">
        <textarea
          ref={inputRef}
          className="wb-ask-input"
          rows={2}
          value={input}
          placeholder={t('bd.ask.placeholder')}
          spellCheck={false}
          onChange={(e) => setInput(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && !e.shiftKey) {
              e.preventDefault()
              submit()
            }
            if (e.key === 'Escape') {
              e.preventDefault()
              useBoardStore.getState().setAskOpen(false)
            }
          }}
        />
        {/* 生成 N 个风格（P2-C）：紧凑控件，默认 3。入口只有这里 —— 画布上没有第二个。 */}
        <div className="wb-ask-gen" data-board-gen-control="1">
          <button
            type="button"
            className="wb-ask-gen-run"
            data-board-gen-run="1"
            title={genSource ? t('bd.gen.hint') : t('bd.gen.needSource')}
            aria-label={t('bd.gen.run').replace('{n}', String(genCount))}
            disabled={!genSource || busy || !!generation}
            onClick={runGeneration}
          >
            <SparkleIcon size={13} />
            {t('bd.gen.run').replace('{n}', String(genCount))}
          </button>
          <span className="wb-ask-gen-counts" role="group" aria-label={t('bd.gen.count')}>
            {GEN_COUNTS.map((n) => (
              <button
                key={n}
                type="button"
                className={`wb-ask-gen-count${n === genCount ? ' on' : ''}`}
                data-board-gen-count={n}
                aria-pressed={n === genCount}
                disabled={busy || !!generation}
                onClick={() => setGenCount(clampGenCount(n))}
              >
                {n}
              </button>
            ))}
          </span>
        </div>
        <button
          type="button"
          className="wb-ask-send"
          title={t('bd.ask.send')}
          aria-label={t('bd.ask.send')}
          data-board-ask-send="1"
          disabled={busy || !input.trim()}
          onClick={submit}
        >
          <SparkleIcon size={15} />
        </button>
      </div>

      {/* 提案条（P0-3）：模型只提了案、还没落地。应用前画布/磁盘都不变，所以这里
          只给「应用 / 取消」；工具拒绝时只显示原因，不给可点的应用。 */}
      {proposal ? (
        <div
          className={`bd-prop${proposal.ok ? '' : ' is-failed'}`}
          data-board-proposal="1"
          data-board-proposal-ok={proposal.ok ? '1' : '0'}
          data-board-proposal-applied={proposal.applied}
          data-board-proposal-skipped={proposal.skipped.length}
          role="group"
          aria-label={proposal.ok ? t('bd.ask.proposal.title') : t('bd.ask.proposal.failed')}
        >
          <div className="bd-prop-head">
            <span className="bd-prop-title">{proposal.ok ? t('bd.ask.proposal.title') : t('bd.ask.proposal.failed')}</span>
            {proposal.ok ? (
              <span className="bd-prop-sum" title={proposal.skipped.join('\n')}>{summary}</span>
            ) : null}
          </div>
          {proposal.ok ? null : (
            <div className="bd-prop-why">{proposal.message || t('bd.ask.proposal.noOps')}</div>
          )}
          <div className="bd-prop-actions">
            {proposal.ok ? (
              <button
                type="button"
                className="bd-prop-btn is-primary"
                data-board-proposal-apply="1"
                onClick={applyProposal}
              >
                {t('bd.ask.proposal.apply')}
              </button>
            ) : null}
            <button
              type="button"
              className="bd-prop-btn"
              data-board-proposal-cancel="1"
              onClick={cancelProposal}
            >
              {t('bd.ask.proposal.cancel')}
            </button>
          </div>
        </div>
      ) : undoable ? (
        <div className="bd-prop is-done" data-board-proposal-done="1" role="status">
          <div className="bd-prop-head">
            <span className="bd-prop-title">{t('bd.ask.proposal.appliedNote').replace('{n}', String(undoable.applied))}</span>
          </div>
          <div className="bd-prop-actions">
            <button
              type="button"
              className="bd-prop-btn"
              data-board-proposal-undo="1"
              onClick={undoProposal}
            >
              {t('bd.ask.proposal.undo')}
            </button>
          </div>
        </div>
      ) : null}

      {note ? <div className="wb-ask-note">{note}</div> : null}

      <div className="wb-ask-foot">
        <span><kbd>Enter</kbd> {t('bd.ask.send')}</span>
        <span><kbd>Shift</kbd>+<kbd>Enter</kbd> {t('bd.ask.newline')}</span>
        <span><kbd>Esc</kbd> {t('bd.ask.close')}</span>
      </div>
    </div>
  )
}
