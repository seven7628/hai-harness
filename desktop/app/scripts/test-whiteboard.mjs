#!/usr/bin/env node
// 白板 Slice 1 的数据层验收（Node 直接跑，无需浏览器/Electron）：纯函数 lib/whiteboard.ts。
//
// 为什么单独钉这几组：
//   ① applyOps 是**唯一**写入口 —— UI 手势和 Agent 的 JSON 都走它。它的不变式一旦破了，
//      症状是"删了卡片但箭头还连着虚空""Agent 改 id 后下一轮找不到元素"这类难查的问题；
//   ② 箭头取元素边缘最近点（不是中心）：拖动卡片时线要从卡片边缘出发，取中心会插进卡里；
//   ③ 新板默认是**空板**（emptyWhiteboardScene）；seed 只是「大模型训练知识地图」示例模板，
//      用户主动插入（5 张主卡 + 4 张小卡 + 4 根箭头）。两者都不能塌 —— 空板不合法就存不出去，
//      模板结构塌了示例就没意义；
//   ④ 回复解析是 Ask Agent 闭环的唯一入口：解析器宽进（围栏/裸 JSON/whiteboard_ops），
//      但不能把解释文字当成操作。
//
// 用法：cd desktop/app && npm run test:whiteboard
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
const near = (a, b, eps = 1e-6) => Math.abs(a - b) <= eps

// esbuild 打包真实模块 → CJS → require（与其它 test:*.mjs 同一套习惯）
const dir = mkdtempSync(join(tmpdir(), 'whiteboard-'))
const outfile = join(dir, 'whiteboard.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/whiteboard.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
})
const wb = require(outfile)

// ===== 0. 空板：新白板的默认内容（不是示例知识地图）=====
function blankCases() {
  const blank = wb.emptyWhiteboardScene()
  assert(blank.schema === 1, '空板也是 schema 1')
  assert(blank.title === '', '空板没有标题')
  assert(blank.elements.length === 0 && blank.arrows.length === 0, '空板没有元素/箭头')
  // 空板必须过得了自己的校验器，否则「新建即空白」会变成「新建即存不出去」。
  assert(wb.isWhiteboardScene(blank), '空板必须是合法场景（Go 校验器也要能收）')
  const parsed = wb.parseSceneValue(blank)
  assert(parsed !== null && parsed.elements.length === 0 && parsed.title === '', '空板能往返 parseSceneValue')

  // 与 seed 一样每次返回全新对象：store 里会被就地拼装
  const a = wb.emptyWhiteboardScene()
  a.elements.push({ id: 'x', type: 'card', x: 0, y: 0, w: 1, h: 1 })
  assert(wb.emptyWhiteboardScene().elements.length === 0, '空板每次返回全新数组（不能共享引用）')

  // 模板 ≠ 默认：seed 仍然是一块有内容的成品白板，只是不再自动出现
  assert(wb.seedWhiteboard().elements.length > 0 && blank.elements.length === 0, '示例模板与默认空板必须分开')
}

