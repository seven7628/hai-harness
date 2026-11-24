// live-layer.ts — 画布内嵌真实 Artifact 的**唯一**原生视图层（P1-A）
//
// 一句话：整个应用只有一个 `WebContentsView`，它负责「把某一个预览页面放到窗口里的某一个
// 矩形上」，**不**决定「该不该放」（那是渲染层 RenderCoordinator 的事）。
//
// 为什么必须有这个文件（计划 docs/CANVAS_LIVE_ARTIFACTS_PLAN_2026-11-23.md §4.1 / §4.3.1）：
//   · 现有 `embed.ts` 是**单活动视图池**（C3：`activeId` 一个、`applyViewBounds` 一次设置
//     全部视图、池上限 12 与浏览器标签共用）——画布节点不能靠改它拿到「每个节点自己的矩形」，
//     也不该把用户的浏览器标签挤掉（C4）；
//   · 原生视图合成在窗口 DOM **之上**（C1），不受 CSS `z-index`/`overflow`/`transform`/
//     `border-radius` 影响 ⇒ 圆角/阴影/裁切一律做不到，任何浮层都必须躲开它（I8）；
//   · 视图的**排版视口**不随 bounds 走（C2），所以「缩放但不重排」是另一个原语（§4.4 的
//     spike S1），本层只负责几何与生命周期，不假装自己会缩放。
//
// 五条硬约束（每条都有对应测试，见 live-layer.test.ts）：
//   ① **只有一个视图**（I1 的主进程侧）：`open` 换了目标但没带 `replace` 时回 `LIVE_BUSY`，
//      而不是悄悄开第二个。切换 = 同一个 WebContentsView 换 URL（§4.3.2「复用比重建快 3–5 倍」）。
//   ② **矩形必须整数 DIP 且夹到窗口内容区**：`setBounds` 越界会把视图画到别的窗口/桌面上，
//      而交集为空时唯一正确的动作是**隐藏**（§4.5.1）。
//   ③ **页面不可信**（I9）：`sandbox:true`、`contextIsolation:true`、`nodeIntegration:false`、
//      不挂任何 preload、`window.open` 一律 deny、导航只允许预览宿主同源。
//   ④ **URL 只认可信来源**：形状必须是我们自己的预览宿主（`http://127.0.0.1:<port>/ws_…/art_…/v/…`），
//      而且必须由**本进程**的 `artifact:preview` 签发过（`PreviewUrlRegistry`）。渲染层递一条
//      随手编的 URL 进来只会拿到 `URL_NOT_ISSUED`。
//   ⑤ **状态只有出口没有暗门**：`mounting / live / hidden / closed / crashed` 五态 + reason，
//      每次变化都发事件（I11：不允许停在「看起来在加载」）。
//
// 生命周期时序（§4.3.3）与 epoch/seq：
//   · `open` 先回 `{ok:true, state:'mounting'}`，随后 `DOC_COMMITTED` → `live`；
//   · 每次 open / close 让**层级** epoch +1；异步回包（did-finish-load / did-fail-load /
//     8s 超时）只对「自己那次会话」生效 —— 用户飞快 A→B 时，A 的迟到回包既不能把状态写成
//     live，也不能抢焦点（focus 只给当前会话的 committed 文档）；
//   · `render:rect` 自带单调 `seq`，比当前小的直接丢弃（乱序 IPC 不会把视图弹回旧位置）。
//
// 不做什么（P1-A 明确范围）：
//   · 不做 metrics 覆盖 / 缩放原语（那是 S1）；只把 `viewportMatch` 如实报给渲染层，
//     让 `s ∉ [0.85,1.15]` 的降级决定留在渲染层（§3.1.4 / I7）。
//   · 不做 renderSession / 热切换 UI / 快照服务 / schema 变更。
//   · 不接 debugger（§4.8 的 CDP 白名单只有 3 条命令，等有 metrics 需求再加）。
//   · P1-D1 只加了一条**求值**出口（`evaluateDesign` → `webContents.executeJavaScript`），
//     给画布 Design Mode 复用现有 inspector；它不是 debugger 通道，也没有扩大 §4.8 的白名单。
//
// 运行：本文件**不**在顶层 import electron（只用 `import type`，编译后被擦掉），
// 所以 `live-layer.test.ts` 能在纯 Node 里跑几何/状态机；Electron 只出现在
// `createElectronLiveViewFactory` 里，而它由 main.ts 在窗口创建时调用。

import type * as Electron from 'electron'

/** 视图 id：P1 只有一个，恒定值。写进事件里是为了将来多视图时不用改协议形状。 */
export const LIVE_VIEW_ID = 'lv1'

/** 挂载超时（§4.6.6：8s 到 DOC_COMMITTED）。超时 = crashed + MOUNT_TIMEOUT，不静默停留。 */
export const LIVE_MOUNT_TIMEOUT_MS = 8_000

/** 预览 URL 的登记有效期：比 bridge 的签名 TTL（10 分钟）长一点，避免「刚好卡在边界」。 */
export const LIVE_URL_TTL_MS = 15 * 60_000

/** 登记表上限。超出丢最旧的：它只是一道「这条 URL 是本进程签发的」的凭据，不是缓存。 */
export const LIVE_URL_REGISTRY_MAX = 64

/** 设计视口范围 —— 与 artifact-snapshot 的 `SNAPSHOT_VIEWPORT_*` 同一份合同（§2.2）。 */
export const LIVE_VIEWPORT_MIN_W = 160
export const LIVE_VIEWPORT_MAX_W = 4096
export const LIVE_VIEWPORT_MIN_H = 120
export const LIVE_VIEWPORT_MAX_H = 8192

/**
 * 画布内 Design Mode 的**设计源键**（P1-D1）。
 *
 * 形状 `board:<boardId>:<nodeId>` 与渲染层 `src/lib/designSource.ts` 是**同一份合同**
 * 的两半（那边生成/解析、这边只做白名单与路由）。为什么要一把合成键：`artifact:evaluate`
 * 原来只认视图池里的 `artifact:<id>@vN`，而画布 hot live 是**另一块**视图 —— 复用同一个
 * srcPath 会让求值落到右栏的 FocusView 上，设计模式就会改错页面。
 *
 * 为什么主进程要自己再拼一遍而不是信渲染层递来的任意字符串：这条通道等于"对一块视图
 * 执行任意 JS"。绑死 `(session.boardId, session.nodeId)` 之后，只有当前 live 会话的
 * 那个节点能求值，别的键（哪怕形状对）一律 SESSION_MISMATCH。
 */
export const LIVE_DESIGN_SRC_PREFIX = 'board:'

/** 会话 → 设计源键（id 含冒号/为空时返回空串：拆不开的键不许生成）。 */
export function liveDesignSrcPath(boardId: string, nodeId: string): string {
  const b = String(boardId ?? '').trim()
  const n = String(nodeId ?? '').trim()
  if (!b || !n || b.includes(':') || n.includes(':')) return ''
  return `${LIVE_DESIGN_SRC_PREFIX}${b}:${n}`
}

/** 形状闸：只认 `board:<a>:<b>`（两段 id，都不为空）。 */
export function isLiveDesignSrcPath(srcPath: string): boolean {
  const s = String(srcPath ?? '')
  if (!s.startsWith(LIVE_DESIGN_SRC_PREFIX)) return false
  const parts = s.slice(LIVE_DESIGN_SRC_PREFIX.length).split(':')
  return parts.length === 2 && !!parts[0] && !!parts[1]
}

/** 产物 id 形状（与 Go 的 ArtifactID 前缀一致）。 */
const ARTIFACT_ID_RE = /^art_[A-Za-z0-9]{1,64}$/
/** 预览宿主的 workspace slug：`ws_` + sha256 前 12 hex（preview_host.go previewWSKeySlug）。 */
const WS_SLUG_RE = /^ws_[0-9a-f]{12}$/
/** 路径签名：base64url 前 22 字符（preview_host.go previewSigLen）。 */
const PREVIEW_SIG_RE = /^[A-Za-z0-9_-]{22}$/
/** 版本段：正整数（`0` 在 bridge 侧表示 latest，URL 里绝不会出现，出现就是伪造）。 */
const VERSION_SEG_RE = /^[1-9][0-9]{0,6}$/

// ————————————————————————————— 几何 —————————————————————————————

