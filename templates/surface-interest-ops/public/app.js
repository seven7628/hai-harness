// app.js —— 兴趣卡运营台的页面逻辑（无构建，浏览器直接跑）。
//
// 三条约定：
//   1. 数字只来自 /api/*，前端不补零、不估算；CLI 说没有就画空状态。
//   2. 不可逆动作（送审 / 撤回）走确认弹窗，确认后才带 confirm:true 发给服务端。
//   3. 示例数据（?demo=1）永远带「示例数据」横幅，不与真实数据同形。

const APP = 'interest-ops'
const store = {
  get(key, dflt) {
    try {
      const v = localStorage.getItem(`${APP}:${key}`)
      return v === null ? dflt : JSON.parse(v)
    } catch {
      return dflt
    }
  },
  set(key, v) {
    try {
      localStorage.setItem(`${APP}:${key}`, JSON.stringify(v))
    } catch {}
  },
}

const state = {
  range: store.get('range', '7d'),
  overview: null,
  detail: null,
  loading: false,
  error: null,
  demo: new URLSearchParams(location.search).get('demo') === '1',
}

const root = document.getElementById('app')
const modalEl = document.getElementById('modal')
const toastEl = document.getElementById('toast')

// ── DOM helpers ────────────────────────────────────────────────────────────

function el(tag, props, ...kids) {
  const node = document.createElement(tag)
  for (const [k, v] of Object.entries(props || {})) {
    if (v === null || v === undefined || v === false) continue
    if (k === 'class') node.className = v
    else if (k === 'text') node.textContent = v
    else if (k === 'html') node.innerHTML = v
    else if (k.startsWith('on')) node.addEventListener(k.slice(2).toLowerCase(), v)
    else if (k === 'dataset') Object.assign(node.dataset, v)
    else node.setAttribute(k, v === true ? '' : String(v))
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue
    node.append(kid instanceof Node ? kid : document.createTextNode(String(kid)))
  }
  return node
}

const svgNS = 'http://www.w3.org/2000/svg'
function svg(tag, attrs, ...kids) {
  const node = document.createElementNS(svgNS, tag)
  for (const [k, v] of Object.entries(attrs || {})) node.setAttribute(k, String(v))
  for (const kid of kids.flat()) if (kid) node.append(kid)
  return node
}

// ── 格式化 ──────────────────────────────────────────────────────────────────

function fmtCount(n) {
  if (n === null || n === undefined) return '—'
  if (n >= 1e8) return `${(n / 1e8).toFixed(2)}亿`
  if (n >= 1e4) return `${(n / 1e4).toFixed(n >= 1e6 ? 0 : 1)}万`
  return String(Math.round(n))
}
function fmtRatio(v) {
  if (v === null || v === undefined) return '—'
  return `${(v * 100).toFixed(v < 0.01 ? 2 : 1)}%`
}
function fmtSeconds(v) {
  if (v === null || v === undefined) return '—'
  if (v < 60) return `${v.toFixed(1)}s`
  return `${Math.floor(v / 60)}m${Math.round(v % 60)}s`
}
function fmtValue(m) {
  if (!m || m.hasData === false || m.value === null || m.value === undefined) return '暂无数据'
  if (m.unit === 'ratio') return fmtRatio(Number(m.value))
  if (m.unit === 'second') return fmtSeconds(Number(m.value))
  return fmtCount(Number(m.value))
}

/** 环比：只表示涨跌；颜色由 riseIsGood 决定。|x| > 10 视为「上一时段几乎没数」。 */
function contrastNode(c, riseIsGood) {
  if (c === null || c === undefined || Number.isNaN(c)) {
    return el('span', { class: 'contrast flat', text: '—' })
  }
  if (Math.abs(c) > 10) {
    return el('span', { class: 'contrast flat', text: '无法比较' })
  }
  const up = c > 0.0005
  const down = c < -0.0005
  const good = up ? riseIsGood : down ? !riseIsGood : false
  const flat = !up && !down
  const cls = flat ? 'flat' : good ? 'good' : 'bad'
  const arrow = flat ? '→' : up ? '↑' : '↓'
  return el('span', { class: `contrast ${cls}`, text: `${arrow} ${Math.abs(c * 100).toFixed(1)}%` })
}

