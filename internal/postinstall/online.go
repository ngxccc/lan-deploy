package postinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/wingetpkg"
)

const (
	wuauservRegKey             = `SYSTEM\CurrentControlSet\Services\wuauserv`
	wuPolicyRegKey             = `SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate`
	wuPolicyAURegKey           = `SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU`
	wuServiceStartManual       = 3
	wuServiceStartDisabled     = 4
	wuExitCodeUnavailable      = 86
	wingetExitNoUpdateNeeded   = -1978335189 // 0x8A15002B APPINSTALLER_CLI_ERROR_UPDATE_NOT_APPLICABLE
	wingetExitAlreadyInstalled = -1978335135 // 0x8A150061 APPINSTALLER_CLI_ERROR_PACKAGE_ALREADY_INSTALLED
)

func isWingetCLIFailure(code int) bool {
	u := uint32(code)
	// Match all AppInstaller/Winget CLI errors (0x8A15xxxx) plus WinINet/WinHTTP
	// network/DNS failures (0x80072E00-0x80072FFF, e.g. isolated LAN without DNS)
	// so isolated lab PCs fall back cleanly to the LAN Server Winget-Lite proxy/cache.
	return (u&0xFFFF0000 == 0x8A150000) || (u >= 0x80072E00 && u <= 0x80072FFF)
}

// wuDriverInstallPS uses Windows' built-in Microsoft.Update.Session COM API (zero external modules)
// to scan hardware-matched Driver updates only, download, and install them silently.
// Exit codes:
//   - 0: completed (0 or more drivers installed, no reboot required)
//   - 3010: completed, reboot required
//   - 86: Microsoft.Update.Session COM or wuauserv unavailable (e.g. stripped Windows Lite)
//   - 1: search/download/install error
const wuDriverInstallPS = `$ErrorActionPreference = 'Stop'
try {
  $session = New-Object -ComObject Microsoft.Update.Session
  $searcher = $session.CreateUpdateSearcher()
} catch {
  Write-Output ("WU_UNAVAILABLE: " + $_.Exception.Message)
  exit 86
}
try {
  Write-Output "Scanning Windows Update catalog for missing hardware drivers..."
  $result = $searcher.Search("IsInstalled=0 and Type='Driver' and IsHidden=0")
  $count = $result.Updates.Count
  Write-Output ("Found " + $count + " driver update(s).")
  if ($count -eq 0) { exit 0 }

  $toDownload = New-Object -ComObject Microsoft.Update.UpdateColl
  foreach ($u in $result.Updates) {
    Write-Output ("  + " + $u.Title)
    if (-not $u.EulaAccepted) { $u.AcceptEula() }
    [void]$toDownload.Add($u)
  }

  $downloader = $session.CreateUpdateDownloader()
  $downloader.Updates = $toDownload
  $dlRes = $downloader.Download()
  Write-Output ("Download ResultCode=" + $dlRes.ResultCode)

  $toInstall = New-Object -ComObject Microsoft.Update.UpdateColl
  foreach ($u in $toDownload) {
    if ($u.IsDownloaded) { [void]$toInstall.Add($u) }
  }
  if ($toInstall.Count -eq 0) {
    Write-Output "WU_DOWNLOAD_FAILED: no drivers downloaded successfully."
    exit 1
  }

  $installer = $session.CreateUpdateInstaller()
  $installer.Updates = $toInstall
  $instRes = $installer.Install()
  Write-Output ("Install ResultCode=" + $instRes.ResultCode + " RebootRequired=" + $instRes.RebootRequired)
  if ($instRes.RebootRequired) { exit 3010 }
  if ($instRes.ResultCode -eq 2 -or $instRes.ResultCode -eq 3) { exit 0 }
  exit 1
} catch {
  $msg = $_.Exception.Message
  Write-Output ("WU_ERROR: " + $msg)
  if ($msg -match '0x80070422|0x80070424|0x8024002E|0x800706BA|REGDB_E_CLASSNOTREG|80040154') {
    exit 86
  }
  exit 1
}`

