package wingetpkg

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
)

const (
	// DefaultGitHubContentsBase points to Microsoft's public winget-pkgs community manifest repository.
	DefaultGitHubContentsBase = "https://api.github.com/repos/microsoft/winget-pkgs/contents"
	defaultCacheTTL           = 6 * time.Hour
	maxManifestBytes          = 1 << 20 // 1 MiB safety cap for YAML manifest downloads
	resolverUserAgent         = "lan-deploy-winget-lite/1.0"
)

// ResolvedInstaller holds direct installer metadata parsed from a winget-pkgs manifest.
type ResolvedInstaller struct {
	PackageID      string `json:"package_id"`
	Version        string `json:"version"`
	URL            string `json:"url"`
	SHA256         string `json:"sha256,omitempty"`
	InstallerType  string `json:"installer_type"`
	SilentArgs     string `json:"silent_args,omitempty"`
	LANDownloadURL string `json:"lan_download_url,omitempty"`
}

type cachedEntry struct {
	item      ResolvedInstaller
	expiresAt time.Time
}

type inflightResolve struct {
	done chan struct{}
	item ResolvedInstaller
	err  error
}

// Resolver resolves Winget Package IDs to official direct HTTPS installer metadata with TTL caching.
type Resolver struct {
	APIBaseURL string
	HTTPClient *http.Client
	CacheTTL   time.Duration
	Now        func() time.Time

	mu       sync.Mutex
	cache    map[string]cachedEntry
	inflight map[string]*inflightResolve
}

// NewResolver creates a Resolver with a 6-hour TTL cache.
func NewResolver(client *http.Client) *Resolver {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &Resolver{
		APIBaseURL: DefaultGitHubContentsBase,
		HTTPClient: client,
		CacheTTL:   defaultCacheTTL,
		Now:        time.Now,
		cache:      make(map[string]cachedEntry),
		inflight:   make(map[string]*inflightResolve),
	}
}

type githubContentItem struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	DownloadURL string `json:"download_url"`
}

// Resolve resolves pkgID (e.g. "Google.Chrome", "7zip.7zip") to its latest 64-bit direct HTTPS installer.
func (r *Resolver) Resolve(ctx context.Context, pkgID string) (ResolvedInstaller, error) {
	pkgID = strings.TrimSpace(pkgID)
	if err := contract.ValidateWingetPackageID(pkgID); err != nil {
		return ResolvedInstaller{}, err
	}

	nowFn := r.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	ttl := r.CacheTTL
	if ttl <= 0 {
		ttl = defaultCacheTTL
	}
	cacheKey := strings.ToLower(pkgID)

	now := nowFn()
	r.mu.Lock()
	if r.cache != nil {
		if entry, ok := r.cache[cacheKey]; ok {
			if now.Before(entry.expiresAt) {
				r.mu.Unlock()
				return entry.item, nil
			}
			delete(r.cache, cacheKey)
		}
	}
	if r.inflight == nil {
		r.inflight = make(map[string]*inflightResolve)
	}
	if call, inProgress := r.inflight[cacheKey]; inProgress {
		r.mu.Unlock()
		select {
		case <-call.done:
			return call.item, call.err
		case <-ctx.Done():
			return ResolvedInstaller{}, ctx.Err()
		}
	}
	call := &inflightResolve{done: make(chan struct{})}
	r.inflight[cacheKey] = call
	r.mu.Unlock()

	resolved, err := r.resolveUncached(ctx, pkgID)

	r.mu.Lock()
	call.item = resolved
	call.err = err
	delete(r.inflight, cacheKey)
	if err == nil {
		if r.cache == nil {
			r.cache = make(map[string]cachedEntry)
		}
		commitNow := nowFn()
		for k, v := range r.cache {
			if !commitNow.Before(v.expiresAt) {
				delete(r.cache, k)
			}
		}
		r.cache[cacheKey] = cachedEntry{
			item:      resolved,
			expiresAt: commitNow.Add(ttl),
		}
	}
	close(call.done)
	r.mu.Unlock()

	if err != nil {
		return ResolvedInstaller{}, err
	}
	return resolved, nil
}

