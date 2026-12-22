package server

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/mcast"
	"lan-deploy/internal/netdiag"
)

const (
	serverNICCacheTTL  = 5 * time.Second
	httpProbeStaleWait = 15 * time.Second
)

type activeMulticastProbe struct {
	id         string
	portBase   int
	groupAddr  string
	clients    map[string]bool
	dispatched map[string]bool
	results    map[string]contract.MulticastProbeClientResult
	cancel     context.CancelFunc
	allDoneCh  chan struct{}
	closed     bool
}

// SetServerNICOverride overrides local NIC probing for deterministic tests.
func (q *QueueManager) SetServerNICOverride(info *contract.ServerNetworkInfo) {
	q.mu.Lock()
	if info == nil {
		q.serverNICOverride = nil
	} else {
		cp := *info
		q.serverNICOverride = &cp
	}
	q.mu.Unlock()
}

// cachedServerNICLocked returns the active NIC override or cached NIC telemetry without performing I/O.
// If the cache is empty or expired, it kicks off a single-flight asynchronous refresh outside q.mu.
func (q *QueueManager) cachedServerNICLocked() contract.ServerNetworkInfo {
	if q.serverNICOverride != nil {
		return *q.serverNICOverride
	}
	if (q.serverNICCacheAt.IsZero() || time.Since(q.serverNICCacheAt) >= serverNICCacheTTL) && !q.serverNICRefreshing {
		q.serverNICRefreshing = true
		ip := strings.TrimSpace(q.serverIP)
		iface := strings.TrimSpace(q.ifaceName)
		go q.refreshServerNICAsync(iface, ip)
	}
	return q.serverNICCache
}

func (q *QueueManager) refreshServerNICAsync(iface, ip string) {
	info := netdiag.ProbeServerNIC(iface, ip)
	q.mu.Lock()
	q.serverNICRefreshing = false
	if q.serverNICOverride == nil {
		q.serverNICCache = info
		q.serverNICCacheAt = time.Now()
	}
	q.mu.Unlock()
}

// getServerNIC returns server NIC telemetry, probing the OS outside q.mu when the cache is expired.
func (q *QueueManager) getServerNIC(forceRefresh bool, fallbackIP, fallbackIface string) contract.ServerNetworkInfo {
	q.mu.RLock()
	if q.serverNICOverride != nil {
		info := *q.serverNICOverride
		q.mu.RUnlock()
		return info
	}
	ip := strings.TrimSpace(q.serverIP)
	if ip == "" {
		ip = strings.TrimSpace(fallbackIP)
	}
	iface := strings.TrimSpace(q.ifaceName)
	if iface == "" {
		iface = strings.TrimSpace(fallbackIface)
	}
	if !forceRefresh && !q.serverNICCacheAt.IsZero() && time.Since(q.serverNICCacheAt) < serverNICCacheTTL {
		info := q.serverNICCache
		q.mu.RUnlock()
		return info
	}
	q.mu.RUnlock()

	info := netdiag.ProbeServerNIC(iface, ip)

	q.mu.Lock()
	if q.serverNICOverride != nil {
		override := *q.serverNICOverride
		q.mu.Unlock()
		return override
	}
	q.serverNICCache = info
	q.serverNICCacheAt = time.Now()
	q.mu.Unlock()
	return info
}

func (q *QueueManager) enqueueNetProbeLocked(clientID string) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return
	}
	if q.probes.activeHTTPClient == clientID {
		return
	}
	for _, existing := range q.probes.queue {
		if existing == clientID {
			return
		}
	}
	q.probes.queue = append(q.probes.queue, clientID)
}

func (q *QueueManager) removeFromNetProbeQueueLocked(clientID string) {
	out := q.probes.queue[:0]
	for _, id := range q.probes.queue {
		if id != clientID {
			out = append(out, id)
		}
	}
	q.probes.queue = out
	if q.probes.activeHTTPClient == clientID {
		q.probes.activeHTTPClient = ""
		q.probes.activeHTTPID = ""
		q.probes.activeHTTPSentAt = time.Time{}
	}
}

