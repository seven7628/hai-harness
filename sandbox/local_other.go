//go:build !darwin && !linux

package sandbox

// Available 其它平台（Windows 等）：没有本地沙箱后端 ⇒ 恒 false。
func Available() bool { return false }

// BackendName 当前平台没有本地沙箱后端。
func BackendName() string { return "none" }

// New 其它平台：返回不可用错误（装配层据此降级 NoSandbox + 可见警告）。
func New(workspace string, opts ...Option) (Sandbox, error) {
	return nil, errBackendUnavailable
}
