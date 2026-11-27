import { useAppStore } from '../../store/useAppStore'

/**
 * 产物关闭确认。
 *
 * 未保存状态的真值在 main 的视图池（Shell 通过 shell.event saved 上报），renderer
 * 只知道 `saved` 镜像。所以这里不自己判断，只在 `platform.close` 回 NEEDS_CONFIRM 时出现；
 * 文案也不再承诺「保存」——P0 没有平台级 save 命令，续写保存走 Shell 自己的 ⌘S。
 */
export function ArtifactCloseConfirm() {
  const ask = useAppStore((s) => s.artifactClose)
  const cancel = useAppStore((s) => s.cancelArtifactClose)
  const confirm = useAppStore((s) => s.confirmArtifactClose)
  if (!ask) return null
  return (
    <div className="editor-confirm-backdrop" onClick={cancel}>
      <div
        className="editor-confirm"
        role="dialog"
        aria-modal="true"
        aria-label="产物有未保存的修改"
        onClick={(e) => e.stopPropagation()}
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.stopPropagation()
            cancel()
          }
        }}
      >
        <div className="editor-confirm-title">产物有未保存的修改</div>
        <div className="editor-confirm-file mono">{ask.title}</div>
        <div className="editor-confirm-more">关闭会丢掉还没保存的编辑。</div>
        <div className="editor-confirm-acts">
          <button className="editor-btn" onClick={cancel} autoFocus>
            取消
          </button>
          <button className="editor-btn danger" onClick={confirm}>
            放弃修改并关闭
          </button>
        </div>
      </div>
    </div>
  )
}
