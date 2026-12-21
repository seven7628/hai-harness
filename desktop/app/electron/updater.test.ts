// updater.test.ts — 自更新核心单测（node:test，纯 Node 不启 Electron）。
//
// 为什么这些断言值钱（都是「写错了会静默毁掉一次更新」的点）：
//   ① semver 比较误判 → 要么永远提示「已是最新」，要么反复提示同一个旧版本；
//   ② 资产选错（选到 dmg / 别的架构 / 选到 .blockmap）→ 下载 120 MB 之后才发现装不了；
//   ③ 校验和被跳过或算错 → 半截/被篡改的包被当成好包解压、替换正在用的 .app；
//   ④ 安装脚本的路径没转义 → 用户名/目录带空格或引号时 rm/mv 打错目标（最坏删错目录）；
//   ⑤ 解压后不校验版本 → 缓存里旧 zip 把用户「降级」到旧版本，界面却显示已更新。
//
// 运行：cd desktop/app && npm run test:update（esbuild bundle 后 node --test）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import * as fs from 'node:fs'
import * as os from 'node:os'
import * as path from 'node:path'
import * as http from 'node:http'
import * as crypto from 'node:crypto'
import {
  buildInstallScript,
  checkForUpdate,
  cleanupStale,
  compareVersions,
  downloadUpdate,
  installBlockFor,
  normalizeVersion,
  parseSha256Sums,
  parseVersion,
  pickUpdateAsset,
  prepareInstall,
  readBundleVersion,
  releasesPageUrl,
  safeAssetName,
  shQuote,
  startInstall,
  updateDir,
  zipPathFor,
  type RunCmd,
  type UpdateEnv,
} from './updater.ts'

const sha256 = (buf: Buffer) => crypto.createHash('sha256').update(buf).digest('hex')

function tmpDir(prefix: string): string {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix))
}

function envOf(over: Partial<UpdateEnv> = {}): UpdateEnv {
  return {
    currentVersion: '0.5.1',
    platform: 'darwin',
    arch: 'arm64',
    packaged: true,
    userDataDir: tmpDir('hai-upd-'),
    appBundlePath: '/Applications/HAI.app',
    pid: 12345,
    ...over,
  }
}

// —— 本地假 GitHub（路由由 handler 决定）——
async function withServer(
  handler: (req: http.IncomingMessage, res: http.ServerResponse) => void,
  fn: (base: string) => Promise<void>,
): Promise<void> {
  const srv = http.createServer(handler)
  await new Promise<void>((resolve) => srv.listen(0, '127.0.0.1', () => resolve()))
  const addr = srv.address()
  const port = typeof addr === 'object' && addr ? addr.port : 0
  try {
    await fn(`http://127.0.0.1:${port}`)
  } finally {
    await new Promise<void>((resolve) => srv.close(() => resolve()))
  }
}

// ———————————————————————— 版本号 ————————————————————————

test('compareVersions：数值顺序 / 预发布 / 非法输入', () => {
  assert.equal(compareVersions('0.5.1', '0.5.0'), 1)
  assert.equal(compareVersions('0.5.0', '0.5.1'), -1)
  assert.equal(compareVersions('0.5.1', '0.5.1'), 0)
  assert.equal(compareVersions('v0.6.0', '0.5.9'), 1)
  assert.equal(compareVersions('1.0.0', '0.99.99'), 1)
  // 正式版 > 同号预发布
  assert.equal(compareVersions('0.6.0', '0.6.0-rc.1'), 1)
  // 预发布按数字比较（rc.10 > rc.2）
  assert.equal(compareVersions('0.6.0-rc.10', '0.6.0-rc.2'), 1)
  // 数字标识符 < 字母数字
  assert.equal(compareVersions('0.6.0-1', '0.6.0-alpha'), -1)
  // 非法版本退化为 0.0.0（不抛）
  assert.equal(compareVersions('not-a-version', '0.0.1'), -1)
  assert.equal(compareVersions('', '0.5.1'), -1)
  assert.deepEqual(parseVersion('v1.2.3-rc.1'), { nums: [1, 2, 3], pre: ['rc', '1'] })
  assert.equal(normalizeVersion('v0.5.1'), '0.5.1')
})

