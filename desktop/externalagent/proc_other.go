//go:build windows

package externalagent

import (
	"os"
	"os/exec"
)

// setProcGroup is a no-op on Windows (the host product is macOS-only).
func setProcGroup(cmd *exec.Cmd) {}

func terminateProcGroup(pid int) {
	if pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

func killProcGroup(pid int) {
	terminateProcGroup(pid)
}
