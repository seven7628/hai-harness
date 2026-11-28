//go:build !darwin

package sandbox

import (
	"context"
	"errors"
)

// errSeatbeltUnavailable Seatbelt 仅在 macOS 可用。
//
// Linux 不是「没有沙箱」，而是不走 Seatbelt：平台分发见 New()（Linux ⇒
// bubblewrap，见 bwrap_linux.go）。直接调 NewSeatbelt 的旧代码在 Linux 上
// 会拿到本错误（提示改用 New）。
var errSeatbeltUnavailable = errors.New("sandbox: Seatbelt 沙箱仅 macOS 可用（Linux 请用 sandbox.New，后端为 bubblewrap）")

// NewSeatbelt 非 darwin 不可用（返回错误，装配方据此降级 NoSandbox）。
//
// 装配层不应直接调用本函数 —— 用 New() 走平台分发。
func NewSeatbelt(workspace string, opts ...Option) (*Seatbelt, error) {
	return nil, errSeatbeltUnavailable
}

// Run 防御性实现（构造不会成功，正常不可达）。
func (s *Seatbelt) Run(ctx context.Context, spec ExecSpec) (string, error) {
	return "", errSeatbeltUnavailable
}

// StartBackground 防御性实现（构造不会成功，正常不可达）。
//
// 注意：非 macOS 上**不使用** Seatbelt 后端（装配层走 New()：Linux ⇒
// bubblewrap，其它 ⇒ NoSandbox）⇒ 后台能力由对应后端提供 ⇒ 用户可见行为一致。
func (s *Seatbelt) StartBackground(ctx context.Context, spec ExecSpec) (BackgroundProc, error) {
	return nil, errSeatbeltUnavailable
}
