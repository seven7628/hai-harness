// 外部智能体（External Agents）的**纯逻辑**与类型（零 React / 零 store 依赖）。
//
// 这个文件承载四处共用的判据，避免渲染层各写一份漂移：
//   · 类型：ExternalAgentInfo / ExternalAgentTask / ExternalAgentPatch（bridge 契约见
//     docs/EXTERNAL_AGENT_AND_ACP_PLAN_2026-12-28.md §6）；
//   · 状态元信息（AGENT_STATUS_META）：**双编码**（点色 + 文案）的唯一来源 —— 颜色不是
//     唯一信号；
//   · 身份推断：task_id → agent_id 的 map 优先，标签前缀（`<Agent 显示名> · <title>`）兜底；
//     因为 Go checkpoint 不持久化客户端字段，刷新/重开后只能靠标签前缀 + 配置清单还原；
//   · 选择器过滤：哪些外部智能体此刻可选（启用 + 就绪）。
//
// 组件（AgentGlyph / ExternalAgentBadge / AgentPickerChip / ExternalAgentsTab）与 store
// 都从这里取判据；node 单测直接 bundle 本文件（npm run test:external-agents）。

export type ExternalAgentStatus = 'ready' | 'not_installed' | 'disabled' | 'error'

export interface ExternalAgentInfo {
  id: string
  name: string
  description?: string
  icon?: string
  source: 'builtin' | 'custom'
  command: string
  args: string[]
  env?: Record<string, string>
  enabled: boolean
  auto_approve?: boolean
  installed: boolean
  version?: string
  status: ExternalAgentStatus
  status_detail?: string
}

export interface ExternalAgentTask {
  task_id: string
  agent_id: string
  name?: string
  status?: string
}

/** external_agents_set 的补丁（新建：省略 id 或仅带 name+command；编辑：带 id）。 */
export interface ExternalAgentPatch {
  id?: string
  name?: string
  description?: string
  command?: string
  args?: string[]
  env?: Record<string, string>
  enabled?: boolean
  auto_approve?: boolean
  /** true = 删除该条目（自定义智能体移除配置；内置 = 清掉覆盖回到目录默认）。 */
  remove?: boolean
}

/** 状态点的色调（CSS 类后缀，见 index.css 的 .agent-status-dot）。 */
export type AgentDotTone = 'ok' | 'muted' | 'warn' | 'error'

export interface AgentStatusMeta {
  /** 有效状态：'auth_required' 是 error 的需登录细分（ochre 语义色 + 登录动作）。 */
  status: ExternalAgentStatus | 'auth_required'
  /** 点色（与 labelKey 文案**同时**出现 —— 双编码，不靠颜色单独表意）。 */
  dot: AgentDotTone
  /** 状态文案的 i18n key（zh/en 都在 src/i18n.ts）。 */
  labelKey: string
  /** 该状态下的下一步动作提示 i18n key（面板 / 选择器共用）。 */
  actionKey: string
}

/**
 * 四种状态 → 展示元（全仓唯一一份；UI 不得再写 switch 各自映射）。
 *
 * 点色口径（docs/EXTERNAL_AGENT_AND_ACP_PLAN_2026-12-28.md §6.4）：
 *   就绪 = --bamboo（ok） / 未安装 = 灰 outline（muted） / 未启用 = --ink-3（muted） /
 *   失败 = --crimson（error） / 需登录 = --ochre（warn，statusMetaOf 细分）。
 */
export const AGENT_STATUS_META: Record<ExternalAgentStatus, AgentStatusMeta> = {
  ready: {
    status: 'ready',
    dot: 'ok',
    labelKey: 'externalAgents.status.ready',
    actionKey: 'externalAgents.action.pick',
  },
  not_installed: {
    status: 'not_installed',
    dot: 'muted',
    labelKey: 'externalAgents.status.notInstalled',
    actionKey: 'externalAgents.action.install',
  },
  disabled: {
    status: 'disabled',
    dot: 'muted',
    labelKey: 'externalAgents.status.disabled',
    actionKey: 'externalAgents.action.enable',
  },
  error: {
    status: 'error',
    dot: 'error',
    labelKey: 'externalAgents.status.error',
    actionKey: 'externalAgents.action.retry',
  },
}

/** 需登录的细分元信息（error 态且 status_detail 指向登录/认证）。 */
export const AGENT_AUTH_META: AgentStatusMeta = {
  status: 'auth_required',
  dot: 'warn',
  labelKey: 'externalAgents.status.authRequired',
  actionKey: 'externalAgents.action.login',
}

