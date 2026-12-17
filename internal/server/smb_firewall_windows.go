//go:build windows

package server

import (
	"fmt"
	"os/exec"
	"strings"
)

// EnsureSMBFirewallRule ensures inbound TCP port 445 is allowed in Windows Defender Firewall.
func EnsureSMBFirewallRule() error {
	_ = exec.Command("netsh", "advfirewall", "firewall", "delete", "rule", "name=LAN-Deploy SMB-In").Run()
	out, err := exec.Command(
		"netsh", "advfirewall", "firewall", "add", "rule",
		"name=LAN-Deploy SMB-In",
		"dir=in",
		"action=allow",
		"protocol=TCP",
		"localport=445",
		"profile=any",
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf("add SMB firewall rule (TCP/445): %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
