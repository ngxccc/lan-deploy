package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/protocol"
)

const (
	DefaultUpdateRepo       = "ngxccc/lan-deploy"
	DefaultGitHubAPIBaseURL = "https://api.github.com"
	maxChecksumFileBytes    = 256 * 1024
	maxReleaseBinaryBytes   = 256 << 20 // 256 MiB safety bound
)

var (
	errServerUpdateBusy    = errors.New("không thể cập nhật server khi đang có máy bung ảnh hoặc phiên Multicast đang chạy")
	errServerUpdateRunning = errors.New("đang có tiến trình kiểm tra hoặc cập nhật server khác đang chạy")
)

// ServerUpdaterOptions configures GitHub Releases self-update checks and binary replacement.
type ServerUpdaterOptions struct {
	CurrentVersion string
	Repo           string
	APIBaseURL     string
	GOOS           string
	ExecutablePath func() (string, error)
	HTTPClient     *http.Client
	DownloadClient *http.Client
	IsBusy         func() string
	OnChange       func()
}

// ServerUpdater checks GitHub Releases for newer lan-deploy binaries, verifies SHA256 against
// SHA256SUMS.txt, and atomically replaces the running server executable (with .old swap on Windows).
type ServerUpdater struct {
	repo           string
	apiBaseURL     string
	goos           string
	executablePath func() (string, error)
	httpClient     *http.Client
	downloadClient *http.Client
	isBusy         func() string
	onChange       func()

	mu              sync.Mutex
	opInProgress    bool
	status          protocol.ServerUpdateStatus
	assetURL        string
	expectedSHA256  string
}

type githubReleasePayload struct {
	TagName     string                `json:"tag_name"`
	Name        string                `json:"name"`
	HTMLURL     string                `json:"html_url"`
	PublishedAt string                `json:"published_at"`
	Assets      []githubReleaseAsset  `json:"assets"`
}

type githubReleaseAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// NewServerUpdater creates a ServerUpdater initialized with local executable SHA256.
func NewServerUpdater(opts ServerUpdaterOptions) *ServerUpdater {
	repo := strings.TrimSpace(opts.Repo)
	if repo == "" {
		repo = DefaultUpdateRepo
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = DefaultGitHubAPIBaseURL
	}
	goos := strings.TrimSpace(opts.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	exeFn := opts.ExecutablePath
	if exeFn == nil {
		exeFn = os.Executable
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	downloadClient := opts.DownloadClient
	if downloadClient == nil {
		downloadClient = &http.Client{Timeout: 5 * time.Minute}
	}
	curVer := strings.TrimSpace(opts.CurrentVersion)
	if curVer == "" {
		curVer = "dev"
	}

	u := &ServerUpdater{
		repo:           repo,
		apiBaseURL:     apiBase,
		goos:           goos,
		executablePath: exeFn,
		httpClient:     httpClient,
		downloadClient: downloadClient,
		isBusy:         opts.IsBusy,
		onChange:       opts.OnChange,
		status: protocol.ServerUpdateStatus{
			CurrentVersion: curVer,
			AssetName:      expectedServerAssetName(goos),
			State:          "idle",
		},
	}

	if exePath, err := exeFn(); err == nil && strings.TrimSpace(exePath) != "" {
		if sum, err := fileSHA256Hex(exePath); err == nil {
			u.status.CurrentSHA256 = sum
		}
	}
	return u
}

// CleanupStaleOldBinary removes a leftover "<exe>.old" binary created during a previous Windows self-update.
func CleanupStaleOldBinary(exePath string) {
	p := strings.TrimSpace(exePath)
	if p == "" {
		return
	}
	_ = os.Remove(p + ".old")
}

// Status returns a snapshot copy of the current update status.
func (u *ServerUpdater) Status() protocol.ServerUpdateStatus {
	if u == nil {
		return protocol.ServerUpdateStatus{State: "idle"}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return cloneUpdateStatus(u.status)
}

func cloneUpdateStatus(st protocol.ServerUpdateStatus) protocol.ServerUpdateStatus {
	out := st
	if st.PublishedAt != nil {
		t := *st.PublishedAt
		out.PublishedAt = &t
	}
	if st.LastCheckedAt != nil {
		t := *st.LastCheckedAt
		out.LastCheckedAt = &t
	}
	return out
}

func expectedServerAssetName(goos string) string {
	if strings.EqualFold(goos, "windows") {
		return "lan-deploy.exe"
	}
	return "lan-deploy"
}

// Check queries GitHub Releases for the latest release, fetches SHA256SUMS.txt,
// and compares the remote binary checksum against the local running executable.
func (u *ServerUpdater) Check(ctx context.Context) (protocol.ServerUpdateStatus, error) {
	u.mu.Lock()
	if u.opInProgress {
		st := cloneUpdateStatus(u.status)
		u.mu.Unlock()
		return st, errServerUpdateRunning
	}
	u.opInProgress = true
	u.status.State = "checking"
	u.status.LastError = ""
	u.status.Message = "Đang kiểm tra bản cập nhật từ GitHub Releases..."
	u.mu.Unlock()
	u.notify()

	defer func() {
		u.mu.Lock()
		u.opInProgress = false
		u.mu.Unlock()
	}()

	rel, err := u.fetchLatestRelease(ctx)
	if err != nil {
		return u.recordError(fmt.Errorf("không thể kiểm tra GitHub Releases: %w", err))
	}

	assetName := expectedServerAssetName(u.goos)
	var binAsset *githubReleaseAsset
	var sumAsset *githubReleaseAsset
	for i := range rel.Assets {
		a := &rel.Assets[i]
		switch {
		case strings.EqualFold(a.Name, assetName):
			binAsset = a
		case strings.EqualFold(a.Name, "SHA256SUMS.txt") || strings.EqualFold(a.Name, "checksums.txt"):
			sumAsset = a
		}
	}
	if binAsset == nil || strings.TrimSpace(binAsset.BrowserDownloadURL) == "" {
		return u.recordError(fmt.Errorf("release không có tệp %s", assetName))
	}
	if sumAsset == nil || strings.TrimSpace(sumAsset.BrowserDownloadURL) == "" {
		return u.recordError(errors.New("release không có tệp SHA256SUMS.txt để xác thực toàn vẹn"))
	}

	sumsRaw, err := u.fetchTextAsset(ctx, sumAsset.BrowserDownloadURL, maxChecksumFileBytes)
	if err != nil {
		return u.recordError(fmt.Errorf("không thể tải %s: %w", sumAsset.Name, err))
	}
	sums := ParseSHA256Sums(sumsRaw)
	remoteSHA := sums[strings.ToLower(assetName)]
	if remoteSHA == "" {
		return u.recordError(fmt.Errorf("không tìm thấy SHA256 của %s trong %s", assetName, sumAsset.Name))
	}

	localSHA := ""
	if exePath, err := u.executablePath(); err == nil && strings.TrimSpace(exePath) != "" {
		if s, err := fileSHA256Hex(exePath); err == nil {
			localSHA = s
		}
	}

	now := time.Now().UTC()
	var pubAt *time.Time
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(rel.PublishedAt)); err == nil {
		utc := t.UTC()
		pubAt = &utc
	}

	latestVer := strings.TrimSpace(rel.TagName)
	releaseName := strings.TrimSpace(rel.Name)
	if releaseName == "" {
		releaseName = latestVer
	}
	updateAvail := localSHA == "" || !strings.EqualFold(localSHA, remoteSHA)

	u.mu.Lock()
	u.assetURL = strings.TrimSpace(binAsset.BrowserDownloadURL)
	u.expectedSHA256 = remoteSHA
	u.status.CurrentSHA256 = localSHA
	u.status.LatestVersion = latestVer
	u.status.LatestSHA256 = remoteSHA
	u.status.ReleaseName = releaseName
	u.status.ReleaseURL = strings.TrimSpace(rel.HTMLURL)
	u.status.PublishedAt = pubAt
	u.status.AssetName = binAsset.Name
	u.status.AssetSizeBytes = binAsset.Size
	u.status.LastCheckedAt = &now
	u.status.LastError = ""
	if u.status.RestartRequired && strings.EqualFold(localSHA, remoteSHA) {
		u.status.UpdateAvailable = false
		u.status.State = "updated"
		u.status.Message = "Đã cập nhật xong — vui lòng khởi động lại server để áp dụng bản mới."
	} else if updateAvail {
		u.status.UpdateAvailable = true
		u.status.State = "available"
		u.status.Message = fmt.Sprintf("Có bản cập nhật mới (%s).", releaseName)
	} else {
		u.status.UpdateAvailable = false
		u.status.State = "up_to_date"
		u.status.Message = "Server đang ở phiên bản mới nhất."
	}
	st := cloneUpdateStatus(u.status)
	u.mu.Unlock()
	u.notify()
	return st, nil
}

// Apply downloads the latest binary, verifies its SHA256 against SHA256SUMS.txt,
// and atomically swaps it onto the running executable path.
func (u *ServerUpdater) Apply(ctx context.Context) (protocol.ServerUpdateStatus, error) {
	if u.isBusy != nil {
		if reason := strings.TrimSpace(u.isBusy()); reason != "" {
			return u.Status(), fmt.Errorf("%w: %s", errServerUpdateBusy, reason)
		}
	}

	// Ensure we have fresh metadata and checksum before downloading.
	u.mu.Lock()
	needCheck := u.assetURL == "" || u.expectedSHA256 == ""
	u.mu.Unlock()
	if needCheck {
		st, err := u.Check(ctx)
		if err != nil {
			return st, err
		}
	}

	u.mu.Lock()
	if u.opInProgress {
		st := cloneUpdateStatus(u.status)
		u.mu.Unlock()
		return st, errServerUpdateRunning
	}
	if !u.status.UpdateAvailable && !u.status.RestartRequired {
		st := cloneUpdateStatus(u.status)
		u.mu.Unlock()
		return st, nil
	}
	assetURL := u.assetURL
	expectedSHA := u.expectedSHA256
	assetName := u.status.AssetName
	u.opInProgress = true
	u.status.State = "updating"
	u.status.LastError = ""
	u.status.Message = fmt.Sprintf("Đang tải và xác thực SHA256 cho %s...", assetName)
	u.mu.Unlock()
	u.notify()

	defer func() {
		u.mu.Lock()
		u.opInProgress = false
		u.mu.Unlock()
	}()

	exePath, err := u.executablePath()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return u.recordError(fmt.Errorf("không xác định được đường dẫn file thực thi: %w", err))
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil && resolved != "" {
		exePath = resolved
	}

	tmpPath := exePath + ".update.tmp"
	_ = os.Remove(tmpPath)
	gotSHA, err := u.downloadAndHash(ctx, assetURL, tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		return u.recordError(fmt.Errorf("tải bản cập nhật thất bại: %w", err))
	}
	if !strings.EqualFold(gotSHA, expectedSHA) {
		_ = os.Remove(tmpPath)
		return u.recordError(fmt.Errorf("xác thực SHA256 thất bại (kỳ vọng %s, nhận %s)", shortHex(expectedSHA), shortHex(gotSHA)))
	}

	if err := swapExecutable(exePath, tmpPath, u.goos); err != nil {
		_ = os.Remove(tmpPath)
		return u.recordError(fmt.Errorf("không thể thay thế file thực thi: %w", err))
	}

	u.mu.Lock()
	u.status.CurrentSHA256 = gotSHA
	u.status.UpdateAvailable = false
	u.status.RestartRequired = true
	u.status.State = "updated"
	u.status.LastError = ""
	u.status.Message = "Cập nhật thành công (đã xác thực SHA256). Hãy khởi động lại lan-deploy để chạy phiên bản mới."
	st := cloneUpdateStatus(u.status)
	u.mu.Unlock()
	u.notify()
	return st, nil
}

func swapExecutable(exePath, tmpPath, goos string) error {
	if strings.EqualFold(goos, "windows") {
		oldPath := exePath + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(exePath, oldPath); err != nil {
			return fmt.Errorf("đổi tên file cũ sang .old thất bại: %w", err)
		}
		if err := os.Rename(tmpPath, exePath); err != nil {
			// Roll back if final rename fails.
			_ = os.Rename(oldPath, exePath)
			return fmt.Errorf("đổi tên file mới sang %s thất bại: %w", filepath.Base(exePath), err)
		}
		return nil
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return err
	}
	return os.Rename(tmpPath, exePath)
}

func (u *ServerUpdater) recordError(err error) (protocol.ServerUpdateStatus, error) {
	u.mu.Lock()
	u.status.State = "error"
	u.status.LastError = err.Error()
	u.status.Message = err.Error()
	st := cloneUpdateStatus(u.status)
	u.mu.Unlock()
	u.notify()
	return st, err
}

func (u *ServerUpdater) notify() {
	if u.onChange != nil {
		u.onChange()
	}
}

func (u *ServerUpdater) fetchLatestRelease(ctx context.Context) (githubReleasePayload, error) {
	urls := []string{
		fmt.Sprintf("%s/repos/%s/releases/tags/latest", u.apiBaseURL, u.repo),
		fmt.Sprintf("%s/repos/%s/releases/latest", u.apiBaseURL, u.repo),
	}
	var lastErr error
	for _, endpoint := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return githubReleasePayload{}, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "lan-deploy-updater")
		resp, err := u.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode == http.StatusNotFound {
			lastErr = fmt.Errorf("HTTP 404 (%s)", endpoint)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return githubReleasePayload{}, fmt.Errorf("GitHub API HTTP %d", resp.StatusCode)
		}
		var rel githubReleasePayload
		if err := json.Unmarshal(body, &rel); err != nil {
			return githubReleasePayload{}, fmt.Errorf("giải mã JSON release lỗi: %w", err)
		}
		return rel, nil
	}
	if lastErr == nil {
		lastErr = errors.New("không tìm thấy release")
	}
	return githubReleasePayload{}, lastErr
}

func (u *ServerUpdater) fetchTextAsset(ctx context.Context, rawURL string, maxBytes int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "lan-deploy-updater")
	resp, err := u.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (u *ServerUpdater) downloadAndHash(ctx context.Context, rawURL, dstPath string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "lan-deploy-updater")
	resp, err := u.downloadClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	limited := io.LimitReader(resp.Body, maxReleaseBinaryBytes+1)
	n, err := io.Copy(io.MultiWriter(f, h), limited)
	if err != nil {
		return "", err
	}
	if n > maxReleaseBinaryBytes {
		return "", fmt.Errorf("tệp tải về vượt quá giới hạn %d bytes", maxReleaseBinaryBytes)
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ParseSHA256Sums parses standard sha256sum output lines ("<64-hex>  <filename>" or "<64-hex> *<filename>")
// returning a map keyed by lowercase base filename.
func ParseSHA256Sums(raw string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(strings.TrimSpace(fields[0]))
		if len(sum) != 64 {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		name = strings.TrimPrefix(name, "./")
		name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
		if name != "" {
			out[strings.ToLower(name)] = sum
		}
	}
	return out
}

func fileSHA256Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func shortHex(s string) string {
	if len(s) <= 12 {
		return s
	}
	return s[:12]
}
