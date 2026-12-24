package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/server/webui"
	"lan-deploy/internal/wingetpkg"
)

func setupTestDataDir(t *testing.T, withImagel bool) string {
	t.Helper()
	dir := t.TempDir()

	for _, sub := range []string{
		filepath.Join("data", "images"),
		filepath.Join("data", "custom", "plugins"),
		filepath.Join("data", "custom", "winpe"),
		filepath.Join("bootassets", "bcd"),
	} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", sub, err)
		}
	}

	// Create dummy images.
	dummyTBI := bytes.Repeat([]byte("TERABYTE-IMAGE-BLOCK-0123456789!"), 4) // 128 bytes
	if err := os.WriteFile(filepath.Join(dir, "data", "images", "NVT.TBI"), dummyTBI, 0o644); err != nil {
		t.Fatalf("write NVT.TBI: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "images", "win10.wim"), []byte("wim-data"), 0o644); err != nil {
		t.Fatalf("write win10.wim: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "images", "lab.img.zst"), []byte("zst-data"), 0o644); err != nil {
		t.Fatalf("write lab.img.zst: %v", err)
	}

	// Create dummy WinPE ISO and BCD templates.
	if err := os.WriteFile(filepath.Join(dir, "data", "custom", "winpe", "Anhdv_Boot.iso"), []byte("iso"), 0o644); err != nil {
		t.Fatalf("write winpe iso: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bootassets", "bcd", "bcd_legacy.template"), []byte("LEGACY-BCD"), 0o644); err != nil {
		t.Fatalf("write legacy bcd: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bootassets", "bcd", "bcd_uefi.template"), []byte("UEFI-BCD"), 0o644); err != nil {
		t.Fatalf("write uefi bcd: %v", err)
	}

	if withImagel {
		if err := os.WriteFile(filepath.Join(dir, "data", "custom", "plugins", "imagel64"), []byte("#!/bin/sh\necho imagel\n"), 0o755); err != nil {
			t.Fatalf("write imagel: %v", err)
		}
	}

	return dir
}

func TestScannerPluginsImagesAndWinPE(t *testing.T) {
	// Without imagel binary: .TBI must have EngineReady=false, built-ins true.
	dirNoPlugin := setupTestDataDir(t, false)
	s1 := NewScanner(dirNoPlugin)

	plugins := s1.ScanPlugins()
	if len(plugins) != 3 {
		t.Fatalf("expected 3 plugins, got %d", len(plugins))
	}
	for _, p := range plugins {
		if p.Engine == contract.EngineTeraByte && p.Available {
			t.Fatalf("expected TeraByte plugin unavailable when imagel missing")
		}
		if (p.Engine == contract.EnginePartclone || p.Engine == contract.EngineWimlib) && !p.Available {
			t.Fatalf("expected built-in engine %s available", p.Engine)
		}
	}

	imgs := s1.ScanImages()
	if len(imgs) != 3 {
		t.Fatalf("expected 3 images, got %d", len(imgs))
	}
	tbi, ok := s1.FindImage("NVT.TBI")
	if !ok {
		t.Fatalf("NVT.TBI not found")
	}
	if tbi.Engine != contract.EngineTeraByte || tbi.EngineReady {
		t.Fatalf("unexpected NVT.TBI metadata without plugin: %+v", tbi)
	}

	// With imagel binary present: .TBI becomes EngineReady=true.
	dirWithPlugin := setupTestDataDir(t, true)
	s2 := NewScanner(dirWithPlugin)
	tbiReady, ok := s2.FindImage("NVT.TBI")
	if !ok || !tbiReady.EngineReady {
		t.Fatalf("expected NVT.TBI EngineReady=true when imagel exists: %+v", tbiReady)
	}

	isos := s2.ScanWinPEISOs()
	if len(isos) != 1 || isos[0] != "Anhdv_Boot.iso" {
		t.Fatalf("unexpected WinPE ISOs: %+v", isos)
	}
}

func TestQueueManagerUSBDiskFilteringAndWarnings(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	cfg.CSizeGB = 100
	cfg.AllowScaleDown = true

	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil), Scanner: scanner})

	// Case 1: USB disk appears first, internal 120GB SSD appears second.
	st := qm.RegisterClient(contract.ClientRegistration{
		MAC:      "AA:BB:CC:DD:EE:01",
		IP:       "192.168.1.50",
		Model:    "HP Compaq 6000 Pro",
		Firmware: contract.FirmwareLegacy,
		Disks: []contract.DiskInfo{
			{Path: "/dev/sda", Model: "SanDisk USB", SizeBytes: 32 * uint64(1000*1000*1000), Transport: "usb", Removable: true},
			{Path: "/dev/sdb", Model: "Kingston 120GB SSD", SizeBytes: 120 * uint64(1000*1000*1000), Transport: "sata", Removable: false},
		},
	})

	if st.TargetDisk != "/dev/sdb" {
		t.Fatalf("expected internal disk /dev/sdb selected, got %q", st.TargetDisk)
	}
	if st.State != contract.StatePendingApproval {
		t.Fatalf("expected pending_approval, got %s", st.State)
	}
	if len(st.Warnings) == 0 {
		t.Fatalf("expected 120GB SSD scale-down warning, got none")
	}

	// Case 2: Only USB disk present -> no TargetDisk and warning emitted.
	stUSBOnly := qm.RegisterClient(contract.ClientRegistration{
		MAC:      "AA:BB:CC:DD:EE:02",
		IP:       "192.168.1.51",
		Firmware: contract.FirmwareUEFI,
		Disks: []contract.DiskInfo{
			{Path: "/dev/sda", Model: "USB Flash", SizeBytes: 64 * uint64(1000*1000*1000), Transport: "usb", Removable: false},
		},
	})
	if stUSBOnly.TargetDisk != "" {
		t.Fatalf("expected empty TargetDisk when only USB exists, got %q", stUSBOnly.TargetDisk)
	}
	if len(stUSBOnly.Warnings) == 0 {
		t.Fatalf("expected no-internal-disk warning")
	}
}

func TestQueueManagerSafetyGateProxyVsStandalone(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)

	// ProxyDHCP must block AutoApprove in both constructor, UpdateConfig, and RegisterClient.
	proxyCfg := contract.DefaultDeployConfig()
	proxyCfg.ImageName = "NVT.TBI"
	proxyCfg.AutoApprove = true
	qmProxy := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, proxyCfg, nil), Scanner: scanner})
	if qmProxy.Config().AutoApprove {
		t.Fatalf("ProxyDHCP must force AutoApprove=false at initialization")
	}
	if err := qmProxy.UpdateConfig(proxyCfg); err == nil {
		t.Fatalf("ProxyDHCP must reject UpdateConfig with AutoApprove=true")
	}

	cProxy := qmProxy.RegisterClient(contract.ClientRegistration{
		MAC:      "11:22:33:44:55:01",
		Firmware: contract.FirmwareLegacy,
		Disks: []contract.DiskInfo{
			{Path: "/dev/sda", SizeBytes: 250 * uint64(1000*1000*1000), Transport: "sata", Removable: false},
		},
	})
	if cProxy.State != contract.StatePendingApproval {
		t.Fatalf("ProxyDHCP client must stay pending_approval, got %s", cProxy.State)
	}

	// Standalone DHCP allows AutoApprove when internal disk exists and image is ready.
	standaloneCfg := contract.DefaultDeployConfig()
	standaloneCfg.ImageName = "NVT.TBI"
	standaloneCfg.AutoApprove = true
	standaloneCfg.MaxConcurrency = 2
	qmStandalone := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeStandalone, standaloneCfg, nil), Scanner: scanner})

	cAuto := qmStandalone.RegisterClient(contract.ClientRegistration{
		MAC:      "11:22:33:44:55:02",
		Firmware: contract.FirmwareUEFI,
		Disks: []contract.DiskInfo{
			{Path: "/dev/nvme0n1", SizeBytes: 256 * uint64(1000*1000*1000), Transport: "nvme", Removable: false},
		},
	})
	if cAuto.State != contract.StateDeploying {
		t.Fatalf("Standalone AutoApprove client should transition straight to deploying, got %s", cAuto.State)
	}
	if cAuto.AssignedHostname != "PC-01" {
		t.Fatalf("expected hostname PC-01, got %q", cAuto.AssignedHostname)
	}

	// Standalone AutoApprove MUST NOT auto-approve when image plugin is missing!
	dirNoPlugin := setupTestDataDir(t, false)
	qmNotReady := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeStandalone, standaloneCfg, nil), Scanner: NewScanner(dirNoPlugin)})
	cWait := qmNotReady.RegisterClient(contract.ClientRegistration{
		MAC:      "11:22:33:44:55:03",
		Firmware: contract.FirmwareLegacy,
		Disks: []contract.DiskInfo{
			{Path: "/dev/sda", SizeBytes: 250 * uint64(1000*1000*1000), Transport: "sata", Removable: false},
		},
	})
	if cWait.State != contract.StatePendingApproval {
		t.Fatalf("expected pending_approval when image plugin not ready, got %s", cWait.State)
	}
}

