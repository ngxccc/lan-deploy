package postinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
)

func TestOffice365SMBInstallAndCleanup(t *testing.T) {
	baseDir := t.TempDir()
	var progressSteps []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == contract.RouteSnapshot:
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/progress"):
			var p progressPayload
			_ = json.NewDecoder(r.Body).Decode(&p)
			progressSteps = append(progressSteps, p.CurrentStep)
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/logs"):
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	manifest := contract.PostInstallManifest{
		SchemaVersion: contract.ManifestSchemaVersion,
		ClientID:      "pc-01",
		ServerURL:     srv.URL,
		Hook:          contract.PostInstallHookRunOnce,
		Office365: &contract.Office365Config{
			Enabled:       true,
			ProductID:     "O365ProPlusRetail",
			Arch:          "64",
			Channel:       "Current",
			Languages:     []string{"en-us"},
			Apps:          []string{"Word", "Excel", "PowerPoint"},
			RemoveMSI:     true,
			SMBSourcePath: `\\192.168.1.10\postinstall\office365`,
			SMBUsername:   "lan-deploy-smb",
			SMBPassword:   "SecretPass123!",
		},
	}
	raw, err := contract.MarshalManifest(manifest)
	if err != nil {
		t.Fatalf("MarshalManifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, "manifest.json"), raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	var cmds []string
	var stdout bytes.Buffer
	deps := RunnerDeps{
		HTTPClient:       srv.Client(),
		DownloadClient:   srv.Client(),
		IsAdmin:          func() (bool, error) { return true, nil },
		GetFreeDiskSpace: func(string) (int64, error) { return 20 << 30, nil },
		RunCommand: func(ctx context.Context, workDir, name string, args ...string) CommandResult {
			cmds = append(cmds, name+" "+strings.Join(args, " "))
			return CommandResult{ExitCode: 0}
		},
		ProbeAttempts: 1,
		ProbeDelay:    0,
		SystemRoot:    `C:\Windows`,
		Stdout:        &stdout,
	}

	if err := RunWithDeps(context.Background(), baseDir, deps); err != nil {
		t.Fatalf("RunWithDeps failed: %v", err)
	}

	joined := strings.Join(cmds, "\n")
	if !strings.Contains(joined, `net.exe use \\192.168.1.10\postinstall SecretPass123! /user:lan-deploy-smb /persistent:no`) {
		t.Fatalf("expected net use mount command, got:\n%s", joined)
	}
	if !strings.Contains(joined, `\\192.168.1.10\postinstall\office365\setup.exe /configure`) {
		t.Fatalf("expected SMB setup.exe /configure command, got:\n%s", joined)
	}
	if !strings.Contains(joined, `net.exe use \\192.168.1.10\postinstall /delete /y`) {
		t.Fatalf("expected net use cleanup command, got:\n%s", joined)
	}
	if strings.Contains(stdout.String(), "SecretPass123!") {
		t.Fatalf("SMB password leaked into postinstall log!")
	}
}

func TestOffice365HTTPFallbackAndLowDiskNonFatalWithLANFix(t *testing.T) {
	baseDir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == contract.RouteSnapshot:
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == contract.RoutePostInstallFiles && r.URL.Query().Get("kind") == contract.Office365Subdir:
			_ = json.NewEncoder(w).Encode(contract.PostInstallFileList{
				Kind:  contract.Office365Subdir,
				Name:  contract.Office365Subdir,
				Files: []string{"setup.exe", "Office/Data/v64.cab"},
			})
		case r.URL.Path == contract.RoutePostInstallPrefix+"/office365/setup.exe":
			_, _ = w.Write([]byte("MZ-fake-odt"))
		case r.URL.Path == contract.RoutePostInstallPrefix+"/office365/Office/Data/v64.cab":
			_, _ = w.Write([]byte("cab-bytes"))
		case strings.HasSuffix(r.URL.Path, "/progress"), strings.HasSuffix(r.URL.Path, "/logs"):
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Case 1: SMB mount fails -> falls back to HTTP mirror and succeeds.
	manifest := contract.PostInstallManifest{
		SchemaVersion: contract.ManifestSchemaVersion,
		ClientID:      "pc-02",
		ServerURL:     srv.URL,
		Hook:          contract.PostInstallHookRunOnce,
		BuiltinTasks:  []string{contract.BuiltinTaskLANNetworkFix},
		Office365: &contract.Office365Config{
			Enabled:       true,
			ProductID:     "ProPlus2024Volume",
			Arch:          "64",
			Channel:       "PerpetualVL2024",
			Languages:     []string{"en-us", "vi-vn"},
			Apps:          []string{"Word", "Excel", "PowerPoint"},
			SMBSourcePath: `\\192.168.1.10\postinstall\office365`,
			SMBUsername:   "lan-deploy-smb",
			SMBPassword:   "pass",
		},
	}
	raw, _ := contract.MarshalManifest(manifest)
	_ = os.WriteFile(filepath.Join(baseDir, "manifest.json"), raw, 0o644)

	var cmds []string
	deps := RunnerDeps{
		HTTPClient:       srv.Client(),
		DownloadClient:   srv.Client(),
		IsAdmin:          func() (bool, error) { return true, nil },
		GetFreeDiskSpace: func(string) (int64, error) { return 15 << 30, nil },
		RunCommand: func(ctx context.Context, workDir, name string, args ...string) CommandResult {
			line := name + " " + strings.Join(args, " ")
			cmds = append(cmds, line)
			if strings.HasSuffix(name, "net.exe") && len(args) > 0 && args[0] == "use" {
				return CommandResult{ExitCode: 53, Output: "network path not found"}
			}
			return CommandResult{ExitCode: 0}
		},
		ProbeAttempts: 1,
		ProbeDelay:    0,
		SystemRoot:    `C:\Windows`,
	}
	if err := RunWithDeps(context.Background(), baseDir, deps); err != nil {
		t.Fatalf("HTTP fallback RunWithDeps failed: %v", err)
	}
	joined := strings.Join(cmds, "\n")
	if !strings.Contains(joined, filepath.Join(baseDir, "office365", "setup.exe")+" /configure") {
		t.Fatalf("expected HTTP fallback local setup.exe /configure, got:\n%s", joined)
	}
	if !strings.Contains(joined, "LanDeploy-LAN-ICMPv4-In") || !strings.Contains(joined, "LanDeploy-LAN-SMB-In") {
		t.Fatalf("expected lan_network_fix firewall rules, got:\n%s", joined)
	}

	// Case 2: Low disk space (2 GiB) -> Office 365 skipped with non-fatal warning, lan_network_fix still runs and succeeds.
	baseDir2 := t.TempDir()
	manifest.Office365.SMBSourcePath = ""
	raw2, _ := contract.MarshalManifest(manifest)
	_ = os.WriteFile(filepath.Join(baseDir2, "manifest.json"), raw2, 0o644)
	var cmds2 []string
	var out2 bytes.Buffer
	deps2 := deps
	deps2.GetFreeDiskSpace = func(string) (int64, error) { return 2 << 30, nil }
	deps2.Stdout = &out2
	deps2.RunCommand = func(ctx context.Context, workDir, name string, args ...string) CommandResult {
		cmds2 = append(cmds2, name+" "+strings.Join(args, " "))
		return CommandResult{ExitCode: 0}
	}
	if err := RunWithDeps(context.Background(), baseDir2, deps2); err != nil {
		t.Fatalf("low disk Office 365 must be non-fatal, got error: %v", err)
	}
	if !strings.Contains(out2.String(), "WARNING: Office 365") {
		t.Fatalf("expected non-fatal low-disk warning in log, got:\n%s", out2.String())
	}
	if !strings.Contains(strings.Join(cmds2, "\n"), "LanDeploy-LAN-SMB-In") {
		t.Fatalf("expected lan_network_fix to still run after Office 365 warning")
	}
}