const AUTH_HINT_RE = /(login|log in|sign in|auth|unauthor|credential|token expired|登录|认证|授权|凭证)/i

/** agent.status_detail 是否指向「需要登录 / 认证」（决定 ochre 需登录 态与登录提示）。 */
export function agentNeedsAuth(agent: Pick<ExternalAgentInfo, 'status' | 'status_detail'>): boolean {
  return agent.status === 'error' && Boolean(agent.status_detail && AUTH_HINT_RE.test(agent.status_detail))
}

/**
 * 单个智能体的有效状态元信息：
 *   1. `enabled === false` → 未启用（即使桥给了 ready 也不出现在可选清单里）；
 *   2. error + 登录线索 → 需登录（ochre + 登录命令提示，见 §6.4）；
 *   3. 其余按 AGENT_STATUS_META[status]。
 */
export function statusMetaOf(agent: Pick<ExternalAgentInfo, 'status' | 'status_detail'> & { enabled?: boolean }): AgentStatusMeta {
  if (agent.enabled === false) return AGENT_STATUS_META.disabled
  if (agentNeedsAuth(agent)) return AGENT_AUTH_META
  return AGENT_STATUS_META[agent.status] ?? AGENT_STATUS_META.disabled
}

/** 该智能体此刻是否可被选择器选中（启用 + 就绪；未安装/出错/停用都不可选）。 */
export function isAgentSelectable(agent: Pick<ExternalAgentInfo, 'enabled' | 'status'>): boolean {
  return agent.enabled === true && agent.status === 'ready'
}

/** 不可选时的原因 i18n key（可选时返回 undefined）。选择器里作为副文案显示（双编码）。 */
export function agentUnavailableReasonKey(agent: Pick<ExternalAgentInfo, 'enabled' | 'status' | 'status_detail' | 'installed'>): string | undefined {
  if (isAgentSelectable(agent)) return undefined
  if (!agent.enabled && agent.installed !== false && agent.status !== 'not_installed') return 'externalAgents.reason.disabled'
  if (agent.status === 'not_installed' || agent.installed === false) return 'externalAgents.reason.notInstalled'
  if (agentNeedsAuth(agent)) return 'externalAgents.reason.authRequired'
  if (agent.status === 'error') return 'externalAgents.reason.error'
  return 'externalAgents.reason.disabled'
}

/** 可选（启用 + 就绪）的外部智能体清单（保持桥给的顺序）。 */
export function pickSelectableAgents<T extends Pick<ExternalAgentInfo, 'enabled' | 'status'>>(agents: readonly T[] | undefined): T[] {
  return (agents ?? []).filter((a) => isAgentSelectable(a))
}

/** 内置 HAI 的保留 id（选择器默认值；任何外部智能体不得占用它来冒充内置）。 */
export const BUILTIN_AGENT_ID = 'hai'

/** localStorage 键（与 go-code.projects / .prefs 同族）：上次选中的外部智能体 id。 */
export const EXTERNAL_AGENT_PICK_STORAGE_KEY = 'go-code.externalAgentPick'

/** 解析持久化的选择（坏数据/空/内置 → 'hai'；不校验 agent 是否仍存在 —— 那要等清单加载）。 */
export function parseStoredAgentPick(raw: unknown): string {
  if (typeof raw !== 'string') return BUILTIN_AGENT_ID
  const v = raw.trim()
  return v && v !== BUILTIN_AGENT_ID ? v : BUILTIN_AGENT_ID
}

/**
 * 把持久化/内存里的选择夹回合法值：外部 id 必须仍在清单里且**已启用**，
 * 否则退回内置 HAI（agent 被删/被停用后绝不把幽灵 id 发给桥或显示成「由 X 管理」）。
 * `agents` 尚未加载时不应调用（调用方用 externalAgentsLoaded 判定）。
 */
export function clampExternalAgentPick(
  pick: string | undefined | null,
  agents: readonly Pick<ExternalAgentInfo, 'id' | 'enabled'>[] | undefined,
): string {
  const raw = typeof pick === 'string' ? pick.trim() : ''
  if (!isExternalAgentId(raw)) return BUILTIN_AGENT_ID
  const hit = (agents ?? []).find((a) => a && a.id === raw)
  if (!hit || hit.enabled !== true) return BUILTIN_AGENT_ID
  return hit.id
}

