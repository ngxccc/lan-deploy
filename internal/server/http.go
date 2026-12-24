package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/server/webui"
	"lan-deploy/internal/wingetpkg"
)

// HTTPOptions configures callbacks and metadata for the HTTP API & Web UI server.
type HTTPOptions struct {
	ServerIP           string
	InterfaceName      string
	HTTPPort           int
	ISCSIPort          int
	Version            string
	WindowsRunnerPath  string
	WingetResolver     *wingetpkg.Resolver
	IPXEGenerator      func() string
	GRUBGenerator      func() string
	PXEActive          func() bool
	RuntimeNetwork     RuntimeNetworkController
	DiscoveryActive    func() bool
	ServerUpdater      *ServerUpdater
	OnRestartRequested func()
	ConsoleLogs        *ConsoleLogHub
}

// RuntimeNetworkController manages live NIC/DHCP/PXE configuration and hot-restarts.
type RuntimeNetworkController interface {
	Status() contract.RuntimeNetworkStatus
	Apply(req contract.RuntimeNetworkUpdateRequest) (contract.RuntimeNetworkStatus, error)
}

// HTTPHandler serves the embedded Web UI, REST/SSE control API, and PXE boot/image files.
type HTTPHandler struct {
	queue         *QueueManager
	scanner       *Scanner
	netMu         sync.RWMutex
	serverIP      string
	ifaceName     string
	httpPort      int
	iscsiPort     int
	ipxeGenerator func() string
	grubGenerator func() string
	pxeActive     func() bool
	runtimeNet    RuntimeNetworkController

	mux                   *http.ServeMux
	auth                  *adminAuthManager
	smbProvisioner        *AutoSMBProvisioner
	office365             *Office365Manager
	lanScanner            *LANScanManager
	winAgents             *WinAgentManager
	discoveryActive       func() bool
	serverUpdater         *ServerUpdater
	onRestartRequested    func()
	winRunner             *WindowsRunnerResolver
	wingetResolver        *wingetpkg.Resolver
	wingetCache           *WingetCacheManager
	uploads               *UploadStore
	consoleLogs           *ConsoleLogHub
	terabyteMu            sync.Mutex
	terabyteDownloadURL   string
	terabyteDownload32URL string
	terabyteHTTPClient    *http.Client
	winpeMu               sync.Mutex
	pendingWinPE          map[string]pendingWinPEEntry
	winpeISOCache         map[string]cachedWinPEISO
	sseMu                 sync.Mutex
	sseClients            map[chan []byte]struct{}
	sseLastBroadcast      time.Time
	sseBroadcastTimer     *time.Timer
	sseClosed             bool
	sseMinInterval        time.Duration
	snapCache             atomic.Pointer[cachedSnapshot]
	snapBuildMu           sync.Mutex
	globalRev             atomic.Uint64
	broadcastHub          *ImageBroadcastHub
	unsubscribeQueue      func()
	closeOnce             sync.Once
}

type cachedSnapshot struct {
	rev          uint64
	builtAt      time.Time
	etag         string
	jsonData     []byte
	sseFrame     []byte
	snap         contract.ServerSnapshot
	deltaReady   bool
	clientJSON   map[string][]byte
	baseDigest   [sha256.Size]byte
	multicastRaw []byte
	networkRaw   []byte
}

const defaultSnapshotBroadcastMinInterval = 150 * time.Millisecond

// NewHTTPHandler constructs an HTTPHandler decoupled from internal/pxe via callbacks.
func NewHTTPHandler(queue *QueueManager, scanner *Scanner, opts HTTPOptions) *HTTPHandler {
	rootDir := ""
	postInstallDir := ""
	uploadsDir := ""
	if scanner != nil {
		rootDir = scanner.RootDir()
		postInstallDir = scanner.PostInstallDir()
		uploadsDir = scanner.UploadsDir()
	}
	h := &HTTPHandler{
		queue:              queue,
		scanner:            scanner,
		serverIP:           strings.TrimSpace(opts.ServerIP),
		ifaceName:          strings.TrimSpace(opts.InterfaceName),
		httpPort:           opts.HTTPPort,
		iscsiPort:          opts.ISCSIPort,
		ipxeGenerator:      opts.IPXEGenerator,
		grubGenerator:      opts.GRUBGenerator,
		pxeActive:          opts.PXEActive,
		runtimeNet:         opts.RuntimeNetwork,
		mux:                http.NewServeMux(),
		auth:               newAdminAuthManager(),
		smbProvisioner:     NewAutoSMBProvisioner(),
		office365:          NewOffice365Manager(postInstallDir),
		lanScanner:         NewLANScanManager(queue),
		winAgents:          NewWinAgentManager(queue),
		discoveryActive:    opts.DiscoveryActive,
		serverUpdater:      opts.ServerUpdater,
		onRestartRequested: opts.OnRestartRequested,
		winRunner:          NewWindowsRunnerResolver(opts.WindowsRunnerPath, rootDir, opts.Version),
		wingetResolver:     opts.WingetResolver,
		wingetCache:        NewWingetCacheManager(postInstallDir, nil),
		uploads:            NewUploadStore(uploadsDir),
		consoleLogs:        opts.ConsoleLogs,
		sseClients:         make(map[chan []byte]struct{}),
		sseMinInterval:     defaultSnapshotBroadcastMinInterval,
		broadcastHub:       NewImageBroadcastHub(),
	}
	if h.wingetResolver == nil {
		h.wingetResolver = wingetpkg.NewResolver(nil)
	}
	if h.serverUpdater == nil {
		h.serverUpdater = NewServerUpdater(ServerUpdaterOptions{
			CurrentVersion: opts.Version,
			IsBusy: func() string {
				if h.queue != nil {
					return h.queue.ActiveImagingBusyReason()
				}
				return ""
			},
			OnChange: h.notifyStateChange,
		})
	}

	if queue != nil {
		h.unsubscribeQueue = queue.Subscribe(h.BroadcastSnapshot)
	}

	h.registerRoutes()
	return h
}

