#!/usr/bin/env node
// 取 pinned 的 open-artifact runtime 到 resources/open-artifact（P0-02）。
//
// 为什么需要它：runtime 是 61 MB 的构建产物，绝不入 git；但它必须**可复现** ——
// 同一份 lock 必须解出同一份文件，否则「本机能跑、CI 不能跑」又是一个漂移黑洞。
// 所以 sha256 + bytes 写在 open-artifact.lock.json 里，脚本只认这两个数：
// 不匹配就非 0 退出（消息带期望/实际 sha），绝不「先用着」。
//
// 流程
//   1. resources/open-artifact 已存在、package.json 版本 + stamp 的 sha256 与 lock
//      一致、且关键文件齐全 → 跳过（离线可用）。--force 强制重解。
//   2. 取 tarball：OPEN_ARTIFACT_TARBALL（本地文件）→ 缓存 → 下载 → npm pack 兜底。
//   3. sha256/bytes 校验 → 解包（staging 目录 + rename，不留半成品）→ 写 stamp。
//   4. 把 runtime 的 LICENSE/NOTICE 复制到 resources/LICENSE.open-artifact /
//      NOTICE.open-artifact（随包署名的两个文件**入库**，其余 runtime 不入库）。
//
// 用法
//   npm run fetch:open-artifact             # 缺则取；已是最新则秒过
//   npm run fetch:open-artifact -- --force  # 强制重解（怀疑目录被改过时）
//   npm run fetch:open-artifact -- --check  # 只校验不下载（CI 预检 / 排查）
//   OPEN_ARTIFACT_TARBALL=/tmp/cli-0.17.0.tgz npm run fetch:open-artifact  # 离线
//   OPEN_ARTIFACT_SKIP_FETCH=1 npm run build                                # 明确跳过
import { createHash } from 'node:crypto'
import { spawnSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const APP_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const LOCK_PATH = path.join(APP_DIR, 'open-artifact.lock.json')
const RESOURCES_DIR = path.join(APP_DIR, 'resources')
const RUNTIME_DIR = path.join(RESOURCES_DIR, 'open-artifact')
const CACHE_DIR = path.join(APP_DIR, '.cache', 'open-artifact')
const STAMP_NAME = '.harness-runtime.json'
const DOWNLOAD_TIMEOUT_MS = 5 * 60 * 1000
// 解包后必须存在的路径：缺任何一个都说明目录不完整（半解包 / 手工删过）
const REQUIRED_ENTRIES = ['package.json', 'scripts/open-artifact.mjs', 'vendor']

const argv = new Set(process.argv.slice(2))
const FORCE = argv.has('--force')
const CHECK_ONLY = argv.has('--check')

function log(msg) {
  console.log(`[open-artifact] ${msg}`)
}

function fail(msg) {
  console.error(`[open-artifact] 失败：${msg}`)
  process.exit(1)
}

function sha256File(file) {
  return createHash('sha256').update(fs.readFileSync(file)).digest('hex')
}

function readJson(file) {
  try {
    return JSON.parse(fs.readFileSync(file, 'utf8'))
  } catch {
    return null
  }
}

function readLock() {
  const lock = readJson(LOCK_PATH)
  if (!lock) fail(`读不到合法的 lock：${LOCK_PATH}`)
  if (typeof lock.version !== 'string' || !/^\d+\.\d+\.\d+$/.test(lock.version)) fail('lock.version 必须是 x.y.z')
  if (typeof lock.tarball !== 'string' || !/^https?:\/\//.test(lock.tarball)) fail('lock.tarball 必须是 http(s) URL')
  if (typeof lock.sha256 !== 'string' || !/^[0-9a-f]{64}$/i.test(lock.sha256)) fail('lock.sha256 必须是 64 位十六进制')
  if (!Number.isInteger(lock.bytes) || lock.bytes <= 0) fail('lock.bytes 必须是正整数')
  return {
    name: typeof lock.package === 'string' && lock.package ? lock.package : '@open-artifact/cli',
    version: lock.version,
    tarball: lock.tarball,
    sha256: lock.sha256.toLowerCase(),
    bytes: lock.bytes,
  }
}

function runtimeVersion() {
  return readJson(path.join(RUNTIME_DIR, 'package.json'))?.version ?? ''
}

function readStamp() {
  return readJson(path.join(RUNTIME_DIR, STAMP_NAME))
}

function missingEntries(dir) {
  return REQUIRED_ENTRIES.filter((rel) => !fs.existsSync(path.join(dir, rel)))
}

// 跳过条件必须同时满足版本和 sha：只比版本会被「本地被改过的目录」骗过去
// （例如有人手改了 vendor/ 里的文件），那正是 lock 要防的事。
function isCurrent(lock) {
  if (missingEntries(RUNTIME_DIR).length > 0) return false
  if (runtimeVersion() !== lock.version) return false
  const stamp = readStamp()
  return !!stamp && stamp.version === lock.version && String(stamp.sha256).toLowerCase() === lock.sha256
}

function tarballCachePath(lock) {
  // 跟着 npm pack 的命名走：@scope/name@x.y.z → scope-name-x.y.z.tgz
  const slug = lock.name.replace(/^@/, '').replace(/\//g, '-')
  return path.join(CACHE_DIR, `${slug}-${lock.version}.tgz`)
}

function verifyTarball(file, lock) {
  const bytes = fs.statSync(file).size
  const sha256 = sha256File(file)
  if (sha256 !== lock.sha256) return { ok: false, reason: `sha256 不匹配：期望 ${lock.sha256}，实际 ${sha256}` }
  if (bytes !== lock.bytes) return { ok: false, reason: `bytes 不匹配：期望 ${lock.bytes}，实际 ${bytes}` }
  return { ok: true, sha256, bytes }
}

async function download(url, dest) {
  log(`下载 ${url}`)
  const ctl = new AbortController()
  const timer = setTimeout(() => ctl.abort(), DOWNLOAD_TIMEOUT_MS)
  // 先写 .part 再 rename：中途断网/超时不会留下一个「看起来有效」的缓存
  const tmp = `${dest}.part`
  try {
    const res = await fetch(url, {
      signal: ctl.signal,
      redirect: 'follow',
      headers: { 'user-agent': 'hai-desktop-fetch-open-artifact' },
    })
    if (!res.ok) throw new Error(`HTTP ${res.status} ${res.statusText}`)
    const buf = Buffer.from(await res.arrayBuffer())
    fs.mkdirSync(path.dirname(dest), { recursive: true })
    fs.writeFileSync(tmp, buf)
    fs.renameSync(tmp, dest)
    return buf.length
  } catch (e) {
    fs.rmSync(tmp, { force: true })
    throw e
  } finally {
    clearTimeout(timer)
  }
}

function npmPack(lock) {
  fs.mkdirSync(CACHE_DIR, { recursive: true })
  log(`回退 npm pack ${lock.name}@${lock.version}`)
  const r = spawnSync(
    'npm',
    ['pack', `${lock.name}@${lock.version}`, '--pack-destination', CACHE_DIR, '--silent'],
    { stdio: 'inherit', shell: process.platform === 'win32' },
  )
  if (r.error) return null
  if (r.status !== 0) return null
  const packed = tarballCachePath(lock)
  return fs.existsSync(packed) ? packed : null
}

async function resolveTarball(lock) {
  const override = process.env.OPEN_ARTIFACT_TARBALL?.trim()
  if (override) {
    const file = path.resolve(APP_DIR, override)
    if (!fs.existsSync(file)) fail(`OPEN_ARTIFACT_TARBALL 指向的文件不存在：${file}`)
    const v = verifyTarball(file, lock)
    if (!v.ok) fail(`${file}：${v.reason}`)
    log(`使用本地 tarball ${file}`)
    return file
  }

  const cached = tarballCachePath(lock)
  if (fs.existsSync(cached)) {
    const v = verifyTarball(cached, lock)
    if (v.ok) {
      log(`命中缓存 ${path.relative(APP_DIR, cached)}`)
      return cached
    }
    log(`缓存失效（${v.reason}），重新取`)
    fs.rmSync(cached, { force: true })
  }

  let downloadError = ''
  try {
    await download(lock.tarball, cached)
  } catch (e) {
    downloadError = e?.message || String(e)
    log(`下载失败：${downloadError}`)
  }
  if (!fs.existsSync(cached)) {
    if (!npmPack(lock)) fail(`下载失败（${downloadError || '未知错误'}），npm pack 兜底也没取到 tarball`)
  }

  const v = verifyTarball(cached, lock)
  if (!v.ok) {
    fs.rmSync(cached, { force: true })
    fail(`${v.reason}（来源 ${lock.tarball}）`)
  }
  return cached
}

// tarball 的根是 package/；解包到 staging 再 rename，避免「删了旧的、新的没解完」
// 留下一个半成品目录（那会让下一次运行误判成「已存在」）。
function extract(tarball, lock) {
  fs.mkdirSync(RESOURCES_DIR, { recursive: true })
  const staging = path.join(RESOURCES_DIR, `.open-artifact.staging-${process.pid}`)
  fs.rmSync(staging, { recursive: true, force: true })
  fs.mkdirSync(staging, { recursive: true })
  try {
    const r = spawnSync('tar', ['-xzf', tarball, '-C', staging], { stdio: 'inherit' })
    if (r.error) fail(`解包失败：${r.error.message}`)
    if (r.status !== 0) fail(`解包失败：tar 退出码 ${r.status}`)

    const pkgDir = path.join(staging, 'package')
    if (!fs.existsSync(pkgDir)) fail('tarball 里没有 package/ 目录 —— lock.tarball 可能不是 npm 包')
    const missing = missingEntries(pkgDir)
    if (missing.length > 0) fail(`解出的 runtime 缺少 ${missing.join('、')}（tarball 不完整？）`)
    const version = readJson(path.join(pkgDir, 'package.json'))?.version
    if (version !== lock.version) fail(`解出的版本 ${version} 与 lock ${lock.version} 不一致`)

    fs.rmSync(RUNTIME_DIR, { recursive: true, force: true })
    fs.renameSync(pkgDir, RUNTIME_DIR)
  } finally {
    fs.rmSync(staging, { recursive: true, force: true })
  }
}

function writeStamp(lock) {
  const stamp = {
    version: lock.version,
    sha256: lock.sha256,
    bytes: lock.bytes,
    tarball: lock.tarball,
    fetchedAt: new Date().toISOString(),
  }
  fs.writeFileSync(path.join(RUNTIME_DIR, STAMP_NAME), `${JSON.stringify(stamp, null, 2)}\n`)
}

// LICENSE/NOTICE 是署名，跟着 runtime 一起换版本；它们**入库**（不被 .gitignore 吞掉），
// 所以内容有变化才写，免得每次 fetch 都制造无意义的 diff。
function copyIfChanged(from, to) {
  if (!fs.existsSync(from)) return false
  const next = fs.readFileSync(from)
  const prev = fs.existsSync(to) ? fs.readFileSync(to) : null
  if (prev && prev.equals(next)) return true
  fs.mkdirSync(path.dirname(to), { recursive: true })
  fs.writeFileSync(to, next)
  log(`更新 ${path.relative(APP_DIR, to)}`)
  return true
}

function syncNotices() {
  const license = path.join(RUNTIME_DIR, 'LICENSE')
  if (!copyIfChanged(license, path.join(RESOURCES_DIR, 'LICENSE.open-artifact'))) {
    fail('runtime 里没有 LICENSE —— 缺署名不许打包')
  }
  if (!copyIfChanged(path.join(RUNTIME_DIR, 'NOTICE'), path.join(RESOURCES_DIR, 'NOTICE.open-artifact'))) {
    log('警告：runtime 里没有 NOTICE，只有 LICENSE 会被分发')
  }
}

function dirBytes(dir) {
  let total = 0
  const stack = [dir]
  while (stack.length > 0) {
    const cur = stack.pop()
    let entries = []
    try {
      entries = fs.readdirSync(cur, { withFileTypes: true })
    } catch {
      continue
    }
    for (const entry of entries) {
      const full = path.join(cur, entry.name)
      if (entry.isDirectory()) stack.push(full)
      else if (entry.isFile()) {
        try {
          total += fs.statSync(full).size
        } catch {
          // 解包期间被删的文件：忽略，日志只是参考值
        }
      }
    }
  }
  return total
}

async function main() {
  if (process.env.OPEN_ARTIFACT_SKIP_FETCH === '1') {
    log('OPEN_ARTIFACT_SKIP_FETCH=1，跳过（runtime 必须已存在，否则打包出来是个空目录）')
    return
  }
  const lock = readLock()

  if (!FORCE && isCurrent(lock)) {
    log(`已是最新：v${lock.version}，sha256 ${lock.sha256}，跳过`)
    syncNotices()
    return
  }

  if (CHECK_ONLY) {
    const why = missingEntries(RUNTIME_DIR).length > 0
      ? `缺少 ${missingEntries(RUNTIME_DIR).join('、')}`
      : `版本 ${runtimeVersion() || '(缺失)'} / stamp sha256 与 lock 不一致（lock: v${lock.version} ${lock.sha256}）`
    fail(`--check：resources/open-artifact 不是锁定版本 —— ${why}`)
  }

  const tarball = await resolveTarball(lock)
  extract(tarball, lock)
  writeStamp(lock)
  syncNotices()

  const mb = (dirBytes(RUNTIME_DIR) / 1024 / 1024).toFixed(1)
  log(`完成：v${lock.version} → ${path.relative(APP_DIR, RUNTIME_DIR)}（${mb} MB，sha256 ${lock.sha256}）`)
}

main().catch((e) => fail(e?.stack || String(e)))
