package agent

import (
	"context"
	"fmt"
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
// immediately abort the running imaging process.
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
			}
		}
	}()
	return func() {
		cancel()
		<-done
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
