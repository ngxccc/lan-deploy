//go:build windows

package pxe

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

type windowsFirewallRule struct {
	name     string
	protocol string
	port     int
}

const (
	defaultMulticastDataPort = 9000
	defaultMulticastCtrlPort = 9001
)

func pxeFirewallRules(httpPort int) []windowsFirewallRule {
	if httpPort <= 0 {
		httpPort = defaultHTTPPort
	}
	return []windowsFirewallRule{
		{name: "LanDeploy-DHCP-Server", protocol: "UDP", port: defaultDHCPPort},
		{name: "LanDeploy-DHCP-Client", protocol: "UDP", port: dhcpClientPort},
		{name: "LanDeploy-ProxyDHCP", protocol: "UDP", port: defaultProxyPort},
		{name: "LanDeploy-TFTP", protocol: "UDP", port: defaultTFTPPort},
		{name: "LanDeploy-HTTP", protocol: "TCP", port: httpPort},
		{name: "LanDeploy-Multicast-Data", protocol: "UDP", port: defaultMulticastDataPort},
		{name: "LanDeploy-Multicast-Ctrl", protocol: "UDP", port: defaultMulticastCtrlPort},
	}
}

// EnsureFirewallRules adds inbound Windows Defender Firewall rules prefixed with
// "LanDeploy-" for DHCP (UDP 67/68), ProxyDHCP (UDP 4011), TFTP (UDP 69),
// HTTP (TCP httpPort), and Multicast udpcast (UDP 9000/9001).
func EnsureFirewallRules(httpPort int) error {
	rules := pxeFirewallRules(httpPort)
	for _, r := range rules {
		// Remove any existing rule of the same name first to keep operation idempotent.
		_ = exec.Command(
			"netsh", "advfirewall", "firewall", "delete", "rule",
			"name="+r.name,
		).Run()

		cmd := exec.Command(
			"netsh", "advfirewall", "firewall", "add", "rule",
			"name="+r.name,
			"dir=in",
			"action=allow",
			"protocol="+r.protocol,
			"localport="+strconv.Itoa(r.port),
			"profile=any",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("add firewall rule %s (%s/%d): %w (%s)",
				r.name, r.protocol, r.port, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// RemoveFirewallRules removes all inbound Windows Defender Firewall rules prefixed with "LanDeploy-".
func RemoveFirewallRules() error {
	var errs []string
	for _, r := range pxeFirewallRules(defaultHTTPPort) {
		cmd := exec.Command(
			"netsh", "advfirewall", "firewall", "delete", "rule",
			"name="+r.name,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			msg := strings.TrimSpace(string(out))
			// Ignore "No rules match the specified criteria" when already removed.
			if strings.Contains(strings.ToLower(msg), "no rules match") {
				continue
			}
			errs = append(errs, fmt.Sprintf("%s: %v (%s)", r.name, err, msg))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("remove firewall rules: %s", strings.Join(errs, "; "))
	}
	return nil
}
