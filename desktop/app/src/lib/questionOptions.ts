// 模型提问（ask_user）的快捷选项：既能当「点选文本」，也能带一份**预览**。
//
// 预览的用途（后端工具描述里对模型讲的那条边界，这里是同一件事的 UI 侧）：
// 「必须看见才能选」的备选才有意义 —— ASCII 版面 / 代码或 diff 片段 / 配置或 schema
// 变体 / 小表格。所以预览是**每个选项各带一份**（不是问题级共享一块），UI 并排展示
// 「选项 ↔ 所选选项的预览」。
//
// 边界（后端 tools/question 校验层兜底）：仅单选可用 —— 多选的勾选项无法并排预览，
// multi:true + preview 会被工具直接拒绝（而不是静默丢掉预览：丢掉就等于「模型以为
// 用户看见了，而用户没看见」）。
export interface QuestionOption {
  label: string // 点选后**原样**成为回答文本（与 Go 侧 events.QuestionOption.Label 同源）
  preview?: string // markdown 预览；缺省 = 该选项无预览（走旧的横排按钮版面）
}

// parseQuestionOptions 把事件里的 options 归一化成 QuestionOption[]，兼容三种形态：
//   · {"label":"A","preview":"…"} —— 当前形态（预览能力上线后）；
//   · "A" —— 纯字符串：历史会话落盘的 JSONL 事件、前端 mock、以及模型的简写写法
//     （Go 侧 UnmarshalJSON 同样吃这两种，见 events/ask.go）；
//   · 其它垃圾值（null / 数字 / 嵌套对象）→ 丢弃：脏数据不该把提问面板渲染崩。
//
// 空 label（含纯空白）丢弃 —— 空按钮点不下去，也没有回答文本；preview 空串等同缺省
// （不落 preview 键，保持对象形状稳定，便于断言与快照比较）。
export function parseQuestionOptions(raw: unknown): QuestionOption[] {
  if (!Array.isArray(raw)) return []
  const out: QuestionOption[] = []
  for (const it of raw) {
    if (typeof it === 'string') {
      const label = it.trim()
      if (label) out.push({ label })
      continue
    }
    if (!it || typeof it !== 'object') continue
    const o = it as { label?: unknown; preview?: unknown }
    const label = typeof o.label === 'string' ? o.label.trim() : ''
    if (!label) continue
    const preview = typeof o.preview === 'string' ? o.preview : ''
    out.push(preview ? { label, preview } : { label })
  }
  return out
}

// hasPreview 该题是否需要「并排预览」版面（任一选项带非空 preview）。
export function hasPreview(options: QuestionOption[]): boolean {
  return options.some((o) => !!o.preview)
}
// ─────────────────────────── 题型（kind）───────────────────────────
//
// 协议 §3.1：`ask_user` 的每道题可以带 `kind`（新字段，**可选**）+ `spec`。兼容顺序固定：
//   ① 有 `spec` → 用 `spec`（`options`/`multi` 忽略）；
//   ② 无 `spec` 有 `options` → `{kind: multi ? "multi" : "choice"}`；
//   ③ 都没有 → `{kind:"text"}`。
// 这里只做**形状归一化**（把闭集外的值降到缺省），业务语义仍由渲染层判：
// 校验不过的 spec 在渲染层降级为 text，绝不静默丢整批问题。
//
// 为什么题型知识放在这个文件：它是「一道题渲染成什么」的单一出处，
// 提问面板（AskUserQuestionPanel）与 Hub 内联卡（HubInlineNeeds）都读它，两处口径
// 一致 —— 同一件事在两处有两个答案，用户就会答出模型读不懂的东西。

/** 题目形态闭集（与 `lib/widgetSpec.ComponentKind` 同一词表）。 */
export type QuestionKind = 'choice' | 'multi' | 'confirm' | 'form' | 'text'

const QUESTION_KINDS: readonly string[] = ['choice', 'multi', 'confirm', 'form', 'text']

/**
 * 归一化题型。`raw` 为空/未知 → 按 v1 的 `multi` 推（`multi` 等价 `kind:"multi"`），
 * 否则 `choice`。**不猜**：未知值沉默地降到 choice，行为与改造前逐字一致。
 */
export function normalizeQuestionKind(raw: unknown, multi: boolean): QuestionKind {
  const k = typeof raw === 'string' ? raw.trim() : ''
  if (QUESTION_KINDS.includes(k)) return k as QuestionKind
  return multi ? 'multi' : 'choice'
}

/**
 * Hub 内联卡用：`need.body`（`events.AskUserQuestion.Questions` 的 JSON）→ `{qid: kind}`。
 *
 * 为什么需要一份单独的读取：内联卡**只展示**（答案走 hub_need_resolve），而协议 §12
 * 规定非 choice/text 的题在 Hub 里不能作答（「请在会话内作答」）。`parseInlineQuestions`
 * 是另一套纯逻辑（`hub/inlineNeedAnswers.ts`，与 AskUserQuestionPanel 共享答案口径），
 * 本文件不接管它的输出，只补一份题型视图，避免两处各写一遍 kind 的解析。
 * 形状不变的坏数据 → 空表（内联卡退回原行为，不阻塞展示）。
 */
export function questionKindsOfBody(body: string | null | undefined): Record<string, QuestionKind> {
  const text = String(body ?? '').trim()
  if (!text || !text.startsWith('[')) return {}
  let raw: unknown
  try {
    raw = JSON.parse(text)
  } catch {
    return {}
  }
  if (!Array.isArray(raw)) return {}
  const out: Record<string, QuestionKind> = {}
  raw.forEach((v, i) => {
    if (!v || typeof v !== 'object') return
    const q = v as { id?: unknown; kind?: unknown; multi?: unknown; options?: unknown }
    const id = typeof q.id === 'string' && q.id.trim() ? q.id.trim() : String(i)
    // 题型只读**题项自己的** `kind`（事件 `QuestionItem.Kind`）：协议 §3.1 的 `spec` 是
    // **kind 专属体**（choice 的 `{options}` / form 的 `{fields}` / text 的 `{}`），里面
    // 从来没有 `kind` 字段 —— 早先读 `spec.kind` 是一条永远不命中的死分支，会让
    // `{kind:"form", spec:{fields:[…]}}` 被当成缺省 choice（S-6）。
    out[id] = normalizeQuestionKind(q.kind, q.multi === true)
  })
  return out
}

/** Hub 内联卡能不能就地作答：只有 choice / multi / text 三种（协议 §12）。 */
export function inlineAnswerable(kind: QuestionKind): boolean {
  return kind === 'choice' || kind === 'multi' || kind === 'text'
}
