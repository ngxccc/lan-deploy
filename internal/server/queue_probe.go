package server

import (
	"fmt"
	"time"

	"lan-deploy/internal/contract"
)

// probeScheduler owns the serialized HTTP network-probe queue and active
// multicast-probe session state. All methods assume the caller holds QueueManager.mu.
type probeScheduler struct {
	queue            []string
	activeHTTPID     string
	activeHTTPClient string
	activeHTTPSentAt time.Time
	seq              uint64
	mcReport         contract.MulticastProbeReport
	activeMC         *activeMulticastProbe
}

func (p *probeScheduler) enqueueHTTP(clientID string) {
	if p.activeHTTPClient == clientID {
		return
	}
	for _, existing := range p.queue {
		if existing == clientID {
			return
		}
	}
	p.queue = append(p.queue, clientID)
}

func (p *probeScheduler) removeHTTP(clientID string) {
	out := p.queue[:0]
	for _, id := range p.queue {
		if id != clientID {
			out = append(out, id)
		}
	}
	p.queue = out
	if p.activeHTTPClient == clientID {
		p.clearActiveHTTP()
	}
}

func (p *probeScheduler) clearActiveHTTP() {
	p.activeHTTPClient = ""
	p.activeHTTPID = ""
	p.activeHTTPSentAt = time.Time{}
}

func (p *probeScheduler) expireStaleHTTP(now time.Time, staleWait time.Duration, isStillPending func(clientID string) bool) {
	if p.activeHTTPClient == "" {
		return
	}
	if !isStillPending(p.activeHTTPClient) || now.Sub(p.activeHTTPSentAt) > staleWait {
		p.clearActiveHTTP()
	}
}

func (p *probeScheduler) claimNextHTTP(clientID string, now time.Time) (string, bool) {
	if p.activeHTTPClient != "" {
		return "", false
	}
	foundIdx := -1
	for i, id := range p.queue {
		if id == clientID {
			foundIdx = i
			break
		}
	}
	if foundIdx < 0 {
		return "", false
	}
	p.queue = append(p.queue[:foundIdx], p.queue[foundIdx+1:]...)
	p.seq++
	probeID := fmt.Sprintf("http-probe-%d", p.seq)
	p.activeHTTPClient = clientID
	p.activeHTTPID = probeID
	p.activeHTTPSentAt = now
	return probeID, true
}

func (p *probeScheduler) completeHTTP(clientID string) {
	if p.activeHTTPClient == clientID {
		p.clearActiveHTTP()
	}
}

func (p *probeScheduler) nextMulticastProbeID() string {
	p.seq++
	return fmt.Sprintf("mc-probe-%d", p.seq)
}

func (p *probeScheduler) dispatchMCIfPending(clientID, serverIP string) *contract.NetworkProbeDirective {
	if p.activeMC == nil || !p.activeMC.clients[clientID] || p.activeMC.dispatched[clientID] {
		return nil
	}
	p.activeMC.dispatched[clientID] = true
	return &contract.NetworkProbeDirective{
		Type:    "multicast",
		ProbeID: p.activeMC.id,
		Multicast: &contract.MulticastTask{
			SessionID: p.activeMC.id,
			ServerIP:  serverIP,
			GroupAddr: p.activeMC.groupAddr,
			PortBase:  p.activeMC.portBase,
		},
	}
}

func (p *probeScheduler) recordMCResult(clientID string, res contract.MulticastProbeClientResult) bool {
	if p.activeMC == nil || (res.ProbeID != "" && res.ProbeID != p.activeMC.id) {
		return false
	}
	p.activeMC.results[clientID] = res
	if len(p.activeMC.results) >= len(p.activeMC.clients) && !p.activeMC.closed {
		p.activeMC.closed = true
		close(p.activeMC.allDoneCh)
	}
	return true
}
