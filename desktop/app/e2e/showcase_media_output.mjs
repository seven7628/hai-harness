#!/usr/bin/env node
// 图像输出 · 效果展示页（2026-12-16）
//
// 用**真组件 + 真 store**（MediaCard / MediaGroup / HubMedia / UserBlock / Composer /
// ToastView）配一个假宿主，把 P1-P3 的全部视觉状态摆在一页里看：
//   生成中（确定进度 / 不确定 / 慢提示 / 很慢提示）· 失败（含分类码）· 完成（元信息 +
//   六个动作）· 多图一组 · 缺文件 · Hub 只读时间线 · 用户上传图 · 输入框注入。
// 页面里所有按钮都是真的：点「保存到工作区」会走 store → media_save 命令 → toast；
// 右侧事件日志列出实际发出的命令（假宿主只负责回执，不伪造组件行为）。
//
// 用法：
//   cd desktop/app && npm run showcase:media-output            # 起页面并打开浏览器（Ctrl+C 退出）
//   npm run showcase:media-output -- --no-open                 # 只起页面，打印 URL
//   npm run showcase:media-output -- --shot /tmp/showcase.png  # 无头截图后退出（CI / 自检）
//
// 探针目录 desktop/app/e2e/_mediashowcase 是运行时产物（.gitignore 已忽略 /e2e/_*）。
import { chromium } from 'playwright'
import { spawn } from 'child_process'
import path from 'path'
import { fileURLToPath } from 'url'
import fs from 'fs'
import { freePort, waitProbePage } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = Number(process.env.PORT) || (await freePort())

const PROBE_MARKER = '<title>media output showcase</title>'
const RUN_DIR = path.join(__dirname, '_mediashowcase')
const FIX_DIR = path.join(RUN_DIR, 'fixtures')
const PROBE_URL = `http://localhost:${PORT}/e2e/_mediashowcase/index.html`

const args = process.argv.slice(2)
const shotPath = args.includes('--shot') ? String(args[args.indexOf('--shot') + 1] || '') : (process.env.SHOWCASE_SHOT || '')
const noOpen = args.includes('--no-open') || !!shotPath

// ————————————————————————————— 夹具图 —————————————————————————————
// 展示页要有「真图」才看得出卡片效果。这里用无头 Chromium 把 SVG 曲线稿栅格化成
// PNG 落到夹具目录（不引第三方绘图库、不提交二进制）。
const PALETTES = [
  {
    seed: 2, sunX: 0.66, sunY: 0.32,
    sky0: '#2b1b3d', sky1: '#b5506a', sky2: '#f4a261',
    sunCore: '#fff3d6', sunMid: '#ffb36b', cloud: '#ffd9b0',
    hillFar: '#6b3f63', hillMid: '#4a2c4e', hillNear: '#241a2c',
    lake0: '#e58a63', lake1: '#2a1b3a',
  },
  {
    seed: 5, sunX: 0.34, sunY: 0.3,
    sky0: '#0f2238', sky1: '#2f5d7c', sky2: '#9ec7c9',
    sunCore: '#f2fbff', sunMid: '#bfe6f0', cloud: '#d9f0f5',
    hillFar: '#3a6073', hillMid: '#27465a', hillNear: '#16283a',
    lake0: '#7fb2c4', lake1: '#101f33',
  },
  {
    seed: 9, sunX: 0.7, sunY: 0.36,
    sky0: '#0f2a22', sky1: '#2f6b53', sky2: '#c7d9a1',
    sunCore: '#f8ffe3', sunMid: '#d6e88f', cloud: '#e6f0cd',
    hillFar: '#3b6f5a', hillMid: '#274f42', hillNear: '#14302a',
    lake0: '#8fb89a', lake1: '#0f2a22',
  },
  {
    seed: 13, sunX: 0.28, sunY: 0.34,
    sky0: '#1a1236', sky1: '#5b3a86', sky2: '#d98ca4',
    sunCore: '#fff0f5', sunMid: '#f0a6c0', cloud: '#e8c6dc',
    hillFar: '#5a3f82', hillMid: '#3c2a5c', hillNear: '#1d1433',
    lake0: '#b07ac0', lake1: '#1a1236',
  },
]

function hillsPath(w, h, base, amp, phase, seed = 0) {
  const n = 6
  const pts = []
  for (let i = 0; i <= n; i++) {
    pts.push([(w * i) / n, base + Math.sin(phase + i * 1.7 + seed * 0.9) * amp])
  }
  let d = `M 0 ${h} L 0 ${pts[0][1].toFixed(1)}`
  for (let i = 1; i <= n; i++) {
    const [x0, y0] = pts[i - 1]
    const [x1, y1] = pts[i]
    const cx = (x0 + x1) / 2
    d += ` C ${cx.toFixed(1)} ${y0.toFixed(1)}, ${cx.toFixed(1)} ${y1.toFixed(1)}, ${x1.toFixed(1)} ${y1.toFixed(1)}`
  }
  return `${d} L ${w} ${h} Z`
}

