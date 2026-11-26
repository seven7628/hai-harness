// server.mjs —— 上下文洞察（context-insights）插件的只读数据服务。
//
// 为什么是「带服务的网页插件」而不是 ESM 面板：
//   这份看板要读 ~/.go-code/metrics.jsonl 与 ~/.go-code/events/**.jsonl。面板插件只有
//   host.command（D11 之后没有读项目/指标的通道），而 web.start 拉起的子进程本来就是
//   用户态程序，可以只读这些本机数据。manifest 里不声明任何宿主命令 = 最小能力面。
//
// 数据口径（重要，别把估算说成事实）：
//   · Token / 成本 / 模型维度：只来自 metrics.jsonl（bridge 落盘的每次 LLM 调用用量）。
//   · 工具 / 命令 / 技能 / 耗时：只来自事件日志的 tool_run_start/tool_run_end/llm_*；首次
//     扫描 400MB 级日志约 2s，之后按文件 mtime/size 增量索引（~/.go-code/cache/context-insights）。
//   · 缓存命中的拆法与 core.Usage.InputSemantics 一致：inclusive（OpenAI 语义）时 Input 已含
//     CacheRead/CacheWrite；exclusive（Anthropic）时总输入 = Input + CacheRead + CacheWrite。
//   · 不估算「工具定义占多少 token」这类不可知数据；构成环只展示 usage 自报的量。
//
// 安全边界：只监听 127.0.0.1；只读；不代理任何写操作；静态文件白名单在 public/ 下。

import http from 'node:http'
import fs from 'node:fs'
import fsp from 'node:fs/promises'
import os from 'node:os'
import path from 'node:path'
import readline from 'node:readline'
import { fileURLToPath, pathToFileURL } from 'node:url'

const HERE = path.dirname(fileURLToPath(import.meta.url))
const PUBLIC_DIR = path.join(HERE, 'public')
export const DEFAULT_PORT = 5391

export function goCodeDir() {
  if (process.env.HAI_GO_CODE_DIR) return process.env.HAI_GO_CODE_DIR
  if (process.env.HAI_DATA_DIR) return path.join(process.env.HAI_DATA_DIR, '.go-code')
  return path.join(os.homedir(), '.go-code')
}

// ── 价格表（USD / 1M tokens）────────────────────────────────────────────────
// 与 desktop/bridge/metrics.go 的 priceTable 同源；只用于「上游没有自报成本」的历史行。
// 用户价（settings.json provider[].prices）优先，和 bridge 的 override 口径一致。
const PRICE_TABLE = {
  deepseek: {
    'deepseek-v4-flash': { input: 0.15, cacheRead: 0.003, cacheWrite: 0, output: 0.6 },
    'deepseek-chat': { input: 0.14, cacheRead: 0.0028, cacheWrite: 0, output: 0.28 },
  },
  opencode: {
    'deepseek-v4-flash': { input: 0.15, cacheRead: 0.003, cacheWrite: 0, output: 0.6 },
    'deepseek-v4-pro': { input: 0.66, cacheRead: 0.022, cacheWrite: 0, output: 1.98 },
    'glm-5.1': { input: 1.4, cacheRead: 0.26, cacheWrite: 0, output: 4.4 },
    'glm-5.2': { input: 1.4, cacheRead: 0.26, cacheWrite: 0, output: 4.4 },
    'glm-5.3': { input: 1.4, cacheRead: 0.26, cacheWrite: 0, output: 4.4 },
    'kimi-k3': { input: 3, cacheRead: 0.3, cacheWrite: 0, output: 15 },
    'kimi-k2.7-code': { input: 0.95, cacheRead: 0.19, cacheWrite: 0, output: 4 },
    'kimi-k2.6': { input: 0.95, cacheRead: 0.16, cacheWrite: 0, output: 4 },
    'mimo-v2.5': { input: 0.14, cacheRead: 0.0028, cacheWrite: 0, output: 0.28 },
    'mimo-v2.5-pro': { input: 0.435, cacheRead: 0.003625, cacheWrite: 0, output: 0.87 },
    hy3: { input: 0.14, cacheRead: 0.035, cacheWrite: 0, output: 0.58 },
  },
}

function priceFor(prices, provider, model) {
  const user = prices?.[provider]?.[model]
  if (user) {
    return {
      input: Number(user.input ?? user.Input ?? 0),
      cacheRead: Number(user.cache_read ?? user.CacheRead ?? 0),
      cacheWrite: Number(user.cache_write ?? user.CacheWrite ?? 0),
      output: Number(user.output ?? user.Output ?? 0),
    }
  }
  return PRICE_TABLE[provider]?.[model]
}

function normPrice(p) {
  if (!p) return null
  const pick = (a, b) => Number(a ?? b ?? 0)
  const out = {
    input: pick(p.input, p.Input),
    cacheRead: pick(p.cache_read, p.CacheRead),
    cacheWrite: pick(p.cache_write, p.CacheWrite),
    output: pick(p.output, p.Output),
  }
  return out.input || out.cacheRead || out.cacheWrite || out.output ? out : null
}

// settings.json 的 provider[].prices：{ provider: { model: {input,cache_read,...} } }
function loadUserPrices(file) {
  try {
    const raw = JSON.parse(fs.readFileSync(file, 'utf8'))
    const out = {}
    for (const [prov, cfg] of Object.entries(raw.provider || {})) {
      const prices = cfg?.prices
      if (!prices || typeof prices !== 'object') continue
      out[prov] = {}
      for (const [model, p] of Object.entries(prices)) {
        const np = normPrice(p)
        if (np) out[prov][model] = np
      }
    }
    return out
  } catch {
    return {}
  }
}

// ── 通用工具 ────────────────────────────────────────────────────────────────
export function dayKey(value) {
  const d = value instanceof Date ? value : new Date(value)
  if (Number.isNaN(d.getTime())) return ''
  const y = d.getFullYear()
  const m = String(d.getMonth() + 1).padStart(2, '0')
  const day = String(d.getDate()).padStart(2, '0')
  return `${y}-${m}-${day}`
}

export function startOfLocalDay(d = new Date()) {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate())
}

export function addDays(d, n) {
  const x = new Date(d)
  x.setDate(x.getDate() + n)
  return x
}

export function rangeOf(range, now = new Date()) {
  const today = startOfLocalDay(now)
  if (typeof range === 'string' && range.startsWith('day:')) {
    const key = range.slice(4)
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(key)
    if (m) {
      const from = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]))
      return { key: `day:${key}`, label: key, from, to: addDays(from, 1), days: 1, day: key }
    }
  }
  if (range === 'today' || range === '1') {
    return { key: 'today', label: '今天', from: today, to: addDays(today, 1), days: 1 }
  }
  if (range === '30') {
    return { key: '30', label: '近 30 天', from: addDays(today, -29), to: addDays(today, 1), days: 30 }
  }
  if (range === 'all') {
    return { key: 'all', label: '全部', from: null, to: null, days: 0 }
  }
  return { key: '7', label: '近 7 天', from: addDays(today, -6), to: addDays(today, 1), days: 7 }
}

