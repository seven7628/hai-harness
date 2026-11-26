// docx 渲染器：docx-preview 在**渲染进程内**把 Word 文档排成 HTML（2026-11 办公预览纯前端化）。
//
// 与旧 office.tsx 的区别：不再走受管 Python 转换（office_preview / 1 MiB HTML 上限），
// 而是主进程 fs:read-binary 读原始字节 → docx-preview 直接解析 OOXML。代价是保真度：
// 版式、页眉页脚、脚注是**语义近似**，不是 LibreOffice 级排版；面板顶部固定一条能力提示。
//
// 失败出口三条，缺一不可：
//   · 读文件失败（缺 IPC / 文件不存在 / 超过 32MiB）→ 面板内写原因 + 重试；
//   · 解析失败（损坏 / 不是真的 docx）→ 同一块面板 + 用完整应用打开；
//   · 旧版 .doc（OLE2）→ 不读字节，直接说清楚「纯前端方案读不了」。
import { useEffect, useRef, useState } from 'react'
import { useT } from '../../../i18n'
import { bridge } from '../../../lib/bridge'
import { displayPath } from '../../../lib/localAsset'
import { useAppStore } from '../../../store/useAppStore'
import type { PreviewProps } from '../types'
import { useOfficeBytes } from '../useOfficeBytes'
import OfficeStatus from './OfficeStatus'

type RenderPhase = 'rendering' | 'ready' | 'failed'

export default function DocxPreview({ file, reloadKey }: PreviewProps) {
  const t = useT()
  const workspace = useAppStore((s) => s.workspace) ?? ''
  const { phase, reload } = useOfficeBytes(file, reloadKey)
  const [render, setRender] = useState<RenderPhase>('rendering')
  const [renderError, setRenderError] = useState('')
  const hostRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (phase.kind !== 'ready') return
    let alive = true
    const host = hostRef.current
    if (!host) return
    setRender('rendering')
    setRenderError('')
    host.innerHTML = ''
    ;(async () => {
      // 渲染器模块是懒加载的（loader.ts 已缓存组件）；docx-preview 本体再按需 import，
      // 保证不打开 docx 时这块解析器不进任何首屏 chunk。
      const { renderAsync } = await import('docx-preview')
      const blob = new Blob([phase.bytes as unknown as BlobPart], { type: phase.mime })
      await renderAsync(blob, host, host, {
        className: 'docx',
        inWrapper: true,
        breakPages: true,
        // 不忽略宽高：保留 Word 的页面尺寸（A4/Letter），右栏横向滚动也比压扁真实。
        ignoreWidth: false,
        ignoreHeight: false,
        ignoreFonts: false,
        useBase64URL: true,
        renderHeaders: true,
        renderFooters: true,
        renderFootnotes: true,
        renderEndnotes: true,
        renderComments: false,
        renderChanges: false,
        renderAltChunks: false,
        trimXmlDeclaration: true,
        hideWrapperOnPrint: true,
        ignoreLastRenderedPageBreak: false,
        debug: false,
        experimental: false,
      })
      if (alive) setRender('ready')
    })().catch((e: unknown) => {
      if (!alive) return
      setRender('failed')
      setRenderError(e instanceof Error ? e.message : String(e))
    })
    return () => {
      alive = false
      // docx-preview 把页面与 <style> 都塞进 host；卸载时必须清掉，否则下一次
      // 渲染会叠加两套页面样式（实测：重试后页宽翻倍）。
      if (host) host.innerHTML = ''
    }
  }, [phase])

  const openFull = () => { void bridge?.openPath?.(file.path) }

  // 旧版 .doc：docx-preview 只认 OOXML（zip），OLE2 会解析失败。在读字节之前就拦住，
  // 给出「为什么 + 出口」，而不是让用户看一条 JSZip 的报错。
  if (file.ext === 'doc') {
    return <OfficeStatus kind="docx" state="unsupported" filePath={file.path} reason={t('rp.preview.docxLegacy')} onOpenFull={openFull} />
  }

  if (phase.kind === 'reading') {
    return <OfficeStatus kind="docx" state="reading" filePath={file.path} />
  }
  if (phase.kind === 'failed') {
    return <OfficeStatus kind="docx" state="failed" filePath={file.path} reason={phase.reason} onRetry={reload} onOpenFull={openFull} />
  }
  if (render === 'failed') {
    return <OfficeStatus kind="docx" state="failed" filePath={file.path} reason={renderError || t('rp.preview.officeParseFailed')} onRetry={reload} onOpenFull={openFull} />
  }

  return (
    <div className="pv-office" data-office-kind="docx" data-office-state={render} data-office-page-mode="document">
      <div className="pv-office-bar">
        <span>{t('rp.preview.officeApprox.docx')}</span>
        <span className="pv-office-path mono" title={file.path}>{displayPath(file.path, workspace)}</span>
        {render === 'rendering' && <span className="pv-office-spin" aria-hidden="true">◌</span>}
      </div>
      <div className="pv-docx-scroll">
        <div className="pv-docx-host" ref={hostRef} />
      </div>
    </div>
  )
}
