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
	mu            sync.Mutex
	start         uint32
	end           uint32
	serverIP      uint32
	leaseDuration time.Duration
	now           func() time.Time
	byMAC         map[string]*dhcpLease
	byIP          map[uint32]string
}

func newLeasePool(startIP, endIP, serverIP net.IP, leaseDuration time.Duration) (*leasePool, error) {
	return newLeasePoolWithClock(startIP, endIP, serverIP, leaseDuration, time.Now)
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
			delete(p.byIP, lease.ip)
			delete(p.byMAC, mac)
		}
	}
}

func (p *leasePool) offer(mac string, requestedIP net.IP) (net.IP, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	p.purgeExpiredLocked(now)

	// Reuse existing lease for this MAC if present.
	if existing, ok := p.byMAC[mac]; ok {
		if !existing.committed {
			existing.expiresAt = now.Add(pendingOfferTTL)
		}
		return uint32ToIP(existing.ip), true
	}

	// Honor client's requested IP if valid and available.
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

	// Scan for first available IP in pool.
	for candidate := p.start; candidate <= p.end; candidate++ {
		if candidate == p.serverIP {
			continue
		}
		if _, taken := p.byIP[candidate]; !taken {
			lease := &dhcpLease{
				ip:        candidate,
				mac:       mac,
				expiresAt: now.Add(pendingOfferTTL),
				committed: false,
			}
			p.byMAC[mac] = lease
			p.byIP[candidate] = mac
			return uint32ToIP(candidate), true
		}
		if candidate == 0xFFFFFFFF {
			break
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

	// If MAC previously held a different IP, release the old one.
	if prev, ok := p.byMAC[mac]; ok && prev.ip != target {
		delete(p.byIP, prev.ip)
	}

	lease := &dhcpLease{
		ip:        target,
		mac:       mac,
		expiresAt: now.Add(p.leaseDuration),
		committed: true,
	}
	p.byMAC[mac] = lease
	p.byIP[target] = mac
	return uint32ToIP(target), true
}

func (p *leasePool) release(mac string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if lease, ok := p.byMAC[mac]; ok {
		delete(p.byIP, lease.ip)
		delete(p.byMAC, mac)
	}
}

func (p *leasePool) activeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	p.purgeExpiredLocked(now)
	count := 0
	for _, lease := range p.byMAC {
		if lease.committed {
			count++
		}
	}
	return count
}
