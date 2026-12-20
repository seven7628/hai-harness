// checkpoint.ts —— bridge ViewReducer 产出的 ViewCheckpoint 的 renderer 侧类型。
//
// 与 desktop/bridge/view_reducer.go 的 Go/JSON schema 一一对应（字段名 = JSON tag）。
// 这是版本化后端投影，不是 zustand 对象；hydrate 时映射为 SessionView。
// 瞬时交互态（approvals/question/release/pendingQueue/streaming 句柄）不在此 schema 中。

export interface CheckpointUsage {
  input: number
  output: number
  // 桥侧 wire 形态是蛇形 cache_read（bridge/view_reducer.go Usage 的 json tag）——
  // 这里曾误写成 camelCase cacheRead，导致 hydrate 读不到缓存命中量（重启/恢复后
  // 会话累计 cacheRead 归零 → 状态栏「缓存」掉到个位数百分比）。保留 camelCase
  // 可选字段，兼容旧数据/手写 payload。
  cache_read?: number
  cacheRead?: number
  // 写入缓存量（Anthropic cache_creation_input_tokens；bridge Usage.cache_write）。
  // 与命中量并列：命中率回答「命中了多少」，写入量回答「这轮是不是在整段重写缓存」。
  cache_write?: number
  cacheWrite?: number
  // 1h 档写入量（⊆ cache_write，Anthropic extended TTL 专用；bridge Usage.cache_write_1h）。
  // 状态栏缓存 tooltip 据此区分 5m/1h 两种缓存规模（2026-09-23 补齐维度）。
  cache_write_1h?: number
  cacheWrite1h?: number
  reasoning: number
  // cost_usd 卡片级成本（USD）：仅任务卡（agent / async_task / promoted tool）填充，
  // 由 bridge view_reducer 在 TaskEnd / task_result_delivered 时按任务全量写入。
  // 会话级总成本是顶层 cost_usd 字段（两处独立记账，不叠加）。
  cost_usd?: number
  costUsd?: number
}

export interface CheckpointTodo {
  id: string
  title: string
  done: boolean
  blockedBy?: string[]
}

export interface CheckpointDiff {
  path: string
  added: number
  removed: number
  unified?: string
  truncated?: boolean
}

export interface CheckpointContent {
  type: string // text | image
  content: string
  mime_type?: string
}

// CheckpointMediaRef 媒体引用（对齐 Go 的 MediaRefView / core.MediaRef 投影）。
export interface CheckpointMediaRef {
  id: string
  sha256: string
  kind: string
  mime: string
  bytes?: number
  width?: number
  height?: number
  alt: string
  origin?: {
    source: string
    tool?: string
    provider?: string
    model?: string
    prompt?: string
    revised_prompt?: string
    /** 图生图的原图 sha（P2）：重新生成时回填 reference。 */
    reference?: string
    params?: Record<string, string>
  }
}

export interface CheckpointToolError {
  code?: string
  changed?: string
  retryable?: boolean
  nextAction?: string
  recovery?: string
}

export interface CheckpointAgentItem {
  kind: 'text' | 'thinking' | 'tool' | 'compression' | 'user'
  text?: string
  is_error?: boolean
  think_start?: number
  tool_id?: string
  name?: string
  args?: string
  status?: string // tool item: running|done|error
  result?: string
  error_info?: CheckpointToolError
  dur_ms?: number
  started_at?: number
  task_id?: string
  /** 后台任务是常驻进程（bash run_in_background）：tool_response 到达时不能收敛终态 */
  process?: boolean
  diff?: CheckpointDiff
  images?: CheckpointContent[] // tool item: 结果图片
  /** 编排型工具（codemode）脚本内的嵌套调用摘要（Go Block.NestedCalls，追加字段） */
  nested_calls?: CheckpointNestedCall[]
  /** 编排型工具（codemode）脚本内的保留操作计数（Go Block.HostOps，追加字段）——
   *  档位判据（Codemode Search / Execute）；保留操作不进 nested_calls。 */
  host_ops?: CheckpointHostOps
  before?: number
  after?: number
  ctx_tokens?: number
  reason?: string
  model?: string
  summary?: string
  usage?: CheckpointUsage
  error?: string
  aborted?: boolean
  active?: boolean
  analysis?: string // 压缩器 <analysis> 块留档（仅观测；compression item）
}

