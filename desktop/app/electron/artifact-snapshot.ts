// artifact-snapshot.ts — 画布整页快照服务（主进程，P0）
//
// 一句话：给定「工作区 + 产物 + 版本 + 入口 + 视口」，产出一张**整页**图片并落盘缓存。
//
// 为什么必须有这个文件（而不是复用 artifact-cover.ts）：
//   · cover 是 640×400 的**首屏裁切**；画布节点要的是「这个宽度下整页长什么样」——
//     手机页在 640×400 里几乎什么都看不到（计划 §1.3 第 1 条）；
//   · cover 的字节上限是 120KB（COVER_MAX_BYTES），整页图是 0.6–8MB 量级，沿用会把
//     文字和 1px 边框先糊掉（计划 §4.3.5 末段明写「不要沿用 120KB」）；
//   · cover 用 capturePage()，只能拿到可视区；整页必须走 CDP 的
//     Page.getLayoutMetrics + Page.captureScreenshot(captureBeyondViewport)
//     （与 embed.ts 的 captureEntryFullPage 同一个手法，计划 §4.6.8）。
//
// 四条硬约束（每条都有对应测试）：
//   ① **整页，不是首屏**：输出高度 = documentHeight（≥ 视口高），永不裁切。放不下时按
//      比例**缩放整页**（长边 16384 / 总像素 16MP / 字节 8MB 三道闸），把 scaling 写进
//      回执（scaled / scale）。宁可整张变小，也不给用户半页。
//   ② **尺寸可预测**：输出像素 = viewport.w×dpr × documentHeight×dpr（缩放后同比例）。
//      为了不受宿主屏幕 DPR 影响，一律用 Emulation.setDeviceMetricsOverride 把页面的
//      devicePixelRatio 钉成请求的 dpr —— 否则 Retina 机器上 1x 快照会悄悄变成 2x
//      （实测：不钉 DPR 时 393 宽的页在 2x 屏上截出 786 宽，画的又是同一版式）。
//   ③ **路径不许逃**：缓存只写 <artifactsRoot>/<id>/v<N>/snapshots/（计划 §2.5 / §4.3.5，
//      与 cover.png 同级）。artifactId / version / entry 全部先校验，落盘前再 realpath
//      复核一次，越界一律拒绝（不「就近找个地方写」）。
//   ④ **失败是回执，不是异常**：快照是画布的显示层，一次失败只该降级成 skeleton，
//      不能把主进程的 IPC 打崩（与 artifact-cover 同一口径）。
//
// 版本口径（必须说清楚，否则下一个人会以为这里是 bug）：
//   · 请求的 version 必须 > 0，并且**入口必须出现在该版本的 manifest.json 里**
//     （ENTRY_MISSING）—— 这条保证「拍的是用户钉住的那一版」，而不是 latest 漂移后的内容；
//   · 但**渲染源是全局源码树**（<artifactsRoot>/<entry>），不是版本 blob。理由与 cover 完全相同：
//     版本库里每个文件是独立 blob（内容寻址、没有目录结构），`boards/home.html` 里的
//     `<link href="assets/app.css">` 在那里解析不到，截出来是一张没有样式的白页。
//     要让快照严格等于 vN 的字节，需要一个能按目录服务的 URL（计划里的 resolveUrl）：
//     captureSnapshot 的第二参数就是那个口子，P0 不接通（见文件末尾「残留风险」）。
//
// 传输口径（§4.6.8 的取舍）：回执给**落盘 path**（+ 小图的 dataUrl 兼容），不给 URL。
// 现有 `hai-media://` 的扩展名白名单与 Go 的编解码矩阵是同一批（media-protocol.test.ts
// 有一条逐字比对），加图片扩展名会让那条测试红、也会把「媒体」协议变成「任意图片」通道；
// 而新造一条协议是明确禁止的。所以 URL 通道**推迟**：渲染层当前可以直接用已有的
// `fs:read-image`（readImageAsDataUrl，≤8MB，含 .webp/.png）把 path 变成 data URL，或者等
// 集成期把 `hai-media` 的图片扩展名与 Go 矩阵一起扩（一处改、两处测）。
//
// 运行：node 侧纯逻辑（key / 校验 / 尺寸与预算决策 / 索引 / 淘汰）不 import Electron，
// 用一个惰性 import 的 Electron 句柄——所以 artifact-snapshot.test.ts 能在纯 Node 里跑。

import { createHash } from 'node:crypto'
import * as fs from 'node:fs'
import * as fsp from 'node:fs/promises'
import * as os from 'node:os'
import * as path from 'node:path'
import { pathToFileURL } from 'node:url'

// —— 常量（全部是「产品合同」的一部分，改这里要同步计划 §2.2 / §4.3.2 / §4.6.8）——

/** 整页图硬字节预算（计划 §4.3.5 / §4.6.8）。**不是** cover 的 120KB。 */
export const SNAPSHOT_MAX_BYTES = 8 * 1024 * 1024
/** 长边上限（与 embed.ts 的 captureEntryFullPage 同一口径，计划 §4.6.8）。 */
export const SNAPSHOT_MAX_SIDE = 16384
/**
 * 真正生效的长边上限 = 规格减 64px。
 *
 * 为什么要留这 64px：GPU 的 `max_texture_size` 正好是 16384，而"等于上限"的那一档
 * 会让合成器直接回**空图**（实测 Electron 33 / macOS：16320 正常、16384 输出 0 字节，
 * 日志是 `Invalid size=...x16384, max_texture_size=16384`）。与其让最长的那些页面
 * 恰好撞死，不如统一缩到 16320 —— 少 0.4% 的像素，换"永远有图"。
 */
export const SNAPSHOT_TEXTURE_SAFE_SIDE = SNAPSHOT_MAX_SIDE - 64
/** 总像素上限：8MB 字节预算之外的第二道内存闸。 */
export const SNAPSHOT_MAX_PIXELS = 16 * 1024 * 1024
/** 单次采集总超时（计划 §4.6.6）。 */
export const SNAPSHOT_TIMEOUT_MS = 20_000
/** 批量上限（计划 §4.6.3）。 */
export const SNAPSHOT_BATCH_MAX = 24
/** 并发（= 计划 §4.3.2 的「2 个离屏窗口」）。 */
export const SNAPSHOT_CONCURRENCY = 2
/** 小图直接带 dataUrl 的上限（计划 §4.6.8：≤1.2MB 可走 data:）。 */
export const SNAPSHOT_DATA_URL_MAX_BYTES = 1_200_000
/** 每产物的磁盘缓存条数上限（计划 §4.3.2：200/产物）。 */
export const SNAPSHOT_PER_ARTIFACT_MAX = 200
/** 全局磁盘预算缺省值（计划 §4.3.2：2GB）。 */
export const SNAPSHOT_DEFAULT_BUDGET_BYTES = 2 * 1024 * 1024 * 1024

/** 视口宽高范围（计划 §2.2：w 160..4096、h 120..8192，超范围 = VIEWPORT_UNSUPPORTED）。 */
export const SNAPSHOT_VIEWPORT_MIN_W = 160
export const SNAPSHOT_VIEWPORT_MAX_W = 4096
export const SNAPSHOT_VIEWPORT_MIN_H = 120
export const SNAPSHOT_VIEWPORT_MAX_H = 8192

/** 整页快照的默认 dpr（§2.2：full 默认 1x；2x/3x 只在选中/高缩放时按需）。 */
export const SNAPSHOT_DEFAULT_DPR = 1
/** WebP 质量（任务口径 q80；CDP 支持 `format: 'webp'`，实测 Electron 33 可用）。 */
export const SNAPSHOT_WEBP_QUALITY = 80
/** 最后的降级格式（§4.6.8：WebP 之后才 JPEG q85）。 */
export const SNAPSHOT_JPEG_QUALITY = 85
/** 字节超预算时最多缩几轮（每轮按 sqrt 比例直接到位，2 轮通常就够）。 */
export const SNAPSHOT_MAX_DOWNSCALES = 3
/** 缩放的下限：再小就没有信息量了，宁可回 SNAPSHOT_TOO_LARGE。 */
export const SNAPSHOT_MIN_SCALE = 0.1

/** 页面落定后额外等一拍（ms）：字体/图片解码/首帧合成都在这之后稳定。 */
const SETTLE_MS = 150
/** 页面加载超时（ms）：整次采集还有 SNAPSHOT_TIMEOUT_MS 兜底。 */
const LOAD_TIMEOUT_MS = 15_000

/** 快照缓存目录名（= 计划 §4.3.5 的 `snapshots/`）。 */
const SNAPSHOTS_DIR = 'snapshots'
/** 本地缓存索引（只放「键 → 文件/尺寸/最后访问」，删掉可重建，不进 manifest）。 */
const INDEX_FILE = 'index.json'

/**
 * 缓存文件名白名单。
 *
 * 这是 prune 的**删除闸**：只有逐字符合这个形状的文件才可能被 unlink。索引文件是可写的，
 * 一旦它被写坏（或被手工改成 `../../etc/passwd`），没有这道闸 prune 就成了任意删除原语。
 */
const SNAPSHOT_FILE_RE = /^[0-9a-f]{16}-\d{1,6}x\d{1,6}@[123]\.(?:webp|png|jpg)$/

/** 产物 id 的形状（与 Go 的 artifactIDPrefix + main.ts 的既有口径一致）。 */
const ARTIFACT_ID_RE = /^art_[A-Za-z0-9]{1,64}$/

/** 动画/过渡/光标冻结：同一页面必须截出同一张图（否则哈希抖动 → 缓存永不命中）。 */
const FREEZE_CSS =
  '*{animation:none!important;transition:none!important;caret-color:transparent!important}' +
  '::-webkit-scrollbar{display:none!important}'

