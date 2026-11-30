import type { EmbedRect } from '../lib/embedRect'

export type ArtifactSaved = 'saved' | 'saving' | 'unsaved' | 'reconnecting' | 'readonly' | null

export type PlatformEvent =
  | { type: 'status'; state: 'idle' | 'probing' | 'starting' | 'ready' | 'failed'; version?: string; error?: string }
  | { type: 'ready'; tabId: string; viewId: string }
  | { type: 'saved'; tabId: string; state: ArtifactSaved; leaveLosesWork: boolean }
  | { type: 'place'; tabId: string; hash: string }
  | { type: 'close'; tabId: string }
  | { type: 'error'; tabId: string; code: string; message: string }
  | { type: 'crashed'; tabId: string }
  /** 池满 LRU 淘汰：标签还在、视图没了；激活该标签时再开票加载。 */
  | { type: 'evicted'; tabId: string }
  | { type: 'library:changed' }
  // Agent host.open / 重连换票：没有 tabId，renderer 自己建/复用标签后 adopt。
  | { type: 'open'; artifactId: string; viewId: string; embedUrl: string; title?: string; session?: string }
  | { type: 'activate'; artifactId: string; viewId?: string; title?: string }
  | { type: 'reopen'; artifactId: string; viewId: string; oldViewId?: string; embedUrl: string; title?: string }
  | { type: 'disconnected' }
  | { type: 'connected' }
  // bridge 的系统提示（wake/adopt）：不进会话历史、不触发模型，只在 UI 里可见。
  | { type: 'notice'; kind: string; text: string; sessionId?: string; workspace?: string }
  // Shell 请宿主接住这次对话（此前这些事件被 IPC 静默丢弃 → 「Ask HAI 点了没反应」）：
  //   session + action=open  → 打开产物 owner 的会话（Ask HAI 按钮）
  //   session + action=new   → 新建会话，prompt 作第一条消息（空产物页「Start a session」）
  //   ask                    → 评论面板求和：打开会话看回复
  // session/workspace 由 bridge 补齐（Shell 只知道意图，不知道会话在哪个工作区）。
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

export interface PlatformOpenInput {
  tabId: string
  artifactId: string
  placement?: 'panel' | 'workspace'
  rect?: EmbedRect
}

export interface PlatformOpenResult {
  tabId: string
  viewId: string
  title: string
  type?: string
}

export interface PlatformReply<T = undefined> {
  ok: boolean
  code?: string
  error?: string
  data?: T
}

/** Renderer 侧的平台端口；RightPanel 注入，组件不直接碰 preload。 */
export interface PlatformApi {
  enabled: boolean
  status: () => Promise<PlatformReply<{ state: string; version?: string; error?: string }>>
  open: (p: PlatformOpenInput) => Promise<PlatformReply<PlatformOpenResult>>
  close: (p: { tabId: string; force?: boolean }) => Promise<PlatformReply>
  activate: (tabId: string) => Promise<PlatformReply>
  rect: (tabId: string, rect: EmbedRect) => Promise<PlatformReply>
  visible: (tabId: string, visible: boolean) => Promise<PlatformReply>
  reopen: (tabId: string) => Promise<PlatformReply<{ viewId?: string }>>
  /** 采用 daemon 已发起的 view（host.open/重连）：不再调 view.open，直接用它的 ticket。 */
  adopt: (p: { tabId: string; artifactId: string; viewId: string; embedUrl: string; title?: string }) => Promise<PlatformReply<{ viewId: string; title?: string }>>
  sessions: () => Promise<PlatformReply<{ items: PlatformSessionItem[]; live?: string[] }>>
  theme: (p: { scheme: 'dark' | 'light'; accent?: string; vars?: Record<string, string> }) => Promise<PlatformReply>
  libraryList: () => Promise<PlatformReply<{ items: LibraryItem[] }>>
  /**
   * 这个产物的对话放哪个会话（P1）：daemon 的 Ask/评论只投给产物 record 的 owner，
   * owner 就是创建它的会话。artifact = 建/复用产物专属会话并 adopt（daemon 改 owner）；
   * owner = 回到产出它的会话。
   */
  /**
   * 这个产物的对话放在哪个会话（也用于「Ask HAI」的目标选择）：
   *   artifact  建/复用产物专属会话并 adopt（唯一绑定，不能"基于产物再新建"）
   *   owner     回到产出它的会话（不抢 owner）
   *   session   把 sessionId 指定的已有会话认领成它的对话会话
   */
  sessionPick: (p: {
    artifactId: string
    mode?: 'artifact' | 'owner' | 'session'
    title?: string
    sessionId?: string
  }) => Promise<PlatformReply<{ sessionId: string; title: string; workspace: string; mode: string }>>
  onEvent: (cb: (e: PlatformEvent) => void) => () => void
}

/**
 * 平台 registry 的一项（`platform_sessions` 的数据源）：产物 ↔ 会话绑定。
 * 左栏「产物会话」组按它渲染；title 是**产物标题**（不是会话标题）。
 */
export interface PlatformSessionItem {
  artifactId: string
  key: string
  sessionId: string
  title: string
  type?: string
  root: string
  project?: string
  originSessionId?: string
}

export interface LibraryItem {
  id: string
  key: string
  title: string
  type: string
  typeTitle: string
  project: string | null
  root: string
  updatedAt: string
  contentAt: string | null
  version: number
  entry: string | null
  coverUrl: string | null
  folderMissing: boolean
  owner: { session: string; live: boolean } | null
}