func TestSmartConcurrencyQueueAndSequentialHostnames(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)

	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	cfg.MaxConcurrency = 2
	cfg.AssignHostname = true
	cfg.HostnamePrefix = "PC-"
	cfg.HostnameStartNum = 1

	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil), Scanner: scanner})

	macs := []string{"00:11:22:33:44:01", "00:11:22:33:44:02", "00:11:22:33:44:03", "00:11:22:33:44:04"}
	ids := make([]string, 0, len(macs))
	for _, mac := range macs {
		st := qm.RegisterClient(contract.ClientRegistration{
			MAC:      mac,
			Firmware: contract.FirmwareLegacy,
			Disks: []contract.DiskInfo{
				{Path: "/dev/sda", SizeBytes: 250 * uint64(1000*1000*1000), Transport: "sata", Removable: false},
			},
		})
		ids = append(ids, st.ID)
	}

	approved := qm.ApproveAll().Approved
	if approved != 4 {
		t.Fatalf("expected 4 approved, got %d", approved)
	}

	// Clients 0 & 1 should be deploying; client 2 at queue pos 1; client 3 at queue pos 2.
	c0, _ := qm.GetClient(ids[0])
	c1, _ := qm.GetClient(ids[1])
	c2, _ := qm.GetClient(ids[2])
	c3, _ := qm.GetClient(ids[3])

	if c0.State != contract.StateDeploying || c1.State != contract.StateDeploying {
		t.Fatalf("expected first 2 clients deploying, got %s and %s", c0.State, c1.State)
	}
	if c0.AssignedHostname != "PC-01" || c1.AssignedHostname != "PC-02" || c2.AssignedHostname != "PC-03" || c3.AssignedHostname != "PC-04" {
		t.Fatalf("unexpected sequential hostnames: %s, %s, %s, %s", c0.AssignedHostname, c1.AssignedHostname, c2.AssignedHostname, c3.AssignedHostname)
	}
	if c2.State != contract.StateQueued || c2.QueuePosition != 1 {
		t.Fatalf("expected client 3 queued at pos 1, got state=%s pos=%d", c2.State, c2.QueuePosition)
	}
	if c3.State != contract.StateQueued || c3.QueuePosition != 2 {
		t.Fatalf("expected client 4 queued at pos 2, got state=%s pos=%d", c3.State, c3.QueuePosition)
	}

	// Client 0 transitions to post_deploy -> still occupies active slot!
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID:        ids[0],
		State:           contract.StatePostDeploy,
		ProgressPercent: 95,
		CurrentStep:     "Cài đặt BCD & đổi tên máy",
	}); err != nil {
		t.Fatalf("update post_deploy: %v", err)
	}
	c2, _ = qm.GetClient(ids[2])
	if c2.State != contract.StateQueued {
		t.Fatalf("client 3 must still wait while client 1 is in post_deploy, got %s", c2.State)
	}

	// Client 0 completes -> releases slot -> client 2 immediately transitions to StateDeploying!
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID:        ids[0],
		State:           contract.StateCompleted,
		ProgressPercent: 100,
		CurrentStep:     "Hoàn tất",
	}); err != nil {
		t.Fatalf("update completed: %v", err)
	}

	c2, _ = qm.GetClient(ids[2])
	c3, _ = qm.GetClient(ids[3])
	if c2.State != contract.StateDeploying || c2.QueuePosition != 0 {
		t.Fatalf("expected client 3 promoted to deploying, got state=%s pos=%d", c2.State, c2.QueuePosition)
	}
	if c3.State != contract.StateQueued || c3.QueuePosition != 1 {
		t.Fatalf("expected client 4 shifted to queue pos 1, got state=%s pos=%d", c3.State, c3.QueuePosition)
	}
}

func TestHTTPEndpointsRangeAndSSE(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	cfg.MaxConcurrency = 2

	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil), Scanner: scanner})
	handler := NewHTTPHandler(qm, scanner, HTTPOptions{
		ServerIP:      "192.168.10.5",
		InterfaceName: "eth0",
		HTTPPort:      8080,
		IPXEGenerator: func() string { return "#!ipxe\necho ok\n" },
		GRUBGenerator: func() string { return "menuentry 'LAN Deploy' {}\n" },
		PXEActive:     func() bool { return true },
	})

	defer handler.Close()
	ts := httptest.NewServer(handler)
	defer ts.Close()

	// 1. Embedded Web UI root
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "LAN Deploy") {
		t.Fatalf("GET / failed: status=%d", resp.StatusCode)
	}

	// 2. GET /api/snapshot
	resp, err = http.Get(ts.URL + "/api/snapshot")
	if err != nil {
		t.Fatalf("GET /api/snapshot: %v", err)
	}
	var snap contract.ServerSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	resp.Body.Close()
	if snap.DHCPMode != contract.DHCPModeProxy || !snap.PXEActive || len(snap.Images) != 3 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// 3. POST /api/config rejecting AutoApprove in ProxyDHCP mode
	badCfg := snap.Config
	badCfg.AutoApprove = true
	buf, _ := json.Marshal(badCfg)
	resp, err = http.Post(ts.URL+"/api/config", "application/json", bytes.NewReader(buf))
	if err != nil {
		t.Fatalf("POST /api/config: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when enabling AutoApprove in proxy mode, got %d", resp.StatusCode)
	}

	// 4. Register client -> approve -> poll -> verify DeployTask
	regPayload, _ := json.Marshal(contract.ClientRegistration{
		MAC:      "AA:11:22:33:44:55",
		IP:       "192.168.10.101",
		Model:    "Dell OptiPlex 7010",
		Firmware: contract.FirmwareUEFI,
		Disks: []contract.DiskInfo{
			{Path: "/dev/sda", Model: "Samsung 250GB", SizeBytes: 250 * uint64(1000*1000*1000), Transport: "sata"},
		},
	})
	resp, err = http.Post(ts.URL+"/api/clients/register", "application/json", bytes.NewReader(regPayload))
	if err != nil {
		t.Fatalf("POST /api/clients/register: %v", err)
	}
	var regStatus contract.ClientStatus
	if err := json.NewDecoder(resp.Body).Decode(&regStatus); err != nil {
		t.Fatalf("decode register: %v", err)
	}
	resp.Body.Close()
	if regStatus.State != contract.StatePendingApproval {
		t.Fatalf("expected pending_approval, got %s", regStatus.State)
	}

	approvePayload := bytes.NewBufferString(`{"target_disk":"/dev/sda","hostname":"LAB1-01"}`)
	resp, err = http.Post(ts.URL+"/api/clients/"+regStatus.ID+"/approve", "application/json", approvePayload)
	if err != nil {
		t.Fatalf("POST approve: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve status=%d", resp.StatusCode)
	}

	resp, err = http.Get(ts.URL + "/api/clients/" + regStatus.ID + "/poll")
	if err != nil {
		t.Fatalf("GET poll: %v", err)
	}
	var pollResp contract.PollResponse
	if err := json.NewDecoder(resp.Body).Decode(&pollResp); err != nil {
		t.Fatalf("decode poll: %v", err)
	}
	resp.Body.Close()
	if pollResp.State != contract.StateDeploying || pollResp.Task == nil {
		t.Fatalf("expected deploying task, got %+v", pollResp)
	}
	if pollResp.Task.ImageURL != "http://192.168.10.5:8080/images/NVT.TBI" {
		t.Fatalf("unexpected ImageURL: %s", pollResp.Task.ImageURL)
	}
	if pollResp.Task.PluginURL != "http://192.168.10.5:8080/plugins/imagel64" {
		t.Fatalf("unexpected PluginURL: %s", pollResp.Task.PluginURL)
	}
	if pollResp.Task.BCDTemplateURL != "http://192.168.10.5:8080/boot/bcd/uefi" {
		t.Fatalf("unexpected BCDTemplateURL: %s", pollResp.Task.BCDTemplateURL)
	}
	if pollResp.Task.AssignedHostname != "LAB1-01" {
		t.Fatalf("unexpected AssignedHostname: %s", pollResp.Task.AssignedHostname)
	}

	// 5. HTTP Range serving for dummy .TBI file
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/images/NVT.TBI", nil)
	req.Header.Set("Range", "bytes=0-15")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Range GET /images/NVT.TBI: %v", err)
	}
	rangeBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", resp.StatusCode)
	}
	if string(rangeBody) != "TERABYTE-IMAGE-B" {
		t.Fatalf("unexpected range content: %q", string(rangeBody))
	}

	// 6. Boot scripts & BCD template serving
	resp, err = http.Get(ts.URL + "/boot/bcd/uefi")
	if err != nil {
		t.Fatalf("GET /boot/bcd/uefi: %v", err)
	}
	bcdBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(bcdBody) != "UEFI-BCD" {
		t.Fatalf("unexpected BCD response: status=%d body=%q", resp.StatusCode, string(bcdBody))
	}

	// 7. Path traversal protection
	reqTrav, _ := http.NewRequest(http.MethodGet, ts.URL+"/images/%2e%2e/custom/plugins/imagel64", nil)
	resp, err = http.DefaultClient.Do(reqTrav)
	if err != nil {
		t.Fatalf("traversal request error: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("path traversal should never return 200 OK")
	}

	// 8. SSE /api/events initial snapshot
	sseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/events", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer sseResp.Body.Close()

	reader := bufio.NewReader(sseResp.Body)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read SSE line: %v", err)
	}
	if !strings.HasPrefix(line, "data: {") {
		t.Fatalf("expected SSE JSON snapshot line, got %q", line)
	}
}

