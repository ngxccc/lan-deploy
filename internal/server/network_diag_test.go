package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/mcast"
)

func TestNetworkHTTPProbeQueueAndEndpoint(t *testing.T) {
	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil),
		ServerIP:    "127.0.0.1",
	})
	h := NewHTTPHandler(q, nil, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	defer h.Close()

	// Verify /api/netprobe streams exact byte counts from RAM.
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"?bytes=0", 0},
		{"?bytes=4096", 4096},
	} {
		req := newAdminTestRequest(http.MethodGet, contract.RouteNetProbe+tc.query, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("netprobe %s HTTP %d", tc.query, rec.Code)
		}
		if rec.Body.Len() != tc.want {
			t.Fatalf("netprobe %s: expected %d bytes, got %d", tc.query, tc.want, rec.Body.Len())
		}
	}

	// Register 2 pending clients: only 1 should receive an active HTTP probe at a time.
	c1 := q.RegisterClient(contract.ClientRegistration{
		MAC: "aa:bb:cc:00:00:01",
		IP:  "10.0.0.11",
		NIC: &contract.NICInfo{Name: "eth0", SpeedMbps: 1000, Duplex: "full", MTU: 1500, LinkUp: true},
	})
	c2 := q.RegisterClient(contract.ClientRegistration{
		MAC: "aa:bb:cc:00:00:02",
		IP:  "10.0.0.12",
		NIC: &contract.NICInfo{Name: "eth0", SpeedMbps: 100, Duplex: "half", MTU: 1500, LinkUp: true},
	})

	p1, err := q.PollClient(c1.ID, "http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	if p1.ProbeRequest == nil || p1.ProbeRequest.Type != "http" {
		t.Fatalf("expected c1 to receive http probe directive, got %+v", p1.ProbeRequest)
	}

	// While c1 probe is active, c2 must wait (1-at-a-time).
	p2WhileBusy, err := q.PollClient(c2.ID, "http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	if p2WhileBusy.ProbeRequest != nil {
		t.Fatalf("expected c2 probe to wait while c1 is probing, got %+v", p2WhileBusy.ProbeRequest)
	}

	// c1 posts probe result showing 1 Gbps NIC getting only 92 Mbps -> triggers uplink warning.
	body, _ := json.Marshal(contract.ClientNetworkProbe{
		RTTMs:          1.2,
		ThroughputMbps: 92,
		ProbeBytes:     2 * 1024 * 1024,
	})
	postReq := newAdminTestRequest(http.MethodPost, contract.RouteClientsPrefix+"/"+c1.ID+"/netprobe", bytes.NewReader(body))
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST netprobe HTTP %d: %s", postRec.Code, postRec.Body.String())
	}

	// Now c2 should get its turn immediately.
	p2Next, err := q.PollClient(c2.ID, "http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	if p2Next.ProbeRequest == nil || p2Next.ProbeRequest.Type != "http" {
		t.Fatalf("expected c2 to get queued http probe after c1 finished, got %+v", p2Next.ProbeRequest)
	}

	snap := q.Snapshot("127.0.0.1", "eth0", 8080, true)
	if len(snap.Clients) != 2 {
		t.Fatalf("expected 2 clients, got %d", len(snap.Clients))
	}
	if snap.Clients[0].NetworkProbe == nil || snap.Clients[0].NetworkProbe.ThroughputMbps != 92 {
		t.Fatalf("expected c1 probe saved on snapshot, got %+v", snap.Clients[0].NetworkProbe)
	}
	foundUplinkWarn := false
	for _, w := range snap.Clients[0].NetworkWarnings {
		if strings.Contains(w, "100 Mbps") {
			foundUplinkWarn = true
		}
	}
	if !foundUplinkWarn {
		t.Fatalf("expected 1 Gbps vs 92 Mbps uplink warning on c1, got %v", snap.Clients[0].NetworkWarnings)
	}
	if len(snap.Clients[1].NetworkWarnings) < 2 {
		t.Fatalf("expected 100 Mbps + Half-Duplex warnings on c2, got %v", snap.Clients[1].NetworkWarnings)
	}
}

