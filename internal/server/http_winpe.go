package server

import (
	"bytes"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/pxe"
)

const pendingWinPEBootTTL = 2 * time.Minute

type pendingWinPEEntry struct {
	isoName   string
	expiresAt time.Time
}

type cachedWinPEISO struct {
	modTime time.Time
	size    int64
	plan    *pxe.WinPEISOPlan
}

func (h *HTTPHandler) setPendingWinPE(clientIP, isoName string) {
	if clientIP == "" || isoName == "" {
		return
	}
	now := time.Now()
	h.winpeMu.Lock()
	defer h.winpeMu.Unlock()
	if h.pendingWinPE == nil {
		h.pendingWinPE = make(map[string]pendingWinPEEntry)
	}
	for k, v := range h.pendingWinPE {
		if now.After(v.expiresAt) {
			delete(h.pendingWinPE, k)
		}
	}
	h.pendingWinPE[clientIP] = pendingWinPEEntry{
		isoName:   isoName,
		expiresAt: now.Add(pendingWinPEBootTTL),
	}
}

func (h *HTTPHandler) takePendingWinPE(clientIP string, consume bool) (string, bool) {
	if clientIP == "" {
		return "", false
	}
	now := time.Now()
	h.winpeMu.Lock()
	defer h.winpeMu.Unlock()
	entry, ok := h.pendingWinPE[clientIP]
	if !ok {
		return "", false
	}
	if now.After(entry.expiresAt) {
		delete(h.pendingWinPE, clientIP)
		return "", false
	}
	if consume {
		delete(h.pendingWinPE, clientIP)
	}
	return entry.isoName, true
}

func (h *HTTPHandler) resolveBootServerAddr(r *http.Request) (string, int) {
	h.netMu.RLock()
	serverIP := strings.TrimSpace(h.serverIP)
	httpPort := h.httpPort
	h.netMu.RUnlock()

	if r != nil && strings.TrimSpace(r.Host) != "" {
		if host, portStr, err := net.SplitHostPort(r.Host); err == nil {
			if host != "" {
				serverIP = host
			}
			if p, perr := strconv.Atoi(portStr); perr == nil && p > 0 {
				httpPort = p
			}
		} else if !strings.Contains(r.Host, ":") {
			serverIP = strings.TrimSpace(r.Host)
		}
	}
	if serverIP == "" {
		serverIP = "127.0.0.1"
	}
	if httpPort <= 0 {
		httpPort = 8080
	}
	return serverIP, httpPort
}

func (h *HTTPHandler) resolveSafeWinPEISO(relISO string) (fullPath string, cleanRel string, ok bool) {
	if h.scanner == nil {
		return "", "", false
	}
	rel := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(relISO), "\\", "/"), "/")
	if rel == "" || strings.Contains(rel, "..") {
		return "", "", false
	}
	baseDir := h.scanner.WinPEDir()
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", "", false
	}
	target := filepath.Join(absBase, filepath.FromSlash(rel))
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", "", false
	}
	relCheck, err := filepath.Rel(absBase, absTarget)
	if err != nil || relCheck == "." || strings.HasPrefix(relCheck, "..") {
		return "", "", false
	}
	st, err := os.Stat(absTarget)
	if err != nil || st.IsDir() {
		return "", "", false
	}
	return absTarget, filepath.ToSlash(relCheck), true
}

func (h *HTTPHandler) inspectWinPEISO(fullPath, isoName string) (*pxe.WinPEISOPlan, error) {
	st, err := os.Stat(fullPath)
	if err != nil {
		return nil, err
	}

	h.winpeMu.Lock()
	if h.winpeISOCache != nil {
		if cached, ok := h.winpeISOCache[fullPath]; ok && cached.size == st.Size() && cached.modTime.Equal(st.ModTime()) {
			h.winpeMu.Unlock()
			return cached.plan, nil
		}
	}
	h.winpeMu.Unlock()

	plan, err := pxe.InspectWinPEISO(fullPath)
	if err != nil {
		return nil, err
	}
	if isoName != "" {
		plan.ISOName = isoName
	}

	h.winpeMu.Lock()
	if h.winpeISOCache == nil {
		h.winpeISOCache = make(map[string]cachedWinPEISO)
	}
	h.winpeISOCache[fullPath] = cachedWinPEISO{
		modTime: st.ModTime(),
		size:    st.Size(),
		plan:    plan,
	}
	h.winpeMu.Unlock()
	return plan, nil
}

