#!/usr/bin/env node
// 块树编码对比度量（docs/agentic-ui/40-blocks.md §1 的可重跑版本）。
//
// 为什么要有它：UI 积木的第一目标是「模型少吐」——那就必须能数。同一份界面用 5 种编码写出来，
// 比较 chars / bytes / 估算 tokens。每一步（S1→S5）都重跑本脚本，把数记进 40-blocks-baseline.md；
// 回归的条件写成断言（见 §10 的 test:render-ui-budget），而不是「感觉更短了」。
//
// 估算公式：ASCII 字符 /4 + CJK 字符 ×1。仓里 agents 的兜底是 chars/4，对中文会低估 4 倍，
// 所以这里单独数 CJK——我们的内容是中英混排，只按 chars/4 会把中文优化算成没收益。
//
// **本文件同时是 `testdata/blocks/scenarios/*.json` 的「嵌套 JSON 基线」唯一生成器**
// （`verboseNestedBaseline`，2026-12 复核 W15-B1）。过去那三份 fixture 的 `nested` 是手抄的，
// 叶子多写了 `"children":[]` —— 与本文件里 5 条编码的 `verboseNested` 口径不一致，
// 于是分母虚胖（KPI 38.1% vs 真实 43.6%、日志表 56.9% vs 58.2%、合计 46.5% vs 48.7%）。
// 现在基线由**同一个函数**从 payload 生成，`test:render-ui-budget` 直接 import 它：
// 改基线形状只能改这里（fixture 里再出现手抄的 `nested` 会红）。估算函数也一并导出，
// budget 脚本不再自己抄一份 `est`。
//
// 用法：cd desktop/app && node lab/measure-blocks-encoding.mjs
import { fileURLToPath } from 'node:url'
import { resolve } from 'node:path'

export const cjk = (s) => (s.match(/[\u4e00-\u9fff\u3000-\u303f\uff00-\uffef]/g) || []).length
export const est = (s) => {
  const c = cjk(s)
  const ascii = s.length - c
  return Math.ceil(ascii / 4 + c)
}

// ─────────────────── 嵌套 JSON 基线（三个预算场景的唯一真源）───────────────────
//
// 形状 = 「模型不用预设时手写的对象形态」：Card 包一层、每行/每格一个对象、表头是
// `{key,label}` 对象。**不写空 children**（叶子没有 children 就不出现这个键）——
// 那不是模型会写的东西，多一个键就是分母虚胖一格。
const stat = (label, value) => ({ type: 'Stat', props: { label, value } })

/** KpiCard → Card>Row>n×Stat + Alert>Text。 */
const nestedKpiCard = (p) => ({
  type: 'Card',
  props: { title: p.title, subtitle: p.subtitle },
  children: [
    { type: 'Row', props: { gap: 'm' }, children: (p.stats ?? []).map(([label, value]) => stat(label, value)) },
    ...(p.alert ? [{ type: 'Alert', props: { level: p.alert[0] }, children: [{ type: 'Text', props: { md: p.alert[1] } }] }] : []),
  ],
})

/** LogTable → Card>Table（表头 {key,label}、每行一个对象）。 */
const nestedLogTable = (p) => {
  const cols = p.cols ?? []
  const rows = p.rows ?? []
  return {
    type: 'Card',
    props: { title: p.title },
    children: [
      {
        type: 'Table',
        props: {
          columns: cols.map(([key, label]) => ({ key, label })),
          rows: rows.map((cells) => Object.fromEntries(cols.map(([key], i) => [key, cells[i]]))),
          sortable: true,
          filter: true,
        },
      },
    ],
  }
}

/** Compare → Card>Row>n×Column(Heading>Text + Text)。 */
const nestedCompare = (p) => ({
  type: 'Card',
  props: { title: p.title },
  children: [
    {
      type: 'Row',
      props: {},
      children: (p.items ?? []).map(([heading, md]) => ({
        type: 'Column',
        props: {},
        children: [
          { type: 'Heading', props: { level: 3 }, children: [{ type: 'Text', props: { md: heading } }] },
          { type: 'Text', props: { md } },
        ],
      })),
    },
  ],
})

/** 预设名 → 基线生成器（新增预算场景时**只在这里加一行**）。 */
export const NESTED_BASELINES = {
  KpiCard: nestedKpiCard,
  LogTable: nestedLogTable,
  Compare: nestedCompare,
}