function inRange(ts, from, to) {
  if (from && ts < from.getTime()) return false
  if (to && ts >= to.getTime()) return false
  return true
}

function modelKeyOf(provider, model) {
  return provider ? `${provider}/${model}` : model || 'unknown'
}

export function shortModel(key) {
  const i = key.indexOf('/')
  return i >= 0 ? key.slice(i + 1) : key
}

export function providerOf(key) {
  const i = key.indexOf('/')
  return i >= 0 ? key.slice(0, i) : ''
}

// 输入语义：空 = 旧行，按 OpenAI（inclusive）处理 —— 本机历史数据里 95% 以上是这种。
function isInclusive(sem) {
  const s = String(sem || '')
  // 空 = 旧行，按 OpenAI 语义处理；Anthropic 的 protocol marker 是「未含」而不是字面 exclusive。
  if (s.includes('exclusive') || s.includes('anthropic')) return false
  return true
}

export function costUsdOf(entry, prices) {
  const c = entry.raw?.Usage?.Cost || {}
  if (c.Source === 'upstream' || c.Source === 'explicit_zero' || Number(c.Total) > 0) {
    const usd = Number(c.Total || 0) / 1e6
    return { usd: usd > 0 ? usd : 0, priced: c.Priced !== false }
  }
  const p = priceFor(prices, entry.provider, entry.model)
  if (!p) return { usd: 0, priced: false }
  const u = entry.raw.Usage
  const miss = Math.max(0, Number(u.Input || 0) - Number(u.CacheRead || 0) - Number(u.CacheWrite || 0))
  const usd =
    (miss * p.input +
      Number(u.CacheRead || 0) * p.cacheRead +
      Number(u.CacheWrite || 0) * p.cacheWrite +
      Number(u.Output || 0) * p.output) /
    1e6
  return { usd, priced: true }
}

/** 把一行 metrics.jsonl 归一化成看板口径。 */
export function normalizeMetric(raw, prices = {}) {
  const u = raw.Usage || {}
  const ts = Date.parse(raw.Timestamp)
  if (!Number.isFinite(ts)) return null
  const input = Number(u.Input || 0)
  const output = Number(u.Output || 0)
  const cacheRead = Number(u.CacheRead || 0)
  const cacheWrite = Number(u.CacheWrite || 0)
  const reasoning = Math.min(Number(u.Reasoning || 0), output)
  const inclusive = isInclusive(u.InputSemantics)
  const billedInput = inclusive ? input : input + cacheRead + cacheWrite
  const uncachedInput = inclusive ? Math.max(0, input - cacheRead - cacheWrite) : input
  const cost = costUsdOf({ raw, provider: raw.Provider, model: raw.Model }, prices)
  return {
    raw,
    ts,
    day: dayKey(ts),
    ws: String(raw.Workspace || ''),
    sid: String(raw.SessionID || ''),
    provider: String(raw.Provider || ''),
    model: String(raw.Model || ''),
    modelKey: modelKeyOf(raw.Provider, raw.Model),
    kind: raw.Kind || 'call',
    input,
    output,
    reasoning,
    cacheRead,
    cacheWrite,
    billedInput,
    uncachedInput,
    total: billedInput + output,
    costUsd: cost.usd,
    priced: cost.priced,
  }
}

export function parseMetricsText(text, prices = {}) {
  const out = []
  for (const line of String(text).split('\n')) {
    if (!line.trim()) continue
    try {
      const e = normalizeMetric(JSON.parse(line), prices)
      if (e) out.push(e)
    } catch {
      // metrics.jsonl 是可重建数据；坏一行不应让整块看板打不开。
    }
  }
  return out
}

function statSafe(file) {
  try {
    return fs.statSync(file)
  } catch {
    return null
  }
}

// ── metrics 缓存 ────────────────────────────────────────────────────────────
let metricsCache = { file: '', mtimeMs: 0, size: 0, entries: [], pricesMtime: 0, prices: {} }

export function readMetrics(dataDir = goCodeDir()) {
  const file = path.join(dataDir, 'metrics.jsonl')
  const settings = path.join(dataDir, 'settings.json')
  const st = statSafe(file)
  const sst = statSafe(settings)
  if (!st) {
    metricsCache = { file, mtimeMs: 0, size: 0, entries: [], pricesMtime: 0, prices: {} }
    return []
  }
  const pricesMtime = sst ? sst.mtimeMs : 0
  if (
    metricsCache.file === file &&
    metricsCache.mtimeMs === st.mtimeMs &&
    metricsCache.size === st.size &&
    metricsCache.pricesMtime === pricesMtime
  ) {
    return metricsCache.entries
  }
  const prices = sst ? loadUserPrices(settings) : {}
  const entries = parseMetricsText(fs.readFileSync(file, 'utf8'), prices)
  metricsCache = { file, mtimeMs: st.mtimeMs, size: st.size, entries, pricesMtime, prices }
  return entries
}

// ── 标题（AI 标题 + 手动标题）────────────────────────────────────────────────
// 目录协议：~/.go-code/sessions/<wsKey>/titles.json 与 titles_manual.json，都是 {titles:{sid:文本}}。
// 手动标题必须覆盖 AI 标题（与 bridge 的 session_manual_titles 优先级一致）。
export function loadTitles(dataDir = goCodeDir()) {
  const root = path.join(dataDir, 'sessions')
  const titles = {}
  let dirs = []
  try {
    dirs = fs.readdirSync(root, { withFileTypes: true }).filter((d) => d.isDirectory()).map((d) => d.name)
  } catch {
    return titles
  }
  for (const dir of dirs) {
    for (const name of ['titles.json', 'titles_manual.json']) {
      try {
        const doc = JSON.parse(fs.readFileSync(path.join(root, dir, name), 'utf8'))
        for (const [sid, t] of Object.entries(doc.titles || {})) {
          if (typeof t === 'string' && t.trim()) titles[sid] = t.trim()
        }
      } catch {
        // 没有标题文件 / 坏 JSON：回退到首条用户文本，不阻塞
      }
    }
  }
  return titles
}

// ── 事件索引 ────────────────────────────────────────────────────────────────
// 每个事件文件一条记录：offset 之后的增量只解析一次；days 是按自然日的可加聚合。
// 目标：首次 400MB 扫描 ~2s，之后打开页面 <100ms（只 merge 内存索引）。
const INDEX_VERSION = 2
const SHELL_BUILTINS = new Set([
  'cd', 'echo', 'printf', 'export', 'unset', 'set', 'source', '.', 'true', 'false', 'test', '[', ']',
  'if', 'then', 'else', 'elif', 'fi', 'for', 'do', 'done', 'while', 'until', 'case', 'esac', 'return',
  'exit', 'shift', 'trap', 'wait', 'read', 'local', 'declare', 'typeset', 'alias', 'unalias', 'history',
  'which', 'type', 'hash', 'umask', 'ulimit', 'exec', 'eval', 'let', 'time', 'command', 'builtin',
])
const SHELL_WRAPPERS = new Set(['sudo', 'nohup', 'time', 'command', 'env', 'xargs', 'arch'])

