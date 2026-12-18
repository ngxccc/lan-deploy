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
	case contract.BuiltinTaskDisableFastStartup:
		return r.taskDisableFastStartup()
	case contract.BuiltinTaskTimezoneVNNTP:
		return r.taskTimezoneVNNTP(ctx)
	case contract.BuiltinTaskEnableRDP:
		return r.taskEnableRDP(ctx)
	case contract.BuiltinTaskCleanupTemp:
		return r.taskCleanupTemp()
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
	case contract.BuiltinTaskDisableStickyKeys:
		return r.taskDisableStickyKeys()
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

	// Time resync is best-effort because school labs are frequently offline/air-gapped.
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
