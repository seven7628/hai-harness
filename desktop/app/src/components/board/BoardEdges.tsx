// Board 的连线层（P0-2）：把「看得见的线」和「点得中的线」放进同一个 <g>。
//
// 视觉直接复用白板的类名（.wb-arrow / .wb-arrow-label / .wb-arrowhead-path），所以路径、
// 箭头、标签与 WhiteboardArrows 天然一致 —— 这是需求，不是巧合；本文件只多三件事：
//   · 宽透明 hit path（.board-edge-hit，pointer-events: stroke）：1.25 世界单位的细线
//     在 50% 缩放下按像素根本点不中；
//   · <g role="button" tabIndex={0}>：键盘能 Tab 到、Enter 选中、Delete 删除；
//   · 双击 → 交给 BoardCanvas 打开 HTML 层的标签输入框（SVG 里塞 input 要过
//     foreignObject，缩放、焦点、光标位置三样都不好控）。
//
// 端点不存坐标：每次用 arrowEndpoints 从节点矩形**边缘**现算，所以拖动/缩放节点时线
// 自己跟着走，与白板同一套纪律（见 lib/whiteboard.ts 的 arrowEndpoints）。
import { memo, useEffect, useRef, useState } from 'react'
import { arrowEndpoints } from '../../lib/whiteboard'
import type { BoardEdge } from '../../lib/board'

export interface EdgeRect {
  x: number
  y: number
  w: number
  h: number
}

const COPY = {
  layer: { zh: '连线', en: 'Connections' },
  edge: { zh: '连线', en: 'Edge' },
  hint: { zh: '双击改标签 · Delete 删除', en: 'Double-click to label · Delete to remove' },
  input: { zh: '连线标签', en: 'Edge label' },
  placeholder: { zh: '标签（留空 = 无）', en: 'Label (empty = none)' },
}

interface Props {
  edges: readonly BoardEdge[]
  /** 节点矩形（世界坐标）：端点从这里算，缺失的端点整条线不画。 */
  rects: ReadonlyMap<string, EdgeRect>
  selectedId: string | null
  /** 正在编辑标签的那条边：标签文本让位给输入框，避免重影。 */
  editingId: string | null
  lang: 'zh' | 'en'
  onSelect: (id: string) => void
  onEdit: (id: string) => void
  onDelete: (id: string) => void
}

/**
 * `memo`：连线层只在「边 / 端点矩形 / 选中 / 编辑中 / 语言」变了才重算。
 *
 * 拖动一个节点时 rects 必然变（线要跟着走），但平移、缩放、改选区、改标题都不碰它 ——
 * 那些帧里整层 <g> 不重算路径。
 */
