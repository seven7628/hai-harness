// electron/platform/supervisor.ts — Open Artifact daemon 的复用/拉起/停止（P0-03）。
//
// 这一层只做三件事：找到或拉起 `open-artifact.mjs daemon`、确认它**真的能用**、在 App
// 退出时只停**自己 fork 的那个**。
//
// 两条纪律（都是踩过坑的形状）：
//
// 1. 「端口能连」不等于「是我们的 daemon」。判据必须是
//    `GET /__open-artifact/health` → 200 且 `body.openArtifact === 1`。用户机器上可能有
//    0.16 的老 daemon、别家 dev server、上次崩溃留下的半开端口；连错服务的症状是
//    「视图一直白屏 / 每条 RPC 都 404」，比启动失败难查一个数量级。
//
// 2. 版本只认 0.17.x：
//      · 0.16 及更老 → SIGTERM 停掉，启自己的（我们知道它是什么，也知道它没有
//        view ticket / 新工具）；
//      · >= 0.18 → **绝不杀**，报 `newer_daemon`。新版本的 daemon 可能有我们不知道的
//        状态（正在写文件、有人挂在上面），能杀旧版本不代表能杀新版本；让用户决定
//        「升级 HAI」还是「关掉别的 Open Artifact」。
//
// 纯函数（版本 / daemon.json / 路径 / env / 失败文案）全部与 electron 无关，`supervisor-test.ts`
// 在纯 Node 里跑。electron 只在真要 fork 或取 app 路径时才 `require`——与 media-protocol.ts
// 同一取舍（测试不启动 Electron）。这也是本文件不用顶层 `import { app } from 'electron'` 的原因。
import { createWriteStream, existsSync, mkdirSync, readFileSync } from 'node:fs'
import * as net from 'node:net'
import * as os from 'node:os'
import { join } from 'node:path'
import type { UtilityProcess } from 'electron'

/** `<home>/daemon.json`：daemon 自己写的握手文件（端口 / token / pid / 版本）。 */
export interface DaemonFile {
  port: number
  token: string
  pid: number
  version: string
}

/** supervisor 的对外状态。`ready` 之后经 `platform:status` 交给 renderer（不含 token）。 */
export type DaemonState =
  | { kind: 'idle' }
  | { kind: 'probing' }
  | { kind: 'starting' }
  | { kind: 'ready'; home: string; port: number; token: string; version: string; pid: number }
  | { kind: 'failed'; code: string; message: string; fix?: string }

export const HEALTH_TIMEOUT_MS = 1_000
export const START_TIMEOUT_MS = 15_000
export const STOP_TIMEOUT_MS = 8_000
/** 老版本 daemon（0.16）被 SIGTERM 之后最多等这么久，超时就不再等它（不再重试杀）。 */
export const OLD_DAEMON_WAIT_MS = 5_000
const POLL_MS = 150

/** 只认 0.17.x：0.16 没有 view ticket / 新工具；0.18 未验证（且不许我们杀）。 */
export const SUPPORTED_FLOOR = '0.17.0'
export const SUPPORTED_CEILING = '0.18.0'

// —— 纯函数（supervisor-test.ts 直接跑这一段，不需要 Electron） ——

/**
 * 平台的 home 目录：`OPEN_ARTIFACT_HOME` 优先（空/空白串视为未设置），否则
 * `~/.agents/open-artifact`。`homeDir` 与 `env` 可注入，所以这是个纯函数。
 */
export function openArtifactHome(env: NodeJS.ProcessEnv = process.env, homeDir?: string): string {
  const override = env.OPEN_ARTIFACT_HOME?.trim()
  if (override) return override
  return join(homeDir ?? defaultHomeDir(), '.agents', 'open-artifact')
}

export function daemonFilePath(home: string): string {
  return join(home, 'daemon.json')
}

export function daemonLogPath(home: string): string {
  return join(home, 'logs', 'daemon.out')
}

/**
 * runtime 目录：packaged 时在 `process.resourcesPath/open-artifact`（extraResources，**在
 * asar 之外**——utilityProcess 无法从 asar 里 fork 一个 .mjs）；dev 时在仓库的
 * `resources/open-artifact`。
 */
export function runtimeDirFor(
  opts: { isPackaged: boolean; resourcesPath: string; appPath: string },
  /** 测试/自定义安装位：e2e 从 e2e/native 启动时 appPath 不是应用根，必须能显式指定。 */
  override: string | undefined = process.env.HAI_PLATFORM_RUNTIME_DIR,
): string {
  if (override) return override
  return opts.isPackaged
    ? join(opts.resourcesPath, 'open-artifact')
    : join(opts.appPath, 'resources', 'open-artifact')
}

