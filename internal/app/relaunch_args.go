package app

import "strings"

// buildRestartArgs clones the original CLI arguments and appends -no-browser
// if not already specified, so an auto-restarted server does not open a duplicate browser tab.
func buildRestartArgs(origArgs []string) []string {
	out := make([]string, 0, len(origArgs)+1)
	hasNoBrowser := false
	for _, arg := range origArgs {
		out = append(out, arg)
		trimmed := strings.TrimSpace(arg)
		if trimmed == "-no-browser" || trimmed == "--no-browser" ||
			strings.HasPrefix(trimmed, "-no-browser=") ||
			strings.HasPrefix(trimmed, "--no-browser=") {
			hasNoBrowser = true
		}
	}
	if !hasNoBrowser {
		out = append(out, "-no-browser")
	}
	return out
}
