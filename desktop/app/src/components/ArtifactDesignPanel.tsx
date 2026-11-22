// ArtifactDesignPanel.tsx —— 设计模式「直接操作」的属性 Inspector（Design Mode D2-A）。
//
// 位置：产物工具条与 `.browser-shot` 之间（WebTab 渲染）。原生视图的矩形由
// embedRectOf(shotRef) 量，面板占掉的高度会让视图自动下移 —— 不做覆盖式浮层
// （WebContentsView 恒合成在 DOM 之上，浮层会被画面盖住，§17.11 同一条理由）。
//
// 视觉纪律（这版重做的原因：旧版是"把 DOM 属性摊成一张调试表单"，没有层级）：
//  1. 先回答"我在改谁"：元素 glyph + tag + selector + 源码位置，一行读完；
//  2. 再分三块：文案 / 文字 / 间距与填充。每块有标题、有边界，不再用 48px 标签列；
//  3. 颜色有真实色块，字号有步进器，主操作固定在右下角，状态固定在左下角；
//  4. 面板可收起（只留身份条），把画布高度还给用户。
//
// 五条交互纪律（改之前先读）：
//  1. **不打字也能改**：这里改完就是一次落盘（bridge `artifact_cmd_design_apply`），
//     不产生聊天消息、不经过模型。
//  2. **乐观预览优先**：先让页面变（可撤销的 DOM 改动），再发桥；桥失败 → 页面还原 +
//     toast（store 的 applyArtifactDesignOps 负责，本组件只回滚草稿）。
//  3. **只在"恰好一个元素"时出现**：读模型来自页面自己的 `selectionInfo()`（不是 chip
//     列表 —— chip 是跨产物全局的，用它判会在这个标签里显示别的产物上的选区）。
//  4. **含子元素的元素不能改文案**：服务端会回 UNSUPPORTED，输入框直接禁用并说明原因
//     （让用户改完才失败是最差的一种"诚实"）。
//  5. **撤销/重做是版本而不是回滚**：每次撤销也产生一个新版本（版本号只增不减，§17.6），
//     所以按钮文案是"撤销上一步改稿"，不是"回到上一版"。
//
// —— P1-7「深度编辑」三个切片（本文件的主要增量，改之前先读这一节）——
//
//  S1 Box model：`margin` / `padding` 不再是"一个字符串"，而是四条带标签的边
//     （上/右/下/左）。**写回仍然是简写**（`padding: 8px 16px 8px 0`），因为服务端的
//     属性白名单只有 5 条简写（artifacts/design_patch.go 的 DesignStyleProps），
//     `padding-top` 会被判 INVALID_OP —— 四边是**输入模型**，简写是**落盘格式**。
//     现有值拆不开时（`calc()` / `1rem` 之外的复杂值）退回单框原始编辑，绝不猜。
//  S2 Token 色板：颜色字段旁列出**当前产物 design system 的颜色令牌**（预览页自己
//     解析出来的 CSS 自定义属性，见 artifacts/inspector.js 的 designTokens）。
//     点一下写入 `var(--token)`：lint 的 L6 只认这个写法，写死 hex 会被判 L1。
//     透明令牌保持棋盘格，不染成黑色。
//  S3 多选批量：预览里 Shift+点击多个元素时，读模型的 `count ≥ 2`，面板切成批量模式
//     （字号 / 文字色 / 背景色三个字段 + 目标清单），一次提交 = 多个 DesignOp =
//     **一个**新版本。单选行为与之前逐字一致（count=1 走原来的单元素分支）。

import { useEffect, useMemo, useRef, useState } from 'react'
import { useT } from '../i18n'
import { artifactIdOfSrc } from '../lib/artifactTab'
import { copyText } from '../lib/clipboard'
import { DESIGN_STYLE_PROPS, useAppStore } from '../store/useAppStore'
import type {
  ArtifactDesignOp,
  ArtifactSelectionInfo,
  ArtifactSelectionTarget,
  ArtifactSelectionToken,
} from '../store/useAppStore'

/** 样式字段的显示名（i18n 键后缀 = 属性名，`-` 换 `_`）。 */
function styleLabelKey(prop: string): string {
  return `artifacts.design.prop.${prop.replace(/-/g, '_')}`
}

// ————————————————————————— Box model（S1） —————————————————————————

/** 四边的顺序固定为 CSS 简写的顺序：上 右 下 左。 */
const BOX_SIDES = ['top', 'right', 'bottom', 'left'] as const
type BoxSide = (typeof BOX_SIDES)[number]
type BoxSides = [string, string, string, string]

/** 走"四边输入"的两个属性（也是服务端白名单里唯一的两个盒模型简写）。 */
const BOX_PROPS = ['margin', 'padding'] as const
type BoxProp = (typeof BOX_PROPS)[number]

function isBoxProp(prop: string): prop is BoxProp {
  return prop === 'margin' || prop === 'padding'
}

/** 多选批量允许改的三个字段（都走 setStyle，服务端白名单内）。 */
const BATCH_PROPS = ['font-size', 'color', 'background-color'] as const

/**
 * `8px 16px` → 四条边（CSS 简写的 1/2/3/4 值展开规则）。
 *
 * 返回 null = **拆不开**（含括号/斜杠：`calc(10px + 1em)`、`1rem/2`、`1/2`）。拆不开就
 * 不拆 —— 面板退回单个原始输入框，用整串比较，绝不把用户的复杂值改坏。
 * 空串是合法的（"这条样式还没设"），返回四个空边。
 */
