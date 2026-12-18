package hostops

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

const (
	// LegacySMBFirewallRuleName was used by pre-unification releases and is cleaned up automatically.
	LegacySMBFirewallRuleName = "LAN-Deploy SMB-In"
	// CanonicalSMBFirewallRuleName is the unified LanDeploy-* rule name for inbound SMB TCP 445.
	CanonicalSMBFirewallRuleName = "LanDeploy-SMB-In"
)

// FirewallRuleSpec defines an inbound Windows Defender Firewall rule managed by lan-deploy.
// All canonical rules share the "LanDeploy-" prefix and avoid localized Windows Firewall group names.
type FirewallRuleSpec struct {
	Name     string
	Protocol string
	Port     int
	Optional bool
}

// CommandExec abstracts external OS command invocation for unit testing.
type CommandExec func(ctx context.Context, name string, args ...string) (string, error)

func defaultExec(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// SMBFirewallRule returns the canonical inbound SMB TCP 445 firewall rule spec.
func SMBFirewallRule() FirewallRuleSpec {
	return FirewallRuleSpec{
		Name:     CanonicalSMBFirewallRuleName,
		Protocol: "TCP",
		Port:     445,
		Optional: true,
	}
}

// StandardFirewallRules returns the canonical rule list with a uniform "LanDeploy-" prefix.
// Deliberately avoids localized Windows Firewall group names (such as "File and Printer Sharing")
// so rule setup works identically on English, Vietnamese, Japanese, and German Windows.
func StandardFirewallRules(httpPort int, includeSMB bool) []FirewallRuleSpec {
	if httpPort <= 0 {
		httpPort = 8080
	}
	rules := []FirewallRuleSpec{
		{Name: "LanDeploy-DHCP-Server", Protocol: "UDP", Port: 67},
		{Name: "LanDeploy-DHCP-Client", Protocol: "UDP", Port: 68},
		{Name: "LanDeploy-ProxyDHCP", Protocol: "UDP", Port: 4011},
		{Name: "LanDeploy-TFTP", Protocol: "UDP", Port: 69},
		{Name: "LanDeploy-HTTP", Protocol: "TCP", Port: httpPort},
		{Name: "LanDeploy-Multicast-Data", Protocol: "UDP", Port: 9000},
		{Name: "LanDeploy-Multicast-Ctrl", Protocol: "UDP", Port: 9001},
	}
	if includeSMB {
		rules = append(rules, SMBFirewallRule())
	}
	return rules
}

// ApplyWindowsFirewallRules applies rules idempotently using netsh advfirewall.
// Injectable execFn enables full cross-platform unit testing without spawning netsh.
func ApplyWindowsFirewallRules(ctx context.Context, execFn CommandExec, rules []FirewallRuleSpec) error {
	if execFn == nil {
		execFn = defaultExec
	}
	for _, r := range rules {
		if r.Name == CanonicalSMBFirewallRuleName {
			// Clean up pre-unification rule name if present so duplicate TCP 445 rules never accumulate.
			_, _ = execFn(ctx, "netsh", "advfirewall", "firewall", "delete", "rule", "name="+LegacySMBFirewallRuleName)
		}
		_, _ = execFn(ctx, "netsh", "advfirewall", "firewall", "delete", "rule", "name="+r.Name)
		out, err := execFn(ctx,
			"netsh", "advfirewall", "firewall", "add", "rule",
			"name="+r.Name,
			"dir=in",
			"action=allow",
			"protocol="+r.Protocol,
			"localport="+strconv.Itoa(r.Port),
			"profile=any",
		)
		if err != nil {
			return fmt.Errorf("add firewall rule %s (%s/%d): %w (%s)", r.Name, r.Protocol, r.Port, err, out)
		}
	}
	return nil
}

// RemoveWindowsFirewallRules removes all specified LanDeploy-* rules (plus legacy "LAN-Deploy SMB-In")
// using a locale-independent existence probe (`show rule` returns non-zero when absent on every
// Windows UI language, avoiding fragile English "no rules match" substring matching).
func RemoveWindowsFirewallRules(ctx context.Context, execFn CommandExec, rules []FirewallRuleSpec) error {
	if execFn == nil {
		execFn = defaultExec
	}
	seen := make(map[string]struct{}, len(rules)+1)
	names := make([]string, 0, len(rules)+1)
	for _, r := range rules {
		if _, ok := seen[r.Name]; !ok {
			seen[r.Name] = struct{}{}
			names = append(names, r.Name)
		}
	}
	if _, ok := seen[LegacySMBFirewallRuleName]; !ok {
		names = append(names, LegacySMBFirewallRuleName)
	}

	var errs []string
	for _, name := range names {
		if _, showErr := execFn(ctx, "netsh", "advfirewall", "firewall", "show", "rule", "name="+name); showErr != nil {
			continue
		}
		out, err := execFn(ctx, "netsh", "advfirewall", "firewall", "delete", "rule", "name="+name)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v (%s)", name, err, out))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("remove firewall rules: %s", strings.Join(errs, "; "))
	}
	return nil
}
