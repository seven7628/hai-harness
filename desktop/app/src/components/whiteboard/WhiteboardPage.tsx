// 白板页面壳：顶栏（标题 / Only you / 撤销重做 / 新增 / 适配 / 分享 / 关闭）+ 画布 + 底部工具条
// + 右下缩放 + Ask 输入条。整块替换右栏内容（不是新标签，见规格 §8）。
import { useEffect, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useWhiteboardStore } from '../../store/useWhiteboardStore'
import { copyText } from '../../lib/clipboard'
import { createCanvas } from '../../lib/boardCreate'
import { screenToWorld, ZOOM_STEPS } from '../../lib/whiteboard'
import WhiteboardCanvas from './WhiteboardCanvas'
import WhiteboardToolbar from './WhiteboardToolbar'
import WhiteboardAsk from './WhiteboardAsk'
import {
  ChevronDownIcon,
  CloseIcon,
  FitIcon,
  GridIcon,
  LockIcon,
  PlusIcon,
  RedoIcon,
  ShareIcon,
  UndoIcon,
} from './icons'
import '../toolbar.css'
import './whiteboard.css'

function ZoomControl() {
  const t = useT()
  const k = useWhiteboardStore((s) => s.viewport.k)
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
        className="wb-zoom"
        title={t('wb.zoom.label')}
        aria-label={t('wb.zoom.label')}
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
            onClick={() => { useWhiteboardStore.getState().fitToView(); setOpen(false) }}
          >
            {t('wb.fit')}
          </button>
          <button
            type="button"
            className={`wb-zoom-item${pct === 100 ? ' on' : ''}`}
            role="menuitem"
            onClick={() => { useWhiteboardStore.getState().zoomTo(1); setOpen(false) }}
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
              onClick={() => { useWhiteboardStore.getState().zoomTo(step); setOpen(false) }}
            >
              {Math.round(step * 100)}%
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

export default function WhiteboardPage() {
  const t = useT()
  const scene = useWhiteboardStore((s) => s.scene)
  const canUndo = useWhiteboardStore((s) => s.past.length > 0)
  const canRedo = useWhiteboardStore((s) => s.future.length > 0)
  const loading = useWhiteboardStore((s) => s.loading)
  const error = useWhiteboardStore((s) => s.error)
  const conflict = useWhiteboardStore((s) => s.conflict)

  const [renaming, setRenaming] = useState(false)
  const [draft, setDraft] = useState('')
  const renameRef = useRef<HTMLInputElement>(null)
  // 只读工作区里新建画布会被 bridge 拒（回包是明确的错误，不是崩溃），所以这里直接禁用。
  // 状态与产物页共用一份；产物页没打开过时它是默认 false —— 那种情况下按钮可点，
  // 真的只读时 createCanvas 会 toast 失败，用户不会以为"点了没反应"。
  const readonly = useAppStore((s) => s.artifacts.readonly)
  const [newCanvasBusy, setNewCanvasBusy] = useState(false)

  useEffect(() => {
    if (renaming) renameRef.current?.select()
  }, [renaming])

  const commitRename = (): void => {
    const next = draft.trim()
    setRenaming(false)
    if (!next || next === scene.title) return
    useWhiteboardStore.getState().applyOps([{ op: 'set_title', title: next }])
  }

  const close = (): void => {
    useWhiteboardStore.getState().closeWhiteboard()
    useAppStore.getState().setRightMaximized(false)
  }

  const share = async (): Promise<void> => {
    const ok = await copyText(JSON.stringify(useWhiteboardStore.getState().scene, null, 2))
    useAppStore.getState().showToast(t(ok ? 'wb.shareCopied' : 'wb.shareFailed'), ok ? 'ok' : 'error')
  }

  const addCard = (): void => {
    const st = useWhiteboardStore.getState()
    const at = st.size.w > 40
      ? screenToWorld(st.viewport, { x: st.size.w / 2, y: st.size.h / 2 })
      : { x: 320, y: 260 }
    const id = st.addAt('card', at)
    if (id) useWhiteboardStore.getState().beginEdit(id, 'title')
  }

  // 「新建画布」= 空白 Board 产物（不是"把这块白板当节点塞进画布"，那是右键菜单的画布模式）。
  //
  // 顺序是这条入口的全部要点：先落盘，再新建。白板 store 只有一份文档状态，createCanvas
  // 会打开新板并让白板让位（useBoardStore.openArtifact 里 closeWhiteboard），
  // 不先保存就等于把用户眼前那块白板的未保存编辑静默丢掉 —— 与关闭白板同一条纪律。
  // 保存失败就停在这里（error/conflict 都在 store 里，状态条已经报过），不新建：
  // 带着没落盘的文档去开新板，用户连"刚才改的在哪"都答不上来。
  const newCanvas = async (): Promise<void> => {
    if (newCanvasBusy || readonly) return
    setNewCanvasBusy(true)
    try {
      const st = useWhiteboardStore.getState()
      if (st.source && st.dirty) {
        await st.saveArtifactNow()
        const after = useWhiteboardStore.getState()
        // conflict 也会把 error 写上（saveArtifactNow 的冲突分支），所以这里一条就够。
        if (after.error || after.conflict) return
      }
      await createCanvas()
    } finally {
      setNewCanvasBusy(false)
    }
  }

  return (
    <div className="wb-page" data-whiteboard="1">
      <header className="wb-topbar">
        <div className="wb-topbar-left">
          <span className="wb-doc-glyph" aria-hidden="true"><GridIcon size={15} /></span>
          {renaming ? (
            <input
              ref={renameRef}
              className="wb-title-input"
              value={draft}
              aria-label={t('wb.rename')}
              onChange={(e) => setDraft(e.target.value)}
              onBlur={commitRename}
              onKeyDown={(e) => {
                if (e.key === 'Enter') { e.preventDefault(); commitRename() }
                if (e.key === 'Escape') { e.preventDefault(); setRenaming(false) }
              }}
            />
          ) : (
            <button
              type="button"
              className="wb-title-btn"
              title={t('wb.rename')}
              onClick={() => { setDraft(scene.title); setRenaming(true) }}
            >
              <span className="wb-title-text">{scene.title}</span>
              <ChevronDownIcon size={12} />
            </button>
          )}
          {/* 类型标识：白板与画布共用同一套顶栏，用户凭这一枚胶囊分清自己在哪一页
              （白板不支持产物节点 —— 误当成画布就会到处找不到「从产物添加」）。 */}
          <span className="wb-doc-kind" data-doc-kind="whiteboard">{t('wb.open')}</span>
          <span className="wb-only-you">
            <LockIcon size={10} />
            {t('wb.onlyYou')}
          </span>
        </div>

        <div className="wb-topbar-actions">
          <button
            type="button"
            className="wb-ico-btn"
            title={t('wb.undo')}
            aria-label={t('wb.undo')}
            disabled={!canUndo}
            onClick={() => useWhiteboardStore.getState().undo()}
          >
            <UndoIcon size={15} />
          </button>
          <button
            type="button"
            className="wb-ico-btn"
            title={t('wb.redo')}
            aria-label={t('wb.redo')}
            disabled={!canRedo}
            onClick={() => useWhiteboardStore.getState().redo()}
          >
            <RedoIcon size={15} />
          </button>
          <span className="wb-vsep" aria-hidden="true" />
          <button
            type="button"
            className="wb-ico-btn"
            title={t('wb.add')}
            aria-label={t('wb.add')}
            onClick={addCard}
          >
            <PlusIcon size={16} />
          </button>
          <button
            type="button"
            className="wb-ico-btn"
            title={t('wb.fit')}
            aria-label={t('wb.fit')}
            onClick={() => useWhiteboardStore.getState().fitToView()}
          >
            <FitIcon size={15} />
          </button>
          <span className="wb-vsep" aria-hidden="true" />
          {/* 白板没有画布切换器（它不是画布），所以"新建画布"必须是一条看得见的文字入口：
              只有图标的话，用户根本不知道这里能开一块画布。 */}
          <button
            type="button"
            className="wb-share-btn"
            data-whiteboard-new-canvas="1"
            title={t('bd.canvas.new')}
            aria-label={t('bd.canvas.new')}
            aria-busy={newCanvasBusy || undefined}
            disabled={readonly || newCanvasBusy}
            onClick={() => void newCanvas()}
          >
            <GridIcon size={14} />
            <span className="wb-btn-label">{t('bd.canvas.new')}</span>
          </button>
          <button type="button" className="wb-share-btn" title={t('wb.share')} onClick={() => void share()}>
            <ShareIcon size={14} />
            {t('wb.share')}
          </button>
          <span className="wb-vsep" aria-hidden="true" />
          <button
            type="button"
            className="wb-ico-btn"
            title={t('wb.close')}
            aria-label={t('wb.close')}
            onClick={close}
          >
            <CloseIcon size={15} />
          </button>
        </div>
      </header>

      <div className="wb-stage">
        <WhiteboardCanvas />
        {loading && <div className="wb-status" role="status">{t('wb.loading')}</div>}
        {conflict ? (
          // P1-2：冲突不自动重载（那会静默丢编辑）。给一个显式出口，点之前本地修改一直在。
          <div className="wb-status is-error" role="alert">
            <span>{error || t('wb.conflictUnknown')}</span>
            <button
              type="button"
              className="wb-status-act"
              onClick={() => void useWhiteboardStore.getState().resolveConflict()}
            >
              {t('wb.conflictReload')}
            </button>
          </div>
        ) : error ? (
          <div className="wb-status is-error" role="alert">{error}</div>
        ) : null}
        <WhiteboardToolbar />
        <ZoomControl />
        <WhiteboardAsk />
      </div>
    </div>
  )
}
