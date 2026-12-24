package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lan-deploy/internal/clientutil"
	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

const maxControlResponseBytes = 1 << 20 // 1 MiB cap for control-plane HTTP responses

// RunnerConfig configures an AgentRunner.
type RunnerConfig struct {
	ServerURL         string
	WorkDir           string
	Mode              contract.AgentMode
	MockFirmware      string
	DryRun            bool
	PollInterval      time.Duration
	RetryInterval     time.Duration
	HeartbeatInterval time.Duration
	HTTPClient        *http.Client
	Now               func() time.Time
	Logf              func(string, ...interface{})
	Console           *ConsoleLogger
}

// AgentRunner runs the client deploy and capture lifecycle over HostAdapter and ArtifactTransport.
type AgentRunner struct {
	serverURL          string
	serverHost         string
	workDir            string
	imagel32LibDir     string
	mode               contract.AgentMode
	mockFirmware       string
	dryRun             bool
	pollInterval       time.Duration
	retryInterval      time.Duration
	heartbeatInterval  time.Duration
	http               *http.Client
	host               HostAdapter
	transport          ArtifactTransport
	now                func() time.Time
	logf               func(string, ...interface{})
	console            *ConsoleLogger
	bootNICName        string
	cachedCaptureParts []LinuxPartitionCandidate
}

// NewRunner creates an AgentRunner backed by host and transport.
// When transport is nil, it defaults to DryRunTransport if cfg.DryRun is true,
// or HTTPArtifactTransport otherwise.
func NewRunner(cfg RunnerConfig, host HostAdapter, transport ArtifactTransport) (*AgentRunner, error) {
	serverURL := NormalizeServerURL(cfg.ServerURL)
	if serverURL == "" {
		return nil, errors.New("server URL is required")
	}
	parsedURL, err := url.Parse(serverURL)
	if err != nil {
		return nil, fmt.Errorf("invalid server URL %q: %w", serverURL, err)
	}
	if host == nil {
		return nil, errors.New("host adapter is required")
	}
	workDir := strings.TrimSpace(cfg.WorkDir)
	if workDir == "" {
		workDir = "/tmp/lan-deploy"
	}
	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	retryInterval := cfg.RetryInterval
	if retryInterval <= 0 {
		retryInterval = 3 * time.Second
	}
	heartbeatInterval := cfg.HeartbeatInterval
	if heartbeatInterval <= 0 {
		heartbeatInterval = defaultDeployHeartbeatInterval
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	if transport == nil {
		if cfg.DryRun {
			transport = &DryRunTransport{HTTPClient: httpClient, Logf: cfg.Logf}
		} else {
			transport = &HTTPArtifactTransport{HTTPClient: httpClient}
		}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logf := cfg.Logf
	if logf == nil && cfg.Console != nil {
		logf = cfg.Console.Logf
	}
	return &AgentRunner{
		serverURL:         serverURL,
		serverHost:        parsedURL.Hostname(),
		workDir:           workDir,
		mode:              cfg.Mode,
		mockFirmware:      strings.ToLower(strings.TrimSpace(cfg.MockFirmware)),
		dryRun:            cfg.DryRun,
		pollInterval:      pollInterval,
		retryInterval:     retryInterval,
		heartbeatInterval: heartbeatInterval,
		http:              httpClient,
		host:              host,
		transport:         transport,
		now:               nowFn,
		logf:              logf,
		console:           cfg.Console,
	}, nil
}

func (r *AgentRunner) log(format string, args ...interface{}) {
	if r.logf != nil {
		r.logf(format, args...)
	}
}

// ParseServerFromCmdline extracts server=<url> from a Linux /proc/cmdline string.
func ParseServerFromCmdline(cmdline string) string {
	for _, tok := range strings.Fields(cmdline) {
		if strings.HasPrefix(tok, "server=") {
			return strings.TrimPrefix(tok, "server=")
		}
	}
	return ""
}

// NormalizeServerURL trims whitespace, prepends http:// if absent, and strips trailing slashes.
func NormalizeServerURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "http://" + s
	}
	return strings.TrimRight(s, "/")
}

func (r *AgentRunner) resolveURL(ref string) string {
	s := strings.TrimSpace(ref)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	return r.serverURL + s
}

// ProbeHardware probes client hardware and applies any explicit MockFirmware override.
func (r *AgentRunner) ProbeHardware() (contract.ClientRegistration, error) {
	reg := r.host.ProbeHardware(r.serverHost)
	if r.mode != "" {
		reg.Mode = r.mode
	}
	if r.mockFirmware != "" {
		switch r.mockFirmware {
		case string(contract.FirmwareLegacy):
			reg.Firmware = contract.FirmwareLegacy
		case string(contract.FirmwareUEFI):
			reg.Firmware = contract.FirmwareUEFI
		default:
			return contract.ClientRegistration{}, fmt.Errorf("invalid -mock-firmware %q: expected legacy or uefi", r.mockFirmware)
		}
	}
	if reg.NIC != nil && strings.TrimSpace(reg.NIC.Name) != "" {
		r.bootNICName = strings.TrimSpace(reg.NIC.Name)
	}
	if r.mode == contract.AgentModeCapture {
		if parts, pErr := r.probeCapturePartitions(context.Background(), ""); pErr != nil {
			r.log("[CAPTURE] Initial partition scan failed: %v", pErr)
		} else {
			r.cachedCaptureParts = parts
			reg.CapturePartitions = toContractCapturePartitions(parts)
			r.log("[CAPTURE] Initial scan found %d Windows/NTFS/BitLocker partition(s)", len(reg.CapturePartitions))
		}
	}
	return reg, nil
}

var errClientNotRegistered = errors.New("client not registered on server")

