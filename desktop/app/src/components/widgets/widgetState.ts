// widgetState.ts —— 组件实例的**运行期**信号（待发送 / 已发送），唯一的内存落点。
//
// 为什么需要这一层：`hai-ui` 围栏渲染成原生 React 组件（不是 iframe），动作走
// store 的待发送条（`WidgetActionStrip`），**不推进回合**（协议 §1 的红线）。于是
// 「这个组件现在是什么状态」有三个来源，必须各自都表达出来：
//
//   ① **声明 / 回答**（可持久、跨刷新）= 会话记录里的消息块 → `deriveWidgetState`。
//      Narrative 在渲染时重放一遍，结果经 `WidgetStateProvider`（React context）下发。
//      刷新后仍能显示「已发送」，因为那条 user 消息里有 ```json 围栏。
//   ② **待发送**（内存）= store 的 `stagedWidgetActions`。动作已进待发送条、还没有发
//      出去；读者可以丢弃，丢弃后组件必须**回到可选状态**（30-p0-spec §3）。
//   ③ **已发出但还没回放到消息块**（内存）：`ask()` 先把消息放进暂存队列，块要等
//      `user_inputs_consumed` 才出现 —— 中间这段时间组件不能看起来「什么都没发生」
//      （20-perf R4：交互体验的最大杀手是「点了没反应」）。
//
// ②③ 只有桌面 store 知道，但渲染点在 `markdown.tsx`（手机包也复用它，**不能** import
// useAppStore）。所以这里是一个 10 行的外部小 store：store 侧写，组件侧用
// useSyncExternalStore 读。**没有持久化**（协议 §6：不建服务端 widget 状态库，
// 待发送条与草稿同寿命）。
import { useSyncExternalStore } from 'react'
import { BLOCK_ACTION_KIND, WIDGET_ACTION_KIND, type ComponentSpec, type WidgetAction } from '../../lib/widgetSpec'

/** 一个实例的运行期状态：待发送（在条上等着）/ 已发出（消息块还没回放到）。 */
export interface WidgetRuntime {
  /** 动作已进待发送条，等读者按「发送」。 */
  pending: boolean
  /** 已发出（`ask()` 已收下）；回答的真实值，用于「已发送」标记。 */
  sent?: { action: string; data?: unknown }
}

const EMPTY: WidgetRuntime = { pending: false }

/** key = `${sessionId}\0${uiId}`：同一个 ui_id 在不同会话里是两个实例。 */
const runtime = new Map<string, WidgetRuntime>()
const listeners = new Set<() => void>()

const keyOf = (sessionId: string, uiId: string): string => `${sessionId}\u0000${uiId}`

function notify(): void {
  // 快照在写的时候就定下来（Map 里的对象不可变），订阅者拿到的引用稳定 ——
  // useSyncExternalStore 要求 getSnapshot 幂等，不能每次 new 一个对象。
  for (const l of listeners) l()
}

function subscribe(fn: () => void): () => void {
  listeners.add(fn)
  return () => {
    listeners.delete(fn)
  }
}

/** 写一个实例的运行期状态；`undefined`/空闲态直接删键（表不随会话无限长）。 */
export function setWidgetRuntime(
  sessionId: string | undefined,
  uiId: string,
  next: { pending?: boolean; sent?: { action: string; data?: unknown } } | undefined,
): void {
  if (!sessionId || !uiId) return
  const k = keyOf(sessionId, uiId)
  const prev = runtime.get(k) ?? EMPTY
  // pending 一旦被置 false（丢弃 / 已发送）就不再回来；sent 只增不减。
  const pending = next?.pending ?? prev.pending
  const sent = next?.sent ?? prev.sent
  const merged: WidgetRuntime = sent ? { pending, sent } : { pending }
  if (merged.pending === prev.pending && merged.sent === prev.sent) return
  if (!merged.pending && !merged.sent) runtime.delete(k)
  else runtime.set(k, merged)
  notify()
}

/** 丢弃 / 清空待发送条时调用：pending 复位（sent 保留）。 */
export function clearWidgetPending(sessionId: string | undefined, uiId: string): void {
  setWidgetRuntime(sessionId, uiId, { pending: false })
}

/** 组件的运行期状态（稳定快照）。`sessionId` 缺省 = 只读作用域，恒为空态。 */
export function useWidgetRuntime(sessionId: string | undefined, uiId: string): WidgetRuntime {
  const read = () => (sessionId && uiId ? runtime.get(keyOf(sessionId, uiId)) ?? EMPTY : EMPTY)
  // 第三个参数（服务端快照）不是给 Electron 用的，是给**渲染测试/SSR 夹具**用的：
  // 没有它，`renderToStaticMarkup` 会直接抛「Missing getServerSnapshot」——
  // 组件在 Node 里连一次静态渲染都做不了，就没法给「每种 kind 都能画出来」写测试。
  return useSyncExternalStore(subscribe, read, () => EMPTY)
}

/** 测试 / 会话关闭用：清掉一个会话的全部运行期状态。 */
export function forgetWidgetRuntime(sessionId: string): void {
  const prefix = `${sessionId}\u0000`
  let changed = false
  for (const k of [...runtime.keys()]) {
    if (!k.startsWith(prefix)) continue
    runtime.delete(k)
    changed = true
  }
  if (changed) notify()
}

// ─────────────────────────── 动作摘要（给 chip / 待发送条用） ───────────────────────────

/**
 * 动作的**人话摘要**（不含「已选择 ·」这类前缀，前缀由调用方按语言拼）。
 *
 * 口径：读者看得到的是**标签**，不是 id —— `data` 里存的是 `{"option":"b"}`，把它原样
 * 显示成「已选择 · b」等于把内部键暴露在正文里（协议 §7：发送内容 = 读者看到的标签）。
 * 拿不到声明（历史块里没有那一份 spec）时退回 id / 文本 / 动作名，**绝不显示空**。
 */
