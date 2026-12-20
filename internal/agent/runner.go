package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

// RunnerConfig configures an AgentRunner.
type RunnerConfig struct {
	ServerURL     string
	WorkDir       string
	Mode          contract.AgentMode
	MockFirmware  string
	DryRun        bool
	PollInterval      time.Duration
	RetryInterval     time.Duration
	HeartbeatInterval time.Duration
	HTTPClient    *http.Client
	Now           func() time.Time
	Logf          func(string, ...interface{})
	Console       *ConsoleLogger
}

// AgentRunner orchestrates registration, polling, disk partitioning, image restore,
// BCD patching, bootloader installation, offline hostname & Post-Install staging,
// RTC sync, and post-deploy power actions through a single shared implementation
// above the narrow HostAdapter and ArtifactTransport seams.
type AgentRunner struct {
	serverURL     string
	serverHost    string
	workDir       string
	mode          contract.AgentMode
	mockFirmware  string
	dryRun        bool
	pollInterval      time.Duration
	retryInterval     time.Duration
	heartbeatInterval time.Duration
	http          *http.Client
	host          HostAdapter
	transport     ArtifactTransport
	now           func() time.Time
	logf          func(string, ...interface{})
	console       *ConsoleLogger
	bootNICName   string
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
		serverURL:     serverURL,
		serverHost:    parsedURL.Hostname(),
		workDir:       workDir,
		mode:          cfg.Mode,
		mockFirmware:  strings.ToLower(strings.TrimSpace(cfg.MockFirmware)),
		dryRun:        cfg.DryRun,
		pollInterval:      pollInterval,
		retryInterval:     retryInterval,
		heartbeatInterval: heartbeatInterval,
		http:          httpClient,
		host:          host,
		transport:     transport,
		now:           nowFn,
		logf:          logf,
		console:       cfg.Console,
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
func (r *AgentRunner) RegisterWithRetry(ctx context.Context, reg contract.ClientRegistration) (string, error) {
	endpoint := r.serverURL + contract.RouteClientsRegister
	payload, err := json.Marshal(reg)
	if err != nil {
		return "", fmt.Errorf("marshal registration: %w", err)
	}

	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := r.http.Do(req)
		if err != nil {
			r.log("[AGENT] Register failed (%v), retrying in %s...", err, r.retryInterval)
			if err := sleepWithContext(ctx, r.retryInterval); err != nil {
				return "", err
			}
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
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

func (r *AgentRunner) pollForWork(ctx context.Context, clientID string, waitOnFailed bool) (contract.PollResponse, time.Time, error) {
	endpoint := fmt.Sprintf("%s%s/%s/poll", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(clientID))
	var lastState contract.ClientState
	var lastQueuePos int

	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return contract.PollResponse{}, time.Time{}, err
		}
		resp, err := r.http.Do(req)
		if err != nil {
			r.log("[AGENT] Poll error (%v), retrying in %s...", err, r.pollInterval)
			if err := sleepWithContext(ctx, r.pollInterval); err != nil {
				return contract.PollResponse{}, time.Time{}, err
			}
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound && waitOnFailed {
			return contract.PollResponse{}, time.Time{}, errClientNotRegistered
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 || readErr != nil {
			r.log("[AGENT] Poll HTTP %d: %s, retrying...", resp.StatusCode, strings.TrimSpace(string(body)))
			if err := sleepWithContext(ctx, r.pollInterval); err != nil {
				return contract.PollResponse{}, time.Time{}, err
			}
			continue
		}

		var poll contract.PollResponse
		if err := json.Unmarshal(body, &poll); err != nil {
			r.log("[AGENT] Invalid poll JSON (%v), retrying...", err)
			if err := sleepWithContext(ctx, r.pollInterval); err != nil {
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

		if err := sleepWithContext(ctx, r.pollInterval); err != nil {
			return contract.PollResponse{}, time.Time{}, err
		}
	}
}

const defaultDeployHeartbeatInterval = 10 * time.Second

// startDeployHeartbeat sends lightweight periodic keepalive POSTs to /progress while an active
// deploy or capture is running, preventing false stale-disconnect detection during silent stages
// such as disk sync, ntfsfix, or wimlib finalization.
func (r *AgentRunner) startDeployHeartbeat(ctx context.Context, clientID string) func() {
	if strings.TrimSpace(clientID) == "" {
		return func() {}
	}
	interval := r.heartbeatInterval
	if interval <= 0 {
		interval = defaultDeployHeartbeatInterval
	}
	hbCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				r.sendDeployHeartbeat(hbCtx, clientID)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (r *AgentRunner) sendDeployHeartbeat(ctx context.Context, clientID string) {
	hbCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	upd := contract.ProgressUpdate{
		ClientID:        clientID,
		ProgressPercent: -1,
		SpeedMBps:       -1,
	}
	endpoint := fmt.Sprintf("%s%s/%s/progress", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(clientID))
	payload, err := json.Marshal(upd)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(hbCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.http.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}

// ReportProgress sends a progress update to the server and mirrors a throttled
// [PROGRESS] line onto the client console.
func (r *AgentRunner) ReportProgress(ctx context.Context, upd contract.ProgressUpdate) error {
	if r.console != nil {
		r.console.LogProgress(upd)
	}
	if upd.NIC == nil && !r.dryRun && r.bootNICName != "" {
		upd.NIC = deploy.ProbeNICStats(r.bootNICName)
	}
	endpoint := fmt.Sprintf("%s%s/%s/progress", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(upd.ClientID))
	payload, err := json.Marshal(upd)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.http.Do(req)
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
		return err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := r.http.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("upload client logs HTTP %d", resp.StatusCode)
	}
	return nil
}

func (r *AgentRunner) executeProbeRequest(ctx context.Context, clientID string, dir *contract.NetworkProbeDirective) {
	if dir == nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(dir.Type)) {
	case "http":
		probeRes := r.runHTTPProbe(ctx, dir)
		endpoint := fmt.Sprintf("%s%s/%s/netprobe", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(clientID))
		payload, err := json.Marshal(probeRes)
		if err != nil {
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := r.http.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	case "multicast":
		var res contract.MulticastProbeClientResult
		res.ProbeID = dir.ProbeID
		res.ClientID = clientID
		if dir.Multicast == nil {
			res.Error = "thiếu cấu hình phiên kiểm tra Multicast"
		} else {
			probeCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			stats, err := r.transport.ReceiveMulticastProbe(probeCtx, clientID, dir.Multicast)
			cancel()
			res.PacketsReceived = stats.DataPacketsReceived
			res.NackChunks = stats.NackChunks
			res.ThroughputMbps = stats.ThroughputMbps
			res.RTTMs = stats.RTTMs
			if stats.DataPacketsReceived > 0 {
				res.PacketsSent = stats.DataPacketsReceived
				loss := (float64(stats.NackChunks) * 100.0) / float64(stats.DataPacketsReceived)
				if loss > 100 {
					loss = 100
				}
				res.LossPercent = loss
			}
			if err != nil {
				res.Error = err.Error()
			}
		}
		endpoint := fmt.Sprintf("%s%s/%s/multicast-probe", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(clientID))
		payload, err := json.Marshal(res)
		if err != nil {
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := r.http.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	}
}

func (r *AgentRunner) runHTTPProbe(ctx context.Context, dir *contract.NetworkProbeDirective) contract.ClientNetworkProbe {
	probeURL := r.resolveURL(dir.URL)
	if probeURL == "" {
		probeURL = r.serverURL + contract.RouteNetProbe
	}
	bytesToFetch := dir.Bytes
	if bytesToFetch <= 0 {
		bytesToFetch = 2 * 1024 * 1024
	}
	out := contract.ClientNetworkProbe{
		MeasuredAt: r.now(),
		ProbeBytes: bytesToFetch,
	}

	var rttSum float64
	var rttCount int
	pingURL := probeURL + "?bytes=0"
	for i := 0; i < 3; i++ {
		t0 := time.Now()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, pingURL, nil)
		if err != nil {
			break
		}
		resp, err := r.http.Do(req)
		if err != nil {
			out.Error = err.Error()
			return out
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			rttSum += float64(time.Since(t0).Microseconds()) / 1000.0
			rttCount++
		}
	}
	if rttCount > 0 {
		out.RTTMs = rttSum / float64(rttCount)
	}

	burstURL := fmt.Sprintf("%s?bytes=%d", probeURL, bytesToFetch)
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, burstURL, nil)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	resp, err := r.http.Do(req)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		out.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return out
	}
	n, copyErr := io.Copy(io.Discard, resp.Body)
	if copyErr != nil {
		out.Error = copyErr.Error()
		return out
	}
	elapsed := time.Since(start).Seconds()
	out.ProbeBytes = n
	if elapsed > 0 && n > 0 {
		out.ThroughputMbps = (float64(n) * 8.0) / (elapsed * 1000000.0)
	}
	return out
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

type countingReader struct {
	r       io.Reader
	bytes   int64
	started time.Time
	now     func() time.Time
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		atomic.AddInt64(&c.bytes, int64(n))
	}
	return n, err
}

func (c *countingReader) MBps() float64 {
	elapsed := c.now().Sub(c.started).Seconds()
	if elapsed <= 0 {
		return 0
	}
	return (float64(atomic.LoadInt64(&c.bytes)) / (1024 * 1024)) / elapsed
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
	stopHeartbeat := r.startDeployHeartbeat(ctx, clientID)
	defer stopHeartbeat()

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
	}

	restorePlan, err := deploy.PlanRestore(task, plan, reg.Disks, binaryPath)
	if err != nil {
		return err
	}

	partitioned := false
	ensurePartitioned := func() error {
		if partitioned {
			return nil
		}
		if err := deploy.ExecutePlan(ctx, r.host, plan, r.log); err != nil {
			return fmt.Errorf("execute partition plan: %w", err)
		}
		partitioned = true
		return nil
	}

	if err := r.runRestoreStage(ctx, clientID, task, plan, restorePlan, ensurePartitioned); err != nil {
		return err
	}

	postInstallPending, err := r.runPostDeploy(ctx, clientID, task, plan, serverUnixTime, pollReceivedAt)
	if err != nil {
		return err
	}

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

func (r *AgentRunner) runRestoreStage(
	ctx context.Context,
	clientID string,
	task *contract.DeployTask,
	plan *deploy.PartitionPlan,
	rp *deploy.RestorePlan,
	ensurePartitioned func() error,
) error {
	switch rp.Transport {
	case deploy.RestoreTransportMulticastStream:
		if rp.Multicast == nil {
			return errors.New("multicast configuration is missing")
		}
		// Format partitions first so the client joins the multicast wave ready to write at full LAN speed.
		if err := ensurePartitioned(); err != nil {
			return err
		}
		streamBody, err := r.transport.OpenMulticastStream(ctx, clientID, rp.Multicast)
		if err != nil {
			return fmt.Errorf("open native multicast stream: %w", err)
		}
		defer streamBody.Close()

		counter := &countingReader{r: streamBody, started: r.now(), now: r.now}
		cmdSpec, err := rp.BuildStreamCommand(counter)
		if err != nil {
			return fmt.Errorf("build multicast stream command: %w", err)
		}
		r.log("[DEPLOY] Streaming Multicast wave %s (Native Go) directly into %s: %s", rp.Multicast.SessionID, rp.Engine.Name(), cmdSpec.String())
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateDeploying,
			ProgressPercent: 8,
			CurrentStep:     fmt.Sprintf("Multicast streaming %s", rp.ImageFileName),
		})
		if err := r.runEngineWithProgress(ctx, clientID, cmdSpec, 8, 90, "Multicast streaming", counter.MBps); err != nil {
			return fmt.Errorf("multicast image restore failed: %w", err)
		}
		return nil

	case deploy.RestoreTransportHTTPStream:
		streamBody, _, err := r.transport.OpenStream(ctx, r.resolveURL(task.ImageURL))
		if err != nil {
			return fmt.Errorf("open HTTP image stream: %w", err)
		}
		defer streamBody.Close()

		counter := &countingReader{r: streamBody, started: r.now(), now: r.now}
		cmdSpec, err := rp.BuildStreamCommand(counter)
		if err != nil {
			return fmt.Errorf("build HTTP stream command: %w", err)
		}
		if err := ensurePartitioned(); err != nil {
			return err
		}
		r.log("[DEPLOY] Direct HTTP streaming into %s (zero staging): %s", rp.Engine.Name(), cmdSpec.String())
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateDeploying,
			ProgressPercent: 8,
			CurrentStep:     fmt.Sprintf("Streaming %s (zero staging)", rp.ImageFileName),
		})
		if err := r.runEngineWithProgress(ctx, clientID, cmdSpec, 8, 90, "Streaming & restoring", counter.MBps); err != nil {
			return fmt.Errorf("streaming image restore failed: %w", err)
		}
		return nil
	}

	// File-backed restore (SMB zero-copy mount, Multicast file wave, or HTTP download + restore).
	// PartitionBeforeAcquire is computed by deploy.PlanRestore so failed SMB mounts leave the disk untouched,
	// while local-staging transports partition first so low-RAM hosts can stage onto D:.
	if rp.PartitionBeforeAcquire {
		if err := ensurePartitioned(); err != nil {
			return err
		}
	}

	localImagePath, releaseImage, err := r.acquireImage(ctx, clientID, task, plan, rp)
	if err != nil {
		return err
	}
	defer releaseImage()

	selectedPartID := strings.TrimSpace(task.TBIImagePartID)
	if task.Engine == contract.EngineTeraByte && selectedPartID == "" && !r.dryRun {
		if picked, err := r.probeAndSelectTBIPartition(ctx, clientID, rp.BinaryPath, localImagePath); err != nil {
			return err
		} else if picked != "" {
			selectedPartID = picked
		}
	}

	cmdSpec, err := rp.BuildFileCommand(localImagePath)
	if err != nil {
		return fmt.Errorf("build restore command: %w", err)
	}
	if task.Engine == contract.EngineTeraByte && selectedPartID != "" {
		if rebuilt, rerr := (&deploy.TeraByteAdapter{}).BuildCommand(rp.BinaryPath, deploy.RestoreRequest{
			ImagePath:       localImagePath,
			TargetDisk:      plan.DiskPath,
			TargetPartIndex: plan.WindowsPartIndex,
			ImagePartID:     selectedPartID,
			AllowScaleDown:  task.AllowScaleDown,
			ProbedDisks:     nil,
		}); rerr == nil {
			cmdSpec = rebuilt
		}
	}

	if !(task.Engine == contract.EngineTeraByte && strings.EqualFold(selectedPartID, "all")) {
		if err := ensurePartitioned(); err != nil {
			return err
		}
	}

	r.log("[DEPLOY] Running restore: %s", cmdSpec.String())
	_ = r.ReportProgress(ctx, contract.ProgressUpdate{
		ClientID:        clientID,
		State:           contract.StateDeploying,
		ProgressPercent: 30,
		CurrentStep:     fmt.Sprintf("Restoring image (%s)", rp.Engine.Name()),
	})

	err = r.runEngineWithProgress(ctx, clientID, cmdSpec, 30, 90, "Restoring image", nil)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "source partition not allowed") {
		if retrySpec, changed := stripTeraByteSourcePartArg(cmdSpec); changed {
			r.log("[DEPLOY] Retrying TeraByte restore without --sp: %s", retrySpec.String())
			err = r.runEngineWithProgress(ctx, clientID, retrySpec, 30, 90, "Restoring image", nil)
		}
	}
	if err != nil {
		return fmt.Errorf("image restore failed: %w", err)
	}

	// Release staged image or SMB mount before post-deploy mounting and final sync.
	releaseImage()
	return nil
}

