package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"lan-deploy/internal/protocol"
)

const maxConfigFileBytes = 1 << 20 // 1 MiB safety cap for config.json

// LoadConfig loads persisted DeployConfig from path, merging onto DefaultDeployConfig().
// If path does not exist, it returns defaults with restored=false and err=nil.
// In ProxyDHCP mode, persisted auto_approve=true is coerced to false with a warning.
func LoadConfig(path string, mode protocol.DHCPMode) (protocol.DeployConfig, bool, []string, error) {
	def := protocol.DefaultDeployConfig()
	if mode != protocol.DHCPModeStandalone {
		mode = protocol.DHCPModeProxy
	}
	if path == "" {
		return def, false, nil, nil
	}

	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return def, false, nil, nil
		}
		return def, false, nil, fmt.Errorf("mở file cấu hình %q: %w", path, err)
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, maxConfigFileBytes+1))
	if err != nil {
		return def, false, nil, fmt.Errorf("đọc file cấu hình %q: %w", path, err)
	}
	if len(raw) > maxConfigFileBytes {
		return def, false, nil, fmt.Errorf("file cấu hình %q vượt quá giới hạn %d bytes", path, maxConfigFileBytes)
	}

	cfg := def
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return def, false, nil, fmt.Errorf("parse JSON %q: %w", path, err)
	}

	var warnings []string
	if mode == protocol.DHCPModeProxy && cfg.AutoApprove {
		cfg.AutoApprove = false
		warnings = append(warnings, "config.json đang bật auto_approve=true nhưng máy chủ chạy ProxyDHCP — đã tự động ép tắt auto_approve để bảo vệ mạng LAN")
	}

	if err := validateDeployConfig(mode, cfg); err != nil {
		return def, false, warnings, fmt.Errorf("cấu hình trong %q không hợp lệ: %w", path, err)
	}

	cfg = normalizeConfig(cfg)
	if mode == protocol.DHCPModeProxy {
		cfg.AutoApprove = false
	}
	return cfg, true, warnings, nil
}

// SaveConfigAtomic writes cfg to path atomically via a same-directory temp file, Sync, Close, and Rename.
func SaveConfigAtomic(path string, mode protocol.DHCPMode, cfg protocol.DeployConfig) error {
	if path == "" {
		return errors.New("config path is empty")
	}
	if mode != protocol.DHCPModeStandalone {
		cfg.AutoApprove = false
	}
	cfg = normalizeConfig(cfg)
	if mode != protocol.DHCPModeStandalone {
		cfg.AutoApprove = false
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".config-*.json.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	_ = os.Chmod(tmpPath, 0o600)

	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename config into place: %w", err)
	}
	cleanupTmp = false
	return nil
}
