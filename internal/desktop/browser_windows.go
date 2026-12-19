//go:build windows

package desktop

import (
	"fmt"
	"os/exec"
)

// OpenDefaultBrowser opens url in the user's configured default browser via rundll32 url.dll.
func OpenDefaultBrowser(url string) error {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("không thể mở trình duyệt mặc định: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