/** 渲染层给的矩形：视口内 **CSS px**（`getBoundingClientRect` 的坐标系）。 */
export interface RectCss {
  x: number
  y: number
  width: number
  height: number
}

/** 原生视图用的矩形：**整数 DIP**，相对窗口内容区左上角。 */
export interface RectDip {
  x: number
  y: number
  width: number
  height: number
}

/** 窗口内容区尺寸（DIP）。原点恒为 (0,0) —— 视图坐标就是内容区坐标。 */
export interface WindowContent {
  width: number
  height: number
}

export interface BoundsResult {
  /** 可见时的整数 DIP 矩形；隐藏时 null（隐藏不是「放到 0×0」，是不画）。 */
  bounds: RectDip | null
  visible: boolean
  /** 是否被窗口内容区裁过（clipped=true 说明请求的矩形有一部分在窗口外）。 */
  clipped: boolean
  /** 'ok' | 'invalid-rect' | 'empty-rect' | 'no-content' | 'outside-window' */
  reason: BoundsReason
  /** 换算后、**未**裁的整数矩形（诊断用：它和 bounds 的差就是被裁掉的部分）。 */
  requested: RectDip | null
}

export type BoundsReason = 'ok' | 'invalid-rect' | 'empty-rect' | 'no-content' | 'outside-window'

/**
 * CSS px → 整数 DIP。
 *
 * 为什么必须乘窗口缩放（`webContents.getZoomFactor()`）：外观设置里的「字体大小」走的是
 * 原生 zoom，此时 1 CSS px = z DIP。不乘的话视图会比容器小一圈（放大）或溢出压住主界面
 * （缩小）——与 `embed.ts:697` 的 `toDip` 同一口径，不新造换算。
 */
export function toDip(rect: RectCss | null | undefined, zoom: number): RectDip | null {
  if (!rect) return null
  const z = Number.isFinite(zoom) && zoom > 0 ? zoom : 1
  const nums = [rect.x, rect.y, rect.width, rect.height]
  if (!nums.every((v) => typeof v === 'number' && Number.isFinite(v))) return null
  return {
    x: Math.round(rect.x * z),
    y: Math.round(rect.y * z),
    width: Math.round(rect.width * z),
    height: Math.round(rect.height * z),
  }
}

/**
 * 把换算后的矩形夹进窗口内容区。**交集为空 ⇒ 不可见**（不是缩小、不是挪到 0,0）。
 *
 * 为什么这一条是硬约束：`view.setBounds` 对越界不打任何招呼 —— 超出窗口的部分会被合成到
 * 窗口之外（全屏/多显示器时肉眼可见），而「视觉上藏起来」不是我们能控制的。所以唯一安全
 * 的做法是只画交集，交集为空就 `setVisible(false)`。
 *
 * 取整一律 `Math.round`（§4.5.1）：非整数 bounds 在高 DPI 上会 1px 抖动。
 */
export function computeBounds(rectCss: RectCss | null | undefined, zoom: number, content: WindowContent | null | undefined): BoundsResult {
  const requested = toDip(rectCss, zoom)
  if (!requested) return { bounds: null, visible: false, clipped: false, reason: 'invalid-rect', requested: null }
  if (requested.width <= 0 || requested.height <= 0) {
    return { bounds: null, visible: false, clipped: false, reason: 'empty-rect', requested }
  }
  const cw = content && Number.isFinite(content.width) ? Math.round(content.width) : 0
  const ch = content && Number.isFinite(content.height) ? Math.round(content.height) : 0
  if (cw <= 0 || ch <= 0) return { bounds: null, visible: false, clipped: false, reason: 'no-content', requested }

  const x0 = Math.max(0, requested.x)
  const y0 = Math.max(0, requested.y)
  const x1 = Math.min(cw, requested.x + requested.width)
  const y1 = Math.min(ch, requested.y + requested.height)
  const width = x1 - x0
  const height = y1 - y0
  if (width < 1 || height < 1) {
    // 完全在窗口外（或只剩亚像素）：交集为空，必须隐藏。
    return { bounds: null, visible: false, clipped: true, reason: 'outside-window', requested }
  }
  const clipped = x0 !== requested.x || y0 !== requested.y || width !== requested.width || height !== requested.height
  return { bounds: { x: x0, y: y0, width, height }, visible: true, clipped, reason: 'ok', requested }
}

/**
 * 排版视口与 bounds 是否一致（I7 的判据，只报不判）。
 *
 * 原生视图不能「缩放但不重排」（C2）：bounds 变了页面就重排。所以「这个节点此刻该不该
 * 是 live」的答案里有一条是 `bounds ≡ viewport`，而决定权在渲染层的 s 档位
 * （§3.1.4：s ∈ [0.85,1.15] 才 live）。本层把事实算出来放进事件/回执，不替渲染层拍板。
 */
export function matchesViewport(bounds: RectDip | null, viewport: ViewportSpec | null): boolean {
  if (!bounds || !viewport) return false
  if (!Number.isFinite(viewport.w) || !Number.isFinite(viewport.h)) return false
  return bounds.width === Math.round(viewport.w) && bounds.height === Math.round(viewport.h)
}

/** 显示比例（DIP 宽 / 设计视口宽）。渲染层用它判 s 档位，主进程不据此做任何决定。 */
export function displayScale(bounds: RectDip | null, viewport: ViewportSpec | null): number | null {
  if (!bounds || !viewport || !Number.isFinite(viewport.w) || viewport.w <= 0) return null
  return bounds.width / viewport.w
}

// ——————————————————————— URL 白名单（第一道闸） ———————————————————————

export interface PreviewUrlInfo {
  /** 归一化后的 href（`new URL().href`）。登记表比对用的就是它。 */
  href: string
  /** `http://127.0.0.1:<port>` —— 同源导航白名单的唯一依据。 */
  origin: string
  slug: string
  artifactId: string
  version: number
  /** 路径签名到期时刻（ms）。 */
  expiresAt: number
  /** 入口目录相对的相对路径（'' = 入口页）。只用于诊断，不参与鉴权。 */
  rel: string
}

export type PreviewUrlErrorCode = 'URL_NOT_ALLOWED' | 'URL_MALFORMED' | 'URL_EXPIRED'

export type PreviewUrlCheck =
  | ({ ok: true } & PreviewUrlInfo)
  | { ok: false; code: PreviewUrlErrorCode; message: string }

/**
 * 预览 URL 的**形状**白名单（第二道闸是登记表，见 PreviewUrlRegistry）。
 *
 * 只认我们自己预览宿主签发的那一种地址：
 *   `http://127.0.0.1:<port>/<ws_slug>/<artifact_id>/<version>/<sig>[/<rel>][?e=<unix>]`
 * 其它一律拒绝 —— `file://`（读本机任意文件）、`https://`（外网）、`data:`/`javascript:`、
 * 带 userinfo 的地址、以及形状不对的「本地 http」（那是任意本地服务，不是预览宿主）。
 *
 * 为什么连形状都要卡：登记表只能证明「这条 URL 曾经由 artifact:preview 返回」，
 * 而形状卡的是「即使 bridge 将来返回了别的东西，我们也只吃自己认得的那一种」。
 * 两道闸相互独立，任一失效另一道仍在。
 */
