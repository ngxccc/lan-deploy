package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/netdiag"
	"lan-deploy/internal/pxe"
)

func (h *HTTPHandler) handleClientRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}

	var reg contract.ClientRegistration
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
	trimmed := strings.TrimPrefix(r.URL.Path, contract.RouteClientsPrefix+"/")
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
		upd := contract.ProgressUpdate{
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

	case "tbi-partitions":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var req struct {
			Partitions []contract.TBIImagePartition `json:"partitions"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "dữ liệu phân vùng .tbi không hợp lệ: "+err.Error())
			return
		}
		if err := h.queue.SetClientTBIPartitions(clientID, req.Partitions); err != nil {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})

	case "select-tbi-partition":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var req struct {
			PartID string `json:"part_id"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "dữ liệu chọn phân vùng không hợp lệ: "+err.Error())
			return
		}
		if err := h.queue.SelectClientTBIPartition(clientID, req.PartID); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		status, _ := h.queue.GetClient(clientID)
		writeJSON(w, http.StatusOK, status)

	case "capture":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var req contract.StartCaptureRequest
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "dữ liệu capture không hợp lệ: "+err.Error())
			return
		}
		cfg := h.queue.Config()
		serverIP, _ := h.currentServerNetwork()
		serverIP = strings.TrimSpace(serverIP)
		if serverIP == "" {
			serverIP = strings.Split(r.Host, ":")[0]
		}
		captureSMBURL := ""
		if serverIP != "" {
			captureSMBURL = fmt.Sprintf("//%s/%s", serverIP, defaultAutoSMBCapturesShareName)
		}
		status, err := h.queue.StartCapture(clientID, req, captureSMBURL, cfg.SMBUsername, cfg.SMBPassword)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, status)

	case "approve":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var req contract.ApproveClientRequest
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
		var identity contract.MachineIdentity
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
			LayoutOverride *contract.ClientLayoutOverride `json:"layout_override"`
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

	case "reboot":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		if err := h.queue.RequestClientPower(clientID, contract.PostActionReboot); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "reboot_queued"})

	case "shutdown":
		if !h.requireAdmin(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		if err := h.queue.RequestClientPower(clientID, contract.PostActionShutdown); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "shutdown_queued"})

	case "logs":
		h.handleClientLogs(w, r, clientID)

	case "netprobe":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		var probe contract.ClientNetworkProbe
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
		var res contract.MulticastProbeClientResult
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
			writeJSONError(w, http.StatusNotFound, "chưa có nhật ký cho máy trạm này")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, entry)

	case http.MethodPost:
		defer func() { _ = r.Body.Close() }()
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
		sizeBytes, truncated, err := h.queue.UpdateClientLogWithSource(clientID, r.Header.Get(contract.HeaderClientLogSource), raw)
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
	if r.URL.Query().Get("menu") != "1" {
		if isoName, ok := h.takePendingWinPE(clientIPFromRequest(r), r.Method == http.MethodGet); ok {
			serverIP, httpPort := h.resolveBootServerAddr(r)
			content = pxe.GenerateWinPEAutoBootIPXE(serverIP, httpPort, isoName)
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, content)
			}
			return
		}
	}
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
	mode := strings.ToLower(strings.TrimPrefix(r.URL.Path, contract.RouteBootBCDPrefix))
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

func (h *HTTPHandler) handleSMBAutoShareCaptures(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if h.scanner == nil || h.queue == nil || h.smbProvisioner == nil {
		writeJSONError(w, http.StatusInternalServerError, "chưa khởi tạo dịch vụ chia sẻ SMB máy chủ")
		return
	}
	serverIP, _ := h.currentServerNetwork()
	cfg := h.queue.Config()
	res, err := h.smbProvisioner.ProvisionCaptures(r.Context(), serverIP, h.scanner.CapturesDir(), cfg.SMBPassword)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.queue.InvalidateSMBDetection()
	// Persist credentials if the server did not yet have an SMB user configured.
	if strings.TrimSpace(cfg.SMBUsername) == "" || cfg.SMBPassword == "" {
		cfg.SMBUsername = res.Username
		cfg.SMBPassword = res.Password
		cfg.ClearSMBPassword = false
		if err := h.queue.UpdateConfig(cfg); err != nil {
			log.Printf("[SMB] WARN: lưu cấu hình SMB captures thất bại: %v", err)
		}
	}
	h.notifyStateChange()
	writeJSON(w, http.StatusOK, res)
}