func TestSafeFileSymlinkAndDirectoryProtection(t *testing.T) {
	dir := setupTestDataDir(t, true)
	imagesDir := filepath.Join(dir, "data", "images")
	outsideSecret := filepath.Join(dir, "secret.bin")
	if err := os.WriteFile(outsideSecret, []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(imagesDir, "nested")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSecret, filepath.Join(imagesDir, "escape.tbi")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	_ = os.Symlink(filepath.Join(imagesDir, "missing-target.tbi"), filepath.Join(imagesDir, "dangling.tbi"))
	_ = os.Symlink(filepath.Join(imagesDir, "NVT.TBI"), filepath.Join(imagesDir, "alias.tbi"))

	scanner := NewScanner(dir)
	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil), Scanner: scanner})
	handler := NewHTTPHandler(qm, scanner, HTTPOptions{HTTPPort: 8080})
	defer handler.Close()
	ts := httptest.NewServer(handler)
	defer ts.Close()

	// 1. Symlink escaping base directory -> 403 Forbidden
	resp, err := http.Get(ts.URL + "/images/escape.tbi")
	if err != nil {
		t.Fatalf("GET escape.tbi: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("symlink escape status = %d, want 403", resp.StatusCode)
	}

	// 2. Dangling symlink -> 404 Not Found
	resp, err = http.Get(ts.URL + "/images/dangling.tbi")
	if err != nil {
		t.Fatalf("GET dangling.tbi: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("dangling symlink status = %d, want 404", resp.StatusCode)
	}

	// 3. Directory path -> 403 Forbidden
	resp, err = http.Get(ts.URL + "/images/nested")
	if err != nil {
		t.Fatalf("GET nested dir: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("directory status = %d, want 403", resp.StatusCode)
	}

	// 4. Symlink staying strictly inside images/ -> 200 OK
	resp, err = http.Get(ts.URL + "/images/alias.tbi")
	if err != nil {
		t.Fatalf("GET alias.tbi: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("in-dir symlink status = %d, want 200", resp.StatusCode)
	}
}

func TestQueueManagerSubscribeRaceAndDeadlockFree(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil), Scanner: scanner})

	var hits uint64
	// Re-entrant observer calls Snapshot() inside callback to verify locks are released before notification.
	unsubMain := qm.Subscribe(func() {
		atomic.AddUint64(&hits, 1)
		_ = qm.Snapshot("127.0.0.1", "lo", 8080, false)
	})
	defer unsubMain()

	var wg sync.WaitGroup
	// Concurrent subscribe/unsubscribe churn
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				u := qm.Subscribe(func() {
					_ = qm.Config()
				})
				u()
				u() // idempotent unsubscribe
			}
		}()
	}

	// Concurrent client registrations & approvals
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				mac := fmt.Sprintf("aa:bb:cc:dd:%02x:%02x", worker, i)
				st := qm.RegisterClient(contract.ClientRegistration{
					MAC:      mac,
					Firmware: contract.FirmwareUEFI,
					Disks: []contract.DiskInfo{
						{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"},
					},
				})
				_ = qm.ApproveClient(st.ID, contract.ApproveClientRequest{TargetDisk: "/dev/sda", Hostname: ""})
			}
		}(g)
	}
	wg.Wait()

	if atomic.LoadUint64(&hits) == 0 {
		t.Fatalf("expected observer notifications during concurrent mutations")
	}

	// Unsubscribe stops further notifications cleanly
	unsubMain()
	before := atomic.LoadUint64(&hits)
	qm.RegisterClient(contract.ClientRegistration{MAC: "ff:ee:dd:cc:bb:aa"})
	if after := atomic.LoadUint64(&hits); after != before {
		t.Fatalf("unsubscribed observer still fired: before=%d after=%d", before, after)
	}
}

func TestPostInstallScannerRoutesSecurityAndWalkBounds(t *testing.T) {
	dir := setupTestDataDir(t, true)
	piRoot := filepath.Join(dir, "data", "custom", "postinstall")
	driversDir := filepath.Join(piRoot, "drivers")
	toolsDir := filepath.Join(piRoot, "tools")
	scriptsDir := filepath.Join(piRoot, "scripts")
	for _, d := range []string{
		filepath.Join(driversDir, "AllDrivers", "GPU"),
		filepath.Join(driversDir, "AllDrivers", "Audio"),
		filepath.Join(toolsDir, "SDIO_R752"),
		scriptsDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	write := func(rel, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("data/custom/postinstall/drivers/README.md", "# docs")
	write("data/custom/postinstall/drivers/.gitkeep", "")
	write("data/custom/postinstall/drivers/nic-lan.zip", "PK-fake-zip")
	write("data/custom/postinstall/drivers/AllDrivers/GPU/igdlh64.inf", "[Version]")
	write("data/custom/postinstall/drivers/AllDrivers/Audio/rtk.inf", "[Version]")
	write("data/custom/postinstall/drivers/AllDrivers/.hidden", "skip")
	write("data/custom/postinstall/drivers/AllDrivers/bad..name.inf", "skip-double-dot")
	write("data/custom/postinstall/tools/README.md", "# tools")
	write("data/custom/postinstall/tools/SDIO_R752/SDIO_x64_R752.exe", "MZ")
	write("data/custom/postinstall/scripts/README.md", "# scripts")
	write("data/custom/postinstall/scripts/01-apps.ps1", "Write-Host ok")
	write("data/custom/postinstall/scripts/02-tweaks.cmd", "@echo off")
	write("data/custom/postinstall/scripts/ignored.txt", "skip")
	write("outside-secret.txt", "TOP-SECRET")

	_ = os.Symlink(filepath.Join(dir, "outside-secret.txt"), filepath.Join(driversDir, "AllDrivers", "leak.inf"))
	_ = os.Symlink(dir, filepath.Join(driversDir, "EscapeDir"))
	_ = os.Symlink(filepath.Join(dir, "outside-secret.txt"), filepath.Join(scriptsDir, "03-link.ps1"))

	scanner := NewScanner(dir)
	cat := scanner.ScanPostInstall()
	if len(cat.Drivers) != 2 {
		t.Fatalf("expected 2 driver packs (AllDrivers + nic-lan.zip), got %+v", cat.Drivers)
	}
	if len(cat.Tools) != 1 || cat.Tools[0].Name != "SDIO_R752" {
		t.Fatalf("expected 1 tool (SDIO_R752), got %+v", cat.Tools)
	}
	if len(cat.Scripts) != 2 || cat.Scripts[0].Name != "01-apps.ps1" || cat.Scripts[1].Name != "02-tweaks.cmd" {
		t.Fatalf("expected 2 scripts, got %+v", cat.Scripts)
	}

	// Missing postinstall dir should not error or return nil slices.
	emptyScanner := NewScanner(t.TempDir())
	emptyCat := emptyScanner.ScanPostInstall()
	if emptyCat.Drivers == nil || emptyCat.Tools == nil || emptyCat.Scripts == nil {
		t.Fatalf("expected non-nil empty slices for missing postinstall dir")
	}

	// Walk bounds: maxFiles & maxDepth
	if _, err := scanner.listPostInstallPackFilesWithLimits("drivers", "AllDrivers", 1, 12); err == nil {
		t.Fatalf("expected maxFiles walk limit error")
	}
	if _, err := scanner.listPostInstallPackFilesWithLimits("drivers", "AllDrivers", 100, 0); err == nil {
		t.Fatalf("expected maxDepth walk limit error")
	}

	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil), Scanner: scanner})
	handler := NewHTTPHandler(qm, scanner, HTTPOptions{HTTPPort: 8080})
	defer handler.Close()
	ts := httptest.NewServer(handler)
	defer ts.Close()

	// 1. Valid folder listing skips dotfiles and symlinks
	resp, err := http.Get(ts.URL + "/api/postinstall/files?kind=drivers&name=AllDrivers")
	if err != nil {
		t.Fatal(err)
	}
	var listing contract.PostInstallFileList
	if err := json.NewDecoder(resp.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for folder listing, got %d", resp.StatusCode)
	}
	if len(listing.Files) != 2 || listing.Files[0] != "Audio/rtk.inf" || listing.Files[1] != "GPU/igdlh64.inf" {
		t.Fatalf("unexpected listed files (must skip dotfile & symlink): %+v", listing.Files)
	}

	// 2. Security negative tests on /api/postinstall/files
	for _, tc := range []struct {
		query    string
		wantCode int
	}{
		{"kind=scripts&name=01-apps.ps1", http.StatusBadRequest},
		{"kind=drivers&name=../images", http.StatusForbidden},
		{"kind=drivers&name=EscapeDir", http.StatusForbidden},
		{"kind=drivers&name=nic-lan.zip", http.StatusBadRequest},
		{"kind=drivers&name=DoesNotExist", http.StatusNotFound},
	} {
		r, err := http.Get(ts.URL + "/api/postinstall/files?" + tc.query)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != tc.wantCode {
			t.Errorf("GET /api/postinstall/files?%s = %d, want %d", tc.query, r.StatusCode, tc.wantCode)
		}
	}

	// 3. Static serving and traversal/symlink rejection on /postinstall/
	rOK, err := http.Get(ts.URL + "/postinstall/scripts/01-apps.ps1")
	if err != nil {
		t.Fatal(err)
	}
	okBody, _ := io.ReadAll(rOK.Body)
	rOK.Body.Close()
	if rOK.StatusCode != http.StatusOK || string(okBody) != "Write-Host ok" {
		t.Fatalf("GET valid postinstall script failed: status=%d body=%q", rOK.StatusCode, string(okBody))
	}

	for _, badURL := range []string{
		"/postinstall/%2e%2e/outside-secret.txt",
		"/postinstall/drivers/AllDrivers/leak.inf",
		"/postinstall/drivers/AllDrivers",
	} {
		rBad, err := http.Get(ts.URL + badURL)
		if err != nil {
			t.Fatal(err)
		}
		rBad.Body.Close()
		if rBad.StatusCode != http.StatusForbidden {
			t.Errorf("GET %s = %d, want 403", badURL, rBad.StatusCode)
		}
	}

	// 4. Config validation rejects invalid PostInstall config
	badCfg := contract.DefaultDeployConfig()
	badCfg.PostInstall.Enabled = true
	badCfg.PostInstall.DriverPack = "../escape"
	rawBad, _ := json.Marshal(badCfg)
	rCfg, err := http.Post(ts.URL+"/api/config", "application/json", bytes.NewReader(rawBad))
	if err != nil {
		t.Fatal(err)
	}
	rCfg.Body.Close()
	if rCfg.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsafe post_install config, got %d", rCfg.StatusCode)
	}
}

