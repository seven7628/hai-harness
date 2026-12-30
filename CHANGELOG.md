# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project uses
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.8.1] - 2026-12-30

### Fixed

- **实时语音打断 / 抢话**：用户已经在说话（Listening 轮 + VAD 正在收音）时助手才开始播报 ——
  不再把麦克风切去打断检测并重置 VAD，而是发 `voice.barge_in{reason:"overlap"}` 停播并
  保留现有输入 / Listening 轮（此前会把整句切成多个碎片回合、连锁打断多个 turn）。关键字
  打断的增量 ASR 增加能量格栅 + 200ms 语音漏桶（播报期静音不再空转 ASR 抢 TTS 推理
  worker）、裁剪缓冲前导静音与自适应重试（非回声 150ms / 回声 800ms），命中更快且不再因
  晚触发截掉关键字开头（「停一下」不再被听成「等一下」）。
- **流式 TTS 收口**：段内流式在段未合成完（`AudioRef` 未到）时不再提前发 `final`；响应
  `delivery=delivered` 后补判 `playback.completed`（短音频 / 收口晚于播放结束不再卡在
  `playing`，响应正常 `ended`）。
- **轮次检测**：Silero 端点静音默认 300 → 350 ms（有效 352 ms，+32 ms/轮），320 ms 句内
  停顿（如「…发布计划，」）不再把一句话切成两轮回复；设置页默认文案同步。

### Added

- **真实语音场景验证台与组件基准**：`TestVoiceLiveScenario*`（真实 X-ASR 流式 + Qwen3-ASR
  终稿 + mlx TTS + 真实 Speech/Voice Runtime：多轮、关键字/融合/连续/overlap 打断、轮次
  检测、过短/噪声/回声、关键字路忽略非关键字）、`TestVoiceLiveBench*`（终稿/流式 partial/TTS
  流式 vs 非流式/端到端分阶段首声 + sidecar CPU/RSS），以及桌宠真 Electron 场景 E2E
  `npm run e2e:pet:live-scenarios`（两轮「停一下」关键字打断 + 真实 Web Audio 播放）。

## [0.8.0] - 2026-12-29

### Added

- **真流式 ASR（`/v1/realtime`）—— 话筒与桌宠实时语音的说话中字幕边走边出、只增不改。**
  说话中的回显改为模型级增量解码（append-only：已显示过的字不再被重写），端点/停止后
  仍由 Qwen3-ASR 整段转写给出终稿（中文与标点更准）。流式后端可与整段后端分址配置
  （`voice.asr.realtime_base_url` / `settings.stt.realtime_base_url`，空 = 与 `base_url`
  同址；本机默认接 X-ASR-zh-en 的 sherpa-onnx CPU sidecar `:8001`，模型
  `x-asr-zh-en-480ms`），设置页新增「流式模型」「流式服务地址」字段，`settings-store`
  白名单放行 `realtime_model` / `realtime_base_url`。会话打不开 / 中途断线 / 非流式模型
  自动回落原有快照重转与整段转写；桌宠 actor 一次 utterance 一条会话（预卷补喂、
  打开期攒帧 ≤3s、打断预卷、在线时伪流式与投机终稿让位）。
- **外部智能体模型侧工具**：新增 `external_agent` / `external_agent_send` /
  `external_agent_interrupt` / `external_agent_resume` / `external_agent_list`（direct 与
  codemode 均可达，只在至少启用一个外部智能体时注册；schema 字节稳定，动态清单走工具结果）。
  支持运行中排队发送、同 task_id 续跑（ACP `session/resume` 接回原会话，失败回落
  `session/load`）、磁盘记录桥接重启 adopt；Composer 发起的任务仍只走事件/任务卡。
- **测试与验收**：`go test ./voice/...`（流式客户端单测 + actor 真流式单测）、
  `npm run test:mic-realtime`、`npm run e2e:mic-realtime`（真 Chromium 假麦 + 脚本化
  `/v1/realtime`：append-only、16k 声明、实时在线时跳过快照、停止后整段润色、
  非流式回落）；live 验收见 AGENTS.md §6「真流式 ASR」行。

### Fixed

- 外部智能体：PATH 缺 `~/.local/bin` 等目录时误报「未安装」（探测与 ACP spawn 走同一解析，
  Electron bridge/plugin 子进程环境补 `~/.local/bin`）。
- 已摘离为后台任务的工具不再冒充当前活动：Working 头、输入框上沿运行条与左栏会话行
  跟随真实活动变化（后台任务仍在任务卡/子智能体树可见）。

## [0.7.0] - 2026-12-29

### Added

- **外部智能体（External Agents）——在 HAI 里直接驱动 Claude Code / Codex / Antigravity /
  OpenCode / Gemini 等桌面 Agent。** 设置页新增「外部智能体」（内置目录 + 检测状态 + 启停 /
  自动批准 / 自定义条目增删），Composer 新增智能体选择器（键盘可达、选择持久化、被删/停用
  自动回落 HAI），任务卡 / 车道 / 审批卡统一展示品牌图标 + 应用名 + 「外部」胶囊。
  底层新增 `desktop/externalagent`（纯标准库 ACP v1 客户端）与 bridge 仅 4 条新命令
  （`external_agents_list/refresh/set`、`external_agent_task`）+ 1 行 dispatch，零核心流程
  改动；任务复用现有事件（`agent_task_id`），审批经 `Session.RequestApproval` 全路径配对，
  外部 elicitation 映射到 `AskUserQuestion`。
- **HAI 作为 ACP 服务端（`hai-acp`）——让 Zed / JetBrains / Neovim 等 ACP 客户端接入 HAI。**
  `desktop/acp` 用独立进程经现有 bridge NDJSON 翻译 ACP v1（单向依赖，分层测试锁定）：
  `initialize` / `session/new|list|load|resume` / `set_mode` / `set_title` / `prompt` /
  `cancel` / `request_permission` / elicitation；支持 `compaction_update`、`session/list`
  游标分页与客户端能力协商。
- **`hai-exec` headless CLI**：`-p/--print`、`--output-format stream-json|json|text`、
  `--cwd/--mode/--model/--effort/--resume`，退出码 0/1/2/130。
- **分发**：`@hai/cli` npx 包装（平台守卫、GitHub Release 下载、SHA256 与解包校验）、
  ACP Registry `packaging/acp/agent.json` + icon；release 产出
  `HAI-acp-<version>-macos-arm64.zip`（macOS arm64 only），并校验三处清单版本号。

### Fixed

- ACP 适配器评审修复：错误码对齐 schema、`session/load` 历史回放去重与 tool 状态映射、
  取消后迟到事件隔离、陈旧审批不自动放行、`BridgeClient` 末行丢失、exec `--mode/--resume`
  预校验与结算级取消。
- 外部智能体评审修复：超长行 / 关闭卡锁、请求 panic 兜底、空闲不误发 `session/cancel`、
  工具终态与 `TaskEnd` 顺序、审批全路径配对、`interrupt_task` 仅拦截自有任务。
## [0.6.13] - 2026-12-28

### Added

