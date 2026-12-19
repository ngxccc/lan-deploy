//go:build linux

package agent

import (
	"os"
	"syscall"
)

func kernelSyncAndPower(powerOff bool) error {
	syscall.Sync()
	cmd := syscall.LINUX_REBOOT_CMD_RESTART
	if powerOff {
		cmd = syscall.LINUX_REBOOT_CMD_POWER_OFF
	}
	if err := syscall.Reboot(cmd); err == nil {
		return nil
	} else {
		// Last-resort sysrq trigger in minimal initramfs environments.
		trigger := "b"
		if powerOff {
			trigger = "o"
		}
		if wErr := os.WriteFile("/proc/sysrq-trigger", []byte(trigger), 0o200); wErr == nil {
			return nil
		}
		return err
	}
}
