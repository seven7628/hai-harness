// 单个白板元素的渲染与就地编辑（card / text / note / shape）。
//
// 编辑态用 textarea 而不是 contentEditable：受控输入不会在父级重渲（选中变化、Agent
// 应用 ops）时把光标顶到行首 —— 就地编辑最容易翻车的地方就是这里。
import { memo, useEffect, useRef, useState } from 'react'
import { elementLabel, type WhiteboardElement } from '../../lib/whiteboard'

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
  /**
   * P2-12 K2：键盘可达性。全部可选 —— 白板页复用本组件，但键盘语义由各自页面决定：
   *   · onSelect(additive)：空格切换选中（additive=true 表示追加）；
   *   · onFocusSelect：焦点进入元素 = 选中（只读选区，不进历史）；
   *   · onDelete：Delete/Backspace 删除这个元素。
   */
  onSelect?: (additive: boolean) => void
  onFocusSelect?: () => void
  onDelete?: () => void
  /** 元素类型的中文/英文名（i18n）：空元素也有可朗读的名字。 */
  typeLabel?: string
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

/**
 * `memo`：Board 拖一个元素时，其余元素不该跟着重渲。
 *
 * 白板页仍按 `onElementPointerDown(el)` 每帧新建闭包（那里没做 dispatcher 缓存），
 * 所以白板侧的 memo 只是"不多做一件事"；Board 侧由稳定 dispatcher 真正吃到收益。
 */
function WhiteboardElementView({
  el,
  selected,
  pending,
  editingField,
  onPointerDown,
  onEditStart,
  onEditCommit,
  onEditCancel,
  onSelect,
  onFocusSelect,
  onDelete,
  typeLabel,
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

  /**
   * P2-12 K2：元素是**可聚焦的按钮**（不是可拖的 div）。
   *
   * 根用 role=button + aria-pressed 而不是 role=group：屏幕上它确实是一个「按一下选中、
   * 再按一下取消」的整体；里面没有别的可交互元素（编辑态是 textarea，会把键盘事件
   * stopPropagation 掉），所以不存在 K3 那种嵌套问题。
   *
   * 空格/回车必须 stopPropagation：画布的 window 监听把空格当临时抓手、把 Delete 当
   * 删选区，不拦就会「在元素上按空格 → 画布变成抓手」。
   */
  const editField: EditField = el.type === 'card' ? 'title' : el.type === 'shape' ? 'label' : 'text'
  const text = elementLabel(el).trim()
  const a11y = {
    role: 'button' as const,
    tabIndex: 0,
    'aria-pressed': selected,
    'aria-label': `${typeLabel ?? el.type}${text ? `：${text.slice(0, 60)}` : ''}`,
    onFocus: () => onFocusSelect?.(),
    onKeyDown: (e: React.KeyboardEvent<HTMLDivElement>) => {
      // 没有回调就**不拦**：白板页复用本组件但没接这些语义，空格/Delete 必须继续冒泡到
      // 白板画布（那里用空格平移、用 Delete 删选区），否则白板会静默失去这两个键。
      if (e.key === 'Enter') {
        // P2-6：回车的闸门与空格一致 —— 用 onSelect 判断「这个页面接没接键盘语义」。
        // 白板页只传了 onEditStart（双击进编辑要用），没传 onSelect/onDelete：以前这里
        // 只挡了空格和 Delete，于是白板页按回车会**偷偷进编辑态**，而屏幕阅读器念的是
        // "按钮"、用户以为回车 = 选中。没接语义就不拦，让回车继续冒泡给画布。
        if (!onSelect) return
        e.preventDefault()
        e.stopPropagation()
        // Shift+Enter = 追加选中（多选时不误进编辑态）。
        if (e.shiftKey) onSelect(true)
        else onEditStart(editField)
        return
      }
      if (e.key === ' ' || e.key === 'Spacebar') {
        if (!onSelect) return
        e.preventDefault()
        e.stopPropagation()
        onSelect(true)
        return
      }
      if (e.key === 'Delete' || e.key === 'Backspace') {
        if (!onDelete) return
        e.preventDefault()
        e.stopPropagation()
        onDelete()
      }
    },
  }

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
        {...a11y}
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
        {...a11y}
      >
        {editingField === 'text' ? (
          <InlineEditor
            value={el.text}
            style={{ fontSize: size, fontWeight: el.weight ?? 400, height: '100%' }}
            onCommit={(v) => onEditCommit('text', v)}
            onCancel={onEditCancel}
          />
        ) : el.text}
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
        {...a11y}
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
      {...a11y}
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
    </div>
  )
}

export default memo(WhiteboardElementView)
