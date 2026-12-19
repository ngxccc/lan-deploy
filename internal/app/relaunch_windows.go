//go:build windows

package app

import (
	"os"
	"os/exec"
)

func relaunchSelf(exePath string, args []string) error {
	cmd := exec.Command(exePath, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	return cmd.Start()
}