export function parsePreviewUrl(raw: unknown, now = Date.now()): PreviewUrlCheck {
  if (typeof raw !== 'string' || raw.length === 0 || raw.length > 8192) {
    return { ok: false, code: 'URL_MALFORMED', message: '预览地址为空或过长' }
  }
  let url: URL
  try {
    url = new URL(raw)
  } catch {
    return { ok: false, code: 'URL_MALFORMED', message: '预览地址不是合法 URL' }
  }
  // 只允许明文 http + 回环地址：预览宿主是 127.0.0.1 上的本地服务，没有 TLS 也没有域名。
  if (url.protocol !== 'http:') return { ok: false, code: 'URL_NOT_ALLOWED', message: `不允许的协议：${url.protocol}` }
  const host = url.hostname.replace(/^\[(.*)\]$/, '$1')
  if (host !== '127.0.0.1' && host !== 'localhost' && host !== '::1') {
    return { ok: false, code: 'URL_NOT_ALLOWED', message: `不允许的主机：${url.hostname}` }
  }
  if (!url.port || !/^[0-9]{1,5}$/.test(url.port)) {
    return { ok: false, code: 'URL_NOT_ALLOWED', message: '预览地址必须带显式端口' }
  }
  // userinfo 在 http URL 里是钓鱼/绕过的经典载体，预览宿主从不用它。
  if (url.username || url.password) return { ok: false, code: 'URL_NOT_ALLOWED', message: '预览地址不允许携带用户信息' }

  const segs = url.pathname.split('/').filter((s, i) => !(i === 0 && s === ''))
  if (segs.length < 4) return { ok: false, code: 'URL_NOT_ALLOWED', message: '预览路径形状不对' }
  const [slug, idSeg, vSeg, sig, ...rest] = segs
  if (!WS_SLUG_RE.test(slug)) return { ok: false, code: 'URL_NOT_ALLOWED', message: '预览路径的工作区段不是本宿主的 slug' }
  if (!ARTIFACT_ID_RE.test(idSeg)) return { ok: false, code: 'URL_NOT_ALLOWED', message: '预览路径的产物 id 不合法' }
  if (!VERSION_SEG_RE.test(vSeg)) return { ok: false, code: 'URL_NOT_ALLOWED', message: '预览路径的版本段不合法' }
  if (!PREVIEW_SIG_RE.test(sig)) return { ok: false, code: 'URL_NOT_ALLOWED', message: '预览路径缺少有效签名' }

  const expRaw = url.searchParams.get('e') ?? ''
  if (!/^[0-9]{1,12}$/.test(expRaw)) return { ok: false, code: 'URL_NOT_ALLOWED', message: '预览地址缺少有效期（e）' }
  const expiresAt = Number(expRaw) * 1000
  if (!Number.isFinite(expiresAt) || expiresAt <= 0) {
    return { ok: false, code: 'URL_NOT_ALLOWED', message: '预览地址的有效期不合法' }
  }
  // 过期不是「安全」问题是「体验」问题：现在放进去，页面会拿到 410，用户看到白板。
  // 早一点拒绝，渲染层还能重新 artifact:preview 一次。
  if (expiresAt <= now) return { ok: false, code: 'URL_EXPIRED', message: '预览地址已过期，请重新获取' }

  return {
    ok: true,
    href: url.href,
    origin: url.origin,
    slug,
    artifactId: idSeg,
    version: Number(vSeg),
    expiresAt,
    rel: rest.join('/'),
  }
}

/**
 * 两条预览地址是否指向**同一个产物的同一版**（忽略 rel 与 hash）。
 *
 * 用途：判断一条迟到的 `did-finish-load` / `did-fail-load` 是不是当前会话的。切换目标时
 * 视图是同一个 webContents，A 的文档可能在 B 的加载开始后**才**提交；只按「事件来了」就
 * 推进状态，会把 A 的提交写进 B 的会话（用户看到「点了 B 却显示 A」的老问题）。
 *
 * 为什么只比前 4 段（slug/id/version/sig）而不比整条路径：同一个产物内部点进 `about.html`
 * 是合法导航（`will-navigate` 只卡同源），整条路径一比就会把这种提交判成别人的。
 */
export function samePreviewTarget(a: string, b: string): boolean {
  let ua: URL
  let ub: URL
  try {
    ua = new URL(a)
    ub = new URL(b)
  } catch {
    return false
  }
  if (ua.origin !== ub.origin) return false
  const sa = ua.pathname.split('/').filter(Boolean)
  const sb = ub.pathname.split('/').filter(Boolean)
  if (sa.length < 4 || sb.length < 4) return false
  return sa.slice(0, 4).every((v, i) => v === sb[i])
}

// ————————————————————— 已签发预览 URL 的登记表（第二道闸） —————————————————————

export interface IssuedPreviewUrl {
  workspace: string
  artifactId: string
  version: number
  /** 登记时刻（ms）。 */
  at: number
}

export interface PreviewUrlRegistry {
  /** 记一条「本进程刚签发过这条 URL」。非 http/坏 URL 静默丢弃（不该发生）。 */
  remember(raw: string, meta: { workspace: string; artifactId: string; version: number }): void
  /** 查一条 URL 的签发信息；未登记 / 过期 → null。 */
  lookup(raw: string): IssuedPreviewUrl | null
  /** 当前条数（测试与诊断）。 */
  size(): number
  clear(): void
}

/**
 * 为什么需要这张表（而不是只靠 URL 形状）：
 * 形状白名单证明的是「这条地址长得像预览宿主」，**不**证明「这条地址是给这个产物、这一版、
 * 这个工作区签发的」。没有登记表，渲染层可以把别的产物/别的版本的 URL 塞进来（同源、形状
 * 合法、签名有效），于是画布上出现「节点写着 A、内容却是 B」—— 而主进程无从分辨。
 * 表里记的是 artifact:preview 的返回值，比对的是「签发时的身份」。
 */
export function createPreviewUrlRegistry(opts: { ttlMs?: number; max?: number; now?: () => number } = {}): PreviewUrlRegistry {
  const ttl = opts.ttlMs && opts.ttlMs > 0 ? opts.ttlMs : LIVE_URL_TTL_MS
  const max = opts.max && opts.max > 0 ? opts.max : LIVE_URL_REGISTRY_MAX
  const now = opts.now ?? (() => Date.now())
  // Map 保序：超过上限就从最早的开始删（插入顺序 = 签发顺序）。
  const map = new Map<string, IssuedPreviewUrl>()

  const keyOf = (raw: string): string | null => {
    if (typeof raw !== 'string' || !raw) return null
    try {
      return new URL(raw).href
    } catch {
      return null
    }
  }
  const prune = (): void => {
    const t = now()
    for (const [k, v] of map) {
      if (t - v.at > ttl) map.delete(k)
    }
    while (map.size > max) {
      const first = map.keys().next()
      if (first.done) break
      map.delete(first.value)
    }
  }

  return {
    remember(raw, meta) {
      const key = keyOf(raw)
      if (!key) return
      if (!meta || typeof meta.workspace !== 'string' || !meta.workspace) return
      if (!ARTIFACT_ID_RE.test(String(meta.artifactId))) return
      if (!Number.isInteger(meta.version) || meta.version <= 0) return
      // 重新签发（同一 URL 再来一次）时刷新登记时刻：它是「最近一次确认」，不新增条目。
      map.delete(key)
      map.set(key, { workspace: meta.workspace, artifactId: String(meta.artifactId), version: meta.version, at: now() })
      prune()
    },
    lookup(raw) {
      const key = keyOf(raw)
      if (!key) return null
      const hit = map.get(key)
      if (!hit) return null
      if (now() - hit.at > ttl) {
        map.delete(key)
        return null
      }
      return hit
    },
    size() {
      prune()
      return map.size
    },
    clear() {
      map.clear()
    },
  }
}

// ————————————————————————— 协议类型 —————————————————————————

export type LiveState = 'mounting' | 'live' | 'hidden' | 'closed' | 'crashed'

export interface ViewportSpec {
  w: number
  h: number
}

export interface RenderStateEvent {
  type: 'render:state'
  sessionId: string
  viewId: string
  state: LiveState
  /**
   * 这次状态变化的原因（**永远有值**，I11）。
   * open / document-committed / rect / caller / occluded / window-blur / window-minimize /
   * renderer-reload / outside-window / no-rect / load-failed / mount-timeout /
   * render-gone / replaced / closed / disposed
   */
  reason: string
  epoch: number
  bounds: RectDip | null
  viewport: ViewportSpec | null
  /** bounds.width / viewport.w（渲染层判 s 档位的输入）。 */
  scale: number | null
  /** bounds 是否等于设计视口（I7 的事实，只报不判）。 */
  viewportMatch: boolean
  at: number
}

export interface RenderOpenRequest {
  /** 归属（可空：协议里现在只用于事件/日志与切换判定）。 */
  boardId?: string
  nodeId?: string
  /** 工作区绝对路径（与 artifact:preview 的同名参数一致）。 */
  workspace: string
  artifactId: string
  /** 解析后的真实版本，必须 > 0（0 = follow latest 是**渲染层**解析完再传）。 */
  version: number
  /** 工作区相对的入口路径。 */
  entry: string
  /** 标签身份 `artifact:<id>[@vN]`（与 Design Mode 的 srcPath 同一口径）。 */
  srcPath?: string
  /** 预览 URL：必须是本进程 artifact:preview 刚签发的那一条。 */
  url: string
  /** 设计视口（= 页面排版宽度/高度；live 的门槛是 bounds ≡ viewport）。 */
  viewport: ViewportSpec
  /** 初始矩形（CSS px，视口内）。缺省 = 先不显示，等 render:rect。 */
  rect?: RectCss
  /** 初始可见性，缺省 true。 */
  visible?: boolean
  /** 已经有别的 live 目标时：true = 就地切换（复用同一个视图），false = LIVE_BUSY。 */
  replace?: boolean
}

