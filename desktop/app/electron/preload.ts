import { contextBridge, ipcRenderer, webUtils } from 'electron'

export interface BridgeExitInfo {
  code: number | null
  err: string
}

/** URL 型插件原生视图的加载状态（与 src/transport/types.ts 的 SurfaceAppStatus 同构）。 */
export interface PluginAppStatusWire {
  key: string
  status: 'loading' | 'starting' | 'ready' | 'error'
  url?: string
  error?: string
  code?: number
  logs?: string
}

/** 主进程 → 渲染层：页面调用 host.command 的请求。 */
export interface PluginHostRequestWire {
  id: number
  pluginId: string
  name: string
  payload?: unknown
}

// —— 画布单 hot live（P1-A）的 IPC 线格式 ——
// 与 src/transport/types.ts 的同名类型逐字段对齐（preload 编译单元不引 src，只能各一份）。
// 回执一律**不抛**：错误码（URL_NOT_ISSUED / LIVE_BUSY / …）要原样到渲染层才好降级。
export type RenderStateWire = 'mounting' | 'live' | 'hidden' | 'closed' | 'crashed'
export interface RenderRectWire {
  x: number
  y: number
  width: number
  height: number
}
export interface RenderOpenRequestWire {
  boardId?: string
  nodeId?: string
  workspace: string
  artifactId: string
  /** 解析后的真实版本，必须 > 0（0 = follow latest 由渲染层先解析）。 */
  version: number
  entry: string
  srcPath?: string
  /** 必须来自 artifactPreview 的返回值（主进程有「已签发」登记表）。 */
  url: string
  viewport: { w: number; h: number }
  /** CSS px（视口内）。缺省 = 先不显示，等 renderRect。 */
  rect?: RenderRectWire
  visible?: boolean
  /** 已有别的 live 目标时：true = 就地切换；false/缺省 = 回 LIVE_BUSY。 */
  replace?: boolean
}
export interface RenderOpenReplyWire {
  ok: boolean
  sessionId?: string
  viewId?: string
  state?: RenderStateWire
  epoch?: number
  bounds?: RenderRectWire | null
  reused?: boolean
  code?: string
  message?: string
}
export interface RenderRectReplyWire {
  ok: boolean
  visible?: boolean
  bounds?: RenderRectWire | null
  clipped?: boolean
  stale?: boolean
  code?: string
  message?: string
}
export interface RenderStateEventWire {
  type: 'render:state'
  sessionId: string
  viewId: string
  state: RenderStateWire
  /** 永远有值：open / document-committed / rect / caller / occluded / window-blur / … */
  reason: string
  epoch: number
  bounds: RenderRectWire | null
  viewport: { w: number; h: number } | null
  scale: number | null
  viewportMatch: boolean
  at: number
}

// —— 产物管理页（Artifacts，§14.15）的 IPC 线格式 ——
// 与 src/transport/types.ts 的同名类型逐字段对齐（preload 编译单元不引 src，只能各一份；
// 漏一个字段的后果只是那一格空着，不会静默错位 —— 所以宁可显式列全）。
export type ArtifactSortWire = 'updated' | 'created' | 'title' | 'version'
export interface ArtifactListItemWire {
  id: string
  title: string
  entry: string
  type: string
  latest: number
  fileCount: number
  totalBytes: number
  coverVersion: number
  coverHash: string
  updatedAt: string
  entryMissing: boolean
  /** 来源工作区（全局库下同一件产物可能被多个工作区引用）；缺省 = 老 bridge 没给。 */
  workspace?: string
}
export interface ArtifactVersionItemWire {
  version: number
  hash: string
  createdAt: string
  bytes: number
  files: number
}
export interface ArtifactVerifyWire {
  status: string
  warnings: string[]
}
export interface ArtifactListReplyWire {
  ok: boolean
  items?: ArtifactListItemWire[]
  total?: number
  nextCursor?: string
  readonly?: boolean
  /** 全局产物库根（迁移 §1）；缺省 = 老 bridge 没给。 */
  root?: string
  error?: string
  code?: string
}
export interface ArtifactGetReplyWire {
  ok: boolean
  artifact?: ArtifactListItemWire
  /** 全局产物库根（迁移 §1）；缺省 = 老 bridge 没给。 */
  root?: string
  versions?: ArtifactVersionItemWire[]
  files?: { path: string; size: number }[]
  /** 所选版本里的画板（design 才有）与 manifest 键：Board 节点判「入口已失效」用。 */
  boards?: ArtifactBoardInfoWire[]
  entry?: string
  entries?: string[]
  verify?: ArtifactVerifyWire
  // 自检采集（§15）：预览页运行时报错（bridge 内存态）。
  runtimeErrors?: { kind: string; message: string; at: number }[]
  error?: string
  code?: string
}
export interface ArtifactCoverReplyWire {
  ok: boolean
  dataUrl?: string
  bytes?: number
  hash?: string
  /** 这张图对应的版本（0/缺省 = 不知道）：渲染层据此写回 CoverVersion。 */
  version?: number
  error?: string
  code?: string
}
export interface ArtifactWriteReplyWire {
  ok: boolean
  error?: string
  code?: string
}

/**
 * 画布整页快照（P0，计划 §4.3.5 / §4.6.3）。形状与 electron/artifact-snapshot.ts 的
 * SnapshotRequest / SnapshotResult 一一对应 —— preload 只做透传与形状声明，不做判定
 *（判定的唯一实现在主进程那个模块里，纯逻辑部分有单测）。
 *
 * 注意失败字段是 **message**（不是 error）：新增通道按 §4.6.5 的口径回 {code, message}，
 * 上层只按 code 分支；error 只保留给老通道的形状。
 */
export interface ArtifactSnapshotViewportWire {
  w: number
  h: number
  dpr?: 1 | 2 | 3
  fit?: 'responsive' | 'fit' | 'fill'
  capture?: 'full' | 'viewport'
  scrollY?: number
}
export interface ArtifactSnapshotRequestWire {
  workspace: string
  artifactId: string
  version: number
  entry: string
  viewport: ArtifactSnapshotViewportWire
  scheme?: 'light' | 'dark'
}
export interface ArtifactSnapshotReplyWire {
  ok: boolean
  /** 落盘绝对路径：`<globalRoot>/<id>/v<N>/snapshots/<hash>-<w>x<docH>@<dpr>.<ext>` */
  path?: string
  /** 仅 ≤1.2MB 的小图带（整页 8MB base64 过 IPC 会卡） */
  dataUrl?: string
  width?: number
  height?: number
  documentWidth?: number
  documentHeight?: number
  scale?: number
  scaled?: boolean
  dpr?: number
  bytes?: number
  hash?: string
  key?: string
  mime?: string
  cached?: boolean
  elapsedMs?: number
  artifactId?: string
  version?: number
  entry?: string
  code?: string
  message?: string
}
export interface ArtifactSnapshotBatchRequestWire {
  workspace?: string
  requests: ArtifactSnapshotRequestWire[]
  concurrency?: number
}
export interface ArtifactSnapshotBatchReplyWire {
  ok: boolean
  results?: ArtifactSnapshotReplyWire[]
  elapsedMs?: number
  code?: string
  message?: string
}
export interface ArtifactSnapshotGcReplyWire {
  ok: boolean
  removed?: number
  freedBytes?: number
  remainingBytes?: number
  scanned?: number
  droppedEntries?: number
  elapsedMs?: number
  code?: string
  message?: string
}
/** tokens lint（D3-A Slice 4/6b）：字段与 src/transport/types.ts 的 ArtifactLintReport 对齐。 */
export interface ArtifactLintCountsWire { error: number; warn: number }
export interface ArtifactLintIssueWire {
  rule: string
  severity: 'error' | 'warn' | string
  file: string
  line: number
  col: number
  message: string
  snippet: string
}
export interface ArtifactLintReplyWire {
  ok?: boolean
  artifact_id?: string
  version?: number
  version_id?: string
  kind?: string
  boards?: string[]
  counts?: ArtifactLintCountsWire
  issues?: ArtifactLintIssueWire[]
  truncated?: boolean
  tokens?: Record<string, number>
  warnings?: string[]
  error?: string
  code?: string
}

// 产物预览首跳（§10.1）：url 是**带签名**的首跳地址（10 分钟有效），viewToken 供 SSE 重连，
// expiresAt（RFC3339）只是首跳有效期 —— 页面本身由视图 Cookie 接管，不能当"标签多久失效"。
export interface ArtifactExportReplyWire {
  ok: boolean
  path?: string
  bytes?: number
  warnings?: string[]
  error?: string
  code?: string
}

export interface ArtifactPreviewReplyWire {
  ok: boolean
  url?: string
  viewToken?: string
  expiresAt?: string
  // §17.6.1：钉住版本的事实 + 设计能力，均由 bridge 给（前端不推断版本）。
  version?: number
  versionId?: string
  design?: ArtifactDesignInfoWire
  error?: string
  code?: string
}

