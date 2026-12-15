// server.mjs —— 兴趣卡运营台（interest-ops）插件的数据与动作服务。
//
// 为什么是「带服务的网页插件」而不是 ESM 面板：
//   面板插件只有 host.command 一条通道（D11 之后没有读文件/起进程的能力），而这份看板
//   要跑 interest-card-cli（子进程）并把每天的运营数据落盘做长周期对比。web.start 拉起的
//   子进程本来就是用户态程序，正好能只读地跑 CLI、只写自己的快照目录。
//   manifest 里不声明任何宿主命令 = 最小能力面（本插件不需要 agent）。
//
// 数据口径（别把估算说成事实）：
//   · 所有数字只有一个来源：`interest-card-cli <cmd> --json`。本文件不推测、不补零；
//     CLI 说没有（空卡/未上线/在审）就如实渲染成空状态。
//   · `data metrics` 的字段名以 CLI 为准；`normalizeMetrics()` 只是把数组从几种可能的
//     外壳（data.metrics / data.items / data.list）里取出来，取不到就报错而不是猜。
//   · 环比 contrast 只表示涨跌，不表示好坏：2秒跳过率、不感兴趣率上涨是变差，
//     由 METRIC_META.riseIsGood 决定箭头颜色，不在前端硬编码。
//   · 上一时段几乎没数时 contrast 会大到几千万个百分点：|x| > 10 时按「无法比较」渲染。
//
// 安全边界：只监听 127.0.0.1；静态文件白名单在 public/ 下；写操作（送审 / 撤回 / 拉取）
//   都要前端显式二次确认，服务端再校验一次动作名，不做通配转发。

import http from 'node:http'
import fs from 'node:fs'
import fsp from 'node:fs/promises'
import os from 'node:os'
import path from 'node:path'
import { execFile } from 'node:child_process'
import { fileURLToPath } from 'node:url'

const HERE = path.dirname(fileURLToPath(import.meta.url))
const PUBLIC_DIR = path.join(HERE, 'public')
export const DEFAULT_PORT = 5403

// ── 路径 ────────────────────────────────────────────────────────────────────

export function goCodeDir() {
  if (process.env.HAI_GO_CODE_DIR) return process.env.HAI_GO_CODE_DIR
  if (process.env.HAI_DATA_DIR) return path.join(process.env.HAI_DATA_DIR, '.go-code')
  return path.join(os.homedir(), '.go-code')
}

/** 插件自己的落盘目录：只放运营快照，删掉可重建。 */
export function storeDir() {
  return process.env.INTEREST_OPS_DIR || path.join(goCodeDir(), 'interest-card-ops')
}

// ── CLI 定位 ────────────────────────────────────────────────────────────────
//
// 宿主用 `spawn(..., { shell: false })` 拉起这个服务，环境是「最小环境 + start.env」，
// GUI 启动时 PATH 里通常没有 /opt/homebrew/bin。所以这里按绝对路径逐个探测，
// 不依赖 PATH；都找不到再退回 `npx @open-dy/interest-card-cli@beta`（慢但能跑）。

const CLI_CANDIDATES = () => [
  process.env.INTEREST_CARD_CLI,
  path.join(os.homedir(), '.interest-card-cli', 'bin', 'interest-card-cli'),
  path.join(os.homedir(), '.local', 'bin', 'interest-card-cli'),
  path.join(os.homedir(), '.npm-global', 'bin', 'interest-card-cli'),
  '/opt/homebrew/bin/interest-card-cli',
  '/usr/local/bin/interest-card-cli',
  '/usr/bin/interest-card-cli',
].filter(Boolean)

let cachedCli = null

export function resolveCli() {
  if (cachedCli !== null) return cachedCli
  for (const p of CLI_CANDIDATES()) {
    try {
      fs.accessSync(p, fs.constants.X_OK)
      cachedCli = p
      return cachedCli
    } catch {}
  }
  // 最后一条：PATH 里碰运气（交互式终端里能跑，GUI 里通常不行）。
  cachedCli = 'interest-card-cli'
  return cachedCli
}

/** 跑一条 CLI 命令，返回解析后的 JSON。永远不抛，失败也折成 {ok:false}。 */
export function runCli(args, { timeout = 90_000 } = {}) {
  const bin = resolveCli()
  return new Promise((resolve) => {
    let done = false
    const finish = (v) => {
      if (!done) {
        done = true
        resolve(v)
      }
    }
    execFile(
      bin,
      [...args, '--json'],
      { timeout, maxBuffer: 32 * 1024 * 1024, env: { ...process.env, NO_COLOR: '1' } },
      (err, stdout, stderr) => {
        const text = String(stdout || '').trim()
        // CLI 偶尔在 JSON 前打一行 "Authorization link: …"，所以取最后一个 JSON 对象。
        const parsed = extractJson(text)
        if (parsed) {
          if (parsed.ok === false) {
            finish({
              ok: false,
              code: parsed.error?.code || 'CLI_ERROR',
              message: parsed.error?.message || 'CLI 返回失败',
              details: parsed.error?.details || null,
              raw: parsed,
            })
            return
          }
          finish({ ok: true, data: parsed.data ?? parsed, raw: parsed })
          return
        }
        if (err) {
          const e = String(stderr || err.message || '').trim()
          finish({
            ok: false,
            code: err.killed ? 'TIMEOUT' : 'CLI_UNAVAILABLE',
            message: e || '无法执行 interest-card-cli',
            details: { bin, args, killed: !!err.killed },
          })
          return
        }
        finish({ ok: false, code: 'BAD_JSON', message: 'CLI 输出不是 JSON', details: { text: text.slice(0, 500) } })
      },
    )
  })
}

