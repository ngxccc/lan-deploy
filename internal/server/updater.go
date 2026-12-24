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

	"lan-deploy/internal/contract"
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
	RuntimeDir     string
	BootAssetsDir  string
	ExecutablePath func() (string, error)
	HTTPClient     *http.Client
	DownloadClient *http.Client
	IsBusy         func() string
	OnChange       func()
	AutoRestart    bool
}

type pendingUpdateAsset struct {
	name            string
	targetRelPath   string
	targetPath      string
	isBinary        bool
	missingLocally  bool
	downloadURL     string
	expectedSHA256  string
	sizeBytes       int64
	updateAvailable bool
}

// ServerUpdater checks GitHub Releases for newer lan-deploy binaries and assets via
// release-manifest.json, verifies SHA256, and atomically replaces changed files.
type ServerUpdater struct {
	repo           string
	apiBaseURL     string
	goos           string
	runtimeDir     string
	bootAssetsDir  string
	executablePath func() (string, error)
	httpClient     *http.Client
	downloadClient *http.Client
	isBusy         func() string
	onChange       func()
	autoRestart    bool

	mu             sync.Mutex
	opInProgress   bool
	status         contract.ServerUpdateStatus
	assetURL       string
	expectedSHA256 string
	pendingAssets  []pendingUpdateAsset
}

type githubReleasePayload struct {
	TagName     string               `json:"tag_name"`
	Name        string               `json:"name"`
	HTMLURL     string               `json:"html_url"`
	PublishedAt string               `json:"published_at"`
	Assets      []githubReleaseAsset `json:"assets"`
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
		runtimeDir:     strings.TrimSpace(opts.RuntimeDir),
		bootAssetsDir:  strings.TrimSpace(opts.BootAssetsDir),
		executablePath: exeFn,
		httpClient:     httpClient,
		downloadClient: downloadClient,
		isBusy:         opts.IsBusy,
		onChange:       opts.OnChange,
		autoRestart:    opts.AutoRestart,
		status: contract.ServerUpdateStatus{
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

// CleanupStaleOldBinary removes leftover "<exe>.old" and "<exe>.old.<timestamp>" binaries
// created during previous Windows self-updates. If a previous process is still exiting on Windows,
// it retries briefly in the background.
func CleanupStaleOldBinary(exePath string) {
	p := strings.TrimSpace(exePath)
	if p == "" {
		return
	}
	pending := staleOldBinaries(p)
	if len(pending) == 0 {
		return
	}
	stillLocked := removeOldBinaries(pending)
	if len(stillLocked) == 0 {
		return
	}
	go func() {
		for i := 0; i < 6 && len(stillLocked) > 0; i++ {
			time.Sleep(500 * time.Millisecond)
			stillLocked = removeOldBinaries(stillLocked)
		}
	}()
}

func staleOldBinaries(exePath string) []string {
	matches, err := filepath.Glob(exePath + ".old*")
	if err != nil {
		return []string{exePath + ".old"}
	}
	exact := exePath + ".old"
	prefix := exePath + ".old."
	var out []string
	for _, m := range matches {
		if m == exact || strings.HasPrefix(m, prefix) {
			out = append(out, m)
		}
	}
	return out
}

func removeOldBinaries(paths []string) []string {
	var remaining []string
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			remaining = append(remaining, path)
		}
	}
	return remaining
}

