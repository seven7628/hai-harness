import type { WebTabInstance } from '../../store/useAppStore'
import './artifact.css'

export function ArtifactTabBar({
  tab,
  maximized,
  onToggleMaximize,
  onClose,
  onOpenSession,
}: {
  tab: WebTabInstance
  maximized: boolean
  onToggleMaximize: () => void
  onClose: () => void
  onOpenSession?: () => void
}) {
  const saved = tab.saved ?? null
  return (
    <div className="artifact-tabbar">
      <div className="artifact-tabbar__title" title={tab.title ?? tab.artifactId}>
        <span className="artifact-tabbar__type">{tab.type ?? '产物'}</span>
        <span className="artifact-tabbar__name">{tab.title ?? tab.artifactId ?? '产物'}</span>
      </div>
      <div className="artifact-tabbar__state">
        {saved === 'saving' ? '保存中…' : null}
        {saved === 'unsaved' ? '未保存' : null}
        {saved === 'reconnecting' ? '重连中…' : null}
        {saved === 'readonly' ? '只读' : null}
      </div>
      <div className="artifact-tabbar__actions">
        {onOpenSession ? (
          <button type="button" onClick={onOpenSession} title="打开产物会话">
            会话
          </button>
        ) : null}
        <button type="button" onClick={onToggleMaximize} title={maximized ? '还原 (Esc)' : '放大 (⌘⇧M)'}>
          {maximized ? '还原' : '放大'}
        </button>
        <button type="button" onClick={onClose} title="关闭">
          关闭
        </button>
      </div>
    </div>
  )
}
