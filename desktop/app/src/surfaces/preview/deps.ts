// 预览依赖探测：把「这台机器上到底有没有文件字节通道 / 内嵌浏览器视图 / 媒体协议」变成注册表认识的状态。
//
// 为什么单列一个模块（R08b）：`requires` 的名册在 R08a 就立好了，但状态一直是常量「不可用」。
// 真值来自**运行环境**，而环境判定有两个消费方 —— 渲染器的命中（registry.missingDependencyReason
// 决定 Host 走 unavailable）与用户看到的理由文案。分散到渲染器里各写一遍，就会出现
// 「docx 说自己缺 fs:read-binary、pdf 说自己缺通道」这种同一根因两种说法。
//
// 判据取**能力面**而不是「有没有宿主桥」：
//   · files      → preload 真有 fsReadBinary（fs:read-binary：办公文档字节读盘）；
//   · embed      → preload 真有 embedOpenTarget + embedShow（WebContentsView 那条原生通道）。
// 这样「老版本桌面端缺某个 IPC」也能落到写明原因的位置，而不是白屏。
import { bridge } from '../../lib/bridge'
import { setDependencyStatus } from './registry'
import type { PreviewDependency } from './types'

/** 宿主桥的最小子集（只取判定要用的字段，避免这里 import 整份 DesktopApi）。 */
interface DesktopLike {
  embedOpenTarget?: unknown
  embedShow?: unknown
  // media（R08c）：URL 通道 + ffprobe 元信息。两个都在才算可用 —— 只有 probe 没有 URL
  // 等于「知道时长但放不了」，只有 URL 没有 probe 是「能放但不知道是什么」，都该如实说。
  mediaUrl?: unknown
  mediaProbe?: unknown
  // files（2026-11 办公预览纯前端化）：主进程的办公文档字节通道。docx-preview /
  // pptxviewjs / SheetJS 都在渲染进程解析，没有这条 IPC 就等于没有原料。
  fsReadBinary?: unknown
}

const isFn = (v: unknown): boolean => typeof v === 'function'

/** 缺依赖的理由。诊断文案（与 bridge 的 error 同口径，不走 i18n，见 types.DependencyStatus）。 */
const REASONS: Record<PreviewDependency, string> = {
  media: '缺媒体协议：音视频需要 hai-media://（Range）通道，当前环境没有',
  embed:
    '缺内嵌浏览器视图：pdf 由 Chromium 自带的 PDF viewer 渲染，它只存在于原生 WebContentsView'
    + '（embedOpenTarget/embedShow），浏览器预览模式没有这条通道',
  files:
    '缺文件字节通道：docx/pptx/xlsx 现在由渲染进程内的 docx-preview / pptxviewjs / SheetJS 解析，'
    + '需要桌面端的 fs:read-binary（读盘 → data URL）；当前环境没有这条 IPC',
}

/**
 * 探测并写入依赖状态。幂等、纯读环境，可在任意线程/时机调用。
 *
 * 传 `desktop` 只为测试与探针（默认取模块私有桥 src/lib/bridge.ts 的快照）——判断完不保留引用，
 * 环境变了再调一次即可。
 */
export function detectPreviewDeps(
  desktop: DesktopLike | undefined = bridge ?? undefined,
): void {
  const embed = !!desktop && isFn(desktop.embedOpenTarget) && isFn(desktop.embedShow)
  // media 的两条 IPC 都在 preload 里才放行（老版本桌面端缺 media:url 也能落到占位）
  const media = !!desktop && isFn(desktop.mediaUrl) && isFn(desktop.mediaProbe)
  const files = !!desktop && isFn(desktop.fsReadBinary)
  setDependencyStatus('embed', embed ? { ok: true } : { ok: false, reason: REASONS.embed })
  setDependencyStatus('media', media ? { ok: true } : { ok: false, reason: REASONS.media })
  setDependencyStatus('files', files ? { ok: true } : { ok: false, reason: REASONS.files })
}

/** 依赖缺失时的理由文案（探针与测试要用同一份，不另抄一遍）。 */
export function dependencyReason(dep: PreviewDependency): string {
  return REASONS[dep]
}
