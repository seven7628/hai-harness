// web（内嵌浏览器）面板的 SurfaceProvider —— R06 C2 搬元数据（title/icon），C3 搬渲染。
//
// 为什么分两轮（03-code-plan §2.3）：渲染委派才是三条高风险真正出现的地方（原生 overlay 的
// 挂载时机、menuOpen/immersive 决定 embedHide、viewId/pageId 两套身份键空间）；而「注册 + 元数据」
// 出错的失败模式是 tsc/单测秒红。两类失败不该共用一个 commit —— bad-PR 时要能只回退渲染层。
//
// C3 起 render 真渲染组件本体（components/WebTab.tsx，自 RightPanel 逐字平移）。RightPanel 侧
// 仍保留 `?? <WebTab/>` 回退：provider 是副作用注册，只 import RightPanel 的探针页拿不到它。
//
// 身份判据不在这里：`isPendingWebTab / webTabKey / webUrlSnapshot` 已下沉 lib/webTab.ts（R06a）。
// 元数据只需要「这个标签此刻对应池里的哪个目标」这一条很窄的读法（见 liveTarget），
// 不要把任何身份判据在这里重写一遍 —— 两套判据分叉时最先坏的是恢复链路。
import type { ReactElement } from 'react'
import { BarChart, FileIcon, Globe, ImageIcon } from '../../components/icons'
import { WebTab } from '../../components/WebTab'
import { fileUrlToPath } from '../../lib/filePaths'
import { visualKindOf } from '../../lib/visualFile'
import { artifactIdOfSrc, artifactTabTitle } from '../../lib/artifactTab'
import { activePageIdOf, useAppStore } from '../../store/useAppStore'
import type { WebTabInstance } from '../../store/useAppStore'
import { registerSurface } from '../registry'
import type { SurfaceProvider } from '../types'

/** 标签标题：file:// → 文件名；否则 title → 主机名 → 原 URL。（自 RightPanel 逐字迁移） */
function tabLabel(url: string, title: string): string {
  if (url.startsWith('file://')) {
    const base = fileUrlToPath(url).split('/').filter(Boolean).pop()
    if (base) return base
  }
  if (title) return title
  try {
    return new URL(url).host || url
  } catch {
    return url
  }
}

/** 标签类型图标（与产出卡/文件栏共用 visualKindOf 这一事实源，避免两处漂移）。（自 RightPanel 逐字迁移） */
function tabIcon(url: string): ReactElement {
  switch (visualKindOf(fileUrlToPath(url) || url)) {
    case 'xlsx': return <BarChart size={12} />
    case 'image': return <ImageIcon size={12} />
    case 'pdf':
    case 'docx':
    case 'pptx': return <FileIcon size={12} />
    case 'browser': return <Globe size={12} />
    default: return /^https?:/.test(url) ? <Globe size={12} /> : <FileIcon size={12} />
  }
}

// 当前页的池目标：活标签靠 viewId 反查 embedNav.targets（**只有池里是新的** —— 页面导航后
// URL/标题先到池、后到标签快照）；待重建的恢复标签 viewId 为空 → 查不到 → 退化用标签自己的
// url 快照，否则重启后那一排标签会丢掉图标与名字。
//
// 为什么在这里 getState() 而不是让 RP 把 embedNav 传进来：SurfaceProvider 的 title/icon 签名
// 固定为 (tab, t) / (tab)（types.ts，C2 不动契约），而签名里没有 store。读 store 是**单向**依赖
// （builtin → store；store 侧只 import registry，从不 import 任何 builtin，PR-11 后仍然成立 ——
// 见 store 的 import 注释里那三行方向），且 RP 自己就订阅了同一字段
// （useAppStore((s) => s.embedNav)）—— 值一变 RP 必重渲染，本函数随即读到新值，不存在「读到旧值
// 却不重渲染」的窗口。
function liveTarget(tab: WebTabInstance) {
  return useAppStore.getState().embedNav?.targets?.find((x) => x.id === tab.viewId)
}

