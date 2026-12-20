package postinstall

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"lan-deploy/internal/contract"
)

func (r *runnerState) runBuiltinTasks(ctx context.Context, manifest contract.PostInstallManifest, reachable bool) {
	for _, taskID := range manifest.BuiltinTasks {
		if ctx.Err() != nil {
			r.errs = append(r.errs, fmt.Sprintf("builtin task %s: %v", taskID, ctx.Err()))
			return
		}
		if reachable {
			r.sendProgress(ctx, manifest, contract.StatePostInstall, 99, "Windows Post-Install: builtin task "+taskID, "")
		}
		r.writeLog("Running builtin task: " + taskID)
		if err := r.executeBuiltinTask(ctx, taskID); err != nil {
			r.writeLog(fmt.Sprintf("Builtin task %s failed: %v", taskID, err))
			r.errs = append(r.errs, fmt.Sprintf("builtin task %s: %v", taskID, err))
		} else {
			r.writeLog(fmt.Sprintf("Builtin task %s completed", taskID))
		}
	}
}

func (r *runnerState) executeBuiltinTask(ctx context.Context, taskID string) error {
	switch taskID {
	case contract.BuiltinTaskPowerLabNoSleep:
		return r.taskPowerLabNoSleep(ctx)
	case contract.BuiltinTaskPowerHighPerformance:
		return r.taskPowerHighPerformance(ctx)
	case contract.BuiltinTaskDisableFastStartup:
		return r.taskDisableFastStartup()
	case contract.BuiltinTaskTimezoneVNNTP:
		return r.taskTimezoneVNNTP(ctx)
	case contract.BuiltinTaskEnableRDP:
		return r.taskEnableRDP(ctx)
	case contract.BuiltinTaskEnableLongPaths:
		return r.taskEnableLongPaths()
	case contract.BuiltinTaskEnableNumLockStartup:
		return r.taskEnableNumLockStartup()
	case contract.BuiltinTaskDisableAutoPlay:
		return r.taskDisableAutoPlay()
	case contract.BuiltinTaskCleanupTemp:
		return r.taskCleanupTemp()
	case contract.BuiltinTaskLANNetworkFix:
		return r.taskLANNetworkFix(ctx)
	case contract.BuiltinTaskExplorerShowFileExt:
		return r.taskExplorerShowFileExt()
	case contract.BuiltinTaskExplorerDisableGroupByDate:
		return r.taskExplorerDisableGroupByDate(ctx)
	case contract.BuiltinTaskExplorerShowHiddenFiles:
		return r.taskExplorerShowHiddenFiles()
	case contract.BuiltinTaskExplorerOpenThisPC:
		return r.taskExplorerOpenThisPC()
	case contract.BuiltinTaskExplorerClassicContextMenu:
		return r.taskExplorerClassicContextMenu()
	case contract.BuiltinTaskExplorerShowDesktopIcons:
		return r.taskExplorerShowDesktopIcons()
	case contract.BuiltinTaskExplorerCompactView:
		return r.taskExplorerCompactView()
	case contract.BuiltinTaskExplorerDisableRecentFiles:
		return r.taskExplorerDisableRecentFiles()
	case contract.BuiltinTaskExplorerIconsOnly:
		return r.taskExplorerIconsOnly()
	case contract.BuiltinTaskExplorerShowTypeOverlay:
		return r.taskExplorerShowTypeOverlay()
	case contract.BuiltinTaskExplorerFolderSizeTips:
		return r.taskExplorerFolderSizeTips()
	case contract.BuiltinTaskExplorerShowFullPath:
		return r.taskExplorerShowFullPath()
	case contract.BuiltinTaskExplorerShowEmptyDrives:
		return r.taskExplorerShowEmptyDrives()
	case contract.BuiltinTaskExplorerShowMergeConflicts:
		return r.taskExplorerShowMergeConflicts()
	case contract.BuiltinTaskExplorerDisableSyncNotifications:
		return r.taskExplorerDisableSyncNotifications()
	case contract.BuiltinTaskExplorerDisableSharingWizard:
		return r.taskExplorerDisableSharingWizard()
	case contract.BuiltinTaskExplorerSeparateProcess:
		return r.taskExplorerSeparateProcess()
	case contract.BuiltinTaskExplorerNavExpandCurrent:
		return r.taskExplorerNavExpandCurrent()
	case contract.BuiltinTaskExplorerNavShowAllFolders:
		return r.taskExplorerNavShowAllFolders()
	case contract.BuiltinTaskExplorerShowProtectedOSFiles:
		return r.taskExplorerShowProtectedOSFiles()
	case contract.BuiltinTaskExplorerRestorePreviousFolders:
		return r.taskExplorerRestorePreviousFolders()
	case contract.BuiltinTaskTaskbarAlignLeft:
		return r.taskTaskbarAlignLeft()
	case contract.BuiltinTaskTaskbarCleanClutter:
		return r.taskTaskbarCleanClutter()
	case contract.BuiltinTaskTaskbarEndTask:
		return r.taskTaskbarEndTask()
	case contract.BuiltinTaskTaskbarShowSeconds:
		return r.taskTaskbarShowSeconds()
	case contract.BuiltinTaskEnableDarkMode:
		return r.taskEnableDarkMode()
	case contract.BuiltinTaskEnableClipboardHistory:
		return r.taskEnableClipboardHistory()
	case contract.BuiltinTaskDisableMouseAcceleration:
		return r.taskDisableMouseAcceleration()
	case contract.BuiltinTaskDisableStickyKeys:
		return r.taskDisableStickyKeys()
	case contract.BuiltinTaskDisableStartWebSearch:
		return r.taskDisableStartWebSearch()
	case contract.BuiltinTaskDisableWindowsTelemetry:
		return r.taskDisableWindowsTelemetry()
	case contract.BuiltinTaskDisableWindowsAdsTips:
		return r.taskDisableWindowsAdsTips()
	case contract.BuiltinTaskDisableGameDVR:
		return r.taskDisableGameDVR()
	default:
		return fmt.Errorf("unsupported builtin task %q", taskID)
	}
}

