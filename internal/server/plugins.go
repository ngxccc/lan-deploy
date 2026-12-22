package server

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

const (
	postInstallWalkMaxFiles = 5000
	postInstallWalkMaxDepth = 12
)

// Scanner inspects the server's data directories for images, external plugins, WinPE ISOs, and post-install packs.
type Scanner struct {
	rootDir string
}

// NewScanner creates a Scanner rooted at rootDir.
func NewScanner(rootDir string) *Scanner {
	if strings.TrimSpace(rootDir) == "" {
		rootDir = "."
	}
	return &Scanner{
		rootDir: filepath.Clean(rootDir),
	}
}

// RootDir returns the cleaned root data directory.
func (s *Scanner) RootDir() string {
	return s.rootDir
}

// ConfigPath returns the default persisted configuration file path (config.json) inside rootDir.
func (s *Scanner) ConfigPath() string {
	return filepath.Join(s.rootDir, "config.json")
}

// MachinesPath returns the persistent machine identity directory path (machines.json) inside rootDir.
func (s *Scanner) MachinesPath() string {
	return filepath.Join(s.rootDir, "machines.json")
}

// ImagesDir returns the directory containing deployable images.
func (s *Scanner) ImagesDir() string {
	return filepath.Join(s.rootDir, "images")
}

// CapturesDir returns the writable staging directory for PXE-captured WIM files.
func (s *Scanner) CapturesDir() string {
	return filepath.Join(s.rootDir, "captures")
}

// UploadsDir returns the writable directory for files uploaded from clients and Windows agents.
func (s *Scanner) UploadsDir() string {
	return filepath.Join(s.rootDir, "uploads")
}

// CustomDir returns the unified root directory for optional user-supplied assets
// (WinPE ISOs, external plugins, and Windows post-install packs/scripts).
func (s *Scanner) CustomDir() string {
	return filepath.Join(s.rootDir, "custom")
}

// PluginsDir returns the directory containing optional external engine plugins (custom/plugins).
func (s *Scanner) PluginsDir() string {
	return filepath.Join(s.rootDir, "custom", "plugins")
}

// BootAssetsDir returns the directory containing system-managed PXE boot assets.
func (s *Scanner) BootAssetsDir() string {
	return filepath.Join(s.rootDir, "bootassets")
}

// WinPEDir returns the directory containing optional WinPE rescue ISOs (custom/winpe).
func (s *Scanner) WinPEDir() string {
	return filepath.Join(s.rootDir, "custom", "winpe")
}

// BCDDir returns the directory containing prebuilt BCD templates.
func (s *Scanner) BCDDir() string {
	return filepath.Join(s.rootDir, "bootassets", "bcd")
}

// PostInstallDir returns the root directory containing Windows post-install packs and scripts (custom/postinstall).
func (s *Scanner) PostInstallDir() string {
	return filepath.Join(s.rootDir, "custom", "postinstall")
}

// PostInstallDriversDir returns the directory containing Windows driver packs (folders or .zip).
func (s *Scanner) PostInstallDriversDir() string {
	return filepath.Join(s.rootDir, "custom", "postinstall", "drivers")
}

// PostInstallToolsDir returns the directory containing BYOB Windows driver tools (e.g. SDIO).
func (s *Scanner) PostInstallToolsDir() string {
	return filepath.Join(s.rootDir, "custom", "postinstall", "tools")
}

// PostInstallScriptsDir returns the directory containing ordered Windows post-install scripts.
func (s *Scanner) PostInstallScriptsDir() string {
	return filepath.Join(s.rootDir, "custom", "postinstall", "scripts")
}

// ScanPlugins checks availability of external plugin binaries and built-in Linux engines.
func (s *Scanner) ScanPlugins() []contract.PluginStatus {
	imagelRel := filepath.FromSlash(contract.TeraBytePluginRelPath)
	imagelAbs := filepath.Join(s.rootDir, imagelRel)

	terabyteAvailable := false
	terabyteNotes := "Thiếu binary imagel — bấm \"Tải tự động\" hoặc chép file imagel (TeraByte Image for Linux) vào custom/plugins/imagel để bung file .TBI."
	if info, err := os.Stat(imagelAbs); err == nil && !info.IsDir() && info.Size() > 0 {
		terabyteAvailable = true
		terabyteNotes = "Đã sẵn sàng bung file ảnh .TBI."
	}

	return []contract.PluginStatus{
		{
			Engine:      contract.EngineTeraByte,
			DisplayName: "TeraByte Image for Linux (imagel)",
			Available:   terabyteAvailable,
			BinaryPath:  filepath.ToSlash(imagelRel),
			Notes:       terabyteNotes,
		},
		{
			Engine:      contract.EnginePartclone,
			DisplayName: "Partclone (Built-in Linux)",
			Available:   true,
			Notes:       "Tích hợp sẵn trong môi trường Linux PXE — hỗ trợ .img.zst, .zst, .partclone (stream trực tiếp không cần tải nháp).",
		},
		{
			Engine:      contract.EngineWimlib,
			DisplayName: "wimlib-imagex (Built-in Linux)",
			Available:   true,
			Notes:       "Tích hợp sẵn trong môi trường Linux PXE — hỗ trợ file .wim và .esd.",
		},
	}
}

