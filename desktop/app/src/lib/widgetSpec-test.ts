// widgetSpec-test.ts —— 组件规范 v1 校验/解析/派生/编解码的单元测试（node:test，无 DOM）。
//
// 钉的是「协议逐字」的那几条：上限（拒绝不是截断）、未知字段丢弃 vs 未知 kind 报错、
// id 派生必须稳定、状态派生三条规则、动作消息的线上字段名与往返。
// 共享 fixture（testdata/widgets/*.json 的 target:"component"）由 scripts/test-widget-spec.mjs
// 逐条跑同一批文件（Go 侧 tools/question 读同一批），这里只补 fixture 覆盖不到的边界。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  ACTION_KINDS,
  BLOCK_ACTION_KIND,
  COMPONENT_KINDS,
  DEFAULT_SUBMIT_LABEL,
  DEFAULT_SUBMIT_MODE,
  WIDGET_ACTION_KIND,
  WIDGET_MAX_BYTES,
  WIDGET_OPTION_LABEL_MAX,
  deriveLiveWidgetId,
  deriveWidgetId,
  deriveWidgetState,
  decodeWidgetAction,
  encodeWidgetAction,
  isActionKind,
  parseHaiUiBlock,
  validateComponent,
} from './widgetSpec.ts'
import type { WidgetErrorCode } from './widgetSpec.ts'
import { widgetActionSummary } from '../components/widgets/widgetState.ts'
import { t } from '../i18n.ts'

// ── 造样板的几个小工具（避免每条用例都抄一遍 options）─────────────────────────────

const O2 = [
  { id: 'a', label: '方案 A' },
  { id: 'b', label: '方案 B' },
]
const choice = (spec: unknown, extra: Record<string, unknown> = {}) => ({
  kind: 'choice',
  question: '用哪个方案？',
  spec,
  ...extra,
})
const opts = (n: number, label = (i: number) => `选项 ${i + 1}`) =>
  Array.from({ length: n }, (_, i) => ({ id: `o${i + 1}`, label: label(i) }))
const fields = (n: number) =>
  Array.from({ length: n }, (_, i) => ({ id: `f${i + 1}`, label: `字段 ${i + 1}`, type: 'text' }))

/** 断言拒绝并钉住错误码（错误码是 Go 侧同一批字符串，不能随手改）。 */
function rejects(raw: unknown, code: WidgetErrorCode) {
  const r = validateComponent(raw)
  assert.equal(r.ok, false, `应当拒绝：${JSON.stringify(raw).slice(0, 120)}`)
  if (r.ok) return
  assert.equal(r.code, code, `错误码应为 ${code}，实际 ${r.code}（${r.message}）`)
  assert.ok(r.message.length > 0, '错误必须有可读 message（面板要显示原因）')
}

// ── 拒绝：每一类都钉一条 ────────────────────────────────────────────────────────

test('validate：形状与 kind', () => {
  rejects(null, 'not_object')
  rejects([], 'not_object')
  rejects('{"kind":"text"}', 'not_object')
  rejects({ kind: 'slider', question: 'q', spec: {} }, 'unknown_kind')
  rejects({ question: 'q', spec: {} }, 'unknown_kind')
  rejects({ kind: 'CHOICE', question: 'q', spec: { options: O2 } }, 'unknown_kind')
})

test('validate：question / detail 的上限与类型', () => {
  rejects({ kind: 'text', spec: {} }, 'question_missing')
  rejects({ kind: 'text', question: '  \n\t ', spec: {} }, 'question_missing')
  rejects({ kind: 'text', question: 42, spec: {} }, 'question_missing')
  rejects({ kind: 'text', question: '字'.repeat(61), spec: {} }, 'question_too_long')
  rejects({ kind: 'text', question: 'q', detail: 42, spec: {} }, 'detail_invalid')
  rejects({ kind: 'text', question: 'q', detail: '字'.repeat(601), spec: {} }, 'detail_too_long')
})