// runOnlineDrivers scans and installs hardware-matched drivers via Windows Update.
// Handling of customized Windows builds:
//   - Disabled Windows Update (wuauserv Start=4): temporarily sets Start=3 (Manual), starts wuauserv,
//     installs drivers, and ALWAYS stops + restores Start=4 via defer.
//   - Stripped Windows Lite (wuauserv missing or COM unavailable): cannot reinstall Windows Update;
//     logs clearly and degrades gracefully without failing if a local fallback (DriverPack/SDIO) is configured.
func (r *runnerState) runOnlineDrivers(ctx context.Context, manifest contract.PostInstallManifest, reachable, hasLocalFallback bool) {
	start := r.deps.Now()
	if reachable {
		r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: scanning hardware drivers online (Windows Update)", "")
	}
	r.writeLog("Starting online hardware-matched driver scan (Windows Update)")

	scExe := filepath.Join(r.deps.SystemRoot, "System32", "sc.exe")

	// 1. Probe wuauserv registry state to distinguish standard, disabled, and stripped Windows Lite builds.
	origStart, exists, regErr := r.deps.GetRegistryDWORD("HKLM", wuauservRegKey, "Start")
	if regErr != nil {
		r.writeLog(fmt.Sprintf("Warning: failed to query wuauserv registry Start value: %v", regErr))
	} else if !exists {
		r.writeLog("Windows Update service (wuauserv) is missing from Registry — image appears to be a stripped Windows Lite build (cannot reinstall Windows Update automatically).")
		if hasLocalFallback {
			r.writeLog("Falling back automatically to configured local driver pack / SDIO without aborting.")
		} else {
			r.errs = append(r.errs, "online drivers: Windows Update service (wuauserv) is stripped from this Windows image and no fallback driver_pack/driver_tool (SDIO) is configured")
		}
		return
	}

	// 2. If Windows Update was disabled (Start=4), temporarily set Start=3 and ALWAYS restore Start=4 on exit.
	if regErr == nil && exists && origStart == wuServiceStartDisabled {
		r.writeLog("Windows Update service (wuauserv) is disabled (Start=4); temporarily enabling (Start=3) for driver installation and will restore Start=4 afterward.")
		if err := r.setWuauservStart(ctx, scExe, wuServiceStartManual); err != nil {
			r.writeLog(fmt.Sprintf("Failed to temporarily enable wuauserv (check if locked by Windows Update Blocker/ACL): %v", err))
			if hasLocalFallback {
				r.writeLog("Falling back to local driver pack / SDIO.")
			} else {
				r.errs = append(r.errs, fmt.Sprintf("online drivers: failed to temporarily enable wuauserv: %v", err))
			}
			return
		}
		defer func() {
			r.writeLog("Restoring Windows Update service (wuauserv) back to disabled state (Start=4)")
			stopRes := r.deps.RunCommand(ctx, "", scExe, "stop", "wuauserv")
			if strings.TrimSpace(stopRes.Output) != "" {
				r.logLines("sc(stop wuauserv): ", stopRes.Output)
			}
			if restoreErr := r.setWuauservStart(ctx, scExe, wuServiceStartDisabled); restoreErr != nil {
				r.writeLog(fmt.Sprintf("Warning: failed to restore wuauserv Start=4: %v", restoreErr))
			}
		}()

		startRes := r.deps.RunCommand(ctx, "", scExe, "start", "wuauserv")
		if strings.TrimSpace(startRes.Output) != "" {
			r.logLines("sc(start wuauserv): ", startRes.Output)
		}
	}

	// 3. Log diagnostic warnings if Group Policy blocks WU driver delivery.
	r.logWUPolicyDiagnostics()

	// 4. Execute Driver-only Windows Update scan & install via built-in COM API.
	psExe := filepath.Join(r.deps.SystemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	res := r.deps.RunCommand(ctx, "", psExe, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", wuDriverInstallPS)
	r.logLines("wu-drivers: ", res.Output)

	if res.Err != nil {
		r.writeLog(fmt.Sprintf("Online driver scan launch error: %v", res.Err))
		if hasLocalFallback {
			r.writeLog("Online driver scan unavailable; falling back to local driver pack / SDIO.")
		} else {
			r.errs = append(r.errs, fmt.Sprintf("online drivers: %v", res.Err))
		}
		return
	}

	elapsed := r.deps.Now().Sub(start).Round(100 * time.Millisecond)
	switch res.ExitCode {
	case 0:
		r.writeLog(fmt.Sprintf("Online Windows Update driver scan completed (exit 0, elapsed=%s)", elapsed))
	case 3010:
		r.writeLog(fmt.Sprintf("Online Windows Update driver install succeeded and requested reboot (exit 3010, elapsed=%s)", elapsed))
		r.rebootNeeded = true
	case wuExitCodeUnavailable:
		r.writeLog(fmt.Sprintf("Windows Update COM / service is unavailable on this Windows image (stripped Lite build or blocked policy, elapsed=%s).", elapsed))
		if hasLocalFallback {
			r.writeLog("Falling back automatically to configured local driver pack / SDIO without aborting.")
		} else {
			r.errs = append(r.errs, "online drivers: Windows Update is stripped or blocked on this image and no fallback driver_pack/driver_tool (SDIO) is configured")
		}
	default:
		r.writeLog(fmt.Sprintf("Online Windows Update driver scan exited with code %d (elapsed=%s)", res.ExitCode, elapsed))
		if hasLocalFallback {
			r.writeLog("Falling back to configured local driver pack / SDIO without aborting.")
		} else {
			r.errs = append(r.errs, fmt.Sprintf("online drivers exited with code %d", res.ExitCode))
		}
	}
}

// setWuauservStart updates wuauserv startup mode through Service Control Manager (sc.exe config),
// which runs under NT AUTHORITY\SYSTEM and succeeds even when direct Registry writes to
// HKLM\SYSTEM\CurrentControlSet\Services\wuauserv return Access Denied. Falls back to
// SetRegistryDWORD if sc.exe config fails.
func (r *runnerState) setWuauservStart(ctx context.Context, scExe string, startVal uint32) error {
	mode := "demand"
	if startVal == wuServiceStartDisabled {
		mode = "disabled"
	}
	scRes := r.deps.RunCommand(ctx, "", scExe, "config", "wuauserv", "start=", mode)
	if strings.TrimSpace(scRes.Output) != "" {
		r.logLines(fmt.Sprintf("sc(config wuauserv %s): ", mode), scRes.Output)
	}
	if scRes.Err == nil && scRes.ExitCode == 0 {
		return nil
	}
	regErr := r.deps.SetRegistryDWORD("HKLM", wuauservRegKey, "Start", startVal)
	if regErr == nil {
		return nil
	}
	if scRes.Err != nil {
		return fmt.Errorf("sc config (%s) and registry (%w)", scRes.Err.Error(), regErr)
	}
	return fmt.Errorf("sc config exit=%d and registry (%w)", scRes.ExitCode, regErr)
}

func (r *runnerState) logWUPolicyDiagnostics() {
	if val, ok, err := r.deps.GetRegistryDWORD("HKLM", wuPolicyRegKey, "ExcludeWUDriversInQualityUpdate"); err == nil && ok && val == 1 {
		r.writeLog("Warning: Group Policy ExcludeWUDriversInQualityUpdate=1 is set; Windows Update may skip driver updates.")
	}
	if val, ok, err := r.deps.GetRegistryDWORD("HKLM", wuPolicyRegKey, "DoNotConnectToWindowsUpdateInternetLocations"); err == nil && ok && val == 1 {
		r.writeLog("Warning: Group Policy DoNotConnectToWindowsUpdateInternetLocations=1 is set; online Windows Update may be blocked.")
	}
	if val, ok, err := r.deps.GetRegistryDWORD("HKLM", wuPolicyAURegKey, "NoAutoUpdate"); err == nil && ok && val == 1 {
		r.writeLog("Info: Group Policy NoAutoUpdate=1 detected (on-demand driver scan will still be attempted).")
	}
}

// auditMissingDrivers logs any remaining devices with missing/problem drivers via pnputil
// so operators can inspect exact Hardware IDs in the Web UI log viewer. Best-effort only.
func (r *runnerState) auditMissingDrivers(ctx context.Context) {
	pnpExe := filepath.Join(r.deps.SystemRoot, "System32", "pnputil.exe")
	res := r.deps.RunCommand(ctx, "", pnpExe, "/enum-devices", "/problem")
	if res.Err != nil {
		r.writeLog(fmt.Sprintf("Missing-driver audit skipped (%v)", res.Err))
		return
	}
	trimmed := strings.TrimSpace(res.Output)
	if trimmed == "" {
		r.writeLog("Missing-driver audit (pnputil /enum-devices /problem): no problem devices reported.")
		return
	}
	r.writeLog("Missing-driver audit (pnputil /enum-devices /problem):")
	r.logLines("  ", res.Output)
}

// defaultFindWinget locates winget.exe across PATH, current user's WindowsApps alias,
// and system-wide Program Files\WindowsApps (for SetupComplete / SYSTEM execution).
func defaultFindWinget() (string, error) {
	if found, err := exec.LookPath("winget.exe"); err == nil && strings.TrimSpace(found) != "" {
		return found, nil
	}
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		cand := filepath.Join(localAppData, "Microsoft", "WindowsApps", "winget.exe")
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, nil
		}
	}
	progFiles := strings.TrimSpace(os.Getenv("ProgramFiles"))
	if progFiles == "" {
		progFiles = `C:\Program Files`
	}
	patterns := []string{
		filepath.Join(progFiles, "WindowsApps", "Microsoft.DesktopAppInstaller_*_x64__8wekyb3d8bbwe", "winget.exe"),
		filepath.Join(progFiles, "WindowsApps", "Microsoft.DesktopAppInstaller_*_arm64__8wekyb3d8bbwe", "winget.exe"),
		filepath.Join(progFiles, "WindowsApps", "Microsoft.DesktopAppInstaller_*", "winget.exe"),
	}
	for _, pat := range patterns {
		matches, err := filepath.Glob(pat)
		if err != nil || len(matches) == 0 {
			continue
		}
		sort.Strings(matches)
		return matches[len(matches)-1], nil
	}
	return "", fmt.Errorf("winget.exe not found")
}