- **全局实时语音与桌宠。** 语音唯一入口收敛到桌宠（支持无项目会话启用、隐藏停麦、
  主窗关闭后仍可说话）；实时语音支持关键字打断与可选的 Silero VAD 自动打断
  （需显式开启 + 客户端 AEC 声明）、语义端点、连续听与投机终稿、语音助手专用 LLM；
  本机 `mlx_audio` Qwen3-0.6B ASR/TTS、段内流式 TTS、结果侧流式 partial ASR、
  AudioWorklet 音频线程采集与抗混叠重采样。
- **语音前后台拆分。** 前台快答、后台独立模型执行并以 `background_report` 回播报；
  连续听排队、打断与失败路径不再互相阻塞。
- **Live Widget v2（会话内 html 围栏）。** 流式期无脚本 shell + token 级 patch，
  闭合后执行完整文档；`window.hai` 动作只进待发送条，支持错误条一键让 AI 修复，
  宿主注入设计令牌、基础样式与本地字体；补齐 `form` 等原生表单控件。
- **Agent 活动指示器。** 统一活动模型与内联 SVG 环/字形，覆盖桌面端左栏、SubAgent 树、
  输入框上沿运行条、LivePanel 与 Hub 单聊/群聊；按优先级只显示最重要一项，其余进 tooltip。
- **转录密度新增「极简」档**（极简 / 简洁 / 详细）：运行时默认收起为一行
  `Working + 活动指示器`，点开即简洁档展开态；交卷后与简洁档共用同一 WorkBox。

### Fixed

- **上滑查看历史消息时加载更早内容定位错误。** 阅读态启用浏览器原生 scroll anchoring，
  并以视口内参考节点做几何补偿；连续多页前插与底部追加新内容都保持当前阅读位置。
- **输入框上沿运行状态条活动环与文字未对齐**（按文字墨迹中心校正 1px）。
- **Anthropic 兼容端点**（new-api 等转译层）的推理回传与思考档位处理。
- **实时语音边界问题**：空响应导致的响应/队列卡死、连续听多条排队死锁、段内流式跨
  chunk 截断、首段延迟与首句丢失、播报回声自打断、停止后队列不放行等。
- **execproc codemode spool 路径移入沙箱可见目录**，避免沙箱内读取失败。

### Changed

- **压缩后不再追加上下文 Handoff 系统提醒**（摘要 + TaskAnchorReminder 即续跑上下文；
  输入侧 `[FileLedger]` / `[TodoSnapshot]` / `[TaskStates]` 注入保留）。
- **提示词与 `visual-ui` 技能对齐**：GFM 作为兜底默认格式；载体清单补齐 timeline；
  触发词中英融合并说明宿主注入设计令牌/基础样式。

## [0.6.12] - 2026-12-20

### Fixed

- **自动更新安装成功后删除下载的更新包与解压目录。** 换包脚本原来的只 `rm` 旧 `.app`、
  `mv` 新 `.app`、`open` 新应用，下载的 `HAI-<version>-arm64.zip`（约 140MB）与
  `extract-<stamp>/` 会一直留在 `~/Library/Application Support/hai-desktop/updates/`，
  直到下一次下载更新才被 `cleanupStale` 清掉。现在 `mv` 成功后脚本立即删除解压目录与 zip
  （只保留很小的 install 日志便于排障）；换包失败时仍保留 zip，用户可重试。

## [0.6.11] - 2026-12-20

### Fixed

- **历史 usage 坏行按 EffectiveInput 口径修正，旧会话状态栏缓存命中率不再被夹成 100%。**
  `minimax-token-plan` 曾被误标「已含缓存」，Provider 把 Anthropic 的未命中段
  `input_tokens` 写进 `core.Usage.Input`，出现 `CacheRead+CacheWrite > Input` 的不可能行；
  状态栏按会话累计 `cacheRead/input` 算命中率时超过 100%（实测 136%）被夹成 100.00%，
  改回「自动」只影响新调用。现在 `core.Usage.EffectiveInput()` 统一修正单轮历史坏行
  （provider 计费/收尾、桥重放与前端实时累计都走同一口径），旧 checkpoint 在首次
  加载时按 `<record>.turns` 日志修正累计与轮次并迁移一次（新增
  `usage_input_normalized` 标记），无需新开会话即可恢复真实命中率（实测 98.67%）。

## [0.6.10] - 2026-12-20

### Fixed

- **修复 release 工作流里 `TestHubDMStreamMultiSegment` 的落盘/事件时序竞态。**
  DM 回复先写索引再发 `hub_message` 事件；测试只等索引里看到两条就断言事件条数，
  高负载 CI 上会撞上中间窗口（事件还差最后一条）。现在两者都到齐再断言。

## [0.6.9] - 2026-12-20

### Fixed

- **启动时不再弹出「屏幕录制」权限请求。** 启动路径里原有一次无条件的
  `desktopCapturer.getSources()` 预热，是给已删除的 Computer Use 截图留的；现在没有功能
  依赖它，却在每次启动时触发 macOS TCC 屏幕录制授权弹窗。已被删除，将来真需要截图时再在
  用户触发截图的那一刻请求权限。
- **说明（未签名构建的权限/钥匙串提示）：** 本地构建没有 Developer ID 签名（ad-hoc），
  每次重建/重装 CDHash 都会变；macOS 的 TCC 授权与 `hai-desktop Safe Storage` 钥匙串 ACL
  都绑定旧 CDHash，所以系统会把新包当成另一个应用重新询问。要在升级之间保留权限，需要用
  固定签名证书（Developer ID 或本机自签证书）签名；`始终允许` 只对同一份二进制有效。

## [0.6.8] - 2026-12-20

### Fixed

- **上下文洞察修复 Anthropic 行缓存重复相加（Minimax token-plan 命中率显示 50% 的根因）。**
  `metrics.jsonl` 遵循 `core.Usage` 契约：`Input` 已是总输入（Anthropic 协议在 provider 层
  已把 `CacheRead`/`CacheWrite` 加进去），`InputSemantics` 只记录判定来源。插件旧逻辑按
  `protocol:anthropic` 再相加一次，把 164M 总输入算成 326.7M、命中率 ~99% 算成 ~50%；
  现统一以 `Input` 为总输入，并对 `CacheRead+CacheWrite > Input` 的历史坏行（曾把
  Anthropic 端点误标成「已含缓存」）补回缓存避免命中率超过 100%。内置插件版本 0.2.1。
- **切换接入协议时 usage 口径回到「自动」。** 不再把旧协议的手工标注带进新协议：
  自动按协议默认 + 响应形状判定（Anthropic → 未含，OpenAI/Responses → 已含），
  只有端点违背协议声明时才需要手动覆盖。

## [0.6.7] - 2026-12-20

### Fixed

- **内置面板插件（上下文洞察 / 排行榜）打开不再报 `spawn node ENOENT`。**
  打包版从 Finder 启动时 Electron 继承的是 launchd 最小 PATH，不含 Homebrew/nvm 的
  `node`；插件服务此前直接拷贝进程 PATH（Go bridge 已补过、插件服务漏了），导致
  `web.start.command = "node"` 固定启动失败。现在 `serverSpawnEnv` 复用 `node-path.ts`
  的探测结果（Homebrew / nvm / fnm / volta / mise 等），PATH 缺 `node` 时前插其 bin 目录，
  并补了回归单测与插件 README 说明。

