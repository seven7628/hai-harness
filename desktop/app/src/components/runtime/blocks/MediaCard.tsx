import { memo, useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import type { CheckpointMediaRef } from '../../../store/checkpoint'
import type { MsgBlock, QueuedContent } from '../../../store/useAppStore'
import { resolveMediaUrl, useAppStore } from '../../../store/useAppStore'
import { useClock } from '../../../lib/useNow'
import { copyText } from '../../../lib/clipboard'
import { bridge } from '../../../lib/bridge'
import { normalizeImage } from '../../../lib/imageAttach'
import { useT } from '../../../i18n'
import { fmtRun } from '../../ui'
import './media-card.css'

export type MediaBlock = Extract<MsgBlock, { kind: 'media' }>

/** 从「1024x1536」这样的尺寸串取宽高比（骨架按它定 aspect-ratio，避免出图瞬间跳动）。 */
function ratioOfSize(size: string | undefined): number | undefined {
  if (!size) return undefined
  const m = /^(\d+)x(\d+)$/.exec(size.trim())
  if (!m) return undefined
  const w = Number(m[1])
  const h = Number(m[2])
  return w > 0 && h > 0 ? w / h : undefined
}

function ratioOf(b: MediaBlock): number | undefined {
  if (b.ref?.width && b.ref?.height) return b.ref.width / b.ref.height
  return ratioOfSize(b.sizeHint ?? b.ref?.origin?.params?.size)
}

/** Blob → data URL（「用这张图继续改」要把 hai-media:// 的图变成附件）。 */
function blobToDataUrl(blob: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const r = new FileReader()
    r.onerror = () => reject(new Error('read failed'))
    r.onload = () => resolve(String(r.result ?? ''))
    r.readAsDataURL(blob)
  })
}

/**
 * 「重新生成」发给模型的一句话：同 prompt + 原参数（size/quality/n/reference）。
 * 生成是随机的，原图不满意时用同一组参数再来一次；reference 让派生图带上原图。
 */
function regenerateText(ref: CheckpointMediaRef | undefined, t: (k: string) => string): string {
  const origin = ref?.origin
  const prompt = (origin?.prompt || origin?.revised_prompt || '').trim()
  if (!prompt) return ''
  const params = origin?.params ?? {}
  const parts: string[] = []
  if (params.size) parts.push(`size=${params.size}`)
  if (params.quality) parts.push(`quality=${params.quality}`)
  if (params.n) parts.push(`n=${params.n}`)
  const refParam = params.reference || (origin?.reference ? `med_${origin.reference.slice(0, 16)}` : '')
  if (refParam) parts.push(`reference=${refParam}`)
  const note = parts.length ? t('media.regenerateParams').replace('{params}', parts.join(', ')) : ''
  return t('media.regenerateAsk').replace('{prompt}', prompt).replace('{params}', note)
}

/**
 * 一张模型产出的图像（2026-12-10 图像输出）。
 *
 * 四个态：generating（骨架/预览帧 + 真进度或不确定态）、done（缩略图 + 灯箱 + 动作）、
 * failed（原位失败态 + 分类码）。尺寸由请求参数/终图元数据推出来 —— 出图瞬间不跳版。
 *
 * 进度**要么是真的，要么不画**：只有上游声明了总帧数（previewTotal）才画百分比/进度条
 * 的确定值；否则画不确定态 + 已用时（不编 0→99% 的假进度）。
 */