// CheckpointNestedCall 是 core.NestedCallRecord 的稳定投影（Go Block.NestedCalls）：
// 编排型工具（codemode）脚本内发生的**嵌套调用**摘要 —— 宿主在工具行内联成清单渲染
//（设计文档 §17 第二条），这些子调用本身没有工具块。duration = 纳秒。
export interface CheckpointNestedCall {
  id: string
  name: string
  args?: string
  result?: string
  is_error?: boolean
  error?: string
  duration?: number
}

// CheckpointHostOps 是 core.HostOps 的稳定投影（Go Block.HostOps）：
// 编排型工具（codemode）脚本内发起的**保留操作**计数 —— searchTools / describeTool。
//
// 与 CheckpointNestedCall 的区别（宿主档位判据的全部依据）：保留操作按定义不是工具调用
//（bridge 的 hostOp 不产生嵌套记录），所以纯检索脚本的 nested_calls 恒为空 ——
// 只看记录分不出「在检索」与「什么都没干」。零值/缺失 = 非编排型工具或无发现型操作。
export interface CheckpointHostOps {
  search?: number
  describe?: number
}

// CheckpointBlock 与 Go Block 平铺对应（可选字段按 kind 解释）。
export interface CheckpointBlock {
  kind: string
  id: number
  divider_reason?: string // divider: shutdown|abort|clear（Go Block.DividerReason）
  text?: string
  thinking?: string
  contents?: CheckpointContent[]
  // user 块：这条输入是**运行中插话**被消费的（Go 侧 UserInputsConsumed.Injected）。
  // 同一个 run 只有一个 Working 盒子 —— 恢复后这一位必须还在，否则一轮又被切成两轮。
  injected?: boolean
  // task_delivery：这条回执是主 run 交卷之后才到达的（Go Block.AfterRun）。
  // 决定它渲染在 Working 盒子内部（运行中到达）还是盒子外的时间线上（交卷后到达）——
  // 位置不是证据：恢复出来的视图里，正在写的那段正文已经不再是 streaming 了。
  after_run?: boolean
  images?: CheckpointContent[] // tool 结果图片（read_file 读图 / 截图）
  // 媒体引用（2026-12-10 图像输出）。**没有路径**：sha 是身份，要 URL 时走
  // bridge media_path + hai-media://。
  media_ref?: CheckpointMediaRef
  // media 块（kind='media'，模型产出的图像）
  media_kind?: string
  media_part?: number
  media_preview_index?: number
  media_preview_total?: number
  media_error?: string
  media_error_code?: string
  // tool 块：ToolResponse.Media 的媒体引用列表
  media?: CheckpointMediaRef[]
  model?: string
  run_id?: string
  request_id?: string
  ts?: number
  tone?: string
  // error 块的重试进度（llm_error，2026-09-18）：刷新/重放后 RetryProgress 仍能算
  // 倒计时与「本次尝试已进行 Xs」（下一次尝试起点 = ts + retry_delay_ms）。
  retrying?: boolean
  retry_attempt?: number
  retry_max_attempts?: number
  retry_delay_ms?: number
  retry_started_at?: number // 本轮重试首个失败时刻（累计「已等待时长」的锚点）
  retry_cost_usd?: number // 本轮重试已花费（USD，2026-09-23）：失败尝试的已产生用量折算，跨次累加
  think_ms?: number
  ttft_ms?: number
  dur_ms?: number
  agent_dur_ms?: number
  agent_end_ts?: number
  /** 子 agent 卡片自己的上下文窗口（Go 侧 Block.CtxWindow） */
  ctx_window?: number
  // 输出速度（tokens/s）的分子：本轮输出 token（含 reasoning）与其中 reasoning 部分。
  // 落库保证刷新/重放后消息底部的 tokens/s 不消失（分母由 genMsOf 纯函数重算）。
  output_tokens?: number
  reasoning_tokens?: number
  // thinking_summarized：本轮思考是摘要形态（Anthropic display=summarized）——tokens/s
  // 的分母口径必须在刷新后保持一致（genMsOf 纯函数按它重算）。
  thinking_summarized?: boolean
  tool_id?: string
  name?: string
  args?: string
  result?: string
  is_error?: boolean
  error_info?: CheckpointToolError
  status?: string
  diff?: CheckpointDiff
  task_id?: string
  promoted?: boolean
  /** 后台任务是常驻进程（bash run_in_background）：tool_response 到达时不能收敛终态 */
  process?: boolean
  task_status?: string
  todos?: CheckpointTodo[]
  /** 编排型工具（codemode）脚本内的嵌套调用摘要（Go Block.NestedCalls，Phase 2 追加字段） */
  nested_calls?: CheckpointNestedCall[]
  /** 编排型工具（codemode）脚本内的保留操作计数（Go Block.HostOps，追加字段） */
  host_ops?: CheckpointHostOps
  started_at?: number
  label?: string
  spawned_at?: number
  // parent_run_id：子 agent 卡片的父 run（左栏子智能体树的父子锚点）。
  // runNodes 里也有同一事实，但卡片是更稳的来源（runNodes 有界/收敛后可能不再含父）。
  parent_run_id?: string
  parent_task_id?: string
  ended_at?: number
  usage?: CheckpointUsage
  items?: CheckpointAgentItem[]
  // items_trimmed：该 agent 卡片被裁剪掉的更早条目数（Go Block.ItemsTrimmed）。
  // > 0 表示 checkpoint 里只留了首屏，UI 据此显示「加载更早的记录」，
  // 完整历史按页从子任务 journal 取（bridge/agent_history.go）。
  items_trimmed?: number
  task_result?: string
  task_error?: string
  // end_kind：子运行为什么收场（Go Block.EndKind ← AgentEnd.ErrorKind）。
  // 车道行「killed · <原因>」用它；旧 checkpoint 没有这个键 → 不显示原因，行为如常。
  end_kind?: string
  delivered_to_main?: boolean
  before?: number
  after?: number
  reason?: string
  summary?: string
  ctx_tokens?: number
  error?: string
  aborted?: boolean
  warnings?: string[]
  analysis?: string // 压缩器 <analysis> 块留档（仅观测；compression block）
  // artifacts 块（AgentEnd.Artifacts 投影）：本轮产出文件清单。
  // 对齐 Go view_reducer.go Block.Artifacts / ArtifactRef。
  artifacts?: CheckpointArtifact[]
  artifacts_truncated?: boolean
}