func TestPostInstallStateReleasesSlotPreservesProgressAndAllowsCancel(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	cfg.MaxConcurrency = 1
	cfg.PostInstall = contract.PostInstallConfig{
		Enabled:    true,
		Hook:       contract.PostInstallHookRunOnce,
		DriverPack: "all-drivers.zip",
		Scripts:    []string{"01-apps.ps1"},
	}

	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil), Scanner: scanner})
	handler := NewHTTPHandler(qm, scanner, HTTPOptions{HTTPPort: 8080})
	defer handler.Close()
	ts := httptest.NewServer(handler)
	defer ts.Close()

	c1 := qm.RegisterClient(contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:11",
		Firmware: contract.FirmwareUEFI,
		Disks:    []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"}},
	})
	c2 := qm.RegisterClient(contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:22",
		Firmware: contract.FirmwareUEFI,
		Disks:    []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"}},
	})
	qm.ApproveAll()

	// Client 1 is deploying, client 2 is queued.
	st1, _ := qm.GetClient(c1.ID)
	st2, _ := qm.GetClient(c2.ID)
	if st1.State != contract.StateDeploying || st2.State != contract.StateQueued {
		t.Fatalf("unexpected initial states: c1=%s c2=%s", st1.State, st2.State)
	}

	// Poll returns PostInstall config on DeployTask.
	pollResp, err := qm.PollClient(c1.ID, ts.URL)
	if err != nil || pollResp.Task == nil || !pollResp.Task.PostInstall.Enabled || pollResp.Task.PostInstall.DriverPack != "all-drivers.zip" {
		t.Fatalf("expected PostInstall on DeployTask, got %+v err=%v", pollResp.Task, err)
	}

	// Client 1 enters StatePostInstall at 99% -> releases slot so client 2 immediately starts deploying!
	resp, err := http.Post(ts.URL+"/api/clients/"+c1.ID+"/progress", "application/json",
		strings.NewReader(`{"state":"post_install","progress_percent":99,"current_step":"Rebooting into Windows"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	st1, _ = qm.GetClient(c1.ID)
	st2, _ = qm.GetClient(c2.ID)
	if st1.State != contract.StatePostInstall || st1.ProgressPercent != 99 || st1.FinishedAt != nil {
		t.Fatalf("unexpected c1 post_install status: state=%s pct=%.1f fin=%v", st1.State, st1.ProgressPercent, st1.FinishedAt)
	}
	if st2.State != contract.StateDeploying || st2.QueuePosition != 0 {
		t.Fatalf("expected c2 promoted to deploying when c1 entered post_install, got state=%s pos=%d", st2.State, st2.QueuePosition)
	}

	resp, err = http.Post(ts.URL+"/api/clients/"+c1.ID+"/progress", "application/json",
		strings.NewReader(`{"state":"post_install","current_step":"Installing GPU driver"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	st1, _ = qm.GetClient(c1.ID)
	if st1.ProgressPercent != 99 || st1.CurrentStep != "Installing GPU driver" {
		t.Fatalf("omitted progress_percent must preserve 99%%, got pct=%.1f step=%q", st1.ProgressPercent, st1.CurrentStep)
	}

	resp, err = http.Post(ts.URL+"/api/clients/"+c1.ID+"/progress", "application/json",
		strings.NewReader(`{"state":"post_install","progress_percent":0,"current_step":"Reset test"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	st1, _ = qm.GetClient(c1.ID)
	if st1.ProgressPercent != 0 {
		t.Fatalf("explicit progress_percent=0 must set 0%%, got %.1f", st1.ProgressPercent)
	}

	regAgain := qm.RegisterClient(contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:11",
		Firmware: contract.FirmwareUEFI,
		Disks:    []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"}},
	})
	if regAgain.State != contract.StatePostInstall {
		t.Fatalf("RegisterClient must preserve StatePostInstall, got %s", regAgain.State)
	}

	resp, err = http.Post(ts.URL+"/api/clients/"+c1.ID+"/cancel", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	st1, _ = qm.GetClient(c1.ID)
	if st1.State != contract.StateFailed || st1.FinishedAt == nil {
		t.Fatalf("expected cancelled post_install client to become failed with FinishedAt, got state=%s fin=%v", st1.State, st1.FinishedAt)
	}

	resp, err = http.Post(ts.URL+"/api/clients/"+c1.ID+"/progress", "application/json",
		strings.NewReader(`{"state":"completed","progress_percent":100,"current_step":"Late completion"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for late callback after cancel, got %d", resp.StatusCode)
	}
	st1, _ = qm.GetClient(c1.ID)
	if st1.State != contract.StateFailed || st1.ErrorMessage == "" {
		t.Fatalf("cancelled client must remain failed with ErrorMessage, got state=%s err=%q", st1.State, st1.ErrorMessage)
	}
}

func TestRegisterClientPreservesPostInstallUnderStandaloneAutoApprove(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	cfg.AutoApprove = true
	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeStandalone, cfg, nil), Scanner: scanner})

	reg := contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:99",
		Firmware: contract.FirmwareUEFI,
		Disks:    []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"}},
	}
	c := qm.RegisterClient(reg)
	if c.State != contract.StateDeploying {
		t.Fatalf("expected initial Standalone+AutoApprove state deploying, got %s", c.State)
	}
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID:        c.ID,
		State:           contract.StatePostInstall,
		ProgressPercent: 99,
		CurrentStep:     "Waiting for Windows Post-Install",
	}); err != nil {
		t.Fatal(err)
	}

	rereg := qm.RegisterClient(reg)
	if rereg.State != contract.StatePostInstall || rereg.ProgressPercent != 99 {
		t.Fatalf("expected Standalone+AutoApprove re-register to preserve StatePostInstall(99%%), got state=%s pct=%.1f", rereg.State, rereg.ProgressPercent)
	}
}

func TestConfigPostInstallScriptsRaceFree(t *testing.T) {
	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil), Scanner: nil})
	c := qm.RegisterClient(contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:44",
		Firmware: contract.FirmwareUEFI,
		Disks:    []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"}},
	})
	_ = qm.ApproveClient(c.ID, contract.ApproveClientRequest{TargetDisk: "/dev/sda", Hostname: ""})

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				cfg := contract.DefaultDeployConfig()
				cfg.PostInstall = contract.PostInstallConfig{
					Enabled: true,
					Hook:    contract.PostInstallHookRunOnce,
					DriverModelRules: []contract.ModelDriverRule{
						{ModelPattern: fmt.Sprintf("OptiPlex-%d", id), DriverPack: fmt.Sprintf("pack-%d.zip", i)},
					},
					Scripts: []string{fmt.Sprintf("01-s%d.ps1", id), fmt.Sprintf("02-s%d.cmd", i)},
				}
				_ = qm.UpdateConfig(cfg)
				got := qm.Config()
				if len(got.PostInstall.Scripts) > 0 {
					got.PostInstall.Scripts[0] = "mutated-by-caller.ps1"
				}
				if len(got.PostInstall.DriverModelRules) > 0 {
					got.PostInstall.DriverModelRules[0].ModelPattern = "mutated-pattern"
				}
				if poll, err := qm.PollClient(c.ID, "http://127.0.0.1:8080"); err == nil && poll.Task != nil && len(poll.Task.PostInstall.Scripts) > 0 {
					poll.Task.PostInstall.Scripts[0] = "mutated-poll.ps1"
				}
				_ = qm.Snapshot("127.0.0.1", "lo", 8080, false)
			}
		}(g)
	}
	wg.Wait()
}

func TestConfigStorePersistenceAndProxyCoercion(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	// Missing config.json returns defaults cleanly with restored=false.
	missingStore, warns, err := OpenConfigStore(cfgPath, contract.DHCPModeProxy)
	persisted, restored := missingStore.Status()
	if err != nil || !persisted || restored || len(warns) != 0 || missingStore.Get().MaxConcurrency != 4 {
		t.Fatalf("missing config load: cfg=%+v persisted=%v restored=%v warns=%v err=%v", missingStore.Get(), persisted, restored, warns, err)
	}

	// Save in standalone mode with AutoApprove=true and PostInstall DriverModelRules.
	saStore, _, err := OpenConfigStore(cfgPath, contract.DHCPModeStandalone)
	if err != nil {
		t.Fatalf("OpenConfigStore standalone: %v", err)
	}
	saved := contract.DefaultDeployConfig()
	saved.ImageName = "win11.wim"
	saved.MaxConcurrency = 6
	saved.AutoApprove = true
	saved.HostnamePrefix = "LAB-"
	saved.PostInstall = contract.PostInstallConfig{
		Enabled:    true,
		Hook:       contract.PostInstallHookSetupComplete,
		DriverPack: "universal.zip",
		DriverModelRules: []contract.ModelDriverRule{
			{ModelPattern: "OptiPlex 7010", DriverPack: "dell-7010.zip"},
		},
		Scripts: []string{"01-init.ps1"},
	}
	if _, _, err := saStore.Update(saved, nil); err != nil {
		t.Fatalf("ConfigStore.Update standalone: %v", err)
	}

	// Load back in standalone -> AutoApprove stays true and rules persist.
	reopenedSA, warns, err := OpenConfigStore(cfgPath, contract.DHCPModeStandalone)
	_, restored = reopenedSA.Status()
	if err != nil || !restored || len(warns) != 0 {
		t.Fatalf("OpenConfigStore standalone reload: restored=%v warns=%v err=%v", restored, warns, err)
	}
	loadedSA := reopenedSA.Get()
	if !loadedSA.AutoApprove || loadedSA.MaxConcurrency != 6 || len(loadedSA.PostInstall.DriverModelRules) != 1 || loadedSA.PostInstall.DriverModelRules[0].DriverPack != "dell-7010.zip" {
		t.Fatalf("loaded standalone config mismatch: %+v", loadedSA)
	}

	// Load same config.json in ProxyDHCP -> AutoApprove MUST be coerced to false with a warning.
	reopenedProxy, warns, err := OpenConfigStore(cfgPath, contract.DHCPModeProxy)
	_, restored = reopenedProxy.Status()
	if err != nil || !restored || len(warns) == 0 {
		t.Fatalf("OpenConfigStore proxy reload: restored=%v warns=%v err=%v", restored, warns, err)
	}
	if reopenedProxy.Get().AutoApprove {
		t.Fatalf("ProxyDHCP must coerce persisted auto_approve=true to false")
	}

	// Corrupt config.json returns error without deleting/overwriting file, while returning usable defaults.
	corruptPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{bad json"), 0o600); err != nil {
		t.Fatal(err)
	}
	corruptStore, _, err := OpenConfigStore(corruptPath, contract.DHCPModeProxy)
	if err == nil {
		t.Fatalf("expected error on corrupt config.json")
	}
	if corruptStore == nil || corruptStore.Get().MaxConcurrency != 4 {
		t.Fatalf("corrupt config.json should still yield default ConfigStore")
	}
	if raw, err := os.ReadFile(corruptPath); err != nil || string(raw) != "{bad json" {
		t.Fatalf("corrupt config.json should not be altered on load failure")
	}

	// Save-before-commit rollback: disk failure returns ErrConfigPersist (HTTP 500) and leaves in-memory config unchanged.
	failingStore := NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), func(contract.DeployConfig) error {
		return errors.New("disk full")
	})
	qm := NewQueueManager(QueueOptions{ConfigStore: failingStore})
	h := NewHTTPHandler(qm, nil, HTTPOptions{HTTPPort: 8080})
	defer h.Close()
	ts := httptest.NewServer(h)
	defer ts.Close()

	attempt := contract.DefaultDeployConfig()
	attempt.MaxConcurrency = 9
	body, _ := json.Marshal(attempt)
	resp, err := http.Post(ts.URL+"/api/config", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected HTTP 500 on persist error, got %d", resp.StatusCode)
	}
	if got := qm.Config().MaxConcurrency; got != 4 {
		t.Fatalf("failed persist must roll back in-memory config, got MaxConcurrency=%d", got)
	}
}

