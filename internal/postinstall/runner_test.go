package postinstall

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/wingetpkg"
)

type recordedProgress struct {
	ClientID        string               `json:"client_id"`
	State           contract.ClientState `json:"state"`
	ProgressPercent float64              `json:"progress_percent"`
	CurrentStep     string               `json:"current_step"`
	ErrorMessage    string               `json:"error_message"`
}

type recordedCommand struct {
	WorkDir string
	Name    string
	Args    []string
}

type mockPostInstallServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	progress []recordedProgress
	logBody  string
	failSnap bool
}

func makeZipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %q: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func newMockServer(t *testing.T, zipFiles map[string][]byte, folderFiles map[string]map[string]string, scripts map[string]string) *mockPostInstallServer {
	t.Helper()
	ms := &mockPostInstallServer{}
	mux := http.NewServeMux()
	mux.HandleFunc(contract.RouteSnapshot, func(w http.ResponseWriter, r *http.Request) {
		ms.mu.Lock()
		fail := ms.failSnap
		ms.mu.Unlock()
		if fail {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc(contract.RouteClientsPrefix+"/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/progress") {
			var p recordedProgress
			if err := json.NewDecoder(r.Body).Decode(&p); err == nil {
				ms.mu.Lock()
				ms.progress = append(ms.progress, p)
				ms.mu.Unlock()
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/logs") {
			raw, _ := io.ReadAll(r.Body)
			ms.mu.Lock()
			ms.logBody = string(raw)
			ms.mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc(contract.RoutePostInstallFiles, func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Query().Get("kind") + "/" + r.URL.Query().Get("name")
		files, ok := folderFiles[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		list := make([]string, 0, len(files))
		for rel := range files {
			list = append(list, rel)
		}
		_ = json.NewEncoder(w).Encode(contract.PostInstallFileList{
			Kind:  r.URL.Query().Get("kind"),
			Name:  r.URL.Query().Get("name"),
			Files: list,
		})
	})
	mux.HandleFunc(contract.RoutePostInstallPrefix, func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimPrefix(r.URL.Path, contract.RoutePostInstallPrefix)
		if data, ok := zipFiles[rel]; ok {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
		if strings.HasPrefix(rel, "scripts/") {
			name := strings.TrimPrefix(rel, "scripts/")
			if body, ok := scripts[name]; ok {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(body))
				return
			}
		}
		// folder file: <kind>/<pack>/<subpath>
		parts := strings.SplitN(rel, "/", 3)
		if len(parts) == 3 {
			key := parts[0] + "/" + parts[1]
			if files, ok := folderFiles[key]; ok {
				if body, exists := files[parts[2]]; exists {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(body))
					return
				}
			}
		}
		http.NotFound(w, r)
	})
	ms.srv = httptest.NewServer(mux)
	t.Cleanup(ms.srv.Close)
	return ms
}

func writeManifest(t *testing.T, baseDir string, m contract.PostInstallManifest) {
	t.Helper()
	raw, err := contract.MarshalManifest(m)
	if err != nil {
		t.Fatalf("MarshalManifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, "manifest.json"), raw, 0o644); err != nil {
		t.Fatalf("write manifest.json: %v", err)
	}
}

func TestRunWithDepsSuccessFullPipelineAndCleanup(t *testing.T) {
	driverZip := makeZipBytes(t, map[string]string{
		"gpu/nv.inf": "[Version]\r\n",
	})
	toolZip := makeZipBytes(t, map[string]string{
		"SDIO_R752/SDIO_x86.exe": "stub",
		"SDIO_R752/SDIO_x64.exe": "stub",
	})
	ms := newMockServer(t,
		map[string][]byte{
			"drivers/all-drivers.zip": driverZip,
			"tools/sdio.zip":          toolZip,
		},
		nil,
		map[string]string{
			"01-apps.ps1":   "Write-Output 'ok'\r\n",
			"02-tweaks.cmd": "@echo off\r\n",
		},
	)

	baseDir := t.TempDir()
	nicDir := filepath.Join(baseDir, "nic-drivers")
	if err := os.MkdirAll(filepath.Join(nicDir, "realtek"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nicDir, "realtek", "rt640.inf"), []byte("[Version]\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Simulate staged lan-deploy.exe that must be preserved on cleanup.
	if err := os.WriteFile(filepath.Join(baseDir, contract.PostInstallWindowsExeName), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}

	writeManifest(t, baseDir, contract.PostInstallManifest{
		SchemaVersion:   contract.ManifestSchemaVersion,
		ClientID:        "client-01",
		ServerURL:       ms.srv.URL,
		Hook:            contract.PostInstallHookRunOnce,
		NICDriversDir:   nicDir,
		DriverPack:      "all-drivers.zip",
		DriverTool:      "sdio.zip",
		Scripts:         []string{"01-apps.ps1", "02-tweaks.cmd"},
		RebootAfter:     false,
		KeepStagedFiles: false,
	})

	var cmds []recordedCommand
	deps := RunnerDeps{
		HTTPClient: ms.srv.Client(),
		IsAdmin:    func() (bool, error) { return true, nil },
		SystemRoot: `C:\Windows`,
		Now:        func() time.Time { return time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC) },
		Sleep:      func(context.Context, time.Duration) error { return nil },
		RunCommand: func(_ context.Context, workDir, name string, args ...string) CommandResult {
			cmds = append(cmds, recordedCommand{WorkDir: workDir, Name: name, Args: append([]string(nil), args...)})
			lower := strings.ToLower(name)
			switch {
			case strings.HasSuffix(lower, "pnputil.exe") && len(cmds) == 1:
				return CommandResult{Output: "No more data is available.\r\n", ExitCode: 259}
			case strings.HasSuffix(lower, "pnputil.exe"):
				return CommandResult{Output: "Driver package added.\r\n", ExitCode: 3010}
			case strings.HasSuffix(lower, "sdio_x64.exe"):
				return CommandResult{Output: "SDIO OK\r\n", ExitCode: 0}
			case strings.HasSuffix(lower, "powershell.exe"):
				return CommandResult{Output: "PS1_OK\r\n", ExitCode: 0}
			case strings.HasSuffix(lower, "cmd.exe"):
				return CommandResult{Output: "CMD_OK\r\n", ExitCode: 0}
			default:
				return CommandResult{ExitCode: 0}
			}
		},
	}

	if err := RunWithDeps(context.Background(), baseDir, deps); err != nil {
		t.Fatalf("RunWithDeps failed: %v", err)
	}

	if len(cmds) != 5 {
		t.Fatalf("expected 5 commands (2x pnputil, sdio_x64, ps1, cmd), got %d: %+v", len(cmds), cmds)
	}
	if !strings.HasSuffix(strings.ToLower(cmds[2].Name), "sdio_x64.exe") {
		t.Errorf("expected SDIO_x64.exe prioritized over SDIO_x86.exe, got %q", cmds[2].Name)
	}
	if strings.Join(cmds[2].Args, " ") != "-autoinstall -autoclose -nologfile -license" {
		t.Errorf("unexpected SDIO args: %v", cmds[2].Args)
	}
	if !strings.HasSuffix(strings.ToLower(cmds[3].Name), "powershell.exe") {
		t.Errorf("expected powershell.exe for .ps1, got %q", cmds[3].Name)
	}
	if !strings.HasSuffix(strings.ToLower(cmds[4].Name), "cmd.exe") || strings.Join(cmds[4].Args[:3], " ") != "/d /c call" {
		t.Errorf("expected cmd.exe /d /c call for .cmd, got %q %v", cmds[4].Name, cmds[4].Args)
	}

	ms.mu.Lock()
	defer ms.mu.Unlock()
	if len(ms.progress) == 0 {
		t.Fatalf("expected progress reports")
	}
	last := ms.progress[len(ms.progress)-1]
	if last.State != contract.StateCompleted || last.ProgressPercent != 100 || !strings.Contains(last.CurrentStep, "reboot recommended") {
		t.Fatalf("unexpected final progress: %+v", last)
	}
	for _, tok := range []string{"PS1_OK", "CMD_OK", "SDIO OK", "reboot recommended"} {
		if !strings.Contains(ms.logBody, tok) {
			t.Errorf("uploaded log missing %q:\n%s", tok, ms.logBody)
		}
	}

	// Verify cleanup removed payloads while preserving postinstall.log and lan-deploy.exe.
	for _, gone := range []string{"manifest.json", "nic-drivers", "drivers", "tools", "scripts"} {
		if _, err := os.Stat(filepath.Join(baseDir, gone)); !os.IsNotExist(err) {
			t.Errorf("expected %q to be removed on cleanup", gone)
		}
	}
	for _, kept := range []string{"postinstall.log", contract.PostInstallWindowsExeName} {
		if _, err := os.Stat(filepath.Join(baseDir, kept)); err != nil {
			t.Errorf("expected %q to be preserved: %v", kept, err)
		}
	}
}

func TestRunWithDepsFolderPackAndRebootAfter(t *testing.T) {
	ms := newMockServer(t,
		nil,
		map[string]map[string]string{
			"drivers/dell-7010": {
				"chipset/intel.inf": "[Version]\r\n",
				"readme.txt":        "ok",
			},
		},
		nil,
	)

	baseDir := t.TempDir()
	writeManifest(t, baseDir, contract.PostInstallManifest{
		SchemaVersion:   contract.ManifestSchemaVersion,
		ClientID:        "client-02",
		ServerURL:       ms.srv.URL,
		Hook:            contract.PostInstallHookSetupComplete,
		DriverPack:      "dell-7010",
		RebootAfter:     true,
		KeepStagedFiles: true,
	})

	var shutdownCalled bool
	deps := RunnerDeps{
		HTTPClient: ms.srv.Client(),
		IsAdmin:    func() (bool, error) { return true, nil },
		SystemRoot: `C:\Windows`,
		Sleep:      func(context.Context, time.Duration) error { return nil },
		RunCommand: func(_ context.Context, _ string, name string, args ...string) CommandResult {
			if strings.HasSuffix(strings.ToLower(name), "shutdown.exe") {
				shutdownCalled = true
			}
			return CommandResult{ExitCode: 0}
		},
	}

	if err := RunWithDeps(context.Background(), baseDir, deps); err != nil {
		t.Fatalf("RunWithDeps failed: %v", err)
	}
	if !shutdownCalled {
		t.Fatalf("expected shutdown.exe to be invoked when reboot_after=true")
	}
	if _, err := os.Stat(filepath.Join(baseDir, "drivers", "chipset", "intel.inf")); err != nil {
		t.Fatalf("expected KeepStagedFiles=true to keep extracted folder driver pack: %v", err)
	}
}

func TestRunWithDepsNonAdminFailsAndReports(t *testing.T) {
	ms := newMockServer(t, nil, nil, nil)
	baseDir := t.TempDir()
	writeManifest(t, baseDir, contract.PostInstallManifest{
		SchemaVersion: contract.ManifestSchemaVersion,
		ClientID:      "client-nonadmin",
		ServerURL:     ms.srv.URL,
		Hook:          contract.PostInstallHookRunOnce,
		Scripts:       []string{"01.cmd"},
	})

	err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
		HTTPClient: ms.srv.Client(),
		IsAdmin:    func() (bool, error) { return false, nil },
	})
	if err == nil || !strings.Contains(err.Error(), "Administrator") {
		t.Fatalf("expected Administrator error, got %v", err)
	}

	ms.mu.Lock()
	defer ms.mu.Unlock()
	if len(ms.progress) != 1 || ms.progress[0].State != contract.StateFailed {
		t.Fatalf("expected single StateFailed progress, got %+v", ms.progress)
	}
	if !strings.Contains(ms.logBody, "Administrator") {
		t.Fatalf("expected uploaded log to mention Administrator, got %q", ms.logBody)
	}
}

func TestRunWithDepsScriptFailureAndServerUnreachable(t *testing.T) {
	t.Run("script non-zero exit uploads log and reports StateFailed", func(t *testing.T) {
		ms := newMockServer(t, nil, nil, map[string]string{
			"99-fail.cmd": "@echo off\r\nexit /b 7\r\n",
		})
		baseDir := t.TempDir()
		writeManifest(t, baseDir, contract.PostInstallManifest{
			SchemaVersion:   contract.ManifestSchemaVersion,
			ClientID:        "client-fail",
			ServerURL:       ms.srv.URL,
			Hook:            contract.PostInstallHookRunOnce,
			Scripts:         []string{"99-fail.cmd"},
			KeepStagedFiles: false,
		})

		cleanedDir := ""
		err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
			HTTPClient: ms.srv.Client(),
			IsAdmin:    func() (bool, error) { return true, nil },
			Sleep:      func(context.Context, time.Duration) error { return nil },
			RunCommand: func(_ context.Context, _, _ string, _ ...string) CommandResult {
				return CommandResult{Output: "BOOM_STEP\r\n", ExitCode: 7}
			},
			ScheduleSelfCleanup: func(dir string) error {
				cleanedDir = dir
				return nil
			},
		})
		if err == nil || !strings.Contains(err.Error(), "99-fail.cmd exited with code 7") {
			t.Fatalf("expected script failure error, got %v", err)
		}
		ms.mu.Lock()
		last := ms.progress[len(ms.progress)-1]
		logBody := ms.logBody
		ms.mu.Unlock()
		if last.State != contract.StateFailed || !strings.Contains(last.ErrorMessage, "99-fail.cmd") {
			t.Fatalf("unexpected failed progress: %+v", last)
		}
		if !strings.Contains(logBody, "BOOM_STEP") {
			t.Fatalf("expected uploaded log to include script output, got %q", logBody)
		}
		// When KeepStagedFiles=false and InstallWinAgent=false, failed runs still clean up
		// staged payloads and schedule self-cleanup after uploading the error log.
		if _, err := os.Stat(filepath.Join(baseDir, "manifest.json")); !os.IsNotExist(err) {
			t.Errorf("manifest.json should be cleaned up on failure when KeepStagedFiles=false and InstallWinAgent=false")
		}
		if cleanedDir != baseDir {
			t.Errorf("expected ScheduleSelfCleanup(%q) on failure when InstallWinAgent=false, got %q", baseDir, cleanedDir)
		}
	})

	t.Run("KeepStagedFiles=true preserves manifest.json and skips self-cleanup on failure", func(t *testing.T) {
		ms := newMockServer(t, nil, nil, map[string]string{
			"99-fail.cmd": "@echo off\r\nexit /b 7\r\n",
		})
		baseDir := t.TempDir()
		writeManifest(t, baseDir, contract.PostInstallManifest{
			SchemaVersion:   contract.ManifestSchemaVersion,
			ClientID:        "client-fail-keep",
			ServerURL:       ms.srv.URL,
			Hook:            contract.PostInstallHookRunOnce,
			Scripts:         []string{"99-fail.cmd"},
			KeepStagedFiles: true,
		})
		cleanedDir := ""
		err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
			HTTPClient: ms.srv.Client(),
			IsAdmin:    func() (bool, error) { return true, nil },
			Sleep:      func(context.Context, time.Duration) error { return nil },
			RunCommand: func(_ context.Context, _, _ string, _ ...string) CommandResult {
				return CommandResult{Output: "FAIL\r\n", ExitCode: 7}
			},
			ScheduleSelfCleanup: func(dir string) error {
				cleanedDir = dir
				return nil
			},
		})
		if err == nil {
			t.Fatalf("expected script failure error")
		}
		if _, err := os.Stat(filepath.Join(baseDir, "manifest.json")); err != nil {
			t.Errorf("manifest.json should remain when KeepStagedFiles=true")
		}
		if cleanedDir != "" {
			t.Errorf("ScheduleSelfCleanup should be skipped when KeepStagedFiles=true, got %q", cleanedDir)
		}
	})

	t.Run("unreachable server with offline NIC failure records both errors", func(t *testing.T) {
		ms := newMockServer(t, nil, nil, nil)
		ms.mu.Lock()
		ms.failSnap = true
		ms.mu.Unlock()

		baseDir := t.TempDir()
		nicDir := filepath.Join(baseDir, "nic-drivers")
		if err := os.MkdirAll(nicDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nicDir, "nic.inf"), []byte("[Version]"), 0o644); err != nil {
			t.Fatal(err)
		}
		writeManifest(t, baseDir, contract.PostInstallManifest{
			SchemaVersion: contract.ManifestSchemaVersion,
			ClientID:      "client-offline",
			ServerURL:     ms.srv.URL,
			Hook:          contract.PostInstallHookRunOnce,
			NICDriversDir: nicDir,
			DriverPack:    "all.zip",
		})

		err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
			HTTPClient:    ms.srv.Client(),
			IsAdmin:       func() (bool, error) { return true, nil },
			ProbeAttempts: 2,
			ProbeDelay:    0,
			Sleep:         func(context.Context, time.Duration) error { return nil },
			RunCommand: func(_ context.Context, _, _ string, _ ...string) CommandResult {
				return CommandResult{Output: "pnp error", ExitCode: 5}
			},
		})
		if err == nil {
			t.Fatalf("expected error when server unreachable and offline NIC failed")
		}
		if !strings.Contains(err.Error(), "LAN server unreachable") || !strings.Contains(err.Error(), "offline NIC") {
			t.Fatalf("expected both errors in summary, got %v", err)
		}
	})

	t.Run("rejects folder pack path traversal from malicious server", func(t *testing.T) {
		ms := newMockServer(t, nil, map[string]map[string]string{
			"drivers/evil": {
				"../../escape.inf": "pwn",
			},
		}, nil)
		baseDir := t.TempDir()
		writeManifest(t, baseDir, contract.PostInstallManifest{
			SchemaVersion: contract.ManifestSchemaVersion,
			ClientID:      "client-evil",
			ServerURL:     ms.srv.URL,
			Hook:          contract.PostInstallHookRunOnce,
			DriverPack:    "evil",
		})

		err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
			HTTPClient:    ms.srv.Client(),
			IsAdmin:       func() (bool, error) { return true, nil },
			ProbeAttempts: 1,
			Sleep:         func(context.Context, time.Duration) error { return nil },
		})
		if err == nil || !strings.Contains(err.Error(), "unsafe relative file path") {
			t.Fatalf("expected path traversal rejection, got %v", err)
		}
	})
}

