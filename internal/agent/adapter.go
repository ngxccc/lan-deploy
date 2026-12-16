package agent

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
	"strings"
	"time"

	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
)

// PostInstallStageResult reports whether Windows first-boot post-install work was staged
// and is awaiting execution after the client boots into Windows.
type PostInstallStageResult struct {
	PendingWindows bool
}

// HTTPStatusError captures a non-2xx HTTP status response so callers can distinguish
// missing optional assets (HTTP 404) from server or network errors.
type HTTPStatusError struct {
	URL        string
	StatusCode int
	Body       string
}

func (e *HTTPStatusError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("GET %s returned HTTP %d: %s", e.URL, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("GET %s returned HTTP %d", e.URL, e.StatusCode)
}

// SystemAdapter isolates host-level side effects (disk partitioning, mounts, downloads,
// imaging process execution, bootloader installation, RTC/hostname writes, power actions)
// so live deployments and dry-runs execute the exact same orchestration pipeline.
type SystemAdapter interface {
	ProbeHardware(serverHost string) protocol.ClientRegistration
	RunPartitionPlan(ctx context.Context, plan *deploy.PartitionPlan) error
	DownloadPlugin(ctx context.Context, rawURL, destPath string) error
	MountSMB(ctx context.Context, shareURL, mountPoint string) (unmount func(), err error)
	FreeBytesAt(path string) uint64
	MountNTFS(ctx context.Context, device, mountPoint string) (unmount func(), err error)
	MountFAT(ctx context.Context, device, mountPoint string) (unmount func(), err error)
	DownloadImage(ctx context.Context, rawURL, destPath string, onProgress func(written, total int64, mbps float64)) error
	RemovePath(path string) error
	RunRestore(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error
	FetchBCDTemplate(ctx context.Context, rawURL string) (data []byte, skipped bool, err error)
	InstallBootloader(ctx context.Context, plan *deploy.PartitionPlan, winMount, espMount string, patchedBCD []byte) error
	SyncRTC(ctx context.Context, unixTime int64) error
	PatchOfflineHostname(ctx context.Context, systemHivePath, hostname string) error
	ApplyPostInstall(ctx context.Context, winMount string, req deploy.PostInstallStageRequest) (PostInstallStageResult, error)
	SyncFilesystems(ctx context.Context) error
	ExecutePostAction(action protocol.PostAction) error
}

func fetchHTTPBytes(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 256 {
			snippet = snippet[:256]
		}
		return nil, &HTTPStatusError{URL: rawURL, StatusCode: resp.StatusCode, Body: snippet}
	}
	if readErr != nil {
		return nil, readErr
	}
	return body, nil
}

func downloadHTTPFile(
	ctx context.Context,
	baseClient *http.Client,
	rawURL, destPath string,
	onProgress func(written, total int64, mbps float64),
) error {
	dlClient := &http.Client{Timeout: 0} // large images may take many minutes
	if baseClient != nil {
		cloned := *baseClient
		cloned.Timeout = 0
		dlClient = &cloned
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := dlClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return &HTTPStatusError{URL: rawURL, StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return err
	}
	out, err := os.Create(destPath)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = out.Close()
		}
	}()

	buf := make([]byte, 256*1024)
	var written int64
	start := time.Now()
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				return wErr
			}
			written += int64(n)
			if onProgress != nil {
				elapsed := time.Since(start).Seconds()
				var mbps float64
				if elapsed > 0 {
					mbps = (float64(written) / (1024 * 1024)) / elapsed
				}
				onProgress(written, resp.ContentLength, mbps)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if err := out.Sync(); err != nil {
		return err
	}
	closed = true
	return out.Close()
}

// LiveAdapter executes real disk, mount, download, imaging, and bootloader operations on Linux.
type LiveAdapter struct {
	HTTPClient *http.Client
	Logf       func(string, ...interface{})
}

func (l *LiveAdapter) log(format string, args ...interface{}) {
	if l.Logf != nil {
		l.Logf(format, args...)
	}
}

func (l *LiveAdapter) ProbeHardware(serverHost string) protocol.ClientRegistration {
	return deploy.ProbeHardware(serverHost)
}

func (l *LiveAdapter) RunPartitionPlan(ctx context.Context, plan *deploy.PartitionPlan) error {
	return deploy.ExecutePlan(ctx, plan, l.Logf)
}

func (l *LiveAdapter) DownloadPlugin(ctx context.Context, rawURL, destPath string) error {
	if err := downloadHTTPFile(ctx, l.HTTPClient, rawURL, destPath, nil); err != nil {
		return err
	}
	return os.Chmod(destPath, 0755)
}