func TestPostInstallLogsAPIAndLifecycle(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil), Scanner: scanner})
	h := NewHTTPHandler(qm, scanner, HTTPOptions{HTTPPort: 8080})
	defer h.Close()
	ts := httptest.NewServer(h)
	defer ts.Close()

	reg := contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:77",
		Model:    "HP ProDesk 600",
		Firmware: contract.FirmwareUEFI,
		Disks:    []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"}},
	}
	c := qm.RegisterClient(reg)

	// Unknown client -> 404 on POST & GET.
	r404, _ := http.Post(ts.URL+"/api/clients/unknown-id/logs", "text/plain", strings.NewReader("hi"))
	r404.Body.Close()
	if r404.StatusCode != http.StatusNotFound {
		t.Fatalf("POST unknown client logs = %d, want 404", r404.StatusCode)
	}

	// Client in pending_approval -> 409 Conflict.
	r409, _ := http.Post(ts.URL+"/api/clients/"+c.ID+"/logs", "text/plain", strings.NewReader("too early"))
	r409.Body.Close()
	if r409.StatusCode != http.StatusConflict {
		t.Fatalf("POST pending client logs = %d, want 409", r409.StatusCode)
	}

	// Advance to deploying -> post_install.
	if err := qm.ApproveClient(c.ID, contract.ApproveClientRequest{TargetDisk: "/dev/sda", Hostname: "PC-07"}); err != nil {
		t.Fatal(err)
	}
	if err := qm.UpdateProgress(contract.ProgressUpdate{ClientID: c.ID, State: contract.StatePostInstall, ProgressPercent: 99, CurrentStep: "PostInstall"}); err != nil {
		t.Fatal(err)
	}

	// Oversized payload > 256 KiB -> 413 Request Entity Too Large.
	tooBig := bytes.Repeat([]byte("X"), 256*1024+5)
	r413, _ := http.Post(ts.URL+"/api/clients/"+c.ID+"/logs", "text/plain", bytes.NewReader(tooBig))
	r413.Body.Close()
	if r413.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST >256KiB logs = %d, want 413", r413.StatusCode)
	}

	// Upload >64 KiB UTF-8 payload with leading BOM and multi-byte Vietnamese chars -> truncated cleanly on rune boundary.
	bomPayload := append([]byte{0xEF, 0xBB, 0xBF}, bytes.Repeat([]byte("A"), 50000)...)
	bomPayload = append(bomPayload, bytes.Repeat([]byte("Đang cài đặt driver thành công\n"), 1200)...)
	rOK, err := http.Post(ts.URL+"/api/clients/"+c.ID+"/logs", "text/plain; charset=utf-8", bytes.NewReader(bomPayload))
	if err != nil {
		t.Fatal(err)
	}
	rOK.Body.Close()
	if rOK.StatusCode != http.StatusOK {
		t.Fatalf("POST valid log = %d, want 200", rOK.StatusCode)
	}

	// Verify GET /logs returns valid UTF-8, truncated=true, Cache-Control: no-store.
	rGet, err := http.Get(ts.URL + "/api/clients/" + c.ID + "/logs")
	if err != nil {
		t.Fatal(err)
	}
	var logResp contract.ClientLogResponse
	if err := json.NewDecoder(rGet.Body).Decode(&logResp); err != nil {
		t.Fatal(err)
	}
	rGet.Body.Close()
	if rGet.StatusCode != http.StatusOK || rGet.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /logs status=%d cc=%q", rGet.StatusCode, rGet.Header.Get("Cache-Control"))
	}
	if !logResp.Truncated || !strings.HasPrefix(logResp.Log, clientLogTruncatedBanner) || !utf8.ValidString(logResp.Log) {
		t.Fatalf("expected truncated valid UTF-8 log with banner, got truncated=%v validUTF8=%v", logResp.Truncated, utf8.ValidString(logResp.Log))
	}

	// Verify ClientStatus has metadata flag set and preserves it on StatePostInstall re-register.
	st, _ := qm.GetClient(c.ID)
	if !st.HasPostInstallLog || st.PostInstallLogUpdatedAt == nil {
		t.Fatalf("expected HasPostInstallLog=true and timestamp")
	}
	rereg := qm.RegisterClient(reg)
	if !rereg.HasPostInstallLog {
		t.Fatalf("re-register during StatePostInstall must preserve HasPostInstallLog")
	}

	// Transition to failed and verify late log upload still succeeds (200), then re-approve clears old log.
	if err := qm.UpdateProgress(contract.ProgressUpdate{ClientID: c.ID, State: contract.StateFailed, ErrorMessage: "script err"}); err != nil {
		t.Fatal(err)
	}
	rLate, _ := http.Post(ts.URL+"/api/clients/"+c.ID+"/logs", "application/json", strings.NewReader(`{"log":"final error line\n"}`))
	rLate.Body.Close()
	if rLate.StatusCode != http.StatusOK {
		t.Fatalf("POST log in StateFailed = %d, want 200", rLate.StatusCode)
	}

	// Concurrent snapshot + log update race check.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _, _ = qm.UpdateClientLog(c.ID, []byte(fmt.Sprintf("line %d-%d\n", n, j)))
				_ = qm.Snapshot("127.0.0.1", "lo", 8080, false)
			}
		}(i)
	}
	wg.Wait()

	// Re-approving failed client clears stored log.
	if err := qm.ApproveClient(c.ID, contract.ApproveClientRequest{TargetDisk: "/dev/sda", Hostname: "PC-07"}); err != nil {
		t.Fatal(err)
	}
	stAfter, _ := qm.GetClient(c.ID)
	if stAfter.HasPostInstallLog || stAfter.PostInstallLogUpdatedAt != nil {
		t.Fatalf("re-approve must clear HasPostInstallLog")
	}
	if _, ok := qm.GetClientLog(c.ID); ok {
		t.Fatalf("re-approve must delete previous client log entry")
	}
}

func TestClientLogsPXEAndPostInstallSeparation(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil), Scanner: scanner})
	h := NewHTTPHandler(qm, scanner, HTTPOptions{HTTPPort: 8080})
	defer h.Close()
	ts := httptest.NewServer(h)
	defer ts.Close()

	reg := contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:88",
		Model:    "Dell OptiPlex 7010",
		Firmware: contract.FirmwareUEFI,
		Disks:    []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"}},
	}
	c := qm.RegisterClient(reg)
	if err := qm.ApproveClient(c.ID, contract.ApproveClientRequest{TargetDisk: "/dev/sda", Hostname: "PC-08"}); err != nil {
		t.Fatal(err)
	}
	// ApproveClient puts client in queued; advance to deploying as the PXE agent does.
	if err := qm.UpdateProgress(contract.ProgressUpdate{ClientID: c.ID, State: contract.StateDeploying, ProgressPercent: 45, CurrentStep: "Đang bung ảnh"}); err != nil {
		t.Fatal(err)
	}

	// Upload PXE client log during StateDeploying with X-Log-Source: pxe.
	pxeReq, err := http.NewRequest(http.MethodPost, ts.URL+"/api/clients/"+c.ID+"/logs", strings.NewReader("[AGENT] Deploy start: image=NVT.TBI\n"))
	if err != nil {
		t.Fatal(err)
	}
	pxeReq.Header.Set("Content-Type", "text/plain; charset=utf-8")
	pxeReq.Header.Set(contract.HeaderClientLogSource, contract.ClientLogSourcePXE)
	pxeResp, err := http.DefaultClient.Do(pxeReq)
	if err != nil {
		t.Fatal(err)
	}
	pxeResp.Body.Close()
	if pxeResp.StatusCode != http.StatusOK {
		t.Fatalf("POST PXE log during deploying = %d, want 200", pxeResp.StatusCode)
	}

	// Only PXE log present -> GET returns raw PXE log without combined headers.
	getOnlyPXE, err := http.Get(ts.URL + "/api/clients/" + c.ID + "/logs")
	if err != nil {
		t.Fatal(err)
	}
	var onlyPXE contract.ClientLogResponse
	if err := json.NewDecoder(getOnlyPXE.Body).Decode(&onlyPXE); err != nil {
		t.Fatal(err)
	}
	getOnlyPXE.Body.Close()
	if onlyPXE.Log != "[AGENT] Deploy start: image=NVT.TBI\n" {
		t.Fatalf("GET PXE-only log = %q", onlyPXE.Log)
	}

	// Advance to post_install and upload Post-Install log -> both logs must be preserved.
	if err := qm.UpdateProgress(contract.ProgressUpdate{ClientID: c.ID, State: contract.StatePostInstall, ProgressPercent: 99, CurrentStep: "PostInstall"}); err != nil {
		t.Fatal(err)
	}
	piReq, err := http.NewRequest(http.MethodPost, ts.URL+"/api/clients/"+c.ID+"/logs", strings.NewReader("[POSTINSTALL] Driver install elapsed=12.3s\n"))
	if err != nil {
		t.Fatal(err)
	}
	piReq.Header.Set("Content-Type", "text/plain; charset=utf-8")
	piReq.Header.Set(contract.HeaderClientLogSource, contract.ClientLogSourcePostInstall)
	piResp, err := http.DefaultClient.Do(piReq)
	if err != nil {
		t.Fatal(err)
	}
	piResp.Body.Close()
	if piResp.StatusCode != http.StatusOK {
		t.Fatalf("POST Post-Install log = %d, want 200", piResp.StatusCode)
	}

	getBoth, err := http.Get(ts.URL + "/api/clients/" + c.ID + "/logs")
	if err != nil {
		t.Fatal(err)
	}
	var both contract.ClientLogResponse
	if err := json.NewDecoder(getBoth.Body).Decode(&both); err != nil {
		t.Fatal(err)
	}
	getBoth.Body.Close()
	for _, want := range []string{
		"=== [1/2] NHẬT KÝ BUNG ẢNH (PXE CLIENT) ===",
		"[AGENT] Deploy start: image=NVT.TBI",
		"=== [2/2] NHẬT KÝ WINDOWS POST-INSTALL ===",
		"[POSTINSTALL] Driver install elapsed=12.3s",
	} {
		if !strings.Contains(both.Log, want) {
			t.Errorf("combined log missing %q:\n%s", want, both.Log)
		}
	}
}

