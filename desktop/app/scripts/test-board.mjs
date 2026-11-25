#!/usr/bin/env node
// Board 文档的渲染侧模型验收（Design Workbench Phase 1，计划 §3.7）：纯函数 lib/board.ts。
//
// 为什么单独钉这几组：
//   ① emptyBoard / isArtifactNode 是 store 与渲染层共用的最小判据 —— 判别键一旦退化成
//      "有没有 artifact 字段"，手写文档或旧数据就会把卡片当成 Artifact 去开标签；
//   ② 旧 whiteboard.json 必须能无损读成 BoardDoc：Phase 1 的兼容入口靠它，丢字段的
//      症状是"换到 Board 之后副标题/字号/色调全没了"，而且只在视觉上，测试不钉就没人发现；
//   ③ 反向转换要能喂回现有 Canvas：kind → type、ArtifactNode 不进 elements、箭头补回
//      type='arrow'（旧渲染器以它为判别键）；
//   ④ 往返（whiteboard → board → whiteboard）必须逐字段相等 —— 包括键序无关的比较，
//      因为 bridge 重编码 JSON 时键序会变，但内容不能变；
//   ⑤ schema 2（P0-C1）：schema 1 / 2 都能读、写一律 2；viewport/label/variant/groups
//      的形状与缺省、非法值 fail closed、快照缓存键与首帧比例（纯函数）。
//
// 用法：cd desktop/app && npm run test:board
// 退出码：全通过 0；任一断言失败非 0。
import { build } from 'esbuild'
import { mkdtempSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

// esbuild 打包真实模块 → CJS → require（与其它 test:*.mjs 同一套习惯）。
// 一次 build 两个入口：board.ts 只 type-import whiteboard.ts，运行时不会带上它，
// 但测试需要 seedWhiteboard() 当输入，所以单独打一份。
const dir = mkdtempSync(join(tmpdir(), 'board-'))
await build({
  entryPoints: [
    join(__dirname, '../src/lib/board.ts'),
    join(__dirname, '../src/lib/whiteboard.ts'),
    join(__dirname, '../src/lib/boardDrag.ts'),
    join(__dirname, '../src/lib/boardTemplates.ts'),
  ],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir: dir,
  // 入口是 .ts，默认产物是 .js；显式改成 .cjs，避免被外层 package.json 的 type=module 影响。
  outExtension: { '.js': '.cjs' },
  logLevel: 'silent',
})
const bd = require(join(dir, 'board.cjs'))
const wb = require(join(dir, 'whiteboard.cjs'))
const drag = require(join(dir, 'boardDrag.cjs'))
const tpl = require(join(dir, 'boardTemplates.cjs'))

/** 键序无关的规范化：往返比较不能因为 bridge 重排键就判成"内容变了"。 */
function canon(v) {
  if (Array.isArray(v)) return v.map(canon)
  if (v && typeof v === 'object') {
    const out = {}
    for (const k of Object.keys(v).sort()) out[k] = canon(v[k])
    return out
  }
  return v
}
const canonStr = (v) => JSON.stringify(canon(v))

/** 覆盖四种元素 + 全部可选字段的手写场景：seed 不会用到每个字段，往返要单独钉。 */
function richScene() {
  return {
    schema: 1,
    title: '富场景',
    subtitle: '每个可选字段都出现',
    viewport: { x: 12.5, y: -8, k: 0.75 },
    elements: [
      { id: 'c1', type: 'card', x: 10, y: 20, w: 196, h: 104, title: '卡片', body: '正文', tone: 'blue', radius: 12, locked: true },
      { id: 't1', type: 'text', x: 0, y: 0, w: 300, h: 40, text: '标题', size: 28, weight: 600, align: 'center', tone: 'green' },
      { id: 'n1', type: 'note', x: 5, y: 6, w: 180, h: 120, text: '便签', author: 'me', tone: 'orange' },
      { id: 's1', type: 'shape', x: 7, y: 8, w: 120, h: 120, shape: 'ellipse', label: '圆', fill: 'violet', stroke: true, tone: 'red' },
    ],
    arrows: [
      { id: 'a1', type: 'arrow', from: 'c1', to: 't1', label: '说明', dashed: true },
      { id: 'a2', type: 'arrow', from: 't1', to: 'n1' },
    ],
  }
}

// ===== 1. emptyBoard：新建 Board 的起点 =====
function emptyCases() {
  const b = bd.emptyBoard()
  assert(b.schema === 3 && bd.BOARD_SCHEMA === 3, 'emptyBoard 是 schema 3（P2-D 的写入口径）')
  assert(bd.BOARD_READABLE_SCHEMAS.includes(1) && bd.BOARD_READABLE_SCHEMAS.includes(2) &&
    bd.BOARD_READABLE_SCHEMAS.includes(3),
    'schema 1 / 2 / 3 都可读（旧板必须继续打开）')
  assert(b.title === '', '空板标题是空串（不是 undefined：渲染层直接读它）')
  assert(Array.isArray(b.nodes) && b.nodes.length === 0, '空板 nodes 是空数组')
  assert(Array.isArray(b.edges) && b.edges.length === 0, '空板 edges 是空数组')
  assert(b.viewport === undefined, '空板不带 viewport（首次打开由前端 fit）')

  // 每次全新对象：store 会就地改，共享引用会让两块板串内容
  const a = bd.emptyBoard()
  a.nodes.push({ id: 'x', kind: 'card', frame: { x: 0, y: 0, w: 1, h: 1 } })
  a.title = '改了'
  assert(bd.emptyBoard().nodes.length === 0 && bd.emptyBoard().title === '', 'emptyBoard 每次返回全新对象（不能共享引用）')
}

// ===== 2. isArtifactNode：只认 kind =====
function isArtifactCases() {
  const artifact = { id: 'n-art', kind: 'artifact', frame: { x: 0, y: 0, w: 480, h: 320 }, artifact: { artifactId: 'art_1', version: 3, entry: 'artifacts/landing/index.html' } }
  assert(bd.isArtifactNode(artifact) === true, 'kind=artifact 是 ArtifactNode')

  for (const kind of ['card', 'text', 'note', 'shape']) {
    const el = { id: `n-${kind}`, kind, frame: { x: 0, y: 0, w: 10, h: 10 } }
    assert(bd.isArtifactNode(el) === false, `kind=${kind} 不是 ArtifactNode`)
  }

  // 判别键不能退化成"有没有 artifact 字段"：手写文档 / 将来加的字段都可能带它
  const weird = { id: 'n1', kind: 'card', frame: { x: 0, y: 0, w: 10, h: 10 }, artifact: { artifactId: 'art_1', version: 1, entry: 'index.html' } }
  assert(bd.isArtifactNode(weird) === false, '带 artifact 字段但 kind=card 的节点不是 ArtifactNode（判别只认 kind）')
}

// ===== 3. whiteboard → Board：补 kind、剥箭头 type =====
function fromWhiteboardCases() {
  const scene = richScene()
  const before = JSON.stringify(scene)
  const board = bd.boardFromWhiteboard(scene)

  assert(board.schema === 3, '旧白板转出来的 BoardDoc 是当前 schema（3）')
  assert(board.title === '富场景', '标题原样带过来')
  assert(board.subtitle === '每个可选字段都出现', '副标题带过来（画布头部在渲染，丢了是可见回归）')
  assert(canonStr(board.viewport) === canonStr({ x: 12.5, y: -8, k: 0.75 }), 'viewport 原样带过来')
  assert(board.nodes.length === scene.elements.length, `节点数不变：实际 ${board.nodes.length}`)
  assert(board.edges.length === scene.arrows.length, `连线数不变：实际 ${board.edges.length}`)

  // kind 补齐，且与 type 一致；type 保留（渲染层还在读它）
  for (const node of board.nodes) {
    assert(node.kind === node.type, `节点 ${node.id} 的 kind 必须等于 type`)
    assert(typeof node.type === 'string', `节点 ${node.id} 仍保留 type（Phase 1 渲染层还读它）`)
    assert(!('artifact' in node), `元素节点 ${node.id} 不带 artifact 引用`)
  }

  // 箭头剥掉 type='arrow'：Go 侧 BoardEdge 没有这个字段，留着会让校验器按未知字段拒绝
  assert(board.edges.every((e) => !('type' in e)), '连线不带 type（Go 的 BoardEdge 没有这个字段）')
  assert(board.edges[0].label === '说明' && board.edges[0].dashed === true, '连线的 label/dashed 不丢')
  assert(board.edges[1].from === 't1' && board.edges[1].to === 'n1', '连线的 from/to 不丢')

  // 入参不可变：store 里同一份 scene 会被反复转换
  assert(JSON.stringify(scene) === before, 'boardFromWhiteboard 不得就地修改入参场景')
  assert(scene.arrows[0].type === 'arrow', '入参箭头仍是 type=arrow（没被剥掉）')

  // 缺省项：没有 subtitle / viewport 时不留空键（键存在性会被上层判断用到）
  const bare = bd.boardFromWhiteboard({ schema: 1, title: '空', elements: [], arrows: [] })
  assert(!('subtitle' in bare) && !('viewport' in bare), 'subtitle/viewport 缺省时不产生空键')
}

// ===== 4. Board → whiteboard：kind → type、ArtifactNode 不进 elements =====
function toWhiteboardCases() {
  const board = bd.boardFromWhiteboard(richScene())
  const scene = bd.boardToWhiteboard(board)

  assert(scene.schema === 1 && scene.title === '富场景', '标题与 schema 带回来')
  assert(scene.subtitle === '每个可选字段都出现', '副标题带回来')
  assert(canonStr(scene.viewport) === canonStr({ x: 12.5, y: -8, k: 0.75 }), 'viewport 带回来')

  // kind → type
  const byId = new Map(scene.elements.map((e) => [e.id, e]))
  for (const [id, kind] of [['c1', 'card'], ['t1', 'text'], ['n1', 'note'], ['s1', 'shape']]) {
    assert(byId.get(id)?.type === kind, `${id} 的 type 由 kind 映射而来（${kind}）`)
  }
  assert(scene.elements.every((e) => !('kind' in e)), 'elements 里不残留 kind（旧渲染器按 type 判别）')
  assert(scene.arrows.every((a) => a.type === 'arrow'), '箭头补回 type=arrow')

  // 每个可选字段都还在（逐字段，不看整体相等 —— 失败时要说得清是哪一类丢了）
  const c1 = byId.get('c1')
  assert(c1.body === '正文' && c1.tone === 'blue' && c1.radius === 12 && c1.locked === true, 'card 的 body/tone/radius/locked 不丢')
  assert(c1.x === 10 && c1.y === 20 && c1.w === 196 && c1.h === 104, 'card 的坐标不丢')
  const t1 = byId.get('t1')
  assert(t1.text === '标题' && t1.size === 28 && t1.weight === 600 && t1.align === 'center', 'text 的 text/size/weight/align 不丢')
  const n1 = byId.get('n1')
  assert(n1.text === '便签' && n1.author === 'me', 'note 的 text/author 不丢')
  const s1 = byId.get('s1')
  assert(s1.shape === 'ellipse' && s1.label === '圆' && s1.fill === 'violet' && s1.stroke === true, 'shape 的 shape/label/fill/stroke 不丢')

  // ArtifactNode 不属于 elements：塞进去旧渲染器会按未知 type 丢掉（还可能崩）
  const mixed = bd.emptyBoard()
  mixed.title = '混排'
  mixed.nodes = [
    { id: 'n-art', kind: 'artifact', frame: { x: 0, y: 0, w: 480, h: 320 }, artifact: { artifactId: 'art_1', version: 2, entry: 'artifacts/landing/index.html', display: 'snapshot' } },
    { id: 'c1', kind: 'card', frame: { x: 500, y: 0, w: 196, h: 104 }, title: '卡片', type: 'card' },
  ]
  mixed.edges = [{ id: 'e1', from: 'n-art', to: 'c1' }]
  const mixedScene = bd.boardToWhiteboard(mixed)
  assert(mixedScene.elements.length === 1 && mixedScene.elements[0].id === 'c1', 'ArtifactNode 不进 elements（只留元素节点）')
  assert(mixedScene.arrows.length === 1 && mixedScene.arrows[0].from === 'n-art', 'ArtifactNode 仍可作为连线端点（连线结构不丢）')

  // kind 是唯一权威：手写文档里留着一个与 kind 不一致的旧 type，以 kind 为准
  const stale = bd.boardToWhiteboard({ schema: 1, title: '', nodes: [{ id: 'x', kind: 'note', type: 'card', frame: { x: 0, y: 0, w: 10, h: 10 }, text: '便签' }], edges: [] })
  assert(stale.elements[0].type === 'note', 'kind 覆盖残留的 type（kind → type 映射是权威）')
}

// ===== 5. 往返：内容必须逐字段相等（键序无关）=====
function wireCases() {
  const board = bd.boardFromWhiteboard(richScene())
  const wire = bd.boardToWire(board)
  assert(wire.schema === 3 && wire.title === '富场景', 'wire 写 schema 3，保留 title')
  assert(wire.subtitle === '每个可选字段都出现', 'wire 保留 subtitle')
  assert(wire.nodes.every((n) => !!n.frame && !('x' in n) && !('y' in n) && !('w' in n) && !('h' in n)),
    'wire 节点用 frame，不再有平铺 x/y/w/h')
  assert(wire.nodes.every((n) => !('type' in n)), 'wire 节点去掉旧 Canvas 的 type（Go 会按未知字段拒绝）')
  assert(wire.edges.every((e) => !('type' in e)), 'wire 连线不带 type')

  const back = bd.boardFromWire(wire)
  assert(!!back, 'boardFromWire 能读回 boardToWire 的产物')
  assert(canonStr(back) === canonStr(board), 'board → wire → board 内容完全相等')

  const mixed = bd.emptyBoard()
  mixed.title = '混排'
  mixed.nodes = [
    { id: 'n-art', kind: 'artifact', frame: { x: 10, y: 20, w: 480, h: 320 }, artifact: { artifactId: 'art_1', version: 3, entry: 'artifacts/landing/index.html', display: 'snapshot' } },
    { id: 'c1', kind: 'card', type: 'card', x: 500, y: 20, w: 196, h: 104, title: '卡片' },
  ]
  mixed.edges = [{ id: 'e1', from: 'n-art', to: 'c1', label: '引用' }]
  const mixedWire = bd.boardToWire(mixed)
  const mixedBack = bd.boardFromWire(mixedWire)
  assert(!!mixedBack, '混排 Board 能过 wire 往返')
  assert(canonStr(mixedBack) === canonStr(mixed), 'ArtifactNode + 元素混排往返不丢字段')

  // 坏 frame 必须整份拒绝：画半块板比明确报错更难查
  assert(bd.boardFromWire({ schema: 1, title: '坏', nodes: [{ id: 'x', kind: 'card', frame: { x: 0, y: 0, w: 'wide', h: 10 } }], edges: [] }) === null,
    'frame 非数字 → boardFromWire 返回 null')
  // P0-4：0 是 follow latest（合法），负版本才是坏数据。
  // Go 的 version 是 int：小数不是"向下取整"，是坏数据（读成 1 会悄悄换一个版本）。
  assert(bd.boardFromWire({ schema: 1, title: '坏', nodes: [{ id: 'a', kind: 'artifact', frame: { x: 0, y: 0, w: 10, h: 10 }, artifact: { artifactId: 'a', version: 1.5, entry: 'x' } }], edges: [] }) === null,
    'schema 1 的 artifact.version 小数 → boardFromWire 返回 null')
  assert(bd.boardFromWire({ schema: 2, title: '坏', nodes: [{ id: 'a', kind: 'artifact', frame: { x: 0, y: 0, w: 10, h: 10 }, artifact: { artifactId: 'a', version: 2.25, entry: 'x' } }], edges: [] }) === null,
    'schema 2 的 artifact.version 小数 → boardFromWire 返回 null')
  assert(bd.boardFromWire({ schema: 2, title: '好', nodes: [{ id: 'a', kind: 'artifact', frame: { x: 0, y: 0, w: 10, h: 10 }, artifact: { artifactId: 'a', version: 2, entry: 'x' } }], edges: [] })?.nodes[0].artifact.version === 2,
    '整数版本原样保留')
  const followWire = { schema: 1, title: '跟随', nodes: [{ id: 'a', kind: 'artifact', frame: { x: 0, y: 0, w: 10, h: 10 }, artifact: { artifactId: 'a', version: 0, entry: 'x' } }], edges: [] }
  const followBack = bd.boardFromWire(followWire)
  assert(!!followBack && followBack.nodes[0].artifact.version === 0,
    'artifact.version = 0（跟随最新）必须能读回，且仍是 0')
  assert(canonStr(bd.boardToWire(followBack).nodes[0].artifact) === canonStr({ artifactId: 'a', version: 0, entry: 'x' }),
    'version=0 过 boardToWire 必须原样保留（不能被 omitempty 吞掉）')
  assert(bd.boardFromWire({ schema: 1, title: '坏', nodes: [{ id: 'a', kind: 'artifact', frame: { x: 0, y: 0, w: 10, h: 10 }, artifact: { artifactId: 'a', version: -1, entry: 'x' } }], edges: [] }) === null,
    'artifact.version < 0 → boardFromWire 返回 null')

  // 空白画布：bridge 的默认空板就是 `{"schema":1,"nodes":[]}`（title/edges 可缺省）。
  // 渲染侧若要求 title 必须是字符串，新建出来的画布会显示「board.json 不是合法的画板文档」
  // —— 打不开的板比"没有新建入口"更糟，所以这条契约两边必须一致。
  const bare = bd.boardFromWire({ schema: 1, nodes: [] })
  assert(!!bare && bare.title === '' && bare.nodes.length === 0,
    'bridge 默认空板（无 title/edges）能读成空 BoardDoc')
  assert(bd.boardFromWire({ schema: 1, title: 123, nodes: [] }) === null,
    'title 存在但不是字符串 → 仍然是坏文档（缺省才放行）')
  const blankWire = bd.buildBlankCanvasDoc('未命名画布')
  const blankBack = bd.boardFromWire(blankWire)
  assert(!!blankBack && blankBack.title === '未命名画布' && blankBack.nodes.length === 0 && blankBack.edges.length === 0,
    '新建画布的空白文档能闭环（title 保留、0 节点 0 连线）')
}

// —— P0-4：pin / follow latest 的解析（UI 与 store 共用的唯一判据）——
function versionCases() {
  const pinned = { version: 3 }
  const follow = { version: 0 }

  assert(bd.isFollowLatest(follow) === true, 'version=0 是 follow latest')
  assert(bd.isFollowLatest(pinned) === false, 'version>0 是 pin')
  assert(bd.isFollowLatest(undefined) === false && bd.isFollowLatest(null) === false,
    '没有引用时不是 follow（调用方不该拿到 true）')
  assert(bd.isFollowLatest({ version: -1 }) === false, '负版本不当作 follow（它是坏数据）')

  assert(bd.resolvedArtifactVersion(pinned, 9) === 3, 'pin 时忽略 latest，永远解析成自己')
  assert(bd.resolvedArtifactVersion(follow, 9) === 9, 'follow 时解析成 latest')
  assert(bd.resolvedArtifactVersion(follow, 0) === 0, 'latest 未知 → 0（调用方显示"等待最新版本"）')
  assert(bd.resolvedArtifactVersion(follow, undefined) === 0, 'latest 缺失 → 0')
  assert(bd.resolvedArtifactVersion(follow, NaN) === 0, 'latest 是 NaN → 0，不能把 NaN 传给 bridge')
  assert(bd.resolvedArtifactVersion(follow, 4.9) === 4, 'latest 取整（版本号是整数）')
  assert(bd.resolvedArtifactVersion(undefined, 9) === 0, '没有引用 → 0')

  // 封面键：必须用 effective version，否则所有 follow 节点共用 `id@0` 一个槽位。
  assert(bd.coverKeyFor('art_1', 5) === 'art_1@5', '封面键 = id@effective')
  assert(bd.coverKeyFor('art_1', 0) === '', 'effective 未知（0）时不缓存/不请求封面')
  assert(bd.coverKeyFor('', 5) === '', '没有 id 时不造键')
  assert(bd.coverKeyFor('art_1', 5) !== `art_1@${follow.version}`, '跟随最新的节点不许把 0 当真实版本')

  // latest 的来源：产物列表（不花 IPC）
  const items = [{ id: 'art_1', latest: 7 }, { id: 'art_2', latest: 0 }]
  assert(bd.latestVersionOf(items, 'art_1') === 7, '从 items 取 latest')
  assert(bd.latestVersionOf(items, 'art_2') === 0, 'latest=0 视为未知')
  assert(bd.latestVersionOf(items, 'art_x') === 0, '列表里没有 → 0（未知）')
  assert(bd.latestVersionOf(undefined, 'art_1') === 0, '列表还没拉 → 0')
}

function roundTripCases() {
  const cases = [
    ['富场景', richScene()],
    ['seed 场景', wb.seedWhiteboard()],
    ['空场景', { schema: 1, title: '', elements: [], arrows: [] }],
    ['只有元素没有箭头', { schema: 1, title: '单卡', elements: [{ id: 'c1', type: 'card', x: 0, y: 0, w: 10, h: 10, title: '卡' }], arrows: [] }],
  ]
  for (const [name, scene] of cases) {
    const back = bd.boardToWhiteboard(bd.boardFromWhiteboard(scene))
    assert(canonStr(back) === canonStr(scene), `${name}：whiteboard → board → whiteboard 内容完全相等`)
  }

  // 二次往返稳定：转换函数不能每转一次多/少一个字段
  const once = bd.boardFromWhiteboard(richScene())
  const twice = bd.boardFromWhiteboard(bd.boardToWhiteboard(once))
  assert(canonStr(twice) === canonStr(once), 'board → whiteboard → board 也相等（转换是幂等的）')
}

// —— P1-6：节点生命周期健康（版本回收 / 入口丢失 / 快照过期）——
//
// 这一组钉的是"判定表"，不是 UI：角标什么时候出现、什么时候**不**出现，全在这里。
// 最要紧的一条是 unknown 不误报 —— 把"没查到"渲染成"版本已回收"会让整块板看起来
// 全坏了，而用户其实只是断了一次 IPC。
function healthCases() {
  // ① 版本：pin 看版本清单，follow 看 latest 是否解析出来。
  const versions = [{ version: 3 }, { version: 2 }]
  assert(bd.versionHealthOf({ version: 3 }, versions, 3) === 'ok', 'pin 的版本还在清单里 → ok')
  assert(bd.versionHealthOf({ version: 1 }, versions, 3) === 'pruned', 'pin 的版本不在清单里 → pruned')
  assert(bd.versionHealthOf({ version: 1 }, undefined, 3) === 'unknown',
    '版本清单没拿到（查失败）→ unknown，**不能**判成 pruned')
  assert(bd.versionHealthOf({ version: 1 }, [], 3) === 'pruned',
    '空清单是"一版都没有"（产物已删），与"不知道"是两件事')
  assert(bd.versionHealthOf({ version: 0 }, versions, 3) === 'ok', 'follow latest 解析出 latest → ok')
  assert(bd.versionHealthOf({ version: 0 }, versions, 0) === 'unknown', 'follow latest 但 latest 未知 → unknown')
  assert(bd.versionHealthOf({ version: -1 }, versions, 3) === 'unknown', '负版本是坏数据 → unknown（不谎报回收）')

  // ② 入口：必须在**这一版**的 manifest 键里。
  const entries = ['artifacts/land/a.html', 'artifacts/land/app.css']
  assert(bd.entryHealthOf('artifacts/land/a.html', entries) === 'ok', 'entry 在清单里 → ok')
  assert(bd.entryHealthOf('artifacts/land/gone.html', entries) === 'missing', 'entry 不在清单里 → missing')
  assert(bd.entryHealthOf('artifacts/land/a.html', undefined) === 'unknown',
    '没有清单（老 bridge / 没查到）→ unknown，绝不能按"空清单"判 missing')
  assert(bd.entryHealthOf('', entries) === 'unknown', '节点没写 entry → unknown（不是"失效"）')
  assert(bd.entryHealthOf('./artifacts/land/a.html', entries) === 'ok', './ 前缀不该造成误报')
  assert(bd.entryHealthOf('artifacts\\land\\a.html', entries) === 'ok', '反斜杠路径归一后相等')
  assert(bd.entryHealthOf('artifacts/land/a.html/', entries) === 'ok', '尾斜杠归一后相等')
  assert(bd.normEntryPath(' ./a//b/ ') === 'a/b', 'normEntryPath 去 ./、折叠重复斜杠、去尾斜杠')

  // ③ 封面：当前版本有没有图；只有旧版本的图 = 过期。
  const covers = { 'art_x@2': 'data:old' }
  assert(bd.coverHealthOf('art_x', 2, covers) === 'fresh', '当前版本有图 → fresh')
  assert(bd.coverHealthOf('art_x', 3, covers) === 'stale', '当前版本没图、旧版本有 → stale（板子上留着旧画面）')
  assert(bd.coverHealthOf('art_y', 3, covers) === 'unknown', '这个产物一张图都没有 → unknown（"还没取到"不是"过期"）')
  assert(bd.coverHealthOf('art_x', 0, covers) === 'unknown', 'effective 未知（0）→ unknown')
  assert(bd.coverHealthOf('art_x', 3, {}) === 'unknown', '空缓存 → unknown')

  // ④ 角标 / 计数：只有"确定的坏"才出角标。
  assert(bd.nodeHealthIssues(undefined).length === 0, '没有健康条目 → 没有角标')
  assert(bd.nodeHealthIssues({ version: 'unknown', entry: 'unknown', cover: 'unknown', checkedAt: 0 }).length === 0,
    '三个 unknown → 没有角标（不误报）')
  assert(
    bd.nodeHealthIssues({ version: 'pruned', entry: 'unknown', cover: 'unknown', checkedAt: 1 }).join(',') === 'pruned',
    '只有版本问题 → 只出一个角标',
  )
  assert(
    bd.nodeHealthIssues({ version: 'pruned', entry: 'missing', cover: 'stale', checkedAt: 1 }).join(',') === 'pruned,entry,stale',
    '角标顺序：版本 > 入口 > 封面（严重的在前）',
  )
  assert(bd.nodeHealthNeedsRefresh(undefined) === false, '没检查过 → 不需要刷新')
  assert(bd.nodeHealthNeedsRefresh({ version: 'ok', entry: 'ok', cover: 'stale', checkedAt: 1 }) === true,
    '快照过期 → 需要刷新')
  assert(bd.nodeHealthNeedsRefresh({ version: 'ok', entry: 'ok', cover: 'fresh', checkedAt: 1 }) === false,
    '全绿 → 不需要刷新')

  const nodes = [
    { id: 'n1', kind: 'artifact', frame: { x: 0, y: 0, w: 10, h: 10 }, artifact: { artifactId: 'art_x', version: 3, entry: 'a' } },
    { id: 'n2', kind: 'artifact', frame: { x: 0, y: 0, w: 10, h: 10 }, artifact: { artifactId: 'art_y', version: 1, entry: 'b' } },
    { id: 'c1', kind: 'card', frame: { x: 0, y: 0, w: 10, h: 10 }, title: '卡' },
  ]
  const health = {
    n1: { version: 'pruned', entry: 'unknown', cover: 'unknown', checkedAt: 1 },
    n2: { version: 'ok', entry: 'ok', cover: 'fresh', checkedAt: 1 },
    // 上一块板残留的条目：不在当前 nodes 里，不能计入
    n9: { version: 'pruned', entry: 'missing', cover: 'stale', checkedAt: 1 },
  }
  assert(bd.countNodesNeedingRefresh(nodes, health) === 1, '计数只看当前板上的节点（残留条目不算）')
  assert(bd.countNodesNeedingRefresh(nodes, {}) === 0, '没有健康表 → 0')

  // ⑤ effective 版本：产物列表优先，列表没拉时退回 bridge 回包的 latest。
  assert(bd.effectiveVersionFor({ version: 3 }, [{ id: 'art_x', latest: 9 }], 'art_x', 5) === 3, 'pin 忽略 latest')
  assert(bd.effectiveVersionFor({ version: 0 }, [{ id: 'art_x', latest: 9 }], 'art_x', 5) === 9, 'follow 取列表 latest')
  assert(bd.effectiveVersionFor({ version: 0 }, [], 'art_x', 5) === 5, '列表没拉 → 用健康检查带回来的 latest')
  assert(bd.effectiveVersionFor({ version: 0 }, [], 'art_x', 0) === 0, '两边都不知道 → 0')
}

// ===== 8. 拖入画布（P1-5）：载荷协议 + 落点 + 搜索过滤 =====
//
// 这三组都是纯函数，E2E 只能证明"某一次拖拽落对了"：k≠1 的换算、越界忽略、
// 坏载荷的拒绝都必须在 Node 里逐条钉住，否则改一行数学就悄悄歪掉。
function dragCases() {
  // ① 载荷：只认自定义 MIME 里的 JSON，字段不全/负数一律拒绝。
  const raw = drag.encodeBoardDrag({ artifactId: 'art_x', version: 3, entry: 'artifacts/x/index.html', title: '页面' })
  const back = drag.parseBoardDrag(raw)
  assert(back.artifactId === 'art_x' && back.version === 3 && back.entry === 'artifacts/x/index.html' && back.title === '页面',
    'encode → parse 往返：四个字段都在')
  assert(drag.encodeBoardDrag({ artifactId: 'a', version: 0, entry: 'e' }) === '{"artifactId":"a","version":0,"entry":"e"}',
    'version=0（跟随最新）是合法载荷，且不带空 title')
  assert(drag.parseBoardDrag(drag.encodeBoardDrag({ artifactId: 'a', version: 0, entry: 'e' })).version === 0,
    '0 = 跟随最新，不被当成"缺版本"')
  assert(drag.parseBoardDrag('not json') === null, '坏 JSON → null（安全忽略）')
  assert(drag.parseBoardDrag('') === null, '空串 → null')
  assert(drag.parseBoardDrag('[]') === null, '数组不是载荷 → null')
  assert(drag.parseBoardDrag(JSON.stringify({ version: 1, entry: 'e' })) === null, '缺 artifactId → null')
  assert(drag.parseBoardDrag(JSON.stringify({ artifactId: 'a', version: 1 })) === null, '缺 entry → null')
  assert(drag.parseBoardDrag(JSON.stringify({ artifactId: 'a', version: -1, entry: 'e' })) === null,
    '负版本是坏数据（Go 侧同样拒）→ null')
  assert(drag.parseBoardDrag(JSON.stringify({ artifactId: 'a', version: 1.5, entry: 'e' }))?.version === 1,
    '小数版本向下取整（与 addArtifactNode 同口径）')
  assert(drag.BOARD_ARTIFACT_MIME === 'application/x-hai-artifact', 'MIME 是协议常量，改名等于断掉拖拽')

  // ② 落点：client → 画布局部 → 世界坐标（与 BoardCanvas.pointerWorld 同一套数学）。
  const vp = { x: 100, y: 50, k: 2 }
  const rect = { left: 10, top: 20, width: 800, height: 600 }
  assert(JSON.stringify(drag.boardDropPoint(vp, rect, { x: 110, y: 70 })) === JSON.stringify({ x: 0, y: 0 }),
    '画布左上角 → 世界原点（视口偏移 + 画布偏移都减掉）')
  const p = drag.boardDropPoint(vp, rect, { x: 310, y: 170 })
  assert(p.x === 100 && p.y === 50, 'k=2 时屏幕 200px = 世界 100px')
  assert(drag.boardDropPoint(vp, rect, { x: 5, y: 70 }) === null, '落在画布左边之外 → null（安全忽略）')
  assert(drag.boardDropPoint(vp, rect, { x: 110, y: 900 }) === null, '落在画布下方之外 → null')
  assert(drag.boardDropPoint(vp, rect, { x: 810, y: 70 }) !== null, '画布右边界算在画布内（闭区间）')
  assert(drag.boardDropPoint({ ...vp, k: 0 }, rect, { x: 110, y: 70 }) === null, 'k=0 的坏视口 → null')
  assert(drag.boardDropPoint(vp, null, { x: 110, y: 70 }) === null, '没有画布矩形 → null')

  // ③ 搜索：标题/入口/类型/id，大小写不敏感，多关键词 AND，空查询原样返回。
  const items = [
    { id: 'art_a', title: '设计评审', entry: 'artifacts/review/index.html', type: 'html' },
    { id: 'art_b', title: 'API Docs', entry: 'artifacts/docs/index.md', type: 'markdown' },
    { id: 'art_c', title: '数据看板', entry: 'artifacts/dash/index.html', type: 'data' },
  ]
  assert(drag.filterBoardArtifacts(items, '') === items, '空查询返回原数组（引用相等，调用方可跳过重排）')
  assert(drag.filterBoardArtifacts(items, '   ') === items, '只有空白也算空查询')
  assert(drag.filterBoardArtifacts(items, '评审').length === 1, '按标题过滤')
  assert(drag.filterBoardArtifacts(items, 'REVIEW').length === 1, '入口过滤且大小写不敏感')
  assert(drag.filterBoardArtifacts(items, 'markdown')[0].id === 'art_b', '按 type 过滤')
  assert(drag.filterBoardArtifacts(items, 'art_c')[0].id === 'art_c', '按 id 过滤')
  assert(drag.filterBoardArtifacts(items, '评审 首页').length === 0, '多个关键词是 AND（没同时命中就是空）')
  assert(drag.filterBoardArtifacts(items, '评审 index').length === 1, '多关键词 AND 命中')
  assert(drag.filterBoardArtifacts(items, 'nope').length === 0, '没有匹配 → 空数组（UI 出空态）')
}

// ===== 9. 模板 / 复制文档（P1-10）：纯函数 =====
//
// 模板的验收点是**文档形状**：节点/连线自洽（端点都在）、标题保留、写盘形状里没有
// 渲染侧的 type 字段（Go 的 ValidateBoardDoc 用 DisallowUnknownFields，多一个字段
// 就是坏文档）。这些断言不需要浏览器，所以钉在这里。
function templateCases() {
  // ① 菜单清单：空白永远第一，id 唯一且都被 isBoardTemplateId 认。
  assert(tpl.BOARD_TEMPLATES.length === 3, '模板菜单有 3 项')
  assert(tpl.BOARD_TEMPLATES[0].id === 'blank', '空白板排第一')
  assert(tpl.BOARD_TEMPLATES.every((x) => tpl.isBoardTemplateId(x.id)), '清单里的 id 都被 isBoardTemplateId 认')
  assert(tpl.isBoardTemplateId('nope') === false, '未知 id 不是模板')

  // ② 空白板：清空 nodes/edges，保留标题/副标题；原文档不被修改。
  const base = {
    schema: 1,
    title: '我的板',
    subtitle: '副标题',
    nodes: [{ id: 'c1', kind: 'card', type: 'card', x: 0, y: 0, w: 10, h: 10, title: 'x' }],
    edges: [{ id: 'e1', from: 'c1', to: 'c1' }],
  }
  const blank = tpl.applyBoardTemplate(base, 'blank')
  assert(blank.nodes.length === 0 && blank.edges.length === 0, '空白板清空 nodes/edges')
  assert(blank.title === '我的板' && blank.subtitle === '副标题', '空白板保留标题/副标题')
  assert(base.nodes.length === 1, '应用模板不修改传入的文档（纯函数）')

  // ③ 产品评审 / 知识地图：有内容、连线端点自洽、标题保留。
  for (const id of ['review', 'knowledge']) {
    const doc = tpl.applyBoardTemplate(base, id)
    const ids = new Set(doc.nodes.map((n) => n.id))
    assert(doc.nodes.length >= 3, `${id}: 至少 3 个节点`)
    assert(doc.edges.length >= 1, `${id}: 至少 1 条连线`)
    assert(doc.edges.every((e) => ids.has(e.from) && ids.has(e.to)), `${id}: 连线端点都在节点里`)
    assert(new Set(doc.nodes.map((n) => n.id)).size === doc.nodes.length, `${id}: 节点 id 不重复`)
    assert(doc.title === '我的板', `${id}: 保留标题`)
    assert(doc.nodes.every((n) => n.kind === n.type), `${id}: kind 与 type 一致（渲染侧双判别键）`)
    // 写盘形状：frame 收拢 + 去掉 type（Go 侧 DisallowUnknownFields）。
    const wire = bd.boardToWire(doc)
    assert(wire.nodes.every((n) => !('type' in n)), `${id}: 线上形状不带 type`)
    assert(wire.nodes.every((n) => n.frame && Number.isFinite(n.frame.w)), `${id}: 线上形状带 frame`)
  }

  // ④ 两次应用拿到的是不同对象：模板内容不能被画布上的编辑"记住"。
  const a1 = tpl.applyBoardTemplate(base, 'review')
  const a2 = tpl.applyBoardTemplate(base, 'review')
  assert(a1.nodes[0] !== a2.nodes[0], '两次应用不共享节点对象')
  assert(JSON.stringify(a1) === JSON.stringify(a2), '同一模板两次应用内容一致（可复现）')

  // ⑤ 空板判定：nodes/edges 都空才算空（有边没节点是不可能的文档，但判据要明确）。
  assert(tpl.boardIsEmpty({ schema: 1, title: 't', nodes: [], edges: [] }) === true, '空板 = nodes/edges 都空')
  assert(tpl.boardIsEmpty(base) === false, '有节点就不是空板')

  // ⑥ 复制文档：换标题、内容等价、深拷贝（改副本不影响原件）。
  const copy = tpl.duplicateBoardDoc(base, '我的板 副本')
  assert(copy.title === '我的板 副本', '副本标题 = 传入标题')
  assert(copy.nodes.length === base.nodes.length && copy.edges.length === base.edges.length, '副本节点/连线数一致')
  assert(copy.nodes[0] !== base.nodes[0], '副本是深拷贝（节点对象不共享）')
  assert(copy.edges[0] !== base.edges[0], '副本是深拷贝（连线对象不共享）')
  copy.nodes[0].title = '改了'
  assert(base.nodes[0].title === 'x', '改副本不影响原件')
  assert(JSON.stringify(copy.edges) === JSON.stringify(base.edges), '连线内容等价（id 不变）')
}


// ===== 10. schema 2 / 3：viewport / label / groups / comments / 旧板兼容（P0-C1, P2-D）=====
function artifactWire(over = {}) {
  return {
    id: 'n1',
    kind: 'artifact',
    frame: { x: 0, y: 0, w: 480, h: 320 },
    artifact: { artifactId: 'art_a', version: 7, entry: 'artifacts/landing/index.html', ...(over.artifact ?? {}) },
    ...(over.variant !== undefined ? { variant: over.variant } : {}),
  }
}
function boardWire(over = {}) {
  return {
    schema: 2,
    title: '板',
    nodes: [artifactWire(over)],
    edges: [],
    ...(over.groups !== undefined ? { groups: over.groups } : {}),
  }
}
const PHONE = { w: 393, h: 852, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 }

function viewportCases() {
  // ① 旧 schema 1：语义不变（没有 viewport = 按 frame 尺寸整页），保存时升 2 但不凭空加字段。
  const legacyBoard = bd.boardFromWire({
    schema: 1,
    title: '旧板',
    nodes: [artifactWire()],
    edges: [],
  })
  assert(!!legacyBoard && legacyBoard.schema === 3, 'schema 1 能读，读入后归一化成 schema 3')
  const legacyNode = legacyBoard.nodes[0]
  assert(legacyNode.artifact.viewport === undefined, 'schema 1 的节点读出来不带 viewport（不凭空改文档）')
  assert(canonStr(bd.effectiveArtifactViewport(legacyNode.artifact.viewport, legacyNode.frame)) ===
    canonStr({ w: 480, h: 320, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 }),
    '缺省 viewport = frame 尺寸，dpr 1 / responsive / 整页')
  const upgraded = bd.boardToWire(legacyBoard)
  assert(upgraded.schema === 3, '旧板保存时写 schema 3')
  assert(!('viewport' in upgraded.nodes[0].artifact), '旧板保存后仍不带 viewport（写当前版本的最小文档与写 1 等价）')
  assert(bd.boardFromWire(upgraded) !== null, '升版后的文档能被自己读回')

  // ② schema 2：缺省字段按 capture 补（整页 1x / 视口 2x），给了就原样保留。
  const partial = bd.boardFromWire(boardWire({ artifact: { viewport: { w: 393, h: 852 } } }))
  assert(!!partial, '只有 w/h 的 viewport 合法')
  assert(canonStr(partial.nodes[0].artifact.viewport) === canonStr(PHONE),
    '缺省 capture=full、dpr=1、fit=responsive、scrollY=0')
  const viewportDefault = bd.boardFromWire(boardWire({ artifact: { viewport: { w: 393, h: 852, capture: 'viewport' } } }))
  assert(viewportDefault.nodes[0].artifact.viewport.dpr === 2,
    'capture=viewport 时 dpr 缺省是 2（先定 capture 再定 dpr，顺序不能反）')
  const zeroDprFull = bd.boardFromWire(boardWire({ artifact: { viewport: { w: 393, h: 852, dpr: 0 } } }))
  assert(zeroDprFull.nodes[0].artifact.viewport.dpr === 1,
    'dpr:0 在整页下等同缺省（Go 的 omitempty），补 1x —— 不是坏数据')
  const zeroDprViewport = bd.boardFromWire(boardWire({
    artifact: { viewport: { w: 393, h: 852, dpr: 0, capture: 'viewport' } },
  }))
  assert(zeroDprViewport.nodes[0].artifact.viewport.dpr === 2,
    'dpr:0 在 viewport capture 下等同缺省，补 2x')
  const explicit = { w: 834, h: 1194, dpr: 3, fit: 'fill', capture: 'viewport', scrollY: 120 }
  const kept = bd.boardFromWire(boardWire({ artifact: { viewport: explicit } }))
  assert(canonStr(kept.nodes[0].artifact.viewport) === canonStr(explicit), '显式 viewport 的六项原样保留')

  // ③ fail closed：范围/类型/枚举任一不合法 → 整份文档拒绝（不夹、不猜、不丢字段）。
  const badViewports = [
    ['w 小于 160', { w: 159, h: 852 }],
    ['w 大于 4096', { w: 4097, h: 852 }],
    ['h 小于 120', { w: 393, h: 119 }],
    ['h 大于 8192', { w: 393, h: 8193 }],
    ['w 不是整数', { w: 393.5, h: 852 }],
    ['w 是字符串', { w: '393', h: 852 }],
    ['缺 h', { w: 393 }],
    ['dpr=4', { w: 393, h: 852, dpr: 4 }],
    ['fit 不认识', { w: 393, h: 852, fit: 'stretch' }],
    ['capture 不认识', { w: 393, h: 852, capture: 'screen' }],
    ['scrollY 是负数', { w: 393, h: 852, scrollY: -1 }],
    ['scrollY 是字符串', { w: 393, h: 852, scrollY: '9' }],
    ['viewport 是数组', [{ w: 393, h: 852 }]],
  ]
  for (const [name, viewport] of badViewports) {
    assert(bd.boardFromWire(boardWire({ artifact: { viewport } })) === null,
      `非法 viewport（${name}）→ boardFromWire 返回 null`)
  }
  assert(bd.normalizeArtifactViewport({ w: 5000, h: 500 }) === null, 'normalizeArtifactViewport 不夹范围（超范围返回 null）')

  // ④ 旧 frame 可能落在合法区间外：生效视口夹进服务范围，但不凭空改文档。
  const clamped = bd.effectiveArtifactViewport(undefined, { w: 100, h: 40 })
  assert(canonStr(clamped) === canonStr({ w: 160, h: 120, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 }),
    '旧 frame 小于视口下限时，生效视口夹到 160×120')

  // ⑤ label：trim 后写、空串 = 没有名字、超过 80 拒绝。
  const labeled = bd.boardFromWire(boardWire({ artifact: { label: '  暖色 · 卡片流  ' } }))
  assert(labeled.nodes[0].artifact.label === '暖色 · 卡片流', 'label 读取时 trim')
  assert(!('label' in bd.boardToWire(bd.boardFromWire(boardWire({ artifact: { label: '   ' } }))).nodes[0].artifact),
    '空白 label 归一化成"没有名字"（写出时省略）')
  assert(bd.boardFromWire(boardWire({ artifact: { label: 'x'.repeat(81) } })) === null,
    'label 超过 80 字符 → fail closed')
  assert(bd.boardFromWire(boardWire({ artifact: { label: 7 } })) === null, 'label 不是字符串 → fail closed')

  // ⑥ groups / variant：形状对就原样保留，写回不丢（P0-A 会写这两块）。
  const groups = [
    { id: 'vg_home', title: '首页 · 风格', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['n1'] },
  ]
  const grouped = bd.boardFromWire(boardWire({ variant: { groupId: 'vg_home', style: 'warm' }, groups }))
  assert(!!grouped && grouped.groups.length === 1 && grouped.groups[0].id === 'vg_home',
    'groups 读入并保留')
  assert(canonStr(grouped.nodes[0].variant) === canonStr({ groupId: 'vg_home', style: 'warm' }),
    'node.variant 读入并保留')
  const groupedBack = bd.boardToWire(grouped)
  assert(groupedBack.groups[0].members[0] === 'n1' && groupedBack.nodes[0].variant.style === 'warm',
    'groups / variant 写回不丢')
  assert(canonStr(bd.boardFromWire(groupedBack)) === canonStr(grouped), 'schema 2 分组文档 wire 往返内容相等')
  assert(bd.boardFromWire(boardWire({ groups: [] })).groups === undefined, '空 groups 归一化成缺省（写回时省略）')
  const baseGroup = {
    id: 'vg_x', title: '', axis: 'breakpoint', layout: { mode: 'column', gap: 0 }, members: [],
    base: { artifactId: 'art_a', version: 7, entry: 'artifacts/landing/index.html', viewport: PHONE },
  }
  const withBase = bd.boardFromWire(boardWire({ groups: [baseGroup] }))
  assert(!!withBase && canonStr(withBase.groups[0].base) === canonStr(baseGroup.base),
    'group.base 的引用（含 viewport）原样保留')
  assert(bd.boardFromWire(boardWire({ groups: [{ ...baseGroup, axis: 'nope' }] })) === null,
    'group.axis 不认识 → fail closed')
  assert(bd.boardFromWire(boardWire({ groups: [{ ...baseGroup, members: ['n1', 'n1'] }] })) === null,
    'group.members 重复 → fail closed')
  const noMembers = { id: 'vg_empty', title: '空组', axis: 'style', layout: { mode: 'row', gap: 24 } }
  const emptyGroup = bd.boardFromWire(boardWire({ groups: [noMembers] }))
  assert(!!emptyGroup && canonStr(emptyGroup.groups[0].members) === '[]',
    '省略 members 等价于 []（Go 的 nil slice，刚建组、还没落成员）')
  assert(canonStr(bd.boardToWire(emptyGroup).groups[0].members) === '[]',
    '省略的 members 写回时补成 []（Go 侧是必填数组形状）')
  for (const [name, members] of [['null', null], ['字符串', 'n1'], ['对象', { 0: 'n1' }]]) {
    assert(bd.boardFromWire(boardWire({ groups: [{ ...noMembers, members }] })) === null,
      `group.members 是 ${name}（非数组）→ fail closed`)
  }
  assert(bd.boardFromWire(boardWire({ variant: { groupId: '' } })) === null, 'variant.groupId 为空 → fail closed')
  assert(bd.boardFromWire(boardWire({ variant: { groupId: 'vg', breakpoint: 0 } })) === null,
    'variant.breakpoint 必须是 >0 的整数')
  assert(bd.boardFromWire(boardWire({ variant: { groupId: 'vg', style: 'x'.repeat(41) } })) === null,
    'variant.style 超过 40 字符 → fail closed')

  // ⑦ P0-A 契约：schema 1 不许出现 schema 2 的专有字段（即使值合法 / 是空数组）。
  const legacyArtifactNode = { id: 'n1', kind: 'artifact', frame: { x: 0, y: 0, w: 480, h: 320 } }
  const legacyBad = [
    ['groups', { schema: 1, nodes: [], edges: [], groups: [] }],
    ['groups 非空', { schema: 1, nodes: [artifactWire()], edges: [], groups: [{ id: 'g', axis: 'style', layout: { mode: 'row', gap: 0 }, members: [] }] }],
    ['artifact.viewport', { schema: 1, nodes: [{ ...legacyArtifactNode, artifact: { artifactId: 'a', version: 1, entry: 'e', viewport: PHONE } }], edges: [] }],
    ['artifact.viewport 非法值', { schema: 1, nodes: [{ ...legacyArtifactNode, artifact: { artifactId: 'a', version: 1, entry: 'e', viewport: { w: 393 } } }], edges: [] }],
    ['artifact.label', { schema: 1, nodes: [{ ...legacyArtifactNode, artifact: { artifactId: 'a', version: 1, entry: 'e', label: '暖色' } }], edges: [] }],
    ['artifact.label 空串', { schema: 1, nodes: [{ ...legacyArtifactNode, artifact: { artifactId: 'a', version: 1, entry: 'e', label: '' } }], edges: [] }],
    ['node.variant', { schema: 1, nodes: [{ ...legacyArtifactNode, artifact: { artifactId: 'a', version: 1, entry: 'e' }, variant: { groupId: 'g' } }], edges: [] }],
  ]
  for (const [name, raw] of legacyBad) {
    assert(bd.boardFromWire(raw) === null, `schema 1 带 ${name} → boardFromWire 返回 null（不许静默升格）`)
  }
  const legacyClean = bd.boardFromWire({
    schema: 1,
    title: '干净的旧板',
    nodes: [{ ...legacyArtifactNode, artifact: { artifactId: 'a', version: 1, entry: 'e', display: 'snapshot' } }],
    edges: [],
  })
  assert(!!legacyClean && legacyClean.nodes[0].artifact.display === 'snapshot',
    'schema 1 的合法字段（display）不受影响')

  // ⑧ 未来 schema 仍然 fail closed（不能画半块板）。
  assert(bd.boardFromWire({ schema: 4, nodes: [] }) === null, 'schema 4 未知 → 返回 null（等客户端升级）')
  // 旧 schema 带新字段同样 fail closed：声明自己是 2、内容却是 3 只可能是坏数据。
  assert(bd.boardFromWire({ schema: 2, nodes: [], comments: [] }) === null,
    'schema 2 带 comments（哪怕空数组）→ null（fail closed）')
  assert(bd.boardFromWire({ schema: 0, nodes: [] }) === null, 'schema 0 / 缺省 → 返回 null')
}

// ===== 11. 快照键 / 首帧比例（P0-C1 的纯函数）=====
function snapshotCases() {
  const base = { artifactId: 'art_a', version: 7, entry: './artifacts/landing/index.html', viewport: PHONE, scheme: 'light' }
  const key = bd.snapshotKeyFor(base)
  assert(key === 'art_a|7|artifacts/landing/index.html|393|852|1|full|0|light',
    '快照键 = artifact|effective version|入口|视口(含 dpr)|capture|scrollY|scheme（入口归一化）')
  assert(key === bd.snapshotKeyFor({ ...base }), '同样的参数得到同一个键（缓存命中的前提）')
  assert(key !== bd.snapshotKeyFor({ ...base, version: 8 }), '版本进键（旧版本图不能挂到新版本）')
  assert(key !== bd.snapshotKeyFor({ ...base, entry: 'artifacts/other/index.html' }), '入口进键')
  assert(key !== bd.snapshotKeyFor({ ...base, scheme: 'dark' }), '配色进键（深浅主题是两张图）')
  assert(key !== bd.snapshotKeyFor({ ...base, viewport: { ...PHONE, dpr: 2 } }), 'dpr 进键')
  assert(key !== bd.snapshotKeyFor({ ...base, viewport: { ...PHONE, w: 394 } }), '视口宽进键')
  // P0-C2：取景（Responsive/Fit/Fill）是纯 CSS，同一张整页图换个取景不需要重截。
  for (const fit of ['fit', 'fill']) {
    assert(key === bd.snapshotKeyFor({ ...base, viewport: { ...PHONE, fit } }),
      `fit=${fit} 不进键（换取景不重截；计划 §2.5 的 RenderKeyParts 里没有 fit）`)
  }
  assert(bd.snapshotKeyFor({ ...base, version: 0 }) === '', 'effective=0（未解析）时不造键、不请求')
  assert(bd.snapshotKeyFor({ ...base, artifactId: '' }) === '', '没有 artifactId 时不造键')
  assert(bd.snapshotKeyFor({ ...base, viewport: null }) === '', '没有视口时不造键')

  const req = bd.snapshotViewportOf({ ...PHONE, capture: 'viewport' })
  assert(req.capture === 'full' && req.w === 393 && req.dpr === 1,
    '发给快照服务的 viewport 一律 capture=full（P0 只产出整页）')
  const viewport2x = bd.snapshotViewportOf({ ...PHONE, capture: 'viewport', dpr: 2 })
  assert(viewport2x.capture === 'full' && viewport2x.dpr === 1,
    'capture=viewport + dpr 2 → 整页请求降回 1x（不能把视口 2x 当成整页 2x）')
  const viewport3x = bd.snapshotViewportOf({ ...PHONE, capture: 'viewport', dpr: 3 })
  assert(viewport3x.capture === 'full' && viewport3x.dpr === 1,
    'capture=viewport + dpr 3 → 整页请求同样是 1x')
  const full2x = bd.snapshotViewportOf({ ...PHONE, capture: 'full', dpr: 2 })
  assert(full2x.capture === 'full' && full2x.dpr === 2,
    '显式 capture=full 的 dpr 原样保留（用户真的选了 2x 就照做）')

  // 首帧：基准宽度 240..400，高按视口比例猜；截图回来后按整页比例调。
  assert(canonStr(bd.defaultArtifactFrameSize({ ...bd.DEFAULT_ARTIFACT_VIEWPORT })) === canonStr({ w: 400, h: 250 }),
    '桌面 1440×900 的首帧 = 400×250（基准宽夹在 400）')
  assert(canonStr(bd.defaultArtifactFrameSize(PHONE)) === canonStr({ w: 322, h: 698 }),
    '手机 393×852 的首帧 = 322×698（按视口比例，不是写死 480×320）')
  assert(canonStr(bd.initialFrameSizeFor(PHONE, 3000)) === canonStr({ w: 322, h: 2458 }),
    '首张整页图（documentHeight=3000）→ 322×2458（viewport.w : documentHeight）')
  assert(canonStr(bd.initialFrameSizeFor({ ...PHONE }, 1)) === canonStr({ w: 322, h: 120 }),
    '整页极矮时高度夹到 120（frame 不能变成一条线）')
  assert(bd.initialFrameSizeFor(PHONE, 0) === null && bd.initialFrameSizeFor(PHONE, NaN) === null,
    'documentHeight 非法 → null（保持首帧猜测，不猜着缩放）')
  assert(bd.isDefaultArtifactFrame({ w: 322, h: 698 }, PHONE) === true, '没被手缩过的首帧 = 自动首帧')
  assert(bd.isDefaultArtifactFrame({ w: 322, h: 2458 }, PHONE) === false, '已按整页比例调过 → 不再是自动首帧')
  assert(bd.isDefaultArtifactFrame({ w: 400, h: 698 }, PHONE) === false, '用户手改过宽度 → 不再自动改')
  assert(bd.artifactFrameWidth(100) === 240 && bd.artifactFrameWidth(9000) === 400,
    '基准宽度夹在 240..400（不按画布尺寸自动适配）')
}

// ===== 12. 快照健康（fresh 优先，stale 说明旧版本图）=====
function snapshotHealthCases() {
  const snap = (key) => ({
    key, dataUrl: 'data:image/webp;base64,AAA', width: 393, height: 3000, documentHeight: 3000,
    dpr: 1, scaled: false, cached: false, scheme: 'light', at: 0,
  })
  const k7 = bd.snapshotKeyFor({ artifactId: 'art_a', version: 7, entry: 'e', viewport: PHONE, scheme: 'light' })
  const map = { [k7]: snap(k7) }
  assert(bd.snapshotHealthOf('art_a', 7, map) === 'fresh', '当前版本有整页图 → fresh')
  assert(bd.snapshotHealthOf('art_a', 8, map) === 'stale', '只有别的版本的图 → stale（画面上是旧版）')
  assert(bd.snapshotHealthOf('art_a', 8, {}) === 'unknown', '一张都没有 → unknown（不是过期）')
  assert(bd.snapshotHealthOf('art_a', 0, map) === 'unknown', 'effective 未知 → unknown')
  assert(bd.mergeCoverHealth('stale', 'fresh') === 'fresh' && bd.mergeCoverHealth('unknown', 'stale') === 'stale' &&
    bd.mergeCoverHealth('unknown', 'unknown') === 'unknown', '封面/快照合成：fresh > stale > unknown')
}

// ===== 13. 设备预设 / 换设备 / ⌥ reflow（P0-C2 的纯函数）=====
function deviceCases() {
  // ① 预设表与计划 §2.2 逐行一致（尺寸写错 = 手机页按桌面宽渲染，肉眼才发现）。
  const table = bd.DEVICE_PRESETS.map((p) => `${p.id}:${p.w}x${p.h}`)
  const want = [
    'iphone-16:393x852',
    'iphone-se:375x667',
    'pixel-8:412x915',
    'ipad-mini:744x1133',
    'ipad-pro-11:834x1194',
    'laptop:1280x800',
    'desktop:1440x900',
  ]
  assert(JSON.stringify(table) === JSON.stringify(want),
    `预设表 = 计划 §2.2 的 7 个（实际 ${table.join(' ')}）`)
  assert(bd.DEVICE_PRESETS.every((p) => Number.isInteger(p.w) && Number.isInteger(p.h) && !!p.label),
    '每个预设都有整数尺寸与型号名')
  assert(bd.DEFAULT_DEVICE_PRESET_ID === 'desktop' && bd.DEVICE_RECENT_CUSTOM_MAX === 5,
    '默认设备 = desktop；最近自定义记住 5 个')
  assert(bd.devicePresetById('iphone-16').w === 393 && bd.devicePresetById('custom') === undefined &&
    bd.devicePresetById('nope') === undefined, 'devicePresetById：只认 7 个真预设（custom 不是尺寸）')
  assert(bd.devicePresetOf({ w: 412, h: 915 }) === 'pixel-8' &&
    bd.devicePresetOf({ w: 500, h: 700 }) === 'custom' && bd.devicePresetOf(null) === 'custom',
    'devicePresetOf：命中预设 / 不命中 = custom')
  assert(bd.deviceNameOf({ w: 393, h: 852 }) === 'iPhone 16' && bd.deviceNameOf({ w: 500, h: 700 }) === '',
    'deviceNameOf：命中给型号名，自定义给空串（由 UI 用 i18n 补）')

  // ② viewportForPreset：只改 w/h，dpr/fit/capture/scrollY 原样保留。
  const base = { w: 393, h: 852, dpr: 2, fit: 'fill', capture: 'full', scrollY: 120 }
  const laptop = bd.viewportForPreset('laptop', base)
  assert(canonStr(laptop) === canonStr({ w: 1280, h: 800, dpr: 2, fit: 'fill', capture: 'full', scrollY: 120 }),
    '换预设保留 dpr / fit / capture / scrollY（换宽度不该把 Fill 改回 Responsive）')
  assert(canonStr(bd.viewportForPreset('iphone-se')) === canonStr({ ...bd.DEFAULT_ARTIFACT_VIEWPORT, w: 375, h: 667 }),
    '没有当前视口 → 用缺省（整页 1x / responsive）')
  // 未知 / 空 / 非法 current：预设不认识 → null（调用方据此不动文档）。
  for (const bad of ['', 'iphone-99', 'IPHONE-16', null, undefined, 42]) {
    assert(bd.viewportForPreset(bad, base) === null, `未知预设 ${JSON.stringify(bad)} → null（不改文档）`)
  }
  assert(canonStr(bd.viewportForPreset('custom', base)) === canonStr({ ...base, w: 393, h: 852 }),
    'custom 没有尺寸可造 → 保留当前 w/h（真正的新尺寸走 viewportForCustomSize）')
  assert(canonStr(bd.viewportForPreset('desktop', { w: 393, h: 852, dpr: 9, fit: 'nope' })) ===
    canonStr({ ...bd.DEFAULT_ARTIFACT_VIEWPORT }), '坏 current 不把坏值带进新视口（退回缺省）')

  // ③ 自定义尺寸：整数 + 范围，越界 fail closed（不夹到边界）。
  const custom = bd.viewportForCustomSize(500.4, 900.6, base)
  assert(canonStr(custom) === canonStr({ ...base, w: 500, h: 901 }), '自定义尺寸四舍五入成整数')
  assert(bd.viewportForCustomSize(159, 900, base) === null, '宽 < 160 → null')
  assert(bd.viewportForCustomSize(4097, 900, base) === null, '宽 > 4096 → null')
  assert(bd.viewportForCustomSize(500, 119, base) === null, '高 < 120 → null')
  assert(bd.viewportForCustomSize(500, 8193, base) === null, '高 > 8192 → null')
  assert(bd.viewportForCustomSize(NaN, 900, base) === null && bd.viewportForCustomSize(500, 'x', base) === null,
    '非数字 → null')
  assert(canonStr(bd.viewportForCustomSize(160, 120, base)) === canonStr({ ...base, w: 160, h: 120 }),
    '边界值 160×120 合法')

  // ④ 最近的自定义尺寸：新的在前、按尺寸去重、最多 5 条（内存，不落 schema）。
  let recent = []
  for (const [w, h] of [[500, 700], [600, 800], [500, 700], [700, 900], [800, 1000], [900, 1100], [1000, 1200]]) {
    recent = bd.pushRecentCustomSize(recent, { w, h })
  }
  assert(recent.length === 5, '最多记 5 条')
  assert(recent[0].w === 1000 && recent[1].w === 900 && recent[2].w === 800, '最新的在前')
  assert(recent.filter((r) => r.w === 500 && r.h === 700).length === 1, '同一个尺寸只留一条（重新用到最前）')
  assert(bd.pushRecentCustomSize(recent, { w: 0, h: 10 }).length === 5, '非法尺寸不入栈（原样返回）')

  // ⑤ 头部尺寸信息：高来自 documentHeight，不知道就不写「整页」。
  assert(canonStr(bd.viewportSizeInfo({ w: 393, h: 852 }, 3000)) === canonStr({ w: 393, h: 3000, fullPage: true }),
    '快照已知 → 393×3000 · 整页')
  assert(canonStr(bd.viewportSizeInfo({ w: 393, h: 852 }, 0)) === canonStr({ w: 393, h: 852, fullPage: false }),
    '快照未知 → 退回设计视口高，且不标整页')
  assert(canonStr(bd.viewportSizeInfo({ w: 393, h: 852 }, null)) === canonStr({ w: 393, h: 852, fullPage: false }),
    'documentHeight 缺失 → 同上')

  // ⑥ 换预设时的 frame：宽度还是自动值才动（手缩过的只换视口）。
  const phoneVp = { ...bd.DEFAULT_ARTIFACT_VIEWPORT, w: 393, h: 852 }
  const autoFrame = { x: 100, y: 100, w: 322, h: 698 }  // = artifactFrameWidth(393)
  const grown = bd.frameForPresetChange(autoFrame, phoneVp, { ...phoneVp, w: 1440, h: 900 })
  assert(canonStr(grown) === canonStr({ x: 61, y: 324, w: 400, h: 250 }),
    '自动宽度的卡片换桌面 → 400×250，围着原来的中心')
  assert(bd.frameForPresetChange({ ...autoFrame, w: 500 }, phoneVp, { ...phoneVp, w: 1440, h: 900 }) === null,
    '用户手缩过宽度 → 返回 null（只换视口，不挪卡片）')
  assert(bd.frameForPresetChange(autoFrame, phoneVp, phoneVp) === null, '目标尺寸与现在相同 → null（不进历史）')

  // ⑦ ⌥ 缩放的判据：宽度变 = 改设计宽度；宽度没变 = 只缩快照（返回 null）。
  const alt = bd.viewportAfterAltResize(phoneVp, { w: 768, h: 698 }, 322)
  assert(alt && alt.w === 768 && alt.h === 852,
    '⌥ 缩放：viewport.w 跟随画框宽；h 保持不变（整页里 h 只是最小视口高）')
  assert(alt.dpr === 1 && alt.fit === 'responsive' && alt.capture === 'full', '⌥ 缩放保留其余字段')
  assert(bd.viewportAfterAltResize(phoneVp, { w: 322, h: 900 }, 322) === null,
    '只拉高/拉低（宽度没变）→ null：⌥ 不该把 393 的设计宽度改成 322 的画框宽')
  assert(bd.viewportAfterAltResize(null, { w: 0, h: 10 }) === null, '非法 frame 宽 → null')
  const clampW = bd.viewportAfterAltResize(phoneVp, { w: 9999, h: 800 }, 322)
  assert(clampW && clampW.w === 4096, '⌥ 拖到超宽 → 夹到 4096（frame 可以有任意大小，视口必须有界）')
  const fromLegacy = bd.viewportAfterAltResize(bd.effectiveArtifactViewport(undefined, { w: 480, h: 320 }), { w: 900, h: 320 }, 480)
  assert(fromLegacy && fromLegacy.w === 900, 'schema 1 节点（无 viewport）⌥ 缩放 → 落成显式视口')
  assert(bd.viewportAfterAltResize(phoneVp, { w: 393, h: 600 }, 322) === null,
    '拖到刚好等于当前设计宽度 → null（没有实际变化就不进历史）')
}

// ===== 14. schemaUpgraded 的转发链（静态检查）=====
// bridge 已经回 schemaUpgraded（Go 侧有单测），但它必须一路搬到渲染层：主进程丢字段
// 是这类"只在旧板上发生"的静默 bug 最常见的断点。
function schemaUpgradedCases() {
  const main = readFileSync(join(__dirname, '../electron/main.ts'), 'utf8')
  const preload = readFileSync(join(__dirname, '../electron/preload.ts'), 'utf8')
  const types = readFileSync(join(__dirname, '../src/transport/types.ts'), 'utf8')
  const mainBlock = main.slice(main.indexOf("ipcMain.handle('artifact:board-get'"), main.indexOf("ipcMain.handle('artifact:board-save'"))
  assert(mainBlock.includes('schemaUpgraded: d.schemaUpgraded'),
    'main.ts：artifact:board-get 转发 schemaUpgraded（不是丢掉）')
  assert(mainBlock.includes("typeof d.schemaUpgraded === 'boolean'"),
    'main.ts：只透传布尔值（bridge 没给就不写这个字段）')
  assert(/interface ArtifactBoardGetReplyWire \{[^}]*schemaUpgraded\?: boolean/.test(preload),
    'preload.ts：ArtifactBoardGetReplyWire 带 schemaUpgraded')
  const typesBlock = types.slice(types.indexOf('export interface ArtifactBoardGetReply {'),
    types.indexOf('export interface ArtifactBoardDuplicateReply'))
  assert(typesBlock.includes('schemaUpgraded?: boolean'),
    'transport/types.ts：ArtifactBoardGetReply 带 schemaUpgraded')
}

// ===== 15. 视口 UI 的接线（静态检查：默认不裁切 / 头部尺寸 / 入口都在）=====
// 这些是"只有真浏览器才看得出来"的东西里最容易写错、也最贵的那几条：
//   · 默认取景一旦变成 cover，手机页会被裁掉（计划 §3.1.1 的红线）；
//   · 头部显示 frame 尺寸而不是 documentHeight（§3.1.2 明确禁止）；
//   · 设备菜单只在一个入口出现（多选/单选各一个入口，漏一个用户就改不了）。
function uiWiringCases() {
  const css = readFileSync(join(__dirname, '../src/components/board/board.css'), 'utf8')
  const nodeView = readFileSync(join(__dirname, '../src/components/board/ArtifactNodeView.tsx'), 'utf8')
  const page = readFileSync(join(__dirname, '../src/components/board/BoardPage.tsx'), 'utf8')
  const picker = readFileSync(join(__dirname, '../src/components/board/BoardPicker.tsx'), 'utf8')
  const i18n = readFileSync(join(__dirname, '../src/i18n.ts'), 'utf8')

  const baseAt = css.indexOf('.board-node-shot img {')
  const baseRule = baseAt < 0 ? '' : css.slice(baseAt, css.indexOf('}', baseAt))
  assert(/object-fit:\s*contain/.test(baseRule), 'base 规则（所有快照）= contain')
  assert(!/object-fit:\s*cover/.test(baseRule), 'base 规则里没有 cover（默认永不裁切）')
  assert(/object-position:\s*top center/.test(baseRule), 'object-position 仍是 top center')
  assert(/\[data-fit='fill'\] img\s*\{[^}]*object-fit:\s*cover/.test(css),
    'cover 只出现在 [data-fit=fill] 里（只有显式 Fill 才裁切）')
  for (const fit of ['responsive', 'fit']) {
    assert(new RegExp(`\\[data-fit='${fit}'\\] img[^{]*\\{[^}]*object-fit:\\s*contain`).test(css),
      `${fit} 显式 contain（与 Fit/Fill 的语义一致）`)
  }

  assert(nodeView.includes('data-board-node-size='), '节点头部写 data-board-node-size（e2e 读它）')
  assert(nodeView.includes('data-board-node-fit={viewport.fit}'), '节点写 data-board-node-fit（取景态）')
  assert(nodeView.includes('viewportSizeInfo(viewport, snapshot?.documentHeight)'),
    '头部的高来自 documentHeight（不是 frame.h / viewport.h）')
  assert(nodeView.includes("data-board-node-fit-label={viewport.fit}") && nodeView.includes('board-node-fit'),
    '取景徽标渲染在卡头（可见的 Responsive/Fit/Fill）')
  assert(nodeView.includes('variant="chip"'), '节点头部有设备菜单入口（chip）')
  assert(page.includes('variant="bar"'), '选区工具条有设备菜单入口（bar，多选一起改）')
  assert(picker.includes('data-board-picker-device') && picker.includes('viewportForPreset(device)'),
    '产物选择器能把设备带进 addArtifactNode')

  // 顶栏宽度分配（P0-D 回归）：长描述不许把右侧动作组（关闭/导出/Ask）挤出窗口。
  const ruleOf = (sel) => {
    const at = css.indexOf(sel)
    if (at < 0) return ''
    const open = css.indexOf('{', at)
    return css.slice(open + 1, css.indexOf('}', open))
  }
  assert(/flex:\s*0 0 auto/.test(ruleOf('.board-topbar-actions')),
    '右组 flex-shrink:0（关闭/导出/Ask 永远留在窗口里）')
  assert(/flex:\s*1 1 auto/.test(ruleOf('.board-topbar-left')), '左组承担全部收缩（flex: 1 1 auto）')
  const subtitleRule = ruleOf('.board-subtitle-main {')
  for (const decl of ['min-width: 0', 'overflow: hidden', 'text-overflow: ellipsis', 'white-space: nowrap']) {
    assert(subtitleRule.includes(decl), `描述可收缩并可省略：${decl}`)
  }
  assert(/\.board-title-input\.board-subtitle-main\s*\{[^}]*min-width:\s*0/.test(css),
    '描述在编辑态也不许撑开顶栏（input 的 min-width 90px 不适用于描述）')

  for (const key of ['bd.fit.responsive', 'bd.fit.fit', 'bd.fit.fill', 'bd.device', 'bd.device.custom']) {
    const hits = i18n.split(`'${key}'`).length - 1
    assert(hits === 2, `${key} 中英两份都在（实际 ${hits}）`)
  }
}

async function main() {
  console.log('Board 渲染侧模型（Phase 1）')
  emptyCases()
  isArtifactCases()
  fromWhiteboardCases()
  toWhiteboardCases()
  wireCases()
  versionCases()
  healthCases()
  dragCases()
  templateCases()
  viewportCases()
  snapshotCases()
  snapshotHealthCases()
  deviceCases()
  schemaUpgradedCases()
  uiWiringCases()
  roundTripCases()
  console.log(`\n全部通过（${pass} 项）`)
}

main().catch((e) => {
  console.error(`\n❌ ${e.message}`)
  process.exitCode = 1
})
