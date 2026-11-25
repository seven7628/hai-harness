#!/usr/bin/env electron
// artifact_snapshot_e2e.cjs — 整页快照服务的原生 e2e（真 Electron，真 CDP 截图，不起 bridge）。
//
// 为什么必须有一条真的：这个模块的全部风险都在「Electron 真的怎么出图」上 —— 隐藏窗口有没有
// 合成首帧、`Page.captureScreenshot` + `captureBeyondViewport` 出来的像素到底有多高、
// `Emulation.setDeviceMetricsOverride` 有没有把 devicePixelRatio 钉住（Retina 上不钉的话
// 393 宽的页会截出 786 宽）。纯 Node 单测只能证明"算得对"，证明不了"截得对"。
//
// 覆盖（每条都对应一个"实现错了就静默退化"的点）：
//   1. 整页尺寸：393 宽的 5000px 页 → 输出 393×5000（**不是** 393×852 的首屏）；
//      并且底部的品红标记真的出现在最后一行像素里（真的截到了下半页，不是拉长了一张首屏）；
//   2. 落盘位置：<root>/<id>/v<N>/snapshots/<hash>-393x5000@1.webp（root = 全局产物库），
//      字节头与 mime 一致；源码入口在 <root>/<slug>/index.html；
//   3. 缓存：第二次 cached:true、同一路径、不新增文件；force 重拍后 cached:false；
//   4. dpr 2：输出 786×10000（2 倍像素，不是 2 倍视口）；
//   5. 超长页：40000px → 长边 16384、宽高比不变、scaled:true、**不裁切**；
//   6. 请求校验：version 0 / entry .. / 视口超范围 / capture=viewport 各自的错误码；
//   7. 批量：3 项（含一项重复）→ 3 条结果、顺序一致、重复项共用同一张图；
//   8. prune：只删本服务写的文件。
//
// 用法（先构建主进程）：
//   cd desktop/app && npm run build:electron && npx electron e2e/native/artifact_snapshot_e2e.cjs
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（没有 dist-electron）。
const { app, BrowserWindow } = require('electron')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const art = require('./_artifacts_root.cjs')

const APP = path.resolve(__dirname, '..', '..')
const MODULE = path.join(APP, 'dist-electron', 'artifact-snapshot.js')

// 每条快照都会建一个隐藏窗口并在 finally 里销毁它。桌面应用的 main.ts 在 macOS 上本来就
// 不因「最后一个窗口关闭」退出，但这条脚本要在三平台都能跑：不拦一下，第一次采集结束
// （窗口销毁）就会触发 Electron 的默认行为 —— 整个进程 quit，脚本静默"成功"退出 0。
app.on('window-all-closed', () => { /* 采集用的一次性窗口，不许把 e2e 进程带走 */ })

// 这条 e2e 不起 bridge，所以它必须自己把「全局产物库根」按住：服务读的是
// `$HOME/.go-code/artifacts`（或 HAI_ARTIFACTS_DIR），不设 HOME 就会往用户真实的
// `~/.go-code/artifacts` 里写测试快照 —— 既是污染，也会让断言命中上一轮留下的文件。
const DATA_DIR = fs.mkdtempSync(path.join(os.tmpdir(), 'snap-e2e-data-'))
process.env.HOME = DATA_DIR
process.env.HAI_DATA_DIR = DATA_DIR
const USERDATA = fs.mkdtempSync(path.join(os.tmpdir(), 'snap-e2e-userdata-'))
app.setPath('userData', USERDATA)
try {
  // Electron 的 home 来自 OS，而不是 process.env；两条都按住才是同一个根。
  app.setPath('home', DATA_DIR)
} catch { /* 老 Electron 不允许改 home：process.env.HOME 已经换了 */ }

const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}

/** 造一个「首屏一色、底部另一色」的长页：底部颜色是"真的截到了下半页"的判据。 */
function longPage(px) {
  return `<!doctype html><html><head><meta charset="utf-8"><style>
html,body{margin:0;padding:0;background:#ffffff}
.band{height:400px;background:linear-gradient(180deg,#1d4ed8,#93c5fd)}
.tail{height:${px}px;background:#ffffff;position:relative}
.mark{position:absolute;left:0;right:0;bottom:0;height:40px;background:#ff00ff}
</style></head><body>
<div class="band">top</div><div class="tail"><div class="mark"></div></div>
</body></html>`
}