// Status returns a snapshot copy of the current update status.
func (u *ServerUpdater) Status() contract.ServerUpdateStatus {
	if u == nil {
		return contract.ServerUpdateStatus{State: "idle"}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return cloneUpdateStatus(u.status)
}

func cloneUpdateStatus(st contract.ServerUpdateStatus) contract.ServerUpdateStatus {
	out := st
	if st.PublishedAt != nil {
		t := *st.PublishedAt
		out.PublishedAt = &t
	}
	if st.LastCheckedAt != nil {
		t := *st.LastCheckedAt
		out.LastCheckedAt = &t
	}
	if len(st.Components) > 0 {
		out.Components = append([]contract.ServerUpdateComponent(nil), st.Components...)
	}
	return out
}

func (u *ServerUpdater) resolveRuntimeRoot(exePath string) string {
	if u.runtimeDir != "" {
		return u.runtimeDir
	}
	if u.bootAssetsDir != "" {
		return filepath.Dir(filepath.Clean(u.bootAssetsDir))
	}
	if exePath != "" {
		return filepath.Dir(filepath.Clean(exePath))
	}
	return "."
}

func expectedServerAssetName(goos string) string {
	if strings.EqualFold(goos, "windows") {
		return "lan-deploy.exe"
	}
	return "lan-deploy"
}

func isValidSHA256Hex(sum string) bool {
	if len(sum) != 64 {
		return false
	}
	_, err := hex.DecodeString(sum)
	return err == nil
}

// Check queries GitHub Releases for the latest release, reads release-manifest.json,
// validates all target paths, and compares remote SHA256 checksums against local files.
func (u *ServerUpdater) Check(ctx context.Context) (contract.ServerUpdateStatus, error) {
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
	otherServerAsset := "lan-deploy"
	if strings.EqualFold(assetName, "lan-deploy") {
		otherServerAsset = "lan-deploy.exe"
	}
	assetsByLower := make(map[string]*githubReleaseAsset, len(rel.Assets))
	var manifestAsset *githubReleaseAsset
	for i := range rel.Assets {
		a := &rel.Assets[i]
		lower := strings.ToLower(strings.TrimSpace(a.Name))
		if lower != "" {
			assetsByLower[lower] = a
		}
		if lower == strings.ToLower(contract.ReleaseManifestFileName) {
			manifestAsset = a
		}
	}
	if manifestAsset == nil || strings.TrimSpace(manifestAsset.BrowserDownloadURL) == "" {
		return u.recordError(fmt.Errorf("release không có tệp %s để định tuyến và xác thực toàn vẹn", contract.ReleaseManifestFileName))
	}

	manifestRaw, err := u.fetchTextAsset(ctx, manifestAsset.BrowserDownloadURL, maxChecksumFileBytes)
	if err != nil {
		return u.recordError(fmt.Errorf("không thể tải %s: %w", manifestAsset.Name, err))
	}
	var manifest contract.ReleaseManifest
	if err := json.Unmarshal([]byte(manifestRaw), &manifest); err != nil {
		return u.recordError(fmt.Errorf("không thể giải mã %s: %w", contract.ReleaseManifestFileName, err))
	}

	exePath := ""
	if p, err := u.executablePath(); err == nil && strings.TrimSpace(p) != "" {
		exePath = p
	}
	runtimeRoot := u.resolveRuntimeRoot(exePath)

	components := make([]contract.ServerUpdateComponent, 0, len(manifest.Assets))
	pending := make([]pendingUpdateAsset, 0, len(manifest.Assets))
	var binAssetURL, binRemoteSHA, binLocalSHA string
	var binAssetSize int64

	for _, entry := range manifest.Assets {
		entryName := strings.TrimSpace(entry.Name)
		lowerName := strings.ToLower(entryName)
		if lowerName == "" || lowerName == otherServerAsset {
			continue
		}
		validRel, pathErr := contract.ValidateManifestTargetPath(strings.TrimSpace(entry.TargetRelPath))
		if pathErr != nil {
			return u.recordError(fmt.Errorf("đường dẫn không hợp lệ trong %s (%s): %w", contract.ReleaseManifestFileName, entryName, pathErr))
		}
		remoteSHA := strings.ToLower(strings.TrimSpace(entry.SHA256))
		if !isValidSHA256Hex(remoteSHA) {
			return u.recordError(fmt.Errorf("SHA256 không hợp lệ cho %s trong %s", entryName, contract.ReleaseManifestFileName))
		}
		ra := assetsByLower[lowerName]
		if ra == nil || strings.TrimSpace(ra.BrowserDownloadURL) == "" {
			continue
		}
		sizeBytes := entry.SizeBytes
		if sizeBytes <= 0 {
			sizeBytes = ra.Size
		}

		isBinary := strings.EqualFold(lowerName, assetName)
		var targetPath string
		if isBinary {
			targetPath = exePath
		} else if strings.HasPrefix(validRel, contract.BootAssetsDirRel+"/") && u.bootAssetsDir != "" {
			sub := strings.TrimPrefix(validRel, contract.BootAssetsDirRel+"/")
			targetPath = filepath.Join(u.bootAssetsDir, filepath.FromSlash(sub))
		} else {
			targetPath = filepath.Join(runtimeRoot, filepath.FromSlash(validRel))
		}

		localSHA := ""
		missing := true
		if targetPath != "" {
			if s, shaErr := fileSHA256Hex(targetPath); shaErr == nil {
				localSHA = s
				missing = false
			}
		}
		needs := missing || !strings.EqualFold(localSHA, remoteSHA)
		if isBinary {
			binAssetURL = strings.TrimSpace(ra.BrowserDownloadURL)
			binRemoteSHA = remoteSHA
			binLocalSHA = localSHA
			binAssetSize = sizeBytes
		}

		components = append(components, contract.ServerUpdateComponent{
			Name:            entryName,
			TargetRelPath:   validRel,
			SizeBytes:       sizeBytes,
			LocalSHA256:     localSHA,
			RemoteSHA256:    remoteSHA,
			UpdateAvailable: needs,
			MissingLocally:  missing,
		})
		pending = append(pending, pendingUpdateAsset{
			name:            entryName,
			targetRelPath:   validRel,
			targetPath:      targetPath,
			isBinary:        isBinary,
			missingLocally:  missing,
			downloadURL:     strings.TrimSpace(ra.BrowserDownloadURL),
			expectedSHA256:  remoteSHA,
			sizeBytes:       sizeBytes,
			updateAvailable: needs,
		})
	}

	if binRemoteSHA == "" {
		return u.recordError(fmt.Errorf("%s không có tệp server %s", contract.ReleaseManifestFileName, assetName))
	}

	var changedNames []string
	for _, c := range components {
		if c.UpdateAvailable {
			changedNames = append(changedNames, c.TargetRelPath)
		}
	}
	updateAvail := len(changedNames) > 0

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

	u.mu.Lock()
	u.assetURL = binAssetURL
	u.expectedSHA256 = binRemoteSHA
	u.pendingAssets = pending
	u.status.CurrentSHA256 = binLocalSHA
	u.status.LatestVersion = latestVer
	u.status.LatestSHA256 = binRemoteSHA
	u.status.ReleaseName = releaseName
	u.status.ReleaseURL = strings.TrimSpace(rel.HTMLURL)
	u.status.PublishedAt = pubAt
	u.status.AssetName = assetName
	u.status.AssetSizeBytes = binAssetSize
	u.status.Components = components
	u.status.LastCheckedAt = &now
	u.status.LastError = ""
	if u.status.RestartRequired && !updateAvail {
		u.status.UpdateAvailable = false
		u.status.State = "updated"
		u.status.Message = "Đã cập nhật xong — vui lòng khởi động lại server để áp dụng bản mới."
	} else if updateAvail {
		u.status.UpdateAvailable = true
		u.status.State = "available"
		u.status.Message = fmt.Sprintf("Có bản cập nhật mới (%s): %s.", releaseName, strings.Join(changedNames, ", "))
	} else {
		u.status.UpdateAvailable = false
		u.status.State = "up_to_date"
		u.status.Message = "Server và bootassets đang ở phiên bản mới nhất."
	}
	st := cloneUpdateStatus(u.status)
	u.mu.Unlock()
	u.notify()
	return st, nil
}

// BootstrapMissing checks the latest release manifest and downloads ONLY non-binary assets
// (bin/, bootassets/) that are currently missing on disk. It never overwrites existing files
// and never restarts the running server binary.
func (u *ServerUpdater) BootstrapMissing(ctx context.Context) (contract.ServerUpdateStatus, error) {
	st, err := u.Check(ctx)
	if err != nil {
		return st, err
	}
	return u.applyFiltered(ctx, func(item pendingUpdateAsset) bool {
		return !item.isBinary && item.missingLocally
	})
}

// Apply downloads all changed assets declared in release-manifest.json, verifies their SHA256,
// and atomically swaps them onto their validated target paths.
func (u *ServerUpdater) Apply(ctx context.Context) (contract.ServerUpdateStatus, error) {
	if u.isBusy != nil {
		if reason := strings.TrimSpace(u.isBusy()); reason != "" {
			return u.Status(), fmt.Errorf("%w: %s", errServerUpdateBusy, reason)
		}
	}

	u.mu.Lock()
	needCheck := u.assetURL == "" || u.expectedSHA256 == ""
	u.mu.Unlock()
	if needCheck {
		st, err := u.Check(ctx)
		if err != nil {
			return st, err
		}
	}

	return u.applyFiltered(ctx, func(item pendingUpdateAsset) bool {
		return item.updateAvailable
	})
}

func (u *ServerUpdater) applyFiltered(ctx context.Context, selectItem func(pendingUpdateAsset) bool) (contract.ServerUpdateStatus, error) {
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
	var plan []pendingUpdateAsset
	for _, item := range u.pendingAssets {
		if selectItem(item) {
			plan = append(plan, item)
		}
	}
	if len(plan) == 0 {
		st := cloneUpdateStatus(u.status)
		u.mu.Unlock()
		return st, nil
	}
	u.opInProgress = true
	u.status.State = "updating"
	u.status.LastError = ""
	u.status.Message = "Đang chuẩn bị tải các tệp thay đổi..."
	u.mu.Unlock()
	u.notify()

	defer func() {
		u.mu.Lock()
		u.opInProgress = false
		u.mu.Unlock()
	}()

	var updatedNames []string
	updatedBinary := false
	newBinSHA := ""
	updatedSet := make(map[string]string)

	for _, item := range plan {
		u.mu.Lock()
		u.status.Message = fmt.Sprintf("Đang tải và xác thực SHA256 cho %s...", item.targetRelPath)
		u.mu.Unlock()
		u.notify()

		targetPath := item.targetPath
		if item.isBinary {
			p, err := u.executablePath()
			if err != nil || strings.TrimSpace(p) == "" {
				return u.recordError(fmt.Errorf("không xác định được đường dẫn file thực thi: %w", err))
			}
			if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != "" {
				p = resolved
			}
			targetPath = p
		} else {
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
				return u.recordError(fmt.Errorf("không thể tạo thư mục %s: %w", filepath.Dir(targetPath), err))
			}
		}

		tmpPath := targetPath + ".update.tmp"
		_ = os.Remove(tmpPath)
		gotSHA, err := u.downloadAndHash(ctx, item.downloadURL, tmpPath)
		if err != nil {
			_ = os.Remove(tmpPath)
			return u.recordError(fmt.Errorf("tải %s thất bại: %w", item.name, err))
		}
		if !strings.EqualFold(gotSHA, item.expectedSHA256) {
			_ = os.Remove(tmpPath)
			return u.recordError(fmt.Errorf("xác thực SHA256 cho %s thất bại (kỳ vọng %s, nhận %s)", item.name, shortHex(item.expectedSHA256), shortHex(gotSHA)))
		}

		if item.isBinary {
			if err := swapExecutable(targetPath, tmpPath, u.goos); err != nil {
				_ = os.Remove(tmpPath)
				return u.recordError(fmt.Errorf("không thể thay thế file thực thi: %w", err))
			}
			updatedBinary = true
			newBinSHA = gotSHA
		} else {
			if err := replaceAssetFile(targetPath, tmpPath, u.goos); err != nil {
				_ = os.Remove(tmpPath)
				return u.recordError(fmt.Errorf("không thể thay thế %s: %w", item.targetRelPath, err))
			}
		}
		updatedNames = append(updatedNames, item.targetRelPath)
		updatedSet[strings.ToLower(item.name)] = gotSHA
	}

	u.mu.Lock()
	if newBinSHA != "" {
		u.status.CurrentSHA256 = newBinSHA
	}
	stillAvailable := false
	for i := range u.status.Components {
		c := &u.status.Components[i]
		if sha, ok := updatedSet[strings.ToLower(c.Name)]; ok {
			c.LocalSHA256 = sha
			c.UpdateAvailable = false
			c.Updated = true
			c.MissingLocally = false
		}
		if c.UpdateAvailable {
			stillAvailable = true
		}
	}
	for i := range u.pendingAssets {
		if _, ok := updatedSet[strings.ToLower(u.pendingAssets[i].name)]; ok {
			u.pendingAssets[i].updateAvailable = false
			u.pendingAssets[i].missingLocally = false
		}
	}
	u.status.UpdateAvailable = stillAvailable
	if updatedBinary {
		u.status.RestartRequired = true
	}
	u.status.LastError = ""
	if updatedBinary {
		u.status.State = "updated"
		if u.autoRestart {
			u.status.Message = fmt.Sprintf("Cập nhật thành công (%s, đã xác thực SHA256). Server đang tự khởi động lại...", strings.Join(updatedNames, ", "))
		} else {
			u.status.Message = fmt.Sprintf("Cập nhật thành công (%s, đã xác thực SHA256). Hãy khởi động lại lan-deploy để chạy phiên bản mới.", strings.Join(updatedNames, ", "))
		}
	} else if len(updatedNames) > 0 && !stillAvailable {
		u.status.State = "updated"
		u.status.Message = fmt.Sprintf("Đã cập nhật %s thành công (đã xác thực SHA256) — có hiệu lực ngay, không cần khởi động lại server.", strings.Join(updatedNames, ", "))
	} else if len(updatedNames) > 0 {
		u.status.State = "available"
		u.status.Message = fmt.Sprintf("Đã tự tải tệp còn thiếu (%s). Vẫn còn bản cập nhật mới hơn để áp dụng.", strings.Join(updatedNames, ", "))
	} else {
		u.status.State = "up_to_date"
		u.status.Message = "Tất cả tệp đã ở phiên bản mới nhất."
	}
	st := cloneUpdateStatus(u.status)
	u.mu.Unlock()
	u.notify()
	return st, nil
}