// Run executes a single agent deployment lifecycle: probe -> register -> poll -> deploy -> post-action.
func (r *AgentRunner) Run(ctx context.Context) error {
	reg, err := r.ProbeHardware()
	if err != nil {
		return err
	}
	shortCode := contract.ShortPairingCode(reg.IP, reg.MAC)
	if r.console != nil {
		r.console.PrintBanner(shortCode, r.serverURL, string(reg.Firmware), reg.MAC, reg.IP, string(reg.Mode), len(reg.Disks))
	} else {
		r.log("[AGENT] Pairing Code: %s | Server: %s | Firmware: %s | MAC: %s | IP: %s | Disks: %d",
			shortCode, r.serverURL, reg.Firmware, reg.MAC, reg.IP, len(reg.Disks))
	}

	clientID, err := r.RegisterWithRetry(ctx, reg)
	if err != nil {
		return err
	}
	r.log("[AGENT] Registered with server as client ID: %s", clientID)

	poll, pollReceivedAt, err := r.pollForWork(ctx, clientID, false)
	if err != nil {
		return err
	}
	if poll.PowerAction != "" {
		return r.host.PowerAction(ctx, poll.PowerAction)
	}
	if poll.CaptureTask != nil {
		r.log("[CAPTURE] Received capture task %s: output=%s compression=%s",
			poll.CaptureTask.TaskID, poll.CaptureTask.OutputName, poll.CaptureTask.Compression)
		if err := r.ExecuteCapture(ctx, clientID, reg, poll.CaptureTask); err != nil {
			r.log("[CAPTURE] Capture failed: %v", err)
			_ = r.ReportProgress(ctx, contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StateFailed,
				ProgressPercent: -1,
				SpeedMBps:       -1,
				CurrentStep:     "Capture Failed",
				ErrorMessage:    err.Error(),
			})
			_ = r.UploadLogs(ctx, clientID)
			return err
		}
		r.log("[CAPTURE] Capture completed successfully.")
		_ = r.UploadLogs(ctx, clientID)
		return r.host.PowerAction(ctx, poll.CaptureTask.PostAction)
	}
	if r.mode == contract.AgentModeCapture {
		return errors.New("refusing deploy task while agent is booted in protected lan_mode=capture")
	}
	task := poll.Task
	r.log("[AGENT] Received task %s: image=%s engine=%s disk=%s firmware=%s layout=%s",
		task.TaskID, task.ImageName, task.Engine, task.TargetDisk, task.Firmware, task.LayoutMode)

	if err := r.ExecuteDeployment(ctx, clientID, reg, task, poll.ServerUnixTime, pollReceivedAt); err != nil {
		r.log("[AGENT] Deployment failed: %v", err)
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateFailed,
			ProgressPercent: -1,
			SpeedMBps:       -1,
			CurrentStep:     "Failed",
			ErrorMessage:    err.Error(),
		})
		_ = r.UploadLogs(ctx, clientID)
		return err
	}

	r.log("[AGENT] Deployment completed successfully.")
	_ = r.UploadLogs(ctx, clientID)
	return r.host.PowerAction(ctx, task.PostAction)
}

// RunLoop executes the persistent agent lifecycle used by the initramfs client binary.
// On deployment failure it reports StateFailed and remains in the polling loop waiting for the
// administrator to click Approve (retry) without re-registering or exiting (which would reset
// the client row back to pending). It only re-registers if the server returns 404 Not Found.
func (r *AgentRunner) RunLoop(ctx context.Context) error {
	reg, err := r.ProbeHardware()
	if err != nil {
		return err
	}
	shortCode := contract.ShortPairingCode(reg.IP, reg.MAC)
	if r.console != nil {
		r.console.PrintBanner(shortCode, r.serverURL, string(reg.Firmware), reg.MAC, reg.IP, string(reg.Mode), len(reg.Disks))
	} else {
		r.log("[AGENT] Pairing Code: %s | Server: %s | Firmware: %s | MAC: %s | IP: %s | Disks: %d",
			shortCode, r.serverURL, reg.Firmware, reg.MAC, reg.IP, len(reg.Disks))
	}

	clientID, err := r.RegisterWithRetry(ctx, reg)
	if err != nil {
		return err
	}
	r.log("[AGENT] Registered with server as client ID: %s", clientID)

	for {
		poll, pollReceivedAt, err := r.pollForWork(ctx, clientID, true)
		if err != nil {
			if errors.Is(err, errClientNotRegistered) {
				r.log("[AGENT] Client %s not found on server (404), re-registering...", clientID)
				clientID, err = r.RegisterWithRetry(ctx, reg)
				if err != nil {
					return err
				}
				r.log("[AGENT] Re-registered with server as client ID: %s", clientID)
				continue
			}
			return err
		}
		if poll.PowerAction != "" {
			return r.host.PowerAction(ctx, poll.PowerAction)
		}
		if poll.CaptureTask != nil {
			r.log("[CAPTURE] Received capture task %s: output=%s compression=%s",
				poll.CaptureTask.TaskID, poll.CaptureTask.OutputName, poll.CaptureTask.Compression)
			if err := r.ExecuteCapture(ctx, clientID, reg, poll.CaptureTask); err != nil {
				r.log("[CAPTURE] Capture failed: %v (waiting in poll loop for operator retry)", err)
				_ = r.ReportProgress(ctx, contract.ProgressUpdate{
					ClientID:        clientID,
					State:           contract.StateFailed,
					ProgressPercent: -1,
					SpeedMBps:       -1,
					CurrentStep:     "Capture Failed",
					ErrorMessage:    err.Error(),
				})
				_ = r.UploadLogs(ctx, clientID)
				if err := sleepWithContext(ctx, r.pollInterval); err != nil {
					return err
				}
				continue
			}
			r.log("[CAPTURE] Capture completed successfully.")
			_ = r.UploadLogs(ctx, clientID)
			return r.host.PowerAction(ctx, poll.CaptureTask.PostAction)
		}
		if r.mode == contract.AgentModeCapture {
			r.log("[CAPTURE] Refusing unexpected deploy task in protected lan_mode=capture")
			if err := sleepWithContext(ctx, r.pollInterval); err != nil {
				return err
			}
			continue
		}
		task := poll.Task
		r.log("[AGENT] Received task %s: image=%s engine=%s disk=%s firmware=%s layout=%s",
			task.TaskID, task.ImageName, task.Engine, task.TargetDisk, task.Firmware, task.LayoutMode)

		if err := r.ExecuteDeployment(ctx, clientID, reg, task, poll.ServerUnixTime, pollReceivedAt); err != nil {
			r.log("[AGENT] Deployment failed: %v (waiting in poll loop for operator retry)", err)
			_ = r.ReportProgress(ctx, contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StateFailed,
				ProgressPercent: -1,
				SpeedMBps:       -1,
				CurrentStep:     "Failed",
				ErrorMessage:    err.Error(),
			})
			_ = r.UploadLogs(ctx, clientID)
			if err := sleepWithContext(ctx, r.pollInterval); err != nil {
				return err
			}
			continue
		}

		r.log("[AGENT] Deployment completed successfully.")
		_ = r.UploadLogs(ctx, clientID)
		return r.host.PowerAction(ctx, task.PostAction)
	}
}

