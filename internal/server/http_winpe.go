package server

import (
	"bytes"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/iscsi"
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
	if rel == "" {
		return "", "", false
	}
	fullPath, err := resolveSafeFile(h.scanner.WinPEDir(), rel)
	if err != nil {
		return "", "", false
	}
	return fullPath, path.Clean(rel), true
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

	if _, err := resolveSafeFile(h.scanner.BootAssetsDir(), "pxe/ipxe.efi"); err != nil {
		log.Printf("WARN: WinPE UEFI requested ipxe.efi but bootassets/pxe/ipxe.efi is missing (%v) — run Update in WebUI to download ipxe.efi", err)
	}
	h.setPendingWinPE(clientIPFromRequest(r), cleanRel)
	h.serveSafeFile(w, r, h.scanner.BootAssetsDir(), "pxe/ipxe.efi")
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
		fallbackBMName := ""
		if plan.SelectBootMgrForPlatform(platform) == nil {
			_, fallbackBMName = h.resolveHostFallbackBootMgr(platform)
		}
		iscsiSANURI := ""
		if h.iscsiPort > 0 {
			iscsiSANURI = iscsi.BuildIPXESANURI(serverIP, h.iscsiPort, cleanRel)
		}
		script := pxe.GenerateWinPEWimbootIPXE(serverIP, httpPort, cleanRel, platform, plan, fallbackBMName, iscsiSANURI)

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

		st, err := os.Stat(fullPath)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "không thể đọc thông tin WinPE ISO")
			return
		}
		uefiBCD := r.URL.Query().Get("uefi_bcd") == "1"
		wimbootBCD := uefiBCD || r.URL.Query().Get("wimboot_bcd") == "1"
		serveDirect := func() {
			f, oerr := os.Open(fullPath)
			if oerr != nil {
				writeJSONError(w, http.StatusInternalServerError, "không thể mở file WinPE ISO")
				return
			}
			defer func() { _ = f.Close() }()
			rs := pxe.OpenISOFileReader(f, entry)
			if wimbootBCD && entry.Size > 0 && entry.Size <= 4*1024*1024 {
				if raw, rerr := io.ReadAll(rs); rerr == nil {
					patched, _ := pxe.PatchBCDForWimboot(raw, uefiBCD)
					http.ServeContent(w, r, entry.Name, st.ModTime(), bytes.NewReader(patched))
					return
				}
			}
			http.ServeContent(w, r, entry.Name, st.ModTime(), rs)
		}

		if !wimbootBCD && h.broadcastHub != nil && r.Method == http.MethodGet && r.Header.Get("Range") == "" && entry.Size >= defaultBroadcastMinFileSize {
			cohortKey := fullPath + "#" + innerPath
			openReader := func() (io.ReadCloser, error) {
				f, oerr := os.Open(fullPath)
				if oerr != nil {
					return nil, oerr
				}
				return &isoExtentReadCloser{
					rs: pxe.OpenISOFileReader(f, entry),
					f:  f,
				}, nil
			}
			h.broadcastHub.ServeReaderCohort(w, r, cohortKey, entry.Name, entry.Size, st.ModTime(), openReader, serveDirect)
			return
		}
		serveDirect()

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

	case strings.HasSuffix(rest, "/host-bootmgr"):
		relISO := strings.TrimSuffix(rest, "/host-bootmgr")
		if _, _, ok := h.resolveSafeWinPEISO(relISO); !ok {
			writeJSONError(w, http.StatusNotFound, "không tìm thấy file WinPE ISO")
			return
		}
		platform := strings.TrimSpace(r.URL.Query().Get("platform"))
		bmPath, _ := h.resolveHostFallbackBootMgr(platform)
		if bmPath == "" {
			writeJSONError(w, http.StatusNotFound, "không tìm thấy bootmgr dự phòng trên máy chủ")
			return
		}
		http.ServeFile(w, r, bmPath)

	default:
		writeJSONError(w, http.StatusNotFound, "đường dẫn WinPE ISO không hợp lệ")
	}
}