export function boxSidesOf(raw: string): BoxSides | null {
  const v = String(raw ?? '').replace(/\s+/g, ' ').trim()
  if (!v) return ['', '', '', '']
  if (/[()/]/.test(v)) return null
  const parts = v.split(' ')
  if (parts.length > 4) return null
  const [top, right = top, bottom = top, left = right] = parts
  return [top, right, bottom, left]
}

/**
 * 四条边 → **最简** CSS 简写（能压就压）。空边用 seed 补，seed 也没有就补 `0`
 * （padding/margin 的"未设"与 `0` 等价；保留空串会写出 `12px  0px` 这种非法值）。
 *
 * 任一边含括号/分号 → 返回 null：这是"用户在这一边打了半个函数"，不是一条合法样式。
 * 面板据此**不提交**这个属性（并在输入框上标红），而不是把页面改坏。
 */
export function boxShorthand(sides: BoxSides, seed: BoxSides): string | null {
  const out: string[] = []
  for (let i = 0; i < 4; i++) {
    const raw = String(sides[i] ?? '').trim()
    if (/[;{}<>()]/.test(raw)) return null
    const v = raw || String(seed[i] ?? '').trim() || '0'
    out.push(v)
  }
  const [top, right, bottom, left] = out
  if (top === right && right === bottom && bottom === left) return top
  if (top === bottom && right === left) return `${top} ${right}`
  if (right === left) return `${top} ${right} ${bottom}`
  return out.join(' ')
}

type Draft = {
  text: string
  /** 单值字段（font-size / color / background-color）+ 拆不开的 margin/padding 原始串。 */
  styles: Record<string, string>
  /** 四边草稿（只有 BOX_PROPS 有；与 styles 里的同名字段互斥，见 boxMode()）。 */
  box: Record<BoxProp, BoxSides>
}

function seedSides(info: ArtifactSelectionInfo, prop: BoxProp): BoxSides {
  return boxSidesOf(info.styles[prop] ?? '') ?? ['', '', '', '']
}

/** 这个属性走四边输入还是原始单框？判据只看**现有值**：拆得开才拆。 */
function boxMode(info: ArtifactSelectionInfo, prop: BoxProp): 'sides' | 'raw' {
  return boxSidesOf(info.styles[prop] ?? '') === null ? 'raw' : 'sides'
}

function draftOf(info: ArtifactSelectionInfo): Draft {
  const styles: Record<string, string> = {}
  for (const p of DESIGN_STYLE_PROPS) styles[p] = info.styles[p] ?? ''
  const box = { margin: ['', '', '', ''], padding: ['', '', '', ''] } as Record<BoxProp, BoxSides>
  for (const p of BOX_PROPS) box[p] = seedSides(info, p)
  return { text: info.text, styles, box }
}

/**
 * 草稿 → ops（**单元素**）：只把**真的改过**的字段变成 op（空输入 = "没有改动"，
 * 不是"清空这条样式"）。
 *
 * 提到模块级（D3-A Slice 6a）是为了让"有没有未应用的草稿"能在组件的 early return
 * **之前**算出来 —— 工具条上的画板切换要靠它决定是否禁用（切板 = 导航预览页，
 * 草稿会被新页面的选区重新播种，用户刚打的字就没了）。
 *
 * 导出是为了单测（见 scripts/test-artifact-design-panel.mjs）：ops 的形状是**协议**，
 * 服务端白名单不认的字段名/值会整批 INVALID_OP，比 UI 错了更难查。
 */
export function opsOf(info: ArtifactSelectionInfo, draft: Draft): ArtifactDesignOp[] {
  const ops: ArtifactDesignOp[] = []
  const base = {
    ...(info.selector ? { selector: info.selector } : {}),
    ...(info.dataSrc ? { data_src: info.dataSrc } : {}),
    ...(info.tag ? { tag: info.tag } : {}),
  }
  if (info.textEditable && draft.text !== info.text) {
    ops.push({ op: 'setText', ...base, text: draft.text })
  }
  for (const prop of DESIGN_STYLE_PROPS) {
    if (isBoxProp(prop)) {
      // 原始模式：整串比较（拆不开的值只能这样改，与加 Box model 之前逐字一致）。
      if (boxMode(info, prop) === 'raw') {
        const raw = (draft.styles[prop] ?? '').trim()
        if (raw && raw !== (info.styles[prop] ?? '').trim()) {
          ops.push({ op: 'setStyle', ...base, prop, value: raw })
        }
        continue
      }
      const sides = draft.box[prop]
      const seeded = (info.styles[prop] ?? '').trim()
      // 四边都空 + 现有值也空 = "什么都没填"：不是一条要把 margin 写成 0 的改动。
      if (!seeded && !sides.some((s) => String(s ?? '').trim())) continue
      const value = boxShorthand(sides, seedSides(info, prop))
      if (value === null) continue // 这一边不是单个值：不提交（输入框已标红）
      if (!value || value === seeded) continue
      ops.push({ op: 'setStyle', ...base, prop, value })
      continue
    }
    const next = (draft.styles[prop] ?? '').trim()
    if (!next) continue
    if (next === (info.styles[prop] ?? '').trim()) continue
    ops.push({ op: 'setStyle', ...base, prop, value: next })
  }
  return ops
}

/** 批量模式里"用户真的改了"的字段（多选不发 setText：每条的文案不一样）。 */
export function changedBatchFields(
  info: ArtifactSelectionInfo,
  draft: Draft,
): { prop: string; value: string }[] {
  const out: { prop: string; value: string }[] = []
  for (const prop of BATCH_PROPS) {
    const next = (draft.styles[prop] ?? '').trim()
    if (!next) continue
    if (next === (info.styles[prop] ?? '').trim()) continue
    out.push({ prop, value: next })
  }
  return out
}

