// supervisor 的纯函数单测：版本判断 / daemon.json 解析 / 路径 / env / 失败文案。
// 不启动 Electron、不 fork 进程（那些是 e2e/native 的事），所以 `node --test` 直接跑。
import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  daemonEnv,
  daemonFilePath,
  daemonLogPath,
  failureState,
  healthBodyOk,
  HEALTH_TIMEOUT_MS,
  isNewerDaemon,
  isProcessAlive,
  isSupportedVersion,
  OLD_DAEMON_WAIT_MS,
  openArtifactHome,
  parseDaemonFile,
  runtimeDirFor,
  START_TIMEOUT_MS,
  STOP_TIMEOUT_MS,
  versionAtLeast,
} from './supervisor.ts'

const good: Record<string, unknown> = { port: 7801, token: 'x'.repeat(32), pid: 4242, version: '0.17.3' }

test('parseDaemonFile：合法文件（忽略未知字段）', () => {
  const parsed = parseDaemonFile(JSON.stringify({ ...good, extra: { any: 'thing' } }))
  assert.deepEqual(parsed, { port: 7801, token: 'x'.repeat(32), pid: 4242, version: '0.17.3' })
})

test('parseDaemonFile：坏输入一律 null（不抛）', () => {
  const bad = [
    '',
    'not json',
    'null',
    '[]',
    JSON.stringify({ ...good, port: 0 }),
    JSON.stringify({ ...good, port: 70000 }),
    JSON.stringify({ ...good, port: 7801.5 }),
    JSON.stringify({ ...good, port: '7801' }),
    JSON.stringify({ ...good, token: 'short' }),
    JSON.stringify({ ...good, token: 12345 }),
    JSON.stringify({ ...good, pid: 0 }),
    JSON.stringify({ ...good, pid: -1 }),
    JSON.stringify({ ...good, pid: '4242' }),
    JSON.stringify({ ...good, version: 17 }),
    JSON.stringify({ ...good, version: '' }),
    JSON.stringify({ port: 7801, token: 'x'.repeat(32), pid: 4242 }), // 缺 version
  ]
  for (const raw of bad) assert.equal(parseDaemonFile(raw), null, raw)
})

test('parseDaemonFile：token 长度 16 是边界（<16 拒）', () => {
  assert.equal(parseDaemonFile(JSON.stringify({ ...good, token: 'x'.repeat(16) }))?.token.length, 16)
  assert.equal(parseDaemonFile(JSON.stringify({ ...good, token: 'x'.repeat(15) })), null)
})

test('versionAtLeast：缺段按 0，逐段比数字', () => {
  assert.equal(versionAtLeast('0.17.0', '0.17.0'), true)
  assert.equal(versionAtLeast('0.17', '0.17.0'), true)
  assert.equal(versionAtLeast('0.17.1', '0.17.0'), true)
  assert.equal(versionAtLeast('0.16.9', '0.17.0'), false)
  assert.equal(versionAtLeast('0.18.0', '0.17.0'), true)
  // 字符串比较会在这里出错：'0.9.0' < '0.17.0'
  assert.equal(versionAtLeast('0.9.0', '0.17.0'), false)
  assert.equal(versionAtLeast('1.0.0', '0.18.0'), true)
})

test('isSupportedVersion：只认 0.17.x', () => {
  assert.equal(isSupportedVersion('0.17.0'), true)
  assert.equal(isSupportedVersion('0.17'), true)
  assert.equal(isSupportedVersion('0.17.9'), true)
  assert.equal(isSupportedVersion('0.16.9'), false)
  assert.equal(isSupportedVersion('0.18.0'), false)
  assert.equal(isSupportedVersion('0.18.1'), false)
  assert.equal(isSupportedVersion('1.0.0'), false)
  // 预发布串按「不认识」处理：宁可重启自己的 daemon，也不假定 beta 的协议没变。
  assert.equal(isSupportedVersion('0.17.0-beta.1'), false)
  assert.equal(isSupportedVersion(''), false)
})

test('isNewerDaemon：>=0.18 才是不许杀的「更新」', () => {
  assert.equal(isNewerDaemon('0.18.0'), true)
  assert.equal(isNewerDaemon('0.19.2'), true)
  assert.equal(isNewerDaemon('1.0.0'), true)
  assert.equal(isNewerDaemon('0.17.9'), false)
  assert.equal(isNewerDaemon('0.16.9'), false)
  // 0.17.x 与 0.16.x 都不该走到「不许杀」这一支
  for (const v of ['0.17.0', '0.16.0']) assert.equal(isNewerDaemon(v) && isSupportedVersion(v), false)
})

