#!/usr/bin/env node
// test-skill-descriptions.mjs —— 技能 description 的**可进 CI 的棘轮**（只读 lint，不改技能）。
//
// 为什么 lint description：「技能不触发」的唯一线索就是系统提示词里的这一行
//   - <name>: <description>
// （agents/prompt/skill.go:SkillManifestHeader + agents/agent_loop.go:buildSkillManifest）。
// 正文再怎么写得好，模型没读到就没用；所以 description 的质量必须能被断言、能被 diff。
//
// 断言（红 = 退出码 1）：
//   1. 长度：80–300 runes。上限不是自定的 —— `desktop/bridge/surface_skill_content_test.go:50`
//      对本仓随包技能断言 `80–300`，`docs/creator-mode-v0.1/11-skill-spec.md §2` 把它写成项目规范
//      （Anthropic 标准上限 1024 只是外部兜底，不是本项目口径）。
//      下限同理：只注入一句时，太短等于没说什么（visual_skill_content_test.go:visualSkillMinDescriptionLen=80）。
//   2. 触发词：≥3 个「用户真会说」的词（Triggers: 段 + 结尾括号列举），且不能用实现黑话充数。
//   3. 相邻歧义：两两算 description 的 token Jaccard，> 0.35 判「这两个技能会互相抢活」。
//      Jaccard 定义见 jaccard()；阈值理由见 JACCARD_MAX。
//   4. 结构性（**只报不红**，先做可见项）：缺「什么时候不要用」、缺中文触发词、缺 version、缺意图句。
//   5. 黄金基线：`testdata/skills/description-baseline.json` 收录当前全部描述与度量。
//      任何文字改动都会在 `git diff` 里出现 —— 改描述就是改基线，必须显式提交这次改动。
//
// 用法：
//   node scripts/test-skill-descriptions.mjs            # 人类可读
//   node scripts/test-skill-descriptions.mjs --json     # 机器输出
//   node scripts/test-skill-descriptions.mjs --update   # 重写黄金基线（改描述后跑一次）
//   node scripts/test-skill-descriptions.mjs --sorted   # 只打印「最差排序」（修 description 时用）
//
// 只 lint **仓库内随包技能**（desktop/vendor/*/*/SKILL.md）：用户主目录的技能是本机状态，
// 每台机器不同，进 CI 会随机红。

import fs from 'node:fs'
import path from 'node:path'
import crypto from 'node:crypto'
import { REPO_ROOT, repoSkills, runeCount, byteCount, triggerTerms, userTriggers, canonicalConcept } from './skill-catalog.mjs'

// ── 阈值（全部在这里改，调用点不重复定义） ──

const MIN_RUNES = 80 // 与 visualSkillMinDescriptionLen 一致
const MAX_RUNES = 300 // 与 surface_skill_content_test.go 的 80–300 一致
const MIN_USER_TRIGGERS = 3

// JACCARD_MAX：描述词汇重合 > 1/3 时，两条 description 基本是同一件事的两种说法。
// 为什么是 0.35：
//   - 实测本机 remotion-create("Create a new Remotion video") / remotion-studio("Preview a
//     Remotion video") = 0.40 —— 这两条读起来确实是同一个任务的「做」与「看」，人工判定就是
//     该合并/该互相引用的关系，说明 0.35 附近正好是「人也会认成同族」的边界；
//   - 短描述（10 个 token 量级）即使只共享 family 名（remotion）也只有 0.2，不会被误报；
//   - 本仓三条随包技能当前最大 0.016，阈值离现状很远 = 它是给**以后新增技能**用的棘轮，
//     不是给现有描述扣分。数值本身进基线，人工调阈值也可见。
const JACCARD_MAX = 0.35

// 共享**触发词概念** ≥2 也判「抢活」：两条 description 争同一批用户说法时，模型选哪个都是猜。
const CONTESTED_TRIGGER_MAX = 2

const SKIP_TOKENS = new Set(
  (
    'the a an and or of to in on for with is are be as it its this that when use uses user users ' +
    'wants want not by from at into your you can if then than more most less they them their will ' +
    'should would could also just like such very only both either any all each other same'
  ).split(' '),
)

