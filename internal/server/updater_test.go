package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestParseSHA256Sums(t *testing.T) {
	sumExe := strings.Repeat("a", 64)
	sumBin := strings.Repeat("b", 64)
	raw := fmt.Sprintf("# comment\n%s  lan-deploy.exe\n%s *./lan-deploy\ninvalid line\n", sumExe, sumBin)
	got := ParseSHA256Sums(raw)
	if got["lan-deploy.exe"] != sumExe {
		t.Fatalf("expected lan-deploy.exe sum %s, got %q", sumExe, got["lan-deploy.exe"])
	}
	if got["lan-deploy"] != sumBin {
		t.Fatalf("expected lan-deploy sum %s, got %q", sumBin, got["lan-deploy"])
	}
}

func TestServerUpdaterCheckAndApply(t *testing.T) {
	newBinContent := []byte("new-lan-deploy-binary-v2")
	sumArr := sha256.Sum256(newBinContent)
	newBinSHA := hex.EncodeToString(sumArr[:])

	var serveCorrupt bool
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/ngxccc/lan-deploy/releases/tags/latest":
			rel := map[string]any{
				"tag_name":     "latest",
				"name":         "LAN Deploy (abc1234)",
				"html_url":     "https://github.com/ngxccc/lan-deploy/releases/tag/latest",
				"published_at": "2026-12-19T02:00:00Z",
				"assets": []map[string]any{
					{
						"name":                 "lan-deploy",
						"size":                 len(newBinContent),
						"browser_download_url": ts.URL + "/dl/lan-deploy",
					},
					{
						"name":                 "lan-deploy.exe",
						"size":                 len(newBinContent),
						"browser_download_url": ts.URL + "/dl/lan-deploy.exe",
					},
					{
						"name":                 "SHA256SUMS.txt",
						"size":                 200,
						"browser_download_url": ts.URL + "/dl/SHA256SUMS.txt",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(rel)
		case "/dl/SHA256SUMS.txt":
			fmt.Fprintf(w, "%s  lan-deploy\n%s  lan-deploy.exe\n", newBinSHA, newBinSHA)
		case "/dl/lan-deploy", "/dl/lan-deploy.exe":
			if serveCorrupt {
				_, _ = w.Write([]byte("corrupted-payload"))
				return
			}
			_, _ = w.Write(newBinContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	t.Run("linux atomic swap and busy guard", func(t *testing.T) {
		dir := t.TempDir()
		exePath := filepath.Join(dir, "lan-deploy")
		if err := os.WriteFile(exePath, []byte("old-binary-v1"), 0o755); err != nil {
			t.Fatal(err)
		}

		busyReason := "đang bung ảnh cho 2 máy"
		upd := NewServerUpdater(ServerUpdaterOptions{
			CurrentVersion: "v1.0.0",
			APIBaseURL:     ts.URL,
			GOOS:           "linux",
			ExecutablePath: func() (string, error) { return exePath, nil },
			HTTPClient:     ts.Client(),
			DownloadClient: ts.Client(),
			IsBusy:         func() string { return busyReason },
		})

		st, err := upd.Check(context.Background())
		if err != nil {
			t.Fatalf("Check failed: %v", err)
		}
		if !st.UpdateAvailable || st.State != "available" || st.LatestSHA256 != newBinSHA {
			t.Fatalf("expected update available, got %+v", st)
		}

		// Busy guard blocks Apply
		if _, err := upd.Apply(context.Background()); !errors.Is(err, errServerUpdateBusy) {
			t.Fatalf("expected errServerUpdateBusy while busy, got %v", err)
		}

		// Clear busy and test corrupt SHA256 rejection
		busyReason = ""
		serveCorrupt = true
		if _, err := upd.Apply(context.Background()); err == nil || !strings.Contains(err.Error(), "SHA256") {
			t.Fatalf("expected SHA256 mismatch error, got %v", err)
		}
		rawAfterFail, _ := os.ReadFile(exePath)
		if string(rawAfterFail) != "old-binary-v1" {
			t.Fatalf("expected original binary untouched after SHA256 failure")
		}

		// Valid download swaps cleanly
		serveCorrupt = false
		st, err = upd.Apply(context.Background())
		if err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		if !st.RestartRequired || st.State != "updated" || st.UpdateAvailable {
			t.Fatalf("unexpected status after Apply: %+v", st)
		}
		rawAfterOK, _ := os.ReadFile(exePath)
		if string(rawAfterOK) != string(newBinContent) {
			t.Fatalf("expected updated binary content, got %q", string(rawAfterOK))
		}
	})

	t.Run("windows .old rename swap and stale cleanup", func(t *testing.T) {
		dir := t.TempDir()
		exePath := filepath.Join(dir, "lan-deploy.exe")
		if err := os.WriteFile(exePath, []byte("old-win-exe"), 0o644); err != nil {
			t.Fatal(err)
		}

		upd := NewServerUpdater(ServerUpdaterOptions{
			CurrentVersion: "v1.0.0",
			APIBaseURL:     ts.URL,
			GOOS:           "windows",
			ExecutablePath: func() (string, error) { return exePath, nil },
			HTTPClient:     ts.Client(),
			DownloadClient: ts.Client(),
		})
		if _, err := upd.Apply(context.Background()); err != nil {
			t.Fatalf("Apply (windows) failed: %v", err)
		}
		if got, _ := os.ReadFile(exePath); string(got) != string(newBinContent) {
			t.Fatalf("expected new exe content, got %q", string(got))
		}
		if gotOld, _ := os.ReadFile(exePath + ".old"); string(gotOld) != "old-win-exe" {
			t.Fatalf("expected .old backup binary, got %q", string(gotOld))
		}
		CleanupStaleOldBinary(exePath)
		if _, err := os.Stat(exePath + ".old"); !os.IsNotExist(err) {
			t.Fatalf("expected CleanupStaleOldBinary to remove .old file")
		}
		// Timestamped .old.<ns> leftovers must also be cleaned up.
		stamped := exePath + ".old.123456"
		if err := os.WriteFile(stamped, []byte("stale"), 0o644); err != nil {
			t.Fatal(err)
		}
		CleanupStaleOldBinary(exePath)
		if _, err := os.Stat(stamped); !os.IsNotExist(err) {
			t.Fatalf("expected CleanupStaleOldBinary to remove timestamped .old file")
		}
	})

	t.Run("windows swap falls back to timestamped .old when .old cannot be removed", func(t *testing.T) {
		dir := t.TempDir()
		exePath := filepath.Join(dir, "lan-deploy.exe")
		if err := os.WriteFile(exePath, []byte("old-win-exe"), 0o644); err != nil {
			t.Fatal(err)
		}
		// A non-empty directory at .old forces os.Remove to fail without needing Windows file locks.
		blocker := exePath + ".old"
		if err := os.MkdirAll(filepath.Join(blocker, "locked"), 0o755); err != nil {
			t.Fatal(err)
		}
		tmpPath := filepath.Join(dir, "lan-deploy.exe.tmp")
		if err := os.WriteFile(tmpPath, []byte("new-win-exe"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := swapExecutable(exePath, tmpPath, "windows"); err != nil {
			t.Fatalf("swapExecutable failed when .old was non-removable: %v", err)
		}
		if got, _ := os.ReadFile(exePath); string(got) != "new-win-exe" {
			t.Fatalf("expected new exe content, got %q", string(got))
		}
		matches, _ := filepath.Glob(exePath + ".old.*")
		if len(matches) != 1 {
			t.Fatalf("expected 1 timestamped .old backup, got %v", matches)
		}
		if gotOld, _ := os.ReadFile(matches[0]); string(gotOld) != "old-win-exe" {
			t.Fatalf("expected timestamped backup to keep old exe, got %q", string(gotOld))
		}
	})
}

func TestServerUpdaterBootAssetsDeltaUpdate(t *testing.T) {
	tmp := t.TempDir()
	exePath := filepath.Join(tmp, "lan-deploy.exe")
	bootDir := filepath.Join(tmp, "bootassets")
	if err := os.MkdirAll(bootDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	binContent := []byte("current-exe-bytes")
	oldInitramfs := []byte("old-initramfs-bytes")
	newInitramfs := []byte("new-initramfs-bytes-v2")
	vmlinuzContent := []byte("same-vmlinuz-bytes")

	if err := os.WriteFile(exePath, binContent, 0o755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "initramfs.cpio.zst"), oldInitramfs, 0o644); err != nil {
		t.Fatalf("write initramfs: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "vmlinuz"), vmlinuzContent, 0o644); err != nil {
		t.Fatalf("write vmlinuz: %v", err)
	}

	shaHex := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	binSHA := shaHex(binContent)
	newInitSHA := shaHex(newInitramfs)
	vmlinuzSHA := shaHex(vmlinuzContent)

	downloads := map[string]int{}
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/ngxccc/lan-deploy/releases/tags/latest":
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName: "latest",
				Name:    "latest-bootassets",
				HTMLURL: "https://github.com/ngxccc/lan-deploy/releases/tag/latest",
				Assets: []githubReleaseAsset{
					{Name: "lan-deploy.exe", Size: int64(len(binContent)), BrowserDownloadURL: ts.URL + "/dl/lan-deploy.exe"},
					{Name: "initramfs.cpio.zst", Size: int64(len(newInitramfs)), BrowserDownloadURL: ts.URL + "/dl/initramfs.cpio.zst"},
					{Name: "vmlinuz", Size: int64(len(vmlinuzContent)), BrowserDownloadURL: ts.URL + "/dl/vmlinuz"},
					{Name: "SHA256SUMS.txt", Size: 200, BrowserDownloadURL: ts.URL + "/dl/SHA256SUMS.txt"},
				},
			})
		case "/dl/SHA256SUMS.txt":
			fmt.Fprintf(w, "%s  lan-deploy.exe\n%s  initramfs.cpio.zst\n%s  vmlinuz\n", binSHA, newInitSHA, vmlinuzSHA)
		case "/dl/lan-deploy.exe":
			downloads["lan-deploy.exe"]++
			_, _ = w.Write(binContent)
		case "/dl/initramfs.cpio.zst":
			downloads["initramfs.cpio.zst"]++
			_, _ = w.Write(newInitramfs)
		case "/dl/vmlinuz":
			downloads["vmlinuz"]++
			_, _ = w.Write(vmlinuzContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	upd := NewServerUpdater(ServerUpdaterOptions{
		CurrentVersion: "v1.0.0",
		APIBaseURL:     ts.URL,
		GOOS:           "windows",
		BootAssetsDir:  bootDir,
		ExecutablePath: func() (string, error) { return exePath, nil },
		HTTPClient:     ts.Client(),
		DownloadClient: ts.Client(),
	})

	st, err := upd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !st.UpdateAvailable || st.State != "available" {
		t.Fatalf("expected UpdateAvailable=true for changed initramfs, got %+v", st)
	}
	if len(st.Components) != 3 {
		t.Fatalf("expected 3 components, got %+v", st.Components)
	}
	if st.Components[0].UpdateAvailable || !st.Components[1].UpdateAvailable || st.Components[2].UpdateAvailable {
		t.Fatalf("expected only initramfs.cpio.zst to need update, got %+v", st.Components)
	}

	applied, err := upd.Apply(context.Background())
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if applied.RestartRequired {
		t.Fatalf("expected RestartRequired=false when only bootassets updated, got %+v", applied)
	}
	if downloads["initramfs.cpio.zst"] != 1 || downloads["lan-deploy.exe"] != 0 || downloads["vmlinuz"] != 0 {
		t.Fatalf("expected delta download of only initramfs.cpio.zst, got downloads=%+v", downloads)
	}
	gotBytes, err := os.ReadFile(filepath.Join(bootDir, "initramfs.cpio.zst"))
	if err != nil || string(gotBytes) != string(newInitramfs) {
		t.Fatalf("expected updated initramfs content, got %q err=%v", string(gotBytes), err)
	}
}

func TestServerUpdaterAllManagedBootAssetsDeltaUpdate(t *testing.T) {
	tmp := t.TempDir()
	exePath := filepath.Join(tmp, "lan-deploy.exe")
	bootDir := filepath.Join(tmp, "bootassets")
	if err := os.MkdirAll(bootDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	remoteFiles := map[string][]byte{
		"lan-deploy.exe":      []byte("same-exe"),
		"initramfs.cpio.zst":  []byte("new-initramfs-v2"),
		"vmlinuz":             []byte("same-vmlinuz"),
		"bcd_uefi.template":   []byte("new-bcd-uefi"),
		"bcd_legacy.template": []byte("same-bcd-legacy"),
		"shimx64.efi":         []byte("new-shimx64"),
		"grubx64.efi":         []byte("same-grubx64"),
		"undionly.kpxe":       []byte("same-undionly"),
	}

	// Write local state:
	// - initramfs.cpio.zst & shimx64.efi are outdated
	// - bcd/bcd_uefi.template is missing (bcd subdir exists only for bcd_legacy.template? test missing bcd/ subdir too by omitting bcd_legacy? Actually create bcd/ for legacy and omit uefi, or test both)
	// Let's omit bcd/ completely so Apply must create bootassets/bcd/ for both templates, and write unchanged vmlinuz/grub/undionly/exe.
	if err := os.WriteFile(exePath, remoteFiles["lan-deploy.exe"], 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "initramfs.cpio.zst"), []byte("old-initramfs"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "vmlinuz"), remoteFiles["vmlinuz"], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "shimx64.efi"), []byte("old-shimx64"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "grubx64.efi"), remoteFiles["grubx64.efi"], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "undionly.kpxe"), remoteFiles["undionly.kpxe"], 0o644); err != nil {
		t.Fatal(err)
	}

	shaHex := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}

	downloads := map[string]int{}
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/ngxccc/lan-deploy/releases/tags/latest":
			assets := []githubReleaseAsset{
				{Name: "SHA256SUMS.txt", Size: 600, BrowserDownloadURL: ts.URL + "/dl/SHA256SUMS.txt"},
			}
			for name, data := range remoteFiles {
				assets = append(assets, githubReleaseAsset{
					Name:               name,
					Size:               int64(len(data)),
					BrowserDownloadURL: ts.URL + "/dl/" + name,
				})
			}
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName: "latest",
				Name:    "latest-full-bootassets",
				HTMLURL: "https://github.com/ngxccc/lan-deploy/releases/tag/latest",
				Assets:  assets,
			})
		case "/dl/SHA256SUMS.txt":
			for name, data := range remoteFiles {
				fmt.Fprintf(w, "%s  %s\n", shaHex(data), name)
			}
		default:
			if strings.HasPrefix(r.URL.Path, "/dl/") {
				name := strings.TrimPrefix(r.URL.Path, "/dl/")
				if data, ok := remoteFiles[name]; ok {
					downloads[name]++
					_, _ = w.Write(data)
					return
				}
			}
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	upd := NewServerUpdater(ServerUpdaterOptions{
		CurrentVersion: "v1.0.0",
		APIBaseURL:     ts.URL,
		GOOS:           "windows",
		BootAssetsDir:  bootDir,
		ExecutablePath: func() (string, error) { return exePath, nil },
		HTTPClient:     ts.Client(),
		DownloadClient: ts.Client(),
	})

	st, err := upd.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !st.UpdateAvailable || len(st.Components) != 8 {
		t.Fatalf("expected UpdateAvailable=true and 8 components (1 binary + 7 bootassets), got avail=%v len=%d", st.UpdateAvailable, len(st.Components))
	}

	compByName := make(map[string]int, len(st.Components))
	for i, c := range st.Components {
		compByName[c.Name] = i
	}
	if st.Components[compByName["bcd_uefi.template"]].TargetRelPath != "bootassets/bcd/bcd_uefi.template" {
		t.Fatalf("unexpected bcd_uefi TargetRelPath: %q", st.Components[compByName["bcd_uefi.template"]].TargetRelPath)
	}
	if !st.Components[compByName["bcd_uefi.template"]].MissingLocally {
		t.Fatalf("expected bcd_uefi.template MissingLocally=true")
	}

	applied, err := upd.Apply(context.Background())
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if applied.RestartRequired {
		t.Fatalf("expected RestartRequired=false when only bootassets changed")
	}

	wantDownloaded := map[string]int{
		"initramfs.cpio.zst":  1,
		"bcd_uefi.template":   1,
		"bcd_legacy.template": 1,
		"shimx64.efi":         1,
	}
	for name := range remoteFiles {
		if downloads[name] != wantDownloaded[name] {
			t.Fatalf("asset %s download count=%d, want %d (all=%+v)", name, downloads[name], wantDownloaded[name], downloads)
		}
	}

	checkFile := func(rel string, want []byte) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(bootDir, rel))
		if err != nil || string(got) != string(want) {
			t.Fatalf("file %s got %q (err=%v), want %q", rel, string(got), err, string(want))
		}
	}
	checkFile("initramfs.cpio.zst", remoteFiles["initramfs.cpio.zst"])
	checkFile("shimx64.efi", remoteFiles["shimx64.efi"])
	checkFile(filepath.Join("bcd", "bcd_uefi.template"), remoteFiles["bcd_uefi.template"])
	checkFile(filepath.Join("bcd", "bcd_legacy.template"), remoteFiles["bcd_legacy.template"])
}

