//go:build !windows

package desktop

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"time"
)

const browserLaunchTimeout = 10 * time.Second

// OpenDefaultBrowser opens url using xdg-open (Linux) or open (macOS).
func OpenDefaultBrowser(url string) error {
	bin := "xdg-open"
	if runtime.GOOS == "darwin" {
		bin = "open"
	}
	ctx, cancel := context.WithTimeout(context.Background(), browserLaunchTimeout)
	cmd := exec.CommandContext(ctx, bin, url)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("không thể mở trình duyệt bằng %s: %w", bin, err)
	}
	go func() {
		defer cancel()
		_ = cmd.Wait()
	}()
	return nil
}
