package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
)

const (
	defaultODTDetailsURL  = "https://www.microsoft.com/en-us/download/details.aspx?id=49117"
	fallbackODTExeURL     = "https://download.microsoft.com/download/2/7/A/27AF1BE6-DD20-4CB4-B154-EBAB8A7D4A7E/officedeploymenttool_17830-20162.exe"
	office365DownloadPoll = 3 * time.Second
	office365ScanCacheTTL = 30 * time.Second
)

var (
	errOffice365UnsupportedOS      = errors.New("tải bộ cài Office tự động bằng ODT chỉ hỗ trợ trên Windows Server (trên Linux hãy chạy ODT trên 1 máy Windows rồi chép thư mục custom/postinstall/office365/ vào máy chủ)")
	errOffice365AlreadyDownloading = errors.New("máy chủ đang tải bộ cài Office, vui lòng chờ hoàn tất")
	odtDirectLinkRe                = regexp.MustCompile(`https://download\.microsoft\.com/download/[A-Za-z0-9/_\-\.]+/officedeploymenttool_[A-Za-z0-9\-\.]+\.exe`)
)

type office365ScanCache struct {
	valid      bool
	checkedAt  time.Time
	dirExists  bool
	dirModTime time.Time
	hasSetup   bool
	hasData    bool
	fileCount  int
	totalBytes int64
	latestMod  time.Time
}

// Office365Manager manages the server-side custom/postinstall/office365/ ODT cache,
// asynchronous Windows ODT download job, and standalone .cmd script rendering.
type Office365Manager struct {
	mu            sync.Mutex
	cacheDir      string
	goos          string
	httpClient    *http.Client
	odtDetailsURL string
	runCmd        func(ctx context.Context, workDir, name string, args ...string) (string, error)
	now           func() time.Time

	downloading   bool
	downloadStage string
	downloadError string
	lastUpdated   *time.Time

	scanCache office365ScanCache
}

// NewOffice365Manager creates a manager bound to <postInstallDir>/office365.
func NewOffice365Manager(postInstallDir string) *Office365Manager {
	dir := ""
	if strings.TrimSpace(postInstallDir) != "" {
		dir = filepath.Join(postInstallDir, contract.Office365Subdir)
	}
	return &Office365Manager{
		cacheDir:      dir,
		goos:          runtime.GOOS,
		httpClient:    &http.Client{Timeout: 30 * time.Minute},
		odtDetailsURL: defaultODTDetailsURL,
		runCmd:        runCommandInDir,
		now:           time.Now,
	}
}

func (m *Office365Manager) currentTime() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *Office365Manager) invalidateScanCacheLocked() {
	m.scanCache = office365ScanCache{}
}

func (m *Office365Manager) scanCached(cacheDir string) (hasSetup, hasData bool, fileCount int, totalBytes int64, latestMod time.Time) {
	now := m.currentTime()
	info, statErr := os.Stat(cacheDir)
	dirExists := statErr == nil && info.IsDir()
	var dirMod time.Time
	if dirExists {
		dirMod = info.ModTime()
	}

	m.mu.Lock()
	c := m.scanCache
	if c.valid && now.Sub(c.checkedAt) < office365ScanCacheTTL && c.dirExists == dirExists && c.dirModTime.Equal(dirMod) {
		m.mu.Unlock()
		return c.hasSetup, c.hasData, c.fileCount, c.totalBytes, c.latestMod
	}
	m.mu.Unlock()

	if dirExists {
		hasSetup, hasData, fileCount, totalBytes, latestMod = scanOffice365CacheDir(cacheDir)
	}

	m.mu.Lock()
	m.scanCache = office365ScanCache{
		valid:      true,
		checkedAt:  now,
		dirExists:  dirExists,
		dirModTime: dirMod,
		hasSetup:   hasSetup,
		hasData:    hasData,
		fileCount:  fileCount,
		totalBytes: totalBytes,
		latestMod:  latestMod,
	}
	m.mu.Unlock()
	return hasSetup, hasData, fileCount, totalBytes, latestMod
}

