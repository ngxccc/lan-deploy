package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/netdiag"
	"lan-deploy/internal/protocol"
	"lan-deploy/internal/server/webui"
	"lan-deploy/internal/wingetpkg"
)

// HTTPOptions configures callbacks and metadata for the HTTP API & Web UI server.
type HTTPOptions struct {
	ServerIP          string
	InterfaceName     string
	HTTPPort          int
	Version           string
	WindowsRunnerPath string
	WingetResolver    *wingetpkg.Resolver
	IPXEGenerator     func() string
	GRUBGenerator     func() string
	PXEActive         func() bool
	RuntimeNetwork    RuntimeNetworkController
	DiscoveryActive   func() bool
	ServerUpdater     *ServerUpdater
	ConsoleLogs       *ConsoleLogHub
}

// RuntimeNetworkController manages live NIC/DHCP/PXE configuration and hot-restarts.
type RuntimeNetworkController interface {
	Status() protocol.RuntimeNetworkStatus
	Apply(req protocol.RuntimeNetworkUpdateRequest) (protocol.RuntimeNetworkStatus, error)
}

// HTTPHandler serves the embedded Web UI, REST/SSE control API, and PXE boot/image files.
type HTTPHandler struct {
	queue         *QueueManager
	scanner       *Scanner
	netMu         sync.RWMutex
	serverIP      string
	ifaceName     string
	httpPort      int
	ipxeGenerator func() string
	grubGenerator func() string
	pxeActive     func() bool
	runtimeNet    RuntimeNetworkController

	mux              *http.ServeMux
	auth             *adminAuthManager
	smbProvisioner   *AutoSMBProvisioner
	office365        *Office365Manager
	lanScanner       *LANScanManager
	winAgents        *WinAgentManager
	discoveryActive  func() bool
	serverUpdater    *ServerUpdater
	winRunner        *WindowsRunnerResolver
	wingetResolver   *wingetpkg.Resolver
	consoleLogs      *ConsoleLogHub
	sseMu            sync.Mutex
	sseClients       map[chan []byte]struct{}
	unsubscribeQueue func()
	closeOnce        sync.Once
}

// NewHTTPHandler constructs an HTTPHandler decoupled from internal/pxe via callbacks.
func NewHTTPHandler(queue *QueueManager, scanner *Scanner, opts HTTPOptions) *HTTPHandler {
	rootDir := ""
	postInstallDir := ""
	if scanner != nil {
		rootDir = scanner.RootDir()
		postInstallDir = scanner.PostInstallDir()
	}
	h := &HTTPHandler{
		queue:          queue,
		scanner:        scanner,
		serverIP:       strings.TrimSpace(opts.ServerIP),
		ifaceName:      strings.TrimSpace(opts.InterfaceName),
		httpPort:       opts.HTTPPort,
		ipxeGenerator:  opts.IPXEGenerator,
		grubGenerator:  opts.GRUBGenerator,
		pxeActive:      opts.PXEActive,
		runtimeNet:     opts.RuntimeNetwork,
		mux:            http.NewServeMux(),
		auth:           newAdminAuthManager(),
		smbProvisioner: NewAutoSMBProvisioner(),
		office365:      NewOffice365Manager(postInstallDir),
		lanScanner:     NewLANScanManager(queue),
		winAgents:      NewWinAgentManager(queue),
		discoveryActive: opts.DiscoveryActive,
		serverUpdater:   opts.ServerUpdater,
		winRunner:      NewWindowsRunnerResolver(opts.WindowsRunnerPath, rootDir, opts.Version),
		wingetResolver: opts.WingetResolver,
		consoleLogs:    opts.ConsoleLogs,
		sseClients:     make(map[chan []byte]struct{}),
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
			OnChange: h.BroadcastSnapshot,
		})
	}

	if queue != nil {
		h.unsubscribeQueue = queue.Subscribe(h.BroadcastSnapshot)
	}

	h.registerRoutes()
	return h
}

// Close detaches the HTTP handler's QueueManager subscription cleanly.
func (h *HTTPHandler) Close() {
	h.closeOnce.Do(func() {
		if h.unsubscribeQueue != nil {
			h.unsubscribeQueue()
		}
	})
}