// ── 图表 ────────────────────────────────────────────────────────────────────

function sparkline(points, w = 88, h = 26) {
  if (!points || points.length < 2) return el('span', { class: 'num dim', text: '—' })
  const vals = points.map((p) => p.value)
  const min = Math.min(...vals)
  const max = Math.max(...vals)
  const span = max - min || 1
  const step = w / (points.length - 1)
  const d = points
    .map((p, i) => `${i === 0 ? 'M' : 'L'}${(i * step).toFixed(1)},${(h - ((p.value - min) / span) * (h - 4) - 2).toFixed(1)}`)
    .join(' ')
  const area = `${d} L${w},${h} L0,${h} Z`
  return svg('svg', { class: 'spark', viewBox: `0 0 ${w} ${h}`, preserveAspectRatio: 'none' },
    svg('path', { class: 'area', d: area }),
    svg('path', { d }),
  )
}

function lineChart(points) {
  if (!points || points.length < 2) {
    return el('div', { class: 'skeleton', text: '还没有按天趋势' })
  }
  const W = 720
  const H = 180
  const PAD = { l: 40, r: 8, t: 10, b: 22 }
  const vals = points.map((p) => p.value)
  const max = Math.max(...vals, 1)
  const min = Math.min(...vals, 0)
  const span = max - min || 1
  const x = (i) => PAD.l + (i * (W - PAD.l - PAD.r)) / Math.max(points.length - 1, 1)
  const y = (v) => PAD.t + (H - PAD.t - PAD.b) * (1 - (v - min) / span)
  const d = points.map((p, i) => `${i === 0 ? 'M' : 'L'}${x(i).toFixed(1)},${y(p.value).toFixed(1)}`).join(' ')
  const area = `${d} L${x(points.length - 1)},${H - PAD.b} L${x(0)},${H - PAD.b} Z`
  const ticks = [min, min + span / 2, max].map((v) =>
    svg('text', { class: 'axis', x: 2, y: y(v) + 3 }, fmtCount(v)),
  )
  const grids = [0, 0.5, 1].map((t) =>
    svg('line', { class: 'grid', x1: PAD.l, x2: W - PAD.r, y1: PAD.t + t * (H - PAD.t - PAD.b), y2: PAD.t + t * (H - PAD.t - PAD.b) }),
  )
  // 首尾两个标签贴边，用 start/end 对齐，否则会被 viewBox 裁掉半个日期。
  const labels = [points[0], points[Math.floor(points.length / 2)], points[points.length - 1]].map((p) => {
    const i = points.indexOf(p)
    const last = i === points.length - 1
    return svg(
      'text',
      { class: 'axis', x: x(i), y: H - 6, 'text-anchor': i === 0 ? 'start' : last ? 'end' : 'middle' },
      p.day,
    )
  })
  return el('div', { class: 'chart' },
    svg('svg', { viewBox: `0 0 ${W} ${H}`, preserveAspectRatio: 'none' },
      ...grids, ...ticks, ...labels,
      svg('path', { class: 'fill', d: area }),
      svg('path', { class: 'line', d }),
    ),
  )
}

// ── 数据 ────────────────────────────────────────────────────────────────────

async function getJson(url) {
  const r = await fetch(url, { headers: { accept: 'application/json' } })
  const body = await r.json().catch(() => ({ ok: false, message: `HTTP ${r.status}` }))
  return body
}

async function postJson(url, payload) {
  const r = await fetch(url, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify(payload),
  })
  return r.json().catch(() => ({ ok: false, message: `HTTP ${r.status}` }))
}

function demoQs() {
  return state.demo ? '&demo=1' : ''
}