## [0.6.6] - 2026-12-20

### Fixed

- **软件更新检查改用 Chromium 网络栈，并让失败原因可诊断、可手动兜底。**
  主进程不再用 Node 全局 `fetch`（不跟随系统代理/PAC，代理环境下只会得到
  `fetch failed`），改为 Electron `net.fetch`（跟随系统代理、证书与 Chromium DNS）；
  检查更新在网络失败时自动重试一次（10s × 2），并把 `fetch failed` 的底层原因
  （如 `UND_ERR_CONNECT_TIMEOUT`）展开到错误文案里；网络失败卡片明确提示检查网络/代理，
  并始终提供「打开发布页」——检查失败没有 release 信息时主进程退回仓库 Releases 页，
  用户仍可手动下载安装包。

## [0.6.5] - 2026-12-20

### Fixed

- **`TestHubConversationRunTimeoutInterruptsAndContinues` 不再等待转瞬即逝的空闲窗口。**
  第一轮超时后泵会立刻投出排队的第二轮，`!running && !busy` 在 CI 上可能永远抓不到；
  改为以账本第一轮 `failed(run_timeout)` 为准。配合 0.6.4 把后续轮次上限提前调大，
  release 工作流恢复绿灯。

## [0.6.4] - 2026-12-20

### Fixed

- **继续消除 release 工作流中的测试竞态。**
  `TestHubConversationRunTimeoutInterruptsAndContinues` 在首轮超时定时器挂上后提前调大后续
  轮次上限，避免第二轮在测试放行前又撞上 500ms；codemode 的
  `TestScriptErrorCancelsInFlightCall` / `TestExitCancelsInFlightCall` 接受「call 帧在脚本
  收尾后才分派、工具根本未启动（零副作用）」这一合法结局，只有真的启动过的慢调用才要求
  收到取消信号。

## [0.6.3] - 2026-12-20

### Fixed

- **修复 release 工作流中 bridge 测试的剩余不稳定用例，发布链恢复绿灯。**
  `TestAssignTaskPumpCanceledNote` 先等异步回推通知簿排空再断言派发者上下文；
  `TestRestartCorruptStateNotOverwritten` 的磁盘快照复制容忍写盘期间消失的
  `*.tmp` 临时文件；`TestHubDispatchAttachments` 用门闩式 fake provider 阻止
  runLoop 抢先 drain inbox，消除断言与 goroutine 的竞态。

## [0.6.2] - 2026-12-20

### Fixed

- **软件更新检查不再把落后于当前版本的 Release 谎报成「已是最新版本」。**
  `checkForUpdate` 新增 `releaseBehind`（GitHub 最近正式发布 < 当前运行版本时为 true），
  设置页此时显示「没有比当前版本更新的发布」并说明最近发布版本/日期，不再把 v0.2.0
  挂在 v0.6.0 下面当「已是最新版本」。
- **修复 v0.5.0 以来 release 工作流的测试失败，恢复 GitHub Release 发布。**
  `session.TestCommitRecordGoldenBytes` 跟进媒体输出新增 `Cost.Media` 字段后的序列化
  字节（844 字节 / 新 sha256）；`media_probe_test` 的 `probeViaDispatch` 改为筛选
  `command_response`（PATH 置空验证 ffprobe 缺失时 `sandbox_status` 事件会先到）；
  Hub 单轮超时用例在高负载 CI 上重挂第二轮上限，避免误撞 500ms 窗口。

## [0.6.1] - 2026-12-20

### Removed

- **LibreOffice 办公组件（office kit）整条链路已移除。** 办公文档预览已改为渲染进程内
  直接解析（docx-preview / pptxviewjs / SheetJS / xlsx），不再依赖 LibreOffice：
  `internal/officekit`、`office_convert` / `office_render` 工具、`office_kit_status` 命令与
  `office-kit:status` IPC、设置页「办公组件」面板与预览横幅、`~/.go-code/office-kit`
  探测/预热、`sandbox.RunArgs` 以及只服务它的预览转换缓存（`desktop/bridge/conversion`、
  周期清扫器）全部删除。

## [0.6.0] - 2026-12-20

### Added

- **模型目录 2026-12 更新：DeepSeek V4.1 Flash 1214、MiniMax M4 系、Google Gemini 4 系、
  OpenAI GPT-6.1/6.2/6.3 系、Claude Fable 5.1/5.2。** 逐渠道按各自真实 id 与口径接入
  （`provider/providers.json` 单一事实源）：
  - DeepSeek V4.1 Flash 1214（官方 API 调用方式未变）：OpenRouter 新增
    `deepseek/deepseek-v4.1-flash-1214`；OpenCode Go 的 `deepseek-v4.1-flash` 即 1214 并补
    `deepseek-v4.1-flash-fast`；OpenDesign 新增 `deepseek-v4.1-flash-1214`；CommandCode 等
    自建网关的 `deepseek/deepseek-v4.1-flash` 走别名兜底（含分时价）。
  - MiniMax：官方 / Token Plan 补 `MiniMax-M4-Highspeed` 与转售的 `DeepSeek-Flash`
    （当前 1214，沿用 DeepSeek 峰值 ×2 分时价）；OpenCode Go / OpenRouter / OpenDesign 补 M4。
  - Google：新增 `google` 预设（Gemini API 的 OpenAI 兼容端点
    `https://generativelanguage.googleapis.com/v1beta/openai/`，协议 chat_completions）与
    Gemini 4 系（Carbon / Neon / Helium / Hydrogen；已弃用的 Argon 保留元数据供中继渠道别名
    解析但不进预设），并在 OpenCode / OpenRouter / GitHub Copilot / OpenDesign 同步。
  - OpenAI：官方 / Codex / Copilot / OpenRouter（含 `-pro`）/ OpenCode / OpenDesign 补
    GPT-6.1 Terra、GPT-6.2 Astra·Sol、GPT-6.3 Astra（1.05M 窗口 / 128K 输出 / 官方价）。
  - Anthropic：官方 / OpenRouter / GitHub Copilot / OpenDesign 预设补 Claude Fable 5.1 / 5.2
    与 Claude Opus 5.5（1M / 128K / $4·$20）；OpenCode 保留这些模型的注册表元数据（供
    `list_models` 解析），不进预设清单以免把默认模型从 deepseek-v4-flash 改掉。

## [0.5.1] - 2026-12-14

### Changed

- **`describeTool` 回执改为原样携带工具的 `parameters`（JSON Schema）。** 以前是自造的
  `params: [{name, optional?}]` 摘要：`type` / `required` / `enum` / `default` / 数组
  `items` / 嵌套对象全部丢失，模型只能猜参数形状（2026-12 报障：「不知道类型，不知道是否
  必填，不知道 Enum 有哪些」）。现在回执与 function_call 的 `parameters`、MCP `tools/list`
  的 `inputSchema` 同形 —— schema 里声明了什么就返回什么，不再二次投影；`optional` 字段
  随之删除（必填以 `required` 数组表达，无需反推）。
