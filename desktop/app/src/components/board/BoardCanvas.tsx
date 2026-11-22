// Board 画布：网格背景、世界层 transform、手势（平移 / 缩放 / 拖动节点）、选择。
//
// 坐标约定与白板一致：`viewport.{x,y}` 是屏幕像素偏移、`k` 是缩放；世界层用
// `translate(x,y) scale(k)` 一次变换，因此节点/箭头都只写世界坐标。
//
// 与 WhiteboardCanvas 的差别（Phase 2A 的边界）：
//   · 没有工具条与就地编辑：元素是**只读**渲染，编辑留给 Phase 3；
//   · 多一类节点：ArtifactNode（产物卡片，双击进产物标签）；
//   · 拖动只改坐标（store 的 moveNode），pointerup 时合并成一条历史。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { syncBoardSize, useBoardStore } from '../../store/useBoardStore'
import { boardToWhiteboard, isArtifactNode, type ArtifactNode, type BoardElement } from '../../lib/board'
import { boardHeadBounds, screenToWorld, type WhiteboardScene } from '../../lib/whiteboard'
import WhiteboardArrows from '../whiteboard/WhiteboardArrows'
import WhiteboardElementView, { type EditField } from '../whiteboard/WhiteboardElementView'
import ArtifactNodeView from './ArtifactNodeView'

interface DragState {
  pointerId: number
  sx: number
  sy: number
  ids: string[]
  origins: Map<string, { x: number; y: number }>
  moved: boolean
}

interface PanState {
  pointerId: number
  sx: number
  sy: number
  vx: number
  vy: number
}

const GRID_LINE = 120
const GRID_DOT = 24