export function parseDaemonFile(raw: string): DaemonFile | null {
  try {
    const v = JSON.parse(raw) as Partial<DaemonFile>
    if (!Number.isInteger(v.port) || v.port! <= 0 || v.port! > 65535) return null
    if (typeof v.token !== 'string' || v.token.length < 16) return null
    if (!Number.isInteger(v.pid) || v.pid! <= 0) return null
    if (typeof v.version !== 'string' || v.version.length === 0) return null
    // 只回这四个字段：daemon.json 里的其它键（未来版本可能加）不该顺着 `as DaemonFile`
    // 流进 ready 状态，再经 platform:status 递到 renderer。
    return { port: v.port!, token: v.token, pid: v.pid!, version: v.version }
  } catch {
    return null
  }
}

/** 逐段比数字；缺段按 0。`0.17` 视作 `0.17.0`。 */
export function versionAtLeast(version: string, floor: string): boolean {
  const a = version.split('.').map(Number)
  const b = floor.split('.').map(Number)
  for (let i = 0; i < 3; i++) {
    if ((a[i] ?? 0) !== (b[i] ?? 0)) return (a[i] ?? 0) > (b[i] ?? 0)
  }
  return true
}

export function isSupportedVersion(version: string): boolean {
  return versionAtLeast(version, SUPPORTED_FLOOR) && !versionAtLeast(version, SUPPORTED_CEILING)
}

/** 比我们的天花板还新：不许杀，只报 `newer_daemon`。 */
export function isNewerDaemon(version: string): boolean {
  return versionAtLeast(version, SUPPORTED_CEILING)
}

/** health 的响应体判据（故意只认字面量 1：`"1"` / `true` 都不是我们的协议）。 */
export function healthBodyOk(body: unknown): boolean {
  return typeof body === 'object' && body !== null && (body as { openArtifact?: unknown }).openArtifact === 1
}

/**
 * `daemon.json` 可能是被手动改过的（doctor / 用户排查）。校验字段缺失就返回 null，
 * 让调用方走「当没有 daemon」这条路；绝不把半截数据当成可用状态。
 */
export function readDaemonFile(file: string): DaemonFile | null {
  try {
    return parseDaemonFile(readFileSync(file, 'utf8'))
  } catch {
    return null
  }
}

/**
 * 子进程 env：固定 home 与 node-children 策略，并**删掉** `ELECTRON_RUN_AS_NODE`。
 *
 * 最后一个尤其重要：从 IDE / 某些启动器里拉起的 Electron 会带上这个变量，utilityProcess
 * 继承它之后 daemon 会以「纯 node 模式」跑，`process.parentPort` 与 Electron 注入的入口
 * 全部消失 —— 症状是「进程起来了，但永远不写 daemon.json」。
 */
export function daemonEnv(base: NodeJS.ProcessEnv, home: string): Record<string, string> {
  const env: Record<string, string> = {}
  for (const [k, v] of Object.entries(base)) if (typeof v === 'string') env[k] = v
  env.OPEN_ARTIFACT_HOME = home
  env.OPEN_ARTIFACT_NODE_CHILDREN = 'threads'
  delete env.ELECTRON_RUN_AS_NODE
  return env
}

/** 失败状态的唯一构造点：保证 code 是机器可读的、message 里带日志路径（用户要能自己看）。 */
export function failureState(code: string, message: string, fix?: string): DaemonState {
  return fix ? { kind: 'failed', code, message, fix } : { kind: 'failed', code, message }
}

/** `process.kill(pid, 0)`：EPERM 说明进程活着但不归我们管 —— 仍然算活着。 */
export function isProcessAlive(pid: number): boolean {
  if (!Number.isInteger(pid) || pid <= 0) return false
  try {
    process.kill(pid, 0)
    return true
  } catch (e) {
    return (e as NodeJS.ErrnoException).code === 'EPERM'
  }
}

export async function waitGone(pid: number, timeoutMs: number): Promise<boolean> {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    if (!isProcessAlive(pid)) return true
    await sleep(100)
  }
  return !isProcessAlive(pid)
}

/**
 * health（1s 超时）。`signal` 用来在 App 退出 / 用户取消时提前放弃——注意它**不能**直接
 * 复用外部的 AbortSignal 给 fetch：超时的 abort 与取消的 abort 要有各自的语义，
 * 这里用一个内部 controller 串起来。
 */