- **LLM 超时/重试简化为客户端类口径。** 去掉默认的激进首字闸（90s），只保留一个
  空闲预算（3min，从请求发出即计时，覆盖「还没有第一个事件」）；最多 3 次尝试（含首次），
  阶梯退避 1s/2s；连接/响应头仍由 HTTP 层 60s 兜底。**已经产出正文/思考/工具参数后不再
  自动重试** —— 重试会丢弃已生成内容、重发整份 prompt，改为把部分输出留给用户并说明
  原因。旧口径「首次 + 10 次重试、固定 1s」在事件日志里是 1210/1226 次 transport 重试
  都以 1s 间隔锤击，既慢又拿不到更快的结果。
- **MCP 服务器名不再允许 `__`，工具撞名可见。** 引擎名是 `mcp__<server>__<tool>` 的裸
  拼接；server 名含 `__` 时会与另一台服务器拼出同一个名字，后注册者静默覆盖前者
  （`a__b`+`c` 与 `a`+`b__c`）。新配置（`mcp_set` / `mcp_project_set`）直接拒绝，存量
  配置只告警（面板与日志的 `name_warning`）。即使存量撞名，`Manager.Tools` 也只保留先到
  者并把 `tool_conflicts` 交给 `mcp_list`，不再让某个工具无声消失。
- **`read_file` 默认窗口 200 → 500 行，并与 256 KB 连续内容预算结合。** 以前行数上限
  200、工具侧字节上限 256 KB，但引擎的模型路径闸门只有 20 KB 且是「头尾保留、中间
  打洞」——直接放大行数会让模型拿到首尾两段、续读位置对不上。现在：500 行是上限，
  256 KB 是**连续内容**预算（先到者生效），工具自己按整行截断并在表头给出真实的
  `start_line`；`read_file` 通过新增的 `ResponseLimitProvider` 把引擎侧上限抬到
  260 KB（只此一个工具，其他工具仍是 20 KB）；单行上限保持 64 KB。结果永远是连续
  的一段，不再出现中间洞。代价是一次 read_file 最多可能带回 ~64k tokens；这是
  2026-12 用户明确选择的权衡（宁可多读一点，也不要因为裁太多让模型多做工具调用）。
- **MCP 工具清单支持运行时刷新。** 以前 `tools/list` 只在连接时拉一次（`mcp_refresh`
  之外永远不更新），server 热更新工具后模型只能撞 `unknown tool`。现在订阅
  `notifications/tools/list_changed`，同一连接上重拉；不发通知的 server 由 60s TTL
  后台兜底；`mcp_reload force` 可显式刷新。更新只在 run 边界生效（正在跑的 run 用旧
  loop 快照），摘要（`tools_digest`）变了才重建。

### Fixed

- **会话 cost 不再「从 0 开始计费」：展示值改为逐笔回落。** 状态栏原来按**会话累计值**
  判定口径（累计实收 > 0 显示实收，否则显示清单价），于是配额端点跑出 $23 清单价之后，
  一笔本地折算的失败轮（$0.04184 实收）把整栏读数换成 $0.04 并卡在那里（2026-12-14 报障；
  实测会话 18,372 次调用里只有 1 笔实收非零）。现在展示值 = Σ 每笔「实收 > 0 ? 实收 :
  清单价」（`shown_cost_usd`，Go reducer 与前端 `store/cost.ts` 同一口径）：配额会话恒显示
  清单价、真扣费会话恒显示实收、中途切 Provider/模型只加不减，实收/清单价两个原始数仍
  各自独立记账并放 tooltip。失败轮的成本照旧记账（用户 2026-12-14：「失败轮如果有计费
  肯定要记录」），并补上此前漏记的清单价（失败轮与压缩轮），旧 record 缺字段时两侧同取
  `max(实收, 清单价)` 迁移，升级后不会跳变。
- **`run_in_background` 现在会在会话里生成一张可见的后台任务卡。** 以前它只是起进程并
  返回 pid/log —— 工具调用立即结束，永远不会被摘离，左栏树里什么都没有（2026-12 报障：
  「指定 run_in_background 后没有生成 task」）。根因不是 `task_id` 没生成（每次工具调用
  都有 `tooltask-*`），而是这条路径从不发任务事件。现在起进程成功即发
  `TaskPromoted(process:true)`，进程退出时发 `TaskEnd`；任务 id 复用本次调用的
  `tooltask-*`，任务行显示 `bash <命令摘要>`（不再是一排无法区分的「bash」），
  悬浮可看完整 id。进程任务没有可取消的执行 ctx，因此不画停止按钮（用结果里的
  `kill <pid>`），也不因工具调用返回就提前收敛成 completed。
- **远端 MCP 鉴权失败时，错误里终于带上服务端说的原因。** mcp-go 遇到 401 会丢掉响应
  体，只剩一句 `transport error: authorization required` —— 「没带请求头」和「token 已被
  撤销」在面板上看起来一模一样（2026-12 报障：「我已经设置了请求头，为何还是提示我」，
  实测带 token 时服务端回的是 `MCP token 已被撤销`）。现在远端传输（http / sse）会记录
  最近一次 4xx/5xx 的状态码与前 4 KiB 响应体，连接失败时追加一句证据：
  `（服务器返回 401：MCP token 已被撤销 · 本次已附带请求头 Authorization）`。
  只列请求头**名字**、绝不回显值；响应体消息压成单行并裁到 200 字。
- **codemode 的「未知工具」报错终于能一次改对。** 脚本直呼 MCP 工具的裸名
  （技能文档写 `v2_xxx`，表里实际注册的是 `mcp__<server>__v2_xxx`）时，沙箱只回一句
  「不在工具表里，去看描述」—— 而 MCP 工具默认 `deferred`，描述里**根本不会列**，等于
  让模型再猜两轮。现在错误会带出本次表里真实存在的近似全名、说明 `mcp__<server>__`
  前缀约定，并指向 `searchTools` / `describeTool`；`tools.read_file` 这类 `mode:"only"`
  的外侧工具则直接回「它声明在本会话，直接调它，别包进脚本」（名单随 init 下发，
  仍然不发帧 —— 沙箱工具表就是权威）。
- **Markdown 表格不再把行内代码从中间折断。** 单元格里的 chip 会在自身内部的空格处断行
  （`paramView{Name,` / `Optional}`），读起来像两个符号；表格单元格改为 `white-space:
  nowrap` 保护 chip、列宽留最小可读宽度（挤不下时由 `.md-table-wrap` 横滚），单元格改为
  顶对齐并给出行高/内边距。

## [0.5.0] - 2026-12-11

### Added

