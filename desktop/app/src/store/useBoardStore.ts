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
import { useAppStore, type CanvasDesignResult } from './useAppStore'
import { parseCanvasDesignSrc } from '../lib/designSource'
import { useWhiteboardStore } from './useWhiteboardStore'
import { getTransport } from '../transport'
import { bridge } from '../lib/bridge'
import { notifyBoardPublished, setBoardNodeRebaseHandler, setBoardOpenHandler, setBoardPublishedHandler, setBoardTabClosedHandler, type BoardOpenRequest } from '../lib/boardBridge'
import type { ArtifactBoard, ArtifactBoardGetReply, ArtifactGetReply } from '../transport/types'
import {
  boardFromWire,
  boardToWire,
  coverHealthOf,
  coverKeyFor,
  DEFAULT_ARTIFACT_VIEWPORT,
  defaultArtifactFrameSize,
  effectiveArtifactViewport,
  effectiveVersionFor,
  emptyBoard,
  entryHealthOf,
  frameForPresetChange,
  initialFrameSizeFor,
  isArtifactNode,
  isDefaultArtifactFrame,
  isFollowLatest,
  latestVersionOf,
  mergeCoverHealth,
  normEntryPath,
  normalizeArtifactViewport,
  resolvedArtifactVersion,
  snapshotHealthOf,
  snapshotKeyFor,
  snapshotViewportOf,
  versionHealthOf,
  viewportAfterAltResize,
  type ArtifactNode,
  type BoardArtifactRef,
  type ArtifactNodeHealth,
  type ArtifactNodeMeta,
  type ArtifactViewport,
  type ArtifactViewportFit,
  type BoardComment,
  type BoardDoc,
  type BoardElement,
  type BoardFrame,
  type BoardNode,
  type BoardSnapshot,
  type BoardViewport,
  type NodeEntryHealth,
  type NodeVersionHealth,
} from '../lib/board'
import {
  addComment,
  commentCoordOK,
  commentFocusViewport,
  commentListIssue,
  removeComment,
  reopenComment,
  resolveComment,
  roundCommentCoord,
  updateCommentBody,
} from '../lib/boardComments'
import { snapshotSchemeNow } from '../lib/boardSnapshotScheme'
import {
  buildGeneratedNode,
  clampGenCount,
  GEN_COUNT_MAX,
  GEN_GROUP_GAP,
  GEN_TIMEOUT_MS,
  generationStyleLabel,
  landedNodeIds,
  nextGenerationSlot,
  planGenerationSlots,
  type GenerationErrorCode,
  type GenerationFinishReason,
  type GenerationIntent,
} from '../lib/boardGenerate'
import type { BoardProposal } from '../lib/boardAsk'
import { applyBoardOps, type BoardElementOp, type BoardOp, type BoardOpsResult, type BoardOpSkipped } from '../lib/boardOps'
import { applyBoardTemplate, isBoardTemplateId, type BoardTemplateId } from '../lib/boardTemplates'
import {
  addVariantMembers,
  arrangeVariantGroup,
  createVariantGroup,
  dissolveVariantGroup,
  duplicateArtifactNode,
  findGroup,
  groupBounds,
  groupOfNode,
  pruneVariantGroups,
  removeVariantMember,
  VARIANT_COPY_OFFSET,
  renameVariantGroup,
  setVariantGroupLayout,
  variantGroupIssues,
  type VariantGroupErrorCode,
} from '../lib/variantGroup'
import { arrangeMatrixGroup, expandStyleGroupToMatrix, matrixIssue, type MatrixErrorCode } from '../lib/variantMatrix'
import type { VariantGroupLayout } from '../lib/board'
import {
  compareBounds,
  compareIssue,
  compareMembers,
  compareViewportFor,
  compareViewportRestore,
  planComparePair,
  type CompareEnterResult,
  type ComparePairError,
} from '../lib/variantCompare'
import {
  isLiveActive,
  liveKeyOf,
  nextLiveState,
  type LiveEvent,
  type LiveSession,
  type LiveState,
  type LiveTarget,
} from '../lib/liveView'
import {
  applyCanvasLive,
  initialCanvasLive,
  isCanvasLiveStale,
  type CanvasLiveEvent,
  type CanvasLiveReason,
  type CanvasLiveResolveResult,
  type CanvasLiveSession,
} from '../lib/canvasLive'
import { artifactSrcPath } from '../lib/artifactTab'
import { tabScopeKey } from '../lib/rightPanel'
import {
  clampZoom,
  DEFAULT_SIZES,
  DEFAULT_VIEWPORT,
  fitViewport,
  newElementId,
  WB_HEAD_H,
  zoomViewportAt,
} from '../lib/whiteboard'
import { zoomToFitScale } from '../lib/renderSession'

/** ⌘0 / 双击页面区时，节点左上角离画布左上角的留白（屏幕 px）。 */
const CANVAS_ACTUAL_MARGIN = 24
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

/**
 * P2-C 生成意图的硬超时（模块级：与 busy 兜底同理 —— 定时器必须活得比任何一次 render 久）。
 */
let genTimer: ReturnType<typeof setTimeout> | undefined

/**
 * 收尾进行中的重入闸。
 *
 * `clearAgentBusy` 会触发「Ask 结束 → 生成收尾」，而收尾路径自己也可能调 `clearAgentBusy`
 * （超时/取消要把 busy 一起收掉）。没有这个闸，两条路会互相递归。
 */
let finishingGeneration = false

function clearGenTimer(): void {
  if (!genTimer) return
  clearTimeout(genTimer)
  genTimer = undefined
}

/**
 * 只丢临时态：不建组、不 fit、不提示、不排保存。
 *
 * 用在"这块板已经不是那块板"的场景（换板/关板）：已落位的节点各自早已 commit 过
 * （也就各自排过保存），临时态没有内容需要落盘。
 */
function dropGeneration(): void {
  clearGenTimer()
  if (!useBoardStore.getState().generation) return
  useBoardStore.setState({ generation: null })
}

/** 意图 id 的自增后缀：同一毫秒内连开两次也不会撞（节点 id 前缀必须唯一）。 */
let genIntentSeq = 0

/**
 * 一个新的意图 id（节点 id 就是 `gen_<意图 id>_<i>`）。
 *
 * 为什么先查一遍现有节点 id：生成节点的 id 由意图 id 决定，撞上就意味着会**覆盖**
 * 用户板上的一个节点。撞了就换一个，比落位时才发现要简单得多。
 */
function freshGenerationId(board: BoardDoc): string {
  const taken = new Set(board.nodes.map((n) => n.id))
  for (let i = 0; i < 64; i++) {
    genIntentSeq += 1
    const id = `${Date.now().toString(36)}${genIntentSeq.toString(36)}`
    let clash = false
    for (let s = 0; s < GEN_COUNT_MAX; s++) {
      if (taken.has(`gen_${id}_${s}`)) {
        clash = true
        break
      }
    }
    if (!clash) return id
  }
  return `x${Date.now().toString(36)}${genIntentSeq.toString(36)}`
}

/**
 * Ask 结束 = 生成意图收尾（契约 §1.2：Ask 结束只清临时态，已落位保留）。
 *
 * 板没加载好/已换板时只丢临时态：往一块正在关闭的板上建组、写历史、排保存都是错。
 */
function endGenerationForAskEnd(): void {
  const st = useBoardStore.getState()
  if (!st.generation || finishingGeneration) return
  if (!st.open || !st.ready || st.loading || !st.source) {
    dropGeneration()
    return
  }
  st.finishGeneration('ask-end')
}

