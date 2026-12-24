package server

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func buildValidTestPE(payload []byte) []byte {
	pe := make([]byte, 0x44+len(payload))
	pe[0] = 'M'
	pe[1] = 'Z'
	binary.LittleEndian.PutUint32(pe[0x3C:0x40], 0x40)
	copy(pe[0x40:0x44], []byte{'P', 'E', 0, 0})
	copy(pe[0x44:], payload)
	return pe
}

func TestWindowsRunnerResolverOrderAndPEValidation(t *testing.T) {
	root := t.TempDir()
	distDir := filepath.Join(root, "dist")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Place invalid non-PE file in dist/ and valid PE in workspace root -> must skip invalid and select workspace.
	if err := os.WriteFile(filepath.Join(distDir, "lan-deploy-agent.exe"), []byte("not-a-pe-binary-at-all-padding-to-exceed-64-bytes-01234567890123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	rootPE := buildValidTestPE([]byte("workspace-runner"))
	rootPath := filepath.Join(root, "lan-deploy-agent.exe")
	if err := os.WriteFile(rootPath, rootPE, 0o644); err != nil {
		t.Fatal(err)
	}

	res := NewWindowsRunnerResolver("", root, "v2.0.0")
	res.goos = "linux"
	res.selfExe = func() (string, error) { return filepath.Join(t.TempDir(), "lan-deploy"), nil }

	gotPath, meta := res.Resolve()
	if !meta.Available || gotPath != rootPath || meta.Source != "workspace" {
		t.Fatalf("expected workspace PE fallback over invalid dist file, got path=%q meta=%+v", gotPath, meta)
	}
	wantSum := sha256.Sum256(rootPE)
	if meta.SHA256 != hex.EncodeToString(wantSum[:]) || meta.Version != "v2.0.0" || meta.SizeBytes != int64(len(rootPE)) {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	// Explicit path takes precedence over dist and workspace.
	expPath := filepath.Join(t.TempDir(), "custom.exe")
	expPE := buildValidTestPE([]byte("explicit-runner"))
	if err := os.WriteFile(expPath, expPE, 0o644); err != nil {
		t.Fatal(err)
	}
	resExp := NewWindowsRunnerResolver(expPath, root, "v2.1.0")
	gotPath, meta = resExp.Resolve()
	if !meta.Available || gotPath != expPath || meta.Source != "explicit" {
		t.Fatalf("expected explicit path, got path=%q meta=%+v", gotPath, meta)
	}

	// Sibling resolution: lan-deploy-agent.exe placed next to running server executable.
	selfDir := t.TempDir()
	selfPath := filepath.Join(selfDir, "lan-deploy.exe")
	siblingAgent := filepath.Join(selfDir, "lan-deploy-agent.exe")
	if err := os.WriteFile(siblingAgent, buildValidTestPE([]byte("sibling-win")), 0o644); err != nil {
		t.Fatal(err)
	}
	resWin := NewWindowsRunnerResolver("", "", "v2.2.0")
	resWin.goos = "windows"
	resWin.selfExe = func() (string, error) { return selfPath, nil }
	gotPath, meta = resWin.Resolve()
	if !meta.Available || gotPath != siblingAgent || meta.Source != "sibling" {
		t.Fatalf("expected sibling lan-deploy-agent.exe on windows, got path=%q meta=%+v", gotPath, meta)
	}
}

func TestHTTPWindowsRunnerEndpoints(t *testing.T) {
	root := t.TempDir()
	scanner := NewScanner(root)
	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil),
		Scanner:     scanner,
	})

	// 1. Missing binary -> /api/runner/windows/meta returns 200 available=false, /runner/windows/lan-deploy-agent.exe returns 404.
	hMissing := NewHTTPHandler(q, scanner, HTTPOptions{
		ServerIP: "127.0.0.1",
		HTTPPort: 8080,
		Version:  "test-ver",
	})
	defer hMissing.Close()
	// Prevent accidental pick-up from test binary directory.
	hMissing.winRunner.selfExe = func() (string, error) { return filepath.Join(t.TempDir(), "lan-deploy"), nil }

	rec := httptest.NewRecorder()
	hMissing.ServeHTTP(rec, newAdminTestRequest(http.MethodGet, contract.RouteWinRunnerMeta, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("meta status=%d, want 200", rec.Code)
	}
	var meta contract.RunnerArtifactMeta
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	if meta.Available || meta.Version != "test-ver" || meta.DownloadPath != contract.RouteWinRunnerBinary {
		t.Fatalf("unexpected unavailable meta: %+v", meta)
	}

	recBin := httptest.NewRecorder()
	hMissing.ServeHTTP(recBin, newAdminTestRequest(http.MethodGet, contract.RouteWinRunnerBinary, nil))
	if recBin.Code != http.StatusNotFound {
		t.Fatalf("missing runner binary status=%d, want 404", recBin.Code)
	}

	// 2. Available binary -> /api/runner/windows/meta available=true, GET & HEAD return PE + SHA-256 header.
	peBytes := buildValidTestPE([]byte("real-runner-payload-bytes"))
	pePath := filepath.Join(root, "dist", "lan-deploy-agent.exe")
	if err := os.MkdirAll(filepath.Dir(pePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pePath, peBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	wantSum := sha256.Sum256(peBytes)
	wantHex := hex.EncodeToString(wantSum[:])

	rec = httptest.NewRecorder()
	hMissing.ServeHTTP(rec, newAdminTestRequest(http.MethodGet, contract.RouteWinRunnerMeta, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("meta available status=%d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	if !meta.Available || meta.SHA256 != wantHex || meta.SizeBytes != int64(len(peBytes)) {
		t.Fatalf("unexpected available meta: %+v", meta)
	}

	recHead := httptest.NewRecorder()
	hMissing.ServeHTTP(recHead, newAdminTestRequest(http.MethodHead, contract.RouteWinRunnerBinary, nil))
	if recHead.Code != http.StatusOK || recHead.Header().Get(contract.HeaderRunnerSHA256) != wantHex || recHead.Header().Get(contract.HeaderRunnerVersion) != "test-ver" {
		t.Fatalf("unexpected HEAD response: code=%d headers=%v", recHead.Code, recHead.Header())
	}

	recGet := httptest.NewRecorder()
	hMissing.ServeHTTP(recGet, newAdminTestRequest(http.MethodGet, contract.RouteWinRunnerBinary, nil))
	if recGet.Code != http.StatusOK || recGet.Header().Get(contract.HeaderRunnerSHA256) != wantHex {
		t.Fatalf("unexpected GET response: code=%d headers=%v", recGet.Code, recGet.Header())
	}
	gotSum := sha256.Sum256(recGet.Body.Bytes())
	if hex.EncodeToString(gotSum[:]) != wantHex {
		t.Fatalf("downloaded body SHA-256 mismatch")
	}

	recPost := httptest.NewRecorder()
	hMissing.ServeHTTP(recPost, newAdminTestRequest(http.MethodPost, contract.RouteWinRunnerMeta, nil))
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on POST meta, got %d", recPost.Code)
	}
}

func TestSnapshotIncludesWindowsRunnerMSIAndBuiltinTasks(t *testing.T) {
	root := t.TempDir()
	scriptsDir := filepath.Join(root, "data", "custom", "postinstall", "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scriptsDir, "01-7zip.msi"), []byte("msi-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scriptsDir, "02-custom.ps1"), []byte("Write-Output ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scriptsDir, "ignored.exe"), []byte("exe-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	peBytes := buildValidTestPE([]byte("snapshot-runner-pe"))
	pePath := filepath.Join(root, "dist", "lan-deploy-agent.exe")
	if err := os.MkdirAll(filepath.Dir(pePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pePath, peBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	scanner := NewScanner(root)
	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil),
		Scanner:     scanner,
	})
	h := NewHTTPHandler(q, scanner, HTTPOptions{
		ServerIP: "127.0.0.1",
		HTTPPort: 8080,
		Version:  "v3.0.0",
	})
	defer h.Close()
	h.winRunner.selfExe = func() (string, error) { return filepath.Join(t.TempDir(), "lan-deploy"), nil }

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newAdminTestRequest(http.MethodGet, contract.RouteSnapshot, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot status=%d, want 200", rec.Code)
	}
	var snap contract.ServerSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if !snap.WindowsRunner.Available || snap.WindowsRunner.SizeBytes != int64(len(peBytes)) {
		t.Fatalf("expected snapshot.windows_runner available, got %+v", snap.WindowsRunner)
	}
	if len(snap.PostInstall.BuiltinTasks) < 5 {
		t.Fatalf("expected snapshot.post_install.builtin_tasks populated, got %+v", snap.PostInstall.BuiltinTasks)
	}
	if len(snap.PostInstall.WingetPresets) < 6 {
		t.Fatalf("expected snapshot.post_install.winget_presets populated, got %+v", snap.PostInstall.WingetPresets)
	}
	if len(snap.PostInstall.Scripts) != 2 || snap.PostInstall.Scripts[0].Name != "01-7zip.msi" || snap.PostInstall.Scripts[1].Name != "02-custom.ps1" {
		t.Fatalf("expected .msi and .ps1 auto-scanned (excluding .exe), got %+v", snap.PostInstall.Scripts)
	}
}

func TestWindowsRunnerResolverTTLCache(t *testing.T) {
	expDir := t.TempDir()
	expPath := filepath.Join(expDir, "lan-deploy-agent.exe")
	peV1 := buildValidTestPE([]byte("runner-v1"))
	if err := os.WriteFile(expPath, peV1, 0o644); err != nil {
		t.Fatal(err)
	}

	res := NewWindowsRunnerResolver(expPath, "", "v1.0.0")
	res.selfExe = func() (string, error) { return filepath.Join(t.TempDir(), "lan-deploy"), nil }
	now := res.currentTime()
	res.now = func() time.Time { return now }

	p1, m1 := res.Resolve()
	if !m1.Available || p1 != expPath || m1.SizeBytes != int64(len(peV1)) {
		t.Fatalf("unexpected initial Resolve: path=%q meta=%+v", p1, m1)
	}

	// Overwrite binary within 10s TTL -> cached metadata must be returned.
	peV2 := buildValidTestPE([]byte("runner-v2-longer"))
	if err := os.WriteFile(expPath, peV2, 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Second)
	_, m2 := res.Resolve()
	if m2.SizeBytes != m1.SizeBytes || m2.SHA256 != m1.SHA256 {
		t.Fatalf("expected cached meta within 10s TTL, got %+v want %+v", m2, m1)
	}

	// Advance past 10s TTL -> must re-stat and re-hash.
	now = now.Add(6 * time.Second)
	_, m3 := res.Resolve()
	if m3.SizeBytes != int64(len(peV2)) || m3.SHA256 == m1.SHA256 {
		t.Fatalf("expected refreshed meta after 10s TTL, got %+v", m3)
	}
}