func (h *HTTPHandler) registerRoutes() {
	// Admin Auth API (public)
	h.mux.HandleFunc("/api/auth/status", h.handleAuthStatus)
	h.mux.HandleFunc("/api/auth/login", h.handleAuthLogin)
	h.mux.HandleFunc("/api/auth/logout", h.handleAuthLogout)

	// REST & SSE API (admin-protected unless agent/bootstrap endpoint)
	h.mux.HandleFunc("/api/snapshot", h.adminOnly(h.handleSnapshot))
	h.mux.HandleFunc("/api/events", h.adminOnly(h.handleEvents))
	h.mux.HandleFunc("/api/console/logs", h.adminOnly(h.handleConsoleLogs))
	h.mux.HandleFunc("/api/console/clear", h.adminOnly(h.handleConsoleClear))
	h.mux.HandleFunc("/api/config", h.adminOnly(h.handleConfig))
	h.mux.HandleFunc("/api/smb/auto-share", h.adminOnly(h.handleSMBAutoShare))
	h.mux.HandleFunc(contract.RouteSMBAutoSharePostInstall, h.adminOnly(h.handleSMBAutoSharePostInstall))
	h.mux.HandleFunc(contract.RouteOffice365Download, h.adminOnly(h.handleOffice365Download))
	h.mux.HandleFunc(contract.RouteOffice365ConfigXML, h.handleOffice365ConfigXML)
	h.mux.HandleFunc(contract.RouteOffice365InstallCmd, h.handleOffice365InstallCmd)
	h.mux.HandleFunc(protocol.RoutePostInstallFiles, h.handlePostInstallFiles)
	h.mux.HandleFunc(contract.RouteWingetResolve, h.handleWingetResolve)
	h.mux.HandleFunc(contract.RouteWinRunnerMeta, h.handleWindowsRunnerMeta)
	h.mux.HandleFunc(contract.RouteWinRunnerBinary, h.handleWindowsRunnerBinary)
	h.mux.HandleFunc(protocol.RouteClientsRegister, h.handleClientRegister)
	h.mux.HandleFunc("/api/clients/approve-all", h.adminOnly(h.handleApproveAll))
	h.mux.HandleFunc(protocol.RouteMulticastStart, h.adminOnly(h.handleMulticastStart))
	h.mux.HandleFunc(protocol.RouteMulticastCancel, h.adminOnly(h.handleMulticastCancel))
	h.mux.HandleFunc(protocol.RouteMulticastProbe, h.adminOnly(h.handleMulticastProbe))
	h.mux.HandleFunc(protocol.RouteNetProbe, h.handleNetProbe)
	h.mux.HandleFunc(protocol.RouteNetworkProbeAll, h.adminOnly(h.handleNetworkProbeAll))
	h.mux.HandleFunc(protocol.RouteLANScan, h.adminOnly(h.handleLANScan))
	h.mux.HandleFunc(protocol.RouteLANFixCmd, h.handleLANFixCmd)
	h.mux.HandleFunc(protocol.RouteRuntimeNetwork, h.adminOnly(h.handleRuntimeNetwork))
	h.mux.HandleFunc(contract.RouteWinAgents, h.adminOnly(h.handleWinAgentsList))
	h.mux.HandleFunc(contract.RouteWinAgentsRegister, h.handleWinAgentRegister)
	h.mux.HandleFunc(contract.RouteWinAgentsDispatch, h.adminOnly(h.handleWinAgentDispatch))
	h.mux.HandleFunc(contract.RouteWinAgentsOneShotManifest, h.handleWinAgentOneShotManifest)
	h.mux.HandleFunc(contract.RouteWinAgentsPrefix+"/", h.handleWinAgentSubroute)
	h.mux.HandleFunc(contract.RouteWinRunCmd, h.handleWinRunCmd)
	h.mux.HandleFunc(contract.RouteWinInstallAgentCmd, h.handleWinInstallAgentCmd)
	h.mux.HandleFunc(contract.RouteWinUninstallAgentCmd, h.handleWinUninstallAgentCmd)
	h.mux.HandleFunc("/api/server/update", h.adminOnly(h.handleServerUpdateStatus))
	h.mux.HandleFunc("/api/server/update/check", h.adminOnly(h.handleServerUpdateCheck))
	h.mux.HandleFunc("/api/server/update/apply", h.adminOnly(h.handleServerUpdateApply))
	h.mux.HandleFunc(protocol.RouteClientsPrefix+"/", h.handleClientSubroute)

	// PXE Boot Scripts & Static Assets
	h.mux.HandleFunc("/boot/boot.ipxe", h.handleBootIPXE)
	h.mux.HandleFunc("/boot/grub.cfg", h.handleBootGRUB)
	h.mux.HandleFunc(protocol.RouteBootBCDPrefix, h.handleBootBCD)
	h.mux.HandleFunc(protocol.RouteBootAssetsPrefix, h.serveAssetDir(protocol.RouteBootAssetsPrefix, "chưa cấu hình thư mục bootassets", (*Scanner).BootAssetsDir))

	// Imaging, Plugins, WinPE (HTTP Range supported via http.ServeFile)
	h.mux.HandleFunc(protocol.RouteImagesPrefix, h.serveAssetDir(protocol.RouteImagesPrefix, "chưa cấu hình thư mục images", (*Scanner).ImagesDir))
	h.mux.HandleFunc(protocol.RoutePluginsPrefix, h.serveAssetDir(protocol.RoutePluginsPrefix, "chưa cấu hình thư mục plugins", (*Scanner).PluginsDir))
	h.mux.HandleFunc(protocol.RouteWinPEPrefix, h.serveAssetDir(protocol.RouteWinPEPrefix, "chưa cấu hình thư mục winpe", (*Scanner).WinPEDir))
	h.mux.HandleFunc(protocol.RoutePostInstallPrefix, h.serveAssetDir(protocol.RoutePostInstallPrefix, "chưa cấu hình thư mục postinstall", (*Scanner).PostInstallDir))

	// Embedded Offline Web UI
	fileServer := http.FileServer(http.FS(webui.FS))
	h.mux.Handle("/", fileServer)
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
		strings.HasPrefix(r.URL.Path, protocol.RouteBootAssetsPrefix) &&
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
	return strings.HasPrefix(path, protocol.RouteImagesPrefix) ||
		strings.HasPrefix(path, protocol.RoutePluginsPrefix) ||
		strings.HasPrefix(path, protocol.RouteWinPEPrefix) ||
		strings.HasPrefix(path, protocol.RouteBootAssetsPrefix) ||
		strings.HasPrefix(path, protocol.RouteBootBCDPrefix) ||
		strings.HasPrefix(path, protocol.RoutePostInstallPrefix)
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

func (h *HTTPHandler) runtimeNetworkStatus() *protocol.RuntimeNetworkStatus {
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

func (h *HTTPHandler) buildSnapshot() protocol.ServerSnapshot {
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
			ClusterToken:       token,
			DiscoveryPort:      contract.WinAgentDiscoveryPort,
			DiscoveryActive:    discActive,
			OneShotCmdURL:        srvURL + contract.RouteWinRunCmd,
			InstallAgentCmdURL:   srvURL + contract.RouteWinInstallAgentCmd,
			UninstallAgentCmdURL: srvURL + contract.RouteWinUninstallAgentCmd,
			OnlineCount:        onlineCnt,
			BusyCount:          busyCnt,
		}
	}
	return snap
}

