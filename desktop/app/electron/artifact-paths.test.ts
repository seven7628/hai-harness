// artifact-paths.test.ts — 全局产物库路径的纯逻辑单测（node:test，**不启动 Electron**）。
//
// 为什么这份必须存在：
//   ① 根的口径是主进程与 bridge 之间**唯一的隐式契约**（两边各算一次，算不一致就会出现
//      "封面写到 A、快照读 B"这种没人报错的症状）；
//   ② realpath 闸是防软链逃逸的唯一一处，写松了等于给截图/落盘开了一个任意路径口子；
//   ③ `..` / 相对路径 / 空 HOME 这些边角在集成里几乎测不到（真实 HOME 恒存在）。
//
// 运行：esbuild bundle 后 node --test（见 package.json test:artifact-paths）。

import { test, after } from 'node:test'
import assert from 'node:assert/strict'
import * as fs from 'node:fs'
import * as os from 'node:os'
import * as path from 'node:path'
import {
  ARTIFACTS_DIR_ENV,
  artifactsRoot,
  artifactsRootForHome,
  artifactsRootFrom,
  artifactsSnapshotsDir,
  artifactsVersionDir,
  assertRealPathInside,
  isInsideDir,
} from './artifact-paths.ts'

const tmpDirs: string[] = []
function tmpDir(tag: string): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), `art-paths-${tag}-`))
  tmpDirs.push(dir)
  return dir
}
const originalEnv = process.env[ARTIFACTS_DIR_ENV]
const originalHome = process.env.HOME
after(() => {
  for (const dir of tmpDirs) fs.rmSync(dir, { recursive: true, force: true })
  if (originalEnv === undefined) delete process.env[ARTIFACTS_DIR_ENV]
  else process.env[ARTIFACTS_DIR_ENV] = originalEnv
  if (originalHome === undefined) delete process.env.HOME
  else process.env.HOME = originalHome
})

test('artifactsRootForHome：<home>/.go-code/artifacts；空 home 回空串（不产生相对路径）', () => {
  assert.equal(artifactsRootForHome('/Users/alice'), '/Users/alice/.go-code/artifacts')
  assert.equal(artifactsRootForHome('  '), '')
  assert.equal(artifactsRootForHome(''), '')
})

test('artifactsRootFrom：HAI_ARTIFACTS_DIR 优先（去空白、转绝对），否则 home 派生', () => {
  const dir = tmpDir('env')
  assert.equal(artifactsRootFrom({ [ARTIFACTS_DIR_ENV]: ` ${dir} ` }, '/Users/alice'), dir)
  assert.equal(artifactsRootFrom({ [ARTIFACTS_DIR_ENV]: '' }, '/Users/alice'), '/Users/alice/.go-code/artifacts')
  assert.equal(artifactsRootFrom({}, '/Users/alice'), '/Users/alice/.go-code/artifacts')
  // 相对路径按 cwd 转绝对：根一旦随 cwd 漂移就是"另一个库"。
  assert.equal(artifactsRootFrom({ [ARTIFACTS_DIR_ENV]: 'rel/lib' }, '/h'), path.resolve('rel/lib'))
})

test('artifactsRoot：与 bridge 的 DefaultGlobalRoot 同源（env → HOME/.go-code/artifacts）', () => {
  const home = tmpDir('home')
  process.env.HOME = home
  delete process.env[ARTIFACTS_DIR_ENV]
  assert.equal(artifactsRoot(), path.join(home, '.go-code', 'artifacts'))
  const dir = tmpDir('override')
  process.env[ARTIFACTS_DIR_ENV] = dir
  assert.equal(artifactsRoot(), dir)
  // 空 HOME 且无 env：回空串，调用方必须回显式错误（不是写到一个叫 "" 的地方）。
  process.env.HOME = ''
  delete process.env[ARTIFACTS_DIR_ENV]
  assert.equal(artifactsRoot(), '')
})

test('artifactsVersionDir / artifactsSnapshotsDir：<root>/<id>/v<N>[/snapshots]', () => {
  const root = '/tmp/global-artifacts'
  assert.equal(artifactsVersionDir(root, 'art_0123abcd', 3), '/tmp/global-artifacts/art_0123abcd/v3')
  assert.equal(artifactsSnapshotsDir(root, 'art_0123abcd', 3), '/tmp/global-artifacts/art_0123abcd/v3/snapshots')
})

test('isInsideDir：含自身、拒绝 .. 与绝对相对路径；前缀相同但不是子目录的不算', () => {
  assert.equal(isInsideDir('/a/b', '/a/b'), true)
  assert.equal(isInsideDir('/a/b', '/a/b/c/d.html'), true)
  assert.equal(isInsideDir('/a/b', '/a/bc/d.html'), false)
  assert.equal(isInsideDir('/a/b', '/a/b/../c'), false)
  assert.equal(isInsideDir('/a/b', '/etc/passwd'), false)
})

test('assertRealPathInside：根内放行（不存在的尾段也行），根外/软链逃逸都拒', async () => {
  const root = tmpDir('gate')
  fs.mkdirSync(path.join(root, 'landing'), { recursive: true })
  fs.writeFileSync(path.join(root, 'landing', 'index.html'), '<html></html>')

  // 已存在的文件
  await assertRealPathInside(root, path.join(root, 'landing', 'index.html'))
  // 还没建的版本目录（cover.png / snapshots/ 首次生成时就是这样）
  await assertRealPathInside(root, path.join(root, 'art_0123abcd', 'v3', 'cover.png'))
  // 字面在根外
  await assert.rejects(() => assertRealPathInside(root, '/etc/passwd'), /越出全局产物库/)
  // 字面 `..` 想逃出去
  await assert.rejects(() => assertRealPathInside(root, path.join(root, '..', 'escape.png')), /越出全局产物库/)
  // 软链逃逸：字面在根内、真实目标在根外
  const outside = tmpDir('outside')
  fs.writeFileSync(path.join(outside, 'secret.png'), 'x')
  fs.symlinkSync(path.join(outside, 'secret.png'), path.join(root, 'sneaky.png'))
  await assert.rejects(() => assertRealPathInside(root, path.join(root, 'sneaky.png')), /软链越出全局产物库/)
  // 根自身不可用 → 明确报错（不是静默放行）
  await assert.rejects(() => assertRealPathInside(path.join(root, 'nope'), path.join(root, 'nope', 'x.png')), /根不可用/)
})