/**
 * 一个预算场景的嵌套 JSON 基线（整条入参形态，`JSON.stringify` 后即可量 tokens）。
 *
 * `payload` 就是 fixture 里模型写的那一段（`{version, blocks}`）：基线从**同一份内容**生成，
 * 所以「模型写法 vs 老写法」永远是同一批数据，不会因为抄错一个数字而差几个 token。
 * 根不是已知预设时**抛错**（静默返回 null 会让比例变成 NaN，那比红更糟）。
 */
export function verboseNestedBaseline(payload) {
  const root = payload?.blocks?.[0]
  const name = Array.isArray(root) ? root[0] : root?.$ ?? root?.type
  const build = NESTED_BASELINES[name]
  if (!build) {
    throw new Error(`没有 ${name} 的嵌套基线生成器（已知：${Object.keys(NESTED_BASELINES).join(' ')}）`)
  }
  return { version: 1, blocks: [build(root[1] ?? {})] }
}

// ── 场景 1：KPI 概览 + 告警 + 一个按钮 ─────────────────────────────────────────
const S1 = {
  verboseFlat: `{"version":1,"blocks":[
{"id":"a","type":"Card","props":{"title":"今日概况","subtitle":"近 24 小时"},"children":["b","c","d"]},
{"id":"b","type":"Row","props":{"gap":"m"},"children":["e","f","g"]},
{"id":"c","type":"Alert","props":{"level":"warn","text":"缓存命中率比昨天下降 4%"}},
{"id":"d","type":"Button","props":{"label":"看详情"},"action":"detail"},
{"id":"e","type":"Stat","props":{"label":"QPS","value":"6.2k"}},
{"id":"f","type":"Stat","props":{"label":"命中率","value":"85%"}},
{"id":"g","type":"Stat","props":{"label":"P95","value":"42ms"}}]}`,
  verboseNested: `{"version":1,"blocks":[{"type":"Card","props":{"title":"今日概况","subtitle":"近 24 小时"},"children":[
{"type":"Row","children":[
{"type":"Stat","props":{"label":"QPS","value":"6.2k"}},
{"type":"Stat","props":{"label":"命中率","value":"85%"}},
{"type":"Stat","props":{"label":"P95","value":"42ms"}}]},
{"type":"Alert","props":{"level":"warn","text":"缓存命中率比昨天下降 4%"}},
{"type":"Button","props":{"label":"看详情"},"action":"detail"}]}]}`,
  tuple: `["Card",{"title":"今日概况","subtitle":"近 24 小时"},
["Row",{"gap":"m"},
["Stat",{"label":"QPS","value":"6.2k"}],
["Stat",{"label":"命中率","value":"85%"}],
["Stat",{"label":"P95","value":"42ms"}]],
["Alert",{"level":"warn","text":"缓存命中率比昨天下降 4%"}],
["Button",{"label":"看详情"},"detail"]]`,
  jsx: `<Card title="今日概况" subtitle="近 24 小时">
  <Row gap="m"><Stat label="QPS" value="6.2k"/><Stat label="命中率" value="85%"/><Stat label="P95" value="42ms"/></Row>
  <Alert level="warn">缓存命中率比昨天下降 4%</Alert>
  <Button action="detail">看详情</Button>
</Card>`,
  preset: `["KpiCard",{"title":"今日概况","subtitle":"近 24 小时",
"stats":[["QPS","6.2k"],["命中率","85%"],["P95","42ms"]],
"alert":["warn","缓存命中率比昨天下降 4%"],
"actions":[["看详情","detail"]]}]`,
}

