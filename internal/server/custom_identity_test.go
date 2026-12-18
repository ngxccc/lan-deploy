package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"lan-deploy/internal/protocol"
)

func TestCustomPartitionsCapacityBlockAndPartialApproveAll(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	dir := t.TempDir()
	cfgStore, _, err := OpenConfigStore(filepath.Join(dir, "config.json"), protocol.DHCPModeProxy)
	if err != nil {
		t.Fatalf("OpenConfigStore: %v", err)
	}
	machineStore, err := OpenMachineStore(filepath.Join(dir, "machines.json"))
	if err != nil {
		t.Fatalf("OpenMachineStore: %v", err)
	}
	qm := NewQueueManager(QueueOptions{
		ConfigStore:  cfgStore,
		MachineStore: machineStore,
		Scanner:      NewScanner(dir),
		ServerIP:     "192.168.1.10",
	})

	// Configure global Custom Layout: C=100 GiB, D=80 GiB, E=FillRemaining (needs >= 181 GiB usable)
	cfg := qm.Config()
	cfg.LayoutMode = protocol.LayoutCustom
	cfg.CustomPartitions = []protocol.PartitionSpec{
		{Label: "Windows", SizeGB: 100},
		{Label: "Apps", SizeGB: 80},
		{Label: "Data", FillRemaining: true},
	}
	if err := qm.UpdateConfig(cfg); err != nil {
		t.Fatalf("UpdateConfig custom layout failed: %v", err)
	}

	// Client 1: 500 GiB NVMe -> fits cleanly
	cBig := qm.RegisterClient(protocol.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:01",
		IP:       "192.168.1.101",
		Model:    "Dell OptiPlex 7090",
		Firmware: protocol.FirmwareUEFI,
		Disks: []protocol.DiskInfo{{
			Path:      "/dev/nvme0n1",
			Model:     "WD SN730 500GB",
			SizeBytes: 500 * gib,
			Transport: "nvme",
			MediaType: "ssd",
		}},
	})
	if cBig.CapacityError != "" {
		t.Fatalf("expected 500 GiB client to fit, got CapacityError=%q", cBig.CapacityError)
	}

	// Client 2: 120 GB SSD -> exceeds 181 GiB custom layout -> hard CapacityError!
	cSmall := qm.RegisterClient(protocol.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:02",
		IP:       "192.168.1.102",
		Model:    "HP ProDesk 400",
		Firmware: protocol.FirmwareUEFI,
		Disks: []protocol.DiskInfo{{
			Path:      "/dev/sda",
			Model:     "Kingston A400 120GB",
			SizeBytes: 120 * 1000 * 1000 * 1000,
			Transport: "sata",
			MediaType: "ssd",
		}},
	})
	if cSmall.CapacityError == "" {
		t.Fatal("expected hard CapacityError for 120 GB SSD under 181 GiB custom layout")
	}

	// Direct ApproveClient on cSmall MUST fail hard
	if err := qm.ApproveClient(cSmall.ID, protocol.ApproveClientRequest{TargetDisk: "/dev/sda"}); err == nil {
		t.Fatal("expected ApproveClient to hard-block oversized custom layout")
	}

	// Partial ApproveAll: approves cBig (1), skips cSmall (1) with explicit reason
	res := qm.ApproveAll()
	if res.Approved != 1 || res.Skipped != 1 || len(res.SkippedReasons) != 1 {
		t.Fatalf("expected partial approve {1, 1}, got %+v", res)
	}
	stBig, _ := qm.GetClient(cBig.ID)
	stSmall, _ := qm.GetClient(cSmall.ID)
	if stBig.State != protocol.StateDeploying {
		t.Fatalf("expected cBig deploying, got %s", stBig.State)
	}
	if stSmall.State != protocol.StatePendingApproval {
		t.Fatalf("expected cSmall to remain pending_approval, got %s", stSmall.State)
	}

	// Per-client LayoutOverride on cSmall (C=60 GiB, D=FillRemaining) clears CapacityError and succeeds!
	override := &protocol.ClientLayoutOverride{
		LayoutMode: protocol.LayoutCustom,
		CustomPartitions: []protocol.PartitionSpec{
			{Label: "WinLite", SizeGB: 60},
			{Label: "Data", FillRemaining: true},
		},
	}
	updatedSmall, err := qm.SetClientLayout(cSmall.ID, override)
	if err != nil {
		t.Fatalf("SetClientLayout failed: %v", err)
	}
	if updatedSmall.CapacityError != "" {
		t.Fatalf("expected CapacityError cleared after per-client override, got %q", updatedSmall.CapacityError)
	}
	if err := qm.ApproveClient(cSmall.ID, protocol.ApproveClientRequest{TargetDisk: "/dev/sda"}); err != nil {
		t.Fatalf("ApproveClient after per-client override failed: %v", err)
	}
	poll, err := qm.PollClient(cSmall.ID, "http://192.168.1.10:8080")
	if err != nil || poll.Task == nil {
		t.Fatalf("PollClient failed: %v", err)
	}
	if poll.Task.LayoutMode != protocol.LayoutCustom || len(poll.Task.CustomPartitions) != 2 || poll.Task.CustomPartitions[0].SizeGB != 60 {
		t.Fatalf("PollClient task did not carry per-client custom override: %+v", poll.Task)
	}
}

