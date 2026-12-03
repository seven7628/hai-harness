//go:build !windows

package main

// surface_web_server_unix.go —— 插件服务的进程组语义（非 Windows）。
//
// 为什么必须自成进程组：`node server.mjs` 会派生子进程（工具二进制、子 worker）。
// 只杀父进程留下的是「端口还占着、宿主以为杀干净了」的僵尸服务，下次 spawn 直接
// EADDRINUSE —— 而那会表现成「插件永远起不来」。杀整组才等于「这个服务没了」。

import (
	"os/exec"
	"syscall"
	"time"
)

// surfaceWebSetProcGroup 让子进程进自己的进程组（pgid == pid）。
func surfaceWebSetProcGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// surfaceWebKill 先 SIGTERM 整组，宽限期内没退就 SIGKILL 整组。
func surfaceWebKill(p *surfaceWebProc) {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return
	}
	pid := p.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if p.done == nil {
		return
	}
	select {
	case <-p.done:
	case <-time.After(surfaceWebStopGrace):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		select {
		case <-p.done:
		case <-time.After(surfaceWebStopGrace):
			// 连 SIGKILL 都不退：放弃等待（进程可能已僵死在不归我们管的父进程下）。
		}
	}
}