// Close detaches the HTTP handler's QueueManager subscription and stops any pending SSE broadcast timer.
func (h *HTTPHandler) Close() {
	h.closeOnce.Do(func() {
		if h.unsubscribeQueue != nil {
			h.unsubscribeQueue()
		}
		h.sseMu.Lock()
		h.sseClosed = true
		if h.sseBroadcastTimer != nil {
			h.sseBroadcastTimer.Stop()
			h.sseBroadcastTimer = nil
		}
		h.sseMu.Unlock()
	})
}

func (h *HTTPHandler) registerRoutes() {
	// Admin Auth API (public)
	h.mux.HandleFunc(contract.APIPathAuthStatus, h.handleAuthStatus)
	h.mux.HandleFunc(contract.APIPathAuthLogin, h.handleAuthLogin)
	h.mux.HandleFunc(contract.APIPathAuthLogout, h.handleAuthLogout)

	// REST & SSE API (admin-protected unless agent/bootstrap endpoint)
	h.mux.HandleFunc(contract.RouteSnapshot, h.adminOnly(h.handleSnapshot))
	h.mux.HandleFunc(contract.APIPathEvents, h.adminOnly(h.handleEvents))
	h.mux.HandleFunc(contract.APIPathConsoleLogs, h.adminOnly(h.handleConsoleLogs))
	h.mux.HandleFunc(contract.APIPathConsoleClear, h.adminOnly(h.handleConsoleClear))
	h.mux.HandleFunc(contract.APIPathConfig, h.adminOnly(h.handleConfig))
	h.mux.HandleFunc(contract.APIPathSMBAutoShare, h.adminOnly(h.handleSMBAutoShare))
	h.mux.HandleFunc(contract.RouteSMBAutoSharePostInstall, h.adminOnly(h.handleSMBAutoSharePostInstall))
	h.mux.HandleFunc(contract.RouteSMBAutoShareCaptures, h.adminOnly(h.handleSMBAutoShareCaptures))
	h.mux.HandleFunc(routeCapturesStream, h.handleCaptureStream)
	h.mux.HandleFunc(contract.RouteOffice365Download, h.adminOnly(h.handleOffice365Download))
	h.mux.HandleFunc(contract.RouteOffice365ConfigXML, h.handleOffice365ConfigXML)
	h.mux.HandleFunc(contract.RouteOffice365InstallCmd, h.handleOffice365InstallCmd)
	h.mux.HandleFunc(contract.RoutePostInstallFiles, h.handlePostInstallFiles)
	h.mux.HandleFunc(contract.RouteWingetResolve, h.handleWingetResolve)
	h.mux.HandleFunc(contract.RouteWingetDownload, h.handleWingetDownload)
	h.mux.HandleFunc(contract.RouteWinRunnerMeta, h.handleWindowsRunnerMeta)
	h.mux.HandleFunc(contract.RouteWinRunnerBinary, h.handleWindowsRunnerBinary)
	h.mux.HandleFunc(contract.RouteClientsRegister, h.handleClientRegister)
	h.mux.HandleFunc(contract.APIPathClientsApproveAll, h.adminOnly(h.handleApproveAll))
	h.mux.HandleFunc(contract.RouteMulticastStart, h.adminOnly(h.handleMulticastStart))
	h.mux.HandleFunc(contract.RouteMulticastCancel, h.adminOnly(h.handleMulticastCancel))
	h.mux.HandleFunc(contract.RouteMulticastProbe, h.adminOnly(h.handleMulticastProbe))
	h.mux.HandleFunc(contract.RouteNetProbe, h.handleNetProbe)
	h.mux.HandleFunc(contract.RouteNetworkProbeAll, h.adminOnly(h.handleNetworkProbeAll))
	h.mux.HandleFunc(contract.RouteLANScan, h.adminOnly(h.handleLANScan))
	h.mux.HandleFunc(contract.RouteLANFixCmd, h.handleLANFixCmd)
	h.mux.HandleFunc(contract.RouteRuntimeNetwork, h.adminOnly(h.handleRuntimeNetwork))
	h.mux.HandleFunc(contract.RouteWinAgents, h.adminOnly(h.handleWinAgentsList))
	h.mux.HandleFunc(contract.RouteWinAgentsRegister, h.handleWinAgentRegister)
	h.mux.HandleFunc(contract.RouteWinAgentsDispatch, h.adminOnly(h.handleWinAgentDispatch))
	h.mux.HandleFunc(contract.RouteWinAgentsOneShotManifest, h.handleWinAgentOneShotManifest)
	h.mux.HandleFunc(contract.RouteWinAgentsPrefix+"/", h.handleWinAgentSubroute)
	h.mux.HandleFunc(contract.RouteWinRunCmd, h.handleWinRunCmd)
	h.mux.HandleFunc(contract.RouteWinInstallAgentCmd, h.handleWinInstallAgentCmd)
	h.mux.HandleFunc(contract.RouteWinUninstallAgentCmd, h.handleWinUninstallAgentCmd)
	h.mux.HandleFunc(contract.RouteUploadPage, h.handleUploadPage)
	h.mux.HandleFunc(contract.RouteUploads, h.handleUploads)
	h.mux.HandleFunc(contract.RouteUploadsArchive, h.adminOnly(h.handleUploadsArchive))
	h.mux.HandleFunc(contract.RouteUploadsPrefix+"/", h.adminOnly(h.handleUploadSubroute))
	h.mux.HandleFunc(contract.APIPathServerUpdate, h.adminOnly(h.handleServerUpdateStatus))
	h.mux.HandleFunc(contract.APIPathServerUpdateCheck, h.adminOnly(h.handleServerUpdateCheck))
	h.mux.HandleFunc(contract.APIPathServerUpdateApply, h.adminOnly(h.handleServerUpdateApply))
	h.mux.HandleFunc(contract.RoutePluginsDownloadTeraByte, h.adminOnly(h.handleDownloadTeraBytePlugin))
	h.mux.HandleFunc(contract.RoutePluginsImportTeraByte, h.adminOnly(h.handleImportTeraBytePlugin))
	h.mux.HandleFunc(contract.RouteClientsPrefix+"/", h.handleClientSubroute)

	// PXE Boot Scripts & Static Assets
	h.mux.HandleFunc(contract.RouteBootIPXE, h.handleBootIPXE)
	h.mux.HandleFunc(contract.RouteBootGRUB, h.handleBootGRUB)
	h.mux.HandleFunc(contract.RouteBootBCDPrefix, h.handleBootBCD)
	h.mux.HandleFunc(contract.RouteBootWinPEUEFIPrefix, h.handleBootWinPEUEFI)
	h.mux.HandleFunc(contract.RouteBootWinPEISOPrefix, h.handleBootWinPEISO)
	h.mux.HandleFunc(contract.RouteBootAssetsPrefix, h.serveAssetDir(contract.RouteBootAssetsPrefix, "chưa cấu hình thư mục bootassets", (*Scanner).BootAssetsDir))

	// Imaging, Plugins, WinPE (HTTP Range supported via http.ServeFile)
	h.mux.HandleFunc(contract.RouteImagesPrefix, h.serveAssetDir(contract.RouteImagesPrefix, "chưa cấu hình thư mục images", (*Scanner).ImagesDir))
	h.mux.HandleFunc(contract.RoutePluginsPrefix, h.serveAssetDir(contract.RoutePluginsPrefix, "chưa cấu hình thư mục plugins", (*Scanner).PluginsDir))
	h.mux.HandleFunc(contract.RouteWinPEPrefix, h.serveAssetDir(contract.RouteWinPEPrefix, "chưa cấu hình thư mục winpe", (*Scanner).WinPEDir))
	h.mux.HandleFunc(contract.RoutePostInstallPrefix, h.serveAssetDir(contract.RoutePostInstallPrefix, "chưa cấu hình thư mục postinstall", (*Scanner).PostInstallDir))

	// Embedded Offline Web UI with guarded History API SPA fallback
	h.mux.Handle("/", newSPAHandler(webui.FS))
}