function svgScene(w, h, pal) {
  const seed = pal.seed
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}">
  <defs>
    <linearGradient id="sky" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0" stop-color="${pal.sky0}"/>
      <stop offset="0.62" stop-color="${pal.sky1}"/>
      <stop offset="1" stop-color="${pal.sky2}"/>
    </linearGradient>
    <radialGradient id="sunR" cx="0.5" cy="0.5" r="0.5">
      <stop offset="0" stop-color="${pal.sunCore}" stop-opacity="1"/>
      <stop offset="0.38" stop-color="${pal.sunMid}" stop-opacity="0.8"/>
      <stop offset="1" stop-color="${pal.sunMid}" stop-opacity="0"/>
    </radialGradient>
    <linearGradient id="lake" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0" stop-color="${pal.lake0}"/>
      <stop offset="1" stop-color="${pal.lake1}"/>
    </linearGradient>
    <filter id="soft"><feGaussianBlur stdDeviation="${Math.round(w * 0.02)}"/></filter>
    <filter id="grain"><feTurbulence type="fractalNoise" baseFrequency="0.8" numOctaves="2" seed="${seed}"/></filter>
  </defs>
  <rect width="${w}" height="${h}" fill="url(#sky)"/>
  <circle cx="${w * pal.sunX}" cy="${h * pal.sunY}" r="${w * 0.27}" fill="url(#sunR)"/>
  <circle cx="${w * pal.sunX}" cy="${h * pal.sunY}" r="${w * 0.05}" fill="${pal.sunCore}" opacity="0.95"/>
  <g filter="url(#soft)" opacity="0.5">
    <ellipse cx="${w * 0.26}" cy="${h * 0.24}" rx="${w * 0.2}" ry="${h * 0.04}" fill="${pal.cloud}"/>
    <ellipse cx="${w * 0.74}" cy="${h * 0.18}" rx="${w * 0.16}" ry="${h * 0.03}" fill="${pal.cloud}"/>
    <ellipse cx="${w * 0.5}" cy="${h * 0.34}" rx="${w * 0.22}" ry="${h * 0.035}" fill="${pal.cloud}" opacity="0.65"/>
  </g>
  <path d="${hillsPath(w, h, h * 0.56, h * 0.04, 0.4, seed)}" fill="${pal.hillFar}"/>
  <path d="${hillsPath(w, h, h * 0.66, h * 0.05, 1.6, seed + 1)}" fill="${pal.hillMid}"/>
  <rect x="0" y="${h * 0.72}" width="${w}" height="${h * 0.28}" fill="url(#lake)"/>
  <g filter="url(#soft)">
    <ellipse cx="${w * pal.sunX}" cy="${h * 0.78}" rx="${w * 0.09}" ry="${h * 0.012}" fill="${pal.sunCore}" opacity="0.55"/>
    <ellipse cx="${w * pal.sunX}" cy="${h * 0.85}" rx="${w * 0.055}" ry="${h * 0.009}" fill="${pal.sunCore}" opacity="0.4"/>
    <ellipse cx="${w * 0.3}" cy="${h * 0.92}" rx="${w * 0.16}" ry="${h * 0.008}" fill="${pal.cloud}" opacity="0.25"/>
  </g>
  <path d="${hillsPath(w, h, h * 0.82, h * 0.028, 2.5, seed + 2)}" fill="${pal.hillNear}"/>
  <rect width="${w}" height="${h}" filter="url(#grain)" opacity="0.06"/>
