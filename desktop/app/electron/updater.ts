// updater.ts — 桌面端自更新（2026-12-16）：检查 GitHub Release → 下载 → 校验 → 解压 →
// 校验版本 → 换包重启。
//
// 为什么不用 electron-updater：它依赖 electron-builder 的 publish 配置与 `latest-mac.yml`，
// 而本仓的发布流程是「推 tag → release.yml 打包 dmg/zip + SHA256SUMS.txt → 挂 Release」，
// 没有那份 yml；引入它等于再给发布流程加一条不上不下的依赖。这里直接读 GitHub Releases
// API —— 与用户从 Releases 页手动下载的是同一批产物（`HAI-<version>-arm64.zip`）。
//
// 这个文件是**纯 Node**（不 import electron）：版本号、路径、pid、命令执行全部由 main.ts
// 通过 UpdateEnv 注入，单测（updater.test.ts）直接跑生产入口，不启 Electron。三条硬规则：
//   ① 只认 `https://api.github.com/repos/<repo>/releases/latest` 的非预发布 release；
//      tag 的版本号必须**严格大于**当前版本才算有更新（同版本/更旧 = 已是最新）。
//   ② 下载必须做校验：有 `SHA256SUMS.txt` 就比 sha256（不符删文件、绝不安装）；
//      没有就比 Release 声明的字节数。zip 解出来的 .app 还要**再校验一次版本号**
//      （防止装错包/陈旧缓存 —— 只信 Install Info.plist 里真实的版本）。
//   ③ 换包交给一个脱离父进程的 shell 脚本：等当前进程退出 → rm 旧 .app → mv 新 .app
//      → 去 quarantine → open 新 .app。脚本写 resolved 日志，失败留痕不静默。
import * as fs from 'node:fs'
import * as path from 'node:path'
import * as crypto from 'node:crypto'
import { execFile, spawn } from 'node:child_process'
import { Readable } from 'node:stream'

// ———————————————————————— 环境注入 ————————————————————————

export type RunCmd = (
  cmd: string,
  args: string[],
  opts?: { timeoutMs?: number },
) => Promise<{ code: number; stdout: string; stderr: string }>

export interface UpdateEnv {
  /** 当前版本（main.ts 传 app.getVersion()；dev 也是 package.json 的 version）。 */
  currentVersion: string
  /** process.platform / process.arch（注入以便单测覆盖「别的平台」分支）。 */
  platform: string
  arch: string
  /** app.isPackaged：dev 构建不能自我替换，UI 要如实说（installBlock='dev_build'）。 */
  packaged: boolean
  /** 下载/解压/脚本都放这里（app.getPath('userData')）。 */
  userDataDir: string
  /** 打包态的 HAI.app 路径（替换目标）。dev 为空。 */
  appBundlePath?: string
  /** 安装脚本等待的进程 pid（= 主进程 pid）。 */
  pid?: number
  /** GitHub API 根（默认 https://api.github.com；测试/镜像可覆盖）。 */
  apiBase?: string
  /** owner/repo（默认 seven7628/hai-harness）。 */
  repo?: string
  fetchImpl?: typeof fetch
  run?: RunCmd
  spawnImpl?: typeof spawn
  now?: () => number
}

/** 解析 GitHub Releases API 里本模块用到的字段（其余字段不需要）。 */
export interface ReleaseAssetLike {
  name?: string
  size?: number
  browser_download_url?: string
}

export interface ReleaseLike {
  tag_name?: string
  name?: string
  body?: string
  html_url?: string
  published_at?: string
  draft?: boolean
  prerelease?: boolean
  assets?: ReleaseAssetLike[]
}

// ———————————————————————— 对外结果形状 ————————————————————————

export interface UpdateAsset {
  name: string
  size: number
  url: string
  /** SHA256SUMS.txt 里登记的 sha256（hex 小写）；发布没带校验和时缺省。 */
  sha256?: string
}

