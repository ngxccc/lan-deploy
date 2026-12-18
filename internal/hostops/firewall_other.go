//go:build !windows

package hostops

import "context"

// EnsurePXEFirewallRules is a no-op on non-Windows platforms.
func EnsurePXEFirewallRules(_ context.Context, _ int) error {
	return nil
}

// EnsureSMBFirewallRule is a no-op on non-Windows platforms.
func EnsureSMBFirewallRule(_ context.Context) error {
	return nil
}

// EnsureRDPFirewallRule is a no-op on non-Windows platforms.
func EnsureRDPFirewallRule(_ context.Context) error {
	return nil
}

// RemoveAllFirewallRules is a no-op on non-Windows platforms.
func RemoveAllFirewallRules(_ context.Context, _ int) error {
	return nil
}
