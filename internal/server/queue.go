package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
	"lan-deploy/internal/hostops"
	"lan-deploy/internal/netdiag"
)

var (
	errClientTerminal        = errors.New("client already in terminal state")
	errClientNotFound        = errors.New("client not found")
	errClientLogInvalidState = errors.New("client state does not accept post-install logs")
)

const (
	// DefaultClientStaleTimeout is how long a live-polling PXE client may go
	// without heartbeating before being removed from the dashboard.
	DefaultClientStaleTimeout = 15 * time.Second
	// DefaultDeployStaleTimeout is how long an active deploying or post-deploy PXE
	// client may go without sending progress or heartbeat updates before being
	// marked failed and releasing its concurrency slot (e.g. after power loss).
	DefaultDeployStaleTimeout = 60 * time.Second
	// DefaultClientReapInterval is how often the background stale-client reaper runs.
	DefaultClientReapInterval = 5 * time.Second
)

// QueueOptions configures all dependencies of QueueManager at construction time.
type QueueOptions struct {
	ConfigStore   *ConfigStore
	MachineStore  *MachineStore
	Scanner       *Scanner
	SMBDetector   *SMBDetector
	Multicast     *NativeMulticastService
	LogStore      *PostInstallLogStore
	ServerIP      string
	InterfaceName string
}

// QueueManager manages registered PXE clients, the Approve-to-Deploy Safety Gate,
// the Smart Concurrency Queue, and single-lock Multicast wave coordination.
type QueueManager struct {
	mu           sync.RWMutex
	configStore  *ConfigStore
	machineStore *MachineStore
	scanner      *Scanner
	smbDetector  *SMBDetector
	multicast    *NativeMulticastService
	logStore     *PostInstallLogStore
	serverIP     string
	ifaceName    string

	clients      map[string]*contract.ClientStatus
	clientOrder  []string
	waitQueue    []string
	clientTasks  map[string]string                // clientID -> current TaskID
	captureTasks map[string]*contract.CaptureTask // clientID -> active CaptureTask
	pendingPower        map[string]contract.PostAction // clientID -> queued remote reboot/shutdown
	pendingTBISelection map[string]string              // clientID -> selected .tbi partition ID or "all"
	waves               waveState
	nextHostSeq  int
	taskSeq      uint64
	anonClientID uint64

	serverNICCache            contract.ServerNetworkInfo
	serverNICCacheAt          time.Time
	serverNICOverride         *contract.ServerNetworkInfo
	probes                    probeScheduler
	concurrencyThrottled      bool
	concurrencyThrottleReason string

	observerSeq uint64
	observers   map[uint64]func()
}

// NewQueueManager creates a thread-safe QueueManager with all dependencies wired upfront.
func NewQueueManager(opts QueueOptions) *QueueManager {
	cfgStore := opts.ConfigStore
	if cfgStore == nil {
		cfgStore = NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil)
	}
	machineStore := opts.MachineStore
	if machineStore == nil {
		machineStore = NewMachineStore(nil)
	}
	smbDet := opts.SMBDetector
	if smbDet == nil {
		smbDet = NewSMBDetector()
	}
	mcSvc := opts.Multicast
	if mcSvc == nil {
		mcSvc = NewNativeMulticastService(nil, nil)
	}
	logStore := opts.LogStore
	if logStore == nil {
		logStore = NewPostInstallLogStore(deploy.MaxPostInstallLogBytes)
	}

	return &QueueManager{
		configStore:  cfgStore,
		machineStore: machineStore,
		scanner:      opts.Scanner,
		smbDetector:  smbDet,
		multicast:    mcSvc,
		logStore:     logStore,
		serverIP:     strings.TrimSpace(opts.ServerIP),
		ifaceName:    strings.TrimSpace(opts.InterfaceName),
		clients:      make(map[string]*contract.ClientStatus),
		clientOrder:  make([]string, 0),
		waitQueue:    make([]string, 0),
		clientTasks:  make(map[string]string),
		captureTasks: make(map[string]*contract.CaptureTask),
		pendingPower:        make(map[string]contract.PostAction),
		pendingTBISelection: make(map[string]string),
		waves:               newWaveState(),
		nextHostSeq:  cfgStore.Get().HostnameStartNum,
		observers:    make(map[uint64]func()),
	}
}

// Subscribe registers an observer invoked after queue/config mutations (outside internal locks).
// Call the returned unsubscribe function to detach the observer cleanly.
func (q *QueueManager) Subscribe(fn func()) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	q.mu.Lock()
	q.observerSeq++
	id := q.observerSeq
	q.observers[id] = fn
	q.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			delete(q.observers, id)
			q.mu.Unlock()
		})
	}
}

func (q *QueueManager) snapshotObserversLocked() []func() {
	if len(q.observers) == 0 {
		return nil
	}
	out := make([]func(), 0, len(q.observers))
	for _, fn := range q.observers {
		out = append(out, fn)
	}
	return out
}

func notifyObservers(obs []func()) {
	for _, fn := range obs {
		fn()
	}
}

// DHCPMode returns the active DHCP operating mode.
func (q *QueueManager) DHCPMode() contract.DHCPMode {
	return q.configStore.Mode()
}

// Config returns a copy of the active DeployConfig (including persisted SMB credentials for internal callers).
func (q *QueueManager) Config() contract.DeployConfig {
	return q.configStore.Get()
}

// MaskedConfig returns a copy of DeployConfig safe for Web UI REST/SSE responses with SMBPassword redacted.
func (q *QueueManager) MaskedConfig() contract.DeployConfig {
	return q.configStore.Masked()
}

// InvalidateSMBDetection clears the cached SMB share discovery state on the queue manager.
func (q *QueueManager) InvalidateSMBDetection() {
	if q != nil && q.smbDetector != nil {
		q.smbDetector.Invalidate()
	}
}

// UpdateConfig validates, atomically persists, and applies new deployment settings.
// In ProxyDHCP mode, enabling AutoApprove is strictly rejected.
func (q *QueueManager) UpdateConfig(cfg contract.DeployConfig) error {
	prev, committed, err := q.configStore.Update(cfg, q.scanner)
	if err != nil {
		return err
	}

	if committed.SMBShareURL != "" {
		if fwErr := hostops.EnsureSMBFirewallRule(context.Background()); fwErr != nil {
			log.Printf("[SMB] Không mở được Firewall TCP 445 cho SMB: %v", fwErr)
		}
	}

	imgSize := q.resolveImageSize(committed.ImageName)
	q.mu.Lock()
	if committed.HostnameStartNum != prev.HostnameStartNum {
		q.nextHostSeq = committed.HostnameStartNum
	}
	for _, c := range q.clients {
		if c.State == contract.StatePendingApproval || c.State == contract.StateQueued || c.State == contract.StateFailed {
			evaluateClientDiskAndWarnings(c, committed, imgSize)
		}
	}
	pending := q.scheduleLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return nil
}