export type RenderErrorCode =
  | 'FORBIDDEN'
  | 'BAD_REQUEST'
  | 'URL_MALFORMED'
  | 'URL_NOT_ALLOWED'
  | 'URL_NOT_ISSUED'
  | 'URL_EXPIRED'
  | 'TARGET_MISMATCH'
  | 'LIVE_BUSY'
  | 'VIEW_UNAVAILABLE'
  | 'NO_SESSION'
  | 'SESSION_MISMATCH'
  | 'DISPOSED'

export interface RenderFailure {
  ok: false
  code: RenderErrorCode
  message: string
  /** LIVE_BUSY / SESSION_MISMATCH 时带上当前会话，渲染层据此先 close 再 open。 */
  sessionId?: string
}

export type RenderOpenReply =
  | {
      ok: true
      sessionId: string
      viewId: string
      state: LiveState
      epoch: number
      bounds: RectDip | null
      /** true = 命中了同一个目标（没有重新加载）。 */
      reused: boolean
    }
  | RenderFailure

export type RenderRectReply =
  | { ok: true; visible: boolean; bounds: RectDip | null; clipped: boolean; stale?: true }
  | RenderFailure

export type RenderHideReply = { ok: true; state: LiveState } | RenderFailure

export type RenderCloseReply = { ok: true; closed: boolean } | RenderFailure

/** 在 live 视图里求值的回包（与渲染层 `ArtifactEvalReply` 同形：调用方复用同一条通道）。 */
export type LiveDesignEvalReply =
  | { ok: true; value: unknown }
  | { ok: false; error: string; code?: string }

export interface RenderStatus {
  ok: true
  viewId: string
  viewCreated: boolean
  disposed: boolean
  sessionId: string | null
  state: LiveState | 'idle'
  reason: string | null
  epoch: number
  url: string | null
  origin: string | null
  bounds: RectDip | null
  viewport: ViewportSpec | null
  viewportMatch: boolean
  scale: number | null
  loaded: boolean
  visible: boolean
  webContentsId: number | null
  /** 画布设计源键（当前会话可求值的那个 `board:<boardId>:<nodeId>`；无会话 = null）。 */
  designSrcPath: string | null
}

// ————————————————————————— 视图适配层 —————————————————————————

/**
 * 规范化后的事件（**不是** Electron 事件）。Electron 的 12 种事件签名各不相同，把它们的
 * 语义收敛成这四种，状态机与测试就只依赖这四种。
 */
export type LiveViewEvent =
  | { type: 'document-committed'; url: string }
  | { type: 'load-failed'; code: number; description: string; url: string }
  | { type: 'process-gone'; reason: string }
  | { type: 'destroyed' }

/**
 * 一个原生视图的最小面。真实实现见 createElectronLiveViewFactory；测试里是假的。
 * 刻意**不含**任何「读可见性」的方法：Electron 的 View 只有 setVisible，没有 getVisible，
 * 假装能读会让测试与真实能力脱节（可见性由本层记账）。
 */
export interface LiveViewHandle {
  /** 底层 Electron View（main.ts 用它做 addChildView/removeChildView；测试里是 {}）。 */
  readonly native: unknown
  readonly webContentsId: number
  load(url: string): void
  setBounds(bounds: RectDip): void
  setVisible(visible: boolean): void
  focus(): void
  destroy(): void
  isDestroyed(): boolean
  currentUrl(): string
  onEvent(cb: (ev: LiveViewEvent) => void): () => void
  /**
   * 在页面里求值（画布 Design Mode 用：setDesign / selectionInfo / 乐观预览）。
   *
   * 可选：测试用的假视图不必实现；真实实现是 `webContents.executeJavaScript`。
   * **不**开 debugger/CDP 通道 —— §4.8 的 CDP 白名单仍然只有那 3 条，设计模式复用
   * 的正是现有 focus 预览那条 `artifact:evaluate` 的能力面。
   */
  evaluate?(code: string): Promise<unknown>
}

export type LiveViewFactory = () => LiveViewHandle

export interface LiveHost {
  /** 窗口内容区尺寸（DIP）。 */
  contentBounds(): WindowContent
  /** 窗口 webContents 的缩放（1 CSS px = zoom DIP）。 */
  zoomFactor(): number
  attach(view: LiveViewHandle): void
  detach(view: LiveViewHandle): void
}

export interface LiveLayerOptions {
  host: LiveHost
  factory: LiveViewFactory
  /** 已签发预览 URL 的登记表。**生产必须传**；缺省只靠形状白名单（测试用）。 */
  trustedUrls?: PreviewUrlRegistry | null
  mountTimeoutMs?: number
  now?: () => number
  randomId?: () => string
}

// ————————————————————————— 会话状态机 —————————————————————————

interface Session {
  sessionId: string
  identity: string
  workspace: string
  boardId: string
  nodeId: string
  artifactId: string
  version: number
  entry: string
  srcPath: string
  url: string
  origin: string
  viewport: ViewportSpec
  epoch: number
  /** 文档已提交（did-finish-load）。 */
  loaded: boolean
  /** 加载失败 / 进程消失 / 挂载超时：终态直到重新 open。 */
  crashed: boolean
  error: string | null
  /** 调用方希望它可见（不代表此刻真的可见：还要有合法 bounds）。 */
  wantVisible: boolean
  rectCss: RectCss | null
  bounds: RectDip | null
  clipped: boolean
  /** 最近一次 render:rect 的 seq（丢弃乱序/重放）。 */
  lastSeq: number
  /** 最近一次**已经发出去**的状态与原因（只在状态变化时才发事件）。 */
  state: LiveState | null
  reason: string | null
}

function identityOf(req: RenderOpenRequest): string {
  return [req.boardId ?? '', req.nodeId ?? '', req.srcPath ?? '', req.artifactId, String(req.version), req.url].join('|')
}

/**
 * 五态的推导（唯一口径，任何路径都走它）。
 *
 * `mounting` 的语义是「**还在加载，而且调用方要它出来**」——所以调用方显式隐藏时立刻是
 * `hidden`（哪怕文档还没提交），这样 hide() 永远有 `hidden` 事件可发；而 open 之后
 * （wantVisible 默认 true、可能还没 rect）就是 `mounting`，不会因为「暂时没有矩形」而
 * 假称隐藏。两条都是渲染层要的事实：一条回答「能看了吗」，一条回答「现在该不该画」。
 */
function deriveState(s: Session): LiveState {
  if (s.crashed) return 'crashed'
  if (!s.wantVisible) return 'hidden'
  // 有矩形但算不出可见区域（在窗口外/被裁成 0）⇒ 现在画不出来 = hidden，不是「加载中」。
  // 没有矩形（open 之后还没人量过）才是 mounting：那是「等着被摆上去」，不是「摆不上去」。
  if (s.rectCss && !s.bounds) return 'hidden'
  if (!s.loaded) return 'mounting'
  return s.bounds ? 'live' : 'hidden'
}

function trimSlash(p: string): string {
  return p.replace(/\\/g, '/').replace(/\/+$/, '')
}

function sameWorkspace(a: string, b: string): boolean {
  return trimSlash(String(a ?? '')) === trimSlash(String(b ?? ''))
}

function isPlainObject(v: unknown): v is Record<string, unknown> {
  return !!v && typeof v === 'object' && !Array.isArray(v)
}

function finiteNumber(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v)
}

function positiveInt(v: unknown): v is number {
  return typeof v === 'number' && Number.isInteger(v) && v > 0
}