/** 是否是外部智能体 id（空 / 'hai' → false）。 */
export function isExternalAgentId(id: string | undefined | null): boolean {
  if (typeof id !== 'string') return false
  const v = id.trim()
  return v !== '' && v !== BUILTIN_AGENT_ID
}

/** 显示名（回退 id；两者都没有则空串）。 */
export function agentDisplayName(agent: { id?: string; name?: string } | undefined | null): string {
  if (!agent) return ''
  const name = typeof agent.name === 'string' ? agent.name.trim() : ''
  if (name) return name
  return typeof agent.id === 'string' ? agent.id.trim() : ''
}

/* ─────────────────────────── 图标（glyph）映射 ─────────────────────────── */

/** 内置 glyph 键（AgentGlyph.tsx 里一一对应；不在表里 → 中性 monogram 方块）。 */
export const AGENT_GLYPH_KEYS = ['hai', 'claude', 'codex', 'antigravity', 'dsh', 'gemini', 'opencode', 'cursor', 'copilot', 'external'] as const
export type AgentGlyphKey = (typeof AGENT_GLYPH_KEYS)[number]

const GLYPH_KEY_SET: ReadonlySet<string> = new Set(AGENT_GLYPH_KEYS)

/** 少量已知别名（探测命令 / 产品简称 → 内置 glyph 键；不做模糊猜测）。 */
const GLYPH_ALIASES: Record<string, AgentGlyphKey> = {
  agy: 'antigravity',
  'claude-code': 'claude',
  'gemini-cli': 'gemini',
  'codex-cli': 'codex',
  haiui: 'hai',
}

/**
 * 把一个 icon/id 字符串归一到内置 glyph 键（认不出返回 undefined → 调用方画 monogram）。
 * 判据只在 token 边界上匹配：`claude-agent-acp` → claude；`xcodex` 不匹配 codex。
 */
export function glyphKeyOf(raw: string | undefined | null): AgentGlyphKey | undefined {
  if (typeof raw !== 'string') return undefined
  const s = raw.trim().toLowerCase()
  if (!s) return undefined
  if (GLYPH_KEY_SET.has(s)) return s as AgentGlyphKey
  if (GLYPH_ALIASES[s]) return GLYPH_ALIASES[s]
  const parts = s.split(/[^a-z0-9]+/).filter(Boolean)
  for (const p of parts) {
    if (GLYPH_KEY_SET.has(p)) return p as AgentGlyphKey
    if (GLYPH_ALIASES[p]) return GLYPH_ALIASES[p]
  }
  return undefined
}

/** 智能体配置 → glyph 键（icon 优先，其次 id；都没有/认不出 → undefined）。 */
export function agentGlyphKey(agent: { id?: string; icon?: string } | undefined | null): AgentGlyphKey | undefined {
  if (!agent) return undefined
  return glyphKeyOf(agent.icon) ?? glyphKeyOf(agent.id)
}

/**
 * monogram（1–2 字符；自定义 agent 的中性方块用）。
 *   · 多个词（含 `-`/`_`/空格 分隔）→ 取前两个词的首字符（Claude Code → CC）；
 *   · 单个词 → 取前 2 个字符（Codex → CO；中文取前 2 字）。
 */
export function agentMonogram(name?: string, id?: string): string {
  const raw = (typeof name === 'string' ? name.trim() : '') || (typeof id === 'string' ? id.trim() : '')
  if (!raw) return '?'
  const words = raw.replace(/[._\-/]+/g, ' ').split(/\s+/).filter(Boolean)
  if (words.length >= 2) {
    const a = Array.from(words[0])[0] ?? ''
    const b = Array.from(words[1])[0] ?? ''
    const out = (a + b).trim()
    return /^[a-z]/i.test(out) ? out.toUpperCase() : out
  }
  const chars = Array.from(words[0]).slice(0, 2).join('')
  return /[a-z]/i.test(chars) ? chars.toUpperCase() : chars
}

/* ─────────────────────────── 身份推断 ─────────────────────────── */

/**
 * 从标签前缀推断 agent id。
 *
 * 桥的命名约定：任务标签 = `<Agent 显示名> · <title>`（例如「Codex · 修复构建」）。
 * 同时容忍 `·` 两侧不带空格的写法（`Codex·修复构建`）。**必须**在名字之后出现分隔符，
 * 否则 "Code" 会误吞 "Codex · …"；多个名字都能匹配时取最长的（Claude Code > Claude）。
 */