func (l *LiveAdapter) MountSMB(ctx context.Context, shareURL, mountPoint string) (func(), error) {
	if err := os.MkdirAll(mountPoint, 0755); err != nil {
		return nil, fmt.Errorf("create smb mount dir: %w", err)
	}
	share := strings.TrimPrefix(shareURL, "smb:")
	if out, err := exec.CommandContext(ctx, "mount", "-t", "cifs", share, mountPoint, "-o", "guest,ro,vers=2.0").CombinedOutput(); err != nil {
		if out3, err3 := exec.CommandContext(ctx, "mount", "-t", "cifs", share, mountPoint, "-o", "guest,ro").CombinedOutput(); err3 != nil {
			return nil, fmt.Errorf("mount SMB %s failed: %v (%s) / %v (%s)",
				share, err, strings.TrimSpace(string(out)), err3, strings.TrimSpace(string(out3)))
		}
	}
	return func() { _ = exec.Command("umount", mountPoint).Run() }, nil
}

func (l *LiveAdapter) FreeBytesAt(path string) uint64 {
	return freeBytesAt(path)
}

func (l *LiveAdapter) MountNTFS(ctx context.Context, device, mountPoint string) (func(), error) {
	if err := os.MkdirAll(mountPoint, 0755); err != nil {
		return nil, err
	}
	if out, err := exec.CommandContext(ctx, "ntfs-3g", device, mountPoint).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("mount NTFS %s: %w (%s)", device, err, strings.TrimSpace(string(out)))
	}
	return func() { _ = exec.Command("umount", mountPoint).Run() }, nil
}

func (l *LiveAdapter) MountFAT(ctx context.Context, device, mountPoint string) (func(), error) {
	if err := os.MkdirAll(mountPoint, 0755); err != nil {
		return nil, err
	}
	if out, err := exec.CommandContext(ctx, "mount", device, mountPoint).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("mount FAT %s: %w (%s)", device, err, strings.TrimSpace(string(out)))
	}
	return func() { _ = exec.Command("umount", mountPoint).Run() }, nil
}

func (l *LiveAdapter) DownloadImage(ctx context.Context, rawURL, destPath string, onProgress func(written, total int64, mbps float64)) error {
	return downloadHTTPFile(ctx, l.HTTPClient, rawURL, destPath, onProgress)
}

func (l *LiveAdapter) RemovePath(path string) error {
	return os.RemoveAll(path)
}

