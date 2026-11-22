// Board 的状态（Design Workbench Phase 2A）：画布文档 / 视口 / 选区 / 历史 / 持久化。
//
// 为什么不复用 useWhiteboardStore（计划 §4.2 的结论）：
//   · 白板是 Slice 1 的兼容文档（whiteboard.json，只有 elements/arrows）；
//   · Board 是 Workbench 的文档（board.json，nodes = artifact|element + edges）。
// 两者共享**渲染组件与几何函数**，但状态机各有一份：白板的 open/save 语义已经过原生
// e2e 验收，把它改成双文档只会把稳定链路重新打开。
//
// 三条约束（与白板一致，照抄理由）：
//   ① 异步回包必须过文档令牌：打开 B 时 A 的迟到回包不许落地（防串号）；
//   ② 视口是屏幕概念（x/y 屏幕像素、k 缩放），节点是世界坐标，两者不混；
//   ③ Board 是右栏里的一个「整页形态」，不是新标签（标签持久化一行都不碰）。
import { create } from 'zustand'
import { t as i18nT } from '../i18n'
import { useAppStore } from './useAppStore'
import { useWhiteboardStore } from './useWhiteboardStore'
import { getTransport } from '../transport'
import { setBoardOpenHandler, setBoardPublishedHandler, type BoardOpenRequest } from '../lib/boardBridge'
import type { ArtifactBoardGetReply } from '../transport/types'
import {
  boardFromWire,
  boardToWire,
  coverKeyFor,
  emptyBoard,
  isArtifactNode,
  isFollowLatest,
  latestVersionOf,
  resolvedArtifactVersion,
  type BoardDoc,
  type ArtifactNode,
  type BoardElement,
  type BoardFrame,
  type BoardNode,
  type BoardViewport,
} from '../lib/board'
import { applyBoardOps, type BoardElementOp, type BoardOp, type BoardOpsResult } from '../lib/boardOps'
import { artifactSrcPath } from '../lib/artifactTab'
import {
  clampZoom,
  DEFAULT_SIZES,
  DEFAULT_VIEWPORT,
  fitViewport,
  newElementId,
  WB_HEAD_H,
  zoomViewportAt,
} from '../lib/whiteboard'

/** 历史深度：BoardDoc 是纯数据快照（上限 4 MiB，实际几十 KB），60 步足够。 */
const HISTORY_MAX = 60
/** artifact 发布比本地写盘重得多：合并 1.2s 内的连续编辑，避免一次拖动发几十版。 */
const ARTIFACT_SAVE_DEBOUNCE = 1200
/**
 * Ask 的硬兜底窗口（与组件里的 90s 超时同一口径）：纯工具轮/会话切换可能永远等不到
 * 收尾事件，到点必须自己解除 busy 并说清「没有发布」—— 卡在 busy 比失败更糟。
 */
const AGENT_BUSY_TIMEOUT = 120_000
let agentBusyTimer: ReturnType<typeof setTimeout> | undefined

/** 解除 busy 并清掉兜底定时器（published / 收尾 / 关闭都走它，避免定时器泄漏）。 */
function clearAgentBusy(extra: Partial<BoardState> = {}): void {
  if (agentBusyTimer) {
    clearTimeout(agentBusyTimer)
    agentBusyTimer = undefined
  }
  useBoardStore.setState({ agentBusy: false, ...extra })
}

export interface BoardSource {
  workspace: string
  artifactId: string
  version: number
  entry: string
  title?: string
  srcPath: string
}

/**
 * 一条待自动提交的 Ask（页面工具条的「评论」走它，与手打 Ask 同一条 submit 管线）。
 *
 * `text` 是评论正文（用户原话）；`selection` 是评论对象 —— 产物标签里的 Ask 没有 Board
 * 文档，selector/tag/源码位置只能由页面侧那条 design_action 带过来。
 */
export interface BoardAskDraft {
  text: string
  /** true = 到点直接提交（评论）；false = 只把文字填进输入框，等人按发送。 */
  autoSubmit: boolean
  /** 去重键（毫秒时间戳）：同一条草稿只消费一次。 */
  at: number
  selection?: {
    selector?: string
    tag?: string
    dataSrc?: string
    count?: number
    /** 页面侧元素可见文案（comment 的 elementText）：帮助模型认出"这个区域是哪个"。 */
    elementText?: string
  }
  /** 评论针对的产物（prompt 里说明改哪一份的哪一版）。 */
  artifactId?: string
  version?: number
}

export interface BoardState {
  open: boolean
  /** 打开来源：undefined = 还没有任何 Board（整页不渲染）。 */
  source?: BoardSource
  board: BoardDoc
  viewport: BoardViewport
  /** 选中的 BoardNode id（含 ArtifactNode）。 */
  selection: string[]
  /** 双击进过哪个 ArtifactNode：Board 收起后右栏用它显示「返回白板」。 */
  focusedNodeId?: string
  /** 文档真的从 board.json 落地过。保存闸门只认它 —— 加载中的空骨架不是用户的板。 */
  ready: boolean
  loading: boolean
  /** 有未发布的本地修改。close/save 只看它，避免「打开就保存」刷版本。 */
  dirty: boolean
  saving: boolean
  error: string
  /** 保存撞上 VERSION_CONFLICT：本地编辑保留，等用户显式选择「加载最新版」。 */
  conflict: boolean
  conflictVersion?: number
  /** 软提示（不挡操作）：例如产物发布了新版本但本地有未保存修改。 */
  note: string
  version?: number
  versionId?: string
  /** ArtifactNode 封面：`${artifactId}@${version}` → dataUrl。取不到就留占位。 */
  covers: Record<string, string>
  past: BoardDoc[]
  future: BoardDoc[]
  /** 画布可视区尺寸（fit / 以中心缩放要用；由 Canvas 的 ResizeObserver 写入）。 */
  size: { w: number; h: number }
  /** 首次打开且文档没有 viewport 时自动适配一次；之后尊重用户自己的视口。 */
  needFit: boolean