// RegisterClient registers or refreshes a PXE-booted client and evaluates the safety gate.
func (q *QueueManager) RegisterClient(reg contract.ClientRegistration) contract.ClientStatus {
	q.mu.Lock()

	cfg := q.configStore.Get()
	mode := q.configStore.Mode()
	now := time.Now()
	enriched := enrichRegistration(reg)

	id := normalizeClientID(enriched.MAC)
	if id == "" {
		q.anonClientID++
		if strings.TrimSpace(enriched.IP) != "" {
			id = "ip-" + strings.ReplaceAll(strings.TrimSpace(enriched.IP), ".", "-")
		} else {
			id = fmt.Sprintf("client-%d", q.anonClientID)
		}
	}

	internalDisks := deploy.SelectInternalDisks(enriched.Disks)
	selectedDisk := ""
	if len(internalDisks) > 0 {
		selectedDisk = internalDisks[0].Path
	}

	imgSize := q.resolveImageSize(cfg.ImageName)

	existing, exists := q.clients[id]
	delete(q.pendingPower, id)
	delete(q.pendingTBISelection, id)
	if exists && (existing.State == contract.StateQueued || existing.State == contract.StateDeploying || existing.State == contract.StatePostDeploy || existing.State == contract.StatePostInstall || existing.State == contract.StateFailed) {
		// Preserve active/queued/failed lifecycle so errors stay visible until operator retries; refresh hardware/heartbeat metadata.
		existing.Registration = enriched
		existing.LastSeen = now
		if existing.TargetDisk == "" {
			existing.TargetDisk = selectedDisk
		}
		q.applyIdentityLocked(existing)
		evaluateClientDiskAndWarnings(existing, cfg, imgSize)
		evaluateClientNetworkLocked(existing)
		out := cloneClientStatus(existing)
		obs := q.snapshotObserversLocked()
		q.mu.Unlock()
		notifyObservers(obs)
		return out
	}

	var status *contract.ClientStatus
	if exists {
		status = existing
		status.Registration = enriched
		status.LastSeen = now
		status.State = contract.StatePendingApproval
		status.QueuePosition = 0
		status.ProgressPercent = 0
		status.SpeedMBps = 0
		status.ErrorMessage = ""
		status.StartedAt = nil
		status.FinishedAt = nil
		status.HasPostInstallLog = false
		status.PostInstallLogUpdatedAt = nil
		status.AllowRemovableDisk = false
		q.logStore.Delete(status.ID)
		q.detachClientFromWaveLocked(status.ID)
		if status.TargetDisk == "" || !diskExists(internalDisks, status.TargetDisk) {
			status.TargetDisk = selectedDisk
		}
		status.CurrentStep = "Đang chờ quản trị viên duyệt"
	} else {
		status = &contract.ClientStatus{
			ID:           id,
			Registration: enriched,
			State:        contract.StatePendingApproval,
			TargetDisk:   selectedDisk,
			CurrentStep:  "Đang chờ quản trị viên duyệt",
			FirstSeen:    now,
			LastSeen:     now,
		}
		q.clients[id] = status
		q.clientOrder = append(q.clientOrder, id)
	}

	q.applyIdentityLocked(status)
	if strings.TrimSpace(status.AssignedHostname) == "" && status.DefaultHostname != "" {
		status.AssignedHostname = status.DefaultHostname
	}
	evaluateClientDiskAndWarnings(status, cfg, imgSize)
	evaluateClientNetworkLocked(status)

	var pending *pendingWaveLaunch
	// Safety Gate: ONLY auto-approve when Standalone DHCP + AutoApprove enabled + internal disk found + no capacity error + selected image ready.
	if enriched.Mode == contract.AgentModeCapture {
		status.CurrentStep = "Sẵn sàng Capture Windows (.wim)"
	}

	if enriched.Mode != contract.AgentModeCapture &&
		mode == contract.DHCPModeStandalone &&
		cfg.AutoApprove &&
		len(internalDisks) > 0 &&
		status.CapacityError == "" &&
		q.isSelectedImageReadyLocked(cfg) {
		q.enqueueApprovedLocked(status, status.TargetDisk, "", cfg)
		pending = q.scheduleLocked()
	} else if status.State == contract.StatePendingApproval && status.NetworkProbe == nil {
		q.enqueueNetProbeLocked(status.ID)
	}

	out := cloneClientStatus(status)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return out
}

// SetClientIdentity persists a human-readable label, default NetBIOS hostname, and notes for a client's MAC.
func (q *QueueManager) SetClientIdentity(clientID string, identity contract.MachineIdentity) (contract.ClientStatus, error) {
	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return contract.ClientStatus{}, fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	key := normalizeClientID(c.Registration.MAC)
	if key == "" {
		key = c.ID
	}
	saved, err := q.machineStore.Set(key, identity)
	if err != nil {
		q.mu.Unlock()
		return contract.ClientStatus{}, err
	}

	q.applyIdentityLocked(c)
	if c.State == contract.StatePendingApproval || c.State == contract.StateRejected || c.State == contract.StateFailed {
		if saved.DefaultHostname != "" {
			c.AssignedHostname = saved.DefaultHostname
		}
	}

	out := cloneClientStatus(c)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return out, nil
}

// SetClientLayout saves or clears a per-client partition layout override prior to deployment.
func (q *QueueManager) SetClientLayout(clientID string, ov *contract.ClientLayoutOverride) (contract.ClientStatus, error) {
	if ov != nil {
		if err := contract.ValidateLayoutOverride(ov); err != nil {
			return contract.ClientStatus{}, err
		}
	}

	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return contract.ClientStatus{}, fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	if c.State != contract.StatePendingApproval && c.State != contract.StateRejected && c.State != contract.StateFailed {
		q.mu.Unlock()
		return contract.ClientStatus{}, fmt.Errorf("chỉ có thể đổi bố cục phân vùng khi máy trạm đang chờ duyệt hoặc lỗi (hiện tại: %s)", c.State)
	}

	if ov == nil {
		c.LayoutOverride = nil
	} else {
		cp := contract.CloneLayoutOverride(ov)
		if cp.LayoutMode == contract.LayoutCustom {
			cp.CustomPartitions = contract.NormalizeCustomPartitions(cp.CustomPartitions)
		}
		c.LayoutOverride = cp
	}

	cfg := q.configStore.Get()
	imgSize := q.resolveImageSize(cfg.ImageName)
	evaluateClientDiskAndWarnings(c, cfg, imgSize)

	out := cloneClientStatus(c)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return out, nil
}

