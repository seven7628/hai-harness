// artifact-view 的纯函数单测：淘汰选择 / 导航 allowlist / rect 校验 / 关闭确认。
// 视图池本身（WebContentsView、partition、visible）是 e2e/native 的事；这里只跑
// 「哪条规则判谁死刑」这种一改就出事、却最难在 UI 里复现的判断。
import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  classifyNavigation,
  classifyWindowOpen,
  daemonOriginOf,
  isValidRect,
  pickEvictionVictim,
  paletteCSS,
  shouldConfirmClose,
  toArtifactDip,
  type EvictionCandidate,
} from './artifact-view.ts'
import { OPEN_ARTIFACT_PARTITION } from './platform-session.ts'

const ORIGIN = 'http://127.0.0.1:7801'

function c(id: string, saved: EvictionCandidate['saved'], lastUsed: number, leaveLosesWork = false): EvictionCandidate {
  return { id, saved, lastUsed, leaveLosesWork }
}

test('pickEvictionVictim：只牺牲 saved 的最久未用者', () => {
  const list = [c('a', 'saved', 3), c('b', 'saved', 1), c('c', 'saved', 2)]
  assert.equal(pickEvictionVictim(list), 'b')
  // 顺序无关：同样的集合，倒序输入也必须选同一个
  assert.equal(pickEvictionVictim([...list].reverse()), 'b')
})

test('pickEvictionVictim：纯 LRU —— 最久没用的先走，不按保存状态分档', () => {
  assert.equal(pickEvictionVictim([c('a', 'readonly', 1), c('b', 'saved', 2)]), 'a')
  assert.equal(pickEvictionVictim([c('a', 'unsaved', 1), c('b', 'saved', 9)]), 'a')
  assert.equal(pickEvictionVictim([c('a', null, 2), c('b', 'saved', 1)]), 'b')
  // 正在写盘（saving/reconnecting）排在最后：哪怕它最老
  assert.equal(pickEvictionVictim([c('a', 'saving', 1), c('b', 'saved', 9)]), 'b')
  assert.equal(pickEvictionVictim([c('a', 'reconnecting', 1), c('b', 'unsaved', 9)]), 'b')
  // 全都在写盘 → 没有安全目标
  assert.equal(pickEvictionVictim([c('a', 'saving', 1), c('b', 'reconnecting', 2)]), null)
})

test('pickEvictionVictim：leaveLosesWork 即使 saved 也保住', () => {
  assert.equal(pickEvictionVictim([c('a', 'saved', 1, true)]), null)
  assert.equal(pickEvictionVictim([c('a', 'saved', 1, true), c('b', 'saved', 5)]), 'b')
})

test('pickEvictionVictim：空池 / 全都 leaveLosesWork → null（调用方抛 NEED_CLOSE）', () => {
  assert.equal(pickEvictionVictim([]), null)
  assert.equal(pickEvictionVictim([c('a', 'unsaved', 1, true), c('b', 'saved', 2, true)]), null)
})

test('pickEvictionVictim：同样旧时取第一个（稳定，不会每次换受害者）', () => {
  assert.equal(pickEvictionVictim([c('a', 'saved', 7), c('b', 'saved', 7)]), 'a')
})

test('classifyNavigation：同源的 / → library（不给 Shell 显示产物库）', () => {
  assert.deepEqual(classifyNavigation(`${ORIGIN}/`, ORIGIN), { action: 'library' })
  assert.deepEqual(classifyNavigation(`${ORIGIN}`, ORIGIN), { action: 'library' })
  assert.deepEqual(classifyNavigation(`${ORIGIN}/?x=1`, ORIGIN), { action: 'library' })
})

test('classifyNavigation：同源的 /a/art_x → open（preventDefault + 通知 renderer）', () => {
  assert.deepEqual(classifyNavigation(`${ORIGIN}/a/art_abc-1`, ORIGIN), { action: 'open', artifactId: 'art_abc-1' })
  // 查询串/哈希不参与 id 判定
  assert.deepEqual(classifyNavigation(`${ORIGIN}/a/art_abc-1?tab=comments#c9`, ORIGIN), { action: 'open', artifactId: 'art_abc-1' })
  // 不是平台 id 形状 → 不是 open（/a/xx 交给 Shell 自己路由）
  assert.deepEqual(classifyNavigation(`${ORIGIN}/a/hello`, ORIGIN), { action: 'allow' })
  assert.deepEqual(classifyNavigation(`${ORIGIN}/a/ART_1`, ORIGIN), { action: 'allow' })
})

