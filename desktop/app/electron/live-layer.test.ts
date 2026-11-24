// live-layer.test.ts — 画布单 hot live 层的纯逻辑单测（node:test，**不启动 Electron**）。
//
// 为什么这一份必须存在：这个层最容易写错的四处都**不**在 Electron 里 ——
//   ① 几何（CSS px → DIP → 夹窗口 → 交集为空必须隐藏）：算错 = 视图压到主界面/桌面，
//      而 `setBounds` 越界**不报错**，只能靠这里钉住；
//   ② URL 白名单与「已签发」登记（形状 + 身份绑定）：漏一条 = 渲染层递一条任意本地 http
//      地址进来就能加载，等于把主进程变成一个任意 URL 加载器；
//   ③ 单视图与切换（LIVE_BUSY / replace / 复用）：多开一个视图 = 一块板两个渲染进程；
//   ④ 迟到回包与 seq（旧文档提交、旧矩形、崩溃后重开）：抢焦点/弹回旧位置都是这里漏判。
//
// 运行：esbuild bundle 后 node --test（见 package.json 的 test:live-layer）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  LIVE_MOUNT_TIMEOUT_MS,
  LIVE_VIEWPORT_MAX_H,
  LIVE_VIEWPORT_MAX_W,
  LIVE_VIEWPORT_MIN_H,
  LIVE_VIEWPORT_MIN_W,
  createLiveLayer,
  computeBounds,
  isLiveDesignSrcPath,
  liveDesignSrcPath,
  createPreviewUrlRegistry,
  displayScale,
  matchesViewport,
  normalizeOpenRequest,
  parsePreviewUrl,
  samePreviewTarget,
  toDip,
  type LiveState,
  type LiveViewEvent,
  type LiveViewHandle,
  type RectDip,
  type RenderOpenRequest,
  type RenderStateEvent,
} from './live-layer.ts'
import {
  SNAPSHOT_VIEWPORT_MAX_H,
  SNAPSHOT_VIEWPORT_MAX_W,
  SNAPSHOT_VIEWPORT_MIN_H,
  SNAPSHOT_VIEWPORT_MIN_W,
} from './artifact-snapshot.ts'

// ——————————————————————————— 脚手架 ———————————————————————————

const NOW = 1_790_000_000_000
const WS = '/tmp/ws-live'
const ART = 'art_0123456789abcdef'
const SIG = 'AbCdEfGhIjKlMnOpQrStUv' // 22 字符（= previewSigLen）
const V3 = `http://127.0.0.1:51234/ws_0123456789ab/${ART}/3/${SIG}/?e=${Math.floor(NOW / 1000) + 600}`
const V4 = `http://127.0.0.1:51234/ws_0123456789ab/${ART}/4/${SIG}/?e=${Math.floor(NOW / 1000) + 600}`

class FakeView implements LiveViewHandle {
  readonly native = {}
  readonly webContentsId = 42
  loads: string[] = []
  bounds: RectDip[] = []
  visible: boolean[] = []
  focusCount = 0
  destroyed = false
  rendererGone: string | null = null
  private readonly listeners = new Set<(ev: LiveViewEvent) => void>()

  load(url: string): void {
    this.loads.push(url)
  }
  setBounds(b: RectDip): void {
    this.bounds.push({ ...b })
  }
  setVisible(v: boolean): void {
    this.visible.push(v)
  }
  focus(): void {
    this.focusCount += 1
  }
  destroy(): void {
    this.destroyed = true
  }
  isDestroyed(): boolean {
    return this.destroyed
  }
  currentUrl(): string {
    return this.loads.at(-1) ?? ''
  }
  /** 设计模式求值（P1-D1）：记录表达式，默认回一个可断言的对象。 */
  evalCalls: string[] = []
  evalImpl: (code: string) => unknown = () => ({ ok: true })
  async evaluate(code: string): Promise<unknown> {
    this.evalCalls.push(code)
    return this.evalImpl(code)
  }
  onEvent(cb: (ev: LiveViewEvent) => void): () => void {
    this.listeners.add(cb)
    return () => {
      this.listeners.delete(cb)
    }
  }
  emit(ev: LiveViewEvent): void {
    for (const cb of [...this.listeners]) cb(ev)
  }
  get lastBounds(): RectDip | null {
    return this.bounds.at(-1) ?? null
  }
  get visibleNow(): boolean {
    return this.visible.at(-1) === true
  }
}

interface Harness {
  layer: ReturnType<typeof createLiveLayer>
  view: FakeView
  events: RenderStateEvent[]
  states: LiveState[]
  setContent(w: number, h: number): void
  setZoom(z: number): void
  factoryCalls(): number
}

