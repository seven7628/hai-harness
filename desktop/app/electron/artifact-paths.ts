// artifact-paths.ts — 全局产物库的路径坐标（主进程侧唯一实现）。
//
// 迁移口径（docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md §1）：产物源码与版本库都在
// 一个**跨工作区**的全局根下，工作区不再有 `artifacts/` 或 `.artifacts/`：
//
//   <globalRoot>/                     # 0700
//     <slug>/index.html               # 产物源码（Agent write_file / 用户文件）
//     index.json / index.journal      # 版本库索引
//     idx/ blobs/ scratch/ exports/   # 版本库内部目录
//     art_<8hex>/v<N>/...             # 版本库产物目录（含 cover.png / snapshots/）
//     LOCK
//
// 全局根 = `$HAI_ARTIFACTS_DIR`（去空白、转绝对）优先，否则 `$HOME/.go-code/artifacts`。
// 这与 bridge 的 `artifacts.DefaultGlobalRoot()` 逐字同源：E2E 把 HOME 指到临时目录时，
// 主进程与 bridge 会算出**同一个**根 —— 主进程不读真实 `~/.go-code`。
//
// 为什么放在单独模块而不是散在 main.ts / artifact-snapshot.ts：两个文件各拼一次路径，
// 迟早一处改了另一处没改（cover 写到旧根、snapshot 读新根 = "封面有、快照没有"）。
// 这里只有纯函数与一次 realpath 复核，不 import Electron，测试能在纯 Node 里跑。

import * as fsp from 'node:fs/promises'
import * as os from 'node:os'
import * as path from 'node:path'

/** 覆盖全局根的环境变量（§1：测试/便携模式；生产默认不设）。 */
export const ARTIFACTS_DIR_ENV = 'HAI_ARTIFACTS_DIR'
/** 应用配置目录名（与 bridge 的 appDataDir() 同一个约定）。 */
const APP_DIR_NAME = '.go-code'
/** 全局产物库在应用目录下的名字。 */
const ARTIFACTS_DIR_NAME = 'artifacts'

/**
 * 纯函数：home → 全局根。
 *
 * home 为空返回 ''：空 HOME 拼出来的是相对路径，会跟着 cwd 漂移 —— 同一个进程换个
 * 目录就是"另一个库"，用户会看到"产物全没了"。调用方据此回一个明确的错误。
 */
export function artifactsRootForHome(home: string): string {
  const h = String(home ?? '').trim()
  if (!h) return ''
  return path.join(h, APP_DIR_NAME, ARTIFACTS_DIR_NAME)
}

/**
 * 纯函数：`HAI_ARTIFACTS_DIR` 优先，否则 home 派生（与 bridge 的 DefaultGlobalRoot 同序）。
 *
 * 环境变量同样 TrimSpace + path.resolve：相对路径随 cwd 漂移，而库根只要变一次就是
 * 「另一个库」（索引、blob、锁全在根下）。
 */
export function artifactsRootFrom(env: Record<string, string | undefined>, home: string): string {
  const v = String(env?.[ARTIFACTS_DIR_ENV] ?? '').trim()
  if (v) return path.resolve(v)
  return artifactsRootForHome(home)
}

/** 生产入口：当前进程环境 + `os.homedir()`（每次调用都重新读，测试可临时改 env）。 */
export function artifactsRoot(): string {
  return artifactsRootFrom(process.env, os.homedir())
}

/** 版本目录 `<root>/<id>/v<N>`（cover.png、manifest.json、snapshots/ 的父目录）。 */
export function artifactsVersionDir(root: string, artifactId: string, version: number): string {
  return path.join(path.resolve(root), String(artifactId), `v${version}`)
}

/** 版本目录下的快照缓存 `<root>/<id>/v<N>/snapshots`。 */
export function artifactsSnapshotsDir(root: string, artifactId: string, version: number): string {
  return path.join(artifactsVersionDir(root, artifactId, version), 'snapshots')
}

/**
 * target 是否在 base 之内（含 base 本身）。
 *
 * 判据与 main.ts 的 isInsideDir / artifact-snapshot 的 isInsideSnapshotDir 逐字一致：
 * 先 resolve 消掉 `..` 与重复分隔符，再看相对路径不是 `..` 也不是绝对路径。
 */
export function isInsideDir(base: string, target: string): boolean {
  const rel = path.relative(path.resolve(base), path.resolve(target))
  return rel === '' || (rel !== '..' && !rel.startsWith('..' + path.sep) && !path.isAbsolute(rel))
}

/**
 * 把 target 归一成真实路径，并断言它仍在 root 的真实路径之内（防软链逃逸）。
 *
 * 为什么不能只做字符串包含判断：`<root>/landing/index.html` 可以是**指向** `/etc/passwd`
 * 的符号链接 —— 字面路径在根内，VFS 解析后在外面。渲染（截图）与落盘（cover/snapshot）
 * 都会真的按这个路径读写，所以必须在交给 Chromium / fs 之前用 realpath 复核一次。
 *
 * 目标不存在时沿父目录上溯：`<root>/<id>/v3/cover.png` 在首次生成时整个 `v3/` 都可能
 * 还没建 —— 只要**已存在的那段**是真实的、且拼回去仍在根内，就放行。
 *
 * 失败回错误（调用方转成 ENTRY_OUTSIDE / SNAPSHOT_CACHE_UNSAFE 等），不做"就近找个
 * 地方写"的兜底。
 */
export async function assertRealPathInside(root: string, target: string): Promise<string> {
  const rootAbs = path.resolve(root)
  let rootReal: string
  try {
    rootReal = await fsp.realpath(rootAbs)
  } catch {
    throw new Error(`全局产物库根不可用：${rootAbs}`)
  }
  const abs = path.resolve(target)
  if (!isInsideDir(rootAbs, abs) && !isInsideDir(rootReal, abs)) {
    throw new Error(`路径越出全局产物库：${abs}`)
  }
  // 上溯到第一个存在的祖先，再把未创建的那几段拼回去一起复核。
  const tail: string[] = []
  let probe = abs
  for (;;) {
    let real: string
    try {
      real = await fsp.realpath(probe)
    } catch {
      // 这一段还没建：记下来，上溯父目录继续（`cover.png` 首次生成时就是这样）。
      const parent = path.dirname(probe)
      if (parent === probe) throw new Error(`无法解析路径：${abs}`)
      tail.unshift(path.basename(probe))
      probe = parent
      continue
    }
    const joined = tail.length ? path.join(real, ...tail) : real
    if (!isInsideDir(rootReal, joined)) throw new Error(`路径经软链越出全局产物库：${abs}`)
    return joined
  }
}
