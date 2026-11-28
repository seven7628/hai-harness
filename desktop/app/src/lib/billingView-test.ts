// billingView-test.ts —— 余额/配额展示口径单测（node:test，无 DOM）。
//
// 为什么值得钉：这三条错了，用户会**读反**额度，而不是看到一个明显的报错：
//   · 读数缺失被当成 0% → 以为「这个月一点没用」；
//   · 最紧窗口取错 → 以为还有余量，实际下一小时就会 429；
//   · 剩余百分比没翻转 → 满额显示 100%（方向完全相反，Minimax/Copilot 的语义）。
//
// 运行：esbuild bundle 后 node --test（见 package.json 的 test:billing-view）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { fmtMoney, localSpendAll, localSpendOf, meterOf, resetIn, rowMeterOf, sortedWindows, toneOfPercent, worstWindow } from './billingView'
import type { BillingSnapshot } from '../transport/types'

const quotaSnap = (windows: BillingSnapshot['windows']): BillingSnapshot => ({
  provider: 'opencode',
  fetched_at: '2026-11-07T10:00:00Z',
  kind: 'quota',
  windows,
})

const balanceSnap = (amount: number, currency = 'CNY'): BillingSnapshot => ({
  provider: 'deepseek',
  fetched_at: '2026-11-07T10:00:00Z',
  kind: 'balance',
  balance: { amount, currency },
})

test('阈值：<70 中性、70–90 警告、>=90 危险', () => {
  assert.equal(toneOfPercent(0), 'ok')
  assert.equal(toneOfPercent(69.9), 'ok')
  assert.equal(toneOfPercent(70), 'warn')
  assert.equal(toneOfPercent(89.9), 'warn')
  assert.equal(toneOfPercent(90), 'danger')
  assert.equal(toneOfPercent(100), 'danger')
  assert.equal(toneOfPercent(Number.NaN), 'muted')
})

test('最紧窗口：取 percent 最大，读数缺失的不参与（缺失 ≠ 0%）', () => {
  const snap = quotaSnap([
    { key: 'rolling', label: '5h', percent: 0 },
    { key: 'weekly', label: 'week', percent: 48 },
    { key: 'monthly', label: 'month', percent: 24 },
    { key: 'unknown' }, // 没有读数
  ])
  assert.equal(worstWindow(snap)?.key, 'weekly')
  // 全部缺失 → undefined（调用方据此显示「读数缺失」，而不是挑一个 0%）
  assert.equal(worstWindow(quotaSnap([{ key: 'x' }])), undefined)
  assert.equal(worstWindow(undefined), undefined)
})

test('列表 chip：窗口形状 → 「week 48%」+ 对应色调', () => {
  const m = meterOf(quotaSnap([
    { key: 'rolling', label: '5h', percent: 5 },
    { key: 'weekly', label: 'week', percent: 48 },
  ]))
  assert.equal(m.text, 'week 48%')
  assert.equal(m.tone, 'ok')
  assert.equal(m.hasData, true)
  // 90% 以上切危险色
  assert.equal(meterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 91 }])).tone, 'danger')
})

test('列表 chip：读数缺失显示 —（不是 0%）', () => {
  const m = meterOf(quotaSnap([{ key: 'weekly', label: 'week' }]))
  assert.equal(m.text, '—')
  assert.equal(m.hint, 'no-reading')
  assert.equal(m.hasData, false)
})

test('列表 chip：余额 → 带币种符号；余额为负 → 危险色', () => {
  assert.equal(meterOf(balanceSnap(-0.02)).text, '¥-0.02')
  assert.equal(meterOf(balanceSnap(-0.02)).tone, 'danger')
  assert.equal(meterOf(balanceSnap(12.5, 'USD')).text, '$12.50')
  assert.equal(meterOf(balanceSnap(12.5, 'USD')).tone, 'ok')
  // 未知币种退化为「代码 + 金额」
  assert.equal(meterOf(balanceSnap(3, 'EUR')).text, 'EUR 3.00')
})

test('列表 chip：未连接 / 出错 / 无能力都不占位（text 为空）', () => {
  const nokey: BillingSnapshot = { ...balanceSnap(1), balance: undefined, not_connected: true, error_code: 'billing_no_key' }
  assert.equal(meterOf(nokey).text, '')
  assert.equal(meterOf({ ...balanceSnap(1), error_code: 'billing_network' }).text, '')
  assert.equal(meterOf({ provider: 'x', fetched_at: '', kind: 'none' }).text, '')
  assert.equal(meterOf(undefined).text, '')
})