// ===== 1. 示例模板 seed 结构（用户主动插入，不是新板默认）=====
function seedCases() {
  const scene = wb.seedWhiteboard()
  assert(scene.schema === 1, 'seed 必须是 schema 1')
  assert(scene.title === '大模型训练知识地图', `seed 标题：实际 ${scene.title}`)
  assert(!!scene.subtitle, 'seed 必须有副标题（参考图第二行）')

  const ids = new Set(scene.elements.map((e) => e.id))
  assert(ids.size === scene.elements.length, 'seed 的元素 id 必须唯一')

  const main = scene.elements.filter((e) => e.type === 'card' && e.y === wb.WB_ROWS.cards)
  assert(main.length === 5, `主链路 5 张卡片：实际 ${main.length}`)
  assert(main.every((c, i) => i === 0 || c.x > main[i - 1].x), '主链路卡片必须从左到右排开')
  assert(main.every((c) => c.w === wb.WB_CARD_W && c.h === wb.WB_CARD_H), '主链路卡片尺寸取布局常量')
  assert(new Set(main.map((c) => c.tone)).size >= 2, '主链路要有色调区分（参考图蓝/绿）')

  const small = scene.elements.filter((e) => e.type === 'card' && e.y === wb.WB_ROWS.small)
  assert(small.length === 4, `基础组 4 张小卡片：实际 ${small.length}`)
  assert(small.every((c) => c.body && c.body.includes('·')), '小卡片正文是项目符号列表')

  const labels = scene.elements.filter((e) => e.type === 'text')
  assert(labels.length >= 2, `分组小标题至少 2 个：实际 ${labels.length}`)
  assert(labels.every((l) => l.size <= 13), '分组标题用 12px 小字号（渲染成 section label）')

  assert(scene.arrows.length === 4, `主链路 4 根箭头：实际 ${scene.arrows.length}`)
  assert(scene.arrows.every((a) => ids.has(a.from) && ids.has(a.to)), '箭头两端必须指向存在的元素')
  assert(scene.arrows.every((a) => a.from !== a.to), '不允许自连')
  // 首尾相接成一条链：data → pretrain → midtrain → sft → align
  assert(
    scene.arrows.map((a) => a.from).join('>') === 'el-data>el-pretrain>el-midtrain>el-sft',
    '主链路箭头必须串成一条链',
  )
  assert(scene.arrows.at(-1).to === 'el-align', '链尾是「做好对齐」')

  // 深拷贝：两次 seed 互不影响（store 里会就地改）
  const a = wb.seedWhiteboard()
  a.elements[0].title = '改了'
  assert(wb.seedWhiteboard().elements[0].title !== '改了', 'seed 每次必须返回全新对象（不能共享引用）')
}

