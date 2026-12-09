// blockSpec.ts —— UI 积木（块树）v1 的**唯一**规范化 / 校验 / 实例 id 派生入口。
//
// 规范：docs/agentic-ui/40-blocks.md §2（元组编码）、§4（组合规则）、§5（前缀缓存）、
//       §8（降级）。实现：S1 = 9 个只读原语（Card/Row/Column/Text/Heading/Badge/Divider/
//       KeyValue/Alert），没有交互、没有预设、没有 Table。
//
// 为什么和 `tools/render_ui/spec.go` 长得一模一样（逐条对齐，不是巧合）：
//   · 同一条声明有两个消费者 —— Go 侧在**工具调用时**校验（模型当轮拿到可教错误），TS 侧在
//     **渲染时**再校验（旧消息、别处来的树、registry 漂移）。两套校验器漂移一次的表现是
//     「工具收了、组件画不出来」或「前端能画、模型被拒」，用户看到的就是一块空白。
//   · 防漂移的唯一手段是**两端读同一批文件**：仓库根 `testdata/blocks/*.json`，Go 侧
//     `go test ./tools/render_ui/`、TS 侧 `npm run test:block-spec`。谁放宽谁红。
//   · 错误码是**协议**（前端按码分流），不是实现细节：`BLOCK_ERROR_CODES` 与 Go 的 `Code*`
//     常量逐字一致。
//
// 纪律：
//   1. **元组不是对象**：`[type, props?, ...children]`；字符串子节点 = 该块的正文。对象形态
//      `{"$":type,...}` 只为旧消息回放（新输出只认元组）。
//   2. **规范化是宽松的**：`[type]`、`[type,null,...]`、`[type, 子节点,...]`（省掉 props 槽）
//      都能纠 —— 模型最常犯的就是这三类，纠错不该让模型重写整棵树。
//   3. **校验是严格的**：未知类型/未知 prop/样式字段/子类型不符一律报错，绝不静默丢弃
//      （丢了等于替模型改它想说的话）。
//   4. **渲染是宽容的**（§8）：未知类型 → `<details>` + chip；props 非法 → fallback 文本；
//      只有结构坏了（形状/环/超深/超限）才整块降级成代码块。
//   5. 上限：整树 ≤8 KB（规范化 JSON 的 UTF-8 字节）、节点 ≤40、深度 ≤4（根 = 1 层）。
//
// 本模块零 React / 零 store / 零 DOM 依赖（只用 TextEncoder），可被 `node --test` 直接跑。

// ─────────────────────────── 常量与词表 ───────────────────────────

/** 整树规范化 JSON 的字节上限（§4 第二条，沿用既有声明上限）。 */
export const BLOCK_MAX_BYTES = 8192
/** 块节点数上限（字符串正文不算节点）。 */
export const BLOCK_MAX_NODES = 40
/** 深度上限（根节点算第 1 层）。 */
export const BLOCK_MAX_DEPTH = 4
/** KeyValue 的行数上限（吃数据的叶子要短：它的收益来自「一行一条」，不是表格）。 */
export const BLOCK_KEYVALUE_MAX_ITEMS = 12

/** 错误码闭集（与 `tools/render_ui/spec.go` 的 Code* 常量逐字一致）。 */
export const BLOCK_ERROR_CODES = [
  'bad_shape',
  'too_large',
  'unknown_type',
  'props_invalid',
  'children_invalid',
  'cycle',
  'too_deep',
  'too_many_nodes',
] as const
export type BlockErrorCode = (typeof BLOCK_ERROR_CODES)[number]

/** 子节点策略（§4 第一条：容器声明可放的子类型）。 */
export type ChildrenPolicy = 'any' | 'text' | 'none'

export interface BlockPropDef {
  name: string
  kind: 'string' | 'enum' | 'int_enum' | 'keyvalue'
  values?: readonly string[]
  ints?: readonly number[]
  required?: boolean
}

export interface BlockTypeDef {
  name: string
  children: ChildrenPolicy
  props: readonly BlockPropDef[]
}

const GAPS = ['s', 'm', 'l'] as const