test('classifyNavigation：同源其它路径 → allow', () => {
  assert.deepEqual(classifyNavigation(`${ORIGIN}/assets/app.js`, ORIGIN), { action: 'allow' })
  assert.deepEqual(classifyNavigation(`${ORIGIN}/a/art_1/edit`, ORIGIN), { action: 'open', artifactId: 'art_1' })
})

test('classifyNavigation：跨源 http(s) → external（交给系统浏览器，别在应用里伪装）', () => {
  assert.deepEqual(classifyNavigation('https://example.com/x', ORIGIN), { action: 'external', url: 'https://example.com/x' })
  assert.deepEqual(classifyNavigation('http://127.0.0.1:7802/x', ORIGIN), { action: 'external', url: 'http://127.0.0.1:7802/x' })
  // 端口不同就是不同 origin
  assert.deepEqual(classifyNavigation('http://127.0.0.1:7801@evil.test/a/art_1', ORIGIN), {
    action: 'external',
    url: 'http://127.0.0.1:7801@evil.test/a/art_1',
  })
  // 协议不同也是不同 origin
  assert.deepEqual(classifyNavigation('https://127.0.0.1:7801/', ORIGIN), { action: 'external', url: 'https://127.0.0.1:7801/' })
})

test('classifyNavigation：file/javascript/data → deny（绝不 openExternal）', () => {
  for (const url of [
    'javascript:alert(1)',
    'file:///etc/passwd',
    'data:text/html,<h1>x</h1>',
    'about:blank',
    'blob:http://127.0.0.1:7801/deadbeef',
    'chrome://settings',
    'not a url',
    '',
  ]) {
    assert.deepEqual(classifyNavigation(url, ORIGIN), { action: 'deny' }, url)
  }
})

test('classifyNavigation：daemonOrigin 为空时不放行任何同源判定', () => {
  assert.deepEqual(classifyNavigation(`${ORIGIN}/`, ''), { action: 'external', url: `${ORIGIN}/` })
  assert.deepEqual(classifyNavigation('javascript:alert(1)', ''), { action: 'deny' })
})

test('daemonOriginOf：只接受 http(s) 的 embed_url', () => {
  assert.equal(daemonOriginOf('http://127.0.0.1:7801/shell?a=1'), 'http://127.0.0.1:7801')
  assert.equal(daemonOriginOf('https://oa.example.com:8443/shell'), 'https://oa.example.com:8443')
  assert.equal(daemonOriginOf('file:///tmp/shell.html'), null)
  assert.equal(daemonOriginOf('javascript:alert(1)'), null)
  assert.equal(daemonOriginOf('open-artifact://artifact/art_1'), null)
  assert.equal(daemonOriginOf(''), null)
  assert.equal(daemonOriginOf('127.0.0.1:7801'), null)
})

test('classifyWindowOpen：http(s) → 系统浏览器，其它 deny', () => {
  assert.deepEqual(classifyWindowOpen('https://example.com/a'), { action: 'external', url: 'https://example.com/a' })
  assert.deepEqual(classifyWindowOpen('http://example.com/a'), { action: 'external', url: 'http://example.com/a' })
  for (const url of ['javascript:alert(1)', 'file:///tmp/x', 'data:text/html,x', 'mailto:a@b.c', '', 'oops']) {
    assert.deepEqual(classifyWindowOpen(url), { action: 'deny' }, url)
  }
})

test('isValidRect：NaN / 负 / 零 / 缺字段都不行', () => {
  assert.equal(isValidRect({ x: 0, y: 0, width: 1, height: 1 }), true)
  assert.equal(isValidRect({ x: -10, y: -20, width: 800, height: 600 }), true)
  assert.equal(isValidRect(null), false)
  assert.equal(isValidRect(undefined), false)
  assert.equal(isValidRect({}), false)
  assert.equal(isValidRect({ x: 0, y: 0, width: 0, height: 1 }), false)
  assert.equal(isValidRect({ x: 0, y: 0, width: 1, height: -1 }), false)
  assert.equal(isValidRect({ x: Number.NaN, y: 0, width: 1, height: 1 }), false)
  assert.equal(isValidRect({ x: 0, y: 0, width: Number.POSITIVE_INFINITY, height: 1 }), false)
})

