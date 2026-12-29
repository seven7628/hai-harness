//go:build !windows

package externalagent

import (
	"os/exec"
	"syscall"
)

// setProcGroup puts the child in its own process group (pgid == pid) so a
// shutdown can terminate the whole tree, not just the direct child.
func setProcGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func terminateProcGroup(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
}

func killProcGroup(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