// RegisterWithRetry posts hardware registration until accepted or ctx is cancelled.
func (r *AgentRunner) postJSON(ctx context.Context, endpoint string, body any) (*http.Response, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return r.http.Do(req)
}

func (r *AgentRunner) RegisterWithRetry(ctx context.Context, reg contract.ClientRegistration) (string, error) {
	endpoint := r.serverURL + contract.RouteClientsRegister

	for {
		resp, err := r.postJSON(ctx, endpoint, reg)
		if err != nil {
			r.log("[AGENT] Register failed (%v), retrying in %s...", err, r.retryInterval)
			if err := sleepWithContext(ctx, r.retryInterval); err != nil {
				return "", err
			}
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxControlResponseBytes))
		_ = resp.Body.Close()

		if resp.StatusCode >= 200 && resp.StatusCode < 300 && readErr == nil {
			var parsed struct {
				ID       string `json:"id"`
				ClientID string `json:"client_id"`
			}
			if err := json.Unmarshal(body, &parsed); err == nil {
				if parsed.ID != "" {
					return parsed.ID, nil
				}
				if parsed.ClientID != "" {
					return parsed.ClientID, nil
				}
			}
			r.log("[AGENT] Register response missing client ID: %s, retrying...", string(body))
		} else {
			r.log("[AGENT] Register HTTP %d: %s, retrying...", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		if err := sleepWithContext(ctx, r.retryInterval); err != nil {
			return "", err
		}
	}
}

// PollForTask polls the server until a deploy task is assigned or a terminal state is reached.
// It returns the monotonic timestamp at which ServerUnixTime was received so RTC sync can
// compensate for elapsed deployment duration.
func (r *AgentRunner) PollForTask(ctx context.Context, clientID string) (*contract.DeployTask, int64, time.Time, error) {
	poll, recvAt, err := r.pollForWork(ctx, clientID, false)
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	return poll.Task, poll.ServerUnixTime, recvAt, nil
}

func (r *AgentRunner) pollOnce(ctx context.Context, clientID string) (contract.PollResponse, int, string, error) {
	endpoint := fmt.Sprintf("%s%s/%s/poll", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(clientID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return contract.PollResponse{}, 0, "", err
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return contract.PollResponse{}, 0, "", err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxControlResponseBytes))
	_ = resp.Body.Close()
	snippet := strings.TrimSpace(string(body))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return contract.PollResponse{}, resp.StatusCode, snippet, &HTTPStatusError{
			URL:        endpoint,
			StatusCode: resp.StatusCode,
			Body:       snippet,
		}
	}
	if readErr != nil {
		return contract.PollResponse{}, resp.StatusCode, snippet, readErr
	}
	var poll contract.PollResponse
	if err := json.Unmarshal(body, &poll); err != nil {
		return contract.PollResponse{}, resp.StatusCode, snippet, fmt.Errorf("invalid poll JSON: %w", err)
	}
	return poll, resp.StatusCode, snippet, nil
}

