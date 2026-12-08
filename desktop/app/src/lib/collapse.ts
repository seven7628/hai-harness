// 长正文折叠的口径（单一来源，UI 壳见 components/collapse/CollapsibleBody.tsx）。
//
// **为什么按行而不是按像素**：产品问题是「收起时最多看几行」，而各处字号/行高并不
// 一样（会话页用户块 13.5/1.6、Hub 气泡 14/1.62，还有整屏缩放与手机端窄列）。行数
// 不会随排版漂移；px 由元素**自身的 computed line-height** 现算（见 lineHeightOf），
// 所以同一个 8 行在两边落地成 ~173px / ~181px —— 样式不同，节奏一致。
//
// 两个数各自对一个坏方向负责：
//   · 上限太小 → 每条稍长的输入都要点「查看完整详情」；
//   · 上限太大 → 一屏里只剩用户自己那段话，回复被顶出可视区。
export const PROMPT_MAX_LINES = 8

// 只藏 1~2 行不值得一个按钮：至少还要藏 3 行才折（也就是 ≤11 行一律不折）。
// 「太多和太少都不好」的另一半 —— 按钮本身也是噪音，别为一条 9 行的消息加它。
export const PROMPT_MIN_EXTRA_LINES = 3

const FALLBACK_LINE_HEIGHT = 22

function usableLineHeight(lineHeight: number): number {
  return Number.isFinite(lineHeight) && lineHeight > 0 ? lineHeight : FALLBACK_LINE_HEIGHT
}

/** 收起态的高度上限（px）：整行换算，别把最后一行切一半。
 *  max-height 也取这个值（内联，单一来源），CSS 里不写死数字。 */
export function collapseLimitPx(lineHeight: number, maxLines: number): number {
  const lines = Number.isFinite(maxLines) && maxLines > 0 ? Math.floor(maxLines) : 1
  return Math.round(usableLineHeight(lineHeight) * lines)
}

/** 要不要折 + 折到多高。contentPx 是**未裁剪**的真实内容高度。
 *  多出来的部分不足 minExtraLines 行时保持全文（不制造「只藏一行」的按钮）。 */
export function collapsePlan(
  contentPx: number,
  lineHeight: number,
  maxLines: number,
  minExtraLines: number,
): { limit: number; collapse: boolean } {
  const lh = usableLineHeight(lineHeight)
  const limit = collapseLimitPx(lh, maxLines)
  const extra = Math.max(0, Number.isFinite(minExtraLines) ? minExtraLines : 0) * lh
  return { limit, collapse: Number.isFinite(contentPx) && contentPx > limit + extra }
}
