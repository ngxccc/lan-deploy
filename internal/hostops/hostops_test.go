package hostops

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStandardFirewallRulesUnifiedNamespaceAndNoLocalizedGroup(t *testing.T) {
	rules := StandardFirewallRules(8080, true)
	if len(rules) != 9 {
		t.Fatalf("expected 9 rules (8 PXE/HTTP/iSCSI/Multicast + 1 SMB), got %d", len(rules))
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
	if !strings.Contains(joined, "add rule name="+CanonicalSMBFirewallRuleName+" dir=in action=allow protocol=TCP localport=445 profile=any") {
		t.Fatalf("expected canonical LanDeploy-SMB-In rule, got:\n%s", joined)
	}
	if len(cmds) != len(rules)*2 {
		t.Fatalf("expected delete+add per rule (%d cmds), got %d", len(rules)*2, len(cmds))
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
		if strings.Contains(cmdLine, "show rule name=LanDeploy-HTTP") {
			return "Rule Name: LanDeploy-HTTP", nil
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
	if len(deleted) != 1 || !strings.Contains(deleted[0], "name=LanDeploy-HTTP") {
		t.Fatalf("expected 1 deletion (LanDeploy-HTTP), got %d: %v", len(deleted), deleted)
	}
}

func TestRunDoctorChecksWorkspaceAssets(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "data", "images"), 0o755); err != nil {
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
	distDir := filepath.Join(root, "dist")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pe := make([]byte, 0x48)
	pe[0], pe[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(pe[0x3C:0x40], 0x40)
	copy(pe[0x40:0x44], []byte{'P', 'E', 0, 0})
	if err := os.WriteFile(filepath.Join(distDir, "lan-deploy-agent.exe"), pe, 0o644); err != nil {
		t.Fatal(err)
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
	for _, wantOK := range []string{"images_dir", "bcd_templates", "windows_runner", "firewall_contract"} {
		if statusByName[wantOK] != "ok" {
			t.Fatalf("check %q status = %q, want ok (all checks: %+v)", wantOK, statusByName[wantOK], rep.Checks)
		}
	}
}

func TestRDPFirewallRuleSpec(t *testing.T) {
	r := RDPFirewallRule()
	if r.Name != CanonicalRDPFirewallRuleName || r.Protocol != "TCP" || r.Port != 3389 {
		t.Fatalf("unexpected RDPFirewallRule: %+v", r)
	}
}
