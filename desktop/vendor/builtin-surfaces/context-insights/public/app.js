// app.js —— 上下文洞察页（原生 ES 模块，无构建步骤）。
//
// 页面只做三件事：拉 /api/report、把数画出来、把筛选状态写进 query。
// 所有数字都来自服务端聚合；前端不做「猜一个百分比」的二次计算 —— 除了展示用的
// 比例（例如 bar 宽度），分母显式地写在对应函数里。

const $ = (id) => document.getElementById(id)

const PALETTE = ['#2dd4bf', '#38bdf8', '#a78bfa', '#fb7185', '#fbbf24', '#fb923c', '#34d399', '#60a5fa']
const OTHER_COLOR = '#5b6570'
const SETTINGS_KEY = 'context-insights:settings:v1'

function loadSettings() {
  const fallback = { range: '7', currency: 'USD', rate: 7.2, board: 12, refresh: 30 }
  try {
    const raw = JSON.parse(localStorage.getItem(SETTINGS_KEY) || 'null')
    if (!raw || typeof raw !== 'object') return fallback
    return {
      range: ['today', '7', '30', 'all'].includes(raw.range) ? raw.range : fallback.range,
      currency: raw.currency === 'CNY' ? 'CNY' : 'USD',
      rate: Number(raw.rate) > 0 ? Number(raw.rate) : fallback.rate,
      board: [8, 12, 20].includes(Number(raw.board)) ? Number(raw.board) : fallback.board,
      refresh: [0, 15, 30, 60].includes(Number(raw.refresh)) ? Number(raw.refresh) : fallback.refresh,
    }
  } catch {
    return fallback
  }
}

const state = {
  settings: loadSettings(),
  range: '7',
  workspace: '',
  model: '',
  tool: '',
  cmd: '',
  skill: '',
  agent: '',
  report: null,
  loading: false,
  error: '',
  search: '',
  sort: 'recent',
  limit: 8,
  selected: '',
  route: 'overview',
}
state.range = state.settings.range

// ── 格式化 ───────────────────────────────────────────────────────────────────
function fmtTokens(n, digits) {
  const v = Number(n) || 0
  if (Math.abs(v) < 1000) return String(Math.round(v))
  if (Math.abs(v) < 1e6) return (v / 1e3).toFixed(digits ?? (Math.abs(v) < 1e4 ? 2 : 1)).replace(/\.0+$/, '') + 'K'
  if (Math.abs(v) < 1e9) return (v / 1e6).toFixed(digits ?? (Math.abs(v) < 1e7 ? 2 : 1)).replace(/\.0+$/, '') + 'M'
  return (v / 1e9).toFixed(2).replace(/\.0+$/, '') + 'B'
}

function fmtMoney(usd) {
  const s = state.settings
  const v = (Number(usd) || 0) * (s.currency === 'CNY' ? s.rate : 1)
  const sym = s.currency === 'CNY' ? '¥' : '$'
  if (!Number.isFinite(v)) return '—'
  if (v === 0) return sym + '0.00'
  if (v < 0.01) return sym + v.toFixed(4)
  if (v < 100) return sym + v.toFixed(2)
  return sym + v.toFixed(0)
}

function fmtDur(ms) {
  const v = Math.max(0, Number(ms) || 0)
  if (v < 1000) return '0s'
  const sec = Math.round(v / 1000)
  if (sec < 60) return `${sec}s`
  const min = Math.floor(sec / 60)
  const s = sec % 60
  if (min < 60) return s ? `${min}m ${String(s).padStart(2, '0')}s` : `${min}m`
  const h = Math.floor(min / 60)
  const m = min % 60
  return m ? `${h}h ${String(m).padStart(2, '0')}m` : `${h}h`
}

function fmtPct(x, digits = 1) {
  return `${(Math.max(0, Number(x) || 0) * 100).toFixed(digits)}%`
}

function fmtRelative(ts) {
  if (!ts) return '—'
  const d = Date.now() - ts
  if (d < 45_000) return '刚刚'
  if (d < 3_600_000) return `${Math.max(1, Math.floor(d / 60_000))} 分钟前`
  if (d < 86_400_000) return `${Math.floor(d / 3_600_000)} 小时前`
  if (d < 7 * 86_400_000) return `${Math.floor(d / 86_400_000)} 天前`
  const dt = new Date(ts)
  return `${String(dt.getMonth() + 1).padStart(2, '0')}-${String(dt.getDate()).padStart(2, '0')}`
}

function fmtClock(ts) {
  const d = new Date(ts)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

function dayLabel(day) {
  return day.slice(5)
}

function dayKeyLocal(d) {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]))
}

function escAttr(s) {
  return esc(s)
}

function colorOf(key, index) {
  if (key === '__other' || key === 'other') return OTHER_COLOR
  if (typeof index === 'number' && index >= 0) return PALETTE[index % PALETTE.length]
  let h = 0
  for (const ch of String(key)) h = (h * 31 + ch.charCodeAt(0)) >>> 0
  return PALETTE[h % PALETTE.length]
}

function shortModel(key) {
  const i = String(key).indexOf('/')
  return i >= 0 ? String(key).slice(i + 1) : String(key)
}

function providerOf(key) {
  const i = String(key).indexOf('/')
  return i >= 0 ? String(key).slice(0, i) : ''
}

function svgEl(name, attrs = {}) {
  const el = document.createElementNS('http://www.w3.org/2000/svg', name)
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, String(v))
  return el
}

// ── 数据 ─────────────────────────────────────────────────────────────────────
function query() {
  const p = new URLSearchParams()
  p.set('range', state.range)
  if (state.workspace) p.set('workspace', state.workspace)
  if (state.model) p.set('model', state.model)
  if (state.tool) p.set('tool', state.tool)
  if (state.cmd) p.set('cmd', state.cmd)
  if (state.skill) p.set('skill', state.skill)
  if (state.agent) p.set('agent', state.agent)
  return p
}

let inflight = false
async function load({ quiet = false } = {}) {
  if (inflight) return
  inflight = true
  state.loading = true
  state.error = ''
  document.body.classList.add('is-loading')
  $('updated').textContent = '刷新中…'
  try {
    const res = await fetch(`/api/report?${query().toString()}`, { cache: 'no-store' })
    const data = await res.json()
    if (!res.ok || !data.ok) throw new Error(data.detail || data.error || `HTTP ${res.status}`)
    const previousWorkspace = state.workspace
    state.report = data
    state.workspace = previousWorkspace
    renderWorkspaceOptions()
    render()
    $('updated').textContent = `更新于 ${fmtClock(data.meta.generatedAt)}`
    $('error-banner').hidden = true
  } catch (e) {
    state.error = String(e?.message || e)
    $('error-banner').hidden = false
    $('error-detail').textContent = state.error
    $('updated').textContent = '读取失败'
    if (!quiet) toast('读取失败：' + state.error)
  } finally {
    inflight = false
    state.loading = false
    document.body.classList.remove('is-loading')
  }
}