func TestNetworkUnicastSmartConcurrencyThrottle(t *testing.T) {
	cfg := contract.DefaultDeployConfig()
	cfg.MaxConcurrency = 4
	cfg.NetworkAutoTune = true
	cfg.MulticastEnabled = false

	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil),
		ServerIP:    "127.0.0.1",
	})
	q.SetServerNICOverride(&contract.ServerNetworkInfo{
		InterfaceName: "eth0",
		IP:            "127.0.0.1",
		SpeedMbps:     1000, // 125 MB/s link
		Duplex:        "full",
		LinkUp:        true,
	})

	disk := []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 256 * (1 << 30), MediaType: "ssd"}}
	c1 := q.RegisterClient(contract.ClientRegistration{MAC: "aa:bb:cc:01:00:01", Disks: disk, Firmware: contract.FirmwareUEFI})
	c2 := q.RegisterClient(contract.ClientRegistration{MAC: "aa:bb:cc:01:00:02", Disks: disk, Firmware: contract.FirmwareUEFI})

	if err := q.ApproveClient(c1.ID, contract.ApproveClientRequest{TargetDisk: "/dev/sda"}); err != nil {
		t.Fatal(err)
	}
	// c1 reports 110 MB/s (88% of 125 MB/s >= 85% threshold).
	if err := q.UpdateProgress(contract.ProgressUpdate{
		ClientID:        c1.ID,
		State:           contract.StateDeploying,
		ProgressPercent: 20,
		SpeedMBps:       110,
	}); err != nil {
		t.Fatal(err)
	}

	// Approving c2 while server link is saturated must hold c2 in StateQueued.
	if err := q.ApproveClient(c2.ID, contract.ApproveClientRequest{TargetDisk: "/dev/sda"}); err != nil {
		t.Fatal(err)
	}
	c2Status, _ := q.GetClient(c2.ID)
	if c2Status.State != contract.StateQueued {
		t.Fatalf("expected c2 to be held queued while server link is at 88%%, got %s", c2Status.State)
	}
	snap := q.Snapshot("127.0.0.1", "eth0", 8080, true)
	if !snap.Network.ConcurrencyThrottled {
		t.Fatalf("expected snapshot Network.ConcurrencyThrottled=true")
	}

	// Once c1 drops to 60 MB/s (48% < 70% resume threshold), c2 must be released automatically.
	if err := q.UpdateProgress(contract.ProgressUpdate{
		ClientID:        c1.ID,
		State:           contract.StateDeploying,
		ProgressPercent: 50,
		SpeedMBps:       60,
	}); err != nil {
		t.Fatal(err)
	}
	c2Status, _ = q.GetClient(c2.ID)
	if c2Status.State != contract.StateDeploying {
		t.Fatalf("expected c2 to start deploying once link util dropped to 48%%, got %s", c2Status.State)
	}
}