/**
 * S1 的 9 个只读原语。**顺序即错误信息里的顺序**（Go 侧同一张表、同一顺序）。
 *
 * 不在这里的东西（别顺手加）：`Table/List/Code/Image`（S2）、`Button/Input/…`（S3）、
 * `Tabs/Tab`（S2 的容器）。它们出现在模型输出里就是 `unknown_type` —— 那是最诚实的行为。
 */
export const BLOCK_TYPES: readonly BlockTypeDef[] = [
  { name: 'Card', children: 'any', props: [{ name: 'title', kind: 'string' }, { name: 'subtitle', kind: 'string' }, { name: 'gap', kind: 'enum', values: GAPS }] },
  { name: 'Row', children: 'any', props: [{ name: 'gap', kind: 'enum', values: GAPS }] },
  { name: 'Column', children: 'any', props: [{ name: 'gap', kind: 'enum', values: GAPS }] },
  { name: 'Text', children: 'text', props: [] },
  { name: 'Heading', children: 'text', props: [{ name: 'level', kind: 'int_enum', ints: [2, 3, 4] }] },
  { name: 'Badge', children: 'text', props: [{ name: 'tone', kind: 'enum', values: ['neutral', 'accent', 'success', 'warning', 'danger'] }] },
  { name: 'Divider', children: 'none', props: [] },
  { name: 'KeyValue', children: 'none', props: [{ name: 'items', kind: 'keyvalue', required: true }] },
  { name: 'Alert', children: 'text', props: [{ name: 'level', kind: 'enum', values: ['info', 'warn', 'error'] }, { name: 'title', kind: 'string' }] },
]

export const BLOCK_TYPE_NAMES: readonly string[] = BLOCK_TYPES.map((t) => t.name)

export function blockTypeDef(name: string): BlockTypeDef | undefined {
  return BLOCK_TYPES.find((t) => t.name === name)
}

/** 该类型的正确签名（错误回教只返**这一个**类型，§6 的错误回教层）。 */
export function blockSignature(name: string): string {
  const def = blockTypeDef(name)
  if (!def) return `${name}（S1 没有这个类型）`
  if (!def.props.length) return `${def.name} {}`
  const parts = def.props.map((p) => {
    const v =
      p.kind === 'enum'
        ? (p.values ?? []).join('|')
        : p.kind === 'int_enum'
          ? (p.ints ?? []).join('|')
          : p.kind === 'keyvalue'
            ? '[[label,value]]'
            : 'string'
    return `${p.name}${p.required ? '' : '?'}: ${v}`
  })
  return `${def.name} { ${parts.join(', ')} }`
}

// ─────────────────────────── 形状与结果类型 ───────────────────────────

/** 规范化后的块节点（未知字段已丢弃？不：未知 prop 是**错误**，不是丢弃 —— 见校验）。 */
export interface BlockNode {
  type: string
  props: Record<string, unknown>
  children: (BlockNode | string)[]
}

export interface BlockStats {
  nodes: number
  /** 出现过的类型（首次出现顺序，去重）—— 面板头那一行用。 */
  types: string[]
}

export type BlockFailure = { ok: false; code: BlockErrorCode; message: string }
export type BlockResult = BlockFailure | { ok: true; nodes: BlockNode[]; stats: BlockStats }
export type RenderUiArgsResult =
  | BlockFailure
  | { ok: true; version: 1; blocks: BlockNode[]; stats: BlockStats }

const fail = (code: BlockErrorCode, message: string): BlockFailure => ({ ok: false, code, message })

const isPlainObject = (v: unknown): v is Record<string, unknown> =>
  typeof v === 'object' && v !== null && !Array.isArray(v)

const utf8Length = (s: string): number => new TextEncoder().encode(s).length

// ─────────────────────────── 规范化 JSON（字节口径） ───────────────────────────

/**
 * 键排序 + 无空白的规范化 JSON。**字节口径的唯一实现**（Go 侧 `canonicalJSON` 同口径）：
 * 8 KB 上限与 `deriveBlockTreeId` 的种子都吃它。
 *
 * 为什么不直接 `JSON.stringify`：对象键序在两端不同（Go 排好序、TS 保留插入序），同一份
 * 输入会算出两个字节数、两个 id。返回 `null` = 环或超深（交给逐节点校验报 cycle/too_deep）。
 */