/** 从可能带前缀/尾随日志的 stdout 里取出 JSON 值。 */
export function extractJson(text) {
  if (!text) return null
  try {
    return JSON.parse(text)
  } catch {}
  const start = text.indexOf('{')
  const end = text.lastIndexOf('}')
  if (start >= 0 && end > start) {
    try {
      return JSON.parse(text.slice(start, end + 1))
    } catch {}
  }
  return null
}

// ── 登录态（不产生副作用）────────────────────────────────────────────────
//
// 故意不调 `login --json` 探活：它一被调用就会签发一条新的授权链接（有副作用）。
// 这里只读 CLI 自己写的配置文件，过期时间直接用它。

export function loginState() {
  const p = path.join(os.homedir(), '.douyin-ai-cli', 'config-creator.json')
  try {
    const cfg = JSON.parse(fs.readFileSync(p, 'utf8'))
    const exp = cfg?.expires_at ? Date.parse(cfg.expires_at) : NaN
    const loggedIn = Number.isFinite(exp) ? exp > Date.now() : !!cfg?.access_token
    return {
      loggedIn,
      expiresAt: cfg?.expires_at || null,
      creatorUid: cfg?.creator_uid || null,
      configPath: p,
    }
  } catch {
    return { loggedIn: false, expiresAt: null, creatorUid: null, configPath: p }
  }
}

// ── 指标元数据 ──────────────────────────────────────────────────────────────
//
// 名称/单位/涨跌好坏都在这里定一次：前端只查表，不在渲染里散落判断。

export const METRIC_META = {
  show_user_cnt: { label: '曝光用户数', unit: 'count', group: 'interaction', riseIsGood: true, primary: true },
  show_cnt: { label: '曝光次数', unit: 'count', group: 'interaction', riseIsGood: true },
  interact_user_cnt: { label: '互动用户数', unit: 'count', group: 'interaction', riseIsGood: true },
  interact_rate: { label: '用户互动率', unit: 'ratio', group: 'interaction', riseIsGood: true, primary: true },
  click_cnt: { label: '点击次数', unit: 'count', group: 'interaction', riseIsGood: true },
  click_rate: { label: '页面点击率', unit: 'ratio', group: 'interaction', riseIsGood: true, primary: true },
  dislike_user_cnt: { label: '不感兴趣用户数', unit: 'count', group: 'interaction', riseIsGood: false },
  collect_user_cnt: { label: '收藏用户数', unit: 'count', group: 'interaction', riseIsGood: true },
  share_cnt: { label: '分享次数', unit: 'count', group: 'interaction', riseIsGood: true },
  stay_duration_avg: { label: '人均停留时长', unit: 'second', group: 'interaction', riseIsGood: true },
  skip_2s_rate: { label: '2秒跳过率', unit: 'ratio', group: 'experience', riseIsGood: false, primary: true },
  dislike_rate: { label: '不感兴趣率', unit: 'ratio', group: 'experience', riseIsGood: false },
  card_stay_duration_avg: { label: '卡面人均停留时长', unit: 'second', group: 'experience', riseIsGood: true },
  landing_user_cnt: { label: '落地页用户数', unit: 'count', group: 'landing', riseIsGood: true },
  landing_visit_cnt: { label: '落地页访问次数', unit: 'count', group: 'landing', riseIsGood: true },
  landing_stay_duration_avg: { label: '落地页人均停留时长', unit: 'second', group: 'landing', riseIsGood: true },
}

const GROUP_LABEL = {
  interaction: '兴趣卡 · 互动指标',
  experience: '兴趣卡 · 体验指标',
  landing: '兴趣卡 · 落地页',
}

/** 把 CLI 的指标数组归一成 [{name,label,value,unit,group,hasData,contrast,trend}]。 */
export function normalizeMetrics(raw) {
  const items = Array.isArray(raw?.metrics)
    ? raw.metrics
    : Array.isArray(raw?.items)
      ? raw.items
      : Array.isArray(raw?.list)
        ? raw.list
        : Array.isArray(raw)
          ? raw
          : null
  if (!items) return null
  return items.map((it) => {
    const name = String(it.name ?? it.key ?? '')
    const meta = METRIC_META[name] || {}
    return {
      name,
      label: it.title || meta.label || name,
      value: it.value ?? null,
      unit: it.unit || meta.unit || 'count',
      group: it.group || meta.group || 'interaction',
      hasData: it.hasData !== false && it.value !== null && it.value !== undefined,
      contrast: typeof it.contrast === 'number' ? it.contrast : null,
      trend: Array.isArray(it.trend) ? it.trend : null,
      riseIsGood: meta.riseIsGood ?? true,
    }
  })
}

// ── 概览（列表 + 每张卡的关键指标）────────────────────────────────────────

const overviewCache = new Map() // `${range}` → {at, payload}
const CACHE_MS = 60_000

export function clearCache() {
  overviewCache.clear()
  detailCache.clear()
}