// resolveHostFallbackBootMgr locates a host-provided Windows Boot Manager binary
// (bootmgr.exe / bootmgr on Legacy BIOS, bootmgfw.efi on UEFI) when a stripped WinPE ISO
// omits both ISO-level and WIM-level bootmgr files.
func (h *HTTPHandler) resolveHostFallbackBootMgr(platform string) (filePath, initrdName string) {
	isBIOS := strings.EqualFold(strings.TrimSpace(platform), "pcbios") || strings.EqualFold(strings.TrimSpace(platform), "bios")
	type candidate struct {
		path string
		name string
	}
	var cands []candidate
	bootDir := ""
	if h.scanner != nil {
		bootDir = h.scanner.BootAssetsDir()
	}
	if isBIOS {
		if bootDir != "" {
			cands = append(cands,
				candidate{filepath.Join(bootDir, "bootmgr.exe"), "bootmgr.exe"},
				candidate{filepath.Join(bootDir, "bootmgr"), "bootmgr"},
			)
		}
		if runtime.GOOS == "windows" {
			sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
			if sysRoot == "" {
				sysRoot = `C:\Windows`
			}
			cands = append(cands,
				candidate{filepath.Join(sysRoot, "Boot", "PXE", "bootmgr.exe"), "bootmgr.exe"},
				candidate{filepath.Join(sysRoot, "Boot", "PCAT", "bootmgr"), "bootmgr"},
			)
		}
	} else {
		if bootDir != "" {
			cands = append(cands, candidate{filepath.Join(bootDir, "bootmgfw.efi"), "bootmgfw.efi"})
		}
		if runtime.GOOS == "windows" {
			sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
			if sysRoot == "" {
				sysRoot = `C:\Windows`
			}
			cands = append(cands, candidate{filepath.Join(sysRoot, "Boot", "EFI", "bootmgfw.efi"), "bootmgfw.efi"})
		}
	}
	for _, c := range cands {
		if st, err := os.Stat(c.path); err == nil && !st.IsDir() && st.Size() > 0 {
			return c.path, c.name
		}
	}
	return "", ""
}

type isoExtentReadCloser struct {
	rs io.ReadSeeker
	f  *os.File
}

func (r *isoExtentReadCloser) Read(p []byte) (int, error) {
	return r.rs.Read(p)
}

func (r *isoExtentReadCloser) Seek(offset int64, whence int) (int64, error) {
	return r.rs.Seek(offset, whence)
}

func (r *isoExtentReadCloser) Close() error {
	return r.f.Close()
}

// WinPEISOTargetResolver exposes scanned WinPE ISOs as read-only iSCSI targets.
type WinPEISOTargetResolver struct {
	scanner *Scanner
}

// NewWinPEISOTargetResolver creates an iscsi.TargetResolver backed by custom/winpe/.
func NewWinPEISOTargetResolver(scanner *Scanner) *WinPEISOTargetResolver {
	return &WinPEISOTargetResolver{scanner: scanner}
}

// ListTargets returns all currently available WinPE ISOs with deterministic IQNs.
func (r *WinPEISOTargetResolver) ListTargets() []iscsi.Target {
	if r == nil || r.scanner == nil {
		return nil
	}
	baseDir := r.scanner.WinPEDir()
	if baseDir == "" {
		return nil
	}
	isos := r.scanner.ScanWinPEISOs()
	targets := make([]iscsi.Target, 0, len(isos))
	for _, rel := range isos {
		fullPath, cleanRel, ok := resolveSafeWinPEISOFromDir(baseDir, rel)
		if !ok {
			continue
		}
		st, err := os.Stat(fullPath)
		if err != nil || st.IsDir() {
			continue
		}
		targets = append(targets, iscsi.Target{
			IQN:  iscsi.TargetIQN(cleanRel),
			Name: cleanRel,
			Path: fullPath,
			Size: st.Size(),
		})
	}
	return targets
}

// ResolveTarget looks up a WinPE ISO by its exact IQN (case-insensitive).
func (r *WinPEISOTargetResolver) ResolveTarget(iqn string) (iscsi.Target, bool) {
	want := strings.ToLower(strings.TrimSpace(iqn))
	if want == "" {
		return iscsi.Target{}, false
	}
	for _, t := range r.ListTargets() {
		if strings.ToLower(t.IQN) == want {
			return t, true
		}
	}
	return iscsi.Target{}, false
}

func resolveSafeWinPEISOFromDir(baseDir, rel string) (string, string, bool) {
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", "", false
	}
	cleanRel := filepath.ToSlash(filepath.Clean(strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/"), "/")))
	if cleanRel == "" || cleanRel == "." || strings.HasPrefix(cleanRel, "..") || !strings.HasSuffix(strings.ToLower(cleanRel), ".iso") {
		return "", "", false
	}
	full := filepath.Join(baseAbs, filepath.FromSlash(cleanRel))
	fullAbs, err := filepath.Abs(full)
	if err != nil {
		return "", "", false
	}
	relCheck, err := filepath.Rel(baseAbs, fullAbs)
	if err != nil || strings.HasPrefix(relCheck, "..") {
		return "", "", false
	}
	return fullAbs, cleanRel, true
}
