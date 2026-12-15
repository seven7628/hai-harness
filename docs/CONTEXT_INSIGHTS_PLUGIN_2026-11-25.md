# 上下文洞察插件（context-insights）实施记录

> 2026-11-25。CreateMode 网页插件；2026-12 起为**随包内置插件**，源目录 `desktop/vendor/builtin-surfaces/context-insights/`
> （原 `desktop/vendor/builtin-surfaces/context-insights/`，已移入随包集合；bridge 启动时装到 `~/.go-code/surfaces/`）。
> 目标：把 Token 用量、模型/工具/命令/技能排行榜、活跃热力图、耗时与会话明细做成一页。

## 1. 形态与边界

- `surface.json` 声明 **web 插件**（`web.start` 拉起 `node server.mjs`），两个入口：
  「上下文洞察」`/`、「排行榜」`/#/leaderboards`。
- 宿主命令只声明 `ui.toast`；**不碰** `surface_command` / D11 退役命令，也不申请写权限。
- 数据服务只监听 `127.0.0.1:5391`，只提供 GET；静态资源白名单在 `public/`。
- 为什么不用 ESM 面板：面板只有 `host.command`，拿不到 `metrics.jsonl` / `events`；
  网页插件的子进程本来就能只读本机数据，manifest 能力面反而更小。

## 2. 数据口径

| 数据 | 来源 | 口径 |
|---|---|---|
| Token / 成本 / 模型 | `~/.go-code/metrics.jsonl` | 每行一次 LLM 调用；`InputSemantics` 判 inclusive/exclusive；成本优先上游 µUSD，回退价表 + `settings.json provider[].prices` |
| 工具 / 失败 / 时长 | `events/**.jsonl` `tool_run_start/end` | 按工具名；失败取 `is_error`；时长按 `id` 配对 |
| 命令 | bash 的 `arguments.command` | **按派发**取第一段主程序（`cd x && git status` = git）；跳过内建/包装器/heredoc 结束符 |
| 技能 | `load_skill` 的 `name` | 加载次数、最近一次、涉及会话 |
| 模型等待 / tok/s | `llm_start/llm_end` | 按 `request_id` 配对；输出 tok/s = Output / llm 秒 |
| 活跃时长 | metrics 时间戳 | 相邻调用间隔 ≤5 分钟成段，**合并所有会话重叠**；不是 Σ(last-first) |
| SubAgent | `agent_start/end`、`task_started/end`、`agent_task_id` | 按 task_id 聚合、run 明细求和；`tooltask-*` 排除；token 取 `agent_end.usage`，总量里是切片 |
| 标题 | `titles_manual.json` > `titles.json` > 首条用户文本 | 与 bridge 的优先级一致 |

- 事件索引落在 `~/.go-code/cache/context-insights/events-index-v1.json`，按文件
  `size/mtime` 增量；版本化，口径变化时整表重建。
- 推理是 Output 的拆分，不重复加总；构成环只展示 usage 自报的 5 段
  （缓存读取 / 输入未命中 / 缓存写入 / 推理 / 回答），**不估算**工具定义/技能正文 token。
- 成本为 0 且 `Priced=true` 时显示「上游未计费」，不把 0 当免费。

## 3. 页面

- KPI：会话/活跃、Token（输入/输出/思考）、花费与有价调用、缓存命中、工程调用、
  活跃时长。
- 图表：按模型堆叠的每日 Token + 单日花费折线；y 轴 4 档；30 天自动稀疏 x 标签。
- 热力图：13 周；点击某天 = `range=day:YYYY-MM-DD`，再点一次回到 7 天。
- 榜单：模型（Token/花费/命中/失败）、工具（次数/失败/最近/会话）、命令（主程序）、
  技能（加载次数/最近）。点任意行按该维度筛选会话；再点同一行取消。
- 构成 + 耗时 + 会话：Token 构成环、模型等待/工具执行分段、输出 tok/s；
  会话卡片支持搜索、最近/Token/上下文/花费/时长排序、按工作区分组、详情抽屉。