export async function fetchProjects({ keyword, page } = {}) {
  const args = ['list']
  if (keyword) args.push('--keyword', keyword)
  if (page) args.push('--page', String(page))
  const r = await runCli(args)
  if (!r.ok) return r
  const projects = Array.isArray(r.data?.projects) ? r.data.projects : []
  return {
    ok: true,
    projects: projects.map((p) => ({
      id: String(p.id ?? p.projectId ?? ''),
      name: p.name ?? p.title ?? '(未命名)',
      url: p.url ?? p.projectUrl ?? '',
      updatedAtText: p.updatedAtText ?? p.updated_at_text ?? '',
      updatedAt: p.updatedAt ?? p.updated_at ?? null,
    })),
    total: r.data?.total ?? projects.length,
  }
}

/**
 * 一张卡的指标。`--trend` 只有下钻页要，概览页不带（省一次大响应）。
 * CLI 对「没上线/没有 app id」会返回 ok:false，这里折成 {ok:true, unavailable:true, reason}
 * ——空状态是一种正常结果，不是错误横幅。
 */
export async function fetchMetrics(projectId, { range = '7d', trend = false } = {}) {
  const args = ['data', 'metrics', '--project', projectId, '--range', range]
  if (trend) args.push('--trend')
  const r = await runCli(args, { timeout: 120_000 })
  if (!r.ok) {
    return { ok: true, unavailable: true, reason: r.message, code: r.code }
  }
  const metrics = normalizeMetrics(r.data)
  if (!metrics) {
    return { ok: false, code: 'METRICS_SHAPE', message: '看不懂 data metrics 的返回结构', details: r.data }
  }
  return {
    ok: true,
    unavailable: false,
    empty: r.data?.empty === true,
    start: r.data?.start ?? null,
    end: r.data?.end ?? null,
    metrics,
  }
}

function pick(metrics, name) {
  return metrics?.find((m) => m.name === name) ?? null
}

function keyNumbers(metrics) {
  const n = (name) => {
    const m = pick(metrics, name)
    return m && m.hasData ? Number(m.value) : null
  }
  return {
    showUser: n('show_user_cnt'),
    show: n('show_cnt'),
    clickRate: n('click_rate'),
    interactRate: n('interact_rate'),
    skip2s: n('skip_2s_rate'),
    dislikeRate: n('dislike_rate'),
    landingUsers: n('landing_user_cnt'),
    landingVisits: n('landing_visit_cnt'),
    cardStay: n('card_stay_duration_avg'),
    contrast: {
      showUser: pick(metrics, 'show_user_cnt')?.contrast ?? null,
      clickRate: pick(metrics, 'click_rate')?.contrast ?? null,
      interactRate: pick(metrics, 'interact_rate')?.contrast ?? null,
      skip2s: pick(metrics, 'skip_2s_rate')?.contrast ?? null,
    },
  }
}

/** 落地页承接 = 落地页用户数 / 曝光用户数（只在两个数都有时算，不猜）。 */
function landingCatch(k) {
  if (k.landingUsers == null || !k.showUser) return null
  return k.landingUsers / k.showUser
}

export async function buildOverview(range = '7d') {
  const hit = overviewCache.get(range)
  if (hit && Date.now() - hit.at < CACHE_MS) return hit.payload

  const list = await fetchProjects()
  if (!list.ok) return list
  if (!list.projects.length) {
    const payload = { ok: true, range, projects: [], loggedIn: loginState() }
    overviewCache.set(range, { at: Date.now(), payload })
    return payload
  }

  const rows = []
  for (const p of list.projects) {
    const m = await fetchMetrics(p.id, { range })
    const metrics = m.ok && !m.unavailable ? m.metrics : null
    const k = metrics ? keyNumbers(metrics) : null
    rows.push({
      ...p,
      unavailable: !metrics,
      reason: metrics ? null : m.reason || '查不到数据',
      empty: metrics ? m.empty === true : false,
      isEmpty: !!metrics && m.empty === true,
      k,
      landingCatch: k ? landingCatch(k) : null,
      trend: metrics ? sparkFrom(metrics) : null,
      state: null, // 由 /api/review 补；概览不逐张查审核（N 次调用）
    })
  }

  rows.sort((a, b) => (b.k?.showUser ?? -1) - (a.k?.showUser ?? -1))

  const totals = rows.reduce(
    (acc, r) => {
      if (r.k?.showUser) acc.showUser += r.k.showUser
      if (r.k?.show) acc.show += r.k.show
      if (r.k?.landingUsers) acc.landingUsers += r.k.landingUsers
      return acc
    },
    { showUser: 0, show: 0, landingUsers: 0 },
  )

  const alerts = []
  for (const r of rows) {
    if (!r.k) continue
    if (r.k.skip2s != null && r.k.skip2s >= 0.45) {
      alerts.push({ level: 'warn', projectId: r.id, name: r.name, text: `2秒跳过率 ${pct(r.k.skip2s)}，偏高` })
    }
    if (r.k.dislikeRate != null && r.k.dislikeRate >= 0.08) {
      alerts.push({ level: 'warn', projectId: r.id, name: r.name, text: `不感兴趣率 ${pct(r.k.dislikeRate)}，偏高` })
    }
    const c = r.landingCatch
    if (c != null && c < 0.1 && (r.k.showUser ?? 0) >= 1000) {
      alerts.push({ level: 'info', projectId: r.id, name: r.name, text: `落地页承接 ${pct(c)}，卡面有点击但落地页没接住` })
    }
  }

  const payload = {
    ok: true,
    range,
    at: Date.now(),
    loggedIn: loginState(),
    totals,
    landingCatch: totals.showUser ? totals.landingUsers / totals.showUser : null,
    projects: rows,
    alerts,
    history: readHistory(),
  }
  overviewCache.set(range, { at: Date.now(), payload })
  return payload
}

