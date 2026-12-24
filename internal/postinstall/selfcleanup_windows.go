//go:build windows

package postinstall

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

const (
	winDetachedProcess = 0x00000008
	winCreateNoWindow  = 0x08000000
)

func defaultScheduleSelfCleanup(baseDir string) error {
	cmd := exec.CommandContext(context.Background(), "cmd.exe")
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: winDetachedProcess | winCreateNoWindow,
		CmdLine:       buildDetachedSelfCleanupCmdLine(baseDir),
	}
	return cmd.Start()
}
