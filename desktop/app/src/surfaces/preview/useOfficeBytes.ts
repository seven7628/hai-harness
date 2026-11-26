// 办公文档字节读取 Hook：docx / pptx / xlsx 三个渲染器共用。
//
// 为什么是「读回渲染进程」而不是沿用旧转换通道（受管 Python 转 HTML → 内嵌浏览器）：
//   · 用户要的是右栏面板里的一块内容，不是再开一条原生视图；
//   · 纯前端方案（docx-preview / pptxviewjs / SheetJS）必须拿到原始字节；
//   · 旧通道产物是 HTML（1 MiB 上限），与原始 OOXML 不是同一件事，也无法做页内样式/表格。
//
// 失败口径：任何失败（缺 IPC / 文件读不到 / data URL 解不开）都返回一个**可显示的原因**，
// 由渲染器画在面板里并提供重试 —— 不抛异常、不白屏。
import { useCallback, useEffect, useState } from 'react'
import { getHostTransport } from '../../transport/host'
import { useAppStore } from '../../store/useAppStore'
import type { FileRef } from './types'

export type OfficeBytesPhase =
  | { kind: 'reading' }
  | { kind: 'ready'; bytes: Uint8Array; mime: string }
  | { kind: 'failed'; reason: string }

/**
 * data URL → 字节。data URL 的 base64 段可能很大（上限见 electron/read-binary.ts），
 * 用 atob + 手写循环而不是 fetch(dataUrl)（后者会再复制一份 Blob，内存翻倍）。
 */
export function dataUrlToBytes(dataUrl: string): Uint8Array {
  const comma = dataUrl.indexOf(',')
  if (comma < 0) throw new Error('data URL 缺少 base64 段')
  const meta = dataUrl.slice(0, comma)
  if (!meta.includes(';base64')) throw new Error('data URL 不是 base64 编码')
  const bin = atob(dataUrl.slice(comma + 1))
  const out = new Uint8Array(bin.length)
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i)
  return out
}

/**
 * 读一个办公文件的字节；reload() 供失败面板的「重试」，reloadKey 供面板头部 ↻
 *（外部改盘后必须重读字节 —— file_preview 的响应只更新元信息，不经过这条通道）。
 */
export function useOfficeBytes(file: FileRef, reloadKey = 0): { phase: OfficeBytesPhase; reload: () => void } {
  const workspace = useAppStore((s) => s.workspace) ?? ''
  const [nonce, setNonce] = useState(0)
  const [phase, setPhase] = useState<OfficeBytesPhase>({ kind: 'reading' })
  const reload = useCallback(() => setNonce((n) => n + 1), [])

  useEffect(() => {
    let alive = true
    setPhase({ kind: 'reading' })
    ;(async () => {
      const transport = getHostTransport()
      if (typeof transport.fsReadBinary !== 'function') {
        throw new Error('当前桌面端没有 fs:read-binary 通道（文件字节读取）')
      }
      const r = await transport.fsReadBinary({ path: file.path, workspace })
      if (!alive) return
      if (!r?.ok || !r.dataUrl) throw new Error(r?.error || '办公文件读取失败')
      setPhase({ kind: 'ready', bytes: dataUrlToBytes(r.dataUrl), mime: r.mime || 'application/octet-stream' })
    })().catch((e: unknown) => {
      if (alive) setPhase({ kind: 'failed', reason: e instanceof Error ? e.message : String(e) })
    })
    return () => { alive = false }
  }, [file.path, workspace, nonce, reloadKey])

  return { phase, reload }
}