/** 请求形状校验（纯函数）。返回规范化后的请求或一条 BAD_REQUEST。 */
export function normalizeOpenRequest(raw: unknown): { ok: true; req: RenderOpenRequest } | RenderFailure {
  if (!isPlainObject(raw)) return { ok: false, code: 'BAD_REQUEST', message: 'render:open 请求为空' }
  const workspace = typeof raw.workspace === 'string' ? raw.workspace.trim() : ''
  if (!workspace || workspace.length > 4096) return { ok: false, code: 'BAD_REQUEST', message: 'workspace 不合法' }
  const artifactId = typeof raw.artifactId === 'string' ? raw.artifactId.trim() : ''
  if (!ARTIFACT_ID_RE.test(artifactId)) return { ok: false, code: 'BAD_REQUEST', message: 'artifactId 不合法' }
  if (!positiveInt(raw.version)) return { ok: false, code: 'BAD_REQUEST', message: 'version 必须是 > 0 的整数（0 = follow latest，须先解析）' }
  const entry = typeof raw.entry === 'string' ? raw.entry.trim() : ''
  if (!entry || entry.length > 1024 || entry.startsWith('/') || entry.split('/').some((s) => s === '..' || s === '')) {
    return { ok: false, code: 'BAD_REQUEST', message: 'entry 不合法（必须是工作区相对路径）' }
  }
  if (typeof raw.url !== 'string' || !raw.url) return { ok: false, code: 'BAD_REQUEST', message: 'url 为空' }
  const vp = raw.viewport
  if (!isPlainObject(vp)) return { ok: false, code: 'BAD_REQUEST', message: 'viewport 缺失' }
  const w = Number(vp.w)
  const h = Number(vp.h)
  if (!Number.isInteger(w) || w < LIVE_VIEWPORT_MIN_W || w > LIVE_VIEWPORT_MAX_W) {
    return { ok: false, code: 'BAD_REQUEST', message: `viewport.w 超出范围（${LIVE_VIEWPORT_MIN_W}..${LIVE_VIEWPORT_MAX_W}）` }
  }
  if (!Number.isInteger(h) || h < LIVE_VIEWPORT_MIN_H || h > LIVE_VIEWPORT_MAX_H) {
    return { ok: false, code: 'BAD_REQUEST', message: `viewport.h 超出范围（${LIVE_VIEWPORT_MIN_H}..${LIVE_VIEWPORT_MAX_H}）` }
  }
  let rect: RectCss | undefined
  if (raw.rect !== undefined && raw.rect !== null) {
    const r = raw.rect
    if (!isPlainObject(r) || !finiteNumber(r.x) || !finiteNumber(r.y) || !finiteNumber(r.width) || !finiteNumber(r.height)) {
      return { ok: false, code: 'BAD_REQUEST', message: 'rect 不合法' }
    }
    rect = { x: r.x, y: r.y, width: r.width, height: r.height }
  }
  return {
    ok: true,
    req: {
      workspace,
      artifactId,
      version: raw.version,
      entry,
      url: raw.url,
      viewport: { w, h },
      ...(typeof raw.boardId === 'string' ? { boardId: raw.boardId } : {}),
      ...(typeof raw.nodeId === 'string' ? { nodeId: raw.nodeId } : {}),
      ...(typeof raw.srcPath === 'string' ? { srcPath: raw.srcPath } : {}),
      ...(rect ? { rect } : {}),
      ...(raw.visible === false ? { visible: false } : {}),
      ...(raw.replace === true ? { replace: true } : {}),
    },
  }
}

// ————————————————————————— 层 —————————————————————————

/**
 * 单视图 live 层。**每个主窗口一个实例**（不是每个节点一个）。
 *
 * 线程模型：全部同步。`setBounds`/`setVisible` 本来就在主进程里同步生效，「跟手」取决于
 * IPC 频率（§4.5.4 的节流在渲染层），本层不做队列、不做防抖 —— 多一层只会让「点了没反应」
 * 更难查。
 */
export class LiveLayer {
  private readonly host: LiveHost
  private readonly factory: LiveViewFactory
  private readonly trustedUrls: PreviewUrlRegistry | null
  private readonly mountTimeoutMs: number
  private readonly nowFn: () => number
  private readonly randomId: () => string

  private view: LiveViewHandle | null = null
  private detachViewListener: (() => void) | null = null
  private viewVisible = false
  private session: Session | null = null
  private epoch = 0
  private disposed = false
  private timer: ReturnType<typeof setTimeout> | null = null
  private readonly listeners = new Set<(ev: RenderStateEvent) => void>()

  constructor(opts: LiveLayerOptions) {
    this.host = opts.host
    this.factory = opts.factory
    this.trustedUrls = opts.trustedUrls ?? null
    this.mountTimeoutMs = positiveInt(opts.mountTimeoutMs) ? opts.mountTimeoutMs : LIVE_MOUNT_TIMEOUT_MS
    this.nowFn = opts.now ?? (() => Date.now())
    this.randomId = opts.randomId ?? (() => `rl_${Math.random().toString(16).slice(2, 10)}${Math.random().toString(16).slice(2, 6)}`)
  }

  /** 订阅状态事件；返回取消订阅（与 preload 的 onXxx 同一形状）。 */
  onEvent(cb: (ev: RenderStateEvent) => void): () => void {
    this.listeners.add(cb)
    return () => {
      this.listeners.delete(cb)
    }
  }

  /**
   * 打开（或**就地切换**到）一个目标。
   *
   * 返回 `state:'mounting'` 之后由事件推进（document-committed → live）。这是刻意的：
   * 8s 的挂载等待不该把 IPC 挂住（§4.6.6 的超时是给渲染层的降级信号，不是 invoke 的寿命）。
   */
  open(raw: unknown): RenderOpenReply {
    if (this.disposed) return { ok: false, code: 'DISPOSED', message: 'live 层已销毁' }

    const norm = normalizeOpenRequest(raw)
    if (!norm.ok) return norm
    const req = norm.req

    const parsed = parsePreviewUrl(req.url, this.nowFn())
    if (!parsed.ok) return { ok: false, code: parsed.code, message: parsed.message }
    // URL 里的身份必须与请求里的身份逐字一致：否则「节点写着 A、内容是 B」。
    if (parsed.artifactId !== req.artifactId || parsed.version !== req.version) {
      return {
        ok: false,
        code: 'TARGET_MISMATCH',
        message: `预览地址与目标不一致（url=${parsed.artifactId}@v${parsed.version}，req=${req.artifactId}@v${req.version}）`,
      }
    }
    if (this.trustedUrls) {
      const issued = this.trustedUrls.lookup(req.url)
      if (!issued) {
        return { ok: false, code: 'URL_NOT_ISSUED', message: '预览地址不是本进程刚刚签发的（请先 artifact:preview）' }
      }
      if (issued.artifactId !== req.artifactId || issued.version !== req.version || !sameWorkspace(issued.workspace, req.workspace)) {
        return { ok: false, code: 'TARGET_MISMATCH', message: '预览地址的签发归属与请求不一致' }
      }
    }

    const identity = identityOf(req)
    if (this.session && this.session.identity === identity) {
      return this.reuse(this.session, req)
    }
    if (this.session && req.replace !== true) {
      return {
        ok: false,
        code: 'LIVE_BUSY',
        message: `已有 live 目标（${this.session.artifactId}@v${this.session.version}）；切换请带 replace=true 或先 render:close`,
        sessionId: this.session.sessionId,
      }
    }
    if (this.session) {
      // 就地切换：同一个 WebContentsView 换 URL（§4.3.2）。旧会话先收尾（发 closed）。
      this.finishSession(this.session, 'replaced')
    }

    const view = this.ensureView()
    if (!view) return { ok: false, code: 'VIEW_UNAVAILABLE', message: '无法创建原生视图' }

    this.clearTimer()
    const session: Session = {
      sessionId: this.randomId(),
      identity,
      workspace: req.workspace,
      boardId: req.boardId ?? '',
      nodeId: req.nodeId ?? '',
      artifactId: req.artifactId,
      version: req.version,
      entry: req.entry,
      srcPath: req.srcPath ?? '',
      url: parsed.href,
      origin: parsed.origin,
      viewport: req.viewport,
      epoch: ++this.epoch,
      loaded: false,
      crashed: false,
      error: null,
      wantVisible: req.visible !== false,
      rectCss: req.rect ?? null,
      bounds: null,
      clipped: false,
      lastSeq: 0,
      state: null,
      reason: null,
    }
    this.session = session

    // 先把几何摆好（setBounds 永远在 setVisible 之前：避免「先出现在旧位置再跳」）。
    if (session.rectCss) this.applyGeometry(session, session.rectCss, this.host.zoomFactor(), 'open')
    this.syncView(session.wantVisible, session.bounds)

    this.syncState(session, 'open')

    try {
      view.load(parsed.href)
    } catch (err) {
      // loadURL 同步抛错（URL 形状被 Chromium 拒绝等）：会话直接收尾，不留「假在加载」的态。
      session.crashed = true
      session.error = err instanceof Error ? err.message : String(err)
      this.syncView(session.wantVisible, session.bounds)
      this.syncState(session, 'load-failed')
      return { ok: false, code: 'VIEW_UNAVAILABLE', message: `加载预览失败：${session.error}` }
    }
    // 8s 到不了 DOC_COMMITTED 就是失败（I11：不允许停在「看起来在加载」）。
    this.startMountTimer(session)

    return {
      ok: true,
      sessionId: session.sessionId,
      viewId: LIVE_VIEW_ID,
      state: deriveState(session),
      epoch: session.epoch,
      bounds: session.bounds,
      reused: false,
    }
  }