var spaReservedPrefixes = []string{
	"/api/",
	"/boot/",
	"/images/",
	"/plugins/",
	"/winpe/",
	"/postinstall/",
	"/win/",
	"/lan/",
	"/upload",
	"/assets/",
}

func isSPARoute(cleanedPath string) bool {
	if cleanedPath == "/api" {
		return false
	}
	for _, prefix := range spaReservedPrefixes {
		if strings.HasPrefix(cleanedPath, prefix) {
			return false
		}
	}
	return path.Ext(cleanedPath) == ""
}

func newSPAHandler(fsys fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			fileServer.ServeHTTP(w, r)
			return
		}
		cleaned := path.Clean("/" + r.URL.Path)
		if cleaned == "/" {
			fileServer.ServeHTTP(w, r)
			return
		}
		rel := strings.TrimPrefix(cleaned, "/")
		if info, err := fs.Stat(fsys, rel); err == nil && !info.IsDir() {
			fileServer.ServeHTTP(w, r)
			return
		}
		if !isSPARoute(cleaned) {
			http.NotFound(w, r)
			return
		}
		indexHTML, err := fs.ReadFile(fsys, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(indexHTML)
		}
	})
}

// ServeHTTP enforces raw path traversal rejection on file routes before dispatching to ServeMux.
func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if isFileRoute(r.URL.Path) && hasTraversalAttempt(r) {
		writeJSONError(w, http.StatusForbidden, "đường dẫn không hợp lệ")
		return
	}
	// UEFI HTTP Boot shimx64.efi constructs "/boot/assets//grubx64.efi" when loading its
	// second-stage binary. Collapse repeated slashes before ServeMux so Go does not emit
	// a 301 Moved Permanently redirect (which shim rejects as EFI_HTTP_ERROR 0x23).
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		strings.HasPrefix(r.URL.Path, contract.RouteBootAssetsPrefix) &&
		strings.Contains(r.URL.Path, "//") {
		r2 := r.Clone(r.Context())
		for strings.Contains(r2.URL.Path, "//") {
			r2.URL.Path = strings.ReplaceAll(r2.URL.Path, "//", "/")
		}
		if r2.URL.RawPath != "" {
			for strings.Contains(r2.URL.RawPath, "//") {
				r2.URL.RawPath = strings.ReplaceAll(r2.URL.RawPath, "//", "/")
			}
		}
		h.mux.ServeHTTP(w, r2)
		return
	}
	h.mux.ServeHTTP(w, r)
}

