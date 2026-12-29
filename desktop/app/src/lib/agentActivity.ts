// Agent 活动模型（主会话 / 子智能体 / Hub 共用的唯一口径）。
//
// 为什么单独成模块：界面上有五个地方要回答同一个问题 ——「Agent 现在到底在
// 干嘛」：左栏会话行、SubAgent 树节点、输入框上沿运行条、LivePanel、Hub 单聊/
// 群聊。如果每处各自 if/else 猜工具名，同一个 bash 在不同地方会显示成三种
// 状态，优先级也会互相打架。这里集中做三件事：
//   1. classifyToolActivity：工具名 + 参数 → 活动（类型 / 图标 / 优先级 / 文案 key）；
//   2. deriveRunActivity / deriveScopeActivity / deriveSessionActivity：
//      从 SessionView 推导出「此刻在跑的活动」，按用户确认的优先级取最高一条；
//   3. topActivity：并发多状态时只留最重要一条（同级按最早开始时间，仍并列按 id
//      稳定排序），其余进 tooltip「+N」。
//
// 优先级表（2026-12 用户确认，别随手改顺序）：
//   等你确认（审批 / 提问 / 沙箱放行）
//   > 重试中
//   > 运行命令（Bash / Python / Node）＝ 写/改文件
//   > 读取 / 检索 / 加载技能
//   > 其他工具（桌面 / 浏览器 / 图像 / MCP / 插件）
//   > 压缩上下文 > 输出中 > 思考中 > 子智能体占位。
//
// 纯函数、不依赖 React/DOM/store 运行时；只 import store 的**类型**，可以在
// node 里直接单测（agentActivity-test.ts）。
import type { Approval, MsgBlock, PendingQuestion, SessionView } from '../store/useAppStore'

export type ActivityGlyph =
  | 'terminal'
  | 'python'
  | 'node'
  | 'edit'
  | 'read'
  | 'search'
  | 'skill'
  | 'brain'
  | 'output'
  | 'shield'
  | 'question'
  | 'plan'
  | 'subagent'
  | 'retry'
  | 'web'
  | 'hook'
  | 'compress'
  | 'desktop'
  | 'image'
  | 'tool'
  | 'code'
  | 'loader'

export type ActivityKind =
  | 'waiting'
  | 'retry'
  | 'hook'
  | 'exec'
  | 'edit'
  | 'read'
  | 'search'
  | 'skill'
  | 'web'
  | 'plan'
  | 'tool'
  | 'compress'
  | 'output'
  | 'thinking'
  | 'subagent'
  | 'background'

export type ActivityState = 'running' | 'waiting' | 'retry'

export interface Activity {
  /** 稳定身份（同一个工具 / 审批 / 上下文在块与 runNode 两条来源里 id 相同，用于去重） */
  id: string
  kind: ActivityKind
  glyph: ActivityGlyph
  /** 越大越重要；相等时最早开始的赢 */
  rank: number
  /** i18n key：完整动词（含动作对象） */
  labelKey: string
  /** i18n key：短标签（窄条 / 徽标用） */
  shortKey: string
  /** 参数摘要（命令 / 文件名 / 技能名 / 问题…），已经压成单行短串；可缺省 */
  detail?: string
  startedAt?: number
  runId?: string
  /** 需要用户介入：审批 / 提问 / 沙箱放行（琥珀色静态环，不是「在忙」） */
  needsUser?: boolean
  /** 归属工具名（ask_user 工具块与提问事件去重） */
  toolName?: string
}

export interface ActivitySummary {
  top: Activity
  /** 并发活动条数（含 top；UI 用它渲染「+N」） */
  count: number
  /** 按优先级排好序的全部并发活动 */
  all: Activity[]
}

export const ACTIVITY_RANK = {
  wait: 100,
  retry: 90,
  hook: 88,
  exec: 85,
  edit: 85,
  read: 75,
  skill: 75,
  web: 75,
  tool: 70,
  compress: 60,
  output: 55,
  thinking: 50,
  subagent: 40,
  background: 30,
} as const

/** 环的状态色：运行 = 靛蓝旋转，等你 = 琥珀静止，重试 = 朱红旋转 */
export function activityState(a: Pick<Activity, 'needsUser' | 'kind'>): ActivityState {
  if (a.needsUser) return 'waiting'
  if (a.kind === 'retry') return 'retry'
  return 'running'
}

