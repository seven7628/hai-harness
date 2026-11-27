#!/usr/bin/env node
// P0 native e2e 的假 bridge：只实现 platform_* 命令，返回本地静态 Shell 的 embed_url。
// 真协议由 Go fake daemon / 真 OA 矩阵覆盖；这里只验证 Electron 标签/视图/布局。
const readline = require('node:readline')

const port = process.env.FAKE_PLATFORM_PORT || '0'
const rl = readline.createInterface({ input: process.stdin })

function send(obj) {
  process.stdout.write(JSON.stringify(obj) + '\n')
}

function dataOf(type) {
  switch (type) {
    case 'platform_status':
      return { state: 'ready', version: '0.17.0' }
    case 'platform_open':
      return {
        view_id: 'v1',
        embed_url: `http://127.0.0.1:${port}/a/art_demodeck01?oa_view=fake`,
        title: 'Demo deck',
      }
    case 'platform_close':
    case 'platform_goto':
    case 'platform_set_theme':
      return { ok: true }
    case 'platform_sessions':
      return { items: [] }
    default:
      return {}
  }
}

rl.on('line', (line) => {
  let cmd
  try {
    cmd = JSON.parse(line)
  } catch {
    return
  }
  send({ id: cmd.id, ok: true, data: dataOf(cmd.type) })
})

process.on('SIGTERM', () => process.exit(0))
process.on('SIGINT', () => process.exit(0))