  /**
   * 更新锚点矩形（CSS px）→ 整数 DIP → 夹到窗口内容区 → setBounds + 可见性。
   *
   * `windowZoom` 由**主进程**给（renderer 给的一律不采信：它是「1 CSS px 等于几个 DIP」的
   * 唯一事实源）。交集为空时隐藏并回 `visible:false` —— 不是缩小、不是挪位。
   *
   * `extra.visible` 是**三态**：省略 = 保持调用方上一次的意图（拖动/缩放时只改矩形，
   * 不会因为一次 rect 就把 hide 过的视图偷偷放出来）；true = 显式恢复；false = 隐藏。
   */
  setRect(rectCss: unknown, windowZoom?: unknown, extra: { seq?: unknown; visible?: unknown; sessionId?: unknown } = {}): RenderRectReply {
    if (this.disposed) return { ok: false, code: 'DISPOSED', message: 'live 层已销毁' }
    const s = this.session
    if (!s) return { ok: false, code: 'NO_SESSION', message: '没有 live 会话' }
    if (typeof extra.sessionId === 'string' && extra.sessionId && extra.sessionId !== s.sessionId) {
      return { ok: false, code: 'SESSION_MISMATCH', message: '会话已切换', sessionId: s.sessionId }
    }
    const seq = Number.isInteger(extra.seq) && (extra.seq as number) > 0 ? (extra.seq as number) : 0
    // seq 单调：迟到的旧矩形不能把视图弹回旧位置。
    if (seq > 0 && seq <= s.lastSeq) return { ok: true, visible: !!s.bounds && s.wantVisible, bounds: s.bounds, clipped: s.clipped, stale: true }
    if (seq > 0) s.lastSeq = seq

    if (!isPlainObject(rectCss) || !finiteNumber(rectCss.x) || !finiteNumber(rectCss.y) || !finiteNumber(rectCss.width) || !finiteNumber(rectCss.height)) {
      return { ok: false, code: 'BAD_REQUEST', message: 'rect 不合法' }
    }
    const rect: RectCss = { x: rectCss.x, y: rectCss.y, width: rectCss.width, height: rectCss.height }
    if (extra.visible === false) s.wantVisible = false
    else if (extra.visible === true) s.wantVisible = true

    const zoom = finiteNumber(windowZoom) && windowZoom > 0 ? windowZoom : this.host.zoomFactor()
    const reason = this.applyGeometry(s, rect, zoom, 'rect')
    this.syncView(s.wantVisible, s.bounds)
    this.syncState(s, reason)
    return { ok: true, visible: !!s.bounds && s.wantVisible, bounds: s.bounds, clipped: s.clipped }
  }

  /** 显式显示/隐藏。显示只在有合法 bounds 时生效（否则 hidden + no-rect）。 */
  setVisible(visible: boolean, reason = 'caller', sessionId?: string): RenderHideReply {
    if (this.disposed) return { ok: false, code: 'DISPOSED', message: 'live 层已销毁' }
    const s = this.session
    if (!s) return { ok: true, state: 'closed' }
    if (sessionId && sessionId !== s.sessionId) return { ok: false, code: 'SESSION_MISMATCH', message: '会话已切换', sessionId: s.sessionId }
    if (visible) {
      s.wantVisible = true
      this.syncView(s.wantVisible, s.bounds)
      this.syncState(s, s.bounds ? reason : 'no-rect')
    } else {
      this.hideSession(s, reason)
    }
    return { ok: true, state: deriveState(s) }
  }

  /**
   * 隐藏（**不**销毁视图，也不改 wantVisible 以外的任何状态）。
   *
   * 谁来调用：浮层遮挡（I8）、窗口失焦/最小化、渲染层 reload、框选。隐藏之后**不会自动
   * 恢复** —— 恢复必须由渲染层再发一次 `render:rect`/`render:show`（「restore only when
   * asked」）。自动恢复会在浮层还开着的时候把原生视图盖上去（C1：原生视图压在所有 DOM 之上）。
   */
  hide(reason = 'caller', sessionId?: string): RenderHideReply {
    if (this.disposed) return { ok: false, code: 'DISPOSED', message: 'live 层已销毁' }
    const s = this.session
    if (!s) return { ok: true, state: 'closed' }
    if (sessionId && sessionId !== s.sessionId) return { ok: false, code: 'SESSION_MISMATCH', message: '会话已切换', sessionId: s.sessionId }
    this.hideSession(s, reason)
    return { ok: true, state: deriveState(s) }
  }

  /** 关闭会话（幂等）。视图保留并复用 —— 换 URL 比销毁重建快 3–5 倍（§4.3.2）。 */
  close(reason = 'closed', sessionId?: string): RenderCloseReply {
    if (this.disposed) return { ok: true, closed: false }
    const s = this.session
    if (!s) return { ok: true, closed: false }
    if (sessionId && sessionId !== s.sessionId) return { ok: false, code: 'SESSION_MISMATCH', message: '会话已切换', sessionId: s.sessionId }
    this.finishSession(s, reason)
    return { ok: true, closed: true }
  }

  /** 窗口尺寸/缩放变化后重算（bounds 可能因此越界 → 隐藏）。 */
  reflow(): void {
    if (this.disposed) return
    const s = this.session
    if (!s || !s.rectCss) return
    const reason = this.applyGeometry(s, s.rectCss, this.host.zoomFactor(), 'rect')
    this.syncView(s.wantVisible, s.bounds)
    this.syncState(s, reason)
  }

  status(): RenderStatus {
    const s = this.session
    return {
      ok: true,
      viewId: LIVE_VIEW_ID,
      viewCreated: !!this.view,
      disposed: this.disposed,
      sessionId: s?.sessionId ?? null,
      state: s ? deriveState(s) : 'idle',
      reason: s?.reason ?? null,
      epoch: this.epoch,
      url: s?.url ?? null,
      origin: s?.origin ?? null,
      bounds: s?.bounds ?? null,
      viewport: s?.viewport ?? null,
      viewportMatch: matchesViewport(s?.bounds ?? null, s?.viewport ?? null),
      scale: displayScale(s?.bounds ?? null, s?.viewport ?? null),
      loaded: !!s?.loaded,
      visible: !!s && !!s.bounds && s.wantVisible,
      webContentsId: this.view?.webContentsId ?? null,
      designSrcPath: s ? liveDesignSrcPath(s.boardId, s.nodeId) || null : null,
    }
  }

