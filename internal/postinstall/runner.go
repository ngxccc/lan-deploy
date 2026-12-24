package postinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/hostops"
	"lan-deploy/internal/wingetpkg"
)

const (
	defaultProbeAttempts = 30
	defaultProbeDelay    = 3 * time.Second
)

// CommandResult captures the outcome of an external process invocation.
// Non-zero exit codes are reported via ExitCode with Err == nil so callers can
// handle Windows-specific codes like pnputil 259 (no-op) and 3010 (reboot needed).
type CommandResult struct {
	Output   string
	ExitCode int
	Err      error
}

// RunnerDeps holds injectable OS/network dependencies for cross-platform unit testing.
type RunnerDeps struct {
	HTTPClient          *http.Client
	DownloadClient      *http.Client
	IsAdmin             func() (bool, error)
	RunCommand          func(ctx context.Context, workDir, name string, args ...string) CommandResult
	GetRegistryDWORD    func(rootKey, subKey, valueName string) (uint32, bool, error)
	SetRegistryDWORD    func(rootKey, subKey, valueName string, value uint32) error
	SetRegistryString   func(rootKey, subKey, valueName, value string) error
	FindWinget          func() (string, error)
	ResolveWingetLite   func(ctx context.Context, serverURL string, reachable bool, pkgID string) (wingetpkg.ResolvedInstaller, error)
	EnsureRDPFirewall   func(ctx context.Context) error
	GetFreeDiskSpace    func(path string) (int64, error)
	TempDirs            func() []string
	ScheduleSelfCleanup func(baseDir string) error
	Sleep               func(ctx context.Context, d time.Duration) error
	Now                 func() time.Time
	SystemRoot          string
	ProbeAttempts       int
	ProbeDelay          time.Duration
	Stdout              io.Writer
	Stderr              io.Writer
}

// DefaultDeps returns production Windows dependencies for `lan-deploy.exe postinstall`.
func DefaultDeps(stdout, stderr io.Writer) RunnerDeps {
	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	return RunnerDeps{
		HTTPClient:          &http.Client{Timeout: 30 * time.Second},
		DownloadClient:      &http.Client{Timeout: 10 * time.Minute},
		IsAdmin:             hostops.IsAdministrator,
		RunCommand:          defaultRunCommand,
		GetRegistryDWORD:    hostops.GetRegistryDWORD,
		SetRegistryDWORD:    hostops.SetRegistryDWORD,
		SetRegistryString:   hostops.SetRegistryString,
		FindWinget:          defaultFindWinget,
		EnsureRDPFirewall:   hostops.EnsureRDPFirewallRule,
		GetFreeDiskSpace:    defaultGetFreeDiskSpace,
		TempDirs:            func() []string { return defaultTempDirs(sysRoot) },
		ScheduleSelfCleanup: defaultScheduleSelfCleanup,
		Sleep:               sleepWithContext,
		Now:                 time.Now,
		SystemRoot:          sysRoot,
		ProbeAttempts:       defaultProbeAttempts,
		ProbeDelay:          defaultProbeDelay,
		Stdout:              stdout,
		Stderr:              stderr,
	}
}

const (
	defaultCommandTimeout = 20 * time.Minute
	maxCommandOutputBytes = 4 << 20 // 4 MiB cap per subprocess output
)

type tailCaptureBuffer struct {
	mu  sync.Mutex
	cap int
	buf []byte
}

