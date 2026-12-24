package hostops

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"lan-deploy/internal/contract"
)

// DoctorCheck captures a single read-only preflight diagnostic item for `lan-deploy doctor`.
type DoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok, warn, fail
	Detail string `json:"detail"`
}

// DoctorReport is emitted by `lan-deploy doctor` (human-readable or JSON).
type DoctorReport struct {
	GOOS    string        `json:"goos"`
	GOARCH  string        `json:"goarch"`
	RootDir string        `json:"root_dir"`
	Checks  []DoctorCheck `json:"checks"`
}

// DoctorOptions configures a read-only `lan-deploy doctor` run.
type DoctorOptions struct {
	RootDir    string
	HTTPPort   int
	IncludeSMB bool
	GOOS       string
	GOARCH     string
}

// RunDoctor executes non-destructive, non-Admin-safe preflight checks for a lan-deploy workspace.
func RunDoctor(opts DoctorOptions) DoctorReport {
	goos := strings.TrimSpace(opts.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(opts.GOARCH)
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	root := strings.TrimSpace(opts.RootDir)
	if root == "" {
		root = "."
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}

	rep := DoctorReport{
		GOOS:    goos,
		GOARCH:  goarch,
		RootDir: root,
	}

	// 1. Privilege check (non-blocking).
	if isAdmin, err := IsAdministrator(); err != nil {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "privileges",
			Status: "warn",
			Detail: fmt.Sprintf("unable to determine elevation status: %v", err),
		})
	} else if isAdmin {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "privileges",
			Status: "ok",
			Detail: "running with elevated Administrator/root privileges",
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "privileges",
			Status: "warn",
			Detail: "running without Administrator/root privileges (PXE, firewall, and Auto-SMB require elevation)",
		})
	}

	// 2. Images directory check.
	imagesDir := filepath.Join(root, filepath.FromSlash(contract.ImagesDirRel))
	if fi, err := os.Stat(imagesDir); err == nil && fi.IsDir() {
		entries, _ := os.ReadDir(imagesDir)
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "images_dir",
			Status: "ok",
			Detail: fmt.Sprintf("%s (%d entries)", imagesDir, len(entries)),
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "images_dir",
			Status: "warn",
			Detail: fmt.Sprintf("%s not found", imagesDir),
		})
	}

	// 3. BCD templates check.
	uefiBCD := filepath.Join(root, "bootassets", "bcd", "bcd_uefi.template")
	legacyBCD := filepath.Join(root, "bootassets", "bcd", "bcd_legacy.template")
	_, uErr := os.Stat(uefiBCD)
	_, lErr := os.Stat(legacyBCD)
	switch {
	case uErr == nil && lErr == nil:
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "bcd_templates",
			Status: "ok",
			Detail: "bcd_uefi.template and bcd_legacy.template present",
		})
	default:
		missing := make([]string, 0, 2)
		if uErr != nil {
			missing = append(missing, "bcd_uefi.template")
		}
		if lErr != nil {
			missing = append(missing, "bcd_legacy.template")
		}
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "bcd_templates",
			Status: "warn",
			Detail: fmt.Sprintf("missing %s under bootassets/bcd/ (run `lan-deploy bcdgen` on Windows)", strings.Join(missing, ", ")),
		})
	}

	// 4. Hosted Windows Post-Install native runner check.
	rep.Checks = append(rep.Checks, checkWindowsRunnerBinary(root, goos))

	// 4b. Legacy pre-custom/ path check (only warn if stale directories exist on disk).
	if legacyHints := DetectLegacyPaths(root); len(legacyHints) > 0 {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "legacy_paths",
			Status: "warn",
			Detail: fmt.Sprintf("legacy paths detected — migrate to canonical custom/ layout: %s", strings.Join(legacyHints, "; ")),
		})
	}

	// 5. Unified firewall contract check.
	rules := StandardFirewallRules(opts.HTTPPort, opts.IncludeSMB)
	httpPort := opts.HTTPPort
	if httpPort <= 0 {
		httpPort = 8080
	}
	rep.Checks = append(rep.Checks, DoctorCheck{
		Name:   "firewall_contract",
		Status: "ok",
		Detail: fmt.Sprintf("%d canonical LanDeploy-* rules configured (HTTP=%d, SMB=%v)", len(rules), httpPort, opts.IncludeSMB),
	})

	return rep
}

func checkWindowsRunnerBinary(root, goos string) DoctorCheck {
	candidates := []string{
		filepath.Join(root, filepath.FromSlash(contract.AgentExeRel)),
		filepath.Join(root, "dist", contract.PostInstallWindowsExeName),
		filepath.Join(root, contract.PostInstallWindowsExeName),
	}
	if goos == "windows" {
		if exe, err := os.Executable(); err == nil && strings.EqualFold(filepath.Base(exe), contract.PostInstallWindowsExeName) {
			candidates = append([]string{exe}, candidates...)
		}
	}
	for _, p := range candidates {
		if hasValidPE(p) {
			return DoctorCheck{
				Name:   "windows_runner",
				Status: "ok",
				Detail: fmt.Sprintf("valid Windows PE runner ready at %s", p),
			}
		}
	}
	return DoctorCheck{
		Name:   "windows_runner",
		Status: "warn",
		Detail: "lan-deploy-agent.exe not found under bin/, dist/, or workspace root (needed for Windows Post-Install staging)",
	}
}

func hasValidPE(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() < 64 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	hdr := make([]byte, 512)
	n, err := io.ReadFull(f, hdr)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false
	}
	return contract.IsValidPEHeader(hdr[:n])
}
