package contract

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// CaptureOutputExt returns the lowercase extension for a capture output filename,
// preserving compound ".img.zst" before falling back to filepath.Ext.
func CaptureOutputExt(name string) string {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".img.zst") {
		return ".img.zst"
	}
	return strings.ToLower(filepath.Ext(name))
}

// ValidateCaptureOutputName normalizes and validates a requested WIM/ESD/TBI/IMG.ZST/PARTCLONE output filename.
// Rejects path traversal, path separators, or empty names; defaults missing extension to .wim.
func ValidateCaptureOutputName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("tên file đầu ra không được để trống")
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) || strings.Contains(name, "..") {
		return "", fmt.Errorf("tên file capture không hợp lệ (không được chứa ký tự đường dẫn hoặc đặc biệt): %q", raw)
	}
	ext := CaptureOutputExt(name)
	if ext == "" {
		name += ".wim"
		ext = ".wim"
	}
	if ext != ".wim" && ext != ".esd" && ext != ".tbi" && ext != ".img.zst" && ext != ".partclone" {
		return "", fmt.Errorf("định dạng file capture không hỗ trợ %q (chỉ hỗ trợ .wim, .esd, .tbi, .img.zst hoặc .partclone)", ext)
	}
	return name, nil
}

// ValidateCaptureEngineOutput resolves the capture engine and validates filename extension
// against engine capabilities and TeraByte imagel plugin availability.
func ValidateCaptureEngineOutput(engine EngineType, rawName string, terabyteAvailable bool) (EngineType, string, error) {
	name := strings.TrimSpace(rawName)
	if name == "" {
		return "", "", errors.New("tên file đầu ra không được để trống")
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) || strings.Contains(name, "..") {
		return "", "", fmt.Errorf("tên file capture không hợp lệ (không được chứa ký tự đường dẫn hoặc đặc biệt): %q", rawName)
	}
	ext := CaptureOutputExt(name)
	eng := EngineType(strings.ToLower(strings.TrimSpace(string(engine))))
	if eng == "" {
		switch ext {
		case ".tbi":
			eng = EngineTeraByte
		case ".img.zst", ".partclone":
			eng = EnginePartclone
		default:
			eng = EngineWimlib
		}
	}
	switch eng {
	case EngineTeraByte:
		if !terabyteAvailable {
			return "", "", errors.New("chưa có plugin TeraByte imagel (custom/plugins/imagel64 hoặc imagel32), không thể capture định dạng .tbi")
		}
		if ext == "" {
			name += ".tbi"
			ext = ".tbi"
		}
		if ext != ".tbi" {
			return "", "", fmt.Errorf("engine TeraByte chỉ hỗ trợ file .tbi (nhận được %q)", ext)
		}
		return EngineTeraByte, name, nil
	case EnginePartclone:
		if ext == "" {
			name += ".img.zst"
			ext = ".img.zst"
		}
		if ext != ".img.zst" && ext != ".partclone" {
			return "", "", fmt.Errorf("engine partclone chỉ hỗ trợ file .img.zst hoặc .partclone (nhận được %q)", ext)
		}
		return EnginePartclone, name, nil
	case EngineWimlib:
		if ext == "" {
			name += ".wim"
			ext = ".wim"
		}
		if ext != ".wim" && ext != ".esd" {
			return "", "", fmt.Errorf("engine wimlib chỉ hỗ trợ file .wim hoặc .esd (nhận được %q)", ext)
		}
		return EngineWimlib, name, nil
	default:
		return "", "", fmt.Errorf("engine capture không được hỗ trợ: %q", engine)
	}
}

// NormalizeCaptureCompression maps capture compression aliases to canonical values
// ("fast", "std", "max", "none") for non-wimlib engines such as partclone/zstd.
func NormalizeCaptureCompression(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "xpress", "fast":
		return "fast"
	case "lzms", "max":
		return "max"
	case "none":
		return "none"
	default:
		return "std"
	}
}
