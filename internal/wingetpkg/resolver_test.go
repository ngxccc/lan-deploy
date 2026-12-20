package wingetpkg

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestManifestRepoPath(t *testing.T) {
	cases := map[string]string{
		"Google.Chrome":       "manifests/g/Google/Chrome",
		"7zip.7zip":           "manifests/7/7zip/7zip",
		"Python.Python.3.12":  "manifests/p/Python/Python/3/12",
		"Notepad++.Notepad++": "manifests/n/Notepad++/Notepad++",
	}
	for id, want := range cases {
		if got := ManifestRepoPath(id); got != want {
			t.Errorf("ManifestRepoPath(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestParseInstallerYAMLPrefersX64MachineAndDerivesSilentSwitches(t *testing.T) {
	t.Run("Chrome MSI with root InstallerType", func(t *testing.T) {
		yaml := `
PackageIdentifier: Google.Chrome
PackageVersion: 131.0.6778.86
InstallerType: msi
Scope: machine
Installers:
- Architecture: x86
  InstallerUrl: https://dl.google.com/dl/chrome/install/googlechromestandaloneenterprise.msi
  InstallerSha256: 1111111111111111111111111111111111111111111111111111111111111111
- Architecture: x64
  InstallerUrl: https://dl.google.com/dl/chrome/install/googlechromestandaloneenterprise64.msi
  InstallerSha256: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
ManifestType: installer
`
		res, err := ParseInstallerYAML("Google.Chrome", "131.0.6778.86", yaml)
		if err != nil {
			t.Fatalf("ParseInstallerYAML failed: %v", err)
		}
		if res.InstallerType != "msi" {
			t.Fatalf("InstallerType = %q, want msi", res.InstallerType)
		}
		if !strings.HasSuffix(res.URL, "googlechromestandaloneenterprise64.msi") {
			t.Fatalf("expected x64 URL, got %q", res.URL)
		}
		if res.SHA256 != strings.Repeat("a", 64) {
			t.Fatalf("SHA256 = %q, want lowercase 64x 'a'", res.SHA256)
		}
		if res.SilentArgs != "" {
			t.Fatalf("expected empty extra silent args for plain MSI, got %q", res.SilentArgs)
		}
	})

	t.Run("VS Code Inno installer derives silent switches and prefers machine scope", func(t *testing.T) {
		yaml := `
PackageIdentifier: Microsoft.VisualStudioCode
PackageVersion: 1.96.0
InstallerType: inno
InstallerSwitches:
  Custom: '/MERGETASKS="!runcode"'
Installers:
- Architecture: x64
  Scope: user
  InstallerUrl: https://update.code.visualstudio.com/1.96.0/win32-x64-user/stable
  InstallerSha256: 2222222222222222222222222222222222222222222222222222222222222222
- Architecture: x64
  Scope: machine
  InstallerUrl: https://update.code.visualstudio.com/1.96.0/win32-x64/stable
  InstallerSha256: 3333333333333333333333333333333333333333333333333333333333333333
- Architecture: arm64
  Scope: machine
  InstallerUrl: https://update.code.visualstudio.com/1.96.0/win32-arm64/stable
  InstallerSha256: 4444444444444444444444444444444444444444444444444444444444444444
`
		res, err := ParseInstallerYAML("Microsoft.VisualStudioCode", "1.96.0", yaml)
		if err != nil {
			t.Fatalf("ParseInstallerYAML failed: %v", err)
		}
		if !strings.Contains(res.URL, "/win32-x64/stable") {
			t.Fatalf("expected x64 machine installer, got %q", res.URL)
		}
		if !strings.Contains(res.SilentArgs, "/VERYSILENT") || !strings.Contains(res.SilentArgs, `!runcode`) {
			t.Fatalf("unexpected SilentArgs: %q", res.SilentArgs)
		}
	})

	t.Run("MSIX-only package returns clear Windows Lite error", func(t *testing.T) {
		yaml := `
InstallerType: msix
Installers:
- Architecture: x64
  InstallerUrl: https://example.com/storeapp.msixbundle
  InstallerSha256: 5555555555555555555555555555555555555555555555555555555555555555
`
		_, err := ParseInstallerYAML("Vendor.StoreOnly", "1.0.0", yaml)
		if err == nil || !strings.Contains(err.Error(), "MSIX") {
			t.Fatalf("expected clear MSIX incompatibility error, got %v", err)
		}
	})
}

func TestResolverFetchesLatestNumericVersionAndCaches(t *testing.T) {
	var hits int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		switch r.URL.Path {
		case "/manifests/7/7zip/7zip":
			_ = json.NewEncoder(w).Encode([]githubContentItem{
				{Name: "9.20", Type: "dir"},
				{Name: "24.08", Type: "dir"},
				{Name: "24.09", Type: "dir"},
			})
		case "/manifests/7/7zip/7zip/24.09":
			_ = json.NewEncoder(w).Encode([]githubContentItem{
				{Name: "7zip.7zip.yaml", Type: "file", DownloadURL: srv.URL + "/raw/ver.yaml"},
				{Name: "7zip.7zip.installer.yaml", Type: "file", DownloadURL: srv.URL + "/raw/7zip.installer.yaml"},
			})
		case "/raw/7zip.installer.yaml":
			_, _ = w.Write([]byte(`
Installers:
- Architecture: x64
  InstallerType: msi
  InstallerUrl: https://www.7-zip.org/a/7z2409-x64.msi
  InstallerSha256: BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB
`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res := NewResolver(srv.Client())
	res.APIBaseURL = srv.URL
	res.CacheTTL = time.Hour

	got1, err := res.Resolve(context.Background(), "7zip.7zip")
	if err != nil {
		t.Fatalf("first Resolve failed: %v", err)
	}
	if got1.Version != "24.09" || !strings.HasSuffix(got1.URL, "7z2409-x64.msi") {
		t.Fatalf("unexpected resolved installer: %+v", got1)
	}
	firstHits := atomic.LoadInt32(&hits)
	if firstHits != 3 {
		t.Fatalf("expected 3 upstream requests on cache miss, got %d", firstHits)
	}

	// Second call (even case-insensitive) must hit in-memory cache with 0 upstream requests.
	got2, err := res.Resolve(context.Background(), "7ZIP.7ZIP")
	if err != nil {
		t.Fatalf("second Resolve failed: %v", err)
	}
	if got2 != got1 {
		t.Fatalf("cached result mismatch: %+v vs %+v", got2, got1)
	}
	if atomic.LoadInt32(&hits) != firstHits {
		t.Fatalf("expected cache hit with 0 extra HTTP requests, got %d total", atomic.LoadInt32(&hits))
	}
}

func TestResolveSkipsSubPackageDirsLikeChromeEXE(t *testing.T) {
	const chromeYAML = `PackageIdentifier: Google.Chrome
PackageVersion: 132.0.6834.83
Installers:
  - Architecture: x64
    InstallerType: msi
    InstallerUrl: https://dl.google.com/dl/chrome/install/googlechromestandaloneenterprise64.msi
    InstallerSha256: 0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF
`
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifests/g/Google/Chrome":
			_, _ = w.Write([]byte(`[
				{"name":"131.0.6778.205","type":"dir"},
				{"name":"132.0.6834.83","type":"dir"},
				{"name":"Beta","type":"dir"},
				{"name":"Canary","type":"dir"},
				{"name":"Dev","type":"dir"},
				{"name":"EXE","type":"dir"}
			]`))
		case "/manifests/g/Google/Chrome/132.0.6834.83":
			_, _ = w.Write([]byte(`[{"name":"Google.Chrome.installer.yaml","type":"file","download_url":"` + srvURL + `/raw/chrome.yaml"}]`))
		case "/raw/chrome.yaml":
			_, _ = w.Write([]byte(chromeYAML))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	res := NewResolver(srv.Client())
	res.APIBaseURL = srv.URL
	got, err := res.Resolve(context.Background(), "Google.Chrome")
	if err != nil {
		t.Fatalf("Resolve(Google.Chrome) failed: %v", err)
	}
	if got.Version != "132.0.6834.83" {
		t.Fatalf("expected version 132.0.6834.83, got %q", got.Version)
	}
	if got.InstallerType != "msi" {
		t.Fatalf("expected msi installer, got %q", got.InstallerType)
	}
}
