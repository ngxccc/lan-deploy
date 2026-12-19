//go:build !linux

package agent

import "errors"

func kernelSyncAndPower(_ bool) error {
	return errors.New("kernel reboot syscall is only supported on Linux")
}
