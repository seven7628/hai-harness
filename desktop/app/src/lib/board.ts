// Board 文档的渲染侧模型（Design Workbench Phase 1，计划 §3.7）。
//
// 本文件是**纯函数模块**：不 import React / DOM / localStorage，也不碰 bridge。
// scripts/test-board.mjs 直接打它（esbuild → cjs → node），所以这里放的都是能脱离
// 浏览器验证的东西：形状、判别键、与旧白板场景的双向转换。
//
// 为什么需要它，而不是继续用 WhiteboardScene：
//   · 旧场景只有 elements/arrows，没有"引用某个 Artifact 某一版"的节点；
//   · Board 的节点要能是 artifact 也可以是元素，判别键必须是**一个字段**（kind）；
//   · Phase 2 要复用现有 Canvas 渲染，所以 BoardElement 的字段与 WhiteboardElement
//     一一对应，只多一个 kind —— 这样渲染层几乎不用改，改的是 store。
//
// 两个判别键（kind / type）同时存在，是刻意的过渡态：
//   BoardNode 用 kind（Board 的判别键，与 board.json 对齐），
//   现有渲染与 store 用 type（WhiteboardElement 的判别键）。
//   boardFromWhiteboard 补 kind，boardToWhiteboard 把 kind 写回 type —— 组件迁移时
//   只需要改读哪个键，不需要同时改字段名。
//
// ⚠️ 这个 BoardDoc 是**渲染侧形状**，不是 board.json 的线上形状：
//   1. 元素是平铺的 x/y/w/h，Go 侧 BoardNode 是 `frame:{x,y,w,h}`；
//   2. 节点同时带 type 与 kind，Go 侧只认 kind（ValidateBoardDoc 用
//      DisallowUnknownFields，多一个字段就是坏文档）；
//   3. 渲染侧 type 是旧 Canvas 的判别键，写盘前必须去掉。
//   `boardToWire` / `boardFromWire` 是唯一的线上适配层：store 写盘前过 `boardToWire`，
//   读回后过 `boardFromWire`。不要让组件自己拼 frame —— 那等于把两套形状散到全项目。

import { WB_HEAD_MIN_W, WHITEBOARD_SCHEMA, type WhiteboardElement, type WhiteboardScene, type WhiteboardTone } from './whiteboard'

export type BoardFrame = { x: number; y: number; w: number; h: number }

/** 视口：与 WhiteboardViewport 同形（缩放/平移数学由 whiteboard.ts 复用）。 */
export type BoardViewport = { x: number; y: number; k: number }

/** 色调与白板同一份枚举：同一个画布，不该有两套配色词表。 */
export type BoardTone = WhiteboardTone

// —— 节点视口（schema 2，计划 §2.2）——
//
// 「视口」是**页面按多宽渲染**，不是节点的显示尺寸：frame 决定卡片在世界坐标里多大，
// viewport 决定截图时浏览器窗口多宽、要不要整页。两者解耦之后，拖动缩放手柄只缩图，
// 不会触发重截（计划 §3.1.3：默认只缩快照，viewport 不变）。
//
// 缺省语义（与 Go 侧一致，fail closed）：
//   · 整个 viewport 缺省 → 等于 frame 尺寸（旧文档的原样行为），dpr=1 / responsive / full；
//   · 对象存在 → w/h 必须给且是范围内的整数；其余字段缺省时按下面的默认值补齐。
export type ArtifactViewportFit = 'responsive' | 'fit' | 'fill'
export type ArtifactViewportCapture = 'full' | 'viewport'

export interface ArtifactViewport {
  /** 设计视口宽（CSS px），160..4096 */
  w: number
  /** 设计视口高（CSS px），120..8192；capture='full' 时是**最小高度** */
  h: number
  /** 栅格密度。整页默认 1x：9 张 2x 整页的解码内存是数百 MB（计划 §2.2） */
  dpr: 1 | 2 | 3
  fit: ArtifactViewportFit
  capture: ArtifactViewportCapture
  /** 视口截图的滚动位置；整页永远是 0 */
  scrollY: number
}

export const ARTIFACT_VIEWPORT_MIN_W = 160
export const ARTIFACT_VIEWPORT_MAX_W = 4096
export const ARTIFACT_VIEWPORT_MIN_H = 120
export const ARTIFACT_VIEWPORT_MAX_H = 8192
/** 新建节点首帧的基准宽度区间（计划 §3.1.5：约 240–400px）。 */
export const ARTIFACT_FRAME_MIN_W = 240
export const ARTIFACT_FRAME_MAX_W = 400
export const ARTIFACT_FRAME_MIN_H = 120

/** 桌面预设：没有设备信息时的缺省视口（与计划 §2.2 的 desktop 一致）。 */
export const DEFAULT_ARTIFACT_VIEWPORT: Readonly<ArtifactViewport> = Object.freeze({
  w: 1440,
  h: 900,
  dpr: 1,
  fit: 'responsive',
  capture: 'full',
  scrollY: 0,
})

// —— 设备预设（计划 §2.2）——
//
// 预设只是**视口模板**：它只提供 w/h。dpr / fit / capture 属于"这次怎么呈现"，
// 换设备时必须原样保留 —— 用户选了 2x 或 Fill，换个宽度不该把这两项悄悄改回去。
//
// 为什么不把 label 也做成 i18n key：iPhone 16 / Pixel 8 是型号名，不是需要翻译的
// 界面词；"自定义 / 整页"这类词才走 i18n。
export type DevicePresetId =
  | 'iphone-16'
  | 'iphone-se'
  | 'pixel-8'
  | 'ipad-mini'
  | 'ipad-pro-11'
  | 'laptop'
  | 'desktop'
  | 'custom'

export interface DevicePreset {
  id: DevicePresetId
  /** 型号名（不翻译）。 */
  label: string
  /** 设计视口宽（CSS px）。 */
  w: number
  /** 设计视口高（CSS px；整页截图里是最小视口高）。 */
  h: number
}

/** 预设表与计划 §2.2 的表格逐行一致（顺序就是菜单顺序）。 */
export const DEVICE_PRESETS: readonly DevicePreset[] = Object.freeze([
  Object.freeze({ id: 'iphone-16', label: 'iPhone 16', w: 393, h: 852 }),
  Object.freeze({ id: 'iphone-se', label: 'iPhone SE', w: 375, h: 667 }),
  Object.freeze({ id: 'pixel-8', label: 'Pixel 8', w: 412, h: 915 }),
  Object.freeze({ id: 'ipad-mini', label: 'iPad mini', w: 744, h: 1133 }),
  Object.freeze({ id: 'ipad-pro-11', label: 'iPad Pro 11"', w: 834, h: 1194 }),
  Object.freeze({ id: 'laptop', label: 'Laptop', w: 1280, h: 800 }),
  Object.freeze({ id: 'desktop', label: 'Desktop', w: 1440, h: 900 }),
] as DevicePreset[])

/** 新建节点 / 拖入画布的缺省设备（计划 §2.2「默认桌面」）。 */
export const DEFAULT_DEVICE_PRESET_ID: DevicePresetId = 'desktop'
/** 「自定义」不是一个尺寸，而是一条入口：尺寸来自用户输入或上次的自定义值。 */
export const DEVICE_CUSTOM_PRESET_ID: DevicePresetId = 'custom'
/** 最近用过的自定义尺寸记住几个（内存，不落 schema）。 */
export const DEVICE_RECENT_CUSTOM_MAX = 5

/** 按 id 取预设；`custom` 与未知 id 都返回 undefined（尺寸得由调用方给）。 */
export function devicePresetById(id: unknown): DevicePreset | undefined {
  const key = String(id ?? '').trim()
  if (!key) return undefined
  return DEVICE_PRESETS.find((p) => p.id === key)
}

/** 视口当前对应哪个预设；不匹配任何预设 = `custom`。 */
export function devicePresetOf(viewport: Pick<ArtifactViewport, 'w' | 'h'> | null | undefined): DevicePresetId {
  if (!viewport) return DEVICE_CUSTOM_PRESET_ID
  const hit = DEVICE_PRESETS.find((p) => p.w === viewport.w && p.h === viewport.h)
  return hit ? hit.id : DEVICE_CUSTOM_PRESET_ID
}

/** 展示名：命中预设就是型号名，否则是 i18n 的「自定义」。 */
export function deviceNameOf(viewport: Pick<ArtifactViewport, 'w' | 'h'> | null | undefined): string {
  const preset = devicePresetById(devicePresetOf(viewport))
  return preset ? preset.label : ''
}

/** 换设备时保留 dpr / fit / capture / scrollY；坏 current 一律退回缺省（不把坏值带进新文档）。 */
function viewportBase(current?: ArtifactViewport | null): ArtifactViewport {
  return normalizeArtifactViewport(current) ?? { ...DEFAULT_ARTIFACT_VIEWPORT }
}