func isFileRoute(path string) bool {
	return strings.HasPrefix(path, contract.RouteImagesPrefix) ||
		strings.HasPrefix(path, contract.RoutePluginsPrefix) ||
		strings.HasPrefix(path, contract.RouteWinPEPrefix) ||
		strings.HasPrefix(path, contract.RouteBootAssetsPrefix) ||
		strings.HasPrefix(path, contract.RouteBootBCDPrefix) ||
		strings.HasPrefix(path, contract.RoutePostInstallPrefix)
}

func hasTraversalAttempt(r *http.Request) bool {
	raw := strings.ToLower(r.URL.EscapedPath() + " " + r.RequestURI)
	return strings.Contains(raw, "..") ||
		strings.Contains(raw, "%2e%2e") ||
		strings.Contains(raw, "%5c") ||
		strings.Contains(raw, "\\") ||
		strings.Contains(raw, "%00")
}

// SetServerNetwork updates the active server IP and interface name used by HTTP handlers and snapshots.
func (h *HTTPHandler) SetServerNetwork(serverIP, ifaceName string) {
	h.netMu.Lock()
	h.serverIP = strings.TrimSpace(serverIP)
	h.ifaceName = strings.TrimSpace(ifaceName)
	h.netMu.Unlock()
	h.globalRev.Add(1)
}

func (h *HTTPHandler) currentServerNetwork() (string, string) {
	h.netMu.RLock()
	defer h.netMu.RUnlock()
	return h.serverIP, h.ifaceName
}

func (h *HTTPHandler) isPXEActive() bool {
	if h.pxeActive == nil {
		return false
	}
	return h.pxeActive()
}

func (h *HTTPHandler) runtimeNetworkStatus() *contract.RuntimeNetworkStatus {
	if h.runtimeNet == nil {
		return nil
	}
	st := h.runtimeNet.Status()
	if h.queue != nil {
		if reason := h.queue.ActiveImagingBusyReason(); reason != "" {
			st.Busy = true
			st.BusyReason = reason
		}
	}
	return &st
}