// ---------------------------------------------------------------------------
// 文本 helpers（文案值来自 i18n，这里只拼 key 对应的文本 + detail）
// ---------------------------------------------------------------------------

export function activityText(
  a: Pick<Activity, 'labelKey' | 'shortKey' | 'detail'>,
  t: (k: string) => string,
  opts: { short?: boolean; detail?: boolean } = {},
): string {
  const base = t(opts.short ? a.shortKey : a.labelKey)
  const detail = opts.detail === false ? '' : (a.detail ?? '')
  return detail ? `${base} · ${detail}` : base
}

export function activityTooltip(a: Activity, t: (k: string) => string, summary?: ActivitySummary): string {
  const first = activityText(a, t)
  const extra = summary && summary.count > 1 ? summary.all.slice(1, 4) : []
  if (!extra.length) return first
  const lines = extra.map((x) => `· ${activityText(x, t)}`)
  const rest = summary && summary.count > 4 ? `\n${t('activity.more').replace('{n}', String(summary.count - 4))}` : ''
  return [first, ...lines].join('\n') + rest
}

// ---------------------------------------------------------------------------
// 工具分类
// ---------------------------------------------------------------------------

export interface ToolActivityInput {
  /** 工具调用 id（tool_run_start.id / block.toolId）；同 id 去重 */
  id: string
  name: string
  args?: string
  startedAt?: number
  runId?: string
  /** 工具级 hook 正在跑（block.hookRunning）：显示「运行自动化」 */
  hookRunning?: string
  hookStartedAt?: number
}

function clip(s: string, max = 44): string {
  const line = s.replace(/\s+/g, ' ').trim()
  if (!line) return ''
  return line.length > max ? `${line.slice(0, max - 1)}…` : line
}

function basename(path: string): string {
  const parts = path.replace(/\\/g, '/').split('/').filter(Boolean)
  return parts.length ? parts[parts.length - 1] : path
}

function parseArgs(args?: string): Record<string, unknown> | undefined {
  if (!args) return undefined
  try {
    const v = JSON.parse(args)
    if (!v || typeof v !== 'object' || Array.isArray(v)) return undefined
    return v as Record<string, unknown>
  } catch {
    return undefined
  }
}

function strArg(o: Record<string, unknown> | undefined, ...keys: string[]): string {
  if (!o) return ''
  for (const k of keys) {
    const v = o[k]
    if (typeof v === 'string' && v.trim()) return v
  }
  return ''
}

const SHELL_BUILTINS = new Set([
  'cd', 'export', 'set', 'unset', 'source', '.', 'echo', 'printf', 'pwd', 'true', 'false',
  'test', '[', '[[', 'if', 'then', 'else', 'elif', 'fi', 'for', 'while', 'until', 'do', 'done',
  'case', 'esac', 'function', 'local', 'return', 'exit', 'break', 'continue', 'read', 'shift',
])

const PYTHON_PROGRAMS = /^(?:python(?:\d+(?:\.\d+)?)?|pypy\d*|ipython)$/
const NODE_PROGRAMS = /^(?:node(?:js)?|npm|npx|pnpm|yarn|bun|bunx|deno|tsx|ts-node)$/

interface ShellProgram {
  kind: 'python' | 'node' | 'bash'
  detail: string
}

