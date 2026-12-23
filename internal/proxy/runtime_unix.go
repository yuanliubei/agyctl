//go:build !windows

package proxy

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func isManagedProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return false
	}
	// 二次核验进程命令行包含 mihomo，防止 PID 复用误判。
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return true
	}
	cmdLine := strings.ToLower(strings.TrimSpace(string(out)))
	if cmdLine == "" {
		return false
	}
	return strings.Contains(cmdLine, "mihomo") || strings.Contains(cmdLine, "clash")
}

func terminateProcess(pid int) error {
	if !isManagedProcessAlive(pid) {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGTERM)
}