func TestNetworkMulticastKickAndRetryForceUnicast(t *testing.T) {
	tmpDir := t.TempDir()
	imgDir := filepath.Join(tmpDir, "data", "images")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "win11.img.zst"), bytes.Repeat([]byte("A"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := NewScanner(tmpDir)

	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "win11.img.zst"
	cfg.Engine = contract.EnginePartclone
	cfg.MulticastEnabled = true
	cfg.MulticastMinClients = 2
	cfg.MulticastWaitSec = 10
	cfg.NetworkAutoTune = true

	waveBlockCh := make(chan struct{})
	defer close(waveBlockCh)
	mcSvc := NewNativeMulticastService(func(ctx context.Context, scfg mcast.SenderConfig, _ string) error {
		if !scfg.AdaptiveBitrate {
			t.Errorf("expected AdaptiveBitrate=true when NetworkAutoTune=true")
		}
		if scfg.OnProgress != nil {
			scfg.OnProgress(mcast.SenderStats{
				SessionID:          scfg.SessionID,
				SpeedMBps:          72.5,
				TargetBitrateMbps:  600,
				CeilingBitrateMbps: 800,
				AdaptiveEnabled:    true,
				RetransmitRatePct:  6.2,
				Retransmissions:    42,
				TopNackPeerID:      "aa-bb-cc-02-00-02",
				TopNackCount:       39,
			})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waveBlockCh:
			return nil
		}
	}, nil)

	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil),
		Scanner:     scanner,
		Multicast:   mcSvc,
		ServerIP:    "127.0.0.1",
	})
	h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	defer h.Close()

	disk := []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 256 * (1 << 30), MediaType: "ssd"}}
	c1 := q.RegisterClient(contract.ClientRegistration{MAC: "aa:bb:cc:02:00:01", Disks: disk, Firmware: contract.FirmwareUEFI, NIC: &contract.NICInfo{Name: "eth0", SpeedMbps: 1000}})
	c2 := q.RegisterClient(contract.ClientRegistration{MAC: "aa:bb:cc:02:00:02", Disks: disk, Firmware: contract.FirmwareUEFI, NIC: &contract.NICInfo{Name: "eth0", SpeedMbps: 100}})

	if err := q.ApproveClient(c1.ID, contract.ApproveClientRequest{TargetDisk: "/dev/sda"}); err != nil {
		t.Fatal(err)
	}
	if err := q.ApproveClient(c2.ID, contract.ApproveClientRequest{TargetDisk: "/dev/sda"}); err != nil {
		t.Fatal(err)
	}

	// Wait briefly for wave goroutine OnProgress callback.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap := q.Snapshot("127.0.0.1", "eth0", 8080, true)
		if snap.Multicast.TopNackClientID == c2.ID {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	snap := q.Snapshot("127.0.0.1", "eth0", 8080, true)
	if snap.Multicast.TopNackClientID != c2.ID || snap.Multicast.TopNackCount != 39 {
		t.Fatalf("expected TopNackClientID=%s count=39, got %+v", c2.ID, snap.Multicast)
	}

	// Kick c2 via HTTP API.
	kickReq := newAdminTestRequest(http.MethodPost, contract.RouteClientsPrefix+"/"+c2.ID+"/multicast-kick", nil)
	kickRec := httptest.NewRecorder()
	h.ServeHTTP(kickRec, kickReq)
	if kickRec.Code != http.StatusOK {
		t.Fatalf("multicast-kick HTTP %d: %s", kickRec.Code, kickRec.Body.String())
	}

	c2After, _ := q.GetClient(c2.ID)
	if c2After.State != contract.StateFailed || !c2After.MulticastKicked {
		t.Fatalf("expected c2 failed+MulticastKicked=true, got %+v", c2After)
	}

	// 1-click Retry via Unicast while global MulticastEnabled=true.
	retryBody, _ := json.Marshal(contract.ApproveClientRequest{TargetDisk: "/dev/sda", ForceUnicast: true})
	retryReq := newAdminTestRequest(http.MethodPost, contract.RouteClientsPrefix+"/"+c2.ID+"/approve", bytes.NewReader(retryBody))
	retryRec := httptest.NewRecorder()
	h.ServeHTTP(retryRec, retryReq)
	if retryRec.Code != http.StatusOK {
		t.Fatalf("approve ForceUnicast HTTP %d: %s", retryRec.Code, retryRec.Body.String())
	}

	pollResp, err := q.PollClient(c2.ID, "http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	if pollResp.State != contract.StateDeploying || pollResp.Task == nil || pollResp.Task.Multicast != nil {
		t.Fatalf("expected ForceUnicast retry to dispatch non-multicast task, got state=%s task=%+v", pollResp.State, pollResp.Task)
	}
	q.CancelMulticast()
}

func resolveLocalMulticastTestHost(portBase int) (serverIP, ifaceName string, ok bool) {
	group := mcast.GroupAddrForPort(portBase)
	groupUDP := &net.UDPAddr{IP: net.ParseIP(group).To4(), Port: portBase}

	probe := func(ip string, iface *net.Interface) bool {
		ln, err := net.ListenMulticastUDP("udp4", iface, groupUDP)
		if err != nil {
			ln, err = net.ListenMulticastUDP("udp4", nil, groupUDP)
			if err != nil {
				return false
			}
		}
		defer ln.Close()
		s, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip).To4(), Port: 0}, groupUDP)
		if err != nil {
			return false
		}
		defer s.Close()
		_ = ln.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		_, _ = s.Write([]byte("probe"))
		buf := make([]byte, 32)
		n, _, rerr := ln.ReadFromUDP(buf)
		return rerr == nil && n > 0
	}

	ifaces, _ := net.Interfaces()
	type cand struct {
		ip    string
		iface *net.Interface
	}
	var cands []cand
	for i := range ifaces {
		iface := ifaces[i]
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil {
				continue
			}
			ic := iface
			if iface.Flags&net.FlagLoopback == 0 {
				cands = append([]cand{{ip: ip4.String(), iface: &ic}}, cands...)
			} else {
				cands = append(cands, cand{ip: ip4.String(), iface: &ic})
			}
		}
	}
	for _, c := range cands {
		if probe(c.ip, c.iface) {
			return c.ip, c.iface.Name, true
		}
	}
	if probe("127.0.0.1", nil) {
		return "127.0.0.1", "", true
	}
	return "127.0.0.1", "", false
}

