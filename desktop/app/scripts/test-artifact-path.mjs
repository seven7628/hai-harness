#!/usr/bin/env node
// 全局产物库（Phase 3a）：渲染层的**列表请求 / 路径口径 / 来源标记**。
//
// 这一组全是"错了不报错、只会显示一条假路径"的静默失败，必须单独钉：
//   ① 列表请求又带上当前 workspace → 别的项目发布的产物在产物页里消失（用户以为丢了）；
//   ② 没有 workspace 就拒发列表 → 没打开项目时产物页永远空白；
//   ③ `absOf` 拿当前 workspace 拼 → 跨工作区条目拼出一条不存在的路径（"在访达中显示"
//      必然失败，而且看起来像产物坏了）；
//   ④ root 缺失时**猜**一个 → 与 ③ 同病，且更难查（老 bridge 下所有路径都像对的）；
//   ⑤ 切工作区把 artifacts.items 清掉 → 切完产物页空着，要手动重进才重拉。
//
// 用法：cd desktop/app && npm run test:artifact-path
// 退出码：全通过 0；任一断言失败非 0。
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

// 1) localStorage 垫片（store 模块加载时读偏好/标题覆盖）
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

// 2) mock window.desktop —— 必须在 require bundle 之前摆好：store 求值时按"有没有宿主桥"
//    选 transport。这里选 electron 档，才能**看见列表请求的 payload**（浏览器 mock 档
//    请求不出进程，断言不到"有没有带 workspace"）。
const calls = { list: [], command: [] }
const ROOT = '/mock/.go-code/artifacts'
let listReply = null
const nextListReply = () => listReply ?? {
  ok: true,
  items: [{
    id: 'art_00000001',
    title: 'Demo',
    entry: 'demo/index.html',
    workspace: '/mock/proj-billing',
    type: 'html',
    latest: 1,
    fileCount: 2,
    totalBytes: 2048,
    coverVersion: 0,
    coverHash: '',
    updatedAt: '2026-11-24T00:00:00Z',
    entryMissing: false,
  }],
  total: 1,
  root: ROOT,
  readonly: false,
}
global.window = {
  desktop: {
    command: async (req) => {
      calls.command.push(req)
      // 切工作区会连带发 workspace_add / list / skills / git：一律回一个容错的空回执，
      // 这条测试只关心 artifacts 切片有没有被清掉。
      return { ok: true, data: {} }
    },
    artifactList: async (req) => {
      calls.list.push(req)
      return nextListReply()
    },
  },
}
global.window.__haiClaimHostApi = () => global.window.desktop ?? null

// 3) esbuild 打包真实 store → CJS → require
const dir = mkdtempSync(join(tmpdir(), 'artifact-path-'))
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
// 纯函数单独打一份：store bundle 的导出面只有 store 本身（entry = useAppStore.ts）。
const libFile = join(dir, 'artifactPath.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/artifactPath.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile: libFile,
  logLevel: 'silent',
})
const { artifactAbsPath, artifactSourceName } = require(libFile)

const state = () => useAppStore.getState()
// refreshArtifacts 是 fire-and-forget（void transport...then）：等一拍微任务再断言。
const settle = () => new Promise((r) => setTimeout(r, 0))

