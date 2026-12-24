package winagent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"lan-deploy/internal/clientutil"
	"lan-deploy/internal/contract"
	"lan-deploy/internal/postinstall"
)

const (
	agentConfigFileName    = "winagent.json"
	defaultPollInterval    = 5 * time.Second
	selfUpdateRetryBackoff = 5 * time.Minute
	selfUpdateMaxJitterSec = 15
)

// SavedConfig persists the cluster token and last-known server URL for the Windows Service.
type SavedConfig struct {
	ServerURL    string `json:"server_url"`
	ClusterToken string `json:"cluster_token"`
}

// Run is the entrypoint for `lan-deploy-agent.exe winagent`.
func Run(ctx context.Context, version string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("winagent", flag.ContinueOnError)
	if stderr != nil {
		fs.SetOutput(stderr)
	}
	oneShot := fs.Bool("oneshot", false, "Chạy 1 lần theo nhóm tác vụ từ server rồi thoát (không cài Windows Service)")
	installSvc := fs.Bool("install", false, "Cài đặt và khởi chạy Windows Service LanDeployAgent")
	uninstallSvc := fs.Bool("uninstall", false, "Dừng, gỡ bỏ Windows Service LanDeployAgent và dọn sạch thư mục cài đặt")
	runAsSvc := fs.Bool("service", false, "Chạy ở chế độ Windows Service (được Windows SCM gọi)")
	serverFlag := fs.String("server", "", "Địa chỉ HTTP của LAN Deploy Server (ví dụ: http://192.168.50.1:8080)")
	tokenFlag := fs.String("token", "", "Cluster Token xác thực với LAN Deploy Server")
	groupsFlag := fs.String("groups", "all", "Nhóm tác vụ cho chế độ -oneshot: drivers, apps, utilities, lan_fix, all")
	configDirFlag := fs.String("config-dir", contract.PostInstallWindowsBaseDir, "Thư mục lưu cấu hình agent")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if *runAsSvc {
		if stdout == nil || stdout == os.Stdout {
			stdout = io.Discard
		}
		if stderr == nil || stderr == os.Stderr {
			stderr = io.Discard
		}
	} else {
		if stdout == nil {
			stdout = os.Stdout
		}
		if stderr == nil {
			stderr = os.Stderr
		}
	}

	configDir := strings.TrimSpace(*configDirFlag)
	if configDir == "" {
		configDir = contract.PostInstallWindowsBaseDir
	}

	// Clean up any leftover .old / .old.<ns> executables from prior self-updates.
	if exePath, err := os.Executable(); err == nil && strings.TrimSpace(exePath) != "" {
		cleanupStaleAgentOldBinaries(exePath)
	}

	if *uninstallSvc {
		return uninstallWindowsService(configDir, stdout)
	}

	if *installSvc {
		srvURL := strings.TrimRight(strings.TrimSpace(*serverFlag), "/")
		tok := strings.TrimSpace(*tokenFlag)
		if tok == "" {
			return errors.New("thiếu -token khi cài đặt Windows Agent")
		}
		if err := saveAgentConfig(configDir, SavedConfig{ServerURL: srvURL, ClusterToken: tok}); err != nil {
			return fmt.Errorf("không thể lưu cấu hình winagent: %w", err)
		}
		exePath, err := os.Executable()
		if err != nil {
			return fmt.Errorf("không thể xác định đường dẫn lan-deploy-agent.exe: %w", err)
		}
		return installWindowsService(exePath, configDir, stdout)
	}

	if *oneShot {
		return runOneShot(ctx, version, strings.TrimRight(strings.TrimSpace(*serverFlag), "/"), strings.TrimSpace(*tokenFlag), strings.TrimSpace(*groupsFlag), stdout, stderr)
	}

	saved, _ := loadAgentConfig(configDir)
	srvURL := strings.TrimRight(strings.TrimSpace(*serverFlag), "/")
	if srvURL == "" {
		srvURL = strings.TrimRight(strings.TrimSpace(saved.ServerURL), "/")
	}
	token := strings.TrimSpace(*tokenFlag)
	if token == "" {
		token = strings.TrimSpace(saved.ClusterToken)
	}
	if token == "" {
		return errors.New("thiếu Cluster Token (-token hoặc winagent.json)")
	}

	worker := func(runCtx context.Context) error {
		return runAgentLoop(runCtx, version, configDir, srvURL, token, *runAsSvc, stdout)
	}
	if *runAsSvc {
		return runAsWindowsService(ctx, worker)
	}
	return worker(ctx)
}