// ===== 2. applyOps：唯一的写入口 =====
function applyCases() {
  const base = wb.seedWhiteboard()
  const n = base.elements.length

  // add
  const r1 = wb.applyOps(base, [{ op: 'add', element: { id: 'el-new', type: 'card', x: 0, y: 0, w: 200, h: 100, title: '新卡' } }])
  assert(r1.applied === 1 && r1.scene.elements.length === n + 1, 'add 生效并追加元素')
  assert(base.elements.length === n, 'applyOps 不得就地修改入参场景（不可变）')
  assert(r1.scene !== base, '有变更时返回新场景对象（React 靠它判断重渲）')

  // add 重复 id → 跳过
  const r2 = wb.applyOps(r1.scene, [{ op: 'add', element: { id: 'el-new', type: 'card', x: 0, y: 0, w: 10, h: 10, title: '重复' } }])
  assert(r2.applied === 0 && r2.scene === r1.scene, '重复 id 的 add 不生效且返回原对象')
  assert(r2.skipped[0]?.reason === 'duplicate', `重复 add 的原因应是 duplicate：实际 ${r2.skipped[0]?.reason}`)

  // add 缺字段 → invalid
  const r2b = wb.applyOps(base, [{ op: 'add', element: { type: 'card' } }])
  assert(r2b.applied === 0 && r2b.skipped[0]?.reason === 'invalid', '缺 id 的 add 记为 invalid')

  // update 标题 / 色调；id、type 不可被 patch 改掉
  const r3 = wb.applyOps(base, [{
    op: 'update',
    id: 'el-pretrain',
    patch: { title: '预训练（改）', tone: 'violet', id: 'hacked', type: 'note' },
  }])
  const el3 = r3.scene.elements.find((e) => e.id === 'el-pretrain')
  assert(r3.applied === 1 && el3?.title === '预训练（改）', 'update 改标题')
  assert(el3?.tone === 'violet', 'update 改色调')
  assert(el3?.id === 'el-pretrain' && el3?.type === 'card', 'patch 不得改 id / type（Agent 下一轮还要按 id 找）')
  assert(!r3.scene.elements.some((e) => e.id === 'hacked'), 'patch 里的 id 必须被忽略')

  // update 不存在的 id
  const r3b = wb.applyOps(base, [{ op: 'update', id: 'nope', patch: { title: 'x' } }])
  assert(r3b.applied === 0 && r3b.skipped[0]?.reason === 'missing', 'update 不存在 id → missing')

  // update 箭头（label / dashed）
  const r3c = wb.applyOps(base, [{ op: 'update', id: 'a_1', patch: { label: '按词切分', dashed: true } }])
  const arrow3c = r3c.scene.arrows.find((a) => a.id === 'a_1')
  assert(r3c.applied === 1 && arrow3c?.label === '按词切分' && arrow3c?.dashed === true, 'update 也能改箭头标签/虚线')

  // remove 元素 → 连带删掉它的箭头
  const r4 = wb.applyOps(base, [{ op: 'remove', id: 'el-pretrain' }])
  assert(!r4.scene.elements.some((e) => e.id === 'el-pretrain'), 'remove 删掉元素')
  assert(
    !r4.scene.arrows.some((a) => a.from === 'el-pretrain' || a.to === 'el-pretrain'),
    'remove 必须清理关联箭头（否则留下指向虚空的线）',
  )
  assert(r4.scene.arrows.length === base.arrows.length - 2, `入链出链两根都要没：剩 ${r4.scene.arrows.length}`)
  assert(r4.scene.arrows.length === 2, '删中间卡后只剩首尾两段')

  // remove 箭头本身
  const r4b = wb.applyOps(base, [{ op: 'remove', id: 'a_2' }])
  assert(r4b.applied === 1 && r4b.scene.arrows.length === base.arrows.length - 1, 'remove 也能直接删箭头')

  // remove 不存在 → missing
  const r4c = wb.applyOps(base, [{ op: 'remove', id: 'ghost' }])
  assert(r4c.applied === 0 && r4c.scene === base && r4c.skipped[0]?.reason === 'missing', 'remove 不存在 id → missing 且原样返回')

  // connect：id 递增、默认无标签
  const r5 = wb.applyOps(base, [{ op: 'connect', from: 'el-data', to: 'el-align', label: '跳过中间' }])
  const added = r5.scene.arrows.at(-1)
  assert(r5.applied === 1 && r5.scene.arrows.length === base.arrows.length + 1, 'connect 新增箭头')
  assert(added?.id === 'a_5', `新箭头 id 按 a_<n> 递增：实际 ${added?.id}`)
  assert(added?.from === 'el-data' && added?.to === 'el-align' && added?.label === '跳过中间', 'connect 记录两端与标签')

  // connect 重复 / 自连 / 缺端点
  const dup = wb.applyOps(base, [{ op: 'connect', from: 'el-data', to: 'el-pretrain' }])
  assert(dup.applied === 0 && dup.skipped[0]?.reason === 'duplicate', '同一对元素重复连线 → duplicate')
  const self = wb.applyOps(base, [{ op: 'connect', from: 'el-data', to: 'el-data' }])
  assert(self.applied === 0 && self.skipped[0]?.reason === 'invalid', '自连 → invalid')
  const miss = wb.applyOps(base, [{ op: 'connect', from: 'el-data', to: 'ghost' }])
  assert(miss.applied === 0 && miss.skipped[0]?.reason === 'missing', '连到不存在的元素 → missing')

  // disconnect
  const r6 = wb.applyOps(base, [{ op: 'disconnect', id: 'a_3' }])
  assert(r6.applied === 1 && !r6.scene.arrows.some((a) => a.id === 'a_3'), 'disconnect 按 id 删除箭头')
  const r6b = wb.applyOps(base, [{ op: 'disconnect', id: 'a_99' }])
  assert(r6b.applied === 0 && r6b.skipped[0]?.reason === 'missing', 'disconnect 不存在 id → missing')

  // set_title：只给 title 时保留副标题
  const r7 = wb.applyOps(base, [{ op: 'set_title', title: '新标题' }])
  assert(r7.scene.title === '新标题' && r7.scene.subtitle === base.subtitle, 'set_title 不带 subtitle 时保留原副标题')
  const r7b = wb.applyOps(base, [{ op: 'set_title', title: '新标题', subtitle: '新副标题' }])
  assert(r7b.scene.subtitle === '新副标题', 'set_title 带 subtitle 时一起改')
  const r7c = wb.applyOps(base, [{ op: 'set_title', title: '   ' }])
  assert(r7c.applied === 0 && r7c.skipped[0]?.reason === 'invalid', '空标题 → invalid（不允许把白板改到没名字）')

  // 空 ops / 未知 op
  const r8 = wb.applyOps(base, [])
  assert(r8.applied === 0 && r8.scene === base, '空 ops 原样返回（不产生空历史）')
  const r9 = wb.applyOps(base, [{ op: 'teleport', id: 'el-data' }])
  assert(r9.applied === 0 && r9.skipped[0]?.reason === 'unknown', '未知 op → unknown 而不是崩溃')

  // 批量：一条生效一条失败 → applied 只数生效的
  const r10 = wb.applyOps(base, [
    { op: 'update', id: 'el-data', patch: { title: 'A' } },
    { op: 'update', id: 'ghost', patch: { title: 'B' } },
  ])
  assert(r10.applied === 1 && r10.skipped.length === 1, 'applied 只数真正生效的 op（toast 文案用它）')

  // 归一化：越界尺寸被夹住
  const r11 = wb.applyOps(base, [{ op: 'update', id: 'el-data', patch: { w: 1, h: -5 } }])
  const el11 = r11.scene.elements.find((e) => e.id === 'el-data')
  assert(el11.w >= 24 && el11.h >= 16, `宽高夹最小值：实际 ${el11.w}x${el11.h}`)
}