/**
 * 预设 → 新视口。**未知 preset 返回 null**：调用方据此什么都不做（文档保持不变）。
 *
 * `custom` 也不能凭空造尺寸，所以它保留 `current` 的 w/h（= 不改文档）。真正的新尺寸
 * 走 `viewportForCustomSize`。
 */
export function viewportForPreset(
  presetId: unknown,
  current?: ArtifactViewport | null,
): ArtifactViewport | null {
  const base = viewportBase(current)
  const key = String(presetId ?? '').trim()
  if (key === DEVICE_CUSTOM_PRESET_ID) return base
  const preset = devicePresetById(key)
  if (!preset) return null
  return { ...base, w: preset.w, h: preset.h }
}

/**
 * 自定义尺寸 → 新视口。超出支持范围返回 null（**不夹**：把 5000 悄悄改成 4096 保存后
 * 就再也回不去了，计划 §2.2 的 fail closed）。
 */
export function viewportForCustomSize(
  w: unknown,
  h: unknown,
  current?: ArtifactViewport | null,
): ArtifactViewport | null {
  const width = Math.round(Number(w))
  const height = Math.round(Number(h))
  if (!Number.isInteger(width) || width < ARTIFACT_VIEWPORT_MIN_W || width > ARTIFACT_VIEWPORT_MAX_W) return null
  if (!Number.isInteger(height) || height < ARTIFACT_VIEWPORT_MIN_H || height > ARTIFACT_VIEWPORT_MAX_H) return null
  return { ...viewportBase(current), w: width, h: height }
}

/**
 * 「最近的自定义尺寸」入栈：新的在前、按 w×h 去重、最多 `limit` 条。
 *
 * 纯内存（计划 §2.2：**不进 schema**）：这是菜单的便利项，不是文档内容 —— 写进
 * board.json 会让同一份文档在不同的机器上打开时菜单不一样。
 */
export function pushRecentCustomSize(
  list: readonly { w: number; h: number }[] | null | undefined,
  size: { w: number; h: number },
  limit = DEVICE_RECENT_CUSTOM_MAX,
): { w: number; h: number }[] {
  const w = Math.round(Number(size?.w))
  const h = Math.round(Number(size?.h))
  if (!Number.isInteger(w) || !Number.isInteger(h) || w <= 0 || h <= 0) return [...(list ?? [])]
  const rest = (list ?? []).filter((it) => !(Math.round(it.w) === w && Math.round(it.h) === h))
  return [{ w, h }, ...rest].slice(0, Math.max(1, limit))
}

/**
 * 节点头部要显示的两个数：宽 = `viewport.w`，高 = **documentHeight**（不是 viewport.h）。
 *
 * 快照还没回来（或这一版没有图）时退回设计视口高并标 `fullPage:false`：宁可先说
 * 「393×852」也不能编一个文档高度。frame 尺寸永远不参与（计划 §3.1.2：用户关心的是
 * "页面多宽"，不是"框多大"）。
 */
export function viewportSizeInfo(
  viewport: Pick<ArtifactViewport, 'w' | 'h'> | null | undefined,
  documentHeight?: number | null,
): { w: number; h: number; fullPage: boolean } {
  const w = Math.round(Number(viewport?.w) || 0) || DEFAULT_ARTIFACT_VIEWPORT.w
  const h = Math.round(Number(viewport?.h) || 0) || DEFAULT_ARTIFACT_VIEWPORT.h
  const doc = Math.round(Number(documentHeight))
  if (!Number.isFinite(doc) || doc <= 0) return { w, h, fullPage: false }
  return { w, h: doc, fullPage: true }
}

/**
 * 换设备预设后的 frame（计划 §3.1.3「换设备预设 → frame 变 = 预设」）。
 *
 * 只有在**宽度还是自动值**（`artifactFrameWidth(oldViewport.w)`）时才动 frame：
 * 用户手缩过就只换视口、不动框（"我把卡片放大是为了看细节"，不是"我要改设计宽度"）。
 * 判据只看宽度：整页快照回来后高度会变成整页比例（不再是 defaultArtifactFrameSize 的
 * 猜测值），但宽度仍然是那个自动值 —— 用高度判会把每个已截图的节点都误判成"手缩过"。
 */
export function frameForPresetChange(
  frame: Pick<BoardFrame, 'x' | 'y' | 'w' | 'h'>,
  oldViewport: ArtifactViewport,
  newViewport: ArtifactViewport,
): { x: number; y: number; w: number; h: number } | null {
  if (Math.round(frame.w) !== artifactFrameWidth(oldViewport.w)) return null
  const size = defaultArtifactFrameSize(newViewport)
  if (Math.round(frame.w) === size.w && Math.round(frame.h) === size.h) return null
  // 围着中心换尺寸：设备菜单是在"这个落点"上换设备，卡片不该跳走。
  const cx = frame.x + frame.w / 2
  const cy = frame.y + frame.h / 2
  return {
    x: Math.round(cx - size.w / 2),
    y: Math.round(cy - size.h / 2),
    w: size.w,
    h: size.h,
  }
}

/**
 * `⌥` + 拖手柄：画框宽度**就是**新的设计宽度（计划 §3.1.3 的 reflow）。
 *
 * 返回 null = 文档不变：默认拖手柄只缩快照，`⌥` 才改 viewport —— 这条判据必须共享，
 * 否则两个入口迟早不一致。
 *
 * `fromFrameW` 是**这次拖动开始时**的 frame 宽（画布的手势起点）。只看"拖动有没有改
 * 宽度"：只拉高/拉低时设计宽度没变，不该把 393 的页面按 322 的画框重排一遍。
 * 缺省（没有手势上下文）时只看 `frame.w !== viewport.w`。
 *
 * `h` 保持不动：整页截图里 `h` 只是**最小视口高**，真正的高度来自 documentHeight。
 * 跟着 frame 高度改 h 会让 `100vh` 的页面在"只是把卡片拉宽"时突然换一个首屏高度 ——
 * 那是用户没要求的重排（计划里 "viewport.h 视情况" 的那条"情况"：不适用）。
 */
export function viewportAfterAltResize(
  current: ArtifactViewport | null | undefined,
  frame: Pick<BoardFrame, 'w' | 'h'>,
  fromFrameW?: number | null,
): ArtifactViewport | null {
  const base = viewportBase(current)
  const w = Number(frame?.w)
  if (!Number.isFinite(w) || w <= 0) return null
  const from = Number(fromFrameW)
  if (Number.isFinite(from) && from > 0 && Math.abs(Math.round(w) - Math.round(from)) < 1) return null
  const next = clampInt(w, ARTIFACT_VIEWPORT_MIN_W, ARTIFACT_VIEWPORT_MAX_W)
  if (next === base.w) return null
  return { ...base, w: next }
}

function clampInt(v: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, Math.round(v)))
}

function isViewportFit(v: unknown): v is ArtifactViewportFit {
  return v === 'responsive' || v === 'fit' || v === 'fill'
}

function isViewportCapture(v: unknown): v is ArtifactViewportCapture {
  return v === 'full' || v === 'viewport'
}

/**
 * 校验并补全一个 viewport 对象。**整份**非法返回 null（调用方据此判坏文档），
 * 不做"超范围就夹一下"——那会把用户写的 5000 悄悄变成 4096，保存后永远回不去。
 *
 * `capture` 的缺省决定 `dpr` 的缺省：整页 1x / 视口 2x（计划 §2.2）。顺序不能反，
 * 否则 `{w,h,capture:'viewport'}` 会拿到整页的 1x。
 *
 * `dpr: 0` 与缺省等价：Go 侧的 `DPR int json:"dpr,omitempty"` 把 0 当作"没写"
 * （P0-A 的契约）。0 不是"零倍图"，也不是坏数据 —— 按 capture 的缺省补 1 / 2。
 */
export function normalizeArtifactViewport(raw: unknown): ArtifactViewport | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const v = raw as Record<string, unknown>
  if (!Number.isInteger(v.w) || (v.w as number) < ARTIFACT_VIEWPORT_MIN_W || (v.w as number) > ARTIFACT_VIEWPORT_MAX_W) return null
  if (!Number.isInteger(v.h) || (v.h as number) < ARTIFACT_VIEWPORT_MIN_H || (v.h as number) > ARTIFACT_VIEWPORT_MAX_H) return null
  const capture = v.capture === undefined ? 'full' : v.capture
  if (!isViewportCapture(capture)) return null
  const rawDpr = v.dpr === undefined || v.dpr === 0 ? undefined : v.dpr
  const dpr = rawDpr === undefined ? (capture === 'viewport' ? 2 : 1) : rawDpr
  if (dpr !== 1 && dpr !== 2 && dpr !== 3) return null
  const fit = v.fit === undefined ? 'responsive' : v.fit
  if (!isViewportFit(fit)) return null
  const scrollY = v.scrollY === undefined ? 0 : v.scrollY
  if (typeof scrollY !== 'number' || !Number.isFinite(scrollY) || scrollY < 0) return null
  return { w: v.w as number, h: v.h as number, dpr, fit, capture, scrollY }
}