// 结构化白板（D3-B）：whiteboard.json 的原样 JSON。scene 不做类型收窄，
// 元素/箭头的强类型在 src/lib/whiteboard.ts（bridge 只负责读/写与版本）。
export interface ArtifactWhiteboardGetReplyWire {
  ok: boolean
  id?: string
  version?: number
  versionId?: string
  entry?: string
  scene?: Record<string, unknown>
  error?: string
  code?: string
}
export interface ArtifactWhiteboardSaveReplyWire {
  ok: boolean
  version?: number
  versionId?: string
  entry?: string
  /** VERSION_CONFLICT 时的服务端版本（bridge 的 current_version），供冲突提示显示 vN。 */
  currentVersion?: number
  error?: string
  code?: string
}

// Board 文档（Design Workbench Phase 1）：board.json 的原样 JSON。board 不做类型收窄，
// 节点/边的强类型在 Board 纯模型里（bridge 只负责读/写、校验与版本）。
export interface ArtifactBoardGetReplyWire {
  ok: boolean
  id?: string
  version?: number
  versionId?: string
  entry?: string
  board?: Record<string, unknown>
  /** 读到的是 schema 1 的旧板（bridge 读兼容、写 2）。**信息**：读它不等于改它。 */
  schemaUpgraded?: boolean
  error?: string
  code?: string
}
export interface ArtifactBoardSaveReplyWire {
  ok: boolean
  version?: number
  versionId?: string
  entry?: string
  /** VERSION_CONFLICT 时的服务端版本（bridge 的 current_version），供冲突提示显示 vN。 */
  currentVersion?: number
  error?: string
  code?: string
}
/**
 * 复制画板（P1-10）：bridge 建**新产物**（新 id / 新 entry），回执带回新身份。
 *
 * 为什么不是 save 的变体：复制不写原件、也不需要 baseVersion（新产物没有历史）。
 * 调用方拿到 id/entry 后走 openArtifact 打开新板。
 */
export interface ArtifactBoardDuplicateReplyWire {
  ok: boolean
  id?: string
  entry?: string
  title?: string
  version?: number
  versionId?: string
  error?: string
  /** ENTRY_CONFLICT（目标入口被占）/ BOARD_INVALID / NOT_FOUND / BAD_REQUEST… */
  code?: string
}

/**
 * 新建画布（多画布 MVP）：bridge 建一个新的 type=board 产物，回执带回新身份。
 *
 * board 缺省 = 空白画布；给了就是"画布模式"拼的那份（当前产物作为唯一节点），
 * bridge 会先 ValidateBoardDoc 再原样落盘。入口由 bridge 选空目录。
 */
export interface ArtifactBoardCreateReplyWire {
  ok: boolean
  id?: string
  entry?: string
  title?: string
  version?: number
  versionId?: string
  error?: string
  /** ENTRY_CONFLICT / BAD_REQUEST / READONLY / TOO_LARGE… */
  code?: string
}

/**
 * Board 导出（P1-8）。与 `artifact:export`（产物版本导出，走 bridge）**不是**一条通道：
 * 这里导出的是**当前画布**（含未发布的本地编辑），落盘由主进程直接做，不经过版本库。
 *
 * 请求里的路径字段一个都没有 —— 保存位置只能由主进程决定（showSaveDialog / HAI_E2E 固定
 * 目录），否则这条 IPC 就成了「往任意路径写文件」的原语。
 */
export interface BoardExportRequestWire {
  workspace: string
  id: string
  version?: number
  title?: string
  /** 白名单（主进程再校验一次）：json / png / pdf。 */
  format: string
  /** format=json：boardToWire 的线上形状。 */
  board?: Record<string, unknown>
  /** format=pdf：自包含 HTML。 */
  html?: string
  /** format=png：`.board-canvas` 的视口内 CSS px 矩形。 */
  rect?: { x: number; y: number; width: number; height: number }
}

export interface BoardExportReplyWire {
  ok: boolean
  path?: string
  bytes?: number
  /** 用户取消了「另存为」：不是失败。 */
  canceled?: boolean
  error?: string
  code?: string
}

// 设计能力（§3.3 / artifacts/design.go 的 DesignInfo）：形状与 src/transport/types.ts 的
// ArtifactDesignInfo 一致 —— preload 只做透传与形状声明，不做判定（判定的唯一实现在 Go）。
export interface ArtifactBoardInfoWire {
  id: string
  title?: string
  order?: number
  entry: string
  size?: { w: number; h: number }
}

export interface ArtifactDesignInfoWire {
  mode: 'full' | 'reference' | 'none'
  reason: string
  editable: boolean
  entry: string
  type: string
  partial: boolean
  max_elements: number
  /** 画布能力（D3-B 起；当前恒 false）。 */
  canvas?: boolean
  /** 当前入口对应的画板 id（入口不是画板时缺省）。 */
  board?: string
  /** 这一版里的画板；非 design 或缺省时为空。 */
  boards?: ArtifactBoardInfoWire[]
}

// Design Mode 读页面/截图（§17.9）：主进程在预览视图里求值后原样回，错误是文本不是异常。
export interface ArtifactEvalReplyWire {
  ok: boolean
  value?: unknown
  error?: string
  code?: string
}

export interface ArtifactCaptureReplyWire {
  ok: boolean
  dataUrl?: string
  width?: number
  height?: number
  error?: string
  code?: string
}

/**
 * 设计模式的一条结构化改稿 op（D2-A，线格式与 artifacts.DesignOp 一致）。
 *
 * 渲染层只搬字段，不做解释：`old_value`/`old_text` 只出现在响应里（服务端从源码读），
 * 撤销栈存的是服务端回的 `inverse`（原样发回来即可）。
 */
export interface ArtifactDesignOpWire {
  op: 'setText' | 'setStyle'
  selector?: string
  data_src?: string
  tag?: string
  text?: string
  prop?: string
  value?: string
  remove?: boolean
  old_value?: string
  old_text?: string
}

/** 设计模式「直接操作」的回执（`artifact_cmd_design_apply`）。 */
export interface ArtifactDesignApplyReplyWire {
  ok: boolean
  artifact_id?: string
  version?: number
  versionId?: string
  changed?: boolean
  applied?: ArtifactDesignOpWire[]
  inverse?: ArtifactDesignOpWire[]
  files?: string[]
  current_version?: number
  error?: string
  code?: string
}

// 与 main.ts 的 AppSettings 对齐（renderer 侧只读消费；写经 settings:set/provider:save/mcp:save）
export interface ProviderCfg {
  base_url: string
  api_key?: string // API key 明文（settings.json provider 段；桌面端 Provider 设置直接写盘）
  models: Record<string, number>
  max_tokens: Record<string, number>
  protocol?: 'chat_completions' | 'responses' | 'anthropic'
  input_types?: Record<string, string[]> // model → 输入类型（默认 ["text"]；多模态 = ["text","image"]）
  auth_type?: 'api_key' | 'oauth' // 鉴权方式（OAuth 订阅登录 2026-08；缺省 api_key）
  usage_input_includes_cache?: boolean // usage 口径标注（input_tokens 是否含缓存；缺省=自动判定）
  cache_ttl_1h?: boolean // 缓存 TTL 标注：true=1h / false=5m（缺省=按端点默认）
}
export interface MCPServerCfg {
  type?: 'stdio' | 'http' | 'streamable_http' | 'streamable-http' | 'sse'
  command?: string
  args?: string[]
  env?: Record<string, string>
  url?: string
  // headers 远端传输（http/sse）每次请求附带的 HTTP 头（明文存 settings.json——v1 决策）
  headers?: Record<string, string>
  enabled?: boolean
}
export interface GoalAlignmentSettings {
  reminder_rounds: number
}
export interface AppSettings {
  theme: 'dark' | 'light' | 'system'
  lang: 'zh' | 'en'
  // 浏览器引擎（2026-09）：mcp（默认，Browser Use）| ego（ego lite + ego-browser skill）。
  // 引擎级互斥：ego 时 browser 插件工具不注册进 Agent（bridge 读此字段）。
  browser_engine?: 'mcp' | 'ego'
  provider: {
    active: string
    deepseek: ProviderCfg
    openai: ProviderCfg
    opencode: ProviderCfg
    [id: string]: ProviderCfg | string
  }
  mcpServers: Record<string, MCPServerCfg>
  agent?: GoalAlignmentSettings
}

