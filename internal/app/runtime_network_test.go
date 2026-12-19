package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/pxe"
	"lan-deploy/internal/server"
)

type fakePXEService struct {
	cfg      pxe.Config
	running  bool
	startErr error
	stopped  int
}

func (f *fakePXEService) Start(_ context.Context) error {
	if f.startErr != nil {
		return f.startErr
	}
	f.running = true
	return nil
}

func (f *fakePXEService) Stop() error {
	f.running = false
	f.stopped++
	return nil
}

func (f *fakePXEService) IsRunning() bool { return f.running }

func TestRuntimeNetworkRogueDHCPGuardOnSavedStandaloneMismatch(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfgStore, _, err := server.OpenConfigStore(cfgPath, contract.DHCPModeStandalone)
	if err != nil {
		t.Fatalf("OpenConfigStore: %v", err)
	}
	pxeOn := true
	if err := cfgStore.SetRuntimeNetwork(&contract.RuntimeNetworkConfig{
		Mode:       contract.DHCPModeStandalone,
		Interface:  "Ethernet-Lab",
		IP:         "192.168.50.1",
		PoolStart:  "192.168.50.100",
		PoolEnd:    "192.168.50.150",
		Mask:       "255.255.255.0",
		PXEEnabled: &pxeOn,
	}, true); err != nil {
		t.Fatalf("SetRuntimeNetwork: %v", err)
	}

	// Simulate user moving laptop to office Wi-Fi (different NIC & IP) and double-clicking without CLI flags.
	var created []*fakePXEService
	mgr, err := NewRuntimeNetworkManager(CLIStartupNetwork{}, RuntimeNetworkOptions{
		HTTPPort:    8080,
		ConfigStore: cfgStore,
		ListNICs: func() ([]pxe.NetworkInterfaceInfo, error) {
			return []pxe.NetworkInterfaceInfo{
				{Name: "Wi-Fi", IP: "10.0.0.25", CIDR: "10.0.0.25/24", MAC: "aa:bb:cc:dd:ee:ff"},
			}, nil
		},
		NewPXEService: func(cfg pxe.Config, _ func(string)) pxeServiceHandle {
			s := &fakePXEService{cfg: cfg}
			created = append(created, s)
			return s
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("NewRuntimeNetworkManager: %v", err)
	}
	mgr.Start(context.Background())

	st := mgr.Status()
	if st.PXEState != "standby" || st.PXEActive {
		t.Fatalf("expected PXE standby on mismatched saved Standalone NIC, got state=%q active=%v", st.PXEState, st.PXEActive)
	}
	if !strings.Contains(st.StandbyReason, "Rogue DHCP") {
		t.Fatalf("expected Rogue DHCP explanation in StandbyReason, got %q", st.StandbyReason)
	}
	if len(created) != 0 {
		t.Fatalf("expected PXE service NOT to start on standby, got %d starts", len(created))
	}
}

func TestRuntimeNetworkHotRestartAndProxyAutoApproveLock(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfgStore, _, err := server.OpenConfigStore(cfgPath, contract.DHCPModeStandalone)
	if err != nil {
		t.Fatalf("OpenConfigStore: %v", err)
	}
	// Enable AutoApprove while in standalone mode.
	cfg := cfgStore.Get()
	cfg.AutoApprove = true
	if _, _, err := cfgStore.Update(cfg, nil); err != nil {
		t.Fatalf("Update AutoApprove: %v", err)
	}

	q := server.NewQueueManager(server.QueueOptions{
		ConfigStore:   cfgStore,
		ServerIP:      "192.168.50.1",
		InterfaceName: "Ethernet",
	})

	nics := []pxe.NetworkInterfaceInfo{
		{Name: "Ethernet", IP: "192.168.50.1", CIDR: "192.168.50.1/24", MAC: "00:11:22:33:44:55"},
		{Name: "Wi-Fi", IP: "192.168.1.20", CIDR: "192.168.1.20/24", MAC: "aa:bb:cc:dd:ee:ff"},
	}

	var svcs []*fakePXEService
	mgr, err := NewRuntimeNetworkManager(CLIStartupNetwork{
		Mode:    contract.DHCPModeStandalone,
		IP:      "192.168.50.1",
		SetMode: true,
		SetIP:   true,
	}, RuntimeNetworkOptions{
		HTTPPort:     8080,
		ConfigStore:  cfgStore,
		QueueManager: q,
		ListNICs:     func() ([]pxe.NetworkInterfaceInfo, error) { return nics, nil },
		NewPXEService: func(cfg pxe.Config, _ func(string)) pxeServiceHandle {
			s := &fakePXEService{cfg: cfg}
			svcs = append(svcs, s)
			return s
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("NewRuntimeNetworkManager: %v", err)
	}
	mgr.Start(context.Background())

	st := mgr.Status()
	if !st.CLIOverridden || st.PXEState != "running" || st.IP != "192.168.50.1" {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	// Switch to ProxyDHCP on Wi-Fi via Apply() -> should stop old PXE, start new PXE, and lock AutoApprove=false.
	st2, err := mgr.Apply(contract.RuntimeNetworkUpdateRequest{
		Mode:       contract.DHCPModeProxy,
		Interface:  "Wi-Fi",
		IP:         "192.168.1.20",
		PXEEnabled: true,
	})
	if err != nil {
		t.Fatalf("Apply proxy: %v", err)
	}
	if st2.Mode != contract.DHCPModeProxy || st2.IP != "192.168.1.20" || st2.PXEState != "running" || st2.CLIOverridden {
		t.Fatalf("unexpected post-Apply status: %+v", st2)
	}
	if len(svcs) != 2 || svcs[0].stopped != 1 || !svcs[1].running {
		t.Fatalf("expected first PXE stopped and second running, got %+v", svcs)
	}
	if cfgStore.Get().AutoApprove {
		t.Fatalf("expected switching standalone -> proxy to force AutoApprove=false")
	}
	if saved := cfgStore.RuntimeNetwork(); saved == nil || saved.IP != "192.168.1.20" || saved.Mode != contract.DHCPModeProxy {
		t.Fatalf("expected Apply to persist RuntimeNetwork to config.json, got %+v", saved)
	}
}

func TestRuntimeNetworkGracefulErrorWhenPXEStartFails(t *testing.T) {
	mgr, err := NewRuntimeNetworkManager(CLIStartupNetwork{}, RuntimeNetworkOptions{
		HTTPPort: 8080,
		ListNICs: func() ([]pxe.NetworkInterfaceInfo, error) {
			return []pxe.NetworkInterfaceInfo{{Name: "eth0", IP: "192.168.1.10", CIDR: "192.168.1.10/24"}}, nil
		},
		NewPXEService: func(cfg pxe.Config, _ func(string)) pxeServiceHandle {
			return &fakePXEService{cfg: cfg, startErr: errors.New("bind udp :67: permission denied")}
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("NewRuntimeNetworkManager: %v", err)
	}
	mgr.Start(context.Background())

	st := mgr.Status()
	if st.PXEState != "error" || st.PXEActive || !strings.Contains(st.PXEError, "permission denied") {
		t.Fatalf("expected PXEState=error with permission denied, got %+v", st)
	}
}

func TestRuntimeNetworkApplyWithHTTPHandlerObserverDoesNotDeadlock(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfgStore, _, err := server.OpenConfigStore(cfgPath, contract.DHCPModeProxy)
	if err != nil {
		t.Fatalf("OpenConfigStore: %v", err)
	}

	q := server.NewQueueManager(server.QueueOptions{
		ConfigStore:   cfgStore,
		ServerIP:      "192.168.50.1",
		InterfaceName: "Ethernet 9",
	})

	nics := []pxe.NetworkInterfaceInfo{
		{Name: "Ethernet 9", IP: "192.168.50.1", CIDR: "192.168.50.1/24", MAC: "00:11:22:33:44:55"},
	}

	mgr, err := NewRuntimeNetworkManager(CLIStartupNetwork{
		Mode:    contract.DHCPModeProxy,
		IP:      "192.168.50.1",
		SetMode: true,
		SetIP:   true,
	}, RuntimeNetworkOptions{
		HTTPPort:     8080,
		ConfigStore:  cfgStore,
		QueueManager: q,
		ListNICs:     func() ([]pxe.NetworkInterfaceInfo, error) { return nics, nil },
		NewPXEService: func(cfg pxe.Config, _ func(string)) pxeServiceHandle {
			return &fakePXEService{cfg: cfg}
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("NewRuntimeNetworkManager: %v", err)
	}
	mgr.Start(context.Background())

	// Wire HTTPHandler exactly like app.RunServer: QueueManager.SetServerNetwork triggers
	// HTTPHandler.BroadcastSnapshot -> mgr.IsPXEActive() + mgr.Status().
	handler := server.NewHTTPHandler(q, nil, server.HTTPOptions{
		ServerIP:       mgr.CurrentServerIP(),
		InterfaceName:  mgr.CurrentInterface(),
		HTTPPort:       8080,
		PXEActive:      mgr.IsPXEActive,
		RuntimeNetwork: mgr,
	})
	defer handler.Close()

	payload, err := json.Marshal(contract.RuntimeNetworkUpdateRequest{
		Mode:       contract.DHCPModeStandalone,
		Interface:  "Ethernet 9",
		IP:         "192.168.50.1",
		PoolStart:  "192.168.50.100",
		PoolEnd:    "192.168.50.200",
		Mask:       "255.255.255.0",
		PXEEnabled: true,
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, contract.RouteRuntimeNetwork, bytes.NewReader(payload))
	req.RemoteAddr = "127.0.0.1:54321"
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(rec, req)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("POST /api/runtime/network deadlocked (re-entrant lock via QueueManager observer BroadcastSnapshot)")
	}

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var st contract.RuntimeNetworkStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if st.Mode != contract.DHCPModeStandalone || !st.PXEActive || st.PXEState != "running" {
		t.Fatalf("unexpected status after proxy->standalone switch: %+v", st)
	}
	if saved := cfgStore.RuntimeNetwork(); saved == nil || saved.Mode != contract.DHCPModeStandalone || saved.PoolStart != "192.168.50.100" || saved.PoolEnd != "192.168.50.200" {
		t.Fatalf("expected standalone config persisted to config.json, got %+v", saved)
	}

	// Verify GET /api/snapshot also completes immediately with updated mode.
	snapReq := httptest.NewRequest(http.MethodGet, contract.RouteSnapshot, nil)
	snapReq.RemoteAddr = "127.0.0.1:54322"
	snapRec := httptest.NewRecorder()
	handler.ServeHTTP(snapRec, snapReq)
	if snapRec.Code != http.StatusOK {
		t.Fatalf("expected GET /api/snapshot 200, got %d: %s", snapRec.Code, snapRec.Body.String())
	}
	var snap contract.ServerSnapshot
	if err := json.Unmarshal(snapRec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.DHCPMode != contract.DHCPModeStandalone || snap.RuntimeNetwork == nil || snap.RuntimeNetwork.Mode != contract.DHCPModeStandalone {
		t.Fatalf("expected snapshot to reflect standalone mode, got mode=%q runtime=%+v", snap.DHCPMode, snap.RuntimeNetwork)
	}
}
