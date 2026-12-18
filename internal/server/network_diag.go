package server

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"lan-deploy/internal/mcast"
	"lan-deploy/internal/netdiag"
	"lan-deploy/internal/protocol"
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
	results    map[string]protocol.MulticastProbeClientResult
	cancel     context.CancelFunc
	allDoneCh  chan struct{}
	closed     bool
}

// SetServerNICOverride overrides local NIC probing for deterministic tests.
func (q *QueueManager) SetServerNICOverride(info *protocol.ServerNetworkInfo) {
	q.mu.Lock()
	if info == nil {
		q.serverNICOverride = nil
	} else {
		cp := *info
		q.serverNICOverride = &cp
	}
	q.mu.Unlock()
}

func (q *QueueManager) getServerNICLocked(forceRefresh bool, fallbackIP, fallbackIface string) protocol.ServerNetworkInfo {
	if q.serverNICOverride != nil {
		return *q.serverNICOverride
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
		return q.serverNICCache
	}
	info := netdiag.ProbeServerNIC(iface, ip)
	q.serverNICCache = info
	q.serverNICCacheAt = time.Now()
	return info
}

func (q *QueueManager) enqueueNetProbeLocked(clientID string) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return
	}
	if q.activeHTTPProbeClient == clientID {
		return
	}
	for _, existing := range q.netProbeQueue {
		if existing == clientID {
			return
		}
	}
	q.netProbeQueue = append(q.netProbeQueue, clientID)
}

func (q *QueueManager) removeFromNetProbeQueueLocked(clientID string) {
	out := q.netProbeQueue[:0]
	for _, id := range q.netProbeQueue {
		if id != clientID {
			out = append(out, id)
		}
	}
	q.netProbeQueue = out
	if q.activeHTTPProbeClient == clientID {
		q.activeHTTPProbeClient = ""
		q.activeHTTPProbeID = ""
		q.activeHTTPProbeSentAt = time.Time{}
	}
}

func (q *QueueManager) nextProbeDirectiveLocked(c *protocol.ClientStatus, serverBaseURL string, now time.Time) *protocol.NetworkProbeDirective {
	if c == nil || c.State != protocol.StatePendingApproval {
		return nil
	}

	// Priority 1: Active on-demand Multicast readiness mini-burst probe.
	if q.activeMCProbe != nil && q.activeMCProbe.clients[c.ID] && !q.activeMCProbe.dispatched[c.ID] {
		q.activeMCProbe.dispatched[c.ID] = true
		return &protocol.NetworkProbeDirective{
			Type:    "multicast",
			ProbeID: q.activeMCProbe.id,
			Multicast: &protocol.MulticastTask{
				SessionID: q.activeMCProbe.id,
				ServerIP:  q.serverIP,
				GroupAddr: q.activeMCProbe.groupAddr,
				PortBase:  q.activeMCProbe.portBase,
			},
		}
	}

	// Priority 2: Queued 1-at-a-time lightweight HTTP probe when no deploy or multicast wave is active.
	if q.activeWave != nil || q.activeMCProbe != nil || q.countActiveLocked() > 0 {
		return nil
	}

	// Reclaim stale HTTP probe slot if the previous client disappeared or changed state.
	if q.activeHTTPProbeClient != "" {
		prev, ok := q.clients[q.activeHTTPProbeClient]
		if !ok || prev.State != protocol.StatePendingApproval || now.Sub(q.activeHTTPProbeSentAt) > httpProbeStaleWait {
			q.activeHTTPProbeClient = ""
			q.activeHTTPProbeID = ""
			q.activeHTTPProbeSentAt = time.Time{}
		}
	}
	if q.activeHTTPProbeClient != "" {
		return nil
	}

	// Pop c.ID directly if it is in the probe queue (eliminates head-of-line delay while preserving 1-at-a-time).
	foundIdx := -1
	for i, id := range q.netProbeQueue {
		if id == c.ID {
			foundIdx = i
			break
		}
	}
	if foundIdx < 0 {
		return nil
	}
	q.netProbeQueue = append(q.netProbeQueue[:foundIdx], q.netProbeQueue[foundIdx+1:]...)

	q.netProbeSeq++
	probeID := fmt.Sprintf("http-probe-%d", q.netProbeSeq)
	q.activeHTTPProbeClient = c.ID
	q.activeHTTPProbeID = probeID
	q.activeHTTPProbeSentAt = now

	base := strings.TrimRight(strings.TrimSpace(serverBaseURL), "/")
	return &protocol.NetworkProbeDirective{
		Type:    "http",
		ProbeID: probeID,
		URL:     base + protocol.RouteNetProbe,
		Bytes:   netdiag.DefaultHTTPProbeBytes,
	}
}

