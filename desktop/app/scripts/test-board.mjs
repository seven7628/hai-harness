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
//      因为 bridge 重编码 JSON 时键序会变，但内容不能变。
//
// 用法：cd desktop/app && npm run test:board
// 退出码：全通过 0；任一断言失败非 0。
import { build } from 'esbuild'
import { mkdtempSync } from 'node:fs'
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
  assert(b.schema === 1 && bd.BOARD_SCHEMA === 1, 'emptyBoard 是 schema 1（与 Go 的 boardSchema 同数）')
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

  assert(board.schema === 1, '转换结果是 schema 1')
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
  assert(wire.schema === 1 && wire.title === '富场景', 'wire 保留 schema/title')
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
  roundTripCases()
  console.log(`\n全部通过（${pass} 项）`)
}

main().catch((e) => {
  console.error(`\n❌ ${e.message}`)
  process.exitCode = 1
})