async function main() {
  // ===== A. 纯函数：绝对路径 = root + '/' + entry =====
  assert(artifactAbsPath(ROOT, 'demo/index.html') === `${ROOT}/demo/index.html`,
    `绝对路径必须是 root + '/' + entry（实际 ${artifactAbsPath(ROOT, 'demo/index.html')}）`)
  assert(artifactAbsPath(`${ROOT}/`, 'demo/index.html') === `${ROOT}/demo/index.html`,
    'root 末尾的斜杠要归一化（否则拼出双斜杠）')
  assert(artifactAbsPath(undefined, 'demo/index.html') === 'demo/index.html',
    'root 缺失时返回 entry 本身（不拿当前 workspace 编路径）')
  assert(artifactAbsPath('', 'demo/index.html') === 'demo/index.html', 'root 空串与缺失同义')
  assert(artifactAbsPath(ROOT, '/abs/already/index.html') === '/abs/already/index.html',
    'entry 已经是绝对路径时原样返回（老数据/Board 节点）')
  assert(artifactAbsPath(ROOT, '') === '', 'entry 为空 → 空串（调用方据此不出"复制路径"）')
  assert(artifactAbsPath(ROOT, '  demo/index.html  ') === `${ROOT}/demo/index.html`,
    'entry 两侧空白要裁掉')

  // ===== B. 纯函数：来源 badge = basename =====
  assert(artifactSourceName('/Users/x/proj-billing') === 'proj-billing', '来源显示名取 basename')
  assert(artifactSourceName('/Users/x/proj-billing/') === 'proj-billing', '结尾斜杠不影响 basename')
  assert(artifactSourceName('') === '' && artifactSourceName(undefined) === '',
    '空来源 → 空串（组件据此显示「全局库」）')

  // ===== C. 列表请求**不带** workspace，回执的 root 落进 state =====
  calls.list.length = 0
  useAppStore.setState({ workspace: '/mock/workspace' })
  state().refreshArtifacts()
  await settle()
  assert(calls.list.length === 1, `刷新必须发一次列表请求（实际 ${calls.list.length} 次）`)
  const req = calls.list[0]
  assert(req.workspace === undefined,
    `列表请求**不能**带当前 workspace（那是"只看本项目"，跨工作区产物会消失）：${JSON.stringify(req)}`)
  assert(req.limit > 0 && req.sort === 'updated', `筛选/排序仍要下发：${JSON.stringify(req)}`)
  assert(state().artifacts.items.length === 1, '回执的 items 要写进 state')
  assert(state().artifacts.root === ROOT, `回执的 root 要写进 state（实际 ${String(state().artifacts.root)}）`)
  assert(state().artifacts.items[0].workspace === '/mock/proj-billing',
    '列表项的来源工作区要原样保留（badge 只认它）')

  // ===== D. 没有活动工作区也能拉列表（迁移前这里会停在「未选择工作区」）=====
  calls.list.length = 0
  useAppStore.setState({ workspace: undefined })
  useAppStore.setState((s) => ({ artifacts: { ...s.artifacts, error: '未选择工作区', items: [] } }))
  state().refreshArtifacts()
  await settle()
  assert(calls.list.length === 1, `没有 workspace 也要发请求（实际 ${calls.list.length} 次）`)
  assert(state().artifacts.error === '', `不许再报「未选择工作区」（实际 ${JSON.stringify(state().artifacts.error)}）`)
  assert(state().artifacts.items.length === 1, '没有 workspace 时列表照样要有内容')

  // ===== E. 老 bridge 不回 root：state 里是 undefined，不编造 =====
  calls.list.length = 0
  listReply = { ok: true, items: [], total: 0, readonly: false }
  useAppStore.setState({ workspace: '/mock/workspace' })
  state().refreshArtifacts()
  await settle()
  assert(state().artifacts.root === undefined, `老 bridge 缺 root 时保持 undefined（实际 ${String(state().artifacts.root)}）`)
  listReply = null

  // ===== F. 切工作区不清产物列表（全局列表与 ws 无关）=====
  useAppStore.setState({ workspace: '/mock/workspace' })
  state().refreshArtifacts()
  await settle()
  const before = state().artifacts.items
  assert(before.length === 1, '前置：列表里有一条')
  state().setActiveWorkspace('/mock/proj-billing')
  await settle()
  assert(state().workspace === '/mock/proj-billing', '前置：工作区确实切了')
  assert(state().artifacts.items === before,
    '切工作区不得清 artifacts.items（清了就成了"切完空着，得手动重进才重拉"）')
  assert(state().artifacts.root === ROOT, '切工作区也不得丢 root（同一份全局快照）')

  console.log(`\n全部通过（${pass} 条断言）`)
}

main().catch((e) => {
  console.error(`\n❌ ${e instanceof Error ? e.message : e}`)
  process.exit(1)
})
