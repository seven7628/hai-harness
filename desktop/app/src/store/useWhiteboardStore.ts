// 可编辑白板的状态（Slice 1）：场景 / 选中 / 视口 / 工具 / 历史 / Ask / 持久化。
//
// 三条设计约束：
//   ① 场景只有 `applyOps` 一个写入口（拖动、改色、Agent 都是 ops）—— 历史、持久化、
//      校验因此只有一份实现，不会出现「某种改法没进历史」这类幽灵 bug；
//   ② 视口是**屏幕**概念（x/y 为屏幕像素偏移、k 为缩放），场景是世界坐标，两者不混；
//   ③ 白板是右栏里的一个「全屏页面」而不是新标签（规格 §8）：store 只管 open 标志，
//      标签持久化一行都不碰。
import { create } from 'zustand'
import { t as i18nT } from '../i18n'
import { useAppStore } from './useAppStore'
import { getTransport } from '../transport'
import { setWhiteboardOpenHandler, setWhiteboardPublishedHandler, type WhiteboardOpenRequest } from '../lib/whiteboardBridge'
import {
  applyOps as applyOpsPure,
  boardHeadBounds,
  clampZoom,
  DEFAULT_VIEWPORT,
  emptyWhiteboardScene,
  fitViewport,
  makeComment,
  makeElement,
  parseSavedScene,
  parseSceneValue,
  removeElements,
  sceneBounds,
  sceneContentKey,
  seedWhiteboard,
  serializeScene,
  whiteboardStorageKey,
  zoomViewportAt,
  type ApplyResult,
  type WhiteboardElement,
  type WhiteboardOp,
  type WhiteboardPatch,
  type WhiteboardScene,
  type WhiteboardTone,
  type WhiteboardTool,
  type WhiteboardViewport,
} from '../lib/whiteboard'

/** 历史深度：白板场景是纯数据快照（几十 KB 上限），60 步足够，且不会吃内存。 */
const HISTORY_MAX = 60
/** 持久化防抖（规格 §6：400ms）。 */
const SAVE_DEBOUNCE = 400
/** artifact 发布比 localStorage 重得多：合并 1.2s 内的连续编辑，避免一次拖动发几十版。 */
const ARTIFACT_SAVE_DEBOUNCE = 1200
/** 方向键连续微调的合并窗口：600ms 内的连按只记一条历史。 */
const NUDGE_MERGE_MS = 600

export type WhiteboardEditField = 'title' | 'body' | 'text' | 'label'

export interface WhiteboardEdit {
  id: string
  field: WhiteboardEditField
}

export interface WhiteboardSource {
  workspace: string
  artifactId: string
  version: number
  entry: string
  title?: string
  srcPath: string
}

export interface WhiteboardState {
  open: boolean
  /** 打开来源：undefined = 本地 demo；有值 = artifact 版本（读写 whiteboard.json）。 */
  source?: WhiteboardSource
  loading: boolean
  /** 场景真的从 whiteboard.json 落地过。保存闸门只认它 —— loading 中的空骨架不是"用户的白板"。 */
  ready: boolean
  /** 有未发布的本地修改。close/save 只看它，避免"打开就保存"刷版本。 */
  dirty: boolean
  saving: boolean
  error: string
  /** 保存撞上 VERSION_CONFLICT：本地编辑保留，等用户显式选择"加载最新版（丢弃我的修改）"。 */
  conflict: boolean
  conflictVersion?: number
  version?: number
  versionId?: string
  /** 持久化作用域（= 打开时的 workspace）。换工作区后重新加载。 */
  scope: string
  scene: WhiteboardScene
  selection: string[]
  viewport: WhiteboardViewport
  /** 画布可视区尺寸（fit / 以中心缩放要用；由 Canvas 的 ResizeObserver 写入）。 */
  size: { w: number; h: number }
  tool: WhiteboardTool
  editing: WhiteboardEdit | null
  past: WhiteboardScene[]
  future: WhiteboardScene[]
  /** 首次打开（或换了工作区）需要自动适配一次；之后尊重用户自己的视口。 */
  needFit: boolean
  askOpen: boolean
  agentBusy: boolean
  /** Ask 失败时的说明（不弹窗、贴在输入条上，场景不动）。 */
  agentNote: string
  lastSavedAt?: number