func TestServerUpdateApplyTriggersRestartCallback(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "lan-deploy")
	if err := os.WriteFile(exePath, []byte("old-binary"), 0o755); err != nil {
		t.Fatalf("write old exe: %v", err)
	}
	newBin := []byte("new-binary-v2")
	newSumArr := sha256.Sum256(newBin)
	newSum := hex.EncodeToString(newSumArr[:])

	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/ngxccc/lan-deploy/releases/tags/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "latest",
				"name":     "abc1234",
				"assets": []map[string]any{
					{"name": "lan-deploy", "size": len(newBin), "browser_download_url": ts.URL + "/bin"},
					{"name": "SHA256SUMS.txt", "size": 96, "browser_download_url": ts.URL + "/sums"},
				},
			})
		case "/sums":
			_, _ = w.Write([]byte(newSum + "  lan-deploy\n"))
		case "/bin":
			_, _ = w.Write(newBin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	upd := NewServerUpdater(ServerUpdaterOptions{
		CurrentVersion: "v1.0.0",
		APIBaseURL:     ts.URL,
		GOOS:           "linux",
		ExecutablePath: func() (string, error) { return exePath, nil },
		HTTPClient:     ts.Client(),
		DownloadClient: ts.Client(),
		AutoRestart:    true,
	})

	restarted := make(chan struct{}, 1)
	h := NewHTTPHandler(NewQueueManager(QueueOptions{}), NewScanner(dir), HTTPOptions{
		ServerUpdater: upd,
		OnRestartRequested: func() {
			select {
			case restarted <- struct{}{}:
			default:
			}
		},
	})
	defer h.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/server/update/apply", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "tự khởi động lại") {
		t.Fatalf("expected auto-restart message in response, got %s", rec.Body.String())
	}

	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected OnRestartRequested callback to be invoked after binary update")
	}
}

