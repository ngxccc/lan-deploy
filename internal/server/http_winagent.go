package server

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"lan-deploy/internal/contract"
)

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
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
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
	var cfg contract.DeployConfig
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
	var cfg contract.DeployConfig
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
	case "uploads":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		if !h.verifyAgentToken(r) {
			writeJSONError(w, http.StatusUnauthorized, "cluster token không hợp lệ")
			return
		}
		if h.uploads == nil {
			writeJSONError(w, http.StatusInternalServerError, "chưa khởi tạo kho lưu trữ tệp tải lên")
			return
		}
		meta := UploadSaveMeta{
			ClientID: agentID,
			Source:   contract.UploadSourceWinAgent,
		}
		if st, ok := h.winAgents.GetStatus(agentID); ok {
			meta.Hostname = st.Registration.Hostname
			meta.Sender = firstNonEmpty(st.DisplayName, st.Registration.Hostname, agentID)
			if st.Registration.IP != "" {
				meta.ClientIP = st.Registration.IP
			}
		}
		h.saveIncomingUpload(w, r, meta)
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
