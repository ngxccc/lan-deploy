package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/protocol"
	"lan-deploy/internal/server/webui"
)

// NetworkInterfaceInfo describes an active IPv4 network interface on the server.
type NetworkInterfaceInfo struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
	CIDR string `json:"cidr"`
	MAC  string `json:"mac"`
}

// HTTPOptions configures callbacks and metadata for the HTTP API & Web UI server.
type HTTPOptions struct {
	ServerIP      string
	InterfaceName string
	HTTPPort      int
	IPXEGenerator func() string
	GRUBGenerator func() string
	PXEActive     func() bool
	Logger        func(string)
}

// HTTPHandler serves the embedded Web UI, REST/SSE control API, and PXE boot/image files.
type HTTPHandler struct {
	queue         *QueueManager
	scanner       *Scanner
	serverIP      string
	ifaceName     string
	httpPort      int
	ipxeGenerator func() string
	grubGenerator func() string
	pxeActive     func() bool
	logger        func(string)

	mux        *http.ServeMux
	sseMu      sync.Mutex
	sseClients map[chan []byte]struct{}
}

// NewHTTPHandler constructs an HTTPHandler decoupled from internal/pxe via callbacks.
func NewHTTPHandler(queue *QueueManager, scanner *Scanner, opts HTTPOptions) *HTTPHandler {
	h := &HTTPHandler{
		queue:         queue,
		scanner:       scanner,
		serverIP:      strings.TrimSpace(opts.ServerIP),
		ifaceName:     strings.TrimSpace(opts.InterfaceName),
		httpPort:      opts.HTTPPort,
		ipxeGenerator: opts.IPXEGenerator,
		grubGenerator: opts.GRUBGenerator,
		pxeActive:     opts.PXEActive,
		logger:        opts.Logger,
		mux:           http.NewServeMux(),
		sseClients:    make(map[chan []byte]struct{}),
	}

	if queue != nil {
		prevHook := queue.OnChange
		queue.OnChange = func() {
			if prevHook != nil {
				prevHook()
			}
			h.BroadcastSnapshot()
		}
	}

	h.registerRoutes()
	return h
}

func (h *HTTPHandler) registerRoutes() {
	// REST & SSE API
	h.mux.HandleFunc("/api/snapshot", h.handleSnapshot)
	h.mux.HandleFunc("/api/events", h.handleEvents)
	h.mux.HandleFunc("/api/interfaces", h.handleInterfaces)
	h.mux.HandleFunc("/api/time", h.handleTime)
	h.mux.HandleFunc("/api/config", h.handleConfig)
	h.mux.HandleFunc("/api/clients/register", h.handleClientRegister)
	h.mux.HandleFunc("/api/clients/approve-all", h.handleApproveAll)
	h.mux.HandleFunc("/api/clients/", h.handleClientSubroute)

	// PXE Boot Scripts & Static Assets
	h.mux.HandleFunc("/boot/boot.ipxe", h.handleBootIPXE)
	h.mux.HandleFunc("/boot/grub.cfg", h.handleBootGRUB)
	h.mux.HandleFunc("/boot/bcd/", h.handleBootBCD)
	h.mux.HandleFunc("/boot/assets/", h.handleBootAssets)

	// Imaging, Plugins, WinPE (HTTP Range supported via http.ServeFile)
	h.mux.HandleFunc("/images/", h.handleImages)
	h.mux.HandleFunc("/plugins/", h.handlePlugins)
	h.mux.HandleFunc("/winpe/", h.handleWinPE)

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
	h.mux.ServeHTTP(w, r)
}

func isFileRoute(path string) bool {
	return strings.HasPrefix(path, "/images/") ||
		strings.HasPrefix(path, "/plugins/") ||
		strings.HasPrefix(path, "/winpe/") ||
		strings.HasPrefix(path, "/boot/assets/") ||
		strings.HasPrefix(path, "/boot/bcd/")
}

func hasTraversalAttempt(r *http.Request) bool {
	raw := strings.ToLower(r.URL.EscapedPath() + " " + r.RequestURI)
	return strings.Contains(raw, "..") ||
		strings.Contains(raw, "%2e%2e") ||
		strings.Contains(raw, "%5c") ||
		strings.Contains(raw, "\\") ||
		strings.Contains(raw, "%00")
}

func (h *HTTPHandler) isPXEActive() bool {
	if h.pxeActive == nil {
		return false
	}
	return h.pxeActive()
}

func (h *HTTPHandler) buildSnapshot() protocol.ServerSnapshot {
	return h.queue.Snapshot(h.serverIP, h.ifaceName, h.httpPort, h.isPXEActive())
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
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (h *HTTPHandler) handleInterfaces(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	nics, err := ListActiveIPv4Interfaces()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, nics)
}

func (h *HTTPHandler) handleTime(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{
		"unix": time.Now().Unix(),
	})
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

	if err := h.queue.UpdateConfig(cfg); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, h.queue.Config())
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
	count := h.queue.ApproveAll()
	writeJSON(w, http.StatusOK, map[string]int{
		"approved": count,
	})
}