func runCommandInDir(ctx context.Context, workDir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Status scans the server's custom/postinstall/office365/ folder and merges live download state.
func (m *Office365Manager) Status(serverIP string, httpPort int, postInstallSMBURL string) contract.Office365Status {
	if m == nil {
		return contract.Office365Status{}
	}

	m.mu.Lock()
	cacheDir := m.cacheDir
	goos := m.goos
	if goos == "" {
		goos = runtime.GOOS
	}
	st := contract.Office365Status{
		CacheDir:        cacheDir,
		CanAutoDownload: goos == "windows",
		Downloading:     m.downloading,
		DownloadStage:   m.downloadStage,
		DownloadError:   m.downloadError,
	}
	if m.lastUpdated != nil {
		t := *m.lastUpdated
		st.LastUpdated = &t
	}
	m.mu.Unlock()

	if cacheDir != "" {
		hasSetup, hasData, fileCount, totalBytes, latestMod := m.scanCached(cacheDir)
		st.HasSetupExe = hasSetup
		st.HasOfficeData = hasData
		st.FileCount = fileCount
		st.TotalBytes = totalBytes
		st.Ready = hasSetup && hasData && !st.Downloading
		if st.LastUpdated == nil && !latestMod.IsZero() {
			t := latestMod
			st.LastUpdated = &t
		}
	}

	ip := strings.TrimSpace(serverIP)
	if ip != "" && httpPort > 0 {
		st.HTTPInstallCmdURL = fmt.Sprintf("http://%s:%d%s?mode=http", ip, httpPort, contract.RouteOffice365InstallCmd)
		if strings.TrimSpace(postInstallSMBURL) != "" {
			st.PostInstallSMBURL = strings.TrimSpace(postInstallSMBURL)
			st.SMBInstallCmdURL = fmt.Sprintf("http://%s:%d%s?mode=smb", ip, httpPort, contract.RouteOffice365InstallCmd)
		}
	}
	return st
}

func scanOffice365CacheDir(dir string) (hasSetup, hasData bool, fileCount int, totalBytes int64, latestMod time.Time) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false, false, 0, 0, time.Time{}
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil
		}
		slashRel := strings.ToLower(filepath.ToSlash(rel))
		if slashRel == "setup.exe" {
			hasSetup = true
		}
		if strings.HasPrefix(slashRel, "office/data/") {
			hasData = true
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		fileCount++
		totalBytes += fi.Size()
		if fi.ModTime().After(latestMod) {
			latestMod = fi.ModTime()
		}
		return nil
	})
	return hasSetup, hasData, fileCount, totalBytes, latestMod
}

// StartDownload launches an asynchronous Windows ODT download into custom/postinstall/office365/.
func (m *Office365Manager) StartDownload(cfg *contract.Office365Config, onChange func()) error {
	if m == nil || strings.TrimSpace(m.cacheDir) == "" {
		return errors.New("chưa cấu hình thư mục postinstall/office365")
	}
	m.mu.Lock()
	goos := m.goos
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos != "windows" {
		m.mu.Unlock()
		return errOffice365UnsupportedOS
	}
	if m.downloading {
		m.mu.Unlock()
		return errOffice365AlreadyDownloading
	}
	norm := contract.NormalizeOffice365Config(cfg)
	if norm == nil {
		def := contract.DefaultOffice365Config()
		norm = &def
	}
	norm.Enabled = true
	if err := contract.ValidateOffice365Config(norm); err != nil {
		m.mu.Unlock()
		return err
	}
	m.downloading = true
	m.downloadError = ""
	m.downloadStage = "Đang chuẩn bị tải Office Deployment Tool (ODT) từ Microsoft..."
	m.invalidateScanCacheLocked()
	m.mu.Unlock()

	if onChange != nil {
		onChange()
	}

	go m.runDownloadJob(norm, onChange)
	return nil
}

func (m *Office365Manager) setStage(stage string, onChange func()) {
	m.mu.Lock()
	m.downloadStage = stage
	m.mu.Unlock()
	if onChange != nil {
		onChange()
	}
}