export function inferAgentIdFromLabel(label: string | undefined | null, agents: readonly ExternalAgentInfo[] | undefined): string | undefined {
  if (typeof label !== 'string') return undefined
  const text = label.trim()
  if (!text || !agents?.length) return undefined
  const sorted = [...agents]
    .filter((a) => a && typeof a.id === 'string' && a.id && typeof a.name === 'string' && a.name.trim())
    .sort((a, b) => b.name.trim().length - a.name.trim().length)
  for (const a of sorted) {
    const name = a.name.trim()
    if (text === name) return a.id
    if (text.startsWith(`${name} ·`) || text.startsWith(`${name}·`)) return a.id
    // 也容忍 `Name ·title` / `Name· title`（`startsWith(name + ' ·')` 已覆盖前者的空格变体）
    if (text.startsWith(`${name} · `) || text.startsWith(`${name}· `)) return a.id
  }
  return undefined
}

/**
 * 从工具名推断外部 agent：桥可能把外部工具命名为 `external.<agentId>.<tool>`。
 * 只认 `external.` 前缀且中段能对上配置里的 id / 显示名（归一化为 kebab-case）。
 */
export function inferAgentIdFromToolName(name: string | undefined | null, agents: readonly ExternalAgentInfo[] | undefined): string | undefined {
  if (typeof name !== 'string' || !agents?.length) return undefined
  const m = /^external\.([^.]+)\./.exec(name.trim())
  const seg = m?.[1]?.trim().toLowerCase()
  if (!seg) return undefined
  const hit = agents.find((a) => {
    if (!a?.id) return false
    const id = a.id.toLowerCase()
    const kebabName = (a.name ?? '').trim().toLowerCase().replace(/\s+/g, '-')
    const plainName = (a.name ?? '').trim().toLowerCase()
    return seg === id || seg === kebabName || seg === plainName
  })
  return hit?.id
}

/**
 * 任务 → agent id：**taskMap 优先**（本会话里发起的任务有精确记录），
 * 其次用标签前缀推断（刷新/恢复后客户端 map 丢失时的兜底）。
 */
export function resolveTaskAgentId(
  taskId: string | undefined | null,
  label: string | undefined | null,
  taskMap: Record<string, string> | undefined | null,
  agents: readonly ExternalAgentInfo[] | undefined | null,
): string | undefined {
  const tid = typeof taskId === 'string' ? taskId.trim() : ''
  if (tid && taskMap) {
    const mapped = taskMap[tid]
    if (isExternalAgentId(mapped)) return mapped
  }
  return inferAgentIdFromLabel(label, agents ?? undefined)
}

/* ─────────────────────────── 任务 / 配置归一化 ─────────────────────────── */

const AGENT_STATUSES: readonly ExternalAgentStatus[] = ['ready', 'not_installed', 'disabled', 'error']

/**
 * 归一化 `external_agents_list` / `refresh` / `set` 回执里的 agents 数组。
 * 形状不合法的条目直接丢弃（不猜字段）；缺失布尔位按保守口径（未启用/未安装）。
 */
export function normalizeExternalAgents(raw: unknown): ExternalAgentInfo[] {
  if (!Array.isArray(raw)) return []
  const out: ExternalAgentInfo[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue
    const o = item as Record<string, unknown>
    const id = typeof o.id === 'string' ? o.id.trim() : ''
    const name = typeof o.name === 'string' ? o.name.trim() : ''
    if (!id || !name) continue
    const installed = o.installed !== false
    const enabled = o.enabled === true
    const rawStatus = typeof o.status === 'string' && (AGENT_STATUSES as readonly string[]).includes(o.status)
      ? (o.status as ExternalAgentStatus)
      : !installed ? 'not_installed' : !enabled ? 'disabled' : 'ready'
    const args = Array.isArray(o.args) ? o.args.filter((x): x is string => typeof x === 'string') : []
    let env: Record<string, string> | undefined
    if (o.env && typeof o.env === 'object' && !Array.isArray(o.env)) {
      const entries = Object.entries(o.env as Record<string, unknown>).filter(([, v]) => typeof v === 'string') as [string, string][]
      if (entries.length) env = Object.fromEntries(entries)
    }
    out.push({
      id,
      name,
      ...(typeof o.description === 'string' && o.description ? { description: o.description } : {}),
      ...(typeof o.icon === 'string' && o.icon ? { icon: o.icon } : {}),
      source: o.source === 'custom' ? 'custom' : 'builtin',
      command: typeof o.command === 'string' ? o.command : '',
      args,
      ...(env ? { env } : {}),
      enabled,
      ...(o.auto_approve === true ? { auto_approve: true } : {}),
      installed,
      ...(typeof o.version === 'string' && o.version ? { version: o.version } : {}),
      status: rawStatus,
      ...(typeof o.status_detail === 'string' && o.status_detail ? { status_detail: o.status_detail } : {}),
    })
  }
  return out
}

