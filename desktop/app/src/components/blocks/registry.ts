// registry.ts —— S1 的 9 个只读原语的**渲染注册表**（数据驱动的唯一出口）。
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
// S1 明确不做：`Table`/`List`/`Code`/`Image`（S2）、`Button/Input/…`（S3）、`Tabs/Tab`（S2）。
// 没有交互就没有本地态、没有动作回传 —— 这一层是纯展示。
// 本文件用 `.ts`（不是 `.tsx`）：registry 是**数据 + 纯函数**，没有一处需要 JSX 语法糖。
// 元素用 `h`（createElement）构造，好处是这层不会被「顺手写样式/写状态」污染 ——
// 有交互的组件从 S3 开始就该进 .tsx，而不是往这张表里长。
import { createElement as h, type ReactNode } from 'react'
import {
  BLOCK_TYPES,
  validateBlockProps,
  type BlockFailure,
  type BlockNode,
  type BlockPropDef,
  type BlockTypeDef,
} from '../../lib/blockSpec'
import type { BlockA11y, Translator } from './a11y'

/** 渲染一个块时拿到的三样东西（子块已由 BlockTree 递归渲染好）。 */
export interface BlockRenderArgs {
  node: BlockNode
  /** 该块的第一个字符串子节点（= 正文）；没有就是 null。 */
  body: string | null
  /** 子块（已渲染成 React 节点）。 */
  children: ReactNode
  /** 正文渲染器（BlockTree 注入：Text/Alert 用 markdown，其余用纯文本）。 */
  renderText: (text: string) => ReactNode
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
        description: '一排「标签 → 值」数据（[[label,value]]）；S1 的 token 收益主要来自它。',
        props: propsOf('KeyValue'),
        validate: validateOf('KeyValue'),
        a11y: (_node, t) => ({ role: 'group', label: t('blocks.a11y.keyvalue') }),
        fallback: (p, t) =>
          kvItems(p.items)
            .map(([k, v]) => `${k}: ${v}`)
            .join(t('blocks.kvSep')) || t('blocks.fallback.keyvalue'),
        render: ({ node }: BlockRenderArgs) => {
          const items = kvItems(node.props.items)
          return h(
            'dl',
            { className: 'blk-kv' },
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
    ] as BlockRegistryEntry[]
  ).map((e) => [e.type, e]),
)

/** 取一个类型的注册项；未知类型返回 undefined（渲染层的 `<details>` 降级靠它）。 */
export function blockEntry(type: string): BlockRegistryEntry | undefined {
  return BLOCK_REGISTRY.get(type)
}
