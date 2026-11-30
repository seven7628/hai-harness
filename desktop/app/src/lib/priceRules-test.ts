// priceRules-test.ts —— `describeRule`（条件定价规则的人话描述）的单测。
//
// 为什么钉这些：这段文字是用户**唯一**能看到的「为什么这笔贵一倍」的解释。写错的
// 表现全是静默的 —— 界面照样渲染，只是把规则说错：
//
//   ① 星期没折叠（"Mon, Tue, Wed, Thu, Fri" 挤成一行）→ 看得出但难读；
//   ② 跨零点时段写成 "22:00–02:00" 之外的东西 → 用户以为规则不覆盖凌晨；
//   ③ 阶梯说成「超出部分加价」（写 ×N 或 "over"）→ 与官方「整单改价」相反，
//      用户按错误心理预期判断成本；
//   ④ 无条件的规则也拼出 "×" 或空条件 → 界面上出现一行看不懂的符号。
import test from 'node:test'
import assert from 'node:assert/strict'
import { describeMatch, describeRule, fmtDays, fmtHour, fmtHours } from './priceRules'

test('fmtHour 分钟 → HH:MM，-1 表示不限', () => {
  assert.equal(fmtHour(0), '00:00')
  assert.equal(fmtHour(60), '01:00')
  assert.equal(fmtHour(237), '03:57')
  assert.equal(fmtHour(-1), '')
})

test('fmtHours 多窗口与开区间', () => {
  assert.equal(fmtHours([{ from: 60, to: 240 }, { from: 360, to: 600 }]), '01:00–04:00, 06:00–10:00')
  assert.equal(fmtHours([{ from: -1, to: 120 }]), '≤02:00')
  assert.equal(fmtHours([{ from: 1320, to: -1 }]), '≥22:00')
  // 跨零点照原样写（from > to 本身已表达「到次日」）
  assert.equal(fmtHours([{ from: 1320, to: 120 }]), '22:00–02:00')
})

test('fmtDays 连续三天以上折叠成区间', () => {
  assert.equal(fmtDays([1, 2, 3, 4, 5]), 'Mon–Fri')
  assert.equal(fmtDays([1, 3]), 'Mon, Wed')
  // 只有两天不折叠（"Sat–Sun" 反而更长）
  assert.equal(fmtDays([6, 0]), 'Sun, Sat')
  assert.equal(fmtDays([]), '')
})

test('describeMatch 顺序：日子 → 时段 → 档位/规模', () => {
  assert.equal(describeMatch(undefined), '')
  // DeepSeek 形状：工作日 + 两个时段
  assert.equal(
    describeMatch({ cn_workday: true, hours: [{ from: 60, to: 240 }, { from: 360, to: 600 }] }),
    'workdays · 01:00–04:00, 06:00–10:00 UTC',
  )
  assert.equal(describeMatch({ days: [1, 2, 3, 4, 5] }), 'Mon–Fri')
  assert.equal(describeMatch({ date_to: '2026-12-01' }), '<2026-12-01')
  assert.equal(describeMatch({ service_tier: 'flex' }), 'tier=flex')
  assert.equal(describeMatch({ min_prompt_tokens: 200000 }), '≥200000 tok')
})

test('describeRule 倍率 / 阶梯 / 无规则', () => {
  assert.equal(describeRule({ match: { hours: [{ from: 60, to: 240 }] }, factor: 2 }), '01:00–04:00 UTC ×2')
  assert.equal(describeRule({ factor: 0.5 }), '×0.5')
  // 阶梯是整单改价：写成「阈值 → 这套价」，绝不能出现「超出部分」或倍率写法
  assert.equal(
    describeRule({ match: { min_prompt_tokens: 200000 }, tier: { input: 4, output: 40 } }),
    '≥200000 tok → $4/$40',
  )
  // 没有条件的空规则不产出任何符号（否则界面出现一行孤零零的 "×"）
  assert.equal(describeRule({}), '')
  // 生效标记不参与文字（由调用方渲染徽标），不会混进描述里
  assert.equal(describeRule({ match: { cn_workday: true }, factor: 2, active: true }), 'workdays ×2')
})
