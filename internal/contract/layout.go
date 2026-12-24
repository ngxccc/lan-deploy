package contract

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

const (
	// Canonical lifecycle-separated runtime directories (ADR-0002).
	BinDirRel                = "bin"
	BootAssetsDirRel         = "bootassets"
	BootAssetsPXEDirRel      = "bootassets/pxe"
	BootAssetsLinuxDirRel    = "bootassets/linux"
	BootAssetsBCDDirRel      = "bootassets/bcd"
	StateDirRel              = "state"
	DataDirRel               = "data"
	ImagesDirRel             = "data/images"
	CapturesDirRel           = "data/captures"
	UploadsDirRel            = "data/uploads"
	CustomDirRel             = "data/custom"
	PluginsDirRel            = "data/custom/plugins"
	WinPEDirRel              = "data/custom/winpe"
	PostInstallDirRel        = "data/custom/postinstall"
	PostInstallDriversDirRel = "data/custom/postinstall/drivers"
	PostInstallToolsDirRel   = "data/custom/postinstall/tools"
	PostInstallScriptsDirRel = "data/custom/postinstall/scripts"

	ConfigFileRel   = "state/config.json"
	MachinesFileRel = "state/machines.json"
	AgentExeRel     = "bin/" + PostInstallWindowsExeName

	ReleaseManifestFileName = "release-manifest.json"
)

// ReleaseManifest maps flat GitHub Release asset filenames to nested runtime target paths
// and their integrity metadata (ADR-0002).
type ReleaseManifest struct {
	Version     string                 `json:"version"`
	CommitSHA   string                 `json:"commit_sha,omitempty"`
	PublishedAt string                 `json:"published_at,omitempty"`
	Assets      []ReleaseManifestAsset `json:"assets"`
}

// ReleaseManifestAsset describes one downloadable release artifact.
type ReleaseManifestAsset struct {
	Name          string `json:"name"`
	TargetRelPath string `json:"target_rel_path"`
	SHA256        string `json:"sha256"`
	SizeBytes     int64  `json:"size_bytes"`
	Role          string `json:"role,omitempty"`
}

var bootAssetSubdirByName = map[string]string{
	"undionly.kpxe":       "pxe",
	"ipxe.efi":            "pxe",
	"shimx64.efi":         "pxe",
	"grubx64.efi":         "pxe",
	"wimboot":             "pxe",
	"vmlinuz":             "linux",
	"initramfs.cpio.zst":  "linux",
	"bcd_uefi.template":   "bcd",
	"bcd_legacy.template": "bcd",
}

// ResolveBootAssetRelPath maps a bare PXE/TFTP boot asset filename (e.g. "shimx64.efi")
// to its canonical nested path inside bootassets/ (e.g. "pxe/shimx64.efi").
// Paths that already include a subdirectory are returned cleaned as-is.
func ResolveBootAssetRelPath(rel string) string {
	norm := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/"), "/")
	if norm == "" || strings.Contains(norm, "/") {
		return norm
	}
	if sub, ok := bootAssetSubdirByName[strings.ToLower(norm)]; ok {
		return sub + "/" + norm
	}
	return norm
}

// ValidateManifestTargetPath validates that a target_rel_path declared in release-manifest.json
// stays strictly within allowed runtime locations (root server binary, bin/, or bootassets/).
func ValidateManifestTargetPath(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", errors.New("empty or null target_rel_path")
	}
	if strings.Contains(raw, "\\") {
		return "", fmt.Errorf("backslash not allowed in target_rel_path %q", raw)
	}
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("absolute target_rel_path not allowed: %q", raw)
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid segment in target_rel_path %q", raw)
		}
	}
	cleaned := path.Clean(raw)
	if cleaned == "lan-deploy" || cleaned == "lan-deploy.exe" {
		return cleaned, nil
	}
	if strings.HasPrefix(cleaned, BinDirRel+"/") || strings.HasPrefix(cleaned, BootAssetsDirRel+"/") {
		return cleaned, nil
	}
	return "", fmt.Errorf("target_rel_path %q escapes allowed roots (bin/, bootassets/, or server binary)", raw)
}
