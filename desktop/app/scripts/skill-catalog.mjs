// skill-catalog.mjs —— 技能目录发现（**只读**，两个报告脚本共用）。
//
// 为什么不用 `find ~` 猜路径：模型能看到的技能集合由产品自己的注册表决定，
// 这里按 `desktop/bridge/main_helpers.go:buildSkillsRegistry` 的**层顺序**复刻：
//
//	低 → 高（后层同名覆盖前层）：
//	  [platform]  Open Artifact runtime 父目录（env OPEN_ARTIFACT_RUNTIME_DIR 的 SKILL.md 同级）
//	  ~/.agents/skills                       （全局，主路径）
//	  ~/.go-code/skills                      （全局，兼容旧路径）
//	  {workspace}/.agents/skills             （工作区层）
//	  {workspace}/.go-code/skills            （工作区层，兼容旧路径）
//
// 禁用集来自 `{workspace}/.go-code/skills.json` 的 `{"disabled":[names]}`（main_helpers.go:loadSkillsDisabled），
// 禁用技能**不在**模型可见清单里。
//
// 与 Go 侧的唯一差异是 YAML 解析范围：本文件只实现 frontmatter 用到的子集
// （name/version/description/requires，单引号/双引号/块标量/裸标量），
// 解析失败**抛错而不是跳过** —— 静默跳过一个技能，报表就会少算，正是要消灭的失败形态。

import fs from 'node:fs'
import path from 'node:path'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'

/** APP_ROOT = desktop/app（脚本所在目录的父目录）。 */
export const APP_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
/** REPO_ROOT = 仓库根。 */
export const REPO_ROOT = path.resolve(APP_ROOT, '..', '..')

// ── 基础度量：字符数（runes，与 Go 的 utf8.RuneCountInString 同口径）与字节数 ──

export function runeCount(s) {
  // 展开成码点数组：JS 的 .length 是 UTF-16 码元，emoji/CJK 扩展区会算错。
  let n = 0
  for (const _ of s) n++
  return n
}

export function byteCount(s) {
  return Buffer.byteLength(s, 'utf8')
}

export function hasCJK(s) {
  return /[\u3400-\u4dbf\u4e00-\u9fff]/.test(s)
}

// ── frontmatter 解析（YAML 子集，与 skills/skill.go:parseFrontmatter 对齐）──

/** splitFrontmatter 返回 { block, body }；无 frontmatter / 未闭合抛错（= 损坏技能）。 */
export function splitFrontmatter(raw) {
  const text = raw.replace(/^\uFEFF/, '')
  const lines = text.split('\n')
  if (lines[0].trim() !== '---') {
    throw new Error('缺少 frontmatter（首行必须是 ---）')
  }
  let end = -1
  for (let i = 1; i < lines.length; i++) {
    if (lines[i].trim() === '---') {
      end = i
      break
    }
  }
  if (end === -1) throw new Error('frontmatter 未闭合')
  return { block: lines.slice(1, end).join('\n'), body: lines.slice(end + 1).join('\n') }
}

