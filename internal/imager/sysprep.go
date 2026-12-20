package imager

import (
	"context"
	"fmt"
	"strings"
)

// SysprepInspector abstracts read-only Windows host checks for Sysprep pre-flight validation.
type SysprepInspector interface {
	FileExists(path string) bool
	ReadRegDWORD(root, subKey, name string) (uint32, bool)
	ReadRegString(root, subKey, name string) (string, bool)
	RegKeyExists(root, subKey string) bool
	RunCommand(ctx context.Context, name string, args ...string) (string, error)
}

// SysprepPreflightReport summarizes all safety checks performed before invoking sysprep.exe.
type SysprepPreflightReport struct {
	OK                  bool
	Blockers            []string
	Warnings            []string
	SysprepExePath      string
	SysprepExeFound     bool
	ImageState          string
	GeneralizationState uint32
	BitLockerActive     bool
	PendingReboot       bool
	IsModdedBuild       bool
	ModdedIndicator     string
}

var moddedBuildMarkers = []string{
	"x-lite",
	"windows x-lite",
	"optimum 10",
	"optimum 11",
	"tiny10",
	"tiny11",
	"ghost spectre",
	"revios",
	"atlasos",
	"nexus liteos",
}

// CheckSysprepPreflight inspects the running Windows host and returns a fail-fast safety report.
// It never mutates the system.
func CheckSysprepPreflight(ctx context.Context, insp SysprepInspector, systemRoot string) SysprepPreflightReport {
	if strings.TrimSpace(systemRoot) == "" {
		systemRoot = `C:\Windows`
	}
	sysprepExe := joinWinPath(systemRoot, "System32", "Sysprep", "sysprep.exe")
	rep := SysprepPreflightReport{
		SysprepExePath: sysprepExe,
	}

	// 1. Verify sysprep.exe exists.
	if insp.FileExists(sysprepExe) {
		rep.SysprepExeFound = true
	} else {
		rep.Blockers = append(rep.Blockers, fmt.Sprintf("sysprep.exe not found at %s", sysprepExe))
	}

	// 2. Check Windows Setup ImageState and GeneralizationState.
	if state, ok := insp.ReadRegString("HKLM", `SOFTWARE\Microsoft\Windows\CurrentVersion\Setup\State`, "ImageState"); ok {
		rep.ImageState = strings.TrimSpace(state)
		if strings.EqualFold(rep.ImageState, "IMAGE_STATE_UNDEPLOYABLE") {
			rep.Blockers = append(rep.Blockers, "Windows Setup ImageState is IMAGE_STATE_UNDEPLOYABLE (a prior Sysprep failed)")
		}
	}
	if genState, ok := insp.ReadRegDWORD("HKLM", `SYSTEM\Setup\Status\SysprepStatus`, "GeneralizationState"); ok {
		rep.GeneralizationState = genState
		if genState != 7 && genState != 0 {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("Sysprep GeneralizationState is %d (expected 7 for ready state)", genState))
		}
	}

	// 3. Check Pending Reboot (CBS / Windows Update).
	if insp.RegKeyExists("HKLM", `SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`) ||
		insp.RegKeyExists("HKLM", `SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired`) {
		rep.PendingReboot = true
		rep.Blockers = append(rep.Blockers, "Pending Windows Update / Component Based Servicing reboot detected; reboot first before Sysprep")
	}

	// 4. Detect modded / stripped Windows builds (X-Lite, Tiny10/11, Ghost Spectre, etc.)
	// where Sysprep /generalize frequently fails mid-run and leaves the image undeployable.
	for _, key := range []struct{ subKey, valName string }{
		{`SOFTWARE\Microsoft\Windows NT\CurrentVersion`, "ProductName"},
		{`SOFTWARE\Microsoft\Windows NT\CurrentVersion`, "RegisteredOrganization"},
		{`SOFTWARE\Microsoft\Windows NT\CurrentVersion`, "RegisteredOwner"},
		{`SOFTWARE\Microsoft\Windows\CurrentVersion\OEMInformation`, "Model"},
		{`SOFTWARE\Microsoft\Windows\CurrentVersion\OEMInformation`, "Manufacturer"},
	} {
		if val, ok := insp.ReadRegString("HKLM", key.subKey, key.valName); ok {
			lower := strings.ToLower(val)
			for _, marker := range moddedBuildMarkers {
				if strings.Contains(lower, marker) {
					rep.IsModdedBuild = true
					rep.ModdedIndicator = fmt.Sprintf("%s=%q", key.valName, strings.TrimSpace(val))
					break
				}
			}
		}
		if rep.IsModdedBuild {
			break
		}
	}
	if rep.IsModdedBuild {
		rep.Blockers = append(rep.Blockers, fmt.Sprintf(
			"Modded/lite Windows build detected (%s); Sysprep /generalize frequently fails on stripped ISOs",
			rep.ModdedIndicator,
		))
	}

	// 5. Check BitLocker on system drive.
	sysDrive := extractDrivePrefix(systemRoot)
	if sysDrive != "" {
		if out, err := insp.RunCommand(ctx, "manage-bde.exe", "-status", sysDrive); err == nil {
			if isBitLockerActiveOutput(out) {
				rep.BitLockerActive = true
				rep.Blockers = append(rep.Blockers, fmt.Sprintf("BitLocker encryption/protection is active on %s; decrypt before Sysprep/capture", sysDrive))
			}
		}
	}

	rep.OK = len(rep.Blockers) == 0
	return rep
}

func extractDrivePrefix(path string) string {
	p := strings.TrimSpace(path)
	if len(p) >= 2 && p[1] == ':' {
		return strings.ToUpper(p[:2])
	}
	return ""
}

func isBitLockerActiveOutput(out string) bool {
	lower := strings.ToLower(out)
	if strings.Contains(lower, "protection on") {
		return true
	}
	if strings.Contains(lower, "encryption in progress") || strings.Contains(lower, "used space only encrypted") || strings.Contains(lower, "fully encrypted") {
		return true
	}
	return false
}

func joinWinPath(parts ...string) string {
	var cleaned []string
	for i, part := range parts {
		p := strings.ReplaceAll(strings.TrimSpace(part), "/", `\`)
		if i > 0 {
			p = strings.TrimLeft(p, `\`)
		}
		p = strings.TrimRight(p, `\`)
		if p != "" {
			cleaned = append(cleaned, p)
		}
	}
	return strings.Join(cleaned, `\`)
}
