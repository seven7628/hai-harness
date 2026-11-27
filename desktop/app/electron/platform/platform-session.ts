// 产物 Shell 的 Electron session partition（**唯一**事实源）。
//
// 为什么必须与浏览器预览（`persist:gocode-browser`，见 preview-session.ts）分开：
//   · 产物 Shell 是**第三方页面**（平台 daemon 提供的 `open-artifact://` shell），
//     它要的 cookie / localStorage / Cache 与用户上网浏览的那一套不该互相看见；
//   · 产物视图**不休眠**（休眠会丢编辑器状态），所以它的 session 生命周期比预览更长，
//     混用会让「关掉浏览器标签」顺手清掉产物的登录态；
//   · `hai-thumb://` 的封面缓存也要一个稳定 partition，否则每次重建视图都重新拉图。
//
// `persist:` 前缀是硬要求：没有它 Chromium 给的是内存 session，App 重启后 Shell 变回
// 未登录（用户看到的是「每次打开都要重新授权」）。
//
// 两个模块（artifact-view.ts 与后续的 library-index / IPC 层）都从这里取常量，
// 避免「改一处忘一处」——那种 bug 的表现是「一个入口能打开、另一个入口 403」。
export const OPEN_ARTIFACT_PARTITION = 'persist:open-artifact'