export function canonicalJson(value: unknown): string | null {
  const out: string[] = []
  return writeCanonical(value, 0, new Set<object>(), out) ? out.join('') : null
}

/**
 * 字符串字面量（`canonicalJson` 的唯一出口）。
 *
 * 为什么要包一层 `JSON.stringify`：**JSON 规范允许原样出现 U+2028/U+2029**（行分隔符/
 * 段分隔符），`JSON.stringify` 也确实原样输出 —— 但 Go 的 `encoding/json` **总是**转义
 * 它们（`\u2028`）。同一段正文于是在两端差 3 字节/字符，8 KB 上限的判定会分叉：Go 拒绝、
 * TS 接受（2026-12 复核 S3）。规范形态选「转义」（与 JSON-in-JS 的常识、与 Go 一致），
 * 两端由此逐字节相同；fixture `testdata/blocks/240-u2028-byte-parity.json` 钉住这条。
 */
const quoteJson = (s: string): string =>
  JSON.stringify(s).replace(/[\u2028\u2029]/g, (c) => (c === '\u2028' ? '\\u2028' : '\\u2029'))

function writeCanonical(v: unknown, depth: number, path: Set<object>, out: string[]): boolean {
  if (depth > BLOCK_MAX_DEPTH + 2) return false
  if (Array.isArray(v)) {
    if (path.has(v)) return false
    path.add(v)
    out.push('[')
    for (let i = 0; i < v.length; i++) {
      if (i) out.push(',')
      if (!writeCanonical(v[i], depth + 1, path, out)) return false
    }
    out.push(']')
    path.delete(v)
    return true
  }
  if (isPlainObject(v)) {
    if (path.has(v)) return false
    path.add(v)
    out.push('{')
    const keys = Object.keys(v).sort()
    for (let i = 0; i < keys.length; i++) {
      if (i) out.push(',')
      out.push(quoteJson(keys[i]), ':')
      if (!writeCanonical(v[keys[i]], depth + 1, path, out)) return false
    }
    out.push('}')
    path.delete(v)
    return true
  }
  if (typeof v === 'string') {
    out.push(quoteJson(v))
    return true
  }
  const s = JSON.stringify(v)
  if (s === undefined) return false // undefined/函数：不是 JSON 值，按结构错误处理
  out.push(s)
  return true
}

// ─────────────────────────── 校验（严格 / 宽容同一条路径） ───────────────────────────

interface WalkState {
  nodes: number
  types: string[]
  strict: boolean
  path: Set<object>
}

/**
 * 校验一份 `render_ui` 入参（`{version, blocks}`）。
 *
 * 校验顺序固定（Go 侧逐条照抄，否则同一份输入在两端会报不同的码）：
 * blocks 数组 → 字节上限 → 逐节点：节点数 → 深度 → 环 → 形状 → 类型 → props → 子节点。
 */
export function validateRenderUiArgs(raw: unknown): RenderUiArgsResult {
  if (!isPlainObject(raw)) {
    return fail('bad_shape', 'render_ui 入参必须是 {"version":1,"blocks":[…]}')
  }
  const version = raw.version
  if (version !== 1) {
    return fail('bad_shape', `version 只能是 1（收到 ${JSON.stringify(version) ?? '缺失'}）；协议没有其他版本`)
  }
  const r = normalizeBlockTree(raw.blocks, { strict: true })
  if (!r.ok) return r
  return { ok: true, version: 1, blocks: r.nodes, stats: r.stats }
}

/** 只校验 blocks 数组（渲染路径用：宽容模式，未知类型/props 非法留给逐块降级）。 */
export function normalizeBlockTree(raw: unknown, opts: { strict?: boolean } = {}): BlockResult {
  if (!Array.isArray(raw)) {
    return fail('bad_shape', `blocks 必须是数组（收到 ${kindOf(raw)}）；形状：["Card",{...},["Text",{},"正文"]]`)
  }
  // 空树是**形状错误**，不是「画成了 0 块」（2026-12 复核 S2）：过去两端都接受 []，
  // 工具回 "rendered 0 blocks []"、渲染层 `return null` —— 模型以为画了，屏幕上空无一物。
  if (raw.length === 0) {
    return fail('bad_shape', 'blocks 至少要有 1 个块（收到空数组）；一次 render_ui 画一块界面，没有内容就别调用')
  }
  const canon = canonicalJson(raw)
  if (canon !== null && utf8Length(canon) > BLOCK_MAX_BYTES) {
    return fail('too_large', `整树 ${utf8Length(canon)} 字节 > ${BLOCK_MAX_BYTES}；拆成多张卡片、或把长正文换成一句话摘要`)
  }
  const state: WalkState = { nodes: 0, types: [], strict: opts.strict === true, path: new Set() }
  const nodes: BlockNode[] = []
  for (const item of raw) {
    const r = walkNode(item, 1, state)
    if (!r.ok) return r
    nodes.push(r.node)
  }
  return { ok: true, nodes, stats: { nodes: state.nodes, types: state.types } }
}

