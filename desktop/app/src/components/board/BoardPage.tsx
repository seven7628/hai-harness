// Board 页面壳：顶栏（标题 / Only you / 撤销重做 / 新增 / 适配 / 关闭）+ 画布 + 右下缩放。
//
// 整块替换右栏内容（与白板同一种「整页形态」，不是新标签）—— 规格 §8 的结论对 Board
// 同样成立：标签持久化不该因为一块画布多出一行。
import { useEffect, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import { screenToWorld, ZOOM_STEPS } from '../../lib/whiteboard'
import BoardCanvas from './BoardCanvas'
import { ChevronDownIcon, CloseIcon, FitIcon, GridIcon, LockIcon, PlusIcon, RedoIcon, UndoIcon } from '../whiteboard/icons'
import '../whiteboard/whiteboard.css'
import './board.css'

function ZoomControl() {
  const t = useT()
  const k = useBoardStore((s) => s.viewport.k)
  const [open, setOpen] = useState(false)
  const wrapRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent): void => {
      if (wrapRef.current?.contains(e.target as Node)) return
      setOpen(false)
    }
    window.addEventListener('pointerdown', onDown, true)
    return () => window.removeEventListener('pointerdown', onDown, true)
  }, [open])

  const pct = Math.round(k * 100)

  return (
    <div className="wb-zoom-wrap" ref={wrapRef}>
      <button
        type="button"
        className="wb-zoom board-zoom"
        title={t('bd.zoom')}
        aria-label={t('bd.zoom')}
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        {pct}%
        <ChevronDownIcon size={12} />
      </button>
      {open && (
        <div className="wb-zoom-menu" role="menu">
          <button
            type="button"
            className="wb-zoom-item"
            role="menuitem"
            onClick={() => { useBoardStore.getState().fitToView(); setOpen(false) }}
          >
            {t('bd.fit')}
          </button>
          <button
            type="button"
            className={`wb-zoom-item${pct === 100 ? ' on' : ''}`}
            role="menuitem"
            onClick={() => { useBoardStore.getState().zoomTo(1); setOpen(false) }}
          >
            100%
          </button>
          <div className="wb-menu-sep" />
          {ZOOM_STEPS.map((step) => (
            <button
              key={step}
              type="button"
              className={`wb-zoom-item${Math.abs(step - k) < 0.005 ? ' on' : ''}`}
              role="menuitem"
              onClick={() => { useBoardStore.getState().zoomTo(step); setOpen(false) }}
            >
              {Math.round(step * 100)}%
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

export default function BoardPage() {
  const t = useT()
  const board = useBoardStore((s) => s.board)
  const source = useBoardStore((s) => s.source)
  const canUndo = useBoardStore((s) => s.past.length > 0)
  const canRedo = useBoardStore((s) => s.future.length > 0)
  const loading = useBoardStore((s) => s.loading)
  const error = useBoardStore((s) => s.error)
  const conflict = useBoardStore((s) => s.conflict)
  const note = useBoardStore((s) => s.note)
  const ready = useBoardStore((s) => s.ready)

  // 标题只是**文档标题**：改名属于编辑，留给 Phase 3（这里不做假的可点输入框）。
  const title = board.title.trim() || source?.title?.trim() || t('bd.title')

  const close = (): void => {
    useBoardStore.getState().closeBoard()
    useAppStore.getState().setRightMaximized(false)
  }

  const addCard = (): void => {
    const st = useBoardStore.getState()
    const at = st.size.w > 40
      ? screenToWorld(st.viewport, { x: st.size.w / 2, y: st.size.h / 2 })
      : { x: 320, y: 260 }
    st.addCard(at)
  }

  return (
    <div className="wb-page board-page" data-board="1">
      <header className="wb-topbar">
        <div className="wb-topbar-left">
          <span className="wb-doc-glyph" aria-hidden="true"><GridIcon size={15} /></span>
          <span className="board-title" data-board-title={title}>{title}</span>
          <span className="wb-only-you">
            <LockIcon size={10} />
            {t('bd.onlyYou')}
          </span>
        </div>

        <div className="wb-topbar-actions board-topbar-actions">
          <button
            type="button"
            className="wb-ico-btn"
            title={t('bd.undo')}
            aria-label={t('bd.undo')}
            disabled={!canUndo}
            onClick={() => useBoardStore.getState().undo()}
          >
            <UndoIcon size={15} />
          </button>
          <button
            type="button"
            className="wb-ico-btn"
            title={t('bd.redo')}
            aria-label={t('bd.redo')}
            disabled={!canRedo}
            onClick={() => useBoardStore.getState().redo()}
          >
            <RedoIcon size={15} />
          </button>
          <span className="wb-vsep" aria-hidden="true" />
          <button
            type="button"
            className="wb-ico-btn"
            title={t('bd.add')}
            aria-label={t('bd.add')}
            disabled={!ready}
            onClick={addCard}
          >
            <PlusIcon size={16} />
          </button>
          <button
            type="button"
            className="wb-ico-btn"
            title={t('bd.fit')}
            aria-label={t('bd.fit')}
            onClick={() => useBoardStore.getState().fitToView()}
          >
            <FitIcon size={15} />
          </button>
          <span className="wb-vsep" aria-hidden="true" />
          <button
            type="button"
            className="wb-ico-btn"
            title={t('bd.close')}
            aria-label={t('bd.close')}
            data-board-close="1"
            onClick={close}
          >
            <CloseIcon size={15} />
          </button>
        </div>
      </header>

      <div className="wb-stage">
        <BoardCanvas />
        {loading && <div className="wb-status" role="status">{t('bd.loading')}</div>}
        {conflict ? (
          // 冲突不自动重载（那会静默丢编辑）：给一个显式出口，点之前本地修改一直在。
          <div className="wb-status is-error" role="alert">
            <span>{error || t('bd.conflictUnknown')}</span>
            <button
              type="button"
              className="wb-status-act"
              onClick={() => void useBoardStore.getState().resolveConflict()}
            >
              {t('bd.conflictReload')}
            </button>
          </div>
        ) : error ? (
          <div className="wb-status is-error" role="alert">{error}</div>
        ) : note ? (
          <div className="wb-status" role="status">{note}</div>
        ) : null}
        <ZoomControl />
      </div>
    </div>
  )
}