/** 造一份源码 + 一个版本库条目（源码在 <root>/<slug>/，manifest 在 <root>/<id>/v<N>/）。 */
function seed(root, artifactId, version, entry, html) {
  const entryAbs = art.sourcePath(root, entry)
  fs.mkdirSync(path.dirname(entryAbs), { recursive: true })
  fs.writeFileSync(entryAbs, html)
  const dir = art.versionDir(root, artifactId, version)
  fs.mkdirSync(dir, { recursive: true })
  fs.writeFileSync(art.manifestPath(root, artifactId, version), JSON.stringify({
    artifact_id: artifactId, version, version_id: 'e2e', entry, files: { [entry]: 'deadbeef' }, total_bytes: html.length, kind: 'snapshot',
  }))
  return entryAbs
}

/**
 * 用渲染进程的 canvas 解 WebP 并采样首行/末行的颜色。
 *
 * 为什么不用 nativeImage：主进程的 nativeImage 在 macOS 上**不解 webp**
 * （createFromPath 回空图），而快照首选格式就是 webp。canvas 走的是 Chromium 的图片解码，
 * 与 `<img>` 在画布上的显示路径完全一致 —— 这才是"用户真的看到整页"的证据。
 */
async function samplePixels(file) {
  const dataUrl = fs.readFileSync(file).toString('base64')
  const mime = file.endsWith('.webp') ? 'image/webp' : file.endsWith('.png') ? 'image/png' : 'image/jpeg'
  const win = new BrowserWindow({ show: false, webPreferences: { sandbox: true, contextIsolation: true } })
  try {
    await win.loadURL('about:blank')
    return await win.webContents.executeJavaScript(`(async () => {
      const img = new Image()
      img.src = 'data:${mime};base64,' + ${JSON.stringify(dataUrl)}
      await img.decode()
      const c = document.createElement('canvas')
      c.width = img.naturalWidth
      c.height = img.naturalHeight
      const ctx = c.getContext('2d')
      ctx.drawImage(img, 0, 0)
      const at = (y) => Array.from(ctx.getImageData(Math.floor(c.width / 2), y, 1, 1).data)
      return { width: c.width, height: c.height, top: at(4), bottom: at(c.height - 3) }
    })()`)
  } finally {
    if (!win.isDestroyed()) win.destroy()
  }
}

function isMagenta(rgba) {
  return Array.isArray(rgba) && rgba[0] > 200 && rgba[1] < 60 && rgba[2] > 200
}

function isBlueish(rgba) {
  return Array.isArray(rgba) && rgba[2] > rgba[0] && rgba[3] > 200
}

