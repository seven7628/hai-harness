// 路径工具：右栏文件预览与活动聚合共用（PR-04 从 RightPanel 抽出）。
export function normalizeFilePath(path: string): string {
  return path.replaceAll('\\', '/').replace(/^\.\//, '')
}


/** toAbsPath：把「工作区相对」的路径还原成绝对路径（已经是绝对的原样返回）。
 *
 *  为什么读取通路必须有它：file_preview 对相对路径要 payload.workspace 来锚定，而那个值
 *  由「当前活跃工作区」推导 —— 只要它和这份文件产出的那个工作区不一致（跨工作区任务、
 *  Hub 的任务详情、恢复中的会话），bridge 就读不到，只回一条 command_response 错误。
 *  绝对路径不依赖任何锚点（bridge 的 resolveWorkspacePath 直接采用），把这条不确定性
 *  从**读取**通路上整个去掉。身份判定（fileKeyOf / sameFilePath）仍按归一化路径走，
 *  所以绝对/相对两种写法指向同一个标签、同一份缓存。 */
export function toAbsPath(path: string, ws: string | undefined): string {
  const n = normalizeFilePath(path)
  if (!n || n.startsWith('/') || !ws) return n
  return `${normalizeFilePath(ws).replace(/\/+$/, '')}/${n}`
}


export function sameFilePath(a: string | undefined, b: string | undefined, ws: string | undefined): boolean {
  if (!a || !b) return false
  const na = toRelIfInside(a, ws)
  const nb = toRelIfInside(b, ws)
  return na === nb
}


export function toRelIfInside(p: string, ws: string | undefined): string {
  const n = normalizeFilePath(p)
  if (!ws || !n.startsWith('/')) return n
  const w = normalizeFilePath(ws).replace(/\/+$/, '')
  if (n === w) return ''
  if (n.startsWith(w + '/')) return n.slice(w.length + 1)
  return n // 工作区外：保持绝对（与 activities 中工作区外条目的写法一致）
}


export function fileUrlToPath(url: string): string {
  if (!url.startsWith('file://')) return ''
  try {
    return decodeURIComponent(url.slice('file://'.length))
  } catch {
    return '' // 非法编码：交给调用方走「非 file://」分支（宁可少显示，不要抛错）
  }
}
