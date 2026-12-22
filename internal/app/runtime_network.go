package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/pxe"
	"lan-deploy/internal/server"
)

// CLIStartupNetwork carries CLI flags parsed by RunServer along with explicit-presence markers (via fs.Visit).
type CLIStartupNetwork struct {
	Mode         contract.DHCPMode
	IP           string
	Interface    string
	PoolStart    string
	PoolEnd      string
	Mask         string
	NoPXE        bool
	SetMode      bool
	SetIP        bool
	SetInterface bool
	SetPoolStart bool
	SetPoolEnd   bool
	SetMask      bool
	SetNoPXE     bool
}

func (c CLIStartupNetwork) HasAnyOverride() bool {
	return c.SetMode || c.SetIP || c.SetInterface || c.SetPoolStart || c.SetPoolEnd || c.SetMask || c.SetNoPXE
}

type pxeServiceHandle interface {
	Start(ctx context.Context) error
	Stop() error
	IsRunning() bool
}

// RuntimeNetworkOptions configures RuntimeNetworkManager dependencies.
type RuntimeNetworkOptions struct {
	HTTPPort      int
	RootDir       string
	BootAssetsDir string
	WinPEISOs     func() []string
	ConfigStore   *server.ConfigStore
	QueueManager  *server.QueueManager
	ListNICs      func() ([]pxe.NetworkInterfaceInfo, error)
	NewPXEService func(cfg pxe.Config, logf func(string)) pxeServiceHandle
	Logf          func(format string, args ...any)
}

// RuntimeNetworkManager owns the live NIC/DHCP/PXE configuration and hot-restarts pxe.Service safely.
type RuntimeNetworkManager struct {
	opMu          sync.Mutex // serializes Start/Stop/Apply without blocking read-only Status/IsPXEActive callers
	mu            sync.Mutex
	runCtx        context.Context
	opts          RuntimeNetworkOptions
	pxeSvc        pxeServiceHandle
	mode          contract.DHCPMode
	ifaceName     string
	serverIP      string
	poolStart     string
	poolEnd       string
	mask          string
	pxeEnabled    bool
	pxeState      string // "running", "standby", "disabled", "error"
	pxeError      string
	standbyReason string
	cliOverridden bool
}

// NewRuntimeNetworkManager resolves startup network settings (CLI > saved config.json > auto-detect)
// with Rogue-DHCP protection when restoring a saved Standalone configuration on a different network.
func NewRuntimeNetworkManager(cli CLIStartupNetwork, opts RuntimeNetworkOptions) (*RuntimeNetworkManager, error) {
	if opts.ListNICs == nil {
		opts.ListNICs = pxe.ListActiveIPv4Interfaces
	}
	if opts.NewPXEService == nil {
		opts.NewPXEService = func(cfg pxe.Config, logf func(string)) pxeServiceHandle {
			return pxe.NewService(cfg, logf)
		}
	}
	if opts.Logf == nil {
		opts.Logf = log.Printf
	}

	nics, _ := opts.ListNICs()
	var saved *contract.RuntimeNetworkConfig
	if opts.ConfigStore != nil {
		saved = opts.ConfigStore.RuntimeNetwork()
	}

	resolved, err := resolveStartupNetwork(cli, saved, nics)
	if err != nil {
		return nil, err
	}

	return &RuntimeNetworkManager{
		opts:          opts,
		mode:          resolved.mode,
		ifaceName:     resolved.ifaceName,
		serverIP:      resolved.serverIP,
		poolStart:     resolved.poolStart,
		poolEnd:       resolved.poolEnd,
		mask:          resolved.mask,
		pxeEnabled:    resolved.pxeEnabled,
		pxeState:      resolved.initialState,
		standbyReason: resolved.standbyReason,
		cliOverridden: resolved.cliOverridden,
	}, nil
}

type resolvedStartup struct {
	mode          contract.DHCPMode
	ifaceName     string
	serverIP      string
	poolStart     string
	poolEnd       string
	mask          string
	pxeEnabled    bool
	initialState  string
	standbyReason string
	cliOverridden bool
}