- **上下文洞察：工作区 Token 汇总，并改为随包内置插件。** 新增「工作区 Token 汇总」模块
  （总览页 KPI 之下 + 排行榜页第一张榜）：每个工作区的计费 Token、占比、花费（实收/清单价）、
  会话/调用、缓存命中与近 7 天走势；点一行按工作区筛选、再点同一行取消。汇总**不跟随**工作区
  筛选（它自己就是切换入口），模型筛选跟随；同名工作区逐级加长路径后缀消歧。插件源码从
  `templates/surface-insights/` 迁到 `desktop/vendor/builtin-surfaces/context-insights/`
  （v0.2.0），随应用打包到 `Resources/builtin-surfaces`，bridge 启动时
  `ensureBuiltinSurfaces()` 安装/升级到 `~/.go-code/surfaces/`：内容修订决定是否覆盖、升级保留
  用户的启用/停用开关、用户自己的同 id 插件与 `dev` 热加载一律不动、卸载写墓碑
  （同版本下次启动不复活，随包 `version` 变高或显式重装才装回）、旧 `templates/<id>` 路径的
  历史安装会被认领。
- **MiniMax Token Plan.** New `minimax-token-plan` provider preset (`https://api.minimax.cn/anthropic`,
  `MINIMAX_API_KEY` via `env_keys`) with MiniMax-M4 / M3.1-Flash / M3 metadata: 1M context, real
  output caps, effort levels (`low`…`max`) through `output_config.effort`, automatic prefix caching
  (no `cache_control` markers), and the Token Plan quota endpoint (`/v1/token_plan/remains`) shown as
  5h + weekly windows.
- **Linux sandbox backend (bubblewrap).** `sandbox.New` now dispatches to Seatbelt on macOS and
  bubblewrap on Linux, so project sessions, Hub agents, plugin projects and read-only conversions
  get a real filesystem boundary on Linux too (sensitive-path masking, workspace-only writes,
  managed carve-outs, read-only preview roots, release gate). Install `bubblewrap`; without it the
  session degrades to process isolation and reports a `sandbox_status` event.
- Built-in tool hints are platform-aware (GNU/Linux vs BSD/macOS userland); node/python discovery
  and install hints cover Linux paths; the terminal resolves the login shell via `getent` /
  `/etc/passwd` and uses Linux PATH/locale defaults.

- **Hooks runtime v2.** Timeouts align with Claude Code (600s for command hooks, 30s for
  `UserPromptSubmit`, hard cap 3600s) with per-rule overrides; `async` is allowed on context events
  only and can opt into `deliver: "context"`; async results are queued back into the conversation as
  system reminders (next LLM round, or next turn when idle) and never wake the session; config
  changes apply on the **next dispatch** without rebuilding the dispatcher. New `hook_run_start` /
  `hook_run_end` / `hook_result` events feed the live "running automation" label, tool-row `hook
  +85ms` chips, `WorkFold` hook totals, and the settings page's p50/p95 stats via `hooks_runs`.
  `SessionStart` / `UserPromptSubmit` run before the first LLM call, so a head-only Working panel
  now reports them instead of leaving the message looking stuck; it is backed by `activeHook` and
  is cleared on `agent_end` / `session_run_error` / `session_closed` even if a `hook_run_end` is
  lost. Hook attribution is **main agent only**: events carrying `agent_task_id` are ignored by the
  UI and the bridge reducer.
- **Hook events v3.** Five more Claude-style events with native signals: `PostToolUseFailure`
  (inject a fix hint into the failed tool result), `StopFailure` (run failed on an API/model error;
  abort does not fire), `SessionEnd` (session shutdown; 1.5s default budget, 60s per-rule cap),
  `PostCompact` (after successful compaction) and `Notification` (approval / question prompts;
  forced async so it never blocks the event path).
- **Hook events v4.** Six more events: `PermissionRequest` (allow/deny a call that would otherwise
  prompt a human, or `ask` to fall through), `PermissionDenied` (observe hook / mode / user denials),
  `TaskCreated` / `TaskCompleted` (background SubAgent tasks only — not TODO items; created can be
  cancelled, completed can be rejected so the task ends `failed`), `UserPromptExpansion` (block a
  command before it expands) and `FileChanged` (literal workspace file names, forced async).
  `PermissionRequest` runs only where approval would actually be requested: `auto` / `all-pass`
  never run it, hard blocks are never widened, and `MandatoryApproval` still bypasses every hook.
  `events.Approver` gained optional, additive protocols (`DecidedApprover`,
  `ApprovalDeniedError`); existing approvers and approval events are unchanged. Hook payloads now
  include Claude-compatible `tool_use_id`; `Stop` now includes `last_assistant_message`.
- **Python / Node hook commands and per-rule `binDir`.** Hook `command` already runs through
  `/bin/sh -c`, so `python3 .go-code/hooks/check.py` and `node .go-code/hooks/check.mjs` work as
  ordinary commands. A handler can now set `binDir` (absolute, `~/`, or project-relative) to
  **prepend** that directory to the child `PATH`, so a venv/custom interpreter resolves first
  without losing the global PATH for `git`/`gofmt`/system tools. Empty `binDir` keeps the old
  global-PATH behaviour.

### Changed

- **`PostToolUse` now fires only after a successful tool call.** Failures go to the new
  `PostToolUseFailure` event (Claude-compatible split); configs that used `PostToolUse` for
  failure notifications should move to the new event. Failure injection appends context to the
  result; it cannot replace the result.
- **Hooks `timeout` is always seconds.** The old `>=1000 → milliseconds` heuristic is gone. Configs
  written with millisecond values are warned about at load and rejected by `hooks_set` above 3600.
- **Bash exit codes no longer mark the tool call as failed.** `is_error` now means the tool
  invocation itself failed (timeout, cancellation, tool-level error); a command's exit code — and a
  failing stage inside a pipeline (`go test … | tail`) — is reported as a result through
  `ExecStatus` (`ok` / `command_failed` / `benign_nonzero`) plus the inline `[exit: …]` notice.
  Rationale: `git merge` conflicts, `go build` failures and `grep` no-match are command results,
  not a broken tool; marking them failed made the model retry and painted normal calls red in the
  UI. Script tools (codemode) keep the old semantics: a non-zero script exit is still a failed call.
- **Computer Use reports `unsupported` on non-macOS platforms** instead of an install error: the
  plugin card offers no install/retry/enable, and `computer_screenshot` is never registered.
- **CodeMode exposure is now strictly disjoint.** A tool is either declared in the model tool
  table or reachable from a CodeMode script, never both: every engine (project, Hub, plugin virtual
  project) registers `mode:"only"`, and the legacy `mode:"on"` is parsed but downgraded to `only`
  with a warning. Plugin tools now default to `exposure:"codemode"` (explicit `"direct"` still
  opts in); MCP tools keep `deferred` while CodeMode is enabled. The default outer list is now
  18 built-ins; `computer_screenshot` was removed (user-confirmed unused).

### Added

- **`agent.context_budget_tokens` 上下文软上限。** 模型窗口 1M 不等于每轮都该发 1M：
  长 agent 任务会在 200k+ 停留，而订阅套餐按输入 token 计额度（缓存读也计数）。
  `windowForIn` 取 `min(模型窗口, budget)`，压缩触发线随之下降。**只认用户显式配置**：
  不写 = 模型真实窗口（1M 模型就是 1M），没有任何按 Provider 的内置默认值 ——
  否则 UI 里的「1.0M」与状态栏分母（128k）对不上，看起来就是能力被偷偷砍了。

### Fixed