func TestDriverModelRulesPollClientResolution(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	cfg.PostInstall = contract.PostInstallConfig{
		Enabled: true,
		Hook:    contract.PostInstallHookRunOnce,
		DriverModelRules: []contract.ModelDriverRule{
			{ModelPattern: "OptiPlex 7010", DriverPack: "dell-7010.zip"},
			{ModelPattern: "OptiPlex", DriverPack: "dell-common.zip"},
		},
	}
	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil), Scanner: scanner})

	cMatched := qm.RegisterClient(contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:01",
		Model:    "Dell OptiPlex 7010 SFF",
		Firmware: contract.FirmwareUEFI,
		Disks:    []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"}},
	})
	cUnmatched := qm.RegisterClient(contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:02",
		Model:    "Lenovo ThinkCentre M720",
		Firmware: contract.FirmwareUEFI,
		Disks:    []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"}},
	})
	qm.ApproveAll()

	p1, err := qm.PollClient(cMatched.ID, "http://127.0.0.1:8080")
	if err != nil || p1.Task == nil {
		t.Fatalf("PollClient matched failed: %v", err)
	}
	if !p1.Task.PostInstall.Enabled || p1.Task.PostInstall.DriverPack != "dell-7010.zip" || len(p1.Task.PostInstall.DriverModelRules) != 0 {
		t.Fatalf("expected resolved dell-7010.zip with rules cleared on task, got %+v", p1.Task.PostInstall)
	}

	p2, err := qm.PollClient(cUnmatched.ID, "http://127.0.0.1:8080")
	if err != nil || p2.Task == nil {
		t.Fatalf("PollClient unmatched failed: %v", err)
	}
	if p2.Task.PostInstall.Enabled {
		t.Fatalf("expected PostInstall auto-disabled when no model rule matches and no fallback/other action is configured, got %+v", p2.Task.PostInstall)
	}
}

func TestWebUIEmbedExcludesTests(t *testing.T) {
	if f, err := webui.FS.Open("app.test.js"); err == nil {
		_ = f.Close()
		t.Fatalf("webui.FS must never embed app.test.js")
	}
	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil), Scanner: nil})
	h := NewHTTPHandler(qm, nil, HTTPOptions{HTTPPort: 8080})
	defer h.Close()
	ts := httptest.NewServer(h)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/app.test.js")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /app.test.js = %d, want 404", resp.StatusCode)
	}
}

func TestBootAssetsDoubleSlashNoRedirect(t *testing.T) {
	rootDir := t.TempDir()
	bootDir := filepath.Join(rootDir, "bootassets")
	if err := os.MkdirAll(bootDir, 0o755); err != nil {
		t.Fatalf("mkdir bootassets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "grubx64.efi"), []byte("GRUB-EFI-PAYLOAD"), 0o644); err != nil {
		t.Fatalf("write grubx64.efi: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "secret"), []byte("SECRET"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	scanner := NewScanner(rootDir)
	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil), Scanner: scanner})
	handler := NewHTTPHandler(qm, scanner, HTTPOptions{HTTPPort: 8080})
	defer handler.Close()
	ts := httptest.NewServer(handler)
	defer ts.Close()

	// Disable automatic redirects so a 301 from ServeMux would fail the assertion.
	noRedirClient := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req, err := http.NewRequest(method, ts.URL+"/boot/assets//grubx64.efi", nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		resp, err := noRedirClient.Do(req)
		if err != nil {
			t.Fatalf("%s /boot/assets//grubx64.efi: %v", method, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s /boot/assets//grubx64.efi status = %d, want 200 OK (no 301 redirect)", method, resp.StatusCode)
		}
		if method == http.MethodGet && string(body) != "GRUB-EFI-PAYLOAD" {
			t.Fatalf("body = %q, want GRUB-EFI-PAYLOAD", string(body))
		}
	}

	for _, rawPath := range []string{
		"/boot/assets/..%2fetc/passwd",
		"/boot/assets/../secret",
		"/boot/assets//../secret",
	} {
		req, err := http.NewRequest(http.MethodGet, ts.URL+rawPath, nil)
		if err != nil {
			t.Fatalf("new traversal req %q: %v", rawPath, err)
		}
		resp, err := noRedirClient.Do(req)
		if err != nil {
			t.Fatalf("GET %q: %v", rawPath, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("GET %q status = %d, want 403 or 400", rawPath, resp.StatusCode)
		}
	}
}

func TestFailedClientRetainsErrorAndRetriesOnApprove(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	cfg.MaxConcurrency = 2

	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil), Scanner: scanner})
	reg := contract.ClientRegistration{
		MAC:      "AA:BB:CC:DD:EE:77",
		IP:       "192.168.1.77",
		Model:    "Dell OptiPlex 7010",
		Firmware: contract.FirmwareUEFI,
		Disks: []contract.DiskInfo{
			{Path: "/dev/sda", SizeBytes: 256 * 1024 * 1024 * 1024, Transport: "sata", Removable: false},
		},
	}

	c := qm.RegisterClient(reg)
	if err := qm.ApproveClient(c.ID, contract.ApproveClientRequest{TargetDisk: "", Hostname: ""}); err != nil {
		t.Fatalf("ApproveClient: %v", err)
	}

	poll1, err := qm.PollClient(c.ID, "http://192.168.1.1:8080")
	if err != nil || poll1.Task == nil {
		t.Fatalf("PollClient #1: err=%v task=%v", err, poll1.Task)
	}
	firstTaskID := poll1.Task.TaskID

	// Simulate failure at 2% (e.g. partition command error).
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID:        c.ID,
		State:           contract.StateDeploying,
		ProgressPercent: 2,
		CurrentStep:     "Planning disk partitions",
	}); err != nil {
		t.Fatalf("UpdateProgress 2%%: %v", err)
	}
	const errMsg = `execute partition plan: command "sgdisk --zap-all /dev/sda" failed`
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID:        c.ID,
		State:           contract.StateFailed,
		ProgressPercent: -1,
		SpeedMBps:       -1,
		CurrentStep:     "Failed",
		ErrorMessage:    errMsg,
	}); err != nil {
		t.Fatalf("UpdateProgress failed: %v", err)
	}

	// Subsequent polls and even re-registration must preserve StateFailed + ErrorMessage + ProgressPercent.
	pollFailed, err := qm.PollClient(c.ID, "http://192.168.1.1:8080")
	if err != nil {
		t.Fatalf("PollClient while failed: %v", err)
	}
	if pollFailed.State != contract.StateFailed || pollFailed.Task != nil {
		t.Fatalf("pollFailed = state:%s task:%v, want failed with nil task", pollFailed.State, pollFailed.Task)
	}

	rereg := qm.RegisterClient(reg)
	if rereg.State != contract.StateFailed {
		t.Fatalf("RegisterClient on failed client flipped state to %s, want failed", rereg.State)
	}
	if rereg.ErrorMessage != errMsg {
		t.Fatalf("RegisterClient wiped ErrorMessage: got %q, want %q", rereg.ErrorMessage, errMsg)
	}
	if rereg.ProgressPercent != 2 {
		t.Fatalf("RegisterClient changed ProgressPercent: got %.1f, want 2.0", rereg.ProgressPercent)
	}

	// Clicking Approve on a failed client must cleanly clear error/progress and allocate a new TaskID.
	if err := qm.ApproveClient(c.ID, contract.ApproveClientRequest{TargetDisk: "", Hostname: ""}); err != nil {
		t.Fatalf("ApproveClient retry: %v", err)
	}
	retried, ok := qm.GetClient(c.ID)
	if !ok {
		t.Fatalf("GetClient after retry not found")
	}
	if retried.State != contract.StateDeploying && retried.State != contract.StateQueued {
		t.Fatalf("retried state = %s, want deploying or queued", retried.State)
	}
	if retried.ErrorMessage != "" || retried.ProgressPercent != 0 {
		t.Fatalf("retried client retained stale error/progress: err=%q pct=%.1f", retried.ErrorMessage, retried.ProgressPercent)
	}

	poll2, err := qm.PollClient(c.ID, "http://192.168.1.1:8080")
	if err != nil || poll2.Task == nil {
		t.Fatalf("PollClient retry: err=%v task=%v", err, poll2.Task)
	}
	if poll2.Task.TaskID == firstTaskID {
		t.Fatalf("retry reused stale task ID %q", firstTaskID)
	}
}

