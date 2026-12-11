// RenderUiPanel.tsx —— `render_ui` 工具调用在转录里的**就地**渲染（不是通用工具行）。
//
// 为什么单独一个面板（照 ask_user 的 AskUserQuestionPanel 的判据）：
//   通用工具行回答的是「模型干了什么」（参数 + 输出 + 耗时），而 render_ui 的产物是一块
//   界面 —— 把它塞进折叠的 <pre> 里等于读者要自己读 JSON 才能看见图。
//
// 作用域（协议 §10 / 40-blocks.md §8）：**只有主会话正文渲染块树**。
//   子智能体转录、任务卡、文件预览、Hub 等只读面必须渲染成代码块（S-9 那条规则的推论：
//   一个点了没反应、也说不清谁在等的卡片比原文更难读）。判据**不在这里新造开关**：
//   调用方传的是 Narrative 已经推导好的 `widgetInteractive`（与 ```hai-ui 同一处判据）。
//
// S3 的补充：`BlockTree` 自己也有 `interactive=false` 的 inert 契约（控件 disabled、
// 点击不 stage、没有 pointer 光标）。两条并不冲突 —— 只读面**整块**降级成代码块（S1 的
// 决定，e2e ⑦ 钉着），inert 契约服务的是「树要画出来但不能点」的渲染点（例如同一棵
// 树在只读预览/未来手机壳里）。把只读面改成 inert 树是产品决定，不在 S3 里静默翻转。
//
// 四条出路（一条都不能吞内容）：
//   · 合法 → 块树；· 只读面 / 结构坏了（形状、环、超深、超限）→ 代码块 + 一行原因；
//   · 工具本身失败 → 代码块 + 工具错误（诊断信息留给读者，不假装渲染成功）；
//   · args 还在长（running + 半截 JSON）→ 已完整的节点先画 + 尾部一块骨架（S5）。
import { memo, useMemo } from 'react'
import { canInteractPartial, canonicalJson, deriveBlockTreeId, normalizeBlockTree, parsePartialBlockTree } from '../../lib/blockSpec'
import { useT } from '../../i18n'
import { BlockTree } from './BlockTree'
import './blocks.css'

export interface RenderUiPanelProps {
  /** 工具调用原始参数（ToolRowData.args，桥事件里的 `arguments` 字符串）。 */
  args?: string
  /** 工具状态：running 时块树可能已经在参数里（一次性工具调用，流式中不增量解析）。 */
  status?: 'running' | 'done' | 'error'
  /** 工具失败原因（errorInfo / result 的摘要）；有它就不假装渲染成功。 */
  errorText?: string
  /** 消息块 id：块树实例 id 的种子（`deriveBlockTreeId`）与待发送条上的来源。 */
  blockId?: string
  /**
   * 归属会话（动作落点）。**没有它 = 动作无处可去**（按钮 disabled，与协议 §10
   * 「没有 scope 就按只读处理」同一条判据）。
   */
  sessionId?: string
  /** 是否主会话正文（缺省 false = 只读面 → 代码块）。 */
  interactive?: boolean
}

/** `{"version":1,"blocks":[…]}` 的安全解析（失败返回 null，不抛）。 */
function parseArgs(args: string | undefined): { ok: true; value: unknown } | { ok: false; message: string } {
  if (!args || !args.trim()) return { ok: false, message: 'empty arguments' }
  try {
    return { ok: true, value: JSON.parse(args) }
  } catch (e) {
    return { ok: false, message: (e as Error)?.message ?? 'invalid JSON' }
  }
}