func TestDiscoverManagedBootAssetsIncludesNewReleaseAssets(t *testing.T) {
	sums := map[string]string{
		"lan-deploy":            "aaa",
		"lan-deploy.exe":        "bbb",
		"lan-deploy-agent.exe":  "ccc",
		"lan-deploy-bundle.zip": "ddd",
		"ipxe.efi":              "eee",
		"futureloader.efi":      "fff",
		"bcd_arm64.template":    "ggg",
	}
	assets := map[string]*githubReleaseAsset{
		"lan-deploy":            {Name: "lan-deploy", BrowserDownloadURL: "https://example.test/lan-deploy"},
		"lan-deploy.exe":        {Name: "lan-deploy.exe", BrowserDownloadURL: "https://example.test/lan-deploy.exe"},
		"lan-deploy-agent.exe":  {Name: "lan-deploy-agent.exe", BrowserDownloadURL: "https://example.test/lan-deploy-agent.exe"},
		"lan-deploy-bundle.zip": {Name: "lan-deploy-bundle.zip", BrowserDownloadURL: "https://example.test/bundle.zip"},
		"ipxe.efi":              {Name: "ipxe.efi", BrowserDownloadURL: "https://example.test/ipxe.efi"},
		"futureloader.efi":      {Name: "futureloader.efi", BrowserDownloadURL: "https://example.test/futureloader.efi"},
		"bcd_arm64.template":    {Name: "bcd_arm64.template", BrowserDownloadURL: "https://example.test/bcd_arm64.template"},
	}

	got := discoverManagedBootAssets(sums, assets)
	byName := make(map[string][]string, len(got))
	for _, spec := range got {
		byName[strings.ToLower(spec.assetName)] = spec.relParts
	}

	if parts, ok := byName["futureloader.efi"]; !ok || strings.Join(parts, "/") != "futureloader.efi" {
		t.Fatalf("expected futureloader.efi discovered at root, got %v (ok=%v)", parts, ok)
	}
	if parts, ok := byName["bcd_arm64.template"]; !ok || strings.Join(parts, "/") != "bcd/bcd_arm64.template" {
		t.Fatalf("expected bcd_arm64.template discovered under bcd/, got %v (ok=%v)", parts, ok)
	}
	for _, excluded := range []string{"lan-deploy", "lan-deploy.exe", "lan-deploy-agent.exe", "lan-deploy-bundle.zip"} {
		if _, exists := byName[excluded]; exists {
			t.Fatalf("expected %s to be excluded from boot assets", excluded)
		}
	}
}

