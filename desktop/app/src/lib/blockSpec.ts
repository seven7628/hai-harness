// blockSpec.ts —— UI 积木（块树）v1 的**唯一**规范化 / 校验 / 实例 id 派生入口。
//
// 规范：docs/agentic-ui/40-blocks.md §2（元组编码）、§4（组合规则）、§5（前缀缓存）、
//       §7（交互与动作）、§8（降级）。S1 = 9 个只读原语；S2 = 16 个只读原语 + 4 个预设
//       （Table/List/Code/Image/Tabs+Tab/Progress，以及 KpiCard/LogTable/Compare/Steps）；
//       **S3 = 24 个原语**（+ Button/Input/Textarea/Select/Checkbox/Radio/Slider/Switch）。
//       预设**在规范化阶段展开成原语**（不是第二套渲染器），展开后走同一条校验/渲染/a11y 路径。
//
// S3 的动作语义（先定死，再实现 —— 改之前先读）：
//   1. **只有 Button 会出站**。7 个输入控件（Input/Textarea/Select/Checkbox/Radio/Slider/
//      Switch）按拖动、打字、勾选都只改**本地 DOM 态**（协议 §6：不持久、不回传）——
//      让输入控件自己发消息会造出一条读者看不见的对模型信道，等于把通道 ② 变成通道 ①。
//   2. Button 的 `action` 是动作 id（`[a-z0-9-]{1,40}`，与 widget 实例/动作同一个字符集），
//      `submit` 只有两个值：`own`（只发自己的 `payload`）| `collect`（把**同一棵树**里所有
//      带 `name` 的输入控件的当前值收集成 `data`，键 = `name`）。
//   3. `collect` 而树里一个 `name` 都没有 = 屏幕上有一个按下去只能发出 `{}` 的按钮 →
//      **strict 模式直接拒**（`props_invalid`，见 `normalizeBlockTree` 的树级复核）。
//      渲染路径（宽容）照常画：旧消息、别处来的树不该因为这一条整块降级。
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
//   5. 上限：整树 ≤8 KB（**模型写入形态**的规范化 JSON 字节）、节点 ≤40、深度 ≤4（根 = 1 层；
//      预设按**展开后**的树算深度与节点数 —— 那才是读者屏幕上真正多出来的结构）。
//
// 本模块零 React / 零 store / 零 DOM 依赖（只用 TextEncoder），可被 `node --test` 直接跑。

// ─────────────────────────── 常量与词表 ───────────────────────────

/** 整树规范化 JSON 的字节上限（§4 第二条，沿用既有声明上限）。 */
export const BLOCK_MAX_BYTES = 8192
/** 块节点数上限（字符串正文不算节点；预设展开后按原语算）。 */
export const BLOCK_MAX_NODES = 40
/** 深度上限（根节点算第 1 层；预设展开的每一层都算）。 */
export const BLOCK_MAX_DEPTH = 4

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
export type ChildrenPolicy = 'any' | 'text' | 'none' | 'tabs'

/**
 * 一个字段的声明。`sig` 是**给人看的签名片段**（错误回教里的 `name?: 片段`）：
 * 形状相同的字段（Table.cols 与 KpiCard.stats 都是 [[a,b]]）语义不同，签名必须说清。
 */
export interface BlockPropDef {
  name: string
  kind:
    | 'string'
    | 'enum'
    | 'int_enum'
    | 'pairs'
    | 'pair'
    | 'cols'
    | 'rows'
    | 'strings'
    | 'bool'
    | 'range'
    | 'action_id'
    | 'name_id'
    | 'object'
  values?: readonly string[]
  ints?: readonly number[]
  /** pairs / strings / range 的下限（range = 数值下界；0 = 不设）。 */
  min?: number
  /** pairs / strings / range 的上限（range = 数值上界；0 = 不设）。 */
  max?: number
  required?: boolean
  sig?: string
}

export interface BlockTypeDef {
  name: string
  children: ChildrenPolicy
  props: readonly BlockPropDef[]
  /**
   * 跨字段校验（字段之间、或字段与子节点之间）：单字段声明表达不了的关系
   * （Table.rows 每行宽度 = len(cols)、List 不能是空的）。
   */
  check?: (props: Record<string, unknown>, children: unknown[]) => BlockFailure | null
}

/** 预设：**在规范化阶段展开成原语**，不是第二套渲染器（§3.1）。 */
export interface BlockPresetDef {
  name: string
  props: readonly BlockPropDef[]
  check?: (props: Record<string, unknown>, children: unknown[]) => BlockFailure | null
  /** 只吃已校验过的 props，吐出一个原语元组（根）；深度按展开后的树算。 */
  expand: (props: Record<string, unknown>) => unknown
}

const GAPS = ['s', 'm', 'l'] as const

/**
 * 24 个原语（S1 9 + S2 7 + S3 8）。**顺序即错误信息里的顺序**（Go 侧同一张表、同一顺序）。
 *
 * S3 之后再没有「还没做的原语」：`Button/Input/…` 出现在这里，而不是在「未知类型」的提示里。
 * 预设不在本表：它们先展开成这里的原语（`BLOCK_PRESETS`）。
 */
