#!/usr/bin/env node
// skill-hit-report.mjs —— 技能命中报表（**只读派生**，不新增任何事件类型）。
//
// 数据源：`~/.go-code/events/<workspaceKey>/*.jsonl`（bridge 写的事件日志，唯一事实来源）。
// events 是**公开契约**（AGENTS.md §1）：本脚本只读既有的 `tool_run_start` / `user_inputs_consumed`，
// 不写、不补、不改。要「技能到底用没用」这类新指标，就继续从这两类事件派生。
//
// 隐私：脚本只输出**聚合数字与技能名**。用户 prompt 原文只在进程内用于触发词匹配，
// 不打印、不落盘、不进 --json（连前 20 字都不打 —— 报告会被贴进 issue）。
//
// 指标口径：
//   - 加载次数：`tool_run_start` 且 `name == "load_skill"` 的次数（模型主动激活）。
//   - 会话数：出现该技能加载的会话文件数。
//   - 首次加载轮次：该会话里第 N 次 `user_inputs_consumed`（= 第 N 轮用户输入）时发生的加载。
//   - 候选会话（**代理分母，不是真值**）：prompt 命中该技能触发词的会话。
//     触发词来自 description 的 `Triggers:` 段 / 结尾括号列举（去实现黑话，中英同义归一）。
//     宽松匹配（子串、不区分大小写）刻意宁多勿少：候选集是**真实需求的超集**，
//     所以 loaded/candidate 是命中率的**下界**估计（真实命中率 ≥ 这个数），不是真值。
//
// 用法：
//   node scripts/skill-hit-report.mjs              # 表格
//   node scripts/skill-hit-report.mjs --json       # 机器输出（同样不含 prompt 原文）
//   node scripts/skill-hit-report.mjs --workspace /path/to/ws
//   node scripts/skill-hit-report.mjs --events-dir ~/.go-code/events/xxx
//   node scripts/skill-hit-report.mjs --catalog      # 只打发现清单（模型可见技能 + 来源层），不扫事件

import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import crypto from 'node:crypto'
import { defaultWorkspace, discoverSkills, repoSkills, userTriggers, runeCount, byteCount } from './skill-catalog.mjs'

// ── workspaceKey：与 desktop/bridge/appdata.go:workspaceKey 逐字节同构 ──
// 可读扁平化（字母/数字/./- 保留，其余压成 _）+ sha256 前 4 字节。
function workspaceKey(wsPath) {
  let abs = path.resolve(wsPath)
  try {
    abs = fs.realpathSync(abs) // macOS /Users → /private/Users，与 Go 的 EvalSymlinks 同口径
  } catch {
    /* 路径不存在：保留原拼写 */
  }
  let key = [...abs]
    .map((ch) => (/[\p{L}\p{N}.-]/u.test(ch) ? ch : '_'))
    .join('')
    .replace(/_+/g, '_')
    .replace(/^_|_$/g, '')
  if (!key) key = 'ws'
  if (key.length > 80) key = key.slice(0, 80)
  return key + '-' + crypto.createHash('sha256').update(abs).digest('hex').slice(0, 8)
}

function eventsDirFor(workspace) {
  return path.join(os.homedir(), '.go-code', 'events', workspaceKey(workspace))
}

// ── 事件扫描 ──
//
// 逐行读但不逐行 JSON.parse：87k 行里大部分是 llm_start / tool_run_end（后者可能几百 KB），
// 只对**需要字段**的行解析（tool_run_start 且工具名为 load_skill、user_inputs_consumed）。
// 事件类型从行尾取（event_type 是顶层最后写入的字段）：工具结果里出现同名字符串也不会误判。

const TAIL = 120

function eventTypeOf(line) {
  const tail = line.length > TAIL ? line.slice(-TAIL) : line
  const i = tail.lastIndexOf('"event_type":"')
  if (i === -1) return ''
  const rest = tail.slice(i + '"event_type":"'.length)
  const j = rest.indexOf('"')
  return j === -1 ? '' : rest.slice(0, j)
}