const NOT_FOR_RE = /(not for|don'?t use|do not use|skip (?:when|if|for)|avoid when|不要用|别用|不适用|不用于|避免在)/i
const INTENT_RE = /(use when|use this when|use for|used when|适用于|当你|当用户)/i

// ── token / 度量 ──

/** tokens 描述分词：拉丁词（≥3，去停用词）+ 中文二元组（中文没有空格，bigram 是最接近的粒度）。 */
function tokens(text) {
  const out = new Set()
  for (const w of text.toLowerCase().match(/[a-z][a-z0-9-]{2,}/g) || []) {
    if (!SKIP_TOKENS.has(w)) out.add(w)
  }
  for (const run of text.match(/[\u3400-\u4dbf\u4e00-\u9fff]+/g) || []) {
    for (let i = 0; i + 1 < run.length; i++) out.add(run.slice(i, i + 2))
  }
  return out
}

/** jaccard 两个 token 集合的交并比：|A∩B| / |A∪B|。 */
function jaccard(a, b) {
  const inter = [...a].filter((t) => b.has(t)).length
  const union = new Set([...a, ...b]).size
  return union === 0 ? 0 : inter / union
}

// ── 单技能检查 ──

function lintSkill(skill) {
  const reds = []
  const warns = []
  const d = skill.description
  const runes = runeCount(d)
  const bytes = byteCount(d)
  const triggers = triggerTerms(d)
  const users = userTriggers(d)

  if (runes < MIN_RUNES) {
    reds.push({ rule: 'length', msg: `description ${runes} 字 < ${MIN_RUNES}（只注入这一句，太短模型判断不了何时用）` })
  }
  if (runes > MAX_RUNES) {
    reds.push({
      rule: 'length',
      msg: `description ${runes} 字 > ${MAX_RUNES}（既有上限：surface_skill_content_test.go 的 80–300；超出 ${runes - MAX_RUNES} 字）`,
    })
  }
  if (users.length < MIN_USER_TRIGGERS) {
    reds.push({
      rule: 'triggers',
      msg: `「用户真会说」的触发词只有 ${users.length} 个（< ${MIN_USER_TRIGGERS}）` +
        (triggers.length ? `：${triggers.join('、')}` : '：没有 Triggers: 段，也没有结尾括号列举'),
    })
  }
  if (!INTENT_RE.test(d)) {
    warns.push({ rule: 'intent', msg: '缺意图句（"Use when …" / 「当…时」）—— 只有形状清单时模型按词面匹配，换个说法就漏' })
  }
  if (!NOT_FOR_RE.test(d)) {
    warns.push({ rule: 'not-for', msg: '缺「什么时候不要用」（not for / 不要用 …）—— 相邻技能抢活时模型没有反向线索' })
  }
  if (users.length > 0 && !users.some((u) => /[\u3400-\u4dbf\u4e00-\u9fff]/.test(u.term))) {
    warns.push({ rule: 'zh-triggers', msg: '触发词全英文 —— 中文提问（本产品主场景）匹配不上' })
  }
  if (!skill.version) {
    warns.push({ rule: 'version', msg: '缺 frontmatter version —— 随包技能按 version 决定是否覆盖已装用户，缺了内容更新永远到不了用户' })
  }
  if (runes >= 120 && !/[.!?。！？]/.test(d)) {
    warns.push({ rule: 'readability', msg: '长描述没有一个句末标点 —— 一整串枚举读不出重点' })
  }

  return {
    name: skill.name,
    set: skill.set,
    path: path.relative(REPO_ROOT, skill.path),
    version: skill.version || '',
    description: d,
    runes,
    bytes,
    sha256: crypto.createHash('sha256').update(d).digest('hex'),
    triggers,
    user_triggers: users.map((u) => u.term),
    reds,
    warns,
  }
}

// ── 两两歧义 ──

function lintPairs(linted) {
  const pairs = []
  for (let i = 0; i < linted.length; i++) {
    for (let j = i + 1; j < linted.length; j++) {
      const a = linted[i]
      const b = linted[j]
      const ta = tokens(a.description)
      const tb = tokens(b.description)
      const jac = jaccard(ta, tb)
      const ca = new Set(a.triggers.map(canonicalConcept))
      const cb = new Set(b.triggers.map(canonicalConcept))
      const contested = [...ca].filter((c) => cb.has(c))
      const reds = []
      if (jac > JACCARD_MAX) {
        reds.push({ rule: 'ambiguity', msg: `token Jaccard ${jac.toFixed(3)} > ${JACCARD_MAX} —— 词汇重合超过三分之一，两个技能会互相抢活` })
      }
      if (contested.length >= CONTESTED_TRIGGER_MAX) {
        reds.push({ rule: 'ambiguity', msg: `争同一批触发词（${contested.join('、')}）—— 模型选哪个都是猜` })
      }
      pairs.push({
        a: a.name,
        b: b.name,
        jaccard: Number(jac.toFixed(4)),
        contested_triggers: contested.sort(),
        reds,
      })
    }
  }
  return pairs
}

// ── 基线 ──

const BASELINE_PATH = path.join(REPO_ROOT, 'desktop', 'app', 'testdata', 'skills', 'description-baseline.json')

function buildBaseline(linted, pairs) {
  return {
    version: 1,
    generated_by: 'node scripts/test-skill-descriptions.mjs --update',
    why: '黄金基线：技能 description 的任何变化都必须出现在 git diff 里（描述 = 触发面，改它等于改行为）',
    limits: { min_runes: MIN_RUNES, max_runes: MAX_RUNES, jaccard_max: JACCARD_MAX, min_user_triggers: MIN_USER_TRIGGERS },
    skills: linted
      .map((s) => ({
        name: s.name,
        set: s.set,
        path: s.path,
        version: s.version,
        runes: s.runes,
        bytes: s.bytes,
        sha256: s.sha256,
        description: s.description,
        triggers: s.triggers,
        user_triggers: s.user_triggers,
      }))
      .sort((a, b) => a.name.localeCompare(b.name)),
    pairs: pairs
      .map((p) => ({ a: p.a, b: p.b, jaccard: p.jaccard, contested_triggers: p.contested_triggers }))
      .sort((x, y) => (x.a + x.b).localeCompare(y.a + y.b)),
  }
}

function readBaseline() {
  try {
    return JSON.parse(fs.readFileSync(BASELINE_PATH, 'utf8'))
  } catch {
    return null
  }
}

/** diffBaseline 返回人可读的基线漂移说明（空数组 = 一致）。 */
function diffBaseline(prev, next) {
  const out = []
  if (!prev) return [`基线文件不存在：${path.relative(REPO_ROOT, BASELINE_PATH)}`]
  const prevSkills = new Map((prev.skills || []).map((s) => [s.name, s]))
  const nextSkills = new Map((next.skills || []).map((s) => [s.name, s]))
  for (const [name, s] of nextSkills) {
    const p = prevSkills.get(name)
    if (!p) {
      out.push(`新增技能 ${name}（${s.path}）`)
      continue
    }
    if (p.sha256 !== s.sha256) {
      out.push(`description 变了：${name}（${p.runes} → ${s.runes} 字）`)
    } else if (p.version !== s.version) {
      out.push(`version 变了：${name}（${p.version} → ${s.version}，描述未变）`)
    }
    prevSkills.delete(name)
  }
  for (const name of prevSkills.keys()) out.push(`技能消失：${name}`)
  const prevPairs = new Map((prev.pairs || []).map((p) => [p.a + '|' + p.b, p]))
  for (const p of next.pairs || []) {
    const q = prevPairs.get(p.a + '|' + p.b)
    if (!q) {
      out.push(`新增技能对：${p.a} / ${p.b}（Jaccard ${p.jaccard}）`)
    } else if (q.jaccard !== p.jaccard) {
      out.push(`Jaccard 变了：${p.a} / ${p.b}（${q.jaccard} → ${p.jaccard}）`)
    } else if (JSON.stringify(q.contested_triggers) !== JSON.stringify(p.contested_triggers)) {
      out.push(`争用触发词变了：${p.a} / ${p.b}`)
    }
    prevPairs.delete(p.a + '|' + p.b)
  }
  for (const p of prevPairs.values()) out.push(`技能对消失：${p.a} / ${p.b}`)
  if (JSON.stringify(prev.limits) !== JSON.stringify(next.limits)) out.push('阈值变了（limits 段）')
  return out
}

// ── 输出 ──

function pad(s, n) {
  const w = [...String(s)].reduce((acc, ch) => acc + (ch.codePointAt(0) > 0x2e80 ? 2 : 1), 0)
  return String(s) + ' '.repeat(Math.max(0, n - w))
}

function score(s) {
  const overflow = Math.max(0, s.runes - MAX_RUNES)
  return s.reds.length * 100 + s.warns.length * 10 + overflow / 10
}

function report(linted, pairs, drift, opts) {
  const lines = []
  lines.push('技能 description linter（仓库内随包技能）')
  lines.push(`  上限：${MIN_RUNES}–${MAX_RUNES} runes（源：desktop/bridge/surface_skill_content_test.go:50 · docs/creator-mode-v0.1/11-skill-spec.md §2）`)
  lines.push(`  歧义：token Jaccard > ${JACCARD_MAX} 判抢活；争用触发词概念 ≥ ${CONTESTED_TRIGGER_MAX} 个也判抢活`)
  lines.push('')
  lines.push(`${pad('技能', 20)}${pad('set', 22)}${pad('runes', 8)}${pad('bytes', 8)}${pad('触发词', 8)}${pad('用户触发词', 12)}状态`)
  for (const s of linted) {
    const status = s.reds.length ? `红 ${s.reds.length}` : s.warns.length ? `黄 ${s.warns.length}` : '绿'
    lines.push(
      `${pad(s.name, 20)}${pad(s.set, 22)}${pad(s.runes, 8)}${pad(s.bytes, 8)}${pad(s.triggers.length, 8)}${pad(s.user_triggers.length, 12)}${status}`,
    )
  }
  const ranking = ['最差排序（修 description 的优先级；红×100 + 黄×10 + 超长/10）：']
  for (const s of [...linted].sort((a, b) => score(b) - score(a))) {
    const reds = s.reds.map((r) => `${r.rule}: ${r.msg}`)
    const warns = s.warns.map((w) => `${w.rule}: ${w.msg}`)
    ranking.push(`  ${pad(s.name, 20)}${score(s).toFixed(1)}`)
    for (const r of reds) ranking.push(`      ✗ ${r}`)
    for (const w of warns) ranking.push(`      ! ${w}`)
  }
  if (opts && opts.sortedOnly) return ranking.join('\n')
  lines.push('')
  lines.push(...ranking)
  if (pairs.length) {
    lines.push('')
    lines.push('相邻歧义（两两）：')
    for (const p of pairs) {
      const flag = p.reds.length ? `✗ ${p.reds.map((r) => r.msg).join('；')}` : 'ok'
      const shared = p.contested_triggers.length ? ` 争用：[${p.contested_triggers.join(', ')}]` : ''
      lines.push(`  ${p.a} / ${p.b}: Jaccard ${p.jaccard.toFixed(4)} ${flag}${shared}`)
    }
  }
  lines.push('')
  lines.push(`黄金基线：${path.relative(REPO_ROOT, BASELINE_PATH)}`)
  if (drift.length) {
    for (const d of drift) lines.push(`  ✗ ${d}`)
    lines.push(`  改描述是预期内的行为变化：确认后跑 \`npm run test:skill-descriptions -- --update\` 并把基线一起提交。`)
  } else {
    lines.push('  ✓ 与基线一致')
  }
  return lines.join('\n')
}

// ── main ──

const argv = process.argv.slice(2)
const asJSON = argv.includes('--json')
const update = argv.includes('--update')
const sortedOnly = argv.includes('--sorted')

const skills = repoSkills()
if (skills.length === 0) {
  console.error('没有找到仓库内技能（desktop/vendor/*/*/SKILL.md）—— 路径规则变了？')
  process.exit(2)
}

const linted = skills.map(lintSkill)
const pairs = lintPairs(linted)
const baseline = buildBaseline(linted, pairs)
const prev = readBaseline()
const drift = diffBaseline(prev, baseline)

const hardFail = linted.some((s) => s.reds.length) || pairs.some((p) => p.reds.length)

if (update) {
  fs.mkdirSync(path.dirname(BASELINE_PATH), { recursive: true })
  fs.writeFileSync(BASELINE_PATH, JSON.stringify(baseline, null, 2) + '\n')
  console.log(`已写入黄金基线：${path.relative(REPO_ROOT, BASELINE_PATH)}（${baseline.skills.length} 个技能 / ${baseline.pairs.length} 对）`)
}

// --update 只重写基线，不掩盖 lint 红：规则该红还是红（否则「更新基线」就成了绕过检查）。
const driftBlocks = !update && drift.length > 0
const failed = hardFail || driftBlocks

if (asJSON) {
  console.log(
    JSON.stringify(
      {
        ok: !failed,
        limits: baseline.limits,
        skills: linted,
        pairs,
        baseline: { path: path.relative(REPO_ROOT, BASELINE_PATH), updated: update, drift: update ? [] : drift },
      },
      null,
      2,
    ),
  )
} else if (!update) {
  console.log(sortedOnly ? report(linted, pairs, [], { sortedOnly }) : report(linted, pairs, drift))
}

if (!asJSON && failed) {
  const reds = linted.reduce((n, s) => n + s.reds.length, 0) + pairs.reduce((n, p) => n + p.reds.length, 0)
  console.error(`\n失败：${reds} 条红检查${driftBlocks ? `，基线漂移 ${drift.length} 处` : ''}。`)
}
process.exit(failed ? 1 : 0)
