import { useState } from 'react'
import { useAppStore, type WebTabInstance } from '../../store/useAppStore'
import type { PlatformApi } from '../../platform/types'
import './artifact.css'

export function ArtifactStatus({ tab, platform }: { tab: WebTabInstance; platform: PlatformApi }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(tab.error ?? null)
  const patchTab = useAppStore((s) => s.patchTab)

  const retry = async () => {
    if (busy) return
    setBusy(true)
    setError(null)
    const r = await platform.reopen(tab.id)
    if (!r.ok) {
      setError(r.error ?? r.code ?? '重新打开失败')
    } else {
      // 新的池身份来自 reopen；旧 viewId 已经随崩溃视图销毁，留着只会让下一次
      // activate/rect 打到不存在的视图上。
      patchTab(tab.id, { status: 'ready', error: undefined, viewId: r.data?.viewId ?? tab.viewId })
    }
    setBusy(false)
  }

  return (
    <div className="artifact-status" role="alert">
      <div className="artifact-status__title">产物打不开</div>
      <div className="artifact-status__message">{error ?? '类型服务或页面没有启动。'}</div>
      <div className="artifact-status__actions">
        <button type="button" onClick={retry} disabled={busy}>
          {busy ? '正在重试…' : '重试'}
        </button>
      </div>
    </div>
  )
}