// —— 类型 ——

export type SnapshotScheme = 'light' | 'dark'
export type SnapshotFit = 'responsive' | 'fit' | 'fill'
export type SnapshotCapture = 'full' | 'viewport'
export type SnapshotMime = 'image/webp' | 'image/png' | 'image/jpeg'

/** 设计视口（计划 §2.2）。full 截图时 `h` 是**最小高度**，不是图高。 */
export interface SnapshotViewport {
  /** 设计视口宽（CSS px），160..4096 */
  w: number
  /** 设计视口高（CSS px），120..8192；capture='full' 时是最小高度 */
  h: number
  /** 栅格密度，缺省 1（整页 full 默认 1x，见 §2.2） */
  dpr?: 1 | 2 | 3
  /** 取景方式（本服务只影响缓存键；不改变像素） */
  fit?: SnapshotFit
  /** 取景范围：只有 'full' 被接受（本服务的存在理由就是整页） */
  capture?: SnapshotCapture
  /** 视口截图的滚动位置（full 时恒 0） */
  scrollY?: number
}

export interface SnapshotRequest {
  /** 活动工作区（宿主身份/审计；全局库之后**不再**是产物路径的根） */
  workspace: string
  /**
   * 全局产物根（绝对路径，`$HOME/.go-code/artifacts` 或 `$HAI_ARTIFACTS_DIR`）。
   * 缺省 = defaultArtifactsRoot()（主进程会显式注入）。
   */
  artifactsRoot?: string
  artifactId: string
  version: number
  /** 版本 manifest 里的**全局根相对**路径（posix），例如 `landing/index.html` */
  entry: string
  viewport: SnapshotViewport
  /** 配色方案（进缓存键；缺省 light） */
  scheme?: SnapshotScheme
}

/** 校验并归一化之后的请求：所有可选字段都被填上，entry 已是 manifest 键。 */
export interface NormalizedSnapshotRequest {
  workspace: string
  artifactsRoot: string
  artifactId: string
  version: number
  entry: string
  viewport: Required<SnapshotViewport>
  scheme: SnapshotScheme
}

export type SnapshotErrorCode =
  | 'BAD_REQUEST'
  | 'NOT_FOUND'
  | 'VERSION_CORRUPT'
  | 'ENTRY_MISSING'
  | 'ENTRY_OUTSIDE'
  | 'VIEWPORT_UNSUPPORTED'
  | 'UNSUPPORTED'
  | 'SNAPSHOT_TIMEOUT'
  | 'SNAPSHOT_TOO_LARGE'
  | 'SNAPSHOT_EMPTY'
  | 'SNAPSHOT_BAD_IMAGE'
  | 'SNAPSHOT_DIMENSION_MISMATCH'
  | 'SNAPSHOT_CACHE_UNSAFE'
  | 'SNAPSHOT_FAILED'

export interface SnapshotOk {
  ok: true
  /** 落盘的绝对路径：`<artifactsRoot>/<id>/v<N>/snapshots/<hash>-<w>x<docH>@<dpr>.<ext>` */
  path: string
  /** 仅 ≤1.2MB 的小图带；整页 8MB base64 过 IPC 会卡（§4.6.8） */
  dataUrl?: string
  /** 输出像素宽（= round(viewport.w × scale)） */
  width: number
  /** 输出像素高（= round(documentHeight × scale)） */
  height: number
  /** 文档 CSS 宽（可能大于 viewport.w —— 那是页面横向溢出，不是我们裁的） */
  documentWidth: number
  /** 文档 CSS 高（整页的"整"就是这个数） */
  documentHeight: number
  /** 实际栅格比例：1 = 1x；0.62 = 整页被缩到 62% */
  scale: number
  /** true = 被缩过（长页/超字节）。**永远不是裁切** */
  scaled: boolean
  /** 请求的 dpr（1/2/3） */
  dpr: number
  bytes: number
  /** 键的 sha1 前 16 位（文件名里那一段） */
  hash: string
  /** 完整缓存键（inflight 去重与索引的主键） */
  key: string
  mime: SnapshotMime
  cached: boolean
  elapsedMs: number
  artifactId: string
  version: number
  entry: string
}

export interface SnapshotFailure {
  ok: false
  code: SnapshotErrorCode
  message: string
  /** 请求合法（键算得出来）时带上，便于上层做 inflight/去重/日志 */
  key?: string
  elapsedMs?: number
}

export type SnapshotResult = SnapshotOk | SnapshotFailure

/** 采集阶段的成功结果（还没落盘）。 */
interface CapturedImage {
  bytes: Buffer
  mime: SnapshotMime
  width: number
  height: number
  documentWidth: number
  documentHeight: number
  scale: number
  scaled: boolean
  dpr: number
}

// —— 小工具 ——

function fail(code: SnapshotErrorCode, message: string, key?: string, elapsedMs?: number): SnapshotFailure {
  return { ok: false, code, message, ...(key ? { key } : {}), ...(typeof elapsedMs === 'number' ? { elapsedMs } : {}) }
}

/** target 是否在 base 之内（含 base 本身）。与 main.ts 的 isInsideDir 同一条判据。 */
export function isInsideSnapshotDir(base: string, target: string): boolean {
  const rel = path.relative(path.resolve(base), path.resolve(target))
  return rel === '' || (rel !== '..' && !rel.startsWith('..' + path.sep) && !path.isAbsolute(rel))
}

