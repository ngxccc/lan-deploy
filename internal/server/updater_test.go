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
	})
}