func (r *Resolver) resolveUncached(ctx context.Context, pkgID string) (ResolvedInstaller, error) {
	base := strings.TrimRight(strings.TrimSpace(r.APIBaseURL), "/")
	if base == "" {
		base = DefaultGitHubContentsBase
	}
	client := r.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}

	manifestDirPath := ManifestRepoPath(pkgID)
	versionsURL := base + "/" + manifestDirPath
	entries, err := fetchGitHubDir(ctx, client, versionsURL)
	if err != nil {
		return ResolvedInstaller{}, fmt.Errorf("list winget-pkgs versions for %s: %w", pkgID, err)
	}

	var versionDirs []string
	var allDirs []string
	for _, e := range entries {
		name := strings.TrimSpace(e.Name)
		if e.Type != "dir" || name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		allDirs = append(allDirs, name)
		if isLikelyVersionDir(name) {
			versionDirs = append(versionDirs, name)
		}
	}
	versions := versionDirs
	if len(versions) == 0 {
		versions = allDirs
	}
	if len(versions) == 0 {
		return ResolvedInstaller{}, fmt.Errorf("no manifest versions found in winget-pkgs for %s", pkgID)
	}
	sort.Slice(versions, func(i, j int) bool {
		return compareVersionStrings(versions[i], versions[j]) < 0
	})

	installerSuffix := strings.ToLower(pkgID + ".installer.yaml")
	singletonName := strings.ToLower(pkgID + ".yaml")

	// Probe up to 5 newest candidate directories in descending order so any nested
	// sub-package folder (e.g. Google/Chrome/EXE or Beta/Canary) is skipped cleanly.
	var latestVer, downloadURL string
	const maxProbe = 5
	probed := 0
	for idx := len(versions) - 1; idx >= 0 && probed < maxProbe; idx-- {
		cand := versions[idx]
		probed++
		verURL := versionsURL + "/" + url.PathEscape(cand)
		files, err := fetchGitHubDir(ctx, client, verURL)
		if err != nil {
			return ResolvedInstaller{}, fmt.Errorf("list winget-pkgs manifest files for %s@%s: %w", pkgID, cand, err)
		}
		for _, f := range files {
			if f.Type != "file" || strings.TrimSpace(f.DownloadURL) == "" {
				continue
			}
			lowerName := strings.ToLower(f.Name)
			if lowerName == installerSuffix || strings.HasSuffix(lowerName, ".installer.yaml") {
				downloadURL = f.DownloadURL
				latestVer = cand
				break
			}
			if lowerName == singletonName && downloadURL == "" {
				downloadURL = f.DownloadURL
				latestVer = cand
			}
		}
		if downloadURL != "" {
			break
		}
	}
	if downloadURL == "" {
		return ResolvedInstaller{}, fmt.Errorf("installer manifest YAML not found for %s@%s", pkgID, versions[len(versions)-1])
	}

	rawYAML, err := fetchRawText(ctx, client, downloadURL)
	if err != nil {
		return ResolvedInstaller{}, fmt.Errorf("download installer manifest for %s@%s: %w", pkgID, latestVer, err)
	}

	return ParseInstallerYAML(pkgID, latestVer, rawYAML)
}

// ManifestRepoPath builds the canonical microsoft/winget-pkgs path for a Package ID.
// Example: "Google.Chrome" -> "manifests/g/Google/Chrome", "7zip.7zip" -> "manifests/7/7zip/7zip".
func ManifestRepoPath(pkgID string) string {
	parts := strings.Split(strings.TrimSpace(pkgID), ".")
	escaped := make([]string, 0, len(parts)+2)
	first := strings.ToLower(pkgID[:1])
	escaped = append(escaped, "manifests", url.PathEscape(first))
	for _, p := range parts {
		escaped = append(escaped, url.PathEscape(p))
	}
	return strings.Join(escaped, "/")
}

func fetchGitHubDir(ctx context.Context, client *http.Client, rawURL string) ([]githubContentItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", resolverUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("package not found in microsoft/winget-pkgs (HTTP 404)")
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("GitHub API rate limit reached (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
	}

	var items []githubContentItem
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("decode GitHub contents response: %w", err)
	}
	return items, nil
}

func fetchRawText(ctx context.Context, client *http.Client, rawURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", resolverUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d fetching manifest YAML", resp.StatusCode)
	}
	return string(body), nil
}

type rawInstallerCandidate struct {
	arch               string
	installerType      string
	scope              string
	url                string
	sha256             string
	silent             string
	silentWithProgress string
	custom             string
	locale             string
}