test('validate：options 的条数、id 唯一、label / detail 上限、preview 规则', () => {
  rejects(choice({ options: 'a,b' }), 'options_invalid')
  rejects(choice({}), 'options_invalid')
  rejects(choice({ options: opts(1) }), 'options_count')
  rejects(choice({ options: opts(9) }), 'options_count')
  rejects(choice({ options: [{ id: 'a' }, { id: 'b', label: 'B' }] }), 'option_invalid')
  rejects(choice({ options: [{ id: 42, label: 'A' }, { id: 'b', label: 'B' }] }), 'option_invalid')
  rejects(choice({ options: [{ id: 'a', label: '  ' }, { id: 'b', label: 'B' }] }), 'option_invalid')
  rejects(choice({ options: [{ id: 'a', label: 'A' }, { id: 'a', label: 'A2' }] }), 'option_id_duplicate')
  rejects(
    choice({ options: [{ id: 'a', label: 'x'.repeat(WIDGET_OPTION_LABEL_MAX + 1) }, { id: 'b', label: 'B' }] }),
    'option_label_too_long',
  )
  rejects(
    choice({ options: [{ id: 'a', label: 'A', detail: 1 }, { id: 'b', label: 'B' }] }),
    'option_detail_invalid',
  )
  rejects(
    choice({ options: [{ id: 'a', label: 'A', detail: 'x'.repeat(81) }, { id: 'b', label: 'B' }] }),
    'option_detail_too_long',
  )
  rejects(choice({ options: [{ id: 'a', label: 'A', preview: 1 }, { id: 'b', label: 'B' }] }), 'preview_invalid')
  rejects(
    choice({ options: [{ id: 'a', label: 'A', preview: 'x'.repeat(2049) }, { id: 'b', label: 'B' }] }),
    'preview_too_large',
  )
  rejects(
    { kind: 'multi', question: 'q', spec: { options: [{ id: 'a', label: 'A', preview: 'p' }, { id: 'b', label: 'B' }] } },
    'preview_not_allowed',
  )
  rejects(choice({ options: O2, default: 'zzz' }), 'default_invalid')
})

test('validate：multi 的 min/max', () => {
  const multi = (spec: Record<string, unknown>) => ({ kind: 'multi', question: 'q', spec: { options: O2, ...spec } })
  rejects(multi({ min: 0 }), 'bounds_invalid')
  rejects(multi({ min: 3 }), 'bounds_invalid')
  rejects(multi({ min: 1.5 }), 'bounds_invalid')
  rejects(multi({ max: 0 }), 'bounds_invalid')
  rejects(multi({ max: 3 }), 'bounds_invalid')
  rejects(multi({ min: 2, max: 1 }), 'bounds_invalid')
})

test('validate：confirm 字段闭集的类型', () => {
  const confirm = (spec: Record<string, unknown>) => ({ kind: 'confirm', question: 'q', spec })
  rejects(confirm({ danger: 'yes' }), 'confirm_field_invalid')
  rejects(confirm({ reason: 1 }), 'confirm_field_invalid')
  rejects(confirm({ okLabel: 42 }), 'confirm_field_invalid')
  rejects(confirm({ cancelLabel: false }), 'confirm_field_invalid')
})

test('validate：form 字段数与字段形状', () => {
  const form = (spec: Record<string, unknown>) => ({ kind: 'form', question: 'q', spec })
  rejects(form({}), 'form_invalid')
  rejects(form({ fields: 'x' }), 'form_invalid')
  rejects(form({ fields: [] }), 'form_field_count')
  rejects(form({ fields: fields(7) }), 'form_field_count')
  rejects(form({ fields: [{ label: '没有 id', type: 'text' }] }), 'form_invalid')
  rejects(form({ fields: [{ id: 'a', label: '  ', type: 'text' }] }), 'form_invalid')
  rejects(form({ fields: [{ id: 'a', label: 'A' }] }), 'form_invalid')
  rejects(form({ fields: [{ id: 'a', label: 'A', type: 'radio' }] }), 'form_invalid')
  rejects(form({ fields: [{ id: 'a', label: 'A', type: 'text' }, { id: 'a', label: 'B', type: 'text' }] }), 'form_field_duplicate')
  rejects(form({ fields: [{ id: 'a', label: 'A', type: 'select' }] }), 'form_invalid')
  rejects(form({ fields: [{ id: 'a', label: 'A', type: 'select', options: ['x', ' '] }] }), 'form_invalid')
  rejects(form({ fields: [{ id: 'a', label: 'A', type: 'text', required: 'yes' }] }), 'form_invalid')
  rejects(form({ fields: [{ id: 'a', label: 'A', type: 'text', max: 0 }] }), 'form_max_invalid')
  rejects(form({ fields: [{ id: 'a', label: 'A', type: 'text', max: 501 }] }), 'form_max_invalid')
  rejects(form({ fields: [{ id: 'a', label: 'A', type: 'textarea', max: 2.5 }] }), 'form_max_invalid')
})

test('validate：submit', () => {
  const text = (submit: unknown) => ({ kind: 'text', question: 'q', spec: {}, submit })
  rejects(text('now'), 'submit_invalid')
  rejects(text({ label: 'x'.repeat(21) }), 'submit_label_too_long')
  rejects(text({ mode: 'send' }), 'submit_mode_invalid')
  rejects(text({ mode: 'nav' }), 'submit_mode_invalid')
})

