package hostops

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"lan-deploy/internal/contract"
)

// RuntimeSubdirs returns the canonical relative directories inside a lan-deploy
// runtime root (-dir), matching internal/server.Scanner and scripts/package-release.sh.
func RuntimeSubdirs() []string {
	return []string{
		contract.BinDirRel,
		contract.StateDirRel,
		filepath.FromSlash(contract.BootAssetsPXEDirRel),
		filepath.FromSlash(contract.BootAssetsLinuxDirRel),
		filepath.FromSlash(contract.BootAssetsBCDDirRel),
		filepath.FromSlash(contract.ImagesDirRel),
		filepath.FromSlash(contract.CapturesDirRel),
		filepath.FromSlash(contract.UploadsDirRel),
		filepath.FromSlash(contract.PluginsDirRel),
		filepath.FromSlash(contract.WinPEDirRel),
		filepath.FromSlash(contract.PostInstallDriversDirRel),
		filepath.FromSlash(contract.PostInstallToolsDirRel),
		filepath.FromSlash(contract.PostInstallScriptsDirRel),
	}
}

// InitRuntimeDirs idempotently creates the canonical runtime directory tree under rootDir
// and returns the relative directories that were created (or verified).
func InitRuntimeDirs(rootDir string) ([]string, error) {
	root := strings.TrimSpace(rootDir)
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve runtime root %q: %w", root, err)
	}
	subdirs := RuntimeSubdirs()
	for _, rel := range subdirs {
		full := filepath.Join(absRoot, rel)
		if err := os.MkdirAll(full, 0o755); err != nil {
			return nil, fmt.Errorf("create runtime directory %s: %w", rel, err)
		}
	}
	return subdirs, nil
}

// DetectLegacyPaths returns human-readable migration hints for any pre-custom/
// runtime paths still present on disk under rootDir.
func DetectLegacyPaths(rootDir string) []string {
	type legacyRule struct {
		rel  string
		dest string
	}
	rules := []legacyRule{
		{rel: filepath.Join("plugins", "terabyte", "imagel"), dest: "custom/plugins/imagel64"},
		{rel: "postinstall", dest: "custom/postinstall/"},
		{rel: filepath.Join("bootassets", "winpe"), dest: "custom/winpe/"},
	}
	var hints []string
	for _, r := range rules {
		if _, err := os.Stat(filepath.Join(rootDir, r.rel)); err == nil {
			hints = append(hints, fmt.Sprintf("%s -> %s", filepath.ToSlash(r.rel), r.dest))
		}
	}
	return hints
}