export const MediaCard = memo(function MediaCard({
  b,
  workspace,
  readOnly,
}: {
  b: MediaBlock
  workspace?: string
  /** Hub 时间线只读形态（P3）：图片/灯箱/元信息，不挂写动作（那些属于主对话页）。 */
  readOnly?: boolean
}) {
  const t = useT()
  const [url, setUrl] = useState<string | undefined>(undefined)
  const [absPath, setAbsPath] = useState<string | undefined>(undefined)
  const [missing, setMissing] = useState<string | undefined>(undefined)
  const [open, setOpen] = useState(false)
  const [copied, setCopied] = useState(false)
  const [busy, setBusy] = useState<'' | 'edit' | 'save' | 'artifact'>('')
  const closeRef = useRef<HTMLButtonElement | null>(null)
  const ratio = ratioOf(b)
  const running = b.status === 'generating'
  const clock = useClock(b.startedAt, running)
  const elapsed = running ? (clock ?? 0) : (b.durMs ?? 0)

  // 终图：按 sha 向 bridge 要绝对路径 → 主进程签 hai-media:// URL（受信第二根）。
  useEffect(() => {
    const ref = b.ref
    if (b.status !== 'done' || !ref) return
    let cancelled = false
    void resolveMediaUrl(ref.sha256, workspace).then((r) => {
      if (cancelled) return
      if (r.ok && r.url) {
        setUrl(r.url)
        setAbsPath(r.path)
      } else {
        setMissing(r.error || 'media missing')
      }
    })
    return () => {
      cancelled = true
    }
  }, [b.status, b.ref, workspace])

  // 灯箱：Esc 关 + 锁滚动（与 UserBlock 的灯箱同一套纪律）。
  useEffect(() => {
    if (!open) return
    const prev = document.documentElement.style.overflow
    document.documentElement.style.overflow = 'hidden'
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false)
    }
    document.addEventListener('keydown', onKey)
    closeRef.current?.focus()
    return () => {
      document.documentElement.style.overflow = prev
      document.removeEventListener('keydown', onKey)
    }
  }, [open])

  const copyPrompt = async () => {
    const p = b.ref?.origin?.prompt || b.ref?.origin?.revised_prompt || ''
    if (!p) return
    if (await copyText(p)) {
      setCopied(true)
      setTimeout(() => setCopied(false), 1600)
    }
  }
  const reveal = async () => {
    const d = bridge
    if (!absPath || !d?.showItemInFolder) return
    await d.showItemInFolder(absPath)
  }
  // 「用这张图继续改」：取回字节 → 过附件压缩闸门（imageAttach，和粘贴/拖入同一条
  // 预算）→ 注入 Composer 草稿（图 + 预填「用这张图继续改：」）。不自动发送。
  const continueEdit = async () => {
    if (!url || busy || !b.ref) return
    setBusy('edit')
    try {
      const res = await fetch(url)
      if (!res.ok) throw new Error(`HTTP ${res.status}`)
      const blob = await res.blob()
      const raw = await blobToDataUrl(blob)
      const mime = blob.type || b.ref.mime || 'image/png'
      const norm = await normalizeImage(raw, mime)
      const attach: QueuedContent = { type: 'image', content: norm.dataUrl, mimeType: norm.mimeType }
      useAppStore.getState().injectComposerImages([attach], t('media.editAsk'))
    } catch (e) {
      useAppStore.getState().showToast(t('media.editFail').replace('{err}', e instanceof Error ? e.message : String(e)), 'error')
    } finally {
      setBusy('')
    }
  }
  const regenerate = () => {
    const text = regenerateText(b.ref, t)
    if (text) useAppStore.getState().ask(text)
  }
  const saveWorkspace = async () => {
    if (!b.ref || busy) return
    setBusy('save')
    try {
      await useAppStore.getState().saveMediaToWorkspace(b.ref.sha256)
    } finally {
      setBusy('')
    }
  }
  const saveArtifact = async () => {
    if (!b.ref || busy) return
    setBusy('artifact')
    try {
      await useAppStore.getState().saveMediaAsArtifact(b.ref.sha256)
    } finally {
      setBusy('')
    }
  }

  // —— 生成中 ——
  if (b.status === 'generating') {
    const total = b.previewTotal ?? 0
    const k = (b.previewIndex ?? -1) + 1
    const determinate = total > 0 && k > 0
    const pct = determinate ? Math.round((k / total) * 100) : 0
    const hint =
      elapsed >= 90_000
        ? t('media.hint90')
        : elapsed >= 45_000
          ? t('media.hint45')
          : elapsed >= 8_000
            ? t('media.hint8')
            : ''
    return (
      <div className="mc-card" data-status="generating" data-kind={b.mediaKind ?? 'image'}>
        <div
          className="mc-frame mc-skel"
          style={ratio ? ({ aspectRatio: String(ratio) } as React.CSSProperties) : undefined}
        >
          {b.previewDataUrl ? (
            <img
              className="mc-preview"
              src={b.previewDataUrl}
              alt=""
              aria-hidden="true"
              draggable={false}
              data-last={b.previewLast ? '1' : undefined}
            />
          ) : null}
          <div className="mc-skel-overlay" role="status" aria-busy="true">
            <span className="mc-dot" aria-hidden="true" />
            <span className="mc-skel-text">{t('media.generating')}</span>
          </div>
        </div>
        <div className="mc-progress">
          {determinate ? (
            <>
              <div
                className="mc-bar"
                role="progressbar"
                aria-valuemin={0}
                aria-valuemax={total}
                aria-valuenow={k}
              >
                <i style={{ width: `${pct}%` }} />
              </div>
              <span className="mc-prog-text mono">
                {t('media.previewProgress').replace('{k}', String(k)).replace('{n}', String(total))}
              </span>
            </>
          ) : (
            <div className="mc-bar" role="progressbar" aria-valuetext="running" data-indeterminate="1">
              <i />
            </div>
          )}
          <span className="mc-elapsed mono">{t('media.elapsed').replace('{t}', fmtRun(elapsed))}</span>
          <button
            className="mc-stop"
            type="button"
            onClick={() => useAppStore.getState().interrupt()}
            title={t('media.stop')}
          >
            {t('media.stop')}
          </button>
        </div>
        {hint ? <div className="mc-hint">{hint}</div> : null}
      </div>
    )
  }

  // —— 失败 ——
  if (b.status === 'failed') {
    return (
      <div className="mc-card" data-status="failed" data-kind={b.mediaKind ?? 'image'}>
        <div
          className="mc-frame mc-failed"
          role="alert"
          style={ratio ? ({ aspectRatio: String(ratio) } as React.CSSProperties) : undefined}
        >
          <div className="mc-fail-title">{t('media.failed')}</div>
          {b.error ? <div className="mc-fail-msg">{b.error}</div> : null}
          {b.errorCode ? <div className="mc-fail-code mono">{b.errorCode}</div> : null}
        </div>
      </div>
    )
  }

  // —— 完成 ——
  const ref = b.ref
  const alt = ref?.alt || t('media.fallbackAlt')
  const model = ref?.origin?.model || ref?.origin?.tool || ''
  const dims = ref?.width && ref?.height ? `${ref.width}×${ref.height}` : ''
  const prompt = ref?.origin?.prompt || ref?.origin?.revised_prompt || ''
  return (
    <div className="mc-card" data-status="done" data-kind={ref?.kind ?? 'image'}>
      <div className="mc-frame" style={ratio ? ({ aspectRatio: String(ratio) } as React.CSSProperties) : undefined}>
        {url ? (
          <button className="mc-thumb" type="button" onClick={() => setOpen(true)} aria-label={t('media.open')}>
            <img src={url} alt={alt} loading="lazy" draggable={false} />
          </button>
        ) : missing ? (
          <div className="mc-missing" role="alert">
            <div className="mc-fail-title">{t('media.missingTitle')}</div>
            <div className="mc-fail-msg">{t('media.missingBody')}</div>
            <div className="mc-fail-code mono">{missing}</div>
          </div>
        ) : (
          <div className="mc-frame-loading" role="status" aria-busy="true">
            <span className="mc-dot" aria-hidden="true" />
          </div>
        )}
      </div>
      <div className="mc-meta">
        {model ? <span className="mc-meta-item">{model}</span> : null}
        {dims ? <span className="mc-meta-item mono">{dims}</span> : null}
        {ref?.id ? <span className="mc-meta-item mono mc-id">{ref.id}</span> : null}
      </div>
      {readOnly ? null : (
      <div className="mc-actions">
        <button
          className="mc-act mc-act-primary"
          type="button"
          onClick={() => void continueEdit()}
          disabled={busy !== '' || !url || !!missing}
          title={t('media.edit')}
        >
          {t('media.edit')}
        </button>
        {prompt ? (
          <button className="mc-act" type="button" onClick={regenerate} disabled={busy !== ''}>
            {t('media.regenerate')}
          </button>
        ) : null}
        <button
          className="mc-act"
          type="button"
          onClick={() => void saveWorkspace()}
          disabled={busy !== '' || !!missing}
        >
          {t('media.saveWorkspace')}
        </button>
        <button
          className="mc-act"
          type="button"
          onClick={() => void saveArtifact()}
          disabled={busy !== '' || !!missing}
        >
          {t('media.saveArtifact')}
        </button>
        {prompt ? (
          <button className="mc-act" type="button" onClick={() => void copyPrompt()} title={prompt}>
            {copied ? t('media.copied') : t('media.copyPrompt')}
          </button>
        ) : null}
        {absPath ? (
          <button className="mc-act" type="button" onClick={() => void reveal()}>
            {t('media.reveal')}
          </button>
        ) : null}
      </div>
      )}
      {open && url
        ? createPortal(
            <div
              className="rt-lb"
              role="dialog"
              aria-modal="true"
              aria-label={alt}
              onClick={(e) => {
                if (e.target === e.currentTarget) setOpen(false)
              }}
            >
              <figure className="mc-lb">
                <img src={url} alt={alt} draggable={false} />
                <figcaption>{alt}</figcaption>
                <button
                  className="rt-lb-x"
                  type="button"
                  ref={closeRef}
                  aria-label={t('media.zoomClose')}
                  onClick={() => setOpen(false)}
                >
                  ×
                </button>
              </figure>
            </div>,
            document.body,
          )
        : null}
    </div>
  )
})

/** 一次生成多张：并排网格（2 张 2 列、3-4 张 2×2）。每张独立可点开。 */
export const MediaGroup = memo(function MediaGroup({
  blocks,
  workspace,
  readOnly,
}: {
  blocks: MediaBlock[]
  workspace?: string
  readOnly?: boolean
}) {
  if (blocks.length === 1) return <MediaCard b={blocks[0]} workspace={workspace} readOnly={readOnly} />
  return (
    <div className="mc-group" data-n={blocks.length}>
      {blocks.map((b) => (
        <MediaCard key={b.id} b={b} workspace={workspace} readOnly={readOnly} />
      ))}
    </div>
  )
})
