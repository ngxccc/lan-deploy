//go:build !windows

package desktop

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
)

// OpenDefaultBrowser opens url using xdg-open (Linux) or open (macOS).
func OpenDefaultBrowser(url string) error {
	bin := "xdg-open"
	if runtime.GOOS == "darwin" {
		bin = "open"
	}
	cmd := exec.CommandContext(context.Background(), bin, url)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("không thể mở trình duyệt bằng %s: %w", bin, err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
