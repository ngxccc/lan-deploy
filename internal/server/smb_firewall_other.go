//go:build !windows

package server

// EnsureSMBFirewallRule is a no-op on non-Windows platforms.
func EnsureSMBFirewallRule() error {
	return nil
}
