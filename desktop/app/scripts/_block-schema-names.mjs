// 组件名「有没有漏进 schema」的**唯一判定**（`test-render-ui-budget.mjs` 与
// `test-render-ui-schema.mjs` 共用；2026-12 复核 W15-S1）。
//
// 旧断言只查 `bytes.includes('"Card"')` —— 也就是「名字带引号出现」。这条对**枚举**有效，
// 对**提示词**无效：description 里本来就有 8 个常驻名字（§6 的设计：常驻只留模型最常需要的
// 入口，其余 24 个按需发现），而常驻 8 名是**不带引号的自然语言**。于是旧断言的意思其实
// 是「不许出现 `"Card"` 这个 JSON 字符串字面量」，标签却写成「20 个类型名一个都不出现」——
// 一条看起来查得很宽、实际只查引号的断言，比没有断言更危险（它给出的安全感是假的）。
//
// 现在的口径分两半，各自说自己查的是什么：
//   ① **parameters 子树（= 模型看到的 JSON Schema）**：任何**字符串值**里出现组件名即红。
//      这里是机器读的东西 —— 出现名字只可能是 enum/oneOf/示例，那就是 §5 禁止的「组件清单
//      进 schema」。（键名不查：`blocks` / `items` 这些是字段名，不是组件名。）
//   ② **description（= 自然语言提示词）**：只许出现**常驻 8 名**，其余 20 个名字出现即红。
//      常驻 8 名是设计（`tools/render_ui/render_ui.go` 的 description 注释），禁的是「把
//      完整词表抄进提示词」—— 那会让每轮都多付钱，且与「按需发现」的产品决定冲突。

/**
 * 常驻 8 名（= `tools/render_ui/render_ui.go` 的 `description` 里点名的那 8 个）。
 *
 * 改这里 = 改常驻名单 = schema 字节变化（一次性前缀缓存失效，要在
 * `test-render-ui-schema.mjs` 的 SNAPSHOT 注释里写上为什么）。**不是**完整词表 ——
 * 完整词表从 `src/lib/blockSpec.ts` 的 `BLOCK_TYPE_NAMES + BLOCK_PRESET_NAMES` 取。
 */
export const RESIDENT_NAMES = ['KpiCard', 'LogTable', 'Compare', 'Card', 'Table', 'Text', 'Button', 'Input']

/** 递归收集一棵 JSON 值里所有**字符串值**（不含键名）。 */
export function stringValues(value) {
  const out = []
  const walk = (v) => {
    if (typeof v === 'string') out.push(v)
    else if (Array.isArray(v)) for (const it of v) walk(it)
    else if (v && typeof v === 'object') for (const it of Object.values(v)) walk(it)
  }
  walk(value)
  return out
}

/**
 * `text` 里出现了 `names` 中的哪些名字（**整词**匹配，不用引号）。
 *
 * 整词匹配的边界：`Tab` 不该在 `Table` 里命中、`Text` 不该在 `Textarea` 里命中。
 * `\b` 在 CJK 与 ASCII 之间也成立（中文不是 word 字符），所以「常用：Card Table」照样命中。
 */
export function namesInText(text, names) {
  const s = String(text ?? '')
  return names.filter((n) => new RegExp(`\\b${n}\\b`).test(s))
}

/** `value`（任意 JSON 子树）的字符串值里出现了哪些名字。 */
export function namesInValues(value, names) {
  const haystack = stringValues(value)
  return names.filter((n) => haystack.some((s) => new RegExp(`\\b${n}\\b`).test(s)))
}

/** 「8 名常驻是 §6 的设计，禁的是 enum」——两个脚本的断言标签用同一句话。 */
export const NAMES_RULE =
  '8 名常驻是 §6 的设计（description 里的自然语言），禁的是 enum/组件清单进 parameters'