/**
 * 节点**实际生效**的视口：显式 viewport 原样用；没有就用 frame 尺寸（旧文档语义）。
 *
 * frame 可能小于/大于合法区间（旧板、手写文档、用户把卡片缩到 200px）：这里夹到
 * 快照服务接受的范围内，否则每一帧都发一次必然 VIEWPORT_UNSUPPORTED 的请求。
 * 夹过之后仍以 frame 的宽高比为准 —— "旧文档 = 按卡片宽度渲染"这条语义不变。
 */
export function effectiveArtifactViewport(
  viewport: ArtifactViewport | null | undefined,
  frame: Pick<BoardFrame, 'w' | 'h'>,
): ArtifactViewport {
  if (viewport) return { ...viewport }
  return {
    w: clampInt(frame.w, ARTIFACT_VIEWPORT_MIN_W, ARTIFACT_VIEWPORT_MAX_W),
    h: clampInt(frame.h, ARTIFACT_VIEWPORT_MIN_H, ARTIFACT_VIEWPORT_MAX_H),
    dpr: 1,
    fit: 'responsive',
    capture: 'full',
    scrollY: 0,
  }
}

/**
 * 发给快照服务的 viewport。**capture 一律写 full**：P0 的 `artifact:snapshot` 只产出
 * 整页（视口截图回 UNSUPPORTED，见 electron/artifact-snapshot.ts）。文档里的
 * capture='viewport' 仍然保留（live/降级用），只是画布卡片刻意展示整页。
 */
export function snapshotViewportOf(viewport: ArtifactViewport): ArtifactViewport {
  // 整页通道只产出 full。document 的 capture='viewport' 是给 live/降级用的，卡片这里
  // 把它降级成整页图；**dpr 必须同时回到整页缺省 1x** —— 否则"视口 2x"会被误当成
  // "整页 2x"（9 张 1440×4000 的 2x 解码是数百 MB，正是计划 §2.2 要避免的）。
  // 显式 capture='full' 的 dpr 原样保留（用户/预设真的选了 2x 就照做）。
  return viewport.capture === 'viewport'
    ? { ...viewport, capture: 'full', dpr: 1 }
    : { ...viewport, capture: 'full' }
}

/**
 * 快照的缓存键：artifact / **解析后的**版本 / 入口 / viewport（含 dpr）/ 配色。
 *
 * 与计划 §2.5 的 RenderKey 同口径：frame **不进键**（改节点大小只改显示，不重截）；
 * 版本必须是 effective（0 = follow latest 时由调用方先解析），否则所有跟随最新的
 * 节点会共用一个 `v0` 槽位。effective 为 0 / 缺字段时返回空串 = 不缓存、不请求。
 *
 * `fit` 也不进键：Responsive / Fit / Fill 是**纯 CSS 取景**（contain / cover），
 * 同一张整页图换个取景方式不需要重新截一次（计划 §2.5 的 RenderKeyParts 里同样没有
 * fit）。把 fit 写进键的后果是"点一下 Fill 就全画布重截一遍"。
 */
export function snapshotKeyFor(parts: {
  artifactId: string
  version: number
  entry: string
  viewport: ArtifactViewport | null | undefined
  scheme: 'light' | 'dark'
}): string {
  const id = String(parts.artifactId ?? '').trim()
  const version = Math.floor(Number(parts.version) || 0)
  const entry = normEntryPath(parts.entry)
  if (!id || version <= 0 || !entry || !parts.viewport) return ''
  const vp = parts.viewport
  return [
    id,
    version,
    entry,
    vp.w,
    vp.h,
    vp.dpr,
    vp.capture,
    vp.scrollY,
    parts.scheme === 'dark' ? 'dark' : 'light',
  ].join('|')
}

/**
 * 新节点的首帧宽度：按视口宽的 0.82 缩到一个可读的区间（手机 ~322、桌面夹到 400）。
 * 不按画布尺寸算 —— "自动适配画布"会让一块板上两个节点大小完全不可比。
 */
export function artifactFrameWidth(viewportW: number): number {
  const w = Number.isFinite(viewportW) ? viewportW : DEFAULT_ARTIFACT_VIEWPORT.w
  return clampInt(w * 0.82, ARTIFACT_FRAME_MIN_W, ARTIFACT_FRAME_MAX_W)
}

/** 新节点的首帧尺寸：按 viewport 的宽高比给一个"还没截图时的合理猜测"。 */
export function defaultArtifactFrameSize(viewport: ArtifactViewport): { w: number; h: number } {
  const w = artifactFrameWidth(viewport.w)
  const h = Math.max(ARTIFACT_FRAME_MIN_H, Math.round((w * viewport.h) / viewport.w))
  return { w, h }
}

/**
 * 第一张整页快照回来之后的 frame 尺寸：宽度不变，高度按 `viewport.w : documentHeight`
 * 取整页比例（计划 §3.1.5 / §5.2：每个 frame 保持自己的宽高比、完整可见）。
 *
 * documentHeight 非法时返回 null —— 调用方保持首帧猜测，不做任何猜测性缩放。
 */
export function initialFrameSizeFor(
  viewport: ArtifactViewport,
  documentHeight: number,
): { w: number; h: number } | null {
  if (!Number.isFinite(documentHeight) || documentHeight <= 0) return null
  const w = artifactFrameWidth(viewport.w)
  const h = Math.max(ARTIFACT_FRAME_MIN_H, Math.round((w * documentHeight) / viewport.w))
  return { w, h }
}

/**
 * frame 是否还是"自动创建的那个"（没被用户手动缩过）。
 *
 * 不持久化"自动尺寸"标记（那会往 board.json 里塞渲染态字段）：首帧尺寸是视口的纯函数，
 * 比较当前值即可。用户手缩过之后 w/h 不再等于它，后续快照永远不再自动改 frame。
 */
export function isDefaultArtifactFrame(
  frame: Pick<BoardFrame, 'w' | 'h'>,
  viewport: ArtifactViewport,
): boolean {
  const d = defaultArtifactFrameSize(viewport)
  return Math.round(frame.w) === d.w && Math.round(frame.h) === d.h
}

/**
 * 对某个 Artifact 的引用（不复制内容字节）。
 *
 * version 的两种语义（P0-4）：
 *   · `> 0` = **pin** 到这一版。默认形状：Board 的价值是旧文档能复现当时的画面，
 *     所以新建引用一律写具体版本；
 *   · `=== 0` = **follow latest**。作者显式选的"跟随最新"：评审页/总览页这类节点
 *     永远要看当前实现。旧 Board 的 version>0 行为完全不变 —— 它只会在作者亲手点了
 *     "跟随最新"之后才随最新漂，那是用户意图，不是实现偷偷漂移。
 *   · `< 0` 非法（Go 侧同样拒）：它不是"比最新更早"，只是坏数据。
 *
 * 0 就是唯一表达 follow latest 的方式（schema 1 时代不升版就靠它）。
 * schema 2 的 viewport / label 是**另外的字段**，不参与版本语义：无论 pin 还是 follow，
 * 节点都按同一个视口渲染。兼容仍然是单向的：旧 board 永远能读；没放宽校验的旧 bridge
 * 读到 0 或 schema 2 会按 BOARD_INVALID 拒绝整份文档（fail closed，不会悄悄改成 v1）。
 * 0 / 2 只在用户显式操作（选"跟随最新"）或保存时写盘，所以代价是"老客户端打不开比它
 * 新的板"，而不是"旧板被改写"。
 */
export interface BoardArtifactRef {
  artifactId: string
  version: number
  entry: string
  /** 渲染提示：snapshot（默认）/ live / design。 */
  display?: 'snapshot' | 'live' | 'design'
  /** 节点视口（schema 2，计划 §2.2）。缺省 = 等于 frame 尺寸的旧行为。 */
  viewport?: ArtifactViewport
  /** 变体名（schema 2，计划 §2.3）：≤ 80 字符，空串 = 没有名字。 */
  label?: string
}

/**
 * 变体组内的坐标（schema 2，计划 §2.3 / §2.6）。
 *
 * 不是自由文本：`groupId` 指向 BoardDoc.groups，`style` / `breakpoint` 的合法组合由
 * 组的 `axis` 决定（一组最多一个轴）。P0-C1 只做**读写保留**，不做变体 UI。
 */
export interface ArtifactVariantRef {
  groupId: string
  /** axis=style | matrix */
  style?: string
  /** axis=breakpoint | matrix；>0 的整数 */
  breakpoint?: number
}

/** 画布上的 Artifact 节点。 */
export interface ArtifactNode {
  id: string
  kind: 'artifact'
  frame: BoardFrame
  artifact: BoardArtifactRef
  /** 所属变体组（缺省 = 未分组）。 */
  variant?: ArtifactVariantRef
}

export type VariantGroupAxis = 'style' | 'breakpoint' | 'matrix'

export interface VariantGroupLayout {
  mode: 'row' | 'column' | 'matrix' | 'free'
  /** 间距（世界坐标 px），0..200 */
  gap: number
}

