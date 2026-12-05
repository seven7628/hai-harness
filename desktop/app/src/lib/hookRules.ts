// Hook 配置规则（设置页与测试共用）。
//
// 为什么单独成 lib：这些常量必须与 Go 侧 hooks.Anchor 一一对齐（事件顺序、
// 默认超时、async 白名单、上限、行为标签）。写在组件里就只能靠人眼核对，
// 单测也没法覆盖。

export const HOOK_EVENTS = [
  'SessionStart',
  'UserPromptSubmit',
  'PreToolUse',
  'PostToolUse',
  'PostToolUseFailure',
  'PostToolBatch',
  'PreCompact',
  'PostCompact',
  'Stop',
  'StopFailure',
  'Notification',
  'SessionEnd',
  // v4：审批闸门、SubAgent 后台任务、命令展开、文件变更
  'PermissionRequest',
  'PermissionDenied',
  'TaskCreated',
  'TaskCompleted',
  'UserPromptExpansion',
  'FileChanged',
] as const

/** async 只允许在 Context 事件（Go: Anchor.AsyncAllowed）。Notification 恒异步，无需开关。 */
export const ASYNC_EVENTS = new Set<string>([
  'SessionStart', 'PostToolUse', 'PostToolUseFailure', 'PostToolBatch', 'PostCompact', 'StopFailure',
  'PermissionDenied',
])

/** 默认超时（秒），与 Go: Anchor.DefaultTimeout 对齐（Claude 2026-12 reference）。 */
export const EVENT_TIMEOUT: Record<string, number> = {
  SessionStart: 600,
  UserPromptSubmit: 30,
  PreToolUse: 600,
  PostToolUse: 600,
  PostToolBatch: 600,
  PreCompact: 600,
  PostCompact: 600,
  Stop: 600,
  StopFailure: 600,
  Notification: 600,
  // 会话关闭有总预算：Claude 默认 1.5s（单条可覆盖，最多 60s）。
  SessionEnd: 1.5,
  PermissionRequest: 600,
  PermissionDenied: 600,
  TaskCreated: 600,
  TaskCompleted: 600,
  UserPromptExpansion: 600,
  FileChanged: 600,
}

/** 单条 handler 超时上限（Go: maxTimeoutSeconds）。 */
export const MAX_TIMEOUT_SECONDS = 3600

/** SessionEnd 单条上限（Go: sessionEndMaxTimeoutSeconds）：关闭不能被清理脚本挂住。 */
export const MAX_SESSION_END_TIMEOUT_SECONDS = 60

/** statusMessage 字符上限（Go: maxStatusMessageRunes）。 */
export const MAX_STATUS_MESSAGE = 80

/** 会阻断的事件（Authority=Decision）。 */
export const BLOCK_EVENTS = new Set<string>([
  'PreToolUse', 'UserPromptSubmit', 'Stop',
  'PermissionRequest', 'TaskCreated', 'TaskCompleted', 'UserPromptExpansion',
])

/** 只能记录/观测、不能注入也不能阻断的事件（行为标签「仅记录」）。 */
export const OBSERVE_EVENTS = new Set<string>([
  'StopFailure', 'Notification', 'SessionEnd', 'PostCompact',
  'PermissionDenied', 'FileChanged',
])

/** 事件 → 默认超时（未知事件回落到 600s，与 Go 的 command 默认一致）。 */
export function defaultTimeout(ev: string): number {
  return EVENT_TIMEOUT[ev] ?? 600
}

/** 事件权限 + handler 配置 → 「行为」标签的 i18n key。 */
export function behaviorKey(ev: string, h: { async?: boolean; deliver?: string }): string {
  if (BLOCK_EVENTS.has(ev)) return 'hook.behavior.block'
  if (ev === 'PreCompact') return 'hook.behavior.window'
  if (OBSERVE_EVENTS.has(ev)) return 'hook.behavior.observe'
  if (h.async) return h.deliver === 'context' ? 'hook.behavior.asyncInject' : 'hook.behavior.asyncOnly'
  return 'hook.behavior.inject'
}

/** 保存前校验（返回 i18n key + 参数；null = 通过）。 */
export function validateHookInput(
  timeout: number,
  statusMessage: string,
  ev?: string,
): { key: string; n?: number } | null {
  if (!Number.isFinite(timeout) || timeout < 0) return { key: 'hook.errTimeout' }
  if (timeout > MAX_TIMEOUT_SECONDS) return { key: 'hook.errTimeoutMax', n: MAX_TIMEOUT_SECONDS }
  if (ev === 'SessionEnd' && timeout > MAX_SESSION_END_TIMEOUT_SECONDS) {
    return { key: 'hook.errSessionEndTimeout', n: MAX_SESSION_END_TIMEOUT_SECONDS }
  }
  if ([...statusMessage].length > MAX_STATUS_MESSAGE) {
    return { key: 'hook.errStatusMessage', n: MAX_STATUS_MESSAGE }
  }
  return null
}

/** 归一化 async/deliver：事件不允许 async 时一律清掉（服务端也会拒绝非法组合）。 */
export function normalizeMode(
  ev: string,
  async: boolean,
  deliver: 'none' | 'context',
): { async: boolean; deliver: 'none' | 'context' } {
  if (!ASYNC_EVENTS.has(ev) || !async) return { async: false, deliver: 'none' }
  return { async: true, deliver: deliver === 'context' ? 'context' : 'none' }
}
