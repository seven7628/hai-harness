// 原生组件（```hai-ui）动作 → 待发送条的 store 行为回归（B-3）。
//
// 为什么单独一个脚本：`stageWidgetAction` 是通道 ② 的**唯一入口**（协议 §1：绝不推进回合），
// 它只改 store 里的一格状态，不经过任何 UI —— 浏览器 e2e 覆盖不到「两个组件各自 stage」这种
// 纯状态语义，而单槽实现（B-3 之前）的真实后果恰恰全在状态里：
//   先点 A 再点 B → A 的回答消失、A 的 `pending` 永不复位、A 的去重键还在 → 再点 A 变 duplicate。
//
// 覆盖（与 W9-BRIEF 的验收逐条对应）：
//   ① 两个组件各自 stage 不互相顶掉；
//   ② 发送 A 后 B 仍在；
//   ③ 丢弃 A 后 A 的去重键被释放（可以再次 stage）；
//   ④ 同一动作重复 stage 被去重（duplicate）；
//   ⑤ payload > 2 KB 被拒；
//   ⑥ 跨会话 stage 被拒；
//   ⑦ 编辑按 uiId 只改那一条。
//
// ⑧～⑪ 是 L2（REPORT §7）：桌面提交的 `value` **入库回归**。它们守的不是通道 ② 的
// 待发送条，而是**通道 ①**（`ask_user` 面板 → `answer_question` 命令）那条出站路径：
// 面板在 `finalValue` 里构造结构化 `value`（只有它知道点的是哪个 id），store 是**边界**，
// 只做形状/上限窄化然后原样转发。这条链一旦退化成「把 value 拼进 answer 散文」，界面上
// 一切照旧（人读的还是那句话），只有模型侧会静默失去结构 —— 所以断言必须落在
// **发往桥的 payload** 上，而不是 UI 文案。
//
// 用法：cd desktop/app && node scripts/test-hai-ui.mjs（或 npm run test:hai-ui）
import { build } from 'esbuild'
import assert from 'node:assert'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

// store 模块加载期会读 localStorage（项目树/偏好）与带 `?raw` 后缀的静态资源。
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

const dir = mkdtempSync(join(tmpdir(), 'hai-ui-'))
const outfile = join(dir, 'store-bundle.cjs')
const assetPlugin = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}