export interface ExternalSkillSource {
  name: string
  root: string
  skills_dir: string
  root_exists: boolean
  skills_dir_exists: boolean
  skill_count: number
}
export interface ExternalSkillsStatus {
  enabled: boolean
  sources: ExternalSkillSource[]
}
// 与 src/transport/types.ts 的 OfficeKitStatus 同构（两处都得写：preload 不能 import renderer 代码）。
export interface OfficeKitStatus {
  available: boolean
  state: 'ok' | 'missing' | 'invalid'
  source?: 'system' | 'kit'
  bin?: string
  root?: string
  version?: string
  platform: string
  sizeBytes: number
  license?: string
  licenseUrl?: string
  sourceUrl?: string
  reason?: string
  errors?: string[]
  platforms: { id: string; os: string; arch: string; supply: 'kit' | 'system'; sizeBytes: number; license: string; note?: string }[]
  pinnedVersion: string
}
export interface ExternalSkillsStatusResult {
  ok: boolean
  status?: ExternalSkillsStatus
  error?: string
}
export interface ExternalSkillImport {
  source: string
  name: string
  target: string
}
export interface ExternalSkillsImportResult {
  status: ExternalSkillsStatus
  imported: ExternalSkillImport[]
}

// 文件树写操作的统一回复形状（与 electron/fs-ops.ts 的 FsOpResult 同构）。
// code 是给渲染层分流用的（EXISTS 同名冲突 / DENIED 越界或受保护 / INVALID_NAME …）。
export type FsOpReply = { ok: boolean; path?: string; error?: string; code?: string }

// 插件 Agent 事件（P1b2）的信封：main 把 bridge 的 `surface_agent_event.data` **原样**转发
// （`{surface_id, event}`），本条只声明形状 —— 事件内容的真相在 docs/creator-mode-v0.1/09-agent-bridge.md §6.6。
export interface SurfaceAgentEventPayload {
  surface_id: string
  event: { type: string; seq?: number; run_id?: string; session_id?: string; data?: unknown }
}

// 输入历史本地文件的 wire 形状（与 src/transport/types.ts / electron/input-history.ts 同构）
export interface InputHistoryWireItem {
  text: string
  at?: number
  refs?: { path: string; name: string; size: number }[]
  images?: { mime: string; len: number; hash: string }[]
}

