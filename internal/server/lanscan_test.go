package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/netdiag"
)

func TestLANScanManagerEnrichmentAndHTTPRoutes(t *testing.T) {
	ms := NewMachineStore(nil)
	_, err := ms.Set("aa:bb:cc:dd:ee:20", contract.MachineIdentity{
		Label:           "LAB-PC-01",
		DefaultHostname: "PC-01",
	})
	if err != nil {
		t.Fatalf("MachineStore.Set: %v", err)
	}

	qm := NewQueueManager(QueueOptions{
		ConfigStore:  NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil),
		MachineStore: ms,
	})
	h := NewHTTPHandler(qm, nil, HTTPOptions{
		ServerIP: "192.168.50.10",
		HTTPPort: 8080,
	})
	defer h.Close()

	h.lanScanner.scanFn = func(_ context.Context, serverIP string) (netdiag.LANScanResult, error) {
		return netdiag.LANScanResult{
			Subnet:       "192.168.50.0/24",
			ScannedHosts: 254,
			Hosts: []netdiag.LANHostProbe{
				{IP: serverIP, IsServer: true, PingOK: true},
				{IP: "192.168.50.20", MAC: "aa:bb:cc:dd:ee:20", Hostname: "pc-01.lan", PingOK: true, PingRTTMs: 1.5, SMBOpen: true},
				{IP: "192.168.50.21", MAC: "aa:bb:cc:dd:ee:21", FirewallSuspected: true},
			},
		}, nil
	}

	// Trigger POST /api/lan/scan
	rec := httptest.NewRecorder()
	req := newAdminTestRequest(http.MethodPost, contract.RouteLANScan, nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted from POST /api/lan/scan, got %d: %s", rec.Code, rec.Body.String())
	}

	// Wait briefly for mock goroutine to finish.
	deadline := time.Now().Add(2 * time.Second)
	var rep contract.LANScanReport
	for time.Now().Before(deadline) {
		rep = h.lanScanner.Status("192.168.50.10", 8080)
		if !rep.Scanning && rep.OnlineCount == 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if rep.OnlineCount != 3 || rep.KnownCount != 1 || rep.FirewallSuspectedCount != 1 {
		t.Fatalf("unexpected enriched report: %+v", rep)
	}
	if rep.Hosts[1].KnownName != "LAB-PC-01" {
		t.Fatalf("expected KnownName LAB-PC-01 from MachineStore, got %+v", rep.Hosts[1])
	}
	if rep.FixCmdURL != "http://192.168.50.10:8080/lan/fix.cmd" {
		t.Fatalf("unexpected FixCmdURL: %q", rep.FixCmdURL)
	}

	// Verify GET /lan/fix.cmd
	recFix := httptest.NewRecorder()
	h.ServeHTTP(recFix, newAdminTestRequest(http.MethodGet, contract.RouteLANFixCmd, nil))
	if recFix.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from GET /lan/fix.cmd, got %d", recFix.Code)
	}
	body := recFix.Body.String()
	for _, want := range []string{
		"Set-NetConnectionProfile -NetworkCategory Private",
		"LanDeploy-LAN-ICMPv4-In",
		"LanDeploy-LAN-SMB-In",
		"http://192.168.50.10:8080",
		"/api/snapshot",
		"CHAN DOAN NGUYEN NHAN TRUOC KHI SUA",
		"KIEM TRA LAI SAU KHI SUA",
		"LanmanServer",
		"FirewallProduct",
		"lan-deploy-fix-lan-report.txt",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /lan/fix.cmd missing %q", want)
		}
	}
}
