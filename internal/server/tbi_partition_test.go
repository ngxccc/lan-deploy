package server

import (
	"testing"

	"lan-deploy/internal/contract"
)

func TestTBIPartitionSelectionFlow(t *testing.T) {
	q := NewQueueManager(QueueOptions{})
	status := q.RegisterClient(contract.ClientRegistration{
		MAC:      "52:54:00:12:34:57",
		IP:       "192.168.50.100",
		Firmware: contract.FirmwareUEFI,
	})

	parts := []contract.TBIImagePartition{
		{ID: "0x1", Label: "EFI 200M"},
		{ID: "0x3", Label: "Windows 40G"},
	}
	if err := q.SetClientTBIPartitions(status.ID, parts); err != nil {
		t.Fatalf("SetClientTBIPartitions: %v", err)
	}
	got, ok := q.GetClient(status.ID)
	if !ok || len(got.TBIPartitions) != 2 {
		t.Fatalf("expected 2 stored TBI partitions, got %+v", got)
	}

	if err := q.SelectClientTBIPartition(status.ID, "all"); err != nil {
		t.Fatalf("SelectClientTBIPartition: %v", err)
	}
	poll, err := q.PollClient(status.ID, "http://192.168.50.1:8080")
	if err != nil {
		t.Fatalf("PollClient: %v", err)
	}
	if poll.TBISelectedPartID != "all" {
		t.Fatalf("expected TBISelectedPartID=all, got %q", poll.TBISelectedPartID)
	}
	poll2, err := q.PollClient(status.ID, "http://192.168.50.1:8080")
	if err != nil {
		t.Fatalf("second PollClient: %v", err)
	}
	if poll2.TBISelectedPartID != "" {
		t.Fatalf("expected TBISelectedPartID cleared after first poll, got %q", poll2.TBISelectedPartID)
	}
}
