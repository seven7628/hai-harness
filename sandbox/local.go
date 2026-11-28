package sandbox

// local.go：本地沙箱后端的**平台无关**入口（装配层只认这三个符号）。
//
// macOS ⇒ Seatbelt（sandbox-exec，系统自带）
// Linux ⇒ bubblewrap（bwrap，发行版包管理器可装；无 root、内核 namespace 实现）
// 其它   ⇒ 不可用（装配层降级 NoSandbox + sandbox_status 事件）
//
// 为什么要有这一层：改造前 bridge 直接调 sandbox.Available()/NewSeatbelt()，
// 于是 Linux 上 Available() 恒 false —— 每个会话、每个 Hub 智能体、每个插件
// 项目都静默落到 NoSandbox（只有进程组隔离，没有文件边界）。平台分发收在这里，
// 装配层（desktop/bridge）不再出现后端名字。

import (
	"fmt"
	"runtime"
)

// errBackendUnavailable 本平台没有可用的本地沙箱后端。
var errBackendUnavailable = fmt.Errorf("sandbox: 当前平台（%s）没有可用的本地沙箱后端", runtime.GOOS)

// UnavailableReason 本平台后端不可用时的**可读原因 + 安装指引**（sandbox_status 事件用）。
//
// 为什么要单独一句话：用户明明开着「系统沙箱」，却因为少装一个包而静默落到
// NoSandbox —— 这是最难排查的一类「安全能力看起来在工作、实际没有」。事件里必须
// 说清是哪一层缺了、怎么补。
func UnavailableReason() string {
	switch runtime.GOOS {
	case "darwin":
		return "未找到 sandbox-exec（macOS 系统自带；被移除或 PATH 异常）"
	case "linux":
		return "未找到 bubblewrap（bwrap）。Linux 沙箱依赖它：apt install bubblewrap / dnf install bubblewrap / pacman -S bubblewrap；装好后自动启用"
	default:
		return "当前平台没有本地沙箱后端"
	}
}
