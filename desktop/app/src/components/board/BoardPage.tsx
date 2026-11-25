// Board 页面壳：顶栏（标题 / Only you / 撤销重做 / 新增 / 适配 / 关闭）+ 画布 + 右下缩放。
//
// 整块替换右栏内容（与白板同一种「整页形态」，不是新标签）—— 规格 §8 的结论对 Board
// 同样成立：标签持久化不该因为一块画布多出一行。
import { useEffect, useRef, useState } from 'react'
import { useLang, useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import { isLiveActive } from '../../lib/liveView'
import { screenToWorld, ZOOM_STEPS } from '../../lib/whiteboard'
import {
  countNodesNeedingRefresh,
  effectiveArtifactViewport,
  isArtifactNode,
  isFollowLatest,
  latestVersionOf,
  resolvedArtifactVersion,
  type BoardFrame,
  type BoardNode,
} from '../../lib/board'
import type { BoardOp } from '../../lib/boardOps'
import { groupTitleText } from '../../lib/variantGroup'
import type { ArtifactVersionItem } from '../../transport/types'
import BoardCanvas from './BoardCanvas'
import BoardAsk from './BoardAsk'
import BoardDesignDock from './BoardDesignDock'
import BoardExport from './BoardExport'
import BoardHistory from './BoardHistory'
import BoardLive from './BoardLive'
import BoardPicker from './BoardPicker'
import BoardTemplates from './BoardTemplates'
import BoardCanvasSwitcher from './BoardCanvasSwitcher'
import DeviceMenu from './DeviceMenu'
import { useMenuKeys } from './useMenuKeys'
import { useOverlayOpen } from '../../lib/boardOverlay'
import { ChevronDownIcon, CloseIcon, CopyIcon, FitIcon, GridIcon, LockIcon, PlusIcon, RedoIcon, SparkleIcon, UndoIcon } from '../whiteboard/icons'
import '../toolbar.css'
import '../whiteboard/whiteboard.css'
import './board.css'

/**
 * 评论图标（P2-D）：气泡 + 一条文字线，与白板图标同一视口/描边重量。
 *
 * 放在本文件里而不是 icons.tsx：那两份图标文件是白板/画布共用的，P2-D 的并行边界是
 * "只加不改"，为一个按钮往共享文件里插一份图标不划算（图标只服务这个按钮）。
 */
function CommentIcon({ size = 16 }: { size?: number }) {
  return (
    <svg
      viewBox="0 0 16 16"
      width={size}
      height={size}
      fill="none"
      stroke="currentColor"
      strokeWidth={1.4}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      <path d="M2.6 7.2c0-2.2 2.2-3.9 5.4-3.9s5.4 1.7 5.4 3.9-2.2 3.9-5.4 3.9c-.5 0-1-.04-1.5-.12L3.9 12.6l.5-2.1c-1.1-.7-1.8-1.8-1.8-3.3z" />
      <path d="M5.6 7.1h4.8" />
    </svg>
  )
}

function ZoomControl() {
  const t = useT()
  const k = useBoardStore((s) => s.viewport.k)
  const [open, setOpen] = useState(false)
  const wrapRef = useRef<HTMLDivElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const btnRef = useRef<HTMLButtonElement>(null)
  // K4：菜单开着时画布不接管键盘（否则 ↑↓ 会微移节点、Esc 会先清选区）。
  useOverlayOpen(open)
  // K5：↑↓ 循环 / Home / End / Esc 关闭并还焦。
  const keys = useMenuKeys({ open, menuRef, onClose: () => setOpen(false), triggerRef: btnRef })

  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent): void => {
      if (wrapRef.current?.contains(e.target as Node)) return
      setOpen(false)
    }
    window.addEventListener('pointerdown', onDown, true)
    return () => window.removeEventListener('pointerdown', onDown, true)
  }, [open])

  const pct = Math.round(k * 100)
  const pick = (fn: () => void) => () => {
    fn()
    keys.closeAndRestore()
  }

  return (
    <div className="wb-zoom-wrap" ref={wrapRef}>
      <button
        ref={btnRef}
        type="button"
        className="wb-zoom board-zoom"
        title={t('bd.zoom')}
        aria-label={t('bd.zoom')}
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        // 键盘用户按 ↓ 直接打开并把焦点送进菜单（与原生 select 的习惯一致）。
        onKeyDown={(e) => {
          if (e.key === 'ArrowDown' && !open) {
            e.preventDefault()
            setOpen(true)
          }
        }}
      >
        {pct}%
        <ChevronDownIcon size={12} />
      </button>
      {open && (
        <div ref={menuRef} className="wb-zoom-menu" role="menu" data-board-occluder="1" aria-label={t('bd.zoom')} onKeyDown={keys.onKeyDown}>
          <button
            type="button"
            className="wb-zoom-item"
            role="menuitem"
            onClick={pick(() => useBoardStore.getState().fitToView())}
          >
            {t('bd.fit')}
          </button>
          <button
            type="button"
            className={`wb-zoom-item${pct === 100 ? ' on' : ''}`}
            role="menuitem"
            onClick={pick(() => useBoardStore.getState().zoomTo(1))}
          >
            100%
          </button>
          <div className="wb-menu-sep" />
          {ZOOM_STEPS.map((step) => (
            <button
              key={step}
              type="button"
              className={`wb-zoom-item${Math.abs(step - k) < 0.005 ? ' on' : ''}`}
              role="menuitem"
              onClick={pick(() => useBoardStore.getState().zoomTo(step))}
            >
              {Math.round(step * 100)}%
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

/**
 * 选区上下文动作条。
 *
 * 单产物节点：打开 / 设计 / 版本（切换或并排多版本）/ 删除 / Ask。
 * 多选或普通元素：删除 / Ask。
 * 多选（≥2）：对齐 / 分布；单选与多选都有层级（置顶 / 置底）。
 * 只渲染**真接线**的动作，不做点了没反应的按钮。
 */

type AlignKind = 'left' | 'center' | 'right' | 'top' | 'middle' | 'bottom'
type LayerTo = 'front' | 'back'

const ALIGNS: readonly AlignKind[] = ['left', 'center', 'right', 'top', 'middle', 'bottom']

const ALIGN_LABEL: Record<AlignKind, { zh: string; en: string }> = {
  left: { zh: '左对齐', en: 'Align left' },
  center: { zh: '水平居中', en: 'Align center' },
  right: { zh: '右对齐', en: 'Align right' },
  top: { zh: '顶部对齐', en: 'Align top' },
  middle: { zh: '垂直居中', en: 'Align middle' },
  bottom: { zh: '底部对齐', en: 'Align bottom' },
}

const DISTRIBUTE_LABEL = {
  h: { zh: '水平分布', en: 'Distribute horizontally' },
  v: { zh: '垂直分布', en: 'Distribute vertically' },
} as const

const LAYER_LABEL: Record<LayerTo, { zh: string; en: string }> = {
  front: { zh: '置于顶层', en: 'Bring to front' },
  back: { zh: '置于底层', en: 'Send to back' },
}

const GROUP_LABEL = {
  align: { zh: '对齐与分布', en: 'Align and distribute' },
  layer: { zh: '层级', en: 'Layer order' },
} as const

/**
 * 对齐/分布/层级的图标：三条不同长度的线（或两个方块）比文字更省位置，
 * 语义都写进 aria-label/title（纯图形按钮没有可读文字）。
 */
function AlignIcon({ kind }: { kind: AlignKind }) {
  const horizontal = kind === 'left' || kind === 'center' || kind === 'right'
  const bars = horizontal ? [4, 8, 12] : [4, 8, 12]
  const lengths = horizontal ? [8, 5, 10] : [8, 5, 10]
  const base = kind === 'left' ? 3 : kind === 'center' || kind === 'middle' ? 8 : 13
  return (
    <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      {horizontal ? (
        <>
          <path d={`M${base} 2.5V13.5`} stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" opacity="0.45" />
          {bars.map((y, i) => (
            <rect
              key={y}
              x={kind === 'left' ? base + 1 : kind === 'center' ? base - lengths[i] / 2 : base - 1 - lengths[i]}
              y={y - 1.5}
              width={lengths[i]}
              height="3"
              rx="1"
              fill="currentColor"
            />
          ))}
        </>
      ) : (
        <>
          <path d={`M2.5 ${base}H13.5`} stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" opacity="0.45" />
          {bars.map((x, i) => (
            <rect
              key={x}
              x={x - 1.5}
              y={kind === 'top' ? base + 1 : kind === 'middle' ? base - lengths[i] / 2 : base - 1 - lengths[i]}
              width="3"
              height={lengths[i]}
              rx="1"
              fill="currentColor"
            />
          ))}
        </>
      )}
    </svg>
  )
}

function DistributeIcon({ axis }: { axis: 'h' | 'v' }) {
  return (
    <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      {axis === 'h' ? (
        <>
          <rect x="2.5" y="3" width="2.6" height="10" rx="1" fill="currentColor" opacity="0.5" />
          <rect x="6.7" y="5" width="2.6" height="6" rx="1" fill="currentColor" />
          <rect x="10.9" y="3" width="2.6" height="10" rx="1" fill="currentColor" opacity="0.5" />
        </>
      ) : (
        <>
          <rect x="3" y="2.5" width="10" height="2.6" rx="1" fill="currentColor" opacity="0.5" />
          <rect x="5" y="6.7" width="6" height="2.6" rx="1" fill="currentColor" />
          <rect x="3" y="10.9" width="10" height="2.6" rx="1" fill="currentColor" opacity="0.5" />
        </>
      )}
    </svg>
  )
}

function LayerIcon({ to }: { to: LayerTo }) {
  return (
    <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      {to === 'front' ? (
        <>
          <rect x="2.5" y="2.5" width="7" height="7" rx="1.5" fill="none" stroke="currentColor" strokeWidth="1.2" opacity="0.5" />
          <rect x="6.5" y="6.5" width="7" height="7" rx="1.5" fill="currentColor" />
        </>
      ) : (
        <>
          <rect x="6.5" y="6.5" width="7" height="7" rx="1.5" fill="none" stroke="currentColor" strokeWidth="1.2" opacity="0.5" />
          <rect x="2.5" y="2.5" width="7" height="7" rx="1.5" fill="currentColor" />
        </>
      )}
    </svg>
  )
}

/** 刷新（↻）：顶部「刷新全部过期」与节点上的刷新共用同一个语义（只重取，不改文档）。 */
function RefreshIcon({ size = 14 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <path d="M13 8a5 5 0 1 1-1.6-3.7" fill="none" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" />
      <path d="M13.4 2.4v3.1h-3.1" fill="none" stroke="currentColor" strokeWidth="1.3" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  )
}

function SelectionBar() {
  const t = useT()
  const lang = useLang()
  const board = useBoardStore((s) => s.board)
  const selection = useBoardStore((s) => s.selection)
  const ready = useBoardStore((s) => s.ready)
  const askOpen = useBoardStore((s) => s.askOpen)
  const items = useAppStore((s) => s.artifacts.items)
  const [verOpen, setVerOpen] = useState(false)
  const [versions, setVersions] = useState<ArtifactVersionItem[] | null>(null)
  const [verErr, setVerErr] = useState('')
  const verRef = useRef<HTMLDivElement>(null)
  const verMenuRef = useRef<HTMLDivElement>(null)
  const verBtnRef = useRef<HTMLButtonElement>(null)
  // K4：版本菜单开着时画布不接管键盘。K5：↑↓/Home/End/Esc 一套菜单语义。
  useOverlayOpen(verOpen)
  const verKeys = useMenuKeys({ open: verOpen, menuRef: verMenuRef, onClose: () => setVerOpen(false), triggerRef: verBtnRef })

  const selected = selection.length === 1 ? board.nodes.find((n) => n.id === selection[0]) : undefined
  const single = selected && isArtifactNode(selected) ? selected : undefined
  const meta = single ? items.find((a) => a.id === single.artifact.artifactId) : undefined
  const canDesign = meta?.type === 'html' || meta?.type === 'svg'
  // —— A1：LiveView 回路（§6.1）——
  // 「回到 LiveView」：这个节点就是当前会话的目标、且会话没关 —— 点一下直接回去，
  // 不必再双击（双击会走 enterLive 的新一轮，等于把视图重新打开一遍）。
  const liveSession = useBoardStore((s) => s.live)
  const liveOfNode = liveSession && single && liveSession.target.nodeId === single.id ? liveSession : undefined
  const canReturnLive = !!liveOfNode && isLiveActive(liveOfNode.state)
  // —— P1-D1：画布内设计（只在**这个节点就是当前 live 目标**时出现）——
  // 只订阅三个字符串：`canvasLive.rect` 是 30Hz 的，别把它带进工具条的重渲染。
  const canvasLiveNode = useBoardStore((s) => s.canvasLive.nodeId)
  const canvasLiveState = useBoardStore((s) => s.canvasLive.state)
  const canvasDesignNode = useAppStore((s) => s.canvasDesign.nodeId)
  const canvasDesignState = useAppStore((s) => s.canvasDesign.state)
  const canvasLiveHere = !!single && canvasLiveNode === single.id && canvasLiveState === 'live'
  const canvasDesignHere = !!single && canvasDesignNode === single.id
  const canvasDesignOn = canvasDesignHere && (canvasDesignState === 'enabled' || canvasDesignState === 'enabling' || canvasDesignState === 'reloading')
  // 版本被回收的节点不能切版本（那一版已经不在版本库里，切过去只会再撞一次 pruned）。
  // 订阅而不是 getState()：健康表会在「发布 / 刷新」后异步更新，读一次快照会让按钮
  // 停在旧状态（用户点了没反应）。
  const nodeHealth = useBoardStore((s) => (single ? s.artifactNodeHealth[single.id] : undefined))
  const nodePruned = nodeHealth?.version === 'pruned'
  const latestVersion = versions?.[0]?.version ?? meta?.latest

  // 换节点 = 旧版本清单作废（不同 artifact 的版本号没有可比性）。
  useEffect(() => {
    setVerOpen(false)
    setVersions(null)
    setVerErr('')
  }, [single?.id])

  useEffect(() => {
    if (!verOpen) return
    const onDown = (e: PointerEvent): void => {
      if (verRef.current?.contains(e.target as Node)) return
      setVerOpen(false)
    }
    const onKey = (e: KeyboardEvent): void => {
      if (e.key !== 'Escape') return
      e.stopPropagation()
      setVerOpen(false)
      // 捕获阶段的 Esc 先于菜单容器的 onKeyDown：还焦在这里做（否则焦点掉到 body）。
      verBtnRef.current?.focus()
    }
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey, true)
    return () => {
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey, true)
    }
  }, [verOpen])

  if (!selection.length) return null
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const picked = selection.map((id) => byId.get(id)).filter((n) => !!n)
  if (!picked.length) return null
  const artifacts = picked.filter((n) => n && isArtifactNode(n))
  const onlyArtifacts = artifacts.length === picked.length
  const kind = onlyArtifacts ? 'artifact' : 'element'
  // 设备菜单的目标：选区里的**全部**产物节点（多选 = 一起换设备，一条历史）。
  const artifactIds = artifacts.map((n) => n!.id)
  // 版本文案的唯一实现（与 ArtifactNodeView 同一套）：follow latest 时显示解析后的
  // effective 版本，拿不到 latest 就说明"等待"，绝不显示成 v0。
  const versionLabel = (ref: { version: number }, artifactId: string): string => {
    if (!isFollowLatest(ref)) return `v${ref.version}`
    const eff = resolvedArtifactVersion(ref, latestVersionOf(items, artifactId))
    return eff > 0 ? `${t('bd.ver.follow')} · v${eff}` : t('bd.ver.follow')
  }
  const label = onlyArtifacts
    ? `${t('bd.sel.artifact')} · ${artifacts.map((n) => (isArtifactNode(n!) ? versionLabel(n.artifact, n.artifact.artifactId) : '')).join(' / ')}`
    : t('bd.sel.element').replace('{n}', String(picked.length))

  // —— 变体组（P0-F2，计划 §3.2）——
  // 一个节点最多属于一个组（schema 2 硬约束），所以"选区涉及几个组"就是几个 groupId；
  // 不需要在读的时候再校验成员关系 —— 那是 lib/variantGroup 的 variantGroupIssues。
  const selGroupIds = new Set<string>()
  for (const n of artifacts) if (isArtifactNode(n) && n.variant) selGroupIds.add(n.variant.groupId)
  const selGroups = [...selGroupIds]
    .map((id) => (board.groups ?? []).find((g) => g.id === id))
    .filter((g): g is NonNullable<typeof g> => !!g)
  const ungrouped = artifacts.filter((n) => isArtifactNode(n) && !n.variant)
  /** 全是未分组 artifact 且 ≥2：可以建组。 */
  const canCreateGroup = onlyArtifacts && picked.length >= 2 && ungrouped.length === picked.length
  /** 选区全部落在同一个组里：显示组名 + 成员数 + 整理/解散。 */
  const sameGroup = onlyArtifacts && selGroups.length === 1 && ungrouped.length === 0 && picked.length > 0
  const selGroup = sameGroup ? selGroups[0] : undefined
  /** 恰有一个本组成员 + 至少一个未分组 artifact：可以「加入组」。 */
  const addTarget = !onlyArtifacts || selGroups.length !== 1 || ungrouped.length === 0
    ? undefined
    : picked.length - ungrouped.length === 1
      ? selGroups[0]
      : undefined
  /** 单选一个组员：可以「从组移除」。 */
  const singleMemberGroup = single && isArtifactNode(single) && single.variant
    ? (board.groups ?? []).find((g) => g.id === single.variant!.groupId)
    : undefined
  const variantErr = (code?: string): string => t(`cv.variant.err.${code || 'unknown'}`)
  const runVariant = (res: { ok: boolean; error?: string }): void => {
    if (res.ok) return
    useAppStore.getState().showToast(variantErr(res.error), 'error')
  }

  // 矩阵展开的失败码 = 模型的六个 + store 的四个前置条件；其余一律说"没生效"，
  // 不把内部码漏到界面上（与 runCompare 同一条纪律）。
  const MATRIX_ERR = [
    'group-missing', 'already-matrix', 'axis-unsupported', 'no-style',
    'duplicate-cell', 'invalid-width', 'member-missing', 'invalid-layout',
    'not-ready', 'inconsistent',
  ]
  const runMatrix = (res: { ok: boolean; error?: string; added?: number }): void => {
    if (res.ok) {
      useAppStore.getState().showToast(t('cv.matrix.expanded').replace('{n}', String(res.added ?? 0)), 'ok')
      return
    }
    const code = res.error && MATRIX_ERR.includes(res.error) ? res.error : 'unknown'
    useAppStore.getState().showToast(t(`cv.matrix.err.${code}`), 'error')
  }

  // 对比模式的失败码只有四个（lib/variantCompare.ts 的 CompareIssueCode + not-ready）；
  // 其余一律说"进不了对比"，不要把内部码漏到界面上。
  const runCompare = (res: { ok: boolean; error?: string }): void => {
    if (res.ok) return
    const code = res.error && ['group-missing', 'too-few', 'member-missing', 'not-ready'].includes(res.error)
      ? res.error
      : 'unknown'
    useAppStore.getState().showToast(t(`cv.compare.err.${code}`), 'error')
  }

  const toggleVersions = async (): Promise<void> => {
    const next = !verOpen
    setVerOpen(next)
    if (!next || !single || versions) return
    setVerErr('')
    const r = await useAppStore.getState().getArtifact(single.artifact.artifactId)
    if (!r.ok || !r.versions) {
      setVerErr(r.error || t('bd.ver.fail'))
      return
    }
    setVersions([...r.versions].sort((a, b) => b.version - a.version))
  }

  const switchVersion = (version: number): void => {
    if (!single) return
    useBoardStore.getState().applyOps([
      { op: 'update_node', nodeId: single.id, patch: { artifact: { version } } },
    ])
    setVerOpen(false)
  }

  // 并排添加：新节点放在当前节点右侧 32px，中心坐标交给 addArtifactNode（它按视口比例居中）。
  // viewport 必须从源节点带过来：并排对照的意义是"同一宽度、不同版本"，默认桌面预设会让
  // 一个手机页面渲染成 1440 宽，两张卡根本不可比。
  const addVersion = (version: number): void => {
    if (!single) return
    const f = single.frame
    const st = useBoardStore.getState()
    st.addArtifactNode(
      {
        artifactId: single.artifact.artifactId,
        version,
        entry: single.artifact.entry,
        viewport: effectiveArtifactViewport(single.artifact.viewport, single.frame),
      },
      { x: f.x + f.w + 32 + f.w / 2, y: f.y + f.h / 2 },
    )
    // 并排节点可能落在视口外：添加后适配一次，保证"两个版本都在眼前"（多版本同屏的目的）。
    st.fitToView()
    setVerOpen(false)
  }

  // —— 对齐 / 分布 / 层级（P0-1）——
  // 全部走 applyOps：一次点击 = 一批 op = **一条**历史 + 一次落盘。几何编辑不再开第二条
  // 写入口，undo/冲突/Agent 应用 ops 才都走同一条路。
  const frameOf = (n: BoardNode): BoardFrame => (isArtifactNode(n) ? n.frame : { x: n.x, y: n.y, w: n.w, h: n.h })

  const moveTo = (targets: { id: string; x: number; y: number }[]): void => {
    const ops: BoardOp[] = targets.map((m) => ({
      op: 'move_node',
      nodeId: m.id,
      frame: { x: Math.round(m.x), y: Math.round(m.y) },
    }))
    if (ops.length) useBoardStore.getState().applyOps(ops)
  }

  const alignTo = (kind: AlignKind): void => {
    if (picked.length < 2) return
    const rects = picked.map((n) => ({ id: n!.id, r: frameOf(n!) }))
    const minX = Math.min(...rects.map((it) => it.r.x))
    const maxR = Math.max(...rects.map((it) => it.r.x + it.r.w))
    const minY = Math.min(...rects.map((it) => it.r.y))
    const maxB = Math.max(...rects.map((it) => it.r.y + it.r.h))
    const cx = (minX + maxR) / 2
    const cy = (minY + maxB) / 2
    moveTo(rects.map(({ id, r }) => ({
      id,
      x: kind === 'left' ? minX : kind === 'center' ? cx - r.w / 2 : kind === 'right' ? maxR - r.w : r.x,
      y: kind === 'top' ? minY : kind === 'middle' ? cy - r.h / 2 : kind === 'bottom' ? maxB - r.h : r.y,
    })))
  }

  /** 分布：首尾不动，中间按等间距摆开（用外沿间距算，不是按中心）。 */
  const distribute = (axis: 'h' | 'v'): void => {
    if (picked.length < 3) return
    const items = picked.map((n) => ({ id: n!.id, r: frameOf(n!) }))
    const key = axis === 'h' ? 'x' : 'y'
    const size = axis === 'h' ? 'w' : 'h'
    items.sort((a, b) => a.r[key] - b.r[key])
    const first = items[0]
    const last = items[items.length - 1]
    const span = last.r[key] + last.r[size] - first.r[key]
    const used = items.reduce((sum, it) => sum + it.r[size], 0)
    const gap = (span - used) / (items.length - 1)
    let cursor = first.r[key]
    const targets = items.map((it) => {
      const at = cursor
      cursor += it.r[size] + gap
      return { id: it.id, x: axis === 'h' ? at : it.r.x, y: axis === 'v' ? at : it.r.y }
    })
    moveTo(targets)
  }

  /**
   * K5：role=toolbar 的 ←→ 焦点移动（只走焦点，不改变选区）。
   * stopPropagation 同时挡住画布的 window 监听 —— 否则在工具条上按 → 会微移选中的节点。
   */
  const onToolbarKeyDown = (e: React.KeyboardEvent<HTMLDivElement>): void => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
    const btns = Array.from(e.currentTarget.querySelectorAll<HTMLButtonElement>('button:not([disabled])'))
    if (!btns.length) return
    e.preventDefault()
    e.stopPropagation()
    const at = btns.indexOf(document.activeElement as HTMLButtonElement)
    const dir = e.key === 'ArrowRight' ? 1 : -1
    const next = at < 0 ? (dir > 0 ? 0 : btns.length - 1) : (at + dir + btns.length) % btns.length
    btns[next].focus()
  }

  const toLayer = (to: LayerTo): void => {
    const ids = picked.map((n) => n!.id)
    if (!ids.length) return
    // 往 front 挪要倒序：逐个「挪到末尾」时正序会把多选之间的相对顺序翻过来。
    const ordered = to === 'front' ? [...ids].reverse() : ids
    useBoardStore.getState().applyOps(
      ordered.map((nodeId) => ({ op: 'reorder_node' as const, nodeId, to })),
    )
  }

  return (
    <div
      className={`board-selbar hai-toolbar${askOpen ? ' is-ask-open' : ''}`}
      data-board-occluder="1"
      data-board-selection={kind}
      role="toolbar"
      aria-label={t('bd.sel')}
      onKeyDown={onToolbarKeyDown}
    >
      <span className="hai-toolbar-label" data-board-selection-label={kind}>{label}</span>
      {/* 设备与取景（P0-C2）：产物选区才有意义。多选 = 应用到**所有**选中的产物节点
          （store 一次调用 = 一条历史）；混选里的元素节点由 store 忽略。 */}
      {artifacts.length ? (
        <DeviceMenu
          ids={artifactIds}
          variant="bar"
          className="board-sel-device"
          disabled={!ready}
          disabledHint={t('bd.loading')}
        />
      ) : null}
      {single ? (
        <>
          <button
            type="button"
            className="hai-toolbar-btn"
            data-board-open-node="1"
            onClick={() => useBoardStore.getState().focusNode(single.id)}
          >
            {t('bd.sel.open')}
          </button>
          {canReturnLive ? (
            <button
              type="button"
              className="hai-toolbar-btn is-live"
              data-board-live-return="1"
              data-board-live-state={liveOfNode?.state}
              title={t('bd.live.resumeHint')}
              onClick={() => useBoardStore.getState().resumeLive()}
            >
              {t('bd.live.resume')}
            </button>
          ) : null}
          {canDesign ? (
            <button
              type="button"
              className="hai-toolbar-btn"
              data-board-design-node="1"
              onClick={() => useBoardStore.getState().focusNode(single.id, { design: true })}
            >
              {t('bd.sel.design')}
            </button>
          ) : null}
          {/* 画布内设计（P1-D1）：入口只在最前置条件满足时出现 —— 这个节点已经是 live，
              且 Inspector 仍可注入。不可用时**不隐藏原因**：按钮保留，title 说明要先 live。 */}
          {canDesign ? (
            <button
              type="button"
              className={`hai-toolbar-btn${canvasDesignOn ? ' on' : ''}`}
              data-board-design-canvas="1"
              data-canvas-design-state={canvasDesignHere ? canvasDesignState : undefined}
              aria-pressed={canvasDesignOn}
              disabled={!canvasLiveHere && !canvasDesignOn}
              title={canvasDesignOn
                ? t('bd.sel.designCanvas.exit')
                : canvasLiveHere
                  ? t('bd.sel.designCanvas.hint')
                  : t('bd.canvasDesign.code.notLive')}
              onClick={() => {
                if (canvasDesignOn) useAppStore.getState().exitCanvasDesign('toolbar')
                else void useBoardStore.getState().requestCanvasDesign(single.id)
              }}
            >
              {t('bd.sel.designCanvas')}
            </button>
          ) : null}
          <div className="board-ver-wrap" ref={verRef}>
            <button
              ref={verBtnRef}
              type="button"
              className={`hai-toolbar-btn${verOpen ? ' on' : ''}`}
              data-board-versions="1"
              aria-haspopup="menu"
              aria-expanded={verOpen}
              disabled={nodePruned}
              title={nodePruned ? t('bd.health.prunedHint') : undefined}
              onClick={() => void toggleVersions()}
              onKeyDown={(e) => {
                if (e.key === 'ArrowDown' && !verOpen) {
                  e.preventDefault()
                  void toggleVersions()
                }
              }}
            >
              {t('bd.sel.versions')}{' '}
              <span
                className="board-ver-cur"
                data-board-version-state={isFollowLatest(single.artifact) ? 'follow' : 'pinned'}
              >
                {versionLabel(single.artifact, single.artifact.artifactId)}
              </span>
            </button>
            {verOpen ? (
              <div
                ref={verMenuRef}
                className="board-ver-pop"
                data-board-occluder="1"
                role="menu"
                aria-label={t('bd.sel.versions')}
                onKeyDown={verKeys.onKeyDown}
              >
                <div className="board-ver-head">
                  <span>{t('bd.sel.versions')}</span>
                  {/* 菜单头就是当前状态的唯一说明：pin 到哪一版 / 是否跟随最新。 */}
                  <span className="board-ver-state" data-board-version-head-state={isFollowLatest(single.artifact) ? 'follow' : 'pinned'}>
                    {isFollowLatest(single.artifact)
                      ? t('bd.ver.following')
                      : t('bd.ver.pinnedNow').replace('{n}', String(single.artifact.version))}
                  </span>
                </div>
                {/* 「跟随最新」是**语义切换**（version=0），不是又一个版本行：它必须在
                    版本列表之外、且不能被「并排添加」复制成 0（那会得到两张永远同版的卡）。 */}
                <button
                  type="button"
                  className={`board-ver-follow${isFollowLatest(single.artifact) ? ' on' : ''}`}
                  role="menuitemradio"
                  aria-checked={isFollowLatest(single.artifact)}
                  data-board-follow-latest="1"
                  data-board-follow-active={isFollowLatest(single.artifact) ? '1' : undefined}
                  title={t('bd.ver.followHint')}
                  disabled={isFollowLatest(single.artifact)}
                  onClick={() => switchVersion(0)}
                >
                  <span className="board-ver-follow-label">
                    {isFollowLatest(single.artifact) ? t('bd.ver.following') : t('bd.ver.follow')}
                  </span>
                  <span className="board-ver-follow-hint">{t('bd.ver.followHint')}</span>
                </button>
                {verErr ? (
                  <div className="board-ver-note">{verErr}</div>
                ) : !versions ? (
                  <div className="board-ver-note">{t('bd.ver.loading')}</div>
                ) : (
                  versions.map((v) => (
                    <div className="board-ver-row" key={v.version} data-board-version-row={v.version}>
                      <button
                        type="button"
                        className="board-ver-main"
                        role="menuitem"
                        disabled={v.version === single.artifact.version}
                        title={t('bd.ver.switch')}
                        onClick={() => switchVersion(v.version)}
                      >
                        <span className="board-ver-num">v{v.version}</span>
                        {v.version === single.artifact.version ? <span className="board-ver-tag">{t('bd.ver.current')}</span> : null}
                        {v.version === latestVersion ? <span className="board-ver-tag latest">{t('bd.ver.latest')}</span> : null}
                      </button>
                      <button
                        type="button"
                        className="board-ver-add"
                        data-board-version-add={v.version}
                        title={t('bd.ver.add')}
                        aria-label={`${t('bd.ver.add')} v${v.version}`}
                        onClick={() => addVersion(v.version)}
                      >
                        ＋
                      </button>
                    </div>
                  ))
                )}
              </div>
            ) : null}
          </div>
        </>
      ) : null}
      {/* 变体组（P0-F2）：建组 / 组信息 / 整理 / 解散 / 加入组 / 从组移除。
          全部只调 store action（一次点击 = 一条 undo + 一次保存），组件里不写文档。 */}
      {canCreateGroup ? (
        <div className="hai-toolbar-group" role="group" aria-label={t('cv.variant.group')}>
          <button
            type="button"
            className="hai-toolbar-btn"
            data-board-group-create="1"
            title={t('cv.variant.createHint')}
            onClick={() => runVariant(useBoardStore.getState().groupSelection('style'))}
          >
            {t('cv.variant.create')}
          </button>
          <button
            type="button"
            className="hai-toolbar-btn"
            data-board-group-create="breakpoint"
            title={t('cv.variant.createBreakpointHint')}
            onClick={() => runVariant(useBoardStore.getState().groupSelection('breakpoint'))}
          >
            {t('cv.variant.createBreakpoint')}
          </button>
        </div>
      ) : null}
      {selGroup ? (
        <div className="hai-toolbar-group" role="group" aria-label={t('cv.variant.group')}>
          <span className="hai-toolbar-label" data-board-group-label={selGroup.id}>
            {groupTitleText(selGroup, t(`cv.variant.title.${selGroup.axis}`))}
            {' · '}
            {t('cv.variant.members').replace('{n}', String(selGroup.members.length))}
          </span>
          <button
            type="button"
            className="hai-toolbar-btn"
            data-board-compare-enter={selGroup.id}
            title={t('cv.compare.enterHint')}
            onClick={() => {
              // 画布尺寸由 store 提供（BoardCanvas 每帧量）；还没量好时 enterCompare 返回
              // not-ready，这里如实 toast，不拿 0 尺寸去设一个 NaN 视口。
              const st = useBoardStore.getState()
              runCompare(st.enterCompare(selGroup.id, st.size))
            }}
          >
            {t('cv.compare.enter')}
          </button>
          {/* 矩阵（P2-B）：只有**风格组**能展开 —— 断点组的列已经有了、行没有。
              展开后组仍是选中状态，视口自动 fit 到整面矩阵（store 里做，见 expandGroupToMatrix）。 */}
          {selGroup.axis === 'style' ? (
            <button
              type="button"
              className="hai-toolbar-btn"
              data-board-group-expand-matrix={selGroup.id}
              title={t('cv.matrix.expandHint')}
              onClick={() => runMatrix(useBoardStore.getState().expandGroupToMatrix(selGroup.id))}
            >
              {t('cv.matrix.expand')}
            </button>
          ) : null}
          {/* 横排/纵排只对一维组有意义：matrix 组只有 mode:'matrix'（改了会被模型拒），
              所以这里**不显示**这两个按钮，而不是显示一个点下去没反应的开关。 */}
          {selGroup.axis !== 'matrix' ? (
            <button
              type="button"
              className="hai-toolbar-btn"
              data-board-group-mode={selGroup.layout.mode === 'column' ? 'row' : 'column'}
              title={t('cv.variant.arrangeHint')}
              onClick={() => {
                const st = useBoardStore.getState()
                const next = selGroup.layout.mode === 'column' ? 'row' : 'column'
                st.setGroupLayout(selGroup.id, { ...selGroup.layout, mode: next })
                st.arrangeGroup(selGroup.id)
              }}
            >
              {selGroup.layout.mode === 'column' ? t('cv.variant.row') : t('cv.variant.column')}
            </button>
          ) : null}
          <button
            type="button"
            className="hai-toolbar-btn"
            data-board-group-arrange="1"
            title={t('cv.variant.arrangeHint')}
            onClick={() => useBoardStore.getState().arrangeGroup(selGroup.id)}
          >
            {t('cv.variant.arrange')}
          </button>
          <button
            type="button"
            className="hai-toolbar-btn"
            data-board-group-dissolve="1"
            title={t('cv.variant.dissolveHint')}
            onClick={() => useBoardStore.getState().dissolveGroup(selGroup.id)}
          >
            {t('cv.variant.dissolve')}
          </button>
        </div>
      ) : null}
      {addTarget ? (
        <button
          type="button"
          className="hai-toolbar-btn"
          data-board-group-add={addTarget.id}
          onClick={() => runVariant(useBoardStore.getState().addSelectionToGroup(addTarget.id))}
        >
          {t('cv.variant.add')}
        </button>
      ) : null}
      {singleMemberGroup ? (
        <button
          type="button"
          className="hai-toolbar-btn"
          data-board-group-remove="1"
          title={t('cv.variant.removeHint')}
          onClick={() => {
            // singleMemberGroup 的存在就说明 single 是带 variant 的 artifact（见上面的计算）。
            if (single) useBoardStore.getState().removeFromGroup(single.id)
          }}
        >
          {t('cv.variant.remove')}
        </button>
      ) : null}
      {picked.length >= 2 ? (
        <div className="hai-toolbar-group" role="group" aria-label={GROUP_LABEL.align[lang]}>
          {ALIGNS.map((kind) => (
            <button
              key={kind}
              type="button"
              className="hai-toolbar-btn hai-toolbar-icon"
              data-board-align={kind}
              aria-label={ALIGN_LABEL[kind][lang]}
              title={ALIGN_LABEL[kind][lang]}
              onClick={() => alignTo(kind)}
            >
              <AlignIcon kind={kind} />
            </button>
          ))}
          {(['h', 'v'] as const).map((axis) => (
            <button
              key={axis}
              type="button"
              className="hai-toolbar-btn hai-toolbar-icon"
              data-board-distribute={axis}
              aria-label={DISTRIBUTE_LABEL[axis][lang]}
              title={DISTRIBUTE_LABEL[axis][lang]}
              // 两个节点之间没有「中间那个」：按钮置灰比点了没反应诚实。
              disabled={picked.length < 3}
              onClick={() => distribute(axis)}
            >
              <DistributeIcon axis={axis} />
            </button>
          ))}
        </div>
      ) : null}
      <div className="hai-toolbar-group" role="group" aria-label={GROUP_LABEL.layer[lang]}>
        {(['front', 'back'] as const).map((to) => (
          <button
            key={to}
            type="button"
            className="hai-toolbar-btn hai-toolbar-icon"
            data-board-layer={to}
            aria-label={LAYER_LABEL[to][lang]}
            title={LAYER_LABEL[to][lang]}
            onClick={() => toLayer(to)}
          >
            <LayerIcon to={to} />
          </button>
        ))}
      </div>
      <button
        type="button"
        className="hai-toolbar-btn"
        data-board-delete="1"
        onClick={() => useBoardStore.getState().removeNodes(picked.map((n) => n!.id))}
      >
        {t('bd.sel.delete')}
      </button>
      <button
        type="button"
        className="hai-toolbar-btn"
        data-board-selection-ask="1"
        onClick={() => useBoardStore.getState().setAskOpen(true)}
      >
        <SparkleIcon size={12} />
        {t('bd.ask')}
      </button>
    </div>
  )
}

/**
 * 顶栏就地编辑（P1-10）：标题与副标题共用一套行为。
 *
 * 点击进入编辑；Enter / 失焦提交；Esc 取消（Esc 必须 stopPropagation：画布自己也听
 * Esc，不然会顺手清掉选区）。空值是合法的 —— 文档里存 ''，按钮显示回退文案
 * （标题回退到产物标题/默认文案），绝不把文档写成缺字段的非法形状。
 */
function InlineField({
  value,
  display,
  placeholder,
  ariaLabel,
  dataName,
  className,
  onCommit,
}: {
  value: string
  /** 非编辑态的展示文案（标题为空时要回退到产物标题/默认文案，编辑态仍编辑原值）。 */
  display?: string
  placeholder: string
  ariaLabel: string
  dataName: 'title' | 'subtitle'
  className?: string
  onCommit: (next: string) => void
}) {
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState(value)

  const commit = (next: string): void => {
    setEditing(false)
    onCommit(next)
  }

  if (editing) {
    return (
      <input
        className={`board-title-input ${className ?? ''}`}
        data-board-title-input={dataName}
        value={draft}
        placeholder={placeholder}
        aria-label={ariaLabel}
        autoFocus
        onChange={(e) => setDraft(e.target.value)}
        onBlur={() => commit(draft)}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            e.preventDefault()
            commit(draft)
          } else if (e.key === 'Escape') {
            e.preventDefault()
            e.stopPropagation()
            setDraft(value)
            setEditing(false)
          }
        }}
      />
    )
  }
  const text = display ?? value
  return (
    <button
      type="button"
      className={`board-title ${className ?? ''}${text ? '' : ' is-empty'}`}
      data-board-title={dataName === 'title' ? '1' : undefined}
      title={ariaLabel}
      aria-label={ariaLabel}
      onClick={() => {
        setDraft(value)
        setEditing(true)
      }}
    >
      {text || placeholder}
    </button>
  )
}

