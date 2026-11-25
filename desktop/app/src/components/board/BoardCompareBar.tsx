// 对比条（P2-A，计划 §3.2.3 / §3.6.3 / §5.4-3）。
//
// 位置与遮挡：绝对定位在**画布根**里（不在世界层：平移/缩放时条不动），顶部居中。
// 顶部留白 COMPARE_TOP（lib/variantCompare.ts）与它对齐 —— 成员不会钻到条下面。
// `data-board-occluder="1"`：原生 live 视图若与它相交必须让位（I8）。不登记 overlay
// 计数：它不是浮层，Esc 由画布统一按 §3.6.3 的层级处理（对比在 design/live 之后）。
//
// 数据纪律：组件不写文档。设基准 / 淘汰各是一次 store action（一次 commitBoard），
// 退出对比只恢复视口、不碰 board —— 任何一条都不该在这里直接改对象。

import { useEffect, useRef } from 'react'
import { useT } from '../../i18n'
import { useBoardStore } from '../../store/useBoardStore'
import { useAppStore } from '../../store/useAppStore'
import { findGroup, groupTitleText } from '../../lib/variantGroup'
import { compareBaseMember, compareMemberLabel, compareMembers } from '../../lib/variantCompare'

/** 对比条里的操作目标：当前 hover 优先，其次"选区里恰好一个成员"（点击 chip 之后）。 */
function targetIdOf(compare: { hoverNodeId?: string } | null, selection: string[], memberIds: Set<string>): string {
  if (compare?.hoverNodeId && memberIds.has(compare.hoverNodeId)) return compare.hoverNodeId
  if (selection.length === 1 && memberIds.has(selection[0])) return selection[0]
  return ''
}

