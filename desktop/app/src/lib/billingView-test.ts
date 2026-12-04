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

// —— 列表行：每个窗口一行 ——
// 失败方式：只画「最紧窗口」会让用户不知道要等 5h 还是等一周；按用量排序则每家的行顺序
// 都不一样，16 行就没法竖着比。所以：一个窗口一行、顺序按窗口长短、缺读数的窗口也占一行。
test('列表行：每个窗口一行，顺序按窗口长短（5h → week → month），最多 3 行', () => {
  const now = new Date('2026-11-28T10:00:00Z')
  const m = rowMeterOf(quotaSnap([
    { key: 'monthly', label: 'month', percent: 26, resets_at: '2026-12-15T00:00:00Z' },
    { key: 'weekly', label: 'week', percent: 53, resets_at: '2026-11-30T00:00:00Z' },
    { key: 'rolling', label: '5h', percent: 0, resets_at: '2026-11-28T13:30:00Z' },
    { key: 'yearly', label: 'year', percent: 12 },
  ]), now)
  assert.equal(m.kind, 'quota')
  assert.deepEqual(m.lines.map((l) => l.label), ['5h', 'week', 'month']) // 第 4 个窗口被截掉
  assert.deepEqual(m.lines.map((l) => l.percent), [0, 53, 26])
  assert.deepEqual(m.lines.map((l) => l.tone), ['ok', 'ok', 'ok'])
  assert.deepEqual(m.lines.map((l) => l.reset), ['3h 30m', '38h', '16d']) // <48h 用小时，跨过两天才用 d
  assert.equal(m.hasData, true)
})

test('多窗口行（MiniMax model_remains）：key 前缀 <窗口>:<模型> 仍按窗口长短排序', () => {
  // 后端 list 模式把行 key 拼在窗口 key 后面（5h:general / weekly:video）——
  // 只认完整 key 会把它们当未知窗口，稳定排序后 5h 排到 week 后面，扫描顺序就乱了。
  const m = rowMeterOf(quotaSnap([
    { key: 'weekly:general', label: 'general · week', percent: 39 },
    { key: 'weekly:video', label: 'video · week', percent: 0 },
    { key: '5h:general', label: 'general · 5h', percent: 17.5 },
  ]))
  // 5h 在输入里排最后，但 rank(5h)=0 必须提到最前；两个 week 保持后端顺序（稳定排序）。
  assert.deepEqual(m.lines.map((l) => l.label), ['general · 5h', 'general · week', 'video · week'])
  assert.deepEqual(m.lines.map((l) => l.percent), [17.5, 39, 0])
})

test('列表行：读数缺失的窗口占一行（—），不冒充 0%', () => {
  const m = rowMeterOf(quotaSnap([
    { key: 'weekly', label: 'week', percent: 91 },
    { key: 'monthly', label: 'month' }, // 上游没给读数
  ]))
  assert.deepEqual(m.lines.map((l) => l.percent), [91, undefined])
  assert.deepEqual(m.lines.map((l) => l.tone), ['danger', 'muted'])
  assert.equal(rowMeterOf(quotaSnap([])).kind, 'noReading')
})

test('列表行：余额 / 仅已用 分开标（组件据此决定「余额」还是「本期已用」前缀）', () => {
  const bal = rowMeterOf(balanceSnap(-0.02))
  assert.equal(bal.kind, 'balance')
  assert.equal(bal.primary, '¥-0.02')
  assert.equal(bal.tone, 'danger')
  assert.deepEqual(bal.lines, [])
  const usedOnly = rowMeterOf({ provider: 'x', fetched_at: '', kind: 'balance', used: { amount: 12.3, currency: 'USD' } })
  assert.equal(usedOnly.kind, 'used')
  assert.equal(usedOnly.primary, '$12.30')
})

test('列表行：无能力 / 未连接整块留空；出错给 error；stale 降为 muted', () => {
  const unsupported: BillingSnapshot = { provider: 'openai', fetched_at: '', kind: 'none', error_code: 'billing_unsupported' }
  assert.deepEqual(rowMeterOf(unsupported), { kind: 'none', primary: '', tone: 'muted', lines: [], hasData: false })
  assert.equal(rowMeterOf(undefined).kind, 'none')
  assert.equal(rowMeterOf({ ...balanceSnap(1), not_connected: true, error_code: 'billing_no_key' }).kind, 'none')
  const err = rowMeterOf({ ...balanceSnap(1), balance: undefined, error_code: 'billing_network' })
  assert.equal(err.kind, 'error')
  assert.equal(err.hasData, false)
  // 刷新失败但留着旧读数：照常显示，色调降级（不因为旧的 95% 报 danger）
  const stale = rowMeterOf({ ...quotaSnap([{ key: 'weekly', label: 'week', percent: 95 }]), error_code: 'billing_network', stale: true })
  assert.equal(stale.lines[0].percent, 95)
  assert.equal(stale.lines[0].tone, 'muted')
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

// —— 已满 / 倒计时 ——
// 「100%」有两种来源：真到顶（上游 status=rate-limited），或 99.6% 被四舍五入 ——
// 只看数字分不开，所以徽标**只认 status**，并且按窗口各自标记。
test('已满：只认上游 status，逐窗口标记', () => {
  const m = rowMeterOf(quotaSnap([
    { key: 'weekly', label: 'week', percent: 100, status: 'rate-limited' },
    { key: 'monthly', label: 'month', percent: 100, status: 'ok' }, // 只是舍入到 100
  ]))
  assert.deepEqual(m.lines.map((l) => l.limited), [true, false])
  assert.equal(meterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 100, status: 'ok' }])).limited, false)
})

// 倒计时跟每一行自己的 reset：不编造（缺时间 / 已过重置点都是空字符串），
// 这样「3d 后重置」永远能对应到上面那一行，而不是猜是谁的。
test('倒计时：跟着各自窗口的 reset，时间注入后才可断言', () => {
  const now = new Date('2026-11-28T10:00:00Z')
  const m = rowMeterOf(quotaSnap([
    { key: 'monthly', label: 'month', percent: 96, resets_at: '2026-12-12T09:52:20Z' },
    { key: 'weekly', label: 'week', percent: 70, resets_at: '2026-11-30T00:00:00Z' },
    { key: 'rolling', label: '5h', percent: 0, resets_at: '2026-11-28T13:30:00Z' },
  ]), now)
  assert.deepEqual(m.lines.map((l) => [l.label, l.reset]), [
    ['5h', '3h 30m'],
    ['week', '38h'],
    ['month', '13d'], // 13 天 23h → 向下取整
  ])
})

test('倒计时：缺时间 / 已过期 / 余额型一律留空（不显示 0h、不显示「已过期」）', () => {
  const now = new Date('2026-11-28T10:00:00Z')
  const noTime = rowMeterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 51 }]), now)
  assert.equal(noTime.lines[0].reset, '')
  const past = rowMeterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 51, resets_at: '2026-11-28T09:00:00Z' }]), now)
  assert.equal(past.lines[0].reset, '')
  const soon = rowMeterOf(quotaSnap([{ key: 'weekly', label: 'week', percent: 51, resets_at: '2026-11-28T10:30:00Z' }]), now)
  assert.equal(soon.lines[0].reset, '30m')
  assert.deepEqual(rowMeterOf(balanceSnap(10), now).lines, [])
})