app.whenReady().then(async () => {
  if (!fs.existsSync(MODULE)) {
    console.error(`前置不满足：${MODULE} 不存在（先 npm run build:electron）`)
    app.exit(2)
    return
  }
  const snap = require(MODULE)
  // 工作区仍然要传（bridge 用它记 provenance），但产物库/源码树只认全局根。
  const ws = fs.mkdtempSync(path.join(os.tmpdir(), 'snap-e2e-'))
  const ROOT = art.root()
  const ID = 'art_0123456789abcdef'
  const ENTRY = 'landing/index.html'
  check('全局库根在临时 HOME 下', ROOT.startsWith(DATA_DIR + path.sep), `${ROOT} vs ${DATA_DIR}`)

  try {
    // —— 1/2. 整页 + 落盘 ——
    console.log('\n[1] 整页尺寸与落盘')
    seed(ROOT, ID, 1, ENTRY, longPage(4600)) // 400 + 4600 = 5000
    const base = { workspace: ws, artifactId: ID, version: 1, entry: ENTRY, viewport: { w: 393, h: 852 } }
    const first = await snap.captureSnapshot(base)
    if (!first.ok) {
      check('captureSnapshot 成功', false, `${first.code}: ${first.message}`)
    } else {
      check('captureSnapshot 成功', true)
      check('宽度 = viewport.w（393）', first.width === 393, `实际 ${first.width}`)
      check('高度 = documentHeight（5000，不是视口 852）', first.height === 5000, `实际 ${first.height}`)
      check('documentHeight 回执 = 5000', first.documentHeight === 5000, `实际 ${first.documentHeight}`)
      check('scale = 1、scaled = false', first.scale === 1 && first.scaled === false, `${first.scale}/${first.scaled}`)
      check('mime 是 webp（优先格式）', first.mime === 'image/webp', first.mime)
      check('cached = false（首次）', first.cached === false)
      check('路径在 <root>/<id>/v1/snapshots 下',
        first.path.startsWith(art.snapshotsDir(ROOT, ID, 1) + path.sep), first.path)
      check('路径不在工作区里', !first.path.startsWith(ws + path.sep), first.path)
      check('文件名是 <hash>-393x5000@1.<ext>', /[0-9a-f]{16}-393x5000@1\.(webp|png|jpg)$/.test(path.basename(first.path)), path.basename(first.path))
      const bytes = fs.readFileSync(first.path)
      check('磁盘字节数 = 回执 bytes', bytes.length === first.bytes, `${bytes.length} vs ${first.bytes}`)
      check('字节头是 webp', bytes.slice(0, 4).toString('ascii') === 'RIFF' && bytes.slice(8, 12).toString('ascii') === 'WEBP')
      check('小图带 dataUrl（≤1.2MB）', typeof first.dataUrl === 'string' && first.dataUrl.startsWith('data:image/webp;base64,'))
      const pixels = await samplePixels(first.path)
      check('解码出的像素尺寸 = 回执宽高', pixels.width === first.width && pixels.height === first.height, `${pixels.width}×${pixels.height}`)
      check('最后一行是页面底部的品红标记（真的截到了整页下半页）', isMagenta(pixels.bottom), JSON.stringify(pixels.bottom))
      check('首屏仍然是首屏（蓝渐变）', isBlueish(pixels.top), JSON.stringify(pixels.top))

      // —— 3. 缓存 ——
      console.log('\n[2] 缓存命中与 force 重拍')
      const before = fs.readdirSync(path.dirname(first.path)).length
      const second = await snap.captureSnapshot(base)
      check('第二次 ok', second.ok === true)
      if (second.ok) {
        check('cached = true', second.cached === true)
        check('同一路径', second.path === first.path)
        check('不新增文件', fs.readdirSync(path.dirname(first.path)).length === before)
      }
      const index = JSON.parse(fs.readFileSync(path.join(path.dirname(first.path), 'index.json'), 'utf8'))
      const hits = Object.values(index.entries)[0]
      check('索引记录 hits ≥ 1（LRU 有数据）', hits && hits.hits >= 1, JSON.stringify(hits))
      const forced = await snap.captureSnapshot(base, undefined, { force: true })
      check('force 后 cached = false', forced.ok === true && forced.cached === false)

      // —— 4. dpr 2 ——
      console.log('\n[3] dpr 2 = 2 倍像素')
      const hidpi = await snap.captureSnapshot({ ...base, viewport: { w: 393, h: 852, dpr: 2 } })
      check('dpr 2 ok', hidpi.ok === true, hidpi.ok ? '' : `${hidpi.code}: ${hidpi.message}`)
      if (hidpi.ok) {
        check('dpr 2 输出 786×10000', hidpi.width === 786 && hidpi.height === 10000, `${hidpi.width}×${hidpi.height}`)
        check('dpr 2 的 scale = 2', hidpi.scale === 2)
      }
    }

    // —— 4.5 在途去重（同一个 key 的并发请求只该截一次） ——
    console.log('\n[3.5] 在途去重（scheme 换键 + 并发同 key 共享一次采集）')
    const darkReq = { ...base, scheme: 'dark' }
    const [d1, d2] = await Promise.all([snap.captureSnapshot(darkReq), snap.captureSnapshot(darkReq)])
    check('并发同 key 都成功', d1.ok === true && d2.ok === true, d1.ok ? '' : `${d1.code}: ${d1.message}`)
    if (d1.ok && d2.ok) {
      check('同一个落盘路径', d1.path === d2.path, `${d1.path} vs ${d2.path}`)
      check('共享同一个结果对象（证明只真的截了一次）', d1 === d2)
      check('scheme=dark 与 light 是两个键（各自一张图）', d1.path !== (first && first.path))
    }

    // —— 5. 超长页 ——
    console.log('\n[4] 超长页：长边封顶 16320（16384 会撞 GPU 纹理上限截出空图），宽高比不变，不裁切')
    seed(ROOT, ID, 2, ENTRY, longPage(39600)) // 40000
    const long = await snap.captureSnapshot({ ...base, version: 2 })
    check('超长页 ok', long.ok === true, long.ok ? '' : `${long.code}: ${long.message}`)
    if (long.ok) {
      check('documentHeight = 40000', long.documentHeight === 40000, String(long.documentHeight))
      check('scaled = true、scale < 1', long.scaled === true && long.scale < 1, `${long.scaled}/${long.scale}`)
      // 规格上限 16384，实际封顶 16320：等于 16384 时 Chromium 回空图（见模块内注释）。
      check('高 = 安全长边 16320（整页等比缩，不是被截断的文档）', long.height === 16320, String(long.height))
      check('宽高比保持（宽 ≈ 393/40000 × 高）', Math.abs(long.width - Math.round((393 / 40000) * long.height)) <= 1, `${long.width}×${long.height}`)
      check('输出仍覆盖整页（比例与文档一致）', Math.abs(long.width / long.height - 393 / 40000) < 0.001)
    }

    // —— 6. 校验 ——
    console.log('\n[5] 请求校验')
    const cases = [
      ['version 0', { ...base, version: 0 }, 'BAD_REQUEST'],
      ['entry ..', { ...base, entry: '../evil.html' }, 'ENTRY_OUTSIDE'],
      ['entry 不在这一版', { ...base, entry: 'other/index.html' }, 'ENTRY_MISSING'],
      ['视口过窄', { ...base, viewport: { w: 100, h: 852 } }, 'VIEWPORT_UNSUPPORTED'],
      ['capture=viewport', { ...base, viewport: { w: 393, h: 852, capture: 'viewport' } }, 'UNSUPPORTED'],
    ]
    for (const [label, request, code] of cases) {
      const r = await snap.captureSnapshot(request)
      check(`${label} → ${code}`, r.ok === false && r.code === code, r.ok ? '意外成功' : `${r.code}`)
    }

    // —— 7. 批量 ——
    console.log('\n[6] 批量（顺序 + 去重 + 逐项错误）')
    const batch = await snap.captureSnapshotBatch({
      workspace: ws,
      requests: [
        { artifactId: ID, version: 1, entry: ENTRY, viewport: { w: 393, h: 852 } },
        { artifactId: ID, version: 1, entry: ENTRY, viewport: { w: 393, h: 852, dpr: 1, fit: 'fit' } },
        { artifactId: ID, version: 1, entry: 'missing/index.html', viewport: { w: 393, h: 852 } },
      ],
    })
    check('批量 ok', batch.ok === true, batch.ok ? '' : batch.message)
    if (batch.ok) {
      check('结果条数 = 请求条数', batch.results.length === 3)
      check('第 1 项成功且命中缓存', batch.results[0].ok === true && batch.results[0].cached === true)
      check('第 2 项（fit 不同 = 新键）成功', batch.results[1].ok === true,
        batch.results[1].ok ? '' : `${batch.results[1].code}: ${batch.results[1].message}`)
      check('第 3 项逐项失败（ENTRY_MISSING）', batch.results[2].ok === false && batch.results[2].code === 'ENTRY_MISSING')
    }
    const tooMany = await snap.captureSnapshotBatch({ workspace: ws, requests: new Array(25).fill(base) })
    check('批量 > 24 项被拒', tooMany.ok === false && tooMany.code === 'BAD_REQUEST')

    // —— 8. prune ——
    console.log('\n[7] prune 只删本服务写的文件')
    const snapDir = art.snapshotsDir(ROOT, ID, 1)
    const foreign = path.join(snapDir, 'notes.txt')
    fs.writeFileSync(foreign, 'keep me')
    const pruned = await snap.pruneSnapshots(ROOT, 1, { keepKeys: [] })
    check('prune ok', pruned.ok === true, pruned.ok ? '' : pruned.message)
    if (pruned.ok) {
      check('确实删了快照', pruned.removed >= 1, String(pruned.removed))
      check('非本服务文件还在', fs.existsSync(foreign))
      const left = fs.readdirSync(snapDir).filter((n) => snap.isSnapshotFileName(n))
      check('快照文件已清空', left.length === 0, left.join(','))
    }
  } catch (e) {
    fails.push('uncaught')
    console.error('  ❌ 未捕获异常：', e && e.stack ? e.stack : e)
  } finally {
    fs.rmSync(ws, { recursive: true, force: true })
    fs.rmSync(USERDATA, { recursive: true, force: true })
  }

  console.log('')
  if (fails.length) {
    console.log(`FAIL（${fails.length} 条）：\n  - ${fails.join('\n  - ')}`)
    app.exit(1)
  } else {
    console.log('PASS：整页快照服务全部断言通过')
    app.exit(0)
  }
}).catch((e) => {
  console.error('FAIL', e && e.stack ? e.stack : e)
  app.exit(1)
})