/** 归一化回执里的 tasks 数组（只保留有 task_id + agent_id 的条目）。 */
export function normalizeExternalAgentTasks(raw: unknown): ExternalAgentTask[] {
  if (!Array.isArray(raw)) return []
  const out: ExternalAgentTask[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue
    const o = item as Record<string, unknown>
    const taskId = typeof o.task_id === 'string' ? o.task_id.trim() : ''
    const agentId = typeof o.agent_id === 'string' ? o.agent_id.trim() : ''
    if (!taskId || !agentId) continue
    out.push({
      task_id: taskId,
      agent_id: agentId,
      ...(typeof o.name === 'string' && o.name ? { name: o.name } : {}),
      ...(typeof o.status === 'string' && o.status ? { status: o.status } : {}),
    })
  }
  return out
}

/** 由任务清单构建 task_id → agent_id 映射。 */
export function buildTaskAgentMap(tasks: readonly ExternalAgentTask[] | undefined): Record<string, string> {
  const out: Record<string, string> = {}
  for (const t of tasks ?? []) {
    if (t && typeof t.task_id === 'string' && typeof t.agent_id === 'string' && t.task_id && t.agent_id) {
      out[t.task_id] = t.agent_id
    }
  }
  return out
}

/**
 * 合并映射：**保留本地已有条目**（本轮会话里发起的任务，桥回执的 tasks 可能还没收录），
 * 再用回执里的 tasks 覆盖/补齐。
 */
export function mergeTaskAgentMap(prev: Record<string, string> | undefined, tasks: readonly ExternalAgentTask[] | undefined): Record<string, string> {
  return { ...(prev ?? {}), ...buildTaskAgentMap(tasks) }
}

/* ─────────────────────────── 表单输入解析（自定义 agent） ─────────────────────────── */

/**
 * args 输入解析：**每行一个参数，同一行内以空白分隔**（例如 `acp --stdio` → ['acp','--stdio']）。
 * 空行忽略；不做引号解析（参数里需要空格时请由用户自行改成独立行语义外的场景，见表单说明）。
 */
export function parseArgsInput(text: string): string[] {
  if (typeof text !== 'string') return []
  return text
    .split(/\r?\n/)
    .flatMap((line) => line.trim().split(/\s+/))
    .map((s) => s.trim())
    .filter(Boolean)
}

export interface ParsedEnv {
  env: Record<string, string>
  /** 不符合 `KEY=VALUE` 的原始行（展示给用户，不静默吞掉）。 */
  invalid: string[]
}

/** env 输入解析：**每行一个 KEY=VALUE**（`#` 开头的注释行忽略；值可包含 `=`）。 */
export function parseEnvInput(text: string): ParsedEnv {
  const env: Record<string, string> = {}
  const invalid: string[] = []
  if (typeof text !== 'string') return { env, invalid }
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim()
    if (!line || line.startsWith('#')) continue
    const eq = line.indexOf('=')
    if (eq <= 0) {
      invalid.push(line)
      continue
    }
    const key = line.slice(0, eq).trim()
    const value = line.slice(eq + 1).trim()
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) {
      invalid.push(line)
      continue
    }
    env[key] = value
  }
  return { env, invalid }
}

/** 把 env 映射还原成表单文本（编辑现有智能体时回填）。 */
export function formatEnvInput(env: Record<string, string> | undefined): string {
  if (!env) return ''
  return Object.entries(env)
    .map(([k, v]) => `${k}=${v}`)
    .join('\n')
}

/** 把 args 数组还原成表单文本（一行一个）。 */
export function formatArgsInput(args: readonly string[] | undefined): string {
  return (args ?? []).join('\n')
}

/**
 * 自定义智能体的 id 生成（表单省略 id 时客户端兜底）。
 * 规则与 bridge 的 custom id 命名同向：`custom-<slug>`（slug 取名字的小写 kebab；空则 'agent'）。
 */
export function customAgentId(name: string): string {
  const slug = (typeof name === 'string' ? name : '')
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
  return `custom-${slug || 'agent'}`
}
