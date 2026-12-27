// widgetSpec.ts —— Agentic UI 组件规范 v1（`ComponentSpec`）的**唯一**校验 / 解析 / 派生入口。
//
// 规范：docs/agentic-ui/10-protocol.md §2（ComponentSpec）、§4（```hai-ui 围栏）、
//       §6（实例状态）、§7（动作消息）。实现口径：30-p0-spec.md §1/§3/§4。
//
// 为什么集中在一个纯函数模块里：
//   · 两条入口共用一套词表 —— 载体 A `ask_user`（工具）与载体 B ```hai-ui（围栏）。
//     两套校验器漂移一次就是「工具收了、组件渲染不了」；共享 fixture
//     `testdata/widgets/*.json` 被 Go 侧（tools/question）与本文件同时读取，谁放宽谁红。
//   · 上限是**硬拒不是截断**（§2）：声明 8 KB / value 2 KB / question 60 / detail 600 /
//     submit.label 20 / 选项 label 80 / form 字段值 500。截断会让「模型以为用户看见了」。
//   · 上下文预算只有压缩一条杠杆（AGENTS.md）→ 这里不生产任何要进 prompt 的常量表，
//     只做数据校验；渲染与回传是 W3 的事。
//   · 状态唯一持久层是会话记录（§6）→ `deriveWidgetState` 每次从消息序列重放，
//     没有服务端 widget 状态库。
//
// 纪律（实现约定，改之前先读）：
//   1. **未知字段丢弃但不报错**；**未知 kind 报错**（`unknown_kind`）。已知字段类型/上限
//      不合法一律拒绝，绝不静默丢弃 —— 丢了就等于替模型改了它想说的话。
//   2. 所有字符串**两端 trim 后**存储（Go 侧对应 strings.TrimSpace）。
//   3. 文本长度按 **Unicode 码点**计（Go: utf8.RuneCountInString）；「KB」按
//      **JSON 序列化后的 UTF-8 字节**计（Go: len(json.Marshal(...))）。两端必须同口径，
//      否则一个中文 question 在 TS 过、Go 不过。
//   4. 校验顺序固定（Go 侧必须照抄，否则同一份输入可能报不同错误码）：
//      not_object → too_large → unknown_kind → question → detail → spec(按 kind) → submit。
//   5. **选项 id 是可选的，label 不是**（2026-12 裁定，解决 §2 与 §3.1 的矛盾）：
//      §3.1 从 v1 `options:["A","B"]` 归一化出来的 spec 本来就没有 id，若在这里要求 id，
//      历史会话与现有技能的写法会整批被判非法。所以：
//        · 有 id → 唯一；`default` 必须指向某个已有 id；
//        · 无 id → 合法，但**禁止 `default`**（无 id 时 default 无锚点：既指不到选项，
//          又会与回传的 option 错位）→ `default_invalid`。
//      **回答值始终带 label**（读者看到什么就发什么）：choice 的值形如
//      `{"option":"b","label":"方案 B"}` —— `option` 取声明里的 id；**没有 id 时由渲染层
//      用下标字符串（"0"…"7"）填充**。补下标是渲染层的事，校验器**不**替它编 id：
//      编出来的 id 会与模型的 default / 审计日志对不上，且同一条消息换次渲染就可能变。
//
// 本模块零 React / 零 store / 零 DOM 依赖（只用 TextEncoder，浏览器与 Node 都有），
// 因此可以被 `node --test`（esbuild 打包后）直接跑。

// ─────────────────────────── 常量（硬上限，改一处就要同步 fixture 与 Go） ───────────────────────────

/** 整份声明的字节上限（§2「整份声明 ≤ 8 KB」）。 */
export const WIDGET_MAX_BYTES = 8192
/** 回答 `value` 序列化后的字节上限（§2「value 序列化 ≤ 2 KB」，由回传侧执行，此处只给口径）。 */
export const WIDGET_VALUE_MAX_BYTES = 2048
/** `question` 码点上限。 */
export const WIDGET_QUESTION_MAX = 60
/** `detail` 码点上限。 */
export const WIDGET_DETAIL_MAX = 600
/** `submit.label` 码点上限。 */
export const WIDGET_SUBMIT_LABEL_MAX = 20
/** 选项 label 码点上限（§2「选项 label ≤80」）。 */
export const WIDGET_OPTION_LABEL_MAX = 80
/** 选项 `detail`（选项下面那行灰色说明）码点上限（§2「≤80 字符」）。 */
export const WIDGET_OPTION_DETAIL_MAX = 80
/** 选项预览（markdown）的字节上限（§2「≤2 KB」）。 */
export const WIDGET_PREVIEW_MAX_BYTES = 2048
/** 选项条目数下限 / 上限（§2「2–8 项」）。 */
export const WIDGET_OPTION_COUNT_MIN = 2
export const WIDGET_OPTION_COUNT_MAX = 8
/** form 字段数上限（§2「≤6 字段」）。 */
export const WIDGET_FORM_FIELD_MAX = 6
/** form 字段值上限（文本类字段的字符数；§2「值 ≤500」）。 */
export const WIDGET_FORM_VALUE_MAX = 500
/** 组件实例 id 形状（§4：`[a-z0-9-]{1,40}`）。 */
export const WIDGET_ID_RE = /^[a-z0-9-]{1,40}$/
/** `submit` 缺省值（§2：缺省 `{label:"确定", mode:"draft"}`）。校验**不填充**，由渲染层取缺省。 */
export const DEFAULT_SUBMIT_LABEL = '确定'
export const DEFAULT_SUBMIT_MODE = 'draft'

