// 办公三件套共用的状态面板：读取中 / 排版中 / 失败 / 不支持的旧格式。
//
// 为什么抽一个组件：三个渲染器的失败出口必须**长得一样**（同一句「重试」、同一个
// 「用完整应用打开」出口）。各写一份的结果是 docx 能重试、pptx 不能 —— 用户会认为
// 是某一种格式坏了，而不是同一个通路在报错。
import { useT } from '../../../i18n'
import { displayPath } from '../../../lib/localAsset'
import { useAppStore } from '../../../store/useAppStore'

export type OfficeShellState = 'reading' | 'rendering' | 'failed' | 'unsupported'

export default function OfficeStatus({
  kind,
  state,
  filePath,
  reason,
  onRetry,
  onOpenFull,
}: {
  kind: 'docx' | 'pptx' | 'xlsx'
  state: OfficeShellState
  filePath: string
  reason?: string
  onRetry?: () => void
  onOpenFull?: () => void
}) {
  const t = useT()
  const workspace = useAppStore((s) => s.workspace) ?? ''
  const busy = state === 'reading' || state === 'rendering'
  const title = state === 'reading'
    ? t('rp.preview.officeReading')
    : state === 'rendering'
      ? t('rp.preview.officeRendering')
      : state === 'unsupported'
        ? t('rp.preview.officeUnsupported')
        : t('rp.preview.officeReadFailed')
  return (
    <div className="pv-office" data-office-kind={kind} data-office-state={state} role="status">
      <div className="pv-office-bar">
        {busy && <span className="pv-office-spin" aria-hidden="true">◌</span>}
        <span>{title}</span>
        <span className="pv-office-path mono" title={filePath}>{displayPath(filePath, workspace)}</span>
      </div>
      <div className={state === 'failed' || state === 'unsupported' ? 'pv-office-hint pv-error' : 'pv-office-hint'}>
        {reason || (busy ? t(`rp.preview.officeApprox.${kind}`) : '')}
      </div>
      {(onRetry || onOpenFull) && (
        <div className="pv-office-acts">
          {onRetry && state === 'failed' && (
            <button type="button" className="pv-office-btn" onClick={onRetry}>{t('rp.preview.officeRetry')}</button>
          )}
          {onOpenFull && (
            <button type="button" className="pv-office-btn" onClick={onOpenFull}>{t('rp.preview.officeOpenFull')}</button>
          )}
        </div>
      )}
    </div>
  )
}
