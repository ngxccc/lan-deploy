package server

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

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

	var cfg contract.DeployConfig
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
		var req contract.RuntimeNetworkUpdateRequest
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
		h.notifyStateChange()
		writeJSON(w, http.StatusOK, st)
	default:
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodPost)
	}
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
	h.notifyStateChange()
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
	h.notifyStateChange()
	if err != nil {
		if errors.Is(err, errServerUpdateBusy) || errors.Is(err, errServerUpdateRunning) {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if st.RestartRequired && h.onRestartRequested != nil {
		trigger := h.onRestartRequested
		go func() {
			time.Sleep(350 * time.Millisecond)
			trigger()
		}()
	}
}