function mimeExt(mime: SnapshotMime): 'webp' | 'png' | 'jpg' {
  return mime === 'image/webp' ? 'webp' : mime === 'image/png' ? 'png' : 'jpg'
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

// —— 键与缓存路径（纯函数）——

/**
 * 入口归一化（= 计划 §2.5 的 `normEntryPath`）。
 *
 * 非法输入回空串，由调用方分流成 ENTRY_MISSING / ENTRY_OUTSIDE。刻意**不做** normalize：
 * `a/../b` 这种形状在 manifest 里不存在，折成 `b` 会让「请求的入口」与「真的文件」悄悄
 * 变成两个东西 —— 那正是越界检查最容易被绕过的地方。
 */
export function normalizeSnapshotEntry(raw: unknown): string {
  if (typeof raw !== 'string') return ''
  const s = raw.trim()
  if (!s || s.length > 1024) return ''
  if (s.includes('\0') || s.includes('\\')) return ''
  if (s.startsWith('/') || /^[A-Za-z]:/.test(s)) return ''
  const segs = s.split('/')
  for (const seg of segs) {
    if (!seg || seg === '.' || seg === '..') return ''
  }
  return segs.join('/')
}

/** 入口看起来是「越界」而不是「没写」（只用于把错误码分准：ENTRY_OUTSIDE vs ENTRY_MISSING）。 */
function entryLooksOutside(raw: unknown): boolean {
  if (typeof raw !== 'string') return false
  const s = raw.trim()
  if (!s) return false
  if (s.startsWith('/') || /^[A-Za-z]:/.test(s)) return true
  return s.split(/[\\/]+/).some((seg) => seg === '..')
}

/**
 * 缓存键（计划 §2.5 的稳定序列化）。逐字节可复现：同样的请求必须给出同样的键。
 *
 * 进键的十项与计划一致：artifactId / version / entry / w / h / dpr / capture / fit /
 * scrollY / scheme。**frame 不进键**（改节点大小只改显示，不重截）。
 */
export function snapshotKey(req: SnapshotRequest, scheme: SnapshotScheme = req?.scheme ?? 'light'): string {
  const vp = (req?.viewport ?? {}) as Partial<SnapshotViewport>
  return [
    String(req?.artifactId ?? ''),
    String(req?.version ?? 0),
    normalizeSnapshotEntry(req?.entry),
    String(vp.w ?? 0),
    String(vp.h ?? 0),
    String(vp.dpr ?? SNAPSHOT_DEFAULT_DPR),
    String(vp.fit ?? 'responsive'),
    String(vp.capture ?? 'full'),
    String(Math.round(Number(vp.scrollY ?? 0))),
    scheme,
  ].join('\u0000')
}

/** 键 → 稳定的哈希（sha1 hex）。文件名用前 16 位，回执的 hash 也是这 16 位。 */
export function snapshotHash(key: string): string {
  return createHash('sha1').update(String(key ?? ''), 'utf8').digest('hex')
}

/**
 * 缓存目录：`<artifactsRoot>/<id>/v<N>/snapshots/`（计划 §4.3.5 / 决策 §8 #8）。
 *
 * 为什么可以放版本目录里：版本目录早就承载派生文件（`cover.png`、`verify/*.png`），
 * 而 store 的文件表来自 manifest，不来自目录遍历 —— 多一个 `snapshots/` 不改版本哈希、
 * 不进 manifest；版本被回收时整个 `v<N>/` 被删，快照自动消失，不需要反向索引。
 */
export function snapshotCacheDir(artifactsRoot: string, artifactId: string, version: number): string {
  const root = String(artifactsRoot ?? '')
  if (!path.isAbsolute(root)) throw new Error(`artifactsRoot 必须是绝对路径：${root || '(空)'}`)
  if (!ARTIFACT_ID_RE.test(String(artifactId ?? ''))) throw new Error(`artifactId 非法：${String(artifactId ?? '')}`)
  if (!Number.isInteger(version) || version <= 0) throw new Error(`version 必须是正整数：${String(version)}`)
  return path.join(path.resolve(root), String(artifactId), `v${version}`, SNAPSHOTS_DIR)
}

/** 可读的文件名主干：`<sha1 前 16>-<w>x<documentHeight>@<dpr>`（计划 §4.6.8 的文件名规格）。 */
export function snapshotFileStem(hash: string, viewportWidth: number, documentHeight: number, dpr: number): string {
  const h = String(hash ?? '')
  if (!/^[0-9a-f]{16,}$/.test(h)) throw new Error(`hash 非法：${h || '(空)'}`)
  return `${h.slice(0, 16)}-${Math.max(1, Math.round(viewportWidth))}x${Math.max(1, Math.round(documentHeight))}@${dpr}`
}

export function snapshotFileName(hash: string, viewportWidth: number, documentHeight: number, dpr: number, mime: SnapshotMime): string {
  return `${snapshotFileStem(hash, viewportWidth, documentHeight, dpr)}.${mimeExt(mime)}`
}

/** 文件名是否是本服务写的（prune 的删除闸）。 */
export function isSnapshotFileName(name: string): boolean {
  return SNAPSHOT_FILE_RE.test(String(name ?? ''))
}

/**
 * 全局产物根默认值（与 Go 侧 artifacts.DefaultGlobalRoot 同一口径）。
 *
 * 纯函数（只读 env/homedir）：主进程在 IPC 入口注入解析好的根，测试可以直接传
 * `artifactsRoot`，两边都以显式参数优先。
 */
export function defaultArtifactsRoot(): string {
  const override = String(process.env.HAI_ARTIFACTS_DIR ?? '').trim()
  if (override) return path.resolve(override)
  return path.join(os.homedir(), '.go-code', 'artifacts')
}

// —— 请求校验（纯函数）——

export interface ValidationOk {
  ok: true
  value: NormalizedSnapshotRequest
}

/**
 * 校验并归一化请求。**fail closed**：任何不认识/越界的输入都回错误码，不做「容错猜测」。
 *
 * 校验顺序固定：workspace → artifactId → version → entry → viewport → scheme。
 * 越界与缺失分开（ENTRY_OUTSIDE / ENTRY_MISSING），因为 UI 的两种提示不一样：
 * 前者是「你不要拍这个东西」，后者是「这一版里没有这个入口」。
 */
export function validateSnapshotRequest(raw: unknown): ValidationOk | SnapshotFailure {
  if (!raw || typeof raw !== 'object') return fail('BAD_REQUEST', '请求必须是对象')
  const req = raw as Partial<SnapshotRequest>
  const workspace = typeof req.workspace === 'string' ? req.workspace.trim() : ''
  if (!workspace) return fail('BAD_REQUEST', 'workspace 不能为空（产物命令必须绑定工作区）')
  if (!path.isAbsolute(workspace)) return fail('BAD_REQUEST', `workspace 必须是绝对路径：${workspace}`)

  const rawRoot = typeof req.artifactsRoot === 'string' ? req.artifactsRoot.trim() : ''
  const artifactsRoot = rawRoot || defaultArtifactsRoot()
  if (!path.isAbsolute(artifactsRoot)) return fail('BAD_REQUEST', `artifactsRoot 必须是绝对路径：${artifactsRoot}`)

  const artifactId = typeof req.artifactId === 'string' ? req.artifactId.trim() : ''
  if (!ARTIFACT_ID_RE.test(artifactId)) return fail('BAD_REQUEST', `artifactId 非法：${artifactId || '(空)'}`)

  const version = typeof req.version === 'number' ? req.version : Number.NaN
  if (!Number.isInteger(version) || version <= 0) {
    return fail('BAD_REQUEST', `version 必须是正整数（快照不允许 follow latest）：${String(req.version)}`)
  }

  if (entryLooksOutside(req.entry)) return fail('ENTRY_OUTSIDE', `entry 越出产物目录：${String(req.entry)}`)
  const entry = normalizeSnapshotEntry(req.entry)
  if (!entry) return fail('ENTRY_MISSING', `entry 不能为空：${String(req.entry ?? '')}`)

  const vp = (req.viewport ?? {}) as Partial<SnapshotViewport>
  const w = typeof vp.w === 'number' ? vp.w : Number.NaN
  const h = typeof vp.h === 'number' ? vp.h : Number.NaN
  if (!Number.isInteger(w) || w < SNAPSHOT_VIEWPORT_MIN_W || w > SNAPSHOT_VIEWPORT_MAX_W) {
    return fail('VIEWPORT_UNSUPPORTED', `viewport.w 必须是 ${SNAPSHOT_VIEWPORT_MIN_W}..${SNAPSHOT_VIEWPORT_MAX_W} 的整数：${String(vp.w)}`)
  }
  if (!Number.isInteger(h) || h < SNAPSHOT_VIEWPORT_MIN_H || h > SNAPSHOT_VIEWPORT_MAX_H) {
    return fail('VIEWPORT_UNSUPPORTED', `viewport.h 必须是 ${SNAPSHOT_VIEWPORT_MIN_H}..${SNAPSHOT_VIEWPORT_MAX_H} 的整数：${String(vp.h)}`)
  }
  const dpr = vp.dpr === undefined ? SNAPSHOT_DEFAULT_DPR : vp.dpr
  if (dpr !== 1 && dpr !== 2 && dpr !== 3) {
    return fail('VIEWPORT_UNSUPPORTED', `viewport.dpr 只能是 1 | 2 | 3：${String(vp.dpr)}`)
  }
  const fit: SnapshotFit = vp.fit === undefined ? 'responsive' : vp.fit
  if (fit !== 'responsive' && fit !== 'fit' && fit !== 'fill') {
    return fail('VIEWPORT_UNSUPPORTED', `viewport.fit 只能是 responsive | fit | fill：${String(vp.fit)}`)
  }
  const capture: SnapshotCapture = vp.capture === undefined ? 'full' : vp.capture
  if (capture !== 'full') {
    // 明确拒绝，而不是"顺手截一张整页"：调用方要的是首屏，却拿到整页，那是另一种谎。
    return fail('UNSUPPORTED', '本服务只产出整页快照（capture=full）；首屏请走 live / 预览截图')
  }
  const scheme: SnapshotScheme = req.scheme === undefined ? 'light' : req.scheme
  if (scheme !== 'light' && scheme !== 'dark') return fail('BAD_REQUEST', `scheme 只能是 light | dark：${String(req.scheme)}`)

  return {
    ok: true,
    value: {
      workspace,
      artifactsRoot,
      artifactId,
      version,
      entry,
      viewport: { w, h, dpr, fit, capture: 'full', scrollY: 0 },
      scheme,
    },
  }
}

// —— 尺寸与预算决策（纯函数）——

export interface CapturePlan {
  /** 文档 CSS 宽（= 请求的 viewport.w；整页的宽永远是设计视口宽） */
  cssWidth: number
  /** 文档 CSS 高（整页的"整"） */
  cssHeight: number
  /**
   * 传给 CDP `clip.scale` 的比例。**不含 dpr**：dpr 已经由
   * `Emulation.setDeviceMetricsOverride.deviceScaleFactor` 生效，两者会相乘。
   * 实测（Electron 33 / macOS）：输出像素 = clip.width × clip.scale × deviceScaleFactor，
   * 所以这里再乘一次 dpr 就会得到 4x —— 一个安静得可怕的 bug（图更大、也更容易撞
   * GPU 纹理上限直接截出空图）。
   */
  clipScale: number
  /** 实际像素 / CSS 像素 = clipScale × dpr（回执与日志用这个） */
  rasterScale: number
  pixelWidth: number
  pixelHeight: number
  /** true = 因为长边/总像素上限被缩过 */
  scaled: boolean
}

/**
 * 整页尺寸与超长页缩放（计划 §4.6.8：长边上限 / 总像素 16M，超限先缩放整页，不截断）。
 *
 * 缩放是**等比**的：宽高同乘一个系数，所以输出图仍然覆盖整页（高度不会少一像素）。
 * 两个比例别搞混（搞混就是 4x 空图，见 CapturePlan.clipScale）：
 *   · `clipScale`  → 传给 CDP `clip.scale`；
 *   · `rasterScale`= clipScale × dpr → 像素尺寸 = round(cssWidth × rasterScale)。
 */
export function planFullPageCapture(input: {
  viewportWidth: number
  documentHeight: number
  dpr: number
  maxSide?: number
  maxPixels?: number
}): CapturePlan {
  const cssWidth = Math.max(1, Math.ceil(Number(input.viewportWidth) || 1))
  const cssHeight = Math.max(1, Math.ceil(Number(input.documentHeight) || 1))
  const dpr = Number.isFinite(input.dpr) && input.dpr > 0 ? input.dpr : SNAPSHOT_DEFAULT_DPR
  const maxSide = input.maxSide ?? SNAPSHOT_TEXTURE_SAFE_SIDE
  const maxPixels = input.maxPixels ?? SNAPSHOT_MAX_PIXELS
  const wantW = cssWidth * dpr
  const wantH = cssHeight * dpr
  const fitScale = Math.min(1, maxSide / Math.max(wantW, wantH), Math.sqrt(maxPixels / (wantW * wantH)))
  const clipScale = fitScale // CDP clip.scale
  const rasterScale = dpr * fitScale // 实际像素 / CSS 像素
  return {
    cssWidth,
    cssHeight,
    clipScale,
    rasterScale,
    pixelWidth: Math.max(1, Math.round(cssWidth * rasterScale)),
    pixelHeight: Math.max(1, Math.round(cssHeight * rasterScale)),
    scaled: fitScale < 0.999,
  }
}

export type DownscaleDecision =
  | { kind: 'ok' }
  | { kind: 'downscale'; scale: number; projectedWidth: number; projectedHeight: number }
  | { kind: 'give-up'; reason: 'empty' | 'attempts' | 'floor' }

/**
 * 字节超预算时怎么缩（计划 §4.3.5：「超限先降 dpr/缩放整页，不裁下半页」）。
 *
 * 按 sqrt(预算/当前字节) 一步到位（面积 ∝ 比例²），再留 8% 余量：
 * 逐次 ×0.9 的二分在 8MB 与 30MB 的差距上要跑十几轮，每轮都是一次真实截图。
 * 已经到下限/次数用尽就 give-up —— 由调用方换 JPEG，最后才是 SNAPSHOT_TOO_LARGE。
 */
export function decideSnapshotDownscale(input: {
  bytes: number
  scale: number
  attempt: number
  pixelWidth: number
  pixelHeight: number
  budgetBytes?: number
  minScale?: number
  maxAttempts?: number
}): DownscaleDecision {
  const budget = input.budgetBytes ?? SNAPSHOT_MAX_BYTES
  const minScale = input.minScale ?? SNAPSHOT_MIN_SCALE
  const maxAttempts = input.maxAttempts ?? SNAPSHOT_MAX_DOWNSCALES
  const bytes = Number(input.bytes)
  const scale = Number(input.scale)
  if (!Number.isFinite(bytes) || bytes <= 0) return { kind: 'give-up', reason: 'empty' }
  if (bytes <= budget) return { kind: 'ok' }
  if (!Number.isFinite(scale) || scale <= 0) return { kind: 'give-up', reason: 'floor' }
  if (input.attempt >= maxAttempts) return { kind: 'give-up', reason: 'attempts' }
  const ratio = Math.sqrt(budget / bytes) * 0.92
  let next = scale * ratio
  if (next >= scale * 0.98) next = scale * 0.9 // 兜底：必须真的变小，否则死循环
  if (next < minScale) {
    if (scale <= minScale * 1.001) return { kind: 'give-up', reason: 'floor' }
    next = Math.min(scale * 0.9, Math.max(minScale, next))
  }
  if (next >= scale || next < minScale) return { kind: 'give-up', reason: 'floor' }
  const shrink = next / scale
  return {
    kind: 'downscale',
    scale: next,
    projectedWidth: Math.max(1, Math.round(input.pixelWidth * shrink)),
    projectedHeight: Math.max(1, Math.round(input.pixelHeight * shrink)),
  }
}

// —— 图片头解析（纯函数）——

/**
 * 从字节头读出真实尺寸与 MIME。
 *
 * 为什么要自己读头：CDP 回的是 base64，尺寸最终由编码器决定。只信自己算出来的
 * `round(w × scale)` 就会在「编码器按 device 像素出图」这类偏移上给出错误的回执，
 * 而错误的高度恰恰是「半页」最隐蔽的形态。于是：**回执的宽高只认字节头**，并把它与
 * 期望值比对，对不上就失败（见 SNAPSHOT_DIMENSION_MISMATCH）。
 */
export function readImageInfo(buf: Buffer): { mime: SnapshotMime; width: number; height: number } | null {
  if (!buf || buf.length < 24) return null
  // PNG：IHDR 固定在第 16/20 字节
  if (buf.length > 24 && buf[0] === 0x89 && buf[1] === 0x50 && buf[2] === 0x4e && buf[3] === 0x47) {
    const width = buf.readUInt32BE(16)
    const height = buf.readUInt32BE(20)
    return width > 0 && height > 0 ? { mime: 'image/png', width, height } : null
  }
  // WebP：RIFF....WEBP + VP8X / VP8L / VP8
  if (buf.length > 30 && buf.slice(0, 4).toString('ascii') === 'RIFF' && buf.slice(8, 12).toString('ascii') === 'WEBP') {
    const chunk = buf.slice(12, 16).toString('ascii')
    if (chunk === 'VP8X') {
      const width = 1 + buf.readUIntLE(24, 3)
      const height = 1 + buf.readUIntLE(27, 3)
      return width > 0 && height > 0 ? { mime: 'image/webp', width, height } : null
    }
    if (chunk === 'VP8L') {
      const bits = buf.readUInt32LE(21)
      const width = (bits & 0x3fff) + 1
      const height = ((bits >> 14) & 0x3fff) + 1
      return width > 0 && height > 0 ? { mime: 'image/webp', width, height } : null
    }
    if (chunk === 'VP8 ') {
      const width = buf.readUInt16LE(26) & 0x3fff
      const height = buf.readUInt16LE(28) & 0x3fff
      return width > 0 && height > 0 ? { mime: 'image/webp', width, height } : null
    }
    return null
  }
  // JPEG：扫 SOFn
  if (buf[0] === 0xff && buf[1] === 0xd8) {
    let i = 2
    while (i + 9 < buf.length) {
      if (buf[i] !== 0xff) {
        i++
        continue
      }
      const marker = buf[i + 1]
      if (marker >= 0xc0 && marker <= 0xcf && marker !== 0xc4 && marker !== 0xc8 && marker !== 0xcc) {
        const height = buf.readUInt16BE(i + 5)
        const width = buf.readUInt16BE(i + 7)
        return width > 0 && height > 0 ? { mime: 'image/jpeg', width, height } : null
      }
      const segLen = buf.readUInt16BE(i + 2)
      if (segLen < 2) return null
      i += 2 + segLen
    }
    return null
  }
  return null
}

// —— 索引（本地缓存元数据；删掉可重建）——

export interface SnapshotIndexEntry {
  file: string
  width: number
  height: number
  documentWidth: number
  documentHeight: number
  dpr: number
  scale: number
  scaled: boolean
  bytes: number
  mime: SnapshotMime
  entry: string
  artifactId: string
  version: number
  createdAt: number
  lastAccessAt: number
  hits: number
}

export interface SnapshotIndexFile {
  schema: 1
  entries: Record<string, SnapshotIndexEntry>
}

const SNAPSHOT_MIMES: SnapshotMime[] = ['image/webp', 'image/png', 'image/jpeg']

/** 索引条目收窄：**形状坏掉就丢掉整条**（宁可真截一张，也不信一个可能越界的 file 名）。 */
function coerceIndexEntry(raw: unknown): SnapshotIndexEntry | null {
  if (!raw || typeof raw !== 'object') return null
  const e = raw as Partial<SnapshotIndexEntry>
  if (typeof e.file !== 'string' || !isSnapshotFileName(e.file)) return null
  const num = (v: unknown): number => (typeof v === 'number' && Number.isFinite(v) && v >= 0 ? v : Number.NaN)
  const width = num(e.width)
  const height = num(e.height)
  const bytes = num(e.bytes)
  const documentHeight = num(e.documentHeight)
  const dpr = num(e.dpr)
  if (![width, height, bytes, documentHeight, dpr].every((n) => Number.isFinite(n) && n > 0)) return null
  if (!SNAPSHOT_MIMES.includes(e.mime as SnapshotMime)) return null
  return {
    file: e.file,
    width,
    height,
    documentWidth: Number.isFinite(num(e.documentWidth)) ? num(e.documentWidth) : width,
    documentHeight,
    dpr,
    scale: Number.isFinite(num(e.scale)) && num(e.scale) > 0 ? num(e.scale) : dpr,
    scaled: e.scaled === true,
    bytes,
    mime: e.mime as SnapshotMime,
    entry: typeof e.entry === 'string' ? e.entry : '',
    artifactId: typeof e.artifactId === 'string' ? e.artifactId : '',
    version: Number.isFinite(num(e.version)) ? num(e.version) : 0,
    createdAt: Number.isFinite(num(e.createdAt)) ? num(e.createdAt) : 0,
    lastAccessAt: Number.isFinite(num(e.lastAccessAt)) ? num(e.lastAccessAt) : 0,
    hits: Number.isFinite(num(e.hits)) ? num(e.hits) : 0,
  }
}

/** 读索引：缺失/坏 JSON/坏条目都不抛（缓存元数据是**可重建**的派生数据）。 */
export function readSnapshotIndex(dir: string): SnapshotIndexFile {
  const empty: SnapshotIndexFile = { schema: 1, entries: {} }
  let raw: string
  try {
    raw = fs.readFileSync(path.join(String(dir ?? ''), INDEX_FILE), 'utf8')
  } catch {
    return empty
  }
  try {
    const parsed = JSON.parse(raw) as { entries?: unknown }
    const src = parsed && typeof parsed === 'object' && parsed.entries && typeof parsed.entries === 'object'
      ? (parsed.entries as Record<string, unknown>)
      : {}
    const entries: Record<string, SnapshotIndexEntry> = {}
    for (const [key, value] of Object.entries(src)) {
      const entry = coerceIndexEntry(value)
      if (entry) entries[key] = entry
    }
    return { schema: 1, entries }
  } catch {
    return empty
  }
}

/** 原子写索引（tmp → rename）：读方永远看不到半份 JSON。 */
export async function writeSnapshotIndex(dir: string, index: SnapshotIndexFile): Promise<void> {
  const abs = path.join(String(dir ?? ''), INDEX_FILE)
  const tmp = `${abs}.tmp-${process.pid}-${Date.now()}`
  await fsp.writeFile(tmp, JSON.stringify(index), 'utf8')
  await fsp.rename(tmp, abs)
}

// 同一目录的索引读改写必须串行：两个并发采集同时 upsert 会互相覆盖（丢一条 = 缓存白写）。
const dirLocks = new Map<string, Promise<unknown>>()

function withDirLock<T>(dir: string, fn: () => Promise<T>): Promise<T> {
  const key = path.resolve(String(dir ?? ''))
  const prev = dirLocks.get(key) ?? Promise.resolve()
  const run = prev.then(fn, fn)
  const guard = run.then(() => undefined, () => undefined)
  dirLocks.set(key, guard)
  void guard.then(() => {
    if (dirLocks.get(key) === guard) dirLocks.delete(key)
  })
  return run
}

// —— 淘汰（纯函数 + 落盘）——

export interface PruneCandidate {
  /** 索引键（跨产物唯一：键里含 artifactId） */
  key: string
  file: string
  absPath: string
  bytes: number
  lastAccessAt: number
  artifactId: string
  version: number
}

export interface PruneSelection {
  victims: PruneCandidate[]
  freedBytes: number
  remainingBytes: number
  /** 因为被引用（当前画布正在看）而跳过的字节数 —— 淘汰停在这里，不是"缩不动" */
  keptBytes: number
}

/**
 * 全局预算淘汰（计划 §4.3.2：磁盘 2GB / 按最后访问 LRU）。
 *
 * 纯函数：给定候选与预算，选出要删的那批。跳过 keepKeys（将来由渲染层上报"当前板引用的
 * 键"）—— 被引用的图删了，画布上就是一块空白，而空白比多占 2MB 糟得多。
 */
export function selectPruneVictims(
  candidates: PruneCandidate[],
  budgetBytes: number,
  keepKeys: Iterable<string> = [],
): PruneSelection {
  const keep = keepKeys instanceof Set ? keepKeys : new Set(keepKeys)
  const budget = Math.max(0, Number.isFinite(budgetBytes) ? budgetBytes : 0)
  const sorted = [...(candidates ?? [])].sort((a, b) => a.lastAccessAt - b.lastAccessAt || a.absPath.localeCompare(b.absPath))
  const total = sorted.reduce((sum, c) => sum + Math.max(0, Number(c.bytes) || 0), 0)
  const victims: PruneCandidate[] = []
  let freed = 0
  let keptBytes = 0
  for (const c of sorted) {
    if (total - freed <= budget) break
    if (keep.has(c.key)) {
      keptBytes += Math.max(0, Number(c.bytes) || 0)
      continue
    }
    victims.push(c)
    freed += Math.max(0, Number(c.bytes) || 0)
  }
  return { victims, freedBytes: freed, remainingBytes: total - freed, keptBytes }
}

/**
 * 每产物条数上限（计划 §4.3.2：200/产物）。超出时按最后访问最旧的先删。
 *
 * 与全局预算分开：200 条是「一个产物刷屏」的护栏，2GB 是「整台机器」的护栏。
 */
export function selectOverflowVictims(candidates: PruneCandidate[], perArtifactMax: number): PruneCandidate[] {
  const cap = Math.max(1, Math.floor(Number(perArtifactMax) || SNAPSHOT_PER_ARTIFACT_MAX))
  const byArtifact = new Map<string, PruneCandidate[]>()
  for (const c of candidates ?? []) {
    const k = `${c.artifactId}@v${c.version}`
    const list = byArtifact.get(k)
    if (list) list.push(c)
    else byArtifact.set(k, [c])
  }
  const victims: PruneCandidate[] = []
  for (const list of byArtifact.values()) {
    if (list.length <= cap) continue
    // 顺序固定成「最久未访问在前」：删除的先后不影响结果，但可复现的顺序才能被断言。
    const sorted = [...list].sort((a, b) => a.lastAccessAt - b.lastAccessAt || a.absPath.localeCompare(b.absPath))
    victims.push(...sorted.slice(0, sorted.length - cap))
  }
  return victims
}

// —— 采集（唯一 import Electron 的地方；惰性加载让纯 Node 测试能直接 import 本文件）——

type ElectronMain = typeof import('electron')

let electronPromise: Promise<ElectronMain> | null = null

async function electronMain(): Promise<ElectronMain> {
  if (!electronPromise) {
    electronPromise = import('electron').then((mod) => {
      const m = mod as unknown as ElectronMain & { default?: ElectronMain }
      return m.default ?? m
    })
  }
  return electronPromise
}

export type SnapshotUrlResolver = (value: NormalizedSnapshotRequest) => string | Promise<string>

/** 采集期间抛出的可分类错误（只在模块内部用，出口一律是 SnapshotFailure）。 */
class SnapshotError extends Error {
  code: SnapshotErrorCode
  constructor(code: SnapshotErrorCode, message: string) {
    super(message)
    this.code = code
  }
}

interface CaptureDeps {
  url: string
  viewport: Required<SnapshotViewport>
  scheme: SnapshotScheme
}

/**
 * 一次完整的整页采集：隐藏窗口 → CDP 度量 → 全页截图 → 超预算等比缩小 → 校验尺寸。
 *
 * 窗口一律 `show:false` 且**不用** offscreen（OSR）：`Page.captureScreenshot` 走的是
 * 合成器快照，OSR 下容易拿到空帧；artifact-cover 用 OSR 是因为它走 capturePage()。
 * `paintWhenInitiallyHidden` + `backgroundThrottling:false` 保证隐藏窗口里的首帧真的合成。
 */
async function captureFullPage(deps: CaptureDeps): Promise<CapturedImage> {
  const { BrowserWindow } = await electronMain()
  const { viewport, scheme } = deps
  const deadline = Date.now() + SNAPSHOT_TIMEOUT_MS

  let timedOut = false
  let rejectTimeout: ((e: Error) => void) | null = null
  const abort = new Promise<never>((_resolve, reject) => {
    rejectTimeout = reject
  })
  abort.catch(() => { /* 只在 race 里消费；无人 race 时不能变成 unhandled rejection */ })
  const timer = setTimeout(() => {
    timedOut = true
    rejectTimeout?.(new SnapshotError('SNAPSHOT_TIMEOUT', `截图超时（${SNAPSHOT_TIMEOUT_MS / 1000}s）`))
  }, SNAPSHOT_TIMEOUT_MS)
  const race = <T>(p: Promise<T>): Promise<T> => Promise.race([p, abort])

  let win: Electron.BrowserWindow | null = null
  try {
    win = new BrowserWindow({
      show: false,
      // useContentSize：窗口尺寸 = 内容尺寸。少了它，视口会比目标小一圈（CSS 视口错位），
      // 整页宽度就不再是设计视口宽。
      useContentSize: true,
      width: viewport.w,
      height: viewport.h,
      paintWhenInitiallyHidden: true,
      webPreferences: {
        sandbox: true,
        nodeIntegration: false,
        contextIsolation: true,
        webSecurity: true,
        allowRunningInsecureContent: false,
        // 隐藏窗口默认会被降频：首帧可能永远不合成 → 截图等到超时。
        backgroundThrottling: false,
      },
    })
    const wc = win.webContents
    wc.setWindowOpenHandler(() => ({ action: 'deny' }))
    // 只允许加载被请求的那一个地址：页面自己跳走 = 拍的不是用户要的东西，宁可失败。
    wc.on('will-navigate', (e, target) => {
      if (target !== deps.url) e.preventDefault()
    })
    wc.on('will-attach-webview', (e) => e.preventDefault())

    const loaded = new Promise<void>((resolve, reject) => {
      const loadTimer = setTimeout(() => reject(new Error(`页面加载超时（${LOAD_TIMEOUT_MS / 1000}s）`)), LOAD_TIMEOUT_MS)
      const done = (): void => {
        clearTimeout(loadTimer)
        wc.removeListener('did-finish-load', done)
        wc.removeListener('did-fail-load', onFail)
        resolve()
      }
      const onFail = (_e: unknown, code: number, desc: string): void => {
        clearTimeout(loadTimer)
        wc.removeListener('did-finish-load', done)
        wc.removeListener('did-fail-load', onFail)
        reject(new Error(`页面加载失败（${code} ${desc}）`))
      }
      wc.once('did-finish-load', done)
      wc.once('did-fail-load', onFail)
    })
    // loadURL 的 rejection 与 did-fail-load 是两条路径，都要接住（否则 unhandled）。
    void win.loadURL(deps.url).catch(() => undefined)
    await race(loaded)

    const dbg = wc.debugger
    let attachedHere = false
    if (!dbg.isAttached()) {
      dbg.attach('1.3')
      attachedHere = true
    }
    try {
      // ① 把 devicePixelRatio 钉成请求值：不受宿主屏幕影响（Retina 上 1x 才是真的 1x）。
      await race(dbg.sendCommand('Emulation.setDeviceMetricsOverride', {
        width: viewport.w,
        height: viewport.h,
        deviceScaleFactor: viewport.dpr,
        mobile: false,
        screenWidth: viewport.w,
        screenHeight: viewport.h,
      }) as Promise<unknown>)
      // ② 配色：快照是"系统主题下的这一页"（§4.3.4 把 scheme 放进缓存键）。
      await race(dbg.sendCommand('Emulation.setEmulatedMedia', {
        features: [{ name: 'prefers-color-scheme', value: scheme }],
      }) as Promise<unknown>)
      // ③ 冻结动画 + 回顶部 + 等字体/首帧：截图必须可复现（同内容 → 同哈希 → 命中缓存）。
      await race(wc.insertCSS(FREEZE_CSS)).catch(() => undefined)
      await race(wc.executeJavaScript('window.scrollTo(0,0), 1', true)).catch(() => undefined)
      await race(wc.executeJavaScript(
        '(async () => { try { await document.fonts.ready } catch {} ' +
        'await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))); return 1 })()',
        true,
      )).catch(() => undefined)
      await race(sleep(SETTLE_MS))

      // ④ 度量：cssContentSize 是 CSS px；h 是**最小**高度（短页也要铺满视口）。
      const metrics = await race(dbg.sendCommand('Page.getLayoutMetrics') as Promise<{
        cssContentSize?: { width?: number; height?: number }
        contentSize?: { width?: number; height?: number }
      }>)
      const size = metrics.cssContentSize ?? metrics.contentSize ?? {}
      const documentWidth = Math.max(1, Math.ceil(Number(size.width ?? viewport.w)))
      // h 是**最小**高度：短页也要铺满设计视口（否则节点里会出现一条 40px 的"页面"）。
      const documentHeight = Math.max(1, Math.ceil(Number(size.height ?? viewport.h)), viewport.h)

      const plan = planFullPageCapture({ viewportWidth: viewport.w, documentHeight, dpr: viewport.dpr })

      // ⑤ 截图 + 字节预算（WebP q80 → 等比缩 → JPEG q85 → 放弃）
      let format: 'webp' | 'png' | 'jpeg' = 'webp'
      let quality: number | undefined = SNAPSHOT_WEBP_QUALITY
      // 这里的 scale 是 **clip.scale**（不含 dpr，见 CapturePlan.clipScale）。像素尺寸最后
      // 由 clip.scale × dpr 决定，只认图片头。
      let scale = plan.clipScale
      let downscales = 0
      let jpegTried = false
      let emptyRetries = 0
      let encoded: { bytes: Buffer; mime: SnapshotMime; width: number; height: number } | null = null

      for (;;) {
        if (timedOut || Date.now() > deadline) throw new SnapshotError('SNAPSHOT_TIMEOUT', `截图超时（${SNAPSHOT_TIMEOUT_MS / 1000}s）`)
        const shot = await race(dbg.sendCommand('Page.captureScreenshot', {
          format,
          ...(quality === undefined ? {} : { quality }),
          captureBeyondViewport: true,
          // clip 覆盖的是**整个文档**（不是视口）：这就是"整页"的唯一实现位置。
          clip: { x: 0, y: 0, width: plan.cssWidth, height: plan.cssHeight, scale },
        }) as Promise<{ data?: string }>).catch((e: unknown) => {
          // WebP 编码器不可用是环境差异（不是请求错）：退 PNG，同一份文档重拍一次。
          if (format === 'webp') {
            format = 'png'
            quality = undefined
            return null
          }
          throw e instanceof SnapshotError ? e : new SnapshotError('SNAPSHOT_FAILED', `截图失败：${e instanceof Error ? e.message : String(e)}`)
        })
        if (shot === null) continue
        const bytes = Buffer.from(String(shot?.data ?? ''), 'base64')
        if (bytes.byteLength === 0) {
          // 空图有两种来源：真的空白文档，和 GPU 合成器刚重启（长页撞纹理上限之后常见）。
          // 后者重试一次就好，不值得让用户看骨架 —— 但也只重试一次，不能变成静默死循环。
          if (emptyRetries < 1) {
            emptyRetries += 1
            await race(sleep(300))
            continue
          }
          throw new SnapshotError('SNAPSHOT_EMPTY', '截图失败（空图）')
        }
        const info = readImageInfo(bytes)
        if (!info) throw new SnapshotError('SNAPSHOT_BAD_IMAGE', `截图字节不是可识别的图片（${bytes.byteLength} 字节）`)
        if (bytes.byteLength <= SNAPSHOT_MAX_BYTES) {
          encoded = { bytes, mime: info.mime, width: info.width, height: info.height }
          break
        }
        // 超预算：先**整页等比缩小**（面积 ∝ 比例²），缩不动了才换 JPEG，最后才报错。
        if (downscales < SNAPSHOT_MAX_DOWNSCALES) {
          const decision = decideSnapshotDownscale({
            bytes: bytes.byteLength,
            scale,
            attempt: downscales,
            pixelWidth: info.width,
            pixelHeight: info.height,
          })
          if (decision.kind === 'downscale') {
            scale = decision.scale
            downscales += 1
            continue
          }
        }
        if (!jpegTried) {
          jpegTried = true
          format = 'jpeg'
          quality = SNAPSHOT_JPEG_QUALITY
          continue
        }
        throw new SnapshotError(
          'SNAPSHOT_TOO_LARGE',
          `整页图超过 ${Math.round(SNAPSHOT_MAX_BYTES / 1024 / 1024)}MB 预算且已缩到 ${Math.round(scale * viewport.dpr * 100)}%（不裁切，故失败）`,
        )
      }

      // ⑥ 尺寸复核：回执的宽高只认字节头。对不上 = 编码器给的不是整页 → 明确失败，
      //    绝不把一张半页当成成功（这是用户第一条抱怨的形态）。
      const expectedW = Math.max(1, Math.round(plan.cssWidth * scale * viewport.dpr))
      const expectedH = Math.max(1, Math.round(plan.cssHeight * scale * viewport.dpr))
      const tolerance = Math.max(4, Math.round(expectedH * 0.02))
      if (Math.abs(encoded.width - expectedW) > tolerance || Math.abs(encoded.height - expectedH) > tolerance) {
        throw new SnapshotError(
          'SNAPSHOT_DIMENSION_MISMATCH',
          `截图尺寸 ${encoded.width}×${encoded.height} 与整页期望 ${expectedW}×${expectedH} 不符（拒绝返回半页）`,
        )
      }

      return {
        bytes: encoded.bytes,
        mime: encoded.mime,
        width: encoded.width,
        height: encoded.height,
        documentWidth,
        documentHeight: plan.cssHeight,
        scale: scale * viewport.dpr,
        scaled: scale < 0.9999,
        dpr: viewport.dpr,
      }
    } finally {
      if (attachedHere && dbg.isAttached()) {
        try { dbg.detach() } catch { /* 视图销毁竞态 */ }
      }
    }
  } catch (e) {
    if (timedOut) throw new SnapshotError('SNAPSHOT_TIMEOUT', `截图超时（${SNAPSHOT_TIMEOUT_MS / 1000}s）`)
    if (e instanceof SnapshotError) throw e
    throw new SnapshotError('SNAPSHOT_FAILED', e instanceof Error ? e.message : String(e))
  } finally {
    clearTimeout(timer)
    // 隐藏窗口必须显式销毁：不 destroy 的话每次采集都在主进程里留一棵渲染树。
    if (win && !win.isDestroyed()) win.destroy()
  }
}

// —— 版本 manifest 与源码入口 ——

interface ManifestCheck {
  ok: true
  manifest: { entry?: string; files: Record<string, string> }
}

/**
 * 入口必须**在这一版的 manifest 里**（计划 §4.6.3 的校验项）。
 *
 * 主进程直接读 `v<N>/manifest.json` 而不是问 bridge：一是少一次 IPC 往返（批量 24 张时
 * 尤其明显），二是这条校验的判据本来就在磁盘上（§5.3 的布局是磁盘契约）。读不懂/缺文件
 * 时回 VERSION_CORRUPT 而不是「当作没有入口」—— 前者能让人去查版本库，后者只会让人
 * 怀疑自己的 entry 写错了。
 */
function checkVersionEntry(versionDir: string, entry: string): ManifestCheck | SnapshotFailure {
  let raw: string
  try {
    raw = fs.readFileSync(path.join(versionDir, 'manifest.json'), 'utf8')
  } catch {
    return fail('NOT_FOUND', `版本目录里没有 manifest.json：${versionDir}`)
  }
  let parsed: { entry?: unknown; files?: unknown }
  try {
    parsed = JSON.parse(raw) as { entry?: unknown; files?: unknown }
  } catch {
    return fail('VERSION_CORRUPT', `manifest.json 不是合法 JSON：${versionDir}`)
  }
  const files: Record<string, string> = {}
  if (parsed.files && typeof parsed.files === 'object') {
    for (const [k, v] of Object.entries(parsed.files as Record<string, unknown>)) {
      if (typeof v === 'string') files[k] = v
    }
  }
  if (!Object.prototype.hasOwnProperty.call(files, entry)) {
    return fail('ENTRY_MISSING', `这一版没有入口 ${entry}（v${path.basename(versionDir).slice(1)}）`)
  }
  return { ok: true, manifest: { entry: typeof parsed.entry === 'string' ? parsed.entry : undefined, files } }
}

/** 缓存落点必须是真目录、且 realpath 仍在全局产物根里（软链不许把它带出去）。 */
async function assertSafeCacheDir(artifactsRoot: string, dir: string): Promise<void> {
  const storeRoot = path.resolve(artifactsRoot)
  let rootReal: string
  try {
    rootReal = await fsp.realpath(storeRoot)
  } catch {
    throw new SnapshotError('SNAPSHOT_CACHE_UNSAFE', `全局产物库目录不可用：${storeRoot}`)
  }
  await fsp.mkdir(dir, { recursive: true })
  const dirReal = await fsp.realpath(dir)
  if (!isInsideSnapshotDir(rootReal, dirReal)) {
    throw new SnapshotError('SNAPSHOT_CACHE_UNSAFE', `快照目录越出全局产物库：${dirReal}`)
  }
}

// —— 缓存读/写 ——

function okResult(
  value: NormalizedSnapshotRequest,
  key: string,
  hash: string,
  entry: SnapshotIndexEntry,
  absPath: string,
  cached: boolean,
  elapsedMs: number,
): SnapshotOk {
  return {
    ok: true,
    path: absPath,
    width: entry.width,
    height: entry.height,
    documentWidth: entry.documentWidth,
    documentHeight: entry.documentHeight,
    scale: entry.scale,
    scaled: entry.scaled,
    dpr: entry.dpr,
    bytes: entry.bytes,
    hash,
    key,
    mime: entry.mime,
    cached,
    elapsedMs,
    artifactId: value.artifactId,
    version: value.version,
    entry: value.entry,
  }
}

/** 小图带 dataUrl（≤1.2MB）：兼容「只想要一张图」的调用方，不让 8MB base64 过 IPC。 */
async function withDataUrl(result: SnapshotOk): Promise<SnapshotOk> {
  if (result.bytes > SNAPSHOT_DATA_URL_MAX_BYTES) return result
  try {
    const buf = await fsp.readFile(result.path)
    return { ...result, dataUrl: `data:${result.mime};base64,${buf.toString('base64')}` }
  } catch {
    return result
  }
}

async function readCached(value: NormalizedSnapshotRequest, dir: string, key: string, hash: string, now: () => number): Promise<SnapshotOk | null> {
  // 读 + touch 在同一把目录锁里：并发的两个采集不会用旧快照覆盖新索引。
  const hit = await withDirLock(dir, async () => {
    const index = readSnapshotIndex(dir)
    const entry = index.entries[key]
    if (!entry) return null
    const abs = path.join(dir, entry.file)
    if (!isInsideSnapshotDir(dir, abs)) return null
    const dropStale = async (): Promise<null> => {
      delete index.entries[key]
      await writeSnapshotIndex(dir, index).catch(() => undefined)
      return null
    }
    let stat: fs.Stats
    try {
      stat = await fsp.stat(abs)
    } catch {
      return dropStale()
    }
    // 字节数对不上 = 文件被截断/替换：当缓存未命中（文件留给 prune 收）。
    if (!stat.isFile() || stat.size !== entry.bytes) return dropStale()
    const touched: SnapshotIndexEntry = { ...entry, lastAccessAt: now(), hits: entry.hits + 1 }
    index.entries[key] = touched
    await writeSnapshotIndex(dir, index).catch(() => undefined)
    return { entry: touched, absPath: abs }
  })
  if (!hit) return null
  return okResult(value, key, hash, hit.entry, hit.absPath, true, 0)
}

async function writeCaptured(
  value: NormalizedSnapshotRequest,
  dir: string,
  key: string,
  hash: string,
  captured: CapturedImage,
  now: () => number,
): Promise<{ entry: SnapshotIndexEntry; absPath: string }> {
  const file = snapshotFileName(hash, value.viewport.w, captured.documentHeight, value.viewport.dpr, captured.mime)
  const abs = path.join(dir, file)
  if (!isInsideSnapshotDir(dir, abs)) throw new SnapshotError('SNAPSHOT_CACHE_UNSAFE', `快照路径越界：${abs}`)
  const tmp = path.join(dir, `.tmp-${process.pid}-${Date.now()}-${Math.random().toString(16).slice(2, 8)}`)
  // 先写临时文件再 rename：读者永远看不到半张图（被 kill 时也只留 .tmp-* 垃圾）。
  await fsp.writeFile(tmp, captured.bytes)
  await fsp.rename(tmp, abs)

  const stamp = now()
  const entry: SnapshotIndexEntry = {
    file,
    width: captured.width,
    height: captured.height,
    documentWidth: captured.documentWidth,
    documentHeight: captured.documentHeight,
    dpr: captured.dpr,
    scale: captured.scale,
    scaled: captured.scaled,
    bytes: captured.bytes.byteLength,
    mime: captured.mime,
    entry: value.entry,
    artifactId: value.artifactId,
    version: value.version,
    createdAt: stamp,
    lastAccessAt: stamp,
    hits: 0,
  }
  await withDirLock(dir, async () => {
    const index = readSnapshotIndex(dir)
    index.entries[key] = entry
    // 每产物条数上限：超出的按最久未访问删掉（含文件）。刚写的这条 lastAccessAt 最新，不会中招。
    const candidates: PruneCandidate[] = Object.entries(index.entries).map(([k, e]) => ({
      key: k,
      file: e.file,
      absPath: path.join(dir, e.file),
      bytes: e.bytes,
      lastAccessAt: e.lastAccessAt,
      artifactId: e.artifactId,
      version: e.version,
    }))
    for (const victim of selectOverflowVictims(candidates, SNAPSHOT_PER_ARTIFACT_MAX)) {
      delete index.entries[victim.key]
      if (isSnapshotFileName(victim.file) && isInsideSnapshotDir(dir, victim.absPath)) {
        await fsp.unlink(victim.absPath).catch(() => undefined)
      }
    }
    await writeSnapshotIndex(dir, index)
  })
  return { entry, absPath: abs }
}

// —— 并发闸 + inflight 去重 ——

function createLimiter(max: number): <T>(fn: () => Promise<T>) => Promise<T> {
  const queue: (() => void)[] = []
  let active = 0
  const release = (): void => {
    active -= 1
    const next = queue.shift()
    if (next) next()
  }
  return <T>(fn: () => Promise<T>): Promise<T> =>
    new Promise<T>((resolve, reject) => {
      const run = (): void => {
        active += 1
        fn()
          .then(resolve, reject)
          .finally(() => release())
      }
      if (active < max) run()
      else queue.push(run)
    })
}

/** 全局采集闸（= 2 个离屏窗口）：批量、单发、不同 IPC 调用共用同一个上限。 */
const captureLimiter = createLimiter(SNAPSHOT_CONCURRENCY)

/** 同一 (workspace, key) 的在途去重：两个节点同时要同一张图，只截一次。 */
const inflight = new Map<string, Promise<SnapshotResult>>()

export interface SnapshotCaptureOptions {
  /** 跳过缓存读、直接重拍（重拍结果仍然写缓存） */
  force?: boolean
  /** 可注入时钟（测试用） */
  now?: () => number
}

/**
 * 采集一张整页快照（对外唯一入口）。
 *
 * 失败一律是 `{ok:false, code}`：调用方只按 code 分支，不靠文案匹配（§4.6.5）。
 * 同一 key 的在途请求共享同一个 Promise —— 画布的 9 宫格预热会同时问同一批 key。
 */
export async function captureSnapshot(
  req: SnapshotRequest,
  resolveUrl?: SnapshotUrlResolver,
  opts: SnapshotCaptureOptions = {},
): Promise<SnapshotResult> {
  const now = opts.now ?? Date.now
  const started = now()
  const validated = validateSnapshotRequest(req)
  if (!validated.ok) return { ...validated, elapsedMs: now() - started }
  const value = validated.value
  const key = snapshotKey(value, value.scheme)
  const hash = snapshotHash(key)
  const root = path.resolve(value.artifactsRoot)

  try {
    const stat = fs.statSync(root)
    if (!stat.isDirectory()) return fail('NOT_FOUND', `全局产物根不是目录：${root}`, key, now() - started)
  } catch {
    return fail('NOT_FOUND', `全局产物根不存在：${root}`, key, now() - started)
  }

  const versionDir = path.join(root, value.artifactId, `v${value.version}`)
  const manifest = checkVersionEntry(versionDir, value.entry)
  if (!manifest.ok) return { ...manifest, key, elapsedMs: now() - started }

  // 渲染源：全局源码树里的同一入口（见文件头「版本口径」）。
  const entryAbs = path.resolve(root, value.entry)
  if (!isInsideSnapshotDir(root, entryAbs)) return fail('ENTRY_OUTSIDE', `入口越出全局产物根：${value.entry}`, key, now() - started)
  try {
    const st = fs.statSync(entryAbs)
    if (!st.isFile()) return fail('ENTRY_MISSING', `入口不是普通文件：${entryAbs}`, key, now() - started)
  } catch {
    return fail('ENTRY_MISSING', `入口源码不存在：${entryAbs}`, key, now() - started)
  }

  const dir = snapshotCacheDir(root, value.artifactId, value.version)

  // 在途去重覆盖「读缓存 + 采集」整段：同一 key 的第二次调用直接拿同一张图的 Promise。
  // force 单独成键（force 要跳过缓存读，不能和普通调用共享结果）。
  const dedupeKey = `${dir}\u0000${key}\u0000${opts.force ? 'force' : 'read'}`
  const running = inflight.get(dedupeKey)
  if (running) return running

  const job = (async (): Promise<SnapshotResult> => {
    try {
      await assertSafeCacheDir(root, dir)
      if (!opts.force) {
        const cached = await readCached(value, dir, key, hash, now).catch(() => null)
        if (cached) return withDataUrl({ ...cached, elapsedMs: now() - started })
      }
      const url = resolveUrl
        ? await resolveUrl(value)
        : pathToFileURL(entryAbs).toString()
      const captured = await captureLimiter(() => captureFullPage({ url, viewport: value.viewport, scheme: value.scheme }))
      const written = await writeCaptured(value, dir, key, hash, captured, now)
      const elapsed = now() - started
      return withDataUrl(okResult(value, key, hash, written.entry, written.absPath, false, elapsed))
    } catch (e) {
      const code: SnapshotErrorCode = e instanceof SnapshotError ? e.code : 'SNAPSHOT_FAILED'
      const message = e instanceof Error ? e.message : String(e)
      return fail(code, message, key, now() - started)
    }
  })()

  inflight.set(dedupeKey, job)
  try {
    return await job
  } finally {
    inflight.delete(dedupeKey)
  }
}

// —— 批量 ——

export interface SnapshotBatchInput {
  /** 可选：请求里没带 workspace 时用它补齐（计划 §4.6.3 的批量载荷形状） */
  workspace?: string
  /** 可选：请求里没带 artifactsRoot 时用它补齐（全局产物根） */
  artifactsRoot?: string
  requests?: unknown[]
  concurrency?: number
}

export interface SnapshotBatchOk {
  ok: true
  results: SnapshotResult[]
  elapsedMs: number
}

export type SnapshotBatchResult = SnapshotBatchOk | SnapshotFailure

/**
 * 批量采集（计划 §4.6.3：≤24 项、并发 2、每项各自 key）。
 *
 * 结果是**逐项**的：一项失败不影响其它项（画布的 9 宫格里坏一个不该让整块板空白）。
 * 顺序与请求一致 —— 调用方靠下标对回节点。
 */
export async function captureSnapshotBatch(
  input: SnapshotBatchInput,
  opts: { resolveUrl?: SnapshotUrlResolver; concurrency?: number; now?: () => number } = {},
): Promise<SnapshotBatchResult> {
  const started = (opts.now ?? Date.now)()
  const requests = Array.isArray(input?.requests) ? input.requests : null
  if (!requests) return fail('BAD_REQUEST', 'requests 必须是数组')
  if (requests.length > SNAPSHOT_BATCH_MAX) {
    return fail('BAD_REQUEST', `一次最多 ${SNAPSHOT_BATCH_MAX} 项（收到 ${requests.length} 项）`)
  }
  const topWorkspace = typeof input?.workspace === 'string' ? input.workspace : ''
  const topRoot = typeof input?.artifactsRoot === 'string' ? input.artifactsRoot : ''
  const tasks = requests.map((raw) => {
    const req = (raw && typeof raw === 'object' ? { ...(raw as Record<string, unknown>) } : raw) as SnapshotRequest
    if (topWorkspace && req && typeof req === 'object' && !(req as { workspace?: unknown }).workspace) {
      ;(req as { workspace?: string }).workspace = topWorkspace
    }
    if (topRoot && req && typeof req === 'object' && !(req as { artifactsRoot?: unknown }).artifactsRoot) {
      ;(req as { artifactsRoot?: string }).artifactsRoot = topRoot
    }
    return req
  })
  const limit = Math.max(1, Math.min(
    Number.isInteger(input?.concurrency) && (input.concurrency as number) > 0 ? (input.concurrency as number) : SNAPSHOT_CONCURRENCY,
    SNAPSHOT_BATCH_MAX,
  ))
  const concurrency = Math.min(limit, SNAPSHOT_CONCURRENCY)
  const results: SnapshotResult[] = new Array(tasks.length)
  let cursor = 0
  const worker = async (): Promise<void> => {
    for (;;) {
      const i = cursor++
      if (i >= tasks.length) return
      results[i] = await captureSnapshot(tasks[i], opts.resolveUrl, { now: opts.now })
    }
  }
  await Promise.all(Array.from({ length: Math.min(concurrency, tasks.length) }, () => worker()))
  return { ok: true, results, elapsedMs: (opts.now ?? Date.now)() - started }
}

// —— GC / 磁盘预算 ——

export interface SnapshotPruneOk {
  ok: true
  removed: number
  freedBytes: number
  remainingBytes: number
  scanned: number
  /** 索引里有、磁盘上已经没有的条目（清掉，不算 removed） */
  droppedEntries: number
  elapsedMs: number
}

export type SnapshotPruneResult = SnapshotPruneOk | SnapshotFailure

interface IndexLocation {
  artifactId: string
  version: number
  dir: string
}

/** 列出全局产物库里所有存在 `snapshots/` 的版本目录（只扫两层，不递归整棵版本库）。 */
export function listSnapshotIndexes(artifactsRoot: string): IndexLocation[] {
  const abs = String(artifactsRoot ?? '')
  if (!path.isAbsolute(abs)) throw new Error(`artifactsRoot 必须是绝对路径：${abs || '(空)'}`)
  const root = path.resolve(abs)
  let ids: fs.Dirent[]
  try {
    ids = fs.readdirSync(root, { withFileTypes: true })
  } catch {
    return []
  }
  const out: IndexLocation[] = []
  for (const idDir of ids) {
    if (!idDir.isDirectory() || !ARTIFACT_ID_RE.test(idDir.name)) continue
    let versions: fs.Dirent[]
    try {
      versions = fs.readdirSync(path.join(root, idDir.name), { withFileTypes: true })
    } catch {
      continue
    }
    for (const vDir of versions) {
      if (!vDir.isDirectory() || !/^v\d+$/.test(vDir.name)) continue
      const version = Number(vDir.name.slice(1))
      if (!Number.isInteger(version) || version <= 0) continue
      const dir = path.join(root, idDir.name, vDir.name, SNAPSHOTS_DIR)
      try {
        if (!fs.statSync(dir).isDirectory()) continue
      } catch {
        continue
      }
      out.push({ artifactId: idDir.name, version, dir })
    }
  }
  return out
}

/**
 * 磁盘 GC（计划 §4.3.2：200/产物、2GB 全局、按最后访问 LRU；跳过被引用的键）。
 *
 * 两条纪律：
 *   ① 只删 `SNAPSHOT_FILE_RE` 命中的文件（索引是本地可写文件，不能变成任意删除原语）；
 *   ② 顺带清掉索引里"文件已不在"的条目与超时残留的 `.tmp-*` —— 这两类只会越积越多。
 */
export async function pruneSnapshots(
  artifactsRoot: string,
  budgetBytes: number = SNAPSHOT_DEFAULT_BUDGET_BYTES,
  opts: { keepKeys?: Iterable<string>; perArtifactMax?: number; now?: () => number } = {},
): Promise<SnapshotPruneResult> {
  const started = (opts.now ?? Date.now)()
  const root = String(artifactsRoot ?? '')
  if (!path.isAbsolute(root)) return fail('BAD_REQUEST', `artifactsRoot 必须是绝对路径：${root || '(空)'}`, undefined, 0)
  try {
    if (!fs.statSync(root).isDirectory()) return fail('NOT_FOUND', `全局产物根不是目录：${root}`, undefined, 0)
  } catch {
    return fail('NOT_FOUND', `全局产物根不存在：${root}`, undefined, 0)
  }
  const budget = Number.isFinite(budgetBytes) ? Math.max(0, budgetBytes) : SNAPSHOT_DEFAULT_BUDGET_BYTES
  const locations = listSnapshotIndexes(root)
  const nowMs = (opts.now ?? Date.now)()
  const candidates: PruneCandidate[] = []
  let droppedEntries = 0
  let scanned = 0

  for (const loc of locations) {
    const index = readSnapshotIndex(loc.dir)
    let dirty = false
    for (const [key, entry] of Object.entries(index.entries)) {
      scanned += 1
      const abs = path.join(loc.dir, entry.file)
      if (!isSnapshotFileName(entry.file) || !isInsideSnapshotDir(loc.dir, abs)) {
        delete index.entries[key]
        dirty = true
        droppedEntries += 1
        continue
      }
      try {
        const st = fs.statSync(abs)
        if (!st.isFile() || st.size !== entry.bytes) {
          delete index.entries[key]
          dirty = true
          droppedEntries += 1
          continue
        }
      } catch {
        delete index.entries[key]
        dirty = true
        droppedEntries += 1
        continue
      }
      candidates.push({
        key,
        file: entry.file,
        absPath: abs,
        bytes: entry.bytes,
        lastAccessAt: entry.lastAccessAt,
        artifactId: loc.artifactId,
        version: loc.version,
      })
    }
    // 超时残留的临时文件（写图中被 kill）：一小时前的才清，避免和正在写的抢。
    try {
      for (const name of await fsp.readdir(loc.dir)) {
        if (!name.startsWith('.tmp-')) continue
        const abs = path.join(loc.dir, name)
        try {
          const st = await fsp.stat(abs)
          if (nowMs - st.mtimeMs > 60 * 60 * 1000) await fsp.unlink(abs)
        } catch { /* 竞态 */ }
      }
    } catch { /* 目录刚被回收 */ }
    if (dirty) await writeSnapshotIndex(loc.dir, index).catch(() => undefined)
  }

  const overflow = selectOverflowVictims(candidates, opts.perArtifactMax ?? SNAPSHOT_PER_ARTIFACT_MAX)
  const overflowKeys = new Set(overflow.map((c) => c.key))
  const remaining = candidates.filter((c) => !overflowKeys.has(c.key))
  const selection = selectPruneVictims(remaining, budget, opts.keepKeys ?? [])
  const victims = [...overflow, ...selection.victims]

  let removed = 0
  let freedBytes = 0
  const removedByDir = new Map<string, Set<string>>()
  for (const victim of victims) {
    if (!isSnapshotFileName(victim.file) || !isInsideSnapshotDir(path.dirname(victim.absPath), victim.absPath)) continue
    try {
      await fsp.unlink(victim.absPath)
      removed += 1
      freedBytes += victim.bytes
    } catch { /* ENOENT：别人已经删了，条目仍然要清 */ }
    const dir = path.dirname(victim.absPath)
    const set = removedByDir.get(dir) ?? new Set<string>()
    set.add(victim.key)
    removedByDir.set(dir, set)
  }
  for (const [dir, keys] of removedByDir) {
    await withDirLock(dir, async () => {
      const index = readSnapshotIndex(dir)
      let dirty = false
      for (const key of keys) {
        if (index.entries[key]) {
          delete index.entries[key]
          dirty = true
        }
      }
      if (dirty) await writeSnapshotIndex(dir, index).catch(() => undefined)
    })
  }
  const totalAfterOverflow = candidates.length === 0 ? 0 : candidates.reduce((s, c) => s + c.bytes, 0)
  return {
    ok: true,
    removed,
    freedBytes,
    remainingBytes: Math.max(0, totalAfterOverflow - freedBytes),
    scanned,
    droppedEntries,
    elapsedMs: (opts.now ?? Date.now)() - started,
  }
}
