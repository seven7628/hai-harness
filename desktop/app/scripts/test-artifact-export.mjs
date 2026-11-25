#!/usr/bin/env node
// X2 前端入口验收（store 侧，Node 直接跑）：导出动作的三种格式与失败语义。
//
// 为什么单测这一层：导出是"用户点一下，东西要出现在访达里"。实现错了不会报错，
// 只会表现为——
//   ① 点了没反应（没发 IPC / 发了空 workspace）；
//   ② 成功了没提示也没定位（用户不知道文件去哪了，等于没导出）；
//   ③ 失败静默（磁盘满/只读挂载时用户以为导出了，拿去发给人发现是空的）；
//   ④ Markdown 有损转换没说（外链图片没内联，用户以为导全了）。
//
// 用法：cd desktop/app && npm run test:artifact-export
import { build } from 'esbuild'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

const calls = { export: [], reveal: [] }
let exportReply = null
global.window = {
  desktop: {
    command: async () => ({ ok: true }),
    artifactExport: async (req) => {
      calls.export.push(req)
      // 回执形状与 Phase 2 的主进程一致：root = 全局库根，path 落在 <root>/exports/ 下。
      return exportReply ?? { ok: true, root: ROOT, path: `${ROOT}/exports/t-v1.html`, bytes: 10, warnings: [] }
    },
    showItemInFolder: async (p) => {
      calls.reveal.push(p)
      return { ok: true }
    },
    embedStatus: async () => ({ ready: true, visible: true, attached: true, targets: [], activeId: null }),
  },
}
global.window.__haiClaimHostApi = () => global.window.desktop ?? null

const dir = mkdtempSync(join(tmpdir(), 'artifact-export-'))
const outfile = join(dir, 'store-bundle.cjs')
await build({
  entryPoints: [join(__dirname, '../src/store/useAppStore.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
  loader: { '.md': 'text', '.svg': 'text', '.png': 'dataurl' },
})
const { useAppStore } = require(outfile)

const WS = '/mock/ws'
// 全局产物库根（Phase 2）：导出落点是 `<root>/exports/`，不在工作区的 `.artifacts/exports/`。
const ROOT = '/mock/home/.go-code/artifacts'
const ID = 'art_3f9a2c1b'

function reset() {
  calls.export.length = 0
  calls.reveal.length = 0
  exportReply = null
  useAppStore.setState({ workspace: WS, activeSessionId: 's1', toast: null })
}

async function main() {
  assert(typeof useAppStore.getState().exportArtifact === 'function', 'store 必须有 exportArtifact')

  // ===== 三种格式都带 workspace / id / 版本 =====
  for (const format of ['html', 'markdown', 'zip']) {
    reset()
    const r = await useAppStore.getState().exportArtifact(ID, format, 3)
    assert(r.ok, `${format} 导出应成功（实际 ${JSON.stringify(r)}）`)
    assert(calls.export.length === 1, `${format}：应恰好发一次导出请求（实际 ${calls.export.length}）`)
    const req = calls.export[0]
    // workspace 仍要带（审计/预览会话用它），但它不再是"产物归属"——跨工作区改稿是允许的。
    assert(req.workspace === WS && req.id === ID && req.format === format && req.version === 3,
      `${format}：请求字段不对 ${JSON.stringify(req)}`)
  }

  // ===== 成功后：toast 带路径 + 在访达里定位 =====
  reset()
  await useAppStore.getState().exportArtifact(ID, 'html', 1)
  const toast = useAppStore.getState().toast
  assert(!!toast && String(toast.msg ?? '').includes(`${ROOT}/exports/`),
    `成功 toast 必须给出全局库的落点（否则用户不知道文件在哪）：${JSON.stringify(toast)}`)
  assert(calls.reveal.length === 1 && calls.reveal[0].includes(`${ROOT}/exports/`),
    `成功后必须在访达/资源管理器里定位导出文件：${JSON.stringify(calls.reveal)}`)
  assert(!String(toast.msg ?? '').includes('.artifacts/'),
    `toast 里不许再出现工作区内的旧落点 .artifacts/：${JSON.stringify(toast)}`)

  // ===== Markdown 有损：warnings 要进 toast =====
  reset()
  exportReply = { ok: true, root: ROOT, path: `${ROOT}/exports/t-v1.md`, bytes: 10, warnings: ['外链图片未内联（有损转换）'] }
  await useAppStore.getState().exportArtifact(ID, 'markdown', 1)
  const warnToast = String(useAppStore.getState().toast?.msg ?? '')
  assert(warnToast.includes('外链图片未内联'),
    `Markdown 的 warnings 必须让用户看到（否则以为导全了）：${JSON.stringify(warnToast)}`)

  // ===== 失败：按错误码给可行动的文案，且不定位文件 =====
  reset()
  exportReply = { ok: false, error: 'unsupported format', code: 'UNSUPPORTED' }
  const bad = await useAppStore.getState().exportArtifact(ID, 'html', 1)
  assert(bad.ok === false, '不支持格式必须失败')
  assert(String(useAppStore.getState().toast?.msg ?? '').includes('不支持'),
    `UNSUPPORTED 要给出"不支持"的说法：${JSON.stringify(useAppStore.getState().toast)}`)
  assert(calls.reveal.length === 0, '失败时不该去定位文件')

  reset()
  exportReply = { ok: false, error: 'disk full', code: 'EXPORT_FAILED' }
  await useAppStore.getState().exportArtifact(ID, 'zip', 1)
  assert(String(useAppStore.getState().toast?.msg ?? '').includes('disk full'),
    `未知失败要把原因带给用户：${JSON.stringify(useAppStore.getState().toast)}`)

  // ===== 没有工作区：直接失败，不发请求（不制造必然失败的 IPC）=====
  reset()
  useAppStore.setState({ workspace: '' })
  const noWs = await useAppStore.getState().exportArtifact(ID, 'html', 1)
  assert(noWs.ok === false && calls.export.length === 0, '没有工作区时不该发导出请求')

  console.log(`PASS ${pass} 项断言（导出前端入口）`)
}

main().catch((e) => {
  console.error('FAIL', e instanceof Error ? e.message : e)
  process.exit(1)
})