// ApproveClient validates target disk, USB safety unlock, and capacity before moving a client into the queue.
func (q *QueueManager) ApproveClient(clientID string, req contract.ApproveClientRequest) error {
	if err := contract.ValidateNetBIOSHostname(req.Hostname); err != nil {
		return err
	}
	if req.LayoutOverride != nil {
		if err := contract.ValidateLayoutOverride(req.LayoutOverride); err != nil {
			return err
		}
	}

	q.mu.Lock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}

	if c.Registration.Mode == contract.AgentModeCapture {
		q.mu.Unlock()
		return fmt.Errorf("máy trạm %s đang ở chế độ Capture (lan_mode=capture), tuyệt đối không thể nhận lệnh bung ảnh Deploy", c.ID)
	}
	if c.State != contract.StatePendingApproval && c.State != contract.StateRejected && c.State != contract.StateFailed {
		q.mu.Unlock()
		return fmt.Errorf("máy trạm %s đang ở trạng thái %s, không thể duyệt lại", c.ID, c.State)
	}

	diskPath := strings.TrimSpace(req.TargetDisk)
	if diskPath == "" {
		diskPath = c.TargetDisk
	}
	if diskPath == "" {
		q.mu.Unlock()
		return fmt.Errorf("máy trạm %s chưa có ổ cứng gắn trong hợp lệ để bung ảnh", c.ID)
	}

	diskObj, found := findDiskByPath(c.Registration.Disks, diskPath)
	if !found {
		q.mu.Unlock()
		return fmt.Errorf("ổ đĩa %s không tồn tại trên máy trạm %s", diskPath, c.ID)
	}

	cfg := q.configStore.Get()
	imgSize := q.resolveImageSize(cfg.ImageName)

	effectiveOverride := c.LayoutOverride
	if req.LayoutOverride != nil {
		cp := contract.CloneLayoutOverride(req.LayoutOverride)
		if cp.LayoutMode == contract.LayoutCustom {
			cp.CustomPartitions = contract.NormalizeCustomPartitions(cp.CustomPartitions)
		}
		effectiveOverride = cp
	}
	mode, cSize, customParts := resolveEffectiveLayout(effectiveOverride, cfg)

	assess := deploy.AssessDiskPlan(deploy.PartitionPlanRequest{
		Disk:               diskObj,
		Firmware:           c.Registration.Firmware,
		LayoutMode:         mode,
		CSizeGB:            cSize,
		CustomPartitions:   customParts,
		AllowScaleDown:     cfg.AllowScaleDown,
		AllowRemovableDisk: req.AllowRemovableDisk,
		ImageSizeBytes:     imgSize,
	})
	if assess.BlockingError != "" {
		q.mu.Unlock()
		return errors.New(assess.BlockingError)
	}

	c.TargetDisk = diskPath
	c.AllowRemovableDisk = req.AllowRemovableDisk
	c.ForceUnicast = req.ForceUnicast
	c.MulticastKicked = false
	if req.LayoutOverride != nil {
		c.LayoutOverride = effectiveOverride
	}
	evaluateClientDiskAndWarnings(c, cfg, imgSize)
	evaluateClientNetworkLocked(c)
	q.removeFromNetProbeQueueLocked(c.ID)

	q.enqueueApprovedLocked(c, diskPath, req.Hostname, cfg)
	pending := q.scheduleLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return nil
}

// ApproveAll performs partial approval: valid pending clients enter the queue while clients
// failing capacity or removable-disk safety checks remain pending with explicit reasons.
func (q *QueueManager) ApproveAll() contract.ApproveAllResult {
	q.mu.Lock()

	cfg := q.configStore.Get()
	imgSize := q.resolveImageSize(cfg.ImageName)
	res := contract.ApproveAllResult{}

	for _, id := range q.clientOrder {
		c, ok := q.clients[id]
		if !ok || c.State != contract.StatePendingApproval {
			continue
		}
		if c.Registration.Mode == contract.AgentModeCapture {
			res.Skipped++
			if res.SkippedReasons == nil {
				res.SkippedReasons = make(map[string]string)
			}
			label := c.DisplayName
			if label == "" {
				label = c.ID
			}
			res.SkippedReasons[label] = "đang ở chế độ Capture (lan_mode=capture)"
			continue
		}
		evaluateClientDiskAndWarnings(c, cfg, imgSize)
		if strings.TrimSpace(c.TargetDisk) == "" || c.CapacityError != "" {
			res.Skipped++
			if res.SkippedReasons == nil {
				res.SkippedReasons = make(map[string]string)
			}
			label := c.DisplayName
			if label == "" {
				label = c.ID
			}
			reason := c.CapacityError
			if reason == "" {
				reason = "chưa có ổ cứng gắn trong hợp lệ"
			}
			res.SkippedReasons[label] = reason
			continue
		}
		q.enqueueApprovedLocked(c, c.TargetDisk, "", cfg)
		res.Approved++
	}

	var pending *pendingWaveLaunch
	var obs []func()
	if res.Approved > 0 {
		pending = q.scheduleLocked()
		obs = q.snapshotObserversLocked()
	}
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return res
}

// RejectClient rejects a client and frees any queue/active slot it held.
func (q *QueueManager) RejectClient(clientID string) error {
	q.mu.Lock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}

	now := time.Now()
	c.State = contract.StateRejected
	c.QueuePosition = 0
	c.CurrentStep = "Đã từ chối"
	c.FinishedAt = &now
	q.detachClientFromWaveLocked(c.ID)
	q.removeFromWaitQueueLocked(c.ID)
	pending := q.scheduleLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return nil
}

// CancelClient cancels a queued or active deployment and immediately promotes the next waiting client.
func (q *QueueManager) CancelClient(clientID string) error {
	q.mu.Lock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}

	now := time.Now()
	c.State = contract.StateFailed
	c.QueuePosition = 0
	c.SpeedMBps = 0
	c.CurrentStep = "Đã hủy bởi quản trị viên"
	c.ErrorMessage = "Tác vụ đã bị hủy thủ công"
	c.FinishedAt = &now
	q.detachClientFromWaveLocked(c.ID)
	q.removeFromWaitQueueLocked(c.ID)
	pending := q.scheduleLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return nil
}

// RequestClientPower queues a remote reboot or shutdown directive for an idle polling client.
func (q *QueueManager) RequestClientPower(clientID string, action contract.PostAction) error {
	if action != contract.PostActionReboot && action != contract.PostActionShutdown {
		return fmt.Errorf("hành động nguồn không hợp lệ: %s", action)
	}

	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}

	switch c.State {
	case contract.StatePendingApproval, contract.StateQueued, contract.StateFailed:
	default:
		q.mu.Unlock()
		return fmt.Errorf("chỉ có thể khởi động lại hoặc tắt máy khi đang chờ duyệt, trong hàng đợi, hoặc lỗi (hiện tại: %s)", c.State)
	}

	q.pendingPower[c.ID] = action
	if action == contract.PostActionReboot {
		c.CurrentStep = "Đang chờ khởi động lại..."
	} else {
		c.CurrentStep = "Đang chờ tắt máy..."
	}
	var pending *pendingWaveLaunch
	if c.State == contract.StateQueued {
		c.QueuePosition = 0
		q.removeFromWaitQueueLocked(c.ID)
		pending = q.scheduleLocked()
	}
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return nil
}