test('validate：整份声明 > 8 KB 直接拒绝（不是截断）', () => {
  const big = choice({
    options: Array.from({ length: 8 }, (_, i) => ({
      id: `o${i + 1}`,
      label: `L${i + 1}`,
      preview: 'x'.repeat(1200),
    })),
  })
  assert.ok(JSON.stringify(big).length > WIDGET_MAX_BYTES, '样板必须真的超限')
  rejects(big, 'too_large')
})

// ── 接受：规范化（trim / 丢未知字段 / 不填缺省）────────────────────────────────

test('accept：text 最小形态，值里只留 {kind,question,spec}（缺省值不填充）', () => {
  const r = validateComponent({ kind: 'text', question: '  还有别的吗？  ', spec: {}, junk: 1 })
  assert.deepEqual(r, { ok: true, value: { kind: 'text', question: '还有别的吗？', spec: {} } })
})

test('accept：choice 规范化 —— 字符串 trim、未知字段丢弃、只留声明过的键', () => {
  const r = validateComponent({
    kind: 'choice',
    question: '  用哪个方案？  ',
    detail: '  差别在迁移成本。  ',
    spec: {
      options: [
        { id: ' a ', label: ' 方案 A ', detail: ' 改动小 ', preview: '  ', extra: 'x' },
        { id: 'b', label: '方案 B', preview: '| a | b |' },
      ],
      default: ' a ',
      未知键: true,
    },
    submit: { label: ' 就选它 ', mode: 'draft', 其他: 1 },
    unknownTopLevel: 'drop me',
  })
  assert.deepEqual(r, {
    ok: true,
    value: {
      kind: 'choice',
      question: '用哪个方案？',
      detail: '差别在迁移成本。',
      spec: {
        options: [
          { id: 'a', label: '方案 A', detail: '改动小' },
          { id: 'b', label: '方案 B', preview: '| a | b |' },
        ],
        default: 'a',
      },
      submit: { label: '就选它', mode: 'draft' },
    },
  })
})

test('accept：选项可以没有 id（label 仍必填），但无 id 时禁止 default', () => {
  // 2026-12 裁定：§3.1 从 v1 `options:["A","B"]` 归一化出来的 spec 没有 id，必须能通过校验，
  // 否则历史会话与现有技能的写法会被整批判非法。回传时由渲染层用下标字符串补 `option`。
  assert.deepEqual(validateComponent(choice({ options: [{ label: '方案 A' }, { label: '方案 B' }] })), {
    ok: true,
    value: {
      kind: 'choice',
      question: '用哪个方案？',
      spec: { options: [{ label: '方案 A' }, { label: '方案 B' }] },
    },
  })
  // 无 id 时 default 无锚点（指不到任何选项，且会与回传的 option 错位）
  rejects(choice({ options: [{ label: '方案 A' }, { label: '方案 B' }], default: 'a' }), 'default_invalid')
  // 有 id 时 default 仍按原规则：必须指向已有 id
  assert.equal(validateComponent(choice({ options: O2, default: 'b' })).ok, true)
  // id 缺失但 label 缺失 → 仍然拒绝（label 是必填的那一个）
  rejects(choice({ options: [{ id: 'a', label: 'A' }, { label: '  ' }] }), 'option_invalid')
})

test('accept：边界值本身通过（60 / 600 / 8 项 / 20 / 80 / 2048B）', () => {
  const r = validateComponent({
    kind: 'choice',
    question: '字'.repeat(60),
    detail: '字'.repeat(600),
    spec: {
      options: Array.from({ length: 8 }, (_, i) => ({
        id: `o${i + 1}`,
        label: 'x'.repeat(WIDGET_OPTION_LABEL_MAX),
        preview: i === 0 ? 'x'.repeat(2048) : undefined,
      })),
    },
    submit: { label: 'x'.repeat(20) },
  })
  assert.equal(r.ok, true)
  if (r.ok) {
    assert.equal(r.value.question.length, 60)
    assert.equal((r.value.spec.options as unknown[]).length, 8)
    assert.equal(r.value.submit?.label, 'x'.repeat(20))
  }
})

test('accept：缺省值常量与协议一致（由渲染层取，不在校验里填）', () => {
  assert.equal(DEFAULT_SUBMIT_LABEL, '确定')
  assert.equal(DEFAULT_SUBMIT_MODE, 'draft')
})

test('accept：multi 的 min/max 只回填声明过的键', () => {
  const r = validateComponent({ kind: 'multi', question: 'q', spec: { options: O2, min: 1 } })
  assert.deepEqual(r, { ok: true, value: { kind: 'multi', question: 'q', spec: { options: O2, min: 1 } } })
})

