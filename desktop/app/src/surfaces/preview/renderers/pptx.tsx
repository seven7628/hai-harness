// pptx 渲染器：pptxviewjs 逐页画到 <canvas>（2026-11 办公预览纯前端化）。
//
// 选型证据（本仓库 2026-11 的实测，见会话「办公文件预览选型」）：
//   · pptxviewjs 是唯一能把真实 30 页稿逐页渲染出来的纯前端库（load ~99ms、render ~58ms/页）；
//   · pptx-preview 在真实稿上只出单页，已弃用；
//   · 3D 图表 / SmartArt 与 LibreOffice 基准有差异 —— 这是库能力上限，用户已裁决接受，
//     面板里用 title 注明，不假装与 PowerPoint 一致。
//
// 做法：只渲染**当前页**（不预渲染全部页，避免 30 页 × 2400×1200 把内存打满），
// 前后翻页走 goToSlide。canvas 的 CSS 尺寸交给面板（宽 100%），库按显示尺寸 × dpr 出图。
import { useEffect, useRef, useState } from 'react'
import { useT } from '../../../i18n'
import { bridge } from '../../../lib/bridge'
import { displayPath } from '../../../lib/localAsset'
import { useAppStore } from '../../../store/useAppStore'
import type { PreviewProps } from '../types'
import { useOfficeBytes } from '../useOfficeBytes'
import OfficeStatus from './OfficeStatus'

type RenderPhase = 'rendering' | 'ready' | 'failed'
type Viewer = {
  loadFile: (input: ArrayBuffer | Uint8Array) => Promise<unknown>
  render: () => Promise<unknown>
  goToSlide: (i: number) => Promise<unknown>
  getSlideCount: () => number
  destroy: () => void
}

export default function PptxPreview({ file, reloadKey }: PreviewProps) {
  const t = useT()
  const workspace = useAppStore((s) => s.workspace) ?? ''
  const { phase, reload } = useOfficeBytes(file, reloadKey)
  const [render, setRender] = useState<RenderPhase>('rendering')
  const [renderError, setRenderError] = useState('')
  const [slide, setSlide] = useState(0)
  const [total, setTotal] = useState(0)
  const [busy, setBusy] = useState(false)
  const canvasRef = useRef<HTMLCanvasElement>(null)
  const viewerRef = useRef<Viewer | null>(null)

  useEffect(() => {
    if (phase.kind !== 'ready') return
    let alive = true
    const canvas = canvasRef.current
    if (!canvas) return
    setRender('rendering')
    setRenderError('')
    setSlide(0)
    setTotal(0)
    ;(async () => {
      const mod = await import('pptxviewjs')
      const Ctor = (mod as unknown as { PPTXViewer?: new (o: Record<string, unknown>) => Viewer }).PPTXViewer
        ?? (mod as unknown as { default?: { PPTXViewer?: new (o: Record<string, unknown>) => Viewer } }).default?.PPTXViewer
      if (!Ctor) throw new Error('pptxviewjs 没有导出 PPTXViewer')
      const viewer = new Ctor({
        canvas,
        slideSizeMode: 'fit',
        backgroundColor: '#ffffff',
        enableThumbnails: false,
        // 首帧由我们显式 render() 触发；关掉自动首帧，避免 ready 之前闪一张空白画布。
        autoRenderFirstSlide: false,
      })
      viewerRef.current = viewer
      await viewer.loadFile(phase.bytes)
      if (!alive) return
      setTotal(viewer.getSlideCount())
      await viewer.render()
      if (alive) setRender('ready')
    })().catch((e: unknown) => {
      if (!alive) return
      setRender('failed')
      setRenderError(e instanceof Error ? e.message : String(e))
    })
    return () => {
      alive = false
      const v = viewerRef.current
      viewerRef.current = null
      try { v?.destroy() } catch { /* 库内部异常不该影响关标签 */ }
    }
  }, [phase])

  const goto = async (i: number) => {
    const v = viewerRef.current
    if (!v || busy) return
    const next = Math.max(0, Math.min(total - 1, i))
    if (next === slide) return
    setBusy(true)
    try {
      await v.goToSlide(next)
      setSlide(next)
    } catch (e) {
      setRender('failed')
      setRenderError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  const openFull = () => { void bridge?.openPath?.(file.path) }

  if (file.ext === 'ppt') {
    return <OfficeStatus kind="pptx" state="unsupported" filePath={file.path} reason={t('rp.preview.pptxLegacy')} onOpenFull={openFull} />
  }
  if (phase.kind === 'reading') {
    return <OfficeStatus kind="pptx" state="reading" filePath={file.path} />
  }
  if (phase.kind === 'failed') {
    return <OfficeStatus kind="pptx" state="failed" filePath={file.path} reason={phase.reason} onRetry={reload} onOpenFull={openFull} />
  }
  if (render === 'failed') {
    return <OfficeStatus kind="pptx" state="failed" filePath={file.path} reason={renderError || t('rp.preview.officeParseFailed')} onRetry={reload} onOpenFull={openFull} />
  }

  return (
    <div className="pv-office" data-office-kind="pptx" data-office-state={render} data-office-slide={slide} data-office-total={total}>
      <div className="pv-office-bar">
        <span title={t('rp.preview.pptxLimit')}>{t('rp.preview.officeApprox.pptx')}</span>
        <span className="pv-office-path mono" title={file.path}>{displayPath(file.path, workspace)}</span>
        {render === 'rendering' && <span className="pv-office-spin" aria-hidden="true">◌</span>}
      </div>
      <div className="pv-pptx-stage">
        <canvas ref={canvasRef} className="pv-pptx-canvas" width={1600} height={900} />
      </div>
      <div className="pv-pptx-nav">
        <button
          type="button" className="pv-office-btn" disabled={busy || slide <= 0}
          aria-label={t('rp.preview.pptxPrev')} onClick={() => void goto(slide - 1)}
        >‹</button>
        <span className="pv-pptx-page">
          {t('rp.preview.pptxPage').replace('{n}', String(slide + 1)).replace('{total}', String(Math.max(total, 1)))}
        </span>
        <button
          type="button" className="pv-office-btn" disabled={busy || slide >= total - 1}
          aria-label={t('rp.preview.pptxNext')} onClick={() => void goto(slide + 1)}
        >›</button>
        <span className="pv-pptx-limit" title={t('rp.preview.pptxLimit')}>!</span>
      </div>
    </div>
  )
}