test('只有用量没有余额（new-api 哨兵额度）→ 显示已用金额', () => {
  const snap: BillingSnapshot = {
    provider: 'bailong', fetched_at: '', kind: 'balance',
    used: { amount: 122.39, currency: 'USD' },
  }
  assert.equal(meterOf(snap).text, '$122.39')
  assert.equal(meterOf(snap).hint, 'used-only')
})

test('本地花费：按 provider 归集，跨月只算本月，裸模型名不计入', () => {
  const rows = [
    { Day: '2026-10-31', Model: 'deepseek/deepseek-v4-flash', CostUsd: 9 },   // 上月
    { Day: '2026-11-01', Model: 'deepseek/deepseek-v4-flash', CostUsd: 1.5 },
    { Day: '2026-11-06', Model: 'deepseek/deepseek-chat', CostUsd: 2.5 },
    { Day: '2026-11-06', Model: 'opencode/kimi-k3', CostUsd: 4 },              // 别的 provider
    { Day: '2026-11-06', Model: 'no-provider-model', CostUsd: 7 },             // 无 provider 前缀
  ]
  const now = new Date(2026, 10, 6) // 2026-11-06（本地时区）
  const s = localSpendOf(rows, 'deepseek', now)
  assert.equal(s.todayUsd, 2.5)
  assert.equal(s.monthUsd, 4.0)
  assert.equal(localSpendOf(rows, 'nobody', now).monthUsd, 0)
  assert.deepEqual(localSpendOf(undefined, 'deepseek', now), { todayUsd: 0, monthUsd: 0 })
})

test('详情窗口排序：已用高的在前，读数缺失的垫底', () => {
  const ws = sortedWindows(quotaSnap([
    { key: 'a' }, { key: 'b', percent: 12 }, { key: 'c', percent: 88 },
  ]))
  assert.deepEqual(ws.map((w) => w.key), ['c', 'b', 'a'])
})

test('重置时间相对说法', () => {
  const now = new Date('2026-11-07T10:00:00Z')
  assert.equal(resetIn('2026-11-07T10:30:00Z', now), '30m')
  assert.equal(resetIn('2026-11-07T13:00:00Z', now), '3h')
  assert.equal(resetIn('2026-11-09T11:00:00Z', now), '2d')
  assert.equal(resetIn('2026-11-07T09:00:00Z', now), '') // 过去的不显示
  assert.equal(resetIn(undefined, now), '')
  assert.equal(resetIn('not-a-date', now), '')
})

test('金额格式化：千位以上取整，未知币种带代码', () => {
  assert.equal(fmtMoney({ amount: 1234.56, currency: 'USD' }), '$1235')
  assert.equal(fmtMoney(undefined), '')
})

test('刷新失败但保留旧读数（stale）：照常显示数字，色调降为 muted', () => {
  const stale: BillingSnapshot = {
    ...balanceSnap(-0.02), error_code: 'billing_network', stale: true,
  }
  const m = meterOf(stale)
  assert.equal(m.text, '¥-0.02') // 旧值不能被抹成空白
  assert.equal(m.tone, 'muted')
  assert.equal(m.hasData, true)

  const staleQuota: BillingSnapshot = {
    ...quotaSnap([{ key: 'weekly', label: 'week', percent: 95 }]), error_code: 'billing_network', stale: true,
  }
  assert.equal(meterOf(staleQuota).text, 'week 95%')
  assert.equal(meterOf(staleQuota).tone, 'muted') // 不因为 95% 报 danger —— 那是过期读数
})

// —— 列表行（两行制）口径 ——
// 这条口径的失败方式很隐蔽：行内只出最紧窗口、rest 为空，用户会以为「只有一个窗口」，
// 于是不知道该等 5h 还是等一周 —— 所以 rest 的排序与截断都要钉住。
test('列表行：主读数=最紧窗口，rest=其余窗口（已用降序，最多 2 个）', () => {
  const snap = quotaSnap([
    { key: 'rolling', label: '5h', percent: 5 },
    { key: 'weekly', label: 'week', percent: 48 },
    { key: 'monthly', label: 'month', percent: 24 },
    { key: 'yearly', label: 'year', percent: 12 },
  ])
  const m = rowMeterOf(snap)
  assert.equal(m.kind, 'quota')
  assert.equal(m.primary, 'week 48%')
  assert.equal(m.percent, 48)
  assert.equal(m.tone, 'ok')
  assert.deepEqual(m.rest, ['month 24%', 'year 12%']) // 第 4 个窗口被截掉（行内放不下）
  assert.equal(m.hasData, true)
})

