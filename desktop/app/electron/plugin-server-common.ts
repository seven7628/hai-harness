// plugin-server-common.ts —— web.start 的纯函数（不 import electron，可在 Node 里单测）。
//
// 这里放四件容易写错、且错了只在真机才暴露的事：
//   1. cwd 的 realpath 边界（相对路径不能借软链逃出插件目录；绝对路径是显式逃生门）；
//   2. 子进程的最小环境（不能把应用进程的 API key / electron 变量整套交给插件服务）；
//   3. 探活 URL 的字符串拼接（不能把 health 拼成另一个 origin）；
//   4. 复用「已在跑的服务」之前判新鲜度（旧进程 = 旧代码，见 staleServerReason）。
import fs from 'node:fs'
import path from 'node:path'
import { augmentPathWithNode, augmentPathWithLocalBin } from './node-path'

/** spawn 到就绪的缺省上限（与 bridge 的 surfaceWebStartDefaultTimeoutMS 同值）。 */
export const DEFAULT_SERVER_TIMEOUT_MS = 20000

const POSIX_ENV_KEYS = ['PATH', 'HOME', 'USER', 'LOGNAME', 'TMPDIR', 'TMP', 'TEMP', 'LANG', 'LC_ALL', 'LC_CTYPE', 'SHELL']
const WIN_ENV_KEYS = [
  'PATH', 'PATHEXT', 'SystemRoot', 'COMSPEC', 'TEMP', 'TMP',
  'USERPROFILE', 'APPDATA', 'LOCALAPPDATA', 'HOMEDRIVE', 'HOMEPATH', 'NUMBER_OF_PROCESSORS',
]

/**
 * baseServerEnv 给插件服务的最小环境。
 *
 * 为什么不直接 `{...process.env}`：Electron/宿主进程里可能有 provider key、bridge token、
 * 调试开关；一个 manifest 的 start 命令就能把它们读走。MCP server 的 env 也是「配置什么
 * 给什么」，这里沿用同一口径：PATH/HOME 等启动必需项 + manifest.start.env 显式覆盖。
 */
export function baseServerEnv(src: NodeJS.ProcessEnv = process.env): Record<string, string> {
  const keys = process.platform === 'win32' ? WIN_ENV_KEYS : POSIX_ENV_KEYS
  const out: Record<string, string> = {}
  for (const k of keys) {
    const v = src[k]
    if (typeof v === 'string' && v) out[k] = v
  }
  return out
}

/**
 * serverSpawnEnv 在最小环境上补 Node 探测路径。
 *
 * 为什么必须补：打包后的桌面 App 由 Finder/Dock 启动时继承的是 launchd 最小 PATH
 * （/usr/bin:/bin:…），不含 Homebrew/nvm/fnm 的 node。内置面板插件（如上下文洞察）
 * 的 web.start 是 `node server.mjs`，不补就固定 `spawn node ENOENT`；bridgeEnv 早已
 * 为 Go bridge 补过同一条候选（见 node-path.ts），插件服务漏了这一步。
 * 只在 PATH 上没有 node 时前插探测到的 bin 目录，用户/插件显式给的 PATH 优先。
 */
export function serverSpawnEnv(
  manifestEnv: Record<string, string> = {},
  src: NodeJS.ProcessEnv = process.env,
  opts?: { home?: string; platform?: NodeJS.Platform },
): Record<string, string> {
  const env = { ...baseServerEnv(src), ...manifestEnv }
  const augmented = augmentPathWithNode(env.PATH, opts)
  if (augmented && augmented !== env.PATH) env.PATH = augmented
  const withLocalBin = augmentPathWithLocalBin(env.PATH, opts)
  if (withLocalBin && withLocalBin !== env.PATH) env.PATH = withLocalBin
  return env
}

/**
 * resolveServerCwd 把 manifest.start.cwd 解析成真实目录。
 *
 * 相对路径：必须在插件目录内（realpath 后再比一次，挡软链逃逸），且任何 `..` 段直接拒
 * （与安装期同一口径，运行期不放宽）。绝对路径：显式允许（React 源码常在另一个仓库），
 * 但仍然要求存在且是目录。
 */
export function resolveServerCwd(pluginDir: string, cwd?: string): string {
  const raw = String(cwd ?? '').trim()
  const realPlugin = fs.realpathSync(pluginDir)
  if (!raw) return realPlugin
  if (!path.isAbsolute(raw)) {
    if (raw.replace(/\\/g, '/').split('/').includes('..')) throw new Error(`cwd 不许上跳（..）：${raw}`)
  }
  const dir = path.isAbsolute(raw) ? path.resolve(raw) : path.resolve(realPlugin, raw)
  const real = fs.realpathSync(dir)
  if (!fs.statSync(real).isDirectory()) throw new Error(`cwd 不是目录：${dir}`)
  if (!path.isAbsolute(raw)) {
    const rel = path.relative(realPlugin, real)
    if (rel === '..' || rel.startsWith('..' + path.sep) || path.isAbsolute(rel)) {
      throw new Error(`cwd 经软链逃出了插件目录：${raw}`)
    }
  }
  return real
}