func (q *QueueManager) nextProbeDirectiveLocked(c *contract.ClientStatus, serverBaseURL string, now time.Time) *contract.NetworkProbeDirective {
	if c == nil || c.State != contract.StatePendingApproval {
		return nil
	}

	// Priority 1: Active on-demand Multicast readiness mini-burst probe.
	if q.probes.activeMC != nil && q.probes.activeMC.clients[c.ID] && !q.probes.activeMC.dispatched[c.ID] {
		q.probes.activeMC.dispatched[c.ID] = true
		return &contract.NetworkProbeDirective{
			Type:    "multicast",
			ProbeID: q.probes.activeMC.id,
			Multicast: &contract.MulticastTask{
				SessionID: q.probes.activeMC.id,
				ServerIP:  q.serverIP,
				GroupAddr: q.probes.activeMC.groupAddr,
				PortBase:  q.probes.activeMC.portBase,
			},
		}
	}

	// Priority 2: Queued 1-at-a-time lightweight HTTP probe when no deploy or multicast wave is active.
	if q.waves.active != nil || q.probes.activeMC != nil || q.countActiveLocked() > 0 {
		return nil
	}

	// Reclaim stale HTTP probe slot if the previous client disappeared or changed state.
	if q.probes.activeHTTPClient != "" {
		prev, ok := q.clients[q.probes.activeHTTPClient]
		if !ok || prev.State != contract.StatePendingApproval || now.Sub(q.probes.activeHTTPSentAt) > httpProbeStaleWait {
			q.probes.activeHTTPClient = ""
			q.probes.activeHTTPID = ""
			q.probes.activeHTTPSentAt = time.Time{}
		}
	}
	if q.probes.activeHTTPClient != "" {
		return nil
	}

	// Pop c.ID directly if it is in the probe queue (eliminates head-of-line delay while preserving 1-at-a-time).
	foundIdx := -1
	for i, id := range q.probes.queue {
		if id == c.ID {
			foundIdx = i
			break
		}
	}
	if foundIdx < 0 {
		return nil
	}
	q.probes.queue = append(q.probes.queue[:foundIdx], q.probes.queue[foundIdx+1:]...)

	q.probes.seq++
	probeID := fmt.Sprintf("http-probe-%d", q.probes.seq)
	q.probes.activeHTTPClient = c.ID
	q.probes.activeHTTPID = probeID
	q.probes.activeHTTPSentAt = now

	base := strings.TrimRight(strings.TrimSpace(serverBaseURL), "/")
	return &contract.NetworkProbeDirective{
		Type:    "http",
		ProbeID: probeID,
		URL:     base + contract.RouteNetProbe,
		Bytes:   netdiag.DefaultHTTPProbeBytes,
	}
}

// ReportClientNetProbe records active HTTP RTT & throughput probe metrics reported by a client.
func (q *QueueManager) ReportClientNetProbe(clientID string, probe contract.ClientNetworkProbe) error {
	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	if probe.MeasuredAt.IsZero() {
		probe.MeasuredAt = time.Now()
	}
	cp := probe
	c.NetworkProbe = &cp
	c.LastSeen = time.Now()
	if q.probes.activeHTTPClient == c.ID {
		q.probes.activeHTTPClient = ""
		q.probes.activeHTTPID = ""
		q.probes.activeHTTPSentAt = time.Time{}
	}
	evaluateClientNetworkLocked(c)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return nil
}

// TriggerClientNetProbe queues a single pending client for an immediate sequential HTTP probe.
func (q *QueueManager) TriggerClientNetProbe(clientID string) error {
	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	if c.State != contract.StatePendingApproval {
		q.mu.Unlock()
		return fmt.Errorf("chỉ có thể đo đường truyền khi máy trạm đang ở trạng thái chờ duyệt (%s)", c.State)
	}
	q.enqueueNetProbeLocked(c.ID)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return nil
}

