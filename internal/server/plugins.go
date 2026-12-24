package server

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

const (
	postInstallWalkMaxFiles = 5000
	postInstallWalkMaxDepth = 12
	scannerCacheTTL         = 2 * time.Second
)

type dirStamp struct {
	exists  bool
	modTime time.Time
}

func statDirStamp(path string) dirStamp {
	info, err := os.Stat(path)
	if err != nil {
		return dirStamp{}
	}
	return dirStamp{exists: true, modTime: info.ModTime()}
}

type scannerImagesCache struct {
	valid       bool
	checkedAt   time.Time
	dirStamp    dirStamp
	pluginReady map[contract.EngineType]bool
	items       []contract.ImageFile
}

type scannerPluginsCache struct {
	valid       bool
	checkedAt   time.Time
	dirStamp    dirStamp
	fileStamp   dirStamp
	file32Stamp dirStamp
	items       []contract.PluginStatus
}

type scannerWinPECache struct {
	valid     bool
	checkedAt time.Time
	dirStamp  dirStamp
	items     []string
}

type scannerPostInstallCache struct {
	valid        bool
	checkedAt    time.Time
	driversStamp dirStamp
	toolsStamp   dirStamp
	scriptsStamp dirStamp
	catalog      contract.PostInstallCatalog
}

// Scanner inspects the server's data directories for images, external plugins, WinPE ISOs, and post-install packs.
type Scanner struct {
	rootDir string

	mu               sync.Mutex
	pluginsCache     scannerPluginsCache
	imagesCache      scannerImagesCache
	winpeCache       scannerWinPECache
	postInstallCache scannerPostInstallCache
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

// Invalidate clears all cached directory scan results.
func (s *Scanner) Invalidate() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.pluginsCache = scannerPluginsCache{}
	s.imagesCache = scannerImagesCache{}
	s.winpeCache = scannerWinPECache{}
	s.postInstallCache = scannerPostInstallCache{}
	s.mu.Unlock()
}

// RootDir returns the cleaned root data directory.
func (s *Scanner) RootDir() string {
	return s.rootDir
}

// ConfigPath returns the default persisted configuration file path (state/config.json) inside rootDir.
func (s *Scanner) ConfigPath() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.ConfigFileRel))
}

// MachinesPath returns the persistent machine identity directory path (state/machines.json) inside rootDir.
func (s *Scanner) MachinesPath() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.MachinesFileRel))
}

// BinDir returns the directory containing auxiliary host binaries (bin/lan-deploy-agent.exe).
func (s *Scanner) BinDir() string {
	return filepath.Join(s.rootDir, contract.BinDirRel)
}

// ImagesDir returns the directory containing deployable images (data/images).
func (s *Scanner) ImagesDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.ImagesDirRel))
}

// CapturesDir returns the writable staging directory for PXE-captured WIM files (data/captures).
func (s *Scanner) CapturesDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.CapturesDirRel))
}

// UploadsDir returns the writable directory for files uploaded from clients and Windows agents (data/uploads).
func (s *Scanner) UploadsDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.UploadsDirRel))
}

// CustomDir returns the unified root directory for optional user-supplied assets
// (WinPE ISOs, external plugins, and Windows post-install packs/scripts).
func (s *Scanner) CustomDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.CustomDirRel))
}

// PluginsDir returns the directory containing optional external engine plugins (data/custom/plugins).
func (s *Scanner) PluginsDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.PluginsDirRel))
}

// BootAssetsDir returns the directory containing system-managed PXE boot assets (bootassets).
func (s *Scanner) BootAssetsDir() string {
	return filepath.Join(s.rootDir, contract.BootAssetsDirRel)
}

// WinPEDir returns the directory containing optional WinPE rescue ISOs (data/custom/winpe).
func (s *Scanner) WinPEDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.WinPEDirRel))
}

// BCDDir returns the directory containing prebuilt BCD templates (bootassets/bcd).
func (s *Scanner) BCDDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.BootAssetsBCDDirRel))
}

// PostInstallDir returns the root directory containing Windows post-install packs and scripts (data/custom/postinstall).
func (s *Scanner) PostInstallDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.PostInstallDirRel))
}

// PostInstallDriversDir returns the directory containing Windows driver packs (folders or .zip).
func (s *Scanner) PostInstallDriversDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.PostInstallDriversDirRel))
}

// PostInstallToolsDir returns the directory containing BYOB Windows driver tools (e.g. SDIO).
func (s *Scanner) PostInstallToolsDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.PostInstallToolsDirRel))
}

// PostInstallScriptsDir returns the directory containing ordered Windows post-install scripts.
func (s *Scanner) PostInstallScriptsDir() string {
	return filepath.Join(s.rootDir, filepath.FromSlash(contract.PostInstallScriptsDirRel))
}

