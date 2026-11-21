// 选区 chip 的**形状与解析**（S1；D0 扩展见设计稿 §6.3 / §17.10）。
//
// 数据从哪来：预览宿主里的 inspector（`artifacts/inspector.js`）在用户选中元素/文本/框选后，
// 以 `{type:'selection_changed', payload:{artifactId, version, versionId, page, kind, refs:[...]}}` 上报；
// 宿主转成一条 bridge 事件（`artifact_selection`），渲染层在这里把它折成 chip。
//
// 四条纪律：
//  1. **每次事件是全量选区**（inspector 的语义），不是增量 —— 所以 chips 一律整体替换，
//     不做"追加"。用户重新选中另一个元素时，旧 chip 就该消失。
//  2. key 不含 version：同一个元素跨版本仍是"同一个它"（与 artifacts.SelectionStore.DedupKey
//     同一口径，见 selection.go 文件头）。含 version 会让"新版本替换旧引用"永远不触发。
//  3. key **含 page**（§6.9）：同一份产物里 `index.html` 与 `about.html` 可以有同一个
//     selector，不含 page 会把两条引用折成一条。没有 page 的旧 payload 退回旧键（兼容）。
//  4. 定位字段优先级 selector > dataSrc > range > rect > text：与 inspector 的手势精度一致；
//     缺全部定位字段的 ref 直接丢（模型拿到也无法定位，只会瞎改）。
//
// `refId` 是**前端生成**的（`ref_` 前缀）：bridge 的 `artifact_selection_consumed` 原样回传，
// 前端据此精确删掉"刚被消费的那一条"，不靠猜 key 的拼法。

export type ArtifactChipKind = 'element' | 'elements' | 'text' | 'region' | string

export interface ArtifactChip {
  /** 去重键（不含 version）：`artifactId:kind[:page]:locator`。 */
  key: string
  /** 本次选择的稳定 id（bridge 回 `consumed` 用，前端生成）。 */
  refId: string
  artifactId: string
  version: number
  versionId?: string
  /** 文档自己的路径（`artifacts/landing/index.html`），不是入口路径。 */
  page?: string
  kind: ArtifactChipKind
  /**
   * 生成侧给的稳定 id（§6.1）。比 selector 更可靠：改结构不改元素身份。
   *
   * 少了它，bridge 去重键的第一优先级（data_nid）在前端根本不存在 —— 两个元素会被
   * 拼成同一个 key，用户删一个就以为删了两个。
   */
  dataNid?: string
  selector?: string
  dataSrc?: string
  text?: string
  /** 框选的矩形（视口坐标）：region 没有它，bridge 的 hasSelectionLocator 直接判负。 */
  rect?: { left: number; top: number; width: number; height: number }
  /** 视口快照（§6.2）：模型据此判断"12px 在 2x 下是不是错觉"。 */
  viewport?: { w: number; h: number; dpr: number }
  theme?: 'light' | 'dark'
  outerHtml?: string
  styles?: Record<string, string>
  /** chip 文案（元素显示 tag/selector，文本显示引文，框选显示尺寸）。 */
  label: string
  /** 引用的版本已被保留策略回收 → 红标 + 原因（§5.6）。 */
  gone?: boolean
}

interface RawRef {
  kind?: string
  selector?: string
  dataNid?: string
  dataSrc?: string
  text?: string
  tag?: string
  outerHtml?: string
  /** `outerHTML` / `html` 是旧 inspector 的写法（payload allowlist 也兼容，§6.4）。 */
  outerHTML?: string
  html?: string
  styles?: Record<string, unknown>
  rect?: { left?: number; top?: number; width?: number; height?: number }
  viewport?: { w?: number; h?: number; dpr?: number }
  theme?: string
}

interface RawSelectionMessage {
  type?: string
  payload?: {
    artifactId?: string
    version?: number
    versionId?: string
    page?: string
    kind?: string
    refs?: RawRef[]
    text?: string
    [k: string]: unknown
  }
}

function newRefID(): string {
  const c = (globalThis as { crypto?: Crypto }).crypto
  const uuid = c && typeof c.randomUUID === 'function' ? c.randomUUID() : ''
  return `ref_${uuid || `${Math.random().toString(36).slice(2)}${Date.now().toString(36)}`}`
}

