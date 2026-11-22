// Board 页面壳：顶栏（标题 / Only you / 撤销重做 / 新增 / 适配 / 关闭）+ 画布 + 右下缩放。
//
// 整块替换右栏内容（与白板同一种「整页形态」，不是新标签）—— 规格 §8 的结论对 Board
// 同样成立：标签持久化不该因为一块画布多出一行。
import { useEffect, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import { screenToWorld, ZOOM_STEPS } from '../../lib/whiteboard'
import { isArtifactNode } from '../../lib/board'
import type { ArtifactVersionItem } from '../../transport/types'
import BoardCanvas from './BoardCanvas'
import BoardAsk from './BoardAsk'
import { ChevronDownIcon, CloseIcon, FitIcon, GridIcon, LockIcon, PlusIcon, RedoIcon, SparkleIcon, UndoIcon } from '../whiteboard/icons'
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

/**
 * 选区上下文动作条。
 *
 * 单产物节点：打开 / 设计 / 版本（切换或并排多版本）/ 删除 / Ask。
 * 多选或普通元素：删除 / Ask。只渲染**真接线**的动作，不做点了没反应的按钮。
 */
function SelectionBar() {
  const t = useT()
  const board = useBoardStore((s) => s.board)
  const selection = useBoardStore((s) => s.selection)
  const askOpen = useBoardStore((s) => s.askOpen)
  const items = useAppStore((s) => s.artifacts.items)
  const [verOpen, setVerOpen] = useState(false)
  const [versions, setVersions] = useState<ArtifactVersionItem[] | null>(null)
  const [verErr, setVerErr] = useState('')
  const verRef = useRef<HTMLDivElement>(null)

  const selected = selection.length === 1 ? board.nodes.find((n) => n.id === selection[0]) : undefined
  const single = selected && isArtifactNode(selected) ? selected : undefined
  const meta = single ? items.find((a) => a.id === single.artifact.artifactId) : undefined
  const canDesign = meta?.type === 'html' || meta?.type === 'svg'
  const latestVersion = versions?.[0]?.version ?? meta?.latest

  // 换节点 = 旧版本清单作废（不同 artifact 的版本号没有可比性）。
  useEffect(() => {
    setVerOpen(false)
    setVersions(null)
    setVerErr('')
  }, [single?.id])

  useEffect(() => {
    if (!verOpen) return
    const onDown = (e: PointerEvent): void => {
      if (verRef.current?.contains(e.target as Node)) return
      setVerOpen(false)
    }
    const onKey = (e: KeyboardEvent): void => {
      if (e.key !== 'Escape') return
      e.stopPropagation()
      setVerOpen(false)
    }
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey, true)
    return () => {
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey, true)
    }
  }, [verOpen])

  if (!selection.length) return null
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const picked = selection.map((id) => byId.get(id)).filter((n) => !!n)
  if (!picked.length) return null
  const artifacts = picked.filter((n) => n && isArtifactNode(n))
  const onlyArtifacts = artifacts.length === picked.length
  const kind = onlyArtifacts ? 'artifact' : 'element'
  const label = onlyArtifacts
    ? `${t('bd.sel.artifact')} · ${artifacts.map((n) => (isArtifactNode(n!) ? `v${n.artifact.version}` : '')).join(' / ')}`
    : t('bd.sel.element').replace('{n}', String(picked.length))

  const toggleVersions = async (): Promise<void> => {
    const next = !verOpen
    setVerOpen(next)
    if (!next || !single || versions) return
    setVerErr('')
    const r = await useAppStore.getState().getArtifact(single.artifact.artifactId)
    if (!r.ok || !r.versions) {
      setVerErr(r.error || t('bd.ver.fail'))
      return
    }
    setVersions([...r.versions].sort((a, b) => b.version - a.version))
  }

  const switchVersion = (version: number): void => {
    if (!single) return
    useBoardStore.getState().applyOps([
      { op: 'update_node', nodeId: single.id, patch: { artifact: { version } } },
    ])
    setVerOpen(false)
  }

  // 并排添加：新节点放在当前节点右侧 32px，中心坐标交给 addArtifactNode（它按 480×320 居中）。
  const addVersion = (version: number): void => {
    if (!single) return
    const f = single.frame
    const st = useBoardStore.getState()
    st.addArtifactNode(
      { artifactId: single.artifact.artifactId, version, entry: single.artifact.entry },
      { x: f.x + f.w + 32 + f.w / 2, y: f.y + f.h / 2 },
    )
    // 并排节点可能落在视口外：添加后适配一次，保证"两个版本都在眼前"（多版本同屏的目的）。
    st.fitToView()
    setVerOpen(false)
  }

  return (
    <div className={`board-selbar${askOpen ? ' is-ask-open' : ''}`} data-board-selection={kind} role="toolbar" aria-label={t('bd.sel')}>
      <span className="board-selbar-label" data-board-selection-label={kind}>{label}</span>
      {single ? (
        <>
          <button
            type="button"
            className="board-selbar-btn"
            data-board-open-node="1"
            onClick={() => useBoardStore.getState().focusNode(single.id)}
          >
            {t('bd.sel.open')}
          </button>
          {canDesign ? (
            <button
              type="button"
              className="board-selbar-btn"
              data-board-design-node="1"
              onClick={() => useBoardStore.getState().focusNode(single.id, { design: true })}
            >
              {t('bd.sel.design')}
            </button>
          ) : null}
          <div className="board-ver-wrap" ref={verRef}>
            <button
              type="button"
              className={`board-selbar-btn${verOpen ? ' on' : ''}`}
              data-board-versions="1"
              aria-haspopup="menu"
              aria-expanded={verOpen}
              onClick={() => void toggleVersions()}
            >
              {t('bd.sel.versions')} <span className="board-ver-cur">v{single.artifact.version}</span>
            </button>
            {verOpen ? (
              <div className="board-ver-pop" role="menu" aria-label={t('bd.sel.versions')}>
                <div className="board-ver-head">{t('bd.sel.versions')}</div>
                {verErr ? (
                  <div className="board-ver-note">{verErr}</div>
                ) : !versions ? (
                  <div className="board-ver-note">{t('bd.ver.loading')}</div>
                ) : (
                  versions.map((v) => (
                    <div className="board-ver-row" key={v.version} data-board-version-row={v.version}>
                      <button
                        type="button"
                        className="board-ver-main"
                        role="menuitem"
                        disabled={v.version === single.artifact.version}
                        title={t('bd.ver.switch')}
                        onClick={() => switchVersion(v.version)}
                      >
                        <span className="board-ver-num">v{v.version}</span>
                        {v.version === single.artifact.version ? <span className="board-ver-tag">{t('bd.ver.current')}</span> : null}
                        {v.version === latestVersion ? <span className="board-ver-tag latest">{t('bd.ver.latest')}</span> : null}
                      </button>
                      <button
                        type="button"
                        className="board-ver-add"
                        data-board-version-add={v.version}
                        title={t('bd.ver.add')}
                        aria-label={`${t('bd.ver.add')} v${v.version}`}
                        onClick={() => addVersion(v.version)}
                      >
                        ＋
                      </button>
                    </div>
                  ))
                )}
              </div>
            ) : null}
          </div>
        </>
      ) : null}
      <button
        type="button"
        className="board-selbar-btn"
        data-board-delete="1"
        onClick={() => useBoardStore.getState().removeNodes(picked.map((n) => n!.id))}
      >
        {t('bd.sel.delete')}
      </button>
      <button
        type="button"
        className="board-selbar-btn"
        data-board-selection-ask="1"
        onClick={() => useBoardStore.getState().setAskOpen(true)}
      >
        <SparkleIcon size={12} />
        {t('bd.ask')}
      </button>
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
  const askOpen = useBoardStore((s) => s.askOpen)
  const artifacts = useAppStore((s) => s.artifacts.items)
  const [pickerOpen, setPickerOpen] = useState(false)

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

  const addArtifact = (id: string): void => {
    const st = useBoardStore.getState()
    const item = artifacts.find((a) => a.id === id)
    if (!item || item.latest <= 0) return
    const at = st.size.w > 40
      ? screenToWorld(st.viewport, { x: st.size.w / 2, y: st.size.h / 2 })
      : { x: 320, y: 260 }
    st.addArtifactNode({ artifactId: item.id, version: item.latest, entry: item.entry }, at)
    setPickerOpen(false)
  }
  const addableArtifacts = artifacts.filter((a) => a.type !== 'board' && a.type !== 'whiteboard' && !a.entryMissing)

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
            data-board-add-artifact="1"
            title={t('bd.addArtifact')}
            aria-label={t('bd.addArtifact')}
            disabled={!ready}
            onClick={() => setPickerOpen(true)}
          >
            <GridIcon size={15} />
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
            title={t('bd.ask')}
            aria-label={t('bd.ask')}
            aria-pressed={askOpen}
            data-board-ask="1"
            onClick={() => useBoardStore.getState().setAskOpen(!askOpen)}
          >
            <SparkleIcon size={15} />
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
        <SelectionBar />
        {pickerOpen && (
          <div className="board-picker" data-board-picker="1" role="dialog" aria-label={t('bd.addArtifact')}>
            <div className="board-picker-head">
              <span>{t('bd.addArtifact')}</span>
              <button type="button" className="board-picker-close" onClick={() => setPickerOpen(false)} aria-label={t('bd.close')}>✕</button>
            </div>
            {addableArtifacts.length ? (
              <div className="board-picker-list">
                {addableArtifacts.map((a) => (
                  <button key={a.id} type="button" className="board-picker-item" onClick={() => addArtifact(a.id)}>
                    <span className="board-picker-title">{a.title || a.entry}</span>
                    <span className="board-picker-meta">{a.type} · v{a.latest}</span>
                  </button>
                ))}
              </div>
            ) : (
              <div className="board-picker-empty">{t('bd.picker.empty')}</div>
            )}
          </div>
        )}
        <BoardAsk />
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
