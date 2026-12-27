// livewidget-test.ts —— Live widget v2 的纯逻辑单元测试（node:test，无 DOM）。
// 覆盖：协议校验（__haiact / error / state）、身份派生、token 兜底、基础样式无 hex、
// 流式清洗的非浏览器路径、shell/final 文档注入（CSP / base / theme / probe）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  fixPrompt,
  isHttpUrl,
  sanitizeDownloadName,
  validateActInput,
  validateHaiError,
  validateHaiState,
} from './protocol.ts'
import { liveWidgetMeta, resolveLiveWidgetId } from './identity.ts'
import { BASE_CSS } from './baseCss.ts'
import { buildFinalDoc, buildShellDoc, cspContent } from './doc.ts'
import { fontAssetUrl, readLiveTokens } from './tokenBridge.ts'
import { parseLivePartial } from './streamingHtml.ts'

test('validateActInput：版本/uid/id/action/text/payload 逐项校验', () => {
  const good = { __haiact: 1, ui_id: 'hw-1', id: 'a-1', action: 'prompt', text: 'hi', payload: { a: 1 } }
  const ok = validateActInput(good, 'hw-1')
  assert.equal(ok.ok, true)
  if (ok.ok) assert.equal(ok.act.action, 'prompt')
  assert.equal(validateActInput({ ...good, __haiact: 2 }, 'hw-1').ok, false)
  assert.equal(validateActInput({ ...good, ui_id: 'other' }, 'hw-1').ok, false)
  assert.equal(validateActInput({ ...good, id: 'bad id' }, 'hw-1').ok, false)
  assert.equal(validateActInput({ ...good, action: 'eval' }, 'hw-1').ok, false)
  assert.equal(validateActInput({ ...good, text: 'x'.repeat(2001) }, 'hw-1').ok, false)
  assert.equal(validateActInput({ ...good, payload: [] }, 'hw-1').ok, false)
  assert.equal(validateActInput({ ...good, payload: { big: 'x'.repeat(5000) } }, 'hw-1').ok, false)
  // link/notify/download/resize 在闭集里
  for (const action of ['submit', 'link', 'notify', 'download', 'resize']) {
    assert.equal(validateActInput({ ...good, action }, 'hw-1').ok, true, action)
  }
})

test('validateHaiError / validateHaiState：形状与上限', () => {
  assert.deepEqual(validateHaiError({ __hai: 1, t: 'error', message: ' boom ' }), {
    __hai: 1,
    t: 'error',
    message: 'boom',
  })
  assert.equal(validateHaiError({ __hai: 1, t: 'error', message: '' }), null)
  assert.equal(validateHaiError({ __hai: 1, t: 'error', message: 'x'.repeat(501) }), null)
  assert.equal(validateHaiError({ __hai: 2, t: 'error', message: 'x' }), null)

  assert.deepEqual(validateHaiState({ __hai: 1, t: 'state', values: { a: 1 } }), {
    __hai: 1,
    t: 'state',
    values: { a: 1 },
  })
  assert.equal(validateHaiState({ __hai: 1, t: 'state', values: [] }), null)
  assert.equal(validateHaiState({ __hai: 1, t: 'state', values: { big: 'x'.repeat(17 * 1024) } }), null)
})