function makeHarness(opts: { mountTimeoutMs?: number; withRegistry?: boolean; now?: () => number } = {}): Harness {
  let content = { width: 1280, height: 800 }
  let zoom = 1
  let created = 0
  const view = new FakeView()
  const events: RenderStateEvent[] = []
  const now = opts.now ?? (() => NOW)
  const registry = opts.withRegistry === false ? null : createPreviewUrlRegistry({ now })
  const layer = createLiveLayer({
    host: {
      contentBounds: () => content,
      zoomFactor: () => zoom,
      attach: () => undefined,
      detach: () => undefined,
    },
    factory: () => {
      created += 1
      return view
    },
    trustedUrls: registry,
    mountTimeoutMs: opts.mountTimeoutMs ?? LIVE_MOUNT_TIMEOUT_MS,
    now,
    randomId: (() => {
      let n = 0
      return () => `rl_test_${++n}`
    })(),
  })
  layer.onEvent((ev) => events.push(ev))
  if (registry) registry.remember(V3, { workspace: WS, artifactId: ART, version: 3 })
  if (registry) registry.remember(V4, { workspace: WS, artifactId: ART, version: 4 })
  return {
    layer,
    view,
    events,
    get states(): LiveState[] {
      return events.map((e) => e.state)
    },
    setContent(w, h) {
      content = { width: w, height: h }
    },
    setZoom(z) {
      zoom = z
    },
    factoryCalls: () => created,
  }
}

function req(over: Partial<RenderOpenRequest> = {}): RenderOpenRequest {
  return {
    workspace: WS,
    artifactId: ART,
    version: 3,
    entry: 'artifacts/landing/index.html',
    url: V3,
    viewport: { w: 800, h: 600 },
    rect: { x: 100, y: 120, width: 800, height: 600 },
    boardId: 'art_board0000000000',
    nodeId: 'n1',
    srcPath: `artifact:${ART}@v3`,
    ...over,
  }
}

// ——————————————————————————— ① 几何 ———————————————————————————

test('toDip：zoom=1 恒等；zoom=1.25 乘完取整；非法输入 → null', () => {
  assert.deepEqual(toDip({ x: 10, y: 20, width: 300, height: 400 }, 1), { x: 10, y: 20, width: 300, height: 400 })
  assert.deepEqual(toDip({ x: 10, y: 20, width: 300, height: 400 }, 1.25), { x: 13, y: 25, width: 375, height: 500 })
  // 非整数 CSS 矩形最终必须是整数 DIP（非整数 bounds 在高 DPI 上会 1px 抖动，§4.5.1）
  const rounded = toDip({ x: 10.4, y: 20.6, width: 100.5, height: 50.5 }, 1)
  assert.deepEqual(rounded, { x: 10, y: 21, width: 101, height: 51 })
  assert.equal(toDip(null, 1), null)
  assert.equal(toDip({ x: Number.NaN, y: 0, width: 1, height: 1 }, 1), null)
  assert.equal(toDip({ x: 0, y: 0, width: Infinity, height: 1 }, 1), null)
  // 非法 zoom 退化成 1（而不是把整块视图缩成 0 或放大到天上）
  assert.deepEqual(toDip({ x: 5, y: 5, width: 10, height: 10 }, Number.NaN), { x: 5, y: 5, width: 10, height: 10 })
  assert.deepEqual(toDip({ x: 5, y: 5, width: 10, height: 10 }, 0), { x: 5, y: 5, width: 10, height: 10 })
})

test('computeBounds：窗口内原样；越界只取交集；完全在外 → visible=false', () => {
  const content = { width: 1280, height: 800 }

  const inside = computeBounds({ x: 100, y: 120, width: 800, height: 600 }, 1, content)
  assert.equal(inside.visible, true)
  assert.equal(inside.clipped, false)
  assert.equal(inside.reason, 'ok')
  assert.deepEqual(inside.bounds, { x: 100, y: 120, width: 800, height: 600 })

  const offLeft = computeBounds({ x: -100, y: -50, width: 520, height: 380 }, 1, content)
  assert.equal(offLeft.visible, true)
  assert.equal(offLeft.clipped, true)
  assert.deepEqual(offLeft.bounds, { x: 0, y: 0, width: 420, height: 330 })
  assert.deepEqual(offLeft.requested, { x: -100, y: -50, width: 520, height: 380 })

  const offRight = computeBounds({ x: 1100, y: 700, width: 400, height: 300 }, 1, content)
  assert.deepEqual(offRight.bounds, { x: 1100, y: 700, width: 180, height: 100 })

  const outside = computeBounds({ x: -5000, y: -5000, width: 400, height: 300 }, 1, content)
  assert.equal(outside.visible, false)
  assert.equal(outside.bounds, null)
  assert.equal(outside.reason, 'outside-window')
  assert.equal(outside.clipped, true)

  // 只剩亚像素（右边缘 0.4px）也算不可见：1px 不到的条子没有意义，还会闪。
  const sliver = computeBounds({ x: 1279.7, y: 10, width: 100, height: 100 }, 1, content)
  assert.equal(sliver.visible, false)
  assert.equal(sliver.reason, 'outside-window')
})