/** 用趋势里最能说明问题的一条做迷你曲线：曝光用户数优先。 */
function sparkFrom(metrics) {
  for (const name of ['show_user_cnt', 'show_cnt', 'click_cnt']) {
    const m = pick(metrics, name)
    if (m?.trend?.length) {
      return {
        name,
        points: m.trend.map((t) => ({ day: t.day, value: Number(t.value ?? 0) })),
      }
    }
  }
  return null
}

const detailCache = new Map()

export async function buildDetail(projectId, range = '30d') {
  const key = `${projectId}:${range}`
  const hit = detailCache.get(key)
  if (hit && Date.now() - hit.at < CACHE_MS) return hit.payload

  const list = await fetchProjects()
  if (!list.ok) return list
  const project = list.projects.find((p) => p.id === projectId) || null

  const [metrics, review, config] = await Promise.all([
    fetchMetrics(projectId, { range, trend: true }),
    runCli(['review', 'status', '--project', projectId]),
    runCli(['publish', 'config', '--project', projectId]),
  ])

  const groupOf = (g) => (metrics.ok && metrics.metrics ? metrics.metrics.filter((m) => m.group === g) : [])
  const payload = {
    ok: true,
    project,
    projectId,
    range,
    metrics,
    groups: ['interaction', 'experience', 'landing'].map((g) => ({
      group: g,
      label: GROUP_LABEL[g],
      metrics: groupOf(g),
    })),
    review: review.ok ? review.data : { unavailable: true, reason: review.message, code: review.code },
    publishConfig: config.ok ? config.data : { unavailable: true, reason: config.message, code: config.code },
    history: historyFor(projectId),
  }
  detailCache.set(key, { at: Date.now(), payload })
  return payload
}

// ── 快照：长周期对比的唯一来源 ────────────────────────────────────────────
//
// CLI 只保留 181 天，而且每次都是实时查。这里每天把 1d 的数字落一份，
// 之后「这版上线后比上一版好多少」才有得比。今天是累积值，所以每次刷新都覆盖今天那条；
// 过去的日期一旦写过就不再改（T+1 定稿）。

function historyPath() {
  return path.join(storeDir(), 'snapshots.json')
}

export function readHistory() {
  try {
    const raw = JSON.parse(fs.readFileSync(historyPath(), 'utf8'))
    if (raw && raw.version === 1 && raw.days) return raw.days
  } catch {}
  return {}
}

async function writeHistory(days) {
  const dir = storeDir()
  await fsp.mkdir(dir, { recursive: true })
  const tmp = path.join(dir, `.snapshots.${process.pid}.tmp`)
  await fsp.writeFile(tmp, JSON.stringify({ version: 1, days }, null, 0))
  await fsp.rename(tmp, historyPath())
}

export function historyFor(projectId) {
  const days = readHistory()
  const out = []
  for (const day of Object.keys(days).sort()) {
    const rec = days[day]?.[projectId]
    if (rec) out.push({ day, ...rec })
  }
  return out
}

function beijingDay(d = new Date()) {
  // 北京 = UTC+8，无夏令时：直接偏移后取日期，避免依赖宿主 locale。
  const t = new Date(d.getTime() + 8 * 3600_000)
  return t.toISOString().slice(0, 10)
}

let snapshotBusy = false
export async function captureTodaySnapshot() {
  if (snapshotBusy) return { ok: false, code: 'BUSY' }
  if (!loginState().loggedIn) return { ok: false, code: 'NOT_LOGGED_IN' }
  snapshotBusy = true
  try {
    const list = await fetchProjects()
    if (!list.ok) return list
    const days = readHistory()
    const day = beijingDay()
    days[day] = days[day] || {}
    for (const p of list.projects) {
      const m = await fetchMetrics(p.id, { range: '1d' })
      if (!m.ok || m.unavailable) continue
      const k = keyNumbers(m.metrics)
      if (k.showUser == null && k.show == null) continue
      days[day][p.id] = { name: p.name, ...k }
    }
    await writeHistory(days)
    return { ok: true, day, projects: Object.keys(days[day]).length }
  } catch (e) {
    return { ok: false, code: 'SNAPSHOT_FAILED', message: String(e?.message || e) }
  } finally {
    snapshotBusy = false
  }
}

/** 每 6 小时试着落一次今天的快照；跨天后自然写新的一条。 */
export function startSnapshotLoop() {
  const tick = () => {
    captureTodaySnapshot().catch(() => {})
  }
  const timer = setInterval(tick, 6 * 3600_000)
  timer.unref?.()
  return timer
}

// ── 动作（写操作）─────────────────────────────────────────────────────────
//
// 白名单，逐条校验参数。前端点了确认才发，服务端不替用户做决定。
// publish submit / review withdraw 是不可逆的对外动作，必须带 confirm:true。

const ACTIONS = new Set(['open', 'pull', 'publish-check', 'publish-submit', 'review-withdraw', 'share'])