- SubAgent：总览的独立卡片（状态/会话/运行/工具/Token/时长，点行筛选）、
  排行榜页第五张榜单、会话卡片「子代理 ×N」与详情抽屉（Top 8 + 查看全部）。
- 设置：默认范围、货币（USD/CNY 换算）、榜单条数、自动刷新、重建索引；
  只写 `localStorage`。
- 路由：第二个入口 `/#/leaderboards` 复用同一份报告渲染四张完整榜单。

## 4. 验证

```bash
# 静态预检
node desktop/vendor/create-mode-skills/create-mode/scripts/validate-plugin.mjs desktop/vendor/builtin-surfaces/context-insights

# 真安装器（临时 HOME）→ status applied、entries=2、hash/index 正确
bash desktop/vendor/create-mode-skills/create-mode/scripts/install-smoke.sh "$PWD/desktop/vendor/builtin-surfaces/context-insights"

# 数据口径回归
cd desktop/vendor/builtin-surfaces/context-insights && node --test server.test.mjs
```

浏览器验收（`node server.mjs` + 640/700/1200 宽度）：KPI/图表/热力图/榜单/抽屉/设置/
排行页均无 `pageerror`，无横向溢出；点击模型/工具/热力图会写入筛选 chip 并刷新；
`/api/export` 返回 CSV；`/api/cache/clear` 可重建索引。

## 5. 已知边界

- 端口固定 `5391`（manifest `web.url` 与 `web.start.env.PORT` 同源）；被占用时宿主显示
  错误态，改两处即可。
- 「点会话卡片直接打开宿主会话」没有受保护跳转可用；当前打开插件内详情抽屉，
  提供复制会话 ID / 摘要。
- 会话卡片/榜单的「工具/命令/技能」来自事件日志；事件文件被清理后这些维度会变小，
  Token/成本仍以 metrics 为准。
## 6. 2026-12：工作区汇总 + 随包内置（v0.2.0）

- **新模块「工作区 Token 汇总」**：概览页 KPI/图表之下 + 排行榜页第一张榜。每行 = 一个
  工作区（metrics 的 `Workspace`）：计费 Token、占比、花费（实收/清单价双口径）、会话/调用、
  缓存命中、近 7 天 spark。行可点：筛选该工作区，再点同一行取消。
  - 数据面 `workspaceSummary()`：**不跟随工作区筛选**（否则筛完只有一行、点不回来；
    旧下拉框就是这个症状），跟随 model 筛选，tool/cmd/skill/agent 不参与；
    `spark` 固定近 7 天（不随 range 缩短）；同名工作区逐级加长路径消歧。
- **随包分发**：源目录从 `templates/` 移到 `desktop/vendor/builtin-surfaces/context-insights/`
  （打包 → `Resources/builtin-surfaces`）。Electron 传 `GO_CODE_BUILTIN_SURFACES_DIR`，
  bridge 启动时 `ensureBuiltinSurfaces()` 同步到 `~/.go-code/surfaces/`：
  内容修订决定升级、升级保留 enabled、用户自己的同 id 插件/dev 安装不动、
  卸载写墓碑（同版本不复活，随包 version 变高才装回）、旧模板路径的历史安装会被认领。
  - 2026-12-12 补：源目录搬家会让老 dev 软链悬空（右栏显示「插件缺失或没有加载」）。
    同步现在会认领「源已不存在 + 来源是我们自己旧路径」的 dev 记录，替换成随包拷贝；
    「index 有记录但目录被删/悬空」也不再被 hash 短路（必须真的重装）。
    回归：`TestBuiltinSurfaceSyncRepairsBrokenLegacyDev` / `...RepairsMissingInstallDir`。
- 验收：`go test ./desktop/bridge/ -run 'BuiltinSurface|Surface'`；
  `node --test server.test.mjs`；`install-smoke.sh <插件目录>`；浏览器 520/700/1512 三档无溢出。
