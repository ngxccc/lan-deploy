package postinstall

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"lan-deploy/internal/contract"
)

// runOffice365 installs Microsoft Office / Microsoft 365 silently via ODT from the LAN server.
// Per design policy, Office 365 failures (low disk space, missing cache, ODT exit error) are
// recorded as non-fatal warnings so remaining Post-Install tasks still complete cleanly.
func (r *runnerState) runOffice365(ctx context.Context, manifest contract.PostInstallManifest, reachable bool) {
	cfg := manifest.Office365
	if cfg == nil || !cfg.Enabled {
		return
	}
	if err := contract.ValidateOffice365Config(cfg); err != nil {
		r.addWarning(fmt.Sprintf("Office 365: cấu hình không hợp lệ (%v)", err))
		return
	}

	if reachable {
		r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: chuẩn bị cài đặt Office ("+cfg.ProductID+")", "")
	}
	r.writeLog(fmt.Sprintf("Starting Office 365 / Office Suite deployment (product=%s, arch=%s, channel=%s)", cfg.ProductID, cfg.Arch, cfg.Channel))

	// 1. Prefer SMB direct install if server provided an SMB source path (0 GB temp on C:).
	if smbPath := strings.TrimSpace(cfg.SMBSourcePath); smbPath != "" {
		if ok := r.tryOffice365FromSMB(ctx, manifest, cfg, smbPath, reachable); ok {
			return
		}
		r.writeLog("Office 365 SMB install unavailable or failed before setup; falling back to HTTP LAN mirror")
	}

	// 2. HTTP LAN fallback / default transport.
	if !reachable {
		r.addWarning("Office 365: không kết nối được máy chủ LAN để tải bộ cài")
		return
	}
	r.runOffice365FromHTTP(ctx, manifest, cfg)
}

func (r *runnerState) addWarning(msg string) {
	r.writeLog("WARNING: " + msg)
	r.warnings = append(r.warnings, msg)
}

func (r *runnerState) checkDiskSpaceForOffice(minBytes int64, modeLabel string) bool {
	if r.deps.GetFreeDiskSpace == nil {
		return true
	}
	freeBytes, err := r.deps.GetFreeDiskSpace(r.baseDir)
	if err != nil {
		r.writeLog(fmt.Sprintf("Office 365 (%s): không thể kiểm tra dung lượng trống (%v), vẫn tiếp tục", modeLabel, err))
		return true
	}
	if freeBytes < minBytes {
		freeGiB := float64(freeBytes) / float64(1<<30)
		needGiB := float64(minBytes) / float64(1<<30)
		r.addWarning(fmt.Sprintf("Office 365 (%s): ổ C: chỉ còn %.1f GiB trống (cần tối thiểu %.0f GiB), bỏ qua cài Office", modeLabel, freeGiB, needGiB))
		return false
	}
	return true
}