/**
 * 草稿 → ops（**多选批量**）：字段 × 目标 的笛卡尔积。
 *
 * 每条 op 都带自己的 selector + data_src（服务端按 data_src 定位，按元素分组后再
 * splice —— design_patch.go 的"一个 op 列表 = 一个事务"正好就是批量语义）。
 * 一个目标定位不到（没有 selector）就整批放弃：半批改稿比不改更糟。
 */
export function multiOpsOf(info: ArtifactSelectionInfo, draft: Draft): ArtifactDesignOp[] {
  const targets = info.targets ?? []
  const changed = changedBatchFields(info, draft)
  if (!changed.length) return []
  if (!targets.length || targets.some((tg) => !tg.selector)) return []
  const ops: ArtifactDesignOp[] = []
  for (const tg of targets) {
    for (const c of changed) {
      ops.push({
        op: 'setStyle',
        selector: tg.selector,
        ...(tg.dataSrc ? { data_src: tg.dataSrc } : {}),
        ...(tg.tag ? { tag: tg.tag } : {}),
        prop: c.prop,
        value: c.value,
      })
    }
  }
  return ops
}

/** 面板统一入口：多选走批量，单选走逐字段（单选路径与加多选之前逐字一致）。 */
export function opsFor(info: ArtifactSelectionInfo, draft: Draft): ArtifactDesignOp[] {
  return (info.count ?? 1) > 1 ? multiOpsOf(info, draft) : opsOf(info, draft)
}

/**
 * 草稿重新播种的键：**哪个选区** + **哪一版**。
 * 多选没有单一 selector，所以用 targets 拼（否则"换一组多选"会因为 selector 都是空串
 * 而被当成同一个选区，上一组的草稿会漏到新选区上）。
 */
function selectionKey(info: ArtifactSelectionInfo): string {
  if ((info.count ?? 1) > 1) {
    return `multi:${(info.targets ?? []).map((x) => x.selector).join('|')}`
  }
  return info.selector
}

/** data-src 是 `相对路径:行[:列]`（§6.6）。只拆显示/打开源码用，不改写它。 */
function sourcePartsOf(dataSrc: string): { path: string; line: number; col: number } {
  const m = /^(.*?):(\d+)(?::(\d+))?$/.exec(String(dataSrc || '').trim())
  if (!m) return { path: String(dataSrc || '').trim(), line: 0, col: 0 }
  return { path: m[1], line: Number(m[2]) || 0, col: Number(m[3]) || 0 }
}

/**
 * 只把"看起来是颜色值"的形态放进色块：`#hex` / 具名色 / 颜色函数（rgb、hsl、oklch、
 * color-mix、var …）。带分号/尖括号/url()/expression() 的一律不染 —— 不是安全问题
 * （React 走 CSSOM），而是别把一个写坏的值画成一块不存在的颜色。
 */