func (r *AgentRunner) pollForWork(ctx context.Context, clientID string, waitOnFailed bool) (contract.PollResponse, time.Time, error) {
	var lastState contract.ClientState
	var lastQueuePos int

	for {
		poll, statusCode, bodySnippet, err := r.pollOnce(ctx, clientID)
		if err != nil {
			if statusCode == http.StatusNotFound && waitOnFailed {
				return contract.PollResponse{}, time.Time{}, errClientNotRegistered
			}
			if statusCode != 0 && (statusCode < 200 || statusCode >= 300) {
				r.log("[AGENT] Poll HTTP %d: %s, retrying...", statusCode, bodySnippet)
			} else {
				r.log("[AGENT] Poll error (%v), retrying in %s...", err, r.pollInterval)
			}
			if err := sleepWithContext(ctx, jitterDuration(r.pollInterval)); err != nil {
				return contract.PollResponse{}, time.Time{}, err
			}
			continue
		}

		if poll.State != lastState || poll.QueuePosition != lastQueuePos {
			r.log("[AGENT] State=%s QueuePosition=%d", poll.State, poll.QueuePosition)
			lastState = poll.State
			lastQueuePos = poll.QueuePosition
		}

		if poll.PowerAction != "" {
			r.log("[AGENT] Received remote power action: %s", poll.PowerAction)
			_ = r.UploadLogs(ctx, clientID)
			return poll, r.now(), nil
		}

		if poll.State == contract.StateRejected {
			return contract.PollResponse{}, time.Time{}, errors.New("client was rejected by operator")
		}
		if poll.State == contract.StatePostInstall {
			return contract.PollResponse{}, time.Time{}, errors.New("client is awaiting Windows post-install; boot from local disk to continue")
		}
		if poll.State == contract.StateCompleted {
			return contract.PollResponse{}, time.Time{}, fmt.Errorf("client already in terminal state: %s", poll.State)
		}
		if poll.State == contract.StateFailed && !waitOnFailed {
			return contract.PollResponse{}, time.Time{}, fmt.Errorf("client already in terminal state: %s", poll.State)
		}
		if poll.CaptureTask != nil || poll.Task != nil {
			return poll, r.now(), nil
		}
		if poll.ProbeRequest != nil {
			r.executeProbeRequest(ctx, clientID, poll.ProbeRequest)
			continue
		}

		if err := sleepWithContext(ctx, jitterDuration(r.pollInterval)); err != nil {
			return contract.PollResponse{}, time.Time{}, err
		}
	}
}

