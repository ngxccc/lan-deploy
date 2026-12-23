package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"lan-deploy/internal/contract"
)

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
	h.notifyStateChange()

	cfgCopy := h.queue.MaskedConfig()
	writeJSON(w, http.StatusOK, contract.AutoShareSMBResponse{
		ShareURL:  res.ShareURL,
		Username:  res.Username,
		ShareName: res.ShareName,
		Config:    &cfgCopy,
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
	writeJSON(w, http.StatusOK, contract.PostInstallFileList{
		Kind:  kind,
		Name:  name,
		Files: files,
	})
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
		writeJSONError(w, http.StatusNotFound, "chưa tìm thấy binary Windows lan-deploy-agent.exe cho Post-Install/Agent (hãy build hoặc đặt lan-deploy-agent.exe vào dist/ hoặc cùng thư mục lan-deploy.exe)")
		return
	}
	w.Header().Set("Content-Type", "application/vnd.microsoft.portable-executable")
	w.Header().Set(contract.HeaderRunnerSHA256, meta.SHA256)
	w.Header().Set(contract.HeaderRunnerVersion, meta.Version)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, path)
}

// handleWingetResolve resolves a Winget Package ID into an official direct HTTPS installer
// (URL + SHA-256 + silent switches) and caches the result in memory so lab PCs running
// stripped Windows Lite (no winget.exe / Microsoft Store) share one upstream lookup.
func (h *HTTPHandler) handleWingetResolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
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
	if h.wingetCache != nil && h.wingetCache.CacheDir() != "" {
		resolved.LANDownloadURL = fmt.Sprintf("%s?id=%s", contract.RouteWingetDownload, url.QueryEscape(pkgID))
	}
	writeJSON(w, http.StatusOK, resolved)
}

// handleWingetDownload proxies and caches a resolved Winget-Lite installer on the LAN server
// so isolated lab PCs without Internet or DNS can download verified .msi/.exe files over LAN.
func (h *HTTPHandler) handleWingetDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodHead)
		return
	}
	if h.wingetCache == nil || h.wingetCache.CacheDir() == "" {
		writeJSONError(w, http.StatusInternalServerError, "chưa cấu hình thư mục cache Winget trên máy chủ")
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
	localPath, err := h.wingetCache.EnsureCached(r.Context(), resolved)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("không thể tải/cache gói %s trên LAN Server: %v", pkgID, err))
		return
	}
	if resolved.SHA256 != "" {
		w.Header().Set("X-Winget-SHA256", resolved.SHA256)
	}
	if resolved.Version != "" {
		w.Header().Set("X-Winget-Version", resolved.Version)
	}
	http.ServeFile(w, r, localPath)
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
	h.notifyStateChange()
	writeJSON(w, http.StatusOK, contract.AutoShareSMBResponse{
		ShareURL:  res.ShareURL,
		Username:  res.Username,
		ShareName: res.ShareName,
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
	if err := h.office365.StartDownload(targetCfg, h.notifyStateChange); err != nil {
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
		mode = "auto"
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
	filename := "install-office365.cmd"
	switch mode {
	case "smb":
		filename = "install-office365-smb.cmd"
	case "http":
		filename = "install-office365-http.cmd"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, script)
}