// ===== 3. 箭头几何：元素边缘最近点 =====
function geometryCases() {
  // 水平相邻：左卡右边中点 ↔ 右卡左边中点
  const a = { x: 0, y: 0, w: 100, h: 100 }
  const b = { x: 200, y: 0, w: 100, h: 100 }
  const h = wb.arrowEndpoints(a, b)
  assert(h.x1 === 100 && h.y1 === 50, `起点在左卡右边缘：实际 (${h.x1},${h.y1})`)
  assert(h.x2 === 200 && h.y2 === 50, `终点在右卡左边缘：实际 (${h.x2},${h.y2})`)
  assert(h.mx === 150 && h.my === 50, '中点用于箭头标签定位')

  // 垂直相邻
  const v = wb.arrowEndpoints({ x: 0, y: 0, w: 100, h: 100 }, { x: 0, y: 200, w: 100, h: 100 })
  assert(v.x1 === 50 && v.y1 === 100, `起点在下边缘：实际 (${v.x1},${v.y1})`)
  assert(v.x2 === 50 && v.y2 === 200, `终点在上边缘：实际 (${v.x2},${v.y2})`)

  // 斜对角：落角点，不是中心
  const d = wb.arrowEndpoints({ x: 0, y: 0, w: 100, h: 100 }, { x: 100, y: 100, w: 100, h: 100 })
  assert(d.x1 === 100 && d.y1 === 100, `对角时起点落在角点：实际 (${d.x1},${d.y1})`)

  // 无论目标在哪个方向，端点都必须落在矩形边界上
  const from = { x: 0, y: 0, w: 120, h: 80 }
  const dirs = [
    { x: 400, y: 0, w: 100, h: 100 },
    { x: -400, y: 0, w: 100, h: 100 },
    { x: 0, y: 400, w: 100, h: 100 },
    { x: 0, y: -400, w: 100, h: 100 },
    { x: 300, y: 300, w: 100, h: 100 },
  ]
  for (const to of dirs) {
    const p = wb.arrowEndpoints(from, to)
    const onEdge = (pt, r) =>
      (near(pt.x, r.x) || near(pt.x, r.x + r.w)) ? pt.y >= r.y - 1e-6 && pt.y <= r.y + r.h + 1e-6
        : near(pt.y, r.y) || near(pt.y, r.y + r.h) ? pt.x >= r.x - 1e-6 && pt.x <= r.x + r.w + 1e-6 : false
    assert(onEdge({ x: p.x1, y: p.y1 }, from), `起点必须落在源矩形边界上（目标 ${JSON.stringify(to)}）`)
    assert(onEdge({ x: p.x2, y: p.y2 }, to), `终点必须落在目标矩形边界上（目标 ${JSON.stringify(to)}）`)
  }

  // 中心重合的退化情况不产生 NaN
  const same = wb.arrowEndpoints({ x: 0, y: 0, w: 10, h: 10 }, { x: 0, y: 0, w: 10, h: 10 })
  assert(Number.isFinite(same.x1) && Number.isFinite(same.y2), '重叠元素不产生 NaN')
}

