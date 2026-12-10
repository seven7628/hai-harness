// registry.ts —— 24 个原语的**渲染注册表**（数据驱动的唯一出口）。
//
// S2 追加 7 个只读原语：Table/List/Code/Image/Tabs/Tab/Progress。需要本地态或 hooks 的实现
// （Table 的排序/筛选/分页、Tabs 的切换、Image 的本地资源、Code 的高亮）在 `views.tsx`，
// 这张表只负责「有一块什么类型、它的 props 规则、a11y 声明、降级文案、怎么渲染」。
// **S3 追加 8 个交互原语**（Button/Input/Textarea/Select/Checkbox/Radio/Slider/Switch）：
// 实现在 `interactive.tsx`（有 hooks，所以是 .tsx），这张表只负责把它们接上词表与降级。
// 预设（KpiCard/LogTable/Compare/Steps）**不在这里**：它们在 blockSpec 的规范化阶段
// 展开成原语（`expandPresets`），渲染层永远见不到预设名。
//
// 设计（docs/agentic-ui/40-blocks.md §3.2 / §11）：
//   每个原语必须同时提供 `{type, description, props, validate, a11y, fallback, render}`：
//     · props     —— 校验口径（来自 lib/blockSpec.ts 的词表，**不在这里另写一套**）；
//     · validate  —— props 校验函数（`validateBlockProps` 的偏应用；registry 不另写规则）；
//     · a11y      —— 每块的 role + 可访问名（§8「读屏」）。**语义只在这里声明**：
//                    渲染层（BlockTree → a11y.ts）统一展开到块根元素，`render` 里不许再写
//                    role/aria-label（两套声明必然分叉 —— 2026-12 复核 B3 的原始缺陷就是
//                    「9 处 a11y 定义、零读取」）；正文块返回 `{}`（刻意无角色）。
//     · fallback  —— props 非法时降级成**纯文本**（§8：绝不空白，其余块照常渲染）；
//     · render    —— 原生组件，只用设计 token（AGENTS.md §3），不接受任何样式 prop。
//   「没有 fallback 不许进 registry」（§11 的风险表）。
//
// 文案：`a11y` / `fallback` 的**每个**用户可见串都走注入的 `t`（registry 是纯数据，不
// import i18n —— 渲染层把 `useT()` 传进来）。英文 locale 下读屏念的必须是英文，所以
// 不许在这里留中文字面量（`scripts/test-block-spec.mjs` 有 en 断言）。
//
// 词表是**闭集**：加组件只动这里 + blockSpec.ts 的类型表，工具 schema 一个字节都不变
// （§5；`npm run test:render-ui-schema` 的快照守这条）。
//
// S3 的边界：Table 的排序/筛选、Tabs 的切换、以及 7 个输入控件的打字/拖动仍是**本地态**
//（协议 §6：不持久、不回传），不是动作 —— 只有 Button 会出站（见 interactive.tsx 头注释）。
// 本文件用 `.ts`（不是 `.tsx`）：registry 是**数据 + 纯函数**，没有一处需要 JSX 语法糖。
// 元素用 `h`（createElement）构造，好处是这层不会被「顺手写样式/写状态」污染 ——
// 有交互的组件从 S3 开始就该进 .tsx，而不是往这张表里长。
import { createElement as h, type CSSProperties, type ReactNode } from 'react'
import {
  BLOCK_TYPES,
  validateBlockProps,
  type BlockFailure,
  type BlockNode,
  type BlockPropDef,
  type BlockTypeDef,
} from '../../lib/blockSpec'
import type { BlockA11y, Translator } from './a11y'
import { CodeView, ImageView, TableView, TabsView, narrowCols, narrowRows } from './views'
import { ButtonView, CheckboxView, InputView, RadioView, SelectView, SliderView, SwitchView, TextareaView } from './interactive'