// ── 渲染入口 ─────────────────────────────────────────────────────────────────
function render() {
  const r = state.report
  if (!r) return
  applyRoute()
  renderActiveFilters()
  renderKpis(r)
  renderChart(r)
  renderDonut(r)
  renderDuration(r)
  renderBoardCard('model-list', r.models, 'model', state.settings.board)
  renderBoardCard('skills-list', r.skills, 'skill', state.settings.board)
  renderBoardCard('tools-list', r.tools, 'tool', state.settings.board)
  renderBoardCard('cmds-list', r.commands, 'cmd', state.settings.board)
  renderSubagents(r)
  renderHeat(r)
  renderComposition(r)
  renderWorkspaces(r)
  renderSessions(r)
  renderBoardsPage(r)
  $('model-count').textContent = `${r.models.length} 个`
  $('tools-count').textContent = `${r.tools.length} 个`
  $('cmds-count').textContent = `${r.commands.length} 个`
  $('skills-count').textContent = `${r.skills.length} 个`
  $('skills-sub').textContent = r.skills.length ? '按 load_skill 计数' : '还没有技能加载记录'
  $('tools-sub').textContent = r.tools.length ? '按工具汇总 · 失败率' : '还没有工具调用记录'
  $('cmds-sub').textContent = r.commands.length ? '按 bash 程序汇总' : '还没有命令执行记录'
  $('foot-index').textContent = `事件索引 ${r.meta.eventIndex.files} 个文件`
  renderSelected()
}

function renderWorkspaceOptions() {
  const r = state.report
  const sel = $('workspace-select')
  if (!r) return
  const list = workspaceList(r)
  const sig = list.map((w) => `${w.path}:${w.tokens}`).join('|')
  if (sel.dataset.sig !== sig) {
    sel.dataset.sig = sig
    sel.innerHTML = `<option value="">全部工作区（${(r.workspaces || []).length}）</option>` + list.map((w) => `<option value="${escAttr(w.path)}">${esc(w.label || w.name)} · ${fmtTokens(w.tokens)}</option>`).join('')
  }
  // 每次都同步选中项：汇总表/榜单也能切换工作区，选项签名不变时提前 return 会让
  // 下拉框停在旧值（表里已经筛了 A、下拉框还显示「全部工作区」）。
  sel.value = state.workspace
}

function renderKpis(r) {
  const k = r.kpi
  $('kpi-sessions').textContent = String(k.sessions)
  $('kpi-sessions-sub').textContent = `其中活跃 ${k.activeSessions} 个${k.retries ? ` · 重试 ${k.retries}` : ''}`
  $('kpi-tokens').textContent = fmtTokens(k.tokens)
  $('kpi-tokens-sub').textContent = `输入 ${fmtTokens(k.input)} · 输出 ${fmtTokens(k.output)}${k.reasoning ? ` · 思考 ${fmtTokens(k.reasoning)}` : ''}`
  $('kpi-cost').textContent = fmtMoney(k.costUsd)
  const pricedHint = k.pricedCalls + k.unpricedCalls > 0 ? `${k.pricedCalls}/${k.pricedCalls + k.unpricedCalls} 有价` : '—'
  // 两个数各有含义（与状态栏同一条口径）：实收 > 0 显示实收；实收为 0（订阅/额度端点）
  // 显示清单价，并在副行里把差额说清楚 —— 只显示一个 $0.00 会被读成「没花钱」。
  const billed = k.billedUsd || 0
  const list = k.listUsd || 0
  if (billed > 0 && list > billed + 1e-9) {
    $('kpi-cost-sub').textContent = `实收 ${fmtMoney(billed)} · 清单价 ${fmtMoney(list)} · ${k.calls} 次调用`
  } else if (billed <= 0 && list > 0) {
    $('kpi-cost-sub').textContent = `配额内实收 $0 · 按清单价 ${fmtMoney(list)} · ${k.calls} 次调用`
  } else if (k.costUsd === 0 && k.pricedCalls > 0) {
    $('kpi-cost-sub').textContent = `上游未计费 · ${k.calls} 次调用`
  } else {
    $('kpi-cost-sub').textContent = `${k.calls} 次调用 · ${pricedHint}`
  }
  $('kpi-hit').textContent = k.input > 0 ? fmtPct(k.cacheHit, 1) : '—'
  $('kpi-hit-sub').textContent = `缓存读取 ${fmtTokens(k.cacheRead)}`
  $('kpi-calls').textContent = String(k.calls)
  $('kpi-calls-sub').textContent = `平均 ${fmtTokens(k.avgTokensPerCall)} Token / 次${k.subagentCount ? ` · 子代理 ${k.subagentCount} 个` : ''}`
  $('kpi-active').textContent = fmtDur(k.activeMs)
  $('kpi-active-sub').textContent = k.hasEvents ? '并行会话已合并 · 间隔 ≤5 分钟' : '事件索引尚未覆盖'
}

