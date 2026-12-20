package server

import (
	"testing"

	"lan-deploy/internal/contract"
)

func TestRequestClientPower(t *testing.T) {
	qm := NewQueueManager(QueueOptions{ServerIP: "192.168.50.1"})
	c := qm.RegisterClient(contract.ClientRegistration{
		MAC:      "52:54:00:12:34:57",
		IP:       "192.168.50.100",
		Firmware: contract.FirmwareUEFI,
		Mode:     contract.AgentModeCapture,
	})

	if err := qm.RequestClientPower(c.ID, contract.PostAction("invalid")); err == nil {
		t.Fatal("expected error for invalid power action")
	}

	if err := qm.RequestClientPower(c.ID, contract.PostActionReboot); err != nil {
		t.Fatalf("RequestClientPower(reboot) failed: %v", err)
	}

	poll, err := qm.PollClient(c.ID, "http://192.168.50.1:8080")
	if err != nil {
		t.Fatalf("PollClient failed: %v", err)
	}
	if poll.PowerAction != contract.PostActionReboot {
		t.Fatalf("got PowerAction=%q, want %q", poll.PowerAction, contract.PostActionReboot)
	}

	// Second poll must not repeat the one-shot power directive.
	poll2, err := qm.PollClient(c.ID, "http://192.168.50.1:8080")
	if err != nil {
		t.Fatalf("second PollClient failed: %v", err)
	}
	if poll2.PowerAction != "" {
		t.Fatalf("expected empty PowerAction on second poll, got %q", poll2.PowerAction)
	}

	// Re-registering after a stale queued shutdown must clear pendingPower.
	if err := qm.RequestClientPower(c.ID, contract.PostActionShutdown); err != nil {
		t.Fatalf("RequestClientPower(shutdown) failed: %v", err)
	}
	_ = qm.RegisterClient(contract.ClientRegistration{
		MAC:      "52:54:00:12:34:57",
		IP:       "192.168.50.100",
		Firmware: contract.FirmwareUEFI,
		Mode:     contract.AgentModeCapture,
	})
	poll3, err := qm.PollClient(c.ID, "http://192.168.50.1:8080")
	if err != nil {
		t.Fatalf("third PollClient failed: %v", err)
	}
	if poll3.PowerAction != "" {
		t.Fatalf("expected pendingPower cleared on re-register, got %q", poll3.PowerAction)
	}
}
