package imager

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// RunPrepImageCLI parses flags and runs `lan-deploy prep-image` on Windows.
func RunPrepImageCLI(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("prep-image", flag.ContinueOnError)
	if stderr != nil {
		fs.SetOutput(stderr)
	}
	sysRoot := fs.String("system-root", defaultSystemRoot(), "Windows directory (default: %SystemRoot% or C:\\Windows)")
	noSysprep := fs.Bool("no-sysprep", false, "Skip Sysprep /generalize and perform clean shutdown instead (for modded/same-hardware builds)")
	forceSysprep := fs.Bool("force-sysprep", false, "Proceed with Sysprep even if pre-flight checks detect blockers (at your own risk)")
	skipWinSxS := fs.Bool("skip-winsxs", false, "Skip DISM /StartComponentCleanup /ResetBase")
	skipDrivers := fs.Bool("skip-driver-clean", false, "Skip OEM driver cleanup via pnputil")
	keepNet := fs.Bool("keep-net", true, "Keep Network adapter (Net) OEM drivers (set -keep-net=false to remove them)")
	purgeAllOEM := fs.Bool("purge-all-oem", false, "Remove all third-party OEM drivers except hard-protected Storage/Boot classes")
	keepDrivers := fs.String("keep-drivers", "", "Comma-separated substrings of driver INF/provider names to preserve")
	noShutdown := fs.Bool("no-shutdown", false, "Do not shut down after cleanup/Sysprep")
	dryRun := fs.Bool("dry-run", false, "Preview pre-flight checks, cleanup targets, and drivers to remove without making changes")

	if err := fs.Parse(args); err != nil {
		return err
	}

	var keepList []string
	for _, part := range strings.Split(*keepDrivers, ",") {
		if p := strings.TrimSpace(part); p != "" {
			keepList = append(keepList, p)
		}
	}

	deps, err := newHostPrepDeps()
	if err != nil {
		return err
	}

	_, err = RunPrepImage(ctx, PrepOptions{
		SystemRoot:      *sysRoot,
		TempDir:         os.TempDir(),
		NoSysprep:       *noSysprep,
		ForceSysprep:    *forceSysprep,
		SkipWinSxS:      *skipWinSxS,
		SkipDriverClean: *skipDrivers,
		KeepNet:         *keepNet,
		PurgeAllOEM:     *purgeAllOEM,
		KeepDrivers:     keepList,
		NoShutdown:      *noShutdown,
		DryRun:          *dryRun,
	}, deps, stdout)
	return err
}

// RunCaptureWIMCLI parses flags and runs `lan-deploy capture-wim` on WinPE/Windows.
func RunCaptureWIMCLI(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("capture-wim", flag.ContinueOnError)
	if stderr != nil {
		fs.SetOutput(stderr)
	}
	source := fs.String("source", "", "Windows partition root to capture (auto-detected if omitted)")
	output := fs.String("output", "", "Destination .wim/.esd file path (required)")
	name := fs.String("name", "", "Image name stored in WIM metadata (defaults to detected Windows version)")
	description := fs.String("description", "", "Optional image description stored in WIM metadata")
	compression := fs.String("compress", "lzx", "Compression level: lzx (default, DISM max), xpress (fast), lzms (recovery/solid), or none")
	configFile := fs.String("config", "", "Optional custom wimscript.ini exclusion file path")
	excludes := fs.String("exclude", "", "Comma-separated extra paths to exclude (e.g. \\Users\\Public\\Temp\\*)")
	verify := fs.Bool("verify", true, "Pass /CheckIntegrity and /Verify to DISM")
	dryRun := fs.Bool("dry-run", false, "Discover source volume and print the DISM command without capturing")

	if err := fs.Parse(args); err != nil {
		return err
	}

	var extraExcludes []string
	for _, part := range strings.Split(*excludes, ",") {
		if p := strings.TrimSpace(part); p != "" {
			extraExcludes = append(extraExcludes, p)
		}
	}

	deps, err := newHostCaptureDeps()
	if err != nil {
		return err
	}

	_, err = RunCaptureWIM(ctx, CaptureOptions{
		Source:        *source,
		Output:        *output,
		Name:          *name,
		Description:   *description,
		Compression:   *compression,
		ConfigFile:    *configFile,
		ExtraExcludes: extraExcludes,
		Verify:        *verify,
		DryRun:        *dryRun,
	}, deps, stdout, stderr)
	return err
}

func defaultSystemRoot() string {
	if v := strings.TrimSpace(os.Getenv("SystemRoot")); v != "" {
		return v
	}
	return `C:\Windows`
}

// FormatVolumeList returns a human-readable summary of discovered volumes (for diagnostics).
func FormatVolumeList(vols []WindowsVolumeCandidate) string {
	if len(vols) == 0 {
		return "(no volumes discovered)"
	}
	var lines []string
	for _, v := range vols {
		lines = append(lines, fmt.Sprintf("%s [%s] fs=%s kernel=%v winpe=%v bitlocker=%v dirty=%v",
			v.RootPath, v.Label, v.FileSystem, v.HasKernel, v.IsWinPE, v.BitLockerLocked, v.HibernatedDirty))
	}
	return strings.Join(lines, "\n")
}