test('列表行：0% 的窗口可以当主读数，但读数缺失的窗口既不进主读数也不进 rest', () => {
  const onlyZero = rowMeterOf(quotaSnap([{ key: 'rolling', label: '5h', percent: 0 }]))
  assert.equal(onlyZero.primary, '5h 0%')
  assert.deepEqual(onlyZero.rest, [])
  const withMissing = rowMeterOf(quotaSnap([
    { key: 'weekly', label: 'week', percent: 91 },
    { key: 'monthly', label: 'month' }, // 无读数
  ]))
  assert.equal(withMissing.primary, 'week 91%')
  assert.deepEqual(withMissing.rest, [])   // 缺失 ≠ 0%，不进 rest
  assert.equal(withMissing.tone, 'danger')
})

test('列表行：余额 / 仅已用 分开标（组件据此决定「余额」还是「本期已用」前缀）', () => {
  assert.equal(rowMeterOf(balanceSnap(-0.02)).kind, 'balance')
  assert.equal(rowMeterOf(balanceSnap(-0.02)).primary, '¥-0.02')
  assert.equal(rowMeterOf(balanceSnap(-0.02)).tone, 'danger')
  const usedOnly = rowMeterOf({ provider: 'x', fetched_at: '', kind: 'balance', used: { amount: 12.3, currency: 'USD' } })
  assert.equal(usedOnly.kind, 'used')
  assert.equal(usedOnly.primary, '$12.30')
  assert.deepEqual(usedOnly.rest, [])
})

test('列表行：无能力 / 未连接整块留空；出错给 error；stale 降为 muted', () => {
  const unsupported: BillingSnapshot = { provider: 'openai', fetched_at: '', kind: 'none', error_code: 'billing_unsupported' }
  assert.deepEqual(rowMeterOf(unsupported), { kind: 'none', primary: '', label: '', value: '', tone: 'muted', limited: false, rest: [], reset: '', resetName: '', hasData: false })
  assert.deepEqual(rowMeterOf(undefined).kind, 'none')
  assert.equal(rowMeterOf({ ...balanceSnap(1), not_connected: true, error_code: 'billing_no_key' }).kind, 'none')
  const err = rowMeterOf({ ...balanceSnap(1), balance: undefined, error_code: 'billing_network' })
  assert.equal(err.kind, 'error')
  assert.equal(err.primary, '')
  assert.equal(err.hasData, false)
  // 刷新失败但留着旧读数：照常显示，色调降级（不因为旧的 95% 报 danger）
  const stale = rowMeterOf({ ...quotaSnap([{ key: 'weekly', label: 'week', percent: 95 }]), error_code: 'billing_network', stale: true })
  assert.equal(stale.primary, 'week 95%')
  assert.equal(stale.tone, 'muted')
})

test('本地花费一次扫完：按 provider 分组，裸模型名不计，跨月不进本月', () => {
  const rows = [
    { Day: '2026-10-31', Model: 'deepseek/x', CostUsd: 9 },
    { Day: '2026-11-01', Model: 'deepseek/x', CostUsd: 1.5 },
    { Day: '2026-11-06', Model: 'deepseek/y', CostUsd: 2.5 },
    { Day: '2026-11-06', Model: 'opencode/z', CostUsd: 4 },
    { Day: '2026-11-06', Model: 'bare-model', CostUsd: 7 },
  ]
  const now = new Date(2026, 10, 6)
  const all = localSpendAll(rows, now)
  assert.deepEqual(all.get('deepseek'), { todayUsd: 2.5, monthUsd: 4 })
  assert.deepEqual(all.get('opencode'), { todayUsd: 4, monthUsd: 4 })
  assert.equal(all.get('bare-model'), undefined)
  assert.equal(all.size, 2)
  // 单家口径与分组口径一致
  assert.deepEqual(localSpendOf(rows, 'deepseek', now), all.get('deepseek'))
})