func (h *HTTPHandler) buildSnapshot() contract.ServerSnapshot {
	serverIP, ifaceName := h.currentServerNetwork()
	snap := h.queue.Snapshot(serverIP, ifaceName, h.httpPort, h.isPXEActive())
	if h.winRunner != nil {
		_, snap.WindowsRunner = h.winRunner.Resolve()
	}
	if h.office365 != nil {
		postSMB := ""
		if h.queue != nil {
			postSMB = h.queue.PostInstallSMBShareURL(serverIP)
		}
		st := h.office365.Status(serverIP, h.httpPort, postSMB)
		snap.Office365 = &st
	}
	if h.lanScanner != nil {
		rep := h.lanScanner.Status(serverIP, h.httpPort)
		snap.LANScan = &rep
	}
	snap.RuntimeNetwork = h.runtimeNetworkStatus()
	if h.serverUpdater != nil {
		st := h.serverUpdater.Status()
		snap.ServerUpdate = &st
	}
	if h.winAgents != nil {
		agents, onlineCnt, busyCnt := h.winAgents.Snapshot()
		snap.WinAgents = agents
		token := h.agentToken()
		discActive := h.discoveryActive != nil && h.discoveryActive()
		srvURL := ""
		if serverIP != "" && h.httpPort > 0 {
			srvURL = fmt.Sprintf("http://%s:%d", serverIP, h.httpPort)
		}
		snap.WinAgent = &contract.WinAgentServerInfo{
			ClusterToken:         token,
			DiscoveryPort:        contract.WinAgentDiscoveryPort,
			DiscoveryActive:      discActive,
			OneShotCmdURL:        srvURL + contract.RouteWinRunCmd,
			InstallAgentCmdURL:   srvURL + contract.RouteWinInstallAgentCmd,
			UninstallAgentCmdURL: srvURL + contract.RouteWinUninstallAgentCmd,
			OnlineCount:          onlineCnt,
			BusyCount:            busyCnt,
		}
	}
	return snap
}

// BroadcastSnapshot pushes the latest ServerSnapshot to all connected SSE clients.
// It skips snapshot construction entirely when no SSE listeners are connected and
// coalesces rapid bursts (leading + trailing edge) to avoid saturating disk/CPU on
// multi-client progress updates.
func (h *HTTPHandler) BroadcastSnapshot() {
	h.sseMu.Lock()
	if h.sseClosed || len(h.sseClients) == 0 {
		h.sseMu.Unlock()
		return
	}
	minInterval := h.sseMinInterval
	if minInterval <= 0 {
		minInterval = defaultSnapshotBroadcastMinInterval
	}
	if !h.sseLastBroadcast.IsZero() {
		if wait := minInterval - time.Since(h.sseLastBroadcast); wait > 0 {
			if h.sseBroadcastTimer == nil {
				h.sseBroadcastTimer = time.AfterFunc(wait, h.flushCoalescedSnapshot)
			}
			h.sseMu.Unlock()
			return
		}
	}
	h.sseLastBroadcast = time.Now()
	if h.sseBroadcastTimer != nil {
		h.sseBroadcastTimer.Stop()
		h.sseBroadcastTimer = nil
	}
	h.sseMu.Unlock()

	h.pushSnapshotNow()
}

func (h *HTTPHandler) flushCoalescedSnapshot() {
	h.sseMu.Lock()
	h.sseBroadcastTimer = nil
	if h.sseClosed || len(h.sseClients) == 0 {
		h.sseMu.Unlock()
		return
	}
	h.sseLastBroadcast = time.Now()
	h.sseMu.Unlock()

	h.pushSnapshotNow()
}

func (h *HTTPHandler) currentStateRev() uint64 {
	rev := h.globalRev.Load()
	if h.queue != nil {
		rev += h.queue.StateRev()
	}
	return rev
}

// NotifyStateChange bumps globalRev (for non-queue mutations such as WinAgentManager,
// Office365Manager, LANScanManager, ServerUpdater, or network/plugin changes) and
// schedules a coalesced SSE snapshot/delta broadcast.
func (h *HTTPHandler) NotifyStateChange() {
	h.notifyStateChange()
}

func (h *HTTPHandler) notifyStateChange() {
	h.globalRev.Add(1)
	h.BroadcastSnapshot()
}

func (h *HTTPHandler) hasSSEClients() bool {
	h.sseMu.Lock()
	active := !h.sseClosed && len(h.sseClients) > 0
	h.sseMu.Unlock()
	return active
}

func (h *HTTPHandler) getOrBuildCachedSnapshot(force bool) (*cachedSnapshot, error) {
	_, cur, err := h.getOrBuildSnapshotPair(force, h.hasSSEClients())
	return cur, err
}