// ─────────────────────────── 词表与类型 ───────────────────────────

export type ComponentKind = 'choice' | 'multi' | 'confirm' | 'form' | 'text'

/** 组件 kind 闭集（唯一词表；新增 kind 必须同时过 §9 的共享 fixture）。 */
export const COMPONENT_KINDS: readonly ComponentKind[] = ['choice', 'multi', 'confirm', 'form', 'text']

/**
 * **块树动作**的 kind 值（S3，`render_ui` 的 Button → 待发送条）。
 *
 * 为什么需要一个新值（而不是复用 `choice`/`text`）：动作消息的 `kind` 是「这条 data 该按
 * 哪套语义读」的判据。块树的 data 是**一棵树的控件值快照**（键 = 控件的 `name`），
 * 既不是选项 id、也不是自由文本；混进任何一个既有 kind 都会让消费方按错的语义解释它
 * （例如把 `{"level":3}` 当成 `text` 的 `{text:…}`）。
 *
 * 这是**公开契约的加法**：`10-protocol.md` §7 的 shape 逐字不变（`ui_id/action/kind/data`），
 * 只是 `kind` 的闭集多了这一个值。旧客户端不认识它时，只剩下「`ui_id` + `action`」这条
 * 判定（`parseAction` 只要求形状）—— chip 照样出现，不整块降级。
 */
export const BLOCK_ACTION_KIND = 'block'

/**
 * **Live widget（```html 围栏）动作**的 kind 值（Live Widget v2，`window.hai` → 待发送条）。
 *
 * 与 `block` 同一理由：`data` 是任意表单值/状态快照，既不是选项 id（choice）也不是
 * 自由文本（text），也不是块树的控件值快照（block）——混读会按错的语义解释它。
 * 这是公开契约的加法：Go 侧 `events.ActionKindNames` 同步加 `widget`。
 */
export const WIDGET_ACTION_KIND = 'widget'

/**
 * 动作消息的 kind 闭集 = 5 个组件 kind + `block` + `widget`。
 *
 * 与 `COMPONENT_KINDS` **分开**：组件 kind 是给 `validateComponent` 用的（`block` 不是一种
 * 组件，它没有 question/spec），动作 kind 是给「这条消息该谁读」用的。合成一张表会让
 * `{"kind":"block","question":…}` 通过组件校验，然后在渲染层变成一块空白。
 */
export const ACTION_KINDS: readonly string[] = [...COMPONENT_KINDS, BLOCK_ACTION_KIND, WIDGET_ACTION_KIND]

/** 是不是一个已知的动作 kind（编码前的守门；解码时只要求是字符串，见 `parseAction`）。 */
export function isActionKind(kind: unknown): kind is string {
  return typeof kind === 'string' && ACTION_KINDS.includes(kind)
}

/** 通道 ② 的落点：`draft` = 待发送条；`host` = 宿主副作用（不出消息）。 */
export type SubmitMode = 'draft' | 'host'
export const SUBMIT_MODES: readonly SubmitMode[] = ['draft', 'host']

/** form 字段类型闭集。 */
export type FormFieldType = 'text' | 'textarea' | 'number' | 'select'
export const FORM_FIELD_TYPES: readonly FormFieldType[] = ['text', 'textarea', 'number', 'select']

export interface ComponentSubmit {
  label?: string
  mode?: SubmitMode
}

/** 校验通过后的规范化形态：未知字段已丢弃、字符串已 trim、缺省值**未**填充。 */
export interface ComponentSpec {
  kind: ComponentKind
  question: string
  detail?: string
  spec: Record<string, unknown>
  submit?: ComponentSubmit
}

/** choice / multi 的选项（规范化形态）。 */
export interface WidgetOption {
  /**
   * 选项 id，**可选**。有 id 时回传的 `value.option` 取它；没有 id 时合法（§3.1 的 v1 options
   * 归一化形态），此时回传由渲染层用下标字符串 "0"…"7" 填充 —— 校验器不编 id。
   */
  id?: string
  label: string
  detail?: string
  preview?: string
}

/** form 字段（规范化形态）。 */
export interface WidgetFormField {
  id: string
  label: string
  type: FormFieldType
  options?: string[]
  placeholder?: string
  required?: boolean
  max?: number
}