// defaultResolveWingetLite resolves a Winget Package ID on stripped Windows Lite images
// without winget.exe or Microsoft Store: first queries the LAN server cache (so an entire lab
// shares 1 upstream lookup), then falls back to resolving microsoft/winget-pkgs directly over HTTPS.
func defaultResolveWingetLite(ctx context.Context, lanClient, directClient *http.Client, serverURL string, reachable bool, pkgID string) (wingetpkg.ResolvedInstaller, error) {
	var lanErr string
	if reachable && strings.TrimSpace(serverURL) != "" {
		base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
		resolveURL := fmt.Sprintf("%s%s?id=%s", base, contract.RouteWingetResolve, url.QueryEscape(pkgID))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, resolveURL, nil)
		if err == nil {
			resp, err := lanClient.Do(req)
			if err != nil {
				lanErr = fmt.Sprintf("LAN server resolve failed: %v", err)
			} else {
				body, readErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
				_ = resp.Body.Close()
				if readErr == nil && resp.StatusCode == http.StatusOK {
					var resolved wingetpkg.ResolvedInstaller
					if json.Unmarshal(body, &resolved) == nil && strings.TrimSpace(resolved.URL) != "" {
						// Prefer LAN Server proxy/cache URL so isolated lab PCs without Internet
						// or DNS download the SHA-256-verified installer over LAN.
						if lanDL := strings.TrimSpace(resolved.LANDownloadURL); lanDL != "" {
							if strings.HasPrefix(lanDL, "http://") || strings.HasPrefix(lanDL, "https://") {
								resolved.URL = lanDL
							} else {
								if !strings.HasPrefix(lanDL, "/") {
									lanDL = "/" + lanDL
								}
								resolved.URL = base + lanDL
							}
						}
						return resolved, nil
					}
				} else {
					lanErr = fmt.Sprintf("LAN server HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
				}
			}
		}
	}
	resolver := sharedWingetLiteResolver(directClient)
	resolved, err := resolver.Resolve(ctx, pkgID)
	if err != nil && lanErr != "" {
		return wingetpkg.ResolvedInstaller{}, fmt.Errorf("%s; direct fallback failed: %w", lanErr, err)
	}
	return resolved, err
}