export interface ReleaseInfo {
  version: string
  tag: string
  name?: string
  notes?: string
  publishedAt?: string
  htmlUrl?: string
}

export type InstallBlock = 'dev_build' | 'unsupported_platform' | 'missing_asset'

export interface UpdateCheckResult {
  ok: boolean
  code?: string
  error?: string
  current: string
  latest?: string
  hasUpdate?: boolean
  /** true = GitHub 上最近的正式发布反而比当前运行的版本旧（发布可能还没跟上）。 */
  releaseBehind?: boolean
  release?: ReleaseInfo
  /** 只有 canInstall=true 且 hasUpdate=true 时才带下载地址。 */
  asset?: UpdateAsset
  canInstall?: boolean
  installBlock?: InstallBlock
  installBlockDetail?: string
}

export interface UpdateProgress {
  phase: 'downloading' | 'verifying' | 'extracting' | 'installing'
  received?: number
  total?: number
  /** 0-100（只有知道总数时才有）。 */
  pct?: number
}

export interface DownloadResult {
  ok: boolean
  code?: string
  error?: string
  path?: string
  size?: number
  sha256?: string
}

export interface PrepareResult {
  ok: boolean
  code?: string
  error?: string
  scriptPath?: string
  newAppPath?: string
  targetBundle?: string
}

// ———————————————————————— 版本号（semver 子集） ————————————————————————

export function normalizeVersion(v: string): string {
  return String(v ?? '').trim().replace(/^v/i, '')
}

interface ParsedVersion {
  nums: [number, number, number]
  pre: string[]
}

export function parseVersion(v: string): ParsedVersion | null {
  const s = normalizeVersion(v)
  const m = /^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/.exec(s)
  if (!m) return null
  return {
    nums: [Number(m[1]), Number(m[2]), Number(m[3])],
    pre: m[4] ? m[4].split('.') : [],
  }
}

/**
 * semver 比较：返回 -1 / 0 / 1。非法版本号退化为 0.0.0（不抛 —— 更新检查不能因为
 * 一个奇怪 tag 把设置页打崩；调用方看到的只是「不认为有更新」）。
 */
export function compareVersions(a: string, b: string): number {
  const pa = parseVersion(a) ?? { nums: [0, 0, 0] as [number, number, number], pre: [] }
  const pb = parseVersion(b) ?? { nums: [0, 0, 0] as [number, number, number], pre: [] }
  for (let i = 0; i < 3; i++) {
    if (pa.nums[i] !== pb.nums[i]) return pa.nums[i] < pb.nums[i] ? -1 : 1
  }
  // 无预发布 > 有预发布（0.6.0 > 0.6.0-rc.1）
  if (pa.pre.length === 0 && pb.pre.length > 0) return 1
  if (pa.pre.length > 0 && pb.pre.length === 0) return -1
  const n = Math.max(pa.pre.length, pb.pre.length)
  for (let i = 0; i < n; i++) {
    const x = pa.pre[i]
    const y = pb.pre[i]
    if (x === undefined) return -1
    if (y === undefined) return 1
    if (x === y) continue
    const nx = /^\d+$/.test(x)
    const ny = /^\d+$/.test(y)
    if (nx && ny) return Number(x) < Number(y) ? -1 : 1
    if (nx !== ny) return nx ? -1 : 1 // 规范：数字标识符优先级低于字母数字
    return x < y ? -1 : 1
  }
  return 0
}

// ———————————————————————— 产物选择 / 校验和 ————————————————————————

/** 资产名是否像给定的 zip（排除 .blockmap） */
function isZipAsset(a: ReleaseAssetLike): boolean {
  const n = String(a?.name ?? '')
  return /\.zip$/i.test(n) && a?.browser_download_url !== undefined
}