  openWhiteboard: () => void
  openArtifact: (req: WhiteboardOpenRequest) => Promise<void>
  /** 重载服务端最新版。`discard` = 用户显式确认丢弃本地修改（冲突解决按钮）。 */
  reloadArtifact: (opts?: { discard?: boolean }) => Promise<void>
  /** 冲突后的显式动作：加载最新版并丢弃本地修改（不自动执行）。 */
  resolveConflict: () => Promise<void>
  saveArtifactNow: () => Promise<void>
  closeWhiteboard: () => void
  setTool: (tool: WhiteboardTool) => void
  setViewport: (vp: WhiteboardViewport) => void
  setSize: (size: { w: number; h: number }) => void
  zoomAtScreen: (anchor: { x: number; y: number }, k: number) => void
  zoomTo: (k: number) => void
  fitToView: () => void

  select: (id: string | null, additive?: boolean) => void
  setSelection: (ids: string[]) => void
  clearSelection: () => void

  applyOps: (ops: WhiteboardOp[]) => ApplyResult
  updateElement: (id: string, patch: WhiteboardPatch) => void
  moveElement: (id: string, x: number, y: number) => void
  moveElements: (moves: { id: string; x: number; y: number }[]) => void
  beginGesture: () => void
  endGesture: () => void
  nudge: (dx: number, dy: number) => void
  setTone: (tone: WhiteboardTone) => void
  removeSelected: () => void
  duplicateSelected: () => void
  addAt: (kind: 'card' | 'text' | 'note' | 'shape' | 'comment', at: { x: number; y: number }) => string
  /**
   * 把当前白板替换成示例模板（知识地图）。可撤销：当前场景进 past，一步 undo 回到原样。
   * 非空场景要不要二次确认由 UI 负责，store 只做「替换 + 历史」。
   */
  insertExampleTemplate: () => void

  beginEdit: (id: string, field: WhiteboardEditField) => void
  commitEdit: (id: string, field: WhiteboardEditField, value: string) => void
  cancelEdit: () => void

  undo: () => void
  redo: () => void

  setAskOpen: (open: boolean) => void
  setAgentBusy: (busy: boolean) => void
  setAgentNote: (note: string) => void
  saveNow: () => void
}

// —— 手势快照（不放进 state：它只是「这次拖动开始前的场景」，不该触发重渲）——
let gestureBase: WhiteboardScene | null = null
let lastNudgeAt = 0
let saveTimer: ReturnType<typeof setTimeout> | undefined
let artifactTimer: ReturnType<typeof setTimeout> | undefined
let artifactQueued = false
let agentBusyTimer: ReturnType<typeof setTimeout> | undefined

/**
 * 文档世代令牌（P0-1 / P2-10）。
 *
 * 每次 openArtifact / openWhiteboard / closeWhiteboard 都 `++docSeq`：异步 get/save
 * 回包只有「发起时的世代仍是最新」才允许落地。没有它，打开 B 时 A 的迟到回包会把
 * A 的场景写进 B（更糟的是 get 失败时 baseVersion 为空，CAS 也挡不住）。
 *
 * `docToken` 是**已落地文档**的身份（`artifactId@seq`），定时器捕获它：fire 时对不上
 * 就说明用户已经换了白板，这个保存属于上一块板，直接丢弃。
 */
let docSeq = 0
let docToken = ''

/** Ask 的硬兜底：纯工具轮/会话切换可能收不到收尾信号，不能永久 busy（P1-5）。 */
const AGENT_BUSY_TIMEOUT = 120_000

function clearDocTimers(): void {
  if (saveTimer) { clearTimeout(saveTimer); saveTimer = undefined }
  if (artifactTimer) { clearTimeout(artifactTimer); artifactTimer = undefined }
  if (agentBusyTimer) { clearTimeout(agentBusyTimer); agentBusyTimer = undefined }
  artifactQueued = false
}

/** 开始一份新文档：作废在途请求与上一块白板的定时器，返回本次世代号。 */
function beginDoc(): number {
  docSeq++
  docToken = ''
  clearDocTimers()
  return docSeq
}