export const RenderUiPanel = memo(function RenderUiPanel({
  args,
  status,
  errorText,
  blockId,
  sessionId,
  interactive = false,
}: RenderUiPanelProps) {
  const t = useT()
  const raw = args ?? ''

  const result = useMemo(() => {
    const parsed = parseArgs(raw)
    if (parsed.ok) {
      // 渲染走**宽容**规范化（S1 的 §8 降级链）：未知类型/props 非法是**逐块**处理的事
      // （details+chip / fallback 文本），不是整块失败。只有结构坏了（形状/环/超深/超限）
      // 才整块降级成代码块 —— 那一条由 normalizeBlockTree 报错。
      const lenient = normalizeBlockTree((parsed.value as { blocks?: unknown }).blocks, { strict: false })
      if (!lenient.ok) return { ok: false as const, message: `${lenient.message}（${lenient.code}）` }
      return { ok: true as const, nodes: lenient.nodes, canonical: canonicalJson(parsed.value) ?? raw, streaming: false, closed: true }
    }
    /* args 还不是合法 JSON，且这次调用**还在跑**（status: running）= 还在长。宽容地取出
       **已完整的节点前缀**先画，尾部留一块骨架；一个完整节点都没有时保持原来的报错形态
       （不假装渲染成功）。已经结束（done/error）的半截 args 仍走下面的错误分支：
       那是「参数坏了」而不是「还没写完」，静默画半棵树等于替模型把话补完（§8 的 S-9 规则）。
       闭合成合法 JSON 之后走的是上面那条**没改过**的路径 —— 两条路径的 nodes 逐字节相同
       （`parsePartialBlockTree` 的纪律 2，测试钉着）。 */
    const partial = status === 'running' ? parsePartialBlockTree(raw) : null
    if (partial && partial.nodes.length) {
      return {
        ok: true as const,
        nodes: partial.nodes,
        // 流式态没有「终态字节」可以寻址：实例 id 退到已画出的这一批节点（动作此刻不可用）。
        canonical: canonicalJson(partial.nodes),
        streaming: partial.tailIncomplete,
        // `closed` 与 `streaming` 是**两件事**（B1）：数组闭合但根对象没闭合时
        // `streaming` 已经是 false，而实例 id 仍是前缀算出来的临时值 —— 能不能点看下面那条判据。
        closed: partial.closed,
      }
    }
    return { ok: false as const, message: parsed.message }
  }, [raw, status])

  /** 块树实例 id：动作消息的 `ui_id`（内容寻址，见 `deriveBlockTreeId` 的注释）。 */
  const treeId = useMemo(
    () => (result.ok ? deriveBlockTreeId(blockId ?? '', result.canonical ?? raw) : ''),
    [result, blockId, raw],
  )

  /** 只读面：整块渲染成代码块（§8 的 S-9 规则），并说明为什么。 */
  if (!interactive) {
    return (
      <div className="ru ru-ro" data-render-ui="readonly">
        <div className="ru-note">{t('blocks.readonly')}</div>
        <pre className="tr-code">{pretty(raw)}</pre>
      </div>
    )
  }

  if (!result.ok) {
    return (
      <div className="ru ru-bad" data-render-ui="codeblock">
        <div className="ru-note" role="note">
          {t('blocks.badFormat')} — {result.message}
        </div>
        <pre className="tr-code">{pretty(raw)}</pre>
      </div>
    )
  }

  return (
    <div className="ru" data-render-ui="tree" data-ru-status={status ?? 'done'} data-ru-streaming={result.streaming ? '' : undefined}>
      {errorText ? (
        <div className="ru-note ru-note-err" role="note">
          {t('blocks.badFormat')} — {errorText}
        </div>
      ) : null}
      <BlockTree
        nodes={result.nodes}
        treeId={treeId}
        /* 流式态只画不可点：半棵树上的动作不该被按下去（终态才是协议 §7 的那一份）。
           判据收在 `canInteractPartial` 里（B1）：`streaming` 之外还要看 `closed` —— 数组已闭、
           根对象未闭的最后一字节窗口里实例 id 是临时的，点了会发出对不上终态的 `ui_id`。 */
        interactive={canInteractPartial(interactive, result)}
        {...(sessionId ? { sessionId } : {})}
        {...(blockId ? { blockId } : {})}
      />
      {result.streaming ? (
        <div className="blk-skeleton" aria-busy="true" aria-live="polite" data-block-skeleton="tail">
          <span>{t('blocks.streaming')}</span>
          <span className="blk-skeleton-hint">{t('blocks.streamingHint')}</span>
        </div>
      ) : null}
    </div>
  )
})

/** 代码块里的原文：能格式化就格式化（人读的），否则原样给。 */
function pretty(raw: string): string {
  const parsed = parseArgs(raw)
  if (parsed.ok) {
    const s = JSON.stringify(parsed.value, null, 2)
    if (s) return s
  }
  return raw
}