function chipLabelOf(kind: string, ref: RawRef): string {
  if (kind === 'region') {
    const w = Math.round(Number(ref.rect?.width ?? 0))
    const h = Math.round(Number(ref.rect?.height ?? 0))
    return w > 0 && h > 0 ? `${w}×${h}` : '框选'
  }
  if (kind === 'text') {
    const t = String(ref.text ?? '').replace(/\s+/g, ' ').trim()
    return t.length > 24 ? `${t.slice(0, 24)}…` : t || '文本'
  }
  // 元素：优先 tag + 选择器（用户能在页面上认出来是哪一个），退化到 tag。
  const tag = String(ref.tag ?? '').toLowerCase()
  const sel = String(ref.selector ?? '').trim()
  if (tag && sel && sel !== tag) return `${tag} ${sel.length > 20 ? `${sel.slice(0, 20)}…` : sel}`
  return sel || tag || '元素'
}

/** 矩形只留四个数值（缺省/非数 → 0）；全 0 视为"没量到"，不当作定位字段。 */
function rectOf(v: RawRef['rect']): ArtifactChip['rect'] | undefined {
  if (!v || typeof v !== 'object') return undefined
  const r = {
    left: Number(v.left ?? 0) || 0,
    top: Number(v.top ?? 0) || 0,
    width: Number(v.width ?? 0) || 0,
    height: Number(v.height ?? 0) || 0,
  }
  return r.width > 0 || r.height > 0 ? r : undefined
}

/** 视口只收 w/h/dpr 三个正数（§6.2）；缺一个就不带 —— 半份视口比没有更容易误判。 */
function viewportOf(v: RawRef['viewport']): ArtifactChip['viewport'] | undefined {
  if (!v || typeof v !== 'object') return undefined
  const w = Number(v.w ?? 0) || 0
  const h = Number(v.h ?? 0) || 0
  const dpr = Number(v.dpr ?? 0) || 0
  return w > 0 && h > 0 && dpr > 0 ? { w, h, dpr } : undefined
}

/** `styles` 只收字符串值（数字/对象一律丢：bridge 那边同样只认字符串，§6.4）。 */
function stylesOf(v: unknown): Record<string, string> | undefined {
  if (!v || typeof v !== 'object') return undefined
  const out: Record<string, string> = {}
  for (const [k, val] of Object.entries(v as Record<string, unknown>)) {
    if (typeof val === 'string' && val) out[k] = val
  }
  return Object.keys(out).length ? out : undefined
}

/**
 * 把一条 `artifact_selection` 事件的 message 折成 chips。
 *
 * 返回空数组是**合法结果**（kind='none' = 用户清空了选区），调用方据此清空 chip 条。
 * artifactId 缺失 → 也返回空：没有产物身份就无法上报，硬留一个 chip 只会让发送时静默失败。
 */
