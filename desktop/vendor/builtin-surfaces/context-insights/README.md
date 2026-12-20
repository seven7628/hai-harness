# 上下文洞察（context-insights）

一个 **CreateMode 网页插件**：把 go-code 的 Token 用量、按工作区的消耗汇总、模型/工具/命令/技能排行榜、
活跃热力图、耗时构成和会话明细放在一页里。

**它是随应用分发的内置插件**（2026-12）：源码在 `desktop/vendor/builtin-surfaces/context-insights/`，
打包进 `Contents/Resources/builtin-surfaces/`，bridge 启动时同步安装/升级到 `~/.go-code/surfaces/`。
用户不需要 CreateMode / `surface_install` 就能在右栏 `＋ → 面板插件` 看到「上下文洞察 / 排行榜」。

截图对应的区块：

| 区块 | 回答的问题 |
|---|---|
| KPI | 时间范围内有多少会话、花了多少 Token/多少钱、缓存命中率、调用次数、活跃时长 |
| 7 天用量 | 每天的计费 Token（按模型堆叠）与单日花费折线 |
| 活跃热力图 | 最近 13 周哪几天在用；点某天只看当天 |
| 技能加载 | 加载了哪些技能、各多少次、最近一次 |
| 工具调用 | 每个工具调用多少次、失败多少次、最近一次 |
| 命令执行 | bash 调用的主程序分布（git / python3 / grep…） |
| Token 统计 | usage 口径的 Token 构成环 |
| 耗时统计 | 模型等待 vs 工具执行的累计时长、输出 tok/s |
| 模型排行榜 | 按 Token 排序，附调用数、命中率、花费；可点选筛选 |
| SubAgent | 子智能体（agent_spawn / subagent_explore）按 Token/运行/工具/状态排序；可点选筛选；会话详情列出该会话的子代理 |
| Context Composition | 所选范围的计费 Token 去了哪里 |
| **工作区 Token 汇总** | 每个工作区的计费 Token、占比、花费（实收/清单价）、会话与调用、缓存命中、近 7 天走势；点一行按工作区筛选，再点一次取消。汇总本身不跟随工作区筛选 —— 它就是切换入口 |
| 会话卡片 | 每个会话的 Token/花费/调用/时长/模型/工具；搜索、排序、按工作区分组、看详情 |

第二个入口「排行榜」（`/#/leaderboards`）是同一份数据的完整榜单，第一张是
「工作区 Token 排行榜」（与总览页的汇总模块同一份数据/交互）。

## 为什么是 web 插件而不是 panel.js

看板需要读 `~/.go-code/metrics.jsonl` 与 `~/.go-code/events/**.jsonl`。ESM 面板插件只有
`host.command`，D11 之后没有读取指标/项目数据的命令；`web.start` 拉起的子进程是用户态
Node 程序，可以只读这些本机文件。manifest 里**没有声明任何宿主命令**（只用 `ui.toast`
做导出/复制提示），能力面就是「本机只读 + 一个 127.0.0.1 端口」。

## 数据口径

- **Token / 成本 / 模型**：`~/.go-code/metrics.jsonl`，bridge 每次 LLM 调用落一行。
  - `Input` 已是总输入（`core.Usage` 契约：Anthropic 协议由 provider 层把 `CacheRead` /
    `CacheWrite` 加进 `Input`；`InputSemantics` 只是判定来源标记，汇总时**不再相加**）。
    计费 Token = `Input + Output`，缓存命中 = `CacheRead / Input`。防御历史坏行：若
    `CacheRead + CacheWrite > Input`（曾把 Anthropic 端点误标成「已含缓存」），按
    `Input + CacheRead + CacheWrite` 补回总输入，否则命中率会超过 100%。
  - 成本有两个数：`Usage.Cost.Total` 是**实收**（µUSD，订阅/额度端点恒 0 是正确结论），
    `Usage.Cost.ListTotal` 是**清单价**（按价目表应付）。展示口径与状态栏一致：
    实收 > 0 显示实收，实收为 0 显示清单价，差额写在 KPI 副行 —— 只读 Total 会让
    OpenCode Zen Go 这类端点的整块看板显示 `$0.00`（2026-12-01 报障）。
    没有 Cost 的旧行按内置价表 + `settings.json` 的 `provider[].prices` 现算（两者相等）。
  - 推理（Reasoning）是 Output 的拆分，**不重复加总**。
- **工具 / 命令 / 技能 / 耗时**：`~/.go-code/events/<wsKey>/<sid>.jsonl`
  - `tool_run_start` / `tool_run_end` → 工具次数、失败、时长；
  - `tool_run_end.exec.outcome` 是 engine 归一化后的命令结局：`ok` /
    `command_failed` / `benign_nonzero` / `timeout` / `canceled`；
    `exec.pipeline_exit_codes` 是 bash 管道每一段的退出码（`go test … | tail`
    的测试失败不会被 tail 的 0 吞掉）；`error_code` 是稳定的错误分类
    （`policy_block` / `resource_exhausted` / `shell_syntax` / `stale_id` …）。
  - bash 的 `arguments.command` → 按「派发」取第一段主程序（`cd x && git status` = git），
    heredoc 结束符（PY/EOF）与 shell 内建不算；
  - `load_skill` 的 `name` → 技能加载；
  - `llm_start` / `llm_end` → 模型等待时长与输出 tok/s；
  - 首次扫描 400MB 级事件日志约 2s，之后按文件 size/mtime 增量索引到
    `~/.go-code/cache/context-insights/events-index-v1.json`（版本化，口径变了会重扫）。