  /**
   * 在当前 live 视图里求值（画布 Design Mode 的唯一入口）。
   *
   * 五道闸（缺一不可）：
   *   ① 层没 dispose；② 有会话；③ srcPath 形状对；④ srcPath **逐字等于**本会话的
   *   `board:<boardId>:<nodeId>`（不许对别的节点求值）；⑤ 视图在、进程没崩。
   *
   * 返回口径与 `artifact:evaluate` 完全一致（`{ok,value}` / `{ok:false,error,code}`），
   * 渲染层因此可以复用同一个 `evalInPreview`：它只需要一条"能求值"的通道，不该知道
   * 画布视图与右栏视图的区别。
   */
  async evaluateDesign(srcPath: string, expr: string, timeoutMs = 3_000): Promise<LiveDesignEvalReply> {
    if (this.disposed) return { ok: false, error: 'live layer disposed', code: 'DISPOSED' }
    const s = this.session
    if (!s) return { ok: false, error: 'no matching preview view', code: 'NO_SESSION' }
    if (!isLiveDesignSrcPath(srcPath)) return { ok: false, error: 'bad srcPath', code: 'BAD_REQUEST' }
    const expected = liveDesignSrcPath(s.boardId, s.nodeId)
    if (!expected || srcPath !== expected) {
      return { ok: false, error: 'no matching preview view', code: 'SESSION_MISMATCH' }
    }
    if (s.crashed) return { ok: false, error: s.error || 'live view crashed', code: 'CRASHED' }
    const view = this.view
    if (!view || view.isDestroyed() || typeof view.evaluate !== 'function') {
      return { ok: false, error: 'live view unavailable', code: 'NO_VIEW' }
    }
    const asked = Number(timeoutMs)
    const ms = Number.isFinite(asked) && asked > 0 ? Math.min(asked, 30_000) : 3_000
    let timer: ReturnType<typeof setTimeout> | null = null
    try {
      const value = await Promise.race([
        Promise.resolve(view.evaluate(String(expr ?? ''))),
        new Promise<never>((_, reject) => {
          timer = setTimeout(() => reject(new Error(`evaluate timeout ${ms}ms`)), ms)
        }),
      ])
      return { ok: true, value }
    } catch (err) {
      return { ok: false, error: err instanceof Error ? err.message : String(err), code: 'EVAL_FAILED' }
    } finally {
      if (timer) clearTimeout(timer)
    }
  }

  /** 销毁视图与监听（幂等）。窗口关闭/应用退出时调用。 */
  dispose(): void {
    if (this.disposed) return
    this.disposed = true
    this.clearTimer()
    const s = this.session
    this.session = null
    this.epoch += 1
    if (s) {
      s.state = 'closed'
      s.reason = 'disposed'
      this.emit({
        type: 'render:state',
        sessionId: s.sessionId,
        viewId: LIVE_VIEW_ID,
        state: 'closed',
        reason: 'disposed',
        epoch: s.epoch,
        bounds: null,
        viewport: s.viewport,
        scale: null,
        viewportMatch: false,
        at: this.nowFn(),
      })
    }
    const view = this.view
    this.view = null
    this.viewVisible = false
    this.detachViewListener?.()
    this.detachViewListener = null
    if (view) {
      try {
        view.setVisible(false)
      } catch {
        /* 视图已销毁 */
      }
      try {
        this.host.detach(view)
      } catch {
        /* 窗口已销毁 */
      }
      try {
        view.destroy()
      } catch {
        /* 已销毁 */
      }
    }
  }

  // —— 内部 ——

  private reuse(s: Session, req: RenderOpenRequest): RenderOpenReply {
    s.viewport = req.viewport
    if (req.rect) s.rectCss = req.rect
    if (req.visible === false) s.wantVisible = false
    else if (req.visible === true) s.wantVisible = true
    if (s.crashed) {
      // 崩溃/失败后同一个目标再 open = 重载（§4.3.3 crashed → mounting）。
      s.crashed = false
      s.loaded = false
      s.error = null
      s.epoch = ++this.epoch
      this.clearTimer()
      this.syncState(s, 'open')
      try {
        this.view?.load(s.url)
      } catch (err) {
        s.crashed = true
        s.error = err instanceof Error ? err.message : String(err)
      }
      this.startMountTimer(s)
      this.syncView(s.wantVisible, s.bounds)
      return { ok: true, sessionId: s.sessionId, viewId: LIVE_VIEW_ID, state: deriveState(s), epoch: s.epoch, bounds: s.bounds, reused: false }
    }
    if (s.rectCss) this.applyGeometry(s, s.rectCss, this.host.zoomFactor(), 'rect')
    this.syncView(s.wantVisible, s.bounds)
    this.syncState(s, 'open')
    return { ok: true, sessionId: s.sessionId, viewId: LIVE_VIEW_ID, state: deriveState(s), epoch: s.epoch, bounds: s.bounds, reused: true }
  }

  /** 几何 → 视图 bounds/可见性。返回这次变化的 reason（'ok' 时用调用方给的）。 */
  private applyGeometry(s: Session, rect: RectCss, zoom: number, reason: string): string {
    const geo = computeBounds(rect, zoom, this.host.contentBounds())
    s.rectCss = rect
    s.bounds = geo.bounds
    s.clipped = geo.clipped
    if (geo.bounds) this.safeSetBounds(geo.bounds)
    return geo.visible ? reason : geo.reason
  }

  private safeSetBounds(bounds: RectDip): void {
    try {
      this.view?.setBounds(bounds)
    } catch {
      /* 视图正在销毁：下一帧 open/reflow 会重设 */
    }
  }

  /**
   * 把「希望可见 + 有合法 bounds」落到视图上。**只在与上次不同时调用 setVisible**
   * （Electron 的重复调用无害，但测试要能数清调用次数，诊断日志也更干净）。
   */
  private syncView(wantVisible: boolean, bounds: RectDip | null): void {
    const view = this.view
    if (!view) return
    const want = wantVisible && !!bounds
    if (this.viewVisible !== want) {
      this.viewVisible = want
      try {
        view.setVisible(want)
      } catch {
        /* 视图正在销毁 */
      }
    }
  }

  private hideSession(s: Session, reason: string): void {
    s.wantVisible = false
    this.syncView(s.wantVisible, s.bounds)
    this.syncState(s, reason)
  }

  private syncState(s: Session, reason: string): void {
    const next = deriveState(s)
    s.reason = reason
    if (s.state === next) return
    s.state = next
    this.emit({
      type: 'render:state',
      sessionId: s.sessionId,
      viewId: LIVE_VIEW_ID,
      state: next,
      reason,
      epoch: s.epoch,
      bounds: next === 'live' || next === 'hidden' || next === 'mounting' ? s.bounds : null,
      viewport: s.viewport,
      scale: displayScale(s.bounds, s.viewport),
      viewportMatch: matchesViewport(s.bounds, s.viewport),
      at: this.nowFn(),
    })
  }

  private finishSession(s: Session, reason: string): void {
    this.clearTimer()
    if (this.session === s) this.session = null
    this.epoch += 1
    s.wantVisible = false
    this.syncView(false, s.bounds)
    s.state = 'closed'
    s.reason = reason
    this.emit({
      type: 'render:state',
      sessionId: s.sessionId,
      viewId: LIVE_VIEW_ID,
      state: 'closed',
      reason,
      epoch: s.epoch,
      bounds: null,
      viewport: s.viewport,
      scale: null,
      viewportMatch: false,
      at: this.nowFn(),
    })
  }

  private startMountTimer(s: Session): void {
    this.clearTimer()
    this.timer = setTimeout(() => {
      this.timer = null
      if (this.disposed || this.session !== s || s.loaded || s.crashed) return
      s.crashed = true
      s.error = 'MOUNT_TIMEOUT'
      this.syncView(s.wantVisible, s.bounds)
      this.syncState(s, 'mount-timeout')
    }, this.mountTimeoutMs)
    ;(this.timer as unknown as { unref?: () => void }).unref?.()
  }

  private clearTimer(): void {
    if (this.timer) {
      clearTimeout(this.timer)
      this.timer = null
    }
  }

  private ensureView(): LiveViewHandle | null {
    if (this.view) return this.view
    let view: LiveViewHandle
    try {
      view = this.factory()
    } catch {
      return null
    }
    this.view = view
    this.viewVisible = false
    try {
      view.setVisible(false)
      this.host.attach(view)
    } catch {
      /* attach 失败：load 仍会执行，但页面不会显示；下一次 open 会重试 attach */
    }
    this.detachViewListener = view.onEvent((ev) => this.onViewEvent(view, ev))
    return view
  }