func TestRunWithDepsMSIAndNativeBuiltinTasks(t *testing.T) {
	ms := newMockServer(t, nil, nil, map[string]string{
		"01-7zip.msi": "fake-msi-payload",
	})
	baseDir := t.TempDir()
	tempDir := t.TempDir()
	// Populate temp files to verify cleanup_temp removes children without removing tempDir itself.
	if err := os.WriteFile(filepath.Join(tempDir, "stale.tmp"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tempDir, "old-sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "old-sub", "a.log"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}

	writeManifest(t, baseDir, contract.PostInstallManifest{
		SchemaVersion: contract.ManifestSchemaVersion,
		ClientID:      "client-msi-builtin",
		ServerURL:     ms.srv.URL,
		Hook:          contract.PostInstallHookRunOnce,
		Scripts:       []string{"01-7zip.msi"},
		BuiltinTasks: []string{
			contract.BuiltinTaskPowerLabNoSleep,
			contract.BuiltinTaskDisableFastStartup,
			contract.BuiltinTaskTimezoneVNNTP,
			contract.BuiltinTaskEnableRDP,
			contract.BuiltinTaskCleanupTemp,
		},
		KeepStagedFiles: true,
	})

	type regWrite struct {
		root, sub, name string
		val             uint32
	}
	var cmds []recordedCommand
	var regs []regWrite
	rdpFirewallCalled := false

	deps := RunnerDeps{
		HTTPClient: ms.srv.Client(),
		IsAdmin:    func() (bool, error) { return true, nil },
		SystemRoot: `C:\Windows`,
		Now:        func() time.Time { return time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC) },
		Sleep:      func(context.Context, time.Duration) error { return nil },
		SetRegistryDWORD: func(rootKey, subKey, valueName string, value uint32) error {
			regs = append(regs, regWrite{root: rootKey, sub: subKey, name: valueName, val: value})
			return nil
		},
		EnsureRDPFirewall: func(context.Context) error {
			rdpFirewallCalled = true
			return nil
		},
		TempDirs: func() []string { return []string{tempDir, baseDir} },
		RunCommand: func(_ context.Context, workDir, name string, args ...string) CommandResult {
			cmds = append(cmds, recordedCommand{WorkDir: workDir, Name: name, Args: append([]string(nil), args...)})
			lower := strings.ToLower(name)
			switch {
			case strings.HasSuffix(lower, "msiexec.exe"):
				return CommandResult{Output: "MSI installed", ExitCode: 3010}
			case strings.HasSuffix(lower, "w32tm.exe"):
				// Simulate air-gapped school LAN where NTP is unreachable (best-effort must not fail run).
				return CommandResult{Output: "The computer did not resync because no time data was available.", ExitCode: 1}
			default:
				return CommandResult{ExitCode: 0}
			}
		},
	}

	if err := RunWithDeps(context.Background(), baseDir, deps); err != nil {
		t.Fatalf("RunWithDeps failed: %v", err)
	}

	// Verify MSI silent invocation: msiexec.exe /i <path> /qn /norestart
	if len(cmds) < 1 || !strings.HasSuffix(strings.ToLower(cmds[0].Name), "msiexec.exe") {
		t.Fatalf("expected first command to be msiexec.exe, got %+v", cmds)
	}
	if len(cmds[0].Args) != 4 || cmds[0].Args[0] != "/i" || !strings.HasSuffix(cmds[0].Args[1], "01-7zip.msi") || cmds[0].Args[2] != "/qn" || cmds[0].Args[3] != "/norestart" {
		t.Fatalf("unexpected msiexec args: %v", cmds[0].Args)
	}

	// Verify native Win32 Registry writes (HiberbootEnabled=0 & fDenyTSConnections=0) + RDP firewall
	if len(regs) != 2 {
		t.Fatalf("expected 2 native registry writes, got %+v", regs)
	}
	if regs[0].name != "HiberbootEnabled" || regs[0].val != 0 {
		t.Errorf("unexpected fast startup registry write: %+v", regs[0])
	}
	if regs[1].name != "fDenyTSConnections" || regs[1].val != 0 {
		t.Errorf("unexpected RDP registry write: %+v", regs[1])
	}
	if !rdpFirewallCalled {
		t.Error("expected EnsureRDPFirewall to be invoked for enable_rdp task")
	}

	// Verify cleanup_temp deleted temp children, kept tempDir itself, and never deleted baseDir.
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		t.Fatalf("tempDir itself should still exist: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("expected tempDir to be empty after cleanup_temp, got %d entries", len(entries))
	}
	if _, err := os.Stat(filepath.Join(baseDir, "manifest.json")); err != nil {
		t.Errorf("cleanup_temp must never sweep baseDir: %v", err)
	}

	// Verify reboot recommended message propagated from msiexec exit code 3010.
	ms.mu.Lock()
	last := ms.progress[len(ms.progress)-1]
	ms.mu.Unlock()
	if last.State != contract.StateCompleted || !strings.Contains(last.CurrentStep, "reboot recommended") {
		t.Fatalf("expected completed with reboot recommended from MSI 3010, got %+v", last)
	}
}

func TestRunWithDepsBuiltinTasksRunOfflineWithoutServer(t *testing.T) {
	ms := newMockServer(t, nil, nil, nil)
	ms.mu.Lock()
	ms.failSnap = true
	ms.mu.Unlock()

	baseDir := t.TempDir()
	writeManifest(t, baseDir, contract.PostInstallManifest{
		SchemaVersion: contract.ManifestSchemaVersion,
		ClientID:      "client-offline-builtin",
		ServerURL:     ms.srv.URL,
		Hook:          contract.PostInstallHookRunOnce,
		BuiltinTasks:  []string{contract.BuiltinTaskDisableFastStartup},
	})

	wroteFastStartup := false
	err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
		HTTPClient:    ms.srv.Client(),
		IsAdmin:       func() (bool, error) { return true, nil },
		ProbeAttempts: 1,
		ProbeDelay:    0,
		Sleep:         func(context.Context, time.Duration) error { return nil },
		SetRegistryDWORD: func(rootKey, subKey, valueName string, value uint32) error {
			if rootKey == "HKLM" && valueName == "HiberbootEnabled" && value == 0 {
				wroteFastStartup = true
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("expected offline builtin-only run to succeed, got: %v", err)
	}
	if !wroteFastStartup {
		t.Fatal("expected disable_fast_startup to execute even when LAN server is unreachable")
	}
}

func TestRunWithDepsOnlineDriversDisabledWUResumeAndRestore(t *testing.T) {
	ms := newMockServer(t, nil, nil, nil)
	baseDir := t.TempDir()
	writeManifest(t, baseDir, contract.PostInstallManifest{
		SchemaVersion: contract.ManifestSchemaVersion,
		ClientID:      "client-wu-disabled",
		ServerURL:     ms.srv.URL,
		Hook:          contract.PostInstallHookRunOnce,
		OnlineDrivers: true,
	})

	type regWrite struct {
		sub, name string
		val       uint32
	}
	var regWrites []regWrite
	var cmds []recordedCommand

	deps := RunnerDeps{
		HTTPClient: ms.srv.Client(),
		IsAdmin:    func() (bool, error) { return true, nil },
		SystemRoot: `C:\Windows`,
		Sleep:      func(context.Context, time.Duration) error { return nil },
		GetRegistryDWORD: func(rootKey, subKey, valueName string) (uint32, bool, error) {
			if subKey == wuauservRegKey && valueName == "Start" {
				return wuServiceStartDisabled, true, nil
			}
			return 0, false, nil
		},
		SetRegistryDWORD: func(rootKey, subKey, valueName string, value uint32) error {
			regWrites = append(regWrites, regWrite{sub: subKey, name: valueName, val: value})
			return nil
		},
		RunCommand: func(_ context.Context, workDir, name string, args ...string) CommandResult {
			cmds = append(cmds, recordedCommand{WorkDir: workDir, Name: name, Args: append([]string(nil), args...)})
			lower := strings.ToLower(name)
			switch {
			case strings.HasSuffix(lower, "powershell.exe"):
				return CommandResult{Output: "Found 1 driver update(s).\r\nInstall ResultCode=2 RebootRequired=True\r\n", ExitCode: 3010}
			case strings.HasSuffix(lower, "pnputil.exe"):
				return CommandResult{Output: "", ExitCode: 0}
			default:
				return CommandResult{Output: "SERVICE_NAME: wuauserv\r\n", ExitCode: 0}
			}
		},
	}

	if err := RunWithDeps(context.Background(), baseDir, deps); err != nil {
		t.Fatalf("RunWithDeps failed: %v", err)
	}

	// sc.exe config succeeded via SCM, so direct Registry fallback writes should not be needed.
	if len(regWrites) != 0 {
		t.Fatalf("expected zero direct registry writes when sc config succeeds, got %+v", regWrites)
	}

	// Verify command order: sc config demand -> sc start -> powershell WU -> sc stop -> sc config disabled -> pnputil audit
	if len(cmds) != 6 {
		t.Fatalf("expected 6 commands (sc config demand, sc start, ps WU, sc stop, sc config disabled, pnputil audit), got %d: %+v", len(cmds), cmds)
	}
	if !strings.HasSuffix(strings.ToLower(cmds[0].Name), "sc.exe") || strings.Join(cmds[0].Args, " ") != "config wuauserv start= demand" {
		t.Errorf("unexpected cmd[0]: %+v", cmds[0])
	}
	if !strings.HasSuffix(strings.ToLower(cmds[1].Name), "sc.exe") || strings.Join(cmds[1].Args, " ") != "start wuauserv" {
		t.Errorf("unexpected cmd[1]: %+v", cmds[1])
	}
	if !strings.HasSuffix(strings.ToLower(cmds[2].Name), "powershell.exe") {
		t.Errorf("unexpected cmd[2]: %+v", cmds[2])
	}
	if !strings.HasSuffix(strings.ToLower(cmds[3].Name), "sc.exe") || strings.Join(cmds[3].Args, " ") != "stop wuauserv" {
		t.Errorf("unexpected cmd[3]: %+v", cmds[3])
	}
	if !strings.HasSuffix(strings.ToLower(cmds[4].Name), "sc.exe") || strings.Join(cmds[4].Args, " ") != "config wuauserv start= disabled" {
		t.Errorf("unexpected cmd[4]: %+v", cmds[4])
	}
	if !strings.HasSuffix(strings.ToLower(cmds[5].Name), "pnputil.exe") || strings.Join(cmds[5].Args, " ") != "/enum-devices /problem" {
		t.Errorf("unexpected cmd[5]: %+v", cmds[5])
	}

	ms.mu.Lock()
	last := ms.progress[len(ms.progress)-1]
	ms.mu.Unlock()
	if last.State != contract.StateCompleted || !strings.Contains(last.CurrentStep, "reboot recommended") {
		t.Fatalf("expected completed with reboot recommended, got %+v", last)
	}
}

func TestRunWithDepsOnlineDriversStrippedWindowsLiteFallbackAndNoFallback(t *testing.T) {
	t.Run("stripped WU automatically falls back to SDIO without failing", func(t *testing.T) {
		toolZip := makeZipBytes(t, map[string]string{
			"SDIO/SDIO_x64.exe": "stub",
		})
		ms := newMockServer(t, map[string][]byte{"tools/sdio.zip": toolZip}, nil, nil)
		baseDir := t.TempDir()
		writeManifest(t, baseDir, contract.PostInstallManifest{
			SchemaVersion: contract.ManifestSchemaVersion,
			ClientID:      "client-winlite-sdio",
			ServerURL:     ms.srv.URL,
			Hook:          contract.PostInstallHookRunOnce,
			OnlineDrivers: true,
			DriverTool:    "sdio.zip",
		})

		sdioRan := false
		auditRan := false
		deps := RunnerDeps{
			HTTPClient: ms.srv.Client(),
			IsAdmin:    func() (bool, error) { return true, nil },
			SystemRoot: `C:\Windows`,
			Sleep:      func(context.Context, time.Duration) error { return nil },
			GetRegistryDWORD: func(rootKey, subKey, valueName string) (uint32, bool, error) {
				// Simulate stripped Windows Lite where wuauserv key does not exist.
				return 0, false, nil
			},
			RunCommand: func(_ context.Context, _, name string, args ...string) CommandResult {
				lower := strings.ToLower(name)
				if strings.HasSuffix(lower, "sdio_x64.exe") {
					sdioRan = true
				}
				if strings.HasSuffix(lower, "pnputil.exe") && strings.Join(args, " ") == "/enum-devices /problem" {
					auditRan = true
					return CommandResult{Output: "Instance ID: PCI\\VEN_10DE&DEV_1234\r\n", ExitCode: 0}
				}
				return CommandResult{ExitCode: 0}
			},
		}

		if err := RunWithDeps(context.Background(), baseDir, deps); err != nil {
			t.Fatalf("expected stripped WU + SDIO fallback to succeed, got %v", err)
		}
		if !sdioRan || !auditRan {
			t.Fatalf("expected sdioRan=true and auditRan=true, got sdio=%v audit=%v", sdioRan, auditRan)
		}
		ms.mu.Lock()
		logBody := ms.logBody
		ms.mu.Unlock()
		if !strings.Contains(logBody, "stripped Windows Lite") || !strings.Contains(logBody, "Falling back automatically") || !strings.Contains(logBody, `PCI\VEN_10DE`) {
			t.Fatalf("expected fallback + missing-driver audit in log:\n%s", logBody)
		}
	})

	t.Run("stripped WU without fallback reports clear actionable error and logs hardware audit", func(t *testing.T) {
		ms := newMockServer(t, nil, nil, nil)
		baseDir := t.TempDir()
		writeManifest(t, baseDir, contract.PostInstallManifest{
			SchemaVersion: contract.ManifestSchemaVersion,
			ClientID:      "client-winlite-nofallback",
			ServerURL:     ms.srv.URL,
			Hook:          contract.PostInstallHookRunOnce,
			OnlineDrivers: true,
		})

		err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
			HTTPClient: ms.srv.Client(),
			IsAdmin:    func() (bool, error) { return true, nil },
			SystemRoot: `C:\Windows`,
			Sleep:      func(context.Context, time.Duration) error { return nil },
			GetRegistryDWORD: func(string, string, string) (uint32, bool, error) {
				return 0, false, nil
			},
			RunCommand: func(_ context.Context, _, name string, args ...string) CommandResult {
				if strings.HasSuffix(strings.ToLower(name), "pnputil.exe") {
					return CommandResult{Output: "Problem Device: Unknown VGA Controller\r\n", ExitCode: 0}
				}
				return CommandResult{ExitCode: 0}
			},
		})
		if err == nil || !strings.Contains(err.Error(), "wuauserv") || !strings.Contains(err.Error(), "SDIO") {
			t.Fatalf("expected clear stripped-WU error mentioning SDIO fallback, got %v", err)
		}
		ms.mu.Lock()
		logBody := ms.logBody
		ms.mu.Unlock()
		if !strings.Contains(logBody, "Unknown VGA Controller") {
			t.Fatalf("expected missing-driver audit output even on failure, got:\n%s", logBody)
		}
	})
}