func TestConfigSaveAutoDisablesEmptyPostInstall(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil), Scanner: scanner})
	h := NewHTTPHandler(qm, scanner, HTTPOptions{HTTPPort: 8080})
	defer h.Close()

	// 1. Enabled Post-Install with zero items -> 200 OK, auto-disabled to false, other fields saved.
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "win10.wim"
	cfg.MaxConcurrency = 6
	cfg.PostInstall = contract.PostInstallConfig{
		Enabled:     true,
		Hook:        contract.PostInstallHookRunOnce,
		RebootAfter: true,
	}
	body, _ := json.Marshal(cfg)
	req := newAdminTestRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/config with enabled empty post_install: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var saved contract.DeployConfig
	if err := json.NewDecoder(rec.Body).Decode(&saved); err != nil {
		t.Fatalf("decode saved config: %v", err)
	}
	if saved.PostInstall.Enabled {
		t.Fatalf("expected returned post_install.enabled=false after auto-disable")
	}
	if saved.MaxConcurrency != 6 || saved.ImageName != "win10.wim" {
		t.Fatalf("expected other settings to be saved, got concurrency=%d image=%q", saved.MaxConcurrency, saved.ImageName)
	}
	if qm.Config().PostInstall.Enabled {
		t.Fatalf("expected QueueManager config post_install.enabled=false")
	}

	// 2. Invalid fields (bad hook, traversal, non-zip NIC pack, bad model rule) still fail with 400.
	badConfigs := []struct {
		name string
		pi   contract.PostInstallConfig
	}{
		{
			name: "invalid hook",
			pi:   contract.PostInstallConfig{Enabled: true, Hook: "bogus"},
		},
		{
			name: "script traversal",
			pi:   contract.PostInstallConfig{Enabled: true, Scripts: []string{"../evil.ps1"}},
		},
		{
			name: "non-zip nic_driver_pack",
			pi:   contract.PostInstallConfig{Enabled: true, NICDriverPack: "lan-folder"},
		},
		{
			name: "bad model rule traversal",
			pi: contract.PostInstallConfig{
				Enabled: true,
				DriverModelRules: []contract.ModelDriverRule{
					{ModelPattern: "HP 400", DriverPack: "../escape"},
				},
			},
		},
	}
	for _, tc := range badConfigs {
		t.Run(tc.name, func(t *testing.T) {
			bad := contract.DefaultDeployConfig()
			bad.PostInstall = tc.pi
			b, _ := json.Marshal(bad)
			r := newAdminTestRequest(http.MethodPost, "/api/config", bytes.NewReader(b))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s: expected 400 Bad Request, got %d (%s)", tc.name, w.Code, w.Body.String())
			}
		})
	}
}

func TestPruneStaleClientsAndRequeue(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	cfg.MaxConcurrency = 1

	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil), Scanner: scanner})

	var observerCalls int32
	unsub := qm.Subscribe(func() {
		atomic.AddInt32(&observerCalls, 1)
	})
	defer unsub()

	mkReg := func(mac string) contract.ClientRegistration {
		return contract.ClientRegistration{
			MAC:      mac,
			IP:       "192.168.1.50",
			Model:    "Dell OptiPlex 7010",
			Firmware: contract.FirmwareUEFI,
			Disks: []contract.DiskInfo{
				{Path: "/dev/sda", SizeBytes: 256 * 1024 * 1024 * 1024, Transport: "sata", Removable: false},
			},
		}
	}

	// Register clients covering every lifecycle state.
	cDeploying := qm.RegisterClient(mkReg("00:11:22:33:44:01"))
	cPostDeploy := qm.RegisterClient(mkReg("00:11:22:33:44:02"))
	cPostInstall := qm.RegisterClient(mkReg("00:11:22:33:44:03"))
	cCompleted := qm.RegisterClient(mkReg("00:11:22:33:44:04"))
	cPendingStale := qm.RegisterClient(mkReg("00:11:22:33:44:05"))
	cPendingFresh := qm.RegisterClient(mkReg("00:11:22:33:44:06"))
	cQueuedStale := qm.RegisterClient(mkReg("00:11:22:33:44:07"))
	cQueuedFresh := qm.RegisterClient(mkReg("00:11:22:33:44:08"))
	cRejectedStale := qm.RegisterClient(mkReg("00:11:22:33:44:09"))
	cFailedStale := qm.RegisterClient(mkReg("00:11:22:33:44:0a"))

	// Transition clients to their target states.
	if err := qm.ApproveClient(cDeploying.ID, contract.ApproveClientRequest{TargetDisk: "", Hostname: ""}); err != nil {
		t.Fatalf("approve deploying: %v", err)
	}
	if err := qm.ApproveClient(cQueuedStale.ID, contract.ApproveClientRequest{TargetDisk: "", Hostname: ""}); err != nil {
		t.Fatalf("approve queued stale: %v", err)
	}
	if err := qm.ApproveClient(cQueuedFresh.ID, contract.ApproveClientRequest{TargetDisk: "", Hostname: ""}); err != nil {
		t.Fatalf("approve queued fresh: %v", err)
	}
	if err := qm.RejectClient(cRejectedStale.ID); err != nil {
		t.Fatalf("reject stale: %v", err)
	}
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID:     cFailedStale.ID,
		State:        contract.StateFailed,
		ErrorMessage: "disk error",
	}); err != nil {
		t.Fatalf("fail stale: %v", err)
	}
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID: cPostDeploy.ID,
		State:    contract.StatePostDeploy,
	}); err != nil {
		t.Fatalf("post_deploy: %v", err)
	}
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID: cPostInstall.ID,
		State:    contract.StatePostInstall,
	}); err != nil {
		t.Fatalf("post_install: %v", err)
	}
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID: cCompleted.ID,
		State:    contract.StateCompleted,
	}); err != nil {
		t.Fatalf("completed: %v", err)
	}

	// Verify initial queue positions before pruning: cQueuedStale=1, cQueuedFresh=2.
	if st, ok := qm.GetClient(cQueuedStale.ID); !ok || st.QueuePosition != 1 {
		t.Fatalf("cQueuedStale initial QueuePosition = %d (ok=%v), want 1", st.QueuePosition, ok)
	}
	if st, ok := qm.GetClient(cQueuedFresh.ID); !ok || st.QueuePosition != 2 {
		t.Fatalf("cQueuedFresh initial QueuePosition = %d (ok=%v), want 2", st.QueuePosition, ok)
	}

	// Set deterministic timestamps: stale clients last seen 30s ago; fresh clients 5s ago.
	now := time.Now().Add(time.Minute)
	staleTime := now.Add(-30 * time.Second)
	freshTime := now.Add(-5 * time.Second)

	qm.mu.Lock()
	for _, id := range []string{
		cDeploying.ID, cPostDeploy.ID, cPostInstall.ID, cCompleted.ID,
		cPendingStale.ID, cQueuedStale.ID, cRejectedStale.ID, cFailedStale.ID,
	} {
		qm.clients[id].LastSeen = staleTime
	}
	qm.clients[cPendingFresh.ID].LastSeen = freshTime
	qm.clients[cQueuedFresh.ID].LastSeen = freshTime
	qm.mu.Unlock()

	// Non-positive timeout must be a safe no-op.
	if got := qm.PruneStaleClients(now, 0); got != 0 {
		t.Fatalf("PruneStaleClients(0) = %d, want 0", got)
	}

	beforeObs := atomic.LoadInt32(&observerCalls)
	removed := qm.PruneStaleClients(now, DefaultClientStaleTimeout)
	if removed != 4 {
		t.Fatalf("PruneStaleClients removed = %d, want 4 (pending, queued, rejected, failed)", removed)
	}
	if atomic.LoadInt32(&observerCalls) <= beforeObs {
		t.Fatalf("expected SSE observer notification after pruning stale clients")
	}

	// Pruned clients must be gone.
	for _, id := range []string{cPendingStale.ID, cQueuedStale.ID, cRejectedStale.ID, cFailedStale.ID} {
		if _, ok := qm.GetClient(id); ok {
			t.Fatalf("expected stale client %s to be pruned", id)
		}
	}

	// Fresh clients and protected states must remain intact.
	for _, tc := range []struct {
		id    string
		state contract.ClientState
	}{
		{cDeploying.ID, contract.StateDeploying},
		{cPostDeploy.ID, contract.StatePostDeploy},
		{cPostInstall.ID, contract.StatePostInstall},
		{cCompleted.ID, contract.StateCompleted},
		{cPendingFresh.ID, contract.StatePendingApproval},
		{cQueuedFresh.ID, contract.StateQueued},
	} {
		got, ok := qm.GetClient(tc.id)
		if !ok {
			t.Fatalf("expected client %s (%s) to be retained", tc.id, tc.state)
		}
		if got.State != tc.state {
			t.Fatalf("client %s state = %s, want %s", tc.id, got.State, tc.state)
		}
	}

	// Remaining queued client must be compacted to QueuePosition 1.
	if st, _ := qm.GetClient(cQueuedFresh.ID); st.QueuePosition != 1 {
		t.Fatalf("cQueuedFresh QueuePosition after prune = %d, want 1", st.QueuePosition)
	}

	// A pruned client must be able to re-register cleanly when booting PXE again.
	reReg := qm.RegisterClient(mkReg("00:11:22:33:44:05"))
	if reReg.State != contract.StatePendingApproval {
		t.Fatalf("re-registered pruned client state = %s, want pending_approval", reReg.State)
	}
	if _, ok := qm.GetClient(cPendingStale.ID); !ok {
		t.Fatalf("expected re-registered client %s to exist", cPendingStale.ID)
	}

	// StartStaleReaper must exit cleanly on context cancellation.
	reaperCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		qm.StartStaleReaper(reaperCtx, 10*time.Millisecond, DefaultClientStaleTimeout)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("StartStaleReaper did not stop promptly on ctx.Done()")
	}
}

