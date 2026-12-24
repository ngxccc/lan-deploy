//go:build windows

package app

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const createNewConsole = 0x00000010

var windowsRelaunchRetryDelays = []time.Duration{
	150 * time.Millisecond,
	300 * time.Millisecond,
	500 * time.Millisecond,
	750 * time.Millisecond,
	1000 * time.Millisecond,
}

// relaunchSelf starts the updated binary in a fresh independent console window so it survives
// the exiting parent process and detaches cleanly from inherited console handles.
// Retries briefly in case Windows Defender is still scanning the newly swapped executable.
func relaunchSelf(exePath string, args []string) error {
	wd, _ := os.Getwd()
	var lastErr error
	for attempt := 0; attempt <= len(windowsRelaunchRetryDelays); attempt++ {
		if attempt > 0 {
			time.Sleep(windowsRelaunchRetryDelays[attempt-1])
		}
		cmd := exec.CommandContext(context.Background(), exePath, args...)
		cmd.Dir = wd
		cmd.Env = os.Environ()
		cmd.SysProcAttr = &syscall.SysProcAttr{
			CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | createNewConsole,
		}
		err := cmd.Start()
		if err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}
