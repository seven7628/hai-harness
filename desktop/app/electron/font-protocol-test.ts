// font-protocol-test.ts —— hai-font:// 的纯逻辑单测（不起 Electron）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { FONT_FILES, handleFontRequest, resolveFontFile } from './font-protocol'

function mkAssets(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'hai-font-'))
  // 模拟 Vite 打包后的 hash 文件名
  fs.writeFileSync(path.join(dir, 'ibm-plex-sans-latin-AbC123.woff2'), 'f1')
  fs.writeFileSync(path.join(dir, 'ibm-plex-mono-400-XyZ.woff2'), 'f2')
  fs.writeFileSync(path.join(dir, 'other.woff2'), 'nope')
  return dir
}

test('resolveFontFile：白名单 + hash 前缀匹配；其它名字/不存在 → null', () => {
  const dir = mkAssets()
  assert.equal(path.basename(resolveFontFile('ibm-plex-sans-latin.woff2', dir) ?? ''), 'ibm-plex-sans-latin-AbC123.woff2')
  assert.equal(resolveFontFile('ibm-plex-mono-500.woff2', dir), null) // 白名单内但不存在
  assert.equal(resolveFontFile('other.woff2', dir), null) // 非白名单
  assert.equal(resolveFontFile('../dist/index.html', dir), null)
  assert.equal(resolveFontFile('ibm-plex-sans-latin.woff2', path.join(dir, 'nope')), null)
  assert.equal(FONT_FILES.length, 4)
  fs.rmSync(dir, { recursive: true, force: true })
})

test('handleFontRequest：GET/HEAD → 200 + CORS 头；其它方法 405；未知名字 404', () => {
  const dir = mkAssets()
  const get = handleFontRequest({ method: 'GET', url: 'hai-font://ibm-plex-sans-latin.woff2' }, dir)
  assert.equal(get.status, 200)
  assert.equal(get.headers['Access-Control-Allow-Origin'], '*')
  assert.equal(get.headers['Content-Type'], 'font/woff2')
  assert.ok(get.file && fs.existsSync(get.file))
  assert.equal(handleFontRequest({ method: 'HEAD', url: 'hai-font://ibm-plex-sans-latin.woff2' }, dir).status, 200)
  assert.equal(handleFontRequest({ method: 'POST', url: 'hai-font://ibm-plex-sans-latin.woff2' }, dir).status, 405)
  assert.equal(handleFontRequest({ method: 'GET', url: 'hai-font://nope.woff2' }, dir).status, 404)
  assert.equal(handleFontRequest({ method: 'GET', url: 'not a url' }, dir).status, 400)
  fs.rmSync(dir, { recursive: true, force: true })
})