// ———————————————————————— 资产选择 / 校验和 ————————————————————————

test('pickUpdateAsset：只挑本架构的 zip + SHA256SUMS.txt', () => {
  const assets = [
    { name: 'HAI-0.6.0-arm64.dmg', size: 1, browser_download_url: 'https://x/dmg' },
    { name: 'HAI-0.6.0-arm64.zip.blockmap', size: 2, browser_download_url: 'https://x/bm' },
    { name: 'HAI-0.6.0-arm64.zip', size: 3, browser_download_url: 'https://x/zip' },
    { name: 'HAI-0.6.0-x64.zip', size: 4, browser_download_url: 'https://x/x64' },
    { name: 'SHA256SUMS.txt', size: 5, browser_download_url: 'https://x/sums' },
  ]
  const p = pickUpdateAsset(assets, '0.6.0', 'arm64')
  assert.equal(p.zip?.name, 'HAI-0.6.0-arm64.zip')
  assert.equal(p.sums?.name, 'SHA256SUMS.txt')
  // 只认 zip：拿不到别的架构
  const onlyX64 = pickUpdateAsset(assets, '0.6.0', 'x64')
  assert.equal(onlyX64.zip?.name, 'HAI-0.6.0-x64.zip')
  const none = pickUpdateAsset(
    [{ name: 'HAI-0.6.0-arm64.dmg', size: 1, browser_download_url: 'https://x/dmg' }],
    '0.6.0',
    'arm64',
  )
  assert.equal(none.zip, undefined)
  assert.equal(none.sums, undefined)
  assert.equal(pickUpdateAsset([], '0.6.0', 'arm64').zip, undefined)
})

test('parseSha256Sums：shasum 格式（含 * 前缀与空行）', () => {
  const a = 'a'.repeat(64)
  const b = 'B'.repeat(64)
  const text = `${a}  HAI-0.6.0-arm64.zip\n${b} *HAI-0.6.0-arm64.dmg\n\nnot a line\n`
  const m = parseSha256Sums(text)
  assert.equal(m['HAI-0.6.0-arm64.zip'], a)
  assert.equal(m['HAI-0.6.0-arm64.dmg'], b.toLowerCase())
  assert.equal(Object.keys(m).length, 2)
})

test('safeAssetName：远端给的资产名不能带路径', () => {
  assert.equal(safeAssetName('HAI-0.6.0-arm64.zip'), 'HAI-0.6.0-arm64.zip')
  assert.equal(safeAssetName('../../evil.sh'), 'evil.sh.zip')
  assert.equal(safeAssetName('a/b/c.zip'), 'c.zip')
  assert.equal(safeAssetName(''), 'update.zip')
})

// ———————————————————————— 检查更新 ————————————————————————

function releaseJson(over: Record<string, unknown> = {}) {
  return JSON.stringify({
    tag_name: 'v0.6.0',
    name: 'v0.6.0',
    body: '### 新功能\n- 图像输出\n',
    html_url: 'https://github.com/seven7628/hai-harness/releases/tag/v0.6.0',
    published_at: '2026-12-20T00:00:00Z',
    draft: false,
    prerelease: false,
    assets: [
      { name: 'HAI-0.6.0-arm64.dmg', size: 100, browser_download_url: 'PLACEHOLDER' },
      { name: 'HAI-0.6.0-arm64.zip', size: 4, browser_download_url: 'PLACEHOLDER' },
      { name: 'SHA256SUMS.txt', size: 100, browser_download_url: 'PLACEHOLDER' },
    ],
    ...over,
  })
}