// ── 场景 2：5 行日志表 + 排序筛选 ─────────────────────────────────────────────
const ROWS = [
  ['09:12:03', 'ERROR', 'timeout', 'db-01'],
  ['09:12:07', 'WARN', 'slow query 1.8s', 'db-01'],
  ['09:13:41', 'INFO', 'retry ok', 'db-02'],
  ['09:15:02', 'ERROR', 'connection reset', 'db-02'],
  ['09:16:20', 'INFO', 'cache warm', 'db-03'],
]
const S2 = {
  verboseNested: `{"version":1,"blocks":[{"type":"Card","props":{"title":"错误日志"},"children":[{"type":"Table","props":{
"columns":[{"key":"t","label":"时间"},{"key":"lv","label":"级别"},{"key":"msg","label":"信息"},{"key":"db","label":"来源"}],
"rows":[${ROWS.map((r) => `{"t":"${r[0]}","lv":"${r[1]}","msg":"${r[2]}","db":"${r[3]}"}`).join(',')}],
"sortable":true,"filter":true}}]}]}`,
  tuple: `["Card",{"title":"错误日志"},["Table",{
"cols":[["t","时间"],["lv","级别"],["msg","信息"],["db","来源"]],
"rows":[${ROWS.map((r) => JSON.stringify(r)).join(',')}],
"sort":true,"filter":true}]]`,
  jsx: `<Card title="错误日志">
  <Table cols="t:时间,lv:级别,msg:信息,db:来源" sort filter rows={[
${ROWS.map((r) => `["${r[0]}","${r[1]}","${r[2]}","${r[3]}"]`).join(',\n')}
]} />
</Card>`,
  preset: `["LogTable",{"title":"错误日志","cols":["t:时间","lv:级别","msg:信息","db:来源"],"rows":[
${ROWS.map((r) => JSON.stringify(r)).join(',')}],"sort":true,"filter":true}]`,
}

// ── 场景 3：两方案对比 + 选择 ────────────────────────────────────────────────
const S3 = {
  verboseNested: `{"version":1,"blocks":[{"type":"Card","props":{"title":"两种取舍"},"children":[
{"type":"Tabs","children":[
{"type":"Tab","props":{"label":"方案 A"},"children":[{"type":"Text","props":{"md":"改 schema，一次到位。代价：**所有会话**缓存失效一次。"}}]},
{"type":"Tab","props":{"label":"方案 B"},"children":[{"type":"Text","props":{"md":"加新工具，不动旧 schema。代价：两个入口长期并存。"}}]}]},
{"type":"Row","children":[
{"type":"Button","props":{"label":"选方案 A"},"action":"pick-a"},
{"type":"Button","props":{"label":"选方案 B"},"action":"pick-b"}]}]}]}`,
  tuple: `["Card",{"title":"两种取舍"},
["Tabs",{},
["Tab",{"label":"方案 A"},"改 schema，一次到位。代价：**所有会话**缓存失效一次。"],
["Tab",{"label":"方案 B"},"加新工具，不动旧 schema。代价：两个入口长期并存。"]],
["Row",{},
["Button",{"label":"选方案 A"},"pick-a"],
["Button",{"label":"选方案 B"},"pick-b"]]]`,
  jsx: `<Card title="两种取舍">
  <Tabs>
    <Tab label="方案 A">改 schema，一次到位。代价：**所有会话**缓存失效一次。</Tab>
    <Tab label="方案 B">加新工具，不动旧 schema。代价：两个入口长期并存。</Tab>
  </Tabs>
  <Row><Button action="pick-a">选方案 A</Button><Button action="pick-b">选方案 B</Button></Row>
</Card>`,
  preset: `["Compare",{"title":"两种取舍",
"items":[["方案 A","改 schema，一次到位。代价：**所有会话**缓存失效一次。"],
["方案 B","加新工具，不动旧 schema。代价：两个入口长期并存。"]],
"actions":[["选方案 A","pick-a"],["选方案 B","pick-b"]]}]`,
}

const rows = []
for (const [name, s] of Object.entries({ S1, S2, S3 })) {
  const base = s.verboseNested
  for (const [enc, text] of Object.entries(s)) {
    rows.push({
      scenario: name,
      encoding: enc,
      chars: text.length,
      bytes: Buffer.byteLength(text, 'utf8'),
      tokens: est(text),
      vsNested: base ? `${(((est(text) - est(base)) / est(base)) * 100).toFixed(0)}%` : '—',
    })
  }
}
rows.sort((a, b) => a.scenario.localeCompare(b.scenario) || a.tokens - b.tokens)
const pad = (s, n) => String(s).padEnd(n)

/** 被 import 时（budget 脚本取生成器）只导出，不打印。 */
function main() {
  console.log(pad('场景', 6) + pad('编码', 16) + pad('chars', 7) + pad('bytes', 7) + pad('tokens', 8) + 'vs 嵌套 JSON')
  for (const r of rows) console.log(pad(r.scenario, 6) + pad(r.encoding, 16) + pad(r.chars, 7) + pad(r.bytes, 7) + pad(r.tokens, 8) + r.vsNested)
}

const invokedDirectly = process.argv[1] && fileURLToPath(import.meta.url) === resolve(process.argv[1])
if (invokedDirectly) main()