</svg>`
}

async function makeFixtures(browser) {
  fs.mkdirSync(FIX_DIR, { recursive: true })
  const page = await browser.newPage()
  const specs = [
    { file: 'art-1.png', w: 1024, h: 1024, pal: PALETTES[0] },
    { file: 'art-2.png', w: 1024, h: 1024, pal: PALETTES[1] },
    { file: 'art-3.png', w: 1024, h: 1024, pal: PALETTES[2] },
    { file: 'art-4.png', w: 1024, h: 1024, pal: PALETTES[3] },
    { file: 'wide.png', w: 1536, h: 1024, pal: { ...PALETTES[0], seed: 21, sunX: 0.72, sunY: 0.34 } },
  ]
  for (const s of specs) {
    await page.setViewportSize({ width: s.w, height: s.h })
    await page.setContent(`<html><body style="margin:0;background:#000">${svgScene(s.w, s.h, s.pal)}</body></html>`)
    await page.screenshot({ path: path.join(FIX_DIR, s.file), clip: { x: 0, y: 0, width: s.w, height: s.h } })
  }
  await page.close()
}

// ————————————————————————————— 页面骨架 —————————————————————————————
const SHOWCASE_CSS = `
html, body, #root { height: 100%; }
body { margin: 0; }
.sh-root {
  height: 100vh; display: flex; flex-direction: column;
  background: var(--paper); color: var(--ink);
  font: 13px/1.55 var(--font-ui, system-ui, -apple-system, "PingFang SC", sans-serif);
}
.sh-head {
  flex: 0 0 auto; display: flex; align-items: flex-start; justify-content: space-between;
  gap: 16px; padding: 18px 28px 14px; border-bottom: 1px solid var(--ink-line);
}
.sh-head h1 { margin: 0; font-size: 17px; font-weight: 650; letter-spacing: .01em; }
.sh-head p { margin: 4px 0 0; font-size: 12px; color: var(--ink-2); max-width: 760px; }
.sh-head-actions { display: flex; gap: 8px; flex: 0 0 auto; }
.sh-btn {
  border: 1px solid var(--ink-line); background: transparent; color: var(--ink-2);
  font-size: 12px; padding: 4px 10px; border-radius: 8px; cursor: pointer;
  transition: border-color 140ms var(--ease), color 140ms var(--ease);
}
.sh-btn:hover { border-color: var(--ink-line-2); color: var(--ink); }
.sh-btn:focus-visible { outline: 2px solid var(--focus-ring); outline-offset: 1px; }
.sh-body { flex: 1 1 auto; min-height: 0; display: flex; }
.sh-main {
  flex: 1 1 auto; min-width: 0; overflow-y: auto;
  padding: 20px 28px 44px; display: flex; flex-direction: column; gap: 28px;
}
.sh-sec { display: flex; flex-direction: column; gap: 12px; }
.sh-sec h2 { margin: 0; font-size: 13px; font-weight: 650; }
.sh-sec-sub { margin: 3px 0 0; font-size: 12px; color: var(--ink-2); max-width: 820px; }
.sh-cards { display: flex; flex-wrap: wrap; gap: 18px; align-items: flex-start; }
.sh-item { margin: 0; display: flex; flex-direction: column; gap: 6px; }
.sh-item-body { width: 292px; }
.sh-item-body.wide { width: 572px; }
.sh-item figcaption { font-size: 11.5px; line-height: 1.5; color: var(--ink-2); max-width: 292px; }
.sh-item-body.wide + figcaption { max-width: 572px; }
.sh-notes { margin: 0; padding: 0; list-style: none; display: grid; gap: 4px; flex: 1 1 360px; min-width: 300px; max-width: 560px; }
.sh-notes li { font-size: 12px; color: var(--ink-2); line-height: 1.55; }
.sh-notes b { color: var(--ink); font-weight: 600; }
.sh-hub-mock {
  width: 560px; max-width: 100%; border: 1px solid var(--ink-line); border-radius: 12px;
  padding: 14px 18px 16px;
}
/* .hub-demo（demo.css）自带暖灰底色 + overflow:hidden；这里把它拉回 app 主题令牌，
   否则亮色主题下卡片区还是黑底深字。 */
.sh-hub-mock.hub-demo { height: auto; background: var(--paper-2); color: var(--ink); overflow: visible; }
.sh-composer-note { font-size: 11.5px; color: var(--ink-3); margin: 0 0 6px; }
.sh-aside {
  flex: 0 0 328px; min-height: 0; display: flex; flex-direction: column;
  border-left: 1px solid var(--ink-line); background: var(--paper-2);
}
.sh-aside-head {
  flex: 0 0 auto; display: flex; align-items: center; justify-content: space-between;
  padding: 12px 14px 8px; border-bottom: 1px solid var(--ink-line);
  font-size: 12px; font-weight: 600; color: var(--ink-2);
}
.sh-log { flex: 1 1 auto; min-height: 0; overflow-y: auto; padding: 8px 14px 16px; }
.sh-log-row {
  display: grid; grid-template-columns: 58px 40px minmax(0, 1fr); gap: 6px;
  padding: 3px 0; border-bottom: 1px dashed var(--ink-line);
  font-family: var(--font-mono); font-size: 11px; line-height: 1.45;
}
.sh-log-time { color: var(--ink-3); }
.sh-log-kind { color: var(--ink-3); }
.sh-log-text { color: var(--ink); word-break: break-all; }
.sh-log-empty { font-size: 12px; color: var(--ink-3); padding: 6px 0; }
.sh-dock { flex: 0 0 auto; border-top: 1px solid var(--ink-line); padding: 10px 28px 16px; background: var(--paper); }
.sh-dock-inner { max-width: 780px; margin: 0 auto; }
`.trim()

function writePage() {
  fs.mkdirSync(RUN_DIR, { recursive: true })
  fs.writeFileSync(
    path.join(RUN_DIR, 'index.html'),
    `<!doctype html><html lang="zh" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8">
<title>media output showcase</title>
<style>${SHOWCASE_CSS}</style>
</head><body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>`,
  )
  fs.writeFileSync(path.join(RUN_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react(), tailwindcss()], server: { fs: { allow: [APP] } } })
`)
  fs.writeFileSync(path.join(RUN_DIR, 'main.tsx'), MAIN_TSX)
}

