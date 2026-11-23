// 画布切换器（多画布 MVP）：顶栏左侧「当前画布 ▾」。
//
// 一块画布 = 一个 Board 产物。这里只做三件事：
//   ① 显示**当前**画布名（产物标题 → 文档标题 → 未命名画布，三级回退）；
//   ② 列出当前工作区的全部 Board 产物，点一个就切过去（当前项点了只关菜单，不重开）；
//   ③ 「新建空白画布」。
//
// 为什么切换要走 lib/boardCreate.openCanvas 而不是直接 openArtifactTab：Board store
// 只有一份文档状态，切走之前必须把当前板的未保存修改落盘（否则静默丢编辑）。
//
// 交互与顶栏其它菜单（模板 / 导出）同一套：`.board-menu*` 视觉、useMenuKeys 键盘语义、
// useOverlayOpen 让画布不抢键。区别只有定位 —— 它挂在顶栏**左侧**，菜单左对齐按钮。
import { useEffect, useMemo, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import { createCanvas, openCanvas } from '../../lib/boardCreate'
import { useOverlayOpen } from '../../lib/boardOverlay'
import { useMenuKeys } from './useMenuKeys'
import { ChevronDownIcon, GridIcon } from '../whiteboard/icons'

export default function BoardCanvasSwitcher() {
  const t = useT()
  // 只订阅**引用稳定**的 items，过滤在 useMemo 里做：选择器里 filter 每次返回新数组，
  // useSyncExternalStore 会把它当成"状态变了"而无限重渲（RightPanel 的 NO_ARTIFACT_ITEMS
  // 是同一个坑的另一半）。
  const items = useAppStore((s) => s.artifacts.items)
  const boards = useMemo(() => items.filter((a) => a.type === 'board'), [items])
  const currentId = useBoardStore((s) => s.source?.artifactId ?? '')
  const docTitle = useBoardStore((s) => s.board.title)
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const wrapRef = useRef<HTMLDivElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const btnRef = useRef<HTMLButtonElement>(null)
  // K4：菜单开着时画布不接管键盘（否则 ↑↓ 会微移节点、Esc 会先清画布选区）。
  useOverlayOpen(open)
  // K5：↑↓ 循环 / Home / End / Esc 关闭并还焦。
  const keys = useMenuKeys({ open, menuRef, onClose: () => setOpen(false), triggerRef: btnRef })

  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent): void => {
      if (wrapRef.current?.contains(e.target as Node)) return
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent): void => {
      if (e.key !== 'Escape') return
      // 捕获阶段的 Esc 先于菜单容器的 onKeyDown：关菜单 + 还焦都在这里做
      // （否则焦点掉到 body，再按 Tab 就从头开始走整页）。
      e.stopPropagation()
      setOpen(false)
      btnRef.current?.focus()
    }
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey, true)
    return () => {
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey, true)
    }
  }, [open])

  // 列表可能还没拉过（重启后直接回到 Board / 从标签恢复）：拉一次，否则菜单里只剩
  // "新建空白画布"，用户会以为其它画布丢了。不重置筛选（store 里的 q/type 原样）。
  // 只在**空列表**时补拉：有数据就不打扰（切板不该顺手重拉一整页产物）。
  useEffect(() => {
    if (useAppStore.getState().artifacts.items.length === 0) useAppStore.getState().refreshArtifacts()
  }, [])

  const current = boards.find((b) => b.id === currentId)
  // 标题三级回退：列表里的产物标题（改名后立刻跟上）→ 文档标题 → 未命名画布。
  const label = current?.title?.trim() || docTitle.trim() || t('bd.canvas.untitled')

  const pick = (id: string): void => {
    setOpen(false)
    // 点当前项 = 无操作（不是"重新打开"：那会白白重载一次文档）。
    if (id === currentId) return
    void openCanvas(id)
  }

  const create = async (): Promise<void> => {
    setOpen(false)
    if (busy) return
    setBusy(true)
    try {
      // 成功时 createCanvas 自己会打开新板；失败已经 toast 过，这里不重复。
      await createCanvas()
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="board-canvas-wrap" ref={wrapRef}>
      <button
        ref={btnRef}
        type="button"
        className="wb-share-btn board-canvas-btn"
        data-board-canvas-switcher="1"
        title={t('bd.canvas.switch')}
        aria-label={`${t('bd.canvas.switch')}：${label}`}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-busy={busy || undefined}
        disabled={busy}
        onClick={() => setOpen((v) => !v)}
        onKeyDown={(e) => {
          // 键盘用户按 ↓ 直接打开并把焦点送进菜单（与缩放菜单同一条习惯）。
          if (e.key === 'ArrowDown' && !open) {
            e.preventDefault()
            setOpen(true)
          }
        }}
      >
        <GridIcon size={13} />
        <span className="board-canvas-btn-label">{label}</span>
        <ChevronDownIcon size={12} />
      </button>
      {open && (
        <div
          ref={menuRef}
          className="board-menu board-canvas-menu"
          role="menu"
          aria-label={t('bd.canvas.switch')}
          data-board-canvas-menu="1"
          onKeyDown={keys.onKeyDown}
        >
          {boards.length === 0 ? (
            <div className="board-menu-desc board-canvas-empty">{t('bd.canvas.untitled')}</div>
          ) : (
            boards.map((b) => (
              <button
                key={b.id}
                type="button"
                role="menuitemradio"
                aria-checked={b.id === currentId}
                className={`board-menu-item board-canvas-item${b.id === currentId ? ' is-current' : ''}`}
                data-board-canvas-item={b.id}
                title={b.entry}
                onClick={() => pick(b.id)}
              >
                <span className="board-canvas-item-label">{b.title?.trim() || t('bd.canvas.untitled')}</span>
                {b.id === currentId && <span className="board-canvas-check" aria-hidden="true">✓</span>}
              </button>
            ))
          )}
          <div className="wb-menu-sep" />
          <button
            type="button"
            role="menuitem"
            className="board-menu-item board-canvas-item"
            data-board-canvas-new="1"
            title={t('bd.canvas.blank')}
            onClick={() => void create()}
          >
            <span className="board-canvas-item-label">{t('bd.canvas.newBlank')}</span>
          </button>
        </div>
      )}
    </div>
  )
}
