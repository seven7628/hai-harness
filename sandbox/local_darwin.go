//go:build darwin

package sandbox

import "os/exec"

// Available macOS：探测 sandbox-exec 是否存在（普通用户可用、无需 root）。
func Available() bool {
	_, err := exec.LookPath(seatbeltBin)
	return err == nil
}

// BackendName 当前平台的本地沙箱后端名（日志/状态/诊断用）。
func BackendName() string { return "seatbelt" }

// New 构造本平台本地沙箱后端（macOS = Seatbelt）。
//
// 装配层（desktop/bridge）只调用本函数：平台差异不收在装配点上。
func New(workspace string, opts ...Option) (Sandbox, error) {
	return NewSeatbelt(workspace, opts...)
}
