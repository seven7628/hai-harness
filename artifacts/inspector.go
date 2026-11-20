package artifacts

// inspector.go —— 把页面侧 Inspector（inspector.js）编进二进制。
//
// 为什么用 go:embed 而不是在 Go 里拼字符串：Inspector 是完整的前端逻辑
// （手势优先级、Shadow DOM 覆盖层、payload 裁剪），写成 Go 字符串常量既没法
// `node --check`，也没法在编辑器里读；embed 是唯一"既是源文件、又零部署依赖"的形态。
//
// 为什么放在 artifacts 包而不是 desktop/bridge：embed 只能引用**本包目录**下的文件，
// 而 inspector.js 与注入器（htmlutil.go）是同一份契约的两半（路径 /__inspector.js、
// 属性 data-artifact/data-version/data-src-base、window.__HAI_ARTIFACT__），
// 放在一起才能让"改一半"变成一个编译期就能看见的 diff。

import _ "embed"

//go:embed inspector.js
var inspectorJS []byte

// InspectorScript 返回页面侧 Inspector 的源码。
//
// 返回切片是**共享**的（embed 的内容是只读常量）：调用方可以读，但不得就地修改——
// 需要改写就自己 copy。HTTP 响应路径直接 Write 它，零拷贝零分配。
func InspectorScript() []byte { return inspectorJS }