func resolveStartupNetwork(cli CLIStartupNetwork, saved *contract.RuntimeNetworkConfig, nics []pxe.NetworkInterfaceInfo) (resolvedStartup, error) {
	out := resolvedStartup{
		mode:          contract.DHCPModeProxy,
		mask:          "255.255.255.0",
		pxeEnabled:    true,
		initialState:  "disabled",
		cliOverridden: cli.HasAnyOverride(),
	}

	// Start from saved config.json Network settings when available.
	if saved != nil {
		if saved.Mode == contract.DHCPModeStandalone || saved.Mode == contract.DHCPModeProxy {
			out.mode = saved.Mode
		}
		out.ifaceName = strings.TrimSpace(saved.Interface)
		out.serverIP = strings.TrimSpace(saved.IP)
		out.poolStart = strings.TrimSpace(saved.PoolStart)
		out.poolEnd = strings.TrimSpace(saved.PoolEnd)
		if strings.TrimSpace(saved.Mask) != "" {
			out.mask = strings.TrimSpace(saved.Mask)
		}
		if saved.PXEEnabled != nil {
			out.pxeEnabled = *saved.PXEEnabled
		}
	}

	// Apply explicit CLI overrides (session-only; does not mutate config.json).
	if cli.SetMode {
		out.mode = cli.Mode
	}
	if cli.SetIP {
		out.serverIP = strings.TrimSpace(cli.IP)
		if !cli.SetInterface {
			out.ifaceName = ""
		}
	}
	if cli.SetInterface {
		out.ifaceName = strings.TrimSpace(cli.Interface)
		if !cli.SetIP {
			out.serverIP = ""
		}
	}
	if cli.SetPoolStart {
		out.poolStart = strings.TrimSpace(cli.PoolStart)
	}
	if cli.SetPoolEnd {
		out.poolEnd = strings.TrimSpace(cli.PoolEnd)
	}
	if cli.SetMask && strings.TrimSpace(cli.Mask) != "" {
		out.mask = strings.TrimSpace(cli.Mask)
	}
	if cli.SetNoPXE {
		out.pxeEnabled = !cli.NoPXE
	}

	// Rogue-DHCP guard: if restoring saved Standalone without explicit CLI override,
	// verify the saved NIC + IPv4 still exist on this machine.
	if !out.cliOverridden && saved != nil && out.mode == contract.DHCPModeStandalone && out.pxeEnabled {
		if !matchesActiveNIC(nics, out.ifaceName, out.serverIP) {
			fallbackIP, fallbackIface := pickDefaultNIC(nics)
			out.standbyReason = fmt.Sprintf(
				"Cấu hình Standalone đã lưu dùng %s (%s) nhưng hiện không còn khớp card mạng đang hoạt động — tạm dừng PXE để tránh phát DHCP nhầm mạng (Rogue DHCP). Hãy chọn lại card mạng trong Mạng & PXE rồi bấm Khởi chạy.",
				nonEmptyOr(out.ifaceName, "NIC cũ"),
				nonEmptyOr(out.serverIP, "IP cũ"),
			)
			out.serverIP = fallbackIP
			out.ifaceName = fallbackIface
			out.pxeEnabled = false
			out.initialState = "standby"
			ps, pe := resolveStandalonePool(net.ParseIP(out.serverIP).To4(), out.poolStart, out.poolEnd)
			if ps != nil {
				out.poolStart = ps.String()
			}
			if pe != nil {
				out.poolEnd = pe.String()
			}
			return out, nil
		}
	}

	// Resolve active IP/NIC.
	if cli.SetIP || cli.SetInterface {
		ipStr, ifaceStr, err := resolveServerNetworkFromNICs(out.serverIP, out.ifaceName, nics)
		if err != nil {
			return resolvedStartup{}, err
		}
		out.serverIP = ipStr
		out.ifaceName = ifaceStr
	} else if out.serverIP != "" || out.ifaceName != "" {
		// Saved Proxy or matched Standalone: prefer exact match, else fall back to active NIC cleanly.
		if ipStr, ifaceStr, err := resolveServerNetworkFromNICs(out.serverIP, out.ifaceName, nics); err == nil {
			out.serverIP = ipStr
			out.ifaceName = ifaceStr
		} else {
			out.serverIP, out.ifaceName = pickDefaultNIC(nics)
		}
	} else {
		out.serverIP, out.ifaceName = pickDefaultNIC(nics)
	}

	ps, pe := resolveStandalonePool(net.ParseIP(out.serverIP).To4(), out.poolStart, out.poolEnd)
	if ps != nil {
		out.poolStart = ps.String()
	}
	if pe != nil {
		out.poolEnd = pe.String()
	}
	if !out.pxeEnabled {
		out.initialState = "disabled"
	}
	return out, nil
}