  private onViewEvent(view: LiveViewHandle, ev: LiveViewEvent): void {
    if (this.disposed || this.view !== view) return
    const s = this.session
    // 没有会话 = 已经没有人在等这个文档（close 之后、下一次 open 之前）。
    if (!s) return
    switch (ev.type) {
      case 'document-committed': {
        if (s.loaded) return
        // 迟到的旧文档：地址不是当前会话的产物/版本 ⇒ 丢弃（不能推进状态，更不能抢焦点）。
        if (ev.url && !samePreviewTarget(ev.url, s.url)) return
        s.loaded = true
        s.crashed = false
        s.error = null
        this.clearTimer()
        this.syncView(s.wantVisible, s.bounds)
        this.syncState(s, 'document-committed')
        // 焦点只给**当前会话**的已提交文档：迟到的旧文档绝不能抢焦点。
        if (s.wantVisible && s.bounds) {
          try {
            view.focus()
          } catch {
            /* 视图已销毁 */
          }
        }
        return
      }
      case 'load-failed': {
        // ERR_ABORTED(-3) = 被下一次导航取消（切换目标时的正常现象），不算失败。
        if (ev.code === -3) return
        if (ev.url && !samePreviewTarget(ev.url, s.url)) return
        s.crashed = true
        s.loaded = false
        s.error = `LOAD_FAILED(${ev.code}): ${ev.description}`
        this.clearTimer()
        this.syncView(s.wantVisible, s.bounds)
        this.syncState(s, 'load-failed')
        return
      }
      case 'process-gone': {
        s.crashed = true
        s.loaded = false
        s.error = `PROCESS_GONE: ${ev.reason}`
        this.clearTimer()
        this.syncView(s.wantVisible, s.bounds)
        this.syncState(s, 'render-gone')
        return
      }
      case 'destroyed': {
        // 视图被外部销毁（窗口拆除等）：会话没有承载了，收尾成 closed。
        this.finishSession(s, 'closed')
        this.view = null
        this.detachViewListener?.()
        this.detachViewListener = null
        return
      }
      default:
        return
    }
  }

  private emit(ev: RenderStateEvent): void {
    for (const cb of [...this.listeners]) {
      try {
        cb(ev)
      } catch {
        /* 订阅者自己炸了不该把状态机带崩 */
      }
    }
  }
}

export function createLiveLayer(opts: LiveLayerOptions): LiveLayer {
  return new LiveLayer(opts)
}

// ——————————————————————— Electron 适配（唯一碰 electron 的地方） ———————————————————————

/** main.ts 传进来的 Electron 面（避免本文件顶层 import electron，见文件头「运行」）。 */
export interface ElectronBits {
  WebContentsView: typeof Electron.WebContentsView
  session: typeof Electron.session
}

/** 已经被本层接管权限策略的 webContents id（请求处理器是 session 级的，见下）。 */
const liveContents = new Set<number>()
let permissionHooked = false

/**
 * 真实的 WebContentsView 工厂：安全配置**只在这里**，不在 main.ts —— 谁创建视图谁就得
 * 把 `sandbox/contextIsolation/nodeIntegration` 一起写对（I9 的可测证据就是这段代码）。
 *
 * 与 `embed.ts` 的差别（刻意的）：
 *   · 不挂任何 preload（`embed` 也不挂，但将来有人想挂时这里的注释能拦住）；
 *   · `webviewTag:false` + `will-attach-webview` 双保险；
 *   · `window.open` 一律 deny（不做「用系统浏览器打开」——那是外部导航，P1 不做）；
 *   · 导航只允许**同一预览源**（`http://127.0.0.1:<port>`）与「我们主动 load 的那条 URL」。
 *
 * 权限：`setPermissionRequestHandler` 是 **session 级**的，而本层与右侧浏览器标签共用一个
 * partition（见 preview-session.ts 的注释）。所以处理器按 webContents 分流：本层的视图
 * 全部拒绝（摄像头/麦克风/通知/剪贴板写…），其它 webContents 维持 Electron 的默认放行
 * —— 不借这次改动去改浏览器面板的既有行为。
 */
export function createElectronLiveViewFactory(bits: ElectronBits, opts: { partition: string }): LiveViewFactory {
  const { WebContentsView, session } = bits
  if (!permissionHooked) {
    permissionHooked = true
    try {
      const sess = session.fromPartition(opts.partition)
      sess.setPermissionRequestHandler((wc, _permission, callback) => {
        callback(!liveContents.has(wc.id))
      })
    } catch {
      /* 没有 session（测试环境/极早期）：忽略 —— 视图本身仍是 sandbox */
    }
  }

  return () => {
    const view = new WebContentsView({
      webPreferences: {
        partition: opts.partition,
        // 「页面不可信」的四件套（I9）。改这里等于改安全边界，别再往下加任何东西。
        sandbox: true,
        contextIsolation: true,
        nodeIntegration: false,
        nodeIntegrationInSubFrames: false,
        nodeIntegrationInWorker: false,
        webSecurity: true,
        allowRunningInsecureContent: false,
        experimentalFeatures: false,
        webviewTag: false,
        spellcheck: false,
        // 没有 preload：任何 preload 都是把主进程能力递给不可信页面。
      },
    })
    const wc = view.webContents
    const id = wc.id
    liveContents.add(id)

    const listeners = new Set<(ev: LiveViewEvent) => void>()
    const emit = (ev: LiveViewEvent): void => {
      for (const cb of [...listeners]) {
        try {
          cb(ev)
        } catch {
          /* 订阅者异常不影响视图 */
        }
      }
    }

    // 我们主动 load 的那条 URL：`will-navigate` 在某些 Electron 版本里对 loadURL 也会触发，
    // 白名单必须认它，否则第一次加载就被自己拦掉（症状是永远停在 mounting）。
    let pendingUrl = ''
    const allowTarget = (target: string): boolean => {
      if (!target) return false
      if (pendingUrl && target === pendingUrl) return true
      try {
        const a = new URL(target)
        const b = new URL(pendingUrl || 'about:blank')
        // 同源 = 同一个预览宿主（端口相同）。跨源一律拒绝（含 http→file、https→http）。
        return a.origin === b.origin && a.protocol === 'http:'
      } catch {
        return false
      }
    }

    wc.setWindowOpenHandler(() => ({ action: 'deny' }))
    wc.on('will-attach-webview', (e) => e.preventDefault())
    wc.on('will-navigate', (e, target) => {
      if (!allowTarget(target)) e.preventDefault()
    })
    wc.on('will-redirect', (e, target) => {
      if (!allowTarget(target)) e.preventDefault()
    })
    wc.on('did-finish-load', () => emit({ type: 'document-committed', url: wc.getURL() }))
    wc.on('did-fail-load', (_e, code, description, validatedURL, isMainFrame) => {
      if (isMainFrame === false) return
      emit({ type: 'load-failed', code, description: String(description ?? ''), url: String(validatedURL ?? wc.getURL()) })
    })
    wc.on('render-process-gone', (_e, details) => emit({ type: 'process-gone', reason: String(details?.reason ?? 'unknown') }))
    wc.on('destroyed', () => {
      liveContents.delete(id)
      emit({ type: 'destroyed' })
    })

    return {
      native: view,
      webContentsId: id,
      load(url) {
        pendingUrl = url
        void wc.loadURL(url).catch((err: unknown) => {
          // loadURL 的 rejection 与 did-fail-load 是两条路径，都要接住（同 artifact-snapshot）。
          emit({ type: 'load-failed', code: -1, description: err instanceof Error ? err.message : String(err), url })
        })
      },
      setBounds(bounds) {
        if (wc.isDestroyed()) return
        view.setBounds({ x: bounds.x, y: bounds.y, width: bounds.width, height: bounds.height })
      },
      setVisible(visible) {
        if (wc.isDestroyed()) return
        view.setVisible(visible)
      },
      focus() {
        if (!wc.isDestroyed()) wc.focus()
      },
      destroy() {
        liveContents.delete(id)
        try {
          if (!wc.isDestroyed()) wc.close()
        } catch {
          /* 已销毁 */
        }
      },
      isDestroyed() {
        return wc.isDestroyed()
      },
      currentUrl() {
        return wc.isDestroyed() ? '' : wc.getURL()
      },
      evaluate(code: string) {
        // userGesture=true：设计模式的 setDesign/selectionInfo 是宿主代用户点的，
        // 不让 Chromium 把它当成"没有用户手势的后台脚本"（剪贴板/焦点相关 API 会因此被拒）。
        return wc.executeJavaScript(String(code ?? ''), true) as Promise<unknown>
      },
      onEvent(cb) {
        listeners.add(cb)
        return () => {
          listeners.delete(cb)
        }
      },
    }
  }
}