test('computeBounds：坏矩形 / 空矩形 / 窗口未知 各自的 reason（不抛错、不画）', () => {
  const content = { width: 1280, height: 800 }
  assert.equal(computeBounds(null, 1, content).reason, 'invalid-rect')
  assert.equal(computeBounds({ x: 0, y: 0, width: 0, height: 10 }, 1, content).reason, 'empty-rect')
  assert.equal(computeBounds({ x: 0, y: 0, width: 10, height: -5 }, 1, content).reason, 'empty-rect')
  assert.equal(computeBounds({ x: 0, y: 0, width: 10, height: 10 }, 1, { width: 0, height: 0 }).reason, 'no-content')
  // 缩放后仍然是整数（1.5 × 0.5 = 0.75 → 1）
  const scaled = computeBounds({ x: 10, y: 0, width: 0.5, height: 0.5 }, 1.5, content)
  assert.deepEqual(scaled.bounds, { x: 15, y: 0, width: 1, height: 1 })
})

test('matchesViewport / displayScale：I7 的事实只报不判', () => {
  assert.equal(matchesViewport({ x: 0, y: 0, width: 800, height: 600 }, { w: 800, h: 600 }), true)
  assert.equal(matchesViewport({ x: 0, y: 0, width: 400, height: 300 }, { w: 800, h: 600 }), false)
  assert.equal(matchesViewport(null, { w: 800, h: 600 }), false)
  assert.equal(displayScale({ x: 0, y: 0, width: 400, height: 300 }, { w: 800, h: 600 }), 0.5)
  assert.equal(displayScale(null, { w: 800, h: 600 }), null)
  // 设计视口的范围必须与整页快照服务同一份合同（两处常量不许漂）
  assert.equal(LIVE_VIEWPORT_MIN_W, SNAPSHOT_VIEWPORT_MIN_W)
  assert.equal(LIVE_VIEWPORT_MAX_W, SNAPSHOT_VIEWPORT_MAX_W)
  assert.equal(LIVE_VIEWPORT_MIN_H, SNAPSHOT_VIEWPORT_MIN_H)
  assert.equal(LIVE_VIEWPORT_MAX_H, SNAPSHOT_VIEWPORT_MAX_H)
})

// ——————————————————— ② URL 白名单与登记表 ———————————————————

test('parsePreviewUrl：认得自己签发的形状（含子路径）', () => {
  const ok = parsePreviewUrl(V3, NOW)
  assert.equal(ok.ok, true)
  if (!ok.ok) return
  assert.equal(ok.artifactId, ART)
  assert.equal(ok.version, 3)
  assert.equal(ok.origin, 'http://127.0.0.1:51234')
  assert.equal(ok.rel, '')
  const sub = parsePreviewUrl(V3.replace('/?e=', '/about.html?e='), NOW)
  assert.equal(sub.ok, true)
  if (sub.ok) assert.equal(sub.rel, 'about.html')
})

test('parsePreviewUrl：file://、https、外网、无端口、带 userinfo 一律拒绝', () => {
  const cases: string[] = [
    'file:///etc/passwd',
    'https://127.0.0.1:51234/ws_0123456789ab/art_0123456789abcdef/3/AbCdEfGhIjKlMnOpQrStUv/?e=9999999999',
    'http://evil.com:51234/ws_0123456789ab/art_0123456789abcdef/3/AbCdEfGhIjKlMnOpQrStUv/?e=9999999999',
    'http://127.0.0.1/ws_0123456789ab/art_0123456789abcdef/3/AbCdEfGhIjKlMnOpQrStUv/?e=9999999999',
    'http://user:pw@127.0.0.1:51234/ws_0123456789ab/art_0123456789abcdef/3/AbCdEfGhIjKlMnOpQrStUv/?e=9999999999',
    'data:text/html,<h1>x</h1>',
    'javascript:alert(1)',
    'about:blank',
  ]
  for (const raw of cases) {
    const r = parsePreviewUrl(raw, NOW)
    assert.equal(r.ok, false, raw)
    if (!r.ok) assert.ok(r.code === 'URL_NOT_ALLOWED' || r.code === 'URL_MALFORMED', `${raw} → ${r.code}`)
  }
})

test('parsePreviewUrl：形状不对（slug/id/version/sig/e）一律拒绝', () => {
  const bad = [
    V3.replace('ws_0123456789ab', 'ws_zzz'),
    V3.replace(ART, 'board_x'),
    V3.replace(`/${ART}/3/`, `/${ART}/0/`),
    V3.replace(SIG, 'short'),
    V3.replace(/\?e=\d+$/, ''),
  ]
  for (const raw of bad) {
    const r = parsePreviewUrl(raw, NOW)
    assert.equal(r.ok, false, raw)
    if (!r.ok) assert.equal(r.code, 'URL_NOT_ALLOWED', raw)
  }
})