func (b *tailCaptureBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cap <= 0 {
		b.buf = append(b.buf, p...)
		return len(p), nil
	}
	if len(p) >= b.cap {
		b.buf = append(b.buf[:0], p[len(p)-b.cap:]...)
		return len(p), nil
	}
	if overflow := len(b.buf) + len(p) - b.cap; overflow > 0 {
		copy(b.buf, b.buf[overflow:])
		b.buf = b.buf[:len(b.buf)-overflow]
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *tailCaptureBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func defaultRunCommand(ctx context.Context, workDir, name string, args ...string) CommandResult {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultCommandTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	outBuf := &tailCaptureBuffer{cap: maxCommandOutputBytes}
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf
	err := cmd.Run()
	out := outBuf.String()
	if err == nil {
		return CommandResult{Output: out, ExitCode: 0}
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return CommandResult{Output: out, ExitCode: exitErr.ExitCode()}
	}
	return CommandResult{Output: out, ExitCode: -1, Err: err}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Run is the CLI entrypoint for `lan-deploy.exe postinstall`.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("postinstall", flag.ContinueOnError)
	if stderr != nil {
		fs.SetOutput(stderr)
	}
	baseDirFlag := fs.String("base-dir", contract.PostInstallWindowsBaseDir, "Post-install staging directory containing manifest.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return RunWithDeps(ctx, *baseDirFlag, DefaultDeps(stdout, stderr))
}

type runnerState struct {
	baseDir      string
	logFile      string
	logFD        *os.File
	manifestPath string
	deps         RunnerDeps
	rebootNeeded bool
	errs         []string
	warnings     []string
}

type progressPayload struct {
	ClientID        string               `json:"client_id"`
	State           contract.ClientState `json:"state"`
	ProgressPercent float64              `json:"progress_percent"`
	SpeedMBps       float64              `json:"speed_mbps"`
	CurrentStep     string               `json:"current_step"`
	ErrorMessage    string               `json:"error_message"`
}

// RunWithDeps executes the native Windows post-install lifecycle in baseDir.
func RunWithDeps(ctx context.Context, baseDir string, deps RunnerDeps) error {
	if ctx == nil {
		ctx = context.Background()
	}
	deps = fillDefaultDeps(deps)

	baseDir = strings.TrimSpace(baseDir)
	if baseDir == "" {
		baseDir = contract.PostInstallWindowsBaseDir
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return fmt.Errorf("resolve base-dir %q: %w", baseDir, err)
	}
	if err := os.MkdirAll(absBase, 0o755); err != nil {
		return fmt.Errorf("create base-dir %q: %w", absBase, err)
	}

	r := &runnerState{
		baseDir:      absBase,
		logFile:      filepath.Join(absBase, "postinstall.log"),
		manifestPath: filepath.Join(absBase, "manifest.json"),
		deps:         deps,
	}
	if f, openErr := os.OpenFile(r.logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); openErr == nil {
		r.logFD = f
		defer func() {
			_ = r.logFD.Close()
			r.logFD = nil
		}()
	}

	sessionStart := r.deps.Now()
	r.writeLog("=== LAN Deploy Windows Post-Install started ===")

	rawManifest, err := os.ReadFile(r.manifestPath)
	if err != nil {
		r.writeLog(fmt.Sprintf("Manifest not found at %s: %v", r.manifestPath, err))
		return fmt.Errorf("read manifest.json: %w", err)
	}
	manifest, err := contract.ParseManifest(rawManifest)
	if err != nil {
		r.writeLog(fmt.Sprintf("Invalid manifest at %s: %v", r.manifestPath, err))
		return fmt.Errorf("parse manifest.json: %w", err)
	}
	r.writeLog(fmt.Sprintf(
		"Config: client=%s server=%s online_drivers=%t install_win_agent=%t builtin_tasks=%d scripts=%d winget=%d",
		manifest.ClientID,
		manifest.ServerURL,
		manifest.OnlineDrivers,
		manifest.InstallWinAgent,
		len(manifest.BuiltinTasks),
		len(manifest.Scripts),
		len(manifest.WingetPackages),
	))

	isAdmin, adminErr := r.deps.IsAdmin()
	if adminErr != nil || !isAdmin {
		msg := "Post-install runner requires Administrator privileges"
		if adminErr != nil {
			r.writeLog(fmt.Sprintf("%s (%v)", msg, adminErr))
		} else {
			r.writeLog(msg)
		}
		r.sendLog(ctx, manifest)
		r.sendProgress(ctx, manifest, contract.StateFailed, 99, "Windows Post-Install: privilege check failed", msg)
		return errors.New(msg)
	}

	offlineNicFailed := false
	if nicDir := strings.TrimSpace(manifest.NICDriversDir); nicDir != "" {
		resolvedNICDir := r.resolveOfflineNICDir(nicDir)
		r.writeLog(fmt.Sprintf("Installing offline NIC drivers from %s", resolvedNICDir))
		if !r.invokePnpUtilDir(ctx, resolvedNICDir, "offline-nic") {
			offlineNicFailed = true
			r.writeLog("Offline NIC driver install reported non-standard exit code; continuing to network check")
		}
	}

	needsServer := strings.TrimSpace(manifest.DriverPack) != "" ||
		strings.TrimSpace(manifest.DriverTool) != "" ||
		len(manifest.Scripts) > 0 ||
		(manifest.Office365 != nil && manifest.Office365.Enabled)

	reachable := r.waitServerReachable(ctx, manifest.ServerURL)
	if reachable {
		r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: connected to server", "")
	} else if needsServer {
		r.errs = append(r.errs, "LAN server unreachable from Windows")
	}
	if offlineNicFailed && (!needsServer || !reachable) {
		r.errs = append(r.errs, "pnputil failed for offline NIC driver pack")
	}

	if reachable && strings.TrimSpace(manifest.DriverPack) != "" {
		driverDir := filepath.Join(r.baseDir, "drivers")
		r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: downloading driver pack "+manifest.DriverPack, "")
		if err := r.fetchAsset(ctx, manifest.ServerURL, "drivers", manifest.DriverPack, driverDir); err != nil {
			r.writeLog(fmt.Sprintf("Driver pack error: %v", err))
			r.errs = append(r.errs, fmt.Sprintf("driver pack %s: %v", manifest.DriverPack, err))
		} else {
			r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: installing drivers "+manifest.DriverPack, "")
			if !r.invokePnpUtilDir(ctx, driverDir, manifest.DriverPack) {
				r.errs = append(r.errs, "pnputil failed for driver pack "+manifest.DriverPack)
			}
		}
	}

	if manifest.OnlineDrivers {
		hasLocalDriverFallback := reachable && (strings.TrimSpace(manifest.DriverPack) != "" || strings.TrimSpace(manifest.DriverTool) != "")
		r.runOnlineDrivers(ctx, manifest, reachable, hasLocalDriverFallback)
	}

	if reachable && strings.TrimSpace(manifest.DriverTool) != "" {
		toolDir := filepath.Join(r.baseDir, "tools")
		r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: downloading tool "+manifest.DriverTool, "")
		if err := r.fetchAsset(ctx, manifest.ServerURL, "tools", manifest.DriverTool, toolDir); err != nil {
			r.writeLog(fmt.Sprintf("Driver tool error: %v", err))
			r.errs = append(r.errs, fmt.Sprintf("driver tool %s: %v", manifest.DriverTool, err))
		} else {
			r.runDriverTool(ctx, manifest, toolDir)
		}
	}

	if manifest.OnlineDrivers {
		r.auditMissingDrivers(ctx)
	}

	if len(manifest.WingetPackages) > 0 {
		r.runWingetPackages(ctx, manifest, reachable)
	}

	if len(manifest.OnlineInstallers) > 0 {
		r.runOnlineInstallers(ctx, manifest, reachable)
	}

	if reachable && len(manifest.Scripts) > 0 {
		r.runScripts(ctx, manifest)
	}

	if manifest.Office365 != nil && manifest.Office365.Enabled {
		r.runOffice365(ctx, manifest, reachable)
	}

	if len(manifest.BuiltinTasks) > 0 {
		r.runBuiltinTasks(ctx, manifest, reachable)
	}

	if manifest.InstallWinAgent {
		r.runInstallWinAgent(ctx, manifest)
	}

	if len(r.errs) == 0 {
		shouldSelfClean := !manifest.KeepStagedFiles && !manifest.InstallWinAgent
		if !manifest.KeepStagedFiles {
			if shouldSelfClean {
				r.writeLog("Cleaning up staged post-install payloads (scheduling removal of runner directory after exit)")
			} else {
				r.writeLog("Cleaning up staged post-install payloads (preserving postinstall.log and lan-deploy-agent.exe for LanDeployAgent service)")
			}
			for _, item := range []string{"nic-drivers", "drivers", "tools", "scripts", "online-installers", "office365", "manifest.json"} {
				_ = os.RemoveAll(filepath.Join(r.baseDir, item))
			}
		}
		doneMsg := "Windows Post-Install completed"
		if r.rebootNeeded && !manifest.RebootAfter {
			doneMsg = "Windows Post-Install completed (reboot recommended)"
		}
		if len(r.warnings) > 0 {
			doneMsg += " (cảnh báo: " + strings.Join(r.warnings, "; ") + ")"
		}
		r.writeLog(fmt.Sprintf("%s (elapsed=%s)", doneMsg, r.deps.Now().Sub(sessionStart).Round(100*time.Millisecond)))
		r.sendLog(ctx, manifest)
		r.sendProgress(ctx, manifest, contract.StateCompleted, 100, doneMsg, "")
		if shouldSelfClean && r.deps.ScheduleSelfCleanup != nil {
			if err := r.deps.ScheduleSelfCleanup(r.baseDir); err != nil {
				r.writeLog(fmt.Sprintf("Self-cleanup scheduling warning: %v", err))
			}
		}
		if manifest.RebootAfter {
			r.writeLog("Scheduling Windows reboot in 15 seconds")
			shutdownExe := filepath.Join(r.deps.SystemRoot, "System32", "shutdown.exe")
			res := r.deps.RunCommand(ctx, "", shutdownExe, "/r", "/t", "15", "/c", "LAN Deploy Post-Install complete")
			if res.Err != nil || res.ExitCode != 0 {
				r.writeLog(fmt.Sprintf("shutdown.exe returned code %d (err=%v): %s", res.ExitCode, res.Err, strings.TrimSpace(res.Output)))
			}
		}
		return nil
	}

	errSummary := strings.Join(r.errs, "; ")
	r.writeLog(fmt.Sprintf("Post-install finished with errors (elapsed=%s): %s",
		r.deps.Now().Sub(sessionStart).Round(100*time.Millisecond), errSummary))
	r.sendLog(ctx, manifest)
	r.sendProgress(ctx, manifest, contract.StateFailed, 99, "Windows Post-Install failed", errSummary)
	if !manifest.KeepStagedFiles && !manifest.InstallWinAgent {
		r.writeLog("Cleaning up staged post-install payloads after error (install_win_agent=false)")
		for _, item := range []string{"nic-drivers", "drivers", "tools", "scripts", "online-installers", "office365", "manifest.json"} {
			_ = os.RemoveAll(filepath.Join(r.baseDir, item))
		}
		if r.deps.ScheduleSelfCleanup != nil {
			if err := r.deps.ScheduleSelfCleanup(r.baseDir); err != nil {
				r.writeLog(fmt.Sprintf("Self-cleanup scheduling warning: %v", err))
			}
		}
	}
	return fmt.Errorf("post-install failed: %s", errSummary)
}

func fillDefaultDeps(d RunnerDeps) RunnerDeps {
	def := DefaultDeps(d.Stdout, d.Stderr)
	if d.HTTPClient == nil {
		d.HTTPClient = def.HTTPClient
	}
	if d.DownloadClient == nil {
		d.DownloadClient = d.HTTPClient
	}
	if d.IsAdmin == nil {
		d.IsAdmin = def.IsAdmin
	}
	if d.RunCommand == nil {
		d.RunCommand = def.RunCommand
	}
	if d.GetRegistryDWORD == nil {
		d.GetRegistryDWORD = def.GetRegistryDWORD
	}
	if d.SetRegistryDWORD == nil {
		d.SetRegistryDWORD = def.SetRegistryDWORD
	}
	if d.SetRegistryString == nil {
		d.SetRegistryString = def.SetRegistryString
	}
	if d.FindWinget == nil {
		d.FindWinget = def.FindWinget
	}
	if d.ResolveWingetLite == nil {
		httpClient := d.HTTPClient
		dlClient := d.DownloadClient
		d.ResolveWingetLite = func(ctx context.Context, serverURL string, reachable bool, pkgID string) (wingetpkg.ResolvedInstaller, error) {
			return defaultResolveWingetLite(ctx, httpClient, dlClient, serverURL, reachable, pkgID)
		}
	}
	if d.EnsureRDPFirewall == nil {
		d.EnsureRDPFirewall = def.EnsureRDPFirewall
	}
	if d.GetFreeDiskSpace == nil {
		d.GetFreeDiskSpace = def.GetFreeDiskSpace
	}
	if strings.TrimSpace(d.SystemRoot) == "" {
		d.SystemRoot = def.SystemRoot
	}
	if d.TempDirs == nil {
		sysRoot := d.SystemRoot
		d.TempDirs = func() []string { return defaultTempDirs(sysRoot) }
	}
	if d.ScheduleSelfCleanup == nil {
		d.ScheduleSelfCleanup = def.ScheduleSelfCleanup
	}
	if d.Sleep == nil {
		d.Sleep = def.Sleep
	}
	if d.Now == nil {
		d.Now = def.Now
	}
	if strings.TrimSpace(d.SystemRoot) == "" {
		d.SystemRoot = def.SystemRoot
	}
	if d.ProbeAttempts <= 0 {
		d.ProbeAttempts = def.ProbeAttempts
	}
	if d.ProbeDelay < 0 {
		d.ProbeDelay = def.ProbeDelay
	}
	return d
}

func (r *runnerState) resolveOfflineNICDir(manifestDir string) string {
	if _, err := os.Stat(manifestDir); err == nil {
		return manifestDir
	}
	if strings.EqualFold(manifestDir, contract.PostInstallWindowsNICDriversDir) &&
		!strings.EqualFold(r.baseDir, contract.PostInstallWindowsBaseDir) {
		alt := filepath.Join(r.baseDir, "nic-drivers")
		if _, err := os.Stat(alt); err == nil {
			return alt
		}
	}
	return manifestDir
}

func (r *runnerState) writeLog(msg string) {
	ts := r.deps.Now().Format("2006-01-02 15:04:05")
	line := fmt.Sprintf("[%s] %s\r\n", ts, msg)
	if r.logFD != nil {
		_, _ = r.logFD.WriteString(line)
	} else if f, err := os.OpenFile(r.logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
	if r.deps.Stdout != nil {
		_, _ = io.WriteString(r.deps.Stdout, line)
	}
}

func (r *runnerState) logLines(prefix, output string) {
	norm := strings.ReplaceAll(output, "\r\n", "\n")
	for _, rawLine := range strings.Split(norm, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		r.writeLog(prefix + line)
	}
}

func (r *runnerState) sendProgress(ctx context.Context, m contract.PostInstallManifest, state contract.ClientState, percent float64, step, errMsg string) {
	if m.SkipPXEReporting || strings.TrimSpace(m.ServerURL) == "" || strings.TrimSpace(m.ClientID) == "" {
		return
	}
	payload, err := json.Marshal(progressPayload{
		ClientID:        m.ClientID,
		State:           state,
		ProgressPercent: percent,
		SpeedMBps:       0,
		CurrentStep:     step,
		ErrorMessage:    errMsg,
	})
	if err != nil {
		return
	}
	endpoint := fmt.Sprintf("%s%s/%s/progress",
		strings.TrimRight(strings.TrimSpace(m.ServerURL), "/"),
		contract.RouteClientsPrefix,
		url.PathEscape(m.ClientID),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		r.writeLog(fmt.Sprintf("Progress request build failed (%s / %s): %v", state, step, err))
		return
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := r.deps.HTTPClient.Do(req)
	if err != nil {
		r.writeLog(fmt.Sprintf("Progress report failed (%s / %s): %v", state, step, err))
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		r.writeLog(fmt.Sprintf("Progress report HTTP %d (%s / %s)", resp.StatusCode, state, step))
	}
}

func (r *runnerState) sendLog(ctx context.Context, m contract.PostInstallManifest) {
	if m.SkipPXEReporting || strings.TrimSpace(m.ServerURL) == "" || strings.TrimSpace(m.ClientID) == "" {
		return
	}
	raw, err := readLogFileTail(r.logFile, contract.MaxPostInstallLogBytes+4)
	if err != nil {
		r.writeLog(fmt.Sprintf("WARN: cannot read log file %s for upload: %v", r.logFile, err))
		return
	}
	if len(raw) == 0 {
		return
	}
	trimmed := contract.TrimUTF8Tail(raw, contract.MaxPostInstallLogBytes)
	endpoint := fmt.Sprintf("%s%s/%s/logs",
		strings.TrimRight(strings.TrimSpace(m.ServerURL), "/"),
		contract.RouteClientsPrefix,
		url.PathEscape(m.ClientID),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(trimmed))
	if err != nil {
		r.writeLog(fmt.Sprintf("Log upload request failed: %v", err))
		return
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set(contract.HeaderClientLogSource, contract.ClientLogSourcePostInstall)
	resp, err := r.deps.HTTPClient.Do(req)
	if err != nil {
		r.writeLog(fmt.Sprintf("Log upload failed: %v", err))
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		r.writeLog(fmt.Sprintf("Log upload HTTP %d", resp.StatusCode))
	}
}

func (r *runnerState) waitServerReachable(ctx context.Context, serverURL string) bool {
	probe := strings.TrimRight(strings.TrimSpace(serverURL), "/") + contract.RouteSnapshot
	attempts := r.deps.ProbeAttempts
	if attempts <= 0 {
		attempts = 1
	}
	for i := 1; i <= attempts; i++ {
		if ctx.Err() != nil {
			return false
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, probe, nil)
		if err != nil {
			r.writeLog(fmt.Sprintf("Invalid server probe URL %q: %v", probe, err))
			return false
		}
		resp, err := r.deps.HTTPClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 500 {
				r.writeLog(fmt.Sprintf("LAN server reachable on attempt %d (%s)", i, probe))
				return true
			}
			r.writeLog(fmt.Sprintf("Waiting for LAN server (%d/%d): HTTP %d", i, attempts, resp.StatusCode))
		} else {
			r.writeLog(fmt.Sprintf("Waiting for LAN server (%d/%d): %v", i, attempts, err))
		}
		if i < attempts {
			if err := r.deps.Sleep(ctx, r.deps.ProbeDelay); err != nil {
				return false
			}
		}
	}
	return false
}

func (r *runnerState) invokePnpUtilDir(ctx context.Context, driverDir, label string) bool {
	info, err := os.Stat(driverDir)
	if err != nil || !info.IsDir() {
		r.writeLog(fmt.Sprintf("Driver directory not found for %s: %s", label, driverDir))
		return true
	}
	infCount := 0
	_ = filepath.WalkDir(driverDir, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if strings.EqualFold(filepath.Ext(d.Name()), ".inf") {
			infCount++
		}
		return nil
	})
	if infCount == 0 {
		r.writeLog(fmt.Sprintf("No .inf files found in %s for %s", driverDir, label))
		return true
	}

	r.writeLog(fmt.Sprintf("Running pnputil for %s (%d .inf files)", label, infCount))
	pnpStart := r.deps.Now()
	pnpExe := filepath.Join(r.deps.SystemRoot, "System32", "pnputil.exe")
	pattern := filepath.Join(driverDir, "*.inf")
	res := r.deps.RunCommand(ctx, "", pnpExe, "/add-driver", pattern, "/subdirs", "/install")
	pnpElapsed := r.deps.Now().Sub(pnpStart).Round(100 * time.Millisecond)
	r.logLines("pnputil: ", res.Output)
	if res.Err != nil {
		r.writeLog(fmt.Sprintf("pnputil (%s) launch error (elapsed=%s): %v", label, pnpElapsed, res.Err))
		return false
	}
	switch res.ExitCode {
	case 0:
		r.writeLog(fmt.Sprintf("pnputil (%s) succeeded (exit 0, elapsed=%s)", label, pnpElapsed))
		return true
	case 259:
		r.writeLog(fmt.Sprintf("pnputil (%s) completed with no additional drivers needed (exit 259, elapsed=%s)", label, pnpElapsed))
		return true
	case 3010:
		r.writeLog(fmt.Sprintf("pnputil (%s) succeeded and requested reboot (exit 3010, elapsed=%s)", label, pnpElapsed))
		r.rebootNeeded = true
		return true
	default:
		r.writeLog(fmt.Sprintf("pnputil (%s) exited with code %d (elapsed=%s)", label, res.ExitCode, pnpElapsed))
		return false
	}
}

func (r *runnerState) fetchAsset(ctx context.Context, serverURL, kind, name, destDir string) error {
	if err := contract.ValidateSafeAssetName(name); err != nil {
		return fmt.Errorf("unsafe asset name %q: %w", name, err)
	}
	if err := os.RemoveAll(destDir); err != nil {
		return fmt.Errorf("clean destination %q: %w", destDir, err)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("create destination %q: %w", destDir, err)
	}

	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	encName := url.PathEscape(name)
	if strings.HasSuffix(strings.ToLower(name), ".zip") {
		tmpZip := filepath.Join(r.baseDir, "download-"+kind+".zip")
		defer func() { _ = os.Remove(tmpZip) }()

		archiveURL := fmt.Sprintf("%s%s%s/%s", base, contract.RoutePostInstallPrefix, url.PathEscape(kind), encName)
		r.writeLog("Downloading archive " + archiveURL)
		if err := r.downloadToFile(ctx, archiveURL, tmpZip); err != nil {
			return err
		}
		if _, _, err := contract.ExtractZipSafely(tmpZip, destDir, contract.DefaultMaxZipFiles, contract.DefaultMaxZipBytes); err != nil {
			return err
		}
		return nil
	}

	listURL := fmt.Sprintf("%s%s?kind=%s&name=%s",
		base,
		contract.RoutePostInstallFiles,
		url.QueryEscape(kind),
		url.QueryEscape(name),
	)
	r.writeLog("Listing folder pack " + listURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
	if err != nil {
		return err
	}
	resp, err := r.deps.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("list folder pack HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var listing contract.PostInstallFileList
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&listing); err != nil {
		return fmt.Errorf("decode folder pack listing: %w", err)
	}
	if len(listing.Files) == 0 {
		return fmt.Errorf("empty file list returned for %s/%s", kind, name)
	}

	destAbs, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	destPrefix := destAbs + string(os.PathSeparator)

	for _, rel := range listing.Files {
		cleanRel, err := contract.SanitizeRelPath(rel)
		if err != nil || cleanRel == "" {
			return fmt.Errorf("unsafe relative file path from server: %q", rel)
		}
		localPath := filepath.Clean(filepath.Join(destAbs, cleanRel))
		if !strings.HasPrefix(localPath, destPrefix) {
			return fmt.Errorf("relative file path escapes destination: %q", rel)
		}
		if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
			return err
		}
		segs := strings.Split(filepath.ToSlash(cleanRel), "/")
		for i := range segs {
			segs[i] = url.PathEscape(segs[i])
		}
		fileURL := fmt.Sprintf("%s%s%s/%s/%s",
			base,
			contract.RoutePostInstallPrefix,
			url.PathEscape(kind),
			encName,
			strings.Join(segs, "/"),
		)
		if err := r.downloadToFile(ctx, fileURL, localPath); err != nil {
			return err
		}
	}
	return nil
}

func (r *runnerState) downloadToFile(ctx context.Context, rawURL, destPath string) error {
	return r.downloadToFileWithSHA256(ctx, rawURL, destPath, "")
}

func (r *runnerState) runDriverTool(ctx context.Context, manifest contract.PostInstallManifest, toolDir string) {
	sdioPath, err := findSDIOExecutable(toolDir)
	if err != nil {
		r.writeLog(fmt.Sprintf("Driver tool error: %v", err))
		r.errs = append(r.errs, fmt.Sprintf("driver tool %s: %v", manifest.DriverTool, err))
		return
	}
	sdioName := filepath.Base(sdioPath)
	r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: running "+sdioName, "")
	r.writeLog("Launching SDIO: " + sdioPath)
	sdioStart := r.deps.Now()
	res := r.deps.RunCommand(ctx, filepath.Dir(sdioPath), sdioPath, "-autoinstall", "-autoclose", "-nologfile", "-license")
	sdioElapsed := r.deps.Now().Sub(sdioStart).Round(100 * time.Millisecond)
	r.logLines(sdioName+": ", res.Output)
	if res.Err != nil {
		r.writeLog(fmt.Sprintf("SDIO launch error (elapsed=%s): %v", sdioElapsed, res.Err))
		r.errs = append(r.errs, fmt.Sprintf("driver tool %s: %v", sdioName, res.Err))
		return
	}
	r.writeLog(fmt.Sprintf("SDIO exited with code %d (elapsed=%s)", res.ExitCode, sdioElapsed))
	if res.ExitCode == 3010 {
		r.rebootNeeded = true
	} else if res.ExitCode != 0 {
		r.errs = append(r.errs, fmt.Sprintf("driver tool %s exited with code %d", sdioName, res.ExitCode))
	}
}

func findSDIOExecutable(toolDir string) (string, error) {
	var x64Candidates []string
	var fallbackCandidates []string
	err := filepath.WalkDir(toolDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		lower := strings.ToLower(d.Name())
		if !strings.HasSuffix(lower, ".exe") {
			return nil
		}
		if strings.HasPrefix(lower, "sdio_x64") {
			x64Candidates = append(x64Candidates, path)
		} else if strings.HasPrefix(lower, "sdio") {
			fallbackCandidates = append(fallbackCandidates, path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(x64Candidates) > 0 {
		sort.Strings(x64Candidates)
		return x64Candidates[0], nil
	}
	if len(fallbackCandidates) > 0 {
		sort.Strings(fallbackCandidates)
		return fallbackCandidates[0], nil
	}
	return "", fmt.Errorf("no SDIO executable found")
}

func (r *runnerState) runScripts(ctx context.Context, manifest contract.PostInstallManifest) {
	scriptsDir := filepath.Join(r.baseDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		r.writeLog(fmt.Sprintf("Create scripts dir error: %v", err))
		r.errs = append(r.errs, fmt.Sprintf("scripts dir: %v", err))
		return
	}
	base := strings.TrimRight(strings.TrimSpace(manifest.ServerURL), "/")

	for _, scriptName := range manifest.Scripts {
		if err := contract.ValidateSafeAssetName(scriptName); err != nil {
			msg := fmt.Sprintf("unsafe script name rejected: %s", scriptName)
			r.writeLog(msg)
			r.errs = append(r.errs, fmt.Sprintf("script %s: %v", scriptName, err))
			continue
		}
		cleanRel, err := contract.SanitizeRelPath(scriptName)
		if err != nil || cleanRel == "" || filepath.Base(cleanRel) != cleanRel {
			msg := fmt.Sprintf("unsafe script path rejected: %s", scriptName)
			r.writeLog(msg)
			r.errs = append(r.errs, fmt.Sprintf("script %s: %s", scriptName, msg))
			continue
		}

		r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: running "+scriptName, "")
		scriptURL := fmt.Sprintf("%s%sscripts/%s", base, contract.RoutePostInstallPrefix, url.PathEscape(scriptName))
		localScript := filepath.Join(scriptsDir, cleanRel)
		r.writeLog("Downloading script " + scriptURL)
		if err := r.downloadToFile(ctx, scriptURL, localScript); err != nil {
			r.writeLog(fmt.Sprintf("Script %s download error: %v", scriptName, err))
			r.errs = append(r.errs, fmt.Sprintf("script %s: %v", scriptName, err))
			continue
		}

		ext := strings.ToLower(filepath.Ext(scriptName))
		var res CommandResult
		switch ext {
		case ".ps1":
			psExe := filepath.Join(r.deps.SystemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
			res = r.deps.RunCommand(ctx, scriptsDir, psExe, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", localScript)
		case ".cmd", ".bat":
			cmdExe := filepath.Join(r.deps.SystemRoot, "System32", "cmd.exe")
			res = r.deps.RunCommand(ctx, scriptsDir, cmdExe, "/d", "/c", "call", localScript)
		case ".msi":
			msiExe := filepath.Join(r.deps.SystemRoot, "System32", "msiexec.exe")
			res = r.deps.RunCommand(ctx, scriptsDir, msiExe, "/i", localScript, "/qn", "/norestart")
		default:
			r.errs = append(r.errs, fmt.Sprintf("script %s: unsupported extension %q", scriptName, ext))
			continue
		}

		r.logLines(scriptName+": ", res.Output)
		if res.Err != nil {
			r.writeLog(fmt.Sprintf("Script %s launch error: %v", scriptName, res.Err))
			r.errs = append(r.errs, fmt.Sprintf("script %s: %v", scriptName, res.Err))
			continue
		}
		r.writeLog(fmt.Sprintf("Script %s exited with code %d", scriptName, res.ExitCode))
		if res.ExitCode == 3010 || res.ExitCode == 1641 {
			r.rebootNeeded = true
		} else if res.ExitCode != 0 {
			r.errs = append(r.errs, fmt.Sprintf("script %s exited with code %d", scriptName, res.ExitCode))
		}
	}
}

func (r *runnerState) runInstallWinAgent(ctx context.Context, manifest contract.PostInstallManifest) {
	token := strings.TrimSpace(manifest.WinAgentToken)
	if token == "" {
		msg := "install_win_agent enabled but win_agent_token is missing"
		r.writeLog("WinAgent install error: " + msg)
		r.errs = append(r.errs, msg)
		return
	}
	exePath := filepath.Join(r.baseDir, contract.PostInstallWindowsExeName)
	r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: installing LanDeployAgent service", "")
	r.writeLog("Installing LanDeployAgent Windows Service (opt-in) against " + manifest.ServerURL)
	res := r.deps.RunCommand(ctx, r.baseDir, exePath, "winagent", "-install", "-server", manifest.ServerURL, "-token", token)
	if res.Err != nil || res.ExitCode != 0 {
		out := strings.ReplaceAll(strings.TrimSpace(res.Output), token, "[REDACTED]")
		r.writeLog(fmt.Sprintf("LanDeployAgent install failed (code=%d, err=%v): %s", res.ExitCode, res.Err, out))
		r.errs = append(r.errs, fmt.Sprintf("install LanDeployAgent failed (code=%d)", res.ExitCode))
		return
	}
	r.writeLog("LanDeployAgent Windows Service installed and started successfully")
}

func readLogFileTail(path string, maxBytes int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		return nil, nil
	}
	readCap := int64(maxBytes)
	if info.Size() > readCap {
		if _, err := f.Seek(info.Size()-readCap, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, readCap))
}