/**
 * 变体组（schema 2，计划 §2.3）。
 *
 * 为什么 P0-C1 就把它读进来：P0-A 的 `board_save` 会写 groups，而这里的每一处编辑
 * 都会把整份 BoardDoc 写回去 —— 不认识就丢弃，等于用户改个标题就把变体组删了。
 * 这里只保证**形状与往返**，一致性校验（成员/坐标轴）是 Go 侧 ValidateBoardDoc 的事。
 */
export interface VariantGroup {
  id: string
  title: string
  axis: VariantGroupAxis
  layout: VariantGroupLayout
  base?: BoardArtifactRef
  members: string[]
}

// BoardElement 复用现有元素形状，但补一个 kind（BoardNode 的判别键）。
// 现有 WhiteboardElement 用 type；转换函数负责 type ↔ kind，组件迁移时只改判别键。
export type BoardElement = WhiteboardElement & { kind: WhiteboardElement['type'] }

export type BoardNode = ArtifactNode | BoardElement

/**
 * 连线。
 *
 * 没有 `type` 字段（旧白板箭头是 `{type:'arrow'}`）：Board 的 edges 里只可能是连线，
 * 判别键是冗余的；而 Go 侧 BoardEdge 没有这个字段且校验器 fail closed（未知字段即
 * 坏文档），所以 boardFromWhiteboard 会把它剥掉、boardToWhiteboard 再补回来。
 */
export interface BoardEdge {
  id: string
  from: string
  to: string
  label?: string
  dashed?: boolean
}

export interface BoardDoc {
  /**
   * 渲染侧永远是**当前** schema（3）。
   *
   * 读入时接受 1 / 2 / 3（`boardFromWire`），语义按同一套规则解释 —— 旧文档的节点没有
   * viewport/groups/comments，等价于"按 frame 尺寸整页截图、没有评论"。写出时一律 3
   * （计划 §2.3 / P2-D 契约 §2：写当前版本的最小文档与写旧版等价）。
   */
  schema: 3
  title: string
  /** 旧白板场景的副标题（画布头部在渲染）。Go 侧 BoardDoc 已保留该可选字段。 */
  subtitle?: string
  viewport?: BoardViewport
  nodes: BoardNode[]
  /** 变体组（schema 2）。空数组在读写两侧都归一化为"缺省"。 */
  groups?: VariantGroup[]
  /** 板级评论（schema 3）。空数组在读写两侧都归一化为"缺省"。 */
  comments?: BoardComment[]
  edges: BoardEdge[]
}

/**
 * 一条板级评论（schema 3，P2-D 契约 §2.2）。
 *
 * 钉点用**世界坐标**（x/y）而不是挂在节点上：节点可以删、可以移动，而评论指的是"画布上
 * 的这个位置"。nodeId 只是添加时的关联信息（恰好选中一个节点才记），不承担定位 ——
 * 节点被删掉后评论仍然有效，钉点不动。
 *
 * createdAt / resolvedAt 是 epoch 毫秒整数；resolvedAt 缺省 = 未解决（不另设 bool，
 * 两份真值会漂移）。钉点编号按 createdAt 升序。
 */
export interface BoardComment {
  /** 1..64 个 [A-Za-z0-9_-]，同一块板内唯一。 */
  id: string
  /** 钉点左上角的世界坐标（有限，|v| ≤ 1e7）。 */
  x: number
  y: number
  /** 可选锚点：添加时恰好选中 1 个节点才记。节点删了也不影响这条评论。 */
  nodeId?: string
  /** 正文 1..2000 字符（trim 后非空）。 */
  body: string
  /** 作者名 ≤ 80 字符；空串归一化为缺省。 */
  author?: string
  /** 创建时间（epoch ms 整数 > 0）。 */
  createdAt: number
  /** 解决时间（epoch ms 整数 > 0）；缺省 = 未解决。 */
  resolvedAt?: number
}

// —— 评论的上限（与 Go 侧 artifacts/board.go 的 boardMaxComment* 一一对应）——
//
// 两边必须同时改：一侧放宽、另一侧没改 = 前端认为能存、bridge 回 BOARD_INVALID，
// 用户写的东西在保存那一刻才失败（最糟的失败时机）。
/** 一块板最多几条评论（契约 §2.2）。 */
export const BOARD_MAX_COMMENTS = 200
/** 正文上限（按字符计）。 */
export const BOARD_COMMENT_BODY_MAX = 2000
/** 作者名上限。 */
export const BOARD_COMMENT_AUTHOR_MAX = 80
/** 评论 id 长度上限。 */
export const BOARD_COMMENT_ID_MAX = 64
/** 钉点坐标绝对值上限（1e7）。 */
export const BOARD_COMMENT_COORD_MAX = 1e7
/** 评论 id 的字符集：进 DOM 的 data 属性与选择器，所以限制成这套（同 Go 侧）。 */
export const BOARD_COMMENT_ID_RE = /^[A-Za-z0-9_-]{1,64}$/

/**
 * board.json 的节点形状（线上形状）。
 *
 * ArtifactNode 在渲染侧本来就带 frame；元素节点在渲染侧是平铺 x/y/w/h，
 * 写盘时收进 frame，并去掉旧 Canvas 的 type 判别键（Go 的 DisallowUnknownFields
 * 会把它当坏文档）。这是一个**判别联合**，不是 `Record<string, unknown>`：
 * 拼错字段名应该在 tsc 就失败，而不是等 bridge 的 BAD_REQUEST。
 */
export type BoardWireNode =
  | Omit<ArtifactNode, 'frame'> & { frame: BoardFrame }
  | Omit<BoardElement, 'x' | 'y' | 'w' | 'h' | 'type'> & { frame: BoardFrame }

export interface BoardWireDoc {
  schema: 3
  title: string
  subtitle?: string
  viewport?: BoardViewport
  nodes: BoardWireNode[]
  groups?: VariantGroup[]
  comments?: BoardComment[]
  edges: BoardEdge[]
}

/**
 * board.json 的 schema 版本：**写**永远是这一版。
 *
 * 读接受 1 / 2 / 3（旧板必须继续打开，渲染 diff 为空）；写 3 是为了 viewport / label /
 * groups / comments。与 Go 的 BoardSchema 必须同时升级 —— 一侧先升，另一侧会按
 * BOARD_INVALID 拒绝整份文档（这正是 P0-A / P0-C / P2-D 要一起合入的原因）。
 */
export const BOARD_SCHEMA = 3

/** 最老的、仍能读的 schema（schema 1）：没有 viewport / groups / comments。 */
export const BOARD_SCHEMA_LEGACY = 1

/** 变体组 / 节点视口进入 schema 的版本（schema 2）。 */
export const BOARD_SCHEMA_GROUPS = 2

/**
 * 评论进入 schema 的版本（schema 3）。
 *
 * 单独一个常量，而不是拿 `BOARD_SCHEMA` 当阈值：schema < 3 的文档里出现 comments 必须
 * **拒**（契约 §2：旧 schema 带新字段 = 坏文档，fail closed）。判断写成
 * `schema < BOARD_SCHEMA_COMMENTS` 之后，将来升到 4 时这条闸口不会跟着抬高 —— 那时
 * "schema 3 带 comments" 是合法文档，只有 1/2 才是"不该有评论的旧板"。
 */
export const BOARD_SCHEMA_COMMENTS = 3

/** 能被当前构建读懂的 schema（读入后一律归一化成 BOARD_SCHEMA）。 */
export const BOARD_READABLE_SCHEMAS: readonly number[] = Object.freeze([1, 2, 3])

/** 空白板：新建 Board 的起点（也是 store 在场景到达前的占位）。 */
export function emptyBoard(): BoardDoc {
  return { schema: BOARD_SCHEMA, title: '', nodes: [], edges: [] }
}

/**
 * 一块**空白**画布的线上文档（新建画布发给 bridge 的那份）。
 *
 * title 显式写空串而不是省略：缺省虽然也能读（= 空标题），但写盘形状要稳定 ——
 * 同一块板在"新建"与"保存过一次"之后不该长得不一样（diff / 测试都靠这一点）。
 * 放进 board.ts（而不是 lib/boardCreate.ts）是为了它能在 Node 测试里与
 * `boardFromWire` 做闭环，不必把 store/transport 拖进测试包。
 */
export function buildBlankCanvasDoc(title: string): BoardWireDoc {
  return { schema: BOARD_SCHEMA, title: String(title ?? ''), nodes: [], edges: [] }
}

/**
 * 判别一个节点是不是 Artifact 节点。
 *
 * 只认 kind 而不是"有没有 artifact 字段"：字段可以手写、可以来自旧数据，判别键不行。
 */
export function isArtifactNode(n: BoardNode): n is ArtifactNode {
  return n.kind === 'artifact'
}