function BoardEdges({
  edges,
  rects,
  selectedId,
  editingId,
  lang,
  onSelect,
  onEdit,
  onDelete,
}: Props) {
  return (
    <svg className="wb-arrows board-edges" role="group" aria-label={COPY.layer[lang]}>
      <defs>
        {/* id 带 bd- 前缀：与白板的 wb-ah* 同文档共存时不能撞名。 */}
        <marker id="bd-ah" viewBox="0 0 10 10" refX="9.2" refY="5" markerWidth="6.4" markerHeight="6.4" orient="auto-start-reverse">
          <path className="wb-arrowhead-path" d="M0.6 1.2 9.2 5 0.6 8.8z" />
        </marker>
        <marker id="bd-ah-sel" viewBox="0 0 10 10" refX="9.2" refY="5" markerWidth="6.4" markerHeight="6.4" orient="auto-start-reverse">
          <path className="wb-arrowhead-path is-selected" d="M0.6 1.2 9.2 5 0.6 8.8z" />
        </marker>
      </defs>
      {edges.map((e) => {
        const from = rects.get(e.from)
        const to = rects.get(e.to)
        if (!from || !to) return null
        const { x1, y1, x2, y2, mx, my } = arrowEndpoints(from, to)
        const d = `M${x1} ${y1} L${x2} ${y2}`
        const on = selectedId === e.id
        return (
          <g
            key={e.id}
            className={`board-edge${on ? ' is-selected' : ''}`}
            data-board-edge-id={e.id}
            data-board-edge-selected={on ? '1' : undefined}
            role="button"
            tabIndex={0}
            aria-pressed={on}
            aria-label={`${COPY.edge[lang]} ${e.from} → ${e.to}${e.label ? ` · ${e.label}` : ''}`}
            // 与节点同一条纪律：不 stopPropagation，画布会把这次按下当成框选起点。
            onPointerDown={(ev) => ev.stopPropagation()}
            onClick={(ev) => {
              ev.stopPropagation()
              onSelect(e.id)
            }}
            onDoubleClick={(ev) => {
              ev.stopPropagation()
              onEdit(e.id)
            }}
            onKeyDown={(ev) => {
              // 只截自己处理的键：Esc 仍要冒泡到画布的「清空选中」。
              if (ev.key === 'Enter' || ev.key === ' ') {
                ev.preventDefault()
                ev.stopPropagation()
                onSelect(e.id)
                return
              }
              if (ev.key === 'Delete' || ev.key === 'Backspace') {
                ev.preventDefault()
                ev.stopPropagation()
                onDelete(e.id)
              }
            }}
          >
            {/* SVG 没有 title 属性：用 <title> 子元素拿原生 tooltip。 */}
            <title>{COPY.hint[lang]}</title>
            {/* 命中层在最下面：选中态的 halo 与实线都不吃指针，点哪儿都命中同一条线。 */}
            <path className="board-edge-hit" d={d} />
            {on ? <path className="board-edge-halo" d={d} aria-hidden="true" /> : null}
            <path
              className={`wb-arrow board-edge-line${on ? ' is-selected' : ''}${e.dashed ? ' is-dashed' : ''}`}
              d={d}
              markerEnd={on ? 'url(#bd-ah-sel)' : 'url(#bd-ah)'}
            />
            {e.label && editingId !== e.id ? (
              <text className="wb-arrow-label board-edge-label" x={mx} y={my + 15} textAnchor="middle">
                {e.label}
              </text>
            ) : null}
          </g>
        )
      })}
    </svg>
  )
}

export default memo(BoardEdges)

/**
 * 边标签的就地输入框：Enter/失焦提交、Esc 取消。
 *
 * 与白板的 InlineEditor 同一条纪律：`done` ref 防止「Esc → blur → 又提交一次」。
 * 用 input 而不是 textarea：标签是单行、回车即提交，多行会让「Enter 提交」和换行打架。
 */
export function EdgeLabelEditor({
  value,
  lang,
  style,
  onCommit,
  onCancel,
}: {
  value: string
  lang: 'zh' | 'en'
  style?: React.CSSProperties
  onCommit: (value: string) => void
  onCancel: () => void
}) {
  const [draft, setDraft] = useState(value)
  const ref = useRef<HTMLInputElement>(null)
  const done = useRef(false)

  useEffect(() => {
    const el = ref.current
    if (!el) return
    el.focus()
    // 全选旧标签：输入即替换，不用先手动删一遍。
    el.select()
  }, [])

  const commit = (): void => {
    if (done.current) return
    done.current = true
    onCommit(draft)
  }

  return (
    <input
      ref={ref}
      type="text"
      className="board-edge-input"
      data-board-edge-label-input="1"
      style={style}
      value={draft}
      spellCheck={false}
      aria-label={COPY.input[lang]}
      placeholder={COPY.placeholder[lang]}
      onPointerDown={(e) => e.stopPropagation()}
      onDoubleClick={(e) => e.stopPropagation()}
      onChange={(e) => setDraft(e.target.value)}
      onBlur={commit}
      onKeyDown={(e) => {
        e.stopPropagation()
        if (e.key === 'Escape') {
          e.preventDefault()
          done.current = true
          onCancel()
          return
        }
        if (e.key === 'Enter') {
          e.preventDefault()
          commit()
        }
      }}
    />
  )
}