export async function health(port: number, signal?: AbortSignal): Promise<boolean> {
  if (!Number.isInteger(port) || port <= 0 || port > 65535) return false
  if (signal?.aborted) return false
  const ctl = new AbortController()
  const timer = setTimeout(() => ctl.abort(), HEALTH_TIMEOUT_MS)
  const onAbort = (): void => ctl.abort()
  signal?.addEventListener('abort', onAbort, { once: true })
  try {
    const res = await fetch(`http://127.0.0.1:${port}/__open-artifact/health`, { signal: ctl.signal })
    if (!res.ok) return false
    const body: unknown = await res.json().catch(() => null)
    return healthBodyOk(body)
  } catch {
    return false
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', onAbort)
  }
}

// —— runtime：这一半才会碰 electron ——

type ElectronApi = typeof import('electron')

function electron(): ElectronApi {
  return require('electron') as ElectronApi
}

function defaultHomeDir(): string {
  try {
    return electron().app.getPath('home')
  } catch {
    // 纯 Node（测试 / doctor 脚本）里没有 app：退回 OS home，语义相同。
    return os.homedir()
  }
}

let child: UtilityProcess | null = null
let state: DaemonState = { kind: 'idle' }
let inflight: Promise<DaemonState> | null = null

/** 当前状态（`platform:status` 用）。 */
export function getDaemonState(): DaemonState {
  return state
}

export interface EnsureDaemonOptions {
  /** 覆盖 home（测试 / `OPEN_ARTIFACT_HOME` 已够用，这里留一个显式入口）。 */
  home?: string
  signal?: AbortSignal
}

/**
 * 保证有一个可用的 daemon。单飞（同一时刻只有一个 ensure 在跑）：两个 IPC 同时触发
 * 时绝不能 fork 两个 daemon —— 第二个会 bind 失败，然后写出一份 pid 指向死进程的
 * daemon.json，把下一次启动也带坏。
 */
export async function ensureDaemon(opts: EnsureDaemonOptions = {}): Promise<DaemonState> {
  if (inflight) return inflight
  const run = runEnsure(opts)
  const tracked: Promise<DaemonState> = run.then(
    (s) => {
      inflight = null
      return s
    },
    (e: unknown) => {
      inflight = null
      throw e
    },
  )
  inflight = tracked
  return tracked
}