func (h *HTTPHandler) getOrBuildSnapshotPair(force, needDelta bool) (prev, cur *cachedSnapshot, err error) {
	curRev := h.currentStateRev()
	if !force {
		if c := h.snapCache.Load(); c != nil && c.rev == curRev && (!needDelta || c.deltaReady) {
			return c, c, nil
		}
	}

	h.snapBuildMu.Lock()
	defer h.snapBuildMu.Unlock()

	curRev = h.currentStateRev()
	prev = h.snapCache.Load()
	if !force && prev != nil && prev.rev == curRev && (!needDelta || prev.deltaReady) {
		return prev, prev, nil
	}

	snap := h.buildSnapshot()
	snap.Rev = curRev
	jsonData, err := json.Marshal(snap)
	if err != nil {
		return prev, nil, err
	}
	sseFrame := make([]byte, 0, len(jsonData)+24)
	sseFrame = append(sseFrame, "data: "...)
	sseFrame = append(sseFrame, jsonData...)
	sseFrame = append(sseFrame, '\n', '\n')

	sum := sha256.Sum256(jsonData)
	c := &cachedSnapshot{
		rev:      curRev,
		builtAt:  time.Now(),
		etag:     fmt.Sprintf(`"%x"`, sum[:8]),
		jsonData: jsonData,
		sseFrame: sseFrame,
		snap:     snap,
	}
	if needDelta {
		clientJSON := make(map[string][]byte, len(snap.Clients))
		for i := range snap.Clients {
			if raw, mErr := json.Marshal(snap.Clients[i]); mErr == nil {
				clientJSON[snap.Clients[i].ID] = raw
			}
		}
		multicastRaw, _ := json.Marshal(snap.Multicast)
		networkRaw, _ := json.Marshal(snap.Network)

		baseCopy := snap
		baseCopy.Rev = 0
		baseCopy.Clients = nil
		baseCopy.ActiveSlots = 0
		baseCopy.MaxSlots = 0
		baseCopy.Multicast = contract.MulticastStatus{}
		baseCopy.Network = contract.NetworkHealthSnapshot{}
		baseCopy.ServerTime = time.Time{}
		baseBytes, _ := json.Marshal(baseCopy)

		c.deltaReady = true
		c.clientJSON = clientJSON
		c.baseDigest = sha256.Sum256(baseBytes)
		c.multicastRaw = multicastRaw
		c.networkRaw = networkRaw
	}
	h.snapCache.Store(c)
	return prev, c, nil
}

func buildClientDeltaFrame(prev, cur *cachedSnapshot) []byte {
	if prev == nil || cur == nil || !prev.deltaReady || !cur.deltaReady || cur.rev <= prev.rev {
		return nil
	}
	if prev.baseDigest != cur.baseDigest {
		return nil
	}

	var changed []contract.ClientStatus
	for i := range cur.snap.Clients {
		id := cur.snap.Clients[i].ID
		curRaw, ok := cur.clientJSON[id]
		if !ok {
			changed = append(changed, cur.snap.Clients[i])
			continue
		}
		if prevRaw, existed := prev.clientJSON[id]; !existed || !bytes.Equal(prevRaw, curRaw) {
			changed = append(changed, cur.snap.Clients[i])
		}
	}

	var removed []string
	for id := range prev.clientJSON {
		if _, exists := cur.clientJSON[id]; !exists {
			removed = append(removed, id)
		}
	}

	delta := contract.ClientDelta{
		BaseRev:    prev.rev,
		Rev:        cur.rev,
		Clients:    changed,
		RemovedIDs: removed,
		ServerTime: cur.snap.ServerTime,
	}
	if cur.snap.ActiveSlots != prev.snap.ActiveSlots {
		v := cur.snap.ActiveSlots
		delta.ActiveSlots = &v
	}
	if cur.snap.MaxSlots != prev.snap.MaxSlots {
		v := cur.snap.MaxSlots
		delta.MaxSlots = &v
	}
	if !bytes.Equal(prev.multicastRaw, cur.multicastRaw) {
		mc := cur.snap.Multicast
		delta.Multicast = &mc
	}
	if !bytes.Equal(prev.networkRaw, cur.networkRaw) {
		net := cur.snap.Network
		delta.Network = &net
	}

	data, err := json.Marshal(delta)
	if err != nil {
		return nil
	}
	frame := make([]byte, 0, len(data)+28)
	frame = append(frame, "event: client_delta\ndata: "...)
	frame = append(frame, data...)
	frame = append(frame, '\n', '\n')

	if len(frame) >= len(cur.sseFrame) {
		return nil
	}
	return frame
}

func (h *HTTPHandler) pushSnapshotNow() {
	if !h.hasSSEClients() {
		return
	}
	prev, c, err := h.getOrBuildSnapshotPair(false, true)
	if err != nil {
		return
	}
	frame := c.sseFrame
	if deltaFrame := buildClientDeltaFrame(prev, c); deltaFrame != nil {
		frame = deltaFrame
	}

	h.sseMu.Lock()
	if h.sseClosed || len(h.sseClients) == 0 {
		h.sseMu.Unlock()
		return
	}
	for ch := range h.sseClients {
		select {
		case ch <- frame:
		default:
			// Drop stale frame if slow client buffer is full; replace with latest full snapshot
			// so the client stays consistent without missing a delta base_rev.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- c.sseFrame:
			default:
			}
		}
	}
	h.sseMu.Unlock()
}

