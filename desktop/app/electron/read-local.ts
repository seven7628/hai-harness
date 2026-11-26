// read-local.ts — 「渲染进程给路径、主进程读盘」的**共同路径口径**。
//
// 为什么抽出来：图片（read-image.ts）和办公文档字节（read-binary.ts）走的是同一条
// 最小权限面 —— 相对路径必须锚定工作区、绝对路径放行、敏感目录先于存在性判定。
// 两份各写一遍，迟早出现「图片挡了 ..、办公文件没挡」这种只在一条通道上成立的边界。
//
// 这里只做**定位与基本校验**；MIME 白名单与大小上限属于各通道自己的语义。
import * as fs from 'node:fs'
import * as path from 'node:path'
import { isSensitiveFsPath } from './fs-guard'

export type LocalReadTarget =
  | { ok: true; target: string; size: number }
  | { ok: false; error: string }

/**
 * 解析并校验一个本地可读文件。
 *
 * kind 只用于错误文案（「图片」「办公文件」），让用户知道是哪条通路拒绝的。
 * 顺序刻意固定：路径 → 敏感目录 → 存在性 → 类型 —— 受保护路径连「在不在」都不该由这里回答。
 */
export function resolveLocalReadTarget(
  rawPath: string,
  workspace: string | undefined,
  kind: string,
): LocalReadTarget {
  const raw = String(rawPath ?? '')
  if (!raw) return { ok: false, error: 'path 为空' }
  const ws = String(workspace ?? '')
  let target: string
  if (path.isAbsolute(raw)) {
    target = path.resolve(raw) // 绝对路径不依赖 workspace（工作区外统一 open-file）
  } else {
    if (!ws || !path.isAbsolute(ws)) return { ok: false, error: 'workspace 为空' }
    const base = path.resolve(ws)
    target = path.resolve(base, raw)
    const rel = path.relative(base, target)
    if (rel === '..' || rel.startsWith('..' + path.sep) || path.isAbsolute(rel)) {
      return { ok: false, error: `${kind}路径在工作区外: ${raw}` }
    }
  }
  if (isSensitiveFsPath(target)) return { ok: false, error: '该路径受保护（含敏感凭据）' }
  let st: fs.Stats
  try {
    st = fs.statSync(target)
  } catch {
    return { ok: false, error: `${kind}文件不存在: ${target}` }
  }
  if (st.isDirectory()) return { ok: false, error: `${kind}路径是目录，不是文件: ${target}` }
  if (!st.isFile()) return { ok: false, error: `不是普通文件: ${target}` }
  return { ok: true, target, size: st.size }
}