async function loadOverview({ silent = false } = {}) {
  if (!silent) {
    state.loading = true
    render()
  }
  try {
    const d = await getJson(`/api/overview?range=${state.range}${demoQs()}`)
    state.overview = d
    state.error = d.ok ? null : d.message || '加载失败'
  } catch (e) {
    state.error = String(e.message || e)
  } finally {
    state.loading = false
    render()
  }
}

async function loadDetail(id, { silent = false } = {}) {
  if (!silent) {
    state.loading = true
    state.detail = null
    render()
  }
  try {
    const d = await getJson(`/api/card/${encodeURIComponent(id)}?range=${state.range}${demoQs()}`)
    state.detail = d
    state.error = d.ok ? null : d.message || '加载失败'
  } catch (e) {
    state.error = String(e.message || e)
  } finally {
    state.loading = false
    render()
  }
}

// ── 弹窗 ────────────────────────────────────────────────────────────────────

function closeModal() {
  modalEl.hidden = true
  modalEl.replaceChildren()
}
modalEl.addEventListener('click', (e) => {
  if (e.target === modalEl) closeModal()
})

function openModal({ title, body, confirmText = '确认', danger = false, onConfirm, note }) {
  const btns = el('div', { class: 'btns' },
    el('button', { class: 'ghost', onClick: closeModal }, '取消'),
    el('button', { class: danger ? 'primary danger' : 'primary', onClick: async () => {
      const keep = await onConfirm?.()
      if (keep !== false) closeModal()
    } }, confirmText),
  )
  modalEl.replaceChildren(
    el('div', { class: 'card' },
      el('h3', { text: title }),
      note ? el('div', { class: 'danger-note', text: note }) : null,
      body,
      btns,
    ),
  )
  modalEl.hidden = false
}

function toast(msg, isErr = false) {
  toastEl.textContent = msg
  toastEl.className = `toast${isErr ? ' err' : ''}`
  toastEl.hidden = false
  clearTimeout(toast._t)
  toast._t = setTimeout(() => {
    toastEl.hidden = true
  }, 3200)
}

// ── 动作 ────────────────────────────────────────────────────────────────────

async function doAction(payload) {
  const r = await postJson('/api/action', payload)
  if (!r.ok) {
    toast(r.message || r.code || '操作失败', true)
    return r
  }
  return r
}

function actionOpen(project) {
  doAction({ action: 'open', projectId: project.id, projectUrl: project.url }).then((r) => {
    if (r.ok) toast('已在浏览器打开创作者中心')
  })
}

function actionPull(project) {
  const input = el('input', { type: 'text', value: `~/OpenCard/${project.id}` })
  openModal({
    title: '把工程拉到本地',
    body: el('div', {},
      el('p', { text: '拉到这个目录后，你可以直接让 HAI 改代码；改完 push 回沙箱。' }),
      el('div', { class: 'field' }, el('label', { text: '目标目录' }), input),
    ),
    confirmText: '拉取',
    onConfirm: async () => {
      toast('正在拉取…')
      const r = await doAction({ action: 'pull', projectId: project.id, dir: input.value.trim() })
      if (r.ok) toast(`已拉到 ${r.dir}`)
      return r.ok
    },
  })
}

async function actionPublishCheck(project) {
  toast('正在做提交前检查…')
  const r = await doAction({ action: 'publish-check', projectId: project.id })
  if (!r.ok) return
  const checks = Array.isArray(r.checks) ? r.checks : []
  const failed = checks.filter((c) => !c.ok)
  const body = el('div', {},
    el('p', { text: r.canSubmit ? `可以送审。代码版本 ${r.codeVersion || '（未给出）'}。` : '还不能送审，先修下面这些：' }),
    failed.length
      ? el('div', { class: 'alerts' }, ...failed.map((c) => el('div', { class: 'alert warn' },
          el('b', { text: c.key || '' }), el('span', { text: c.message || '未通过' }))))
      : null,
    r.canSubmit
      ? el('div', { class: 'field' }, el('label', { text: '代码版本（送审的就是它）' }), el('div', { class: 'mono', text: r.codeVersion || '—' }))
      : null,
  )
  if (!r.canSubmit) {
    openModal({ title: '提交前检查', body, confirmText: '知道了', onConfirm: () => true })
    return
  }
  openModal({
    title: '提交送审',
    body,
    note: '送审是对外动作，会进入平台审核。确认版本和内容无误再提交。',
    confirmText: '确认送审',
    danger: true,
    onConfirm: async () => {
      const s = await doAction({
        action: 'publish-submit',
        projectId: project.id,
        codeVersion: r.codeVersion,
        scenes: ['sidebar', 'feed', 'search'],
        confirm: true,
      })
      if (s.ok) {
        toast('已提交送审')
        loadOverview({ silent: true })
      }
      return s.ok
    },
  })
}