/** 校验错误码闭集。Go 侧 `ValidParams` 用同一批字符串（见交付给 W2 的契约摘要）。 */
export type WidgetErrorCode =
  | 'not_object'
  | 'too_large'
  | 'unknown_kind'
  | 'question_missing'
  | 'question_too_long'
  | 'detail_invalid'
  | 'detail_too_long'
  | 'spec_invalid'
  | 'options_invalid'
  | 'options_count'
  | 'option_invalid'
  | 'option_id_duplicate'
  | 'option_label_too_long'
  | 'option_detail_invalid'
  | 'option_detail_too_long'
  | 'preview_invalid'
  | 'preview_too_large'
  | 'preview_not_allowed'
  | 'default_invalid'
  | 'bounds_invalid'
  | 'confirm_field_invalid'
  | 'form_invalid'
  | 'form_field_count'
  | 'form_field_duplicate'
  | 'form_max_invalid'
  | 'submit_invalid'
  | 'submit_label_too_long'
  | 'submit_mode_invalid'
  | 'bad_json'
  | 'bad_version'
  | 'bad_id'

/**
 * 校验结果。`id` 只由 `parseHaiUiBlock` 填（围栏声明里的实例 id；缺省为 undefined，
 * 调用方用 `deriveWidgetId(blockId, 围栏正文)` 派生）；`validateComponent` 从不填。
 */
export type ValidationResult =
  | { ok: true; value: ComponentSpec; id?: string }
  | { ok: false; code: WidgetErrorCode; message: string }

/** 动作消息的解码结果（`ui_id` → `uiId`，与 §7 的线上字段名一一对应）。 */
export interface WidgetAction {
  uiId: string
  action: string
  kind?: string
  data?: unknown
}

export interface WidgetAnswer {
  action: string
  data?: unknown
}

export interface WidgetInstanceState {
  spec: ComponentSpec
  answered?: WidgetAnswer
}

/** `deriveWidgetState` 的输入：只读消息（`role` 为 `user` / `assistant` …）。 */
export interface WidgetMessage {
  id: string
  role: string
  text: string
}

// ─────────────────────────── 小工具 ───────────────────────────

type Fail = { ok: false; code: WidgetErrorCode; message: string }
const fail = (code: WidgetErrorCode, message: string): Fail => ({ ok: false, code, message })

const ENC = new TextEncoder()

/** UTF-8 字节数（「KB」的唯一口径，与 Go 的 len(string) 一致）。 */
const utf8Bytes = (s: string): number => ENC.encode(s).length

/** 码点数（与 Go 的 utf8.RuneCountInString 一致；`.length` 是 UTF-16 单元，中文/emoji 会差一）。 */
const cpLen = (s: string): number => Array.from(s).length

/** 字符串字段：非字符串一律当空（再按各字段规则报错或丢弃）。 */
const str = (v: unknown): string => (typeof v === 'string' ? v.trim() : '')

const isPlainObject = (v: unknown): v is Record<string, unknown> =>
  typeof v === 'object' && v !== null && !Array.isArray(v)

/**
 * 「字段没写」的唯一口径：`undefined` **或** `null`（B-4）。
 *
 * Go 侧的 `isJSONNull` 把 `null` 当未声明，TS 曾经把它当类型错误 —— 同一份声明一个接受、
 * 一个拒绝，而模型确实会用 `"id": null` 表示「这个选项没有 id」。两端必须同口径：
 * `null` 一律按**没给**处理（缺省/丢弃），类型错误只留给真正的错类型（数字/布尔/数组）。
 */
const isUnset = (v: unknown): boolean => v === undefined || v === null

/** 序列化字节数；循环引用等异常输入不在这里炸（走 not_object 分支）。 */
function jsonBytes(v: unknown): number {
  try {
    const s = JSON.stringify(v)
    return typeof s === 'string' ? utf8Bytes(s) : 0
  } catch {
    return 0
  }
}

// ─────────────────────────── 校验：ComponentSpec v1 ───────────────────────────

/**
 * 校验一份 `ComponentSpec`（围栏里 `component` 的内容，或 `ask_user` 单题的 `{kind,spec}` 视图）。
 * 通过时返回**规范化**后的值：未知字段丢弃、字符串 trim、缺省值不填充。
 *
 * 校验顺序固定：not_object → too_large → unknown_kind → question → detail → spec → submit。
 */
