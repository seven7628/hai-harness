//go:build linux

package sandbox

// Available Linux：探测 bubblewrap（bwrap）是否存在。
//
// 只查 PATH（与 macOS 的 Available 同口径）：真正的可用性（内核允许
// unprivileged user namespace / 能挂 /proc）由 NewBwrap 的构造期探测验证，
// 失败时装配层降级 NoSandbox 并落 sandbox_status 事件。
func Available() bool { return bwrapAvailable() }

// BackendName 当前平台的本地沙箱后端名（日志/状态/诊断用）。
func BackendName() string { return "bubblewrap" }

// New 构造本平台本地沙箱后端（Linux = bubblewrap）。
func New(workspace string, opts ...Option) (Sandbox, error) {
	return NewBwrap(workspace, opts...)
}