func saveAgentConfig(dir string, cfg SavedConfig) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, agentConfigFileName), append(raw, '\n'), 0o600)
}

func loadAgentConfig(dir string) (SavedConfig, error) {
	var cfg SavedConfig
	raw, err := os.ReadFile(filepath.Join(dir, agentConfigFileName))
	if err != nil {
		return cfg, err
	}
	err = json.Unmarshal(raw, &cfg)
	return cfg, err
}

func runOneShot(ctx context.Context, version, serverURL, token, groups string, stdout, stderr io.Writer) error {
	client := &http.Client{Timeout: 20 * time.Second}
	resolvedURL, err := resolveServerURL(ctx, client, token, serverURL, contract.WinAgentDiscoveryPort)
	if err != nil {
		return fmt.Errorf("không tìm thấy máy chủ LAN Deploy: %w", err)
	}
	if groups == "" {
		groups = "all"
	}

	info := collectHostInfo(version, "", false)
	q := url.Values{}
	q.Set("groups", groups)
	q.Set("model", info.Model)
	q.Set("client_id", info.ID)
	manifestURL := resolvedURL + contract.RouteWinAgentsOneShotManifest + "?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set(contract.HeaderAgentToken, token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("không thể tải manifest từ server: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("server từ chối manifest (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var manifest contract.PostInstallManifest
	if err := json.NewDecoder(resp.Body).Decode(&manifest); err != nil {
		return fmt.Errorf("lỗi đọc manifest JSON: %w", err)
	}
	if manifest.ServerURL == "" {
		manifest.ServerURL = resolvedURL
	}
	if strings.TrimSpace(manifest.ClientID) == "" {
		manifest.ClientID = info.ID
	}
	manifest.SkipPXEReporting = true
	manifest.KeepStagedFiles = false
	manifest.RebootAfter = false
	manifest.InstallWinAgent = false
	manifest.WinAgentToken = ""

	workDir, err := os.MkdirTemp("", "landeploy-oneshot-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	rawManifest, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(workDir, "manifest.json"), rawManifest, 0o600); err != nil {
		return err
	}

	deps := postinstall.DefaultDeps(stdout, stderr)
	return postinstall.RunWithDeps(ctx, workDir, deps)
}

var errSelfUpdated = errors.New("lan-deploy-agent.exe self-updated; restarting service")

func runAgentLoop(ctx context.Context, version, configDir, initialServerURL, token string, isService bool, stdout io.Writer) error {
	logger := log.New(stdout, "[WinAgent] ", log.LstdFlags)
	client := &http.Client{Timeout: 15 * time.Second}
	exePath, _ := os.Executable()
	exeSHA, _ := fileSHA256(exePath)

	serverURL := initialServerURL
	registered := false
	var lastUpdateFail time.Time
	staticModel, staticOSVer := collectPlatformModelAndOS()
	cachedUWFState := detectUWFState(staticOSVer)

	for {
		if ctx.Err() != nil {
			return nil
		}

		if serverURL == "" || !registered {
			resolved, err := resolveServerURL(ctx, client, token, serverURL, contract.WinAgentDiscoveryPort)
			if err != nil {
				logger.Printf("Đang chờ kết nối tới LAN Deploy Server (%v)...", err)
				sleepCtx(ctx, jitterPollInterval())
				continue
			}
			if resolved != serverURL {
				serverURL = resolved
				if err := saveAgentConfig(configDir, SavedConfig{ServerURL: serverURL, ClusterToken: token}); err != nil {
					logger.Printf("WARN: lưu cấu hình agent thất bại: %v", err)
				}
				logger.Printf("Đã phát hiện LAN Deploy Server tại %s", serverURL)
			}

			info := buildHostInfo(version, exeSHA, isService, staticModel, staticOSVer, cachedUWFState)
			if err := postJSON(ctx, client, serverURL+contract.RouteWinAgentsRegister, token, info, nil); err != nil {
				logger.Printf("Đăng ký với server %s thất bại: %v", serverURL, err)
				serverURL = ""
				sleepCtx(ctx, jitterPollInterval())
				continue
			}
			registered = true
			logger.Printf("Đã đăng ký máy %s (%s) với server %s", info.Hostname, info.ID, serverURL)
		}

		info := buildHostInfo(version, exeSHA, isService, staticModel, staticOSVer, cachedUWFState)
		var pollResp contract.WinAgentPollResponse
		pollURL := fmt.Sprintf("%s%s/%s/poll", serverURL, contract.RouteWinAgentsPrefix, url.PathEscape(info.ID))
		if err := getJSON(ctx, client, pollURL, token, &pollResp); err != nil {
			logger.Printf("Mất kết nối poll tới %s: %v — sẽ tìm lại server...", serverURL, err)
			registered = false
			serverURL = ""
			sleepCtx(ctx, jitterPollInterval())
			continue
		}

		if pollResp.Job != nil {
			// Check for newer binary on server before running a remote job.
			if exePath != "" && pollResp.Job.Action != contract.WinAgentActionUninstall {
				updated, uErr := CheckAndSelfUpdate(ctx, client, serverURL, token, exePath)
				if uErr != nil {
					logger.Printf("Cảnh báo tự cập nhật agent: %v", uErr)
					lastUpdateFail = time.Now()
				} else if updated {
					logger.Printf("Đã tự cập nhật lan-deploy-agent.exe lên bản mới nhất — thoát để Service tự khởi động lại.")
					return errSelfUpdated
				}
			}
			shouldExit, updatedUWF := executeRemoteJob(ctx, client, serverURL, token, info.ID, info.Hostname, info.OSVersion, configDir, *pollResp.Job, stdout, logger)
			if updatedUWF != "" {
				cachedUWFState = updatedUWF
			}
			if shouldExit {
				return nil
			}
		} else if shouldAutoUpdateOnIdle(exePath, exeSHA, pollResp.ServerBinarySHA256, lastUpdateFail, time.Now()) {
			jitter := randomUpdateJitter(selfUpdateMaxJitterSec)
			logger.Printf("Phát hiện bản lan-deploy-agent.exe mới trên server — chờ %v rồi tự động cập nhật...", jitter)
			sleepCtx(ctx, jitter)
			if ctx.Err() != nil {
				return nil
			}
			updated, uErr := CheckAndSelfUpdate(ctx, client, serverURL, token, exePath)
			if uErr != nil {
				logger.Printf("Cảnh báo tự cập nhật agent (sẽ thử lại sau %v): %v", selfUpdateRetryBackoff, uErr)
				lastUpdateFail = time.Now()
			} else if updated {
				logger.Printf("Đã tự động cập nhật lan-deploy-agent.exe theo server mới — thoát để Service tự khởi động lại.")
				return errSelfUpdated
			}
		}

		sleepCtx(ctx, jitterPollInterval())
	}
}

func executeRemoteJob(
	ctx context.Context,
	client *http.Client,
	serverURL, token, agentID, hostname, osVersion, configDir string,
	job contract.WinAgentJob,
	stdout io.Writer,
	logger *log.Logger,
) (exitProcess bool, updatedUWFState string) {
	reportWithUWF := func(state string, pct float64, step, errMsg, uwfState string) {
		upd := contract.WinAgentProgressUpdate{
			JobID:           job.JobID,
			State:           state,
			ProgressPercent: pct,
			CurrentStep:     step,
			ErrorMessage:    errMsg,
			UWFState:        uwfState,
		}
		u := fmt.Sprintf("%s%s/%s/progress", serverURL, contract.RouteWinAgentsPrefix, url.PathEscape(agentID))
		if err := postJSON(ctx, client, u, token, upd, nil); err != nil {
			logger.Printf("WARN: gửi tiến độ job %s (%s) thất bại: %v", job.JobID, state, err)
		}
	}
	report := func(state string, pct float64, step, errMsg string) {
		reportWithUWF(state, pct, step, errMsg, "")
	}
	uploadLog := func(data []byte) {
		if len(data) == 0 {
			return
		}
		logURL := fmt.Sprintf("%s%s/%s/logs", serverURL, contract.RouteWinAgentsPrefix, url.PathEscape(agentID))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, logURL, bytes.NewReader(data))
		if err != nil {
			logger.Printf("WARN: tạo request gửi log job %s thất bại: %v", job.JobID, err)
			return
		}
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		if token != "" {
			req.Header.Set(contract.HeaderAgentToken, token)
		}
		resp, err := client.Do(req)
		if err != nil {
			logger.Printf("WARN: gửi log job %s thất bại: %v", job.JobID, err)
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			logger.Printf("WARN: gửi log job %s trả về HTTP %d", job.JobID, resp.StatusCode)
		}
	}

	switch job.Action {
	case contract.WinAgentActionReboot:
		report("completed", 100, "Đang khởi động lại máy...", "")
		if err := triggerWindowsPowerAction("reboot"); err != nil {
			logger.Printf("WARN: kích hoạt khởi động lại máy thất bại: %v", err)
		}
		return false, ""

	case contract.WinAgentActionShutdown:
		report("completed", 100, "Đang tắt máy...", "")
		if err := triggerWindowsPowerAction("shutdown"); err != nil {
			logger.Printf("WARN: kích hoạt tắt máy thất bại: %v", err)
		}
		return false, ""

	case contract.WinAgentActionUninstall:
		report("completed", 100, "Đang gỡ sạch LanDeployAgent và dọn thư mục...", "")
		if err := scheduleDetachedUninstall(configDir); err != nil {
			logger.Printf("WARN: lập lịch gỡ LanDeployAgent thất bại: %v", err)
		}
		return true, ""

	case contract.WinAgentActionUWFFreeze:
		report("running", 25, "Đang bật đóng băng UWF (ổ C:)...", "")
		logCap := newSafeCaptureWriter(stdout)
		newState, needReboot, err := applyUWFFreeze(ctx, osVersion, logCap)
		uploadLog(logCap.Bytes())
		if err != nil {
			reportWithUWF("failed", 100, "Bật đóng băng UWF thất bại", err.Error(), newState)
			return false, newState
		}
		reportWithUWF("completed", 100, "Đã bật đóng băng UWF — đang khởi động lại...", "", newState)
		if needReboot {
			if err := triggerWindowsPowerAction("reboot"); err != nil {
				logger.Printf("WARN: khởi động lại sau khi bật UWF thất bại: %v", err)
			}
		}
		return false, newState

	case contract.WinAgentActionUWFUnfreeze:
		report("running", 25, "Đang tắt đóng băng UWF...", "")
		logCap := newSafeCaptureWriter(stdout)
		newState, needReboot, err := applyUWFUnfreeze(ctx, osVersion, logCap)
		uploadLog(logCap.Bytes())
		if err != nil {
			reportWithUWF("failed", 100, "Mở băng UWF thất bại", err.Error(), newState)
			return false, newState
		}
		reportWithUWF("completed", 100, "Đã tắt đóng băng UWF — đang khởi động lại...", "", newState)
		if needReboot {
			if err := triggerWindowsPowerAction("reboot"); err != nil {
				logger.Printf("WARN: khởi động lại sau khi tắt UWF thất bại: %v", err)
			}
		}
		return false, newState

	case contract.WinAgentActionCollectFiles:
		if job.Collect == nil || len(job.Collect.Paths) == 0 {
			report("failed", 0, "Thiếu đường dẫn thu thập từ server", "paths rỗng")
			return false, ""
		}
		report("running", 25, "Đang thu thập và gửi tệp lên Server...", "")
		var logBuf bytes.Buffer
		mw := io.MultiWriter(stdout, &logBuf)
		count, totalBytes, colErr := collectAndUploadFiles(ctx, client, serverURL, token, agentID, hostname, job.Collect, mw)
		uploadLog(logBuf.Bytes())
		if colErr != nil {
			report("failed", 100, "Thu thập tệp thất bại", colErr.Error())
			return false, ""
		}
		report("completed", 100, fmt.Sprintf("Đã gửi %d tệp (%d KB) lên Server", count, (totalBytes+1023)/1024), "")
		return false, ""

	case contract.WinAgentActionRunScript:
		if job.Script == nil || strings.TrimSpace(job.Script.Content) == "" {
			report("failed", 0, "Thiếu nội dung script từ server", "script rỗng")
			return false, ""
		}
		shellLabel := strings.ToUpper(strings.TrimSpace(job.Script.Shell))
		if shellLabel == "" {
			shellLabel = "POWERSHELL"
		}
		report("running", 20, fmt.Sprintf("Đang chạy script %s từ xa...", shellLabel), "")
		logCap := newSafeCaptureWriter(stdout)
		exitCode, runErr := executeInlineScript(ctx, job.Script, logCap)
		uploadLog(logCap.Bytes())
		if runErr != nil {
			report("failed", 100, fmt.Sprintf("Script %s lỗi (exit %d)", shellLabel, exitCode), runErr.Error())
			return false, ""
		}
		report("completed", 100, fmt.Sprintf("Đã chạy xong script %s (exit 0)", shellLabel), "")
		return false, ""

	case contract.WinAgentActionRunManifest:
		if job.Manifest == nil {
			report("failed", 0, "Thiếu manifest từ server", "manifest rỗng")
			return false, ""
		}
		report("running", 5, "Đang chuẩn bị thực thi tác vụ Windows...", "")
		workDir, err := os.MkdirTemp("", "landeploy-job-*")
		if err != nil {
			report("failed", 0, "Không thể tạo thư mục tạm", err.Error())
			return false, ""
		}
		defer func() { _ = os.RemoveAll(workDir) }()

		m := *job.Manifest
		if m.ServerURL == "" {
			m.ServerURL = serverURL
		}
		if strings.TrimSpace(m.ClientID) == "" {
			m.ClientID = agentID
		}
		// WinAgent already reports progress and uploads logs via /api/win-agents/{id}/*;
		// skip PXE-only /api/clients/{id}/* endpoints while keeping ClientID valid for ValidateManifest.
		m.SkipPXEReporting = true
		rawM, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			report("failed", 0, "Lỗi tuần tự hóa manifest", err.Error())
			return false, ""
		}
		if err := os.WriteFile(filepath.Join(workDir, "manifest.json"), rawM, 0o600); err != nil {
			report("failed", 0, "Không thể ghi manifest.json", err.Error())
			return false, ""
		}

		logCap := newSafeCaptureWriter(stdout)
		deps := postinstall.DefaultDeps(logCap, logCap)
		runErr := postinstall.RunWithDeps(ctx, workDir, deps)

		// Upload captured log back to server.
		uploadLog(logCap.Bytes())

		if runErr != nil {
			logger.Printf("Job %s thất bại: %v", job.JobID, runErr)
			report("failed", 100, "Tác vụ hoàn tất kèm lỗi", runErr.Error())
		} else {
			report("completed", 100, "Hoàn tất tác vụ", "")
		}
		return false, ""
	default:
		report("failed", 0, "Hành động không hỗ trợ", job.Action)
		return false, ""
	}
}