// runWingetPackages installs configured Windows software packages silently via winget.exe,
// or automatically falls back to Winget-Lite Direct HTTPS (resolving official vendor .msi/.exe
// + SHA-256 from microsoft/winget-pkgs) when winget.exe is stripped on Windows Lite images.
func (r *runnerState) runWingetPackages(ctx context.Context, manifest contract.PostInstallManifest, reachable bool) {
	wingetExe, err := r.deps.FindWinget()
	if err != nil || strings.TrimSpace(wingetExe) == "" {
		r.writeLog("winget.exe not installed on this Windows image (stripped Windows Lite) — automatically switching to Winget-Lite Direct HTTPS fallback (microsoft/winget-pkgs).")
		r.runWingetLiteFallback(ctx, manifest, reachable)
		return
	}
	r.writeLog("Using winget executable: " + wingetExe)

	for i, pkgID := range manifest.WingetPackages {
		if err := contract.ValidateWingetPackageID(pkgID); err != nil {
			r.writeLog(fmt.Sprintf("Invalid winget package ID %q: %v", pkgID, err))
			r.errs = append(r.errs, fmt.Sprintf("winget %s: %v", pkgID, err))
			continue
		}
		if reachable {
			r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: winget install "+pkgID, "")
		}
		r.writeLog("Installing winget package: " + pkgID)
		res := r.deps.RunCommand(ctx, "", wingetExe,
			"install",
			"--id", pkgID,
			"--source", "winget",
			"--exact",
			"--silent",
			"--accept-package-agreements",
			"--accept-source-agreements",
			"--disable-interactivity",
		)
		r.logLines("winget("+pkgID+"): ", res.Output)
		if res.Err != nil {
			r.writeLog(fmt.Sprintf("winget (%s) launch error: %v — falling back to Winget-Lite Direct HTTPS (microsoft/winget-pkgs).", pkgID, res.Err))
			r.runWingetLiteFallbackForPackages(ctx, manifest, reachable, manifest.WingetPackages[i:])
			return
		}
		switch u := uint32(res.ExitCode); {
		case res.ExitCode == 0:
			r.writeLog(fmt.Sprintf("winget (%s) installed successfully (exit 0)", pkgID))
		case int32(u) == wingetExitNoUpdateNeeded || int32(u) == wingetExitAlreadyInstalled:
			r.writeLog(fmt.Sprintf("winget (%s) already installed / up to date (exit %d / 0x%08X)", pkgID, res.ExitCode, u))
		case res.ExitCode == 3010 || res.ExitCode == 1641:
			r.writeLog(fmt.Sprintf("winget (%s) installed and requested reboot (exit %d)", pkgID, res.ExitCode))
			r.rebootNeeded = true
		case isWingetCLIFailure(res.ExitCode):
			r.writeLog(fmt.Sprintf("winget (%s) failed with AppInstaller error (exit %d / 0x%08X) — falling back to Winget-Lite Direct HTTPS (microsoft/winget-pkgs).", pkgID, res.ExitCode, u))
			r.runWingetLiteFallbackForPackages(ctx, manifest, reachable, manifest.WingetPackages[i:])
			return
		default:
			r.writeLog(fmt.Sprintf("winget (%s) exited with code %d", pkgID, res.ExitCode))
			r.errs = append(r.errs, fmt.Sprintf("winget %s exited with code %d", pkgID, res.ExitCode))
		}
	}
}

