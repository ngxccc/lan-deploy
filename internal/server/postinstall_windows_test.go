//go:build windows

package server

import (
	"archive/zip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
)

func isWindowsAdmin(t *testing.T) bool {
	t.Helper()
	psExe := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.Command(psExe, "-NoProfile", "-NonInteractive", "-Command",
		`([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)`)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("check Windows admin role: %v (%s)", err, string(out))
	}
	return strings.EqualFold(strings.TrimSpace(string(out)), "True")
}

func writeTestZipFile(t *testing.T, zipPath string, entries map[string]string) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip %q: %v", zipPath, err)
	}
	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			_ = zw.Close()
			_ = f.Close()
			t.Fatalf("add zip entry %q: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			_ = zw.Close()
			_ = f.Close()
			t.Fatalf("write zip entry %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		_ = f.Close()
		t.Fatalf("close zip writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
}

func TestWindowsPostInstallPS51ASTAndSandboxedE2E(t *testing.T) {
	psExe := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")

	t.Run("PowerShell 5.1 AST parse and ASCII CRLF", func(t *testing.T) {
		tmp := t.TempDir()
		ps1Path := filepath.Join(tmp, "postinstall.ps1")
		ps1 := deploy.RenderPostInstallPS1()
		for i := 0; i < len(ps1); i++ {
			if ps1[i] > 127 {
				t.Fatalf("postinstall.ps1 contains non-ASCII byte 0x%x at offset %d", ps1[i], i)
			}
		}
		if !strings.Contains(ps1, "\r\n") || strings.Contains(strings.ReplaceAll(ps1, "\r\n", ""), "\n") {
			t.Fatalf("postinstall.ps1 must use CRLF line endings")
		}
		if err := os.WriteFile(ps1Path, []byte(ps1), 0o644); err != nil {
			t.Fatal(err)
		}
		parseCmd := exec.Command(psExe, "-NoProfile", "-NonInteractive", "-Command",
			`$tokens=$null; $errs=$null; [void][System.Management.Automation.Language.Parser]::ParseFile($env:LAN_DEPLOY_PS1, [ref]$tokens, [ref]$errs); if ($errs.Count -gt 0) { $errs | ForEach-Object { Write-Error $_.ToString() }; exit 1 }`)
		parseCmd.Env = append(os.Environ(), "LAN_DEPLOY_PS1="+ps1Path)
		if out, err := parseCmd.CombinedOutput(); err != nil {
			t.Fatalf("PowerShell 5.1 AST parse failed: %v\n%s", err, string(out))
		}
	})

	if !isWindowsAdmin(t) {
		if os.Getenv("CI") == "true" {
			t.Fatalf("CI windows-latest runner must run elevated for TestWindowsPostInstallPS51ASTAndSandboxedE2E")
		}
		t.Skip("skipping sandboxed postinstall.ps1 execution when not running as Administrator locally")
	}

	// Setup local server with real postinstall directory containing a zip driver pack (non-.inf),
	// a folder driver pack (non-.inf), a passing .ps1 + .cmd, and a failing .cmd.
	rootDir := t.TempDir()
	driversDir := filepath.Join(rootDir, "postinstall", "drivers")
	scriptsDir := filepath.Join(rootDir, "postinstall", "scripts")
	if err := os.MkdirAll(filepath.Join(driversDir, "mock-folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(driversDir, "mock-folder", "readme.txt"), []byte("driver folder test\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestZipFile(t, filepath.Join(driversDir, "mock-zip.zip"), map[string]string{
		"sub/readme.txt": "driver zip test\r\n",
	})
	if err := os.WriteFile(filepath.Join(scriptsDir, "01-ok.ps1"), []byte("Write-Output 'PS1_STEP_OK'\r\nexit 0\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scriptsDir, "02-ok.cmd"), []byte("@echo off\r\necho CMD_STEP_OK\r\nexit /b 0\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scriptsDir, "99-fail.cmd"), []byte("@echo off\r\necho CMD_STEP_FAIL\r\nexit /b 7\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	scanner := NewScanner(rootDir)
	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(protocol.DHCPModeStandalone, protocol.DefaultDeployConfig(), nil),
		Scanner:     scanner,
	})
	h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	defer h.Close()
	ts := httptest.NewServer(h)
	defer ts.Close()

	runSandboxed := func(t *testing.T, mac string, piCfg protocol.PostInstallConfig) (protocol.ClientStatus, protocol.ClientLogResponse, bool, string, error) {
		t.Helper()
		reg := protocol.ClientRegistration{
			MAC:      mac,
			IP:       "127.0.0.1",
			Model:    "Windows CI Runner",
			Firmware: protocol.FirmwareUEFI,
			Disks: []protocol.DiskInfo{
				{Path: "/dev/sda", Model: "Virtual SSD", SizeBytes: 256 * 1000 * 1000 * 1000, Transport: "sata"},
			},
		}
		st := q.RegisterClient(reg)
		if err := q.ApproveClient(st.ID, "/dev/sda", "WIN-CI-01"); err != nil {
			t.Fatalf("ApproveClient: %v", err)
		}
		if err := q.UpdateProgress(protocol.ProgressUpdate{
			ClientID:        st.ID,
			State:           protocol.StatePostInstall,
			ProgressPercent: 99,
			CurrentStep:     "Ready for Windows Post-Install",
		}); err != nil {
			t.Fatalf("advance to StatePostInstall: %v", err)
		}

		// Deliberately include a space in baseDir to exercise "%~dp0." quoting.
		baseDir := filepath.Join(t.TempDir(), "Lan Deploy Stage")
		if err := os.MkdirAll(baseDir, 0o755); err != nil {
			t.Fatal(err)
		}
		manifestBytes, err := deploy.BuildPostInstallManifest(deploy.PostInstallStageRequest{
			ClientID:  st.ID,
			ServerURL: ts.URL,
			Config:    piCfg,
		})
		if err != nil {
			t.Fatalf("BuildPostInstallManifest: %v", err)
		}
		if err := os.WriteFile(filepath.Join(baseDir, "manifest.json"), manifestBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(baseDir, "postinstall.ps1"), []byte(deploy.RenderPostInstallPS1()), 0o644); err != nil {
			t.Fatal(err)
		}
		cmdPath := filepath.Join(baseDir, "postinstall.cmd")
		if err := os.WriteFile(cmdPath, []byte(deploy.RenderPostInstallCmd()), 0o644); err != nil {
			t.Fatal(err)
		}

		cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", cmdPath)
		out, runErr := cmd.CombinedOutput()
		if len(out) > 0 {
			t.Logf("cmd output: %s", string(out))
		}

		after, ok := q.GetClient(st.ID)
		if !ok {
			t.Fatalf("client %s disappeared", st.ID)
		}
		logResp, hasLog := q.GetClientLog(st.ID)
		return after, logResp, hasLog, baseDir, runErr
	}

	t.Run("success path with zip pack, scripts, cleanup, and log upload", func(t *testing.T) {
		after, logResp, hasLog, baseDir, runErr := runSandboxed(t, "02:aa:bb:cc:dd:01", protocol.PostInstallConfig{
			Enabled:         true,
			Hook:            protocol.PostInstallHookRunOnce,
			DriverPack:      "mock-zip.zip",
			Scripts:         []string{"01-ok.ps1", "02-ok.cmd"},
			RebootAfter:     false,
			KeepStagedFiles: false,
		})
		if runErr != nil {
			t.Fatalf("expected postinstall.cmd exit 0, got %v (log=%q)", runErr, logResp.Log)
		}
		if after.State != protocol.StateCompleted || after.ProgressPercent != 100 {
			t.Fatalf("expected completed/100%%, got %s/%.1f%% err=%q", after.State, after.ProgressPercent, after.ErrorMessage)
		}
		if !after.HasPostInstallLog || !hasLog {
			t.Fatalf("expected uploaded post-install log")
		}
		for _, tok := range []string{"PS1_STEP_OK", "CMD_STEP_OK", "Windows Post-Install completed"} {
			if !strings.Contains(logResp.Log, tok) {
				t.Errorf("uploaded log missing %q:\n%s", tok, logResp.Log)
			}
		}
		// Verify staged payloads were cleaned up while postinstall.log and postinstall.cmd remain.
		if _, err := os.Stat(filepath.Join(baseDir, "manifest.json")); !os.IsNotExist(err) {
			t.Errorf("expected manifest.json to be cleaned up")
		}
		if _, err := os.Stat(filepath.Join(baseDir, "postinstall.log")); err != nil {
			t.Errorf("expected postinstall.log to be preserved: %v", err)
		}
		if _, err := os.Stat(filepath.Join(baseDir, "postinstall.cmd")); err != nil {
			t.Errorf("expected postinstall.cmd to be preserved while cmd runs: %v", err)
		}
		// Verify GET /api/clients/{id}/logs HTTP endpoint returns valid JSON.
		resp, err := http.Get(ts.URL + "/api/clients/" + after.ID + "/logs")
		if err != nil {
			t.Fatalf("GET /logs: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /logs status=%d", resp.StatusCode)
		}
		var apiLog protocol.ClientLogResponse
		if err := json.NewDecoder(resp.Body).Decode(&apiLog); err != nil {
			t.Fatalf("decode GET /logs: %v", err)
		}
		if !strings.Contains(apiLog.Log, "PS1_STEP_OK") {
			t.Errorf("GET /logs response missing PS1_STEP_OK")
		}
	})

	t.Run("failure path uploads error log and reports StateFailed", func(t *testing.T) {
		after, logResp, hasLog, _, runErr := runSandboxed(t, "02:aa:bb:cc:dd:02", protocol.PostInstallConfig{
			Enabled:         true,
			Hook:            protocol.PostInstallHookRunOnce,
			DriverPack:      "mock-folder",
			Scripts:         []string{"99-fail.cmd"},
			RebootAfter:     false,
			KeepStagedFiles: true,
		})
		if runErr == nil {
			t.Fatalf("expected non-zero exit for failing script")
		}
		if after.State != protocol.StateFailed {
			t.Fatalf("expected StateFailed, got %s", after.State)
		}
		if !strings.Contains(after.ErrorMessage, "99-fail.cmd") {
			t.Errorf("expected error message mentioning 99-fail.cmd, got %q", after.ErrorMessage)
		}
		if !hasLog || !strings.Contains(logResp.Log, "CMD_STEP_FAIL") {
			t.Errorf("expected uploaded error log containing CMD_STEP_FAIL, got hasLog=%v log=%q", hasLog, logResp.Log)
		}
	})

	t.Run("SetupComplete.cmd chaining isolates both exit 0 and exit /b 0", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			exitStmt string
		}{
			{name: "hard exit 0", exitStmt: "exit 0"},
			{name: "exit /b 0", exitStmt: "exit /b 0"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				winRoot := t.TempDir()
				scriptsDir := filepath.Join(winRoot, "Windows", "Setup", "Scripts")
				if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
					t.Fatal(err)
				}
				origMarker := filepath.Join(winRoot, "orig-ran.txt")
				postMarker := filepath.Join(winRoot, "post-ran.txt")
				origCmd := "@echo off\r\necho ORIG>" + `"` + origMarker + `"` + "\r\n" + tc.exitStmt + "\r\n"
				if err := os.WriteFile(filepath.Join(scriptsDir, "SetupComplete.cmd"), []byte(origCmd), 0o644); err != nil {
					t.Fatal(err)
				}
				fakePostCmd := filepath.Join(winRoot, "fake-postinstall.cmd")
				if err := os.WriteFile(fakePostCmd, []byte("@echo off\r\necho POST>"+`"`+postMarker+`"`+"\r\nexit /b 0\r\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := deploy.InstallSetupCompleteHookWithTarget(winRoot, fakePostCmd); err != nil {
					t.Fatalf("InstallSetupCompleteHookWithTarget: %v", err)
				}
				cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", filepath.Join(scriptsDir, "SetupComplete.cmd"))
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("SetupComplete.cmd failed: %v (%s)", err, string(out))
				}
				if _, err := os.Stat(origMarker); err != nil {
					t.Errorf("expected original SetupComplete script to run: %v", err)
				}
				if _, err := os.Stat(postMarker); err != nil {
					t.Errorf("expected chained postinstall.cmd to run after %s: %v", tc.exitStmt, err)
				}
			})
		}
	})
}