// CheckpointArtifact 单个产出文件（对齐 Go ArtifactRef / core.Artifact）。
export interface CheckpointArtifact {
  name: string // 文件名（basename）
  path: string // 展示路径：工作区内相对 / 区外绝对
  kind: string // created | modified
  added?: number
  removed?: number
  size?: number
  lines?: number
  sha256?: string // 内容指纹（前 16 字节 hex）；用于同内容去重
}

export interface CheckpointRunNode {
  id: string
  parent_id?: string
  label: string
  status: string // running|done|error|interrupted
  depth: number
  kind: string // run|tool
  name?: string
  args?: string
  result?: string
  is_error?: boolean
  started_at?: number
  dur_ms?: number
  task_id?: string
  promoted?: boolean
  /** 该 run 自己的上下文窗口（agent_start.context_window） */
  ctx_window?: number
}

export interface CheckpointTurn {
  model: string
  input: number
  output: number
  cache_read: number
  cache_write?: number
  reasoning: number
  dur_ms?: number
  think_ms?: number
  ttft_ms?: number
  /** reasoning 是摘要形态（Anthropic display=summarized）：tokens/s 的分母要用整轮耗时 */
  reasoning_summarized?: boolean
  cost_usd: number
  run_id?: string
  request_id?: string
  finish_reason?: string
}