// CheckAndSelfUpdate compares the local binary SHA256 against the server's /api/runner/windows/meta
// and atomically swaps in the new binary (renaming the running .exe to .old on Windows).
func CheckAndSelfUpdate(ctx context.Context, client *http.Client, serverURL, token, exePath string) (bool, error) {
	if strings.TrimSpace(exePath) == "" {
		return false, nil
	}
	localSHA, err := fileSHA256(exePath)
	if err != nil {
		return false, err
	}

	var meta contract.RunnerArtifactMeta
	if err := getJSON(ctx, client, strings.TrimRight(serverURL, "/")+contract.RouteWinRunnerMeta, token, &meta); err != nil {
		return false, err
	}
	if !meta.Available || strings.TrimSpace(meta.SHA256) == "" {
		return false, nil
	}
	if strings.EqualFold(localSHA, strings.TrimSpace(meta.SHA256)) {
		return false, nil
	}

	// Download new binary to exePath + ".new"
	newPath := exePath + ".new"
	oldPath := exePath + ".old"
	_ = os.Remove(newPath)

	dlClient := &http.Client{Timeout: 5 * time.Minute}
	if client != nil {
		c := *client
		if c.Timeout <= 0 || c.Timeout < 5*time.Minute {
			c.Timeout = 5 * time.Minute
		}
		dlClient = &c
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(serverURL, "/")+contract.RouteWinRunnerBinary, nil)
	if err != nil {
		return false, err
	}
	if token != "" {
		req.Header.Set(contract.HeaderAgentToken, token)
	}
	resp, err := dlClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("tải binary mới thất bại (HTTP %d)", resp.StatusCode)
	}

	f, err := os.OpenFile(newPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return false, err
	}
	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(f, h), resp.Body)
	if err != nil {
		_ = f.Close()
		_ = os.Remove(newPath)
		return false, err
	}
	if resp.ContentLength > 0 && written != resp.ContentLength {
		_ = f.Close()
		_ = os.Remove(newPath)
		return false, fmt.Errorf("tải binary mới thiếu dữ liệu (%d/%d bytes)", written, resp.ContentLength)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(newPath)
		return false, err
	}

	gotSHA := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotSHA, strings.TrimSpace(meta.SHA256)) {
		_ = os.Remove(newPath)
		return false, fmt.Errorf("SHA256 binary mới không khớp (got %s, want %s)", gotSHA, meta.SHA256)
	}

	if err := os.Remove(oldPath); err != nil && !os.IsNotExist(err) {
		oldPath = fmt.Sprintf("%s.old.%d", exePath, time.Now().UnixNano())
	}
	if err := renameAgentFileWithRetry(exePath, oldPath); err != nil {
		if oldPath == exePath+".old" {
			oldPath = fmt.Sprintf("%s.old.%d", exePath, time.Now().UnixNano())
			err = renameAgentFileWithRetry(exePath, oldPath)
		}
		if err != nil {
			_ = os.Remove(newPath)
			return false, fmt.Errorf("không thể đổi tên binary cũ: %w", err)
		}
	}
	if err := renameAgentFileWithRetry(newPath, exePath); err != nil {
		_ = renameAgentFileWithRetry(oldPath, exePath)
		return false, fmt.Errorf("không thể thay thế binary mới: %w", err)
	}
	return true, nil
}