/** toolNameOf 取顶层 name 字段（它排在 arguments/result 之前，只看前 2KB 即可）。 */
function toolNameOf(line) {
  const head = line.length > 2048 ? line.slice(0, 2048) : line
  const m = head.match(/,"name":"([^"\\]*)"/)
  return m ? m[1] : ''
}

function skillNameOf(line) {
  // arguments 是转义过的 JSON 字符串（{"name":"x"}）——整行很小，直接 JSON.parse。
  try {
    const ev = JSON.parse(line)
    const args = JSON.parse(ev.arguments || '{}')
    return typeof args.name === 'string' ? args.name.trim() : ''
  } catch {
    const m = line.match(/"arguments":"\{\\?"name\\?":\\?"([^"\\]+)/)
    return m ? m[1] : ''
  }
}

function* readLines(file) {
  const fd = fs.openSync(file, 'r')
  const buf = Buffer.alloc(1 << 20)
  let carry = Buffer.alloc(0)
  try {
    for (;;) {
      const n = fs.readSync(fd, buf, 0, buf.length, null)
      if (n <= 0) break
      let chunk = carry.length ? Buffer.concat([carry, buf.subarray(0, n)]) : buf.subarray(0, n)
      let start = 0
      for (;;) {
        const nl = chunk.indexOf(0x0a, start)
        if (nl === -1) break
        yield chunk.toString('utf8', start, nl)
        start = nl + 1
      }
      carry = Buffer.from(chunk.subarray(start)) // 半行留到下一块
    }
    if (carry.length) yield carry.toString('utf8')
  } finally {
    fs.closeSync(fd)
  }
}

/**
 * scanEvents 扫一个事件目录，返回派生出来的聚合数据。
 * 不保留任何 prompt 原文：匹配完触发词就只留下 did 集合。
 */
function scanEvents(dir, skills) {
  const files = fs
    .readdirSync(dir)
    .filter((f) => f.endsWith('.jsonl'))
    .sort()
  const sessionOf = new Map() // file → session_id
  const loads = [] // { session, skill, turn, ts }
  const userTexts = new Map() // session → [text]（匹配完即释放）
  const stats = { files: files.length, lines: 0, bytes: 0, userTurns: 0, runs: 0, models: {} }

  for (const f of files) {
    const full = path.join(dir, f)
    stats.bytes += fs.statSync(full).size
    let turns = 0
    for (const line of readLines(full)) {
      stats.lines++
      if (!line) continue
      const type = eventTypeOf(line)
      if (!type) continue
      switch (type) {
        case 'user_inputs_consumed': {
          turns++
          stats.userTurns++
          try {
            const ev = JSON.parse(line)
            if (ev.event_type !== 'user_inputs_consumed') break // 工具结果里的嵌套事件串：不是真事件
            const sid = ev.session_id || f
            const prev = userTexts.get(sid) || []
            if (Array.isArray(ev.user_texts)) prev.push(...ev.user_texts.filter((t) => typeof t === 'string'))
            userTexts.set(sid, prev)
            sessionOf.set(f, sid)
          } catch {
            /* 损坏行：跳过（不因一行坏数据中断报表） */
          }
          break
        }
        case 'agent_start': {
          stats.runs++
          try {
            const ev = JSON.parse(line)
            if (ev.model) stats.models[ev.model] = (stats.models[ev.model] || 0) + 1
          } catch {
            /* ignore */
          }
          break
        }
        case 'tool_run_start': {
          if (toolNameOf(line) !== 'load_skill') break
          const skill = skillNameOf(line)
          if (!skill) break
          let sid = f
          let ts = ''
          try {
            const ev = JSON.parse(line)
            if (ev.event_type !== 'tool_run_start' || ev.name !== 'load_skill') break
            sid = ev.session_id || f
            ts = ev.timestamp || ''
          } catch {
            /* 用文件名兜底 */
          }
          sessionOf.set(f, sid)
          loads.push({ session: sid, skill, turn: Math.max(1, turns), ts, file: f })
          break
        }
        default:
          break
      }
    }
  }
  return { stats, loads, userTexts }
}

// ── 报表 ──

function pad(s, n) {
  const w = [...String(s)].reduce((acc, ch) => acc + (ch.codePointAt(0) > 0x2e80 ? 2 : 1), 0)
  return String(s) + ' '.repeat(Math.max(0, n - w))
}

function pct(a, b) {
  if (!b) return '—'
  return ((a / b) * 100).toFixed(0) + '%'
}

function buildReport({ dir, discovery, scanned, skills }) {
  // 会话 × 技能 → 加载次数（重复加载 = 产品问题，不是脚本问题）
  const perSkill = new Map()
  const perSessionSkill = new Map()
  for (const l of scanned.loads) {
    const key = l.session + '\u0000' + l.skill
    perSessionSkill.set(key, (perSessionSkill.get(key) || 0) + 1)
    const cur = perSkill.get(l.skill) || { skill: l.skill, loads: 0, sessions: new Set(), firstTurns: [], events: [] }
    cur.loads++
    cur.sessions.add(l.session)
    cur.events.push({ session: l.session, turn: l.turn, ts: l.ts })
    perSkill.set(l.skill, cur)
  }
  for (const v of perSkill.values()) {
    const bySession = new Map()
    for (const e of v.events) {
      const prev = bySession.get(e.session)
      if (prev === undefined || e.turn < prev) bySession.set(e.session, e.turn)
    }
    v.firstTurns = [...bySession.values()].sort((a, b) => a - b)
  }

  // 候选会话（代理分母）：prompt 命中触发词
  const candidate = new Map()
  const candidateStrict = new Map() // 只算「prompt 里出现技能名」的精确信号
  const visibleByName = new Map(skills.map((s) => [s.name, s]))
  for (const [sid, texts] of scanned.userTexts) {
    const blob = texts.join('\n').toLowerCase()
    if (!blob) continue
    for (const s of skills) {
      if (blob.includes(s.name.toLowerCase())) candidateStrict.set(s.name, (candidateStrict.get(s.name) || 0) + 1)
      const terms = s.userTriggers || []
      if (terms.some((t) => blob.includes(t.toLowerCase()))) {
        candidate.set(s.name, (candidate.get(s.name) || 0) + 1)
      }
    }
  }

  const totalSessions = new Set([...scanned.userTexts.keys()]).size
  const rows = []
  // 清单 = 本机可见技能 ∪ 事件里出现过的技能（后者可能已被删掉/改名 —— 报表必须让它可见）
  const names = new Set([...visibleByName.keys(), ...perSkill.keys()])
  for (const name of [...names].sort()) {
    const hit = perSkill.get(name)
    const inst = visibleByName.get(name)
    rows.push({
      skill: name,
      installed: Boolean(inst),
      runes: inst ? inst.runes : null,
      loads: hit ? hit.loads : 0,
      sessions: hit ? hit.sessions.size : 0,
      first_turn_min: hit && hit.firstTurns.length ? Math.min(...hit.firstTurns) : null,
      first_turn_max: hit && hit.firstTurns.length ? Math.max(...hit.firstTurns) : null,
      first_turns: hit ? hit.firstTurns : [],
      trigger_terms: inst ? (inst.userTriggers || []).length : 0,
      candidate_sessions: candidate.get(name) || 0,
      candidate_by_name: candidateStrict.get(name) || 0,
      loaded_over_candidate: candidate.get(name) ? Number(((hit ? hit.sessions.size : 0) / candidate.get(name)).toFixed(3)) : null,
    })
  }

  const used = rows.filter((r) => r.loads > 0)
  const zeroLoad = rows.filter((r) => r.loads === 0 && r.installed)
  const vanished = rows.filter((r) => r.loads > 0 && !r.installed)
  const repeats = [...perSessionSkill.entries()]
    .filter(([, n]) => n > 1)
    .map(([k, n]) => {
      const [session, skill] = k.split('\u0000')
      return { session, skill, loads: n }
    })
    .sort((a, b) => b.loads - a.loads)

  return {
    generated_at: new Date().toISOString(),
    events_dir: dir,
    workspace: discovery.workspace,
    total_sessions: totalSessions,
    event_stats: scanned.stats,
    available: {
      visible: skills.length,
      disabled: discovery.disabled.length,
      shadowed: discovery.shadowed.length,
      parse_errors: discovery.scanErrors.length,
      used_distinct: used.filter((r) => r.installed).length,
    },
    totals: {
      load_skill_calls: scanned.loads.length,
      skills_loaded: used.length,
      sessions_with_any_load: new Set(scanned.loads.map((l) => l.session)).size,
    },
    catalog: skills.map((s) => ({
      name: s.name,
      runes: s.runes,
      bytes: s.bytes,
      layer: s.layer,
      path: s.path,
      version: s.version,
      vendor_version: s.vendorVersion || null,
      requires: s.requires,
    })),
    rows,
    zero_load_installed: zeroLoad.map((r) => r.skill),
    loaded_but_not_installed: vanished.map((r) => r.skill),
    repeat_loads: repeats,
    notes: {
      proxy: '候选会话 = prompt 命中该技能触发词的会话（宽松子串匹配，宁多勿少）。候选集是真实需求的**超集**，所以 loaded/candidate 是命中率的**下界**，不是真值。',
      privacy: '本报表只含聚合数字与技能名；用户 prompt 原文不打印、不落盘、不进 --json。',
      turn: '「首次加载轮次」= 该会话第 N 次用户输入（user_inputs_consumed）时发生的首次加载。',
      no_new_events: '数据完全派生自既有事件（tool_run_start / user_inputs_consumed），未新增事件类型。',
    },
  }
}

function renderCatalog(rep) {
  const out = []
  out.push('模型可见技能清单（走产品注册表层序：platform → ~/.agents/skills → ~/.go-code/skills → 工作区层）')
  out.push(`  工作区 ${rep.workspace}`)
  out.push('')
  out.push(`${pad('技能', 30)}${pad('字符', 6)}${pad('字节', 6)}${pad('来源层', 20)}${pad('version', 9)}来源目录`)
  for (const s of rep.catalog) {
    out.push(
      `${pad(s.name, 30)}${pad(s.runes, 6)}${pad(s.bytes, 6)}${pad(s.layer, 20)}${pad(s.version || '—', 9)}${s.path}` +
        (s.requires && (s.requires.input?.length || s.requires.tools?.length)
          ? `  requires: ${[...(s.requires.input || []), ...(s.requires.tools || [])].join(',')}`
          : '') +
        (s.vendor_version && s.vendor_version !== s.version ? `  ⚠ 本机副本 ${s.version || '无'} < 随包 ${s.vendor_version}（下次启动同步）` : ''),
    )
  }
  out.push('')
  out.push(`共 ${rep.catalog.length} 个可见技能（禁用 ${rep.available.disabled} · 被高层同名覆盖 ${rep.available.shadowed} · 解析失败 ${rep.available.parse_errors}）`)
  for (const l of rep.layers) out.push(`  ${l.exists ? '✓' : '·'} ${l.layer.padEnd(18)} ${l.dir}`)
  return out.join('\n')
}

function render(rep) {
  const out = []
  out.push('技能命中报表（派生自既有事件；未新增事件类型）')
  out.push(`  事件目录  ${rep.events_dir}`)
  out.push(`  工作区    ${rep.workspace}`)
  out.push(
    `  扫描      ${rep.event_stats.files} 个会话文件 · ${rep.event_stats.lines} 行 · ` +
      `${(rep.event_stats.bytes / 1024 / 1024).toFixed(0)} MB · ${rep.event_stats.userTurns} 次用户输入 · ${rep.event_stats.runs} 次 run`,
  )
  out.push(
    `  可用技能  ${rep.available.visible} 个可见（禁用 ${rep.available.disabled} · 被覆盖 ${rep.available.shadowed} · 解析失败 ${rep.available.parse_errors}）` +
      ` → 被用过 ${rep.available.used_distinct} 种`,
  )
  out.push(`  加载总次数 ${rep.totals.load_skill_calls}（涉及 ${rep.totals.sessions_with_any_load}/${rep.total_sessions} 个会话）`)
  out.push('')
  out.push(
    `${pad('技能', 30)}${pad('加载', 6)}${pad('会话', 6)}${pad('首载轮次', 10)}${pad('候选会话', 10)}${pad('loaded/cand', 13)}备注`,
  )
  for (const r of rep.rows) {
    const turns = r.first_turns.length ? (r.first_turn_min === r.first_turn_max ? `${r.first_turn_min}` : `${r.first_turn_min}–${r.first_turn_max}`) : '—'
    const note = !r.installed
      ? '本机已不可见（历史加载）'
      : r.loads === 0
        ? '0 次加载'
        : r.trigger_terms === 0
          ? '无触发词段（候选不可算）'
          : ''
    out.push(
      `${pad(r.skill, 30)}${pad(r.loads, 6)}${pad(r.sessions, 6)}${pad(turns, 10)}${pad(r.candidate_sessions, 10)}${pad(
        r.loaded_over_candidate === null ? '—' : r.loaded_over_candidate.toFixed(2),
        13,
      )}${note}`,
    )
  }
  out.push('')
  out.push('⚠ 候选会话是**代理分母**：宽松匹配触发词，是真实需求的超集 → loaded/candidate 是命中率的**下界**，不是真值。')
  out.push('')
  if (rep.zero_load_installed.length) {
    out.push(`0 次加载的可见技能（${rep.zero_load_installed.length} 个）：${rep.zero_load_installed.join('、')}`)
  }
  if (rep.loaded_but_not_installed.length) {
    out.push(`加载过但本机已不可见（ retire/改名/别的机器）：${rep.loaded_but_not_installed.join('、')}`)
  }
  if (rep.repeat_loads.length) {
    out.push('')
    out.push('同一会话重复加载（模型在同一会话里反复 load_skill 同一技能 = 产品问题）：')
    for (const r of rep.repeat_loads.slice(0, 10)) out.push(`  ${r.skill} × ${r.loads}（会话 ${r.session.slice(0, 12)}…）`)
  } else {
    out.push('同一会话重复加载：无')
  }
  out.push('')
  out.push('隐私：只输出聚合数字与技能名；用户 prompt 原文不打印、不落盘。')
  return out.join('\n')
}

// ── main ──

const argv = process.argv.slice(2)
const asJSON = argv.includes('--json')
const argOf = (flag) => {
  const i = argv.indexOf(flag)
  return i !== -1 && argv[i + 1] ? argv[i + 1] : ''
}

const workspace = path.resolve(argOf('--workspace') || defaultWorkspace())
const dir = path.resolve((argOf('--events-dir') || eventsDirFor(workspace)).replace(/^~(?=\/)/, os.homedir()))
if (!fs.existsSync(dir)) {
  console.error(`事件目录不存在：${dir}\n（--workspace ${workspace}；用 --events-dir 指一个目录）`)
  process.exit(2)
}

const discovery = discoverSkills({ workspace })
// 随包源里的版本（与 ~/.agents/skills 的本机副本对比）：本机副本落后 = 用户还没拿到上一次改动。
const vendorByName = new Map()
try {
  for (const v of repoSkills()) vendorByName.set(v.name, v)
} catch {
  /* 打包态没有仓库目录：跳过版本对比 */
}
const skills = discovery.visible.map((s) => ({
  name: s.name,
  runes: runeCount(s.description),
  bytes: byteCount(s.description),
  layer: s.layer,
  path: s.path,
  version: s.version,
  requires: s.requires,
  vendorVersion: vendorByName.get(s.name) ? vendorByName.get(s.name).version : '',
  userTriggers: userTriggers(s.description).map((t) => t.term),
}))

const catalogOnly = argv.includes('--catalog')
if (catalogOnly) {
  const payload = {
    workspace: discovery.workspace,
    layers: discovery.layers,
    catalog: skills.map(({ name, runes, bytes, layer, path, version, requires, vendorVersion }) => ({ name, runes, bytes, layer, path, version, vendor_version: vendorVersion || null, requires })),
    available: { visible: skills.length, disabled: discovery.disabled.length, shadowed: discovery.shadowed.length, parse_errors: discovery.scanErrors.length },
  }
  console.log(asJSON ? JSON.stringify(payload, null, 2) : renderCatalog(payload))
  process.exit(0)
}
const scanned = scanEvents(dir, skills)
const rep = buildReport({ dir, discovery, scanned, skills })

if (asJSON) console.log(JSON.stringify(rep, null, 2))
else console.log(render(rep))
