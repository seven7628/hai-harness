// 箭头层：世界坐标里的 SVG，连接关系存 from/to（元素 id），起点终点取**元素边缘最近点**，
// 因此拖动卡片时线会自己跟着走（无需重算连接关系）。
//
// 命中层留到二期（规格 §4.5）：整层 pointer-events: none，不挡卡片点击。
import { arrowEndpoints, type WhiteboardScene } from '../../lib/whiteboard'

export default function WhiteboardArrows({
  scene,
  selection,
}: {
  scene: WhiteboardScene
  selection: string[]
}) {
  const byId = new Map(scene.elements.map((el) => [el.id, el]))
  return (
    <svg className="wb-arrows" aria-hidden="true">
      <defs>
        <marker id="wb-ah" viewBox="0 0 10 10" refX="9.2" refY="5" markerWidth="6.4" markerHeight="6.4" orient="auto-start-reverse">
          <path className="wb-arrowhead-path" d="M0.6 1.2 9.2 5 0.6 8.8z" />
        </marker>
        <marker id="wb-ah-sel" viewBox="0 0 10 10" refX="9.2" refY="5" markerWidth="6.4" markerHeight="6.4" orient="auto-start-reverse">
          <path className="wb-arrowhead-path is-selected" d="M0.6 1.2 9.2 5 0.6 8.8z" />
        </marker>
      </defs>
      {scene.arrows.map((a) => {
        const from = byId.get(a.from)
        const to = byId.get(a.to)
        if (!from || !to) return null
        const { x1, y1, x2, y2, mx, my } = arrowEndpoints(from, to)
        const on = selection.includes(a.id)
        return (
          <g key={a.id} data-arrow-id={a.id} data-arrow-selected={on ? '1' : undefined}>
            <path
              className={`wb-arrow${on ? ' is-selected' : ''}${a.dashed ? ' is-dashed' : ''}`}
              d={`M${x1} ${y1} L${x2} ${y2}`}
              markerEnd={on ? 'url(#wb-ah-sel)' : 'url(#wb-ah)'}
            />
            {a.label ? (
              <text className="wb-arrow-label" x={mx} y={my + 15} textAnchor="middle">
                {a.label}
              </text>
            ) : null}
          </g>
        )
      })}
    </svg>
  )
}
