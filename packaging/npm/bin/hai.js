#!/usr/bin/env node
// HAI Harness CLI wrapper (macOS only).
//
// `hai acp`      → launch the ACP v1 server (`hai-acp`, which spawns `hai-bridge`)
// `hai exec ...` → headless run (`hai-exec`, outputs text / json / stream-json)
// `hai --version`
//
// Binaries are not shipped inside the npm package: on first use this wrapper
// downloads `HAI-acp-<version>-macos-arm64.zip` (containing hai-acp, hai-exec
// and hai-bridge) from the matching GitHub Release into
// ~/.hai/cli/<version>-<arch>/, verifies it against the release SHA256SUMS.txt
// when available, and extracts it with ditto. Set HAI_CLI_BIN_DIR to point at a
// local directory with prebuilt binaries (development / offline use) and skip
// the download. HAI_BRIDGE_BIN overrides which hai-bridge the child launches.

const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const crypto = require('node:crypto')
const { spawnSync } = require('node:child_process')
const https = require('node:https')

const PKG = require('../package.json')
const REPO = 'seven7628/hai-harness'

const RELEASE_BINS = ['hai-acp', 'hai-exec', 'hai-bridge']
const DOWNLOAD_TIMEOUT_MS = 120000

function fail(msg) {
  process.stderr.write(`hai: ${msg}\n`)
  process.exit(1)
}

function platformGuard() {
  if (process.platform !== 'darwin') {
    fail(`HAI Harness only supports macOS (detected ${process.platform}); no binaries are published for this platform.`)
  }
}

function downloadArch() {
  if (process.arch !== 'arm64') {
    fail(`HAI Harness publishes macOS arm64 binaries only (detected darwin-${process.arch}); build from source and set HAI_CLI_BIN_DIR to use local binaries.`)
  }
  return process.arch
}

function defaultBinDir() {
  return path.join(os.homedir(), '.hai', 'cli', `${PKG.version}-${downloadArch()}`)
}

function isFile(p) {
  try {
    return fs.statSync(p).isFile()
  } catch {
    return false
  }
}

function makeExecutable(file) {
  try {
    fs.chmodSync(file, 0o755)
  } catch {
    /* best-effort; spawn will surface EACCES with a clear message */
  }
}

function httpGet(url, redirects = 0) {
  if (redirects > 5) return Promise.reject(new Error('too many redirects'))
  return new Promise((resolve, reject) => {
    const req = https.get(url, { headers: { 'User-Agent': 'hai-cli/' + PKG.version } }, (res) => {
      if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
        res.resume()
        const next = new URL(res.headers.location, url).toString()
        httpGet(next, redirects + 1).then(resolve, reject)
        return
      }
      resolve(res)
    })
    req.setTimeout(DOWNLOAD_TIMEOUT_MS, () => {
      req.destroy(new Error(`GET ${url} timed out after ${DOWNLOAD_TIMEOUT_MS}ms`))
    })
    req.on('error', reject)
  })
}

async function downloadToFile(url, destFile) {
  const res = await httpGet(url)
  if (res.statusCode !== 200) {
    res.resume()
    const hint = res.statusCode === 404 ? ' (asset not found for this version/platform)' : ''
    throw new Error(`GET ${url} → HTTP ${res.statusCode}${hint}`)
  }
  await new Promise((resolve, reject) => {
    const out = fs.createWriteStream(destFile, { flags: 'wx' })
    res.on('error', reject)
    out.on('error', reject)
    out.on('finish', () => out.close(() => resolve()))
    res.pipe(out)
  })
}

async function fetchText(url, redirects = 0) {
  if (redirects > 5) throw new Error('too many redirects')
  const res = await httpGet(url, 0)
  if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
    res.resume()
    return fetchText(new URL(res.headers.location, url).toString(), redirects + 1)
  }
  if (res.statusCode !== 200) {
    res.resume()
    throw new Error(`GET ${url} → HTTP ${res.statusCode}`)
  }
  return await new Promise((resolve, reject) => {
    let buf = ''
    res.setEncoding('utf8')
    res.on('data', (chunk) => {
      buf += chunk
      if (buf.length > 1 << 20) {
        res.destroy(new Error('checksum file unexpectedly large'))
      }
    })
    res.on('error', reject)
    res.on('end', () => resolve(buf))
  })
}

function sha256File(file) {
  return new Promise((resolve, reject) => {
    const hash = crypto.createHash('sha256')
    const input = fs.createReadStream(file)
    input.on('error', reject)
    input.on('data', (chunk) => hash.update(chunk))
    input.on('end', () => resolve(hash.digest('hex')))
  })
}

function expectedSHA256(text, asset) {
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim()
    if (!line) continue
    const m = /^([0-9a-fA-F]{64})\s+\*?(.+)$/.exec(line)
    if (m && path.basename(m[2].trim()) === asset) {
      return m[1].toLowerCase()
    }
  }
  return ''
}

async function verifyChecksum(urlBase, asset, zipFile) {
  let sums
  try {
    sums = await fetchText(`${urlBase}SHA256SUMS.txt`)
  } catch (err) {
    process.stderr.write(`hai: warning: could not fetch SHA256SUMS.txt (${err.message}); skipping checksum verification\n`)
    return
  }
  const want = expectedSHA256(sums, asset)
  if (!want) {
    process.stderr.write(`hai: warning: SHA256SUMS.txt has no entry for ${asset}; skipping checksum verification\n`)
    return
  }
  const got = await sha256File(zipFile)
  if (got !== want) {
    throw new Error(`checksum mismatch for ${asset}: expected ${want}, got ${got}`)
  }
}