async function actionReview(project) {
  const r = await doAction({ action: 'review-withdraw', projectId: project.id, reason: '创作者在运营台撤回', confirm: false })
  if (!r.ok) {
    toast(r.message || r.code || '撤回失败', true)
  }
}

function actionWithdraw(project) {
  openModal({
    title: '撤回在审版本',
    body: el('p', { text: '撤回后这个版本不再审核，需要重新送审。平台对每天的撤回次数有限制。' }),
    note: '只有明确要撤回时才做这一步。',
    confirmText: '确认撤回',
    danger: true,
    onConfirm: async () => {
      const r = await postJson('/api/action', {
        action: 'review-withdraw',
        projectId: project.id,
        reason: '创作者在运营台撤回',
        confirm: true,
      })
      if (r.ok) {
        toast('已撤回')
        loadDetail(project.id, { silent: true })
      } else toast(r.message || r.code || '撤回失败', true)
      return r.ok
    },
  })
}

async function actionShare(project) {
  toast('正在获取分享二维码…')
  const r = await doAction({ action: 'share', projectId: project.id })
  if (!r.ok) return
  if (!r.qrImagePath) {
    openModal({ title: '分享二维码', body: el('p', { text: '没有拿到二维码文件，请在创作者中心分享页查看。' }), confirmText: '知道了', onConfirm: () => true })
    return
  }
  openModal({
    title: '线上分享二维码',
    body: el('div', {},
      el('p', { text: '用抖音 App 扫码打开线上卡片。这个二维码只能在 App 内打开。' }),
      el('div', { class: 'mono', text: r.qrImagePath }),
    ),
    confirmText: '知道了',
    onConfirm: () => true,
  })
}

// ── 渲染 ────────────────────────────────────────────────────────────────────

function statusBadge(state) {
  const map = {
    online: ['online', '在线'],
    auditing: ['auditing', '在审'],
    saving: ['auditing', '发布中'],
    rejected: ['rejected', '未通过'],
  }
  const [cls, label] = map[state] || ['muted', '未发布']
  return el('span', { class: `badge ${cls}`, text: label })
}

function topBar() {
  const ov = state.overview
  const logged = ov?.loggedIn?.loggedIn !== false
  return el('div', { class: 'top' },
    el('div', { class: 'brand' },
      el('h1', { text: '兴趣卡运营台' }),
      el('span', { class: 'sub', text: ov?.at ? `更新于 ${new Date(ov.at).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' })}` : '' }),
    ),
    el('div', { class: 'spacer' }),
    el('div', { class: 'status-dot' + (logged ? '' : ' off') },
      el('i', {}), logged ? '已登录' : '未登录'),
    el('div', { class: 'chips' },
      ...['1d', '7d', '30d', '180d'].map((r) =>
        el('button', {
          'aria-pressed': String(state.range === r),
          onClick: () => {
            state.range = r
            store.set('range', r)
            const id = routeId()
            id ? loadDetail(id) : loadOverview()
          },
        }, r),
      ),
    ),
    el('button', { class: 'ghost', onClick: () => refresh() }, '刷新'),
  )
}

function refresh() {
  const id = routeId()
  if (id) return loadDetail(id)
  return loadOverview()
}

