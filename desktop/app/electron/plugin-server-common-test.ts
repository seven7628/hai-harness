// plugin-server-common-test.ts —— web.start 纯函数的边界（cwd / env / 探活 URL）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import {
  baseServerEnv,
  joinHealthUrl,
  pickEntryScript,
  resolveServerCwd,
  serverSig,
  serverSpawnEnv,
  serverTimeoutMs,
  staleServerReason,
  stripAnsi,
} from './plugin-server-common.ts'

function mkPlugin(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'plugin-server-cwd-'))
  fs.mkdirSync(path.join(dir, 'app'), { recursive: true })
  return dir
}

test('cwd 缺省 = 插件目录；相对子目录在目录内', () => {
  const dir = mkPlugin()
  assert.equal(resolveServerCwd(dir), fs.realpathSync(dir))
  assert.equal(resolveServerCwd(dir, '.'), fs.realpathSync(dir))
  assert.equal(resolveServerCwd(dir, 'app'), path.join(fs.realpathSync(dir), 'app'))
})

test('cwd 上跳 / 软链逃逸 / 不存在都拒', () => {
  const dir = mkPlugin()
  assert.throws(() => resolveServerCwd(dir, '..'), /上跳/)
  fs.symlinkSync(os.tmpdir(), path.join(dir, 'escape'))
  assert.throws(() => resolveServerCwd(dir, 'escape'), /逃出/)
  assert.throws(() => resolveServerCwd(dir, 'missing'), /ENOENT|no such/i)
})

test('绝对 cwd 是显式逃生门（不要求位于插件目录内）', () => {
  const dir = mkPlugin()
  const outside = fs.mkdtempSync(path.join(os.tmpdir(), 'plugin-server-outside-'))
  assert.equal(resolveServerCwd(dir, outside), fs.realpathSync(outside))
})

test('最小环境不含宿主的 SECRET / ELECTRON_*，manifest env 可覆盖', () => {
  const env = baseServerEnv({ PATH: '/bin', HOME: '/home/u', SECRET_TOKEN: 'x', ELECTRON_RUN_AS_NODE: '1' } as NodeJS.ProcessEnv)
  assert.equal(env.SECRET_TOKEN, undefined)
  assert.equal(env.ELECTRON_RUN_AS_NODE, undefined)
  assert.equal(env.PATH, '/bin')
  assert.equal(env.HOME, '/home/u')
})

test('serverSpawnEnv：PATH 缺 node 时前插探测到的 node 目录（GUI 启动 spawn node ENOENT 回归）', () => {
  const home = fs.mkdtempSync(path.join(os.tmpdir(), 'plugin-server-node-'))
  const nodeDir = path.join(home, '.volta', 'bin')
  fs.mkdirSync(nodeDir, { recursive: true })
  const exe = process.platform === 'win32' ? 'node.exe' : 'node'
  fs.writeFileSync(path.join(nodeDir, exe), '#!/bin/sh\nexit 0\n', { mode: 0o755 })
  const savedPath = process.env.GO_CODE_NODE_PATH_OVERRIDE
  const savedVers = process.env.GO_CODE_NODE_VERSION_OVERRIDE
  process.env.GO_CODE_NODE_PATH_OVERRIDE = nodeDir
  process.env.GO_CODE_NODE_VERSION_OVERRIDE = '/nonexistent-override'
  try {
    const env = serverSpawnEnv(
      { PORT: '5391' },
      { PATH: '/usr/bin:/bin', HOME: home, SECRET_TOKEN: 'x' } as NodeJS.ProcessEnv,
      { home, platform: process.platform },
    )
    assert.equal(env.PORT, '5391')
    assert.equal(env.SECRET_TOKEN, undefined)
    assert.ok(env.PATH.startsWith(nodeDir + path.delimiter), `PATH 应前插 ${nodeDir}：${env.PATH}`)
    assert.ok(env.PATH.endsWith('/usr/bin:/bin'))
    // PATH 已有 node（用户/插件显式给了）不动，显式 PATH 优先
    const withNode = serverSpawnEnv(
      { PATH: nodeDir },
      { PATH: '/usr/bin:/bin', HOME: home } as NodeJS.ProcessEnv,
      { home, platform: process.platform },
    )
    assert.equal(withNode.PATH, nodeDir)
  } finally {
    if (savedPath === undefined) delete process.env.GO_CODE_NODE_PATH_OVERRIDE
    else process.env.GO_CODE_NODE_PATH_OVERRIDE = savedPath
    if (savedVers === undefined) delete process.env.GO_CODE_NODE_VERSION_OVERRIDE
    else process.env.GO_CODE_NODE_VERSION_OVERRIDE = savedVers
  }
})

test('health URL 只拼字符串（协议相对也留在原 origin）', () => {
  assert.equal(joinHealthUrl('http://127.0.0.1:5235', '/health'), 'http://127.0.0.1:5235/health')
  assert.equal(joinHealthUrl('http://127.0.0.1:5235/', 'health'), 'http://127.0.0.1:5235/health')
  assert.equal(joinHealthUrl('http://127.0.0.1:5235/app', '?x=1'), 'http://127.0.0.1:5235/app/?x=1')
  assert.equal(joinHealthUrl('http://127.0.0.1:5235', '//evil.com'), 'http://127.0.0.1:5235/evil.com')
})