- **随包源目录搬家不再把插件留在墓碑上。** `~/.go-code/surfaces/<id>` 是悬空 dev 软链
  （源曾经是我们自己的 `templates/<id>`、现在已不存在）时，启动同步会把它替换成随包拷贝；
  「index 有记录但目录被删/软链悬空」也不再被相同 hash 短路成 `already_installed` ——
  右栏那个「插件缺失或没有加载」的标签现在能自愈。
- **Hook commands now run with the project directory as cwd.** They previously inherited the bridge
  process's working directory, so relative paths in a hook (`gofmt ./...`, `cat .env`) could read or
  write the wrong tree. `GOCODE_PROJECT_DIR` is still exported with the same value; a missing project
  directory falls back to the host cwd instead of failing every hook.
- **工具 schema 不再随 cwd 变化（前缀缓存），并整体精简 47%。** bash / read_file /
  write_file / edit_file / grep / glob 的描述曾拼「Working directory: <当前目录>」，
  模型每次 `cd` 都会改变 tools 字节；tools 是缓存前缀第一段，实测一次 cd 就把
  cache_read 从 ~140k 打到 9.8k。现在描述是静态字节，cwd 由 bash 结果的
  `Working directory is now <dir>` 回执承载（尾部追加，缓存友好）。
  同时按爬山法把 20 个内置工具的 schema 从 33,850 字符（~8.5k tokens）压到
  17,803 字符（~4.5k tokens）：描述 20,783→8,802、参数 13,067→9,001，单条描述
  上限 1,200 字符（codemode 的目录描述豁免）。工具表按 Run 冻结（运行期注册的插件
  工具下一轮 Run 才可见），`TestToolSchemasStableAcrossCwdChange` /
  `TestToolSchemaMetrics` / `TestMessagePrefixReuse` / `TestToolInputSchemaByteStable`
  钉住字节稳定与体积预算。
- **Anthropic 协议按原始块顺序回放 thinking（interleaved thinking）。** MiniMax M4/M3.1
  官方要求把 `response.content`（thinking/text/tool_use）原样回传；此前只存扁平的
  Reasoning+Content+ToolCalls，丢失块顺序与逐块 signature。现在 stream 解析保存
  `AssistantBlocks`，同模型、全签名时按原顺序回放（缺签名则回退旧路径，避免 400）。

### Removed

- **滚动工具结果瘦身（`WithToolResultSlim` / `WithSlimText` / `WithImageSlim`）整体删除。**
  占位替换、旧图淘汰、read 折叠、重复调用去重、E 段工具对合并都会改写历史消息，从改写点起
  前缀缓存全部失效；滚动阈值（20 轮 / 4 张图）下几乎每轮都有新结果跨线。真实 1M 窗口
  MiniMax-M4 会话在 ~140k（14%）时命中率从 99% 掉到 7–28%，会话平均 70%。上下文预算现在只由
  压缩（`compress_threshold`，默认 80%）治理；单条工具结果仍在执行层按 20KB 截断——发生在
  入上下文之前，不碰历史，缓存友好。

### Fixed

- **Pipeline failure notices name the real failing command — per statement.** `git merge … |
  tail` used to report `stage 1 (git)` (ambiguous when a compound command runs several `git`
  pipelines) and `overall exit 0` without saying where the 0 came from; and `a | b; c | d` only
  ever reported the last statement, because `PIPESTATUS` is a single global value. The notice now
  carries the subcommand (`git merge`), the stage that produced the overall exit (`tail`), and a
  `statement N:` prefix. **Multi-statement commands are captured per statement**: the wrapper
  inserts a one-line capture after each top-level statement and restores `$?` with
  `(exit "$ec")`, so `false; echo $?` still prints `1`. The one trade-off: `${PIPESTATUS[@]}`
  read by the user's own script is overwritten by that capture. Commands containing compound
  constructs (`if`/`for`/`case`/functions, heredocs, `$(…)`, `#` comments, line continuations,
  `set -e`/`-x`, user traps) fall back to the single-capture path and are never rewritten. When
  attribution is genuinely ambiguous — the last pipeline sits behind an `&&`/`||` chain whose
  preceding segment is a pipeline with the same stage count — the notice omits the program name
  (`stage name omitted … may be the source`) instead of blaming a command that may never have run.
- `outputBuffer`'s tail window no longer reallocates on small pipe writes (8 MB of command output
  on Linux allocated ~1.9 MB before, ~150 KB now).

## [0.4.0] - 2026-11-28

### Changed

- **`codemode.mode` now defaults to `"only"`.** Turning the codemode switch on no longer
  leaves every direct tool in the model's tool table (the reported symptom: codemode
  enabled, yet the model still called `artifact_edit` directly). `"on"` remains available
  as an explicit opt-out. The whole artifact family — `artifact_*`, `source_*`,
  `designsystem_get`, `preview_locate`, `preview_inspect`, `preview_screenshot`,
  `board_apply`, `board_propose` — is script-only; scripts can still attach screenshots
  with `image(path)`.

### Fixed

- **Artifact preview tabs follow the published version.** A publish refreshes every
  *follow-latest* `artifact:<id>` tab in place (re-mints the version-signed preview URL,
  without expanding the panel or stealing the active tab). Pinned `artifact:<id>@vN` tabs
  keep their banner — the version the user pinned is never swapped out from under them.
- **Board/whiteboard publishes are no longer dropped while a save is in flight.** A publish
  that arrived during `saving` used to return early and never reload, leaving the canvas on
  the old version until the user clicked reload. It is now queued and applied when the save
  settles.
- **Board/whiteboard covers are rendered from the document, not from the JSON file.**
  Capturing `board.json` produced a Chromium JSON-viewer screenshot (white page with a
  "Pretty-print" toolbar) — the reported "board has no cover". Covers now render a 640×400
  schematic of the board's nodes (frames + labels) in the same offscreen window.

### Added

- **`/mcp:<server>` — the composer's `/` menu can name an MCP server for the turn.** The menu
  gains a third group (enabled MCP servers, with tool count and connection state; `/git` finds
  `/mcp:github` via the bare server name). Picking a row inserts `/mcp:<server> ` and the bridge
  appends a one-line reference to the conversation — server name, the `mcp__<server>__<tool>`
  naming, a `searchTools(namespace)` hint when codemode is on, and the live state when the server
  is degraded — **without touching the tool table**, so the provider prefix cache stays intact and
  deferred tools stay callable by name. The transcript shows an `MCP(<server>)` row plus a badge on
  the prompt; an unknown or disabled server falls back to plain text instead of being swallowed.
- **codemode `mode: "only"`.** `settings.json` now accepts `codemode.mode: "only"`: only
  the tools named in `codemode.outer_tools` (default: the 20 file/command, `run_python`,
  `ask_user`/`todo_*`/`load_skill`, subagent-family, desktop-screenshot and `git_worktree`
  tools). The whole artifact family — `artifact_*`, `source_*`, `designsystem_get`,
  `preview_locate`, `preview_inspect`, `preview_screenshot`, `board_apply`, `board_propose`
  — stays inside codemode: the surface was too large to keep exposing directly (scripts can
  still attach screenshots with `image(path)`).
  stay declared to the model; everything else is reachable only from a script. The outer
  tools are the mirror image — unreachable from scripts (not listed, not searchable via
  `searchTools`/`describeTool`), so the same schema is never injected twice. Scoped to
  project sessions: Hub agents and plugin virtual projects keep `"on"` (their tool surface
  is owned by `AgentProfile.tools` / the plugin denylist, and some names mean different
  things there). Toggling it rebuilds live sessions through the existing
  `reload_settings` path.