test('isHttpUrl / sanitizeDownloadName / fixPrompt', () => {
  assert.equal(isHttpUrl('https://example.com/a'), true)
  assert.equal(isHttpUrl('javascript:alert(1)'), false)
  assert.equal(isHttpUrl('file:///etc/passwd'), false)
  assert.equal(sanitizeDownloadName('../../etc/passwd'), 'passwd')
  assert.equal(sanitizeDownloadName('a<>:"|?*b.png'), 'ab.png')
  assert.equal(sanitizeDownloadName(''), 'download')
  const p = fixPrompt('回测结果', 'hw-1234', 'TypeError: x is not a function')
  assert.match(p, /回测结果/)
  assert.match(p, /hw-1234/)
  assert.match(p, /TypeError/)
  assert.match(p, /```html/)
})

test('identity：<meta hai-id> 优先，否则内容寻址 hw-；title 取 <title>', () => {
  assert.deepEqual(liveWidgetMeta('<title> 报告 &amp; 图表 </title><div>x</div>'), { title: '报告 & 图表' })
  assert.equal(liveWidgetMeta('<title></title>').title, undefined)
  const withId = '<meta name="hai-id" content="w-abc"><title>T</title>'
  assert.deepEqual(liveWidgetMeta(withId), { id: 'w-abc', title: 'T' })
  assert.equal(liveWidgetMeta('<meta name="hai-id" content="bad id!">').id, undefined)
  assert.equal(resolveLiveWidgetId('b1', withId), 'w-abc')
  assert.match(resolveLiveWidgetId('b1', '<div>no id</div>'), /^hw-[0-9a-f]{8}$/)
  // 同内容同 id（内容寻址）
  assert.equal(resolveLiveWidgetId('b1', '<div>no id</div>'), resolveLiveWidgetId('b1', '<div>no id</div>'))
})

test('readLiveTokens：无 document 时用主题兜底，含 legacy 别名与 --hai-* 兼容名', () => {
  const dark = readLiveTokens(true)
  assert.equal(dark['--paper'], '#1a1614')
  assert.equal(dark['--bg'], dark['--paper'])
  assert.equal(dark['--hai-bg'], dark['--paper'])
  assert.equal(dark['--text'], dark['--ink'])
  assert.ok(dark['--indigo'])
  const light = readLiveTokens(false)
  assert.equal(light['--paper'], '#fdfcfb')
})

test('BASE_CSS：不含 hex 颜色字面量（全走 token）；含设计系统类', () => {
  assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(BASE_CSS), false, 'baseCss 不得写死 hex 颜色')
  for (const cls of ['.hai-card', '.hai-btn', '.hai-btn-primary', '.hai-alert', '.hai-muted', '.hai-mono', '.hai-form', '.hai-field', '.hai-label', '.hai-error', '.hai-check', '.hai-switch']) {
    assert.ok(BASE_CSS.includes(cls), cls)
  }
})

test('cspContent：默认禁网络；inline script/style 放行；font-src 含 data: 与 hai-font:', () => {
  const csp = cspContent()
  assert.match(csp, /default-src 'none'/)
  assert.match(csp, /script-src 'unsafe-inline'/)
  assert.match(csp, /style-src 'unsafe-inline'/)
  assert.match(csp, /connect-src 'none'/)
  assert.match(csp, /font-src data:/)
  assert.match(csp, /hai-font:/)
})

test('fontAssetUrl：file:// 文档走 hai-font:// 自定义协议；http 用 Vite 资产 URL', () => {
  assert.equal(fontAssetUrl('ibm-plex-sans-latin.woff2', 'file:'), 'hai-font://ibm-plex-sans-latin.woff2')
  const dev = fontAssetUrl('ibm-plex-sans-latin.woff2', 'http:', 'http://localhost:5173/src/components/livewidget/tokenBridge.ts')
  assert.equal(dev, 'http://localhost:5173/src/assets/fonts/ibm-plex-sans-latin.woff2')
  assert.equal(fontAssetUrl('x.woff2', 'http:', ''), '')
})

test('buildShellDoc / buildFinalDoc：注入 CSP/base/theme/probe，且保留模型内容', () => {
  const shell = buildShellDoc('ink')
  assert.match(shell, /data-hai-streaming="1"/)
  assert.match(shell, /id="hai-root" inert/)
  assert.match(shell, /id="hai-style"/)
  assert.match(shell, /__haiact/)
  assert.match(shell, /id="hai-theme"/)
  assert.match(shell, /Content-Security-Policy/)

  const code = '<!doctype html><html><head><title>X</title><style>.a{color:red}</style></head><body><div id="mine">hi</div><script>window.__ran=1</script></body></html>'
  const doc = buildFinalDoc(code, { uiId: 'hw-1', theme: 'paper' })
  assert.match(doc, /id="mine"/)
  assert.match(doc, /window\.__ran=1/)
  assert.match(doc, /id="hai-base"/)
  assert.match(doc, /id="hai-theme"/)
  assert.match(doc, /"u_id"|ui_id/) // probe 里带 ui_id
  assert.match(doc, /Content-Security-Policy/)
  // 片段（无 <html>）→ 包骨架并注入
  const frag = buildFinalDoc('<div>part</div>', { uiId: 'hw-2', theme: 'ink' })
  assert.match(frag, /<!doctype html><html>/)
  assert.match(frag, /<div>part<\/div>/)
  assert.match(frag, /id="hai-base"/)
  // CSP 在模型 <style> 之前注入（宿主样式先，模型可覆盖）
  assert.ok(doc.indexOf('id="hai-base"') < doc.indexOf('.a{color:red}'))
})

test('parseLivePartial：超限 / 非浏览器环境不崩', () => {
  const tooLarge = parseLivePartial('x'.repeat(256 * 1024 + 1))
  assert.equal(tooLarge.tooLarge, true)
  const p = parseLivePartial('<title>T</title><div>x</div>')
  assert.equal(p.title, 'T')
  assert.equal(typeof p.html, 'string')
})