  /** Ask 输入条是否展开（Board 整页里的一个浮层，不是新标签）。 */
  askOpen: boolean
  /** Agent 正在按这次 Ask 修改：输入条显示 busy、发送按钮置灰。 */
  agentBusy: boolean
  /** Ask 的收尾提示（没有发布/没有可应用修改/失败原因）：不许静默。 */
  agentNote: string
  /**
   * 待自动提交的一条 Ask（页面工具条的「评论」入口写、BoardAsk 读）。
   *
   * 为什么要过 store 而不是直接调 BoardAsk：评论是**预览页**发起的（design_action
   * comment），而输入条是宿主的另一个组件树；中间没有 prop 通路。`at` 是去重键 ——
   * 同一条评论只能自动提交一次（effect 重跑、StrictMode 双调用都不许发两条）。
   * `selection` 带着评论对象（selector/tag/源码位置）：产物标签没有 Board 文档，
   * prompt 里的选区上下文只能从这儿来。
   */
  boardAskDraft?: BoardAskDraft

  openArtifact: (req: BoardOpenRequest) => Promise<void>
  /** 重载服务端最新版。`discard` = 用户显式确认丢弃本地修改（冲突解决按钮）。 */
  reloadArtifact: (opts?: { discard?: boolean }) => Promise<void>
  resolveConflict: () => Promise<void>
  saveArtifactNow: () => Promise<void>
  closeBoard: () => void
  /** FocusView → Board：把整页还给画布（右栏最大化）。 */
  returnToBoard: () => void
  /**
   * 双击 ArtifactNode：进现有产物标签（Phase 2A 的 FocusView），Board 页让位。
   *
   * version=0（follow latest）时**先解析 latest 再打开**（见实现）：`artifact:<id>` 这条
   * srcPath 本来就是"跟随最新"，但预览宿主需要具体版本号；解析不出来（产物已删/列表没拉
   * 且 bridge 也查不到）就留在 Board 上给错误，绝不打开一个空白页。
   */
  focusNode: (nodeId: string, opts?: { design?: boolean }) => void

  setAskOpen: (open: boolean) => void
  /** 排一条待自动提交的 Ask（评论）；BoardAsk 消费后必须调 `setBoardAskDraft(undefined)` 清空。 */
  setBoardAskDraft: (draft: BoardAskDraft | undefined) => void
  /** 置 busy 会同时装一个硬兜底定时器（见 AGENT_BUSY_TIMEOUT）。 */
  setAgentBusy: (busy: boolean) => void
  setAgentNote: (note: string) => void

  /** 拖动热路径：不记历史、不落盘（pointerup 时由 endGesture 合并成一条）。 */
  moveNode: (id: string, x: number, y: number) => void
  /**
   * 缩放热路径：与 moveNode 同一条纪律（不记历史、不落盘），只是整块 rect 一起改。
   * 尺寸合法性由调用方保证（手柄按节点类型夹最小值），这里只挡 NaN / 非正尺寸。
   */
  setNodeFrame: (id: string, frame: BoardFrame) => void
  /** 方向键微移：同一次连按（600ms 内）合并成一条历史，松手不再额外落一条。 */
  nudge: (dx: number, dy: number) => void
  beginGesture: () => void
  endGesture: () => void
  select: (id: string | null, additive?: boolean) => void
  setSelection: (ids: string[]) => void
  clearSelection: () => void

  setViewport: (vp: BoardViewport) => void
  setSize: (size: { w: number; h: number }) => void
  zoomAtScreen: (anchor: { x: number; y: number }, k: number) => void
  zoomTo: (k: number) => void
  fitToView: () => void
  /** 空态入口：在当前视口中心建一张卡片（内容编辑留给 Phase 3）。 */
  addCard: (at: { x: number; y: number }) => string
  /**
   * 把一个产物按**固定版本**放上板（空态/工具条的「从产物添加」）。
   *
   * 只接受 version > 0：菜单里的「并排添加」是"把这一版也放上板对照"，加一个 0
   * 会得到两张都跟着最新跑的卡，对照就没意义了。要 follow latest 就加完再切换。
   */
  addArtifactNode: (ref: { artifactId: string; version: number; entry: string }, at: { x: number; y: number }) => string
  /** 删除节点并连带删除相关连线；返回实际删除的节点数。 */
  removeNodes: (ids: string[]) => number
  undo: () => void
  redo: () => void
  /**
   * 统一写入口（Phase 3，计划 §5.4）：BoardOp / BoardElementOp 走纯函数 `applyBoardOps`，
   * **有 op 真的生效**才进历史 / 标脏 / 排保存。
   *
   * design 改稿不在这里（它要打 bridge、要回执版本），走 lib/editAdapter.ts 的
   * `applyEditOps` —— 那个入口在 design 成功后会回调 `updateArtifactNodeVersion`。
   */
  applyOps: (ops: (BoardOp | BoardElementOp)[]) => BoardOpsResult
  /**
   * 设计改稿发布新版本后，把 ArtifactNode 钉住的版本前移（计划 §5.3）。
   *
   * 只改匹配节点的 `artifact.version`，**不动布局/选区/历史**：用户眼前的板不该因为
   * 一次改稿而跳一下。版本只进不退，且**跟随最新的节点一律不动**（见实现）：
   * 把它写成具体版本等于悄悄把用户选的 follow latest 改成 pin。
   */
  updateArtifactNodeVersion: (nodeId: string, version: number) => void

  /**
   * 从 Board 自己的历史版本恢复（P0-4 的 BoardVersion 时间线）。
   *
   * 语义：读**旧 board 文档** → 应用回当前 store（进历史、标脏）→ 走既有 save 流程
   * 发布成**新版本**。绝不原地改旧版（那会丢当前历史），也不改当前 store 的 source
   * 版本号（Board 的身份没变，变的只是内容）。
   *
   * 有未保存修改时**不**在这里自作主张：调用方（历史 popover）先问用户 保存/放弃/取消，
   * 再决定调用前要不要先 save。返回 `{ok, error}` 供 UI 贴原因。
   */
  restoreVersion: (version: number) => Promise<{ ok: boolean; error?: string; version?: number }>

  /** 取一个 ArtifactNode 的封面（缓存到 covers；失败保留占位，不重试）。 */
  loadCover: (artifactId: string, version: number) => Promise<void>
}

