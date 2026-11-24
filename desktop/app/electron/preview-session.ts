// 预览内容的 Electron session partition（**唯一**事实源）。
//
// 为什么单独一个文件：cookie 是这条链路的鉴权方式（`desktop/bridge/preview_host.go`
// 的 `setViewCookie`：HttpOnly + SameSite=Strict + Path 精确到 `/<slug>/<id>/<v>/`），
// 而 cookie 属于 **session**。两条通道必须落在同一个 session 上：
//   · 右侧栏浏览器标签（`embed.ts`，`persist:gocode-browser`）；
//   · 画布的单 hot live 视图（`live-layer.ts`，P1）。
// 分成两个 partition 的话，画布 live 视图是一张「没有视图令牌」的空白页 —— 首跳能靠
// 路径签名进来，子资源与 SSE/选区全 403。计划 §4.8 原本要求独立 partition
// （`persist:gocode-artifact-live`），P1-A 先按「同 cookie」落地：独立 partition 需要
// 预览宿主把视图令牌通过 `session.cookies.set` 显式种进去，那是一条新增的凭据通道，
// 不该在一个 spike 里顺手加。
//
// 两个模块都从这里取常量，避免「改一处忘一处」——那种 bug 的表现是「浏览器标签能开、
// 画布 live 一直 403」，而日志里只有一行 bad signature。
export const PREVIEW_PARTITION = 'persist:gocode-browser'