export default function BoardPage() {
  const t = useT()
  const board = useBoardStore((s) => s.board)
  const source = useBoardStore((s) => s.source)
  const canUndo = useBoardStore((s) => s.past.length > 0)
  const canRedo = useBoardStore((s) => s.future.length > 0)
  const loading = useBoardStore((s) => s.loading)
  const error = useBoardStore((s) => s.error)
  const conflict = useBoardStore((s) => s.conflict)
  const note = useBoardStore((s) => s.note)
  const ready = useBoardStore((s) => s.ready)
  const askOpen = useBoardStore((s) => s.askOpen)
  // 评论（P2-D）：工具条按钮 = 模式开关 + 未解决条数角标。只订阅这两个数 —— 订阅整份
  // board 会让顶栏跟着每一次拖动重渲。
  const commentMode = useBoardStore((s) => s.commentMode)
  const commentsOpen = useBoardStore((s) => (s.board.comments ?? []).reduce(
    (n, c) => (c.resolvedAt === undefined ? n + 1 : n), 0,
  ))
  // 顶部「刷新全部过期」：只数**当前板上**需要处理的节点（版本回收/入口失效/快照过期）。
  // 计数从健康表读，不在这里发请求 —— 刷新是用户动作，不是渲染副作用。
  const staleCount = useBoardStore((s) => countNodesNeedingRefresh(s.board.nodes, s.artifactNodeHealth))
  const healthAllBusy = useBoardStore((s) => s.healthAllBusy)
  const [pickerOpen, setPickerOpen] = useState(false)
  // 复制是"建产物 + 打开新板"两段异步：按钮自己防重入（store 不持有这个 UI 状态）。
  const [dupBusy, setDupBusy] = useState(false)

  // 标题只是**文档标题**：改名属于编辑，留给 Phase 3（这里不做假的可点输入框）。
  const title = board.title.trim() || source?.title?.trim() || t('bd.title')

  const close = (): void => {
    useBoardStore.getState().closeBoard()
    useAppStore.getState().setRightMaximized(false)
  }

  const duplicate = async (): Promise<void> => {
    if (dupBusy) return
    setDupBusy(true)
    try {
      // 成败都由 store 发 toast（成功"已创建副本"、失败带原因），这里不重复提示。
      await useBoardStore.getState().duplicateBoard()
    } finally {
      setDupBusy(false)
    }
  }

  const addCard = (): void => {
    const st = useBoardStore.getState()
    const at = st.size.w > 40
      ? screenToWorld(st.viewport, { x: st.size.w / 2, y: st.size.h / 2 })
      : { x: 320, y: 260 }
    st.addCard(at)
  }

  return (
    <div className="wb-page board-page" data-board="1">
      <header className="wb-topbar">
        <div className="wb-topbar-left">
          {/* 多画布 MVP：当前画布 + 切换器。放在文档标题**之前** —— 它回答的是
              "我在哪块画布上"，标题回答的是"这块画布叫什么"。 */}
          <BoardCanvasSwitcher />
          <span className="wb-vsep" aria-hidden="true" />
          <span className="wb-doc-glyph" aria-hidden="true"><GridIcon size={15} /></span>
          <InlineField
            value={board.title}
            display={title}
            placeholder={t('bd.title.placeholder')}
            ariaLabel={t('bd.title.edit')}
            dataName="title"
            className="board-title-main"
            onCommit={(v) => useBoardStore.getState().setBoardTitle(v)}
          />
          {/* 类型标识：白板与画布共用同一套顶栏，用户凭这一枚胶囊分清自己在哪一页
              （白板不支持产物节点，误当成画布就找不到「从产物添加」）。 */}
          <span className="wb-doc-kind" data-doc-kind="board">{t('bd.canvas.suffix')}</span>
          <InlineField
            value={board.subtitle ?? ''}
            placeholder={t('bd.subtitle.placeholder')}
            ariaLabel={t('bd.subtitle.edit')}
            dataName="subtitle"
            className="board-subtitle-main"
            onCommit={(v) => useBoardStore.getState().setBoardSubtitle(v)}
          />
          <span className="wb-only-you">
            <LockIcon size={10} />
            {t('bd.onlyYou')}
          </span>
        </div>

        <div className="wb-topbar-actions board-topbar-actions">
          <button
            type="button"
            className="wb-ico-btn"
            data-board-undo="1"
            title={t('bd.undo')}
            aria-label={t('bd.undo')}
            disabled={!canUndo}
            onClick={() => useBoardStore.getState().undo()}
          >
            <UndoIcon size={15} />
          </button>
          <button
            type="button"
            className="wb-ico-btn"
            data-board-redo="1"
            title={t('bd.redo')}
            aria-label={t('bd.redo')}
            disabled={!canRedo}
            onClick={() => useBoardStore.getState().redo()}
          >
            <RedoIcon size={15} />
          </button>
          <span className="wb-vsep" aria-hidden="true" />
          <button
            type="button"
            className="wb-ico-btn"
            title={t('bd.add')}
            aria-label={t('bd.add')}
            disabled={!ready}
            onClick={addCard}
          >
            <PlusIcon size={16} />
          </button>
          <button
            type="button"
            className="wb-share-btn"
            data-board-add-artifact="1"
            title={t('bd.addArtifact')}
            aria-label={t('bd.addArtifact')}
            disabled={!ready}
            onClick={() => setPickerOpen(true)}
          >
            <GridIcon size={14} />
            <span className="wb-btn-label">{t('bd.addArtifact')}</span>
          </button>
          <button
            type="button"
            className="wb-ico-btn"
            title={t('bd.fit')}
            aria-label={t('bd.fit')}
            onClick={() => useBoardStore.getState().fitToView()}
          >
            <FitIcon size={15} />
          </button>
          {/* 刷新全部过期（P1-6）：Board 上的引用会随版本库变化（GC / 别人发布），
              这是**唯一**的批量"重新对账"入口。只重取封面与版本信息 —— 不改 board.json、
              不发布新版本，所以它可以放心地放在顶栏常驻。 */}
          <button
            type="button"
            className="wb-ico-btn board-refresh-all"
            data-board-refresh-all="1"
            title={`${t('bd.health.refreshAll')}${staleCount > 0 ? ` · ${t('bd.health.needCount').replace('{n}', String(staleCount))}` : `\n${t('bd.health.refreshAllHint')}`}`}
            aria-label={t('bd.health.refreshAll')}
            aria-busy={healthAllBusy || undefined}
            disabled={healthAllBusy || !ready}
            onClick={() => void useBoardStore.getState().refreshAllStale()}
          >
            {healthAllBusy ? <span className="board-node-spin" aria-hidden="true" /> : <RefreshIcon size={15} />}
            {staleCount > 0 && !healthAllBusy ? (
              <span className="board-refresh-count" aria-hidden="true">{staleCount}</span>
            ) : null}
          </button>
          {/* 历史（P0-4）：Board 自己的版本时间线。放顶栏而不是底部常驻 dock ——
              低频动作不该长期占画布高度，恢复也不是"随手点"的操作。 */}
          <BoardHistory />
          {/* 模板（P1-10）：整份替换 nodes/edges，保留标题；应用后进历史、可撤销。 */}
          <BoardTemplates />
          {/* 复制画板（P1-10）：新产物（新 id / 新 entry），原件不动；成功后直接打开副本。 */}
          <button
            type="button"
            className="wb-share-btn"
            data-board-duplicate="1"
            title={t('bd.dup')}
            aria-label={t('bd.dup')}
            aria-busy={dupBusy || undefined}
            disabled={!ready || dupBusy}
            onClick={() => void duplicate()}
          >
            <CopyIcon size={14} />
            {t('bd.dup')}
          </button>
          <span className="wb-vsep" aria-hidden="true" />
          {/* 评论（P2-D）：一个按钮两件事 —— 开/关评论模式 + 开/关评论面板。
              模式开着时 aria-pressed=true（画布上的空白点击变成"新建评论"），角标是
              未解决条数（用户一眼知道还有几条没处理）。快捷键 c 由 BoardComments 处理
              （它只在画布挂载时存在，不会在别的页面上抢键）。 */}
          <button
            type="button"
            className={`wb-ico-btn board-cm-toggle${commentMode ? ' on' : ''}`}
            title={`${t('bd.cm.mode')} · ${t('bd.cm.modeHint')}`}
            aria-label={t('bd.cm.mode')}
            aria-pressed={commentMode}
            data-board-comment-mode="1"
            disabled={!ready}
            onClick={() => {
              // 只切模式；面板的展开/收起由 store 与面板自己的 × 负责（进模式时自动
              // 展开，退出模式不强行收起 —— 面板里还有「新建评论」这个入口，
              // Esc 退模式后它仍可用，两条退出路径的行为必须一致）。
              useBoardStore.getState().toggleCommentMode()
            }}
          >
            <CommentIcon size={15} />
            {commentsOpen > 0 ? (
              <span className="board-cm-count" data-board-comment-count={commentsOpen} aria-hidden="true">{commentsOpen}</span>
            ) : null}
          </button>
          <span className="wb-vsep" aria-hidden="true" />
          <button
            type="button"
            className="wb-ico-btn"
            title={t('bd.ask')}
            aria-label={t('bd.ask')}
            aria-pressed={askOpen}
            data-board-ask="1"
            onClick={() => useBoardStore.getState().setAskOpen(!askOpen)}
          >
            <SparkleIcon size={15} />
          </button>
          <span className="wb-vsep" aria-hidden="true" />
          {/* 导出（P1-8）：菜单挂在顶栏里，画布/选区一律不碰 —— 截图前的临时收起由
              BoardExport 自己负责，这里只交出「产物选择器」这个局部状态。 */}
          <BoardExport onBeforeCapture={() => setPickerOpen(false)} />
          <span className="wb-vsep" aria-hidden="true" />
          <button
            type="button"
            className="wb-ico-btn"
            title={t('bd.close')}
            aria-label={t('bd.close')}
            data-board-close="1"
            onClick={close}
          >
            <CloseIcon size={15} />
          </button>
        </div>
      </header>

      {/* 画布与设计 dock 是**并排**的 flex 兄弟（不是浮层）：原生 live 视图恒合成在 DOM
          之上，任何叠在它上面的面板都会被页面盖住（I8）。dock 占自己的宽度，画布让窄 ——
          live 视图的矩形由控制器按 DOM 重量，所以它会跟着变窄后的页面区一起挪。 */}
      <div className="wb-body-row">
        <div className="wb-stage">
          <BoardCanvas />
          <SelectionBar />
          {pickerOpen && <BoardPicker onClose={() => setPickerOpen(false)} />}
          <BoardAsk />
          {loading && <div className="wb-status" role="status">{t('bd.loading')}</div>}
          {conflict ? (
            // 冲突不自动重载（那会静默丢编辑）：给一个显式出口，点之前本地修改一直在。
            <div className="wb-status is-error" role="alert">
              <span>{error || t('bd.conflictUnknown')}</span>
              <button
                type="button"
                className="wb-status-act"
                onClick={() => void useBoardStore.getState().resolveConflict()}
              >
                {t('bd.conflictReload')}
              </button>
            </div>
          ) : error ? (
            <div className="wb-status is-error" role="alert">{error}</div>
          ) : note ? (
            <div className="wb-status" role="status">{note}</div>
          ) : null}
          <ZoomControl />
          {/* K7：屏幕阅读器的播报通道（视觉隐藏，只念「选中 N 个 / 删除 N 个 / 连线 / 已保存」）。 */}
          <BoardLive />
        </div>
        <BoardDesignDock />
      </div>
    </div>
  )
}