export function validateComponent(raw: unknown): ValidationResult {
  if (!isPlainObject(raw)) return fail('not_object', '组件声明必须是 JSON 对象')

  const size = jsonBytes(raw)
  if (size > WIDGET_MAX_BYTES) {
    return fail('too_large', `组件声明 ${size} 字节 > ${WIDGET_MAX_BYTES}`)
  }

  const kindRaw = raw.kind
  if (typeof kindRaw !== 'string' || !COMPONENT_KINDS.includes(kindRaw as ComponentKind)) {
    return fail(
      'unknown_kind',
      `未知 kind：${JSON.stringify(kindRaw)}（允许 ${COMPONENT_KINDS.join(' | ')}）`,
    )
  }
  const kind = kindRaw as ComponentKind

  const question = str(raw.question)
  if (!question) return fail('question_missing', 'question 必填（非空字符串）')
  if (cpLen(question) > WIDGET_QUESTION_MAX) {
    return fail('question_too_long', `question ${cpLen(question)} 字 > ${WIDGET_QUESTION_MAX}`)
  }

  let detail: string | undefined
  if (!isUnset(raw.detail)) {
    if (typeof raw.detail !== 'string') return fail('detail_invalid', 'detail 必须是字符串')
    const d = raw.detail.trim()
    if (cpLen(d) > WIDGET_DETAIL_MAX) {
      return fail('detail_too_long', `detail ${cpLen(d)} 字 > ${WIDGET_DETAIL_MAX}`)
    }
    if (d) detail = d
  }

  const spec = normalizeSpec(kind, raw.spec)
  if (!spec.ok) return spec

  const submit = normalizeSubmit(raw.submit)
  if (!submit.ok) return submit

  // 键序固定为 kind → question → detail? → spec → submit?（与 §2 的 jsonc 示例一致，
  // 便于 grep 与快照比较）；可选键不落空值。
  const value: ComponentSpec = {
    kind,
    question,
    ...(detail !== undefined ? { detail } : {}),
    spec: spec.value,
    ...(submit.value !== undefined ? { submit: submit.value } : {}),
  }
  return { ok: true, value }
}

/** 按 kind 规范化 `spec`（各 kind 的字段闭集见 §2 的表格）。 */
function normalizeSpec(
  kind: ComponentKind,
  raw: unknown,
): { ok: true; value: Record<string, unknown> } | Fail {
  // `spec` 缺省等同 `{}`：让 text 直接通过，让 choice/multi/form 落到各自的具体错误码上
  // （「缺少 options」比「spec 缺失」更能让模型自我修正）。
  const src = isUnset(raw) ? {} : raw
  if (!isPlainObject(src)) return fail('spec_invalid', 'spec 必须是对象')

  if (kind === 'choice') {
    const opts = normalizeOptions(src.options, true)
    if (!opts.ok) return opts
    const out: Record<string, unknown> = { options: opts.value }
    if (!isUnset(src.default)) {
      const d = str(src.default)
      const ids = opts.value.map((o) => o.id).filter((x): x is string => typeof x === 'string')
      if (ids.length === 0) {
        return fail(
          'default_invalid',
          '无 id 时 default 无锚点：选项没有 id，default 指不到任何一个（要么给选项 id，要么去掉 default）',
        )
      }
      if (!d || !ids.includes(d)) {
        return fail('default_invalid', `default 必须是已有选项 id（收到 ${JSON.stringify(src.default)}）`)
      }
      out.default = d
    }
    return { ok: true, value: out }
  }

  if (kind === 'multi') {
    // 多选的勾选项无法并排预览 → 显式拒绝 preview（不静默丢弃：丢了等于「模型以为用户看见了」）。
    const opts = normalizeOptions(src.options, false)
    if (!opts.ok) return opts
    const n = opts.value.length
    const out: Record<string, unknown> = { options: opts.value }
    let min = 1
    let max = n
    if (!isUnset(src.min)) {
      if (!Number.isInteger(src.min) || (src.min as number) < 1 || (src.min as number) > n) {
        return fail('bounds_invalid', `min 必须是 1–${n} 的整数（收到 ${JSON.stringify(src.min)}）`)
      }
      min = src.min as number
      out.min = min
    }
    if (!isUnset(src.max)) {
      if (!Number.isInteger(src.max) || (src.max as number) < 1 || (src.max as number) > n) {
        return fail('bounds_invalid', `max 必须是 1–${n} 的整数（收到 ${JSON.stringify(src.max)}）`)
      }
      max = src.max as number
      out.max = max
    }
    if (min > max) return fail('bounds_invalid', `min(${min}) 不能大于 max(${max})`)
    return { ok: true, value: out }
  }

  if (kind === 'confirm') {
    // 字段闭集：{okLabel?, cancelLabel?, danger?:bool, reason?:bool}，其余丢弃。
    const out: Record<string, unknown> = {}
    for (const k of ['okLabel', 'cancelLabel'] as const) {
      const v = src[k]
      if (isUnset(v)) continue
      if (typeof v !== 'string') return fail('confirm_field_invalid', `${k} 必须是字符串`)
      const s = v.trim()
      if (s) out[k] = s
    }
    for (const k of ['danger', 'reason'] as const) {
      const v = src[k]
      if (isUnset(v)) continue
      if (typeof v !== 'boolean') return fail('confirm_field_invalid', `${k} 必须是布尔`)
      out[k] = v
    }
    return { ok: true, value: out }
  }

  if (kind === 'form') {
    const fields = normalizeFields(src.fields)
    if (!fields.ok) return fields
    return { ok: true, value: { fields: fields.value } }
  }

  // text：`spec` 是空对象（§2），全部字段丢弃。
  return { ok: true, value: {} }
}