export function pickUpdateAsset(
  assets: ReleaseAssetLike[],
  version: string,
  arch: string,
): { zip?: ReleaseAssetLike; sums?: ReleaseAssetLike } {
  const list = Array.isArray(assets) ? assets : []
  const zips = list.filter(isZipAsset)
  const wantExact = `HAI-${normalizeVersion(version)}-${arch}.zip`.toLowerCase()
  const zip =
    zips.find((a) => String(a.name).toLowerCase() === wantExact) ??
    zips.find((a) => String(a.name).toLowerCase().includes(`-${arch.toLowerCase()}.`)) ??
    null
  const sums =
    list.find((a) => /^sha256sums(\.txt)?$/i.test(String(a.name ?? '')) && a.browser_download_url !== undefined) ?? null
  return { zip: zip ?? undefined, sums: sums ?? undefined }
}

/** 解析 `shasum -a 256` 输出：`<hex>  <name>`（name 可能带 `*` 前缀）。 */
export function parseSha256Sums(text: string): Record<string, string> {
  const out: Record<string, string> = {}
  for (const raw of String(text ?? '').split(/\r?\n/)) {
    const line = raw.trim()
    if (!line) continue
    const m = /^([0-9a-fA-F]{64})\s+\*?(.+)$/.exec(line)
    if (!m) continue
    out[m[2].trim()] = m[1].toLowerCase()
  }
  return out
}

// ———————————————————————— 检查更新 ————————————————————————

export function installBlockFor(env: UpdateEnv): InstallBlock | null {
  if (env.platform !== 'darwin' || env.arch !== 'arm64') return 'unsupported_platform'
  if (!env.packaged || !env.appBundlePath) return 'dev_build'
  return null
}

function blockDetail(block: InstallBlock | null, env: UpdateEnv): string | undefined {
  if (block === 'dev_build') return `当前是开发构建（v${normalizeVersion(env.currentVersion)}），不能自动替换应用`
  if (block === 'unsupported_platform') return `自动更新仅支持 macOS arm64（当前 ${env.platform}/${env.arch}）`
  return undefined
}

function apiBaseOf(env: UpdateEnv): string {
  return String(env.apiBase || 'https://api.github.com').replace(/\/+$/, '')
}

function repoOf(env: UpdateEnv): string {
  return String(env.repo || 'seven7628/hai-harness')
}

/** GitHub Releases 页面（检查失败时也能跳过去手动下载）。 */
export function releasesPageUrl(env: UpdateEnv): string {
  return `https://github.com/${repoOf(env)}/releases`
}

function fetchImplOf(env: UpdateEnv): typeof fetch {
  return env.fetchImpl ?? fetch
}

/** 只有 https，或「apiBase 自身就是 http（本机测试）」时才允许下载 —— 拒绝明文降级。 */
function urlAllowed(env: UpdateEnv, u: string): boolean {
  try {
    const parsed = new URL(u)
    if (parsed.protocol === 'https:') return true
    if (parsed.protocol === 'http:') {
      const api = new URL(apiBaseOf(env))
      return api.protocol === 'http:' && parsed.host === api.host
    }
    return false
  } catch {
    return false
  }
}

/** 单次检查的超时与重试：跨网访问 GitHub 时 DNS/连接失败常常是瞬时的，重试一次能
 *  直接少一次「重试按钮」点击；总时长仍压在 ~20s 内（10s × 2 + 0.6s）。 */
const CHECK_TIMEOUT_MS = 10_000
const CHECK_RETRY_DELAY_MS = 600
const CHECK_ATTEMPTS = 2