func (r *runnerState) runWingetLiteFallback(ctx context.Context, manifest contract.PostInstallManifest, reachable bool) {
	r.runWingetLiteFallbackForPackages(ctx, manifest, reachable, manifest.WingetPackages)
}

func (r *runnerState) runWingetLiteFallbackForPackages(ctx context.Context, manifest contract.PostInstallManifest, reachable bool, packages []string) {
	installersDir := filepath.Join(r.baseDir, "online-installers")
	if err := os.MkdirAll(installersDir, 0o755); err != nil {
		r.writeLog(fmt.Sprintf("Create online-installers dir error: %v", err))
		r.errs = append(r.errs, fmt.Sprintf("winget-lite dir: %v", err))
		return
	}

	for _, pkgID := range packages {
		if err := contract.ValidateWingetPackageID(pkgID); err != nil {
			r.writeLog(fmt.Sprintf("Invalid winget package ID %q: %v", pkgID, err))
			r.errs = append(r.errs, fmt.Sprintf("winget-lite %s: %v", pkgID, err))
			continue
		}
		if reachable {
			r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: resolving "+pkgID+" (Winget-Lite)", "")
		}
		resolved, err := r.deps.ResolveWingetLite(ctx, manifest.ServerURL, reachable, pkgID)
		if err != nil {
			msg := fmt.Sprintf("winget-lite %s: %v (winget.exe missing; configure a Direct HTTPS OnlineInstaller or local .msi)", pkgID, err)
			r.writeLog(msg)
			r.errs = append(r.errs, msg)
			continue
		}
		r.writeLog(fmt.Sprintf("Winget-Lite resolved %s@%s (%s) -> %s", pkgID, resolved.Version, resolved.InstallerType, resolved.URL))

		ext := ".exe"
		if resolved.InstallerType == "msi" || resolved.InstallerType == "wix" {
			ext = ".msi"
		}
		safeName := sanitizeWingetInstallerName(pkgID) + ext
		item := contract.OnlineInstaller{
			Name:       safeName,
			URL:        resolved.URL,
			SilentArgs: resolved.SilentArgs,
			SHA256:     resolved.SHA256,
		}
		r.executeOnlineInstaller(ctx, manifest, reachable, installersDir, item)
	}
}

