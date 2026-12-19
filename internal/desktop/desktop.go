package desktop

import (
	"os"
	"strings"
)

// IsCIEnv reports whether common CI environment variables are active.
func IsCIEnv() bool {
	for _, key := range []string{"CI", "GITHUB_ACTIONS", "TF_BUILD"} {
		v := strings.TrimSpace(os.Getenv(key))
		if v != "" && !strings.EqualFold(v, "false") && v != "0" {
			return true
		}
	}
	return false
}

// ShouldOpenBrowser reports whether the server should automatically open the Web UI
// in the user's default browser on startup.
func ShouldOpenBrowser(noBrowser bool, goos string, isCI bool) bool {
	if noBrowser || isCI {
		return false
	}
	if strings.EqualFold(goos, "linux") {
		if strings.TrimSpace(os.Getenv("DISPLAY")) == "" && strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
			return false
		}
	}
	return true
}