func TestServerUpdateCheckInvalidatesSnapshotCache(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "lan-deploy.exe")
	if err := os.WriteFile(exePath, []byte("old-server-bin"), 0o644); err != nil {
		t.Fatal(err)
	}
	newBin := []byte("new-server-bin-v2")
	sumArr := sha256.Sum256(newBin)
	newSum := hex.EncodeToString(sumArr[:])

	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/ngxccc/lan-deploy/releases/tags/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "latest",
				"name":     "48aecdf",
				"assets": []map[string]any{
					{"name": "lan-deploy.exe", "size": len(newBin), "browser_download_url": ts.URL + "/bin"},
					{"name": "SHA256SUMS.txt", "size": 96, "browser_download_url": ts.URL + "/sums"},
				},
			})
		case "/sums":
			_, _ = w.Write([]byte(newSum + "  lan-deploy.exe\n"))
		case "/bin":
			_, _ = w.Write(newBin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	var h *HTTPHandler
	upd := NewServerUpdater(ServerUpdaterOptions{
		CurrentVersion: "dev",
		APIBaseURL:     ts.URL,
		GOOS:           "windows",
		ExecutablePath: func() (string, error) { return exePath, nil },
		HTTPClient:     ts.Client(),
		DownloadClient: ts.Client(),
		OnChange: func() {
			if h != nil {
				h.NotifyStateChange()
			}
		},
	})

	h = NewHTTPHandler(NewQueueManager(QueueOptions{}), NewScanner(dir), HTTPOptions{
		ServerUpdater: upd,
	})
	defer h.Close()

	// Warm /api/snapshot cache at initial rev (state = idle).
	getSnap := func() contract.ServerSnapshot {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
		req.RemoteAddr = "127.0.0.1:54321"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/snapshot expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var snap contract.ServerSnapshot
		if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
			t.Fatalf("decode snapshot: %v", err)
		}
		return snap
	}

	before := getSnap()
	if before.ServerUpdate == nil || before.ServerUpdate.State != "idle" {
		t.Fatalf("expected initial server_update state=idle, got %+v", before.ServerUpdate)
	}

	// Trigger POST /api/server/update/check.
	checkReq := httptest.NewRequest(http.MethodPost, "/api/server/update/check", nil)
	checkReq.RemoteAddr = "127.0.0.1:54321"
	checkRec := httptest.NewRecorder()
	h.ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("POST /api/server/update/check expected 200, got %d: %s", checkRec.Code, checkRec.Body.String())
	}

	// Subsequent /api/snapshot MUST reflect the fresh update state rather than stale cached idle state.
	after := getSnap()
	if after.Rev <= before.Rev {
		t.Fatalf("expected snapshot rev to advance after update check: before=%d after=%d", before.Rev, after.Rev)
	}
	if after.ServerUpdate == nil || after.ServerUpdate.State != "available" || !after.ServerUpdate.UpdateAvailable {
		t.Fatalf("expected server_update state=available after check, got %+v", after.ServerUpdate)
	}
	if len(after.ServerUpdate.Components) == 0 {
		t.Fatalf("expected server_update components to be populated after check")
	}
}