export default function BoardCanvas() {
  const t = useT()
  const board = useBoardStore((s) => s.board)
  const viewport = useBoardStore((s) => s.viewport)
  const selection = useBoardStore((s) => s.selection)
  const ready = useBoardStore((s) => s.ready)

  const rootRef = useRef<HTMLDivElement>(null)
  const panRef = useRef<PanState | null>(null)
  const dragRef = useRef<DragState | null>(null)
  const rafRef = useRef(0)
  const pendingRef = useRef<{ dx: number; dy: number } | null>(null)
  const spaceRef = useRef(false)

  const [panning, setPanning] = useState(false)
  const [space, setSpace] = useState(false)
  const [editing, setEditing] = useState<{ id: string; field: EditField } | null>(null)

  // —— 尺寸：fit 与「以中心缩放」都依赖它 ——
  useEffect(() => {
    const el = rootRef.current
    if (!el) return
    const measure = (): void => {
      const r = el.getBoundingClientRect()
      syncBoardSize({ w: r.width, h: r.height })
    }
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  // —— 滚轮：默认平移；Ctrl/Cmd+滚轮以指针为锚缩放（trackpad 捏合也是 ctrl+wheel）——
  useEffect(() => {
    const el = rootRef.current
    if (!el) return
    const onWheel = (e: WheelEvent): void => {
      e.preventDefault()
      const st = useBoardStore.getState()
      const r = el.getBoundingClientRect()
      const anchor = { x: e.clientX - r.left, y: e.clientY - r.top }
      if (e.ctrlKey || e.metaKey) {
        const factor = Math.exp(-e.deltaY * 0.0022)
        st.zoomAtScreen(anchor, st.viewport.k * factor)
      } else {
        st.setViewport({ x: st.viewport.x - e.deltaX, y: st.viewport.y - e.deltaY, k: st.viewport.k })
      }
    }
    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  }, [])

  // —— 键盘：空格临时抓手 / Esc 取消选中 / Cmd+Z 撤销（Board 级历史）——
  useEffect(() => {
    const isTyping = (target: EventTarget | null): boolean => {
      const el = target as HTMLElement | null
      if (!el || !el.tagName) return false
      return el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.isContentEditable
    }
    // 按钮/链接上的空格是**激活**：抢掉会让键盘用户按不了顶栏按钮。
    const isInteractive = (target: EventTarget | null): boolean => {
      const el = target as HTMLElement | null
      if (!el || !el.tagName) return false
      const tag = el.tagName
      return tag === 'BUTTON' || tag === 'A' || tag === 'SELECT' || tag === 'SUMMARY'
        || el.isContentEditable || !!el.closest?.('[role="button"], [role="option"]')
    }

    const onKeyDown = (e: KeyboardEvent): void => {
      if (isTyping(e.target)) return
      const st = useBoardStore.getState()
      const mod = e.metaKey || e.ctrlKey
      if (e.key === ' ' && !e.repeat) {
        if (isInteractive(e.target)) return
        spaceRef.current = true
        setSpace(true)
        e.preventDefault()
        return
      }
      if (mod && (e.key === 'z' || e.key === 'Z')) {
        e.preventDefault()
        if (e.shiftKey) st.redo()
        else st.undo()
        return
      }
      if ((e.key === 'Delete' || e.key === 'Backspace') && st.selection.length) {
        // 与白板/画布类应用一致：Delete 删节点并连带删线；输入框里的 Delete 由
        // isTyping 提前挡掉，不会误删正在编辑的文字。
        e.preventDefault()
        st.removeNodes(st.selection)
        return
      }
      if (e.key === 'Escape' && st.selection.length) {
        e.preventDefault()
        st.clearSelection()
      }
    }
    const onKeyUp = (e: KeyboardEvent): void => {
      if (e.key === ' ') {
        spaceRef.current = false
        setSpace(false)
      }
    }
    const onBlur = (): void => {
      spaceRef.current = false
      setSpace(false)
    }
    window.addEventListener('keydown', onKeyDown)
    window.addEventListener('keyup', onKeyUp)
    window.addEventListener('blur', onBlur)
    return () => {
      window.removeEventListener('keydown', onKeyDown)
      window.removeEventListener('keyup', onKeyUp)
      window.removeEventListener('blur', onBlur)
    }
  }, [])

  const flushDrag = useCallback((): void => {
    rafRef.current = 0
    const d = dragRef.current
    const p = pendingRef.current
    pendingRef.current = null
    if (!d || !p) return
    const st = useBoardStore.getState()
    for (const id of d.ids) {
      const o = d.origins.get(id)
      if (!o) continue
      // 每个节点一次 set：数量是「选中的节点数」，不是帧数（rAF 已把帧合并掉了）。
      st.moveNode(id, o.x + p.dx, o.y + p.dy)
    }
  }, [])

  const startPan = (e: React.PointerEvent<HTMLDivElement>): void => {
    e.preventDefault()
    const st = useBoardStore.getState()
    rootRef.current?.setPointerCapture(e.pointerId)
    panRef.current = { pointerId: e.pointerId, sx: e.clientX, sy: e.clientY, vx: st.viewport.x, vy: st.viewport.y }
    setPanning(true)
  }

  const onCanvasPointerDown = (e: React.PointerEvent<HTMLDivElement>): void => {
    if (e.button === 1 || spaceRef.current) {
      startPan(e)
      return
    }
    if (e.button !== 0) return
    // 点空白 = 取消选中（与白板同一条手感）。
    useBoardStore.getState().clearSelection()
  }

  const onNodePointerDown = (id: string) => (e: React.PointerEvent<HTMLDivElement>): void => {
    e.stopPropagation()
    // 空格 / 中键在**节点上**也要能平移：节点 stopPropagation 了，根节点收不到。
    if (spaceRef.current || e.button === 1) {
      startPan(e)
      return
    }
    if (e.button !== 0) return
    const st = useBoardStore.getState()
    const additive = e.shiftKey
    const already = st.selection.includes(id)
    if (additive) st.select(id, true)
    else if (!already) st.select(id)

    const ids = useBoardStore.getState().selection
    if (!ids.length) return
    const origins = new Map<string, { x: number; y: number }>()
    for (const node of useBoardStore.getState().board.nodes) {
      if (!ids.includes(node.id)) continue
      origins.set(node.id, isArtifactNode(node) ? { x: node.frame.x, y: node.frame.y } : { x: node.x, y: node.y })
    }
    useBoardStore.getState().beginGesture()
    rootRef.current?.setPointerCapture(e.pointerId)
    dragRef.current = { pointerId: e.pointerId, sx: e.clientX, sy: e.clientY, ids, origins, moved: false }
  }

  const onPointerMove = (e: React.PointerEvent<HTMLDivElement>): void => {
    const pan = panRef.current
    if (pan && pan.pointerId === e.pointerId) {
      const st = useBoardStore.getState()
      st.setViewport({ x: pan.vx + (e.clientX - pan.sx), y: pan.vy + (e.clientY - pan.sy), k: st.viewport.k })
      return
    }
    const d = dragRef.current
    if (!d || d.pointerId !== e.pointerId) return
    const dxScreen = e.clientX - d.sx
    const dyScreen = e.clientY - d.sy
    // 2px 死区：双击/单击不应该产生一条「移动了 0.3px」的历史。
    if (!d.moved && Math.abs(dxScreen) + Math.abs(dyScreen) < 2) return
    d.moved = true
    const k = useBoardStore.getState().viewport.k || 1
    pendingRef.current = { dx: dxScreen / k, dy: dyScreen / k }
    if (!rafRef.current) rafRef.current = requestAnimationFrame(flushDrag)
  }

  const endPointer = (e: React.PointerEvent<HTMLDivElement>): void => {
    const pan = panRef.current
    if (pan && pan.pointerId === e.pointerId) {
      panRef.current = null
      setPanning(false)
    }
    const d = dragRef.current
    if (d && d.pointerId === e.pointerId) {
      if (rafRef.current) {
        cancelAnimationFrame(rafRef.current)
        flushDrag()
      }
      dragRef.current = null
      // 一次拖动 = 一条历史（beginGesture 的快照 vs 现在的板）。
      useBoardStore.getState().endGesture()
    }
    if (rootRef.current?.hasPointerCapture(e.pointerId)) rootRef.current.releasePointerCapture(e.pointerId)
  }

  // 网格随世界移动/缩放；线宽保持 1px，密度过低时退化成纯色。
  const gridStyle = useMemo(() => {
    const { x, y, k } = viewport
    const images: string[] = []
    const sizes: string[] = []
    const positions: string[] = []
    const line = GRID_LINE * k
    if (line >= 24) {
      const stroke = 'color-mix(in srgb, var(--ink-line) 66%, transparent)'
      images.push(`linear-gradient(to right, ${stroke} 1px, transparent 1px)`)
      images.push(`linear-gradient(to bottom, ${stroke} 1px, transparent 1px)`)
      sizes.push(`${line}px ${line}px`, `${line}px ${line}px`)
      positions.push(`${x}px ${y}px`, `${x}px ${y}px`)
    }
    if (k >= 0.55) {
      const dot = 'color-mix(in srgb, var(--ink-3) 18%, transparent)'
      const step = GRID_DOT * k
      images.push(`radial-gradient(${dot} 1px, transparent 1px)`)
      sizes.push(`${step}px ${step}px`)
      positions.push(`${x}px ${y}px`)
    }
    return {
      backgroundImage: images.join(', '),
      backgroundSize: sizes.join(', '),
      backgroundPosition: positions.join(', '),
    }
  }, [viewport])

  // 元素节点与 ArtifactNode 分开渲染：前者复用白板的只读元素视图，后者是产物卡片。
  const scene = useMemo(() => boardToWhiteboard(board), [board])
  const artifacts = useMemo(() => board.nodes.filter(isArtifactNode) as ArtifactNode[], [board])
  const elements = useMemo(() => board.nodes.filter((n) => !isArtifactNode(n)) as BoardElement[], [board])

  // 箭头层只认 scene.elements 的矩形：把 ArtifactNode 的 frame 也喂进去，
  // 否则「便签 → 产物」这类连线会因为端点缺失整条消失。
  const arrowScene = useMemo<WhiteboardScene>(() => ({
    ...scene,
    elements: [
      ...scene.elements,
      ...artifacts.map((n) => ({
        id: n.id,
        type: 'card' as const,
        x: n.frame.x,
        y: n.frame.y,
        w: n.frame.w,
        h: n.frame.h,
        title: '',
      })),
    ],
  }), [scene, artifacts])

  const cursorCls = panning ? 'is-panning' : space ? 'is-hand' : ''
  const head = boardHeadBounds(scene)
  const worldStyle = {
    transform: `translate(${viewport.x}px, ${viewport.y}px) scale(${viewport.k})`,
    ['--wb-k' as string]: viewport.k,
  } as React.CSSProperties

  const addCardAtCenter = (): void => {
    const st = useBoardStore.getState()
    const at = st.size.w > 40
      ? screenToWorld(st.viewport, { x: st.size.w / 2, y: st.size.h / 2 })
      : { x: 320, y: 260 }
    st.addCard(at)
  }

  return (
    <div
      ref={rootRef}
      className={`wb-canvas board-canvas ${cursorCls}`}
      style={gridStyle}
      data-board-canvas="1"
      role="application"
      aria-label={t('bd.canvas')}
      tabIndex={0}
      onPointerDown={onCanvasPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={endPointer}
      onPointerCancel={endPointer}
      onContextMenu={(e) => e.preventDefault()}
    >
      <div className="wb-world board-world" style={worldStyle}>
        <div className="wb-head" style={{ width: head.w }}>
          <h1 className="wb-head-title">{board.title}</h1>
          {board.subtitle ? <div className="wb-head-sub">{board.subtitle}</div> : null}
        </div>

        <WhiteboardArrows scene={arrowScene} selection={selection} />

        {elements.map((el) => (
          <WhiteboardElementView
            key={el.id}
            el={el}
            selected={selection.includes(el.id)}
            editingField={editing?.id === el.id ? editing.field : null}
            onPointerDown={onNodePointerDown(el.id)}
            onEditStart={(field) => setEditing({ id: el.id, field })}
            onEditCommit={(field, value) => {
              // Phase 3 的最小就地编辑：只走 BoardStore.applyOps（统一写入口），
              // 不直接改 board 对象；提交后由 store 记历史 + 防抖保存。
              const patch = field === 'title' ? { title: value }
                : field === 'body' ? { body: value }
                  : field === 'text' ? { text: value }
                    : { label: value }
              useBoardStore.getState().applyOps([{ op: 'update_element', id: el.id, patch }])
              setEditing(null)
            }}
            onEditCancel={() => setEditing(null)}
          />
        ))}

        {artifacts.map((node) => (
          <ArtifactNodeView
            key={node.id}
            node={node}
            selected={selection.includes(node.id)}
            onPointerDown={onNodePointerDown(node.id)}
            onOpen={() => useBoardStore.getState().focusNode(node.id)}
          />
        ))}
      </div>

      {ready && board.nodes.length === 0 && (
        <div className="board-empty" data-board-empty="1">
          <h2 className="board-empty-title">{t('bd.empty.title')}</h2>
          <p className="board-empty-hint">{t('bd.empty.hint')}</p>
          <div className="board-empty-actions">
            <button type="button" className="board-empty-primary" onClick={addCardAtCenter}>
              {t('bd.empty.addCard')}
            </button>
            {/* 产物选择器是 Phase 2B：先如实置灰并说明原因，不做假入口。 */}
            <button type="button" className="board-empty-ghost" disabled title={t('bd.empty.hint')}>
              {t('bd.empty.addArtifact')}
            </button>
          </div>
        </div>
      )}
    </div>
  )
}