func sanitizeWingetInstallerName(pkgID string) string {
	var b strings.Builder
	for i := 0; i < len(pkgID); i++ {
		c := pkgID[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ". ")
	if out == "" {
		return "winget_pkg"
	}
	return out
}

const onlineInstallerPrefetchWorkers = 2

type prefetchedInstaller struct {
	item      contract.OnlineInstaller
	fileName  string
	isMSI     bool
	localPath string
	extraArgs []string
	err       error
}

// runOnlineInstallers downloads direct HTTP/HTTPS .msi or .exe installers (with optional SHA-256 check)
// and runs them silently. Downloads overlap using a bounded 2-worker prefetch window while installer
// execution remains strictly serial (1 installer at a time) to avoid Windows Installer error 1618.
func (r *runnerState) runOnlineInstallers(ctx context.Context, manifest contract.PostInstallManifest, reachable bool) {
	items := manifest.OnlineInstallers
	if len(items) == 0 {
		return
	}
	installersDir := filepath.Join(r.baseDir, "online-installers")
	if err := os.MkdirAll(installersDir, 0o755); err != nil {
		r.writeLog(fmt.Sprintf("Create online-installers dir error: %v", err))
		r.errs = append(r.errs, fmt.Sprintf("online-installers dir: %v", err))
		return
	}
	if len(items) == 1 || !canPrefetchUniqueFileNames(items) {
		for _, item := range items {
			r.executeOnlineInstaller(ctx, manifest, reachable, installersDir, item)
		}
		return
	}

	prefetchCtx, cancelPrefetch := context.WithCancel(ctx)
	defer cancelPrefetch()

	results := make([]chan prefetchedInstaller, len(items))
	var wg sync.WaitGroup
	defer wg.Wait()

	sem := make(chan struct{}, onlineInstallerPrefetchWorkers)
	startPrefetch := func(idx int) {
		if idx >= len(items) {
			return
		}
		ch := make(chan prefetchedInstaller, 1)
		results[idx] = ch
		item := items[idx]
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := prefetchedInstaller{item: item}
			if err := contract.ValidateOnlineInstallers([]contract.OnlineInstaller{item}); err != nil {
				res.err = fmt.Errorf("invalid online installer %q: %w", item.Name, err)
				ch <- res
				return
			}
			extraArgs, err := contract.SplitCommandArgs(item.SilentArgs)
			if err != nil {
				res.err = fmt.Errorf("invalid silent_args: %w", err)
				ch <- res
				return
			}
			fileName, isMSI := resolveOnlineInstallerFileName(item.Name, item.URL)
			localPath := filepath.Join(installersDir, fileName)
			res.fileName = fileName
			res.isMSI = isMSI
			res.localPath = localPath
			res.extraArgs = extraArgs

			select {
			case sem <- struct{}{}:
			case <-prefetchCtx.Done():
				res.err = prefetchCtx.Err()
				ch <- res
				return
			}
			res.err = r.downloadToFileWithSHA256(prefetchCtx, item.URL, localPath, item.SHA256)
			<-sem
			ch <- res
		}()
	}

	initial := onlineInstallerPrefetchWorkers
	if initial > len(items) {
		initial = len(items)
	}
	for i := 0; i < initial; i++ {
		startPrefetch(i)
	}

	for i := range items {
		res := <-results[i]
		// Keep up to 2 downloads in flight ahead of the currently installing item.
		if next := i + onlineInstallerPrefetchWorkers; next < len(items) {
			startPrefetch(next)
		}
		if res.err != nil {
			r.writeLog(fmt.Sprintf("Online installer %s prefetch/download error: %v", res.item.Name, res.err))
			r.errs = append(r.errs, fmt.Sprintf("online installer %s: %v", res.item.Name, res.err))
			continue
		}
		r.writeLog(fmt.Sprintf("Prefetched online installer %s from %s", res.item.Name, res.item.URL))
		r.runPreparedOnlineInstaller(ctx, manifest, reachable, installersDir, res.item, res.fileName, res.isMSI, res.localPath, res.extraArgs)
	}
}