/** choice / multi 的选项数组：2–8 项、id 唯一、label ≤80、选项 detail ≤80、preview 仅单选。 */
/** choice / multi 的选项数组：2–8 项、label 必填、id 可选但唯一、label ≤80、选项 detail ≤80、preview 仅单选。 */
function normalizeOptions(raw: unknown, allowPreview: boolean): { ok: true; value: WidgetOption[] } | Fail {
  if (!Array.isArray(raw)) return fail('options_invalid', 'spec.options 必须是数组')
  if (raw.length < WIDGET_OPTION_COUNT_MIN || raw.length > WIDGET_OPTION_COUNT_MAX) {
    return fail(
      'options_count',
      `选项 ${raw.length} 个，必须是 ${WIDGET_OPTION_COUNT_MIN}–${WIDGET_OPTION_COUNT_MAX} 个`,
    )
  }
  const out: WidgetOption[] = []
  const seen = new Set<string>()
  for (const it of raw) {
    if (!isPlainObject(it)) return fail('option_invalid', '选项必须是对象 {label, id?}')
    // id 可选（§3.1 归一化形态没有 id）；给了就必须是字符串，trim 后为空等同没给。
    let id: string | undefined
    if (!isUnset(it.id)) {
      if (typeof it.id !== 'string') return fail('option_invalid', '选项的 id 必须是字符串（可以整个省略）')
      const s = it.id.trim()
      if (s) id = s
    }
    const label = str(it.label)
    if (!label) return fail('option_invalid', id ? `选项 ${id} 缺少 label` : '选项缺少 label（label 必填）')
    if (id !== undefined) {
      if (seen.has(id)) return fail('option_id_duplicate', `选项 id 重复：${id}`)
      seen.add(id)
    }
    // 报错时用「id 或 label 前缀」指认是哪一个选项 —— 无 id 的选项不能只印个 undefined。
    const who = id ?? label.slice(0, 12)
    if (cpLen(label) > WIDGET_OPTION_LABEL_MAX) {
      return fail('option_label_too_long', `选项 ${who} 的 label ${cpLen(label)} 字 > ${WIDGET_OPTION_LABEL_MAX}`)
    }
    const opt: WidgetOption = id === undefined ? { label } : { id, label }
    if (!isUnset(it.detail)) {
      if (typeof it.detail !== 'string') return fail('option_detail_invalid', `选项 ${who} 的 detail 必须是字符串`)
      const d = it.detail.trim()
      if (cpLen(d) > WIDGET_OPTION_DETAIL_MAX) {
        return fail('option_detail_too_long', `选项 ${who} 的 detail ${cpLen(d)} 字 > ${WIDGET_OPTION_DETAIL_MAX}`)
      }
      if (d) opt.detail = d
    }
    if (!isUnset(it.preview)) {
      if (typeof it.preview !== 'string') return fail('preview_invalid', `选项 ${who} 的 preview 必须是字符串`)
      // 空 preview 等同缺省（与 lib/questionOptions 同一约定），不占 preview 键。
      if (it.preview.trim()) {
        if (!allowPreview) {
          return fail('preview_not_allowed', `多选题不支持 preview（选项 ${who}）：并排预览只能单选`)
        }
        if (utf8Bytes(it.preview) > WIDGET_PREVIEW_MAX_BYTES) {
          return fail('preview_too_large', `选项 ${who} 的 preview ${utf8Bytes(it.preview)} 字节 > ${WIDGET_PREVIEW_MAX_BYTES}`)
        }
        opt.preview = it.preview
      }
    }
    out.push(opt)
  }
  return { ok: true, value: out }
}