func (h *HTTPHandler) handleClientSubroute(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/clients/")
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
		cfg := h.queue.Config()
		var img protocol.ImageFile
		if h.scanner != nil && cfg.ImageName != "" {
			if found, ok := h.scanner.FindImage(cfg.ImageName); ok {
				img = found
			}
		}
		resp, err := h.queue.PollClient(clientID, h.resolveBaseURL(r), img)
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
		var upd protocol.ProgressUpdate
		if err := decodeJSONBody(r, &upd); err != nil {
			writeJSONError(w, http.StatusBadRequest, "dữ liệu tiến độ không hợp lệ: "+err.Error())
			return
		}
		if strings.TrimSpace(upd.ClientID) == "" {
			upd.ClientID = clientID
		}
		if err := h.queue.UpdateProgress(upd); err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})

	case "approve":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var req struct {
			TargetDisk string `json:"target_disk"`
			Hostname   string `json:"hostname"`
		}
		if r.Body != nil {
			err := decodeJSONBody(r, &req)
			if err != nil && !errors.Is(err, io.EOF) {
				writeJSONError(w, http.StatusBadRequest, "dữ liệu duyệt máy trạm không hợp lệ: "+err.Error())
				return
			}
		}
		if err := h.queue.ApproveClient(clientID, req.TargetDisk, req.Hostname); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		status, _ := h.queue.GetClient(clientID)
		writeJSON(w, http.StatusOK, status)

	case "reject":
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
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		if err := h.queue.CancelClient(clientID); err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})

	default:
		writeJSONError(w, http.StatusNotFound, "hành động không hỗ trợ")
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

func (h *HTTPHandler) handleBootBCD(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	mode := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/boot/bcd/"))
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

func (h *HTTPHandler) handleBootAssets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if h.scanner == nil {
		writeJSONError(w, http.StatusNotFound, "chưa cấu hình thư mục bootassets")
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/boot/assets/")
	h.serveSafeFile(w, r, h.scanner.BootAssetsDir(), rel)
}

func (h *HTTPHandler) handleImages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if h.scanner == nil {
		writeJSONError(w, http.StatusNotFound, "chưa cấu hình thư mục images")
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/images/")
	h.serveSafeFile(w, r, h.scanner.ImagesDir(), rel)
}

func (h *HTTPHandler) handlePlugins(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if h.scanner == nil {
		writeJSONError(w, http.StatusNotFound, "chưa cấu hình thư mục plugins")
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/plugins/")
	h.serveSafeFile(w, r, h.scanner.PluginsDir(), rel)
}

func (h *HTTPHandler) handleWinPE(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if h.scanner == nil {
		writeJSONError(w, http.StatusNotFound, "chưa cấu hình thư mục winpe")
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/winpe/")
	h.serveSafeFile(w, r, h.scanner.WinPEDir(), rel)
}

func (h *HTTPHandler) serveSafeFile(w http.ResponseWriter, r *http.Request, baseDir, relPath string) {
	target, err := resolveSafePath(baseDir, relPath)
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

var (
	errPathForbidden = errors.New("path forbidden")
	errPathNotFound  = errors.New("path not found")
)

func resolveSafePath(baseDir, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" ||
		strings.Contains(relPath, "\x00") ||
		strings.Contains(relPath, "\\") ||
		strings.Contains(relPath, "..") {
		return "", errPathForbidden
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", errPathNotFound
	}

	cleaned := filepath.Clean(relPath)
	if cleaned == "." || cleaned == string(filepath.Separator) || filepath.IsAbs(cleaned) {
		return "", errPathForbidden
	}

	absTarget, err := filepath.Abs(filepath.Join(absBase, cleaned))
	if err != nil {
		return "", errPathForbidden
	}

	relCheck, err := filepath.Rel(absBase, absTarget)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", errPathForbidden
	}

	info, err := os.Stat(absTarget)
	if err != nil {
		return "", errPathNotFound
	}
	if info.IsDir() {
		return "", errPathForbidden
	}
	return absTarget, nil
}

func (h *HTTPHandler) resolveBaseURL(r *http.Request) string {
	if h.serverIP != "" && h.httpPort > 0 {
		return fmt.Sprintf("http://%s:%d", h.serverIP, h.httpPort)
	}
	if r != nil && r.Host != "" {
		return "http://" + r.Host
	}
	return fmt.Sprintf("http://127.0.0.1:%d", h.httpPort)
}

// ListActiveIPv4Interfaces enumerates non-loopback UP network interfaces with IPv4 addresses.
func ListActiveIPv4Interfaces() ([]NetworkInterfaceInfo, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}

	out := make([]NetworkInterfaceInfo, 0)
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() {
				continue
			}
			out = append(out, NetworkInterfaceInfo{
				Name: iface.Name,
				IP:   ip4.String(),
				CIDR: ipNet.String(),
				MAC:  iface.HardwareAddr.String(),
			})
		}
	}
	return out, nil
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