// ScanImages lists supported deployable image files inside images/.
func (s *Scanner) ScanImages() []contract.ImageFile {
	return s.ScanImagesWithPlugins(s.ScanPlugins())
}

// ScanImagesWithPlugins lists supported deployable image files using an already-scanned plugin table.
func (s *Scanner) ScanImagesWithPlugins(plugins []contract.PluginStatus) []contract.ImageFile {
	readyByEngine := make(map[contract.EngineType]bool, len(plugins))
	for _, p := range plugins {
		readyByEngine[p.Engine] = p.Available
	}

	entries, err := os.ReadDir(s.ImagesDir())
	if err != nil {
		return []contract.ImageFile{}
	}

	images := make([]contract.ImageFile, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}

		engine, ok := classifyImageFile(name)
		if !ok {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			continue
		}

		images = append(images, contract.ImageFile{
			Name:        name,
			SizeBytes:   info.Size(),
			Engine:      engine,
			EngineReady: readyByEngine[engine],
			ModTime:     info.ModTime(),
		})
	}

	sort.Slice(images, func(i, j int) bool {
		return strings.ToLower(images[i].Name) < strings.ToLower(images[j].Name)
	})
	return images
}

// FindImage looks up an image in images/ by filename (exact match first, then case-insensitive).
func (s *Scanner) FindImage(name string) (contract.ImageFile, bool) {
	if s == nil || strings.TrimSpace(name) == "" {
		return contract.ImageFile{}, false
	}
	// Fast-path: direct os.Stat for an exact, clean filename before falling back to a full directory scan.
	// Skip direct os.Stat on Windows where NTFS is case-insensitive and Stat does not return canonical casing.
	if runtime.GOOS != "windows" && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "/\\") && name != ".." {
		if engine, ok := classifyImageFile(name); ok {
			if info, err := os.Stat(filepath.Join(s.ImagesDir(), name)); err == nil && !info.IsDir() {
				engineReady := true
				if engine == contract.EngineTeraByte {
					imagelAbs := filepath.Join(s.rootDir, filepath.FromSlash(contract.TeraBytePluginRelPath))
					pInfo, pErr := os.Stat(imagelAbs)
					engineReady = pErr == nil && !pInfo.IsDir() && pInfo.Size() > 0
				}
				return contract.ImageFile{
					Name:        name,
					SizeBytes:   info.Size(),
					Engine:      engine,
					EngineReady: engineReady,
					ModTime:     info.ModTime(),
				}, true
			}
		}
	}
	images := s.ScanImages()
	for _, img := range images {
		if img.Name == name {
			return img, true
		}
	}
	lower := strings.ToLower(name)
	for _, img := range images {
		if strings.ToLower(img.Name) == lower {
			return img, true
		}
	}
	return contract.ImageFile{}, false
}

// ScanWinPEISOs lists .iso files inside custom/winpe/.
func (s *Scanner) ScanWinPEISOs() []string {
	entries, err := os.ReadDir(s.WinPEDir())
	if err != nil {
		return []string{}
	}

	isos := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if strings.HasSuffix(strings.ToLower(name), ".iso") {
			isos = append(isos, name)
		}
	}

	sort.Strings(isos)
	return isos
}

// ScanPostInstall performs a shallow os.ReadDir scan of custom/postinstall/{drivers,tools,scripts}.
// It never walks subdirectories so Snapshot() stays O(top-level entries).
func (s *Scanner) ScanPostInstall() contract.PostInstallCatalog {
	return contract.PostInstallCatalog{
		Drivers:       scanPostInstallPackDir(s.PostInstallDriversDir(), "drivers"),
		Tools:         scanPostInstallPackDir(s.PostInstallToolsDir(), "tools"),
		Scripts:       scanPostInstallScriptDir(s.PostInstallScriptsDir()),
		BuiltinTasks:  contract.BuiltinPostInstallTasks(),
		WingetPresets: contract.BuiltinWingetPresets(),
	}
}

