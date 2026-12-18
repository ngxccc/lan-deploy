//go:build !windows

package desktop

import "context"

// StartTray is a no-op on non-Windows platforms and returns ErrTrayUnavailable.
func StartTray(_ context.Context, _ TrayConfig) (<-chan struct{}, error) {
	done := make(chan struct{})
	close(done)
	return done, ErrTrayUnavailable
}