// Start launches the PXE service according to the resolved startup state.
// Startup PXE failures are recorded cleanly (PXEState="error") instead of aborting the HTTP Web UI.
func (m *RuntimeNetworkManager) Start(ctx context.Context) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.mu.Lock()
	m.runCtx = ctx
	if !m.pxeEnabled {
		standbyReason := m.standbyReason
		if standbyReason != "" {
			m.pxeState = "standby"
		} else {
			m.pxeState = "disabled"
		}
		m.mu.Unlock()
		if standbyReason != "" {
			m.opts.Logf("[PXE] %s", standbyReason)
		}
		return
	}
	pxeCfg, runCtx, err := m.buildPXEConfigLocked()
	m.mu.Unlock()

	if err != nil {
		m.mu.Lock()
		m.pxeState = "error"
		m.pxeError = err.Error()
		m.mu.Unlock()
		m.opts.Logf("[Cảnh báo] Không thể khởi chạy dịch vụ PXE: %v (Web UI vẫn mở để bạn kiểm tra hoặc đổi cấu hình trong Mạng & PXE)", err)
		return
	}

	svc := m.opts.NewPXEService(pxeCfg, func(msg string) {
		m.opts.Logf("[PXE] %s", msg)
	})
	if err := svc.Start(runCtx); err != nil {
		m.mu.Lock()
		m.pxeState = "error"
		m.pxeError = err.Error()
		m.mu.Unlock()
		m.opts.Logf("[Cảnh báo] Không thể khởi chạy dịch vụ PXE: %v (Web UI vẫn mở để bạn kiểm tra hoặc đổi cấu hình trong Mạng & PXE)", err)
		return
	}

	m.mu.Lock()
	m.pxeSvc = svc
	m.pxeState = "running"
	m.pxeError = ""
	m.mu.Unlock()
}

// Stop stops any active PXE service cleanly.
func (m *RuntimeNetworkManager) Stop() error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.stopPXE()
}