// ===== 4. 视口数学：锚点缩放 / 适配 =====
function viewportCases() {
  const vp = { x: 100, y: 50, k: 1.5 }
  const anchor = { x: 300, y: 200 }
  const before = wb.screenToWorld(vp, anchor)
  const zoomed = wb.zoomViewportAt(vp, anchor, 3)
  const after = wb.screenToWorld(zoomed, anchor)
  assert(zoomed.k === 3, '缩放档位生效')
  assert(near(before.x, after.x) && near(before.y, after.y), 'Ctrl+滚轮缩放时指针下的世界点必须不动')

  assert(wb.zoomViewportAt(vp, anchor, 99).k === wb.ZOOM_MAX, `缩放上限 ${wb.ZOOM_MAX}`)
  assert(wb.zoomViewportAt(vp, anchor, 0).k === wb.ZOOM_MIN, `缩放下限 ${wb.ZOOM_MIN}`)

  const scene = wb.seedWhiteboard()
  const size = { w: 1200, h: 800 }
  const fit = wb.fitViewport(wb.sceneBounds(scene), size, 64)
  assert(fit.k > wb.ZOOM_MIN && fit.k <= 1, `适配不放大超过 100%：实际 ${fit.k}`)
  const bounds = wb.sceneBounds(scene)
  const tl = wb.worldToScreen(fit, { x: bounds.x, y: bounds.y })
  const br = wb.worldToScreen(fit, { x: bounds.x + bounds.w, y: bounds.y + bounds.h })
  assert(tl.x >= 0 && tl.y >= 0 && br.x <= size.w && br.y <= size.h, '适配后整块白板落在画布内')

  // 板头也在边界里（只有标题、没有元素时不至于退化）
  const empty = { schema: 1, title: '空板', elements: [], arrows: [] }
  const eb = wb.sceneBounds(empty)
  assert(eb.w > 0 && eb.h > 0, '空场景的边界取板头（fit 不会除以 0）')
}