func (m *Office365Manager) finishDownload(err error, onChange func()) {
	now := time.Now().UTC()
	m.mu.Lock()
	m.downloading = false
	m.invalidateScanCacheLocked()
	if err != nil {
		m.downloadError = err.Error()
		m.downloadStage = "Tải bộ cài Office thất bại"
	} else {
		m.downloadError = ""
		m.downloadStage = "Hoàn tất tải bộ cài Office"
		m.lastUpdated = &now
	}
	m.mu.Unlock()
	if onChange != nil {
		onChange()
	}
}

func (m *Office365Manager) runDownloadJob(cfg *contract.Office365Config, onChange func()) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()

	if err := os.MkdirAll(m.cacheDir, 0o755); err != nil {
		m.finishDownload(fmt.Errorf("không thể tạo thư mục %s: %w", m.cacheDir, err), onChange)
		return
	}

	// 1. Ensure setup.exe exists in cacheDir (download ODT bootstrapper if missing).
	setupExe := filepath.Join(m.cacheDir, "setup.exe")
	if _, err := os.Stat(setupExe); err != nil {
		m.setStage("Đang tải Office Deployment Tool (ODT) từ Microsoft...", onChange)
		if err := m.fetchAndExtractODT(ctx, setupExe); err != nil {
			m.finishDownload(err, onChange)
			return
		}
	}

	// 2. Render configuration.xml pointing SourcePath to cacheDir.
	m.setStage("Đang tạo tệp configuration.xml...", onChange)
	xmlContent, err := contract.RenderOffice365ConfigXML(cfg, m.cacheDir)
	if err != nil {
		m.finishDownload(fmt.Errorf("tạo configuration.xml thất bại: %w", err), onChange)
		return
	}
	xmlPath := filepath.Join(m.cacheDir, "configuration.xml")
	if err := os.WriteFile(xmlPath, []byte(xmlContent), 0o644); err != nil {
		m.finishDownload(fmt.Errorf("ghi configuration.xml thất bại: %w", err), onChange)
		return
	}

	// 3. Run setup.exe /download configuration.xml while broadcasting periodic size updates.
	m.setStage(fmt.Sprintf("Đang tải bộ cài %s (%s-bit, %s) về máy chủ...", cfg.ProductID, cfg.Arch, cfg.Channel), onChange)
	stopPoll := make(chan struct{})
	if onChange != nil {
		go func() {
			ticker := time.NewTicker(office365DownloadPoll)
			defer ticker.Stop()
			for {
				select {
				case <-stopPoll:
					return
				case <-ticker.C:
					onChange()
				}
			}
		}()
	}

	run := m.runCmd
	if run == nil {
		run = runCommandInDir
	}
	out, err := run(ctx, m.cacheDir, setupExe, "/download", xmlPath)
	close(stopPoll)
	if err != nil {
		msg := fmt.Sprintf("setup.exe /download thất bại: %v", err)
		if out != "" {
			msg += " (" + out + ")"
		}
		m.finishDownload(errors.New(msg), onChange)
		return
	}

	hasSetup, hasData, _, _, _ := scanOffice365CacheDir(m.cacheDir)
	if !hasSetup || !hasData {
		m.finishDownload(errors.New("setup.exe /download đã chạy nhưng chưa thấy dữ liệu Office/Data trong custom/postinstall/office365/"), onChange)
		return
	}
	m.finishDownload(nil, onChange)
}