/** parseScalar 解析单个 YAML 标量值（单/双引号、块标量、裸标量）。 */
function parseScalar(lines) {
  const first = lines[0]
  const lead = first.replace(/^[ \t]*/, '')
  const head = lead.trim()

  if (head.startsWith("'")) {
    // 单引号标量：内部 '' = 一个 '；可能跨行（本仓 description 都是单行，但不能假定）。
    let buf = head.slice(1)
    let i = 0
    for (;;) {
      if (endQuoted(buf, "'")) {
        buf = buf.slice(0, -1)
        break
      }
      i++
      if (i >= lines.length) throw new Error('单引号标量未闭合')
      buf += ' ' + lines[i].trim()
    }
    return buf.replace(/''/g, "'").trim()
  }
  if (head.startsWith('"')) {
    let buf = head.slice(1)
    let i = 0
    for (;;) {
      if (endQuoted(buf, '"')) {
        buf = buf.slice(0, -1)
        break
      }
      i++
      if (i >= lines.length) throw new Error('双引号标量未闭合')
      buf += '\n' + lines[i].trim()
    }
    try {
      return JSON.parse('"' + buf + '"').trim()
    } catch {
      return buf.replace(/\\"/g, '"').trim()
    }
  }
  if (head.startsWith('|') || head.startsWith('>')) {
    const fold = head.startsWith('>')
    const chomp = /-/.test(head.slice(1)) ? 'strip' : /\+/.test(head.slice(1)) ? 'keep' : 'clip'
    const body = []
    let indent = -1
    for (let i = 1; i < lines.length; i++) {
      const line = lines[i]
      if (line.trim() === '') {
        body.push('')
        continue
      }
      const cur = line.length - line.replace(/^[ \t]*/, '').length
      if (indent === -1) indent = cur
      if (cur < indent) break
      body.push(line.slice(indent))
    }
    let out = body.join(fold ? ' ' : '\n')
    if (fold) out = out.replace(/[ \t]*\n[ \t]*/g, ' ').replace(/\s+/g, ' ')
    if (chomp === 'strip') out = out.replace(/\n+$/, '')
    else if (chomp === 'clip') out = out.replace(/\n+$/, '\n').trim()
    return out.trim()
  }
  // 裸标量：本行 + 后续缩进行折叠（YAML 多行 plain scalar）。
  let buf = head
  for (let i = 1; i < lines.length; i++) {
    if (lines[i].trim() === '') break
    buf += ' ' + lines[i].trim()
  }
  return buf.replace(/\s+/g, ' ').trim()
}

/** endQuoted 值是否在最后一个字符处以未转义的引号收尾。 */
function endQuoted(s, quote) {
  if (!s.endsWith(quote)) return false
  if (quote !== "'") {
    // 双引号：'\"' 是转义，不是收尾。
    let backslashes = 0
    for (let i = s.length - 2; i >= 0 && s[i] === '\\'; i--) backslashes++
    return backslashes % 2 === 0
  }
  // 单引号：'' 是转义，收尾引号不能是成对的那一半。
  return !s.endsWith("''") || endQuoted(s.slice(0, -2), "'") === false
}

/** parseFrontmatterBlock 把 key: value 段解析成 map（只处理顶层标量 + 一层嵌套 map）。 */
export function parseFrontmatterBlock(block) {
  const rawLines = block.split('\n')
  const meta = {}
  let i = 0
  while (i < rawLines.length) {
    const line = rawLines[i]
    if (line.trim() === '' || line.trim().startsWith('#')) {
      i++
      continue
    }
    if (/^[ \t]/.test(line)) {
      i++ // 顶层之外的缩进行由预算收集器负责
      continue
    }
    const m = line.match(/^([A-Za-z0-9_.-]+):(.*)$/)
    if (!m) {
      i++
      continue
    }
    const key = m[1]
    const rest = m[2]
    // 收集属于这个键的行（后续缩进行 + 块标量续行）。
    const valueLines = [rest]
    let j = i + 1
    while (j < rawLines.length) {
      const next = rawLines[j]
      if (next.trim() === '') {
        valueLines.push(next)
        j++
        continue
      }
      if (!/^[ \t]/.test(next)) break
      valueLines.push(next)
      j++
    }
    const merged = valueLines.join('\n')
    if (rest.trim() === '') {
      // 嵌套映射（requires:）或空值
      const nested = parseNested(merged)
      meta[key] = Object.keys(nested).length ? nested : ''
    } else if (rest.trim().startsWith('|') || rest.trim().startsWith('>')) {
      meta[key] = parseScalar(valueLines)
    } else if (rest.trim().startsWith("'") || rest.trim().startsWith('"')) {
      meta[key] = parseScalar(valueLines)
    } else {
      meta[key] = parseScalar([rest])
    }
    i = j
  }
  return meta
}

/** parseNested 解析一层嵌套映射（requires: {input: [image], tools: [a,b]}）。 */
function parseNested(text) {
  const out = {}
  for (const line of text.split('\n')) {
    const m = line.match(/^[ \t]+([A-Za-z0-9_.-]+):\s*(.*)$/)
    if (!m) continue
    out[m[1]] = parseListValue(m[2])
  }
  return out
}

/** parseListValue `[a, b]` / `a b` / `a` → string[]。 */
function parseListValue(v) {
  const s = v.trim()
  if (!s) return []
  if (s.startsWith('[')) {
    return s
      .replace(/^\[|\]$/g, '')
      .split(',')
      .map((x) => x.trim().replace(/^['"]|['"]$/g, ''))
      .filter(Boolean)
  }
  return s.split(/\s+/).filter(Boolean)
}

/** readSkill 解析一个 SKILL.md，返回 { name, description, version, requires, path }。 */
export function readSkill(file) {
  const meta = parseFrontmatterBlock(splitFrontmatter(fs.readFileSync(file, 'utf8')).block)
  const name = typeof meta.name === 'string' ? meta.name.trim() : ''
  const description = typeof meta.description === 'string' ? meta.description.trim() : ''
  if (!name) throw new Error(`${file}: 缺 name`)
  if (!description) throw new Error(`${file}: 缺 description`)
  const req = meta.requires && typeof meta.requires === 'object' ? meta.requires : {}
  return {
    name,
    description,
    version: typeof meta.version === 'string' ? meta.version.trim() : '',
    requires: { input: req.input || [], tools: req.tools || [] },
    path: file,
  }
}

// ── 仓库内（随包）技能源目录 ──
//
// 只有这些目录里的 SKILL.md 会进 git、会被 built 进安装包，所以 linter 只 lint 它们；
// 用户主目录的技能是**本机状态**（可能随时改/删），不能进 CI 断言。

export const VENDOR_SKILL_SETS = [
  { set: 'visual-skills', dir: path.join(REPO_ROOT, 'desktop', 'vendor', 'visual-skills') },
  { set: 'create-mode-skills', dir: path.join(REPO_ROOT, 'desktop', 'vendor', 'create-mode-skills') },
]

/** listSubdirs 目录下的技能子目录（跟随符号链接，与 skills/registry.go 同语义）。 */
function listSubdirs(dir) {
  let entries
  try {
    entries = fs.readdirSync(dir, { withFileTypes: true })
  } catch {
    return []
  }
  const out = []
  for (const e of entries) {
    const p = path.join(dir, e.name)
    try {
      if (!fs.statSync(p).isDirectory()) continue // 跟随 symlink
    } catch {
      continue // 断链
    }
    out.push(p)
  }
  return out.sort()
}

/** repoSkills 仓库内全部随包技能（带集合标签），解析失败直接抛错。 */
export function repoSkills() {
  const out = []
  for (const { set, dir } of VENDOR_SKILL_SETS) {
    for (const sub of listSubdirs(dir)) {
      const file = path.join(sub, 'SKILL.md')
      if (!fs.existsSync(file)) continue
      out.push({ ...readSkill(file), set })
    }
  }
  return out
}

// ── 运行时可见技能（复刻 buildSkillsRegistry 的层顺序）──

/** defaultWorkspace 主工作区：优先 env，其次 git 的 common dir 父目录（worktree 也能回到主仓库）。 */
export function defaultWorkspace() {
  if (process.env.HAI_WORKSPACE) return path.resolve(process.env.HAI_WORKSPACE)
  try {
    const common = execFileSync('git', ['-C', REPO_ROOT, 'rev-parse', '--path-format=absolute', '--git-common-dir'], {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim()
    if (common) return path.dirname(common)
  } catch {
    /* 非 git 环境：退回仓库根 */
  }
  return REPO_ROOT
}

/** platformSkillLayer 复刻 main_helpers.go:platformSkillLayer（runtime 里的 SKILL.md 父目录）。 */
function platformSkillLayer() {
  const runtime = (process.env.OPEN_ARTIFACT_RUNTIME_DIR || '').trim()
  if (!runtime) return ''
  try {
    if (!fs.statSync(path.join(runtime, 'SKILL.md')).isFile()) return ''
  } catch {
    return ''
  }
  return path.dirname(runtime)
}

/** registryLayers 返回按优先级从低到高的层（与 Go 侧同序）。 */
export function registryLayers({ workspace, home = process.env.HOME || process.env.USERPROFILE || '' } = {}) {
  const layers = []
  const platform = platformSkillLayer()
  if (platform) layers.push({ layer: 'platform-runtime', dir: platform })
  layers.push({ layer: 'global-agents', dir: path.join(home, '.agents', 'skills') })
  layers.push({ layer: 'global-go-code', dir: path.join(home, '.go-code', 'skills') })
  layers.push({ layer: 'workspace-agents', dir: path.join(workspace, '.agents', 'skills') })
  layers.push({ layer: 'workspace-go-code', dir: path.join(workspace, '.go-code', 'skills') })
  return layers
}

/** disabledSkills 读 {workspace}/.go-code/skills.json 的 disabled 列表。 */
export function disabledSkills(workspace) {
  try {
    const raw = JSON.parse(fs.readFileSync(path.join(workspace, '.go-code', 'skills.json'), 'utf8'))
    return Array.isArray(raw.disabled) ? raw.disabled.map(String) : []
  } catch {
    return []
  }
}

/**
 * discoverSkills 走真实层顺序合并：同名技能后层覆盖前层（skills/registry.go:NewLayeredRegistry）。
 * 返回 { visible, shadowed, disabled, workspace, layers }：
 *  - visible  模型可见集合（已剔除禁用），每项带 layer 与 path；
 *  - shadowed 被高层同名覆盖的副本（排查「我改了技能为什么没生效」用）。
 */
export function discoverSkills({ workspace = defaultWorkspace(), home } = {}) {
  const layers = registryLayers({ workspace, home })
  const byName = new Map()
  const shadowed = []
  const scanErrors = []
  for (const { layer, dir } of layers) {
    for (const sub of listSubdirs(dir)) {
      const file = path.join(sub, 'SKILL.md')
      if (!fs.existsSync(file)) continue // 没有 SKILL.md 的目录不是技能
      let skill
      try {
        skill = readSkill(file)
      } catch (e) {
        // 损坏技能在 Go 侧被跳过；报表必须让它可见（否则「技能为什么不见了」无从排查）。
        scanErrors.push({ layer, path: file, error: String(e.message || e) })
        continue
      }
      const prev = byName.get(skill.name)
      if (prev) shadowed.push(prev)
      byName.set(skill.name, { ...skill, layer })
    }
  }
  const disabled = new Set(disabledSkills(workspace))
  const all = [...byName.values()].sort((a, b) => a.name.localeCompare(b.name))
  return {
    workspace,
    layers: layers.map((l) => ({ ...l, exists: fs.existsSync(l.dir) })),
    visible: all.filter((s) => !disabled.has(s.name)),
    disabled: all.filter((s) => disabled.has(s.name)).map((s) => s.name),
    shadowed,
    scanErrors,
  }
}

// ── 触发词 ──
/**
 * triggerTerms 从 description 里抽「用户会说」的触发词，两个来源（并集、去重）：
 *  1. `Triggers:` 段（本仓三段式写法：意图 → 简介 → Triggers，逗号分隔）；
 *  2. **结尾括号里的列举**（create-mode 的写法：`… (插件、面板、右栏、看板…)`）。
 *     只认结尾的括号：句中括号常是产出构件说明（visual-ui 的 `(verdict, sections, …)`），
 *     把它当触发词会虚增候选面。
 *
 * 不做词形归一（"reports" ≠ "report"）：宁可少算，也不把内部黑话凑成触发词。
 */
export function triggerTerms(description) {
  const out = []
  const seen = new Set()
  const push = (t) => {
    const term = t.trim().replace(/^[.。;；]+|[.。;；:：]+$/g, '').trim()
    if (!term || term.length > 40) return
    const key = term.toLowerCase()
    if (seen.has(key)) return
    seen.add(key)
    out.push(term)
  }

  const idx = description.search(/Triggers\s*[:：]/i)
  if (idx !== -1) {
    const tail = description.slice(idx).replace(/^Triggers\s*[:：]/i, '')
    const stop = tail.search(/\.\s|。/) // Triggers 段通常是最后一句
    const body = stop === -1 ? tail : tail.slice(0, stop)
    for (const t of body.split(/[,，、;；]/)) push(t)
  }

  const trailing = description.match(/\(([^()]*)\)\s*[.。]?\s*$/)
  if (trailing) {
    const items = trailing[1].split(/[,，、;；]/).map((t) => t.trim()).filter(Boolean)
    // 单个括号项是交叉引用（如 "(visual-review)"），不是触发词列举 —— 只认 ≥2 项的列举。
    if (items.length >= 2) for (const t of items) push(t)
  }
  return out
}
// 实现黑话：这些词出现在 description 里对「用户会怎么说」没有帮助。
// 只列实现层名词（渲染/协议/构建），**不列** plugin / surface / 面板 —— 那是用户语言。
export const JARGON = new Set([
  'html', 'css', 'js', 'jsx', 'tsx', 'dom', 'iframe', 'json', 'yaml', 'sql', 'mcp', 'api',
  'sdk', 'cli', 'runtime', 'frontmatter', 'schema', 'manifest', 'token', 'tokens', 'llm',
  'prompt', 'render', 'rendering', 'sandbox', 'sandboxed', 'regex', 'glob',
])

// 中英同义概念表：中文技能与英文技能字面永远 0 重叠，不归并的话「抢活/候选」都看不见。
// 只收本仓/本机实际出现过的概念词，宁缺毋滥（新词加进来时能说清为什么）。
export const CONCEPTS = [
  ['review', ['review', 'reviews', 'audit', 'critique', '审查', '评审', '复核', '评审意见']],
  ['summary', ['summary', 'summarize', 'summarise', 'brief', 'recap', '总结', '汇报', '小结']],
  ['report', ['report', 'reports', '报告', '汇报材料']],
  ['chart', ['chart', 'charts', 'plot', 'graph', 'diagram', 'visualization', '图表', '图示', '可视化']],
  ['architecture', ['architecture', 'system design', '架构', '架构图', '系统结构']],
  ['flow', ['flowchart', 'request flow', 'sequence', '流程图', '时序图', '调用链', '流程']],
  ['datamodel', ['entity relationship', 'erd', 'er图', 'schema', '数据模型', '实体关系']],
  ['design', ['design', 'mockup', 'ui', 'layout', '设计', '界面', '布局']],
  ['a11y', ['accessibility', 'a11y', 'contrast', 'contrast ratio', '无障碍', '对比度']],
  ['plugin', ['plugin', 'plugins', 'extension', '插件', '扩展']],
  ['panel', ['panel', 'surface', 'right panel', '右栏', '面板']],
  ['board', ['board', 'whiteboard', 'kanban', '看板', '白板']],
  ['video', ['video', 'motion', 'animation', '视频', '动画']],
]

/** canonicalConcept 把触发词归一到一个概念（中英同义合并）；不认识的词原样返回。 */
export function canonicalConcept(term) {
  const t = term.toLowerCase().replace(/[\s_-]+/g, ' ').trim()
  for (const [concept, aliases] of CONCEPTS) {
    if (aliases.some((a) => a.toLowerCase() === t)) return concept
  }
  return t
}

/**
 * userTriggers 「用户真会说」的触发词：非实现黑话、长度合理、按概念去重。
 * 返回 [{ concept, term }]。linter 与命中报表共用这一份口径。
 */
export function userTriggers(description) {
  const seen = new Map()
  for (const raw of triggerTerms(description)) {
    const norm = raw.toLowerCase().trim()
    if (JARGON.has(norm)) continue
    if (/[\u3400-\u4dbf\u4e00-\u9fff]/.test(norm) ? runeCount(norm) < 2 : norm.length < 3) continue
    const concept = canonicalConcept(norm)
    if (!seen.has(concept)) seen.set(concept, raw)
  }
  return [...seen.entries()].map(([concept, term]) => ({ concept, term }))
}