/** form 字段数组：1–6 个、id 唯一、类型闭集、select 必须给非空字符串 options。 */
function normalizeFields(raw: unknown): { ok: true; value: WidgetFormField[] } | Fail {
  if (!Array.isArray(raw)) return fail('form_invalid', 'spec.fields 必须是数组')
  if (raw.length < 1 || raw.length > WIDGET_FORM_FIELD_MAX) {
    return fail('form_field_count', `字段 ${raw.length} 个，必须是 1–${WIDGET_FORM_FIELD_MAX} 个`)
  }
  const out: WidgetFormField[] = []
  const seen = new Set<string>()
  for (const it of raw) {
    if (!isPlainObject(it)) return fail('form_invalid', 'form 字段必须是对象')
    const id = str(it.id)
    const label = str(it.label)
    if (!id) return fail('form_invalid', 'form 字段缺少 id')
    if (!label) return fail('form_invalid', `form 字段 ${id} 缺少 label`)
    if (seen.has(id)) return fail('form_field_duplicate', `form 字段 id 重复：${id}`)
    seen.add(id)

    const type = it.type
    if (typeof type !== 'string' || !FORM_FIELD_TYPES.includes(type as FormFieldType)) {
      return fail('form_invalid', `form 字段 ${id} 的 type 必须是 ${FORM_FIELD_TYPES.join(' | ')}`)
    }
    const field: WidgetFormField = { id, label, type: type as FormFieldType }

    if (field.type === 'select') {
      if (!Array.isArray(it.options) || it.options.length === 0) {
        return fail('form_invalid', `select 字段 ${id} 必须给 non-empty options`)
      }
      const opts = it.options.map((o) => str(o))
      if (opts.some((o) => !o)) return fail('form_invalid', `select 字段 ${id} 的 options 不能有空项`)
      field.options = opts
    }

    if (!isUnset(it.placeholder)) {
      if (typeof it.placeholder !== 'string') return fail('form_invalid', `form 字段 ${id} 的 placeholder 必须是字符串`)
      const p = it.placeholder.trim()
      if (p) field.placeholder = p
    }
    if (!isUnset(it.required)) {
      if (typeof it.required !== 'boolean') return fail('form_invalid', `form 字段 ${id} 的 required 必须是布尔`)
      if (it.required) field.required = true
    }
    if (!isUnset(it.max)) {
      const max = it.max
      if (typeof max !== 'number' || !Number.isFinite(max) || max <= 0) {
        return fail('form_max_invalid', `form 字段 ${id} 的 max 必须是正数（收到 ${JSON.stringify(max)}）`)
      }
      // 文本类的 max 是「值最多几个字符」→ 受 §2 的 500 上限约束；数字类的 max 是业务上界，不受此限。
      if (field.type !== 'number') {
        if (!Number.isInteger(max)) return fail('form_max_invalid', `form 字段 ${id} 的 max 必须是整数`)
        if (max > WIDGET_FORM_VALUE_MAX) {
          return fail('form_max_invalid', `form 字段 ${id} 的 max=${max} 超过值上限 ${WIDGET_FORM_VALUE_MAX}`)
        }
      }
      field.max = max
    }
    out.push(field)
  }
  return { ok: true, value: out }
}

/** `submit`：label ≤20、mode ∈ {draft,host}，其余字段丢弃；全空视为未声明。 */
function normalizeSubmit(raw: unknown): { ok: true; value?: ComponentSubmit } | Fail {
  if (isUnset(raw)) return { ok: true }
  if (!isPlainObject(raw)) return fail('submit_invalid', 'submit 必须是对象')
  const out: ComponentSubmit = {}
  if (!isUnset(raw.label)) {
    if (typeof raw.label !== 'string') return fail('submit_invalid', 'submit.label 必须是字符串')
    const label = raw.label.trim()
    if (cpLen(label) > WIDGET_SUBMIT_LABEL_MAX) {
      return fail('submit_label_too_long', `submit.label ${cpLen(label)} 字 > ${WIDGET_SUBMIT_LABEL_MAX}`)
    }
    if (label) out.label = label
  }
  if (!isUnset(raw.mode)) {
    if (raw.mode !== 'draft' && raw.mode !== 'host') {
      return fail(
        'submit_mode_invalid',
        `submit.mode 必须是 ${SUBMIT_MODES.join(' | ')}（收到 ${JSON.stringify(raw.mode)}；nav 不是 mode）`,
      )
    }
    out.mode = raw.mode
  }
  return { ok: true, value: Object.keys(out).length > 0 ? out : undefined }
}

// ─────────────────────────── 解析：```hai-ui 围栏 ───────────────────────────

/**
 * 解析 `hai-ui` 围栏内容：`{v, id?, component}`（§4）。
 * `code` 既可以是围栏**内**的 JSON 文本（react-markdown 给的 code 就是这个），
 * 也可以带上首尾的 ``` 标记（容错，省得调用方先剥离）。
 *
 * - `v` 必须严格等于 `1`（数字）；
 * - `id` 可选，给了就必须匹配 `^[a-z0-9-]{1,40}$`；缺省时返回的 `id` 是 undefined，
 *   调用方用 `deriveWidgetId(blockId, 围栏正文)` 派生（内容寻址，不用随机数/序号）；
 * - 整块 ≤ 8 KB（先卡原始字节，避免先 JSON.parse 一个巨大的串）。
 *
 * 流式中（围栏未闭合）不归这里管：调用方在解析前就渲染骨架（§4 渲染规则）。
 */
export function parseHaiUiBlock(code: string): ValidationResult {
  const body = stripFence(typeof code === 'string' ? code : '').trim()
  if (!body) return fail('bad_json', 'hai-ui 块为空')
  const size = utf8Bytes(body)
  if (size > WIDGET_MAX_BYTES) return fail('too_large', `hai-ui 块 ${size} 字节 > ${WIDGET_MAX_BYTES}`)

  let parsed: unknown
  try {
    parsed = JSON.parse(body)
  } catch {
    return fail('bad_json', 'hai-ui 块不是合法 JSON')
  }
  if (!isPlainObject(parsed)) return fail('not_object', 'hai-ui 块必须是 JSON 对象 {v,id?,component}')
  if (parsed.v !== 1) {
    return fail('bad_version', `v 必须是 1（收到 ${JSON.stringify(parsed.v)}）`)
  }

  let id: string | undefined
  if (!isUnset(parsed.id)) {
    // 给了就必须是合法 id：null / 大写 / 超长一律拒绝（不猜、不改写）。
    if (typeof parsed.id !== 'string' || !WIDGET_ID_RE.test(parsed.id)) {
      return fail('bad_id', `id 必须匹配 ${WIDGET_ID_RE.source}（收到 ${JSON.stringify(parsed.id)}）`)
    }
    id = parsed.id
  }

  const res = validateComponent(parsed.component)
  if (!res.ok) return res
  return id === undefined ? { ok: true, value: res.value } : { ok: true, value: res.value, id }
}