var windowsRenameRetryDelays = []time.Duration{
	50 * time.Millisecond,
	100 * time.Millisecond,
	150 * time.Millisecond,
	200 * time.Millisecond,
	250 * time.Millisecond,
	300 * time.Millisecond,
}

func renameWithRetry(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil || os.IsNotExist(err) {
		return err
	}
	for _, delay := range windowsRenameRetryDelays {
		time.Sleep(delay)
		err = os.Rename(src, dst)
		if err == nil || os.IsNotExist(err) {
			return err
		}
	}
	return err
}

func swapFileWindows(targetPath, tmpPath string) (string, error) {
	// If the target does not exist yet (e.g. newly added lan-deploy-agent.exe or bootasset),
	// move the downloaded temp file directly into place without an .old rename.
	if _, err := os.Stat(targetPath); os.IsNotExist(err) {
		if rErr := renameWithRetry(tmpPath, targetPath); rErr != nil {
			return "", fmt.Errorf("đổi tên file mới sang %s thất bại: %w", filepath.Base(targetPath), rErr)
		}
		return "", nil
	}

	oldPath := targetPath + ".old"
	if err := os.Remove(oldPath); err != nil && !os.IsNotExist(err) {
		oldPath = fmt.Sprintf("%s.old.%d", targetPath, time.Now().UnixNano())
	}
	if err := renameWithRetry(targetPath, oldPath); err != nil {
		// If the default .old destination became locked or non-replaceable, retry once with a unique timestamped suffix.
		if oldPath == targetPath+".old" {
			oldPath = fmt.Sprintf("%s.old.%d", targetPath, time.Now().UnixNano())
			err = renameWithRetry(targetPath, oldPath)
		}
		if err != nil {
			return "", fmt.Errorf("đổi tên file cũ sang %s thất bại: %w", filepath.Base(oldPath), err)
		}
	}
	if err := renameWithRetry(tmpPath, targetPath); err != nil {
		// Roll back if final rename fails.
		_ = renameWithRetry(oldPath, targetPath)
		return "", fmt.Errorf("đổi tên file mới sang %s thất bại: %w", filepath.Base(targetPath), err)
	}
	return oldPath, nil
}