// 打包入口是一个**临时探针入口**，而不是直接打 useAppStore.ts：⑧～⑪ 要断言「发往桥的
// payload」，而唯一能看见那条 payload 的地方是 transport.send（store 在模块求值时就
// `getTransport()` 把它领走了，所以必须在同一个 bundle 里拿到**同一个**实例再包一层）。
// 探针入口只多导出 getTransport / WIDGET_VALUE_MAX_BYTES，不改任何产品模块。
//
// 清理走 finally：任何一条断言抛出（含 build / require 失败）都要把临时目录收掉、把
// `transport.send` 还原。这两件事以前都写在脚本末尾 —— 断言一红就都不可达，`/tmp` 里
// 留一个 bundle 目录，而且脚本内"先包再跑"的假桥再也没人摘掉（后续逻辑会踩到被包的 send）。
let transport = null
let origSend = null
let pass = 0
try {
  const entry = join(dir, 'entry.ts')
  writeFileSync(entry, [
    `export { useAppStore, widgetDraftKey } from ${JSON.stringify(join(__dirname, '../src/store/useAppStore'))}`,
    `export { getTransport } from ${JSON.stringify(join(__dirname, '../src/transport'))}`,
    `export { WIDGET_VALUE_MAX_BYTES } from ${JSON.stringify(join(__dirname, '../src/lib/widgetSpec'))}`,
  ].join('\n'))

  await build({
    entryPoints: [entry],
    bundle: true,
    format: 'cjs',
    platform: 'node',
    outfile,
    logLevel: 'silent',
    plugins: [assetPlugin],
  })
  const { useAppStore, widgetDraftKey, getTransport, WIDGET_VALUE_MAX_BYTES } = require(outfile)

  const WS = '/mock/w'
  const S1 = 's1'
  const draftKey = widgetDraftKey(WS, S1)

  function setup() {
    scenario++
    useAppStore.setState({
      workspace: WS,
      activeSessionId: S1,
      bridgeStatus: 'running',
      sessions: [{ id: S1, title: 't' }],
      projects: [{ path: WS, sessions: [{ id: S1, title: 't' }] }],
      views: {},
      streaming: false,
      pendingQueue: [],
      blocks: [],
      runNodes: [],
      approvals: [],
      diffs: [],
      todos: [],
      usage: { input: 0, output: 0, cacheRead: 0, reasoning: 0 },
      turns: [],
      costUsd: 0,
      toolStartTs: {},
      stagedWidgetActions: {},
      widgetRuntime: {},
    })
  }

  const staged = () => useAppStore.getState().stagedWidgetActions[draftKey] ?? []
  const stagedIds = () => staged().map((a) => a.uiId)
  /**
   * 条上某一条动作的**行 key**（S3 起 store 的 edit/discard/clear 都按它定位）。
   *
   * 为什么不再是 `uiId`：块树的一棵树可以有多个按钮（`uiId` 是树的 id），按 uiId 定位
   * 会让同树的第二个按钮顶掉第一个。组件的 key 仍是 `(会话,实例,submit,data)` 的
   * 字符串形式，所以这里按 uiId 反查一条用于测试。
   */
  const keyOf = (uiId) => staged().find((a) => a.uiId === uiId)?.key ?? ''
  // 去重表是**模块级内存**（与待发送条同寿命，刷新即清），跨场景不会自己清空 ——
  // 每个场景给 data 打个场景号，场景之间才不会互相判 duplicate。
  let scenario = 0
  // UTF-8 字节数（⑤ 的边界与 ⑨ 的口径都按它量；浏览器与 Node 都有 TextEncoder）。
  const utf8 = (s) => new TextEncoder().encode(s).length
  const stage = (uiId, text, extra = {}) =>
    useAppStore.getState().stageWidgetAction({
      sessionId: S1,
      uiId,
      blockId: 'm-1',
      kind: 'choice',
      text,
      data: { option: uiId, sc: scenario },
      ...extra,
    })

  const ok = (m) => {
    pass++
    console.log(`  ✅ ${m}`)
  }

  // ── ① 两个组件各自 stage 不互相顶掉 ────────────────────────────────────────────
  setup()
  assert.equal(stage('w-a', '用方案 A'), 'staged')
  assert.equal(stage('w-b', '用方案 B'), 'staged')
  assert.deepEqual(stagedIds(), ['w-a', 'w-b'], '两个组件必须各占一格（单槽时 B 会把 A 顶掉）')
  assert.equal(staged().find((a) => a.uiId === 'w-a')?.text, '用方案 A', 'A 的正文不能被 B 覆盖')
  ok('① 两个组件各自 stage，互不覆盖（数组里两条都在）')

  // ── ② 发送 A 后 B 仍在 ────────────────────────────────────────────────────────
  useAppStore.getState().clearStagedWidgetAction(draftKey, keyOf('w-a'))
  assert.deepEqual(stagedIds(), ['w-b'], '发送 A 之后只剩 B')
  assert.equal(staged()[0]?.text, '用方案 B')
  // 发出去的动作不该再来一次：去重键保留 → 再 stage A 得 duplicate
  assert.equal(stage('w-a', '用方案 A'), 'duplicate', '已发送的动作保留去重键（不许重复发）')
  ok('② 发送 A 后 B 仍在；已发送的 A 再点得 duplicate')

  // ── ③ 丢弃 A 后 A 的去重键被释放（可再次 stage）─────────────────────────────────
  setup()
  assert.equal(stage('w-a', '用方案 A'), 'staged')
  assert.equal(stage('w-b', '用方案 B'), 'staged')
  useAppStore.getState().discardStagedAction(draftKey, keyOf('w-a'))
  assert.deepEqual(stagedIds(), ['w-b'], '丢弃只移除 A 那一条')
  assert.equal(stage('w-a', '用方案 A'), 'staged', '丢弃后去重键必须释放（否则「丢弃 → 再点」毫无反应）')
  assert.deepEqual(stagedIds(), ['w-b', 'w-a'], '重新 stage 的 A 追加在末尾（条上显示最新一条）')
  ok('③ 丢弃 A：只移除 A、去重键释放（可再次 stage）、B 不受影响')

  // ── ④ 同一动作重复 stage 被去重 ───────────────────────────────────────────────
  setup()
  assert.equal(stage('w-a', '用方案 A'), 'staged')
  assert.equal(stage('w-a', '用方案 A'), 'duplicate', '同一 (会话,实例,动作,data) 24h 内只接受一次')
  assert.deepEqual(stagedIds(), ['w-a'], '去重不产生第二条')
  ok('④ 同一动作重复 stage → duplicate，槽位仍只有一条')

  // ── ⑤ payload > 2 KB 被拒（含**精确**边界：2048 过 / 2049 拒）────────────────────
  //
  // 两个层次，缺一不可：
  //   · 宽区间（2100 拒 / 1900 过）只证明"有个量级差不多的上限"，**包不住**它漂移；
  //   · 精确边界（2048 过 / 2049 拒）才是协议 §2 的**政策值**："value 序列化 ≤ 2 KB"，
  //     写成字面数字、**不 import 那个常量** —— import 了就会跟着常量一起漂，等于没钉。
  //     （W11 实测的反例：把 `src/lib/widgetSpec.ts` 的 `WIDGET_VALUE_MAX_BYTES` 从 2048
  //      改成 2100，只靠宽区间时本脚本全绿 exit 0 —— 2100 落在 [1911, 2110] 里。）
  setup()
  const big = 'x'.repeat(2100)
  assert.equal(stage('w-big', '大 payload', { data: { blob: big } }), 'rejected')
  assert.deepEqual(stagedIds(), [], '超限动作不得入槽')
  assert.equal(stage('w-big', '大 payload', { data: { blob: 'x'.repeat(1900) } }), 'staged', '1.9 KB 仍然合法（上限 2 KB）')

  // 精确边界。判的是 `JSON.stringify(data)` 的 UTF-8 字节数（store 侧就是这么量的）：
  //   `{"blob":"…"}` = 1 + 6 + 1 + 1 + N + 1 + 1 = 9 + N + 2 字节
  //   N=2037 → 2048（含等号，必须通过）；N=2038 → 2049（必须拒绝）。
  setup()
  assert.equal(utf8(JSON.stringify({ blob: 'x'.repeat(2037) })), 2048, '构造值：恰好 2048 字节')
  assert.equal(
    stage('w-bound-ok', '恰好 2 KB', { data: { blob: 'x'.repeat(2037) } }),
    'staged',
    '组件动作 payload 恰好 2048 字节必须通过：2048 是协议 §2 的**政策值**，不是从实现推出来的',
  )
  assert.equal(utf8(JSON.stringify({ blob: 'x'.repeat(2038) })), 2049)
  assert.equal(
    stage('w-bound-over', '多 1 字节', { data: { blob: 'x'.repeat(2038) } }),
    'rejected',
    '组件动作 payload 2049 字节必须被拒（1 字节都不许宽限：宽限就是上限漂移的开始）',
  )
  assert.deepEqual(stagedIds(), ['w-bound-ok'], '2049 那条不得入槽')
  // 意图记录（**不能替代**上面两条行为断言）：常量本身就是 2048。
  // 它红说明"有人改了常量"；上面两条红说明"改了常量且行为真的漂了"——后者才是协议断言。
  assert.equal(WIDGET_VALUE_MAX_BYTES, 2048, 'WIDGET_VALUE_MAX_BYTES 应为 2048（政策值）')
  ok('⑤ payload > 2 KB 被拒：2100 拒 / 1900 过，且精确边界 2048 通过 / 2049 拒绝')

  // ── ⑥ 跨会话 stage 被拒 ───────────────────────────────────────────────────────
  setup()
  assert.equal(
    useAppStore.getState().stageWidgetAction({ sessionId: 's2', uiId: 'w-x', kind: 'choice', text: 'x', data: { option: 'a' } }),
    'rejected',
    'sessionId 不是活跃会话 → rejected（子 agent 转录复用同一个 Markdown，漏判会写进主会话）',
  )
  assert.deepEqual(stagedIds(), [])
  assert.equal(stage('w-x', '当前会话'), 'staged')
  ok('⑥ 跨会话 stage 被拒，当前会话正常')

  // ── ⑦ 编辑按 uiId 定位（只有那一条变成 edited，其余不动）─────────────────────────
  setup()
  assert.equal(stage('w-a', 'A'), 'staged')
  assert.equal(stage('w-b', 'B'), 'staged')
  useAppStore.getState().editStagedAction(draftKey, keyOf('w-a'), 'A（改过）')
  assert.equal(staged()[0]?.text, 'A（改过）')
  assert.equal(staged()[0]?.edited, true, '改过正文 → 与 payload 脱钩（协议 §7）')
  assert.equal(staged()[1]?.edited, false, 'B 不受影响')
  assert.equal(useAppStore.getState().stageWidgetAction({ sessionId: S1, uiId: 'w-c', kind: 'choice', text: 'C' }), 'staged')
  assert.deepEqual(stagedIds(), ['w-a', 'w-b', 'w-c'])
  ok('⑦ 编辑按 uiId 只改那一条；第 3 个组件继续追加')

  // ── ⑧～⑪ L2：`answer_question` 的结构化 value 真的原样发到桥（通道 ①）────────────
  //
  // 抓包点：transport.send。store 在模块求值时就领走了 `getTransport()` 的实例，所以这里
  // 包的是**同一个**对象上的 send —— 拿到的就是真 bridge 会从 stdin 读到的那条命令。
  // （`transport` / `origSend` 在文件顶部声明，finally 里还原 —— 断言一红也要还牌。）
  transport = getTransport()
  const wire = []
  origSend = transport.send.bind(transport)
  transport.send = (cmd) => {
    // 存一份**序列化后**的副本：桥侧读到的是 JSON 文本，内存里的对象不算数
    //（循环引用/undefined 字段/非 JSON 值都会在这一步露馅）。
    wire.push(JSON.parse(JSON.stringify(cmd)))
    return Promise.resolve({ ok: true })
  }
  const answerPayloads = () => wire.filter((c) => c.type === 'answer_question').map((c) => c.payload)
  const askOne = (batchId, answers) => {
    wire.length = 0
    useAppStore.getState().answerQuestion(batchId, answers)
    const list = answerPayloads()
    assert.equal(list.length, 1, `一次作答必须只发一条 answer_question（实得 ${list.length}）`)
    return list[0]
  }

  // ── ⑧ text / form 的 value 逐字符原样 ───────────────────────────────────────────
  // 这一组全是「序列化一次就变形」的字符：多行、中文、emoji（代理对）、双引号、反斜杠、
  // 制表/换行。断言用**解析后的值** deepEqual，不比字符串切片 —— 切片断言会在
  // 「转义写坏了但前缀对得上」时假绿。
  setup()
  const tricky = '第一行 "引号" \\ 反斜杠\n第二行 😀🎯 tab\there'
  const form = { 姓名: '张三', retries: 3, note: '第一段\n第二段 "q" \\ end' }
  const textPayload = askOne('b-text', [{ question_id: 'q-text', answer: tricky, value: { text: tricky } }])
  assert.deepEqual(
    textPayload.answers,
    [{ question_id: 'q-text', answer: tricky, value: { text: tricky } }],
    'text 组件的 value 必须逐字符原样（多行/中文/emoji/引号/反斜杠/换行）',
  )
  // 再钉一遍「逐字符」：deepEqual 之外单独比字符串，报错信息里能直接看出哪一位不同。
  assert.equal(textPayload.answers?.[0]?.value.text, tricky)
  assert.equal(textPayload.answers?.[0]?.answer, tricky, '人读的那一半也逐字不变（Go 侧 §3.2 依赖它）')
  assert.equal(textPayload.answers?.[0]?.value.text.length, tricky.length)
  assert.equal(utf8(textPayload.answers?.[0]?.value.text), utf8(tricky), 'UTF-8 字节数也必须一致（不是只比 UTF-16 长度）')
  // form：数字保持数字（`{"retries":3}` 与 `{"retries":"3"}` 对模型是两种东西），其余原样。
  const formPayload = askOne('b-form', [{ question_id: 'q-form', answer: '姓名：张三；retries：3', value: form }])
  assert.deepEqual(formPayload.answers?.[0]?.value, form, 'form 的 value 原样：数字仍是 number，中文键名不丢')
  assert.equal(typeof formPayload.answers?.[0]?.value.retries, 'number')
  ok('⑧ text/form 的 submit.value 逐字符进入 answer_question payload（多行/中文/emoji/引号/反斜杠/换行）')

  // ── ⑨ 2 KB 判据按 UTF-8 字节数，不按字符数 ──────────────────────────────────────
  //
  // 口径来源（两边同一个数，不发明新码）：
  //   · TS：useAppStore.outboundAnswerValue → MAX_QUESTION_VALUE_BYTES = 2*1024，按码点累加
  //     UTF-8 字节；超限的**拒绝方式**是「丢掉 value、保留 answer」（绝不截断、绝不让整条
  //     命令被 bridge 拒掉 —— 面板此时已乐观关闭，那样一次真实作答会凭空消失）。
  //   · Go：events.MaxQuestionValueBytes = 2*1024（desktop/bridge/main.go 的 value_too_large）。
  // 所以本组同时钉住「2048 通过 / 2049 拒绝」，以及三个**字符数在限内、字节数超限**的陷阱。
  setup()
  const jlen = (v) => utf8(JSON.stringify(v))
  const okVal = { text: 'x'.repeat(2037) } // {"text":"…"} = 9 + 2037 + 2 = 2048
  assert.equal(jlen(okVal), 2048, '构造值：恰好 2048 字节')
  const okPayload = askOne('b-2048', [{ question_id: 'q1', answer: 'x', value: okVal }])
  assert.equal(jlen(okPayload.answers?.[0]?.value), 2048, '恰好 2048 字节的 value 必须通过（边界含等号）')
  assert.deepEqual(okPayload.answers?.[0]?.value, okVal)

  const overVal = { text: 'x'.repeat(2038) } // 2049 字节
  assert.equal(jlen(overVal), 2049)
  const overPayload = askOne('b-2049', [{ question_id: 'q1', answer: 'x 的 2049 字节版', value: overVal }])
  assert.equal(overPayload.answers?.[0]?.value, undefined, '2049 字节的 value 必须被丢掉')
  assert.equal('value' in (overPayload.answers?.[0] ?? {}), false, '拒绝方式 = **不写这个键**（截断等于替模型改话）')
  assert.equal(overPayload.answers?.[0]?.answer, 'x 的 2049 字节版', '拒绝 value 时 answer 必须保留（否则这次作答整个消失）')

  // 陷阱一：800 个汉字 = 800 字符；裸串 2400 字节，判的是 `{"text":…}` 的 **2411** 字节
  //（+11 = `{"text":""}` 这层壳；按 `String.length` 量会把这 2411 当 800 放行）
  const cjk = { text: '中'.repeat(800) }
  assert.equal(cjk.text.length, 800)
  assert.equal(jlen(cjk), 800 * 3 + 11)
  assert.equal(askOne('b-cjk', [{ question_id: 'q1', answer: '中', value: cjk }]).answers?.[0]?.value, undefined,
    '800 汉字（2400 字节）必须被拒 —— 按字符数会误放行')

  // 陷阱二：512 个 emoji = 1024 个 UTF-16 单元 / 2048 字节（+11 开销 = 2059，超限）
  const emoji = { text: '😀'.repeat(512) }
  assert.equal(emoji.text.length, 1024)
  assert.equal(jlen(emoji), 512 * 4 + 11)
  assert.equal(askOne('b-emoji', [{ question_id: 'q1', answer: '😀', value: emoji }]).answers?.[0]?.value, undefined,
    'emoji 按 4 字节/码点计（代理对不能数成 2 字节）')

  // 陷阱三：同样的 2048 字节，但换成中文 —— 边界值在两种编码下都要么通过要么拒绝得一致
  const cjkBoundary = { text: '中'.repeat(Math.floor((2048 - 11) / 3)) } // 679*3+11 = 2048
  assert.equal(jlen(cjkBoundary), 2048)
  assert.deepEqual(
    askOne('b-cjk2048', [{ question_id: 'q1', answer: '中', value: cjkBoundary }]).answers?.[0]?.value,
    cjkBoundary,
    '中文恰好 2048 字节也要通过（口径是字节，不是「中文打折」）',
  )
  ok('⑨ 2 KB 按 UTF-8 字节：2048 通过 / 2049 拒绝 / 800 汉字拒绝 / 512 emoji 拒绝（拒绝=丢 value 留 answer）')

  // ── ⑩ 只有 kind 没有 value 的题不得凭空产生 value ───────────────────────────────
  //
  // 协议 §3.2 / §9：未作答的题**不带** value —— 模型必须能分清「用户说不知道」与「没填」。
  // store 是边界，不能替面板补一个（哪怕补空对象 `{}` 也是错的：读起来就是「答了但内容为空」）。
  setup()
  const bare = askOne('b-bare', [{ question_id: 'q1', answer: '方案 B' }])
  assert.deepEqual(bare.answers, [{ question_id: 'q1', answer: '方案 B' }], '没有 value 的题只发 question_id + answer')
  assert.equal('value' in (bare.answers?.[0] ?? {}), false, 'payload 里根本不能出现 value 这个键（补 {} 也不行）')
  // 非普通对象（数组/标量/null）也不是 value：TS 口径一律丢掉 value、保留 answer
  //（与 Go events.QuestionAnswer.Value 是「对象」的假设对齐；发数组会让两端形状对不上）。
  for (const bad of [['a', 'b'], '纯文本', 42, true, null]) {
    setup()
    const p = askOne('b-bad', [{ question_id: 'q1', answer: '用户写的回答', value: bad }])
    assert.equal('value' in (p.answers?.[0] ?? {}), false, `非普通对象 value（${JSON.stringify(bad)}）必须被丢掉`)
    assert.equal(p.answers?.[0]?.answer, '用户写的回答', '丢 value 不影响 answer')
  }
  ok('⑩ 没有 value 就不产生 value；非对象 value（数组/标量/null）一律丢弃但保留 answer')

  // ── ⑪ value 是结构化的那一行，不写成散文 ────────────────────────────────────────
  //
  // 这是 L2 的原始风险（REPORT §7：「改动这里时可能静默退回散文」）：一旦有人把
  // `{option,label}` 拼进 answer 字符串、或者把 value 存成 JSON **字符串**，界面上毫无变化
  //（读者看到的还是「方案 B」），而模型拿到的是 `"{\"option\":\"b\"}"` 这种双重编码。
  setup()
  const choicePayload = askOne('b-choice', [
    { question_id: 'q-choice', answer: '方案 B', value: { option: 'b', label: '方案 B' } },
  ])
  const cv = choicePayload.answers?.[0]?.value
  assert.equal(typeof cv, 'object', 'value 必须是对象（不能是 JSON 字符串）')
  assert.equal(Array.isArray(cv), false)
  assert.deepEqual(cv, { option: 'b', label: '方案 B' }, '选项 id 与 label 两样都在（协议 §2 的 2026-12 裁定）')
  assert.equal(typeof cv.option, 'string')
  assert.equal(choicePayload.answers?.[0]?.answer, '方案 B', '散文那一半仍逐字不变（不是被 value 覆盖）')
  // 「没有写成散文」的反向判据：value 里不能只有 text（那是 Go 的兜底形状，不是渲染层构造的形状），
  // 且 answer 里不能出现 value 的序列化结果。
  assert.equal('text' in cv, false, '渲染层构造的 choice 值不该退化成 {"text":…} 兜底')
  const answerStr = String(choicePayload.answers?.[0]?.answer ?? '')
  assert.equal(answerStr.includes(JSON.stringify(cv)), false, 'answer 不能夹带 value 的 JSON（那就是散文化）')
  assert.equal(answerStr.includes('"option"'), false)
  // 反过来：payload 里那一行必须**能**被 JSON 解析出结构（桥侧就是这么读的）。
  const roundTrip = JSON.parse(JSON.stringify(choicePayload)).answers[0].value
  assert.deepEqual(roundTrip, { option: 'b', label: '方案 B' }, '序列化 → 解析后结构不丢（这是模型真正看到的那一行）')
  ok('⑪ value 是结构化的那一行（对象、id+label 都在），不是散文、不是 JSON 字符串')

  // ── ①-b 同一棵块树的两个按钮：各占一格，互不顶掉（S3 的红线）────────────────────
  //
  // 块树的 uiId 是**树**的 id（`deriveBlockTreeId`）：一棵卡片里两个按钮共用它。
  // 行身份因此是 `(uiId, action, data)` 而不是 uiId —— 用 uiId 的话第二次点击会把第一次
  // 顶掉，而读者看到的是「我先点的那个按钮消失了」。
  setup()
  const tree = 'bt-1234abcd'
  const blockStage = (uiId, action, text, data) =>
    useAppStore.getState().stageWidgetAction({ sessionId: S1, uiId, kind: 'block', action, text, ...(data === undefined ? {} : { data }) })
  assert.equal(blockStage(tree, 'retry', '重试'), 'staged')
  assert.equal(blockStage(tree, 'skip', '跳过'), 'staged')
  assert.deepEqual(staged().map((a) => a.action), ['retry', 'skip'], '同树两个按钮必须同时在条上')
  assert.equal(new Set(staged().map((a) => a.key)).size, 2, '两条的行 key 必须不同（否则 discard 会一起清掉）')
  assert.equal(blockStage(tree, 'retry', '重试'), 'duplicate', '同一个 (树,动作,data) 仍然去重')
  // 丢弃只释放**自己**那条：丢掉 skip 之后 retry 的去重记录还在（重复点仍是 duplicate）
  useAppStore.getState().discardStagedAction(draftKey, keyOf(tree))
  assert.deepEqual(staged().map((a) => a.action), ['skip'], '丢掉第一条只移除它自己')
  assert.equal(blockStage(tree, 'retry', '重试'), 'staged', '丢弃后**它自己**的去重键释放（可以再点）')
  assert.equal(blockStage(tree, 'skip', '跳过'), 'duplicate', '另一条的去重键不受影响（没有一起被释放）')
  ok('①-b 同一棵树的两个按钮各占一格；丢弃只释放自己那条去重记录')
} finally {
  // 还原假桥（哪怕断言抛在上面的任意一行）—— 否则「谁包了 send」会跨脚本/跨场景泄漏。
  if (transport && origSend) transport.send = origSend
  // 临时 bundle 用完即删（探针目录不留残留）。
  rmSync(dir, { recursive: true, force: true })
}

console.log(`\n[test-hai-ui] 全部通过（${pass} 组）`)
