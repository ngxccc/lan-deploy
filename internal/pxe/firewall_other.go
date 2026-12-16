//go:build !windows

package pxe

// EnsureFirewallRules is a no-op on non-Windows platforms.
func EnsureFirewallRules(httpPort int) error {
	return nil
}

// RemoveFirewallRules is a no-op on non-Windows platforms.
func RemoveFirewallRules() error {
	return nil
}