test('accept：confirm 闭集之外的字段丢弃，布尔原样保留', () => {
  const r = validateComponent({ kind: 'confirm', question: 'q', spec: { danger: false, colour: 'red', reason: true } })
  assert.deepEqual(r, { ok: true, value: { kind: 'confirm', question: 'q', spec: { danger: false, reason: true } } })
})

test('accept：form 规范化（required:false 不落键、select options trim、数字字段 max 放宽）', () => {
  const r = validateComponent({
    kind: 'form',
    question: 'q',
    spec: {
      fields: [
        { id: 'a', label: 'A', type: 'text', required: false, placeholder: '  x  ', max: 500 },
        { id: 'b', label: 'B', type: 'number', max: 4096 },
        { id: 'c', label: 'C', type: 'select', options: [' x ', 'y'] },
        { id: 'd', label: 'D', type: 'textarea' },
        { id: 'e', label: 'E', type: 'text' },
        { id: 'f', label: 'F', type: 'text' },
      ],
    },
  })
  assert.equal(r.ok, true)
  if (!r.ok) return
  assert.deepEqual(r.value.spec.fields, [
    { id: 'a', label: 'A', type: 'text', placeholder: 'x', max: 500 },
    { id: 'b', label: 'B', type: 'number', max: 4096 },
    { id: 'c', label: 'C', type: 'select', options: ['x', 'y'] },
    { id: 'd', label: 'D', type: 'textarea' },
    { id: 'e', label: 'E', type: 'text' },
    { id: 'f', label: 'F', type: 'text' },
  ])
})

// ── 解析 ```hai-ui 围栏 ────────────────────────────────────────────────────────

const block = (o: unknown) => '```hai-ui\n' + JSON.stringify(o) + '\n```'

test('parseHaiUiBlock：v=1 且有 id', () => {
  const r = parseHaiUiBlock(
    JSON.stringify({ v: 1, id: 'w-plan', component: { kind: 'text', question: 'q', spec: {} } }),
  )
  assert.equal(r.ok, true)
  if (!r.ok) return
  assert.equal(r.id, 'w-plan')
  assert.equal(r.value.kind, 'text')
})

test('parseHaiUiBlock：id 缺省 → 结果里不带 id 键（由调用方派生）', () => {
  const r = parseHaiUiBlock(JSON.stringify({ v: 1, component: { kind: 'text', question: 'q', spec: {} } }))
  assert.equal(r.ok, true)
  if (!r.ok) return
  assert.equal(r.id, undefined)
  assert.equal('id' in r, false, '缺省时不落 id 键（避免调用方误以为拿到了声明 id）')
  // B-4：`id: null` 也是「没声明」（与 Go 的 isJSONNull 同口径），不是类型错误 —— 由本块派生
  const n = parseHaiUiBlock(JSON.stringify({ v: 1, id: null, component: { kind: 'text', question: 'q', spec: {} } }))
  assert.equal(n.ok, true)
  if (n.ok) assert.equal('id' in n, false, 'id: null → 按缺省处理（不猜、不改写成字符串 "null"）')
})

test('parseHaiUiBlock：带首尾围栏标记也能解析（容错）', () => {
  const r = parseHaiUiBlock(block({ v: 1, id: 'w-1', component: { kind: 'text', question: 'q', spec: {} } }))
  assert.equal(r.ok, true)
  if (!r.ok) return
  assert.equal(r.id, 'w-1')
})

test('parseHaiUiBlock：拒绝分支', () => {
  const cases: Array<[unknown, WidgetErrorCode]> = [
    ['', 'bad_json'],
    ['{not json', 'bad_json'],
    ['[1,2]', 'not_object'],
    [JSON.stringify({ v: 2, component: { kind: 'text', question: 'q', spec: {} } }), 'bad_version'],
    [JSON.stringify({ component: { kind: 'text', question: 'q', spec: {} } }), 'bad_version'],
    ['{"v":"1","component":{"kind":"text","question":"q","spec":{}}}', 'bad_version'],
    [JSON.stringify({ v: 1, id: 'W-Plan', component: { kind: 'text', question: 'q', spec: {} } }), 'bad_id'],
    [JSON.stringify({ v: 1, id: '', component: { kind: 'text', question: 'q', spec: {} } }), 'bad_id'],
    [JSON.stringify({ v: 1, id: 'x'.repeat(41), component: { kind: 'text', question: 'q', spec: {} } }), 'bad_id'],
    [JSON.stringify({ v: 1, id: 'w-1' }), 'not_object'],
    [JSON.stringify({ v: 1, component: { kind: 'slider', question: 'q', spec: {} } }), 'unknown_kind'],
    ['x'.repeat(WIDGET_MAX_BYTES + 1), 'too_large'],
  ]
  for (const [code, want] of cases) {
    const r = parseHaiUiBlock(String(code))
    assert.equal(r.ok, false, `应当拒绝：${String(code).slice(0, 60)}`)
    if (!r.ok) assert.equal(r.code, want)
  }
})