test('parsePreviewUrl：已过期 → URL_EXPIRED（不是「晚上 410」）', () => {
  const expired = `http://127.0.0.1:51234/ws_0123456789ab/${ART}/3/${SIG}/?e=${Math.floor(NOW / 1000) - 1}`
  const r = parsePreviewUrl(expired, NOW)
  assert.equal(r.ok, false)
  if (!r.ok) assert.equal(r.code, 'URL_EXPIRED')
})

test('samePreviewTarget：同产物同版本（含不同 rel）算同一个；换版本/换产物/换端口不算', () => {
  assert.equal(samePreviewTarget(V3, V3), true)
  assert.equal(samePreviewTarget(V3, V3.replace('/?e=', '/about.html?e=')), true)
  assert.equal(samePreviewTarget(V3, V4), false)
  assert.equal(samePreviewTarget(V3, V3.replace(ART, 'art_ffffffffffffffff')), false)
  assert.equal(samePreviewTarget(V3, V3.replace('51234', '51235')), false)
  assert.equal(samePreviewTarget('not a url', V3), false)
})

test('PreviewUrlRegistry：归一化比对、TTL 过期、上限淘汰、非签发 URL 查不到', () => {
  let clock = NOW
  const reg = createPreviewUrlRegistry({ now: () => clock, ttlMs: 1000, max: 3 })
  reg.remember(V3, { workspace: WS, artifactId: ART, version: 3 })
  // 归一化：多余的 ?e= 参数顺序 / 尾斜杠差异不该影响命中
  assert.ok(reg.lookup(V3))
  assert.ok(reg.lookup(V3.replace('/?e=', '/?e=')))
  assert.equal(reg.lookup(V3.replace('51234', '51235')), null)
  assert.equal(reg.lookup('http://127.0.0.1:51234/ws_0123456789ab/art_ffffffffffffffff/3/AbCdEfGhIjKlMnOpQrStUv/?e=9999999999'), null)

  // TTL
  clock += 1500
  assert.equal(reg.lookup(V3), null)
  assert.equal(reg.size(), 0)

  // 上限：插入 4 条只留最后 3 条（丢最早的）
  const urls = [3, 4, 5, 6].map((v) => `http://127.0.0.1:51234/ws_0123456789ab/${ART}/${v}/${SIG}/?e=${Math.floor(clock / 1000) + 600}`)
  for (const u of urls) reg.remember(u, { workspace: WS, artifactId: ART, version: Number(new URL(u).pathname.split('/')[3]) })
  assert.equal(reg.size(), 3)
  assert.equal(reg.lookup(urls[0]), null)
  assert.ok(reg.lookup(urls[3]))
  // 坏输入不登记（不抛）
  reg.remember('nonsense', { workspace: WS, artifactId: ART, version: 3 })
  reg.remember(V3, { workspace: '', artifactId: ART, version: 3 })
  reg.remember(V3, { workspace: WS, artifactId: 'nope', version: 3 })
  assert.equal(reg.size(), 3)
})

// ——————————————————————— ③ 请求形状校验 ———————————————————————

test('normalizeOpenRequest：version 必须 > 0（0 = follow latest 由渲染层先解析）', () => {
  const r = normalizeOpenRequest(req({ version: 0 }))
  assert.equal(r.ok, false)
  if (!r.ok) assert.equal(r.code, 'BAD_REQUEST')
})

test('normalizeOpenRequest：entry / viewport / rect / artifactId 的形状闸', () => {
  const cases: Array<Partial<RenderOpenRequest>> = [
    { entry: '../escape.html' },
    { entry: '/abs.html' },
    { entry: '' },
    { viewport: { w: 100, h: 600 } },
    { viewport: { w: 800, h: 10_000 } },
    { artifactId: 'board_1' },
    { url: '' },
  ]
  for (const c of cases) {
    const r = normalizeOpenRequest(req(c))
    assert.equal(r.ok, false, JSON.stringify(c))
  }
  const badRect = normalizeOpenRequest({ ...req(), rect: { x: 0, y: 0, width: Number.NaN, height: 1 } })
  assert.equal(badRect.ok, false)
  // 合法请求被规范化（缺省值补齐，字段名不改）
  const ok = normalizeOpenRequest(req())
  assert.equal(ok.ok, true)
  if (ok.ok) assert.deepEqual(ok.req.viewport, { w: 800, h: 600 })
})

// ——————————————————————————— ④ 状态机 ———————————————————————————

