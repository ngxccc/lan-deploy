//go:build !windows

package winagent

import (
	"context"
	"errors"
	"io"
	"runtime"
)

func runAsWindowsService(_ context.Context, _ func(context.Context) error) error {
	return errors.New("Windows Service chỉ hỗ trợ trên Windows")
}

func installWindowsService(_, _ string, _ io.Writer) error {
	return errors.New("cài đặt Windows Service chỉ hỗ trợ trên Windows")
}

func uninstallWindowsService(_ string, _ io.Writer) error {
	return errors.New("gỡ bỏ Windows Service chỉ hỗ trợ trên Windows")
}

func scheduleDetachedUninstall(_ string) error {
	return nil
}

func triggerWindowsPowerAction(_ string) error {
	return errors.New("điều khiển nguồn Windows chỉ hỗ trợ trên Windows")
}

func collectPlatformModelAndOS() (string, string) {
	return "", runtime.GOOS
}
