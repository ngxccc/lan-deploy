package deploy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHivexEdgeCases(t *testing.T) {
	tmpl := strings.TrimSpace(os.Getenv("LAN_DEPLOY_HIVEX_TEMPLATE"))
	if tmpl == "" {
		t.Skip("LAN_DEPLOY_HIVEX_TEMPLATE not set")
	}
	for _, bin := range []string{"hivexsh", "hivexregedit", "hivexget"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("required tool %s missing in PATH: %v", bin, err)
		}
	}
	if !filepath.IsAbs(tmpl) {
		if _, err := os.Stat(tmpl); os.IsNotExist(err) {
			alt := filepath.Join("..", "..", tmpl)
			if _, err2 := os.Stat(alt); err2 == nil {
				tmpl = alt
			}
		}
	}
	origBytes, err := os.ReadFile(tmpl)
	if err != nil {
		t.Fatalf("read REGF template %q: %v", tmpl, err)
	}

	prepHive := func(t *testing.T) string {
		t.Helper()
		hivePath := filepath.Join(t.TempDir(), "test.hive")
		if err := os.WriteFile(hivePath, origBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		prepScript := strings.Join([]string{
			"add ControlSet001",
			"cd ControlSet001",
			"add Control",
			"cd Control",
			"add ComputerName",
			`cd \`,
			"cd ControlSet001",
			"add Services",
			"cd Services",
			"add Tcpip",
			"commit",
			"",
		}, "\n")
		cmd := exec.Command("hivexsh", "-w", hivePath)
		cmd.Stdin = strings.NewReader(prepScript)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hivexsh prep failed: %v (%s)", err, string(out))
		}
		return hivePath
	}

	t.Run("read-only hive chmod 0444 fails cleanly", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("DAC write permission is bypassed as root")
		}
		hivePath := prepHive(t)
		if err := os.Chmod(hivePath, 0o444); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(hivePath, 0o644)

		if err := PatchOfflineHostname(context.Background(), nil, hivePath, "LAB-RO-01"); err == nil {
			t.Fatal("expected PatchOfflineHostname on read-only hive to fail")
		}
	})

	t.Run("corrupt truncated hive fails cleanly", func(t *testing.T) {
		corrupt := filepath.Join(t.TempDir(), "corrupt.hive")
		if err := os.WriteFile(corrupt, []byte("not-a-valid-regf-hive"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := PatchOfflineHostname(context.Background(), nil, corrupt, "LAB-BAD-01"); err == nil {
			t.Fatal("expected PatchOfflineHostname on corrupt hive to fail")
		}
	})

	t.Run("max 15-char NetBIOS hostname persists across merges", func(t *testing.T) {
		hivePath := prepHive(t)
		const wantHost = "ROOMA-WIN11PC09" // exactly 15 chars
		if len(wantHost) != 15 {
			t.Fatalf("test bug: hostname length = %d", len(wantHost))
		}
		if err := PatchOfflineHostname(context.Background(), nil, hivePath, wantHost); err != nil {
			t.Fatalf("PatchOfflineHostname: %v", err)
		}
		out, err := exec.Command("hivexget", hivePath, `ControlSet001\Control\ComputerName\ComputerName`, "ComputerName").CombinedOutput()
		if err != nil {
			t.Fatalf("hivexget failed: %v (%s)", err, string(out))
		}
		if got := strings.TrimSpace(string(out)); got != wantHost {
			t.Fatalf("ComputerName = %q, want %q", got, wantHost)
		}
	})
}