// ── 实例 id 派生 ─────────────────────────────────────────────────────────────

test('deriveWidgetId：形状、稳定性、同输入同输出、不同输入不同 id', () => {
  const a = deriveWidgetId('m-1', '{"v":1}')
  assert.match(a, /^h-[0-9a-f]{8}$/)
  assert.equal(deriveWidgetId('m-1', '{"v":1}'), a, '必须纯函数（刷新/重放/两进程算出同一个 id）')
  assert.notEqual(deriveWidgetId('m-1', '{"v":2}'), a, '同块不同围栏内容 → 不同 id')
  assert.notEqual(deriveWidgetId('m-2', '{"v":1}'), a, '不同块同内容 → 不同 id')
  // 跨运行时稳定性：这几个值由 FNV-1a 固定，改动算法必须同步 Go 侧（若用同一算法）。
  const seen = new Set(Array.from({ length: 64 }, (_, i) => deriveWidgetId(`msg-${i}`, `body-${i % 3}`)))
  assert.equal(seen.size, 64, '64 个输入不应撞 id（8 hex 空间下碰撞概率极低）')
})

// 阻塞项 B-2 的验收：① 同一消息两个无 id 围栏 → 两个不同 id；② 重复渲染/重复派生 → 同一 id。
test('deriveWidgetId：按围栏内容寻址 —— 同块两个无 id 围栏得到两个不同 id', () => {
  const one = block({ v: 1, component: { kind: 'text', question: '一', spec: {} } })
  const two = block({ v: 1, component: { kind: 'text', question: '二', spec: {} } })
  const st = deriveWidgetState([M('m1', 'assistant', `${one}\n\n${two}`)])
  assert.equal(st.size, 2)
  const ids = [...st.keys()]
  assert.match(ids[0], /^h-[0-9a-f]{8}$/)
  assert.notEqual(ids[0], ids[1], '同一条消息里的两个无 id 围栏必须派生出两个不同 id（§4）')
})

test('deriveWidgetId：重复派生（StrictMode 双调用 / 流式重渲染）得到同一个 id', () => {
  const json = JSON.stringify({ v: 1, component: { kind: 'text', question: 'q', spec: {} } })
  const text = '前言\n\n```hai-ui\n' + json + '\n```'
  const first = [...deriveWidgetState([M('m1', 'assistant', text)]).keys()]
  const again = [...deriveWidgetState([M('m1', 'assistant', text)]).keys()]
  assert.deepEqual(again, first, '同一份消息序列重放两次必须得到同一批 id')
  // 渲染侧：markdown 拿到的是围栏内文本（remark 给的 code 带尾换行），两端必须算出同一个 id
  const renderSide = deriveWidgetId('m1', json + '\n')
  assert.deepEqual([renderSide], first, '渲染侧与重放侧必须算出同一个 id（否则「已回答」态查不到）')
})

// ── 状态派生（§6 三条规则）────────────────────────────────────────────────────

const M = (id: string, role: string, text: string) => ({ id, role, text })
const decl = (o: Record<string, unknown>) => block({ v: 1, component: { kind: 'text', question: 'q', spec: {} }, ...o })
const act = (o: Record<string, unknown>) => '```json\n' + JSON.stringify(o) + '\n```'

test('deriveWidgetState：声明 upsert —— 同 id 后出现的声明覆盖前者，只留一个实例', () => {
  const st = deriveWidgetState([
    M('m1', 'assistant', '前言\n\n' + decl({ id: 'w-plan', component: { kind: 'text', question: '第一版', spec: {} } })),
    M('m2', 'assistant', decl({ id: 'w-plan', component: { kind: 'text', question: '第二版', spec: {} } })),
  ])
  assert.equal(st.size, 1)
  assert.equal(st.get('w-plan')?.spec.question, '第二版')
  assert.equal(st.get('w-plan')?.answered, undefined)
})

test('deriveWidgetState：user 的 {ui_id,action} json 围栏把实例标记为已回答', () => {
  const st = deriveWidgetState([
    M('m1', 'assistant', decl({ id: 'w-plan', component: { kind: 'choice', question: 'q', spec: { options: O2 } } })),
    M('m2', 'user', '用方案 B\n\n' + act({ ui_id: 'w-plan', action: 'submit', kind: 'choice', data: { option: 'b' } })),
  ])
  assert.deepEqual(st.get('w-plan')?.answered, { action: 'submit', data: { option: 'b' } })
})

