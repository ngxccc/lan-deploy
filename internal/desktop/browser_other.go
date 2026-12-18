//go:build !windows

package desktop

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

// LaunchedByDoubleClick always returns false on non-Windows platforms.
func LaunchedByDoubleClick() bool { return false }

// IsConsoleVisible returns false on non-Windows platforms.
func IsConsoleVisible() bool { return false }

// SetConsoleVisible is a no-op on non-Windows platforms.
func SetConsoleVisible(bool) bool { return false }

// HasConsoleWindow returns false on non-Windows platforms.
func HasConsoleWindow() bool { return false }

// OpenAppWindow launches url in a standalone Chromium app window if available,
// falling back to xdg-open / open.
func OpenAppWindow(url string) (string, error) {
	candidates := unixBrowserCandidates()
	spec, ok := ResolveAppBrowser(url, candidates, fileExists)
	if ok {
		cmd := exec.Command(spec.Path, spec.Args...)
		if err := cmd.Start(); err == nil {
			go func() { _ = cmd.Wait() }()
			return spec.Name + " (--app)", nil
		}
	}
	if err := OpenDefaultBrowser(url); err != nil {
		return "", err
	}
	return "trình duyệt mặc định", nil
}

// OpenDefaultBrowser opens url using xdg-open (Linux) or open (macOS).
func OpenDefaultBrowser(url string) error {
	bin := "xdg-open"
	if runtime.GOOS == "darwin" {
		bin = "open"
	}
	cmd := exec.Command(bin, url)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("không thể mở trình duyệt bằng %s: %w", bin, err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// CopyToClipboard is only implemented natively on Windows.
func CopyToClipboard(string) error {
	return fmt.Errorf("copy clipboard chỉ hỗ trợ trên Windows")
}

func unixBrowserCandidates() []BrowserCandidate {
	bins := []struct {
		name string
		exe  string
	}{
		{"Microsoft Edge", "microsoft-edge"},
		{"Google Chrome", "google-chrome"},
		{"Chromium", "chromium"},
		{"Chromium", "chromium-browser"},
		{"Brave", "brave-browser"},
	}
	var out []BrowserCandidate
	for _, b := range bins {
		if p, err := exec.LookPath(b.exe); err == nil {
			out = append(out, BrowserCandidate{Name: b.name, Path: p})
		}
	}
	return out
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}