- The Electron settings write-side allowlist now accepts `codemode.mode: "only"` and
  `codemode.outer_tools`. Without that, hand-writing either field made every later
  settings toggle fail to persist — and a failed write never emitted `reload_settings`, so
  the switch appeared to do nothing.

## [0.3.0] - 2026-11-26

### Added

- **Canvas sessions — one artifact/board = one session.** The canvas Ask no longer
  borrows whatever project chat is selected: an `artifactId → session` binding
  (`~/.go-code/canvas_sessions.json`, bridge command `canvas_session`) creates or reuses a
  dedicated, fully-featured session (global settings, tools, skills, MCP) without taking
  over window focus, survives restarts and project switches, and self-heals when the
  session or workspace is gone. The rail marks those sessions and lists them after the
  ordinary ones.
- **Left rail: plugin and artifact sessions became collapsible drawers.** Both groups sit
  above the workspace tree, start collapsed, scroll inside themselves and open one at a
  time (accordion), so the workspace tree keeps a hard floor instead of being squeezed out
  as new object types arrive. Collapse state and "show more" now persist across reloads.
- **Office previews render in the app** — docx/docm (docx-preview), pptx/pptm
  (pptxviewjs) and xlsx/xlsm/xls (SheetJS) are parsed in the renderer from bytes read by
  the new `fs:read-binary` IPC (32 MiB cap, office-extension allowlist, same path policy
  as `fs:read-image`). No managed Python or LibreOffice kit is needed for the right panel.
  Legacy `.doc`/`.ppt` say why they cannot be rendered and offer "open in the full
  application"; failures show the reason with retry. Opening an office file from the file
  tree now creates a `file{mode:'preview'}` tab instead of a converted HTML web tab, and
  the panel refresh button re-reads the bytes.
- **Syntax highlighting while editing** — the embedded editor keeps its controlled
  textarea, but a shiki layer underneath now highlights code with the light/dark code
  theme chosen in Appearance. Font metrics and padding are shared with the textarea,
  scrolling is synced both ways, and IME composition temporarily hides the highlight layer
  so composition text stays visible. Language detection covers common code, config and
  script files (including filename-based cases like `Dockerfile`, `Makefile`, `.env`) and
  loads shiki grammars on demand.
- **CreateMode hot reload** — `surface_install` now defaults to `dev: true`: the installed
  id is a symlink to the source folder and the bridge watches the files the panel loads
  (`panel.js`, `surface.json`, `icon.svg`, imported js/css/images). Saving a file updates
  the content revision and pushes `surfaces_changed`; the panel reloads in ~250 ms with no
  reinstall, restart or re-approval. Pass `dev: false` for a frozen copy.
- **Right panel rail plugin entries** — installed plugins show their own `icon.svg` in the
  collapsed right rail, each with a `⌥⌘1..9` shortcut (also listed in the ＋ menu and on the
  `aria-keyshortcuts` attribute). Clicking one opens that entry in a tab.
- **Right panel maximize** — the panel can cover the session area (left sidebar stays),
  keeping the whole tab strip and every open page; restore with the corner button or `Esc`,
  or close it back to the session.
- **File tab refresh** — the right-panel tab context menu now has 刷新 / Refresh for file
  tabs: it re-reads the file from disk (the content cache is keyed by path and never polls,
  so an agent or external editor changing a file left the panel on the copy it opened).
  Edit tabs reload their document instead, and refuse (with a toast) while they hold
  unsaved changes. Web tabs keep the existing page reload on the same item. The file panel
  header carries the same action as a ↻ button (next to 最终文件 / the preview meta row).

### Changed

- **One office preview path** — artifact cards, background auto-open and the file-panel
  binary entry now open the same `file{mode:'preview'}` renderers as the file tree. The
  legacy `previewOfficeFile` store action, its `watchXlsx/watchDocx/watchPptx`
  transport/IPC, the `officeBusy` button state, the `conversion` preview dependency and
  the conversion-only i18n keys are removed. The Go bridge `xlsx_preview` /
  `docx_preview` / `pptx_preview` commands and their `tools/builtin` HTML converters +
  worker pool are gone too; the preview cache is now a cache-only store shared by the
  LibreOffice kit tools.
- **Code surfaces use the theme surface** — the right-panel editor, final-file preview,
  terminal tail and HTML source view now use `--code-block-bg` (`--paper-3`) instead of
  the inline-code tint `--code-bg`. Under the runtime skin the latter is a translucent
  orange wash; spread over a large area it read as a brown block in light mode and a
  near-black block in dark mode.