func TestNetworkMulticastReadinessProbeStaticAndMiniBurst(t *testing.T) {
	cfg := contract.DefaultDeployConfig()
	cfg.MulticastPortBase = 24000
	serverIP, ifaceName, hasMulticast := resolveLocalMulticastTestHost(cfg.MulticastPortBase)

	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil),
		Multicast:   NewNativeMulticastService(nil, nil),
		ServerIP:    serverIP,
	})
	q.SetServerNICOverride(&contract.ServerNetworkInfo{
		InterfaceName: ifaceName,
		IP:            serverIP,
		SpeedMbps:     1000,
		Duplex:        "full",
		LinkUp:        true,
	})
	h := NewHTTPHandler(q, nil, HTTPOptions{ServerIP: serverIP, HTTPPort: 8080})
	defer h.Close()

	// 1. With 0 pending clients, static socket readiness succeeds with status "unknown".
	req := newAdminTestRequest(http.MethodPost, contract.RouteMulticastProbe, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST multicast probe HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var rep contract.MulticastProbeReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.SocketOK || rep.Status != "unknown" {
		t.Fatalf("expected SocketOK=true status=unknown when 0 clients, got %+v", rep)
	}

	if !hasMulticast {
		t.Skip("host lacks IPv4 multicast routing for live mini-burst probe")
	}

	// 2. With 1 pending client running real LDMC receiver, mini-burst probe completes with "good".
	c1 := q.RegisterClient(contract.ClientRegistration{
		MAC: "aa:bb:cc:03:00:01",
		IP:  serverIP,
		NIC: &contract.NICInfo{Name: ifaceName, SpeedMbps: 1000, Duplex: "full", LinkUp: true},
	})
	// Consume auto HTTP probe first so multicast probe is cleanly tested.
	_ = q.ReportClientNetProbe(c1.ID, contract.ClientNetworkProbe{RTTMs: 0.5, ThroughputMbps: 900})

	req2 := newAdminTestRequest(http.MethodPost, contract.RouteMulticastProbe, nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("POST multicast probe with client HTTP %d: %s", rec2.Code, rec2.Body.String())
	}

	poll, err := q.PollClient(c1.ID, "http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	if poll.ProbeRequest == nil || poll.ProbeRequest.Type != "multicast" || poll.ProbeRequest.Multicast == nil {
		t.Fatalf("expected multicast probe directive, got %+v", poll.ProbeRequest)
	}

	// Receive mini-burst using real mcast.ReceiveToWriter into io.Discard.
	var recvStats mcast.ReceiverStats
	recvCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	mcTask := poll.ProbeRequest.Multicast
	recvErr := mcast.ReceiveToWriter(recvCtx, mcast.ReceiverConfig{
		SessionID:      mcTask.SessionID,
		ClientID:       c1.ID,
		ServerIP:       mcTask.ServerIP,
		GroupAddr:      mcTask.GroupAddr,
		InterfaceName:  ifaceName,
		PortBase:       mcTask.PortBase,
		StartTimeout:   5 * time.Second,
		ReceiveTimeout: 5 * time.Second,
		OnStats: func(st mcast.ReceiverStats) {
			recvStats = st
		},
	}, io.Discard)
	if recvErr != nil {
		t.Fatalf("multicast probe receive failed: %v", recvErr)
	}

	var lossPct float64
	if recvStats.DataPacketsReceived > 0 {
		lossPct = float64(recvStats.NackChunks) * 100.0 / float64(recvStats.DataPacketsReceived)
	}
	_ = q.ReportClientMulticastProbe(c1.ID, contract.MulticastProbeClientResult{
		ProbeID:         poll.ProbeRequest.ProbeID,
		ClientID:        c1.ID,
		PacketsSent:     recvStats.DataPacketsReceived,
		PacketsReceived: recvStats.DataPacketsReceived,
		NackChunks:      recvStats.NackChunks,
		LossPercent:     lossPct,
		ThroughputMbps:  recvStats.ThroughputMbps,
		RTTMs:           recvStats.RTTMs,
	})

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		snap := q.Snapshot("127.0.0.1", "eth0", 8080, true)
		if snap.Network.MulticastProbe.Status != "running" {
			if snap.Network.MulticastProbe.Status != "good" && snap.Network.MulticastProbe.Status != "degraded" {
				t.Fatalf("expected multicast probe good/degraded, got %+v", snap.Network.MulticastProbe)
			}
			if snap.Network.MulticastProbe.ReachableClients != 1 {
				t.Fatalf("expected 1 reachable client, got %+v", snap.Network.MulticastProbe)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for multicast probe report to finish")
}
