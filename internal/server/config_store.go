package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
)

const maxConfigFileBytes = 1 << 20 // 1 MiB safety cap for config.json

// ErrConfigPersist is returned when atomic persistence fails before committing an update.
var ErrConfigPersist = errors.New("failed to persist config")

// ConfigPersistFunc writes a normalized DeployConfig durably before in-memory commit.
type ConfigPersistFunc func(protocol.DeployConfig) error

// ConfigStore owns deployment configuration normalization, validation, ProxyDHCP safety-gate
// enforcement, secret masking, and atomic persistence.
type ConfigStore struct {
	mu              sync.RWMutex
	mode            protocol.DHCPMode
	config          protocol.DeployConfig
	persistFn       ConfigPersistFunc
	persisted       bool
	restored        bool
	initialAdminPIN string
}

// NewConfigStore constructs an in-memory or custom-persisted ConfigStore with invariants enforced.
func NewConfigStore(mode protocol.DHCPMode, initial protocol.DeployConfig, persistFn ConfigPersistFunc) *ConfigStore {
	mode = canonicalDHCPMode(mode)
	cfg := normalizeConfig(initial)
	if mode == protocol.DHCPModeProxy {
		cfg.AutoApprove = false
	}
	initialPIN := ""
	if strings.TrimSpace(cfg.AdminPIN) != "" {
		cfg.AdminPINHash = HashAdminPIN(strings.TrimSpace(cfg.AdminPIN))
		cfg.AdminPIN = ""
	} else if strings.TrimSpace(cfg.AdminPINHash) == "" {
		initialPIN = GenerateAdminPIN()
		cfg.AdminPINHash = HashAdminPIN(initialPIN)
	}
	return &ConfigStore{
		mode:            mode,
		config:          cfg,
		persistFn:       persistFn,
		persisted:       persistFn != nil,
		initialAdminPIN: initialPIN,
	}
}

// OpenConfigStore restores DeployConfig from path (merging over DefaultDeployConfig()) and binds
// atomic disk persistence to path. Missing files return defaults with restored=false and err=nil.
// Corrupt or invalid files are left untouched on disk while returning a usable default ConfigStore
// alongside the load error.
func OpenConfigStore(path string, mode protocol.DHCPMode) (*ConfigStore, []string, error) {
	mode = canonicalDHCPMode(mode)
	path = strings.TrimSpace(path)

	store := NewConfigStore(mode, protocol.DefaultDeployConfig(), nil)
	if path != "" {
		store.persistFn = func(next protocol.DeployConfig) error {
			return writeConfigAtomic(path, store.mode, next)
		}
		store.persisted = true
	}
	if path == "" {
		return store, nil, nil
	}

	loaded, restored, warnings, err := readConfigFile(path, mode)
	if err != nil {
		return store, warnings, err
	}

	initialPIN := ""
	needsPersist := false
	if strings.TrimSpace(loaded.AdminPINHash) == "" {
		initialPIN = GenerateAdminPIN()
		loaded.AdminPINHash = HashAdminPIN(initialPIN)
		needsPersist = true
	}

	store.mu.Lock()
	store.config = loaded
	store.restored = restored
	store.initialAdminPIN = initialPIN
	store.mu.Unlock()

	if needsPersist && store.persistFn != nil {
		_ = store.persistFn(cloneConfig(loaded))
	}
	return store, warnings, nil
}

// Mode returns the canonical DHCP operating mode enforced by this store.
func (s *ConfigStore) Mode() protocol.DHCPMode {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.mode
}

// AgentToken returns the active shared cluster token for Windows Lab Agents.
func (s *ConfigStore) AgentToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.config.AgentToken
}

// InitialAdminPIN returns the auto-generated plaintext Admin PIN on first boot (empty if already configured on disk).
func (s *ConfigStore) InitialAdminPIN() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.initialAdminPIN
}

// VerifyAdminPIN verifies a candidate Admin PIN against the stored salted hash.
func (s *ConfigStore) VerifyAdminPIN(pin string) bool {
	s.mu.RLock()
	hash := s.config.AdminPINHash
	s.mu.RUnlock()
	return VerifyAdminPINHash(strings.TrimSpace(pin), hash)
}

// HasAdminPIN reports whether an Admin PIN hash is configured.
func (s *ConfigStore) HasAdminPIN() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.config.AdminPINHash) != ""
}

// SetMode updates the active DHCP operating mode in-place, enforcing ProxyDHCP's AutoApprove=false gate.
func (s *ConfigStore) SetMode(mode protocol.DHCPMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode = canonicalDHCPMode(mode)
	if s.mode == protocol.DHCPModeProxy {
		s.config.AutoApprove = false
	}
}

