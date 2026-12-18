//go:build windows

package hostops

import (
	"context"
	"time"
)

const defaultFirewallTimeout = 15 * time.Second

func withFirewallTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultFirewallTimeout)
}

// EnsurePXEFirewallRules adds inbound Windows Defender Firewall rules for PXE/DHCP/TFTP/HTTP/Multicast.
func EnsurePXEFirewallRules(ctx context.Context, httpPort int) error {
	runCtx, cancel := withFirewallTimeout(ctx)
	defer cancel()
	return ApplyWindowsFirewallRules(runCtx, nil, StandardFirewallRules(httpPort, false))
}

// EnsureSMBFirewallRule adds the canonical inbound TCP 445 Windows Defender Firewall rule.
func EnsureSMBFirewallRule(ctx context.Context) error {
	runCtx, cancel := withFirewallTimeout(ctx)
	defer cancel()
	return ApplyWindowsFirewallRules(runCtx, nil, []FirewallRuleSpec{SMBFirewallRule()})
}

// EnsureRDPFirewallRule adds the canonical inbound TCP 3389 Windows Defender Firewall rule.
func EnsureRDPFirewallRule(ctx context.Context) error {
	runCtx, cancel := withFirewallTimeout(ctx)
	defer cancel()
	return ApplyWindowsFirewallRules(runCtx, nil, []FirewallRuleSpec{RDPFirewallRule()})
}

// RemoveAllFirewallRules removes all LanDeploy-* rules (including SMB).
func RemoveAllFirewallRules(ctx context.Context, httpPort int) error {
	runCtx, cancel := withFirewallTimeout(ctx)
	defer cancel()
	return RemoveWindowsFirewallRules(runCtx, nil, StandardFirewallRules(httpPort, true))
}