export function widgetActionSummary(a: WidgetAction, spec?: ComponentSpec, t?: (k: string) => string): string {
  const tr = t ?? ((k: string) => k)
  const data = (a.data && typeof a.data === 'object' ? a.data : {}) as Record<string, unknown>
  const opts = optionsOf(spec)

  // 块树动作（`kind:"block"`，S3）：`data` 是**读者填了哪些控件**的快照（键 = 控件的 `name`），
  // 与组件的 `option`/`text` 不是同一套语义。这一支必须自己给一句人话：
  //   · 落到下面的 `widget.fieldsN` 有 0 字段那一侧会返回**动作名**，chip 就变成
  //     「retry-build · retry-build」（W18 阻塞 B2）——`submit:"own"` 的 payload 可以没有，
  //     `data` 仍是 `{}`（BlockTree 的 stage 保证字段存在，见那里的注释）；
  //   · 把 `{}` / 整份 data 摊出来等于让读者读自己刚点的按钮的序列化结果（协议 §7）。
  // 优先级：`data.label`（回答值总带 label）→ 收集到的字段名 → 中性词。
  if (a.kind === BLOCK_ACTION_KIND || a.kind === WIDGET_ACTION_KIND) {
    if (typeof data.label === 'string' && data.label.trim()) return data.label.trim()
    const collected = Object.keys(data).filter((k) => data[k] !== undefined && data[k] !== '')
    if (collected.length) {
      return tr('widget.blockFieldsN').replace('{n}', String(collected.length)).replace('{names}', collected.join(', '))
    }
    return tr('widget.blockSubmitted')
  }

  if (typeof data.text === 'string' && data.text.trim()) return data.text.trim()

  // 回答值**始终带 label**（协议 §2 的 2026-12 裁定）：有 label 就直接用，不必回头查
  // 声明 —— 历史块里那份 spec 可能已经被压缩掉了，而 label 永远在这条动作消息里。
  if (typeof data.label === 'string' && data.label.trim()) return data.label.trim()
  if (Array.isArray(data.labels)) {
    const labels = data.labels.filter((v): v is string => typeof v === 'string' && v.trim() !== '')
    if (labels.length) return labels.join('、')
  }
  if (typeof data.option === 'string') {
    const hit = opts.find((o) => o.id === data.option)
    return hit ? hit.label : data.option
  }
  if (Array.isArray(data.options)) {
    const labels = data.options
      .filter((v): v is string => typeof v === 'string')
      .map((id) => opts.find((o) => o.id === id)?.label ?? id)
    if (labels.length) return labels.join('、')
  }
  if (typeof data.ok === 'boolean') return data.ok ? tr('widget.yes') : tr('widget.no')
  const fields = Object.keys(data).filter((k) => data[k] !== undefined && data[k] !== '')
  if (fields.length) return tr('widget.fieldsN').replace('{n}', String(fields.length))
  return a.action
}

/**
 * 声明里的选项列表（choice/multi 长一个样；其余 kind 为空）—— 只读 spec 的窄化。
 *
 * **选项 id 可选、label 必填**（协议 §2 的 2026-12 裁定）：没有 id 时用**下标字符串**
 * （`"0"`…）当 id。所以这里绝不能"没有 id 就丢掉这个选项" —— 那会让一份合法声明
 * 渲染成 0 个按钮。`label` 是唯一必填项，也是**回答值**里必须出现的那一半。
 */
export function optionsOf(spec?: ComponentSpec): { id: string; label: string; detail?: string; preview?: string }[] {
  const raw = spec?.spec?.options
  if (!Array.isArray(raw)) return []
  const out: { id: string; label: string; detail?: string; preview?: string }[] = []
  raw.forEach((o, index) => {
    if (!o || typeof o !== 'object') return
    const it = o as { id?: unknown; label?: unknown; detail?: unknown; preview?: unknown }
    const label = typeof it.label === 'string' ? it.label.trim() : ''
    if (!label) return
    const id = typeof it.id === 'string' && it.id.trim() ? it.id.trim() : String(index)
    out.push({
      id,
      label,
      ...(typeof it.detail === 'string' ? { detail: it.detail } : {}),
      ...(typeof it.preview === 'string' ? { preview: it.preview } : {}),
    })
  })
  return out
}

/** form 字段（与 `lib/widgetSpec` 的 `WidgetFormField` 同形；这里只做窄化读取）。 */
export function fieldsOf(spec?: ComponentSpec): {
  id: string
  label: string
  type: 'text' | 'textarea' | 'number' | 'select'
  options?: string[]
  placeholder?: string
  required?: boolean
  max?: number
}[] {
  const raw = spec?.spec?.fields
  if (!Array.isArray(raw)) return []
  const out: ReturnType<typeof fieldsOf> = []
  for (const f of raw) {
    if (!f || typeof f !== 'object') continue
    const it = f as Record<string, unknown>
    if (typeof it.id !== 'string' || typeof it.label !== 'string') continue
    const type = it.type === 'textarea' || it.type === 'number' || it.type === 'select' ? it.type : 'text'
    out.push({
      id: it.id,
      label: it.label,
      type,
      ...(Array.isArray(it.options) ? { options: it.options.filter((x): x is string => typeof x === 'string') } : {}),
      ...(typeof it.placeholder === 'string' ? { placeholder: it.placeholder } : {}),
      ...(it.required === true ? { required: true } : {}),
      ...(typeof it.max === 'number' ? { max: it.max } : {}),
    })
  }
  return out
}
