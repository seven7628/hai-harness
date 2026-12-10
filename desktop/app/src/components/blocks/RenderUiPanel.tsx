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
// 三条出路（一条都不能吞内容）：
//   · 合法 → 块树；· 只读面 / 结构坏了（形状、环、超深、超限）→ 代码块 + 一行原因；
//   · 工具本身失败 → 代码块 + 工具错误（诊断信息留给读者，不假装渲染成功）。
import { memo, useMemo } from 'react'
import { canonicalJson, deriveBlockTreeId, normalizeBlockTree } from '../../lib/blockSpec'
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
    if (!parsed.ok) return { ok: false as const, message: parsed.message }
    // 渲染走**宽容**规范化（S1 的 §8 降级链）：未知类型/props 非法是**逐块**处理的事
    // （details+chip / fallback 文本），不是整块失败。只有结构坏了（形状/环/超深/超限）
    // 才整块降级成代码块 —— 那一条由 normalizeBlockTree 报错。
    const lenient = normalizeBlockTree((parsed.value as { blocks?: unknown }).blocks, { strict: false })
    if (!lenient.ok) return { ok: false as const, message: `${lenient.message}（${lenient.code}）` }
    return { ok: true as const, nodes: lenient.nodes, canonical: canonicalJson(parsed.value) ?? raw }
  }, [raw])

  /** 块树实例 id：动作消息的 `ui_id`（内容寻址，见 `deriveBlockTreeId` 的注释）。 */
  const treeId = useMemo(() => (result.ok ? deriveBlockTreeId(blockId ?? '', result.canonical) : ''), [result, blockId])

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
    <div className="ru" data-render-ui="tree" data-ru-status={status ?? 'done'}>
      {errorText ? (
        <div className="ru-note ru-note-err" role="note">
          {t('blocks.badFormat')} — {errorText}
        </div>
      ) : null}
      <BlockTree
        nodes={result.nodes}
        treeId={treeId}
        interactive={interactive}
        {...(sessionId ? { sessionId } : {})}
        {...(blockId ? { blockId } : {})}
      />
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
