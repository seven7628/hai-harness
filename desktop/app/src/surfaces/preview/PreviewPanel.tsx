// `file` 标签的 mode='preview' 面板：内容读取 + 渲染器宿主（R08a / PR-08 第一半）
//
// 与 FilePreviewTab 的分工（fileSurface 按 tab.mode 分发）：
//   · source  —— 文件活动列表 + 最终文件（既有组件，一行没改）
//   · edit    —— 内嵌编辑器（PR-05b，一行没改）
//   · preview —— **本组件**：只有一个目的，把这份文件按渲染器注册表显示出来
//
// 为什么不复用 FilePreviewTab：那个面板的一半是「文件活动 + diff 定位」，preview 模式不需要
// 也不该显示它（否则同一个文件的两个标签长得一样，用户分不清）。反过来，本组件也不去动
// FilePreviewTab 的任何一条分支 —— 这正是 R08a「旧路径保留」的口径。
//
// 内容来源与既有预览**完全同一条**：store.filePreviews（file_preview 命令的响应，按
// 归一化路径缓存，缺了经 ensureFilePreview 补拉）。不新开命令、不改 file_preview 语义（F33-F36）。
import { useEffect, useMemo, useState } from 'react'
import { fileKeyOf, useAppStore } from '../../store/useAppStore'
import { useT } from '../../i18n'
import { displayPath } from '../../lib/localAsset'
import { PreviewHost } from './PreviewHost'
import { useFileRefresh } from '../../components/useFileRefresh'
import { FileReadError } from '../../components/FileReadError'
import { fileRefOf } from './registry'

export function PreviewPanel({ path, tabId }: { path?: string; tabId?: string }) {
  const t = useT()
  const workspace = useAppStore((s) => s.workspace)
  const filePreviews = useAppStore((s) => s.filePreviews)
  const filePreviewErrors = useAppStore((s) => s.filePreviewErrors)
  const ensureFilePreview = useAppStore((s) => s.ensureFilePreview)
  const filePreview = useMemo(
    () => (path ? filePreviews[fileKeyOf(path, workspace)] : undefined),
    [filePreviews, path, workspace],
  )
  // 头部 ↻（与 FilePreviewTab 同一个 hook / 同一个 store 动作）：预览标签没有工具条，
  // 内容又是打开时那一份快照 —— agent 或外部编辑器改盘后只能靠它重读。
  const { refreshing, refresh } = useFileRefresh(path)
  // office 渲染器自己读字节：↻ 必须同时把「重读」信号传下去（见 PreviewProps.reloadKey）。
  // 文本类渲染器不吃这个值 —— 它们的 content 会随 file_preview 响应换引用。
  const [reloadKey, setReloadKey] = useState(0)
  // 缓存缺失 → 补拉（切工作区清空 / 被上限淘汰 / 重启恢复出来的标签都会走到）
  useEffect(() => {
    if (path && !filePreview) ensureFilePreview(path)
  }, [path, filePreview, ensureFilePreview])
  // 身份与 size 都取决于内容是否已到；都做成原始依赖，避免每帧一个新对象撑爆下游 effect。
  const size = filePreview?.content.length ?? 0
  const binary = filePreview?.binary
  const file = useMemo(() => fileRefOf(path ?? '', size, binary), [path, size, binary])

  // 根节点与 FilePreviewTab 同一个约定（.file-activity-panel）：`.right-body.file-mode` 是
  // flex 行，直接把 .file-source 塞进去会被按内容宽度收缩（实测：代码面只占 350px，右侧
  // 一片空），而 `flex: 1` 那条既有规则只挂在 .file-activity-panel 上。
  return (
    <div className="file-activity-panel">
      {!path
        ? <div className="file-activity-empty">{t('rp.preview.noPath')}</div>
        : (
          <div className="file-source" data-preview-mode="preview">
            <div className="file-source-meta mono">
              <span className="file-source-meta-t">
                {displayPath(path, workspace)}
                {filePreview && !filePreview.binary
                  ? ` · ${t('rp.file.lines').replace('{n}', String(filePreview.lines))}${filePreview.truncated ? t('rp.file.truncated') : ''}`
                  : ''}
              </span>
              <button
                className="file-refresh"
                data-busy={refreshing ? '1' : undefined}
                disabled={refreshing}
                onClick={() => { setReloadKey((n) => n + 1); refresh() }}
                title={t('rp.file.refreshHint')}
                aria-label={t('rp.file.refreshHint')}
              >↻</button>
            </div>
            {filePreview
              ? <PreviewHost file={file} tabId={tabId} reloadKey={reloadKey} content={filePreview.content} truncated={filePreview.truncated} />
              : (() => {
                // 读失败过就说清楚（+ 重试），别把「读不到」画成「还在读」。
                const err = path ? filePreviewErrors[fileKeyOf(path, workspace)] : ''
                return err
                  ? <FileReadError path={path ?? ''} err={err} />
                  : <div className="file-activity-empty">{t('rp.file.reading')}</div>
              })()}
          </div>
        )}
    </div>
  )
}