// RuntimeNetwork returns a copy of any saved RuntimeNetworkConfig from config.json.
func (s *ConfigStore) RuntimeNetwork() *protocol.RuntimeNetworkConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneRuntimeNetwork(s.config.Network)
}

// SetRuntimeNetwork updates the active mode and optional persisted RuntimeNetworkConfig atomically.
func (s *ConfigStore) SetRuntimeNetwork(netCfg *protocol.RuntimeNetworkConfig, persist bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneConfig(s.config)
	nextMode := s.mode
	if netCfg != nil {
		if netCfg.Mode != "" {
			nextMode = canonicalDHCPMode(netCfg.Mode)
		}
		next.Network = cloneRuntimeNetwork(netCfg)
		if next.Network != nil && next.Network.Mode != "" {
			next.Network.Mode = nextMode
		}
	}
	if nextMode == protocol.DHCPModeProxy {
		next.AutoApprove = false
	}
	prevMode := s.mode
	s.mode = nextMode
	if persist && s.persistFn != nil {
		if err := s.persistFn(cloneConfig(next)); err != nil {
			s.mode = prevMode
			return fmt.Errorf("%w: %v", ErrConfigPersist, err)
		}
	}
	s.config = next
	return nil
}

// Status reports whether persistence is active and whether startup restored an existing file.
func (s *ConfigStore) Status() (persisted, restored bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.persisted, s.restored
}

// Get returns a deep copy of the active DeployConfig (including raw SMB credentials for internal callers).
func (s *ConfigStore) Get() protocol.DeployConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneConfig(s.config)
}

// Masked returns a deep copy safe for REST/SSE responses with SMBPassword redacted.
func (s *ConfigStore) Masked() protocol.DeployConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return maskConfigSecrets(s.config)
}

// InitImageFromScanner ensures an existing scanned image is selected on startup without writing to disk.
func (s *ConfigStore) InitImageFromScanner(scanner *Scanner) {
	if scanner == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	needAuto := strings.TrimSpace(s.config.ImageName) == ""
	if !needAuto {
		if img, ok := scanner.FindImage(s.config.ImageName); ok {
			s.config.Engine = img.Engine
			return
		}
		needAuto = true
	}
	if !needAuto {
		return
	}

	images := scanner.ScanImages()
	s.config.ImageName = ""
	for _, img := range images {
		if img.EngineReady {
			s.config.ImageName = img.Name
			s.config.Engine = img.Engine
			return
		}
	}
	if len(images) > 0 {
		s.config.ImageName = images[0].Name
		s.config.Engine = images[0].Engine
	}
}

// Update validates, preserves or clears saved SMB secrets, normalizes, persists atomically,
// and commits next only after persistence succeeds. Returns previous and committed configs.
func (s *ConfigStore) Update(next protocol.DeployConfig, scanner *Scanner) (prev protocol.DeployConfig, committed protocol.DeployConfig, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := validateDeployConfig(s.mode, next); err != nil {
		return protocol.DeployConfig{}, protocol.DeployConfig{}, err
	}

	// Preserve saved SMB password when omitted unless explicitly cleared or SMBShareURL is emptied.
	if next.ClearSMBPassword || strings.TrimSpace(next.SMBShareURL) == "" {
		next.SMBPassword = ""
	} else if next.SMBPassword == "" && s.config.SMBPassword != "" {
		next.SMBPassword = s.config.SMBPassword
	}

	if next.Network == nil && s.config.Network != nil {
		next.Network = cloneRuntimeNetwork(s.config.Network)
	}
	if strings.TrimSpace(next.AgentToken) == "" && strings.TrimSpace(s.config.AgentToken) != "" {
		next.AgentToken = s.config.AgentToken
	}
	if newPIN := strings.TrimSpace(next.AdminPIN); newPIN != "" {
		if len(newPIN) < 4 || len(newPIN) > 64 {
			return protocol.DeployConfig{}, protocol.DeployConfig{}, fmt.Errorf("mã PIN Admin phải dài từ 4 đến 64 ký tự")
		}
		next.AdminPINHash = HashAdminPIN(newPIN)
		next.AdminPIN = ""
	} else {
		next.AdminPINHash = s.config.AdminPINHash
		next.AdminPIN = ""
	}
	next = normalizeConfig(next)
	if s.mode == protocol.DHCPModeProxy {
		next.AutoApprove = false
	}

	// Sync engine with scanned image when available.
	if scanner != nil && next.ImageName != "" {
		if img, ok := scanner.FindImage(next.ImageName); ok {
			next.Engine = img.Engine
		}
	}

	// Persist before committing in-memory state so disk failures never leave mutated config.
	if s.persistFn != nil {
		if err := s.persistFn(cloneConfig(next)); err != nil {
			return protocol.DeployConfig{}, protocol.DeployConfig{}, fmt.Errorf("%w: %v", ErrConfigPersist, err)
		}
	}

	prev = cloneConfig(s.config)
	s.config = next
	return prev, cloneConfig(s.config), nil
}