// ————————————————————————————— 展示页（TSX） —————————————————————————————
// 注意：本段是普通字符串（不是模板字符串），所以不需要转义反引号，但也不能写 ``${}``。
const MAIN_TSX = [
  "import '../../src/index.css'",
  "import '../../src/hub/hub.css'",
  '',
  '// —— 假宿主（fake window.desktop）——',
  '// L0 一次性交接：宿主在 src 模块求值时消费 window.desktop ⇒ 必须在动态 import 之前摆好。',
  'const WS = "/Users/dev/ws"',
  'const FIX = "/e2e/_mediashowcase/fixtures/"',
  'const shaOf = (n: number) => n.toString(16).padStart(2, "0").repeat(32)',
  'const MISSING_SHA = "ff".repeat(32)',
  'const FIXTURE_FILE: Record<string, string> = {',
  '  [shaOf(1)]: "art-1.png",',
  '  [shaOf(2)]: "art-2.png",',
  '  [shaOf(3)]: "art-3.png",',
  '  [shaOf(4)]: "art-4.png",',
  '  [shaOf(5)]: "wide.png",',
  '}',
  '',
  'type LogEntry = { t: number; kind: string; text: string }',
  'const log: LogEntry[] = []',
  'const logSubs = new Set<() => void>()',
  'function pushLog(kind: string, text: string) {',
  '  log.push({ t: Date.now(), kind, text })',
  '  if (log.length > 300) log.shift()',
  '  for (const f of logSubs) f()',
  '}',
  'const shortSha = (s: string) => (s.length > 12 ? s.slice(0, 8) + "…" + s.slice(-4) : s)',
  '// 启动期的一串常规命令（读列表/切模式/建会话）不进日志 —— 日志要留给卡片动作。',
  'const NOISE_CMD = new Set(["ui", "list", "switch_mode", "switch_persona", "switch_model", "switch_effort", "new_session", "git_history", "git_snapshot", "mcp_list", "skills", "workspace_sync", "plugin_projects_list", "list_dir", "media_path"])',
  '',
  'const feeds: Array<(line: string) => void> = []',
  'let clip = ""',
  'let sessionSeq = 0',
  'const respond = (cmd: any, res: any) => {',
  '  setTimeout(() => {',
  '    const line = JSON.stringify({',
  '      event_type: "command_response", id: cmd?.id, ok: res?.ok !== false,',
  '      ...(res?.error ? { error: res.error } : {}),',
  '      ...(res?.code ? { code: res.code } : {}),',
  '      data: res?.data ?? {}, workspace: WS,',
  '    })',
  '    for (const f of [...feeds]) {',
  '      try { f(line) } catch { /* 订阅方自己炸不该带崩 fake */ }',
  '    }',
  '  }, 0)',
  '}',
  'const stub: Record<string, unknown> = {',
  '  startBridge: async () => ({ ok: true }),',
  '  command: async (cmd: any) => {',
  '    const type = String(cmd?.type || "")',
  '    const p = cmd?.payload ?? {}',
  '    const shown = JSON.stringify(p).replace(/[0-9a-f]{24,}/g, (m: string) => shortSha(m))',
  '    if (!NOISE_CMD.has(type)) pushLog("cmd", type + (shown && shown !== "{}" ? " " + shown : ""))',
  '    if (type === "new_session") {',
  '      const sid = "showcase-s" + (++sessionSeq)',
  '      respond(cmd, { data: { session_id: sid, sessions: [{ id: sid, title: "展示会话 " + sessionSeq }], todos: [], live: false } })',
  '      return { ok: true }',
  '    }',
  '    if (type === "media_path") {',
  '      const sha = String(p.sha || "")',
  '      if (sha.startsWith("ff") || !(sha in FIXTURE_FILE)) {',
  '        respond(cmd, { ok: false, error: "media not found", code: "media_missing" })',
  '        return { ok: true }',
  '      }',
  '      respond(cmd, { data: { path: "/Users/dev/.go-code/media/" + sha.slice(0, 2) + "/" + sha + ".png" } })',
  '      return { ok: true }',
  '    }',
  '    if (type === "media_save") {',
  '      respond(cmd, { data: { path: WS + "/assets/image-" + String(p.sha || "").slice(0, 16) + ".png", rel: "assets/image-" + String(p.sha || "").slice(0, 16) + ".png" } })',
  '      return { ok: true }',
  '    }',
  '    if (type === "media_save_artifact") {',
  '      respond(cmd, { data: { url: "open-artifact://artifact/art_showcase", view_url: "http://127.0.0.1:9/artifact/art_showcase" } })',
  '      return { ok: true }',
  '    }',
  '    respond(cmd, { data: {} })',
  '    return { ok: true }',
  '  },',
  '  onEvent: (cb: (line: string) => void) => {',
  '    feeds.push(cb)',
  '    return () => {',
  '      const i = feeds.indexOf(cb)',
  '      if (i >= 0) feeds.splice(i, 1)',
  '    }',
  '  },',
  '  onExit: () => () => {},',
  '  settingsGet: async () => ({}),',
  '  settingsSet: async () => ({ ok: true }),',
  '  startupMark: () => {},',
  '  surfaceIndex: async () => ({ version: 1, items: [] }),',
  '  surfaceCommand: async () => ({ ok: true, data: {} }),',
  '  surfaceAgentToken: async (id: string) => ({ ok: true, token: "showcase-" + id }),',
  '  surfaceAgent: async () => ({ ok: true, data: {} }),',
  '  onSurfaceAgentEvent: () => () => {},',
  '  mediaUrl: async (arg: any) => {',
  '    const p = String(arg?.path || "")',
  '    const sha = (p.match(/[0-9a-f]{24,}/) || [""])[0]',
  '    const file = FIXTURE_FILE[sha]',
  '    if (!file) return { ok: false, error: "media_missing" }',
  '    return { ok: true, url: FIX + file, abs: p }',
  '  },',
  '  showItemInFolder: async (p: string) => {',
  '    pushLog("host", "showItemInFolder " + p)',
  '    return { ok: true }',
  '  },',
  '  clipboardWrite: async (t: string) => {',
  '    clip = String(t)',
  '    pushLog("host", "clipboardWrite (" + clip.length + " chars)")',
  '    return { ok: true }',
  '  },',
  '}',
  'const fake = new Proxy(stub, {',
  '  get(t: any, k) {',
  '    if (typeof k === "symbol") return undefined',
  '    if (k === "then" || k === "toJSON") return undefined',
  '    if (k in t) return t[k]',
  '    return () => Promise.resolve({ ok: true })',
  '  },',
  '  set(t: any, k, v) { t[k] = v; return true },',
  '  deleteProperty(t: any, k) { delete t[k]; return true },',
  '})',
  ';(window as unknown as { __fake: unknown }).__fake = fake',
  ';(window as unknown as { desktop: unknown }).desktop = fake',
  '',
  'const { createRoot } = await import("react-dom/client")',
  'const React = await import("react")',
  'const { useState, useEffect, useMemo } = React',
  'const [{ default: Composer }, { MediaCard, MediaGroup }, { default: HubMedia }, { default: ToastView }, { UserBlock }, { AgentMessage }, { useAppStore }] = await Promise.all([',
  '  import("../../src/components/Composer"),',
  '  import("../../src/components/runtime/blocks/MediaCard"),',
  '  import("../../src/hub/HubMedia"),',
  '  import("../../src/components/ToastView"),',
  '  import("../../src/components/runtime/blocks/UserBlock"),',
  '  import("../../src/hub/ConversationMessage"),',
  '  import("../../src/store/useAppStore"),',
  '])',
  '',
  'const now = Date.now()',
  'const refOf = (n: number, over: Record<string, unknown> = {}) => ({',
  '  id: "med_" + shaOf(n).slice(0, 16),',
  '  sha256: shaOf(n),',
  '  kind: "image", mime: "image/png", bytes: 182000 + n * 1400,',
  '  width: n === 5 ? 1536 : 1024, height: 1024,',
  '  alt: "水彩山湖 " + n,',
  '  origin: {',
  '    source: "generated", tool: "image_gen", provider: "openai", model: "gpt-image-1",',
  '    prompt: "a quiet mountain lake at sunrise, soft watercolor, muted paper texture",',
  '    revised_prompt: "A serene mountain lake at sunrise, rendered in soft watercolor with a muted paper texture and warm light.",',
  '    params: { size: n === 5 ? "1536x1024" : "1024x1024", quality: "high", n: "1" },',
  '  },',
  '  ...over,',
  '})',
  'const blockOf = (over: Record<string, unknown>) => ({',
  '  kind: "media", id: 0, part: 0, status: "done", startedAt: now - 2000, mediaKind: "image", ...over,',
  '})',
  'const blocks = {',
  '  genDet: blockOf({ id: 1, status: "generating", previewTotal: 4, previewIndex: 1, previewDataUrl: FIX + "art-2.png", startedAt: now - 4200, sizeHint: "1024x1024" }),',
  '  genInd: blockOf({ id: 2, status: "generating", startedAt: now - 1400, sizeHint: "1024x1024" }),',
  '  genSlow: blockOf({ id: 6, status: "generating", startedAt: now - 47000, previewTotal: 4, previewIndex: 2, previewDataUrl: FIX + "art-3.png", sizeHint: "1024x1024" }),',
  '  genSlower: blockOf({ id: 7, status: "generating", startedAt: now - 95000, sizeHint: "1024x1024" }),',
  '  failed: blockOf({ id: 3, status: "failed", error: "the provider refused this prompt (content policy)", errorCode: "media_refused", sizeHint: "1024x1024" }),',
  '  failedTimeout: blockOf({ id: 8, status: "failed", error: "image generation timed out after 120s", errorCode: "media_timeout", sizeHint: "1024x1024" }),',
  '  done: blockOf({ id: 4, status: "done", ref: refOf(1), durMs: 8420 }),',
  '  doneWide: blockOf({ id: 9, status: "done", ref: refOf(5), durMs: 11200 }),',
  '  missing: blockOf({ id: 5, status: "done", ref: refOf(2, { id: "med_" + MISSING_SHA.slice(0, 16), sha256: MISSING_SHA, alt: "已被清理的图" }) }),',
  '  group: [1, 2, 3, 4].map((i) => blockOf({ id: 10 + i, status: "done", ref: refOf(i, { alt: "水彩山湖 " + i }) })),',
  '}',
  '',
  '// 一次生成的生命周期演示：不确定态 → 逐帧预览（真进度）→ 完成（真图 + 动作）。',
  'function LiveDemo() {',
  '  const [b, setB] = useState<any>(null)',
  '  const timers = React.useRef<number[]>([])',
  '  const clearAll = () => {',
  '    for (const t of timers.current) window.clearTimeout(t)',
  '    timers.current = []',
  '  }',
  '  useEffect(() => clearAll, [])',
  '  const play = () => {',
  '    clearAll()',
  '    const start = Date.now()',
  '    const at = (ms: number, fn: () => void) => { timers.current.push(window.setTimeout(fn, ms)) }',
  '    setB(blockOf({ id: 20, status: "generating", startedAt: start, sizeHint: "1024x1024" }))',
  '    at(1400, () => setB(blockOf({ id: 20, status: "generating", startedAt: start, sizeHint: "1024x1024", previewTotal: 4, previewIndex: 0, previewDataUrl: FIX + "art-2.png" })))',
  '    at(2400, () => setB(blockOf({ id: 20, status: "generating", startedAt: start, sizeHint: "1024x1024", previewTotal: 4, previewIndex: 1, previewDataUrl: FIX + "art-2.png" })))',
  '    at(3400, () => setB(blockOf({ id: 20, status: "generating", startedAt: start, sizeHint: "1024x1024", previewTotal: 4, previewIndex: 2, previewDataUrl: FIX + "art-2.png" })))',
  '    at(4400, () => setB(blockOf({ id: 20, status: "generating", startedAt: start, sizeHint: "1024x1024", previewTotal: 4, previewIndex: 3, previewDataUrl: FIX + "art-2.png", previewLast: true })))',
  '    at(5700, () => setB(blockOf({ id: 20, status: "done", ref: refOf(2), durMs: Date.now() - start })))',
  '  }',
  '  const reset = () => { clearAll(); setB(null) }',
  '  return (',
  '    <figure className="sh-item">',
  '      <div className="sh-item-body">',
  '        {b ? <MediaCard b={b} workspace={WS} /> : (',
  '          <div className="sh-btn" style={{ width: "100%", textAlign: "center", padding: "18px 0" }}>点「播放」看一次完整生成</div>',
  '        )}',
  '      </div>',
  '      <div style={{ display: "flex", gap: 6 }}>',
  '        <button className="sh-btn" type="button" onClick={play}>▶ 播放一次生成</button>',
  '        <button className="sh-btn" type="button" onClick={reset}>重置</button>',
  '      </div>',
  '      <figcaption>真生命周期：不确定态 → 预览帧 1/4…4/4（进度条按真比例走）→ 完成态出图 + 元信息 + 动作条。</figcaption>',
  '    </figure>',
  '  )',
  '}',
  '',
  'function LogPanel() {',
  '  const [, setTick] = useState(0)',
  '  useEffect(() => {',
  '    const f = () => setTick((x) => x + 1)',
  '    logSubs.add(f)',
  '    return () => { logSubs.delete(f) }',
  '  }, [])',
  '  const rows = log.slice().reverse()',
  '  return (',
  '    <aside className="sh-aside">',
  '      <div className="sh-aside-head">',
  '        <span>事件日志</span>',
  '        <span style={{ fontWeight: 400, fontFamily: "var(--font-mono)", fontSize: 11 }}>{rows.length}</span>',
  '      </div>',
  '      <div className="sh-log">',
  '        {rows.length === 0 ? <div className="sh-log-empty">点卡片上的按钮，这里会列出实际发出的命令与宿主调用。</div> : null}',
  '        {rows.map((r, i) => (',
  '          <div className="sh-log-row" key={r.t + "-" + (log.length - i)}>',
  '            <span className="sh-log-time">{new Date(r.t).toTimeString().slice(0, 8)}</span>',
  '            <span className="sh-log-kind">{r.kind}</span>',
  '            <span className="sh-log-text">{r.text}</span>',
  '          </div>',
  '        ))}',
  '      </div>',
  '    </aside>',
  '  )',
  '}',
  '',
  'function Showcase() {',
  '  const [theme, setTheme] = useState<"ink" | "paper">("ink")',
  '  useEffect(() => {',
  '    document.documentElement.setAttribute("data-theme", theme)',
  '  }, [theme])',
  '  useEffect(() => {',
  '    void useAppStore.getState().start(WS).then(() => {',
  '      if (!useAppStore.getState().activeSessionId) void useAppStore.getState().newSession()',
  '    })',
  '  }, [])',
  '  const userBlock = { kind: "user", id: 1, text: "帮我把这张图改成水彩风格，保留山和湖。", contents: [{ type: "image", content: FIX + "art-1.png" }] }',
  '  return (',
  '    <div className="sh-root">',
  '      <header className="sh-head">',
  '        <div>',
  '          <h1>图像输出 · 效果展示</h1>',
  '          <p>真组件（MediaCard / MediaGroup / HubMedia / UserBlock / Composer / ToastView）+ 真 store；假宿主只回执命令。所有按钮都可点，右侧日志是它实际发出的命令。</p>',
  '        </div>',
  '        <div className="sh-head-actions">',
  '          <button className="sh-btn" type="button" onClick={() => setTheme((t) => (t === "ink" ? "paper" : "ink"))}>',
  '            {theme === "ink" ? "切到亮色（paper）" : "切回深色（ink）"}',
  '          </button>',
  '        </div>',
  '      </header>',
  '      <div className="sh-body">',
  '        <main className="sh-main">',
  '          <section className="sh-sec">',
  '            <div>',
  '              <h2>生成中</h2>',
  '              <p className="sh-sec-sub">进度要么是真的，要么不画：只有上游声明了总帧数才画进度条与计数；否则画不确定条 + 已用时，从不编百分比。</p>',
  '            </div>',
  '            <div className="sh-cards">',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body"><MediaCard b={blocks.genDet as any} workspace={WS} /></div>',
  '                <figcaption>有真实进度（预览 2/4）+ 模糊预览帧 + 已用时 + 停止。</figcaption>',
  '              </figure>',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body"><MediaCard b={blocks.genInd as any} workspace={WS} /></div>',
  '                <figcaption>上游没给总帧数：不确定条，不写「2/4」，不猜百分比。</figcaption>',
  '              </figure>',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body"><MediaCard b={blocks.genSlow as any} workspace={WS} /></div>',
  '                <figcaption>超过 45 秒：「比通常慢，仍在生成」。</figcaption>',
  '              </figure>',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body"><MediaCard b={blocks.genSlower as any} workspace={WS} /></div>',
  '                <figcaption>超过 90 秒：「可以切走，生成会在后台继续」。</figcaption>',
  '              </figure>',
  '              <LiveDemo />',
  '            </div>',
  '          </section>',
  '',
  '          <section className="sh-sec">',
  '            <div>',
  '              <h2>失败</h2>',
  '              <p className="sh-sec-sub">原位失败态：role=alert、原因原文 + 稳定分类码，没有动作条（不能对着一张没生成的图继续改）。</p>',
  '            </div>',
  '            <div className="sh-cards">',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body"><MediaCard b={blocks.failed as any} workspace={WS} /></div>',
  '                <figcaption>被拒（media_refused）。</figcaption>',
  '              </figure>',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body"><MediaCard b={blocks.failedTimeout as any} workspace={WS} /></div>',
  '                <figcaption>超时（media_timeout）。</figcaption>',
  '              </figure>',
  '            </div>',
  '          </section>',
  '',
  '          <section className="sh-sec">',
  '            <div>',
  '              <h2>完成 · 单张</h2>',
  '              <p className="sh-sec-sub">缩略图（点开灯箱，Esc 关）+ 元信息（模型 / 尺寸 / med_id）+ 六个动作。所有动作都是真的，会在右侧日志留下命令。</p>',
  '            </div>',
  '            <div className="sh-cards">',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body"><MediaCard b={blocks.done as any} workspace={WS} /></div>',
  '                <figcaption>1024×1024 · gpt-image-1。</figcaption>',
  '              </figure>',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body"><MediaCard b={blocks.doneWide as any} workspace={WS} /></div>',
  '                <figcaption>1536×1024：卡片按真实宽高比排，不裁切。</figcaption>',
  '              </figure>',
  '              <ul className="sh-notes">',
  '                <li><b>用这张图继续改</b>（主按钮，实心）：取回字节 → 进下方输入框草稿（图 + 「用这张图继续改：」），不自动发送。</li>',
  '                <li><b>重新生成</b>：发一条带原 prompt + size/quality/n（有原图时带 reference）的请求。</li>',
  '                <li><b>保存到工作区</b>：bridge 复制到 &lt;工作区&gt;/assets/，toast 显示落盘路径。</li>',
  '                <li><b>保存为产物</b>：经产物平台发布成 page 产物，成功后 toast。</li>',
  '                <li><b>复制提示词</b>：剪贴板真的写入 prompt，按钮短暂变「已复制」。</li>',
  '                <li><b>在 Finder 中显示</b>：宿主 showItemInFolder 收到媒体库绝对路径。</li>',
  '              </ul>',
  '            </div>',
  '          </section>',
  '',
  '          <section className="sh-sec">',
  '            <div>',
  '              <h2>完成 · 多张一组</h2>',
  '              <p className="sh-sec-sub">一次生成多张时并排成网格（2 张 2 列，3-4 张 2×2），每张独立可点开、独立带动作。</p>',
  '            </div>',
  '            <div className="sh-cards">',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body wide"><MediaGroup blocks={blocks.group as any} workspace={WS} /></div>',
  '                <figcaption>4 张 → 2×2 网格（data-n=4）。</figcaption>',
  '              </figure>',
  '            </div>',
  '          </section>',
  '',
  '          <section className="sh-sec">',
  '            <div>',
  '              <h2>缺文件</h2>',
  '              <p className="sh-sec-sub">媒体库里找不到这张图（被清理/换了机器）：原位 role=alert + 原因，写动作禁用 —— 绝不静默显示空白。</p>',
  '            </div>',
  '            <div className="sh-cards">',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body"><MediaCard b={blocks.missing as any} workspace={WS} /></div>',
  '                <figcaption>「产物文件已不在本地」+ 错误码，动作条禁用。</figcaption>',
  '              </figure>',
  '            </div>',
  '          </section>',
  '',
  '          <section className="sh-sec">',
  '            <div>',
  '              <h2>Hub 时间线（只读）</h2>',
  '              <p className="sh-sec-sub">Hub 里共用同一张卡片，但不挂写动作（那些属于主对话页的 Composer）；图、灯箱、元信息都在。</p>',
  '            </div>',
  '            <div className="sh-cards">',
  '              <figure className="sh-item">',
  '                <div className="sh-hub-mock hub-demo">',
  '                  <AgentMessage name="Luna" role="图像生成" time="14:32" dateTime="2026-12-16T14:32:00">',
  '                    <div style={{ marginBottom: 8 }}>好的，已经按你的描述生成了一张：</div>',
  '                    <HubMedia media={[refOf(3)] as any} />',
  '                  </AgentMessage>',
  '                </div>',
  '                <figcaption>只读形态：没有动作条，灯箱仍可点开。</figcaption>',
  '              </figure>',
  '            </div>',
  '          </section>',
  '',
  '          <section className="sh-sec">',
  '            <div>',
  '              <h2>用户上传的图（历史消息）</h2>',
  '              <p className="sh-sec-sub">用户附图走自己的气泡排布（UserBlock），点开灯箱；它和模型产出的卡片是两套形态，不要混。</p>',
  '            </div>',
  '            <div className="sh-cards">',
  '              <figure className="sh-item">',
  '                <div className="sh-item-body"><UserBlock b={userBlock as any} /></div>',
  '                <figcaption>一条带附图的用户消息。</figcaption>',
  '              </figure>',
  '            </div>',
  '          </section>',
  '        </main>',
  '        <LogPanel />',
  '      </div>',
  '      <div className="sh-dock">',
  '        <div className="sh-dock-inner">',
  '          <p className="sh-composer-note">点上方卡片里的「用这张图继续改」→ 图片作为附件进入这个输入框（并预填一句），不自动发送。</p>',
  '          <Composer />',
  '        </div>',
  '      </div>',
  '      <ToastView />',
  '    </div>',
  '  )',
  '}',
  '',
  'createRoot(document.getElementById("root")!).render(<Showcase />)',
  '',
].join('\n')

