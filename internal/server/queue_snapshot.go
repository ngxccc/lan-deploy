package server

import (
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/netdiag"
)

// Snapshot builds a complete ServerSnapshot safe for JSON marshaling and SSE broadcasting.
func (q *QueueManager) Snapshot(serverIP, ifaceName string, httpPort int, pxeActive bool) contract.ServerSnapshot {
	cfg := q.configStore.Masked()
	dhcpMode := q.configStore.Mode()
	configPersisted, configRestored := q.configStore.Status()

	q.mu.RLock()
	activeSlots := q.countActiveLocked()
	maxSlots := cfg.MaxConcurrency
	clients := make([]contract.ClientStatus, 0, len(q.clientOrder))
	for _, id := range q.clientOrder {
		if c, ok := q.clients[id]; ok {
			clients = append(clients, cloneClientStatus(c))
		}
	}
	waitingCount := 0
	for _, id := range q.waitQueue {
		if c, ok := q.clients[id]; ok && c.State == contract.StateQueued {
			waitingCount++
		}
	}

	var mcStatus contract.MulticastStatus
	mcStatus.WaitingClients = waitingCount
	mcStatus.LastError = q.waves.lastErr
	if q.waves.active != nil {
		mcStatus.Active = true
		mcStatus.SessionID = q.waves.active.id
		mcStatus.ImageName = q.waves.active.imageName
		mcStatus.PortBase = q.waves.active.portBase
		st := q.waves.active.stats
		mcStatus.SpeedMBps = st.SpeedMBps
		mcStatus.TargetBitrateMbps = st.TargetBitrateMbps
		mcStatus.CeilingBitrateMbps = st.CeilingBitrateMbps
		mcStatus.AdaptiveEnabled = st.AdaptiveEnabled
		mcStatus.RetransmitRatePct = st.RetransmitRatePct
		mcStatus.Retransmissions = st.Retransmissions
		mcStatus.BytesSent = st.BytesSent
		mcStatus.TotalBytes = st.TotalBytes
		mcStatus.EvictedClients = st.EvictedReceivers
		mcStatus.TopNackClientID = st.TopNackPeerID
		mcStatus.TopNackCount = st.TopNackCount
		if st.TopNackPeerID != "" {
			if offender, ok := q.clients[st.TopNackPeerID]; ok {
				mcStatus.TopNackClientName = resolveClientDisplayName(offender)
			} else {
				mcStatus.TopNackClientName = st.TopNackPeerID
			}
		}
		for id := range q.waves.active.clients {
			if c, ok := q.clients[id]; ok && (c.State == contract.StateDeploying || c.State == contract.StatePostDeploy) {
				mcStatus.ActiveClients++
			}
		}
	}

	// Compute live network health telemetry.
	var totalSpeedMBps float64
	if q.waves.active != nil && q.waves.active.stats.SpeedMBps > 0 {
		totalSpeedMBps += q.waves.active.stats.SpeedMBps
	}
	for _, c := range q.clients {
		if c.State == contract.StateDeploying && c.SpeedMBps > 0 {
			// Avoid double-counting multicast receivers when wave sender already reports aggregate speed.
			if q.waves.active != nil && q.waves.active.clients[c.ID] && q.waves.active.stats.SpeedMBps > 0 {
				continue
			}
			totalSpeedMBps += c.SpeedMBps
		}
	}
	throttled := q.concurrencyThrottled
	throttleReason := q.concurrencyThrottleReason
	activeProbeID := q.probes.activeHTTPClient
	mcProbeCopy := cloneMulticastProbeReport(q.probes.mcReport)
	scanner := q.scanner
	smbDet := q.smbDetector
	mcAdapter := q.multicast
	q.mu.RUnlock()

	// Refresh server NIC & static multicast check under write lock if cache expired.
	q.mu.Lock()
	srvNIC := q.getServerNICLocked(false, serverIP, ifaceName)
	q.refreshStaticMulticastLocked(srvNIC, cfg)
	mcProbeCopy = cloneMulticastProbeReport(q.probes.mcReport)
	q.mu.Unlock()

	images := []contract.ImageFile{}
	winpeISOs := []string{}
	plugins := []contract.PluginStatus{}
	postInstall := contract.PostInstallCatalog{
		Drivers:       []contract.PostInstallItem{},
		Tools:         []contract.PostInstallItem{},
		Scripts:       []contract.PostInstallItem{},
		BuiltinTasks:  contract.BuiltinPostInstallTasks(),
		WingetPresets: contract.BuiltinWingetPresets(),
	}
	imagesDir := ""
	if scanner != nil {
		images = scanner.ScanImages()
		winpeISOs = scanner.ScanWinPEISOs()
		plugins = scanner.ScanPlugins()
		postInstall = scanner.ScanPostInstall()
		imagesDir = scanner.ImagesDir()
	}

	var smbInfo contract.SMBDetectionInfo
	if smbDet != nil {
		smbInfo = smbDet.Detect(serverIP, imagesDir)
		if scanner != nil {
			capturesDir := scanner.CapturesDir()
			smbInfo.CapturesDir = capturesDir
			smbInfo.CapturesDetectedURL, _ = smbDet.DetectDir(serverIP, capturesDir)
		}
	}

	if mcAdapter != nil {
		binPath, avail, notes := mcAdapter.Status()
		mcStatus.Available = avail
		mcStatus.BinaryPath = binPath
		mcStatus.Notes = notes
	}

	return contract.ServerSnapshot{
		DHCPMode:      dhcpMode,
		ServerIP:      serverIP,
		InterfaceName: ifaceName,
		HTTPPort:      httpPort,
		PXEActive:     pxeActive,
		Config:        cfg,
		Images:        images,
		WinPEISOs:     winpeISOs,
		Plugins:       plugins,
		PostInstall:   postInstall,
		Clients:       clients,
		ActiveSlots:   activeSlots,
		MaxSlots:      maxSlots,
		SMBDetection:  smbInfo,
		Multicast:     mcStatus,
		Network: func() contract.NetworkHealthSnapshot {
			var utilPct float64
			if srvNIC.SpeedMbps > 0 && totalSpeedMBps > 0 {
				utilPct = (totalSpeedMBps * 8.0 / float64(srvNIC.SpeedMbps)) * 100.0
				if utilPct > 100 {
					utilPct = 100
				}
			}
			alerts := netdiag.EvaluateServerAlerts(srvNIC, mcProbeCopy, mcStatus, clients, throttled, throttleReason)
			return contract.NetworkHealthSnapshot{
				Server:                    srvNIC,
				AutoTuneEnabled:           cfg.NetworkAutoTune,
				TotalThroughputMBps:       totalSpeedMBps,
				LinkUtilizationPct:        utilPct,
				ConcurrencyThrottled:      throttled,
				ConcurrencyThrottleReason: throttleReason,
				ActiveProbeClientID:       activeProbeID,
				MulticastProbe:            mcProbeCopy,
				Alerts:                    alerts,
			}
		}(),
		ConfigPersisted: configPersisted,
		ConfigRestored:  configRestored,
		ServerTime:      time.Now(),
	}
}