export function chipsFromSelectionMessage(msg: unknown, fallbackVersion = 0): ArtifactChip[] {
  const m = msg as RawSelectionMessage | undefined
  const p = m?.payload
  if (!p) return []
  const artifactId = String(p.artifactId ?? '').trim()
  if (!artifactId) return []
  const version = Number(p.version ?? fallbackVersion) || 0
  const versionId = String(p.versionId ?? '').trim()
  const page = String(p.page ?? '').trim()
  const kind = String(p.kind ?? '').trim()
  if (kind === 'none' || !Array.isArray(p.refs) || p.refs.length === 0) return []
  const out: ArtifactChip[] = []
  const seen = new Set<string>()
  for (const ref of p.refs) {
    if (!ref || typeof ref !== 'object') continue
    const dataNid = String(ref.dataNid ?? '').trim()
    const selector = String(ref.selector ?? '').trim()
    const dataSrc = String(ref.dataSrc ?? '').trim()
    const text = String(ref.text ?? '').trim()
    const rect = rectOf(ref.rect)
    const viewport = viewportOf(ref.viewport)
    const theme = ref.theme === 'light' || ref.theme === 'dark' ? ref.theme : undefined
    const rectKey = rect ? `${Math.round(rect.left)},${Math.round(rect.top)},${Math.round(rect.width)},${Math.round(rect.height)}` : ''
    // 定位优先级 = 身份强度（与 bridge 的 payloadLocator 同一口径，§6.1）：
    // dataNid（生成侧稳定 id）> selector（结构路径）> dataSrc（源码行列）> rect > text。
    const locator = dataNid || selector || dataSrc || rectKey || text
    if (!locator) continue // 无法定位 → 丢了比留着好（模型会照着它瞎改）
    // 框选没有 selector/dataSrc：rect 是它唯一的定位依据。缺 rect 的 region 上报到
    // bridge 会被 hasSelectionLocator 判负（整条 100% 失败），所以在源头就丢掉。
    if (kind === 'region' && !rect) continue
    // page 进键（§6.9）：同一产物里的两份文档可以有同一个 selector。
    // 没有 page 的旧 payload 退回旧键 —— 老引用不失效（bridge 侧同一口径）。
    const key = `${artifactId}:${kind}${page ? `:${page}` : ''}:${locator}`
    if (seen.has(key)) continue
    seen.add(key)
    const outerHtml = String(ref.outerHtml ?? ref.outerHTML ?? ref.html ?? '').trim()
    const styles = stylesOf(ref.styles)
    out.push({
      key,
      refId: newRefID(),
      artifactId,
      version,
      ...(versionId ? { versionId } : {}),
      ...(page ? { page } : {}),
      kind: kind || 'element',
      ...(dataNid ? { dataNid } : {}),
      ...(selector ? { selector } : {}),
      ...(dataSrc ? { dataSrc } : {}),
      ...(text ? { text } : {}),
      ...(rect ? { rect } : {}),
      ...(viewport ? { viewport } : {}),
      ...(theme ? { theme } : {}),
      ...(outerHtml ? { outerHtml } : {}),
      ...(styles ? { styles } : {}),
      label: chipLabelOf(kind, ref),
    })
  }
  return out
}

/**
 * chip 的来源位置（tooltip 第二行）：`dataSrc` 是 `path:line:col`（§6.6），
 * 退化为整份文档（没有行号）。
 */
export function chipLocationOf(c: ArtifactChip): { page: string; line: number } {
  const src = String(c.dataSrc ?? '').trim()
  const m = /^(.*?):(\d+)(?::\d+)?$/.exec(src)
  if (m) return { page: m[1], line: Number(m[2]) }
  return { page: String(c.page ?? '').trim(), line: 0 }
}

/**
 * 上报给 bridge 的 refs（`artifact_cmd_selection` 的 refs[]）。字段名保持驼峰，bridge 转 snake_case。
 *
 * `key` 也一起带上（§6.7）：bridge 的去重键是 `\x00` 分隔的 Go 结构，前端拼不出来；
 * 回 `consumed` 时用**前端自己的** key 才能精确对上 chip（老桥不认 key 时退回 DedupKey）。
 * `rect` 对 region 是必需的定位字段，缺了整条会被 bridge 判负。
 */
export function selectionRefPayloadOf(chips: ArtifactChip[]): Record<string, unknown>[] {
  return chips.map((c) => ({
    ref_id: c.refId,
    key: c.key,
    artifactId: c.artifactId,
    version: c.version,
    ...(c.versionId ? { versionId: c.versionId } : {}),
    kind: c.kind,
    ...(c.page ? { page: c.page } : {}),
    ...(c.dataNid ? { dataNid: c.dataNid } : {}),
    ...(c.selector ? { selector: c.selector } : {}),
    ...(c.dataSrc ? { dataSrc: c.dataSrc } : {}),
    ...(c.rect ? { rect: c.rect } : {}),
    ...(c.viewport ? { viewport: c.viewport } : {}),
    ...(c.theme ? { theme: c.theme } : {}),
    ...(c.outerHtml ? { outerHtml: c.outerHtml } : {}),
    ...(c.styles ? { styles: c.styles } : {}),
    ...(c.text ? { text: c.text } : {}),
    label: c.label,
  }))
}