func (h *HTTPHandler) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	c, err := h.getOrBuildCachedSnapshot(false)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("ETag", c.etag)
	if inm := r.Header.Get("If-None-Match"); inm != "" && inm == c.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(c.jsonData)
}

func (h *HTTPHandler) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming SSE không được hỗ trợ")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan []byte, 4)
	h.sseMu.Lock()
	h.sseClients[ch] = struct{}{}
	h.sseMu.Unlock()

	defer func() {
		h.sseMu.Lock()
		delete(h.sseClients, ch)
		h.sseMu.Unlock()
	}()

	var consoleCh <-chan ConsoleLogEntry
	if h.consoleLogs != nil {
		var unsubConsole func()
		consoleCh, unsubConsole = h.consoleLogs.Subscribe()
		defer unsubConsole()
	}

	// Push initial snapshot immediately from the shared cache.
	if c, err := h.getOrBuildCachedSnapshot(false); err == nil {
		_, _ = w.Write(c.sseFrame)
		flusher.Flush()
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-ch:
			if _, err := w.Write(frame); err != nil {
				return
			}
			flusher.Flush()
		case entry := <-consoleCh:
			if data, err := json.Marshal(entry); err == nil {
				if _, err := fmt.Fprintf(w, "event: console\ndata: %s\n\n", data); err != nil {
					return
				}
				flusher.Flush()
			}
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (h *HTTPHandler) serveAssetDir(prefix, missingMsg string, dirFn func(*Scanner) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeMethodNotAllowed(w, http.MethodGet)
			return
		}
		if h.scanner == nil {
			writeJSONError(w, http.StatusNotFound, missingMsg)
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, prefix)
		h.serveSafeFile(w, r, dirFn(h.scanner), rel)
	}
}

func (h *HTTPHandler) serveSafeFile(w http.ResponseWriter, r *http.Request, baseDir, relPath string) {
	target, err := resolveSafeFile(baseDir, relPath)
	if err != nil {
		if errors.Is(err, errPathForbidden) {
			writeJSONError(w, http.StatusForbidden, "truy cập đường dẫn bị từ chối")
			return
		}
		writeJSONError(w, http.StatusNotFound, "không tìm thấy tập tin")
		return
	}
	if h.broadcastHub != nil {
		h.broadcastHub.ServeFile(w, r, target)
		return
	}
	http.ServeFile(w, r, target)
}

func (h *HTTPHandler) resolveBaseURL(r *http.Request) string {
	return h.serverBaseURL(r)
}

func decodeJSONBody(r *http.Request, dst interface{}) error {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4*1024*1024))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{
		"error": msg,
	})
}

func writeMethodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeJSONError(w, http.StatusMethodNotAllowed, "phương thức HTTP không được hỗ trợ")
}

func writeCmdAttachment(w http.ResponseWriter, contentType, filename, script string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, script)
}

func (h *HTTPHandler) serverBaseURL(r *http.Request) string {
	serverIP, _ := h.currentServerNetwork()
	if serverIP != "" && h.httpPort > 0 {
		return fmt.Sprintf("http://%s:%d", serverIP, h.httpPort)
	}
	if r != nil && strings.TrimSpace(r.Host) != "" {
		return "http://" + strings.TrimSpace(r.Host)
	}
	return fmt.Sprintf("http://127.0.0.1:%d", h.httpPort)
}

func (h *HTTPHandler) adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.requireAdmin(w, r) {
			return
		}
		next(w, r)
	}
}

func (h *HTTPHandler) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if h.auth == nil {
		return true
	}
	authed, _ := h.auth.isAuthenticated(r)
	if authed {
		return true
	}
	writeJSONError(w, http.StatusUnauthorized, "yêu cầu đăng nhập quản trị viên (Admin PIN)")
	return false
}

func (h *HTTPHandler) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	authed, isLoopback := true, true
	if h.auth != nil {
		authed, isLoopback = h.auth.isAuthenticated(r)
	}
	hasPIN := false
	if h.queue != nil && h.queue.configStore != nil {
		hasPIN = h.queue.configStore.HasAdminPIN()
	}
	w.Header().Set("Cache-Control", "no-store")
	office365Ready := h.office365 != nil && h.office365.Status("", 0, "").Ready
	writeJSON(w, http.StatusOK, contract.AuthStatus{
		Authenticated:  authed,
		IsLoopback:     isLoopback,
		HasAdminPIN:    hasPIN,
		Office365Ready: office365Ready,
	})
}

