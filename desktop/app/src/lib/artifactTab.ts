// 产物预览标签的身份键（U1）。
//
// 为什么复用 **web 标签**的承载而不是新增 `kind:'artifact'`：预览内容来自本地 HTTP
// 预览宿主（签名 URL + 视图 Cookie + SSE reload），而"把这个 URL 摆到右栏"这件事
// 已经有一条成熟通路 —— Electron 的 WebContentsView 视图池（embedOpenTarget）+
// `syncWebTabs` 把池里的目标映射成标签。再建一个 kind 就要同时改：标签持久化、
// 视图池同步（non-web 分支）、原生视图显隐仲裁、关闭语义 —— 四处都与既有 web 通路
// 平行且容易分叉，收益只是标签栏换一个名字。
//
// 身份靠 srcPath（视图池去重与"刷新已有标签"都认它，见 store.openInBrowserTab 的注释）：
//   · `artifact:<id>`          —— 跟随 latest（点卡片默认走这条）
//   · `artifact:<id>@v<版本>`  —— 钉住某一版
// 两个键不同 ⇒ 同一产物的 latest 与 v3 可以并存（用户对照旧版时不互相顶掉）。
//
// 前缀用 `artifact:` 而不是路径：主进程按字符串比对 srcPath，普通路径永远拼不出这个
// 形状（不会与 "workspace/artifact..." 这类真实文件撞键）。

const PREFIX = 'artifact:'

/** 产物标签的 srcPath（视图池身份）。version 省略/<=0 = 跟随 latest。 */
export function artifactSrcPath(id: string, version?: number): string {
  const clean = (id ?? '').trim()
  if (!clean) return ''
  return version && version > 0 ? `${PREFIX}${clean}@v${version}` : `${PREFIX}${clean}`
}

/** 从 srcPath 认出这是产物标签（不是 → undefined）。用于标题/图标的身份分支。 */
export function artifactIdOfSrc(srcPath: string | undefined): { id: string; version?: number } | undefined {
  if (!srcPath || !srcPath.startsWith(PREFIX)) return undefined
  const rest = srcPath.slice(PREFIX.length)
  const at = rest.indexOf('@v')
  if (at < 0) return rest ? { id: rest } : undefined
  const id = rest.slice(0, at)
  const version = Number(rest.slice(at + 2))
  if (!id) return undefined
  return Number.isFinite(version) && version > 0 ? { id, version } : { id }
}
/**
 * 产物标签的显示名：`<标题> · v<版本>`。srcPath 不是产物标签 → undefined（调用方保留
 * 自己那套规则：file 的文件名、普通网页的页面标题，都不归这里管）。
 *
 * 标题的三级来源，顺序是刻意的：
 *  ① **当前产物列表里的 title**（`artifacts.items`）—— 用户改名后已开标签要跟着改。
 *     `artifactViewMeta` 是"打开那一刻"的快照，只认它标签就永远叫旧名字；
 *  ② `artifactViewMeta[srcPath].title` —— 列表还没拉到（重启恢复 / 别的会话 / 已删除）
 *     时的上次已知；
 *  ③ `fallback`（i18n 的 `artifacts.tab.title`）—— 什么都没记下时的「产物/Artifact」。
 *
 * 版本：meta 里的（预览回执的真实版本）> srcPath 里钉住的版本。**不从视图池的目标读**：
 * 那里的 title 是页面自己的 `<title>`，分不清 v2 与 v3。
 *
 * 纯函数（无 store、无 React）：单测直接喂字面量。界面侧唯一的调用点是 webSurface.title ——
 * 判定只有这一份，RightPanel 的 tabTitle 不另写一遍。
 */
export function artifactTabTitle(input: {
  srcPath: string | undefined
  /** 当前产物列表（`artifacts.items`）：只用到 id/title。 */
  items?: readonly { id: string; title?: string }[]
  /** 打开预览时写下的元数据（`artifactViewMeta[srcPath]`）。 */
  meta?: { title?: string; version?: number }
  fallback: string
}): string | undefined {
  const ident = artifactIdOfSrc(input.srcPath)
  if (!ident) return undefined
  const listed = input.items?.find((it) => it.id === ident.id)?.title?.trim()
  const name = listed || input.meta?.title?.trim() || input.fallback
  const version = input.meta?.version || ident.version
  return version ? `${name} · v${version}` : name
}