export interface CheckpointLastRun {
  run_id?: string
  status: string // done|error|interrupted
  finish_reason?: string
  task_id?: string
  ended_at?: number
}

export interface CheckpointLastError {
  message: string
  kind?: string
  at?: number
}

export interface CheckpointDiagnostic {
  event_type: string
  count: number
  first_seq?: number
  last_seq?: number
}

// CheckpointView = ViewReducer.Snapshot() 的 JSON 投影（schema_version=1）。
export interface CheckpointView {
  schema_version: number
  blocks: CheckpointBlock[]
  run_nodes: CheckpointRunNode[]
  turns: CheckpointTurn[]
  usage: CheckpointUsage
  // usage_input_normalized：bridge 已按 EffectiveInput 口径迁移过历史坏行（新快照恒 true；
  // 旧 record 恢复时桥会修正并置位）。renderer 只透传，不依赖它参与计算。
  usage_input_normalized?: boolean
  cost_usd: number
  // list_cost_usd 会话累计**清单价**（按价目表应付）：订阅/额度端点实收恒 0，
  // 这个数才是「这些 token 值多少钱」。旧记录缺字段 → 与 cost_usd 相等。
  list_cost_usd?: number
  // shown_cost_usd 状态栏展示成本 = Σ 每笔「实收 > 0 ? 实收 : 清单价」（见 store/cost.ts）。
  // 旧记录缺字段 → 按升级前的累计判据回退（实收 > 0 ? 实收 : 清单价）。
  shown_cost_usd?: number
  lifetime_usage?: CheckpointUsage
  lifetime_cost_usd?: number
  todos?: CheckpointTodo[]
  ctx_tokens?: number
  // ctx_tokens_estimated：ctx_tokens 的口径标记（true = 压后字符估算，非 provider 真实
  // usage）。旧记录缺该字段 → undefined，按真实口径渲染（bridge CtxTokensEstimated）。
  ctx_tokens_estimated?: boolean
  context_window?: number
  diffs?: CheckpointDiff[]
  // pending_questions 待答的 ask_user 批次（Go PendingQuestion）。
  // 为什么需要它（用户 2026-11）：刷新 = 重新 hydrate，而 run 还在等这个回答；
  // 不落盘就是「面板没了、run 卡在等，直到超时」。answer_question 命令的 batch_id 也在其中。
  pending_questions?: CheckpointPendingQuestion[]
  last_run?: CheckpointLastRun
  last_error?: CheckpointLastError
  degraded: boolean
  diagnostics?: CheckpointDiagnostic[]
}

// CheckpointResponseData 是 new_session 响应中 restored="checkpoint" 分支的 data 字段。
// CheckpointPendingQuestion 待答批次（与 Go PendingQuestion 一一对应）。
export interface CheckpointPendingQuestion {
  id: string
  run_id?: string
  timeout_ms?: number
  ts?: number
  items: {
    id: string
    question: string
    options?: { label: string; preview?: string }[]
    multi?: boolean
    /** 组件类型（Go PendingQuestionItem.Kind；空/缺省 = 旧 checkpoint，按 choice 渲染）。 */
    kind?: string
    /**
     * 该 kind 的结构化声明（Go PendingQuestionItem.Spec，原样透传的 JSON）。
     * 缺了它，刷新后 confirm/form 题会退化成「纯选项列表」（表现是面板不报错、只是变了个样），
     * 校验/降级由渲染层 `validateComponent` 再做一次（协议 §3.1 末段）。
     */
    spec?: unknown
  }[]
}

export interface CheckpointResponseData {
  restored: 'checkpoint'
  checkpoint_version: number
  revision?: number
  reducer_seq?: number
  clear_generation?: number
  degraded: boolean
  view_checkpoint: CheckpointView
}