/** joinHealthUrl 探活地址：与渲染层 appUrlOf 同一套字符串拼接，不解析 path。 */
export function joinHealthUrl(base: string, health?: string): string {
  const b = String(base ?? '').trim().replace(/\/+$/, '')
  const h = String(health ?? '').trim().replace(/^\/+/, '')
  return h ? `${b}/${h}` : `${b}/`
}

/** 终端/框架输出里的 ANSI 颜色不进入宿主错误态（否则日志是一屏转义码）。 */
export function stripAnsi(s: string): string {
  // eslint-disable-next-line no-control-regex
  return String(s ?? '').replace(/\u001b\[[0-9;]*m/g, '')
}

/** timeout_ms 的缺省/夹取（安装期已判死非法值；运行期只做 0 → 默认）。 */
export function serverTimeoutMs(ms?: number): number {
  return typeof ms === 'number' && Number.isFinite(ms) && ms > 0 ? Math.min(ms, 60000) : DEFAULT_SERVER_TIMEOUT_MS
}

/** 一行日志的清洗：去 ANSI、去尾空白；空行保留（堆栈可读）。 */
export function cleanLogLine(line: string): string {
  return stripAnsi(line).replace(/\r$/, '').trimEnd()
}

/**
 * serverSig 服务身份：url + start + **内容修订**。
 *
 * 修订是 identity 的一部分，因为服务端代码（server.mjs）只在进程启动时加载：只按
 * url/start 缓存，「改了代码 → 重开标签」永远不会重启进程，看到的一直是启动时那份
 * 代码（2026-12-01 报障的直接原因）。
 */
export function serverSig(web: { url: string; start?: unknown }, revision = ''): string {
  return JSON.stringify({ url: web.url, start: web.start ?? null, revision })
}

/**
 * pickEntryScript 从 web.start 里挑出「服务真正跑的那个脚本」：第一个不是开关的 args
 * （`node --inspect server.mjs` 取 server.mjs），相对 cwd 解析，且必须是真实文件。
 *
 * 挑不出来（`npm run dev`、`node -e '...'`）返回 undefined —— 那时无从判断新鲜度，
 * 调用方跳过检查，不要拿猜的去报错。
 */
export function pickEntryScript(args: string[] | undefined, cwd: string): string | undefined {
  for (const raw of args ?? []) {
    const a = String(raw ?? '').trim()
    if (!a || a.startsWith('-')) continue
    const p = path.isAbsolute(a) ? a : path.resolve(cwd, a)
    try {
      if (fs.statSync(p).isFile()) return p
    } catch {
      /* 不是文件：端口号、`-e` 的代码串、`run`/`dev` 这类子命令 —— 看下一个 */
    }
  }
  return undefined
}

/** 插件 /health 里与本文件有关的部分（两个字段都可选，缺了就不做判定）。 */
export interface ServerHealthInfo {
  pid?: number
  /** 进程启动时刻（ISO 8601；模板里用 `Date.now() - process.uptime()*1000` 算） */
  startedAt?: string
}

/**
 * staleServerReason 判断一个**复用的外部服务**跑的是不是当前代码。
 *
 * 为什么需要：`dev` 软链让面板静态文件随改随生效，但 `server.mjs` 是**服务端**代码，
 * 只在进程重启时重新加载。端口上若有上一轮宿主留下的（或用户自己起的）进程，探活
 * 永远是通的 —— 宿主会年复一年地复用它，插件作者看到的是「代码明明改了、面板还是
 * 旧数」（2026-12-01 报障：KPI 一直 $0.00）。health 报的 startedAt 早于入口脚本 mtime
 * ⇒ 这个进程在改动之前就起来了，它不可能热加载，必须说出来而不是静默复用。
 *
 * 宿主自己 spawn 的进程不走这里：内容修订变了会 stopPluginServer 重启，不需要用
 * mtime 猜。toleranceMs 留给写入与时钟抖动。
 */
export function staleServerReason(
  info: ServerHealthInfo | undefined,
  entryPath: string | undefined,
  entryMtimeMs: number | undefined,
  toleranceMs = 2000,
): string | undefined {
  if (!info || !entryPath || !entryMtimeMs) return undefined
  const startedAt = Date.parse(String(info.startedAt ?? ''))
  if (!Number.isFinite(startedAt)) return undefined
  if (entryMtimeMs <= startedAt + toleranceMs) return undefined
  const pid = Number.isFinite(info.pid) && info.pid ? `pid ${info.pid}` : 'pid 未知'
  return (
    `端口上的服务不是本次宿主拉起的（${pid}，${fmtServerTime(startedAt)} 启动），` +
    `而 ${path.basename(entryPath)} 在那之后改过（${fmtServerTime(entryMtimeMs)}）—— ` +
    '它不会热加载，页面拿到的还是旧代码。结束那个进程后点重试，或让它由宿主拉起。'
  )
}

/** 本地时间、不带秒：错误态里给人看的时间戳（`2026-12-01 04:34`）。 */
function fmtServerTime(ms: number): string {
  const d = new Date(ms)
  const p = (n: number): string => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}
