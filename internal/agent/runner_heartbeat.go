package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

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
