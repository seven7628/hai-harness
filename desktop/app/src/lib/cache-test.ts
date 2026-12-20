// cache-test.ts —— 缓存命中率的唯一实现（展示层四个面共用）。
//
// 锁三件事：口径 = cacheRead / input（input 已含命中/写入）；无数据 ≠ 命中 0；
// 上游计数异常（cacheRead > input）不输出 >100 的数，但要能被上层标出来。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { cacheHit, currentContextHit, effectiveInput } from './cache'

test('命中率 = cacheRead / input（input 含命中与写入）', () => {
  // 真实一轮：in 166,201 / cacheRead 164,608 → 99.04%
  const r = cacheHit(164_608, 166_201)
  assert.equal(r.pct?.toFixed(2), '99.04')
  assert.equal(r.overInput, false)
})

test('无数据 ≠ 命中 0%：input 为 0 时不给数', () => {
  assert.deepEqual(cacheHit(0, 0), { overInput: false })
  assert.equal(cacheHit(undefined, undefined).pct, undefined)
})

test('cacheRead 为 0 是「真的没命中」，不是没数据', () => {
  assert.equal(cacheHit(0, 1000).pct, 0)
})

test('上游把 input 报成未命中（cacheRead > input）：夹到 100 并报异常', () => {
  const r = cacheHit(1200, 1000)
  assert.equal(r.pct, 100, '不能输出 120% 这种命中率')
  assert.equal(r.overInput, true, '异常要能被上层说明，不能静默')
})

test('浮点擦边不算异常', () => {
  const r = cacheHit(1000, 1000)
  assert.equal(r.pct, 100)
  assert.equal(r.overInput, false)
})

test('effectiveInput：正常行不变，历史坏行（cacheRead+cacheWrite > input）把缓存补回', () => {
  assert.equal(effectiveInput(166_201, 164_608, 0), 166_201)
  assert.equal(effectiveInput(1206, 434_432, 0), 435_638)
  assert.equal(effectiveInput(100, 200, 300), 600)
  // 修正后再算幂等
  assert.equal(effectiveInput(435_638, 434_432, 0), 435_638)
  // 无数据/非法值不产出 NaN
  assert.equal(effectiveInput(undefined, undefined), 0)
  assert.equal(effectiveInput(Number.NaN, 100), 100)
})

test('非法输入不产出 NaN', () => {
  assert.equal(cacheHit(Number.NaN, 100).pct, 0)
  assert.equal(cacheHit(100, Number.NaN).pct, undefined)
  assert.equal(cacheHit(-5, 100).pct, 0, '负数按 0（上游计数漂移）')
})

test('当前上下文命中率 = 最近一次主 run 调用（跳过子 agent）', () => {
  const turns = [
    { runId: 'r1', input: 1000, cacheRead: 0 },
    { runId: 'main', input: 1000, cacheRead: 900 },
    { runId: 'sub-1', input: 500, cacheRead: 10 }, // 子 agent 的冷前缀不属于「当前上下文」
  ]
  assert.equal(currentContextHit(turns, (r) => r === 'sub-1'), 90)
})

test('没有主 run 调用时不给数（不拿子 agent 的顶）', () => {
  assert.equal(currentContextHit([{ runId: 'sub-1', input: 10, cacheRead: 1 }], () => true), undefined)
  assert.equal(currentContextHit([], () => false), undefined)
})
