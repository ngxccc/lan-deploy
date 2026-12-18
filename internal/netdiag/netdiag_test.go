package netdiag

import (
	"strings"
	"testing"

	"lan-deploy/internal/mcast"
	"lan-deploy/internal/protocol"
)

func TestComputeAutoMulticastCeilingBps(t *testing.T) {
	// User cap always wins.
	bps, src := ComputeAutoMulticastCeilingBps(1000, []int{100}, "200m")
	if bps != 25000000 || src != "user_cap" {
		t.Fatalf("expected 25000000/user_cap, got %d/%s", bps, src)
	}

	// Auto chooses 80% of lowest speed (100 Mbps -> 10,000,000 B/s = 80 Mbps).
	bps, src = ComputeAutoMulticastCeilingBps(1000, []int{1000, 100}, "")
	if bps != 10000000 || src != "auto_100m" {
		t.Fatalf("expected 10000000/auto_100m, got %d/%s", bps, src)
	}

	// 2.5 Gbps auto ceiling -> 250,000,000 B/s (~2000 Mbps).
	bps, src = ComputeAutoMulticastCeilingBps(2500, []int{2500}, "")
	if bps != 250000000 || src != "auto_2500m" {
		t.Fatalf("expected 250000000/auto_2500m, got %d/%s", bps, src)
	}

	// Unknown speed falls back to default.
	bps, src = ComputeAutoMulticastCeilingBps(0, nil, "")
	if bps != mcast.DefaultMaxBitrateBytesPerSec || src != "default" {
		t.Fatalf("expected default %d, got %d/%s", mcast.DefaultMaxBitrateBytesPerSec, bps, src)
	}
}

func TestEvaluateClientNetworkBottleneckAndWarnings(t *testing.T) {
	// 100 Mbps Half-Duplex client with errors -> network bottleneck + warnings.
	nic := &protocol.NICInfo{
		Name:      "eth0",
		SpeedMbps: 100,
		Duplex:    "half",
		MTU:       1400,
		RXErrors:  7,
	}
	probe := &protocol.ClientNetworkProbe{
		RTTMs:          25.5,
		ThroughputMbps: 72,
	}
	warns, bneck := EvaluateClientNetwork(nic, probe, 9.5, protocol.StateDeploying, "ssd")
	if bneck != "network" {
		t.Fatalf("expected network bottleneck, got %q", bneck)
	}
	if len(warns) < 4 {
		t.Fatalf("expected >=4 warnings for 100M/half/MTU/errors/RTT, got %v", warns)
	}

	// 1 Gbps clean link + fast HTTP probe + slow HDD deploy -> disk bottleneck.
	gigNIC := &protocol.NICInfo{
		Name:      "eth0",
		SpeedMbps: 1000,
		Duplex:    "full",
		MTU:       1500,
		LinkUp:    true,
	}
	gigProbe := &protocol.ClientNetworkProbe{
		RTTMs:          0.4,
		ThroughputMbps: 920,
	}
	warns, bneck = EvaluateClientNetwork(gigNIC, gigProbe, 18.0, protocol.StateDeploying, "hdd")
	if bneck != "disk" {
		t.Fatalf("expected disk bottleneck, got %q", bneck)
	}
	if len(warns) != 0 {
		t.Fatalf("expected 0 warnings for healthy 1G NIC, got %v", warns)
	}

	// 1 Gbps NIC but probe only gets 92 Mbps -> switch/uplink warning.
	uplinkProbe := &protocol.ClientNetworkProbe{
		RTTMs:          0.8,
		ThroughputMbps: 92,
	}
	warns, _ = EvaluateClientNetwork(gigNIC, uplinkProbe, 0, protocol.StatePendingApproval, "ssd")
	foundUplink := false
	for _, w := range warns {
		if strings.Contains(w, "1 Gbps") && strings.Contains(w, "100 Mbps") {
			foundUplink = true
		}
	}
	if !foundUplink {
		t.Fatalf("expected 1G vs 92 Mbps uplink warning, got %v", warns)
	}
}

func TestClassifyMulticastProbe(t *testing.T) {
	srvGig := protocol.ServerNetworkInfo{InterfaceName: "eth0", SpeedMbps: 1000, Duplex: "full", LinkUp: true}

	// Socket error -> unsupported.
	rep := ClassifyMulticastProbe(srvGig, false, "permission denied", nil)
	if rep.Status != "unsupported" {
		t.Fatalf("expected unsupported on socket error, got %s", rep.Status)
	}

	// Clean 1 Gbps clients -> good.
	rep = ClassifyMulticastProbe(srvGig, true, "", []protocol.MulticastProbeClientResult{
		{ClientID: "c1", LinkSpeedMbps: 1000, PacketsSent: 100, PacketsReceived: 100, LossPercent: 0, ThroughputMbps: 780},
		{ClientID: "c2", LinkSpeedMbps: 1000, PacketsSent: 100, PacketsReceived: 100, LossPercent: 0.4, ThroughputMbps: 750},
	})
	if rep.Status != "good" || rep.ReachableClients != 2 {
		t.Fatalf("expected good/2, got %+v", rep)
	}

	// One 100M client -> degraded.
	rep = ClassifyMulticastProbe(srvGig, true, "", []protocol.MulticastProbeClientResult{
		{ClientID: "c1", LinkSpeedMbps: 1000, PacketsSent: 100, PacketsReceived: 100, LossPercent: 0, ThroughputMbps: 780},
		{ClientID: "c2", LinkSpeedMbps: 100, PacketsSent: 100, PacketsReceived: 100, LossPercent: 0.2, ThroughputMbps: 90},
	})
	if rep.Status != "degraded" {
		t.Fatalf("expected degraded when 100M client present, got %+v", rep)
	}

	// Zero reachable -> unsupported.
	rep = ClassifyMulticastProbe(srvGig, true, "", []protocol.MulticastProbeClientResult{
		{ClientID: "c1", LinkSpeedMbps: 1000, Error: "timeout"},
	})
	if rep.Status != "unsupported" || rep.ReachableClients != 0 {
		t.Fatalf("expected unsupported/0, got %+v", rep)
	}
}