// ── 7 天 / 30 天柱状图 ───────────────────────────────────────────────────────
function renderChart(r) {
  const series = r.series || []
  const models = r.chartModels || []
  const hasOther = series.some((s) => (s.byModel?.__other || 0) > 0)
  const title = r.meta.range.key === 'today'
    ? '近 7 天用量（今天高亮）'
    : r.meta.range.key === 'all'
      ? '近 30 天用量'
      : r.meta.range.key.startsWith('day:')
        ? `${r.meta.range.label} 用量`
        : `${r.meta.range.label}用量`
  $('chart-title').textContent = title
  const hasCost = series.some((s) => (s.costUsd || 0) > 0)
  const contextLabel = r.meta.range.key === 'today'
    ? '近 7 天 · 今天高亮'
    : r.meta.range.key.startsWith('day:')
      ? `截至 ${r.meta.range.label} 的 7 天`
      : r.meta.range.key === 'all'
        ? '近 30 天'
        : r.meta.range.label
  $('chart-sub').textContent = `${contextLabel} · 按模型堆叠${hasCost ? ' · 折线为单日花费' : ''}`
  const total = series.reduce((a, s) => a + s.tokens, 0)
  $('chart-legend').innerHTML =
    models.map((m, i) => `<span title="${escAttr(m)}"><i style="background:${colorOf(m, i)}"></i>${esc(providerOf(m) || shortModel(m))}</span>`).join('') +
    (hasOther ? `<span><i style="background:${OTHER_COLOR}"></i>其他</span>` : '') +
    (hasCost ? '<span><i class="line"></i>花费</span>' : '')

  const max = Math.max(1, ...series.map((s) => s.tokens))
  const maxCost = Math.max(0, ...series.map((s) => s.costUsd || 0))
  const bars = $('chart-bars')
  bars.innerHTML = ''
  if (!series.length || total === 0) {
    bars.innerHTML = '<div class="empty-mini" style="width:100%">这个范围还没有用量记录</div>'
  } else {
    for (const s of series) {
      const col = document.createElement('div')
      const isToday = s.day === dayKeyLocal(new Date())
      col.className = 'bar-col' + (s.tokens === 0 ? ' is-zero' : '') + (isToday ? ' is-today' : '')
      const stack = document.createElement('div')
      stack.className = 'bar-stack'
      stack.title = `${s.day}\n${fmtTokens(s.tokens)} tokens · ${fmtMoney(s.costUsd)} · ${s.calls} 次`
      const order = [...models, ...(s.byModel?.__other ? ['__other'] : [])]
      for (const key of order) {
        const v = s.byModel?.[key] || 0
        if (v <= 0) continue
        const seg = document.createElement('i')
        seg.className = 'bar-seg'
        seg.style.height = `${Math.max(1, (v / max) * 100)}%`
        seg.style.background = colorOf(key, models.indexOf(key))
        seg.title = `${key === '__other' ? '其他' : key}: ${fmtTokens(v)}`
        stack.appendChild(seg)
      }
      col.appendChild(stack)
      bars.appendChild(col)
    }
  }

  // y 轴 / x 轴
  $('chart-y').innerHTML = [max, max * 0.66, max * 0.33, 0].map((v) => `<span>${fmtTokens(v)}</span>`).join('')
  const step = Math.max(1, Math.ceil(series.length / 8))
  $('chart-x').innerHTML = series
    .map((s, i) => `<span style="${i % step === 0 || i === series.length - 1 ? '' : 'visibility:hidden'}">${dayLabel(s.day)}</span>`)
    .join('')

  // 花费折线（右轴不画刻度：价值只用于形状，hover 有精确数）
  const svg = $('cost-line')
  svg.innerHTML = ''
  if (maxCost > 0 && series.length > 1) {
    const pts = series.map((s, i) => {
      const x = series.length === 1 ? 50 : ((i + 0.5) / series.length) * 100
      const y = 96 - ((s.costUsd || 0) / maxCost) * 88
      return `${x.toFixed(2)},${y.toFixed(2)}`
    })
    const poly = svgEl('polyline', { points: pts.join(' '), fill: 'none', stroke: '#fbbf24', 'stroke-width': 1.6, 'vector-effect': 'non-scaling-stroke', 'stroke-linejoin': 'round', 'stroke-linecap': 'round', opacity: 0.9 })
    svg.appendChild(poly)
    for (const [i, s] of series.entries()) {
      if (!(s.costUsd > 0)) continue
      const x = ((i + 0.5) / series.length) * 100
      const y = 96 - (s.costUsd / maxCost) * 88
      const c = svgEl('circle', { cx: x, cy: y, r: 1.4, fill: '#fbbf24', 'vector-effect': 'non-scaling-stroke' })
      const title = svgEl('title')
      title.textContent = `${s.day} · ${fmtMoney(s.costUsd)}`
      c.appendChild(title)
      svg.appendChild(c)
    }
  }
}

// ── Token 构成环 ─────────────────────────────────────────────────────────────
function renderDonut(r) {
  const comp = r.composition || []
  const total = comp.reduce((a, x) => a + x.tokens, 0)
  const svg = $('donut')
  svg.innerHTML = ''
  const cx = 80
  const cy = 80
  const radius = 62
  const width = 17
  const circ = 2 * Math.PI * radius
  svg.appendChild(svgEl('circle', { cx, cy, r: radius, fill: 'none', stroke: '#1b1f23', 'stroke-width': width }))
  if (total > 0) {
    let offset = 0
    for (const part of comp) {
      const len = Math.max(0, (part.tokens / total) * circ - (comp.length > 1 ? 1.6 : 0))
      if (len <= 0) continue
      const c = svgEl('circle', {
        cx, cy, r: radius, fill: 'none', stroke: part.color, 'stroke-width': width,
        'stroke-dasharray': `${len} ${circ - len}`, 'stroke-dashoffset': -offset, 'stroke-linecap': 'butt',
      })
      c.appendChild(svgEl('title')).textContent = `${part.label}: ${fmtTokens(part.tokens)}`
      svg.appendChild(c)
      offset += (part.tokens / total) * circ
    }
  }
  $('donut-center-val').textContent = fmtTokens(total)
  $('donut-total').textContent = `${fmtTokens(total)} tokens`
  $('donut-legend').innerHTML = comp.length
    ? comp
        .map(
          (x) => `<div class="legend-row" title="${escAttr(x.label)} ${fmtTokens(x.tokens)} tokens"><i style="background:${x.color}"></i><span class="l-name">${esc(x.label)}</span>
          <span class="l-val"><span class="l-pct">${fmtPct(x.tokens / total)}</span></span></div>`,
        )
        .join('')
    : '<div class="empty-mini">暂无构成数据</div>'
}

// ── 耗时 ─────────────────────────────────────────────────────────────────────
function renderDuration(r) {
  const k = r.kpi
  $('duration-active').textContent = fmtDur(k.hasEvents ? k.workMs : k.activeMs)
  $('tps').textContent = k.hasEvents && k.outputTps > 0 ? `输出 ${k.outputTps < 10 ? k.outputTps.toFixed(1) : Math.round(k.outputTps)} tok/s` : '—'
  const denom = k.hasEvents ? Math.max(1, k.workMs) : Math.max(1, k.activeMs)
  const parts = k.hasEvents
    ? [
        { label: '模型等待', ms: k.llmMs, color: '#2dd4bf' },
        { label: '工具执行', ms: k.toolMs, color: '#fb923c' },
      ]
    : [{ label: '活跃', ms: k.activeMs, color: '#2dd4bf' }]
  $('duration-bar').innerHTML = parts
    .map((p) => `<i style="width:${Math.max(0, (p.ms / denom) * 100)}%;background:${p.color}" title="${p.label} ${fmtDur(p.ms)}"></i>`)
    .join('')
  $('duration-legend').innerHTML = parts
    .map(
      (p) => `<div class="legend-row"><i style="background:${p.color}"></i><span class="l-name">${p.label}</span>
      <span class="l-time">${fmtDur(p.ms)}</span><span class="l-pct">${fmtPct(p.ms / denom, 0)}</span></div>`,
    )
    .join('')
  $('duration-sub').textContent = k.hasEvents ? '模型等待 / 工具执行（并行会话累加）' : '事件索引尚未覆盖工具耗时'
}

// ── 榜单 ─────────────────────────────────────────────────────────────────────
function boardRowHtml(kind, item, index, max, large) {
  const rank = String(index + 1).padStart(2, '0')
  if (kind === 'model') {
    const active = state.model === item.key
    return `<button class="board-row${active ? ' active' : ''}" data-kind="model" data-name="${escAttr(item.key)}" title="${escAttr(item.key)}">
      <span class="rank">${rank}</span>
      <span class="b-main">
        <span class="b-name"><i class="b-dot" style="background:${colorOf(item.key, (state.report?.chartModels || []).indexOf(item.key))}"></i><code>${esc(shortModel(item.key))}</code><span class="prov">${esc(item.provider || '')}</span></span>
        <span class="b-sub">${item.calls} 次 · 命中 ${fmtPct(item.cacheHit, 0)}${item.errors ? ` · 失败 ${item.errors}` : ''}${item.unpricedCalls ? ` · 无价 ${item.unpricedCalls}` : ''}</span>
        <span class="b-row-bar"><i style="width:${Math.max(2, (item.tokens / max) * 100)}%"></i></span>
      </span>
      <span class="b-val"><b>${fmtTokens(item.tokens)}</b><span>${fmtMoney(item.costUsd)}</span></span>
    </button>`
  }
  const active = state[kind === 'tool' ? 'tool' : kind === 'cmd' ? 'cmd' : 'skill'] === item.name
  const extra = kind === 'tool' ? `${item.sessions} 个会话${item.errors ? ` · ${item.errors} 失败` : ''}` : `${item.sessions} 个会话`
  return `<button class="board-row${active ? ' active' : ''}" data-kind="${kind}" data-name="${escAttr(item.name)}" title="${escAttr(item.name)}">
    <span class="rank">${rank}</span>
    <span class="b-main">
      <span class="b-name"><i class="b-dot" style="background:${colorOf(item.name)}"></i><code>${esc(item.name)}</code></span>
      <span class="b-sub">${extra}${kind !== 'skill' ? ` · 最近 ${fmtRelative(item.last)}` : ''}</span>
      ${large ? `<span class="b-row-bar"><i style="width:${Math.max(2, (item.calls / max) * 100)}%"></i></span>` : ''}
    </span>
    <span class="b-val"><b>${item.calls} 次</b><span>${kind === 'skill' ? fmtRelative(item.last) : ''}</span></span>
  </button>`
}

