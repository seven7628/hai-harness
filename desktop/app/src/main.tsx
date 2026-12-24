import React from 'react'
import ReactDOM from 'react-dom/client'
import './index.css'
import { bridge } from './lib/bridge'

const isPetWindow = typeof window !== 'undefined' && new URLSearchParams(window.location.search).has('pet')
if (isPetWindow) {
  document.documentElement.classList.add('pet-root')
  // 透明悬浮窗：PetApp + pet.css 是动态 import，在它到达之前 index.css 的
  // body 底色（深色主题下就是一块灰卡）已经画到窗口上了。这里的 inline 兜底
  // 先于任何样式表生效，窗口从第一帧起就是透明的（pet.css 负责后续规则）。
  document.documentElement.style.background = 'transparent'
  document.body.style.background = 'transparent'
  const preboot = document.createElement('style')
  preboot.textContent = 'body::before{content:none!important}'
  document.head.appendChild(preboot)
}

// TEMP-STARTUP：黑屏定位打点（renderer 侧时间轴，经 IPC 回传 main 写 electron-startup.log）
if (bridge) {
  document.body.classList.add('is-electron')
  bridge.startupMark('renderer-js-exec')
}

// 中文字体 JS 动态注入（首帧后异步加载，零阻塞——head 静态 link 会阻塞 module script）：
// Noto Serif SC / Nanum Brush Script / Zhi Mang Xing 分片按需，IBM Plex 已本地托管。
function injectCJKFonts(): void {
  const urls = [
    'https://fonts.googleapis.com/css2?family=Noto+Serif+SC:wght@500;600;700&display=swap',
    'https://fonts.googleapis.com/css2?family=Nanum+Brush+Script&family=Zhi+Mang+Xing&display=swap',
  ]
  for (const href of urls) {
    const link = document.createElement('link')
    link.rel = 'stylesheet'
    link.href = href
    document.head.appendChild(link)
  }
}

function markFirstFrame(): void {
  const desktop = bridge
  if (desktop) {
    requestAnimationFrame(() => {
      desktop.startupMark('renderer-first-frame')
      // 桌宠窗口不拉远程字体：它是常驻透明小窗，首帧和离线可用性优先。
      if (!isPetWindow) injectCJKFonts()
    })
  } else if (!isPetWindow) {
    injectCJKFonts()
  }
}

async function renderPet(): Promise<void> {
  const { default: PetApp } = await import('./pet/PetApp')
  ReactDOM.createRoot(document.getElementById('root')!).render(
    <React.StrictMode>
      <PetApp />
    </React.StrictMode>,
  )
  markFirstFrame()
}

async function renderMain(): Promise<void> {
  const [
    { default: App },
    { HostPanelsProvider },
    _builtin,
    { registerPluginAppHost },
    { PluginAppHost },
  ] = await Promise.all([
    import('./App'),
    import('./host/panels-desktop'),
    import('./surfaces/builtin'), // 注册内置 SurfaceProvider（副作用 import，必须早于首次渲染）
    import('./surfaces/plugin/loader'),
    import('./surfaces/plugin/webApp'),
  ])
  void _builtin
  // URL 型插件（2026-11）：把 store 依赖的渲染宿主注入 loader，避免
  // loader → webApp → store → loader 的运行期环（loader 只留 type-only 引用）。
  registerPluginAppHost(PluginAppHost)

  // 开发期验证钩子：把 store 暴露到 window（**仅 dev 构建**）。lab/ 下的浏览器断言
  // 需要在真应用里切档（密度/皮肤/会话）——这些是 store 上的动作，不是 DOM 属性；
  // 靠点设置页去切会把「验证一条规则」变成「走一遍 UI」。生产构建不含这段。
  if (import.meta.env.DEV) {
    void import('./store/useAppStore').then((m) => {
      const w = window as unknown as { __store?: unknown; __dispatch?: unknown; __hydrate?: unknown }
      w.__store = m.useAppStore
      // 恢复路径（checkpoint hydrate）也是验证入口：lab/ 要能构造「刷新时 run 还在跑」
      // 这种形态（live 位 + checkpoint 里 running 的顶层 run 节点），而不是只注入最终块。
      w.__hydrate = m.hydrateCheckpoint
      // 事件分发也是验证入口：lab/ 的断言要能构造「事件顺序」这类场景
      //（例如运行中插话的 injected 位、子 agent 摘离的任务），而不是只注入最终块。
      w.__dispatch = m.dispatchEvent
      // Hub store 也是验证入口：发送失败记录（failed 的 clientMsgId / 目标）不是 DOM 属性，
      // 浏览器回归要断言「重试沿用首发 cid」「群失败有重试」时只能从这里读（见
      // scripts/shoot-hub-failures.mjs）。同样只在 dev 构建存在。
      void import('./hub/useHubStore').then((m) => {
        ;(w as unknown as Record<string, unknown>).__hub = m.useHubStore
      })
      // markdown 解析缓存（第 2 步）的观测口：切会话/刷新复用的就是它，量内存要用
      void import('./lib/mdPipeline').then((p) => {
        ;(w as unknown as Record<string, unknown>).__mdCache = { stats: p.mdCacheStats, clear: p.clearMdCache }
      })
    })
  }

  ReactDOM.createRoot(document.getElementById('root')!).render(
    <React.StrictMode>
      {/* Host seam：Hub 组件不再直接读 useAppStore 的 6 个值（手机复用同一条缝）。 */}
      <HostPanelsProvider>
        <App />
      </HostPanelsProvider>
    </React.StrictMode>,
  )
  markFirstFrame()
}

void (isPetWindow ? renderPet() : renderMain())