test('open：mounting + 几何落到视图 + did-finish-load → live（并 focus 一次）', () => {
  const h = makeHarness()
  const r = h.layer.open(req())
  assert.equal(r.ok, true)
  if (!r.ok) return
  assert.equal(r.state, 'mounting')
  assert.deepEqual(r.bounds, { x: 100, y: 120, width: 800, height: 600 })
  assert.deepEqual(h.view.loads, [V3])
  assert.deepEqual(h.view.lastBounds, { x: 100, y: 120, width: 800, height: 600 })
  assert.equal(h.view.visibleNow, true)
  assert.deepEqual(h.states, ['mounting'])

  h.view.emit({ type: 'document-committed', url: V3 })
  assert.equal(h.layer.status().state, 'live')
  assert.deepEqual(h.states, ['mounting', 'live'])
  assert.equal(h.view.focusCount, 1)
  assert.equal(h.events.at(-1)?.reason, 'document-committed')
  assert.equal(h.events.at(-1)?.viewportMatch, true)
  assert.equal(h.events.at(-1)?.scale, 1)
  h.layer.dispose()
})

test('hide：setVisible(false) 且隐藏后提交的文档不会自动冒出来（restore only when asked）', () => {
  const h = makeHarness()
  h.layer.open(req())
  h.layer.hide('window-blur')
  assert.equal(h.view.visibleNow, false)
  assert.deepEqual(h.states, ['mounting', 'hidden'])
  assert.equal(h.events.at(-1)?.reason, 'window-blur')

  // 隐藏期间文档提交：状态仍是 hidden（不是 live），也不抢焦点
  h.view.emit({ type: 'document-committed', url: V3 })
  assert.equal(h.layer.status().state, 'hidden')
  assert.equal(h.view.focusCount, 0)
  assert.deepEqual(h.states, ['mounting', 'hidden'])

  // 只有显式 show 才恢复
  h.layer.setVisible(true)
  assert.equal(h.layer.status().state, 'live')
  assert.equal(h.view.visibleNow, true)
  h.layer.dispose()
})

test('setRect：CSS→DIP→夹窗口；交集为空 → hidden + outside-window + 不 setBounds 到界外', () => {
  const h = makeHarness()
  h.layer.open(req({ rect: undefined }))
  assert.equal(h.view.visible.length, 1) // 只在建视图时 setVisible(false)
  assert.equal(h.view.visibleNow, false)
  assert.equal(h.layer.status().state, 'mounting')

  const r1 = h.layer.setRect({ x: 40, y: 50, width: 400, height: 300 })
  assert.equal(r1.ok, true)
  if (r1.ok) {
    assert.equal(r1.visible, true)
    assert.deepEqual(r1.bounds, { x: 40, y: 50, width: 400, height: 300 })
  }

  // 窗口缩放 1.25：视图必须按 DIP 放大，否则会偏小一圈
  h.setZoom(1.25)
  const r2 = h.layer.setRect({ x: 40, y: 50, width: 400, height: 300 }, 1.25)
  assert.equal(r2.ok, true)
  if (r2.ok) assert.deepEqual(r2.bounds, { x: 50, y: 63, width: 500, height: 375 })

  // 越界：只画交集（视图不许越出窗口内容区）
  h.setZoom(1)
  const r3 = h.layer.setRect({ x: -100, y: -50, width: 520, height: 380 }, 1)
  assert.equal(r3.ok, true)
  if (r3.ok) {
    assert.deepEqual(r3.bounds, { x: 0, y: 0, width: 420, height: 330 })
    assert.equal(r3.clipped, true)
  }
  assert.deepEqual(h.view.lastBounds, { x: 0, y: 0, width: 420, height: 330 })

  // 完全在外：隐藏，且 bounds 停在上一次（不会把视图放到界外）
  const r4 = h.layer.setRect({ x: -5000, y: -5000, width: 400, height: 300 })
  assert.equal(r4.ok, true)
  if (r4.ok) {
    assert.equal(r4.visible, false)
    assert.equal(r4.bounds, null)
  }
  assert.equal(h.view.visibleNow, false)
  assert.deepEqual(h.view.lastBounds, { x: 0, y: 0, width: 420, height: 330 })
  assert.equal(h.layer.status().state, 'hidden')
  assert.equal(h.events.at(-1)?.reason, 'outside-window')
  h.layer.dispose()
})