test('deriveWidgetState：同 id 的新声明保留已回答态（逐个消息重放的结果一致）', () => {
  const st = deriveWidgetState([
    M('m1', 'assistant', decl({ id: 'w-plan', component: { kind: 'text', question: '第一版', spec: {} } })),
    M('m2', 'user', act({ ui_id: 'w-plan', action: 'submit', kind: 'text', data: { text: '好' } })),
    M('m3', 'assistant', decl({ id: 'w-plan', component: { kind: 'text', question: '第二版', spec: {} } })),
  ])
  assert.equal(st.get('w-plan')?.spec.question, '第二版')
  assert.deepEqual(st.get('w-plan')?.answered, { action: 'submit', data: { text: '好' } })
})

test('deriveWidgetState：同 id 但 kind 变了 → 按新实例处理（丢掉已回答态，§4）', () => {
  const st = deriveWidgetState([
    M('m1', 'assistant', decl({ id: 'w-x', component: { kind: 'choice', question: 'q', spec: { options: O2 } } })),
    M('m2', 'user', act({ ui_id: 'w-x', action: 'submit', kind: 'choice', data: { option: 'a' } })),
    M('m3', 'assistant', decl({ id: 'w-x', component: { kind: 'confirm', question: 'q', spec: {} } })),
  ])
  assert.equal(st.get('w-x')?.spec.kind, 'confirm')
  assert.equal(st.get('w-x')?.answered, undefined)
})

test('deriveWidgetState：id 缺省的块按 (消息 id, 围栏内容) 派生（普通代码块不影响结果）', () => {
  const st = deriveWidgetState([
    M(
      'm1',
      'assistant',
      '```js\nconst a = 1\n```\n\n' +
        decl({ component: { kind: 'text', question: '一', spec: {} } }) +
        '\n\n```js\nconst b = 2\n```\n\n' +
        decl({ component: { kind: 'text', question: '二', spec: {} } }),
    ),
  ])
  // 围栏正文 = `dec` 写进围栏里的那段 JSON（`decl` 之外的那几个 js 块不影响派生）
  const one = JSON.stringify({ v: 1, component: { kind: 'text', question: '一', spec: {} } })
  const two = JSON.stringify({ v: 1, component: { kind: 'text', question: '二', spec: {} } })
  assert.deepEqual([...st.keys()], [deriveWidgetId('m1', one), deriveWidgetId('m1', two)])
  assert.equal(st.get(deriveWidgetId('m1', two))?.spec.question, '二')
})

test('deriveWidgetState：坏块跳过、未闭合围栏不解析、动作只认 user 消息', () => {
  const st = deriveWidgetState([
    // 未知 kind 的声明 → 界面上是「组件格式有误」的代码块，不占 id
    M('m1', 'assistant', decl({ id: 'w-bad', component: { kind: 'slider', question: 'q', spec: {} } })),
    // 未闭合（流式中）→ 不解析
    M('m2', 'assistant', '```hai-ui\n{"v":1,"component":{"kind":"text","question":"q","spec":{}}}'),
    // 合法声明
    M('m3', 'assistant', decl({ id: 'w-ok', component: { kind: 'text', question: 'q', spec: {} } })),
    // 助手段里的动作围栏不算回答（只有读者发的才算）
    M('m4', 'assistant', act({ ui_id: 'w-ok', action: 'submit', kind: 'text', data: { text: 'x' } })),
    // 指向不存在实例的动作 → 丢弃
    M('m5', 'user', act({ ui_id: 'w-nope', action: 'submit', kind: 'text', data: { text: 'x' } })),
  ])
  assert.deepEqual([...st.keys()], ['w-ok'])
  assert.equal(st.get('w-ok')?.answered, undefined)
})

// ── 动作消息编解码（§7）──────────────────────────────────────────────────────

test('encodeWidgetAction：线上字段名与顺序逐字一致（ui_id → action → kind → data）', () => {
  assert.equal(
    encodeWidgetAction({ uiId: 'w-plan', action: 'submit', kind: 'choice', data: { option: 'b' } }),
    '```json\n{"ui_id":"w-plan","action":"submit","kind":"choice","data":{"option":"b"}}\n```',
  )
})

test('encode/decode 往返：带 data', () => {
  const text = '用方案 B：一次性切换\n\n' + encodeWidgetAction({
    uiId: 'w-plan',
    action: 'submit',
    kind: 'choice',
    data: { option: 'b' },
  })
  assert.deepEqual(decodeWidgetAction(text), {
    uiId: 'w-plan',
    action: 'submit',
    kind: 'choice',
    data: { option: 'b' },
  })
})

