// 白板画布：网格背景、世界层 transform、手势（平移/缩放/拖动）、选择、快捷键。
//
// 坐标约定：`viewport.{x,y}` 是屏幕像素偏移，`k` 是缩放；世界层用
// `translate(x,y) scale(k)` 一次性变换，因此所有元素/箭头都只写世界坐标。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useWhiteboardStore, syncWhiteboardSize } from '../../store/useWhiteboardStore'
import { boardHeadBounds, screenToWorld, type WhiteboardElement, type WhiteboardScene } from '../../lib/whiteboard'
import WhiteboardArrows from './WhiteboardArrows'
import WhiteboardElementView, { type EditField } from './WhiteboardElementView'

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

export default function WhiteboardCanvas() {
  const t = useT()
  const scene = useWhiteboardStore((s) => s.scene)
  const viewport = useWhiteboardStore((s) => s.viewport)
  const selection = useWhiteboardStore((s) => s.selection)
  const tool = useWhiteboardStore((s) => s.tool)
  const editing = useWhiteboardStore((s) => s.editing)

  const rootRef = useRef<HTMLDivElement>(null)
  const panRef = useRef<PanState | null>(null)
  const dragRef = useRef<DragState | null>(null)
  const rafRef = useRef(0)
  const pendingRef = useRef<{ dx: number; dy: number } | null>(null)
  const spaceRef = useRef(false)

  const [panning, setPanning] = useState(false)
  const [space, setSpace] = useState(false)
  const [arrowFrom, setArrowFrom] = useState<string | null>(null)

  // —— 尺寸：fit 与「以中心缩放」都依赖它 ——
  useEffect(() => {
    const el = rootRef.current
    if (!el) return
    const measure = (): void => {
      const r = el.getBoundingClientRect()
      syncWhiteboardSize({ w: r.width, h: r.height })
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
      const st = useWhiteboardStore.getState()
      const r = el.getBoundingClientRect()
      const anchor = { x: e.clientX - r.left, y: e.clientY - r.top }
      if (e.ctrlKey || e.metaKey) {
        const factor = Math.exp(-e.deltaY * 0.0022)
        st.zoomAtScreen(anchor, st.viewport.k * factor)
      } else {
        st.setViewport({
          x: st.viewport.x - e.deltaX,
          y: st.viewport.y - e.deltaY,
          k: st.viewport.k,
        })
      }
    }
    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  }, [])

  // —— 键盘：Delete/方向键/撤销/重做/复制/Esc/空格临时抓手 ——
  useEffect(() => {
    const isTyping = (target: EventTarget | null): boolean => {
      const el = target as HTMLElement | null
      if (!el || !el.tagName) return false
      return el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.isContentEditable
    }

    // 空格是「临时抓手」，但按钮/链接的空格是**激活**。抢掉 preventDefault 会让键盘
    // 用户按不了工具条按钮（P2-3），所以交互元素上的空格一律放行。
    const isInteractive = (target: EventTarget | null): boolean => {
      const el = target as HTMLElement | null
      if (!el || !el.tagName) return false
      const tag = el.tagName
      return tag === 'BUTTON' || tag === 'A' || tag === 'SELECT' || tag === 'SUMMARY' || el.isContentEditable
    }

    const onKeyDown = (e: KeyboardEvent): void => {
      if (isTyping(e.target)) return
      const st = useWhiteboardStore.getState()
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
      if (mod && (e.key === 'd' || e.key === 'D')) {
        e.preventDefault()
        st.duplicateSelected()
        return
      }
      if (e.key === 'Delete' || e.key === 'Backspace') {
        if (!st.selection.length) return
        e.preventDefault()
        st.removeSelected()
        return
      }
      if (e.key.startsWith('Arrow')) {
        if (!st.selection.length) return
        e.preventDefault()
        const step = e.shiftKey ? 10 : 1
        const dx = e.key === 'ArrowLeft' ? -step : e.key === 'ArrowRight' ? step : 0
        const dy = e.key === 'ArrowUp' ? -step : e.key === 'ArrowDown' ? step : 0
        st.nudge(dx, dy)
        return
      }
      if (e.key === 'Escape') {
        if (st.editing) {
          e.preventDefault()
          st.cancelEdit()
          return
        }
        if (arrowFrom) {
          e.preventDefault()
          setArrowFrom(null)
          return
        }
        if (st.selection.length) {
          e.preventDefault()
          st.clearSelection()
        }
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
  }, [arrowFrom])

  // 换工具时清掉「连线起点」（否则下一次点击会连到旧起点）
  useEffect(() => {
    if (tool !== 'arrow') setArrowFrom(null)
  }, [tool])

  const worldOf = useCallback((clientX: number, clientY: number) => {
    const el = rootRef.current
    const r = el?.getBoundingClientRect() ?? { left: 0, top: 0 }
    return screenToWorld(useWhiteboardStore.getState().viewport, { x: clientX - r.left, y: clientY - r.top })
  }, [])

  const flushDrag = useCallback((): void => {
    rafRef.current = 0
    const d = dragRef.current
    const p = pendingRef.current
    pendingRef.current = null
    if (!d || !p) return
    useWhiteboardStore.getState().moveElements(
      d.ids.map((id) => {
        const o = d.origins.get(id)!
        return { id, x: o.x + p.dx, y: o.y + p.dy }
      }),
    )
  }, [])

  const startPan = (e: React.PointerEvent<HTMLDivElement>): void => {
    e.preventDefault()
    const st = useWhiteboardStore.getState()
    rootRef.current?.setPointerCapture(e.pointerId)
    panRef.current = { pointerId: e.pointerId, sx: e.clientX, sy: e.clientY, vx: st.viewport.x, vy: st.viewport.y }
    setPanning(true)
  }

  const onPointerDown = (e: React.PointerEvent<HTMLDivElement>): void => {
    const st = useWhiteboardStore.getState()
    if (e.button === 1 || spaceRef.current || st.tool === 'hand') {
      startPan(e)
      return
    }
    if (e.button !== 0) return

    const world = worldOf(e.clientX, e.clientY)
    switch (st.tool) {
      case 'card':
      case 'text':
      case 'note':
      case 'shape':
      case 'comment': {
        const kind = st.tool
        const id = st.addAt(kind, world)
        if (!id) break
        const field: EditField = kind === 'card' ? 'title' : kind === 'shape' ? 'label' : 'text'
        useWhiteboardStore.getState().beginEdit(id, field)
        break
      }
      case 'arrow':
        setArrowFrom(null)
        break
      default:
        if (!e.shiftKey) st.clearSelection()
        break
    }
  }

  const onElementPointerDown = (el: WhiteboardElement) => (e: React.PointerEvent<HTMLDivElement>) => {
    e.stopPropagation()
    // P2-3：空格 / 抓手工具在**元素上**也要能平移。元素自己 stopPropagation 了，
    // 根节点的 onPointerDown 收不到，所以这里必须自己起一次平移。
    if (spaceRef.current || useWhiteboardStore.getState().tool === 'hand' || e.button === 1) {
      startPan(e)
      return
    }
    if (e.button !== 0) return
    const st = useWhiteboardStore.getState()

    // 箭头工具：第一次点选起点，第二次点连到目标
    if (st.tool === 'arrow') {
      if (!arrowFrom) {
        setArrowFrom(el.id)
        st.select(el.id)
        return
      }
      if (arrowFrom === el.id) {
        setArrowFrom(null)
        return
      }
      st.applyOps([{ op: 'connect', from: arrowFrom, to: el.id }])
      setArrowFrom(null)
      st.select(el.id)
      return
    }

    const additive = e.shiftKey
    const already = st.selection.includes(el.id)
    if (additive) st.select(el.id, true)
    else if (!already) st.select(el.id)

    const ids = useWhiteboardStore.getState().selection
    if (!ids.length) return
    const origins = new Map<string, { x: number; y: number }>()
    for (const element of useWhiteboardStore.getState().scene.elements) {
      if (ids.includes(element.id)) origins.set(element.id, { x: element.x, y: element.y })
    }
    useWhiteboardStore.getState().beginGesture()
    rootRef.current?.setPointerCapture(e.pointerId)
    dragRef.current = { pointerId: e.pointerId, sx: e.clientX, sy: e.clientY, ids, origins, moved: false }
  }

  const onPointerMove = (e: React.PointerEvent<HTMLDivElement>): void => {
    const pan = panRef.current
    if (pan && pan.pointerId === e.pointerId) {
      const st = useWhiteboardStore.getState()
      st.setViewport({ x: pan.vx + (e.clientX - pan.sx), y: pan.vy + (e.clientY - pan.sy), k: st.viewport.k })
      return
    }
    const d = dragRef.current
    if (!d || d.pointerId !== e.pointerId) return
    const dxScreen = e.clientX - d.sx
    const dyScreen = e.clientY - d.sy
    if (!d.moved && Math.abs(dxScreen) + Math.abs(dyScreen) < 2) return
    d.moved = true
    const k = useWhiteboardStore.getState().viewport.k || 1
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
      useWhiteboardStore.getState().endGesture()
    }
    if (rootRef.current?.hasPointerCapture(e.pointerId)) rootRef.current.releasePointerCapture(e.pointerId)
  }

  // 网格随世界移动/缩放（参考图里网格是内容的一部分）；线宽保持 1px，密度过低时退化成纯色。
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

  const cursorCls = panning
    ? 'is-panning'
    : space || tool === 'hand'
      ? 'is-hand'
      : tool === 'select'
        ? ''
        : 'is-creating'

  const head = boardHeadBounds(scene)
  const worldStyle = {
    transform: `translate(${viewport.x}px, ${viewport.y}px) scale(${viewport.k})`,
    ['--wb-k' as string]: viewport.k,
  } as React.CSSProperties

  return (
    <div
      ref={rootRef}
      className={`wb-canvas ${cursorCls}`}
      style={gridStyle}
      data-tool={tool}
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={endPointer}
      onPointerCancel={endPointer}
      onContextMenu={(e) => e.preventDefault()}
    >
      <div className="wb-world" style={worldStyle}>
        <div className="wb-head" style={{ width: head.w }}>
          <h1 className="wb-head-title">{scene.title}</h1>
          {scene.subtitle ? <div className="wb-head-sub">{scene.subtitle}</div> : null}
        </div>

        <WhiteboardArrows scene={scene as WhiteboardScene} selection={selection} />

        {scene.elements.map((el) => (
          <WhiteboardElementView
            key={el.id}
            el={el}
            selected={selection.includes(el.id)}
            pending={arrowFrom === el.id}
            editingField={editing && editing.id === el.id ? (editing.field as EditField) : null}
            onPointerDown={onElementPointerDown(el)}
            onEditStart={(field) => useWhiteboardStore.getState().beginEdit(el.id, field)}
            onEditCommit={(field, value) => useWhiteboardStore.getState().commitEdit(el.id, field, value)}
            onEditCancel={() => useWhiteboardStore.getState().cancelEdit()}
          />
        ))}
      </div>

      {tool === 'arrow' && (
        <div className="wb-hint">{t(arrowFrom ? 'wb.arrow.to' : 'wb.arrow.from')}</div>
      )}
    </div>
  )
}