// —— 已达上限（上游 status=rate-limited）——
// 这条口径的失败方式刚好是用户报的那个 bug 的反面：「100%」既可能是真满额，
// 也可能只是 99.6% 被四舍五入 —— 只有上游的 status 才能区分，所以徽标**只认 status**。
test('已达上限：只认上游 status，不按 percent=100 猜', () => {
  const capped = meterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 100, status: 'rate-limited' }]))
  assert.equal(capped.limited, true)
  assert.equal(capped.tone, 'danger')

  // 100% 但没有 status（或 status=ok）→ 不画徽标（可能只是舍入）
  const rounded = meterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 100, status: 'ok' }]))
  assert.equal(rounded.limited, false)
  assert.equal(meterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 100 }])).limited, false)

  // 刚用 1% 的窗口：是 1%，不是「已满」
  const one = meterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 1, status: 'ok' }]))
  assert.equal(one.text, 'week 1%')
  assert.equal(one.limited, false)

  // 余额型没有窗口状态，永远不带徽标
  assert.equal(meterOf(balanceSnap(10)).limited, false)
})

test('已达上限的行：徽标只跟着主读数（最紧窗口），其余窗口进 rest', () => {
  // 只有 month 满了：徽标属于主读数，别的窗口（5h 3% / week 56%）不该被说成满
  const capped = rowMeterOf(quotaSnap([
    { key: 'monthly', label: 'month', percent: 100, status: 'rate-limited' },
    { key: 'rolling', label: '5h', percent: 3, status: 'ok' },
    { key: 'weekly', label: 'week', percent: 56, status: 'ok' },
  ]))
  assert.equal(capped.primary, 'month 100%')
  assert.equal(capped.limited, true)
  assert.deepEqual(capped.rest, ['week 56%', '5h 3%'])

  const fine = rowMeterOf(quotaSnap([
    { key: 'monthly', label: 'month', percent: 56, status: 'ok' },
    { key: 'weekly', label: 'week', percent: 1, status: 'ok' },
  ]))
  assert.equal(fine.primary, 'month 56%')
  assert.equal(fine.limited, false)
  assert.equal(rowMeterOf(balanceSnap(0)).limited, false)
})

// —— 列表行的「还剩多久刷新」——
// 用户要的是一眼看出「什么时候回血」，所以倒计时跟主读数同一个窗口（最紧的那个），
// 并且**不编造**：上游没给时间、时间已过、余额型（没有窗口）都必须是空字符串。
test('列表行倒计时：取主读数那个窗口，时间注入后才谈得上可断言', () => {
  const now = new Date('2026-11-28T10:00:00Z')
  const snap = quotaSnap([
    { key: 'monthly', label: 'month', percent: 96, status: 'ok', resets_at: '2026-12-12T09:52:20Z' },
    { key: 'weekly', label: 'week', percent: 70, status: 'ok', resets_at: '2026-11-30T00:00:00Z' },
    { key: 'rolling', label: '5h', percent: 0, status: 'ok', resets_at: '2026-11-28T13:30:00Z' },
  ])
  const rm = rowMeterOf(snap, now)
  assert.equal(rm.primary, 'month 96%')
  // label / value 是 primary 的两半：列表按列渲染（窗口名 / 条 / 百分比 / 已满 / 倒计时），
  // 拆不开就只能整串文字，百分比列就会随窗口名长短左右跳。
  assert.equal(rm.label, 'month')
  assert.equal(rm.value, '96%')
  assert.equal(rm.resetName, 'month')
  assert.equal(rm.reset, '13d') // 13 天 23h → 向下取整（差 8 分钟不满 14 天）
  // 说明「谁的重置」：悬停提示要知道是哪个窗口，不然 14d 不知道该等什么
  assert.equal(rm.resetName, 'month')

  // 5h 未开窗时上游给的是「现在 +5h」的预测值 —— 照样显示，但它是 5h 的（不是 month 的）
  const rollingFirst = rowMeterOf(quotaSnap([{ key: 'rolling', label: '5h', percent: 0, resets_at: '2026-11-28T13:30:00Z' }]), now)
  assert.equal(rollingFirst.reset, '3h 30m')
})

test('列表行倒计时：缺时间 / 已过期 / 余额型一律留空（不显示 0h、不显示「已过期」）', () => {
  const now = new Date('2026-11-28T10:00:00Z')
  assert.equal(rowMeterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 51 }]), now).reset, '')
  assert.equal(rowMeterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 51, resets_at: '2026-11-28T09:00:00Z' }]), now).reset, '')
  const bal = rowMeterOf(balanceSnap(10), now)
  assert.equal(bal.reset, '')
  assert.equal(bal.label, '')
  assert.equal(bal.value, '¥10.00') // 余额保留两位：¥10 会让人以为是整数
  assert.equal(rowMeterOf(undefined, now).reset, '')
  assert.equal(rowMeterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 51, resets_at: '2026-11-28T10:30:00Z' }]), now).reset, '30m')
})
