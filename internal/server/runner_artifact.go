package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
)

const runnerResolveCacheTTL = 10 * time.Second

// WindowsRunnerResolver locates and caches metadata (size, mtime, SHA-256) for the
// Windows multi-call `lan-deploy.exe` binary hosted to Linux PXE agents during Post-Install staging.
type WindowsRunnerResolver struct {
	explicitPath string
	rootDir      string
	version      string
	goos         string
	selfExe      func() (string, error)
	now          func() time.Time

	mu                sync.RWMutex
	cachedPath        string
	cachedSize        int64
	cachedModTime     time.Time
	cachedSHA256      string
	resolveCached     bool
	resolveCheckedAt  time.Time
	resolveCachedPath string
	resolveCachedMeta contract.RunnerArtifactMeta
}

// NewWindowsRunnerResolver constructs a resolver scoped to explicitPath and workspace rootDir.
func NewWindowsRunnerResolver(explicitPath, rootDir, version string) *WindowsRunnerResolver {
	v := strings.TrimSpace(version)
	if v == "" {
		v = "dev"
	}
	return &WindowsRunnerResolver{
		explicitPath: strings.TrimSpace(explicitPath),
		rootDir:      strings.TrimSpace(rootDir),
		version:      v,
		goos:         runtime.GOOS,
		selfExe:      os.Executable,
		now:          time.Now,
	}
}

func (r *WindowsRunnerResolver) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

type runnerCandidate struct {
	path   string
	source string
}

func (r *WindowsRunnerResolver) candidates() []runnerCandidate {
	var list []runnerCandidate
	seen := make(map[string]struct{})
	add := func(p, src string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		key := clean
		if r.goos == "windows" {
			key = strings.ToLower(clean)
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		list = append(list, runnerCandidate{path: clean, source: src})
	}

	if r.explicitPath != "" {
		add(r.explicitPath, "explicit")
	}

	var exePath string
	if r.selfExe != nil {
		if p, err := r.selfExe(); err == nil {
			exePath = strings.TrimSpace(p)
		}
	}
	if r.rootDir != "" {
		add(filepath.Join(r.rootDir, filepath.FromSlash(contract.AgentExeRel)), "bin")
		add(filepath.Join(r.rootDir, "dist", contract.PostInstallWindowsExeName), "dist")
		add(filepath.Join(r.rootDir, contract.PostInstallWindowsExeName), "workspace")
	}

	if exePath != "" {
		add(filepath.Join(filepath.Dir(exePath), filepath.FromSlash(contract.AgentExeRel)), "bin")
		add(filepath.Join(filepath.Dir(exePath), contract.PostInstallWindowsExeName), "sibling")
	}

	return list
}

// Resolve returns the filesystem path and typed contract metadata of the first valid PE
// `lan-deploy.exe` found in resolution order, or Available=false when none is available.
func (r *WindowsRunnerResolver) Resolve() (string, contract.RunnerArtifactMeta) {
	now := r.currentTime()
	r.mu.RLock()
	if r.resolveCached && now.Sub(r.resolveCheckedAt) < runnerResolveCacheTTL {
		p, m := r.resolveCachedPath, r.resolveCachedMeta
		r.mu.RUnlock()
		return p, m
	}
	r.mu.RUnlock()

	meta := contract.RunnerArtifactMeta{
		OS:           "windows",
		Arch:         "amd64",
		Version:      r.version,
		Available:    false,
		DownloadPath: contract.RouteWinRunnerBinary,
	}
	foundPath := ""

	for _, cand := range r.candidates() {
		info, err := os.Stat(cand.path)
		if err != nil || info.IsDir() || info.Size() < 64 {
			continue
		}
		shaHex, ok := r.validateAndHash(cand.path, info)
		if !ok {
			continue
		}
		meta.Available = true
		meta.SizeBytes = info.Size()
		meta.SHA256 = shaHex
		meta.Source = cand.source
		foundPath = cand.path
		break
	}

	if meta.Available {
		r.mu.Lock()
		r.resolveCached = true
		r.resolveCheckedAt = now
		r.resolveCachedPath = foundPath
		r.resolveCachedMeta = meta
		r.mu.Unlock()
	}
	return foundPath, meta
}

func (r *WindowsRunnerResolver) validateAndHash(path string, info os.FileInfo) (string, bool) {
	r.mu.RLock()
	if r.cachedPath == path && r.cachedSize == info.Size() && r.cachedModTime.Equal(info.ModTime()) && r.cachedSHA256 != "" {
		sha := r.cachedSHA256
		r.mu.RUnlock()
		return sha, true
	}
	r.mu.RUnlock()

	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()

	hdr := make([]byte, 512)
	n, err := io.ReadFull(f, hdr)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", false
	}
	if !contract.IsValidPEHeader(hdr[:n]) {
		return "", false
	}

	h := sha256.New()
	_, _ = h.Write(hdr[:n])
	if _, err := io.Copy(h, f); err != nil {
		return "", false
	}
	shaHex := hex.EncodeToString(h.Sum(nil))

	r.mu.Lock()
	r.cachedPath = path
	r.cachedSize = info.Size()
	r.cachedModTime = info.ModTime()
	r.cachedSHA256 = shaHex
	r.mu.Unlock()

	return shaHex, true
}
