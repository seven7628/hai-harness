// 报告行的小工具：模板字符串 + 补齐，**不用 printf 风格格式串**。
//
// 为什么（20-perf.md §2.3「仪器本身的三个洞」之三）：Node 的 util.format 只认
// %s/%d/%i/%f/%j/%o，`%-10s %7d %11.1f` 会原样打印字面量 —— 数字还在，但列全歪，
// 报告读起来费劲，而且没人会在读歪掉的表时承认自己看不懂。
//
// 补齐按**显示宽度**算而不是 length：中文表头一个字符占两列，用 String.padEnd 补出来的
// 数字列会和表头错开（这就是「格式串修好了但表还是歪」的坑）。ASCII 与中文同一个口径。

const WIDE = /[\u1100-\u115F\u2E80-\uA4CF\uAC00-\uD7A3\uF900-\uFAFF\uFE30-\uFE6F\uFF00-\uFF60\uFFE0-\uFFE6]/

export function displayWidth(v) {
  let w = 0
  for (const ch of String(v)) w += WIDE.test(ch) ? 2 : 1
  return w
}

/** 左对齐补到 n 个显示列。 */
export function padEnd(v, n) {
  const s = String(v)
  return s + ' '.repeat(Math.max(0, n - displayWidth(s)))
}

/** 右对齐（数字列）补到 n 个显示列。 */
export function padStart(v, n) {
  const s = String(v)
  return ' '.repeat(Math.max(0, n - displayWidth(s))) + s
}

/** 定长小数；非数给 0，避免 NaN 挤坏整列。 */
export function fixed(v, digits = 1) {
  const n = Number(v)
  return (Number.isFinite(n) ? n : 0).toFixed(digits)
}
