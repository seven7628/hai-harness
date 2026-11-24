// 设备与取景菜单（P0-C2，计划 §2.2 / §3.1.1–3.1.3）。
//
// 两个入口共用一个组件：
//   · 节点头部的小胶囊（chip）—— 显示 `iPhone 16 · 393×3000 · 整页`，点开换设备；
//   · 选区工具条的「设备」按钮（bar）—— 多选时**应用到所有选中的 ArtifactNode**
//     （一次点击 = 一条历史，见 store.setNodeViewport）；选区里没有产物节点时不渲染。
//
// 为什么菜单放 portal：节点在画布的世界层里（有 CSS transform + overflow:hidden），
// 菜单跟着层缩放会被裁掉/糊掉。与 BoardPicker 的版本菜单同一套做法：fixed + 屏幕坐标。
//
// 最近的自定义尺寸是**模块级内存**（计划 §2.2：不进 schema）：写进 board.json 会让同一
// 份文档在不同机器上打开时菜单不一样。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useT } from '../../i18n'
import { useOverlayOpen } from '../../lib/boardOverlay'
import { useMenuKeys } from './useMenuKeys'
import { useBoardStore } from '../../store/useBoardStore'
import {
  DEVICE_PRESETS,
  devicePresetOf,
  effectiveArtifactViewport,
  isArtifactNode,
  pushRecentCustomSize,
  viewportForCustomSize,
  viewportForPreset,
  type ArtifactViewport,
  type ArtifactViewportFit,
  type DevicePresetId,
} from '../../lib/board'

/** 最近用过的自定义尺寸（新的在前，最多 5 条；只在内存里）。 */
let recentCustomSizes: { w: number; h: number }[] = []

/** 取景三档（与计划 §3.1.1 的表格一一对应）。 */
const FITS: readonly ArtifactViewportFit[] = ['responsive', 'fit', 'fill']

const MENU_W = 236
const MENU_MAX_H = 460

interface Props {
  /** 目标 ArtifactNode（chip = 1 个；bar = 选区里的全部产物节点）。 */
  ids: readonly string[]
  variant: 'chip' | 'bar'
  /** chip 的文案（节点已经按 documentHeight 算好了尺寸信息）。 */
  sizeText?: string
  disabled?: boolean
  disabledHint?: string
  className?: string
}