// ParseInstallerYAML parses a microsoft/winget-pkgs installer YAML manifest using zero external dependencies
// and selects the highest-compatibility 64-bit direct executable/MSI installer for Windows Lite.
func ParseInstallerYAML(pkgID, version, yamlText string) (ResolvedInstaller, error) {
	var (
		rootType               string
		rootScope              string
		rootSilent             string
		rootSilentWithProgress string
		rootCustom             string
		inRootSwitches         bool

		inInstallers       bool
		installersIndent   int
		inItemSwitches     bool
		itemSwitchesIndent int
		candidates         []rawInstallerCandidate
		cur                *rawInstallerCandidate
	)

	lines := strings.Split(strings.ReplaceAll(yamlText, "\r\n", "\n"), "\n")
	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := countLeadingSpaces(rawLine)

		// In YAML, sequence items under "Installers:" may appear at indent 0 ("- Architecture: x64")
		// or indented ("  - Architecture: x64"). Handle sequence item starts before top-level resets.
		if inInstallers && strings.HasPrefix(trimmed, "- ") && (!inItemSwitches || indent <= itemSwitchesIndent) {
			inItemSwitches = false
			candidates = append(candidates, rawInstallerCandidate{})
			cur = &candidates[len(candidates)-1]
			itemBody := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			if k, v, ok := splitYAMLKV(itemBody); ok {
				applyInstallerKV(cur, k, v)
				if k == "InstallerSwitches" {
					inItemSwitches = true
					itemSwitchesIndent = indent + 2
				}
			}
			continue
		}

		if indent == 0 {
			inRootSwitches = false
			inInstallers = false
			inItemSwitches = false
			cur = nil

			k, v, ok := splitYAMLKV(trimmed)
			if !ok {
				continue
			}
			switch k {
			case "InstallerType":
				rootType = strings.ToLower(v)
			case "Scope":
				rootScope = strings.ToLower(v)
			case "InstallerSwitches":
				inRootSwitches = true
			case "Installers":
				inInstallers = true
				installersIndent = indent
			}
			continue
		}

		if inRootSwitches && !inInstallers {
			k, v, ok := splitYAMLKV(trimmed)
			if !ok {
				continue
			}
			switch k {
			case "Silent":
				rootSilent = v
			case "SilentWithProgress":
				rootSilentWithProgress = v
			case "Custom":
				rootCustom = v
			}
			continue
		}

		if !inInstallers {
			continue
		}

		if indent < installersIndent {
			inInstallers = false
			inItemSwitches = false
			cur = nil
			continue
		}

		if cur == nil {
			continue
		}

		if inItemSwitches && indent <= itemSwitchesIndent {
			inItemSwitches = false
		}

		k, v, ok := splitYAMLKV(trimmed)
		if !ok {
			continue
		}
		if inItemSwitches {
			switch k {
			case "Silent":
				cur.silent = v
			case "SilentWithProgress":
				cur.silentWithProgress = v
			case "Custom":
				cur.custom = v
			}
			continue
		}
		if k == "InstallerSwitches" {
			inItemSwitches = true
			itemSwitchesIndent = indent
			continue
		}
		applyInstallerKV(cur, k, v)
	}

	bestScore := -1
	var best ResolvedInstaller
	sawUnsupportedOnly := false

	for _, c := range candidates {
		rawURL := strings.TrimSpace(c.url)
		if rawURL == "" {
			continue
		}
		u, err := url.Parse(rawURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			continue
		}

		instType := strings.ToLower(strings.TrimSpace(c.installerType))
		if instType == "" {
			instType = rootType
		}
		if instType == "" {
			switch strings.ToLower(path.Ext(u.Path)) {
			case ".msi":
				instType = "msi"
			case ".exe":
				instType = "exe"
			}
		}

		// Skip package types that require Microsoft Store/Appx or archive unpacking when picking direct installers.
		switch instType {
		case "msi", "wix", "inno", "nullsoft", "burn", "exe":
		default:
			sawUnsupportedOnly = true
			continue
		}

		arch := strings.ToLower(strings.TrimSpace(c.arch))
		score := 0
		switch arch {
		case "x64":
			score += 100
		case "neutral", "":
			score += 60
		case "x86":
			score += 25
		default:
			// Skip arm / arm64 on amd64 PCs.
			continue
		}

		scope := strings.ToLower(strings.TrimSpace(c.scope))
		if scope == "" {
			scope = rootScope
		}
		switch scope {
		case "machine":
			score += 20
		case "":
			score += 10
		case "user":
			score += 5
		}

		switch instType {
		case "msi", "wix":
			score += 15
		case "inno", "nullsoft", "burn":
			score += 10
		case "exe":
			score += 5
		}

		loc := strings.ToLower(strings.TrimSpace(c.locale))
		if loc == "" || strings.HasPrefix(loc, "en") {
			score += 8
		}

		silent := firstNonEmpty(c.silent, rootSilent, c.silentWithProgress, rootSilentWithProgress)
		custom := firstNonEmpty(c.custom, rootCustom)
		silentArgs := buildSilentArgs(instType, silent, custom)
		if silentArgs == "" && instType == "exe" {
			// Generic .exe without explicit silent switch is risky (may hang waiting for GUI); penalize heavily.
			score -= 20
		}

		if score > bestScore {
			bestScore = score
			best = ResolvedInstaller{
				PackageID:     pkgID,
				Version:       version,
				URL:           rawURL,
				SHA256:        strings.ToLower(strings.TrimSpace(c.sha256)),
				InstallerType: instType,
				SilentArgs:    silentArgs,
			}
		}
	}

	if bestScore < 0 {
		if sawUnsupportedOnly {
			return ResolvedInstaller{}, fmt.Errorf("package %s@%s only publishes MSIX/Appx/archive installers (incompatible with stripped Windows Lite without Store); configure a Direct HTTPS .msi/.exe installer instead", pkgID, version)
		}
		return ResolvedInstaller{}, fmt.Errorf("no compatible x64 Windows installer found in winget-pkgs manifest for %s@%s", pkgID, version)
	}
	return best, nil
}

