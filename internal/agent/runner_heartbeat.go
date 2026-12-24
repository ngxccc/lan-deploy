package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

const defaultDeployHeartbeatInterval = 5 * time.Second

// startDeployHeartbeat sends lightweight periodic keepalive POSTs to /progress while an active
// deploy or capture is running so silent stages do not trip stale-disconnect detection
// (disk sync, ntfsfix, wimlib finalization) and remote operator cancellations (HTTP 409)
// immediately abort the running imaging process. It also flushes new console log snapshots
// to POST /api/clients/{id}/logs so operators can view live client logs in the WebUI while
// a deploy or capture is still in progress.
func (r *AgentRunner) startDeployHeartbeat(ctx context.Context, clientID string, onRemoteCancel context.CancelFunc) func() {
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
		var lastUploadedLog string
		r.uploadLogsIfChanged(hbCtx, clientID, &lastUploadedLog)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				if r.sendDeployHeartbeat(hbCtx, clientID) {
					r.log("[AGENT] Task cancelled on server (HTTP 409); aborting active process")
					if onRemoteCancel != nil {
						onRemoteCancel()
					}
					return
				}
				r.uploadLogsIfChanged(hbCtx, clientID, &lastUploadedLog)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// uploadLogsIfChanged posts the current console log snapshot only when new log content has
// been recorded since the last successful upload. Transient errors are intentionally not
// logged back into the console buffer to avoid creating a self-triggering upload loop;
// final completion/failure UploadLogs calls still log any upload errors.
func (r *AgentRunner) uploadLogsIfChanged(ctx context.Context, clientID string, lastUploaded *string) {
	if r.console == nil || strings.TrimSpace(clientID) == "" {
		return
	}
	snapshot := r.console.Snapshot()
	if strings.TrimSpace(snapshot) == "" || (lastUploaded != nil && snapshot == *lastUploaded) {
		return
	}
	uploadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	endpoint := fmt.Sprintf("%s%s/%s/logs", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(clientID))
	req, err := http.NewRequestWithContext(uploadCtx, http.MethodPost, endpoint, strings.NewReader(snapshot))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set(contract.HeaderClientLogSource, contract.ClientLogSourcePXE)
	resp, err := r.http.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && lastUploaded != nil {
		*lastUploaded = snapshot
	}
}

func (r *AgentRunner) sendDeployHeartbeat(ctx context.Context, clientID string) (remoteCancelled bool) {
	hbCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	upd := contract.ProgressUpdate{
		ClientID:        clientID,
		ProgressPercent: -1,
		SpeedMBps:       -1,
	}
	endpoint := fmt.Sprintf("%s%s/%s/progress", r.serverURL, contract.RouteClientsPrefix, url.PathEscape(clientID))
	resp, err := r.postJSON(hbCtx, endpoint, upd)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusConflict
}