export async function runAction({ action, projectId, projectUrl, dir, codeVersion, scenes, reason }) {
  if (!ACTIONS.has(action)) return { ok: false, code: 'UNKNOWN_ACTION', message: `未知动作 ${action}` }

  if (action === 'open') {
    const url = projectUrl || (await findProjectUrl(projectId))
    if (!url) return { ok: false, code: 'NO_URL', message: '这张卡没有可打开的项目地址' }
    const opener = process.platform === 'darwin' ? 'open' : process.platform === 'win32' ? 'explorer' : 'xdg-open'
    return await new Promise((resolve) => {
      execFile(opener, [url], () => resolve({ ok: true, opened: url }))
    })
  }

  if (action === 'pull') {
    const target = dir && dir.trim() ? dir.trim() : path.join(os.homedir(), 'OpenCard', projectId)
    const r = await runCli(['pull', projectId, target, '--caller-agent=other'], { timeout: 300_000 })
    if (!r.ok) return r
    clearCache()
    return { ok: true, dir: r.data?.dir || target, raw: r.data }
  }

  if (action === 'publish-check') {
    const r = await runCli(['publish', 'check', '--project', projectId], { timeout: 120_000 })
    return r.ok ? { ok: true, ...r.data } : r
  }

  if (action === 'publish-submit') {
    if (!codeVersion) return { ok: false, code: 'MISSING_VERSION', message: '缺 codeVersion（先跑 publish check）' }
    const args = ['publish', 'submit', '--type', 'card', '--project', projectId, '--code-version', codeVersion]
    if (scenes && scenes.length) args.push('--scenes', scenes.join(','))
    const r = await runCli(args, { timeout: 180_000 })
    clearCache()
    return r.ok ? { ok: true, ...r.data } : r
  }

  if (action === 'review-withdraw') {
    const args = ['review', 'withdraw', '--project', projectId]
    if (reason) args.push('--reason', reason)
    const r = await runCli(args, { timeout: 180_000 })
    clearCache()
    return r.ok ? { ok: true, ...r.data } : r
  }

  if (action === 'share') {
    const r = await runCli(['publish', 'share', '--project', projectId], { timeout: 120_000 })
    if (!r.ok) return r
    const p = r.data?.qrImagePath
    return { ok: true, qrImagePath: p || null, link: r.data?.link || null }
  }

  return { ok: false, code: 'UNREACHABLE' }
}

async function findProjectUrl(projectId) {
  const list = await fetchProjects()
  if (!list.ok) return null
  return list.projects.find((p) => p.id === projectId)?.url || null
}

// ── 标注层：主题标签 + 观察本 ────────────────────────────────────────────
//
// CLI 里没有「这张卡算什么主题」，更没有「别人的卡怎么样」——那两件事任何接口都不给。
// 所以这里是一层**本地标注**：内容全部由用户写，落盘在 ~/.go-code/interest-card-ops/。
// 界面上一律标「手记」，绝不与 CLI 的数字混在一起（混了就分不清哪个能拿去做决策）。
//
// 为什么单独两个文件而不是一个大 JSON：标签是「每张卡几个词」，会被频繁改写；
// 观察本带图片，体积和写入频率都不同。分开写不会互相踩。

const TAGS_MAX_COUNT = 8
const TAGS_MAX_LEN = 12

/** 标签归一：去空白、去重、限个数与长度；返回 [] 表示「没有标签」。 */
export function normalizeTags(input) {
  const raw = Array.isArray(input) ? input : typeof input === 'string' ? input.split(/[,，\s]+/) : []
  const out = []
  for (const t of raw) {
    const s = String(t ?? '').trim().slice(0, TAGS_MAX_LEN)
    if (!s) continue
    if (out.includes(s)) continue
    out.push(s)
    if (out.length >= TAGS_MAX_COUNT) break
  }
  return out
}

function labelsPath() {
  return path.join(storeDir(), 'labels.json')
}

export function readLabels() {
  try {
    const raw = JSON.parse(fs.readFileSync(labelsPath(), 'utf8'))
    if (raw && raw.version === 1 && raw.tags && typeof raw.tags === 'object') return raw.tags
  } catch {}
  return {}
}

async function writeJsonAtomic(file, value) {
  await fsp.mkdir(path.dirname(file), { recursive: true })
  const tmp = `${file}.${process.pid}.tmp`
  await fsp.writeFile(tmp, JSON.stringify(value))
  await fsp.rename(tmp, file)
}

export async function setProjectTags(projectId, tags) {
  const all = readLabels()
  const list = normalizeTags(tags)
  if (list.length) all[projectId] = list
  else delete all[projectId]
  await writeJsonAtomic(labelsPath(), { version: 1, tags: all })
  return { ok: true, projectId, tags: list }
}

/**
 * 按标签横向对比。输入是 /api/overview 的行（已含每张卡的关键指标），
 * 输出按标签聚合：曝光相加、比率按曝光用户数加权。
 *
 * 加权而不是取平均：一张 10 万曝光的卡和一张 100 曝光的卡，算术平均会让后者左右结论。
 */
export function compareByTag(rows, labels = readLabels()) {
  const groups = new Map()
  const push = (tag, row) => {
    if (!groups.has(tag)) groups.set(tag, { tag, cards: [] })
    groups.get(tag).cards.push(row)
  }
  for (const r of rows) {
    const tags = Array.isArray(labels[r.id]) ? labels[r.id] : []
    if (!tags.length) push('（未标注）', r)
    else for (const t of tags) push(t, r)
  }

  const agg = (cards) => {
    let showUser = 0
    let show = 0
    let landingUsers = 0
    let clickW = 0
    let clickN = 0
    let interactW = 0
    let interactN = 0
    let skipW = 0
    let skipN = 0
    let withData = 0
    for (const c of cards) {
      const k = c.k
      if (!k) continue
      withData += 1
      const w = k.showUser || 0
      showUser += w
      show += k.show || 0
      landingUsers += k.landingUsers || 0
      if (k.clickRate != null) {
        clickW += k.clickRate * w
        clickN += w
      }
      if (k.interactRate != null) {
        interactW += k.interactRate * w
        interactN += w
      }
      if (k.skip2s != null) {
        skipW += k.skip2s * w
        skipN += w
      }
    }
    return {
      cards: cards.length,
      withData,
      showUser,
      show,
      landingUsers,
      clickRate: clickN ? clickW / clickN : null,
      interactRate: interactN ? interactW / interactN : null,
      skip2s: skipN ? skipW / skipN : null,
      landingCatch: showUser ? landingUsers / showUser : null,
    }
  }

  const out = [...groups.values()].map((g) => ({
    tag: g.tag,
    ...agg(g.cards),
    names: g.cards.slice(0, 5).map((c) => c.name),
  }))
  out.sort((a, b) => (b.showUser || 0) - (a.showUser || 0))
  return out
}

