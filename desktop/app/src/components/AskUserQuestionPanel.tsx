import { useEffect, useRef, useState } from 'react'
import { useAppStore, type PendingQuestionItem } from '../store/useAppStore'
import { useClock } from '../lib/useNow'
import {
  normalizeQuestionKind,
  parseQuestionOptions,
  type QuestionKind,
} from '../lib/questionOptions'
import { validateComponent, type ComponentSpec } from '../lib/widgetSpec'
import { fieldsOf, optionsOf } from './widgets/widgetState'
import { useT } from '../i18n'
import { useScopedQuestion } from './sessionScope'
import { ExternalAgentBadge } from './agents/ExternalAgentBadge'
import './ask-runtime.css'
// 新 kind（form 的字段列表）沿用原生组件的同一套 token 样式（--paper-3 / --ink-line /
// --radius / --focus-ring）：提问面板与围栏组件是同一件事的两个入口，样式不该分两套。
import './widgets/widgets.css'

// 决策倒计时（2026-09-20 用户要求：让用户知道还剩多长时间做决策）：
// 剩 = timeoutMs - (提问以来的毫秒)。时钟复用应用唯一的 1s tick（useClock，
// 只有本小组件订阅 → 每秒 tick 不重渲正文/工具体），不另挂 setInterval。
// 返回 null = 无时限（后端 timeout_ms 缺省；如宿主用 NewQuestionWaiter(-1)）→ 不显示。
function useCountdown(q?: { timeoutMs?: number; ts?: number }): { leftMs: number; label: string } | null {
  const active = Boolean(q?.timeoutMs && q.timeoutMs > 0)
  const elapsed = useClock(q?.ts, active) // 提问至今的毫秒数（每秒走）
  if (!active || !q?.timeoutMs) return null
  const leftMs = Math.max(0, q.timeoutMs - (elapsed ?? 0))
  const total = Math.round(leftMs / 1000)
  const mm = Math.floor(total / 60)
  const ss = total % 60
  return { leftMs, label: `${mm}:${String(ss).padStart(2, '0')}` }
}

/** 一道题在面板里的形态（v1 的 options/multi + 协议 §3.1 的 kind/spec）。 */
interface UiQuestion extends PendingQuestionItem {
  /** 面板要渲染的形态；校验不过的 spec 降级为 `text`（协议 §3.1 末段）。 */
  uiKind: QuestionKind
  /** 规范化后的 spec（只有新字段存在时才有值）。 */
  component?: ComponentSpec
  /** true = 声明有误，已降级为自由输入（面板上会说明，不让读者以为模型只想问一句话）。 */
  degraded?: boolean
}

/**
 * 事件里的单题 → 面板形态。**兼容顺序固定**（协议 §3.1）：
 *   ① 有 `spec` → 用 `spec`；② 无 `spec` 有 `options` → 由 options 构造；
 *   ③ 都没有 → `text`。
 *
 * 关键：只有**新字段存在时**才走校验。旧事件（没有 kind/spec）保持改造前逐字行为 ——
 * 那时 80 字的 label 上限、preview 规则都不存在，拿新校验器去卡旧数据是回归。
 */
function uiQuestionOf(it: PendingQuestionItem): UiQuestion {
  const options = parseQuestionOptions(it.options)
  const legacy: UiQuestion = {
    ...it,
    options,
    uiKind: it.multi ? 'multi' : options.length ? 'choice' : 'text',
  }
  const hasNew = Boolean(it.kind || it.spec)
  if (!hasNew) return legacy

  const kind = normalizeQuestionKind(it.kind, it.multi === true)
  let rawSpec: unknown = it.spec
  if (rawSpec === undefined && (kind === 'choice' || kind === 'multi') && options.length) {
    // 顺序②：无 spec 有 options → 用老 options 构造 spec。
    // **不补 id**：协议 §2 的 2026-12 裁定是「id 可选、label 必填」，缺 id 时渲染层用
    // 下标字符串当 id；把 80 字的 label 塞进 id 是在造一个新形状。
    rawSpec = {
      options: options.map((o) => ({ label: o.label, ...(o.preview ? { preview: o.preview } : {}) })),
    }
  }
  // question 传占位串：题目文案由面板自己渲染，不该让「问题太长」把选项一起降级掉。
  const res = validateComponent({ kind, question: 'q', ...(rawSpec === undefined ? {} : { spec: rawSpec }) })
  if (!res.ok) {
    // 语义错误 → 降级为自由输入（绝不静默丢掉整题，也绝不让读者看见一个点不动的按钮）
    return { ...legacy, uiKind: 'text', degraded: true }
  }
  const spec = res.value
  const display = kind === 'choice' || kind === 'multi'
    ? optionsOf(spec).map((o) => ({ label: o.label, ...(o.preview ? { preview: o.preview } : {}) }))
    : options
  return { ...it, options: display, uiKind: kind, component: spec }
}