// ————————————————————————————— 主流程 —————————————————————————————
const server = { proc: null }
const cleanup = () => {
  try { server.proc?.kill('SIGTERM') } catch { /* 已退出 */ }
  if (process.env.SHOWCASE_KEEP) return
  try { fs.rmSync(RUN_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)
process.on('SIGINT', () => process.exit(0))

const browser = await chromium.launch({ headless: true, channel: 'chrome' })
await makeFixtures(browser)
writePage()

server.proc = spawn(
  'node',
  [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(RUN_DIR, 'vite.config.mts')],
  { cwd: APP, stdio: 'pipe' },
)
server.proc.stderr.on('data', (d) => {
  const s = String(d)
  if (!/ready in|Local:/.test(s)) process.stderr.write(s)
})

await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'showcase:media-output', child: server.proc })

if (shotPath) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 960 } })
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  page.on('console', (m) => {
    const t = m.text()
    if (m.type() === 'error' && !/favicon|Failed to load resource/.test(t)) errs.push(t.slice(0, 200))
  })
  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => document.querySelectorAll('.mc-card').length >= 9, null, { timeout: 30000 })
  await page.waitForTimeout(600)

  // 1) 全页（展开滚动，便于一张图看全；app 的 index.css 把 html/body 钉成 100% +
  //    overflow:hidden，截图模式要一起解开，否则 fullPage 只画到第一屏）
  await page.addStyleTag({ content: 'html, body, #root { height: auto !important; overflow: visible !important; } .sh-root { height: auto !important; } .sh-main { overflow: visible !important; } * { content-visibility: visible !important; }' })
  // 全页截图前把所有懒加载图片拉齐（loading=lazy 的图在视口外时不会加载，截出来是空块）
  await page.evaluate(async () => {
    for (const img of [...document.images]) img.loading = 'eager'
    await Promise.all([...document.images].map((img) => (img.complete && img.naturalWidth > 0
      ? null
      : new Promise((r) => { img.onload = r; img.onerror = r }))))
  })
  await page.waitForTimeout(300)
  const base = shotPath.endsWith('.png') ? shotPath.slice(0, -4) : shotPath
  await page.screenshot({ path: base + '.png', fullPage: true })
  console.log('📸 ' + base + '.png')

  // 2) 亮色主题
  const paperShot = base + '-paper.png'
  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'paper'))
  await page.waitForTimeout(300)
  await page.screenshot({ path: paperShot, fullPage: true })
  console.log('📸 ' + paperShot)

  // 3) 回到交互布局（带滚动 + 底部输入框），点「用这张图继续改」→ Composer 附件 + 草稿
  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => document.querySelectorAll('.mc-card').length >= 9, null, { timeout: 30000 })
  await page.waitForTimeout(500)
  await page.locator('[data-status="done"] .mc-act-primary').first().click()
  await page.waitForFunction(() => document.querySelectorAll('.cy-imgs .cy-im').length === 1, null, { timeout: 15000 }).catch(() => {})
  await page.waitForTimeout(400)
  const editShot = base + '-edit.png'
  await page.screenshot({ path: editShot })
  console.log('📸 ' + editShot)

  // 4) 灯箱
  await page.locator('.mc-thumb').first().click()
  await page.waitForTimeout(350)
  const lbShot = base + '-lightbox.png'
  await page.screenshot({ path: lbShot })
  console.log('📸 ' + lbShot)
  await page.keyboard.press('Escape')

  if (errs.length) {
    console.error('页面错误：\n  ' + errs.join('\n  '))
  } else {
    console.log('✅ 页面无报错')
  }
  await browser.close()
  process.exit(0)
}

await browser.close()
console.log(`\n图像输出展示页：${PROBE_URL}\n（假宿主；Ctrl+C 退出）`)
if (!noOpen && process.platform === 'darwin') {
  spawn('open', [PROBE_URL], { stdio: 'ignore' }).unref()
}
// 保持进程存活（vite 子进程还在跑）直到 Ctrl+C
await new Promise(() => {})