func (r *runnerState) taskPowerLabNoSleep(ctx context.Context) error {
	powercfg := filepath.Join(r.deps.SystemRoot, "System32", "powercfg.exe")
	// Disabling hibernation can return non-zero on VMs without hibernation support; log as warning.
	hib := r.deps.RunCommand(ctx, "", powercfg, "/hibernate", "off")
	r.logLines("powercfg: ", hib.Output)
	if hib.Err != nil {
		return fmt.Errorf("launch powercfg /hibernate off: %w", hib.Err)
	}
	if hib.ExitCode != 0 {
		r.writeLog(fmt.Sprintf("powercfg /hibernate off exited with code %d (continuing)", hib.ExitCode))
	}

	settings := [][]string{
		{"/change", "standby-timeout-ac", "0"},
		{"/change", "standby-timeout-dc", "0"},
		{"/change", "hibernate-timeout-ac", "0"},
		{"/change", "hibernate-timeout-dc", "0"},
		{"/change", "disk-timeout-ac", "0"},
	}
	for _, args := range settings {
		res := r.deps.RunCommand(ctx, "", powercfg, args...)
		r.logLines("powercfg: ", res.Output)
		if res.Err != nil {
			return fmt.Errorf("launch powercfg %s: %w", strings.Join(args, " "), res.Err)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("powercfg %s exited with code %d", strings.Join(args, " "), res.ExitCode)
		}
	}
	return nil
}

