package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"lan-deploy/internal/protocol"
)

type stubRuntimeNetworkController struct {
	status   protocol.RuntimeNetworkStatus
	applyCnt int
}

func (s *stubRuntimeNetworkController) Status() protocol.RuntimeNetworkStatus {
	return s.status
}

func (s *stubRuntimeNetworkController) Apply(req protocol.RuntimeNetworkUpdateRequest) (protocol.RuntimeNetworkStatus, error) {
	s.applyCnt++
	s.status.Mode = req.Mode
	s.status.Interface = req.Interface
	s.status.IP = req.IP
	s.status.PXEEnabled = req.PXEEnabled
	s.status.PXEActive = req.PXEEnabled
	if req.PXEEnabled {
		s.status.PXEState = "running"
	} else {
		s.status.PXEState = "disabled"
	}
	return s.status, nil
}

func TestHTTPHandlerRuntimeNetworkBusyConflictAndApply(t *testing.T) {
	cfgStore := NewConfigStore(protocol.DHCPModeProxy, protocol.DefaultDeployConfig(), nil)
	q := NewQueueManager(QueueOptions{
		ConfigStore:   cfgStore,
		ServerIP:      "192.168.1.10",
		InterfaceName: "eth0",
	})
	ctrl := &stubRuntimeNetworkController{
		status: protocol.RuntimeNetworkStatus{
			Mode:       protocol.DHCPModeProxy,
			Interface:  "eth0",
			IP:         "192.168.1.10",
			HTTPPort:   8080,
			PXEEnabled: true,
			PXEActive:  true,
			PXEState:   "running",
		},
	}
	h := NewHTTPHandler(q, nil, HTTPOptions{
		ServerIP:       "192.168.1.10",
		InterfaceName:  "eth0",
		HTTPPort:       8080,
		RuntimeNetwork: ctrl,
	})
	defer h.Close()

	// 1. Apply when idle -> 200 OK and updates handler's serverIP.
	body, _ := json.Marshal(protocol.RuntimeNetworkUpdateRequest{
		Mode:       protocol.DHCPModeStandalone,
		Interface:  "eth1",
		IP:         "192.168.50.1",
		PXEEnabled: true,
	})
	req := httptest.NewRequest(http.MethodPost, protocol.RouteRuntimeNetwork, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK when idle, got %d: %s", rec.Code, rec.Body.String())
	}
	if ip, iface := h.currentServerNetwork(); ip != "192.168.50.1" || iface != "eth1" {
		t.Fatalf("expected HTTPHandler server network updated, got %s (%s)", ip, iface)
	}

	// 2. Inject a deploying client -> POST /api/runtime/network must return 409 Conflict.
	q.mu.Lock()
	q.clients["aa:bb:cc:dd:ee:ff"] = &protocol.ClientStatus{
		ID:    "aa:bb:cc:dd:ee:ff",
		State: protocol.StateDeploying,
	}
	q.mu.Unlock()

	req2 := httptest.NewRequest(http.MethodPost, protocol.RouteRuntimeNetwork, bytes.NewReader(body))
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict while client is deploying, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if ctrl.applyCnt != 1 {
		t.Fatalf("expected Apply not to be called when busy, got applyCnt=%d", ctrl.applyCnt)
	}
}
