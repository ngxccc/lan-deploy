//go:build windows

package desktop

import (
	"context"
	"fmt"
	"os/exec"
	"time"
)

const browserLaunchTimeout = 10 * time.Second

// OpenDefaultBrowser opens url in the user's existing non-elevated default browser session.
// Launching explorer.exe hands off URL activation to the logged-in user's medium-integrity
// desktop shell even when lan-deploy.exe is running elevated as Administrator, so Chrome/Edge
// opens a new tab in the already-running browser profile instead of spawning an elevated blank window.
// Falls back to rundll32 url.dll when explorer.exe is unavailable (e.g. Windows Server Core).
func OpenDefaultBrowser(url string) error {
	if err := startDetached("explorer.exe", url); err == nil {
		return nil
	}
	if err := startDetached("rundll32", "url.dll,FileProtocolHandler", url); err != nil {
		return fmt.Errorf("không thể mở trình duyệt mặc định: %w", err)
	}
	return nil
}

func startDetached(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), browserLaunchTimeout)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	go func() {
		defer cancel()
		_ = cmd.Wait()
	}()
	return nil
}