/** 旧 whiteboard.json → BoardDoc（兼容读取，不丢元素/箭头）。 */
export function boardFromWhiteboard(scene: WhiteboardScene): BoardDoc {
  return {
    schema: BOARD_SCHEMA,
    title: scene.title,
    // 条件展开而不是 subtitle: undefined：JSON.stringify 会丢掉 undefined 值，
    // 但对象形状里有这个键会让"键存在性"判断（in / hasOwnProperty）失真。
    ...(scene.subtitle !== undefined ? { subtitle: scene.subtitle } : {}),
    ...(scene.viewport ? { viewport: scene.viewport } : {}),
    // 旧元素用 type；BoardNode 用 kind 判别，转换时补上，渲染字段原样保留。
    nodes: scene.elements.map((e) => ({ ...e, kind: e.type })),
    // 箭头剥掉 type='arrow'：它由"在 edges 里"隐含，留着会让 Go 侧校验器按未知字段拒绝。
    // 其余字段（id/from/to/label/dashed 以及将来加的）原样保留。
    edges: scene.arrows.map(({ type: _type, ...rest }) => rest),
  }
}

/** BoardDoc → 旧 WhiteboardScene（Phase 2 复用现有 Canvas 渲染）。 */
export function boardToWhiteboard(board: BoardDoc): WhiteboardScene {
  return {
    // 白板场景有自己的 schema（1），与 Board 的 schema 2 无关：这层转换产出的是旧渲染器
    // 认识的形状，混用会让两边的版本闸互相带偏。
    schema: WHITEBOARD_SCHEMA,
    title: board.title,
    ...(board.subtitle !== undefined ? { subtitle: board.subtitle } : {}),
    ...(board.viewport ? { viewport: board.viewport } : {}),
    // 反向转换：kind → type；其余字段原样保留。ArtifactNode 不属于 scene.elements
    // （它由 ArtifactNodeView 单独渲染，塞进 elements 会让旧渲染器按未知 type 丢掉）。
    elements: board.nodes
      .filter((n): n is BoardElement => !isArtifactNode(n))
      .map((n) => {
        const { kind, ...rest } = n
        // type 放在展开之后：kind 是唯一权威（手写文档里可能留着与 kind 不一致的旧 type）。
        // 断言不会造出非法成员 —— kind 的取值域就是 WhiteboardElement['type']。
        return { ...rest, type: kind } as WhiteboardElement
      }),
    // 箭头补回 type='arrow'：旧渲染器与旧 store 都以它为判别键。
    arrows: board.edges.map((e) => ({ ...e, type: 'arrow' as const })),
  }
}

/**
 * 板头宽度（世界坐标）：只统计**非 Artifact** 元素。
 *
 * 与 boardToWhiteboard 的 elements 同一口径（ArtifactNode 不进旧场景，也就不撑宽板头）。
 * 画布每帧都要这个数：以前为了它把整块板转换一遍，500 节点 × 60fps 纯属白烧。
 */
export function boardHeadWidth(nodes: readonly BoardNode[]): number {
  let right = 0
  for (const n of nodes) {
    if (isArtifactNode(n)) continue
    right = Math.max(right, n.x + n.w)
  }
  return Math.max(WB_HEAD_MIN_W, right)
}

/**
 * 渲染侧 BoardDoc → board.json 线上形状。
 *
 * 唯一允许做 frame 化 / 去 type 的地方。store 保存与 Agent 工具写盘都走它；
 * 组件与 store 内部只认 BoardDoc 的平铺坐标。
 */
export function boardToWire(board: BoardDoc): BoardWireDoc {
  const nodes: BoardWireNode[] = board.nodes.map((n) => {
    if (isArtifactNode(n)) {
      // 显式拷贝：线上形状只认这些键（Go 侧 DisallowUnknownFields）。行内展开会把
      // 将来加的渲染态字段（比如临时测量值）一并写进用户的文档。
      const { artifactId, version, entry, display, viewport, label } = n.artifact
      return {
        id: n.id,
        kind: 'artifact' as const,
        frame: { ...n.frame },
        artifact: {
          artifactId,
          version,
          entry,
          ...(display !== undefined ? { display } : {}),
          ...(viewport !== undefined
            ? {
              viewport: {
                w: viewport.w,
                h: viewport.h,
                dpr: viewport.dpr,
                fit: viewport.fit,
                capture: viewport.capture,
                scrollY: viewport.scrollY,
              },
            }
            : {}),
          ...(label ? { label } : {}),
        },
        ...(n.variant
          ? {
            variant: {
              groupId: n.variant.groupId,
              ...(n.variant.style !== undefined ? { style: n.variant.style } : {}),
              ...(n.variant.breakpoint !== undefined ? { breakpoint: n.variant.breakpoint } : {}),
            },
          }
          : {}),
      }
    }
    const { type: _type, x, y, w, h, ...rest } = n
    return { ...rest, frame: { x, y, w, h } }
  })
  return {
    schema: BOARD_SCHEMA,
    title: board.title,
    ...(board.subtitle !== undefined ? { subtitle: board.subtitle } : {}),
    ...(board.viewport ? { viewport: { ...board.viewport } } : {}),
    nodes,
    ...(board.groups && board.groups.length ? { groups: board.groups.map(writeGroup) } : {}),
    // 空 comments 按缺省省略（契约 §2.2）：删掉最后一条评论后，文档要与"从来没有评论"
    // 逐字节相同，否则每次"加一条再删掉"都会在历史里留下一个空字段的假 diff。
    ...(board.comments && board.comments.length ? { comments: board.comments.map(writeComment) } : {}),
    // edges 没有 type；显式拷贝，避免把未来加的渲染字段带进 Go 的 fail-closed 校验。
    edges: board.edges.map((e) => ({
      id: e.id,
      from: e.from,
      to: e.to,
      ...(e.label !== undefined ? { label: e.label } : {}),
      ...(e.dashed !== undefined ? { dashed: e.dashed } : {}),
    })),
  }
}

/**
 * 评论的线上形状：显式拷贝。
 *
 * 行内展开会把将来加的渲染态字段（比如"正在编辑"）写进用户的文档，而 Go 侧
 * DisallowUnknownFields 会把那份文档判成坏文档 —— 所以这里逐个字段列。
 */
function writeComment(c: BoardComment): BoardComment {
  return {
    id: c.id,
    x: c.x,
    y: c.y,
    ...(c.nodeId ? { nodeId: c.nodeId } : {}),
    body: c.body,
    ...(c.author ? { author: c.author } : {}),
    createdAt: c.createdAt,
    ...(c.resolvedAt !== undefined ? { resolvedAt: c.resolvedAt } : {}),
  }
}

/** 组的线上形状：显式拷贝，空 members 仍然写（Go 侧是必填数组）。 */
function writeGroup(g: VariantGroup): VariantGroup {
  return {
    id: g.id,
    title: g.title,
    axis: g.axis,
    layout: { mode: g.layout.mode, gap: g.layout.gap },
    ...(g.base ? { base: writeArtifactRef(g.base) } : {}),
    members: [...g.members],
  }
}

function writeArtifactRef(ref: BoardArtifactRef): BoardArtifactRef {
  const out: BoardArtifactRef = { artifactId: ref.artifactId, version: ref.version, entry: ref.entry }
  if (ref.display !== undefined) out.display = ref.display
  if (ref.viewport) out.viewport = { ...ref.viewport }
  if (ref.label) out.label = ref.label
  return out
}

/**
 * board.json 线上形状 → 渲染侧 BoardDoc。
 *
 * 宽进：同时接受线上 frame 和旧白板平铺 x/y/w/h（兼容手写/旧转换器写出的文件）。
 * 但坏到无法渲染的节点直接返回 null，让调用方显示"文档损坏"，而不是画半块板。
 */