func (m *Office365Manager) fetchAndExtractODT(ctx context.Context, destSetupExe string) error {
	client := m.httpClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}
	exeURL := m.resolveODTDownloadURL(ctx, client)

	tmpDir, err := os.MkdirTemp("", "lan-deploy-odt-*")
	if err != nil {
		return fmt.Errorf("tạo thư mục tạm ODT thất bại: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	odtExe := filepath.Join(tmpDir, "odt.exe")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, exeURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("tải ODT từ %s thất bại: %w", exeURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("tải ODT trả về HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(odtExe, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}

	extractDir := filepath.Join(tmpDir, "extracted")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return err
	}
	run := m.runCmd
	if run == nil {
		run = runCommandInDir
	}
	if out, err := run(ctx, tmpDir, odtExe, "/quiet", "/extract:"+extractDir); err != nil {
		return fmt.Errorf("giải nén ODT thất bại: %w (%s)", err, out)
	}

	srcSetup := filepath.Join(extractDir, "setup.exe")
	raw, err := os.ReadFile(srcSetup)
	if err != nil {
		return fmt.Errorf("không tìm thấy setup.exe sau khi giải nén ODT: %w", err)
	}
	return os.WriteFile(destSetupExe, raw, 0o755)
}

func (m *Office365Manager) resolveODTDownloadURL(ctx context.Context, client *http.Client) string {
	detailsURL := strings.TrimSpace(m.odtDetailsURL)
	if detailsURL == "" {
		return fallbackODTExeURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, detailsURL, nil)
	if err != nil {
		return fallbackODTExeURL
	}
	resp, err := client.Do(req)
	if err != nil {
		return fallbackODTExeURL
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fallbackODTExeURL
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return fallbackODTExeURL
	}
	if match := odtDirectLinkRe.FindString(string(body)); match != "" {
		return match
	}
	return fallbackODTExeURL
}