// Apply validates, hot-restarts PXE (or stops it), updates ConfigStore and QueueManager, and returns live status.
// External calls (PXE Stop/Start, ConfigStore persistence, QueueManager observer notifications) run outside m.mu
// so synchronous snapshot callbacks (IsPXEActive/Status) never deadlock.
func (m *RuntimeNetworkManager) Apply(req contract.RuntimeNetworkUpdateRequest) (contract.RuntimeNetworkStatus, error) {
	mode := contract.DHCPMode(strings.ToLower(strings.TrimSpace(string(req.Mode))))
	if mode != contract.DHCPModeProxy && mode != contract.DHCPModeStandalone {
		return contract.RuntimeNetworkStatus{}, fmt.Errorf("chế độ DHCP không hợp lệ (%q): chỉ hỗ trợ 'proxy' hoặc 'standalone'", req.Mode)
	}

	nics, _ := m.opts.ListNICs()
	ipStr := strings.TrimSpace(req.IP)
	ifaceStr := strings.TrimSpace(req.Interface)
	if ipStr == "" && ifaceStr == "" {
		return contract.RuntimeNetworkStatus{}, errors.New("vui lòng chọn card mạng hoặc nhập địa chỉ IPv4 máy chủ")
	}

	resolvedIP, resolvedIface, err := resolveServerNetworkFromNICs(ipStr, ifaceStr, nics)
	if err != nil {
		return contract.RuntimeNetworkStatus{}, err
	}
	ip4 := net.ParseIP(resolvedIP).To4()
	if ip4 == nil {
		return contract.RuntimeNetworkStatus{}, fmt.Errorf("địa chỉ IPv4 không hợp lệ: %s", resolvedIP)
	}

	maskStr := strings.TrimSpace(req.Mask)
	if maskStr == "" {
		maskStr = "255.255.255.0"
	}
	if net.ParseIP(maskStr).To4() == nil {
		return contract.RuntimeNetworkStatus{}, fmt.Errorf("subnet mask không hợp lệ: %s", maskStr)
	}

	poolStartStr := strings.TrimSpace(req.PoolStart)
	poolEndStr := strings.TrimSpace(req.PoolEnd)
	if mode == contract.DHCPModeStandalone {
		ps, pe := resolveStandalonePool(ip4, poolStartStr, poolEndStr)
		if ps == nil || pe == nil {
			return contract.RuntimeNetworkStatus{}, errors.New("dải IP cấp phát (Pool Start / Pool End) không hợp lệ")
		}
		if binary.BigEndian.Uint32(ps) > binary.BigEndian.Uint32(pe) {
			return contract.RuntimeNetworkStatus{}, fmt.Errorf("Pool Start (%s) phải nhỏ hơn hoặc bằng Pool End (%s)", ps.String(), pe.String())
		}
		poolStartStr = ps.String()
		poolEndStr = pe.String()
	} else {
		ps, pe := resolveStandalonePool(ip4, poolStartStr, poolEndStr)
		if ps != nil {
			poolStartStr = ps.String()
		}
		if pe != nil {
			poolEndStr = pe.String()
		}
	}

	persist := true
	if req.Persist != nil {
		persist = *req.Persist
	}

	m.opMu.Lock()

	if err := m.stopPXE(); err != nil {
		m.opts.Logf("[PXE] Cảnh báo dừng dịch vụ PXE cũ: %v", err)
	}

	m.mu.Lock()
	m.mode = mode
	m.serverIP = resolvedIP
	m.ifaceName = resolvedIface
	m.poolStart = poolStartStr
	m.poolEnd = poolEndStr
	m.mask = maskStr
	m.pxeEnabled = req.PXEEnabled
	m.standbyReason = ""
	m.pxeError = ""

	var (
		pxeCfg pxe.Config
		runCtx context.Context
		cfgErr error
	)
	if m.pxeEnabled {
		pxeCfg, runCtx, cfgErr = m.buildPXEConfigLocked()
	} else {
		m.pxeState = "disabled"
	}
	m.mu.Unlock()

	if req.PXEEnabled {
		var startErr error
		var newSvc pxeServiceHandle
		if cfgErr != nil {
			startErr = cfgErr
		} else {
			svc := m.opts.NewPXEService(pxeCfg, func(msg string) {
				m.opts.Logf("[PXE] %s", msg)
			})
			if err := svc.Start(runCtx); err != nil {
				startErr = err
			} else {
				newSvc = svc
			}
		}

		m.mu.Lock()
		if startErr != nil {
			m.pxeState = "error"
			m.pxeError = startErr.Error()
		} else {
			m.pxeSvc = newSvc
			m.pxeState = "running"
		}
		m.mu.Unlock()

		if startErr != nil {
			m.opts.Logf("[PXE] Lỗi khởi chạy lại PXE sau khi đổi cấu hình: %v", startErr)
		}
	}

	// Release opMu before disk persistence and QueueManager callbacks to avoid lock-order inversions.
	m.opMu.Unlock()

	if m.opts.ConfigStore != nil {
		pxeOn := req.PXEEnabled
		netCfg := &contract.RuntimeNetworkConfig{
			Mode:       mode,
			Interface:  resolvedIface,
			IP:         resolvedIP,
			PoolStart:  poolStartStr,
			PoolEnd:    poolEndStr,
			Mask:       maskStr,
			PXEEnabled: &pxeOn,
		}
		if err := m.opts.ConfigStore.SetRuntimeNetwork(netCfg, persist); err != nil {
			m.opts.Logf("[Config] Cảnh báo không thể lưu cấu hình mạng vào config.json: %v", err)
		} else if persist {
			m.mu.Lock()
			m.cliOverridden = false
			m.mu.Unlock()
		}
	}

	if m.opts.QueueManager != nil {
		m.opts.QueueManager.SetServerNetwork(resolvedIP, resolvedIface, mode)
	}

	m.mu.Lock()
	st := m.buildStatusLocked(nics)
	m.mu.Unlock()

	m.opts.Logf("[Network] Đã áp dụng cấu hình: mode=%s, nic=%s (%s), pxe=%s", st.Mode, st.Interface, st.IP, st.PXEState)
	return st, nil
}

