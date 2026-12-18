//go:build windows

package server

import (
	"context"

	"lan-deploy/internal/hostops"
)

// EnsureSMBFirewallRule ensures inbound TCP port 445 is allowed under the canonical
// "LanDeploy-SMB-In" Windows Defender Firewall rule (and cleans up legacy rule names).
func EnsureSMBFirewallRule() error {
	return hostops.EnsureSMBFirewallRule(context.Background())
}