/** 命令首行里找真正在跑的程序（跳过 cd/export/source 这类内置与前置赋值）。 */
export function classifyShellCommand(command: string): ShellProgram {
  const raw = command.trim()
  if (!raw) return { kind: 'bash', detail: '' }

  const segments = raw.split(/\s*(?:&&|\|\||;|\n|\|)\s*/).map((s) => s.trim()).filter(Boolean)
  for (const seg0 of segments) {
    let seg = seg0
    // 前置环境变量（FOO=bar python3 x.py）与包装命令（sudo -u root / env / nohup…）可能嵌套
    for (let guard = 0; guard < 12; guard++) {
      const env = seg.match(/^[A-Za-z_][A-Za-z0-9_]*=(?:"[^"]*"|'[^']*'|\S+)\s+/)
      if (env) {
        seg = seg.slice(env[0].length)
        continue
      }
      const wrap = seg.match(/^(sudo|env|command|exec|time|nohup)\s+(.*)$/i)
      if (!wrap) break
      let rest = wrap[2]
      if (/^(sudo|env|time)$/i.test(wrap[1])) {
        // sudo/env/time 的选项：带参的（-u root / -g staff / --user=x）要连值一起吃掉
        for (let k = 0; k < 8; k++) {
          const opt = rest.match(/^(--[^\s=]+(?:=\S+)?|-[^\s]+)\s*(.*)$/)
          if (!opt) break
          const flag = opt[1]
          rest = opt[2]
          if (/^(?:-[ugpChrtU]|--user|--group|--chdir)$/.test(flag)) {
            rest = rest.replace(/^\S+\s*/, '')
          }
        }
      }
      seg = rest.trimStart()
    }
    if (!seg) continue
    const tokens = seg.split(/\s+/)
    let program = (tokens[0] ?? '').replace(/^["']|["']$/g, '')
    program = program.split('/').pop()?.replace(/\.exe$/i, '').toLowerCase() ?? ''
    if (!program) continue
    if (program === 'uv') {
      const sub = (tokens[1] ?? '').toLowerCase()
      if (sub === 'run' || sub === 'exec') return { kind: 'python', detail: clip(seg) }
      continue
    }
    if (program === 'poetry' || program === 'pipenv') {
      if ((tokens[1] ?? '').toLowerCase() === 'run') return { kind: 'python', detail: clip(seg) }
      continue
    }
    if (SHELL_BUILTINS.has(program)) continue
    if (PYTHON_PROGRAMS.test(program)) return { kind: 'python', detail: clip(seg) }
    if (NODE_PROGRAMS.test(program)) return { kind: 'node', detail: clip(seg) }
    // 第一个真实程序不是解释器（git / ls / make…）：就是跑命令，不再往后猜
    return { kind: 'bash', detail: clip(seg) }
  }
  return { kind: 'bash', detail: clip(raw.split(/\r?\n/)[0] || '') }
}

interface ToolSpec {
  kind: ActivityKind
  glyph: ActivityGlyph
  rank: number
  labelKey: string
  shortKey: string
  detail?: string
  needsUser?: boolean
}

function spec(
  kind: ActivityKind,
  glyph: ActivityGlyph,
  rank: number,
  labelKey: string,
  shortKey: string,
  detail?: string,
): ToolSpec {
  return { kind, glyph, rank, labelKey, shortKey, ...(detail ? { detail } : {}) }
}

function toolSpec(name: string, args?: string): ToolSpec {
  const lower = name.toLowerCase()
  const a = parseArgs(args)

  if (lower === 'bash' || lower === 'sh' || lower === 'shell' || lower === 'exec' || lower === 'terminal') {
    const cmd = strArg(a, 'command', 'cmd') || args || ''
    const prog = classifyShellCommand(cmd)
    if (prog.kind === 'python') {
      return spec('exec', 'python', ACTIVITY_RANK.exec, 'activity.python', 'activity.python.short', prog.detail)
    }
    if (prog.kind === 'node') {
      return spec('exec', 'node', ACTIVITY_RANK.exec, 'activity.node', 'activity.node.short', prog.detail)
    }
    return spec('exec', 'terminal', ACTIVITY_RANK.exec, 'activity.bash', 'activity.bash.short', prog.detail)
  }
  if (lower === 'run_python' || lower === 'python' || lower === 'run_node' || lower === 'node') {
    const py = lower.includes('python')
    return spec(
      'exec',
      py ? 'python' : 'node',
      ACTIVITY_RANK.exec,
      py ? 'activity.python' : 'activity.node',
      py ? 'activity.python.short' : 'activity.node.short',
    )
  }
  if (lower === 'codemode') {
    return spec('exec', 'code', ACTIVITY_RANK.exec, 'activity.codemode', 'activity.codemode.short')
  }
  if (lower === 'write_file' || lower === 'write') {
    const path = strArg(a, 'path', 'file_path', 'file')
    return spec('edit', 'edit', ACTIVITY_RANK.edit, 'activity.write', 'activity.write.short', path ? basename(path) : undefined)
  }
  if (lower === 'edit_file' || lower === 'multi_edit' || lower === 'edit' || lower === 'apply_patch') {
    const path = strArg(a, 'path', 'file_path', 'file')
    return spec('edit', 'edit', ACTIVITY_RANK.edit, 'activity.edit', 'activity.edit.short', path ? basename(path) : undefined)
  }
  if (lower === 'read_file' || lower === 'read') {
    const path = strArg(a, 'path', 'file_path', 'file')
    return spec('read', 'read', ACTIVITY_RANK.read, 'activity.read', 'activity.read.short', path ? basename(path) : undefined)
  }
  if (lower === 'grep' || lower === 'glob' || lower === 'list_dir' || lower === 'find_files') {
    const d = strArg(a, 'pattern') || (() => {
      const p = strArg(a, 'path')
      return p ? basename(p) : ''
    })()
    return spec('search', 'search', ACTIVITY_RANK.read, 'activity.search', 'activity.search.short', clip(d, 36) || undefined)
  }
  if (lower === 'skill' || lower === 'load_skill') {
    const d = strArg(a, 'name', 'skill', 'skill_name', 'path')
    return spec('skill', 'skill', ACTIVITY_RANK.skill, 'activity.skill', 'activity.skill.short', clip(d, 32) || undefined)
  }
  if (lower === 'web_search' || lower === 'web_fetch') {
    const d = strArg(a, 'query', 'url', 'prompt')
    return spec('web', 'web', ACTIVITY_RANK.web, 'activity.web', 'activity.web.short', clip(d, 40) || undefined)
  }
  if (lower === 'todo_add' || lower === 'todo_update' || lower === 'todo_write' || lower === 'todo_list') {
    const d = strArg(a, 'title', 'id')
    return spec('plan', 'plan', ACTIVITY_RANK.tool, 'activity.plan', 'activity.plan.short', clip(d, 28) || undefined)
  }
  if (lower === 'ask_user') {
    const qs = Array.isArray(a?.questions) ? (a?.questions as { question?: unknown }[]) : []
    const first = qs.length ? String(qs[0]?.question ?? '') : strArg(a, 'question')
    const spec0 = spec('waiting', 'question', ACTIVITY_RANK.wait, 'activity.askUser', 'activity.askUser.short', clip(first, 32) || undefined)
    return { ...spec0, needsUser: true }
  }
  if (
    lower === 'agent_spawn' || lower === 'agent_send' || lower === 'agent_wait' ||
    lower === 'agent_resume' || lower === 'agent_interrupt' || lower === 'taskoutput' || lower === 'task_output'
  ) {
    const d = strArg(a, 'task', 'prompt', 'message', 'task_id')
    return spec('subagent', 'subagent', ACTIVITY_RANK.subagent, 'activity.subagent', 'activity.subagent.short', clip(d, 28) || undefined)
  }
  if (lower.startsWith('computer_')) {
    const suffix = lower.slice('computer_'.length)
    return spec('tool', 'desktop', ACTIVITY_RANK.tool, 'activity.desktop', 'activity.desktop.short', suffix || undefined)
  }
  if (lower.startsWith('browser_')) {
    const d = strArg(a, 'url', 'query') || lower.slice('browser_'.length)
    return spec('tool', 'web', ACTIVITY_RANK.tool, 'activity.browser', 'activity.browser.short', clip(d, 32) || undefined)
  }
  if (lower === 'image_gen') {
    const d = strArg(a, 'prompt')
    return spec('tool', 'image', ACTIVITY_RANK.tool, 'activity.image', 'activity.image.short', clip(d, 32) || undefined)
  }
  const mcp = lower.startsWith('mcp__') ? name : ''
  return spec('tool', 'tool', ACTIVITY_RANK.tool, 'activity.tool', 'activity.tool.short', clip(mcp || name, 44) || undefined)
}

/** 单个运行中的工具调用 → 活动。 */
export function classifyToolActivity(input: ToolActivityInput): Activity {
  const base: Activity = {
    id: `tool:${input.id}`,
    kind: 'tool',
    glyph: 'tool',
    rank: ACTIVITY_RANK.tool,
    labelKey: 'activity.tool',
    shortKey: 'activity.tool.short',
    ...(input.startedAt != null ? { startedAt: input.startedAt } : {}),
    ...(input.runId ? { runId: input.runId } : {}),
    ...(input.name ? { toolName: input.name } : {}),
  }
  if (input.hookRunning) {
    return {
      ...base,
      id: `hook:${input.id}`,
      kind: 'hook',
      glyph: 'hook',
      rank: ACTIVITY_RANK.hook,
      labelKey: 'activity.hook',
      shortKey: 'activity.hook.short',
      detail: clip(input.hookRunning, 36) || undefined,
      ...(input.hookStartedAt != null ? { startedAt: input.hookStartedAt } : {}),
    }
  }
  const s = toolSpec(input.name, input.args)
  return {
    ...base,
    kind: s.kind,
    glyph: s.glyph,
    rank: s.rank,
    labelKey: s.labelKey,
    shortKey: s.shortKey,
    ...(s.detail ? { detail: s.detail } : {}),
    ...(s.needsUser ? { needsUser: true } : {}),
  }
}

// ---------------------------------------------------------------------------
// 等待态（审批 / 提问 / 沙箱放行）
// ---------------------------------------------------------------------------

function approvalActivity(a: Approval, runId?: string): Activity {
  const inner = toolSpec(a.name, a.arguments)
  const name = a.name || 'tool'
  const detail = inner.detail ? `${name} · ${inner.detail}` : name
  return {
    id: `approval:${a.id}`,
    kind: 'waiting',
    glyph: 'shield',
    rank: ACTIVITY_RANK.wait,
    labelKey: 'activity.approval',
    shortKey: 'activity.approval.short',
    detail: clip(detail, 44) || undefined,
    ...(a.arrivedAt != null ? { startedAt: a.arrivedAt } : {}),
    ...(runId || a.runId ? { runId: runId || a.runId } : {}),
    needsUser: true,
  }
}

function questionActivity(q: PendingQuestion, runId?: string): Activity {
  const first = q.items[0]?.question ?? ''
  const extra = q.items.length > 1 ? ` (+${q.items.length - 1})` : ''
  return {
    id: `question:${q.id}`,
    kind: 'waiting',
    glyph: 'question',
    rank: ACTIVITY_RANK.wait,
    labelKey: 'activity.askUser',
    shortKey: 'activity.askUser.short',
    detail: clip(first, 32) ? clip(first, 32) + extra : undefined,
    ...(q.ts != null ? { startedAt: q.ts } : {}),
    ...(runId || q.runId ? { runId: runId || q.runId } : {}),
    needsUser: true,
  }
}

function releaseActivity(v: SessionView, runId?: string): Activity | undefined {
  const r = v.release
  if (!r) return undefined
  return {
    id: `release:${r.id}`,
    kind: 'waiting',
    glyph: 'shield',
    rank: ACTIVITY_RANK.wait,
    labelKey: 'activity.sandbox',
    shortKey: 'activity.sandbox.short',
    detail: clip(r.hint, 40) || undefined,
    ...(runId ? { runId } : {}),
    needsUser: true,
  }
}

// ---------------------------------------------------------------------------
// SessionView → 活动
// ---------------------------------------------------------------------------

type AgentCard = Extract<MsgBlock, { kind: 'agent' }>
type ErrorBlock = Extract<MsgBlock, { kind: 'error' }>

function rootRunId(v: SessionView): string {
  const roots = v.runNodes.filter((n) => n.kind === 'run' && !n.parentId)
  return roots.length ? roots[roots.length - 1].id : ''
}

function slot<T>(m: Record<string, T> | undefined, runId: string, allowLegacyEmpty: boolean): T | undefined {
  if (!m) return undefined
  if (runId && m[runId] != null) return m[runId]
  return allowLegacyEmpty ? m[''] : undefined
}

function agentCardOf(v: SessionView, runId: string): AgentCard | undefined {
  if (!runId) return undefined
  return v.blocks.find((b): b is AgentCard => b.kind === 'agent' && b.runId === runId)
}

function isRunActive(v: SessionView, runId: string): boolean {
  if (!runId) return false
  if (v.runNodes.some((n) => n.kind === 'run' && n.id === runId && n.status === 'running')) return true
  const card = agentCardOf(v, runId)
  return !!card && (card.status === 'running' || card.status === 'interrupting')
}

function childRunIds(v: SessionView, runId: string): string[] {
  if (!runId) return []
  return v.runNodes.filter((n) => n.kind === 'run' && n.parentId === runId).map((n) => n.id)
}

function subtreeRunIds(v: SessionView, runId: string): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  const queue = [runId]
  while (queue.length) {
    const id = queue.shift()!
    if (!id || seen.has(id)) continue
    seen.add(id)
    out.push(id)
    for (const n of v.runNodes) {
      if (n.kind === 'run' && n.parentId === id && !seen.has(n.id)) queue.push(n.id)
    }
  }
  return out
}

function activeRunIds(v: SessionView): string[] {
  const ids = new Set<string>()
  for (const n of v.runNodes) {
    if (n.kind === 'run' && n.status === 'running') ids.add(n.id)
  }
  for (const b of v.blocks) {
    if (b.kind === 'agent' && (b.status === 'running' || b.status === 'interrupting')) ids.add(b.runId)
  }
  return [...ids]
}

function toolActivityFromParts(
  id: string,
  name: string,
  args: string | undefined,
  startedAt: number | undefined,
  runId: string,
  hookRunning?: string,
  hookStartedAt?: number,
): Activity {
  return classifyToolActivity({
    id,
    name,
    args,
    startedAt,
    runId,
    ...(hookRunning ? { hookRunning } : {}),
    ...(hookStartedAt != null ? { hookStartedAt } : {}),
  })
}

/** 推导「某一个 run 自己」（不含子孙）的活动。 */
function collectRunActivities(v: SessionView, runId: string, rootId: string): Activity[] {
  const out: Activity[] = []
  const isRoot = !rootId ? !runId : runId === rootId
  const card = agentCardOf(v, runId)
  const hasQuestion = v.questions.some((q) => (q.runId ?? rootId) === runId)

  // 1. 等待用户
  for (const a of v.approvals) {
    if ((a.runId ?? rootId) === runId) out.push(approvalActivity(a, runId))
  }
  for (const q of v.questions) {
    if ((q.runId ?? rootId) === runId) out.push(questionActivity(q, runId))
  }
  if (isRoot) {
    const rel = releaseActivity(v, runId)
    if (rel) out.push(rel)
  }

  // 2. 重试
  if (isRoot) {
    const errs = v.blocks.filter((b): b is ErrorBlock => b.kind === 'error' && b.retrying === true)
    const err = errs[errs.length - 1]
    if (err) {
      const detail = err.retryAttempt || err.retryMax
        ? `${err.retryAttempt ?? 1}${err.retryMax ? `/${err.retryMax}` : ''}`
        : undefined
      out.push({
        id: `retry:${err.id}`,
        kind: 'retry',
        glyph: 'retry',
        rank: ACTIVITY_RANK.retry,
        labelKey: 'activity.retry',
        shortKey: 'activity.retry.short',
        ...(detail ? { detail } : {}),
        ...(err.retryStartedAt ?? err.ts != null ? { startedAt: err.retryStartedAt ?? err.ts } : {}),
        runId,
      })
    }
  } else if (card?.retrying) {
    const detail = card.retryCount || card.retryMax
      ? `${card.retryCount ?? 1}${card.retryMax ? `/${card.retryMax}` : ''}`
      : undefined
    const errItem = [...card.items].reverse().find((it) => it.kind === 'text' && it.error)
    const startedAt = errItem && errItem.kind === 'text' ? errItem.ts : undefined
    out.push({
      id: `retry:${runId}`,
      kind: 'retry',
      glyph: 'retry',
      rank: ACTIVITY_RANK.retry,
      labelKey: 'activity.retry',
      shortKey: 'activity.retry.short',
      ...(detail ? { detail } : {}),
      ...(startedAt != null ? { startedAt } : {}),
      runId,
    })
  }

  // 3. 自动化 hook（工具级 hook 挂在工具块上，与非工具 activeHook 一起按 id 去重）
  if (isRoot && v.activeHook) {
    const h = v.activeHook
    out.push({
      id: `hook:${h.callId || h.dispatchId || 'active'}`,
      kind: 'hook',
      glyph: 'hook',
      rank: ACTIVITY_RANK.hook,
      labelKey: 'activity.hook',
      shortKey: 'activity.hook.short',
      detail: clip(h.name, 36) || undefined,
      startedAt: h.startedAt,
      runId,
    })
  }

  // 4. 运行中的工具
  //
  // **已摘离为后台任务的工具（promoted）不算**：任务还在跑 → 它的块/节点 status 仍是
  // running，但那是任务自己的生命周期，不是「Agent 此刻在做什么」。不排除的话，长 bash
  // 一被自动摘离（task_promoted）就永远占着 exec 档（rank 85 > 思考/输出的 50/55），
  // Working 头、输入框上沿运行条、左栏会话行会一直显示那条 bash、不再跟着实时活动变
  // （2026-12 用户报障）。后台任务在任务卡 / 子智能体树里照旧可见。
  if (isRoot) {
    for (const b of v.blocks) {
      if (b.kind !== 'tool' || b.status !== 'running' || b.promoted) continue
      const owner = b.parentRunId ?? rootId
      if (owner !== runId) continue
      if (b.name === 'ask_user' && hasQuestion) continue
      out.push(toolActivityFromParts(b.toolId || String(b.id), b.name, b.args, b.startedAt, runId, b.hookRunning, b.hookStartedAt))
    }
  } else if (card) {
    for (const it of card.items) {
      if (it.kind !== 'tool' || it.status !== 'running' || it.promoted) continue
      if (it.name === 'ask_user' && hasQuestion) continue
      out.push(toolActivityFromParts(it.toolId, it.name, it.args, it.startedAt, runId, it.hookRunning, it.hookStartedAt))
    }
  }
  // runNodes 的工具节点是同一批调用的第二来源（块缺失时的兜底；同 id 会被 topActivity 去重）
  for (const n of v.runNodes) {
    if (n.kind !== 'tool' || n.status !== 'running' || n.parentId !== runId || n.promoted) continue
    const toolId = n.id.startsWith('tool-') ? n.id.slice(5) : n.id
    if (n.name === 'ask_user' && hasQuestion) continue
    out.push(toolActivityFromParts(toolId, n.name ?? '', n.args, n.startedAt, runId))
  }

  // 5. 压缩上下文
  if (isRoot) {
    if (v.compressing && (v.compressRunId ?? rootId) === runId) {
      out.push({
        id: `compress:${runId || 'root'}`,
        kind: 'compress',
        glyph: 'compress',
        rank: ACTIVITY_RANK.compress,
        labelKey: 'activity.compress',
        shortKey: 'activity.compress.short',
        ...(v.compressStartTs != null ? { startedAt: v.compressStartTs } : {}),
        runId,
      })
    }
  } else if (card?.compressing) {
    const activeComp = [...card.items].reverse().find((it) => it.kind === 'compression' && it.active)
    const startedAt = card.compressStartTs ?? (activeComp && activeComp.kind === 'compression' ? activeComp.startedAt : undefined)
    out.push({
      id: `compress:${runId}`,
      kind: 'compress',
      glyph: 'compress',
      rank: ACTIVITY_RANK.compress,
      labelKey: 'activity.compress',
      shortKey: 'activity.compress.short',
      ...(startedAt != null ? { startedAt } : {}),
      runId,
    })
  }

  // 6. 正在进行的 LLM 调用：思考 / 输出
  const llmStart = slot(v.turnStartTs, runId, isRoot)
  const thinkStart = slot(v.thinkStartTs, runId, isRoot)
  if (llmStart != null) {
    if (thinkStart != null) {
      out.push({
        id: `thinking:${runId || 'root'}`,
        kind: 'thinking',
        glyph: 'brain',
        rank: ACTIVITY_RANK.thinking,
        labelKey: 'activity.thinking',
        shortKey: 'activity.thinking.short',
        startedAt: thinkStart,
        runId,
      })
    } else if (isOutputting(v, runId, isRoot, card, llmStart)) {
      out.push({
        id: `output:${runId || 'root'}`,
        kind: 'output',
        glyph: 'output',
        rank: ACTIVITY_RANK.output,
        labelKey: 'activity.output',
        shortKey: 'activity.output.short',
        startedAt: llmStart,
        runId,
      })
    } else {
      out.push({
        id: `thinking:${runId || 'root'}`,
        kind: 'thinking',
        glyph: 'brain',
        rank: ACTIVITY_RANK.thinking,
        labelKey: 'activity.thinking',
        shortKey: 'activity.thinking.short',
        startedAt: llmStart,
        runId,
      })
    }
  }

  // 7. 默认态：running 但还没有任何具体活动。有子 run 正在跑时不补占位 ——
  //    子 run 自己的活动（思考/工具…）会被同一作用域聚合进来，父占位只会把
  //    并发计数虚增一条（tooltip 的「+N」是给用户看真实并发数的）。
  //    「子智能体占位」由 agent_spawn/agent_wait 这类工具调用本身承担。
  const active = isRunActive(v, runId)
  if (active && out.length === 0) {
    const kids = childRunIds(v, runId).filter((id) => isRunActive(v, id))
    if (kids.length === 0) {
      const node = v.runNodes.find((n) => n.kind === 'run' && n.id === runId)
      out.push({
        id: `state:${runId || 'root'}`,
        kind: 'thinking',
        glyph: 'brain',
        rank: ACTIVITY_RANK.thinking,
        labelKey: 'activity.thinking',
        shortKey: 'activity.thinking.short',
        ...(node?.startedAt != null ? { startedAt: node.startedAt } : {}),
        runId,
      })
    }
  }

  return out
}

function isOutputting(v: SessionView, runId: string, isRoot: boolean, card: AgentCard | undefined, llmStart: number): boolean {
  if (isRoot) {
    for (let i = v.blocks.length - 1; i >= 0; i--) {
      const b = v.blocks[i]
      if (b.kind !== 'assistant' || !b.streaming) continue
      if (b.runId && b.runId !== runId) continue
      if (!b.runId && !isRoot) continue
      return b.text.length > 0
    }
    return false
  }
  if (!card) return false
  const last = card.items[card.items.length - 1]
  if (last?.kind === 'text') {
    if (last.ts != null) return last.ts >= llmStart
    return true
  }
  // 兜底：本轮里已有正文项（有些旧事件不带 ts）
  for (let i = card.items.length - 1; i >= 0; i--) {
    const it = card.items[i]
    if (it.kind === 'tool') return false
    if (it.kind === 'text') return true
  }
  return false
}

function compareActivity(a: Activity, b: Activity): number {
  if (b.rank !== a.rank) return b.rank - a.rank
  const as = a.startedAt ?? Number.MAX_SAFE_INTEGER
  const bs = b.startedAt ?? Number.MAX_SAFE_INTEGER
  if (as !== bs) return as - bs
  return a.id.localeCompare(b.id)
}

/** 并发活动 → 只留最重要一条；同级按最早开始，仍并列按 id 稳定。 */
export function topActivity(activities: readonly Activity[]): ActivitySummary | undefined {
  const byId = new Map<string, Activity>()
  for (const a of activities) if (!byId.has(a.id)) byId.set(a.id, a)
  if (!byId.size) return undefined
  const all = [...byId.values()].sort(compareActivity)
  return { top: all[0], count: all.length, all }
}

export function summarizeActivities(activities: readonly Activity[]): ActivitySummary | undefined {
  return topActivity(activities)
}

/** 单个 run（含子孙 run 的活动）—— SubAgent 树 / 聚焦子会话的运行条用。 */
export function deriveScopeActivity(v: SessionView | undefined, runId: string): ActivitySummary | undefined {
  if (!v || !runId) return undefined
  const rootId = rootRunId(v)
  const ids = subtreeRunIds(v, runId)
  const acts: Activity[] = []
  for (const id of ids) {
    const active = isRunActive(v, id)
    const hasWait = v.approvals.some((a) => (a.runId ?? rootId) === id) || v.questions.some((q) => (q.runId ?? rootId) === id)
    if (!active && !hasWait) continue
    acts.push(...collectRunActivities(v, id, rootId))
  }
  if (!acts.length) return undefined
  return topActivity(acts)
}

/** 主会话聚合：主 run + 所有子 run + 等待态（左栏会话行 / 运行条 / LivePanel）。 */
export function deriveSessionActivity(v: SessionView | undefined): ActivitySummary | undefined {
  if (!v) return undefined
  const rootId = rootRunId(v)
  const acts: Activity[] = []
  const active = activeRunIds(v)
  for (const id of active) acts.push(...collectRunActivities(v, id, rootId))
  // 没有 runNode / 状态不一致时的等待态兜底：审批与提问本身就是要用户看的事实
  for (const a of v.approvals) acts.push(approvalActivity(a))
  for (const q of v.questions) acts.push(questionActivity(q))
  const rel = releaseActivity(v, rootId || undefined)
  if (rel) acts.push(rel)
  // 主 run 的重试 / 压缩 / hook 可能先于 runNode 恢复（老视图），单独兜一次
  if (rootId && !active.includes(rootId)) {
    for (const a of collectRunActivities(v, rootId, rootId)) {
      if (a.kind === 'retry' || a.kind === 'compress' || a.kind === 'hook') acts.push(a)
    }
  }
  if (!acts.length) return undefined
  return topActivity(acts)
}