// BroadcastSnapshot pushes the latest ServerSnapshot to all connected SSE clients.
func (h *HTTPHandler) BroadcastSnapshot() {
	snap := h.buildSnapshot()
	payload, err := json.Marshal(snap)
	if err != nil {
		return
	}

	h.sseMu.Lock()
	for ch := range h.sseClients {
		select {
		case ch <- payload:
		default:
			// Drop stale frame if slow client buffer is full; replace with latest.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- payload:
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
	writeJSON(w, http.StatusOK, h.buildSnapshot())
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

	// Push initial snapshot immediately.
	if initial, err := json.Marshal(h.buildSnapshot()); err == nil {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", initial)
		flusher.Flush()
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case payload := <-ch:
			if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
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

func (h *HTTPHandler) handleConsoleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	entries := []ConsoleLogEntry{}
	maxEntries := defaultConsoleLogCapacity
	if h.consoleLogs != nil {
		entries = h.consoleLogs.Entries()
		maxEntries = h.consoleLogs.MaxEntries()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries":     entries,
		"max_entries": maxEntries,
	})
}

func (h *HTTPHandler) handleConsoleClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if h.consoleLogs != nil {
		h.consoleLogs.Clear()
	}
	writeJSON(w, http.StatusOK, map[string]any{"cleared": true})
}

func (h *HTTPHandler) handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}

	var cfg protocol.DeployConfig
	if err := decodeJSONBody(r, &cfg); err != nil {
		writeJSONError(w, http.StatusBadRequest, "dữ liệu cấu hình không hợp lệ: "+err.Error())
		return
	}

	pinChanged := strings.TrimSpace(cfg.AdminPIN) != ""
	if err := h.queue.UpdateConfig(cfg); err != nil {
		if errors.Is(err, ErrConfigPersist) {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if pinChanged && h.auth != nil {
		h.auth.clearAllSessions()
	}

	writeJSON(w, http.StatusOK, h.queue.MaskedConfig())
}

func (h *HTTPHandler) handleSMBAutoShare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if h.scanner == nil || h.queue == nil {
		writeJSONError(w, http.StatusInternalServerError, "máy chủ chưa sẵn sàng để cấu hình SMB")
		return
	}

	provisioner := h.smbProvisioner
	if provisioner == nil {
		provisioner = NewAutoSMBProvisioner()
	}
	serverIP, _ := h.currentServerNetwork()
	res, err := provisioner.Provision(r.Context(), serverIP, h.scanner.ImagesDir())
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errAutoSMBUnsupportedOS) {
			status = http.StatusBadRequest
		}
		writeJSONError(w, status, err.Error())
		return
	}

	cfg := h.queue.Config()
	cfg.SMBShareURL = res.ShareURL
	cfg.SMBUsername = res.Username
	cfg.SMBPassword = res.Password
	cfg.ClearSMBPassword = false

	if err := h.queue.UpdateConfig(cfg); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "đã share SMB nhưng lưu cấu hình thất bại: "+err.Error())
		return
	}
	h.queue.InvalidateSMBDetection()
	h.BroadcastSnapshot()

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"share_url":  res.ShareURL,
		"username":   res.Username,
		"share_name": res.ShareName,
		"config":     h.queue.MaskedConfig(),
	})
}

