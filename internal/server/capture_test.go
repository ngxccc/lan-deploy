package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
)

func TestValidateCaptureOutputName(t *testing.T) {
	got, err := ValidateCaptureOutputName("win11-golden")
	if err != nil || got != "win11-golden.wim" {
		t.Fatalf("expected win11-golden.wim, got %q err=%v", got, err)
	}
	got, err = ValidateCaptureOutputName("win10.esd")
	if err != nil || got != "win10.esd" {
		t.Fatalf("expected win10.esd, got %q err=%v", got, err)
	}
	for _, bad := range []string{"", "../evil.wim", `sub\bad.wim`, "foo/bar.wim", "disk.iso"} {
		if _, err := ValidateCaptureOutputName(bad); err == nil {
			t.Fatalf("expected ValidateCaptureOutputName(%q) to fail", bad)
		}
	}
}

func TestPromoteCapturedWIM(t *testing.T) {
	root := t.TempDir()
	capDir := filepath.Join(root, "data", "captures")
	imgDir := filepath.Join(root, "data", "images")
	if err := os.MkdirAll(capDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(capDir, "golden.wim"), []byte("WIMDATA"), 0o644); err != nil {
		t.Fatal(err)
	}

	dst, err := PromoteCapturedWIM(capDir, imgDir, "golden.wim")
	if err != nil {
		t.Fatalf("PromoteCapturedWIM failed: %v", err)
	}
	if dst != filepath.Join(imgDir, "golden.wim") {
		t.Fatalf("unexpected dst: %s", dst)
	}
	if _, err := os.Stat(filepath.Join(capDir, "golden.wim")); !os.IsNotExist(err) {
		t.Fatal("expected source file in captures/ to be removed after promote")
	}

	// Refuse overwriting existing image in images/.
	if err := os.WriteFile(filepath.Join(capDir, "golden.wim"), []byte("NEWDATA"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PromoteCapturedWIM(capDir, imgDir, "golden.wim"); err == nil {
		t.Fatal("expected PromoteCapturedWIM to refuse overwriting existing image")
	}
}

func TestCaptureModeHardSafetyLockAndPromote(t *testing.T) {
	root := t.TempDir()
	imgDir := filepath.Join(root, "data", "images")
	capDir := filepath.Join(root, "data", "captures")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(capDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "existing.wim"), []byte("EXISTING"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "existing.wim"
	cfg.Engine = contract.EngineWimlib
	cfg.AutoApprove = true

	cfgStore := NewConfigStore(contract.DHCPModeStandalone, cfg, nil)
	scanner := NewScanner(root)
	qm := NewQueueManager(QueueOptions{
		ConfigStore: cfgStore,
		Scanner:     scanner,
		ServerIP:    "192.168.50.1",
	})

	// Register a client booted with lan_mode=capture.
	status := qm.RegisterClient(contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:01",
		IP:       "192.168.50.10",
		Mode:     contract.AgentModeCapture,
		Firmware: contract.FirmwareUEFI,
		Disks: []contract.DiskInfo{
			{Path: "/dev/sda", SizeBytes: 256 * 1024 * 1024 * 1024, Transport: "sata"},
		},
	})
	if status.State != contract.StatePendingApproval {
		t.Fatalf("capture-mode client must NEVER auto-approve for deploy; got state=%s", status.State)
	}

	// ApproveClient must hard-reject capture-mode client.
	if err := qm.ApproveClient(status.ID, contract.ApproveClientRequest{}); err == nil || !strings.Contains(err.Error(), "Capture") {
		t.Fatalf("expected ApproveClient to hard-reject capture-mode client, got: %v", err)
	}

	// ApproveAll must skip capture-mode client.
	allRes := qm.ApproveAll()
	if allRes.Approved != 0 || allRes.Skipped != 1 {
		t.Fatalf("expected ApproveAll to skip capture-mode client, got: %+v", allRes)
	}

	// StartCapture dispatches CaptureTask and NEVER DeployTask.
	if _, err := qm.StartCapture(status.ID, contract.StartCaptureRequest{
		OutputName:  "win11-lab",
		Compression: "lzx",
	}, "//192.168.50.1/captures", "lan-deploy-smb", "secret"); err != nil {
		t.Fatalf("StartCapture failed: %v", err)
	}

	poll, err := qm.PollClient(status.ID, "http://192.168.50.1:8080")
	if err != nil {
		t.Fatalf("PollClient failed: %v", err)
	}
	if poll.Task != nil {
		t.Fatalf("capture-mode client must NEVER receive DeployTask, got: %+v", poll.Task)
	}
	if poll.CaptureTask == nil || poll.CaptureTask.OutputName != "win11-lab.wim" || poll.CaptureTask.Compression != "lzx" {
		t.Fatalf("unexpected CaptureTask: %+v", poll.CaptureTask)
	}

	// Simulate agent writing captured .wim to captures/ and reporting StateCompleted.
	if err := os.WriteFile(filepath.Join(capDir, "win11-lab.wim"), []byte("CAPTURED-WIM"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := qm.UpdateProgress(contract.ProgressUpdate{
		ClientID:        status.ID,
		State:           contract.StateCompleted,
		ProgressPercent: 100,
		CurrentStep:     "Done",
	}); err != nil {
		t.Fatalf("UpdateProgress completed failed: %v", err)
	}

	// Verify file was automatically promoted from captures/ to images/.
	if _, err := os.Stat(filepath.Join(imgDir, "win11-lab.wim")); err != nil {
		t.Fatalf("expected win11-lab.wim to be promoted to images/, err=%v", err)
	}
}

func TestValidateCaptureEngineOutput(t *testing.T) {
	if _, _, err := ValidateCaptureEngineOutput(contract.EngineTeraByte, "gold.tbi", false); err == nil {
		t.Fatal("expected error when TeraByte plugin is unavailable")
	}
	if _, _, err := ValidateCaptureEngineOutput("", "gold.tbi", false); err == nil {
		t.Fatal("expected error when inferring TeraByte from .tbi without plugin")
	}
	eng, name, err := ValidateCaptureEngineOutput(contract.EngineTeraByte, "gold", true)
	if err != nil || eng != contract.EngineTeraByte || name != "gold.tbi" {
		t.Fatalf("unexpected result: eng=%q name=%q err=%v", eng, name, err)
	}
	if _, _, err := ValidateCaptureEngineOutput(contract.EngineTeraByte, "gold.wim", true); err == nil {
		t.Fatal("expected extension mismatch error for terabyte + .wim")
	}
	if _, _, err := ValidateCaptureEngineOutput(contract.EngineWimlib, "gold.tbi", true); err == nil {
		t.Fatal("expected extension mismatch error for wimlib + .tbi")
	}
	eng, name, err = ValidateCaptureEngineOutput("", "gold", false)
	if err != nil || eng != contract.EngineWimlib || name != "gold.wim" {
		t.Fatalf("unexpected default wimlib result: eng=%q name=%q err=%v", eng, name, err)
	}
}