/** 渲染一个块时拿到的三样东西（子块已由 BlockTree 递归渲染好）。 */
export interface BlockRenderArgs {
  node: BlockNode
  /** 该块的正文 = **所有**字符串子节点按文档顺序空行 join；没有就是 null（W15-B2）。 */
  body: string | null
  /** 子块（已渲染成 React 节点）。 */
  children: ReactNode
  /** 正文渲染器（BlockTree 注入：Text/Alert 用 markdown，其余用纯文本）。 */
  renderText: (text: string) => ReactNode
  /**
   * 逐个子节点渲染成的节点数组（顺序 = 文档顺序；字符串子节点已渲染成正文块）。
   * 大多数容器直接用 `children`（铺成一列）；`List`/`Tabs` 要按**项**处理（li / 页签），
   * 所以给数组。两者是同一批元素（`children` 就是它包成的 fragment，不重复构造）。
   */
  parts: ReactNode[]
  /** 当前 locale 的 t（有本地态/需要可访问名的组件用它，registry 不 import i18n）。 */
  t: Translator
}

export interface BlockRegistryEntry {
  type: string
  /** 一句话：这块是干什么的（读者/dev 视角，不是模型提示词）。 */
  description: string
  /** props 校验口径（与 Go 同一张表；registry 不另写一套）。 */
  props: readonly BlockPropDef[]
  /** props 校验函数：非法返回错误（渲染层据此改用 fallback，绝不空白）。 */
  validate: (props: Record<string, unknown>) => BlockFailure | null
  /** 无障碍声明：role 随内容变（Alert 的 error 用 role=alert）；`{}` = 刻意无角色。 */
  a11y: (node: BlockNode, t: Translator) => BlockA11y
  /** props 非法时的纯文本降级（§8）：说清这块本来是什么、里面有什么。 */
  fallback: (props: Record<string, unknown>, t: Translator) => string
  render: (args: BlockRenderArgs) => ReactNode
}

/** 从词表取某个类型的定义（一处定义，两处引用）。 */
const defOf = (type: string): BlockTypeDef => BLOCK_TYPES.find((t) => t.name === type) as BlockTypeDef

/** 从词表取某个类型的 props 声明（一处定义，两处引用）。 */
const propsOf = (type: string): readonly BlockPropDef[] => defOf(type).props

/** 该类型的 props 校验器（`validateBlockProps` 的偏应用 —— 规则只有一份）。 */
const validateOf = (type: string) => (props: Record<string, unknown>) => validateBlockProps(defOf(type), props)

const str = (v: unknown): string => (typeof v === 'string' ? v : '')
const gapOf = (v: unknown): string => (v === 's' || v === 'l' ? v : 'm')
const cls = (...xs: (string | false | undefined)[]) => xs.filter(Boolean).join(' ')

/** Heading 的语义层级（2/3/4，默认 3）：a11y 与 render **共用**这一个判定。 */
const headingLevel = (node: BlockNode): number =>
  node.props.level === 2 || node.props.level === 4 ? (node.props.level as number) : 3

/** KeyValue 的 items 窄化（校验已过；渲染只做防御性读取，不重写规则）。 */
function kvItems(v: unknown): [string, string][] {
  if (!Array.isArray(v)) return []
  return v.filter((p): p is [string, string] => Array.isArray(p) && p.length === 2 && typeof p[0] === 'string' && typeof p[1] === 'string')
}

/** gap 只有 s|m|l（§4 第三条）：默认 m，非法值按 m（校验层已拒绝，这里只是防御）。 */
const gapStack = (children: ReactNode, gap: string, className = 'blk-stack') =>
  h('div', { className, 'data-gap': gap }, children)


/** List.items 的窄化（[[text,detail?]]；校验已过，这里只做防御性读取）。 */
function listItems(v: unknown): [string, string?][] {
  if (!Array.isArray(v)) return []
  return v
    .filter((it): it is unknown[] => Array.isArray(it) && it.length >= 1 && it.length <= 2 && typeof it[0] === 'string')
    .map((it) => [it[0] as string, typeof it[1] === 'string' ? it[1] : undefined])
}

