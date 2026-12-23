//go:build windows

package proxy

import (
	"os"
	"os/exec"
)

func detachProcess(cmd *exec.Cmd) {}

func isManagedProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	return err == nil && p != nil
}

func terminateProcess(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	return p.Kill()
}