function agentStatusLabel(status) {
  return status === 'running' ? '运行中' : status === 'completed' ? '已完成' : status === 'failed' ? '失败' : status === 'aborted' ? '已中断' : status || '未知'
}

function agentRowHtml(item, index, max, large) {
  const active = state.agent === item.key
  const st = item.status || 'running'
  const name = item.name || item.taskId || item.key
  return `<button class="board-row agent-row${active ? ' active' : ''}" data-kind="agent" data-name="${escAttr(item.key)}" title="${escAttr(`${name} · ${item.taskId || item.key} · ${item.sessionTitle || ''}`)}">
    <span class="rank">${String(index + 1).padStart(2, '0')}</span>
    <span class="b-main">
      <span class="b-name"><i class="st-dot st-${escAttr(st)}"></i><code>${esc(name)}</code><span class="prov">${esc(item.tool || 'subagent')}</span></span>
      <span class="b-sub">${agentStatusLabel(st)} · ${esc(item.sessionTitle || '未知会话')} · ${item.runs} 次运行 · ${item.toolCalls} 工具${item.errors ? ` · ${item.errors} 失败` : ''}</span>
      <span class="b-row-bar"><i style="width:${Math.max(2, (item.tokens / max) * 100)}%"></i></span>
    </span>
    <span class="b-val"><b>${fmtTokens(item.tokens)}</b><span>${fmtDur(item.durationMs)}</span></span>
  </button>`
}

function renderSubagents(r) {
  const list = r.subagents || []
  const k = r.kpi
  const el = $('subagent-list')
  const max = Math.max(1, ...list.map((x) => x.tokens))
  if (!list.length) {
    el.innerHTML = '<div class="empty-mini" style="grid-column:1/-1">这个范围没有 SubAgent 运行记录</div>'
  } else {
    el.innerHTML = list.slice(0, Math.max(6, state.settings.board)).map((x, i) => agentRowHtml(x, i, max, false)).join('')
  }
  const totalRuns = list.reduce((n, x) => n + x.runs, 0)
  const totalTokens = list.reduce((n, x) => n + x.tokens, 0)
  const countText = state.agent ? `筛选 <b>${k.subagentCount}</b> / 共 ${list.length}` : `共 <b>${list.length}</b>`
  $('subagent-summary').innerHTML =
    `<span>${countText} 个</span>` +
    `<span><b>${k.subagentRuns}</b> 次运行</span>` +
    `<span><b>${fmtTokens(k.subagentTokens)}</b> tokens</span>` +
    (k.tokens > 0 ? `<span>占 <b>${fmtPct(k.subagentShare)}</b></span>` : '') +
    `<span>完成 <b>${k.subagentCompleted}</b> · 中断 <b>${k.subagentFailed}</b></span>`
  $('subagent-sub').textContent = `子智能体运行 · 全窗口 ${list.length} 个 / ${totalRuns} 次运行 · 合计 ${fmtTokens(totalTokens)} tokens`
  $('subagent-sub').title = 'Token 取 agent_end.usage（运行自报）；它是总量里的切片，不与主会话相加。'
}

function renderAgentsBoard(r) {
  const el = $('board-agent-list')
  if (!el) return
  const list = r.subagents || []
  if (!list.length) {
    el.innerHTML = '<div class="empty-mini">这个范围没有 SubAgent 记录</div>'
  } else {
    const max = Math.max(1, ...list.map((x) => x.tokens))
    el.innerHTML = list.slice(0, 50).map((x, i) => agentRowHtml(x, i, max, true)).join('')
  }
  const total = list.reduce((n, x) => n + x.tokens, 0)
  $('board-agent-total').textContent = `${list.length} 个 · ${fmtTokens(total)}`
}

function renderBoardCard(id, list, kind, limit) {
  const el = $(id)
  if (!el) return
  if (!list?.length) {
    el.innerHTML = `<div class="empty-mini">${kind === 'skill' ? '还没有技能加载记录' : kind === 'cmd' ? '还没有命令执行记录' : '还没有工具调用记录'}</div>`
    return
  }
  const items = list.slice(0, limit)
  const max = Math.max(1, ...list.map((x) => (kind === 'model' ? x.tokens : x.calls)))
  el.innerHTML = items.map((x, i) => boardRowHtml(kind, x, i, max, false)).join('')
}

function renderBoardsPage(r) {
  const board = (id, list, kind) => {
    const el = $(id)
    if (!el) return
    if (!list?.length) {
      el.innerHTML = '<div class="empty-mini">这个范围还没有记录</div>'
      return
    }
    const max = Math.max(1, ...list.map((x) => (kind === 'model' ? x.tokens : x.calls)))
    el.innerHTML = list.slice(0, 50).map((x, i) => boardRowHtml(kind, x, i, max, true)).join('')
  }
  board('board-model-list', r.models, 'model')
  board('board-tool-list', r.tools, 'tool')
  board('board-cmd-list', r.commands, 'cmd')
  board('board-skill-list', r.skills, 'skill')
  renderAgentsBoard(r)
  $('board-model-total').textContent = `${r.models.length} 个模型`
  $('board-tool-total').textContent = `${r.tools.length} 个工具`
  $('board-cmd-total').textContent = `${r.commands.length} 个程序`
  $('board-skill-total').textContent = `${r.skills.length} 个技能`
  const k = r.kpi
  $('boards-totals').innerHTML = `
    <div><b>${fmtTokens(k.tokens)}</b>Tokens</div>
    <div><b>${fmtMoney(k.costUsd)}</b>花费</div>
    <div><b>${k.calls}</b>调用</div>
    <div><b>${k.sessions}</b>会话</div>
    <div><b>${fmtTokens(k.subagentTokens)}</b>SubAgent</div>`
}