export async function checkForUpdate(env: UpdateEnv): Promise<UpdateCheckResult> {
  const current = normalizeVersion(env.currentVersion)
  const block = installBlockFor(env)
  const url = `${apiBaseOf(env)}/repos/${repoOf(env)}/releases/latest`
  const f = fetchImplOf(env)
  let res: Response | null = null
  let lastErr: unknown
  for (let attempt = 0; attempt < CHECK_ATTEMPTS; attempt++) {
    if (attempt > 0) await new Promise((resolve) => setTimeout(resolve, CHECK_RETRY_DELAY_MS))
    try {
      res = await f(url, {
        headers: { Accept: 'application/vnd.github+json', 'User-Agent': `hai-desktop/${current}` },
        signal: AbortSignal.timeout(CHECK_TIMEOUT_MS),
      })
      break
    } catch (e) {
      lastErr = e
    }
  }
  if (!res) {
    return { ok: false, code: 'network', error: `无法连接更新服务器：${errText(lastErr)}`, current }
  }
  if (res.status === 404) {
    return { ok: false, code: 'no_releases', error: `还没有正式发布版本（${repoOf(env)}）`, current }
  }
  if (res.status === 403 || res.status === 429) {
    return { ok: false, code: 'rate_limited', error: '更新服务器限流了，请稍后再试', current }
  }
  if (!res.ok) {
    return { ok: false, code: 'http_error', error: `更新服务器返回 HTTP ${res.status}`, current }
  }
  let rel: ReleaseLike
  try {
    rel = (await res.json()) as ReleaseLike
  } catch (e) {
    return { ok: false, code: 'bad_response', error: `更新服务器响应无法解析：${errText(e)}`, current }
  }
  if (!rel || typeof rel.tag_name !== 'string' || !rel.tag_name.trim()) {
    return { ok: false, code: 'bad_response', error: '更新服务器响应里没有版本号', current }
  }
  const tag = rel.tag_name.trim()
  const latest = normalizeVersion(tag)
  const cmp = compareVersions(latest, current)
  const hasUpdate = cmp > 0
  const releaseBehind = cmp < 0
  const release: ReleaseInfo = {
    version: latest,
    tag,
    name: typeof rel.name === 'string' ? rel.name : undefined,
    notes: typeof rel.body === 'string' ? rel.body : '',
    publishedAt: typeof rel.published_at === 'string' ? rel.published_at : undefined,
    htmlUrl: /^https:\/\//i.test(String(rel.html_url ?? '')) ? String(rel.html_url) : undefined,
  }
  const out: UpdateCheckResult = { ok: true, current, latest, hasUpdate, releaseBehind, release }
  if (block) {
    out.canInstall = false
    out.installBlock = block
    out.installBlockDetail = blockDetail(block, env)
    return out
  }
  if (!hasUpdate) {
    out.canInstall = false
    return out
  }
  const picked = pickUpdateAsset(rel.assets ?? [], latest, env.arch)
  if (!picked.zip || !urlAllowed(env, String(picked.zip.browser_download_url))) {
    out.canInstall = false
    out.installBlock = 'missing_asset'
    out.installBlockDetail = `发布里没有找到适用于 ${env.arch} 的 .zip 安装包`
    return out
  }
  let sha256: string | undefined
  if (picked.sums && urlAllowed(env, String(picked.sums.browser_download_url))) {
    sha256 = await fetchSumsSha(env, String(picked.sums.browser_download_url), String(picked.zip.name))
  }
  out.canInstall = true
  out.asset = {
    name: String(picked.zip.name),
    size: Number(picked.zip.size) || 0,
    url: String(picked.zip.browser_download_url),
    sha256,
  }
  return out
}

async function fetchSumsSha(env: UpdateEnv, sumsUrl: string, assetName: string): Promise<string | undefined> {
  try {
    const res = await fetchImplOf(env)(sumsUrl, {
      headers: { 'User-Agent': `hai-desktop/${normalizeVersion(env.currentVersion)}` },
      signal: AbortSignal.timeout(15_000),
    })
    if (!res.ok) return undefined
    const text = await res.text()
    const map = parseSha256Sums(text)
    return map[assetName]
  } catch {
    return undefined
  }
}

// ———————————————————————— 下载 ————————————————————————

export function updateDir(env: UpdateEnv): string {
  return path.join(env.userDataDir, 'updates')
}