export const webSurface: SurfaceProvider<WebTabInstance> = {
  kind: 'web',
  namespace: 'builtin',
  group: 'content',
  order: 20,
  // 多实例：同一会话可以同时开多个网页（身份 = 池里的 viewId / pageId，由 store 维护），
  // 与 file 同类，不像 git 那样 singleton。
  singleton: false,
  allowDuplicate: true,
  scope: 'session',
  // heavy：一个 web 标签背后是一个真实的渲染进程（视图池上限 12，见 03 §2.3 不变量 1）。
  weight: 'heavy',
  capabilities: ['read', 'view'],
  // 原生宿主（R11c）：web 标签永远是宿主 —— 面板里就是一块 WebContentsView。
  // 待重建的恢复标签（viewId 为空、池里还没有视图）也照样返回 true，与 R11c 之前的
  // `activeTab?.kind === 'web'` 逐字同义：那一帧池里确实没有视图，hide 一次是幂等的空操作；
  // 而按 viewId 收窄会让「用户刚点开还没重建完」的那一帧既不 hide、又让旧视图继续浮着。
  nativeHost: () => true,
  title: (tab, t) => {
    // 平台产物标签（P0）：标题来自产物记录本身（打开/采用时写下的 tab.title），不读池里
    // 页面的 <title>/URL —— 首帧是 about:blank，Shell 的地址是 127.0.0.1:port/a/art_x，
    // 两条都会把标签叫成「about:blank」或一串端口。
    if (tab.artifactId) return tab.title?.trim() || tab.artifactId
    const tp = liveTarget(tab)
    // 产物标签（U1）：显示「产物标题 · vN」而不是页面的 <title>，也不显示 127.0.0.1:port。
    // 身份来自 srcPath，标题的三级优先级（当前 artifacts.items 的 title → 打开时写下的
    // artifactViewMeta → i18n 兜底）与版本口径都在 lib/artifactTab.ts 的 artifactTabTitle
    // 里 —— 这里只做**读**，不写状态：列表一变 RightPanel 就重渲（它订阅了 artifacts.items），
    // 本函数随即读到新标题，所以「改名后标签还叫旧名字」不会再出现。
    const srcPath = tp?.srcPath ?? tab.srcPath
    const st = useAppStore.getState()
    const label = artifactTabTitle({
      srcPath,
      items: st.artifacts.items,
      meta: st.artifactViewMeta[srcPath ?? ''],
      fallback: t('artifacts.tab.title'),
    })
    if (label) return label
    return tabLabel(tp?.url ?? tab.url ?? '', tp?.title ?? '') || t('rp.tab.web')
  },
  // 图标：PR-11 起 RightPanel 不再有本地 switch，这里是唯一真相。入参可省 —— ＋ 菜单与
  // 空态能力面板只列「能开什么」，没有实例，给通用 Globe（与旧 RP 的兜底字面一致）。
  icon: (tab) => {
    if (tab?.artifactId) return <FileIcon size={12} />
    const src = tab ? (liveTarget(tab)?.srcPath ?? tab.srcPath) : undefined
    // 产物标签统一用文件图标：它是"某个版本的产物"，不是外部站点（Globe 会误导）。
    if (artifactIdOfSrc(src)) return <FileIcon size={12} />
    return tab ? tabIcon(liveTarget(tab)?.url ?? tab.url ?? '') : <Globe size={12} />
  },
  // 打开时的默认实例（PR-11 起这是 makeTab('web') 的**唯一**来源）：池里认得出「当前激活的
  // 真实页面」就带上它的 viewId（新标签直接接在那一页上），认不出就是空 web 标签 ——
  // 后者交给 syncWebTabs 的收养分支（见 store 里 activePageIdOf 的注释）。
  defaultSpec: (s) => {
    const viewId = activePageIdOf(s)
    return { kind: 'web', ...(viewId ? { viewId } : {}) }
  },
  // C3：渲染委派。只传 { tab, scope } —— 组件里不再有 RP 专属 props（immersive 变内部 state，
  // panelVisible/menuOpen 从 store 读）。**不要**在这里加 key 或按 tab.id 分支：切 web 标签时
  // RightPanel 的元素类型与位置都不变，React 复用同一个 WebTab 实例（DOM 容器不重挂载），
  // 原生视图与页面状态才保得住；加 key = 每次切标签销毁重建 WebContentsView。
  render: ({ tab, scope }) => <WebTab tab={tab} scope={scope} />,
}

registerSurface(webSurface)