// ===== 5. 持久化：序列化 / 宽松校验 =====
function storageCases() {
  assert(wb.whiteboardStorageKey('/ws/demo') === 'go-code.whiteboard.v1./ws/demo', '持久化键按工作区分桶')
  assert(wb.whiteboardStorageKey('') === 'go-code.whiteboard.v1.default', '没有工作区时落 default 桶')

  const scene = wb.seedWhiteboard()
  const raw = wb.serializeScene(scene, { x: 12, y: 34, k: 0.5 })
  const back = wb.parseSavedScene(raw)
  assert(!!back, '自己写出的存档必须能读回来')
  assert(back.scene.title === scene.title && back.scene.elements.length === scene.elements.length, '场景内容往返不丢')
  assert(back.viewport?.k === 0.5 && back.viewport?.x === 12, '视口一起往返（关掉再打开回到原位）')
  assert(back.updatedAt > 0, 'updatedAt 用于「最后保存」判断')

  assert(wb.parseSavedScene('not json') === null, '坏 JSON → null（回落到空板，不让白板打不开）')
  assert(wb.parseSavedScene(null) === null, '没有存档 → null')
  assert(wb.parseSavedScene(JSON.stringify({ scene: { schema: 2, title: 'x', elements: [], arrows: [] } })) === null, 'schema 不符 → null')

  // 存档里混进坏元素：过滤而不是整块拒绝
  const messy = JSON.stringify({
    scene: { schema: 1, title: 't', elements: [{ id: 'a', type: 'card', x: 0, y: 0, w: 10, h: 10, title: 'ok' }, { type: 'card' }], arrows: [{ id: 'x', from: 'a' }, null] },
    updatedAt: 1,
  })
  const fixed = wb.parseSavedScene(messy)
  assert(fixed?.scene.elements.length === 1, '缺 id 的元素被丢掉')
  assert(fixed?.scene.arrows.length === 0, '缺 from/to 的箭头被丢掉')

  // 前后端场景契约（P1-3）：Go 的 ValidateWhiteboardScene 放过的形状，parseSceneValue
  // 必须能解析 —— title / arrows 可省（补默认值），elements 必填。
  const bare = wb.parseSceneValue({ schema: 1, elements: [] })
  assert(bare && bare.title === '' && bare.arrows.length === 0, '缺 title/arrows → 空串/空数组，不是打不开')
  const noArrows = wb.parseSceneValue({
    schema: 1, title: 't', elements: [{ id: 'c1', type: 'card', x: 1, y: 2, w: 3, h: 4 }],
  })
  assert(noArrows?.arrows.length === 0 && noArrows.elements.length === 1, '缺 arrows 仍能解析元素')
  assert(wb.parseSceneValue({ schema: 1, title: 't' }) === null, 'elements 必填：缺了不猜')
  assert(wb.parseSceneValue({ schema: 1, title: 7, elements: [] }) === null, 'title 给了就必须是字符串')
  const noType = wb.parseSceneValue({ schema: 1, elements: [{ id: 'x' }] })
  assert(noType && noType.elements.length === 0, '缺 type 的元素不渲染')

  // 内容指纹：viewport 不算内容（自己保存的 published 回声不该清空撤销历史）
  const keyA = wb.sceneContentKey(wb.seedWhiteboard())
  const keyB = wb.sceneContentKey({ ...wb.seedWhiteboard(), viewport: { x: 9, y: 9, k: 2 } })
  assert(keyA === keyB, 'sceneContentKey 忽略 viewport')
  // bridge 保存时按字典序重编码 JSON：键序不同但内容相同，不能判成"变了"（会清空撤销历史）
  const ordered = { schema: 1, title: 't', elements: [{ id: 'c1', type: 'card', x: 1, y: 2, w: 3, h: 4 }], arrows: [] }
  const reordered = { schema: 1, arrows: [], elements: [{ type: 'card', h: 4, w: 3, id: 'c1', y: 2, x: 1 }], title: 't' }
  assert(wb.sceneContentKey(ordered) === wb.sceneContentKey(reordered), 'sceneContentKey 对键序稳定')
}