// ── 观察本 ──────────────────────────────────────────────────────────────────
//
// 别人的卡只能靠人看、人记。每条观察 = 标题 + 备注 + 标签 + 可选截图。
// 截图落 ~/.go-code/interest-card-ops/shots/，通过 /shots/<file> 只读回放。

function observationsPath() {
  return path.join(storeDir(), 'observations.json')
}

export function shotsDir() {
  return path.join(storeDir(), 'shots')
}

export function listObservations() {
  try {
    const raw = JSON.parse(fs.readFileSync(observationsPath(), 'utf8'))
    if (raw && raw.version === 1 && Array.isArray(raw.items)) return raw.items
  } catch {}
  return []
}

async function writeObservations(items) {
  await writeJsonAtomic(observationsPath(), { version: 1, items })
}

const SHOT_MIME = { 'image/png': '.png', 'image/jpeg': '.jpg', 'image/webp': '.webp' }
const SHOT_MAX_BYTES = 6 * 1024 * 1024

/** 存一张截图（data URL），返回文件名。只认 png/jpeg/webp，超 6MB 直接拒。 */
export async function saveShot(dataUrl) {
  const m = /^data:([^;]+);base64,(.+)$/s.exec(String(dataUrl || ''))
  if (!m) return { ok: false, code: 'BAD_IMAGE', message: '不是 data URL' }
  const ext = SHOT_MIME[m[1]]
  if (!ext) return { ok: false, code: 'BAD_IMAGE', message: `不支持的图片类型 ${m[1]}（只收 png / jpeg / webp）` }
  const buf = Buffer.from(m[2], 'base64')
  if (!buf.length) return { ok: false, code: 'BAD_IMAGE', message: '空图片' }
  if (buf.length > SHOT_MAX_BYTES) return { ok: false, code: 'IMAGE_TOO_LARGE', message: '图片超过 6MB' }
  const dir = shotsDir()
  await fsp.mkdir(dir, { recursive: true })
  const name = `shot-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}${ext}`
  await fsp.writeFile(path.join(dir, name), buf)
  return { ok: true, name, bytes: buf.length }
}

export async function addObservation({ title, note, tags, url, dataUrl } = {}) {
  const t = String(title || '').trim().slice(0, 60)
  if (!t) return { ok: false, code: 'TITLE_REQUIRED', message: '标题必填（写你在哪儿看到的那张卡）' }
  const shots = []
  if (dataUrl) {
    const s = await saveShot(dataUrl)
    if (!s.ok) return s
    shots.push(s.name)
  }
  const item = {
    id: `obs-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`,
    title: t,
    note: String(note || '').trim().slice(0, 2000),
    url: String(url || '').trim().slice(0, 500),
    tags: normalizeTags(tags),
    shots,
    createdAt: Date.now(),
    source: 'manual', // 手记：不是抓来的
  }
  const items = listObservations()
  items.unshift(item)
  await writeObservations(items.slice(0, 500))
  return { ok: true, item }
}

export async function removeObservation(id) {
  const items = listObservations()
  const found = items.find((i) => i.id === id)
  if (!found) return { ok: false, code: 'NOT_FOUND', message: '没有这条观察' }
  await writeObservations(items.filter((i) => i.id !== id))
  for (const name of found.shots || []) {
    fsp.unlink(path.join(shotsDir(), name)).catch(() => {})
  }
  return { ok: true, id }
}

// ── 示例数据（只在 ?demo=1 时用，界面上有横幅标明）──────────────────────

//
// 真的没有卡时也要能验收界面。示例数据只走内存、不落快照、不进 /api/overview，
// 并且响应里带 demo:true，前端据此画「示例数据」横幅 —— 绝不与真实数据同形。

