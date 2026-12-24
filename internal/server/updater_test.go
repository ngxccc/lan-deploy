package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
)

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestValidateManifestTargetPath(t *testing.T) {
	okPaths := []string{
		"lan-deploy",
		"lan-deploy.exe",
		"bin/lan-deploy-agent.exe",
		"bootassets/pxe/shimx64.efi",
		"bootassets/linux/initramfs.cpio.zst",
		"bootassets/bcd/bcd_uefi.template",
	}
	for _, p := range okPaths {
		got, err := contract.ValidateManifestTargetPath(p)
		if err != nil {
			t.Errorf("ValidateManifestTargetPath(%q) unexpected error: %v", p, err)
		}
		if got != p {
			t.Errorf("ValidateManifestTargetPath(%q) = %q, want %q", p, got, p)
		}
	}

	badPaths := []string{
		"",
		"/etc/passwd",
		"../lan-deploy.exe",
		"bootassets/../../state/config.json",
		"bootassets\\pxe\\shimx64.efi",
		"state/config.json",
		"data/images/win11.wim",
		"other/file.bin",
	}
	for _, p := range badPaths {
		if _, err := contract.ValidateManifestTargetPath(p); err == nil {
			t.Errorf("ValidateManifestTargetPath(%q) expected error, got nil", p)
		}
	}
}

func TestServerUpdaterManifestDeltaApply(t *testing.T) {
	root := t.TempDir()
	bootDir := filepath.Join(root, "bootassets")
	exePath := filepath.Join(root, "lan-deploy.exe")

	binBytes := []byte("same-server-binary")
	oldInit := []byte("old-initramfs")
	newInit := []byte("new-initramfs-v2")
	vmlinuz := []byte("same-kernel")
	agentBytes := []byte("new-agent-exe")

	if err := os.WriteFile(exePath, binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bootDir, "linux"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "linux", "initramfs.cpio.zst"), oldInit, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "linux", "vmlinuz"), vmlinuz, 0o644); err != nil {
		t.Fatal(err)
	}

	downloads := map[string]int{}
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/ngxccc/lan-deploy/releases/tags/latest":
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName: "latest",
				Name:    "abc1234",
				HTMLURL: ts.URL + "/releases/latest",
				Assets: []githubReleaseAsset{
					{Name: "release-manifest.json", Size: 512, BrowserDownloadURL: ts.URL + "/dl/release-manifest.json"},
					{Name: "lan-deploy.exe", Size: int64(len(binBytes)), BrowserDownloadURL: ts.URL + "/dl/lan-deploy.exe"},
					{Name: "lan-deploy-agent.exe", Size: int64(len(agentBytes)), BrowserDownloadURL: ts.URL + "/dl/lan-deploy-agent.exe"},
					{Name: "initramfs.cpio.zst", Size: int64(len(newInit)), BrowserDownloadURL: ts.URL + "/dl/initramfs.cpio.zst"},
					{Name: "vmlinuz", Size: int64(len(vmlinuz)), BrowserDownloadURL: ts.URL + "/dl/vmlinuz"},
				},
			})
		case "/dl/release-manifest.json":
			_ = json.NewEncoder(w).Encode(contract.ReleaseManifest{
				Version: "abc1234",
				Assets: []contract.ReleaseManifestAsset{
					{Name: "lan-deploy.exe", TargetRelPath: "lan-deploy.exe", SHA256: sha256HexBytes(binBytes), SizeBytes: int64(len(binBytes))},
					{Name: "lan-deploy-agent.exe", TargetRelPath: "bin/lan-deploy-agent.exe", SHA256: sha256HexBytes(agentBytes), SizeBytes: int64(len(agentBytes))},
					{Name: "initramfs.cpio.zst", TargetRelPath: "bootassets/linux/initramfs.cpio.zst", SHA256: sha256HexBytes(newInit), SizeBytes: int64(len(newInit))},
					{Name: "vmlinuz", TargetRelPath: "bootassets/linux/vmlinuz", SHA256: sha256HexBytes(vmlinuz), SizeBytes: int64(len(vmlinuz))},
				},
			})
		case "/dl/initramfs.cpio.zst":
			downloads["initramfs.cpio.zst"]++
			_, _ = w.Write(newInit)
		case "/dl/lan-deploy-agent.exe":
			downloads["lan-deploy-agent.exe"]++
			_, _ = w.Write(agentBytes)
		case "/dl/lan-deploy.exe":
			downloads["lan-deploy.exe"]++
			_, _ = w.Write(binBytes)
		case "/dl/vmlinuz":
			downloads["vmlinuz"]++
			_, _ = w.Write(vmlinuz)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	updater := NewServerUpdater(ServerUpdaterOptions{
		CurrentVersion: "dev",
		APIBaseURL:     ts.URL,
		GOOS:           "windows",
		RuntimeDir:     root,
		BootAssetsDir:  bootDir,
		ExecutablePath: func() (string, error) { return exePath, nil },
	})

	st, err := updater.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if !st.UpdateAvailable {
		t.Fatalf("expected UpdateAvailable=true, got %+v", st)
	}

	// BootstrapMissing must fetch ONLY the missing agent binary, NOT overwrite old initramfs!
	stBoot, err := updater.BootstrapMissing(context.Background())
	if err != nil {
		t.Fatalf("BootstrapMissing failed: %v", err)
	}
	if downloads["lan-deploy-agent.exe"] != 1 {
		t.Fatalf("expected BootstrapMissing to fetch missing agent once, got %+v", downloads)
	}
	if downloads["initramfs.cpio.zst"] != 0 || downloads["lan-deploy.exe"] != 0 {
		t.Fatalf("BootstrapMissing must not overwrite existing files, got downloads=%+v", downloads)
	}
	if !stBoot.UpdateAvailable {
		t.Fatalf("expected outdated initramfs to still show UpdateAvailable=true after bootstrap")
	}

	// Apply fetches the remaining changed initramfs only.
	stApply, err := updater.Apply(context.Background())
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if downloads["initramfs.cpio.zst"] != 1 || downloads["lan-deploy.exe"] != 0 || downloads["vmlinuz"] != 0 {
		t.Fatalf("expected delta download of initramfs only, got downloads=%+v", downloads)
	}
	if stApply.UpdateAvailable {
		t.Fatalf("expected UpdateAvailable=false after Apply, got %+v", stApply)
	}
	gotInit, err := os.ReadFile(filepath.Join(bootDir, "linux", "initramfs.cpio.zst"))
	if err != nil || string(gotInit) != string(newInit) {
		t.Fatalf("initramfs content = %q err=%v, want %q", string(gotInit), err, string(newInit))
	}
	gotAgent, err := os.ReadFile(filepath.Join(root, "bin", "lan-deploy-agent.exe"))
	if err != nil || string(gotAgent) != string(agentBytes) {
		t.Fatalf("agent content = %q err=%v, want %q", string(gotAgent), err, string(agentBytes))
	}
}