function routeId() {
  const m = /^#\/card\/(.+)$/.exec(location.hash || '')
  return m ? decodeURIComponent(m[1]) : null
}

function emptyState() {
  return el('div', { class: 'empty' },
    el('h3', { text: '还没有兴趣卡' }),
    el('p', { text: '创作者中心里没有任何兴趣卡项目，所以没有数据可看。' }),
    el('a', { href: 'https://creator.douyin.com/creator-micro/ai-application/creator?_withType=true&space=%22ai_ext_personal%22', target: '_blank', rel: 'noreferrer' },
      el('button', { class: 'primary' }, '去创作者中心新建')),
    el('ol', { class: 'steps' },
      el('li', { text: '在创作者中心建好一张卡（或在 HAI 里让我用空模板起一张）。' }),
      el('li', { text: '卡片上线并有曝光后，这里的数字才会有值（T+1 更新）。' }),
      el('li', { text: '点右上角「刷新」；运营台每天自动落一份快照，超过 181 天也能比。' }),
    ),
  )
}

function kpiRow(ov) {
  const n = (v) => (v === null || v === undefined ? '—' : v)
  const avgClick = (() => {
    const rows = ov.projects.filter((r) => r.k?.clickRate != null)
    if (!rows.length) return null
    const wsum = rows.reduce((a, r) => a + (r.k.showUser || 0), 0)
    if (!wsum) return rows.reduce((a, r) => a + r.k.clickRate, 0) / rows.length
    return rows.reduce((a, r) => a + r.k.clickRate * (r.k.showUser || 0), 0) / wsum
  })()
  const avgInteract = (() => {
    const rows = ov.projects.filter((r) => r.k?.interactRate != null)
    if (!rows.length) return null
    const wsum = rows.reduce((a, r) => a + (r.k.showUser || 0), 0)
    if (!wsum) return rows.reduce((a, r) => a + r.k.interactRate, 0) / rows.length
    return rows.reduce((a, r) => a + r.k.interactRate * (r.k.showUser || 0), 0) / wsum
  })()
  return el('div', { class: 'kpis' },
    el('div', { class: 'kpi' },
      el('div', { class: 'label', text: '曝光用户数' }),
      el('div', { class: 'value' }, n(fmtCount(ov.totals?.showUser ?? null))),
      el('div', { class: 'foot', text: `近 ${state.range} · ${ov.projects.length} 张卡` }),
    ),
    el('div', { class: 'kpi' },
      el('div', { class: 'label', text: '平均页面点击率' }),
      el('div', { class: 'value' }, n(avgClick === null ? '—' : fmtRatio(avgClick))),
      el('div', { class: 'foot', text: '按曝光用户数加权' }),
    ),
    el('div', { class: 'kpi' },
      el('div', { class: 'label', text: '平均用户互动率' }),
      el('div', { class: 'value' }, n(avgInteract === null ? '—' : fmtRatio(avgInteract))),
      el('div', { class: 'foot', text: '收藏 / 分享 / 停留都算' }),
    ),
    el('div', { class: 'kpi' },
      el('div', { class: 'label', text: '落地页承接' }),
      el('div', { class: 'value' }, n(ov.landingCatch == null ? '—' : fmtRatio(ov.landingCatch))),
      el('div', { class: 'foot', text: '落地页用户 / 曝光用户' }),
    ),
  )
}