// —— L0（D6）：一次性交接 ——
//
// 页面**不再**拿到 `window.desktop`（不是隐藏，是不存在）。暴露的只有一个函数：
// 谁先调用谁拿走 api（宿主 = src/lib/bridge.ts，模块求值即 claim），第二次调用返回 null。
// 插件因此永远拿不到承载 command/onEvent 的对象 —— 它只经 `apply({ host })` 拿到两个函数
// （docs/creator-mode-v0.1/09-agent-bridge.md §6.1）。
const api = {
  startupMark: (phase: string) => ipcRenderer.invoke('startup-mark', phase),
  pickWorkspace: () => ipcRenderer.invoke('pick-workspace'),
  homeDir: () => ipcRenderer.invoke('home-dir'),
  createWorkspaceFolder: (parent: string, name: string) => ipcRenderer.invoke('create-workspace-folder', parent, name),
  startBridge: () => ipcRenderer.invoke('bridge:start'), // 幂等：已运行则复用，workspace 随命令 payload 传入
  command: (cmd: unknown) => ipcRenderer.invoke('bridge:command', cmd),
  // Surface 插件（PR-14）：索引是只读元数据；surfaceCommand 是插件调宿主只读命令的
  // **唯一**入口（白名单与审计在 bridge —— 主进程只是转发 + 形状校验）。
  surfaceIndex: () => ipcRenderer.invoke('surface:index'),
  surfaceCommand: (p: { id: string; name: string; args?: unknown; workspace?: string }) => ipcRenderer.invoke('surface:command', p),
  // 插件页（PR-14b）：启用开关 / 卸载（进 .trash）/ 审计尾部。三条都是**转发**到 bridge
  // —— index 的写入纪律只有 Go 那份 surfaceStore（flock + .bak + 原子替换）。
  surfaceSetEnabled: (id: string, enabled: boolean) => ipcRenderer.invoke('surface:set-enabled', { id, enabled }),
  surfaceRemove: (id: string) => ipcRenderer.invoke('surface:remove', { id }),
  surfaceAudit: (limit?: number) => ipcRenderer.invoke('surface:audit', { limit }),
  // —— P1b2：插件 ↔ Agent 的**独立**通道（09-agent-bridge §6.6，D9）——
  //
  // 三条都只对**已 claim 的宿主 api**（= src/lib/bridge.ts 的模块私有对象）可见：
  // 插件世界里没有 window.desktop，`__haiClaimHostApi()` 也已返回 null，所以插件拿不到
  // token、也订阅不到事件流 —— 它只有 loader 给的那两个函数（§5）。
  //
  // 不复用 `bridge:event`：那条流是「会话事实」（进 transcript / 视图构建 / checkpoint），
  // 插件 run 的增量只是派生副本（§6.3）。混流的症状是插件输出被当成真会话内容落盘。
  surfaceAgentToken: (id: string) => ipcRenderer.invoke('surface:agent-token', id) as Promise<{ ok: boolean; token?: string; reason?: string }>,
  surfaceAgent: (p: { token: string; name: string; args?: unknown }) => ipcRenderer.invoke('surface:agent', p) as Promise<{ ok: boolean; reason?: string; data?: unknown }>,
  onSurfaceAgentEvent: (cb: (p: SurfaceAgentEventPayload) => void) => {
    const listener = (_e: unknown, payload: SurfaceAgentEventPayload) => cb(payload)
    ipcRenderer.on('surface:agent-event', listener)
    return () => ipcRenderer.removeListener('surface:agent-event', listener)
  },
  // URL 型插件（2026-11）：视图 + 页面 ↔ 宿主 host bridge。只有渲染层拿得到这些方法，
  // 插件页面拿到的是 plugin-app-preload 注入的 window.haiHost（两个函数）。
  pluginAppOpen: (p: { key: string; pluginId: string; url: string; webUrl?: string; events: string[]; commands: string[]; start?: { command: string; args?: string[]; cwd?: string; env?: Record<string, string>; health?: string; timeoutMs?: number }; permissions?: string[] }) => ipcRenderer.invoke('plugin-app:open', p) as Promise<{ ok: boolean; error?: string }>,
  pluginAppShow: (p: { key: string; rect: { x: number; y: number; width: number; height: number } }) => ipcRenderer.invoke('plugin-app:show', p) as Promise<{ ok: boolean; error?: string }>,
  pluginAppHide: (key: string) => ipcRenderer.invoke('plugin-app:hide', key) as Promise<{ ok: boolean }>,
  pluginAppClose: (key: string) => ipcRenderer.invoke('plugin-app:close', key) as Promise<{ ok: boolean }>,
  pluginAppClosePlugin: (pluginId: string) => ipcRenderer.invoke('plugin-app:close-plugin', pluginId) as Promise<{ ok: boolean }>,
  onPluginAppStatus: (cb: (s: PluginAppStatusWire) => void) => {
    const listener = (_e: unknown, s: PluginAppStatusWire) => cb(s)
    ipcRenderer.on('plugin-app:status', listener)
    return () => ipcRenderer.removeListener('plugin-app:status', listener)
  },
  onPluginAppHostCommand: (cb: (req: PluginHostRequestWire) => void) => {
    const listener = (_e: unknown, req: PluginHostRequestWire) => cb(req)
    ipcRenderer.on('plugin-app:host-command', listener)
    return () => ipcRenderer.removeListener('plugin-app:host-command', listener)
  },
  pluginAppHostReply: (p: { id: number; reply: { ok: boolean; reason?: string; data?: unknown } }) => {
    ipcRenderer.send('plugin-app:host-reply', p)
  },
  pluginAppEvent: (p: { pluginId: string; type: string; event: unknown }) => {
    ipcRenderer.send('plugin-app:event', p)
  },
  stopBridge: () => ipcRenderer.invoke('bridge:stop'),
  settingsGet: () => ipcRenderer.invoke('settings:get') as Promise<AppSettings>,
  settingsSet: (patch: Partial<AppSettings>) => ipcRenderer.invoke('settings:set', patch) as Promise<{ ok: boolean; error?: string; settings?: AppSettings }>,
  // 输入历史：主进程写 ~/.go-code/input-history.json（跨重启/可备份；不再只靠 localStorage）
  inputHistoryGet: (p: { scope: string }) => ipcRenderer.invoke('input-history:get', p) as Promise<{ ok: boolean; items?: InputHistoryWireItem[]; error?: string }>,
  inputHistorySet: (p: { scope: string; items: InputHistoryWireItem[] }) => ipcRenderer.invoke('input-history:set', p) as Promise<{ ok: boolean; items?: InputHistoryWireItem[]; error?: string }>,
  inputHistoryForget: (p: { prefix: string; subtree?: boolean }) => ipcRenderer.invoke('input-history:forget', p) as Promise<{ ok: boolean; error?: string }>,
  sttTranscribe: (p: { audio: ArrayBuffer; mimeType: string }) => ipcRenderer.invoke('stt:transcribe', p) as Promise<{ ok: boolean; text?: string; error?: string }>,
  externalSkillsStatus: () => ipcRenderer.invoke('external-skills:status') as Promise<ExternalSkillsStatusResult>,
  // 办公组件（LibreOffice kit，R08d）：状态查询 + 重新探测。kit 缺失时 available=false 是
  // **正常结果**（前端据此出横幅），不是 IPC 错误。
  officeKit: (req?: { refresh?: boolean }) => ipcRenderer.invoke('office-kit:status', req ?? {}) as Promise<{ ok: boolean; kit?: OfficeKitStatus; error?: string }>,
  importExternalSkills: () => ipcRenderer.invoke('external-skills:import') as Promise<{ ok: boolean; result?: ExternalSkillsImportResult; error?: string }>,
  pickApp: () => ipcRenderer.invoke('app:pick') as Promise<{ name: string; bundleId?: string } | null>,
  egoInstall: () => ipcRenderer.invoke('ego:install') as Promise<{ ok: boolean; error?: string }>,
  // 启动已安装的 ego lite（已装未运行时用；open -a，无需 TCC 授权）
  egoLaunch: () => ipcRenderer.invoke('ego:launch') as Promise<{ ok: boolean; error?: string }>,
  providerSave: (p: { provider: string; active?: string; base_url?: string; label?: string; protocol?: string; models?: Record<string, number>; max_tokens?: Record<string, number>; input_types?: Record<string, string[]>; openai_compat?: { minimal?: boolean; base_path?: string; reasoning_effort?: boolean; max_completion_tokens?: boolean; stream_usage?: boolean; tools?: boolean }; auth_type?: 'api_key' | 'oauth'; usage_input_includes_cache?: boolean | null; cache_ttl_1h?: boolean | null; api_key?: string | null }) =>
    ipcRenderer.invoke('provider:save', p) as Promise<{ ok: boolean; hasKey?: boolean; error?: string }>,
  providerRemove: (provider: string) => ipcRenderer.invoke('provider:remove', provider) as Promise<{ ok: boolean; error?: string }>,
  providerKeyStatus: (provider: string) => ipcRenderer.invoke('provider:key-status', provider) as Promise<boolean>,
  // BR-08：明文 key 只在需要时按 provider 单取（本地「测试连接」/改名复制），不出现在 settings 里
  providerKey: (provider: string) => ipcRenderer.invoke('provider:key', provider) as Promise<string>,
  providerCopyKey: (p: { from: string; to: string }) => ipcRenderer.invoke('provider:copy-key', p) as Promise<{ ok: boolean; copied?: boolean; error?: string }>,
  // OAuth 订阅登录（2026-08 P2）：登录/登出/状态经主进程转发 bridge 命令
  oauthLogin: (p: { provider: string }) => ipcRenderer.invoke('oauth:login', p) as Promise<{ ok: boolean; error?: string; data?: Record<string, unknown> }>,
  oauthLogout: (p: { provider: string }) => ipcRenderer.invoke('oauth:logout', p) as Promise<{ ok: boolean; error?: string; data?: Record<string, unknown> }>,
  oauthStatus: (p: { provider: string }) => ipcRenderer.invoke('oauth:status', p) as Promise<{ ok: boolean; error?: string; data?: Record<string, unknown> }>,
  oauthPromptAnswer: (p: { provider: string; value: string }) => ipcRenderer.invoke('oauth:prompt-answer', p) as Promise<{ ok: boolean; error?: string }>,
  mcpSave: (servers: Record<string, MCPServerCfg>) =>
    ipcRenderer.invoke('mcp:save', servers) as Promise<{ ok: boolean; error?: string }>,
  fsList: (dir: string) => ipcRenderer.invoke('fs:list', dir),
  fsReadRef: (req: { path: string; workspace: string }) => ipcRenderer.invoke('fs:read-ref', req),
  // 与 fsReadRef 同类（渲染进程给路径、主进程读盘），但只读图片、回 data URL 给 <img> 用。
  fsReadImage: (req: { path: string; workspace: string }) => ipcRenderer.invoke('fs:read-image', req) as Promise<{ ok: boolean; dataUrl?: string; mime?: string; error?: string }>,
  // 办公文档字节通道（docx/pptx/xlsx）：与 fsReadImage 同一路径口径，白名单/上限见 read-binary.ts。
  fsReadBinary: (req: { path: string; workspace: string }) => ipcRenderer.invoke('fs:read-binary', req) as Promise<{ ok: boolean; dataUrl?: string; mime?: string; error?: string }>,
  fsStat: (p: string) => ipcRenderer.invoke('fs:stat', p) as Promise<{ ok: boolean; size?: number; isFile?: boolean; error?: string }>,
  // 文件树写操作（左栏「工作区文件」的文件夹管理）。workspace 随 payload 注入 → 主进程
  // 据此把作用域限死在当前工作区内（见 electron/fs-ops.ts）；path = 结果绝对路径。
  // 六个动作共用一个回复形状，渲染层只需一处错误处理。
  fsRename: (p: { workspace: string; path: string; name: string }) => ipcRenderer.invoke('fs:rename', p) as Promise<FsOpReply>,
  fsMove: (p: { workspace: string; src: string; destDir: string }) => ipcRenderer.invoke('fs:move', p) as Promise<FsOpReply>,
  fsMkdir: (p: { workspace: string; dir: string; name: string }) => ipcRenderer.invoke('fs:mkdir', p) as Promise<FsOpReply>,
  fsCreateFile: (p: { workspace: string; dir: string; name: string }) => ipcRenderer.invoke('fs:create-file', p) as Promise<FsOpReply>,
  fsDuplicate: (p: { workspace: string; path: string }) => ipcRenderer.invoke('fs:duplicate', p) as Promise<FsOpReply>,
  fsCopy: (p: { workspace: string; src: string; destDir: string }) => ipcRenderer.invoke('fs:copy', p) as Promise<FsOpReply>,
  // 从访达拖入：一次性导入多个源，逐个报告失败（同名不阻断其它文件）。
  fsImport: (p: { workspace: string; destDir: string; sources: string[] }) =>
    ipcRenderer.invoke('fs:import', p) as Promise<{ ok: boolean; imported: string[]; failed: { name: string; error: string }[] }>,
  // 删除 = 移进系统废纸篓（shell.trashItem，可恢复）；二次确认由渲染层弹。
  fsTrash: (p: { workspace: string; path: string }) => ipcRenderer.invoke('fs:trash', p) as Promise<FsOpReply>,
  // 无 opts 时保持既有返回（string | null）；opts.multi 时返回 string[]（取消 → []）。
  pickFsFile: (opts?: { multi?: boolean; filters?: { name: string; extensions: string[] }[] }) =>
    ipcRenderer.invoke('fs:pick-file', opts) as Promise<string | null | string[]>,
  pickFsDir: () => ipcRenderer.invoke('fs:pick-dir'),
  // getPathForFile 把拖拽/选择得到的 File 还原为磁盘路径（Electron 32+ 官方方式，
  // 取代已废弃的 File.path 属性）。仅磁盘文件有路径；JS 构造的 File 返回空串。
  // 必须在 preload 调用（renderer 侧无此 API），故经 contextBridge 暴露。
  getPathForFile: (file: File) => webUtils.getPathForFile(file),
  applyTheme: (theme: string) => ipcRenderer.invoke('settings:apply-theme', theme),
  // 外观设置「字体大小」：原生缩放（1 = 100%）。缩小/放大都要过范围钳制，主进程再兜一次。
  setUiZoom: (scale: number) => ipcRenderer.invoke('ui:set-zoom', scale),
  // 原生脏标记（PR-05b）：任一编辑标签有未保存改动 → 主进程 setDocumentEdited（macOS 标题栏
  // 红点 + 关窗时的系统提示）。非 macOS 主进程空实现，渲染层无感。
  setDirty: (dirty: boolean) => ipcRenderer.invoke('app:set-dirty', dirty),
  // before-quit 被拦下后的「真要退」信号。只由确认框的「丢弃/保存完成」调用一次。
  quitAnyway: () => ipcRenderer.invoke('app:quit-anyway'),
  onQuitRequest: (cb: () => void) => {
    const listener = () => cb()
    ipcRenderer.on('app:quit-request', listener)
    return () => ipcRenderer.removeListener('app:quit-request', listener)
  },
  // 产物平台（P0）：只暴露 id/rect，不暴露端口/token。
  platform: {
    enabled: process.env.HAI_PLATFORM_V3 === '1',
    status: () => ipcRenderer.invoke('platform:status'),
    open: (p: { tabId: string; artifactId: string; placement?: 'panel' | 'workspace'; rect?: { x: number; y: number; width: number; height: number } }) => ipcRenderer.invoke('platform:open', p),
    close: (p: { tabId: string; force?: boolean }) => ipcRenderer.invoke('platform:close', p),
    activate: (tabId: string) => ipcRenderer.invoke('platform:activate', { tabId }),
    rect: (tabId: string, rect: { x: number; y: number; width: number; height: number }) => ipcRenderer.invoke('platform:rect', { tabId, rect }),
    visible: (tabId: string, visible: boolean) => ipcRenderer.invoke('platform:visible', { tabId, visible }),
    reopen: (tabId: string) => ipcRenderer.invoke('platform:reopen', { tabId }),
    adopt: (p: { tabId: string; artifactId: string; viewId: string; embedUrl: string; title?: string }) => ipcRenderer.invoke('platform:adopt', p),
    sessions: () => ipcRenderer.invoke('platform:sessions'),
    theme: (p: { scheme: 'dark' | 'light'; accent?: string; vars?: Record<string, string> }) => ipcRenderer.invoke('platform:theme', p),
    libraryList: () => ipcRenderer.invoke('platform:library:list'),
    onEvent: (cb: (e: PlatformEventWire) => void) => {
      const listener = (_event: unknown, payload: PlatformEventWire) => cb(payload)
      ipcRenderer.on('platform:event', listener as never)
      return () => ipcRenderer.removeListener('platform:event', listener as never)
    },
  },
  // M0 POC：右侧栏内嵌浏览器视图（WebContentsView + CDP 驱动通路）
  embedShow: (p: { url?: string; rect?: { x: number; y: number; width: number; height: number } }) => ipcRenderer.invoke('embed:show', p),
  embedResize: (rect: { x: number; y: number; width: number; height: number }) => ipcRenderer.invoke('embed:resize', rect),
  embedHide: () => ipcRenderer.invoke('embed:hide'),
  embedCommand: (p: { method: string; params?: unknown }) => ipcRenderer.invoke('embed:command', p),
  embedStatus: () => ipcRenderer.invoke('embed:status'),
  embedDebuggerProxy: () => ipcRenderer.invoke('embed:debugger-proxy'),
  embedDebuggerProxyStop: () => ipcRenderer.invoke('embed:debugger-proxy-stop'),
  // M5：用户自由导航 + 内嵌视图状态/AI 动作订阅
  embedNavigate: (url: string) => ipcRenderer.invoke('embed:navigate', url),
  embedBack: () => ipcRenderer.invoke('embed:back'),
  embedForward: () => ipcRenderer.invoke('embed:forward'),
  embedReload: () => ipcRenderer.invoke('embed:reload'),
  // 本地文件动作（Artifacts 产出卡片）：系统默认程序打开 / 在 Finder 中显示。
  // 剪贴板写入兜底：复制动作统一走这里（主进程 clipboard 模块，不吃 renderer 权限判定）。
  // 见 main.ts 的 'clipboard:write' 与 src/lib/clipboard.ts 的 copyText()。
  clipboardWrite: (text: string) => ipcRenderer.invoke('clipboard:write', text) as Promise<{ ok: boolean; error?: string }>,
  openPath: (p: string) => ipcRenderer.invoke('shell:open-path', p) as Promise<{ ok: boolean; error?: string }>,
  showItemInFolder: (p: string) => ipcRenderer.invoke('shell:show-item', p) as Promise<{ ok: boolean; error?: string }>,
  // 产物管理页（§14.15）：五条命令都转发到主进程 → bridge artifact_cmd_*。
  // 为什么不在渲染层走 command 通道：那条只结算 ok/error，items/versions/dataUrl 全在 data 里。
  // workspace 可选（迁移 §1）：空 = 全局列表；有值原样透传（按工作区过滤/审计）。
  artifactList: (req: { workspace?: string; q?: string; type?: string; sort?: ArtifactSortWire; cursor?: string; limit?: number }) =>
    ipcRenderer.invoke('artifact:list', req) as Promise<ArtifactListReplyWire>,
  artifactGet: (req: { workspace?: string; id: string; version?: number }) =>
    ipcRenderer.invoke('artifact:get', req) as Promise<ArtifactGetReplyWire>,
  // tokens lint（D3-A Slice 4/6b）：只读报告。主进程把 bridge 的 data 摊平，但**不**
  // 把报告自带的 ok（=没有 error 级问题）覆盖成命令成功 —— 前端按 counts 判断。
  artifactLint: (req: { workspace: string; id: string; version?: number }) =>
    ipcRenderer.invoke('artifact:lint', req) as Promise<ArtifactLintReplyWire>,
  // 产物预览（§10）：拿签名 URL 交给内嵌视图（WebContentsView），**不是** iframe ——
  // 页面来自本地 HTTP 预览宿主（127.0.0.1 随机端口），Host/Origin 白名单在宿主侧。
  // session_id 随预览下传（§6.8 / B10）：预览宿主据此给选择事件标会话归属。
  artifactPreview: (req: { workspace: string; id: string; version?: number; entry?: string; session_id?: string }) =>
    ipcRenderer.invoke('artifact:preview', req) as Promise<ArtifactPreviewReplyWire>,
  // 结构化白板：读/写 whiteboard.json；写会发布新版本（bridge 侧 CAS + 原子写）。
  artifactWhiteboardGet: (req: { workspace: string; id: string; version?: number }) =>
    ipcRenderer.invoke('artifact:whiteboard-get', req) as Promise<ArtifactWhiteboardGetReplyWire>,
  artifactWhiteboardSave: (req: { workspace: string; id: string; baseVersion?: number; scene: Record<string, unknown> }) =>
    ipcRenderer.invoke('artifact:whiteboard-save', req) as Promise<ArtifactWhiteboardSaveReplyWire>,
  // Board 文档：读/写 board.json；写会发布新版本（bridge 侧 ValidateBoardDoc + CAS + 原子写）。
  artifactBoardGet: (req: { workspace: string; id: string; version?: number }) =>
    ipcRenderer.invoke('artifact:board-get', req) as Promise<ArtifactBoardGetReplyWire>,
  artifactBoardSave: (req: { workspace: string; id: string; baseVersion?: number; board: Record<string, unknown> }) =>
    ipcRenderer.invoke('artifact:board-save', req) as Promise<ArtifactBoardSaveReplyWire>,
  // 复制画板：board 是**当前这份**（含未保存的本地编辑）；缺省时 bridge 读 Latest 快照。
  artifactBoardDuplicate: (req: { workspace: string; id: string; board?: Record<string, unknown>; title?: string; entry?: string }) =>
    ipcRenderer.invoke('artifact:board-duplicate', req) as Promise<ArtifactBoardDuplicateReplyWire>,
  // 新建画布（多画布 MVP）：board 缺省 = 空白画布；给了就原样落盘（"画布模式"）。
  artifactBoardCreate: (req: { workspace: string; title?: string; board?: Record<string, unknown> }) =>
    ipcRenderer.invoke('artifact:board-create', req) as Promise<ArtifactBoardCreateReplyWire>,
  // Design Mode（§17.9）：读预览页的运行时样式 / 截图。两条都只认 `artifact:` 开头的
  // srcPath（主进程侧做前缀闸 + 视图池精确比对），渲染层拿不到 WebContents 句柄。
  artifactEvaluate: (req: { srcPath: string; sid?: string; expr: string; timeoutMs?: number }) =>
    ipcRenderer.invoke('artifact:evaluate', req) as Promise<ArtifactEvalReplyWire>,
  artifactCapture: (req: { srcPath: string; sid?: string; fullPage?: boolean; rect?: { x: number; y: number; width: number; height: number } }) =>
    ipcRenderer.invoke('artifact:capture', req) as Promise<ArtifactCaptureReplyWire>,
  // 设计模式「直接操作」（D2-A）：属性面板的 op → bridge artifact_cmd_design_apply →
  // 源码 + 新版本。主进程只做形状校验与转发（工作区/版本的判定在 bridge）。
  artifactDesignApply: (req: { workspace: string; id: string; base_version: number; ops: ArtifactDesignOpWire[]; session_id?: string }) =>
    ipcRenderer.invoke('artifact:design-apply', req) as Promise<ArtifactDesignApplyReplyWire>,
  // 选区引用上报（S1）：chip 列表 → 会话引用表；replace=true 表示"以这次为全量真值"。
  artifactSelectionSet: (req: { session_id: string; workspace?: string; refs: Record<string, unknown>[]; replace?: boolean }) =>
    ipcRenderer.invoke('artifact:selection-set', req) as Promise<ArtifactWriteReplyWire>,
  // 导出（§16）：把某个版本快照写成文件（html / markdown / zip），落在
  // `<globalRoot>/exports/`。返回绝对路径，前端据此在访达里定位。
  artifactExport: (req: { workspace: string; id: string; version?: number; format: string }) =>
    ipcRenderer.invoke('artifact:export', req) as Promise<ArtifactExportReplyWire>,
    // Board 导出（P1-8）：与产物导出走不同的 IPC —— 它导的是**画布当前状态**，
    // 不读版本库、不发布版本（见 main.ts 的 `board:export`）。
    boardExport: (req: BoardExportRequestWire) =>
      ipcRenderer.invoke('board:export', req) as Promise<BoardExportReplyWire>,
  // 封面取用（§14.15.4）：workspace 必填（产物命令一律绑定工作区）；没有封面时主进程
  // 会用离屏截图**懒生成**一张再回 dataUrl。force=true 跳过读盘直接重拍。
  artifactCover: (req: { workspace: string; id: string; version?: number; force?: boolean }) =>
    ipcRenderer.invoke('artifact:cover-data', req) as Promise<ArtifactCoverReplyWire>,
  // 改名 / 删除：workspace 必填（bridge 的归属/审计口径；版本库在全局根 `<globalRoot>/`）。
  artifactRename: (req: { workspace: string; id: string; title: string }) =>
    ipcRenderer.invoke('artifact:rename', req) as Promise<ArtifactWriteReplyWire>,
  artifactDelete: (req: { workspace: string; id: string; deleteFiles?: boolean }) =>
    ipcRenderer.invoke('artifact:delete', req) as Promise<ArtifactWriteReplyWire>,
  // 封面**渲染**（离屏截图）——手动/调试入口：正常链路是 artifactCover 在主进程内部
  // 截图（NOT_FOUND 时懒生成），不经渲染层。outPath 由调用方给（`<globalRoot>/<id>/v<N>/cover.png`），
  // 主进程只做路径闸 + 写盘 —— 产物 id/版本号的唯一事实源在 bridge 侧。
  artifactCaptureCover: (req: { entryPath: string; outPath: string; width?: number; height?: number }) =>
    ipcRenderer.invoke('artifact:cover', req) as Promise<{ ok: boolean; path?: string; bytes?: number; width?: number; height?: number; mime?: string; error?: string }>,
  // 画布整页快照（P0）：给定 workspace/artifactId/version/entry/viewport，回
  // **整页**图（高 = documentHeight，不是首屏）。path 是落盘位置；小图另带 dataUrl。
  // 目前**不给** URL：`hai-media://` 的扩展名白名单与 Go 的编解码矩阵逐字一致（见
  // media-protocol.test.ts），加图片会让那条测试红；渲染层可先用 `fs:read-image`
  // 把 path 变成 data URL（≤8MB，含 .webp），或等集成期把媒体白名单与 Go 一起扩。
  artifactSnapshot: (req: ArtifactSnapshotRequestWire) =>
    ipcRenderer.invoke('artifact:snapshot', req) as Promise<ArtifactSnapshotReplyWire>,
  artifactSnapshotBatch: (req: ArtifactSnapshotBatchRequestWire) =>
    ipcRenderer.invoke('artifact:snapshot-batch', req) as Promise<ArtifactSnapshotBatchReplyWire>,
  artifactSnapshotGc: (req: { workspace: string; budgetBytes?: number }) =>
    ipcRenderer.invoke('artifact:snapshot-gc', req) as Promise<ArtifactSnapshotGcReplyWire>,
  // —— 画布单 hot live（P1-A，计划 §4.6.2 / §4.6.7）——
  // URL 必须是 artifactPreview 刚签发的那一条；主进程有两道闸（形状白名单 + 已签发登记表）。
  // 状态不进 invoke 回执（挂载是异步的）：订阅 onRenderState 收 mounting/live/hidden/closed/crashed。
  renderOpen: (req: RenderOpenRequestWire) => ipcRenderer.invoke('render:open', req) as Promise<RenderOpenReplyWire>,
  renderRect: (req: { sessionId: string; rect: RenderRectWire; seq?: number; visible?: boolean }) =>
    ipcRenderer.invoke('render:rect', req) as Promise<RenderRectReplyWire>,
  renderHide: (req: { sessionId: string; reason?: string }) =>
    ipcRenderer.invoke('render:hide', req) as Promise<{ ok: boolean; state?: RenderStateWire; code?: string; message?: string }>,
  renderClose: (req: { sessionId: string }) =>
    ipcRenderer.invoke('render:close', req) as Promise<{ ok: boolean; closed?: boolean; code?: string; message?: string }>,
  renderStatus: () => ipcRenderer.invoke('render:status') as Promise<Record<string, unknown>>,
  onRenderState: (cb: (ev: RenderStateEventWire) => void) => {
    const listener = (_e: unknown, ev: RenderStateEventWire) => cb(ev)
    ipcRenderer.on('render:state', listener)
    return () => ipcRenderer.removeListener('render:state', listener)
  },
  // 右栏终端（PTY）控制面（docs/TERMINAL_DESIGN.md §5.1）：三条都**主进程直发** bridge 命令
  // 并把 command_response 的 data 带回来（渲染层 command 通道只结算 ok/error，拿不到
  // pty_id / url / ticket）。WS 数据面不过 IPC —— 渲染层拿 url 自己开 WebSocket。
  ptyCreate: (p: { workspace: string; session_id?: string; cols: number; rows: number }) => ipcRenderer.invoke('pty:create', p) as Promise<{ ok: boolean; error?: string; data?: Record<string, unknown> }>,
  ptyTicket: (p: { pty_id: string }) => ipcRenderer.invoke('pty:ticket', p) as Promise<{ ok: boolean; error?: string; data?: Record<string, unknown> }>,
  ptyClose: (p: { pty_id: string }) => ipcRenderer.invoke('pty:close', p) as Promise<{ ok: boolean; error?: string }>,
  // 音视频（R08c）：`<video src>` 用 `hai-media://`（主进程按 Range 回 206，不把文件读进内存）。
  // mediaUrl 只对工作区内的媒体扩展名给 URL；mediaProbe 是 ffprobe 元信息（缺 ffprobe 时
  // 仍是 ok:true + available:false —— 降级不算错误）；mediaStats 是协议计数器（e2e 判据）。
  mediaUrl: (p: { path: string; workspace: string }) => ipcRenderer.invoke('media:url', p) as Promise<{ ok: boolean; url?: string; abs?: string; error?: string }>,
  mediaProbe: (p: { path: string; workspace: string }) => ipcRenderer.invoke('media:probe', p) as Promise<{ ok: boolean; error?: string; data?: unknown }>,
  mediaStats: () => ipcRenderer.invoke('media:stats') as Promise<{ requests: number; rangeRequests: number; firstByteHits: number; bytesServed: number }>,
  // 工作区被移除时回收「媒体根」（主进程的 known-workspaces 清单）。只是通知，不带路径推断。
  workspaceForget: (p: string) => ipcRenderer.invoke('workspace:forget', p) as Promise<{ ok: boolean; error?: string }>,
  onEmbedNav: (cb: (state: unknown) => void) => {
    const listener = (_e: unknown, state: unknown) => cb(state)
    ipcRenderer.on('embed-nav', listener)
    return () => ipcRenderer.removeListener('embed-nav', listener)
  },
  onEmbedAiAction: (cb: (action: unknown) => void) => {
    const listener = (_e: unknown, action: unknown) => cb(action)
    ipcRenderer.on('embed-ai-action', listener)
    return () => ipcRenderer.removeListener('embed-ai-action', listener)
  },
  // hub:// 深链（P4-02）：主进程把 open-url / second-instance argv 归一成字符串转发；
  // 渲染层只拿到「hub://…」，不接触其他 argv（安全边界与 onEvent 一致）。
  onHubDeepLink: (cb: (url: string) => void) => {
    const listener = (_e: unknown, url: string) => {
      if (typeof url === 'string' && url) cb(url)
    }
    ipcRenderer.on('hub:deep-link', listener)
    return () => ipcRenderer.removeListener('hub:deep-link', listener)
  },
  // 冷启动/刷新期间排队的深链：renderer 先订阅 onHubDeepLink，再 take 一次。
  hubTakeDeepLinks: (): Promise<string[]> => ipcRenderer.invoke('hub:take-deep-links'),
  // M6：多页面视图池（真开/切换/关闭真实 target）
  // srcPath = 预览的**源文件路径**（office 转换产物每次换临时 html_path，只有源文件认得出
  // 「同一个文件」）→ 命中已有标签时主进程刷新它而不是新建（见 embed.ts openEmbedTarget）。
  embedOpenTarget: (url: string, opts?: { sid?: string; activate?: boolean; srcPath?: string }) => ipcRenderer.invoke('embed:open-target', url, opts),
  embedSetSession: (sid: string) => ipcRenderer.invoke('embed:set-session', sid),
  embedActivate: (id: string) => ipcRenderer.invoke('embed:activate', id),
  embedCloseTarget: (id: string) => ipcRenderer.invoke('embed:close-target', id),
  // 阶段 3：运行中会话集合（store 的 busySids）→ 主进程视图池 LRU 保护集：这些会话的标签
  // 不得被休眠（会话在跑任务时 Agent 随时可能再命令它的页面）。
  embedSetBusySids: (sids: string[]) => ipcRenderer.invoke('embed:set-busy-sids', sids) as Promise<{ ok: boolean }>,
  // 刷新/导航**指定**标签（不是激活视图）：预览命中已存在标签时用 —— file:// 内容变了要 reload，
  // office 换产物要 navigate；后台标签（Agent 产出）也必须能更新，故不能走 embedReload/embedNavigate。
  embedReloadTarget: (id: string) => ipcRenderer.invoke('embed:reload-target', id) as Promise<{ ok: boolean; error?: string }>,
  embedNavigateTarget: (id: string, url: string) => ipcRenderer.invoke('embed:navigate-target', id, url) as Promise<{ ok: boolean; error?: string }>,
  // 登录同步：一键导入用户 Chrome 登录状态（复制文件、零解密；只报成功/失败）
  chromeImportLogin: () => ipcRenderer.invoke('chrome:import-login') as Promise<{ ok: boolean; copied: number; chromeRunning: boolean; error?: string }>,
  chromeClearLogin: () => ipcRenderer.invoke('chrome:clear-login') as Promise<{ ok: boolean; removed: number; error?: string }>,
  onEvent: (cb: (payload: string | { lines: string[] }) => void) => {
    const listener = (_e: unknown, payload: string | { lines: string[] }) => cb(payload)
    ipcRenderer.on('bridge:event', listener)
    return () => ipcRenderer.removeListener('bridge:event', listener)
  },
  onExit: (cb: (info: BridgeExitInfo) => void) => {
    const listener = (_e: unknown, info: BridgeExitInfo) => cb(info)
    ipcRenderer.on('bridge:exit', listener)
    return () => ipcRenderer.removeListener('bridge:exit', listener)
  },
  // 内存压力信号（2026-11-12，P1）：主进程轮询 process.getSystemMemoryInfo 推来。
  // 渲染进程据此决定要不要主动降级视图（Chromium tab discarding 的模型）。
  onMemPressure: (cb: (p: { free: number; total: number; swapFree: number; swapTotal: number }) => void) => {
    const listener = (_e: unknown, p: { free: number; total: number; swapFree: number; swapTotal: number }) => cb(p)
    ipcRenderer.on('mem:pressure', listener)
    return () => ipcRenderer.removeListener('mem:pressure', listener)
  },
}