test('shouldConfirmClose：保存中有/离开丢工作 → 要确认', () => {
  assert.equal(shouldConfirmClose({ saved: 'saving', leaveLosesWork: false }), true)
  assert.equal(shouldConfirmClose({ saved: 'saved', leaveLosesWork: true }), true)
  assert.equal(shouldConfirmClose({ saved: 'saved', leaveLosesWork: false }), false)
  assert.equal(shouldConfirmClose({ saved: 'unsaved', leaveLosesWork: false }), false, 'unsaved 但不丢工作：可以直接关')
  assert.equal(shouldConfirmClose({ saved: null, leaveLosesWork: false }), false)
})
test('partition：产物 Shell 用独立的 persist partition（与浏览器预览不共用）', () => {
  assert.equal(OPEN_ARTIFACT_PARTITION, 'persist:open-artifact')
  // 没有 persist: 前缀就是内存 session：重启后 Shell 变回未登录。
  assert.match(OPEN_ARTIFACT_PARTITION, /^persist:/)
  assert.notEqual(OPEN_ARTIFACT_PARTITION, 'persist:gocode-browser')
})

test('toArtifactDip：zoom=1 恒等；zoom=1.25 乘完取整', () => {
  const r = { x: 101, y: 33, width: 640, height: 480 }
  assert.deepEqual(toArtifactDip(r, 1), r)
  assert.deepEqual(toArtifactDip(r, 1.25), { x: 126, y: 41, width: 800, height: 600 })
  // 非整数位置不能留在 bounds 里（Retina 上会 1px 抖动）
  assert.deepEqual(toArtifactDip({ x: 10.4, y: 20.6, width: 300.2, height: 200.5 }, 0.9), { x: 9, y: 19, width: 270, height: 180 })
})

test('toArtifactDip：非法 zoom 退化成 1（不能把视图缩成 0 或放到天上）', () => {
  const r = { x: 5, y: 6, width: 700, height: 500 }
  for (const z of [0, -1, Number.NaN, Number.POSITIVE_INFINITY]) assert.deepEqual(toArtifactDip(r, z), r)
})

test('paletteCSS：底色压过 Shell 内联的 preboot 样式（用户 2026-11-27 报「产物页背景偏灰」）', () => {
  // Shell 的 index.html 里有一条内联 `html, body { background: var(--oa-preboot-canvas) }`，
  // 引导结束后不摘除。只改 --open-artifact-canvas 时页面底色仍是 #1a1a19（灰）。
  const css = paletteCSS({ '--open-artifact-canvas': '#1a1614' })
  assert.match(css, /--oa-preboot-canvas: #1a1614 !important;/)
  assert.match(css, /html, body \{ background-color: #1a1614 !important; \}/)
  // 没有合法底色时不要凭空造一条 html/body 规则。
  assert.equal(paletteCSS({ '--open-artifact-fg': '#fff' }).includes('html, body'), false)
})

test('paletteCSS：只认 --open-artifact-* 与颜色字面量，!important 压过 Shell 的 data-theme 规则', () => {
  const css = paletteCSS({
    '--open-artifact-canvas': '#1a1614',
    '--open-artifact-surface': 'rgba(1, 2, 3, 0.5)',
    '--open-artifact-fg': 'red; } body { display:none',
    background: 'red',
    '--open-artifact-line': 'var(--evil)',
  })
  assert.match(css, /:root, :root\[data-theme="dark"\], :root\[data-theme="light"\]/)
  assert.match(css, /--open-artifact-canvas: #1a1614 !important;/)
  assert.match(css, /--open-artifact-surface: rgba\(1, 2, 3, 0.5\) !important;/)
  assert.equal(css.includes('display:none'), false)
  assert.equal(css.includes('background:'), false)
  assert.equal(css.includes('var(--evil)'), false)
  assert.equal(paletteCSS({}), '')
  assert.equal(paletteCSS(null), '')
})