func TestRunWithDepsWingetAndDirectHTTPSOnlineInstallers(t *testing.T) {
	msiPayload := []byte("direct-msi-bytes")
	msiSum := sha256.Sum256(msiPayload)
	msiSHA := hex.EncodeToString(msiSum[:])
	exePayload := []byte("direct-exe-bytes")

	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/7zip.msi":
			_, _ = w.Write(msiPayload)
		case "/tool.exe":
			_, _ = w.Write(exePayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer dlSrv.Close()

	t.Run("winget + direct HTTPS MSI/EXE succeed and clean up online-installers dir", func(t *testing.T) {
		ms := newMockServer(t, nil, nil, nil)
		baseDir := t.TempDir()
		writeManifest(t, baseDir, contract.PostInstallManifest{
			SchemaVersion:  contract.ManifestSchemaVersion,
			ClientID:       "client-apps-online",
			ServerURL:      ms.srv.URL,
			Hook:           contract.PostInstallHookRunOnce,
			WingetPackages: []string{"Google.Chrome", "7zip.7zip"},
			OnlineInstallers: []contract.OnlineInstaller{
				{Name: "7zip.msi", URL: dlSrv.URL + "/7zip.msi", SHA256: msiSHA},
				{Name: "ToolSetup", URL: dlSrv.URL + "/tool.exe", SilentArgs: `/S /D="C:\Tools"`},
			},
			KeepStagedFiles: false,
		})

		var cmds []recordedCommand
		err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
			HTTPClient:     ms.srv.Client(),
			DownloadClient: dlSrv.Client(),
			IsAdmin:        func() (bool, error) { return true, nil },
			SystemRoot:     `C:\Windows`,
			Sleep:          func(context.Context, time.Duration) error { return nil },
			FindWinget:     func() (string, error) { return `C:\Program Files\WindowsApps\winget.exe`, nil },
			RunCommand: func(_ context.Context, workDir, name string, args ...string) CommandResult {
				cmds = append(cmds, recordedCommand{WorkDir: workDir, Name: name, Args: append([]string(nil), args...)})
				if strings.HasSuffix(strings.ToLower(name), "winget.exe") && len(args) >= 3 && args[2] == "7zip.7zip" {
					return CommandResult{Output: "No applicable update found.\r\n", ExitCode: wingetExitNoUpdateNeeded}
				}
				return CommandResult{Output: "OK\r\n", ExitCode: 0}
			},
		})
		if err != nil {
			t.Fatalf("RunWithDeps failed: %v", err)
		}
		if len(cmds) != 4 {
			t.Fatalf("expected 4 commands (2 winget + 1 msiexec + 1 direct exe), got %d: %+v", len(cmds), cmds)
		}
		if !strings.HasSuffix(strings.ToLower(cmds[2].Name), "msiexec.exe") || cmds[2].Args[2] != "/qn" {
			t.Errorf("unexpected direct MSI command: %+v", cmds[2])
		}
		if !strings.HasSuffix(cmds[3].Name, "ToolSetup.exe") || len(cmds[3].Args) != 2 || cmds[3].Args[0] != "/S" || cmds[3].Args[1] != `/D=C:\Tools` {
			t.Errorf("unexpected direct EXE command: %+v", cmds[3])
		}
		if _, err := os.Stat(filepath.Join(baseDir, "online-installers")); !os.IsNotExist(err) {
			t.Errorf("expected online-installers directory to be cleaned up")
		}
	})

	t.Run("missing winget on Win Lite auto-resolves Winget-Lite Direct HTTPS with SHA-256 and runs silently", func(t *testing.T) {
		ms := newMockServer(t, nil, nil, nil)
		baseDir := t.TempDir()
		writeManifest(t, baseDir, contract.PostInstallManifest{
			SchemaVersion:  contract.ManifestSchemaVersion,
			ClientID:       "client-winlite-autofallback",
			ServerURL:      ms.srv.URL,
			Hook:           contract.PostInstallHookRunOnce,
			WingetPackages: []string{"7zip.7zip", "Custom.Tool"},
		})

		var cmds []recordedCommand
		err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
			HTTPClient:     ms.srv.Client(),
			DownloadClient: dlSrv.Client(),
			IsAdmin:        func() (bool, error) { return true, nil },
			SystemRoot:     `C:\Windows`,
			Sleep:          func(context.Context, time.Duration) error { return nil },
			FindWinget:     func() (string, error) { return "", os.ErrNotExist },
			ResolveWingetLite: func(_ context.Context, _ string, _ bool, pkgID string) (wingetpkg.ResolvedInstaller, error) {
				if pkgID == "7zip.7zip" {
					return wingetpkg.ResolvedInstaller{
						PackageID:     "7zip.7zip",
						Version:       "24.09",
						URL:           dlSrv.URL + "/7zip.msi",
						SHA256:        msiSHA,
						InstallerType: "msi",
					}, nil
				}
				return wingetpkg.ResolvedInstaller{
					PackageID:     "Custom.Tool",
					Version:       "1.0",
					URL:           dlSrv.URL + "/tool.exe",
					InstallerType: "nullsoft",
					SilentArgs:    "/S",
				}, nil
			},
			RunCommand: func(_ context.Context, workDir, name string, args ...string) CommandResult {
				cmds = append(cmds, recordedCommand{WorkDir: workDir, Name: name, Args: append([]string(nil), args...)})
				return CommandResult{Output: "OK\r\n", ExitCode: 0}
			},
		})
		if err != nil {
			t.Fatalf("expected Winget-Lite automatic fallback to succeed, got: %v", err)
		}
		if len(cmds) != 2 {
			t.Fatalf("expected 2 commands (msiexec + direct exe), got %d: %+v", len(cmds), cmds)
		}
		if !strings.HasSuffix(strings.ToLower(cmds[0].Name), "msiexec.exe") || !strings.HasSuffix(cmds[0].Args[1], "7zip.7zip.msi") {
			t.Errorf("unexpected Winget-Lite MSI command: %+v", cmds[0])
		}
		if !strings.HasSuffix(cmds[1].Name, "Custom.Tool.exe") || len(cmds[1].Args) != 1 || cmds[1].Args[0] != "/S" {
			t.Errorf("unexpected Winget-Lite EXE command: %+v", cmds[1])
		}
	})

	t.Run("unresolvable winget-lite still runs direct HTTPS installer and rejects SHA-256 mismatch", func(t *testing.T) {
		ms := newMockServer(t, nil, nil, nil)
		baseDir := t.TempDir()
		writeManifest(t, baseDir, contract.PostInstallManifest{
			SchemaVersion:  contract.ManifestSchemaVersion,
			ClientID:       "client-winlite-apps",
			ServerURL:      ms.srv.URL,
			Hook:           contract.PostInstallHookRunOnce,
			WingetPackages: []string{"Vendor.StoreOnly"},
			OnlineInstallers: []contract.OnlineInstaller{
				{Name: "bad-sha.msi", URL: dlSrv.URL + "/7zip.msi", SHA256: strings.Repeat("0", 64)},
				{Name: "good.msi", URL: dlSrv.URL + "/7zip.msi", SHA256: msiSHA},
			},
		})

		goodRan := false
		err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
			HTTPClient:     ms.srv.Client(),
			DownloadClient: dlSrv.Client(),
			IsAdmin:        func() (bool, error) { return true, nil },
			SystemRoot:     `C:\Windows`,
			Sleep:          func(context.Context, time.Duration) error { return nil },
			FindWinget:     func() (string, error) { return "", os.ErrNotExist },
			ResolveWingetLite: func(context.Context, string, bool, string) (wingetpkg.ResolvedInstaller, error) {
				return wingetpkg.ResolvedInstaller{}, fmt.Errorf("MSIX-only package")
			},
			RunCommand: func(_ context.Context, _, name string, args ...string) CommandResult {
				if strings.HasSuffix(strings.ToLower(name), "msiexec.exe") && len(args) >= 2 && strings.HasSuffix(args[1], "good.msi") {
					goodRan = true
				}
				return CommandResult{ExitCode: 0}
			},
		})
		if err == nil {
			t.Fatal("expected errors from winget-lite failure and SHA-256 mismatch")
		}
		if !strings.Contains(err.Error(), "winget-lite Vendor.StoreOnly") || !strings.Contains(err.Error(), "SHA-256 mismatch") {
			t.Fatalf("expected both winget-lite and SHA-256 mismatch errors, got: %v", err)
		}
		if !goodRan {
			t.Fatal("expected good.msi direct HTTPS installer to still execute after winget-lite & bad-sha.msi failures")
		}
	})
}

