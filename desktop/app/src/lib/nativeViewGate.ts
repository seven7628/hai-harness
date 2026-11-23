// 原生视图（WebContentsView）的「显示闸门」—— 纯逻辑，不碰 store / bridge / DOM。
//
// 为什么需要它：原生视图恒合成在窗口 DOM 之上（原生层级 > DOM，CSS z-index 压不住），所以
// 「什么时候可以把它显示出来」必须由渲染层逐帧裁决。裁决点有多个（WebTab 的建连与可见性
// effect、pdf 预览面板、插件 app 宿主），而**真正的坑是异步**：
//
//   const shown = await embedShow({ rect })   // ← IPC 在飞
//   // 这一帧用户进了全屏页（产物列表 / 设置 / 技能 …）
//   // resolve 回来时视图**已经显示**，而触发 hide 的那个 effect 早就跑过了
//
// 实测症状：进产物列表页后右栏预览仍然浮在列表上（用户 2026-11 报障）。只靠「状态变化时
// hide 一次」堵不住这个洞 —— hide 必须发生在 show **resolve 之后**，也就是这里。
//
// 三条口径：
//  ① 抑制生效时**不下发 show**，只下发 hide（幂等：抑制期间反复调用不会把视图点亮）；
//  ② show 的 Promise resolve 之后**再看一眼**抑制状态，变了就补一次 hide；
//  ③ hide 失败不改变结论（它是兜底动作，不该把调用方的错误路径搅乱）；show 抛错照样上抛
//    ——调用方（WebTab 建连）要能把「建连失败」显示成可重试的横幅。
//
// 可见性判定（"现在是全屏页/覆盖层吗"）不在这里：那是 store 的事，见 lib/uiOverlay.ts 的
// `nativeViewSuppressed()`。本模块只负责「按判定执行」，所以可以用假端口在 node 里逐帧钉住
// 竞态（见 nativeViewGate-test.ts）。
import type { EmbedRect } from './embedRect'

/** 显示一个原生视图所需的最小端口（生产实现 = bridge 的 embedShow/embedHide，测试 = 假端口）。 */
export interface NativeViewPort<T = unknown> {
  show: (rect?: EmbedRect) => Promise<T>
  hide: () => Promise<unknown> | void
}

export type ShowOutcome =
  /** 已下发 show，且 resolve 时仍未被抑制 —— 视图真的在显示。 */
  | 'shown'
  /** 抑制生效，根本没下发 show（只下发了一次 hide）。 */
  | 'blocked'
  /** 下发了 show，但 resolve 时抑制已生效 —— 已补一次 hide。 */
  | 'hidden-after-show'

export interface GuardedShow<T = unknown> {
  outcome: ShowOutcome
  /** show 的原始返回值（`blocked` 时为 undefined）；调用方用它判失败原因。 */
  result?: T
}

/**
 * 受闸门的 show。返回 `outcome` 让调用方能区分「真的显示」与「被拦下」，
 * 同时把 `result` 原样带回，不改变调用方对 `{ ok, error }` 的处理。
 */
export async function showNativeViewGuarded<T = unknown>(
  port: NativeViewPort<T>,
  suppressed: () => boolean,
  rect?: EmbedRect,
): Promise<GuardedShow<T>> {
  // hide 是兜底：失败不该让「视图到底该不该显示」这个判断变质。
  const hide = async (): Promise<void> => {
    try {
      await port.hide()
    } catch {
      /* 隐藏失败：没有更小的动作可做，调用方也不需要知道 */
    }
  }

  if (suppressed()) {
    // 抑制期间连「已经显示着的」也顺手收掉：这个函数在可见性 effect 里是常驻入口，
    // 顺手 hide 让「状态已经是隐藏」成为幂等结论，而不是依赖调用方记得先 hide。
    await hide()
    return { outcome: 'blocked' }
  }

  const result = await port.show(rect)

  // ② 竞态：show 在飞的时候进了全屏页。此刻视图已经是「显示」，必须补一次 hide ——
  // 否则它会一直浮在那上面，直到下一次有人碰可见性状态（可能永远没有）。
  if (suppressed()) {
    await hide()
    return { outcome: 'hidden-after-show', result }
  }
  return { outcome: 'shown', result }
}