func renameAgentFileWithRetry(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil || os.IsNotExist(err) {
		return err
	}
	for _, delay := range []time.Duration{
		50 * time.Millisecond,
		100 * time.Millisecond,
		150 * time.Millisecond,
		250 * time.Millisecond,
	} {
		time.Sleep(delay)
		err = os.Rename(src, dst)
		if err == nil || os.IsNotExist(err) {
			return err
		}
	}
	return err
}

func cleanupStaleAgentOldBinaries(exePath string) {
	exact := exePath + ".old"
	prefix := exePath + ".old."
	matches, err := filepath.Glob(exePath + ".old*")
	if err != nil {
		_ = os.Remove(exact)
		return
	}
	for _, m := range matches {
		if m == exact || strings.HasPrefix(m, prefix) {
			_ = os.Remove(m)
		}
	}
}

func resolveServerURL(ctx context.Context, client *http.Client, token, fallbackURL string, discoveryPort int) (string, error) {
	fallbackURL = strings.TrimRight(strings.TrimSpace(fallbackURL), "/")
	if fallbackURL != "" {
		var meta contract.RunnerArtifactMeta
		if err := getJSON(ctx, client, fallbackURL+contract.RouteWinRunnerMeta, token, &meta); err == nil {
			return fallbackURL, nil
		}
	}
	discovered, err := DiscoverServerUDP(ctx, token, discoveryPort, "255.255.255.255", 3*time.Second)
	if err == nil && discovered != "" {
		return strings.TrimRight(discovered, "/"), nil
	}
	if fallbackURL != "" {
		return "", fmt.Errorf("không kết nối được %s và UDP discovery không phản hồi", fallbackURL)
	}
	return "", errors.New("không tìm thấy máy chủ LAN Deploy qua UDP discovery")
}