// ── 热力图 ───────────────────────────────────────────────────────────────────
function renderHeat(r) {
  const days = r.heat || []
  const grid = $('heat-grid')
  const months = $('heat-months')
  if (!days.length) {
    grid.innerHTML = ''
    months.innerHTML = ''
    return
  }
  const max = Math.max(1, ...days.map((d) => d.tokens))
  const levelOf = (v) => {
    if (!v) return 0
    const q = v / max
    if (q <= 0.12) return 1
    if (q <= 0.35) return 2
    if (q <= 0.68) return 3
    return 4
  }
  const first = new Date(days[0].day + 'T12:00:00')
  const offset = (first.getDay() + 6) % 7 // 周一 = 0
  const cells = Array.from({ length: offset }, () => null).concat(days)
  while (cells.length % 7 !== 0) cells.push(null)
  const weeks = []
  for (let i = 0; i < cells.length; i += 7) weeks.push(cells.slice(i, i + 7))
  grid.style.gridTemplateColumns = `repeat(${weeks.length}, minmax(6px, 1fr))`
  grid.innerHTML = weeks
    .flat()
    .map((d) => {
      if (!d) return '<span class="heat-cell" style="visibility:hidden"></span>'
      const sel = state.range === `day:${d.day}` ? ' sel' : ''
      return `<button class="heat-cell l${levelOf(d.tokens)}${sel}" data-day="${d.day}" title="${d.day} · ${fmtTokens(d.tokens)} tokens"></button>`
    })
    .join('')
  // 月份标签：每周取第一个非空日，月份变化时打一个标签。
  months.style.gridTemplateColumns = `repeat(${weeks.length}, minmax(6px, 1fr))`
  let lastMonth = -1
  const labels = []
  weeks.forEach((week, i) => {
    const d = week.find(Boolean)
    if (!d) return
    const m = new Date(d.day + 'T12:00:00').getMonth() + 1
    if (m !== lastMonth) {
      labels.push(`<span style="grid-column:${i + 1}">${m}月</span>`)
      lastMonth = m
    }
  })
  months.innerHTML = labels.join('')
  const activeDays = days.filter((d) => d.tokens > 0).length
  $('heat-streak').textContent = `${activeDays} 天活跃`
  $('heat-sub').textContent = `${days[0].day} – ${days[days.length - 1].day} · 点击筛选`
  $('heat-tip').textContent = '点击任意格子查看当天'
}

// ── Context Composition ─────────────────────────────────────────────────────
function renderComposition(r) {
  const comp = r.composition || []
  const total = comp.reduce((a, x) => a + x.tokens, 0)
  $('comp-bar').innerHTML = comp
    .map((x) => `<i style="width:${(x.tokens / total) * 100}%;background:${x.color}" title="${x.label} ${fmtTokens(x.tokens)}"></i>`)
    .join('')
  $('comp-list').innerHTML = comp.length
    ? comp
        .map(
          (x) => `<div class="legend-row"><i style="background:${x.color}"></i><span class="l-name">${esc(x.label)}</span>
          <span class="l-val"><b>${fmtTokens(x.tokens)}</b><span class="l-pct">${fmtPct(x.tokens / total)}</span></span></div>`,
        )
        .join('')
    : '<div class="empty-mini">这个范围还没有用量</div>'
  const ws = (r.workspaces || []).slice(0, 5)
  $('comp-ws').innerHTML = ws.length
    ? `<div class="comp-ws-title">按工作区</div>` +
      ws
        .map(
          (w) => `<div class="comp-ws-row"><span title="${escAttr(w.path)}">${esc(w.name)}</span><span>${fmtTokens(w.tokens)} · ${w.sessions} 会话</span></div>`,
        )
        .join('')
    : ''
}

// ── 工作区 Token 汇总（2026-12）─────────────────────────────────────────────
// 这是「按工作区看用量」的唯一口径，服务端 workspaceSummary 已经算好全部数字，
// 前端只做排版（占比条 / 7 天走势 / 实收与清单价的选择）。筛选交互与榜单同一条纪律：
// 点一行切换该工作区；再点同一行取消 —— 表本身不受 workspace 筛选影响，所以点得回来。
function wsCostSub(w) {
  if (w.billedUsd > 0 && w.listUsd > w.billedUsd + 1e-9) return `清单 ${fmtMoney(w.listUsd)}`
  if (w.billedUsd > 0) return `实收 ${fmtMoney(w.billedUsd)}`
  if (w.listUsd > 0) return `配额内 · 清单 ${fmtMoney(w.listUsd)}`
  return w.unpricedCalls ? `${w.unpricedCalls} 次无价` : '—'
}

/** 已筛选但本范围没有用量的工作区：补一行 0 值，否则表里没有它、也就点不回来。 */
function wsEmptyRow(path) {
  const label = path.split('/').filter(Boolean).pop() || path
  return {
    path, name: label, label,
    tokens: 0, input: 0, output: 0, reasoning: 0, cacheRead: 0, cacheWrite: 0, uncachedInput: 0,
    costUsd: 0, billedUsd: 0, listUsd: 0, calls: 0, retries: 0, pricedCalls: 0, unpricedCalls: 0,
    sessions: 0, cacheHit: 0, avgTokensPerCall: 0, share: 0, firstTs: 0, lastTs: 0,
    models: [], modelMain: '', spark: [],
  }
}

/** 汇总表 / 下拉框共用的行集：服务端全量 + （必要时）当前筛选的空行。 */
function workspaceList(r) {
  const list = (r?.workspaces || []).slice()
  if (state.workspace && !list.some((w) => w.path === state.workspace)) list.push(wsEmptyRow(state.workspace))
  return list
}

function wsSparkHtml(spark, max) {
  const days = 7
  const arr = Array.isArray(spark) ? spark.slice(-days) : []
  while (arr.length < days) arr.unshift(0)
  const bars = arr
    .map((v, i) => {
      const d = dayKeyLocal(new Date(Date.now() - (days - 1 - i) * 86_400_000))
      const h = v > 0 ? Math.max(8, (v / max) * 100) : 8
      return `<i class="${v > 0 ? '' : 'zero'}" style="height:${h}%" title="${d} · ${fmtTokens(v)}"></i>`
    })
    .join('')
  return `<span class="ws-spark" title="近 7 天 Token">${bars}</span>`
}

function wsRowHtml(w, maxSpark) {
  const active = !!w.path && state.workspace === w.path
  const share = Math.max(0, Math.min(100, (Number(w.share) || 0) * 100))
  return `<button class="ws-row${active ? ' active' : ''}" data-workspace="${escAttr(w.path || '')}" title="${escAttr(w.path || '未记录工作区')}">
    <span class="ws-name"><b>${esc(w.label || w.name || '未记录工作区')}</b><span class="ws-path">${esc(w.path || '—')}</span></span>
    <span class="ws-share"><span class="ws-bar"><i style="width:${share}%"></i></span><span>${fmtPct(w.share, 0)}</span></span>
    <span class="ws-metric ws-c-tokens"><b>${fmtTokens(w.tokens)}</b><span>入 ${fmtTokens(w.input)} · 出 ${fmtTokens(w.output)}</span></span>
    <span class="ws-metric ws-c-cost"><b>${fmtMoney(w.costUsd)}</b><span>${wsCostSub(w)}</span></span>
    <span class="ws-metric ws-c-calls"><b>${w.sessions} 会话</b><span>${w.calls ? `${w.calls} 次调用` : '本范围无用量'}</span></span>
    <span class="ws-metric ws-c-hit"><b>${w.input > 0 ? fmtPct(w.cacheHit, 0) : '—'}</b><span>缓存 ${fmtTokens(w.cacheRead)}</span></span>
    <span class="ws-metric ws-c-last"><b>${fmtRelative(w.lastTs)}</b>${wsSparkHtml(w.spark, maxSpark)}</span>
  </button>`
}

