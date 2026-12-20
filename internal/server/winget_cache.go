package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/wingetpkg"
)

const (
	maxWingetCacheFileBytes = 2 * 1024 * 1024 * 1024 // 2 GiB safety cap per installer
	wingetCacheDownloadUA   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

type wingetInFlight struct {
	done chan struct{}
	path string
	err  error
}

// WingetCacheManager downloads Winget-Lite vendor installers once onto the LAN server
// (with SHA-256 verification and singleflight deduplication) and serves them over HTTP
// to isolated lab clients that have no Internet or DNS access.
type WingetCacheManager struct {
	cacheDir   string
	httpClient *http.Client

	mu       sync.Mutex
	inFlight map[string]*wingetInFlight
}

// NewWingetCacheManager creates a cache manager rooted at <postInstallDir>/winget-cache.
func NewWingetCacheManager(postInstallDir string, client *http.Client) *WingetCacheManager {
	dir := ""
	if strings.TrimSpace(postInstallDir) != "" {
		dir = filepath.Join(postInstallDir, contract.WingetCacheSubdir)
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Minute}
	}
	return &WingetCacheManager{
		cacheDir:   dir,
		httpClient: client,
		inFlight:   make(map[string]*wingetInFlight),
	}
}

// CacheDir returns the on-disk directory used to store cached Winget installers.
func (m *WingetCacheManager) CacheDir() string {
	if m == nil {
		return ""
	}
	return m.cacheDir
}

// EnsureCached guarantees that the resolved installer exists on disk in cacheDir
// (verifying SHA-256 when provided) and returns its absolute local file path.
// Concurrent requests for the same package share a single upstream download.
func (m *WingetCacheManager) EnsureCached(ctx context.Context, resolved wingetpkg.ResolvedInstaller) (string, error) {
	if m == nil || strings.TrimSpace(m.cacheDir) == "" {
		return "", errors.New("winget cache directory is not configured")
	}
	if strings.TrimSpace(resolved.URL) == "" {
		return "", errors.New("resolved installer URL is empty")
	}

	destPath := filepath.Join(m.cacheDir, wingetCacheFilename(resolved))
	if fileMatchesCache(destPath, resolved.SHA256) {
		return destPath, nil
	}

	m.mu.Lock()
	if call, ok := m.inFlight[destPath]; ok {
		m.mu.Unlock()
		select {
		case <-call.done:
			return call.path, call.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	call := &wingetInFlight{done: make(chan struct{})}
	m.inFlight[destPath] = call
	m.mu.Unlock()

	// Detach from a single caller's cancellation if other lab PCs may also wait,
	// while still bounding the download with a generous 15-minute ceiling.
	dlCtx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	path, err := m.downloadAndVerify(dlCtx, resolved, destPath)
	cancel()

	call.path = path
	call.err = err
	close(call.done)

	m.mu.Lock()
	delete(m.inFlight, destPath)
	m.mu.Unlock()

	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return path, nil
}

func (m *WingetCacheManager) downloadAndVerify(ctx context.Context, resolved wingetpkg.ResolvedInstaller, destPath string) (string, error) {
	if err := os.MkdirAll(m.cacheDir, 0o755); err != nil {
		return "", fmt.Errorf("create winget cache dir: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resolved.URL, nil)
	if err != nil {
		return "", fmt.Errorf("create download request: %w", err)
	}
	req.Header.Set("User-Agent", wingetCacheDownloadUA)
	req.Header.Set("Accept", "*/*")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download upstream installer: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upstream installer HTTP %d", resp.StatusCode)
	}

	tmp, err := os.CreateTemp(m.cacheDir, ".winget-dl-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temp cache file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(resp.Body, maxWingetCacheFileBytes+1))
	if err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write cached installer: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close cached installer: %w", err)
	}
	if written == 0 {
		return "", errors.New("upstream installer is empty (0 bytes)")
	}
	if written > maxWingetCacheFileBytes {
		return "", fmt.Errorf("upstream installer exceeds %d GiB limit", maxWingetCacheFileBytes/(1024*1024*1024))
	}

	wantHash := strings.ToLower(strings.TrimSpace(resolved.SHA256))
	gotHash := hex.EncodeToString(hasher.Sum(nil))
	if wantHash != "" && gotHash != wantHash {
		return "", fmt.Errorf("SHA-256 mismatch for %s: expected %s, got %s", resolved.PackageID, wantHash, gotHash)
	}

	if err := os.Rename(tmpPath, destPath); err != nil {
		return "", fmt.Errorf("commit cached installer: %w", err)
	}
	cleanup = false
	return destPath, nil
}

func fileMatchesCache(path, wantSHA256 string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return false
	}
	want := strings.ToLower(strings.TrimSpace(wantSHA256))
	if want == "" {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == want
}

func wingetCacheFilename(resolved wingetpkg.ResolvedInstaller) string {
	ext := ".exe"
	switch strings.ToLower(strings.TrimSpace(resolved.InstallerType)) {
	case "msi", "wix":
		ext = ".msi"
	}
	pkg := sanitizeCacheToken(resolved.PackageID)
	if pkg == "" {
		pkg = "package"
	}
	ver := sanitizeCacheToken(resolved.Version)
	if ver == "" {
		ver = "latest"
	}
	hashPrefix := sanitizeCacheToken(strings.ToLower(strings.TrimSpace(resolved.SHA256)))
	if len(hashPrefix) > 12 {
		hashPrefix = hashPrefix[:12]
	}
	if hashPrefix != "" {
		return fmt.Sprintf("%s-%s-%s%s", pkg, ver, hashPrefix, ext)
	}
	return fmt.Sprintf("%s-%s%s", pkg, ver, ext)
}

func sanitizeCacheToken(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "._- ")
}
