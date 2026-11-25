// artifact-list.test.ts — `artifact:list` / `artifact:get` 的请求与回执映射单测。
//
// 这一份盯的是**迁移后的回归形状**（docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md §1）：
//   ① list 不再要求 workspace —— 旧实现在主进程里 `if (!workspace) return '缺少 workspace'`，
//      迁移后版本库是全局的，这条闸会让桌面档产物页整页打不开；
//   ② 回执必须原样带回 `root`（全局库根）与每项 `workspace`（来源工作区），否则管理页
//      的「来源」badge 恒显示"全局库" —— 界面不报错，但信息是错的（最坏的一类 bug）。
//
// 运行：esbuild bundle 后 node --test（见 package.json test:artifact-list）。

import { test } from 'node:test'
import assert from 'node:assert/strict'
import * as fs from 'node:fs'
import * as path from 'node:path'
import {
  ARTIFACT_LIST_PAGE_MAX,
  artifactGetPayload,
  artifactItemOf,
  artifactListPayload,
  artifactListReply,
  artifactRootOf,
} from './artifact-list.ts'

test('artifactListPayload：无 workspace 也能出 payload（全局列表），limit 缺省 60', () => {
  const p = artifactListPayload(undefined)
  assert.equal('workspace' in p, false, '空 workspace 不能作为字段带下去（bridge 会当"工作区为空"拒）')
  assert.equal(p.limit, ARTIFACT_LIST_PAGE_MAX)
  assert.equal(ARTIFACT_LIST_PAGE_MAX, 60)
})

test('artifactListPayload：workspace 原样透传（去空白）、其余过滤字段只在有值时出现', () => {
  const p = artifactListPayload({ workspace: '  /Users/me/ws  ', q: 'landing', type: 'design', sort: 'updated', cursor: 'c1', limit: 200 })
  assert.equal(p.workspace, '/Users/me/ws')
  assert.equal(p.q, 'landing')
  assert.equal(p.type, 'design')
  assert.equal(p.sort, 'updated')
  assert.equal(p.cursor, 'c1')
  assert.equal(p.limit, 60, 'limit 要被夹到 60（§27-22）')
  const small = artifactListPayload({ limit: 5 })
  assert.equal(small.limit, 5)
  const zero = artifactListPayload({ limit: 0 })
  assert.equal(zero.limit, ARTIFACT_LIST_PAGE_MAX, '非法 limit 回缺省，不把 0 带下去')
})

test('artifactGetPayload：workspace 可选、空串不带；version 0 不带；id 去空白', () => {
  const bare = artifactGetPayload({ id: ' art_0123 ' })
  assert.deepEqual(bare, { id: 'art_0123' })
  const full = artifactGetPayload({ workspace: ' /ws ', id: 'art_1', version: 3 })
  assert.deepEqual(full, { workspace: '/ws', id: 'art_1', version: 3 })
  assert.equal('version' in artifactGetPayload({ id: 'a', version: 0 }), false)
})

test('artifactItemOf：workspace / 来源信息原样搬，缺 id 的条目丢弃', () => {
  const item = artifactItemOf({
    id: 'art_0123456789abcdef',
    title: 'Landing',
    entry: 'landing/index.html',
    type: 'web',
    latest: 3,
    file_count: 4,
    total_bytes: 1024,
    cover_version: 2,
    cover_hash: 'abc',
    updated_at: '2026-11-24T00:00:00Z',
    entry_missing: true,
    workspace: '/Users/me/ws-a',
  })
  assert.ok(item)
  assert.equal(item?.workspace, '/Users/me/ws-a')
  assert.equal(item?.entryMissing, true)
  assert.equal(item?.fileCount, 4)
  // 老 bridge 没有 workspace → 字段缺省（不是空串：UI 据此区分"未知"与"空路径"）。
  const legacy = artifactItemOf({ id: 'art_1' })
  assert.equal('workspace' in (legacy ?? {}), false)
  assert.equal(artifactItemOf({ title: 'no id' }), null)
  assert.equal(artifactItemOf(null), null)
})

test('artifactListReply：root 与 items[].workspace 透传，nextCursor 空串不带，readonly 缺省 false', () => {
  const reply = artifactListReply({
    root: '/Users/me/.go-code/artifacts',
    items: [
      { id: 'art_1', workspace: '/ws/a' },
      { id: 'art_2', workspace: '/ws/b' },
    ],
    total: 2,
    next_cursor: '',
    readonly: false,
  })
  assert.equal(reply.ok, true)
  assert.equal(reply.root, '/Users/me/.go-code/artifacts')
  assert.deepEqual(reply.items.map((x) => x.workspace), ['/ws/a', '/ws/b'])
  assert.equal('nextCursor' in reply, false)
  assert.equal(reply.readonly, false)

  // 老 bridge：没有 root / total → root 缺省、total 退回 items.length。
  const legacy = artifactListReply({ items: [{ id: 'art_1' }] })
  assert.equal('root' in legacy, false)
  assert.equal(legacy.total, 1)
  assert.equal(artifactRootOf({ root: '' }), '')
})

test('main.ts 的两条处理器不再强制 workspace，且把 root 搬进回执（源码级回归闸）', () => {
  const root = process.cwd()
  const mainPath = path.join(root, 'electron', 'main.ts')
  if (!fs.existsSync(mainPath)) return // 从别的 cwd 跑时跳过，而不是假红
  const main = fs.readFileSync(mainPath, 'utf8')

  const at = main.indexOf("ipcMain.handle('artifact:list'")
  assert.ok(at >= 0, 'main.ts 没有注册 artifact:list')
  const listBody = main.slice(at, at + 900)
  assert.ok(!listBody.includes('缺少 workspace'), 'artifact:list 仍在强制 workspace（迁移后产物页会整页失败）')
  assert.match(listBody, /artifactListPayload\(req\)/, 'artifact:list 必须走 artifactListPayload（无 workspace 也能发）')
  assert.match(listBody, /artifactListReply\(/, 'artifact:list 必须走 artifactListReply（root/items[].workspace 透传）')

  const gt = main.indexOf("ipcMain.handle('artifact:get'")
  assert.ok(gt >= 0, 'main.ts 没有注册 artifact:get')
  const getBody = main.slice(gt, gt + 2600)
  assert.match(getBody, /artifactGetPayload\(req\)/, 'artifact:get 必须走 artifactGetPayload')
  assert.match(getBody, /artifactRootOf\(data\)/, 'artifact:get 必须透传 root')
})