func TestServerUpdaterRejectsMissingAndTraversalManifest(t *testing.T) {
	t.Run("missing manifest fails closed", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName: "latest",
				Assets:  []githubReleaseAsset{{Name: "lan-deploy.exe", BrowserDownloadURL: "http://example.invalid/bin"}},
			})
		}))
		defer ts.Close()

		u := NewServerUpdater(ServerUpdaterOptions{APIBaseURL: ts.URL, GOOS: "windows"})
		if _, err := u.Check(context.Background()); err == nil || !strings.Contains(err.Error(), contract.ReleaseManifestFileName) {
			t.Fatalf("expected error mentioning %s, got %v", contract.ReleaseManifestFileName, err)
		}
	})

	t.Run("traversal path fails closed", func(t *testing.T) {
		var ts *httptest.Server
		ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/dl/release-manifest.json" {
				_ = json.NewEncoder(w).Encode(contract.ReleaseManifest{
					Version: "bad",
					Assets: []contract.ReleaseManifestAsset{
						{Name: "evil", TargetRelPath: "../state/config.json", SHA256: sha256HexBytes([]byte("x"))},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName: "latest",
				Assets: []githubReleaseAsset{
					{Name: "release-manifest.json", BrowserDownloadURL: ts.URL + "/dl/release-manifest.json"},
				},
			})
		}))
		defer ts.Close()

		u := NewServerUpdater(ServerUpdaterOptions{APIBaseURL: ts.URL, GOOS: "windows"})
		if _, err := u.Check(context.Background()); err == nil {
			t.Fatal("expected traversal manifest to fail closed")
		}
	})
}

func TestParseSHA256SumsAndCleanup(t *testing.T) {
	sum := sha256HexBytes([]byte("hello"))
	parsed := ParseSHA256Sums(sum + "  ./bootassets/pxe/shimx64.efi\n# comment\n")
	if parsed["shimx64.efi"] != sum {
		t.Fatalf("parsed shimx64.efi = %q, want %q", parsed["shimx64.efi"], sum)
	}

	dir := t.TempDir()
	exe := filepath.Join(dir, "lan-deploy.exe")
	old := exe + ".old"
	_ = os.WriteFile(old, []byte("old"), 0o644)
	CleanupStaleOldBinary(exe)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("expected stale .old binary to be removed, err=%v", err)
	}
}
