//go:build windows

package main

// surface_web_server_windows.go —— 插件服务的进程语义（Windows）。
//
// Windows 没有 POSIX 进程组：CreateProcess 的作业对象（Job Object）才能整树收尾，
// 这里不引那一层（桌面宿主目前只发 macOS/Linux）。用 Process.Kill 收父进程 ——
// 行为比 unix 弱，但**不假装**自己收干净了。

import (
	"os/exec"
	"time"
)

// surfaceWebSetProcGroup Windows 上没有等价物（见文件头）。
func surfaceWebSetProcGroup(cmd *exec.Cmd) {}

// surfaceWebKill 直接 Kill 进程，宽限期内等它退出。
func surfaceWebKill(p *surfaceWebProc) {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return
	}
	_ = p.cmd.Process.Kill()
	if p.done == nil {
		return
	}
	select {
	case <-p.done:
	case <-time.After(surfaceWebStopGrace):
	}
}