export const BLOCK_TYPES: readonly BlockTypeDef[] = [
  { name: 'Card', children: 'any', props: [{ name: 'title', kind: 'string' }, { name: 'subtitle', kind: 'string' }, { name: 'gap', kind: 'enum', values: GAPS, sig: 's|m|l' }] },
  { name: 'Row', children: 'any', props: [{ name: 'gap', kind: 'enum', values: GAPS, sig: 's|m|l' }] },
  { name: 'Column', children: 'any', props: [{ name: 'gap', kind: 'enum', values: GAPS, sig: 's|m|l' }] },
  { name: 'Text', children: 'text', props: [] },
  { name: 'Heading', children: 'text', props: [{ name: 'level', kind: 'int_enum', ints: [2, 3, 4], sig: '2|3|4' }] },
  { name: 'Badge', children: 'text', props: [{ name: 'tone', kind: 'enum', values: ['neutral', 'accent', 'success', 'warning', 'danger'], sig: 'neutral|accent|success|warning|danger' }] },
  { name: 'Divider', children: 'none', props: [] },
  {
    name: 'KeyValue',
    children: 'none',
    props: [
      { name: 'items', kind: 'pairs', min: 1, max: 12, required: true, sig: '[[label,value]] 1-12' },
      // layout 是**呈现变体**（§2：并列变体用 prop，不新增类型）：rows = 设置页式逐行；
      // grid = 横向指标组（数值大字、无分隔线，2-4 列）。KpiCard 用 grid。
      { name: 'layout', kind: 'enum', values: ['rows', 'grid'], sig: 'rows|grid' },
    ],
  },
  { name: 'Alert', children: 'text', props: [{ name: 'level', kind: 'enum', values: ['info', 'warn', 'error'], sig: 'info|warn|error' }, { name: 'title', kind: 'string' }] },
  // ── S2 ──────────────────────────────────────────────────────────────────────
  {
    name: 'Table',
    children: 'none',
    props: [
      // cols 的 `key` **可选**（W15-S3）：排序/筛选/渲染全按下标，key 零消费者，每张表为它
      // 白付 ~9 token。所以两种写法都收：`[label]`（省 key）与 `[key,label]`（向后兼容 ——
      // 既有 fixture 与用户会话回放里有大量两元组）。客户端补 `key ?? String(index)`。
      { name: 'cols', kind: 'cols', min: 1, max: 8, required: true, sig: '[[label]] 或 [[key,label]] 1-8' },
      { name: 'rows', kind: 'rows', required: true, sig: '[[cell,…]] 每行长度 = len(cols)' },
      { name: 'sortable', kind: 'bool' },
      { name: 'filter', kind: 'bool' },
      { name: 'caption', kind: 'string' },
    ],
    check: tableRowsWidth,
  },
  {
    name: 'List',
    children: 'any',
    props: [
      { name: 'ordered', kind: 'bool' },
      { name: 'items', kind: 'strings', min: 1, max: 12, sig: '[[text,detail?]] 1-12' },
    ],
    check: listNotEmpty,
  },
  { name: 'Code', children: 'none', props: [{ name: 'code', kind: 'string', required: true }, { name: 'language', kind: 'string' }] },
  {
    name: 'Image',
    children: 'none',
    props: [
      { name: 'src', kind: 'string', required: true, sig: 'string（URL 或工作区相对路径）' },
      // alt 必填是**无障碍硬要求**（缺了它读屏只能念文件名）：缺 alt = props_invalid。
      { name: 'alt', kind: 'string', required: true, sig: 'string（必填，无障碍硬要求）' },
      { name: 'title', kind: 'string' },
    ],
  },
  // 空 Tabs = 一条什么都没有的页签条（§8「绝不空白」，与空 List 同一条纪律）。
  // 为什么是 props_invalid 而不是 children_invalid：问题是「一个页签都没有」（容器空），
  // 不是「给错了哪一种子节点」—— `["Tabs",{},"正文"]` 才是后者（W15-B2）。
  { name: 'Tabs', children: 'tabs', props: [], check: tabsNotEmpty },
  { name: 'Tab', children: 'any', props: [{ name: 'label', kind: 'string', required: true }] },
  { name: 'Progress', children: 'none', props: [{ name: 'value', kind: 'range', min: 0, max: 100, required: true, sig: '0-100' }, { name: 'label', kind: 'string' }] },
  // ── S3：8 个交互原语（§3.2 的「输入」组）──────────────────────────────────
  //
  // 动作 id / 键名的字符集**不用正则引擎**（Go RE2 与 JS RegExp 的细节差异不值得踩一次）：
  // 两端手写同一组字符判定，错误文案逐字同源（`spec.go` 的 actionIDOK / nameIDOK）。
  // `payload` 是 object（不是 string）：own 模式下它就是动作的 data，读屏/待发送条会给读者
  // 看 JSON 原文；上限与协议 §2 的 value 同一条（2 KB），超了在**校验期**拒（而不是等读者
  // 点下去被 stageWidgetAction 拒 —— 那时模型拿不到可教错误）。
  {
    name: 'Button',
    children: 'none',
    props: [
      { name: 'label', kind: 'string', required: true },
      { name: 'action', kind: 'action_id', required: true, sig: '1-40 位 [a-z0-9-]' },
      { name: 'submit', kind: 'enum', values: ['own', 'collect'], sig: 'own|collect' },
      { name: 'variant', kind: 'enum', values: ['primary', 'secondary', 'danger'], sig: 'primary|secondary|danger' },
      { name: 'payload', kind: 'object', sig: 'object（≤2 KB，submit=own 时发送）' },
    ],
    check: buttonPayloadRule,
  },
  {
    name: 'Input',
    children: 'none',
    props: [
      { name: 'name', kind: 'name_id', sig: '1-24 位 [a-z][a-z0-9_-]*' },
      { name: 'label', kind: 'string', required: true, sig: 'string（必填，<label> 关联）' },
      { name: 'placeholder', kind: 'string' },
      { name: 'value', kind: 'string' },
    ],
  },
  {
    name: 'Textarea',
    children: 'none',
    props: [
      { name: 'name', kind: 'name_id', sig: '1-24 位 [a-z][a-z0-9_-]*' },
      { name: 'label', kind: 'string', required: true, sig: 'string（必填，<label> 关联）' },
      { name: 'placeholder', kind: 'string' },
      { name: 'value', kind: 'string' },
      { name: 'rows', kind: 'range', min: 2, max: 8, sig: '2-8' },
    ],
  },
  {
    name: 'Select',
    children: 'none',
    props: [
      { name: 'name', kind: 'name_id', sig: '1-24 位 [a-z][a-z0-9_-]*' },
      { name: 'label', kind: 'string', required: true, sig: 'string（必填，<label> 关联）' },
      { name: 'options', kind: 'pairs', min: 1, max: 8, required: true, sig: '[[value,label]] 1-8' },
      { name: 'value', kind: 'string', sig: 'string（缺省 = 第一项）' },
    ],
  },
  // 勾选类：`label` 就是控件旁边那句人话（读屏念它），所以必填 —— 与 Image.alt 同一条纪律。
  {
    name: 'Checkbox',
    children: 'none',
    props: [
      { name: 'name', kind: 'name_id', sig: '1-24 位 [a-z][a-z0-9_-]*' },
      { name: 'label', kind: 'string', required: true },
      { name: 'checked', kind: 'bool' },
    ],
  },
  {
    name: 'Radio',
    children: 'none',
    props: [
      // name 必填：没有组名的单选 = 每个选项各自独立（读者点一个不会取消上一个），
      // 那不是单选组，而是 N 个复选框 —— 语义错了必须报错，不能替模型猜组名。
      { name: 'name', kind: 'name_id', required: true, sig: '1-24 位 [a-z][a-z0-9_-]*（组名）' },
      { name: 'label', kind: 'string' },
      { name: 'options', kind: 'pairs', min: 2, max: 8, required: true, sig: '[[value,label]] 2-8' },
      { name: 'value', kind: 'string', sig: 'string（缺省 = 第一项）' },
    ],
  },
  {
    name: 'Slider',
    children: 'none',
    props: [
      { name: 'name', kind: 'name_id', sig: '1-24 位 [a-z][a-z0-9_-]*' },
      { name: 'label', kind: 'string', required: true },
      { name: 'min', kind: 'range', min: -1000, max: 1000, sig: '-1000..1000（缺省 0）' },
      { name: 'max', kind: 'range', min: -1000, max: 1000, sig: '-1000..1000（缺省 100）' },
      { name: 'step', kind: 'range', min: 1, max: 100, sig: '1-100（缺省 1）' },
      { name: 'value', kind: 'range', min: -1000, max: 1000, sig: 'min..max 的整数' },
    ],
    check: sliderRange,
  },
  {
    name: 'Switch',
    children: 'none',
    props: [
      { name: 'name', kind: 'name_id', sig: '1-24 位 [a-z][a-z0-9_-]*' },
      { name: 'label', kind: 'string', required: true },
      { name: 'checked', kind: 'bool' },
    ],
  },
]

