'use strict'

// 全局产物库的路径口径 —— e2e/native 里**唯一**允许拼产物库路径的地方。
//
// Phase 2 之后，产物库只有一个：`$HAI_ARTIFACTS_DIR` 或 `$HOME/.go-code/artifacts`。
// 源码在 `<root>/<slug>/...`、entry 是 `<slug>/...`（**没有** `artifacts/` 前缀），
// 版本库同根（`<root>/<id>/v<N>/…`、`<root>/blobs/…`、`<root>/exports/…`）。
//
// 工作区（`<ws>`）在产物这条链上只剩"来源"这一个身份：它不再有 `artifacts/`，也不再有
// `.artifacts/`。所以本模块刻意**不接受** workspace 参数 —— 想让测试去读工作区里的产物库，
// 在这里拼不出来才是最好的防护。
//
// 用法（在 e2e 把 process.env.HOME 指到临时数据根**之后**调用）：
//
//	const art = require('./_artifacts_root.cjs')
//	art.root()                         // <dataDir>/.go-code/artifacts
//	art.entryOf('e2e')                 // 'e2e/index.html'
//	art.sourcePath(root, 'e2e/index.html')
//	art.versionDir(root, id, 1)        // <root>/<id>/v1
//	art.readManifest(root, id, 1)      // v1/manifest.json
//	art.readBoardLatest(root, id, entry)

const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const APP_DIR = '.go-code'
const LIB_DIR = 'artifacts'
const META_FILE = 'meta.json'
const MANIFEST_FILE = 'manifest.json'
const BLOBS_DIR = 'blobs'
const EXPORTS_DIR = 'exports'

/** 数据根：e2e 每个进程都会把 HOME/HAI_DATA_DIR 指到临时目录。 */
function dataDir() {
  return process.env.HAI_DATA_DIR || process.env.HOME || os.homedir()
}

/**
 * 全局库根：`HAI_ARTIFACTS_DIR` 优先（与 Go 侧 artifacts.DefaultGlobalRoot 同一口径），
 * 否则 `<dataDir>/.go-code/artifacts`。
 */
function root(explicit) {
  const env = String(process.env.HAI_ARTIFACTS_DIR || '').trim()
  if (env) return path.resolve(env)
  return path.join(explicit || dataDir(), APP_DIR, LIB_DIR)
}

/** entry：`<slug>/<file>`（全局根相对 posix，没有 `artifacts/` 前缀）。 */
function entryOf(slug, file = 'index.html') {
  return `${slug}/${file}`
}

/** 源码树里的一个文件：`<root>/<entry>`。 */
function sourcePath(libRoot, entry) {
  return path.join(libRoot, ...String(entry).split('/'))
}

/** 产物目录：`<root>/<id>`。 */
function artifactDir(libRoot, id) {
  return path.join(libRoot, String(id))
}

/** 某版本的目录：`<root>/<id>/v<N>`。 */
function versionDir(libRoot, id, version) {
  return path.join(artifactDir(libRoot, id), `v${version}`)
}

/** 某版本的 manifest 路径。 */
function manifestPath(libRoot, id, version) {
  return path.join(versionDir(libRoot, id, version), MANIFEST_FILE)
}

/** 产物的 meta.json 路径（latest / ws_key / entry 都在这里）。 */
function metaPath(libRoot, id) {
  return path.join(artifactDir(libRoot, id), META_FILE)
}

/** blob 路径：`<root>/blobs/<hash[:2]>/<hash>`。 */
function blobPath(libRoot, hash) {
  return path.join(libRoot, BLOBS_DIR, String(hash).slice(0, 2), String(hash))
}

/** 导出落点：`<root>/exports`（不再在工作区的 `.artifacts/exports` 下）。 */
function exportsDir(libRoot) {
  return path.join(libRoot, EXPORTS_DIR)
}

/** 写锁文件：`<root>/LOCK`（库级，不再是 `<ws>/.artifacts/LOCK`）。 */
function lockPath(libRoot) {
  return path.join(libRoot, 'LOCK')
}

/** 快照目录：`<root>/<id>/v<N>/snapshots`。 */
function snapshotsDir(libRoot, id, version) {
  return path.join(versionDir(libRoot, id, version), 'snapshots')
}

function readJSON(p) {
  return JSON.parse(fs.readFileSync(p, 'utf8'))
}

/** meta.json（不存在返回 null：e2e 的等待循环靠它判断"版本库还没写出来"）。 */
function readMeta(libRoot, id) {
  try {
    return readJSON(metaPath(libRoot, id))
  } catch {
    return null
  }
}

/** 某版本的 manifest.json（不存在返回 null）。 */
function readManifest(libRoot, id, version) {
  try {
    return readJSON(manifestPath(libRoot, id, version))
  } catch {
    return null
  }
}

/** 版本库最新版号（读不到返回 0）。 */
function latestVersion(libRoot, id) {
  const meta = readMeta(libRoot, id)
  return meta && Number.isFinite(meta.latest) ? meta.latest : 0
}

/**
 * 按 board_get 的**同一读序**读回一份文档：meta.latest → v<N>/manifest.json 的 files 表
 * → blobs/<hash>。刻意不实现"再猜一个目录"的兜底：读错了要红在有问题的断言上。
 */
function readEntryAt(libRoot, id, version, entry) {
  const manifest = readManifest(libRoot, id, version)
  if (!manifest) return null
  const hash = manifest.files && manifest.files[entry]
  if (!hash) return null
  return fs.readFileSync(blobPath(libRoot, hash))
}

/** 读某个 entry 的最新版内容（字符串）；读不到返回 null。 */
function readEntryLatest(libRoot, id, entry) {
  const latest = latestVersion(libRoot, id)
  if (!latest) return null
  const raw = readEntryAt(libRoot, id, latest, entry)
  return raw ? raw.toString('utf8') : null
}

/** 文档类入口的便捷封装：readBoardLatest(root, id, 'board-demo/board.json')。 */
function readBoardLatest(libRoot, id, entry) {
  const raw = readEntryLatest(libRoot, id, entry)
  if (!raw) return null
  try {
    return JSON.parse(raw)
  } catch {
    return null
  }
}

/** 某个 entry 的最新版号（在 manifest 的 files 表里出现遥版本号；找不到返回 0）。 */
function entryVersion(libRoot, id, entry) {
  const latest = latestVersion(libRoot, id)
  for (let v = latest; v >= 1; v -= 1) {
    const manifest = readManifest(libRoot, id, v)
    if (manifest && manifest.files && manifest.files[entry]) return v
  }
  return 0
}

/** 库根下的目录清单（失败现场 dump 用）。 */
function listRoot(libRoot) {
  try {
    return fs.readdirSync(libRoot).sort()
  } catch {
    return []
  }
}

/** 断言用的一句话描述：失败现场要能看出"看的是哪个根"。 */
function describe(libRoot) {
  return `${libRoot} (${listRoot(libRoot).join(', ') || '空'})`
}

module.exports = {
  APP_DIR,
  LIB_DIR,
  dataDir,
  root,
  entryOf,
  sourcePath,
  artifactDir,
  versionDir,
  manifestPath,
  metaPath,
  blobPath,
  exportsDir,
  lockPath,
  snapshotsDir,
  readMeta,
  readManifest,
  latestVersion,
  readEntryAt,
  readEntryLatest,
  readBoardLatest,
  entryVersion,
  listRoot,
  describe,
}
