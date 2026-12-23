//go:build !windows

package cli

import "syscall"

func execReplace(bin string, args []string, env []string) error {
	argv := append([]string{bin}, args...)
	return syscall.Exec(bin, argv, env)
}
