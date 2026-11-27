package platform

import "os"

// Enabled 是平台适配层的总开关（P0_IMPL §1.4）。
//
// P0 默认 off：只有显式 `HAI_PLATFORM_V3=1` 才接线；P1 默认 on；P2 删除。
// bridge 在注册工具/转发命令前读它一次即可（不要在热路径里反复读 env）。
func Enabled() bool { return os.Getenv("HAI_PLATFORM_V3") == "1" }