/** 只取 basename 并去掉路径分隔符/控制字符：资产名来自远端 JSON，不能当路径用。 */
export function safeAssetName(name: string): string {
  const base = path.basename(String(name ?? '').trim())
  const cleaned = base.replace(/[^\w.,@+-]/g, '_')
  if (!cleaned || cleaned === '.zip' || cleaned === '_') return 'update.zip'
  return cleaned.endsWith('.zip') ? cleaned : `${cleaned}.zip`
}

export function zipPathFor(env: UpdateEnv, asset: UpdateAsset): string {
  return path.join(updateDir(env), safeAssetName(asset.name))
}

export function sha256File(file: string): string {
  const h = crypto.createHash('sha256')
  h.update(fs.readFileSync(file))
  return h.digest('hex')
}

export async function downloadUpdate(
  env: UpdateEnv,
  asset: UpdateAsset,
  onProgress?: (p: UpdateProgress) => void,
): Promise<DownloadResult> {
  if (!asset?.url || !urlAllowed(env, asset.url)) {
    return { ok: false, code: 'bad_url', error: '下载地址无效' }
  }
  const dir = updateDir(env)
  try {
    fs.mkdirSync(dir, { recursive: true })
  } catch (e) {
    return { ok: false, code: 'fs_error', error: `无法创建更新目录：${errText(e)}` }
  }
  const dest = zipPathFor(env, asset)
  // 幂等：上次已下完且校验通过 → 直接用（「下载」按钮点两次不该重下 120 MB）
  if (fs.existsSync(dest)) {
    const st = fs.statSync(dest)
    const sizeOk = !asset.size || st.size === asset.size
    const shaOk = !asset.sha256 || sha256File(dest) === asset.sha256.toLowerCase()
    if (sizeOk && shaOk) {
      onProgress?.({ phase: 'verifying' })
      return { ok: true, path: dest, size: st.size, sha256: asset.sha256 }
    }
    try {
      fs.rmSync(dest, { force: true })
    } catch { /* 下面重新写会报错 */ }
  }
  const part = `${dest}.part`
  // 停滞看门狗：60s 没有任何新字节就中止（网络断了不能让界面永远停在「正在下载」）。
  // 每收到一块就重置计时 —— 这是「没数据」的判据，不是整包超时（慢网也能下完）。
  const ctrl = new AbortController()
  let stall: ReturnType<typeof setTimeout> | null = null
  const armStall = () => {
    if (stall) clearTimeout(stall)
    stall = setTimeout(() => ctrl.abort(), 60_000)
  }
  const disarm = () => {
    if (stall) clearTimeout(stall)
    stall = null
  }
  let res: Response
  try {
    armStall()
    res = await fetchImplOf(env)(asset.url, {
      redirect: 'follow',
      headers: { 'User-Agent': `hai-desktop/${normalizeVersion(env.currentVersion)}` },
      signal: ctrl.signal,
    })
  } catch (e) {
    disarm()
    return { ok: false, code: 'network', error: `下载失败：${errText(e)}` }
  }
  if (!res.ok || !res.body) {
    disarm()
    return { ok: false, code: 'http_error', error: `下载失败（HTTP ${res.status}）` }
  }
  const headerLen = Number(res.headers.get('content-length') || '')
  const total = asset.size || (Number.isFinite(headerLen) ? headerLen : 0)
  const hash = crypto.createHash('sha256')
  let received = 0
  let lastEmit = 0
  const emit = (force = false) => {
    if (!onProgress) return
    const now = env.now ? env.now() : Date.now()
    if (!force && now - lastEmit < 120) return
    lastEmit = now
    onProgress({
      phase: 'downloading',
      received,
      total,
      ...(total > 0 ? { pct: Math.min(100, Math.floor((received / total) * 100)) } : {}),
    })
  }
  let out: fs.WriteStream | null = null
  try {
    out = fs.createWriteStream(part)
    // 逐块读 + 背压；比一次性读进内存好（120 MB 的 dmg/zip）
    for await (const chunk of Readable.fromWeb(res.body as any)) {
      const buf = Buffer.from(chunk as Uint8Array)
      received += buf.length
      hash.update(buf)
      armStall()
      if (!out.write(buf)) {
        await new Promise<void>((resolve) => out!.once('drain', () => resolve()))
      }
      emit()
    }
    await new Promise<void>((resolve, reject) => out!.end(() => resolve()).on('error', reject))
    out = null
  } catch (e) {
    disarm()
    try { out?.destroy() } catch { /* 忽略 */ }
    try { fs.rmSync(part, { force: true }) } catch { /* 忽略 */ }
    return { ok: false, code: 'network', error: `下载中断：${errText(e)}` }
  }
  disarm()
  emit(true)
  onProgress?.({ phase: 'verifying' })
  if (asset.size && received !== asset.size) {
    try { fs.rmSync(part, { force: true }) } catch { /* 忽略 */ }
    return { ok: false, code: 'size_mismatch', error: `下载大小不符（期望 ${asset.size} 字节，实得 ${received}）` }
  }
  const digest = hash.digest('hex')
  if (asset.sha256 && digest !== asset.sha256.toLowerCase()) {
    try { fs.rmSync(part, { force: true }) } catch { /* 忽略 */ }
    return { ok: false, code: 'checksum_mismatch', error: '下载文件的校验和与发布公告不一致，已丢弃' }
  }
  try {
    fs.renameSync(part, dest)
  } catch (e) {
    try { fs.rmSync(part, { force: true }) } catch { /* 忽略 */ }
    return { ok: false, code: 'fs_error', error: `保存更新包失败：${errText(e)}` }
  }
  return { ok: true, path: dest, size: received, sha256: digest }
}