let claimed = false
contextBridge.exposeInMainWorld('__haiClaimHostApi', () => {
  if (claimed) return null
  claimed = true
  return api
})

// —— 产物平台（P0）：renderer 只拿 id/rect，不拿 token/端口 ——
export type PlatformEventWire =
  | { type: 'status'; state: string; version?: string; error?: string }
  | { type: 'ready'; tabId: string }
  | { type: 'saved'; tabId: string; state: string | null; leaveLosesWork: boolean }
  | { type: 'place'; tabId: string; hash: string }
  | { type: 'close'; tabId: string }
  | { type: 'error'; tabId: string; code: string; message: string }
  | { type: 'crashed'; tabId: string; reason?: string }
  | { type: 'evicted'; tabId: string }
  | { type: 'library' }
  | { type: 'open'; artifactId: string }
  | { type: 'library:changed' }

export interface PlatformApiWire {
  enabled: boolean
  status: () => Promise<{ ok: boolean; code?: string; error?: string; data?: { state: string; version?: string } }>
  open: (p: { tabId: string; artifactId: string; placement?: 'panel' | 'workspace'; rect?: { x: number; y: number; width: number; height: number } }) => Promise<{ ok: boolean; code?: string; error?: string; data?: { tabId: string; viewId: string; title: string } }>
  close: (p: { tabId: string; force?: boolean }) => Promise<{ ok: boolean; code?: string; error?: string }>
  activate: (tabId: string) => Promise<{ ok: boolean; code?: string; error?: string }>
  rect: (tabId: string, rect: { x: number; y: number; width: number; height: number }) => Promise<{ ok: boolean; code?: string; error?: string }>
  visible: (tabId: string, visible: boolean) => Promise<{ ok: boolean; code?: string; error?: string }>
  reopen: (tabId: string) => Promise<{ ok: boolean; code?: string; error?: string; data?: { viewId?: string } }>
  sessions: () => Promise<{ ok: boolean; code?: string; error?: string; data?: unknown }>
  theme: (p: { scheme: 'dark' | 'light'; accent?: string }) => Promise<{ ok: boolean; code?: string; error?: string }>
  libraryList: () => Promise<{ ok: boolean; code?: string; error?: string; data?: { items: unknown[] } }>
  onEvent: (cb: (e: PlatformEventWire) => void) => () => void
}