export function demoOverview(range = '7d') {
  const mk = (day, base, amp) =>
    Array.from({ length: 14 }, (_, i) => ({
      day,
      value: Math.round(base + amp * Math.sin(i / 2) + (i % 3) * amp * 0.2),
    }))
  const rows = [
    {
      id: 'demo-1',
      name: '今日灵感签',
      url: 'https://creator.douyin.com/',
      updatedAtText: '3 小时前',
      unavailable: false,
      empty: false,
      k: {
        showUser: 82_400, show: 96_100, clickRate: 0.019, interactRate: 0.062,
        skip2s: 0.38, dislikeRate: 0.031, landingUsers: 17_300, landingVisits: 21_900,
        cardStay: 6.4,
        contrast: { showUser: 0.12, clickRate: 0.08, skip2s: -0.05, interactRate: 0.03 },
      },
      landingCatch: 17_300 / 82_400,
      trend: { name: 'show_user_cnt', points: mk('11-24', 9000, 1200) },
    },
    {
      id: 'demo-2',
      name: '本周运势卡',
      url: 'https://creator.douyin.com/',
      updatedAtText: '昨天',
      unavailable: false,
      empty: false,
      k: {
        showUser: 31_200, show: 38_800, clickRate: 0.024, interactRate: 0.081,
        skip2s: 0.29, dislikeRate: 0.022, landingUsers: 9_400, landingVisits: 12_100,
        cardStay: 8.1,
        contrast: { showUser: -0.03, clickRate: 0.11, skip2s: -0.02, interactRate: 0.06 },
      },
      landingCatch: 9_400 / 31_200,
      trend: { name: 'show_user_cnt', points: mk('11-24', 3000, 300) },
    },
    {
      id: 'demo-3',
      name: '新卡（在审）',
      url: 'https://creator.douyin.com/',
      updatedAtText: '刚刚',
      unavailable: true,
      reason: '审核中，还没有上线数据',
      empty: false,
      k: null,
      landingCatch: null,
      trend: null,
    },
  ]
  const totals = rows.reduce(
    (a, r) => ({ showUser: a.showUser + (r.k?.showUser || 0), show: a.show + (r.k?.show || 0), landingUsers: a.landingUsers + (r.k?.landingUsers || 0) }),
    { showUser: 0, show: 0, landingUsers: 0 },
  )
  return {
    ok: true,
    demo: true,
    range,
    at: Date.now(),
    loggedIn: { loggedIn: true, demo: true },
    totals,
    landingCatch: totals.landingUsers / totals.showUser,
    projects: rows,
    alerts: [{ level: 'warn', projectId: 'demo-1', name: '今日灵感签', text: '2秒跳过率 38%，偏高' }],
    history: {},
  }
}

// ── 工具函数 ────────────────────────────────────────────────────────────────

function pct(x) {
  return `${(x * 100).toFixed(1)}%`
}

// ── HTTP ────────────────────────────────────────────────────────────────────

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.json': 'application/json; charset=utf-8',
  '.woff2': 'font/woff2',
}

/** 访问日志：只记方法/路径/状态码，不记查询串以外的任何东西；超过 200KB 直接截断重来。
 *  诊断「面板一直 loading」时需要它来回答一个问题：宿主到底有没有把页面加载起来。
 *  有请求 = 页面加载过，问题在渲染层状态；没请求 = 宿主根本没导航过去。 */
function logAccess(req, code, extra = '') {
  try {
    const dir = storeDir()
    fs.mkdirSync(dir, { recursive: true })
    const file = path.join(dir, 'access.log')
    try {
      if (fs.statSync(file).size > 200 * 1024) fs.truncateSync(file, 0)
    } catch {}
    const line = `${new Date().toISOString()} ${code} ${req.method} ${req.url} ${extra}\n`
    fs.appendFileSync(file, line)
  } catch {}
}

function json(res, code, body) {
  const buf = Buffer.from(JSON.stringify(body))
  res.writeHead(code, {
    'content-type': 'application/json; charset=utf-8',
    'content-length': buf.length,
    'cache-control': 'no-store',
  })
  res.end(buf)
}

function readBody(req, limit = 1 << 20) {
  return new Promise((resolve, reject) => {
    let size = 0
    const chunks = []
    req.on('data', (c) => {
      size += c.length
      if (size > limit) {
        reject(new Error('body too large'))
        req.destroy()
        return
      }
      chunks.push(c)
    })
    req.on('end', () => {
      const t = Buffer.concat(chunks).toString('utf8')
      if (!t) return resolve({})
      try {
        resolve(JSON.parse(t))
      } catch (e) {
        reject(e)
      }
    })
    req.on('error', reject)
  })
}

