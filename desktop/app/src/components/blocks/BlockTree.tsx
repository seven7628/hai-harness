// BlockTree.tsx —— 块树的渲染（S1 只读 → S3 起可交互）。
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
//
// S3：这里也是**唯一的上下文提供点**（`ctx.ts` 的 BlockTreeContext）——树 id、可交互开关、
// 会话归属、树根 DOM（collect 的读取入口）与 `stage`（动作的唯一出口 = 待发送条）。
// 为什么放在这里：块层（registry/interactive）必须与「宿主是谁」无关（手机包/只读面复用
// 同一批组件），而 `stage` 走的是宿主 seam（`useHostPanelsActions`）。
import { memo, useMemo, useRef, type ReactNode } from 'react'
import { Markdown } from '../markdown'
import {
  blockTypeDef,
  canonicalJson,
  validateBlockNode,
  type BlockErrorCode,
  type BlockNode,
} from '../../lib/blockSpec'
import { BLOCK_ACTION_KIND } from '../../lib/widgetSpec'
import { useHostPanelsActions } from '../../host/panels'
import { useT } from '../../i18n'
import { NO_A11Y, withBlockA11y } from './a11y'
import { blockEntry } from './registry'
import { BlockTreeContext, type BlockStageRequest } from './ctx'
import './blocks.css'

/** 正文渲染器：Text/Alert 走 markdown（与转录正文同一套排版），Badge/Heading 用纯文本。 */
const renderText = (text: string): ReactNode => <Markdown text={text} />

/** 一个块的渲染（含三种降级）。导出是为了单测/探针能单独钉住某一档。 */
export const BlockView = memo(function BlockView({ node }: { node: BlockNode }) {
  const t = useT()
  const def = blockTypeDef(node.type)
  const entry = blockEntry(node.type)
  // 正文 = **所有**字符串子节点（空行 join）。`children: 'text'` 的块允许多段正文
  // （`["Alert",{},"第一段","第二段"]`）：规范化阶段已经 join 成一段，这里再兜一次底 ——
  // 宽容模式（旧消息/别处来的树）不经过规范化，过去 `find` 只取第一段，其余静默消失（W15-B2）。
  const texts = node.children.filter((c): c is string => typeof c === 'string')
  const body = texts.length ? texts.join('\n\n') : null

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
  /**
   * 块树实例 id（`deriveBlockTreeId`）= 动作消息的 `ui_id`。
   *
   * 为什么是**树**的 id 而不是某个 blockId：同一棵树的多次动作要能按树去重/关联
   * （一棵卡片里三个按钮，读者点的是「这张卡上的哪一颗」），而 blockId 只是消息块。
   */
  treeId?: string
  /** 是否可交互（缺省 false = 只读：控件 disabled、点击不 stage）。 */
  interactive?: boolean
  /** 归属会话（动作落点；空 = 没有落点，控件仍旧 disabled）。 */
  sessionId?: string
  /** 消息块 id（待发送条上的「来自哪一块」）。 */
  blockId?: string
}

/** 块树根：`container-type` 宿主 —— 窄容器里 Row 折列由 CSS 按**自身宽度**判（§8）。 */
export const BlockTree = memo(function BlockTree({ nodes, treeId, interactive = false, sessionId, blockId }: BlockTreeProps) {
  const host = useHostPanelsActions()
  const rootRef = useRef<HTMLElement | null>(null)
  // 没有会话归属 = 动作无处可去（协议 §10「没有 scope 就按只读处理」）。
  const live = interactive && Boolean(sessionId)
  const ctx = useMemo(
    () => ({
      treeId: treeId ?? '',
      interactive: live,
      ...(sessionId ? { sessionId } : {}),
      ...(blockId ? { blockId } : {}),
      rootRef,
      /**
       * 动作的唯一出口：宿主 seam 的 `stageWidgetAction`（= 待发送条）。
       *
       * `kind: "block"` 是协议 §7 的**新值**（动作消息形状一字不改）：data 是一棵树的
       * 控件值快照，与 choice/text 的语义不同，消费方必须能分辨（见 widgetSpec 的词表）。
       * 这里**绝不**调 `ask()`：通道 ② 永远不推进回合。
       */
      stage: (req: BlockStageRequest) => {
        host.stageWidgetAction({
          sessionId,
          blockId,
          uiId: treeId ?? '',
          kind: BLOCK_ACTION_KIND,
          action: req.action,
          text: req.text,
          /**
           * **块动作永远带 data**（最少 `{}`），与组件动作的「没有 payload 就不写」不同。
           *
           * 为什么：块动作的 `data` 是「读者填了什么」的那一半，模型要能分清「点了、
           * 什么都没填」与「这条消息没有结构化附注」。而渲染层拼消息时正是按
           * `data !== undefined` 决定要不要附 §7 尾行 —— 省掉它会让一个 own 按钮发出的
           * 消息**没有 ui_id**，chip 与 deriveWidgetState 全部失联。
           */
          data: req.data === undefined ? {} : req.data,
        })
      },
    }),
    [host, treeId, live, sessionId, blockId],
  )
  return (
    <BlockTreeContext.Provider value={ctx}>
      <div
        className="blk-tree"
        data-block-tree={treeId ?? ''}
        /* 稳定身份（= 消息块 id，**不随内容变**）：探针/回归用它数「这棵树有没有被卸载重建」。
           与 `data-block-tree` 分工：那个是内容寻址的实例 id（动作消息的 ui_id，内容变了就该变），
           这个只回答「还是不是同一棵树」。没有 blockId 时退到实例 id（仍是稳定的那一个）。 */
        data-block-tree-id={blockId ?? treeId ?? ''}
        data-interactive={live ? '' : undefined}
        ref={rootRef as React.RefObject<HTMLDivElement>}
      >
        <BlockChildren nodes={nodes} />
      </div>
    </BlockTreeContext.Provider>
  )
})