func swapExecutable(exePath, tmpPath, goos string) error {
	if strings.EqualFold(goos, "windows") {
		_, err := swapFileWindows(exePath, tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return err
	}
	return os.Rename(tmpPath, exePath)
}

func replaceAssetFile(targetPath, tmpPath, goos string) error {
	if strings.EqualFold(goos, "windows") {
		// Executables (such as lan-deploy-agent.exe) cannot be overwritten in-place on Windows
		// if running, served over HTTP, or scanned by antivirus; use .old rename-swap and remove
		// the backup immediately when unlocked (otherwise CleanupStaleOldBinary removes it on restart).
		if strings.EqualFold(filepath.Ext(targetPath), ".exe") {
			oldPath, err := swapFileWindows(targetPath, tmpPath)
			if err != nil {
				return err
			}
			if oldPath != "" {
				_ = os.Remove(oldPath)
			}
			return nil
		}
		if err := renameWithRetry(tmpPath, targetPath); err != nil {
			oldPath, swapErr := swapFileWindows(targetPath, tmpPath)
			if swapErr != nil {
				return swapErr
			}
			if oldPath != "" {
				_ = os.Remove(oldPath)
			}
		}
		return nil
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return fmt.Errorf("không thể đặt quyền tệp %s: %w", filepath.Base(targetPath), err)
	}
	return os.Rename(tmpPath, targetPath)
}

func (u *ServerUpdater) recordError(err error) (contract.ServerUpdateStatus, error) {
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
		_ = resp.Body.Close()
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
	defer func() { _ = resp.Body.Close() }()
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
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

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
	closed = true
	if err := f.Close(); err != nil {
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
	defer func() { _ = f.Close() }()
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