func (r *AgentRunner) prepareStagingPath(
	ctx context.Context,
	imgName string,
	imageSizeBytes int64,
	plan *deploy.PartitionPlan,
) (string, func(), error) {
	freeSpace := r.host.FreeBytesAt(filepath.Join(r.workDir, "images"))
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
		unmountData, err := r.host.MountNTFS(ctx, plan.StagingPartPath, staging.DataMountPoint)
		if err != nil {
			return "", func() {}, fmt.Errorf("low RAM (%d MB free) and failed to mount D: %s for staging: %w",
				freeSpace/(1024*1024), plan.StagingPartPath, err)
		}
		if unmountData != nil {
			cleanupStack = append(cleanupStack, unmountData)
		}
		stageDir := staging.StageDir
		cleanupStack = append(cleanupStack, func() { _ = os.RemoveAll(stageDir) })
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
		unmount, err := r.host.MountSMB(ctx, task.SMBShareURL, task.SMBUsername, task.SMBPassword, smbMount)
		if err != nil {
			return "", func() {}, err
		}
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

		lastReport := r.now()
		if err := r.transport.DownloadFile(ctx, r.resolveURL(task.ImageURL), localImagePath, 0o644, func(written, total int64, mbps float64) {
			if r.now().Sub(lastReport) < time.Second {
				return
			}
			lastReport = r.now()
			var pct float64 = 10
			if total > 0 {
				pct = 8 + (float64(written)/float64(total))*22.0
			}
			_ = r.ReportProgress(ctx, contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StateDeploying,
				ProgressPercent: pct,
				SpeedMBps:       mbps,
				CurrentStep:     fmt.Sprintf("Downloading %s", rp.ImageFileName),
			})
		}); err != nil {
			runCleanup()
			return "", func() {}, fmt.Errorf("download image: %w", err)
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
	lastReport := r.now()
	err := r.transport.ReceiveMulticastFile(ctx, clientID, rp.Multicast, destPath, func(written, total int64, mbps float64) {
		if r.now().Sub(lastReport) < time.Second {
			return
		}
		lastReport = r.now()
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
			SpeedMBps:       mbps,
			CurrentStep:     fmt.Sprintf("Receiving Multicast %s", rp.ImageFileName),
		})
	})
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

