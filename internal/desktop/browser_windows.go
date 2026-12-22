//go:build windows

package desktop

import (
	"context"
	"fmt"
	"os/exec"
	"time"
)

const browserLaunchTimeout = 10 * time.Second

// OpenDefaultBrowser opens url in the user's configured default browser via rundll32 url.dll.
func OpenDefaultBrowser(url string) error {
	ctx, cancel := context.WithTimeout(context.Background(), browserLaunchTimeout)
	cmd := exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", url)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("không thể mở trình duyệt mặc định: %w", err)
	}
	go func() {
		defer cancel()
		_ = cmd.Wait()
	}()
	return nil
}