// RenderOffice365InstallCmd generates a self-contained Windows .cmd script for installing Office
// on existing Windows PCs over LAN without PXE re-imaging.
// mode must be "auto" (default: try SMB first, automatically fall back to HTTP), "http", or "smb".
func RenderOffice365InstallCmd(mode, serverURL, smbShareURL, smbUser, smbPass string, cfg *contract.Office365Config) (string, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "auto"
	}
	if mode != "auto" && mode != "http" && mode != "smb" {
		return "", fmt.Errorf("chế độ script không hợp lệ: %q (chỉ hỗ trợ auto, http hoặc smb)", mode)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if baseURL == "" {
		return "", errors.New("thiếu địa chỉ máy chủ LAN")
	}
	norm := contract.NormalizeOffice365Config(cfg)
	if norm == nil {
		def := contract.DefaultOffice365Config()
		norm = &def
	}

	b := newCmdScript("LAN Deploy - Cai dat Microsoft Office qua mang LAN", true)
	w := b.Line
	b.Line("REM 1. Kiem tra quyen Administrator")
	b.RequireAdmin(`[LOI] Vui long nhap chuot phai vao file .cmd va chon "Run as administrator".`)
	b.Echo("=== LAN Deploy: Tu dong sua mang LAN & Firewall (Private + Ping/SMB noi bo) ===")
	w("powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command \"Get-NetConnectionProfile | Where-Object {$_.NetworkCategory -eq 'Public'} | Set-NetConnectionProfile -NetworkCategory Private\" >nul 2>&1")
	w("netsh advfirewall firewall delete rule name=\"LanDeploy-LAN-ICMPv4-In\" >nul 2>&1")
	w("netsh advfirewall firewall add rule name=\"LanDeploy-LAN-ICMPv4-In\" dir=in action=allow protocol=icmpv4:8,any remoteip=localsubnet profile=any >nul 2>&1")
	w("netsh advfirewall firewall delete rule name=\"LanDeploy-LAN-SMB-In\" >nul 2>&1")
	w("netsh advfirewall firewall add rule name=\"LanDeploy-LAN-SMB-In\" dir=in action=allow protocol=TCP localport=445 remoteip=localsubnet profile=any >nul 2>&1")
	w("")

	uncShare := smbURLToUNC(smbShareURL)
	if mode == "smb" && uncShare == "" {
		return "", errors.New("chưa bật chia sẻ SMB cho thư mục postinstall/")
	}
	if (mode == "smb" || mode == "auto") && uncShare != "" {
		allowFallback := mode == "auto"
		uncOffice := strings.TrimRight(uncShare, `\`) + `\` + contract.Office365Subdir
		w("echo === Kiem tra dung luong trong o C: (can toi thieu 6 GB cho che do SMB) ===")
		w("powershell -NoProfile -NonInteractive -Command \"$f=(Get-PSDrive C).Free; if($f -lt 6442450944){ Write-Host ('[LOI] O C: chi con ' + [math]::Round($f/1GB,1) + ' GB (can >= 6 GB)'); exit 1 }\"")
		w("if not %errorlevel%==0 ( pause & exit /b 1 )")
		w("")
		w(fmt.Sprintf("set \"SMB_SHARE=%s\"", uncShare))
		w(fmt.Sprintf("set \"OFFICE_SRC=%s\"", uncOffice))
		w("set \"XML_PATH=%TEMP%\\lan-deploy-office-smb.xml\"")
		if strings.TrimSpace(smbUser) != "" {
			w("echo === Ket noi SMB chi doc toi may chu LAN ===")
			w(fmt.Sprintf("net use \"%%SMB_SHARE%%\" \"%s\" /user:\"%s\" /persistent:no", smbPass, smbUser))
			w("if not %errorlevel%==0 (")
			if allowFallback {
				w("    echo [THONG BAO] Khong ket noi duoc SMB toi %SMB_SHARE%. Tu dong chuyen sang tai qua HTTP LAN...")
				w("    goto FALLBACK_HTTP")
			} else {
				w("    echo [LOI] Khong ket noi duoc SMB toi %SMB_SHARE%. Hay thu ban HTTP (.cmd) khong can mat khau SMB.")
				w("    pause")
				w("    exit /b 1")
			}
			w(")")
		}
		if allowFallback {
			w("if not exist \"%OFFICE_SRC%\\setup.exe\" (")
			w("    echo [THONG BAO] Khong truy cap duoc %OFFICE_SRC%\\setup.exe qua SMB. Tu dong chuyen sang tai qua HTTP LAN...")
			if strings.TrimSpace(smbUser) != "" {
				w("    net use \"%SMB_SHARE%\" /delete /y >nul 2>&1")
			}
			w("    goto FALLBACK_HTTP")
			w(")")
		}
		w("")
		w("echo === Tai cau hinh configuration.xml tu may chu ===")
		w(fmt.Sprintf("powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command \"Invoke-WebRequest -UseBasicParsing -Uri '%s%s?source=%s' -OutFile $env:XML_PATH\"",
			baseURL, contract.RouteOffice365ConfigXML, url.QueryEscape(uncOffice)))
		w("if not %errorlevel%==0 (")
		if allowFallback {
			w("    echo [THONG BAO] Khong tai duoc configuration.xml cho SMB. Tu dong chuyen sang tai qua HTTP LAN...")
			w("    net use \"%SMB_SHARE%\" /delete /y >nul 2>&1")
			w("    goto FALLBACK_HTTP")
		} else {
			w("    echo [LOI] Khong tai duoc configuration.xml tu may chu.")
			w("    net use \"%SMB_SHARE%\" /delete /y >nul 2>&1")
			w("    pause")
			w("    exit /b 1")
		}
		w(")")
		w("")
		w(fmt.Sprintf("echo === Dang cai dat %s (%s-bit) qua SMB (khong ton dung luong tam)... ===", norm.ProductID, norm.Arch))
		w("\"%OFFICE_SRC%\\setup.exe\" /configure \"%XML_PATH%\"")
		w("set \"ODT_RC=%errorlevel%\"")
		w("del /f /q \"%XML_PATH%\" >nul 2>&1")
		if strings.TrimSpace(smbUser) != "" {
			w("net use \"%SMB_SHARE%\" /delete /y >nul 2>&1")
		}
		w("if %ODT_RC%==0 ( echo [THANH CONG] Da cai dat Microsoft Office thanh cong! ) else if %ODT_RC%==3010 ( echo [THANH CONG] Da cai dat xong, nen khoi dong lai may. ) else ( echo [CANH BAO] ODT tra ve ma loi %ODT_RC%. )")
		w("pause")
		w("exit /b %ODT_RC%")
		if !allowFallback {
			return b.String(), nil
		}
		w("")
		w(":FALLBACK_HTTP")
	}

	// HTTP LAN mode (fallback when SMB is unavailable or disabled)
	w("echo === Kiem tra dung luong trong o C: (can toi thieu 10 GB cho che do HTTP) ===")
	w("powershell -NoProfile -NonInteractive -Command \"$f=(Get-PSDrive C).Free; if($f -lt 10737418240){ Write-Host ('[LOI] O C: chi con ' + [math]::Round($f/1GB,1) + ' GB (can >= 10 GB)'); exit 1 }\"")
	w("if not %errorlevel%==0 ( pause & exit /b 1 )")
	w("")
	w("set \"WORK_DIR=%TEMP%\\LanDeploy-Office365\"")
	w("if exist \"%WORK_DIR%\" rmdir /s /q \"%WORK_DIR%\" >nul 2>&1")
	w("mkdir \"%WORK_DIR%\"")
	w("")
	w(fmt.Sprintf("echo === Dang tai bo cai %s (%s-bit) tu may chu LAN (%s)... ===", norm.ProductID, norm.Arch, baseURL))
	psMirror := fmt.Sprintf(
		"$ErrorActionPreference='Stop'; "+
			"$base='%s'; $dest=$env:WORK_DIR; "+
			"$list=Invoke-RestMethod -UseBasicParsing -Uri ($base+'%s?kind=%s'); "+
			"if(-not $list.files -or $list.files.Count -eq 0){ throw 'May chu chua co bo cai Office trong custom/postinstall/office365/' }; "+
			"$i=0; $n=$list.files.Count; "+
			"foreach($f in $list.files){ $i++; "+
			"$out=Join-Path $dest ($f -replace '/','\\'); "+
			"$dir=Split-Path -Parent $out; if(-not (Test-Path $dir)){ New-Item -ItemType Directory -Force -Path $dir | Out-Null }; "+
			"Write-Host ('['+$i+'/'+$n+'] '+$f); "+
			"$u=$base+'%s/%s/'+([uri]::EscapeUriString($f)); "+
			"Invoke-WebRequest -UseBasicParsing -Uri $u -OutFile $out }; "+
			"Invoke-WebRequest -UseBasicParsing -Uri ($base+'%s?source='+[uri]::EscapeDataString($dest)) -OutFile (Join-Path $dest 'configuration.xml')",
		baseURL,
		contract.RoutePostInstallFiles,
		contract.Office365Subdir,
		contract.RoutePostInstallPrefix,
		contract.Office365Subdir,
		contract.RouteOffice365ConfigXML,
	)
	w("powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command \"" + psMirror + "\"")
	w("if not %errorlevel%==0 (")
	w("    echo [LOI] Tai bo cai Office tu may chu LAN that bai.")
	w("    rmdir /s /q \"%WORK_DIR%\" >nul 2>&1")
	w("    pause")
	w("    exit /b 1")
	w(")")
	w("")
	w("echo === Dang cai dat Microsoft Office (tu dong, vui long khong tat cua so)... ===")
	w("\"%WORK_DIR%\\setup.exe\" /configure \"%WORK_DIR%\\configuration.xml\"")
	w("set \"ODT_RC=%errorlevel%\"")
	w("rmdir /s /q \"%WORK_DIR%\" >nul 2>&1")
	w("if %ODT_RC%==0 ( echo [THANH CONG] Da cai dat Microsoft Office thanh cong! ) else if %ODT_RC%==3010 ( echo [THANH CONG] Da cai dat xong, nen khoi dong lai may. ) else ( echo [CANH BAO] ODT tra ve ma loi %ODT_RC%. )")
	w("pause")
	w("exit /b %ODT_RC%")
	return b.String(), nil
}

func smbURLToUNC(shareURL string) string {
	s := strings.TrimSpace(shareURL)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "smb:")
	s = strings.ReplaceAll(s, "/", `\`)
	if !strings.HasPrefix(s, `\\`) {
		s = `\\` + strings.TrimLeft(s, `\`)
	}
	return strings.TrimRight(s, `\`)
}
