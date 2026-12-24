//go:build windows

package server

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
	"lan-deploy/internal/hostops"
)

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

func TestWindowsPostInstallNativeRunnerSandboxedE2E(t *testing.T) {
	isAdmin, err := hostops.IsAdministrator()
	if err != nil {
		t.Fatalf("hostops.IsAdministrator: %v", err)
	}
	if !isAdmin {
		if os.Getenv("CI") == "true" {
			t.Fatalf("CI windows-latest runner must run elevated for TestWindowsPostInstallNativeRunnerSandboxedE2E")
		}
		t.Skip("skipping sandboxed native postinstall E2E when not running as Administrator locally")
	}

	// Build the real unified Windows binary `lan-deploy-agent.exe`.
	buildDir := t.TempDir()
	builtExe := filepath.Join(buildDir, contract.PostInstallWindowsExeName)
	buildCmd := exec.Command("go", "build", "-ldflags", "-X main.Version=e2e-test", "-o", builtExe, "../../cmd/lan-deploy-agent")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build lan-deploy-agent.exe failed: %v\n%s", err, string(out))
	}
	builtBytes, err := os.ReadFile(builtExe)
	if err != nil {
		t.Fatalf("read built lan-deploy-agent.exe: %v", err)
	}
	if !contract.IsValidPEHeader(builtBytes) {
		t.Fatalf("built lan-deploy-agent.exe failed PE header check")
	}
	builtSum := sha256.Sum256(builtBytes)
	builtSHA := hex.EncodeToString(builtSum[:])

	// Setup local server with real postinstall directory containing a zip driver pack (non-.inf),
	// a folder driver pack (non-.inf), a passing .ps1 + .cmd, and a failing .cmd.
	rootDir := t.TempDir()
	driversDir := filepath.Join(rootDir, "data", "custom", "postinstall", "drivers")
	scriptsDir := filepath.Join(rootDir, "data", "custom", "postinstall", "scripts")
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
		ConfigStore: NewConfigStore(contract.DHCPModeStandalone, contract.DefaultDeployConfig(), nil),
		Scanner:     scanner,
	})
	h := NewHTTPHandler(q, scanner, HTTPOptions{
		ServerIP:          "127.0.0.1",
		HTTPPort:          8080,
		Version:           "e2e-test",
		WindowsRunnerPath: builtExe,
	})
	defer h.Close()
	ts := httptest.NewServer(h)
	defer ts.Close()

	t.Run("hosted runner meta and binary endpoints match built PE", func(t *testing.T) {
		resp, err := http.Get(ts.URL + contract.RouteWinRunnerMeta)
		if err != nil {
			t.Fatalf("GET meta: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET meta status=%d", resp.StatusCode)
		}
		var meta contract.RunnerArtifactMeta
		if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
			t.Fatalf("decode meta: %v", err)
		}
		if !meta.Available || meta.SHA256 != builtSHA || meta.Version != "e2e-test" || meta.SizeBytes != int64(len(builtBytes)) {
			t.Fatalf("unexpected runner meta: %+v (want sha=%s size=%d)", meta, builtSHA, len(builtBytes))
		}

		binResp, err := http.Get(ts.URL + meta.DownloadPath)
		if err != nil {
			t.Fatalf("GET runner binary: %v", err)
		}
		defer binResp.Body.Close()
		if binResp.StatusCode != http.StatusOK || binResp.Header.Get(contract.HeaderRunnerSHA256) != builtSHA {
			t.Fatalf("GET runner binary status=%d shaHeader=%q", binResp.StatusCode, binResp.Header.Get(contract.HeaderRunnerSHA256))
		}
		dlBytes, err := io.ReadAll(binResp.Body)
		if err != nil {
			t.Fatalf("read runner binary: %v", err)
		}
		dlSum := sha256.Sum256(dlBytes)
		if hex.EncodeToString(dlSum[:]) != builtSHA {
			t.Fatalf("downloaded runner SHA-256 mismatch")
		}
	})

	runSandboxed := func(t *testing.T, mac string, piCfg contract.PostInstallConfig) (contract.ClientStatus, contract.ClientLogResponse, bool, string, error) {
		t.Helper()
		reg := contract.ClientRegistration{
			MAC:      mac,
			IP:       "127.0.0.1",
			Model:    "Windows CI Runner",
			Firmware: contract.FirmwareUEFI,
			Disks: []contract.DiskInfo{
				{Path: "/dev/sda", Model: "Virtual SSD", SizeBytes: 256 * 1000 * 1000 * 1000, Transport: "sata"},
			},
		}
		st := q.RegisterClient(reg)
		if err := q.ApproveClient(st.ID, contract.ApproveClientRequest{TargetDisk: "/dev/sda", Hostname: "WIN-CI-01"}); err != nil {
			t.Fatalf("ApproveClient: %v", err)
		}
		if err := q.UpdateProgress(contract.ProgressUpdate{
			ClientID:        st.ID,
			State:           contract.StatePostInstall,
			ProgressPercent: 99,
			CurrentStep:     "Ready for Windows Post-Install",
		}); err != nil {
			t.Fatalf("advance to StatePostInstall: %v", err)
		}

		// Deliberately include a space in baseDir to exercise path quoting for user scripts and flags.
		baseDir := filepath.Join(t.TempDir(), "Lan Deploy Stage")
		if err := os.MkdirAll(baseDir, 0o755); err != nil {
			t.Fatal(err)
		}
		stagedExe := filepath.Join(baseDir, contract.PostInstallWindowsExeName)
		if err := os.WriteFile(stagedExe, builtBytes, 0o755); err != nil {
			t.Fatal(err)
		}
		manifestBytes, err := deploy.BuildPostInstallManifest(deploy.PostInstallStageRequest{
			ClientID:     st.ID,
			ServerURL:    ts.URL,
			RunnerSHA256: builtSHA,
			Config:       piCfg,
		})
		if err != nil {
			t.Fatalf("BuildPostInstallManifest: %v", err)
		}
		if err := os.WriteFile(filepath.Join(baseDir, "manifest.json"), manifestBytes, 0o644); err != nil {
			t.Fatal(err)
		}

		cmd := exec.Command(stagedExe, "postinstall", "-base-dir", baseDir)
		out, runErr := cmd.CombinedOutput()
		if len(out) > 0 {
			t.Logf("lan-deploy-agent.exe postinstall output: %s", string(out))
		}

		after, ok := q.GetClient(st.ID)
		if !ok {
			t.Fatalf("client %s disappeared", st.ID)
		}
		logResp, hasLog := q.GetClientLog(st.ID)
		return after, logResp, hasLog, baseDir, runErr
	}

	t.Run("success path with zip pack, scripts, cleanup, and log upload", func(t *testing.T) {
		after, logResp, hasLog, baseDir, runErr := runSandboxed(t, "02:aa:bb:cc:dd:01", contract.PostInstallConfig{
			Enabled:         true,
			Hook:            contract.PostInstallHookRunOnce,
			DriverPack:      "mock-zip.zip",
			Scripts:         []string{"01-ok.ps1", "02-ok.cmd"},
			RebootAfter:     false,
			KeepStagedFiles: false,
		})
		if runErr != nil {
			t.Fatalf("expected lan-deploy-agent.exe postinstall exit 0, got %v (log=%q)", runErr, logResp.Log)
		}
		if after.State != contract.StateCompleted || after.ProgressPercent != 100 {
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
		// Verify staged payloads were cleaned up while postinstall.log and lan-deploy-agent.exe remain.
		if _, err := os.Stat(filepath.Join(baseDir, "manifest.json")); !os.IsNotExist(err) {
			t.Errorf("expected manifest.json to be cleaned up")
		}
		if _, err := os.Stat(filepath.Join(baseDir, "postinstall.log")); err != nil {
			t.Errorf("expected postinstall.log to be preserved: %v", err)
		}
		if _, err := os.Stat(filepath.Join(baseDir, contract.PostInstallWindowsExeName)); err != nil {
			t.Errorf("expected lan-deploy-agent.exe to be preserved: %v", err)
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
		var apiLog contract.ClientLogResponse
		if err := json.NewDecoder(resp.Body).Decode(&apiLog); err != nil {
			t.Fatalf("decode GET /logs: %v", err)
		}
		if !strings.Contains(apiLog.Log, "PS1_STEP_OK") {
			t.Errorf("GET /logs response missing PS1_STEP_OK")
		}
	})

	t.Run("failure path uploads error log and reports StateFailed", func(t *testing.T) {
		after, logResp, hasLog, _, runErr := runSandboxed(t, "02:aa:bb:cc:dd:02", contract.PostInstallConfig{
			Enabled:         true,
			Hook:            contract.PostInstallHookRunOnce,
			DriverPack:      "mock-folder",
			Scripts:         []string{"99-fail.cmd"},
			RebootAfter:     false,
			KeepStagedFiles: true,
		})
		if runErr == nil {
			t.Fatalf("expected non-zero exit for failing script")
		}
		if after.State != contract.StateFailed {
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
				// Execute the built native binary (`lan-deploy-agent.exe version`) redirected to postMarker.
				directCmd := `"` + builtExe + `" version > "` + postMarker + `"`
				if err := deploy.InstallSetupCompleteHookWithCommand(winRoot, directCmd); err != nil {
					t.Fatalf("InstallSetupCompleteHookWithCommand: %v", err)
				}
				cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", filepath.Join(scriptsDir, "SetupComplete.cmd"))
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("SetupComplete.cmd failed: %v (%s)", err, string(out))
				}
				if _, err := os.Stat(origMarker); err != nil {
					t.Errorf("expected original SetupComplete script to run: %v", err)
				}
				postOut, err := os.ReadFile(postMarker)
				if err != nil {
					t.Errorf("expected chained native lan-deploy-agent.exe to run after %s: %v", tc.exitStmt, err)
				} else if !strings.Contains(string(postOut), "lan-deploy-agent e2e-test") {
					t.Errorf("unexpected native command output: %q", string(postOut))
				}
			})
		}
	})
}
