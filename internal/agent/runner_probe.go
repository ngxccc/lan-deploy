package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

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
