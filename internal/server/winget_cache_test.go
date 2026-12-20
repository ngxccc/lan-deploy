package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/wingetpkg"
)

func TestWingetCacheManagerSingleflightAndSHA256(t *testing.T) {
	payload := bytes.Repeat([]byte("CHROME-MSI-DATA-"), 256)
	sum := sha256.Sum256(payload)
	wantHash := hex.EncodeToString(sum[:])

	var upstreamHits int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&upstreamHits, 1)
		time.Sleep(40 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer origin.Close()

	mgr := NewWingetCacheManager(t.TempDir(), origin.Client())
	resolved := wingetpkg.ResolvedInstaller{
		PackageID:     "Google.Chrome",
		Version:       "131.0.0.1",
		URL:           origin.URL + "/chrome64.msi",
		SHA256:        wantHash,
		InstallerType: "msi",
	}

	// 5 concurrent lab clients should trigger only 1 upstream download.
	const clients = 5
	var wg sync.WaitGroup
	paths := make([]string, clients)
	errs := make([]error, clients)
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			paths[idx], errs[idx] = mgr.EnsureCached(context.Background(), resolved)
		}(i)
	}
	wg.Wait()

	for i := 0; i < clients; i++ {
		if errs[i] != nil {
			t.Fatalf("client %d EnsureCached failed: %v", i, errs[i])
		}
		if paths[i] != paths[0] {
			t.Fatalf("client %d path = %q, want %q", i, paths[i], paths[0])
		}
	}
	if got := atomic.LoadInt32(&upstreamHits); got != 1 {
		t.Fatalf("expected 1 upstream download across %d concurrent clients, got %d", clients, got)
	}

	// Subsequent call hits disk cache directly (still 1 upstream hit total).
	if _, err := mgr.EnsureCached(context.Background(), resolved); err != nil {
		t.Fatalf("cached hit failed: %v", err)
	}
	if got := atomic.LoadInt32(&upstreamHits); got != 1 {
		t.Fatalf("expected cache hit with 1 total upstream hit, got %d", got)
	}

	// Bad SHA-256 must fail verification cleanly.
	bad := resolved
	bad.SHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := mgr.EnsureCached(context.Background(), bad); err == nil {
		t.Fatalf("expected SHA-256 mismatch error")
	}
}

func TestHTTPWingetResolveAndDownloadProxy(t *testing.T) {
	payload := []byte("MOCK-7ZIP-INSTALLER-BYTES")
	sum := sha256.Sum256(payload)
	wantHash := hex.EncodeToString(sum[:])

	var dlHits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifests/7/7zip/7zip":
			_ = json.NewEncoder(w).Encode([]map[string]string{{"name": "24.09", "type": "dir"}})
		case "/manifests/7/7zip/7zip/24.09":
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"name": "7zip.7zip.installer.yaml", "type": "file", "download_url": "http://" + r.Host + "/yaml/7zip.yaml"},
			})
		case "/yaml/7zip.yaml":
			_, _ = io.WriteString(w, "PackageIdentifier: 7zip.7zip\nPackageVersion: 24.09\nInstallerType: msi\nInstallers:\n  - Architecture: x64\n    InstallerUrl: http://"+r.Host+"/bin/7z2409-x64.msi\n    InstallerSha256: "+wantHash+"\n")
		case "/bin/7z2409-x64.msi":
			atomic.AddInt32(&dlHits, 1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	scanner := NewScanner(t.TempDir())
	q := NewQueueManager(QueueOptions{Scanner: scanner})
	resolver := wingetpkg.NewResolver(upstream.Client())
	resolver.APIBaseURL = upstream.URL
	h := NewHTTPHandler(q, scanner, HTTPOptions{
		ServerIP:       "127.0.0.1",
		HTTPPort:       8080,
		WingetResolver: resolver,
	})
	h.wingetCache = NewWingetCacheManager(scanner.PostInstallDir(), upstream.Client())

	ts := httptest.NewServer(h)
	defer ts.Close()

	// 1. /api/winget/resolve returns both upstream URL and lan_download_url.
	resResp, err := http.Get(ts.URL + contract.RouteWingetResolve + "?id=7zip.7zip")
	if err != nil {
		t.Fatalf("GET resolve: %v", err)
	}
	var resolved wingetpkg.ResolvedInstaller
	if err := json.NewDecoder(resResp.Body).Decode(&resolved); err != nil {
		t.Fatalf("decode resolve: %v", err)
	}
	_ = resResp.Body.Close()
	if resolved.LANDownloadURL != "/api/winget/download?id=7zip.7zip" {
		t.Fatalf("LANDownloadURL = %q, want /api/winget/download?id=7zip.7zip", resolved.LANDownloadURL)
	}

	// 2. Two sequential client downloads via LAN proxy only hit upstream once.
	for i := 0; i < 2; i++ {
		dlResp, err := http.Get(ts.URL + resolved.LANDownloadURL)
		if err != nil {
			t.Fatalf("download %d: %v", i, err)
		}
		got, _ := io.ReadAll(dlResp.Body)
		_ = dlResp.Body.Close()
		if dlResp.StatusCode != http.StatusOK || !bytes.Equal(got, payload) {
			t.Fatalf("download %d status=%d len=%d", i, dlResp.StatusCode, len(got))
		}
	}
	if got := atomic.LoadInt32(&dlHits); got != 1 {
		t.Fatalf("expected 1 upstream installer download, got %d", got)
	}
}