/** 容错剥离首尾围栏标记（只处理「整段就是一块围栏」的形态）。 */
function stripFence(s: string): string {
  let body = s.replace(/\r\n?/g, '\n')
  const opener = /^\s*(`{3,}|~{3,})[^\n]*\n/.exec(body)
  if (!opener) return body
  body = body.slice(opener[0].length)
  return body.replace(/\n?(`{3,}|~{3,})\s*$/, '\n')
}

// ─────────────────────────── 实例 id ───────────────────────────

/** FNV-1a 32 位（返回无符号整数）。 */
function fnv1a32(s: string): number {
  let h = 0x811c9dc5
  for (const b of ENC.encode(s)) {
    h ^= b
    h = Math.imul(h, 0x01000193)
  }
  return h >>> 0
}

/** 8 位 hex（实例 id 的形状，§4 的 `h-<8hex>`）。 */
const hex8 = (n: number): string => n.toString(16).padStart(8, '0')

/** 围栏正文归一化：统一换行 + 去首尾空白（remark 的 code 值带尾换行，扫描器的不带）。 */
const normFence = (s: unknown): string => (typeof s === 'string' ? s.replace(/\r\n?/g, '\n').trim() : '')

/**
 * 由 `(块 id, 围栏内容)` 派生实例 id：`h-` + 8 位 hex（FNV-1a 32）。
 *
 * 纯函数、无随机、同输入同输出 —— 刷新/重放/两进程算出同一个 id（否则「已回答」态会漂）。
 * 两条硬约束：
 *   1. **两端同一个 seed**：`blockId` 是消息块 id（`WidgetMessage.id`），**不再掺 sessionId**——实例
 *      id 是会话内作用域，`blockId` 在会话内唯一；掺了会话 id 会让重放侧永远查不到渲染侧的实例
 *      （2026-12 阻塞项 B-2：刷新后能再答一次）。
 *   2. **按内容寻址，不按序号**：序号是渲染期累加量，StrictMode 双调用 / 流式切分 / 局部重渲染
 *      都会让它漂，于是同一份声明在两次渲染里拿到两个 id。用围栏正文的 FNV 代替序号，
 *      同样的内容永远派生出同样的 id。
 * 推论：同一块里两份**逐字节相同**的围栏会得到同一个 id —— 那本来就是同一实例的 upsert（§4）。
 */
export function deriveWidgetId(blockId: string, fenceBody: string): string {
  const seed = `${typeof blockId === 'string' ? blockId : ''}#${hex8(fnv1a32(normFence(fenceBody)))}`
  return `h-${hex8(fnv1a32(seed))}`
}

/**
 * Live widget（```html 围栏）实例 id：`hw-<8hex>`（Live Widget v2，§2.4）。
 *
 * 与 `deriveWidgetId` 同一条内容寻址纪律（不用渲染期序号），前缀 `hw-` 与
 * `h-`（hai-ui）/ `bt-`（块树）区分。显式覆盖见 `<meta name="hai-id">`（由
 * livewidget/identity 解析；修复重发时模型照抄该 id，状态才能延续）。
 */
export function deriveLiveWidgetId(blockId: string, fenceBody: string): string {
  const seed = `${typeof blockId === 'string' ? blockId : ''}#${hex8(fnv1a32(normFence(fenceBody)))}`
  return `hw-${hex8(fnv1a32(seed))}`
}

// ─────────────────────────── 状态派生（§6） ───────────────────────────

interface Fence {
  lang: string
  info: string
  body: string
}