test('checkForUpdate：有更新 → 选 zip + 取 SHA256SUMS 校验和', async () => {
  const payload = Buffer.from('zip!')
  const digest = sha256(payload)
  await withServer(
    (req, res) => {
      const u = req.url || ''
      if (u === '/repos/seven7628/hai-harness/releases/latest') {
        res.setHeader('content-type', 'application/json')
        res.end(
          releaseJson({
            assets: [
              { name: 'HAI-0.6.0-arm64.dmg', size: 10, browser_download_url: 'https://example.invalid/dmg' },
              { name: 'HAI-0.6.0-arm64.zip', size: payload.length, browser_download_url: 'https://example.invalid/zip' },
              { name: 'SHA256SUMS.txt', size: 90, browser_download_url: 'https://example.invalid/sums' },
            ],
          }),
        )
        return
      }
      if (u === '/sums') {
        res.end(`${digest}  HAI-0.6.0-arm64.zip\n`)
        return
      }
      if (u === '/zip') {
        res.end(payload)
        return
      }
      res.statusCode = 404
      res.end('nope')
    },
    async (base) => {
      const env = envOf({ currentVersion: '0.5.1', apiBase: base })
      // 把 JSON 里的绝对 URL 指到本地假服务器（https://example.invalid → base）
      const f: typeof fetch = async (input, init) => {
        const url = String(input).replace('https://example.invalid/zip', `${base}/zip`).replace('https://example.invalid/sums', `${base}/sums`)
        return fetch(url, init)
      }
      const r = await checkForUpdate({ ...env, fetchImpl: f })
      assert.equal(r.ok, true)
      assert.equal(r.current, '0.5.1')
      assert.equal(r.latest, '0.6.0')
      assert.equal(r.hasUpdate, true)
      assert.equal(r.canInstall, true)
      assert.equal(r.asset?.name, 'HAI-0.6.0-arm64.zip')
      assert.equal(r.asset?.sha256, digest)
      assert.equal(r.asset?.size, payload.length)
      assert.equal(r.release?.tag, 'v0.6.0')
      assert.match(String(r.release?.notes), /图像输出/)
      assert.equal(r.release?.htmlUrl, 'https://github.com/seven7628/hai-harness/releases/tag/v0.6.0')
    },
  )
})

test('checkForUpdate：同版本 / 当前更新 → hasUpdate=false，不选资产', async () => {
  await withServer(
    (_req, res) => {
      res.setHeader('content-type', 'application/json')
      res.end(releaseJson())
    },
    async (base) => {
      const same = await checkForUpdate(envOf({ currentVersion: '0.6.0', apiBase: base }))
      assert.equal(same.ok, true)
      assert.equal(same.hasUpdate, false)
      assert.equal(same.releaseBehind, false)
      assert.equal(same.canInstall, false)
      assert.equal(same.asset, undefined)
      // 仓库 Release 落后于本地版本（0.5.1 > 0.6.0 之外的场景：最新发布 0.2.0）
      const newer = await checkForUpdate(envOf({ currentVersion: '0.9.0', apiBase: base }))
      assert.equal(newer.ok, true)
      assert.equal(newer.hasUpdate, false)
      assert.equal(newer.releaseBehind, true)
    },
  )
})

test('checkForUpdate：dev 构建 / 非 mac arm64 不阻断检查，但 canInstall=false 且说明原因', async () => {
  await withServer(
    (_req, res) => {
      res.setHeader('content-type', 'application/json')
      res.end(releaseJson())
    },
    async (base) => {
      const dev = await checkForUpdate(envOf({ currentVersion: '0.2.0', apiBase: base, packaged: false, appBundlePath: '' }))
      assert.equal(dev.ok, true)
      assert.equal(dev.hasUpdate, true)
      assert.equal(dev.canInstall, false)
      assert.equal(dev.installBlock, 'dev_build')
      assert.match(String(dev.installBlockDetail), /开发构建/)

      const linux = await checkForUpdate(envOf({ currentVersion: '0.2.0', apiBase: base, platform: 'linux' }))
      assert.equal(linux.ok, true)
      assert.equal(linux.canInstall, false)
      assert.equal(linux.installBlock, 'unsupported_platform')
      assert.equal(installBlockFor(envOf()), null)
    },
  )
})