// Status returns a live snapshot of the server's runtime network configuration and selectable NICs.
func (m *RuntimeNetworkManager) Status() contract.RuntimeNetworkStatus {
	nics, _ := m.opts.ListNICs()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buildStatusLocked(nics)
}

func (m *RuntimeNetworkManager) buildStatusLocked(nics []pxe.NetworkInterfaceInfo) contract.RuntimeNetworkStatus {
	active := m.pxeSvc != nil && m.pxeSvc.IsRunning()
	state := m.pxeState
	if active {
		state = "running"
	} else if state == "running" {
		state = "disabled"
	}

	ifaceOpts := make([]contract.NetworkInterfaceOption, 0, len(nics))
	for _, n := range nics {
		poolStart, poolEnd := suggestPoolForCIDR(n.IP, n.CIDR)
		ifaceOpts = append(ifaceOpts, contract.NetworkInterfaceOption{
			Name:               n.Name,
			IP:                 n.IP,
			Netmask:            cidrToNetmask(n.CIDR),
			MAC:                n.MAC,
			SuggestedPoolStart: poolStart,
			SuggestedPoolEnd:   poolEnd,
		})
	}

	return contract.RuntimeNetworkStatus{
		Mode:          m.mode,
		Interface:     m.ifaceName,
		IP:            m.serverIP,
		PoolStart:     m.poolStart,
		PoolEnd:       m.poolEnd,
		Mask:          m.mask,
		HTTPPort:      m.opts.HTTPPort,
		RootDir:       m.opts.RootDir,
		PXEEnabled:    m.pxeEnabled,
		PXEActive:     active,
		PXEState:      state,
		PXEError:      m.pxeError,
		StandbyReason: m.standbyReason,
		CLIOverridden: m.cliOverridden,
		Interfaces:    ifaceOpts,
	}
}

func (m *RuntimeNetworkManager) CurrentServerIP() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.serverIP
}

func (m *RuntimeNetworkManager) CurrentInterface() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ifaceName
}

func (m *RuntimeNetworkManager) CurrentMode() contract.DHCPMode {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mode
}

func (m *RuntimeNetworkManager) IsPXEActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pxeSvc != nil && m.pxeSvc.IsRunning()
}

func (m *RuntimeNetworkManager) buildPXEConfigLocked() (pxe.Config, context.Context, error) {
	ip4 := net.ParseIP(m.serverIP).To4()
	if ip4 == nil {
		return pxe.Config{}, nil, fmt.Errorf("địa chỉ IPv4 máy chủ không hợp lệ: %s", m.serverIP)
	}
	poolStart, poolEnd := resolveStandalonePool(ip4, m.poolStart, m.poolEnd)
	subnetMask := net.ParseIP(m.mask).To4()
	if subnetMask == nil {
		subnetMask = net.IPv4(255, 255, 255, 0)
	}
	ctx := m.runCtx
	if ctx == nil {
		ctx = context.Background()
	}

	return pxe.Config{
		Mode:          m.mode,
		ServerIP:      ip4,
		HTTPPort:      m.opts.HTTPPort,
		BootAssetsDir: m.opts.BootAssetsDir,
		PoolStart:     poolStart,
		PoolEnd:       poolEnd,
		SubnetMask:    subnetMask,
		Gateway:       ip4,
		DNS:           ip4,
		WinPEISOs:     m.opts.WinPEISOs,
	}, ctx, nil
}

