'use strict'

// 跑 e2e/native/seed_* 这组 Go 助手的**唯一**入口。
//
// 两条硬约束（迁移到全局产物库之后才出现的）：
//
//  1. `go build` 需要 Go 模块缓存，而模块缓存挂在**真实** HOME 下（`~/go/pkg/mod`、
//     `~/.cache/go-build`）。e2e 会把 process.env.HOME 指到临时数据根，所以构建必须用
//     原始 HOME —— 否则每次跑 e2e 都要联网重新下载模块（CI 上直接失败）。
//  2. seed **运行**时必须看到临时 HOME：全局库根 = `$HOME/.go-code/artifacts`，seed 用真实
//     HOME 跑就会写进用户自己的 `~/.go-code/artifacts`（e2e 的产物污染真实数据，反过来
//     真实数据也会让断言"列表里怎么多了几十张卡"）。
//
// 所以：构建一次（原 HOME）→ 用临时 HOME 跑二进制。`go run` 做不到这件事 —— 它把构建和
// 运行塞进一个进程，只有一个 HOME。
//
// 归属：本模块只负责"构建 + 运行 + 解析最后一行 JSON"，路径口径见 _artifacts_root.cjs。

const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const rootHelper = require('./_artifacts_root.cjs')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')

// require 本模块时（各 e2e 的顶部）process.env.HOME 还是真实的；有些文件在底部才改写它。
// os.userInfo().homedir 走的是 passwd，不读 $HOME，是最后一道保险。
function origHome() {
  return process.env.HAI_E2E_ORIG_HOME || process.env.HOME || os.homedir()
}

/** 运行 seed 时用的数据根（与 app 主进程看到的同一个）。 */
function seedHome() {
  return process.env.HAI_DATA_DIR || process.env.HOME || os.homedir()
}

/**
 * 运行根必须落在临时目录里。
 *
 * 这是本模块唯一一条"防写真实 HOME"的硬闸：seed 是**写**路径，写错了就是把测试产物塞进
 * 用户自己的 `~/.go-code/artifacts`（真实数据里混进一堆 e2e 卡片，且下一次真跑 e2e 会拿到
 * 上一轮的残留）。宁愿在这里红，也不要在用户的库上红。
 */
function assertTempHome(home) {
  if (process.env.HAI_E2E_ALLOW_REAL_HOME === '1') return
  const real = (p) => {
    const abs = path.resolve(p)
    try { return fs.realpathSync(abs) } catch { return abs }
  }
  const tmp = real(os.tmpdir())
  if (real(home).startsWith(tmp + path.sep)) return
  throw new Error(`seed 拒绝往非临时目录写：HOME=${home}（临时根 ${tmp}）`)
}

const built = new Map()

/** 构建 seed 二进制（每个进程一次），返回绝对路径。 */
function binary(tool, { home } = {}) {
  if (built.has(tool)) return built.get(tool)
  const bin = path.join(fs.mkdtempSync(path.join(os.tmpdir(), `hai-e2e-${tool}-`)), tool)
  try {
    execFileSync('go', ['build', '-o', bin, `./desktop/app/e2e/native/${tool}`], {
      cwd: REPO,
      env: { ...process.env, HOME: home || origHome() },
      stdio: ['ignore', 'pipe', 'pipe'],
    })
  } catch (e) {
    const err = new Error(`构建 ${tool} 失败：${stderrOf(e) || e.message}`)
    err.code = 'SEED_BUILD_FAILED'
    throw err
  }
  built.set(tool, bin)
  return bin
}

function stderrOf(e) {
  const buf = e && e.stderr
  return buf ? String(buf).trim() : ''
}

/**
 * 跑一个 seed，返回它打印的 JSON（最后一行；没有输出返回 {}）。
 *
 * 默认自动补 `--root <全局根>`：seed 落库的位置与断言读的位置由**同一份** _artifacts_root
 * 决定，不再靠"两边都记得改"。
 */
function run(tool, args = [], { root, home, dataDir, raw = false } = {}) {
  const bin = binary(tool, { home })
  const libRoot = root || rootHelper.root()
  const argv = [...args, '--root', libRoot]
  const runHome = dataDir || seedHome()
  assertTempHome(runHome)
  let out
  try {
    out = execFileSync(bin, argv, {
      cwd: REPO, encoding: 'utf8', env: { ...process.env, HOME: runHome }, stdio: ['ignore', 'pipe', 'pipe'],
    })
  } catch (e) {
    const err = new Error(`${tool} ${argv.join(' ')} 失败：${stderrOf(e) || e.message}`)
    err.code = 'SEED_RUN_FAILED'
    err.root = libRoot
    throw err
  }
  if (raw) return out
  const line = out.trim().split('\n').filter(Boolean).pop() || '{}'
  return JSON.parse(line)
}

module.exports = { APP, REPO, origHome, seedHome, binary, run, root: rootHelper.root }