// TriggerAllNetProbes queues all pending clients for sequential HTTP probing and refreshes server NIC info.
func (q *QueueManager) TriggerAllNetProbes() int {
	q.getServerNIC(true, "", "")

	q.mu.Lock()
	queued := 0
	for _, id := range q.clientOrder {
		c, ok := q.clients[id]
		if !ok || c.State != contract.StatePendingApproval {
			continue
		}
		q.enqueueNetProbeLocked(c.ID)
		queued++
	}
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return queued
}

// refreshStaticMulticast checks multicast socket readiness outside q.mu and commits the result
// if no active mini-burst probe is running, returning a safe snapshot copy.
func (q *QueueManager) refreshStaticMulticast(srv contract.ServerNetworkInfo, cfg contract.DeployConfig) contract.MulticastProbeReport {
	q.mu.RLock()
	if q.probes.activeMC != nil {
		rep := cloneMulticastProbeReport(q.probes.mcReport)
		q.mu.RUnlock()
		return rep
	}
	mcSvc := q.multicast
	serverIP := q.serverIP
	q.mu.RUnlock()

	portBase := cfg.MulticastPortBase
	if portBase <= 0 {
		portBase = mcast.DefaultPortBase
	}
	groupAddr := mcast.GroupAddrForPort(portBase)
	socketOK := true
	socketErr := ""
	if mcSvc != nil {
		if err := mcSvc.CheckSocket(groupAddr, serverIP, portBase); err != nil {
			socketOK = false
			socketErr = err.Error()
		}
	}

	q.mu.Lock()
	if q.probes.activeMC == nil {
		if q.probes.mcReport.CheckedAt == nil {
			q.probes.mcReport = netdiag.ClassifyMulticastProbe(srv, socketOK, socketErr, nil)
		} else {
			q.probes.mcReport.SocketOK = socketOK
			q.probes.mcReport.SocketError = socketErr
		}
	}
	rep := cloneMulticastProbeReport(q.probes.mcReport)
	q.mu.Unlock()
	return rep
}