test('encode/decode 往返：data 缺失（编辑过的正文不再附带 payload）', () => {
  const fence = encodeWidgetAction({ uiId: 'w-plan', action: 'submit', kind: 'text' })
  assert.equal(fence, '```json\n{"ui_id":"w-plan","action":"submit","kind":"text"}\n```')
  assert.deepEqual(decodeWidgetAction('读者自己改过的一句话\n\n' + fence), {
    uiId: 'w-plan',
    action: 'submit',
    kind: 'text',
  })
})

test('decode：找不到动作围栏一律返回 null（调用方按普通 markdown 渲染）', () => {
  assert.equal(decodeWidgetAction(''), null)
  assert.equal(decodeWidgetAction('普通的一句话'), null)
  assert.equal(decodeWidgetAction('```json\n{"ui_id":"w-plan"}\n```'), null)
  assert.equal(decodeWidgetAction('```json\n不是 json\n```'), null)
  assert.equal(decodeWidgetAction('```json\n[1,2,3]\n```'), null)
  // hai-ui 声明不是动作消息
  assert.equal(decodeWidgetAction(decl({ id: 'w-plan' })), null)
})

test('decode：从末尾往前找，多个 json 围栏时取最后一个动作', () => {
  const text =
    '```json\n{"ui_id":"w-old","action":"submit","kind":"text","data":{"text":"旧"}}\n```\n\n' +
    '正文\n\n' +
    '```json\n{"ui_id":"w-new","action":"submit","kind":"text","data":{"text":"新"}}\n```'
  assert.deepEqual(decodeWidgetAction(text)?.data, { text: '新' })
})

// ── 动作 kind 的闭集（§7 的加法：5 个组件 kind + `block`）──────────────────────

test('encodeWidgetAction：kind:"block" 的线上字段恰好是 ui_id/action/kind/data', () => {
  const data = { owner: '张三', level: 'p0', retries: 3, notify: true, dry: false }
  const fence = encodeWidgetAction({ uiId: 'h-1a2b3c4d', action: 'save-settings', kind: 'block', data })
  assert.equal(
    fence,
    '```json\n{"ui_id":"h-1a2b3c4d","action":"save-settings","kind":"block",' +
      '"data":{"owner":"张三","level":"p0","retries":3,"notify":true,"dry":false}}\n```',
  )
  const parsed = JSON.parse(fence.replace(/^```json\n/, '').replace(/\n```$/, ''))
  // 键集合**恰好**这四个：多一个 = 消费方读到协议外的字段；少一个 = 消息读不出来。
  assert.deepEqual(Object.keys(parsed), ['ui_id', 'action', 'kind', 'data'])
  // 往返：块树的 data 是控件值快照（键 = 控件的 name），必须原样回来（不重排、不丢 boolean）
  assert.deepEqual(decodeWidgetAction('设置好了\n\n' + fence), {
    uiId: 'h-1a2b3c4d',
    action: 'save-settings',
    kind: 'block',
    data,
  })
})

test('encodeWidgetAction：kind:"block" 且无 data（只演练、没改任何控件）不写 data 键', () => {
  const fence = encodeWidgetAction({ uiId: 'h-1', action: 'close', kind: 'block' })
  assert.equal(fence, '```json\n{"ui_id":"h-1","action":"close","kind":"block"}\n```')
})

test('isActionKind / ACTION_KINDS：block / widget 是动作 kind，但不是组件 kind', () => {
  assert.equal(isActionKind('block'), true)
  assert.equal(isActionKind(BLOCK_ACTION_KIND), true)
  assert.equal(isActionKind(WIDGET_ACTION_KIND), true)
  for (const k of COMPONENT_KINDS) assert.equal(isActionKind(k), true, `组件 kind ${k} 也必须是动作 kind`)
  // 闭集 = 5 个组件 kind + block + widget（顺序即文档 §7 的写法，Go 侧 events.ActionKindNames 同值同序）
  assert.deepEqual(ACTION_KINDS, [...COMPONENT_KINDS, 'block', 'widget'])

  // 两条词表**故意**分开：`block`/`widget` 没有 question/spec，混进 COMPONENT_KINDS 会让
  // `{"kind":"block","question":…}` 通过组件校验、然后在渲染层变成一块空白。
  assert.equal((COMPONENT_KINDS as readonly string[]).includes('block'), false)
  assert.equal((COMPONENT_KINDS as readonly string[]).includes('widget'), false)
  rejects({ kind: 'block', question: 'x', spec: {} }, 'unknown_kind')
})