func (r *AgentRunner) ReportProgress(ctx context.Context, upd contract.ProgressUpdate) error {
	if r.console != nil {
		r.console.LogProgress(upd)
	}
	if upd.NIC == nil && !r.dryRun && r.bootNICName != "" {
		upd.NIC = deploy.ProbeNICStats(r.bootNICName)
	}
	endpoint := fmt.Sprintf("%s%s/%s/progress", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(upd.ClientID))
	resp, err := r.postJSON(ctx, endpoint, upd)
	if err != nil {
		r.log("[AGENT] Progress POST failed: %v", err)
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// UploadLogs posts the buffered client console log (<= 256 KiB) to
// POST /api/clients/{id}/logs so administrators can inspect it in the WebUI.
func (r *AgentRunner) UploadLogs(ctx context.Context, clientID string) error {
	if r.console == nil || strings.TrimSpace(clientID) == "" {
		return nil
	}
	snapshot := r.console.Snapshot()
	if strings.TrimSpace(snapshot) == "" {
		return nil
	}
	uploadCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	endpoint := fmt.Sprintf("%s%s/%s/logs", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(clientID))
	req, err := http.NewRequestWithContext(uploadCtx, http.MethodPost, endpoint, strings.NewReader(snapshot))
	if err != nil {
		r.log("[AGENT] WARN: upload client logs request failed: %v", err)
		return err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set(contract.HeaderClientLogSource, contract.ClientLogSourcePXE)
	resp, err := r.http.Do(req)
	if err != nil {
		r.log("[AGENT] WARN: upload client logs failed: %v", err)
		return err
	}
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(bodyBytes))
		if snippet != "" {
			r.log("[AGENT] WARN: upload client logs HTTP %d: %s", resp.StatusCode, snippet)
		} else {
			r.log("[AGENT] WARN: upload client logs HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("upload client logs HTTP %d", resp.StatusCode)
	}
	return nil
}

func selectTargetDisk(reg contract.ClientRegistration, requestedPath string) (contract.DiskInfo, error) {
	if requestedPath != "" {
		for _, d := range reg.Disks {
			if d.Path == requestedPath {
				return d, nil // PlanDiskPartitions enforces removable/USB unlock policy
			}
		}
		return contract.DiskInfo{}, fmt.Errorf("requested target disk %s not found on client", requestedPath)
	}
	internal := deploy.SelectInternalDisks(reg.Disks)
	if len(internal) == 0 {
		return contract.DiskInfo{}, errors.New("no internal non-removable disks detected on client")
	}
	return internal[0], nil
}

const transferSpeedLogInterval = 5 * time.Second

type countingReader struct {
	r       io.Reader
	bytes   int64
	started time.Time
	now     func() time.Time

	sampleMu   sync.Mutex
	lastBytes  int64
	lastSample time.Time
	lastInst   float64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		atomic.AddInt64(&c.bytes, int64(n))
	}
	return n, err
}

// Sample returns total bytes read, instantaneous per-client speed (MB/s over the recent
// sample window), and cumulative average speed (MB/s since start). Read() remains lock-free.
func (c *countingReader) Sample() (written int64, instantMBps float64, avgMBps float64) {
	now := c.now()
	written = atomic.LoadInt64(&c.bytes)
	if elapsed := now.Sub(c.started).Seconds(); elapsed > 0 {
		avgMBps = (float64(written) / (1024 * 1024)) / elapsed
	}

	c.sampleMu.Lock()
	defer c.sampleMu.Unlock()
	if c.lastSample.IsZero() {
		c.lastSample = c.started
	}
	if dt := now.Sub(c.lastSample).Seconds(); dt >= 0.5 {
		delta := written - c.lastBytes
		if delta < 0 {
			delta = 0
		}
		c.lastInst = (float64(delta) / (1024 * 1024)) / dt
		c.lastBytes = written
		c.lastSample = now
	} else if c.lastInst == 0 {
		c.lastInst = avgMBps
	}
	return written, c.lastInst, avgMBps
}

func (c *countingReader) MBps() float64 {
	_, inst, avg := c.Sample()
	if inst > 0 {
		return inst
	}
	return avg
}

func formatTransferBytes(b int64) string {
	const (
		mib = 1024 * 1024
		gib = 1024 * mib
	)
	if b >= gib {
		return fmt.Sprintf("%.2f GB", float64(b)/float64(gib))
	}
	return fmt.Sprintf("%.1f MB", float64(b)/float64(mib))
}

// ExecuteDeployment runs the unified deployment pipeline through HostAdapter and ArtifactTransport.
func (r *AgentRunner) ExecuteDeployment(
	ctx context.Context,
	clientID string,
	reg contract.ClientRegistration,
	task *contract.DeployTask,
	serverUnixTime int64,
	pollReceivedAt time.Time,
) error {
	ctx, cancelTask := context.WithCancel(ctx)
	defer cancelTask()
	stopHeartbeat := r.startDeployHeartbeat(ctx, clientID, cancelTask)
	defer stopHeartbeat()

	deployStart := r.now()

	fw := task.Firmware
	if fw == "" {
		fw = reg.Firmware
	}

	targetDisk, err := selectTargetDisk(reg, task.TargetDisk)
	if err != nil {
		return err
	}

	_ = r.ReportProgress(ctx, contract.ProgressUpdate{
		ClientID:        clientID,
		State:           contract.StateDeploying,
		ProgressPercent: 2,
		CurrentStep:     "Planning disk partitions",
	})

	plan, err := deploy.PlanDiskPartitions(deploy.PartitionPlanRequest{
		Disk:               targetDisk,
		Firmware:           fw,
		LayoutMode:         task.LayoutMode,
		CSizeGB:            task.CSizeGB,
		CustomPartitions:   task.CustomPartitions,
		AllowScaleDown:     task.AllowScaleDown,
		AllowRemovableDisk: task.AllowRemovableDisk,
		ImageSizeBytes:     task.ImageSizeBytes,
	})
	if err != nil {
		return fmt.Errorf("plan partitions: %w", err)
	}

	var binaryPath string
	if task.PluginURL != "" {
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateDeploying,
			ProgressPercent: 5,
			CurrentStep:     "Downloading imaging engine plugin",
		})
		binName := filepath.Base(task.PluginURL)
		if binName == "" || binName == "." || binName == "/" {
			binName = "imagel"
		}
		binaryPath = filepath.Join(r.workDir, "bin", binName)
		if err := r.transport.DownloadFile(ctx, r.resolveURL(task.PluginURL), binaryPath, 0o755, nil); err != nil {
			return fmt.Errorf("download plugin %s: %w", task.PluginURL, err)
		}
		r.prepareImagel32Runtime(ctx, task.PluginURL, binaryPath)
	}

	restorePlan, err := deploy.PlanRestore(task, plan, reg.Disks, binaryPath)
	if err != nil {
		return err
	}

	nicLink := "unknown"
	if reg.NIC != nil && reg.NIC.SpeedMbps > 0 {
		if reg.NIC.Name != "" {
			nicLink = fmt.Sprintf("%s %d Mbps", reg.NIC.Name, reg.NIC.SpeedMbps)
		} else {
			nicLink = fmt.Sprintf("%d Mbps", reg.NIC.SpeedMbps)
		}
	}
	r.log("[AGENT] Deploy start: transport=%s | nic_link=%s | disk=%s | firmware=%s",
		restorePlan.Transport, nicLink, targetDisk.Path, fw)

	var partDur time.Duration
	partitioned := false
	ensurePartitioned := func() error {
		if partitioned {
			return nil
		}
		partStart := r.now()
		if err := deploy.ExecutePlan(ctx, r.host, plan, r.log); err != nil {
			return fmt.Errorf("execute partition plan: %w", err)
		}
		partDur = r.now().Sub(partStart)
		partitioned = true
		return nil
	}

	nicName := ""
	if reg.NIC != nil {
		nicName = strings.TrimSpace(reg.NIC.Name)
	}
	restoreStart := r.now()
	if err := r.runRestoreStage(ctx, clientID, task, plan, restorePlan, nicName, ensurePartitioned); err != nil {
		return err
	}
	restoreDur := r.now().Sub(restoreStart) - partDur
	if restoreDur < 0 {
		restoreDur = 0
	}

	postDeployStart := r.now()
	postInstallPending, err := r.runPostDeploy(ctx, clientID, task, plan, serverUnixTime, pollReceivedAt)
	if err != nil {
		return err
	}
	postDeployDur := r.now().Sub(postDeployStart)
	totalDur := r.now().Sub(deployStart)
	r.log("[AGENT] Deploy timings: partition=%s | restore=%s | postdeploy=%s | total=%s",
		partDur.Round(100*time.Millisecond),
		restoreDur.Round(100*time.Millisecond),
		postDeployDur.Round(100*time.Millisecond),
		totalDur.Round(100*time.Millisecond),
	)

	if postInstallPending {
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StatePostInstall,
			ProgressPercent: 99,
			CurrentStep:     "Waiting for Windows Post-Install drivers & scripts",
		})
		return nil
	}

	_ = r.ReportProgress(ctx, contract.ProgressUpdate{
		ClientID:        clientID,
		State:           contract.StateCompleted,
		ProgressPercent: 100,
		CurrentStep:     "Deployment completed",
	})
	return nil
}

const stagingRAMHeadroomBytes uint64 = 512 * 1024 * 1024

func effectiveStagingFreeBytes(statfsFree, memAvail uint64) uint64 {
	if memAvail == 0 {
		return statfsFree
	}
	var safeMem uint64
	if memAvail > stagingRAMHeadroomBytes {
		safeMem = memAvail - stagingRAMHeadroomBytes
	}
	if safeMem < statfsFree {
		return safeMem
	}
	return statfsFree
}

