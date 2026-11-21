// ArtifactBoardSwitcher.tsx —— 设计产物的**画板切换器**（D3-A Slice 6a）。
//
// 位置：产物工具条里、版本号之后（WebTab 渲染）。只在 `design.capability.boards` 有 2 块
// 以上画板时出现；1 块板退化成静态 chip（点开只有一项的菜单是噪音），0 块板什么都不画。
//
// 为什么是"浮层"而不是内联展开：工具条高度是固定的（`.artifact-toolbar` 44px），
// 内联展开会把 `.browser-shot` 往下推 —— 原生视图的 rect 是**外部**状态，一次推挤
// 就跟着重排，菜单开合会让预览画面抖一下。浮层不动布局。
//
// 为什么浮层要 portal 到 body：工具条在右栏里，祖先有 `overflow` 与原生视图的层叠；
// portal + `position: fixed` 才能保证不被裁切（原生视图恒合成在 DOM 之上，所以打开
// 期间由 WebTab 先把视图隐藏 —— 见 onOpenChange 的调用方）。
//
// 交互纪律：
//   · 切换**不新建标签**：身份仍是 `artifact:<id>[@vN]`，只是让同一个视图换 URL；
//   · 切换在途显示 spinner 并禁用重复点击（两次快速点击会开两次预览请求）；
//   · 属性面板有未应用草稿 / 正在应用 → **禁用并说明原因**（title），不吞用户输入；
//   · 键盘：↑↓ 移动、Home/End 首尾、Enter/Space 选中、Esc 关闭并回焦、Tab 关闭。
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useT } from '../i18n'
import { boardLabel, boardSelectionOf, boardSwitcherMode, entryLabel, placeBoardPopover } from '../lib/artifactBoards'
import { artifactIdOfSrc } from '../lib/artifactTab'
import { useAppStore } from '../store/useAppStore'
import type { ArtifactBoard } from '../transport/types'

/** 浮层宽度（与 index.css 的 `.at-board-pop` 保持一致；定位要提前知道宽度才能夹边）。 */
const POP_W = 248

