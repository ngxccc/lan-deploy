//go:build windows

package pxe

import (
	"context"

	"lan-deploy/internal/hostops"
)

// EnsureFirewallRules adds inbound Windows Defender Firewall rules prefixed with
// "LanDeploy-" for DHCP (UDP 67/68), ProxyDHCP (UDP 4011), TFTP (UDP 69),
// HTTP (TCP httpPort), and Multicast udpcast (UDP 9000/9001).
func EnsureFirewallRules(httpPort int) error {
	return hostops.EnsurePXEFirewallRules(context.Background(), httpPort)
}

// RemoveFirewallRules removes all inbound Windows Defender Firewall rules prefixed with
// "LanDeploy-" (including SMB TCP 445 and legacy rule names), independent of Windows UI language.
func RemoveFirewallRules() error {
	return hostops.RemoveAllFirewallRules(context.Background(), defaultHTTPPort)
}