// ===== 6. Ask Agent：prompt 与回复解析 =====
function askCases() {
  const scene = wb.seedWhiteboard()
  const prompt = wb.buildAskPrompt({ scene, selection: ['el-pretrain', 'el-midtrain'], instruction: '把这两张卡片的标题改成蓝色' })
  assert(prompt.includes('```json'), 'prompt 里给出输出契约（一个 json 代码块）')
  assert(prompt.includes('el-pretrain') && prompt.includes('el-midtrain'), 'prompt 带选中元素')
  assert(prompt.includes('把这两张卡片的标题改成蓝色'), 'prompt 带用户要求')
  assert(prompt.includes('大模型训练知识地图'), 'prompt 带当前场景标题')
  // 场景摘要只给 id/类型/文案/色调，不给坐标（省 token）；坐标只在 add 的示例里出现
  const summary = wb.sceneSummary(scene)
  assert(!/"x":|x:/.test(summary), '场景摘要省略坐标（省 token）')
  assert(summary.includes('el-data | card | 数据准备'), '场景摘要按「id | 类型 | 文案」列元素')
  assert(summary.includes('a_1: el-data → el-pretrain'), '场景摘要列出箭头两端（Agent 才知道连线结构）')

  // artifact 模式（P1-4 / P1-6）：只教「读文件 → 只改字段 → write_file → publish」。
  // 同时出现 ops DSL 会让模型只回 JSON、不写文件，和 Agent 的 write_file 抢同一个文件。
  const artifactPrompt = wb.buildAskPrompt({
    scene,
    selection: ['el-pretrain'],
    instruction: '把标题改成蓝色',
    artifact: { artifactId: 'art_1', entry: 'artifacts/wb/whiteboard.json' },
  })
  assert(!artifactPrompt.includes('{"op":'), 'artifact prompt 不得包含 ops DSL')
  assert(!artifactPrompt.includes('add 必须带完整元素'), 'artifact prompt 不得教 add 元素语法')
  assert(artifactPrompt.includes('read_file') && artifactPrompt.includes('write_file'), 'artifact prompt 要求先读后写')
  assert(artifactPrompt.includes('artifact_publish'), 'artifact prompt 要求发布新版本')
  assert(artifactPrompt.includes('保留所有元素的 x/y/w/h'), 'artifact prompt 明确保留坐标与未涉及元素')
  assert(/"x":\s*\d+/.test(artifactPrompt) && /"y":\s*\d+/.test(artifactPrompt), 'artifact prompt 带坐标（摘要会诱使模型重写版式）')
  assert(artifactPrompt.includes('el-data') && artifactPrompt.includes('a_1'), 'artifact prompt 是完整场景（含未选中元素与箭头）')
  assert(artifactPrompt.includes('el-pretrain'), 'artifact prompt 带选中元素 id')

  // ① 围栏 + 前后解释文字
  const fenced = '好的，我来改。\n```json\n{"ops":[{"op":"update","id":"el-data","patch":{"title":"X"}}]}\n```\n改好了。'
  const p1 = wb.parseOpsFromText(fenced)
  assert(p1.ops.length === 1 && p1.ops[0].id === 'el-data', '从围栏里取出 ops')
  assert(!p1.error, '成功解析时没有 error')

  // ② 裸 JSON（模型偶尔忘围栏）
  const bare = '{"ops":[{"op":"remove","id":"el-data"}]}'
  assert(wb.parseOpsFromText(bare).ops.length === 1, '裸 JSON 也认')

  // ③ whiteboard_ops 变体
  assert(wb.parseOpsFromText('{"whiteboard_ops":[{"op":"remove","id":"el-data"}]}').ops.length === 1, 'whiteboard_ops 变体也认')

  // ④ 失败原因分得开（UI 文案不同）
  assert(wb.parseOpsFromText('我不会改白板').error === 'no_json', '没有 JSON → no_json')
  assert(wb.parseOpsFromText('```json\n{"foo":1}\n```').error === 'no_ops', '有 JSON 但没有 ops → no_ops')
  assert(wb.parseOpsFromText('```json\n{ops:}\n```').error === 'bad_json', '坏 JSON → bad_json')
  assert(wb.parseOpsFromText('').error === 'no_json', '空文本 → no_json')

  // ⑤ 非法 op 被过滤，合法的留下
  const mixed = '{"ops":[{"op":"update"},{"op":"remove","id":"el-data"},{"nope":1}]}'
  const p5 = wb.parseOpsFromText(mixed)
  assert(p5.ops.length === 1 && p5.ops[0].op === 'remove', '缺 id 的 update 被过滤，合法 remove 保留')

  // ⑥ 端到端：解析出来的 ops 直接喂 applyOps
  const res = wb.applyOps(scene, p1.ops)
  assert(res.applied === 1 && res.scene.elements.find((e) => e.id === 'el-data').title === 'X', '解析结果能直接应用（闭环）')

  // ⑦ 代码块里没有 ops 但前面解释里有花括号：不能误判
  const tricky = '格式是 {"ops":[...]}\n```json\n{"note":"没有操作"}\n```'
  assert(wb.parseOpsFromText(tricky).error === 'no_ops', '解释里的示例不能当成真操作')
}

async function main() {
  console.log('白板 Slice 1 数据层')
  blankCases()
  seedCases()
  applyCases()
  geometryCases()
  viewportCases()
  storageCases()
  askCases()
  console.log(`\n全部通过（${pass} 项）`)
}

main().catch((e) => {
  console.error(`\n❌ ${e.message}`)
  process.exitCode = 1
})