func TestMachineIdentityPriorityAndUSBUnlockHTTP(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	dir := t.TempDir()
	machineStore, err := OpenMachineStore(filepath.Join(dir, "machines.json"))
	if err != nil {
		t.Fatalf("OpenMachineStore: %v", err)
	}
	scanner := NewScanner(dir)
	qm := NewQueueManager(QueueOptions{
		MachineStore: machineStore,
		Scanner:      scanner,
		ServerIP:     "192.168.1.10",
	})
	handler := NewHTTPHandler(qm, scanner, HTTPOptions{ServerIP: "192.168.1.10", HTTPPort: 8080})
	defer handler.Close()

	// 1. Register with ExistingHostname + USB-only disk + raw PCI GPU ID
	c := qm.RegisterClient(protocol.ClientRegistration{
		MAC:              "11:22:33:44:55:66",
		IP:               "192.168.1.105",
		Model:            "Lenovo ThinkCentre M720",
		AssetTag:         "TAG-09",
		ExistingHostname: "OLD-LAB-05",
		Firmware:         protocol.FirmwareUEFI,
		GPUs:             []protocol.GPUInfo{{VendorID: "8086", DeviceID: "3e92"}},
		Disks: []protocol.DiskInfo{{
			Path:      "/dev/sdb",
			Model:     "SanDisk USB SSD",
			SizeBytes: 256 * gib,
			Transport: "usb",
			Removable: true,
		}},
	})
	if c.ShortCode != ".105" {
		t.Fatalf("expected ShortCode .105, got %q", c.ShortCode)
	}
	if c.DisplayName != "OLD-LAB-05" {
		t.Fatalf("expected DisplayName from ExistingHostname, got %q", c.DisplayName)
	}
	if len(c.Registration.GPUs) != 1 || c.Registration.GPUs[0].Name != "Intel UHD Graphics 630" {
		t.Fatalf("expected server-side GPU name resolution, got %+v", c.Registration.GPUs)
	}

	// 2. Update identity via HTTP POST /api/clients/{id}/identity
	body, _ := json.Marshal(protocol.MachineIdentity{
		Label:           "Phòng 3 - Máy 05",
		DefaultHostname: "P3-M05",
		Notes:           "Bàn đầu dãy A",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/clients/"+c.ID+"/identity", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("identity POST status = %d: %s", rec.Code, rec.Body.String())
	}
	var updated protocol.ClientStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode identity response: %v", err)
	}
	if updated.DisplayName != "Phòng 3 - Máy 05" || updated.AssignedHostname != "P3-M05" {
		t.Fatalf("unexpected identity update result: display=%q host=%q", updated.DisplayName, updated.AssignedHostname)
	}

	// 3. Approving USB disk without allow_removable_disk fails (400)
	approveBody, _ := json.Marshal(protocol.ApproveClientRequest{
		TargetDisk:         "/dev/sdb",
		AllowRemovableDisk: false,
	})
	req2 := httptest.NewRequest(http.MethodPost, "/api/clients/"+c.ID+"/approve", bytes.NewReader(approveBody))
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when approving USB without confirmation, got %d", rec2.Code)
	}

	// 4. Approving USB disk WITH allow_removable_disk=true succeeds (200)
	approveBodyOK, _ := json.Marshal(protocol.ApproveClientRequest{
		TargetDisk:         "/dev/sdb",
		AllowRemovableDisk: true,
	})
	req3 := httptest.NewRequest(http.MethodPost, "/api/clients/"+c.ID+"/approve", bytes.NewReader(approveBodyOK))
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 when approving USB with confirmation, got %d: %s", rec3.Code, rec3.Body.String())
	}
}