async function ensureDownloaded(sub) {
  platformGuard()
  const arch = downloadArch()
  const dir = defaultBinDir()
  const mainName = sub === 'exec' ? 'hai-exec' : 'hai-acp'
  const mainBin = path.join(dir, mainName)
  const envBridge = process.env.HAI_BRIDGE_BIN || ''
  const bridge = envBridge || path.join(dir, 'hai-bridge')
  if (isFile(mainBin) && isFile(bridge)) {
    makeExecutable(mainBin)
    if (!envBridge) makeExecutable(bridge)
    return { bin: mainBin, bridge }
  }

  const asset = `HAI-acp-${PKG.version}-macos-${arch}.zip`
  const urlBase = `https://github.com/${REPO}/releases/download/v${PKG.version}/`
  const url = urlBase + asset
  fs.mkdirSync(dir, { recursive: true })
  const zip = path.join(dir, `${asset}.${process.pid}.${Date.now()}.part`)
  process.stderr.write(`hai: downloading ${url}\n`)
  try {
    await downloadToFile(url, zip)
    await verifyChecksum(urlBase, asset, zip)
  } catch (err) {
    try { fs.unlinkSync(zip) } catch { /* best-effort */ }
    fail(err && err.message ? err.message : String(err))
  }

  // macOS ships ditto: extracts zip while preserving executable bits. Extract
  // into a private temp dir, verify all three binaries exist, then move them
  // into the cache dir (safe against concurrent/partial extractions).
  const tmp = `${dir}.extract-${process.pid}-${Date.now()}`
  fs.mkdirSync(tmp, { recursive: true })
  try {
    const unzip = spawnSync('ditto', ['-x', '-k', zip, tmp], { stdio: 'inherit' })
    if (unzip.error) throw new Error(`failed to run ditto: ${unzip.error.message}`)
    if (unzip.status !== 0) throw new Error(`failed to extract ${asset} (ditto exit ${unzip.status})`)
    for (const name of RELEASE_BINS) {
      if (!isFile(path.join(tmp, name))) {
        throw new Error(`release archive ${asset} is missing ${name}`)
      }
    }
    for (const name of RELEASE_BINS) {
      const src = path.join(tmp, name)
      makeExecutable(src)
      fs.renameSync(src, path.join(dir, name))
      makeExecutable(path.join(dir, name))
    }
  } catch (err) {
    fail(err && err.message ? err.message : String(err))
  } finally {
    try { fs.rmSync(tmp, { recursive: true, force: true }) } catch { /* best-effort */ }
    try { fs.unlinkSync(zip) } catch { /* best-effort */ }
  }
  const finalBridge = envBridge || path.join(dir, 'hai-bridge')
  return { bin: path.join(dir, mainName), bridge: finalBridge }
}

function ensureLocal(sub) {
  const dir = process.env.HAI_CLI_BIN_DIR
  const mainName = sub === 'exec' ? 'hai-exec' : 'hai-acp'
  const mainBin = path.join(dir, mainName)
  const envBridge = process.env.HAI_BRIDGE_BIN || ''
  if (!isFile(mainBin)) {
    fail(`HAI_CLI_BIN_DIR=${dir} is missing ${mainName} (needed for hai ${sub})`)
  }
  let bridge = envBridge
  if (bridge) {
    if (!isFile(bridge)) {
      fail(`HAI_BRIDGE_BIN=${bridge} is not a file`)
    }
  } else {
    bridge = path.join(dir, 'hai-bridge')
    if (!isFile(bridge)) {
      fail(`HAI_CLI_BIN_DIR=${dir} is missing hai-bridge (or set HAI_BRIDGE_BIN to a hai-bridge binary)`)
    }
  }
  makeExecutable(mainBin)
  if (!envBridge) makeExecutable(bridge)
  return { bin: mainBin, bridge }
}

async function ensureBinaries(sub) {
  platformGuard()
  if (process.env.HAI_CLI_BIN_DIR) return ensureLocal(sub)
  return await ensureDownloaded(sub)
}

function runBinary(bin, args, bridge) {
  const env = { ...process.env }
  if (bridge && !env.HAI_BRIDGE_BIN) env.HAI_BRIDGE_BIN = bridge
  const res = spawnSync(bin, args, { stdio: 'inherit', env })
  if (res.error) {
    fail(`failed to run ${path.basename(bin)}: ${res.error.message}`)
  }
  if (res.signal) {
    const num = (os.constants.signals && os.constants.signals[res.signal]) || 0
    process.exit(num ? 128 + num : 1)
  }
  process.exit(res.status ?? 1)
}

function resolveInvocation(argv) {
  const invoked = path.basename(process.argv[1] || '')
  if (invoked === 'hai-acp') return { sub: 'acp', rest: argv }
  if (invoked === 'hai-exec') return { sub: 'exec', rest: argv }
  if (argv[0] && !argv[0].startsWith('-')) {
    return { sub: argv[0], rest: argv.slice(1) }
  }
  // No subcommand defaults to `acp` (what the ACP Registry npx entry launches).
  return { sub: 'acp', rest: argv }
}

async function main() {
  const argv = process.argv.slice(2)
  // Only treat a leading --version/-v as the wrapper version: `hai exec -p "--version"`
  // must pass the prompt through untouched.
  if (argv[0] === '--version' || argv[0] === '-v') {
    process.stdout.write(`hai ${PKG.version}\n`)
    return
  }
  const { sub, rest } = resolveInvocation(argv)
  if (sub === 'acp') {
    const { bin, bridge } = await ensureBinaries('acp')
    runBinary(bin, rest, bridge)
    return
  }
  if (sub === 'exec') {
    const { bin, bridge } = await ensureBinaries('exec')
    runBinary(bin, rest, bridge)
    return
  }
  fail(`unknown subcommand "${sub}" (available: acp, exec)`)
}

main().catch((err) => fail(err && err.message ? err.message : String(err)))