/** 解除 busy 并清掉兜底定时器（published / 收尾 / 关闭都走它，避免定时器泄漏）。 */
function clearAgentBusy(extra: Partial<BoardState> = {}): void {
  if (agentBusyTimer) {
    clearTimeout(agentBusyTimer)
    agentBusyTimer = undefined
  }
  // P2-C：busy 结束 = 这次 Ask 结束了 —— 生成意图必须跟着收尾，否则占位格会一直挂着。
  endGenerationForAskEnd()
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
  /** true = 到点直接提交（评论 / 页面内 Ask）；false = 只把文字填进输入框，等人按发送。 */
  autoSubmit: boolean
  /**
   * 这条草稿从哪来：`comment` = 页面工具条的评论（默认，向后兼容），`ask` = 页面内
   * Ask composer。两者的差别只在 prompt 前缀：Ask 是"要 Agent 改这块"的要求，
   * 评论是"针对这块的一条评论"，模型对同一句话的理解并不相同。
   */
  kind?: 'ask' | 'comment'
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

/** 批量拖动的单条载荷（世界坐标，单位与世界层一致）。 */
export interface BoardMoveUpdate {
  id: string
  x: number
  y: number
}

/** 批量缩放的单条载荷（世界坐标下的整块矩形）。 */
export interface BoardFrameUpdate {
  id: string
  frame: BoardFrame
}

/** 「生成 N 个风格」的入参（BoardAsk 的紧凑控件传 count + 输入框里的 brief）。 */
export interface GenerationStartInput {
  count?: number
  brief?: string
  /** 硬超时覆盖（只给测试用；缺省 = GEN_TIMEOUT_MS）。 */
  timeoutMs?: number
}

export type GenerationStartResult =
  | { ok: true; intent: GenerationIntent }
  | { ok: false; error: GenerationErrorCode }

/**
 * P0-F2 的变体动作错误码。
 *
 * 模型（lib/variantGroup.ts）的码原样透出；另外三个是 store 层自己的前置条件：
 *
 *   · `not-ready` —— 板还没落地（空骨架上的分组会在真实文档到达时整块被覆盖）；
 *   · `selection-invalid` —— 选区没有"一个组成员 + 若干未分组"的形状（加入组）；
 *   · `inconsistent` —— 落盘前的双向一致性校验没过（防御，正常路径不可达）。
 *
 * UI 用 `cv.variant.err.<code>` 翻译，缺翻译时回落到 `cv.variant.err.unknown`。
 */
export type BoardVariantError = VariantGroupErrorCode | 'not-ready' | 'selection-invalid' | 'inconsistent'

/**
 * 矩阵动作（P2-B）的错误码：模型码原样透出 + store 层的两个前置条件。
 *
 *   · `not-ready` —— 板还没落地；
 *   · `inconsistent` —— 展开后没过 `matrixIssue`（防御，正常路径不可达）；
 *   · `invalid-layout` —— 试图把矩阵组改成 row/column（只允许 mode:'matrix'）。
 *
 * UI 用 `cv.matrix.err.<code>` 翻译，缺翻译时回落到 `cv.matrix.err.unknown`。
 */
export type BoardMatrixError = MatrixErrorCode | 'not-ready' | 'inconsistent' | 'invalid-layout'

/**
 * 对比模式（P2-A，计划 §3.2.3）：**内存状态，不是文档状态**。
 *
 * 不写 board、不落盘、不进历史 —— 对比只是"换个看法"，退出必须原样还回去。
 * `savedViewport` 是进入前的视口快照；`hoverNodeId` 只影响高亮，不进文档。
 */
export interface BoardCompareState {
  groupId: string
  savedViewport: BoardViewport
  hoverNodeId?: string
}

/**
 * 一对节点进对比的结果（`compareWithSelection`）。
 *
 * `no-pair` 特意不算错误：⌥+点击落在一个非产物节点、或者选区里没有唯一对手时，
 * 退回"普通点击选中"才是用户期待的（见 lib/variantCompare.planComparePair）。
 */
export type ComparePairResult =
  | { ok: true; groupId: string; created: boolean }
  | { ok: false; error: ComparePairError }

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
  /**
   * LiveView 会话（计划 §3.3）：`liveByBoard` 是真值表（键 = boardId），`live` 是当前板的
   * 镜像。为什么两份：单例判定要按板查（切板不能串会话），而组件只想订阅「当前这个」——
   * 每次渲染都从 record 里取会让每个消费者各自算一遍，且拿不到稳定的引用。
   *
   * 只有 `enterLive` 的 `commitLive` 一处写它们，两者不会分叉。
   */
  liveByBoard: Record<string, LiveSession>
  live?: LiveSession
  /**
   * 画布内的单 hot live（P1-C1）：`nodeId` 就是"此刻唯一可交互的那个节点"（I1）。
   *
   * 与 `liveByBoard`/`live`（FocusView 的产物标签）是**两回事**：那个是右栏整页的
   * WebContentsView，这个是把同一个产物挂在画布某张卡片的**页面区**上。两者互斥
   * （进 FocusView 时画布上的必须先让位），但各有各的会话与世代。
   *
   * 只有 `canvasLiveEvent` 一个写入口；组件订阅时只读 `nodeId/state/reason`（`rect` 是
   * 30Hz 的诊断字段，读它会让每个节点每帧重渲）。
   */
  canvasLive: CanvasLiveSession
  /** 对比模式（P2-A）：null = 不在对比；进入时保存视口，退出时恢复。 */
  compare: BoardCompareState | null
  /**
   * 评论模式（P2-D，契约 §2.3）：点画布空白 = 在该处新建一条评论。
   *
   * 只影响**指针语义**（空白点击不再框选、长按不再弹菜单），不碰文档 —— 进出模式
   * 不该产生历史，也不该排一次保存。Esc / 工具条按钮 / 快捷键 c 都能进能出。
   */
  commentMode: boolean
  /**
   * 正在写的评论草稿（世界坐标钉点 + 正文）。null = 没有草稿。
   *
   * 草稿是**临时态**（不进撤销栈、不落盘）：用户在输入框里打的字不该每敲一下进一次历史。
   * 只有"保存"才走一次 commitBoard（一条历史 + 一次保存）。
   */
  commentDraft: { x: number; y: number; nodeId?: string; body: string } | null
  /** 打开着评论卡的那条评论 id（点钉点 / 点面板条目）。 */
  activeCommentId?: string
  /** 评论面板是否展开（工具条按钮控制；关板即收起）。 */
  commentsPanelOpen: boolean
  /** 面板是否显示已解决（默认隐藏：画布上的钉点也一样，见契约 §2.3）。 */
  showResolvedComments: boolean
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
  /**
   * 读到的是 schema 1 的旧板（bridge `board_get` 的 `schemaUpgraded`）。
   *
   * **只做信息**：读兼容、写 2 是 bridge 与 boardToWire 的事，读到一个旧板不等于用户改了
   * 它 —— 拿到这个标记就自动保存会让"打开一块板"直接产生一个新版本（计划 §4.6.4 只要求
   * 前端知道这件事）。保存成功后清掉。
   */
  schemaUpgraded: boolean
  /** ArtifactNode 封面：`${artifactId}@${version}` → dataUrl。取不到就留占位。 */
  covers: Record<string, string>
  /**
   * 节点整页快照（P0-C1）：`snapshotKeyFor(...)` → BoardSnapshot。
   *
   * 与 covers 的分工： covers 是 640×400 的首屏缩略图（产物管理页与快照失败时的兜底），
   * snapshots 是节点真正的画面（整页、按 viewport.w 渲染）。键里带 effective version
   * 与视口，所以换版本 / 换设备预设 / 换主题都会自然落到新键，旧图不会串到新节点上。
   */
  snapshots: Record<string, BoardSnapshot>
  /**
   * 快照失败的原因（键同 snapshots）。失败不重试（与 coverFailed 同一条纪律）：
   * 页面本身坏掉时，重试只是烧 CPU；用户点刷新会清掉这一项再试一次。
   */
  snapshotErrors: Record<string, string>
  /**
   * 节点生命周期健康（P1-6）：版本是否还在 / 入口是否还在这一版 / 封面是不是当前版本。
   *
   * 为什么是 store 而不是渲染时现算：三个维度里两个要 IPC（版本清单、manifest 键），
   * 而渲染在拖动时每帧都会发生 —— 现算等于每帧发一次请求。这里只在"板加载 / 产物列表
   * 变化 / 发布事件 / 用户点刷新"时重算一次，组件只读结论。
   *
   * unknown 是**一等状态**：查不到 ≠ 坏了，UI 对 unknown 不出任何角标。
   */
  artifactNodeHealth: Record<string, ArtifactNodeHealth>
  /** 健康检查带回来的修复线索（默认入口 / 画板清单 / latest）。 */
  artifactNodeMeta: Record<string, ArtifactNodeMeta>
  /** 正在检查健康的节点（单节点刷新时置位：spinner + aria-busy）。 */
  healthBusy: Record<string, boolean>
  /** 顶部「刷新全部过期」在跑。 */
  healthAllBusy: boolean
  past: BoardDoc[]
  future: BoardDoc[]
  /** 画布可视区尺寸（fit / 以中心缩放要用；由 Canvas 的 ResizeObserver 写入）。 */
  size: { w: number; h: number }
  /** 首次打开且文档没有 viewport 时自动适配一次；之后尊重用户自己的视口。 */
  needFit: boolean

  /** Ask 输入条是否展开（Board 整页里的一个浮层，不是新标签）。 */
  askOpen: boolean
  /** Agent 正在按这次 Ask 修改：输入条显示 busy、发送按钮置灰。 */
  /**
   * Ask 的提案（board_propose 的只算不写回执 → 等用户点「应用」）。
   *
   * 为什么在 store 而不是 BoardAsk 的组件 state（P0-3 的旧实现）：提案是"这一轮 Agent
   * 干了什么"的结果，不是输入条的局部 UI。放组件里会有两个真实后果 ——
   *   ① 面板一收起（组件返回 null）提案就看不见了，画布却仍是旧的 → 用户以为 Agent 没干活；
   *   ② 切到产物标签/FocusView 再回来，组件重挂载 = 提案丢失，用户永远点不到「应用」。
   * 落 store 之后，"提案还在等确认"是文档级事实，与谁在渲染无关。
   */
  proposal: BoardProposal | null
  setProposal: (p: BoardProposal | null) => void
  agentBusy: boolean
  /** Ask 的收尾提示（没有发布/没有可应用修改/失败原因）：不许静默。 */
  agentNote: string
  /**
   * 生成意图（P2-C）：源节点右侧的 N 个临时占位格 + 已落位的版本账本。
   *
   * **临时态**：不写盘、不进撤销栈、不参与框选/连线/删除 —— 它由画布画成一层覆盖，
   * 不在这份文档里。全部到齐 / 取消 / 90s 超时 / Ask 结束都会清掉；已落位的节点是
   * 真文档节点，各自 commit 过（整次意图共用一条撤销历史）。
   */
  generation: GenerationIntent | null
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
   *
   * A0 起它只是 `enterLive` 的同名薄壳（计划 §6.2）：现有 e2e / 调用点一行都不用改。
   */
  focusNode: (nodeId: string, opts?: { design?: boolean; entry?: string }) => void
  /**
   * 进入 LiveView（A0 的唯一入口）。语义与旧 `focusNode` 一致，额外维护 live 会话：
   * epoch 守卫、viewId 回填、状态机、崩溃/发布/关闭的收尾。
   */
  enterLive: (nodeId: string, opts?: { design?: boolean; entry?: string }) => Promise<void>
  /**
   * 退出 LiveView（返回 Board / 关标签 / 关板共用）。
   *
   * `toBoard=false` 用于「切到另一个节点」：会话还要继续，只是先把旧视图隐藏。
   * 视图**不销毁**（Q3 的池化 + TTL 休眠由 embed.ts 的空闲扫描执行，见 §16.1-3）。
   */
  exitLive: (opts?: { toBoard?: boolean; reason?: 'user' | 'tab-closed' | 'board-closed' }) => void
  /**
   * 把画布上的 live 目标指向这个节点（单击/双击/键盘的唯一入口）。
   *
   * 同节点重复调用是幂等的（不重开、不重载）：点一下已经 live 的节点不该让它白屏一次。
   * `force` 用于"版本/视口变了要按新 key 重挂"（stale-key）。
   *
   * 只写**意图**：能不能挂由控制器量完几何决定（I7 的 2px 闸需要 DOM），失败原因回写
   * 到同一个切片的 `reason` 上（I11：不许静默）。
   */
  enterCanvasLive: (nodeId: string, opts?: { force?: boolean }) => void
  /** 退出画布 live（Esc/点别的节点/进 FocusView）。推进世代，控制器负责 render:close。 */
  exitCanvasLive: (reason?: CanvasLiveReason) => void
  /** 画布 live 切片的唯一写入口（控制器回填几何/状态用，epoch 不匹配的事件原样丢弃）。 */
  canvasLiveEvent: (ev: CanvasLiveEvent) => void
  /**
   * 同步读"这个节点此刻的解析版本"（follow latest 时来自产物列表/健康表，**不**发 IPC）。
   *
   * 0 = 还没解析出来。决策层要拿它判 `version-unresolved`（I3：RenderKey 必含解析后的版本，
   * 用文档里的 0 去算键会让所有跟随最新的节点共用一个 v0 槽位）。
   */
  canvasLiveVersionOf: (nodeId: string) => number
  /**
   * 解析画布 live 的目标（工作区/产物/版本/入口/设计视口）。
   *
   * 版本解析与 `enterLive` 同一条规则（pin 直接用、follow 先列表后 bridge）；解析出
   * latest 时顺手写进 `artifactNodeMeta`，否则下一帧同步决策又会退回 version-unresolved。
   */
  resolveCanvasLiveTarget: (nodeId: string) => Promise<CanvasLiveResolveResult>
  /**
   * 在当前 live 目标上开画布内 Design Mode（P1-D1；选区条 / 卡头的「设计」入口）。
   *
   * 这个 action 是**唯一**的 UI 入口：它先把"这个节点此刻真的是 live 目标、版本已解析"
   * 校验完，再把画布事实（boardId/nodeId/version）递给 `useAppStore.enterCanvasDesign`。
   * 为什么校验放在这里：Board store 才知道 live 切片与节点版本；App store 不能反向 import。
   */
  requestCanvasDesign: (nodeId: string) => Promise<CanvasDesignResult>
  /**
   * 设计改稿成功后推进**画布节点**的版本引用，并丢掉该产物的旧快照（P1-D1）。
   *
   * 与 `updateArtifactNodeVersion` 的差别：follow-latest 的节点不写 `artifact.version`
   * （那会偷偷把 follow 改成 pin），但要把"最新版记忆"前移并失效旧快照 —— 否则画布上
   * 那张图会一直停在新版本之前，用户以为改稿没生效。
   */
  rebaseCanvasDesignNode: (nodeId: string, version: number) => void
  /**
   * 回到**已经在跑**的 LiveView（画板选区条上的「回到 LiveView」）。
   *
   * 与 `enterLive` 的区别是这里不新建会话、不推进 epoch、不重新解析版本：视图还在池里、
   * 标签还在标签条上，用户要的只是"把面板切回去"。所以它**不能**用 `returnToBoard`
   *（那是反方向：离开 LiveView 回画布），也不能用 `enterLive`（那会按最新版本重开一轮，
   * 把"我正在看 v3"变成"按 latest 重开"，还多一条 epoch）。
   */
  resumeLive: () => void
  /** 重载当前 live 视图（崩溃后同 id 重建；正常态 = reload）。 */
  reloadLive: () => Promise<void>
  /** 低层写入口：直接置状态（事件驱动的路径请走内部 `liveEvent`，它会校验转移）。 */
  setLiveState: (state: LiveState, patch?: Partial<LiveSession>) => void
  /** 视图渲染进程崩了：置 crashed 并留下原因（其它视图不受影响）。 */
  onLiveCrash: (reason: string) => void
  /** 产物发布了新版本：Q2 口径 —— **不自动跳**，只提示有新版本（pinned 与 follow 一致）。 */
  onLivePublished: (artifactId: string, version: number) => void

  // —— P2-D 板级评论：每个**文档动作**各一次 commitBoard（一条历史 + 一次保存）——
  /** 进/出评论模式（不碰文档）。 */
  setCommentMode: (on: boolean) => void
  toggleCommentMode: () => void
  /** 在某个世界坐标开一份草稿（评论模式下点空白）。返回是否真的开了。 */
  openCommentDraft: (at: { x: number; y: number }, nodeId?: string) => boolean
  /** 改草稿正文（纯临时态，不 commit）。 */
  setCommentDraftBody: (body: string) => void
  cancelCommentDraft: () => void
  /**
   * 保存草稿 = 一条评论落地（一次 commitBoard）。
   *
   * 返回 false 时 `commentError` 是原因码（空正文/超长/超条数…），由组件翻成文案 ——
   * 静默失败会让用户以为"点了没反应"。
   */
  saveCommentDraft: (author?: string) => boolean
  /** 打开/收起某条评论的评论卡（undefined = 收起）。 */
  setActiveComment: (id: string | undefined) => void
  setCommentsPanelOpen: (open: boolean) => void
  setShowResolvedComments: (on: boolean) => void
  /** 解决（一次 commitBoard）。已解决 = 无变化（不记空历史）。 */
  resolveBoardComment: (id: string) => boolean
  /** 重开（一次 commitBoard）。未解决 = 无变化。 */
  reopenBoardComment: (id: string) => boolean
  /** 删除（一次 commitBoard）。二次确认在 UI 侧。 */
  deleteBoardComment: (id: string) => boolean
  /** 改正文（一次 commitBoard）。 */
  updateBoardComment: (id: string, body: string) => boolean
  /** 把某个钉点居中（只改视口，不碰文档、不进历史）。 */
  focusBoardComment: (id: string) => void
  /** 最近一次评论操作的错误码（空串 = 没有错误）。 */
  commentError: string

  setAskOpen: (open: boolean) => void
  /** 排一条待自动提交的 Ask（评论）；BoardAsk 消费后必须调 `setBoardAskDraft(undefined)` 清空。 */
  setBoardAskDraft: (draft: BoardAskDraft | undefined) => void
  /** 置 busy 会同时装一个硬兜底定时器（见 AGENT_BUSY_TIMEOUT）。 */
  setAgentBusy: (busy: boolean) => void
  setAgentNote: (note: string) => void

  // —— P2-C 生成意图（Ask 的「生成 N 个风格」）——
  //
  // 三条纪律（与契约 §1 一一对应）：
  //   ① 入口只从 Ask 来，必须**恰好选中一个** artifact 节点（源节点）；
  //   ② 占位格是临时态：不 commit、不标脏、不排保存；落位才是文档动作；
  //   ③ 整次意图（N 次落位 + 最后建组）只占**一条**撤销历史。
  /** 发起一次生成意图（校验源节点/版本）；不动文档、不进历史。 */
  startGeneration: (input?: GenerationStartInput) => GenerationStartResult
  /** 用户点「取消生成」：清剩余占位，已落位保留（≥2 建组），迟到的发布不再落位。 */
  cancelGeneration: () => void
  /** 收尾（幂等）：complete / timeout / ask-end / cancel / source-gone / board-closed。 */
  finishGeneration: (reason: GenerationFinishReason) => void
  /**
   * 发布事件消费入口：只有"本意图的下一个新版本"才落位。
   *
   * 返回 true = 这条发布被生成消费了（调用方不该再把它当成普通 Ask 的收尾信号，
   * 否则第一个落位就会把 busy 收掉、剩下的占位被清空）。
   */
  consumeGenerationPublish: (artifactId: string, version: number) => boolean

  /** 拖动热路径：不记历史、不落盘（pointerup 时由 endGesture 合并成一条）。 */
  moveNode: (id: string, x: number, y: number) => void
  /**
   * 拖动热路径的**批量版**（P2-11）：一次 `set()` + 一次 `nodes.map`，通知数恒为 1。
   *
   * 逐节点调 `moveNode` 时每次都要扫一遍整块板找那个节点 —— N 个选中节点就是 N 次
   * 全量扫描 + N 次重渲（500 节点拖 50 个 = 25000 次节点访问、50 帧的重渲量）。
   * 语义与 moveNode 逐条相同（同样的早退：坐标没变就不写）。
   */
  moveNodes: (updates: readonly BoardMoveUpdate[]) => void
  /**
   * 缩放热路径：与 moveNode 同一条纪律（不记历史、不落盘），只是整块 rect 一起改。
   * 尺寸合法性由调用方保证（手柄按节点类型夹最小值），这里只挡 NaN / 非正尺寸。
   */
  setNodeFrame: (id: string, frame: BoardFrame) => void
  /** setNodeFrame 的批量版：校验/早退与逐条调用完全一致，但只写一次 store。 */
  setNodeFrames: (updates: readonly BoardFrameUpdate[]) => void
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
  /**
   * 回到 100%（计划 §3.1.4 的 badge 点击 / §3.1.5 的双击与 ⌘0）。
   *
   * `s = 1` 的判据是**宽度**（`k = viewport.w / frame.w`，来自 P1-B 的 `zoomToFitScale`）。
   * 有节点时把它的**左上角**贴到画布留白处（不是围绕中心缩放）：整页卡片比可视区高几倍，
   * 围绕中心缩放会把页面顶部推到窗口外，而原生视图必须整块落在窗口里（I7）。
   * 这是**独立命令**，决策层永远不改缩放（decideRender 的返回里没有任何 k）。
   */
  zoomToActualSize: (nodeId?: string) => boolean
  /** 空态入口：在当前视口中心建一张卡片（内容编辑留给 Phase 3）。 */
  addCard: (at: { x: number; y: number }) => string
  /**
   * 把一个产物放上板（空态/工具条的「从产物添加」/ 拖入）。
   *
   * version 的两种语义（P0-4）：
   *   · `> 0` = 固定到这一版（默认形状，并排对照也走它）；
   *   · `=== 0` = 跟随最新（P1-5 的「跟随最新」选项）。picker 里显式选了才写 0 ——
   *     默认仍然是固定 latest，不然"加两张卡对照"会得到两张永远同步的卡。
   * 负版本 / 缺字段一律拒绝（返回空串），调用方按"没加上"处理。
   */
  addArtifactNode: (
    ref: { artifactId: string; version: number; entry: string; viewport?: ArtifactViewport },
    at: { x: number; y: number },
  ) => string
  /**
   * 就地改标题 / 副标题（P1-10）。
   *
   * 空标题**合法**：文档里存 ''，渲染层回退到产物标题或默认文案 —— 把文档清成非法
   * 状态（schema 缺失/字段被删）才是真问题。改动进历史（可 undo）+ 走正常保存。
   */
  setBoardTitle: (title: string) => void
  setBoardSubtitle: (subtitle: string) => void
  /**
   * 应用模板（P1-10）：整份替换 nodes/edges，保留标题；进历史、不直接发布
   * （交给既有 save 链路）。返回 false = 板还没落地 / 模板 id 不认识。
   */
  applyTemplate: (id: BoardTemplateId) => boolean
  /**
   * 复制画板（P1-10）：bridge 建新产物（新 id / 新 entry），成功后打开它。
   *
   * 复制**不消耗**原件的编辑：先把原件的未保存修改落盘，再切到副本（否则用户会以为
   * "复制一下"把原件的改动也吞了）。失败一律 toast + 返回错误，不静默。
   */
  duplicateBoard: () => Promise<{ ok: boolean; error?: string; artifactId?: string }>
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
  // —— P0-F2 变体组（计划 §2.6 / §3.2）——
  //
  // 每个 action = **一次 commitBoard** = 一条 undo + 一次正常保存；非法输入不动文档，
  // 只把错误码还给调用方（UI 翻 `cv.variant.err.*`）。纯模型在 lib/variantGroup.ts。
  /** 把当前选区建成一个变体组（style 默认 / breakpoint）。 */
  groupSelection: (axis?: 'style' | 'breakpoint') => { ok: boolean; error?: BoardVariantError; groupId?: string }
  /** 把选区里**未分组**的成员加入 groupId（选区里必须恰有一个该组成员）。 */
  addSelectionToGroup: (groupId: string) => { ok: boolean; error?: BoardVariantError; groupId?: string }
  /** 解散组：删 groups 条目 + 清成员 variant（节点保留为未分组）。 */
  dissolveGroup: (groupId: string) => boolean
  renameGroup: (groupId: string, title: string) => boolean
  setGroupLayout: (groupId: string, layout: Partial<VariantGroupLayout>) => boolean
  /** 按 layout.mode 重排成员 frame（不改 viewport、不重截）。matrix 组走二维整理。 */
  arrangeGroup: (groupId: string) => boolean
  /**
   * 把风格组一键展开成断点矩阵（P2-B，计划 §5.4-1）。
   *
   * 一次 commitBoard（一条历史 + 一次保存）；**成功后把整面矩阵放进视口** —— 4 列 × N
   * 行的宽度是原来的数倍，只把节点建在右边等于用户点一下什么都没看见。失败只返回码，
   * 不动文档、不动视口。
   */
  expandGroupToMatrix: (groupId: string) =>
    | { ok: true; added: number; columns: number[] }
    | { ok: false; error: BoardMatrixError }
  /** 把节点移出它所在的组（最后一个成员自动解散）。 */
  removeFromGroup: (nodeId: string) => boolean
  /**
   * 复制节点（右键 / ⌘D）。artifact 走 lib/variantGroup 的 duplicateArtifactNode：
   * 分组节点的副本必须同步 members，绝不能像旧路径那样把 variant 原样带过去。
   * 返回新节点 id；失败返回空串。
   */
  duplicateNode: (nodeId?: string) => string
  // —— P2-A 对比模式（计划 §3.2.3 / §3.6.3 / §5.4-3）——
  //
  // 这三个动作里只有 `setCompareBase` / `eliminateCompareMember` 写文档（各一次
  // commitBoard = 一条历史 + 一次保存）；`enterCompare` / `exitCompare` 只动视口与
  // 内存里的 `compare` 切片 —— 退出对比绝不能给用户留一条"撤销回到对比中"的历史。
  /** 进入对比：组存在 + ≥2 可用成员；先退 live/设计；保存当前视口并按组包围盒设 k=1。 */
  enterCompare: (groupId: string, size?: { w: number; h: number }) => CompareEnterResult
  /** 退出对比：默认恢复进入前的视口（restore:false 用于组已消失等"回不去"的场景）。 */
  exitCompare: (opts?: { restore?: boolean }) => void
  /** 只更新对比条的 hover 高亮；节点不在组内 → 忽略。 */
  setCompareHover: (nodeId: string | null) => void
  /**
   * ⌥+点击卡片 / 右键「与当前对比」的唯一入口（P2-5）：拿选中的那一个和 nodeId 进对比。
   *
   * 计划由 `planComparePair` 给出（纯函数）：
   *   · 点到的节点已有组 → 进它的组（不重复保存视口）；
   *   · 两个都没组 → 先建一个 style 组（**一次** commitBoard = 一条历史），再进对比；
   *   · 凑不成一对（`no-pair`）→ 不改文档、不 toast，调用方按普通点击处理；
   *   · 建组/进对比被拒 → 返回确切错误码，UI 翻成人话 toast。
   */
  compareWithSelection: (nodeId: string) => ComparePairResult
  /** 把组基准设为该成员（一次 commitBoard；已是同一 ref 则无变化）。 */
  setCompareBase: (nodeId: string) => boolean
  /** 淘汰成员：删节点（产物不动），走 removeNodes 的组 prune；组没了则退出对比。 */
  eliminateCompareMember: (nodeId: string) => boolean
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

  /**
   * 取一个节点的整页快照（P0-C1）。
   *
   * `version` 必须是**解析后的** effective version（> 0）：0 = follow latest 由调用方
   * 用 `effectiveVersionFor` / `resolvedArtifactVersion` 解析后传进来 —— store 不再解析
   * 一遍，否则"缓存键里的版本"与"请求里的版本"会各算各的。workspace 取当前板；
   * 没有板 / 旧 preload 没有 artifactSnapshot 时返回 null（调用方兜底到封面，不重试）。
   *
   * 返回 null 不区分"没开始（version<=0 / 没 workspace）"与"失败"；UI 想展示原因读
   * `snapshotErrors[key]`（键由 `snapshotKeyFor` 算出，和缓存同一把）。
   */
  loadSnapshot: (req: {
    artifactId: string
    version: number
    entry: string
    viewport: ArtifactViewport
    scheme?: 'light' | 'dark'
  }) => Promise<BoardSnapshot | null>

  /**
   * 第一张整页快照回来后，把"仍是自动首帧"的节点调成整页宽高比（P0-C1）。
   *
   * 只在 frame 仍等于 `defaultArtifactFrameSize(viewport)` 时生效：用户手缩过之后
   * 永远不再自动改。不持久化任何内部标记（比较尺寸就是判据），不进撤销栈、不弹视口
   * —— 自动适配画布会让一块板上两个节点的大小不可比（计划 §5.2 验收）。
   */
  applyInitialSnapshotAspect: (nodeId: string, documentHeight: number) => boolean

  // —— 生命周期（P1-6）——
  //
  // 不自动删节点：版本被回收/入口失效都只是**状态**，由用户决定切到最新、换一块板还是
  // 移除。自动清理会把"用户摆了两小时的位置"连同引用一起丢掉，而引用坏掉本身是可修的。

  /**
   * 重算健康（自动触发用）：板加载 / 产物列表变化 / 发布事件都走它。
   *
   * 并发去重：同一时刻只有一轮，重复调用共享那一轮的 Promise（不会叠加 IPC）。
   * 失败**保留旧值**（刷新不该把已知结论降级成"未知"），没有旧值才是 unknown。
   */
  refreshNodeHealth: () => Promise<void>
  /** 单节点刷新（用户点节点上的刷新）：重算健康 + 重取封面，不动 board.json、不发布。 */
  refreshNode: (nodeId: string) => Promise<void>
  /** 顶部「刷新全部过期」：所有节点重算 + 过期封面重取。 */
  refreshAllStale: () => Promise<void>
  /** 版本被回收的恢复动作：把节点改指 latest（进历史、标脏、走正常保存）。 */
  pinNodeToLatest: (nodeId: string) => boolean
  /** 入口失效的恢复动作：把节点的 entry 换成一块还存在的板（进历史、标脏）。 */
  setNodeEntry: (nodeId: string, entry: string) => void

  // —— 设置视口 / 取景（P0-C2，计划 §2.2 / §3.1.1–3.1.3）——

  /**
   * 换设备 / 改自定义尺寸：写 `artifact.viewport` 的 w/h，**其余字段原样保留**。
   *
   * 一次调用 = **一条**历史（多选也只有一个 undo）+ 一次正常保存；节点里的旧视口快照
   * 随之失效（见实现里的 pruneSnapshotsOf，删掉"已经没有节点引用"的键）。尺寸非法
   * （超范围 / 非整数）一律不动文档并返回 false —— 静默夹到边界会把用户输入的 5000
   * 永久改成 4096。
   *
   * frame 只在"宽度还是自动值"时跟着换（frameForPresetChange）：手缩过的卡片只换
   * 视口、不挪尺寸 —— 用户放大卡片是为了看细节，不是要改设计宽度。
   */
  setNodeViewport: (ids: readonly string[], size: { w: number; h: number }) => boolean

  /** 取景方式（Responsive / Fit / Fill）：纯 CSS，一次历史，**不重截**（fit 不在快照键里）。 */
  setNodeFit: (ids: readonly string[], fit: ArtifactViewportFit) => boolean

  /**
   * `⌥` + 拖手柄松手时调用：把被缩放的节点视口宽度改成新 frame 宽度（reflow）。
   *
   * `fromW` = 这次拖动开始时该节点的 frame 宽：只拉高/拉低（宽没变）时视口不动，
   * 判据与鼠标无关（viewportAfterAltResize 是纯函数，Node 里可直接钉住）。
   *
   * 手势期间 frame 已经由 setNodeFrames 落好（且已经 beginGesture），所以这里**不再**
   * 开一条历史：撤销一次要同时回到"原来的框 + 原来的视口"。
   */
  applyAltResizeViewports: (updates: readonly { id: string; fromW: number }[]) => boolean
}

// —— 文档令牌（不放进 state：它只决定回包能不能落地，不该触发重渲）——
let docSeq = 0
/** 已落地文档的身份（`artifactId@seq`）：定时器捕获它，fire 时对不上就丢弃。 */
let docToken = ''
let saveTimer: ReturnType<typeof setTimeout> | undefined

/**
 * 保存期间到达的「本板自己」的发布。
 *
 * 为什么需要：`saving` 时不能重载（会把正在进行的保存与本地内容打断），但**也不能丢** ——
 * 丢了就是「Agent 改完稿、画布停在旧版、用户以为没生效，只能自己点重载」。保存结束后补做一次。
 */
let pendingPublish: { artifactId: string; version: number } | null = null

/** 保存结束后补做保存期间到达的发布（见 pendingPublish 的注释）。 */
function drainPendingPublish(): void {
  const p = pendingPublish
  pendingPublish = null
  if (!p) return
  if (p.version <= (useBoardStore.getState().version ?? 0)) return
  notifyBoardPublished(p.artifactId, p.version)
}
let saveQueued = false
let gestureBase: BoardDoc | null = null
/** 方向键微移的合并窗口：连按（长按重复）合并成一条历史，与白板同一条手感。 */
let lastNudgeAt = 0
const NUDGE_MERGE_MS = 600

/** 在途/失败的封面请求：同一个 (id,version) 不重复打 IPC，失败也不无限重试。 */
const coverInflight = new Set<string>()
const coverFailed = new Set<string>()

/** 在途的快照请求：同一个缓存键只打一次 IPC（两个节点同图时共享同一个 Promise）。
 *  记 docSeq：换板后旧请求的 Promise 不能被当成新板的（它拿的是旧板的回包）。 */
const snapshotInflight = new Map<string, { seq: number; promise: Promise<BoardSnapshot | null> }>()
/** 失败过的快照键：不自动重试；用户点刷新或换版本（新键）才会再发。 */
const snapshotFailed = new Set<string>()

// 封面键的唯一实现搬到 board.ts（coverKeyFor）：它必须用 **effective version**，
// 而 effective 的解析（0 → latest）也在那边。这里只保留一个本地别名，免得调用点
// 各写一遍 `${id}@${v}` 把 follow latest 缓存成 `id@0`。
const coverKey = coverKeyFor