// ReportClientNetProbe records active HTTP RTT & throughput probe metrics reported by a client.
func (q *QueueManager) ReportClientNetProbe(clientID string, probe protocol.ClientNetworkProbe) error {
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
	if q.activeHTTPProbeClient == c.ID {
		q.activeHTTPProbeClient = ""
		q.activeHTTPProbeID = ""
		q.activeHTTPProbeSentAt = time.Time{}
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
	if c.State != protocol.StatePendingApproval {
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
	q.mu.Lock()
	q.getServerNICLocked(true, "", "")
	queued := 0
	for _, id := range q.clientOrder {
		c, ok := q.clients[id]
		if !ok || c.State != protocol.StatePendingApproval {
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

// RefreshStaticMulticastReadiness updates server NIC and socket readiness when no mini-burst has run yet.
func (q *QueueManager) refreshStaticMulticastLocked(srv protocol.ServerNetworkInfo, cfg protocol.DeployConfig) {
	if q.activeMCProbe != nil {
		return
	}
	portBase := cfg.MulticastPortBase
	if portBase <= 0 {
		portBase = mcast.DefaultPortBase
	}
	groupAddr := mcast.GroupAddrForPort(portBase)
	socketOK := true
	socketErr := ""
	if q.multicast != nil {
		if err := q.multicast.CheckSocket(groupAddr, q.serverIP, portBase); err != nil {
			socketOK = false
			socketErr = err.Error()
		}
	}
	if q.mcProbeReport.CheckedAt == nil {
		q.mcProbeReport = netdiag.ClassifyMulticastProbe(srv, socketOK, socketErr, nil)
	} else {
		q.mcProbeReport.SocketOK = socketOK
		q.mcProbeReport.SocketError = socketErr
	}
}

// StartMulticastProbe checks server socket/NIC readiness and, when pending clients exist,
// runs an in-memory ~1.5 MiB LDMC mini-burst test across all pending clients without touching client disks.
func (q *QueueManager) StartMulticastProbe() (protocol.MulticastProbeReport, error) {
	q.mu.Lock()
	if q.activeWave != nil {
		q.mu.Unlock()
		return protocol.MulticastProbeReport{}, errors.New("đang có đợt phát Multicast chạy — chờ hoàn tất trước khi kiểm tra Multicast")
	}
	if q.activeMCProbe != nil {
		rep := cloneMulticastProbeReport(q.mcProbeReport)
		q.mu.Unlock()
		return rep, nil
	}

	cfg := q.configStore.Get()
	srv := q.getServerNICLocked(true, "", "")
	portBase := cfg.MulticastPortBase
	if portBase <= 0 {
		portBase = mcast.DefaultPortBase
	}
	groupAddr := mcast.GroupAddrForPort(portBase)

	socketOK := true
	socketErr := ""
	if q.multicast == nil {
		socketOK = false
		socketErr = "dịch vụ Multicast chưa được khởi tạo"
	} else if err := q.multicast.CheckSocket(groupAddr, q.serverIP, portBase); err != nil {
		socketOK = false
		socketErr = err.Error()
	}

	now := time.Now()
	pendingClients := make([]*protocol.ClientStatus, 0)
	for _, id := range q.clientOrder {
		c, ok := q.clients[id]
		if !ok || c.State != protocol.StatePendingApproval {
			continue
		}
		pendingClients = append(pendingClients, c)
	}

	if !socketOK || len(pendingClients) == 0 {
		report := netdiag.ClassifyMulticastProbe(srv, socketOK, socketErr, nil)
		report.CheckedAt = &now
		q.mcProbeReport = report
		obs := q.snapshotObserversLocked()
		q.mu.Unlock()
		notifyObservers(obs)
		return cloneMulticastProbeReport(report), nil
	}

	q.netProbeSeq++
	probeID := fmt.Sprintf("mc-probe-%d", q.netProbeSeq)
	clientSet := make(map[string]bool, len(pendingClients))
	clientMeta := make(map[string]protocol.MulticastProbeClientResult, len(pendingClients))
	clientSpeeds := make([]int, 0, len(pendingClients))
	for _, c := range pendingClients {
		clientSet[c.ID] = true
		spd := 0
		if c.Registration.NIC != nil {
			spd = c.Registration.NIC.SpeedMbps
			clientSpeeds = append(clientSpeeds, spd)
		}
		clientMeta[c.ID] = protocol.MulticastProbeClientResult{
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
		results:    make(map[string]protocol.MulticastProbeClientResult, len(pendingClients)),
		cancel:     cancel,
		allDoneCh:  make(chan struct{}),
	}
	q.activeMCProbe = probe
	q.mcProbeReport = protocol.MulticastProbeReport{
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
		results := make([]protocol.MulticastProbeClientResult, 0, len(clientMeta))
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
		q.mcProbeReport = report
		if q.activeMCProbe == probe {
			q.activeMCProbe = nil
		}
		doneObs := q.snapshotObserversLocked()
		q.mu.Unlock()
		notifyObservers(doneObs)
	}()

	return cloneMulticastProbeReport(q.mcProbeReport), nil
}

// ReportClientMulticastProbe records a client's result from an active multicast mini-burst probe.
func (q *QueueManager) ReportClientMulticastProbe(clientID string, res protocol.MulticastProbeClientResult) error {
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
	if q.activeMCProbe != nil && (res.ProbeID == "" || res.ProbeID == q.activeMCProbe.id) {
		q.activeMCProbe.results[c.ID] = res
		if len(q.activeMCProbe.results) >= len(q.activeMCProbe.clients) && !q.activeMCProbe.closed {
			q.activeMCProbe.closed = true
			close(q.activeMCProbe.allDoneCh)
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
	if q.activeWave == nil || !q.activeWave.clients[c.ID] {
		q.mu.Unlock()
		return fmt.Errorf("máy trạm %s không nằm trong đợt phát Multicast đang hoạt động", c.ID)
	}
	waveID := q.activeWave.id
	mcSvc := q.multicast
	now := time.Now()
	q.detachClientFromWaveLocked(c.ID)
	c.State = protocol.StateFailed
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
	if q.activeWave == nil || q.activeWave.id != sessionID {
		q.mu.Unlock()
		return
	}
	q.activeWave.stats = st
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()
	notifyObservers(obs)
}

func evaluateClientNetworkLocked(c *protocol.ClientStatus) {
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

func cloneMulticastProbeReport(r protocol.MulticastProbeReport) protocol.MulticastProbeReport {
	out := r
	if r.CheckedAt != nil {
		t := *r.CheckedAt
		out.CheckedAt = &t
	}
	if r.Clients != nil {
		out.Clients = make([]protocol.MulticastProbeClientResult, len(r.Clients))
		copy(out.Clients, r.Clients)
	}
	return out
}
