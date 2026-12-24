package server

import (
	"testing"

	"lan-deploy/internal/contract"
)

func makeCohortClient(id string, speedMbps int) *contract.ClientStatus {
	return &contract.ClientStatus{
		ID: id,
		Registration: contract.ClientRegistration{
			NIC: &contract.NICInfo{SpeedMbps: speedMbps},
		},
	}
}

func TestPartitionMulticastCohort(t *testing.T) {
	t.Run("demotes 100Mbps outlier in 1Gbps lab", func(t *testing.T) {
		batch := []*contract.ClientStatus{
			makeCohortClient("g1", 1000),
			makeCohortClient("g2", 1000),
			makeCohortClient("g3", 1000),
			makeCohortClient("slow1", 100),
		}
		fast, slow := partitionMulticastCohort(batch)
		if len(fast) != 3 || len(slow) != 1 || slow[0].ID != "slow1" {
			t.Fatalf("expected 3 fast + [slow1], got fast=%d slow=%d", len(fast), len(slow))
		}
	})

	t.Run("keeps all clients in multicast when entire room is 100Mbps", func(t *testing.T) {
		batch := []*contract.ClientStatus{
			makeCohortClient("s1", 100),
			makeCohortClient("s2", 100),
			makeCohortClient("s3", 100),
			makeCohortClient("s4", 100),
		}
		fast, slow := partitionMulticastCohort(batch)
		if len(fast) != 4 || len(slow) != 0 {
			t.Fatalf("expected all 4 in fast cohort, got fast=%d slow=%d", len(fast), len(slow))
		}
	})
}