// —— 文档令牌（不放进 state：它只决定回包能不能落地，不该触发重渲）——
let docSeq = 0
/** 已落地文档的身份（`artifactId@seq`）：定时器捕获它，fire 时对不上就丢弃。 */
let docToken = ''
let saveTimer: ReturnType<typeof setTimeout> | undefined
let saveQueued = false
let gestureBase: BoardDoc | null = null
/** 方向键微移的合并窗口：连按（长按重复）合并成一条历史，与白板同一条手感。 */
let lastNudgeAt = 0
const NUDGE_MERGE_MS = 600

/** 在途/失败的封面请求：同一个 (id,version) 不重复打 IPC，失败也不无限重试。 */
const coverInflight = new Set<string>()
const coverFailed = new Set<string>()

// 封面键的唯一实现搬到 board.ts（coverKeyFor）：它必须用 **effective version**，
// 而 effective 的解析（0 → latest）也在那边。这里只保留一个本地别名，免得调用点
// 各写一遍 `${id}@${v}` 把 follow latest 缓存成 `id@0`。
const coverKey = coverKeyFor

function errText(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

/** 开始一份新文档：作废在途请求与上一块板的定时器，返回本次世代号。 */
function beginDoc(): number {
  docSeq++
  docToken = ''
  if (saveTimer) {
    clearTimeout(saveTimer)
    saveTimer = undefined
  }
  saveQueued = false
  return docSeq
}

function clampVp(vp: BoardViewport): BoardViewport {
  return {
    x: Number.isFinite(vp.x) ? vp.x : 0,
    y: Number.isFinite(vp.y) ? vp.y : 0,
    k: clampZoom(vp.k),
  }
}

function nodeRect(n: BoardNode): { x: number; y: number; w: number; h: number } {
  return isArtifactNode(n) ? n.frame : { x: n.x, y: n.y, w: n.w, h: n.h }
}

/** Board 的世界包围盒：节点 + 板头（标题块）。空板只剩板头，fit 不会算出 0×0。 */
function boardBounds(board: BoardDoc): { x: number; y: number; w: number; h: number } {
  const rects = board.nodes.map(nodeRect)
  rects.push({ x: 0, y: 0, w: 560, h: WB_HEAD_H })
  let x1 = Infinity
  let y1 = Infinity
  let x2 = -Infinity
  let y2 = -Infinity
  for (const r of rects) {
    x1 = Math.min(x1, r.x)
    y1 = Math.min(y1, r.y)
    x2 = Math.max(x2, r.x + r.w)
    y2 = Math.max(y2, r.y + r.h)
  }
  if (!Number.isFinite(x1)) return { x: 0, y: 0, w: 1, h: 1 }
  return { x: x1, y: y1, w: Math.max(1, x2 - x1), h: Math.max(1, y2 - y1) }
}

/**
 * 内容指纹（**不含 viewport**）：reload 时用它判断「服务端那份和眼前这份是不是同一份」。
 * 一样就不清历史 —— 那两步撤销的是同一份文档，清掉纯属丢用户的东西。
 */
function contentKey(board: BoardDoc): string {
  return JSON.stringify({
    title: board.title,
    subtitle: board.subtitle ?? '',
    nodes: boardToWire(board).nodes,
    edges: board.edges,
  })
}

/** 丢掉某个产物所有版本的封面缓存（发布后旧图不能再挂在新版本上）。 */
function dropCovers(artifactId: string): Record<string, string> {
  const prefix = `${artifactId}@`
  const out: Record<string, string> = {}
  for (const [k, v] of Object.entries(useBoardStore.getState().covers)) {
    if (!k.startsWith(prefix)) out[k] = v
  }
  for (const k of [...coverFailed]) {
    if (k.startsWith(prefix)) coverFailed.delete(k)
  }
  return out
}

function pruneSelection(board: BoardDoc, ids: string[]): string[] {
  return ids.filter((id) => board.nodes.some((n) => n.id === id))
}

/**
 * 排一次 artifact 保存。
 *
 * 只有 `artifact=true`（内容真的变了）才排：视口平移/缩放不发布新版本，否则拖一次
 * 画布就是几十个版本。视口仍然会跟着下一次内容保存一起写进 board.json。
 */
function scheduleSave(artifact = false): void {
  if (!artifact) return
  const s = useBoardStore.getState()
  const src = s.source
  // 没落地（loading / get 失败）时排保存，等于把空骨架写成新版本（P0-1 同款闸门）。
  if (!src || !s.ready || s.loading || s.conflict || !docToken) return
  // 上一次保存失败的 error 属于旧内容：用户又改了就该允许重试。冲突除外。
  if (s.error && !s.conflict) useBoardStore.setState({ error: '' })
  const token = docToken
  if (saveTimer) clearTimeout(saveTimer)
  saveTimer = setTimeout(() => {
    saveTimer = undefined
    const cur = useBoardStore.getState()
    if (docToken !== token || cur.source?.artifactId !== src.artifactId) return
    if (!cur.ready || cur.loading || cur.error || cur.conflict || !cur.dirty) return
    void cur.saveArtifactNow()
  }, ARTIFACT_SAVE_DEBOUNCE)
}

export const useBoardStore = create<BoardState>((set, get) => {
  /**
   * 唯一的「写入板 + 记历史」入口（内部用）。
   * 拖动热路径不走这里（moveNode），否则一次拖动会进 60 条历史。
   */
  const commitBoard = (board: BoardDoc, extra: Partial<BoardState> = {}): void => {
    const s = get()
    set({
      board,
      past: [...s.past, s.board].slice(-HISTORY_MAX),
      future: [],
      selection: pruneSelection(board, s.selection),
      dirty: true,
      note: '',
      ...extra,
    })
    scheduleSave(true)
  }

  return {
    open: false,
    board: emptyBoard(),
    viewport: { ...DEFAULT_VIEWPORT },
    selection: [],
    ready: false,
    loading: false,
    dirty: false,
    saving: false,
    error: '',
    conflict: false,
    note: '',
    covers: {},
    past: [],
    future: [],
    size: { w: 0, h: 0 },
    needFit: false,
    askOpen: false,
    agentBusy: false,
    agentNote: '',

    openArtifact: async (req) => {
      const seq = beginDoc()
      // Board 与白板都是右栏整页：打开一个，另一个必须让位（否则两块页面抢同一块画布）。
      useWhiteboardStore.getState().closeWhiteboard()
      // 换板 = 旧映射作废（nodeId 只在它自己那块板上唯一）。
      useAppStore.getState().clearBoardFocus()
      clearAgentBusy()
      set({
        open: true,
        source: { ...req },
        // 关键：await 之前清空。否则加载期间上一块板的节点仍然可点、可拖、可双击。
        board: emptyBoard(),
        viewport: { ...DEFAULT_VIEWPORT },
        selection: [],
        focusedNodeId: undefined,
        ready: false,
        loading: true,
        dirty: false,
        saving: false,
        error: '',
        conflict: false,
        conflictVersion: undefined,
        note: '',
        past: [],
        future: [],
        needFit: false,
        version: req.version > 0 ? req.version : undefined,
        versionId: undefined,
      })
      useAppStore.getState().setRightMaximized(true)

      let r: ArtifactBoardGetReply
      try {
        r = await getTransport().artifactBoardGet({
          workspace: req.workspace,
          id: req.artifactId,
          ...(req.version > 0 ? { version: req.version } : {}),
        })
      } catch (e) {
        if (seq !== docSeq) return
        set({ loading: false, error: i18nT('bd.loadFail').replace('{err}', errText(e)) })
        return
      }
      // 回包到达时文档已经换了（open B / close）：不许把 A 的板写到 B 上。
      if (seq !== docSeq) return
      if (!r.ok || !r.board) {
        set({ loading: false, error: i18nT('bd.loadFail').replace('{err}', r.error ?? '') })
        return
      }
      const board = boardFromWire(r.board)
      if (!board) {
        // 坏文档 fail closed：画半块板比"文档损坏"更糟（用户会以为内容丢了）。
        set({ loading: false, error: i18nT('bd.badBoard') })
        return
      }
      docToken = `${req.artifactId}@${seq}`
      const savedViewport = board.viewport
      set({
        board,
        viewport: savedViewport ? clampVp(savedViewport) : { ...DEFAULT_VIEWPORT },
        ready: true,
        loading: false,
        dirty: false,
        error: '',
        conflict: false,
        conflictVersion: undefined,
        version: r.version ?? req.version,
        ...(r.versionId ? { versionId: r.versionId } : {}),
        selection: [],
        needFit: !savedViewport,
      })
    },

    reloadArtifact: async (opts) => {
      const src = get().source
      if (!src) return
      const seq = docSeq
      const prev = get()
      set({ loading: true, error: '' })
      let r: ArtifactBoardGetReply
      try {
        r = await getTransport().artifactBoardGet({ workspace: src.workspace, id: src.artifactId })
      } catch (e) {
        if (seq !== docSeq) return
        set({ loading: false, error: i18nT('bd.loadFail').replace('{err}', errText(e)) })
        return
      }
      if (seq !== docSeq || get().source?.artifactId !== src.artifactId) return
      if (!r.ok || !r.board) {
        set({ loading: false, error: i18nT('bd.loadFail').replace('{err}', r.error ?? '') })
        return
      }
      const board = boardFromWire(r.board)
      if (!board) {
        set({ loading: false, error: i18nT('bd.badBoard') })
        return
      }
      // 内容一致（自己的保存回声 / Agent 重写了同样内容）：不清历史，只对齐版本号。
      const same = contentKey(prev.board) === contentKey(board)
      set({
        board: same ? prev.board : board,
        // 视口是「用户上次看哪儿」：重载不跳位置，除非用户显式丢弃本地修改。
        viewport: opts?.discard === true && board.viewport ? clampVp(board.viewport) : prev.viewport,
        selection: same ? prev.selection : pruneSelection(board, prev.selection),
        ...(same && opts?.discard !== true ? {} : { past: [], future: [] }),
        ready: true,
        loading: false,
        dirty: false,
        saving: false,
        conflict: false,
        conflictVersion: undefined,
        version: r.version ?? prev.version,
        ...(r.versionId ? { versionId: r.versionId } : {}),
        error: '',
        note: '',
      })
    },

    resolveConflict: async () => {
      // 显式动作：用户点了「加载最新版（丢弃我的修改）」才走到这里。
      await get().reloadArtifact({ discard: true })
    },

    restoreVersion: async (version) => {
      const s = get()
      const src = s.source
      const v = Math.floor(Number(version) || 0)
      // 没有落地文档就没有"恢复"的对象（ready=false 时 board 只是占位骨架）。
      if (!src || !s.ready || s.loading) return { ok: false, error: i18nT('bd.history.notReady') }
      if (v <= 0) return { ok: false, error: i18nT('bd.history.badVersion') }
      const seq = docSeq
      let r: ArtifactBoardGetReply
      try {
        r = await getTransport().artifactBoardGet({ workspace: src.workspace, id: src.artifactId, version: v })
      } catch (e) {
        return { ok: false, error: errText(e) }
      }
      // 回包到达时换了板/关了页：不许把 A 的历史版本写到 B 上。
      if (seq !== docSeq || get().source?.artifactId !== src.artifactId) {
        return { ok: false, error: i18nT('bd.history.gone') }
      }
      if (!r.ok || !r.board) {
        // 版本被 GC / 这一版没有 board.json：如实说，别把当前板清空。
        return { ok: false, error: r.error ?? i18nT('bd.history.gone') }
      }
      const board = boardFromWire(r.board)
      if (!board) return { ok: false, error: i18nT('bd.badBoard') }
      const cur = get()
      // 恢复 = 一次新的编辑，不是"回到上一次失败的状态"：清掉旧的 error/conflict，
      // 否则 saveArtifactNow 的前置闸会把它挡住（用户点了恢复却什么都没发布）。
      // 若服务端确实已经前进，save 会照常回 VERSION_CONFLICT —— 那条路径更诚实。
      set({ error: '', conflict: false, conflictVersion: undefined })
      // 恢复的是**内容**（节点/连线/标题），不是"上次看到哪"：把视口也拨回旧版会把用户
      // 扔到一张可能早已不在意的位置。视口留当前值，节点位置照旧文档。
      commitBoard({ ...board, viewport: cur.viewport })
      // 显式落一次盘：走既有 save 流程发布成**新版本**（不是原地改旧版），历史不丢。
      // 不 await scheduleSave 的防抖：popover 关掉前就要看到新版本号。
      await get().saveArtifactNow()
      // 撞上在途保存时 saveArtifactNow 只是排队（saveQueued），回执里的版本号还是旧的。
      // 等它排空（≤1s）再报，否则 popover 刷新出来的列表里看不到"刚发布的那一版"。
      for (let i = 0; i < 20 && !get().error && (get().saving || get().dirty); i++) {
        await new Promise<void>((resolve) => setTimeout(resolve, 50))
      }
      const after = get()
      return after.error
        ? { ok: false, error: after.error }
        : { ok: true, version: after.version }
    },

    saveArtifactNow: async () => {
      const s = get()
      const src = s.source
      // 前置闸：没有来源 / 还没落地 / 有错误 / 冲突未解决 —— 一律不发保存。
      // 尤其 get 失败（ready=false）时 baseVersion 为空，CAS 挡不住，写出去就是用
      // 空骨架覆盖别人刚发布的板。
      if (!src || s.loading || !s.ready || s.error || s.conflict) return
      if (s.saving) {
        saveQueued = true
        return
      }
      const seq = docSeq
      const token = docToken
      const boardAtSave = s.board
      const viewportAtSave = s.viewport
      set({ saving: true, error: '' })
      try {
        const r = await getTransport().artifactBoardSave({
          workspace: src.workspace,
          id: src.artifactId,
          ...(s.version ? { baseVersion: s.version } : {}),
          // viewport 跟着文档走：下次打开回到用户离开的位置。
          board: boardToWire({ ...boardAtSave, viewport: viewportAtSave }) as unknown as Record<string, unknown>,
        })
        // 回包到达时文档已经换了（open B / close）：不许把 A 的版本号写到 B 上。
        if (seq !== docSeq || docToken !== token || get().source?.artifactId !== src.artifactId) return
        if (!r.ok) {
          if (r.code === 'VERSION_CONFLICT') {
            // 不自动 reload（P1-2）：那会静默抹掉本地编辑。保留板 + 冲突状态，
            // 由用户在状态条上显式选择「加载最新版（丢弃我的修改）」。
            saveQueued = false
            set({
              saving: false,
              conflict: true,
              conflictVersion: r.currentVersion,
              error: i18nT(r.currentVersion ? 'bd.conflict' : 'bd.conflictUnknown')
                .replace('{version}', String(r.currentVersion ?? '')),
            })
            return
          }
          set({ saving: false, error: i18nT('bd.saveFail').replace('{err}', r.error ?? '') })
          if (saveQueued) {
            saveQueued = false
            void get().saveArtifactNow()
          }
          return
        }
        const cur = get()
        // 保存回执里的 version 是唯一真值：内容没变时发布是幂等的（回同一个 version），
        // 所以不能假设 base+1，也不能让版本倒退。
        const nextVersion = Math.max(r.version ?? 0, src.version, cur.version ?? 0) || undefined
        set({
          saving: false,
          error: '',
          conflict: false,
          conflictVersion: undefined,
          // 保存期间又改了：保留 dirty，下一轮定时器会再发一版。
          dirty: cur.board === boardAtSave && cur.viewport === viewportAtSave ? false : cur.dirty,
          ...(nextVersion ? { version: nextVersion } : {}),
          ...(r.versionId ? { versionId: r.versionId } : {}),
        })
        if (saveQueued) {
          saveQueued = false
          void get().saveArtifactNow()
        }
      } catch (e) {
        if (seq !== docSeq || docToken !== token) return
        set({ saving: false, error: errText(e) })
        if (saveQueued) {
          saveQueued = false
          void get().saveArtifactNow()
        }
      }
    },

    closeBoard: () => {
      const s = get()
      // 只有真加载成功、有改动、且没有未解决错误才保存：get 失败时 ready=false，
      // 这里必须什么都不做 —— 那正是「空板写进新产物」的入口。
      if (s.source && s.ready && s.dirty && !s.error && !s.loading) void get().saveArtifactNow()
      // 关页即作废：在途 get/save 回包与定时器都不许再改 store。
      beginDoc()
      // FocusView 映射随板作废：留着会让旧标签的 DOM 选区继续被当成「这块板上的节点」。
      useAppStore.getState().clearBoardFocus()
      clearAgentBusy()
      set({
        open: false,
        saving: false,
        conflict: false,
        conflictVersion: undefined,
        focusedNodeId: undefined,
        askOpen: false,
        boardAskDraft: undefined,
        agentNote: '',
        note: '',
      })
    },

    returnToBoard: () => {
      const s = get()
      // 没有来源 = 从来没有一块板（或已关闭到无文档），返回一个空壳没有意义。
      if (!s.source) return
      // 回到画布 = 离开 FocusView：映射失效（画布上的选区由 BoardStore.selection 表达）。
      useAppStore.getState().clearBoardFocus()
      set({ open: true, focusedNodeId: undefined, error: '' })
      useAppStore.getState().setRightMaximized(true)
    },

    focusNode: (nodeId, opts) => {
      const s = get()
      const node = s.board.nodes.find((n) => n.id === nodeId)
      if (!node || !isArtifactNode(node)) return
      const ref = node.artifact
      const seq = docSeq
      const boardId = s.source?.artifactId ?? ''

      // 真正打开标签的那一步：此刻 effective 已经解析好（>0），不会开一个空白页。
      const start = (effective: number): void => {
        if (seq !== docSeq || !get().source) return
        // 先收起 Board 页：右栏要让位给产物标签（Phase 2A 的 FocusView = 现有 Artifact 标签）。
        set({ focusedNodeId: node.id, selection: [node.id], open: false, note: '', error: '' })
        // SelectionRef 接线（Phase 3 §5.5）：把「标签 srcPath → 板上节点」写进 App store。
        // 两个键都写：`@0` 的语义路径（follow latest = 没有版本键，发布后 rebase 会切到
        // 它）与解析后的 `@latest`（此刻实际打开的标签），两者指向同一个节点 —— 身份是
        // 节点，不是标签。没有 source 就不写（宁可没有映射，也不给一条 boardId 为空的
        // ref：那会让 Ask 指向一块不存在的板）。
        if (boardId) {
          useAppStore.getState().setBoardFocus({
            srcPaths: [
              artifactSrcPath(ref.artifactId, ref.version),
              artifactSrcPath(ref.artifactId, effective),
            ],
            boardId,
            nodeId: node.id,
          })
        }
        void useAppStore
          .getState()
          .openArtifactTab(ref.artifactId, { version: effective, entry: ref.entry })
          .then((res) => {
            if (res.ok) {
              if (!opts?.design) return
              // 「设计」直接进 Design Mode：等 openArtifactTab 把能力对象写进 store 后再开。
              // 刚建好的视图可能还没进池，前几次拿不到就短重试；能力为 none 时如实说原因，
              // 不把按钮点成"按下了但没反应"。
              const srcPath = artifactSrcPath(ref.artifactId, effective)
              const enable = (attempt = 0): void => {
                const d = useAppStore.getState().artifactDesign[srcPath]
                if (!d) {
                  if (attempt < 12) setTimeout(() => enable(attempt + 1), 80)
                  return
                }
                if (d.capability.mode === 'none' || d.capability.editable === false) {
                  useAppStore.getState().showToast(i18nT('bd.design.unsupported'), 'error')
                  return
                }
                if (d.wanted || d.enabled) return
                void useAppStore.getState().toggleArtifactDesign(srcPath)
              }
              setTimeout(() => enable(), 60)
              return
            }
            // 打开失败：回到 Board 并把原因贴上去 —— 不能把用户留在一块白页上。
            if (seq !== docSeq || !get().source) return
            useAppStore.getState().clearBoardFocus()
            set({
              open: true,
              focusedNodeId: undefined,
              error: i18nT('bd.focusFail').replace('{err}', res.error ?? ''),
            })
          })
          .catch((e: unknown) => {
            if (seq !== docSeq || !get().source) return
            useAppStore.getState().clearBoardFocus()
            set({ open: true, focusedNodeId: undefined, error: i18nT('bd.focusFail').replace('{err}', errText(e)) })
          })
      }

      // 钉住的版本：直接开，和 P0-4 之前完全一致（旧 Board 行为不变）。
      if (!isFollowLatest(ref)) {
        start(ref.version)
        return
      }

      // follow latest：先用产物列表里的 latest（不花 IPC）。列表只带 latest，绝大多数
      // 时候这里就能命中 —— 命中时全程同步，用户感知不到多了一步。
      const known = latestVersionOf(useAppStore.getState().artifacts.items, ref.artifactId)
      if (known > 0) {
        start(known)
        return
      }

      // 列表没拉到（重启恢复/别的会话/刚发布）：显式问一次 bridge。
      // 仍然拿不到就不打开（空白预览页比"留在板上看错误"更糟），走现有错误路径。
      set({ selection: [node.id], note: '' })
      void useAppStore
        .getState()
        .getArtifact(ref.artifactId)
        .then((r) => {
          if (seq !== docSeq || !get().source) return
          const latest = r.ok ? Number(r.artifact?.latest ?? 0) : 0
          const effective = resolvedArtifactVersion(ref, latest)
          if (effective > 0) {
            start(effective)
            return
          }
          // 产物没了 / 版本被 GC：不打开空白页，留在 Board 上说清原因。
          set({
            error: i18nT('bd.focusLatestUnknown').replace('{err}', r.error ?? ''),
            note: '',
          })
        })
        .catch((e: unknown) => {
          if (seq !== docSeq || !get().source) return
          set({ error: i18nT('bd.focusLatestUnknown').replace('{err}', errText(e)) })
        })
    },

    setAskOpen: (open) => set({
      askOpen: open,
      agentNote: open ? get().agentNote : '',
      // 关掉输入条 = 放弃这条待提交的评论：留着它会在下次打开时"补发"一条用户
      // 早就关掉的请求（面板上看起来像自己动了一下）。
      ...(open ? {} : { boardAskDraft: undefined }),
    }),

    setBoardAskDraft: (draft) => set({ boardAskDraft: draft }),

    setAgentBusy: (busy) => {
      if (agentBusyTimer) { clearTimeout(agentBusyTimer); agentBusyTimer = undefined }
      set({ agentBusy: busy })
      if (!busy) return
      agentBusyTimer = setTimeout(() => {
        agentBusyTimer = undefined
        const cur = get()
        if (!cur.agentBusy) return
        // 到点还在 busy = 这次 Ask 没有任何收尾信号：解除并说明，别让输入条永远转圈。
        set({ agentBusy: false, agentNote: i18nT('bd.ask.noPublish') })
      }, AGENT_BUSY_TIMEOUT)
    },

    setAgentNote: (note) => set({ agentNote: note }),

    moveNode: (id, x, y) => {
      const s = get()
      const node = s.board.nodes.find((n) => n.id === id)
      if (!node) return
      if (isArtifactNode(node)) {
        if (node.frame.x === x && node.frame.y === y) return
        const next: BoardNode = { ...node, frame: { ...node.frame, x, y } }
        set({ board: { ...s.board, nodes: s.board.nodes.map((n) => (n.id === id ? next : n)) } })
        return
      }
      if (node.x === x && node.y === y) return
      const next: BoardNode = { ...node, x, y }
      set({ board: { ...s.board, nodes: s.board.nodes.map((n) => (n.id === id ? next : n)) } })
    },

    setNodeFrame: (id, frame) => {
      const s = get()
      const node = s.board.nodes.find((n) => n.id === id)
      if (!node) return
      const { x, y, w, h } = frame
      if (![x, y, w, h].every((v) => Number.isFinite(v)) || w <= 0 || h <= 0) return
      let next: BoardNode
      if (isArtifactNode(node)) {
        const f = node.frame
        if (f.x === x && f.y === y && f.w === w && f.h === h) return
        next = { ...node, frame: { x, y, w, h } }
      } else {
        if (node.x === x && node.y === y && node.w === w && node.h === h) return
        next = { ...node, x, y, w, h }
      }
      set({ board: { ...s.board, nodes: s.board.nodes.map((n) => (n.id === id ? next : n)) } })
    },

    nudge: (dx, dy) => {
      const s = get()
      if (!s.selection.length || (dx === 0 && dy === 0)) return
      const ids = new Set(s.selection)
      let moved = false
      const nodes = s.board.nodes.map((n): BoardNode => {
        if (!ids.has(n.id)) return n
        moved = true
        return isArtifactNode(n)
          ? { ...n, frame: { ...n.frame, x: n.frame.x + dx, y: n.frame.y + dy } }
          : { ...n, x: n.x + dx, y: n.y + dy }
      })
      if (!moved) return
      const board = { ...s.board, nodes }
      const now = Date.now()
      const merge = now - lastNudgeAt < NUDGE_MERGE_MS
      lastNudgeAt = now
      // 合并：连按只留**第一下之前**那份快照（一次 undo 回到连按前，而不是一格一格退）。
      if (merge) {
        set({ board, dirty: true, note: '' })
        scheduleSave(true)
        return
      }
      commitBoard(board)
    },

    beginGesture: () => {
      gestureBase = get().board
    },

    endGesture: () => {
      const base = gestureBase
      gestureBase = null
      if (!base) return
      const cur = get().board
      if (cur === base) return // 只是点了一下，没动：不产生历史
      set({ past: [...get().past, base].slice(-HISTORY_MAX), future: [], dirty: true })
      scheduleSave(true)
    },

    select: (id, additive) => {
      if (!id) {
        set({ selection: [] })
        return
      }
      const cur = get().selection
      if (additive) {
        set({ selection: cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id] })
      } else {
        set({ selection: cur.length === 1 && cur[0] === id ? cur : [id] })
      }
    },

    setSelection: (ids) => set({ selection: pruneSelection(get().board, ids) }),
    clearSelection: () => set({ selection: [] }),

    setViewport: (vp) => set({ viewport: clampVp(vp), needFit: false }),

    setSize: (size) => set({ size }),

    zoomAtScreen: (anchor, k) => set({ viewport: zoomViewportAt(get().viewport, anchor, k), needFit: false }),

    zoomTo: (k) => {
      const { size, viewport } = get()
      const anchor = size.w > 0 ? { x: size.w / 2, y: size.h / 2 } : { x: 0, y: 0 }
      set({ viewport: zoomViewportAt(viewport, anchor, k), needFit: false })
    },

    fitToView: () => {
      const { board, size } = get()
      if (size.w < 40 || size.h < 40) {
        set({ needFit: true })
        return
      }
      set({ viewport: fitViewport(boardBounds(board), size), needFit: false })
    },

    addCard: (at) => {
      const s = get()
      // 只有落地过的板才能加内容：加载中的空骨架加进去，保存会把整块板覆盖掉。
      if (!s.ready) return ''
      const size = DEFAULT_SIZES.card
      const id = newElementId('card')
      const node: BoardElement = {
        id,
        kind: 'card',
        type: 'card',
        x: Math.round(at.x - size.w / 2),
        y: Math.round(at.y - size.h / 2),
        w: size.w,
        h: size.h,
        // neutral 在深色画布上几乎等于背景色：新卡片默认蓝色，用户一眼能看到。
        tone: 'blue',
        title: i18nT('bd.newCard'),
        body: '',
      }
      commitBoard({ ...s.board, nodes: [...s.board.nodes, node] }, { selection: [id] })
      return id
    },

    addArtifactNode: (ref, at) => {
      const s = get()
      // 只收具体版本：0 虽然合法（follow latest），但"加一张跟着最新跑的对照卡"没有意义，
      // 两张卡会永远显示同一版。要 follow latest 就加完再用版本菜单切换。
      if (!s.ready || !ref.artifactId || !ref.entry || ref.version <= 0) return ''
      const id = `n_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`
      const node: ArtifactNode = {
        id,
        kind: 'artifact',
        frame: { x: Math.round(at.x - 240), y: Math.round(at.y - 160), w: 480, h: 320 },
        artifact: { artifactId: ref.artifactId, version: Math.floor(ref.version), entry: ref.entry, display: 'snapshot' },
      }
      commitBoard({ ...s.board, nodes: [...s.board.nodes, node] }, { selection: [id] })
      return id
    },

    removeNodes: (ids) => {
      const s = get()
      const drop = new Set(ids.filter(Boolean))
      if (!drop.size) return 0
      const nodes = s.board.nodes.filter((n) => !drop.has(n.id))
      const removed = s.board.nodes.length - nodes.length
      if (!removed) return 0
      const edges = s.board.edges.filter((e) => !drop.has(e.from) && !drop.has(e.to))
      commitBoard({ ...s.board, nodes, edges }, { selection: [] })
      return removed
    },

    undo: () => {
      const s = get()
      if (!s.past.length) return
      const prev = s.past[s.past.length - 1]
      set({
        board: prev,
        past: s.past.slice(0, -1),
        future: [s.board, ...s.future].slice(0, HISTORY_MAX),
        selection: pruneSelection(prev, s.selection),
        dirty: true,
      })
      scheduleSave(true)
    },

    redo: () => {
      const s = get()
      if (!s.future.length) return
      const next = s.future[0]
      set({
        board: next,
        past: [...s.past, s.board].slice(-HISTORY_MAX),
        future: s.future.slice(1),
        selection: pruneSelection(next, s.selection),
        dirty: true,
      })
      scheduleSave(true)
    },

    applyOps: (ops) => {
      const s = get()
      // 没落地的空骨架不接受编辑：那等于把"加载中的占位"当成用户的板去改，
      // 之后真实文档一到就整块覆盖，用户看到的是"我刚改的东西消失了"。
      if (!s.ready) return { board: s.board, applied: 0, skipped: [] }
      const res = applyBoardOps(s.board, ops)
      // 一条都没生效：不记历史、不标脏、不排保存（空快照会把撤销栈挤掉）。
      if (!res.applied) return res
      commitBoard(res.board)
      return res
    },

    updateArtifactNodeVersion: (nodeId, version) => {
      const s = get()
      const v = Math.floor(Number(version) || 0)
      if (!nodeId || v <= 0) return
      const node = s.board.nodes.find((n) => n.id === nodeId)
      if (!node || !isArtifactNode(node)) return
      // 跟随最新的节点**一律不动**：把它写成 v 等于悄悄把用户选的 follow latest 改成
      // pin（下一次发布就再也追不上）。它本来就指向最新，不需要"推进"。
      if (isFollowLatest(node.artifact)) return
      // 版本只进不退：设计改稿的回执可能落后于本地已经钉住的版本（同一节点连改两次、
      // 或 published 事件先到），把引用拨回去会让板显示一张更旧的画面。
      // 想主动钉回旧版本是另一条路径：`update_node`（计划 §5.6 的「固定版本」）。
      if (v <= node.artifact.version) return
      const nodes = s.board.nodes.map((n) =>
        n.id === nodeId && isArtifactNode(n) ? { ...n, artifact: { ...n.artifact, version: v } } : n,
      )
      set({
        board: { ...s.board, nodes },
        // 新版本的封面还没取：旧图不能继续挂在新版本号上（宁可先显示占位）。
        covers: dropCovers(node.artifact.artifactId),
        dirty: s.ready ? true : s.dirty,
      })
      // FocusView 的 srcPath 会从 @v2 切到 @v3；映射不跟着走，返回条就会消失。
      if (s.source) {
        useAppStore.getState().setBoardFocus({
          srcPaths: [artifactSrcPath(node.artifact.artifactId, v), artifactSrcPath(node.artifact.artifactId)],
          boardId: s.source.artifactId,
          nodeId,
        })
      }
      if (s.open && s.ready) scheduleSave(true)
    },

    loadCover: async (artifactId, version) => {
      const s = get()
      if (!artifactId || version <= 0) return
      const key = coverKey(artifactId, version)
      if (s.covers[key]) return
      // 在途去重 / 失败不重试（旧版本的图取不到往往是页面本身的问题，重试只是烧 CPU）。
      if (coverInflight.has(key) || coverFailed.has(key)) return
      // 没有 workspace 时请求必然 BAD_REQUEST：不发，留占位。
      const workspace = s.source?.workspace ?? ''
      if (!workspace) return
      coverInflight.add(key)
      try {
        const r = await getTransport().artifactCover({ workspace, id: artifactId, version })
        if (!r.ok || !r.dataUrl) {
          coverFailed.add(key)
          return
        }
        set({ covers: { ...get().covers, [key]: r.dataUrl } })
      } catch {
        coverFailed.add(key)
      } finally {
        coverInflight.delete(key)
      }
    },
  }
})