func TestReplaceAssetFileWindowsExeSwap(t *testing.T) {
	t.Run("replaces existing agent exe cleanly via .old swap", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "lan-deploy-agent.exe")
		tmp := target + ".update.tmp"
		if err := os.WriteFile(target, []byte("old-agent"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tmp, []byte("new-agent"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := replaceAssetFile(target, tmp, "windows"); err != nil {
			t.Fatalf("replaceAssetFile failed: %v", err)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "new-agent" {
			t.Fatalf("expected new-agent at target, got %q (err=%v)", string(got), err)
		}
		if _, err := os.Stat(target + ".old"); !os.IsNotExist(err) {
			t.Fatalf("expected unlocked .old backup to be removed immediately")
		}
	})

	t.Run("falls back to timestamped .old when .old cannot be removed", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "lan-deploy-agent.exe")
		tmp := target + ".update.tmp"
		if err := os.WriteFile(target, []byte("old-agent"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tmp, []byte("new-agent-v2"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(target+".old", "blocker"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := replaceAssetFile(target, tmp, "windows"); err != nil {
			t.Fatalf("replaceAssetFile failed with blocked .old: %v", err)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "new-agent-v2" {
			t.Fatalf("expected new-agent-v2 at target, got %q (err=%v)", string(got), err)
		}
	})

	t.Run("moves new agent exe directly when target does not exist yet", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "lan-deploy-agent.exe")
		tmp := target + ".update.tmp"
		if err := os.WriteFile(tmp, []byte("fresh-agent"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := replaceAssetFile(target, tmp, "windows"); err != nil {
			t.Fatalf("replaceAssetFile failed for new file: %v", err)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "fresh-agent" {
			t.Fatalf("expected fresh-agent at target, got %q (err=%v)", string(got), err)
		}
	})
}
