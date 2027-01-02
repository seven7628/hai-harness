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

/** 应用自更新（2026-12-16）：与 electron/updater.ts / src/transport/types.ts 的 UpdateCheckResult 同构。 */
export interface UpdateReleaseInfoWire {
  version: string
  tag: string
  name?: string
  notes?: string
  publishedAt?: string
  htmlUrl?: string
}
export interface UpdateAssetWire {
  name: string
  size: number
  url: string
  sha256?: string
}
export interface UpdateCheckResultWire {
  ok: boolean
  code?: string
  error?: string
  current: string
  latest?: string
  hasUpdate?: boolean
  releaseBehind?: boolean
  release?: UpdateReleaseInfoWire
  asset?: UpdateAssetWire
  canInstall?: boolean
  installBlock?: 'dev_build' | 'unsupported_platform' | 'missing_asset'
  installBlockDetail?: string
}
export interface UpdateOpResultWire {
  ok: boolean
  code?: string
  error?: string
  path?: string
  size?: number
  sha256?: string
}
export interface UpdateProgressWire {
  phase: 'downloading' | 'verifying' | 'extracting' | 'installing'
  received?: number
  total?: number
  pct?: number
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
  quotes?: { title: string; text: string; comment?: string }[]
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
  // 桌宠悬浮窗：显示/隐藏/尺寸/拖拽/可见性通知（主窗口 → 主进程 → 桌宠窗口）。
  petToggle: () => ipcRenderer.invoke('pet:toggle') as Promise<{ ok: boolean; open?: boolean; error?: string }>,
  petHide: () => ipcRenderer.invoke('pet:hide') as Promise<{ ok: boolean; open?: boolean; error?: string }>,
  petSetSize: (p: { width: number; height: number }) => ipcRenderer.invoke('pet:set-size', p) as Promise<{ ok: boolean }>,
  petDragStart: (p: { x: number; y: number }) => { ipcRenderer.send('pet:drag-start', p) },
  petDragMove: (p: { x: number; y: number }) => { ipcRenderer.send('pet:drag-move', p) },
  petDragEnd: () => { ipcRenderer.send('pet:drag-end') },
  petSetIgnoreMouse: (ignore: boolean) => { ipcRenderer.send('pet:set-ignore-mouse', ignore) },
  onPetVisibility: (cb: (p: { visible: boolean }) => void) => {
    const listener = (_e: unknown, p: { visible: boolean }) => cb(p)
    ipcRenderer.on('pet:visibility', listener)
    return () => ipcRenderer.removeListener('pet:visibility', listener)
  },
  // 实时语音传输所有权：同一 voice.global 会话只允许一个窗口持有 WS/麦克风。
  voiceClaimOwner: () => ipcRenderer.invoke('voice:claim-owner') as Promise<{ ok: boolean; owner?: boolean; error?: string }>,
  voiceReleaseOwner: () => ipcRenderer.invoke('voice:release-owner') as Promise<{ ok: boolean }>,
  onVoiceOwnerLost: (cb: () => void) => {
    const listener = () => cb()
    ipcRenderer.on('voice:owner-lost', listener)
    return () => ipcRenderer.removeListener('voice:owner-lost', listener)
  },
  settingsGet: () => ipcRenderer.invoke('settings:get') as Promise<AppSettings>,
  settingsSet: (patch: Partial<AppSettings>) => ipcRenderer.invoke('settings:set', patch) as Promise<{ ok: boolean; error?: string; settings?: AppSettings }>,
  // 输入历史：主进程写 ~/.go-code/input-history.json（跨重启/可备份；不再只靠 localStorage）
  inputHistoryGet: (p: { scope: string }) => ipcRenderer.invoke('input-history:get', p) as Promise<{ ok: boolean; items?: InputHistoryWireItem[]; error?: string }>,
  inputHistorySet: (p: { scope: string; items: InputHistoryWireItem[] }) => ipcRenderer.invoke('input-history:set', p) as Promise<{ ok: boolean; items?: InputHistoryWireItem[]; error?: string }>,
  inputHistoryForget: (p: { prefix: string; subtree?: boolean }) => ipcRenderer.invoke('input-history:forget', p) as Promise<{ ok: boolean; error?: string }>,
  sttTranscribe: (p: { audio: ArrayBuffer; mimeType: string }) => ipcRenderer.invoke('stt:transcribe', p) as Promise<{ ok: boolean; text?: string; error?: string }>,
  externalSkillsStatus: () => ipcRenderer.invoke('external-skills:status') as Promise<ExternalSkillsStatusResult>,
  importExternalSkills: () => ipcRenderer.invoke('external-skills:import') as Promise<{ ok: boolean; result?: ExternalSkillsImportResult; error?: string }>,
  pickApp: () => ipcRenderer.invoke('app:pick') as Promise<{ name: string; bundleId?: string } | null>,
  egoInstall: () => ipcRenderer.invoke('ego:install') as Promise<{ ok: boolean; error?: string }>,
  // 启动已安装的 ego lite（已装未运行时用；open -a，无需 TCC 授权）
  egoLaunch: () => ipcRenderer.invoke('ego:launch') as Promise<{ ok: boolean; error?: string }>,
  // 应用自更新（2026-12-16）：检查 → 下载 → 安装三步；进度经 onUpdateProgress 事件回传。
  // 三条都只做转发 —— 版本比较、校验和、换包脚本全在 electron/updater.ts（纯 Node、有单测）。
  updateVersion: () => ipcRenderer.invoke('update:version') as Promise<string>,
  updateCheck: () => ipcRenderer.invoke('update:check') as Promise<UpdateCheckResultWire>,
  updateDownload: () => ipcRenderer.invoke('update:download') as Promise<UpdateOpResultWire>,
  updateInstall: () => ipcRenderer.invoke('update:install') as Promise<UpdateOpResultWire>,
  updateOpenRelease: () => ipcRenderer.invoke('update:open-release') as Promise<{ ok: boolean; error?: string }>,
  onUpdateProgress: (cb: (p: UpdateProgressWire) => void) => {
    const listener = (_e: unknown, p: UpdateProgressWire) => cb(p)
    ipcRenderer.on('update:progress', listener)
    return () => ipcRenderer.removeListener('update:progress', listener)
  },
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
    enabled: true,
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
    // P1：这个产物的对话放哪个会话（artifact = 专属会话 / owner = 产出它的会话）。
    sessionPick: (p: { artifactId: string; mode?: 'artifact' | 'owner'; title?: string; sessionId?: string }) =>
      ipcRenderer.invoke('platform:session-pick', p) as Promise<{ ok: boolean; code?: string; error?: string; data?: { sessionId: string; title: string; workspace: string; mode: string } }>,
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
  // Live widget 下载（`hai.download`）：主进程弹保存对话框写盘（≤8MB）。老主进程没有这条 → 渲染层降级 blob 下载。
  saveWidgetFile: (p: { name: string; mime: string; dataBase64: string }) =>
    ipcRenderer.invoke('widget:save-file', p) as Promise<{ ok: boolean; path?: string; error?: string }>,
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
  // Shell → 宿主「接住这次对话」：session（open/new）+ ask（评论面板求和）。
  | {
      type: 'session'
      tabId: string
      action: string
      artifactId: string
      title: string
      session: string
      workspace: string
      harness: string
      prompt: string
    }
  | { type: 'ask'; tabId: string; artifactId: string; title: string; session: string; workspace: string; text: string }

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
  importExternalSkills: () => Promise<{ ok: boolean; result?: ExternalSkillsImportResult; error?: string }>
  updateVersion: () => Promise<string>
  updateCheck: () => Promise<UpdateCheckResultWire>
  updateDownload: () => Promise<UpdateOpResultWire>
  updateInstall: () => Promise<UpdateOpResultWire>
  updateOpenRelease: () => Promise<{ ok: boolean; error?: string }>
  onUpdateProgress: (cb: (p: UpdateProgressWire) => void) => () => void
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