// PollClient returns the client's current state, queue position, and full DeployTask when deploying.
// Image metadata is resolved internally from Scanner under the same config snapshot.
func (q *QueueManager) PollClient(clientID string, serverBaseURL string) (contract.PollResponse, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		return contract.PollResponse{}, fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}

	now := time.Now()
	c.LastSeen = now

	resp := contract.PollResponse{
		State:          c.State,
		QueuePosition:  c.QueuePosition,
		ServerUnixTime: now.Unix(),
	}

	if act := q.pendingPower[c.ID]; act != "" {
		resp.PowerAction = act
		delete(q.pendingPower, c.ID)
		return resp, nil
	}

	if sel := q.pendingTBISelection[c.ID]; sel != "" {
		resp.TBISelectedPartID = sel
		delete(q.pendingTBISelection, c.ID)
		c.TBIPartitions = nil
	}

	if c.State == contract.StatePendingApproval {
		resp.ProbeRequest = q.nextProbeDirectiveLocked(c, serverBaseURL, now)
	}

	if c.Registration.Mode == contract.AgentModeCapture {
		if c.State == contract.StateDeploying {
			if ct := q.captureTasks[c.ID]; ct != nil {
				cp := *ct
				resp.CaptureTask = &cp
			}
		}
		return resp, nil
	}

	if c.State == contract.StateDeploying {
		cfg := q.configStore.Get()
		var img contract.ImageFile
		if q.scanner != nil && strings.TrimSpace(cfg.ImageName) != "" {
			if found, foundOK := q.scanner.FindImage(cfg.ImageName); foundOK {
				img = found
			}
		}

		base := strings.TrimRight(strings.TrimSpace(serverBaseURL), "/")
		imgName := img.Name
		if imgName == "" {
			imgName = cfg.ImageName
		}
		engine := img.Engine
		if engine == "" {
			engine = cfg.Engine
		}

		taskID := q.clientTasks[c.ID]
		if taskID == "" {
			q.taskSeq++
			taskID = fmt.Sprintf("task-%d-%s", q.taskSeq, c.ID)
			q.clientTasks[c.ID] = taskID
		}

		pluginURL := ""
		if engine == contract.EngineTeraByte {
			pluginURL = base + contract.TeraBytePluginRoute
		}

		bcdRoute := contract.RouteBootBCDLegacy
		if c.Registration.Firmware == contract.FirmwareUEFI {
			bcdRoute = contract.RouteBootBCDUEFI
		}

		imageURL := ""
		if imgName != "" {
			imageURL = base + contract.RouteImagesPrefix + url.PathEscape(imgName)
		}

		var mcTask *contract.MulticastTask
		if assigned, hasMC := q.waves.clientTasks[c.ID]; hasMC && assigned != nil {
			cp := *assigned
			mcTask = &cp
		}

		effMode, effCSize, effCustom := resolveEffectiveLayout(c.LayoutOverride, cfg)

		resp.Task = &contract.DeployTask{
			TaskID:             taskID,
			ImageURL:           imageURL,
			ImageName:          imgName,
			ImageSizeBytes:     img.SizeBytes,
			Engine:             engine,
			PluginURL:          pluginURL,
			TargetDisk:         c.TargetDisk,
			AllowRemovableDisk: c.AllowRemovableDisk,
			Firmware:           c.Registration.Firmware,
			LayoutMode:         effMode,
			CSizeGB:            effCSize,
			CustomPartitions:   effCustom,
			AllowScaleDown:     cfg.AllowScaleDown,
			TBIImagePartID:     cfg.TBIImagePartID,
			SyncRTC:            cfg.SyncRTC,
			AssignedHostname:   c.AssignedHostname,
			PostAction:         cfg.PostAction,
			BCDTemplateURL:     base + bcdRoute,
			SMBShareURL:        strings.TrimSpace(cfg.SMBShareURL),
			SMBUsername:        strings.TrimSpace(cfg.SMBUsername),
			SMBPassword:        cfg.SMBPassword,
			Multicast:          mcTask,
			PostInstall:        q.resolveClientPostInstallLocked(c.Registration.Model, base, cfg),
		}
	}

	return resp, nil
}

// SetClientTBIPartitions records multi-partition metadata reported by a Linux client
// after inspecting a .tbi archive via `imagel --L --ALL`.
func (q *QueueManager) SetClientTBIPartitions(clientID string, parts []contract.TBIImagePartition) error {
	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	copied := make([]contract.TBIImagePartition, len(parts))
	copy(copied, parts)
	c.TBIPartitions = copied
	if len(copied) > 1 {
		c.CurrentStep = fmt.Sprintf("Chờ chọn phân vùng .tbi (%d phân vùng)...", len(copied))
	}
	c.LastSeen = time.Now()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()
	notifyObservers(obs)
	return nil
}

// SelectClientTBIPartition queues the operator's chosen partition ID (or "all")
// for a client currently waiting to pick a partition inside a multi-partition .tbi.
func (q *QueueManager) SelectClientTBIPartition(clientID, partID string) error {
	pid := strings.TrimSpace(partID)
	if pid == "" {
		return fmt.Errorf("thiếu part_id phân vùng .tbi")
	}
	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	q.pendingTBISelection[c.ID] = pid
	c.TBIPartitions = nil
	if strings.EqualFold(pid, "all") {
		c.CurrentStep = "Đã chọn tất cả phân vùng .tbi — đang bắt đầu restore..."
	} else {
		c.CurrentStep = fmt.Sprintf("Đã chọn phân vùng %s — đang bắt đầu restore...", pid)
	}
	c.LastSeen = time.Now()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()
	notifyObservers(obs)
	return nil
}