function renderWorkspaces(r) {
  const list = workspaceList(r)
  const maxSpark = Math.max(1, ...list.flatMap((w) => w.spark || []))
  const html = list.length ? list.map((w) => wsRowHtml(w, maxSpark)).join('') : '<div class="empty-mini">这个范围还没有工作区用量</div>'
  for (const id of ['ws-list', 'board-ws-list']) {
    const el = $(id)
    if (el) el.innerHTML = html
  }
  const tokens = list.reduce((a, w) => a + w.tokens, 0)
  const cost = list.reduce((a, w) => a + w.costUsd, 0)
  const sessions = list.reduce((a, w) => a + w.sessions, 0)
  const totals = `${(r.workspaces || []).length} 个工作区 · ${fmtTokens(tokens)} · ${fmtMoney(cost)} · ${sessions} 会话`
  const current = list.find((w) => w.path === state.workspace)
  const sub = state.workspace
    ? `已筛选 ${current?.label || state.workspace} · 点同一行取消 / 点另一行切换`
    : '按计费 Token 排序 · 点一行按工作区筛选'
  if ($('ws-total')) $('ws-total').textContent = totals
  if ($('ws-sub')) $('ws-sub').textContent = sub
  if ($('board-ws-total')) $('board-ws-total').textContent = `${list.length} 个 · ${fmtTokens(tokens)}`
  if ($('board-ws-sub')) $('board-ws-sub').textContent = sub
}

function toggleWorkspace(path) {
  // 点当前行 = 取消（与热力图「再点一次回到 7 天」同一条交互）。
  state.workspace = path && state.workspace !== path ? path : ''
  state.limit = 8
  void load()
}

// ── 会话 ─────────────────────────────────────────────────────────────────────
function sessionsView(r) {
  const q = state.search.trim().toLowerCase()
  let list = (r.sessions || []).filter((s) => {
    if (!q) return true
    return `${s.title} ${s.workspace} ${s.modelMain} ${s.topTools.map((t) => t.name).join(' ')}`.toLowerCase().includes(q)
  })
  const key = state.sort
  list = [...list].sort((a, b) => {
    if (key === 'tokens') return b.tokens - a.tokens
    if (key === 'context') return b.maxInput - a.maxInput
    if (key === 'cost') return b.costUsd - a.costUsd
    if (key === 'duration') return b.durationMs - a.durationMs
    if (key === 'workspace') {
      const w = String(a.workspaceName || '').localeCompare(String(b.workspaceName || ''))
      return w || b.lastTs - a.lastTs
    }
    return b.lastTs - a.lastTs
  })
  return list
}

function sessionCardHtml(s, max) {
  return `<button class="session-card" data-session="${escAttr(s.id)}" title="${escAttr(s.title)}">
    <span class="session-title">${esc(s.title)}</span>
    <span class="session-ws" title="${escAttr(s.workspace)}">${esc(s.workspaceName || s.workspace || '未知工作区')}</span>
    <span class="session-stats"><span><b>${fmtTokens(s.tokens)}</b> tokens</span><span>${fmtMoney(s.costUsd)}</span><span>${s.calls} 次</span></span>
    <span class="session-meta">
      ${s.modelMain ? `<span class="chip">${esc(shortModel(s.modelMain))}</span>` : ''}
      ${s.topTools[0] ? `<span class="chip">${esc(s.topTools[0].name)} ×${s.topTools[0].calls}</span>` : ''}
      ${s.topSkills[0] ? `<span class="chip">${esc(s.topSkills[0].name)}</span>` : ''}
      ${s.subagentCount ? `<span class="chip">子代理 ×${s.subagentCount}</span>` : ''}
    </span>
    <span class="session-bar"><i style="width:${Math.max(2, (s.tokens / max) * 100)}%"></i></span>
    <span class="session-foot"><span>${fmtDur(s.durationMs)}</span><span>${fmtRelative(s.lastTs)}</span></span>
  </button>`
}

function renderSessions(r) {
  const all = sessionsView(r)
  const max = Math.max(1, ...all.map((s) => s.tokens))
  const list = all.slice(0, state.limit)
  const grid = $('session-grid')
  if (!all.length) {
    grid.innerHTML = '<div class="empty-mini" style="grid-column:1/-1">没有匹配的会话</div>'
  } else if (state.sort === 'workspace') {
    // 按工作区分组：组头占满整行，卡片仍复用同一张卡（搜索/限制已在 all 上做过）。
    const groups = new Map()
    for (const s of list) {
      const key = s.workspaceName || s.workspace || '未知工作区'
      if (!groups.has(key)) groups.set(key, [])
      groups.get(key).push(s)
    }
    grid.innerHTML = [...groups.entries()]
      .map(([name, rows]) => {
        const total = rows.reduce((a, s) => a + s.tokens, 0)
        return `<div class="session-group-title" style="grid-column:1/-1"><span>${esc(name)}</span><span>${rows.length} 个会话 · ${fmtTokens(total)} tokens</span></div>` + rows.map((s) => sessionCardHtml(s, max)).join('')
      })
      .join('')
  } else {
    grid.innerHTML = list.map((s) => sessionCardHtml(s, max)).join('')
  }
  const sub = state.tool
    ? `含工具 ${state.tool} · ${all.length} 个会话`
    : state.cmd
      ? `含命令 ${state.cmd} · ${all.length} 个会话`
      : state.skill
        ? `含技能 ${state.skill} · ${all.length} 个会话`
        : state.agent
          ? `含子代理 ${(state.report?.subagents || []).find((x) => x.key === state.agent)?.name || state.agent} · ${all.length} 个会话`
          : state.model
            ? `模型 ${shortModel(state.model)} · ${all.length} 个会话`
            : state.sort === 'workspace'
            ? `按工作区分组 · ${all.length} 个会话`
            : `${all.length} 个会话 · 点击卡片看详情`
  $('sessions-sub').textContent = sub
  $('session-more').hidden = all.length <= state.limit
  $('session-more').textContent = `显示更多（还剩 ${Math.max(0, all.length - state.limit)} 个）`
}

// ── 会话详情抽屉 ─────────────────────────────────────────────────────────────
function openSession(id) {
  state.selected = id
  renderSelected()
  $('drawer').hidden = false
  $('drawer-scrim').hidden = false
}

function closeSession() {
  state.selected = ''
  $('drawer').hidden = true
  $('drawer-scrim').hidden = true
}