// 模型→用户提问面板（HITL 反方向）：ask_user 工具批次事件一次性展示全部问题，
// 每题快捷选项 + 自由输入，**必须全部作答后才能提交**（button 禁用直到全答）——
// 不可跳过、不可部分提交；不可取消（工具在等待回答 = 阻塞 agent 循环，提交是唯一出路）。
//
// 2026-09-20（用户报障「弹窗挡住对话历史，想先翻历史再决定」）：**从全屏 modal 改成局部停靠面板**。
// 此前是 `.modal-hint.open` 全屏 scrim（铺满 viewport + 半透明压暗）：叙述区被盖住、滚不动、
// 左栏也点不了（同一问题早在 docs/DESKTOP_HANDOFF.md §5 #12 记录过）。现在面板停靠在
// **叙述区与输入框之间**（见 components/CenterPanel.tsx）：叙述区只被压矮、照常滚动与选中，
// 用户可以边翻历史边作答；多会话下也顺手能切走再切回（question 按会话存 view，回来还在）。
// 批次大/想腾出整屏读历史时，点标题条即可**收起**面板（只留一行进度，作答状态不丢）。
// 等待窗口（默认 30 分钟，见 events/ask.go）以倒计时显示；到点工具结果会明确告诉模型
// 「用户未作答」，模型按最佳判断继续。
//
// 预览（模型的预览能力，见 lib/questionOptions）：选项带 preview 时左列竖排选项、右侧并排
// 显示**所选项**的预览（还没选就显示第一个带预览的选项，面板一展开就看得见备选长什么样）。
// 仅单选题走这个版面 —— 多选带预览会被后端 tools/question 直接拒绝。
export default function AskUserQuestionPanel() {
  const t = useT()
  // 作用域感知（2026-10，与 ApprovalPanel 同一条判定）：看主会话 → 主 run 的提问；
  // 看子会话 → 那个子 agent 的提问。提问通道在后端同样是 Session 级单槽，
  // 这里只做展示过滤（别人的提问不该在你眼前挡住面板）。
  const question = useScopedQuestion()
  const answerQuestion = useAppStore((s) => s.answerQuestion)
  const externalAgents = useAppStore((s) => s.externalAgents)
  // 每题**自由输入**（'' = 没写）：choice/multi 是补充说明，text 是整题回答；
  // confirm 的 reason 也放这里（一题只有一种 kind，同一格不会冲突）。
  // 84 审计 B4：选中态与自由输入**解耦** —— 点选只写 pickedIdx/multiSel，不再把
  // label 抄进输入框；随后在输入框里打字是「补充」，不会把选择冲掉。
  const [freeText, setFreeText] = useState<Record<string, string>>({})
  /* 单选**点的是哪一个下标**（S-3）。只存下标：label 反查在**同名选项**上会命中错的那一个
     （模型给两个都叫「方案 A」的选项、用户点第二个 → 回传的 id 是第一个的），
     而且选中态一旦回读输入框就会和自由输入纠缠（84 审计 B4）。 */
  const [pickedIdx, setPickedIdx] = useState<Record<string, number>>({})
  /** 点选固定下标（选中态只看这里，不回读 label —— B4）。 */
  const pickAt = (id: string, idx: number) => {
    setPickedIdx((m) => ({ ...m, [id]: idx }))
  }
  /** 当前选中的下标：点选优先，没有就 -1（不再按 label 反查）。 */
  const selIdxOf = (it: { id: string }): number => pickedIdx[it.id] ?? -1
  // confirm 的两值选择（'ok' | 'no'）：独立于自由输入，也不靠回读 label 判断。
  const [confirmPick, setConfirmPick] = useState<Record<string, 'ok' | 'no'>>({})
  // 多选题的勾选状态（questionId → 已选选项集合）
  const [multiSel, setMultiSel] = useState<Record<string, string[]>>({})
  // form 题的字段值（questionId → 字段 id → 文本）。与自由输入分开：form 的「作答」
  // 是整张表，逐字段写会让「答了几题」失去意义。
  const [forms, setForms] = useState<Record<string, Record<string, string>>>({})
  // 面板收起（只留标题条）——把版面让给叙述区；作答状态都在本组件里，收起不丢
  const [folded, setFolded] = useState(false)
  // 已提交（20-perf R4）：点下去到「模型真的收到」之间隔着一次命令往返。面板通常在
  // store 乐观清掉这一批时就卸载；但只要它还挂着（没有会话 id / 命令被拒 / 事件被重投），
  // 按钮就不能看起来「还能再点一次」——同一批回答发两遍会让工具收到两条 QuestionAnswer。
  const [submitted, setSubmitted] = useState(false)
  // 分页：设计一次只问一道（.ask-step 那行「question 1 of 2」+ 圆点），
  // 不是把两三个问题上下摞成两三张卡 —— 摞起来读的人不知道自己在第几问。
  const [step, setStep] = useState(0)
  const [cursor, setCursor] = useState(-1) // ↑↓ 的落点（设计 .ask-opt[data-cursor]）
  // 预览跟着**指针**走（设计 parts/ask.js:132-137 的 shownIdx：hover > cursor > 已选 > 第一条）：
  // 只在点选之后才换预览，等于要用户先做决定再看备选的差别
  const [hoverIdx, setHoverIdx] = useState(-1)
  const firstRef = useRef<HTMLInputElement>(null)
  // 键盘的入口是**卡片本身**，不是自由输入框：设计 parts/ask.js:454-460 写明
  // 「点卡片任意空白处就聚焦它，否则数字键要先 Tab 进去才生效」。焦点在输入框里时
  // 数字键属于正文（下面的 inInput 守卫），所以默认焦点给卡片。
  const cardRef = useRef<HTMLDivElement>(null)
  const cd = useCountdown(question)

  // 每次新批次：重置作答 + 聚焦卡片（键盘直达；有选项的可先点选）。
  // preventScroll：面板恒在视野内，别让聚焦把叙述区的阅读位置带跑（用户可能正在翻历史）。
  // B3：读者正在输入框里打字时**不抢焦点**（否则随后的 1/2/Enter 会被卡片快捷键吃成选项）；
  // 程序聚焦不画可见环（一挂载就套 2px 蓝框会被读成「被选中」），键盘 Tab 进来仍有环。
  useEffect(() => {
    setFreeText({})
    setPickedIdx({})
    setConfirmPick({})
    setMultiSel({})
    setForms({})
    setFolded(false)
    setStep(0)
    setCursor(-1)
    setHoverIdx(-1)
    setSubmitted(false)
    if (question) requestAnimationFrame(() => {
      const ae = document.activeElement as HTMLElement | null
      if (ae && (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA' || ae.isContentEditable)) return
      const opts: FocusOptions & { focusVisible?: boolean } = { preventScroll: true, focusVisible: false }
      cardRef.current?.focus(opts)
    })
  }, [question?.id])

  if (!question) return null
  // 消费侧再过一次选项归一化（幂等）：上游塞进旧的纯字符串形态时，这里也不会渲染成空按钮、
  // 更不会让提交按钮永远禁用（那会把 agent 卡到超时）。形态知识只留在 lib/questionOptions。
  const items = question.items.map(uiQuestionOf)
  // 一题已答：单选/自由输入非空；多选题 = 至少勾了一个选项 或 自由输入非空；
  // confirm = 选了是/否；form = 必填项都填了（没有必填时：至少填一项）。
  const isAnswered = (it: UiQuestion) => {
    if (it.uiKind === 'form') {
      const vals = forms[it.id] ?? {}
      const fields = fieldsOf(it.component)
      const req = fields.filter((f) => f.required)
      if (req.length) return req.every((f) => (vals[f.id] ?? '').trim() !== '')
      return fields.some((f) => (vals[f.id] ?? '').trim() !== '')
    }
    if (it.uiKind === 'confirm') return confirmPick[it.id] !== undefined
    if (it.uiKind === 'multi') {
      return (multiSel[it.id]?.length ?? 0) > 0 || (freeText[it.id] ?? '').trim() !== ''
    }
    if (it.uiKind === 'choice') {
      const at = selIdxOf(it)
      return (at >= 0 && at < it.options.length) || (freeText[it.id] ?? '').trim() !== ''
    }
    // text（含 spec 降级成 text 的题）
    return (freeText[it.id] ?? '').trim() !== ''
  }
  const answered = items.filter(isAnswered).length
  const allAnswered = items.length > 0 && answered === items.length

  // 切换多选题的某个选项勾选状态
  const toggle = (id: string, o: string) =>
    setMultiSel((m) => {
      const cur = m[id] ?? []
      const next = cur.includes(o) ? cur.filter((x) => x !== o) : [...cur, o]
      return { ...m, [id]: next }
    })
  // form 题的单个字段
  const setFormField = (qid: string, fid: string, v: string) =>
    setForms((m) => ({ ...m, [qid]: { ...(m[qid] ?? {}), [fid]: v } }))

  const confirmLabels = (it: UiQuestion): { ok: string; no: string } => {
    const spec = it.component?.spec ?? {}
    return {
      ok: typeof spec.okLabel === 'string' && spec.okLabel ? spec.okLabel : t('widget.yes'),
      no: typeof spec.cancelLabel === 'string' && spec.cancelLabel ? spec.cancelLabel : t('widget.no'),
    }
  }
  // 组装每题最终答案（人类可读的那一半；机器可读的 value 由 Go 侧从 answer 再加工）：
  //   多选 = 勾选选项用「；」拼接（+ 自由输入追加）；
  //   单选 = 选中项 + 自由补充（B4：选择与输入互不清空）；纯自由输入 = 原值；
  //   confirm = 读者点的那颗按钮的文案（「是」/「否」，带自定义文案时用它；带理由时 `否：why`）；
  //   form = 「字段：值」用「；」拼接（与多选同一个分隔符，模型读得懂一行）。
  const finalAnswer = (it: UiQuestion): string => {
    if (it.uiKind === 'form') {
      const vals = forms[it.id] ?? {}
      return fieldsOf(it.component)
        .filter((f) => (vals[f.id] ?? '').trim() !== '')
        .map((f) => `${f.label}：${(vals[f.id] ?? '').trim()}`)
        .join('；')
    }
    if (it.uiKind === 'confirm') {
      const pick = confirmPick[it.id]
      if (!pick) return ''
      const { ok, no } = confirmLabels(it)
      if (pick === 'ok') return ok
      const why = (freeText[it.id] ?? '').trim()
      const allowReason = it.component?.spec?.reason === true
      return allowReason && why ? `${no}：${why}` : no
    }
    if (it.uiKind === 'multi') {
      const parts = [...(multiSel[it.id] ?? [])]
      const text = (freeText[it.id] ?? '').trim()
      if (text) parts.push(text)
      return parts.join('；')
    }
    const typed = (freeText[it.id] ?? '').trim()
    if (it.uiKind === 'choice') {
      const at = selIdxOf(it)
      const picked = at >= 0 && at < it.options.length ? it.options[at]?.label : undefined
      if (picked && typed) return `${picked}；${typed}`
      return picked ?? typed
    }
    return typed
  }

  // ── 结构化回答（协议 §2 的 `value`，G1）────────────────────────────────────────
  // 与 `finalAnswer` 同源、同一个位置：**只有这一层知道精确的选择态**（点的是哪个 id、
  // 勾了哪几项、哪个表单字段是数字），Go 侧只透传不代填（`answerValue` 的注释写明了
  // 为什么它不按 kind 猜结构）。所以：
  //   ① value 在这里构造，store 只做边界校验与透传（见 useAppStore.answerQuestion）；
  //   ② **说不准就不发** —— 自由输入落在 choice 上、多选只填了补充说明、confirm 的
  //      文案既不是「是」也不是「否」：返回 undefined，让 Go 侧那条诚实的
  //      `{"text":…}` 兜底接手。凭空编 {"option":"0"} 等于替用户认了一个它没点过的选项。
  //   ③ 选项 id 的口径只有一处：`optionsOf`（有 id 用 id，没有 id 用下标字符串）——
  //      与围栏组件回传的 id 同源，模型不需要反查 spec。
  const finalValue = (it: UiQuestion): Record<string, unknown> | undefined => {
    const typed = (freeText[it.id] ?? '').trim()
    // choice/multi 的选项清单：有校验过的 spec 用它（带 id），旧事件退回「下标当 id」。
    const opts = (): { id: string; label: string }[] => {
      const fromSpec = optionsOf(it.component)
      return fromSpec.length ? fromSpec : it.options.map((o, i) => ({ id: String(i), label: o.label }))
    }
    if (it.uiKind === 'form') {
      const vals = forms[it.id] ?? {}
      const out: Record<string, unknown> = {}
      for (const f of fieldsOf(it.component)) {
        const v = (vals[f.id] ?? '').trim()
        if (!v) continue
        // 数字字段发数字：`{"retries":3}` 与 `{"retries":"3"}` 对模型是两种东西，
        // 协议 §2 的例子写的就是数字。解析不出来（"3 次"）就照原文发，绝不改用户输入。
        const n = f.type === 'number' ? Number(v) : Number.NaN
        out[f.id] = Number.isFinite(n) ? n : v
      }
      return Object.keys(out).length ? out : undefined
    }
    if (it.uiKind === 'confirm') {
      const pick = confirmPick[it.id]
      if (pick === 'ok') return { ok: true }
      if (pick === 'no') {
        const allowReason = it.component?.spec?.reason === true
        return allowReason && typed ? { ok: false, reason: typed } : { ok: false }
      }
      return undefined
    }
    if (it.uiKind === 'multi') {
      const picked = new Set(multiSel[it.id] ?? [])
      const hit = opts().filter((o) => picked.has(o.label))
      if (!hit.length) return undefined // 只有补充说明：不编一个空的多选
      return {
        options: hit.map((o) => o.id),
        labels: hit.map((o) => o.label),
        // 补充说明是**这次回答的一部分**：只报勾选项会让模型漏掉用户写的那句话。
        ...(typed ? { text: typed } : {}),
      }
    }
    // choice：**按下标取值**（S-3）。同名选项各自有下标，用 label 反查会命中错的那个；
    // 已选时不再回读输入框（B4：输入是补充说明，不是选择的镜像）。
    const list = opts()
    const at = selIdxOf(it)
    if (at >= 0 && it.options[at] && list[at]) {
      return {
        option: list[at].id,
        label: list[at].label,
        ...(typed ? { text: typed } : {}),
      }
    }
    // 纯自由输入恰好等于某个 label：沿用「人看到什么就发什么」的旧口径。
    const hit = typed ? list.find((o) => o.label === typed) : undefined
    if (hit) return { option: hit.id, label: hit.label }
    // text（含 spec 非法降级成 text 的题）：自由输入就是全部。
    return typed ? { text: typed } : undefined
  }

  // allowEmpty=false：整批都要有答案（继续/完成按钮的语义）；
  // allowEmpty=true：跳过 —— 未答的题按空答案交上去，Go 侧 formatAnswers 会明确写成
  // 「(no answer from the user — no option selected, no text typed)」，模型分得清
  // 「用户跳过了」和「用户答了但答的是空」。设计里 Skip 就是这个语义（parts/ask.js:445-448）。
  const submitAll = (allowEmpty = false) => {
    if (submitted) return // 已提交：再点一次 = 同一批回答发两遍
    if (!allowEmpty && !allAnswered) return // 有未答 → 不提交（按钮禁用兜底）
    // 带上面板正在显示的**这批**的 batch id：主/子可能各有一批在等，
    // 由面板（而非 store 里"最后到达那条"）决定回答发去哪一批。
    // R4：先置「已提交」，再发命令 —— 命令往返期间读者看到的必须是「在等模型」，
    // 而不是一个还能再点的按钮。
    setSubmitted(true)
    answerQuestion(
      question.id,
      items.map((it) => {
        const value = finalValue(it)
        return { question_id: it.id, answer: finalAnswer(it), ...(value ? { value } : {}) }
      }),
    )
  }

  // 预览锚：显示**用户当前选中**选项的预览；还没选时显示第一个带预览的选项
  //（面板一展开就看得见备选长什么样，而不是空白等着点）。点另一个选项即切到它的预览，
  // 单选语义不变（点选 = 作答）。
  const previewFor = (it: PendingQuestionItem): { label: string; preview: string } | null => {
    const withPv = it.options.filter((o) => o.preview)
    if (withPv.length === 0) return null
    // 顺序照设计：指针 > 键盘光标 > 已选 > 第一条带预览的。指针压过键盘，
    // 因为指针的位置是用户刚放下的，键盘光标可能还停在上一次的方向键上。
    const at = selIdxOf(it)
    const cand = [
      hoverIdx >= 0 ? it.options[hoverIdx] : undefined,
      cursor >= 0 ? it.options[cursor] : undefined,
      at >= 0 ? it.options[at] : undefined,
      withPv[0],
    ].find((o) => o && o.preview)
    return cand ? { label: cand.label, preview: cand.preview as string } : null
  }

  // 选项组：带预览时左列竖排、右侧并排预览（预览只在单选出现——多选带 preview 会被
  // 后端 tools/question 拒绝，这里再兜一层）；无预览沿用原来的横排换行按钮。
  // 「多选」的判据只有一处：题型的 `uiKind`（kind=multi 与 v1 的 multi:true 等价，
  // 见 lib/questionOptions.normalizeQuestionKind）—— 不要再用 it.multi 判断第二遍。
  const isMulti = (it: UiQuestion) => it.uiKind === 'multi'
  const renderOptions = (it: UiQuestion, i: number, cur = -1) => {
    const pv = isMulti(it) ? null : previewFor(it)
    const list = (
      <div
        className="ask-list"
        role="group"
        aria-label={t('ask.optionsAria').replace('{n}', String(i + 1))}
        onPointerLeave={() => setHoverIdx(-1)}
      >
        {isMulti(it) && <span className="q-multi-hint">{t('ask.multi')}</span>}
        {it.options.map((o) => {
          const oi = it.options.indexOf(o)
          const sel = isMulti(it)
            ? (multiSel[it.id]?.includes(o.label) ?? false)
            : oi === selIdxOf(it)
          return (
            <button
              key={oi}
              className="ask-opt"
              {...(it.options.indexOf(o) === cur ? { 'data-cursor': '1' } : {})}
              role={isMulti(it) ? 'checkbox' : 'radio'}
              aria-checked={sel}
              // 指针落在一行上时键盘光标要让位（设计 ask.js:461-472 的 sync）：
              // 两个高亮同时亮着，用户会以为选了两个；预览也跟着指针换（shownIdx）
              onPointerEnter={() => {
                setCursor(-1)
                setHoverIdx(it.options.indexOf(o))
              }}
              onClick={() => (isMulti(it) ? toggle(it.id, o.label) : pickAt(it.id, oi))}
            >
              {/* 设计的三段结构：标记（圆点/勾）· 文案 · 序号键位（各占一列，
                  否则每个标签后跟着数字会参差，参差读起来像失误） */}
              <span className="ask-mark" aria-hidden="true" />
              <span className="ask-lab">{o.label}</span>
              {it.options.indexOf(o) < 9 ? <kbd aria-hidden="true">{it.options.indexOf(o) + 1}</kbd> : null}
            </button>
          )
        })}
      </div>
    )
    if (!pv) return list
    // 设计的 .ask-body 本身就是两列（选项 max-content + 预览 1fr），不再套一层
    // 分割容器（实测套了会把选项列撑到 687px、预览顶出卡外）。
    return (
      <>
        {list}
        <div className="ask-pv" role="figure" aria-label={t('ask.previewAria').replace('{label}', pv.label)}>
          <div className="ask-pv-head mono">
            {/* 设计只写一个标签（走 i18n），右侧才是选项名 —— 两处都印名字会把
                同一句话在一行里说两遍 */}
            <span>{t('ask.previewLabel')}</span>
            <span className="ask-pv-which">{pv.label}</span>
          </div>
          {/* 预览是**排版好的纯文本**（parts/ask.css:238-247：mono + pre + 保留
             缩进，ASCII 图换行就不是图了）。所以这里不过 markdown 渲染器。 */}
          <pre key={pv.label} className="ask-pv-pre ask-swap">
            {pv.preview || ''}
          </pre>
        </div>
      </>
    )
  }


  const at = Math.min(step, Math.max(0, items.length - 1))
  const it = items[at]
  const last = at + 1 >= items.length
  const here = isAnswered(it)
  const goNext = () => {
    if (!here || cd?.leftMs === 0) return
    if (last) submitAll()
    else {
      setStep(at + 1)
      setCursor(-1)
      requestAnimationFrame(() => firstRef.current?.focus({ preventScroll: true }))
    }
  }
  return (
    <div className={`dock ask-scope${folded ? ' folded' : ''}`} role="region" aria-label={t('ask.title')}>
      <div className="dock-box">
        <h3
          className="dock-hd"
          role="button"
          tabIndex={0}
          aria-expanded={!folded}
          title={folded ? t('ask.expand') : t('ask.fold')}
          onClick={() => setFolded((v) => !v)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' || e.key === ' ') {
              e.preventDefault()
              setFolded((v) => !v)
            }
          }}
        >
          <span className="chev" aria-hidden="true">{folded ? '▸' : '▾'}</span>
          <span className="q-mark">?</span> {t('ask.title')}
          {question.agentId && (
            <ExternalAgentBadge
              variant="full"
              agentId={question.agentId}
              name={externalAgents.find((a) => a.id === question.agentId)?.name ?? question.agentId}
              size={12}
              className="ask-ext-badge"
            />
          )}
          {cd && (
            <span
              className={`mono dock-countdown${cd.leftMs === 0 ? ' over' : cd.leftMs <= 60_000 ? ' soon' : ''}`}
              title={t('ask.countdownTitle').replace('{total}', String(Math.round((question.timeoutMs ?? 0) / 60_000)))}
            >
              {cd.leftMs === 0 ? t('ask.timedOut') : t('ask.timeLeft').replace('{t}', cd.label)}
            </span>
          )}
          {folded && (
            <span className="dock-fold-hint">
              {t('ask.folded').replace('{n}', String(Math.max(0, items.length - answered)))}
            </span>
          )}
        </h3>
        {!folded && (
          <>
            <div className="q-list">
              <div
                className="ask"
                ref={cardRef}
                tabIndex={0}
                data-form={isMulti(it) ? 'multi' : it.uiKind === 'confirm' || it.uiKind === 'form' ? it.uiKind : previewFor(it) ? 'preview' : 'plain'}
                {...(items.length > 1 ? { 'data-step': '' } : {})}
                role="group"
                aria-labelledby={`ask-q-${it.id}`}
                // 点卡片空白处 = 把键盘拿回来（设计 parts/ask.js:454-460）；落在按钮上
                // 时不抢焦点，否则按钮自己的 ⏎ 会被这一下吃掉
                onPointerDown={(e) => {
                  if ((e.target as HTMLElement).closest('button')) return
                  cardRef.current?.focus({ preventScroll: true })
                }}
                onKeyDown={(e) => {
                  if (e.metaKey || e.ctrlKey || e.altKey) return
                  const tgt = e.target as HTMLElement
                  const inInput = tgt.tagName === 'INPUT' || tgt.tagName === 'TEXTAREA'
                  // 页脚按钮保留自己的键：⏎ 在「上一步」上就该是上一步（设计 ask.js:489）
                  if (tgt.closest('.ask-btn, .ask-all')) return
                  if (!inInput && (e.key === 'ArrowDown' || e.key === 'ArrowUp'
                    || e.key === 'ArrowRight' || e.key === 'ArrowLeft')) {
                    e.preventDefault()
                    const n = it.options.length
                    if (!n) return
                    // 设计里 ←↑ 同义、↓→ 同义（parts/ask.js:497-498）：网格里两个轴都该走
                    const fwd = e.key === 'ArrowDown' || e.key === 'ArrowRight'
                    const next = cursor < 0 ? 0 : (cursor + (fwd ? 1 : -1) + n) % n
                    setCursor(next)
                    return
                  }
                  if (!inInput) {
                    const k = Number(e.key)
                    if (Number.isInteger(k) && k >= 1 && k <= Math.min(9, it.options.length)) {
                      e.preventDefault()
                      const o = it.options[k - 1]
                      setCursor(k - 1)
                      if (isMulti(it)) toggle(it.id, o.label)
                      else pickAt(it.id, k - 1)
                      return
                    }
                  }
                  if (e.key === 'Escape') {
                    // Esc = 跳过这批（设计 ask.js:508）：未答的题按空答案交，不是关掉面板
                    e.preventDefault()
                    submitAll(true)
                    return
                  }
                  if (e.key === 'Enter') {
                    // ⏎：光标处还没选就先选它，已选就下一问/提交
                    if (!inInput && cursor >= 0 && !here) {
                      const o = it.options[cursor]
                      if (o) {
                        e.preventDefault()
                        if (isMulti(it)) toggle(it.id, o.label)
                        else pickAt(it.id, cursor)
                        return
                      }
                    }
                    if (!inInput) {
                      e.preventDefault()
                      goNext()
                    }
                  }
                }}
              >
                {items.length > 1 && (
                  <div className="ask-step">
                    <span>{t('ask.stepOf').replace('{i}', String(at + 1)).replace('{n}', String(items.length))}</span>
                    <span className="ask-dots" aria-hidden="true">
                      {items.map((_, k) => (
                        <i key={k} data-on={k < at ? 'past' : k === at ? 'now' : 'next'} />
                      ))}
                    </span>
                  </div>
                )}
                <div className="ask-head">
                  <span className="ask-ic" aria-hidden="true">
                    <svg viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.5">
                      <circle cx="6" cy="6" r="4.5" />
                      <path d="M4.85 4.7a1.2 1.2 0 1 1 1.55 1.14c-.3.12-.4.36-.4.66" />
                      <path d="M6 8.3h.01" />
                    </svg>
                  </span>
                  <div className="ask-q" id={`ask-q-${it.id}`}>{it.question}</div>
                </div>
                <div className="ask-body" data-kind={it.uiKind}>
                  {/* choice / multi：老版面（选项 + 并排预览）。 */}
                  {(it.uiKind === 'choice' || it.uiKind === 'multi') && it.options.length > 0
                    ? renderOptions(it, at, cursor)
                    : null}
                  {/* confirm：就是「是 / 否」两颗按钮（协议 §2 的 confirm kind）。
                      不做成选项列表 —— 两值判断题摆成列表会被当成"选一个更喜欢的"。 */}
                  {it.uiKind === 'confirm' ? (() => {
                    const spec = it.component?.spec ?? {}
                    const { ok, no } = confirmLabels(it)
                    const danger = spec.danger === true
                    const reason = spec.reason === true
                    const pick = confirmPick[it.id]
                    return (
                      <div className="ask-list" role="group" aria-label={t('ask.kindHints.confirm')}>
                        <button
                          type="button"
                          className="ask-opt"
                          role="radio"
                          aria-checked={pick === 'ok'}
                          {...(danger ? { 'data-danger': '1' } : {})}
                          onClick={() => setConfirmPick((m) => ({ ...m, [it.id]: 'ok' }))}
                        >
                          <span className="ask-mark" aria-hidden="true" />
                          <span className="ask-lab">{ok}</span>
                        </button>
                        <button
                          type="button"
                          className="ask-opt"
                          role="radio"
                          aria-checked={pick === 'no'}
                          onClick={() => setConfirmPick((m) => ({ ...m, [it.id]: 'no' }))}
                        >
                          <span className="ask-mark" aria-hidden="true" />
                          <span className="ask-lab">{no}</span>
                        </button>
                        {reason ? (
                          <input
                            className="w-input ask-reason"
                            value={freeText[it.id] ?? ''}
                            maxLength={500}
                            placeholder={t('widget.reasonPlaceholder')}
                            aria-label={t('widget.reasonAria')}
                            onChange={(e) => setFreeText((m) => ({ ...m, [it.id]: e.target.value }))}
                          />
                        ) : null}
                      </div>
                    )
                  })() : null}
                  {/* form：字段列表（≤6 字段，来自已校验的 spec）。 */}
                  {it.uiKind === 'form' ? (
                    <div className="w-fields">
                      {fieldsOf(it.component).map((f) => {
                        const val = forms[it.id]?.[f.id] ?? ''
                        return (
                          <label key={f.id} className="w-field">
                            <span className="w-field-lab">
                              {f.label}
                              {f.required ? <span aria-hidden="true"> *</span> : null}
                            </span>
                            {f.type === 'select' ? (
                              <select
                                className="w-input w-select"
                                value={val}
                                data-empty={val ? undefined : '1'}
                                onChange={(e) => setFormField(it.id, f.id, e.target.value)}
                              >
                                <option value="">{f.placeholder ?? '—'}</option>
                                {(f.options ?? []).map((o) => (
                                  <option key={o} value={o}>{o}</option>
                                ))}
                              </select>
                            ) : f.type === 'textarea' ? (
                              <textarea
                                className="w-input"
                                rows={3}
                                value={val}
                                maxLength={f.max ?? 500}
                                placeholder={f.placeholder}
                                onChange={(e) => setFormField(it.id, f.id, e.target.value)}
                              />
                            ) : (
                              <input
                                ref={f === fieldsOf(it.component)[0] ? firstRef : undefined}
                                className="w-input"
                                type={f.type === 'number' ? 'number' : 'text'}
                                value={val}
                                maxLength={f.type === 'number' ? undefined : (f.max ?? 500)}
                                placeholder={f.placeholder}
                                onChange={(e) => setFormField(it.id, f.id, e.target.value)}
                              />
                            )}
                          </label>
                        )
                      })}
                    </div>
                  ) : null}
                  {/* 声明有误 → 已降级为自由输入：说清楚，别让读者以为模型只想问一句话。 */}
                  {it.degraded ? (
                    <span className="ask-note" role="note">{t('ask.kindHints.invalid')}</span>
                  ) : null}
                </div>
                {/* 自由输入：choice/multi 是「补充说明」，text 是整题的回答；
                    confirm/form 不需要（答案已经由按钮/字段表达）。
                    **必须是 .ask 的直接子节点**（不在 .ask-body 里）：.ask-body 是
                    选项列 + 预览的网格，input 作为网格项会让 `width:auto` 撑满整列、
                    与选项行差一个 8px 内距（2026-12 报障：输入框左沿顶到卡片边线、
                    右沿压在卡片边线上），带预览时它的 max-content 还会把选项列撑爆
                    （见 ask-runtime.css 的自由输入段）。放外面后按 --ask-gut 与选项
                    的行内距对齐，且不参与那一层的滚动。 */}
                {it.uiKind !== 'confirm' && it.uiKind !== 'form' ? (
                  <input
                    ref={firstRef}
                    name={`question-answer-${at}`}
                    value={freeText[it.id] ?? ''}
                    onChange={(e) => setFreeText((m) => ({ ...m, [it.id]: e.target.value }))}
                    onKeyDown={(e) => {
                      if (e.key !== 'Enter') return
                      if (e.nativeEvent.isComposing || e.keyCode === 229) return
                      e.preventDefault()
                      goNext()
                    }}
                    placeholder={
                      isMulti(it)
                        ? t('ask.placeholderExtra')
                        : it.uiKind === 'choice' && selIdxOf(it) >= 0
                          ? t('ask.placeholderExtra')
                          : it.options.length ? t('ask.placeholderOptions') : t('ask.placeholder')
                    }
                    aria-label={t('ask.inputAria').replace('{n}', String(at + 1))}
                    spellCheck={false}
                  />
                ) : null}
                <div className="ask-foot">
                  {/* R4：提交后这里立刻换成「已提交，等待模型」，并用 live region 播报 ——
                      读者不该对着一个没反应的按钮等一次 LLM 往返。 */}
                  <span
                    className="ask-note"
                    {...(submitted ? { role: 'status', 'aria-live': 'polite' } : {})}
                  >
                    {submitted
                      ? t('ask.submitted')
                      : cd && cd.leftMs === 0
                        ? t('ask.timedOutHint')
                        : t('ask.stepNote').replace('{done}', String(answered)).replace('{total}', String(items.length))}
                  </span>
                  <div className="ask-acts">
                    {/* 多选（含分步批次）给全选/清空、分步给上一问、任何模式都给跳过
                        （未答的题按空答案提交）；最右是继续/提交。 */}
                    {isMulti(it) && it.options.length > 1 && (() => {
                      const picked = multiSel[it.id] ?? []
                      const allPicked = it.options.length > 0 && it.options.every((o) => picked.includes(o.label))
                      return (
                        <button
                          type="button"
                          className="ask-all"
                          disabled={submitted}
                          onClick={() => {
                            // 全选 ⇄ 清空：一个按钮两种文案（设计 ask.js:428-435）
                            it.options.forEach((o) => {
                              const has = picked.includes(o.label)
                              if (allPicked ? has : !has) toggle(it.id, o.label)
                            })
                            setCursor(-1)
                          }}
                        >
                          {allPicked ? t('ask.clearAll') : t('ask.selectAll')}
                        </button>
                      )
                    })()}
                    {items.length > 1 && (
                      <button
                        type="button"
                        className="ask-btn ghost"
                        disabled={at === 0 || submitted}
                        onClick={() => {
                          setStep(at - 1)
                          setCursor(-1)
                        }}
                      >
                        {t('ask.back')}
                      </button>
                    )}
                    <button type="button" className="ask-btn ghost" disabled={submitted} onClick={() => submitAll(true)}>
                      {t('ask.skip')}
                    </button>
                    <button type="button" className="ask-btn go" disabled={!here || submitted || cd?.leftMs === 0} onClick={goNext}>
                      {last ? t('ask.done') : t('ask.next')}
                    </button>
                  </div>
                </div>
              </div>
            </div>
          </>
        )}
      </div>
    </div>
  )
}