// UpdateProgress updates a client's deployment telemetry and releases its concurrency slot on terminal states.
func (q *QueueManager) UpdateProgress(upd contract.ProgressUpdate) error {
	q.mu.Lock()

	c, ok := q.findClientLocked(upd.ClientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", upd.ClientID)
	}
	if c.State == contract.StateFailed || c.State == contract.StateRejected || c.State == contract.StateCompleted {
		q.mu.Unlock()
		return fmt.Errorf("%w (%s)", errClientTerminal, c.State)
	}

	now := time.Now()
	c.LastSeen = now

	if upd.ProgressPercent >= 0 {
		if upd.ProgressPercent > 100 {
			c.ProgressPercent = 100
		} else {
			c.ProgressPercent = upd.ProgressPercent
		}
	}
	if upd.SpeedMBps >= 0 {
		c.SpeedMBps = upd.SpeedMBps
	}
	if strings.TrimSpace(upd.CurrentStep) != "" {
		c.CurrentStep = upd.CurrentStep
	}
	if upd.ErrorMessage != "" {
		c.ErrorMessage = upd.ErrorMessage
	}
	if upd.NIC != nil {
		if c.Registration.NIC == nil {
			nc := *upd.NIC
			c.Registration.NIC = &nc
		} else {
			if upd.NIC.SpeedMbps > 0 {
				c.Registration.NIC.SpeedMbps = upd.NIC.SpeedMbps
			}
			if upd.NIC.Duplex != "" {
				c.Registration.NIC.Duplex = upd.NIC.Duplex
			}
			if upd.NIC.MTU > 0 {
				c.Registration.NIC.MTU = upd.NIC.MTU
			}
			c.Registration.NIC.LinkUp = upd.NIC.LinkUp
			c.Registration.NIC.RXErrors = upd.NIC.RXErrors
			c.Registration.NIC.TXErrors = upd.NIC.TXErrors
			c.Registration.NIC.RXDropped = upd.NIC.RXDropped
			c.Registration.NIC.TXDropped = upd.NIC.TXDropped
		}
	}

	var pending *pendingWaveLaunch
	if upd.State != "" {
		c.State = upd.State
		switch upd.State {
		case contract.StatePostInstall:
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.FinishedAt = nil
			if c.CurrentStep == "" {
				c.CurrentStep = "Đang cài driver & phần mềm trong Windows"
			}
			q.detachClientFromWaveLocked(c.ID)
			q.removeFromWaitQueueLocked(c.ID)
			pending = q.scheduleLocked()
		case contract.StateCompleted:
			c.ProgressPercent = 100
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.ErrorMessage = ""
			c.FinishedAt = &now
			if c.Registration.Mode == contract.AgentModeCapture {
				delete(q.captureTasks, c.ID)
				if q.scanner != nil && c.CaptureOutputName != "" {
					if _, err := PromoteCapturedWIM(q.scanner.CapturesDir(), q.scanner.ImagesDir(), c.CaptureOutputName); err != nil {
						c.State = contract.StateFailed
						c.ErrorMessage = err.Error()
						c.CurrentStep = "Chuyển file .wim vào images/ thất bại"
					} else {
						c.CurrentStep = "Đã capture và lưu " + c.CaptureOutputName + " vào images/"
					}
				} else if c.CurrentStep == "" {
					c.CurrentStep = "Hoàn tất capture WIM"
				}
			} else {
				if c.CurrentStep == "" {
					c.CurrentStep = "Hoàn tất bung ảnh"
				}
				q.detachClientFromWaveLocked(c.ID)
				q.removeFromWaitQueueLocked(c.ID)
				pending = q.scheduleLocked()
			}
		case contract.StateFailed, contract.StateRejected:
			delete(q.captureTasks, c.ID)
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.FinishedAt = &now
			q.detachClientFromWaveLocked(c.ID)
			q.removeFromWaitQueueLocked(c.ID)
			pending = q.scheduleLocked()
		}
	}
	evaluateClientNetworkLocked(c)
	if pending == nil && q.concurrencyThrottled && len(q.waitQueue) > 0 {
		pending = q.scheduleLocked()
	}

	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return nil
}

func resolveClientPostInstall(model string, pi contract.PostInstallConfig) contract.PostInstallConfig {
	pi.DriverPack = deploy.ResolveDriverPackForModel(model, pi)
	pi.DriverModelRules = nil
	if pi.Enabled && !pi.HasItems() {
		pi.Enabled = false
	}
	return pi
}

