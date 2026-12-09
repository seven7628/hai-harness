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
// 用法：cd desktop/app && node lab/measure-blocks-encoding.mjs
const cjk = (s) => (s.match(/[\u4e00-\u9fff\u3000-\u303f\uff00-\uffef]/g) || []).length
const est = (s) => {
  const c = cjk(s)
  const ascii = s.length - c
  return Math.ceil(ascii / 4 + c)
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
console.log(pad('场景', 6) + pad('编码', 16) + pad('chars', 7) + pad('bytes', 7) + pad('tokens', 8) + 'vs 嵌套 JSON')
for (const r of rows) console.log(pad(r.scenario, 6) + pad(r.encoding, 16) + pad(r.chars, 7) + pad(r.bytes, 7) + pad(r.tokens, 8) + r.vsNested)
