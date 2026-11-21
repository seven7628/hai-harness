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
/** 产物标签的过期状态（E4）：标签钉住的版本 vs 该产物当前最新版。 */
export interface ArtifactTabStaleness {
  artifactId: string
  version: number
  latest: number
}

/**
 * 判断一个产物标签是否过期（钉住的版本 < 当前 latest）。
 *
 * 三个返回 undefined 的情形都是**刻意的**：
 *  · srcPath 不是产物标签（普通 web/文件预览）；
 *  · 标签跟随 latest（`artifact:<id>`，没有钉版本）——它永远是最新的；
 *  · 库里查不到这个产物（已删除/别的会话/列表还没拉）——此时说"过期"是瞎猜，
 *    真正失效会由预览宿主 404 暴露。
 *
 * 为什么不用 `artifacts.items` 里的 `versions` 判断"被回收"：列表只带 latest，
 * 判断"这一版还在不在"需要 `artifact_cmd_get`（一次 IPC）。过期横幅的价值在"一眼看到
 * 该不该刷新"，不该为它多打一次请求。
 */
export function artifactStalenessOf(
  srcPath: string | undefined,
  items: { id: string; latest: number }[] | undefined,
): ArtifactTabStaleness | undefined {
  const id = artifactIdOfSrc(srcPath)
  if (!id || !id.version) return undefined
  const hit = items?.find((it) => it.id === id.id)
  if (!hit || hit.latest <= 0 || hit.latest <= id.version) return undefined
  return { artifactId: id.id, version: id.version, latest: hit.latest }
}
