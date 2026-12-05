import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  ASYNC_EVENTS,
  HOOK_EVENTS,
  MAX_STATUS_MESSAGE,
  MAX_TIMEOUT_SECONDS,
  behaviorKey,
  defaultTimeout,
  normalizeMode,
  validateHookInput,
} from './hookRules'

test('HOOK_EVENTS：18 个事件、无重复，且 v4 六个事件都在', () => {
  assert.equal(HOOK_EVENTS.length, 18)
  assert.equal(new Set(HOOK_EVENTS).size, HOOK_EVENTS.length)
  for (const ev of [
    'PermissionRequest', 'PermissionDenied', 'TaskCreated', 'TaskCompleted',
    'UserPromptExpansion', 'FileChanged',
  ]) {
    assert.ok((HOOK_EVENTS as readonly string[]).includes(ev), `${ev} missing`)
  }
})

test('defaultTimeout：命令类 600s，提交类 30s，SessionEnd 1.5s，未知回落 600', () => {
  assert.equal(defaultTimeout('UserPromptSubmit'), 30)
  assert.equal(defaultTimeout('SessionEnd'), 1.5)
  for (const ev of [
    'SessionStart', 'PreToolUse', 'PostToolUse', 'PostToolUseFailure', 'PostToolBatch',
    'PreCompact', 'PostCompact', 'Stop', 'StopFailure', 'Notification',
    'PermissionRequest', 'PermissionDenied', 'TaskCreated', 'TaskCompleted',
    'UserPromptExpansion', 'FileChanged',
  ]) {
    assert.equal(defaultTimeout(ev), 600)
  }
  assert.equal(defaultTimeout('Unknown'), 600)
})

test('ASYNC_EVENTS：只允许 Context 事件', () => {
  assert.deepEqual([...ASYNC_EVENTS].sort(), [
    'PermissionDenied', 'PostCompact', 'PostToolBatch', 'PostToolUse', 'PostToolUseFailure',
    'SessionStart', 'StopFailure',
  ])
})

test('validateHookInput：负数 / 超上限 / 超长 statusMessage / 合法', () => {
  assert.equal(validateHookInput(-1, '')?.key, 'hook.errTimeout')
  assert.deepEqual(validateHookInput(MAX_TIMEOUT_SECONDS + 1, ''), {
    key: 'hook.errTimeoutMax',
    n: MAX_TIMEOUT_SECONDS,
  })
  assert.deepEqual(validateHookInput(1, 'x'.repeat(MAX_STATUS_MESSAGE + 1)), {
    key: 'hook.errStatusMessage',
    n: MAX_STATUS_MESSAGE,
  })
  assert.equal(validateHookInput(600, '格式化中…'), null)
  assert.deepEqual(validateHookInput(120, '', 'SessionEnd'), { key: 'hook.errSessionEndTimeout', n: 60 })
  assert.equal(validateHookInput(60, '', 'SessionEnd'), null)
})

test('normalizeMode：决策类/未开 async 一律清掉 deliver', () => {
  assert.deepEqual(normalizeMode('PreToolUse', true, 'context'), { async: false, deliver: 'none' })
  assert.deepEqual(normalizeMode('PostToolUse', false, 'context'), { async: false, deliver: 'none' })
  assert.deepEqual(normalizeMode('PostToolUse', true, 'context'), { async: true, deliver: 'context' })
  assert.deepEqual(normalizeMode('PostToolUse', true, 'none'), { async: true, deliver: 'none' })
})

test('behaviorKey：事件权限 + async/deliver 决定标签', () => {
  assert.equal(behaviorKey('PreToolUse', {}), 'hook.behavior.block')
  assert.equal(behaviorKey('Stop', {}), 'hook.behavior.block')
  assert.equal(behaviorKey('PreCompact', {}), 'hook.behavior.window')
  assert.equal(behaviorKey('PostCompact', {}), 'hook.behavior.observe')
  assert.equal(behaviorKey('SessionEnd', {}), 'hook.behavior.observe')
  assert.equal(behaviorKey('Notification', {}), 'hook.behavior.observe')
  assert.equal(behaviorKey('PostToolUse', {}), 'hook.behavior.inject')
  assert.equal(behaviorKey('PostToolUseFailure', {}), 'hook.behavior.inject')
  assert.equal(behaviorKey('PostToolUse', { async: true }), 'hook.behavior.asyncOnly')
  assert.equal(behaviorKey('PostToolUse', { async: true, deliver: 'context' }), 'hook.behavior.asyncInject')
  assert.equal(behaviorKey('PermissionRequest', {}), 'hook.behavior.block')
  assert.equal(behaviorKey('TaskCreated', {}), 'hook.behavior.block')
  assert.equal(behaviorKey('TaskCompleted', {}), 'hook.behavior.block')
  assert.equal(behaviorKey('UserPromptExpansion', {}), 'hook.behavior.block')
  assert.equal(behaviorKey('PermissionDenied', {}), 'hook.behavior.observe')
  assert.equal(behaviorKey('FileChanged', {}), 'hook.behavior.observe')
})