function renderSelected() {
  const id = state.selected
  if (!id || !state.report) return
  const s = (state.report.sessions || []).find((x) => x.id === id)
  if (!s) return closeSession()
  $('drawer-title').textContent = s.title
  $('drawer-path').textContent = s.workspace || '—'
  const comps = [
    { label: '缓存读取', tokens: s.cacheRead, color: '#2dd4bf' },
    { label: '输入未命中', tokens: s.uncachedInput, color: '#38bdf8' },
    { label: '缓存写入', tokens: s.cacheWrite, color: '#a78bfa' },
    { label: '推理', tokens: s.reasoning, color: '#fbbf24' },
    { label: '回答', tokens: Math.max(0, s.output - s.reasoning), color: '#fb923c' },
  ].filter((x) => x.tokens > 0)
  const total = comps.reduce((a, x) => a + x.tokens, 0) || 1
  const topTools = s.topTools || []
  const maxTool = Math.max(1, ...topTools.map((t) => t.calls))
  const subs = s.subagents || []
  const shownSubs = subs.slice(0, 8)
  $('drawer-body').innerHTML = `
    <div class="drawer-stats">
      <div class="drawer-stat"><span>TOKENS</span><b>${fmtTokens(s.tokens)}</b></div>
      <div class="drawer-stat"><span>花费</span><b>${fmtMoney(s.costUsd)}</b></div>
      <div class="drawer-stat"><span>调用</span><b>${s.calls}</b></div>
      <div class="drawer-stat"><span>输入</span><b>${fmtTokens(s.input)}</b></div>
      <div class="drawer-stat"><span>输出</span><b>${fmtTokens(s.output)}</b></div>
      <div class="drawer-stat"><span>缓存命中</span><b>${fmtPct(s.cacheHit, 1)}</b></div>
      <div class="drawer-stat"><span>时长</span><b>${fmtDur(s.durationMs)}</b></div>
      <div class="drawer-stat"><span>峰值上下文</span><b>${fmtTokens(s.maxInput)}</b></div>
      <div class="drawer-stat"><span>最近</span><b style="font-size:11px">${fmtRelative(s.lastTs)}</b></div>
    </div>
    <div class="drawer-section">
      <h4>TOKEN 构成</h4>
      ${comps
        .map(
          (x) => `<div class="drawer-bar-row"><span>${x.label}</span><span>${fmtTokens(x.tokens)} · ${fmtPct(x.tokens / total)}</span><span class="mini-track"><i style="width:${(x.tokens / total) * 100}%;background:${x.color}"></i></span></div>`,
        )
        .join('')}
    </div>
    <div class="drawer-section">
      <h4>工具（Top ${topTools.length}）</h4>
      ${
        topTools.length
          ? topTools
              .map(
                (t) => `<div class="drawer-bar-row"><span>${esc(t.name)}</span><span>${t.calls} 次${t.errors ? ` · ${t.errors} 失败` : ''}</span><span class="mini-track"><i style="width:${(t.calls / maxTool) * 100}%"></i></span></div>`,
              )
              .join('')
          : '<div class="empty-mini">没有工具事件</div>'
      }
    </div>
    <div class="drawer-section">
      <h4>SUBAGENT（${subs.length}）</h4>
      ${
        subs.length
          ? shownSubs
              .map(
                (a) => `<button class="drawer-bar-row agent-drawer-row" data-agent="${escAttr(a.key)}" title="点击按这个 SubAgent 筛选">
                <span><i class="st-dot st-${escAttr(a.status || 'running')}" style="margin-right:5px"></i>${esc(a.name)}</span>
                <span>${agentStatusLabel(a.status)} · ${fmtTokens(a.tokens)} · ${fmtDur(a.durationMs)}</span>
              </button>`,
              )
              .join('')
          : '<div class="empty-mini">没有 SubAgent 事件</div>'
      }
      ${subs.length > shownSubs.length ? `<button class="more-btn" id="drawer-more-subagents">还有 ${subs.length - shownSubs.length} 个 · 查看排行榜</button>` : ''}
    </div>
    <div class="drawer-section">
      <h4>命令 / 技能</h4>
      ${
        s.topCmds?.length || s.topSkills?.length
          ? `<div class="b-sub" style="white-space:normal;line-height:1.9">${[
              ...(s.topCmds || []).map((c) => `命令 ${esc(c.name)} ×${c.calls}`),
              ...(s.topSkills || []).map((c) => `技能 ${esc(c.name)} ×${c.calls}`),
            ].join(' · ')}</div>`
          : '<div class="empty-mini">没有命令 / 技能事件</div>'
      }
    </div>
    <div class="drawer-section">
      <h4>模型</h4>
      ${(s.models || [])
        .map((m) => `<div class="drawer-bar-row"><span>${esc(shortModel(m.key))}</span><span>${fmtTokens(m.tokens)}</span></div>`)
        .join('') || '<div class="empty-mini">—</div>'}
    </div>
    <div class="drawer-id"><code>${esc(s.id)}</code><span>${new Date(s.firstTs).toLocaleString()} → ${new Date(s.lastTs).toLocaleTimeString()}</span></div>
    <div class="drawer-actions">
      <button class="ghost-btn" id="copy-session">复制会话 ID</button>
      <button class="ghost-btn" id="copy-summary">复制摘要</button>
    </div>`
  $('drawer-body').querySelectorAll('[data-agent]').forEach((b) => {
    b.onclick = () => {
      const key = b.dataset.agent
      closeSession()
      setFilter('agent', key)
    }
  })
  const moreSubs = $('drawer-more-subagents')
  if (moreSubs) moreSubs.onclick = () => { closeSession(); location.hash = '#/leaderboards' }
  $('copy-session').onclick = () => copyText(s.id)
  $('copy-summary').onclick = () =>
    copyText(
      `${s.title}\n${s.workspace}\n${fmtTokens(s.tokens)} tokens · ${fmtMoney(s.costUsd)} · ${s.calls} 次调用 · 命中 ${fmtPct(s.cacheHit)}\n模型：${s.models.map((m) => m.key).join(', ')}`,
    )
}

async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text)
    toast('已复制')
  } catch {
    toast('复制失败：剪贴板不可用')
  }
}

// ── 筛选 / 路由 / 设置 ───────────────────────────────────────────────────────
function renderActiveFilters() {
  const chips = []
  if (state.range.startsWith('day:')) chips.push({ key: 'range', label: `日期 · ${state.range.slice(4)}` })
  if (state.workspace) {
    const w = (state.report?.workspaces || []).find((x) => x.path === state.workspace)
    chips.push({ key: 'workspace', label: `工作区 · ${w?.label || state.workspace}` })
  }
  if (state.model) chips.push({ key: 'model', label: `模型 · ${shortModel(state.model)}` })
  if (state.tool) chips.push({ key: 'tool', label: `工具 · ${state.tool}` })
  if (state.cmd) chips.push({ key: 'cmd', label: `命令 · ${state.cmd}` })
  if (state.skill) chips.push({ key: 'skill', label: `技能 · ${state.skill}` })
  if (state.agent) {
    const a = (state.report?.subagents || []).find((x) => x.key === state.agent)
    chips.push({ key: 'agent', label: `SubAgent · ${a?.name || state.agent}` })
  }
  $('active-filters').innerHTML = chips
    .map((c) => `<span class="chip-filter">${esc(c.label)}<button data-clear="${c.key}" title="清除">×</button></span>`)
    .join('')
}

