// command_registry.go —— 命令类型化基础设施（V2 P2-PROTOCOL-03/04 增量落地）。
//
// 目标：消除「Type + map[string]any」裸字符串漂移的第一层——命令名常量表 +
// payload 类型化访问。命令名与前端共用同一字面量（bridge 是协议权威），
// 拼写错误在编译期暴露（引用常量而非字符串字面量）。
//
// 迁移策略（增量）：新命令一律用常量；存量命令按批次迁移（provider/会话路由优先）。
// 完整 schema/codegen（Go↔TS 单一协议源）为 Phase 3 目标，见 docs/CODEBASE_REVIEW_V2.md。
package main

// Command 命令名常量（bridge 协议权威；前端 transport 命令字面量应与此一致）。
// 命名：小写下划线，与 dispatch switch 的 case 字面量一一对应。
type Command string

const (
	// —— 会话与运行 ——
	CmdNewSession    Command = "new_session"
	CmdList          Command = "list"
	CmdAsk           Command = "ask"
	CmdAskBatch      Command = "ask_batch"
	CmdInterrupt     Command = "interrupt"
	CmdInterruptTask Command = "interrupt_task"
	// CmdAgentHistory 子智能体完整历史分页（agent 卡片展开时按需拉取）。
	//
	// 背景：agent 卡片的 items 不再整份进 checkpoint（那曾占 record 体积 98%，
	// 让每次提交要序列化近百 MB）。checkpoint 只留最近一屏，更早的从这里按页取。
	CmdAgentHistory Command = "agent_history"
	// CmdAgentSend 用户直接对某个子智能体说话（子会话视图的输入框）。
	//
	// 与模型调用的 agent_send 工具**同一条通道**（Registry.Send → Task.inbox）：
	// 子智能体是独立上下文，「我想让它改一下」和模型再派它一次不是一件事。
	// 运行中直接投；已结束则自动原地续跑（agent_resume 同链路）再投，未知任务报错。
	CmdAgentSend Command = "agent_send"
	// CmdBlocksPage 主对话历史分页（「加载更早」）。
	//
	// 与 agent_history 同构，但取自**进程内 reducer** 而不是子 agent journal：
	// 打开会话时 bridge 可用 blocks_limit 只回最近一屏（见 main.go new_session），
	// 更早的从这里按 id 游标向前取。游标用 block id 而非 offset —— id 单调唯一，
	// 新块追加不会让用户正在看的内容跳位。
	CmdBlocksPage    Command = "blocks_page"
	CmdApprove       Command = "approve"
	CmdCompact       Command = "compact"
	CmdDeleteSession Command = "delete_session"
	CmdSessionPin    Command = "session_pin"

	// —— 会话配置热切换 ——
	CmdSwitchMode     Command = "switch_mode"
	CmdSwitchEffort   Command = "switch_effort"
	CmdSwitchPersona  Command = "switch_persona"
	CmdSwitchModel    Command = "switch_model"
	CmdSetProvider    Command = "set_provider"
	CmdReloadSettings Command = "reload_settings"
	// CmdSetUILang 界面语言热通知（settings.lang 变化 → 仅刷新 Hub mesh 文案语言，不重建 loop）。
	CmdSetUILang Command = "set_ui_lang"
	// CmdMeshStatus 查询 Session Mesh 状态（本机身份 + 可连接地址 + 已连节点 + TLS），
	// 供设置页「别人怎么连我」展示与排障。
	CmdMeshStatus Command = "mesh_status"
	// CmdMeshPing 主动 ping 一个已连/出站节点（连接检测；设置页「检测连接」按钮）。
	CmdMeshPing Command = "mesh_ping"

	// —— 右栏终端（PTY 控制面；docs/TERMINAL_BRIDGE_SPEC.md §1.4） ——
	// 数据面不走 NDJSON，而是 pty_ticket 返回的一次性 ticket + /pty WebSocket
	// （见 pty.go）。三条命令只负责「建/取票/关」，字节流全在 WS 上。
	CmdPtyCreate Command = "pty_create"
	CmdPtyTicket Command = "pty_ticket"
	CmdPtyClose  Command = "pty_close"

	// —— Agent Hub（P1：智能体 CRUD） ——
	// 命令面按 docs/AGENT_HUB_TECH_PLAN.md §7.1.2 命名；hub_* 一律由 dispatchHub 分派。
	CmdHubAgentCreate  Command = "hub_agent_create"
	CmdHubAgentUpdate  Command = "hub_agent_update"
	CmdHubAgentGet     Command = "hub_agent_get"
	CmdHubAgentList    Command = "hub_agent_list"
	CmdHubAgentDelete  Command = "hub_agent_delete"
	CmdHubAgentRestore Command = "hub_agent_restore" // 从回收站恢复（§5.2 软删可恢复）
	// —— Agent Hub（P1：人格版本 / 回滚 / 提示词预览） ——
	CmdHubAgentVersions Command = "hub_agent_versions"       // 历史版本清单
	CmdHubAgentRollback Command = "hub_agent_rollback"       // 回滚到某一版（新版本落地，不丢当前）
	CmdHubPromptPreview Command = "hub_agent_prompt_preview" // 系统提示词分层预览
	// —— Agent Hub（P1：记忆面板） ——
	CmdHubAgentMemory      Command = "hub_agent_memory"       // 列表 / 读一个文件
	CmdHubAgentMemoryWrite Command = "hub_agent_memory_write" // 写（写前备份）
	// —— Agent Hub（P1：DM 会话） ——
	CmdHubOpen    Command = "hub_open"
	CmdHubSend    Command = "hub_send"
	CmdHubHistory Command = "hub_history"
	// CmdHubMarkRead 推进已读游标（左栏未读点，§7.1.1）：group_id → 群级游标；
	// agent_id → DM 游标。两个只给一个。
	CmdHubMarkRead Command = "hub_mark_read"
	// —— Agent Hub（P2：任务板 + Needs you） ——
	CmdHubTaskList   Command = "hub_task_list"
	CmdHubTaskGet    Command = "hub_task_get"
	CmdHubTaskCancel Command = "hub_task_cancel"
	CmdHubTaskRetry  Command = "hub_task_retry"
	// CmdHubTaskArtifactPreview 任务卡产物的人类只读预览（task_id + path 白名单寻址）。
	// 只给本地桌面 UI；不要加进 mobile_server 白名单。
	CmdHubTaskArtifactPreview Command = "hub_task_artifact_preview"
	CmdHubNeedList            Command = "hub_need_list"
	CmdHubNeedResolve         Command = "hub_need_resolve"
	CmdHubClear               Command = "hub_clear" // 清空 DM 上下文（保留 system，§6.4）
	// —— Agent Hub（P3a：群组基础） ——
	CmdHubGroupList         Command = "hub_group_list"
	CmdHubGroupGet          Command = "hub_group_get"
	CmdHubGroupCreate       Command = "hub_group_create"
	CmdHubGroupUpdate       Command = "hub_group_update"
	CmdHubGroupDelete       Command = "hub_group_delete"
	CmdHubGroupMemberAdd    Command = "hub_group_member_add"
	CmdHubGroupMemberRemove Command = "hub_group_member_remove"
	// CmdHubGroupEdit 群组编辑的原子命令（P7-01/I3）：name/mode/owner 字段级 patch 与
	// add_members/remove_members 在**一次** LoadGroup → 全量校验 → SaveGroup 里完成。
	// 旧命令（update/member_add/member_remove）保留给其他路径与旧客户端。
	CmdHubGroupEdit     Command = "hub_group_edit"
	CmdHubGroupHistory  Command = "hub_group_history"
	CmdHubGroupActivity Command = "hub_group_activity"
	CmdHubGroupSend     Command = "hub_group_send"
	// CmdHubGroupAssign 人从群 UI 把一条可追踪任务派给成员（P3b-07a，§6.7.9）：
	// 与智能体 assign_task 同一条路径，但 Origin=human、指派消息 Sender=human。
	CmdHubGroupAssign Command = "hub_group_assign"
	// CmdHubConversationStop 人类「停止自动对话」：中断当前群 run + 清队列 + stopped（§6.5.6 规则 6）。
	CmdHubConversationStop Command = "hub_conversation_stop"
	// CmdHubConversationReset 人类「重置本群限制」（P6-04 ④）：立即清零 pair/深度/指纹
	// 并解除 waiting_human，不自动唤醒任何人。
	CmdHubConversationReset Command = "hub_conversation_reset"
	CmdHubArtifactGet       Command = "hub_artifact_get"
	// CmdHubSearch 人类全历史搜索（群 + DM，P4-04b-1）。**人类命令**：智能体侧没有
	// 对应工具（agent 只能 group_history(query) 搜自己参与的群），所以命令面就是边界。
	CmdHubSearch Command = "hub_search"

	// —— Provider 管理 ——
	CmdListModels          Command = "list_models"
	CmdTestConnection      Command = "test_connection"
	CmdListProviderPresets Command = "list_provider_presets"
	// CmdProviderBilling 查余额 / 配额窗口（Provider 设置页的计量区）。
	// 数据面见 provider/billing；payload {provider?, refresh?}；结果以 Snapshot 返回，
	// 单家失败以 error_code 落在各自快照上（命令本身 ok=true）。
	CmdProviderBilling Command = "provider_billing"

	// —— OAuth ——
	CmdOAuthLogin        Command = "oauth_login"
	CmdOAuthLogout       Command = "oauth_logout"
	CmdOAuthStatus       Command = "oauth_status"
	CmdOAuthPromptAnswer Command = "oauth_prompt_answer"

	// —— 工具/技能/MCP/插件 ——
	CmdFilePreview Command = "file_preview"
	// —— 内嵌编辑器读写通道（实现见 file_edit.go；docs/creator-mode-v0.1/03-code-plan.md §2.7）——
	//
	// 与 file_preview 的分工：preview 产出**预览**（可截断、可转换），edit 产出**原文 +
	// sha256**——编辑器要能原样写回，所以必须拿到字节级真相（含行尾，不做规范化）。
	//
	// CmdFileOpen  {path}                    → {ok, path, content, hash, size, mtime, truncated?, binary?}
	// CmdFileSave  {path, content, baseHash} → {ok, hash, mtime}；错误码 conflict/not_found/too_large/denied
	// CmdFileClose {path}                    → 只退订（无写副作用）：关闭编辑器标签时上报
	CmdFileOpen  Command = "file_open"
	CmdFileSave  Command = "file_save"
	CmdFileClose Command = "file_close"
	// CmdXlsxPreview 工作簿（.xlsx/.xlsm）→ HTML 预览：受管 Python + openpyxl 转换，
	// 产物是临时文件的绝对路径，前端拿它走内嵌浏览器 file://（与 PDF 同一条渲染通道）。
	CmdXlsxPreview Command = "xlsx_preview"
	// CmdDocxPreview 文档（.docx/.docm）→ HTML 预览：受管 Python + mammoth 转换
	//（语义 HTML：标题/粗斜体/列表/表格/内嵌图片），产物与通道同 CmdXlsxPreview。
	CmdDocxPreview Command = "docx_preview"
	// CmdPptxPreview 演示文稿（.pptx/.pptm）→ HTML 预览：受管 Python + python-pptx
	// 按真实 EMU 几何做**近似**版式重建（LibreOffice 不可用，做不到渲染 —— 页面顶部有
	// 明确标注，见 builtin.PptxPreviewer）。产物与通道同上。
	CmdPptxPreview Command = "pptx_preview"
	// CmdOfficeKitStatus 办公组件（LibreOffice kit）状态（R08d，实现见 office.go）。
	// payload {refresh?: bool} → {kit:{available,state,source,bin,root,version,platform,
	// sizeBytes,license,licenseUrl,sourceUrl,reason,errors,platforms,pinnedVersion}}。
	// 不可用**不是错误**（ok:true + available:false）：它正是「走近似渲染 + 横幅」的依据。
	CmdOfficeKitStatus Command = "office_kit_status"
	// CmdMediaProbe 音视频元信息 + 直放判断（R08c，实现见 media_probe.go / media_matrix.go）。
	// payload {path, workspace?} → {path, size, modified_ms, available, state, duration_ms,
	// bit_rate, streams, playback{mode,kind,container,video_codec,audio_codec,reason,probed}, cached}。
	// 两个**不是错误**的降级：ffprobe 不存在 → available:false；ffprobe 超时/异常 → state:"failed"。
	// 两种情况都仍然给出按容器默认的 playback（能播的照样能播，只是元信息缺失）。
	CmdMediaProbe Command = "media_probe"
	CmdSkills     Command = "skills"
	// CmdContextBreakdown 上下文构成（Composer ctx 环 hover 面板）：静态分区
	//（系统提示词/技能/工具/MCP/其他）按请求组装字节**固定**展示，消息分区取
	//「锚点 − 静态合计」残差（口径见 docs/CTX_ACCOUNTING_FIX_2026-09-20.md）。
	CmdContextBreakdown Command = "context_breakdown"
	CmdSkillToggle      Command = "skill_toggle"
	// CmdMemorySettings / CmdMemorySetEnabled Project Memory 开关（设置面板）。
	// 生效时机 = **下一个会话**（或 switch_model / switch_persona / set_provider
	// 重建 loop 之后）；运行中的会话不改变，理由见 memory_prefs.go。
	CmdMemorySettings   Command = "memory_settings"
	CmdMemorySetEnabled Command = "memory_set_enabled"
	// CmdMemoryBrowse 浏览 Project Memory 文件（官方 §2.7 的 `/memory`：
	// "Run `/memory` to browse and open memory files from within a session"）。
	//
	// **纯读**（官方承诺"随时可编辑或删除"→ 宿主只列，不做校验也不提供写路径）。
	// 无 payload；响应带 Listing（目录 / 索引是否存在 / 文件清单）。
	CmdMemoryBrowse Command = "memory_browse"

	// —— Dream（记忆生命周期巡检，见 dream_scheduler.go） ——
	// 设置面三条命令一个闭环：读（设置 + 最近 20 条运行记录）、写（开关/provider/model/
	// 时刻）、手动触发一次。巡检本身不走命令，走派生会话（与 cron 同链路）。
	CmdDreamGet    Command = "dream_get"
	CmdDreamSet    Command = "dream_set"
	CmdDreamRunNow Command = "dream_run_now"
	// CmdDreamDetail 点开某一行运行记录的详情（收尾正文完整版 + 工具时间线）。
	//
	// 单独一条命令而不是把 result/steps 塞进 dream_get：两者虽已限长（正文 4000 字、
	// 步骤 120 条），乘 20 条仍是打开设置面板就要传的量，而用户通常一条都不点。
	// 按 session_id 精确取，也不受 dream_get 的 20 条上限约束（列表 20 条、
	// 详情可查记录文件 200 行范围内任意一轮）。
	CmdDreamDetail Command = "dream_detail"

	CmdSkillGet   Command = "skill_get"
	CmdLoadSkill  Command = "load_skill"
	CmdCommand    Command = "command"
	CmdMCPList    Command = "mcp_list"
	CmdMCPSet     Command = "mcp_set"
	CmdMCPRefresh Command = "mcp_refresh"
	CmdMCPReload  Command = "mcp_reload" // 重读配置分层（用户 + 项目）→ 热应用 + 重建本工作区会话
	// CmdMCPProjects 多项目项目层汇总（MCP 页「项目」区；payload.workspaces = 前端绑定的项目）。
	// **不创建运行态**：只为查看而读盘，有运行态的项目才附连接状态/工具数。
	CmdMCPProjects Command = "mcp_projects"
	// CmdMCPProjectSet 写某项目的项目层 MCP（{ws}/.go-code/settings.json 的 mcpServers 段）：
	// 校验同 mcp_set；有运行态 → 立即 reloadMCP 热应用，无 → 写盘即生效（下次打开读取）。
	CmdMCPProjectSet Command = "mcp_project_set"
	// CmdHooksList / CmdHooksSet / CmdHooksTrust 钩子面板三件套（见 hooks_commands.go）：
	// 来源汇总（不创建运行态）/ 写某一层（严格校验 + 热替换，下一次 Run 生效）/ 记录信任（即刻生效）。
	CmdHooksList       Command = "hooks_list"
	CmdHooksSet        Command = "hooks_set"
	CmdHooksTrust      Command = "hooks_trust"
	CmdPluginList      Command = "plugin_list"
	CmdPluginInstall   Command = "plugin_install"
	CmdPluginUninstall Command = "plugin_uninstall"
	CmdPluginEnable    Command = "plugin_enable"
	CmdPluginDisable   Command = "plugin_disable"

	// —— 产物管理（V2 §6.6） ——
	// 前缀 artifact_cmd_ 与 Agent 工具名（artifact_publish 等）**刻意分开**：PDF 那套
	// "同名不同义"是长期的归因陷阱（日志/trace 里分不清是模型调的还是用户点的）。
	//
	// 只登记**有实现**的条目：没有前置能力的命令不注册 —— 注册一条返回"未实现"的
	// 命令，只会让前端以为功能在。当前已落地 10 条：
	//   list/get/rename/delete/publish（W1-A6）
	//   preview/cover（W2-P3：签名 URL + 视图令牌 + 封面字节转 data URL）
	//   export（X2：html/markdown/zip 落到 <ws>/.artifacts/exports/）
	//   selection（W2-G4：chip 上报；注入的唯一写点仍是 bridge 的 injectSelection）
	//   cover_put（§14.15.4 懒生成：主进程截好的封面写进版本库，路径必须逐字命中封面位）
	CmdArtifactList     Command = "artifact_cmd_list"
	CmdArtifactGet      Command = "artifact_cmd_get"
	CmdArtifactRename   Command = "artifact_cmd_rename"
	CmdArtifactDelete   Command = "artifact_cmd_delete"
	CmdArtifactPublish  Command = "artifact_cmd_publish"
	CmdArtifactPreview  Command = "artifact_cmd_preview"
	CmdArtifactCover    Command = "artifact_cmd_cover"
	CmdArtifactCoverPut Command = "artifact_cmd_cover_put"
	CmdArtifactExport   Command = "artifact_cmd_export"

	// CmdArtifactSelection 选区 chip 上报（V2 §9.3 / M10）。
	//
	// 语义只有一条：把 Composer 上 chip 的 {sid, refs:[{artifactId, version, versionId,
	// kind, selector|text}]} 写进会话的引用表；**正文不在这里拼**（D7：注入的唯一写点
	// 是 bridge 的 injectSelection，见 case CmdAsk / CmdAskBatch / agent_send）。
	// chip 不进正文，所以重试、队列、历史回放、子 agent 通道才能自然一致。
	CmdArtifactSelection Command = "artifact_cmd_selection"

	// CmdArtifactDesignApply 设计模式的「直接操作」落盘（Design Mode D2-A）。
	//
	// 与 artifact_cmd_selection 的分工：selection 只说"用户选中了什么"（引用，给模型看）；
	// design_apply 是"用户直接改了什么"（结构化 op，落源码 + 发布新版本，不经过模型）。
	// 两者都不进聊天正文 —— 一个是给模型的上下文，一个根本不需要模型。
	CmdArtifactDesignApply Command = "artifact_cmd_design_apply"

	// CmdArtifactDesignGet 读产物的设计系统（D3-A Slice 3，实施计划 §5 / §17.4 / §17.9）。
	//
	// 只读：入参 {workspace, id, token?, component?}，无选择器时给全量 tokens+components
	// （2K token 预算，截断如实回报）。与 Agent 工具 designsystem_get 同源（同一个
	// artifacts.LoadDesignSystem），错误码逐字相同。
	CmdArtifactDesignGet Command = "artifact_cmd_design_get"

	// CmdArtifactLint 一个版本的 tokens lint 报告（D3-A Slice 4，实施计划 §4）。
	//
	// 只读：入参 {workspace, id, version?}（version 缺省 = Latest）。与 Agent 工具
	// artifact_lint 同源（同一个 artifacts.Store.LintVersion）：规则只有一份，模型与
	// 用户在面板里看到的报告是同一份字节。手机端 allowlist 默认拒绝（同其余产物命令）。
	CmdArtifactLint Command = "artifact_cmd_lint"

	// CmdArtifactWhiteboardGet 读一个白板版本的场景（Whiteboard Slice 2，计划 §6）。
	//
	// 只读：入参 {workspace, id, version?}（version 缺省 = Latest），回
	// {ok, id, version, versionId, entry, scene}。scene 是**版本快照里那份原始 JSON**
	// （不重排、不缩进）：前端把它当文档打开，任何重编码都会让"保存"变成一次假 diff。
	// 文件不在这一版里 → WHITEBOARD_NOT_FOUND（不是 VERSION_GONE：版本还在，只是它
	// 没有 whiteboard.json）。手机端 allowlist 默认拒绝（同其余产物命令）。
	CmdArtifactWhiteboardGet Command = "artifact_cmd_whiteboard_get"

	// CmdArtifactWhiteboardSave 把前端编辑后的场景落盘并发布新版本（Whiteboard Slice 2）。
	//
	// 写类：入参 {workspace, id, base_version?, scene}。base_version 给了就必须等于
	// Latest（否则 VERSION_CONFLICT + current_version，前端提示"这一版已过期"），
	// 缺省 = 不校验（首次保存/明确覆盖）。写的是**源码** `whiteboard.json`，新版本一律
	// 经 Store.PublishCollected 产生 —— 与 artifact_cmd_publish 同一条写序，失败回滚旧字节。
	//
	// 为什么不给 Agent 加一条 whiteboard_apply 工具：模型侧用 write_file + artifact_publish
	// 已经够（InferType 认 whiteboard.json），多一条工具只是多一处场景校验的实现。
	CmdArtifactWhiteboardSave Command = "artifact_cmd_whiteboard_save"

	// CmdArtifactBoardGet 读一个 Board 版本的文档（Design Workbench Phase 1，计划 §3.4）。
	//
	// 只读：入参 {workspace, id, version?}（version 缺省 = Latest），回
	// {ok, id, version, versionId, entry, board}。board 是**版本快照里那份原始 JSON**
	// （不重排、不缩进）：前端把它当文档打开，任何重编码都会让"保存"变成一次假 diff。
	// 与 whiteboard_get 的差别不只是字段名：board.json 是 nodes+edges，读出来必须过
	// ValidateBoardDoc（坏文档 fail closed → BOARD_INVALID），文件不在这一版里 →
	// BOARD_NOT_FOUND。手机端 allowlist 默认拒绝（同其余产物命令）。
	CmdArtifactBoardGet Command = "artifact_cmd_board_get"

	// CmdArtifactBoardSave 把前端编辑后的 Board 文档落盘并发布新版本（Phase 1）。
	//
	// 写类：入参 {workspace, id, base_version?, board}。base_version 给了就必须等于
	// Latest（否则 VERSION_CONFLICT + current_version，前端提示"这一版已过期"），
	// 缺省 = 不校验（首次保存/明确覆盖）。写的是**源码** `board.json`，新版本一律经
	// Store.PublishCollected 产生 —— 与 artifact_cmd_publish 同一条写序，失败回滚旧字节。
	//
	// 只改布局/连线的编辑走 CmdArtifactBoardApply（结构化 op），不要让 Agent 用
	// write_file 重写整份文档：那会把"这一版没看到的字段"用旧值盖回去。
	CmdArtifactBoardSave Command = "artifact_cmd_board_save"

	// CmdArtifactBoardApply 对 Board 应用一组结构化 BoardOp 并发布新版本（Phase 4，计划 §6.1）。
	//
	// 写类：入参 {workspace, id, base_version?, ops:[BoardOp], session_id?}。服务端读
	// **指定/Latest 版本**的 board.json（与 board_get 同一读序）→ ApplyBoardOps →
	// ValidateBoardDoc → 与 board_save 同一写序（原子写 + 回滚 + CollectClosure +
	// PublishCollected + artifact_published）。回 {ok, version, versionId, entry,
	// applied, skipped, based_on_version}。
	//
	// 失败码：BAD_REQUEST（ops 形状不对/一条都没生效/不是 board 产物/入口不是 board.json）、
	// BOARD_INVALID（这一版文档本身坏了）、BOARD_NOT_FOUND（这一版没有 board.json）、
	// VERSION_CONFLICT（base_version 过期，带 current_version）。
	//
	// 为什么 apply 与 save 分成两条命令而不是让前端"读出来 → 改 → 整份写回"：Board 是
	// 多人（用户 + Agent）同时改的文档，整份写回必然互相覆盖；op 是相对编辑，冲突面只有
	// 被点名的那个节点/连线。Agent 侧的对应工具是 board_apply（tools/builtin/board.go），
	// 两者共用 artifacts.ApplyBoardOps —— 语义只有一份。
	//
	// P0-3（提案流）：Agent 侧还有一条**只读**的 board_propose —— 同一组参数、同一份
	// ApplyBoardOps，但只把算好的文档回给调用方：不写盘、不发布、不发 artifact_published。
	// 前端拿到回执后把 ops 交给 useBoardStore.applyOps 落地（与用户拖拽同一条写序，
	// 最终仍走本命令 / board_save）。所以提案**刻意没有**对应的 bridge 命令：多一条命令
	// 只会多一份"预览"的语义实现，而预览与落地不一致正是这条流程最怕的事。
	CmdArtifactBoardApply Command = "artifact_cmd_board_apply"

	// CmdArtifactBoardDuplicate 把一块画板复制成**新产物**（P1-10）。
	//
	// 写类：入参 {workspace, id, board?, title?, entry?, session_id?}，回
	// {ok, id, entry, title, version, versionId}。
	//
	// 为什么必须是新产物：复制板的用途是"在这份基础上开平行分支"，同一产物里多一版做不到
	// —— 版本是线性的，打开哪一版都是同一张卡片。新入口默认 `<源目录>-copy/board.json`，
	// 冲突时退到 `-copy-2`…；磁盘或版本库已有同 entry → ENTRY_CONFLICT（不覆盖别人的文件，
	// 也不把副本写进原件的历史）。
	//
	// board 缺省时读 Latest 版本快照（与 board_get 同一读序）；给了就用它 —— 那是用户
	// 眼前这份，含未保存的本地编辑。
	CmdArtifactBoardDuplicate Command = "artifact_cmd_board_duplicate"

	// CmdArtifactBoardCreate 新建一块画布 = 一个新的 type=board 产物（多画布 MVP）。
	//
	// 写类：入参 {workspace, title?, board?, session_id?}，回 {ok, id, entry, title,
	// version, versionId}。
	//
	// 为什么不是"复制"的别名：复制需要一个**源**产物，而"新建空白画布"没有源；两条
	// 命令的入参/入口候选/标题缺省都不同，合成一条只会让两边都长满分支。
	//
	// board 缺省时写一份合法空板 `{"schema":1,"nodes":[]}`；给了就先 ValidateBoardDoc，
	// 通过后用它的字节原样落盘（"画布模式"把当前产物作为唯一节点塞进来走的就是这条）。
	// 新入口按 `artifacts/board/board.json`、`artifacts/board-2/board.json`… 找空位，
	// 磁盘与版本库两处都必须空（与 board_duplicate 同一条冲突纪律）。
	CmdArtifactBoardCreate Command = "artifact_cmd_board_create"

	// CmdArtifactPreviewEvalResult 预览视图内 JS 求值的**回包**（内部命令，仅渲染层用）。
	//
	// 为什么不进 UI 的 command 白名单：它没有用户语义，只有"把结果交回等待中的工具"。
	// 登记在这里是为了走同一条 dispatch（错误码/日志一致），手机端 allowlist 默认拒绝。
	CmdArtifactPreviewEvalResult Command = "artifact_cmd_preview_eval_result"

	// CmdArtifactPreviewShotResult 预览视图截图的**回包**（内部命令，仅渲染层用）。
	//
	// 与 eval 回包同一理由：没有用户语义，只有"把图交回等待中的工具"。
	// 单独一条而不是复用 eval 回包：载荷量级差一个数量级（图 vs. 一段 JSON）。
	CmdArtifactPreviewShotResult Command = "artifact_cmd_preview_shot_result"

	// —— Git ——
	CmdGitSnapshot   Command = "git_snapshot"
	CmdGitFileDiff   Command = "git_file_diff"
	CmdGitHistory    Command = "git_history"
	CmdGitCommitDiff Command = "git_commit_diff"
	CmdGitStage      Command = "git_stage"
	CmdGitUnstage    Command = "git_unstage"
	CmdGitDiscard    Command = "git_discard"
	CmdGitCommit     Command = "git_commit"
	CmdGitBranchList Command = "git_branch_list"
	CmdGitCheckout   Command = "git_checkout"
	CmdGitInit       Command = "git_init"

	// —— 工作区/系统 ——
	CmdWorkspaceList   Command = "workspace_list"
	CmdWorkspaceAdd    Command = "workspace_add"
	CmdWorkspaceRemove Command = "workspace_remove"
	// CmdWorkspaceSync 渲染进程首次迁移：把 localStorage 的旧项目列表灌进
	// ~/.go-code/workspaces.json（只增不减，避免覆盖手机刚加的工作区）。
	CmdWorkspaceSync Command = "workspace_sync"
	// CmdWorkspaceUpdate 重命名 / 置顶工作区（手机端管理页）。
	CmdWorkspaceUpdate Command = "workspace_update"
	// CmdPluginProjectsList 插件虚拟 Project 清单（09-agent-bridge §4.1）。
	//
	// 与 workspace_list 分开是刻意的：插件虚拟 Project **不是**工作区（09 §4.4），
	// 混进同一份清单就等于让「虚拟路径永不进 workspaces.json」这条不变式在读数时失效。
	// 回执：{ok, projects:[{path, plugin_id, name, icon?, enabled, installed, session_count}]}。
	CmdPluginProjectsList Command = "plugin_projects_list"

	// —— 手机端接入（见 mobile_server.go）——
	CmdAnswerQuestion Command = "answer_question"
	CmdMobileStatus   Command = "mobile_status"
	CmdMobileRevoke   Command = "mobile_revoke"
	// CmdSessionRename 手动重命名会话（跨端共享；空标题 = 清除覆盖）。
	CmdSessionRename Command = "session_rename"
	// CmdMobileSetListen 切换监听范围（回环 / 局域网）。桌面端专属：手机不能自己放开。
	CmdMobileSetListen Command = "mobile_set_listen"
	// CmdWorkspacePick / CmdWorkspacePickResult：「让电脑弹目录选择器」的两端。
	// 手机只发 request；result 由 Electron 主进程回填（不在手机白名单）。
	CmdWorkspacePick       Command = "workspace_pick_request"
	CmdWorkspacePickResult Command = "workspace_pick_result"
	CmdDeleteWorkspace     Command = "delete_workspace"
	CmdShutdown            Command = "shutdown"
	CmdMetrics             Command = "metrics"
	// CmdRefreshPrices 用实时价源（models.dev / OpenRouter 自报价）补「无价」模型的价，
	// 免发版（内置价表是编译期快照）。详见 desktop/bridge/price_refresh.go。
	CmdRefreshPrices Command = "refresh_prices"
	// CmdTrace 历史执行链路（trace）投影：读会话事件日志按需投影成 trace
	//（列表 / 详情两粒度），不落盘、零新增存储。见 desktop/bridge/trace.go 与
	// docs/TRACE_CHAIN_REDESIGN.md。
	CmdTrace Command = "trace"
	// CmdUI 渲染层 → 桥的 UI 快照通道（PR-12）。
	// **不是命令**：不回 command_response、不进 events.Event 28 类、不落盘、不重放。
	// payload = {op, data}，op ∈ {snapshot, surface_status}；未知 op 静默忽略。
	// 见 desktop/bridge/ui_state.go 与 03-code-plan §3.1。
	CmdUI Command = "ui"
	// CmdSurfaceCommand 插件调用宿主只读命令（PR-14 D）。
	// payload = {id, name, args?}；白名单与审计在 Go（surfaces_command.go），
	// 渲染层的预检只是省一次 IPC，不是边界。
	CmdSurfaceCommand Command = "surface_command"
	// CmdSurfaceAgent 插件 ↔ Agent 双向互通的唯一命令（09-agent-bridge §6.2 / §6.6，P1c）。
	// payload = {id, name, args}：id 由 main 按 token 注入（bridge 只信任主进程给的值），
	// name ∈ {agent.session, agent.run, agent.cancel, agent.snapshot, tool.result}，args 是该 name 的参数对象。
	//
	// 与 `surface_command` 的分工：那条是老只读通道（D11 之后宿主表为空，一律 denied），
	// 这条只服务 Agent 能力 —— 它能花用户的 token、写会话，所以走独立的
	// 拒绝原因表（§6.5 封闭集合）与审计（§8.5），不与只读命令表混在一起。
	// 回执：成功 {ok:true, data:{...}}；拒绝 {ok:false, code:<reason>, data:{ok:false, reason}}。
	// 事件：统一信封 surface_agent_event（见 surface_agent.go）。
	CmdSurfaceAgent Command = "surface_agent"
	// CmdSurfaceSetEnabled / CmdSurfaceRemove / CmdSurfaceAudit 插件页（PR-14b）的
	// 读-改-读三条。与 `ui` / `surface_command` 同一层级：不是事件（不进 28 类）、
	// 不落盘会话、不重放；回执 reason 是封闭集合（unknown_id / bad_request / error）。
	// 写路径仍只有一份（Go 的 surfaceStore：flock + .bak + 原子替换），主进程只转发。
	CmdSurfaceSetEnabled Command = "surface_set_enabled"
	CmdSurfaceRemove     Command = "surface_remove"
	CmdSurfaceAudit      Command = "surface_audit"
)

// String 命令名字符串（dispatch switch 用）。
func (c Command) String() string { return string(c) }