func scanPostInstallPackDir(dir, kind string) []contract.PostInstallItem {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []contract.PostInstallItem{}
	}
	items := make([]contract.PostInstallItem, 0, len(entries))
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.EqualFold(name, "README.md") {
			continue
		}
		if err := deploy.ValidateSafeAssetName(name); err != nil {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		lower := strings.ToLower(name)
		isZip := !entry.IsDir() && strings.HasSuffix(lower, ".zip")
		if !entry.IsDir() && !isZip {
			continue
		}
		var size int64
		if isZip {
			size = info.Size()
		}
		notes := "Thư mục gói tệp"
		if kind == "drivers" {
			if isZip {
				notes = "Gói nén .zip (dùng được cho cả NIC offline và full driver)"
			} else {
				notes = "Thư mục driver (.inf/.sys) tải qua HTTP khi vào Windows"
			}
		} else if kind == "tools" {
			if strings.Contains(lower, "sdio") {
				notes = "Snappy Driver Installer Origin (tự động cài driver)"
			} else if isZip {
				notes = "Gói nén công cụ (.zip)"
			} else {
				notes = "Thư mục công cụ post-install"
			}
		}
		items = append(items, contract.PostInstallItem{
			Name:      name,
			Kind:      kind,
			IsArchive: isZip,
			SizeBytes: size,
			Available: true,
			Notes:     notes,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	return items
}

func scanPostInstallScriptDir(dir string) []contract.PostInstallItem {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []contract.PostInstallItem{}
	}
	items := make([]contract.PostInstallItem, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.EqualFold(name, "README.md") {
			continue
		}
		if err := deploy.ValidateSafeAssetName(name); err != nil {
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		if !contract.IsSupportedPostInstallScriptExt(ext) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		notes := "Script chạy tuần tự trên Windows (" + ext + ")"
		if ext == ".msi" {
			notes = "Bộ cài phần mềm MSI (tự cài im lặng msiexec /qn /norestart)"
		}
		items = append(items, contract.PostInstallItem{
			Name:      name,
			Kind:      "scripts",
			IsArchive: false,
			SizeBytes: info.Size(),
			Available: true,
			Notes:     notes,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	return items
}

// ListPostInstallPackFiles recursively enumerates regular files inside a folder pack under
// custom/postinstall/drivers/<name> or custom/postinstall/tools/<name> with symlink containment and walk bounds.
func (s *Scanner) ListPostInstallPackFiles(kind, name string) ([]string, error) {
	return s.listPostInstallPackFilesWithLimits(kind, name, postInstallWalkMaxFiles, postInstallWalkMaxDepth)
}

func (s *Scanner) listPostInstallPackFilesWithLimits(kind, name string, maxFiles, maxDepth int) ([]string, error) {
	var baseDir string
	var resolvedPack string
	var info os.FileInfo
	var err error
	switch kind {
	case "drivers":
		baseDir = s.PostInstallDriversDir()
	case "tools":
		baseDir = s.PostInstallToolsDir()
	case contract.Office365Subdir:
		baseDir = s.PostInstallDir()
		name = contract.Office365Subdir
	default:
		return nil, fmt.Errorf("loại gói không hợp lệ: %q (chỉ hỗ trợ drivers, tools hoặc office365)", kind)
	}
	if err := deploy.ValidateSafeAssetName(name); err != nil {
		return nil, fmt.Errorf("%w: %w", errPathForbidden, err)
	}

	resolvedPack, info, err = resolveSafePath(baseDir, name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("gói %q không phải là thư mục", name)
	}

	files := make([]string, 0)
	var walk func(currDir, relPrefix string, depth int) error
	walk = func(currDir, relPrefix string, depth int) error {
		if depth > maxDepth {
			return fmt.Errorf("thư mục vượt quá độ sâu tối đa (%d)", maxDepth)
		}
		entries, err := os.ReadDir(currDir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			ename := entry.Name()
			if strings.HasPrefix(ename, ".") || strings.Contains(ename, "..") || strings.ContainsAny(ename, "\\\x00") {
				continue
			}
			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			rel := ename
			if relPrefix != "" {
				rel = relPrefix + "/" + ename
			}
			full := filepath.Join(currDir, ename)
			if entry.IsDir() {
				if err := walk(full, rel, depth+1); err != nil {
					return err
				}
				continue
			}
			if !entry.Type().IsRegular() {
				continue
			}
			if len(files) >= maxFiles {
				return fmt.Errorf("số lượng tập tin vượt quá giới hạn (%d)", maxFiles)
			}
			files = append(files, rel)
		}
		return nil
	}

	if err := walk(resolvedPack, "", 0); err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func classifyImageFile(name string) (engine contract.EngineType, ok bool) {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tbi"):
		return contract.EngineTeraByte, true
	case strings.HasSuffix(lower, ".wim"), strings.HasSuffix(lower, ".esd"):
		return contract.EngineWimlib, true
	case strings.HasSuffix(lower, ".img.zst"),
		strings.HasSuffix(lower, ".zst"),
		strings.HasSuffix(lower, ".partclone"):
		return contract.EnginePartclone, true
	default:
		return "", false
	}
}