func computeFileSHA256AndCheckPE(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	hdr := make([]byte, 512)
	n, err := io.ReadFull(f, hdr)
	if err != nil && err != io.ErrUnexpectedEOF {
		return "", err
	}
	if n < 2 || !contract.IsValidPEHeader(hdr[:n]) {
		return "", fmt.Errorf("downloaded file %q is not a valid Windows PE binary", path)
	}
	h := sha256.New()
	_, _ = h.Write(hdr[:n])
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (r *AgentRunner) fetchWindowsRunnerMeta(ctx context.Context, baseURL string) (*contract.RunnerArtifactMeta, error) {
	metaURL := strings.TrimRight(strings.TrimSpace(baseURL), "/") + contract.RouteWinRunnerMeta
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPStatusError{URL: metaURL, StatusCode: resp.StatusCode}
	}
	var meta contract.RunnerArtifactMeta
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&meta); err != nil {
		return nil, fmt.Errorf("decode windows runner meta: %w", err)
	}
	return &meta, nil
}

func (r *AgentRunner) applyPostInstall(ctx context.Context, winMount string, req deploy.PostInstallStageRequest) (bool, error) {
	if !req.Config.Enabled || !req.Config.HasItems() {
		return false, nil
	}
	if err := deploy.ValidatePostInstallConfig(req.Config); err != nil {
		return false, err
	}

	programDataDir, _, err := deploy.ResolvePathCaseInsensitive(winMount, "ProgramData")
	if err != nil {
		return false, fmt.Errorf("resolve ProgramData for post-install staging: %w", err)
	}
	stageDir := filepath.Join(programDataDir, deploy.PostInstallDirName)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return false, fmt.Errorf("create post-install stage dir: %w", err)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(req.ServerURL), "/")

	if req.RunnerBinaryPath == "" {
		tmpExePath := filepath.Join(stageDir, ".lan-deploy-agent.exe.tmp")
		defer func() { _ = os.Remove(tmpExePath) }()

		meta, metaErr := r.fetchWindowsRunnerMeta(ctx, baseURL)
		downloadPath := contract.RouteWinRunnerBinary
		expectedSHA := ""
		needDryStub := false

		if metaErr != nil {
			var httpErr *HTTPStatusError
			if r.dryRun && errors.As(metaErr, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
				r.log("[DRY-RUN][WARN] windows runner meta missing (HTTP 404); using synthetic PE stub for staging validation")
				needDryStub = true
			} else {
				return false, fmt.Errorf("fetch windows post-install runner metadata: %w", metaErr)
			}
		} else if !meta.Available {
			if r.dryRun {
				r.log("[DRY-RUN][WARN] windows runner lan-deploy-agent.exe unavailable on server; using synthetic PE stub for staging validation")
				needDryStub = true
			} else {
				return false, fmt.Errorf("windows post-install runner lan-deploy-agent.exe is unavailable on server (place lan-deploy-agent.exe in dist/ or workspace root)")
			}
		} else {
			if strings.TrimSpace(meta.DownloadPath) != "" {
				downloadPath = meta.DownloadPath
			}
			expectedSHA = strings.ToLower(strings.TrimSpace(meta.SHA256))
		}

		if needDryStub {
			if err := writeDryRunPEStub(tmpExePath); err != nil {
				return false, fmt.Errorf("write dry-run PE stub: %w", err)
			}
			req.RunnerBinaryPath = tmpExePath
		} else {
			if !strings.HasPrefix(downloadPath, "/") {
				downloadPath = "/" + downloadPath
			}
			runnerURL := baseURL + downloadPath
			r.log("[AGENT] Downloading native Windows post-install runner %s", runnerURL)
			if err := r.transport.DownloadFile(ctx, runnerURL, tmpExePath, 0o755, nil); err != nil {
				var httpErr *HTTPStatusError
				if r.dryRun && errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
					r.log("[DRY-RUN][WARN] windows runner binary missing (HTTP 404 at %s); using synthetic PE stub", runnerURL)
					if err := writeDryRunPEStub(tmpExePath); err != nil {
						return false, fmt.Errorf("write dry-run PE stub: %w", err)
					}
					expectedSHA = ""
				} else {
					return false, fmt.Errorf("download windows post-install runner: %w", err)
				}
			} else if _, statErr := os.Stat(tmpExePath); os.IsNotExist(statErr) && r.dryRun {
				// DryRunTransport logs without writing to disk; materialize valid PE stub so staging validation executes.
				if err := writeDryRunPEStub(tmpExePath); err != nil {
					return false, fmt.Errorf("write dry-run PE stub: %w", err)
				}
				expectedSHA = ""
			}

			actualSHA, err := computeFileSHA256AndCheckPE(tmpExePath)
			if err != nil {
				return false, fmt.Errorf("verify windows post-install runner: %w", err)
			}
			if expectedSHA != "" && actualSHA != expectedSHA {
				return false, fmt.Errorf("windows post-install runner SHA-256 mismatch: got %s, want %s", actualSHA, expectedSHA)
			}
			req.RunnerBinaryPath = tmpExePath
			req.RunnerSHA256 = actualSHA
		}
	}

	if req.Config.NICDriverPack != "" && req.NICDriverZipPath == "" {
		tmpZipPath := filepath.Join(stageDir, ".nic-pack.zip")
		defer func() { _ = os.Remove(tmpZipPath) }()
		nicURL := baseURL + contract.RoutePostInstallPrefix + "drivers/" + url.PathEscape(req.Config.NICDriverPack)
		r.log("[AGENT] Downloading offline NIC driver pack %s onto Windows partition", nicURL)
		if err := r.transport.DownloadFile(ctx, nicURL, tmpZipPath, 0o644, nil); err != nil {
			var httpErr *HTTPStatusError
			if r.dryRun && errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
				r.log("[DRY-RUN][WARN] offline NIC driver pack missing (HTTP 404 at %s); skipping extraction", nicURL)
			} else {
				return false, fmt.Errorf("download offline NIC driver pack %s: %w", req.Config.NICDriverPack, err)
			}
		} else if _, statErr := os.Stat(tmpZipPath); statErr == nil {
			req.NICDriverZipPath = tmpZipPath
		}
	}
	if err := deploy.StagePostInstallOnWindows(ctx, r.host, winMount, req); err != nil {
		return false, err
	}
	if r.dryRun {
		r.log("[DRY-RUN] Post-Install staged and validated; completing without Windows reboot handoff")
		return false, nil
	}
	return true, nil
}