function readStorage(key: string): string | null {
  try {
    return globalThis.localStorage?.getItem(key) ?? null
  } catch {
    return null
  }
}

function writeStorage(key: string, value: string): void {
  try {
    globalThis.localStorage?.setItem(key, value)
  } catch {
    /* 配额满 / 无 localStorage（测试环境）：白板仍可用，只是这次不落盘 */
  }
}

function clampVp(vp: WhiteboardViewport): WhiteboardViewport {
  return { x: Number.isFinite(vp.x) ? vp.x : 0, y: Number.isFinite(vp.y) ? vp.y : 0, k: clampZoom(vp.k) }
}

function pruneSelection(scene: WhiteboardScene, ids: string[]): string[] {
  return ids.filter((id) => scene.elements.some((e) => e.id === id) || scene.arrows.some((a) => a.id === id))
}

function samePos(a: WhiteboardElement, b: { x: number; y: number }): boolean {
  return a.x === b.x && a.y === b.y
}

export const useWhiteboardStore = create<WhiteboardState>((set, get) => {
  /** 唯一的「写入场景 + 记历史」入口（内部用；对外仍只有 applyOps 等语义化动作）。 */
  const commitScene = (scene: WhiteboardScene, extra: Partial<WhiteboardState> = {}): void => {
    const s = get()
    set({
      scene,
      past: [...s.past, s.scene].slice(-HISTORY_MAX),
      future: [],
      selection: pruneSelection(scene, s.selection),
      dirty: true,
      ...extra,
    })
    scheduleSave(true)
  }

  const scheduleSave = (artifact = false): void => {
    if (saveTimer) clearTimeout(saveTimer)
    saveTimer = setTimeout(() => get().saveNow(), SAVE_DEBOUNCE)
    // 只有**场景变化**才发布；视口平移/缩放只写 localStorage，否则拖一次画布发几十版。
    if (!artifact) return
    // 上一次保存失败的 error 属于**旧场景**：用户又改了，就该允许重试。冲突除外 ——
    // 冲突要等用户显式选择，不能被一次拖动悄悄清掉。加载失败由 ready=false 挡住，
    // 不靠 error（所以这里只在 ready 时清）。
    if (get().error && get().ready && !get().conflict) set({ error: '' })
    const s = get()
    const src = s.source
    // 没落地（loading / get 失败）时排保存，等于把空骨架写成新版本。
    if (!src || !s.ready || s.loading || !docToken) return
    // 捕获**排程时**的文档身份：fire 时对不上就说明用户已经换了白板（P0-2）。
    const token = docToken
    if (artifactTimer) clearTimeout(artifactTimer)
    artifactTimer = setTimeout(() => {
      artifactTimer = undefined
      const cur = get()
      if (docToken !== token || cur.source?.artifactId !== src.artifactId) return
      if (!cur.ready || cur.loading || cur.error || !cur.dirty) return
      void cur.saveArtifactNow()
    }, ARTIFACT_SAVE_DEBOUNCE)
  }

  return {
    open: false,
    source: undefined,
    loading: false,
    ready: false,
    dirty: false,
    saving: false,
    error: '',
    conflict: false,
    conflictVersion: undefined,
    version: undefined,
    versionId: undefined,
    scope: '',
    // 新板默认**空白**：知识地图（seedWhiteboard）只是示例模板，由用户主动插入
    // （insertExampleTemplate）。以前把 seed 当初始 scene，用户新建白板就冒出一张
    // 成品图，被当成 bug 报上来。
    scene: emptyWhiteboardScene(),
    selection: [],
    viewport: { ...DEFAULT_VIEWPORT },
    size: { w: 0, h: 0 },
    tool: 'select',
    editing: null,
    past: [],
    future: [],
    needFit: true,
    askOpen: false,
    agentBusy: false,
    agentNote: '',

    openWhiteboard: () => {
      const scope = String(useAppStore.getState().workspace ?? '')
      const cur = get()
      if (cur.open && cur.scope === scope) {
        set({ open: true })
        return
      }
      // 本地 demo 也是一份文档：换来源时作废在途的 artifact get/save。
      beginDoc()
      const saved = parseSavedScene(readStorage(whiteboardStorageKey(scope)))
      // 没有存档 = 一块全新白板：空板，不是示例知识地图（已有存档原样保留）。
      const scene = saved?.scene ?? emptyWhiteboardScene()
      set({
        open: true,
        source: undefined,
        loading: false,
        ready: true,
        dirty: false,
        saving: false,
        error: '',
        conflict: false,
        conflictVersion: undefined,
        version: undefined,
        versionId: undefined,
        scope,
        scene,
        viewport: saved?.viewport ? { ...saved.viewport } : { ...DEFAULT_VIEWPORT },
        // 有存档就回到上次的位置；没有（新空板）则等画布量到尺寸后自动适配一次。
        needFit: !saved?.viewport,
        selection: [],
        past: [],
        future: [],
        editing: null,
        askOpen: false,
        agentBusy: false,
        agentNote: '',
        tool: 'select',
        lastSavedAt: saved?.updatedAt,
      })
    },

    openArtifact: async (req) => {
      // 白板页面先打开（空骨架），再异步拉场景；失败也留在页面上显示错误，不闪回标签。
      //
      // 关键（P0-1）：await 前必须把 scene 换成**空骨架**，不能沿用上一块白板。
      // 否则打开 B 的这段时间里画布上还是 A 的内容，用户一拖一改就把 A 写进了 B。
      const seq = beginDoc()
      useAppStore.getState().setRightMaximized(true)
      set({
        open: true,
        scope: req.workspace,
        source: { ...req },
        scene: emptyWhiteboardScene(),
        viewport: { ...DEFAULT_VIEWPORT },
        needFit: true,
        loading: true,
        ready: false,
        dirty: false,
        saving: false,
        error: '',
        conflict: false,
        conflictVersion: undefined,
        version: undefined,
        versionId: undefined,
        selection: [],
        past: [],
        future: [],
        editing: null,
        askOpen: false,
        agentBusy: false,
        agentNote: '',
        tool: 'select',
      })
      try {
        const r = await getTransport().artifactWhiteboardGet({
          workspace: req.workspace, id: req.artifactId, version: req.version,
        })
        // 用户在 await 期间又打开了别的白板：这次回包属于上一份文档，整包丢弃。
        if (seq !== docSeq) return
        if (!r.ok || !r.scene) {
          set({ loading: false, ready: false, error: i18nT('wb.loadFail').replace('{err}', r.error ?? '') })
          return
        }
        const scene = parseSceneValue(r.scene)
        if (!scene) {
          set({ loading: false, ready: false, error: i18nT('wb.badScene') })
          return
        }
        // 只有真正落地才发令牌：保存定时器/回执都认它，loading 中的空板永远没有身份。
        docToken = `${req.artifactId}@${seq}`
        set({
          scene,
          viewport: scene.viewport ? { ...scene.viewport } : { ...DEFAULT_VIEWPORT },
          needFit: !scene.viewport,
          loading: false,
          ready: true,
          dirty: false,
          error: '',
          version: r.version ?? req.version,
          versionId: r.versionId,
          source: {
            ...req,
            version: r.version ?? req.version,
            ...(r.entry ? { entry: r.entry } : {}),
            ...(req.title ? {} : { title: scene.title }),
          },
        })
      } catch (e) {
        if (seq !== docSeq) return
        set({ loading: false, ready: false, error: e instanceof Error ? e.message : String(e) })
      }
    },

    reloadArtifact: async (opts) => {
      const s = get()
      const src = s.source
      if (!src) return
      const seq = docSeq
      const prevScene = s.scene
      const prevSelection = s.selection
      // 冲突/Agent 发布后要读**最新版**，不能再用旧 s.version 把旧内容读回来。
      const r = await getTransport().artifactWhiteboardGet({
        workspace: src.workspace, id: src.artifactId,
      })
      if (seq !== docSeq || get().source?.artifactId !== src.artifactId) return
      if (!r.ok || !r.scene) {
        set({ loading: false, error: i18nT('wb.loadFail').replace('{err}', r.error ?? '') })
        return
      }
      const scene = parseSceneValue(r.scene)
      if (!scene) {
        set({ loading: false, error: i18nT('wb.badScene') })
        return
      }
      // 内容一致（自己的保存回声 / Agent 重写了同样内容）：**不清历史**，只对齐版本号。
      // 只有内容真的变了才丢弃 past/future —— 那两步撤销的是另一份文档。
      const same = sceneContentKey(prevScene) === sceneContentKey(scene)
      const discard = opts?.discard === true || !same
      set({
        scene: same ? prevScene : scene,
        selection: same ? prevSelection : pruneSelection(scene, prevSelection),
        ...(discard ? { past: [], future: [] } : {}),
        ready: true,
        loading: false,
        dirty: false,
        saving: false,
        conflict: false,
        conflictVersion: undefined,
        version: r.version ?? s.version,
        versionId: r.versionId ?? s.versionId,
        error: '',
        needFit: false,
      })
    },

    resolveConflict: async () => {
      // 显式动作：用户在冲突状态条上点「加载最新版（丢弃我的修改）」才走到这里。
      // 保存失败时 reloadArtifact 会留下 error 且 conflict 仍为 true，可以重试。
      await get().reloadArtifact({ discard: true })
    },

    saveArtifactNow: async () => {
      const s = get()
      const src = s.source
      // 前置闸（P0-1）：没有来源 / 还没落地 / 有错误 / 冲突未解决 —— 一律不发保存。
      // 尤其是 get 失败（ready=false）：此时 baseVersion 为空，CAS 挡不住，写出去就是
      // 用空骨架覆盖别人刚发布的白板。
      if (!src || s.loading || !s.ready || s.error || s.conflict) return
      if (s.saving) { artifactQueued = true; return }
      const seq = docSeq
      const token = docToken
      const sceneAtSave = s.scene
      const viewportAtSave = s.viewport
      set({ saving: true, error: '' })
      try {
        const r = await getTransport().artifactWhiteboardSave({
          workspace: src.workspace,
          id: src.artifactId,
          ...(s.version ? { baseVersion: s.version } : {}),
          // viewport 跟着场景走：下次打开回到用户离开的位置。
          scene: { ...sceneAtSave, viewport: viewportAtSave } as unknown as Record<string, unknown>,
        })
        // 回包到达时文档已经换了（open B / close）：不许把 A 的版本号写到 B 上。
        if (seq !== docSeq || docToken !== token || get().source?.artifactId !== src.artifactId) return
        if (!r.ok) {
          if (r.code === 'VERSION_CONFLICT') {
            // 不自动 reload（P1-2）：那会静默抹掉本地编辑。保留场景 + 冲突状态，
            // 由用户在状态条上显式选择"加载最新版（丢弃我的修改）"。
            artifactQueued = false
            set({
              saving: false,
              conflict: true,
              conflictVersion: r.currentVersion,
              error: i18nT(r.currentVersion ? 'wb.conflict' : 'wb.conflictUnknown')
                .replace('{version}', String(r.currentVersion ?? '')),
            })
            return
          }
          set({ saving: false, error: i18nT('wb.saveFail').replace('{err}', r.error ?? '') })
          if (artifactQueued) { artifactQueued = false; void get().saveArtifactNow() }
          return
        }
        const cur = get()
        // 保存回执里的 version 是唯一真值：内容没变时 PublishCollected 是幂等的
        // （不建新版本、回同一个 version），所以不能假设 base+1，也不能让版本倒退。
        const nextVersion = Math.max(r.version ?? 0, src.version, cur.version ?? 0) || undefined
        set({
          saving: false,
          error: '',
          conflict: false,
          conflictVersion: undefined,
          // 保存期间又改了：保留 dirty，下一轮定时器会再发一版。
          dirty: cur.scene === sceneAtSave && cur.viewport === viewportAtSave ? false : cur.dirty,
          lastSavedAt: Date.now(),
          ...(nextVersion ? { version: nextVersion } : {}),
          ...(r.versionId ? { versionId: r.versionId } : {}),
        })
        if (artifactQueued) { artifactQueued = false; void get().saveArtifactNow() }
      } catch (e) {
        if (seq !== docSeq || docToken !== token) return
        set({ saving: false, error: e instanceof Error ? e.message : String(e) })
        if (artifactQueued) { artifactQueued = false; void get().saveArtifactNow() }
      }
    },

    closeWhiteboard: () => {
      const s = get()
      if (s.source) {
        // artifact 版：只有真加载成功、有改动、且没有未解决错误才保存。
        // get 失败时 ready=false，这里必须什么都不做 —— 这正是 P0-1 的"空板写进新产物"。
        if (s.ready && s.dirty && !s.error && !s.loading) void get().saveArtifactNow()
      } else {
        // 本地 demo 没有版本库，关闭即落 localStorage（P2-1：artifact 模式不写）。
        get().saveNow()
      }
      // 关页即作废：在途 get/save 回包与定时器都不许再改 store。
      beginDoc()
      set({
        open: false,
        saving: false,
        editing: null,
        askOpen: false,
        agentBusy: false,
        agentNote: '',
        conflict: false,
      })
    },

    setTool: (tool) => set({ tool, editing: null }),

    setViewport: (vp) => {
      set({ viewport: clampVp(vp), needFit: false })
      scheduleSave()
    },

    setSize: (size) => set({ size }),

    zoomAtScreen: (anchor, k) => {
      set({ viewport: zoomViewportAt(get().viewport, anchor, k), needFit: false })
      scheduleSave()
    },

    zoomTo: (k) => {
      const { size, viewport } = get()
      const anchor = size.w > 0 ? { x: size.w / 2, y: size.h / 2 } : { x: 0, y: 0 }
      set({ viewport: zoomViewportAt(viewport, anchor, k), needFit: false })
      scheduleSave()
    },

    fitToView: () => {
      const { scene, size } = get()
      if (size.w < 40 || size.h < 40) {
        set({ needFit: true })
        return
      }
      set({ viewport: fitViewport(sceneBounds(scene), size), needFit: false })
      scheduleSave()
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

    setSelection: (ids) => set({ selection: pruneSelection(get().scene, ids) }),
    clearSelection: () => set({ selection: [] }),

    applyOps: (ops) => {
      const s = get()
      const res = applyOpsPure(s.scene, ops)
      if (res.applied) {
        set({
          scene: res.scene,
          past: [...s.past, s.scene].slice(-HISTORY_MAX),
          future: [],
          selection: pruneSelection(res.scene, s.selection),
          agentNote: '',
          dirty: true,
        })
        scheduleSave(true)
      }
      return res
    },

    updateElement: (id, patch) => {
      get().applyOps([{ op: 'update', id, patch }])
    },

    moveElement: (id, x, y) => get().moveElements([{ id, x, y }]),

    // 拖动热路径：**不记历史、不落盘**（pointerup 时由 endGesture 合并成一条）。
    moveElements: (moves) => {
      const s = get()
      if (!moves.length) return
      const byId = new Map(moves.map((m) => [m.id, m]))
      let changed = false
      const elements = s.scene.elements.map((el) => {
        const m = byId.get(el.id)
        if (!m || samePos(el, m)) return el
        changed = true
        return { ...el, x: m.x, y: m.y }
      })
      if (!changed) return
      set({ scene: { ...s.scene, elements } })
    },

    beginGesture: () => {
      gestureBase = get().scene
    },

    endGesture: () => {
      const base = gestureBase
      gestureBase = null
      if (!base) return
      const cur = get().scene
      if (cur === base) return // 只是点了一下，没动：不产生历史
      set({ past: [...get().past, base].slice(-HISTORY_MAX), future: [], dirty: true })
      scheduleSave(true)
    },

    nudge: (dx, dy) => {
      const s = get()
      if (!s.selection.length) return
      const now = Date.now()
      const merge = now - lastNudgeAt < NUDGE_MERGE_MS
      lastNudgeAt = now
      const ids = new Set(s.selection)
      const elements = s.scene.elements.map((el) => (ids.has(el.id) ? { ...el, x: el.x + dx, y: el.y + dy } : el))
      const scene = { ...s.scene, elements }
      if (merge) set({ scene, dirty: true })
      else set({ scene, past: [...s.past, s.scene].slice(-HISTORY_MAX), future: [], dirty: true })
      scheduleSave(true)
    },

    setTone: (tone) => {
      const { selection } = get()
      if (!selection.length) return
      get().applyOps(selection.map((id) => ({ op: 'update', id, patch: { tone } }) as WhiteboardOp))
    },

    removeSelected: () => {
      const { selection, scene } = get()
      if (!selection.length) return
      const next = removeElements(scene, selection)
      if (next === scene) return
      commitScene(next, { selection: [] })
    },

    duplicateSelected: () => {
      const s = get()
      const picked = s.scene.elements.filter((e) => s.selection.includes(e.id))
      if (!picked.length) return
      const copies: WhiteboardElement[] = picked.map((el) => ({
        ...el,
        id: `${el.id}_c${Math.random().toString(36).slice(2, 5)}`,
        x: el.x + 28,
        y: el.y + 28,
      }))
      const res = applyOpsPure(s.scene, copies.map((element) => ({ op: 'add', element })))
      if (!res.applied) return
      set({
        scene: res.scene,
        past: [...s.past, s.scene].slice(-HISTORY_MAX),
        future: [],
        selection: copies.map((c) => c.id),
        dirty: true,
      })
      scheduleSave(true)
    },

    addAt: (kind, at) => {
      const s = get()
      const copy = {
        title: i18nT('wb.newCard'),
        text: i18nT('wb.newText'),
        note: i18nT('wb.newNote'),
        author: i18nT('wb.you'),
      }
      const el = kind === 'comment' ? makeComment(at, copy) : makeElement(kind, at, copy)
      const res = applyOpsPure(s.scene, [{ op: 'add', element: el }])
      if (!res.applied) return ''
      set({
        scene: res.scene,
        past: [...s.past, s.scene].slice(-HISTORY_MAX),
        future: [],
        selection: [el.id],
        tool: 'select',
        dirty: true,
      })
      scheduleSave(true)
      return el.id
    },

    // 示例模板的唯一入口（新板默认空白后，知识地图从「打开即成品」改成「用户主动插入」）。
    // 语义与普通编辑一致：当前场景进 past（一步 undo 回到原样）、清 future、dirty=true，
    // 然后交给现有防抖保存/发布链路 —— 这里**不直接发版本**。
    insertExampleTemplate: () => {
      const s = get()
      const scene = seedWhiteboard()
      // 已经是示例（重复点插入）：不制造一条「撤销后什么都没变」的历史。
      if (sceneContentKey(s.scene) === sceneContentKey(scene)) return
      commitScene(scene, { selection: [] })
      // 模板坐标从板头往右下铺开，插到空板上通常落在当前视口外：顺手适配一次，
      // 插完就能看见。画布还没量到尺寸时 fitToView 只置 needFit，不会乱跳。
      get().fitToView()
    },

    beginEdit: (id, field) => set({ editing: { id, field } }),

    commitEdit: (id, field, value) => {
      const s = get()
      const el = s.scene.elements.find((e) => e.id === id)
      set({ editing: null })
      if (!el) return
      // 字段名即数据键：card 有 title/body，shape 是 label，其余元素只有 text。
      const before = field === 'title'
        ? (el.type === 'card' ? el.title : '')
        : field === 'body'
          ? (el.type === 'card' ? el.body ?? '' : '')
          : field === 'label'
            ? (el.type === 'shape' ? el.label ?? '' : '')
            : (el.type === 'text' || el.type === 'note' ? el.text : '')
      if (before === value) return
      const patch: WhiteboardPatch = field === 'title'
        ? { title: value }
        : field === 'body'
          ? { body: value }
          : field === 'label'
            ? { label: value }
            : { text: value }
      get().applyOps([{ op: 'update', id, patch }])
    },

    cancelEdit: () => set({ editing: null }),

    undo: () => {
      const s = get()
      if (!s.past.length) return
      const prev = s.past[s.past.length - 1]
      set({
        scene: prev,
        past: s.past.slice(0, -1),
        future: [s.scene, ...s.future].slice(0, HISTORY_MAX),
        selection: pruneSelection(prev, s.selection),
        editing: null,
        dirty: true,
      })
      scheduleSave(true)
    },

    redo: () => {
      const s = get()
      if (!s.future.length) return
      const next = s.future[0]
      set({
        scene: next,
        past: [...s.past, s.scene].slice(-HISTORY_MAX),
        future: s.future.slice(1),
        selection: pruneSelection(next, s.selection),
        editing: null,
        dirty: true,
      })
      scheduleSave(true)
    },

    setAskOpen: (open) => set({ askOpen: open, agentNote: open ? get().agentNote : '' }),
    setAgentBusy: (busy) => {
      if (agentBusyTimer) { clearTimeout(agentBusyTimer); agentBusyTimer = undefined }
      set({ agentBusy: busy })
      if (!busy) return
      // 硬兜底（P1-5）：Ask 的监听靠会话事件收尾，纯工具轮/会话切换可能永远等不到
      // 收尾信号。到点强制解除 busy，并说清"没有可应用的修改/没有发布"。
      agentBusyTimer = setTimeout(() => {
        agentBusyTimer = undefined
        const cur = get()
        if (!cur.agentBusy) return
        set({
          agentBusy: false,
          agentNote: i18nT(cur.source ? 'wb.ask.noPublish' : 'wb.ask.noOps'),
        })
      }, AGENT_BUSY_TIMEOUT)
    },
    setAgentNote: (note) => set({ agentNote: note }),

    saveNow: () => {
      const s = get()
      if (saveTimer) {
        clearTimeout(saveTimer)
        saveTimer = undefined
      }
      // P2-1：artifact 版的唯一真源是版本库里的 whiteboard.json。再往 localStorage 写
      // 一份只会在"换工作区/重开"时读到过期副本，也会在冲突时掩盖服务端版本。
      if (s.source) return
      if (!s.scope && !s.open) return
      writeStorage(whiteboardStorageKey(s.scope), serializeScene(s.scene, s.viewport))
      set({ lastSavedAt: Date.now() })
    },
  }
})

/** 画布尺寸变化时调用（Canvas 的 ResizeObserver）：顺带补上首次自动适配。 */
export function syncWhiteboardSize(size: { w: number; h: number }): void {
  const st = useWhiteboardStore.getState()
  if (st.size.w === size.w && st.size.h === size.h) {
    // P2-5：尺寸没变但还没适配过（例如先量到 0×0 再量到真尺寸，或 fit 被推迟）——
    // 不能因为"尺寸相等"就永远不 fit，否则首屏停在默认视口。
    if (st.needFit && size.w > 40 && size.h > 40) st.fitToView()
    return
  }
  st.setSize(size)
  if (st.needFit && size.w > 40 && size.h > 40) useWhiteboardStore.getState().fitToView()
}

/** 世界坐标下的「板头」矩形（画布渲染标题块时用）。 */
export function whiteboardHeadBounds(scene: WhiteboardScene) {
  return boardHeadBounds(scene)
}

// openArtifactTab 识别到 type=whiteboard 时通过这条桥请求打开；注册放在 store 模块
// 顶层（RightPanel import 本文件即生效），避免 useAppStore ↔ 白板 store 的循环依赖。
setWhiteboardOpenHandler((req) => {
  void useWhiteboardStore.getState().openArtifact(req)
})

// Agent 发布新版本（write_file + artifact_publish）后，只有同一个 artifact 且版本推进才重载。
//
// P1-1：**自己保存也会发 artifact_published**，而且通常比 save 回执先到。saving 期间
// 一律不重载 —— 否则每存一次都先 reload 一次（清空 past/future，撤销历史当场消失），
// 再被回执把版本号对齐。保存的结果由回执负责。
setWhiteboardPublishedHandler((artifactId, version) => {
  const st = useWhiteboardStore.getState()
  if (!st.source || st.source.artifactId !== artifactId) return
  if (st.saving) return
  if (version <= (st.version ?? 0)) return
  // Agent 发布完成 = Ask 的闭环完成：重载场景后清 busy，输入条上的「正在修改」才会消失。
  void st.reloadArtifact().then(() => {
    const cur = useWhiteboardStore.getState()
    cur.setAgentBusy(false)
    cur.setAgentNote('')
  })
})