func (h *HTTPHandler) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	ip := clientIPFromRequest(r)
	if h.auth != nil {
		if locked, retrySec := h.auth.checkLockout(ip); locked {
			writeJSONError(w, http.StatusTooManyRequests, fmt.Sprintf("nhập sai mã PIN quá nhiều lần, vui lòng thử lại sau %d giây", retrySec))
			return
		}
	}
	var req struct {
		PIN string `json:"pin"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "dữ liệu đăng nhập không hợp lệ: "+err.Error())
		return
	}
	if h.queue == nil || h.queue.configStore == nil || !h.queue.configStore.VerifyAdminPIN(req.PIN) {
		if h.auth != nil {
			h.auth.recordFailure(ip)
		}
		writeJSONError(w, http.StatusUnauthorized, "mã PIN quản trị không đúng")
		return
	}
	if h.auth != nil {
		h.auth.clearFailures(ip)
		token := h.auth.createSession()
		http.SetCookie(w, &http.Cookie{
			Name:     adminSessionCookieName,
			Value:    token,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   int(adminSessionTTL.Seconds()),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"is_loopback":   isLoopbackRequest(r),
	})
}

func (h *HTTPHandler) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if h.auth != nil {
		if c, err := r.Cookie(adminSessionCookieName); err == nil {
			h.auth.deleteSession(c.Value)
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": isLoopbackRequest(r),
		"is_loopback":   isLoopbackRequest(r),
	})
}

func (h *HTTPHandler) handleDownloadTeraBytePlugin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if h.scanner == nil {
		writeJSONError(w, http.StatusInternalServerError, "chưa cấu hình thư mục dữ liệu")
		return
	}
	if !h.terabyteMu.TryLock() {
		writeJSONError(w, http.StatusConflict, "đang tải plugin TeraByte imagel, vui lòng chờ hoàn tất")
		return
	}
	defer h.terabyteMu.Unlock()

	downloadURL := strings.TrimSpace(h.terabyteDownloadURL)
	download32URL := strings.TrimSpace(h.terabyteDownload32URL)
	if downloadURL == "" {
		downloadURL = contract.TeraByteDownloadURL
		if download32URL == "" {
			download32URL = contract.TeraByteDownload32URL
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	res, err := DownloadTeraByteImagelDual(ctx, h.terabyteHTTPClient, downloadURL, download32URL, h.scanner.RootDir())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("không thể tải TeraByte imagel: %v", err))
		return
	}
	h.notifyStateChange()
	writeJSON(w, http.StatusOK, contract.TeraByteDownloadResponse{
		OK:                  res.OK,
		BinaryPath:          res.BinaryPath,
		SizeBytes:           res.SizeBytes,
		SourceEntry:         res.SourceEntry,
		Arch:                res.Arch,
		UsedRange:           res.UsedRange,
		FallbackBinaryPath:  res.FallbackBinaryPath,
		FallbackSizeBytes:   res.FallbackSizeBytes,
		FallbackSourceEntry: res.FallbackSourceEntry,
		FallbackWarning:     res.FallbackWarning,
		Plugins:             h.scanner.ScanPlugins(),
	})
}

func (h *HTTPHandler) handleImportTeraBytePlugin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if h.scanner == nil {
		writeJSONError(w, http.StatusInternalServerError, "chưa cấu hình thư mục dữ liệu")
		return
	}
	if !h.terabyteMu.TryLock() {
		writeJSONError(w, http.StatusConflict, "đang xử lý plugin TeraByte imagel, vui lòng chờ hoàn tất")
		return
	}
	defer h.terabyteMu.Unlock()

	r.Body = http.MaxBytesReader(w, r.Body, maxTeraByteZipBytes+(4<<20))
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("không thể đọc file tải lên: %v", err))
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "thiếu trường 'file' (.zip hoặc imagel)")
		return
	}
	defer func() { _ = f.Close() }()

	res, err := ImportTeraByteImagelDual(f, hdr.Filename, h.scanner.RootDir())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("import TeraByte imagel thất bại: %v", err))
		return
	}
	h.notifyStateChange()
	writeJSON(w, http.StatusOK, contract.TeraByteDownloadResponse{
		OK:                  res.OK,
		BinaryPath:          res.BinaryPath,
		SizeBytes:           res.SizeBytes,
		SourceEntry:         res.SourceEntry,
		Arch:                res.Arch,
		UsedRange:           res.UsedRange,
		FallbackBinaryPath:  res.FallbackBinaryPath,
		FallbackSizeBytes:   res.FallbackSizeBytes,
		FallbackSourceEntry: res.FallbackSourceEntry,
		Plugins:             h.scanner.ScanPlugins(),
	})
}