function setFilter(kind, name) {
  if (kind === 'range') state.range = '7'
  else if (state[kind] === name) state[kind] = ''
  else {
    state.model = ''
    state.tool = ''
    state.cmd = ''
    state.skill = ''
    state[kind] = name
  }
  state.limit = 8
  void load()
}

function applyRoute() {
  const hash = String(location.hash || '')
  state.route = hash.includes('/leaderboards') ? 'leaderboards' : 'overview'
  document.body.dataset.route = state.route
  const seg = $('range-seg')
  for (const b of seg.querySelectorAll('button')) b.classList.toggle('active', b.dataset.range === state.range)
  if (state.route === 'leaderboards') window.scrollTo(0, 0)
}

function openSettings() {
  const s = state.settings
  $('set-range').value = s.range
  $('set-currency').value = s.currency
  $('set-rate').value = String(s.rate)
  $('set-rate').disabled = s.currency !== 'CNY'
  $('set-board').value = String(s.board)
  $('set-refresh').value = String(s.refresh)
  $('settings-modal').hidden = false
  $('settings-scrim').hidden = false
}

function closeSettings() {
  $('settings-modal').hidden = true
  $('settings-scrim').hidden = true
}

function saveSettings() {
  const s = {
    range: $('set-range').value,
    currency: $('set-currency').value,
    rate: Math.max(0.01, Number($('set-rate').value) || 7.2),
    board: Number($('set-board').value) || 12,
    refresh: Number($('set-refresh').value) || 0,
  }
  state.settings = s
  localStorage.setItem(SETTINGS_KEY, JSON.stringify(s))
  if (!state.range.startsWith('day:')) state.range = s.range
  closeSettings()
  startAutoRefresh()
  render()
  toast('设置已保存')
}

let refreshTimer = 0
function startAutoRefresh() {
  clearInterval(refreshTimer)
  const sec = Number(state.settings.refresh) || 0
  if (sec > 0) {
    refreshTimer = setInterval(() => {
      if (document.visibilityState === 'visible') void load({ quiet: true })
    }, sec * 1000)
  }
}

let toastTimer = 0
function toast(msg) {
  const el = $('toast')
  el.textContent = msg
  el.hidden = false
  clearTimeout(toastTimer)
  toastTimer = setTimeout(() => { el.hidden = true }, 1800)
  try {
    const p = window.haiHost?.command?.('ui.toast', { text: msg })
    p?.catch?.(() => {})
  } catch {
    // 普通浏览器里没有宿主：本地 toast 已经给出反馈
  }
}

// ── 事件绑定 ─────────────────────────────────────────────────────────────────
function bind() {
  $('range-seg').addEventListener('click', (e) => {
    const b = e.target.closest('button[data-range]')
    if (!b) return
    state.range = b.dataset.range
    state.limit = 8
    void load()
  })
  $('workspace-select').addEventListener('change', (e) => {
    state.workspace = e.target.value
    state.limit = 8
    void load()
  })
  $('refresh-btn').addEventListener('click', () => void load())
  $('error-retry').addEventListener('click', () => void load())
  $('settings-btn').addEventListener('click', openSettings)
  $('settings-close').addEventListener('click', closeSettings)
  $('settings-cancel').addEventListener('click', closeSettings)
  $('settings-save').addEventListener('click', saveSettings)
  $('settings-scrim').addEventListener('click', closeSettings)
  $('set-currency').addEventListener('change', (e) => {
    $('set-rate').disabled = e.target.value !== 'CNY'
  })

  $('export-btn').addEventListener('click', () => {
    const a = document.createElement('a')
    a.href = `/api/export?${query().toString()}`
    a.download = 'context-insights.csv'
    document.body.appendChild(a)
    a.click()
    a.remove()
    toast('已导出会话 CSV')
  })

  $('active-filters').addEventListener('click', (e) => {
    const b = e.target.closest('[data-clear]')
    if (!b) return
    // 工作区是独立维度（下拉框 / 汇总表都写它），清它不该顺手清掉模型/工具这些筛选。
    if (b.dataset.clear === 'workspace') {
      state.workspace = ''
      state.limit = 8
      void load()
      return
    }
    setFilter(b.dataset.clear, '')
  })

  for (const id of ['ws-list', 'board-ws-list']) {
    $(id)?.addEventListener('click', (e) => {
      const row = e.target.closest('[data-workspace]')
      if (!row) return
      toggleWorkspace(row.dataset.workspace || '')
    })
  }

  $('heat-grid').addEventListener('click', (e) => {
    const b = e.target.closest('[data-day]')
    if (!b) return
    const next = `day:${b.dataset.day}`
    state.range = state.range === next ? '7' : next
    state.limit = 8
    void load()
  })

  for (const id of ['model-list', 'skills-list', 'tools-list', 'cmds-list', 'subagent-list', 'board-model-list', 'board-tool-list', 'board-cmd-list', 'board-skill-list', 'board-agent-list']) {
    $(id)?.addEventListener('click', (e) => {
      const row = e.target.closest('[data-kind]')
      if (!row) return
      setFilter(row.dataset.kind, row.dataset.name)
    })
  }

  $('session-search').addEventListener('input', (e) => {
    state.search = e.target.value
    state.limit = 8
    if (state.report) renderSessions(state.report)
  })
  $('session-sort').addEventListener('change', (e) => {
    state.sort = e.target.value
    state.limit = 8
    if (state.report) renderSessions(state.report)
  })
  $('session-grid').addEventListener('click', (e) => {
    const b = e.target.closest('[data-session]')
    if (b) openSession(b.dataset.session)
  })
  $('session-more').addEventListener('click', () => {
    state.limit += 8
    if (state.report) renderSessions(state.report)
  })

  $('drawer-close').addEventListener('click', closeSession)
  $('drawer-scrim').addEventListener('click', closeSession)

  $('clear-cache').addEventListener('click', async () => {
    const btn = $('clear-cache')
    btn.disabled = true
    $('cache-hint').textContent = '正在重建事件索引…'
    try {
      const res = await fetch('/api/cache/clear', { cache: 'no-store' })
      const data = await res.json()
      $('cache-hint').textContent = data.ok ? `已重建 ${data.files} 个文件` : `重建失败：${data.detail || data.error}`
      toast(data.ok ? '事件索引已重建' : '索引重建失败')
      await load({ quiet: true })
    } catch (e) {
      $('cache-hint').textContent = `重建失败：${String(e)}`
    } finally {
      btn.disabled = false
    }
  })

  window.addEventListener('hashchange', () => {
    applyRoute()
    if (state.report) {
      renderBoardsPage(state.report)
      renderActiveFilters()
    }
  })

  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return
    if (!$('settings-modal').hidden) return closeSettings()
    if (!$('drawer').hidden) return closeSession()
  })
}

// ── 启动 ─────────────────────────────────────────────────────────────────────
function boot() {
  if (window.haiHost) $('host-dot').classList.add('on')
  bind()
  applyRoute()
  startAutoRefresh()
  void load()
}

boot()