func (r *AgentRunner) runPostDeploy(
	ctx context.Context,
	clientID string,
	task *contract.DeployTask,
	plan *deploy.PartitionPlan,
	serverUnixTime int64,
	pollReceivedAt time.Time,
) (bool, error) {
	_ = r.ReportProgress(ctx, contract.ProgressUpdate{
		ClientID:        clientID,
		State:           contract.StatePostDeploy,
		ProgressPercent: 92,
		CurrentStep:     "Installing bootloader & patching BCD",
	})

	winMount := filepath.Join(r.workDir, "mnt-win")
	espMount := filepath.Join(r.workDir, "mnt-esp")
	postInstallPending := false

	if err := func() error {
		unmountWin, err := r.host.MountNTFS(ctx, plan.WindowsPartPath, winMount)
		if err != nil {
			return fmt.Errorf("mount Windows partition %s: %w", plan.WindowsPartPath, err)
		}
		if unmountWin != nil {
			defer unmountWin()
		}

		if plan.Firmware == contract.FirmwareUEFI {
			unmountESP, err := r.host.MountFAT(ctx, plan.ESPPartPath, espMount)
			if err != nil {
				return fmt.Errorf("mount ESP %s: %w", plan.ESPPartPath, err)
			}
			if unmountESP != nil {
				defer unmountESP()
			}
		}

		if task.BCDTemplateURL != "" {
			templateBytes, skipped, err := r.fetchBCDTemplate(ctx, r.resolveURL(task.BCDTemplateURL))
			if err != nil {
				return fmt.Errorf("download BCD template: %w", err)
			}
			if !skipped {
				var patchedBCD []byte
				if plan.Firmware == contract.FirmwareUEFI {
					diskGUID, winPartGUID, espPartGUID := r.resolveOnDiskUEFIGUIDs(ctx, plan)
					patchedBCD, err = deploy.PatchUEFIBCDWithESP(templateBytes, diskGUID, winPartGUID, espPartGUID)
				} else {
					patchedBCD, err = deploy.PatchLegacyBCD(templateBytes, plan.DiskSignature, plan.WindowsPartStartBytes)
				}
				if err != nil {
					return fmt.Errorf("patch BCD: %w", err)
				}
				if err := deploy.InstallBootloader(ctx, r.host, plan, winMount, espMount, patchedBCD, r.log); err != nil {
					return fmt.Errorf("install bootloader: %w", err)
				}
			}
		}

		if task.AssignedHostname != "" {
			_ = r.ReportProgress(ctx, contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StatePostDeploy,
				ProgressPercent: 95,
				CurrentStep:     fmt.Sprintf("Setting hostname %s", task.AssignedHostname),
			})
			systemHive := filepath.Join(winMount, "Windows", "System32", "config", "SYSTEM")
			if err := deploy.PatchOfflineHostname(ctx, r.host, systemHive, task.AssignedHostname); err != nil {
				return fmt.Errorf("patch offline hostname: %w", err)
			}
		}

		if task.PostInstall.Enabled && task.PostInstall.HasItems() {
			_ = r.ReportProgress(ctx, contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StatePostDeploy,
				ProgressPercent: 96,
				CurrentStep:     "Staging Windows Post-Install drivers & hook",
			})
			pending, err := r.applyPostInstall(ctx, winMount, deploy.PostInstallStageRequest{
				ClientID:  clientID,
				ServerURL: r.serverURL,
				Config:    task.PostInstall,
			})
			if err != nil {
				return err
			}
			postInstallPending = pending
		}
		return nil
	}(); err != nil {
		return false, err
	}

	// Unmounts above have completed before flushing filesystems and syncing RTC.
	if task.SyncRTC && serverUnixTime > 0 {
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StatePostDeploy,
			ProgressPercent: 98,
			CurrentStep:     "Syncing hardware RTC clock",
		})
		adjustedUnix := serverUnixTime
		if !pollReceivedAt.IsZero() {
			elapsed := int64(r.now().Sub(pollReceivedAt).Seconds())
			if elapsed > 0 {
				adjustedUnix += elapsed
			}
		}
		if err := deploy.SyncRTC(ctx, r.host, adjustedUnix); err != nil {
			r.log("[WARN] SyncRTC failed: %v", err)
		}
	}

	if _, err := r.host.Run(ctx, deploy.CommandSpec{Name: "sync"}); err != nil {
		r.log("[WARN] SyncFilesystems failed: %v", err)
	}
	return postInstallPending, nil
}