test('checkForUpdate：发布缺 zip → missing_asset（不下载、不瞎装）', async () => {
  await withServer(
    (_req, res) => {
      res.setHeader('content-type', 'application/json')
      res.end(
        releaseJson({
          assets: [{ name: 'HAI-0.6.0-arm64.dmg', size: 10, browser_download_url: 'https://example.com/x.dmg' }],
        }),
      )
    },
    async (base) => {
      const r = await checkForUpdate(envOf({ currentVersion: '0.2.0', apiBase: base }))
      assert.equal(r.ok, true)
      assert.equal(r.hasUpdate, true)
      assert.equal(r.canInstall, false)
      assert.equal(r.installBlock, 'missing_asset')
      assert.equal(r.asset, undefined)
    },
  )
})

test('checkForUpdate：错误分类（404 / 403 / 500 / 网络 / 坏 JSON）', async () => {
  await withServer(
    (req, res) => {
      if (req.url === '/repos/seven7628/hai-harness/releases/latest') {
        res.statusCode = 404
        res.end('{"message":"Not Found"}')
        return
      }
      res.statusCode = 500
      res.end('boom')
    },
    async (base) => {
      const r = await checkForUpdate(envOf({ apiBase: base }))
      assert.equal(r.ok, false)
      assert.equal(r.code, 'no_releases')
    },
  )
  await withServer(
    (req, res) => {
      if (req.url === '/repos/seven7628/hai-harness/releases/latest') {
        res.statusCode = 403
        res.end('{"message":"API rate limit exceeded"}')
        return
      }
      res.statusCode = 500
      res.end('boom')
    },
    async (base) => {
      const r = await checkForUpdate(envOf({ apiBase: base }))
      assert.equal(r.code, 'rate_limited')
    },
  )
  await withServer(
    (_req, res) => {
      res.statusCode = 502
      res.end('bad gateway')
    },
    async (base) => {
      const r = await checkForUpdate(envOf({ apiBase: base }))
      assert.equal(r.code, 'http_error')
    },
  )
  await withServer(
    (_req, res) => {
      res.setHeader('content-type', 'application/json')
      res.end('{not json')
    },
    async (base) => {
      const r = await checkForUpdate(envOf({ apiBase: base }))
      assert.equal(r.code, 'bad_response')
    },
  )
  // 网络不可达（建一个 server 然后立刻关掉，拿到一个没有监听的端口）
  const dead = await new Promise<number>((resolve) => {
    const s = http.createServer()
    s.listen(0, '127.0.0.1', () => {
      const addr = s.address()
      const port = typeof addr === 'object' && addr ? addr.port : 0
      s.close(() => resolve(port))
    })
  })
  const off = await checkForUpdate(envOf({ apiBase: `http://127.0.0.1:${dead}` }))
  assert.equal(off.ok, false)
  assert.equal(off.code, 'network')
})

test('checkForUpdate：网络失败时展开 cause 原因并重试一次', async () => {
  let calls = 0
  const cause = Object.assign(new Error('Connect Timeout Error (attempted address: api.github.com:443)'), {
    code: 'UND_ERR_CONNECT_TIMEOUT',
  })
  const err = Object.assign(new Error('fetch failed'), { cause })
  const r = await checkForUpdate(
    envOf({
      apiBase: 'http://127.0.0.1:1',
      fetchImpl: (async () => {
        calls++
        throw err
      }) as unknown as typeof fetch,
    }),
  )
  assert.equal(r.ok, false)
  assert.equal(r.code, 'network')
  assert.equal(calls, 2, '网络失败应重试一次（共 2 次尝试）')
  assert.ok(r.error?.includes('UND_ERR_CONNECT_TIMEOUT'), r.error)
  assert.ok(r.error?.includes('Connect Timeout Error'), r.error)
})