func TestRunWithDepsSelectableExplorerUtilityTasks(t *testing.T) {
	ms := newMockServer(t, nil, nil, nil)
	baseDir := t.TempDir()
	// Select ONLY a subset of Explorer/UX utilities to ensure unselected tasks do NOT run.
	writeManifest(t, baseDir, contract.PostInstallManifest{
		SchemaVersion: contract.ManifestSchemaVersion,
		ClientID:      "client-explorer-subset",
		ServerURL:     ms.srv.URL,
		Hook:          contract.PostInstallHookRunOnce,
		BuiltinTasks: []string{
			contract.BuiltinTaskExplorerShowFileExt,
			contract.BuiltinTaskExplorerDisableGroupByDate,
			contract.BuiltinTaskExplorerClassicContextMenu,
			contract.BuiltinTaskExplorerShowDesktopIcons,
			contract.BuiltinTaskDisableStickyKeys,
		},
	})

	type dwordRec struct {
		root, sub, name string
		val             uint32
	}
	type strRec struct {
		root, sub, name, val string
	}
	var dwords []dwordRec
	var strs []strRec
	var cmds []recordedCommand

	err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
		HTTPClient: ms.srv.Client(),
		IsAdmin:    func() (bool, error) { return true, nil },
		SystemRoot: `C:\Windows`,
		Sleep:      func(context.Context, time.Duration) error { return nil },
		SetRegistryDWORD: func(rootKey, subKey, valueName string, value uint32) error {
			dwords = append(dwords, dwordRec{root: rootKey, sub: subKey, name: valueName, val: value})
			return nil
		},
		SetRegistryString: func(rootKey, subKey, valueName, value string) error {
			strs = append(strs, strRec{root: rootKey, sub: subKey, name: valueName, val: value})
			return nil
		},
		RunCommand: func(_ context.Context, workDir, name string, args ...string) CommandResult {
			cmds = append(cmds, recordedCommand{WorkDir: workDir, Name: name, Args: append([]string(nil), args...)})
			return CommandResult{ExitCode: 0}
		},
	})
	if err != nil {
		t.Fatalf("RunWithDeps failed: %v", err)
	}

	hasDWORD := func(name string, want uint32) bool {
		for _, r := range dwords {
			if r.root == "HKCU" && r.name == name && r.val == want {
				return true
			}
		}
		return false
	}
	hasStr := func(subContains, name, want string) bool {
		for _, r := range strs {
			if r.root == "HKCU" && strings.Contains(r.sub, subContains) && r.name == name && r.val == want {
				return true
			}
		}
		return false
	}

	// Selected tasks must write their exact registry settings.
	if !hasDWORD("HideFileExt", 0) {
		t.Errorf("expected HideFileExt=0, got %+v", dwords)
	}
	if !hasDWORD("LogicalViewMode", 1) || !hasDWORD("GroupAscending", 0) {
		t.Errorf("expected Downloads TopView DWORD settings, got %+v", dwords)
	}
	if !hasStr("885a186e-a440-4ada-812b-db871b942259", "GroupBy", "") || !hasStr("885a186e-a440-4ada-812b-db871b942259", "SortByList", "prop:-System.DateModified") {
		t.Errorf("expected Downloads TopView string settings, got %+v", strs)
	}
	if !hasStr("86ca1aa0-34aa-4e8b-a509-50c905bae2a2", "", "") {
		t.Errorf("expected Windows 11 classic context menu default empty string, got %+v", strs)
	}
	if !hasDWORD("{20D04FE0-3AEA-1069-A2D8-08002B30309D}", 0) || !hasDWORD("{5399E694-6CE5-4D6C-8FCE-1D8870FDCBA0}", 0) {
		t.Errorf("expected Desktop icon CLSIDs enabled, got %+v", dwords)
	}
	if !hasStr("StickyKeys", "Flags", "506") {
		t.Errorf("expected StickyKeys Flags=506, got %+v", strs)
	}

	// Unselected tasks MUST NOT be written.
	for _, forbidden := range []string{"Hidden", "LaunchTo", "UseCompactMode"} {
		for _, r := range dwords {
			if r.name == forbidden {
				t.Errorf("unselected explorer tweak %q was unexpectedly written", forbidden)
			}
		}
	}

	// Downloads group-by-date must clear Explorer folder view bags via reg.exe delete.
	if len(cmds) != 2 || !strings.HasSuffix(strings.ToLower(cmds[0].Name), "reg.exe") || !strings.HasSuffix(strings.ToLower(cmds[1].Name), "reg.exe") {
		t.Errorf("expected 2 reg.exe delete calls for Explorer Bags/BagMRU, got %+v", cmds)
	}
}

