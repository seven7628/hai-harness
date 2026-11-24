// Board 自己的版本时间线（P0-4）：顶栏的「历史」入口 + 轻量 popover。
//
// 语义边界（别混）：
//   · **BoardVersion** = board.json 的版本（这块板的历史）——本文件列的就是它；
//   · **ArtifactVersion** = 被引用产物的版本（ArtifactNode 的版本菜单）——不在这个列表里。
// 两个列表混在一起会让用户以为"恢复 v3"能把某个产物退回 v3。
//
// 恢复的语义是"把旧内容发布成新版本"，不是"回到旧版本"：
//   get(旧版) → 应用回 store（进撤销栈、标脏）→ 走既有 save 流程 → 新版本。
// 原地改旧版会丢当前历史，而且版本库是内容寻址的，改写旧版本根本不可能。
//
// 为什么是 popover 而不是底部常驻 dock：画布的高度是稀缺的，历史是低频动作；
// 而且底部工具条已经有选择/缩放，再塞一条常驻面板会把画布挤成一条缝。
import { useCallback, useEffect, useRef, useState } from 'react'
import { useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import { useBoardStore } from '../../store/useBoardStore'
import type { ArtifactVersionItem } from '../../transport/types'
import { fmtStamp } from '../ui'
import { HistoryIcon } from '../whiteboard/icons'
import { useOverlayOpen } from '../../lib/boardOverlay'

/** 恢复前的确认阶段：dirty 时先问 保存/放弃/取消，不 dirty 时只问"恢复这一版？"。 */
type Pending = { version: number; stage: 'confirm' | 'dirty' }

export default function BoardHistory() {
  const t = useT()
  const source = useBoardStore((s) => s.source)
  const ready = useBoardStore((s) => s.ready)
  const current = useBoardStore((s) => s.version)
  const dirty = useBoardStore((s) => s.dirty)
  const [open, setOpen] = useState(false)
  const [versions, setVersions] = useState<ArtifactVersionItem[] | null>(null)
  const [err, setErr] = useState('')
  const [pending, setPending] = useState<Pending | null>(null)
  const [busy, setBusy] = useState(false)
  const wrapRef = useRef<HTMLDivElement>(null)
  const btnRef = useRef<HTMLButtonElement>(null)
  const popRef = useRef<HTMLDivElement>(null)
  // K4：历史面板开着时画布不接管键盘（Esc 归这里：关面板 + 焦点还给触发按钮）。
  useOverlayOpen(open)

  const boardId = source?.artifactId ?? ''

  /** 读一次版本列表（Board 自己的 artifact versions）。 */
  const load = useCallback(async (): Promise<void> => {
    if (!boardId) return
    setErr('')
    const r = await useAppStore.getState().getArtifact(boardId)
    if (!r.ok || !r.versions) {
      setErr(t('bd.history.fail').replace('{err}', r.error ?? ''))
      return
    }
    setVersions([...r.versions].sort((a, b) => b.version - a.version))
  }, [boardId, t])

  // 换板 = 旧历史作废（版本号只在它自己那块板上成立）。
  useEffect(() => {
    setOpen(false)
    setVersions(null)
    setErr('')
    setPending(null)
  }, [boardId])

  // 打开这一刻：拉一次版本列表（画板可能刚保存过，旧列表已经过期）+ 把焦点给面板。
  // 依赖只有 open：跟着 versions 重跑会在用户 Tab 到某个按钮时把焦点抢回面板。
  // 关闭时清掉待确认状态（半截的确认框不该留到下次）。
  useEffect(() => {
    if (!open) {
      setPending(null)
      return
    }
    void load()
    popRef.current?.focus()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open])

  // 点外面 / Esc 关闭。capture 阶段监听：画布自己也监听 pointerdown，冒泡到 window
  // 之前就该把 popover 关掉，否则点画布会先触发一次选择再关面板。
  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent): void => {
      if (wrapRef.current?.contains(e.target as Node)) return
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent): void => {
      if (e.key !== 'Escape') return
      e.stopPropagation()
      setOpen(false)
      // 键盘用户关掉面板后焦点要回到触发按钮，否则会掉到 body 上。
      btnRef.current?.focus()
    }
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('keydown', onKey, true)
    return () => {
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('keydown', onKey, true)
    }
  }, [open])

  /** 真正恢复：先按用户选择处理未保存改动，再走 store 的 restoreVersion。 */
  const runRestore = async (version: number, mode: 'save' | 'discard' | 'plain'): Promise<void> => {
    if (busy) return
    setBusy(true)
    setErr('')
    try {
      if (mode === 'save') {
        // 先落盘：失败（含 VERSION_CONFLICT）就**不**继续恢复 —— 用户的编辑还在本地，
        // 悄悄用旧版盖掉它是最糟的结果。
        await useBoardStore.getState().saveArtifactNow()
        const afterSave = useBoardStore.getState()
        if (afterSave.error) {
          setErr(t('bd.history.restoreFail').replace('{err}', afterSave.error))
          return
        }
      }
      const res = await useBoardStore.getState().restoreVersion(version)
      if (!res.ok) {
        setErr(t('bd.history.restoreFail').replace('{err}', res.error ?? ''))
        return
      }
      // 恢复 = 新版本：刷新列表（用户要能看到"刚发布的那一版"）再关面板。
      await load()
      setOpen(false)
      useAppStore.getState().showToast(
        t('bd.history.restored').replace('{n}', String(version)).replace('{m}', String(res.version ?? '')),
        'ok',
      )
    } finally {
      setBusy(false)
      setPending(null)
    }
  }

  const askRestore = (version: number): void => {
    // 未保存改动必须先问：静默覆盖用户刚摆好的布局是不可接受的。
    setPending({ version, stage: dirty ? 'dirty' : 'confirm' })
  }

  if (!boardId) return null
  const latest = versions?.[0]?.version ?? 0

  return (
    <div className="board-history-wrap" ref={wrapRef}>
      <button
        type="button"
        className={`wb-ico-btn${open ? ' on' : ''}`}
        ref={btnRef}
        data-board-history="1"
        title={t('bd.history')}
        aria-label={t('bd.history')}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-pressed={open}
        disabled={!ready}
        onClick={() => setOpen((v) => !v)}
      >
        <HistoryIcon size={15} />
      </button>
      {open ? (
        <div
          className="board-history-pop"
          data-board-occluder="1"
          ref={popRef}
          role="dialog"
          // K5：历史是模态的（打开后只该在面板里操作），显式声明给屏幕阅读器。
          aria-modal="true"
          aria-label={t('bd.history.title')}
          tabIndex={-1}
          data-board-history-pop="1"
        >
          <div className="board-history-head">
            <span>{t('bd.history.title')}</span>
            <button
              type="button"
              className="board-history-x"
              data-board-history-close="1"
              aria-label={t('bd.history.close')}
              title={t('bd.history.close')}
              onClick={() => setOpen(false)}
            >
              ×
            </button>
          </div>
          <div className="board-history-hint">{t('bd.history.hint')}</div>
          {err ? <div className="board-history-note is-err" role="alert">{err}</div> : null}
          {!versions && !err ? (
            <div className="board-history-note">{t('bd.history.loading')}</div>
          ) : versions && versions.length === 0 ? (
            <div className="board-history-note">{t('bd.history.empty')}</div>
          ) : (
            <div className="board-history-list">
              {(versions ?? []).map((v) => {
                const isCurrent = v.version === current
                const isLatest = v.version === latest
                const asking = pending?.version === v.version
                return (
                  <div className="board-history-row" key={v.version} data-board-history-row={v.version}>
                    <div className="board-history-meta">
                      <span className="board-history-num">v{v.version}</span>
                      {isCurrent ? <span className="board-history-tag">{t('bd.history.current')}</span> : null}
                      {isLatest ? <span className="board-history-tag latest">{t('bd.history.latest')}</span> : null}
                      <span className="board-history-time">{t('bd.history.at').replace('{time}', fmtStamp(v.createdAt))}</span>
                    </div>
                    {asking ? (
                      <div className="board-history-ask" role="group" aria-label={t('bd.history.restoreTitle').replace('{n}', String(v.version))}>
                        <span className="board-history-ask-label">
                          {pending.stage === 'dirty'
                            ? t('bd.history.dirtyAsk')
                            : t('bd.history.restoreTitle').replace('{n}', String(v.version))}
                        </span>
                        <div className="board-history-ask-actions">
                          {pending.stage === 'dirty' ? (
                            <>
                              <button
                                type="button"
                                className="board-history-btn is-primary"
                                data-board-history-confirm="save"
                                disabled={busy}
                                onClick={() => void runRestore(v.version, 'save')}
                              >
                                {t('bd.history.saveFirst')}
                              </button>
                              <button
                                type="button"
                                className="board-history-btn is-danger"
                                data-board-history-confirm="discard"
                                disabled={busy}
                                onClick={() => void runRestore(v.version, 'discard')}
                              >
                                {t('bd.history.discard')}
                              </button>
                            </>
                          ) : (
                            <button
                              type="button"
                              className="board-history-btn is-primary"
                              data-board-history-confirm="restore"
                              disabled={busy}
                              onClick={() => void runRestore(v.version, 'plain')}
                            >
                              {t('bd.history.restore')}
                            </button>
                          )}
                          <button
                            type="button"
                            className="board-history-btn"
                            data-board-history-confirm="cancel"
                            disabled={busy}
                            onClick={() => setPending(null)}
                          >
                            {t('bd.history.cancel')}
                          </button>
                        </div>
                      </div>
                    ) : (
                      <button
                        type="button"
                        className="board-history-btn"
                        data-board-history-restore={v.version}
                        // 当前这一版不用"恢复"（内容已经在眼前），但仍可点开确认框看说明：
                        // 置灰会让键盘用户不知道它为什么不可用。
                        disabled={busy || isCurrent}
                        onClick={() => askRestore(v.version)}
                      >
                        {t('bd.history.restore')}
                      </button>
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </div>
      ) : null}
    </div>
  )
}