type NodeResult = BlockFailure | { ok: true; node: BlockNode }

function walkNode(raw: unknown, depth: number, st: WalkState): NodeResult {
  st.nodes++
  if (st.nodes > BLOCK_MAX_NODES) {
    return fail('too_many_nodes', `块节点 ${st.nodes} 个 > ${BLOCK_MAX_NODES}；把并列内容合并成一条 KeyValue，或拆成两次 render_ui`)
  }
  if (depth > BLOCK_MAX_DEPTH) {
    return fail('too_deep', `深度 ${depth} > ${BLOCK_MAX_DEPTH}；拆掉一层包装（Card 里直接放内容，不必再套 Column）`)
  }
  if (typeof raw === 'object' && raw !== null) {
    if (st.path.has(raw)) {
      return fail('cycle', '块树里有自引用（一个块直接或间接包含自己）—— JSON 写不出环，检查是不是把同一个数组对象塞进了自己的子节点')
    }
    st.path.add(raw)
    try {
      return walkNodeInner(raw, depth, st)
    } finally {
      st.path.delete(raw)
    }
  }
  return walkNodeInner(raw, depth, st)
}

function walkNodeInner(raw: unknown, depth: number, st: WalkState): NodeResult {
  const parsed = parseNode(raw)
  if (!parsed.ok) return parsed
  const { type, props, children } = parsed
  const def = blockTypeDef(type)
  if (!def) {
    if (st.strict) {
      return fail(
        'unknown_type',
        `未知类型 ${type}；S1 只有 ${BLOCK_TYPE_NAMES.join(' ')}（Tabs/Tab、Table/List/Code/Image 与 Button/Input 等分别在 S2/S3）`,
      )
    }
  } else {
    if (!st.types.includes(type)) st.types.push(type)
    if (st.strict) {
      const perr = validateBlockProps(def, props)
      if (perr) return perr
    }
  }

  const out: (BlockNode | string)[] = []
  for (const child of children) {
    if (typeof child === 'string') {
      if (def && def.children === 'none') {
        return fail('children_invalid', `${def.name} 是叶子，不接受子节点（收到 一段正文）；内容放进 props 里`)
      }
      out.push(child)
      continue
    }
    if (st.strict && def) {
      const rule = childrenRule(def, describeChild(child))
      if (rule) return rule
    }
    const r = walkNode(child, depth + 1, st)
    if (!r.ok) return r
    out.push(r.node)
  }
  return { ok: true, node: { type, props, children: out } }
}

/** 该容器对「放块子节点」的拒绝（§4 第一条的精确错误：谁只接受什么、收到什么）。 */
export function childrenRule(def: BlockTypeDef, childType: string): BlockFailure | null {
  if (def.children === 'none') {
    return fail('children_invalid', `${def.name} 是叶子，不接受子节点（收到 ${childType}）；内容放进 props 里`)
  }
  if (def.children === 'text') {
    return fail('children_invalid', `${def.name} 只接受正文文本，收到 ${childType}；要放块请用 Card/Row/Column`)
  }
  return null
}