func TestPruneStaleClientsTimesOutOfflineDeployingAndPromotesQueue(t *testing.T) {
	dir := setupTestDataDir(t, true)
	scanner := NewScanner(dir)
	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "NVT.TBI"
	cfg.MaxConcurrency = 1

	qm := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(contract.DHCPModeProxy, cfg, nil),
		Scanner:     scanner,
	})

	var observerCalls int32
	unsub := qm.Subscribe(func() {
		atomic.AddInt32(&observerCalls, 1)
	})
	defer unsub()

	mkReg := func(mac string) contract.ClientRegistration {
		return contract.ClientRegistration{
			MAC:      mac,
			IP:       "192.168.50.10",
			Firmware: contract.FirmwareUEFI,
			Disks:    []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 256 << 30}},
		}
	}

	cDeploying := qm.RegisterClient(mkReg("00:aa:bb:cc:dd:01"))
	cQueued := qm.RegisterClient(mkReg("00:aa:bb:cc:dd:02"))
	cPostDeploy := qm.RegisterClient(mkReg("00:aa:bb:cc:dd:03"))
	cPostInstall := qm.RegisterClient(mkReg("00:aa:bb:cc:dd:04"))
	cCompleted := qm.RegisterClient(mkReg("00:aa:bb:cc:dd:05"))

	if err := qm.ApproveClient(cDeploying.ID, contract.ApproveClientRequest{}); err != nil {
		t.Fatalf("approve deploying: %v", err)
	}
	if err := qm.ApproveClient(cQueued.ID, contract.ApproveClientRequest{}); err != nil {
		t.Fatalf("approve queued: %v", err)
	}
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID: cPostDeploy.ID,
		State:    contract.StatePostDeploy,
	}); err != nil {
		t.Fatalf("set post_deploy: %v", err)
	}
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID: cPostInstall.ID,
		State:    contract.StatePostInstall,
	}); err != nil {
		t.Fatalf("set post_install: %v", err)
	}
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID: cCompleted.ID,
		State:    contract.StateCompleted,
	}); err != nil {
		t.Fatalf("set completed: %v", err)
	}

	// Attach a synthetic active multicast wave to verify it gets cancelled when its only client dies.
	waveCtx, waveCancel := context.WithCancel(context.Background())
	qm.mu.Lock()
	qm.waves.active = &activeMulticastWave{
		id:      "wave-stale-1",
		clients: map[string]bool{cDeploying.ID: true},
		cancel:  waveCancel,
	}
	now := time.Now().Add(2 * time.Minute)
	deadDeployTime := now.Add(-(DefaultDeployStaleTimeout + 10*time.Second))
	freshTime := now.Add(-5 * time.Second)
	qm.clients[cDeploying.ID].LastSeen = deadDeployTime
	qm.clients[cPostDeploy.ID].LastSeen = deadDeployTime
	qm.clients[cPostInstall.ID].LastSeen = deadDeployTime
	qm.clients[cCompleted.ID].LastSeen = deadDeployTime
	qm.clients[cQueued.ID].LastSeen = freshTime
	qm.mu.Unlock()

	beforeObs := atomic.LoadInt32(&observerCalls)
	qm.PruneStaleClients(now, DefaultClientStaleTimeout)

	if atomic.LoadInt32(&observerCalls) <= beforeObs {
		t.Fatalf("expected SSE observer notification after timing out stale deploying clients")
	}

	// Stale deploying and post_deploy clients must transition to failed and release slots.
	for _, id := range []string{cDeploying.ID, cPostDeploy.ID} {
		st, ok := qm.GetClient(id)
		if !ok {
			t.Fatalf("expected timed-out client %s to remain visible briefly in failed state", id)
		}
		if st.State != contract.StateFailed {
			t.Fatalf("timed-out client %s state = %s, want failed", id, st.State)
		}
		if st.SpeedMBps != 0 || st.FinishedAt == nil || st.ErrorMessage == "" {
			t.Fatalf("timed-out client %s missing failure metadata: %+v", id, st)
		}
	}

	// Queued client must be promoted immediately once the active slot is released.
	if st, ok := qm.GetClient(cQueued.ID); !ok || st.State != contract.StateDeploying || st.QueuePosition != 0 {
		t.Fatalf("cQueued after stale deploy timeout = %+v (ok=%v), want deploying at QueuePosition 0", st, ok)
	}

	// Empty multicast wave must be cancelled and cleared.
	select {
	case <-waveCtx.Done():
	default:
		t.Fatalf("expected empty multicast wave context to be cancelled")
	}
	qm.mu.RLock()
	if qm.waves.active != nil {
		qm.mu.RUnlock()
		t.Fatalf("expected qm.waves.active to be nil after all wave clients timed out")
	}
	qm.mu.RUnlock()

	// Post-install and completed clients must remain untouched.
	if st, ok := qm.GetClient(cPostInstall.ID); !ok || st.State != contract.StatePostInstall {
		t.Fatalf("cPostInstall state = %s (ok=%v), want post_install", st.State, ok)
	}
	if st, ok := qm.GetClient(cCompleted.ID); !ok || st.State != contract.StateCompleted {
		t.Fatalf("cCompleted state = %s (ok=%v), want completed", st.State, ok)
	}

	// After one more idle timeout window with no polls, the powered-off failed clients are pruned completely.
	later := now.Add(DefaultClientStaleTimeout + 2*time.Second)
	qm.mu.Lock()
	qm.clients[cQueued.ID].LastSeen = later.Add(-2 * time.Second)
	qm.mu.Unlock()

	removed := qm.PruneStaleClients(later, DefaultClientStaleTimeout)
	if removed != 2 {
		t.Fatalf("second PruneStaleClients removed = %d, want 2", removed)
	}
	for _, id := range []string{cDeploying.ID, cPostDeploy.ID} {
		if _, ok := qm.GetClient(id); ok {
			t.Fatalf("expected permanently offline client %s to be pruned", id)
		}
	}
}

func TestHTTPWingetResolveEndpointAndCache(t *testing.T) {
	var upstreamHits int
	var ghMock *httptest.Server
	ghMock = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		switch r.URL.Path {
		case "/manifests/g/Google/Chrome":
			_, _ = w.Write([]byte(`[{"name":"131.0.0.1","type":"dir"}]`))
		case "/manifests/g/Google/Chrome/131.0.0.1":
			_, _ = fmt.Fprintf(w, `[{"name":"Google.Chrome.installer.yaml","type":"file","download_url":"%s/raw/chrome.yaml"}]`, ghMock.URL)
		case "/raw/chrome.yaml":
			_, _ = w.Write([]byte("InstallerType: msi\nInstallers:\n- Architecture: x64\n  InstallerUrl: https://dl.google.com/chrome64.msi\n  InstallerSha256: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghMock.Close()

	resolver := wingetpkg.NewResolver(ghMock.Client())
	resolver.APIBaseURL = ghMock.URL

	qm := NewQueueManager(QueueOptions{ConfigStore: NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil)})
	h := NewHTTPHandler(qm, nil, HTTPOptions{HTTPPort: 8080, WingetResolver: resolver})
	defer h.Close()
	ts := httptest.NewServer(h)
	defer ts.Close()

	// Invalid ID returns HTTP 400.
	badResp, err := http.Get(ts.URL + contract.RouteWingetResolve + "?id=invalid_no_dot")
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid winget id status = %d, want 400", badResp.StatusCode)
	}

	// Valid ID resolves and caches across multiple lab client calls.
	for i := 0; i < 3; i++ {
		resp, err := http.Get(ts.URL + contract.RouteWingetResolve + "?id=Google.Chrome")
		if err != nil {
			t.Fatal(err)
		}
		var got wingetpkg.ResolvedInstaller
		err = json.NewDecoder(resp.Body).Decode(&got)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("call %d status = %d, want 200", i, resp.StatusCode)
		}
		if got.Version != "131.0.0.1" || got.URL != "https://dl.google.com/chrome64.msi" {
			t.Fatalf("unexpected resolved payload: %+v", got)
		}
	}
	if upstreamHits != 3 {
		t.Fatalf("expected 3 upstream hits total (1 uncached lookup shared by 3 clients), got %d", upstreamHits)
	}
}

func TestValidateCaptureEngineOutputPartclone(t *testing.T) {
	cases := []struct {
		name      string
		engine    contract.EngineType
		raw       string
		wantEng   contract.EngineType
		wantName  string
		wantError bool
	}{
		{"auto img.zst", "", "win11-golden.img.zst", contract.EnginePartclone, "win11-golden.img.zst", false},
		{"auto partclone", "", "win11-golden.partclone", contract.EnginePartclone, "win11-golden.partclone", false},
		{"explicit default ext", contract.EnginePartclone, "win11-golden", contract.EnginePartclone, "win11-golden.img.zst", false},
		{"explicit raw ext", contract.EnginePartclone, "lab.partclone", contract.EnginePartclone, "lab.partclone", false},
		{"reject wim mismatch", contract.EnginePartclone, "win11.wim", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotEng, gotName, err := ValidateCaptureEngineOutput(tc.engine, tc.raw, false)
			if tc.wantError {
				if err == nil {
					t.Fatalf("expected error, got %s %s", gotEng, gotName)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotEng != tc.wantEng || gotName != tc.wantName {
				t.Fatalf("got (%s, %s), want (%s, %s)", gotEng, gotName, tc.wantEng, tc.wantName)
			}
		})
	}
	if got, err := ValidateCaptureOutputName("golden.img.zst"); err != nil || got != "golden.img.zst" {
		t.Fatalf("ValidateCaptureOutputName(.img.zst) = (%q, %v)", got, err)
	}
}
