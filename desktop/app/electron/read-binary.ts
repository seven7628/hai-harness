// read-binary.ts — 右栏办公文档预览的**字节通道**：docx/pptx/xlsx → data URL。
//
// 为什么需要一条新 IPC 而不是复用 fs:read-image：
//   · read-image 的 MIME 白名单只有图片，办公文件会被它按「不是图片」拒绝；
//   · 前端渲染（docx-preview / pptxviewjs / SheetJS）必须在**渲染进程**拿到原始字节，
//     旧的 office_preview 转换通道（已删除）给的是 HTML、且有 1 MiB 上限，不是同一件事；
//   · 走 file:// 或 hai-media:// 会被 Chromium 的 scheme 隔离拦住（dev 模式 renderer 是
//     http://localhost），所以只能由主进程读盘、以 data URL 交给渲染进程。
//
// 安全口径与 read-image **同一份**（resolveLocalReadTarget）：相对路径锚定工作区、挡 ..
// 逃逸；绝对路径放行（工作区外的文件也要能预览）；敏感目录先于存在性判定。
// 这里多两道自己的闸：扩展名白名单（只给办公文档，不变成通用文件读取器）与 32MiB 上限
//（base64 膨胀 4/3；再大的文件该走原生完整应用，而不是把 IPC 和渲染进程内存撑爆）。
import * as fs from 'node:fs'
import * as path from 'node:path'
import { resolveLocalReadTarget } from './read-local'

/**
 * 单文件上限 32MiB。为什么不是 8MiB（图片那条）：带图的 30 页 PPT 轻松超过 10MiB，
// 而 pptxviewjs 本身能处理这个量级；32MiB 之后 base64 字符串已 43MiB，渲染进程会开始卡。
 */
export const MAX_BINARY_BYTES = 32 * 1024 * 1024

const BINARY_MIMES: Record<string, string> = {
  '.docx': 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
  '.docm': 'application/vnd.ms-word.document.macroEnabled.12',
  '.pptx': 'application/vnd.openxmlformats-officedocument.presentationml.presentation',
  '.pptm': 'application/vnd.ms-powerpoint.presentation.macroEnabled.12',
  '.xlsx': 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
  '.xlsm': 'application/vnd.ms-excel.sheet.macroEnabled.12',
  // SheetJS 能读 BIFF8；.doc/.ppt 是 OLE2，纯前端方案（docx-preview/pptxviewjs）读不了，
  // 故刻意不放进白名单 —— 让渲染器在「读之前」就给出明确原因，而不是读进来再解析失败。
  '.xls': 'application/vnd.ms-excel',
}

/** 扩展名 → 办公文档 mime（大小写不敏感）；非白名单 → null。 */
export function binaryMimeFor(p: string): string | null {
  return BINARY_MIMES[path.extname(String(p ?? '')).toLowerCase()] ?? null
}

export type BinaryReadResult =
  | { ok: true; dataUrl: string; mime: string; bytes: number }
  | { ok: false; error: string }

/**
 * 读本地办公文档 → data URL。任何失败都回 { ok:false, error }（调用方是渲染层，接不了异常）。
 *
 * 注意：这里**不做格式合法性校验**（不嗅探 ZIP 头）。扩展名只决定「允许读哪类文件」，
 * 真正的解析交给渲染器，失败时它会把原因写在面板里 —— 与 bridge 预览通路同一口径。
 */
export function readBinaryAsDataUrl(
  req: { path: string; workspace?: string },
  opts?: { maxBytes?: number },
): BinaryReadResult {
  const resolved = resolveLocalReadTarget(req?.path, req?.workspace, '办公文件')
  if (!resolved.ok) return resolved
  const { target, size } = resolved
  const mime = binaryMimeFor(target)
  if (!mime) return { ok: false, error: `不是可读取的办公文件: ${target}` }
  const maxBytes = opts?.maxBytes ?? MAX_BINARY_BYTES
  if (size > maxBytes) return { ok: false, error: `办公文件过大: ${size} 字节（上限 ${maxBytes} 字节）` }
  let buf: Buffer
  try {
    buf = fs.readFileSync(target)
  } catch (e) {
    return { ok: false, error: (e as NodeJS.ErrnoException).message }
  }
  return { ok: true, dataUrl: `data:${mime};base64,${buf.toString('base64')}`, mime, bytes: buf.length }
}