func TestRunWithDepsSelectableFullWindowsUtilityCategories(t *testing.T) {
	ms := newMockServer(t, nil, nil, nil)
	baseDir := t.TempDir()
	// Select a cross-category subset to verify each group executes accurately while unselected tweaks stay untouched.
	writeManifest(t, baseDir, contract.PostInstallManifest{
		SchemaVersion: contract.ManifestSchemaVersion,
		ClientID:      "client-win-tweaks-subset",
		ServerURL:     ms.srv.URL,
		Hook:          contract.PostInstallHookRunOnce,
		BuiltinTasks: []string{
			contract.BuiltinTaskPowerHighPerformance,
			contract.BuiltinTaskEnableLongPaths,
			contract.BuiltinTaskEnableNumLockStartup,
			contract.BuiltinTaskDisableAutoPlay,
			contract.BuiltinTaskExplorerDisableRecentFiles,
			contract.BuiltinTaskTaskbarAlignLeft,
			contract.BuiltinTaskTaskbarCleanClutter,
			contract.BuiltinTaskTaskbarEndTask,
			contract.BuiltinTaskTaskbarShowSeconds,
			contract.BuiltinTaskEnableDarkMode,
			contract.BuiltinTaskEnableClipboardHistory,
			contract.BuiltinTaskDisableMouseAcceleration,
			contract.BuiltinTaskDisableStartWebSearch,
			contract.BuiltinTaskDisableWindowsTelemetry,
			contract.BuiltinTaskDisableWindowsAdsTips,
			contract.BuiltinTaskDisableGameDVR,
		},
	})

	type dwordRec struct {
		root, sub, name string
		val             uint32
	}
	type strRec struct {
		root, sub, name, val string
	}
	var dwords []dwordRec
	var strs []strRec
	var cmds []recordedCommand

	err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
		HTTPClient: ms.srv.Client(),
		IsAdmin:    func() (bool, error) { return true, nil },
		SystemRoot: `C:\Windows`,
		Sleep:      func(context.Context, time.Duration) error { return nil },
		SetRegistryDWORD: func(rootKey, subKey, valueName string, value uint32) error {
			dwords = append(dwords, dwordRec{root: rootKey, sub: subKey, name: valueName, val: value})
			return nil
		},
		SetRegistryString: func(rootKey, subKey, valueName, value string) error {
			strs = append(strs, strRec{root: rootKey, sub: subKey, name: valueName, val: value})
			return nil
		},
		RunCommand: func(_ context.Context, workDir, name string, args ...string) CommandResult {
			cmds = append(cmds, recordedCommand{WorkDir: workDir, Name: name, Args: append([]string(nil), args...)})
			return CommandResult{ExitCode: 0}
		},
	})
	if err != nil {
		t.Fatalf("RunWithDeps failed: %v", err)
	}

	hasDWORD := func(root, name string, want uint32) bool {
		for _, r := range dwords {
			if r.root == root && r.name == name && r.val == want {
				return true
			}
		}
		return false
	}
	hasStr := func(root, name, want string) bool {
		for _, r := range strs {
			if r.root == root && r.name == name && r.val == want {
				return true
			}
		}
		return false
	}

	if len(cmds) != 1 || !strings.HasSuffix(strings.ToLower(cmds[0].Name), "powercfg.exe") || cmds[0].Args[0] != "/setactive" {
		t.Errorf("expected 1 powercfg /setactive call, got %+v", cmds)
	}
	for _, want := range []struct {
		root, name string
		val        uint32
	}{
		{"HKLM", "LongPathsEnabled", 1},
		{"HKCU", "NoDriveTypeAutoRun", 0xFF},
		{"HKCU", "ShowRecent", 0},
		{"HKCU", "ShowFrequent", 0},
		{"HKCU", "TaskbarAl", 0},
		{"HKCU", "SearchboxTaskbarMode", 0},
		{"HKCU", "TaskbarDa", 0},
		{"HKCU", "TaskbarEndTask", 1},
		{"HKCU", "ShowSecondsInSystemClock", 1},
		{"HKCU", "AppsUseLightTheme", 0},
		{"HKCU", "SystemUsesLightTheme", 0},
		{"HKCU", "EnableClipboardHistory", 1},
		{"HKCU", "DisableSearchBoxSuggestions", 1},
		{"HKLM", "AllowTelemetry", 0},
		{"HKCU", "SilentInstalledAppsEnabled", 0},
		{"HKCU", "AppCaptureEnabled", 0},
		{"HKLM", "AllowGameDVR", 0},
	} {
		if !hasDWORD(want.root, want.name, want.val) {
			t.Errorf("missing expected registry DWORD %s\\%s=%d", want.root, want.name, want.val)
		}
	}
	for _, wantStr := range []struct{ root, name, val string }{
		{"HKCU", "InitialKeyboardIndicators", "2"},
		{"HKCU", "MouseSpeed", "0"},
		{"HKCU", "MouseThreshold1", "0"},
		{"HKCU", "MouseThreshold2", "0"},
	} {
		if !hasStr(wantStr.root, wantStr.name, wantStr.val) {
			t.Errorf("missing expected registry string %s\\%s=%q", wantStr.root, wantStr.name, wantStr.val)
		}
	}
	// Unselected task HideFileExt must NOT be written.
	if hasDWORD("HKCU", "HideFileExt", 0) {
		t.Error("unselected task HideFileExt was unexpectedly written")
	}
}

func TestRunWithDepsInstallWinAgentOptIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	t.Run("installs LanDeployAgent when opt-in enabled and preserves exe and config", func(t *testing.T) {
		baseDir := t.TempDir()
		exeFile := filepath.Join(baseDir, contract.PostInstallWindowsExeName)
		cfgFile := filepath.Join(baseDir, "winagent.json")
		if err := os.WriteFile(exeFile, []byte("exe"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgFile, []byte(`{"token":"secret"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		manifest := contract.PostInstallManifest{
			SchemaVersion:   contract.ManifestSchemaVersion,
			ClientID:        "client-optin",
			ServerURL:       srv.URL,
			Hook:            contract.PostInstallHookRunOnce,
			InstallWinAgent: true,
			WinAgentToken:   "super-secret-cluster-token",
			KeepStagedFiles: false,
		}
		raw, err := contract.MarshalManifest(manifest)
		if err != nil {
			t.Fatalf("MarshalManifest: %v", err)
		}
		if err := os.WriteFile(filepath.Join(baseDir, "manifest.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}

		var invokedName string
		var invokedArgs []string
		deps := RunnerDeps{
			HTTPClient: srv.Client(),
			IsAdmin:    func() (bool, error) { return true, nil },
			RunCommand: func(ctx context.Context, workDir, name string, args ...string) CommandResult {
				invokedName = name
				invokedArgs = append([]string(nil), args...)
				return CommandResult{ExitCode: 0}
			},
			ProbeAttempts: 1,
			ProbeDelay:    time.Millisecond,
		}
		if err := RunWithDeps(context.Background(), baseDir, deps); err != nil {
			t.Fatalf("RunWithDeps failed: %v", err)
		}
		if invokedName != exeFile {
			t.Fatalf("expected exe %q, got %q", exeFile, invokedName)
		}
		wantArgs := []string{"winagent", "-install", "-server", srv.URL, "-token", "super-secret-cluster-token"}
		if strings.Join(invokedArgs, "|") != strings.Join(wantArgs, "|") {
			t.Fatalf("unexpected winagent install args: got %v, want %v", invokedArgs, wantArgs)
		}
		if _, err := os.Stat(exeFile); err != nil {
			t.Fatalf("expected lan-deploy.exe preserved after cleanup: %v", err)
		}
		if _, err := os.Stat(cfgFile); err != nil {
			t.Fatalf("expected winagent.json preserved after cleanup: %v", err)
		}
	})

	t.Run("redacts cluster token on install failure", func(t *testing.T) {
		baseDir := t.TempDir()
		manifest := contract.PostInstallManifest{
			SchemaVersion:   contract.ManifestSchemaVersion,
			ClientID:        "client-optin-fail",
			ServerURL:       srv.URL,
			Hook:            contract.PostInstallHookRunOnce,
			InstallWinAgent: true,
			WinAgentToken:   "top-secret-token-xyz",
		}
		raw, err := contract.MarshalManifest(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(baseDir, "manifest.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		deps := RunnerDeps{
			HTTPClient: srv.Client(),
			IsAdmin:    func() (bool, error) { return true, nil },
			RunCommand: func(ctx context.Context, workDir, name string, args ...string) CommandResult {
				return CommandResult{ExitCode: 5, Output: "access denied for token top-secret-token-xyz"}
			},
			ProbeAttempts: 1,
			ProbeDelay:    time.Millisecond,
		}
		err = RunWithDeps(context.Background(), baseDir, deps)
		if err == nil {
			t.Fatalf("expected error when winagent -install fails")
		}
		logBytes, _ := os.ReadFile(filepath.Join(baseDir, "postinstall.log"))
		if strings.Contains(string(logBytes), "top-secret-token-xyz") {
			t.Fatalf("expected cluster token to be redacted from postinstall.log")
		}
	})
}

func TestExplorerFolderOptionsBuiltinTasks(t *testing.T) {
	recorded := map[string]uint32{}
	r := &runnerState{
		baseDir: t.TempDir(),
		logFile: filepath.Join(t.TempDir(), "postinstall.log"),
		deps: RunnerDeps{
			Now: time.Now,
			SetRegistryDWORD: func(root, subKey, name string, val uint32) error {
				recorded[root+`\`+subKey+`\`+name] = val
				return nil
			},
		},
	}

	tasks := []string{
		contract.BuiltinTaskExplorerIconsOnly,
		contract.BuiltinTaskExplorerShowTypeOverlay,
		contract.BuiltinTaskExplorerFolderSizeTips,
		contract.BuiltinTaskExplorerShowFullPath,
		contract.BuiltinTaskExplorerShowEmptyDrives,
		contract.BuiltinTaskExplorerShowMergeConflicts,
		contract.BuiltinTaskExplorerDisableSyncNotifications,
		contract.BuiltinTaskExplorerDisableSharingWizard,
		contract.BuiltinTaskExplorerSeparateProcess,
		contract.BuiltinTaskExplorerNavExpandCurrent,
		contract.BuiltinTaskExplorerNavShowAllFolders,
		contract.BuiltinTaskExplorerShowProtectedOSFiles,
		contract.BuiltinTaskExplorerRestorePreviousFolders,
	}
	for _, id := range tasks {
		if err := r.executeBuiltinTask(context.Background(), id); err != nil {
			t.Fatalf("executeBuiltinTask(%q) failed: %v", id, err)
		}
	}

	want := map[string]uint32{
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\IconsOnly`:                     1,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\ShowTypeOverlay`:               1,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\FolderContentsInfoTip`:         1,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\CabinetState\FullPath`:                  1,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\HideDrivesWithNoMedia`:         0,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\HideMergeConflicts`:            0,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\ShowSyncProviderNotifications`: 0,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\SharingWizardOn`:               0,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\SeparateProcess`:               1,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\NavPaneExpandToCurrentFolder`:  1,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\NavPaneShowAllFolders`:         1,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\ShowSuperHidden`:               1,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced\PersistBrowsers`:               1,
	}
	for k, wantVal := range want {
		gotVal, ok := recorded[k]
		if !ok || gotVal != wantVal {
			t.Errorf("registry %s = (%d, %v), want (%d, true)", k, gotVal, ok, wantVal)
		}
	}
}

func TestTaskbarCleanClutterHandlesUCPDAccessDenied(t *testing.T) {
	dwords := make(map[string]uint32)
	var logs strings.Builder
	r := &runnerState{
		deps: RunnerDeps{
			Stdout: &logs,
			Now:    time.Now,
			SetRegistryDWORD: func(root, subKey, name string, value uint32) error {
				if root == "HKCU" && name == "TaskbarDa" {
					return fmt.Errorf("RegSetValueExW(HKCU\\%s\\%s): Access is denied.", subKey, name)
				}
				dwords[root+"\\"+subKey+"\\"+name] = value
				return nil
			},
		},
	}
	if err := r.taskTaskbarCleanClutter(); err != nil {
		t.Fatalf("expected taskbar_clean_clutter to succeed when TaskbarDa is blocked by UCPD, got: %v", err)
	}
	if v, ok := dwords[`HKLM\SOFTWARE\Policies\Microsoft\Dsh\AllowNewsAndInterests`]; !ok || v != 0 {
		t.Fatalf("expected HKLM Dsh AllowNewsAndInterests=0 policy, got ok=%v v=%d", ok, v)
	}
	if !strings.Contains(logs.String(), "UCPD") {
		t.Fatalf("expected UCPD skip note in log, got: %s", logs.String())
	}
}

func TestOrderBuiltinTasksHighPerfBeforeNoSleep(t *testing.T) {
	got := orderBuiltinTasks([]string{
		contract.BuiltinTaskPowerLabNoSleep,
		contract.BuiltinTaskDisableFastStartup,
		contract.BuiltinTaskPowerHighPerformance,
	})
	want := []string{
		contract.BuiltinTaskPowerHighPerformance,
		contract.BuiltinTaskPowerLabNoSleep,
		contract.BuiltinTaskDisableFastStartup,
	}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("orderBuiltinTasks[%d] = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
}

func TestPowerLabNoSleepDisablesMonitorAndStandbyAfterHighPerformance(t *testing.T) {
	var cmds []recordedCommand
	r := &runnerState{
		deps: RunnerDeps{
			SystemRoot: `C:\Windows`,
			Now:        time.Now,
			RunCommand: func(_ context.Context, _ string, name string, args ...string) CommandResult {
				cmds = append(cmds, recordedCommand{Name: name, Args: append([]string(nil), args...)})
				return CommandResult{ExitCode: 0}
			},
		},
	}

	manifest := contract.PostInstallManifest{
		BuiltinTasks: []string{
			contract.BuiltinTaskPowerLabNoSleep,
			contract.BuiltinTaskPowerHighPerformance,
		},
	}
	r.runBuiltinTasks(context.Background(), manifest, false)
	if len(r.errs) != 0 {
		t.Fatalf("unexpected errors: %v", r.errs)
	}

	setActiveIdx, monitorACIdx, monitorDCIdx, standbyACIdx := -1, -1, -1, -1
	for i, c := range cmds {
		joined := strings.Join(c.Args, " ")
		switch joined {
		case "/setactive 8c5e7fda-e8bf-4a96-9a85-a6e23a8c635c":
			setActiveIdx = i
		case "/change monitor-timeout-ac 0":
			monitorACIdx = i
		case "/change monitor-timeout-dc 0":
			monitorDCIdx = i
		case "/change standby-timeout-ac 0":
			standbyACIdx = i
		}
	}
	if setActiveIdx < 0 || monitorACIdx < 0 || monitorDCIdx < 0 || standbyACIdx < 0 {
		t.Fatalf("missing expected powercfg calls: setActive=%d monitorAC=%d monitorDC=%d standbyAC=%d cmds=%+v",
			setActiveIdx, monitorACIdx, monitorDCIdx, standbyACIdx, cmds)
	}
	if setActiveIdx > monitorACIdx || setActiveIdx > standbyACIdx {
		t.Fatalf("expected /setactive (%d) to run before monitor-timeout (%d) and standby-timeout (%d)",
			setActiveIdx, monitorACIdx, standbyACIdx)
	}
}

func TestBuildDetachedSelfCleanupCmdLine(t *testing.T) {
	got := buildDetachedSelfCleanupCmdLine(`C:\ProgramData\LanDeploy`)
	if !strings.Contains(got, `rmdir /s /q "C:\ProgramData\LanDeploy"`) {
		t.Fatalf("unexpected cleanup cmdline: %s", got)
	}
	fallback := buildDetachedSelfCleanupCmdLine("")
	if !strings.Contains(fallback, contract.PostInstallWindowsBaseDir) {
		t.Fatalf("expected default base dir fallback, got: %s", fallback)
	}
}

func TestRunWithDepsSchedulesSelfCleanupOnlyWhenOptInAgentDisabled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	runCase := func(t *testing.T, installAgent, keepStaged bool) string {
		t.Helper()
		baseDir := t.TempDir()
		writeManifest(t, baseDir, contract.PostInstallManifest{
			SchemaVersion:   contract.ManifestSchemaVersion,
			ClientID:        "client-selfclean",
			ServerURL:       srv.URL,
			Hook:            contract.PostInstallHookRunOnce,
			InstallWinAgent: installAgent,
			WinAgentToken:   "tok-123",
			KeepStagedFiles: keepStaged,
		})
		cleanedDir := ""
		err := RunWithDeps(context.Background(), baseDir, RunnerDeps{
			HTTPClient: srv.Client(),
			IsAdmin:    func() (bool, error) { return true, nil },
			RunCommand: func(_ context.Context, _ string, _ string, _ ...string) CommandResult {
				return CommandResult{ExitCode: 0}
			},
			Sleep: func(context.Context, time.Duration) error { return nil },
			ScheduleSelfCleanup: func(dir string) error {
				cleanedDir = dir
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunWithDeps failed: %v", err)
		}
		return cleanedDir
	}

	if dir := runCase(t, false, false); dir == "" {
		t.Fatalf("expected ScheduleSelfCleanup to be invoked when InstallWinAgent=false and KeepStagedFiles=false")
	}
	if dir := runCase(t, true, false); dir != "" {
		t.Fatalf("expected ScheduleSelfCleanup to be skipped when InstallWinAgent=true, got %q", dir)
	}
	if dir := runCase(t, false, true); dir != "" {
		t.Fatalf("expected ScheduleSelfCleanup to be skipped when KeepStagedFiles=true, got %q", dir)
	}
}

func TestRunWithDepsOnlineDriversSucceedsWhenRegistryAccessDeniedViaSCConfig(t *testing.T) {
	ms := newMockServer(t, nil, nil, nil)
	baseDir := t.TempDir()
	writeManifest(t, baseDir, contract.PostInstallManifest{
		SchemaVersion: contract.ManifestSchemaVersion,
		ClientID:      "client-wu-acl",
		ServerURL:     ms.srv.URL,
		Hook:          contract.PostInstallHookRunOnce,
		OnlineDrivers: true,
	})

	deps := RunnerDeps{
		HTTPClient: ms.srv.Client(),
		IsAdmin:    func() (bool, error) { return true, nil },
		SystemRoot: `C:\Windows`,
		Sleep:      func(context.Context, time.Duration) error { return nil },
		GetRegistryDWORD: func(rootKey, subKey, valueName string) (uint32, bool, error) {
			if subKey == wuauservRegKey && valueName == "Start" {
				return wuServiceStartDisabled, true, nil
			}
			return 0, false, nil
		},
		SetRegistryDWORD: func(rootKey, subKey, valueName string, value uint32) error {
			return fmt.Errorf("RegCreateKeyExW(%s\\%s): Access is denied.", rootKey, subKey)
		},
		RunCommand: func(_ context.Context, _ string, name string, args ...string) CommandResult {
			lower := strings.ToLower(name)
			switch {
			case strings.HasSuffix(lower, "sc.exe"):
				return CommandResult{Output: "[SC] ChangeServiceConfig SUCCESS\r\n", ExitCode: 0}
			default:
				return CommandResult{Output: "", ExitCode: 0}
			}
		},
	}

	if err := RunWithDeps(context.Background(), baseDir, deps); err != nil {
		t.Fatalf("expected sc.exe config to bypass direct registry Access Denied, got: %v", err)
	}
}

func TestRunWithDepsLogsConfigHeaderAndStepTimings(t *testing.T) {
	ms := newMockServer(t, nil, nil, nil)
	baseDir := t.TempDir()
	writeManifest(t, baseDir, contract.PostInstallManifest{
		SchemaVersion:   contract.ManifestSchemaVersion,
		ClientID:        "client-trace",
		ServerURL:       ms.srv.URL,
		Hook:            contract.PostInstallHookRunOnce,
		OnlineDrivers:   true,
		InstallWinAgent: false,
		BuiltinTasks:    []string{contract.BuiltinTaskExplorerShowFileExt},
	})

	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	deps := RunnerDeps{
		HTTPClient: ms.srv.Client(),
		IsAdmin:    func() (bool, error) { return true, nil },
		SystemRoot: `C:\Windows`,
		Sleep:      func(context.Context, time.Duration) error { return nil },
		Now: func() time.Time {
			now = now.Add(3 * time.Second)
			return now
		},
		GetRegistryDWORD: func(rootKey, subKey, valueName string) (uint32, bool, error) {
			return 3, true, nil
		},
		SetRegistryDWORD: func(rootKey, subKey, valueName string, value uint32) error {
			return nil
		},
		RunCommand: func(_ context.Context, _ string, _ string, _ ...string) CommandResult {
			return CommandResult{ExitCode: 0}
		},
		ScheduleSelfCleanup: func(string) error { return nil },
	}

	if err := RunWithDeps(context.Background(), baseDir, deps); err != nil {
		t.Fatalf("RunWithDeps failed: %v", err)
	}
	ms.mu.Lock()
	logBody := ms.logBody
	ms.mu.Unlock()
	for _, want := range []string{
		"Config: client=client-trace server=" + ms.srv.URL + " online_drivers=true install_win_agent=false builtin_tasks=1 scripts=0 winget=0",
		"Online Windows Update driver scan completed (exit 0, elapsed=",
		"Builtin task explorer_show_file_ext completed (elapsed=",
		"Windows Post-Install completed (elapsed=",
	} {
		if !strings.Contains(logBody, want) {
			t.Errorf("expected uploaded log to contain %q, got:\n%s", want, logBody)
		}
	}
}
