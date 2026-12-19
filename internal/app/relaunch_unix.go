//go:build !windows

package app

import (
	"os"
	"syscall"
)

func relaunchSelf(exePath string, args []string) error {
	argv := make([]string, 0, len(args)+1)
	argv = append(argv, exePath)
	argv = append(argv, args...)
	return syscall.Exec(exePath, argv, os.Environ())
}
