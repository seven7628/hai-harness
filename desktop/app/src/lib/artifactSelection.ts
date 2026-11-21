// 选区 chip 的**形状与解析**（S1）。
//
// 数据从哪来：预览宿主里的 inspector（`artifacts/inspector.js`）在用户选中元素/文本/框选后，
// 以 `{type:'selection_changed', payload:{artifactId, version, kind, refs:[...]}}` 上报；
// 宿主转成一条 bridge 事件（`artifact_selection`），渲染层在这里把它折成 chip。
//
// 三条纪律：
//  1. **每次事件是全量选区**（inspector 的语义），不是增量 —— 所以 chips 一律整体替换，
//     不做"追加"。用户重新选中另一个元素时，旧 chip 就该消失。
//  2. key 不含 version：同一个元素跨版本仍是"同一个它"（与 artifacts.SelectionStore.DedupKey
//     同一口径，见 selection.go 文件头）。含 version 会让"新版本替换旧引用"永远不触发。
//  3. 定位字段优先级 selector > range > rect > text：与 inspector 的手势精度一致；缺全部
//     定位字段的 ref 直接丢（模型拿到也无法定位，只会瞎改）。

export type ArtifactChipKind = 'element' | 'elements' | 'text' | 'region' | string

export interface ArtifactChip {
  /** 去重键（不含 version）：`artifactId:kind:selector|rect|text`。 */
  key: string
  artifactId: string
  version: number
  kind: ArtifactChipKind
  selector?: string
  text?: string
  /** chip 文案（元素显示 tag/selector，文本显示引文，框选显示尺寸）。 */
  label: string
}

interface RawRef {
  kind?: string
  selector?: string
  text?: string
  tag?: string
  rect?: { left?: number; top?: number; width?: number; height?: number }
}

interface RawSelectionMessage {
  type?: string
  payload?: {
    artifactId?: string
    version?: number
    kind?: string
    refs?: RawRef[]
    text?: string
    [k: string]: unknown
  }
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
  const kind = String(p.kind ?? '').trim()
  if (kind === 'none' || !Array.isArray(p.refs) || p.refs.length === 0) return []
  const out: ArtifactChip[] = []
  const seen = new Set<string>()
  for (const ref of p.refs) {
    if (!ref || typeof ref !== 'object') continue
    const selector = String(ref.selector ?? '').trim()
    const text = String(ref.text ?? '').trim()
    const r = ref.rect
    const rectKey = r ? `${Math.round(Number(r.left ?? 0))},${Math.round(Number(r.top ?? 0))},${Math.round(Number(r.width ?? 0))},${Math.round(Number(r.height ?? 0))}` : ''
    const locator = selector || rectKey || text
    if (!locator) continue // 无法定位 → 丢了比留着好（模型会照着它瞎改）
    const key = `${artifactId}:${kind}:${locator}`
    if (seen.has(key)) continue
    seen.add(key)
    out.push({
      key,
      artifactId,
      version,
      kind: kind || 'element',
      ...(selector ? { selector } : {}),
      ...(text ? { text } : {}),
      label: chipLabelOf(kind, ref),
    })
  }
  return out
}

/** 上报给 bridge 的 refs（`artifact_cmd_selection` 的 refs[]）。只带定位与内容，不带 chip 文案。 */
export function selectionRefPayloadOf(chips: ArtifactChip[]): Record<string, unknown>[] {
  return chips.map((c) => ({
    artifactId: c.artifactId,
    ...(c.version > 0 ? { version: c.version } : {}),
    kind: c.kind,
    ...(c.selector ? { selector: c.selector } : {}),
    ...(c.text ? { text: c.text } : {}),
    label: c.label,
  }))
}