/**
 * 交互原语的块根：外面包一层 `.blk-ctl`（**实 DOM 元素**），控件本身在里层。
 *
 * 为什么必须有这层：`withBlockA11y` 用 `cloneElement` 把 `data-a11y`/role 挂到块根上，
 * 而挂在**组件元素**（`h(ButtonView,…)`）上会变成 props 被丢掉 —— 这正是 S1 踩过的坑
 * （见上面 Table 的注释）。包一层 div 是「块根 = 真实 DOM」的最小代价，也顺手成了
 * `disabled` 态的样式锚点（`.blk-ctl > *`）。
 */
const controlRoot =
  (view: (p: { props: Record<string, unknown> }) => ReactNode) =>
  ({ node }: BlockRenderArgs) =>
    h('div', { className: 'blk-ctl', 'data-blk-control': node.type }, h(view as never, { props: node.props } as never))

/** Progress 的百分比（校验已过：0-100 整数；渲染只做防御性夹取）。 */
function progressValue(v: unknown): number {
  const n = typeof v === 'number' && Number.isFinite(v) ? v : 0
  return Math.min(100, Math.max(0, Math.round(n)))
}

export const BLOCK_REGISTRY: ReadonlyMap<string, BlockRegistryEntry> = new Map(
  (
    [
      {
        type: 'Card',
        description: '带标题/副标题的卡面容器；一块界面通常从一个 Card 开始。',
        props: propsOf('Card'),
        validate: validateOf('Card'),
        a11y: () => ({ role: 'group' }),
        fallback: (p, t) => [t('blocks.fallback.card'), str(p.title), str(p.subtitle)].filter(Boolean).join(' · '),
        render: ({ node, children }: BlockRenderArgs) => {
          const title = str(node.props.title)
          const subtitle = str(node.props.subtitle)
          const hd =
            title || subtitle
              ? h(
                  'header',
                  { className: 'blk-card-hd' },
                  title ? h('div', { className: 'blk-card-title', key: 't' }, title) : null,
                  subtitle ? h('div', { className: 'blk-card-sub', key: 's' }, subtitle) : null,
                )
              : null
          return h('section', { className: 'blk-card' }, hd, gapStack(children, gapOf(node.props.gap)))
        },
      },
      {
        type: 'Row',
        description: '横向并排；容器 ≤560px 时自动折成列（container query）。',
        props: propsOf('Row'),
        validate: validateOf('Row'),
        a11y: (_node, t) => ({ role: 'group', label: t('blocks.a11y.row') }),
        fallback: (_p, t) => t('blocks.fallback.row'),
        render: ({ node, children }: BlockRenderArgs) =>
          h('div', { className: 'blk-row', 'data-gap': gapOf(node.props.gap) }, children),
      },
      {
        type: 'Column',
        description: '纵向堆叠（默认布局；显式写出来是为了给一个分组一个可访问名）。',
        props: propsOf('Column'),
        validate: validateOf('Column'),
        a11y: (_node, t) => ({ role: 'group', label: t('blocks.a11y.column') }),
        fallback: (_p, t) => t('blocks.fallback.column'),
        render: ({ node, children }: BlockRenderArgs) =>
          h('div', { className: 'blk-col', 'data-gap': gapOf(node.props.gap) }, children),
      },
      {
        type: 'Text',
        description: '一段正文（markdown）；正文也可以直接写成父块的字符串子节点。',
        props: propsOf('Text'),
        validate: validateOf('Text'),
        // 刻意**不给** role（2026-12 复核 B3 的决定）：正文块包上 `role="generic"` 会让
        // 读屏把每段话当成一个独立区域播报，打断连续朗读的节奏。没有 role 的 div 本来
        // 就是正文的语义，`data-a11y="none"` 明确宣告「这不是漏了」（见 a11y.ts）。
        a11y: () => ({}),
        fallback: (_p, t) => t('blocks.fallback.text'),
        render: ({ body, renderText }: BlockRenderArgs) =>
          h('div', { className: 'blk-text' }, body ? renderText(body) : null),
      },
      {
        type: 'Heading',
        description: '小节标题（level 2/3/4，默认 3）；一块界面里最多两三级。',
        props: propsOf('Heading'),
        validate: validateOf('Heading'),
        a11y: (node) => ({ role: 'heading', level: headingLevel(node) }),
        fallback: (_p, t) => t('blocks.fallback.heading'),
        render: ({ node, body }: BlockRenderArgs) => {
          const level = headingLevel(node)
          // DOM 层级比视觉层级低一档（对话里 h1/h2 属于页面标题），aria-level 说真话
          // （aria-level 由 a11y 统一挂上，这里只决定标签）。
          const tag = level === 2 ? 'h3' : level === 4 ? 'h5' : 'h4'
          return h(tag, { className: 'blk-h' }, body ?? '')
        },
      },
      {
        type: 'Badge',
        description: '一枚状态徽标（tone: neutral/accent/success/warning/danger）。',
        props: propsOf('Badge'),
        validate: validateOf('Badge'),
        a11y: () => ({ role: 'note' }),
        fallback: (_p, t) => t('blocks.fallback.badge'),
        render: ({ node, body }: BlockRenderArgs) =>
          h('span', { className: 'blk-badge', 'data-tone': str(node.props.tone) || 'neutral' }, body ?? ''),
      },
      {
        type: 'Divider',
        description: '一条分隔线（叶子，不接受子节点）。',
        props: propsOf('Divider'),
        validate: validateOf('Divider'),
        a11y: () => ({ role: 'separator' }),
        fallback: (_p, t) => t('blocks.fallback.divider'),
        render: () => h('hr', { className: 'blk-hr' }),
      },
      {
        type: 'KeyValue',
        description:
          '标签 → 值的数据（[[label,value]]）；layout=rows 逐行（设置页式），layout=grid 横向指标组（KPI：数值大字、2-4 列、无分隔线）。',
        props: propsOf('KeyValue'),
        validate: validateOf('KeyValue'),
        a11y: (node, t) => ({
          role: 'group',
          label: node.props.layout === 'grid' ? t('blocks.a11y.statgrid') : t('blocks.a11y.keyvalue'),
        }),
        fallback: (p, t) =>
          kvItems(p.items)
            .map(([k, v]) => `${k}: ${v}`)
            .join(t('blocks.kvSep')) || t('blocks.fallback.keyvalue'),
        render: ({ node }: BlockRenderArgs) => {
          const items = kvItems(node.props.items)
          return h(
            'dl',
            { className: 'blk-kv', 'data-layout': node.props.layout === 'grid' ? 'grid' : 'rows' },
            items.map(([label, value], i) =>
              h(
                'div',
                { className: cls('blk-kv-row'), key: i },
                h('dt', { className: 'blk-kv-k' }, label),
                h('dd', { className: 'blk-kv-v' }, value),
              ),
            ),
          )
        },
      },
      {
        type: 'Alert',
        description: '一条提示（level: info/warn/error，默认 info）；error 用 role=alert。',
        props: propsOf('Alert'),
        validate: validateOf('Alert'),
        a11y: (node) => ({ role: str(node.props.level) === 'error' ? 'alert' : 'status' }),
        fallback: (p) => [`[${str(p.level) || 'info'}]`, str(p.title)].filter(Boolean).join(' '),
        render: ({ node, body, renderText }: BlockRenderArgs) => {
          const level = node.props.level === 'warn' || node.props.level === 'error' ? node.props.level : 'info'
          const title = str(node.props.title)
          return h(
            'div',
            { className: 'blk-alert', 'data-level': level },
            title ? h('div', { className: 'blk-alert-t', key: 't' }, title) : null,
            body ? h('div', { className: 'blk-alert-b', key: 'b' }, renderText(body)) : null,
          )
        },
      },
      // ── S2：Table / List / Code / Image / Tabs / Tab / Progress ──────────
      {
        type: 'Table',
        description: '吃数据的表格：cols=[[label]]（key 可省）或 [[key,label]]、rows 按列顺序；排序/筛选/分页都在本地（不回传）。',
        props: propsOf('Table'),
        validate: validateOf('Table'),
        // 表必须有名字 —— 但名字只由 `<caption>` 提供（2026-12 复核 W15-S9）。
        //
        // 过去这里给块根 `role=group` + `aria-label`，表格自己又有 `<caption>`：读屏在
        // 「数据表」那一块会念两遍（group 的名字 + 表格的名字），而两个来源还可能不一致
        // （group 用 props.caption，caption 却可能是翻译兜底名）。**两者同源**才是对的：
        // 表格的可访问名 === `<caption>`，块根只是一个无名的分组。
        a11y: () => ({ role: 'group' }),
        fallback: (p, t) => {
          const cols = narrowCols(p.cols).map(({ label }) => label)
          const first = narrowRows(p.rows)[0] ?? []
          return [t('blocks.fallback.table'), cols.join(' / '), first.join(' / ')].filter(Boolean).join(' · ')
        },
        // 块根是这层 div（a11y 的 role/aria 由 withBlockA11y 挂在**真 DOM 元素**上，
        // 挂在 <TableView> 这种组件元素上会变成 props 被丢掉）。
        render: ({ node, t }: BlockRenderArgs) =>
          h(
            'div',
            { className: 'blk-table-wrap' },
            h(TableView, {
              cols: narrowCols(node.props.cols),
              rows: narrowRows(node.props.rows),
              sortable: node.props.sortable === true,
              filter: node.props.filter === true,
              caption: str(node.props.caption),
              t,
            }),
          ),
      },
      {
        type: 'List',
        description: '列表（ordered 布尔）：items=[[text,detail?]] 或字符串子节点皆可。',
        props: propsOf('List'),
        validate: validateOf('List'),
        a11y: (_node, t) => ({ role: 'list', label: t('blocks.a11y.list') }),
        fallback: (p, t) =>
          [t('blocks.fallback.list'), listItems(p.items).map(([text]) => text).join(t('blocks.kvSep'))].filter(Boolean).join(' '),
        render: ({ node, parts }: BlockRenderArgs) => {
          const items = listItems(node.props.items)
          const lis = [
            ...items.map(([text, detail], i) =>
              h(
                'li',
                { className: 'blk-li', key: `i-${i}` },
                h('span', { className: 'blk-li-t', key: 't' }, text),
                detail ? h('span', { className: 'blk-li-d', key: 'd' }, detail) : null,
              ),
            ),
            ...parts.map((part, i) => h('li', { className: 'blk-li', key: `p-${i}` }, part)),
          ]
          // 有序/无序只换标签（role=list 由 a11y 统一给；这里不写第二套）。
          return h(node.props.ordered === true ? 'ol' : 'ul', { className: 'blk-list' }, lis)
        },
      },
      {
        type: 'Code',
        description: '一段代码（language + code）；高亮复用 markdown 的 CodeBlock（不新开引擎）。',
        props: propsOf('Code'),
        validate: validateOf('Code'),
        a11y: (node, t) => ({ role: 'group', label: [t('blocks.a11y.code'), str(node.props.language)].filter(Boolean).join(' · ') }),
        fallback: (p, t) => [t('blocks.fallback.code'), str(p.language)].filter(Boolean).join(' '),
        render: ({ node }: BlockRenderArgs) =>
          h('div', { className: 'blk-code' }, h(CodeView, { code: str(node.props.code), language: str(node.props.language) || undefined })),
      },
      {
        type: 'Image',
        description: '一张图（src + alt 必填）；本地/远程判定与失败原因复用 markdown 的图片策略。',
        props: propsOf('Image'),
        validate: validateOf('Image'),
        // 块根**刻意无角色**：可访问名来自 `<img alt>`（标准做法；缺 alt 在 props 校验就拒了）。
        // 不能再给块根叠一层 role=img + aria-label —— 那会让读屏在同一张图上念两遍
        //（wrapper 一个 img、内层 <img> 一个 img），正确性反而更差。
        a11y: () => ({}),
        fallback: (p, t) => [t('blocks.fallback.image'), str(p.alt) || str(p.src)].filter(Boolean).join(' '),
        render: ({ node }: BlockRenderArgs) =>
          h('span', { className: 'blk-img' }, h(ImageView, { src: str(node.props.src), alt: str(node.props.alt), title: str(node.props.title) || undefined })),
      },
      {
        type: 'Tabs',
        description: '页签容器（只吃 Tab；切换是本地态，不持久、不回传）。',
        props: propsOf('Tabs'),
        validate: validateOf('Tabs'),
        a11y: (_node, t) => ({ role: 'group', label: t('blocks.a11y.tabs') }),
        fallback: (_p, t) => t('blocks.fallback.tabs'),
        render: ({ node, parts, t }: BlockRenderArgs) => {
          const tabs = node.children.flatMap((c, i) =>
            typeof c === 'string' ? [] : [{ label: str(c.props.label), content: parts[i] }],
          )
          return h('div', { className: 'blk-tabs' }, h(TabsView, { tabs, t }))
        },
      },
      {
        type: 'Tab',
        description: '一个页签（label + 内容子块）；由 Tabs 统一管可见性。',
        props: propsOf('Tab'),
        validate: validateOf('Tab'),
        // 刻意无角色：面板语义（tabpanel/id/aria-labelledby/hidden）由 Tabs 的 wrapper 统一给
        //（Tab 的根是组件元素，父层 clone 不到 DOM；重复声明会让读屏念两层面板）。
        a11y: () => ({}),
        fallback: (p, t) => [t('blocks.fallback.tab'), str(p.label)].filter(Boolean).join(' '),
        render: ({ children }: BlockRenderArgs) => h('div', { className: 'blk-tabpane' }, children),
      },
      {
        type: 'Progress',
        description: '进度条（value 0-100 + 可选 label）；role=progressbar + aria-valuenow。',
        props: propsOf('Progress'),
        validate: validateOf('Progress'),
        a11y: (node, t) => ({
          role: 'progressbar',
          label: str(node.props.label) || t('blocks.a11y.progress'),
          valueNow: progressValue(node.props.value),
          valueMin: 0,
          valueMax: 100,
        }),
        fallback: (p, t) => [t('blocks.fallback.progress'), str(p.value) ? `${p.value}%` : ''].filter(Boolean).join(' '),
        render: ({ node }: BlockRenderArgs) => {
          const value = progressValue(node.props.value)
          const label = str(node.props.label)
          return h(
            'div',
            { className: 'blk-progress', 'data-value': String(value) },
            h(
              'div',
              { className: 'blk-progress-hd' },
              label ? h('span', { className: 'blk-progress-label' }, label) : null,
              h('span', { className: 'blk-progress-val' }, `${value}%`),
            ),
            // 宽度**不写在 style 里**（W15-S10）：值是 `data-value`（可断言、可读），
            // 到像素的换算是 CSS 的活（`width: calc(var(--v) * 1%)`）。`--v` 是这一个
            // 数据点的唯一内联通道 —— 已夹到 0-100 的整数，不是逃逸面（没有用户字符串）。
            h(
              'div',
              { className: 'blk-progress-track' },
              h('div', { className: 'blk-progress-fill', style: { '--v': value } as CSSProperties }),
            ),
          )
        },
      },
      // ── S3：8 个交互原语（§3.2 的「输入」组）──────────────────────────────
      //
      // a11y 全部返回 `{}`（刻意无角色），语义在**控件自己**身上：原生 `<button>`、
      // `role=slider`/`role=switch`/`role=radiogroup`、`<label for>` 关联。为什么不在块根
      // 再声明一遍：块根是个 wrapper，叠一层 role 会让读屏把同一个控件念两遍
      //（与 Image/Tab 同一条理由，见 a11y.ts 的「一处定义、一处展开」）。
      {
        type: 'Button',
        description: '按钮（action 必填）；submit=own 只发自己的 payload，collect 收集同一棵树里所有带 name 的输入值。动作只进待发送条，永不自动发送。',
        props: propsOf('Button'),
        validate: validateOf('Button'),
        a11y: () => ({}),
        fallback: (p, t) => [t('blocks.fallback.button'), str(p.label), str(p.action) ? `#${str(p.action)}` : ''].filter(Boolean).join(' '),
        render: controlRoot(ButtonView),
      },
      {
        type: 'Input',
        description: '单行输入（label 必填；name 决定 collect 的键）。本地态：刷新即失、不回传。',
        props: propsOf('Input'),
        validate: validateOf('Input'),
        a11y: () => ({}),
        fallback: (p, t) => [t('blocks.fallback.input'), str(p.label)].filter(Boolean).join(' '),
        render: controlRoot(InputView),
      },
      {
        type: 'Textarea',
        description: '多行输入（rows 2-8，缺省 3）；本地态，不回传。',
        props: propsOf('Textarea'),
        validate: validateOf('Textarea'),
        a11y: () => ({}),
        fallback: (p, t) => [t('blocks.fallback.textarea'), str(p.label)].filter(Boolean).join(' '),
        render: controlRoot(TextareaView),
      },
      {
        type: 'Select',
        description: '下拉选择（options=[[value,label]] 1-8）；本地态，不回传。',
        props: propsOf('Select'),
        validate: validateOf('Select'),
        a11y: () => ({}),
        fallback: (p, t) => [t('blocks.fallback.select'), str(p.label)].filter(Boolean).join(' '),
        render: controlRoot(SelectView),
      },
      {
        type: 'Checkbox',
        description: '单个复选框（label 就是它旁边那句话）；本地态，不回传。',
        props: propsOf('Checkbox'),
        validate: validateOf('Checkbox'),
        a11y: () => ({}),
        fallback: (p, t) => [t('blocks.fallback.checkbox'), str(p.label)].filter(Boolean).join(' '),
        render: controlRoot(CheckboxView),
      },
      {
        type: 'Radio',
        description: '单选组（name 必填 = 组名，options=[[value,label]] 2-8）；本地态，不回传。',
        props: propsOf('Radio'),
        validate: validateOf('Radio'),
        a11y: () => ({}),
        fallback: (p, t) => [t('blocks.fallback.radio'), str(p.label) || str(p.name)].filter(Boolean).join(' '),
        render: controlRoot(RadioView),
      },
      {
        type: 'Slider',
        description: '滑块（min/max/step/value，value 必须在区间内）；本地态，不回传。',
        props: propsOf('Slider'),
        validate: validateOf('Slider'),
        a11y: () => ({}),
        fallback: (p, t) => [t('blocks.fallback.slider'), str(p.label)].filter(Boolean).join(' '),
        render: controlRoot(SliderView),
      },
      {
        type: 'Switch',
        description: '开关（role=switch + aria-checked）；本地态，不回传。',
        props: propsOf('Switch'),
        validate: validateOf('Switch'),
        a11y: () => ({}),
        fallback: (p, t) => [t('blocks.fallback.switch'), str(p.label)].filter(Boolean).join(' '),
        render: controlRoot(SwitchView),
      },
    ] as BlockRegistryEntry[]
  ).map((e) => [e.type, e]),
)

/** 取一个类型的注册项；未知类型返回 undefined（渲染层的 `<details>` 降级靠它）。 */
export function blockEntry(type: string): BlockRegistryEntry | undefined {
  return BLOCK_REGISTRY.get(type)
}