/** preload 交出来的 api 的形状（渲染层对应 src/lib/bridge.ts 的 DesktopApi）。 */
export interface HostApi {
  platform?: PlatformApiWire
  pickWorkspace: () => Promise<string | null>
  homeDir: () => Promise<string>
  createWorkspaceFolder: (parent: string, name: string) => Promise<{ ok: boolean; path?: string; error?: string }>
  startBridge: () => Promise<{ ok: boolean; error?: string }>
  command: (cmd: unknown) => Promise<{ ok: boolean; error?: string }>
  stopBridge: () => Promise<{ ok: boolean }>
  settingsGet: () => Promise<AppSettings>
  settingsSet: (patch: Partial<AppSettings>) => Promise<AppSettings>
  inputHistoryGet: (p: { scope: string }) => Promise<{ ok: boolean; items?: InputHistoryWireItem[]; error?: string }>
  inputHistorySet: (p: { scope: string; items: InputHistoryWireItem[] }) => Promise<{ ok: boolean; items?: InputHistoryWireItem[]; error?: string }>
  inputHistoryForget: (p: { prefix: string; subtree?: boolean }) => Promise<{ ok: boolean; error?: string }>
  sttTranscribe: (p: { audio: ArrayBuffer; mimeType: string }) => Promise<{ ok: boolean; text?: string; error?: string }>
  externalSkillsStatus: () => Promise<ExternalSkillsStatusResult>
  officeKit: (req?: { refresh?: boolean }) => Promise<{ ok: boolean; kit?: OfficeKitStatus; error?: string }>
  importExternalSkills: () => Promise<{ ok: boolean; result?: ExternalSkillsImportResult; error?: string }>
  pickApp: () => Promise<{ name: string; bundleId?: string } | null>
  providerSave: (p: { provider: string; active?: string; base_url?: string; label?: string; protocol?: string; models?: Record<string, number>; max_tokens?: Record<string, number>; input_types?: Record<string, string[]>; openai_compat?: { minimal?: boolean; base_path?: string; reasoning_effort?: boolean; max_completion_tokens?: boolean; stream_usage?: boolean; tools?: boolean }; auth_type?: 'api_key' | 'oauth'; usage_input_includes_cache?: boolean | null; cache_ttl_1h?: boolean | null; api_key?: string | null }) => Promise<{ ok: boolean; hasKey?: boolean; error?: string }>
  providerKeyStatus: (provider: string) => Promise<boolean>
  providerKey: (provider: string) => Promise<string>
  providerCopyKey: (p: { from: string; to: string }) => Promise<{ ok: boolean; copied?: boolean; error?: string }>
  mcpSave: (servers: Record<string, MCPServerCfg>) => Promise<{ ok: boolean; error?: string }>
  fsList: (dir: string) => Promise<{ ok: boolean; path: string; entries: { name: string; path: string; isDir: boolean; size?: number }[]; error?: string }>
  fsReadRef: (req: { path: string; workspace: string }) => Promise<{ ok: boolean; content?: string; error?: string }>
  fsReadImage: (req: { path: string; workspace: string }) => Promise<{ ok: boolean; dataUrl?: string; mime?: string; error?: string }>
  fsReadBinary: (req: { path: string; workspace: string }) => Promise<{ ok: boolean; dataUrl?: string; mime?: string; error?: string }>
  fsStat: (p: string) => Promise<{ ok: boolean; size?: number; isFile?: boolean; error?: string }>
  pickFsFile: (opts?: { multi?: boolean; filters?: { name: string; extensions: string[] }[] }) => Promise<string | null | string[]>
  pickFsDir: () => Promise<string | null>
  // 拖拽/选择得到的 File → 磁盘路径（JS 构造的 File 返回空串）
  getPathForFile: (file: File) => string
  // —— 产物管理页（§14.15，线格式见文件顶部 Artifact*Wire）——
  artifactList: (req: { workspace?: string; q?: string; type?: string; sort?: ArtifactSortWire; cursor?: string; limit?: number }) => Promise<ArtifactListReplyWire>
  artifactGet: (req: { workspace?: string; id: string; version?: number }) => Promise<ArtifactGetReplyWire>
  artifactPreview: (req: { workspace: string; id: string; version?: number; entry?: string; session_id?: string }) => Promise<ArtifactPreviewReplyWire>
  artifactWhiteboardGet: (req: { workspace: string; id: string; version?: number }) => Promise<ArtifactWhiteboardGetReplyWire>
  artifactWhiteboardSave: (req: { workspace: string; id: string; baseVersion?: number; scene: Record<string, unknown> }) => Promise<ArtifactWhiteboardSaveReplyWire>
  artifactBoardGet: (req: { workspace: string; id: string; version?: number }) => Promise<ArtifactBoardGetReplyWire>
  artifactBoardSave: (req: { workspace: string; id: string; baseVersion?: number; board: Record<string, unknown> }) => Promise<ArtifactBoardSaveReplyWire>
  artifactBoardDuplicate: (req: { workspace: string; id: string; board?: Record<string, unknown>; title?: string; entry?: string }) => Promise<ArtifactBoardDuplicateReplyWire>
  artifactBoardCreate: (req: { workspace: string; title?: string; board?: Record<string, unknown> }) => Promise<ArtifactBoardCreateReplyWire>
  artifactEvaluate: (req: { srcPath: string; sid?: string; expr: string; timeoutMs?: number }) => Promise<ArtifactEvalReplyWire>
  artifactCapture: (req: { srcPath: string; sid?: string; fullPage?: boolean; rect?: { x: number; y: number; width: number; height: number } }) => Promise<ArtifactCaptureReplyWire>
  artifactDesignApply: (req: { workspace: string; id: string; base_version: number; ops: ArtifactDesignOpWire[]; session_id?: string }) => Promise<ArtifactDesignApplyReplyWire>
  artifactSelectionSet: (req: { session_id: string; workspace?: string; refs: Record<string, unknown>[]; replace?: boolean }) => Promise<ArtifactWriteReplyWire>
  artifactExport: (req: { workspace: string; id: string; version?: number; format: string }) => Promise<ArtifactExportReplyWire>
  /** Board 导出（P1-8）：json / png / pdf；路径由主进程决定。 */
  boardExport: (req: BoardExportRequestWire) => Promise<BoardExportReplyWire>
  artifactCover: (req: { workspace: string; id: string; version?: number; force?: boolean }) => Promise<ArtifactCoverReplyWire>
  /** 画布整页快照（见 ArtifactSnapshotRequestWire 的注释；失败是 {code, message}）。 */
  artifactSnapshot: (req: ArtifactSnapshotRequestWire) => Promise<ArtifactSnapshotReplyWire>
  artifactSnapshotBatch: (req: ArtifactSnapshotBatchRequestWire) => Promise<ArtifactSnapshotBatchReplyWire>
  artifactSnapshotGc: (req: { workspace: string; budgetBytes?: number }) => Promise<ArtifactSnapshotGcReplyWire>
  // 画布单 hot live（P1-A）：四条命令 + 一条只读诊断 + 一条事件订阅。
  renderOpen: (req: RenderOpenRequestWire) => Promise<RenderOpenReplyWire>
  renderRect: (req: { sessionId: string; rect: RenderRectWire; seq?: number; visible?: boolean }) => Promise<RenderRectReplyWire>
  renderHide: (req: { sessionId: string; reason?: string }) => Promise<{ ok: boolean; state?: RenderStateWire; code?: string; message?: string }>
  renderClose: (req: { sessionId: string }) => Promise<{ ok: boolean; closed?: boolean; code?: string; message?: string }>
  renderStatus: () => Promise<Record<string, unknown>>
  onRenderState: (cb: (ev: RenderStateEventWire) => void) => () => void
  artifactRename: (req: { workspace: string; id: string; title: string }) => Promise<ArtifactWriteReplyWire>
  artifactDelete: (req: { workspace: string; id: string; deleteFiles?: boolean }) => Promise<ArtifactWriteReplyWire>
  artifactCaptureCover: (req: { entryPath: string; outPath: string; width?: number; height?: number }) => Promise<{ ok: boolean; path?: string; bytes?: number; width?: number; height?: number; mime?: string; error?: string }>
  applyTheme: (theme: string) => Promise<{ ok: boolean }>
  embedShow: (p: { url?: string; rect?: { x: number; y: number; width: number; height: number } }) => Promise<{ ok: boolean; error?: string; state?: unknown }>
  embedResize: (rect: { x: number; y: number; width: number; height: number }) => Promise<{ ok: boolean }>
  embedHide: () => Promise<{ ok: boolean }>
  embedCommand: (p: { method: string; params?: unknown }) => Promise<{ ok: boolean; result?: unknown; error?: string }>
  embedStatus: () => Promise<unknown>
  embedDebuggerProxy: () => Promise<{ ok: boolean; endpoint?: string; port?: number; error?: string }>
  embedDebuggerProxyStop: () => Promise<{ ok: boolean }>
  embedNavigate: (url: string) => Promise<{ ok: boolean; error?: string }>
  embedBack: () => Promise<{ ok: boolean }>
  embedForward: () => Promise<{ ok: boolean }>
  embedReload: () => Promise<{ ok: boolean }>
  // 本地文件动作（Artifacts 产出卡片）
  openPath: (p: string) => Promise<{ ok: boolean; error?: string }>
  showItemInFolder: (p: string) => Promise<{ ok: boolean; error?: string }>
  onEmbedNav: (cb: (state: unknown) => void) => () => void
  onEmbedAiAction: (cb: (action: unknown) => void) => () => void
  embedOpenTarget: (url: string, opts?: { sid?: string; activate?: boolean; srcPath?: string }) => Promise<{ ok: boolean; error?: string; state?: unknown }>
  embedSetSession: (sid: string) => Promise<{ ok: boolean; error?: string; state?: unknown }>
  embedActivate: (id: string) => Promise<{ ok: boolean; error?: string }>
  embedCloseTarget: (id: string) => Promise<{ ok: boolean; error?: string }>
  embedSetBusySids: (sids: string[]) => Promise<{ ok: boolean }>
  // 刷新/导航**指定**标签（不是激活视图）；命中已有预览标签时由 store 调用
  embedReloadTarget: (id: string) => Promise<{ ok: boolean; error?: string }>
  embedNavigateTarget: (id: string, url: string) => Promise<{ ok: boolean; error?: string }>
  onEvent: (cb: (payload: string | { lines: string[] }) => void) => () => void
  onExit: (cb: (info: BridgeExitInfo) => void) => () => void
  // 插件 ↔ Agent 的独立通道（P1b2，§6.6）。**只给已 claim 的宿主**：插件侧拿不到这三个。
  surfaceAgentToken: (id: string) => Promise<{ ok: boolean; token?: string; reason?: string }>
  surfaceAgent: (p: { token: string; name: string; args?: unknown }) => Promise<{ ok: boolean; reason?: string; data?: unknown }>
  onSurfaceAgentEvent: (cb: (p: SurfaceAgentEventPayload) => void) => () => void
  pluginAppOpen: (p: { key: string; pluginId: string; url: string; webUrl?: string; events: string[]; commands: string[]; start?: { command: string; args?: string[]; cwd?: string; env?: Record<string, string>; health?: string; timeoutMs?: number }; permissions?: string[] }) => Promise<{ ok: boolean; error?: string }>
  pluginAppShow: (p: { key: string; rect: { x: number; y: number; width: number; height: number } }) => Promise<{ ok: boolean; error?: string }>
  pluginAppHide: (key: string) => Promise<{ ok: boolean }>
  pluginAppClose: (key: string) => Promise<{ ok: boolean }>
  pluginAppClosePlugin: (pluginId: string) => Promise<{ ok: boolean }>
  onPluginAppStatus: (cb: (s: PluginAppStatusWire) => void) => () => void
  onPluginAppHostCommand: (cb: (req: PluginHostRequestWire) => void) => () => void
  pluginAppHostReply: (p: { id: number; reply: { ok: boolean; reason?: string; data?: unknown } }) => void
  pluginAppEvent: (p: { pluginId: string; type: string; event: unknown }) => void
  // hub:// 深链（P4-02）：返回取消订阅。
  onHubDeepLink: (cb: (url: string) => void) => () => void
  hubTakeDeepLinks: () => Promise<string[]>
  // 内存压力信号（主进程轮询系统内存推来；见 electron/main.ts 的 startMemPressureWatch）
  onMemPressure: (cb: (p: { free: number; total: number; swapFree: number; swapTotal: number }) => void) => () => void
}

declare global {
  interface Window {
    /** 宿主唯一可见的 preload 面：一次性交接（第二次调用返回 null）。 */
    __haiClaimHostApi: () => HostApi | null
  }
}