/** 把两种形态归一成 {type, props, children}（宽松纠错，见文件头纪律 2）。 */
function parseNode(raw: unknown): { ok: true; type: string; props: Record<string, unknown>; children: unknown[] } | BlockFailure {
  if (Array.isArray(raw)) {
    if (raw.length === 0) {
      return fail('bad_shape', '空数组不是块；形状：["Card",{...},["Text",{},"正文"]]')
    }
    const name = raw[0]
    if (typeof name !== 'string' || !name.trim()) {
      return fail('bad_shape', `块的第 0 项必须是类型名（如 "Card"），收到 ${kindOf(name)}`)
    }
    let props: Record<string, unknown> = {}
    let rest = raw.slice(1)
    if (rest.length > 0) {
      if (isPlainObject(rest[0])) {
        props = rest[0]
        rest = rest.slice(1)
      } else if (rest[0] === null || rest[0] === undefined) {
        rest = rest.slice(1)
      } // else：props 槽口直接写了子节点 → 当子节点用（糖）
    }
    return { ok: true, type: name.trim(), props, children: rest }
  }
  if (isPlainObject(raw)) {
    const name = raw['$']
    if (typeof name !== 'string' || !name.trim()) {
      return fail('bad_shape', '对象形态必须带 "$" 类型名（如 {"$":"Card","title":"…"}）；新输出请写元组 ["Card",{...}]')
    }
    const props: Record<string, unknown> = {}
    for (const [k, v] of Object.entries(raw)) {
      if (k === '$' || k === 'children') continue
      props[k] = v
    }
    const c = raw.children
    let children: unknown[]
    if (c === undefined || c === null) children = []
    else if (Array.isArray(c)) children = c
    else if (typeof c === 'string') children = [c]
    else return fail('bad_shape', `${name}.children 必须是数组或字符串，收到 ${kindOf(c)}`)
    return { ok: true, type: name.trim(), props, children }
  }
  if (typeof raw === 'string') {
    return fail('bad_shape', `顶层每一项都必须是块（收到一段正文 ${JSON.stringify(raw.slice(0, 32))}）；正文只能作为块的子节点`)
  }
  return fail('bad_shape', `块必须是元组（数组）或对象，收到 ${kindOf(raw)}`)
}

/** 逐字段校验（未知字段一律拒绝：静默丢弃等于替模型改它想说的话）。 */
export function validateBlockProps(def: BlockTypeDef, props: Record<string, unknown>): BlockFailure | null {
  const known = new Map(def.props.map((p) => [p.name, p]))
  for (const key of Object.keys(props).sort()) {
    const v = props[key]
    if (v === null || v === undefined) continue // null = 缺省（与 Go 同义）
    const pd = known.get(key)
    if (!pd) {
      const hint =
        key === 'style' || key === 'className' || key === 'class' || key === 'width' || key === 'color' || key === 'css'
          ? '；不接受任意样式（这是「看起来永远像同一个产品」的前置条件）'
          : ''
      return fail('props_invalid', `${def.name} 没有 "${key}" 这个 prop${hint}。签名：${blockSignature(def.name)}`)
    }
    const r = validatePropValue(def, pd, v)
    if (r) return r
  }
  for (const pd of def.props) {
    if (pd.required && (props[pd.name] === null || props[pd.name] === undefined)) {
      return fail('props_invalid', `${def.name} 缺必填 prop "${pd.name}"。签名：${blockSignature(def.name)}`)
    }
  }
  return null
}

