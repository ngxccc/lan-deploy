package imager

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
)

// PrepOptions controls the pre-capture Windows cleanup and optional Sysprep pipeline.
type PrepOptions struct {
	SystemRoot      string
	TempDir         string
	NoSysprep       bool
	ForceSysprep    bool
	SkipWinSxS      bool
	SkipDriverClean bool
	KeepNet         bool
	PurgeAllOEM     bool
	KeepDrivers     []string
	NoShutdown      bool
	DryRun          bool
}

// PrepDeps injects host OS operations for unit testing.
type PrepDeps interface {
	SysprepInspector
	RemoveAll(path string) error
	ReadDir(path string) ([]os.DirEntry, error)
}

// PrepSummary reports what RunPrepImage inspected and performed.
type PrepSummary struct {
	Preflight      *SysprepPreflightReport
	RemovedDrivers []OEMDriver
	KeptDrivers    []OEMDriver
	CleanedPaths   []string
	RanSysprep     bool
	RanShutdown    bool
}

// RunPrepImage executes the pre-capture Windows cleanup, safe OEM driver stripping,
// strict Sysprep pre-flight validation, hibernate disable, and clean shutdown.
func RunPrepImage(ctx context.Context, opts PrepOptions, deps PrepDeps, stdout io.Writer) (PrepSummary, error) {
	if stdout == nil {
		stdout = io.Discard
	}
	if strings.TrimSpace(opts.SystemRoot) == "" {
		opts.SystemRoot = `C:\Windows`
	}
	sysDrive := extractDrivePrefix(opts.SystemRoot)
	if sysDrive == "" {
		sysDrive = "C:"
	}

	var summary PrepSummary

	// Step 1: Fail-fast Sysprep pre-flight BEFORE mutating anything on disk.
	if !opts.NoSysprep {
		rep := CheckSysprepPreflight(ctx, deps, opts.SystemRoot)
		summary.Preflight = &rep
		for _, w := range rep.Warnings {
			_, _ = fmt.Fprintf(stdout, "[prep-image] WARN: %s\n", w)
		}
		if !rep.OK {
			for _, b := range rep.Blockers {
				_, _ = fmt.Fprintf(stdout, "[prep-image] BLOCKER: %s\n", b)
			}
			if !opts.ForceSysprep {
				return summary, fmt.Errorf(
					"sysprep pre-flight failed (%d blocker(s)); re-run with --no-sysprep (recommended for modded/same-hardware builds) or --force-sysprep (at your own risk)",
					len(rep.Blockers),
				)
			}
			_, _ = fmt.Fprintf(stdout, "[prep-image] WARN: --force-sysprep enabled; continuing despite %d blocker(s)\n", len(rep.Blockers))
		} else {
			_, _ = fmt.Fprintf(stdout, "[prep-image] Sysprep pre-flight: OK\n")
		}
	} else {
		_, _ = fmt.Fprintf(stdout, "[prep-image] Sysprep skipped (--no-sysprep)\n")
	}

	// Step 2: Stop Windows Update / BITS / Delivery Optimization services so cache files unlock.
	for _, svc := range []string{"wuauserv", "bits", "dosvc"} {
		if opts.DryRun {
			_, _ = fmt.Fprintf(stdout, "[prep-image] [dry-run] net stop %s\n", svc)
			continue
		}
		_, _ = deps.RunCommand(ctx, "net.exe", "stop", svc)
	}

	// Step 3: Clean WinSxS component store.
	if !opts.SkipWinSxS {
		if opts.DryRun {
			_, _ = fmt.Fprintf(stdout, "[prep-image] [dry-run] dism.exe /Online /Cleanup-Image /StartComponentCleanup /ResetBase\n")
		} else {
			_, _ = fmt.Fprintf(stdout, "[prep-image] Cleaning WinSxS component store...\n")
			if out, err := deps.RunCommand(ctx, "dism.exe", "/Online", "/Cleanup-Image", "/StartComponentCleanup", "/ResetBase"); err != nil {
				_, _ = fmt.Fprintf(stdout, "[prep-image] WARN: WinSxS cleanup returned error: %v (%s)\n", err, strings.TrimSpace(out))
			}
		}
	}

	// Step 4: Clean junk directories, stale LanDeploy artifacts, and stale unattend.xml.
	cleanDirs := []string{
		joinWinPath(opts.SystemRoot, "Temp"),
		joinWinPath(opts.SystemRoot, "SoftwareDistribution", "Download"),
		joinWinPath(opts.SystemRoot, "Prefetch"),
		joinWinPath(opts.SystemRoot, "ServiceProfiles", "NetworkService", "AppData", "Local", "Microsoft", "Windows", "DeliveryOptimization", "Cache"),
	}
	if strings.TrimSpace(opts.TempDir) != "" {
		cleanDirs = append(cleanDirs, opts.TempDir)
	}

	for _, dir := range cleanDirs {
		if opts.DryRun {
			_, _ = fmt.Fprintf(stdout, "[prep-image] [dry-run] clean directory contents: %s\n", dir)
			summary.CleanedPaths = append(summary.CleanedPaths, dir)
			continue
		}
		entries, err := deps.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			_ = deps.RemoveAll(joinWinPath(dir, e.Name()))
		}
		summary.CleanedPaths = append(summary.CleanedPaths, dir)
	}

	removePaths := []string{
		joinWinPath(sysDrive+`\`, "ProgramData", "LanDeploy"),
		joinWinPath(opts.SystemRoot, "Panther", "unattend.xml"),
		joinWinPath(opts.SystemRoot, "Panther", "Unattend", "unattend.xml"),
	}
	for _, p := range removePaths {
		if opts.DryRun {
			_, _ = fmt.Fprintf(stdout, "[prep-image] [dry-run] remove: %s\n", p)
			summary.CleanedPaths = append(summary.CleanedPaths, p)
			continue
		}
		if deps.FileExists(p) {
			_ = deps.RemoveAll(p)
			summary.CleanedPaths = append(summary.CleanedPaths, p)
		}
	}

	// Shadow copies & Event Logs (best-effort).
	if opts.DryRun {
		_, _ = fmt.Fprintf(stdout, "[prep-image] [dry-run] vssadmin delete shadows /all /quiet & clear Windows Event Logs\n")
	} else {
		_, _ = deps.RunCommand(ctx, "vssadmin.exe", "delete", "shadows", "/all", "/quiet")
		for _, logName := range []string{"Application", "System", "Security", "Setup"} {
			_, _ = deps.RunCommand(ctx, "wevtutil.exe", "cl", logName)
		}
	}

	// Step 5: Safe OEM driver cleanup.
	if !opts.SkipDriverClean {
		rawOut, err := deps.RunCommand(ctx, "pnputil.exe", "/enum-drivers")
		if err != nil {
			return summary, fmt.Errorf("enumerate OEM drivers via pnputil: %w", err)
		}
		allDrivers := ParsePNPUtilEnumDrivers(rawOut)
		toRemove, kept := SelectDriversToRemove(allDrivers, DriverCleanOptions{
			KeepNet:      opts.KeepNet,
			PurgeAllOEM:  opts.PurgeAllOEM,
			KeepPatterns: opts.KeepDrivers,
		})
		summary.RemovedDrivers = toRemove
		summary.KeptDrivers = kept
		_, _ = fmt.Fprintf(stdout, "[prep-image] OEM drivers: %d found, %d to remove, %d kept (boot/storage protected)\n",
			len(allDrivers), len(toRemove), len(kept))

		for _, drv := range toRemove {
			if opts.DryRun {
				_, _ = fmt.Fprintf(stdout, "[prep-image] [dry-run] remove driver %s (%s / %s)\n", drv.PublishedName, drv.ClassName, drv.OriginalName)
				continue
			}
			_, _ = fmt.Fprintf(stdout, "[prep-image] Removing driver %s (%s / %s)...\n", drv.PublishedName, drv.ClassName, drv.OriginalName)
			if out, delErr := deps.RunCommand(ctx, "pnputil.exe", "/delete-driver", drv.PublishedName, "/uninstall", "/force"); delErr != nil {
				_, _ = fmt.Fprintf(stdout, "[prep-image] WARN: failed to remove %s: %v (%s)\n", drv.PublishedName, delErr, strings.TrimSpace(out))
			}
		}
	}

	// Step 6: Disable hibernation (Fast Startup) so NTFS is clean for offline capture.
	if opts.DryRun {
		_, _ = fmt.Fprintf(stdout, "[prep-image] [dry-run] powercfg.exe /h off\n")
	} else {
		_, _ = deps.RunCommand(ctx, "powercfg.exe", "/h", "off")
	}

	// Step 7: Finalize via Sysprep or clean full shutdown.
	if opts.DryRun {
		if !opts.NoSysprep {
			_, _ = fmt.Fprintf(stdout, "[prep-image] [dry-run] %s /generalize /oobe /shutdown\n",
				joinWinPath(opts.SystemRoot, "System32", "Sysprep", "sysprep.exe"))
		} else if !opts.NoShutdown {
			_, _ = fmt.Fprintf(stdout, "[prep-image] [dry-run] shutdown.exe /s /t 0\n")
		}
		return summary, nil
	}

	if !opts.NoSysprep {
		sysprepExe := joinWinPath(opts.SystemRoot, "System32", "Sysprep", "sysprep.exe")
		args := []string{"/generalize", "/oobe"}
		if opts.NoShutdown {
			args = append(args, "/quit")
		} else {
			args = append(args, "/shutdown")
			summary.RanShutdown = true
		}
		_, _ = fmt.Fprintf(stdout, "[prep-image] Running %s %s\n", sysprepExe, strings.Join(args, " "))
		if out, err := deps.RunCommand(ctx, sysprepExe, args...); err != nil {
			return summary, fmt.Errorf("sysprep failed: %w (%s)", err, strings.TrimSpace(out))
		}
		summary.RanSysprep = true
		return summary, nil
	}

	if !opts.NoShutdown {
		_, _ = fmt.Fprintf(stdout, "[prep-image] Executing clean full shutdown (shutdown.exe /s /t 0)...\n")
		if out, err := deps.RunCommand(ctx, "shutdown.exe", "/s", "/t", "0"); err != nil {
			return summary, fmt.Errorf("shutdown failed: %w (%s)", err, strings.TrimSpace(out))
		}
		summary.RanShutdown = true
	}

	return summary, nil
}
