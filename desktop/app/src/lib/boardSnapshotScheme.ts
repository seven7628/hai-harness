// 画布快照的配色（light / dark）。
//
// 为什么需要它：整页快照是在一个**离屏窗口**里渲染的，页面里的 `prefers-color-scheme`
// 不会自己跟应用主题走。主进程的 `artifact:snapshot` 接受 `scheme`，缓存键里也有它
//（计划 §2.5 的 RenderKeyParts / §4.6.3），所以两侧必须用同一个值。
//
// 取值口径与 App.tsx 的 applyTheme 一致：settings.theme 的 light/dark/system，
// system 解析成系统偏好。读 store 而不是 <html data-theme>，是因为后者在 system
// 变化时只改属性、不触发 React 渲染，组件拿不到 refresh 的时机。
import { useEffect, useState } from 'react'
import { useAppStore } from '../store/useAppStore'

export type SnapshotScheme = 'light' | 'dark'

function systemPrefersDark(): boolean {
  try {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return true
    return window.matchMedia('(prefers-color-scheme: dark)').matches
  } catch {
    // 应用默认主题是深色（index.css 的 :root）。读不到系统偏好时跟默认走，
    // 而不是猜一个亮色 —— 那会让同一块板上快照与画布底色对不上。
    return true
  }
}

/** 当前生效主题 → 快照 scheme。store 里没有 settings（Node 测试）时按默认深色。 */
export function snapshotSchemeNow(): SnapshotScheme {
  const pref = useAppStore.getState().settings?.theme
  if (pref === 'light') return 'light'
  if (pref === 'dark') return 'dark'
  return systemPrefersDark() ? 'dark' : 'light'
}

/**
 * 组件用：主题偏好（含 system 下的系统切换）实时跟随。
 *
 * 只订阅 settings.theme 这一个值：偏好变化 → 重算；system 时再挂一条 matchMedia。
 * 快照键含 scheme，所以切换主题会让节点按新键重新取图，旧图留在缓存里（切回去不用重截）。
 */
export function useSnapshotScheme(): SnapshotScheme {
  const pref = useAppStore((s) => s.settings.theme)
  const [dark, setDark] = useState(systemPrefersDark)
  useEffect(() => {
    if (pref !== 'system' || typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(prefers-color-scheme: dark)')
    const on = (): void => setDark(mq.matches)
    on()
    mq.addEventListener('change', on)
    return () => mq.removeEventListener('change', on)
  }, [pref])
  if (pref === 'light') return 'light'
  if (pref === 'dark') return 'dark'
  return dark ? 'dark' : 'light'
}