function validatePropValue(def: BlockTypeDef, pd: BlockPropDef, v: unknown): BlockFailure | null {
  switch (pd.kind) {
    case 'string':
      if (typeof v !== 'string') {
        return fail('props_invalid', `${def.name}.${pd.name} 必须是字符串，收到 ${kindOf(v)}。签名：${blockSignature(def.name)}`)
      }
      return null
    case 'enum':
      if (typeof v !== 'string' || !(pd.values ?? []).includes(v)) {
        return fail(
          'props_invalid',
          `${def.name}.${pd.name} 只能是 ${(pd.values ?? []).join('|')}，收到 ${JSON.stringify(v)}。签名：${blockSignature(def.name)}`,
        )
      }
      return null
    case 'int_enum':
      if (typeof v !== 'number' || !Number.isInteger(v) || !(pd.ints ?? []).includes(v)) {
        return fail(
          'props_invalid',
          `${def.name}.${pd.name} 只能是 ${(pd.ints ?? []).join('|')}，收到 ${JSON.stringify(v)}。签名：${blockSignature(def.name)}`,
        )
      }
      return null
    case 'keyvalue': {
      if (!Array.isArray(v)) {
        return fail('props_invalid', `${def.name}.items 必须是数组 [[label,value],…]，收到 ${kindOf(v)}。签名：${blockSignature(def.name)}`)
      }
      if (v.length === 0 || v.length > BLOCK_KEYVALUE_MAX_ITEMS) {
        return fail('props_invalid', `${def.name}.items 必须是 1-${BLOCK_KEYVALUE_MAX_ITEMS} 项，收到 ${v.length}。签名：${blockSignature(def.name)}`)
      }
      for (let i = 0; i < v.length; i++) {
        const pair = v[i]
        if (!Array.isArray(pair) || pair.length !== 2) {
          return fail('props_invalid', `${def.name}.items[${i}] 必须是 [label,value] 两项，收到 ${JSON.stringify(pair)}。签名：${blockSignature(def.name)}`)
        }
        for (let j = 0; j < 2; j++) {
          if (typeof pair[j] !== 'string') {
            return fail('props_invalid', `${def.name}.items[${i}][${j}] 必须是字符串，收到 ${kindOf(pair[j])}。签名：${blockSignature(def.name)}`)
          }
        }
      }
      return null
    }
  }
}

/** 整个块（类型 + props + 子策略）的校验 —— 渲染层逐块调用它来决定是否降级。 */
export function validateBlockNode(node: BlockNode): BlockFailure | null {
  const def = blockTypeDef(node.type)
  if (!def) {
    return fail('unknown_type', `未知类型 ${node.type}；S1 只有 ${BLOCK_TYPE_NAMES.join(' ')}`)
  }
  const perr = validateBlockProps(def, node.props)
  if (perr) return perr
  for (const c of node.children) {
    if (typeof c === 'string') {
      if (def.children === 'none') {
        return fail('children_invalid', `${def.name} 是叶子，不接受子节点（收到 一段正文）；内容放进 props 里`)
      }
      continue
    }
    const rule = childrenRule(def, c.type)
    if (rule) return rule
  }
  return null
}

/** 渲染层用：块自身是否可渲染（不含子树 —— 子树各自判，兄弟互不牵连）。 */
export function describeChild(raw: unknown): string {
  if (Array.isArray(raw) && typeof raw[0] === 'string' && raw[0].trim()) return raw[0].trim()
  if (isPlainObject(raw) && typeof raw['$'] === 'string' && raw['$'].trim()) return (raw['$'] as string).trim()
  return kindOf(raw)
}

function kindOf(v: unknown): string {
  if (v === null || v === undefined) return 'null'
  if (Array.isArray(v)) return '数组'
  switch (typeof v) {
    case 'string':
      return '字符串'
    case 'number':
      return '数字'
    case 'boolean':
      return '布尔值'
    case 'object':
      return '对象'
  }
  return typeof v
}

// ─────────────────────────── 实例 id（内容寻址） ───────────────────────────

/** FNV-1a 32 位（与 widgetSpec.ts 的 fnv1a32 同一实现：实例 id 用同一种 hash）。 */
function fnv1a32(s: string): number {
  let h = 0x811c9dc5
  for (const b of new TextEncoder().encode(s)) {
    h ^= b
    h = Math.imul(h, 0x01000193)
  }
  return h >>> 0
}

const hex8 = (n: number): string => n.toString(16).padStart(8, '0')

/**
 * 由 `(消息块 id, 规范化 JSON)` 派生块树实例 id：`bt-` + 8 位 hex。
 *
 * 与 `deriveWidgetId`（`h-` 前缀）同一套口径：纯函数、无随机、按**内容**寻址（不按序号 ——
 * 序号是渲染期累加量，StrictMode 双调用/流式切分/局部重渲染都会让它漂）。
 * 块树 S1 没有交互，但 id 必须先留好：S3 的动作消息 `{ui_id, action, data}` 要指向它，
 * 而那时再改派生口径就等于让旧消息里的实例凭空换一个 id。
 */
export function deriveBlockTreeId(blockId: string, canonical: string): string {
  const seed = `${typeof blockId === 'string' ? blockId : ''}#${hex8(fnv1a32(typeof canonical === 'string' ? canonical : ''))}`
  return `bt-${hex8(fnv1a32(seed))}`
}
