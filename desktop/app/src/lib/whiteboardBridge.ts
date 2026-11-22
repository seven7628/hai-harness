/**
 * 产物标签 → 白板页面的单向桥。
 *
 * 为什么需要它：`useAppStore.openArtifactTab` 不能直接 import `useWhiteboardStore` ——
 * 白板 store 依赖 `useAppStore`（读 workspace / ask / setRightMaximized），直接互相
 * import 会形成模块环。这里只放一个「请求打开」的注册表，两边都不依赖对方的 store。
 */
export interface WhiteboardOpenRequest {
  /** 工作区绝对路径：白板读写 whiteboard.json 必须绑定工作区。 */
  workspace: string
  artifactId: string
  /** 打开的那一版（bridge 解析后的真值，不是用户请求的 0）。 */
  version: number
  /** 标签标题（产物标题或画板标题）。 */
  title?: string
  /** whiteboard.json 的工作区相对路径。 */
  entry: string
  /** 来源标签身份（artifact:<id>[@vN]），用于关闭后回到同一个标签。 */
  srcPath: string
}

type Handler = (req: WhiteboardOpenRequest) => void

let handler: Handler | null = null

/** 白板 store 初始化时注册；返回注销函数（热更新/卸载用）。 */
export function setWhiteboardOpenHandler(fn: Handler): () => void {
  handler = fn
  return () => {
    if (handler === fn) handler = null
  }
}

/** openArtifactTab 在识别到 type=whiteboard 时调用；没有注册者时静默失败（老 bundle）。 */
export function requestWhiteboardOpen(req: WhiteboardOpenRequest): boolean {
  if (!handler) return false
  handler(req)
  return true
}
type PublishedHandler = (artifactId: string, version: number) => void
let publishedHandler: PublishedHandler | null = null

/** 白板 store 注册：Agent 用 write_file + artifact_publish 改完后，页面要重载场景。 */
export function setWhiteboardPublishedHandler(fn: PublishedHandler): () => void {
  publishedHandler = fn
  return () => {
    if (publishedHandler === fn) publishedHandler = null
  }
}

/** useAppStore 的 artifact_published 分支调用；没有白板注册者时无副作用。 */
export function notifyWhiteboardPublished(artifactId: string, version: number): void {
  if (!artifactId) return
  publishedHandler?.(artifactId, version)
}