export function boardFromWire(raw: unknown): BoardDoc | null {
  if (!isRecord(raw)) return null
  // 读 1 / 2 / 3，写 3。更高版本一律 fail closed：画出半块板比"这块板需要更新版本"更糟
  // （错误发生在用户点了保存之后）。三档的差别只是**多了哪些可选字段**：
  //   · 1：没有 viewport / groups / comments；
  //   · 2：有 viewport / groups，没有 comments；
  //   · 3：当前形状。
  const schema = raw.schema
  if (typeof schema !== 'number' || !BOARD_READABLE_SCHEMAS.includes(schema)) return null
  const legacy = schema === BOARD_SCHEMA_LEGACY
  // schema < 3 的文档里出现 comments 必须拒（Go 侧同一口径）：它声明自己是旧版本、内容
  // 却是新版本，只可能是坏数据或有人手改过 schema 号。空数组一样拒 —— 判据是"字段存在"。
  if (schema < BOARD_SCHEMA_COMMENTS && raw.comments !== undefined) return null
  // P0-A 的契约：schema 1 **不许**出现 schema 2 的专有字段（groups / artifact.viewport /
  // artifact.label / node.variant）。旧客户端写的字段出现在旧 schema 里只可能是坏数据或
  // 有人手改过 schema 号；按未知形状处理（整份拒绝）比"读进来再按 2 写回去"安全 ——
  // 后者会把一份本来不属于任何版本的文档悄悄升格。
  if (legacy && raw.groups !== undefined) return null
  // title 在存储契约里是**可缺省**的（Go 的 ValidateBoardDoc 只校验 schema/nodes，
  // 空板常量就是 `{"schema":1,"nodes":[]}`）。这里跟同一条契约：缺省 = 空标题，
  // 只有"给了但不是字符串"才是坏文档 —— 否则 bridge 自己写的空板会打不开。
  if (raw.title !== undefined && typeof raw.title !== 'string') return null
  if (!Array.isArray(raw.nodes)) return null

  const nodes: BoardNode[] = []
  for (const value of raw.nodes) {
    if (!isRecord(value) || typeof value.id !== 'string' || !value.id.trim()) return null
    const frame = readFrame(value.frame) ?? readFrame(value)
    if (!frame) return null
    // variant 是节点字段（不属于 artifact 引用）：任何 kind 带它都是 schema 2 形状。
    if (legacy && value.variant !== undefined) return null
    if (value.kind === 'artifact') {
      if (legacy && isRecord(value.artifact) &&
        (value.artifact.viewport !== undefined || value.artifact.label !== undefined)) return null
      const artifact = parseArtifactRef(value.artifact)
      if (!artifact) return null
      const variant = value.variant === undefined ? undefined : parseVariantRef(value.variant)
      if (value.variant !== undefined && !variant) return null
      nodes.push({
        id: value.id,
        kind: 'artifact',
        frame,
        artifact,
        ...(variant ? { variant } : {}),
      })
      continue
    }
    const kind = value.kind ?? value.type
    if (!isElementKind(kind)) return null
    // 去掉线上专有字段与旧 type，再补渲染侧平铺坐标与 type。
    const { frame: _frame, type: _type, artifact: _artifact, variant: _variant, ...rest } = value
    nodes.push({
      ...rest,
      id: value.id,
      kind,
      type: kind,
      x: frame.x,
      y: frame.y,
      w: frame.w,
      h: frame.h,
    } as BoardElement)
  }

  const edges: BoardEdge[] = []
  if (raw.edges !== undefined) {
    if (!Array.isArray(raw.edges)) return null
    for (const value of raw.edges) {
      if (!isRecord(value) || typeof value.id !== 'string' || typeof value.from !== 'string' || typeof value.to !== 'string') {
        return null
      }
      edges.push({
        id: value.id,
        from: value.from,
        to: value.to,
        ...(typeof value.label === 'string' ? { label: value.label } : {}),
        ...(typeof value.dashed === 'boolean' ? { dashed: value.dashed } : {}),
      })
    }
  }

  const viewport = readViewport(raw.viewport)
  const groups = raw.groups === undefined ? undefined : readGroups(raw.groups)
  if (raw.groups !== undefined && !groups) return null
  // 空数组归一化成"缺省"：写出时省略空数组，读回再写才稳定（往返相等）。
  const keptGroups = groups && groups.length ? groups : undefined
  const comments = raw.comments === undefined ? undefined : readComments(raw.comments)
  if (raw.comments !== undefined && !comments) return null
  const keptComments = comments && comments.length ? comments : undefined
  return {
    schema: BOARD_SCHEMA,
    title: typeof raw.title === 'string' ? raw.title : '',
    ...(typeof raw.subtitle === 'string' ? { subtitle: raw.subtitle } : {}),
    ...(viewport ? { viewport } : {}),
    nodes,
    ...(keptGroups ? { groups: keptGroups } : {}),
    ...(keptComments ? { comments: keptComments } : {}),
    edges,
  }
}

/**
 * 评论数组的线上 → 渲染侧（null = 这份文档坏了）。
 *
 * 与 Go 的 validateBoardComments 逐条对齐：任何一条不合规就整份拒绝（fail closed）——
 * 悄悄丢掉一条坏评论等于让用户以为"我写的东西没了"，而它其实是文档坏了。
 */
function readComments(v: unknown): BoardComment[] | null {
  if (!Array.isArray(v)) return null
  if (v.length > BOARD_MAX_COMMENTS) return null
  const out: BoardComment[] = []
  const ids = new Set<string>()
  for (const item of v) {
    const c = parseBoardComment(item)
    if (!c || ids.has(c.id)) return null
    ids.add(c.id)
    out.push(c)
  }
  return out
}

/** 单条评论的线上 → 渲染侧（null = 这条不合规）。 */
export function parseBoardComment(v: unknown): BoardComment | null {
  if (!isRecord(v)) return null
  const { id, x, y, body, createdAt } = v
  if (typeof id !== 'string' || !BOARD_COMMENT_ID_RE.test(id)) return null
  if (!isFiniteNumber(x) || !isFiniteNumber(y)) return null
  if (Math.abs(x) > BOARD_COMMENT_COORD_MAX || Math.abs(y) > BOARD_COMMENT_COORD_MAX) return null
  if (typeof body !== 'string') return null
  const text = body.trim()
  if (!text || [...text].length > BOARD_COMMENT_BODY_MAX) return null
  if (!isFiniteNumber(createdAt) || !Number.isInteger(createdAt) || createdAt <= 0) return null
  if (v.nodeId !== undefined && typeof v.nodeId !== 'string') return null
  if (v.author !== undefined && typeof v.author !== 'string') return null
  const author = typeof v.author === 'string' ? v.author.trim() : ''
  if ([...author].length > BOARD_COMMENT_AUTHOR_MAX) return null
  let resolvedAt: number | undefined
  if (v.resolvedAt !== undefined) {
    if (!isFiniteNumber(v.resolvedAt) || !Number.isInteger(v.resolvedAt) || v.resolvedAt <= 0) return null
    resolvedAt = v.resolvedAt
  }
  const nodeId = typeof v.nodeId === 'string' ? v.nodeId.trim() : ''
  return {
    id,
    x,
    y,
    ...(nodeId ? { nodeId } : {}),
    body: text,
    ...(author ? { author } : {}),
    createdAt,
    ...(resolvedAt !== undefined ? { resolvedAt } : {}),
  }
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return !!v && typeof v === 'object' && !Array.isArray(v)
}

function isFiniteNumber(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v)
}

function isElementKind(v: unknown): v is BoardElement['kind'] {
  return v === 'card' || v === 'text' || v === 'note' || v === 'shape'
}

function readFrame(v: unknown): BoardFrame | null {
  if (!isRecord(v)) return null
  const { x, y, w, h } = v
  if (!isFiniteNumber(x) || !isFiniteNumber(y) || !isFiniteNumber(w) || !isFiniteNumber(h)) return null
  return { x, y, w, h }
}

function readViewport(v: unknown): BoardViewport | null {
  if (!isRecord(v)) return null
  const { x, y, k } = v
  if (!isFiniteNumber(x) || !isFiniteNumber(y) || !isFiniteNumber(k) || k <= 0) return null
  return { x, y, k }
}

export function parseArtifactRef(v: unknown): BoardArtifactRef | null {
  if (!isRecord(v) || typeof v.artifactId !== 'string' || !v.artifactId.trim()) return null
  if (typeof v.entry !== 'string' || !v.entry.trim()) return null
  // 0 = follow latest（合法）；负版本是坏数据。**不能**把 <=0 一律拒：那会让"跟随最新"
  // 的节点在读取时整块板判成坏文档（boardFromWire 是 fail closed 的）。
  // Go 侧是 `int`：1.5 这种小数在编码时就该失败，**不** floor —— 把 1.5 读成 1 等于
  // 悄悄换了一个版本，而且再保存回去时用户文档已经被改写。
  if (!Number.isInteger(v.version) || (v.version as number) < 0) return null
  // 新字段 fail closed：viewport 形状不对 / label 超长都拒绝整份文档（P0-A 的
  // ValidateBoardDoc 同口径）。display 沿用旧行为（不认识就忽略）—— 它不是本期加的，
  // 收紧会让已有的 schema 1 文档打不开。
  let viewport: ArtifactViewport | undefined
  if (v.viewport !== undefined) {
    const vp = normalizeArtifactViewport(v.viewport)
    if (!vp) return null
    viewport = vp
  }
  let label: string | undefined
  if (v.label !== undefined) {
    if (typeof v.label !== 'string') return null
    const text = v.label.trim()
    if (text.length > 80) return null
    if (text) label = text
  }
  return {
    artifactId: v.artifactId,
    version: v.version as number,
    entry: v.entry,
    ...(v.display === 'snapshot' || v.display === 'live' || v.display === 'design' ? { display: v.display } : {}),
    ...(viewport ? { viewport } : {}),
    ...(label !== undefined ? { label } : {}),
  }
}

/** 变体坐标：形状不合法就拒绝整份文档（组的一致性校验留给 Go）。 */
export function parseVariantRef(v: unknown): ArtifactVariantRef | null {
  if (!isRecord(v) || typeof v.groupId !== 'string' || !v.groupId.trim()) return null
  let style: string | undefined
  if (v.style !== undefined) {
    if (typeof v.style !== 'string') return null
    const text = v.style.trim()
    if (!text || text.length > 40) return null
    style = text
  }
  let breakpoint: number | undefined
  if (v.breakpoint !== undefined) {
    if (!Number.isInteger(v.breakpoint) || (v.breakpoint as number) <= 0) return null
    breakpoint = v.breakpoint as number
  }
  return {
    groupId: v.groupId,
    ...(style !== undefined ? { style } : {}),
    ...(breakpoint !== undefined ? { breakpoint } : {}),
  }
}

