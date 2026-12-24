package pxe

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

const (
	defaultLeaseSec = 3600
	pendingOfferTTL = 60 * time.Second
)

type dhcpLease struct {
	ip        uint32
	mac       string
	expiresAt time.Time
	committed bool
}

// leasePool manages an in-memory IPv4 lease pool for Standalone DHCP mode with an injectable clock.
type leasePool struct {
	mu             sync.Mutex
	start          uint32
	end            uint32
	nextCandidate  uint32
	serverIP       uint32
	leaseDuration  time.Duration
	now            func() time.Time
	lastPurge      time.Time
	committedCount int
	byMAC          map[string]*dhcpLease
	byIP           map[uint32]string
}

func newLeasePool(startIP, endIP, serverIP net.IP) (*leasePool, error) {
	return newLeasePoolWithClock(startIP, endIP, serverIP, time.Duration(defaultLeaseSec)*time.Second, time.Now)
}

func newLeasePoolWithClock(
	startIP, endIP, serverIP net.IP,
	leaseDuration time.Duration,
	nowFn func() time.Time,
) (*leasePool, error) {
	s4 := startIP.To4()
	e4 := endIP.To4()
	if s4 == nil || e4 == nil {
		return nil, errors.New("valid IPv4 PoolStart and PoolEnd are required")
	}
	start := ipToUint32(s4)
	end := ipToUint32(e4)
	if start > end {
		return nil, fmt.Errorf("PoolStart (%s) must be <= PoolEnd (%s)", s4.String(), e4.String())
	}
	var srv uint32
	if srv4 := serverIP.To4(); srv4 != nil {
		srv = ipToUint32(srv4)
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &leasePool{
		start:         start,
		end:           end,
		nextCandidate: start,
		serverIP:      srv,
		leaseDuration: leaseDuration,
		now:           nowFn,
		byMAC:         make(map[string]*dhcpLease),
		byIP:          make(map[uint32]string),
	}, nil
}

func (p *leasePool) purgeExpiredLocked(now time.Time) {
	for mac, lease := range p.byMAC {
		if !now.Before(lease.expiresAt) {
			if lease.committed {
				p.committedCount--
			}
			delete(p.byIP, lease.ip)
			delete(p.byMAC, mac)
		}
	}
	p.lastPurge = now
}

func (p *leasePool) maybePurgeExpiredLocked(now time.Time) {
	if p.lastPurge.IsZero() || now.Sub(p.lastPurge) >= time.Second || now.Before(p.lastPurge) {
		p.purgeExpiredLocked(now)
	}
}

func (p *leasePool) advanceCandidate(cur uint32) uint32 {
	if cur >= p.end || cur == 0xFFFFFFFF {
		return p.start
	}
	return cur + 1
}

func (p *leasePool) offer(mac string, requestedIP net.IP) (net.IP, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	p.maybePurgeExpiredLocked(now)

	if existing, ok := p.byMAC[mac]; ok {
		if !now.Before(existing.expiresAt) {
			p.purgeExpiredLocked(now)
		}
	}
	if existing, ok := p.byMAC[mac]; ok {
		if !existing.committed {
			existing.expiresAt = now.Add(pendingOfferTTL)
		}
		return uint32ToIP(existing.ip), true
	}

	if req4 := requestedIP.To4(); req4 != nil {
		reqU := ipToUint32(req4)
		if reqU >= p.start && reqU <= p.end && reqU != p.serverIP {
			if owner, taken := p.byIP[reqU]; !taken || owner == mac {
				lease := &dhcpLease{
					ip:        reqU,
					mac:       mac,
					expiresAt: now.Add(pendingOfferTTL),
					committed: false,
				}
				p.byMAC[mac] = lease
				p.byIP[reqU] = mac
				return uint32ToIP(reqU), true
			}
		}
	}

	poolSize := uint64(p.end) - uint64(p.start) + 1
	for pass := 0; pass < 2; pass++ {
		candidate := p.nextCandidate
		for checked := uint64(0); checked < poolSize; checked++ {
			if candidate != p.serverIP {
				if _, taken := p.byIP[candidate]; !taken {
					lease := &dhcpLease{
						ip:        candidate,
						mac:       mac,
						expiresAt: now.Add(pendingOfferTTL),
						committed: false,
					}
					p.byMAC[mac] = lease
					p.byIP[candidate] = mac
					p.nextCandidate = p.advanceCandidate(candidate)
					return uint32ToIP(candidate), true
				}
			}
			candidate = p.advanceCandidate(candidate)
		}
		if pass == 0 {
			p.purgeExpiredLocked(now)
		}
	}

	return nil, false
}

func (p *leasePool) commit(mac string, requestedIP net.IP) (net.IP, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	p.purgeExpiredLocked(now)

	var target uint32
	if req4 := requestedIP.To4(); req4 != nil && !req4.Equal(net.IPv4zero) {
		target = ipToUint32(req4)
	} else if existing, ok := p.byMAC[mac]; ok {
		target = existing.ip
	} else {
		return nil, false
	}

	if target < p.start || target > p.end || target == p.serverIP {
		return nil, false
	}

	if owner, taken := p.byIP[target]; taken && owner != mac {
		return nil, false
	}

	wasCommitted := false
	if prev, ok := p.byMAC[mac]; ok {
		wasCommitted = prev.committed
		if prev.ip != target {
			delete(p.byIP, prev.ip)
		}
	}

	lease := &dhcpLease{
		ip:        target,
		mac:       mac,
		expiresAt: now.Add(p.leaseDuration),
		committed: true,
	}
	p.byMAC[mac] = lease
	p.byIP[target] = mac
	if !wasCommitted {
		p.committedCount++
	}
	return uint32ToIP(target), true
}

func (p *leasePool) release(mac string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if lease, ok := p.byMAC[mac]; ok {
		if lease.committed {
			p.committedCount--
		}
		delete(p.byIP, lease.ip)
		delete(p.byMAC, mac)
	}
}

func (p *leasePool) activeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	p.purgeExpiredLocked(now)
	return p.committedCount
}