func (r *AgentRunner) prepareStagingPath(
	ctx context.Context,
	imgName string,
	imageSizeBytes int64,
	plan *deploy.PartitionPlan,
) (string, func(), error) {
	freeSpace := r.host.FreeBytesAt(filepath.Join(r.workDir, "images"))
	var memTotal uint64
	if _, isOS := r.host.(*LiveHost); isOS {
		var memAvail uint64
		memTotal, memAvail = linuxMemInfoBytes()
		freeSpace = effectiveStagingFreeBytes(freeSpace, memAvail)
	}
	staging, err := deploy.PlanStagingTarget(r.workDir, freeSpace, imageSizeBytes, imgName, plan.StagingPartPath)
	if err != nil {
		return "", func() {}, err
	}

	var cleanupStack []func()
	var releaseOnce sync.Once
	runCleanup := func() {
		releaseOnce.Do(func() {
			for i := len(cleanupStack) - 1; i >= 0; i-- {
				cleanupStack[i]()
			}
		})
	}

	if staging.UseDataPartition {
		r.log("[AGENT] Mounting NTFS staging partition %s at %s", plan.StagingPartPath, staging.DataMountPoint)
		unmountData, err := r.host.MountNTFS(ctx, plan.StagingPartPath, staging.DataMountPoint)
		if err != nil {
			return "", func() {}, fmt.Errorf("low RAM (%d MB free) and failed to mount D: %s for staging: %w",
				freeSpace/(1024*1024), plan.StagingPartPath, err)
		}
		r.log("[AGENT] Mounted NTFS staging partition %s", plan.StagingPartPath)
		if unmountData != nil {
			cleanupStack = append(cleanupStack, unmountData)
		}
		stageDir := staging.StageDir
		cleanupStack = append(cleanupStack, func() { _ = os.RemoveAll(stageDir) })
		if restoreDirty := tuneCaptureDirtyWriteback(memTotal); restoreDirty != nil {
			cleanupStack = append(cleanupStack, restoreDirty)
		}
		r.log("[AGENT] Low RAM detected; staging %s temporarily on D: (%s)", imgName, plan.StagingPartPath)
	}

	localImagePath := staging.ImagePath
	cleanupStack = append(cleanupStack, func() { _ = os.RemoveAll(localImagePath) })
	return localImagePath, runCleanup, nil
}

func (r *AgentRunner) acquireImage(
	ctx context.Context,
	clientID string,
	task *contract.DeployTask,
	plan *deploy.PartitionPlan,
	rp *deploy.RestorePlan,
) (string, func(), error) {
	var releaseOnce sync.Once
	wrapOnce := func(fn func()) func() {
		return func() {
			releaseOnce.Do(fn)
		}
	}

	switch rp.Transport {
	case deploy.RestoreTransportMulticastFile:
		localImagePath, runCleanup, err := r.prepareStagingPath(ctx, rp.ImageFileName, task.ImageSizeBytes, plan)
		if err != nil {
			return "", func() {}, err
		}
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateDeploying,
			ProgressPercent: 8,
			CurrentStep:     fmt.Sprintf("Waiting for Multicast wave (%s)", rp.ImageFileName),
		})
		if err := r.receiveMulticastFile(ctx, clientID, rp, localImagePath, task.ImageSizeBytes); err != nil {
			runCleanup()
			return "", func() {}, fmt.Errorf("receive multicast image: %w", err)
		}
		return localImagePath, runCleanup, nil

	case deploy.RestoreTransportSMB:
		smbMount := filepath.Join(r.workDir, "mnt-smb")
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateDeploying,
			ProgressPercent: 10,
			CurrentStep:     fmt.Sprintf("Mounting SMB share %s", task.SMBShareURL),
		})
		r.log("[AGENT] Mounting SMB share %s at %s", task.SMBShareURL, smbMount)
		unmount, err := r.host.MountSMB(ctx, task.SMBShareURL, task.SMBUsername, task.SMBPassword, smbMount)
		if err != nil {
			return "", func() {}, err
		}
		r.log("[AGENT] Mounted SMB share %s", task.SMBShareURL)
		return filepath.Join(smbMount, rp.ImageFileName), wrapOnce(func() {
			if unmount != nil {
				unmount()
			}
		}), nil

	default:
		localImagePath, runCleanup, err := r.prepareStagingPath(ctx, rp.ImageFileName, task.ImageSizeBytes, plan)
		if err != nil {
			return "", func() {}, err
		}

		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateDeploying,
			ProgressPercent: 8,
			CurrentStep:     fmt.Sprintf("Downloading image %s", rp.ImageFileName),
		})

		dlStart := r.now()
		lastReport := dlStart
		lastLog := dlStart
		var prevReportBytes int64
		var finalWritten int64
		if err := r.transport.DownloadFile(ctx, r.resolveURL(task.ImageURL), localImagePath, 0o644, func(written, total int64, mbps float64) {
			finalWritten = written
			now := r.now()
			dt := now.Sub(lastReport).Seconds()
			if dt < 1.0 {
				return
			}
			instMBps := mbps
			if delta := written - prevReportBytes; delta >= 0 && dt > 0 {
				instMBps = (float64(delta) / (1024 * 1024)) / dt
			}
			prevReportBytes = written
			lastReport = now
			var pct float64 = 10
			if total > 0 {
				pct = 8 + (float64(written)/float64(total))*22.0
			}
			_ = r.ReportProgress(ctx, contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StateDeploying,
				ProgressPercent: pct,
				SpeedMBps:       instMBps,
				CurrentStep:     fmt.Sprintf("Downloading %s", rp.ImageFileName),
			})
			if now.Sub(lastLog) >= transferSpeedLogInterval {
				lastLog = now
				if total > 0 {
					dlPct := (float64(written) / float64(total)) * 100.0
					r.log("[DEPLOY] Downloading %s: %.1f%% (%s / %s) | net %.1f MB/s (avg %.1f MB/s)",
						rp.ImageFileName, dlPct, formatTransferBytes(written), formatTransferBytes(total), instMBps, mbps)
				} else {
					r.log("[DEPLOY] Downloading %s: %s | net %.1f MB/s (avg %.1f MB/s)",
						rp.ImageFileName, formatTransferBytes(written), instMBps, mbps)
				}
			}
		}); err != nil {
			runCleanup()
			return "", func() {}, fmt.Errorf("download image: %w", err)
		}
		if elapsed := r.now().Sub(dlStart); finalWritten > 0 && elapsed > 0 {
			avgMBps := (float64(finalWritten) / (1024 * 1024)) / elapsed.Seconds()
			r.log("[DEPLOY] Download complete (%s): %s in %s (avg net %.1f MB/s)",
				rp.ImageFileName, formatTransferBytes(finalWritten), elapsed.Round(time.Second), avgMBps)
		}

		return localImagePath, runCleanup, nil
	}
}