- **TODO moved above the session** — the todo list is no longer pinned at the top of the
  right panel; it renders just above the conversation and still follows the focused
  sub-agent (a sub-agent never falls back to the parent's list). The rail todo badge moved
  with it.
- **Right panel width** — the 平分 / 居中 / 右重 preset buttons are gone. Opening the panel
  is always 右重 (64%); dragging still yields a custom ratio. Legacy `even`/`center` layouts
  migrate to 右重, user-dragged custom ratios are preserved.
- **`hash` is a content revision** — the index hash now covers every file a plugin install
  copies (or, for dev installs, the tracked js/css/json/svg/image files) instead of only the
  entry file.

### Fixed

- **Canvas Ask landed in the wrong session and changed nothing.** The board prompt was
  written into the selected project chat; the agent's element-level edits pointed at
  `artifact_design_apply`, a tool that does not exist (the real entry is `artifact_edit`);
  and a publish aimed at a pinned node only dropped its cover, so the canvas looked
  untouched. Ask now runs in the canvas session, pinned nodes are rebased when the publish
  comes from that Ask (G4 still protects every other publish), and proposals live in the
  board store so closing the input panel no longer hides the result.
- **Board Ask prompts were bloated and repetitive** — the board id was repeated on every
  selection line, artifact capability was stated three times, and the rules section
  restated the constraints. The prompt is now compact, with regression tests pinning a size
  budget and "constants appear once".
- **「本轮产出」把别人的落盘算成自己的** — the artifact card is now attributed by
  session and AgentRun. Tool diffs are only accepted for the run that produced them
  (child-run events flow through the parent handler), and snapshot-detected writes are
  only absorbed when their mtime falls inside one of this run's write-tool windows, the
  path was not claimed by another session/run, and (for bash / run_python) it lies under
  the command's actual working directory or is named in its arguments. A read-only turn
  therefore produces no artifacts even while other sessions (or the user's own git
  commands) change the workspace, and a turn with several runs shows one card per
  AgentRun instead of merging the earlier run's files into the later run's card.
- **Desktop syntax highlighting never ran on Electron 33** — shiki's inlined Oniguruma
  wasm entry calls `Response.prototype.bytes()` at module top level; Electron 33
  (Chromium 130) does not implement it, so `import('shiki')` rejected and every code
  surface silently fell back to uncoloured text. A `Response.bytes` polyfill is installed
  before the import, with a unit test that deletes the method and re-checks the fallback.
- **Right-panel editor turned black/brown** — regression where large code surfaces
  inherited the inline-code token; guarded by `test:code-surface` and
  `e2e:editor-highlight`.
- **Blank code panel in the right sidebar** — a file preview could show its path and line
  count with an entirely empty body (no text, no message). Two chained causes: the shiki
  highlighter cached a *failed* initialisation forever (one chunk-load error left every code
  surface blank for the rest of the session), and the text renderer treated the resulting
  empty string as "upstream already highlighted it", so it neither used it nor computed its
  own. Failed initialisation is no longer cached, and highlighting now degrades to readable
  plain text (escaped, line-per-line) instead of an empty box.
- Plugin icons stored as a relative path (`icon.svg`) render as an image in the left
  sidebar instead of the literal text `icon.svg`; emoji icons keep rendering as text and a
  broken asset falls back to the kind icon.
- Reinstalling after editing only `surface.json` or `icon.svg` no longer returns
  `already_installed` with the old bytes.
- Walking a plugin directory given through a symlink now works (`filepath.WalkDir` does not
  follow a symlink root), which was also why dev hash/links initially looked empty.
- Right-panel terminal keeps its shell alive across panel unmounts (switching session or
  tab). A WebSocket disconnect only detaches the subscriber now, so a long-running command
  is no longer killed by SIGHUP and switching back reattaches to the same shell.
- Reattaching a terminal replays the last 256 KiB of output (`hello → reset → (gap)? →
  history → live`), so the pane leaves its 「恢复中…」 overlay instead of staying stuck when
  the shell is idle; an empty replay also settles to live after 800 ms. PTYs are reclaimed
  when the tab, its session, or its workspace is deleted.

## [0.2.0] - 2026-11-15

### Added

- **CreateMode skill** — the desktop client now ships a bundled `create-mode` skill
  (`desktop/vendor/create-mode-skills/create-mode`) that teaches a model to combine
  the host's exposed panel, agent, command, event, tool and entry capabilities into
  custom extensions. It is packaged via Electron `extraResources` and synced to
  `~/.agents/skills/create-mode` at bridge startup.
- **Read-only plugin session state** — panel plugins can call `agent.snapshot` and
  subscribe to `agent.state` to observe their own session (status, sequence and
  bounded error text; never message content), including runs started by the user
  from the host session list.
- **Plugin tool bridge** — `surface.json` can declare model-callable tools;
  `tool.call` / `tool.result` round-trips, approvals, `requires_panel` gating and
  real-Electron coverage are in place.
- Multi-entry panels (`entries`) and the `composer.quote` / host UI commands are
  available to installed surface plugins.
- A visible **Settings → Surfaces → AI panel creation** switch enables the surface
  tool set (default off for schema cost and fail-closed behavior).

### Changed

- Renamed the previous `hai-surface-dev` skill to **`create-mode`** and rewrote its
  L1 description around custom development: panels, dashboards, viewers, tools and
  workflows built by combining exposed APIs, rather than “make a right-side panel”.
- Moved the skill source into `desktop/vendor/` so it is part of the packaged app,
  not a repository-only document; the bridge syncs it with the same version-aware
  mechanism used by the office and visual skill bundles.
- Updated user-facing settings copy, README and development docs for CreateMode.

### Fixed

- The desktop client no longer reports **“bridge 未运行”** while the bridge is still
  starting. The startup gate now covers the whole not-yet-ready window — including a
  first launch, where the bridge has not been started yet because no workspace has been
  picked: such commands are queued and replayed once the bridge comes up instead of
  failing and pinning a red “bridge 未运行” on the boot screen. A bridge that really
  dies still surfaces the error banner and the restart action.
- Surface Electron E2E now fails fast when the host plugin index is empty, and
  rebuilds stale `dist` / unsets inherited `VITE_DEV_SERVER_URL` before launch,
  instead of silently timing out.
- `agent.state` is isolated from `agent.run` event sequence/run-id namespaces and
  is only emitted when no plugin-initiated run owns the stream.
- Browser/Electron probes clean up their temporary processes and data roots.
- Stopping a group conversation no longer leaves a wake resurrected by an in-flight
  busy-retry: the delivery ledger and the queue now stay in sync, so the stopped view
  reports `queue_len: 0` deterministically.

### Security

- No API keys, `.env` files, key stores or credential material are tracked; the
  repository only contains synthetic redaction fixtures for secret-handling tests.

## [0.1.5] - 2026-10-22

### Added

- OpenDesign aggregator provider (23rd preset) and 11 additional model entries.

### Fixed

- Provider compatibility hardening: output-limit field selection by endpoint
  fingerprint, `finish_reason` normalization, usage alias normalization, upstream
  `Retry-After` / `x-should-retry` handling, and tool-call delta merging by both
  index and id.

Earlier releases are available on the [GitHub releases page](https://github.com/seven7628/hai-harness/releases).

[0.8.1]: https://github.com/seven7628/hai-harness/compare/v0.8.0...v0.8.1
[0.8.0]: https://github.com/seven7628/hai-harness/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/seven7628/hai-harness/compare/v0.6.13...v0.7.0
[0.6.13]: https://github.com/seven7628/hai-harness/compare/v0.6.12...v0.6.13
[0.6.12]: https://github.com/seven7628/hai-harness/compare/v0.6.11...v0.6.12
[0.6.11]: https://github.com/seven7628/hai-harness/compare/v0.6.10...v0.6.11
[0.6.10]: https://github.com/seven7628/hai-harness/compare/v0.6.9...v0.6.10
[0.6.9]: https://github.com/seven7628/hai-harness/compare/v0.6.8...v0.6.9
[0.6.8]: https://github.com/seven7628/hai-harness/compare/v0.6.7...v0.6.8
[0.6.7]: https://github.com/seven7628/hai-harness/compare/v0.6.6...v0.6.7
[0.6.6]: https://github.com/seven7628/hai-harness/compare/v0.6.5...v0.6.6
[0.6.5]: https://github.com/seven7628/hai-harness/compare/v0.6.4...v0.6.5
[0.6.4]: https://github.com/seven7628/hai-harness/compare/v0.6.3...v0.6.4
[0.6.3]: https://github.com/seven7628/hai-harness/compare/v0.6.2...v0.6.3
[0.6.2]: https://github.com/seven7628/hai-harness/compare/v0.6.1...v0.6.2
[0.6.1]: https://github.com/seven7628/hai-harness/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/seven7628/hai-harness/compare/v0.5.1...v0.6.0
[0.5.1]: https://github.com/seven7628/hai-harness/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/seven7628/hai-harness/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/seven7628/hai-harness/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/seven7628/hai-harness/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/seven7628/hai-harness/compare/v0.1.5...v0.2.0
[0.1.5]: https://github.com/seven7628/hai-harness/releases/tag/v0.1.5