func (q *QueueManager) resolveClientPostInstallLocked(model, serverBaseURL string, cfg contract.DeployConfig) contract.PostInstallConfig {
	pi := resolveClientPostInstall(model, cfg.PostInstall)
	if pi.Office365 != nil && pi.Office365.Enabled {
		copyO365 := *pi.Office365
		serverIP := ""
		if parsed, err := url.Parse(strings.TrimSpace(serverBaseURL)); err == nil {
			serverIP = strings.TrimSpace(parsed.Hostname())
		}
		if q.smbDetector != nil && q.scanner != nil && serverIP != "" {
			if shareURL, _ := q.smbDetector.DetectDir(serverIP, q.scanner.PostInstallDir()); shareURL != "" {
				unc := smbURLToUNC(shareURL)
				if unc != "" {
					copyO365.SMBSourcePath = unc + `\` + contract.Office365Subdir
					copyO365.SMBUsername = strings.TrimSpace(cfg.SMBUsername)
					copyO365.SMBPassword = cfg.SMBPassword
				}
			}
		}
		pi.Office365 = &copyO365
	}
	if pi.InstallWinAgent {
		pi.WinAgentToken = strings.TrimSpace(cfg.AgentToken)
	} else {
		pi.WinAgentToken = ""
	}
	return pi
}

// PostInstallSMBShareURL returns the locally detected SMB share URL covering postinstall/, if any.
func (q *QueueManager) PostInstallSMBShareURL(serverIP string) string {
	if q == nil || q.smbDetector == nil || q.scanner == nil {
		return ""
	}
	shareURL, _ := q.smbDetector.DetectDir(serverIP, q.scanner.PostInstallDir())
	return shareURL
}

// UpdateClientLog stores a bounded 64 KiB UTF-8-safe tail of a client's Windows Post-Install log.
func (q *QueueManager) UpdateClientLog(clientID string, raw []byte) (int, bool, error) {
	q.mu.Lock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return 0, false, fmt.Errorf("%w: %s", errClientNotFound, clientID)
	}
	if c.State != contract.StatePostInstall && c.State != contract.StateCompleted && c.State != contract.StateFailed {
		q.mu.Unlock()
		return 0, false, fmt.Errorf("%w (%s)", errClientLogInvalidState, c.State)
	}

	now := time.Now()
	sizeBytes, truncated := q.logStore.Put(c.ID, raw, now)
	c.HasPostInstallLog = true
	c.PostInstallLogUpdatedAt = &now
	c.LastSeen = now

	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return sizeBytes, truncated, nil
}

// GetClientLog returns the latest stored Windows Post-Install log for clientID.
func (q *QueueManager) GetClientLog(clientID string) (contract.ClientLogResponse, bool) {
	q.mu.RLock()
	c, ok := q.findClientLocked(clientID)
	var canonicalID string
	if ok {
		canonicalID = c.ID
	}
	q.mu.RUnlock()

	if !ok {
		return contract.ClientLogResponse{}, false
	}
	return q.logStore.Get(canonicalID)
}

func isPrunableClientState(state contract.ClientState) bool {
	switch state {
	case contract.StatePendingApproval, contract.StateQueued, contract.StateRejected, contract.StateFailed:
		return true
	default:
		return false
	}
}

func isActiveDeployState(state contract.ClientState) bool {
	return state == contract.StateDeploying || state == contract.StatePostDeploy
}

// PruneStaleClients removes PXE clients in live-polling states whose LastSeen is older than timeout
// (e.g. after a machine exits network boot, reboots, or powers off), and marks active deploying or
// post-deploy clients as failed once they stop reporting for longer than DefaultDeployStaleTimeout
// (releasing their concurrency slot and any empty multicast wave, then pruning them if they remain offline).
// Windows post-install and completed clients are never pruned.
func (q *QueueManager) PruneStaleClients(now time.Time, timeout time.Duration) int {
	if timeout <= 0 {
		return 0
	}
	deployTimeout := DefaultDeployStaleTimeout
	if timeout > deployTimeout {
		deployTimeout = timeout
	}
	return q.pruneStaleClients(now, timeout, deployTimeout)
}

func (q *QueueManager) pruneStaleClients(now time.Time, idleTimeout, deployTimeout time.Duration) int {
	if idleTimeout <= 0 {
		return 0
	}

	q.mu.Lock()
	removed := 0
	changed := false
	keptOrder := q.clientOrder[:0]
	for _, id := range q.clientOrder {
		c, ok := q.clients[id]
		if !ok {
			continue
		}
		if isPrunableClientState(c.State) && now.Sub(c.LastSeen) > idleTimeout {
			delete(q.clients, id)
			delete(q.clientTasks, id)
			delete(q.captureTasks, id)
			q.detachClientFromWaveLocked(id)
			q.logStore.Delete(id)
			q.removeFromWaitQueueLocked(id)
			removed++
			changed = true
			continue
		}
		if isActiveDeployState(c.State) && deployTimeout > 0 && now.Sub(c.LastSeen) > deployTimeout {
			finished := now
			c.State = contract.StateFailed
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.CurrentStep = "Mất kết nối máy trạm"
			c.ErrorMessage = fmt.Sprintf("Mất kết nối với máy trạm (không nhận tín hiệu quá %d giây — có thể máy đã tắt nguồn hoặc mất mạng)", int(deployTimeout.Seconds()))
			c.FinishedAt = &finished
			// Reset LastSeen so the failure reason remains visible for one idleTimeout
			// window before the powered-off client is pruned automatically.
			c.LastSeen = now
			delete(q.clientTasks, id)
			delete(q.captureTasks, id)
			q.detachClientFromWaveLocked(id)
			q.removeFromWaitQueueLocked(id)
			changed = true
		}
		keptOrder = append(keptOrder, id)
	}
	q.clientOrder = keptOrder

	var waveCancel context.CancelFunc
	if q.waves.active != nil && len(q.waves.active.clients) == 0 {
		waveCancel = q.waves.active.cancel
		q.waves.active = nil
		changed = true
	}

	var pending *pendingWaveLaunch
	var obs []func()
	if changed {
		pending = q.scheduleLocked()
		obs = q.snapshotObserversLocked()
	}
	q.mu.Unlock()

	if waveCancel != nil {
		waveCancel()
	}
	_ = q.startPendingWave(pending)
	if len(obs) > 0 {
		notifyObservers(obs)
	}
	return removed
}

// StartStaleReaper periodically prunes disconnected PXE clients until ctx is cancelled.
func (q *QueueManager) StartStaleReaper(ctx context.Context, interval, timeout time.Duration) {
	if interval <= 0 {
		interval = DefaultClientReapInterval
	}
	if timeout <= 0 {
		timeout = DefaultClientStaleTimeout
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			q.PruneStaleClients(now, timeout)
		}
	}
}

// GetClient returns a copy of a single client's status.
func (q *QueueManager) GetClient(clientID string) (contract.ClientStatus, bool) {
	q.mu.RLock()
	defer q.mu.RUnlock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		return contract.ClientStatus{}, false
	}
	return cloneClientStatus(c), true
}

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

func (q *QueueManager) enqueueApprovedLocked(c *contract.ClientStatus, targetDisk, customHostname string, cfg contract.DeployConfig) {
	c.TargetDisk = targetDisk
	c.State = contract.StateQueued
	c.ProgressPercent = 0
	c.SpeedMBps = 0
	c.ErrorMessage = ""
	c.StartedAt = nil
	c.FinishedAt = nil
	c.HasPostInstallLog = false
	c.PostInstallLogUpdatedAt = nil
	q.logStore.Delete(c.ID)
	delete(q.clientTasks, c.ID)
	q.detachClientFromWaveLocked(c.ID)
	c.CurrentStep = "Đang chờ lượt trong hàng đợi"

	custom := strings.TrimSpace(customHostname)
	if custom != "" {
		c.AssignedHostname = custom
	} else if strings.TrimSpace(c.AssignedHostname) == "" && strings.TrimSpace(c.DefaultHostname) != "" {
		c.AssignedHostname = strings.TrimSpace(c.DefaultHostname)
	} else if cfg.AssignHostname && strings.TrimSpace(c.AssignedHostname) == "" {
		prefix := cfg.HostnamePrefix
		if prefix == "" {
			prefix = "PC-"
		}
		if q.nextHostSeq < 1 {
			q.nextHostSeq = 1
		}
		c.AssignedHostname = fmt.Sprintf("%s%02d", prefix, q.nextHostSeq)
		q.nextHostSeq++
	}

	q.removeFromWaitQueueLocked(c.ID)
	q.waitQueue = append(q.waitQueue, c.ID)
}

func (q *QueueManager) compactWaitQueueLocked() {
	compacted := q.waitQueue[:0]
	pos := 1
	for _, id := range q.waitQueue {
		c, ok := q.clients[id]
		if !ok || c.State != contract.StateQueued {
			continue
		}
		c.QueuePosition = pos
		pos++
		compacted = append(compacted, id)
	}
	q.waitQueue = compacted
}

func (q *QueueManager) shouldThrottleUnicastLocked(cfg contract.DeployConfig, active int) (bool, string) {
	if !cfg.NetworkAutoTune || active < 1 {
		return false, ""
	}
	srvNIC := q.getServerNICLocked(false, "", "")
	if srvNIC.SpeedMbps <= 0 {
		return false, ""
	}
	var totalMBps float64
	for _, c := range q.clients {
		if c.State == contract.StateDeploying && c.SpeedMBps > 0 {
			totalMBps += c.SpeedMBps
		}
	}
	linkMBps := float64(srvNIC.SpeedMbps) / 8.0
	utilPct := (totalMBps / linkMBps) * 100.0
	if utilPct >= netdiag.UnicastThrottleHighUtilPct || (q.concurrencyThrottled && utilPct >= netdiag.UnicastThrottleLowUtilPct) {
		return true, fmt.Sprintf("Tạm giữ slot mới: đường truyền máy chủ đang tải %.0f%% (%.1f / %.0f MB/s)", utilPct, totalMBps, linkMBps)
	}
	return false, ""
}

func (q *QueueManager) scheduleLocked() *pendingWaveLaunch {
	cfg := q.configStore.Get()
	active := q.countActiveLocked()
	maxSlots := cfg.MaxConcurrency
	if maxSlots < 1 {
		maxSlots = 1
	}

	// Dispatch any ForceUnicast queued clients even when global MulticastEnabled is true.
	if cfg.MulticastEnabled {
		now := time.Now()
		remaining := make([]string, 0, len(q.waitQueue))
		for _, id := range q.waitQueue {
			c, ok := q.clients[id]
			if !ok || c.State != contract.StateQueued {
				continue
			}
			if c.ForceUnicast && active < maxSlots {
				c.State = contract.StateDeploying
				c.QueuePosition = 0
				c.CurrentStep = "Đã cấp slot Unicast — đang gửi lệnh bung ảnh"
				started := now
				c.StartedAt = &started
				c.FinishedAt = nil
				delete(q.waves.clientTasks, c.ID)
				q.taskSeq++
				q.clientTasks[c.ID] = fmt.Sprintf("task-%d-%s", q.taskSeq, c.ID)
				active++
				continue
			}
			remaining = append(remaining, id)
		}
		q.waitQueue = remaining
		q.concurrencyThrottled = false
		q.concurrencyThrottleReason = ""
		return q.scheduleMulticastLocked(cfg)
	}

	now := time.Now()
	throttled, throttleReason := q.shouldThrottleUnicastLocked(cfg, active)
	q.concurrencyThrottled = throttled
	q.concurrencyThrottleReason = throttleReason

	for active < maxSlots && len(q.waitQueue) > 0 {
		if throttled {
			for _, id := range q.waitQueue {
				if c, ok := q.clients[id]; ok && c.State == contract.StateQueued {
					c.CurrentStep = "Tạm giữ slot — đường truyền máy chủ đang bão hòa"
				}
			}
			break
		}
		nextID := q.waitQueue[0]
		q.waitQueue = q.waitQueue[1:]

		c, ok := q.clients[nextID]
		if !ok || c.State != contract.StateQueued {
			continue
		}

		c.State = contract.StateDeploying
		c.QueuePosition = 0
		c.CurrentStep = "Đã cấp slot — đang gửi lệnh bung ảnh"
		started := now
		c.StartedAt = &started
		c.FinishedAt = nil
		delete(q.waves.clientTasks, c.ID)

		q.taskSeq++
		q.clientTasks[c.ID] = fmt.Sprintf("task-%d-%s", q.taskSeq, c.ID)
		active++
		throttled, throttleReason = q.shouldThrottleUnicastLocked(cfg, active)
		q.concurrencyThrottled = throttled
		q.concurrencyThrottleReason = throttleReason
	}

	if len(q.waitQueue) == 0 {
		q.concurrencyThrottled = false
		q.concurrencyThrottleReason = ""
	}
	q.compactWaitQueueLocked()
	return nil
}

func (q *QueueManager) countActiveLocked() int {
	count := 0
	for _, c := range q.clients {
		if c.State == contract.StateDeploying || c.State == contract.StatePostDeploy {
			count++
		}
	}
	return count
}

func (q *QueueManager) removeFromWaitQueueLocked(id string) {
	if len(q.waitQueue) == 0 {
		return
	}
	filtered := q.waitQueue[:0]
	for _, qid := range q.waitQueue {
		if qid != id {
			filtered = append(filtered, qid)
		}
	}
	q.waitQueue = filtered
}

func (q *QueueManager) isSelectedImageReadyLocked(cfg contract.DeployConfig) bool {
	if strings.TrimSpace(cfg.ImageName) == "" {
		return false
	}
	if q.scanner == nil {
		return true
	}
	img, ok := q.scanner.FindImage(cfg.ImageName)
	return ok && img.EngineReady
}

func (q *QueueManager) findClientLocked(rawID string) (*contract.ClientStatus, bool) {
	if c, ok := q.clients[rawID]; ok {
		return c, true
	}
	norm := normalizeClientID(rawID)
	if norm != "" {
		if c, ok := q.clients[norm]; ok {
			return c, true
		}
	}
	return nil, false
}

// normalizeClientID converts MAC strings like "AA:BB:CC:DD:EE:FF" or "aa-bb-cc-dd-ee-ff"
// into a canonical URL-safe lowercase hyphenated form "aa-bb-cc-dd-ee-ff".
func normalizeClientID(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return ""
	}
	stripped := strings.NewReplacer(":", "", "-", "", ".", "").Replace(s)
	if len(stripped) == 12 && isHexString(stripped) {
		return fmt.Sprintf("%s-%s-%s-%s-%s-%s",
			stripped[0:2], stripped[2:4], stripped[4:6],
			stripped[6:8], stripped[8:10], stripped[10:12])
	}
	return s
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func diskExists(disks []contract.DiskInfo, path string) bool {
	_, ok := findDiskByPath(disks, path)
	return ok
}

func findDiskByPath(disks []contract.DiskInfo, path string) (contract.DiskInfo, bool) {
	for _, d := range disks {
		if d.Path == path {
			return d, true
		}
	}
	return contract.DiskInfo{}, false
}

func (q *QueueManager) resolveImageSize(imageName string) int64 {
	if q == nil || q.scanner == nil || strings.TrimSpace(imageName) == "" {
		return 0
	}
	for _, img := range q.scanner.ScanImages() {
		if img.Name == imageName {
			return img.SizeBytes
		}
	}
	return 0
}

func (q *QueueManager) applyIdentityLocked(c *contract.ClientStatus) {
	c.ShortCode = contract.ShortPairingCode(c.Registration.IP, c.Registration.MAC)
	key := normalizeClientID(c.Registration.MAC)
	if key == "" {
		key = c.ID
	}
	if id, ok := q.machineStore.Get(key); ok {
		c.MachineLabel = id.Label
		c.DefaultHostname = id.DefaultHostname
		c.MachineNotes = id.Notes
	} else {
		c.MachineLabel = ""
		c.DefaultHostname = ""
		c.MachineNotes = ""
	}
	c.DisplayName = resolveClientDisplayName(c)
}

func resolveClientDisplayName(c *contract.ClientStatus) string {
	if s := strings.TrimSpace(c.MachineLabel); s != "" {
		return s
	}
	if s := strings.TrimSpace(c.DefaultHostname); s != "" {
		return s
	}
	if s := strings.TrimSpace(c.Registration.ExistingHostname); s != "" {
		return s
	}
	if s := strings.TrimSpace(c.Registration.AssetTag); s != "" {
		return s
	}
	if model := strings.TrimSpace(c.Registration.Model); model != "" {
		if c.ShortCode != "" {
			return model + " " + c.ShortCode
		}
		return model
	}
	if mac := strings.TrimSpace(c.Registration.MAC); mac != "" {
		return mac
	}
	return c.ID
}

func resolveEffectiveLayout(ov *contract.ClientLayoutOverride, cfg contract.DeployConfig) (contract.PartitionLayoutMode, int, []contract.PartitionSpec) {
	if ov != nil && ov.LayoutMode != "" {
		cSize := ov.CSizeGB
		if cSize <= 0 {
			cSize = cfg.CSizeGB
		}
		return ov.LayoutMode, cSize, contract.CloneCustomPartitions(ov.CustomPartitions)
	}
	return cfg.LayoutMode, cfg.CSizeGB, contract.CloneCustomPartitions(cfg.CustomPartitions)
}

func evaluateClientDiskAndWarnings(c *contract.ClientStatus, cfg contract.DeployConfig, imageSizeBytes int64) {
	warnings := make([]string, 0)
	internalDisks := deploy.SelectInternalDisks(c.Registration.Disks)

	var chosen *contract.DiskInfo
	if c.TargetDisk != "" {
		if d, ok := findDiskByPath(c.Registration.Disks, c.TargetDisk); ok {
			chosen = &d
		}
	}

	if chosen == nil {
		c.UsableDiskGiB = 0
		if len(c.Registration.Disks) == 0 {
			c.CapacityError = "không tìm thấy ổ đĩa nào trên máy trạm"
			warnings = append(warnings, "Không tìm thấy ổ đĩa nào trên máy trạm.")
		} else {
			c.CapacityError = "chưa chọn ổ cứng gắn trong hợp lệ (chỉ phát hiện ổ USB/di động)"
			warnings = append(warnings, "Không tìm thấy ổ cứng gắn trong (chỉ phát hiện ổ USB/di động) — cần chọn ổ và xác nhận USB nếu muốn bung ảnh.")
		}
	} else {
		mode, cSize, customParts := resolveEffectiveLayout(c.LayoutOverride, cfg)
		assess := deploy.AssessDiskPlan(deploy.PartitionPlanRequest{
			Disk:               *chosen,
			Firmware:           c.Registration.Firmware,
			LayoutMode:         mode,
			CSizeGB:            cSize,
			CustomPartitions:   customParts,
			AllowScaleDown:     cfg.AllowScaleDown,
			AllowRemovableDisk: c.AllowRemovableDisk,
			ImageSizeBytes:     imageSizeBytes,
		})
		c.UsableDiskGiB = assess.UsableGiB
		c.CapacityError = assess.BlockingError
		warnings = append(warnings, assess.Warnings...)
		if len(internalDisks) == 0 {
			warnings = append(warnings, "Máy trạm chỉ có ổ USB/di động — kiểm tra kỹ trước khi ghi đè.")
		}
	}

	if c.Registration.Firmware == contract.FirmwareUEFI && c.Registration.SecureBoot {
		warnings = append(warnings, "Máy đang bật Secure Boot — có thể cần tắt trong BIOS nếu không khởi động được sau khi bung.")
	}
	c.Warnings = warnings
}

func enrichRegistration(reg contract.ClientRegistration) contract.ClientRegistration {
	out := cloneRegistration(reg)
	for i := range out.GPUs {
		if strings.TrimSpace(out.GPUs[i].Name) == "" {
			out.GPUs[i].Name = deploy.ResolveGPUName(out.GPUs[i].VendorID, out.GPUs[i].DeviceID)
		}
	}
	return out
}

func cloneRegistration(reg contract.ClientRegistration) contract.ClientRegistration {
	out := reg
	if reg.Disks != nil {
		out.Disks = make([]contract.DiskInfo, len(reg.Disks))
		for i, d := range reg.Disks {
			dc := d
			if d.Partitions != nil {
				dc.Partitions = make([]contract.DiskPartitionInfo, len(d.Partitions))
				copy(dc.Partitions, d.Partitions)
			}
			out.Disks[i] = dc
		}
	}
	if reg.GPUs != nil {
		out.GPUs = make([]contract.GPUInfo, len(reg.GPUs))
		copy(out.GPUs, reg.GPUs)
	}
	if reg.NIC != nil {
		nc := *reg.NIC
		out.NIC = &nc
	}
	return out
}

func cloneClientStatus(c *contract.ClientStatus) contract.ClientStatus {
	out := *c
	out.Registration = cloneRegistration(c.Registration)
	out.LayoutOverride = contract.CloneLayoutOverride(c.LayoutOverride)
	if c.Warnings != nil {
		out.Warnings = make([]string, len(c.Warnings))
		copy(out.Warnings, c.Warnings)
	}
	if c.NetworkProbe != nil {
		np := *c.NetworkProbe
		out.NetworkProbe = &np
	}
	if c.NetworkWarnings != nil {
		out.NetworkWarnings = make([]string, len(c.NetworkWarnings))
		copy(out.NetworkWarnings, c.NetworkWarnings)
	}
	if c.StartedAt != nil {
		t := *c.StartedAt
		out.StartedAt = &t
	}
	if c.FinishedAt != nil {
		t := *c.FinishedAt
		out.FinishedAt = &t
	}
	if c.PostInstallLogUpdatedAt != nil {
		t := *c.PostInstallLogUpdatedAt
		out.PostInstallLogUpdatedAt = &t
	}
	return out
}

// KnownMachines returns a copy of saved machines.json identities keyed by lowercase MAC.
func (q *QueueManager) KnownMachines() map[string]contract.MachineIdentity {
	if q == nil || q.machineStore == nil {
		return map[string]contract.MachineIdentity{}
	}
	return q.machineStore.List()
}

// ClientSnapshotByMAC returns current PXE client statuses keyed by lowercase MAC.
func (q *QueueManager) ClientSnapshotByMAC() map[string]contract.ClientStatus {
	out := make(map[string]contract.ClientStatus)
	if q == nil {
		return out
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	for _, c := range q.clients {
		mac := normalizeClientID(c.Registration.MAC)
		if mac != "" {
			out[mac] = cloneClientStatus(c)
		}
	}
	return out
}

// SetServerNetwork updates the live server IP, interface name, and DHCP mode (enforcing ProxyDHCP safety).
func (q *QueueManager) SetServerNetwork(serverIP, ifaceName string, mode contract.DHCPMode) {
	q.mu.Lock()
	q.serverIP = strings.TrimSpace(serverIP)
	q.ifaceName = strings.TrimSpace(ifaceName)
	q.serverNICCacheAt = time.Time{}
	q.serverNICCache = contract.ServerNetworkInfo{}
	if q.configStore != nil {
		q.configStore.SetMode(mode)
	}
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()
	notifyObservers(obs)
}

// ActiveImagingBusyReason returns a non-empty Vietnamese reason when active imaging or multicast
// prevents changing server network/PXE settings safely.
func (q *QueueManager) ActiveImagingBusyReason() string {
	q.mu.RLock()
	defer q.mu.RUnlock()
	if q.waves.active != nil || len(q.waves.clientTasks) > 0 {
		return "Đang chạy phiên Multicast — hãy hủy hoặc đợi hoàn tất trước khi đổi cấu hình mạng/PXE."
	}
	deploying := 0
	for _, c := range q.clients {
		if c.State == contract.StateDeploying || c.State == contract.StatePostDeploy {
			deploying++
		}
	}
	if deploying > 0 {
		return fmt.Sprintf("Đang có %d máy đang nạp ảnh — hãy đợi hoàn tất trước khi đổi cấu hình mạng/PXE.", deploying)
	}
	return ""
}