const GROUP_AXES: readonly VariantGroupAxis[] = ['style', 'breakpoint', 'matrix']
const GROUP_MODES: readonly VariantGroupLayout['mode'][] = ['row', 'column', 'matrix', 'free']

/**
 * 变体组：只校验**字段形状**（类型/枚举/范围），不校验成员是否存在或坐标是否匹配轴。
 *
 * 后者是 Go 的 ValidateBoardDoc 的职责：前端也判一遍等于把同一套规则写两份，改一处
 * 漏一处就会出现"bridge 放行、画布说坏文档"。这里的底线是"不认识的数据不许被静默
 * 丢弃"—— 形状不对就整份失败，而不是读进来再写回去时把组弄丢。
 */
function readGroups(v: unknown): VariantGroup[] | null {
  if (!Array.isArray(v)) return null
  const out: VariantGroup[] = []
  const ids = new Set<string>()
  for (const value of v) {
    if (!isRecord(value) || typeof value.id !== 'string' || !value.id.trim() || ids.has(value.id)) return null
    ids.add(value.id)
    if (value.title !== undefined && typeof value.title !== 'string') return null
    const axis = value.axis === undefined ? 'style' : value.axis
    if (!GROUP_AXES.includes(axis as VariantGroupAxis)) return null
    let layout: VariantGroupLayout = { mode: 'row', gap: 24 }
    if (value.layout !== undefined) {
      if (!isRecord(value.layout)) return null
      const mode = value.layout.mode === undefined ? 'row' : value.layout.mode
      if (!GROUP_MODES.includes(mode as VariantGroupLayout['mode'])) return null
      const gap = value.layout.gap === undefined ? 24 : value.layout.gap
      if (typeof gap !== 'number' || !Number.isFinite(gap) || gap < 0 || gap > 200) return null
      layout = { mode: mode as VariantGroupLayout['mode'], gap }
    }
    let base: BoardArtifactRef | undefined
    if (value.base !== undefined) {
      const ref = parseArtifactRef(value.base)
      if (!ref) return null
      base = ref
    }
    // Go 侧 `Members []string` 的 nil = 空组（刚建组、还没落成员，计划 §2.3 规则 7）。
    // 缺省与 `[]` 等价；给了就必须是字符串数组（null / 字符串 / 对象都是坏文档）。
    if (value.members !== undefined && !Array.isArray(value.members)) return null
    const members: string[] = []
    const seen = new Set<string>()
    for (const member of Array.isArray(value.members) ? value.members : []) {
      if (typeof member !== 'string' || !member.trim() || seen.has(member)) return null
      seen.add(member)
      members.push(member)
    }
    out.push({
      id: value.id,
      title: typeof value.title === 'string' ? value.title : '',
      axis: axis as VariantGroupAxis,
      layout,
      ...(base ? { base } : {}),
      members,
    })
  }
  return out
}

// —— 版本语义（P0-4）：0 = follow latest，>0 = pin ——
//
// 这三个纯函数是"一个引用到底指哪一版"的**唯一**判据：节点卡片、封面缓存键、版本菜单、
// focus 打开产物标签都从这里取，任何一处自己写 `version || latest` 都会分叉（0 是 falsy，
// 于是 `0 || latest` 恰好对、`latest || 0` 恰好错，改天有人换个顺序就静默出 bug）。

/** 这个引用是否跟随最新（version === 0）。负版本按非法处理：不当作 follow。 */
export function isFollowLatest(ref: Pick<BoardArtifactRef, 'version'> | null | undefined): boolean {
  return ref?.version === 0
}

/**
 * 引用实际指向的版本：pin 时就是它自己；follow latest 时是传入的 latest。
 *
 * latest 未知（列表还没拉/产物已删/别的会话）时返回 **0**，调用方据此显示"等待最新
 * 版本"并给占位 —— 绝不把 0 当成真实版本号渲染成 `v0`，那会让用户以为产物只有 v0。
 */
export function resolvedArtifactVersion(
  ref: Pick<BoardArtifactRef, 'version'> | null | undefined,
  latestVersion: number | null | undefined,
): number {
  if (!ref) return 0
  if (!isFollowLatest(ref)) return ref.version > 0 ? ref.version : 0
  const latest = typeof latestVersion === 'number' && Number.isFinite(latestVersion) ? Math.floor(latestVersion) : 0
  return latest > 0 ? latest : 0
}

/**
 * 封面的缓存键：**必须**用 effective version（见 resolvedArtifactVersion）。
 *
 * 用原始 ref.version 拼 `id@0` 会让所有跟随最新的节点共用一个"v0 封面"槽位：先是
 * 永远取不到图，之后若有人把某张图写进这个键，所有产物都会显示同一张封面。
 * effective 为 0（latest 未知）时返回空串 = 不缓存/不请求。
 */
export function coverKeyFor(artifactId: string, effectiveVersion: number): string {
  const id = (artifactId ?? '').trim()
  if (!id || !(effectiveVersion > 0)) return ''
  return `${id}@${effectiveVersion}`
}

/**
 * 从产物列表（`artifacts.items`）里取某产物的 latest；查不到/列表还没拉 → 0。
 *
 * 列表只带 latest（`ArtifactListItem.latest`），所以这是"不花 IPC 就能知道最新版本"的
 * 唯一来源。0 是"不知道"而不是"没有版本"：产物至少有一版才会出现在列表里。
 */
export function latestVersionOf(
  items: readonly { id: string; latest?: number }[] | undefined,
  artifactId: string,
): number {
  const hit = items?.find((it) => it.id === artifactId)
  const latest = hit?.latest
  return typeof latest === 'number' && Number.isFinite(latest) && latest > 0 ? Math.floor(latest) : 0
}

// —— 节点生命周期健康（P1-6）——
//
// 为什么健康状态要**落在 store 里**、而不是渲染时现算：
//  1. 判「版本已回收 / 入口已失效」需要 bridge 的版本清单与 manifest 键（IPC）。渲染时算
//     等于每次重渲染发一次请求 —— 拖动一帧一次，把主进程打满；
//  2. 用户看到的是"这块板现在的样子"，它不该随一次偶然的重渲染抖动（同一节点两次渲染
//     得出两种结论，比没有结论更糟）；
//  3. 三个维度要能各自独立地"不知道"：查不到 ≠ 坏了。unknown 是本模块的一等状态，
//     UI 对 unknown **不显示任何告警** —— 把"还没查到"渲染成"版本已回收"是在撒谎。
//
// 纯函数的好处是能脱离浏览器验证（scripts/test-board.mjs）：判定表、优先级、
// "unknown 不误报"这些最容易写错的地方都在这里，store 只负责喂数据。

/** 版本健康：ok = 引用的版本还在版本库里；pruned = 被保留策略回收/从未存在。 */
export type NodeVersionHealth = 'ok' | 'pruned' | 'unknown'

/** 入口健康：ok = 节点引用的 entry 在这一版 manifest 里；missing = 那块板/文件没了。 */
export type NodeEntryHealth = 'ok' | 'missing' | 'unknown'

/** 封面健康：fresh = 当前有效版本有图；stale = 只有更旧版本的图（板子上留着旧画面）。 */
export type NodeCoverHealth = 'fresh' | 'stale' | 'unknown'

/**
 * 一个 ArtifactNode 的生命周期健康快照。
 *
 * `checkedAt` 是"什么时候判定的"（0 = 从未检查过）。它存在的理由：unknown 有两种，
 * 一种是"还没查"，一种是"查了但失败"。前者不该让任何按钮亮起来，后者值得重试一次 ——
 * 用时间戳区分，比再加一个字段/枚举诚实。
 */
export interface ArtifactNodeHealth {
  version: NodeVersionHealth
  entry: NodeEntryHealth
  cover: NodeCoverHealth
  checkedAt: number
}

/** 从未检查过：所有维度都是 unknown（UI 据此不显示角标、也不显示刷新按钮）。 */
export const UNKNOWN_NODE_HEALTH: ArtifactNodeHealth = {
  version: 'unknown',
  entry: 'unknown',
  cover: 'unknown',
  checkedAt: 0,
}

/**
 * 健康检查顺手带回来的"修复线索"：恢复动作要用，但不参与角标判定。
 *
 * 为什么与 health 分开：health 是**结论**（三态，UI 只读它出角标），meta 是**证据**
 * （默认入口、画板清单、latest）。混成一个对象会让"结论没变"的刷新也触发重渲染，
 * 也会让测试很难断言"这一项为什么是 ok"。
 */