export function createServer() {
  return http.createServer(async (req, res) => {
    const url = new URL(req.url, 'http://127.0.0.1')
    const p = url.pathname
    if (p !== '/health') logAccess(req, '-')

    try {
      if (p === '/health') return json(res, 200, { ok: true, cli: resolveCli() })

      if (p === '/api/overview') {
        const range = ['1d', '7d', '30d', '180d'].includes(url.searchParams.get('range')) ? url.searchParams.get('range') : '7d'
        if (url.searchParams.get('demo') === '1') return json(res, 200, demoOverview(range))
        return json(res, 200, await buildOverview(range))
      }

      if (p.startsWith('/api/card/')) {
        const id = decodeURIComponent(p.slice('/api/card/'.length))
        const range = ['1d', '7d', '30d', '180d'].includes(url.searchParams.get('range')) ? url.searchParams.get('range') : '30d'
        if (url.searchParams.get('demo') === '1') {
          return json(res, 200, demoDetail(id, range))
        }
        return json(res, 200, await buildDetail(id, range))
      }

      if (p === '/api/compare') {
        const range = ['1d', '7d', '30d', '180d'].includes(url.searchParams.get('range')) ? url.searchParams.get('range') : '7d'
        const ov = url.searchParams.get('demo') === '1' ? demoOverview(range) : await buildOverview(range)
        if (!ov.ok) return json(res, 200, ov)
        const labels = url.searchParams.get('demo') === '1' ? { 'demo-1': ['测试'], 'demo-2': ['运势'] } : readLabels()
        return json(res, 200, { ok: true, range, groups: compareByTag(ov.projects, labels), labels, demo: ov.demo === true })
      }

      if (p === '/api/labels') {
        if (req.method === 'GET') return json(res, 200, { ok: true, tags: readLabels() })
        if (req.method === 'POST') {
          const body = await readBody(req)
          if (!body.projectId) return json(res, 400, { ok: false, code: 'BAD_INPUT', message: '缺 projectId' })
          clearCache()
          return json(res, 200, await setProjectTags(String(body.projectId), body.tags))
        }
      }

      if (p === '/api/observations') {
        if (req.method === 'GET') {
          return json(res, 200, { ok: true, items: listObservations(), dir: storeDir() })
        }
        if (req.method === 'POST') {
          const body = await readBody(req, 10 << 20)
          const out = await addObservation(body)
          return json(res, out.ok ? 200 : 400, out)
        }
      }

      if (p === '/api/observations/delete' && req.method === 'POST') {
        const body = await readBody(req)
        return json(res, 200, await removeObservation(String(body.id || '')))
      }

      if (p.startsWith('/shots/')) {
        const name = path.basename(decodeURIComponent(p.slice('/shots/'.length)))
        const file = path.join(shotsDir(), name)
        if (!file.startsWith(shotsDir())) return json(res, 403, { ok: false, code: 'FORBIDDEN' })
        try {
          const buf = await fsp.readFile(file)
          res.writeHead(200, {
            'content-type': MIME[path.extname(file)] || 'application/octet-stream',
            'content-length': buf.length,
            'cache-control': 'no-cache',
          })
          return res.end(buf)
        } catch {
          return json(res, 404, { ok: false, code: 'NOT_FOUND' })
        }
      }

      if (p === '/api/refresh' && req.method === 'POST') {
        clearCache()
        const snap = await captureTodaySnapshot()
        return json(res, 200, { ok: true, snapshot: snap, overview: await buildOverview(url.searchParams.get('range') || '7d') })
      }

      if (p === '/api/action' && req.method === 'POST') {
        const body = await readBody(req)
        // 不可逆动作必须显式带 confirm —— 前端确认框通过后才置这个字段。
        const irreversible = body.action === 'publish-submit' || body.action === 'review-withdraw'
        if (irreversible && body.confirm !== true) {
          return json(res, 400, { ok: false, code: 'CONFIRM_REQUIRED', message: '需要明确确认才能执行' })
        }
        const out = await runAction(body)
        return json(res, 200, out)
      }

      // 静态：public/ 白名单，拒绝穿越。
      const rel = p === '/' ? '/index.html' : p
      const file = path.join(PUBLIC_DIR, path.normalize(rel).replace(/^(\.\.[/\\])+/, ''))
      if (!file.startsWith(PUBLIC_DIR)) return json(res, 403, { ok: false, code: 'FORBIDDEN' })
      try {
        const buf = await fsp.readFile(file)
        res.writeHead(200, {
          'content-type': MIME[path.extname(file)] || 'application/octet-stream',
          'content-length': buf.length,
          'cache-control': 'no-cache',
        })
        res.end(buf)
      } catch {
        json(res, 404, { ok: false, code: 'NOT_FOUND', message: p })
      }
    } catch (e) {
      json(res, 500, { ok: false, code: 'SERVER_ERROR', message: String(e?.message || e) })
    }
  })
}

function demoDetail(id, range) {
  const ov = demoOverview(range)
  const project = ov.projects.find((p) => p.id === id) || ov.projects[0]
  const names = Object.keys(METRIC_META)
  const metrics = names.map((name, i) => {
    const meta = METRIC_META[name]
    const base = [82400, 96100, 5100, 0.062, 1830, 0.019, 2550, 420, 1330, 6.4, 0.38, 0.031, 6.4, 17300, 21900, 11.2][i] ?? 100
    return {
      name,
      label: meta.label,
      value: project.k ? base : null,
      unit: meta.unit,
      group: meta.group,
      hasData: !!project.k,
      contrast: project.k ? [0.12, 0.1, 0.06, 0.03, 0.02, 0.08, -0.04, 0.15, 0.05, 0.02, -0.05, -0.01, 0.03, 0.09, 0.11, 0.04][i] ?? null : null,
      trend: Array.from({ length: 30 }, (_, d) => ({ day: `12-${String(d + 1).padStart(2, '0')}`, value: Math.round(base / 30 + Math.sin(d / 3) * (base / 90)) })),
      riseIsGood: meta.riseIsGood,
    }
  })
  return {
    ok: true,
    demo: true,
    project,
    projectId: id,
    range,
    metrics: { ok: true, unavailable: false, empty: false, metrics },
    groups: ['interaction', 'experience', 'landing'].map((g) => ({
      group: g,
      label: GROUP_LABEL[g],
      metrics: metrics.filter((m) => m.group === g),
    })),
    review: { versions: [{ codeVersion: 'V24', status: 'auditing', submitTime: Date.now() - 3600_000 }], inFlight: true },
    publishConfig: { name: project.name, summary: '示例简介：用一句话把卡片的玩法说清楚。', scenes: ['sidebar', 'feed', 'search'] },
    history: [],
  }
}

// ── 启动 ────────────────────────────────────────────────────────────────────

export function startServer({ port = Number(process.env.PORT) || DEFAULT_PORT } = {}) {
  const server = createServer()
  server.listen(port, '127.0.0.1', () => {
    console.log(`[interest-ops] http://127.0.0.1:${port}  cli=${resolveCli()}`)
  })
  startSnapshotLoop()
  return server
}

const invokedDirectly = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
if (invokedDirectly) startServer()
