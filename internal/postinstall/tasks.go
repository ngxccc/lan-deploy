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