function projectTable(ov) {
  const head = el('div', { class: 'row head' },
    el('span', { text: '兴趣卡' }),
    el('span', { text: '曝光用户' }),
    el('span', { text: '点击率' }),
    el('span', { text: '互动率' }),
    el('span', { text: '2秒跳过' }),
    el('span', { text: '承接' }),
    el('span', { text: '趋势' }),
    el('span', { style: 'text-align:right', text: '操作' }),
  )
  const rows = ov.projects.map((p) => {
    const k = p.k
    return el('div', {
      class: 'row body',
      onClick: (e) => {
        if (e.target.closest('button')) return
        location.hash = `#/card/${encodeURIComponent(p.id)}`
      },
    },
      el('span', { class: 'name' },
        p.url ? el('a', { href: p.url, target: '_blank', rel: 'noreferrer', text: p.name, onClick: (e) => e.stopPropagation() }) : p.name,
        el('span', { class: 'meta', text: p.unavailable ? p.reason || '暂无数据' : p.updatedAtText || '' }),
      ),
      el('span', { class: 'num', text: k ? fmtCount(k.showUser) : '—' }),
      el('span', { class: 'num' }, k ? fmtRatio(k.clickRate) : el('span', { class: 'dim', text: '—' })),
      el('span', { class: 'num' }, k ? fmtRatio(k.interactRate) : el('span', { class: 'dim', text: '—' })),
      el('span', { class: 'num' }, k ? fmtRatio(k.skip2s) : el('span', { class: 'dim', text: '—' })),
      el('span', { class: 'num' }, p.landingCatch == null ? el('span', { class: 'dim', text: '—' }) : fmtRatio(p.landingCatch)),
      el('span', {}, p.trend ? sparkline(p.trend.points) : el('span', { class: 'num dim', text: '—' })),
      el('span', { class: 'actions' },
        el('button', { class: 'ghost', title: '在创作者中心打开', onClick: (e) => { e.stopPropagation(); actionOpen(p) } }, '打开'),
        el('button', { class: 'ghost', title: '拉到本地', onClick: (e) => { e.stopPropagation(); actionPull(p) } }, '拉取'),
      ),
    )
  })
  return el('div', { class: 'table' }, head, ...rows)
}

function renderOverview() {
  const ov = state.overview
  if (state.loading && !ov) return el('div', { class: 'skeleton', text: '读取中…' })
  if (state.error) return el('div', { class: 'banner warn' }, el('b', { text: '读不到数据' }), el('span', { text: state.error }))
  if (!ov?.ok) return el('div', { class: 'banner warn' }, el('span', { text: ov?.message || '加载失败' }))
  if (!ov.projects?.length) return emptyState()

  return el('div', {},
    demoBanner(ov),
    loginBanner(ov),
    kpiRow(ov),
    ov.alerts?.length
      ? el('div', { class: 'section' },
          el('div', { class: 'section-head' }, el('h2', { text: '值得看一眼' })),
          el('div', { class: 'alerts' }, ...ov.alerts.map((a) =>
            el('div', { class: `alert ${a.level}` },
              el('b', { text: a.name }), el('span', { text: a.text })))),
        )
      : null,
    el('div', { class: 'section' },
      el('div', { class: 'section-head' },
        el('h2', { text: '按曝光排序' }),
        el('span', { class: 'hint', text: '点一行看单卡下钻' }),
      ),
      projectTable(ov),
    ),
  )
}

function demoBanner(ov) {
  if (!ov.demo) return null
  return el('div', { class: 'banner info' },
    el('b', { text: '示例数据' }),
    el('span', { text: '这不是你的真实数据，只用于验收界面。去掉地址栏的 ?demo=1 看真实数据。' }),
  )
}

function loginBanner(ov) {
  if (ov.loggedIn?.loggedIn !== false) return null
  return el('div', { class: 'banner warn' },
    el('b', { text: '未登录' }),
    el('span', { text: '登录态过期了。在终端执行 interest-card-cli login，或让 HAI 帮你重新登录。' }),
  )
}