test('setRect：seq 单调 —— 迟到的旧矩形被丢弃，不改变 bounds', () => {
  const h = makeHarness()
  h.layer.open(req({ rect: undefined }))
  const r1 = h.layer.setRect({ x: 10, y: 10, width: 100, height: 100 }, 1, { seq: 5 })
  assert.equal(r1.ok, true)
  const r2 = h.layer.setRect({ x: 300, y: 300, width: 100, height: 100 }, 1, { seq: 4 })
  assert.equal(r2.ok, true)
  if (r2.ok) assert.equal(r2.stale, true)
  assert.deepEqual(h.layer.status().bounds, { x: 10, y: 10, width: 100, height: 100 })
  // 同 seq 重放也丢（IPC 重试不该把视图弹回去）
  const r3 = h.layer.setRect({ x: 500, y: 500, width: 100, height: 100 }, 1, { seq: 5 })
  if (r3.ok) assert.equal(r3.stale, true)
  assert.deepEqual(h.layer.status().bounds, { x: 10, y: 10, width: 100, height: 100 })
  h.layer.dispose()
})

test('只有 1 个视图：换目标不带 replace → LIVE_BUSY；带 replace → 同一个视图换 URL', () => {
  const h = makeHarness()
  const a = h.layer.open(req())
  assert.equal(a.ok, true)
  const busy = h.layer.open(req({ version: 4, url: V4, srcPath: `artifact:${ART}@v4` }))
  assert.equal(busy.ok, false)
  if (!busy.ok) {
    assert.equal(busy.code, 'LIVE_BUSY')
    assert.ok(busy.sessionId)
  }
  assert.equal(h.factoryCalls(), 1)

  const b = h.layer.open(req({ version: 4, url: V4, srcPath: `artifact:${ART}@v4`, replace: true }))
  assert.equal(b.ok, true)
  assert.equal(h.factoryCalls(), 1)
  assert.deepEqual(h.view.loads, [V3, V4])
  // 旧会话被收尾：closed / replaced
  const closed = h.events.find((e) => e.state === 'closed' && e.reason === 'replaced')
  assert.ok(closed)
  assert.equal(closed?.sessionId, a.ok ? a.sessionId : '')
  h.layer.dispose()
})

test('迟到回包不抢焦点/不改状态：旧版本的 did-finish-load 被丢弃', () => {
  const h = makeHarness()
  h.layer.open(req())
  h.layer.open(req({ version: 4, url: V4, srcPath: `artifact:${ART}@v4`, replace: true }))
  const before = h.events.length
  // A 的文档在切换之后才提交：地址属于 v3，当前会话是 v4 ⇒ 丢弃
  h.view.emit({ type: 'document-committed', url: V3 })
  assert.equal(h.layer.status().state, 'mounting')
  assert.equal(h.view.focusCount, 0)
  assert.equal(h.events.length, before)

  h.view.emit({ type: 'document-committed', url: V4 })
  assert.equal(h.layer.status().state, 'live')
  assert.equal(h.view.focusCount, 1)
  h.layer.dispose()
})

test('同一目标重复 open：复用会话（不重新加载、不新建视图、sessionId 不变）', () => {
  const h = makeHarness()
  const a = h.layer.open(req())
  assert.equal(a.ok, true)
  h.view.emit({ type: 'document-committed', url: V3 })
  const again = h.layer.open(req({ rect: { x: 10, y: 10, width: 640, height: 480 } }))
  assert.equal(again.ok, true)
  if (!again.ok || !a.ok) return
  assert.equal(again.reused, true)
  assert.equal(again.sessionId, a.sessionId)
  assert.equal(h.view.loads.length, 1)
  assert.equal(h.factoryCalls(), 1)
  assert.deepEqual(h.layer.status().bounds, { x: 10, y: 10, width: 640, height: 480 })
  assert.equal(h.layer.status().state, 'live')
  h.layer.dispose()
})

test('close 幂等；dispose 幂等；dispose 之后 open → DISPOSED', () => {
  const h = makeHarness()
  h.layer.open(req())
  const c1 = h.layer.close()
  assert.deepEqual(c1, { ok: true, closed: true })
  const c2 = h.layer.close()
  assert.deepEqual(c2, { ok: true, closed: false })
  assert.equal(h.events.filter((e) => e.state === 'closed').length, 1)
  assert.equal(h.view.visibleNow, false)
  // 关会话不销毁视图（复用比重建快）：视图仍然活着
  assert.equal(h.view.destroyed, false)

  h.layer.dispose()
  assert.equal(h.view.destroyed, true)
  h.layer.dispose() // 幂等
  const after = h.layer.open(req())
  assert.equal(after.ok, false)
  if (!after.ok) assert.equal(after.code, 'DISPOSED')
  assert.equal(h.factoryCalls(), 1)
})

test('8s 挂载超时 → crashed + MOUNT_TIMEOUT（不允许停在「看起来在加载」）', async () => {
  const h = makeHarness({ mountTimeoutMs: 20 })
  h.layer.open(req())
  await new Promise((r) => setTimeout(r, 60))
  const st = h.layer.status()
  assert.equal(st.state, 'crashed')
  assert.equal(st.reason, 'mount-timeout')
  assert.equal(h.events.at(-1)?.state, 'crashed')
  h.layer.dispose()
})

