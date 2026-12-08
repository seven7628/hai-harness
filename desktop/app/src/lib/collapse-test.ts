// 长文折叠口径单测：钉住「收起时最多几行、什么时候根本不收」这条产品决定。
//
// 这些数字被两边共用（会话页用户块 / Hub 单聊·群聊），改坏了不会报错、只会变成
// 「每条稍长的输入都多一个按钮」或「一屏只剩用户自己那段话」——这正是 2026-12
// 用户提的两个坏方向（太多和太少都不好），所以用单测钉住边界。
import test from 'node:test'
import assert from 'node:assert/strict'
import {
  PROMPT_MAX_LINES,
  PROMPT_MIN_EXTRA_LINES,
  collapseLimitPx,
  collapsePlan,
} from './collapse'

// 会话页用户块：13.5px × 1.6
const LH = 21.6

test('收起高度是整行：行高 × 行数，四舍五入到 px', () => {
  assert.equal(collapseLimitPx(LH, 8), Math.round(LH * 8))
  assert.equal(collapseLimitPx(LH, 8), 173)
  // 字号缩放/手机端行高变了，上限跟着走 —— 不需要第二套阈值
  assert.equal(collapseLimitPx(30, 8), 240)
})

test('刚好 8 行不折（阈值是「高于」而不是「等于」）', () => {
  const { limit, collapse } = collapsePlan(LH * 8, LH, PROMPT_MAX_LINES, PROMPT_MIN_EXTRA_LINES)
  assert.equal(limit, 173)
  assert.equal(collapse, false)
})

test('要藏够 3 行才折：11 行不折，12 行折', () => {
  // 11 行 = 8 行可见 + 3 行藏起来 —— 正好等于「至少藏 3 行」的下界，仍然不折
  assert.equal(collapsePlan(LH * 11, LH, PROMPT_MAX_LINES, PROMPT_MIN_EXTRA_LINES).collapse, false)
  // 12 行才动手：多出来 4 行，按钮不是噪音
  assert.equal(collapsePlan(LH * 12, LH, PROMPT_MAX_LINES, PROMPT_MIN_EXTRA_LINES).collapse, true)
})

test('长文：折到 8 行，剩下的仍然在（limit 不随内容增长）', () => {
  const plan = collapsePlan(LH * 60, LH, PROMPT_MAX_LINES, PROMPT_MIN_EXTRA_LINES)
  assert.equal(plan.collapse, true)
  assert.equal(plan.limit, 173)
})

test('行高缩放：同样的行数在不同排版下折出对应的高度', () => {
  // Hub 气泡 14px × 1.62 = 22.68
  assert.equal(collapsePlan(22.68 * 12, 22.68, PROMPT_MAX_LINES, PROMPT_MIN_EXTRA_LINES).collapse, true)
  // 整屏缩放到 30px 行高时，同样的 12 行仍然是 12 行
  assert.equal(collapsePlan(30 * 12, 30, PROMPT_MAX_LINES, PROMPT_MIN_EXTRA_LINES).collapse, true)
  assert.equal(collapsePlan(30 * 8, 30, PROMPT_MAX_LINES, PROMPT_MIN_EXTRA_LINES).collapse, false)
})

test('脏输入不炸：拿不到行高/高度时按保守口径（不折）', () => {
  // getComputedStyle 在某些隐藏容器里会给出 NaN/0 —— 回落 22px，不能变成「全折」或除零
  assert.equal(collapseLimitPx(Number.NaN, 8), 176)
  assert.equal(collapseLimitPx(0, 8), 176)
  assert.equal(collapsePlan(Number.NaN, LH, PROMPT_MAX_LINES, PROMPT_MIN_EXTRA_LINES).collapse, false)
  // maxLines 非法时至少保留一行，不会折成 0 高
  assert.equal(collapseLimitPx(LH, 0), 22)
})
