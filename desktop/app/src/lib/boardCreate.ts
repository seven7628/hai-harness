// 多画布 MVP：新建画布 / 切换画布的两个动作 + 一份可测的文档构造器。
//
// 口径（产品已拍板）：
//   · 一块画布 = 一个 Board 产物（type=board）；用户可以有很多块。
//   · 「画布模式」= 把当前产物作为**唯一节点**塞进一块新画布（版本按用户眼前那份钉住）；
//   · 产物列表的「新建画布」= 空白画布。
//
// 为什么单独一个文件而不是写在组件里：
//   ① `buildCanvasDoc` 是纯函数（不碰 store / transport），Node 里能直接钉住节点形状 ——
//      节点字段拼错的表现是"bridge 回 BAD_REQUEST / 画布上一片空白"，只有测试能提前抓到；
//   ② createCanvas / openCanvas 要被三处 UI（右键菜单 / 画布切换器 / 产物页）共用，
//      写三份必然漂移（一处忘记 refreshArtifacts → 新画布在切换器里看不见）。
//
// 依赖方向：这里 import store 与 transport，store **不** import 这里 —— 不会成环。
// 之所以用 `getState()` 而不是 React hook：这几个动作都从事件回调里调用，不是渲染期。
import { t as i18nT } from '../i18n'
import { getTransport } from '../transport'
import { useAppStore } from '../store/useAppStore'
import { useBoardStore } from '../store/useBoardStore'
import { BOARD_SCHEMA, DEFAULT_ARTIFACT_VIEWPORT, buildBlankCanvasDoc, defaultArtifactFrameSize } from './board'
import type { BoardEdge, BoardWireDoc, BoardWireNode } from './board'
import type { ArtifactListItem } from '../transport/types'

/** 画布上那个产物节点的引用（版本已解析成具体数字：0 = 跟随最新，>0 = 钉住）。 */
export interface CanvasNodeRef {
  artifactId: string
  version: number
  entry: string
}

export interface BuildCanvasDocOptions extends CanvasNodeRef {
  /** 文档标题（画布头部显示的就是它）。 */
  title: string
}

export interface CreateCanvasOptions {
  /** 产物标题（缺省「未命名画布」）；同时作为画布文档标题。 */
  title?: string
  /** 给了就建"包着这个产物"的画布；不给就是空白画布。 */
  node?: CanvasNodeRef
}

export interface CreateCanvasResult {
  ok: boolean
  id?: string
  error?: string
}

/**
 * 画布显示名（切换器按钮 / 菜单项共用）。
 *
 * 判定顺序是这条 P1 的核心：**当前**画布的真相是 Board **文档标题** —— 顶栏就地编辑改的
 * 就是它，产物标题不会跟着变（产物标题只在产物页/产物卡片上改）。所以当前画布必须
 * `docTitle → 产物标题 → 未命名画布`，否则用户把「未命名画布」改名成「产品评审」之后，
 * 切换器还显示旧产物名，看起来像"没改成功"。
 *
 * 其它画布没有文档标题可读（store 里只有当前这块板），继续用列表里的产物标题；
 * 任何情况下都不返回空串（空白按钮比旧名字更糟）。
 */
export function canvasLabel(opts: {
  /** 是不是当前打开的那块画布。 */
  current: boolean
  /** 当前 Board 的文档标题（只有 current=true 时才有意义）。 */
  docTitle?: string
  /** 列表里的产物标题。 */
  artifactTitle?: string
  /** 最后兜底（i18n 的「未命名画布」）。 */
  fallback: string
}): string {
  const doc = String(opts.docTitle ?? '').trim()
  const artifact = String(opts.artifactTitle ?? '').trim()
  const name = opts.current ? doc || artifact : artifact
  return name || String(opts.fallback ?? '').trim()
}

/**
 * 产物页「新建画布」成功后是否关闭产物页。
 *
 * 抽成一个函数只为一件事：这条分支要能进 Node 测试（组件级测试得拉 React/jsdom）。
 * 成功 → 关页（Board 是在产物页**下面**打开的，不关页就永远被盖住）；失败 → 留在原页
 * （用户还有上下文与重试入口，先关页等于把失败现场一起收走）。
 */
export function shouldCloseArtifactsAfterCreate(result: { ok: boolean }): boolean {
  return result.ok === true
}

/**
 * 画布切换器用的列表：优先用切换器**自己拉的** Board 列表（`type=board`，不受产物页
 * q/type 筛选影响），拉取失败（null）时回退到产物页那份列表里过滤出的 Board。
 *
 * 为什么必须分开取：`artifacts.items` 是**服务端过滤后**的结果。用户在产物页把类型
 * 筛成 HTML 之后，那份列表里一块 Board 都没有 —— 切换器跟着它读就会"当前画布也不见了"，
 * 用户连切回去都做不到。列表来源是这里唯一需要判断的事，所以做成纯函数（可测）。
 */
export function resolveCanvasList(
  own: readonly ArtifactListItem[] | null,
  pageItems: readonly ArtifactListItem[],
): readonly ArtifactListItem[] {
  if (own) return own
  return pageItems.filter((a) => a.type === 'board')
}

/** 画布节点的默认左上角（世界坐标）：与 store.addArtifact 的落点同一量级。 */
const CANVAS_NODE_AT = { x: 80, y: 80 } as const