func canonicalDHCPMode(mode protocol.DHCPMode) protocol.DHCPMode {
	if mode == protocol.DHCPModeStandalone {
		return protocol.DHCPModeStandalone
	}
	return protocol.DHCPModeProxy
}

func readConfigFile(path string, mode protocol.DHCPMode) (protocol.DeployConfig, bool, []string, error) {
	def := protocol.DefaultDeployConfig()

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

func writeConfigAtomic(path string, mode protocol.DHCPMode, cfg protocol.DeployConfig) error {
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

func normalizeConfig(cfg protocol.DeployConfig) protocol.DeployConfig {
	def := protocol.DefaultDeployConfig()
	if cfg.Engine == "" {
		cfg.Engine = def.Engine
	}
	if cfg.LayoutMode == "" {
		cfg.LayoutMode = def.LayoutMode
	}
	if cfg.CSizeGB <= 0 {
		cfg.CSizeGB = def.CSizeGB
	}
	if len(cfg.CustomPartitions) > 0 {
		cfg.CustomPartitions = protocol.NormalizeCustomPartitions(cfg.CustomPartitions)
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = def.MaxConcurrency
	}
	if cfg.MaxConcurrency > 20 {
		cfg.MaxConcurrency = 20
	}
	if cfg.HostnamePrefix == "" {
		cfg.HostnamePrefix = def.HostnamePrefix
	}
	if cfg.HostnameStartNum < 1 {
		cfg.HostnameStartNum = def.HostnameStartNum
	}
	if cfg.PostAction == "" {
		cfg.PostAction = def.PostAction
	}
	if cfg.TBIImagePartID == "" {
		cfg.TBIImagePartID = def.TBIImagePartID
	}
	cfg.SMBShareURL = protocol.NormalizeSMBShareURL(cfg.SMBShareURL)
	cfg.SMBUsername = strings.TrimSpace(cfg.SMBUsername)
	if cfg.SMBShareURL == "" {
		cfg.SMBPassword = ""
	}
	cfg.HasSMBPassword = false
	cfg.ClearSMBPassword = false

	if cfg.MulticastMinClients <= 0 {
		cfg.MulticastMinClients = def.MulticastMinClients
	}
	if cfg.MulticastWaitSec <= 0 {
		cfg.MulticastWaitSec = def.MulticastWaitSec
	}
	if cfg.MulticastPortBase <= 0 {
		cfg.MulticastPortBase = def.MulticastPortBase
	}
	cfg.MulticastMaxBitrate = strings.TrimSpace(cfg.MulticastMaxBitrate)

	cfg.AgentToken = strings.TrimSpace(cfg.AgentToken)
	if cfg.AgentToken == "" {
		cfg.AgentToken = contract.GenerateAgentToken()
	}
	cfg.PostInstall.WinAgentToken = ""
	cfg.PostInstall = cfg.PostInstall.Normalize()
	return cloneConfig(cfg)
}

func cloneConfig(cfg protocol.DeployConfig) protocol.DeployConfig {
	out := cfg
	out.CustomPartitions = protocol.CloneCustomPartitions(cfg.CustomPartitions)
	if cfg.PostInstall.Scripts != nil {
		out.PostInstall.Scripts = make([]string, len(cfg.PostInstall.Scripts))
		copy(out.PostInstall.Scripts, cfg.PostInstall.Scripts)
	}
	if cfg.PostInstall.WingetPackages != nil {
		out.PostInstall.WingetPackages = make([]string, len(cfg.PostInstall.WingetPackages))
		copy(out.PostInstall.WingetPackages, cfg.PostInstall.WingetPackages)
	}
	if cfg.PostInstall.OnlineInstallers != nil {
		out.PostInstall.OnlineInstallers = make([]contract.OnlineInstaller, len(cfg.PostInstall.OnlineInstallers))
		copy(out.PostInstall.OnlineInstallers, cfg.PostInstall.OnlineInstallers)
	}
	if cfg.PostInstall.BuiltinTasks != nil {
		out.PostInstall.BuiltinTasks = make([]string, len(cfg.PostInstall.BuiltinTasks))
		copy(out.PostInstall.BuiltinTasks, cfg.PostInstall.BuiltinTasks)
	}
	if cfg.PostInstall.DriverModelRules != nil {
		out.PostInstall.DriverModelRules = make([]protocol.ModelDriverRule, len(cfg.PostInstall.DriverModelRules))
		copy(out.PostInstall.DriverModelRules, cfg.PostInstall.DriverModelRules)
	}
	if cfg.PostInstall.Office365 != nil {
		out.PostInstall.Office365 = contract.NormalizeOffice365Config(cfg.PostInstall.Office365)
	}
	out.Network = cloneRuntimeNetwork(cfg.Network)
	return out
}

func cloneRuntimeNetwork(in *protocol.RuntimeNetworkConfig) *protocol.RuntimeNetworkConfig {
	if in == nil {
		return nil
	}
	cpy := *in
	cpy.Interface = strings.TrimSpace(cpy.Interface)
	cpy.IP = strings.TrimSpace(cpy.IP)
	cpy.PoolStart = strings.TrimSpace(cpy.PoolStart)
	cpy.PoolEnd = strings.TrimSpace(cpy.PoolEnd)
	cpy.Mask = strings.TrimSpace(cpy.Mask)
	if in.PXEEnabled != nil {
		v := *in.PXEEnabled
		cpy.PXEEnabled = &v
	}
	return &cpy
}

func maskConfigSecrets(cfg protocol.DeployConfig) protocol.DeployConfig {
	out := cloneConfig(cfg)
	out.HasSMBPassword = out.SMBPassword != ""
	out.SMBPassword = ""
	out.ClearSMBPassword = false
	out.HasAdminPIN = strings.TrimSpace(out.AdminPINHash) != ""
	out.AdminPINHash = ""
	out.AdminPIN = ""
	if out.PostInstall.Office365 != nil {
		out.PostInstall.Office365.SMBPassword = ""
	}
	return out
}

func validateDeployConfig(mode protocol.DHCPMode, cfg protocol.DeployConfig) error {
	if mode == protocol.DHCPModeProxy && cfg.AutoApprove {
		return errors.New("không thể bật Auto-Approve khi đang chạy chế độ ProxyDHCP (bảo vệ máy lạ trong mạng LAN)")
	}
	if cfg.MaxConcurrency < 1 || cfg.MaxConcurrency > 20 {
		return errors.New("số máy bung đồng thời (MaxConcurrency) phải từ 1 đến 20")
	}
	if cfg.LayoutMode != "" && cfg.LayoutMode != protocol.LayoutSplitCD && cfg.LayoutMode != protocol.LayoutFullC && cfg.LayoutMode != protocol.LayoutCustom {
		return fmt.Errorf("chế độ chia ổ đĩa không hợp lệ: %s", cfg.LayoutMode)
	}
	if cfg.LayoutMode == protocol.LayoutCustom {
		if err := protocol.ValidateCustomPartitions(cfg.CustomPartitions); err != nil {
			return err
		}
	}
	if cfg.PostAction != "" && cfg.PostAction != protocol.PostActionReboot && cfg.PostAction != protocol.PostActionShutdown && cfg.PostAction != protocol.PostActionIdle {
		return fmt.Errorf("hành động sau khi bung không hợp lệ: %s", cfg.PostAction)
	}
	if err := protocol.ValidateSMBConfig(cfg.SMBShareURL, cfg.SMBUsername, cfg.SMBPassword); err != nil {
		return err
	}
	if cfg.MulticastMinClients != 0 && (cfg.MulticastMinClients < 1 || cfg.MulticastMinClients > 100) {
		return errors.New("số máy tối thiểu để phát Multicast phải từ 1 đến 100")
	}
	if cfg.MulticastWaitSec != 0 && (cfg.MulticastWaitSec < 5 || cfg.MulticastWaitSec > 600) {
		return errors.New("thời gian chờ Multicast (WaitSec) phải từ 5 đến 600 giây")
	}
	if cfg.MulticastPortBase != 0 && (cfg.MulticastPortBase < 1024 || cfg.MulticastPortBase > 65500 || cfg.MulticastPortBase%2 != 0) {
		return errors.New("cổng UDP Multicast (PortBase) phải là số chẵn từ 1024 đến 65500")
	}
	if err := deploy.ValidateMulticastBitrate(cfg.MulticastMaxBitrate); err != nil {
		return err
	}
	if err := deploy.ValidatePostInstallConfig(cfg.PostInstall); err != nil {
		return fmt.Errorf("cấu hình Post-Install không hợp lệ: %w", err)
	}
	return nil
}