func (h *HTTPHandler) handlePostInstallFiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if h.scanner == nil {
		writeJSONError(w, http.StatusNotFound, "chưa cấu hình thư mục postinstall")
		return
	}
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	files, err := h.scanner.ListPostInstallPackFiles(kind, name)
	if err != nil {
		switch {
		case errors.Is(err, errPathForbidden):
			writeJSONError(w, http.StatusForbidden, "truy cập đường dẫn bị từ chối")
		case errors.Is(err, errPathNotFound):
			writeJSONError(w, http.StatusNotFound, "không tìm thấy gói post-install")
		default:
			writeJSONError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, protocol.PostInstallFileList{
		Kind:  kind,
		Name:  name,
		Files: files,
	})
}

func (h *HTTPHandler) handleClientRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}

	var reg protocol.ClientRegistration
	if err := decodeJSONBody(r, &reg); err != nil {
		writeJSONError(w, http.StatusBadRequest, "dữ liệu đăng ký máy trạm không hợp lệ: "+err.Error())
		return
	}

	if strings.TrimSpace(reg.IP) == "" {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			reg.IP = host
		} else {
			reg.IP = r.RemoteAddr
		}
	}

	status := h.queue.RegisterClient(reg)
	writeJSON(w, http.StatusOK, status)
}

func (h *HTTPHandler) handleApproveAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	res := h.queue.ApproveAll()
	writeJSON(w, http.StatusOK, res)
}

func (h *HTTPHandler) handleMulticastStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	sessionID, count, err := h.queue.ForceStartMulticast()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"session_id": sessionID,
		"clients":    count,
	})
}

func (h *HTTPHandler) handleMulticastCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	cancelled := h.queue.CancelMulticast()
	writeJSON(w, http.StatusOK, map[string]bool{
		"cancelled": cancelled,
	})
}

var netProbeZeroBuf = make([]byte, 64*1024)

func (h *HTTPHandler) handleNetProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	bytesToSend := netdiag.DefaultHTTPProbeBytes
	if raw := strings.TrimSpace(r.URL.Query().Get("bytes")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeJSONError(w, http.StatusBadRequest, "tham số bytes không hợp lệ")
			return
		}
		if n > netdiag.MaxHTTPProbeBytes {
			n = netdiag.MaxHTTPProbeBytes
		}
		bytesToSend = n
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(bytesToSend, 10))
	w.WriteHeader(http.StatusOK)
	remaining := bytesToSend
	for remaining > 0 {
		chunk := int64(len(netProbeZeroBuf))
		if remaining < chunk {
			chunk = remaining
		}
		n, err := w.Write(netProbeZeroBuf[:chunk])
		if err != nil || n == 0 {
			return
		}
		remaining -= int64(n)
	}
}

func (h *HTTPHandler) handleNetworkProbeAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	queued := h.queue.TriggerAllNetProbes()
	writeJSON(w, http.StatusOK, map[string]int{"queued": queued})
}

func (h *HTTPHandler) handleMulticastProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	report, err := h.queue.StartMulticastProbe()
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (h *HTTPHandler) handleClientSubroute(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, protocol.RouteClientsPrefix+"/")
	parts := strings.Split(trimmed, "/")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		writeJSONError(w, http.StatusNotFound, "endpoint không tồn tại")
		return
	}

	clientID := parts[0]
	action := parts[1]

	switch action {
	case "poll":
		if r.Method != http.MethodGet {
			writeMethodNotAllowed(w, http.MethodGet)
			return
		}
		resp, err := h.queue.PollClient(clientID, h.resolveBaseURL(r))
		if err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, resp)

	case "progress":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		// Pre-initialize sentinel values so omitted JSON fields preserve prior progress/speed while explicit 0 overrides.
		upd := protocol.ProgressUpdate{
			ProgressPercent: -1,
			SpeedMBps:       -1,
		}
		if err := decodeJSONBody(r, &upd); err != nil {
			writeJSONError(w, http.StatusBadRequest, "dữ liệu tiến độ không hợp lệ: "+err.Error())
			return
		}
		if strings.TrimSpace(upd.ClientID) == "" {
			upd.ClientID = clientID
		}
		if err := h.queue.UpdateProgress(upd); err != nil {
			if errors.Is(err, errClientTerminal) {
				writeJSONError(w, http.StatusConflict, err.Error())
				return
			}
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})

	case "approve":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var req protocol.ApproveClientRequest
		if r.Body != nil {
			err := decodeJSONBody(r, &req)
			if err != nil && !errors.Is(err, io.EOF) {
				writeJSONError(w, http.StatusBadRequest, "dữ liệu duyệt máy trạm không hợp lệ: "+err.Error())
				return
			}
		}
		if err := h.queue.ApproveClient(clientID, req); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		status, _ := h.queue.GetClient(clientID)
		writeJSON(w, http.StatusOK, status)

	case "identity":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var identity protocol.MachineIdentity
		if err := decodeJSONBody(r, &identity); err != nil {
			writeJSONError(w, http.StatusBadRequest, "dữ liệu nhận diện máy không hợp lệ: "+err.Error())
			return
		}
		status, err := h.queue.SetClientIdentity(clientID, identity)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, status)

	case "layout":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var body struct {
			LayoutOverride *protocol.ClientLayoutOverride `json:"layout_override"`
		}
		if err := decodeJSONBody(r, &body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "dữ liệu bố cục phân vùng không hợp lệ: "+err.Error())
			return
		}
		status, err := h.queue.SetClientLayout(clientID, body.LayoutOverride)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, status)

	case "reject":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		if err := h.queue.RejectClient(clientID); err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})

	case "cancel":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		if err := h.queue.CancelClient(clientID); err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})

	case "logs":
		h.handleClientLogs(w, r, clientID)

	case "netprobe":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var probe protocol.ClientNetworkProbe
		if err := decodeJSONBody(r, &probe); err != nil {
			writeJSONError(w, http.StatusBadRequest, "dữ liệu đo mạng không hợp lệ: "+err.Error())
			return
		}
		if err := h.queue.ReportClientNetProbe(clientID, probe); err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})

	case "multicast-probe":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var res protocol.MulticastProbeClientResult
		if err := decodeJSONBody(r, &res); err != nil {
			writeJSONError(w, http.StatusBadRequest, "dữ liệu kiểm tra Multicast không hợp lệ: "+err.Error())
			return
		}
		if err := h.queue.ReportClientMulticastProbe(clientID, res); err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})

	case "probe":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		if err := h.queue.TriggerClientNetProbe(clientID); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "queued"})

	case "multicast-kick":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		if err := h.queue.KickMulticastClient(clientID); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		status, _ := h.queue.GetClient(clientID)
		writeJSON(w, http.StatusOK, status)

	default:
		writeJSONError(w, http.StatusNotFound, "hành động không hỗ trợ")
	}
}