export interface ArtifactNodeMeta {
  /** bridge 报的 latest（产物列表还没拉时的兜底：节点仍能按它取封面/切版本）。 */
  latest: number
  /** 那一版 manifest 声明的入口（「打开默认入口」用它，而不是 Latest 的入口）。 */
  defaultEntry: string
  /** 那一版的画板清单（「选择画板」用它；非 design 为空）。 */
  boards: { id: string; entry: string; title?: string }[]
}

/**
 * 入口路径规范化（只做**比较**用的归一，不改写文档）。
 *
 * manifest 键是工作区相对的 posix 路径（`artifacts/land/a.html`），而 Board 文档里的
 * entry 可能带 `./` 前缀或反斜杠（手写/Windows 上编辑过）。不做归一的话，同一个入口
 * 会因为一个 `./` 被判成"入口已失效" —— 这是最典型的误报来源。
 */
export function normEntryPath(entry: string | null | undefined): string {
  let p = String(entry ?? '').trim().replace(/\\/g, '/')
  while (p.startsWith('./')) p = p.slice(2)
  p = p.replace(/\/{2,}/g, '/')
  if (p.length > 1 && p.endsWith('/')) p = p.slice(0, -1)
  return p
}

/**
 * 版本健康判定。
 *
 * - follow latest（version=0）：只要解析出了 latest 就是 ok —— 没有"被回收的 pin"这回事；
 *   latest 未知（列表没拉/产物已删）就是 unknown，**不能**判成 pruned。
 * - pin：`versions` 是**权威清单**（bridge 的 artifact_cmd_get 回的是活着的版本）。
 *   不在清单里 = pruned；清单本身没有（undefined = 没查到/查失败）= unknown。
 *
 * 传空数组和传 undefined 是**两件事**：空数组是"这一版都没有"（产物已删/从未发布），
 * undefined 是"我不知道"。把两者混成一个真值判断，失败就会变成"版本已回收"。
 */
export function versionHealthOf(
  ref: Pick<BoardArtifactRef, 'version'> | null | undefined,
  versions: readonly { version: number }[] | undefined,
  latestVersion: number | null | undefined,
): NodeVersionHealth {
  if (!ref || !Number.isFinite(ref.version) || ref.version < 0) return 'unknown'
  if (isFollowLatest(ref)) {
    const latest = typeof latestVersion === 'number' && Number.isFinite(latestVersion) ? Math.floor(latestVersion) : 0
    return latest > 0 ? 'ok' : 'unknown'
  }
  if (!versions) return 'unknown'
  return versions.some((v) => Math.floor(Number(v?.version)) === ref.version) ? 'ok' : 'pruned'
}

/**
 * 入口健康判定：entry 必须在**这一版**的 manifest 键里。
 *
 * `entries` 缺省（老 bridge / 没查到）→ unknown，绝不按"清单为空"处理：那会把整块板上
 * 所有节点同时标成「入口已失效」。
 */
export function entryHealthOf(
  entry: string | null | undefined,
  entries: readonly string[] | undefined,
): NodeEntryHealth {
  const want = normEntryPath(entry)
  if (!want || !entries) return 'unknown'
  const set = new Set(entries.map((e) => normEntryPath(e)))
  return set.has(want) ? 'ok' : 'missing'
}

/**
 * 封面健康判定：**按产物 + 有效版本**看板子上缓存了哪一版的图。
 *
 * - 当前有效版本有图 → fresh；
 * - 当前版本没图、但同一产物**别的版本**有图 → stale（板子上留着一张旧画面，
 *   用户看到的不是这个节点指向的那一版）；
 * - 一张都没有 → unknown（"还没取到"不是"过期"，标成过期会让首次打开满屏告警）。
 */
export function coverHealthOf(
  artifactId: string,
  effectiveVersion: number,
  covers: Record<string, string> | null | undefined,
): NodeCoverHealth {
  const key = coverKeyFor(artifactId, effectiveVersion)
  if (!key) return 'unknown'
  const map = covers ?? {}
  if (map[key]) return 'fresh'
  const prefix = `${String(artifactId ?? '').trim()}@`
  for (const k of Object.keys(map)) {
    if (k.startsWith(prefix) && map[k]) return 'stale'
  }
  return 'unknown'
}

/** 节点画面上的一张整页快照（store 缓存；也用于健康判定）。 */
export interface BoardSnapshot {
  /** snapshotKeyFor 的键（缓存/去重/失败都用它）。 */
  key: string
  /** 可直接给 <img src> 的 data URL（主进程给 dataUrl，或 fsReadImage 把落盘图读回来）。 */
  dataUrl: string
  /** 落盘路径（有的话；调试与将来走 hai-media:// 用）。 */
  path?: string
  /** 输出像素宽/高（= 视口宽 × scale / 整页高 × scale）。 */
  width: number
  height: number
  /** 整页的 CSS 高度：首帧宽高比用 `viewport.w : documentHeight`。 */
  documentHeight: number
  dpr: number
  /** true = 被等比缩过（长页/超字节），**不是**裁切。 */
  scaled: boolean
  /** 主进程缓存命中。 */
  cached: boolean
  scheme: 'light' | 'dark'
  at: number
}

/**
 * 快照健康：与封面健康同构（fresh / stale / unknown），按 artifactId + effective version。
 *
 * 为什么快照也参与：P0 起卡片显示的是整页快照而不是封面，如果健康表只认 covers，
 * 正常节点会永远停在 "unknown"，而"发布后旧图"这种真问题反而没人报。fresh 优先。
 */
export function snapshotHealthOf(
  artifactId: string,
  effectiveVersion: number,
  snapshots: Record<string, BoardSnapshot> | null | undefined,
): NodeCoverHealth {
  const id = String(artifactId ?? '').trim()
  if (!id || !(effectiveVersion > 0)) return 'unknown'
  const map = snapshots ?? {}
  const exact = `${id}|${Math.floor(effectiveVersion)}|`
  const prefix = `${id}|`
  let any = false
  for (const [k, v] of Object.entries(map)) {
    if (!v?.dataUrl || !k.startsWith(prefix)) continue
    if (k.startsWith(exact)) return 'fresh'
    any = true
  }
  return any ? 'stale' : 'unknown'
}

/** 两个来源（封面 / 快照）合成一条结论：fresh > stale > unknown。 */
export function mergeCoverHealth(a: NodeCoverHealth, b: NodeCoverHealth): NodeCoverHealth {
  if (a === 'fresh' || b === 'fresh') return 'fresh'
  if (a === 'stale' || b === 'stale') return 'stale'
  return 'unknown'
}

/** 需要用户处理的健康问题（角标的判据；顺序就是角标顺序，版本 > 入口 > 封面）。 */
export type NodeHealthIssue = 'pruned' | 'entry' | 'stale'

/**
 * 这个节点要显示哪些角标。
 *
 * 只认"确定的坏"，unknown 一律不出角标：健康检查本身会失败（IPC 断、bridge 旧），
 * 那种时候用户需要的是"再试一次"，不是一条假的"版本已回收"。
 */
export function nodeHealthIssues(h: ArtifactNodeHealth | null | undefined): NodeHealthIssue[] {
  if (!h) return []
  const out: NodeHealthIssue[] = []
  if (h.version === 'pruned') out.push('pruned')
  if (h.entry === 'missing') out.push('entry')
  if (h.cover === 'stale') out.push('stale')
  return out
}

/** 这个节点算不算"过期/异常"（顶部「刷新全部过期」的计数与单节点刷新按钮的判据）。 */
export function nodeHealthNeedsRefresh(h: ArtifactNodeHealth | null | undefined): boolean {
  return nodeHealthIssues(h).length > 0
}

/**
 * 整块板上有多少个节点需要关注。
 *
 * 只数**当前板上的**节点：健康表是按 nodeId 存的，换板后旧条目还会留一会儿
 * （见 store 的清理），拿表长直接当计数会把上一块板的节点算进来。
 */
export function countNodesNeedingRefresh(
  nodes: readonly BoardNode[] | null | undefined,
  health: Record<string, ArtifactNodeHealth> | null | undefined,
): number {
  if (!nodes || !health) return 0
  let n = 0
  for (const node of nodes) {
    if (!isArtifactNode(node)) continue
    if (nodeHealthNeedsRefresh(health[node.id])) n++
  }
  return n
}

/**
 * 节点当前应该按哪一版取封面/判版本。
 *
 * 单独一个入口（而不是各处自己 `ref.version || latest`）：健康判定、封面缓存键、
 * 刷新动作三处必须用**同一个** effective，否则刷完还是"过期"。
 * latest 优先取产物列表（不花 IPC），拿不到再退回 bridge 回包里的 latest。
 */
export function effectiveVersionFor(
  ref: Pick<BoardArtifactRef, 'version'> | null | undefined,
  items: readonly { id: string; latest?: number }[] | undefined,
  artifactId: string,
  bridgeLatest?: number,
): number {
  const latest = latestVersionOf(items, artifactId) || (Number(bridgeLatest) > 0 ? Math.floor(Number(bridgeLatest)) : 0)
  return resolvedArtifactVersion(ref, latest)
}
