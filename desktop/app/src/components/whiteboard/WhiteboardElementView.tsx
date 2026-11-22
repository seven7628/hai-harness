// 单个白板元素的渲染与就地编辑（card / text / note / shape）。
//
// 编辑态用 textarea 而不是 contentEditable：受控输入不会在父级重渲（选中变化、Agent
// 应用 ops）时把光标顶到行首 —— 就地编辑最容易翻车的地方就是这里。
import { useEffect, useRef, useState } from 'react'
import type { WhiteboardElement } from '../../lib/whiteboard'

export type EditField = 'title' | 'body' | 'text' | 'label'

interface Props {
  el: WhiteboardElement
  selected: boolean
  /** 箭头工具的起点高亮。 */
  pending?: boolean
  editingField: EditField | null
  onPointerDown: (e: React.PointerEvent<HTMLDivElement>) => void
  onEditStart: (field: EditField) => void
  onEditCommit: (field: EditField, value: string) => void
  onEditCancel: () => void
}

/**
 * 就地输入框：Esc 取消、Cmd/Ctrl+Enter 或失焦提交。
 * `done` ref 防止「Esc → blur → 又提交一次」这种双触发。
 */
function InlineEditor({
  value,
  className,
  style,
  onCommit,
  onCancel,
}: {
  value: string
  className?: string
  style?: React.CSSProperties
  onCommit: (value: string) => void
  onCancel: () => void
}) {
  const [draft, setDraft] = useState(value)
  const ref = useRef<HTMLTextAreaElement>(null)
  const done = useRef(false)

  useEffect(() => {
    const el = ref.current
    if (!el) return
    el.focus()
    const end = el.value.length
    el.setSelectionRange(end, end)
  }, [])

  const commit = (): void => {
    if (done.current) return
    done.current = true
    onCommit(draft)
  }

  return (
    <textarea
      ref={ref}
      className={className ?? 'wb-edit'}
      style={style}
      rows={1}
      spellCheck={false}
      value={draft}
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
        if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
          e.preventDefault()
          commit()
        }
      }}
    />
  )
}

function Handles() {
  return (
    <span className="wb-handles" aria-hidden="true">
      <i className="wb-handle nw" />
      <i className="wb-handle ne" />
      <i className="wb-handle sw" />
      <i className="wb-handle se" />
    </span>
  )
}

export default function WhiteboardElementView({
  el,
  selected,
  pending,
  editingField,
  onPointerDown,
  onEditStart,
  onEditCommit,
  onEditCancel,
}: Props) {
  const tone = el.tone ?? 'neutral'
  const cls = [
    'wb-el',
    `wb-el-${el.type}`,
    `tone-${tone}`,
    selected ? 'is-selected' : '',
    pending ? 'is-pending' : '',
  ].filter(Boolean).join(' ')

  const style: React.CSSProperties = { left: el.x, top: el.y, width: el.w, height: el.h }

  const startEdit = (field: EditField) => (e: React.MouseEvent) => {
    e.stopPropagation()
    onEditStart(field)
  }

  if (el.type === 'card') {
    return (
      <div
        className={cls}
        style={style}
        data-el-id={el.id}
        data-el-type={el.type}
        onPointerDown={onPointerDown}
        onDoubleClick={startEdit(el.body ? 'body' : 'title')}
      >
        <div className="wb-card-title" onDoubleClick={startEdit('title')}>
          {editingField === 'title' ? (
            <InlineEditor
              value={el.title}
              className="wb-edit wb-edit-title"
              onCommit={(v) => onEditCommit('title', v)}
              onCancel={onEditCancel}
            />
          ) : el.title}
        </div>
        {(el.body || editingField === 'body') && (
          <div className="wb-card-body" onDoubleClick={startEdit('body')}>
            {editingField === 'body' ? (
              <InlineEditor
                value={el.body ?? ''}
                className="wb-edit"
                style={{ flex: 1, height: '100%' }}
                onCommit={(v) => onEditCommit('body', v)}
                onCancel={onEditCancel}
              />
            ) : el.body}
          </div>
        )}
        {selected && <Handles />}
      </div>
    )
  }

  if (el.type === 'text') {
    const size = el.size ?? 16
    const isLabel = size <= 13
    return (
      <div
        className={`${cls} ${isLabel ? 'is-label' : ''}`}
        style={{ ...style, fontSize: size, fontWeight: el.weight ?? 400, textAlign: el.align ?? 'left' }}
        data-el-id={el.id}
        data-el-type={el.type}
        onPointerDown={onPointerDown}
        onDoubleClick={startEdit('text')}
      >
        {editingField === 'text' ? (
          <InlineEditor
            value={el.text}
            style={{ fontSize: size, fontWeight: el.weight ?? 400, height: '100%' }}
            onCommit={(v) => onEditCommit('text', v)}
            onCancel={onEditCancel}
          />
        ) : el.text}
        {selected && <Handles />}
      </div>
    )
  }

  if (el.type === 'note') {
    return (
      <div
        className={cls}
        style={style}
        data-el-id={el.id}
        data-el-type={el.type}
        onPointerDown={onPointerDown}
        onDoubleClick={startEdit('text')}
      >
        <div className="wb-note-text">
          {editingField === 'text' ? (
            <InlineEditor
              value={el.text}
              style={{ height: '100%' }}
              onCommit={(v) => onEditCommit('text', v)}
              onCancel={onEditCancel}
            />
          ) : el.text}
        </div>
        {el.author && <div className="wb-note-author">{el.author}</div>}
        {selected && <Handles />}
      </div>
    )
  }

  // shape
  return (
    <div
      className={`${cls} ${el.shape === 'ellipse' ? 'is-ellipse' : ''}`}
      style={style}
      data-el-id={el.id}
      data-el-type={el.type}
      onPointerDown={onPointerDown}
      onDoubleClick={startEdit('label')}
    >
      {editingField === 'label' ? (
        <InlineEditor
          value={el.label ?? ''}
          style={{ height: '100%', textAlign: 'center' }}
          onCommit={(v) => onEditCommit('label', v)}
          onCancel={onEditCancel}
        />
      ) : (
        <div className="wb-shape-label">{el.label}</div>
      )}
      {selected && <Handles />}
    </div>
  )
}