test('releasesPageUrl：默认仓库 + 可覆盖 repo（检查失败时的兜底发布页）', () => {
  assert.equal(releasesPageUrl(envOf()), 'https://github.com/seven7628/hai-harness/releases')
  assert.equal(releasesPageUrl(envOf({ repo: 'me/fork' })), 'https://github.com/me/fork/releases')
})

// ———————————————————————— 下载 ————————————————————————

test('downloadUpdate：流式下载 + 进度事件 + sha256 校验 + 幂等复用', async () => {
  const payload = crypto.randomBytes(200_000)
  const digest = sha256(payload)
  let hits = 0
  await withServer(
    (_req, res) => {
      hits++
      res.setHeader('content-length', String(payload.length))
      res.end(payload)
    },
    async (base) => {
      const env = envOf({ apiBase: base, now: () => Date.now() })
      const asset = { name: 'HAI-0.6.0-arm64.zip', size: payload.length, url: `${base}/zip`, sha256: digest }
      const events: string[] = []
      const r = await downloadUpdate(env, asset, (p) => events.push(`${p.phase}:${p.pct ?? ''}`))
      assert.equal(r.ok, true, r.error)
      assert.equal(r.path, path.join(updateDir(env), 'HAI-0.6.0-arm64.zip'))
      assert.equal(r.size, payload.length)
      assert.equal(r.sha256, digest)
      assert.equal(fs.readFileSync(r.path!).length, payload.length)
      assert.ok(events.some((e) => e.startsWith('downloading')))
      assert.ok(events.some((e) => e === 'verifying' || e.startsWith('verifying')))
      assert.equal(fs.existsSync(`${r.path}.part`), false)
      const before = hits
      // 第二次：文件已在且校验通过 → 不再请求
      const again = await downloadUpdate(env, asset, () => {})
      assert.equal(again.ok, true)
      assert.equal(hits, before)
      assert.equal(zipPathFor(env, asset), r.path)
    },
  )
})

test('downloadUpdate：校验和不符 / 大小不符 → 失败并清掉半成品', async () => {
  const payload = Buffer.from('real payload')
  await withServer(
    (_req, res) => {
      res.setHeader('content-length', String(payload.length))
      res.end(payload)
    },
    async (base) => {
      const env = envOf({ apiBase: base })
      const bad = { name: 'HAI-0.6.0-arm64.zip', size: payload.length, url: `${base}/zip`, sha256: 'f'.repeat(64) }
      const r = await downloadUpdate(env, bad)
      assert.equal(r.ok, false)
      assert.equal(r.code, 'checksum_mismatch')
      const dest = zipPathFor(env, bad)
      assert.equal(fs.existsSync(dest), false)
      assert.equal(fs.existsSync(`${dest}.part`), false)

      const wrongSize = { name: 'HAI-0.6.1-arm64.zip', size: payload.length + 10, url: `${base}/zip` }
      const r2 = await downloadUpdate(env, wrongSize)
      assert.equal(r2.ok, false)
      assert.equal(r2.code, 'size_mismatch')
      assert.equal(fs.existsSync(zipPathFor(env, wrongSize)), false)
    },
  )
})

test('downloadUpdate：http 明文只允许本机测试基点（apiBase 是 http 时同 host）', async () => {
  const payload = Buffer.from('x')
  await withServer(
    (_req, res) => res.end(payload),
    async (base) => {
      // apiBase 是默认 https → 拒绝 http 下载地址
      const env = envOf({}) // apiBase 默认 https://api.github.com
      const r = await downloadUpdate(env, { name: 'a.zip', size: payload.length, url: `${base}/zip` })
      assert.equal(r.ok, false)
      assert.equal(r.code, 'bad_url')
      // 同样 http 但 apiBase 也是同一 host（本地假服务器）→ 允许
      const okEnv = envOf({ apiBase: base })
      const r2 = await downloadUpdate(okEnv, { name: 'b.zip', size: payload.length, url: `${base}/zip` })
      assert.equal(r2.ok, true, r2.error)
    },
  )
})

// ———————————————————————— 安装 ————————————————————————