- **活跃时长**：同一会话相邻两次调用间隔 ≤5 分钟算作活动，并**合并所有会话的重叠区间**
  —— 不是 Σ(last-first)（并行子 agent 会重复计时）。
- **SubAgent**：同一条事件流里 `agent_start.depth>0 / task_id=task-* / parent_run_id`
  的运行为子智能体；按 `task_id` 聚合、按 run 明细求和（多次 resume 不丢）。
  Token/成本取 `agent_end.usage`（运行自报），工具按 `agent_task_id`/`run_id` 归属。
  `tooltask-*` 是后台工具任务，**不是** SubAgent，已排除。
  注意：SubAgent 的 Token 已经包含在总量里，卡片上的占比是「切片」不是可加的第五段。
- **会话标题**：`titles_manual.json` > `titles.json` > 首条用户文本截断 > `会话 <id 后缀>`。
- **工作区汇总**（`workspaceSummary`）：只按 metrics 的 `Workspace` 字段分组（每次调用落盘）。
  工作区筛选**不影响**这张表（否则筛完只剩一行，就点不回来了）；模型筛选跟随（与图表同口径），
  工具/命令/技能/子代理筛选不参与（它们的事件索引没有 workspace 归属）。同名工作区逐级加长
  路径后缀消歧（`a/go-code` / `b/go-code`）；`spark` 固定「近 7 天」，不随 range 缩短。
- 不估算「工具定义/技能正文占多少 token」这类没有落盘的数据；构成环只展示 usage 自报的量。

## 本地运行

```bash
cd desktop/vendor/builtin-surfaces/context-insights
node server.mjs                 # http://127.0.0.1:5391
node --test server.test.mjs     # 纯函数回归（口径/命令解析/聚合/标题优先级）
```

零依赖，Node >= 18。普通浏览器打开时没有 `window.haiHost`，除 toast 外功能一致。

## 安装 / 验证（CreateMode）

```bash
# 1. 静态预检
node desktop/vendor/create-mode-skills/create-mode/scripts/validate-plugin.mjs "$PWD/desktop/vendor/builtin-surfaces/context-insights"

# 2. 真安装器（临时 HOME，权威的 applied/rejected）
bash desktop/vendor/create-mode-skills/create-mode/scripts/install-smoke.sh "$PWD/desktop/vendor/builtin-surfaces/context-insights"

# 3. 数据服务回归
cd desktop/vendor/builtin-surfaces/context-insights && node --test server.test.mjs
```

**打包版不需要安装**：bridge 启动时把 `Resources/builtin-surfaces/context-insights/` 同步到
`~/.go-code/surfaces/context-insights/`（内容修订变了才覆盖，保留用户的启用/停用开关）。
手动重装仍可走 CreateMode 的 `surface_install({ target: "<本目录绝对路径>" })`。
入口在右栏 `＋ → 面板插件` → 「上下文洞察 / 排行榜」。
**不需要**先手动起 server：第一次打开标签时宿主会探活，没起才 spawn；关标签不杀服务。

> 从 Finder 启动应用时宿主进程的 `PATH` 是 launchd 最小集合；宿主在 spawn 插件服务前
> 会按 `node-path.ts` 的常见安装位置（Homebrew / nvm / fnm / volta / mise 等）把探测到的
> `node` 目录前插到服务 `PATH`。若 node 装在未覆盖的自定义位置，可在 `surface.json` 里把
> `web.start.command` 写成 `which node` 的绝对路径（例如 `/opt/homebrew/bin/node`）。

## 设置

页面右上角「插件设置」：

- 默认时间范围（今天 / 7 / 30 / 全部）
- 货币 USD / CNY（默认 USD；CNY 仅展示换算，不改数据）
- 榜单条数（8 / 12 / 20）
- 自动刷新（关 / 15 / 30 / 60 秒）
- 重建事件索引（删缓存后重扫，约 2s）

设置只存 `localStorage`（插件自己的命名空间），不写宿主配置。

## 边界

- 只读；服务只监听 `127.0.0.1`；不提供任何写接口。
- 端口固定 `5391`（manifest 的 `web.url` 与 `start.env.PORT` 同源）。端口被占用时
  宿主显示错误态，改两处端口即可。
- 卸载（设置 → 面板插件 / `surface_remove`）会写一条「内置插件墓碑」：同一版本不会在下次
  启动时复活；只有随应用发布**更高 version** 时才会重新装回（墓碑只对随包安装、
  `builtin: true` 的记录生效；用户自己的 dev 软链不受影响）。
- 随包源目录搬家不会把用户留在墓碑上：dev 软链指向我们自己的旧路径（如
  `templates/<id>`）且源已不存在时，启动同步会把它替换成随包拷贝；「index 有记录但目录
  被删/软链悬空」也会重装，而不是因为 hash 相同短路。
- 「点击会话卡片打开会话」目前只能打开插件内详情抽屉：插件命令白名单里没有
  「按 id 打开宿主会话」的受保护跳转；详情抽屉提供复制会话 ID。