// smbShareRoot extracts \\host\share from a UNC path like \\host\share\office365.
func smbShareRoot(unc string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(unc), `\`)
	if !strings.HasPrefix(trimmed, `\\`) {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(trimmed, `\\`), `\`)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return `\\` + parts[0] + `\` + parts[1]
}

func (r *runnerState) tryOffice365FromSMB(ctx context.Context, manifest contract.PostInstallManifest, cfg *contract.Office365Config, smbPath string, reachable bool) bool {
	if !r.checkDiskSpaceForOffice(contract.MinOffice365FreeBytesSMB, "SMB") {
		// Disk space is too low even for SMB; do not fall back to HTTP which requires even more space.
		return true
	}

	netExe := filepath.Join(r.deps.SystemRoot, "System32", "net.exe")
	shareRoot := smbShareRoot(smbPath)
	mounted := false
	if shareRoot != "" && strings.TrimSpace(cfg.SMBUsername) != "" {
		r.writeLog(fmt.Sprintf("Office 365: mounting SMB share %s as %s", shareRoot, cfg.SMBUsername))
		res := r.deps.RunCommand(ctx, "", netExe, "use", shareRoot, cfg.SMBPassword, "/user:"+cfg.SMBUsername, "/persistent:no")
		if res.Err != nil || res.ExitCode != 0 {
			r.writeLog(fmt.Sprintf("Office 365: net use %s failed (code=%d, err=%v)", shareRoot, res.ExitCode, res.Err))
			return false
		}
		mounted = true
		defer func() {
			if mounted {
				_ = r.deps.RunCommand(ctx, "", netExe, "use", shareRoot, "/delete", "/y")
			}
		}()
	}

	xmlContent, err := contract.RenderOffice365ConfigXML(cfg, smbPath)
	if err != nil {
		r.addWarning(fmt.Sprintf("Office 365: không thể tạo configuration.xml (%v)", err))
		return true
	}
	xmlPath := filepath.Join(r.baseDir, "office365-smb.xml")
	if err := os.WriteFile(xmlPath, []byte(xmlContent), 0o600); err != nil {
		r.addWarning(fmt.Sprintf("Office 365: không thể ghi %s (%v)", xmlPath, err))
		return true
	}
	defer func() {
		if !manifest.KeepStagedFiles {
			_ = os.Remove(xmlPath)
		}
	}()

	setupExe := strings.TrimRight(smbPath, `\`) + `\setup.exe`
	if reachable {
		r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: đang cài Office qua SMB ("+cfg.ProductID+")", "")
	}
	r.writeLog(fmt.Sprintf("Office 365: running %s /configure %s", setupExe, xmlPath))
	res := r.deps.RunCommand(ctx, "", setupExe, "/configure", xmlPath)
	r.logLines("office365-smb: ", res.Output)
	if res.Err != nil {
		r.writeLog(fmt.Sprintf("Office 365: SMB setup launch failed: %v", res.Err))
		return false
	}
	switch res.ExitCode {
	case 0:
		r.writeLog("Office 365 installed successfully via SMB")
		return true
	case 3010:
		r.rebootNeeded = true
		r.writeLog("Office 365 installed successfully via SMB (reboot recommended, exit 3010)")
		return true
	default:
		r.addWarning(fmt.Sprintf("Office 365 (SMB) trả về mã lỗi %d; tiếp tục các bước còn lại", res.ExitCode))
		return true
	}
}

func (r *runnerState) runOffice365FromHTTP(ctx context.Context, manifest contract.PostInstallManifest, cfg *contract.Office365Config) {
	if !r.checkDiskSpaceForOffice(contract.MinOffice365FreeBytesHTTP, "HTTP") {
		return
	}

	officeDir := filepath.Join(r.baseDir, contract.Office365Subdir)
	if err := os.MkdirAll(officeDir, 0o755); err != nil {
		r.addWarning(fmt.Sprintf("Office 365: không thể tạo thư mục tạm %s (%v)", officeDir, err))
		return
	}
	if !manifest.KeepStagedFiles {
		defer func() {
			_ = os.RemoveAll(officeDir)
		}()
	}

	r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: đang tải bộ cài Office từ máy chủ LAN...", "")
	if err := r.mirrorOffice365HTTP(ctx, manifest.ServerURL, officeDir); err != nil {
		r.addWarning(fmt.Sprintf("Office 365: tải bộ cài qua HTTP thất bại (%v)", err))
		return
	}

	setupExe := filepath.Join(officeDir, "setup.exe")
	if _, err := os.Stat(setupExe); err != nil {
		r.addWarning("Office 365: thiếu tệp setup.exe trong bộ cài tải về từ máy chủ")
		return
	}

	xmlContent, err := contract.RenderOffice365ConfigXML(cfg, officeDir)
	if err != nil {
		r.addWarning(fmt.Sprintf("Office 365: không thể tạo configuration.xml (%v)", err))
		return
	}
	xmlPath := filepath.Join(officeDir, "configuration.xml")
	if err := os.WriteFile(xmlPath, []byte(xmlContent), 0o600); err != nil {
		r.addWarning(fmt.Sprintf("Office 365: không thể ghi configuration.xml (%v)", err))
		return
	}

	r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: đang cài đặt Office ("+cfg.ProductID+")...", "")
	r.writeLog(fmt.Sprintf("Office 365: running %s /configure %s", setupExe, xmlPath))
	res := r.deps.RunCommand(ctx, officeDir, setupExe, "/configure", xmlPath)
	r.logLines("office365-http: ", res.Output)
	if res.Err != nil {
		r.addWarning(fmt.Sprintf("Office 365: không thể khởi chạy setup.exe (%v)", res.Err))
		return
	}
	switch res.ExitCode {
	case 0:
		r.writeLog("Office 365 installed successfully via HTTP LAN")
	case 3010:
		r.rebootNeeded = true
		r.writeLog("Office 365 installed successfully via HTTP LAN (reboot recommended, exit 3010)")
	default:
		r.addWarning(fmt.Sprintf("Office 365 (HTTP) trả về mã lỗi %d; tiếp tục các bước còn lại", res.ExitCode))
	}
}

func (r *runnerState) mirrorOffice365HTTP(ctx context.Context, serverURL, destDir string) error {
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	listURL := fmt.Sprintf("%s%s?kind=%s", base, contract.RoutePostInstallFiles, url.QueryEscape(contract.Office365Subdir))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
	if err != nil {
		return err
	}
	resp, err := r.deps.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, listURL, strings.TrimSpace(string(body)))
	}
	var listing contract.PostInstallFileList
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&listing); err != nil {
		return fmt.Errorf("decode office365 file list: %w", err)
	}
	if len(listing.Files) == 0 {
		return fmt.Errorf("máy chủ chưa có bộ cài Office trong custom/postinstall/office365/")
	}

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	for _, rel := range listing.Files {
		cleanRel := path.Clean(strings.ReplaceAll(strings.TrimSpace(rel), `\`, "/"))
		if cleanRel == "" || cleanRel == "." || strings.HasPrefix(cleanRel, "/") || strings.HasPrefix(cleanRel, "../") || strings.Contains(cleanRel, "/../") {
			return fmt.Errorf("unsafe office365 relative path %q", rel)
		}
		targetPath := filepath.Join(absDest, filepath.FromSlash(cleanRel))
		if !strings.HasPrefix(targetPath, absDest+string(os.PathSeparator)) {
			return fmt.Errorf("office365 path escapes destination: %q", rel)
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}
		segs := strings.Split(cleanRel, "/")
		for i, s := range segs {
			segs[i] = url.PathEscape(s)
		}
		fileURL := fmt.Sprintf("%s%s/%s/%s", base, contract.RoutePostInstallPrefix, contract.Office365Subdir, strings.Join(segs, "/"))
		if err := r.downloadFileToPath(ctx, fileURL, targetPath); err != nil {
			return fmt.Errorf("download %s: %w", cleanRel, err)
		}
	}
	return nil
}

func (r *runnerState) downloadFileToPath(ctx context.Context, fileURL, targetPath string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return err
	}
	resp, err := r.deps.DownloadClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(targetPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