// handleBootWinPEUEFI serves bootassets/ipxe.efi for a UEFI GRUB2 WinPE menu entry
// and records the selected ISO for the client IP so the subsequent /boot/boot.ipxe fetch
// auto-boots directly into wimboot for that ISO.
func (h *HTTPHandler) handleBootWinPEUEFI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if h.scanner == nil {
		writeJSONError(w, http.StatusNotFound, "chưa cấu hình thư mục custom/winpe hoặc bootassets")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, contract.RouteBootWinPEUEFIPrefix)
	if !strings.HasSuffix(rest, "/ipxe.efi") {
		writeJSONError(w, http.StatusNotFound, "đường dẫn WinPE UEFI không hợp lệ")
		return
	}
	relISO := strings.TrimSuffix(rest, "/ipxe.efi")
	_, cleanRel, ok := h.resolveSafeWinPEISO(relISO)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "không tìm thấy file WinPE ISO")
		return
	}

	if _, err := resolveSafeFile(h.scanner.BootAssetsDir(), "ipxe.efi"); err != nil {
		log.Printf("WARN: WinPE UEFI requested %s/ipxe.efi but bootassets/ipxe.efi is missing (%v) — run Update in WebUI to download ipxe.efi", cleanRel, err)
	}
	h.setPendingWinPE(clientIPFromRequest(r), cleanRel)
	h.serveSafeFile(w, r, h.scanner.BootAssetsDir(), "ipxe.efi")
}

// handleBootWinPEISO serves per-ISO wimboot iPXE scripts and streams files directly
// from inside the ISO9660/UDF image with HTTP Range support.
func (h *HTTPHandler) handleBootWinPEISO(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if h.scanner == nil {
		writeJSONError(w, http.StatusNotFound, "chưa cấu hình thư mục winpe")
		return
	}

	rest := strings.TrimPrefix(r.URL.Path, contract.RouteBootWinPEISOPrefix)
	switch {
	case strings.HasSuffix(rest, "/boot.ipxe"):
		relISO := strings.TrimSuffix(rest, "/boot.ipxe")
		fullPath, cleanRel, ok := h.resolveSafeWinPEISO(relISO)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "không tìm thấy file WinPE ISO")
			return
		}
		plan, _ := h.inspectWinPEISO(fullPath, cleanRel)
		serverIP, httpPort := h.resolveBootServerAddr(r)
		platform := strings.TrimSpace(r.URL.Query().Get("platform"))
		script := pxe.GenerateWinPEWimbootIPXE(serverIP, httpPort, cleanRel, platform, plan)

		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, script)
		}

	case strings.HasSuffix(rest, "/file"):
		relISO := strings.TrimSuffix(rest, "/file")
		fullPath, cleanRel, ok := h.resolveSafeWinPEISO(relISO)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "không tìm thấy file WinPE ISO")
			return
		}
		innerPath := strings.ToLower(strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(r.URL.Query().Get("path")), "\\", "/"), "/"))
		if innerPath == "" || strings.Contains(innerPath, "..") {
			writeJSONError(w, http.StatusBadRequest, "thiếu đường dẫn file bên trong ISO")
			return
		}
		plan, err := h.inspectWinPEISO(fullPath, cleanRel)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "không thể đọc cấu trúc WinPE ISO")
			return
		}
		entry, ok := plan.AllFiles[innerPath]
		if !ok || entry == nil {
			writeJSONError(w, http.StatusNotFound, "không tìm thấy file yêu cầu bên trong WinPE ISO")
			return
		}

		f, err := os.Open(fullPath)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "không thể mở file WinPE ISO")
			return
		}
		defer f.Close()

		st, err := f.Stat()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "không thể đọc thông tin WinPE ISO")
			return
		}
		rs := pxe.OpenISOFileReader(f, entry)
		if r.URL.Query().Get("uefi_bcd") == "1" && entry.Size > 0 && entry.Size <= 4*1024*1024 {
			if raw, rerr := io.ReadAll(rs); rerr == nil {
				patched, _ := pxe.PatchBCDForUEFI(raw)
				http.ServeContent(w, r, entry.Name, st.ModTime(), bytes.NewReader(patched))
				return
			}
		}
		http.ServeContent(w, r, entry.Name, st.ModTime(), rs)

	case strings.HasSuffix(rest, "/winpeshl.ini"):
		relISO := strings.TrimSuffix(rest, "/winpeshl.ini")
		if _, _, ok := h.resolveSafeWinPEISO(relISO); !ok {
			writeJSONError(w, http.StatusNotFound, "không tìm thấy file WinPE ISO")
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, pxe.GenerateWinPESetupWinpeshlINI())
		}

	case strings.HasSuffix(rest, "/install.cmd"):
		relISO := strings.TrimSuffix(rest, "/install.cmd")
		fullPath, cleanRel, ok := h.resolveSafeWinPEISO(relISO)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "không tìm thấy file WinPE ISO")
			return
		}
		plan, _ := h.inspectWinPEISO(fullPath, cleanRel)
		installPath := "sources/install.wim"
		if plan != nil && plan.InstallImage != nil {
			installPath = plan.InstallImage.ISOPath
		}
		smbShareURL := ""
		if h.queue != nil {
			smbShareURL = strings.TrimSpace(h.queue.Config().SMBShareURL)
		}
		serverIP, httpPort := h.resolveBootServerAddr(r)
		content := pxe.GenerateWinPESetupInstallCMD(serverIP, httpPort, cleanRel, installPath, smbShareURL)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, content)
		}

	default:
		writeJSONError(w, http.StatusNotFound, "đường dẫn WinPE ISO không hợp lệ")
	}
}
