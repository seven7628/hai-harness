import { useState } from 'react'
import { useAppStore, type WebTabInstance } from '../../store/useAppStore'
import type { PlatformApi } from '../../platform/types'
import './artifact.css'

// 裸 code 也要能看懂：老壳/桥侧只回 code 时，用户至少知道下一步做什么。
const CODE_HINT: Record<string, string> = {
  NEED_CLOSE: '同时打开的产物页太多（每个都在独立进程里）：先关掉一个产物标签再试。',
  PLATFORM_STARTING: '产物服务正在启动，等几秒再点重试。',
  PLATFORM_DOWN: '产物服务没在运行：重试，或重启应用。',
  OWNED_BY_OTHER: '这个产物正被另一个会话打开，稍后再试。',
  NO_WINDOW: '窗口还没就绪，稍后重试。',
}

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
      <div className="artifact-status__message">{error ? (CODE_HINT[error] ?? error) : '类型服务或页面没有启动。'}</div>
      <div className="artifact-status__actions">
        <button type="button" onClick={retry} disabled={busy}>
          {busy ? '正在重试…' : '重试'}
        </button>
      </div>
    </div>
  )
}