func (m *RuntimeNetworkManager) stopPXE() error {
	m.mu.Lock()
	svc := m.pxeSvc
	m.pxeSvc = nil
	m.mu.Unlock()
	if svc == nil {
		return nil
	}
	return svc.Stop()
}

func resolveServerNetworkFromNICs(ipFlag, ifaceFlag string, nics []pxe.NetworkInterfaceInfo) (string, string, error) {
	ipFlag = strings.TrimSpace(ipFlag)
	ifaceFlag = strings.TrimSpace(ifaceFlag)

	if ipFlag != "" {
		if net.ParseIP(ipFlag).To4() == nil {
			return "", "", fmt.Errorf("địa chỉ IP không phải IPv4 hợp lệ: %s", ipFlag)
		}
		if ifaceFlag == "" {
			for _, nic := range nics {
				if nic.IP == ipFlag {
					ifaceFlag = nic.Name
					break
				}
			}
		}
		return ipFlag, ifaceFlag, nil
	}

	if ifaceFlag != "" {
		for _, nic := range nics {
			if nic.Name == ifaceFlag {
				return nic.IP, nic.Name, nil
			}
		}
		return "", "", fmt.Errorf("không tìm thấy card mạng IPv4 đang hoạt động tên %q", ifaceFlag)
	}

	ip, iface := pickDefaultNIC(nics)
	return ip, iface, nil
}

func pickDefaultNIC(nics []pxe.NetworkInterfaceInfo) (string, string) {
	if len(nics) > 0 {
		return nics[0].IP, nics[0].Name
	}
	return "127.0.0.1", "lo"
}

func matchesActiveNIC(nics []pxe.NetworkInterfaceInfo, ifaceName, ip string) bool {
	ip = strings.TrimSpace(ip)
	ifaceName = strings.TrimSpace(ifaceName)
	if ip == "" {
		return false
	}
	for _, n := range nics {
		if n.IP == ip && (ifaceName == "" || n.Name == ifaceName) {
			return true
		}
	}
	return false
}

func cidrToNetmask(cidr string) string {
	_, ipNet, err := net.ParseCIDR(strings.TrimSpace(cidr))
	if err != nil || ipNet == nil || len(ipNet.Mask) != 4 {
		return "255.255.255.0"
	}
	return net.IP(ipNet.Mask).String()
}

func suggestPoolForCIDR(ipStr, cidr string) (string, string) {
	ip := net.ParseIP(strings.TrimSpace(ipStr)).To4()
	_, ipNet, err := net.ParseCIDR(strings.TrimSpace(cidr))
	if err == nil && ipNet != nil && len(ipNet.Mask) == 4 && len(ipNet.IP) == 4 {
		mask := uint32(ipNet.Mask[0])<<24 | uint32(ipNet.Mask[1])<<16 | uint32(ipNet.Mask[2])<<8 | uint32(ipNet.Mask[3])
		netAddr := uint32(ipNet.IP[0])<<24 | uint32(ipNet.IP[1])<<16 | uint32(ipNet.IP[2])<<8 | uint32(ipNet.IP[3])
		bcast := netAddr | ^mask
		if bcast > netAddr+3 {
			usable := bcast - netAddr - 1
			start := netAddr + 2
			end := bcast - 1
			if usable >= 210 {
				start = netAddr + 50
				end = netAddr + 200
			} else if usable >= 20 {
				start = netAddr + 10
				end = bcast - 2
			}
			if end > bcast-1 {
				end = bcast - 1
			}
			if start <= end {
				return uint32ToIPv4(start), uint32ToIPv4(end)
			}
		}
	}
	if ip == nil {
		return "", ""
	}
	return net.IPv4(ip[0], ip[1], ip[2], 50).String(), net.IPv4(ip[0], ip[1], ip[2], 200).String()
}

func uint32ToIPv4(v uint32) string {
	return net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v)).String()
}

func nonEmptyOr(val, fallback string) string {
	if strings.TrimSpace(val) != "" {
		return strings.TrimSpace(val)
	}
	return fallback
}