// DiscoverServerUDP broadcasts an authenticated LANDEPLOY-DISCOVER-v1 packet and returns the server's HTTP URL.
func DiscoverServerUDP(ctx context.Context, token string, port int, targetHost string, timeout time.Duration) (string, error) {
	if port <= 0 {
		port = contract.WinAgentDiscoveryPort
	}
	if strings.TrimSpace(targetHost) == "" {
		targetHost = "255.255.255.255"
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}

	var lc net.ListenConfig
	conn, err := lc.ListenPacket(ctx, "udp4", ":0")
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()

	dstIP := net.ParseIP(targetHost).To4()
	if dstIP == nil {
		return "", fmt.Errorf("địa chỉ discovery không hợp lệ: %s", targetHost)
	}
	dst := &net.UDPAddr{IP: dstIP, Port: port}

	payload, err := json.Marshal(contract.WinAgentDiscoveryRequest{
		Magic:     contract.WinAgentDiscoveryMagic,
		TokenHash: contract.HashAgentToken(token),
	})
	if err != nil {
		return "", err
	}
	if _, err := conn.WriteTo(payload, dst); err != nil {
		return "", err
	}

	deadline := time.Now().Add(timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetReadDeadline(deadline)

	buf := make([]byte, 2048)
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			return "", err
		}
		var resp contract.WinAgentDiscoveryResponse
		if err := json.Unmarshal(buf[:n], &resp); err != nil {
			continue
		}
		if resp.Magic == contract.WinAgentDiscoveryMagic && strings.TrimSpace(resp.ServerURL) != "" {
			return strings.TrimRight(strings.TrimSpace(resp.ServerURL), "/"), nil
		}
	}
}

