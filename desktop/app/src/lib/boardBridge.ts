/**
 * 产物标签 → Board 页面的单向桥。
 *
 * 为什么单开一个文件而不是塞进 `whiteboardBridge`：白板是 Slice 1 的兼容层，Board 是
 * Design Workbench 的文档层（计划 §3.8 的结论）。两者共享的只是"注册表"这个形状，
 * 不是同一份语义 —— 合在一起以后只会让兼容层继续长。
 *
 * 为什么需要桥：`useAppStore.openArtifactTab` 不能直接 import `useBoardStore` ——
 * Board store 依赖 `useAppStore`（读 workspace / openArtifactTab / setRightMaximized），
 * 直接互相 import 会形成模块环。这里只放 useAppStore → Board 的单向通知注册表
 *（请求打开 / 已发布 / 标签被关 / 面板改稿成功），两边都不依赖对方的 store。
 */
export interface BoardOpenRequest {
  /** 工作区绝对路径：board.json 的读写必须绑定工作区（版本库在 <ws>/.artifacts/）。 */
  workspace: string
  artifactId: string
  /** 打开的那一版（bridge 解析后的真值，不是用户请求的 0）。 */
  version: number
  /** 标签标题（产物标题或画板标题）。 */
  title?: string
  /** board.json 的工作区相对路径。 */
  entry: string
  /** 来源标签身份（artifact:<id>[@vN]），用于关闭后回到同一个标签。 */
  srcPath: string
}

type OpenHandler = (req: BoardOpenRequest) => void

let openHandler: OpenHandler | null = null

/** Board store 初始化时注册；返回注销函数（热更新/卸载用）。 */
export function setBoardOpenHandler(fn: OpenHandler): () => void {
  openHandler = fn
  return () => {
    if (openHandler === fn) openHandler = null
  }
}

/** openArtifactTab 识别到 type=board 时调用；没有注册者时返回 false（让调用方补 import）。 */
export function requestBoardOpen(req: BoardOpenRequest): boolean {
  if (!openHandler) return false
  openHandler(req)
  return true
}

type PublishedHandler = (artifactId: string, version: number) => void

let publishedHandler: PublishedHandler | null = null

/** Board store 注册：Agent 发布新版本后，节点引用要跟着推进（不重载整块板）。 */
export function setBoardPublishedHandler(fn: PublishedHandler): () => void {
  publishedHandler = fn
  return () => {
    if (publishedHandler === fn) publishedHandler = null
  }
}

/** useAppStore 的 artifact_published 分支调用；没有 Board 注册者时无副作用。 */
export function notifyBoardPublished(artifactId: string, version: number): void {
  if (!artifactId) return
  publishedHandler?.(artifactId, version)
}

// —— 标签关闭 → LiveView 回路（计划 §11 G3 / Q4）——
//
// 关掉 FocusView 的产物标签 = 回 Board（Q4），不是关板、不是留一块空面板。
// 这条信号必须从 useAppStore 出来（标签集合在那边），而 Board store 不能 import
// useAppStore 的反向模块（会成环）—— 与上面的发布通知同一套单向桥。
type TabClosedHandler = (srcPath: string) => void

let tabClosedHandler: TabClosedHandler | null = null

/** Board store 注册：产物标签被真关掉时，若它正是当前 live 会话的标签，会话要收尾。 */
export function setBoardTabClosedHandler(fn: TabClosedHandler): () => void {
  tabClosedHandler = fn
  return () => {
    if (tabClosedHandler === fn) tabClosedHandler = null
  }
}

/** closeTabNow 里对 web 标签调用（srcPath 为空的普通网页标签不会通知）。 */
export function notifyBoardTabClosed(srcPath: string): void {
  if (!srcPath) return
  tabClosedHandler?.(srcPath)
}

// —— 面板改稿成功 → 节点版本 rebase（计划 §4.2 规则 2 / A2）——
//
// 为什么不用广播（artifact_published）：广播分不清「用户自己在这块板上点的改稿」与
// 「别处/Agent 发布」，按广播写回就会把 pinned 节点偷偷推进（G4）。显式 rebase 只认
// 「带 nodeId 的发布路径」—— 面板路径靠 boardFocusBySrcPath 反查 nodeId，Ask 路径
// 已有 updateArtifactNodeVersion 的直接调用。
type NodeRebaseHandler = (srcPath: string, version: number) => void

let nodeRebaseHandler: NodeRebaseHandler | null = null

/** Board store 注册：面板改稿成功后按 srcPath 反查节点并 rebase 版本。 */
export function setBoardNodeRebaseHandler(fn: NodeRebaseHandler): () => void {
  nodeRebaseHandler = fn
  return () => {
    if (nodeRebaseHandler === fn) nodeRebaseHandler = null
  }
}

/** useAppStore 的 applyArtifactDesignOps 成功分支调用；没有 Board 注册者时无副作用。 */
export function notifyBoardNodeRebase(srcPath: string, version: number): void {
  if (!srcPath || !(version > 0)) return
  nodeRebaseHandler?.(srcPath, version)
}