func (r *AgentRunner) receiveMulticastFile(
	ctx context.Context,
	clientID string,
	rp *deploy.RestorePlan,
	destPath string,
	totalBytes int64,
) error {
	if rp.Multicast == nil {
		return errors.New("multicast configuration is missing")
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	mcStart := r.now()
	lastReport := mcStart
	lastLog := mcStart
	var prevReportBytes int64
	var finalWritten int64
	err := r.transport.ReceiveMulticastFile(ctx, clientID, rp.Multicast, destPath, func(written, total int64, mbps float64) {
		finalWritten = written
		now := r.now()
		dt := now.Sub(lastReport).Seconds()
		if dt < 1.0 {
			return
		}
		instMBps := mbps
		if delta := written - prevReportBytes; delta >= 0 && dt > 0 {
			instMBps = (float64(delta) / (1024 * 1024)) / dt
		}
		prevReportBytes = written
		lastReport = now
		expected := total
		if expected <= 0 {
			expected = totalBytes
		}
		var pct float64 = 10
		if expected > 0 {
			ratio := float64(written) / float64(expected)
			if ratio > 1 {
				ratio = 1
			}
			pct = 8 + ratio*22.0
		}
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateDeploying,
			ProgressPercent: pct,
			SpeedMBps:       instMBps,
			CurrentStep:     fmt.Sprintf("Receiving Multicast %s", rp.ImageFileName),
		})
		if now.Sub(lastLog) >= transferSpeedLogInterval {
			lastLog = now
			if expected > 0 {
				mcPct := (float64(written) / float64(expected)) * 100.0
				if mcPct > 100 {
					mcPct = 100
				}
				r.log("[DEPLOY] Multicast %s: %.1f%% (%s / %s) | net %.1f MB/s (avg %.1f MB/s)",
					rp.ImageFileName, mcPct, formatTransferBytes(written), formatTransferBytes(expected), instMBps, mbps)
			} else {
				r.log("[DEPLOY] Multicast %s: %s | net %.1f MB/s (avg %.1f MB/s)",
					rp.ImageFileName, formatTransferBytes(written), instMBps, mbps)
			}
		}
	})
	if err == nil {
		if elapsed := r.now().Sub(mcStart); finalWritten > 0 && elapsed > 0 {
			avgMBps := (float64(finalWritten) / (1024 * 1024)) / elapsed.Seconds()
			r.log("[DEPLOY] Multicast receive complete (%s): %s in %s (avg net %.1f MB/s)",
				rp.ImageFileName, formatTransferBytes(finalWritten), elapsed.Round(time.Second), avgMBps)
		}
	}
	if err != nil {
		_ = os.Remove(destPath)
		return err
	}
	return nil
}

func (r *AgentRunner) fetchBCDTemplate(ctx context.Context, rawURL string) ([]byte, bool, error) {
	data, err := r.transport.FetchBytes(ctx, rawURL)
	if err != nil {
		var httpErr *HTTPStatusError
		if r.dryRun && errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
			r.log("[DRY-RUN][WARN] BCD template missing (HTTP 404 at %s); skipping BCD verification", rawURL)
			return nil, true, nil
		}
		return nil, false, err
	}
	return data, false, nil
}