const maxClientLogUploadBytes = 256 * 1024

func (h *HTTPHandler) handleClientLogs(w http.ResponseWriter, r *http.Request, clientID string) {
	switch r.Method {
	case http.MethodGet:
		if !h.requireAdmin(w, r) {
			return
		}
		entry, ok := h.queue.GetClientLog(clientID)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "chưa có nhật ký Post-Install cho máy trạm này")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, entry)

	case http.MethodPost:
		defer r.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxClientLogUploadBytes+1))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "không thể đọc nhật ký gửi lên: "+err.Error())
			return
		}
		if len(raw) > maxClientLogUploadBytes {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "nhật ký vượt quá giới hạn 256 KiB")
			return
		}
		if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
			var body struct {
				Log string `json:"log"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				writeJSONError(w, http.StatusBadRequest, "JSON nhật ký không hợp lệ: "+err.Error())
				return
			}
			raw = []byte(body.Log)
		}
		sizeBytes, truncated, err := h.queue.UpdateClientLog(clientID, raw)
		if err != nil {
			switch {
			case errors.Is(err, errClientNotFound):
				writeJSONError(w, http.StatusNotFound, err.Error())
			case errors.Is(err, errClientLogInvalidState):
				writeJSONError(w, http.StatusConflict, err.Error())
			default:
				writeJSONError(w, http.StatusBadRequest, err.Error())
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":     "ok",
			"size_bytes": sizeBytes,
			"truncated":  truncated,
		})

	default:
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
	}
}

func (h *HTTPHandler) handleBootIPXE(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	content := "#!ipxe\necho LAN Deploy iPXE generator not configured\n"
	if h.ipxeGenerator != nil {
		content = h.ipxeGenerator()
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, content)
	}
}

func (h *HTTPHandler) handleBootGRUB(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	content := "# LAN Deploy GRUB generator not configured\n"
	if h.grubGenerator != nil {
		content = h.grubGenerator()
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, content)
	}
}

func (h *HTTPHandler) handleWindowsRunnerMeta(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	_, meta := h.winRunner.Resolve()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, meta)
}

func (h *HTTPHandler) handleWindowsRunnerBinary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodHead)
		return
	}
	path, meta := h.winRunner.Resolve()
	if !meta.Available || path == "" {
		writeJSONError(w, http.StatusNotFound, "chưa tìm thấy binary Windows lan-deploy.exe cho Post-Install (hãy build hoặc đặt lan-deploy.exe vào dist/ hoặc thư mục gốc)")
		return
	}
	w.Header().Set("Content-Type", "application/vnd.microsoft.portable-executable")
	w.Header().Set(contract.HeaderRunnerSHA256, meta.SHA256)
	w.Header().Set(contract.HeaderRunnerVersion, meta.Version)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, path)
}

func (h *HTTPHandler) handleBootBCD(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	mode := strings.ToLower(strings.TrimPrefix(r.URL.Path, protocol.RouteBootBCDPrefix))
	var filename string
	switch mode {
	case "legacy":
		filename = "bcd_legacy.template"
	case "uefi":
		filename = "bcd_uefi.template"
	default:
		writeJSONError(w, http.StatusNotFound, "chế độ BCD chỉ hỗ trợ legacy hoặc uefi")
		return
	}
	if h.scanner == nil {
		writeJSONError(w, http.StatusNotFound, "chưa cấu hình thư mục bootassets")
		return
	}
	h.serveSafeFile(w, r, h.scanner.BCDDir(), filename)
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
	http.ServeFile(w, r, target)
}
func (h *HTTPHandler) resolveBaseURL(r *http.Request) string {
	serverIP, _ := h.currentServerNetwork()
	if serverIP != "" && h.httpPort > 0 {
		return fmt.Sprintf("http://%s:%d", serverIP, h.httpPort)
	}
	if r != nil && r.Host != "" {
		return "http://" + r.Host
	}
	return fmt.Sprintf("http://127.0.0.1:%d", h.httpPort)
}

func decodeJSONBody(r *http.Request, dst interface{}) error {
	defer r.Body.Close()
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


// handleWingetResolve resolves a Winget Package ID into an official direct HTTPS installer
// (URL + SHA-256 + silent switches) and caches the result in memory so lab PCs running
// stripped Windows Lite (no winget.exe / Microsoft Store) share one upstream lookup.
func (h *HTTPHandler) handleWingetResolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "chỉ hỗ trợ GET")
		return
	}
	pkgID := strings.TrimSpace(r.URL.Query().Get("id"))
	if err := contract.ValidateWingetPackageID(pkgID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	resolved, err := h.wingetResolver.Resolve(r.Context(), pkgID)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("không tìm thấy gói %s trên winget-pkgs: %v", pkgID, err))
		return
	}
	writeJSON(w, http.StatusOK, resolved)
}

func (h *HTTPHandler) handleSMBAutoSharePostInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if h.scanner == nil || h.queue == nil {
		writeJSONError(w, http.StatusInternalServerError, "máy chủ chưa sẵn sàng để chia sẻ SMB postinstall/")
		return
	}
	provisioner := h.smbProvisioner
	if provisioner == nil {
		provisioner = NewAutoSMBProvisioner()
	}
	cfg := h.queue.Config()
	serverIP, _ := h.currentServerNetwork()
	res, err := provisioner.ProvisionPostInstall(r.Context(), serverIP, h.scanner.PostInstallDir(), cfg.SMBPassword)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errAutoSMBUnsupportedOS) {
			status = http.StatusBadRequest
		}
		writeJSONError(w, status, err.Error())
		return
	}
	if strings.TrimSpace(cfg.SMBUsername) == "" || cfg.SMBPassword == "" {
		cfg.SMBUsername = res.Username
		cfg.SMBPassword = res.Password
		cfg.ClearSMBPassword = false
		_ = h.queue.UpdateConfig(cfg)
	}
	h.queue.InvalidateSMBDetection()
	h.BroadcastSnapshot()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"share_url":  res.ShareURL,
		"username":   res.Username,
		"share_name": res.ShareName,
	})
}

func (h *HTTPHandler) handleOffice365Download(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if h.office365 == nil {
		writeJSONError(w, http.StatusInternalServerError, "máy chủ chưa khởi tạo Office365Manager")
		return
	}
	var reqCfg contract.Office365Config
	if r.Body != nil {
		_ = decodeJSONBody(r, &reqCfg)
	}
	var targetCfg *contract.Office365Config
	if strings.TrimSpace(reqCfg.ProductID) != "" {
		reqCfg.Enabled = true
		targetCfg = &reqCfg
	} else if h.queue != nil {
		cfg := h.queue.Config()
		if cfg.PostInstall.Office365 != nil {
			cp := *cfg.PostInstall.Office365
			cp.Enabled = true
			targetCfg = &cp
		}
	}
	if err := h.office365.StartDownload(targetCfg, h.BroadcastSnapshot); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errOffice365AlreadyDownloading) {
			status = http.StatusConflict
		}
		writeJSONError(w, status, err.Error())
		return
	}
	postSMB := ""
	if h.queue != nil {
		serverIP, _ := h.currentServerNetwork()
		postSMB = h.queue.PostInstallSMBShareURL(serverIP)
	}
	serverIP, _ := h.currentServerNetwork()
	writeJSON(w, http.StatusAccepted, h.office365.Status(serverIP, h.httpPort, postSMB))
}

func (h *HTTPHandler) handleOffice365ConfigXML(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	var cfg *contract.Office365Config
	if h.queue != nil {
		dc := h.queue.Config()
		cfg = dc.PostInstall.Office365
	}
	sourcePath := strings.TrimSpace(r.URL.Query().Get("source"))
	xmlStr, err := contract.RenderOffice365ConfigXML(cfg, sourcePath)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, xmlStr)
}

func (h *HTTPHandler) handleOffice365InstallCmd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode == "" {
		mode = "http"
	}
	var cfg *contract.Office365Config
	smbUser := ""
	smbPass := ""
	postSMB := ""
	if h.queue != nil {
		dc := h.queue.Config()
		cfg = dc.PostInstall.Office365
		smbUser = strings.TrimSpace(dc.SMBUsername)
		smbPass = dc.SMBPassword
		serverIP, _ := h.currentServerNetwork()
		postSMB = h.queue.PostInstallSMBShareURL(serverIP)
	}
	serverIP, _ := h.currentServerNetwork()
	serverURL := fmt.Sprintf("http://%s:%d", serverIP, h.httpPort)
	if host := strings.TrimSpace(r.Host); host != "" && serverIP == "" {
		serverURL = "http://" + host
	}
	script, err := RenderOffice365InstallCmd(mode, serverURL, postSMB, smbUser, smbPass, cfg)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	filename := "install-office365-http.cmd"
	if mode == "smb" {
		filename = "install-office365-smb.cmd"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, script)
}

func (h *HTTPHandler) handleLANScan(w http.ResponseWriter, r *http.Request) {
	if h.lanScanner == nil {
		writeJSONError(w, http.StatusInternalServerError, "chưa khởi tạo LAN Scanner")
		return
	}
	switch r.Method {
	case http.MethodGet:
		serverIP, _ := h.currentServerNetwork()
		writeJSON(w, http.StatusOK, h.lanScanner.Status(serverIP, h.httpPort))
	case http.MethodPost:
		serverIP, _ := h.currentServerNetwork()
		rep, err := h.lanScanner.StartScan(serverIP, h.httpPort, h.BroadcastSnapshot)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errLANScanInProgress) {
				status = http.StatusConflict
			}
			writeJSONError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, rep)
	default:
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
	}
}

func (h *HTTPHandler) handleLANFixCmd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	serverIP, _ := h.currentServerNetwork()
	serverURL := fmt.Sprintf("http://%s:%d", serverIP, h.httpPort)
	if host := strings.TrimSpace(r.Host); host != "" && serverIP == "" {
		serverURL = "http://" + host
	}
	script := RenderLANFixCmd(serverURL)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="lan-deploy-fix-lan.cmd"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, script)
}

func (h *HTTPHandler) handleRuntimeNetwork(w http.ResponseWriter, r *http.Request) {
	if h.runtimeNet == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "trình quản lý cấu hình mạng/PXE chưa được kích hoạt")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, h.runtimeNetworkStatus())
	case http.MethodPost:
		if h.queue != nil {
			if reason := h.queue.ActiveImagingBusyReason(); reason != "" {
				writeJSONError(w, http.StatusConflict, reason)
				return
			}
		}
		var req protocol.RuntimeNetworkUpdateRequest
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		st, err := h.runtimeNet.Apply(req)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		h.SetServerNetwork(st.IP, st.Interface)
		if h.queue != nil {
			if reason := h.queue.ActiveImagingBusyReason(); reason != "" {
				st.Busy = true
				st.BusyReason = reason
			}
		}
		h.BroadcastSnapshot()
		writeJSON(w, http.StatusOK, st)
	default:
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
	}
}

func (h *HTTPHandler) agentToken() string {
	if h.queue == nil {
		return ""
	}
	return strings.TrimSpace(h.queue.Config().AgentToken)
}

func (h *HTTPHandler) verifyAgentToken(r *http.Request) bool {
	expected := h.agentToken()
	if expected == "" {
		return true
	}
	got := strings.TrimSpace(r.Header.Get(contract.HeaderAgentToken))
	if got == "" {
		got = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	return got != "" && got == expected
}

func (h *HTTPHandler) handleWinAgentsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	agents, _, _ := h.winAgents.Snapshot()
	writeJSON(w, http.StatusOK, agents)
}

func (h *HTTPHandler) handleWinAgentRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if !h.verifyAgentToken(r) {
		writeJSONError(w, http.StatusUnauthorized, "cluster token không hợp lệ")
		return
	}
	var reg contract.WinAgentRegistration
	if err := decodeJSONBody(r, &reg); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if reg.IP == "" {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			reg.IP = host
		}
	}
	st, err := h.winAgents.Register(reg)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.BroadcastSnapshot()
	writeJSON(w, http.StatusOK, st)
}

func (h *HTTPHandler) handleWinAgentDispatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	var req contract.WinAgentDispatchRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	serverIP, _ := h.currentServerNetwork()
	srvURL := h.serverBaseURL(r)
	postSMB := ""
	var cfg protocol.DeployConfig
	if h.queue != nil {
		cfg = h.queue.Config()
		postSMB = h.queue.PostInstallSMBShareURL(serverIP)
	}
	resp, err := h.winAgents.Dispatch(req, cfg, srvURL, postSMB)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.BroadcastSnapshot()
	writeJSON(w, http.StatusOK, resp)
}

func (h *HTTPHandler) handleWinAgentOneShotManifest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if !h.verifyAgentToken(r) {
		writeJSONError(w, http.StatusUnauthorized, "cluster token không hợp lệ")
		return
	}
	rawGroups := strings.TrimSpace(r.URL.Query().Get("groups"))
	if rawGroups == "" {
		rawGroups = "all"
	}
	model := strings.TrimSpace(r.URL.Query().Get("model"))
	clientID := strings.TrimSpace(r.URL.Query().Get("client_id"))

	serverIP, _ := h.currentServerNetwork()
	srvURL := h.serverBaseURL(r)
	postSMB := ""
	var cfg protocol.DeployConfig
	if h.queue != nil {
		cfg = h.queue.Config()
		postSMB = h.queue.PostInstallSMBShareURL(serverIP)
	}
	manifest := BuildFilteredWinAgentManifest([]string{rawGroups}, model, cfg, srvURL, postSMB, clientID)
	writeJSON(w, http.StatusOK, manifest)
}

func (h *HTTPHandler) handleWinAgentSubroute(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, contract.RouteWinAgentsPrefix+"/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 2 || parts[0] == "" {
		writeJSONError(w, http.StatusNotFound, "đường dẫn win-agent không hợp lệ")
		return
	}
	agentID, sub := parts[0], parts[1]

	switch sub {
	case "poll":
		if r.Method != http.MethodGet {
			writeMethodNotAllowed(w, http.MethodGet)
			return
		}
		if !h.verifyAgentToken(r) {
			writeJSONError(w, http.StatusUnauthorized, "cluster token không hợp lệ")
			return
		}
		resp, ok := h.winAgents.Poll(agentID)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "máy Windows chưa đăng ký")
			return
		}
		if h.winRunner != nil {
			if _, meta := h.winRunner.Resolve(); meta.Available && meta.SHA256 != "" {
				resp.ServerBinarySHA256 = meta.SHA256
			}
		}
		if resp.Job != nil {
			h.BroadcastSnapshot()
		}
		writeJSON(w, http.StatusOK, resp)
	case "progress":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		if !h.verifyAgentToken(r) {
			writeJSONError(w, http.StatusUnauthorized, "cluster token không hợp lệ")
			return
		}
		var upd contract.WinAgentProgressUpdate
		if err := decodeJSONBody(r, &upd); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		st, ok := h.winAgents.ReportProgress(agentID, upd)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "máy Windows chưa đăng ký")
			return
		}
		h.BroadcastSnapshot()
		writeJSON(w, http.StatusOK, st)
	case "logs":
		switch r.Method {
		case http.MethodGet:
			if !h.requireAdmin(w, r) {
				return
			}
			content, ok := h.winAgents.GetLog(agentID)
			if !ok {
				writeJSONError(w, http.StatusNotFound, "không tìm thấy nhật ký máy Windows")
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, content)
		case http.MethodPost:
			if !h.verifyAgentToken(r) {
				writeJSONError(w, http.StatusUnauthorized, "cluster token không hợp lệ")
				return
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, contract.MaxPostInstallLogBytes+1024))
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "không thể đọc nội dung log")
				return
			}
			if !h.winAgents.SaveLog(agentID, string(body)) {
				writeJSONError(w, http.StatusNotFound, "máy Windows chưa đăng ký")
				return
			}
			h.BroadcastSnapshot()
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		default:
			writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
		}
	default:
		writeJSONError(w, http.StatusNotFound, "tác vụ win-agent không hỗ trợ")
	}
}

func (h *HTTPHandler) handleWinRunCmd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	script := RenderOneShotCmd(h.serverBaseURL(r), h.agentToken())
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="lan-deploy-run.cmd"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, script)
}

func (h *HTTPHandler) handleWinInstallAgentCmd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	script := RenderInstallAgentCmd(h.serverBaseURL(r), h.agentToken())
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="lan-deploy-install-agent.cmd"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, script)
}

func (h *HTTPHandler) handleWinUninstallAgentCmd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	script := RenderUninstallAgentCmd()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="lan-deploy-uninstall-agent.cmd"`)
	w.Header().Set("Cache-Control", "no-store")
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

func (h *HTTPHandler) handleServerUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "chỉ hỗ trợ GET")
		return
	}
	writeJSON(w, http.StatusOK, h.serverUpdater.Status())
}

func (h *HTTPHandler) handleServerUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "chỉ hỗ trợ POST")
		return
	}
	st, err := h.serverUpdater.Check(r.Context())
	if err != nil {
		if errors.Is(err, errServerUpdateRunning) {
			writeJSON(w, http.StatusConflict, st)
			return
		}
		writeJSON(w, http.StatusBadGateway, st)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (h *HTTPHandler) handleServerUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "chỉ hỗ trợ POST")
		return
	}
	st, err := h.serverUpdater.Apply(r.Context())
	if err != nil {
		if errors.Is(err, errServerUpdateBusy) || errors.Is(err, errServerUpdateRunning) {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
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
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": authed,
		"is_loopback":   isLoopback,
		"has_admin_pin": hasPIN,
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