func canPrefetchUniqueFileNames(items []contract.OnlineInstaller) bool {
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		fileName, _ := resolveOnlineInstallerFileName(item.Name, item.URL)
		key := strings.ToLower(fileName)
		if _, dup := seen[key]; dup {
			return false
		}
		seen[key] = struct{}{}
	}
	return true
}

func (r *runnerState) executeOnlineInstaller(ctx context.Context, manifest contract.PostInstallManifest, reachable bool, installersDir string, item contract.OnlineInstaller) {
	if err := contract.ValidateOnlineInstallers([]contract.OnlineInstaller{item}); err != nil {
		r.writeLog(fmt.Sprintf("Invalid online installer %q: %v", item.Name, err))
		r.errs = append(r.errs, fmt.Sprintf("online installer %s: %v", item.Name, err))
		return
	}

	fileName, isMSI := resolveOnlineInstallerFileName(item.Name, item.URL)
	localPath := filepath.Join(installersDir, fileName)

	if reachable {
		r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: downloading "+item.Name, "")
	}
	r.writeLog(fmt.Sprintf("Downloading online installer %s from %s", item.Name, item.URL))
	if err := r.downloadToFileWithSHA256(ctx, item.URL, localPath, item.SHA256); err != nil {
		r.writeLog(fmt.Sprintf("Online installer %s download error: %v", item.Name, err))
		r.errs = append(r.errs, fmt.Sprintf("online installer %s: %v", item.Name, err))
		return
	}

	extraArgs, err := contract.SplitCommandArgs(item.SilentArgs)
	if err != nil {
		r.writeLog(fmt.Sprintf("Online installer %s invalid silent_args: %v", item.Name, err))
		r.errs = append(r.errs, fmt.Sprintf("online installer %s: %v", item.Name, err))
		return
	}

	r.runPreparedOnlineInstaller(ctx, manifest, reachable, installersDir, item, fileName, isMSI, localPath, extraArgs)
}