function errText(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

// —— LiveView 会话句柄（计划 §15.9）——
//
// 为什么要有这张表：`focusNode` 当年有两个裸 `setTimeout`（等能力对象、短重试），
// 用户快速连点两个节点时**旧节点的回调仍会执行**，把 toggleArtifactDesign 打到已经
// 失焦的 srcPath 上（表现是「点 A 结果 B 进了设计模式」）。这里把会话用到的定时器
// 与订阅全部记账，退出时先清句柄再收视图 —— 顺序反了会出现「视图已销毁、回调又回来
// 写一个已失效的 srcPath」。
interface LiveHandles {
  timers: Set<ReturnType<typeof setTimeout>>
  unsub: Array<() => void>
}

const liveHandles = new Map<string, LiveHandles>() // key = boardId

/**
 * 会话世代（单调递增，不进 state）。
 *
 * 为什么单独一个计数器而不是读 `live.epoch + 1`：`enterLive` 在 `await resolveLiveVersion`
 * 之后才写会话，两个并发进入会读到同一个"当前 epoch"，于是都以为自己是最新的。
 * 计数器在 await **之前**取值，后来者必然更大，前者自然作废。
 */
let liveEpochSeq = 0

/**
 * 画布 live 的世代（单调递增，不进 state 的派生计算）。
 *
 * 与 `liveEpochSeq` 同一条理由：控制器/关闭流程都在 `await` 之后才回写，只有**在 await
 * 之前**取值、之后比对，才能保证"切到 B 之后 A 的回包不算数"。
 */
let canvasLiveEpochSeq = 1

function nextCanvasLiveEpoch(): number {
  canvasLiveEpochSeq += 1
  return canvasLiveEpochSeq
}

/** 关板/换板/换工作区/删节点共用：推进世代并清空（不保留 sessionId —— 调用方先 close）。 */
function resetCanvasLive(reason: CanvasLiveReason, extra: Partial<BoardState> = {}): void {
  const cur = useBoardStore.getState().canvasLive
  // 关板/换板 = 画布设计会话作废（I2/I12）：先把设计侧拆干净（关 Inspector、清合成读模型、
  // 清这次选出来的 chips），再清 live 切片 —— 顺序反了，设计会话会留着一个已死的 nodeId。
  useAppStore.getState().exitCanvasDesign(reason)
  useBoardStore.setState({
    canvasLive: applyCanvasLive(cur, { type: 'cleanup', epoch: nextCanvasLiveEpoch(), reason }),
    ...extra,
  })
}

function liveHandlesFor(boardId: string): LiveHandles {
  const key = boardId || ''
  let h = liveHandles.get(key)
  if (!h) {
    h = { timers: new Set(), unsub: [] }
    liveHandles.set(key, h)
  }
  return h
}

/** 登记一个会话定时器：fire 时若 epoch 变了就丢弃（不执行副作用）。 */
function liveTimeout(boardId: string, epoch: number, fn: () => void, ms: number): void {
  const h = liveHandlesFor(boardId)
  const id = setTimeout(() => {
    h.timers.delete(id)
    // 会话可能已经被退出/切走：epoch 对不上 = 这次回调已经过期。
    if ((useBoardStore.getState().live?.epoch ?? -1) !== epoch) return
    fn()
  }, ms)
  h.timers.add(id)
}

/** 释放一块板的全部句柄（退出 / 关板 / 切板共用）。 */
function releaseLiveHandles(boardId: string): void {
  const h = liveHandles.get(boardId)
  if (!h) return
  for (const t of h.timers) clearTimeout(t)
  h.timers.clear()
  for (const fn of h.unsub) {
    try { fn() } catch { /* 解绑失败不该阻断退出 */ }
  }
  h.unsub.length = 0
  liveHandles.delete(boardId)
}

/**
 * 写当前会话（`liveByBoard` 是真值表，`live` 是当前板的镜像）。
 *
 * 唯一写入口：任何地方自己 set `live` 都会让两份状态分叉，而分叉的表现是
 * 「返回条还在、会话其实已经关了」这种只在特定顺序下出现的鬼影。
 */
function commitLive(session: LiveSession | undefined): void {
  useBoardStore.setState((st) => {
    const boardId = liveKeyOf({ boardId: st.source?.artifactId ?? '' })
    const liveByBoard = { ...st.liveByBoard }
    if (boardId) {
      if (session) liveByBoard[boardId] = session
      else delete liveByBoard[boardId]
    }
    return { liveByBoard, live: session }
  })
}

/**
 * 按事件推进会话（校验转移）。
 *
 * 非法转移**不静默吞**：打一条 warn 并保持原状态（§15.3）。为什么不是抛错：这些事件
 * 来自 Electron 的异步推送（导航/崩溃/可见性），抛错会打断事件处理链，把一次状态机
 * 毛刺升级成"后续事件全部丢失"。
 */
function liveEvent(ev: LiveEvent, patch?: Partial<LiveSession>): void {
  const cur = useBoardStore.getState().live
  if (!cur) return
  const next = nextLiveState(cur.state, ev)
  if (!next) {
    console.warn('[live] 非法转移，已忽略', cur.state, ev.type)
    return
  }
  commitLive({
    ...cur,
    ...patch,
    state: next,
    ...(next === cur.state ? {} : { since: Date.now() }),
  })
}

/**
 * 版本解析（计划 §15.8）：pin 直接用；follow 先查产物列表（不花 IPC），再退 bridge。
 *
 * 为什么不复用 `focusNode` 里的那段：它把「解析 + 打开 + 回滚」写在一起，而
 * enterLive 需要先拿到版本才能建 target（srcPath 由 resolvedVersion 决定）。
 */
async function resolveLiveVersion(
  ref: { artifactId: string; version: number },
): Promise<{ ok: true; version: number } | { ok: false; error: string }> {
  if (!isFollowLatest(ref)) {
    return ref.version > 0 ? { ok: true, version: ref.version } : { ok: false, error: 'BAD_REF' }
  }
  const known = latestVersionOf(useAppStore.getState().artifacts.items, ref.artifactId)
  if (known > 0) return { ok: true, version: known }
  const r = await useAppStore.getState().getArtifact(ref.artifactId)
  const latest = r.ok ? Number(r.artifact?.latest ?? 0) : 0
  return latest > 0 ? { ok: true, version: latest } : { ok: false, error: r.error ?? 'NO_VERSION' }
}

/**
 * 按 srcPath 反查视图池 id（计划 §15.8）。
 *
 * 为什么要轮询：`openArtifactTab` 的回执里没有 id，而 embed-nav 的推送晚于回执 ——
 * 读一次就走会永远拿到空 id（于是「打开中」永远不结束）。
 */
function viewIdFor(boardId: string, epoch: number, srcPath: string, timeoutMs = 3000): void {
  const t0 = Date.now()
  const step = (): void => {
    const cur = useBoardStore.getState().live
    if (!cur || cur.epoch !== epoch) return
    const tp = useAppStore.getState().embedNav?.targets?.find((x) => x.srcPath === srcPath && !x.sleeping)
    if (tp?.id) {
      // 还在 mounting：按事件推进（mounting→loading）。已经更靠后（导航事件先到、状态已
      // 落定）就只补 id，不把状态往回拽。
      if (cur.state === 'mounting') liveEvent({ type: 'VIEW_CREATED', viewId: tp.id }, { viewId: tp.id })
      else if (!cur.viewId) commitLive({ ...cur, viewId: tp.id })
      return
    }
    if (Date.now() - t0 > timeoutMs) return // 空 id = 停在「仍在加载…」，UI 已有出口（返回条可中止）
    liveTimeout(boardId, epoch, step, 50)
  }
  step()
}

// —— 节点生命周期健康（P1-6）——
//
// 这一段的唯一职责：把"板上的引用"与"版本库里的事实"对一次账，产出
// `artifactNodeHealth`。三条纪律：
//  1. **不自动改文档**：对账只写健康表，绝不改 board.json（版本回收/入口失效都要用户
//     点头才改引用）。刷新按钮因此是安全的：它不会发布新版本；
//  2. **失败保留旧值**：查不到 ≠ 坏了。只有一次成功且明确的回答才能把状态改成
//     pruned/missing，否则沿用上一次的结论（首次即 unknown）；
//  3. **并发去重**：同一 (id,version) 的在途请求共享一个 Promise；自动刷新共享同一轮
//     （见 healthRound），用户点刷新才强制开新的一轮。

/** 在途的产物详情请求：key = `${id}@${version}`（version 0 = latest）。 */
const detailInflight = new Map<string, Promise<ArtifactGetReply>>()
/** 健康轮次：同一时刻只有一轮（自动触发共享它）。 */
let healthRound: Promise<{ failed: string[] }> | null = null
/** 那一轮属于哪一份文档（beginDoc 的世代号）。换板后旧轮还在跑时不能共享它。 */
let healthRoundSeq = -1

/**
 * 取一次产物详情（带并发去重）。
 *
 * 失败也返回一个 `{ok:false}` 的回包而不是抛：调用点要能区分"明确不可用"（NOT_FOUND /
 * VERSION_GONE）与"这次没问到"（IPC 断、超时），而不是靠 try/catch 猜。
 */
function fetchArtifactDetail(workspace: string, id: string, version: number): Promise<ArtifactGetReply> {
  const key = `${id}@${version > 0 ? version : 0}`
  const hit = detailInflight.get(key)
  if (hit) return hit
  const p = getTransport()
    .artifactGet({ workspace, ...(version > 0 ? { version } : {}), id })
    .catch((e: unknown) => ({ ok: false, error: errText(e), code: 'IPC' }) as ArtifactGetReply)
    .finally(() => { detailInflight.delete(key) })
  detailInflight.set(key, p)
  return p
}

/** 回包里能拿到的 latest：产物列表优先（不花 IPC，与卡片显示同源），再退回回包本身。 */
function detailLatest(reply: ArtifactGetReply | undefined, items: readonly { id: string; latest?: number }[] | undefined, id: string): number {
  const fromItems = latestVersionOf(items, id)
  if (fromItems > 0) return fromItems
  if (!reply?.ok) return 0
  const art = Number(reply.artifact?.latest ?? 0)
  if (art > 0) return Math.floor(art)
  const versions = (reply.versions ?? []).map((v) => Math.floor(Number(v?.version))).filter((n) => n > 0)
  return versions.length ? Math.max(...versions) : 0
}

/** 小并发池：产物详情是一次磁盘读，3 个并发足够，且不会把 bridge 的读队列打满。 */
async function runPool<T>(items: readonly T[], limit: number, fn: (item: T) => Promise<void>): Promise<void> {
  let next = 0
  const workers = Array.from({ length: Math.min(Math.max(1, limit), items.length) }, async () => {
    for (;;) {
      const i = next++
      if (i >= items.length) return
      await fn(items[i])
    }
  })
  await Promise.all(workers)
}

/**
 * 封面健康随 covers 变化重算（纯计算，不发请求）。
 *
 * 为什么单独一条：封面是**渲染时**才知道结果的（<img> 加载成功才算数），而 covers 只在
 * loadCover 里变。把这一步挂在 covers 变更之后，健康表里的 cover 才不会一直停在
 * "unknown"（用户看到的是图，角标却说没查过）。
 */
function syncCoverHealth(): void {
  const s = useBoardStore.getState()
  if (!s.ready) return
  const items = useAppStore.getState().artifacts.items
  let changed = false
  const next: Record<string, ArtifactNodeHealth> = { ...s.artifactNodeHealth }
  for (const node of s.board.nodes) {
    if (!isArtifactNode(node)) continue
    const prev = next[node.id]
    // 没有健康条目的节点交给下一轮对账，不在这里凭空造一条（checkedAt 会撒谎）。
    if (!prev) continue
    const effective = effectiveVersionFor(node.artifact, items, node.artifact.artifactId, s.artifactNodeMeta[node.id]?.latest)
    // P0-C1：卡片显示的是整页快照，封面只是失败兜底。两个来源合成一条结论（fresh 优先），
    // 否则正常节点会永远停在 unknown，而"发布后旧图"这种真问题没人报。
    const cover = mergeCoverHealth(
      coverHealthOf(node.artifact.artifactId, effective, s.covers),
      snapshotHealthOf(node.artifact.artifactId, effective, s.snapshots),
    )
    if (cover === prev.cover) continue
    next[node.id] = { ...prev, cover }
    changed = true
  }
  if (changed) useBoardStore.setState({ artifactNodeHealth: next })
}

/**
 * 一轮对账：产物详情（版本清单 + 这一版的入口/manifest 键）→ 每个节点三项结论。
 *
 * 为什么按产物分组而不是按节点：一块板上同一个产物常有 2~3 个节点（多版本同屏是
 * Board 的核心用法），按节点查等于把同一份 manifest 读三遍。
 *
 * 返回值是"这一轮没问到的产物 id"：刷新按钮要据此决定是否 toast（失败**保留旧值**，
 * 但用户点了刷新就必须知道这次没成，不能静默）。
 */
async function computeHealthRound(): Promise<{ failed: string[] }> {
  const none = { failed: [] as string[] }
  const s = useBoardStore.getState()
  const src = s.source
  if (!src || !s.ready) return none
  const seq = docSeq
  const nodes = s.board.nodes.filter(isArtifactNode)
  if (!nodes.length) {
    if (Object.keys(s.artifactNodeHealth).length) useBoardStore.setState({ artifactNodeHealth: {}, artifactNodeMeta: {} })
    return none
  }
  const items = useAppStore.getState().artifacts.items
  const ids = [...new Set(nodes.map((n) => n.artifact.artifactId).filter(Boolean))]

  // ① 每个产物问一次 latest + 版本清单（version 0 = 让 bridge 取 latest）。
  const base = new Map<string, ArtifactGetReply>()
  await runPool(ids, 3, async (id) => { base.set(id, await fetchArtifactDetail(src.workspace, id, 0)) })
  // 这一轮没问到的产物（IPC 断/超时）：刷新按钮据此 toast，对账本身保留旧值。
  const failed = ids.filter((id) => { const r = base.get(id); return !r || (!r.ok && r.code !== 'NOT_FOUND') })
  if (seq !== docSeq || !useBoardStore.getState().source) return { failed }

  // ② 钉在**非 latest** 版本上的节点还要那一版的 manifest 键（entry 归属哪一版必须精确，
  //    拿 latest 的清单去判旧版节点，会把"新版删了那块板"误报成"旧版入口失效"）。
  //
  // planOf 是这两步共用的**唯一**判据：latest → effective → 基准回包描述的是哪一版。
  // 分开写两遍必然会漂（一处用 items 的 latest，一处用回包的 latest）。
  const planOf = (node: ArtifactNode): { latest: number; effective: number; baseVersion: number; detailKey: string } => {
    const reply = base.get(node.artifact.artifactId)
    const latest = detailLatest(reply, items, node.artifact.artifactId)
    const effective = resolvedArtifactVersion(node.artifact, latest)
    // 基准回包是"没指定版本"的那一次请求 = bridge 的 latest。回包里没有 version 字段
    // （主进程没搬），所以"它描述哪一版"由请求语义决定，不能靠读字段。
    const baseVersion = reply?.ok ? Math.floor(Number(reply.artifact?.latest ?? 0)) || latest : latest
    return { latest, effective, baseVersion, detailKey: `${node.artifact.artifactId}@${effective}` }
  }
  const wanted = new Map<string, { id: string; version: number }>()
  for (const node of nodes) {
    const plan = planOf(node)
    if (plan.effective > 0 && plan.effective !== plan.baseVersion) {
      wanted.set(plan.detailKey, { id: node.artifact.artifactId, version: plan.effective })
    }
  }
  const detail = new Map<string, ArtifactGetReply>()
  await runPool([...wanted.entries()], 3, async ([key, w]) => {
    detail.set(key, await fetchArtifactDetail(src.workspace, w.id, w.version))
  })
  if (seq !== docSeq || !useBoardStore.getState().source) return { failed }

  // ③ 组装：每一项都由"明确的回答"或"保留旧值"二选一，没有第三种写法。
  const now = Date.now()
  const cur = useBoardStore.getState()
  const nextHealth: Record<string, ArtifactNodeHealth> = {}
  const nextMeta: Record<string, ArtifactNodeMeta> = {}
  for (const node of nodes) {
    const id = node.artifact.artifactId
    const reply = base.get(id)
    const prev = cur.artifactNodeHealth[node.id]
    const plan = planOf(node)
    const versionReply = plan.effective > 0 && plan.effective !== plan.baseVersion ? detail.get(plan.detailKey) : reply

    let version: NodeVersionHealth
    if (!reply) {
      version = prev?.version ?? 'unknown'
    } else if (!reply.ok) {
      // NOT_FOUND = 产物被删了：引用一定指不到东西，这是**明确**的 pruned。
      // 其它（IPC 断、超时、老 bridge 不认命令）是"没问到"：保留旧值。
      version = reply.code === 'NOT_FOUND' ? 'pruned' : (prev?.version ?? 'unknown')
    } else {
      version = versionHealthOf(node.artifact, reply.versions, plan.latest)
    }

    let entry: NodeEntryHealth
    if (version === 'pruned') {
      // 版本都没了，manifest 也就不存在：没有可判的入口，别叠两个角标。
      entry = 'unknown'
    } else if (versionReply?.ok && Array.isArray(versionReply.entries)) {
      entry = entryHealthOf(node.artifact.entry, versionReply.entries)
    } else {
      entry = prev?.entry ?? 'unknown'
    }

    nextHealth[node.id] = {
      version,
      entry,
      cover: coverHealthOf(id, plan.effective, cur.covers),
      checkedAt: now,
    }
    const boards = versionReply?.ok && Array.isArray(versionReply.boards) ? versionReply.boards : []
    nextMeta[node.id] = {
      latest: plan.latest,
      // 默认入口取**那一版**的入口；版本被回收时退回产物自己的入口（Latest 的），
      // 那是"打开默认入口"唯一还能指的东西。
      defaultEntry: normEntryPath(
        (versionReply?.ok ? versionReply.entry : '') || reply?.artifact?.entry || boards[0]?.entry || '',
      ),
      boards: boards.map((b: ArtifactBoard) => ({ id: b.id, entry: b.entry, ...(b.title ? { title: b.title } : {}) })),
    }
  }
  useBoardStore.setState({ artifactNodeHealth: nextHealth, artifactNodeMeta: nextMeta })
  return { failed }
}

/**
 * 开一轮对账（或在"同一份文档的那一轮"里共享它）。返回这一轮失败的产物 id。
 *
 * 为什么"共享"要带上 docSeq：换板/关板后旧轮还在跑时共享它，新板会等一个永远不会写
 * 它健康表的 Promise（症状：打开后一个状态都没有）。迟到返回的旧轮也不许抹掉新一轮。
 */
function sharedHealthRound(): Promise<{ failed: string[] }> {
  if (healthRound && healthRoundSeq === docSeq) return healthRound
  const p = computeHealthRound().catch(() => ({ failed: [] as string[] }))
  healthRound = p
  healthRoundSeq = docSeq
  void p.then(() => {
    if (healthRound === p) {
      healthRound = null
      healthRoundSeq = -1
    }
  })
  return p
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
    // 评论是**文档内容**（P2-D）：不把它算进指纹，reload 会把"服务端刚解决的一条评论"
    // 判成"内容一样"从而保留旧文档 —— 用户看到的还是未解决。
    comments: board.comments ?? [],
  })
}

/**
 * 把评论数组写回文档：空数组归一化成**缺省**（契约 §2.2）。
 *
 * 与 groups 同一条纪律：删掉最后一条评论后，文档要与"从来没有评论"逐字节相同 ——
 * 否则每次"加一条再删掉"都会在历史里留下一个 `"comments":[]` 的假 diff。
 */