/**
 * 造一份只含一个产物节点的 BoardDoc（线上形状）。
 *
 * 为什么用 board.json 的线上形状而不是渲染侧 BoardDoc：这份文档直接交给 bridge 落盘，
 * 中间不过 `boardToWire`（那需要一份渲染侧文档，等于为了新建先造一个假 store 状态）。
 * 线上形状由 Go 的 ValidateBoardDoc 做最终裁决，这里只保证字段齐全。
 *
 * `display: 'snapshot'` 是刻意写死的默认值：新画布展示的是**被钉住那一版的快照**，
 * 而不是跟随最新的活页面（与 Board 节点的默认语义一致）。
 */
export function buildCanvasDoc(opts: BuildCanvasDocOptions): BoardWireDoc {
  const artifactId = String(opts.artifactId ?? '').trim()
  const entry = String(opts.entry ?? '').trim()
  // 版本非法（NaN / 负数）一律归 0（= 跟随最新）：Go 侧拒绝负版本，NaN 会序列化成 null。
  // 0 是合法语义，坏输入至少不会让整份文档被 BAD_REQUEST 打回。
  const raw = Number(opts.version)
  const version = Number.isFinite(raw) && raw > 0 ? Math.floor(raw) : 0
  // 与 store.addArtifactNode 同一条首帧规则：视口是桌面预设，frame 按视口比例给基准
  // 尺寸（400×250）。第一张整页快照回来后，store 会把这个"仍是自动首帧"的 frame 调成
  // 整页比例；写死 520×360 会让这条规则在"画布模式"新建的节点上失效。
  const viewport = { ...DEFAULT_ARTIFACT_VIEWPORT }
  const size = defaultArtifactFrameSize(viewport)
  const node: BoardWireNode = {
    id: `n_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
    kind: 'artifact',
    frame: { x: CANVAS_NODE_AT.x, y: CANVAS_NODE_AT.y, w: size.w, h: size.h },
    artifact: { artifactId, version, entry, display: 'snapshot', viewport },
  }
  const edges: BoardEdge[] = []
  return {
    // 写当前 schema（2）：groups 等结构性字段缺省，版本号必须是 Go 侧 boardSchema
    // 认的那个（计划 §2.3）。
    schema: BOARD_SCHEMA,
    title: String(opts.title ?? ''),
    nodes: [node],
    edges,
  }
}

/**
 * 新建一块画布并打开它。
 *
 * 顺序是刻意的：先建产物 → 刷新产物列表 → 打开。刷新必须在打开之前发起：新画布是靠
 * `artifact_published` 之外的一条显式 refresh 才进列表的（事件只更新已有条目、不插卡片），
 * 而画布切换器/产物页读的就是那份列表 —— 少了它，用户"新建成功但列表里没有"。
 *
 * 失败一律 toast（调用点大多是菜单项，没有别的地方能显示错误），并把 error 交给调用方
 * 决定是否重试。成功时画布由 openArtifactTab 分流到 BoardPage（type=board）。
 */
export async function createCanvas(opts: CreateCanvasOptions = {}): Promise<CreateCanvasResult> {
  const st = useAppStore.getState()
  const ws = String(st.workspace ?? '').trim()
  const title = String(opts.title ?? '').trim() || i18nT('bd.canvas.untitled')
  if (!ws) {
    const msg = i18nT('bd.canvas.fail').replace('{err}', i18nT('bd.canvas.noWorkspace'))
    st.showToast(msg, 'error')
    return { ok: false, error: msg }
  }
  // 从画布切换器里"新建"时当前板可能是脏的：先落盘再开新板，否则那份编辑会被
  // openArtifactTab 换掉的文档状态静默吞掉（与 openCanvas 同一条纪律）。
  await saveCurrentBoardIfDirty()
  const board = opts.node
    ? buildCanvasDoc({ ...opts.node, title })
    : buildBlankCanvasDoc(title)
  try {
    const r = await getTransport().artifactBoardCreate({
      workspace: ws,
      title,
      board: board as unknown as Record<string, unknown>,
    })
    if (!r.ok || !r.id) {
      const msg = i18nT('bd.canvas.fail').replace('{err}', r.error ?? '')
      st.showToast(msg, 'error')
      return { ok: false, error: msg }
    }
    st.refreshArtifacts()
    const opened = await useAppStore.getState().openArtifactTab(r.id)
    if (!opened.ok) return { ok: false, id: r.id, error: opened.error }
    return { ok: true, id: r.id }
  } catch (e) {
    const msg = i18nT('bd.canvas.fail').replace('{err}', e instanceof Error ? e.message : String(e))
    useAppStore.getState().showToast(msg, 'error')
    return { ok: false, error: msg }
  }
}

/**
 * 打开另一块画布（画布切换器）。
 *
 * 当前板有未保存的修改时**先落盘再切走**：Board store 只有一份文档状态，直接打开新板
 * 会把旧板的编辑丢掉（没有"后台标签"这回事）。保存失败也继续切 —— 与 duplicateBoard
 * 同一取舍：让用户到新板上去处理，而不是卡在旧板上动不了。
 */
export async function openCanvas(id: string): Promise<{ ok: boolean; error?: string }> {
  await saveCurrentBoardIfDirty()
  return useAppStore.getState().openArtifactTab(id)
}

/**
 * 当前板有未保存的修改就先落盘。
 *
 * 失败也继续（不抛）：saveArtifactNow 自己把错误写进 store（状态条 / toast），而切换
 * 动作被卡住比"带着冲突去新板"更糟 —— 与 duplicateBoard 的取舍一致。
 */
async function saveCurrentBoardIfDirty(): Promise<void> {
  const board = useBoardStore.getState()
  if (!board.dirty) return
  try {
    await board.saveArtifactNow()
  } catch {
    // 见上：错误已经在 store 里，调用方不该因为保存失败而停在原地。
  }
}