function emptyDay() {
  return { llmMs: 0, llmCalls: 0, toolMs: 0, toolCalls: 0, tools: {}, cmds: {}, skills: {} }
}

function emptyFileEntry(fp, sessionId, workspaceKey) {
  return {
    fp,
    sessionId,
    workspaceKey,
    workspace: '',
    title: '',
    size: 0,
    mtimeMs: 0,
    offset: 0,
    firstTs: 0,
    lastTs: 0,
    days: {},
    pendingTools: {},
    pendingLLM: {},
  }
}

function bump(obj, name, patch) {
  if (!name) return
  const cur = obj[name] || (obj[name] = { calls: 0, errors: 0, ms: 0, last: 0 })
  cur.calls += 1
  if (patch?.errors) cur.errors += patch.errors
  if (patch?.ms) cur.ms += patch.ms
  if (patch?.ts && patch.ts > cur.last) cur.last = patch.ts
}

/**
 * 一条 bash 工具调用的「主程序」：按 && / || / ; / | / 换行切段，取第一段里第一个
 * 非内建、非包装器的可执行名。按**派发**计数（一次 bash 调用 = 一次命令），
 * 不把 `grep x | head` 里的 grep 和 head 都算成一次执行。
 */
export function primaryProgram(command) {
  if (typeof command !== 'string' || !command.trim()) return ''
  for (const raw of command.split(/\n|&&|\|\||;|\|/)) {
    let seg = raw.trim()
    if (!seg || seg.startsWith('#')) continue
    seg = seg.replace(/^[({]\s*/, '')
    const tokens = seg.split(/\s+/)
    let i = 0
    while (i < tokens.length) {
      const t = tokens[i]
      if (/^[A-Za-z_][A-Za-z0-9_]*=/.test(t)) { i++; continue } // FOO=bar cmd
      const base = t.replace(/^['"]|['"]$/g, '')
      if (SHELL_WRAPPERS.has(base)) { i++; continue }
      break
    }
    if (i >= tokens.length) continue
    let prog = tokens[i].replace(/^['"]|['"]$/g, '')
    if (!prog || SHELL_BUILTINS.has(prog)) continue
    if (prog.startsWith('-')) continue
    prog = prog.split('/').pop() || prog
    prog = prog.replace(/^\(+|\)+$/g, '')
    if (!prog || SHELL_BUILTINS.has(prog)) continue
    // heredoc 结束符（PY / EOF / JSON…）会被切成独立一段；全大写短词一律不当程序名。
    if (/^[A-Z][A-Z0-9_]{1,12}$/.test(prog)) continue
    return prog
  }
  return ''
}

function parseArgs(raw) {
  if (!raw) return {}
  if (typeof raw === 'object') return raw
  try {
    return JSON.parse(raw)
  } catch {
    return {}
  }
}

function handleEventLine(line, ent) {
  // 热路径：先做子串判断，避免对 tool 输出等大字段 JSON.parse。
  let kind = ''
  if (line.includes('"event_type":"tool_run_start"')) kind = 'tool_start'
  else if (line.includes('"event_type":"tool_run_end"')) kind = 'tool_end'
  else if (line.includes('"event_type":"llm_start"')) kind = 'llm_start'
  else if (line.includes('"event_type":"llm_end"')) kind = 'llm_end'
  else if (line.includes('"event_type":"user_inputs_consumed"')) kind = 'user'
  else if (line.includes('"event_type":"agent_start"')) kind = 'agent_start'
  if (!kind) return

  let d
  try {
    d = JSON.parse(line)
  } catch {
    return
  }
  const ts = Date.parse(d.timestamp)
  if (!Number.isFinite(ts)) return
  if (d.workspace && !ent.workspace) ent.workspace = String(d.workspace)
  if (!ent.firstTs || ts < ent.firstTs) ent.firstTs = ts
  if (ts > ent.lastTs) ent.lastTs = ts
  if (kind === 'user' && !ent.title && Array.isArray(d.user_texts) && d.user_texts[0]) {
    ent.title = String(d.user_texts[0]).replace(/\s+/g, ' ').trim().slice(0, 80)
  }
  if (kind === 'agent_start' && !ent.title && d.content) {
    ent.title = String(d.content).replace(/\s+/g, ' ').trim().slice(0, 80)
  }
  const day = dayKey(ts)
  const bucket = ent.days[day] || (ent.days[day] = emptyDay())

  if (kind === 'tool_start') {
    const name = String(d.name || 'unknown')
    bucket.toolCalls += 1
    bump(bucket.tools, name, { ts })
    if (d.id) ent.pendingTools[d.id] = { name, ts, day }
    const args = parseArgs(d.arguments)
    if (name === 'bash') {
      const cmd = typeof args.command === 'string' ? args.command : typeof args.cmd === 'string' ? args.cmd : ''
      const prog = primaryProgram(cmd)
      if (prog) bump(bucket.cmds, prog, { ts })
    }
    if (name === 'load_skill' && typeof args.name === 'string' && args.name.trim()) {
      bump(bucket.skills, args.name.trim(), { ts })
    }
    return
  }
  if (kind === 'tool_end') {
    const p = d.id ? ent.pendingTools[d.id] : null
    if (p) {
      const ms = Math.max(0, ts - p.ts)
      const b = ent.days[p.day] || bucket
      b.toolMs += ms
      const t = b.tools[p.name]
      if (t) {
        t.ms += ms
        if (d.is_error) t.errors += 1
      }
      delete ent.pendingTools[d.id]
    } else if (d.is_error) {
      const t = bucket.tools[d.name]
      if (t) t.errors += 1
    }
    return
  }
  if (kind === 'llm_start') {
    bucket.llmCalls += 1
    const rid = d.request_id || d.run_id || ''
    if (rid) ent.pendingLLM[rid] = { ts, day }
    return
  }
  if (kind === 'llm_end') {
    const rid = d.request_id || d.run_id || ''
    const p = rid ? ent.pendingLLM[rid] : null
    if (p) {
      const b = ent.days[p.day] || bucket
      b.llmMs += Math.max(0, ts - p.ts)
      delete ent.pendingLLM[rid]
    }
  }
}

async function endsWithNewline(file) {
  const st = statSafe(file)
  if (!st || st.size === 0) return true
  const fd = fs.openSync(file, 'r')
  try {
    const buf = Buffer.alloc(1)
    fs.readSync(fd, buf, 0, 1, st.size - 1)
    return buf[0] === 10
  } finally {
    fs.closeSync(fd)
  }
}

async function scanEventFile(fp, ent) {
  const start = ent.offset || 0
  const rl = readline.createInterface({
    input: fs.createReadStream(fp, { start }),
    crlfDelay: Infinity,
  })
  let bytes = 0
  let lines = 0
  let lastLineBytes = 0
  for await (const line of rl) {
    const b = Buffer.byteLength(line) + 1 // readline 去掉了换行
    bytes += b
    lastLineBytes = b
    lines += 1
    if (line.length > 12) handleEventLine(line, ent)
  }
  const newline = await endsWithNewline(fp)
  ent.offset = start + bytes - (newline ? 0 : lastLineBytes)
  const st = fs.statSync(fp)
  ent.size = st.size
  ent.mtimeMs = st.mtimeMs
  if (!ent.sessionId) ent.sessionId = path.basename(fp, '.jsonl')
  return { lines, bytes }
}

export function emptyIndex() {
  return { version: INDEX_VERSION, savedAt: 0, files: {}, updatedAt: 0 }
}

export function indexCachePath(dataDir = goCodeDir()) {
  return path.join(dataDir, 'cache', 'context-insights', 'events-index-v1.json')
}

export function loadIndexFromDisk(dataDir = goCodeDir()) {
  try {
    const doc = JSON.parse(fs.readFileSync(indexCachePath(dataDir), 'utf8'))
    if (doc?.version === INDEX_VERSION && doc.files && typeof doc.files === 'object') {
      // 只信任形状，不信任绝对路径：文件列表每次以磁盘为准（删除的文件自然不再出现）。
      return { ...emptyIndex(), ...doc }
    }
  } catch {
    // 没有缓存 / 损坏：当空索引重建。
  }
  return emptyIndex()
}

export async function saveIndex(index, dataDir = goCodeDir()) {
  const file = indexCachePath(dataDir)
  try {
    await fsp.mkdir(path.dirname(file), { recursive: true })
    index.savedAt = Date.now()
    index.updatedAt = Date.now()
    await fsp.writeFile(file, JSON.stringify(index), { mode: 0o600 })
  } catch {
    // 缓存写不进去不影响看板（下次重扫）。
  }
}

export async function refreshEventIndex(index, { dataDir = goCodeDir(), concurrency = 3, onProgress } = {}) {
  const eventsRoot = path.join(dataDir, 'events')
  let wsDirs = []
  try {
    wsDirs = (await fsp.readdir(eventsRoot, { withFileTypes: true })).filter((d) => d.isDirectory())
  } catch {
    return { scanned: 0, files: 0 }
  }
  const jobs = []
  for (const ws of wsDirs) {
    const dir = path.join(eventsRoot, ws.name)
    let names = []
    try {
      names = (await fsp.readdir(dir)).filter((n) => n.endsWith('.jsonl'))
    } catch {
      continue
    }
    for (const name of names) {
      const fp = path.join(dir, name)
      const sessionId = name.slice(0, -'.jsonl'.length)
      const ent = index.files[fp] || emptyFileEntry(fp, sessionId, ws.name)
      ent.sessionId = sessionId
      ent.workspaceKey = ws.name
      jobs.push(ent)
    }
  }
  // 新增文件先入索引；已删除的文件不删（缓存是只读快照，不会污染当前结果）。
  for (const ent of jobs) index.files[ent.fp] = ent

  // 事件文件被删除后，旧聚合不能继续留在报告里（cache 只是加速，不是事实源）。
  const present = new Set(jobs.map((e) => e.fp))
  for (const fp of Object.keys(index.files)) {
    if (!present.has(fp)) delete index.files[fp]
  }
  let scanned = 0
  let cursor = 0
  let processed = 0
  const runner = async () => {
    while (cursor < jobs.length) {
      const ent = jobs[cursor++]
      const st = statSafe(ent.fp)
      if (!st) continue
      const dirty = st.size !== ent.offset || st.mtimeMs !== ent.mtimeMs || !ent.days
      if (!dirty) continue
      if (st.size < ent.offset || !ent.days) {
        const fresh = emptyFileEntry(ent.fp, ent.sessionId, ent.workspaceKey)
        index.files[ent.fp] = fresh
        Object.assign(ent, fresh)
      }
      try {
        await scanEventFile(ent.fp, ent)
        scanned += 1
      } catch {
        // 单文件坏掉：保留旧聚合，跳过
      }
      processed += 1
      onProgress?.({ processed, total: jobs.length })
    }
  }
  await Promise.all(Array.from({ length: Math.max(1, Math.min(concurrency, jobs.length)) }, runner))
  index.updatedAt = Date.now()
  return { scanned, files: jobs.length }
}

function mergeDay(target, day) {
  target.llmMs += day.llmMs || 0
  target.llmCalls += day.llmCalls || 0
  target.toolMs += day.toolMs || 0
  target.toolCalls += day.toolCalls || 0
  for (const [name, v] of Object.entries(day.tools || {})) {
    const t = target.tools[name] || (target.tools[name] = { calls: 0, errors: 0, ms: 0, last: 0, sessions: new Set() })
    t.calls += v.calls || 0
    t.errors += v.errors || 0
    t.ms += v.ms || 0
    if (v.last > t.last) t.last = v.last
  }
  for (const [name, v] of Object.entries(day.cmds || {})) {
    const t = target.cmds[name] || (target.cmds[name] = { calls: 0, last: 0, sessions: new Set() })
    t.calls += v.calls || 0
    if (v.last > t.last) t.last = v.last
  }
  for (const [name, v] of Object.entries(day.skills || {})) {
    const t = target.skills[name] || (target.skills[name] = { calls: 0, last: 0, sessions: new Set() })
    t.calls += v.calls || 0
    if (v.last > t.last) t.last = v.last
  }
}

/**
 * 汇总窗口内的事件：全局榜单 + 每个会话的明细 + 模型/工具耗时。
 * 只 merge 已经索引的文件；workspace 过滤用 metrics 的 session→workspace 映射兜底。
 */
export function aggregateEvents(index, from, to, { sessionWorkspace = new Map(), workspace = '' } = {}) {
  const total = { llmMs: 0, llmCalls: 0, toolMs: 0, toolCalls: 0, tools: {}, cmds: {}, skills: {} }
  const sessions = new Map()
  const sessOf = (sid) => {
    let s = sessions.get(sid)
    if (!s) {
      s = { sid, llmMs: 0, llmCalls: 0, toolMs: 0, toolCalls: 0, tools: {}, cmds: {}, skills: {}, firstTs: 0, lastTs: 0 }
      sessions.set(sid, s)
    }
    return s
  }
  for (const ent of Object.values(index.files || {})) {
    if (!ent?.days) continue
    const sid = ent.sessionId || path.basename(ent.fp, '.jsonl')
    const ws = ent.workspace || sessionWorkspace.get(sid) || ''
    // 工作区筛选必须在这里生效：事件文件本身不带 workspace 时用 metrics 的 session→ws 映射。
    // 映射不到的会话在「指定工作区」视角下排除（宁可少算，也不把别的工作区算进来）。
    if (workspace && ws !== workspace) continue
    for (const [day, bucket] of Object.entries(ent.days)) {
      const ts = Date.parse(day + 'T12:00:00')
      if (!Number.isFinite(ts) || !inRange(ts, from, to)) continue
      mergeDay(total, bucket)
      const s = sessOf(sid)
      mergeDay(s, bucket)
      s.workspace = ws
      if (!s.firstTs || ent.firstTs < s.firstTs) s.firstTs = ent.firstTs
      if (ent.lastTs > s.lastTs) s.lastTs = ent.lastTs
      if (ent.title && !s.title) s.title = ent.title
    }
    const s = sessions.get(sid)
    if (s) {
      if (ent.title && !s.title) s.title = ent.title
      if (!s.workspace) s.workspace = ws
    }
  }
  for (const s of sessions.values()) {
    for (const name of Object.keys(s.tools)) s.tools[name].sessions.add(s.sid)
    for (const name of Object.keys(s.cmds)) s.cmds[name].sessions.add(s.sid)
    for (const name of Object.keys(s.skills)) s.skills[name].sessions.add(s.sid)
  }
  for (const name of Object.keys(total.tools)) {
    total.tools[name].sessions = new Set([...sessions.values()].filter((s) => s.tools[name]).map((s) => s.sid))
  }
  for (const name of Object.keys(total.cmds)) {
    total.cmds[name].sessions = new Set([...sessions.values()].filter((s) => s.cmds[name]).map((s) => s.sid))
  }
  for (const name of Object.keys(total.skills)) {
    total.skills[name].sessions = new Set([...sessions.values()].filter((s) => s.skills[name]).map((s) => s.sid))
  }
  return { total, sessions }
}

// ── 报告 ────────────────────────────────────────────────────────────────────
function emptyTotals() {
  return {
    tokens: 0,
    input: 0,
    output: 0,
    reasoning: 0,
    cacheRead: 0,
    cacheWrite: 0,
    uncachedInput: 0,
    calls: 0,
    retries: 0,
    costUsd: 0,
    pricedCalls: 0,
    unpricedCalls: 0,
  }
}

function addTotals(t, e) {
  t.tokens += e.total
  t.input += e.billedInput
  t.output += e.output
  t.reasoning += e.reasoning
  t.cacheRead += e.cacheRead
  t.cacheWrite += e.cacheWrite
  t.uncachedInput += e.uncachedInput
  if (e.kind === 'attempt_failed') t.retries += 1
  else t.calls += 1
  t.costUsd += e.costUsd
  if (e.priced) t.pricedCalls += 1
  else t.unpricedCalls += 1
}

function pct(part, whole) {
  return whole > 0 ? part / whole : 0
}

function topModelsForChart(entries, n = 4) {
  const map = new Map()
  for (const e of entries) map.set(e.modelKey, (map.get(e.modelKey) || 0) + e.total)
  return [...map.entries()].sort((a, b) => b[1] - a[1]).slice(0, n).map(([k]) => k)
}

function sessionTitleOf(sid, fallback) {
  return fallback || `会话 ${sid.slice(-8)}`
}

/** 纯函数：给定已加载的数据，生成整页报告。 */
export function buildReport({
  entries,
  index,
  titles = {},
  range = '7',
  workspace = '',
  model = '',
  tool = '',
  cmd = '',
  skill = '',
  now = new Date(),
}) {
  const win = rangeOf(range, now)
  const from = win.from
  const to = win.to
  const wsEntries = workspace ? entries.filter((e) => e.ws === workspace) : entries
  const rangeEntries = wsEntries.filter((e) => inRange(e.ts, from, to))

  // 会话 → workspace 映射：事件文件本身不带 workspace 时用它兜底。
  const sessionWorkspace = new Map()
  for (const e of entries) if (e.sid && !sessionWorkspace.has(e.sid)) sessionWorkspace.set(e.sid, e.ws)

  const events = aggregateEvents(index, from, to, { sessionWorkspace, workspace })

  // 榜单：不受会话筛选影响（点一行可以再切一行）；只受范围/工作区/模型筛选影响。
  const boardEntries = model ? rangeEntries.filter((e) => e.modelKey === model) : rangeEntries

  const filterSet = (() => {
    if (!tool && !cmd && !skill) return null
    const set = new Set()
    for (const s of events.sessions.values()) {
      if (workspace && s.workspace && s.workspace !== workspace) continue
      if (tool && !s.tools[tool]) continue
      if (cmd && !s.cmds[cmd]) continue
      if (skill && !s.skills[skill]) continue
      set.add(s.sid)
    }
    return set
  })()

  const filtered = filterSet ? boardEntries.filter((e) => filterSet.has(e.sid)) : boardEntries

  // ── KPI / 构成 ──
  const totals = emptyTotals()
  const sessions = new Map()
  for (const e of filtered) {
    addTotals(totals, e)
    let s = sessions.get(e.sid)
    if (!s) {
      s = {
        id: e.sid,
        workspace: e.ws,
        tokens: 0, input: 0, output: 0, reasoning: 0, cacheRead: 0, cacheWrite: 0, uncachedInput: 0,
        costUsd: 0, calls: 0, retries: 0, pricedCalls: 0, unpricedCalls: 0,
        firstTs: e.ts, lastTs: e.ts, maxInput: 0, models: new Map(),
      }
      sessions.set(e.sid, s)
    }
    s.tokens += e.total
    s.input += e.billedInput
    s.output += e.output
    s.reasoning += e.reasoning
    s.cacheRead += e.cacheRead
    s.cacheWrite += e.cacheWrite
    s.uncachedInput += e.uncachedInput
    s.costUsd += e.costUsd
    if (e.kind === 'attempt_failed') s.retries += 1
    else s.calls += 1
    if (e.priced) s.pricedCalls += 1
    else s.unpricedCalls += 1
    if (e.ts < s.firstTs) s.firstTs = e.ts
    if (e.ts > s.lastTs) s.lastTs = e.ts
    if (e.billedInput > s.maxInput) s.maxInput = e.billedInput
    s.models.set(e.modelKey, (s.models.get(e.modelKey) || 0) + e.total)
  }

  // 会话合并事件明细（工具/命令/技能/耗时）。
  for (const s of sessions.values()) {
    const ev = events.sessions.get(s.id)
    if (!ev) continue
    s.llmMs = ev.llmMs
    s.toolMs = ev.toolMs
    s.toolCalls = ev.toolCalls
    s.evTools = ev.tools
    s.evCmds = ev.cmds
    s.evSkills = ev.skills
    if (ev.title && !titles[s.id]) titles[s.id] = ev.title
    if (!s.workspace && ev.workspace) s.workspace = ev.workspace
  }

  const sessionRows = [...sessions.values()]
    .map((s) => {
      const models = [...s.models.entries()].sort((a, b) => b[1] - a[1])
      const top = (obj, n) =>
        [...Object.entries(obj || {})]
          .sort((a, b) => b[1].calls - a[1].calls)
          .slice(0, n)
          .map(([name, v]) => ({ name, calls: v.calls, errors: v.errors || 0, last: v.last || 0 }))
      return {
        id: s.id,
        title: sessionTitleOf(s.id, titles[s.id]),
        workspace: s.workspace,
        workspaceName: path.basename(s.workspace || '') || s.workspace,
        tokens: s.tokens,
        input: s.input,
        output: s.output,
        reasoning: s.reasoning,
        cacheRead: s.cacheRead,
        cacheWrite: s.cacheWrite,
        uncachedInput: s.uncachedInput,
        costUsd: s.costUsd,
        calls: s.calls,
        retries: s.retries,
        pricedCalls: s.pricedCalls,
        unpricedCalls: s.unpricedCalls,
        firstTs: s.firstTs,
        lastTs: s.lastTs,
        durationMs: Math.max(0, s.lastTs - s.firstTs),
        maxInput: s.maxInput,
        cacheHit: pct(s.cacheRead, s.input),
        models: models.map(([key, tokens]) => ({ key, tokens })),
        modelMain: models[0]?.[0] || '',
        topTools: top(s.evTools, 3),
        topCmds: top(s.evCmds, 2),
        topSkills: top(s.evSkills, 2),
        llmMs: s.llmMs || 0,
        toolMs: s.toolMs || 0,
        toolCalls: s.toolCalls || 0,
      }
    })
    .sort((a, b) => b.lastTs - a.lastTs)

  // ── 每日序列（图表） ──
  const chartDays = (() => {
    if (win.key === 'today') {
      return Array.from({ length: 7 }, (_, i) => dayKey(addDays(startOfLocalDay(now), i - 6)))
    }
    if (win.key === 'all') {
      return Array.from({ length: 30 }, (_, i) => dayKey(addDays(startOfLocalDay(now), i - 29)))
    }
    if (win.day) {
      const base = new Date(`${win.day}T12:00:00`)
      return Array.from({ length: 7 }, (_, i) => dayKey(addDays(base, i - 6)))
    }
    return Array.from({ length: win.days }, (_, i) => dayKey(addDays(startOfLocalDay(now), i - (win.days - 1))))
  })()
  // 图表窗口可能比筛选窗口宽（今天 → 近 7 天；单日 → 前后 7 天）。所以从 wsEntries
  // 重新取图表窗口的数据，而不是复用 KPI 的 filtered（否则前 6 天会全是 0）。
  const chartSet = new Set(chartDays)
  const chartEntries = wsEntries.filter(
    (e) => chartSet.has(e.day) && (!model || e.modelKey === model) && (!filterSet || filterSet.has(e.sid)),
  )
  const dayMap = new Map()
  for (const e of chartEntries) {
    let d = dayMap.get(e.day)
    if (!d) dayMap.set(e.day, (d = { day: e.day, tokens: 0, costUsd: 0, calls: 0, byModel: {} }))
    d.tokens += e.total
    d.costUsd += e.costUsd
    if (e.kind !== 'attempt_failed') d.calls += 1
    d.byModel[e.modelKey] = (d.byModel[e.modelKey] || 0) + e.total
  }
  const topModels = topModelsForChart(chartEntries, 4)
  const series = chartDays.map((day) => {
    const d = dayMap.get(day)
    const byModel = {}
    if (d) {
      let other = 0
      for (const [k, v] of Object.entries(d.byModel)) {
        if (topModels.includes(k)) byModel[k] = (byModel[k] || 0) + v
        else other += v
      }
      if (other > 0) byModel.__other = other
    }
    return { day, tokens: d?.tokens || 0, costUsd: d?.costUsd || 0, calls: d?.calls || 0, byModel }
  })

  // ── 模型榜 ──
  // 用 rangeEntries 而不是 boardEntries：模型筛选生效时，榜单仍要列出全部模型，
  // 否则用户点了一个模型后就没有「换一个」的入口了。
  const modelMap = new Map()
  for (const e of rangeEntries) {
    let g = modelMap.get(e.modelKey)
    if (!g) {
      g = { key: e.modelKey, provider: e.provider, model: e.model, tokens: 0, input: 0, output: 0, cacheRead: 0, uncachedInput: 0, costUsd: 0, calls: 0, errors: 0, pricedCalls: 0, unpricedCalls: 0 }
      modelMap.set(e.modelKey, g)
    }
    g.tokens += e.total
    g.input += e.billedInput
    g.output += e.output
    g.cacheRead += e.cacheRead
    g.uncachedInput += e.uncachedInput
    g.costUsd += e.costUsd
    if (e.kind === 'attempt_failed') g.errors += 1
    else g.calls += 1
    if (e.priced) g.pricedCalls += 1
    else g.unpricedCalls += 1
  }
  const models = [...modelMap.values()]
    .map((g) => ({
      ...g,
      cacheHit: pct(g.cacheRead, g.input),
      avgTokens: g.calls > 0 ? Math.round(g.tokens / g.calls) : 0,
      share: pct(g.tokens, rangeEntries.reduce((a, e) => a + e.total, 0)),
    }))
    .sort((a, b) => b.tokens - a.tokens)

  // ── 工具 / 命令 / 技能榜（全窗口，供切换筛选） ──
  const board = (obj, kind) =>
    [...Object.entries(obj)]
      .map(([name, v]) => ({ name, calls: v.calls, errors: v.errors || 0, ms: v.ms || 0, last: v.last || 0, sessions: v.sessions ? v.sessions.size : 0 }))
      .sort((a, b) => b.calls - a.calls || b.last - a.last)
      .slice(0, 50)
  const tools = board(events.total.tools)
  const commands = board(events.total.cmds)
  const skills = board(events.total.skills)

  // ── 热力图：工作区全历史近 18 周（不受时间范围影响，只受工作区筛选） ──
  const heatDays = 13 * 7
  const heatFrom = addDays(startOfLocalDay(now), -(heatDays - 1))
  const heatMap = new Map()
  for (const e of wsEntries) {
    if (e.ts < heatFrom.getTime()) continue
    heatMap.set(e.day, (heatMap.get(e.day) || 0) + e.total)
  }
  const heat = Array.from({ length: heatDays }, (_, i) => {
    const day = dayKey(addDays(heatFrom, i))
    return { day, tokens: heatMap.get(day) || 0 }
  })

  // ── 耗时：只统计筛选后会话，事件缺失时保留 null 让前端显示「—」 ──
  let llmMs = 0
  let toolMs = 0
  let toolCalls = 0
  let hasEvents = false
  for (const s of sessionRows) {
    if (s.llmMs > 0 || s.toolMs > 0) hasEvents = true
    llmMs += s.llmMs
    toolMs += s.toolMs
    toolCalls += s.toolCalls
  }
  // 活跃时长：把每个会话相邻两次调用的间隔（≤5 分钟）当作一段活动，**合并所有会话的重叠区间**。
  // 为什么不是 Σ(last-first)：多个并行子 agent 会把同一分钟重复计时，30 天窗口能加出 60 天。
  // 超过 5 分钟的空白视为离开（不把过夜时间算成活跃）。
  const callTimes = new Map()
  for (const e of filtered) {
    const arr = callTimes.get(e.sid)
    if (arr) arr.push(e.ts)
    else callTimes.set(e.sid, [e.ts])
  }
  const intervals = []
  for (const arr of callTimes.values()) {
    arr.sort((a, b) => a - b)
    for (let i = 1; i < arr.length; i++) {
      const gap = arr[i] - arr[i - 1]
      if (gap > 0 && gap <= 5 * 60_000) intervals.push([arr[i - 1], arr[i]])
    }
    // 单次调用会话也要有非零活跃：末尾补 30s（不是把「一次调用」当 0 秒）。
    if (arr.length) intervals.push([arr[arr.length - 1], arr[arr.length - 1] + 30_000])
  }
  intervals.sort((a, b) => a[0] - b[0])
  let activeMs = 0
  let curStart = 0
  let curEnd = 0
  for (const [a, b] of intervals) {
    if (b <= curEnd) continue
    if (a <= curEnd) {
      curEnd = b
    } else {
      if (curEnd > curStart) activeMs += curEnd - curStart
      curStart = a
      curEnd = b
    }
  }
  if (curEnd > curStart) activeMs += curEnd - curStart
  const workMs = llmMs + toolMs
  const outputTokens = totals.output
  const outputTps = llmMs > 0 ? outputTokens / (llmMs / 1000) : 0

  // ── 工作区 / 元信息 ──
  const wsMap = new Map()
  for (const e of rangeEntries) {
    let w = wsMap.get(e.ws)
    if (!w) wsMap.set(e.ws, (w = { path: e.ws, name: path.basename(e.ws || '') || e.ws, tokens: 0, sessions: new Set(), costUsd: 0 }))
    w.tokens += e.total
    w.sessions.add(e.sid)
    w.costUsd += e.costUsd
  }
  const workspaces = [...wsMap.values()]
    .map((w) => ({ path: w.path, name: w.name, tokens: w.tokens, sessions: w.sessions.size, costUsd: w.costUsd }))
    .sort((a, b) => b.tokens - a.tokens)

  const composition = [
    { key: 'cacheRead', label: '缓存读取', tokens: totals.cacheRead, color: '#2dd4bf' },
    { key: 'uncachedInput', label: '输入未命中', tokens: totals.uncachedInput, color: '#38bdf8' },
    { key: 'cacheWrite', label: '缓存写入', tokens: totals.cacheWrite, color: '#a78bfa' },
    { key: 'reasoning', label: '推理', tokens: totals.reasoning, color: '#fbbf24' },
    { key: 'answer', label: '回答', tokens: Math.max(0, totals.output - totals.reasoning), color: '#fb923c' },
  ].filter((x) => x.tokens > 0)

  const activeSessions = sessionRows.filter((s) => s.calls > 1 || s.durationMs > 60_000).length
  const unpriced = totals.unpricedCalls
  const priced = totals.pricedCalls

  return {
    meta: {
      generatedAt: Date.now(),
      range: { key: win.key, label: win.label, from: from ? from.toISOString() : null, to: to ? to.toISOString() : null },
      filters: { workspace, model, tool, cmd, skill },
      dataDir: goCodeDir(),
      eventIndex: {
        files: Object.keys(index.files || {}).length,
        updatedAt: index.updatedAt || index.savedAt || 0,
      },
    },
    kpi: {
      sessions: sessionRows.length,
      activeSessions,
      tokens: totals.tokens,
      input: totals.input,
      output: totals.output,
      reasoning: totals.reasoning,
      cacheRead: totals.cacheRead,
      cacheWrite: totals.cacheWrite,
      costUsd: totals.costUsd,
      calls: totals.calls,
      retries: totals.retries,
      cacheHit: pct(totals.cacheRead, totals.input),
      activeMs,
      workMs,
      llmMs,
      toolMs,
      toolCalls,
      outputTps,
      hasEvents,
      pricedCalls: priced,
      unpricedCalls: unpriced,
      avgTokensPerCall: totals.calls > 0 ? Math.round(totals.tokens / totals.calls) : 0,
    },
    series,
    chartModels: topModels,
    composition,
    models,
    tools,
    commands,
    skills,
    sessions: sessionRows,
    heat,
    workspaces,
  }
}

// ── HTTP ────────────────────────────────────────────────────────────────────
const CACHE_CONTROL = 'no-store'
const CSP = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'"
const STATIC = {
  '/': ['index.html', 'text/html; charset=utf-8'],
  '/index.html': ['index.html', 'text/html; charset=utf-8'],
  '/app.js': ['app.js', 'text/javascript; charset=utf-8'],
  '/style.css': ['style.css', 'text/css; charset=utf-8'],
  '/favicon.ico': ['icon.svg', 'image/svg+xml'],
}

function json(res, code, body) {
  const data = JSON.stringify(body)
  res.writeHead(code, {
    'content-type': 'application/json; charset=utf-8',
    'cache-control': CACHE_CONTROL,
    'x-content-type-options': 'nosniff',
  })
  res.end(data)
}

function esc(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]))
}

function serviceUnavailable(title, detail) {
  return `<!doctype html><html lang="zh"><meta charset="utf-8"><title>${esc(title)}</title>
<style>body{background:#0b0d0f;color:#e7e9ea;font:14px/1.6 ui-sans-serif,system-ui;padding:40px}
code{color:#2dd4bf}</style><h2>${esc(title)}</h2><p>${esc(detail)}</p>
<p>先在浏览器里跑一次 <code>node server.mjs</code> 或重启应用再试。</p></body></html>`
}

export function createHandler({ dataDir = goCodeDir(), index: initialIndex, warm = true } = {}) {
  let index = initialIndex || loadIndexFromDisk(dataDir)
  let scanning = null
  let lastScan = 0

  const ensureIndex = async (force = false) => {
    if (scanning) return scanning
    const stale = force || Date.now() - lastScan > 15_000
    if (!stale) return index
    scanning = (async () => {
      const result = await refreshEventIndex(index, { dataDir })
      lastScan = Date.now()
      // 没有新行就不落盘：auto-refresh 每 30s 打一次请求，不该每 30s 写一遍 88KB。
      if (result.scanned > 0) await saveIndex(index, dataDir)
      return index
    })().finally(() => {
      scanning = null
    })
    return scanning
  }

  if (warm) {
    // 启动即建索引：第一次打开页面不用等 400MB 扫描；失败不影响 /health。
    setTimeout(() => {
      void ensureIndex(true).catch(() => {})
    }, 50).unref?.()
  }

  return async (req, res) => {
    const u = new URL(req.url || '/', `http://127.0.0.1:${req.socket.localPort || DEFAULT_PORT}`)
    const pathname = u.pathname

    if (req.method !== 'GET' && req.method !== 'HEAD') {
      return json(res, 405, { ok: false, error: 'method_not_allowed' })
    }

    if (pathname === '/health') {
      return json(res, 200, {
        ok: true,
        pid: process.pid,
        port: Number(process.env.PORT || DEFAULT_PORT),
        indexFiles: Object.keys(index.files || {}).length,
      })
    }

    if (pathname === '/api/report') {
      try {
        const entries = readMetrics(dataDir)
        // 每次请求最多等一次增量扫描（通常 0 文件 = 立即返回）。
        await ensureIndex(false)
        const titles = loadTitles(dataDir)
        const report = buildReport({
          entries,
          index,
          titles,
          range: u.searchParams.get('range') || '7',
          workspace: u.searchParams.get('workspace') || '',
          model: u.searchParams.get('model') || '',
          tool: u.searchParams.get('tool') || '',
          cmd: u.searchParams.get('cmd') || '',
          skill: u.searchParams.get('skill') || '',
        })
        return json(res, 200, { ok: true, ...report })
      } catch (e) {
        return json(res, 500, { ok: false, error: 'report_failed', detail: String(e?.stack || e) })
      }
    }

    if (pathname === '/api/meta') {
      try {
        const entries = readMetrics(dataDir)
        const ws = new Map()
        for (const e of entries) {
          if (!e.ws) continue
          ws.set(e.ws, (ws.get(e.ws) || 0) + e.total)
        }
        return json(res, 200, {
          ok: true,
          workspaces: [...ws.entries()].map(([p, tokens]) => ({ path: p, name: path.basename(p), tokens })).sort((a, b) => b.tokens - a.tokens),
          indexFiles: Object.keys(index.files || {}).length,
          dataDir,
        })
      } catch (e) {
        return json(res, 500, { ok: false, error: 'meta_failed', detail: String(e) })
      }
    }

    if (pathname === '/api/cache/clear' && req.method === 'GET') {
      // GET 也允许：这是幂等的「重建缓存」，不写业务数据；避免页面为了清缓存再发 POST 预检。
      try {
        index = emptyIndex()
        await fsp.rm(indexCachePath(dataDir), { force: true })
        lastScan = 0
        await ensureIndex(true)
        return json(res, 200, { ok: true, files: Object.keys(index.files).length })
      } catch (e) {
        return json(res, 500, { ok: false, error: 'clear_failed', detail: String(e) })
      }
    }

    if (pathname === '/api/export') {
      try {
        const entries = readMetrics(dataDir)
        const titles = loadTitles(dataDir)
        const report = buildReport({
          entries,
          index,
          titles,
          range: u.searchParams.get('range') || '7',
          workspace: u.searchParams.get('workspace') || '',
          model: u.searchParams.get('model') || '',
          tool: u.searchParams.get('tool') || '',
          cmd: u.searchParams.get('cmd') || '',
          skill: u.searchParams.get('skill') || '',
        })
        const rows = [
          ['session', 'title', 'workspace', 'tokens', 'input', 'output', 'reasoning', 'cache_read', 'cost_usd', 'calls', 'first', 'last', 'duration_ms', 'models', 'tools'],
          ...report.sessions.map((s) => [
            s.id,
            s.title,
            s.workspace,
            s.tokens,
            s.input,
            s.output,
            s.reasoning,
            s.cacheRead,
            s.costUsd.toFixed(6),
            s.calls,
            new Date(s.firstTs).toISOString(),
            new Date(s.lastTs).toISOString(),
            s.durationMs,
            s.models.map((m) => m.key).join(' '),
            s.topTools.map((t) => `${t.name}:${t.calls}`).join(' '),
          ]),
        ]
        const csvCell = (v) => {
          let text = String(v ?? '')
          // Excel/Sheets 公式注入：以 = + - @ 开头的单元格加前导单引号。
          if (/^[=+\-@]/.test(text)) text = "'" + text
          return `"${text.replace(/"/g, '""')}"`
        }
        const csv = rows.map((r) => r.map(csvCell).join(',')).join('\n')
        res.writeHead(200, {
          'content-type': 'text/csv; charset=utf-8',
          'content-disposition': 'attachment; filename="context-insights.csv"',
          'cache-control': CACHE_CONTROL,
        })
        return res.end('\ufeff' + csv)
      } catch (e) {
        return json(res, 500, { ok: false, error: 'export_failed', detail: String(e) })
      }
    }

    if (pathname.startsWith('/api/')) {
      return json(res, 404, { ok: false, error: 'not_found' })
    }

    const hit = STATIC[pathname]
    if (hit) {
      try {
        const body = await fsp.readFile(path.join(PUBLIC_DIR, hit[0]))
        res.writeHead(200, {
          'content-type': hit[1],
          'cache-control': CACHE_CONTROL,
          'x-content-type-options': 'nosniff',
          'content-security-policy': CSP,
        })
        return res.end(req.method === 'HEAD' ? undefined : body)
      } catch {
        return json(res, 404, { ok: false, error: 'missing_asset' })
      }
    }

    // SPA 兜底：/ 之外的未知路径给 HTML 壳（页面用 hash 路由，不会走到这里，但直接访问更友好）。
    try {
      const body = await fsp.readFile(path.join(PUBLIC_DIR, 'index.html'))
      res.writeHead(200, {
        'content-type': 'text/html; charset=utf-8',
        'cache-control': CACHE_CONTROL,
        'x-content-type-options': 'nosniff',
        'content-security-policy': CSP,
      })
      return res.end(body)
    } catch {
      res.writeHead(500, { 'content-type': 'text/html; charset=utf-8' })
      return res.end(serviceUnavailable('页面资源缺失', 'public/index.html 读不到，请重新安装插件。'))
    }
  }
}

export function createServer(opts = {}) {
  const handler = createHandler(opts)
  return http.createServer((req, res) => {
    handler(req, res).catch((e) => {
      try {
        json(res, 500, { ok: false, error: 'internal', detail: String(e) })
      } catch {
        res.destroy()
      }
    })
  })
}

const isMain = process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href
if (isMain) {
  const port = Number(process.env.PORT || DEFAULT_PORT)
  const server = createServer()
  server.listen(port, '127.0.0.1', () => {
    console.log(`[context-insights] http://127.0.0.1:${port}  data=${goCodeDir()}`)
  })
  const stop = () => server.close(() => process.exit(0))
  process.on('SIGTERM', stop)
  process.on('SIGINT', stop)
}