func (l *LiveAdapter) RunRestore(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error {
	return deploy.RunCommandStream(ctx, spec, onLine)
}

func (l *LiveAdapter) FetchBCDTemplate(ctx context.Context, rawURL string) ([]byte, bool, error) {
	data, err := fetchHTTPBytes(ctx, l.HTTPClient, rawURL)
	return data, false, err
}

func (l *LiveAdapter) InstallBootloader(_ context.Context, plan *deploy.PartitionPlan, winMount, espMount string, patchedBCD []byte) error {
	return deploy.InstallBootloader(plan, winMount, espMount, patchedBCD, l.Logf)
}

func (l *LiveAdapter) SyncRTC(_ context.Context, unixTime int64) error {
	return deploy.SyncRTC(unixTime)
}

func (l *LiveAdapter) PatchOfflineHostname(_ context.Context, systemHivePath, hostname string) error {
	return deploy.PatchOfflineHostname(systemHivePath, hostname)
}

func (l *LiveAdapter) ApplyPostInstall(ctx context.Context, winMount string, req deploy.PostInstallStageRequest) (PostInstallStageResult, error) {
	if !req.Config.Enabled {
		return PostInstallStageResult{PendingWindows: false}, nil
	}
	if err := deploy.ValidatePostInstallConfig(req.Config); err != nil {
		return PostInstallStageResult{}, err
	}
	if req.Config.NICDriverPack != "" && req.NICDriverZipPath == "" {
		programDataDir, _, err := deploy.ResolvePathCaseInsensitive(winMount, "ProgramData")
		if err != nil {
			return PostInstallStageResult{}, fmt.Errorf("resolve ProgramData for NIC driver staging: %w", err)
		}
		tmpZipPath := filepath.Join(programDataDir, deploy.PostInstallDirName, ".nic-pack.zip")
		nicURL := strings.TrimRight(strings.TrimSpace(req.ServerURL), "/") +
			protocol.RoutePostInstallPrefix + "drivers/" + url.PathEscape(req.Config.NICDriverPack)
		l.log("[AGENT] Downloading offline NIC driver pack %s onto Windows partition", nicURL)
		if err := downloadHTTPFile(ctx, l.HTTPClient, nicURL, tmpZipPath, nil); err != nil {
			return PostInstallStageResult{}, fmt.Errorf("download offline NIC driver pack %s: %w", req.Config.NICDriverPack, err)
		}
		defer func() { _ = os.Remove(tmpZipPath) }()
		req.NICDriverZipPath = tmpZipPath
	}
	if err := deploy.StagePostInstallOnWindows(winMount, req); err != nil {
		return PostInstallStageResult{}, err
	}
	return PostInstallStageResult{PendingWindows: true}, nil
}

func (l *LiveAdapter) SyncFilesystems(ctx context.Context) error {
	return exec.CommandContext(ctx, "sync").Run()
}

func (l *LiveAdapter) ExecutePostAction(action protocol.PostAction) error {
	switch strings.ToLower(strings.TrimSpace(string(action))) {
	case string(protocol.PostActionReboot):
		l.log("[AGENT] Executing post-action: reboot")
		return exec.Command("reboot", "-f").Run()
	case string(protocol.PostActionShutdown), "poweroff":
		l.log("[AGENT] Executing post-action: poweroff")
		return exec.Command("poweroff", "-f").Run()
	default:
		l.log("[AGENT] PostAction=%s: staying idle", action)
		return nil
	}
}

// DryRunAdapter simulates destructive host calls while keeping planning, command construction,
// BCD binary patching, hostname validation, and progress reporting identical to LiveAdapter.
type DryRunAdapter struct {
	HTTPClient *http.Client
	MockMAC    string
	MockDisks  []protocol.DiskInfo
	FreeBytes  uint64 // defaults to 16 GiB when 0
	StepDelay  time.Duration
	Logf       func(string, ...interface{})
}

func (d *DryRunAdapter) log(format string, args ...interface{}) {
	if d.Logf != nil {
		d.Logf(format, args...)
	}
}

func (d *DryRunAdapter) ProbeHardware(serverHost string) protocol.ClientRegistration {
	reg := deploy.ProbeHardware(serverHost)
	if strings.TrimSpace(d.MockMAC) != "" {
		reg.MAC = strings.TrimSpace(d.MockMAC)
	} else if reg.MAC == "" {
		reg.MAC = "02:00:00:00:00:01"
	}
	if reg.IP == "" {
		reg.IP = "127.0.0.1"
	}
	if reg.Model == "" {
		reg.Model = "DryRun Virtual PC"
	}
	if len(d.MockDisks) > 0 {
		reg.Disks = append([]protocol.DiskInfo(nil), d.MockDisks...)
	} else {
		reg.Disks = []protocol.DiskInfo{{
			Path:      "/dev/sda",
			Model:     "DryRun Virtual SSD 250GB",
			SizeBytes: 250 * 1000 * 1000 * 1000,
			Transport: "sata",
			Removable: false,
			PartTable: "unknown",
		}}
	}
	return reg
}

func (d *DryRunAdapter) RunPartitionPlan(_ context.Context, plan *deploy.PartitionPlan) error {
	if plan == nil {
		return errors.New("partition plan is nil")
	}
	for _, w := range plan.Warnings {
		d.log("[WARN] %s", w)
	}
	for i, spec := range plan.Commands {
		if err := spec.Validate(); err != nil {
			return fmt.Errorf("step %d/%d invalid command: %w", i+1, len(plan.Commands), err)
		}
		d.log("[DRY-RUN] step %d/%d: %s", i+1, len(plan.Commands), spec.String())
	}
	return nil
}

func (d *DryRunAdapter) DownloadPlugin(_ context.Context, rawURL, destPath string) error {
	d.log("[DRY-RUN] download plugin %s -> %s", rawURL, destPath)
	return nil
}

func (d *DryRunAdapter) MountSMB(_ context.Context, shareURL, mountPoint string) (func(), error) {
	d.log("[DRY-RUN] mount SMB %s -> %s", shareURL, mountPoint)
	return func() { d.log("[DRY-RUN] umount %s", mountPoint) }, nil
}

func (d *DryRunAdapter) FreeBytesAt(_ string) uint64 {
	if d.FreeBytes > 0 {
		return d.FreeBytes
	}
	return 16 * 1024 * 1024 * 1024
}

func (d *DryRunAdapter) MountNTFS(_ context.Context, device, mountPoint string) (func(), error) {
	d.log("[DRY-RUN] mount NTFS %s -> %s", device, mountPoint)
	return func() { d.log("[DRY-RUN] umount %s", mountPoint) }, nil
}

func (d *DryRunAdapter) MountFAT(_ context.Context, device, mountPoint string) (func(), error) {
	d.log("[DRY-RUN] mount FAT %s -> %s", device, mountPoint)
	return func() { d.log("[DRY-RUN] umount %s", mountPoint) }, nil
}

func (d *DryRunAdapter) DownloadImage(_ context.Context, rawURL, destPath string, onProgress func(written, total int64, mbps float64)) error {
	d.log("[DRY-RUN] download image %s -> %s", rawURL, destPath)
	if onProgress != nil {
		onProgress(100, 100, 110.0)
	}
	return nil
}

func (d *DryRunAdapter) RemovePath(_ string) error {
	return nil
}

func (d *DryRunAdapter) RunRestore(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := spec.Validate(); err != nil {
		return err
	}
	d.log("[DRY-RUN] restore command: %s", spec.String())
	samples := []string{
		"Progress: 25% Rate: 95.4 MB/s",
		"Progress: 60% Rate: 112.8 MB/s",
		"Progress: 90% Rate: 118.2 MB/s",
		"Progress: 100% Rate: 115.0 MB/s",
	}
	for _, line := range samples {
		if err := ctx.Err(); err != nil {
			return err
		}
		if onLine != nil {
			onLine(line)
		}
		if d.StepDelay > 0 {
			if err := sleepWithContext(ctx, d.StepDelay); err != nil {
				return err
			}
		}
	}
	return nil
}

// FetchBCDTemplate fetches the real BCD template from the server. To support developer
// dry-runs without Windows-generated templates, HTTP 404 is logged and skipped, whereas
// 5xx/network errors propagate identically to LiveAdapter.
func (d *DryRunAdapter) FetchBCDTemplate(ctx context.Context, rawURL string) ([]byte, bool, error) {
	data, err := fetchHTTPBytes(ctx, d.HTTPClient, rawURL)
	if err != nil {
		var httpErr *HTTPStatusError
		if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
			d.log("[DRY-RUN][WARN] BCD template missing (HTTP 404 at %s); skipping BCD verification", rawURL)
			return nil, true, nil
		}
		return nil, false, err
	}
	return data, false, nil
}