// ———————————————————————— 安装 ————————————————————————

function runImpl(env: UpdateEnv): RunCmd {
  if (env.run) return env.run
  return (cmd, args, opts) =>
    new Promise((resolve) => {
      execFile(cmd, args, { timeout: opts?.timeoutMs ?? 120_000, maxBuffer: 16 << 20 }, (err, stdout, stderr) => {
        const codeRaw = (err as unknown as { code?: unknown } | null)?.code
        const code = err ? (typeof codeRaw === 'number' ? codeRaw : 1) : 0
        resolve({
          code,
          stdout: String(stdout ?? ''),
          stderr: `${String(stderr ?? '')}${err && typeof codeRaw !== 'number' ? err.message : ''}`,
        })
      })
    })
}

export async function readBundleVersion(env: UpdateEnv, appPath: string): Promise<string | null> {
  const plist = path.join(appPath, 'Contents', 'Info.plist')
  if (!fs.existsSync(plist)) return null
  const r = await runImpl(env)('/usr/bin/plutil', ['-extract', 'CFBundleShortVersionString', 'raw', '-o', '-', plist], {
    timeoutMs: 15_000,
  })
  if (r.code === 0) {
    const v = normalizeVersion(r.stdout.trim())
    if (parseVersion(v)) return v
  }
  // plutil 不可用（非 macOS 测试环境）/ 读取失败时退回文本 plist 解析
  try {
    const text = fs.readFileSync(plist, 'utf8')
    const m = /<key>CFBundleShortVersionString<\/key>\s*<string>([^<]+)<\/string>/.exec(text)
    if (m) {
      const v = normalizeVersion(m[1])
      if (parseVersion(v)) return v
    }
  } catch { /* 忽略 */ }
  return null
}

function dirWritable(p: string): boolean {
  try {
    fs.accessSync(p, fs.constants.W_OK)
    return true
  } catch {
    return false
  }
}