func (r *AgentRunner) probeAndSelectTBIPartition(ctx context.Context, clientID, engineBin, imagePath string) (string, error) {
	bin := strings.TrimSpace(engineBin)
	if bin == "" {
		bin = "imagel"
	}
	restoreEnv := applyImagelEnv()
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
	payload, err := json.Marshal(map[string]interface{}{"partitions": parts})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.http.Do(req)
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

	pollEndpoint := fmt.Sprintf("%s%s/%s/poll", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(clientID))
	ticker := time.NewTicker(r.pollInterval)
	defer ticker.Stop()
	for {
		pollReq, perr := http.NewRequestWithContext(ctx, http.MethodGet, pollEndpoint, nil)
		if perr == nil {
			pollResp, derr := r.http.Do(pollReq)
			if derr != nil {
				r.log("[DEPLOY] WARN: poll while waiting for TBI selection failed: %v", derr)
			} else {
				var poll contract.PollResponse
				decErr := json.NewDecoder(pollResp.Body).Decode(&poll)
				_ = pollResp.Body.Close()
				if decErr == nil {
					if poll.PowerAction != "" {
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
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func applyImagelEnv() func() {
	prevTERM, hadTERM := os.LookupEnv("TERM")
	if strings.TrimSpace(prevTERM) == "" {
		_ = os.Setenv("TERM", "linux")
	}
	prevLD, hadLD := os.LookupEnv("LD_LIBRARY_PATH")
	changedLD := false
	if strings.TrimSpace(prevLD) == "" {
		if _, err := os.Stat("/lib/x86_64-linux-gnu/libc.so.6"); err == nil {
			_ = os.Setenv("LD_LIBRARY_PATH", "/lib/x86_64-linux-gnu")
			changedLD = true
		}
	}
	return func() {
		if strings.TrimSpace(prevTERM) == "" {
			if hadTERM {
				_ = os.Setenv("TERM", prevTERM)
			} else {
				_ = os.Unsetenv("TERM")
			}
		}
		if changedLD {
			if hadLD {
				_ = os.Setenv("LD_LIBRARY_PATH", prevLD)
			} else {
				_ = os.Unsetenv("LD_LIBRARY_PATH")
			}
		}
	}
}

func (r *AgentRunner) resolveOnDiskUEFIGUIDs(ctx context.Context, plan *deploy.PartitionPlan) (diskGUID, winPartGUID, espPartGUID string) {
	diskGUID, winPartGUID, espPartGUID = plan.DiskGUID, plan.WindowsPartGUID, plan.ESPPartGUID
	if r.dryRun || strings.TrimSpace(plan.DiskPath) == "" {
		return diskGUID, winPartGUID, espPartGUID
	}

	readPart := func(partIdx int) (string, string) {
		out, err := r.host.Run(ctx, deploy.CommandSpec{
			Name: "sgdisk",
			Args: []string{"-p", "-i", fmt.Sprintf("%d", partIdx), plan.DiskPath},
		})
		if err != nil {
			r.log("[POST] WARN: failed to re-read GPT GUIDs via sgdisk for %s part %d: %v", plan.DiskPath, partIdx, err)
			return "", ""
		}
		return deploy.ParseSgdiskGUIDs(string(out))
	}

	if plan.WindowsPartIndex > 0 {
		actualDisk, actualWin := readPart(plan.WindowsPartIndex)
		if actualDisk != "" && !strings.EqualFold(actualDisk, diskGUID) {
			r.log("[POST] Disk GUID changed after restore: %s -> %s (using on-disk value)", diskGUID, actualDisk)
			diskGUID = actualDisk
		}
		if actualWin != "" && !strings.EqualFold(actualWin, winPartGUID) {
			r.log("[POST] Windows partition %d GUID changed after restore: %s -> %s (using on-disk value)", plan.WindowsPartIndex, winPartGUID, actualWin)
			winPartGUID = actualWin
		}
	}
	if plan.ESPPartPath != "" {
		if _, actualESP := readPart(1); actualESP != "" && !strings.EqualFold(actualESP, espPartGUID) {
			r.log("[POST] ESP partition 1 GUID changed after restore: %s -> %s (using on-disk value)", espPartGUID, actualESP)
			espPartGUID = actualESP
		}
	}
	return diskGUID, winPartGUID, espPartGUID
}

func (r *AgentRunner) runEngineWithProgress(
	ctx context.Context,
	clientID string,
	spec deploy.CommandSpec,
	startPct float64,
	endPct float64,
	stepLabel string,
	fallbackSpeed func() float64,
) error {
	var mu sync.Mutex
	var tailLines []string
	lastReport := r.now()
	lastPct := -1.0
	span := endPct - startPct
	if span <= 0 {
		span = 60.0
	}

	if strings.Contains(strings.ToLower(filepath.Base(spec.Name)), "imagel") {
		if strings.TrimSpace(os.Getenv("TERM")) == "" {
			prevTERM, hadTERM := os.LookupEnv("TERM")
			_ = os.Setenv("TERM", "linux")
			defer func() {
				if hadTERM {
					_ = os.Setenv("TERM", prevTERM)
				} else {
					_ = os.Unsetenv("TERM")
				}
			}()
		}
		if strings.TrimSpace(os.Getenv("LD_LIBRARY_PATH")) == "" {
			if _, err := os.Stat("/lib/x86_64-linux-gnu/libc.so.6"); err == nil {
				prevLD, hadLD := os.LookupEnv("LD_LIBRARY_PATH")
				_ = os.Setenv("LD_LIBRARY_PATH", "/lib/x86_64-linux-gnu")
				defer func() {
					if hadLD {
						_ = os.Setenv("LD_LIBRARY_PATH", prevLD)
					} else {
						_ = os.Unsetenv("LD_LIBRARY_PATH")
					}
				}()
			}
		}
	}

	err := r.host.RunStream(ctx, spec, func(line string) {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			mu.Lock()
			tailLines = append(tailLines, trimmed)
			if len(tailLines) > 10 {
				tailLines = tailLines[len(tailLines)-10:]
			}
			mu.Unlock()
		}
		pct, speed, ok := deploy.ParseProgress(line)
		if !ok {
			return
		}
		if speed <= 0 && fallbackSpeed != nil {
			speed = fallbackSpeed()
		}
		mu.Lock()
		shouldSend := pct >= 100 || pct-lastPct >= 2.0 || r.now().Sub(lastReport) >= time.Second
		if shouldSend {
			lastPct = pct
			lastReport = r.now()
		}
		mu.Unlock()
		if shouldSend {
			overall := startPct + (pct/100.0)*span
			_ = r.ReportProgress(ctx, contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StateDeploying,
				ProgressPercent: overall,
				SpeedMBps:       speed,
				CurrentStep:     fmt.Sprintf("%s (%.1f%%)", stepLabel, pct),
			})
		}
	})
	if err != nil {
		mu.Lock()
		tail := strings.Join(tailLines, " | ")
		mu.Unlock()
		if tail != "" {
			return fmt.Errorf("%w [output: %s]", err, tail)
		}
	}
	return err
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

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