function withComments(board: BoardDoc, comments: readonly BoardComment[]): BoardDoc {
  const { comments: _drop, ...rest } = board
  return comments.length ? { ...rest, comments: [...comments] } : rest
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
 * 丢掉某个产物所有版本的快照（发布 / 版本推进 / 换入口后旧图不能再挂在新版本上）。
 *
 * 只有**成功**的快照会进 snapshots；失败集合也按同一个前缀清 —— 留着只会让
 * snapshotFailed 随版本数无限增长（键不同本就不会互相拦住，但它是泄漏）。
 */
function dropSnapshots(artifactId: string): {
  snapshots: Record<string, BoardSnapshot>
  snapshotErrors: Record<string, string>
} {
  const prefix = `${String(artifactId ?? '').trim()}|`
  const snapshots: Record<string, BoardSnapshot> = {}
  for (const [k, v] of Object.entries(useBoardStore.getState().snapshots)) {
    if (!k.startsWith(prefix)) snapshots[k] = v
  }
  const snapshotErrors: Record<string, string> = {}
  for (const [k, v] of Object.entries(useBoardStore.getState().snapshotErrors)) {
    if (!k.startsWith(prefix)) snapshotErrors[k] = v
  }
  for (const k of [...snapshotFailed]) {
    if (k.startsWith(prefix)) snapshotFailed.delete(k)
  }
  return { snapshots, snapshotErrors }
}

/** 关板 / 换板：整张表一起丢（整页图是 MB 级，跨板攒着没有收益）。 */
function clearSnapshots(): { snapshots: Record<string, BoardSnapshot>; snapshotErrors: Record<string, string> } {
  snapshotFailed.clear()
  return { snapshots: {}, snapshotErrors: {} }
}

/**
 * 丢掉某个产物**已经没有节点引用**的整页快照（P0-C2：换设备 / `⌥` reflow 之后的旧视口键）。
 *
 * 为什么不是"把这个产物的快照全删"：一块板上同一个产物常按两三个视口并排（手机 + 桌面），
 * 换其中一个节点的设备时把另一个节点的图也扔掉，它就得重截一次 —— 那是纯浪费。
 * 判据是"当前板上谁在用这把键"：两种配色都算在用（切主题不该多截一张）。
 *
 * 换视口本身就换了键，新键自然会重截；这里清的是再也用不到的旧键，避免旧图一直占内存。
 */
function pruneSnapshotsOf(artifactId: string): void {
  const id = String(artifactId ?? '').trim()
  if (!id) return
  const s = useBoardStore.getState()
  const items = useAppStore.getState().artifacts.items
  const keep = new Set<string>()
  for (const node of s.board.nodes) {
    if (!isArtifactNode(node) || node.artifact.artifactId !== id) continue
    const version = effectiveVersionFor(node.artifact, items, id, s.artifactNodeMeta[node.id]?.latest)
    const viewport = effectiveArtifactViewport(node.artifact.viewport, node.frame)
    for (const scheme of ['light', 'dark'] as const) {
      const key = snapshotKeyFor({ artifactId: id, version, entry: node.artifact.entry, viewport, scheme })
      if (key) keep.add(key)
    }
  }
  const prefix = `${id}|`
  let dropped = false
  const snapshots: Record<string, BoardSnapshot> = {}
  for (const [k, v] of Object.entries(s.snapshots)) {
    if (k.startsWith(prefix) && !keep.has(k)) { dropped = true; continue }
    snapshots[k] = v
  }
  const snapshotErrors: Record<string, string> = {}
  for (const [k, v] of Object.entries(s.snapshotErrors)) {
    if (k.startsWith(prefix) && !keep.has(k)) { dropped = true; continue }
    snapshotErrors[k] = v
  }
  for (const k of [...snapshotFailed]) {
    if (k.startsWith(prefix) && !keep.has(k)) { snapshotFailed.delete(k); dropped = true }
  }
  if (dropped) useBoardStore.setState({ snapshots, snapshotErrors })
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
   *
   * `opts.history === false` = **沿用上一条撤销入口**（P2-C 生成意图）：只换文档、标脏、
   * 排保存，不往 past 里再塞一份。这样 N 次落位 + 最后建组只占一条历史，Cmd+Z 一次
   * 回到生成前（契约 §1.4）。public action 的语义一个都没变 —— 这个参数只在内部用。
   */
  const commitBoard = (
    board: BoardDoc,
    extra: Partial<BoardState> = {},
    opts: { history?: boolean } = {},
  ): void => {
    const s = get()
    const push = opts.history !== false
    // 撤销/删除可能让"打开着的那条评论"消失：评论卡不能指向一条已经不存在的评论
    //（它会渲染成一个空壳，而且按钮全部无效）。与 selection 同一个纪律：写入时就 prune。
    const active = s.activeCommentId && board.comments?.some((c) => c.id === s.activeCommentId)
      ? s.activeCommentId
      : undefined
    set({
      board,
      ...(push ? { past: [...s.past, s.board].slice(-HISTORY_MAX) } : {}),
      // 任何一次新编辑都让 redo 作废：沿用历史入口时也一样（future 不是文档内容）。
      future: [],
      selection: pruneSelection(board, s.selection),
      activeCommentId: active,
      dirty: true,
      note: '',
      ...extra,
    })
    scheduleSave(true)
  }

  /**
   * 把一块世界坐标矩形完整放进视口。
   *
   * 为什么不用 `fitToView()`（整板包围盒）：展开后用户要看的是**这一面矩阵**，板上
   * 若还有一张被拖远的卡片，整板 fit 会把 8 个格子缩成邮票。`fitViewport` 已经把
   * k 夹到 ≤1 并留 64px 边距，所以"矩阵比画布小"时也不会被放大成马赛克。
   *
   * 尺寸还没量好（size < 40）时置 `needFit`：BoardCanvas 量到尺寸后会自己 fit 一次，
   * 绝不用 0 尺寸算出一个 NaN 视口。
   */
  const fitFrameInView = (bounds: BoardFrame | null): void => {
    const size = get().size
    if (!bounds || size.w < 40 || size.h < 40) {
      set({ needFit: true })
      return
    }
    set({ viewport: fitViewport(bounds, size), needFit: false })
  }

  const fitGroupInView = (board: BoardDoc, groupId: string): void => {
    fitFrameInView(groupBounds(board, groupId))
  }

  /** 单节点的包围盒（生成意图只落位了 1 个时用它 fit）。 */
  const frameOfNode = (board: BoardDoc, nodeId: string): BoardFrame | null => {
    const node = board.nodes.find((n) => n.id === nodeId)
    if (!node) return null
    return isArtifactNode(node)
      ? node.frame
      : { x: node.x, y: node.y, w: node.w, h: node.h }
  }

  /**
   * 落位后**立刻**落盘（契约 §1.4：用户关掉应用不许丢结果）。
   *
   * 为什么不直接等 `scheduleSave` 的 1.2s 防抖：生成是"Agent 正在往外发版本"的窗口，
   * 用户很可能在这几秒里切走/关窗。先取消防抖、再走既有的 saveArtifactNow（它自带
   * saving 排队、CAS、文档令牌），比另开一条写盘路径安全。
   */
  const flushSave = (): void => {
    if (saveTimer) {
      clearTimeout(saveTimer)
      saveTimer = undefined
    }
    const cur = get()
    if (!cur.open || !cur.ready || cur.loading || cur.error || cur.conflict) return
    void cur.saveArtifactNow()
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
    schemaUpgraded: false,
    covers: {},
    snapshots: {},
    snapshotErrors: {},
    artifactNodeHealth: {},
    artifactNodeMeta: {},
    healthBusy: {},
    healthAllBusy: false,
    past: [],
    future: [],
    size: { w: 0, h: 0 },
    needFit: false,
    askOpen: false,
    proposal: null,
    agentBusy: false,
    agentNote: '',
    generation: null,
    liveByBoard: {},
    live: undefined,
    canvasLive: initialCanvasLive(),
    compare: null,
    commentMode: false,
    commentDraft: null,
    activeCommentId: undefined,
    commentsPanelOpen: false,
    showResolvedComments: false,
    commentError: '',

    openArtifact: async (req) => {
      const seq = beginDoc()
      // 换板 = 生成意图作废（契约 §1.2）：占位格属于**上一块板**，nodeId 在新板上没有意义。
      // 已落位的节点早已各自 commit + 落盘，这里只丢临时态。
      dropGeneration()
      // Board 与白板都是右栏整页：打开一个，另一个必须让位（否则两块页面抢同一块画布）。
      useWhiteboardStore.getState().closeWhiteboard()
      // 换板 = 旧映射作废（nodeId 只在它自己那块板上唯一）。
      useAppStore.getState().clearBoardFocus()
      // 换板 = 旧 LiveView 会话作废：句柄先收（回调不许再落到新板上），再丢掉旧会话。
      // 视图本身按池规则留着（它属于旧板，用户可能回去）；休眠由 embed.ts 的 TTL 扫描管。
      for (const boardId of Object.keys(get().liveByBoard)) releaseLiveHandles(boardId)
      // 换板 = 画布 live 目标作废（nodeId 只在它自己那块板上唯一）。控制器在 open 变成
      // false / nodeId 清空时会 render:close，所以这里只清状态与世代。
      resetCanvasLive('board-switched')
      clearAgentBusy()
      set({
        // 换板 = 对比作废（旧 groupId 在新板上没有意义，旧视口也不该被恢复）。
        compare: null,
        // 换板 = 生成意图作废（上面 dropGeneration 已经清过；这里再写一次是给
        // 并发路径兜底：意图必须与它那块板同生共死）。
        generation: null,
        // 换板 = 评论的临时态作废（草稿的钉点是旧板的世界坐标；打开着的卡片指向旧板的
        // 评论 id）。评论本身是文档内容，随 board 一起换掉。
        commentMode: false,
        commentDraft: null,
        activeCommentId: undefined,
        commentsPanelOpen: false,
        // 换板 = 回到默认筛选（"显示已解决"关掉）。它是**看这块板**的临时视角，不是
        // 用户偏好：留着上一次的勾选，新板一打开就会冒出几条已解决的钉点，
        // 与"已解决默认隐藏"（契约 §2.3）给人的预期相反。
        showResolvedComments: false,
        commentError: '',
        open: true,
        source: { ...req },
        liveByBoard: {},
        live: undefined,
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
        // 换板 = 上一块板的提案作废（同 closeBoard 的理由：ops 是相对旧板算的）。
        proposal: null,
        past: [],
        future: [],
        needFit: false,
        version: req.version > 0 ? req.version : undefined,
        versionId: undefined,
        schemaUpgraded: false,
        // 换板 = 旧健康表作废：nodeId 只在它自己那块板上唯一，留着会让顶部计数把
        // 上一块板的节点算进来（而且新板的节点还没检查过）。
        artifactNodeHealth: {},
        artifactNodeMeta: {},
        healthBusy: {},
        healthAllBusy: false,
        // 换板 = 旧快照作废（整页图是 MB 级；键里虽有 artifactId，跨板攒着只烧内存）。
        ...clearSnapshots(),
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
        // 读到旧 schema = 只是信息（保存时会写 2）。**不**因为它是旧板就自动存盘：
        // 那会让"打开看一眼"产生一个新版本（计划 §4.6.4）。
        schemaUpgraded: r.schemaUpgraded === true,
        selection: [],
        needFit: !savedViewport,
      })
      // 加载完成后再对账：先让画布立起来，健康状态是"第二帧"的事（不阻塞 ready）。
      void get().refreshNodeHealth()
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
        schemaUpgraded: r.schemaUpgraded === true,
        error: '',
        note: '',
      })
      // 重载后版本可能整体变了（别人发布/冲突丢弃本地修改）：健康表跟着重算。
      void get().refreshNodeHealth()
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
          drainPendingPublish()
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
          // 保存成功 = 磁盘上已经是 schema 2（写一律 2），"读到旧板"这条信息就过期了。
          schemaUpgraded: false,
        })
        // 保存期间到达的 Agent 发布：现在补做（否则画布永远停在旧版，只能手动重载）。
        drainPendingPublish()
        if (saveQueued) {
          saveQueued = false
          void get().saveArtifactNow()
        }
      } catch (e) {
        if (seq !== docSeq || docToken !== token) return
        set({ saving: false, error: errText(e) })
        drainPendingPublish()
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
      // 生成意图随板作废：**先**只丢临时态，再走下面的 clearAgentBusy —— 否则
      // clearAgentBusy 的「Ask 结束」钩子会往一块正在关闭的板上建组、写历史。
      dropGeneration()
      // 关页即作废：在途 get/save 回包与定时器都不许再改 store。
      beginDoc()
      // FocusView 映射随板作废：留着会让旧标签的 DOM 选区继续被当成「这块板上的节点」。
      useAppStore.getState().clearBoardFocus()
      // 会话收尾：先把句柄清掉再写 closed（顺序反了，回调会在会话关掉之后仍改 store）。
      if (s.live && s.live.state !== 'closed') liveEvent({ type: 'BOARD_CLOSED' })
      if (s.source) releaseLiveHandles(s.source.artifactId)
      // 画布 live 同一条纪律：推进世代（在途的 preview/open 回包作废）+ 清空切片。
      // 原生视图的 render:close 由控制器的卸载清理发（它才知道 sessionId）。
      resetCanvasLive('board-closed')
      clearAgentBusy()
      set({
        compare: null,
        open: false,
        saving: false,
        conflict: false,
        conflictVersion: undefined,
        focusedNodeId: undefined,
        askOpen: false,
        boardAskDraft: undefined,
        generation: null,
        // 提案随板作废：它的 ops 是相对**这块板**算的，留着下一块板打开时会显示一个
        // 点不动的「应用」（applyOps 会全跳过），比没有提案更糟。
        proposal: null,
        agentNote: '',
        note: '',
        live: undefined,
        liveByBoard: {},
        // 健康表随板作废（与 openArtifact 的预清空对称）：关板后旧 nodeId 不该继续
        // 出现在任何计数里，重新打开时会重算。
        artifactNodeHealth: {},
        artifactNodeMeta: {},
        healthBusy: {},
        healthAllBusy: false,
        // 关板即释放整页图（重新打开会按新键重取；主进程落盘缓存仍然命中，不重截）。
        ...clearSnapshots(),
        // 关板 = 评论的临时态一起收（草稿/卡片/面板都是"看着这块板"才有意义的东西）。
        commentMode: false,
        commentDraft: null,
        activeCommentId: undefined,
        commentsPanelOpen: false,
        showResolvedComments: false,
        commentError: '',
      })
    },

    returnToBoard: () => {
      const s = get()
      // 没有来源 = 从来没有一块板（或已关闭到无文档），返回一个空壳没有意义。
      if (!s.source) return
      // 回到画布 = 离开 FocusView。A0 起统一走 exitLive：它会先收句柄、再隐藏原生视图
      //（只隐藏不销毁）、清映射，然后才把页面还给画布 —— 顺序错了会出现"先销毁视图、
      // 再收到选区事件、写入已失效 srcPath 的 ref"（§3.3 的清理顺序）。
      get().exitLive({ toBoard: true, reason: 'user' })
    },

    // —— LiveView（A0）：focusNode 是同名薄壳，实现在 enterLive ——
    //
    // 为什么保留 `focusNode` 这个名字：画布双击、选区条、「打开」「设计」按钮、键盘
    // Enter 与原生 e2e 都调它。换名字等于把一条已经验收的链路重开一遍，而语义没变。
    focusNode: (nodeId, opts) => {
      void get().enterLive(nodeId, opts)
    },

    enterLive: async (nodeId, opts) => {
      const s = get()
      const node = s.board.nodes.find((n) => n.id === nodeId)
      if (!node || !isArtifactNode(node)) return
      const ref = node.artifact
      const boardId = s.source?.artifactId ?? ''
      if (!boardId) return
      // 进 FocusView = 画布上的原生视图必须让位：两个 WebContentsView 同时可见时，
      // 后建的那个不保证在上面（C1），用户会看到两块页面叠在一起。
      if (s.canvasLive.nodeId || s.canvasLive.sessionId) get().exitCanvasLive('focus-view')
      const seq = docSeq
      const entry = normEntryPath(opts?.entry) || ref.entry
      const health = s.artifactNodeHealth[node.id]
      // 入口失效的节点不许进 LiveView（P1-6）：预览宿主会 404 出一张空白页，用户只
      // 会觉得"这个产物坏了"。明确说清"那块板不在这一版里"，并把修复动作留在板上
      //（打开默认入口 / 选择画板）—— 那两个动作会带着 entry 覆盖再走一次这里。
      if (!opts?.entry && health?.entry === 'missing') {
        set({
          selection: [node.id],
          note: '',
          error: i18nT('bd.health.entryBlocked').replace('{entry}', ref.entry || node.id),
        })
        return
      }
      // 版本被回收（计划 §9 的 pruned / 验收 L5）：双击**不建视图**。
      // 建了就是一张 404 空白页，而用户没有任何东西能把"白屏"和"这一版已被保留策略
      // 回收"联系起来。出口留在节点上（打开最新版 / 改为跟随最新）。
      if (health?.version === 'pruned') {
        set({ selection: [node.id], note: '', error: i18nT('bd.live.prunedBlocked') })
        return
      }
      // 单例（§3.3）：同一块板同一时刻只有一个会话。切节点 = 先释放旧视图（**不销毁**，
      // 池子留着），再把 epoch 推一格 —— 旧节点那条链上的定时器与迟到回包都会因为
      // epoch 对不上被丢弃（§15.9 的反例正是这里：两个裸 setTimeout 会把设计模式
      // 打到已经失焦的 srcPath 上）。
      if (s.live && s.live.target.nodeId !== nodeId) get().exitLive({ toBoard: false, reason: 'user' })
      const epoch = ++liveEpochSeq
      const resolved = await resolveLiveVersion(ref)
      if (seq !== docSeq || !get().source) return
      // 等待期间用户又点了别的节点 / 退出了：这一次的结果作废（不写 store、不开标签）。
      if (epoch !== liveEpochSeq) return
      if (!resolved.ok) {
        // 拿不到 latest 就不打开（空白预览页比"留在板上看错误"更糟）。
        set({
          selection: [node.id],
          note: '',
          error: i18nT('bd.focusLatestUnknown').replace('{err}', resolved.error),
        })
        return
      }
      const srcPath = artifactSrcPath(ref.artifactId, resolved.version)
      const target: LiveTarget = {
        boardId,
        nodeId: node.id,
        artifactId: ref.artifactId,
        version: ref.version,
        resolvedVersion: resolved.version,
        entry,
        srcPath,
        sid: useAppStore.getState().activeSessionId ?? '',
      }
      commitLive({ target, state: 'mounting', epoch, since: Date.now() })
      // 先收起 Board 页：右栏要让位给产物标签（Phase 2A 的 FocusView = 现有 Artifact 标签）。
      set({ focusedNodeId: node.id, selection: [node.id], open: false, note: '', error: '' })
      // SelectionRef 接线（Phase 3 §5.5）：把「标签 srcPath → 板上节点」写进 App store。
      // 两个键都写：`@0` 的语义路径（follow latest = 没有版本键，发布后 rebase 会切到
      // 它）与解析后的 `@latest`（此刻实际打开的标签），两者指向同一个节点 —— 身份是
      // 节点，不是标签。
      useAppStore.getState().setBoardFocus({
        srcPaths: [artifactSrcPath(ref.artifactId, ref.version), srcPath],
        boardId,
        nodeId: node.id,
      })
      let r: { ok: boolean; error?: string }
      try {
        r = await useAppStore.getState().openArtifactTab(ref.artifactId, { version: resolved.version, entry })
      } catch (e) {
        r = { ok: false, error: errText(e) }
      }
      if (epoch !== liveEpochSeq) return
      if (!r.ok) {
        // 打开失败：回到 Board 并把原因贴上去 —— 不能把用户留在一块白页上。
        commitLive(undefined)
        useAppStore.getState().clearBoardFocus()
        set({
          open: true,
          focusedNodeId: undefined,
          error: i18nT('bd.focusFail').replace('{err}', r.error ?? ''),
        })
        return
      }
      // 回执到了：mounting → loading。视图 id 由 viewIdFor 反查后补上（回执里没有 id，
      // 而 embed-nav 的推送晚于回执，所以必须短轮询）。
      const afterOpen = get().live
      if (afterOpen && afterOpen.epoch === epoch && afterOpen.state === 'mounting') {
        liveEvent({ type: 'VIEW_CREATED', viewId: '' })
      }
      viewIdFor(boardId, epoch, srcPath)
      if (!opts?.design) return
      // 「设计」直接进 Design Mode：等 openArtifactTab 把能力对象写进 store 后再开。
      // 刚建好的视图可能还没进池，前几次拿不到就短重试；能力为 none 时如实说原因，
      // 不把按钮点成"按下了但没反应"。两个定时器都过 liveTimeout（epoch 守卫）。
      const enable = (attempt = 0): void => {
        const d = useAppStore.getState().artifactDesign[srcPath]
        if (!d) {
          if (attempt < 12) liveTimeout(boardId, epoch, () => enable(attempt + 1), 80)
          return
        }
        if (d.capability.mode === 'none' || d.capability.editable === false) {
          useAppStore.getState().showToast(i18nT('bd.design.unsupported'), 'error')
          return
        }
        if (d.wanted || d.enabled) return
        void useAppStore.getState().toggleArtifactDesign(srcPath)
      }
      liveTimeout(boardId, epoch, () => enable(), 60)
    },

    exitLive: (opts) => {
      const s = get()
      const toBoard = opts?.toBoard !== false
      const reason = opts?.reason ?? 'user'
      const live = s.live
      const boardId = s.source?.artifactId ?? ''
      if (!live) {
        // 幂等：返回条可能被点两次，或者会话已经因为关标签收尾了 —— 只要还在
        // FocusView 里就仍然要把页面还给画布。
        if (toBoard && s.source && !s.open) set({ open: true, focusedNodeId: undefined })
        return
      }
      // ① 句柄先收（§15.9 的顺序）：定时器与订阅不许在视图收掉之后还改 store。
      if (boardId) releaseLiveHandles(boardId)
      // ② 隐藏原生视图：视图**保活**（池化 + TTL 休眠），但绝不能浮在 Board 上面。
      //    这里退回全局 embedHide（§7.2 的「否则退回 embedHide」）：同一时刻只有一个
      //    live 视图，按 id 的可见性入口属于 B1，本阶段不新增 IPC。
      void bridge?.embedHide?.()
      // ③ 映射：只在真的回板 / 关闭时清。切节点时新会话马上会重写它，先清反而让
      //    返回条闪一下。
      if (toBoard || reason !== 'user') useAppStore.getState().clearBoardFocus()
      // ④ 会话状态
      if (reason === 'board-closed') {
        liveEvent({ type: 'BOARD_CLOSED' })
      } else if (reason === 'tab-closed') {
        liveEvent({ type: 'TAB_CLOSED' })
      } else if (nextLiveState(live.state, { type: 'HIDE' })) {
        // crashed / publishing 之类没有 HIDE 出边的状态：保持原状态（崩溃现场是证据，
        // 回到板上仍然要显示「页面已停止」），不硬拽成 ready。
        liveEvent({ type: 'HIDE' })
      }
      // ⑤ 页面归属
      if (reason === 'board-closed') return
      set({
        open: toBoard,
        focusedNodeId: undefined,
        ...(reason === 'tab-closed' ? { note: i18nT('bd.live.tabClosed') } : {}),
      })
      if (toBoard) useAppStore.getState().setRightMaximized(true)
    },

    // —— 画布内单 hot live（P1-C1）——
    //
    // 这里只做**意图与写入口**：几何要 DOM（页面区矩形）、挂载要 IPC（preview/open）、
    // rect 同步要 rAF —— 三件都在 `BoardCanvasLive` 里。store 持有会话与世代，
    // 好处是"谁在 live"对所有组件是一个可订阅的事实（徽标/角标/键盘/Esc 都只读它）。
    enterCanvasLive: (nodeId, opts) => {
      const s = get()
      const id = String(nodeId ?? '')
      if (!id) return
      const node = s.board.nodes.find((n) => n.id === id)
      // 只有产物节点能 live：卡片/白板元素没有页面可交互。
      if (!node || !isArtifactNode(node)) return
      const cur = s.canvasLive
      // 同节点重复点击：幂等（除非调用方明确要按新 key 重挂）。
      if (!opts?.force && cur.nodeId === id && cur.state !== 'closed' && cur.state !== 'idle') return
      // 换 live 目标 = 旧节点的设计会话必须收（I2：设计会话必然属于当前 live 节点）。
      // 这里不做"静默切换"：会话收掉，用户会看到 dock 消失；下一次点「设计」才在新节点上开。
      const cd = useAppStore.getState().canvasDesign
      if (cd.nodeId && cd.nodeId !== id) useAppStore.getState().exitCanvasDesign('live-switch')
      // 换目标 = 旧会话立刻作废：先推进世代（迟到的回包全部丢弃），旧视图由控制器
      // 按 `closed` 收尾；快照一直在下面，所以中间不会出现空白帧（I15）。
      //
      // **不动 selection**：选择语义属于 pointerdown（含 ⇧ 追加 / ⌥ 减选）。这里再写一次
      // 会把 ⇧ 追加的多选收拢成单选，而且"点空白清选区"之后 live 目标也不该跟着消失。
      set({ canvasLive: applyCanvasLive(cur, { type: 'target', epoch: nextCanvasLiveEpoch(), nodeId: id }) })
    },

    exitCanvasLive: (reason = 'escape') => {
      const cur = get().canvasLive
      // 退出 live = 设计会话必然结束（页内 Inspector 随视图一起消失）。
      const cd = useAppStore.getState().canvasDesign
      if (cd.nodeId && (!cur.nodeId || cd.nodeId === cur.nodeId)) useAppStore.getState().exitCanvasDesign(reason)
      if (!cur.nodeId && !cur.sessionId) {
        if (cur.state !== 'idle' || cur.reason !== reason) {
          set({ canvasLive: { ...cur, state: 'idle', reason } })
        }
        return
      }
      set({ canvasLive: applyCanvasLive(cur, { type: 'exit', epoch: nextCanvasLiveEpoch(), reason }) })
    },

    canvasLiveEvent: (ev) => {
      const cur = get().canvasLive
      // 世代/会话守卫统一在纯层做：这里只负责"读-算-写"。
      if (isCanvasLiveStale(cur, 'epoch' in ev ? ev.epoch : undefined)) return
      const next = applyCanvasLive(cur, ev)
      if (next === cur) return
      set({ canvasLive: next })
    },

    canvasLiveVersionOf: (nodeId) => {
      const s = get()
      const node = s.board.nodes.find((n) => n.id === nodeId)
      if (!node || !isArtifactNode(node)) return 0
      return effectiveVersionFor(
        node.artifact,
        useAppStore.getState().artifacts.items,
        node.artifact.artifactId,
        s.artifactNodeMeta[nodeId]?.latest,
      )
    },

    resolveCanvasLiveTarget: async (nodeId) => {
      const s = get()
      const node = s.board.nodes.find((n) => n.id === nodeId)
      if (!node || !isArtifactNode(node)) return { ok: false, reason: 'node-gone' }
      const workspace = s.source?.workspace ?? useAppStore.getState().workspace ?? ''
      if (!workspace) return { ok: false, reason: 'mount-failed', code: 'NO_WORKSPACE' }
      if (s.artifactNodeHealth[nodeId]?.entry === 'missing') {
        return { ok: false, reason: 'mount-failed', code: 'ENTRY_MISSING' }
      }
      const ref = node.artifact
      if (!ref.artifactId) return { ok: false, reason: 'mount-failed', code: 'BAD_REF' }
      const known = get().canvasLiveVersionOf(nodeId)
      const resolved = known > 0
        ? ({ ok: true, version: known } as const)
        : await resolveLiveVersion(ref)
      if (!resolved.ok) return { ok: false, reason: 'version-unresolved', code: resolved.error }
      // 解析出来的 latest 落进健康表：下一帧的同步决策就能算出 RenderKey（I3）。
      if (isFollowLatest(ref) && resolved.version > 0) {
        set((st) => ({
          artifactNodeMeta: {
            ...st.artifactNodeMeta,
            [nodeId]: { ...(st.artifactNodeMeta[nodeId] ?? {}), latest: resolved.version },
          },
        }))
      }
      const viewport = effectiveArtifactViewport(ref.viewport, node.frame)
      const entry = normEntryPath(ref.entry)
      if (!entry) return { ok: false, reason: 'mount-failed', code: 'ENTRY_MISSING' }
      return {
        ok: true,
        target: {
          workspace,
          boardId: s.source?.artifactId ?? '',
          nodeId,
          artifactId: ref.artifactId,
          version: resolved.version,
          entry,
          viewport: { w: viewport.w, h: viewport.h },
        },
      }
    },

    // —— 画布内 Design Mode（P1-D1） ——
    requestCanvasDesign: async (nodeId) => {
      const s = get()
      const id = String(nodeId ?? '')
      const app = useAppStore.getState()
      const deny = (code: string, key: string): CanvasDesignResult => {
        const reason = i18nT(key)
        app.showToast(i18nT('bd.canvasDesign.blocked').replace('{reason}', reason), 'error')
        return { ok: false, code, error: reason }
      }
      const node = s.board.nodes.find((n) => n.id === id)
      if (!node || !isArtifactNode(node)) return deny('NO_NODE', 'bd.canvasDesign.code.noNode')
      // 单一 active frame（I2）：设计只允许发生在**当前 live 目标**上。别的节点即便在
      // 画布选区里也不许进入 —— 跨 frame 设计会让"一块板一个 DesignSession"当场破掉。
      const live = s.canvasLive
      if (live.nodeId !== id || live.state !== 'live' || !live.sessionId) {
        return deny('NOT_LIVE', 'bd.canvasDesign.code.notLive')
      }
      const version = s.canvasLiveVersionOf(id)
      if (version <= 0) return deny('NO_VERSION', 'bd.canvasDesign.code.noVersion')
      const boardId = s.source?.artifactId ?? ''
      if (!boardId) return deny('NO_NODE', 'bd.canvasDesign.code.noWorkspace')
      return await app.enterCanvasDesign({
        boardId,
        nodeId: id,
        artifactId: node.artifact.artifactId,
        version,
        entry: node.artifact.entry,
        title: String(node.artifact.label ?? '').trim() || node.artifact.artifactId,
      })
    },

    rebaseCanvasDesignNode: (nodeId, version) => {
      const s = get()
      const v = Math.floor(Number(version) || 0)
      const id = String(nodeId ?? '')
      if (!id || v <= 0) return
      const node = s.board.nodes.find((n) => n.id === id)
      if (!node || !isArtifactNode(node)) return
      const artifactId = node.artifact.artifactId
      if (!isFollowLatest(node.artifact)) {
        // pinned：推进引用（进历史 + 保存 + 丢旧快照 + 健康重算都在既有 action 里）。
        get().updateArtifactNodeVersion(id, v)
        return
      }
      // follow latest：**不写** artifact.version（G4：那等于把 follow 偷偷改成 pin）。
      // 只把"最新版记忆"前移并失效旧快照 —— 有效版本 = latest，节点下一帧就按新图决策。
      set((st) => ({
        artifactNodeMeta: { ...st.artifactNodeMeta, [id]: { ...(st.artifactNodeMeta[id] ?? {}), latest: v } },
        covers: dropCovers(artifactId),
        ...dropSnapshots(artifactId),
      }))
      syncCoverHealth()
      void get().refreshNodeHealth()
    },

    resumeLive: () => {
      const s = get()
      const live = s.live
      if (!live || !isLiveActive(live.state)) return
      const boardId = s.source?.artifactId ?? ''
      if (!boardId) return
      const app = useAppStore.getState()
      // 会话对象**原样保留**（epoch / state / viewId 都不动）：这是"回到那个视图"，
      // 不是"再进一次"。推进 epoch 会让那条链上还在跑的定时器与回包全部作废 —— 而它们
      // 属于同一个会话，作废之后视图 id 永远补不上。
      set({
        open: false,
        focusedNodeId: live.target.nodeId,
        selection: [live.target.nodeId],
        note: '',
        error: '',
      })
      // 映射要恢复：回画布时被 clearBoardFocus 清掉了，而 Ask 的选区链路与返回条都靠它。
      app.setBoardFocus({
        srcPaths: [artifactSrcPath(live.target.artifactId, live.target.version), live.target.srcPath],
        boardId,
        nodeId: live.target.nodeId,
      })
      app.setRightMaximized(true)
      // 右栏要显示的是**那条产物标签**（用户可能已经在板上切到过别的标签）。
      // 视图 id 也顺手补一次：标签在 = 视图在（同一次同步里写入，不额外发 IPC）。
      const scope = tabScopeKey(app)
      const tab = (app.tabsByScope[scope]?.tabs ?? []).find(
        (t) => t.kind === 'web' && t.srcPath === live.target.srcPath,
      )
      if (tab) {
        app.activateTab(tab.id)
        return
      }
      // 标签不在了（池子回收后没恢复 / 关闭通知没到）：按**同一个已解析版本**重开。
      // 仍然不新建会话、不推进 epoch —— 它属于同一个会话，回来的回包应当被接受。
      void app.openArtifactTab(live.target.artifactId, {
        version: live.target.resolvedVersion,
        entry: live.target.entry,
      })
    },

    reloadLive: async () => {
      const live = get().live
      if (!live) return
      if (!nextLiveState(live.state, { type: 'RELOAD' })) {
        console.warn('[live] 当前状态不能重载', live.state)
        return
      }
      liveEvent({ type: 'RELOAD' })
      const viewId = live.viewId
      if (!viewId) return
      // 同 id 重建（崩溃）或 reload（正常）：不新建标签，用户的标签身份不变。
      let err = ''
      try {
        const r = await bridge?.embedReloadTarget?.(viewId)
        if (!r?.ok) err = r?.error ?? ''
      } catch (e) {
        err = errText(e)
      }
      if (!err) return
      const cur = get().live
      if (!cur || cur.epoch !== live.epoch) return
      liveEvent({ type: 'LOAD_FAIL', error: err }, { error: { code: 'RELOAD_FAIL', message: err, at: Date.now() } })
    },

    setLiveState: (state, patch) => {
      const cur = get().live
      if (!cur) return
      commitLive({ ...cur, ...patch, state, ...(state === cur.state ? {} : { since: Date.now() }) })
    },

    onLiveCrash: (reason) => {
      const cur = get().live
      // crashed 是终态里的"可恢复终态"：重复事件只更新原因，不重播（role=alert 只播一次）。
      if (!cur || cur.state === 'crashed' || cur.state === 'closed') return
      const error = { code: 'PROCESS_GONE', message: reason, at: Date.now() }
      if (nextLiveState(cur.state, { type: 'PROCESS_GONE', reason })) {
        liveEvent({ type: 'PROCESS_GONE', reason }, { error })
      } else if (nextLiveState(cur.state, { type: 'LOAD_FAIL', error: reason })) {
        // mounting 没有 PROCESS_GONE 出边（视图还没建出来）：按"加载失败"收尾。
        liveEvent({ type: 'LOAD_FAIL', error: reason }, { error })
      } else {
        // 其它状态（pruned/closed）不收崩溃事件：视图已经不该存在了。
        console.warn('[live] 当前状态不收崩溃事件', cur.state)
      }
    },

    onLivePublished: (artifactId, version) => {
      const cur = get().live
      if (!cur || !artifactId || !(version > 0)) return
      if (cur.target.artifactId !== artifactId) return
      if (version <= cur.target.resolvedVersion) return
      // Q2（2026-11-22 决策）：follow latest 节点在别处发布后**不自动跳**，只提示
      // "有新版本"，用户点重载才换。pinned 节点同理 —— 静默换版会让"我正在看 v3"
      // 变成"我以为是 v3 其实在看 v5"。
      const notice = { code: 'NEW_VERSION', message: String(version), at: Date.now() }
      // 闲置态（已经回到板上）顺带进 stale；正在看/正在编辑时只记提示，不动状态 ——
      // 把 editing 拽成 stale 会让设计工具条凭空消失。
      if (cur.state === 'ready') get().setLiveState('stale', { error: notice })
      else commitLive({ ...cur, error: notice })
    },
    setAskOpen: (open) => set({
      askOpen: open,
      agentNote: open ? get().agentNote : '',
      // 关掉输入条 = 放弃这条待提交的评论：留着它会在下次打开时"补发"一条用户
      // 早就关掉的请求（面板上看起来像自己动了一下）。
      ...(open ? {} : { boardAskDraft: undefined }),
    }),

    setBoardAskDraft: (draft) => set({ boardAskDraft: draft }),

    setProposal: (p) => set({ proposal: p }),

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

    // —— P2-C 生成意图 ——
    //
    // 全部实现都在这里，画布与输入条只调 action：占位格是临时态，落位/建组是文档动作，
    // 两者的分界必须在 store 里只有一处（否则"占位进历史""落位不进历史"迟早各说一套）。

    startGeneration: (input = {}) => {
      const s = get()
      if (!s.ready || !s.source) return { ok: false, error: 'not-ready' }
      // 一次只跑一条意图；busy 时也不许开新的（两条意图会抢同一串发布事件）。
      if (s.agentBusy || s.generation) return { ok: false, error: 'busy' }
      // 入口纪律（契约 §1.2）：必须**恰好**选中一个 artifact 节点。
      if (s.selection.length !== 1) return { ok: false, error: 'need-source' }
      const node = s.board.nodes.find((n) => n.id === s.selection[0])
      if (!node || !isArtifactNode(node)) return { ok: false, error: 'need-source' }
      const artifactId = node.artifact.artifactId
      if (!artifactId) return { ok: false, error: 'need-source' }
      // 源节点引用的是**这块板自己**：board.json 每次保存都会发 artifact_published，
      // 那会被当成"新版本到了"。这种意图永远分不清生成结果与保存回声，直接拒绝。
      if (artifactId === s.source.artifactId) return { ok: false, error: 'self-reference' }
      const items = useAppStore.getState().artifacts.items
      const baseVersion = resolvedArtifactVersion(node.artifact, latestVersionOf(items, artifactId))
      // 没有基线版本就分不出"哪个是新的"：宁可不开，也不许把历史版本当成生成结果。
      if (!(baseVersion > 0)) return { ok: false, error: 'no-version' }
      const count = clampGenCount(input.count)
      const intent: GenerationIntent = {
        id: freshGenerationId(s.board),
        boardId: s.source.artifactId,
        sourceNodeId: node.id,
        artifactId,
        baseVersion,
        entry: node.artifact.entry,
        ...(node.artifact.display ? { display: node.artifact.display } : {}),
        ...(node.artifact.viewport ? { viewport: { ...node.artifact.viewport } } : {}),
        count,
        // 风格名走 i18n（en 侧 `Style i`）：label 同时是变体组的 style 坐标，两侧必须一致。
        slots: planGenerationSlots(node.frame, count, (i) => generationStyleLabel(i, i18nT('bd.gen.style'))),
        landed: [],
        brief: String(input.brief ?? '').replace(/\s+/g, ' ').trim().slice(0, 500),
        startedAt: Date.now(),
      }
      clearGenTimer()
      const ms = typeof input.timeoutMs === 'number' && input.timeoutMs > 0 ? input.timeoutMs : GEN_TIMEOUT_MS
      genTimer = setTimeout(() => {
        genTimer = undefined
        const cur = useBoardStore.getState()
        // 只收自己这一条：用户可能已经取消并又发起了一次（id 不同 = 不是我的闹钟）。
        if (cur.generation?.id !== intent.id) return
        cur.finishGeneration('timeout')
        // 到点还在 busy = 这次 Ask 没有任何收尾信号：一起解除，别让输入条永远转圈。
        clearAgentBusy()
      }, ms)
      // 只动临时态：不 commit、不标脏、不排保存。
      set({ generation: intent, note: '' })
      return { ok: true, intent }
    },

    cancelGeneration: () => {
      const s = get()
      if (!s.generation) return
      // 取消 = 清剩余占位；已落位保留（≥2 时建组）。显式动作不弹错误提示。
      get().finishGeneration('cancel')
      // Ask 那边可能还在跑，但这次意图已经结束：busy 留着只会让输入条一直转圈。
      clearAgentBusy()
    },

    finishGeneration: (reason) => {
      const s = get()
      const g = s.generation
      if (!g) return
      if (finishingGeneration) return
      finishingGeneration = true
      clearGenTimer()
      try {
        // board-closed：板已经不是那块板了，只丢临时态（已落位的节点各自 commit 过，
        // 也各自排过保存；这里再写一次就是往别人的板上写）。
        const ids = reason === 'board-closed' ? [] : landedNodeIds(g, s.board)
        let board = s.board
        let groupId = ''
        if (ids.length >= 2) {
          const r = createVariantGroup(board, ids, {
            axis: 'style',
            layout: { mode: 'row', gap: GEN_GROUP_GAP },
          })
          // 组必须自洽（成员/坐标轴/重复 style）；不自洽就只留节点 —— 坏组会挡住下一次保存。
          if (r.ok && r.groupId && !variantGroupIssues(r.board, { groupIds: [r.groupId] }).length) {
            groupId = r.groupId
            board = r.board
            // 建组沿用同一条撤销入口：整次生成只占一条历史（契约 §1.4）。
            commitBoard(board, { generation: null }, { history: false })
          }
        }
        if (!groupId) set({ generation: null })
        // 到齐（或取消/超时后仍有落位）时把结果放进视口：用户要看到的是这一排风格。
        if (groupId) fitGroupInView(board, groupId)
        else if (ids.length === 1) fitFrameInView(frameOfNode(board, ids[0]))

        const done = ids.length
        const note = reason === 'timeout' || reason === 'ask-end'
          ? (done > 0
            ? i18nT('bd.gen.partial').replace('{done}', String(done)).replace('{total}', String(g.count))
            : i18nT('bd.gen.none'))
          : reason === 'source-gone'
            ? i18nT('bd.gen.sourceGone')
            : ''
        if (note) {
          set({ note })
          // 不许静默：Ask 面板可能已经被用户收起来，这条结果必须在画布上说得清。
          useAppStore.getState().showToast(note, reason === 'source-gone' || done === 0 ? 'error' : 'ok')
        }
        // 意图收尾 = 这次 Ask 也结束了：busy 必须在这里落下。
        // 为什么不能只靠 published handler：最后一个落位会立刻排一次 board 保存，
        // handler 的 `saving` 早退会把这条收尾信号吞掉 —— 之后 BoardAsk 的失败兜底
        // 会拿「没有发布新版本」去收一条**成功**的生成（错误的文案比不提示更糟）。
        // finishingGeneration 置着，所以 clearAgentBusy 的「Ask 结束」钩子不会递归回来。
        if (reason !== 'board-closed') clearAgentBusy()
      } finally {
        finishingGeneration = false
      }
    },

    consumeGenerationPublish: (artifactId, version) => {
      const s = get()
      const g = s.generation
      if (!g) return false
      // 板没准备好 / 已经换板 / 已经关了：临时态作废，绝不把节点落到别的板上。
      if (!s.open || !s.ready || s.loading || !s.source || g.boardId !== s.source.artifactId) {
        dropGeneration()
        return false
      }
      // 自己保存 board.json 的回声（saving 早退之前就要排掉，见 published handler）。
      if (artifactId === s.source.artifactId) return false
      if (artifactId !== g.artifactId) return false
      const src = s.board.nodes.find((n) => n.id === g.sourceNodeId)
      if (!src || !isArtifactNode(src)) {
        // 源节点被删了：这条意图没有意义，收尾（已落位的保留）。
        get().finishGeneration('source-gone')
        return false
      }
      const slot = nextGenerationSlot(g, version)
      if (!slot) return false
      const v = Math.floor(version)
      const node = buildGeneratedNode(g, slot, v, {
        label: generationStyleLabel(slot.index, i18nT('bd.gen.style')),
      })
      // 节点 id 撞上（只可能来自手改文档）：跳过这一格，绝不覆盖已有节点。
      if (s.board.nodes.some((n) => n.id === node.id)) return false
      const landed = [...g.landed, { index: slot.index, nodeId: node.id, version: v }]
      const nextGen: GenerationIntent = { ...g, landed }
      // 第一个落位 = 这次意图的历史入口；后续落位沿用（history:false），
      // 于是 Cmd+Z 一次就回到生成前。
      //
      // 「链断了」的例外：用户在生成期间撤销/删掉了先前的落位节点 —— 那时 past 里
      // 已经不含"生成前"，继续沿用会让这一格撤不回去。链一断就重新压一条历史。
      const chainAlive = g.landed.length > 0
        && g.landed.every((l) => s.board.nodes.some((n) => n.id === l.nodeId))
      commitBoard(
        { ...s.board, nodes: [...s.board.nodes, node] },
        { generation: nextGen },
        { history: !chainAlive },
      )
      // 立刻落盘：用户在这几秒里关窗也不许丢已生成的结果。
      flushSave()
      if (landed.length >= g.count) get().finishGeneration('complete')
      return true
    },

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

    moveNodes: (updates) => {
      if (!updates.length) return
      const s = get()
      // 一条 Map 查表 + 一次 nodes.map：顺序与 moveNode 逐条调用完全一致（都按 nodes 顺序）。
      const want = new Map<string, { x: number; y: number }>()
      for (const u of updates) want.set(u.id, u)
      let changed = false
      const nodes = s.board.nodes.map((n): BoardNode => {
        const u = want.get(n.id)
        if (!u) return n
        if (isArtifactNode(n)) {
          if (n.frame.x === u.x && n.frame.y === u.y) return n
          changed = true
          return { ...n, frame: { ...n.frame, x: u.x, y: u.y } }
        }
        if (n.x === u.x && n.y === u.y) return n
        changed = true
        return { ...n, x: u.x, y: u.y }
      })
      // 一条都没动：不写 store（与 moveNode 的早退同义，0 次通知）。
      if (!changed) return
      set({ board: { ...s.board, nodes } })
    },

    setNodeFrames: (updates) => {
      if (!updates.length) return
      const s = get()
      // 校验先做：坏矩形直接丢掉，别让它进 nodes.map（逐条 setNodeFrame 也是这个顺序）。
      const want = new Map<string, BoardFrame>()
      for (const u of updates) {
        const { x, y, w, h } = u.frame
        if (![x, y, w, h].every((v) => Number.isFinite(v)) || w <= 0 || h <= 0) continue
        want.set(u.id, { x, y, w, h })
      }
      if (!want.size) return
      let changed = false
      const nodes = s.board.nodes.map((n): BoardNode => {
        const f = want.get(n.id)
        if (!f) return n
        if (isArtifactNode(n)) {
          const cur = n.frame
          if (cur.x === f.x && cur.y === f.y && cur.w === f.w && cur.h === f.h) return n
          changed = true
          return { ...n, frame: f }
        }
        if (n.x === f.x && n.y === f.y && n.w === f.w && n.h === f.h) return n
        changed = true
        return { ...n, x: f.x, y: f.y, w: f.w, h: f.h }
      })
      if (!changed) return
      set({ board: { ...s.board, nodes } })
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
      // 跨 frame 选择显式拒绝（I14）：设计选择集必须全部属于同一个 frame，而画布的
      // 选择单位是 frame。用户在画布上 ⇧/⌥ 点到另一个节点 = 离开当前设计上下文 ——
      // 收掉会话并**明说**（不是静默把面板留在原地，让用户以为还在编辑原来那一页）。
      const cd = useAppStore.getState().canvasDesign
      if (cd.nodeId && cd.nodeId !== id) {
        useAppStore.getState().exitCanvasDesign('cross-frame')
        set({ note: i18nT('bd.canvasDesign.exitedCrossFrame') })
      }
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

    zoomToActualSize: (nodeId) => {
      const s = get()
      const id = nodeId ?? (s.selection.length === 1 ? s.selection[0] : '')
      const node = id ? s.board.nodes.find((n) => n.id === id) : undefined
      const artifact = node && isArtifactNode(node) ? node : null
      const k = artifact ? zoomToFitScale(artifact.frame, artifact.artifact.viewport) : 1
      if (!(k > 0) || !Number.isFinite(k)) return false
      if (!artifact) {
        // 没有目标节点：只把画布缩到 100%，围绕可视区中心（不改用户的平移）。
        const anchor = { x: (s.size.w || 0) / 2, y: (s.size.h || 0) / 2 }
        set({ viewport: clampVp(zoomViewportAt(s.viewport, anchor, k)), needFit: false })
        return true
      }
      // 有节点：**把它的左上角贴到画布留白处**（而不是围绕中心缩放）。
      //
      // 为什么不是围绕节点中心：整页卡片通常比可视区高好几倍（390×5000 的页面在 100%
      // 是 390×5000 屏幕 px），围绕中心缩放会把**页面顶部**推到窗口上方 —— 而原生视图
      // 必须整块落在窗口内容区里（越界就会被主进程裁 → 页面重排，I7）。贴顶是最稳的：
      // 用户要看的第一个首屏一定在，下半页本来也只显示快照。
      const margin = CANVAS_ACTUAL_MARGIN
      set({
        viewport: clampVp({
          x: margin - artifact.frame.x * k,
          y: margin - artifact.frame.y * k,
          k,
        }),
        needFit: false,
      })
      return true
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
      // version 0 是合法的「跟随最新」（P0-4），负版本才是坏数据。默认入口仍然写具体
      // 版本：picker 不选就固定 latest，两个并排节点才有对照意义。
      const version = Math.floor(Number(ref.version))
      if (!s.ready || !ref.artifactId || !ref.entry) return ''
      if (!Number.isFinite(version) || version < 0) return ''
      // 视口：调用方给了就必须合法（非法预设静默变桌面 = 用户以为选了手机其实截了
      // 1440 的图）；没给就用桌面预设。P0 不做设备选择 UI，入口是一句话的事。
      const viewport = ref.viewport === undefined
        ? { ...DEFAULT_ARTIFACT_VIEWPORT }
        : normalizeArtifactViewport(ref.viewport)
      if (!viewport) return ''
      const id = `n_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`
      // 首帧尺寸按**视口比例**猜（截图回来之前先给一个可读的卡片），不是写死 480×320：
      // 手机 393×852 与桌面 1440×900 摆在同一块板上，卡片高度必须一开始就能看出差别。
      const size = defaultArtifactFrameSize(viewport)
      const node: ArtifactNode = {
        id,
        kind: 'artifact',
        frame: {
          x: Math.round(at.x - size.w / 2),
          y: Math.round(at.y - size.h / 2),
          w: size.w,
          h: size.h,
        },
        artifact: {
          artifactId: ref.artifactId,
          version,
          entry: ref.entry,
          display: 'snapshot',
          viewport,
        },
      }
      commitBoard({ ...s.board, nodes: [...s.board.nodes, node] }, { selection: [id] })
      // 新节点没有健康条目 = unknown（不显示角标）。立刻对一次账，让"刚加进来就已被
      // 回收"的引用在下一帧就带角标，而不是等用户点开才发现。
      void get().refreshNodeHealth()
      return id
    },

    setBoardTitle: (title) => {
      const s = get()
      // 没落地的空骨架不接受编辑（与 applyOps 同一条闸）：那会把加载中的占位写成新版本。
      if (!s.ready) return
      const next = String(title ?? '')
      if (next === s.board.title) return
      commitBoard({ ...s.board, title: next })
    },

    setBoardSubtitle: (subtitle) => {
      const s = get()
      if (!s.ready) return
      const next = String(subtitle ?? '')
      if (next === (s.board.subtitle ?? '')) return
      commitBoard({ ...s.board, subtitle: next })
    },

    applyTemplate: (id) => {
      const s = get()
      if (!s.ready || !isBoardTemplateId(id)) return false
      // 整份替换（不是往画布上撒节点）：模板的语义是"从这份骨架重新开始"，
      // 保留标题/副标题，nodes/edges 全部换掉。进历史 = 一次 undo 就能回去。
      commitBoard(applyBoardTemplate(s.board, id))
      // 模板内容分布在 (80,100)…(940,580) 之间：适配一次，用户不用先手动找内容。
      get().fitToView()
      return true
    },

    duplicateBoard: async () => {
      const s = get()
      const src = s.source
      if (!src || !s.ready || s.loading) {
        const msg = i18nT('bd.dup.notReady')
        useAppStore.getState().showToast(msg, 'error')
        return { ok: false, error: msg }
      }
      // 文档标题加「副本」：画布头部显示的是文档标题，产物列表显示的是 artifact 标题，
      // 两处都要能看出"这是副本"，否则用户分不清哪张是原件。
      const baseTitle = s.board.title.trim() || src.title?.trim() || i18nT('bd.title')
      const docTitle = `${baseTitle} ${i18nT('bd.dup.suffix')}`
      const doc = boardToWire({ ...s.board, title: docTitle, viewport: s.viewport })
      try {
        const r = await getTransport().artifactBoardDuplicate({
          workspace: src.workspace,
          id: src.artifactId,
          board: doc as unknown as Record<string, unknown>,
          title: docTitle,
        })
        if (!r.ok || !r.id || !r.entry) {
          const msg = i18nT('bd.dup.fail').replace('{err}', r.error ?? '')
          useAppStore.getState().showToast(msg, 'error')
          return { ok: false, error: msg }
        }
        // 新产物要出现在产物列表里：artifact_published 只更新已有条目、不插卡片，
        // 所以这里显式重拉一次（用户刚点完复制，列表里必须能看到那张新卡片）。
        useAppStore.getState().refreshArtifacts()
        // 原件还有没保存的修改：先落盘再切走。复制不是"把改动搬走"，原件必须保持完整。
        if (get().dirty) await get().saveArtifactNow()
        await get().openArtifact({
          workspace: src.workspace,
          artifactId: r.id,
          version: r.version && r.version > 0 ? r.version : 1,
          entry: r.entry,
          title: r.title ?? docTitle,
          srcPath: artifactSrcPath(r.id),
        })
        useAppStore.getState().showToast(i18nT('bd.dup.done'), 'ok')
        return { ok: true, artifactId: r.id }
      } catch (e) {
        const msg = i18nT('bd.dup.fail').replace('{err}', errText(e))
        useAppStore.getState().showToast(msg, 'error')
        return { ok: false, error: msg }
      }
    },

    removeNodes: (ids) => {
      const s = get()
      const drop = new Set(ids.filter(Boolean))
      if (!drop.size) return 0
      const nodes = s.board.nodes.filter((n) => !drop.has(n.id))
      const removed = s.board.nodes.length - nodes.length
      if (!removed) return 0
      const edges = s.board.edges.filter((e) => !drop.has(e.from) && !drop.has(e.to))
      // P0-F2：删节点必须同步变体组（members 悬空 / 空组）。
      // `prune` 同时负责"最后一个成员被删 → 自动解散"（计划 §3.2.4：不留空组）。
      const pruned = pruneVariantGroups({ ...s.board, nodes, edges }, [...drop])
      const nextBoard = pruned.ok ? pruned.board : { ...s.board, nodes, edges }
      // 删掉正在 live 的节点 = 目标不存在了：必须收会话（I12 无泄漏），不能留一个
      // 指向已删除节点的原生视图浮在画布上。
      const liveGone = !!s.canvasLive.nodeId && drop.has(s.canvasLive.nodeId)
      // 删掉正在设计的节点 = 会话目标不存在：先收设计（关 Inspector、清读模型），再收视图。
      const designNode = useAppStore.getState().canvasDesign.nodeId
      if (designNode && drop.has(designNode)) useAppStore.getState().exitCanvasDesign('node-gone')
      commitBoard(
        nextBoard,
        liveGone
          ? { selection: [], canvasLive: applyCanvasLive(s.canvasLive, { type: 'exit', epoch: nextCanvasLiveEpoch(), reason: 'node-gone' }) }
          : { selection: [] },
      )
      // P2-C：删掉生成意图的源节点 = 这条意图没有对象了（契约 §1.2）。
      // 已落位的节点保留并照常建组（≥2 时），剩余占位清掉并提示 sourceGone。
      const gen = get().generation
      if (gen && drop.has(gen.sourceNodeId)) get().finishGeneration('source-gone')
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
      // —— P0-F2：带 variant 的 add_node 一律拒绝（整批不动）——
      //
      // 为什么不自动补 members（看起来更"顺手"）：
      //   · variant 指向哪个组、style/breakpoint 是什么，都是调用方编的；自动补一条
      //     members 等于替用户决定分组（Agent 的 add_node 尤其如此）；
      //   · 不补就是幽灵变体，保存时被 Go 的 validateBoardGroups 判 BOARD_INVALID ——
      //     整块板存不下，比"这次添加没生效"严重得多。
      // 所以拒绝是唯一不产生坏数据的行为。调用方要分组请走 groupSelection /
      // addSelectionToGroup（它们会同时写 documents 的两侧）。
      const variantAdds: BoardOpSkipped[] = []
      ops.forEach((op, index) => {
        if (!op || typeof op !== 'object') return
        const rec = op as { op?: unknown; node?: unknown }
        if (rec.op !== 'add_node') return
        if (!rec.node || typeof rec.node !== 'object' || !('variant' in rec.node)) return
        if ((rec.node as { variant?: unknown }).variant === undefined) return
        variantAdds.push({ index, op, reason: 'invalid' })
      })
      if (variantAdds.length) return { board: s.board, applied: 0, skipped: variantAdds }
      const res = applyBoardOps(s.board, ops)
      // 一条都没生效：不记历史、不标脏、不排保存（空快照会把撤销栈挤掉）。
      if (!res.applied) return res
      // 删节点的 op 连带组清理：`applyBoardOps` 只认 nodes/edges，不动 groups —— 留着
      // 悬空成员会让下一次保存整块被拒。按前后差异算被删的 id（与 removeNodes 同一条闸）。
      const after = new Set(res.board.nodes.map((n) => n.id))
      const removed: string[] = []
      for (const n of s.board.nodes) if (!after.has(n.id)) removed.push(n.id)
      const pruned = removed.length ? pruneVariantGroups(res.board, removed) : null
      const next = pruned && pruned.ok ? pruned.board : res.board
      commitBoard(next)
      return { ...res, board: next }
    },

    // —— P0-F2 变体组动作 ——
    // 每个动作都只做三件事：前置检查 → 调纯模型 → 一次 commitBoard。
    // 校验用 `groupIds` 限定在受影响的组上：用户手上已有的历史坏数据不该挡住新操作。

    groupSelection: (axis) => {
      const s = get()
      if (!s.ready) return { ok: false, error: 'not-ready' }
      const r = createVariantGroup(s.board, s.selection, { axis: axis ?? 'style' })
      if (!r.ok) return { ok: false, error: r.error }
      if (variantGroupIssues(r.board, { groupIds: r.groupId ? [r.groupId] : [] }).length) {
        return { ok: false, error: 'inconsistent' }
      }
      // 不传 selection：commitBoard 自己会 prune 选区（节点没变，所以选区原样保持）。
      commitBoard(r.board)
      return { ok: true, groupId: r.groupId }
    },

    addSelectionToGroup: (groupId) => {
      const s = get()
      if (!s.ready) return { ok: false, error: 'not-ready' }
      const group = findGroup(s.board, groupId)
      if (!group) return { ok: false, error: 'group-missing' }
      const inside = s.selection.filter((id) => group.members.includes(id))
      const outside = s.selection.filter((id) => !group.members.includes(id))
      // "恰有一个本组成员"是这条动作的语义锚点：一个都没有就没有"加进哪个组"的上下文；
      // 多于一个是误操作（用户想要的是合并组，P2 才有），两种都拒而不是猜。
      if (inside.length !== 1 || !outside.length) return { ok: false, error: 'selection-invalid' }
      const r = addVariantMembers(s.board, groupId, outside)
      if (!r.ok) return { ok: false, error: r.error }
      if (variantGroupIssues(r.board, { groupIds: [groupId] }).length) {
        return { ok: false, error: 'inconsistent' }
      }
      if (r.changed) commitBoard(r.board)
      return { ok: true, groupId }
    },

    dissolveGroup: (groupId) => {
      const s = get()
      if (!s.ready) return false
      const r = dissolveVariantGroup(s.board, groupId)
      if (!r.ok) return false
      // 解散的定义就是"清两侧"：组条目删掉、成员 variant 清掉，不可能造出不一致。
      commitBoard(r.board)
      return true
    },

    renameGroup: (groupId, title) => {
      const s = get()
      if (!s.ready) return false
      const r = renameVariantGroup(s.board, groupId, title)
      if (!r.ok) return false
      if (r.changed) commitBoard(r.board)
      return true
    },

    setGroupLayout: (groupId, layout) => {
      const s = get()
      if (!s.ready) return false
      // matrix 组只有一种排布（mode:'matrix'）。模型层已经会拒（invalid-layout），这里
      // 提前一行是为了让"横排/纵排"这类调用得到一个明确的 false，而不是靠副作用解释。
      const group = findGroup(s.board, groupId)
      if (group?.axis === 'matrix' && layout.mode !== undefined && layout.mode !== 'matrix') return false
      const r = setVariantGroupLayout(s.board, groupId, layout)
      if (!r.ok) return false
      if (r.changed) commitBoard(r.board)
      return true
    },

    arrangeGroup: (groupId) => {
      const s = get()
      if (!s.ready) return false
      const group = findGroup(s.board, groupId)
      // 二维组走二维整理：一维的 arrangeVariantGroup 对 matrix 明确拒绝（axis-unsupported），
      // 在这里分流而不是放宽它，是为了让"一维整理"那条路径保持只有一维语义。
      const r = group?.axis === 'matrix'
        ? arrangeMatrixGroup(s.board, groupId)
        : arrangeVariantGroup(s.board, groupId)
      if (!r.ok) return false
      if (r.changed) commitBoard(r.board)
      return true
    },

    expandGroupToMatrix: (groupId) => {
      const s = get()
      if (!s.ready) return { ok: false, error: 'not-ready' }
      const r = expandStyleGroupToMatrix(s.board, groupId)
      if (!r.ok) return { ok: false, error: r.error }
      // 落盘前的一致性闸：矩阵组的硬要求是"axis=matrix + mode=matrix + 每格双坐标"。
      // 正常路径不可能不过；过了才写历史，绝不把一份存不下的文档交给用户。
      if (matrixIssue(r.board, r.groupId)) return { ok: false, error: 'inconsistent' }
      commitBoard(r.board)
      // 先 commit（一条历史 + 一次保存），再动视口：视口不是文档编辑，不该进历史。
      fitGroupInView(r.board, r.groupId)
      return { ok: true, added: r.added, columns: r.columns }
    },

    removeFromGroup: (nodeId) => {
      const s = get()
      if (!s.ready) return false
      const group = groupOfNode(s.board, nodeId)
      if (!group) return false
      const r = removeVariantMember(s.board, group.id, nodeId)
      if (!r.ok) return false
      if (variantGroupIssues(r.board, { groupIds: [group.id] }).length) return false
      commitBoard(r.board)
      return true
    },

    duplicateNode: (nodeId) => {
      const s = get()
      if (!s.ready) return ''
      const id = nodeId || (s.selection.length === 1 ? s.selection[0] : '')
      const node = id ? s.board.nodes.find((n) => n.id === id) : undefined
      if (!node) return ''
      if (isArtifactNode(node)) {
        const r = duplicateArtifactNode(s.board, node.id, { suffix: i18nT('cv.variant.copySuffix') })
        if (!r.ok || !r.nodeId) return ''
        if (variantGroupIssues(r.board, r.groupId ? { groupIds: [r.groupId] } : {}).length) return ''
        commitBoard(r.board, { selection: [r.nodeId] })
        if (r.joined === false && r.reason === 'breakpoint-conflict') {
          // 副本照常创建，但必须说明"它没进组"：静默留一个未分组节点，用户会以为
          // 复制进了组、之后对不齐时找不到原因（断点组不接受重复宽度）。
          useAppStore.getState().showToast(i18nT('cv.variant.copyOutside'), 'ok')
        }
        return r.nodeId
      }
      // 元素节点保持旧语义（偏移 24px 的新 id 副本），仍走 commitBoard = 一条历史。
      const copy: BoardElement = {
        ...node,
        id: newElementId('el'),
        x: node.x + VARIANT_COPY_OFFSET,
        y: node.y + VARIANT_COPY_OFFSET,
      }
      commitBoard({ ...s.board, nodes: [...s.board.nodes, copy] }, { selection: [copy.id] })
      return copy.id
    },

    // —— P2-A 对比模式 ——
    // 纪律：进入/退出**不碰文档**（不 commitBoard、不标脏、不排保存）。只有"设基准"
    // 和"淘汰"是文档动作，各走一次 commitBoard（一条历史 + 一次保存）。
    enterCompare: (groupId, size) => {
      const s = get()
      if (!s.ready) return { ok: false, error: 'not-ready' }
      const issue = compareIssue(s.board, groupId)
      if (issue) return { ok: false, error: issue }
      const vp = compareViewportFor(compareBounds(s.board, groupId), size ?? s.size)
      // 尺寸还没量好（首帧）→ 让调用方稍后重试，不要拿一个 NaN 视口把画布搞丢。
      if (!vp) return { ok: false, error: 'not-ready' }
      // 对比墙是**快照模式**：进入时先收 live 与设计会话，否则原生视图会盖在
      // 对比条/成员上（DOM 永远在 WebContentsView 下面），退出对比也还得再收一次。
      const live = get().canvasLive
      if (live.nodeId || live.sessionId) get().exitCanvasLive('compare')
      if (useAppStore.getState().canvasDesign.nodeId) useAppStore.getState().exitCanvasDesign('compare')
      // 已经在对比中（换组 / 重复进）时**沿用**那份视口快照：把对比墙自己的视口存成
      // "进入前的视口"，退出对比就会跳到 k=1 而不是用户原来的位置。
      const kept = s.compare ? compareViewportRestore(s.compare.savedViewport) : null
      const saved = s.compare
        ? { ...(kept ?? s.compare.savedViewport) }
        : (compareViewportRestore(s.viewport) ?? { ...DEFAULT_VIEWPORT })
      set({
        compare: { groupId, savedViewport: { ...saved } },
        viewport: vp,
        // 对比视口是显式设的：不能让"首次自动 fit"在下一帧覆盖它。
        needFit: false,
      })
      return { ok: true, groupId }
    },

    exitCompare: (opts) => {
      const s = get()
      if (!s.compare) return
      const patch: Partial<BoardState> = { compare: null }
      if (opts?.restore !== false) {
        const saved = compareViewportRestore(s.compare.savedViewport)
        // saved 不合法时**保留当前视口**：把画布重置到默认位置比"没恢复"更糟。
        if (saved) {
          patch.viewport = saved
          patch.needFit = false
        }
      }
      set(patch)
    },

    setCompareHover: (nodeId) => {
      const s = get()
      if (!s.compare) return
      const id = nodeId && compareMembers(s.board, s.compare.groupId).some((n) => n.id === nodeId) ? nodeId : undefined
      if (s.compare.hoverNodeId === id) return
      set({ compare: { ...s.compare, hoverNodeId: id } })
    },

    compareWithSelection: (nodeId) => {
      const s = get()
      if (!s.ready) return { ok: false, error: 'not-ready' }
      const plan = planComparePair(s.board, s.selection, nodeId)
      // 凑不成一对：不写文档、不 toast —— 调用方把这次点击当成普通点击。
      if (plan.kind === 'select') return { ok: false, error: 'no-pair' }
      if (plan.kind === 'blocked') return { ok: false, error: plan.reason }
      let groupId = plan.kind === 'enter' ? plan.groupId : ''
      let created = false
      if (plan.kind === 'group') {
        // 建组 = **一次** commitBoard（一条历史 + 一次保存）。先建组再进对比：
        // 进对比不写文档，所以建组失败时用户看到的就是"什么都没发生 + 一句原因"。
        const r = createVariantGroup(s.board, plan.ids, { axis: 'style' })
        if (!r.ok) return { ok: false, error: r.error }
        if (!r.groupId || variantGroupIssues(r.board, { groupIds: [r.groupId] }).length) {
          return { ok: false, error: 'inconsistent' }
        }
        commitBoard(r.board)
        groupId = r.groupId
        created = true
      }
      // 已经在同一个组里：不重进。enterCompare 会再存一次视口，那会把"对比前的视口"
      // 覆盖成对比墙自己的视口 —— 退出时就跳不回用户原来的位置了。
      if (get().compare?.groupId === groupId) return { ok: true, groupId, created }
      const res = get().enterCompare(groupId)
      if (!res.ok) return { ok: false, error: res.error }
      return { ok: true, groupId, created }
    },

    setCompareBase: (nodeId) => {
      const s = get()
      if (!s.ready || !s.compare) return false
      const group = findGroup(s.board, s.compare.groupId)
      if (!group || !group.members.includes(nodeId)) return false
      const node = s.board.nodes.find((n) => n.id === nodeId)
      if (!node || !isArtifactNode(node)) return false
      const ref = node.artifact
      const same = !!group.base && group.base.artifactId === ref.artifactId && Number(group.base.version) === Number(ref.version) && group.base.entry === ref.entry
      // 已经是同一 ref：无变化（不记空历史 —— 空快照只会把撤销栈挤掉）。
      if (same) return true
      const base: BoardArtifactRef = {
        artifactId: ref.artifactId,
        version: ref.version,
        entry: ref.entry,
        ...(ref.display !== undefined ? { display: ref.display } : {}),
        ...(ref.viewport ? { viewport: { ...ref.viewport } } : {}),
        ...(ref.label !== undefined ? { label: ref.label } : {}),
      }
      const groups = (s.board.groups ?? []).map((g) => (g.id === group.id ? { ...g, base } : g))
      const next = { ...s.board, groups }
      if (variantGroupIssues(next, { groupIds: [group.id] }).length) return false
      commitBoard(next)
      return true
    },

    eliminateCompareMember: (nodeId) => {
      const s = get()
      if (!s.ready || !s.compare) return false
      const group = findGroup(s.board, s.compare.groupId)
      if (!group || !group.members.includes(nodeId)) return false
      // 删节点走既有入口：一条历史、连线一起删、组 prune、最后一个成员自动解散。
      // 产物（版本目录）不受影响 —— 节点只是引用。
      if (!get().removeNodes([nodeId])) return false
      const after = findGroup(get().board, s.compare.groupId)
      if (!after) {
        // 组被解散 = 没有"对比"这个语境了：退出并恢复视口（不需要 restore:false，
        // 用户看到的是他进入对比前的画布）。
        get().exitCompare()
        return true
      }
      // 组还在：保留对比，只清掉悬空的 hover。
      if (s.compare.hoverNodeId === nodeId) set({ compare: { ...s.compare, hoverNodeId: undefined } })
      return true
    },

    // —— P2-D 板级评论（schema 3，契约 §2.3）——
    //
    // 纪律：只有**文档动作**（保存草稿 / 解决 / 重开 / 改正文 / 删除）各走一次
    // commitBoard = 一条历史 + 一次保存。进模式、开草稿、切卡片、居中视口都只动 UI 状态
    //（草稿是临时态，绝不因为"打了几个字"就往撤销栈里塞东西）。

    setCommentMode: (on) => {
      const s = get()
      if (s.commentMode === on) return
      set({
        commentMode: on,
        // 退出评论模式 = 放弃没保存的草稿：它只是"正在写的一条"，留在画布上会变成一个
        // 谁都点不掉的气泡（下次进模式才又出现）。
        commentDraft: on ? s.commentDraft : null,
        commentError: '',
        // 进模式时展开面板（契约 §2.3）：用户在评论语境里，第一条就是"这板上有什么"。
        ...(on ? { commentsPanelOpen: true } : {}),
      })
    },

    toggleCommentMode: () => {
      get().setCommentMode(!get().commentMode)
    },

    openCommentDraft: (at, nodeId) => {
      const s = get()
      if (!s.ready) return false
      if (!commentCoordOK(at.x) || !commentCoordOK(at.y)) return false
      // 锚点只在"恰好选中 1 个节点"时记（契约 §2.2）：多选说不清这条评论指的是哪张卡片。
      const anchor = nodeId || (s.selection.length === 1 ? s.selection[0] : undefined)
      set({
        // 已经开着草稿时换位置：正文保留（用户点错地方不该丢掉刚打的字）。
        commentDraft: {
          x: roundCommentCoord(at.x),
          y: roundCommentCoord(at.y),
          ...(anchor ? { nodeId: anchor } : {}),
          body: s.commentDraft?.body ?? '',
        },
        activeCommentId: undefined,
        commentError: '',
      })
      return true
    },

    setCommentDraftBody: (body) => {
      const s = get()
      if (!s.commentDraft) return
      if (s.commentDraft.body === body && !s.commentError) return
      set({ commentDraft: { ...s.commentDraft, body }, commentError: '' })
    },

    cancelCommentDraft: () => set({ commentDraft: null, commentError: '' }),

    saveCommentDraft: (author) => {
      const s = get()
      const draft = s.commentDraft
      if (!s.ready || !draft) return false
      const r = addComment(s.board.comments ?? [], { x: draft.x, y: draft.y, nodeId: draft.nodeId }, {
        body: draft.body,
        ...(author ? { author } : {}),
      })
      if (!r.ok) {
        set({ commentError: r.error })
        return false
      }
      // 整表再校验一次：历史数据（别的客户端写的、手改的）可能已经不合规，那种板不该被
      // 本进程再存一次（bridge 会整份拒，用户只会看到一句"保存失败"）。
      const issue = commentListIssue(r.comments)
      if (issue) {
        set({ commentError: issue })
        return false
      }
      const newest = r.comments[r.comments.length - 1]
      commitBoard(withComments(s.board, r.comments), {
        commentDraft: null,
        commentError: '',
        ...(newest ? { activeCommentId: newest.id } : {}),
        commentsPanelOpen: true,
      })
      return true
    },

    setActiveComment: (id) => {
      const s = get()
      if (id && !s.board.comments?.some((c) => c.id === id)) return
      if (s.activeCommentId === id) return
      set({ activeCommentId: id })
    },

    setCommentsPanelOpen: (open) => set({ commentsPanelOpen: open }),

    setShowResolvedComments: (on) => {
      if (get().showResolvedComments === on) return
      set({ showResolvedComments: on })
    },

    resolveBoardComment: (id) => {
      const s = get()
      if (!s.ready) return false
      const r = resolveComment(s.board.comments ?? [], id)
      if (!r.ok) {
        set({ commentError: r.error })
        return false
      }
      // 已经解决 = 无变化：不 commit（否则一次点击变成一条空历史 + 一次假保存）。
      if (r.changed) commitBoard(withComments(s.board, r.comments))
      return true
    },

    reopenBoardComment: (id) => {
      const s = get()
      if (!s.ready) return false
      const r = reopenComment(s.board.comments ?? [], id)
      if (!r.ok) {
        set({ commentError: r.error })
        return false
      }
      if (r.changed) commitBoard(withComments(s.board, r.comments))
      return true
    },

    updateBoardComment: (id, body) => {
      const s = get()
      if (!s.ready) return false
      const r = updateCommentBody(s.board.comments ?? [], id, body)
      if (!r.ok) {
        set({ commentError: r.error })
        return false
      }
      if (r.changed) commitBoard(withComments(s.board, r.comments))
      return true
    },

    deleteBoardComment: (id) => {
      const s = get()
      if (!s.ready) return false
      const r = removeComment(s.board.comments ?? [], id)
      if (!r.ok) {
        set({ commentError: r.error })
        return false
      }
      if (!r.changed) return true
      commitBoard(withComments(s.board, r.comments))
      return true
    },

    focusBoardComment: (id) => {
      const s = get()
      const c = s.board.comments?.find((x) => x.id === id)
      if (!c) return
      const vp = commentFocusViewport({ x: c.x, y: c.y }, s.size, s.viewport.k)
      // 尺寸还没量好（首帧 / 面板在折叠的右栏里）：保持原视口，绝不用 0 尺寸算 NaN。
      if (!vp) return
      set({ viewport: clampVp(vp), needFit: false })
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
        // 新版本的封面/快照还没取：旧图不能继续挂在新版本号上（宁可先显示占位）。
        covers: dropCovers(node.artifact.artifactId),
        ...dropSnapshots(node.artifact.artifactId),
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
      // 设计改稿把节点推进到新版本：先按新版本重算封面结论（同步），再对一次账
      // （新版本可能把某个入口删了，这条只有问 bridge 才知道）。
      syncCoverHealth()
      void get().refreshNodeHealth()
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
        // 拿到图之后 cover 才算 fresh：角标与封面必须来自同一次事实。
        syncCoverHealth()
      } catch {
        coverFailed.add(key)
      } finally {
        coverInflight.delete(key)
      }
    },

    loadSnapshot: async (req) => {
      const artifactId = String(req.artifactId ?? '').trim()
      const version = Math.floor(Number(req.version) || 0)
      const entry = normEntryPath(req.entry)
      // 0 = follow latest：解析是调用方的事（effectiveVersionFor）。这里不请求，
      // 否则会把"跟随最新"的截图记到一个永远不存在的 v0 键上（计划 §4.6.3 校验）。
      if (!artifactId || version <= 0 || !entry) return null
      const viewport = normalizeArtifactViewport(req.viewport)
      if (!viewport) return null
      const scheme = req.scheme === 'dark' ? 'dark' : 'light'
      const key = snapshotKeyFor({ artifactId, version, entry, viewport, scheme })
      if (!key) return null
      const cached = get().snapshots[key]
      if (cached) return cached
      // 失败不自动重试（页面本身坏掉时重试只烧 CPU）；用户点刷新会清掉这一项。
      if (snapshotFailed.has(key)) return null
      const seq = docSeq
      const inFlight = snapshotInflight.get(key)
      if (inFlight && inFlight.seq === seq) return inFlight.promise
      // 没有 workspace 时请求必然 BAD_REQUEST：不发，留占位。
      const workspace = get().source?.workspace ?? ''
      if (!workspace) return null
      const fail = (code: string, message: string): null => {
        snapshotFailed.add(key)
        if (seq === docSeq) {
          set({ snapshotErrors: { ...get().snapshotErrors, [key]: message || code } })
        }
        return null
      }
      const task = (async (): Promise<BoardSnapshot | null> => {
        const transport = getTransport()
        // 旧主进程的 preload 没有这条通道：不是"截图失败"，而是这一版客户端还没能力。
        // 两边都兜底到封面，用户至少看得到画面。
        if (typeof transport.artifactSnapshot !== 'function') return fail('UNSUPPORTED', 'artifactSnapshot unavailable')
        let r: Awaited<ReturnType<NonNullable<typeof transport.artifactSnapshot>>>
        try {
          r = await transport.artifactSnapshot({
            workspace,
            artifactId,
            version,
            entry,
            // 整个屏幕只产出整页图：文档里的 capture 仍保留（live 用），请求一律 full。
            viewport: snapshotViewportOf(viewport),
            scheme,
          })
        } catch (e) {
          return fail('IPC', errText(e))
        }
        if (seq !== docSeq) return null
        if (!r?.ok) return fail(r?.code ?? 'SNAPSHOT_FAILED', r?.message ?? r?.code ?? '')
        // 小图直接带 dataUrl；整页图（>1.2MB）只回落盘 path，由 fsReadImage 读成 data URL
        //（≤8MB、webp）。两条路都给不出图才算失败 —— 不能静默留白。
        let dataUrl = typeof r.dataUrl === 'string' ? r.dataUrl : ''
        if (!dataUrl && r.path) {
          if (typeof transport.fsReadImage !== 'function') return fail('UNSUPPORTED', 'fsReadImage unavailable')
          try {
            const img = await transport.fsReadImage({ path: r.path, workspace })
            if (seq !== docSeq) return null
            if (img?.ok && img.dataUrl) dataUrl = img.dataUrl
          } catch (e) {
            return fail('IPC', errText(e))
          }
        }
        if (!dataUrl) return fail(r.code ?? 'SNAPSHOT_EMPTY', r.message ?? '')
        const dpr = Number(r.dpr) > 0 ? Number(r.dpr) : viewport.dpr
        const height = Number(r.height) > 0 ? Number(r.height) : 0
        const documentHeight = Number(r.documentHeight) > 0
          ? Number(r.documentHeight)
          : height > 0 && dpr > 0 ? height / dpr : 0
        const snap: BoardSnapshot = {
          key,
          dataUrl,
          ...(r.path ? { path: r.path } : {}),
          width: Number(r.width) > 0 ? Number(r.width) : 0,
          height,
          documentHeight,
          dpr,
          scaled: !!r.scaled,
          cached: !!r.cached,
          scheme,
          at: Date.now(),
        }
        snapshotFailed.delete(key)
        const errors = { ...get().snapshotErrors }
        delete errors[key]
        set({ snapshots: { ...get().snapshots, [key]: snap }, snapshotErrors: errors })
        // 拿到图之后 cover 才算 fresh（fresh 优先于旧封面）：角标与画面同一次事实。
        syncCoverHealth()
        return snap
      })()
      snapshotInflight.set(key, { seq, promise: task })
      try {
        return await task
      } finally {
        // 只有"还是我这一条"才删：换板后同一个键可能已经有一条新请求。
        if (snapshotInflight.get(key)?.promise === task) snapshotInflight.delete(key)
      }
    },

    applyInitialSnapshotAspect: (nodeId, documentHeight) => {
      const s = get()
      const node = s.board.nodes.find((n) => n.id === nodeId)
      if (!node || !isArtifactNode(node)) return false
      const viewport = effectiveArtifactViewport(node.artifact.viewport, node.frame)
      // 只碰"还是自动首帧"的节点：用户手缩过（w/h 不再等于默认）就永远不再改。
      // 判据是纯函数，不持久化任何内部标记 —— 刷新页面后同一条规则仍然成立。
      if (!isDefaultArtifactFrame(node.frame, viewport)) return false
      const size = initialFrameSizeFor(viewport, documentHeight)
      if (!size) return false
      if (node.frame.w === size.w && node.frame.h === size.h) return false
      // 保持中心：首帧是按落点居中建的，如果只改高，卡片会向下长而不是围着落点长。
      const cx = node.frame.x + node.frame.w / 2
      const cy = node.frame.y + node.frame.h / 2
      const frame: BoardFrame = {
        x: Math.round(cx - size.w / 2),
        y: Math.round(cy - size.h / 2),
        w: size.w,
        h: size.h,
      }
      const nodes = s.board.nodes.map((n) => (n.id === nodeId && isArtifactNode(n) ? { ...n, frame } : n))
      let next: BoardDoc = { ...s.board, nodes }
      // P2-B：矩阵组的行高 = 该行成员 h 的最大值。一张整页快照落地就把这一行撑高，
      // 而"保持中心"会把这张卡片上下各推一半 —— 别的行不动，两张卡片就错开了。首帧修正
      // 不是用户编辑，但"展开后行飞了"必须在这里兜住：矩阵成员一改高度就顺手重排一次
      // （`arrangeMatrixGroup` 只改 x/y，与这里一样不进撤销栈）。
      const gid = node.variant?.groupId
      if (gid) {
        const group = findGroup(next, gid)
        if (group?.axis === 'matrix') {
          const arranged = arrangeMatrixGroup(next, gid)
          if (arranged.ok && arranged.changed) next = arranged.board
        }
      }
      // 不进撤销栈：这是"图到了，换个比例"的展示修正，不是用户的一次编辑。
      // 但必须标脏 + 走正常保存，否则关板后 frame 又回到首帧猜测。
      set({ board: next, dirty: s.ready ? true : s.dirty })
      if (s.open && s.ready) scheduleSave(true)
      return true
    },

    refreshNodeHealth: async () => {
      // 自动触发共享同一轮：产物列表一次变更会同时惊动很多订阅者，逐个开轮等于把
      // 同一份 manifest 读 N 遍。用户手动刷新走 refreshNode / refreshAllStale（强制新轮）。
      await sharedHealthRound()
    },

    refreshNode: async (nodeId) => {
      const node = get().board.nodes.find((n) => n.id === nodeId)
      if (!node || !isArtifactNode(node)) return
      set({ healthBusy: { ...get().healthBusy, [nodeId]: true } })
      try {
        // 用户点的刷新必须看到**现在**的事实：等在途那轮排空，再开新的一轮。
        if (healthRound && healthRoundSeq === docSeq) await healthRound
        const round = await sharedHealthRound()
        const failed = round.failed.includes(node.artifact.artifactId)
        // 封面是"过期"的那一项：清掉失败缓存再重取，否则 loadCover 会直接返回，
        // 用户点了刷新却什么都没发生（这正是"刷新按钮是摆设"的由来）。
        const st = get()
        const effective = effectiveVersionFor(
          node.artifact,
          useAppStore.getState().artifacts.items,
          node.artifact.artifactId,
          st.artifactNodeMeta[nodeId]?.latest,
        )
        const key = coverKeyFor(node.artifact.artifactId, effective)
        if (key && !failed) {
          coverFailed.delete(key)
          await get().loadCover(node.artifact.artifactId, effective)
        }
        // 快照失败也在这里重试：卡片上那条「快照失败」是纯文案（不是按钮），用户唯一
        // 能点到重试的地方就是节点的刷新 / 顶部的「刷新全部过期」。清掉失败记录再发一次，
        // 不 await（整页截图可能 20s，健康刷新的 spinner 不该跟着转那么久）。
        const viewport = effectiveArtifactViewport(node.artifact.viewport, node.frame)
        const snapKey = snapshotKeyFor({
          artifactId: node.artifact.artifactId,
          version: effective,
          entry: node.artifact.entry,
          viewport,
          scheme: snapshotSchemeNow(),
        })
        if (snapKey && !failed) {
          if (st.snapshotErrors[snapKey]) {
            const errors = { ...get().snapshotErrors }
            delete errors[snapKey]
            snapshotFailed.delete(snapKey)
            set({ snapshotErrors: errors })
          }
          void get().loadSnapshot({
            artifactId: node.artifact.artifactId,
            version: effective,
            entry: node.artifact.entry,
            viewport,
            scheme: snapshotSchemeNow(),
          })
        }
        syncCoverHealth()
        // 失败**保留旧封面**（covers 不动），但必须 toast：静默的"点了没反应"比报错更糟。
        if (failed || (key && !get().covers[key])) {
          useAppStore.getState().showToast(i18nT('bd.health.refreshFail'), 'error')
        }
      } finally {
        const busy = { ...get().healthBusy }
        delete busy[nodeId]
        set({ healthBusy: busy })
      }
    },

    refreshAllStale: async () => {
      if (get().healthAllBusy) return
      set({ healthAllBusy: true })
      try {
        if (healthRound && healthRoundSeq === docSeq) await healthRound
        const round = await sharedHealthRound()
        const st = get()
        const items = useAppStore.getState().artifacts.items
        // 只重取"没有当前版封面"的节点：已经有图的不该因为一次刷新掉进骨架屏。
        const targets: { id: string; version: number }[] = []
        const snapshotRetries: { artifactId: string; version: number; entry: string; viewport: ArtifactViewport; scheme: 'light' | 'dark' }[] = []
        for (const node of st.board.nodes) {
          if (!isArtifactNode(node)) continue
          const effective = effectiveVersionFor(node.artifact, items, node.artifact.artifactId, st.artifactNodeMeta[node.id]?.latest)
          const key = coverKeyFor(node.artifact.artifactId, effective)
          if (!key || st.covers[key]) {
            // 封面已经在（或者版本未知）：跳过封面重取，但还要看快照有没有失败。
          } else {
            coverFailed.delete(key)
            targets.push({ id: node.artifact.artifactId, version: effective })
          }
          // 快照：只重试**当前键失败**的那些。已经有图的版本不该因为一次刷新整板重截。
          const viewport = effectiveArtifactViewport(node.artifact.viewport, node.frame)
          const scheme = snapshotSchemeNow()
          const snapKey = snapshotKeyFor({
            artifactId: node.artifact.artifactId,
            version: effective,
            entry: node.artifact.entry,
            viewport,
            scheme,
          })
          if (snapKey && st.snapshotErrors[snapKey]) {
            snapshotRetries.push({
              artifactId: node.artifact.artifactId,
              version: effective,
              entry: node.artifact.entry,
              viewport,
              scheme,
            })
          }
        }
        await Promise.all(targets.map((t) => get().loadCover(t.id, t.version)))
        for (const req of snapshotRetries) {
          const key = snapshotKeyFor(req)
          snapshotFailed.delete(key)
          const errors = { ...get().snapshotErrors }
          delete errors[key]
          set({ snapshotErrors: errors })
          void get().loadSnapshot(req)
        }
        syncCoverHealth()
        // 批量刷新也要说清"有几项没成"：否则用户会以为全好了。
        const missed = targets.filter((t) => !get().covers[coverKeyFor(t.id, t.version)]).length
        const bad = round.failed.length + missed
        if (bad > 0) {
          useAppStore.getState().showToast(i18nT('bd.health.refreshFailCount').replace('{n}', String(bad)), 'error')
        }
      } finally {
        set({ healthAllBusy: false })
      }
    },

    pinNodeToLatest: (nodeId) => {
      const s = get()
      const node = s.board.nodes.find((n) => n.id === nodeId)
      if (!node || !isArtifactNode(node)) return false
      const latest = s.artifactNodeMeta[nodeId]?.latest
        || latestVersionOf(useAppStore.getState().artifacts.items, node.artifact.artifactId)
      // 不知道 latest 就不动：把节点改指一个猜出来的版本，比留一条"版本已回收"更糟。
      if (!(latest > 0) || node.artifact.version === latest) return false
      const board: BoardDoc = {
        ...s.board,
        nodes: s.board.nodes.map((n) => (
          n.id === nodeId && isArtifactNode(n)
            // 显式动作 = 重新 pin：version 写成具体版本（不是 0/跟随），因为用户要的是
            // "这条引用还能用"，而不是"以后自动漂"。
            ? { ...n, artifact: { ...n.artifact, version: latest } }
            : n
        )),
      }
      commitBoard(board)
      void get().refreshNodeHealth()
      return true
    },

    setNodeEntry: (nodeId, entry) => {
      const s = get()
      const node = s.board.nodes.find((n) => n.id === nodeId)
      if (!node || !isArtifactNode(node)) return
      const next = normEntryPath(entry)
      if (!next || next === normEntryPath(node.artifact.entry)) return
      const board: BoardDoc = {
        ...s.board,
        nodes: s.board.nodes.map((n) => (
          n.id === nodeId && isArtifactNode(n) ? { ...n, artifact: { ...n.artifact, entry: next } } : n
        )),
      }
      commitBoard(board)
      void get().refreshNodeHealth()
    },

    setNodeViewport: (ids, size) => {
      const s = get()
      if (!s.ready || !ids.length) return false
      const want = new Set(ids)
      const touched = new Set<string>()
      const nodes = s.board.nodes.map((n) => {
        if (!want.has(n.id) || !isArtifactNode(n)) return n
        // 旧视口按 effective 取：schema 1 的节点没有 viewport，它的设计视口就是 frame ——
        // 拿 undefined 做基准会把 dpr/fit/capture 全丢掉（用户选的 Fill 会变回 Responsive）。
        const cur = effectiveArtifactViewport(n.artifact.viewport, n.frame)
        // normalize 是唯一的合法性闸：超范围 / 非整数 → null → **整条不动**（fail closed）。
        const next = normalizeArtifactViewport({ ...cur, w: size?.w, h: size?.h })
        if (!next || (next.w === cur.w && next.h === cur.h)) return n
        touched.add(n.artifact.artifactId)
        return {
          ...n,
          // 手缩过的卡片不挪：frameForPresetChange 只在宽度还是自动值时给新矩形。
          frame: frameForPresetChange(n.frame, cur, next) ?? n.frame,
          artifact: { ...n.artifact, viewport: next },
        }
      })
      if (!touched.size) return false
      // 一次点击 = 一条历史（多选也是），并走正常保存；不是"每个节点一条 undo"。
      commitBoard({ ...s.board, nodes })
      for (const id of touched) pruneSnapshotsOf(id)
      return true
    },

    setNodeFit: (ids, fit) => {
      const s = get()
      if (!s.ready || !ids.length) return false
      if (fit !== 'responsive' && fit !== 'fit' && fit !== 'fill') return false
      const want = new Set(ids)
      let changed = false
      const nodes = s.board.nodes.map((n) => {
        if (!want.has(n.id) || !isArtifactNode(n)) return n
        const cur = effectiveArtifactViewport(n.artifact.viewport, n.frame)
        if (cur.fit === fit) return n
        changed = true
        // 取景是纯 CSS：不碰 frame、不碰快照键（fit 不在键里）→ 不会触发重截。
        return { ...n, artifact: { ...n.artifact, viewport: { ...cur, fit } } }
      })
      if (!changed) return false
      commitBoard({ ...s.board, nodes })
      return true
    },

    applyAltResizeViewports: (updates) => {
      const s = get()
      if (!s.ready || !updates.length) return false
      const fromW = new Map(updates.map((u) => [u.id, u.fromW]))
      const touched = new Set<string>()
      const nodes = s.board.nodes.map((n) => {
        if (!fromW.has(n.id) || !isArtifactNode(n)) return n
        const cur = effectiveArtifactViewport(n.artifact.viewport, n.frame)
        // 判据是纯函数（viewportAfterAltResize）：宽度没变 = 默认拖手柄 = 只缩快照。
        const next = viewportAfterAltResize(cur, n.frame, fromW.get(n.id))
        if (!next) return n
        touched.add(n.artifact.artifactId)
        return { ...n, artifact: { ...n.artifact, viewport: next } }
      })
      if (!touched.size) return false
      const board: BoardDoc = { ...s.board, nodes }
      if (gestureBase) {
        // 手势里：frame 已经由 setNodeFrames 落好，endGesture 会用 gestureBase 记一条历史。
        // 这里再 commitBoard 会变成"撤销两次才回到原样"。
        set({ board, dirty: s.ready ? true : s.dirty })
        if (s.open && s.ready) scheduleSave(true)
      } else {
        commitBoard(board)
      }
      for (const id of touched) pruneSnapshotsOf(id)
      return true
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

// 产物发布（write_file + artifact_publish）后的两种情形，**都不重载整块板**：
//
//   ① 发布的是某块 ArtifactNode 引用的产物：A2 起**只**丢封面 + 提示，不写节点版本。
//      为什么（G4）：广播分不清「用户在这块板上自己点的改稿」与「别处/Agent 发布」，
//      按广播写回会把 pinned 节点偷偷推进 —— 用户钉住 v3 做对照，别处发一版就变成 v4，
//      「当时的样子」当场消失。显式 rebase 只来自带 nodeId 的发布路径（§4.2 规则 2，
//      见 setBoardNodeRebaseHandler 的注册处与 applyEditOps 的既有调用）。
//   ② 发布的是 Board 自己（Agent 重写了 board.json）：本地有未保存修改时只提示，
//      等用户保存/关闭后再重载；干净时才静默对齐。
//
// 自己保存也会发 artifact_published，而且通常比 save 回执先到：saving 期间一律跳过
// （回执负责对齐版本号），否则每存一次都先 reload 一次、撤销历史当场消失。
setBoardPublishedHandler((artifactId, version) => {
  const before = useBoardStore.getState()
  const v = Number(version) || 0
  if (!artifactId || v <= 0) return
  // P2-C：生成意图**先**消费这条发布 —— 必须早于下面 `saving` 的早退。
  // 落位自己也会排一次 board.json 保存，那条回声（artifactId = 板自己）与"Agent 发布了
  // 新版本"是两件事；store 内部按 artifactId 排掉它，不会把一次保存当成生成结果。
  // 生成意图消费掉的发布：那是"这一轮的第 N 个风格版本"，不是对某个节点的修改。
  // 后面 Ask-rebase 必须知道这一点，否则会把源节点一路推到最新生成版（源节点应留在 base）。
  const consumedByGeneration = before.consumeGenerationPublish(artifactId, v)
  const st = useBoardStore.getState()
  if (!st.source) return
  if (st.saving) {
    // 只记本板自己的发布（节点引用类发布在 saving 后重算健康表即可，不必排队）。
    if (st.source.artifactId === artifactId) pendingPublish = { artifactId, version: v }
    return
  }
  // 这条发布是不是"用户刚在这块画布上要求的那次修改"的结果。
  //
  // 必须在这里取值：下面 clearAgentBusy 会先把 agentBusy 清掉，之后再判就永远是 false。
  // 语义边界很清楚 —— agentBusy 只由画布 Ask 期间的 submitInstruction 置位，
  // 别的会话/别处发布时它是 false（那正是 G4 要保护的情形）。
  const askOriginated = st.agentBusy

  // Ask 的闭环（Phase 4）：Agent 发布了**与这块板相关**的产物（板自己，或板上引用的
  // 某个产物）就解除 busy —— 与下文的「要不要重载」无关：不重载不等于没结果。
  // saving 期间不清（那是自己保存的回声，不是 Agent 的答复）。
  const touchesBoard = st.source.artifactId === artifactId
    || st.board.nodes.some((n) => isArtifactNode(n) && n.artifact.artifactId === artifactId)
  // 生成意图还在跑时**不清** busy：第一个落位就清的话，BoardAsk 的收尾会把还没落位的
  // 占位一起收掉（契约 §1.2）。最后一份落位会先 finishGeneration，再走到这里。
  if (touchesBoard && !st.generation) clearAgentBusy({ agentNote: '' })
  // LiveView：新版本到达但**不自动跳**（Q2）。只记一条"有新版本"的提示，用户点重载才换。
  st.onLivePublished(artifactId, v)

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

  const hit = st.board.nodes.find((n) => isArtifactNode(n) && n.artifact.artifactId === artifactId)
  // 板上没有引用这个产物：与这块板无关，什么都不做（尤其不许标脏）。
  if (!hit || !isArtifactNode(hit)) return
  // 有新版本 = 手上这版可能已经不是最新：旧封面不能继续挂在这个节点上。
  // dropCovers 按 artifactId 丢（同一产物的各版本封面一起失效），这样 follow latest
  // 的节点换 effective 版本时不会拿到上一版的图。
  useBoardStore.setState({ covers: dropCovers(artifactId), ...dropSnapshots(artifactId) })
  syncCoverHealth()
  void useBoardStore.getState().refreshNodeHealth()
  // pinned 节点在这里**不改 version、不标脏、不排保存**（G4 回归）。
  // 只给一条软提示：别处有新版本，想要的话用节点上的版本菜单切过去。
  // follow latest 的节点不需要提示（它本来就跟着最新，effective 已经变了）。
  // 自己刚在画布上改出来的这一版不提示「别处有新版本」：回执会立刻把节点 rebase 到 v，
  // 这条提示只会让用户以为有人抢了他的稿。
  const ownCanvasEdit = (() => {
    const cd = useAppStore.getState().canvasDesign
    if (!cd.nodeId || cd.nodeId !== hit.id || cd.artifactId !== artifactId) return false
    if (cd.state !== 'enabled' && cd.state !== 'reloading') return false
    // 自己那次改稿的版本：回执前 v = base+1，回执后 v = version。
    return v === cd.version || v === cd.baseVersion + 1
  })()
  if (ownCanvasEdit) return
  if (isFollowLatest(hit.artifact) || v <= hit.artifact.version) return

  // 「谁发起谁 rebase」：Ask 期间的发布 = 用户当轮**明确要求**的改动，结果必须落到画布上。
  //
  // 这不解开 G4 的保护，而是给它补上唯一的例外：G4 挡的是「广播分不清用户自己的改稿与
  // 别处发布，按广播写版本会偷走用户钉住的对照版」。而 askOriginated 不是广播 —— 它是
  // 「这块画布的输入条刚刚发出去、还没收到答复」这段明确的时间窗。反过来，这条路径
  // 缺失时的真实后果就是我们这次修的 bug：Agent 改成功了、画布一个像素都没动。
  if (askOriginated && !consumedByGeneration) {
    useBoardStore.getState().updateArtifactNodeVersion(hit.id, v)
    useBoardStore.setState({ note: i18nT('bd.agentRebased').replace('{v}', String(v)) })
    return
  }

  // 别处/别的会话的发布：仍然一个字节都不动，只给一条软提示（G4 回归）。
  useBoardStore.setState({ note: i18nT('bd.publishedNewVersion').replace('{v}', String(v)) })
})
// 产物列表变化（别的会话发布 / 产物页刷新 / 工作区切换）→ 板上引用可能整体变了：
// follow latest 的节点会换 effective version，pinned 节点的版本可能被回收。
//
// 订阅放在模块级而不是组件里：Board 页面卸载（FocusView 期间 open=false）时也要能
// 对账，否则从产物标签返回时看到的是进 FocusView 之前的健康状态。
// 只比 `items` 的引用（store 每次刷新都会换新数组），不做深比较 —— 深比较会在每次
// 列表刷新时把整块板遍历一遍，而引用比较已经足够表达"列表变了"。
useAppStore.subscribe((s, prev) => {
  if (s.artifacts.items === prev.artifacts.items) return
  const st = useBoardStore.getState()
  if (!st.source || !st.ready) return
  void st.refreshNodeHealth()
})
// —— LiveView（A0）：事件接线 ——
//
// 三个来源都是「别的 store / 主进程知道、Board store 不该反过来 import」的信号，
// 所以统一走 boardBridge 的单向注册表（与 setBoardOpenHandler 同一套纪律）。

// ① 关掉 FocusView 的产物标签 = 回 Board（Q4）。不接这条，用户关掉标签后会停在一块
//    空面板上，而会话还以为自己 live 着（G3）。
setBoardTabClosedHandler((srcPath) => {
  const st = useBoardStore.getState()
  const live = st.live
  if (!live || live.state === 'closed') return
  // 只认当前会话的那条标签：别的产物标签被关与 LiveView 无关。
  if (live.target.srcPath !== srcPath) return
  st.exitLive({ toBoard: true, reason: 'tab-closed' })
})

// ② 面板改稿成功 → 节点版本 rebase（§4.2 规则 2 / A2）。
//
// 这是 pinned 节点被推进的**唯一**入口（广播不再写版本）：面板路径靠 boardFocusBySrcPath
// 反查 nodeId，Ask 路径已有 updateArtifactNodeVersion 的直接调用。
setBoardNodeRebaseHandler((srcPath, version) => {
  const st = useBoardStore.getState()
  // 画布设计源键（P1-D1）：身份在键里，不需要反查 boardFocusBySrcPath（那是标签路径的映射）。
  const canvasKey = parseCanvasDesignSrc(srcPath)
  if (canvasKey) {
    const s = useBoardStore.getState()
    if (s.source?.artifactId !== canvasKey.boardId) return
    st.rebaseCanvasDesignNode(canvasKey.nodeId, version)
    return
  }
  const focus = useAppStore.getState().boardFocusBySrcPath[srcPath]
  if (!focus) return
  // 先 rebase 文档（写 board.json 的引用），再让 live 会话跟着换 srcPath。
  st.updateArtifactNodeVersion(focus.nodeId, version)
  const live = useBoardStore.getState().live
  if (!live || live.target.nodeId !== focus.nodeId) return
  if (!(version > live.target.resolvedVersion)) return
  const target = {
    ...live.target,
    resolvedVersion: version,
    // follow latest 的语义路径（`artifact:<id>`）不变；pinned 的切到新版本。
    srcPath: live.target.version === 0 ? live.target.srcPath : artifactSrcPath(live.target.artifactId, version),
  }
  // publishing → reloading 是文档里 PUBLISHED 的出边；其它状态（用户直接在板上改稿、
  // 会话停在 ready）用 RELOAD 的语义：同 id 重载，不新建标签。
  // 两条边都走不通时（还在 loading / 已 ready）**只换目标**：版本与标签身份是会话事实，
  // 不该因为状态机没有这条边就丢掉 —— 丢了会让 live.target 停在 v3，而标签已经 v4。
  if (nextLiveState(live.state, { type: 'PUBLISHED', version })) {
    liveEvent({ type: 'PUBLISHED', version }, { target })
  } else if (nextLiveState(live.state, { type: 'RELOAD' })) {
    liveEvent({ type: 'RELOAD' }, { target })
  } else {
    commitLive({ ...live, target })
  }
})

// ③ embed-nav → 状态机（§15.4：渲染层只能从 embed 事件知道 ready / crashed / 可见性）。
//
// 为什么不塞进 useAppStore 的 onEmbedNav：那条回调在 App store 里，而 Board store 是
// 它的下游（反向 import 会成环）。订阅只看引用（embed-nav 每次推送都换新对象），
// 与下面 artifacts.items 的订阅同一种写法，成本是一次引用比较。
useAppStore.subscribe((s, prev) => {
  if (s.embedNav === prev.embedNav) return
  const nav = s.embedNav
  if (!nav) return
  const st = useBoardStore.getState()
  const live = st.live
  if (!live || live.state === 'closed') return
  const tp = nav.targets.find((x) => x.srcPath === live.target.srcPath)
  // 视图不在池里：可能是标签还没接进来（viewIdFor 还在轮询），也可能是被真关掉了
  //（那条走 ① 的标签关闭通知）。这里不猜。
  if (!tp) return
  // 崩溃优先于一切（§15.4：派生状态时 crashed 必须排在 loading/ready 之前）。
  // 崩溃的视图 URL 可能还停在最后一帧、loading 也可能是 false —— 按那些判据会得出
  // 「ready」，于是界面写着 LIVE 而页面其实已经没了。
  if (tp.crashed) {
    st.onLiveCrash('render-process-gone')
    return
  }
  if (tp.sleeping) {
    // 休眠 = 渲染进程已销毁、条目还在（标签身份不变）。会话保持现状：下次进入会
    // reviveEntry（同 id）。**不**把状态推成 crashed —— 休眠不是崩溃。
    return
  }
  if (tp.restoring) {
    if (live.state !== 'mounting' && live.state !== 'loading' && live.state !== 'reloading') {
      st.setLiveState('loading')
    }
    return
  }
  // 还在加载：骨架态，别提前报 ready（about:blank 的首帧不是"页面到了"）。
  if (tp.loading) return
  if (!tp.url || tp.url === 'about:blank') return
  const cur = useBoardStore.getState().live
  if (!cur) return
  if (cur.state === 'mounting' || cur.state === 'loading' || cur.state === 'reloading') {
    liveEvent({ type: 'DOC_COMMITTED' })
  }
  const after = useBoardStore.getState().live
  if (!after) return
  if (tp.visible && after.state === 'ready') liveEvent({ type: 'SHOW' })
  else if (!tp.visible && after.state === 'live') liveEvent({ type: 'HIDE' })
})
// ④ 设计态 → 状态机（DESIGN_ON / DESIGN_OFF / APPLY）。
//
// 判据只认**当前 live 会话那条 srcPath** 的设计态：别的标签开没开设计模式与这个会话
// 无关。转移用 nextLiveState 先问一次再发 —— 页面还没落定时开设计模式（loading）本来
// 就是非法转移，静默忽略比每次打一条 warn 干净（真正的非法转移仍由 liveEvent 记日志）。
useAppStore.subscribe((s, prev) => {
  const live = useBoardStore.getState().live
  if (!live) return
  const src = live.target.srcPath
  const d = s.artifactDesign[src]
  const pd = prev.artifactDesign[src]
  if (d !== pd) {
    const ev: LiveEvent | null = d?.enabled && !pd?.enabled
      ? { type: 'DESIGN_ON' }
      : (!d?.enabled && pd?.enabled ? { type: 'DESIGN_OFF' } : null)
    if (ev && nextLiveState(live.state, ev)) liveEvent(ev)
  }
  const busy = s.artifactDesignBusy[src] === true
  const prevBusy = prev.artifactDesignBusy[src] === true
  if (busy && !prevBusy && nextLiveState(live.state, { type: 'APPLY' })) liveEvent({ type: 'APPLY' })
})