// StartMulticastProbe checks server socket/NIC readiness and, when pending clients exist,
// runs an in-memory ~1.5 MiB LDMC mini-burst test across all pending clients without touching client disks.
func (q *QueueManager) StartMulticastProbe() (contract.MulticastProbeReport, error) {
	q.mu.RLock()
	if q.waves.active != nil {
		q.mu.RUnlock()
		return contract.MulticastProbeReport{}, errors.New("đang có đợt phát Multicast chạy — chờ hoàn tất trước khi kiểm tra Multicast")
	}
	if q.probes.activeMC != nil {
		rep := cloneMulticastProbeReport(q.probes.mcReport)
		q.mu.RUnlock()
		return rep, nil
	}
	mcSvcCheck := q.multicast
	serverIPCheck := q.serverIP
	q.mu.RUnlock()

	cfg := q.configStore.Get()
	srv := q.getServerNIC(true, "", "")
	portBase := cfg.MulticastPortBase
	if portBase <= 0 {
		portBase = mcast.DefaultPortBase
	}
	groupAddr := mcast.GroupAddrForPort(portBase)

	socketOK := true
	socketErr := ""
	if mcSvcCheck == nil {
		socketOK = false
		socketErr = "dịch vụ Multicast chưa được khởi tạo"
	} else if err := mcSvcCheck.CheckSocket(groupAddr, serverIPCheck, portBase); err != nil {
		socketOK = false
		socketErr = err.Error()
	}

	q.mu.Lock()
	if q.waves.active != nil {
		q.mu.Unlock()
		return contract.MulticastProbeReport{}, errors.New("đang có đợt phát Multicast chạy — chờ hoàn tất trước khi kiểm tra Multicast")
	}
	if q.probes.activeMC != nil {
		rep := cloneMulticastProbeReport(q.probes.mcReport)
		q.mu.Unlock()
		return rep, nil
	}

	now := time.Now()
	pendingClients := make([]*contract.ClientStatus, 0)
	for _, id := range q.clientOrder {
		c, ok := q.clients[id]
		if !ok || c.State != contract.StatePendingApproval {
			continue
		}
		pendingClients = append(pendingClients, c)
	}

	if !socketOK || len(pendingClients) == 0 {
		report := netdiag.ClassifyMulticastProbe(srv, socketOK, socketErr, nil)
		report.CheckedAt = &now
		q.probes.mcReport = report
		obs := q.snapshotObserversLocked()
		q.mu.Unlock()
		notifyObservers(obs)
		return cloneMulticastProbeReport(report), nil
	}

	q.probes.seq++
	probeID := fmt.Sprintf("mc-probe-%d", q.probes.seq)
	clientSet := make(map[string]bool, len(pendingClients))
	clientMeta := make(map[string]contract.MulticastProbeClientResult, len(pendingClients))
	clientSpeeds := make([]int, 0, len(pendingClients))
	for _, c := range pendingClients {
		clientSet[c.ID] = true
		spd := 0
		if c.Registration.NIC != nil {
			spd = c.Registration.NIC.SpeedMbps
			clientSpeeds = append(clientSpeeds, spd)
		}
		clientMeta[c.ID] = contract.MulticastProbeClientResult{
			ProbeID:       probeID,
			ClientID:      c.ID,
			DisplayName:   resolveClientDisplayName(c),
			LinkSpeedMbps: spd,
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	probe := &activeMulticastProbe{
		id:         probeID,
		portBase:   portBase,
		groupAddr:  groupAddr,
		clients:    clientSet,
		dispatched: make(map[string]bool, len(pendingClients)),
		results:    make(map[string]contract.MulticastProbeClientResult, len(pendingClients)),
		cancel:     cancel,
		allDoneCh:  make(chan struct{}),
	}
	q.probes.activeMC = probe
	q.probes.mcReport = contract.MulticastProbeReport{
		Status:       "running",
		SocketOK:     true,
		TotalClients: len(pendingClients),
		Summary:      fmt.Sprintf("Đang kiểm tra Multicast với %d máy trạm đang chờ...", len(pendingClients)),
	}
	mcSvc := q.multicast
	serverIP := q.serverIP
	ifaceName := q.ifaceName
	ceilingBps, _ := netdiag.ComputeAutoMulticastCeilingBps(srv.SpeedMbps, clientSpeeds, cfg.MulticastMaxBitrate)
	// Cap probe burst rate to 500 Mbps so mini-burst runs cleanly (~25-150ms) without starving control polls.
	if ceilingBps > 62500000 {
		ceilingBps = 62500000
	}
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()
	notifyObservers(obs)

	go func() {
		defer cancel()
		senderCfg := mcast.SenderConfig{
			SessionID:                 probeID,
			GroupAddr:                 groupAddr,
			ServerIP:                  serverIP,
			InterfaceName:             ifaceName,
			PortBase:                  portBase,
			MinReceivers:              len(pendingClients),
			MinWait:                   250 * time.Millisecond,
			MaxWait:                   5 * time.Second,
			InitialBitrateBytesPerSec: ceilingBps,
			AckTimeout:                200 * time.Millisecond,
			MaxBlockRetries:           12,
			MaxSilentRounds:           8,
		}
		_, runErr := mcSvc.RunProbeWave(ctx, senderCfg, netdiag.DefaultMulticastProbeBytes)

		// Give receivers a short grace window to POST their probe reports.
		grace := time.NewTimer(1500 * time.Millisecond)
		select {
		case <-probe.allDoneCh:
		case <-grace.C:
		}
		grace.Stop()

		q.mu.Lock()
		results := make([]contract.MulticastProbeClientResult, 0, len(clientMeta))
		for id, baseMeta := range clientMeta {
			if reported, ok := probe.results[id]; ok {
				if reported.DisplayName == "" {
					reported.DisplayName = baseMeta.DisplayName
				}
				if reported.LinkSpeedMbps == 0 {
					reported.LinkSpeedMbps = baseMeta.LinkSpeedMbps
				}
				results = append(results, reported)
			} else {
				baseMeta.Error = "không nhận được gói Multicast (timeout / có thể bị chặn bởi switch hoặc firewall)"
				if runErr != nil {
					baseMeta.Error = runErr.Error()
				}
				baseMeta.LossPercent = 100
				results = append(results, baseMeta)
			}
		}
		sort.Slice(results, func(i, j int) bool {
			return results[i].ClientID < results[j].ClientID
		})
		finishedAt := time.Now()
		report := netdiag.ClassifyMulticastProbe(srv, true, "", results)
		report.CheckedAt = &finishedAt
		q.probes.mcReport = report
		if q.probes.activeMC == probe {
			q.probes.activeMC = nil
		}
		doneObs := q.snapshotObserversLocked()
		q.mu.Unlock()
		notifyObservers(doneObs)
	}()

	return cloneMulticastProbeReport(q.probes.mcReport), nil
}

// ReportClientMulticastProbe records a client's result from an active multicast mini-burst probe.
func (q *QueueManager) ReportClientMulticastProbe(clientID string, res contract.MulticastProbeClientResult) error {
	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	c.LastSeen = time.Now()
	res.ClientID = c.ID
	if res.DisplayName == "" {
		res.DisplayName = resolveClientDisplayName(c)
	}
	if res.LinkSpeedMbps == 0 && c.Registration.NIC != nil {
		res.LinkSpeedMbps = c.Registration.NIC.SpeedMbps
	}
	if q.probes.activeMC != nil && (res.ProbeID == "" || res.ProbeID == q.probes.activeMC.id) {
		q.probes.activeMC.results[c.ID] = res
		if len(q.probes.activeMC.results) >= len(q.probes.activeMC.clients) && !q.probes.activeMC.closed {
			q.probes.activeMC.closed = true
			close(q.probes.activeMC.allDoneCh)
		}
	}
	q.mu.Unlock()
	return nil
}

// KickMulticastClient removes a slow/noisy client from the active multicast wave and marks it failed
// so the admin can retry it via Unicast without disrupting healthy receivers.
func (q *QueueManager) KickMulticastClient(clientID string) error {
	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	if q.waves.active == nil || !q.waves.active.clients[c.ID] {
		q.mu.Unlock()
		return fmt.Errorf("máy trạm %s không nằm trong đợt phát Multicast đang hoạt động", c.ID)
	}
	waveID := q.waves.active.id
	mcSvc := q.multicast
	now := time.Now()
	q.detachClientFromWaveLocked(c.ID)
	c.State = contract.StateFailed
	c.SpeedMBps = 0
	c.QueuePosition = 0
	c.MulticastKicked = true
	c.CurrentStep = "Đã loại khỏi đợt Multicast"
	c.ErrorMessage = "Đã loại khỏi đợt Multicast theo yêu cầu (máy chậm/mất gói cao) — có thể bấm Bung lại qua Unicast."
	c.FinishedAt = &now
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	if mcSvc != nil {
		mcSvc.KickReceiver(waveID, c.ID, "quản trị viên đã loại khỏi đợt Multicast do chậm hoặc mất gói cao")
	}
	notifyObservers(obs)
	return nil
}

func (q *QueueManager) updateMulticastWaveStats(sessionID string, st mcast.SenderStats) {
	q.mu.Lock()
	if q.waves.active == nil || q.waves.active.id != sessionID {
		q.mu.Unlock()
		return
	}
	q.waves.active.stats = st
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()
	notifyObservers(obs)
}

func evaluateClientNetworkLocked(c *contract.ClientStatus) {
	if c == nil {
		return
	}
	diskMedia := ""
	if c.TargetDisk != "" {
		if d, ok := findDiskByPath(c.Registration.Disks, c.TargetDisk); ok {
			diskMedia = d.MediaType
		}
	}
	warns, bneck := netdiag.EvaluateClientNetwork(c.Registration.NIC, c.NetworkProbe, c.SpeedMBps, c.State, diskMedia)
	c.NetworkWarnings = warns
	c.Bottleneck = bneck
}

func cloneMulticastProbeReport(r contract.MulticastProbeReport) contract.MulticastProbeReport {
	out := r
	if r.CheckedAt != nil {
		t := *r.CheckedAt
		out.CheckedAt = &t
	}
	if r.Clients != nil {
		out.Clients = make([]contract.MulticastProbeClientResult, len(r.Clients))
		copy(out.Clients, r.Clients)
	}
	return out
}
