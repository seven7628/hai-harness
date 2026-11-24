// 文件内容的「刷新」交互（右键菜单的「刷新」是 store 动作；这里是面板头部 ↻ 的那个按钮）
//
// 为什么抽成 hook（2026-11 用户要求「文件面板头部加一个 ↻」）：文件面板有**两个头部** ——
// FilePreviewTab 的独立大视图（.file-inspector-head，source/diff 标签）与 PreviewPanel 的
// 元信息行（mode='preview'）。两处按钮必须是同一条语义（同一个 store 动作）与同一套
// 「刷新中」判断，各写一遍必然漂移。
//
// 刷新态从哪来：store 的 refreshFilePreview 是**发完即忘**（响应由 dispatchEvent 统一写回
// 缓存）。所以这里靠两个信号收敛：① 缓存条目换了引用（内容回来，成功与否都算一次往返）；
// ② 超时兜底（请求根本没回来时按钮不能永远灰着）。
import { useEffect, useRef, useState } from 'react'
import { fileKeyOf, useAppStore } from '../store/useAppStore'

/** 刷新态的兜底时长：正常一次 file_preview 是毫秒级，超过这个数就是「没回来」。 */
const REFRESH_BUSY_TIMEOUT_MS = 2500

export function useFileRefresh(path: string | undefined): { refreshing: boolean; refresh: () => void } {
  const refreshFilePreview = useAppStore((s) => s.refreshFilePreview)
  // 只订阅**这一条**缓存（不是整个 filePreviews 映射）：拖动/写入别的文件不该让本面板重渲染。
  const preview = useAppStore((s) => (path ? s.filePreviews[fileKeyOf(path, s.workspace)] : undefined))
  const [refreshing, setRefreshing] = useState(false)
  const prev = useRef(preview)
  useEffect(() => {
    if (prev.current === preview) return
    prev.current = preview
    setRefreshing(false)
  }, [preview])
  useEffect(() => {
    if (!refreshing) return
    const timer = window.setTimeout(() => setRefreshing(false), REFRESH_BUSY_TIMEOUT_MS)
    return () => window.clearTimeout(timer)
  }, [refreshing])
  const refresh = () => {
    if (!path) return
    refreshFilePreview(path)
    setRefreshing(true)
  }
  return { refreshing, refresh }
}