export default function BoardCompareBar() {
  const t = useT()
  const compare = useBoardStore((s) => s.compare)
  // 没有对比时不订阅 board：否则拖动一下组外节点也会让（隐藏的）条重渲一次。
  const board = useBoardStore((s) => (s.compare ? s.board : null))
  const selection = useBoardStore((s) => (s.compare ? s.selection : null))
  /** chip 的 DOM 引用：←/→ 移动 roving 焦点时要直接 focus 下一个按钮。 */
  const chipRefs = useRef(new Map<string, HTMLButtonElement | null>())

  const group = compare && board ? findGroup(board, compare.groupId) : undefined
  const missing = !!compare && !!board && !group
  // 组被删/被解散（含"最后一个成员被淘汰"）：对比语境不存在了。**不恢复视口** ——
  // 用户删的是节点，画布不该跟着跳回一个他早已看不见的位置。
  useEffect(() => {
    if (missing) useBoardStore.getState().exitCompare({ restore: false })
  }, [missing])

  if (!compare || !board || !group) return null

  const members = compareMembers(board, compare.groupId)
  const memberIds = new Set(members.map((n) => n.id))
  const base = compareBaseMember(board, group)
  const target = targetIdOf(compare, selection ?? [], memberIds)
  const st = useBoardStore.getState()

  /**
   * 键盘（P2-5）：←/→ 移动成员（焦点与**选中**一起走，画布上同步高亮），
   * Enter = 把当前成员设为基准（一次 commitBoard，一条历史），Home/End 跳首尾。
   *
   * 为什么 ←/→ 要 stopPropagation：画布的 window keydown 把方向键当"微移选中节点"，
   * 焦点停在 chip 上按一下 → 1px 挪了卡片，屏幕上完全看不出发生了什么。
   *
   * 为什么不接管 Esc：退出对比的层级（live → 对比 → 拉线/框选 → 选区）是画布统一的，
   * 对比条只是一层 UI，自己吃掉 Esc 会把这个层级劈成两半。
   */
  const focusMember = (id: string): void => {
    useBoardStore.getState().select(id)
    chipRefs.current.get(id)?.focus()
  }
  const stepMember = (fromId: string, dir: 1 | -1): void => {
    const at = members.findIndex((n) => n.id === fromId)
    if (at < 0 || !members.length) return
    const next = members[Math.min(members.length - 1, Math.max(0, at + dir))]
    if (next) focusMember(next.id)
  }
  const onChipKeyDown = (id: string) => (e: React.KeyboardEvent<HTMLButtonElement>): void => {
    if (e.metaKey || e.ctrlKey || e.altKey) return
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      e.preventDefault()
      e.stopPropagation()
      stepMember(id, e.key === 'ArrowRight' ? 1 : -1)
      return
    }
    if (e.key === 'Home' || e.key === 'End') {
      e.preventDefault()
      e.stopPropagation()
      const edge = e.key === 'Home' ? members[0] : members[members.length - 1]
      if (edge) focusMember(edge.id)
      return
    }
    if (e.key === 'Enter') {
      // 别让 Enter 落到 button 的默认 click 上：那会退回"只是选中"。
      e.preventDefault()
      e.stopPropagation()
      if (!useBoardStore.getState().setCompareBase(id)) {
        useAppStore.getState().showToast(t('cv.compare.err.unknown'), 'error')
      }
    }
  }

  return (
    <div
      className="board-compare-bar"
      data-board-compare-bar="1"
      data-board-compare-group={compare.groupId}
      data-board-occluder="1"
      role="toolbar"
      aria-label={t('cv.compare.barAria')}
      // 条本身吃指针（chip/按钮），条以外的画布照旧可点 —— 整条不给 pointer-events:none，
      // 只让内部空白处不接收事件就够（下面 .board-compare-bar 的 gap 区不拦）。
      onPointerDown={(e) => {
        // 点条不能变成"开始拖画布/框选"：画布的 pointerdown 在捕获阶段，这里只能
        // 阻止冒泡到画布自己的处理（React 合成事件同一棵树内 stopPropagation 有效）。
        e.stopPropagation()
      }}
    >
      <span className="board-compare-title" data-board-compare-title={compare.groupId}>
        {groupTitleText(group, t(`cv.variant.title.${group.axis}`))}
        <span className="board-compare-count">
          {t('cv.compare.members').replace('{n}', String(members.length))}
        </span>
      </span>
      <div
        className="board-compare-chips"
        role="group"
        aria-label={t('cv.compare.barAria')}
        title={t('cv.compare.chipsHint')}
      >
        {members.map((n) => {
          const label = compareMemberLabel(n, t('cv.compare.node'))
          const pressed = (selection ?? []).includes(n.id)
          const isBase = base?.id === n.id
          const hovered = compare.hoverNodeId === n.id
          return (
            <button
              key={n.id}
              type="button"
              className={`board-compare-chip${pressed ? ' is-selected' : ''}${hovered ? ' is-hover' : ''}${isBase ? ' is-base' : ''}`}
              data-board-compare-member={n.id}
              data-board-compare-chip-base={isBase ? '1' : undefined}
              ref={(el) => {
                if (el) chipRefs.current.set(n.id, el)
                else chipRefs.current.delete(n.id)
              }}
              // aria-pressed = 选中态（点 chip 选中节点）；aria-current = 基准（组内唯一）。
              aria-pressed={pressed}
              {...(isBase ? { 'aria-current': true as const } : {})}
              aria-keyshortcuts="ArrowLeft ArrowRight Home End Enter"
              title={`${t('cv.compare.memberHint')} · ${t('cv.compare.baseKbdHint')}`}
              onMouseEnter={() => st.setCompareHover(n.id)}
              onMouseLeave={() => st.setCompareHover(null)}
              onFocus={() => st.setCompareHover(n.id)}
              onBlur={() => st.setCompareHover(null)}
              onKeyDown={onChipKeyDown(n.id)}
              onClick={() => useBoardStore.getState().select(n.id)}
            >
              <span className="board-compare-chip-text">{label}</span>
              {isBase ? (
                <span className="board-compare-base-mark">{t('cv.compare.base')}</span>
              ) : null}
            </button>
          )
        })}
      </div>
      <div className="board-compare-actions">
        <button
          type="button"
          className="board-compare-btn"
          data-board-compare-base="1"
          disabled={!target}
          title={t('cv.compare.setBaseHint')}
          onClick={() => {
            if (!target) return
            const ok = useBoardStore.getState().setCompareBase(target)
            if (!ok) useAppStore.getState().showToast(t('cv.compare.err.unknown'), 'error')
          }}
        >
          {t('cv.compare.setBase')}
        </button>
        <button
          type="button"
          className="board-compare-btn is-danger"
          data-board-compare-eliminate="1"
          disabled={!target}
          title={target ? t('cv.compare.eliminateHint') : t('cv.compare.noSelectionHint')}
          onClick={() => {
            if (!target) return
            const ok = useBoardStore.getState().eliminateCompareMember(target)
            if (!ok) useAppStore.getState().showToast(t('cv.compare.err.unknown'), 'error')
          }}
        >
          {t('cv.compare.eliminate')}
        </button>
        <button
          type="button"
          className="board-compare-btn is-exit"
          data-board-compare-exit="1"
          title={t('cv.compare.exitHint')}
          onClick={() => useBoardStore.getState().exitCompare()}
        >
          {t('cv.compare.exit')}
        </button>
      </div>
    </div>
  )
}