// HasTeraByteBinaries reports whether the 64-bit (imagel) and/or 32-bit fallback (imagel32) binaries exist.
func (s *Scanner) HasTeraByteBinaries() (has64 bool, has32 bool) {
	if s == nil {
		return false, false
	}
	imagel64Abs := filepath.Join(s.rootDir, filepath.FromSlash(contract.TeraBytePluginRelPath))
	imagel32Abs := filepath.Join(s.rootDir, filepath.FromSlash(contract.TeraBytePlugin32RelPath))
	if info, err := os.Stat(imagel64Abs); err == nil && !info.IsDir() && info.Size() > 0 {
		has64 = true
	}
	if info, err := os.Stat(imagel32Abs); err == nil && !info.IsDir() && info.Size() > 0 {
		has32 = true
	}
	return has64, has32
}

// ResolveTeraBytePluginRoute picks the best TeraByte imagel HTTP route for a client based on CPU AVX support.
// Legacy CPUs without AVX automatically fall back to /plugins/imagel32 when available.
func (s *Scanner) ResolveTeraBytePluginRoute(cpuHasAVX *bool) string {
	has64, has32 := s.HasTeraByteBinaries()
	if cpuHasAVX != nil && !*cpuHasAVX {
		if has32 {
			return contract.TeraBytePlugin32Route
		}
		return contract.TeraBytePluginRoute
	}
	if has64 {
		return contract.TeraBytePluginRoute
	}
	if has32 {
		return contract.TeraBytePlugin32Route
	}
	return contract.TeraBytePluginRoute
}