/**
 * S3 的 8 个交互原语（顺序 = §3.2 输入组）。
 *
 * 与 `BLOCK_TYPES` 里那 8 条逐字同源 —— 这里只是给「哪些块会出站 / 哪些只改本地态」一个
 * **可枚举**的名字，渲染层（disabled 传播）、e2e（只读面逐个点一遍）与 `spec.go` 的
 * mirror 都读它，避免在三处各写一遍名单。
 */
export const BLOCK_INTERACTIVE_TYPES: readonly string[] = ['Button', 'Input', 'Textarea', 'Select', 'Checkbox', 'Radio', 'Slider', 'Switch']

/** 会参与 `submit:"collect"` 收集的控件（Button 自己不是数据源）。 */
export const BLOCK_NAMED_CONTROLS: readonly string[] = ['Input', 'Textarea', 'Select', 'Checkbox', 'Radio', 'Slider', 'Switch']

/** 动作 id 的字符集（与 `widgetSpec` 的实例 id、Go 的 `actionIDOK` 同一组字符）。 */
export function isValidActionId(v: unknown): v is string {
  if (typeof v !== 'string' || v.length < 1 || v.length > 40) return false
  for (const ch of v) if (!((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch === '-')) return false
  return true
}

/** 收集键（`name`）的字符集：首字母小写字母，其余 [a-z0-9_-]，1-24 位。 */
export function isValidFieldName(v: unknown): v is string {
  if (typeof v !== 'string' || v.length < 1 || v.length > 24) return false
  const first = v[0]
  if (!(first >= 'a' && first <= 'z')) return false
  for (const ch of v.slice(1)) if (!((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch === '_' || ch === '-')) return false
  return true
}

/** Button.payload 的序列化上限（与协议 §2 的 value 上限同一条：2 KB）。 */
export const BLOCK_PAYLOAD_MAX_BYTES = 2048

/** 预设（模型首选，一行出结果）：展开后走同一条校验/渲染/a11y 路径。 */
export const BLOCK_PRESETS: readonly BlockPresetDef[] = [
  {
    name: 'KpiCard',
    props: [
      { name: 'title', kind: 'string' },
      { name: 'subtitle', kind: 'string' },
      { name: 'stats', kind: 'pairs', min: 1, max: 8, required: true, sig: '[[label,value]] 1-8' },
      { name: 'alert', kind: 'pair', sig: '[level,text]' },
    ],
    expand: expandKpiCard,
  },
  {
    name: 'LogTable',
    props: [
      { name: 'title', kind: 'string' },
      // cols 的 `key` **可选**（W15-S3）：排序/筛选/渲染全按下标，key 零消费者，每张表为它
      // 白付 ~9 token。所以两种写法都收：`[label]`（省 key）与 `[key,label]`（向后兼容 ——
      // 既有 fixture 与用户会话回放里有大量两元组）。客户端补 `key ?? String(index)`。
      { name: 'cols', kind: 'cols', min: 1, max: 8, required: true, sig: '[[label]] 或 [[key,label]] 1-8' },
      { name: 'rows', kind: 'rows', required: true, sig: '[[cell,…]] 每行长度 = len(cols)' },
    ],
    check: tableRowsWidth,
    expand: expandLogTable,
  },
  {
    name: 'Compare',
    props: [
      { name: 'title', kind: 'string' },
      { name: 'items', kind: 'pairs', min: 2, max: 4, required: true, sig: '[[title,md]] 2-4' },
    ],
    expand: expandCompare,
  },
  {
    name: 'Steps',
    props: [
      { name: 'title', kind: 'string' },
      { name: 'steps', kind: 'strings', min: 1, max: 8, required: true, sig: '[[label,detail?]] 1-8' },
    ],
    expand: expandSteps,
  },
]

export const BLOCK_TYPE_NAMES: readonly string[] = BLOCK_TYPES.map((t) => t.name)
export const BLOCK_PRESET_NAMES: readonly string[] = BLOCK_PRESETS.map((p) => p.name)

export function blockTypeDef(name: string): BlockTypeDef | undefined {
  return BLOCK_TYPES.find((t) => t.name === name)
}

export function blockPreset(name: string): BlockPresetDef | undefined {
  return BLOCK_PRESETS.find((p) => p.name === name)
}

/** 签名字符串（错误回教只返**这一个**类型/预设的签名，§6 的错误回教层）。 */
export function blockSignature(name: string): string {
  const def = blockTypeDef(name) ?? blockPreset(name)
  if (!def) return `${name}（没有这个类型）`
  return buildSignature(def.name, def.props)
}

/**
 * 没有显式 `sig` 时按 kind 给一个人话签名（W15-S4，与 Go 的 `defaultSig` 逐字同源）。
 *
 * 为什么不能一律写 `string`：错误回教里 `sortable?: string` 会让模型把布尔写成 `"yes"` ——
 * 签名是**教具**，写错了就是教错。范围同理（`0-100`，不是 `string`）。
 */
function defaultSig(p: BlockPropDef): string {
  if (p.kind === 'bool') return 'true|false'
  if (p.kind === 'range') return `${p.min ?? 0}-${p.max ?? 100}`
  return 'string'
}

function buildSignature(owner: string, defs: readonly BlockPropDef[]): string {
  if (!defs.length) return `${owner} {}`
  const parts = defs.map((p) => {
    const v = p.sig ?? (p.kind === 'enum' ? (p.values ?? []).join('|') : p.kind === 'int_enum' ? (p.ints ?? []).join('|') : defaultSig(p))
    return `${p.name}${p.required ? '' : '?'}: ${v}`
  })
  return `${owner} { ${parts.join(', ')} }`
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
  /** S3：树里出现了几个 `submit:"collect"` 的 Button。 */
  collect: number
  /** S3：树里出现了几个**带 `name`** 的输入控件（collect 的数据源）。 */
  named: number
}

/**
 * 校验一份 `render_ui` 入参（`{version, blocks}`）。
 *
 * 校验顺序固定（Go 侧逐条照抄，否则同一份输入在两端会报不同的码）：
 * blocks 数组 → 字节上限（**模型写入形态**，预设未展开）→ 逐节点：形状 → 预设展开 →
 * 节点数 → 深度 → 环 → 类型 → props → 跨字段 → 子节点。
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
  const state: WalkState = { nodes: 0, types: [], strict: opts.strict === true, path: new Set(), collect: 0, named: 0 }
  const nodes: BlockNode[] = []
  for (const item of raw) {
    const r = walkNode(item, 1, state)
    if (!r.ok) return r
    nodes.push(r.node)
  }
  // 树级复核（S3）：`collect` 却没有任何可收集的控件 = 一个按下去只能发出 `{}` 的按钮。
  // 只在 **strict**（工具调用）报错；渲染路径照常画 —— 旧消息/别处来的树不该整块降级（§8）。
  if (state.strict && state.collect > 0 && state.named === 0) {
    return fail(
      'props_invalid',
      'Button(submit:"collect") 需要同一棵树里至少一个带 name 的输入控件（Input/Textarea/Select/Checkbox/Radio/Slider/Switch）；现在一个都没有，点下去只会发出空对象。改成 submit:"own" 并用 payload，或者给输入控件加 name',
    )
  }
  return { ok: true, nodes, stats: { nodes: state.nodes, types: state.types } }
}

// ─────────────────────────── 流式：宽容的部分解析（S5） ───────────────────────────

/** `parsePartialBlockTree` 的结果。 */
export interface PartialBlockTree {
  /** 已完整、且能通过**宽容**规范化的节点前缀（与一次性解析的结果同源，见下面的不变量）。 */
  nodes: BlockNode[]
  /** 尾部还有没写完的块（渲染层在树后面补一块骨架；数组已闭合时是 false）。 */
  tailIncomplete: boolean
  /** 已完整的顶层元素个数（0 = 还一个都没写完）。 */
  complete: number
  /** 整段文本已经是一个合法 JSON（调用方可以直接走严格路径；这里不替它做这个决定）。 */
  closed: boolean
}

/**
 * 宽容的部分解析：`render_ui` 的 args 文本还在长的时候，把**已经完整的顶层元组**先交出来。
 *
 * 为什么需要它（S5）：未闭合的文本以前只有两条路 —— 整块骨架（读者等）或整块报错
 * （"格式有误"）。40 个节点的树在最后一个字节到达时一次性出现，屏幕上的表现是「跳一下」，
 * 而前面 99% 的时间什么都没画。按**块**解析（不是按 token）就能让已完整的节点先出现。
 *
 * 三条纪律：
 *   1. **不碰严格校验器**。这里不产生新的错误码、不判断 version、不做任何「纠错」——
 *      它只做一件机械的事：找到 `blocks` 数组里已经闭合的元素，把它们作为**前缀**交给
 *      `normalizeBlockTree(…, {strict:false})`。终态（`closed`）的解析路径一个字都没变。
 *   2. **前缀不是重新解释**：返回的 nodes 来自对「同一批元素」的一次规范化调用，所以
 *      `closed === true` 时与 `normalizeBlockTree(JSON.parse(text).blocks)` **逐字节相同**
 *      （`canonicalJson` 可比较；`blockSpec-test.ts` 与 `test:render-ui-perf` 都钉这条）。
 *      逐字节相同是硬要求：流式态与终态不一致 = 块树在闭合的一瞬间重挂/闪烁。
 *   3. **不完整就停在那一个元素之前**（多一个不完整元组不画，也不去猜缺了什么）。
 *
 * 上限口径：前缀元素数可能少于终态，所以「节点数/字节数」这两条树级上限在前缀上只会更宽松
 * —— 不会出现「流式拒了、终态接受」。反过来如果前缀本身就不合法（元素里真有坏元组），
 * 从尾部往回退，直到剩下的前缀能过；终态的报错路径照旧。
 */
export function parsePartialBlockTree(text: string): PartialBlockTree {
  const src = typeof text === 'string' ? text : ''
  const closed = isCompleteJson(src)
  const empty: PartialBlockTree = { nodes: [], tailIncomplete: true, complete: 0, closed }
  const arrStart = findBlocksArray(src)
  if (arrStart < 0) return empty
  const walked = walkCompleteElements(src, arrStart)
  if (!walked.items.length) return { ...empty, tailIncomplete: walked.open }
  const raw: unknown[] = []
  for (const item of walked.items) {
    try {
      raw.push(JSON.parse(item))
    } catch {
      // 扫描器只切「括号/引号都闭合」的片段，正常到不了这里；真到了就把它当尾部。
      break
    }
  }
  if (!raw.length) return { ...empty, tailIncomplete: true }
  for (let n = raw.length; n > 0; n--) {
    const r = normalizeBlockTree(raw.slice(0, n), { strict: false })
    if (r.ok) return { nodes: r.nodes, tailIncomplete: walked.open || n < walked.items.length, complete: n, closed }
  }
  return { ...empty, tailIncomplete: true }
}

/**
 * 流式部分解析的结果能不能**点**（W18 阻塞 B1）。
 *
 * 为什么不能只看 `streaming`（= `tailIncomplete`）：它只回答「`blocks` 数组里还有没有没写完的
 * 元组」。最后一个字节的窗口里（`{"version":1,"blocks":[…]` 的收尾括号还没到）数组已经闭了
 * ⇒ `tailIncomplete === false`、尾部骨架也撤了，但**根对象还没闭合** ⇒ 这份 nodes 仍是一次
 * 「前缀规范化」的产物，不是终态字节。此时实例 id（`deriveBlockTreeId`）由前缀算出，与闭合后
 * 那一棵**必然不同** —— 点下去 stage 出去的 `ui_id` 在终态里不存在（chip 找不到实例、去重键
 * 对不上、回放时那条动作变成孤儿）。
 *
 * 所以可交互 = 「这次调用允许点」+「树不再长」+「文本已经是合法 JSON」（`closed`）。三者缺一，
 * 读者看到的就是一颗能按却不算数的按钮 —— 比 disabled 更糟。
 */
export function canInteractPartial(interactive: boolean, r: { streaming: boolean; closed: boolean }): boolean {
  return interactive && !r.streaming && r.closed
}

function isCompleteJson(text: string): boolean {
  if (!text.trim()) return false
  try {
    JSON.parse(text)
    return true
  } catch {
    return false
  }
}

const isWs = (c: string): boolean => c === ' ' || c === '\n' || c === '\r' || c === '\t'
const skipWs = (s: string, i: number): number => {
  while (i < s.length && isWs(s[i])) i++
  return i
}

/**
 * 找到 `blocks` 数组（或裸数组）的 `[` 下标；找不到返回 -1。
 *
 * 只认「根对象里第一个名叫 blocks 的键」：tool args 的形状是 `{"version":1,"blocks":[…]}`，
 * 但扫描器不依赖键序 —— 逐键走一遍，遇到 blocks 就返回**它的值的位置**（哪怕值还没闭合）。
 */
function findBlocksArray(s: string): number {
  let i = skipWs(s, 0)
  if (s[i] === '[') return i // 宽容：整段就是 blocks 数组
  if (s[i] !== '{') return -1
  i = skipWs(s, i + 1)
  if (s[i] === '}') return -1
  for (;;) {
    i = skipWs(s, i)
    if (s[i] !== '"') return -1
    const keyEnd = scanString(s, i)
    if (keyEnd < 0) return -1
    const key = JSON.parse(s.slice(i, keyEnd)) as unknown
    i = skipWs(s, keyEnd)
    if (s[i] !== ':') return -1
    i = skipWs(s, i + 1)
    if (key === 'blocks' && s[i] === '[') return i
    const valEnd = scanValue(s, i)
    if (valEnd < 0) return -1
    i = skipWs(s, valEnd)
    if (s[i] === ',') {
      i++
      continue
    }
    return -1
  }
}

/** 逐个切出数组里**已经闭合**的顶层元素（原文片段，交给 JSON.parse 再验一次）。 */
function walkCompleteElements(s: string, arrStart: number): { items: string[]; open: boolean } {
  const items: string[] = []
  let i = skipWs(s, arrStart + 1)
  if (s[i] === ']') return { items, open: false }
  for (;;) {
    const end = scanValue(s, i)
    if (end < 0) return { items, open: true }
    items.push(s.slice(i, end))
    i = skipWs(s, end)
    if (s[i] === ',') {
      i = skipWs(s, i + 1)
      continue
    }
    if (s[i] === ']') return { items, open: false }
    // 既不是逗号也不是收尾 = 文本在这里断了（或者尾随了不认识的东西）→ 尾部未完成。
    return { items, open: true }
  }
}

/** 从 i 开始扫一个 JSON 值，返回结束下标（不含）；**不完整返回 -1**（绝不猜）。 */
function scanValue(s: string, i: number): number {
  const c = s[i]
  if (c === '"') return scanString(s, i)
  if (c === '{' || c === '[') return scanContainer(s, i)
  if (c === 't') return s.startsWith('true', i) ? i + 4 : -1
  if (c === 'f') return s.startsWith('false', i) ? i + 5 : -1
  if (c === 'n') return s.startsWith('null', i) ? i + 4 : -1
  if (c === '-' || (c >= '0' && c <= '9')) return scanNumber(s, i)
  return -1
}

/** 字符串字面量：`"` 到下一个未转义的 `"`；没闭合返回 -1。 */
function scanString(s: string, i: number): number {
  if (s[i] !== '"') return -1
  for (let j = i + 1; j < s.length; j++) {
    const c = s[j]
    if (c === '\\') {
      j++ // 跳过被转义的字符（\" \\ \uXXXX 都从下一个字符继续扫）
      continue
    }
    if (c === '"') return j + 1
  }
  return -1
}

/** 数组/对象：括号配平（字符串里的括号不算），闭合返回下标；没闭合返回 -1。 */
function scanContainer(s: string, i: number): number {
  let depth = 0
  for (let j = i; j < s.length; j++) {
    const c = s[j]
    if (c === '"') {
      const end = scanString(s, j)
      if (end < 0) return -1
      j = end - 1
      continue
    }
    if (c === '{' || c === '[') depth++
    else if (c === '}' || c === ']') {
      depth--
      if (depth === 0) return j + 1
      if (depth < 0) return -1
    }
  }
  return -1
}

/** 数字：读到「不再是数字字符」为止。**读到文本末尾时算不完整**（下一块可能还有数字）。 */
function scanNumber(s: string, i: number): number {
  let j = i
  if (s[j] === '-') j++
  while (j < s.length && s[j] >= '0' && s[j] <= '9') j++
  if (s[j] === '.') {
    j++
    while (j < s.length && s[j] >= '0' && s[j] <= '9') j++
  }
  if (s[j] === 'e' || s[j] === 'E') {
    j++
    if (s[j] === '+' || s[j] === '-') j++
    while (j < s.length && s[j] >= '0' && s[j] <= '9') j++
  }
  // 数字在末尾：无法确认它已经写完（可能是 12 → 128），按不完整处理。
  if (j >= s.length) return -1
  return j
}

type NodeResult = BlockFailure | { ok: true; node: BlockNode }

function walkNode(raw: unknown, depth: number, st: WalkState): NodeResult {
  // 形状先解：预设要先认出名字才能展开（展开发生在**同一 depth**，预设本身不算节点）。
  const parsed = parseNode(raw)
  if (!parsed.ok) return parsed
  const { type, props, children } = parsed

  const preset = blockPreset(type)
  if (preset) {
    const expandable = !children.length && !validatePresetProps(type, preset, props) && !(preset.check?.(props, []) ?? null)
    if (expandable) {
      // 原地展开：根原语顶替预设（同一层），子树各占一层 —— 深度按读者真正看到的结构算。
      return walkNode(preset.expand(props), depth, st)
    }
    if (st.strict) {
      if (children.length) {
        return fail('children_invalid', `${type} 是预设（会展开成原语），不接受子节点；内容写进 props（如 stats/items/steps）`)
      }
      const perr = validatePresetProps(type, preset, props)
      if (perr) return perr
      return preset.check?.(props, []) ?? fail('bad_shape', `${type} 展开失败`)
    }
    // 宽容模式（渲染路径）：非法/带子节点的预设原样保留成一个节点 —— 渲染层用 `<details>` +
    // 原始 payload 降级（§8「绝不空白」），这里绝不抛错、更绝不吞掉它。
  }

  // 节点数先判：多画一个块是预算问题，不是形状问题。
  st.nodes++
  if (st.nodes > BLOCK_MAX_NODES) {
    return fail('too_many_nodes', `块节点 ${st.nodes} 个 > ${BLOCK_MAX_NODES}；把并列内容合并成一条 KeyValue，或拆成两次 render_ui`)
  }
  if (depth > BLOCK_MAX_DEPTH) {
    return fail('too_deep', `深度 ${depth} > ${BLOCK_MAX_DEPTH}；拆掉一层包装（Card 里直接放内容，不必再套 Column；预设展开也会各占一层 —— Compare 展开就是 4 层，只能放根层）`)
  }
  let tracked = false
  if (typeof raw === 'object' && raw !== null) {
    if (st.path.has(raw)) {
      return fail('cycle', '块树里有自引用（一个块直接或间接包含自己）—— JSON 写不出环，检查是不是把同一个数组对象塞进了自己的子节点')
    }
    st.path.add(raw)
    tracked = true
  }
  try {
    return walkNodeInner(type, props, children, depth, st)
  } finally {
    if (tracked) st.path.delete(raw as object)
  }
}

function walkNodeInner(
  type: string,
  props: Record<string, unknown>,
  children: unknown[],
  depth: number,
  st: WalkState,
): NodeResult {
  const def = blockTypeDef(type)
  if (!def) {
    if (st.strict) {
      return fail(
        'unknown_type',
        `未知类型 ${type}；原语：${BLOCK_TYPE_NAMES.join(' ')}；预设（展开成原语）：${BLOCK_PRESET_NAMES.join(' ')}`,
      )
    }
  } else {
    if (!st.types.includes(type)) st.types.push(type)
    if (st.strict) {
      const perr = validateBlockProps(def, props)
      if (perr) return perr
      const cerr = def.check?.(props, children) ?? null
      if (cerr) return cerr
    }
  }
  // S3：collect 的树级复核只需要这两个计数（整棵树只看一遍，见 normalizeBlockTree）。
  if (type === 'Button' && props.submit === 'collect') st.collect++
  if (BLOCK_NAMED_CONTROLS.includes(type) && typeof props.name === 'string' && props.name !== '') st.named++

  const out: (BlockNode | string)[] = []
  for (const child of children) {
    if (typeof child === 'string') {
      // 字符串子节点 = 正文。none（叶子）与 tabs（只收 Tab）都必须拒 —— 过去 tabs 直接
      // `out.push(child)`，于是 `["Tabs",{},"正文"]` 两端都 ACCEPT，views.tsx 的 flatMap
      // 把字符串扔掉，读者看到空页签条、模型拿到「成功」（W15-B2）。
      const rule = def && (def.children === 'none' || def.children === 'tabs') ? childrenRule(def, '一段正文') : null
      if (rule) return rule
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
  // `children: 'text'` 的多段正文**join 成一个字符串**（W15-B2）：
  //   · 不报错：多段正文是模型的自然写法（`["Alert",{},"第一段","第二段"]`），拒掉等于
  //     把一句正确的话判成错；
  //   · 不保留多段：渲染层只认一个正文槽位（`BlockTree` 的 `body`），过去取第一段、
  //     其余静默消失。join 的分隔符是空行（markdown 的段落分界），Go 侧同一条契约。
  // 只有「全部子节点都是正文」时才 join —— 宽容模式里混进块子节点时不动顺序。
  if (def?.children === 'text') {
    const texts = out.filter((c): c is string => typeof c === 'string')
    if (texts.length > 1 && texts.length === out.length) {
      return { ok: true, node: { type, props, children: [texts.join('\n\n')] } }
    }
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
  if (def.children === 'tabs' && childType !== 'Tab') {
    return fail('children_invalid', `Tabs 只接受 Tab（收到 ${childType}）；每个页签写 ["Tab",{"label":"…"},内容]`)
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
  return validatePropsOf(def.name, def.props, props)
}

/** 预设的 props 校验（与 `validateBlockProps` 同一条路径：规则只有一份）。 */
export function validatePresetProps(name: string, preset: BlockPresetDef, props: Record<string, unknown>): BlockFailure | null {
  return validatePropsOf(name, preset.props, props)
}

function validatePropsOf(owner: string, defs: readonly BlockPropDef[], props: Record<string, unknown>): BlockFailure | null {
  const sig = buildSignature(owner, defs)
  const known = new Map(defs.map((p) => [p.name, p]))
  for (const key of Object.keys(props).sort()) {
    const v = props[key]
    if (v === null || v === undefined) continue // null = 缺省（与 Go 同义）
    const pd = known.get(key)
    if (!pd) {
      const hint =
        key === 'style' || key === 'className' || key === 'class' || key === 'width' || key === 'color' || key === 'css'
          ? '；不接受任意样式（这是「看起来永远像同一个产品」的前置条件）'
          : ''
      return fail('props_invalid', `${owner} 没有 "${key}" 这个 prop${hint}。签名：${sig}`)
    }
    const r = validatePropValue(owner, sig, pd, v)
    if (r) return r
  }
  for (const pd of defs) {
    if (pd.required && (props[pd.name] === null || props[pd.name] === undefined)) {
      return fail('props_invalid', `${owner} 缺必填 prop "${pd.name}"。签名：${sig}`)
    }
  }
  return null
}

function validatePropValue(owner: string, sig: string, pd: BlockPropDef, v: unknown): BlockFailure | null {
  switch (pd.kind) {
    case 'string':
      if (typeof v !== 'string') {
        return fail('props_invalid', `${owner}.${pd.name} 必须是字符串，收到 ${kindOf(v)}。签名：${sig}`)
      }
      return null
    case 'bool':
      if (typeof v !== 'boolean') {
        return fail('props_invalid', `${owner}.${pd.name} 必须是布尔值（true/false），收到 ${kindOf(v)}。签名：${sig}`)
      }
      return null
    case 'enum':
      if (typeof v !== 'string' || !(pd.values ?? []).includes(v)) {
        return fail('props_invalid', `${owner}.${pd.name} 只能是 ${(pd.values ?? []).join('|')}，收到 ${JSON.stringify(v)}。签名：${sig}`)
      }
      return null
    case 'int_enum':
      if (typeof v !== 'number' || !Number.isInteger(v) || !(pd.ints ?? []).includes(v)) {
        return fail('props_invalid', `${owner}.${pd.name} 只能是 ${(pd.ints ?? []).join('|')}，收到 ${JSON.stringify(v)}。签名：${sig}`)
      }
      return null
    case 'range':
      if (typeof v !== 'number' || !Number.isInteger(v) || v < (pd.min ?? 0) || v > (pd.max ?? 100)) {
        return fail('props_invalid', `${owner}.${pd.name} 必须是 ${pd.min ?? 0}-${pd.max ?? 100} 的整数，收到 ${JSON.stringify(v)}。签名：${sig}`)
      }
      return null
    case 'pair': {
      if (!Array.isArray(v) || v.length !== 2 || typeof v[0] !== 'string' || typeof v[1] !== 'string') {
        return fail('props_invalid', `${owner}.${pd.name} 必须是 [a,b] 两项字符串，收到 ${JSON.stringify(v)}。签名：${sig}`)
      }
      return null
    }
    case 'pairs': {
      if (!Array.isArray(v)) {
        return fail('props_invalid', `${owner}.${pd.name} 必须是数组 [[a,b],…]，收到 ${kindOf(v)}。签名：${sig}`)
      }
      const min = pd.min ?? 0
      const max = pd.max ?? 0
      if (v.length < min || (max > 0 && v.length > max)) {
        return fail('props_invalid', `${owner}.${pd.name} 的项数必须在 ${min}-${max}，收到 ${v.length}。签名：${sig}`)
      }
      for (let i = 0; i < v.length; i++) {
        const pair = v[i]
        if (!Array.isArray(pair) || pair.length !== 2 || typeof pair[0] !== 'string' || typeof pair[1] !== 'string') {
          return fail('props_invalid', `${owner}.${pd.name}[${i}] 必须是 [a,b] 两项字符串，收到 ${JSON.stringify(pair)}。签名：${sig}`)
        }
      }
      return null
    }
    case 'strings': {
      if (!Array.isArray(v)) {
        return fail('props_invalid', `${owner}.${pd.name} 必须是数组 [[text,detail?],…]，收到 ${kindOf(v)}。签名：${sig}`)
      }
      const min = pd.min ?? 0
      const max = pd.max ?? 0
      if (v.length < min || (max > 0 && v.length > max)) {
        return fail('props_invalid', `${owner}.${pd.name} 的项数必须在 ${min}-${max}，收到 ${v.length}。签名：${sig}`)
      }
      for (let i = 0; i < v.length; i++) {
        const row = v[i]
        if (!Array.isArray(row) || row.length < 1 || row.length > 2) {
          return fail('props_invalid', `${owner}.${pd.name}[${i}] 必须是 [text] 或 [text,detail]，收到 ${JSON.stringify(row)}。签名：${sig}`)
        }
        for (let j = 0; j < row.length; j++) {
          if (typeof row[j] !== 'string') {
            return fail('props_invalid', `${owner}.${pd.name}[${i}][${j}] 必须是字符串，收到 ${kindOf(row[j])}。签名：${sig}`)
          }
        }
      }
      return null
    }
    case 'cols': {
      // 表头：`[label]` 或 `[key,label]`（key 可选，见 Table.cols 的注释）。
      // 与 pairs 的差别只有一处：一元组合法，key 由客户端补成下标字符串。
      if (!Array.isArray(v)) {
        return fail('props_invalid', `${owner}.${pd.name} 必须是数组 [[label],…] 或 [[key,label],…]，收到 ${kindOf(v)}。签名：${sig}`)
      }
      const min = pd.min ?? 0
      const max = pd.max ?? 0
      if (v.length < min || (max > 0 && v.length > max)) {
        return fail('props_invalid', `${owner}.${pd.name} 的项数必须在 ${min}-${max}，收到 ${v.length}。签名：${sig}`)
      }
      for (let i = 0; i < v.length; i++) {
        const row = v[i]
        if (!Array.isArray(row) || row.length < 1 || row.length > 2) {
          return fail('props_invalid', `${owner}.${pd.name}[${i}] 必须是 [label] 或 [key,label]，收到 ${JSON.stringify(row)}。签名：${sig}`)
        }
        for (let j = 0; j < row.length; j++) {
          if (typeof row[j] !== 'string') {
            return fail('props_invalid', `${owner}.${pd.name}[${i}][${j}] 必须是字符串，收到 ${kindOf(row[j])}。签名：${sig}`)
          }
        }
      }
      return null
    }
    case 'rows': {
      if (!Array.isArray(v)) {
        return fail('props_invalid', `${owner}.${pd.name} 必须是数组 [[cell,…],…]，收到 ${kindOf(v)}。签名：${sig}`)
      }
      for (let i = 0; i < v.length; i++) {
        const row = v[i]
        if (!Array.isArray(row)) {
          return fail('props_invalid', `${owner}.${pd.name}[${i}] 必须是 [[cell,…]]，收到 ${JSON.stringify(row)}。签名：${sig}`)
        }
        for (let j = 0; j < row.length; j++) {
          if (typeof row[j] !== 'string') {
            return fail('props_invalid', `${owner}.${pd.name}[${i}][${j}] 必须是字符串，收到 ${kindOf(row[j])}。签名：${sig}`)
          }
        }
      }
      return null
    }
    // ── S3 ────────────────────────────────────────────────────────────────────
    case 'action_id':
      if (!isValidActionId(v)) {
        return fail('props_invalid', `${owner}.${pd.name} 必须是 1-40 位小写字母/数字/连字符（如 "retry"），收到 ${JSON.stringify(v)}。签名：${sig}`)
      }
      return null
    case 'name_id':
      if (!isValidFieldName(v)) {
        return fail('props_invalid', `${owner}.${pd.name} 必须是 1-24 位小写字母开头的键名（如 "issue"），收到 ${JSON.stringify(v)}。签名：${sig}`)
      }
      return null
    case 'object': {
      if (!isPlainObject(v)) {
        return fail('props_invalid', `${owner}.${pd.name} 必须是对象 {}（键值对），收到 ${kindOf(v)}。签名：${sig}`)
      }
      // 2 KB 与协议 §2 的 value 上限同一条：超大 payload 在**校验期**就拒，模型当轮能改，
      // 而不是等读者点下去被 stageWidgetAction 拒（那时模型拿不到可教错误）。
      const bytes = utf8Length(canonicalJson(v) ?? JSON.stringify(v) ?? '')
      if (bytes > BLOCK_PAYLOAD_MAX_BYTES) {
        return fail('props_invalid', `${owner}.${pd.name} 序列化后 ${bytes} 字节 > ${BLOCK_PAYLOAD_MAX_BYTES}；把 payload 换成几个短键（长正文写进 Text 块）`)
      }
      return null
    }
  }
}

/**
 * Button 的跨字段规则：`submit:"collect"` 与 `payload` 互斥。
 *
 * 为什么必须拒：collect 的 `data` 由整棵树的输入值生成，`payload` 无处可放 —— 静默丢掉
 * 等于替模型改它想说的话（§4 第三条的同一理由），而模型会以为 payload 已经发出去了。
 */
function buttonPayloadRule(props: Record<string, unknown>, _children: unknown[]): BlockFailure | null {
  const collect = props.submit === 'collect'
  if (collect && props.payload !== undefined && props.payload !== null) {
    return fail('props_invalid', 'Button(submit:"collect") 不接受 payload：collect 的 data 来自整棵树的输入值；要发固定 payload 请写 submit:"own"')
  }
  return null
}

/**
 * Slider 的跨字段规则：min < max、value ∈ [min,max]。
 *
 * 为什么必须校验：越界的 value 会被 `<input type="range">` 静默夹到边界，读者看到一个
 * 和自己（或模型）声明的数字不同的值，而屏幕上没有任何东西说明「它被改了」。
 * 缺省值按渲染层同一条口径（min=0 / max=100 / step=1）。
 */
function sliderRange(props: Record<string, unknown>, _children: unknown[]): BlockFailure | null {
  const min = typeof props.min === 'number' ? props.min : 0
  const max = typeof props.max === 'number' ? props.max : 100
  const step = typeof props.step === 'number' ? props.step : 1
  if (min >= max) {
    return fail('props_invalid', `Slider 的 min(${min}) 必须小于 max(${max})；反向区间没有可拖动的范围`)
  }
  if (step > max - min) {
    return fail('props_invalid', `Slider 的 step(${step}) 大于区间宽度 ${max - min}；这样滑块只剩一个位置`)
  }
  const value = props.value
  if (value !== undefined && value !== null && typeof value === 'number' && (value < min || value > max)) {
    return fail('props_invalid', `Slider 的 value(${value}) 不在 ${min}-${max} 之内；越界值会被浏览器静默夹到边界，读者看到的数字就不是你声明的那个`)
  }
  return null
}

/**
 * Table/LogTable 的跨字段规则：每行宽度必须等于列数。
 *
 * 为什么必须校验：行按 cols 顺序铺，短一行会让**整张表错位**（读者把「P95」读成「QPS」），
 * 而错位在屏幕上看不出是数据错还是渲染错。错误里带上并列的两侧，模型当轮能改对。
 */
function tableRowsWidth(props: Record<string, unknown>, _children: unknown[]): BlockFailure | null {
  const cols = props.cols
  const rows = props.rows
  if (!Array.isArray(cols) || !Array.isArray(rows)) return null // 缺/形状错：交给单字段那条报
  for (let i = 0; i < rows.length; i++) {
    const row = rows[i]
    if (!Array.isArray(row)) continue
    if (row.length !== cols.length) {
      return fail('props_invalid', `rows[${i}] 有 ${row.length} 列，cols 有 ${cols.length} 列；每行必须按 cols 顺序给同样多的单元格`)
    }
  }
  return null
}

/** 空 List = 屏幕上什么都没有（§8「绝不空白」）——要么给 items，要么给正文子节点。 */
function listNotEmpty(props: Record<string, unknown>, children: unknown[]): BlockFailure | null {
  if (children.length > 0) return null
  const items = props.items
  if (Array.isArray(items) && items.length > 0) return null
  return fail('props_invalid', 'List 是空的：给 items:[[text,…]] 或字符串子节点（列表项）；空列表在屏幕上什么都不显示')
}

/** 空 Tabs = 一条什么都没有的页签条（§8「绝不空白」，与空 List 同一条纪律）。 */
function tabsNotEmpty(_props: Record<string, unknown>, children: unknown[]): BlockFailure | null {
  if (children.length > 0) return null
  return fail('props_invalid', 'Tabs 是空的：至少给一个 ["Tab",{"label":"…"},内容]；空页签条在屏幕上只剩一条横线')
}

/** 整个块（类型 + props + 子策略）的校验 —— 渲染层逐块调用它来决定是否降级。 */
export function validateBlockNode(node: BlockNode): BlockFailure | null {
  const def = blockTypeDef(node.type)
  if (!def) {
    return fail('unknown_type', `未知类型 ${node.type}；原语：${BLOCK_TYPE_NAMES.join(' ')}`)
  }
  const perr = validateBlockProps(def, node.props)
  if (perr) return perr
  const cerr = def.check?.(node.props, node.children) ?? null
  if (cerr) return cerr
  for (const c of node.children) {
    if (typeof c === 'string') {
      // 字符串子节点 = 正文。哪些容器收它，与「收哪种块」是同一条策略（children）：
      // none = 叶子、tabs = 只收 Tab，两者都必须拒（W15-B2：过去 tabs 把字符串子节点
      // 当成「不是 Tab 的东西」直接放过，读者看到的是一条空页签条）。
      if (def.children === 'none' || def.children === 'tabs') {
        const rule = childrenRule(def, '一段正文')
        if (rule) return rule
      }
      continue
    }
    const rule = childrenRule(def, c.type)
    if (rule) return rule
  }
  return null
}

// ─────────────────────────── 预设展开（糖） ───────────────────────────

/**
 * 预设（KpiCard/LogTable/Compare/Steps）是**糖**，不是第二套渲染器：展开成原语元组之后，
 * 校验/渲染/a11y 全走原语那条路。两条纪律：
 *   · 展开拓扑固定（同一个预设永远长出同一棵树）——否则「同一个信息永远同一个长相」失效；
 *   · 只有通过预设自己的 props 校验才展开（非法 props 报的是 `KpiCard.stats …`，
 *     不是展开后的 `KeyValue.items …` —— 错误必须指着模型写的那一行）。
 *
 * Go 侧 `ExpandPresets` 与本函数逐字同构；`testdata/blocks/300-*.json` 的 `expandsTo`
 * 让「预设展开结果 === 手写原语」成为逐字节断言（`canonicalJson` 相等）。
 */
export function expandPresets(blocks: unknown): unknown[] {
  if (!Array.isArray(blocks)) return []
  return blocks.map((b) => expandPresetValue(b))
}

function expandPresetValue(raw: unknown): unknown {
  const parsed = parseNode(raw)
  if (!parsed.ok) return raw
  const { type, props, children } = parsed
  const preset = blockPreset(type)
  if (preset) {
    const expandable = !children.length && !validatePresetProps(type, preset, props) && !(preset.check?.(props, []) ?? null)
    if (expandable) return expandPresetValue(preset.expand(props))
    return raw
  }
  const kids = children.map((c) => (typeof c === 'string' ? c : expandPresetValue(c)))
  if (Array.isArray(raw)) {
    const out: unknown[] = [raw[0]]
    if (raw.length > 1) out.push(raw[1])
    return out.concat(kids)
  }
  // 对象形态（旧消息回放）："$" + 其余 props + children
  const out: Record<string, unknown> = { $: (raw as Record<string, unknown>)['$'] }
  for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
    if (k === '$' || k === 'children') continue
    out[k] = v
  }
  if ('children' in (raw as Record<string, unknown>) || kids.length) out.children = kids
  return out
}

function presetCardProps(props: Record<string, unknown>): Record<string, unknown> {
  const card: Record<string, unknown> = {}
  for (const k of ['title', 'subtitle']) {
    if (props[k] !== null && props[k] !== undefined) card[k] = props[k]
  }
  return card
}

function expandKpiCard(props: Record<string, unknown>): unknown {
  const kids: unknown[] = [['KeyValue', { items: props.stats, layout: 'grid' }]]
  const alert = props.alert
  if (Array.isArray(alert) && alert.length === 2) kids.push(['Alert', { level: alert[0] }, alert[1]])
  return ['Card', presetCardProps(props), ...kids]
}

function expandLogTable(props: Record<string, unknown>): unknown {
  const table = { cols: props.cols, rows: props.rows, sortable: true, filter: true }
  return ['Card', presetCardProps(props), ['Table', table]]
}

function expandCompare(props: Record<string, unknown>): unknown {
  const row: unknown[] = ['Row', {}]
  const items = Array.isArray(props.items) ? props.items : []
  for (const it of items) {
    if (!Array.isArray(it) || it.length !== 2) continue
    row.push(['Column', {}, ['Heading', { level: 3 }, it[0]], ['Text', {}, it[1]]])
  }
  return ['Card', presetCardProps(props), row]
}

function expandSteps(props: Record<string, unknown>): unknown {
  const list: Record<string, unknown> = { ordered: true }
  if (props.steps !== null && props.steps !== undefined) list.items = props.steps
  return ['Card', presetCardProps(props), ['List', list]]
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
 * 块树没有动作，但 id 必须先留好：S3 的动作消息 `{ui_id, action, data}` 要指向它（`ui_id` 是
 * **块树**的 id，不是某个 blockId —— 同一棵树的多次动作要能按树去重/关联），
 * 而那时再改派生口径就等于让旧消息里的实例凭空换一个 id。
 */
export function deriveBlockTreeId(blockId: string, canonical: string): string {
  const seed = `${typeof blockId === 'string' ? blockId : ''}#${hex8(fnv1a32(typeof canonical === 'string' ? canonical : ''))}`
  return `bt-${hex8(fnv1a32(seed))}`
}