func (r *runnerState) taskDisableFastStartup() error {
	const subKey = `SYSTEM\CurrentControlSet\Control\Session Manager\Power`
	if err := r.deps.SetRegistryDWORD("HKLM", subKey, "HiberbootEnabled", 0); err != nil {
		return fmt.Errorf("disable fast startup registry write: %w", err)
	}
	r.writeLog(`Set HKLM\` + subKey + `\HiberbootEnabled = 0`)
	return nil
}

func (r *runnerState) taskTimezoneVNNTP(ctx context.Context) error {
	tzutil := filepath.Join(r.deps.SystemRoot, "System32", "tzutil.exe")
	res := r.deps.RunCommand(ctx, "", tzutil, "/s", "SE Asia Standard Time")
	r.logLines("tzutil: ", res.Output)
	if res.Err != nil {
		return fmt.Errorf("launch tzutil: %w", res.Err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("tzutil exited with code %d", res.ExitCode)
	}

	// Ensure Windows Time service is running before resyncing; resync stays best-effort for offline labs.
	scExe := filepath.Join(r.deps.SystemRoot, "System32", "sc.exe")
	_ = r.deps.RunCommand(ctx, "", scExe, "config", "w32time", "start=", "auto")
	_ = r.deps.RunCommand(ctx, "", scExe, "start", "w32time")

	w32tm := filepath.Join(r.deps.SystemRoot, "System32", "w32tm.exe")
	syncRes := r.deps.RunCommand(ctx, "", w32tm, "/resync", "/force")
	r.logLines("w32tm: ", syncRes.Output)
	if syncRes.Err != nil || syncRes.ExitCode != 0 {
		r.writeLog(fmt.Sprintf("w32tm /resync best-effort skipped (code=%d err=%v)", syncRes.ExitCode, syncRes.Err))
	}
	return nil
}

func (r *runnerState) taskEnableRDP(ctx context.Context) error {
	const subKey = `SYSTEM\CurrentControlSet\Control\Terminal Server`
	if err := r.deps.SetRegistryDWORD("HKLM", subKey, "fDenyTSConnections", 0); err != nil {
		return fmt.Errorf("enable RDP registry write: %w", err)
	}
	r.writeLog(`Set HKLM\` + subKey + `\fDenyTSConnections = 0`)
	if err := r.deps.EnsureRDPFirewall(ctx); err != nil {
		return fmt.Errorf("open RDP firewall rule: %w", err)
	}
	r.writeLog("Ensured Windows Firewall rule LanDeploy-RDP (TCP 3389)")
	return nil
}

func (r *runnerState) taskCleanupTemp() error {
	dirs := r.deps.TempDirs()
	seen := make(map[string]struct{}, len(dirs))
	baseAbs := filepath.Clean(r.baseDir)
	removed := 0
	skipped := 0

	for _, rawDir := range dirs {
		dir := strings.TrimSpace(rawDir)
		if dir == "" {
			continue
		}
		absDir, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		cleanDir := filepath.Clean(absDir)
		key := strings.ToLower(cleanDir)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		// Never sweep our own staging directory or a drive/filesystem root.
		if strings.EqualFold(cleanDir, baseAbs) || cleanDir == filepath.Dir(cleanDir) {
			continue
		}
		entries, err := os.ReadDir(cleanDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			target := filepath.Join(cleanDir, entry.Name())
			if strings.EqualFold(filepath.Clean(target), baseAbs) {
				continue
			}
			if err := os.RemoveAll(target); err != nil {
				skipped++
			} else {
				removed++
			}
		}
	}
	r.writeLog(fmt.Sprintf("Temp cleanup finished: removed=%d skipped=%d", removed, skipped))
	return nil
}

const explorerAdvancedSubKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`

func (r *runnerState) taskExplorerShowFileExt() error {
	if err := r.deps.SetRegistryDWORD("HKCU", explorerAdvancedSubKey, "HideFileExt", 0); err != nil {
		return fmt.Errorf("show file extensions registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + explorerAdvancedSubKey + `\HideFileExt = 0`)
	return nil
}

func (r *runnerState) taskExplorerDisableGroupByDate(ctx context.Context) error {
	const downloadsTopViewKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\FolderTypes\{885a186e-a440-4ada-812b-db871b942259}\TopViews\{00000000-0000-0000-0000-000000000000}`
	strVals := []struct{ name, val string }{
		{"Name", "NoName"},
		{"PrimaryProperty", "System.ItemNameDisplay"},
		{"SortByList", "prop:-System.DateModified"},
		{"GroupBy", ""},
	}
	for _, kv := range strVals {
		if err := r.deps.SetRegistryString("HKCU", downloadsTopViewKey, kv.name, kv.val); err != nil {
			return fmt.Errorf("disable Downloads group-by-date (%s): %w", kv.name, err)
		}
	}
	dwordVals := []struct {
		name string
		val  uint32
	}{
		{"LogicalViewMode", 1},
		{"GroupAscending", 0},
	}
	for _, kv := range dwordVals {
		if err := r.deps.SetRegistryDWORD("HKCU", downloadsTopViewKey, kv.name, kv.val); err != nil {
			return fmt.Errorf("disable Downloads group-by-date (%s): %w", kv.name, err)
		}
	}

	// Best-effort reset of cached per-folder view bags so the Downloads FolderType template takes effect immediately.
	regExe := filepath.Join(r.deps.SystemRoot, "System32", "reg.exe")
	for _, bagKey := range []string{
		`HKCU\Software\Classes\Local Settings\Software\Microsoft\Windows\Shell\Bags`,
		`HKCU\Software\Classes\Local Settings\Software\Microsoft\Windows\Shell\BagMRU`,
	} {
		res := r.deps.RunCommand(ctx, "", regExe, "delete", bagKey, "/f")
		if res.Err != nil {
			r.writeLog(fmt.Sprintf("reg delete %s launch error (continuing): %v", bagKey, res.Err))
		}
	}
	r.writeLog("Disabled Group by Date in Downloads folder and cleared cached Explorer folder views")
	return nil
}

func (r *runnerState) taskExplorerShowHiddenFiles() error {
	if err := r.deps.SetRegistryDWORD("HKCU", explorerAdvancedSubKey, "Hidden", 1); err != nil {
		return fmt.Errorf("show hidden files registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + explorerAdvancedSubKey + `\Hidden = 1`)
	return nil
}

func (r *runnerState) taskExplorerOpenThisPC() error {
	if err := r.deps.SetRegistryDWORD("HKCU", explorerAdvancedSubKey, "LaunchTo", 1); err != nil {
		return fmt.Errorf("open File Explorer to This PC registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + explorerAdvancedSubKey + `\LaunchTo = 1`)
	return nil
}

func (r *runnerState) taskExplorerClassicContextMenu() error {
	const subKey = `Software\Classes\CLSID\{86ca1aa0-34aa-4e8b-a509-50c905bae2a2}\InprocServer32`
	if err := r.deps.SetRegistryString("HKCU", subKey, "", ""); err != nil {
		return fmt.Errorf("classic context menu registry write: %w", err)
	}
	r.writeLog(`Enabled Windows 11 classic context menu (HKCU\` + subKey + `)`)
	return nil
}

func (r *runnerState) taskExplorerShowDesktopIcons() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\HideDesktopIcons\NewStartPanel`
	icons := []string{
		"{20D04FE0-3AEA-1069-A2D8-08002B30309D}", // This PC
		"{F02C1A0D-BE21-4350-88B0-7367FC96EF3C}", // Network
		"{5399E694-6CE5-4D6C-8FCE-1D8870FDCBA0}", // Control Panel
		"{59031a47-3f72-44a7-89c5-5595fe6b30ee}", // User Files
	}
	for _, clsid := range icons {
		if err := r.deps.SetRegistryDWORD("HKCU", subKey, clsid, 0); err != nil {
			return fmt.Errorf("show desktop icon %s registry write: %w", clsid, err)
		}
	}
	r.writeLog("Enabled Desktop icons (This PC, Network, Control Panel, User Files)")
	return nil
}

func (r *runnerState) taskExplorerCompactView() error {
	if err := r.deps.SetRegistryDWORD("HKCU", explorerAdvancedSubKey, "UseCompactMode", 1); err != nil {
		return fmt.Errorf("compact view registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + explorerAdvancedSubKey + `\UseCompactMode = 1`)
	return nil
}

func (r *runnerState) taskDisableStickyKeys() error {
	const subKey = `Control Panel\Accessibility\StickyKeys`
	if err := r.deps.SetRegistryString("HKCU", subKey, "Flags", "506"); err != nil {
		return fmt.Errorf("disable sticky keys registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\Flags = "506"`)
	return nil
}

func defaultTempDirs(sysRoot string) []string {
	var dirs []string
	if strings.TrimSpace(sysRoot) != "" {
		dirs = append(dirs, filepath.Join(sysRoot, "Temp"))
	}
	if tmp := strings.TrimSpace(os.TempDir()); tmp != "" {
		dirs = append(dirs, tmp)
	}
	return dirs
}

func (r *runnerState) taskPowerHighPerformance(ctx context.Context) error {
	const highPerfGUID = "8c5e7fda-e8bf-4a96-9a85-a6e23a8c635c"
	powercfg := filepath.Join(r.deps.SystemRoot, "System32", "powercfg.exe")
	res := r.deps.RunCommand(ctx, "", powercfg, "/setactive", highPerfGUID)
	r.logLines("powercfg: ", res.Output)
	if res.Err != nil {
		return fmt.Errorf("launch powercfg /setactive: %w", res.Err)
	}
	if res.ExitCode != 0 {
		// On Modern Standby systems where High Performance isn't instantiated yet, duplicate it once then activate.
		_ = r.deps.RunCommand(ctx, "", powercfg, "/duplicatescheme", highPerfGUID)
		res2 := r.deps.RunCommand(ctx, "", powercfg, "/setactive", highPerfGUID)
		r.logLines("powercfg(retry): ", res2.Output)
		if res2.Err != nil {
			return fmt.Errorf("retry powercfg /setactive: %w", res2.Err)
		}
		if res2.ExitCode != 0 {
			r.writeLog(fmt.Sprintf("powercfg High Performance unavailable on this hardware (code=%d, continuing)", res2.ExitCode))
			return nil
		}
	}
	r.writeLog("Activated Windows High Performance power plan")
	return nil
}

func (r *runnerState) taskEnableLongPaths() error {
	const subKey = `SYSTEM\CurrentControlSet\Control\FileSystem`
	if err := r.deps.SetRegistryDWORD("HKLM", subKey, "LongPathsEnabled", 1); err != nil {
		return fmt.Errorf("enable long paths registry write: %w", err)
	}
	r.writeLog(`Set HKLM\` + subKey + `\LongPathsEnabled = 1`)
	return nil
}

func (r *runnerState) taskEnableNumLockStartup() error {
	const subKey = `Control Panel\Keyboard`
	if err := r.deps.SetRegistryString("HKCU", subKey, "InitialKeyboardIndicators", "2"); err != nil {
		return fmt.Errorf("enable NumLock startup registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\InitialKeyboardIndicators = "2"`)
	return nil
}

func (r *runnerState) taskDisableAutoPlay() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Policies\Explorer`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "NoDriveTypeAutoRun", 0xFF); err != nil {
		return fmt.Errorf("disable AutoPlay registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\NoDriveTypeAutoRun = 0xFF`)
	return nil
}

func (r *runnerState) taskExplorerDisableRecentFiles() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer`
	for _, name := range []string{"ShowRecent", "ShowFrequent"} {
		if err := r.deps.SetRegistryDWORD("HKCU", subKey, name, 0); err != nil {
			return fmt.Errorf("disable recent files (%s) registry write: %w", name, err)
		}
	}
	r.writeLog(`Disabled Explorer Quick Access recent/frequent files (ShowRecent=0, ShowFrequent=0)`)
	return nil
}

func (r *runnerState) taskTaskbarAlignLeft() error {
	if err := r.deps.SetRegistryDWORD("HKCU", explorerAdvancedSubKey, "TaskbarAl", 0); err != nil {
		return fmt.Errorf("align taskbar left registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + explorerAdvancedSubKey + `\TaskbarAl = 0`)
	return nil
}

func isRegistryAccessDenied(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "access is denied") || strings.Contains(low, "permission denied")
}

func (r *runnerState) taskTaskbarCleanClutter() error {
	if err := r.deps.SetRegistryDWORD("HKCU", `Software\Microsoft\Windows\CurrentVersion\Search`, "SearchboxTaskbarMode", 0); err != nil {
		return fmt.Errorf("hide taskbar search box registry write: %w", err)
	}
	if err := r.deps.SetRegistryDWORD("HKCU", explorerAdvancedSubKey, "ShowTaskViewButton", 0); err != nil {
		return fmt.Errorf("clean taskbar (ShowTaskViewButton) registry write: %w", err)
	}
	// Disable Widgets via Group Policy (HKLM) so Windows 11 UCPD.sys cannot block it.
	if err := r.deps.SetRegistryDWORD("HKLM", `SOFTWARE\Policies\Microsoft\Dsh`, "AllowNewsAndInterests", 0); err != nil {
		return fmt.Errorf("disable widgets policy registry write: %w", err)
	}
	// TaskbarDa (Widgets) and TaskbarMn (Chat) under HKCU are protected by Windows 11's UCPD.sys
	// kernel driver on 22H2+/23H2+/24H2+, which returns ERROR_ACCESS_DENIED even for SYSTEM.
	// Treat Access Denied on these two values as non-fatal since HKLM Dsh policy already disables Widgets.
	for _, name := range []string{"TaskbarDa", "TaskbarMn"} {
		if err := r.deps.SetRegistryDWORD("HKCU", explorerAdvancedSubKey, name, 0); err != nil {
			if isRegistryAccessDenied(err) {
				r.writeLog(fmt.Sprintf("Skipped HKCU\\%s\\%s (protected by Windows UCPD; Widgets disabled via HKLM Dsh policy)", explorerAdvancedSubKey, name))
				continue
			}
			return fmt.Errorf("clean taskbar (%s) registry write: %w", name, err)
		}
	}
	r.writeLog("Cleaned taskbar clutter (hidden Search box, Task View, Widgets, Chat)")
	return nil
}

func (r *runnerState) taskTaskbarEndTask() error {
	const subKey = explorerAdvancedSubKey + `\TaskbarDeveloperSettings`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "TaskbarEndTask", 1); err != nil {
		return fmt.Errorf("enable taskbar End Task registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\TaskbarEndTask = 1`)
	return nil
}

func (r *runnerState) taskTaskbarShowSeconds() error {
	if err := r.deps.SetRegistryDWORD("HKCU", explorerAdvancedSubKey, "ShowSecondsInSystemClock", 1); err != nil {
		return fmt.Errorf("show seconds in taskbar clock registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + explorerAdvancedSubKey + `\ShowSecondsInSystemClock = 1`)
	return nil
}

func (r *runnerState) taskEnableDarkMode() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`
	for _, name := range []string{"AppsUseLightTheme", "SystemUsesLightTheme"} {
		if err := r.deps.SetRegistryDWORD("HKCU", subKey, name, 0); err != nil {
			return fmt.Errorf("enable dark mode (%s) registry write: %w", name, err)
		}
	}
	r.writeLog("Enabled Windows Dark Mode (AppsUseLightTheme=0, SystemUsesLightTheme=0)")
	return nil
}

func (r *runnerState) taskEnableClipboardHistory() error {
	const subKey = `Software\Microsoft\Clipboard`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "EnableClipboardHistory", 1); err != nil {
		return fmt.Errorf("enable clipboard history registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\EnableClipboardHistory = 1`)
	return nil
}

func (r *runnerState) taskDisableMouseAcceleration() error {
	const subKey = `Control Panel\Mouse`
	for _, name := range []string{"MouseSpeed", "MouseThreshold1", "MouseThreshold2"} {
		if err := r.deps.SetRegistryString("HKCU", subKey, name, "0"); err != nil {
			return fmt.Errorf("disable mouse acceleration (%s) registry write: %w", name, err)
		}
	}
	r.writeLog(`Disabled mouse acceleration (HKCU\Control Panel\Mouse: MouseSpeed=0, MouseThreshold1=0, MouseThreshold2=0)`)
	return nil
}

func (r *runnerState) taskDisableStartWebSearch() error {
	const subKey = `Software\Policies\Microsoft\Windows\Explorer`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "DisableSearchBoxSuggestions", 1); err != nil {
		return fmt.Errorf("disable Start Menu Bing web search registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\DisableSearchBoxSuggestions = 1`)
	return nil
}

func (r *runnerState) taskDisableWindowsTelemetry() error {
	if err := r.deps.SetRegistryDWORD("HKLM", `SOFTWARE\Policies\Microsoft\Windows\DataCollection`, "AllowTelemetry", 0); err != nil {
		return fmt.Errorf("disable telemetry AllowTelemetry registry write: %w", err)
	}
	if err := r.deps.SetRegistryDWORD("HKCU", `Software\Microsoft\Windows\CurrentVersion\AdvertisingInfo`, "Enabled", 0); err != nil {
		return fmt.Errorf("disable AdvertisingInfo registry write: %w", err)
	}
	extraPrivacy := []struct {
		root, key, name string
		val             uint32
	}{
		{"HKLM", `SOFTWARE\Policies\Microsoft\Windows\DataCollection`, "DoNotShowFeedbackNotifications", 1},
		{"HKCU", `Software\Microsoft\Personalization\Settings`, "AcceptedPrivacyPolicy", 0},
		{"HKCU", `Software\Microsoft\InputPersonalization`, "RestrictImplicitInkCollection", 1},
		{"HKCU", `Software\Microsoft\InputPersonalization`, "RestrictImplicitTextCollection", 1},
		{"HKCU", `Software\Microsoft\Windows\CurrentVersion\Privacy`, "TailoredExperiencesWithDiagnosticDataEnabled", 0},
		{"HKLM", `SOFTWARE\Policies\Microsoft\Windows\LocationAndSensors`, "DisableLocation", 1},
		{"HKLM", `SOFTWARE\Policies\Microsoft\Windows\Windows Error Reporting`, "Disabled", 1},
		{"HKLM", `SOFTWARE\Microsoft\WcmSvc\wifinetworkmanager\config`, "AutoConnectAllowedOEM", 0},
		{"HKLM", `SOFTWARE\Policies\Microsoft\Windows\System`, "EnableActivityFeed", 0},
		{"HKLM", `SOFTWARE\Policies\Microsoft\Windows\System`, "PublishUserActivities", 0},
	}
	for _, entry := range extraPrivacy {
		if err := r.deps.SetRegistryDWORD(entry.root, entry.key, entry.name, entry.val); err != nil {
			r.writeLog(fmt.Sprintf("Warning: optional privacy key %s\\%s\\%s failed: %v", entry.root, entry.key, entry.name, err))
		}
	}
	r.writeLog("Disabled Windows Telemetry, Advertising ID, Location, Typing/Inking, Error Reporting, Wi-Fi Sense, and Activity History")
	return nil
}

func (r *runnerState) taskDisableWindowsAdsTips() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\ContentDeliveryManager`
	values := []string{
		"SubscribedContent-338393Enabled",
		"SubscribedContent-353694Enabled",
		"SubscribedContent-353696Enabled",
		"SubscribedContent-338389Enabled",
		"SubscribedContent-310093Enabled",
		"SilentInstalledAppsEnabled",
		"SystemPaneSuggestionsEnabled",
	}
	for _, name := range values {
		if err := r.deps.SetRegistryDWORD("HKCU", subKey, name, 0); err != nil {
			return fmt.Errorf("disable Windows ads/tips (%s) registry write: %w", name, err)
		}
	}
	r.writeLog("Disabled Windows suggested apps, ads, and tips (ContentDeliveryManager)")
	return nil
}

func (r *runnerState) taskDisableGameDVR() error {
	if err := r.deps.SetRegistryDWORD("HKCU", `Software\Microsoft\Windows\CurrentVersion\GameDVR`, "AppCaptureEnabled", 0); err != nil {
		return fmt.Errorf("disable GameDVR AppCaptureEnabled registry write: %w", err)
	}
	if err := r.deps.SetRegistryDWORD("HKCU", `System\GameConfigStore`, "GameDVR_Enabled", 0); err != nil {
		return fmt.Errorf("disable GameDVR_Enabled registry write: %w", err)
	}
	if err := r.deps.SetRegistryDWORD("HKLM", `SOFTWARE\Policies\Microsoft\Windows\GameDVR`, "AllowGameDVR", 0); err != nil {
		return fmt.Errorf("disable AllowGameDVR policy registry write: %w", err)
	}
	r.writeLog("Disabled Xbox Game Bar and Game DVR background capture")
	return nil
}

func (r *runnerState) taskLANNetworkFix(ctx context.Context) error {
	// 1. Switch any Public network profiles to Private so Windows allows LAN discovery/SMB cleanly.
	psExe := filepath.Join(r.deps.SystemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	psCmd := "Get-NetConnectionProfile | Where-Object {$_.NetworkCategory -eq 'Public'} | Set-NetConnectionProfile -NetworkCategory Private"
	psRes := r.deps.RunCommand(ctx, "", psExe, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", psCmd)
	r.logLines("lan-fix-ps: ", psRes.Output)
	if psRes.Err != nil || psRes.ExitCode != 0 {
		r.writeLog(fmt.Sprintf("lan_network_fix: Set-NetConnectionProfile warning (code=%d, err=%v), continuing to firewall rules", psRes.ExitCode, psRes.Err))
	}

	// 2. Open Inbound Ping (ICMPv4 Echo) and SMB (TCP 445) scoped strictly to LocalSubnet.
	netshExe := filepath.Join(r.deps.SystemRoot, "System32", "netsh.exe")
	rules := []struct {
		name string
		args []string
	}{
		{
			name: "LanDeploy-LAN-ICMPv4-In",
			args: []string{"advfirewall", "firewall", "add", "rule", "name=LanDeploy-LAN-ICMPv4-In", "dir=in", "action=allow", "protocol=icmpv4:8,any", "remoteip=localsubnet", "profile=any"},
		},
		{
			name: "LanDeploy-LAN-SMB-In",
			args: []string{"advfirewall", "firewall", "add", "rule", "name=LanDeploy-LAN-SMB-In", "dir=in", "action=allow", "protocol=TCP", "localport=445", "remoteip=localsubnet", "profile=any"},
		},
	}
	for _, rule := range rules {
		// Remove existing rule of the same name first to keep operation idempotent.
		_ = r.deps.RunCommand(ctx, "", netshExe, "advfirewall", "firewall", "delete", "rule", "name="+rule.name)
		res := r.deps.RunCommand(ctx, "", netshExe, rule.args...)
		r.logLines("lan-fix-netsh: ", res.Output)
		if res.Err != nil {
			return fmt.Errorf("launch netsh for %s: %w", rule.name, res.Err)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("netsh add rule %s exited with code %d", rule.name, res.ExitCode)
		}
	}
	return nil
}

func (r *runnerState) taskExplorerIconsOnly() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "IconsOnly", 1); err != nil {
		return fmt.Errorf("explorer icons only registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\IconsOnly = 1 (Always show icons, never thumbnails)`)
	return nil
}

func (r *runnerState) taskExplorerShowTypeOverlay() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "ShowTypeOverlay", 1); err != nil {
		return fmt.Errorf("explorer show type overlay registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\ShowTypeOverlay = 1 (Display file icon on thumbnails)`)
	return nil
}

func (r *runnerState) taskExplorerFolderSizeTips() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "FolderContentsInfoTip", 1); err != nil {
		return fmt.Errorf("explorer folder size tips registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\FolderContentsInfoTip = 1 (Display file size information in folder tips)`)
	return nil
}

func (r *runnerState) taskExplorerShowFullPath() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\CabinetState`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "FullPath", 1); err != nil {
		return fmt.Errorf("explorer full path registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\FullPath = 1 (Display the full path in the title bar)`)
	return nil
}

func (r *runnerState) taskExplorerShowEmptyDrives() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "HideDrivesWithNoMedia", 0); err != nil {
		return fmt.Errorf("explorer show empty drives registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\HideDrivesWithNoMedia = 0 (Show empty drives)`)
	return nil
}

func (r *runnerState) taskExplorerShowMergeConflicts() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "HideMergeConflicts", 0); err != nil {
		return fmt.Errorf("explorer show merge conflicts registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\HideMergeConflicts = 0 (Show folder merge conflicts)`)
	return nil
}

func (r *runnerState) taskExplorerDisableSyncNotifications() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "ShowSyncProviderNotifications", 0); err != nil {
		return fmt.Errorf("explorer disable sync notifications registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\ShowSyncProviderNotifications = 0`)
	return nil
}

func (r *runnerState) taskExplorerDisableSharingWizard() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "SharingWizardOn", 0); err != nil {
		return fmt.Errorf("explorer disable sharing wizard registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\SharingWizardOn = 0`)
	return nil
}

func (r *runnerState) taskExplorerSeparateProcess() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "SeparateProcess", 1); err != nil {
		return fmt.Errorf("explorer separate process registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\SeparateProcess = 1`)
	return nil
}

func (r *runnerState) taskExplorerNavExpandCurrent() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "NavPaneExpandToCurrentFolder", 1); err != nil {
		return fmt.Errorf("explorer nav expand current folder registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\NavPaneExpandToCurrentFolder = 1`)
	return nil
}

func (r *runnerState) taskExplorerNavShowAllFolders() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "NavPaneShowAllFolders", 1); err != nil {
		return fmt.Errorf("explorer nav show all folders registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\NavPaneShowAllFolders = 1`)
	return nil
}

func (r *runnerState) taskExplorerShowProtectedOSFiles() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "ShowSuperHidden", 1); err != nil {
		return fmt.Errorf("explorer show protected OS files registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\ShowSuperHidden = 1`)
	return nil
}


func (r *runnerState) taskExplorerRestorePreviousFolders() error {
	const subKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if err := r.deps.SetRegistryDWORD("HKCU", subKey, "PersistBrowsers", 1); err != nil {
		return fmt.Errorf("explorer restore previous folders registry write: %w", err)
	}
	r.writeLog(`Set HKCU\` + subKey + `\PersistBrowsers = 1`)
	return nil
}