test('openArtifactHome：OPEN_ARTIFACT_HOME 优先（trim，空白视为未设置）', () => {
  assert.equal(openArtifactHome({ OPEN_ARTIFACT_HOME: '/tmp/oa' }, '/home/u'), '/tmp/oa')
  assert.equal(openArtifactHome({ OPEN_ARTIFACT_HOME: '  /tmp/oa  ' }, '/home/u'), '/tmp/oa')
  assert.equal(openArtifactHome({ OPEN_ARTIFACT_HOME: '   ' }, '/home/u'), '/home/u/.agents/open-artifact')
  assert.equal(openArtifactHome({}, '/home/u'), '/home/u/.agents/open-artifact')
})

test('daemonFilePath / daemonLogPath：都在 home 下（日志给用户看）', () => {
  assert.equal(daemonFilePath('/h'), '/h/daemon.json')
  assert.equal(daemonLogPath('/h'), '/h/logs/daemon.out')
})

test('runtimeDirFor：packaged 在 resourcesPath，dev 在 app/resources', () => {
  assert.equal(
    runtimeDirFor({ isPackaged: true, resourcesPath: '/App/Contents/Resources', appPath: '/ignored' }),
    '/App/Contents/Resources/open-artifact',
  )
  assert.equal(
    runtimeDirFor({ isPackaged: false, resourcesPath: '/ignored', appPath: '/repo/desktop/app' }),
    '/repo/desktop/app/resources/open-artifact',
  )
})

test('daemonEnv：固定 home / node-children，并删掉 ELECTRON_RUN_AS_NODE', () => {
  const env = daemonEnv({ PATH: '/usr/bin', ELECTRON_RUN_AS_NODE: '1', EMPTY: undefined }, '/h')
  assert.equal(env.PATH, '/usr/bin')
  assert.equal(env.OPEN_ARTIFACT_HOME, '/h')
  assert.equal(env.OPEN_ARTIFACT_NODE_CHILDREN, 'threads')
  assert.equal('ELECTRON_RUN_AS_NODE' in env, false)
  assert.equal('EMPTY' in env, false, 'env 里不能留 undefined（fork 会收到字符串 "undefined"）')
})

test('healthBodyOk：只认字面量 1', () => {
  assert.equal(healthBodyOk({ openArtifact: 1 }), true)
  assert.equal(healthBodyOk({ openArtifact: 1, version: '0.17.3' }), true)
  assert.equal(healthBodyOk({ openArtifact: '1' }), false)
  assert.equal(healthBodyOk({ openArtifact: true }), false)
  assert.equal(healthBodyOk({}), false)
  assert.equal(healthBodyOk(null), false)
  assert.equal(healthBodyOk(1), false)
  assert.equal(healthBodyOk('<html>ok</html>'), false)
})

test('failureState：code 机器可读，message 带日志路径', () => {
  const s = failureState('daemon_timeout', 'daemon 15s 内没就绪，日志：/h/logs/daemon.out', '打开日志：/h/logs/daemon.out')
  assert.equal(s.kind, 'failed')
  if (s.kind !== 'failed') return
  assert.equal(s.code, 'daemon_timeout')
  assert.match(s.message, /\/h\/logs\/daemon\.out/)
  assert.match(s.fix ?? '', /打开日志/)
  const noFix = failureState('newer_daemon', 'x')
  assert.equal(noFix.kind === 'failed' && noFix.fix, undefined)
})

test('isProcessAlive：自己活着；0/负数/不存在的 pid 不算', () => {
  assert.equal(isProcessAlive(process.pid), true)
  assert.equal(isProcessAlive(0), false)
  assert.equal(isProcessAlive(-1), false)
  assert.equal(isProcessAlive(1.5), false)
  assert.equal(isProcessAlive(2_147_483_000), false)
})

test('超时常量与 §1.3 / §2 一致（health 1s、start 15s、stop 8s、老 daemon 5s）', () => {
  assert.equal(HEALTH_TIMEOUT_MS, 1000)
  assert.equal(START_TIMEOUT_MS, 15_000)
  assert.equal(STOP_TIMEOUT_MS, 8000)
  assert.equal(OLD_DAEMON_WAIT_MS, 5000)
})
