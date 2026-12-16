package server

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"lan-deploy/internal/protocol"
)

// Scanner inspects the server's data directories for images, external plugins, and WinPE ISOs.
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

// ImagesDir returns the directory containing deployable images.
func (s *Scanner) ImagesDir() string {
	return filepath.Join(s.rootDir, "images")
}

// PluginsDir returns the directory containing optional external engine plugins.
func (s *Scanner) PluginsDir() string {
	return filepath.Join(s.rootDir, "plugins")
}

// BootAssetsDir returns the directory containing PXE boot assets.
func (s *Scanner) BootAssetsDir() string {
	return filepath.Join(s.rootDir, "bootassets")
}

// WinPEDir returns the directory containing optional WinPE rescue ISOs.
func (s *Scanner) WinPEDir() string {
	return filepath.Join(s.rootDir, "bootassets", "winpe")
}

// BCDDir returns the directory containing prebuilt BCD templates.
func (s *Scanner) BCDDir() string {
	return filepath.Join(s.rootDir, "bootassets", "bcd")
}

// ScanPlugins checks availability of external plugin binaries and built-in Linux engines.
func (s *Scanner) ScanPlugins() []protocol.PluginStatus {
	imagelRel := filepath.Join("plugins", "terabyte", "imagel")
	imagelAbs := filepath.Join(s.rootDir, imagelRel)

	terabyteAvailable := false
	terabyteNotes := "Thiếu binary imagel — chép file imagel (TeraByte Image for Linux) vào plugins/terabyte/imagel để bung file .TBI."
	if info, err := os.Stat(imagelAbs); err == nil && !info.IsDir() && info.Size() > 0 {
		terabyteAvailable = true
		terabyteNotes = "Đã sẵn sàng bung file ảnh .TBI."
	}

	return []protocol.PluginStatus{
		{
			Engine:      protocol.EngineTeraByte,
			DisplayName: "TeraByte Image for Linux (imagel)",
			Available:   terabyteAvailable,
			BinaryPath:  filepath.ToSlash(imagelRel),
			Notes:       terabyteNotes,
		},
		{
			Engine:      protocol.EnginePartclone,
			DisplayName: "Partclone (Built-in Linux)",
			Available:   true,
			Notes:       "Tích hợp sẵn trong môi trường Linux PXE — hỗ trợ .img.zst, .zst, .partclone.",
		},
		{
			Engine:      protocol.EngineWimlib,
			DisplayName: "wimlib-imagex (Built-in Linux)",
			Available:   true,
			Notes:       "Tích hợp sẵn trong môi trường Linux PXE — hỗ trợ file .wim.",
		},
	}
}

// ScanImages lists supported deployable image files inside images/.
func (s *Scanner) ScanImages() []protocol.ImageFile {
	plugins := s.ScanPlugins()
	readyByEngine := make(map[protocol.EngineType]bool, len(plugins))
	for _, p := range plugins {
		readyByEngine[p.Engine] = p.Available
	}

	entries, err := os.ReadDir(s.ImagesDir())
	if err != nil {
		return []protocol.ImageFile{}
	}

	images := make([]protocol.ImageFile, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}

		engine, partOnly, minDiskGB, ok := classifyImageFile(name)
		if !ok {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			continue
		}

		images = append(images, protocol.ImageFile{
			Name:          name,
			SizeBytes:     info.Size(),
			Engine:        engine,
			EngineReady:   readyByEngine[engine],
			PartitionOnly: partOnly,
			MinDiskGB:     minDiskGB,
			ModTime:       info.ModTime(),
		})
	}

	sort.Slice(images, func(i, j int) bool {
		return strings.ToLower(images[i].Name) < strings.ToLower(images[j].Name)
	})
	return images
}

// FindImage looks up an image in images/ by filename (exact match first, then case-insensitive).
func (s *Scanner) FindImage(name string) (protocol.ImageFile, bool) {
	if s == nil || strings.TrimSpace(name) == "" {
		return protocol.ImageFile{}, false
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
	return protocol.ImageFile{}, false
}

// ScanWinPEISOs lists .iso files inside bootassets/winpe/.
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

func classifyImageFile(name string) (engine protocol.EngineType, partitionOnly bool, minDiskGB int, ok bool) {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".tbi"):
		return protocol.EngineTeraByte, true, 100, true
	case strings.HasSuffix(lower, ".wim"):
		return protocol.EngineWimlib, true, 40, true
	case strings.HasSuffix(lower, ".img.zst"),
		strings.HasSuffix(lower, ".zst"),
		strings.HasSuffix(lower, ".partclone"):
		return protocol.EnginePartclone, false, 40, true
	default:
		return "", false, 0, false
	}
}
