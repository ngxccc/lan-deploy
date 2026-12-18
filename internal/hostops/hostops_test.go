package hostops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStandardFirewallRulesUnifiedNamespaceAndNoLocalizedGroup(t *testing.T) {
	rules := StandardFirewallRules(8080, true)
	if len(rules) != 8 {
		t.Fatalf("expected 8 rules (7 PXE/HTTP/Multicast + 1 SMB), got %d", len(rules))
	}
	for _, r := range rules {
		if !strings.HasPrefix(r.Name, "LanDeploy-") {
			t.Errorf("rule %q violates unified LanDeploy-* prefix", r.Name)
		}
	}

	var cmds []string
	err := ApplyWindowsFirewallRules(context.Background(), func(_ context.Context, name string, args ...string) (string, error) {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		return "Ok.", nil
	}, rules)
	if err != nil {
		t.Fatalf("ApplyWindowsFirewallRules: %v", err)
	}
	for _, c := range cmds {
		if strings.Contains(c, "File and Printer Sharing") {
			t.Fatalf("must not depend on English-localized firewall group name: %s", c)
		}
	}
	joined := strings.Join(cmds, "\n")
	if !strings.Contains(joined, "delete rule name="+LegacySMBFirewallRuleName) {
		t.Fatalf("expected legacy SMB rule cleanup before adding canonical rule, got:\n%s", joined)
	}
	if !strings.Contains(joined, "add rule name="+CanonicalSMBFirewallRuleName+" dir=in action=allow protocol=TCP localport=445 profile=any") {
		t.Fatalf("expected canonical LanDeploy-SMB-In rule, got:\n%s", joined)
	}
}

func TestRemoveWindowsFirewallRulesLocaleIndependentVietnamese(t *testing.T) {
	rules := []FirewallRuleSpec{
		{Name: "LanDeploy-HTTP", Protocol: "TCP", Port: 8080},
		SMBFirewallRule(),
	}

	var deleted []string
	execFn := func(_ context.Context, _ string, args ...string) (string, error) {
		cmdLine := strings.Join(args, " ")
		if strings.Contains(cmdLine, "show rule name=LanDeploy-HTTP") ||
			strings.Contains(cmdLine, "show rule name="+LegacySMBFirewallRuleName) {
			return "Rule Name: existing", nil
		}
		if strings.Contains(cmdLine, "show rule ") {
			// Localized non-English output — must rely on exit status, never English substring matching.
			return "Không có quy tắc nào khớp với tiêu chí đã chỉ định.", errors.New("exit status 1")
		}
		if strings.Contains(cmdLine, "delete rule ") {
			deleted = append(deleted, cmdLine)
			return "Ok.", nil
		}
		return "", nil
	}

	if err := RemoveWindowsFirewallRules(context.Background(), execFn, rules); err != nil {
		t.Fatalf("RemoveWindowsFirewallRules failed on localized output: %v", err)
	}
	if len(deleted) != 2 {
		t.Fatalf("expected 2 deletions (LanDeploy-HTTP + legacy LAN-Deploy SMB-In), got %d: %v", len(deleted), deleted)
	}
}

func TestRunDoctorChecksWorkspaceAssets(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "images"), 0o755); err != nil {
		t.Fatal(err)
	}
	bcdDir := filepath.Join(root, "bootassets", "bcd")
	if err := os.MkdirAll(bcdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"bcd_uefi.template", "bcd_legacy.template"} {
		if err := os.WriteFile(filepath.Join(bcdDir, f), []byte("regf"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rep := RunDoctor(DoctorOptions{
		RootDir:    root,
		HTTPPort:   8080,
		IncludeSMB: true,
	})
	statusByName := make(map[string]string, len(rep.Checks))
	for _, c := range rep.Checks {
		statusByName[c.Name] = c.Status
	}
	for _, wantOK := range []string{"images_dir", "bcd_templates", "firewall_contract"} {
		if statusByName[wantOK] != "ok" {
			t.Fatalf("check %q status = %q, want ok (all checks: %+v)", wantOK, statusByName[wantOK], rep.Checks)
		}
	}
}