func writeDryRunPEStub(destPath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	pe := make([]byte, 0x48)
	pe[0], pe[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(pe[0x3C:0x40], 0x40)
	copy(pe[0x40:0x44], []byte{'P', 'E', 0, 0})
	return os.WriteFile(destPath, pe, 0o755)
}

func (r *AgentRunner) fetchWindowsRunnerMeta(ctx context.Context, baseURL string) (*contract.RunnerArtifactMeta, error) {
	metaURL := strings.TrimRight(strings.TrimSpace(baseURL), "/") + contract.RouteWinRunnerMeta
	body, err := r.transport.FetchBytes(ctx, metaURL)
	if err != nil {
		return nil, err
	}
	var meta contract.RunnerArtifactMeta
	if err := json.Unmarshal(body, &meta); err != nil {
		return nil, fmt.Errorf("decode windows runner meta: %w", err)
	}
	return &meta, nil
}

func (r *AgentRunner) probeAndSelectTBIPartition(ctx context.Context, clientID, engineBin, imagePath string) (string, error) {
	bin := strings.TrimSpace(engineBin)
	if bin == "" {
		bin = "imagel"
	}
	restoreEnv := applyImagelEnvWithLibDir(r.imagel32LibDir)
	defer restoreEnv()

	out, err := r.host.Run(ctx, deploy.CommandSpec{
		Name: bin,
		Args: []string{"--L", "--ALL", fmt.Sprintf("--F:%s", imagePath)},
	})
	if err != nil {
		r.log("[DEPLOY] WARN: imagel --L --ALL failed (%v); continuing with default restore", err)
		return "", nil
	}
	parts := deploy.ParseTeraByteImagePartitions(string(out))
	if len(parts) <= 1 {
		r.log("[DEPLOY] TBI archive has %d partition(s); proceeding without prompt", len(parts))
		return "", nil
	}
	r.log("[DEPLOY] TBI archive has %d partitions; sending list to server for operator selection", len(parts))
	endpoint := fmt.Sprintf("%s%s/%s/tbi-partitions", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(clientID))
	resp, err := r.postJSON(ctx, endpoint, map[string]interface{}{"partitions": parts})
	if err != nil {
		return "", fmt.Errorf("report TBI partitions: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("report TBI partitions: HTTP %d", resp.StatusCode)
	}
	_ = r.ReportProgress(ctx, contract.ProgressUpdate{
		ClientID:        clientID,
		State:           contract.StateDeploying,
		ProgressPercent: 25,
		CurrentStep:     fmt.Sprintf("Chờ chọn phân vùng .tbi (%d phân vùng)...", len(parts)),
	})

	for {
		poll, _, _, perr := r.pollOnce(ctx, clientID)
		if perr != nil {
			r.log("[DEPLOY] WARN: poll while waiting for TBI selection failed: %v", perr)
		} else {
			if poll.PowerAction != "" {
				_ = r.UploadLogs(ctx, clientID)
				_ = r.host.PowerAction(ctx, poll.PowerAction)
				return "", fmt.Errorf("power action %s requested while waiting for TBI selection", poll.PowerAction)
			}
			if sel := strings.TrimSpace(poll.TBISelectedPartID); sel != "" {
				r.log("[DEPLOY] Operator selected TBI partition: %s", sel)
				return sel, nil
			}
			if poll.State == contract.StateRejected || poll.State == contract.StateFailed {
				return "", fmt.Errorf("deployment cancelled (%s) while waiting for TBI selection", poll.State)
			}
		}
		if err := sleepWithContext(ctx, jitterDuration(r.pollInterval)); err != nil {
			return "", err
		}
	}
}

func (r *AgentRunner) resolveOnDiskUEFIGUIDs(ctx context.Context, plan *deploy.PartitionPlan) (diskGUID, winPartGUID, espPartGUID string) {
	diskGUID, winPartGUID, espPartGUID = plan.DiskGUID, plan.WindowsPartGUID, plan.ESPPartGUID
	if r.dryRun || strings.TrimSpace(plan.DiskPath) == "" {
		return diskGUID, winPartGUID, espPartGUID
	}

	wantWin := plan.WindowsPartIndex > 0
	wantESP := plan.ESPPartPath != ""
	if !wantWin && !wantESP {
		return diskGUID, winPartGUID, espPartGUID
	}

	readPart := func(partIdx int, includeDisk bool) (string, string) {
		args := make([]string, 0, 4)
		if includeDisk {
			args = append(args, "-p")
		}
		args = append(args, "-i", fmt.Sprintf("%d", partIdx), plan.DiskPath)
		out, err := r.host.Run(ctx, deploy.CommandSpec{Name: "sgdisk", Args: args})
		if err != nil {
			r.log("[POST] WARN: failed to re-read GPT GUIDs via sgdisk for %s part %d: %v", plan.DiskPath, partIdx, err)
			return "", ""
		}
		return deploy.ParseSgdiskGUIDs(string(out))
	}

	diskRead := false
	if wantWin {
		actualDisk, actualWin := readPart(plan.WindowsPartIndex, true)
		diskRead = true
		if actualDisk != "" && !strings.EqualFold(actualDisk, diskGUID) {
			r.log("[POST] Disk GUID changed after restore: %s -> %s (using on-disk value)", diskGUID, actualDisk)
			diskGUID = actualDisk
		}
		if actualWin != "" && !strings.EqualFold(actualWin, winPartGUID) {
			r.log("[POST] Windows partition %d GUID changed after restore: %s -> %s (using on-disk value)", plan.WindowsPartIndex, winPartGUID, actualWin)
			winPartGUID = actualWin
		}
	}
	if wantESP {
		if wantWin && plan.WindowsPartIndex == 1 {
			espPartGUID = winPartGUID
		} else {
			actualDisk, actualESP := readPart(1, !diskRead)
			if !diskRead && actualDisk != "" && !strings.EqualFold(actualDisk, diskGUID) {
				r.log("[POST] Disk GUID changed after restore: %s -> %s (using on-disk value)", diskGUID, actualDisk)
				diskGUID = actualDisk
			}
			if actualESP != "" && !strings.EqualFold(actualESP, espPartGUID) {
				r.log("[POST] ESP partition 1 GUID changed after restore: %s -> %s (using on-disk value)", espPartGUID, actualESP)
				espPartGUID = actualESP
			}
		}
	}
	return diskGUID, winPartGUID, espPartGUID
}

func stripTeraByteSourcePartArg(spec deploy.CommandSpec) (deploy.CommandSpec, bool) {
	if !strings.Contains(strings.ToLower(filepath.Base(spec.Name)), "imagel") {
		return spec, false
	}
	filtered := make([]string, 0, len(spec.Args))
	removed := false
	for _, arg := range spec.Args {
		lower := strings.ToLower(arg)
		if strings.HasPrefix(lower, "--sp:") || strings.HasPrefix(lower, "-sp:") {
			removed = true
			continue
		}
		filtered = append(filtered, arg)
	}
	if !removed {
		return spec, false
	}
	spec.Args = filtered
	return spec, true
}

// jitterDuration applies ±25% equal jitter to d to break synchronized polling storms.
func jitterDuration(d time.Duration) time.Duration {
	return clientutil.JitterDuration(d)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	return clientutil.SleepWithContext(ctx, d)
}