func (r *runnerState) runPreparedOnlineInstaller(
	ctx context.Context,
	manifest contract.PostInstallManifest,
	reachable bool,
	installersDir string,
	item contract.OnlineInstaller,
	fileName string,
	isMSI bool,
	localPath string,
	extraArgs []string,
) {
	if reachable {
		r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: installing "+item.Name, "")
	}

	var res CommandResult
	if isMSI {
		msiExe := filepath.Join(r.deps.SystemRoot, "System32", "msiexec.exe")
		args := append([]string{"/i", localPath, "/qn", "/norestart"}, extraArgs...)
		r.writeLog(fmt.Sprintf("Running silent MSI %s", fileName))
		res = r.deps.RunCommand(ctx, installersDir, msiExe, args...)
	} else {
		r.writeLog(fmt.Sprintf("Running silent EXE %s (args=%q)", fileName, item.SilentArgs))
		res = r.deps.RunCommand(ctx, installersDir, localPath, extraArgs...)
	}

	r.logLines(item.Name+": ", res.Output)
	if res.Err != nil {
		r.writeLog(fmt.Sprintf("Online installer %s launch error: %v", item.Name, res.Err))
		r.errs = append(r.errs, fmt.Sprintf("online installer %s: %v", item.Name, res.Err))
		return
	}
	r.writeLog(fmt.Sprintf("Online installer %s exited with code %d", item.Name, res.ExitCode))
	if res.ExitCode == 3010 || res.ExitCode == 1641 {
		r.rebootNeeded = true
	} else if res.ExitCode != 0 {
		r.errs = append(r.errs, fmt.Sprintf("online installer %s exited with code %d", item.Name, res.ExitCode))
	}
}

func resolveOnlineInstallerFileName(name, rawURL string) (fileName string, isMSI bool) {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == ".msi" {
		return name, true
	}
	if ext == ".exe" {
		return name, false
	}
	if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil {
		urlExt := strings.ToLower(filepath.Ext(u.Path))
		if urlExt == ".msi" {
			return name + ".msi", true
		}
	}
	return name + ".exe", false
}

func (r *runnerState) downloadToFileWithSHA256(ctx context.Context, rawURL, destPath, expectedSHA256 string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := r.deps.DownloadClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("GET %s returned HTTP %d: %s", rawURL, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	tmpPath := destPath + ".part"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(out, hasher), resp.Body)
	if err != nil {
		_ = out.Close()
		return err
	}
	if resp.ContentLength >= 0 && written != resp.ContentLength {
		_ = out.Close()
		return fmt.Errorf("truncated download for %s: wrote %d of %d bytes", rawURL, written, resp.ContentLength)
	}
	if err := out.Close(); err != nil {
		return err
	}

	wantSHA := strings.ToLower(strings.TrimSpace(expectedSHA256))
	if wantSHA != "" {
		actualSHA := hex.EncodeToString(hasher.Sum(nil))
		if actualSHA != wantSHA {
			return fmt.Errorf("SHA-256 mismatch for %s: got %s, want %s", rawURL, actualSHA, wantSHA)
		}
	}

	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

var (
	wingetLiteResolverMu     sync.Mutex
	wingetLiteResolverClient *http.Client
	wingetLiteResolverCached *wingetpkg.Resolver
)

func sharedWingetLiteResolver(directClient *http.Client) *wingetpkg.Resolver {
	wingetLiteResolverMu.Lock()
	defer wingetLiteResolverMu.Unlock()
	if wingetLiteResolverCached == nil || wingetLiteResolverClient != directClient {
		wingetLiteResolverClient = directClient
		wingetLiteResolverCached = wingetpkg.NewResolver(directClient)
	}
	return wingetLiteResolverCached
}