test('timeout 缺省/夹取；ANSI 清理', () => {
  assert.equal(serverTimeoutMs(undefined), 20000)
  assert.equal(serverTimeoutMs(0), 20000)
  assert.equal(serverTimeoutMs(1500), 1500)
  assert.equal(serverTimeoutMs(999999), 60000)
  assert.equal(stripAnsi('\u001b[31mred\u001b[0m'), 'red')
})

// —— 服务身份与新鲜度：dev 改了 server.mjs 必须能重启、外部的旧进程必须说出来 ——

test('serverSig：内容修订进身份（改代码 ⇒ sig 变 ⇒ 重启服务）', () => {
  const web = { url: 'http://127.0.0.1:5391', start: { command: 'node', args: ['server.mjs'] } }
  const a = serverSig(web, 'h1')
  assert.equal(a, serverSig(web, 'h1'))
  assert.notEqual(a, serverSig(web, 'h2'))
  // 没修订也要与「有修订」区分：老调用方（不带 revision）不能命中带修订的缓存。
  assert.notEqual(serverSig(web), serverSig(web, 'h1'))
})

test('pickEntryScript：跳过开关，取相对 cwd 的真实文件；子命令/内联代码返回 undefined', () => {
  const dir = mkPlugin()
  fs.writeFileSync(path.join(dir, 'server.mjs'), 'export {}')
  assert.equal(pickEntryScript(['--inspect', 'server.mjs'], dir), path.join(dir, 'server.mjs'))
  assert.equal(pickEntryScript([path.join(dir, 'server.mjs')], dir), path.join(dir, 'server.mjs'))
  assert.equal(pickEntryScript([], dir), undefined)
  assert.equal(pickEntryScript(['run', 'dev'], dir), undefined)
  assert.equal(pickEntryScript(['-e', 'console.log(1)'], dir), undefined)
  assert.equal(pickEntryScript(['5391'], dir), undefined)
})

test('staleServerReason：进程比入口脚本旧 ⇒ 报错（带 pid 与时刻）；其余一律不判', () => {
  const entry = '/p/server.mjs'
  const started = '2026-11-25T18:48:18.000Z'
  const newer = Date.parse(started) + 60 * 60 * 1000
  const reason = staleServerReason({ pid: 70405, startedAt: started }, entry, newer)
  assert.ok(reason)
  assert.match(reason!, /70405/)
  assert.match(reason!, /server\.mjs/)
  assert.match(reason!, /不会热加载/)
  // 进程在改动之后起（当前代码）：复用
  assert.equal(staleServerReason({ pid: 1, startedAt: started }, entry, Date.parse(started) - 1000), undefined)
  // 抖动容差内不算旧
  assert.equal(staleServerReason({ pid: 1, startedAt: started }, entry, Date.parse(started) + 1000), undefined)
  // health 不给 startedAt / 认不出入口脚本 / 拿不到 mtime：不猜，跳过
  assert.equal(staleServerReason({ pid: 1 }, entry, newer), undefined)
  assert.equal(staleServerReason(undefined, entry, newer), undefined)
  assert.equal(staleServerReason({ pid: 1, startedAt: started }, undefined, newer), undefined)
  assert.equal(staleServerReason({ pid: 1, startedAt: started }, entry, undefined), undefined)
  // 坏 startedAt：同样跳过（缺信息不等于旧代码）
  assert.equal(staleServerReason({ pid: 1, startedAt: 'not-a-date' }, entry, newer), undefined)
})

test('serverSpawnEnv：home 下有 ~/.local/bin 时并入 PATH（用户级 CLI 如 dsh 要靠它被找到）', () => {
  const home = fs.mkdtempSync(path.join(os.tmpdir(), 'plugin-server-localbin-'))
  const localBin = path.join(home, '.local', 'bin')
  fs.mkdirSync(localBin, { recursive: true })
  // 屏蔽本机真实 node 探测，只测 ~/.local/bin 这一条
  const savedPath = process.env.GO_CODE_NODE_PATH_OVERRIDE
  const savedVers = process.env.GO_CODE_NODE_VERSION_OVERRIDE
  process.env.GO_CODE_NODE_PATH_OVERRIDE = '/nonexistent-override'
  process.env.GO_CODE_NODE_VERSION_OVERRIDE = '/nonexistent-override'
  try {
    const env = serverSpawnEnv({}, { PATH: '/usr/bin:/bin', HOME: home } as NodeJS.ProcessEnv, { home, platform: process.platform })
    assert.ok(env.PATH.startsWith(localBin + path.delimiter), `PATH 应前插 ${localBin}：${env.PATH}`)
  } finally {
    if (savedPath === undefined) delete process.env.GO_CODE_NODE_PATH_OVERRIDE
    else process.env.GO_CODE_NODE_PATH_OVERRIDE = savedPath
    if (savedVers === undefined) delete process.env.GO_CODE_NODE_VERSION_OVERRIDE
    else process.env.GO_CODE_NODE_VERSION_OVERRIDE = savedVers
  }
})
