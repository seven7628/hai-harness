// BlockTree.tsx —— 块树的渲染（S1：只读）。
//
// 三条降级路径（docs/agentic-ui/40-blocks.md §8，硬要求，**绝不空白**）：
//   ① 未知类型（老消息里的 `Table`、S1 还没做的 `Tabs`、别处来的树）
//      → `<details>` 里放原始 payload + 一枚「未支持的块：Foo」chip；
//   ② props 非法（枚举写错、混进了 style …）
//      → **该块**降级为 `fallback(props)` 纯文本，兄弟块与子树照常渲染；
//   ③ 结构坏了（形状/环/超深/超限）→ 由调用方（RenderUiPanel）**整块**降级为代码块
//      （沿用 S-9 的规则：与其画一个半截的界面，不如让读者看原文）。
//
// 设计纪律（AGENTS.md §3）：只用 design tokens（paper/ink/ink-line/radius/ease/font-ui…），
// 三个圆角档 8/10/12，焦点环 `--focus-ring`，颜色永远**双重编码**（状态点 + 文案）。
// 窄容器折列由 blocks.css 的 container query 承担（同 `.composer-strip` 的做法）。
//
// 无障碍（2026-12 复核 B3）：role / aria-label / aria-level **只在这里展开**（`a11y.ts`
// 的 `withBlockA11y` + 各块的 `entry.a11y(node, t)`）；`registry` 的 `render` 只管长相。
// 降级块（未知类型 / props 非法）与正文串用 `NO_A11Y` 明确宣告「刻意无角色」，
// 而不是留一个「忘没忘给 role」看不出来的空元素。
import { memo, type ReactNode } from 'react'
import { Markdown } from '../markdown'
import {
  blockTypeDef,
  canonicalJson,
  validateBlockNode,
  type BlockErrorCode,
  type BlockNode,
} from '../../lib/blockSpec'
import { useT } from '../../i18n'
import { NO_A11Y, withBlockA11y } from './a11y'
import { blockEntry } from './registry'
import './blocks.css'

/** 正文渲染器：Text/Alert 走 markdown（与转录正文同一套排版），Badge/Heading 用纯文本。 */
const renderText = (text: string): ReactNode => <Markdown text={text} />

/** 一个块的渲染（含三种降级）。导出是为了单测/探针能单独钉住某一档。 */
export const BlockView = memo(function BlockView({ node }: { node: BlockNode }) {
  const t = useT()
  const def = blockTypeDef(node.type)
  const entry = blockEntry(node.type)
  const body = node.children.find((c): c is string => typeof c === 'string') ?? null

  // ① 未知类型：原始 payload + chip，**不留空白**。
  if (!def || !entry) {
    const raw = canonicalJson(node) ?? JSON.stringify(node)
    return (
      <details className="blk-unsupported" data-block={node.type} {...NO_A11Y}>
        <summary>
          <span className="blk-chip">{`${t('blocks.unsupported')}${node.type}`}</span>
          <span className="blk-chip-hint">{t('blocks.raw')}</span>
        </summary>
        <pre className="blk-raw">{raw}</pre>
      </details>
    )
  }

  // ② props / 子节点策略非法：该块降级为纯文本；容器仍渲染子树（内容不能凭空消失）。
  const bad = validateBlockNode(node)
  if (bad) {
    const kids = def.children === 'any' ? node.children : []
    return (
      <div className="blk-fallback" data-code={bad.code satisfies BlockErrorCode} title={bad.message} {...NO_A11Y}>
        <p className="blk-fallback-text">
          {entry.fallback(node.props, t)}
          {body ? ` ${body}` : ''}
        </p>
        <p className="blk-fallback-note">{t('blocks.fallback')}</p>
        {kids.length ? <BlockChildren nodes={kids} /> : null}
      </div>
    )
  }

  // 容器（children: any）：字符串子节点就是一段正文，**按文档顺序**与块子节点铺在一起
  // （§2：`["Card",{},"一句话"]` 等价于在 Card 里放一段 Text）。
  // 叶子（text/none）：正文走 `body`，由该块自己的 render 摆位置。
  //
  // `parts` 是逐个子节点渲染出的**同一批**元素（`children` 就是它包成的 fragment）：
  // List/Tabs 要按项处理（li / 页签），不能拿到一个糊在一起的 fragment。
  const parts = childrenParts(node.children)
  return (
    <>
      {withBlockA11y(
        entry.render({ node, body, parts, children: <>{parts}</>, renderText, t }),
        entry.a11y(node, t),
      )}
    </>
  )
})

/**
 * 子节点列表：字符串 = 一段正文，数组 = 一个块（顺序即文档顺序）。
 *
 * `!nodes.length → null` 现在**不可达**：S2 起「至少 1 个块」是两端的硬校验
 * （Go `Validate` / TS `normalizeBlockTree` 都报 bad_shape），渲染层拿到的一定非空。
 * 保留这一行纯粹是 React 组件的防御（空数组不该抛），不是一条可走的产品路径。
 */
function BlockChildren({ nodes }: { nodes: (BlockNode | string)[] }) {
  if (!nodes.length) return null
  return <>{childrenParts(nodes)}</>
}

/**
 * 逐个子节点渲染成节点数组（与 `BlockChildren` 同一批元素，不重复构造）。
 *
 * 为什么需要数组：`List` 要把每一项包进 `<li>`、`Tabs` 要把每个 `Tab` 变成页签面板 ——
 * 只给一个 fragment 的话，容器拿不到「项」的边界，只能再渲染一遍子树（两套实例）。
 */
function childrenParts(nodes: (BlockNode | string)[]): ReactNode[] {
  return nodes.map((n, i) =>
    typeof n === 'string' ? (
      // 字符串子节点等价于一个正文块：同样**刻意无角色**（见 a11y.ts 的说明）。
      <div className="blk-text" key={`t-${i}`} {...NO_A11Y}>
        {renderText(n)}
      </div>
    ) : (
      <BlockView node={n} key={`${n.type}-${i}`} />
    ),
  )
}

export interface BlockTreeProps {
  /** 已规范化的块列表（`normalizeBlockTree` 的 value —— 这里不做形状判断）。 */
  nodes: BlockNode[]
  /** 块树实例 id（`deriveBlockTreeId`）：S1 没有动作，但 id 先留好（S3 的动作消息指向它）。 */
  treeId?: string
}

/** 块树根：`container-type` 宿主 —— 窄容器里 Row 折列由 CSS 按**自身宽度**判（§8）。 */
export const BlockTree = memo(function BlockTree({ nodes, treeId }: BlockTreeProps) {
  return (
    <div className="blk-tree" data-block-tree={treeId ?? ''}>
      <BlockChildren nodes={nodes} />
    </div>
  )
})
