// 画布切换器（多画布 MVP）：顶栏左侧「当前画布 ▾」。
//
// 一块画布 = 一个 Board 产物。这里只做三件事：
//   ① 显示**当前**画布名（Board 文档标题 → 产物标题 → 未命名画布；顶栏改的是文档标题）；
//   ② 列出当前工作区的全部 Board 产物，点一个就切过去（当前项点了只关菜单，不重开）；
//   ③ 「新建空白画布」。
//
// **列表来源必须是切换器自己的一次请求**（`{workspace, type:'board', limit:200}`），
// 不能读 `artifacts.items`：那份是产物页按 q/type **服务端过滤**后的结果，用户把类型
// 筛成 HTML 之后，切换器连当前画布都看不到（P1 验收缺陷）。失败才回退到那份列表。
//
// 为什么切换要走 lib/boardCreate.openCanvas 而不是直接 openArtifactTab：Board store
// 只有一份文档状态，切走之前必须把当前板的未保存修改落盘（否则静默丢编辑）。
//
// 交互与顶栏其它菜单（模板 / 导出）同一套：`.board-menu*` 视觉、useMenuKeys 键盘语义、
// useOverlayOpen 让画布不抢键。区别只有定位 —— 它挂在顶栏**左侧**，菜单左对齐按钮。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import { getTransport } from '../../transport'
import type { ArtifactListItem } from '../../transport/types'
import { canvasLabel, createCanvas, openCanvas, resolveCanvasList } from '../../lib/boardCreate'
import { useOverlayOpen } from '../../lib/boardOverlay'
import { useMenuKeys } from './useMenuKeys'
import { ChevronDownIcon, GridIcon } from '../whiteboard/icons'

export default function BoardCanvasSwitcher() {
  const t = useT()
  // 只订阅**引用稳定**的 items，过滤在 useMemo 里做：选择器里 filter 每次返回新数组，
  // useSyncExternalStore 会把它当成"状态变了"而无限重渲（RightPanel 的 NO_ARTIFACT_ITEMS
  // 是同一个坑的另一半）。
  const items = useAppStore((s) => s.artifacts.items)
  const workspace = useAppStore((s) => s.workspace ?? '')
  const pageReadonly = useAppStore((s) => s.artifacts.readonly)
  const currentId = useBoardStore((s) => s.source?.artifactId ?? '')
  const docTitle = useBoardStore((s) => s.board.title)
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  // 自己拉的 Board 列表：null = 还没成功拉过（或拉失败）→ 回退到产物页列表。
  const [ownBoards, setOwnBoards] = useState<ArtifactListItem[] | null>(null)
  // 只读状态以**这次请求**为准（产物页没打开过时 store 里还是默认 false）。
  const [ownReadonly, setOwnReadonly] = useState<boolean | null>(null)
  const reqSeq = useRef(0)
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

  // 切换器自己的 Board 列表：不受产物页筛选影响（见文件头）。
  //   · mount / 换工作区：拉一次（重启后直接回到 Board 也能看到其它画布）；
  //   · currentId 变化：新建画布后立刻能看到"第二块板"，切板后当前项标记也对；
  //   · 菜单打开：拿改名后的标题（产物页改名不一定重排 Board 列表）。
  // 请求序号丢弃迟到回包：切工作区/连点两次时，旧响应不能覆盖新列表。
  const loadBoards = useCallback(async (): Promise<void> => {
    const ws = useAppStore.getState().workspace ?? ''
    const seq = ++reqSeq.current
    if (!ws) {
      setOwnBoards([])
      setOwnReadonly(null)
      return
    }
    try {
      const r = await getTransport().artifactList({ workspace: ws, type: 'board', limit: 200 })
      if (seq !== reqSeq.current) return
      if (!r.ok) {
        // 拉失败 → 回退到产物页那份（可能被筛过，但总比空白菜单好）。
        setOwnBoards(null)
        setOwnReadonly(null)
        return
      }
      setOwnBoards(r.items ?? [])
      setOwnReadonly(r.readonly === true)
    } catch {
      if (seq !== reqSeq.current) return
      setOwnBoards(null)
      setOwnReadonly(null)
    }
  }, [])

  useEffect(() => {
    void loadBoards()
  }, [loadBoards, workspace, currentId])

  useEffect(() => {
    if (open) void loadBoards()
  }, [open, loadBoards])

  const boards = useMemo(() => resolveCanvasList(ownBoards, items), [ownBoards, items])
  // 只读闸：这次请求说了算；还没拉到就沿用产物页的状态（同一工作区的同一个事实）。
  const readonly = ownReadonly ?? pageReadonly
  const current = boards.find((b) => b.id === currentId)
  // 当前画布优先用**文档标题**（顶栏改的就是它；产物标题不会跟着变），其它画布用产物标题。
  // 判定在 lib/boardCreate.canvasLabel（有 Node 测试钉着顺序与空值回退）。
  const titleOf = (b: { id: string; title?: string }): string =>
    canvasLabel({
      current: b.id === currentId,
      docTitle,
      artifactTitle: b.title,
      fallback: t('bd.canvas.untitled'),
    })
  const label = canvasLabel({
    current: true,
    docTitle,
    artifactTitle: current?.title,
    fallback: t('bd.canvas.untitled'),
  })

  const pick = (id: string): void => {
    setOpen(false)
    // 点当前项 = 无操作（不是"重新打开"：那会白白重载一次文档）。
    if (id === currentId) return
    void openCanvas(id)
  }

  const create = async (): Promise<void> => {
    // 只读工作区里新建一定会吃 READONLY toast：按钮直接禁用（与产物页同一口径）。
    if (busy || readonly) return
    setOpen(false)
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
          data-board-occluder="1"
          role="menu"
          aria-label={t('bd.canvas.switch')}
          data-board-canvas-menu="1"
          onKeyDown={keys.onKeyDown}
        >
          {boards.length === 0 ? (
            <div className="board-menu-desc board-canvas-empty">{t('bd.canvas.empty')}</div>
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
                <span className="board-canvas-item-label">{titleOf(b)}</span>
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
            disabled={readonly || busy}
            onClick={() => void create()}
          >
            <span className="board-canvas-item-label">{t('bd.canvas.newBlank')}</span>
          </button>
        </div>
      )}
    </div>
  )
}