/** 扫描 markdown 里的围栏块（``` 或 ~~~，≥3 个标记，闭合必须同字符且不短于开启）。 */
function findFences(text: string): Fence[] {
  const lines = text.replace(/\r\n?/g, '\n').split('\n')
  const out: Fence[] = []
  for (let i = 0; i < lines.length; i++) {
    const m = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(lines[i])
    if (!m) continue
    const marker = m[1][0]
    const len = m[1].length
    const info = m[2].trim()
    let j = i + 1
    let closed = false
    for (; j < lines.length; j++) {
      const c = /^ {0,3}(`{3,}|~{3,})\s*$/.exec(lines[j])
      if (c && c[1][0] === marker && c[1].length >= len) {
        closed = true
        break
      }
    }
    // 未闭合 = 流式中：后面的内容都不算块（§4「围栏未闭合 → 骨架，不解析」）。
    if (!closed) break
    out.push({ lang: (info.split(/\s+/)[0] || '').toLowerCase(), info, body: lines.slice(i + 1, j).join('\n') })
    i = j
  }
  return out
}

/** `{ui_id, action, kind?, data?}` 的动作消息（§7）。判定只看 ui_id + action，其余可选。 */
function parseAction(raw: unknown): WidgetAction | null {
  if (!isPlainObject(raw)) return null
  const uiId = str(raw.ui_id)
  const action = str(raw.action)
  if (!uiId || !action) return null
  if (!isUnset(raw.kind) && typeof raw.kind !== 'string') return null
  const out: WidgetAction = { uiId, action }
  const kind = str(raw.kind)
  if (kind) out.kind = kind
  if (!isUnset(raw.data)) out.data = raw.data
  return out
}

/**
 * 从消息序列重放组件实例状态（§6：唯一持久层是会话记录）。
 *
 * 三条规则：
 *   1. `hai-ui` 块 upsert（同 id 后出现的声明覆盖前者，包括 spec）；
 *   2. user 消息里能解析成 `{ui_id, action, kind?, data?}` 的 json 围栏 → 标记 answered；
 *   3. 同 id 的新声明**保留**已回答态；但 kind 变了按新实例处理（§4），丢掉 answered。
 *
 * 不能解析 / 校验失败的块直接跳过 —— 它们在界面里是「组件格式有误」的普通代码块，
 * 不构成实例（否则一个坏块会占住 id，把后面真正的声明挡掉）。
 * id 缺省的块用 `deriveWidgetId(message.id, 围栏正文)` 派生 —— **与渲染侧同一个函数、同一个 seed**
 * （markdown.tsx 不再自己拼 seed，否则两端算出的 id 不一致，重放永远查不到）。
 */
export function deriveWidgetState(messages: WidgetMessage[]): Map<string, WidgetInstanceState> {
  const out = new Map<string, WidgetInstanceState>()
  if (!Array.isArray(messages)) return out
  for (const m of messages) {
    if (!m || typeof m.text !== 'string') continue
    const isUser = m.role === 'user'
    for (const f of findFences(m.text)) {
      if (f.lang === 'hai-ui') {
        const res = parseHaiUiBlock(f.body)
        if (!res.ok) continue
        const id = res.id ?? deriveWidgetId(m.id, f.body)
        const prev = out.get(id)
        const next: WidgetInstanceState = { spec: res.value }
        if (prev && prev.answered && prev.spec.kind === res.value.kind) next.answered = prev.answered
        out.set(id, next)
        continue
      }
      if (f.lang !== 'json' || !isUser) continue
      let parsed: unknown
      try {
        parsed = JSON.parse(f.body)
      } catch {
        continue
      }
      const a = parseAction(parsed)
      if (!a) continue
      const inst = out.get(a.uiId)
      if (!inst) continue
      const answer: WidgetAnswer = { action: a.action }
      if (!isUnset(a.data)) answer.data = a.data
      out.set(a.uiId, { spec: inst.spec, answered: answer })
    }
  }
  return out
}

// ─────────────────────────── 动作消息编解码（§7） ───────────────────────────

/**
 * 编码动作消息：返回**末尾那段** ```json 围栏文本（不含前后空行）。
 * 调用方拼消息：`const text = body + '\n\n' + encodeWidgetAction(a)`。
 * 字段顺序固定 `ui_id → action → kind → data`（与 §7 的示例逐字一致，便于 grep 与快照）。
 * `data` 为 undefined 时**不写这个键**（读者改过正文就与 payload 脱钩，见 §7）。
 *
 * `kind` 必须在 `ACTION_KINDS` 闭集里：这是一条**出站**契约，写一个没人认识的 kind 等于
 * 发一条消费方只能忽略的消息（静默失败 —— AGENTS.md 明令）。两个调用点都传常量，
 * 所以这里是抛（编程错误），不是返回错误码。
 */
export function encodeWidgetAction(a: { uiId: string; action: string; kind: string; data?: unknown }): string {
  if (!isActionKind(a.kind)) {
    throw new Error(`encodeWidgetAction: 未知 kind ${JSON.stringify(a.kind)}（允许 ${ACTION_KINDS.join(' | ')}）`)
  }
  const obj: Record<string, unknown> = { ui_id: a.uiId, action: a.action, kind: a.kind }
  if (!isUnset(a.data)) obj.data = a.data
  return '```json\n' + JSON.stringify(obj) + '\n```'
}

/**
 * 解码动作消息：从文本末尾往前找第一个能解析成动作的 ```json 围栏。
 * 找不到 / JSON 坏 / 形状不对 → null（调用方按普通 markdown 渲染，绝不吞内容）。
 */
export function decodeWidgetAction(text: string): WidgetAction | null {
  const fences = findFences(typeof text === 'string' ? text : '')
  for (let i = fences.length - 1; i >= 0; i--) {
    const f = fences[i]
    if (f.lang !== 'json') continue
    let parsed: unknown
    try {
      parsed = JSON.parse(f.body)
    } catch {
      continue
    }
    const a = parseAction(parsed)
    if (a) return a
  }
  return null
}