async function runEnsure(opts: EnsureDaemonOptions): Promise<DaemonState> {
  const home = opts.home?.trim() || openArtifactHome()
  const file = daemonFilePath(home)
  const logPath = daemonLogPath(home)

  // 0) 已经是 ready 且还是同一个 home、还活着：直接用，不重读文件。
  if (state.kind === 'ready' && state.home === home && (await health(state.port, opts.signal))) return state

  state = { kind: 'probing' }

  // 1) 已有 daemon
  const existing = readDaemonFile(file)
  if (existing) {
    if (await health(existing.port, opts.signal)) {
      if (isSupportedVersion(existing.version)) {
        state = { kind: 'ready', home, ...existing }
        return state
      }
      if (isNewerDaemon(existing.version)) {
        // 不许杀（见文件头）。让用户决定：升级 App，或者关掉别的 Open Artifact。
        state = failureState(
          'newer_daemon',
          `正在运行的 daemon 版本 ${existing.version} 比本 App 支持的 0.17.x 新`,
          '请升级 HAI，或关闭其他正在运行的 Open Artifact 后重试',
        )
        return state
      }
      // 0.16 及更老：停掉再启自己的。杀失败也无所谓 —— 后面 bind 失败会以超时报出来。
      try {
        process.kill(existing.pid, 'SIGTERM')
      } catch {
        /* 已经没了 */
      }
      await waitGone(existing.pid, OLD_DAEMON_WAIT_MS)
    } else if (await portInUse(existing.port)) {
      // 端口能连，但 health 不认：不是我们的 daemon。不杀（可能是别人的服务）。
      state = failureState(
        'port_conflict',
        `端口 ${existing.port} 被其他程序占用（health 不是 Open Artifact）`,
        '关闭占用该端口的程序后重试；必要时可删除 daemon.json',
      )
      return state
    }
  }

  // 2) 启动自己的
  //    先收掉上一次自己 fork 过、现在不健康的进程：它占着端口，新进程会 bind 失败；
  //    而 `child` 指针一被覆盖，那个进程就再没人管（stopDaemon 也停不掉它）。
  if (child) await stopDaemon()
  const entry = join(currentRuntimeDir(), 'scripts', 'open-artifact.mjs')
  if (!existsSync(entry)) {
    state = failureState(
      'runtime_missing',
      `缺少 Open Artifact 运行时：${entry}`,
      '运行时随包分发（extraResources，必须在 asar 之外）；请重新安装 HAI',
    )
    return state
  }
  try {
    mkdirSync(join(home, 'logs'), { recursive: true })
  } catch (e) {
    state = failureState('home_unwritable', `无法创建 ${join(home, 'logs')}：${(e as Error).message}`, '检查目录权限或用 OPEN_ARTIFACT_HOME 换一个位置')
    return state
  }

  const log = createWriteStream(logPath, { flags: 'a' })
  log.on('error', () => {
    /* 日志写不进去不该拖垮启动：daemon 自己还有自己的 stdout */
  })

  state = { kind: 'starting' }
  // `state` 会在 exit 回调里被改写；用显式标志把「子进程已死」告诉轮询循环
  // （TS 的控制流分析看不到闭包里的赋值，直接比 state.kind 会被判成恒 false）。
  let childExited = false
  const proc = electron().utilityProcess.fork(entry, ['daemon', 'run'], {
    env: daemonEnv(process.env, home),
    stdio: 'pipe',
    serviceName: 'Open Artifact',
  })
  child = proc
  proc.stdout?.pipe(log)
  proc.stderr?.pipe(log)
  proc.once('exit', (code) => {
    if (child === proc) child = null
    log.end()
    if (state.kind === 'ready') {
      // 活过一段之后才死的（OOM / 用户 kill）：回到 idle，让下一次 ensure 重新探活 + 重启。
      state = { kind: 'idle' }
      return
    }
    childExited = true
    if (state.kind !== 'failed') {
      state = failureState(
        'daemon_exited',
        `daemon 在启动过程中退出（code ${code}），日志：${logPath}`,
        `打开日志：${logPath}`,
      )
    }
  })

  // 3) 轮询 daemon.json + health，15s 封顶
  const deadline = Date.now() + START_TIMEOUT_MS
  while (Date.now() < deadline) {
    if (opts.signal?.aborted) {
      state = failureState('aborted', `启动已取消，日志：${logPath}`)
      return state
    }
    await sleep(POLL_MS)
    // 子进程已经退出（且写了 failed）：不必等满 15s —— 用户等的是「失败」不是「超时」。
    if (childExited) return state
    const parsed = readDaemonFile(file)
    if (!parsed) continue
    if (await health(parsed.port, opts.signal)) {
      state = { kind: 'ready', home, ...parsed }
      return state
    }
  }
  if (childExited) return state
  state = failureState(
    'daemon_timeout',
    `daemon 在 ${START_TIMEOUT_MS / 1000}s 内没有就绪，日志：${logPath}`,
    `打开日志：${logPath}`,
  )
  return state
}

/**
 * 退出顺序（§2.5）：关产物视图 → 停 Harness → 停 daemon。这里只做最后一棒。
 * 只停**自己 fork 的**：别人的 daemon（复用的那个）我们既没有它的生命周期，也不该带走
 * 它 —— 用户可能还有别的客户端挂在上面。
 */
export async function stopDaemon(): Promise<void> {
  const proc = child
  if (!proc) return
  child = null
  if (state.kind === 'ready' || state.kind === 'starting' || state.kind === 'probing') state = { kind: 'idle' }
  await new Promise<void>((resolve) => {
    let settled = false
    const done = (): void => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      resolve()
    }
    // utilityProcess.kill() 在 POSIX 上就是 SIGTERM，并且会负责收尸。
    const timer = setTimeout(done, STOP_TIMEOUT_MS)
    proc.once('exit', done)
    try {
      proc.kill()
    } catch {
      done()
    }
  })
}

function currentRuntimeDir(): string {
  const { app } = electron()
  return runtimeDirFor({
    isPackaged: app.isPackaged,
    resourcesPath: process.resourcesPath,
    appPath: app.getAppPath(),
  })
}

/** 端口是否有东西在听（只用于把「被占用」和「没起来」分开报，不参与判活）。 */
async function portInUse(port: number): Promise<boolean> {
  return new Promise<boolean>((resolve) => {
    let settled = false
    const sock = net.connect({ host: '127.0.0.1', port })
    const done = (v: boolean): void => {
      if (settled) return
      settled = true
      sock.destroy()
      resolve(v)
    }
    sock.setTimeout(400, () => done(false))
    sock.once('connect', () => done(true))
    sock.once('error', () => done(false))
  })
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms))
}