test('buildInstallScript：等旧进程退出 → 换包 → 去 quarantine → 清理更新包 → 重新打开', () => {
  const target = "/Applications/HAI's App.app"
  const newApp = '/tmp/upd/extract-1/HAI.app'
  const s = buildInstallScript({
    pid: 4321,
    targetBundle: target,
    newApp,
    logPath: '/tmp/upd/install.log',
    extractDir: '/tmp/upd/extract-1',
    zipPath: '/tmp/upd/HAI-0.6.0-arm64.zip',
  })
  assert.match(s, /^#!\/bin\/sh/)
  assert.match(s, /exec >>'\/tmp\/upd\/install\.log' 2>&1/)
  assert.match(s, /while kill -0 4321 2>\/dev\/null; do/)
  assert.match(s, /rm -rf '\/Applications\/HAI'\\''s App\.app'/)
  assert.match(s, /mv '\/tmp\/upd\/extract-1\/HAI\.app' '\/Applications\/HAI'\\''s App\.app'/)
  assert.match(s, /xattr -dr com\.apple\.quarantine/)
  assert.match(s, /rm -rf '\/tmp\/upd\/extract-1'/)
  assert.match(s, /rm -f '\/tmp\/upd\/HAI-0\.6\.0-arm64\.zip'/)
  // 清理必须在 mv 之后（换包失败不能丢更新包）；open 之前/之后都行，这里固定在 open 前
  assert.ok(s.indexOf("rm -f '/tmp/upd/HAI-0.6.0-arm64.zip'") > s.indexOf("mv '/tmp/upd/extract-1/HAI.app'"))
  assert.ok(s.indexOf("rm -rf '/tmp/upd/extract-1'") > s.indexOf("mv '/tmp/upd/extract-1/HAI.app'"))
  assert.match(s, /open '\/Applications\/HAI'\\''s App\.app'/)
  assert.equal(shQuote("a b'c"), "'a b'\\''c'")
})

test('prepareInstall：解压 → 校验版本 → 写可执行脚本（ditto/plutil 用假 run 驱动）', async () => {
  const userDataDir = tmpDir('hai-upd-')
  const bundleParent = tmpDir('hai-apps-')
  const target = path.join(bundleParent, 'HAI.app')
  fs.mkdirSync(path.join(target, 'Contents'), { recursive: true })
  const envBase = envOf({ userDataDir, appBundlePath: target })
  const zip = path.join(updateDir(envBase), 'HAI-0.6.0-arm64.zip')
  fs.mkdirSync(path.dirname(zip), { recursive: true })
  fs.writeFileSync(zip, 'fake zip')

  const calls: string[][] = []
  const run: RunCmd = async (cmd, args) => {
    calls.push([cmd, ...args])
    if (cmd.endsWith('ditto')) {
      const extractDir = args[args.length - 1]
      const app = path.join(extractDir, 'HAI.app', 'Contents')
      fs.mkdirSync(app, { recursive: true })
      fs.writeFileSync(path.join(app, 'Info.plist'), '<plist><dict><key>CFBundleShortVersionString</key><string>0.6.0</string></dict></plist>')
      return { code: 0, stdout: '', stderr: '' }
    }
    if (cmd.endsWith('plutil')) {
      return { code: 0, stdout: '0.6.0\n', stderr: '' }
    }
    return { code: 0, stdout: '', stderr: '' }
  }
  const env = { ...envBase, run }
  const phases: string[] = []
  const r = await prepareInstall(env, {
    zipPath: zip,
    version: '0.6.0',
    onProgress: (p) => phases.push(p.phase),
  })
  assert.equal(r.ok, true, r.error)
  assert.equal(r.targetBundle, target)
  assert.match(String(r.newAppPath), /extract-\d+\/HAI\.app$/)
  assert.ok(r.scriptPath && fs.existsSync(r.scriptPath))
  assert.equal(fs.statSync(r.scriptPath!).mode & 0o111, 0o111)
  const script = fs.readFileSync(r.scriptPath!, 'utf8')
  assert.match(script, /mv '.*HAI\.app' '.*HAI\.app'/)
  // 安装脚本要清掉下载的 zip 与解压目录
  assert.match(script, new RegExp(`rm -f '${zip.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}'`))
  assert.match(script, /rm -rf '.*extract-\d+'/)
  assert.deepEqual(phases, ['extracting', 'installing'])
  assert.ok(calls.some((c) => c[0].endsWith('ditto')))
  assert.ok(calls.some((c) => c[0].endsWith('plutil')))

  // 版本不符 → 拒绝安装（旧包/错包的防线下沉在解压之后）
  const runWrong: RunCmd = async (cmd, args) => {
    if (cmd.endsWith('ditto')) {
      const extractDir = args[args.length - 1]
      const app = path.join(extractDir, 'HAI.app', 'Contents')
      fs.mkdirSync(app, { recursive: true })
      fs.writeFileSync(path.join(app, 'Info.plist'), 'x')
      return { code: 0, stdout: '', stderr: '' }
    }
    if (cmd.endsWith('plutil')) return { code: 0, stdout: '0.5.9\n', stderr: '' }
    return { code: 0, stdout: '', stderr: '' }
  }
  const wrong = await prepareInstall({ ...env, run: runWrong }, { zipPath: zip, version: '0.6.0' })
  assert.equal(wrong.ok, false)
  assert.equal(wrong.code, 'artifact_version_mismatch')
})

test('prepareInstall：dev 构建 / 非 mac / 没下载 / 没有写权限 都给出可读原因', async () => {
  const env = envOf()
  const z = path.join(updateDir(env), 'HAI-0.6.0-arm64.zip')
  fs.mkdirSync(path.dirname(z), { recursive: true })
  fs.writeFileSync(z, 'zip')
  const dev = await prepareInstall({ ...env, appBundlePath: '' }, { zipPath: z, version: '0.6.0' })
  assert.equal(dev.code, 'dev_build')
  const lin = await prepareInstall({ ...env, platform: 'linux' }, { zipPath: z, version: '0.6.0' })
  assert.equal(lin.code, 'unsupported_platform')
  const missing = await prepareInstall(env, { zipPath: path.join(updateDir(env), 'nope.zip'), version: '0.6.0' })
  assert.equal(missing.code, 'not_downloaded')

  // 只读的父目录（/Applications 被锁的情况）
  const ro = tmpDir('hai-ro-')
  fs.chmodSync(ro, 0o555)
  try {
    const run: RunCmd = async (cmd, args) => {
      if (cmd.endsWith('ditto')) {
        const extractDir = args[args.length - 1]
        const app = path.join(extractDir, 'HAI.app', 'Contents')
        fs.mkdirSync(app, { recursive: true })
        fs.writeFileSync(path.join(app, 'Info.plist'), 'x')
        return { code: 0, stdout: '', stderr: '' }
      }
      if (cmd.endsWith('plutil')) return { code: 0, stdout: '0.6.0\n', stderr: '' }
      return { code: 0, stdout: '', stderr: '' }
    }
    const r = await prepareInstall(
      { ...env, appBundlePath: path.join(ro, 'HAI.app'), run },
      { zipPath: z, version: '0.6.0' },
    )
    assert.equal(r.ok, false)
    assert.equal(r.code, 'install_not_writable')
    assert.match(String(r.error), /没有写入/)
  } finally {
    fs.chmodSync(ro, 0o755)
  }
})

test('startInstall：脱离父进程启动 /bin/sh <script>', () => {
  let seen: { cmd: string; args: string[]; opts: unknown; unrefed: boolean } | null = null
  const spawnImpl = ((cmd: string, args: string[], opts: unknown) => {
    seen = { cmd, args, opts, unrefed: false }
    return {
      unref: () => {
        if (seen) seen.unrefed = true
      },
    }
  }) as unknown as UpdateEnv['spawnImpl']
  const r = startInstall({ ...envOf(), spawnImpl }, '/tmp/install.sh')
  assert.equal(r.ok, true)
  assert.ok(seen)
  const s = seen as unknown as { cmd: string; args: string[]; opts: { detached?: boolean; stdio?: string }; unrefed: boolean }
  assert.equal(s.cmd, '/bin/sh')
  assert.deepEqual(s.args, ['/tmp/install.sh'])
  assert.equal(s.opts.detached, true)
  assert.equal(s.unrefed, true)
})

test('cleanupStale：清旧 zip / 解压目录 / 脚本，保留当前包', () => {
  const env = envOf()
  const dir = updateDir(env)
  fs.mkdirSync(path.join(dir, 'extract-1'), { recursive: true })
  fs.writeFileSync(path.join(dir, 'extract-1', 'a'), 'x')
  fs.writeFileSync(path.join(dir, 'install-1.sh'), 'x')
  fs.writeFileSync(path.join(dir, 'install-1.log'), 'x')
  fs.writeFileSync(path.join(dir, 'HAI-0.5.9-arm64.zip'), 'old')
  fs.writeFileSync(path.join(dir, 'HAI-0.6.0-arm64.zip'), 'new')
  fs.writeFileSync(path.join(dir, 'HAI-0.6.0-arm64.zip.part'), 'part')
  cleanupStale(env, path.join(dir, 'HAI-0.6.0-arm64.zip'))
  assert.deepEqual(fs.readdirSync(dir), ['HAI-0.6.0-arm64.zip'])
})

test('readBundleVersion 走真实 plutil（仅 macOS）', async (t) => {
  if (process.platform !== 'darwin') {
    t.skip('plutil 只在 macOS 存在')
    return
  }
  const dir = tmpDir('hai-plist-')
  const app = path.join(dir, 'HAI.app')
  fs.mkdirSync(path.join(app, 'Contents'), { recursive: true })
  fs.writeFileSync(
    path.join(app, 'Contents', 'Info.plist'),
    '<?xml version="1.0" encoding="UTF-8"?>\n<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">\n'
      + '<plist version="1.0"><dict><key>CFBundleShortVersionString</key><string>0.6.0</string></dict></plist>\n',
  )
  const v = await readBundleVersion(envOf(), app)
  assert.equal(v, '0.6.0')
})

test('prepareInstall 走真实 ditto 解压（仅 macOS）', async (t) => {
  if (process.platform !== 'darwin') {
    t.skip('ditto 只在 macOS 存在')
    return
  }
  const work = tmpDir('hai-ditto-')
  const bundleParent = tmpDir('hai-apps-')
  const target = path.join(bundleParent, 'HAI.app')
  fs.mkdirSync(path.join(target, 'Contents'), { recursive: true })
  // 造一个带「HAI.app/Contents/Info.plist」的真 zip（ditto -c -k 打包内容物的上一层）
  const srcApp = path.join(work, 'HAI.app')
  fs.mkdirSync(path.join(srcApp, 'Contents'), { recursive: true })
  fs.writeFileSync(
    path.join(srcApp, 'Contents', 'Info.plist'),
    '<?xml version="1.0" encoding="UTF-8"?>\n<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">\n'
      + '<plist version="1.0"><dict><key>CFBundleShortVersionString</key><string>0.6.0</string></dict></plist>\n',
  )
  const env = envOf({ userDataDir: tmpDir('hai-upd-'), appBundlePath: target })
  const zip = path.join(updateDir(env), 'HAI-0.6.0-arm64.zip')
  fs.mkdirSync(path.dirname(zip), { recursive: true })
  await new Promise<void>((resolve, reject) => {
    import('node:child_process').then(({ execFile }) => {
      execFile('/usr/bin/ditto', ['-c', '-k', work, zip], (err) => (err ? reject(err) : resolve()))
    })
  })
  const r = await prepareInstall(env, { zipPath: zip, version: '0.6.0' })
  assert.equal(r.ok, true, r.error)
  assert.match(String(r.newAppPath), /HAI\.app$/)
})