/** 画布尺寸变化时调用（Canvas 的 ResizeObserver）：顺带补上首次自动适配。 */
export function syncBoardSize(size: { w: number; h: number }): void {
  const st = useBoardStore.getState()
  if (st.size.w === size.w && st.size.h === size.h) {
    // 尺寸没变但还没适配过（先量到 0×0 再量到真尺寸）：不能因为「相等」就永远不 fit。
    if (st.needFit && size.w > 40 && size.h > 40) st.fitToView()
    return
  }
  st.setSize(size)
  if (st.needFit && size.w > 40 && size.h > 40) useBoardStore.getState().fitToView()
}

// openArtifactTab 识别到 type=board 时通过这条桥请求打开；注册放在 store 模块顶层
// （RightPanel import 本文件即生效），避免 useAppStore ↔ Board store 的循环依赖。
setBoardOpenHandler((req) => {
  void useBoardStore.getState().openArtifact(req)
})

// Agent 发布（write_file + artifact_publish）后的两种情形，**都不重载整块板**：
//
//   ① 发布的是某块 ArtifactNode 引用的产物：只推进该节点的 version + 丢封面。
//      Board 是版本化文档，钉住的版本变了就必须保存，但用户眼前的布局、选区、历史
//      一个都不能动 —— 重载 board.json 会把还没保存的拖动一起抹掉。
//   ② 发布的是 Board 自己（Agent 重写了 board.json）：本地有未保存修改时只提示，
//      等用户保存/关闭后再重载；干净时才静默对齐。
//
// 自己保存也会发 artifact_published，而且通常比 save 回执先到：saving 期间一律跳过
// （回执负责对齐版本号），否则每存一次都先 reload 一次、撤销历史当场消失。
setBoardPublishedHandler((artifactId, version) => {
  const st = useBoardStore.getState()
  const v = Number(version) || 0
  if (!artifactId || v <= 0) return
  if (!st.source || st.saving) return

  // Ask 的闭环（Phase 4）：Agent 发布了**与这块板相关**的产物（板自己，或板上引用的
  // 某个产物）就解除 busy —— 与下文的「要不要重载」无关：不重载不等于没结果。
  // saving 期间不清（那是自己保存的回声，不是 Agent 的答复）。
  const touchesBoard = st.source.artifactId === artifactId
    || st.board.nodes.some((n) => isArtifactNode(n) && n.artifact.artifactId === artifactId)
  if (touchesBoard) clearAgentBusy({ agentNote: '' })

  if (st.source.artifactId === artifactId) {
    if (!st.open || v <= (st.version ?? 0)) return
    if (st.dirty) {
      // 有本地未保存编辑：保留，只提示。用户保存后这次发布会被 CAS 挡下并给出冲突出口。
      useBoardStore.setState({ note: i18nT('bd.publishedDirty') })
      return
    }
    void st.reloadArtifact()
    return
  }

  let changed = false
  const nodes = st.board.nodes.map((n) => {
    if (!isArtifactNode(n) || n.artifact.artifactId !== artifactId) return n
    // 跟随最新的节点本来就在追最新：**不许**把 0 写成 v（那是把用户的 follow latest
    // 悄悄改成 pin）。它的封面键用 effective version，本来就会随 latest 换一张。
    if (isFollowLatest(n.artifact)) return n
    if (v <= n.artifact.version) return n
    changed = true
    return { ...n, artifact: { ...n.artifact, version: v } }
  })
  if (!changed) return
  // 新版本的封面还没取：旧图不能继续挂在新版本号上（宁可先显示占位）。
  useBoardStore.setState({ board: { ...st.board, nodes }, covers: dropCovers(artifactId), dirty: st.ready ? true : st.dirty })
  const hit = nodes.find((n) => isArtifactNode(n) && n.artifact.artifactId === artifactId)
  if (hit && st.source) {
    useAppStore.getState().setBoardFocus({
      srcPaths: [artifactSrcPath(artifactId, v), artifactSrcPath(artifactId)],
      boardId: st.source.artifactId,
      nodeId: hit.id,
    })
  }
  if (st.open && st.ready) scheduleSave(true)
})