function DeviceMenu({ ids, variant, sizeText, disabled, disabledHint, className }: Props) {
  const t = useT()
  const [open, setOpen] = useState(false)
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const [wInput, setWInput] = useState('')
  const [hInput, setHInput] = useState('')
  const [recent, setRecent] = useState<{ w: number; h: number }[]>(recentCustomSizes)
  const [bad, setBad] = useState(false)

  // 订阅面越小越好：节点头部的小胶囊一块板上有几百个，订阅整张 nodes 会让每个节点在
  // 拖动时每帧重渲一遍（ArtifactNodeView 的 memo 就白加了）。单选只订那一个节点对象
  // （拖动别的节点时引用不变 → 不重渲）；多选（选区工具条，只有一个）才订整张表。
  const singleId = ids.length === 1 ? ids[0] : ''
  const singleNode = useBoardStore((s) => (singleId ? s.board.nodes.find((n) => n.id === singleId) : undefined))
  const allNodes = useBoardStore((s) => (singleId ? undefined : s.board.nodes))
  const targets = useMemo(() => {
    if (singleId) return singleNode && isArtifactNode(singleNode) ? [singleNode] : []
    const want = new Set(ids)
    return (allNodes ?? []).filter((n) => want.has(n.id) && isArtifactNode(n))
    // ids 是调用方每次渲染新建的数组：用 join 当键，避免每帧重算（内容相同就不算变）。
  }, [singleId, singleNode, allNodes, ids.join(',')])  // eslint-disable-line react-hooks/exhaustive-deps
  const viewports = useMemo(
    () => targets.map((n) => (isArtifactNode(n) ? effectiveArtifactViewport(n.artifact.viewport, n.frame) : null))
      .filter((v): v is ArtifactViewport => !!v),
    [targets],
  )
  // 多选里设备不一致 = 没有勾选项（不给"随便挑一个当当前值"的假象）。
  const presetIds = viewports.map((v) => devicePresetOf(v))
  const currentPreset: DevicePresetId | '' = presetIds.length && presetIds.every((p) => p === presetIds[0])
    ? presetIds[0]
    : ''
  const fits = viewports.map((v) => v.fit)
  const currentFit: ArtifactViewportFit | '' = fits.length && fits.every((f) => f === fits[0]) ? fits[0] : ''

  // 画布不接管键盘（↑↓/Esc 归菜单）；菜单自己再接管 ↑↓/Home/End。
  useOverlayOpen(open)
  const close = useCallback(() => setOpen(false), [])
  const menuKeys = useMenuKeys({ open, menuRef, onClose: close, triggerRef })

  const place = (): void => {
    const r = triggerRef.current?.getBoundingClientRect()
    if (!r) { setPos({ top: 0, left: 0 }); return }
    const top = Math.min(Math.max(8, r.bottom + 6), Math.max(8, window.innerHeight - MENU_MAX_H))
    const left = Math.min(Math.max(8, r.left), Math.max(8, window.innerWidth - MENU_W - 8))
    setPos({ top, left })
  }

  const openMenu = (): void => {
    // 预填当前尺寸：用户点开"自定义"时最可能想微调现在这个值。
    const cur = viewports[0]
    setWInput(cur ? String(cur.w) : '')
    setHInput(cur ? String(cur.h) : '')
    setBad(false)
    setRecent(recentCustomSizes)
    place()
    setOpen(true)
  }

  // 点外面 / Esc 收起（Esc 由 useMenuKeys 处理并还焦）。
  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent): void => {
      if (menuRef.current?.contains(e.target as Node)) return
      if (triggerRef.current?.contains(e.target as Node)) return
      setOpen(false)
    }
    window.addEventListener('pointerdown', onDown, true)
    return () => window.removeEventListener('pointerdown', onDown, true)
  }, [open])

  if (!targets.length) return null

  /** 一次点击 = 一次 store 调用 = 一条历史（多选也只有一条）。 */
  const applyViewport = (next: ArtifactViewport | null): void => {
    if (!next) return
    useBoardStore.getState().setNodeViewport(ids, { w: next.w, h: next.h })
    menuKeys.closeAndRestore()
  }

  const applyPreset = (presetId: DevicePresetId): void => {
    // 以第一个目标的视口为基准（dpr/fit/capture 保留），未知预设返回 null → 什么都不做。
    applyViewport(viewportForPreset(presetId, viewports[0]))
  }

  const applyCustom = (w: number, h: number): void => {
    const next = viewportForCustomSize(w, h, viewports[0])
    if (!next) { setBad(true); return }
    recentCustomSizes = pushRecentCustomSize(recentCustomSizes, { w: next.w, h: next.h })
    setRecent(recentCustomSizes)
    applyViewport(next)
  }

  const applyFit = (fit: ArtifactViewportFit): void => {
    useBoardStore.getState().setNodeFit(ids, fit)
    menuKeys.closeAndRestore()
  }

  const triggerLabel = variant === 'bar'
    ? (ids.length > 1 ? `${t('bd.device')} ×${ids.length}` : t('bd.device'))
    : (sizeText || t('bd.device'))

  return (
    <div className={`board-device${className ? ` ${className}` : ''}`}>
      <button
        ref={triggerRef}
        type="button"
        className={variant === 'bar' ? 'hai-toolbar-btn board-device-trigger' : 'board-node-size board-device-trigger'}
        data-board-device-trigger={variant}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={`${t('bd.device')} · ${triggerLabel}`}
        title={disabled ? (disabledHint || t('bd.device')) : t('bd.device.menuHint')}
        disabled={disabled}
        onPointerDown={(e) => e.stopPropagation()}
        onDoubleClick={(e) => e.stopPropagation()}
        onClick={(e) => {
          e.stopPropagation()
          if (open) setOpen(false)
          else openMenu()
        }}
      >
        {triggerLabel}
      </button>
      {open && pos
        ? createPortal(
          <div
            ref={menuRef}
            className="board-device-menu"
            data-board-occluder="1"
            role="menu"
            aria-label={t('bd.device.menu')}
            data-board-device-menu="1"
            style={{ position: 'fixed', top: pos.top, left: pos.left, width: MENU_W }}
            onPointerDown={(e) => e.stopPropagation()}
            onContextMenu={(e) => e.preventDefault()}
            onKeyDown={(e) => {
              // 数字输入框里的 ↑↓ 是"加一"，不能被菜单的 roving 焦点吃掉。
              const onInput = (e.target as HTMLElement | null)?.tagName === 'INPUT'
              if (onInput && e.key !== 'Escape') return
              menuKeys.onKeyDown(e)
            }}
          >
            <div className="board-device-group" role="group" aria-label={t('bd.device.presets')}>
              {DEVICE_PRESETS.map((p) => (
                <button
                  key={p.id}
                  type="button"
                  role="menuitemradio"
                  aria-checked={currentPreset === p.id}
                  className={`board-device-item${currentPreset === p.id ? ' on' : ''}`}
                  data-board-device-preset={p.id}
                  onClick={() => applyPreset(p.id)}
                >
                  <span className="board-device-name">{p.label}</span>
                  <span className="board-device-dim">{p.w}×{p.h}</span>
                </button>
              ))}
            </div>
            <div className="board-device-sep" aria-hidden="true" />
            <div className="board-device-custom" role="group" aria-label={t('bd.device.custom')}>
              <div className="board-device-custom-head">
                <span>{t('bd.device.custom')}</span>
                <span className="board-device-dim">{t('bd.device.range')}</span>
              </div>
              <div className="board-device-custom-row">
                <label className="board-device-field">
                  <span>{t('bd.device.width')}</span>
                  <input
                    type="number"
                    inputMode="numeric"
                    min={160}
                    max={4096}
                    value={wInput}
                    data-board-device-custom-w="1"
                    onChange={(e) => { setWInput(e.target.value); setBad(false) }}
                  />
                </label>
                <label className="board-device-field">
                  <span>{t('bd.device.height')}</span>
                  <input
                    type="number"
                    inputMode="numeric"
                    min={120}
                    max={8192}
                    value={hInput}
                    data-board-device-custom-h="1"
                    onChange={(e) => { setHInput(e.target.value); setBad(false) }}
                  />
                </label>
                <button
                  type="button"
                  className="board-device-apply"
                  data-board-device-custom-apply="1"
                  // 不 menuitem：它不是"选一项"，而是把两个输入框提交（Tab 可达）。
                  onClick={() => applyCustom(Number(wInput), Number(hInput))}
                >
                  {t('bd.device.apply')}
                </button>
              </div>
              {bad ? (
                <p className="board-device-hint is-bad" role="alert" data-board-device-custom-invalid="1">
                  {t('bd.device.range')}
                </p>
              ) : null}
              {recent.length ? (
                <div className="board-device-recent" data-board-device-recent={recent.length}>
                  <span className="board-device-dim">{t('bd.device.recent')}</span>
                  {recent.map((it) => (
                    <button
                      key={`${it.w}x${it.h}`}
                      type="button"
                      className="board-device-chip"
                      data-board-device-recent-size={`${it.w}x${it.h}`}
                      onClick={() => applyCustom(it.w, it.h)}
                    >
                      {it.w}×{it.h}
                    </button>
                  ))}
                </div>
              ) : null}
            </div>
            <div className="board-device-sep" aria-hidden="true" />
            <div className="board-device-group" role="group" aria-label={t('bd.fit.label')}>
              {FITS.map((f) => (
                <button
                  key={f}
                  type="button"
                  role="menuitemradio"
                  aria-checked={currentFit === f}
                  className={`board-device-item${currentFit === f ? ' on' : ''}`}
                  data-board-fit-option={f}
                  title={t(`bd.fit.hint.${f}`)}
                  onClick={() => applyFit(f)}
                >
                  <span className="board-device-name">{t(`bd.fit.${f}`)}</span>
                  <span className="board-device-dim">{f === 'fill' ? 'cover' : 'contain'}</span>
                </button>
              ))}
            </div>
          </div>,
          document.body,
        )
        : null}
    </div>
  )
}

export default DeviceMenu