test('process-gone → crashed/render-gone；对同一目标再 open = 重载', () => {
  const h = makeHarness()
  assert.equal(h.layer.open(req()).ok, true)
  h.view.emit({ type: 'document-committed', url: V3 })
  h.view.emit({ type: 'process-gone', reason: 'crashed' })
  assert.equal(h.layer.status().state, 'crashed')
  assert.equal(h.events.at(-1)?.reason, 'render-gone')

  const again = h.layer.open(req())
  assert.equal(again.ok, true)
  if (again.ok) {
    assert.equal(again.reused, false)
    assert.equal(again.state, 'mounting')
  }
  assert.equal(h.view.loads.length, 2)
  assert.equal(h.view.loads[1], V3)
  assert.equal(h.factoryCalls(), 1)
  h.layer.dispose()
})

test('did-fail-load：主 frame 失败 → crashed/load-failed；ERR_ABORTED(-3) 与非主 frame 忽略', () => {
  const h = makeHarness()
  h.layer.open(req())
  h.view.emit({ type: 'load-failed', code: -3, description: 'ERR_ABORTED', url: V3 })
  assert.equal(h.layer.status().state, 'mounting')
  h.view.emit({ type: 'load-failed', code: -6, description: 'ERR_FILE_NOT_FOUND', url: V3 })
  assert.equal(h.layer.status().state, 'crashed')
  assert.equal(h.events.at(-1)?.reason, 'load-failed')
  h.layer.dispose()
})

test('reflow：窗口变小后旧矩形越界 → 隐藏（视图绝不画到窗口外）', () => {
  const h = makeHarness()
  h.layer.open(req({ rect: { x: 900, y: 600, width: 300, height: 150 } }))
  h.view.emit({ type: 'document-committed', url: V3 })
  assert.equal(h.layer.status().state, 'live')
  assert.deepEqual(h.layer.status().bounds, { x: 900, y: 600, width: 300, height: 150 })

  h.setContent(800, 600)
  h.layer.reflow()
  assert.equal(h.layer.status().state, 'hidden')
  assert.equal(h.events.at(-1)?.reason, 'outside-window')
  assert.equal(h.view.visibleNow, false)
  h.layer.dispose()
})

test('security：未签发的 URL / 身份不一致 / 过期 各自的错误码（都不创建视图）', () => {
  const h = makeHarness()
  const neverIssued = V3.replace('51234', '51999')
  const r1 = h.layer.open(req({ url: neverIssued }))
  assert.equal(r1.ok, false)
  if (!r1.ok) assert.equal(r1.code, 'URL_NOT_ISSUED')

  const r2 = h.layer.open(req({ url: V4 })) // 请求 v3、URL 是 v4
  assert.equal(r2.ok, false)
  if (!r2.ok) assert.equal(r2.code, 'TARGET_MISMATCH')

  const r3 = h.layer.open(req({ url: 'file:///etc/passwd' }))
  assert.equal(r3.ok, false)
  if (!r3.ok) assert.equal(r3.code, 'URL_NOT_ALLOWED')

  assert.equal(h.factoryCalls(), 0)
  assert.deepEqual(h.states, [])
})

test('security：形状合法但签名不同的同产物 URL 未登记 → URL_NOT_ISSUED', () => {
  const h = makeHarness()
  // 换一个同样合法（22 字符）但没被签发的签名：形状闸放行、登记闸必须拦住。
  const forged = V3.replace(SIG, 'ZzYyXxWwVvUuTtSsRrQqPp')
  const r = h.layer.open(req({ url: forged }))
  assert.equal(r.ok, false)
  if (!r.ok) assert.equal(r.code, 'URL_NOT_ISSUED')
  assert.equal(h.layer.status().sessionId, null)
  assert.equal(h.layer.status().viewCreated, false) // 拒绝路径不建视图
  h.layer.dispose()
})

test('security：workspace 不一致 → TARGET_MISMATCH（跨工作区引用在层内就断掉）', () => {
  const h = makeHarness()
  const r = h.layer.open(req({ workspace: '/tmp/other' }))
  assert.equal(r.ok, false)
  if (!r.ok) assert.equal(r.code, 'TARGET_MISMATCH')
  h.layer.dispose()
})

test('BAD_REQUEST：请求形状坏了不建视图、不发事件', () => {
  const h = makeHarness()
  for (const bad of [null, {}, { ...req(), version: 0 }, { ...req(), viewport: { w: 1, h: 1 } }]) {
    const r = h.layer.open(bad)
    assert.equal(r.ok, false, JSON.stringify(bad))
    if (!r.ok) assert.equal(r.code, 'BAD_REQUEST')
  }
  assert.equal(h.factoryCalls(), 0)
  assert.equal(h.events.length, 0)
  h.layer.dispose()
})