func applyInstallerKV(cur *rawInstallerCandidate, k, v string) {
	switch k {
	case "Architecture":
		cur.arch = v
	case "InstallerType":
		cur.installerType = v
	case "Scope":
		cur.scope = v
	case "InstallerUrl":
		cur.url = v
	case "InstallerSha256":
		cur.sha256 = v
	case "InstallerLocale":
		cur.locale = v
	}
}

func buildSilentArgs(instType, silent, custom string) string {
	silent = strings.TrimSpace(silent)
	custom = strings.TrimSpace(custom)
	if instType == "msi" || instType == "wix" {
		// msiexec.exe already receives /i <file> /qn /norestart; only append custom MSI properties if any.
		return custom
	}
	if silent == "" {
		switch instType {
		case "inno":
			silent = "/VERYSILENT /SUPPRESSMSGBOXES /NORESTART"
		case "nullsoft":
			silent = "/S"
		case "burn":
			silent = "/quiet /norestart"
		}
	}
	if silent != "" && custom != "" {
		return silent + " " + custom
	}
	if silent != "" {
		return silent
	}
	return custom
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func countLeadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

func splitYAMLKV(trimmed string) (key, val string, ok bool) {
	idx := strings.IndexByte(trimmed, ':')
	if idx <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(trimmed[:idx])
	val = strings.TrimSpace(trimmed[idx+1:])
	if len(val) >= 2 {
		if (val[0] == '\'' && val[len(val)-1] == '\'') || (val[0] == '"' && val[len(val)-1] == '"') {
			val = val[1 : len(val)-1]
		}
	}
	return key, val, true
}

// compareVersionStrings performs numeric-aware comparison on version directories (e.g. "130.0.1" > "99.2.0").
func compareVersionStrings(a, b string) int {
	pa := splitVersionTokens(a)
	pb := splitVersionTokens(b)
	maxLen := len(pa)
	if len(pb) > maxLen {
		maxLen = len(pb)
	}
	for i := 0; i < maxLen; i++ {
		var ta, tb string
		if i < len(pa) {
			ta = pa[i]
		}
		if i < len(pb) {
			tb = pb[i]
		}
		na, errA := strconv.ParseInt(ta, 10, 64)
		nb, errB := strconv.ParseInt(tb, 10, 64)
		if errA == nil && errB == nil {
			if na < nb {
				return -1
			}
			if na > nb {
				return 1
			}
			continue
		}
		if ta < tb {
			return -1
		}
		if ta > tb {
			return 1
		}
	}
	return 0
}

func splitVersionTokens(s string) []string {
	return strings.FieldsFunc(strings.TrimSpace(s), func(r rune) bool {
		return r == '.' || r == '-' || r == '_'
	})
}

// isLikelyVersionDir distinguishes real Winget version directories (e.g. "132.0.6834.83", "v2.4.0")
// from sibling sub-package folders inside microsoft/winget-pkgs (e.g. "EXE", "Beta", "Canary", "Dev").
func isLikelyVersionDir(name string) bool {
	if name == "" {
		return false
	}
	if name[0] >= '0' && name[0] <= '9' {
		return true
	}
	if (name[0] == 'v' || name[0] == 'V') && len(name) > 1 && name[1] >= '0' && name[1] <= '9' {
		return true
	}
	return false
}