func collectHostInfo(version, exeSHA string, isService bool) contract.WinAgentRegistration {
	model, osVer := collectPlatformModelAndOS()
	return buildHostInfo(version, exeSHA, isService, model, osVer, detectUWFState(osVer))
}

func buildHostInfo(version, exeSHA string, isService bool, model, osVer, uwfState string) contract.WinAgentRegistration {
	host, _ := os.Hostname()
	mac, ip := primaryMACAndIP()
	id := mac
	if id == "" {
		id = strings.ToLower(strings.TrimSpace(host))
	}
	return contract.WinAgentRegistration{
		ID:               id,
		Hostname:         strings.TrimSpace(host),
		IP:               ip,
		Model:            model,
		OSVersion:        osVer,
		Arch:             runtime.GOARCH,
		AgentVersion:     version,
		AgentSHA256:      exeSHA,
		RunningAsService: isService,
		UWFState:         uwfState,
	}
}

func primaryMACAndIP() (string, string) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		mac := strings.ToLower(iface.HardwareAddr.String())
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			return mac, ip4.String()
		}
	}
	return "", ""
}

func fileSHA256(path string) (string, error) { return clientutil.FileSHA256(path) }

func getJSON(ctx context.Context, client *http.Client, rawURL, token string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set(contract.HeaderAgentToken, token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if dst == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(dst)
}

func postJSON(ctx context.Context, client *http.Client, rawURL, token string, payload any, dst any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(contract.HeaderAgentToken, token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if dst == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(dst)
}

func jitterPollInterval() time.Duration { return clientutil.JitterDuration(defaultPollInterval) }

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func shouldAutoUpdateOnIdle(exePath, localSHA, serverSHA string, lastFail, now time.Time) bool {
	if strings.TrimSpace(exePath) == "" || strings.TrimSpace(localSHA) == "" || strings.TrimSpace(serverSHA) == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(localSHA), strings.TrimSpace(serverSHA)) {
		return false
	}
	if !lastFail.IsZero() && now.Sub(lastFail) < selfUpdateRetryBackoff {
		return false
	}
	return true
}

func randomUpdateJitter(maxSec int) time.Duration {
	if maxSec <= 0 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(maxSec+1)))
	if err != nil {
		return 0
	}
	return time.Duration(n.Int64()) * time.Second
}