export function ArtifactBoardSwitcher({
  srcPath,
  onOpenChange,
}: {
  srcPath: string
  /** 浮层开合（WebTab 用它隐藏原生视图：视图恒在 DOM 之上，不隐藏会盖住菜单）。 */
  onOpenChange?: (open: boolean) => void
}) {
  const t = useT()
  const boards = useAppStore((s) => s.artifactDesign[srcPath]?.capability.boards)
  const boardId = useAppStore((s) => s.artifactDesign[srcPath]?.capability.board ?? '')
  const entry = useAppStore((s) => s.artifactViewMeta[srcPath]?.entry ?? '')
  const busy = useAppStore((s) => s.artifactDesignBusy[srcPath] === true)
  const dirtyCount = useAppStore((s) => s.artifactDesignDirty[srcPath] ?? 0)
  const openArtifactTab = useAppStore((s) => s.openArtifactTab)
  const [open, setOpen] = useState(false)
  const [switching, setSwitching] = useState(false)
  const [pending, setPending] = useState<ArtifactBoard | null>(null)
  const [activeIdx, setActiveIdx] = useState(0)
  const [pos, setPos] = useState<{ placement: 'down' | 'up'; left: number; top: number; maxHeight: number } | null>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const popRef = useRef<HTMLDivElement>(null)
  const itemRefs = useRef<(HTMLButtonElement | null)[]>([])
  const listId = useId()

  const list = boards ?? []
  const mode = boardSwitcherMode(list)
  const selection = boardSelectionOf(list, entry, boardId)
  const active = selection.active
  // 画板没了（记着的入口不在这份列表里）：入口文件名兜底，别显示一个空标题的按钮。
  const label = active ? boardLabel(active) : entryLabel(entry)

  // 切换受阻的原因（有值 = 禁用 + title 说明）。优先级：在途 > 未保存草稿 > 忙碌。
  //
  // 分两档是刻意的：`hardBlocked`（草稿/在途改稿）真的把按钮 disabled；
  // `switching`（预览首跳 + 导航在途）只置 aria-busy —— 按钮被 disabled 会丢焦点，
  // 而键盘用户刚按完 Enter，焦点必须留在原地（Esc/Tab 还要能继续用）。
  const hardBlocked = dirtyCount > 0 || busy
  const blocked = switching
    ? t('artifacts.board.switching')
    : dirtyCount > 0
      ? t('artifacts.board.dirty')
      : busy
        ? t('artifacts.board.busy')
        : ''

  // 开合状态外发（WebTab → 隐藏原生视图）。卸载也要复位：工具条被折叠时组件会卸载，
  // 只发 true 不发 false 会让预览画面一直黑着。
  useEffect(() => {
    onOpenChange?.(open)
  }, [open, onOpenChange])
  useEffect(() => () => onOpenChange?.(false), [onOpenChange])

  const close = useCallback((refocus = false) => {
    setOpen(false)
    setPos(null)
    if (refocus) triggerRef.current?.focus()
  }, [])

  // 打开时把键盘焦点放到当前板上（没有当前板 → 第一项）。菜单是"就地操作"，
  // 焦点留在触发钮上会让方向键落到工具条而不是列表。
  useEffect(() => {
    if (!open) return
    const idx = Math.max(0, list.findIndex((b) => b === active || b.id === active?.id))
    setActiveIdx(idx)
    const raf = requestAnimationFrame(() => itemRefs.current[idx]?.focus())
    return () => cancelAnimationFrame(raf)
    // active 的身份在打开瞬间就定了；后续 store 更新不该把焦点抢回去。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open])

  // 浮层定位：先量再画（layout effect 在 paint 之前跑，用户看不到 0,0 那一帧）。
  // 依赖 list.length：菜单项数量变了高度就变了，向上翻/夹边的判定要重算。
  useLayoutEffect(() => {
    if (!open) return
    const measure = () => {
      const btn = triggerRef.current
      const pop = popRef.current
      if (!btn || !pop) return
      const a = btn.getBoundingClientRect()
      const r = pop.getBoundingClientRect()
      setPos(placeBoardPopover(
        { left: a.left, top: a.top, right: a.right, bottom: a.bottom },
        { width: Math.max(POP_W, r.width), height: r.height },
        { width: window.innerWidth, height: window.innerHeight },
      ))
    }
    measure()
    // 窗口尺寸变化 / 祖先滚动（右栏可以滚）→ 重新贴回锚点，而不是关掉菜单：
    // 用户滚一下就把菜单弄没，比菜单跟着动更像 bug。
    const onScroll = (e: Event) => {
      if (popRef.current && e.target instanceof Node && popRef.current.contains(e.target)) return
      measure()
    }
    window.addEventListener('resize', measure)
    window.addEventListener('scroll', onScroll, true)
    return () => {
      window.removeEventListener('resize', measure)
      window.removeEventListener('scroll', onScroll, true)
    }
  }, [open, list.length])

  // 外部点击关闭（capture：右栏自己有 pointerdown 处理，冒泡阶段可能被 stopPropagation）。
  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent) => {
      const target = e.target instanceof Node ? e.target : null
      if (!target) return
      if (popRef.current?.contains(target) || triggerRef.current?.contains(target)) return
      close()
    }
    document.addEventListener('pointerdown', onDown, true)
    return () => document.removeEventListener('pointerdown', onDown, true)
  }, [open, close])

  // 草稿变脏 / 改稿在途：菜单里已经没有可执行项了，直接收起来（留一个点不动的菜单
  // 比关闭更让人困惑）。
  useEffect(() => {
    if (hardBlocked && open) close()
  }, [hardBlocked, open, close])

  // 画板列表在菜单打开期间缩到 1 块（发布/重载换了版本）：菜单会被卸载成静态 chip，
  // 但 `open` 还留着 true —— WebTab 会一直隐藏原生视图，看起来像预览黑了。
  useEffect(() => {
    if (mode !== 'menu' && open) {
      setOpen(false)
      setPos(null)
    }
  }, [mode, open])

  if (!srcPath || mode === 'none') return null

  const select = async (board: ArtifactBoard) => {
    if (blocked) return
    const art = artifactIdOfSrc(srcPath)
    if (!art) return
    // 已经是这块板：只关菜单，不白跑一次预览请求（导航到同一条 URL 会重载页面，
    // 用户的设计选区就白丢了）。
    if (active && active.id === board.id && !selection.missing) {
      close(true)
      return
    }
    close(true)
    setPending(board)
    setSwitching(true)
    const title = useAppStore.getState().artifactViewMeta[srcPath]?.title ?? ''
    try {
      await openArtifactTab(art.id, {
        ...(art.version ? { version: art.version } : {}),
        ...(title ? { title } : {}),
        entry: board.entry,
      })
      // 失败文案由 openArtifactTab 弹（VERSION_GONE / 宿主错误都已分档），这里不重复。
    } finally {
      setSwitching(false)
      setPending(null)
    }
  }

  const onTriggerKey = (e: React.KeyboardEvent<HTMLButtonElement>) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      if (!open) setOpen(true)
    }
  }

  const onPopKey = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key === 'Escape') {
      e.preventDefault()
      e.stopPropagation()
      close(true)
      return
    }
    if (e.key === 'Tab') {
      // Tab 不困住焦点：菜单只是快捷操作，用户想顺着工具条走下去是合理的。
      close()
      return
    }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Home' || e.key === 'End') {
      e.preventDefault()
      const n = list.length
      if (!n) return
      let next: number
      if (e.key === 'Home') next = 0
      else if (e.key === 'End') next = n - 1
      else if (e.key === 'ArrowDown') next = (activeIdx + 1) % n
      else next = (activeIdx - 1 + n) % n
      setActiveIdx(next)
      itemRefs.current[next]?.focus()
      return
    }
    if (e.key === 'Enter' || e.key === ' ') {
      const board = list[activeIdx]
      if (!board) return
      e.preventDefault()
      void select(board)
    }
  }

  const title = blocked
    ? blocked
    : t('artifacts.board.switchHint').replace('{board}', label || t('artifacts.board.default'))

  // 单板：静态 chip。用 span 而不是 disabled button —— 没有可点的东西就不该占 Tab 位。
  if (mode === 'chip') {
    const only = list[0]
    return (
      <span className="at-boards at-board-chip" title={t('artifacts.board.single').replace('{board}', boardLabel(only))}>
        <span className="at-boards-label">{boardLabel(only)}</span>
      </span>
    )
  }

  return (
    <>
      <button
        ref={triggerRef}
        type="button"
        className={`at-boards${open ? ' open' : ''}${hardBlocked ? ' blocked' : ''}`}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? listId : undefined}
        aria-busy={switching || undefined}
        aria-label={t('artifacts.board.switchAria').replace('{board}', label || t('artifacts.board.default'))}
        title={title}
        disabled={hardBlocked}
        onClick={() => {
          if (switching) return
          if (open) close()
          else setOpen(true)
        }}
        onKeyDown={onTriggerKey}
        data-at-boards=""
      >
        {switching ? <span className="at-boards-spin" aria-hidden="true" /> : null}
        <span className="at-boards-label">
          {(pending ? boardLabel(pending) : label) || t('artifacts.board.default')}
        </span>
        {/* 紧凑档位（工具条 < 374px，见 index.css 的 @container art-toolbar）：
            名字放不下时用「N 板」代替，而不是留一个只剩数字的哑谜。 */}
        <span className="at-boards-compact">{t('artifacts.board.compact').replace('{n}', String(list.length))}</span>
        <span className="at-boards-count" title={t('artifacts.board.count').replace('{n}', String(list.length))}>
          {list.length}
        </span>
        <svg className="at-boards-chev" viewBox="0 0 16 16" width="11" height="11" aria-hidden="true">
          <path d="m4 6 4 4 4-4" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      </button>
      {open
        ? createPortal(
            <div
              ref={popRef}
              id={listId}
              className={`at-board-pop${pos ? ` ${pos.placement}` : ''}`}
              role="menu"
              aria-label={t('artifacts.board.menu')}
              tabIndex={-1}
              onKeyDown={onPopKey}
              style={pos
                ? { left: pos.left, top: pos.top, maxHeight: pos.maxHeight }
                // 第一帧（还没量）先藏起来，避免出现在左上角再跳过去。
                : { left: 0, top: 0, visibility: 'hidden' }}
            >
              <div className="at-board-pop-head">
                <span>{t('artifacts.board.menu')}</span>
                <span className="at-board-pop-count">{t('artifacts.board.count').replace('{n}', String(list.length))}</span>
              </div>
              {list.map((b, i) => {
                const isActive = !!active && b.id === active.id
                return (
                  <button
                    key={b.id}
                    ref={(el) => { itemRefs.current[i] = el }}
                    type="button"
                    role="menuitemradio"
                    aria-checked={isActive}
                    tabIndex={i === activeIdx ? 0 : -1}
                    className={`at-board-item${isActive ? ' on' : ''}`}
                    title={b.entry}
                    onClick={() => void select(b)}
                    onMouseEnter={() => setActiveIdx(i)}
                  >
                    <span className="at-board-item-check" aria-hidden="true">
                      {isActive ? (
                        <svg viewBox="0 0 16 16" width="12" height="12">
                          <path d="m3.5 8.5 3 3 6-6.5" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
                        </svg>
                      ) : null}
                    </span>
                    <span className="at-board-item-label">{boardLabel(b)}</span>
                    {b.size ? <span className="at-board-item-size mono">{b.size.w}×{b.size.h}</span> : null}
                  </button>
                )
              })}
              {/* 记着的板不在这份列表里：说清楚"你在看的这块不在清单里"，而不是让勾
                  无处可落、用户以为界面坏了。切换仍然可用（列表里都是真实存在的板）。 */}
              {selection.missing && entry ? (
                <div className="at-board-pop-note" role="note">
                  {t('artifacts.board.missing').replace('{board}', entryLabel(entry))}
                </div>
              ) : null}
            </div>,
            document.body,
          )
        : null}
    </>
  )
}