function safeColor(value: string): string {
  const v = String(value || '').trim()
  if (!v) return 'transparent'
  if (/[;{}<>]/.test(v) || /url\(|expression\(/i.test(v)) return 'transparent'
  if (/^(#[0-9a-f]{3,8}|var\(|[a-z][a-z0-9-]*\()/i.test(v)) return v
  if (/^[a-z]+$/i.test(v)) return v
  return 'transparent'
}

function isTransparent(value: string): boolean {
  const v = String(value || '').replace(/\s+/g, '').toLowerCase()
  return !v || v === 'transparent' || v === 'rgba(0,0,0,0)' || v === '#00000000'
}

/** `var(--color-fg)` → `--color-fg`（用于把草稿值映射回令牌色板的高亮/色块）。 */
function tokenNameOf(value: string): string {
  const m = /^var\(\s*(--[A-Za-z0-9_-]+)\s*(?:,[^)]*)?\)$/.exec(String(value || '').trim())
  return m ? m[1] : ''
}

/**
 * 色块要显示的颜色：令牌写进草稿后，宿主文档里没有那个 `--token`（它在**预览页**的
 * 作用域里），直接 `background: var(--x)` 会得到透明 —— 用读模型带来的解析值还原。
 * 解析不出来返回 ''（面板画"未知"虚线框，而不是谎报成透明）。
 */
function colorPreview(value: string, tokens: ArtifactSelectionToken[]): string {
  const raw = String(value || '').trim()
  if (!raw) return ''
  const name = tokenNameOf(raw)
  if (name) {
    const hit = tokens.find((tk) => tk.name === name)
    return hit ? hit.value : ''
  }
  return safeColor(raw)
}

// ————————————————————————— 颜色字段（S2：色块 + 令牌色板） —————————————————————————

function ColorField({
  prop,
  label,
  value,
  seed,
  tokens,
  disabled,
  mixedLabel,
  tokenLabel,
  onChange,
  onPickToken,
  onCommit,
  onKeyDown,
}: {
  prop: string
  label: string
  value: string
  seed: string
  tokens: ArtifactSelectionToken[]
  disabled: boolean
  mixedLabel: string
  tokenLabel: string
  onChange: (next: string) => void
  onPickToken: (tk: ArtifactSelectionToken) => void
  onCommit: () => void
  onKeyDown: (e: React.KeyboardEvent<HTMLInputElement>) => void
}) {
  // 色块显示的是"现在元素上是什么"：草稿为空时用读模型的值（seed），而不是留一块
  // 空白 —— 面板的第一眼要回答"这个元素现在什么颜色"。
  const effective = String(value || '').trim() || String(seed || '').trim()
  const preview = colorPreview(effective, tokens)
  const transparent = isTransparent(preview)
  // 有值但解析不出来（不是合法颜色、也不是本页定义的令牌）：虚线框，不谎报成透明。
  const unknown = !!effective && !preview
  const activeToken = tokenNameOf(value)
  return (
    <div className="adp-field">
      <span className="adp-label">{label}</span>
      <div className="adp-color">
        <span
          className={`adp-swatch${transparent ? ' transparent' : ''}${unknown ? ' unknown' : ''}`}
          style={preview && !transparent ? { background: preview } : undefined}
          aria-hidden="true"
        />
        <input
          className="adp-input mono"
          data-adp-field={prop}
          aria-label={label}
          value={value}
          disabled={disabled}
          spellCheck={false}
          placeholder={seed || mixedLabel}
          title={`${prop}: ${seed || '—'}`}
          onChange={(e) => onChange(e.target.value)}
          onBlur={onCommit}
          onKeyDown={onKeyDown}
        />
      </div>
      {tokens.length > 0 && (
        <div className="adp-tokens" role="group" aria-label={tokenLabel}>
          {tokens.map((tk) => {
            const tkTransparent = isTransparent(tk.value)
            return (
              <button
                key={tk.name}
                type="button"
                className={`adp-token${activeToken === tk.name ? ' on' : ''}${tkTransparent ? ' transparent' : ''}`}
                data-adp-token={tk.name}
                title={`${tk.name} · ${tk.value}`}
                aria-label={`${tk.name} ${tk.value}`}
                aria-pressed={activeToken === tk.name}
                disabled={disabled}
                style={tkTransparent ? undefined : { background: safeColor(tk.value) }}
                onClick={() => onPickToken(tk)}
              />
            )
          })}
        </div>
      )}
    </div>
  )
}

// ————————————————————————— 四边输入（S1） —————————————————————————

function BoxField({
  prop,
  info,
  draft,
  disabled,
  labels,
  onSides,
  onRaw,
  onCommit,
  onKeyDown,
}: {
  prop: BoxProp
  info: ArtifactSelectionInfo
  draft: Draft
  disabled: boolean
  labels: { sides: Record<BoxSide, string>; raw: string; hint: string; invalid: string }
  onSides: (sides: BoxSides) => void
  onRaw: (value: string) => void
  onCommit: () => void
  onKeyDown: (e: React.KeyboardEvent<HTMLInputElement>) => void
}) {
  const t = useT()
  const mode = boxMode(info, prop)
  const seed = seedSides(info, prop)
  const composed = mode === 'raw' ? null : boxShorthand(draft.box[prop], seed)
  if (mode === 'raw') {
    // 现有值拆不开（calc()/复杂值）：退回单框原始编辑 —— 与加 Box model 之前逐字一致，
    // 整串比较、整串写回，绝不把用户的复杂值改坏。
    return (
      <div className="adp-field" data-adp-box={prop}>
        <span className="adp-label">{t(styleLabelKey(prop))}</span>
        <input
          className="adp-input mono"
          data-adp-field={prop}
          value={draft.styles[prop] ?? ''}
          disabled={disabled}
          spellCheck={false}
          placeholder={info.styles[prop] ?? ''}
          title={`${prop}: ${info.styles[prop] ?? ''} · ${labels.raw}`}
          onChange={(e) => onRaw(e.target.value)}
          onBlur={onCommit}
          onKeyDown={onKeyDown}
        />
      </div>
    )
  }
  return (
    <div className="adp-field adp-box" data-adp-box={prop}>
      <div className="adp-box-head">
        <span className="adp-label">{t(styleLabelKey(prop))}</span>
        <span
          className={`adp-box-shorthand mono${composed === null ? ' invalid' : ''}`}
          title={composed === null ? labels.invalid : `${prop}: ${composed || '—'}`}
        >
          {composed === null ? '!' : composed || '—'}
        </span>
      </div>
      <div className="adp-box-grid">
        {BOX_SIDES.map((side, i) => (
          <label className="adp-box-cell" key={side}>
            <span className="adp-box-side" title={labels.hint}>{labels.sides[side]}</span>
            <input
              className="adp-input mono"
              data-adp-field={`${prop}-${side}`}
              value={draft.box[prop][i]}
              disabled={disabled}
              spellCheck={false}
              placeholder={seed[i] || '0'}
              title={`${prop}-${side}: ${seed[i] || '0'}`}
              onChange={(e) => {
                const next = [...draft.box[prop]] as BoxSides
                next[i] = e.target.value
                onSides(next)
              }}
              onBlur={onCommit}
              onKeyDown={onKeyDown}
            />
          </label>
        ))}
      </div>
    </div>
  )
}

export function ArtifactDesignPanel({ srcPath }: { srcPath: string }) {
  const t = useT()
  const design = useAppStore((s) => s.artifactDesign[srcPath])
  const info = useAppStore((s) => s.artifactSelectionInfo[srcPath])
  const busy = useAppStore((s) => s.artifactDesignBusy[srcPath] === true)
  const history = useAppStore((s) => s.artifactDesignHistory[srcPath])
  const chips = useAppStore((s) => s.artifactChips)
  const viewVersion = useAppStore((s) => s.artifactViewMeta[srcPath]?.version ?? 0)
  const refresh = useAppStore((s) => s.refreshDesignSelection)
  const applyOps = useAppStore((s) => s.applyArtifactDesignOps)
  const undo = useAppStore((s) => s.undoArtifactDesign)
  const redo = useAppStore((s) => s.redoArtifactDesign)
  const focusReq = useAppStore((s) => s.artifactDesignFocus[srcPath])
  const openFile = useAppStore((s) => s.openFile)
  const workspace = useAppStore((s) => s.workspace)
  const showToast = useAppStore((s) => s.showToast)

  const designOn = !!design && (design.wanted || design.enabled)
  // chip 的"内容签名"：用户每选一次（或 rebase 一次）都要重读页面的 selectionInfo。
  // 不用 chip 的 identity 判，因为它每次都是新数组；也不只看 length（换元素时长度不变）。
  const chipsSig = useMemo(() => chips.map((c) => `${c.key}@${c.version ?? 0}`).join('|'), [chips])

  useEffect(() => {
    if (!srcPath || !designOn) return
    void refresh(srcPath)
  }, [srcPath, designOn, chipsSig, viewVersion, refresh])

  const [draft, setDraft] = useState<Draft>({ text: '', styles: {}, box: { margin: ['', '', '', ''], padding: ['', '', '', ''] } })
  const [collapsed, setCollapsed] = useState(false)
  const rootRef = useRef<HTMLDivElement>(null)
  // 上一次已经提交过的 op 签名：Enter 应用后紧接着失焦会再走一次 commit，而那时
  // info 还是旧的（新版本还没重载完），buildOps 会算出同一批 op —— 不拦就会白发一次
  // 请求（并弹一句"内容没有变化"的 toast）。必须放在任何 early return 之前（hooks 顺序）。
  const lastSentRef = useRef('')
  // 重新播种的判据：**哪个选区**（selector / 多选的 targets）+ **哪一版**。同一选区同一
  // 版内用户打字不能被一次无关的 selectionInfo 刷新清掉；换了选区/版本才该覆盖草稿。
  const seedKey = info ? `${selectionKey(info)}@${info.version}` : ''
  const seededRef = useRef('')
  useEffect(() => {
    if (!info) {
      seededRef.current = ''
      return
    }
    if (seededRef.current === seedKey) return
    seededRef.current = seedKey
    // 新选区/新版本 = 上一轮提交的签名失效：否则用户改回同一个值再改一次会被
    // `lastSentRef` 当成重复请求吞掉。
    lastSentRef.current = ''
    setDraft(draftOf(info))
  }, [info, seedKey])

  // 右键菜单「改文案 / 改颜色 / 改字号」：滚进视野并聚焦对应输入框。
  // 用 data-adp-field 查询而不是给每个字段建 ref：字段是数据驱动的，加一条样式
  // 不需要再改一次聚焦表。nonce 让"同一项点两次"也能重新选中。
  useEffect(() => {
    if (!focusReq) return
    setCollapsed(false)
    const root = rootRef.current
    if (!root) return
    const el = root.querySelector(`[data-adp-field="${focusReq.field}"]`) as HTMLInputElement | HTMLTextAreaElement | null
    if (!el) return
    el.focus()
    if (typeof el.select === 'function') el.select()
  }, [focusReq])

  // 草稿是不是**为当前这份读模型**播种的：换选区/换版本的那一帧里 info 已经变了、草稿
  // 还是上一份（播种在 effect 里，晚一帧）。用旧草稿去算 pending 会算出假改动 ——
  // 状态条闪一下"1 项未保存"、画板切换器被无故禁用，都是这一帧造成的。
  const seededForCurrent = !!info && seededRef.current === seedKey
  // 未应用的草稿项数发布给 store（D3-A Slice 6a）：工具条上的画板切换读它来禁用切换。
  // 切画板 = 导航预览页 → 选区重新播种 → 草稿被覆盖；挡住那一次点击比静默吞掉输入好。
  // 卸载/收起时归零（否则这条 srcPath 会永远显示"有未保存改动"，切换器再也点不动）。
  const pendingCount = designOn && seededForCurrent ? opsFor(info, draft).length : 0
  const setDesignDirty = useAppStore((s) => s.setArtifactDesignDirty)
  useEffect(() => {
    setDesignDirty(srcPath, pendingCount)
    return () => setDesignDirty(srcPath, 0)
  }, [srcPath, pendingCount, setDesignDirty])

  // 面板的可见性只看页面自己的选区（纪律 3）。设计模式没开 / 没有可编辑选区 → 不渲染。
  if (!designOn || !info) return null

  const art = artifactIdOfSrc(srcPath)
  const pinned = !!art?.version && art.version > 0
  const source = sourcePartsOf(info.dataSrc)
  // 钉住标签也能改（bridge 会判 base_version 是否还是 latest），但改完这条标签会切到
  // 新版本 —— 面板上说明这一点，免得用户以为"改完还在看旧版"。
  const canEdit = info.editable && !busy
  const undoDepth = history?.undo?.length ?? 0
  const redoDepth = history?.redo?.length ?? 0
  const tokens = info.tokens ?? []
  const multi = (info.count ?? 1) > 1
  const targets: ArtifactSelectionTarget[] = info.targets ?? []

  const pending = seededForCurrent ? opsFor(info, draft) : []
  const dirty = pending.length > 0
  // 状态条上的"n 项"是**字段**数：批量时 3 个字段 × 8 个元素 = 24 条 op，显示 24 会
  // 让用户以为要提交 24 次改动。
  const pendingFields = multi
    ? (seededForCurrent ? changedBatchFields(info, draft).length : 0)
    : pending.length

  /**
   * 提交一批 ops。传 next 而不是读 draft：令牌色板是"点一下就应用"，setDraft 还没
   * 落地时读 draft 会拿到旧值（等于点了没反应）。
   */
  const commitOps = async (next: Draft) => {
    if (!canEdit) return
    const ops = opsFor(info, next)
    if (!ops.length) return
    const sig = JSON.stringify(ops)
    if (sig === lastSentRef.current) return
    lastSentRef.current = sig
    const r = await applyOps(srcPath, ops)
    // 失败：页面已经被 store 还原了，草稿也要跟着回去（否则面板显示的是一个
    // 并不存在的状态，用户再点一次还会发同样的 op）。同时放开签名闸，允许重试。
    if (!r.ok && info) {
      lastSentRef.current = ''
      setDraft(draftOf(info))
    }
  }
  const commit = () => commitOps(draft)

  const onTextKey = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    // 多行字段：Enter 是换行，Cmd/Ctrl+Enter 才是"应用"（与单行字段的 Enter 对齐）。
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
      e.preventDefault()
      void commit()
    }
  }

  const onStyleKey = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.nativeEvent.isComposing || e.keyCode === 229) return // 输入法上屏不算回车
    if (e.key === 'Enter') {
      e.preventDefault()
      void commit()
    }
  }

  const setStyle = (prop: string, value: string) =>
    setDraft((d) => ({ ...d, styles: { ...d.styles, [prop]: value } }))

  const setBox = (prop: BoxProp, sides: BoxSides) =>
    setDraft((d) => ({ ...d, box: { ...d.box, [prop]: sides } }))

  /** 令牌点选：写入 `var(--name)` 并**立刻**提交（点一下就该看到结果）。 */
  const pickToken = (prop: string, tk: ArtifactSelectionToken) => {
    const next: Draft = { ...draft, styles: { ...draft.styles, [prop]: `var(${tk.name})` } }
    setDraft(next)
    void commitOps(next)
  }

  // 字号步进：只处理 `数字 + 可选单位`；`calc()`/`clamp()` 这类复杂值原样保留，
  // 不硬拆（拆错会把用户的 CSS 改坏）。草稿为空时从**现值**起步（多选时现值可能是
  // "混合"，那就从 16px 起步），否则 +/- 在没有草稿时是个死按钮。
  const stepFont = (delta: number) => {
    const raw =
      String(draft.styles['font-size'] ?? '').trim() ||
      String(info.styles['font-size'] ?? '').trim() ||
      '16px'
    const m = /^(-?\d+(?:\.\d+)?)\s*(px|rem|em|%)?$/.exec(raw)
    if (!m) return
    const unit = m[2] || 'px'
    const next = Math.max(0, Math.min(240, Number(m[1]) + delta))
    setStyle('font-size', `${Number(next.toFixed(2))}${unit}`)
  }

  const copySelector = async () => {
    // 多选没有单一选择器：复制的是目标清单（一行一个），仍然能贴到聊天/编辑器里。
    const text = multi ? targets.map((x) => x.selector).join('\n') : info.selector
    if (!text) {
      showToast(t('artifacts.design.context.noSelector'), 'error')
      return
    }
    const ok = await copyText(text)
    showToast(
      ok
        ? t('artifacts.design.context.selectorCopied').replace('{selector}', multi ? `${targets.length}` : text)
        : t('artifacts.design.context.copyFailed'),
      ok ? 'ok' : 'error',
    )
  }

  const openSource = () => {
    const ws = String(workspace ?? '').replace(/\\/g, '/').replace(/\/$/, '')
    if (!source.path || !ws) {
      showToast(t('artifacts.design.context.noSource'), 'error')
      return
    }
    const abs = source.path.startsWith('/') ? source.path : `${ws}/${source.path}`
    openFile(abs, undefined, 'source', source.line || undefined)
  }

  const sourceLabel = source.path || t('artifacts.design.panel.sourceMissing')
  const sourcePos = source.line ? `:${source.line}${source.col ? `:${source.col}` : ''}` : ''

  const boxLabels = {
    sides: {
      top: t('artifacts.design.panel.sides.top'),
      right: t('artifacts.design.panel.sides.right'),
      bottom: t('artifacts.design.panel.sides.bottom'),
      left: t('artifacts.design.panel.sides.left'),
    } as Record<BoxSide, string>,
    raw: t('artifacts.design.panel.boxRaw'),
    hint: t('artifacts.design.panel.boxHint'),
    invalid: t('artifacts.design.panel.boxInvalid'),
  }

  return (
    <div
      ref={rootRef}
      className={`art-design-panel${collapsed ? ' collapsed' : ''}${busy ? ' busy' : ''}${multi ? ' multi' : ''}`}
      role="region"
      aria-label={t('artifacts.design.panel.title')}
      data-adp-multi={multi ? targets.length : undefined}
    >
      <div className="adp-head">
        <div className="adp-id">
          <span className="adp-glyph" aria-hidden="true">&lt;/&gt;</span>
          <div className="adp-id-body">
            <div className="adp-id-line">
              {multi ? (
                <span className="adp-multi-tag">{t('artifacts.design.panel.multi').replace('{n}', String(targets.length))}</span>
              ) : (
                <span className="adp-tag mono">{info.tag}</span>
              )}
              <span
                className="adp-selector mono"
                title={multi ? targets.map((x) => x.selector).join('\n') : info.selector}
              >
                {multi ? targets.map((x) => x.tag).join(' + ') || '—' : info.selector || '—'}
              </span>
              <span className="adp-ver mono">v{info.version}</span>
            </div>
            <button
              type="button"
              className={`adp-source${source.path ? '' : ' missing'}`}
              title={source.path ? t('artifacts.design.panel.openSource') : t('artifacts.design.panel.noSource')}
              disabled={!source.path}
              onClick={openSource}
            >
              <span className="adp-source-dot" aria-hidden="true" />
              <span className="adp-source-path mono">{sourceLabel}</span>
              {sourcePos && <span className="adp-source-pos mono">{sourcePos}</span>}
            </button>
          </div>
        </div>
        <div className="adp-head-actions">
          <button type="button" className="adp-icon-btn" title={t('artifacts.design.panel.copySelector')} aria-label={t('artifacts.design.panel.copySelector')} onClick={() => void copySelector()}>
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><rect x="5" y="5" width="8" height="8" rx="1.6" fill="none" stroke="currentColor" strokeWidth="1.2" /><path d="M11 5V3.6A1.6 1.6 0 0 0 9.4 2H3.6A1.6 1.6 0 0 0 2 3.6v5.8A1.6 1.6 0 0 0 3.6 11H5" fill="none" stroke="currentColor" strokeWidth="1.2" /></svg>
          </button>
          <button type="button" className="adp-icon-btn" title={t('artifacts.design.panel.openSource')} aria-label={t('artifacts.design.panel.openSource')} disabled={!source.path} onClick={openSource}>
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M6 4 2.8 8 6 12M10 4l3.2 4L10 12" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" strokeLinejoin="round" /></svg>
          </button>
          <span className="adp-vline" aria-hidden="true" />
          <button type="button" className="adp-icon-btn" title={t('artifacts.design.panel.undoTitle')} aria-label={t('artifacts.design.panel.undo')} data-adp-action="undo" disabled={!undoDepth || busy} onClick={() => void undo(srcPath)}>
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M5.5 3.5 2.8 6.2l2.7 2.7" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" strokeLinejoin="round" /><path d="M2.9 6.2h5.3a4 4 0 0 1 0 8H6" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" /></svg>
            {undoDepth > 0 && <span className="adp-count">{undoDepth}</span>}
          </button>
          <button type="button" className="adp-icon-btn" title={t('artifacts.design.panel.redoTitle')} aria-label={t('artifacts.design.panel.redo')} data-adp-action="redo" disabled={!redoDepth || busy} onClick={() => void redo(srcPath)}>
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="m10.5 3.5 2.7 2.7-2.7 2.7" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" strokeLinejoin="round" /><path d="M13.1 6.2H7.8a4 4 0 0 0 0 8H10" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" /></svg>
            {redoDepth > 0 && <span className="adp-count">{redoDepth}</span>}
          </button>
          <span className="adp-vline" aria-hidden="true" />
          <button
            type="button"
            className={`adp-icon-btn adp-collapse${collapsed ? ' is-collapsed' : ''}`}
            title={collapsed ? t('artifacts.design.panel.expand') : t('artifacts.design.panel.collapse')}
            aria-label={collapsed ? t('artifacts.design.panel.expand') : t('artifacts.design.panel.collapse')}
            aria-expanded={!collapsed}
            onClick={() => setCollapsed((v) => !v)}
          >
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="m4 6 4 4 4-4" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" /></svg>
          </button>
        </div>
      </div>

      {!collapsed && (
        <>
          {(!info.editable || pinned) && (
            <div className={`adp-note${!info.editable ? ' warn' : ''}`}>
              <span className="adp-note-dot" aria-hidden="true" />
              {!info.editable
                ? t('artifacts.design.panel.noSource')
                : t('artifacts.design.panel.pinned').replace('{v}', String(art?.version ?? 0))}
            </div>
          )}

          {multi ? (
            // ——— S3 批量模式：只有能批量的字段，没有文案框（每条的文案不一样）———
            <div className="adp-body">
              <section className="adp-card adp-card-batch">
                <header className="adp-card-head">
                  <span>{t('artifacts.design.panel.multiBatch')}</span>
                  <span className="adp-card-meta mono">{t('artifacts.design.panel.multi').replace('{n}', String(targets.length))}</span>
                </header>
                <div className="adp-batch-grid">
                  <label className="adp-field">
                    <span className="adp-label">{t(styleLabelKey('font-size'))}</span>
                    <div className="adp-stepper">
                      <button type="button" className="adp-step" disabled={!canEdit} aria-label="−" onClick={() => stepFont(-1)}>−</button>
                      <input
                        className="adp-input mono"
                        data-adp-field="font-size"
                        value={draft.styles['font-size'] ?? ''}
                        disabled={!canEdit}
                        spellCheck={false}
                        placeholder={info.styles['font-size'] ?? t('artifacts.design.panel.mixed')}
                        title={`font-size: ${info.styles['font-size'] ?? t('artifacts.design.panel.mixed')}`}
                        onChange={(e) => setStyle('font-size', e.target.value)}
                        onBlur={() => void commit()}
                        onKeyDown={onStyleKey}
                      />
                      <button type="button" className="adp-step" disabled={!canEdit} aria-label="+" onClick={() => stepFont(1)}>+</button>
                    </div>
                  </label>
                  <ColorField
                    prop="color"
                    label={t(styleLabelKey('color'))}
                    value={draft.styles.color ?? ''}
                    seed={info.styles.color ?? ''}
                    tokens={tokens}
                    disabled={!canEdit}
                    mixedLabel={t('artifacts.design.panel.mixed')}
                    tokenLabel={t('artifacts.design.panel.tokens')}
                    onChange={(v) => setStyle('color', v)}
                    onPickToken={(tk) => pickToken('color', tk)}
                    onCommit={() => void commit()}
                    onKeyDown={onStyleKey}
                  />
                  <ColorField
                    prop="background-color"
                    label={t(styleLabelKey('background-color'))}
                    value={draft.styles['background-color'] ?? ''}
                    seed={info.styles['background-color'] ?? ''}
                    tokens={tokens}
                    disabled={!canEdit}
                    mixedLabel={t('artifacts.design.panel.mixed')}
                    tokenLabel={t('artifacts.design.panel.tokens')}
                    onChange={(v) => setStyle('background-color', v)}
                    onPickToken={(tk) => pickToken('background-color', tk)}
                    onCommit={() => void commit()}
                    onKeyDown={onStyleKey}
                  />
                </div>
                <div className="adp-card-foot">
                  <span>{t('artifacts.design.panel.multiHint')}</span>
                  <span className="adp-card-meta mono">{t('artifacts.design.panel.multiNoText')}</span>
                </div>
              </section>

              <section className="adp-card adp-card-targets">
                <header className="adp-card-head">
                  <span>{t('artifacts.design.panel.multiTargets')}</span>
                  <span className="adp-card-meta mono">{targets.length}</span>
                </header>
                <ul className="adp-multi-list">
                  {targets.map((tg, i) => (
                    <li
                      key={`${tg.selector}-${i}`}
                      className={`adp-multi-chip${tg.editable ? '' : ' missing'}`}
                      title={tg.selector}
                    >
                      <span className="mono">{tg.tag}</span>
                      <span className="adp-multi-chip-sel mono">{tg.selector}</span>
                    </li>
                  ))}
                </ul>
              </section>
            </div>
          ) : (
            <div className="adp-body">
              <section className="adp-card adp-card-content">
                <header className="adp-card-head">
                  <span>{t('artifacts.design.panel.content')}</span>
                  <span className="adp-card-meta mono">{t('artifacts.design.panel.chars').replace('{n}', String(draft.text.length))}</span>
                </header>
                <textarea
                  className="adp-textarea mono"
                  data-adp-field="text"
                  rows={3}
                  value={draft.text}
                  disabled={!canEdit || !info.textEditable}
                  title={info.textEditable ? t('artifacts.design.panel.hint') : t('artifacts.design.panel.textLocked')}
                  onChange={(e) => setDraft((d) => ({ ...d, text: e.target.value }))}
                  onBlur={() => void commit()}
                  onKeyDown={onTextKey}
                />
                <div className="adp-card-foot">
                  <span>{info.textEditable ? t('artifacts.design.panel.autoSave') : t('artifacts.design.panel.textLocked')}</span>
                  <kbd>⌘↵</kbd>
                </div>
              </section>

              <section className="adp-card">
                <header className="adp-card-head">
                  <span>{t('artifacts.design.panel.type')}</span>
                  <span className="adp-card-meta mono">type</span>
                </header>
                <label className="adp-field">
                  <span className="adp-label">{t(styleLabelKey('font-size'))}</span>
                  <div className="adp-stepper">
                    <button type="button" className="adp-step" disabled={!canEdit} aria-label="−" onClick={() => stepFont(-1)}>−</button>
                    <input
                      className="adp-input mono"
                      data-adp-field="font-size"
                      value={draft.styles['font-size'] ?? ''}
                      disabled={!canEdit}
                      spellCheck={false}
                      placeholder={info.styles['font-size'] ?? ''}
                      title={`font-size: ${info.styles['font-size'] ?? ''}`}
                      onChange={(e) => setStyle('font-size', e.target.value)}
                      onBlur={() => void commit()}
                      onKeyDown={onStyleKey}
                    />
                    <button type="button" className="adp-step" disabled={!canEdit} aria-label="+" onClick={() => stepFont(1)}>+</button>
                  </div>
                </label>
                <ColorField
                  prop="color"
                  label={t(styleLabelKey('color'))}
                  value={draft.styles.color ?? ''}
                  seed={info.styles.color ?? ''}
                  tokens={tokens}
                  disabled={!canEdit}
                  mixedLabel=""
                  tokenLabel={t('artifacts.design.panel.tokens')}
                  onChange={(v) => setStyle('color', v)}
                  onPickToken={(tk) => pickToken('color', tk)}
                  onCommit={() => void commit()}
                  onKeyDown={onStyleKey}
                />
              </section>

              <section className="adp-card">
                <header className="adp-card-head">
                  <span>{t('artifacts.design.panel.spacing')}</span>
                  <span className="adp-card-meta mono">box</span>
                </header>
                <ColorField
                  prop="background-color"
                  label={t(styleLabelKey('background-color'))}
                  value={draft.styles['background-color'] ?? ''}
                  seed={info.styles['background-color'] ?? ''}
                  tokens={tokens}
                  disabled={!canEdit}
                  mixedLabel=""
                  tokenLabel={t('artifacts.design.panel.tokens')}
                  onChange={(v) => setStyle('background-color', v)}
                  onPickToken={(tk) => pickToken('background-color', tk)}
                  onCommit={() => void commit()}
                  onKeyDown={onStyleKey}
                />
                <BoxField
                  prop="margin"
                  info={info}
                  draft={draft}
                  disabled={!canEdit}
                  labels={boxLabels}
                  onSides={(sides) => setBox('margin', sides)}
                  onRaw={(v) => setStyle('margin', v)}
                  onCommit={() => void commit()}
                  onKeyDown={onStyleKey}
                />
                <BoxField
                  prop="padding"
                  info={info}
                  draft={draft}
                  disabled={!canEdit}
                  labels={boxLabels}
                  onSides={(sides) => setBox('padding', sides)}
                  onRaw={(v) => setStyle('padding', v)}
                  onCommit={() => void commit()}
                  onKeyDown={onStyleKey}
                />
              </section>
            </div>
          )}

          <footer className="adp-foot">
            <span className={`adp-status${dirty ? ' dirty' : ''}`}>
              <span className="adp-status-dot" aria-hidden="true" />
              {dirty ? t('artifacts.design.panel.dirty').replace('{n}', String(pendingFields)) : t('artifacts.design.panel.clean')}
            </span>
            <button type="button" className="adp-apply" disabled={!dirty || !canEdit} onClick={() => void commit()}>
              {busy ? <span className="adp-spinner" aria-hidden="true" /> : null}
              {t('artifacts.design.panel.apply')}
            </button>
          </footer>
        </>
      )}
    </div>
  )
}
