// 变体组的组头（P0-F2，计划 §3.2.4）：组名 + 成员数 + 整理 / 解散。
//
// 为什么单独一个组件而不是塞进 BoardCanvas：
//   · 它有自己的编辑态（双击组名 → inline input，Enter 提交 / Esc 取消）；
//   · 它**只吃自己的指针事件** —— 组头是画布上唯一可点的组元素（组框一律
//     pointer-events:none），pointerdown 必须 stopPropagation，否则"点一下组名"会被
//     画布当成开始拖动 / 框选。
//
// 几何：组头贴在组框上方（`transform: translateY(-100%)`），所有尺寸都按 `--wb-k`
// 反缩放 —— 画布缩到 k≈0.33 时组名与按钮仍是 11px 屏幕像素而不是 4px 世界像素
// （与缩放手柄同一条纪律，P0-E 的观察里"节点胶囊在 33% 只有 4px"就是没反缩放）。
//
// 遮挡（I8）：组头标 `data-board-occluder="1"` —— 原生 live 视图是独立窗口，压在所有
// DOM 之上；组头若与它相交，必须让 live 视图让位，而不是被永久盖住。

import { useEffect, useRef, useState } from 'react'
import { useT } from '../../i18n'
import type { VariantGroup } from '../../lib/board'
import { groupTitleText, VARIANT_TITLE_MAX } from '../../lib/variantGroup'
import { useBoardStore } from '../../store/useBoardStore'

/** 双击组名后的就地输入：Enter/失焦提交、Esc 取消（与边标签编辑器同一条纪律）。 */
function GroupNameInput({
  value,
  placeholder,
  ariaLabel,
  onCommit,
  onCancel,
}: {
  value: string
  placeholder: string
  ariaLabel: string
  onCommit: (value: string) => void
  onCancel: () => void
}) {
  const [draft, setDraft] = useState(value)
  const ref = useRef<HTMLInputElement>(null)
  // `done` ref 防止「Esc → blur → 又提交一次」：Esc 之后 blur 还会照常触发。
  const done = useRef(false)

  useEffect(() => {
    const el = ref.current
    if (!el) return
    el.focus()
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
      className="board-group-name-input"
      data-board-group-name-input="1"
      value={draft}
      maxLength={VARIANT_TITLE_MAX}
      spellCheck={false}
      aria-label={ariaLabel}
      placeholder={placeholder}
      onPointerDown={(e) => e.stopPropagation()}
      onDoubleClick={(e) => e.stopPropagation()}
      onChange={(e) => setDraft(e.target.value)}
      onBlur={commit}
      onKeyDown={(e) => {
        // 画布在 window 上监听 Esc/Delete/方向键：输入框里的键一个都不许漏出去。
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

export default function GroupHead({
  group,
  left,
  top,
  compareActive = false,
  grid = null,
}: {
  group: VariantGroup
  /** 世界坐标（组框左上角）。组头自己靠 translateY(-100%) 贴到框上方。 */
  left: number
  top: number
  /** 对比模式下当前组：非当前组的组头由 CSS 降到 30%（P2-A）。 */
  compareActive?: boolean
  /**
   * matrix 组的网格（列 × 行，P2-B）。非矩阵组或坏数据传 null = 不显示。
   *
   * 由 BoardCanvas 算（它已经有 board + matrixGrid），组头自己不订阅 store：
   * 组头是画布上最常重渲染的组件之一，多一条订阅只是多一次无意义的整树通知。
   */
  grid?: { cols: number; rows: number } | null
}) {
  const t = useT()
  const [editing, setEditing] = useState(false)
  const title = groupTitleText(group, t(`cv.variant.title.${group.axis}`))
  const members = group.members.length
  const stop = (e: React.PointerEvent | React.MouseEvent): void => e.stopPropagation()

  const arrange = (): void => { useBoardStore.getState().arrangeGroup(group.id) }
  const dissolve = (): void => { useBoardStore.getState().dissolveGroup(group.id) }

  return (
    <div
      className="board-group-head"
      data-board-group-id={group.id}
      data-board-group-axis={group.axis}
      data-board-group-mode={group.layout.mode}
      {...(compareActive ? { 'data-board-group-active': '1' } : {})}
      // 与 live 视图相交时让它让位（I8）；组头永远有内容，量不出矩形的情况不该出现。
      data-board-occluder="1"
      style={{ left, top }}
      onPointerDown={stop}
      onDoubleClick={(e) => e.stopPropagation()}
    >
      {editing ? (
        <GroupNameInput
          value={group.title ?? ''}
          placeholder={t('cv.variant.namePlaceholder')}
          ariaLabel={t('cv.variant.nameAria')}
          onCommit={(v) => {
            useBoardStore.getState().renameGroup(group.id, v)
            setEditing(false)
          }}
          onCancel={() => setEditing(false)}
        />
      ) : (
        <button
          type="button"
          className="board-group-title"
          data-board-group-title={group.id}
          title={`${title} · ${t('cv.variant.selectAll')}`}
          aria-label={t('cv.variant.headAria').replace('{title}', title).replace('{n}', String(members))}
          onClick={(e) => {
            e.stopPropagation()
            // 单击组名 = 选中整组：用户点组头多半是想对整组做点什么（整理/解散/对比）。
            useBoardStore.getState().setSelection([...group.members])
          }}
          onDoubleClick={(e) => {
            e.stopPropagation()
            setEditing(true)
          }}
        >
          {title}
        </button>
      )}
      <span className="board-group-count" data-board-group-count={members}>
        {t('cv.variant.members').replace('{n}', String(members))}
      </span>
      {/* 矩阵组多一个网格标签（`4 列 × 2 行`）：一眼能看出"几列断点、几个风格"，
          不必数卡片。`data-board-group-grid="4x2"` 是 e2e 的稳定钩子。 */}
      {grid ? (
        <span
          className="board-group-grid"
          data-board-group-grid={`${grid.cols}x${grid.rows}`}
          title={t('cv.matrix.grid').replace('{c}', String(grid.cols)).replace('{r}', String(grid.rows))}
        >
          {t('cv.matrix.grid').replace('{c}', String(grid.cols)).replace('{r}', String(grid.rows))}
        </span>
      ) : null}
      <button
        type="button"
        className="board-group-btn"
        data-board-group-arrange="1"
        title={t('cv.variant.arrangeHint')}
        onClick={(e) => {
          e.stopPropagation()
          arrange()
        }}
      >
        {t('cv.variant.arrange')}
      </button>
      <button
        type="button"
        className="board-group-btn"
        data-board-group-dissolve="1"
        title={t('cv.variant.dissolveHint')}
        onClick={(e) => {
          e.stopPropagation()
          dissolve()
        }}
      >
        {t('cv.variant.dissolve')}
      </button>
    </div>
  )
}