test('status：idle → 无视图；事件带 sessionId/viewId/epoch/at', () => {
  const h = makeHarness({ now: () => NOW })
  const idle = h.layer.status()
  assert.equal(idle.state, 'idle')
  assert.equal(idle.viewCreated, false)
  assert.equal(idle.sessionId, null)

  const r = h.layer.open(req())
  assert.equal(r.ok, true)
  const ev = h.events.at(-1)
  assert.ok(ev)
  assert.equal(ev?.type, 'render:state')
  assert.equal(ev?.viewId, 'lv1')
  assert.equal(ev?.at, NOW)
  assert.equal(ev?.sessionId, r.ok ? r.sessionId : '')
  assert.equal(ev?.epoch, r.ok ? r.epoch : -1)
  h.layer.dispose()
})
// ——————————————————— ⑦ 画布设计求值（P1-D1） ———————————————————
//
// 这条通道把「一块视图」变成「可执行宿主表达式」。五道闸只要漏一道，渲染层就能对
// 别人的视图求值（或对已关闭的会话执行任意 JS）—— 所以逐条钉住。

test('designSrcPath：形状与拆分（含冒号/空段一律拒绝）', () => {
  assert.equal(liveDesignSrcPath('art_board01', 'n7'), 'board:art_board01:n7')
  assert.equal(liveDesignSrcPath('', 'n7'), '')
  assert.equal(liveDesignSrcPath('art_board01', ''), '')
  assert.equal(liveDesignSrcPath('a:b', 'n7'), '')
  assert.equal(isLiveDesignSrcPath('board:art_board01:n7'), true)
  assert.equal(isLiveDesignSrcPath('board:art_board01'), false)
  assert.equal(isLiveDesignSrcPath('board:a:b:c'), false)
  assert.equal(isLiveDesignSrcPath('board::n7'), false)
  assert.equal(isLiveDesignSrcPath(`artifact:${ART}@v3`), false)
})

test('evaluateDesign：只对当前会话的 board:<boardId>:<nodeId> 求值', async () => {
  const h = makeHarness()
  h.layer.open(req())
  h.view.emit({ type: 'document-committed', url: V3 })
  const key = liveDesignSrcPath('art_board0000000000', 'n1')
  h.view.evalImpl = (code) => ({ echoed: code })

  const ok = await h.layer.evaluateDesign(key, 'window.__HAI_INSPECTOR__.setDesign(true)')
  assert.equal(ok.ok, true)
  assert.deepEqual(ok.ok ? ok.value : null, { echoed: 'window.__HAI_INSPECTOR__.setDesign(true)' })
  assert.deepEqual(h.view.evalCalls, ['window.__HAI_INSPECTOR__.setDesign(true)'])

  // 别的节点 / 别的板 / 不是这把键 → 一律 SESSION_MISMATCH 或 BAD_REQUEST，且**不求值**
  const wrongNode = await h.layer.evaluateDesign(liveDesignSrcPath('art_board0000000000', 'n2'), '1+1')
  assert.equal(wrongNode.ok, false)
  assert.equal(wrongNode.ok ? '' : wrongNode.code, 'SESSION_MISMATCH')
  const wrongBoard = await h.layer.evaluateDesign(liveDesignSrcPath('art_board0000000001', 'n1'), '1+1')
  assert.equal(wrongBoard.ok ? '' : wrongBoard.code, 'SESSION_MISMATCH')
  const badShape = await h.layer.evaluateDesign('artifact:art_x@v3', '1+1')
  assert.equal(badShape.ok ? '' : badShape.code, 'BAD_REQUEST')
  assert.equal(h.view.evalCalls.length, 1)

  // 页面抛错 → 原样回错误（调用方据此显示"注入被拦"，不静默）
  h.view.evalImpl = () => { throw new Error('blocked by CSP') }
  const failed = await h.layer.evaluateDesign(key, 'boom')
  assert.equal(failed.ok, false)
  assert.match(failed.ok ? '' : failed.error, /blocked by CSP/)

  // 会话关掉后：没有视图可求值（NO_VIEW/NULL 都要显式）
  h.layer.close('closed')
  const after = await h.layer.evaluateDesign(key, '1+1')
  assert.equal(after.ok, false)
  h.layer.dispose()
})

test('evaluateDesign：崩溃的会话拒绝求值（CRASHED），status 暴露设计源键', async () => {
  const h = makeHarness()
  h.layer.open(req())
  assert.equal(h.layer.status().designSrcPath, liveDesignSrcPath('art_board0000000000', 'n1'))
  h.view.emit({ type: 'process-gone', reason: 'oom' })
  const r = await h.layer.evaluateDesign(liveDesignSrcPath('art_board0000000000', 'n1'), '1')
  assert.equal(r.ok, false)
  assert.equal(r.ok ? '' : r.code, 'CRASHED')
  h.layer.dispose()
})