test('deriveLiveWidgetId：内容寻址、hw- 前缀、与 deriveWidgetId 不撞', () => {
  const a = deriveLiveWidgetId('b1', '<div>hi</div>')
  const b = deriveLiveWidgetId('b1', '<div>hi</div>')
  const c = deriveLiveWidgetId('b1', '<div>hi2</div>')
  assert.match(a, /^hw-[0-9a-f]{8}$/)
  assert.equal(a, b)
  assert.notEqual(a, c)
  assert.notEqual(a, deriveWidgetId('b1', '<div>hi</div>'))
})

test('encodeWidgetAction：未知 kind 抛错（出站契约，不许发一条消费方只能忽略的消息）', () => {
  for (const kind of ['chips', '', 'Block', 'block ', 'choice ']) {
    assert.throws(
      () => encodeWidgetAction({ uiId: 'h-1', action: 'submit', kind }),
      /未知 kind/,
      `kind=${JSON.stringify(kind)} 必须被拒绝`,
    )
  }
  // 报错要给可用清单（只知道「错了」而不写「该写什么」等于让调用方猜）
  assert.throws(
    () => encodeWidgetAction({ uiId: 'h-1', action: 'submit', kind: 'chips' }),
    /choice \| multi \| confirm \| form \| text \| block/,
  )
})

// ── 动作摘要（chip）的分支：`kind:"block"` 不许回落成动作名（W18 阻塞 B2）───────────
//
// 现场：块树的 `Button(submit:"own")` 没有收集值 → stage 出去的 `data` 是 `{}` →
// `widgetActionSummary` 走到「0 个字段」那一侧返回**动作名** → chip（前缀 = 动作名）
// 读成「retry-build · retry-build」。摘要必须是读者看得懂的一句话，且绝不摊原始 JSON。
test('widgetActionSummary：kind:"block" + 空 data ⇒ 中性词，不是动作名、不含 JSON', () => {
  const empty = widgetActionSummary({ uiId: 'bt-0a1b2c3d', action: 'retry-build', kind: BLOCK_ACTION_KIND, data: {} }, undefined, t)
  assert.notEqual(empty, 'retry-build', '摘要不得等于动作名（chip 会读成「retry-build · retry-build」）')
  assert.equal(empty.includes('{'), false, `摘要不得露原始 JSON：${empty}`)
  assert.ok(empty.trim(), '摘要不得为空')
  // 同一支还要接住「连 data 键都没有」的那一份（encodeWidgetAction 对空 payload 不写 data）。
  const none = widgetActionSummary({ uiId: 'bt-0a1b2c3d', action: 'close', kind: BLOCK_ACTION_KIND }, undefined, t)
  assert.notEqual(none, 'close')
  assert.equal(none.includes('{'), false, `摘要不得露原始 JSON：${none}`)
  assert.equal(empty, none, 'own 按钮的 payload 有没有 data 键都是同一句中性词')
  // 真实文案：走 i18n 的 key（拼错 key 会原样返回 key 本身），中英两条都在 i18n.ts 里。
  assert.equal(empty, t('widget.blockSubmitted'))
  assert.equal(empty, '已提交')
})

test('widgetActionSummary：kind:"block" 收集到字段 ⇒ 可读形式（字段名，不是 JSON）', () => {
  const collected = widgetActionSummary(
    { uiId: 'bt-1', action: 'apply-filter', kind: BLOCK_ACTION_KIND, data: { keyword: '缓存', level: 'p0', limit: 20 } },
    undefined,
    t,
  )
  assert.equal(collected.includes('{'), false, `摘要不得露原始 JSON：${collected}`)
  assert.equal(collected, '3 个字段：keyword, level, limit')
  // `data.label` 优先（回答值总带 label，协议 §2 的 2026-12 裁定）
  assert.equal(
    widgetActionSummary({ uiId: 'bt-1', action: 'apply-filter', kind: BLOCK_ACTION_KIND, data: { label: '应用筛选', level: 'p0' } }, undefined, t),
    '应用筛选',
  )
  // 值为空串的键不算「收集到」（与下面 fieldsN 的既有口径一致）
  assert.equal(
    widgetActionSummary({ uiId: 'bt-1', action: 'clear', kind: BLOCK_ACTION_KIND, data: { keyword: '' } }, undefined, t),
    t('widget.blockSubmitted'),
  )
})

test('widgetActionSummary：非 block 的动作语义不变（同一次加法不许改动既有分支）', () => {
  // choice：data.option 是 id，摘要回到标签
  const spec = { kind: 'choice' as const, question: '选一个', spec: { options: [{ id: 'b', label: '方案 B' }] } }
  assert.equal(widgetActionSummary({ uiId: 'w-1', action: 'submit', kind: 'choice', data: { option: 'b' } }, spec), '方案 B')
  // text：回答正文
  assert.equal(widgetActionSummary({ uiId: 'w-1', action: 'submit', kind: 'text', data: { text: '一段回答' } }), '一段回答')
})
