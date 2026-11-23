// nativeViewGate 的单元测试：钉住「显示闸门」的口径，尤其是**异步竞态**。
//
// 为什么用假端口而不是 e2e：竞态的关键时序是「show 的 Promise 在抑制生效之后才 resolve」，
// 真实 IPC 的往返是毫秒级、窗口只有几帧 —— e2e 里靠连点碰运气，这里可以精确构造。
// 端到端那一半（真 WebContentsView 真的被藏起来 / 退出后真的恢复）由
// e2e/native/artifacts_page_overlay_e2e.cjs 覆盖。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { showNativeViewGuarded } from './nativeViewGate'

/** 可控端口：记录调用顺序，show 可以被「挂起」，由测试决定什么时候 resolve。 */
function makePort() {
  const calls: string[] = []
  let pending: { promise: Promise<void>; release: () => void } | null = null
  let showError: Error | null = null
  let hideError: Error | null = null
  return {
    calls,
    async show(): Promise<{ ok: true }> {
      calls.push('show')
      if (showError) throw showError
      const held = pending
      pending = null
      if (held) await held.promise
      return { ok: true as const }
    },
    async hide(): Promise<{ ok: true }> {
      calls.push('hide')
      if (hideError) throw hideError
      return { ok: true as const }
    },
    /** 让下一次 show 挂起，返回放行函数。 */
    hold(): () => void {
      let release!: () => void
      const promise = new Promise<void>((r) => { release = r })
      pending = { promise, release }
      return release
    },
    failShowWith(e: Error) { showError = e },
    failHideWith(e: Error) { hideError = e },
  }
}

test('未抑制：只下发一次 show，不 hide，结论 shown', async () => {
  const port = makePort()
  const g = await showNativeViewGuarded(port, () => false, { x: 1, y: 2, width: 30, height: 40 })
  assert.equal(g.outcome, 'shown')
  assert.deepEqual(g.result, { ok: true })
  assert.deepEqual(port.calls, ['show'])
})

test('抑制生效：不下发 show（只 hide 一次），结论 blocked', async () => {
  const port = makePort()
  const g = await showNativeViewGuarded(port, () => true)
  assert.equal(g.outcome, 'blocked')
  assert.equal(g.result, undefined)
  assert.deepEqual(port.calls, ['hide'])
})

test('抑制期间反复调用：始终只有 hide，不会把视图点亮（幂等）', async () => {
  const port = makePort()
  for (let i = 0; i < 5; i++) await showNativeViewGuarded(port, () => true)
  assert.deepEqual(port.calls, ['hide', 'hide', 'hide', 'hide', 'hide'])
})

test('竞态：show 在飞时进了全屏页 → resolve 之后必须补一次 hide', async () => {
  const port = makePort()
  let suppressed = false
  const release = port.hold()
  const pending = showNativeViewGuarded(port, () => suppressed)
  // show 已经下发、还没 resolve —— 此刻用户进了产物列表页（inArtifacts = true）
  await Promise.resolve()
  assert.deepEqual(port.calls, ['show'])
  suppressed = true
  release()
  const g = await pending
  assert.equal(g.outcome, 'hidden-after-show')
  // hide 必须在 show resolve **之后**：顺序就是这条用例的全部意义
  assert.deepEqual(port.calls, ['show', 'hide'])
  assert.deepEqual(g.result, { ok: true })
})

test('hide 失败不改变结论（兜底动作不该把调用方拖进错误路径）', async () => {
  const port = makePort()
  port.failHideWith(new Error('embedHide 挂了'))
  const g = await showNativeViewGuarded(port, () => true)
  assert.equal(g.outcome, 'blocked')
})

test('show 抛错照样上抛（建连失败要能被调用方显示成可重试的横幅）', async () => {
  const port = makePort()
  port.failShowWith(new Error('建连失败'))
  await assert.rejects(() => showNativeViewGuarded(port, () => false), /建连失败/)
  assert.deepEqual(port.calls, ['show'])
})

test('rect 原样透传（视图摆位口径不在闸门里）', async () => {
  const seen: unknown[] = []
  const rect = { x: 10, y: 20, width: 300, height: 400 }
  await showNativeViewGuarded(
    { show: async (r) => { seen.push(r); return null }, hide: () => undefined },
    () => false,
    rect,
  )
  assert.deepEqual(seen, [rect])
})