// ScanPlugins checks availability of external plugin binaries and built-in Linux engines.
func (s *Scanner) ScanPlugins() []contract.PluginStatus {
	imagelRel := filepath.FromSlash(contract.TeraBytePluginRelPath)
	imagelAbs := filepath.Join(s.rootDir, imagelRel)
	imagel32Abs := filepath.Join(s.rootDir, filepath.FromSlash(contract.TeraBytePlugin32RelPath))
	now := time.Now()
	dStamp := statDirStamp(s.PluginsDir())
	fStamp := statDirStamp(imagelAbs)
	f32Stamp := statDirStamp(imagel32Abs)

	s.mu.Lock()
	if s.pluginsCache.valid && now.Sub(s.pluginsCache.checkedAt) < scannerCacheTTL &&
		s.pluginsCache.dirStamp == dStamp && s.pluginsCache.fileStamp == fStamp && s.pluginsCache.file32Stamp == f32Stamp {
		out := append([]contract.PluginStatus(nil), s.pluginsCache.items...)
		s.mu.Unlock()
		return out
	}
	s.mu.Unlock()

	has64, has32 := s.HasTeraByteBinaries()
	terabyteAvailable := has64 || has32
	activeBinaryPath := filepath.ToSlash(imagelRel)
	terabyteNotes := "Thiếu binary imagel — tải ifl_en_trial_x64.zip rồi bấm \"Import .zip / imagel\" (tự trích cả bản 64-bit và 32-bit cho CPU cũ) để bung file .TBI."
	switch {
	case has64 && has32:
		terabyteNotes = "Đã sẵn sàng bung file ảnh .TBI (64-bit + 32-bit tự động fallback cho CPU cũ không có AVX)."
	case has64:
		terabyteNotes = "Đã sẵn sàng bung file ảnh .TBI (64-bit — import lại ifl_en_trial_x64.zip nếu cần trích thêm bản 32-bit cho CPU cũ không có AVX)."
	case has32:
		activeBinaryPath = contract.TeraBytePlugin32RelPath
		terabyteNotes = "Đã sẵn sàng bung file ảnh .TBI (32-bit 686 — tương thích cả CPU cũ không có AVX lẫn CPU mới)."
	}

	items := []contract.PluginStatus{
		{
			Engine:      contract.EngineTeraByte,
			DisplayName: "TeraByte Image for Linux (imagel)",
			Available:   terabyteAvailable,
			BinaryPath:  activeBinaryPath,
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

	s.mu.Lock()
	s.pluginsCache = scannerPluginsCache{
		valid:       true,
		checkedAt:   now,
		dirStamp:    dStamp,
		fileStamp:   fStamp,
		file32Stamp: f32Stamp,
		items:       items,
	}
	s.mu.Unlock()
	return append([]contract.PluginStatus(nil), items...)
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

	now := time.Now()
	dStamp := statDirStamp(s.ImagesDir())

	s.mu.Lock()
	if s.imagesCache.valid && now.Sub(s.imagesCache.checkedAt) < scannerCacheTTL &&
		s.imagesCache.dirStamp == dStamp && pluginReadyEqual(s.imagesCache.pluginReady, readyByEngine) {
		out := make([]contract.ImageFile, len(s.imagesCache.items))
		copy(out, s.imagesCache.items)
		s.mu.Unlock()
		return out
	}
	s.mu.Unlock()

	entries, err := os.ReadDir(s.ImagesDir())
	if err != nil {
		images := []contract.ImageFile{}
		s.mu.Lock()
		s.imagesCache = scannerImagesCache{
			valid:       true,
			checkedAt:   now,
			dirStamp:    dStamp,
			pluginReady: readyByEngine,
			items:       images,
		}
		s.mu.Unlock()
		return images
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

	s.mu.Lock()
	s.imagesCache = scannerImagesCache{
		valid:       true,
		checkedAt:   now,
		dirStamp:    dStamp,
		pluginReady: readyByEngine,
		items:       images,
	}
	s.mu.Unlock()
	return append([]contract.ImageFile(nil), images...)
}

func pluginReadyEqual(a, b map[contract.EngineType]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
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
					has64, has32 := s.HasTeraByteBinaries()
					engineReady = has64 || has32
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
	now := time.Now()
	dStamp := statDirStamp(s.WinPEDir())

	s.mu.Lock()
	if s.winpeCache.valid && now.Sub(s.winpeCache.checkedAt) < scannerCacheTTL && s.winpeCache.dirStamp == dStamp {
		out := make([]string, len(s.winpeCache.items))
		copy(out, s.winpeCache.items)
		s.mu.Unlock()
		return out
	}
	s.mu.Unlock()

	entries, err := os.ReadDir(s.WinPEDir())
	if err != nil {
		isos := []string{}
		s.mu.Lock()
		s.winpeCache = scannerWinPECache{
			valid:     true,
			checkedAt: now,
			dirStamp:  dStamp,
			items:     isos,
		}
		s.mu.Unlock()
		return isos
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
	s.mu.Lock()
	s.winpeCache = scannerWinPECache{
		valid:     true,
		checkedAt: now,
		dirStamp:  dStamp,
		items:     isos,
	}
	s.mu.Unlock()
	return append([]string(nil), isos...)
}

// ScanPostInstall performs a shallow os.ReadDir scan of custom/postinstall/{drivers,tools,scripts}.
// It never walks subdirectories so Snapshot() stays O(top-level entries).
func (s *Scanner) ScanPostInstall() contract.PostInstallCatalog {
	now := time.Now()
	dStamp := statDirStamp(s.PostInstallDriversDir())
	tStamp := statDirStamp(s.PostInstallToolsDir())
	scStamp := statDirStamp(s.PostInstallScriptsDir())

	s.mu.Lock()
	if s.postInstallCache.valid && now.Sub(s.postInstallCache.checkedAt) < scannerCacheTTL &&
		s.postInstallCache.driversStamp == dStamp &&
		s.postInstallCache.toolsStamp == tStamp &&
		s.postInstallCache.scriptsStamp == scStamp {
		cat := clonePostInstallCatalog(s.postInstallCache.catalog)
		s.mu.Unlock()
		return cat
	}
	s.mu.Unlock()

	cat := contract.PostInstallCatalog{
		Drivers:       scanPostInstallPackDir(s.PostInstallDriversDir(), "drivers"),
		Tools:         scanPostInstallPackDir(s.PostInstallToolsDir(), "tools"),
		Scripts:       scanPostInstallScriptDir(s.PostInstallScriptsDir()),
		BuiltinTasks:  contract.BuiltinPostInstallTasks(),
		WingetPresets: contract.BuiltinWingetPresets(),
	}

	s.mu.Lock()
	s.postInstallCache = scannerPostInstallCache{
		valid:        true,
		checkedAt:    now,
		driversStamp: dStamp,
		toolsStamp:   tStamp,
		scriptsStamp: scStamp,
		catalog:      cat,
	}
	s.mu.Unlock()
	return clonePostInstallCatalog(cat)
}

func clonePostInstallCatalog(cat contract.PostInstallCatalog) contract.PostInstallCatalog {
	if cat.Drivers != nil {
		cat.Drivers = append(cat.Drivers[:0:0], cat.Drivers...)
	}
	if cat.Tools != nil {
		cat.Tools = append(cat.Tools[:0:0], cat.Tools...)
	}
	if cat.Scripts != nil {
		cat.Scripts = append(cat.Scripts[:0:0], cat.Scripts...)
	}
	if cat.BuiltinTasks != nil {
		cat.BuiltinTasks = append(cat.BuiltinTasks[:0:0], cat.BuiltinTasks...)
	}
	if cat.WingetPresets != nil {
		cat.WingetPresets = append(cat.WingetPresets[:0:0], cat.WingetPresets...)
	}
	return cat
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