function renderDetail() {
  if (state.loading && !state.detail) return el('div', { class: 'skeleton', text: '读取中…' })
  const d = state.detail
  if (!d?.ok) return el('div', {},
    el('div', { class: 'detail-head' }, el('button', { class: 'ghost', onClick: () => (location.hash = '#/') }, '← 返回')),
    el('div', { class: 'banner warn' }, el('span', { text: d?.message || state.error || '加载失败' })),
  )

  const p = d.project || { id: d.projectId, name: d.projectId, url: '' }
  const metrics = d.metrics?.ok && !d.metrics.unavailable ? d.metrics.metrics : null
  const trendMetric = metrics ? metrics.find((m) => m.trend?.length) : null

  const actions = el('div', { class: 'detail-actions' },
    el('button', { onClick: () => actionOpen(p) }, '在创作者中心打开'),
    el('button', { onClick: () => actionPull(p) }, '拉到本地'),
    el('button', { onClick: () => actionPublishCheck(p) }, '提交前检查 / 送审'),
    el('button', { onClick: () => actionShare(p) }, '线上分享码'),
    el('button', { class: 'danger', onClick: () => actionWithdraw(p) }, '撤回在审'),
  )

  const versionInfo = (() => {
    const rv = d.review
    if (rv?.unavailable) return el('div', { class: 'banner warn' }, el('span', { text: `审核状态查不到：${rv.reason || ''}` }))
    const v = Array.isArray(rv?.versions) ? rv.versions[0] : null
    if (!v) return el('div', { class: 'banner' }, el('span', { text: '还没有提交过版本。' }))
    return el('div', { class: 'panel' },
      el('dl', { class: 'kv' },
        el('dt', { text: '最近版本' }), el('dd', { text: v.codeVersion || v.showVersion || v.publishVersion || '—' }),
        el('dt', { text: '状态' }), el('dd', { text: v.status || '—' }),
        v.submitTime ? el('dt', { text: '提交时间' }) : null,
        v.submitTime ? el('dd', { text: new Date(v.submitTime > 1e12 ? v.submitTime : v.submitTime * 1000).toLocaleString('zh-CN') }) : null,
        rv.onlineIssue ? el('dt', { text: '线上问题' }) : null,
        rv.onlineIssue ? el('dd', { class: 'err', text: JSON.stringify(rv.onlineIssue) }) : null,
      ),
    )
  })()

  return el('div', {},
    demoBanner(d),
    el('div', { class: 'detail-head' },
      el('button', { class: 'ghost', onClick: () => (location.hash = '#/') }, '← 返回'),
      el('h2', { text: p.name || d.projectId }),
      statusBadge(d.review?.inFlight ? 'auditing' : d.review?.onlineVersion ? 'online' : null),
    ),
    actions,
    d.metrics?.unavailable
      ? el('div', { class: 'banner' }, el('b', { text: '暂无运营数据' }), el('span', { text: d.metrics.reason || '这张卡还没上线，或还没有曝光' }))
      : null,
    d.metrics?.empty
      ? el('div', { class: 'banner' }, el('span', { text: '这段时间没有数据：卡片上线并有曝光后才有数。' }))
      : null,
    trendMetric
      ? el('div', { class: 'section' },
          el('div', { class: 'section-head' },
            el('h2', { text: `${trendMetric.label} · 按天（北京日期）` }),
            el('span', { class: 'hint', text: '最近一两天的数还在累积' }),
          ),
          lineChart(trendMetric.trend),
        )
      : null,
    ...(d.groups || []).filter((g) => g.metrics?.length).map((g) =>
      el('div', { class: 'section' },
        el('div', { class: 'section-head' }, el('h2', { text: g.label })),
        el('div', { class: 'metrics-grid' }, ...g.metrics.map((m) =>
          el('div', { class: 'metric' },
            el('div', { class: 'label', text: m.label }),
            el('div', { class: `value${m.hasData === false ? ' na' : ''}` }, fmtValue(m)),
            el('div', { class: 'foot' }, contrastNode(m.contrast, m.riseIsGood)),
          ),
        )),
      ),
    ),
    el('div', { class: 'section' },
      el('div', { class: 'section-head' }, el('h2', { text: '发布与审核' })),
      versionInfo,
    ),
  )
}

function render() {
  const id = routeId()
  const nodes = [topBar()]
  nodes.push(id ? renderDetail() : renderOverview())
  root.replaceChildren(...nodes)
}

// ── 启动 ────────────────────────────────────────────────────────────────────

window.addEventListener('hashchange', () => {
  const id = routeId()
  id ? loadDetail(id) : loadOverview()
})

render()
routeId() ? loadDetail(routeId()) : loadOverview()
