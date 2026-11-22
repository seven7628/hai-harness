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
  fitViewport,
  makeComment,
  makeElement,
  parseSavedScene,
  parseSceneValue,
  removeElements,
  sceneBounds,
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
  saving: boolean
  error: string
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
  reloadArtifact: () => Promise<void>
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
      ...extra,
    })
    scheduleSave(true)
  }

  const scheduleSave = (artifact = false): void => {
    if (saveTimer) clearTimeout(saveTimer)
    saveTimer = setTimeout(() => get().saveNow(), SAVE_DEBOUNCE)
    // 只有**场景变化**才发布；视口平移/缩放只写 localStorage，否则拖一次画布发几十版。
    if (artifact && get().source) {
      if (artifactTimer) clearTimeout(artifactTimer)
      artifactTimer = setTimeout(() => { void get().saveArtifactNow() }, ARTIFACT_SAVE_DEBOUNCE)
    }
  }

  return {
    open: false,
    source: undefined,
    loading: false,
    saving: false,
    error: '',
    version: undefined,
    versionId: undefined,
    scope: '',
    scene: seedWhiteboard(),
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
      const saved = parseSavedScene(readStorage(whiteboardStorageKey(scope)))
      const scene = saved?.scene ?? seedWhiteboard()
      set({
        open: true,
        source: undefined,
        loading: false,
        saving: false,
        error: '',
        version: undefined,
        versionId: undefined,
        scope,
        scene,
        viewport: saved?.viewport ? { ...saved.viewport } : { ...DEFAULT_VIEWPORT },
        // 有存档就回到上次的位置；没有（seed）则等画布量到尺寸后自动适配一次。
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
      // 白板页面先打开（骨架），再异步拉场景；失败也留在页面上显示错误，不闪回标签。
      useAppStore.getState().setRightMaximized(true)
      set({
        open: true,
        scope: req.workspace,
        source: { ...req },
        loading: true,
        saving: false,
        error: '',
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
        if (!r.ok || !r.scene) {
          set({ loading: false, error: i18nT('wb.loadFail').replace('{err}', r.error ?? '') })
          return
        }
        const scene = parseSceneValue(r.scene)
        if (!scene) {
          set({ loading: false, error: i18nT('wb.badScene') })
          return
        }
        set({
          scene,
          viewport: scene.viewport ? { ...scene.viewport } : { ...DEFAULT_VIEWPORT },
          needFit: !scene.viewport,
          loading: false,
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
        set({ loading: false, error: e instanceof Error ? e.message : String(e) })
      }
    },

    reloadArtifact: async () => {
      const s = get()
      const src = s.source
      if (!src) return
      // 冲突/Agent 发布后要读**最新版**，不能再用旧 s.version 把旧内容读回来。
      const r = await getTransport().artifactWhiteboardGet({
        workspace: src.workspace, id: src.artifactId,
      })
      if (!r.ok || !r.scene) {
        set({ error: i18nT('wb.loadFail').replace('{err}', r.error ?? '') })
        return
      }
      const scene = parseSceneValue(r.scene)
      if (!scene) {
        set({ error: i18nT('wb.badScene') })
        return
      }
      set({
        scene,
        selection: pruneSelection(scene, s.selection),
        past: [],
        future: [],
        version: r.version ?? s.version,
        versionId: r.versionId,
        error: '',
        needFit: false,
      })
    },

    saveArtifactNow: async () => {
      const s = get()
      const src = s.source
      if (!src) return
      if (s.saving) { artifactQueued = true; return }
      set({ saving: true, error: '' })
      try {
        const r = await getTransport().artifactWhiteboardSave({
          workspace: src.workspace,
          id: src.artifactId,
          ...(s.version ? { baseVersion: s.version } : {}),
          // viewport 跟着场景走：下次打开回到用户离开的位置。
          scene: { ...s.scene, viewport: s.viewport } as unknown as Record<string, unknown>,
        })
        if (!r.ok) {
          set({ saving: false, error: i18nT('wb.saveFail').replace('{err}', r.error ?? '') })
          // 版本被别人推进了：不覆盖，重载最新版（Agent 可能刚发布过）。
          if (r.code === 'VERSION_CONFLICT') await get().reloadArtifact()
          if (artifactQueued) { artifactQueued = false; void get().saveArtifactNow() }
          return
        }
        set({
          saving: false,
          error: '',
          lastSavedAt: Date.now(),
          ...(r.version ? { version: r.version } : {}),
          ...(r.versionId ? { versionId: r.versionId } : {}),
        })
        if (artifactQueued) { artifactQueued = false; void get().saveArtifactNow() }
      } catch (e) {
        set({ saving: false, error: e instanceof Error ? e.message : String(e) })
        if (artifactQueued) { artifactQueued = false; void get().saveArtifactNow() }
      }
    },

    closeWhiteboard: () => {
      get().saveNow()
      void get().saveArtifactNow()
      set({ open: false, editing: null, askOpen: false, agentBusy: false })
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
      set({ past: [...get().past, base].slice(-HISTORY_MAX), future: [] })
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
      if (merge) set({ scene })
      else set({ scene, past: [...s.past, s.scene].slice(-HISTORY_MAX), future: [] })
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
      })
      scheduleSave(true)
      return el.id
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
      })
      scheduleSave(true)
    },

    setAskOpen: (open) => set({ askOpen: open, agentNote: open ? get().agentNote : '' }),
    setAgentBusy: (busy) => set({ agentBusy: busy }),
    setAgentNote: (note) => set({ agentNote: note }),

    saveNow: () => {
      const s = get()
      if (saveTimer) {
        clearTimeout(saveTimer)
        saveTimer = undefined
      }
      if (!s.scope && !s.open) return
      writeStorage(whiteboardStorageKey(s.scope), serializeScene(s.scene, s.viewport))
      set({ lastSavedAt: Date.now() })
    },
  }
})

/** 画布尺寸变化时调用（Canvas 的 ResizeObserver）：顺带补上首次自动适配。 */
export function syncWhiteboardSize(size: { w: number; h: number }): void {
  const st = useWhiteboardStore.getState()
  if (st.size.w === size.w && st.size.h === size.h) return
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

// Agent 发布新版本（write_file + artifact_publish）后，只有同一个 artifact 且版本推进才重载；
// 自己保存触发的 published 事件通常 version == 本地 version，不会打断选区。
setWhiteboardPublishedHandler((artifactId, version) => {
  const st = useWhiteboardStore.getState()
  if (!st.source || st.source.artifactId !== artifactId) return
  if (version <= (st.version ?? 0)) return
  // Agent 发布完成 = Ask 的闭环完成：重载场景后清 busy，输入条上的「正在修改」才会消失。
  void st.reloadArtifact().then(() => {
    const cur = useWhiteboardStore.getState()
    cur.setAgentBusy(false)
    cur.setAgentNote('')
  })
})