/** 单引号 shell 转义（路径里可能有空格、引号、$）。 */
export function shQuote(s: string): string {
  return `'${String(s).replace(/'/g, `'\\''`)}'`
}

/**
 * 换包脚本：脱离父进程运行。等待旧进程退出 → 删旧 .app → 移新 .app → 去 quarantine
 * → `open` 新 .app。日志写进 logPath（失败要看得见）。
 */
export function buildInstallScript(o: {
  pid: number
  targetBundle: string
  newApp: string
  logPath: string
  /** 解压目录：换包成功后清掉（避免每次更新残留一份 .app 解压目录）。 */
  extractDir?: string
  /** 下载的 zip：换包成功后删掉（否则每次更新都在 updates/ 留 ~140MB）。 */
  zipPath?: string
}): string {
  const pid = Math.max(1, Math.floor(Number(o.pid) || 1))
  // 只在换包成功之后清理下载产物：mv 失败时保留 zip/解压目录，用户还能重试或手动处理。
  const cleanup: string[] = []
  if (o.extractDir) cleanup.push(`rm -rf ${shQuote(o.extractDir)} 2>/dev/null || true`)
  if (o.zipPath) cleanup.push(`rm -f ${shQuote(o.zipPath)} 2>/dev/null || true`)
  if (cleanup.length) cleanup.push(`echo "[update] $(date) cleaned update package"`)
  return `#!/bin/sh
# HAI auto-update install script (generated ${new Date().toISOString()})
exec >>${shQuote(o.logPath)} 2>&1
echo "[update] $(date) waiting for pid ${pid} to exit"
i=0
while kill -0 ${pid} 2>/dev/null; do
  i=$((i + 1))
  if [ "$i" -ge 900 ]; then
    echo "[update] timeout waiting for app to exit"
    exit 10
  fi
  sleep 0.2
done
# 进程刚退时 bundle 可能还被系统短暂持有，给 0.6s 缓冲
sleep 0.6
rm -rf ${shQuote(o.targetBundle)} || { echo "[update] rm old bundle failed"; exit 11; }
mv ${shQuote(o.newApp)} ${shQuote(o.targetBundle)} || { echo "[update] move new bundle failed"; exit 12; }
xattr -dr com.apple.quarantine ${shQuote(o.targetBundle)} 2>/dev/null || true
${cleanup.join('\n')}
open ${shQuote(o.targetBundle)} || { echo "[update] open new bundle failed"; exit 13; }
echo "[update] $(date) done"
exit 0
`
}

export async function prepareInstall(
  env: UpdateEnv,
  opts: { zipPath: string; version: string; onProgress?: (p: UpdateProgress) => void },
): Promise<PrepareResult> {
  if (env.platform !== 'darwin') {
    return { ok: false, code: 'unsupported_platform', error: '仅支持 macOS 自动安装' }
  }
  if (!env.appBundlePath) {
    return { ok: false, code: 'dev_build', error: '开发构建不能自动替换应用' }
  }
  if (!fs.existsSync(opts.zipPath)) {
    return { ok: false, code: 'not_downloaded', error: '更新包不存在，请重新下载' }
  }
  const dir = updateDir(env)
  const stamp = String(env.now ? env.now() : Date.now())
  const extractDir = path.join(dir, `extract-${stamp}`)
  try {
    fs.rmSync(extractDir, { recursive: true, force: true })
    fs.mkdirSync(extractDir, { recursive: true })
  } catch (e) {
    return { ok: false, code: 'fs_error', error: `无法创建解压目录：${errText(e)}` }
  }
  opts.onProgress?.({ phase: 'extracting' })
  const run = runImpl(env)
  const x = await run('/usr/bin/ditto', ['-x', '-k', opts.zipPath, extractDir], { timeoutMs: 240_000 })
  if (x.code !== 0) {
    return { ok: false, code: 'extract_failed', error: `解压失败：${tailOf(x.stderr || x.stdout)}` }
  }
  let appName = ''
  try {
    appName = fs.readdirSync(extractDir).find((n) => n.endsWith('.app')) ?? ''
  } catch { /* 下面统一报错 */ }
  if (!appName) {
    return { ok: false, code: 'extract_failed', error: '更新包里没有 .app 应用' }
  }
  const newApp = path.join(extractDir, appName)
  // 二次校验：安装包里真实的版本号必须等于目标版本（防错包/陈旧缓存）
  const ver = await readBundleVersion(env, newApp)
  if (!ver) {
    return { ok: false, code: 'artifact_version_unknown', error: '无法读取更新包里的版本信息' }
  }
  const want = normalizeVersion(opts.version)
  if (compareVersions(ver, want) !== 0) {
    return { ok: false, code: 'artifact_version_mismatch', error: `更新包版本 ${ver} 与目标版本 ${want} 不一致` }
  }
  const target = env.appBundlePath
  if (!dirWritable(path.dirname(target))) {
    return {
      ok: false,
      code: 'install_not_writable',
      error: `没有写入 ${path.dirname(target)} 的权限，无法替换 ${path.basename(target)}`,
    }
  }
  const logPath = path.join(dir, `install-${stamp}.log`)
  const scriptPath = path.join(dir, `install-${stamp}.sh`)
  const script = buildInstallScript({
    pid: env.pid ?? process.pid,
    targetBundle: target,
    newApp,
    logPath,
    extractDir,
    zipPath: opts.zipPath,
  })
  try {
    fs.writeFileSync(scriptPath, script, { mode: 0o755 })
  } catch (e) {
    return { ok: false, code: 'fs_error', error: `写入安装脚本失败：${errText(e)}` }
  }
  opts.onProgress?.({ phase: 'installing' })
  return { ok: true, scriptPath, newAppPath: newApp, targetBundle: target }
}

/** 启动换包脚本（脱离父进程）。成功后调用方应尽快退出应用。 */
export function startInstall(env: UpdateEnv, scriptPath: string): { ok: boolean; error?: string } {
  try {
    const fn = env.spawnImpl ?? spawn
    const child = fn('/bin/sh', [scriptPath], { detached: true, stdio: 'ignore' })
    child.unref()
    return { ok: true }
  } catch (e) {
    return { ok: false, error: errText(e) }
  }
}

/** 清理遗留的旧解压目录/脚本/旧 zip（保留 keepZip）。失败忽略（清理不是功能路径）。 */
export function cleanupStale(env: UpdateEnv, keepZip?: string): void {
  const dir = updateDir(env)
  let entries: string[]
  try {
    entries = fs.readdirSync(dir)
  } catch {
    return
  }
  const keep = keepZip ? path.basename(keepZip) : ''
  for (const name of entries) {
    if (name === keep) continue
    if (/^extract-/.test(name) || /^install-\d+\.(sh|log)$/.test(name) || /\.zip(\.part)?$/.test(name)) {
      try {
        fs.rmSync(path.join(dir, name), { recursive: true, force: true })
      } catch { /* 忽略 */ }
    }
  }
}

function errText(e: unknown): string {
  if (e instanceof Error) {
    // Node/undici 的 fetch 失败只把 "fetch failed" 放在 message，真正原因（DNS 解析
    // 失败 / 连接超时 / 代理拒绝）在 cause 里 —— 不展开的话用户只看到「fetch failed」，
    // 没法判断该查网络还是查代理。
    const cause = (e as { cause?: unknown }).cause
    if (cause instanceof Error) {
      const code = String((cause as { code?: unknown }).code ?? '').trim()
      const detail = [code, cause.message].filter(Boolean).join(': ')
      if (detail && !e.message.includes(detail)) return `${e.message}（${detail}）`
    }
    return e.message
  }
  return String(e ?? 'unknown error')
}

function tailOf(s: string, max = 300): string {
  const t = String(s ?? '').trim().replace(/\s+/g, ' ')
  return t.length > max ? `…${t.slice(-max)}` : t
}