func (d *DryRunAdapter) InstallBootloader(_ context.Context, plan *deploy.PartitionPlan, winMount, espMount string, patchedBCD []byte) error {
	if plan == nil {
		return errors.New("install bootloader: partition plan is nil")
	}
	if err := deploy.VerifyREGFChecksum(patchedBCD); err != nil {
		return fmt.Errorf("install bootloader: invalid patched BCD: %w", err)
	}
	if plan.Firmware == protocol.FirmwareUEFI {
		d.log("[DRY-RUN] UEFI install bootloader win=%s esp=%s bcd=%d bytes", winMount, espMount, len(patchedBCD))
	} else {
		d.log("[DRY-RUN] Legacy install bootloader disk=%s win=%s bcd=%d bytes", plan.DiskPath, winMount, len(patchedBCD))
	}
	return nil
}

func (d *DryRunAdapter) SyncRTC(_ context.Context, unixTime int64) error {
	if unixTime <= 0 {
		return fmt.Errorf("sync RTC: invalid server unix timestamp %d", unixTime)
	}
	d.log("[DRY-RUN] SyncRTC unix=%d", unixTime)
	return nil
}

func (d *DryRunAdapter) PatchOfflineHostname(_ context.Context, _ string, hostname string) error {
	if err := deploy.ValidateHostname(hostname); err != nil {
		return err
	}
	d.log("[DRY-RUN] PatchOfflineHostname hostname=%s", hostname)
	return nil
}

func (d *DryRunAdapter) ApplyPostInstall(_ context.Context, _ string, req deploy.PostInstallStageRequest) (PostInstallStageResult, error) {
	if !req.Config.Enabled {
		return PostInstallStageResult{PendingWindows: false}, nil
	}
	manifestBytes, err := deploy.BuildPostInstallManifest(req)
	if err != nil {
		return PostInstallStageResult{}, err
	}
	ps1 := deploy.RenderPostInstallPS1()
	cmd := deploy.RenderPostInstallCmd()
	reg := deploy.GenerateRunOnceRegFile(deploy.PostInstallRunOnceValueName, deploy.PostInstallWindowsCmdPath)
	d.log("[DRY-RUN] ApplyPostInstall hook=%s manifest=%d bytes ps1=%d bytes cmd=%d bytes reg=%d bytes",
		req.Config.Hook, len(manifestBytes), len(ps1), len(cmd), len(reg))
	return PostInstallStageResult{PendingWindows: false}, nil
}

func (d *DryRunAdapter) SyncFilesystems(_ context.Context) error {
	d.log("[DRY-RUN] sync filesystems")
	return nil
}

func (d *DryRunAdapter) ExecutePostAction(action protocol.PostAction) error {
	d.log("[DRY-RUN] PostAction=%s (skipping host power action)", action)
	return nil
}
