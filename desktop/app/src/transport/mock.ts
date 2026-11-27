import type { Transport, BridgeExitInfo, AppSettings, ProviderSaveInput, ProviderCfg, MCPServerCfg, ExternalSkillsStatus, ExternalSkillsImportResult, OAuthStatus, InputHistoryItem, InputHistoryReply, IMConfig, IMChat, IMRouteCfg, OfficeKitStatus, PtyCreateResult, PtyTicketResult, PtyCloseResult, ArtifactListItem, ArtifactListRequest, ArtifactListReply, ArtifactGetReply, ArtifactCoverReply, ArtifactWriteReply, ArtifactPreviewReply, ArtifactExportReply, ArtifactVersionItem, ArtifactVerify, ArtifactEvalReply, ArtifactCaptureReply, ArtifactDesignApplyReply, BoardExportRequest, BoardExportReply, ArtifactBoardCreateReply } from './types'
import type { BridgeCommand } from '../store/events'
import type { MCPProjectInfo, MCPProjectServer, HookSectionView } from '../store/useAppStore'
import currentProjectReadmeZh from '../../../../README.zh-CN.md?raw'
import haiLogoDarkUrl from '../../../../brand/hai-logo-dark.svg?no-inline'
import haiLogoLightUrl from '../../../../brand/hai-logo-light.svg?no-inline'
import screenshotMainUrl from '../../../../brand/screenshot-main.png?url'
import screenshotTraceUrl from '../../../../brand/screenshot-trace.png?url'

// mock 项目池：pickWorkspace 轮换返回，演示「项目→会话」树（浏览器无真实文件夹选择器）
const MOCK_PROJECTS = ['/mock/proj-auth', '/mock/proj-billing', '/mock/proj-search', '/mock/proj-notify']
// mock 里「真实存在」的工作区目录（真 bridge 用 os.Stat 判定；不在集合里 = 已删除 → 面板不展示）
const MOCK_EXISTING_PROJECTS = ['/mock/workspace', ...MOCK_PROJECTS]
const MOCK_TITLES = [
  '修复登录接口 JWT 过期分支',
  '重构计费结算状态机',
  '搜索服务 ES 索引迁移',
  '通知推送重试与幂等',
  '补齐订单导出并发测试',
  '权限中间件去重梳理',
]

// mock 技能（对齐真实 bridge skills 命令返回形状：name/description/enabled 真过滤）
// unavailable_reason：mock 数据源带上「当前模型不支持」这一态（与真 bridge 的
// skillList 同字段）。没有它，三态 UI 在 mock 模式（无 key 的开发/截图环境）永远只有两态，
// 改样式时看不到真实形态。
const MOCK_SKILLS: { name: string; description: string; instructions: string; resources: string[]; enabled: boolean; source?: string; unavailable_reason?: string }[] = [
  {
    name: 'code-review',
    description: '对变更做多维度审查（正确性/安全/性能/测试覆盖），逐条验证后输出结论。',
    instructions: '# 代码评审\n\n按正确性 → 安全性 → 性能 → 测试覆盖逐条审查变更，每条给严重度与证据，最后给结论。',
    resources: ['/mock/workspace/.agents/skills/code-review/references/guide.md'],
    enabled: true,
  },
  {
    name: 'git-workflow',
    description: '分支管理、提交规范检查、合并冲突分析，会话内 git 操作护栏。',
    instructions: '# Git 工作流\n\n分支命名、提交信息规范、合并冲突处理步骤。',
    resources: [],
    enabled: true,
  },
  {
    name: 'web-research',
    description: '联网检索最新资料，引原文 + 来源列表，结果落进会话。',
    instructions: '# 联网调研\n\n检索、取原文、列来源。',
    resources: [],
    enabled: false,
  },
  {
    name: 'doc-writer',
    description: '中文技术文档、README、变更日志的写作规范与模板。',
    instructions: '# 技术写作\n\n中文文档结构、标题层级、变更日志模板。',
    resources: [],
    enabled: false,
  },
  {
    // 真 SKILL.md 的 description 是**整段**（几十到几百字），不是一句话。mock 里必须留
    // 至少一个这样的样本 —— 否则「`/` 菜单里说明文字折成十几行、压到相邻行上并溢出面板」
    // 这条真实故障在 mock 下永远复现不出来（2026-10 用户截图）。
    name: 'design-taste-frontend',
    description:
      'tasteskill v2, the anti-slop frontend skill. Art direction for websites, distilled from a study of 247 curated gallery sites (One Page Love, Awwwards Sites of the Day). Deals researched directions (idea, composition, type, palette, photographs, section blueprints) from a library, enforces a strict no-slop house style with a real-browser inspector, and runs a look-and-fix loop on screenshots.',
    instructions: '# 版式判定\n\n先给方向，再落版式，最后真浏览器复核。',
    resources: [],
    enabled: true,
  },
  {
    // 声明 requires.input: [image]，而 mock 会话的模型（如 glm-4.6）是纯文本 →
    // 真 bridge 会返回 enabled=false + unavailable_reason。mock 复刻这一态，
    // 让「当前模型不可用」在无 key 环境下也能看到与验证。
    name: 'visual-review',
    description: '审查一个已经做出来的界面（读图 → 分层找问题 → 给出可执行的修改项）。',
    instructions: '# 界面审查\n\n先读图，再按布局/排版/颜色/状态/可达性分层给问题，每条都要能落地。',
    resources: [],
    enabled: false,
    unavailable_reason: 'skill "visual-review" is unavailable for this session（当前模型 glm-4.6）: requires model input: image; switch to a model or persona that provides it, or load the skill in a session that has it',
  },
]

// 已更新过的技能名：skill_update 后重浏览 → update_available=false（模拟真实 bridge 更新刷新 commit）
const MOCK_UPDATED = new Set<string>()

// mock 定时任务（CronPage；真 bridge 由 ~/.go-code/cron.json + cron_runs.jsonl 提供）
const MOCK_CRON: {
  id: string; cron: string; prompt: string; recurring: boolean; workspace: string
  created_at: string; next_run?: string; last_run?: string; last_status?: string; run_count: number
}[] = [
  { id: 'c1', cron: '3 9 * * *', prompt: '提醒我早上打卡', recurring: true, workspace: '/workspace/go-code', created_at: new Date().toISOString(), next_run: new Date().toISOString(), last_status: 'success', run_count: 3 },
  { id: 'c2', cron: '*/5 * * * *', prompt: '拉取行情并汇总', recurring: true, workspace: '/workspace/billing', created_at: new Date().toISOString(), next_run: new Date().toISOString(), last_status: 'running', run_count: 21 },
  { id: 'c3', cron: '30 14 19 8 *', prompt: '一周后提醒提交周报', recurring: false, workspace: '/workspace/go-code', created_at: new Date().toISOString(), run_count: 0 },
]
const MOCK_CRON_RUNS = MOCK_CRON.flatMap((j) =>
  Array.from({ length: 3 }, (_, i) => ({
    run_id: `r-${j.id}-${i}`, job_id: j.id, fired_at: new Date().toISOString(), session_id: `s-cron-${j.id}-${i}`,
    status: i === 0 ? j.last_status ?? 'success' : 'success', duration_ms: 3000 + i * 1200, final_result: `示例运行结果 ${i + 1}`,
  })))

interface MockSess {
  id: string
  title: string
  /** 画布会话归属（与 bridge 的 canvas_artifact 同名字段）：非空 = 这块产物/画布的专属会话。 */
  canvas_artifact?: string
}

// normalizeMockSessions mock 注入的会话条目（localStorage 配置）→ MockSess[]；非对象/缺 id 丢弃。
function normalizeMockSessions(list: unknown[]): MockSess[] {
  const out: MockSess[] = []
  for (const item of list) {
    const o = item as { id?: unknown; title?: unknown }
    const id = typeof o?.id === 'string' ? o.id.trim() : ''
    if (!id) continue
    out.push({ id, title: typeof o?.title === 'string' && o.title ? o.title : id })
  }
  return out
}

// 每会话运行态（多 session 并行）：各自独立的 inbox（takeBatch 语义）/审批/提问/脚本进度。
// 事件按 session_id 路由进 views[sid]——背景会话的事件进自己 view，不打扰当前显示。
interface MockRunState {
  id: string
  busy: boolean // 模拟 SDK inbox 占用：运行中连发入队，脚本结束批量进下一轮
  askQueue: string[]
  pendingApproval: { id: string; runId: string } | null
  pendingQuestion: { batchId: string; toolId: string; runId: string } | null // ask_user 待答批次（answer_question 命令锚）
  lastAnswers: { questionId: string; answer: string }[] // 用户最近一次整批回答（模型流式回显）
  runSeq: number
  mode: string
  stopped: boolean // interrupt 置位：该会话主 run 脚本停止推进（after 拦截主 run 节点；afterBg 节点不受影响）
  promote?: { taskId: string; runId: string; name: string } // 运行中长工具（promote_task 命令等待锚）
  bgTool?: { taskId: string; runId: string } // 已 promote 的后台工具（interrupt_task 精确停止锚）
  toolDone?: boolean // 后台工具已正常完成
  toolInterrupted?: boolean // 后台工具已被精确中断（interrupt_task）
  failPromote?: boolean // 演示/测试钩子：promote_task 一律失败（验证前端乐观回滚 + 行内提示）
  curRunId?: string // 当前主 run id（对齐 SDK：llm_end 恒带 run_id，主 agent 归集到其 run）
}

let seq = 0
const ts = () => new Date().toISOString()

// —— 自定义 provider 校验（与 bridge validProviderName / electron isValidProviderName 同规则）——
const MOCK_BUILTIN_PROVIDERS = ['deepseek', 'openai', 'opencode', 'kimi', 'zhipu'] as const
function isValidProviderName(name: string): boolean {
  if (!name || name === 'active') return false
  return /^[A-Za-z][A-Za-z0-9_-]*$/.test(name)
}

type Emit = (line: string) => void

// mock 重放：事件名与工具参数全部对齐 SDK 真实结构（events 包 / tools·todo·subagent·plan·question）。
// 覆盖：多工具调用（list_dir/read_file+行区间/grep/edit_file/todo_add/todo_update）、
// HITL 审批（带文件 diff 预览）、HITL 反方向 ask_user 批量提问（一次问 2 条 → 列表 modal → 整批回答续跑）、
// 异步子 agent（agent_spawn + task_* 事件 + task_result_delivered 自动回传，无 agent_wait）、
// plan 模式只读调研 + plan_submit。
// 多 session 并行：每会话独立运行态 + 事件按 session_id 路由（对齐真 bridge 单进程多会话）；
// 切换活跃会话时背景会话的异步流程（子 agent/后台任务/提问/审批）继续推进到其自己的 view。
// Q1 待发送队列：运行中连发的消息全部即时推送到 mock（模拟 SDK inbox），mock 排队、当前脚本结束
// 后批量进入下一轮（对齐 SDK takeBatch）；前端 pendingQueue 镜像展示「待发送」清单。
// 事件严格串行：每个 LLM 轮 = llm_start→(think/流式)→llm_end，工具调用在其后
// —— store 的「关闭最后一条 assistant 块」依赖此顺序；每个 ask 发一个主 agent_start（runId 递增）。

// mock 里的「项目 README」（演示 / 宣传片 / 预览回归共用这一份真实内容，不用另造一份假文档）。
// 图片改写：README 里的图是**仓库相对路径**（brand/hai-logo-*.svg、brand/screenshot-*.png）。
// 真实环境由主进程 fs:read-image 读盘（见 lib/localAsset.ts），浏览器 mock 没有这条 IPC ——
// 原样渲染只会得到「读不到」的占位块（宣传片里 logo 与两张截图就是这么露出来的）。这里在 mock
// 侧把相对路径换成 Vite 打出来的资源 URL：图真能显示，形状仍与真 bridge 一致。
// logo 走 <picture>：srcset 在 <source> 上，src 在 <img> 上，两处都要改。
//
// 三个坑都在这几行里（都是实测踩出来的）：
//  ① Vite 给的是**根相对**地址（dev /@fs/…，build 因 base:'./' 是 ./assets/…）。它们没有 scheme，
//     会被 lib/localAsset.ts 的 isLocalAssetSrc 判成「本地文件路径」→ 又走回 fs:read-image →
//     浏览器 mock 里没有这条 IPC，还是读不到。补成 http(s) 绝对地址后才落到普通 <img> 分支。
//  ② svg 只有 451 字节，Vite 默认会**内联成 data URL**；而 data URL 里带逗号，srcset 解析会把它
//     当成「URL + 描述符」切开 → logo 的 <img src> 直接变空（表现为文档顶部一个破图图标）。
//     所以这两张图用 ?no-inline 拿到真实 URL。
//  ③ png 截图 400KB+，本来就不会内联，无需处理。
//
// ④ 必须**只替换 markdown 的图片/资源引用语法**，不能对全文 replaceAll：
//     README.zh-CN.md 的「目录结构」表格里有一行正文写的就是 `brand/hai-logo-light.svg`
//     （`  | \`brand/\` | 品牌 logo（深/亮两版） | \`brand/hai-logo-light.svg\` |`），
//     全文替换会把表格里的**说明文字**也换成 `http://localhost:4199/@fs/Users/<本机>/…`
//     —— 长图里直接暴出本机绝对路径（2026-09-26 实测）。
//     故按 `![alt](path)` / `<source srcset>` / `<img src>` 三种真实引用形态定位后再换。
const assetUrl = (u: string): string => new URL(u, typeof location === 'undefined' ? 'http://localhost/' : location.href).href
const ASSET_MAP: Array<[string, string]> = [
  ['brand/hai-logo-dark.svg', haiLogoDarkUrl],
  ['brand/hai-logo-light.svg', haiLogoLightUrl],
  ['brand/screenshot-main.png', screenshotMainUrl],
  ['brand/screenshot-trace.png', screenshotTraceUrl],
]
// markdown 图片：![alt](brand/xxx) —— 路径在紧跟 `(` 之后、对应 `)` 之前。
const rewriteMdImage = (s: string): string =>
  s.replace(/(!\[[^\]]*\]\()(brand\/[^)\s]+)(\))/g, (m, head: string, p: string, tail: string) => {
    const hit = ASSET_MAP.find(([from]) => p.endsWith(from))
    return hit ? `${head}${assetUrl(hit[1])}${tail}` : m
  })
// 内联 HTML 的图片引用：<img src="…"> / <source srcset="…">（README 顶部 logo 走 <picture>）。
const rewriteHtmlSrc = (s: string): string =>
  s.replace(/(<(?:img|source)\b[^>]*?\s(?:src|srcset)=")([^"]+)(")/g, (m, head: string, p: string, tail: string) => {
    const hit = ASSET_MAP.find(([from]) => p.endsWith(from))
    return hit ? `${head}${assetUrl(hit[1])}${tail}` : m
  })
const MOCK_README_ZH = rewriteHtmlSrc(rewriteMdImage(currentProjectReadmeZh))
  .replace(/\n$/, '') // 去掉文件末尾换行：行数与真实文件一致（wc -l = 426）

// —— mock 工作区文件（read_file / file_preview / 审批 diff 共用同一内容：真 bridge 从磁盘读同一文件）——
// read_file 读到几行就是几行（header 行数 = 内容实际行数）；edit_file 的 diff 只反映该工具自己的改动，
// 每个文件工具按各自参数给出不同结果（不共享同一份 canned 内容）。
// mockHash：mock 的「sha256」。真 bridge 用 sha256 十六进制串，这里只要**同内容同 hash、
// 内容变则 hash 变**（冲突判定的唯一要求）。FNV-1a 32 位足够，且不引入依赖。
function mockHash(text: string): string {
  let h = 0x811c9dc5
  for (let i = 0; i < text.length; i++) {
    h ^= text.charCodeAt(i)
    h = Math.imul(h, 0x01000193) >>> 0
  }
  return 'mock-' + h.toString(16).padStart(8, '0')
}

const MOCK_FILES: Record<string, string[]> = {
  'auth.go': [
    'package auth',
    '',
    'import (',
    '\t"errors"',
    '\t"net/http"',
    '\t"time"',
    '',
    '\t"github.com/golang-jwt/jwt/v5"',
    ')',
    '',
    'var ErrUnauthorized = errors.New("unauthorized")',
    '',
    'func Parse(r *http.Request) (string, error) {',
    '\t// 解析 Bearer header…',
    '\tauth := r.Header.Get("Authorization")',
    '\tif !strings.HasPrefix(auth, "Bearer ") {',
    '\t\treturn "", ErrUnauthorized',
    '\t}',
    '\treturn auth[len("Bearer "):], nil',
    '}',
    '',
    'func Login(w http.ResponseWriter, r *http.Request) {',
    '\ttok, err := Parse(r)',
    '\tif err != nil {',
    '\t\tw.WriteHeader(500)',
    '\t\treturn',
    '\t}',
    '\t_ = tok',
    '\tw.WriteHeader(200)',
    '}',
  ],
  'auth_test.go': [
    'package auth',
    '',
    'import "testing"',
    '',
    'func TestLoginValid(t *testing.T) { … }',
    'func TestLoginNoToken(t *testing.T) { … }',
    '// 缺少：过期 token → 401、损坏 token → 401',
  ],
  'App.vue': [
    '<template>',
    '  <div class="app">',
    '    <h1>{{ msg }}</h1>',
    '    <button @click="count++">count is {{ count }}</button>',
    '  </div>',
    '</template>',
    '',
    '<script setup lang="ts">',
    'import { ref } from "vue"',
    'const msg = ref("hello")',
    'const count = ref(0)',
    '</script>',
    '',
    '<style scoped>',
    '.app { color: #42b883; }',
    'button { padding: 4px 12px; }',
    '</style>',
  ],
  // Markdown 样例：右侧「最终文件」的预览/纯文本双模式验证用（GFM 表格 + 列表 +
  // 围栏代码 + 足够长的正文以覆盖「预览容器可滚动」）。用独立文件而非 README.md ——
  // 产出卡片回归（e2e/verify_artifacts_card.mjs）以 README.md 为样本断言 .fp-code，
  // 复用同名会把那条用例的语义改掉。
  'guide.md': [
    '# 使用指南',
    '',
    '本文件用于验证 **Markdown 预览**模式。',
    '',
    '| 参数 | 说明 |',
    '| --- | --- |',
    '| level | 强度档位 |',
    '| model | 模型名 |',
    '',
    '- 支持 GFM 表格',
    '- 支持任务列表',
    '- 支持围栏代码高亮',
    '',
    '```go',
    'func main() {',
    '\tfmt.Println("hello")',
    '}',
    '```',
    '',
    '> 引用块：预览模式应保留语义结构。',
    '',
    ...Array.from({ length: 60 }, (_, i) => `第 ${i + 1} 段：用于验证预览容器可滚动、底部内容可达。`),
  ],
  // CSV 样例（右侧「最终文件」的表格/纯文本双模式验证用，见 e2e/verify_csv_preview.mjs）。
  // 刻意混入**真实世界才有的脏东西**，让 e2e 走的是与单测同一批边界：
  //   ① 字段内的逗号（"便宜, 常买"）      ② 字段内的换行（引号**从字段起始**才有引用语义）
  //   ③ 转义引号（""他说""）              ④ 管道符与 markdown 语法（*粗* / `码`）
  //   ⑤ 少一列的行（脏数据，末行只有 2 个字段）
  // 注意 ② 的写法：引号必须在**字段起始位**（",多行…"）才是「引用开始」，写在字段中部
  // （多行备注："…）按字面引号处理 → 换行仍会切成两行（Excel 同款，见 lib/csv.ts）。
  'sales.csv': [
    '产品,数量,单价,备注',
    '苹果,3,5.5,"便宜, 常买"',
    '梨,2,8,"多行备注：需要冷藏\n第二行说明"',
    '他说,1,0,"好的""没问题"""',
    '记号笔,4,12,*促销* `SKU-9527`',
    '凑数行,1,1',
  ],
  // 大文件闸：700 行数据（超 500 行上限）→ 验证「只渲染前 N 行 + 还有 M 行」提示。
  'big.csv': [
    'id,val',
    ...Array.from({ length: 700 }, (_, i) => `${i + 1},v${i + 1}`),
  ],
  // 项目 README：真实内容（见上面的 MOCK_README_ZH）。不用 README.md 这个名字 ——
  // 产出卡片回归（e2e/verify_artifacts_card.mjs）以 README.md 为样本断言 .fp-code，
  // 复用同名会把那条用例的语义改掉。
  'README.zh-CN.md': MOCK_README_ZH.split('\n'),
  // —— HTML 预览探针的样例（e2e/verify_html_file_preview.mjs）——
  // 刻意带 <script> 与内联事件：html 渲染器的沙箱若误开了 allow-scripts，它们会写
  // window.__pwned / __onerror / __onload，探针据此当场红（不靠「看起来像」判断执行没执行）。
  'demo.html': [
    '<!doctype html>',
    '<html lang="zh">',
    '<head><meta charset="utf-8"><title>demo</title></head>',
    '<body>',
    '<h1>标题</h1>',
    '<p id="note">静态预览，不执行脚本</p>',
    '<script>window.__pwned = 1; document.title = "pwned"</script>',
    '</body>',
    '</html>',
  ],
  // 注入样例：两个内联事件向量（图片加载失败的 onerror、SVG 的 onload）。<img> 的 src 用
  // data:,（必然解码失败）→ 若脚本能跑，onerror 一定触发，不会因为「图恰好加载成功」而假绿。
  'inject.html': [
    '<!doctype html>',
    '<html><body>',
    '<h1>注入样例</h1>',
    '<img src="data:," onerror="window.__onerror = 1">',
    '<svg width="8" height="8" onload="window.__onload = 1"></svg>',
    '</body></html>',
  ],
  // 截断样例：真 bridge 在超过 1 MiB 时给 truncated=true（file_preview 的上限）。塞 1 MiB
  // 样例内容进探针没有意义 —— 这里用固定 fixture 复刻**同一个字段契约**（见 MOCK_TRUNCATED）。
  'huge.html': [
    '<!doctype html>',
    '<html><body><h1>截断样例</h1></body></html>',
  ],
}

/**
 * 按 basename 声明「这份样例在真 bridge 里会被截断」——file_preview 的 truncated 只能由
 * bridge 的 1 MiB 闸产生，mock 里没有真文件可量，故用固定清单表达同一契约。
 */
const MOCK_TRUNCATED = new Set(['huge.html'])

// —— mock 命令校验（与真 bridge 同规则：拒绝式失败，返回中文原因；null = 通过）——
// 放在模块级而非类内：纯函数、无状态，mock 里被 dispatch 直接调用。
const MOCK_HOOK_EVENTS = ['SessionStart', 'UserPromptSubmit', 'PreToolUse', 'PostToolUse', 'PostToolBatch', 'PreCompact', 'Stop']

export function validateMockMCPServers(servers: Record<string, MCPServerCfg>): string | null {
  for (const [name, c] of Object.entries(servers)) {
    if (!name.trim()) return '服务器名不能为空'
    // 归一与真 bridge（mcp.ServerConfig.Validate）同口径：streamable_http / streamable-http
    // 都是 http 的别名。mock 校验若比真实现更严/更松，e2e 就会锁住错的行为。
    const type = (c?.type ?? 'stdio').trim().toLowerCase()
    const stdio = type === '' || type === 'stdio'
    const remote = type === 'http' || type === 'streamable_http' || type === 'streamable-http' || type === 'sse'
    if (!stdio && !remote) return `未知 type ${c?.type}`
    if (stdio && !c?.command?.trim()) return `${name}: stdio 需 command`
    if (remote && !c?.url?.trim()) return `${name}: 需 url`
  }
  return null
}

export function validateMockHooks(body: HookSectionView): string | null {
  for (const [ev, groups] of Object.entries(body.events ?? {})) {
    if (!MOCK_HOOK_EVENTS.includes(ev)) return `未知事件 ${ev}`
    for (const g of groups ?? []) {
      const m = g.matcher?.trim()
      if (m && !/^[A-Za-z0-9_\-|,]+$/.test(m)) {
        try {
          new RegExp(m)
        } catch {
          return `matcher 非法正则：${m}`
        }
      }
      for (const h of g.hooks ?? []) {
        const type = (h.type ?? '').trim().toLowerCase()
        if (type && type !== 'command') return `暂不支持的 handler 类型：${h.type}`
        if (!h.command?.trim()) return '命令不能为空'
        if (h.timeout != null && h.timeout < 0) return '超时不能为负数'
      }
    }
  }
  return null
}

// —— mock 虚拟文件树（@ 引用浏览/读取用；浏览器无真实文件系统，模拟工作区内外结构）——
const MOCK_FS_DIRS: Record<string, string[]> = {
  '/mock': ['workspace', 'proj-auth', 'proj-billing', 'proj-search', 'proj-notify'],
  '/mock/workspace': ['src', 'docs'],
  '/mock/workspace/src': [],
  '/mock/workspace/docs': [],
  '/mock/proj-auth': ['src'],
  '/mock/proj-auth/src': [],
  '/mock/proj-billing': ['src'],
  '/mock/proj-billing/src': [],
  '/mock/proj-search': ['src'],
  '/mock/proj-search/src': [],
  '/mock/proj-notify': ['src'],
  '/mock/proj-notify/src': [],
}
const MOCK_FS_FILES: Record<string, string[]> = {
  '/mock/workspace': ['auth.go', 'auth_test.go', 'README.md', 'README.zh-CN.md'],
  '/mock/proj-auth': ['auth.go', 'README.md', 'README.zh-CN.md'], // @ 面板首屏有文件条目可点选（verify 4a）
  '/mock/workspace/src': ['main.go', 'util.go'],
  '/mock/workspace/docs': ['guide.md'],
  '/mock/proj-auth/src': ['svc.go', 'App.vue'], // .vue 单文件组件：右侧文件栏高亮验证
  '/mock/proj-billing/src': ['billing.go'],
  '/mock/proj-search/src': ['search.go', 'index.go'],
  '/mock/proj-notify/src': ['notify.go'],
}

// —— 可变虚拟文件树 ——
//
// 上面两张表是**种子**（e2e 依赖这些固定名字）。文件树写操作（重命名/移动/新建/删除）必须
// 改变后续 fsList 的返回 —— 否则 e2e 只能断言「菜单点了没报错」，无法证明「文件真的过去了」。
// 于是把静态表摊平成一张 路径 → 类型 的 Map，所有读写都走它：种子的语义不变（同一批名字、
// 同样的目录/文件划分），但可以被修改。
const mockTree = new Map<string, 'dir' | 'file'>()
function seedMockTree(): void {
  mockTree.clear()
  for (const [dir, kids] of Object.entries(MOCK_FS_DIRS)) {
    mockTree.set(dir, 'dir')
    for (const n of kids) mockTree.set(`${dir}/${n}`, 'dir')
  }
  for (const [dir, kids] of Object.entries(MOCK_FS_FILES)) {
    if (!mockTree.has(dir)) mockTree.set(dir, 'dir')
    for (const n of kids) mockTree.set(`${dir}/${n}`, 'file')
  }
}
seedMockTree()

const mockNorm = (p: string): string => String(p ?? '').replace(/\/+$/, '')
const mockKind = (p: string): 'dir' | 'file' | null => mockTree.get(mockNorm(p)) ?? null
const mockIsDir = (p: string): boolean => mockKind(p) === 'dir'
const mockIsFile = (p: string): boolean => mockKind(p) === 'file'

// mockFsChildren 虚拟目录子项（目录已知 → 子项列表；未知 → null 表示不存在）
function mockFsChildren(dir: string): { name: string; path: string; isDir: boolean }[] | null {
  const base = mockNorm(dir)
  if (!base.startsWith('/mock')) return null
  if (!mockIsDir(base)) return null
  const out: { name: string; path: string; isDir: boolean }[] = []
  for (const [k, kind] of mockTree) {
    if (k === base || !k.startsWith(base + '/')) continue
    const rest = k.slice(base.length + 1)
    if (rest.includes('/')) continue // 只列直接子项
    out.push({ name: rest, path: `${base}/${rest}`, isDir: kind === 'dir' })
  }
  return out
}

// rekeyMockTree 把 oldPath 及其整棵子树改挂到 newPath（重命名/移动共用）。
function rekeyMockTree(oldPath: string, newPath: string): void {
  const from = mockNorm(oldPath)
  const moved: [string, string, 'dir' | 'file'][] = []
  for (const [k, kind] of mockTree) {
    if (k === from) moved.push([k, newPath, kind])
    else if (k.startsWith(from + '/')) moved.push([k, newPath + k.slice(from.length), kind])
  }
  for (const [k] of moved) mockTree.delete(k)
  for (const [, to, kind] of moved) mockTree.set(to, kind)
}

// copyMockTree 把 src 整棵子树**复制**到 dest（duplicate 用；rekey 是移动，别混用）。
function copyMockTree(src: string, dest: string): void {
  const from = mockNorm(src)
  const entries: [string, 'dir' | 'file'][] = []
  for (const [k, kind] of mockTree) {
    if (k === from) entries.push([dest, kind])
    else if (k.startsWith(from + '/')) entries.push([dest + k.slice(from.length), kind])
  }
  for (const [to, kind] of entries) mockTree.set(to, kind)
}

function mockInside(child: string, parent: string): boolean {
  return child === parent || child.startsWith(parent + '/')
}

// 写操作守卫：与 electron/fs-ops.ts 同口径的**最小集**（绝对路径、不越出工作区、不动根、
// 名字合法、同名拒绝）。mock 不模拟敏感目录（浏览器里没有真实 HOME）。
function mockGuard(workspace: string, p: string, allowRoot: boolean): string | null {
  if (!workspace || !p || !p.startsWith('/')) return '无效路径'
  if (!mockInside(mockNorm(p), mockNorm(workspace))) return '只能操作当前工作区内的文件'
  if (!allowRoot && mockNorm(p) === mockNorm(workspace)) return '不能操作工作区根目录'
  return null
}

function mockNameError(name: string): string | null {
  const n = String(name ?? '').trim()
  if (!n) return '名称不能为空'
  if (n === '.' || n === '..') return '名称无效'
  if (n.includes('/')) return '名称不能包含斜杠'
  return null
}

const mockParent = (p: string): string => mockNorm(p).slice(0, mockNorm(p).lastIndexOf('/')) || '/'
const mockBase = (p: string): string => mockNorm(p).split('/').pop() ?? ''

// mockOpRename / Move / Mkdir / CreateFile / Duplicate / Trash：返回与真实主进程同形状的结果。
function mockOpRename(req: { workspace: string; path: string; name: string }): { ok: boolean; path?: string; error?: string; code?: string } {
  const nameErr = mockNameError(req?.name)
  if (nameErr) return { ok: false, error: nameErr, code: 'INVALID_NAME' }
  const err = mockGuard(req?.workspace, req?.path, false)
  if (err) return { ok: false, error: err, code: 'DENIED' }
  if (!mockKind(req.path)) return { ok: false, error: '文件不存在', code: 'NOT_FOUND' }
  const dest = `${mockParent(req.path)}/${String(req.name).trim()}`
  if (dest === mockNorm(req.path)) return { ok: true, path: dest }
  if (mockTree.has(dest)) return { ok: false, error: '目标位置已存在同名项目', code: 'EXISTS' }
  rekeyMockTree(req.path, dest)
  return { ok: true, path: dest }
}

function mockOpMove(req: { workspace: string; src: string; destDir: string }): { ok: boolean; path?: string; error?: string; code?: string } {
  const err = mockGuard(req?.workspace, req?.src, false) ?? mockGuard(req?.workspace, req?.destDir, true)
  if (err) return { ok: false, error: err, code: 'DENIED' }
  if (!mockIsDir(req.destDir)) return { ok: false, error: '目标目录不存在', code: 'NOT_FOUND' }
  if (mockParent(req.src) === mockNorm(req.destDir)) return { ok: true, path: mockNorm(req.src) }
  if (mockInside(mockNorm(req.destDir), mockNorm(req.src))) {
    return { ok: false, error: '不能把目录移动到它自己里面', code: 'CYCLE' }
  }
  const dest = `${mockNorm(req.destDir)}/${mockBase(req.src)}`
  if (mockTree.has(dest)) return { ok: false, error: '目标目录已存在同名项目', code: 'EXISTS' }
  rekeyMockTree(req.src, dest)
  return { ok: true, path: dest }
}

function mockOpCreate(req: { workspace: string; dir: string; name: string }, kind: 'dir' | 'file'): { ok: boolean; path?: string; error?: string; code?: string } {
  const nameErr = mockNameError(req?.name)
  if (nameErr) return { ok: false, error: nameErr, code: 'INVALID_NAME' }
  const err = mockGuard(req?.workspace, req?.dir, true)
  if (err) return { ok: false, error: err, code: 'DENIED' }
  if (!mockIsDir(req.dir)) return { ok: false, error: '目标目录不存在', code: 'NOT_FOUND' }
  const dest = `${mockNorm(req.dir)}/${String(req.name).trim()}`
  if (mockTree.has(dest)) return { ok: false, error: '已存在同名项目', code: 'EXISTS' }
  mockTree.set(dest, kind)
  return { ok: true, path: dest }
}

function mockOpDuplicate(req: { workspace: string; path: string }): { ok: boolean; path?: string; error?: string; code?: string } {
  const err = mockGuard(req?.workspace, req?.path, false)
  if (err) return { ok: false, error: err, code: 'DENIED' }
  const kind = mockKind(req.path)
  if (!kind) return { ok: false, error: '文件不存在', code: 'NOT_FOUND' }
  const dir = mockParent(req.path)
  const base = mockBase(req.path)
  const ext = kind === 'file' && base.includes('.') ? base.slice(base.lastIndexOf('.')) : ''
  const stem = ext ? base.slice(0, -ext.length) : base
  for (let i = 1; i <= 99; i++) {
    const candidate = `${dir}/${stem}${i === 1 ? ' copy' : ` copy ${i}`}${ext}`
    if (mockTree.has(candidate)) continue
    copyMockTree(req.path, candidate)
    return { ok: true, path: candidate }
  }
  return { ok: false, error: '副本过多，无法命名', code: 'EXISTS' }
}

function mockOpCopy(req: { workspace: string; src: string; destDir: string }): { ok: boolean; path?: string; error?: string; code?: string } {
  const err = mockGuard(req?.workspace, req?.src, false) ?? mockGuard(req?.workspace, req?.destDir, true)
  if (err) return { ok: false, error: err, code: 'DENIED' }
  if (!mockIsDir(req.destDir)) return { ok: false, error: '目标目录不存在', code: 'NOT_FOUND' }
  if (mockInside(mockNorm(req.destDir), mockNorm(req.src))) {
    return { ok: false, error: '不能把目录复制到它自己里面', code: 'CYCLE' }
  }
  const dest = `${mockNorm(req.destDir)}/${mockBase(req.src)}`
  if (mockTree.has(dest)) return { ok: false, error: '目标目录已存在同名项目', code: 'EXISTS' }
  copyMockTree(req.src, dest)
  return { ok: true, path: dest }
}

// mockOpImport：浏览器 mock 没有真实磁盘，源只按 basename 落地。
// 与真实主进程的差别（不校验源是否存在）是刻意的：e2e 要能造一个「从访达拖进来的文件」，
// 而浏览器里那个 File 永远不对应任何真实路径。
function mockOpImport(req: { workspace: string; destDir: string; sources: string[] }): {
  ok: boolean
  imported: string[]
  failed: { name: string; error: string }[]
} {
  const imported: string[] = []
  const failed: { name: string; error: string }[] = []
  const err = mockGuard(req?.workspace, req?.destDir, true)
  if (err) return { ok: false, imported, failed: [{ name: '', error: err }] }
  if (!mockIsDir(req.destDir)) return { ok: false, imported, failed: [{ name: '', error: '目标目录不存在' }] }
  for (const src of Array.isArray(req?.sources) ? req.sources : []) {
    const name = String(src).split('/').pop() || ''
    if (!name) {
      failed.push({ name: '', error: '无效的源路径' })
      continue
    }
    const dest = `${mockNorm(req.destDir)}/${name}`
    if (mockTree.has(dest)) {
      failed.push({ name, error: '目标目录已存在同名项目' })
      continue
    }
    mockTree.set(dest, 'file')
    imported.push(dest)
  }
  return { ok: true, imported, failed }
}

function mockOpTrash(req: { workspace: string; path: string }): { ok: boolean; path?: string; error?: string; code?: string } {
  const err = mockGuard(req?.workspace, req?.path, false)
  if (err) return { ok: false, error: err, code: 'DENIED' }
  if (!mockKind(req.path)) return { ok: false, error: '文件不存在', code: 'NOT_FOUND' }
  for (const k of [...mockTree.keys()]) {
    if (k === mockNorm(req.path) || k.startsWith(mockNorm(req.path) + '/')) mockTree.delete(k)
  }
  return { ok: true, path: mockNorm(req.path) }
}

// —— 产物管理页（Artifacts，§14.15）的 mock 数据源 ——
//
// 为什么要一份内存里的「版本库」而不是常量数组：重命名 / 删除 / 重新生成封面这三条
// 写动作在浏览器里必须**真的生效**（刷新后仍是新标题、删掉的卡片不再回来），否则 e2e
// 只能断言「请求发出去了」，做不到 §14.15.9 要求的「刷新后仍是新标题」。
//
// 形状刻意与 bridge 一致：列表只带 coverHash、**不带 dataUrl** —— 封面是单独一次
// artifactCover 取的（60 张封面塞进列表会把首屏推爆，真 bridge 也不这么干）。
type MockArtifactRecord = {
  item: ArtifactListItem
  versions: ArtifactVersionItem[]
  files: { path: string; size: number }[]
  verify: ArtifactVerify
}

const mockArtifactStore = new Map<string, MockArtifactRecord>()

// 全局产物根（mock）：真 bridge 的根在 `~/.go-code/artifacts`，浏览器档没有磁盘，
// 但**必须**照样给一条绝对路径 —— 前端的 `absOf` 是 `root + '/' + entry`，
// 少了 root 就只能在卡片上显示 entry（e2e 也就验不到"绝对路径"这条）。
const MOCK_ARTIFACT_ROOT = '/mock/.go-code/artifacts'
// 两个"来源工作区"：列表跨工作区之后，卡片上的 badge 要能看出"这条是别的项目里做的"。
const MOCK_ARTIFACT_WS_LOCAL = '/mock/workspace'
const MOCK_ARTIFACT_WS_OTHER = '/mock/proj-billing'

// mockArtifactSeed 首次访问时铺三条，覆盖三种卡片形态：
//   ① 封面齐全（coverVersion === latest），最普通的卡（来源 = 当前工作区）；
//   ② 封面落后一版（coverVersion < latest）→ 卡片右下角「封面待更新」点；
//   ③ 入口文件已丢（entryMissing）→ 卡片上的告警点 + 详情抽屉里的警示。
//
// entry 是**全局根相对**（`<slug>/...`，迁移后不再带 `artifacts/` 前缀）；
// 第三条刻意**不带** workspace：老库里的产物没有来源记录，badge 要显示"未知"。
function mockArtifactRecords(): Map<string, MockArtifactRecord> {
  if (mockArtifactStore.size > 0) return mockArtifactStore
  const now = Date.now()
  const iso = (msAgo: number) => new Date(now - msAgo).toISOString()
  const seed: MockArtifactRecord[] = [
    {
      item: {
        id: 'art_flappy', title: '打砖块小游戏', entry: 'flappy-bird/index.html',
        workspace: MOCK_ARTIFACT_WS_LOCAL,
        type: 'html', latest: 3, fileCount: 4, totalBytes: 61_233,
        coverVersion: 3, coverHash: 'c9f1a2', updatedAt: iso(12 * 60_000), entryMissing: false,
      },
      versions: [
        { version: 3, hash: 'h3a1', createdAt: iso(12 * 60_000), bytes: 61_233, files: 4 },
        { version: 2, hash: 'h2b7', createdAt: iso(86_400_000), bytes: 58_002, files: 4 },
        { version: 1, hash: 'h1c4', createdAt: iso(3 * 86_400_000), bytes: 41_900, files: 3 },
      ],
      files: [
        { path: 'index.html', size: 15_249 },
        { path: 'assets/game.js', size: 38_112 },
        { path: 'assets/style.css', size: 4_120 },
        { path: 'assets/sprite.svg', size: 3_752 },
      ],
      verify: { status: 'pass', warnings: [] },
    },
    {
      item: {
        id: 'art_pricing', title: '定价分析报告', entry: 'pricing/report.html',
        workspace: MOCK_ARTIFACT_WS_OTHER,
        type: 'html', latest: 5, fileCount: 2, totalBytes: 118_904,
        coverVersion: 4, coverHash: 'b7d30e', updatedAt: iso(2 * 3_600_000), entryMissing: false,
      },
      versions: [
        { version: 5, hash: 'h5d2', createdAt: iso(2 * 3_600_000), bytes: 118_904, files: 2 },
        { version: 4, hash: 'h4e8', createdAt: iso(9 * 3_600_000), bytes: 112_400, files: 2 },
      ],
      files: [
        { path: 'report.html', size: 96_512 },
        { path: 'data/prices.json', size: 22_392 },
      ],
      verify: { status: 'warn', warnings: ['外部图片 2 张未随产物落盘'] },
    },
    {
      item: {
        id: 'art_quarter', title: 'Q4 渠道预算表', entry: 'quarter/budget.pdf',
        // 来源未知：老库里的产物没有 workspace 记录（badge 显示「未知」）。
        type: 'pdf', latest: 1, fileCount: 1, totalBytes: 240_128,
        coverVersion: 0, coverHash: '', updatedAt: iso(4 * 86_400_000), entryMissing: true,
      },
      versions: [{ version: 1, hash: 'h1f9', createdAt: iso(4 * 86_400_000), bytes: 240_128, files: 1 }],
      files: [{ path: 'budget.pdf', size: 240_128 }],
      verify: { status: 'fail', warnings: ['入口文件不存在：quarter/budget.pdf'] },
    },
  ]
  for (const r of seed) mockArtifactStore.set(r.item.id, r)
  return mockArtifactStore
}

// 只读口径的 dev 接缝（与 __mockEmit 同性质）：浏览器里没有「只读挂载的工作区」，
// e2e 需要在 bundle 求值前把它打开才能验「只读态按钮 disabled」这条。
function mockArtifactsReadonly(): boolean {
  return (globalThis as { __haiArtifactsReadonly?: boolean }).__haiArtifactsReadonly === true
}

// 封面占位图：**真实可渲染的 SVG data URL**（离屏截图在浏览器里不存在，但卡片的
// object-fit / 16:10 / 首像素非背景色都必须能被看见与断言）。底色按 id 派生、互不相同。
function mockArtifactCoverDataUrl(item: ArtifactListItem): string {
  const palettes = ['#d97a66', '#4f7f9b', '#8f7ac2', '#5f9163']
  const idx = [...item.id].reduce((n, c) => n + c.charCodeAt(0), 0) % palettes.length
  const bg = palettes[idx]
  const tw = item.title.length * 15 + 24
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="400" viewBox="0 0 640 400">`
    + `<rect width="640" height="400" fill="${bg}"/>`
    + `<rect x="0" y="0" width="640" height="28" fill="rgba(255,255,255,0.22)"/>`
    + `<text x="24" y="200" font-size="26" fill="#ffffff" font-family="sans-serif">${escapeXml(item.title)}</text>`
    + `<text x="24" y="236" font-size="14" fill="rgba(255,255,255,0.78)" font-family="sans-serif">v${item.latest} · ${item.fileCount} files</text>`
    + `<rect x="24" y="272" width="${Math.min(tw, 560)}" height="10" rx="5" fill="rgba(255,255,255,0.5)"/>`
    + `</svg>`
  const b64 = btoa(Array.from(new TextEncoder().encode(svg), (b) => String.fromCharCode(b)).join(''))
  return `data:image/svg+xml;base64,${b64}`
}

function escapeXml(s: string): string {
  return s.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&apos;' }[c] ?? c))
}

// 新建画布（多画布 MVP，mock）：真的往 mock 产物库插一条 type=board 记录，所以
// 「新建 → 列表里出现 → 打开 → 切换器里能选中」整条 UI 链路在浏览器档里都能跑。
// 序号让连续新建拿到不同入口（board、board-2…），与真 bridge 的候选顺序同形。
let mockBoardCreateSeq = 0

function mockBoardCreate(req: { workspace: string; title?: string; board?: Record<string, unknown> }): ArtifactBoardCreateReply {
  if (!req || !req.workspace) return { ok: false, error: '缺少工作区', code: 'BAD_REQUEST' }
  mockBoardCreateSeq += 1
  const n = mockBoardCreateSeq
  const id = `art_mockboard${n}`
  // entry 是全局根相对（`<slug>/board.json`）：迁移后源码就在全局根下，不再有
  // `<ws>/artifacts/` 这一层 —— 拼绝对路径靠回执里的 root。
  const entry = n === 1 ? 'board/board.json' : `board-${n}/board.json`
  const title = (req.title ?? '').trim() || 'Board'
  const createdAt = new Date().toISOString()
  const bytes = JSON.stringify(req.board ?? { schema: 1, nodes: [] }).length
  const versionId = `mock-${id}-v1`
  mockArtifactRecords().set(id, {
    item: {
      id, title, entry, workspace: req.workspace, type: 'board', latest: 1, fileCount: 1, totalBytes: bytes,
      // 画布没有"截图封面"这回事（与白板同口径）：coverHash 空 = 卡片用 DESIGN 占位。
      coverVersion: 0, coverHash: '', updatedAt: createdAt, entryMissing: false,
    },
    versions: [{ version: 1, hash: versionId, createdAt, bytes, files: 1 }],
    files: [{ path: 'board.json', size: bytes }],
    verify: { status: 'pass', warnings: [] },
  })
  return { ok: true, id, entry, title, version: 1, versionId }
}

function mockArtifactList(req: ArtifactListRequest): ArtifactListReply {
  const all = [...mockArtifactRecords().values()].map((r) => r.item)
  const q = (req.q ?? '').trim().toLowerCase()
  const type = (req.type ?? '').trim().toLowerCase()
  // workspace = **来源筛选**（不是"当前工作区"）：给了只看这个工作区首次发布的产物，
  // 不给就是全量 —— 与 bridge 的 artifact_cmd_list 同一语义。前端列表默认不带它。
  const origin = (req.workspace ?? '').trim()
  let items = all.filter((it) => {
    if (origin && (it.workspace ?? '') !== origin) return false
    if (q && !`${it.title} ${it.entry} ${it.id}`.toLowerCase().includes(q)) return false
    if (type && it.type.toLowerCase() !== type) return false
    return true
  })
  const sort = req.sort ?? 'updated'
  items = items.sort((a, b) => {
    if (sort === 'title') return a.title.localeCompare(b.title)
    if (sort === 'version') return b.latest - a.latest
    if (sort === 'created') return a.updatedAt.localeCompare(b.updatedAt) * -1
    return b.updatedAt.localeCompare(a.updatedAt)
  })
  const total = items.length
  // 游标 = 偏移量（真 bridge 是不透明串；前端只用「有没有 nextCursor」这一件事）
  const start = Number(req.cursor ?? 0) || 0
  const limit = req.limit && req.limit > 0 ? req.limit : 60
  const page = items.slice(start, start + limit)
  const next = start + limit < total ? String(start + limit) : undefined
  return {
    ok: true,
    items: page,
    total,
    ...(next ? { nextCursor: next } : {}),
    // 全局根：items[].entry 相对它，前端拼绝对路径只认这个字段。
    root: MOCK_ARTIFACT_ROOT,
    readonly: mockArtifactsReadonly(),
  }
}

function mockArtifactGet(req: { id: string; version?: number }): ArtifactGetReply {
  const rec = mockArtifactRecords().get(req.id)
  if (!rec) return { ok: false, error: `产物不存在：${req.id}`, code: 'NOT_FOUND' }
  // 自检采集（§15）：浏览器档没有真的预览页，但 e2e 需要一个"有报错"的样本才能验抽屉区块
  // —— 只给第一张卡（id 以 mock 数据里的顺序为准），其余返回空数组（= 没报错）。
  const runtimeErrors = rec === mockArtifactRecords().values().next().value
    ? [
        { kind: 'error', message: 'ReferenceError: heroTitle is not defined', at: Date.now() },
        { kind: 'unhandledrejection', message: 'TypeError: fetch failed', at: Date.now() },
      ]
    : []
  return {
    ok: true,
    artifact: rec.item,
    // 全局根（与 list 同一契约）：详情抽屉显示源码绝对路径时只认它。
    root: MOCK_ARTIFACT_ROOT,
    versions: rec.versions,
    files: rec.files,
    // 这一版的入口与 manifest 键（P1-6）：浏览器档也要给，否则 Board 节点的
    // 「入口已失效」在 mock 下永远判成"不知道"，e2e 就验不到这条角标。
    // 真 bridge 的键是**全局根相对**（`<slug>/index.html`），mock 的 files 是产物内
    // 相对路径，所以这里按入口目录拼一次 —— 形状必须一致，否则前端要分两套比较。
    entry: rec.item.entry,
    entries: mockManifestKeys(rec),
    verify: rec.verify,
    runtimeErrors,
  }
}

/** mock 的 manifest 键：入口目录 + 产物内相对路径（与真 bridge 同口径）。 */
function mockManifestKeys(rec: MockArtifactRecord): string[] {
  const dir = rec.item.entry.includes('/') ? rec.item.entry.slice(0, rec.item.entry.lastIndexOf('/')) : ''
  const keys = rec.files.map((f) => (dir ? `${dir}/${f.path}` : f.path))
  if (!keys.includes(rec.item.entry)) keys.push(rec.item.entry)
  return keys.sort()
}

// 预览首跳（mock）：真 bridge 回的是本地 HTTP 预览宿主的签名 URL；浏览器 mock 没有宿主，
// 就给一条**可断言**的占位 URL —— e2e 要验的是"点了卡片 → 走的不是 openFile，而是
// embedOpenTarget(这条 url)"，而不是页面真渲染了什么（渲染由 Go 侧 e2e 覆盖）。
/** mock 的选区上报记录（sid → 最后一次上报）：e2e 用它断言"删 chip 会重报全量"。 */
export const mockArtifactSelections = new Map<string, { refs: Record<string, unknown>[]; replace: boolean }>()

function mockArtifactPreview(req: { id: string; version?: number }): ArtifactPreviewReply {
  const rec = mockArtifactRecords().get(req.id)
  if (!rec) return { ok: false, error: `产物不存在：${req.id}`, code: 'NOT_FOUND' }
  const version = req.version && req.version > 0 ? req.version : rec.item.latest
  const hit = rec.versions.find((v) => v.version === version)
  if (!hit) {
    return { ok: false, error: `版本已回收：v${version}`, code: 'VERSION_GONE' }
  }
  return {
    ok: true,
    url: `http://127.0.0.1:1/mock/${encodeURIComponent(req.id)}/${version}/index.html`,
    viewToken: `mock-${req.id}-${version}`,
    expiresAt: new Date(Date.now() + 10 * 60_000).toISOString(),
    // 版本事实（§17.6.1）：mock 也如实回，前端「chip 带 version/versionId」这类断言才能在
    // 浏览器探针里跑起来，而不是只有真 bridge 上才成立。
    version,
    versionId: hit.hash,
    // 设计能力（§3.3）：浏览器档**没有**预览视图，也就没有求值/截图通道 → 如实报 none。
    // 这里刻意不报 'full'：那会让 inspector 在 mock 下打开，然后每条读样式都撞 UNSUPPORTED。
    design: {
      mode: 'none',
      reason: 'INSPECTOR_BLOCKED',
      editable: false,
      entry: rec.item.entry,
      type: rec.item.type,
      partial: false,
      max_elements: 8, // = artifacts.SelectionMaxPerSend
    },
  }
}

function mockArtifactCover(req: { id: string; version?: number; force?: boolean }): ArtifactCoverReply {
  const rec = mockArtifactRecords().get(req.id)
  if (!rec) return { ok: false, error: `产物不存在：${req.id}`, code: 'NOT_FOUND' }
  // version 指定旧版时如实回那条版本的哈希：前端缓存键是 `${id}@${hash}`，
  // 若这里恒回最新哈希，「重开旧版本」会命中最新的图（静默错图）。
  const version = req.version && req.version > 0 ? req.version : rec.item.coverVersion || rec.item.latest
  const dataUrl = mockArtifactCoverDataUrl({ ...rec.item, latest: version })
  // hash 与列表侧对齐：没封面（coverHash 空）时给出一个确定性值，仍能走缓存与去重。
  // 浏览器档没有版本库可写，所以"懒生成"就是**现算一张 SVG**：它同样回 hash + version，
  // 前端那条"空 coverHash 也要请求、回来写回列表项"的路径在 mock 下能完整走通。
  const hash = req.force ? `mock${version}-${Date.now()}` : rec.item.coverHash || `mock${version}`
  return { ok: true, dataUrl, bytes: dataUrl.length, hash, version }
}

// 产物写命令的 workspace 闸（mock 版，与 bridge 的 artifactWorkspace 同一口径）：
// 缺 workspace 就 BAD_REQUEST，**不**退到某个"默认工作区"。这样"前端忘了带 workspace"
// 在浏览器档 e2e 里也会现形（真机上表现为删除/改名永远失败 + 一句 toast）。
function mockArtifactNeedWorkspace(req: { workspace?: string }, cmd: string): ArtifactWriteReply | null {
  if (!String(req?.workspace ?? '').trim()) {
    return { ok: false, error: `${cmd}: workspace 为空（产物命令必须绑定工作区）`, code: 'BAD_REQUEST' }
  }
  return null
}

function mockArtifactRename(req: { workspace: string; id: string; title: string }): ArtifactWriteReply {
  const missing = mockArtifactNeedWorkspace(req, 'artifact_rename')
  if (missing) return missing
  if (mockArtifactsReadonly()) return { ok: false, error: '当前工作区为只读（另一个窗口正在写入）', code: 'READONLY' }
  const rec = mockArtifactRecords().get(req.id)
  if (!rec) return { ok: false, error: `产物不存在：${req.id}`, code: 'NOT_FOUND' }
  const title = (req.title ?? '').trim()
  if (!title) return { ok: false, error: '标题不能为空' }
  rec.item = { ...rec.item, title }
  return { ok: true }
}

function mockArtifactDelete(req: { workspace: string; id: string; deleteFiles?: boolean }): ArtifactWriteReply {
  const missing = mockArtifactNeedWorkspace(req, 'artifact_delete')
  if (missing) return missing
  if (mockArtifactsReadonly()) return { ok: false, error: '当前工作区为只读（另一个窗口正在写入）', code: 'READONLY' }
  const rec = mockArtifactRecords().get(req.id)
  if (!rec) return { ok: false, error: `产物不存在：${req.id}`, code: 'NOT_FOUND' }
  // deleteFiles 的语义（§14.15.7）：默认只删版本库，源码留在全局根下；
  // 勾选才连源码一起删。
  //
  // 全局库之后源码在 `<root>/<entry>`，**不在**当前工作区的文件树里（mockTree 是工作区
  // 树）：这里没有可删的虚拟文件，只有版本库记录。旧实现按 `<entry>` 去删 mockTree
  // 只是在旧路径口径下碰巧成立，搬进全局根后那条匹配永远打不中。
  mockArtifactStore.delete(req.id)
  return { ok: true }
}

// mock 侧「算不算图片」的扩展名集合：与 electron/read-image.ts 的 IMAGE_MIMES 同集合，
// 但浏览器拿不到主进程模块，只能各自一份（漏一个的后果只是 mock 少回一种图，e2e 立刻能看见）。
const MOCK_IMAGE_EXTS = new Set(['png', 'jpg', 'jpeg', 'gif', 'webp', 'avif', 'bmp', 'ico', 'svg'])

// read_file 工具结果：只显示请求的行区间（start/end 截断到文件实际行数；header 行数 = 内容实际行数）。
// 读到几行就是几行 —— 不同 read_file 调用按各自行区间给出不同内容。
function readResult(path: string, start: number, end: number): string {
  const lines = MOCK_FILES[path] ?? []
  const total = lines.length
  const s = Math.max(1, start || 1)
  const e = Math.min(total, end || total)
  const body = lines.slice(s - 1, e).map((ln, i) => `${s + i}: ${ln}`).join('\n')
  return `[read_file: ${path}, ${total} lines total, showing ${s}-${e}]\n${body}`
}

// edit_file（t-7）自己的 diff：只改 auth.go 的 Login 错误分支（与 t-7 的 old_string → new_string 一致）。
// 每个编辑/写文件工具展示它自己独立的变更，不与其他工具共享。
const EDIT_DIFF = [
  '--- auth.go',
  '+++ auth.go',
  '@@ -22,9 +22,14 @@',
  ' func Login(w http.ResponseWriter, r *http.Request) {',
  ' \ttok, err := Parse(r)',
  ' \tif err != nil {',
  '+\t\tif errors.Is(err, jwt.ErrTokenExpired) {',
  '+\t\t\tw.Header().Set("X-Auth-Error", "token_expired")',
  '+\t\t\tw.WriteHeader(401)',
  '+\t\t\treturn',
  '+\t\t}',
  ' \t\tw.WriteHeader(500)',
  ' \t\treturn',
  ' \t}',
  ' \t_ = tok',
  ' \tw.WriteHeader(200)',
  ' }',
].join('\n')

// MOCK_STATIC_PARTS 静态分区（系统提示词/技能/工具/MCP/其他）的组装字节估算：
// 口径同真 bridge —— 静态块每轮不变（固定展示），不随会话内容缩放。数值按 mock 自身
// 的演示量级（单轮 Input 200~1600）等比缩小，但保证 静态合计 < 最小锚点（否则面板会
// 进入「锚点过期」态，百分比合计 >100%，演示与 e2e 都会看到假告警）。
const MOCK_STATIC_PARTS: [string, number][] = [
  ['tools', 96], ['system_prompt', 58], ['skills', 16], ['other', 4], ['mcp', 14],
]

// ?hubFixture=attach 用的小图（8×8 PNG，橙色底 + 深色对角）：真实 data URL，
// 灯箱/复制/回显都走同一条路径，不是占位字符串。
const MOCK_ATTACH_PNG = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAYAAADED76LAAAALklEQVR42mPQ0DH5f7MqDSsGyTHAGNgkQTQDugA6mwFdF7ppxCvAawVeRxLyJgDMMZrx26+tKgAAAABJRU5ErkJggg=='

// 场景演示群（grp_demo）的固定 id：种子消息、内联 need、Project 会话/run 必须互相对得上
// —— 前端按 group_id 认领 need、按 (session, run) 认领待办快照、按 task_id 认领任务卡。
// 只在这里定义一次，改一处就得全链路一起改（否则卡「静默不出」）。
const DEMO_GROUP = 'grp_demo'
const DEMO_SESSION = 's_demo_project'
const DEMO_WORKSPACE = '/mock/workspace'
const DEMO_RUN_ROOT = 'run_demo_root'
const DEMO_RUN_SUB = 'run_demo_sub'

type MockGroupMessage = {
  seq: number
  id: string
  kind: string
  sender: { kind: string; agent_id?: string }
  text: string
  visibility?: 'owner' | 'group'
  created_at: string
  refs?: Record<string, unknown>
  round_id?: string
  context?: { trigger_seqs?: number[]; senders?: Array<{ agent_id?: string; name?: string }> }
  /** 人类消息的附件（图片 / 文件引用）：与真 bridge 同形，原样回显给前端。 */
  attachments?: Record<string, unknown>[]
}

class MockTransport implements Transport {
  // 多订阅者（V2 P2-PROTOCOL-08）：onEvent 可注册多个回调，off 只移除自己的；
  // 单 cb 会被后注册覆盖、off 误伤所有订阅者（session_pin 一次性回调 + 长期订阅并存时丢事件）。
  private cbs = new Set<Emit>()
  private timers: ReturnType<typeof setTimeout>[] = []
  private persona = 'code'
  private model = 'deepseek-v4-flash-vision-exp'
  private mockProvider = 'deepseek' // Provider 设置热切换（mock：仅记录）
  private ws = '/mock/workspace' // 事件/响应回填 workspace：浏览器 mock 也走 store 事件门禁
  private sid = 'mock-1' // 当前活跃会话 id（事件流 session_id 缺省值）
  private states = new Map<string, MockRunState>() // 每会话运行态（多 session 并行，独立推进）
  // 每会话「当前上下文占用」锚点 = 最近一次 llm_end 的 Input（真 bridge = reducer.CtxAnchor）：
  // context_breakdown 据此结算分区的消息残差，保证 mock 下面板百分比与 ctx 环同源。
  // ctxEstimated 标记锚点口径（compress_end 的字符估算 → true，llm_end 真实 usage → false）。
  private ctxTokens = new Map<string, number>()
  private ctxEstimated = new Map<string, boolean>()
  private sessions = new Map<string, MockSess[]>() // workspace path → 该项目的会话列表
  // Hub（Agent Hub P1）：两个演示智能体 + 各自 DM 历史，供浏览器里验 rail/DM/流式。
  // 与真 bridge 同形：seq 单调、hub_message 带 message、command_response 带 data。
  private hubAgents: Record<string, unknown>[] = [
    // 严格对齐 demo：头像色只由 12 色 role palette 决定（Researcher→blue、Writer→violet）。
    // accent 只喂侧栏环/未读/状态点，故意保留与职责色不同的值，防止头像又偷偷读回 accent。
    { id: 'ag_mockres1', name: 'Researcher', accent: '#7bc199', avatar: { kind: 'emoji', value: '🟢' },
      role: '竞品研究员', description: '负责竞品价格、功能与公开情报；产出对比表与结论。',
      provider: 'deepseek', model: 'deepseek-v4-flash', persona: 'hub', version: 1 },
    { id: 'ag_mockwri2', name: 'Writer', accent: '#9daed2', avatar: { kind: 'emoji', value: '🔵' },
      role: '写作', description: '把研究结论整理成可发布的文字，保持克制、可核查。',
      provider: 'deepseek', model: 'deepseek-v4-pro', persona: 'hub', version: 1 },
  ]
  private hubMessages = new Map<string, { seq: number; sender: { kind: string; agent_id?: string }; text: string; created_at: string; attachments?: Record<string, unknown>[] }[]>()
  private hubCursor = new Map<string, number>()
  private hubSeq = new Map<string, number>()
  private hubVersions = new Map<string, { version: number; saved_at: string; profile: Record<string, unknown> }[]>()
  private hubMemory = new Map<string, Map<string, string>>()
  // P3b-07：群组 fixtures（左栏 progress / 历史 / @ 选择器 / 自动对话条 / 任务卡）。
  // 与真 bridge 同形：progress 从落盘日志算，hub_message 先 emit 再 respond。
  private hubGroups: Record<string, unknown>[] = [
    {
      id: 'grp_mock1', name: '竞品研究', owner_agent_id: 'ag_mockres1',
      members: [
        { agent_id: 'ag_mockres1', role: 'owner' },
        { agent_id: 'ag_mockwri2', role: 'member' },
      ],
      policy: {
        mode: 'ask', max_handoff_depth: 3,
        max_mentions_per_message: 3, daily_budget_usd: 5,
      },
      created_at: new Date(Date.now() - 7 * 86_400_000).toISOString(),
      updated_at: new Date(Date.now() - 86_400_000).toISOString(),
    },
    {
      // 场景演示群：默认 mock 页打开就能逐条看到本轮六项能力（隔离 / 审批·Ask·ToDo
      // 内联 / 多气泡 / 结果回推 / 合并发送）。**必须追加在末尾**：既有回归脚本靠
      // 「群组页签第一行」选 grp_mock1（竞品研究），它的 id/顺序/内容一个字节都不能动。
      id: DEMO_GROUP, name: '场景演示 · 六项能力', owner_agent_id: 'ag_mockres1',
      members: [
        { agent_id: 'ag_mockres1', role: 'owner' },
        { agent_id: 'ag_mockwri2', role: 'member' },
      ],
      policy: {
        mode: 'ask', max_handoff_depth: 3,
        max_mentions_per_message: 3, daily_budget_usd: 5,
      },
      created_at: new Date(Date.now() - 2 * 86_400_000).toISOString(),
      updated_at: new Date(Date.now() - 3_600_000).toISOString(),
    },
  ]
  private hubGroupMessages = new Map<string, MockGroupMessage[]>()
  private hubGroupSeq = new Map<string, number>()
  private hubGroupRead = new Map<string, number>()
  private hubGroupConversations = new Map<string, Record<string, unknown>>()
  // P6-10：每群的投递账本（与 Go 的 ConversationController.deliveries 同义）。
  // 放在这里而不是塞进 hubGroupConversations：真 bridge 的账本活在 controller 上，
  // 每次 emit 的 ConversationView 都带一份快照 —— mock 照这个形状来，状态条才有
  // 「已入队/已回复/未回复/失败」可看（以前 mock 从不产生 deliveries）。
  private hubGroupDeliveries = new Map<string, Record<string, unknown>[]>()
  private hubGroupTasks = new Map<string, Record<string, unknown>>()
  private hubGroupAssigns = new Map<string, Record<string, unknown>>() // client_msg_id → 响应（幂等）
  private hubGroupTaskNo = 0
  // hub_group_create 的自增号（grp_mock_1、grp_mock_2…）：与 fixtures 的 grp_mock1/grp_demo 区分开。
  private hubGroupCreateNo = 0
  // hub_agent_create 的自增号：id 必须唯一（见该分支注释）。
  private hubAgentCreateNo = 0
  // 每群脚本代际：hub_conversation_stop 换代后，未到点的任务卡/流式回调全部作废（N9）。
  private hubGroupGen = new Map<string, number>()

  /** 浏览器回归/截图用的场景开关（?hubFixture=cards|needs|tasks）；默认 mock 保持原样。 */
  private hubFixture(): string {
    if (typeof window === 'undefined') return ''
    return new URLSearchParams(window.location.search).get('hubFixture') ?? ''
  }

  // —— ?hubFixture=needs|tasks：Needs / 任务板的可视回归数据 ——
  //
  // 真实 bridge 的 hub_need_list / hub_task_list 由账本产生；mock 里这两条命令以前都走
  // `default: respond({})`，于是 Needs 面板恒空、任务板只有 1 条完成态 ——「审批/提问/失败/
  // 交接」四类卡片与「排队/失败/中断」三种任务态在浏览器里从来没被画过（HUB-FIXTURE-01）。
  // 只在 fixture 打开时注入，日常演示的 mock 群聊不变。
  private hubFixtureNeedList: Record<string, unknown>[] | null = null
  private hubFixtureTaskList: Record<string, unknown>[] | null = null

  private hubFixtureNeeds(): Record<string, unknown>[] {
    if (!this.hubFixtureNeedList) {
      const now = Date.now()
      const at = (ms: number): string => new Date(now - ms).toISOString()
      this.hubFixtureNeedList = [
        {
          id: 'need_mock_approval', kind: 'approval', status: 'pending', agent_id: 'ag_mockres1',
          group_id: 'grp_mock1', origin_agent_id: 'ag_mockres1', origin_agent_name: 'Researcher',
          origin_kind: 'group', target_kind: 'workspace', target_workspace: '/mock/workspace',
          target_session_id: 's_mock_project', run_name: 'Researcher-sub', depth: 1,
          task_id: 'task_mock1', session_id: 's_mock_project', anchor: 'call_mock_write_1',
          title: '写文件前确认：把价格表落到 reports/pricing.md',
          body: '工具 write_file 需要一次审批：\nreports/pricing.md（新建，约 1.2KB）',
          created_at: at(90_000),
        },
        {
          id: 'need_mock_question', kind: 'question', status: 'pending', agent_id: 'ag_mockres1',
          group_id: 'grp_mock1', origin_agent_id: 'ag_mockres1', origin_agent_name: 'Researcher',
          origin_kind: 'group', target_kind: 'workspace', target_workspace: '/mock/workspace',
          target_session_id: 's_mock_project', run_name: 'Researcher-sub', depth: 1,
          session_id: 's_mock_project', anchor: 'ask_mock_1',
          title: '整理简报前有两个问题',
          body: JSON.stringify([
            { id: 'q1', question: 'C 家没有公开单价，要不要写「未公开」而不是估算价？' },
            { id: 'q2', question: '简报用中文，还是中英对照？' },
          ]),
          created_at: at(600_000),
        },
        {
          id: 'need_mock_failure', kind: 'failure', status: 'pending', agent_id: 'ag_mockres1',
          group_id: 'grp_mock1', origin_agent_id: 'ag_mockres1', origin_agent_name: 'Researcher',
          origin_kind: 'group', target_kind: 'workspace', target_workspace: '/mock/workspace',
          task_id: 'task_mock_failed',
          title: '抓取 C 家定价页失败',
          body: 'HTTP 403（robot 校验）：https://c-pricing.example.com 需要人工确认是否继续重试。',
          created_at: at(1_500_000),
        },
        {
          id: 'need_mock_handoff', kind: 'handoff', status: 'pending', agent_id: 'ag_mockwri2',
          group_id: 'grp_mock1', origin_agent_id: 'ag_mockwri2', origin_agent_name: 'Writer',
          origin_kind: 'group', target_kind: 'agent', target_workspace: '/mock/workspace',
          session_id: 'hub.ag_mockwri2.g.grp_mock1',
          title: '对比表交接给我润色',
          body: 'Researcher 已给出三家单价与功能列；请确认接收后由 Writer 出两页简报。',
          created_at: at(2_400_000),
        },
      ]
    }
    return this.hubFixtureNeedList
  }

  private hubFixtureTasks(): Record<string, unknown>[] {
    if (!this.hubFixtureTaskList) {
      const now = Date.now()
      const at = (ms: number): string => new Date(now - ms).toISOString()
      const base = { origin: { kind: 'human', group_id: 'grp_mock1' } }
      this.hubFixtureTaskList = [
        {
          ...base, id: 'task_mock_queued', root_task_id: 'task_mock_queued',
          title: '补一版中英对照摘要',
          instruction: '把上一版简报翻成英文，价格与专有名词保留中文原名。',
          status: 'queued', attempt: 1,
          target: { kind: 'agent', agent_id: 'ag_mockwri2', group_id: 'grp_mock1', session_id: 'hub.ag_mockwri2.g.grp_mock1' },
          created_at: at(120_000), updated_at: at(120_000),
        },
        {
          ...base, id: 'task_mock_failed', root_task_id: 'task_mock_failed',
          title: '抓取 C 家定价页',
          instruction: '拉取 https://c-pricing.example.com 的公开单价并整理成表格。',
          status: 'failed', attempt: 2,
          error: '工具 bash 超时（30s）：curl 无响应；已重试 1 次',
          target: { kind: 'agent', agent_id: 'ag_mockres1', group_id: 'grp_mock1', session_id: 'hub.ag_mockres1.g.grp_mock1' },
          result: { summary: '' },
          created_at: at(1_500_000), updated_at: at(1_400_000),
        },
        {
          ...base, id: 'task_mock_interrupted', root_task_id: 'task_mock_interrupted',
          title: '把三家功能列补全',
          instruction: '按官方文档补全功能对比列（SSO / 审计日志 / 数据驻留）。',
          status: 'interrupted', attempt: 1,
          error: '人类停止了自动对话，任务已中断',
          target: { kind: 'agent', agent_id: 'ag_mockres1', group_id: 'grp_mock1', session_id: 'hub.ag_mockres1.g.grp_mock1' },
          created_at: at(7_200_000), updated_at: at(7_000_000),
        },
      ]
    }
    return this.hubFixtureTaskList
  }

  private hubLog(agentID: string): { seq: number; sender: { kind: string; agent_id?: string }; text: string; created_at: string; attachments?: Record<string, unknown>[]; refs?: Record<string, string> }[] {
    let list = this.hubMessages.get(agentID)
    if (!list) {
      list = [
        { seq: 1, sender: { kind: 'human' }, text: '先列一下三家竞品的价格。', created_at: new Date(Date.now() - 86_400_000).toISOString() },
        { seq: 2, sender: { kind: 'agent', agent_id: agentID }, text: '三家公开价：A $49/席、B $39/席（年付 $32）、C 未公开。\n\n需要我补功能对比吗？', created_at: new Date(Date.now() - 86_000_000).toISOString() },
      ]
      // ?hubFixture=attach：一条带真实附件的历史人类消息（刷新/历史渲染的回归用）。
      if (this.hubFixture() === 'attach') {
        list.push({
          seq: 3, sender: { kind: 'human' }, text: '这是当时的截图，另外价格表在 @/mock/workspace/pricing-v3.md',
          created_at: new Date(Date.now() - 85_000_000).toISOString(),
          attachments: [
            { kind: 'image', name: 'pricing-shot.png', mime_type: 'image/png', bytes: MOCK_ATTACH_PNG.length, data_url: MOCK_ATTACH_PNG },
            { kind: 'file', name: 'pricing-v3.md', path: '/mock/workspace/pricing-v3.md', bytes: 2140 },
          ],
        })
      }
      // 场景演示①隔离：每个 DM 末尾各有一条**只有自己看得到**的标记文本（两个智能体
      // 内容不同），与群里的「这句话只在本群」对照 —— 群/私聊是两份上下文。
      // seq 按当前长度顺延：?hubFixture=attach 已经占了 3，这里不能写死。
      //
      // 时间戳必须让 Researcher **恒新于** Writer：两个 DM 是分别懒初始化的，各自取
      // Date.now() 跨毫秒就会翻转侧栏顺序（DM 列表按 last_at 倒序），「第一行是谁」
      // 变成运气（实测约 16% 的跑法里 Writer 在前）。Writer 再减 60s —— 远大于两次
      // 初始化之间的抖动，顺序因此是确定的。
      const dmOnlyAt = new Date(Date.now() - 84_000_000 - (agentID === 'ag_mockwri2' ? 60_000 : 0)).toISOString()
      list.push({
        seq: (list[list.length - 1]?.seq ?? 0) + 1,
        sender: { kind: 'agent', agent_id: agentID },
        text: agentID === 'ag_mockwri2'
          ? 'DM-ONLY-WR：这句只出现在 Writer 的私聊里。群里那句「只在本群」不会流到这里，Researcher 的私聊也看不到它。'
          : 'DM-ONLY-RE：这句只出现在 Researcher 的私聊里。群里那句「只在本群」不会流到这里，Writer 的私聊也看不到它。',
        created_at: dmOnlyAt,
      })
      this.hubMessages.set(agentID, list)
      this.hubCursor.set(agentID, list[list.length - 1]?.seq ?? 2)
      this.hubSeq.set(agentID, list[list.length - 1]?.seq ?? 2)
    }
    return list
  }

  // —— P3b-07 群组 fixtures ——

  private hubGroup(gid: string): Record<string, unknown> | undefined {
    return this.hubGroups.find((g) => g.id === gid)
  }

  private hubGroupMemberIDs(gid: string): string[] {
    const g = this.hubGroup(gid)
    const members = (g?.members as Array<{ agent_id?: string }> | undefined) ?? []
    return members.map((m) => String(m.agent_id ?? '')).filter(Boolean)
  }

  private hubGroupLog(gid: string): MockGroupMessage[] {
    let list = this.hubGroupMessages.get(gid)
    if (!list) {
      // 场景演示群自带一条覆盖六项能力的时间线（见 hubDemoGroupSeed）；其余群沿用
      // 原来的「竞品研究」种子，一个字节都不动。
      if (gid === DEMO_GROUP) return this.hubDemoGroupSeed(gid)
      const now = Date.now()
      const at = (ms: number): string => new Date(now - ms).toISOString()
      // 截图 harness 专用 fixture：?hubFixture=cards 时才追加 handoff / approval
      // 两种真实 kind，默认 mock 群聊保持原样，避免把验收卡混进日常演示。
      const cardsFixture = this.hubFixture() === 'cards'
      list = [
        {
          seq: 1, id: 'gm_mock1', kind: 'text', sender: { kind: 'human' },
          text: '@Researcher 把三家价格表整理成一页；@Writer 帮忙润色。', created_at: at(3 * 3_600_000),
        },
        {
          seq: 2, id: 'gm_mock2', kind: 'routing_receipt', sender: { kind: 'system' },
          text: 'targets=ag_mockres1,ag_mockwri2', created_at: at(3 * 3_600_000 - 1000),
        },
        {
          seq: 3, id: 'gm_mock3', kind: 'text', sender: { kind: 'agent', agent_id: 'ag_mockres1' },
          text: `价格对比先给你，**C 家没有公开单价**：

| 方案 | 月付 | 年付 | 备注 |
|---|---|---|---|
| A | $49/席 | $490/席 | 含 SSO |
| B | $39/席 | $32/席 | 年付折算 |
| C | 未公开 | 未公开 | 需销售询价 |

结论：A 适合 20 人以上，B 适合小团队；C 先不进短名单。

- 抓取时间：今天 09:40
- 口径：公开定价页，不含税`, round_id: 'rnd_mock1',
          context: { trigger_seqs: [1], senders: [{ agent_id: 'ag_mockres1', name: 'Researcher' }] },
          created_at: at(2 * 3_600_000),
        },
        {
          seq: 4, id: 'gm_mock4', kind: 'text', sender: { kind: 'agent', agent_id: 'ag_mockwri2' },
          text: `## 两页简报已出

结论放在开头：**A 与 B 的差价在 10 人团队约为每月 $100**；C 缺少公开报价，建议放到第二轮询价。

> 风险：B 的年付折扣绑定 12 个月，提前解约不退款。

@Researcher 风险那节你再一眼；我补了一张成本曲线。`, round_id: 'rnd_mock1',
          // fixture：真实 bridge 由 finishHubRound 从游标窗口写 TurnContext（B6）。
          context: {
            trigger_seqs: [1, 3],
            senders: [{ agent_id: 'ag_mockres1', name: 'Researcher' }, { agent_id: 'ag_mockwri2', name: 'Writer' }],
          },
          created_at: at(90 * 60_000),
        },
        {
          seq: 5, id: 'gm_mock5', kind: 'task_result', sender: { kind: 'agent', agent_id: 'ag_mockwri2' },
          text: '已生成两页简报，含价格对比、结论与风险；附 Markdown、CSV 和成本曲线。', created_at: at(45 * 60_000),
          context: {
            trigger_seqs: [1, 3],
            senders: [{ agent_id: 'ag_mockres1', name: 'Researcher' }, { agent_id: 'ag_mockwri2', name: 'Writer' }],
          },
          refs: {
            task_id: 'task_mock1', status: 'completed', agent_id: 'ag_mockwri2', target_agent_id: 'ag_mockwri2',
            // fixture：B5 的 origin 快照（真实 bridge 写卡时也落这三个字段）。
            origin_kind: 'human',
            title: '把三家价格表写成两页简报', duration_ms: 18_400,
            usage: { input: 12_000, output: 3_000, cost_priced: true, cost_usd: 0.03 },
            artifacts: [
              { name: 'pricing-v3.md', path: 'out/pricing-v3.md', kind: 'created', size: 2140, lines: 64 },
              { name: 'pricing-v3.csv', path: 'out/pricing-v3.csv', kind: 'created', size: 812, lines: 12 },
              { name: 'cost-curve.png', path: 'out/assets/cost-curve.png', kind: 'created', size: 184320 },
            ],
            error: '',
          },
        },
        {
          seq: 6, id: 'gm_mock6', kind: 'text', sender: { kind: 'system' },
          text: '群策略：自动对话遇到预算/权限阻断会停下等人类，也可随时手动停止。',
          created_at: at(40 * 60_000),
        },
        {
          seq: 7, id: 'gm_mock7', kind: 'text', sender: { kind: 'human' }, visibility: 'owner',
          text: '把 C 的询价邮件单独发我，不要贴到群里。',
          created_at: at(30 * 60_000),
        },
      ]
      if (this.hubFixture() === 'attach') {
        list.push({
          seq: 8, id: 'gm_mock8', kind: 'text', sender: { kind: 'human' },
          text: '群里也放一张：成本曲线截屏。',
          created_at: at(20 * 60_000),
          attachments: [
            { kind: 'image', name: 'cost-shot.png', mime_type: 'image/png', bytes: MOCK_ATTACH_PNG.length, data_url: MOCK_ATTACH_PNG },
            { kind: 'file', name: 'pricing-v3.csv', path: '/mock/workspace/pricing-v3.csv', bytes: 812 },
          ],
        })
      }
      if (cardsFixture) {
        list.push(
          {
            seq: 8, id: 'gm_mock8', kind: 'handoff', sender: { kind: 'agent', agent_id: 'ag_mockres1' },
            text: '把成本曲线复核交接给 Writer；完整指令在 Needs you。',
            // 与 desktop/bridge/hub_handoff.go 同形：卡面归属取这两个 refs，不按 sender 猜。
            refs: { status: 'pending_ack', from_agent_id: 'ag_mockres1', to_agent_id: 'ag_mockwri2' },
            created_at: at(20 * 60_000),
          },
          {
            seq: 9, id: 'gm_mock9', kind: 'approval_stub', sender: { kind: 'agent', agent_id: 'ag_mockwri2' },
            text: '发布两页简报前需要你确认预算',
            // 不造 refs.agent_id：mock 的审批就是 agent sender，走 UI 的 sender 回退分支。
            created_at: at(10 * 60_000),
          },
        )
      }
      const attachFixture = this.hubFixture() === 'attach'
      this.hubGroupMessages.set(gid, list)
      this.hubGroupSeq.set(gid, cardsFixture ? 9 : attachFixture ? 8 : 7)
      // 最后两张卡未读：左栏演示「未读点 + 任务完成结论」；fixture 下未读的是两张验收卡。
      this.hubGroupRead.set(gid, cardsFixture ? 7 : 5)
      this.hubGroupConversations.set(gid, this.mockConversation(gid, 'running', { turns: 2, depth: 1, queue: 0 }))
      // 预置账本条目：历史任务卡的「派发者」只能从 origin 来（B5），没有它卡片只显示执行者。
      this.hubGroupTasks.set('task_mock1', {
        id: 'task_mock1', root_task_id: 'task_mock1', title: '把三家价格表写成两页简报',
        instruction: '把三家价格表写成两页简报', status: 'completed', attempt: 1,
        origin: { kind: 'human', group_id: gid },
        target: { kind: 'agent', agent_id: 'ag_mockwri2', group_id: gid, session_id: `hub.ag_mockwri2.g.${gid}` },
        result: { summary: '已生成两页简报，含价格对比、结论与风险；附 Markdown、CSV 和成本曲线。', finish_reason: 'stop' },
        created_at: at(3 * 3_600_000), updated_at: at(45 * 60_000),
      })
    }
    return list
  }

  // —— 场景演示群（grp_demo）的种子：一条消息对应一项能力 ——
  //
  // 默认 mock 页（http://localhost:5180/）打开这个群，不切任何 fixture 就能逐条点一遍
  // 本轮实现的东西：
  //   ① 隔离        seq2 人类群消息 + 各 DM 末尾的 DM-ONLY-* 标记（群内容不进私聊）
  //   ② 内联卡      hubDemoNeeds() 的审批/Ask 两条 pending + task_demo_todo 的待办快照
  //   ③ 多气泡      seq3/4 同一智能体连续两条（同一 round_id，前端收进同一轮）
  //   ④ 结果回推    seq6 任务卡（target=workspace）→ seq7 执行者接着总结（AgentEnd 回推）
  //   ⑤ 合并发送    seq5 人类消息同一批里带 /compact 正文 + 图片 + 文件引用
  //   ⑥ 长 Markdown + visual-ui  seq8 表格/清单 20 余行 + ```html 围栏小卡片
  //
  // 只写一次（按 gid 缓存）：之后发消息走 hubGroupSeq 顺延，与其它群同一套游标语义。
  private hubDemoGroupSeed(gid: string): MockGroupMessage[] {
    const now = Date.now()
    const at = (ms: number): string => new Date(now - ms).toISOString()
    const researcher = { kind: 'agent', agent_id: 'ag_mockres1' }
    const writer = { kind: 'agent', agent_id: 'ag_mockwri2' }
    const longMarkdown = [
      '长消息演示：一页对比表 + 清单 + 一个 visual-ui 卡片（下面表格与清单 20 余行，用来看限高）。',
      '',
      '## 一页看完：三家价格与交付风险',
      '',
      '| 方案 | 月付 | 年付 | SSO | 审计日志 | 数据驻留 | 结论 |',
      '|---|---|---|---|---|---|---|',
      '| A | $49/席 | $490/席 | ✓ | ✓ | 可选（+$4） | 20 人以上合适 |',
      '| B | $39/席 | $32/席（折算） | ✓ | 部分 | 仅 EU | 小团队首选 |',
      '| C | 未公开 | 未公开 | ? | ? | ? | 先询价 |',
      '',
      '清单（本轮六件事）：',
      '',
      '- [x] 固定口径：只认公开定价页，估算值单独标注',
      '- [x] 抓取三家定价页并去重（今天 09:40）',
      '- [x] C 的「未公开」照写，不用估算价填空',
      '- [x] 统一含税口径（A 含税、B 不含、C 未知）',
      '- [x] 对比表落成 reports/pricing-v3.md',
      '- [ ] 第二轮：C 的销售询价与数据驻留确认',
      '',
      '风险：',
      '',
      '1. B 的年付折扣绑定 12 个月，提前解约不退款。',
      '2. A 的数据驻留是付费项，报价单里不含。',
      '3. C 的审计日志要签 NDA 后才能确认。',
      '',
      '```html',
      '<div style="font:14px/1.5 -apple-system,system-ui,sans-serif;padding:14px 16px;border:1px solid #e3ddd2;border-radius:12px;background:#fbf8f2;color:#2c2a26">',
      '  <div style="font-size:11px;letter-spacing:.08em;text-transform:uppercase;color:#8a8377">KPI · 本轮</div>',
      '  <div style="display:flex;gap:18px;margin-top:8px">',
      '    <div><div style="font-size:22px;font-weight:600">3</div><div style="font-size:11px;color:#8a8377">家在跑</div></div>',
      '    <div><div style="font-size:22px;font-weight:600">$100</div><div style="font-size:11px;color:#8a8377">A/B 月差</div></div>',
      '    <div><div style="font-size:22px;font-weight:600">1</div><div style="font-size:11px;color:#8a8377">待询价</div></div>',
      '  </div>',
      '  <div style="display:flex;align-items:center;gap:6px;margin-top:12px;font-size:11px;color:#6f6a61">',
      '    <span style="padding:3px 7px;border:1px solid #d9d2c5;border-radius:999px">抓取</span>',
      '    <span>→</span>',
      '    <span style="padding:3px 7px;border:1px solid #d9d2c5;border-radius:999px">对表</span>',
      '    <span>→</span>',
      '    <span style="padding:3px 7px;border:1px solid #d9d2c5;border-radius:999px">出简报</span>',
      '  </div>',
      '</div>',
      '```',
    ].join('\n')
    const list: MockGroupMessage[] = [
      {
        seq: 1, id: 'gm_demo_guide', kind: 'text', sender: { kind: 'system' },
        text: '场景演示 · ①隔离（本群内容不进私聊）②审批/Ask/ToDo 内联卡（右栏与群内都可处理）'
          + '③多气泡（同一智能体连续两条）④结果回推（Project 任务卡 → 执行者接着总结）'
          + '⑤合并发送（/compact + 正文 + 文件 + 图片同一批）',
        created_at: at(6 * 3_600_000),
      },
      {
        seq: 2, id: 'gm_demo_isolated', kind: 'text', sender: { kind: 'human' },
        text: '这句话只在本群，不要带去私聊。',
        created_at: at(5 * 3_600_000),
      },
      // ③ 多气泡：同一轮里同一智能体两条（round_id 相同 → 前端收进同一个 round stack）。
      {
        seq: 3, id: 'gm_demo_bubble1', kind: 'text', sender: researcher,
        text: '第一段（同一轮的第一条气泡）：先把口径固定下来 —— 只认公开定价页，估算值单独标注。',
        round_id: 'rnd_demo1',
        context: { trigger_seqs: [2], senders: [{ agent_id: 'ag_mockres1', name: 'Researcher' }] },
        created_at: at(4 * 3_600_000),
      },
      {
        seq: 4, id: 'gm_demo_bubble2', kind: 'text', sender: researcher,
        text: '第二段（同一轮的第二条气泡）：工具调用之后继续说话，仍然是一条独立气泡 —— 两段不能被拼成一条。',
        round_id: 'rnd_demo1',
        context: { trigger_seqs: [2], senders: [{ agent_id: 'ag_mockres1', name: 'Researcher' }] },
        created_at: at(4 * 3_600_000 - 8_000),
      },
      // ⑤ 合并发送：同一批里 /compact + 正文 + 文件 + 图片（人类消息的 attachments 原样回显）。
      {
        seq: 5, id: 'gm_demo_batch', kind: 'text', sender: { kind: 'human' },
        text: '同一批：/compact + 正文 + 文件 + 图片。正文照旧进群上下文，图片给视觉模型，文件只做 @ 引用。',
        attachments: [
          { kind: 'image', name: 'pricing-board.png', mime_type: 'image/png', bytes: MOCK_ATTACH_PNG.length, data_url: MOCK_ATTACH_PNG },
          { kind: 'file', name: 'pricing-v3.md', path: '/mock/workspace/pricing-v3.md', bytes: 2140 },
        ],
        created_at: at(3 * 3_600_000),
      },
      // ④ 结果回推：Project 任务卡（target=workspace，无执行智能体）+ 紧接着的执行者总结。
      {
        seq: 6, id: 'gm_demo_result', kind: 'task_result', sender: writer,
        text: '〔Project /mock/workspace / s_demo_project〕\n价格表已更新到 reports/pricing-v3.md：A/B 统一含税口径，C 保留「未公开」。',
        context: { trigger_seqs: [5], senders: [{ agent_id: 'ag_mockwri2', name: 'Writer' }] },
        refs: {
          task_id: 'task_demo_result', status: 'completed',
          target_kind: 'workspace', target_workspace: DEMO_WORKSPACE, target_session_id: DEMO_SESSION,
          origin_kind: 'human', title: '把价格表更新到 Project 工作区', duration_ms: 42_000,
          usage: { input: 18_000, output: 4_200, cost_priced: true, cost_usd: 0.04 },
          artifacts: [
            { name: 'pricing-v3.md', path: 'out/pricing-v3.md', kind: 'created', size: 2140, lines: 64 },
            { name: 'pricing-v3.csv', path: 'out/pricing-v3.csv', kind: 'created', size: 812, lines: 12 },
          ],
          error: '',
        },
        created_at: at(2 * 3_600_000),
      },
      {
        seq: 7, id: 'gm_demo_handback', kind: 'text', sender: writer,
        text: '收到 Project 结果，我来总结：A/B 的差价按 10 人团队折算约每月 $100，C 的询价留到第二轮。',
        // 指向上面那张卡（seq6）：上下文行据此画「回应 #6」，也是 AgentEnd 回推的形状。
        // senders 必须 ≥2：TurnContextLine 在 <2 人时整行不渲染（「回应 #6」会消失）。
        // Writer 是本条作者，Researcher 是这轮里产出对比表的人 —— 两人都在这次回推的上下文里。
        context: {
          trigger_seqs: [6],
          senders: [{ agent_id: 'ag_mockwri2', name: 'Writer' }, { agent_id: 'ag_mockres1', name: 'Researcher' }],
        },
        created_at: at(2 * 3_600_000 - 12_000),
      },
      // ⑥ 长 Markdown（限高）+ ```html 围栏（visual-ui 卡片，无外链资源）。
      {
        seq: 8, id: 'gm_demo_markdown', kind: 'text', sender: researcher,
        text: longMarkdown,
        round_id: 'rnd_demo2',
        context: { trigger_seqs: [5], senders: [{ agent_id: 'ag_mockres1', name: 'Researcher' }] },
        created_at: at(30 * 60_000),
      },
    ]
    this.hubGroupMessages.set(gid, list)
    this.hubGroupSeq.set(gid, list[list.length - 1]?.seq ?? 0)
    // 最后两条（Writer 总结 + 长 Markdown）留作未读：左栏有未读点，点进来就消。
    this.hubGroupRead.set(gid, 6)
    this.hubGroupConversations.set(gid, this.mockConversation(gid, 'running', { turns: 2, depth: 1, queue: 0 }))
    // 账本预置：结果卡（产物预览要查得到任务）与待办卡（target=workspace 才出内联待办）。
    this.hubGroupTasks.set('task_demo_result', {
      id: 'task_demo_result', root_task_id: 'task_demo_result',
      title: '把价格表更新到 Project 工作区',
      instruction: '把 reports/pricing-v3.md 更新到 Project 工作区并回推群聊。',
      status: 'completed', attempt: 1,
      origin: { kind: 'human', group_id: gid },
      target: { kind: 'workspace', workspace: DEMO_WORKSPACE, session_id: DEMO_SESSION },
      // usage / artifacts 必须在 **result 里**：任务详情（HubInspector「任务」页签）与
      // Markdown 导出读的是 task.result?.usage / task.result?.artifacts，挂在 task 顶层
      // 等于没写（成本显示「成本未知」、产物列表空）。与结果卡 refs 的同一份值对齐。
      result: {
        summary: '价格表已更新到 reports/pricing-v3.md：A/B 统一含税口径，C 保留「未公开」。',
        finish_reason: 'stop',
        usage: { input: 18_000, output: 4_200, cost_priced: true, cost_usd: 0.04 },
        artifacts: [
          { name: 'pricing-v3.md', path: 'out/pricing-v3.md', kind: 'created', size: 2140, lines: 64 },
          { name: 'pricing-v3.csv', path: 'out/pricing-v3.csv', kind: 'created', size: 812, lines: 12 },
        ],
      },
      created_at: at(2 * 3_600_000), updated_at: at(2 * 3_600_000 - 42_000),
    })
    this.hubGroupTasks.set('task_demo_todo', {
      id: 'task_demo_todo', root_task_id: 'task_demo_todo',
      title: '把三家对比表整理成两页简报',
      instruction: '在 Project 会话里核对价格、落成 reports/pricing-v3.md，然后回推群聊。',
      status: 'running', attempt: 1,
      origin: { kind: 'group', group_id: gid, agent_id: 'ag_mockres1', agent_name: 'Researcher' },
      target: { kind: 'workspace', workspace: DEMO_WORKSPACE, session_id: DEMO_SESSION },
      dispatch: { run_id: DEMO_RUN_ROOT },
      created_at: at(12 * 60_000), updated_at: at(60_000),
    })
    return list
  }

  // —— 场景演示群的内联卡（审批 / Ask / ToDo）——
  //
  // 真 bridge 的 hub_need_list 由账本产生；mock 以前默认恒空，于是「默认页」看不到
  // 内联卡（只能靠 ?hubFixture=needs）。这里给 grp_demo 造两条 pending，形状与
  // hubFixtureNeeds 完全一致（group_id/target_workspace/run_name 都写全）。
  //
  // 只在**浏览器演示页**返回：?hubFixture=needs 仍走原 fixture（75 项断言不变），
  // node 侧 harness（没有 window，也没有「页」可看）保持旧口径 —— 内联卡是给人看的
  // 演示数据，不该把 store 单测里「默认 Needs 为空」的断言拖红。
  private hubDemoNeedList: Record<string, unknown>[] | null = null

  private hubDemoNeeds(): Record<string, unknown>[] {
    if (typeof window === 'undefined') return []
    if (this.hubFixture() === 'needs') return []
    if (!this.hubDemoNeedList) {
      const now = Date.now()
      const at = (ms: number): string => new Date(now - ms).toISOString()
      this.hubDemoNeedList = [
        {
          id: 'need_demo_approval', kind: 'approval', status: 'pending', agent_id: 'ag_mockres1',
          group_id: DEMO_GROUP, origin_agent_id: 'ag_mockres1', origin_agent_name: 'Researcher',
          origin_kind: 'group', target_kind: 'workspace', target_workspace: DEMO_WORKSPACE,
          target_session_id: DEMO_SESSION, run_name: 'Researcher-sub', depth: 1,
          task_id: 'task_demo_todo', session_id: DEMO_SESSION, anchor: 'call_demo_write_1',
          title: '写文件前确认：把对比表落到 reports/pricing-v3.md',
          body: '工具 write_file 需要一次审批：\nreports/pricing-v3.md（覆盖，约 2.1KB）',
          created_at: at(90_000),
        },
        {
          id: 'need_demo_question', kind: 'question', status: 'pending', agent_id: 'ag_mockres1',
          group_id: DEMO_GROUP, origin_agent_id: 'ag_mockres1', origin_agent_name: 'Researcher',
          origin_kind: 'group', target_kind: 'workspace', target_workspace: DEMO_WORKSPACE,
          target_session_id: DEMO_SESSION, run_name: 'Researcher-sub', depth: 1,
          task_id: 'task_demo_todo', session_id: DEMO_SESSION, anchor: 'ask_demo_1',
          title: '出简报前有两个问题',
          body: JSON.stringify([
            { id: 'q1', question: 'C 家没有公开单价，写「未公开」还是给估算价？' },
            { id: 'q2', question: '简报用中文，还是中英对照？' },
          ]),
          created_at: at(600_000),
        },
      ]
    }
    return this.hubDemoNeedList
  }

  // 打开 grp_demo 时补一次 Project 会话事件：agent_start（子 run 的展示名）→
  // tool_run_end（该 run 的 todos 快照）。前端在**所有 sid 闸门之前**收这两条，
  // 内联卡据此显示「子智能体 Researcher-sub」。只发一次：反复开关群不重复刷。
  private hubDemoTodosSent = false

  private emitHubDemoTodos(gid: string): void {
    if (gid !== DEMO_GROUP || this.hubDemoTodosSent) return
    this.hubDemoTodosSent = true
    // 任务先入 store：openHub 的 loadTasks 可能早于本群打开，只发快照会出现
    // 「有清单、认不到任务」而不出卡。hub_task_update 的 upsert 正是派发时的形状。
    const task = this.hubGroupTasks.get('task_demo_todo')
    if (task) this.emit({ event_type: 'hub_task_update', group_id: gid, task })
    this.emit({
      event_type: 'agent_start', session_id: DEMO_SESSION, run_id: DEMO_RUN_SUB,
      parent_run_id: DEMO_RUN_ROOT, depth: 1, name: 'Researcher-sub',
    })
    this.emit({
      event_type: 'tool_run_end', session_id: DEMO_SESSION, workspace: DEMO_WORKSPACE,
      run_id: DEMO_RUN_SUB, name: 'todo_write', timestamp: new Date().toISOString(),
      todos: [
        { id: 'td_demo_1', title: '核对 A/B/C 三家公开单价', done: true },
        { id: 'td_demo_2', title: '把对比表落成 reports/pricing-v3.md', done: true },
        { id: 'td_demo_3', title: '写两页简报并回推群聊', done: false },
      ],
    })
  }

  /**
   * 规范化 payload 里的 attachments（mock 侧与 bridge 同口径）：
   * 只认 kind=image/file，图片必须有 data_url，文件必须有 path —— 别让浏览器回归
   * 用一条「被 mock 悄悄补全」的假附件通过。
   */
  private mockAttachments(raw: unknown): Record<string, unknown>[] {
    if (!Array.isArray(raw)) return []
    const out: Record<string, unknown>[] = []
    for (const item of raw.slice(0, 10)) {
      if (!item || typeof item !== 'object') continue
      const a = item as Record<string, unknown>
      const kind = a.kind === 'image' || a.kind === 'file' ? a.kind : ''
      if (!kind) continue
      if (kind === 'image' && !String(a.data_url ?? '')) continue
      if (kind === 'file' && !String(a.path ?? '')) continue
      out.push({
        kind,
        ...(a.name ? { name: String(a.name) } : {}),
        ...(a.mime_type ? { mime_type: String(a.mime_type) } : {}),
        ...(typeof a.bytes === 'number' ? { bytes: a.bytes } : {}),
        ...(kind === 'image' ? { data_url: String(a.data_url) } : {}),
        ...(kind === 'file' ? { path: String(a.path) } : {}),
      })
    }
    return out
  }

  private hubGroupNextSeq(gid: string): number {
    const seq = (this.hubGroupSeq.get(gid) ?? 0) + 1
    this.hubGroupSeq.set(gid, seq)
    return seq
  }

  private hubGroupAppend(gid: string, msg: Omit<MockGroupMessage, 'seq' | 'id' | 'created_at'>): MockGroupMessage {
    const seq = this.hubGroupNextSeq(gid)
    const full: MockGroupMessage = {
      seq, id: `gm_mock_${seq}`, created_at: new Date().toISOString(), ...msg,
    }
    this.hubGroupLog(gid).push(full)
    return full
  }

  private hubGroupEmitMessage(gid: string, msg: MockGroupMessage): void {
    this.emit({
      event_type: 'hub_message', group_id: gid, seq: msg.seq, message: msg,
      client_msg_id: String(msg.refs?.client_msg_id ?? ''),
    })
  }

  private mockGroupPreview(text: string, max = 80): string {
    const flat = text.replace(/\s+/g, ' ').trim()
    const runes = Array.from(flat)
    return runes.length > max ? runes.slice(0, max - 1).join('') + '…' : flat
  }

  private mockTaskOutcome(msg: MockGroupMessage): string {
    const status = String(msg.refs?.status ?? '')
    const reason = String(msg.refs?.error ?? '').trim()
    const summary = this.mockGroupPreview(msg.text)
    const first = (...values: string[]): string => values.find((v) => v.trim())?.trim() ?? ''
    switch (status) {
      case 'completed':
      case 'delivered': return `任务完成：${first(summary, reason)}`.replace(/：$/, '')
      case 'failed': return `任务失败：${first(reason, summary)}`.replace(/：$/, '')
      case 'interrupted': return `任务已中断：${first(reason, summary)}`.replace(/：$/, '')
      case 'canceled': return `任务已取消：${first(reason, summary)}`.replace(/：$/, '')
      case 'declined': return `任务已被拒绝：${first(reason, summary)}`.replace(/：$/, '')
      case 'blocked_budget': return `任务预算阻断：${first(reason, summary)}`.replace(/：$/, '')
      default: return ''
    }
  }

  private hubGroupProgress(gid: string): Record<string, unknown> {
    const log = this.hubGroupLog(gid)
    const read = this.hubGroupRead.get(gid) ?? 0
    const usable = log.filter((m) => m.text.trim() && !['routing_receipt', 'round_summary', 'approval_stub'].includes(m.kind))
    const last = usable[usable.length - 1]
    const lastTask = [...usable].reverse().find((m) => m.kind === 'task_result')
    const out: Record<string, unknown> = {}
    if (!last) return out
    out.unread = usable.filter((m) => m.seq > read && m.sender.kind !== 'human').length
    out.last_seq = last.seq
    out.last_sender = last.sender.kind
    out.last_at = last.created_at
    out.last_text = this.mockGroupPreview(last.text)
    if (lastTask) {
      out.last_task_id = String(lastTask.refs?.task_id ?? '')
      out.last_task_status = String(lastTask.refs?.status ?? '')
      out.last_task_summary = this.mockGroupPreview(lastTask.text)
      if (lastTask.seq === last.seq) out.last_outcome = this.mockTaskOutcome(lastTask)
    }
    return out
  }

  private mockConversation(
    gid: string,
    status: string,
    opts: { turns?: number; depth?: number; queue?: number; reason?: string; pair?: Record<string, number>; pairResetInMs?: number } = {},
  ): Record<string, unknown> {
    // 账本是**权威**：每次视图快照都带当前账本（有界，与 ConversationViewDeliveries 同值）。
    const ledger = this.hubGroupDeliveries.get(gid) ?? []
    return {
      id: `conv_${gid}`, group_id: gid, status,
      turns_used: opts.turns ?? 0, turn_budget: -1, // -1 = 不设自动接龙轮次上限（生产默认）
      depth: opts.depth ?? 0, max_depth: 4,
      queue_len: opts.queue ?? 0, pair_limit: 2, pair_count: opts.pair ?? {},
      ...(opts.pairResetInMs ? { pair_reset_at: new Date(Date.now() + opts.pairResetInMs).toISOString() } : {}),
      cooldown_ms: 1500,
      ...(opts.reason ? { stop_reason: opts.reason } : {}),
      ...(ledger.length > 0 ? { deliveries: ledger.slice(-20) } : {}),
      updated_at: new Date().toISOString(),
    }
  }

  /**
   * ?hubFixture=guards：把演示群的对话钉成「护栏命中」的样子（P6-10 状态条的可视回归）。
   *
   * 为什么非要 fixture：pair 到限 / 深度到限 / 失败投递这三种状态，要真跑出来得先有两次
   * 互踢、四层交接和一个会报错的投递 —— mock 没有调度器，永远到不了。这里只**读**一份与
   * Go ConversationView 同形的快照（字段名/语义一致），不模拟任何调度行为。
   *
   * 后两条投递的 target 是合成 id（mock 只有两个智能体）：状态条的计数与「未知原因」
   * 文案才是判据，hover 明细里的原始 id 不影响。
   */
  private hubFixtureGuardsConversation(gid: string): Record<string, unknown> {
    const at = new Date().toISOString()
    const base = { conversation_id: `conv_${gid}`, group_id: gid, human: true, depth: 4, turn: 2, attempts: 1, enqueued_at: at, updated_at: at }
    const ledger = [
      { ...base, wake_id: 'wk_guard_1', target: 'ag_mockres1', status: 'done', reason: '', note: '' },
      { ...base, wake_id: 'wk_guard_2', target: 'ag_mockwri2', status: 'queued', reason: 'target_busy', note: '目标忙，排队中' },
      { ...base, wake_id: 'wk_guard_3', target: 'ag_ghostpair', status: 'skipped', reason: 'pair_limit', note: '互踢到上限，已跳过' },
      { ...base, wake_id: 'wk_guard_4', target: 'ag_ghostfail', status: 'failed', reason: 'boom', note: '' },
    ]
    this.hubGroupDeliveries.set(gid, ledger)
    return {
      id: `conv_${gid}`, group_id: gid, status: 'waiting_human',
      turns_used: 2, turn_budget: -1,
      depth: 4, max_depth: 4,
      queue_len: 2, pair_limit: 2,
      pair_count: { 'ag_mockres1↔ag_mockwri2': 2 },
      pair_window_ms: 600_000,
      pair_reset_at: new Date(Date.now() + 8 * 60_000).toISOString(),
      cooldown_ms: 1500,
      stop_reason: '同一对 2/2 到限',
      deliveries: ledger,
      updated_at: at,
    }
  }

  private hubGroupSetConversation(gid: string, status: string, opts: Parameters<MockTransport['mockConversation']>[2] = {}): Record<string, unknown> {
    const conv = this.mockConversation(gid, status, opts)
    this.hubGroupConversations.set(gid, conv)
    this.emit({ event_type: 'hub_conversation', group_id: gid, conversation: conv })
    return conv
  }

  // —— 投递账本（P6-10）——
  // 真 bridge 的账本由 ConversationController 维护（P6-01）；mock 这里只保留「够状态条
  // 与排障用」的形状：target/status/reason/turn/conversation_id。
  //
  // 与真 bridge 的**已知差异**（写在这里，免得被当成前端 bug）：mock 没有调度器，
  // 一次 @ 只有 targets[0] 会真的回复，其余留在 queued —— 状态条因此会显示
  // 「已入队 N · 已回复 1 · 未回复 N-1」，这正是「队列里还有东西」的真实读法。
  private hubGroupDeliveryStart(gid: string, targets: string[], turn: number): void {
    // 人类新消息开新对话：旧 wake 作废（与 Go 的 dropQueued 同义）。
    const kept = (this.hubGroupDeliveries.get(gid) ?? []).filter((d) => d.status !== 'queued')
    const at = new Date().toISOString()
    const batch = targets.map((target, i) => ({
      wake_id: `wk_mock_${gid}_${turn}_${i}`,
      conversation_id: `conv_${gid}`, group_id: gid, target, human: true,
      depth: 1, turn, status: i === 0 ? 'running' : 'queued',
      reason: i === 0 ? '' : 'target_busy',
      note: i === 0 ? '' : '目标忙，排队中',
      attempts: 1, enqueued_at: at, updated_at: at,
    }))
    this.hubGroupDeliveries.set(gid, [...kept, ...batch].slice(-64))
  }

  /** 某目标收尾（回复落账 / 失败 / 护栏跳过）。没这条记录就静默忽略。 */
  private hubGroupDeliverySettle(gid: string, target: string, status: string, reason = ''): void {
    const list = this.hubGroupDeliveries.get(gid)
    if (!list) return
    const at = new Date().toISOString()
    for (const d of list) {
      if (d.target !== target || d.status === 'done' || d.status === 'skipped' || d.status === 'failed') continue
      d.status = status
      d.reason = reason
      d.note = reason
      d.updated_at = at
    }
  }

  /** 停止/重置：排队中的一律结算成 skipped（真 bridge 停止时同理）。 */
  private hubGroupDeliveryDropQueued(gid: string, reason: string): void {
    const list = this.hubGroupDeliveries.get(gid)
    if (!list) return
    const at = new Date().toISOString()
    for (const d of list) {
      if (d.status !== 'queued') continue
      d.status = 'skipped'
      d.reason = reason
      d.note = reason
      d.updated_at = at
    }
  }

  private hubGroupTaskUpdate(task: Record<string, unknown>, gid: string): void {
    this.emit({
      event_type: 'hub_task_update', task_id: task.id, task,
      status: task.status, target_kind: 'agent', group_id: gid,
      agent_id: '', target_agent_id: (task.target as Record<string, unknown> | undefined)?.agent_id,
      title: task.title, error: task.error ?? '',
    })
  }

  /** 从正文 + 结构化 mentions/mention_all 解析目标（mock 只做名字包含，真实解析在 Go）。 */
  private hubGroupTargets(gid: string, text: string, mentions: unknown, mentionAll = false): string[] {
    const members = this.hubGroupMemberIDs(gid)
    const out: string[] = []
    if (Array.isArray(mentions)) {
      for (const raw of mentions) {
        const id = String(raw)
        if (members.includes(id) && !out.includes(id)) out.push(id)
      }
    }
    const lowered = text.toLowerCase()
    const named = this.hubAgents
      .filter((a) => members.includes(String(a.id)) && a.deleted !== true)
      .sort((a, b) => String(b.name).length - String(a.name).length)
    for (const a of named) {
      if (lowered.includes(`@${String(a.name).toLowerCase()}`) && !out.includes(String(a.id))) out.push(String(a.id))
    }
    if (mentionAll || /@all\b/i.test(text) || text.includes('＠all') || text.includes('@所有人') || text.includes('＠所有人')) {
      for (const id of members) if (!out.includes(id)) out.push(id)
    }
    return out
  }

  /**
   * 脚本化一条群内智能体回复：agent_start → 逐块 hub_message_delta → final hub_message
   * → agent_end。delta 让 TypingIndicator 与 StreamingMessage 在浏览器里真的出现；
   * final 的 message_id 与 delta 相同，store 据此清草稿（不依赖 agent_end 兜底）。
   */
  private mockGroupReply(
    gid: string,
    triggerSeq: number,
    targets: string[],
    opts: { startMs?: number; reply?: string; messageId?: string } = {},
  ): void {
    const first = targets[0]
    if (!first) return
    const nameOf = (id: string): string => String(this.hubAgents.find((a) => a.id === id)?.name ?? id)
    const second = targets[1]
    const reply = opts.reply ?? `收到。${second ? `@${nameOf(second)} ` : ''}我先把价格对比整理出来，稍后给结论。`
    const messageID = opts.messageId ?? `gm_mock_stream_${triggerSeq}_${first}`
    const roundID = `rnd_mock_${triggerSeq}`
    const sessionID = `hub.${first}.g.${gid}`
    const runID = `run_mock_${triggerSeq}_${first}`
    const start = opts.startMs ?? 400
    const gen = this.hubGroupGen.get(gid) ?? 0
    this.emit({ event_type: 'hub_agent_status', agent_id: first, status: 'running' })
    this.emit({ event_type: 'agent_start', session_id: sessionID, run_id: runID, parent_run_id: '', depth: 0 })
    const runes = Array.from(reply)
    const size = Math.max(1, Math.ceil(runes.length / 6))
    const chunks: string[] = []
    for (let i = 0; i < runes.length; i += size) chunks.push(runes.slice(i, i + size).join(''))
    chunks.forEach((chunk, i) => {
      this.afterBg(start + i * 90, () => {
        if ((this.hubGroupGen.get(gid) ?? 0) !== gen) return
        this.emit({
          event_type: 'hub_message_delta', group_id: gid, agent_id: first, round_id: roundID,
          message_id: messageID, index: i, delta: chunk,
        })
      })
    })
    this.afterBg(start + chunks.length * 90 + 90, () => {
      if ((this.hubGroupGen.get(gid) ?? 0) !== gen) return
      const msg = this.hubGroupAppend(gid, {
        kind: 'text', sender: { kind: 'agent', agent_id: first }, text: reply, round_id: roundID,
        context: {
          trigger_seqs: [triggerSeq],
          senders: targets.map((id) => ({ agent_id: id, name: nameOf(id) })),
        },
      })
      msg.id = messageID
      this.hubGroupEmitMessage(gid, msg)
      this.emit({ event_type: 'agent_end', session_id: sessionID, run_id: runID, parent_run_id: '', depth: 0 })
      this.emit({ event_type: 'hub_agent_status', agent_id: first, status: 'idle' })
      // 人类中途停过：不要再把状态条推回 running（停止是终态，直到新的人类消息）。
      if (this.hubGroupConversations.get(gid)?.status !== 'stopped') {
        // P6-10：这条目标已经拿到回复 → 账本记 done（其余仍在 queued，状态条显示「未回复 N」）。
        this.hubGroupDeliverySettle(gid, first, 'done')
        this.hubGroupSetConversation(gid, 'running', { turns: 2, depth: 1, queue: 0 })
      }
    })
  }

  /**
   * 脚本化群内两轮流式回复（场景2b 群侧浏览器回归，?hubFixture=groupstream）。
   *
   * 与 mockDMStreamReply 同口径：真 bridge 每个 LLM 轮次一条气泡，且 content_chunk 与
   * hub_message_delta **两条路径同时活着**。群 delta 带 group_id/round_id（DM 才是空串），
   * 两轮共用同一个 round_id、message_id 每轮不同 —— 前端必须「一轮一条草稿、final 就清」，
   * 不能把两轮拼成一条，也不能因为 content_chunk 再多画一条。
   *
   * **final 的时机照真 bridge**：`:hubDeltaSink` 在 LLMEnd 只收口段，真正落账发
   * `hub_message` 是在根 AgentEnd（`finishHubReply` → `appendHubReply`/群落账）——
   * 所以两段 final 是**一起到**的，流式期间同一个智能体同时挂着两条草稿。夹具以前把
   * final 放在每轮末（时间形状比真机乐观），「一次回复里三根光标一起闪」这类 bug 就
   * 永远进不了浏览器验收：见 scripts/check-hub-group-stream.mjs 的断言。
   */
  private mockGroupStreamReply(gid: string, triggerSeq: number, targets: string[]): void {
    const first = targets[0]
    if (!first) return
    const sessionID = `hub.${first}.g.${gid}`
    const runID = `run_mock_grpstream_${triggerSeq}`
    const roundID = `rnd_mock_${triggerSeq}`
    const gen = this.hubGroupGen.get(gid) ?? 0
    // 唯一标记（GROUP-R<n>-A/B）：正文在 DOM 里出现几次、有没有和另一轮拼接，一眼可判。
    const rounds = [
      'GROUP-R1-A 先给结论：三个方案里我推荐第二个，代价最低。 GROUP-R1-B',
      'GROUP-R2-A 再补证据：第一个方案每次改价都要动两份配置。 GROUP-R2-B',
    ]
    this.emit({ event_type: 'hub_agent_status', agent_id: first, status: 'running' })
    this.emit({ event_type: 'agent_start', session_id: sessionID, run_id: runID, parent_run_id: '', depth: 0 })
    let endAt = 0
    rounds.forEach((text, r) => {
      const messageID = `gm_mock_groupstream_${triggerSeq}_${r}`
      const runes = Array.from(text)
      const size = Math.max(1, Math.ceil(runes.length / 6))
      const chunks: string[] = []
      for (let i = 0; i < runes.length; i += size) chunks.push(runes.slice(i, i + size).join(''))
      // 第二轮紧接着第一轮的最后一个 chunk 开流：真 bridge 的下一轮 LLM 就是接着跑的，
      // 中间没有「等 final」这一步（final 要等 AgentEnd）。
      const start = 400 + r * 1200
      chunks.forEach((chunk, i) => {
        this.afterBg(start + i * 90, () => {
          if ((this.hubGroupGen.get(gid) ?? 0) !== gen) return
          // 旧路径（live）：群视图不画 live，只有 DM 画 —— 这条绝不能变成第三条气泡。
          this.emit({ event_type: 'content_chunk', session_id: sessionID, run_id: runID, content: chunk })
          // 新路径（草稿）：群 delta 必须带 group_id/round_id。
          this.emit({
            event_type: 'hub_message_delta', group_id: gid, agent_id: first, round_id: roundID,
            message_id: messageID, index: i, delta: chunk,
          })
        })
      })
      endAt = start + chunks.length * 90 + 120
    })
    // 两段 final 一起到（= 根 AgentEnd 落账），顺序 = 段顺序：前端按 message_id 各自替换
    // 自己那条草稿，先到的不会把还在流的那条挤掉。窗口给足 300ms：浏览器验收按 50ms
    // 采样，太窄的话慢机器上两段草稿可能在一个采样间隔里先后消失，断言就成了空转。
    this.afterBg(endAt + 300, () => {
      if ((this.hubGroupGen.get(gid) ?? 0) !== gen) return
      rounds.forEach((text, r) => {
        const msg = this.hubGroupAppend(gid, {
          kind: 'text', sender: { kind: 'agent', agent_id: first }, text, round_id: roundID,
        })
        msg.id = `gm_mock_groupstream_${triggerSeq}_${r}`
        this.hubGroupEmitMessage(gid, msg)
      })
    })
    this.afterBg(endAt + 600, () => {
      if ((this.hubGroupGen.get(gid) ?? 0) !== gen) return
      this.emit({ event_type: 'agent_end', session_id: sessionID, run_id: runID, parent_run_id: '', depth: 0 })
      this.emit({ event_type: 'hub_agent_status', agent_id: first, status: 'idle' })
      if (this.hubGroupConversations.get(gid)?.status !== 'stopped') {
        // P6-10：这条目标已经拿到回复 → 账本记 done（其余仍在 queued，状态条显示「未回复 N」）。
        this.hubGroupDeliverySettle(gid, first, 'done')
        this.hubGroupSetConversation(gid, 'running', { turns: 2, depth: 1, queue: 0 })
      }
    })
  }

  /**
   * 脚本化 DM 两轮回复（场景2b 浏览器回归，?hubFixture=dmstream）。
   *
   * 真 bridge 每个 LLM 轮次一条气泡：content_chunk 与 hub_message_delta **两条路径
   * 同时活着**（group_id/round_id 是空串），message.id = 该轮 delta 的 message_id。
   * 前端只有把 live 让位给草稿才不会画成「1 条 live + 2 条草稿」。
   *
   * **final 的时机照真 bridge**（同 mockGroupStreamReply）：LLMEnd 只收口段，落账发
   * hub_message 是在根 AgentEnd —— 两段 final 一起到，流式期间两条草稿并存。夹具把
   * final 放到每轮末的话，「一次回复里好几根光标」永远进不了浏览器验收。
   */
  private mockDMStreamReply(agentID: string, triggerSeq: number): void {
    const sid = `hub.${agentID}.dm`
    const runID = `mock-run-${triggerSeq}`
    const rounds = [
      '先说结论：三个方案里我推荐第二个，代价最低。',
      '再补证据：第一个方案每次改价都要动两份配置，维护成本最高。',
    ]
    let endAt = 0
    this.after(300, () => this.emit({ event_type: 'agent_start', session_id: sid, run_id: runID, parent_run_id: '', depth: 0 }), sid)
    rounds.forEach((text, r) => {
      const messageID = `msg_mock_dm_${triggerSeq}_${r}`
      const runes = Array.from(text)
      const size = Math.max(1, Math.ceil(runes.length / 5))
      const chunks: string[] = []
      for (let i = 0; i < runes.length; i += size) chunks.push(runes.slice(i, i + size).join(''))
      // 第二轮紧接着第一轮的最后一个 chunk：真 bridge 的下一轮 LLM 就是接着跑的，
      // 中间没有「等 final」这一步（final 要等 AgentEnd）。
      const start = 400 + r * 700
      chunks.forEach((chunk, i) => {
        this.after(start + i * 70, () => {
          // 旧路径（live）：真 bridge 现在也照发，前端不能和草稿同时画。
          this.emit({ event_type: 'content_chunk', session_id: sid, run_id: runID, content: chunk })
          // 新路径（草稿）：DM 的 group_id/round_id 是空串，不是缺字段。
          this.emit({
            event_type: 'hub_message_delta', group_id: '', agent_id: agentID, round_id: '',
            message_id: messageID, index: i, delta: chunk,
          })
        }, sid)
      })
      endAt = start + chunks.length * 70 + 60
    })
    // 两段 final 一起到（= 根 AgentEnd 落账），顺序 = 段顺序；窗口给足 300ms，浏览器验收
    // 按 50ms 采样，太窄的话慢机器上两段草稿可能在一个采样间隔里先后消失。
    this.after(endAt + 300, () => {
      rounds.forEach((text, r) => {
        const rseq = (this.hubSeq.get(agentID) ?? 0) + 1
        this.hubSeq.set(agentID, rseq)
        const created = new Date().toISOString()
        this.hubLog(agentID).push({ seq: rseq, sender: { kind: 'agent', agent_id: agentID }, text, created_at: created })
        this.emit({
          event_type: 'hub_message', agent_id: agentID, seq: rseq,
          message: { id: `msg_mock_dm_${triggerSeq}_${r}`, seq: rseq, kind: 'text', sender: { kind: 'agent', agent_id: agentID }, text, created_at: created },
        })
      })
    }, sid)
    this.after(endAt + 600, () => {
      this.emit({ event_type: 'agent_end', session_id: sid, run_id: runID, parent_run_id: '', depth: 0 })
    }, sid)
  }

  // —— 内嵌编辑器（PR-05b）：mock 的虚拟文件系统 ——
  // overlay = 被 file_save 写过的路径 → 新内容（覆盖 MOCK_FILES 的只读种子）；
  // opened = 当前「已 file_open」的路径集合（保存授权，与真 bridge 的打开集合同义）。
  private fileOverlay = new Map<string, string>()
  private fileOpened = new Set<string>()
  private pickIdx = 0
  private titleIdx = 0

  start(_ws: string): Promise<{ ok: boolean; error?: string }> {
    return Promise.resolve({ ok: true })
  }

  // 浏览器无真实文件夹选择器：轮换假项目，演示项目树多项目；轮完回到已存在项目 → 该项目下再加会话
  async pickWorkspace(): Promise<string | null> {
    return MOCK_PROJECTS[this.pickIdx++ % MOCK_PROJECTS.length] ?? '/mock/workspace'
  }

  // 主目录：mock 无真实 home，「新建文件夹…」modal 默认父目录用 /mock
  homeDir(): Promise<string> {
    return Promise.resolve('/mock')
  }

  // 新建文件夹：浏览器无真 mkdir，直接返回合成路径（store 注册为工作区，会话树照常工作）
  async createWorkspaceFolder(parent: string, name: string): Promise<{ ok: boolean; path?: string; error?: string }> {
    const clean = name.trim()
    if (!clean || clean.includes('/')) return { ok: false, error: '无效的文件夹名称' }
    return { ok: true, path: `${parent.replace(/\/$/, '')}/${clean}` }
  }

  // —— 全局设置（mock：localStorage 假持久化；API key 不存明文，只记布尔 hasKey）——
  // MCP 配置（mock：演示两个服务器；mcp_list 状态由此派生）
  private mockMCPCfg: Record<string, MCPServerCfg> = {
    github: { type: 'stdio', command: 'npx', args: ['-y', '@modelcontextprotocol/server-github'], enabled: true },
    // 演示「http + 自定义请求头」（本次补齐的能力）：面板上应看到请求头一行可读可改。
    memory: { type: 'http', url: 'http://localhost:8080/mcp', headers: { Authorization: 'Bearer demo-token' }, enabled: true },
  }
  // 已保存市场（mock：初始一个演示市场；market_* 命令维护）
  private mockMarkets: { name: string; url: string; added_at: string }[] = [
    { name: 'skill-market', url: 'github.com/awesome/skill-market', added_at: ts() },
  ]
  // MCP 服务器状态：source 标注配置分层来源（user=全局 settings，project=项目文件）。
  // 演示一台项目层服务器（真 bridge 由 {ws}/.mcp.json 提供）——UI 的项目维度查看据此可验。
  private mockProjectMCP: { name: string; type: string; command: string }[] = [
    { name: 'repo-tools', type: 'stdio', command: 'npx -y @acme/repo-mcp' },
  ]
  private mcpStatus(cfg: Record<string, MCPServerCfg>): { name: string; type: string; command: string; enabled: boolean; state: string; tool_count: number; error: string; source: string }[] {
    const rows: { name: string; type: string; command: string; enabled: boolean; state: string; tool_count: number; error: string; source: string }[] = Object.entries(cfg).map(([name, c]) => {
      const args = c.args ?? []
      return {
        name,
        type: c.type ?? 'stdio',
        command: c.type === 'stdio' ? `${c.command ?? ''}${args.length ? ' ' + args.join(' ') : ''}` : (c.url ?? ''),
        enabled: c.enabled ?? true,
        state: 'connected',
        tool_count: Math.max(1, (name.length * 3) % 12),
        error: '',
        source: 'user',
      }
    })
    for (const p of this.mockProjectMCP) {
      rows.push({ ...p, enabled: true, state: 'connected', tool_count: 2, error: '', source: 'project' })
    }
    return rows
  }

  // 配置层状态（真 bridge mcp_list.layers：三层文件 + 损坏恢复可见）。mock 固定演示：
  // 用户层有效、项目 .mcp.json 有效（1 台）、原生项目文件未创建。
  private mockMCPLayers(ws: string) {
    return [
      { path: `${this.mockHome()}/.go-code/settings.json`, source: 'user', present: true, ok: true, stale: false, servers: Object.keys(this.settings().mcpServers).length, updated_at: ts() },
      { path: `${ws}/.mcp.json`, source: 'project', present: true, ok: true, stale: false, servers: this.mockProjectMCP.length, updated_at: ts() },
      { path: `${ws}/.go-code/settings.json`, source: 'project', present: false, ok: true, stale: false, servers: 0 },
    ]
  }
  private mockHome(): string {
    return '/mock/home'
  }

  // —— 项目级 MCP / hooks 文件（mock）——
  // 真 bridge 读/写 {ws}/.mcp.json（只读）与 {ws}/.go-code/settings.json（可编辑）、
  // {ws}/.go-code/hooks.json（可编辑）；mock 用一张内存表模拟，让「全局 × 项目」两级面板可验。
  private mockProjectFiles: Record<string, { mcpJson?: Record<string, MCPServerCfg>; goCode?: Record<string, MCPServerCfg>; hooks?: HookSectionView; claudeHooks?: HookSectionView }> = {
    '/mock/workspace': {
      mcpJson: { 'repo-tools': { type: 'stdio', command: 'npx', args: ['-y', '@acme/repo-mcp'] } },
      goCode: { 'scratch-notes': { type: 'stdio', command: 'uvx', args: ['notes-mcp'] } },
      hooks: { events: { PreToolUse: [{ matcher: 'bash|write_file', hooks: [{ type: 'command', name: 'lint', command: '/mock/workspace/.go-code/hooks/pre-tool.sh', timeout: 10 }] }] } },
      claudeHooks: { events: { PostToolUse: [{ matcher: 'write_file', hooks: [{ type: 'command', command: 'echo claude-compat', timeout: 5 }] }] } },
    },
    '/mock/proj-auth': { mcpJson: { 'auth-db': { type: 'stdio', command: 'npx', args: ['-y', '@acme/auth-mcp'] } } },
    '/mock/proj-billing': {
      hooks: { events: { Stop: [{ hooks: [{ type: 'command', name: 'notify', command: '/mock/proj-billing/.go-code/hooks/stop.sh', timeout: 600 }] }] } },
    },
  }
  // 用户级 hooks（~/.go-code/settings.json 的 hooks 段；可编辑）
  private mockUserHooks: HookSectionView = {
    allowProjectHooks: true,
    events: {
      UserPromptSubmit: [{ hooks: [{ type: 'command', name: 'works-task-start', command: '/mock/home/.codex/hooks/works-task-start.sh', timeout: 600 }] }],
      Stop: [{ hooks: [{ type: 'command', name: 'works-task-stop', command: '/mock/home/.codex/hooks/stop.sh', timeout: 600 }] }],
    },
  }
  // Claude Code 兼容层（只读；~/.claude/settings.json）
  private mockClaudeUserHooks: HookSectionView = {
    events: { SessionStart: [{ hooks: [{ type: 'command', command: 'echo claude-session-start', timeout: 5 }] }] },
  }
  // 信任库（mock）：命令 → 状态；未登记的项目命令默认 untrusted（安全默认，与真实现一致）
  // 归属级 IM 启用状态（plugin_enable/disable 的 owner 维度；与 im-config 的 owners 同语义）。
  private mockIMOwnerEnabled: Record<string, boolean> = {}
  // mockIMConfig IM 配置的 mock 真相源（im_config_set 写它、im_config_get 读它）。
  // 三种投递目标各一条：workspace / agent DM / 群（群还需要执行者 agent）。
  private mockIMConfig: IMConfig = {
    enabled: true,
    gateways: [
      {
        id: 'feishu-main',
        type: 'feishu',
        enabled: true,
        config: { app_id: 'cli_mock', mode: 'websocket' },
        routes: [
          { chat: { gateway: 'feishu', chat_id: 'oc_mock_group' }, workspace: '~/workspace/go-code' },
          { chat: { gateway: 'feishu', chat_id: 'oc_mock_dm' }, agent: 'ag_mockres1' },
          { chat: { gateway: 'feishu', chat_id: 'oc_mock_team' }, agent: 'ag_mockres1', group: 'grp_mock1' },
        ],
        allow_users: ['ou_mock_user'],
      },
    ],
    mirrors: [],
    security: { require_bind_confirm: true },
  }

  // mockTrust 按**归属**存（owner\u0000command）：与真 bridge 的 owner 隔离一致，
  // 免得 mock 模式下「A 群信任了 → B 群也显示已信任」把真实缺陷掩盖掉。
  private mockTrust: Record<string, 'managed' | 'trusted' | 'untrusted' | 'modified'> = {}

  // mockProjectMCPInfo 一个项目的项目层 MCP 视图（契约同真 bridge mcp_projects）。
  private mockProjectMCPInfo(path: string): MCPProjectInfo {
    const f = this.mockProjectFiles[path] ?? {}
    const mcpJson = f.mcpJson ?? {}
    const goCode = f.goCode ?? {}
    const running = path === this.ws
    const rows: MCPProjectServer[] = []
    const push = (name: string, c: MCPServerCfg, file: string, editable: boolean) => {
      const exist = rows.findIndex((r) => r.name === name)
      const row: MCPProjectServer = {
        name,
        type: c.type ?? 'stdio',
        command: c.command,
        args: c.args,
        url: c.url,
        env: c.env,
        headers: c.headers,
        enabled: c.enabled ?? true,
        file,
        editable,
        ...(running ? { state: 'connected', tool_count: Math.max(1, name.length % 5) } : {}),
      }
      if (exist >= 0) rows[exist] = row // 同名：后层（settings.json）覆盖前层（.mcp.json）
      else rows.push(row)
    }
    for (const [n, c] of Object.entries(mcpJson)) push(n, c, `${path}/.mcp.json`, false)
    for (const [n, c] of Object.entries(goCode)) push(n, c, `${path}/.go-code/settings.json`, true)
    return {
      path,
      name: path.split('/').filter(Boolean).pop() ?? path,
      // 存在性：mock 已知项目 = 存在；其余（例如已删除/已移除的项目路径）= 不存在 → 前端过滤掉
      exists: MOCK_EXISTING_PROJECTS.includes(path),
      running,
      layers: [
        { path: `${path}/.mcp.json`, present: Object.keys(mcpJson).length > 0, ok: true, stale: false, servers: Object.keys(mcpJson).length },
        { path: `${path}/.go-code/settings.json`, present: Object.keys(goCode).length > 0, ok: true, stale: false, servers: Object.keys(goCode).length },
      ],
      servers: rows,
    }
  }

  // mockHooksInfo hooks 来源汇总（契约同真 bridge hooks_list）。
  private mockHooksInfo(paths: string[], owner = '') {
    const trustKey = (o: string, c: string) => `${o}\u0000${c}`
    const commands = (b?: HookSectionView): string[] => {
      const out: string[] = []
      for (const groups of Object.values(b?.events ?? {})) {
        for (const g of groups ?? []) for (const h of g.hooks ?? []) if (h.command) out.push(h.command)
      }
      return out
    }
    const trust: Record<string, string> = {}
    // 用户级来源按**当前归属**判定（默认可信），项目来源按**该项目**的 workspace 归属判定。
    for (const c of commands(this.mockUserHooks)) trust[c] = this.mockTrust[trustKey(owner, c)] ?? 'trusted'
    for (const c of commands(this.mockClaudeUserHooks)) trust[c] = this.mockTrust[trustKey(owner, c)] ?? 'trusted'
    for (const p of paths) {
      const f = this.mockProjectFiles[p] ?? {}
      for (const c of [...commands(f.hooks), ...commands(f.claudeHooks)]) {
        trust[c] = this.mockTrust[trustKey(`workspace:${p}`, c)] ?? 'untrusted'
      }
    }
    const body = (b?: HookSectionView) => (b ?? {})
    return {
      owner,
      ownerKind: owner.split(':')[0] ?? '',
      ownerLabel: owner,
      user: {
        id: 'user', kind: 'user', title: '用户配置', path: `${this.mockHome()}/.go-code/settings.json`,
        present: true, ok: true, editable: true, body: body(this.mockUserHooks),
        owner, trust: Object.fromEntries(commands(this.mockUserHooks).map((c) => [c, trust[c]])),
      },
      claudeUser: {
        id: 'claude-user', kind: 'claude-user', title: 'Claude 兼容（只读）', path: `${this.mockHome()}/.claude/settings.json`,
        present: true, ok: true, editable: false, body: body(this.mockClaudeUserHooks),
      },
      projects: paths.map((p) => {
        const f = this.mockProjectFiles[p] ?? {}
        const pOwner = `workspace:${p}`
        return {
          id: `project:${p}`, kind: 'project', title: p.split('/').filter(Boolean).pop() ?? p,
          workspace: p, path: `${p}/.go-code/hooks.json`, exists: true,
          present: Boolean(f.hooks), ok: true, editable: true, body: body(f.hooks),
          owner: pOwner,
          trust: Object.fromEntries([...commands(f.hooks), ...commands(f.claudeHooks)].map((c) => [c, trust[c]])),
          claude: f.claudeHooks ? [{ path: `${p}/.claude/settings.json`, present: true, ok: true, body: f.claudeHooks }] : [],
        }
      }),
      // 全局开关的「合并视角」：真 bridge 由 hooks.Load 合并各层得出；mock 以用户层为准
      // （项目层自带的 allowProjectHooks 在真实实现里也算数，mock 不模拟这一档）
      effective: {
        disableAllHooks: Boolean(this.mockUserHooks.disableAllHooks),
        allowProjectHooks: Boolean(this.mockUserHooks.allowProjectHooks),
        requireTrust: Boolean(this.mockUserHooks.requireTrust),
        readClaudeSettings: this.mockUserHooks.readClaudeSettings !== false,
        sources: [`${this.mockHome()}/.go-code/settings.json`, `${this.mockHome()}/.claude/settings.json`],
      },
      trust,
      warnings: [],
    }
  }

  // 内置预设模型价表（mock 版：与真 bridge list_provider_presets 的 models_cost 对齐，
  // 让 mock 模式打开设置即回显内置价）。deepseek 直连价 + opencode 网关价。
  private builtinModelsCost(presets: { id: string; models: string[] }[]): Record<string, Record<string, { input: number; cache_read: number; cache_write: number; output: number }>> {
    const priceOf: Record<string, { input: number; cache_read: number; output: number }> = {
      'deepseek-flash': { input: 0.15, cache_read: 0.003, output: 0.6 },
      'deepseek-v4.1-flash': { input: 0.15, cache_read: 0.003, output: 0.6 },
      'deepseek-v4-flash': { input: 0.15, cache_read: 0.003, output: 0.6 },
      'deepseek-v4-flash-vision-exp': { input: 0.15, cache_read: 0.003, output: 0.6 },
      'deepseek-v4-pro': { input: 0.66, cache_read: 0.022, output: 1.98 },
      'deepseek-chat': { input: 0.14, cache_read: 0.0028, output: 0.28 },
      'glm-5.1': { input: 1.4, cache_read: 0.26, output: 4.4 },
      'glm-5.2': { input: 1.4, cache_read: 0.26, output: 4.4 },
      'glm-5.3': { input: 1.4, cache_read: 0.26, output: 4.4 },
      'kimi-k3': { input: 3, cache_read: 0.3, output: 15 },
      'kimi-k2.7-code': { input: 0.95, cache_read: 0.19, output: 4 },
      'kimi-k2.6': { input: 0.95, cache_read: 0.16, output: 4 },
      'mimo-v2.6-pro': { input: 0.435, cache_read: 0.003625, output: 0.87 },
      'mimo-v2.6-flash': { input: 0.14, cache_read: 0.0028, output: 0.28 },
      'mimo-v2.5': { input: 0.14, cache_read: 0.0028, output: 0.28 },
      'mimo-v2.5-pro': { input: 0.435, cache_read: 0.003625, output: 0.87 },
      'hy3': { input: 0.14, cache_read: 0.035, output: 0.58 },
    }
    const out: Record<string, Record<string, { input: number; cache_read: number; cache_write: number; output: number }>> = {}
    for (const p of presets) {
      const costs: Record<string, { input: number; cache_read: number; cache_write: number; output: number }> = {}
      for (const m of p.models) {
        const pr = priceOf[m]
        if (pr) costs[m] = { input: pr.input, cache_read: pr.cache_read, cache_write: 0, output: pr.output }
      }
      if (Object.keys(costs).length) out[p.id] = costs
    }
    return out
  }
  private settings(): AppSettings {
    const DEF: AppSettings = {
      theme: 'dark',
      lang: 'zh',
      browser_engine: 'mcp',
      provider: {
        active: 'deepseek',
        deepseek: {
          base_url: 'https://api.deepseek.com/v1',
          models: { 'deepseek-flash': 1000000, 'deepseek-v4.1-flash': 1000000, 'deepseek-v4-flash': 1000000, 'deepseek-v4-pro': 1000000, 'deepseek-v4-flash-vision-exp': 1000000, 'deepseek-chat': 64000 },
          max_tokens: { 'deepseek-flash': 384000, 'deepseek-v4.1-flash': 384000, 'deepseek-v4-flash': 384000, 'deepseek-v4-pro': 384000, 'deepseek-v4-flash-vision-exp': 384000, 'deepseek-chat': 8192 },
          protocol: 'chat_completions',
          input_types: { 'deepseek-v4-flash-vision-exp': ['text', 'image'] }, // DeepSeek 视觉模型
        },
        openai: {
          base_url: 'https://api.openai.com/v1',
          models: { 'gpt-6-astra': 1050000, 'gpt-6.1-sol': 1050000, 'gpt-6-sol': 1050000, 'gpt-6-luna': 1050000, 'gpt-4o': 128000 },
          max_tokens: { 'gpt-6-astra': 128000, 'gpt-6.1-sol': 128000, 'gpt-6-sol': 128000, 'gpt-6-luna': 128000, 'gpt-4o': 16384 },
          protocol: 'chat_completions',
          input_types: { 'gpt-4o': ['text', 'image'], 'gpt-4o-mini': ['text', 'image'], 'gpt-4.1': ['text', 'image'] },
        },
        opencode: {
          base_url: 'https://opencode.ai/zen/go/v1',
          models: { 'deepseek-flash': 1000000, 'deepseek-v4.1-flash': 1000000, 'deepseek-v4-flash': 1000000, 'deepseek-v4-pro': 1000000, 'deepseek-v4-flash-vision-exp': 1000000, 'glm-5.1': 202752, 'glm-5.2': 1000000, 'glm-5.3': 1000000, 'glm-5.3-flash': 1000000, 'kimi-k3': 1048576, 'kimi-k2.7-code': 262144, 'kimi-k2.6': 262144, 'kimi-k2.5': 262144, 'mimo-v2.6-pro': 1048576, 'mimo-v2.6-flash': 1048576, 'mimo-v2.5': 1000000, 'mimo-v2.5-pro': 1048576, 'hy3': 256000, 'hy4-preview': 1024000, 'qwen3.6-plus': 1000000, 'qwen3.7-max': 1000000, 'qwen3.7-plus': 1000000, 'qwen3.8-max': 1000000, 'minimax-m2.7': 204800, 'minimax-m3': 1000000, 'gpt-5.6-luna': 1050000, 'gpt-6-luna': 1050000, 'claude-haiku-5-5': 1000000, 'grok-4.6': 500000, 'muse-spark-1.2-contributor': 1048576, 'longcat-2.0': 1000000 },
          max_tokens: { 'deepseek-flash': 384000, 'deepseek-v4.1-flash': 384000, 'deepseek-v4-flash': 384000, 'deepseek-v4-pro': 384000, 'deepseek-v4-flash-vision-exp': 384000, 'glm-5.1': 32768, 'glm-5.2': 131072, 'glm-5.3': 131072, 'glm-5.3-flash': 131072, 'kimi-k3': 131072, 'kimi-k2.7-code': 262144, 'kimi-k2.6': 65536, 'kimi-k2.5': 262144, 'mimo-v2.6-pro': 131072, 'mimo-v2.6-flash': 131072, 'mimo-v2.5': 128000, 'mimo-v2.5-pro': 128000, 'hy3': 64000, 'hy4-preview': 64000, 'qwen3.6-plus': 65536, 'qwen3.7-max': 65536, 'qwen3.7-plus': 65536, 'qwen3.8-max': 131072, 'minimax-m2.7': 131072, 'minimax-m3': 131072, 'gpt-5.6-luna': 128000, 'gpt-6-luna': 128000, 'claude-haiku-5-5': 128000, 'grok-4.6': 500000, 'muse-spark-1.2-contributor': 131072, 'longcat-2.0': 131072 },
          protocol: 'chat_completions',
          input_types: {}, // 默认纯文本；多模态模型可在 Provider 设置勾选「图片」
        },
        kimi: {
          base_url: 'https://api.moonshot.cn/v1',
          models: { 'kimi-k2.6': 262144, 'kimi-k2.7-code': 262144, 'kimi-k2.7-code-highspeed': 262144, 'kimi-k2.7': 262144, 'kimi-k2.5': 262144, 'kimi-k2-thinking': 262144, 'kimi-k3': 1048576 },
          max_tokens: { 'kimi-k2.6': 262144, 'kimi-k2.7-code': 262144, 'kimi-k2.7-code-highspeed': 262144, 'kimi-k2.7': 262144, 'kimi-k2.5': 262144, 'kimi-k2-thinking': 262144, 'kimi-k3': 131072 },
          protocol: 'chat_completions',
          input_types: {}, // 默认纯文本；多模态模型可在 Provider 设置勾选「图片」
        },
        zhipu: {
          base_url: 'https://open.bigmodel.cn/api/paas/v4',
          models: { 'glm-4.6': 204800, 'glm-4.7': 204800, 'glm-5-turbo': 200000, 'glm-5.1': 202752, 'glm-5.2': 1000000, 'glm-5.2-highspeed': 1000000, 'glm-5.3': 1000000, 'glm-5.3-flash': 1000000, 'glm-5.3-highspeed': 1000000, 'glm-5': 1000000, 'glm-5v-turbo': 200000, 'glm-4.5-flash': 131072, 'glm-4.5': 131072, 'glm-4.5-air': 131072 },
          max_tokens: { 'glm-4.6': 131072, 'glm-4.7': 131072, 'glm-5-turbo': 131072, 'glm-5.1': 32768, 'glm-5.2': 131072, 'glm-5.2-highspeed': 131072, 'glm-5.3': 131072, 'glm-5.3-flash': 131072, 'glm-5.3-highspeed': 131072, 'glm-5': 131072, 'glm-5v-turbo': 131072, 'glm-4.5-flash': 98304, 'glm-4.5': 98304, 'glm-4.5-air': 98304 },
          protocol: 'chat_completions',
          input_types: {}, // 默认纯文本；多模态模型可在 Provider 设置勾选「图片」
        },
      },
      mcpServers: this.mockMCPCfg,
      agent: { reminder_rounds: 30, max_subagents: 1000, max_explore_subagents: 1000 },
      stt: { enabled: false }, // 语音输入默认关闭
    }
    try {
      const raw = JSON.parse(localStorage.getItem('go-code.settings') ?? '{}') as Partial<AppSettings>
      const provider: AppSettings['provider'] = { ...DEF.provider, ...(raw.provider ?? {}) }
      for (const k of MOCK_BUILTIN_PROVIDERS) provider[k] = { ...DEF.provider[k], ...(raw.provider?.[k] ?? {}) }
      // 自定义 provider：补齐 ProviderCfg 缺省（避免 UI 读 undefined）
      for (const [k, v] of Object.entries(provider)) {
        if (k === 'active' || (MOCK_BUILTIN_PROVIDERS as readonly string[]).includes(k)) continue
        const cfg = v as ProviderCfg | undefined
        // 白名单重建：与 electron provider:save / bridge loadSettings 读取的字段保持一致 ——
        // 漏字段会让 mock 静默丢配置（usage_input_includes_cache = usage 口径标注、
        // prices = 每模型价表覆盖，两者都曾被这里丢掉）。
        provider[k] = {
          base_url: cfg?.base_url ?? '', models: cfg?.models ?? {}, max_tokens: cfg?.max_tokens ?? {},
          protocol: cfg?.protocol ?? 'chat_completions', openai_compat: cfg?.openai_compat,
          input_types: cfg?.input_types ?? {}, auth_type: cfg?.auth_type ?? 'api_key',
          // 可选字段用条件展开而不是 `key: undefined`：electron 侧「清除标注」是 delete
          // 字段（不存在 ≠ false），mock 必须同样**不留键**，否则 UI/测试读到的「自动」
          // 状态与真实持久化不一致。
          ...(cfg?.prices ? { prices: cfg.prices } : {}),
          ...(typeof cfg?.usage_input_includes_cache === 'boolean' ? { usage_input_includes_cache: cfg.usage_input_includes_cache } : {}),
          ...(typeof cfg?.cache_ttl_1h === 'boolean' ? { cache_ttl_1h: cfg.cache_ttl_1h } : {}),
        }
      }
      return {
        ...DEF,
        ...raw,
        provider,
        mcpServers: raw.mcpServers ?? DEF.mcpServers,
        agent: { ...DEF.agent!, ...(raw.agent ?? {}) }, // DEF.agent 类型是可选（AppSettings.agent?），! 断言必有（mock 恒有默认）
      }
    } catch {
      return DEF
    }
  }
  private saveSettings(s: AppSettings): void {
    try {
      localStorage.setItem('go-code.settings', JSON.stringify(s))
    } catch {
      /* 配额/隐私模式忽略 */
    }
  }
  private hasKeys(): Record<string, boolean> {
    try {
      return JSON.parse(localStorage.getItem('go-code.provider-keys') ?? '{}')
    } catch {
      return {}
    }
  }
  private setHasKey(provider: string, v: boolean): void {
    try {
      localStorage.setItem('go-code.provider-keys', JSON.stringify({ ...this.hasKeys(), [provider]: v }))
    } catch {
      /* ignore */
    }
  }
  // mock 的「keys.json」替身：明文 key 只活在 localStorage（不落真实盘、不进 settings 之外的地方）。
  // 值优先取这里，其次回退 settings.provider[].api_key（历史 mock 数据仍有该字段）。
  private keyValues(): Record<string, string> {
    try {
      return JSON.parse(localStorage.getItem('go-code.provider-key-values') ?? '{}')
    } catch {
      return {}
    }
  }
  private setKeyValue(provider: string, value: string): void {
    try {
      const m = this.keyValues()
      if (value) m[provider] = value
      else delete m[provider]
      localStorage.setItem('go-code.provider-key-values', JSON.stringify(m))
    } catch {
      /* ignore */
    }
  }

  async settingsGet(): Promise<AppSettings> {
    return this.settings()
  }

  // —— 输入历史「本地文件」的浏览器替身 ——
  // 真 Electron 写 ~/.go-code/input-history.json；mock 用独立 localStorage 键模拟，
  // 让「远端 + 本地镜像合并」这条路径在浏览器探针里也能走到。
  private mockHistoryFile(): Record<string, { t: number; items: InputHistoryItem[] }> {
    try {
      const raw = localStorage.getItem('go-code.inputHistory.remote')
      const data = raw ? (JSON.parse(raw) as Record<string, { t: number; items: InputHistoryItem[] }>) : {}
      return data && typeof data === 'object' ? data : {}
    } catch {
      return {}
    }
  }

  async inputHistoryGet(scope: string): Promise<InputHistoryReply> {
    if (typeof localStorage === 'undefined') return { ok: true, items: [] }
    return { ok: true, items: this.mockHistoryFile()[scope]?.items ?? [] }
  }

  async inputHistorySet(scope: string, items: InputHistoryItem[]): Promise<InputHistoryReply> {
    if (typeof localStorage === 'undefined') return { ok: true, items }
    try {
      const data = this.mockHistoryFile()
      data[scope] = { t: Date.now(), items }
      localStorage.setItem('go-code.inputHistory.remote', JSON.stringify(data))
      return { ok: true, items }
    } catch (e) {
      return { ok: false, error: (e as Error).message }
    }
  }

  async inputHistoryForget(prefix: string, subtree = false): Promise<{ ok: boolean; error?: string }> {
    if (typeof localStorage === 'undefined') return { ok: true }
    try {
      const data = this.mockHistoryFile()
      for (const key of Object.keys(data)) {
        if (key === prefix || key.startsWith(`${prefix}\u0000`) || (subtree && key.startsWith(prefix))) delete data[key]
      }
      localStorage.setItem('go-code.inputHistory.remote', JSON.stringify(data))
      return { ok: true }
    } catch (e) {
      return { ok: false, error: (e as Error).message }
    }
  }

  async officeKitStatus(): Promise<OfficeKitStatus> {
    // 浏览器 mock：当作「系统装了 LibreOffice」（available），让设置页有内容可演示。
    return {
      available: true, state: 'ok', source: 'system', bin: '/mock/soffice', version: 'system',
      platform: 'darwin-arm64', sizeBytes: 0, license: 'MPL-2.0 / LGPL-3.0（混合）',
      platforms: [
        { id: 'darwin-arm64', os: 'darwin', arch: 'arm64', supply: 'kit', sizeBytes: 412 << 20, license: 'MPL-2.0 / LGPL-3.0（混合）' },
        { id: 'linux-x64', os: 'linux', arch: 'amd64', supply: 'system', sizeBytes: 0, license: 'MPL-2.0 / LGPL-3.0（混合）' },
      ],
      pinnedVersion: '24.8.7-1',
    }
  }

  async externalSkillsStatus(): Promise<ExternalSkillsStatus> {
    // 浏览器 mock 模拟「两个外部工具目录均存在」的可用状态，便于设置页演示。
    return {
      enabled: true,
      sources: [
        { name: 'codex', root: '/mock/.codex', skills_dir: '/mock/.codex/skills', root_exists: true, skills_dir_exists: true, skill_count: 2 },
        { name: 'claude', root: '/mock/.claude', skills_dir: '/mock/.claude/skills', root_exists: true, skills_dir_exists: true, skill_count: 1 },
      ],
    }
  }

  async importExternalSkills(): Promise<{ ok: boolean; result?: ExternalSkillsImportResult; error?: string }> {
    return {
      ok: true,
      result: {
        status: await this.externalSkillsStatus(),
        imported: [
          { source: 'codex', name: 'code-review', target: '/mock/.agents/skills/code-review' },
          { source: 'claude', name: 'doc-writer', target: '/mock/.agents/skills/doc-writer' },
        ],
      },
    }
  }

  // mock：无法弹系统「选择应用程序」对话框，返回固定演示 App（验证 UI 选择流程）。
  async pickApp(): Promise<{ name: string; bundleId?: string } | null> {
    return { name: 'Calculator', bundleId: 'com.apple.Calculator' }
  }
  async settingsSet(patch: Partial<AppSettings>): Promise<{ ok: boolean; error?: string; settings?: AppSettings }> {
    const cur = this.settings()
    const provider: AppSettings['provider'] = { ...cur.provider }
    for (const [k, v] of Object.entries(patch.provider ?? {})) {
      if (k === 'active') provider.active = v as string
      else if (isValidProviderName(k)) provider[k] = { ...((cur.provider[k] as ProviderCfg | undefined) ?? {}), ...(v as ProviderCfg) }
    }
    const next: AppSettings = { ...cur, ...patch, provider }
    this.saveSettings(next)
    return { ok: true, settings: next }
  }
  // mock：浏览器直连 OpenAI 兼容端点（无 CORS 保护；仅开发调试用，真实走 Electron 主进程）
  async sttTranscribe(audio: ArrayBuffer, mimeType: string): Promise<{ ok: boolean; text?: string; error?: string }> {
    const stt = this.settings().stt
    const baseUrl = (stt?.base_url ?? '').trim().replace(/\/+$/, '')
    const model = (stt?.model ?? '').trim()
    const apiKey = (stt?.api_key ?? '').trim()
    if (!baseUrl || !model || !apiKey) return { ok: false, error: '语音模型未配置' }
    try {
      const fd = new FormData()
      const ext = mimeType.includes('webm') ? 'webm' : mimeType.includes('ogg') ? 'ogg' : 'wav'
      fd.append('file', new Blob([audio], { type: mimeType }), `recording.${ext}`)
      fd.append('model', model)
      const res = await fetch(`${baseUrl}/audio/transcriptions`, {
        method: 'POST',
        headers: { Authorization: `Bearer ${apiKey}` },
        body: fd,
      })
      if (!res.ok) return { ok: false, error: `转写失败（HTTP ${res.status}）` }
      const data = (await res.json().catch(() => null)) as { text?: string } | null
      const text = (data?.text ?? '').trim()
      return text ? { ok: true, text } : { ok: false, error: '转写结果为空' }
    } catch (e) {
      return { ok: false, error: e instanceof Error ? e.message : String(e) }
    }
  }
  async providerSave(p: ProviderSaveInput): Promise<{ ok: boolean; hasKey?: boolean; error?: string }> {
    if (!isValidProviderName(p.provider)) return { ok: false, error: '无效 provider 名称' }
    if (p.active && !isValidProviderName(p.active)) return { ok: false, error: '无效 provider 名称' }
    const cur = this.settings()
    if (p.active) cur.provider.active = p.active
    const pc = (cur.provider[p.provider] as ProviderCfg | undefined) ?? { base_url: '', models: {}, max_tokens: {}, protocol: 'chat_completions', input_types: {}, auth_type: 'api_key' }
    delete pc.deleted // 重新保存 = 重新启用（对齐 electron provider:save）
    // 显示名（2026-11）：空串 = 清除字段（回内置名/id）——与 electron provider:save 一致
    if (typeof p.label === 'string') {
      const label = p.label.trim()
      if (label) pc.label = label.slice(0, 64)
      else delete pc.label
    }
    if (p.base_url) pc.base_url = p.base_url
    if (p.openai_compat && typeof p.openai_compat === 'object') pc.openai_compat = p.openai_compat
    if (p.protocol === 'chat_completions' || p.protocol === 'responses' || p.protocol === 'anthropic') pc.protocol = p.protocol
    if (p.models) pc.models = p.models
    if (p.max_tokens) pc.max_tokens = p.max_tokens
    if (p.prices) pc.prices = p.prices // 每模型价表覆盖（USD/1M tokens）——与 electron provider:save 一致
    if (p.input_types) pc.input_types = p.input_types // 模型输入类型（图片门控）——与 electron provider:save 一致
    if (p.auth_type === 'api_key' || p.auth_type === 'oauth') pc.auth_type = p.auth_type // OAuth 鉴权方式——与 electron provider:save 一致
    // usage 口径标注：bool = 写；显式 null = 清除（回自动）——与 electron provider:save 一致
    if (p.usage_input_includes_cache === true || p.usage_input_includes_cache === false) pc.usage_input_includes_cache = p.usage_input_includes_cache
    else if (p.usage_input_includes_cache === null) delete pc.usage_input_includes_cache
    if (p.cache_ttl_1h === true || p.cache_ttl_1h === false) pc.cache_ttl_1h = p.cache_ttl_1h
    else if (p.cache_ttl_1h === null) delete pc.cache_ttl_1h
    // mock 不落真实盘：settings 里保留 api_key 让旧 mock 数据自洽；同时记一份「keys.json 替身」，
    // 供 providerKey()/runCardTest 使用（真实主进程只写 keys.json，不写 settings）。
    if (p.api_key) {
      pc.api_key = p.api_key
      this.setKeyValue(p.provider, p.api_key)
    } else if (p.api_key === null) {
      delete pc.api_key
      this.setKeyValue(p.provider, '')
    }
    cur.provider[p.provider] = pc
    this.saveSettings(cur)
    if (p.api_key) this.setHasKey(p.provider, true)
    else if (p.api_key === null) this.setHasKey(p.provider, false)
    return { ok: true, hasKey: this.hasKeys()[p.provider] ?? false }
  }
  async providerRemove(provider: string): Promise<{ ok: boolean; error?: string }> {
    if (!isValidProviderName(provider)) return { ok: false, error: '无效 provider 名称' }
    const cur = this.settings()
    // 内置 5 家：与 electron provider:remove 一致 —— deleted 标记（重启不复活，保留默认值供重新添加）
    if ((MOCK_BUILTIN_PROVIDERS as readonly string[]).includes(provider)) {
      const pc = cur.provider[provider]
      const cfg = pc && typeof pc !== 'string' ? pc : ({} as ProviderCfg)
      cur.provider[provider] = {
        base_url: cfg.base_url ?? '', models: cfg.models ?? {}, max_tokens: cfg.max_tokens ?? {},
        protocol: cfg.protocol ?? 'chat_completions', openai_compat: cfg.openai_compat,
        input_types: cfg.input_types ?? {}, prices: cfg.prices,
        auth_type: cfg.auth_type ?? 'api_key',
        ...(cfg.api_key ? { api_key: cfg.api_key } : {}),
        deleted: true,
      } as ProviderCfg
    } else {
      delete cur.provider[provider]
    }
    if (cur.provider.active === provider) cur.provider.active = 'deepseek'
    this.saveSettings(cur)
    this.setKeyValue(provider, '')
    if (this.hasKeys()[provider]) this.setHasKey(provider, false)
    return { ok: true }
  }
  async providerKeyStatus(provider: string): Promise<boolean> {
    return this.hasKeys()[provider] ?? false
  }
  // 与 electron provider:key 对齐：只取一把 key（本地测试/改名用），不预填表单。
  async providerKey(provider: string): Promise<string> {
    const stored = this.keyValues()[provider]
    if (stored) return stored
    const pc = this.settings().provider[provider] as ProviderCfg | undefined
    return pc?.api_key ?? ''
  }
  // 与 electron provider:copy-key 对齐：console 改名时把 key 搬到新 id。
  async providerCopyKey(from: string, to: string): Promise<{ ok: boolean; copied?: boolean; error?: string }> {
    if (!isValidProviderName(from) || !isValidProviderName(to)) return { ok: false, error: '无效 provider 名称' }
    const key = await this.providerKey(from)
    if (!key) return { ok: true, copied: false }
    this.setKeyValue(to, key)
    this.setHasKey(to, true)
    return { ok: true, copied: true }
  }
  // OAuth 订阅登录（2026-08 P2）：mock 环境用本地模拟（localStorage 标记登录态）。
  async oauthLogin(provider: string): Promise<{ ok: boolean; error?: string }> {
    // 模拟登录成功：记录 oauth 登录态
    const cur = this.settings()
    const pc = (cur.provider[provider] as ProviderCfg | undefined) ?? { base_url: '', models: {}, max_tokens: {} }
    pc.auth_type = 'oauth'
    cur.provider[provider] = pc
    this.saveSettings(cur)
    this.setHasKey(provider, true) // mock 视 OAuth 登录 = 已配置
    return { ok: true }
  }
  async oauthLogout(provider: string): Promise<{ ok: boolean; error?: string }> {
    const cur = this.settings()
    const pc = (cur.provider[provider] as ProviderCfg | undefined)
    if (pc) {
      pc.auth_type = 'api_key'
      cur.provider[provider] = pc
      this.saveSettings(cur)
    }
    this.setHasKey(provider, false)
    return { ok: true }
  }
  async oauthStatus(provider: string): Promise<OAuthStatus> {
    const pc = this.settings().provider[provider] as ProviderCfg | undefined
    const loggedIn = pc?.auth_type === 'oauth'
    return { provider, logged_in: loggedIn, supports_oauth: true, source: loggedIn ? 'oauth' : undefined }
  }
  async oauthPromptAnswer(provider: string, value: string, requestId?: string): Promise<{ ok: boolean; error?: string }> {
    return { ok: true } // mock：直接接受
  }
  async mcpSave(servers: Record<string, MCPServerCfg>): Promise<{ ok: boolean; error?: string }> {
    const cur = this.settings()
    cur.mcpServers = servers
    this.saveSettings(cur)
    return { ok: true }
  }

  // —— @ 引用文件系统（浏览器 mock：虚拟目录树，对齐 Electron 主进程 fs 返回形状）——
  async fsList(dir: string): Promise<{ ok: boolean; path: string; entries: { name: string; path: string; isDir: boolean; size?: number }[]; error?: string }> {
    const entries = mockFsChildren(dir)
    if (!entries) return { ok: false, path: dir, entries: [], error: 'mock 无此目录' }
    return { ok: true, path: dir, entries }
  }

  async fsReadRef(req: { path: string; workspace: string }): Promise<{ ok: boolean; content?: string; error?: string }> {
    const target = String(req?.path ?? '')
    if (!mockIsFile(target) && !mockIsDir(target)) return { ok: false, error: `mock 文件/目录不存在: ${target}` }
    const ws = String(req?.workspace ?? '')
    const rel = (abs: string) => {
      const r = abs.startsWith(ws + '/') ? abs.slice(ws.length) : abs
      return r && !r.startsWith('/') ? './' + r : r
    }
    if (mockIsDir(target)) {
      const lines = mockFsChildren(target)
        ?.filter((e) => !e.isDir)
        .map((e) => '  ' + rel(e.path)) ?? []
      return { ok: true, content: `Dir: ${rel(target)}\nFiles:\n` + (lines.length ? lines.join('\n') : '  (空目录)') }
    }
    const name = target.split('/').pop() ?? ''
    const content = (MOCK_FILES[name] ?? [`mock ${name}`]).join('\n')
    return { ok: true, content: `FilePath: ${rel(target)}\nFileContent:\n${content}` }
  }

  // 与 fsReadRef 同类（渲染进程给路径、主进程读盘），但只读图片、回 data URL 给 <img> 用。
  // 刻意**不**查虚拟文件树是否存在该路径：图片是预览的附属资源，e2e 关心的是「<img> 能不能
  // 拿到可渲染的 data URL」，而不是 mock 里有没有这个文件（存在性/敏感目录判定是真实主进程的事）。
  // 图片一律回同一张 SVG（含 .png 请求）：浏览器按 data URL 的 mime 解析，不看路径扩展名，
  // 这样每种图片扩展名在 e2e 里都拿到**同一尺寸**可测量。
  // 固定 120×40 是给 e2e 的锚点（断言 naturalWidth），别改。
  async fsReadImage(req: { path: string; workspace: string }): Promise<{ ok: boolean; dataUrl?: string; mime?: string; error?: string }> {
    const target = String(req?.path ?? '')
    const ext = (target.split('.').pop() ?? '').toLowerCase()
    if (!target.includes('.') || !MOCK_IMAGE_EXTS.has(ext)) return { ok: false, error: `不是图片文件: ${target}` }
    const name = target.split('/').pop() ?? ''
    const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="120" height="40"><rect width="120" height="40" fill="#d97a66"/><text x="8" y="26" font-size="14" fill="#ffffff">${name}</text></svg>`
    const mime = 'image/svg+xml'
    // utf8 → base64：文件名可能是中文，btoa 直接吃非 Latin-1 字符会炸。
    const b64 = btoa(Array.from(new TextEncoder().encode(svg), (b) => String.fromCharCode(b)).join(''))
    return { ok: true, dataUrl: `data:${mime};base64,${b64}`, mime }
  }

  // 办公文档字节通道（docx/pptx/xlsx）：浏览器 mock 没有主进程读盘能力，也**不伪造**
  // 一份假文档（假数据会让 e2e 误以为渲染成功）。办公预览的真实验收在 Electron 原生 e2e。
  async fsReadBinary(req: { path: string; workspace: string }): Promise<{ ok: boolean; dataUrl?: string; mime?: string; error?: string }> {
    return { ok: false, error: `浏览器预览模式没有办公文件字节通道（fs:read-binary）：${String(req?.path ?? '')}` }
  }

  async pickFsFile(): Promise<string | null> {
    return '/mock/workspace/auth.go'
  }

  // 多选（mock）：两个路径 —— 覆盖「添加文件」多选批量入 docRefs 的路径。
  async pickFsFiles(): Promise<string[]> {
    return ['/mock/workspace/auth.go', '/mock/workspace/README.md']
  }

  async pickFsDir(): Promise<string | null> {
    return '/mock/workspace/src'
  }

  // 浏览器 mock 无真实路径：给可读的假路径（覆盖「文档附件」全链路 UI）。
  // 空串语义（非磁盘文件）在 mock 下无法复现，浏览器 e2e 需要时注入 fake host api。
  getPathForFile(file: File): string {
    return '/mock/' + (file.name || 'file')
  }

  async fsStat(p: string): Promise<{ ok: boolean; size?: number; isFile?: boolean; error?: string }> {
    const path = String(p ?? '').replace(/\/+$/, '')
    const name = path.split('/').pop() ?? ''
    if (mockIsFile(path)) return { ok: true, size: (MOCK_FILES[name] ?? []).join('\n').length, isFile: true }
    if (mockIsDir(path)) return { ok: true, size: 0, isFile: false }
    // getPathForFile 造出的 /mock/<name> 不在虚拟树里：给一个**确定性**的假体积，
    // 让附件条的「文件名 + 大小」分支在浏览器里能被完整渲染/断言（不是静默 0）。
    if (path.startsWith('/mock/')) return { ok: true, size: 1024 * (1 + (name.length % 9)), isFile: true }
    return { ok: false, error: `mock 路径不存在: ${p}` }
  }

  // —— 文件树写操作（浏览器 mock：改内存树，让 e2e 能断言「真的搬过去了」）——
  // 返回形状与真实主进程一致（ok/path/error/code），所以左栏的整套交互在 mock 下可完整走通。
  async fsRename(req: { workspace: string; path: string; name: string }) {
    return mockOpRename(req)
  }
  async fsMove(req: { workspace: string; src: string; destDir: string }) {
    return mockOpMove(req)
  }
  async fsMkdir(req: { workspace: string; dir: string; name: string }) {
    return mockOpCreate(req, 'dir')
  }
  async fsCreateFile(req: { workspace: string; dir: string; name: string }) {
    return mockOpCreate(req, 'file')
  }
  async fsDuplicate(req: { workspace: string; path: string }) {
    return mockOpDuplicate(req)
  }
  async fsTrash(req: { workspace: string; path: string }) {
    return mockOpTrash(req)
  }
  async fsCopy(req: { workspace: string; src: string; destDir: string }) {
    return mockOpCopy(req)
  }
  async fsImport(req: { workspace: string; destDir: string; sources: string[] }) {
    return mockOpImport(req)
  }

  // —— 产物管理页（§14.15）：五条命令的浏览器版。写动作改内存版本库，读动作按
  // q/type/sort/limit 真过滤真排序 —— 页面上的搜索/排序/删除在 mock 下就是可验的。 ——
  async artifactList(req: ArtifactListRequest): Promise<ArtifactListReply> {
    return mockArtifactList(req)
  }
  async artifactGet(req: { workspace?: string; id: string; version?: number }): Promise<ArtifactGetReply> {
    return mockArtifactGet(req)
  }
  async artifactPreview(req: { workspace: string; id: string; version?: number; entry?: string }): Promise<ArtifactPreviewReply> {
    return mockArtifactPreview(req)
  }
  // 白板（mock）：浏览器档返回一份最小场景，保存只推进版本号；桌面档由 bridge 负责。
  async artifactWhiteboardGet(req: { workspace: string; id: string; version?: number }) {
    return {
      ok: true, id: req.id, version: req.version && req.version > 0 ? req.version : 1,
      versionId: 'mock-whiteboard', entry: 'artifacts/mock/whiteboard.json',
      scene: {
        schema: 1, title: 'Mock 白板', subtitle: '浏览器档',
        elements: [{ id: 'n1', type: 'card', x: 40, y: 60, w: 220, h: 120, title: '卡片', body: 'mock' }],
        arrows: [],
      },
    }
  }
  async artifactWhiteboardSave(req: { workspace: string; id: string; baseVersion?: number; scene: Record<string, unknown> }) {
    return { ok: true, version: (req.baseVersion ?? 0) + 1, versionId: 'mock-whiteboard-next', entry: 'artifacts/mock/whiteboard.json' }
  }
  // Board（mock）：浏览器档返回一份最小 BoardDoc，保存只推进版本号；桌面档由 bridge 负责。
  async artifactBoardGet(req: { workspace: string; id: string; version?: number }) {
    return {
      ok: true, id: req.id, version: req.version && req.version > 0 ? req.version : 1,
      versionId: 'mock-board', entry: 'artifacts/mock/board.json',
      board: {
        schema: 1, title: 'Mock Board',
        viewport: { x: 0, y: 0, k: 1 },
        nodes: [{ id: 'n1', kind: 'card', frame: { x: 40, y: 60, w: 220, h: 120 }, title: '卡片', body: 'mock' }],
        edges: [],
      },
    }
  }
  async artifactBoardSave(req: { workspace: string; id: string; baseVersion?: number; board: Record<string, unknown> }) {
    return { ok: true, version: (req.baseVersion ?? 0) + 1, versionId: 'mock-board-next', entry: 'artifacts/mock/board.json' }
  }
  // Board 复制（P1-10，mock）：浏览器档不写盘，但**形状与桌面档一致**（新 id / 新 entry /
  // v1），所以「复制画板 → 打开新板」这条 UI 链路在浏览器里也能真跑一遍。
  async artifactBoardDuplicate(req: { workspace: string; id: string; board?: Record<string, unknown>; title?: string; entry?: string }) {
    if (!req || !req.id) return { ok: false, error: '缺少 id', code: 'BAD_REQUEST' }
    const title = (req.title ?? '').trim() || 'Mock Board copy'
    return {
      ok: true,
      id: `${req.id}-copy`,
      entry: req.entry || 'artifacts/mock/board-copy/board.json',
      title,
      version: 1,
      versionId: 'mock-board-copy',
    }
  }
  // 新建画布（多画布 MVP，mock）：与桌面档同形（新 id / 新 entry / v1）。序号让连续
  // 新建拿到不同入口（board、board-2…），"画布切换器里出现第二块板"在浏览器里也能验。
  async artifactBoardCreate(req: { workspace: string; title?: string; board?: Record<string, unknown> }) {
    return mockBoardCreate(req)
  }
  // Board 导出（mock）：浏览器档不写盘，但**形状与桌面档一致**（path/bytes/code），
  // 所以顶栏「导出」的忙碌态、成功 toast、失败分支在浏览器里都能真跑一遍。
  // 路径口径刻意与主进程的 HAI_E2E 分支相同：`<ws>/exports/board-<id>-v<N>.<ext>`。
  async boardExport(req: BoardExportRequest): Promise<BoardExportReply> {
    if (!req || typeof req.workspace !== 'string' || !req.workspace) {
      return { ok: false, error: '缺少工作区', code: 'BAD_REQUEST' }
    }
    if (req.format !== 'json' && req.format !== 'png' && req.format !== 'pdf') {
      return { ok: false, error: `不支持的导出格式 ${String(req.format)}`, code: 'BAD_REQUEST' }
    }
    // 每种格式的**必需载荷**：缺了就报错，不许写出一份空文件充数。
    if (req.format === 'json' && !req.board) return { ok: false, error: '缺少 board 文档', code: 'BAD_REQUEST' }
    if (req.format === 'pdf' && !req.html) return { ok: false, error: '缺少 PDF HTML', code: 'BAD_REQUEST' }
    if (req.format === 'png' && !req.rect) return { ok: false, error: '缺少截图矩形', code: 'BAD_REQUEST' }
    const version = req.version && req.version > 0 ? Math.floor(req.version) : 0
    const bytes = req.format === 'json'
      ? JSON.stringify(req.board).length
      : req.format === 'pdf'
        ? (req.html ?? '').length
        : Math.round((req.rect?.width ?? 0) * (req.rect?.height ?? 0) * 3)
    return {
      ok: true,
      path: `${req.workspace.replace(/\/+$/, '')}/exports/board-${req.id}-v${version || 1}.${req.format}`,
      bytes,
    }
  }
  // 导出（mock）：浏览器档不真写盘，返回一条可断言的路径（前端据此弹"已导出"toast）。
  // 错误码路径用一个显式的假 id 触发，便于 e2e 验"失败不静默"。
  async artifactExport(req: { workspace: string; id: string; version?: number; format: string }): Promise<ArtifactExportReply> {
    const rec = mockArtifactRecords().get(req.id)
    if (!rec) return { ok: false, error: `产物不存在：${req.id}`, code: 'NOT_FOUND' }
    if (!['html', 'markdown', 'zip'].includes(req.format)) {
      return { ok: false, error: `不支持的导出格式 ${req.format}`, code: 'UNSUPPORTED' }
    }
    const ext = req.format === 'markdown' ? 'md' : req.format
    const version = req.version && req.version > 0 ? req.version : rec.item.latest
    return {
      ok: true,
      // 导出落在全局根的 exports/（不再是 `<ws>/.artifacts/exports`）：产物源码与版本库
      // 都在全局库，导出物跟着走，跨工作区的条目才有同一个落点。
      path: `${MOCK_ARTIFACT_ROOT}/exports/${rec.item.title}-v${version}.${ext}`,
      bytes: 1024,
      warnings: req.format === 'markdown' ? ['外链图片未内联（有损转换）'] : [],
    }
  }
  // 选区上报（mock）：浏览器档没有预览宿主，也就没有页面选区来源；但 Composer 的 chip
  // 删除/清空仍会调到这里 —— 记进内存，让 e2e 能断言"删除 chip 真的上报了 replace"。
  async artifactSelectionSet(req: { session_id: string; workspace?: string; refs: Record<string, unknown>[]; replace?: boolean }): Promise<ArtifactWriteReply> {
    mockArtifactSelections.set(req.session_id, { refs: req.refs, replace: req.replace === true })
    return { ok: true }
  }
  async artifactCover(req: { workspace: string; id: string; version?: number; force?: boolean }): Promise<ArtifactCoverReply> {
    return mockArtifactCover(req)
  }
  async artifactRename(req: { workspace: string; id: string; title: string }): Promise<ArtifactWriteReply> {
    return mockArtifactRename(req)
  }
  async artifactDelete(req: { workspace: string; id: string; deleteFiles?: boolean }): Promise<ArtifactWriteReply> {
    return mockArtifactDelete(req)
  }
  // Design Mode 的求值/截图（§17.9）：浏览器档**没有**产物预览视图（预览是 Electron 的
  // WebContentsView），所以按能力缺失回 UNSUPPORTED —— 与 pty/xlsx 那几条同一口径。
  // 绝不假成功：inspector 拿到一张假图或假的 style 比拿到"不可用"危险得多。
  async artifactEvaluate(): Promise<ArtifactEvalReply> {
    return { ok: false, error: '浏览器预览模式不支持页面求值（需桌面端）', code: 'UNSUPPORTED' }
  }
  async artifactCapture(): Promise<ArtifactCaptureReply> {
    return { ok: false, error: '浏览器预览模式不支持预览截图（需桌面端）', code: 'UNSUPPORTED' }
  }
  // 设计模式「直接操作」（D2-A）：浏览器档没有预览视图，也就没有 data-src / 源码改稿
  // 的能力 —— 与上面两条同一口径，如实回 UNSUPPORTED，绝不假装改成功。
  async artifactDesignApply(): Promise<ArtifactDesignApplyReply> {
    return { ok: false, error: '浏览器预览模式不支持直接改稿（需桌面端）', code: 'UNSUPPORTED' }
  }

  // 右栏终端（mock）：浏览器探针里既没有 PTY 也没有桥的 WS 端点 —— 三条一律给失败结果并
  // 说明原因。比「假成功后连不上」更诚实：面板会显示「终端仅在桌面端可用」，不会卡在转圈。
  // [recovered] 依据 docs/TERMINAL_MODULE_SWEEP.md §3.3
  async ptyCreate(): Promise<PtyCreateResult> {
    return { ok: false, error: '终端仅在桌面端可用' }
  }

  async ptyTicket(): Promise<PtyTicketResult> {
    return { ok: false, error: '终端仅在桌面端可用' }
  }

  async ptyClose(): Promise<PtyCloseResult> {
    return { ok: false, error: '终端仅在桌面端可用' }
  }

  /** 画布会话绑定（artifactId → sid）：与 bridge 的 canvas_sessions.json 同语义，mock 进内存。 */
  private canvasBindings = new Map<string, string>()

  private genSid(wsPath: string, n: number): string {
    return `mock-${wsPath.split('/').pop() || 'ws'}-${n}`
  }

  private nextTitle(): string {
    return MOCK_TITLES[this.titleIdx++ % MOCK_TITLES.length]
  }

  // 会话运行态（惰性创建；key = session_id，与 store views 路由一致）
  private state(sid: string): MockRunState {
    let st = this.states.get(sid)
    if (!st) {
      st = { id: sid, busy: false, askQueue: [], pendingApproval: null, pendingQuestion: null, lastAnswers: [], runSeq: 1, mode: 'auto', stopped: false }
      this.states.set(sid, st)
    }
    return st
  }

  // 命令归属会话：payload.session_id 优先（并行会话路由的锚），缺省回退当前活跃会话
  private cmdSid(cmd: BridgeCommand): string {
    const sid = cmd.payload?.session_id
    return typeof sid === 'string' && sid ? sid : this.sid
  }

  onEvent(cb: Emit): () => void {
    this.cbs.add(cb)
    return () => {
      this.cbs.delete(cb) // 只移除自己的回调
    }
  }
  onExit(_cb: (info: BridgeExitInfo) => void): () => void {
    return () => undefined
  }
  // hub:// 深链：浏览器 mock 没有 OS 协议处理器，用 `hub:deep-link` DOM 事件模拟。
  // 调试/Playwright 可这样触发：
  //   window.dispatchEvent(new CustomEvent('hub:deep-link', { detail: 'hub://group/<id>?seq=N' }))
  // 这样 mount/深链的竞态（复审 B1）能在真实 React 树里复现，而不只是 store 单测。
  onHubDeepLink(cb: (url: string) => void): () => void {
    if (typeof window === 'undefined' || typeof window.addEventListener !== 'function') return () => undefined
    const listener = (event: Event): void => {
      const url = (event as CustomEvent<unknown>).detail
      if (typeof url === 'string' && url) cb(url)
    }
    window.addEventListener('hub:deep-link', listener)
    return () => window.removeEventListener('hub:deep-link', listener)
  }
  takeHubDeepLinks(): Promise<string[]> {
    return Promise.resolve([])
  }

  send(cmd: BridgeCommand): Promise<{ ok: boolean; error?: string }> {
    const ws = cmd.payload?.workspace
    if (typeof ws === 'string' && ws) this.ws = ws
    switch (cmd.type) {
      case 'list': {
        const wsPath = this.ws
        this.respond(cmd, { sessions: this.sessions.get(wsPath) ?? [] })
        break
      }
      case 'plugin_projects_list': {
        // 虚拟 Project（插件分组）：mock 回执形状与真 bridge 的 data.projects 一致。
        // dev 联调开关（与 mock.loadDelayMs 同风格，默认「一个插件都没装」）：
        //   localStorage.setItem('mock.pluginProjects', JSON.stringify([
        //     { path: '/x/.go-code/plugin-sessions/alpha/home', name: 'PDF 阅读器', pluginId: 'alpha',
        //       icon: '📕', installed: true, sessions: [{ id: 'ps-1', title: '翻译草稿' }] },
        //   ]))
        // 条目里的 sessions 会被塞进 mock 的会话表 → 之后的 list 能水合出来内容。
        let projects: unknown[] = []
        try {
          const raw = globalThis.localStorage?.getItem('mock.pluginProjects') ?? ''
          const parsed: unknown = raw ? JSON.parse(raw) : []
          if (Array.isArray(parsed)) projects = parsed
        } catch {
          /* 坏数据按「没有插件」处理（与真 bridge 回执失败时前端保留旧分组同一取舍） */
        }
        for (const item of projects) {
          const o = item as { path?: unknown; sessions?: unknown }
          const p = typeof o?.path === 'string' ? o.path : ''
          if (!p || !Array.isArray(o.sessions)) continue
          this.sessions.set(p, normalizeMockSessions(o.sessions))
        }
        this.respond(cmd, { projects })
        break
      }
      case 'canvas_session': {
        // 画布/产物会话（与 bridge 的 canvas_session 同形）：一个产物 = 一个会话。
        // 浏览器 mock 里也必须有这条，否则 dev 下画布 Ask 永远拿不到会话，
        // 而"会话归属"恰恰是最容易悄悄退回项目会话的一处。
        const wsPath = this.ws
        const artifactId = String((cmd.payload?.artifact_id as string) ?? '')
        if (!artifactId) {
          this.respondCode(cmd, 'artifact_id 为空（画布会话必须绑定产物）', 'BAD_REQUEST')
          break
        }
        const title = String((cmd.payload?.title as string) ?? '') || '画布会话'
        const list = this.sessions.get(wsPath) ?? []
        let sid = this.canvasBindings.get(artifactId) ?? ''
        let sess = sid ? list.find((x) => x.id === sid) : undefined
        let created = false
        if (!sess) {
          sid = this.genSid(wsPath, list.length + 1)
          sess = { id: sid, title, canvas_artifact: artifactId }
          this.sessions.set(wsPath, [...list, sess])
          this.canvasBindings.set(artifactId, sid)
          created = true
        } else {
          sess.title = title
          sess.canvas_artifact = artifactId
        }
        this.respond(cmd, {
          session_id: sid,
          workspace: wsPath,
          title,
          created,
          replaced: false,
          sessions: this.sessions.get(wsPath) ?? [],
        })
        break
      }
      case 'new_session': {
        const wsPath = this.ws
        const list = this.sessions.get(wsPath) ?? []
        const id = String(cmd.payload?.id ?? '')
        const existing = id ? list.find((s) => s.id === id) : undefined
        const wasLive = Boolean(existing && this.states.has(existing.id))
        let sess: MockSess
        if (existing) {
          sess = existing // 恢复已有会话（切项目/切会话）
        } else {
          sess = { id: id || this.genSid(wsPath, list.length + 1), title: this.nextTitle() }
          this.sessions.set(wsPath, [...list, sess])
        }
        this.sid = sess.id
        // 主对话分页（2026-10-20）：真 bridge 在带 blocks_limit 时只回最近一屏，
        // 并给出 blocks_total / blocks_cursor / blocks_has_more。mock 没有真实
        // checkpoint 历史，但必须**如实**回这三态 —— 否则 dev 下滚到顶永远不触发
        // 「加载更早」，这条路径根本没法验证（而它正是最容易出错的地方）。
        //
        // 只对「已存在的会话」给分页态：全新空会话没有历史，谎报 hasMore 会让
        // UI 显示一个点了没反应的按钮。
        const blocksLimit = Number(cmd.payload?.blocks_limit ?? 0) || 0
        const resp: Record<string, unknown> = {
          session_id: sess.id,
          sessions: this.sessions.get(wsPath) ?? [sess],
          todos: [],
          live: wasLive,
        }
        if (blocksLimit > 0) {
          // 与 blocks_page 的 mock 总量保持一致（2000），首屏 = 最新 200 条。
          const total = 2000
          resp.blocks_total = total
          resp.blocks_cursor = total - 200 + 1 // 首屏最早块的 id
          resp.blocks_has_more = true
        }
        // 骨架屏联调开关（仅 mock）：mock 是同步响应，骨架屏永远来不及出现。
        // 用 localStorage 注入一个人为延迟，就能在 dev 下验证
        // 「延迟出现 / 最短展示 / 退场交叉淡化」整条动效链。
        //
        //   localStorage.setItem('mock.loadDelayMs', '800')   // 860ms 真实加载感
        //   localStorage.setItem('mock.loadDelayMs', '130')   // 边界：10ms 闪退
        //   localStorage.removeItem('mock.loadDelayMs')       // 恢复同步
        let delayMs = 0
        try {
          delayMs = Number(globalThis.localStorage?.getItem('mock.loadDelayMs') ?? 0) || 0
        } catch {
          /* localStorage 不可用（隐私模式等）：保持 0 = 同步响应 */
        }
        if (delayMs > 0) {
          setTimeout(() => this.respond(cmd, resp), delayMs)
        } else {
          this.respond(cmd, resp)
        }
        break
      }
      case 'delete_session': {
        // 删除会话（mock：内存摘除 + session_closed 事件；真 bridge 另删磁盘日志）
        const wsPath = this.ws
        const sid = String((cmd.payload?.session_id as string) ?? '')
        const list = this.sessions.get(wsPath) ?? []
        this.sessions.set(wsPath, list.filter((s) => s.id !== sid))
        this.states.delete(sid) // 摘除运行态（脚本推进/队列一并丢弃）
        // 画布会话被删 = 绑定作废（与 bridge 的 delete_session 同一语义）。
        for (const [artifactId, boundSid] of this.canvasBindings) {
          if (boundSid === sid) this.canvasBindings.delete(artifactId)
        }
        if (sid) this.emit({ event_type: 'session_closed', session_id: sid, timestamp: ts() })
        this.respond(cmd, { sessions: this.sessions.get(wsPath) ?? [] })
        break
      }
      case 'delete_workspace': {
        // 删除工作区（mock：内存摘除；真 bridge 另删 {ws}/.go-code 下的 skills.json 元数据，保留用户文件与项目配置）
        this.sessions.delete(this.ws)
        this.respond(cmd, {})
        break
      }
      case 'ask': {
        const sid = this.cmdSid(cmd)
        const text = String((cmd.payload?.text as string) || '')
        this.respond(cmd, {})
        this.ask(sid, text)
        break
      }
      case 'ask_batch': {
        // 客户端暂存队列一次性批量推送：每条消息 = 内容块数组（text/image），取各 text 块文本喂入
        const sid = this.cmdSid(cmd)
        const msgs = Array.isArray(cmd.payload?.messages) ? (cmd.payload.messages as Record<string, unknown>[]) : []
        const texts: string[] = []
        for (const m of msgs) {
          const blocks = Array.isArray(m?.content) ? (m.content as Record<string, unknown>[]) : []
          const t = blocks.filter((b) => b && b.type === 'text').map((b) => String(b.content)).join('\n').trim()
          if (t) texts.push(t)
        }
        this.respond(cmd, {})
        if (texts.length) this.askBatch(sid, texts)
        break
      }
      case 'approve': {
        const sid = this.cmdSid(cmd)
        const st = this.state(sid)
        const ok = Boolean(cmd.payload?.approve)
        this.respond(cmd, {})
        if (st.pendingApproval && ok) {
          const runId = st.pendingApproval.runId
          this.emit({
            event_type: 'tool_run_end', session_id: sid, id: st.pendingApproval.id, run_id: runId,
            name: 'edit_file', result: 'edited (+5 -0)', is_error: false,
            diff: { path: 'auth.go', added: 5, removed: 0, unified: EDIT_DIFF }, timestamp: ts(),
          })
          st.pendingApproval = null
          this.after(240, () => this.postApproval(sid, runId), sid)
        } else if (st.pendingApproval) {
          const runId = st.pendingApproval.runId
          this.emit({ event_type: 'tool_run_end', session_id: sid, id: st.pendingApproval.id, run_id: runId, name: 'edit_file', result: 'user rejected the edit (approval denied)', is_error: true, timestamp: ts() })
          st.pendingApproval = null
          this.after(200, () => this.postApproval(sid, runId), sid)
        }
        break
      }
      case 'answer_question': {
        // 用户回答 ask_user 提问批次：一次命令注入整批 → 工具结束（解阻）→ 继续执行
        const sid = this.cmdSid(cmd)
        const st = this.state(sid)
        const batchId = String((cmd.payload?.batch_id as string) || '')
        const answers = Array.isArray(cmd.payload?.answers)
          ? (cmd.payload?.answers as { question_id?: unknown; answer?: unknown }[]).map((a) => ({ questionId: String(a.question_id ?? ''), answer: String(a.answer ?? '') }))
          : []
        this.respond(cmd, {})
        if (st.pendingQuestion && batchId === st.pendingQuestion.batchId) {
          const runId = st.pendingQuestion.runId
          st.lastAnswers = answers
          const summary = answers.map((a) => a.answer).filter(Boolean).join('；') || '（全部跳过）'
          this.emit({ event_type: 'tool_run_end', session_id: sid, id: st.pendingQuestion.toolId, run_id: runId, name: 'ask_user', result: `用户回答：${summary}`, is_error: false, timestamp: ts() })
          st.pendingQuestion = null
          this.after(220, () => this.postQuestion(sid, runId), sid)
        }
        break
      }
      case 'interrupt': {
        const sid = this.cmdSid(cmd)
        this.state(sid).stopped = true
        this.respond(cmd, {})
        break
      }
      case 'promote_task': {
        // 运行中长工具 → 后台任务：匹配等待锚 → 发 task_promoted（工具行切后台态）+ 续跑脚本。
        // failPromote 钩子（演示文本含「promote失败」）：模拟真实失败时序（工具已结束/批已释放，
        // bridge 返回 task not found）→ 前端回滚乐观置位 + 行内错误提示（问题 1 回归断言用）。
        const sid = this.cmdSid(cmd)
        const taskId = String((cmd.payload?.task_id as string) || '')
        const st = this.state(sid)
        const p = st.promote
        if (st.failPromote || !p || p.taskId !== taskId) {
          this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error: `task not found: ${taskId}`, data: {}, workspace: this.ws })
          break
        }
        this.respond(cmd, {})
        st.promote = undefined
        st.bgTool = { taskId, runId: p.runId } // interrupt_task 精确停止锚（runTools 返回后仍有效）
        this.emit({ event_type: 'task_promoted', session_id: sid, task_id: taskId, kind: 'tool', name: p.name, timestamp: ts() })
        // 主 loop 已拿到占位 {task_id,status:running} → 模型继续；后台工具稍后完成 → 自动回传。
        // afterBg：promote 后用户立刻主停止（120ms 内）也不吞掉后台任务回传（对齐新语义）
        this.afterBg(120, () => this.promoteContinue(sid, p.runId), sid)
        break
      }
      case 'agent_send': {
        // 子会话输入框：把用户消息投给子智能体（真实 bridge 走 Registry.Send → inbox）。
        // mock 只需让 UI 能看到「已发送 → 进入上下文」的闭环：先回 command_response，
        // 下一拍发 agent_user_message（与真实 Poll 消费的时序同形，不伪造同步返回）。
        const sid = this.cmdSid(cmd)
        const taskId = String((cmd.payload?.task_id as string) || '')
        const text = String((cmd.payload?.text as string) || '')
        if (!taskId || !text) {
          this.respondErr(cmd, 'task_id and text are required')
          break
        }
        // 后端对已结束任务的语义：自动原地续跑，再把这句话作为普通 inbox 消息投递。
        // mock 用 task-finished 复现这条闭环（task_started → 新 agent_start → user_message）；
        // task-rejected 保留「后端拒绝 → 前端回滚」的失败路径。
        if (taskId === 'task-rejected') {
          this.respondErr(cmd, 'task already finished')
          break
        }
        const resumed = taskId === 'task-finished'
        this.respond(cmd, resumed ? { resumed: true, task_id: taskId } : {})
        if (resumed) {
          const runId = `run-resumed-${Date.now()}`
          this.afterBg(40, () => this.emit({
            event_type: 'task_started', session_id: sid, task_id: taskId,
            name: 'resumed', timestamp: Date.now(),
          }), sid)
          this.afterBg(80, () => this.emit({
            event_type: 'agent_start', session_id: sid, run_id: runId,
            parent_run_id: 'root', depth: 1, task_id: taskId, name: 'resumed',
            timestamp: Date.now(),
          }), sid)
          this.afterBg(120, () => this.emit({
            event_type: 'agent_user_message', session_id: sid, task_id: taskId,
            run_id: runId, text, source: 'user', timestamp: Date.now(),
          }), sid)
          break
        }
        this.afterBg(120, () => this.emit({
          event_type: 'agent_user_message', session_id: sid, task_id: taskId,
          text, source: 'user', timestamp: Date.now(),
        }), sid)
        break
      }
      case 'interrupt_task': {
        // 按 taskId 精确中断异步任务（右侧任务栏「停止」）：只影响目标任务，不停主会话。
        // 锚：已 promote 的后台工具（bgTool）或仍在等待 promote 的运行中工具（promote）。
        const sid = this.cmdSid(cmd)
        const taskId = String((cmd.payload?.task_id as string) || '')
        const st = this.state(sid)
        const bg = st.bgTool
        const p = st.promote
        const isBg = (bg && bg.taskId === taskId) || (p && p.taskId === taskId)
        if (!isBg) {
          this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error: `task not found: ${taskId}`, data: {}, workspace: this.ws })
          break
        }
        if (st.toolDone || st.toolInterrupted) {
          this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error: `task already finished: ${taskId}`, data: {}, workspace: this.ws })
          break
        }
        this.respond(cmd, {})
        st.toolInterrupted = true
        st.promote = undefined
        const runId = bg ? bg.runId : p!.runId
        // 后台工具被精确中断：工具立即结束（取消错误）+ 终态 interrupted 自动回传；
        // 主会话不停（promote 后主 loop 已继续，后续 llmTurn 照常推进）。
        // afterBg：终态交付属任务自身生命周期收敛，主停止在途也不吞（防任务卡卡「中断中」）
        this.emit({ event_type: 'tool_run_end', session_id: sid, id: 'b-1', run_id: runId, name: 'bash', result: 'context canceled', is_error: true, timestamp: ts() })
        this.afterBg(60, () => {
          this.emit({ event_type: 'task_result_delivered', session_id: sid, task_id: taskId, status: 'interrupted', result: 'context canceled', error: 'context canceled', name: 'bash', timestamp: ts() })
          st.bgTool = undefined
        }, sid)
        break
      }
      case 'compact': {
        const sid = this.cmdSid(cmd)
        this.respond(cmd, {})
        this.emit({ event_type: 'compress_start', session_id: sid, before: 45000 })
        this.after(180, () => {
          // 压缩后上下文占用下降（面板锚点同步，同真 bridge）。口径 = 字符估算（含
          // 静态前缀：系统提示词/技能/工具 schema），故仍高于静态合计 → 面板不 degraded。
          this.ctxTokens.set(sid, 268)
          this.ctxEstimated.set(sid, true)
          this.emit({ event_type: 'compress_end', session_id: sid, before: 45000, after: 21000, ctx_tokens: 268, ctx_tokens_before: 3400 })
        }, sid)
        break
      }
      case 'switch_mode': {
        const sid = this.cmdSid(cmd)
        this.state(sid).mode = String((cmd.payload?.mode as string) || 'auto')
        this.respond(cmd, {})
        break
      }
      case 'switch_persona': {
        const persona = String((cmd.payload?.persona as string) || 'code')
        this.persona = persona
        this.respond(cmd, { persona })
        break
      }
      case 'switch_model': {
        const model = String((cmd.payload?.model as string) || 'deepseek-v4-flash-vision-exp')
        this.model = model
        this.respond(cmd, { model })
        break
      }
      case 'set_provider': {
        // Provider 设置热切换（mock：只记 active，模型窗口走 settings）
        const prov = String((cmd.payload?.provider as string) || 'deepseek')
        this.mockProvider = prov
        this.respond(cmd, { active: prov })
        break
      }
      case 'list_models': {
        // Provider 面板「拉取模型列表」（mock：返回假模型清单 + 注册表风格 capabilities，
        // 含 cost 价表 —— 与真 bridge list_models 对齐，前端价格编辑器空覆盖回显内置价）
        const prov = String((cmd.payload?.provider as string) || 'deepseek')
        const fake = prov === 'openai'
          ? ['gpt-4o', 'gpt-4o-mini', 'gpt-4.1']
          : prov === 'opencode'
            ? ['deepseek-v4-flash', 'deepseek-v4-pro', 'glm-5.1', 'glm-5.2', 'glm-5.3', 'kimi-k3', 'kimi-k2.7-code', 'kimi-k2.6', 'mimo-v2.6-pro', 'mimo-v2.6-flash', 'mimo-v2.5', 'mimo-v2.5-pro', 'hy3']
            : ['deepseek-v4-flash-vision-exp', 'deepseek-chat', 'deepseek-reasoner']
        const caps: Record<string, { inputs?: string[]; context_window?: number; max_tokens?: number; cost?: { input?: number; cache_read?: number; cache_write?: number; output?: number } }> = {}
        const priceOf = this.builtinModelsCost([{ id: prov, models: fake }])[prov] ?? {}
        for (const m of fake) {
          caps[m] = { inputs: ['text'], context_window: 1_000_000, max_tokens: 8192 }
          const p = priceOf[m]
          if (p) caps[m]!.cost = { input: p.input, cache_read: p.cache_read, cache_write: 0, output: p.output }
        }
        this.respond(cmd, { provider: prov, models: fake, capabilities: caps })
        break
      }
      case 'provider_billing': {
        // 余额 / 配额（对齐真 bridge provider_billing 的响应形状）。
        // mock 只造两家有数据的（DeepSeek 余额 / OpenCode 三窗口），其余给 unsupported ——
        // 「没有」也是要演示的正常状态，不该在 mock 里假装人人都有。
        const want = String((cmd.payload?.provider as string) || '')
        const ids = want ? [want] : Object.keys(this.settings().provider).filter((k) => k !== 'active')
        const snapshots: Record<string, unknown> = {}
        const now = new Date().toISOString()
        for (const id of ids) {
          if (id === 'deepseek') {
            snapshots[id] = {
              provider: id, fetched_at: now, kind: 'balance', source: 'deepseek.balance',
              currency: 'CNY', balance: { amount: -0.02, currency: 'CNY' },
            }
          } else if (id.startsWith('opencode')) {
            snapshots[id] = {
              provider: id, fetched_at: now, kind: 'quota', source: 'opencode.zen.usage',
              windows: [
                { key: 'rolling', label: '5h', percent: 0, status: 'ok', resets_at: new Date(Date.now() + 4 * 3600e3).toISOString() },
                { key: 'weekly', label: 'week', percent: 48, status: 'ok', resets_at: new Date(Date.now() + 3 * 86400e3).toISOString() },
                { key: 'monthly', label: 'month', percent: 24, status: 'ok', resets_at: new Date(Date.now() + 10 * 86400e3).toISOString() },
              ],
            }
          } else {
            snapshots[id] = { provider: id, fetched_at: now, kind: 'none', error_code: 'billing_unsupported' }
          }
        }
        this.emit({ event_type: 'command_response', id: cmd.id, ok: true, error: '', data: { snapshots, fetched_at: now } })
        break
      }
      case 'list_provider_presets': {
        // 内置 Provider 预设（对齐真 bridge ← providers.json；mock 派生自 DEF 内置 5 家 + 常用预设）
        const DEF = this.settings()
        const presets = [
          { name: 'DeepSeek', id: 'deepseek', base_url: 'https://api.deepseek.com/v1', protocol: 'chat_completions', models: Object.keys(DEF.provider.deepseek.models ?? {}) },
          { name: 'OpenAI', id: 'openai', base_url: 'https://api.openai.com/v1', protocol: 'chat_completions', models: Object.keys(DEF.provider.openai.models ?? {}) },
          { name: 'OpenCode Go', id: 'opencode', base_url: 'https://opencode.ai/zen/go/v1', protocol: 'chat_completions', models: Object.keys(DEF.provider.opencode.models ?? {}) },
          { name: 'Kimi (Moonshot)', id: 'kimi', base_url: 'https://api.moonshot.cn/v1', protocol: 'chat_completions', models: Object.keys(DEF.provider.kimi.models ?? {}) },
          { name: '智谱 Zhipu', id: 'zhipu', base_url: 'https://open.bigmodel.cn/api/paas/v4', protocol: 'chat_completions', models: Object.keys(DEF.provider.zhipu.models ?? {}) },
          { name: 'Anthropic', id: 'anthropic', base_url: 'https://api.anthropic.com', protocol: 'anthropic', models: [], oauth: { name: 'Anthropic (Claude Pro/Max)', flow: 'anthropic', is_subscription: true } },
          { name: 'xAI (Grok)', id: 'xai', base_url: 'https://api.x.ai/v1', protocol: 'responses', models: [], oauth: { name: 'xAI (Grok/X subscription)', flow: 'xai', is_subscription: true, login_label: 'Sign in with SuperGrok or X Premium' } },
          { name: 'MiniMax', id: 'minimax', base_url: 'https://api.minimax.io/anthropic', protocol: 'anthropic', models: [] },
          { name: 'Fireworks', id: 'fireworks', base_url: 'https://api.fireworks.ai/inference', protocol: 'anthropic', models: [] },
          { name: 'OpenRouter', id: 'openrouter', base_url: 'https://openrouter.ai/api/v1', protocol: 'chat_completions', models: [], oauth: { name: 'OpenRouter', flow: 'openrouter', key_instead: true } },
          { name: 'OpenAI Codex', id: 'openai-codex', base_url: 'https://chatgpt.com/backend-api', protocol: 'responses', models: [], oauth: { name: 'OpenAI (ChatGPT Plus/Pro)', flow: 'openai-codex', is_subscription: true } },
          { name: 'GitHub Copilot', id: 'github-copilot', base_url: 'https://api.individual.githubcopilot.com', protocol: 'anthropic', models: [], oauth: { name: 'GitHub Copilot', flow: 'github-copilot', is_subscription: true } },
          { name: 'Kimi Coding', id: 'kimi-coding', base_url: 'https://api.kimi.com/coding', protocol: 'anthropic', models: [], oauth: { name: 'Kimi Code (subscription)', flow: 'kimi-coding', is_subscription: true, login_label: 'Sign in with Kimi Code' } },
          { name: 'OpenDesign', id: 'opendesign', base_url: 'https://amr-link.open-design.ai/v1', protocol: 'chat_completions', models: [] },
          // 以下 9 家与 provider/providers.json 对齐：目录里能选到的都必须在预设里，
          // 否则「从目录卡片进表单」会拿到空 base_url（mock 与真 bridge 的形状差异会在浏览器验证时暴露）。
          { name: 'Qwen', id: 'qwen', base_url: 'https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1', protocol: 'chat_completions', models: [] },
          { name: 'MiMo', id: 'xiaomi', base_url: 'https://api.xiaomimimo.com/v1', protocol: 'chat_completions', models: [] },
          { name: 'Mistral', id: 'mistral', base_url: 'https://api.mistral.ai', protocol: 'chat_completions', models: [] },
          { name: 'Groq', id: 'groq', base_url: 'https://api.groq.com/openai/v1', protocol: 'chat_completions', models: [] },
          { name: 'Together', id: 'together', base_url: 'https://api.together.ai/v1', protocol: 'chat_completions', models: [] },
          { name: 'Cerebras', id: 'cerebras', base_url: 'https://api.cerebras.ai/v1', protocol: 'chat_completions', models: [] },
          { name: 'Baseten', id: 'baseten', base_url: 'https://inference.baseten.co/v1', protocol: 'chat_completions', models: [] },
          { name: 'NVIDIA NIM', id: 'nvidia', base_url: 'https://integrate.api.nvidia.com/v1', protocol: 'chat_completions', models: [] },
          { name: 'Hugging Face', id: 'huggingface', base_url: 'https://router.huggingface.co/v1', protocol: 'chat_completions', models: [] },
        ]
        this.respond(cmd, { presets, models_cost: this.builtinModelsCost(presets) })
        break
      }
      case 'refresh_prices': {
        // 「从价源补价」（mock：假价目 + 与真桥同语义的合并 —— 默认只补「无价」模型，
        // overwrite=true 才覆盖已有价；prices 回传**整表**供前端 providerSave 落盘，
        // 与 desktop/bridge/price_refresh.go 的响应契约一致）
        const prov = String((cmd.payload?.provider as string) || this.settings().provider.active)
        // 与真桥一致：由 payload.overwrite 决定（store 默认发 true —— 补价即覆盖）
        const overwrite = Boolean(cmd.payload?.overwrite)
        const cfg = this.settings().provider[prov] as ProviderCfg | undefined
        const models = Object.keys(cfg?.models ?? {})
        const prices: Record<string, { input: number; cache_read: number; cache_write: number; output: number }> = { ...(cfg?.prices ?? {}) }
        const filled: string[] = []
        let skipped = 0
        for (const m of models) {
          if (prices[m] && !overwrite) {
            skipped++ // 已有价（手填或上次补的）：保守不动
            continue
          }
          prices[m] = { input: 0.5, cache_read: 0.05, cache_write: 0.625, output: 1.5 }
          filled.push(m)
        }
        this.emit({
          event_type: 'command_response', id: cmd.id, ok: true, workspace: this.ws,
          data: {
            provider: prov, source: 'mock', filled, filled_count: filled.length,
            skipped_count: skipped, total: models.length, prices,
            persisted: false, note: '价已即时生效（内存）；持久化请由前端经 providerSave 写 settings.json',
          },
        })
        break
      }

      case 'test_connection': {
        // Provider 设置「测试连接」（mock：有 key → 假成功 + 假模型数；无 key → 失败）
        const base = String((cmd.payload?.base_url as string) || '')
        const key = String((cmd.payload?.api_key as string) || '')
        if (!key) {
          this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error: '未配置 API key（请先在设置里填写）', data: {}, workspace: this.ws })
          break
        }
        const prov = String((cmd.payload?.provider as string) || 'deepseek')
        const fake = prov === 'openai'
          ? ['gpt-4o', 'gpt-4o-mini', 'gpt-4.1']
          : prov === 'opencode'
            ? ['deepseek-v4-flash', 'deepseek-v4-pro', 'glm-5.1', 'glm-5.2', 'glm-5.3', 'kimi-k3', 'kimi-k2.7-code', 'kimi-k2.6', 'mimo-v2.6-pro', 'mimo-v2.6-flash', 'mimo-v2.5', 'mimo-v2.5-pro', 'hy3']
            : ['deepseek-v4-flash-vision-exp', 'deepseek-chat', 'deepseek-reasoner']
        this.respond(cmd, { provider: prov, base_url: base, models: fake, count: fake.length })
        break
      }
      case 'blocks_page': {
        // 主对话「加载更早」分页（真 bridge 从进程内 reducer 取，见 bridge/main.go）。
        // mock 没有真实历史可切 —— 生成**确定性**的伪块，但严格守住真 bridge 的契约：
        //   · before_id 是游标（返回的块 id 全部 < before_id）；
        //   · 返回块按 id 升序；
        //   · has_more 表示「更早的还有」，为 false 后按钮必须消失。
        // 这样「滚动到顶自动加载 → 拼接 → 不重复 → 加载完按钮消失」整条路径在 mock 下可验。
        const beforeId = Number(cmd.payload?.before_id ?? 0) || 0
        const limit = Math.min(Number(cmd.payload?.limit ?? 200) || 200, 500)
        const total = 2000 // 固定总量：10 页（200/页），足够验证多页
        // 首屏假设已加载最新 200 条（与 blocks_limit 对齐）
        const loadedTop = total - 200
        const cursor = beforeId || loadedTop
        const end = Math.min(cursor, total)
        const start = Math.max(0, end - limit)
        const blocks = []
        for (let i = start; i < end; i++) {
          // id 用 1..total 保证严格单调且与游标语义一致
          blocks.push(
            i % 3 === 2
              ? { kind: 'tool', id: i + 1, name: 'read_file', args: JSON.stringify({ path: `hist/file-${i}.go` }), result: `// mock 历史 ${i}`, status: 'done' }
              : { kind: 'assistant', id: i + 1, text: `更早的消息 #${i}（mock）`, streaming: false },
          )
        }
        this.respond(cmd, {
          blocks,
          cursor: start > 0 ? start + 1 : 0,
          has_more: start > 0,
          total,
        })
        break
      }
      case 'agent_history': {
        // 子智能体「更早的记录」分页（真 bridge 从子任务 journal 读）。
        // mock 没有 journal 可读 —— 生成**确定性的**伪历史，但严格守住真 bridge 的
        // 契约：offset 从最新往回算、返回时间正序、has_more = 还有更老的。
        // 这样「加载更早 → 拼接 → 加载完 → 按钮消失」这条 UI 路径在 mock 下可验。
        const taskId = String((cmd.payload?.task_id as string) || '')
        const offset = Number(cmd.payload?.offset ?? 0) || 0
        const limit = Math.min(Number(cmd.payload?.limit ?? 50) || 50, 500)
        const total = 137 // 固定总量：可预测地验证多页加载
        const end = Math.max(0, total - offset)
        const start = Math.max(0, end - limit)
        const entries = []
        for (let i = start; i < end; i++) {
          // 每 3 条一个工具调用，其余是正文 —— 覆盖 ToolGroup 与 Markdown 两条渲染路径
          if (i % 3 === 2) {
            entries.push({
              kind: 'tool',
              tool_id: `hist-${taskId}-${i}`,
              name: 'read_file',
              args: JSON.stringify({ path: `hist/file-${i}.go` }),
              result: `// mock 历史条目 ${i}`,
              index: i,
            })
          } else {
            entries.push({ kind: 'assistant', text: `更早的记录 #${i}（mock）`, index: i })
          }
        }
        this.respond(cmd, { entries, total, offset, limit, has_more: start > 0 })
        break
      }
      case 'file_preview': {
        const path = String((cmd.payload?.path as string) || '')
        // 二进制分支：真 bridge 会读头部做 LookBinary 判定，二进制返回 binary=true + 空 content
        // （避免前端把二进制喂给 shiki）。这里按扩展名模拟同一契约 —— 否则 e2e 覆盖不到
        // 「文件树点开 .xlsx」这条路径（产出卡入口另有专门分支，两者是不同的入口）。
        const ext = (path.split('.').pop() ?? '').toLowerCase()
        if (['xlsx', 'xlsm', 'xls', 'docx', 'doc', 'pptx', 'ppt', 'pdf', 'png', 'jpg', 'jpeg', 'gif'].includes(ext)) {
          this.respond(cmd, { path, content: '', lines: 0, truncated: false, binary: true })
          break
        }
        // 预览与 read_file 同源（MOCK_FILES）：点击工具里的文件路径 → 展示该文件真实内容。
        // 兼容两种路径形态：工具参数短名（"auth.go"）与文件树完整路径（"/mock/proj-auth/src/App.vue"）。
        // 编辑器存过盘的路径以 overlay 为准（否则「保存成功」之后预览还是旧种子内容）。
        const edited = this.fileOverlay.get(path)
        if (edited != null) {
          this.respond(cmd, { path, content: edited, lines: edited.split('\n').length, truncated: false, binary: false })
          break
        }
        const lines = MOCK_FILES[path] ?? MOCK_FILES[path.split('/').pop() ?? '']
        const content = lines ? lines.join('\n') : `// ${path}\n// （mock 示例：真 bridge 读取工作区文件）\n`
        this.respond(cmd, {
          path, content, lines: lines ? lines.length : 2, binary: false,
          truncated: MOCK_TRUNCATED.has(path.split('/').pop() ?? ''),
        })
        break
      }
      // —— 内嵌编辑器三命令（PR-05b）：与真 bridge 同契约（含 code），失信于前端就等于漏测 ——
      case 'file_open': {
        const path = String(cmd.payload?.path ?? '')
        if (!path) { this.respondCode(cmd, 'path 为空', 'denied'); break }
        this.fileOpened.add(path)
        const content = this.fileText(path)
        this.respond(cmd, {
          ok: true, path, content, hash: mockHash(content),
          size: content.length, mtime: Date.now(), truncated: false, binary: false,
        })
        break
      }
      case 'file_save': {
        const path = String(cmd.payload?.path ?? '')
        const content = String(cmd.payload?.content ?? '')
        // baseHash 缺省 = ""（覆盖保存）→ 无条件写；否则比磁盘当前 hash。
        const baseHash = String(cmd.payload?.baseHash ?? '')
        if (!this.fileOpened.has(path) && cmd.payload?.allowNew !== true) {
          this.respondCode(cmd, '未打开的文件不允许写入（先 file_open，或带 allowNew 显式新建）', 'denied')
          break
        }
        const cur = this.fileText(path)
        if (baseHash !== '' && mockHash(cur) !== baseHash) {
          this.respondCode(cmd, '文件已被外部修改，本次保存未写入（baseHash 不匹配）', 'conflict',
            { path, currentHash: mockHash(cur) })
          break
        }
        this.fileOverlay.set(path, content)
        this.respond(cmd, { ok: true, path, hash: mockHash(content), size: content.length, mtime: Date.now() })
        break
      }
      case 'file_close': {
        const path = String(cmd.payload?.path ?? '')
        this.fileOpened.delete(path)
        this.respond(cmd, { ok: true, path })
        break
      }
      case 'switch_effort':
      case 'shutdown':
        this.respond(cmd, {})
        // 运行账（真 bridge 的 SessionClosed.Runs/Consumed/AbandonedMidTool）：mock 用一组
        // 固定值，让「18 次运行 · 17 次正常收尾 · 1 次停在工具中间」这一行在 mock 下可断言。
        if (cmd.type === 'shutdown') {
          this.emit({ event_type: 'session_closed', session_id: this.sid, runs: 18, consumed: 17, abandoned_mid_tool: 1, timestamp: ts() })
        }
        break
      case 'skills': {
        // 工作区技能清单（SkillsPage + /skill 面板数据源；含启用标志）
        this.respond(cmd, {
          skills: MOCK_SKILLS.map((s) => ({
            name: s.name,
            description: s.description,
            enabled: s.enabled,
            ...(s.unavailable_reason ? { unavailable_reason: s.unavailable_reason } : {}),
          })),
        })
        break
      }
      case 'context_breakdown': {
        // 上下文构成分区（Composer ctx 环 hover 面板）。口径与真 bridge 一致（2026-09-20
        // 重定）：静态分区按组装字节**固定**，消息分区 = 锚点 − 静态合计（残差），总量 =
        // 锚点（= 本会话最近一次 llm_end 的 Input / 压缩后的估算）。尚无锚点 → 纯估算
        // （estimated: true、anchor_source: none，与真 bridge 同语义）。
        const sid = this.cmdSid(cmd)
        const anchor = this.ctxTokens.get(sid) ?? 0
        const staticSum = MOCK_STATIC_PARTS.reduce((a, [, t]) => a + t, 0)
        const est = this.ctxEstimated.get(sid) === true
        const messages = anchor > 0 ? Math.max(0, anchor - staticSum) : 156
        const parts = [{ key: 'messages', tokens: messages }, ...MOCK_STATIC_PARTS.map(([key, tokens]) => ({ key, tokens }))]
        this.respond(cmd, {
          parts,
          total: anchor > 0 ? anchor : staticSum + messages,
          estimated: anchor <= 0 || est,
          anchor_source: anchor <= 0 ? 'none' : est ? 'estimate' : 'real',
          degraded: anchor > 0 && anchor < staticSum,
          message_count: 24,
        })
        break
      }
      case 'skill_toggle': {
        const name = String(cmd.payload?.name ?? '')
        const on = Boolean(cmd.payload?.enabled)
        const sk = MOCK_SKILLS.find((s) => s.name === name)
        this.respond(cmd, sk ? {} : {})
        if (sk) sk.enabled = on
        break
      }
      case 'skill_install': {
        // 远程技能下载（mock：把 URL 来源的技能加进清单；真 bridge 走 exec git）
        const url = String(cmd.payload?.url ?? '')
        const scope = String(cmd.payload?.scope ?? 'global')
        const name = String(cmd.payload?.name ?? (url.split('/').pop()?.split('#').shift()?.replace(/\.git$/, '') || 'remote-skill'))
        if (!MOCK_SKILLS.some((s) => s.name === name)) {
          MOCK_SKILLS.push({
            name, description: `远端技能（${scope}）：${url}`, instructions: `# ${name}\n\n来源：${url}\n（mock 示例：真 bridge 从 GitHub 拉取并校验）`,
            resources: [], enabled: true,
          })
        }
        this.respond(cmd, { skills: [{ name, scope }] })
        break
      }
      case 'skill_browse': {
        // 远程市场浏览（mock：按 URL 造几个假技能 + 已装/可更新标记；真 bridge 克隆仓库只读解析）
        const url = String(cmd.payload?.url ?? '')
        const base = url.split('/').pop()?.split('#').shift()?.replace(/\.git$/, '') || 'repo'
        const fake = [`${base}-lint`, `${base}-review`, `${base}-doc`].map((n, i) => ({
          name: n,
          description: `市场技能 ${i + 1}（mock 示例：${url}）`,
          installed: MOCK_SKILLS.some((s) => s.name === n),
          // 模拟：已安装的第二个技能有远端新 commit → 可更新（演示市场行「更新」路径；更新后消失）
          update_available: MOCK_SKILLS.some((s) => s.name === n) && i === 1 && !MOCK_UPDATED.has(n),
        }))
        this.respond(cmd, { skills: fake })
        break
      }
      case 'skill_uninstall': {
        const name = String(cmd.payload?.name ?? '')
        const idx = MOCK_SKILLS.findIndex((s) => s.name === name)
        if (idx >= 0) MOCK_SKILLS.splice(idx, 1)
        this.respond(cmd, {})
        break
      }
      case 'skill_update':
        MOCK_UPDATED.add(String(cmd.payload?.name ?? ''))
        this.respond(cmd, {})
        break
      // —— 市场管理（SkillsPage）：保存/移除/清单 + 按市场更新 ——
      case 'market_add': {
        const url = String(cmd.payload?.url ?? '')
        if (url && !this.mockMarkets.some((m) => m.url === url)) {
          const name = url.split('/').pop()?.replace(/\.git$/, '') || 'market'
          this.mockMarkets.push({ name, url, added_at: ts() })
        }
        this.respond(cmd, {})
        break
      }
      case 'market_remove': {
        const url = String(cmd.payload?.url ?? '')
        this.mockMarkets = this.mockMarkets.filter((m) => m.url !== url)
        this.respond(cmd, {})
        break
      }
      case 'market_list':
        this.respond(cmd, { markets: this.mockMarkets })
        break
      case 'skill_update_market': {
        const url = String(cmd.payload?.url ?? '')
        const updated = MOCK_SKILLS.filter((s) => s.source?.includes(url.split('/').pop()?.replace(/\.git$/, '') ?? '')).map((s) => s.name)
        this.respond(cmd, { updated: updated.length ? updated : undefined })
        break
      }
      case 'skill_get': {
        const name = String(cmd.payload?.name ?? '')
        const sk = MOCK_SKILLS.find((s) => s.name === name)
        if (sk) this.respond(cmd, { name, instructions: sk.instructions, resources: sk.resources })
        else this.respond(cmd, {})
        break
      }
      case 'load_skill': {
        // 产品主动加载技能进上下文：/skill 面板 → 发 command_result 事件回显（对齐 SDK /skills load）
        const sid = this.cmdSid(cmd)
        const name = String(cmd.payload?.name ?? '')
        const sk = MOCK_SKILLS.find((s) => s.name === name)
        this.respond(cmd, {})
        if (!sk) this.emit({ event_type: 'command_result', session_id: sid, name: 'skills', error: `skill ${name} not found`, timestamp: ts() })
        else if (!sk.enabled) this.emit({ event_type: 'command_result', session_id: sid, name: 'skills', error: `skill ${name} is disabled`, timestamp: ts() })
        else this.emit({ event_type: 'command_result', session_id: sid, name: 'skills', result: `skill "${name}" loaded into context`, timestamp: ts() })
        break
      }
      case 'mcp_list': {
        // MCP 服务器清单 + 状态 + 配置层状态（SettingsModal MCP tab 数据源；契约对齐真 bridge）
        const ws = String(cmd.payload?.workspace ?? '/mock/workspace')
        this.respond(cmd, { servers: this.mcpStatus(this.settings().mcpServers), layers: this.mockMCPLayers(ws) })
        break
      }
      case 'mcp_set': {
        // 全量更新 MCP 配置（mock：存进 settings + 持久化；状态演示为 connected）
        const servers = (cmd.payload?.servers as Record<string, MCPServerCfg> | undefined) ?? {}
        const cur = this.settings()
        cur.mcpServers = servers
        this.saveSettings(cur)
        this.respond(cmd, {})
        break
      }
      case 'mcp_refresh': {
        this.respond(cmd, {})
        break
      }
      // mcp_projects：多项目项目层汇总（MCP 页「项目」区；不依赖运行态，exists=false 由前端过滤）
      case 'mcp_projects': {
        const list = (cmd.payload?.workspaces as string[] | undefined) ?? []
        const projects = (list.length ? list : [this.ws]).map((p) => this.mockProjectMCPInfo(p))
        this.respond(cmd, { projects })
        break
      }
      // mcp_project_set：写某项目的 {ws}/.go-code/settings.json（mock：内存 + 回拉列表）
      case 'mcp_project_set': {
        const ws = String(cmd.payload?.workspace ?? '')
        const servers = (cmd.payload?.servers as Record<string, MCPServerCfg> | undefined) ?? {}
        if (!ws) {
          this.respondErr(cmd, 'workspace 为空')
          break
        }
        const bad = validateMockMCPServers(servers)
        if (bad) {
          this.respondErr(cmd, bad)
          break
        }
        this.mockProjectFiles[ws] = { ...(this.mockProjectFiles[ws] ?? {}), goCode: servers }
        this.respond(cmd, { changed: true })
        break
      }
      // hooks_list：hooks 配置来源汇总（钩子页数据源；契约对齐真 bridge）
      case 'hooks_list': {
        const list = (cmd.payload?.workspaces as string[] | undefined) ?? []
        const owner = String(cmd.payload?.owner ?? '')
        this.respond(cmd, this.mockHooksInfo(list.length ? list : [this.ws], owner))
        break
      }
      // hooks_set：写某来源（mock：内存 + 回拉）
      case 'hooks_set': {
        const scope = String(cmd.payload?.scope ?? 'user')
        const ws = String(cmd.payload?.workspace ?? '')
        const body = (cmd.payload?.body as HookSectionView | undefined) ?? {}
        const bad = validateMockHooks(body)
        if (bad) {
          this.respondErr(cmd, bad)
          break
        }
        if (scope === 'project') {
          if (!ws) {
            this.respondErr(cmd, 'workspace 为空')
            break
          }
          this.mockProjectFiles[ws] = { ...(this.mockProjectFiles[ws] ?? {}), hooks: body }
        } else {
          this.mockUserHooks = body
        }
        this.respond(cmd, { changed: true })
        break
      }
      // hooks_trust：信任命令（mock：按命令记 trusted）
      case 'hooks_trust': {
        const commands = (cmd.payload?.commands as string[] | undefined) ?? []
        // 与真 bridge 同一条纪律：没有归属就拒绝（绝不写成全局）。
        const owner = String(cmd.payload?.owner ?? '')
        if (!owner) {
          this.respondErr(cmd, '缺少归属（owner）')
          break
        }
        for (const c of commands) this.mockTrust[`${owner}\u0000${c}`] = 'trusted'
        this.respond(cmd, { trusted: commands.length, owner })
        break
      }
      case 'command': {
        // 斜杠命令（/技能名 /summary /clear）：对齐真 bridge command 解析
        const sid = this.cmdSid(cmd)
        const line = String(cmd.payload?.line ?? '')
        const raw = line.startsWith('/') ? line.slice(1) : line
        const sk = MOCK_SKILLS.find((s) => s.name === raw)
        if (raw === 'summary') {
          this.respond(cmd, {})
          this.ctxTokens.set(sid, 244) // 压缩后锚点同步（估算口径：含静态前缀）
          this.ctxEstimated.set(sid, true)
          this.emit({ event_type: 'compress_end', session_id: sid, before: 12, after: 3, ctx_tokens: 244, ctx_tokens_before: 6800, timestamp: ts() })
        } else if (raw === 'clear') {
          this.respond(cmd, {})
          this.emit({ event_type: 'command_result', session_id: sid, name: 'clear', result: 'context cleared', timestamp: ts() })
        } else if (raw === 'reload_skills') {
          // 对齐真 bridge：重扫技能注册表（mock 即当前清单），刷新技能列表
          this.respond(cmd, {})
          this.emit({
            event_type: 'command_result', session_id: sid, name: 'reload_skills',
            result: `已重载技能注册表（全局 ~/.agents/skills + ~/.go-code/skills + 工作区 .agents/skills + .go-code/skills），当前共 ${MOCK_SKILLS.length} 个技能`, timestamp: ts(),
          })
        } else if (!sk) {
          // 未知命令 → ok:false（对齐 bridge：SDK 拒绝 unknown command）
          this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error: `unknown command "${raw}"`, data: {}, workspace: this.ws })
        } else if (!sk.enabled) {
          this.respond(cmd, {})
          this.emit({ event_type: 'command_result', session_id: sid, name: 'skills', error: `skill ${raw} is disabled`, timestamp: ts() })
        } else {
          this.respond(cmd, {})
          this.emit({ event_type: 'command_result', session_id: sid, name: 'skills', result: `skill "${raw}" loaded into context`, timestamp: ts() })
        }
        break
      }
      case 'metrics': {
        // 使用统计（设置页「使用统计」+ 空会话近 30 天图表）；真 bridge 由 ~/.go-code/metrics.jsonl 聚合
        this.respond(cmd, { report: mockMetricsReport(String(cmd.payload?.from ?? '')) })
        break
      }
      // —— 定时任务（CronPage；mock 内存态；mock 走 localStorage 的开关镜像）——
      case 'cron_list': {
        const cs = this.settings().cron ?? { enabled: true, auto_clean: true }
        this.respond(cmd, { enabled: cs.enabled, auto_clean: cs.auto_clean, jobs: MOCK_CRON })
        break
      }
      case 'cron_create': {
        const expr = String(cmd.payload?.cron ?? '')
        const prm = String(cmd.payload?.prompt ?? '')
        if (!/^\S+\s+\S+\s+\S+\s+\S+\s+\S+$/.test(expr)) {
          this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error: '非法 cron 表达式', data: {}, workspace: this.ws })
          break
        }
        const recurring = cmd.payload?.recurring !== false
        const id = `c${MOCK_CRON.length + 1}`
        const now = ts()
        MOCK_CRON.unshift({ id, cron: expr, prompt: prm, recurring, workspace: String(cmd.payload?.workspace ?? ''), created_at: now, next_run: now, run_count: 0 })
        this.respond(cmd, { id })
        break
      }
      case 'cron_update': {
        const id = String(cmd.payload?.id ?? '')
        const j = MOCK_CRON.find((x) => x.id === id)
        if (!j) { this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error: `任务 ${id} 不存在`, data: {}, workspace: this.ws }); break }
        if (cmd.payload?.prompt) j.prompt = String(cmd.payload.prompt)
        if (cmd.payload?.cron) j.cron = String(cmd.payload.cron)
        if (typeof cmd.payload?.recurring === 'boolean') j.recurring = cmd.payload.recurring
        this.respond(cmd, { id })
        break
      }
      case 'cron_delete': {
        const id = String(cmd.payload?.id ?? '')
        const i = MOCK_CRON.findIndex((x) => x.id === id)
        if (i < 0) { this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error: `任务 ${id} 不存在`, data: {}, workspace: this.ws }); break }
        MOCK_CRON.splice(i, 1)
        this.respond(cmd, {})
        break
      }
      case 'cron_runs': {
        const jobId = String(cmd.payload?.job_id ?? '')
        const runs = MOCK_CRON_RUNS.filter((r) => !jobId || r.job_id === jobId)
        this.respond(cmd, { runs: runs.slice(0, 50) })
        break
      }
      case 'cron_runs_detail': {
        // 某次运行的本地化历史详情（mock：生成演示消息；真 bridge 读 cron_sessions 快照）
        const jobId = String(cmd.payload?.job_id ?? '')
        const runId = String(cmd.payload?.run_id ?? '')
        const run = MOCK_CRON_RUNS.find((r) => r.job_id === jobId && r.run_id === runId)
        if (!run) {
          this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error: `运行记录不存在: ${runId}`, data: {}, workspace: this.ws })
          break
        }
        const job = MOCK_CRON.find((j) => j.id === jobId)
        const messages = [
          { role: 'user', text: job?.prompt ?? `定时任务触发（${jobId}）` },
          { role: 'assistant', text: `已执行完成：${run.final_result ?? '（无结果摘要）'}。\n\n本次运行状态：${run.status}，耗时 ${(run.duration_ms ?? 0) / 1000}s。` },
        ]
        this.respond(cmd, {
          job_id: jobId, run_id: runId, session_id: run.session_id, found: true,
          status: run.status, fired_at: run.fired_at, duration_ms: run.duration_ms,
          final_result: run.final_result, messages,
        })
        break
      }
      case 'cron_clean':
        this.respond(cmd, { cleaned: 0 })
        break
      case 'git_snapshot':
        // 工作区级/会话级 git 探测：mock 项目非 git 仓库（响应形状对齐真实 bridge）
        this.respond(cmd, {
          session_id: String(cmd.payload?.session_id ?? ''),
          git: { is_repo: false, ahead: 0, behind: 0, staged: 0, modified: 0, untracked: 0, conflicted: 0, clean: true },
          files: [],
        })
        break
      case 'git_history':
        // mock 历史返回一条演示提交（has_more=false；形状对齐真实 bridge）
        this.respond(cmd, {
          session_id: String(cmd.payload?.session_id ?? ''),
          has_more: false,
          commits: [{
            hash: 'abcdef1234567890abcdef1234567890abcdef12',
            short_hash: 'abcdef1',
            subject: 'mock: 初始化演示提交',
            author: 'mock',
            date: new Date().toISOString(),
            graph: '*',
          }],
        })
        break
      case 'git_commit_diff': {
        const hash = String(cmd.payload?.hash ?? '')
        this.respond(cmd, {
          session_id: String(cmd.payload?.session_id ?? ''),
          hash,
          diff: 'diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1,2 @@\n mock demo\n+second line\n',
        })
        break
      }
      case 'git_file_diff': {
        const path = String(cmd.payload?.path ?? '')
        this.respond(cmd, {
          session_id: String(cmd.payload?.session_id ?? ''),
          path,
          diff: `diff --git a/${path} b/${path}\n--- a/${path}\n+++ b/${path}\n@@ -1 +1,2 @@\n mock demo\n+changed line\n`,
        })
        break
      }
      case 'git_stage':
      case 'git_unstage':
      case 'git_discard': {
        // mock 写操作：返回计数（不改变 mock 快照；响应形状对齐真实 bridge）
        const n = Array.isArray(cmd.payload?.paths) ? (cmd.payload.paths as unknown[]).length : 0
        const key = cmd.type === 'git_stage' ? 'staged' : cmd.type === 'git_unstage' ? 'unstaged' : 'discarded'
        this.respond(cmd, { session_id: String(cmd.payload?.session_id ?? ''), [key]: n })
        break
      }
      case 'git_commit':
        this.respond(cmd, { session_id: String(cmd.payload?.session_id ?? ''), hash: 'm0ck123' })
        break
      case 'git_branch_list':
        // mock：单分支 main 且为当前（形状对齐真实 bridge）
        this.respond(cmd, { session_id: String(cmd.payload?.session_id ?? ''), branches: [{ name: 'main', current: true }] })
        break
      case 'git_checkout':
        this.respond(cmd, { session_id: String(cmd.payload?.session_id ?? ''), branch: String(cmd.payload?.branch ?? '') })
        break
      case 'git_init':
        this.respond(cmd, { session_id: String(cmd.payload?.session_id ?? ''), created: true })
        break
      // IM 集成（SettingsModal IM tab 预览数据）
      case 'im_config_get':
        this.respond(cmd, { config: JSON.parse(JSON.stringify(this.mockIMConfig)) })
        break
      case 'im_schema_list':
        this.respond(cmd, {
          schemas: [
            {
              type: 'feishu',
              name: '飞书',
              description: '企业自建应用机器人：长连接接收、卡片审批、话题支持',
              groups: [
                {
                  title: '基础',
                  fields: [
                    { key: 'app_id', label: 'App ID', type: 'string', required: true, help: '飞书开放平台 → 开发者后台 → 凭证与基础信息' },
                    { key: 'app_secret', label: 'App Secret', type: 'password', required: true, secret: true },
                    {
                      key: 'mode', label: '接收模式', type: 'select', required: true, default: 'websocket',
                      options: [
                        { value: 'websocket', label: '长连接（推荐，无需公网）' },
                        { value: 'webhook', label: 'Webhook（需公网 + 加密配置）' },
                      ],
                    },
                  ],
                },
                {
                  title: '高级',
                  fields: [
                    { key: 'encrypt_key', label: 'Encrypt Key', type: 'password', secret: true, advanced: true },
                    { key: 'base_url', label: '自定义 API 域名', type: 'string', advanced: true, default: 'https://open.feishu.cn' },
                  ],
                },
              ],
            },
          ],
        })
        break
      case 'im_status': {
        // owner 隔离：启用/路由按归属给（连接共享）—— mock 也回 owner 字段，
        // 免得前端在 mock 模式下以为「没有归属也行」。
        const owner = String(cmd.payload?.owner ?? '')
        this.respond(cmd, {
          enabled: true,
          gateways: [{ id: 'feishu-main', type: 'feishu', enabled: true, status: 'connected' }],
          owner,
          ownerLabel: owner,
          ownerEnabled: Boolean(owner),
          ownerRoutes: 1,
          owners: owner ? { [owner]: true } : {},
        })
        break
      }
      case 'im_config_set': {
        // mock 也落盘（内存态）：静态返回会让「保存后回读」看起来没生效，
        // 路由编辑（尤其 agent/群目标的保留）就没法在浏览器里真实验收。
        const cfg = (cmd.payload as { config?: IMConfig } | undefined)?.config
        if (cfg) this.mockIMConfig = JSON.parse(JSON.stringify(cfg)) as IMConfig
        this.respond(cmd, {})
        break
      }
      case 'im_route_list': { // 路由表（按 owner 过滤；AgentEditor/GroupEditor 渠道绑定）
        const ownerFilter = String(cmd.payload?.owner ?? '')
        const routes: Array<Record<string, unknown>> = []
        for (const gw of this.mockIMConfig.gateways) {
          for (const r of gw.routes ?? []) {
            const ro = r.owner || (r.group ? `group:${r.group}` : r.agent ? `agent:${r.agent}` : r.workspace ? `workspace:${r.workspace}` : '')
            if (ownerFilter && ro !== ownerFilter) continue
            routes.push({
              gateway_id: gw.id,
              chat: r.chat,
              workspace: r.workspace,
              agent: r.agent,
              group: r.group,
              owner: ro,
              ownerLabel: ro,
              ownerEnabled: this.mockIMOwnerEnabled[ro] ?? true,
              target: r.group ? 'group' : r.agent ? 'agent' : r.workspace ? 'workspace' : '',
            })
          }
        }
        this.respond(cmd, { routes, owner: ownerFilter, owners: this.mockIMOwnerEnabled })
        break
      }
      case 'im_route_set': { // 增/改路由（同 Chat 替换）
        const gatewayID = String(cmd.payload?.gateway_id ?? '')
        const route = (cmd.payload as { route?: IMRouteCfg } | undefined)?.route
        const gw = this.mockIMConfig.gateways.find((g) => g.id === gatewayID)
        if (!gw || !route?.chat?.chat_id) { this.respondErr(cmd, '路由缺少 chat 或 gateway'); break }
        gw.routes = gw.routes ?? []
        const i = gw.routes.findIndex((r) => r.chat.gateway === route.chat.gateway && r.chat.chat_id === route.chat.chat_id && (r.chat.thread_id ?? '') === (route.chat.thread_id ?? ''))
        if (i >= 0) gw.routes[i] = route
        else gw.routes.push(route)
        const ro = route.group ? `group:${route.group}` : route.agent ? `agent:${route.agent}` : route.workspace ? `workspace:${route.workspace}` : ''
        if (ro) this.mockIMOwnerEnabled[ro] = true
        this.respond(cmd, { owner: ro, ownerEnabled: true })
        break
      }
      case 'im_route_del': {
        const gatewayID = String(cmd.payload?.gateway_id ?? '')
        const chat = (cmd.payload as { chat?: IMChat } | undefined)?.chat
        const gw = this.mockIMConfig.gateways.find((g) => g.id === gatewayID)
        if (gw && chat) {
          gw.routes = (gw.routes ?? []).filter((r) => !(r.chat.gateway === chat.gateway && r.chat.chat_id === chat.chat_id && (r.chat.thread_id ?? '') === (chat.thread_id ?? '')))
        }
        this.respond(cmd, {})
        break
      }
      case 'plugin_enable':
      case 'plugin_disable': {
        const owner = String(cmd.payload?.owner ?? '')
        const id = String(cmd.payload?.id ?? '')
        if (id === 'im' && owner) this.mockIMOwnerEnabled[owner] = cmd.type === 'plugin_enable'
        this.respond(cmd, { owner, ownerEnabled: id === 'im' && owner ? this.mockIMOwnerEnabled[owner] : undefined })
        break
      }
      case 'im_chat_list': // 群列表（路由绑定下拉）
        this.respond(cmd, {
          chats: [
            { chat_id: 'oc_group_a', name: 'go-code 开发群' },
            { chat_id: 'oc_group_b', name: '架构评审群' },
            { chat_id: 'oc_group_c', name: '发布通知群' },
          ],
        })
        break
      case 'im_simulate_bind': // 仅 mock：模拟收到陌生 IM 消息 → 触发绑定确认弹窗
        this.emit({
          event_type: 'im_bind_confirm_requested',
          workspace: this.ws,
          data: {
            chat: { gateway: 'feishu', chat_id: 'oc_new_group' },
            user_id: 'ou_new_user',
            text: '你好，能帮我修个 bug 吗？',
          },
        })
        this.respond(cmd, {})
        break
      case 'mesh_status': {
        // mock：本机节点 + 空链接/peers（真 bridge 返回完整状态）
        this.respond(cmd, {
          session_enabled: true,
          remote_enabled: true,
          node_id: 'mock-node',
          listen_addr: '127.0.0.1:17890',
          tls: false,
          connect_urls: ['ws://127.0.0.1:17890'],
          links: [],
          peers: [],
          remote_sessions: [],
        })
        break
      }
      case 'mesh_ping': {
        // mock：对配置 peer 假 ping 成功（无真实链路）
        this.respond(cmd, {
          node_id: String((cmd.payload?.node_id as string) ?? ''),
          ok: true,
          rtt_ms: 1,
        })
        break
      }
      case 'browser_engine_get': {
        // mock：浏览器引擎 + ego 状态（形状对齐 bridge egoStatusToMap，供插件页/测试使用）。
        // 默认引擎 mcp + 未安装；e2e 可注入 window.__mockBrowserEngine / __mockEgoStatus
        // 覆盖各状态分层（未安装 / 已安装未运行 / 已安装未引导 / 可用）。
        const g = globalThis as { __mockEgoStatus?: Record<string, unknown>; __mockBrowserEngine?: string }
        const engine = g.__mockBrowserEngine === 'ego' ? 'ego' : 'mcp'
        this.respond(cmd, {
          browser_engine: engine,
          ego: g.__mockEgoStatus ?? { installed: false, available: false, app_running: false, cli_found: false, error: 'ego-browser 命令未找到（未安装 ego lite 或未完成 onboarding）' },
        })
        break
      }
      case 'trace': {
        const p = cmd.payload as Record<string, unknown> | undefined
        this.mockTraceData(cmd, String(p?.run_id || ''), p?.latest === 1 || p?.latest === true)
        break
      }
      case 'hub_agent_list': {
        const includeDeleted = cmd.payload?.include_deleted === true
        const liveAgents = this.hubAgents.filter((a) => includeDeleted || a.deleted !== true)
        const dm: Record<string, unknown> = {}
        for (const a of liveAgents) {
          const id = String(a.id)
          const log = this.hubLog(id)
          const last = log[log.length - 1]
          const cursor = this.hubCursor.get(id) ?? 0
          dm[id] = {
            unread: log.filter((m) => m.seq > cursor && m.sender.kind === 'agent').length,
            last_seq: last?.seq,
            last_text: last?.text.replace(/\s+/g, ' ').slice(0, 80),
            last_sender: last?.sender.kind,
            last_at: last?.created_at,
          }
        }
        this.respond(cmd, { agents: liveAgents, dm })
        break
      }
      case 'hub_open': {
        const target = (cmd.payload?.target ?? {}) as Record<string, unknown>
        const agentID = String(target.agent_id ?? '')
        const agent = this.hubAgents.find((a) => a.id === agentID)
        if (!agent) { this.respondErr(cmd, '智能体不存在'); break }
        const log = this.hubLog(agentID)
        const limit = Number(cmd.payload?.limit ?? 50)
        const before = Number(cmd.payload?.before_seq ?? 0)
        const upto = before > 0 ? log.filter((m) => m.seq < before) : log
        const page = upto.slice(-limit)
        this.hubCursor.set(agentID, log[log.length - 1]?.seq ?? 0)
        this.respond(cmd, {
          target: { kind: 'dm', agent_id: agentID },
          agent,
          session_id: `hub.${agentID}.dm`,
          messages: page,
          has_more: upto.length > page.length,
          cursor: { human_read_seq: this.hubCursor.get(agentID) ?? 0 },
          exists: true,
        })
        break
      }
      case 'hub_history': {
        const agentID = String(cmd.payload?.agent_id ?? '')
        const before = Number(cmd.payload?.before_seq ?? 0)
        const limit = Number(cmd.payload?.limit ?? 50)
        const log = this.hubLog(agentID).filter((m) => m.seq < before)
        const page = log.slice(-limit)
        this.respond(cmd, { messages: page, has_more: log.length > page.length })
        break
      }
      case 'hub_send': {
        const target = (cmd.payload?.target ?? {}) as Record<string, unknown>
        const agentID = String(target.agent_id ?? '')
        const text = String(cmd.payload?.text ?? '').trim()
        // 附件（图片 / 文件引用）：纯图消息正文可以为空（真 bridge 存「[图片]」）。
        const attachments = this.mockAttachments(cmd.payload?.attachments)
        if (!agentID || (!text && attachments.length === 0)) { this.respondErr(cmd, 'text 不能为空'); break }
        // 两种 mock 注入的失败（浏览器回归用，见 scripts/shoot-hub-failures.mjs）：
        //   __fail__    → 没落账就失败（气泡标 failed，可重试）
        //   __lostack__ → 已经落账，但事件与响应都在网线上丢了（断线重连的真实现场）
        if (text === '__fail__') { this.respondErr(cmd, 'provider 未配置（mock 注入失败）'); break }
        const clientID = String(cmd.payload?.client_msg_id ?? '')
        const log = this.hubLog(agentID)
        // client_msg_id 幂等（与 bridge 的 hubSend 同形）：断线重发直接回原 seq，不重复落账、
        // 也不再 Ask 一次。没有它，「响应丢了 → 重试」会在模型上下文里留下两条一样的消息
        //（HUB-IDEM-01 的回归面：换新 cid 就一定会在这里多出一条）。
        const existing = clientID ? log.find((m) => m.refs?.client_msg_id === clientID) : undefined
        if (existing) {
          this.respond(cmd, { seq: existing.seq, deduplicated: true, session_id: `hub.${agentID}.dm` })
          break
        }
        const seq = (this.hubSeq.get(agentID) ?? 0) + 1
        this.hubSeq.set(agentID, seq)
        const created = new Date().toISOString()
        log.push({
          seq, sender: { kind: 'human' }, text, created_at: created,
          ...(attachments.length > 0 ? { attachments } : {}),
          ...(clientID ? { refs: { client_msg_id: clientID } } : {}),
        })
        this.hubCursor.set(agentID, seq)
        if (text === '__lostack__') {
          // 落账了但既没 emit 也没响应：前端只看到「发送失败」，重试必须沿用同一 cid，
          // 否则上面的幂等分支永远不命中，模型上下文里就真的多一条。
          this.respondErr(cmd, '连接中断：响应丢失（mock 注入，消息已落账）')
          break
        }
        // 真 bridge 先 emit hub_message 再 resp（hub_commands.go 的 hub_send）：
        // mock 必须同序，否则前端「事件先到/响应先到」两条路径里有一条永远测不到。
        this.emit({
          event_type: 'hub_message', agent_id: agentID, seq,
          message: { seq, sender: { kind: 'human' }, text, created_at: created, ...(attachments.length > 0 ? { attachments } : {}) },
          client_msg_id: String(cmd.payload?.client_msg_id ?? ''),
        })
        this.respond(cmd, { seq, session_id: `hub.${agentID}.dm` })
        // 场景2b 的浏览器回归档：真 bridge 现在按 LLM 轮次分段，且**仍然同时**发
        // content_chunk。mock 复刻这个组合（两轮），前端必须只画两条草稿气泡。
        if (this.hubFixture() === 'dmstream') {
          this.mockDMStreamReply(agentID, seq)
          break
        }
        // 模拟一轮回复：agent_start → content_chunk 流 → hub_message → agent_end
        const sid = `hub.${agentID}.dm`
        const runID = `mock-run-${seq}`
        this.after(350, () => this.emit({ event_type: 'agent_start', session_id: sid, run_id: runID, parent_run_id: '', depth: 0 }), sid)
        const reply = '收到。我按「价格 / 功能 / 公开情报」三栏整理一版，先把对比表发你。'
        reply.split('').forEach((ch, i) => {
          this.after(450 + i * 18, () => this.emit({ event_type: 'content_chunk', session_id: sid, run_id: runID, content: ch }), sid)
        })
        this.after(450 + reply.length * 18 + 120, () => {
          const rseq = (this.hubSeq.get(agentID) ?? 0) + 1
          this.hubSeq.set(agentID, rseq)
          const rcreated = new Date().toISOString()
          this.hubLog(agentID).push({ seq: rseq, sender: { kind: 'agent', agent_id: agentID }, text: reply, created_at: rcreated })
          this.emit({ event_type: 'hub_message', agent_id: agentID, seq: rseq, message: { seq: rseq, sender: { kind: 'agent', agent_id: agentID }, text: reply, created_at: rcreated } })
          this.emit({ event_type: 'agent_end', session_id: sid, run_id: runID, parent_run_id: '', depth: 0 })
        }, sid)
        break
      }
      // —— P3b-07：群组 / @ / 自动对话 / 任务卡 ——
      case 'hub_search': {
        // 浏览器 mock 的全历史搜索（bridge 同名命令的简化版）：扫 DM/群消息，
        // 按时间倒序返回首页。只为本地 UI 联调；分页游标在 mock 里不产生。
        const q = String(cmd.payload?.query ?? '').trim().toLowerCase()
        const scope = String(cmd.payload?.scope ?? 'all')
        const limit = Math.max(1, Math.min(200, Number(cmd.payload?.limit ?? 50)))
        type Hit = Record<string, unknown>
        const hits: Array<{ at: number; hit: Hit }> = []
        const snippet = (text: string): string => {
          if (!q) return text.slice(0, 120)
          const i = text.toLowerCase().indexOf(q)
          if (i < 0) return text.slice(0, 120)
          return text.slice(Math.max(0, i - 40), Math.min(text.length, i + q.length + 80))
        }
        if (q && (scope === 'all' || scope === 'dm')) {
          for (const a of this.hubAgents) {
            if (a.deleted === true) continue
            const agentID = String(a.id)
            for (const m of this.hubLog(agentID)) {
              if (!m.text.toLowerCase().includes(q)) continue
              hits.push({
                at: Date.parse(m.created_at) || 0,
                hit: {
                  scope: 'dm', agent_id: agentID, name: String(a.name ?? agentID),
                  seq: m.seq, message_id: `dm_${agentID}_${m.seq}`, snippet: snippet(m.text),
                  sender: m.sender.kind === 'human' ? '你' : String(a.name ?? agentID),
                  sender_kind: m.sender.kind, sender_agent_id: m.sender.agent_id ?? '',
                  kind: 'text', created_at: m.created_at,
                },
              })
            }
          }
        }
        if (q && (scope === 'all' || scope === 'group')) {
          for (const g of this.hubGroups) {
            const gid = String(g.id)
            for (const m of this.hubGroupLog(gid)) {
              if (!m.text.toLowerCase().includes(q)) continue
              const member = this.hubAgents.find((a) => a.id === m.sender.agent_id)
              hits.push({
                at: Date.parse(m.created_at) || 0,
                hit: {
                  scope: 'group', group_id: gid, name: String(g.name ?? gid),
                  seq: m.seq, message_id: m.id, snippet: snippet(m.text),
                  sender: m.sender.kind === 'human' ? '你' : String(member?.name ?? m.sender.agent_id ?? ''),
                  sender_kind: m.sender.kind, sender_agent_id: m.sender.agent_id ?? '',
                  kind: m.kind, created_at: m.created_at,
                },
              })
            }
          }
        }
        hits.sort((x, y) => y.at - x.at)
        const page = hits.slice(0, limit).map((x) => x.hit)
        this.respond(cmd, { hits: page, has_more: hits.length > page.length })
        break
      }
      case 'hub_group_list': {
        const progress: Record<string, unknown> = {}
        for (const g of this.hubGroups) progress[String(g.id)] = this.hubGroupProgress(String(g.id))
        this.respond(cmd, { groups: this.hubGroups, progress })
        break
      }
      case 'hub_group_create': {
        const name = String(cmd.payload?.name ?? '').trim()
        const rawMembers = Array.isArray(cmd.payload?.member_ids) ? (cmd.payload.member_ids as unknown[]) : []
        const memberIDs = [...new Set(rawMembers.map((x) => String(x ?? '').trim()).filter(Boolean))]
        const ownerRaw = String(cmd.payload?.owner_agent_id ?? '').trim()
        const policy = (cmd.payload?.policy ?? {}) as Record<string, unknown>
        // 按 bridge 的几道校验来（名字 / 成员 / 成员存在 / owner 归属 / 重名），错误文案给前端直接显示。
        if (!name) { this.respondErr(cmd, '群名称不能为空'); break }
        if (memberIDs.length === 0) { this.respondErr(cmd, '至少需要 1 个成员'); break }
        // 群模式值域与 bridge 的 GroupPolicy.Validate 同源：readonly 现在有真实行为
        // （P6-06 只读闸门），mock 接受一个不存在的值等于让 UI 显示一个假开关。
        if (!mockGroupModeOK(policy.mode)) {
          this.respondErr(cmd, `群模式只能是 ask/auto/readonly（got=${String(policy.mode)}）`)
          break
        }
        const known = new Set(this.hubAgents.map((a) => String(a.id ?? '')))
        const missing = memberIDs.filter((id) => !known.has(id))
        if (missing.length > 0) { this.respondErr(cmd, `智能体不存在：${missing.join('、')}`); break }
        const owner = ownerRaw || memberIDs[0]
        if (!memberIDs.includes(owner)) { this.respondErr(cmd, '群主必须是群成员'); break }
        if (this.hubGroups.some((g) => String(g.name ?? '').trim() === name)) {
          this.respondErr(cmd, '已存在同名群组')
          break
        }
        const now = new Date().toISOString()
        const group: Record<string, unknown> = {
          id: `grp_mock_${++this.hubGroupCreateNo}`,
          name,
          owner_agent_id: owner,
          // member_ids 简写：owner 升为 owner 角色，其余 member（与 bridge 同一条语义）。
          members: memberIDs.map((id) => ({ agent_id: id, role: id === owner ? 'owner' : 'member' })),
          // 未传的字段沿用 fixtures 那套默认（bridge 侧由 Group.Normalize 补）。
          policy: {
            mode: 'ask', max_handoff_depth: 3,
            max_mentions_per_message: 3, daily_budget_usd: 5,
            ...mockGroupPolicyFilter(policy),
          },
          created_at: now, updated_at: now,
        }
        const gid = String(group.id)
        this.hubGroups.push(group)
        // 新群是空历史：必须显式落一个空列表 —— hubGroupLog 对没有记录的 gid 会灌「竞品研究」
        // 那套种子，新群会凭空多出别人的对话。游标/已读/对话状态一并初始化，打开不报错。
        this.hubGroupMessages.set(gid, [])
        this.hubGroupSeq.set(gid, 0)
        this.hubGroupRead.set(gid, 0)
        this.hubGroupConversations.set(gid, this.mockConversation(gid, 'idle'))
        this.respond(cmd, { group })
        // 其它面板（左栏/详情）也立刻看到新群；不影响既有 demo 群。
        this.emit({ event_type: 'hub_group_update', group })
        break
      }
      case 'hub_group_get': {
        const gid = String(cmd.payload?.group_id ?? '')
        const group = this.hubGroup(gid)
        if (!group) { this.respondErr(cmd, '群组不存在或已删除'); break }
        // 打开群一次水合：对话状态 + 人类已读游标（B7）。不再靠一条假事件——
        // 真 bridge 的 hub_group_get 直接返回 conversation/cursor。
        this.hubGroupLog(gid)
        // ?hubFixture=guards：只钉演示群，别的群（含左栏新建的）保持真实 mock 状态。
        const conversation = this.hubFixture() === 'guards' && gid === DEMO_GROUP
          ? this.hubFixtureGuardsConversation(gid)
          : this.hubGroupConversations.get(gid) ?? this.mockConversation(gid, 'idle')
        const humanReadSeq = this.hubGroupRead.get(gid) ?? 0
        this.respond(cmd, { group, conversation, cursor: { human_read_seq: humanReadSeq } })
        // 场景演示：打开这个群补一次 Project 事件（子 run 名 + 待办快照），内联 ToDo 卡才有数据。
        this.emitHubDemoTodos(gid)
        break
      }
      case 'hub_group_history': {
        const gid = String(cmd.payload?.group_id ?? '')
        if (!this.hubGroup(gid)) { this.respondErr(cmd, '群组不存在或已删除'); break }
        const before = Number(cmd.payload?.before_seq ?? 0)
        const limit = Number(cmd.payload?.limit ?? 50)
        const all = this.hubGroupLog(gid).filter((m) => (before > 0 ? m.seq < before : true))
        const page = all.slice(-limit)
        this.respond(cmd, { messages: page, has_more: all.length > page.length })
        break
      }
      case 'hub_group_activity': {
        this.respond(cmd, { activity: [] })
        break
      }
      case 'hub_group_send': {
        const gid = String(cmd.payload?.group_id ?? '')
        const group = this.hubGroup(gid)
        const text = String(cmd.payload?.text ?? '').trim()
        // 附件与 DM 同形：纯图（正文为空）也允许，路由由正文里的 @ 决定（没有就不唤醒）。
        const attachments = this.mockAttachments(cmd.payload?.attachments)
        if (!group) { this.respondErr(cmd, '群组不存在或已删除'); break }
        if (!text && attachments.length === 0) { this.respondErr(cmd, 'text 不能为空'); break }
        // 与 DM 同款注入：__fail__ 不落账就失败（气泡标 failed、横幅给重试）。
        if (text === '__fail__') { this.respondErr(cmd, 'provider 未配置（mock 注入失败）'); break }
        const clientID = String(cmd.payload?.client_msg_id ?? '')
        const log = this.hubGroupLog(gid)
        const existing = clientID ? log.find((m) => m.refs?.client_msg_id === clientID) : undefined
        if (existing) {
          // 断线重试：同 client_msg_id 不重复写日志，也不再路由/唤醒（与 bridge 同形）。
          this.respond(cmd, { seq: existing.seq, message_id: existing.id, deduplicated: true })
          break
        }
        const mentionAll = cmd.payload?.mention_all === true
        const targets = this.hubGroupTargets(gid, text, cmd.payload?.mentions, mentionAll)
        const msg = this.hubGroupAppend(gid, {
          kind: 'text', sender: { kind: 'human' }, text,
          ...(attachments.length > 0 ? { attachments } : {}),
          ...(clientID ? { refs: { client_msg_id: clientID } } : {}),
        })
        if (text === '__lostack__') {
          // 与 DM 同款注入：已落账但事件/响应都丢了；重试走上面的 cid 幂等分支。
          this.respondErr(cmd, '连接中断：响应丢失（mock 注入，消息已落账）')
          break
        }
        this.hubGroupEmitMessage(gid, msg)
        // P6-10：本轮投递账本（人类首轮 n 个目标并行；mock 只有第一个会真回复）。
        this.hubGroupDeliveryStart(gid, targets, 1)
        this.hubGroupSetConversation(gid, 'running', {
          turns: targets.length > 0 ? 1 : 0, depth: 1, queue: Math.max(0, targets.length - 1),
        })
        const round = targets.length > 0
          ? {
            id: `rnd_mock_${msg.seq}`, group_id: gid, trigger_seq: msg.seq, targets,
            mention_all: mentionAll || /@all\b/i.test(text), dropped: 0,
          }
          : null
        if (round) {
          this.emit({ event_type: 'hub_round', group_id: gid, round })
          const receipt = this.hubGroupAppend(gid, {
            kind: 'routing_receipt', sender: { kind: 'system' }, text: `targets=${targets.join(',')}`,
          })
          this.hubGroupEmitMessage(gid, receipt)
        }
        // 回执带本次投递账本（与 bridge 同形）：状态条不必等 hub_conversation 事件就能
        // 立刻显示「@all 已入队 N」。
        const deliveries = this.hubGroupDeliveries.get(gid) ?? []
        this.respond(cmd, {
          seq: msg.seq, message_id: msg.id, round, targets,
          ...(deliveries.length > 0 ? { deliveries } : {}),
        })
        // 场景2b 群侧浏览器回归：?hubFixture=groupstream 用两轮脚本化回复替代单轮。
        // 场景演示群同样走两轮：在演示群里发 @ 消息就能看到「同一轮两条独立气泡」。
        if (this.hubFixture() === 'groupstream' || gid === DEMO_GROUP) {
          this.mockGroupStreamReply(gid, msg.seq, targets)
          break
        }
        if (targets.length > 0) this.mockGroupReply(gid, msg.seq, targets)
        break
      }
      case 'hub_group_assign': {
        const gid = String(cmd.payload?.group_id ?? '')
        const group = this.hubGroup(gid)
        if (!group) { this.respondErr(cmd, '群组不存在或已删除'); break }
        const target = String(cmd.payload?.agent_id ?? cmd.payload?.to_agent ?? '').trim()
        const instruction = String(cmd.payload?.instruction ?? '').trim()
        const title = String(cmd.payload?.title ?? '').trim()
        const clientID = String(cmd.payload?.client_msg_id ?? '')
        if (!target) { this.respondErr(cmd, 'to_agent 不能为空（也接受 agent_id）'); break }
        if (!instruction) { this.respondErr(cmd, 'instruction 不能为空'); break }
        if (!this.hubGroupMemberIDs(gid).includes(target)) { this.respondErr(cmd, '目标不是该群成员'); break }
        const cacheKey = `${gid}:${clientID}`
        const cached = clientID ? this.hubGroupAssigns.get(cacheKey) : undefined
        if (cached) { this.respond(cmd, cached); break }
        const taskID = `task_mock_${++this.hubGroupTaskNo}`
        const agent = this.hubAgents.find((a) => a.id === target)
        const name = String(agent?.name ?? target)
        const task: Record<string, unknown> = {
          id: taskID, root_task_id: taskID, parent_task_id: null, chain: [taskID],
          origin: { kind: 'human', group_id: gid }, target: { kind: 'agent', agent_id: target, group_id: gid, session_id: `hub.${target}.g.${gid}` },
          title: title || instruction.split('\n')[0].slice(0, 40), instruction,
          callback: 'agent_end', status: 'queued', attempt: 1,
          created_at: new Date().toISOString(), updated_at: new Date().toISOString(),
        }
        this.hubGroupTasks.set(taskID, task)
        const assignMsg = this.hubGroupAppend(gid, {
          kind: 'text', sender: { kind: 'human' }, text: `@${name} ${instruction}`,
          refs: { client_msg_id: clientID, task_id: taskID, intent: 'assign', mentions: [target] },
        })
        this.hubGroupEmitMessage(gid, assignMsg)
        this.emit({
          event_type: 'hub_round', group_id: gid,
          round: { id: `rnd_mock_${assignMsg.seq}`, group_id: gid, trigger_seq: assignMsg.seq, targets: [target], dropped: 0 },
        })
        const response = {
          task, task_id: taskID, status: 'queued', to_agent: target, seq: assignMsg.seq, dispatched: false,
          note: '目标当前正忙：任务已入队（queued），对方回合结束后由对话控制器派发。',
        }
        if (clientID) this.hubGroupAssigns.set(cacheKey, response)
        this.hubGroupSetConversation(gid, 'running', { turns: 1, depth: 1, queue: 1 })
        this.respond(cmd, response)
        const gen = this.hubGroupGen.get(gid) ?? 0
        // 脚本化任务生命周期：queued → dispatched → running → completed（任务卡回群）。
        // 停止（hub_conversation_stop）会换代，下面所有未到点的回调直接作废（N9）。
        this.afterBg(1_200, () => {
          if ((this.hubGroupGen.get(gid) ?? 0) !== gen) return
          task.status = 'dispatched'
          task.updated_at = new Date().toISOString()
          this.hubGroupTaskUpdate(task, gid)
          this.hubGroupSetConversation(gid, 'running', { turns: 1, depth: 1, queue: 0 })
          this.emit({ event_type: 'hub_agent_status', agent_id: target, status: 'running' })
        })
        this.mockGroupReply(gid, assignMsg.seq, [target], {
          startMs: 700,
          reply: '先核对三家价格，再生成两页简报，结论放开头。',
        })
        this.afterBg(2_400, () => {
          if ((this.hubGroupGen.get(gid) ?? 0) !== gen) return
          const summary = '已生成两页简报：价格对比、结论与风险都在里面。'
          const cardMsg = this.hubGroupAppend(gid, {
            kind: 'task_result', sender: { kind: 'agent', agent_id: target }, text: summary,
            refs: {
              task_id: taskID, status: 'completed', agent_id: target, target_agent_id: target,
              // 人派的：卡片自带 origin 快照，任务列表没加载也能显示「你 → Writer」。
              origin_kind: 'human',
              title: String(task.title ?? ''), duration_ms: 18_400,
              usage: { input: 12_000, output: 3_000, cost_priced: true, cost_usd: 0.03 },
              artifacts: [{ name: 'pricing-v3.md', path: 'out/pricing-v3.md', kind: 'created', size: 2140 }],
              error: '',
            },
          })
          this.hubGroupEmitMessage(gid, cardMsg)
          task.status = 'completed'
          task.updated_at = new Date().toISOString()
          task.result = {
            finish_reason: 'stop', summary,
            usage: { input: 12_000, output: 3_000, cost_priced: true, cost_usd: 0.03 },
            artifacts: [{ name: 'pricing-v3.md', path: 'out/pricing-v3.md', kind: 'created', size: 2140 }],
          }
          this.hubGroupTaskUpdate(task, gid)
          this.emit({ event_type: 'hub_agent_status', agent_id: target, status: 'idle' })
          if (this.hubGroupConversations.get(gid)?.status !== 'stopped') {
            this.hubGroupSetConversation(gid, 'running', { turns: 3, depth: 1, queue: 0 })
          }
        })
        break
      }
      case 'hub_group_update': {
        const gid = String(cmd.payload?.group_id ?? '')
        const group = this.hubGroup(gid)
        if (!group) { this.respondErr(cmd, '群组不存在'); break }
        const patch = (cmd.payload?.patch ?? {}) as Record<string, unknown>
        if (typeof patch.name === 'string') {
          const name = patch.name.trim()
          if (!name) { this.respondErr(cmd, '群名称不能为空'); break }
          if (this.hubGroups.some((g) => String(g.id) !== gid && String(g.name ?? '').trim() === name)) {
            this.respondErr(cmd, '已存在同名群组')
            break
          }
          group.name = name
        }
        if (patch.policy && typeof patch.policy === 'object' && !mockGroupModeOK((patch.policy as Record<string, unknown>).mode)) {
          this.respondErr(cmd, `群模式只能是 ask/auto/readonly（got=${String((patch.policy as Record<string, unknown>).mode)}）`)
          break
        }
        if (patch.policy && typeof patch.policy === 'object') {
          group.policy = { ...(group.policy as Record<string, unknown>), ...mockGroupPolicyFilter(patch.policy) }
        }
        if (typeof patch.owner_agent_id === 'string' && patch.owner_agent_id.trim()) {
          // owner 转让是成对改写（与 bridge 的 hubGroupUpdate 同语义）：旧 owner 降 member、新 owner 升 owner。
          const want = patch.owner_agent_id.trim()
          const members = mockGroupMembers(group)
          if (!members.some((m) => m.agent_id === want)) {
            this.respondErr(cmd, '新 owner 必须是群成员')
            break
          }
          const prev = String(group.owner_agent_id ?? '')
          for (const m of members) {
            if (m.agent_id === prev) m.role = 'member'
            if (m.agent_id === want) m.role = 'owner'
          }
          group.members = members
          group.owner_agent_id = want
        }
        if (typeof patch.pinned === 'boolean') group.pinned = patch.pinned
        group.updated_at = new Date().toISOString()
        this.emit({ event_type: 'hub_group_update', group })
        this.respond(cmd, { group })
        break
      }
      case 'hub_group_member_add': {
        const gid = String(cmd.payload?.group_id ?? '')
        const group = this.hubGroup(gid)
        if (!group) { this.respondErr(cmd, '群组不存在或已删除'); break }
        const agentID = String(cmd.payload?.agent_id ?? '').trim()
        if (!agentID) { this.respondErr(cmd, 'agent_id 不能为空'); break }
        const role = String(cmd.payload?.role ?? '').trim().toLowerCase() || 'member'
        if (role === 'observer') {
          this.respondErr(cmd, '角色 "observer" 已删除：群角色只剩 owner/member（只读请用群模式 readonly）')
          break
        }
        if (!this.hubAgents.some((a) => String(a.id ?? '') === agentID)) { this.respondErr(cmd, '智能体不存在'); break }
        const members = mockGroupMembers(group)
        if (members.some((m) => m.agent_id === agentID)) { this.respondErr(cmd, '该智能体已在群里'); break }
        if (members.length >= 12) { this.respondErr(cmd, '群成员上限 12 人'); break }
        members.push({ agent_id: agentID, role, joined_at: new Date().toISOString() })
        group.members = members
        group.updated_at = new Date().toISOString()
        this.emit({ event_type: 'hub_group_update', group })
        this.respond(cmd, { group })
        break
      }
      case 'hub_group_member_remove': {
        const gid = String(cmd.payload?.group_id ?? '')
        const group = this.hubGroup(gid)
        if (!group) { this.respondErr(cmd, '群组不存在或已删除'); break }
        const agentID = String(cmd.payload?.agent_id ?? '').trim()
        if (!agentID) { this.respondErr(cmd, 'agent_id 不能为空'); break }
        if (agentID === String(group.owner_agent_id ?? '')) { this.respondErr(cmd, '不能移除群 owner，请先转让'); break }
        const members = mockGroupMembers(group)
        if (!members.some((m) => m.agent_id === agentID)) { this.respondErr(cmd, '该智能体不在群里'); break }
        group.members = members.filter((m) => m.agent_id !== agentID)
        group.updated_at = new Date().toISOString()
        this.emit({ event_type: 'hub_group_update', group })
        this.respond(cmd, { group })
        break
      }
      case 'hub_group_edit': {
        // P7-01/I3：一条命令提交 name/mode/owner + 成员增删。先在**副本**上全量校验，
        // 全部通过才写回 group —— 任一失败群逐字段不变（与 bridge 同语义）。
        const gid = String(cmd.payload?.group_id ?? '').trim()
        const group = this.hubGroup(gid)
        if (!group || group.deleted) { this.respondErr(cmd, '群组不存在或已删除'); break }
        const nameRaw = cmd.payload?.name
        if (nameRaw !== undefined && nameRaw !== null && typeof nameRaw !== 'string') {
          this.respondErr(cmd, '参数格式错误: name 必须是字符串')
          break
        }
        const name = typeof nameRaw === 'string' ? nameRaw.trim() : undefined
        if (name !== undefined && !name) { this.respondErr(cmd, '群名称不能为空'); break }
        if (name !== undefined && this.hubGroups.some((g) => String(g.id) !== gid && String(g.name ?? '').trim() === name)) {
          this.respondErr(cmd, '已存在同名群组')
          break
        }
        const modeRaw = cmd.payload?.mode
        if (!mockGroupModeOK(modeRaw)) {
          this.respondErr(cmd, `群模式只能是 ask/auto/readonly（got=${String(modeRaw)}）`)
          break
        }
        const ownerRaw = cmd.payload?.owner
        if (ownerRaw !== undefined && ownerRaw !== null && typeof ownerRaw !== 'string') {
          this.respondErr(cmd, '参数格式错误: owner 必须是字符串')
          break
        }
        const addRes = mockGroupEditIDs(cmd.payload?.add_members, 'add_members')
        if (addRes.error) { this.respondErr(cmd, addRes.error); break }
        const removeRes = mockGroupEditIDs(cmd.payload?.remove_members, 'remove_members')
        if (removeRes.error) { this.respondErr(cmd, removeRes.error); break }
        const add = addRes.ids
        const remove = removeRes.ids
        const members = mockGroupMembers(group)
        const existing = new Set(members.map((m) => m.agent_id))
        const removeSet = new Set(remove)
        let failure = ''
        const fail = (msg: string): void => { if (!failure) failure = msg }
        for (const id of add) {
          if (removeSet.has(id)) fail(`同一个智能体不能同时加入和移除: ${id}`)
          else if (existing.has(id)) fail(`该智能体已在群里: ${id}`)
          else if (!this.hubAgents.some((a) => String(a.id ?? '') === id)) fail(`智能体不存在: ${id}`)
        }
        for (const id of remove) {
          if (!existing.has(id)) fail(`该智能体不在群里: ${id}`)
        }
        const owner = typeof ownerRaw === 'string' ? ownerRaw.trim() : String(group.owner_agent_id ?? '')
        if (!owner) fail('owner 不能为空')
        else if (removeSet.has(owner)) fail('不能移除群 owner，请先转让')
        else if (!existing.has(owner) && !add.includes(owner)) fail('群主必须是群成员')
        const finalCount = existing.size - remove.length + add.length
        if (finalCount > 12) fail(`群成员上限 12 人（当前 ${existing.size} 人，改后 ${finalCount} 人）`)
        if (finalCount < 1) fail('至少保留 1 个成员')
        if (failure) { this.respondErr(cmd, failure); break }
        // 校验全过：一次性写回（owner 成对改写，保证恰好一个 owner）。
        const nextMembers = members
          .filter((m) => !removeSet.has(m.agent_id))
          .map((m) => ({ ...m, role: m.agent_id === owner ? 'owner' : 'member' }))
        for (const id of add) {
          nextMembers.push({ agent_id: id, role: id === owner ? 'owner' : 'member', joined_at: new Date().toISOString() })
        }
        group.members = nextMembers
        group.owner_agent_id = owner
        if (name !== undefined) group.name = name
        if (typeof modeRaw === 'string' && modeRaw !== '') {
          group.policy = { ...(group.policy as Record<string, unknown>), mode: modeRaw }
        }
        group.updated_at = new Date().toISOString()
        this.emit({ event_type: 'hub_group_update', group })
        this.respond(cmd, { group })
        break
      }
      case 'hub_mark_read': {
        const gid = String(cmd.payload?.group_id ?? '')
        const seq = Number(cmd.payload?.seq ?? 0)
        if (!gid) { this.respondErr(cmd, 'group_id 或 agent_id 必须给一个'); break }
        if (!(seq > 0)) { this.respondErr(cmd, 'seq 必须为正整数'); break }
        const effective = Math.max(seq, this.hubGroupRead.get(gid) ?? 0)
        this.hubGroupRead.set(gid, effective)
        this.hubGroupLog(gid)
        this.respond(cmd, { seq: effective, human_read_seq: effective })
        break
      }
      case 'hub_conversation_reset': {
        // P6-04 ④ 手动重置本群限制：清零 pair/深度/指纹/队列并解除 waiting_human，
        // **不唤醒任何人**（真 bridge 见 hubConversationReset）。以前 mock 落到
        // `default: respond({})` —— 按钮看起来点得动，状态条却一格都不变。
        const gid = String(cmd.payload?.group_id ?? '')
        if (!this.hubGroup(gid)) { this.respondErr(cmd, '群组不存在'); break }
        this.hubGroupGen.set(gid, (this.hubGroupGen.get(gid) ?? 0) + 1) // 冷却/退避定时器作废
        this.hubGroupDeliveries.set(gid, [])
        const conversation = this.hubGroupSetConversation(gid, 'idle', { turns: 0, depth: 0, queue: 0 })
        this.respond(cmd, { conversation })
        break
      }
      case 'hub_conversation_stop': {
        const gid = String(cmd.payload?.group_id ?? '')
        const stopAgent = String(cmd.payload?.agent_id ?? '').trim()
        if (!this.hubGroup(gid)) { this.respondErr(cmd, '群组不存在'); break }
        if (stopAgent) {
          // P6-08：带 agent_id = 只停这个成员 —— 不换代、不改对话状态，其他成员继续。
          // 真 bridge 只中断该成员在跑的 run + 丢掉它排队的唤醒；mock 用任务状态 +
          // 队列计数表达同一件事（前端文案/按钮状态据此验收）。
          if (!this.hubGroupMemberIDs(gid).includes(stopAgent)) { this.respondErr(cmd, '该智能体不是这个群的成员'); break }
          const stoppedAt = new Date().toISOString()
          let interrupted = 0
          for (const task of this.hubGroupTasks.values()) {
            const target = task.target as { group_id?: string; agent_id?: string } | undefined
            const status = String(task.status ?? '')
            if (String(target?.group_id ?? '') !== gid || String(target?.agent_id ?? '') !== stopAgent) continue
            if (status !== 'dispatched' && status !== 'running') continue
            task.status = 'interrupted'
            task.updated_at = stoppedAt
            task.error = '人类只停了这个成员的群运行'
            interrupted++
            this.hubGroupTaskUpdate(task, gid)
          }
          const prev = this.hubGroupConversations.get(gid) ?? this.mockConversation(gid, 'running')
          const queued = Number(prev.queue_len ?? 0)
          const skipped = queued > 0 ? 1 : 0
          const conversation = queued > 0
            ? this.hubGroupSetConversation(gid, String(prev.status ?? 'running'), {
              turns: Number(prev.turns_used ?? 0), depth: Number(prev.depth ?? 0),
              queue: queued - 1, ...(prev.stop_reason ? { reason: String(prev.stop_reason) } : {}),
            })
            : prev
          const name = String(this.hubAgents.find((a) => String(a.id) === stopAgent)?.name ?? stopAgent)
          const notice = this.hubGroupAppend(gid, {
            kind: 'system', sender: { kind: 'system' },
            text: `已停止「${name}」在本群的运行（中断 ${interrupted} 个 run，跳过 ${skipped} 条排队唤醒），其他成员继续`,
          })
          this.hubGroupEmitMessage(gid, notice)
          this.emit({ event_type: 'hub_agent_status', agent_id: stopAgent, status: 'idle' })
          this.respond(cmd, { conversation, interrupted, skipped, agent_id: stopAgent })
          break
        }
        this.hubGroupGen.set(gid, (this.hubGroupGen.get(gid) ?? 0) + 1)
        // 在飞任务必须结算：换代只作废回调，账本里 queued/dispatched/running 的任务
        // 会一直挂着 —— 前端按 dispatched/running 判「有东西可停」，一次停止之后
        // 再派一次任务，僵尸任务会把停止按钮重新点亮（P3b-07 复审残余 2）。
        // 语义对齐真 bridge：停止中断主 run → AgentEnd 结算为 interrupted。
        const stoppedAt = new Date().toISOString()
        let interrupted = 0
        for (const task of this.hubGroupTasks.values()) {
          const taskGroup = String((task.target as { group_id?: string } | undefined)?.group_id ?? '')
          const status = String(task.status ?? '')
          if (taskGroup !== gid) continue
          if (status !== 'queued' && status !== 'dispatched' && status !== 'running') continue
          task.status = 'interrupted'
          task.updated_at = stoppedAt
          task.error = '人类停止了自动对话，任务已中断'
          interrupted++
          this.hubGroupTaskUpdate(task, gid)
        }
        const prev = this.hubGroupConversations.get(gid) ?? {}
        this.hubGroupDeliveryDropQueued(gid, 'stopped')
        const notice = this.hubGroupAppend(gid, {
          kind: 'system', sender: { kind: 'system' }, text: '人类停止了自动对话，等你继续',
        })
        this.hubGroupEmitMessage(gid, notice)
        const conversation = this.hubGroupSetConversation(gid, 'stopped', {
          turns: Number(prev.turns_used ?? 0), depth: Number(prev.depth ?? 0), queue: 0,
          reason: '人类停止了自动对话，等你继续',
        })
        for (const id of this.hubGroupMemberIDs(gid)) this.emit({ event_type: 'hub_agent_status', agent_id: id, status: 'idle' })
        this.respond(cmd, { conversation, interrupted })
        break
      }
      case 'hub_task_artifact_preview': {
        const taskID = String(cmd.payload?.task_id ?? '').trim()
        const path = String(cmd.payload?.path ?? '').trim()
        if (!taskID) { this.respondErr(cmd, 'task_id 不能为空'); break }
        if (!this.hubGroupTasks.has(taskID)) { this.respondErr(cmd, '任务不存在'); break }
        // fixture：与群任务卡的三件产物一一对应；未知 path 明确失败，不静默空成功。
        if (path === 'out/pricing-v3.md') {
          const content = [
            '# 三家价格对比 v3',
            '',
            '> 两页简报的完整草稿 · Writer',
            '',
            '## 摘要',
            '',
            '- Pro 档性价比最高，三家价差在 $4 以内。',
            '- Team 档只有 Globex 提供 20 席起订。',
            '- 三年期合约平均可再降 12%。',
            '',
            '| 供应商 | 档位 | 月价 | 起订席位 |',
            '| --- | --- | --- | --- |',
            '| Acme | Pro | $20 | 5 |',
            '| Globex | Team | $50 | 20 |',
            '| Initech | Pro | $24 | 8 |',
            '',
            '## 结论',
            '',
            '建议先签 Acme Pro 试运行，季度复核后再谈 Team 档。',
          ].join('\n')
          this.respond(cmd, {
            ok: true, path, name: 'pricing-v3.md', size: content.length,
            lines: content.split('\n').length, truncated: false, binary: false, content,
          })
          break
        }
        if (path === 'out/pricing-v3.csv') {
          const content = [
            'vendor,tier,monthly_usd,seats',
            'Acme,Pro,20,5',
            'Globex,Team,50,20',
            'Initech,Pro,24,8',
            'Acme,Enterprise,80,50',
          ].join('\n')
          this.respond(cmd, {
            ok: true, path, name: 'pricing-v3.csv', size: content.length,
            lines: content.split('\n').length, truncated: false, binary: false, content,
          })
          break
        }
        if (path === 'out/assets/cost-curve.png') {
          // 与 fsReadImage 同一张 120×40 SVG（e2e 断言 naturalWidth=120，别改尺寸）。
          const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="120" height="40"><rect width="120" height="40" fill="#d97a66"/><text x="8" y="26" font-size="14" fill="#ffffff">cost-curve.png</text></svg>'
          const b64 = btoa(Array.from(new TextEncoder().encode(svg), (b) => String.fromCharCode(b)).join(''))
          this.respond(cmd, {
            ok: true, path, name: 'cost-curve.png', size: 184320, lines: 0, truncated: false,
            binary: true, mime: 'image/svg+xml', data_url: `data:image/svg+xml;base64,${b64}`,
          })
          break
        }
        this.respondErr(cmd, `产物不在任务结果清单中: ${path || '(empty)'}`)
        break
      }
      case 'hub_task_list': {
        const tasks = [...this.hubGroupTasks.values()]
        // ?hubFixture=tasks：补「排队 / 失败 / 中断」三种任务态（真实账本在 mock 里只有完成态）。
        if (this.hubFixture() === 'tasks') tasks.push(...this.hubFixtureTasks())
        tasks.sort((a, b) => String(b.created_at).localeCompare(String(a.created_at)))
        this.respond(cmd, { tasks })
        break
      }
      case 'hub_need_list': {
        const status = String(cmd.payload?.status ?? '')
        // ?hubFixture=needs：审批/提问/失败/交接四种 need（原 fixture，逐条不变）；
        // 默认演示页：grp_demo 的审批 + Ask 两条 pending（日常 mock 不再「Needs 恒空」）。
        const needs = (this.hubFixture() === 'needs' ? this.hubFixtureNeeds() : this.hubDemoNeeds())
          .filter((n) => !status || n.status === status)
        this.respond(cmd, { needs })
        break
      }
      case 'hub_need_resolve': {
        const needID = String(cmd.payload?.need_id ?? '').trim()
        if (!needID) { this.respondErr(cmd, 'need_id 不能为空'); break }
        // 两个来源都查：fixture 与场景演示的 id 不重叠，谁在就处理谁。
        const need = this.hubFixtureNeeds().find((n) => n.id === needID)
          ?? this.hubDemoNeeds().find((n) => n.id === needID)
        if (!need) { this.respondErr(cmd, '待处理项不存在'); break }
        // 幂等：已经处理过的 need 不再改状态，只回 already（与真实 bridge 同口径）。
        if (need.status !== 'pending') { this.respond(cmd, { need, already: true }); break }
        const resolution = String(cmd.payload?.resolution ?? '').trim() || 'acknowledged'
        const bad = mockHubNeedResolveCheck(String(need.kind ?? ''), resolution, cmd.payload?.answers)
        if (bad) { this.respondErr(cmd, bad); break }
        // 只把状态改掉：hub_need_list 按 status=pending 过滤，前端刷新后它就消失了。
        need.status = 'resolved'
        need.resolved_at = new Date().toISOString()
        this.respond(cmd, { need, resolution })
        break
      }
      case 'hub_agent_get': {
        const id = String(cmd.payload?.agent_id ?? '')
        const agent = this.hubAgents.find((a) => a.id === id)
        if (!agent) this.respondErr(cmd, '智能体不存在')
        else this.respond(cmd, { agent })
        break
      }
      case 'hub_agent_create': {
        const profile = { ...((cmd.payload?.profile ?? {}) as Record<string, unknown>) }
        // id 必须唯一：原先用 Date.now()，同一毫秒内连建多个会撞出重复 id
        // （群编辑测试一次建 10 个 → 只有 2 个不同 id，成员增删全乱）。
        const id = `ag_mock${(++this.hubAgentCreateNo).toString(36)}`
        const agent = { ...profile, id, persona: 'hub', version: 1 }
        this.hubAgents.push(agent)
        this.respond(cmd, { agent })
        break
      }
      case 'hub_agent_update': {
        const id = String(cmd.payload?.agent_id ?? '')
        const idx = this.hubAgents.findIndex((a) => a.id === id)
        if (idx < 0) { this.respondErr(cmd, '智能体不存在'); break }
        const cur = this.hubAgents[idx]
        const patch = (cmd.payload?.patch ?? {}) as Record<string, unknown>
        const versions = this.hubVersions.get(id) ?? []
        versions.unshift({ version: Number(cur.version ?? 1), saved_at: new Date().toISOString(), profile: JSON.parse(JSON.stringify(cur)) })
        this.hubVersions.set(id, versions)
        // 深合并（真 bridge 的 mergeJSONInto 是深合并）：浅合并会把 tools.allow/mcp 一起清掉，
        // 让 mock 与真机行为不同（P1-09 复核 N5）。
        const next = { ...deepMerge(cur, patch), version: Number(cur.version ?? 1) + 1 }
        this.hubAgents[idx] = next
        this.respond(cmd, { agent: next, effective: 'next_run' })
        break
      }
      case 'hub_agent_delete': {
        const id = String(cmd.payload?.agent_id ?? '')
        const idx = this.hubAgents.findIndex((a) => a.id === id)
        if (idx < 0) { this.respondErr(cmd, '智能体不存在'); break }
        const purge = cmd.payload?.purge === true
        if (purge) this.hubAgents = this.hubAgents.filter((a) => a.id !== id)
        else this.hubAgents[idx] = { ...this.hubAgents[idx], deleted: true }
        this.respond(cmd, { agent_id: id, purged: purge })
        this.emit({ event_type: 'hub_agent_status', agent_id: id, status: purge ? 'deleted' : 'idle' })
        break
      }
      case 'hub_agent_restore': {
        const id = String(cmd.payload?.agent_id ?? '')
        const idx = this.hubAgents.findIndex((a) => a.id === id)
        if (idx < 0) { this.respondErr(cmd, '智能体不存在'); break }
        const next = { ...this.hubAgents[idx], deleted: false, version: Number(this.hubAgents[idx].version ?? 1) + 1 }
        this.hubAgents[idx] = next
        this.respond(cmd, { agent: next })
        break
      }
      case 'hub_agent_versions': {
        const id = String(cmd.payload?.agent_id ?? '')
        const agent = this.hubAgents.find((a) => a.id === id)
        const list = (this.hubVersions.get(id) ?? []).map((v) => ({
          version: v.version,
          saved_at: v.saved_at,
          name: v.profile.name,
          role: v.profile.role,
          provider: v.profile.provider,
          model: v.profile.model,
        }))
        this.respond(cmd, { agent_id: id, current: Number(agent?.version ?? 1), versions: list })
        break
      }
      case 'hub_agent_rollback': {
        const id = String(cmd.payload?.agent_id ?? '')
        const version = Number(cmd.payload?.version ?? 0)
        const idx = this.hubAgents.findIndex((a) => a.id === id)
        const versions = this.hubVersions.get(id) ?? []
        const snap = versions.find((v) => v.version === version)
        if (idx < 0 || !snap) { this.respondErr(cmd, `找不到第 ${version} 版`); break }
        const cur = this.hubAgents[idx]
        versions.unshift({ version: Number(cur.version ?? 1), saved_at: new Date().toISOString(), profile: { ...cur } })
        const next = { ...JSON.parse(JSON.stringify(snap.profile)), id, version: Number(cur.version ?? 1) + 1 }
        this.hubAgents[idx] = next
        this.respond(cmd, { agent: next, restored_from: version })
        break
      }
      case 'hub_agent_prompt_preview': {
        const id = String(cmd.payload?.agent_id ?? '')
        const agent = this.hubAgents.find((a) => a.id === id)
        // 作用域：带非空 group_id = 群变体（真 bridge 的 L1 有 @/assign_task、L2 是群名册）。
        // 演示页要靠它肉眼分辨「前端有没有把 group_id 传下来」，所以这里也分叉；
        // 不带 group_id 保持原 DM 文案（旧调用语义不变）。
        const gid = String(cmd.payload?.group_id ?? '').trim()
        const group = gid ? this.hubGroup(gid) : undefined
        const members = (group?.members as Array<{ agent_id?: string; role?: string }> | undefined) ?? []
        const roster = members
          .map((m) => {
            const aid = String(m.agent_id ?? '')
            const name = this.hubAgents.find((a) => a.id === aid)?.name ?? aid
            return m.role ? `${name}（${m.role}）` : name
          })
          .join('、')
        const layers = [
          { key: 'protocol', title: 'L1 · Hub 协议', text: gid ? 'You are an agent in Agent Hub…（Group scope (mock)：可用 @ 与 assign_task）' : 'You are an agent in Agent Hub…（mock）' },
          { key: 'identity', title: 'L2 · 身份与职责', text: gid ? `群 ${String(group?.name ?? gid)} 名册：${roster}` : `${agent?.name ?? ''} — ${agent?.role ?? ''}` },
        ]
        this.respond(cmd, { agent_id: id, scope: gid ? 'group' : 'dm', group_id: gid, layers, total_chars: layers.reduce((n, l) => n + l.text.length, 0), note: 'L5 技能清单与工具 schema 在请求期由内核装配，不在预览内。' })
        break
      }
      case 'hub_agent_memory': {
        const id = String(cmd.payload?.agent_id ?? '')
        const path = String(cmd.payload?.path ?? '')
        let files = this.hubMemory.get(id)
        if (!files) { files = new Map(); this.hubMemory.set(id, files) }
        if (!path) {
          const entries = [...files.keys()].map((name) => ({ name, size: files.get(name)?.length ?? 0 }))
          this.respond(cmd, { entries, dir: `~/.go-code/hub/agents/${id}/memory` })
          break
        }
        // 读文件给一个真实 IPC 量级的延迟：mock 同步响应会掩盖「回执被迟到的读响应
        // 清空」这类竞态（P1-09 复核 B2 的复现条件）。
        setTimeout(() => this.respond(cmd, { path, content: files.get(path) ?? '', exists: files.has(path) }), 120)
        break
      }
      case 'hub_agent_memory_write': {
        const id = String(cmd.payload?.agent_id ?? '')
        const path = String(cmd.payload?.path ?? '')
        const content = String(cmd.payload?.content ?? '')
        let files = this.hubMemory.get(id)
        if (!files) { files = new Map(); this.hubMemory.set(id, files) }
        const backup = files.has(path) ? `${path}.${Date.now()}.bak` : ''
        files.set(path, content)
        this.respond(cmd, { path, backup, bytes: content.length, effective: 'next_run' })
        break
      }
      default:
        this.respond(cmd, {})
    }
    return Promise.resolve({ ok: true })
  }

  // —— 链路 tab：trace 命令（mock：返回当前会话的示例 trace，供 UI 联调/回归）——
  // 与 bridge 同形：不带 run_id → 摘要列表；带 run_id → 该 trace 的完整 span。
  private mockTraceData(cmd: BridgeCommand, runId: string, wantLatest = false): void {
    const spans: unknown[] = []
    const mk = (o: Record<string, unknown>): void => { spans.push(o) }
    mk({ kind: 'run', run_id: 'mock-run', label: '给链路 tab 加时间轴瀑布图', status: 'done', depth: 0, start_at: 0, dur_ms: 20000 })
    mk({ kind: 'llm', id: 'mock-req-1', run_id: 'mock-run', label: 'llm', model: 'mock-model', status: 'done', start_at: 40, dur_ms: 3200,
      in_tok: 1200, out_tok: 180, cache_tok: 900, cache_write_tok: 140, reason_tok: 120, cost_usd: 0.0021 })
    mk({ kind: 'tool', id: 'mock-tool-1', run_id: 'mock-run', name: 'read_file', label: 'read_file', status: 'done', start_at: 3300, dur_ms: 420 })
    mk({ kind: 'tool', id: 'mock-tool-2', run_id: 'mock-run', name: 'bash', label: 'bash', status: 'error', start_at: 3800, dur_ms: 1500, is_error: true })
    // 与上一条区间重叠 → 触发并行窗口底纹。真实数据实测 22.8% 的 trace 有此形态，
    // 但原示例恰好没有重叠 → 该渲染路径一直是零覆盖（补上后 e2e 可断言）。
    mk({ kind: 'tool', id: 'mock-tool-4', run_id: 'mock-run', name: 'grep', label: 'grep', status: 'done', start_at: 4000, dur_ms: 1100 })
    mk({ kind: 'llm', id: 'mock-req-2', run_id: 'mock-run', label: 'llm', model: 'mock-model', status: 'done', start_at: 5400, dur_ms: 2600,
      in_tok: 2400, out_tok: 260, cache_tok: 2000, cost_usd: 0.0035, retries: 1 })
    mk({ kind: 'compress', run_id: 'mock-run', label: 'compress', status: 'done', start_at: 8100, dur_ms: 1200, before: 42, after: 12, ctx_tokens: 3400 })
    mk({ kind: 'run', run_id: 'mock-sub', parent_id: 'mock-run', label: 'worker', status: 'done', depth: 1, start_at: 9500, dur_ms: 6000 })
    mk({ kind: 'llm', id: 'mock-req-3', run_id: 'mock-sub', label: 'llm', model: 'mock-model', status: 'done', start_at: 9600, dur_ms: 2100, in_tok: 300, out_tok: 40 })
    mk({ kind: 'tool', id: 'mock-tool-3', run_id: 'mock-sub', name: 'grep', label: 'grep', status: 'running', start_at: 11800, dur_ms: 900, task_id: 'tooltask-mock' })
    mk({ kind: 'wait', id: 'mock-q-1', run_id: 'mock-run', label: 'ask_user', status: 'done', start_at: 15600, dur_ms: 2600, wait_type: 'ask_user', questions: 2 })
    const summary = {
      id: 'mock-run', label: '给链路 tab 加时间轴瀑布图', status: 'done', start_at: Date.parse('2026-09-10T12:00:00Z'),
      wall_ms: 20000, spans: spans.length, tools: 4, turns: 3, subs: 1, errors: 1,
      in_tok: 3900, out_tok: 480, cost_usd: 0.0056, meta_bytes: JSON.stringify(spans).length,
    }
    // 列表按「最近在上」：index 0 = 最新（前端点它 = 跟随实时投影），
    // 故这里把示例 trace 放在 index 1（历史位）—— 与真实的「一个会话多条 trace」同形，
    // 便于验证「选中历史 trace → 命令拉详情 → 渲染五类 span」这条路径。
    const older = { ...summary, id: 'mock-run-prev', label: '（历史）给链路 tab 加时间轴瀑布图', start_at: summary.start_at - 600000, meta_bytes: summary.meta_bytes }
    const live = { ...summary, id: 'mock-run-live', label: '（最新）发起对话后这里显示实时链路', start_at: summary.start_at + 60000, wall_ms: 1000, spans: 1, tools: 0, turns: 0, subs: 0, errors: 0, in_tok: 0, out_tok: 0, cost_usd: 0, meta_bytes: 40 }
    const payload: Record<string, unknown> = { traces: [live, older], total: 2, has_more: false }
    // latest=1：列表请求附带最新一条详情（与 bridge 同形；前端刷新兜底用）
    if (wantLatest) payload.latest = { summary: live, spans: spans.slice(0, 1) }
    if (runId && runId === older.id) { payload.found = true; payload.trace = { summary: older, spans } }
    else if (runId && runId === live.id) { payload.found = true; payload.trace = { summary: live, spans: spans.slice(0, 1) } }
    else payload.found = false
    this.respond(cmd, payload)
  }

  // respond/respondErr 的响应走**微任务**（真 bridge 是 stdio 异步，响应永远晚于 send 返回）。
  // 曾经同步 emit：store 里「send 之后才 onCommandResponseOnce」的流程（saveIMConfig /
  // trustHooks / 各保存按钮）在 mock 模式下永远等不到响应 —— UI 表现为点了没反应、
  // 按钮一直 busy。保持异步 = mock 与真 bridge 同形。
  private respond(cmd: BridgeCommand, data: Record<string, unknown>) {
    const delay = this.mockSendDelayMs(cmd)
    // 回显**这条命令的** workspace（真实 bridge 逐命令回显）。不能等到微任务里读 this.ws ——
    // 那时循环里连发的下一条命令已经把它改掉了，三条 list 会全部回同一个 workspace
    //（表现：多项目会话列表串到最后一个项目里）。
    const echoWs = String(cmd.payload?.workspace ?? '') || this.ws
    const emit = () => this.emit({ event_type: 'command_response', id: cmd.id, ok: true, data }, echoWs)
    if (delay > 0) { setTimeout(emit, delay); return }
    queueMicrotask(emit)
  }

  /**
   * 发送类命令的人为响应延迟（仅 mock）：`localStorage['mock.sendDelayMs']`（兼容既有的
   * `mock.loadDelayMs`）里的毫秒值。
   *
   * mock 的响应只隔一个微任务，所以「按下发送后输入框什么时候清空」在本地永远看不出
   * 区别 —— 真 bridge 慢的时候才暴露（乐观气泡已经在时间线上，输入框却要等响应）。
   * 回归脚本用它把 hub_send / hub_group_send 的响应推迟几百毫秒，才能断言「同步就清空」。
   * 只推迟响应：hub_message 事件仍先 emit —— 与真 bridge 的时序一致。
   */
  private mockSendDelayMs(cmd: BridgeCommand): number {
    if (cmd?.type !== 'hub_send' && cmd?.type !== 'hub_group_send') return 0
    // 注意：Node 25 也有内建的 localStorage，它是 getter/setter 且**读一下就会打印
    // --localstorage-file 警告**（污染 Node 测试的 stderr）。所以只在它是「数据属性」时读
    //（Node 测试用 defineProperty 注入纯对象桩）；浏览器里没有这种内建，退回 window.localStorage。
    const desc = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
    const store = desc && 'value' in desc
      ? (desc.value as { getItem?: (key: string) => string | null } | null)
      : (typeof window === 'undefined' ? null : window.localStorage)
    if (!store?.getItem) return 0
    try {
      const raw = store.getItem('mock.sendDelayMs') ?? store.getItem('mock.loadDelayMs') ?? 0
      return Math.max(0, Number(raw) || 0)
    } catch {
      return 0 // 隐私模式等：读不到就保持同步语义
    }
  }

  // respondCode：失败响应带**稳定错误码**（conflict / denied / not_found）。编辑器三条冲突动作
  // 全靠 code 分流，mock 漏掉它就等于这三条路径在无真 bridge 时走不通。
  private respondCode(cmd: BridgeCommand, error: string, code: string, data: Record<string, unknown> = {}) {
    this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error, code, data })
  }

  // fileText：mock 虚拟文件的内容（overlay 优先 → MOCK_FILES 种子 → 占位文本）。
  private fileText(path: string): string {
    const over = this.fileOverlay.get(path)
    if (over != null) return over
    const path2 = this.fileOverlay.get(path.split('/').pop() ?? '')
    if (path2 != null) return path2
    const lines = MOCK_FILES[path] ?? MOCK_FILES[path.split('/').pop() ?? '']
    return lines ? lines.join('\n') : `// ${path}\n// （mock 示例：真 bridge 读取工作区文件）\n`
  }

  // externalChange：**制造一次外部变更**（真 bridge 由 fsnotify 目录监听触发）。
  // 浏览器下没有第二个进程能改文件，e2e/手工验证只能显式打这一枪：
  //   __haiMockExternalChange('/mock/workspace/auth.go')                    // 脏 + 外部改 → 黄条
  //   __haiMockExternalChange('/mock/workspace/auth.go', { deleted: true }) // 删除分支
  // 返回改后的 hash，方便断言。
  // public：mockTransport() 把它挂到 globalThis 上给 e2e/手工验证用（见文件末尾）。
  externalChange(path: string, opts: { deleted?: boolean; content?: string } = {}): string {
    if (opts.deleted) {
      this.fileOverlay.delete(path)
      this.emit({ event_type: 'file_changed', path, by: 'external', deleted: true, timestamp: ts() })
      return ''
    }
    const next = opts.content ?? `${this.fileText(path)}\n// ← 外部改动 ${new Date().toISOString()}`
    this.fileOverlay.set(path, next)
    const hash = mockHash(next)
    this.emit({ event_type: 'file_changed', path, by: 'external', hash, timestamp: ts() })
    return hash
  }

  // respondErr：命令失败响应（真 bridge 同形：ok:false + error；store 侧透出给面板）
  private respondErr(cmd: BridgeCommand, error: string) {
    const delay = this.mockSendDelayMs(cmd)
    const emit = () => this.emit({ event_type: 'command_response', id: cmd.id, ok: false, error })
    if (delay > 0) { setTimeout(emit, delay); return }
    queueMicrotask(emit)
  }

  // emit：事件行注入 workspace + seq；session_id 由调用方显式带（按会话路由）
  private emit(e: Record<string, unknown>, workspace?: string) {
    const line = JSON.stringify({ ...e, workspace: workspace ?? this.ws, seq: ++seq })
    for (const cb of this.cbs) cb(line)
  }

  // after：延迟 fn；sid 决定「该会话是否已 stopped」+ fn 闭包用 sid 发事件。
  // 默认拦截主 run 脚本节点（对齐真 bridge：主停止只 abort 主 run）。
  private after(ms: number, fn: () => void, sid = this.sid, stoppedOk = false) {
    this.timers.push(setTimeout(() => {
      if (stoppedOk || !this.state(sid).stopped) fn()
    }, ms))
  }

  // afterBg：后台任务脚本节点（脱离主 run 存活的部分：promoted 工具回传、子 agent
  // task_* 事件流）——不受主停止 stopped 拦截。对齐 2026-08-30 语义：主「停止」
  // 不影响异步任务；后台任务只经 interrupt_task 精确停止（由任务自身终态标志门控）。
  private afterBg(ms: number, fn: () => void, sid = this.sid) {
    this.after(ms, fn, sid, true)
  }

  private stream(text: string, step = 22, gap = 22, requestId?: string, runId?: string, sid = this.sid, bg = false) {
    let i = 0
    const push = () => {
      if ((!bg && this.state(sid).stopped) || i >= text.length) return
      const chunk = text.slice(i, i + step)
      i += step
      this.emit({ event_type: 'content_chunk', session_id: sid, content: chunk, ...(requestId ? { request_id: requestId } : {}), ...(runId ? { run_id: runId } : {}), timestamp: ts() })
      this.timers.push(setTimeout(push, gap))
    }
    push()
  }

  private think(text: string, at: number, requestId?: string, runId?: string, sid = this.sid, bg = false) {
    this.after(at, () => this.emit({ event_type: 'reasoning_chunk', session_id: sid, content: text, ...(requestId ? { request_id: requestId } : {}), ...(runId ? { run_id: runId } : {}), timestamp: ts() }), sid, bg)
  }

  private llmStart(model = 'deepseek-v4-flash-vision-exp', requestId?: string, runId?: string, sid = this.sid) {
    this.emit({ event_type: 'llm_start', session_id: sid, model, ...(requestId ? { request_id: requestId } : {}), ...(runId ? { run_id: runId } : {}), timestamp: ts() })
  }
  private llmEnd(over: Record<string, unknown>, sid = this.sid) {
    // cost_usd 模拟真 bridge 打标（同价表：Input$0.15 / CacheRead$0.003 / Output$0.6 每 M）
    const u = (over.usage as { Input?: number; CacheRead?: number; CacheWrite?: number; Output?: number } | undefined) ?? {}
    // 上下文占用锚点（context_breakdown 用）：与真 bridge 的 reducer 同口径 —— 最近一次
    // llm_end 的 Input 即当前上下文占用（压缩/清空后会由后续轮次覆盖）。
    if (typeof u.Input === 'number' && u.Input > 0) {
      this.ctxTokens.set(sid, u.Input)
      this.ctxEstimated.set(sid, false) // provider 真实 usage → 真实口径
    }
    const costUsd = ((u.Input ?? 0) * 0.15 + (u.CacheRead ?? 0) * 0.003 + (u.CacheWrite ?? 0) * 0.175 + (u.Output ?? 0) * 0.6) / 1e6
    this.emit({ event_type: 'llm_end', session_id: sid, model: this.model, timestamp: ts(), cost_usd: Number(costUsd.toFixed(8)), ...over })
  }
  private toolStart(id: string, name: string, args: string, runId: string, at: number, sid = this.sid, bg = false) {
    this.after(at, () => this.emit({ event_type: 'tool_run_start', session_id: sid, id, run_id: runId, name, arguments: args, timestamp: ts() }), sid, bg)
  }
  private toolEnd(id: string, name: string, result: string, runId: string, at: number, sid = this.sid, extra?: Record<string, unknown>, bg = false) {
    this.after(at, () => this.emit({ event_type: 'tool_run_end', session_id: sid, id, run_id: runId, name, result, is_error: false, ...(extra ?? {}), timestamp: ts() }), sid, bg)
  }

  // 一整个 LLM 轮：llm_start → think×n → 流式 → llm_end。at = 起始时刻。
  // requestId 使 store 按请求归属流式块（多并发 agent 各回各家）；runId 使子 agent 输出/用量归集到其卡片。
  // 主 agent 轮不显式传 runId → 默认当前主 run（对齐 SDK：llm_end 恒带 run_id）。
  // stoppedOk：主 run 停止（stopped）后仍照常发出的轮（子 agent 后台输出；对齐真实 SDK
  // —— 子 agent 不随主 run abort）。
  private llmTurn(at: number, opts: { think?: string[]; thinkGap?: number; stream?: string; endAt: number; end: Record<string, unknown>; requestId?: string; runId?: string; stoppedOk?: boolean }, sid = this.sid) {
    const runId = opts.runId ?? this.state(sid).curRunId
    const okStop = Boolean(opts.stoppedOk && opts.runId) // 必须显式传 runId（子 agent 轮）才豁免主停止拦截
    // requestId 缺省自动生成：对齐真实 bridge（每轮事件都带 request_id）——
    // 缺省时 store 按 lastLLMBlockId 兜底关联，块级 TTFT 无法结算（content_chunk
    // 的 ttftMs 只在能按 request_id 定位块时挂），消息底部耗时行/输出速度会缺失。
    const rid = opts.requestId ?? `req-${runId}-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`
    // 插话 Poll（对齐 agents/agent_loop 的 pollInputs）：每一轮**主 run** 的起点把
    // 运行中排队的输入消费进来，事件带 injected=true（同一次 run，不另起一轮）。
    // 子 agent 轮（显式传 runId）读不到会话 inbox —— 与真实现一致。
    if (!opts.runId) this.after(Math.max(0, at - 6), () => this.drainInjections(sid), sid)
    // llm_start 也带 run_id（与 SDK 事件自包含一致）：子 agent 轮不建叙述块，输出走其卡片
    this.after(at, () => this.llmStart(this.model, rid, runId, sid), sid, okStop)
    let t = at + 40
    const gap = opts.thinkGap ?? 70
    for (const th of opts.think ?? []) {
      this.think(th, t, rid, runId, sid, okStop)
      t += gap
    }
    if (opts.stream) this.after(t, () => this.stream(opts.stream!, 22, 22, rid, runId, sid, okStop), sid, okStop)
    this.after(opts.endAt, () => this.llmEnd({ ...(runId ? { run_id: runId } : {}), ...(rid ? { request_id: rid } : {}), ...opts.end }, sid), sid, okStop)
  }

  // 某会话收到用户输入：空闲 → 立即开 run；运行中 → 入队（模拟 SDK inbox），脚本结束批量下一轮
  private ask(sid: string, text: string) {
    if (!text.length) return
    this.askBatch(sid, [text])
  }

  // 运行中排队的输入：下一轮 LLM 起点消费进来（injected=true）。与 startRun 的
  // takeBatch 路径区分开 —— 那条是「新运行的开口」，这条是同一个 run 的插话。
  private drainInjections(sid: string) {
    const st = this.state(sid)
    if (!st.askQueue.length) return
    const batch = st.askQueue.slice()
    st.askQueue.length = 0
    this.emit({ event_type: 'user_inputs_consumed', session_id: sid, user_texts: batch, injected: true, timestamp: ts() })
  }

  // 批量输入（客户端暂存队列整队推送）：空闲 → 一批开 run；运行中 → 整批入队（SDK takeBatch 语义）
  private askBatch(sid: string, texts: string[]) {
    if (!texts.length) return
    const st = this.state(sid)
    st.stopped = false // 中断（interrupt 硬停）后下一条输入恢复运行（对齐真 bridge 语义）
    if (st.busy) {
      st.askQueue.push(...texts)
      return
    }
    this.startRun(sid, texts)
  }

  // 一次 run 处理一批（对齐 SDK takeBatch + 插话 Poll）：先发 user_inputs_consumed（本批已消费
  // 进本轮，前端据此把待发送移入对话页），再 agent_start。
  private startRun(sid: string, texts: string[]) {
    const st = this.state(sid)
    st.busy = true
    const runId = `main-${st.runSeq++}`
    st.curRunId = runId
    if (texts.length > 0) {
      this.emit({ event_type: 'user_inputs_consumed', session_id: sid, user_texts: texts, timestamp: ts() })
    }
    this.emit({ event_type: 'agent_start', session_id: sid, run_id: runId, index: 0, content: '处理用户输入', model: this.model, timestamp: ts() })
    const joined = texts.join(' ')
    if (st.mode === 'plan') this.planScript(sid, runId)
    else if (/长任务|sleep 30|移到后台/.test(joined)) {
      st.failPromote = /promote失败/.test(joined) // 「promote失败」钩子：promote_task 命令一律失败（验证回滚）
      this.promoteScript(sid, runId) // 长工具 promote 演示
    }
    else if (/vue/.test(joined)) this.vueScript(sid, runId) // mock 钩子：读 .vue 组件（右侧文件栏高亮验证）
    else if (/readme/i.test(joined)) this.readmeScript(sid, runId) // mock 钩子：读项目 README（右侧 Markdown 预览 + 相对路径图片）
    else if (/codemode|脚本编排|searchTools/i.test(joined)) this.codemodeScript(sid, runId)
    else if (/live output|运行中输出|尾巴|tail -f/i.test(joined)) this.tailScript(sid, runId) // mock 钩子：运行中的输出尾巴（tool_output 节流帧） // mock 钩子：codemode 检索/执行两档（档位徽标 + 结果优先折叠）+ 失败档
    else if (/html|网页预览/.test(joined)) this.htmlScript(sid, runId) // mock 钩子：输出 html 代码块（iframe 实时预览验证）
    else if (/写个网页|写html|write_html/.test(joined)) this.writeHtmlScript(sid, runId) // mock 钩子：write_file 落盘 .html（「打开」右侧浏览器验证）
    else if (/mermaid|流程图|架构图/.test(joined)) this.mermaidScript(sid, runId, /错误|坏/.test(joined)) // mock 钩子：输出 mermaid 图表（markdown 渲染验证）；含「错误/坏」→ 输出语法错误的图（错误回退验证）
    else if (/宽表/.test(joined)) this.wideTableScript(sid, runId) // mock 钩子：输出超宽表格（表格横滚验证；输入「宽表格」命中）
    else if (/长会话|长历史/.test(joined)) this.longHistoryScript(sid, runId) // mock 钩子：一次性注入大量历史消息（切会话滚动定位验证）
    else if (/运行时样例|runtime demo|设计样例/i.test(joined)) this.runtimeDemoScript(sid, runId) // mock 钩子：v2 运行时设计全量样例（工具批处理 / 待办增量 / 压缩 / 子 agent 车道 / 产出）
    else this.normalScript(sid, runId)
  }

  // 脚本结束：运行中如有待发送 → 批量进入下一轮（SDK takeBatch 语义）
  private finishRun(sid: string) {
    const st = this.state(sid)
    if (st.stopped) return
    st.busy = false
    if (st.askQueue.length > 0) {
      const batch = st.askQueue.slice()
      st.askQueue.length = 0
      this.after(80, () => { if (!this.state(sid).stopped) this.startRun(sid, batch) }, sid)
    }
  }

  // ---------- plan 模式：只读调研 + plan_submit ----------
  private planScript(sid: string, runId: string) {
    this.llmTurn(0, {
      think: ['plan 模式：只读调研当前错误处理路径，产出计划，不修改任何文件。'],
      stream: '我先梳理现状：确认 `auth.go` 的错误处理路径。',
      endAt: 700,
      end: { finish_reason: 'tool_call', usage: { Input: 480, Output: 55, CacheRead: 430, CacheWrite: 60, CacheWrite1h: 60, TotalTokens: 535 }, tool_calls: [{ id: 'p-1', name: 'list_dir', arguments: '{"path":"."}' }] },
    }, sid)
    this.toolStart('p-1', 'list_dir', '{"path":"."}', runId, 720, sid)
    this.toolEnd('p-1', 'list_dir', 'auth.go\nauth_test.go\ngo.mod\nREADME.md', runId, 790, sid)
    this.llmTurn(820, {
      think: ['读取 auth.go 前 200 行，确认 Login 的错误分支。'],
      stream: '读取 `auth.go`。',
      endAt: 1300,
      end: { finish_reason: 'tool_call', usage: { Input: 640, Output: 40, CacheRead: 600, CacheWrite: 40, TotalTokens: 680 }, tool_calls: [{ id: 'p-2', name: 'read_file', arguments: '{"path":"auth.go","start_line":1,"end_line":200}' }] },
    }, sid)
    this.toolStart('p-2', 'read_file', '{"path":"auth.go","start_line":1,"end_line":200}', runId, 1320, sid)
    this.toolEnd('p-2', 'read_file', readResult('auth.go', 1, 200), runId, 1400, sid)
    this.llmTurn(1440, {
      think: ['确认 jwt 库是否已导出 ErrTokenExpired：grep 全仓。'],
      stream: 'grep 确认 `jwt.ErrTokenExpired` 是否可用。',
      endAt: 1900,
      end: { finish_reason: 'tool_call', usage: { Input: 720, Output: 36, CacheRead: 680, TotalTokens: 756 }, tool_calls: [{ id: 'p-3', name: 'grep', arguments: '{"pattern":"jwt.ErrTokenExpired","path":"."}' }] },
    }, sid)
    this.toolStart('p-3', 'grep', '{"pattern":"jwt.ErrTokenExpired","path":"."}', runId, 1920, sid)
    this.toolEnd('p-3', 'grep', '命中：jwt 库已导出 jwt.ErrTokenExpired', runId, 1980, sid)
    this.llmTurn(2020, {
      think: ['方案确定：Login 错误分支先判 jwt.ErrTokenExpired → 401 + token_expired 错误码，其余错误仍回 500；go test 回归。'],
      stream: '**修复计划**\n\n1. `auth.go`：`Login` 错误分支先判 `jwt.ErrTokenExpired` → 401 + `token_expired` 错误码，其余错误仍回 500；\n2. `go test ./auth` 回归。',
      endAt: 2600,
      end: { finish_reason: 'tool_call', usage: { Input: 1100, Output: 120, CacheRead: 1000, CacheWrite: 100, CacheWrite1h: 100, TotalTokens: 1220 }, tool_calls: [{ id: 'p-4', name: 'plan_submit', arguments: '{"plan":"1. Login 过期分支 → 401 + token_expired…2. 回归"}' }] },
    }, sid)
    this.toolStart('p-4', 'plan_submit', '{"plan":"1. Login 过期分支 → 401 + token_expired…"}', runId, 2620, sid)
    this.toolEnd('p-4', 'plan_submit', 'plan submitted: 1. Login 过期分支 → 401 + token_expired 错误码…', runId, 2700, sid)
    this.llmTurn(2740, {
      stream: '计划已提交，等待确认后进入执行。',
      endAt: 3200,
      end: { finish_reason: 'stop', usage: { Input: 200, Output: 30, CacheRead: 180, TotalTokens: 230 } },
    }, sid)
    this.after(3220, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 1, content: '计划已提交', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.after(3260, () => this.finishRun(sid), sid)
  }

  // ---------- vue 钩子：读 .vue 单文件组件（右侧文件栏高亮验证） ----------
  private vueScript(sid: string, runId: string) {
    this.llmTurn(0, {
      think: ['读取 App.vue，确认组件结构。'],
      stream: '读取 `App.vue`。',
      endAt: 700,
      end: { finish_reason: 'tool_call', usage: { Input: 300, Output: 30, CacheRead: 260, TotalTokens: 330 }, tool_calls: [{ id: 'v-1', name: 'read_file', arguments: '{"path":"App.vue","start_line":1,"end_line":200}' }] },
    }, sid)
    this.toolStart('v-1', 'read_file', '{"path":"App.vue","start_line":1,"end_line":200}', runId, 720, sid)
    this.toolEnd('v-1', 'read_file', readResult('App.vue', 1, 200), runId, 800, sid)
    this.llmTurn(840, {
      stream: 'App.vue 已读完：template + script setup + scoped style 三块齐全。',
      endAt: 1500,
      end: { finish_reason: 'stop', usage: { Input: 420, Output: 40, CacheRead: 380, TotalTokens: 460 } },
    }, sid)
    this.after(1560, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 1, content: '读取 App.vue 完成', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.after(1600, () => this.finishRun(sid), sid)
  }

  // ---------- README 钩子：读项目 README（右侧 Markdown 预览 + 相对路径图片验证） ----------
  // 走的是真实内容（MOCK_README_ZH）：图是 brand/ 下的相对路径引用，mock 已把它们改写成
  // Vite 资源 URL，所以点开工具行里的路径就能看到「文档 + 相对路径图片」完整生效 ——
  // 演示、宣传片截图与预览回归共用这一条。
  private readmeScript(sid: string, runId: string) {
    this.llmTurn(0, {
      think: ['用户要看项目 README：直接读工作区里那份真实文档，预览交给右侧文件面板。'],
      stream: '读取项目里的 `README.zh-CN.md`（426 行）。',
      endAt: 700,
      end: { finish_reason: 'tool_call', usage: { Input: 320, Output: 32, CacheRead: 280, TotalTokens: 352 }, tool_calls: [{ id: 'r-1', name: 'read_file', arguments: '{"path":"README.zh-CN.md","start_line":1,"end_line":120}' }] },
    }, sid)
    this.toolStart('r-1', 'read_file', '{"path":"README.zh-CN.md","start_line":1,"end_line":120}', runId, 720, sid)
    this.toolEnd('r-1', 'read_file', readResult('README.zh-CN.md', 1, 120), runId, 900, sid)
    this.llmTurn(940, {
      think: ['README 是 Markdown：默认走渲染预览，不是高亮源码；图是仓库相对路径，预览里应当直接出图。'],
      stream: '已读完前 120 行。点开上面的 `README.zh-CN.md` 可看完整文档：标题、表格、徽标和 `brand/` 下的截图都是渲染后的效果，不是源码。',
      endAt: 1900,
      end: { finish_reason: 'stop', usage: { Input: 640, Output: 70, CacheRead: 600, TotalTokens: 710 } },
    }, sid)
    this.after(1960, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 1, content: 'README 预览已就绪', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.after(2000, () => this.finishRun(sid), sid)
  }

  // ---------- 运行中输出尾巴（tool_output）：设计 v2 §18.2「Live output」 ----------
  // 真 bridge 的口径：每 250 ms 一帧、每帧 ≤ 4 KiB、语义是**替换**（不是追加）。
  // 这里按同样的节奏发 8 帧累积文本，让前端那条「贴底的窗口 + 逐行刻度槽」能被真数据驱动。
  private tailScript(sid: string, runId: string): void {
    const id = `call-tail-${Date.now()}`
    this.llmTurn(0, {
      think: ['跑一次带 -race 的集成测试：命令要跑几秒，期间只有输出尾巴能证明它活着。'],
      stream: '先跑起来，边跑边看输出（尾巴只给人看，模型只拿最终结果）。',
      endAt: 700,
      end: { usage: { Input: 1800, Output: 48, CacheRead: 1600, CacheWrite: 0 }, finish_reason: 'tool_calls' },
    }, sid)
    this.toolStart(id, 'bash', JSON.stringify({ command: 'go test ./internal/run -race' }), runId, 800, sid)
    const frames = [
      '+0.18 === RUN   TestCheckpointResume',
      '+1.02 WARN  checkpoint encode took 412ms',
      '+1.24 --- PASS: TestCheckpointResume (0.84s)',
      '+1.26 === RUN   TestMergeConcurrentFlush',
      '+2.08 FAIL  merge: peak rss 452MB > 256MB',
      '+2.11 === RUN   TestCheckpointResume/rotate',
      '+2.86 --- PASS: TestCheckpointResume/rotate',
      '+3.02 ok    internal/run  3.02s',
    ]
    let acc = ''
    frames.forEach((line, i) => {
      acc = acc ? `${acc}\n${line}` : line
      const tail = acc
      const total = new TextEncoder().encode(tail).length
      this.after(1000 + i * 250, () => this.emit({
        event_type: 'tool_output', session_id: sid, id, run_id: runId,
        seq: i + 1, tail, total_bytes: total, truncated: false, timestamp: ts(),
      }), sid)
    })
    this.toolEnd(id, 'bash', 'ok  internal/run  3.02s\n--- PASS: TestCheckpointResume', runId, 1000 + frames.length * 250 + 240, sid)
    this.llmTurn(1000 + frames.length * 250 + 400, {
      stream: '测试跑完了：`TestCheckpointResume` 与它的 rotate 子用例都过，`TestMergeConcurrentFlush` 因为峰值内存超限失败。',
      endAt: 1000 + frames.length * 250 + 1400,
      end: { usage: { Input: 2400, Output: 96, CacheRead: 2200, CacheWrite: 0 }, finish_reason: 'stop' },
    }, sid)
    // 主 run 的结算边界：折叠行（Worked for）与轮尾账（tokens）都以它为闸门
    this.after(1000 + frames.length * 250 + 1500, () => this.emit({
      event_type: 'agent_end', session_id: sid, run_id: runId, index: 1,
      content: '测试跑完', finish_reason: 'end', model: this.model, timestamp: ts(),
    }), sid)
  }

  // ---------- codemode 钩子：脚本编排行（档位徽标 + 结果优先折叠） ----------
  // 三档各来一条，覆盖这次改动的全部视觉分支：
  //   ① Search   —— 只 searchTools（host_ops 非零、nested_calls 为空）→ 检索徽标 + 「找回 N 个工具」
  //   ② Execute  —— 有 nested_calls → 执行徽标 + 「N 次调用」+ 嵌套清单
  //   ③ 失败     —— 表头 Script failed → 失败样式（结局 chip 的 err 分支）
  // 结果文本刻意用**真实形态**（Script completed / Wall time / Output: 三行表头 + JSON）：
  // 表头剥离与结果摘要都依赖它，用编造的文本演示不出真实效果。
  private codemodeScript(sid: string, runId: string) {
    const searchScript = '// @options: {"max_output_tokens": 4000}\nconst hits = await searchTools("ai-test", 50);\nreturn { count: hits.tools.length, names: hits.tools.map(t => t.name) };'
    const searchResult = 'Script completed\nWall time 0.1 seconds\nOutput:\n'
      + JSON.stringify({ count: 28, names: ['copy_scenario', 'create_environment', 'create_scenario', 'create_variable_set', 'describe_platform'] }, null, 1)
    const execScript = 'const hits = await searchTools("scenario");\nconst first = hits.tools[0].name;\nconst out = await tools.bash({ command: "go test ./auth" });\nconst err = await tools.read_file({ path: "auth.go" });\nreturn { ran: out.exit_code, lines: err.split("\\n").length };'
    // 长输出：验证「已折叠 N 行」+ spill 路径点名（尾部带 [Full output: …] 是引擎的既有文案）
    const execResult = 'Script completed\nWall time 1.4 seconds\nOutput:\n'
      + JSON.stringify({ ran: 0, lines: 842 }, null, 1)
      + '\n' + Array.from({ length: 26 }, (_, i) => `ok  \tgithub.com/example/auth\t0.0${i % 10}s`).join('\n')
      + '\n[Full output: /tmp/hai-harness-codemode-spill-1234/out.txt (read with offset/limit)]'
    const failScript = '// @options: {"timeout_ms": 60000}\nthrow new Error("boom");'
    const failResult = 'Script failed\nWall time 0.3 seconds\nOutput:\n[script error] Error: boom\n    at <anonymous>:4:7'

    const nested = [
      { id: 'n1', name: 'bash', args: '{"command":"go test ./auth"}', result: 'ok github.com/example/auth 0.04s', is_error: false, duration: 4_200_000 },
      { id: 'n2', name: 'read_file', args: '{"path":"auth.go"}', result: 'package auth\n…', is_error: false, duration: 900_000 },
    ]

    this.llmTurn(0, {
      requestId: `r-${runId}-cm1`, runId,
      think: ['用户要看 codemode 的渲染：先做一次纯检索（只 searchTools、不调工具）——这一档该显示「检索」而不是「执行」。'],
      stream: '先用脚本查一下 `ai-test` 这个 MCP 下有哪些工具：这是**纯检索**（`searchTools` 是保留操作，不算工具调用）。',
      endAt: 700,
      end: { finish_reason: 'tool_call', usage: { Input: 1500, Output: 90, CacheRead: 1400, TotalTokens: 1590 }, tool_calls: [{ id: 'cm-1', name: 'codemode', arguments: JSON.stringify({ code: searchScript }) }] },
    }, sid)
    this.toolStart('cm-1', 'codemode', JSON.stringify({ code: searchScript }), runId, 720, sid)
    this.toolEnd('cm-1', 'codemode', searchResult, runId, 940, sid, {
      host_ops: { search: 1, describe: 0 },
      structured: { ok: true, truncated: false, nested_calls: 0, host_ops: { search: 1, describe: 0 } },
    })

    this.llmTurn(1000, {
      requestId: `r-${runId}-cm2`, runId,
      think: ['再演示「执行」档：脚本里既 searchTools 现查、又真调了 bash/read_file —— 有 nested_calls，档位必须是执行。'],
      stream: '再跑一次**执行档**：脚本里先现查工具名，再真调 `bash` 与 `read_file`（这次有实际副作用）。',
      endAt: 1700,
      end: { finish_reason: 'tool_call', usage: { Input: 1800, Output: 110, CacheRead: 1700, TotalTokens: 1910 }, tool_calls: [{ id: 'cm-2', name: 'codemode', arguments: JSON.stringify({ code: execScript }) }] },
    }, sid)
    this.toolStart('cm-2', 'codemode', JSON.stringify({ code: execScript }), runId, 1720, sid)
    this.toolEnd('cm-2', 'codemode', execResult, runId, 2060, sid, {
      nested_calls: nested,
      host_ops: { search: 1, describe: 0 },
      structured: { ok: true, truncated: true, nested_calls: 2, host_ops: { search: 1, describe: 0 }, full_output_path: '/tmp/hai-harness-codemode-spill-1234/out.txt' },
    })

    this.llmTurn(2120, {
      requestId: `r-${runId}-cm3`, runId,
      think: ['再演示失败档：Script failed 的表头必须让结局 chip 走错误样式，而不是被当成普通输出。'],
      stream: '最后一条演示**失败档**：脚本抛错，结局 chip 应显示「失败」。',
      endAt: 2800,
      end: { finish_reason: 'tool_call', usage: { Input: 1900, Output: 80, CacheRead: 1850, TotalTokens: 1980 }, tool_calls: [{ id: 'cm-3', name: 'codemode', arguments: JSON.stringify({ code: failScript }) }] },
    }, sid)
    this.toolStart('cm-3', 'codemode', JSON.stringify({ code: failScript }), runId, 2820, sid)
    // 必须**排在 start 之后**发：以前这里是同步 this.emit(...)，于是 tool_run_end 在
    // tool_run_start 之前就到了（脚本构建时就发出），store 找不到对应行 → 丢掉这次结束，
    // 那一行永远停在 running（实测：失败档的进度条一直显示 Execute · running · 0s）。
    this.after(2900, () => this.emit({
      event_type: 'tool_run_end', session_id: sid, id: 'cm-3', run_id: runId, name: 'codemode',
      result: failResult, is_error: true, timestamp: ts(),
      structured: { ok: false, truncated: false, nested_calls: 0, script_error: 'Error: boom' },
    }), sid)

    this.llmTurn(2900, {
      requestId: `r-${runId}-cm4`, runId,
      think: ['三条演示齐了：纯检索（检索档）、真干活（执行档）、抛错（失败档）。'],
      stream: '上面三条分别是 **检索档 / 执行档 / 失败档**：头部右侧的徽标、以及结果折叠块里的「结局 · 墙钟 · 数字摘要」一行，就是这次改动的重点。点「查看脚本」可以展开 JS 源码。',
      endAt: 3700,
      end: { finish_reason: 'stop', usage: { Input: 2200, Output: 140, CacheRead: 2100, TotalTokens: 2340 } },
    }, sid)
    this.after(3760, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 1, content: 'codemode 渲染演示完成', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.after(3800, () => this.finishRun(sid), sid)
  }

  // ---------- html 钩子：输出 ```html 代码块（iframe 沙箱实时预览验证） ----------
  // 三种形态：完整 <html> 文档 / HTML 片段（自动包骨架）/ 带内联 <script> 交互。
  private htmlScript(sid: string, runId: string) {
    const demo1 = '下面是一个 **完整 HTML 文档**（深色卡片 + 按钮 hover 动效）：\n\n'
      + '```html\n'
      + '<!doctype html>\n'
      + '<html lang="zh">\n'
      + '<head>\n'
      + '<meta charset="utf-8">\n'
      + '<style>\n'
      + '  body { font-family: system-ui, sans-serif; background: #1e1e2e; display: flex; justify-content: center; align-items: center; min-height: 200px; margin: 0; }\n'
      + '  .card { background: #2a2a3c; color: #e4e4f0; border-radius: 12px; padding: 24px 32px; box-shadow: 0 8px 24px rgba(0,0,0,.4); text-align: center; }\n'
      + '  .card h2 { margin: 0 0 8px; color: #8be9fd; }\n'
      + '  .card button { margin-top: 12px; padding: 8px 20px; border: 0; border-radius: 8px; background: #50fa7b; color: #1e1e2e; font-size: 14px; font-weight: 600; cursor: pointer; transition: transform .15s, box-shadow .15s; }\n'
      + '  .card button:hover { transform: translateY(-2px); box-shadow: 0 4px 12px rgba(80,250,123,.4); }\n'
      + '  .card button:active { transform: translateY(0); }\n'
      + '</style>\n'
      + '</head>\n'
      + '<body>\n'
      + '  <div class="card">\n'
      + '    <h2>实时预览</h2>\n'
      + '    <p>这个 HTML 运行在沙箱 iframe 里</p>\n'
      + '    <button onclick="document.querySelector(\'p\').textContent = \'按钮被点击了！\'">点我试试</button>\n'
      + '  </div>\n'
      + '</body>\n'
      + '</html>\n'
      + '```\n\n'
      + '再来一个 **HTML 片段**（无 <html> 骨架，自动补齐；带内联脚本做交互）：\n\n'
      + '```html\n'
      + '<style>\n'
      + '  .counter { font-family: system-ui; text-align: center; padding: 20px; }\n'
      + '  .counter .num { font-size: 48px; font-weight: 700; color: #e74c3c; }\n'
      + '  .counter button { font-size: 18px; padding: 6px 18px; margin: 4px; border-radius: 8px; border: 1px solid #bbb; cursor: pointer; background: #f8f9fa; }\n'
      + '  .counter button:hover { background: #e9ecef; }\n'
      + '</style>\n'
      + '<div class="counter">\n'
      + '  <div class="num" id="n">0</div>\n'
      + '  <button onclick="document.getElementById(\'n\').textContent = +document.getElementById(\'n\').textContent + 1">+1</button>\n'
      + '  <button onclick="document.getElementById(\'n\').textContent = 0">归零</button>\n'
      + '</div>\n'
      + '```\n\n'
      + '最后一个 **长页面 demo**（内容超高 → 预览封顶 560px 内滚，可点「在浏览器打开」到右侧浏览器看完整）：\n\n'
      + '```html\n'
      + '<!doctype html>\n'
      + '<html lang="zh">\n'
      + '<head>\n'
      + '<meta charset="utf-8">\n'
      + '<style>\n'
      + '  body { font-family: system-ui, sans-serif; max-width: 640px; margin: 0 auto; padding: 24px; color: #333; line-height: 1.7; }\n'
      + '  h1 { color: #2c3e50; border-bottom: 2px solid #3498db; padding-bottom: 8px; }\n'
      + '  h2 { color: #3498db; margin-top: 28px; }\n'
      + '  .box { background: #ecf9ff; border-left: 4px solid #3498db; padding: 12px 16px; border-radius: 0 8px 8px 0; margin: 16px 0; }\n'
      + '  code { background: #f4f4f4; padding: 2px 6px; border-radius: 4px; font-size: 14px; }\n'
      + '  table { border-collapse: collapse; width: 100%; margin: 16px 0; }\n'
      + '  th, td { border: 1px solid #ddd; padding: 8px 12px; text-align: left; }\n'
      + '  th { background: #f8f9fa; }\n'
      + '</style>\n'
      + '</head>\n'
      + '<body>\n'
      + '  <h1>长页面演示</h1>\n'
      + '  <p>这个页面内容很长，用于验证预览高度上限。滚动看全，或点「在浏览器打开」到右侧浏览器独立查看。</p>\n'
      + '  <div class="box">\n'
      + '    <strong>提示：</strong>预览区封顶 560px，超高内容在框内滚动；点「在浏览器打开」在右侧浏览器独立查看。\n'
      + '  </div>\n'
      + '  <h2>第一节：背景</h2>\n'
      + Array.from({ length: 6 }, (_, k) => `  <p>第 ${k + 1} 段背景介绍文字。这里展开项目的来龙去脉、技术选型与架构决策，让页面足够高以展示滚动行为。上下文包括需求分析、竞品调研与初步方案设计，内容较长以撑满可视区域。</p>`).join('\n')
      + '  <h2>第二节：实现细节</h2>\n'
      + Array.from({ length: 6 }, (_, k) => `  <p>第 ${k + 1} 段实现细节。描述核心模块划分、接口设计与数据流，附关键代码片段 <code>func main() {}</code> 与部署注意事项。同样以充实的内容填充页面高度。</p>`).join('\n')
      + '  <h2>数据对比</h2>\n'
      + '  <table>\n'
      + '    <tr><th>方案</th><th>延迟</th><th>成本</th><th>维护</th></tr>\n'
      + '    <tr><td>方案 A</td><td>12ms</td><td>低</td><td>中</td></tr>\n'
      + '    <tr><td>方案 B</td><td>8ms</td><td>高</td><td>低</td></tr>\n'
      + '    <tr><td>方案 C</td><td>20ms</td><td>极低</td><td>高</td></tr>\n'
      + '  </table>\n'
      + '  <h2>第三节：结论</h2>\n'
      + Array.from({ length: 4 }, (_, k) => `  <p>第 ${k + 1} 段结论与后续规划。总结当前进展、风险与下一步里程碑，同时给出版本演进路线与回滚策略，收束整篇长文。</p>`).join('\n')
      + '  <p style="text-align:center;color:#999;margin-top:24px">— 文档结束 —</p>\n'
      + '</body>\n'
      + '</html>\n'
      + '```'
    this.llmTurn(0, {
      think: ['用 html 代码块做实时预览演示。'],
      stream: demo1,
      endAt: 1600,
      end: { finish_reason: 'stop', usage: { Input: 300, Output: 220, CacheRead: 260, TotalTokens: 580 } },
    }, sid)
    this.after(1700, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 1, content: 'html 预览已输出', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.after(1740, () => this.finishRun(sid), sid)
  }

  // ---------- write_html 钩子：write_file 落盘 .html（工具卡「打开」→ file:// 验证） ----------
  // 写一个真实 html 文件（MOCK_WRITE_HTML 内容）→ tool_run_end 带 diff.path。
  private writeHtmlScript(sid: string, runId: string) {
    const HTML_FILE = 'demo-page.html'
    const content = '<!doctype html>\n<html lang="zh">\n<head>\n<meta charset="utf-8">\n' +
      '<style>\n  body { font-family: system-ui, sans-serif; background: #f0f2f5; display: flex; justify-content: center; align-items: center; min-height: 100vh; margin: 0; }\n' +
      '  .card { width: 300px; background: #fff; border-radius: 16px; padding: 24px; box-shadow: 0 10px 30px rgba(0,0,0,.08); text-align: center; }\n' +
      '  .card h2 { margin: 0 0 8px; color: #2c3e50; }\n' +
      '  .card p { color: #666; font-size: 14px; }\n' +
      '  .card button { margin-top: 12px; padding: 8px 20px; border: 0; border-radius: 8px; background: #3498db; color: #fff; cursor: pointer; }\n' +
      '</style>\n</head>\n<body>\n  <div class="card">\n' +
      '    <h2>这是落盘的 HTML 文件</h2>\n    <p>由 write_file 写入 demo-page.html，经 file:// 在右侧浏览器加载。</p>\n' +
      '    <button onclick="this.textContent=\'已点击 ✓\'">点我</button>\n  </div>\n</body>\n</html>'
    this.llmTurn(0, {
      think: ['生成一个演示 HTML 页面并落盘为 demo-page.html。'],
      stream: '我来写一个演示页面并保存到 `demo-page.html`。',
      endAt: 700,
      end: { finish_reason: 'tool_call', usage: { Input: 200, Output: 40, CacheRead: 180, TotalTokens: 240 }, tool_calls: [{ id: 'w-1', name: 'write_file', arguments: `{"path":"${HTML_FILE}"}` }] },
    }, sid)
    this.toolStart('w-1', 'write_file', `{"path":"${HTML_FILE}"}`, runId, 720, sid)
    this.toolEnd('w-1', 'write_file', 'wrote demo-page.html (+21 -0)', runId, 800, sid, {
      diff: { path: HTML_FILE, added: 21, removed: 0, unified: content.split('\n').map((l) => '+' + l).join('\n') },
    })
    this.llmTurn(840, {
      stream: `页面已写入 \`${HTML_FILE}\` —— 工具卡上点「打开」即可在右侧浏览器查看。`,
      endAt: 1500,
      end: { finish_reason: 'stop', usage: { Input: 260, Output: 30, CacheRead: 230, TotalTokens: 290 } },
    }, sid)
    this.after(1560, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 1, content: '写 html 完成', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.after(1600, () => this.finishRun(sid), sid)
  }

  // ---------- 宽表格钩子：输出超宽 markdown 表格（表格横滚验证） ----------
  // 复现用户实测场景：单元格里是不可断的长 token（长路径 / 长标识符）→ 表格 min-content
  // 宽度超过对话列宽。修复前表格被 .narrative{overflow-x:hidden} 裁掉（右侧列看不全、
  // 也滑不动）；修复后由 .md-table-wrap 横滚。
  private wideTableScript(sid: string, runId: string) {
    const table = [
      '审计结果',
      '',
      '| # | 端点 | 身份来源 | 写入业务行 | 审计表 operator_user | 备注 |',
      '| --- | --- | --- | --- | --- | --- |',
      '| 1 | `internal/api/v2/report/offline_handler.go` | ✅ user_id + tenant_id | ❌ 仅落 user_id | ✅（tenant_id > 0） | — |',
      '| 2 | `internal/api/v2/release/offline_handler.go` | ✅ user_id + tenant_id | ❌ 仅 trigger message | ✅（tenant_id > 0） | 与审计行同样漏 tenant_id |',
      '| 3 | `internal/workflow/agents/offline_handler.go` | ⚠️ 仅 user_id | ❌ modify_by / release_user / editor_id | ❌ 断链 | 漏 tenant_id |',
      '| 4 | `internal/robot/release/offline_handler.go` | ✅ user_id + tenant_id | modify_by / release_user / editor_id | ✅ | 覆盖 |',
      '',
      '两点需要你决策：',
      '',
      '1. **#3 漏传 tenant_id** 是明确的缺陷 —— 服务层代码写好了却进不去分支。按仓库规范这属于可复现缺陷，应走 spec → plan → 修。',
      '2. **#1/#2 的 user_id 未落业务表**是与既有实现对齐的现状，不算迁移偏差；但 #1 的 `OfflineInput.UserID` 属于纯死参数，可以考虑清掉或补写。',
      '',
      '窄表（列少、可断词）仍应占满列宽，不出现横条：',
      '',
      '| 项 | 值 |',
      '| --- | --- |',
      '| 状态 | 等待确认 |',
      '| 影响面 | 仅 offline 链路 |',
    ].join('\n')
    this.llmTurn(0, {
      think: ['汇总四条 offline 链路的操作人来源与落库情况，用宽表呈现。'],
      stream: table,
      endAt: 900,
      end: { finish_reason: 'stop', usage: { Input: 320, Output: 260, CacheRead: 280, TotalTokens: 580 } },
    }, sid)
    this.after(1000, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 1, content: '宽表格已输出', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.after(1040, () => this.finishRun(sid), sid)
  }

  // ---------- mermaid 钩子：输出含图表的 markdown（MermaidBlock 渲染验证） ----------
  // bad=true → 输出语法错误的图（验证错误回退显示源码）。
  // 否则输出 mermaid 全类型演示（flowchart / sequence / class / state / er / gantt / pie / mindmap / journey）。
  private mermaidScript(sid: string, runId: string, bad = false) {
    const diagram = bad
      ? '这个图语法有误：\n\n```mermaid\ngraph TD\n  A[开始] -->\n  B --x 悬挂边\n```\n\n下面是确定无法解析的图：\n\n```mermaid\nbogusdiagram\n  this is not valid\n```'
      : `这里是一次输出的 mermaid 全类型演示，从上到下依次是：

**1. flowchart 流程图（分支 + 子图）**

\`\`\`mermaid
flowchart TB
  subgraph 认证
    A[收到请求] --> B{校验 token}
    B -->|过期| C[401 token_expired]
    B -->|损坏| D[401 token_invalid]
    B -->|有效| E[放行]
  end
  subgraph 审计
    C --> F[记录审计]
    D --> F
    E --> G[记录访问]
  end
\`\`\`

**2. sequenceDiagram 时序图**

\`\`\`mermaid
sequenceDiagram
  participant C as 客户端
  participant S as 服务端
  participant DB as 数据库
  C->>S: POST /login
  S->>DB: 查用户
  DB-->>S: 用户+凭证
  alt 凭证有效
    S-->>C: 200 OK
  else 凭证无效
    S-->>C: 401 token_expired
  end
\`\`\`

**3. classDiagram 类图**

\`\`\`mermaid
classDiagram
  class User {
    +string id
    +string name
    +Login() bool
    +Logout() void
  }
  class Session {
    +string token
    +expiresAt time
    +Validate() bool
  }
  class AuthService {
    +Login(req) Resp
    +Refresh(token) Resp
  }
  User --> Session : 持有
  AuthService --> User : 操作
  AuthService --> Session : 签发
\`\`\`

**4. stateDiagram 状态图**

\`\`\`mermaid
stateDiagram-v2
  [*] --> 待支付
  待支付 --> 已支付: 支付成功
  待支付 --> 已取消: 用户取消
  已支付 --> 已发货: 商家发货
  已发货 --> 已完成: 确认收货
  已取消 --> [*]
  已完成 --> [*]
\`\`\`

**5. erDiagram ER 图**

\`\`\`mermaid
erDiagram
  USER ||--o{ ORDER : 下单
  ORDER ||--|{ ORDER_ITEM : 包含
  PRODUCT ||--o{ ORDER_ITEM : 被购买
  USER {
    string id PK
    string name
  }
  ORDER {
    string id PK
    string user_id FK
    string status
  }
  PRODUCT {
    string id PK
    string title
    float price
  }
\`\`\`

**6. gantt 甘特图**

\`\`\`mermaid
gantt
  title 项目排期
  dateFormat YYYY-MM-DD
  section 设计
    需求分析 :a1, 2026-09-01, 3d
    原型设计 :a2, after a1, 4d
  section 开发
    后端开发 :b1, after a2, 7d
    前端开发 :b2, after a2, 7d
  section 测试
    集成测试 :c1, after b1, 3d
    上线发布 :c2, after c1, 2d
\`\`\`

**7. pie 饼图**

\`\`\`mermaid
pie title 流量来源占比
  "直接访问" : 45
  "搜索引擎" : 30
  "社交媒体" : 15
  "外部链接" : 10
\`\`\`

**8. mindmap 思维导图**

\`\`\`mermaid
mindmap
  root((登录系统))
    认证
      密码校验
      Token 签发
      刷新机制
    安全
      限流
      审计日志
      风控策略
    前端
      登录页
      会话管理
\`\`\`

**9. journey 用户旅程**

\`\`\`mermaid
journey
  title 登录体验旅程
  section 打开应用
    启动速度: 5: 用户
    看到登录页: 4: 用户
  section 登录
    输入账号: 3: 用户
    点击登录: 4: 用户
    等待响应: 2: 用户
    进入首页: 5: 用户
\`\`\`

**10. 数学公式（KaTeX，行内 + 块级）**

行内公式：质能方程 $E = mc^2$，欧拉恒等式 $e^{i\\pi} + 1 = 0$，勾股定理 $a^2 + b^2 = c^2$。

块级公式（高斯积分）：

$$
\\int_{-\\infty}^{\\infty} e^{-x^2} dx = \\sqrt{\\pi}
$$

再来看一个贝叶斯定理：

$$
P(A|B) = \\frac{P(B|A) \\cdot P(A)}{P(B)}
$$

以及级数展开：

$$
e^x = \\sum_{n=0}^{\\infty} \\frac{x^n}{n!} = 1 + x + \\frac{x^2}{2!} + \\frac{x^3}{3!} + \\cdots
$$`
    this.llmTurn(0, {
      think: ['用 mermaid 输出全类型图表 + KaTeX 数学公式演示。'],
      stream: diagram,
      endAt: 2600,
      end: { finish_reason: 'stop', usage: { Input: 400, Output: 800, CacheRead: 320, TotalTokens: 1200 } },
    }, sid)
    this.after(2700, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 1, content: 'mermaid 全类型图表 + 数学公式已输出', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.after(2740, () => this.finishRun(sid), sid)
  }

  // ---------- 长会话钩子：一次性注入大量历史消息（content-visibility 滚动定位验证） ----------
  // 模拟「恢复一个很长的会话」：逐个 llm 轮（llm_start → 一次性 content_chunk →
  // llm_end）快速生成 25 条长 assistant 历史，撑出远超一屏的内容。
  // 切回该会话时离屏历史块用 contain-intrinsic-size 估算占位 —— scrollHeight
  // 先偏小、真实布局异步落定后才变大。用于验证切换会话的持续校准贴底。
  private longHistoryScript(sid: string, runId: string) {
    this.emit({ event_type: 'user_inputs_consumed', session_id: sid, user_texts: ['长会话'], timestamp: ts() })
    for (let i = 0; i < 25; i++) {
      const rid = `long-${i}`
      this.emit({ event_type: 'llm_start', session_id: sid, request_id: rid, run_id: runId, model: this.model, timestamp: ts() })
      this.emit({
        event_type: 'content_chunk',
        session_id: sid, request_id: rid, run_id: runId,
        content: `历史消息 ${i + 1}\n\n` + Array.from({ length: 14 }, (_, k) => `这是第 ${i + 1} 条消息的第 ${k + 1} 段正文，用于撑高会话内容，模拟真实长会话的渲染体积与离屏估算。`).join('\n\n'),
        timestamp: ts(),
      })
      this.emit({
        event_type: 'llm_end', session_id: sid, request_id: rid, run_id: runId, model: this.model, ts: ts(),
        finish_reason: 'stop',
        usage: { Input: 200, Output: 100, CacheRead: 180, CacheWrite: 20, TotalTokens: 300 },
        timestamp: ts(),
      })
    }
    this.after(50, () => {
      this.emit({ event_type: 'agent_start', session_id: sid, run_id: runId, index: 1, content: '长会话已恢复', model: this.model, timestamp: ts() })
      this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 1, content: '长会话已恢复', finish_reason: 'end', model: this.model, timestamp: ts() })
      this.finishRun(sid)
    }, sid)
  }

  // ---------- 常规模式：TODO + 多工具 + 审批 diff + ask_user + 异步子 agent（自动回传） ----------
  private normalScript(sid: string, runId: string) {
    this.llmTurn(0, {
      think: [
        '先读 auth.go 确认当前错误处理路径。/api/login 唯一入口，Login 里只有一处 errors.Is 判断。',
        'JWT 过期的 sentinel 是 jwt.ErrTokenExpired，和 ErrUnauthorized 是两个不同 error，errors.Is 不会命中 —— 401 被吞成 500 的根因。',
        '还要看 auth_test.go 现有覆盖，确认改动范围。',
      ],
      stream: '我先建两条待办，再逐个读文件确认现状：确认错误路径 → 修复并补用例 → 回归。',
      endAt: 900,
      end: { finish_reason: 'tool_call', usage: { Input: 520, Output: 60, CacheRead: 480, Reasoning: 22, TotalTokens: 580 }, tool_calls: [{ id: 't-1', name: 'todo_add', arguments: '{"title":"确认 auth.go 错误路径"}' }, { id: 't-2', name: 'todo_add', arguments: '{"title":"修复过期分支并补用例"}' }] },
    }, sid)
    this.toolStart('t-1', 'todo_add', '{"title":"确认 auth.go 错误路径"}', runId, 920, sid)
    this.toolStart('t-2', 'todo_add', '{"title":"修复过期分支并补用例"}', runId, 930, sid)
    this.toolEnd('t-1', 'todo_add', '[todo: 1 open, 0 done]\n- t1 [ ] 确认 auth.go 错误路径', runId, 970, sid, { todos: [{ id: 't1', title: '确认 auth.go 错误路径', done: false }] })
    this.toolEnd('t-2', 'todo_add', '[todo: 2 open, 0 done]\n- t1 [ ] 确认 auth.go 错误路径\n- t2 [ ] 修复过期分支并补用例', runId, 980, sid, { todos: [{ id: 't1', title: '确认 auth.go 错误路径', done: false }, { id: 't2', title: '修复过期分支并补用例', done: false }] })

    this.llmTurn(1000, {
      think: ['先看工作区结构，确认 auth 包位置。'],
      stream: '工作区结构：`auth.go` 与 `auth_test.go` 在同包。开始逐个读取。',
      endAt: 1500,
      end: { finish_reason: 'tool_call', usage: { Input: 700, Output: 40, CacheRead: 650, TotalTokens: 740 }, tool_calls: [{ id: 't-3', name: 'list_dir', arguments: '{"path":"."}' }] },
    }, sid)
    this.toolStart('t-3', 'list_dir', '{"path":"."}', runId, 1520, sid)
    this.toolEnd('t-3', 'list_dir', 'auth.go\nauth_test.go\ngo.mod\nREADME.md', runId, 1580, sid)

    this.llmTurn(1620, {
      think: ['读取 auth.go 前 200 行，确认 Login 实现与错误分支。'],
      stream: '读取 `auth.go`（1-200 行）。',
      endAt: 2100,
      end: { finish_reason: 'tool_call', usage: { Input: 900, Output: 45, CacheRead: 850, TotalTokens: 945 }, tool_calls: [{ id: 't-4', name: 'read_file', arguments: '{"path":"auth.go","start_line":1,"end_line":200}' }] },
    }, sid)
    this.toolStart('t-4', 'read_file', '{"path":"auth.go","start_line":1,"end_line":200}', runId, 2120, sid)
    this.toolEnd('t-4', 'read_file', readResult('auth.go', 1, 200), runId, 2200, sid)

    this.llmTurn(2240, {
      think: ['确认测试文件覆盖：读 auth_test.go 前 120 行。'],
      stream: '再读 `auth_test.go` 确认现有用例。',
      endAt: 2700,
      end: { finish_reason: 'tool_call', usage: { Input: 1020, Output: 40, CacheRead: 950, TotalTokens: 1060 }, tool_calls: [{ id: 't-5', name: 'read_file', arguments: '{"path":"auth_test.go","start_line":1,"end_line":120}' }] },
    }, sid)
    this.toolStart('t-5', 'read_file', '{"path":"auth_test.go","start_line":1,"end_line":120}', runId, 2720, sid)
    this.toolEnd('t-5', 'read_file', readResult('auth_test.go', 1, 120), runId, 2800, sid)

    this.llmTurn(2840, {
      think: ['确认 ErrTokenExpired 是否已定义：grep 全仓。'],
      stream: 'grep 确认 `ErrTokenExpired`。',
      endAt: 3300,
      end: { finish_reason: 'tool_call', usage: { Input: 1120, Output: 36, CacheRead: 1050, TotalTokens: 1156 }, tool_calls: [{ id: 't-6', name: 'grep', arguments: '{"pattern":"ErrTokenExpired","path":"."}' }] },
    }, sid)
    this.toolStart('t-6', 'grep', '{"pattern":"ErrTokenExpired","path":"."}', runId, 3320, sid)
    this.toolEnd('t-6', 'grep', '无匹配：ErrTokenExpired 尚未定义', runId, 3380, sid)

    // 根因确认后，「过期 token 对外语义」与「改动范围」都是产品决策——模型不瞎猜，
    // 用 ask_user 一次问两条（HITL 反方向：SDK 批量工具 → 前端提问列表 modal）
    // 第一条问题的选项带 preview（「必须看见才能选」的备选：三条返回形态各不相同，
    // 描述文字说不清，直接给报文头/响应体）。第二条仍用纯字符串 —— 演示里同时覆盖
    // 预览版面与字符串兼容形态（见 lib/questionOptions）。
    const askArgs = '{"questions":[{"question":"过期 token 的对外行为应如何处理？","options":[' +
      '{"label":"401 + token_expired 错误码","preview":"HTTP/1.1 401 Unauthorized\\n\\n{\\"code\\": \\"token_expired\\"}"},' +
      '{"label":"静默自动续期","preview":"HTTP/1.1 200 OK\\nSet-Cookie: session=<new>\\n\\n(调用方无感，拿到新 session)"},' +
      '{"label":"记录日志继续放行","preview":"HTTP/1.1 200 OK\\n\\n(log) token expired → pass-through"}]},' +
      '{"question":"改动范围？","options":["仅 auth 包","连同其余 500 兜底一起收敛"]}]}'
    this.llmTurn(3420, {
      think: [
        '根因确认：`errors.Is(err, ErrUnauthorized)` 漏掉 JWT 过期分支，过期 token 落入通用 500。',
        '但「过期 token 的对外语义」与「改动范围」是产品决策，不该猜 —— 用 ask_user 一次问两条。',
        '第一条的三个备选返回形态不同，光看标签选不出来：给每个选项配 preview，让用户看着报文头拍板。',
      ],
      stream: '根因确认，但有两个设计决策需要你一并拍板…',
      endAt: 4200,
      end: { finish_reason: 'tool_call', usage: { Input: 1600, Output: 120, CacheRead: 1450, Reasoning: 38, TotalTokens: 1720 }, tool_calls: [{ id: 't-q', name: 'ask_user', arguments: askArgs }] },
    }, sid)
    this.toolStart('t-q', 'ask_user', askArgs, runId, 4220, sid)
    this.after(4260, () => {
      // 提问批次事件（id = batch_id 锚，单题含独立 id）；SDK 注册先行（Begin）→ 事件 → 工具阻塞等回答
      this.emit({
        event_type: 'ask_user_question', session_id: sid, run_id: runId, id: 'q-1',
        questions: [
          {
            id: 'q-1-1', question: '过期 token 的对外行为应如何处理？',
            options: [
              { label: '401 + token_expired 错误码', preview: 'HTTP/1.1 401 Unauthorized\n\n{"code": "token_expired"}' },
              { label: '静默自动续期', preview: 'HTTP/1.1 200 OK\nSet-Cookie: session=<new>\n\n(调用方无感，拿到新 session)' },
              { label: '记录日志继续放行', preview: 'HTTP/1.1 200 OK\n\n(log) token expired → pass-through' },
            ],
          },
          // 纯字符串形态（历史事件/回放/模型简写）——前端归一化成 {label}
          { id: 'q-1-2', question: '改动范围？', options: ['仅 auth 包', '连同其余 500 兜底一起收敛'] },
        ], timestamp: ts(),
      })
      this.state(sid).pendingQuestion = { batchId: 'q-1', toolId: 't-q', runId }
    }, sid)
  }

  // 用户回答 ask_user 批次之后：按整批选择执行编辑 + 触发审批（原 edit 决策轮移到这里，answer_question 命令驱动）
  private postQuestion(sid: string, runId: string) {
    const st = this.state(sid)
    if (st.stopped) return
    const summary = st.lastAnswers.map((a) => a.answer).filter(Boolean).join('、') || '跳过'
    this.llmTurn(0, {
      think: ['已收到用户整批回答：' + st.lastAnswers.map((a) => a.answer).join('；') + '。按此执行：Login 错误分支先判 jwt.ErrTokenExpired → 401 + token_expired 错误码，其余错误仍回 500。'],
      stream: `按你的选择（${summary}）处理：\`auth.go\` 的 \`Login\` 错误分支先判令牌过期，过期 → 401 + \`token_expired\` 错误码，其余仍回 500。`,
      endAt: 700,
      end: { finish_reason: 'tool_call', usage: { Input: 1600, Output: 150, CacheRead: 1450, Reasoning: 38, TotalTokens: 1750 }, tool_calls: [{ id: 't-7', name: 'edit_file', arguments: '{"path":"auth.go","old_string":"if err != nil { w.WriteHeader(500); return }","new_string":"if errors.Is(err, jwt.ErrTokenExpired) { 401 + token_expired; return }"}' }] },
    }, sid)
    this.toolStart('t-7', 'edit_file', '{"path":"auth.go","old_string":"if err != nil { w.WriteHeader(500); return }","new_string":"…401 + token_expired 分支…"}', runId, 720, sid)
    // 审批只在「用户确认」（hitl/manual）模式弹出：auto（自主判断）下 write/edit 工具自声明自动、
    // full-access（完全访问）全自动——普通编辑/写文件无风险直接执行（对齐真 bridge parseMode）。
    const needsApproval = st.mode === 'hitl' || st.mode === 'manual'
    this.after(760, () => {
      if (needsApproval) {
        this.emit({
          event_type: 'tool_approval_requested', session_id: sid, id: 't-7', index: 0, name: 'edit_file',
          run_id: runId, arguments: '{"path":"auth.go","old_string":"…","new_string":"…"}',
          diff: { path: 'auth.go', added: 5, removed: 0, unified: EDIT_DIFF }, timestamp: ts(),
          // 与真 bridge 对齐：审批事件带等待窗口（approvalWindow，2026-09-20 起 30 分钟），
          // 前端倒计时读它；缺它则回退 APPROVAL_TIMEOUT=60s（老行为）
          timeout_ms: 30 * 60 * 1000,
        })
        this.state(sid).pendingApproval = { id: 't-7', runId }
      } else {
        // 直接执行：edit_file 完成（带它自己的 diff 落变更 tab），不弹审批
        this.emit({
          event_type: 'tool_run_end', session_id: sid, id: 't-7', run_id: runId, name: 'edit_file',
          result: 'edited (+5 -0)', is_error: false,
          diff: { path: 'auth.go', added: 5, removed: 0, unified: EDIT_DIFF }, timestamp: ts(),
        })
        this.postApproval(sid, runId)
      }
    }, sid)
  }

  // 审批之后：标记待办 + 派两个并发异步子 agent（测试/审查，各 3-4s 交错流式）+ 结果自动回传 + 收尾
  private postApproval(sid: string, runId: string) {
    const st = this.state(sid)
    if (st.stopped) return
    // main 决策轮：todo_update + 双 agent_spawn
    this.llmTurn(0, {
      requestId: `r-${runId}-1`, runId,
      think: ['改动已批准。标记待办完成，并派两个异步子 agent 并行：跑测试 + 审查改动。'],
      stream: '标记 `t1` 完成，异步派两个 agent：`go test ./auth` 与「审查改动」，我这边等它们并行收尾。',
      endAt: 700,
      end: {
        finish_reason: 'tool_call', usage: { Input: 1850, Output: 70, CacheRead: 1700, TotalTokens: 1920 },
        tool_calls: [
          { id: 't-8', name: 'todo_update', arguments: '{"id":"t1","done":true}' },
          { id: 't-9', name: 'agent_spawn', arguments: '{"task":"go test ./auth"}' },
          { id: 't-10', name: 'agent_spawn', arguments: '{"task":"审查 auth 改动"}' },
        ],
      },
    }, sid)
    this.toolStart('t-8', 'todo_update', '{"id":"t1","done":true}', runId, 720, sid)
    this.toolStart('t-9', 'agent_spawn', '{"task":"go test ./auth"}', runId, 730, sid)
    this.toolStart('t-10', 'agent_spawn', '{"task":"审查 auth 改动"}', runId, 740, sid)
    this.toolEnd('t-8', 'todo_update', '[todo: 1 open, 1 done]\n- t1 [x] 确认 auth.go 错误路径\n- t2 [ ] 修复过期分支并补用例', runId, 780, sid, { todos: [{ id: 't1', title: '确认 auth.go 错误路径', done: true }, { id: 't2', title: '修复过期分支并补用例', done: false }] })
    this.toolEnd('t-9', 'agent_spawn', 'task a1 started (background)', runId, 790, sid)
    this.toolEnd('t-10', 'agent_spawn', 'task a2 started (background)', runId, 800, sid)
    // ---- 异步子 agent：脱离主 run 存活（对齐 2026-08-30 语义：主停止不影响后台任务）----
    // 以下后台任务节点全部走 afterBg/stoppedOk：主「停止」拦截主 run（main 轮/收尾），
    // 但 task_*/agent_* 事件流与结果回传照常推进（子 agent 只经 interrupt_task 精确停止）。
    this.afterBg(820, () => this.emit({ event_type: 'task_started', session_id: sid, run_id: runId, task_id: 'a1', parent_run_id: runId, timestamp: ts() }), sid)
    this.afterBg(830, () => this.emit({ event_type: 'task_started', session_id: sid, run_id: runId, task_id: 'a2', parent_run_id: runId, timestamp: ts() }), sid)
    // 两个后台 agent 同时开跑（并发卡片）
    this.afterBg(840, () => this.emit({ event_type: 'agent_start', session_id: sid, run_id: `sub-${runId}-A`, parent_run_id: runId, depth: 1, content: 'subagent · go test ./auth', timestamp: ts() }), sid)
    this.afterBg(850, () => this.emit({ event_type: 'agent_start', session_id: sid, run_id: `sub-${runId}-B`, parent_run_id: runId, depth: 1, content: 'subagent · 审查 auth 改动', timestamp: ts() }), sid)

    // ---- sub-A（测试，~3.2s）：两轮，与 sub-B 交错流式 ----
    this.llmTurn(900, {
      requestId: `r-${runId}-A1`, runId: `sub-${runId}-A`, stoppedOk: true,
      think: ['读 auth_test.go 确认用例结构，再跑测试。'],
      stream: '运行 `go test ./auth`，先确认用例…',
      endAt: 2000,
      end: { finish_reason: 'tool_call', usage: { Input: 420, Output: 30, CacheRead: 380, TotalTokens: 450 }, tool_calls: [{ id: 't-11', name: 'read_file', arguments: '{"path":"auth_test.go","start_line":1,"end_line":200}' }] },
    }, sid)
    this.toolStart('t-11', 'read_file', '{"path":"auth_test.go","start_line":1,"end_line":200}', `sub-${runId}-A`, 2020, sid, true)
    this.toolEnd('t-11', 'read_file', readResult('auth_test.go', 1, 200), `sub-${runId}-A`, 2100, sid, undefined, true)
    this.llmTurn(2140, {
      requestId: `r-${runId}-A2`, runId: `sub-${runId}-A`, stoppedOk: true,
      think: ['结果收集完成，输出结论。'],
      stream: 'auth 包测试全部通过，无回归。',
      endAt: 3000,
      end: { finish_reason: 'stop', usage: { Input: 520, Output: 40, CacheRead: 480, TotalTokens: 560 } },
    }, sid)
    this.afterBg(3060, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: `sub-${runId}-A`, parent_run_id: runId, depth: 1, content: 'subagent · go test ./auth', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.afterBg(3080, () => this.emit({ event_type: 'task_end', session_id: sid, task_id: 'a1', run_id: runId, result: 'ok', usage: { Input: 940, Output: 70, CacheRead: 860, TotalTokens: 1010, Cost: { Input: 11, CacheRead: 12, Output: 20, Total: 43 } }, timestamp: ts() }), sid)
    // 结果自动回传（无 agent_wait）：任务完成 → 推入主会话 → task_result_delivered 事件（客户端渲染折叠块）
    this.afterBg(3100, () => this.emit({ event_type: 'task_result_delivered', session_id: sid, task_id: 'a1', result: 'ok', usage: { Input: 940, Output: 70, CacheRead: 860, TotalTokens: 1010, Cost: { Input: 11, CacheRead: 12, Output: 20, Total: 43 } }, timestamp: ts() }), sid)

    // ---- sub-B（审查，~4.3s，更久）：两轮，与 sub-A 交错 ----
    this.llmTurn(1100, {
      requestId: `r-${runId}-B1`, runId: `sub-${runId}-B`, stoppedOk: true,
      think: ['读取 auth.go 改动，逐一核对错误分支语义。'],
      stream: '审查 `auth.go` 错误分支：过期/损坏/内部错误三路是否各归其位…',
      endAt: 2600,
      end: { finish_reason: 'tool_call', usage: { Input: 500, Output: 34, CacheRead: 460, TotalTokens: 534 }, tool_calls: [{ id: 't-12', name: 'read_file', arguments: '{"path":"auth.go","start_line":1,"end_line":200}' }] },
    }, sid)
    this.toolStart('t-12', 'read_file', '{"path":"auth.go","start_line":1,"end_line":200}', `sub-${runId}-B`, 2620, sid, true)
    this.toolEnd('t-12', 'read_file', readResult('auth.go', 1, 200), `sub-${runId}-B`, 2700, sid, undefined, true)
    this.llmTurn(2740, {
      requestId: `r-${runId}-B2`, runId: `sub-${runId}-B`, stoppedOk: true,
      think: ['分支语义正确，用例覆盖两条路径，无回归风险。'],
      stream: '审查通过：401/500 边界正确。',
      endAt: 3800,
      end: { finish_reason: 'stop', usage: { Input: 600, Output: 50, CacheRead: 540, TotalTokens: 650 } },
    }, sid)
    this.afterBg(3860, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: `sub-${runId}-B`, parent_run_id: runId, depth: 1, content: 'subagent · 审查 auth 改动', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.afterBg(3880, () => this.emit({ event_type: 'task_end', session_id: sid, task_id: 'a2', run_id: runId, result: '审查通过', usage: { Input: 1100, Output: 84, CacheRead: 1000, TotalTokens: 1184, Cost: { Input: 14, CacheRead: 14, Output: 24, Total: 52 } }, timestamp: ts() }), sid)
    this.afterBg(3900, () => this.emit({ event_type: 'task_result_delivered', session_id: sid, task_id: 'a2', result: '审查通过', usage: { Input: 1100, Output: 84, CacheRead: 1000, TotalTokens: 1184, Cost: { Input: 14, CacheRead: 14, Output: 24, Total: 52 } }, timestamp: ts() }), sid)

    // ---- main：结果自动回传后模型续跑（无 agent_wait——模型看到 task_result 继续）----
    this.llmTurn(3960, {
      requestId: `r-${runId}-2`, runId,
      think: ['两个后台任务结果已自动回传：go test ./auth 通过、审查确认 401/500 边界正确。据此继续收尾。'],
      stream: '收到两个子 agent 结果（自动回传）：`go test ./auth` 通过 + 审查确认无回归。',
      endAt: 4800,
      end: { finish_reason: 'stop', usage: { Input: 1400, Output: 60, CacheRead: 1300, TotalTokens: 1460 } },
    }, sid)

    // ---- main：总结 ----
    this.llmTurn(4840, {
      requestId: `r-${runId}-3`, runId,
      think: ['全部完成，写总结。'],
      stream: '完成 ✅ 已改 1 个文件（auth.go），+5 -0。\n\n**改动要点**\n- `auth.go`：`Login` 错误分支先判 `jwt.ErrTokenExpired`，令牌过期单独映射为 401 + `X-Auth-Error: token_expired`；其余错误仍回 500。\n\n```go\nif err != nil {\n\tif errors.Is(err, jwt.ErrTokenExpired) {\n\t\tw.Header().Set("X-Auth-Error", "token_expired")\n\t\tw.WriteHeader(401)\n\t\treturn\n\t}\n\tw.WriteHeader(500)\n\treturn\n}\n```\n\n两个异步 agent 并行完成：`go test ./auth` 通过 + 审查确认无回归。',
      endAt: 5800,
      end: { finish_reason: 'stop', usage: { Input: 2100, Output: 180, CacheRead: 1900, Reasoning: 12, TotalTokens: 2280 } },
    }, sid)
    this.after(5820, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 2, content: '完成', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    // 第二个根 run：触发「旧 run 自动折叠」
    this.after(5840, () => this.emit({ event_type: 'agent_start', session_id: sid, run_id: `${runId}-2`, index: 0, content: '把 auth 用例并入全量测试', model: this.model, timestamp: ts() }), sid)
    this.llmTurn(5880, {
      requestId: `r-${runId}-4`, runId: `${runId}-2`,
      stream: '已并入全量测试，`go test ./...` 全部通过。',
      endAt: 6400,
      end: { finish_reason: 'stop', usage: { Input: 500, Output: 40, CacheRead: 460, TotalTokens: 540 } },
    }, sid)
    this.after(6420, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: `${runId}-2`, index: 1, content: '全量通过', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.after(6460, () => this.finishRun(sid), sid)
  }

  // ---------- v2 运行时设计全量样例 -------------------------------------------------
  // 与 design/agent-runtime/v2（「One real run, four ways」）同一段故事，一次跑完：
  // 三条并行调用（批处理行 + 度量）→ 待办两版（增量竖栏）→ 9.1 s 的 bash（耗时档）
  // → 带 diff 的 edit（变更行）→ 一次压缩（token 前后配比）→ 两个子 agent 并行（车道）
  // → 带标题/表格/行内码/代码块的长回答 → AgentEnd 携带产出清单。
  //
  // 为什么单独一条脚本而不是改 normalScript：那条脚本的时序被「旧 run 折叠」「批准后
  // 续跑」「ask_user 提问」三处依赖着，插事件会打乱它们的相对位置；这条只服务「看设计」。
  private runtimeDemoScript(sid: string, runId: string) {
    const S = (ms: number, fn: () => void) => this.after(ms, fn, sid)
    const emitBg = (ms: number, ev: Record<string, unknown>) => this.afterBg(ms, () => this.emit({ session_id: sid, timestamp: ts(), ...ev }), sid)

    // 第 1 段：三条并行检索（glob + grep ×2），批处理行的数据来源
    this.llmTurn(0, {
      requestId: `r-${runId}-1`, runId,
      think: [
        '先确认这条链路上有没有别的读取点：grep os.UserHomeDir 在会话恢复里只出现两次，其中一次在测试夹具。',
        '夹具把 HOME 指到仓库内目录，连跑 5 次会挂 2 次 —— 并行时两个进程互相清空对方的状态。',
      ],
      stream: '先并行三件事：列出文档范围、找 `os.UserHomeDir` 的调用点、找 `t.Setenv` 的用法。',
      endAt: 1100,
      end: {
        finish_reason: 'tool_call', usage: { Input: 2400, Output: 64, CacheRead: 2200, Reasoning: 18, TotalTokens: 2464 },
        tool_calls: [
          { id: 'd-1', name: 'glob', arguments: '{"pattern":"**/*.md"}' },
          { id: 'd-2', name: 'grep', arguments: '{"pattern":"os.UserHomeDir","path":"session"}' },
          { id: 'd-3', name: 'grep', arguments: '{"pattern":"t.Setenv","path":"session"}' },
        ],
      },
    }, sid)
    this.toolStart('d-1', 'glob', '{"pattern":"**/*.md"}', runId, 1120, sid)
    this.toolStart('d-2', 'grep', '{"pattern":"os.UserHomeDir","path":"session"}', runId, 1128, sid)
    this.toolStart('d-3', 'grep', '{"pattern":"t.Setenv","path":"session"}', runId, 1134, sid)
    this.toolEnd('d-1', 'glob', Array.from({ length: 202 }, (_, i) => `docs/file-${i + 1}.md`).join('\n'), runId, 1397, sid)
    this.toolEnd('d-2', 'grep', 'session/restore.go:142: home, _ := os.UserHomeDir()\nsession/restore_test.go:38: dir, _ := os.UserHomeDir()\nsession/sandbox.go:96: home, _ := os.UserHomeDir()', runId, 1430, sid)
    this.toolEnd('d-3', 'grep', 'session/restore_test.go:31: t.Setenv("HOME", fixtureDir)\nsession/restore_test.go:57: t.Setenv("HOME", fixtureDir)', runId, 1440, sid)

    // 第 2 段：待办第一版（三条）
    this.llmTurn(1480, {
      requestId: `r-${runId}-2`, runId,
      think: ['三处读取点里只有测试夹具在改 HOME；先立三条待办。'],
      stream: '先把这轮的活儿写下来：复现 → 收敛入口 → 补回归。',
      endAt: 1900,
      end: {
        finish_reason: 'tool_call', usage: { Input: 3100, Output: 52, CacheRead: 2900, TotalTokens: 3152 },
        tool_calls: [{ id: 'd-4', name: 'todo_write', arguments: '{"items":["复现 TestSessionRestore 偶发失败","把 HOME 解析收敛到单一入口","补一条连跑 5 次不挂的回归测试"]}' }],
      },
    }, sid)
    this.toolStart('d-4', 'todo_write', '{"items":["复现 TestSessionRestore 偶发失败","把 HOME 解析收敛到单一入口","补一条连跑 5 次不挂的回归测试"]}', runId, 1920, sid)
    this.toolEnd('d-4', 'todo_write', '[todo: 3 open, 0 done]', runId, 1960, sid, {
      todos: [
        { id: 't1', title: '复现 TestSessionRestore 偶发失败', done: false },
        { id: 't2', title: '把 HOME 解析收敛到单一入口', done: false },
        { id: 't3', title: '补一条连跑 5 次不挂的回归测试', done: false },
      ],
    })

    // 第 3 段：读代码 → 跑测试（失败）
    this.llmTurn(2000, {
      requestId: `r-${runId}-3`, runId,
      think: ['读 restore.go 的 118-164 行：路径解析与夹具都在这段。'],
      stream: '读 `session/restore.go:118-164`，再跑一次那个偶发失败的用例。',
      endAt: 2400,
      end: {
        finish_reason: 'tool_call', usage: { Input: 3600, Output: 44, CacheRead: 3400, TotalTokens: 3644 },
        tool_calls: [
          { id: 'd-5', name: 'read_file', arguments: '{"path":"session/restore.go","start_line":118,"end_line":164}' },
          { id: 'd-6', name: 'bash', arguments: '{"command":"go test ./session -run TestSessionRestore -count=5"}' },
        ],
      },
    }, sid)
    this.toolStart('d-5', 'read_file', '{"path":"session/restore.go","start_line":118,"end_line":164}', runId, 2420, sid)
    this.toolEnd('d-5', 'read_file', readResult('session/restore.go', 118, 164), runId, 2426, sid)
    this.toolStart('d-6', 'bash', '{"command":"go test ./session -run TestSessionRestore -count=5"}', runId, 2430, sid)
    this.toolEnd('d-6', 'bash', '--- FAIL: TestSessionRestore (0.00s)\n    restore_test.go:71: state file gone: /repo/fixture/home/.hai/state.json\nFAIL\ngithub.com/seven7628/hai-harness/session\t4.132s', runId, 11530, sid)

    // 第 4 段：改夹具（带 diff）+ 待办第二版（勾掉一条、加一条、换顺序）
    this.llmTurn(11600, {
      requestId: `r-${runId}-4`, runId,
      think: ['根因不在被测代码：夹具把 HOME 固定到仓库内目录，并行跑时互相清空。改成 t.TempDir()。'],
      stream: '根因确认：夹具写死了仓库内的 `fixture/home`。改成 `t.TempDir()`，并把路径解析收敛到单一入口。',
      endAt: 12200,
      end: {
        finish_reason: 'tool_call', usage: { Input: 4200, Output: 88, CacheRead: 3900, Reasoning: 40, TotalTokens: 4288 },
        tool_calls: [
          { id: 'd-7', name: 'edit_file', arguments: '{"path":"session/restore_test.go"}' },
          { id: 'd-8', name: 'todo_update', arguments: '{"id":"t1","done":true}' },
        ],
      },
    }, sid)
    this.toolStart('d-7', 'edit_file', '{"path":"session/restore_test.go"}', runId, 12220, sid)
    this.toolEnd('d-7', 'edit_file', 'updated session/restore_test.go', runId, 12342, sid, {
      diff: {
        path: 'session/restore_test.go', added: 8, removed: 5,
        unified: '@@ -28,9 +28,12 @@\n func TestSessionRestore(t *testing.T) {\n-\tfixtureDir := filepath.Join("fixture", "home")\n-\tt.Setenv("HOME", fixtureDir)\n+\t// 每个测试自己的临时目录：并行跑不会互相清空状态文件\n+\thome := t.TempDir()\n+\tt.Setenv("HOME", home)\n@@ -52,6 +55,7 @@\n-\tif _, err := os.Stat(filepath.Join(fixtureDir, ".hai")); err != nil {\n+\tif _, err := os.Stat(filepath.Join(home, ".hai")); err != nil {',
      },
    })
    this.toolStart('d-8', 'todo_update', '{"id":"t1","done":true}', runId, 12230, sid)
    this.toolEnd('d-8', 'todo_update', '[todo: 2 open, 1 done]', runId, 12360, sid, {
      todos: [
        { id: 't1', title: '复现 TestSessionRestore 偶发失败', done: true },
        { id: 't2', title: '把 HOME 解析收敛到单一入口', done: false },
        { id: 't3', title: '补一条连跑 5 次不挂的回归测试', done: false },
      ],
    })

    // 第 5 段：回归（这次通过）+ 一次上下文压缩（token 前后配比）
    this.llmTurn(12400, {
      requestId: `r-${runId}-5`, runId,
      think: ['回归一次，同时这轮上下文已经到 42k，该压了。'],
      stream: '跑回归。',
      endAt: 12800,
      end: {
        finish_reason: 'tool_call', usage: { Input: 4400, Output: 30, CacheRead: 4100, TotalTokens: 4430 },
        tool_calls: [{ id: 'd-9', name: 'bash', arguments: '{"command":"go test ./session -run TestSessionRestore -count=5"}' }],
      },
    }, sid)
    this.toolStart('d-9', 'bash', '{"command":"go test ./session -run TestSessionRestore -count=5"}', runId, 12820, sid)
    this.toolEnd('d-9', 'bash', 'ok  \tgithub.com/seven7628/hai-harness/session\t2.941s', runId, 15730, sid)

    S(15800, () => this.emit({ event_type: 'compress_start', session_id: sid, before: 18, reason: 'automatic', run_id: runId, timestamp: ts() }))
    S(17600, () =>
      this.emit({
        event_type: 'compress_end', session_id: sid, before: 18, after: 1, reason: 'automatic', run_id: runId,
        ctx_tokens: 6800, ctx_tokens_before: 42100, model: 'deepseek-v4-flash',
        summary:
          '用户报告 TestSessionRestore 连跑 5 次挂 2 次。根因不在被测代码：夹具把 HOME 指向仓库内的 fixture 目录，并行跑时两个进程互相清空对方的状态。已把夹具改成 t.TempDir()，restore.go 的路径解析收敛为单一入口。未决：mock.ts 里那份硬编码路径是否一并删除。',
        analysis:
          '18 条里只有 4 条改变了结论：两次失败、一次 diff、一次 5 次跑。\n工具结果头要留（复现结论要用），grep 原始输出 4 条没有被再次引用过，可以丢。\n压成一段 summary 而不是 summary + 片段：下一轮要的是结论和未决项，不是旧原文。',
        usage: { Input: 42100, Output: 900, CacheRead: 39000, OutputTokens: 900, TotalTokens: 43000 },
        todos: [
          { id: 't1', title: '复现 TestSessionRestore 偶发失败', done: true },
          { id: 't2', title: '把 HOME 解析收敛到单一入口', done: true },
          { id: 't3', title: '补一条连跑 5 次不挂的回归测试', done: false },
        ],
        timestamp: ts(),
      }),
    )

    // 第 6 段：两个子 agent 并行（车道）。dispatch 的两条工具行 + 两条后台任务
    this.llmTurn(17900, {
      requestId: `r-${runId}-6`, runId,
      think: ['剩下两件事彼此独立：跑一遍全量测试、审一遍这次 diff。派出去并行。'],
      stream: '派两个子 agent 并行：一个跑全量测试，一个审这次 diff。',
      endAt: 18400,
      end: {
        finish_reason: 'tool_call', usage: { Input: 7200, Output: 120, CacheRead: 6800, Reasoning: 30, TotalTokens: 7320 },
        tool_calls: [
          { id: 'd-10', name: 'agent_spawn', arguments: '{"task":"go test ./..."}' },
          { id: 'd-11', name: 'agent_spawn', arguments: '{"task":"审查这次的 diff"}' },
        ],
      },
    }, sid)
    this.toolStart('d-10', 'agent_spawn', '{"task":"go test ./..."}', runId, 18420, sid)
    this.toolStart('d-11', 'agent_spawn', '{"task":"审查这次的 diff"}', runId, 18426, sid)
    this.toolEnd('d-10', 'agent_spawn', 'task a1 started (background)', runId, 18480, sid)
    this.toolEnd('d-11', 'agent_spawn', 'task a2 started (background)', runId, 18490, sid)

    emitBg(18500, { event_type: 'task_started', run_id: runId, task_id: 'a1', parent_run_id: runId })
    emitBg(18510, { event_type: 'task_started', run_id: runId, task_id: 'a2', parent_run_id: runId })
    emitBg(18520, { event_type: 'agent_start', run_id: `sub-${runId}-A`, parent_run_id: runId, depth: 1, content: 'run the full suite', name: 'sub-1' })
    emitBg(18530, { event_type: 'agent_start', run_id: `sub-${runId}-B`, parent_run_id: runId, depth: 1, content: 'audit the diff', name: 'sub-2' })

    // sub-1：先读一遍测试入口，再跑全量
    this.llmTurn(18600, {
      requestId: `r-${runId}-A1`, runId: `sub-${runId}-A`, stoppedOk: true,
      think: ['先确认全量测试的入口脚本，再跑。'],
      stream: '读 `Makefile` 的 test 目标，然后跑全量。',
      endAt: 19400,
      end: { finish_reason: 'tool_call', usage: { Input: 900, Output: 30, CacheRead: 820, TotalTokens: 930 }, tool_calls: [{ id: 'd-12', name: 'read_file', arguments: '{"path":"session/restore.go","start_line":1,"end_line":96}' }] },
    }, sid)
    this.toolStart('d-12', 'read_file', '{"path":"session/restore.go","start_line":1,"end_line":96}', `sub-${runId}-A`, 19420, sid, true)
    this.toolEnd('d-12', 'read_file', readResult('session/restore.go', 1, 96), `sub-${runId}-A`, 19480, sid, undefined, true)
    this.llmTurn(19600, {
      requestId: `r-${runId}-A2`, runId: `sub-${runId}-A`, stoppedOk: true,
      think: ['全量跑过了。'],
      stream: '`go test ./...` 全部通过（12 个包）。',
      endAt: 21400,
      end: { finish_reason: 'stop', usage: { Input: 1100, Output: 60, CacheRead: 980, TotalTokens: 1160 } },
    }, sid)
    emitBg(21500, { event_type: 'agent_end', run_id: `sub-${runId}-A`, parent_run_id: runId, depth: 1, content: 'run the full suite', name: 'sub-1', finish_reason: 'end', model: this.model, duration_ms: 2980 })
    emitBg(21600, { event_type: 'task_end', task_id: 'a1', run_id: runId, result: 'ok\ngithub.com/seven7628/hai-harness/session\t2.941s', usage: { Input: 2000, Output: 90, CacheRead: 1800, TotalTokens: 2090, Cost: { Input: 22, CacheRead: 18, Output: 30, Total: 70 } } })
    emitBg(21700, { event_type: 'task_result_delivered', task_id: 'a1', result: 'ok', usage: { Input: 2000, Output: 90, CacheRead: 1800, TotalTokens: 2090, Cost: { Input: 22, CacheRead: 18, Output: 30, Total: 70 } } })

    // sub-2：审 diff（更久，落定更晚）
    this.llmTurn(18700, {
      requestId: `r-${runId}-B1`, runId: `sub-${runId}-B`, stoppedOk: true,
      think: ['逐一核对 diff 里的错误分支语义。'],
      stream: '审查这次的 8 增 5 删…',
      endAt: 20200,
      end: { finish_reason: 'tool_call', usage: { Input: 1000, Output: 40, CacheRead: 900, TotalTokens: 1040 }, tool_calls: [{ id: 'd-13', name: 'read_file', arguments: '{"path":"auth_test.go","start_line":1,"end_line":80}' }] },
    }, sid)
    this.toolStart('d-13', 'read_file', '{"path":"auth_test.go","start_line":1,"end_line":80}', `sub-${runId}-B`, 20220, sid, true)
    this.toolEnd('d-13', 'read_file', readResult('auth_test.go', 1, 80), `sub-${runId}-B`, 20280, sid, undefined, true)
    this.llmTurn(20400, {
      requestId: `r-${runId}-B2`, runId: `sub-${runId}-B`, stoppedOk: true,
      think: ['夹具改动没有覆盖缺口，回归测试真的能拦住。'],
      stream: '审查通过：夹具换 t.TempDir() 之后，连跑不再互相清空；回归用例覆盖了失败那一支。',
      endAt: 22800,
      end: { finish_reason: 'stop', usage: { Input: 1300, Output: 90, CacheRead: 1100, TotalTokens: 1390 } },
    }, sid)
    emitBg(22900, { event_type: 'agent_end', run_id: `sub-${runId}-B`, parent_run_id: runId, depth: 1, content: 'audit the diff', name: 'sub-2', finish_reason: 'end', model: this.model, duration_ms: 4370 })
    emitBg(23000, { event_type: 'task_end', task_id: 'a2', run_id: runId, result: '审查通过：夹具与回归用例都到位', usage: { Input: 2300, Output: 130, CacheRead: 2000, TotalTokens: 2430, Cost: { Input: 26, CacheRead: 20, Output: 42, Total: 88 } } })
    emitBg(23100, { event_type: 'task_result_delivered', task_id: 'a2', result: '审查通过：夹具与回归用例都到位', usage: { Input: 2300, Output: 130, CacheRead: 2000, TotalTokens: 2430, Cost: { Input: 26, CacheRead: 20, Output: 42, Total: 88 } } })

    // 第 7 段：长回答（标题 / 列表 / 表格 / 行内码 / 代码块都到位）
    this.llmTurn(23400, {
      requestId: `r-${runId}-7`, runId,
      think: ['两个子 agent 都回来了，写总结。'],
      stream: `两条都回来了：\`go test ./...\` 全绿，diff 审查通过。

## 根因

失败不在被测代码。夹具把 \`HOME\` 指向仓库内的 \`fixture/home\`，而 \`-count=5\` 是并行跑的 —— 两个进程互相清空对方的 \`state.json\`，所以"偶发"。

## 改了什么

- \`restore_test.go\`：夹具改用 \`t.TempDir()\`，每个测试自己一份 HOME
- \`restore.go\`：HOME 解析收敛到 \`homeDir()\` 一个入口，测试与运行期同源

| 文件 | 变更 | 说明 |
| --- | --- | --- |
| session/restore_test.go | +8 −5 | 夹具改 t.TempDir() |
| session/restore.go | +2 −2 | 路径解析收敛 |

## 验证

\`\`\`go
func TestSessionRestoreParallel(t *testing.T) {
\tt.Parallel()
\thome := t.TempDir()
\tt.Setenv("HOME", home)
\tif err := Restore(); err != nil {
\t\tt.Fatalf("restore: %v", err)
\t}
}
\`\`\`

连跑 5 次全绿（2.9 s）；全量 12 个包通过。

未决：\`transport/mock.ts\` 里那份硬编码路径要不要一并删掉 —— 它只在 mock 里，删掉不影响真机，但会让演示页少一条路径。`,
      endAt: 26800,
      end: { finish_reason: 'stop', usage: { Input: 9200, Output: 520, CacheRead: 8600, Reasoning: 60, TotalTokens: 9720 } },
    }, sid)

    S(27000, () =>
      this.emit({
        event_type: 'agent_end', session_id: sid, run_id: runId, index: 3, content: '修好了', finish_reason: 'end', model: this.model, timestamp: ts(),
        duration_ms: 27000,
        artifacts: [
          { name: 'restore_test.go', path: 'session/restore_test.go', kind: 'modified', added: 8, removed: 5, size: 8412, lines: 214, sha256: 'c02e5b9d' },
          { name: 'restore.go', path: 'session/restore.go', kind: 'modified', added: 2, removed: 2, size: 11842, lines: 164, sha256: '9f3c1a77' },
        ],
      }),
    )
    S(27200, () => this.finishRun(sid))
  }

  // ---------- 长工具 promote 演示（docs/ASYNC_TOOLS_AND_PROMOTE.md）：bash sleep 30 → 用户「移到后台」→ 自动回传 ----------
  // 用户在输入里带「长任务 / sleep 30 / 移到后台」触发：工具卡在运行态，等 promote_task 命令。
  private promoteScript(sid: string, runId: string) {
    const st = this.state(sid)
    this.llmTurn(0, {
      think: ['跑一个长时间构建：bash sleep 30 会持续约 30 秒——运行中可被用户移到后台，主线不阻塞。'],
      stream: '开始跑长时间构建 `sleep 30` —— 会持续约 30 秒。你可以把它移到后台，我这边继续。',
      endAt: 700,
      end: { finish_reason: 'tool_call', usage: { Input: 320, Output: 30, CacheRead: 280, TotalTokens: 350 }, tool_calls: [{ id: 'b-1', name: 'bash', arguments: '{"command":"sleep 30"}' }] },
    }, sid)
    this.after(720, () => {
      // tool_run_start 带 task_id（引擎批内自增 tooltask-N；前端据此显示「后台」按钮）
      st.promote = { taskId: 'tooltask-1', runId, name: 'bash' }
      this.emit({ event_type: 'tool_run_start', session_id: sid, id: 'b-1', run_id: runId, name: 'bash', task_id: 'tooltask-1', arguments: '{"command":"sleep 30"}', timestamp: ts() })
    }, sid)
    // 工具在此「卡住」（长时运行）——等用户点工具行的「后台」→ promote_task 命令 → promoteContinue
  }

  // promote_task 之后：主 loop 已拿占位 {task_id,status:running} → 模型继续；后台工具完成 → 自动回传。
  // 后台工具回传节点（tool_run_end / task_result_delivered / 后台完成说明轮）走 afterBg：
  // 主「停止」不影响已 promote 的后台任务（2026-08-30 语义），其终止只经 interrupt_task
  // 精确中断（由 toolInterrupted 终态标志门控，见 interrupt_task 分支）。
  private promoteContinue(sid: string, runId: string) {
    const st = this.state(sid)
    // 主 run 的「已移到后台」说明轮无需入口 guard：其事件节点均为 stopped 门控
    //（主停止后不再输出主 run 叙事，但后台任务回传照常，见下方 afterBg）。
    // 模型下轮：看到「已移到后台」，不重复调用，继续干活（提示词注记引导）
    this.llmTurn(0, {
      think: ['bash 已移到后台运行（占位结果 {status:running,task_id:tooltask-1}）。不重复调用，先推进其余收尾。'],
      stream: '`bash` 已移到后台运行，不阻塞主线 —— 先整理收尾步骤，结果完成后会自动回传。',
      endAt: 700,
      end: { finish_reason: 'stop', usage: { Input: 380, Output: 40, CacheRead: 340, TotalTokens: 420 } },
    }, sid)
    // 后台工具完成：tool_run_end（前端工具行更新，两路并发）+ task_result_delivered（模型续跑折叠块）
    this.afterBg(900, () => {
      if (st.toolInterrupted) {
        // 已被 interrupt_task 精确停止：完成交付已由中断分支发出，不再重复
        st.toolDone = true
        st.bgTool = undefined
        return
      }
      st.toolDone = true
      st.bgTool = undefined
      this.emit({ event_type: 'tool_run_end', session_id: sid, id: 'b-1', run_id: runId, name: 'bash', result: 'sleep done (30s)', is_error: false, timestamp: ts() })
      // 任务终态（真桥：toolTaskSink 发 TaskEnd；普通工具不花模型钱 → 无 usage 字段）
      this.emit({ event_type: 'task_end', session_id: sid, task_id: 'tooltask-1', status: 'completed', result: 'sleep done (30s)', timestamp: ts() })
      this.emit({ event_type: 'task_result_delivered', session_id: sid, task_id: 'tooltask-1', result: 'sleep done (30s)', timestamp: ts() })
    }, sid)
    this.afterBg(1000, () => {
      if (st.toolInterrupted) return // 中断分支已另发说明轮
      this.llmTurn(0, {
        think: ['后台任务 tooltask-1 完成（sleep done）→ 据此继续收尾。'],
        stream: '后台任务 `tooltask-1` 已完成：`sleep done (30s)`。收尾总结。',
        endAt: 1700,
        end: { finish_reason: 'stop', usage: { Input: 400, Output: 45, CacheRead: 360, TotalTokens: 445 } },
      }, sid)
    }, sid)
    this.afterBg(1760, () => this.emit({ event_type: 'agent_end', session_id: sid, run_id: runId, index: 2, content: '长任务后台完成', finish_reason: 'end', model: this.model, timestamp: ts() }), sid)
    this.afterBg(1800, () => this.finishRun(sid), sid)
  }
}

// —— 使用统计示例数据（浏览器 mock；真 bridge 由 ~/.go-code/metrics.jsonl 聚合）——
// 形状与 Go MetricsReport 完全对齐（Stats/Total/ByDay+段落 CumTokens/ByDayModel/ByModel/
// ByWorkspace），这样设置页与空会话图表在浏览器里能按真实布局渲染。确定性伪随机（固定种子）
// → 每次刷新曲线一致，便于截图比对。
const MOCK_STATS_MODELS = [
  { key: 'deepseek/deepseek-v4.1-flash', weight: 0.62, inTok: 26000, outTok: 900, price: { in: 0.15, out: 0.6 } },
  { key: 'deepseek/deepseek-v4-pro', weight: 0.2, inTok: 41000, outTok: 1400, price: { in: 0.66, out: 1.98 } },
  { key: 'opencode/glm-5.2', weight: 0.13, inTok: 52000, outTok: 1800, price: { in: 1.4, out: 4.4 } },
  { key: 'anthropic/claude-opus-4.8', weight: 0.05, inTok: 68000, outTok: 2600, price: { in: 5, out: 25 } },
]

/**
 * 群模式值域（与 bridge agenthub.GroupPolicy.Validate 同源）。
 * undefined = 未传（合法，按默认 ask 处理）；传了就必须是三选一。
 */
/** 群成员表的规整视图（mock 的 group.members 是 Record，编辑路径要按角色改写）。 */
function mockGroupMembers(group: Record<string, unknown>): Array<{ agent_id: string; role?: string; joined_at?: string }> {
  const raw = Array.isArray(group.members) ? (group.members as unknown[]) : []
  return raw
    .filter((m): m is Record<string, unknown> => !!m && typeof m === 'object')
    .map((m) => ({
      agent_id: String(m.agent_id ?? ''),
      role: m.role === undefined ? undefined : String(m.role),
      joined_at: m.joined_at === undefined ? undefined : String(m.joined_at),
    }))
    .filter((m) => m.agent_id !== '')
}

function mockGroupModeOK(raw: unknown): boolean {
  if (raw === undefined || raw === null || raw === '') return true
  return raw === 'ask' || raw === 'auto' || raw === 'readonly'
}

/**
 * hub_group_edit 的成员数组规整（与 bridge cleanGroupMemberIDs 同口径）：
 * trim、拒绝空 id、去重保序；非字符串数组直接报错。
 */
function mockGroupEditIDs(raw: unknown, field: string): { ids: string[]; error?: string } {
  if (raw === undefined || raw === null) return { ids: [] }
  if (!Array.isArray(raw)) return { ids: [], error: `${field} 必须是字符串数组` }
  const ids: string[] = []
  const seen = new Set<string>()
  for (const x of raw) {
    if (typeof x !== 'string') return { ids: [], error: `${field} 必须是字符串数组` }
    const id = x.trim()
    if (!id) return { ids: [], error: `${field} 不能包含空 id` }
    if (seen.has(id)) continue
    seen.add(id)
    ids.push(id)
  }
  return { ids }
}

// 群策略里**还真生效**的键（P6-13）。已删的 max_parallel_runs / max_turns_per_human
// 在真 bridge 里由 encoding/json 忽略（未知字段不报错），mock 也必须忽略 —— 否则
// 旧客户端传一次就把它「存」进群对象，UI 看起来像还有个能拧的旋钮。
const MOCK_GROUP_POLICY_KEYS = ['mode', 'max_handoff_depth', 'max_mentions_per_message', 'daily_budget_usd']
function mockGroupPolicyFilter(raw: unknown): Record<string, unknown> {
  if (!raw || typeof raw !== 'object') return {}
  const src = raw as Record<string, unknown>
  const out: Record<string, unknown> = {}
  for (const k of MOCK_GROUP_POLICY_KEYS) {
    if (k in src) out[k] = src[k]
  }
  return out
}

function mockMetricsReport(from: string): Record<string, unknown> {
  const day = (d: Date) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
  const today = new Date()
  today.setHours(0, 0, 0, 0)
  const days: { key: string; date: Date; total: number; cost: number; models: { model: string; inTok: number; outTok: number; cost: number }[] }[] = []
  let seed = 20260919
  const rnd = () => ((seed = (seed * 1103515245 + 12345) & 0x7fffffff) / 0x7fffffff)
  // 活跃度：**不是每天都有用量**（真实 metrics.jsonl 近一年 37 天有记录）——工作日约六成活跃、
  // 周末一成多，另有几段连续断档（出差/休假）：热力图才有留白与连续天数分段，不是一片实心。
  const GAPS = [[40, 47], [118, 124], [196, 198], [268, 275]]
  for (let i = 364; i >= 0; i--) {
    const date = new Date(today)
    date.setDate(date.getDate() - i)
    const dow = date.getDay()
    const weekend = dow === 0 || dow === 6
    let scale = 0
    if (rnd() < (weekend ? 0.16 : 0.64)) scale = (weekend ? 0.2 : 0.5) + rnd() * 0.55
    if (GAPS.some(([a, b]) => i >= a && i <= b)) scale = 0 // 连续断档
    if (i === 12) scale = 1.9 // 历史峰值日
    if (i === 2) scale = 1.15
    if (i === 1) scale = 1.0
    if (i === 0) scale = 0.35
    const turns = scale === 0 ? 0 : 2 + Math.round(scale * 14 + rnd() * 9)
    const models: { model: string; inTok: number; outTok: number; cost: number }[] = []
    let total = 0
    let cost = 0
    if (scale === 0) {
      days.push({ key: day(date), date, total: 0, cost: 0, models }) // 未使用：不产数据（热力图留白）
      continue
    }
    for (const m of MOCK_STATS_MODELS) {
      const share = m.weight * (0.7 + rnd() * 0.6)
      const n = Math.max(1, Math.round(turns * share))
      const inTok = Math.round(n * m.inTok * (0.85 + rnd() * 0.3))
      const outTok = Math.round(n * m.outTok * (0.85 + rnd() * 0.3))
      const c = (inTok * m.price.in + outTok * m.price.out) / 1e6
      models.push({ model: m.key, inTok, outTok, cost: c })
      total += inTok + outTok
      cost += c
    }
    if (total > 0) days.push({ key: day(date), date, total, cost, models })
  }

  const cut = from || '0000-00-00'
  const inWindow = days.filter((d) => d.key >= cut)
  let cum = 0
  const cumByDay = new Map<string, number>()
  for (const d of days) {
    cum += d.total
    cumByDay.set(d.key, cum)
  }
  const byDayModel = new Map<string, { Day: string; Model: string; Input: number; Output: number; CacheRead: number; CostUsd: number }>()
  for (const d of inWindow) {
    for (const m of d.models) {
      const k = `${d.key}\u0000${m.model}`
      const row = byDayModel.get(k) ?? { Day: d.key, Model: m.model, Input: 0, Output: 0, CacheRead: 0, CostUsd: 0 }
      row.Input += m.inTok
      row.Output += m.outTok
      row.CacheRead += Math.round(m.inTok * 0.86)
      row.CostUsd += m.cost
      byDayModel.set(k, row)
    }
  }
  const modelsTotal = MOCK_STATS_MODELS.map((m) => ({
    key: m.key,
    Input: days.reduce((a, d) => a + (d.models.find((x) => x.model === m.key)?.inTok ?? 0), 0),
    Output: days.reduce((a, d) => a + (d.models.find((x) => x.model === m.key)?.outTok ?? 0), 0),
    CostUsd: days.reduce((a, d) => a + (d.models.find((x) => x.model === m.key)?.cost ?? 0), 0),
  }))
  const peak = days.reduce((a, d) => (d.total > a.total ? d : a), days[0] ?? { key: '', total: 0 })
  const activeDays = new Set(days.filter((d) => d.total > 0).map((d) => d.key)) // 0 值日 = 未使用
  let currentStreak = 0
  for (let i = 0; ; i++) {
    const d = new Date(today)
    d.setDate(d.getDate() - i)
    if (!activeDays.has(day(d))) break
    currentStreak++
  }
  let longestStreak = 0
  let run = 0
  for (let i = 364; i >= 0; i--) {
    const d = new Date(today)
    d.setDate(d.getDate() - i)
    run = activeDays.has(day(d)) ? run + 1 : 0
    if (run > longestStreak) longestStreak = run
  }
  const totalIn = days.reduce((a, d) => a + d.models.reduce((x, m) => x + m.inTok, 0), 0)
  const totalOut = days.reduce((a, d) => a + d.models.reduce((x, m) => x + m.outTok, 0), 0)
  const totalCost = days.reduce((a, d) => a + d.cost, 0)
  const winIn = inWindow.reduce((a, d) => a + d.models.reduce((x, m) => x + m.inTok, 0), 0)
  const winOut = inWindow.reduce((a, d) => a + d.models.reduce((x, m) => x + m.outTok, 0), 0)
  const winCost = inWindow.reduce((a, d) => a + d.cost, 0)
  // 有价性三分桶（2026-09-23）：mock 也按真桥口径给 —— 大部分有价，最后一个模型当作
  // 未收录价（无价），另留少量旧行（unknown）。前端「无价调用占比」卡片因此能在浏览器里渲染。
  const mockCalls = Math.max(1, Math.round(days.reduce((a, d) => a + 1 + d.models.length, 0) * 1.6))
  const unpricedCalls = Math.max(1, Math.round(mockCalls * 0.12))
  const unknownCalls = Math.max(1, Math.round(mockCalls * 0.05))
  const pricedCalls = Math.max(0, mockCalls - unpricedCalls - unknownCalls)
  const unpricedKey = modelsTotal.length > 0 ? modelsTotal[modelsTotal.length - 1].key : ''
  return {
    Stats: {
      TotalTokens: totalIn + totalOut,
      TotalCostUsd: totalCost,
      PeakDayTokens: peak.total,
      PeakDay: peak.key,
      LongestChatMs: 4 * 3600e3 + 12 * 60e3, // 4h12m（示例会话跨度）
      LongestChatAt: `${days[days.length - 2]?.key ?? ''}T18:20:00+08:00`,
      CurrentStreak: currentStreak,
      LongestStreak: longestStreak,
      ActiveDays: activeDays.size,
      Sessions: Math.round(days.reduce((a, d) => a + 1 + d.models.length, 0) * 1.6),
      FirstDay: days[0]?.key ?? '',
      LastDay: days[days.length - 1]?.key ?? '',
      PricedCalls: pricedCalls,
      UnpricedCalls: unpricedCalls,
      UnknownPricingCalls: unknownCalls,
    },
    // Reasoning ⊆ Output、CacheWrite1h ⊆ CacheWrite（2026-09-23 补齐维度）：mock 按固定
    // 比例派生（真桥是上游回报的真实值），让统计页的「思考占比」在浏览器里可渲染
    Total: {
      Input: winIn, Output: winOut, Reasoning: Math.round(winOut * 0.35),
      CacheRead: Math.round(winIn * 0.86), CacheWrite: Math.round(winIn * 0.05),
      CacheWrite1h: Math.round(winIn * 0.05), CostUsd: winCost,
    },
    ByDay: inWindow.map((d) => {
      const out = d.models.reduce((a, m) => a + m.outTok, 0)
      const inTok = d.models.reduce((a, m) => a + m.inTok, 0)
      return {
        Key: d.key, Input: inTok, Output: out, Reasoning: Math.round(out * 0.35),
        CacheRead: Math.round(inTok * 0.86), CacheWrite: Math.round(inTok * 0.05),
        CacheWrite1h: Math.round(inTok * 0.05), CostUsd: d.cost,
        CumTokens: cumByDay.get(d.key) ?? 0,
      }
    }),
    ByDayModel: [...byDayModel.values()],
    ByModel: modelsTotal
      .map((m) => ({
        Key: m.key,
        Input: m.Input,
        Output: m.Output,
        Reasoning: Math.round(m.Output * 0.35),
        CacheRead: Math.round(m.Input * 0.86),
        CacheWrite: Math.round(m.Input * 0.05),
        CacheWrite1h: Math.round(m.Input * 0.05),
        CostUsd: m.CostUsd,
        // 最后一个模型当作「价表未收录」：无价调用计数（卡片 hint 的主要来源）
        UnpricedCalls: m.key === unpricedKey ? unpricedCalls : 0,
      }))
      .sort((a, b) => a.Key.localeCompare(b.Key)),
    ByWorkspace: [
      { Key: '/mock/proj-auth', Input: Math.round(totalIn * 0.46), Output: Math.round(totalOut * 0.46), CacheRead: 0, CostUsd: totalCost * 0.42 },
      { Key: '/mock/proj-billing', Input: Math.round(totalIn * 0.31), Output: Math.round(totalOut * 0.31), CacheRead: 0, CostUsd: totalCost * 0.33 },
      { Key: '/mock/proj-search', Input: Math.round(totalIn * 0.23), Output: Math.round(totalOut * 0.23), CacheRead: 0, CostUsd: totalCost * 0.25 },
    ],
  }
}

export function mockTransport(): Transport {
  const tr = new MockTransport()
  // 演示/lab 接缝：把真实事件注入 mock 的推送通道（走的是真 store 门禁、真渲染路径，
  // 只是数据源换成了这次调用）。用来演示那些**只有服务端才会发**的事件 ——
  // memory_activity / run_silent_end / session_budget_exceeded 之类，mock 的脚本里
  // 没有对应流程，但它们在前端的呈现（一行信号）必须能被看见、被断言。
  const dev = (import.meta as { env?: { DEV?: boolean } }).env?.DEV
  if (dev) {
    (globalThis as { __mockEmit?: (e: Record<string, unknown>) => void }).__mockEmit = (e) => {
      ;(tr as unknown as { emit: (x: Record<string, unknown>) => void }).emit(e)
    }
    // 内嵌编辑器（PR-05b）：浏览器里没有第二个进程，外部变更必须显式打一枪 ——
    // 冲突三条动作（重新加载 / 覆盖保存 / 取消）在无真 bridge 时也要能点通。
    ;(globalThis as { __haiMockExternalChange?: (p: string, o?: { deleted?: boolean; content?: string }) => string })
      .__haiMockExternalChange = (p, o) => tr.externalChange(p, o)
  }
  return tr
}

// deepMerge：真 bridge 的 mergeJSONInto 语义（对象递归合并，数组/标量整体替换）。
function deepMerge(base: Record<string, unknown>, patch: Record<string, unknown>): Record<string, unknown> {
  const out: Record<string, unknown> = { ...base }
  for (const [k, v] of Object.entries(patch)) {
    const cur = out[k]
    if (v && typeof v === 'object' && !Array.isArray(v) && cur && typeof cur === 'object' && !Array.isArray(cur)) {
      out[k] = deepMerge(cur as Record<string, unknown>, v as Record<string, unknown>)
    } else {
      out[k] = v
    }
  }
  return out
}

// hub_need_resolve 的入参校验（P1 复审非阻塞）：与真实 bridge 的
// desktop/bridge/hub_taskboard.go（hubNeedResolve / hubNeedAnswers）同口径。
// mock 原先「任何 resolution 成功 → need 标记 resolved」，于是前端在假的成功里
// 看不到 fail-closed 分支：交接拼错 resolution 会被静默消费、提问缺 answers 也算处理完。
// 返回 '' 表示通过，否则返回与 Go 侧同样的中文错误。
export function mockHubNeedResolveCheck(kind: string, resolution: string, answers: unknown): string {
  switch (kind) {
    case 'question': {
      // Go：answers == nil → 缺少 answers；能解成 [{question_id,answer}] 且非空即通过；
      // 否则按 map 解，空 map → answers 不能为空；两种都不成立 → 格式错误。
      if (answers === undefined || answers === null) return '缺少 answers'
      if (Array.isArray(answers)) {
        const ok = answers.length > 0 && answers.every((a) => !!a && typeof a === 'object'
          && String((a as { question_id?: unknown }).question_id ?? '').trim() !== '')
        return ok ? '' : 'answers 格式错误: 需要 [{question_id,answer}] 或 {question_id: answer}'
      }
      if (typeof answers === 'object') {
        return Object.keys(answers as Record<string, unknown>).length > 0 ? '' : 'answers 不能为空'
      }
      return 'answers 格式错误: 需要 [{question_id,answer}] 或 {question_id: answer}'
    }
    case 'handoff': {
      // 只有明确的接受/拒绝才改交接状态；「标记已读」只读。未知 resolution fail-closed。
      const accept = resolution === 'accept' || resolution === 'accepted' ||
        resolution === 'approve' || resolution === 'approved' || resolution === 'true'
      const decline = resolution === 'decline' || resolution === 'declined' || resolution === 'deny' ||
        resolution === 'denied' || resolution === 'reject' || resolution === 'rejected' || resolution === 'false'
      const read = resolution === 'acknowledged' || resolution === 'ack' || resolution === 'read'
      return accept || decline || read ? '' : `未知的交接处理方式: ${resolution}`
    }
    case 'approval':
    case 'failure':
    case 'budget':
      return ''
    default:
      return `未知的 Need 类型: ${kind}`
  }
}
