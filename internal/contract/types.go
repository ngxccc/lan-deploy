package contract

import (
	"time"
)

// Shared HTTP route prefixes and plugin paths coordinated across server and agent.
const (
	RouteImagesPrefix            = "/images/"
	RoutePluginsPrefix           = "/plugins/"
	RouteBootAssetsPrefix        = "/boot/assets/"
	RouteWinPEPrefix             = "/winpe/"
	RoutePostInstallPrefix       = "/postinstall/"
	RoutePostInstallFiles        = "/api/postinstall/files"
	RouteBootBCDPrefix           = "/boot/bcd/"
	RouteBootIPXE                = "/boot/boot.ipxe"
	RouteBootGRUB                = "/boot/grub.cfg"
	RouteBootBCDLegacy           = "/boot/bcd/legacy"
	RouteBootBCDUEFI             = "/boot/bcd/uefi"
	RouteBootWinPEUEFIPrefix     = "/boot/winpe-uefi/"
	RouteBootWinPEISOPrefix      = "/boot/winpe-iso/"
	RouteClientsRegister         = "/api/clients/register"
	RouteClientsPrefix           = "/api/clients"
	RouteMulticastStart          = "/api/multicast/start"
	RouteMulticastCancel         = "/api/multicast/cancel"
	RouteMulticastProbe          = "/api/multicast/probe"
	RouteNetProbe                = "/api/netprobe"
	RouteNetworkProbeAll         = "/api/network/probe"
	RouteLANScan                 = "/api/lan/scan"
	RouteLANFixCmd               = "/lan/fix.cmd"
	RouteRuntimeNetwork          = "/api/runtime/network"
	TeraBytePluginRelPath        = "data/custom/plugins/imagel64"
	TeraBytePluginRoute          = "/plugins/imagel64"
	TeraBytePlugin32RelPath      = "data/custom/plugins/imagel32"
	TeraBytePlugin32Route        = "/plugins/imagel32"
	TeraBytePlugin32LibsRelPath  = "data/custom/plugins/imagel32-libs.tar.gz"
	TeraBytePlugin32LibsRoute    = "/plugins/imagel32-libs.tar.gz"
	RoutePluginsDownloadTeraByte = "/api/plugins/terabyte/download"
	RoutePluginsImportTeraByte   = "/api/plugins/terabyte/import"
	TeraByteDownloadsPageURL     = "https://www.terabyteunlimited.com/downloads/"
	TeraByteDownloadURL          = "https://www.terabyteunlimited.com/downloads/ifl_en_trial_x64.zip"
	TeraByteDownload32URL        = "https://www.terabyteunlimited.com/downloads/ifl_en_trial.zip"

	// HeaderClientLogSource distinguishes Linux PXE client deploy logs from
	// Windows Post-Install logs uploaded to POST /api/clients/{id}/logs.
	HeaderClientLogSource      = "X-Log-Source"
	ClientLogSourcePXE         = "pxe"
	ClientLogSourcePostInstall = "postinstall"
)

// FirmwareMode indicates whether a client booted in Legacy BIOS or UEFI mode.
type FirmwareMode string

const (
	FirmwareLegacy FirmwareMode = "legacy"
	FirmwareUEFI   FirmwareMode = "uefi"
)

// DHCPMode determines whether the PXE server runs alongside an existing router (ProxyDHCP)
// or manages its own isolated IP pool (Standalone DHCP).
type DHCPMode string

const (
	DHCPModeProxy      DHCPMode = "proxy"
	DHCPModeStandalone DHCPMode = "standalone"
)

// EngineType identifies the disk imaging backend used to restore an image.
type EngineType string

const (
	EngineTeraByte  EngineType = "terabyte"
	EnginePartclone EngineType = "partclone"
	EngineWimlib    EngineType = "wimlib"
)

// PartitionLayoutMode controls how Clean Disk lays out NTFS partitions on the target disk.
type PartitionLayoutMode string

const (
	LayoutSplitCD PartitionLayoutMode = "split_cd" // C: = CSizeGB (e.g. 100 GiB) + D: = remaining NTFS
	LayoutFullC   PartitionLayoutMode = "full_c"   // C: expands across entire usable disk
	LayoutCustom  PartitionLayoutMode = "custom"   // 1..4 user-defined NTFS partitions (C:, D:, E:, F:)
)

// PartitionSpec defines one user-configured NTFS partition in custom layout mode.
type PartitionSpec struct {
	Label         string `json:"label"`                    // NTFS volume label (<=32 chars; defaults: Windows, Data, Apps, Backup)
	SizeGB        int    `json:"size_gb"`                  // Requested size in GiB (0 when FillRemaining is true)
	FillRemaining bool   `json:"fill_remaining,omitempty"` // Consume remaining usable disk space (last partition only)
}

// ClientLayoutOverride allows overriding the global partition layout for a specific client before approval.
type ClientLayoutOverride struct {
	LayoutMode       PartitionLayoutMode `json:"layout_mode"`
	CSizeGB          int                 `json:"c_size_gb,omitempty"`
	CustomPartitions []PartitionSpec     `json:"custom_partitions,omitempty"`
}

// ClientState tracks the lifecycle of a PXE-booted client machine.
type ClientState string

const (
	StatePendingApproval ClientState = "pending_approval"
	StateQueued          ClientState = "queued"
	StateDeploying       ClientState = "deploying"
	StatePostDeploy      ClientState = "post_deploy"
	StatePostInstall     ClientState = "post_install"
	StateCompleted       ClientState = "completed"
	StateFailed          ClientState = "failed"
	StateRejected        ClientState = "rejected"
)

// PostAction defines what the client should do after a successful deployment.
type PostAction string

const (
	PostActionReboot   PostAction = "reboot"
	PostActionShutdown PostAction = "shutdown"
	PostActionIdle     PostAction = "idle"
)

// AgentMode distinguishes normal PXE deployment clients from protected WIM capture clients.
type AgentMode string

const (
	AgentModeDeploy  AgentMode = "deploy"
	AgentModeCapture AgentMode = "capture"
)

// PostInstallHook chooses how Windows triggers the first-boot post-install runner.
type PostInstallHook string

const (
	PostInstallHookRunOnce       PostInstallHook = "runonce"
	PostInstallHookSetupComplete PostInstallHook = "setupcomplete"
)

// ModelDriverRule maps a client DMI product_name pattern to a driver pack under custom/postinstall/drivers/.
type ModelDriverRule struct {
	ModelPattern string `json:"model_pattern"` // case-insensitive exact or substring match on DMI product_name
	DriverPack   string `json:"driver_pack"`   // folder or .zip under custom/postinstall/drivers/
}

// PostInstallConfig controls Windows first-boot driver, tool, and script automation.
type PostInstallConfig struct {
	Enabled          bool              `json:"enabled"`
	Hook             PostInstallHook   `json:"hook"`                         // runonce (default) or setupcomplete
	NICDriverPack    string            `json:"nic_driver_pack,omitempty"`    // .zip under custom/postinstall/drivers/ staged offline onto C:
	DriverPack       string            `json:"driver_pack,omitempty"`        // default folder or .zip under custom/postinstall/drivers/ fetched via HTTP in Windows
	DriverModelRules []ModelDriverRule `json:"driver_model_rules,omitempty"` // optional DMI product_name -> driver_pack overrides
	OnlineDrivers    bool              `json:"online_drivers,omitempty"`     // auto-detect hardware & install drivers via Windows Update (temporary wuauserv resume, falls back to local pack/SDIO if stripped)
	DriverTool       string            `json:"driver_tool,omitempty"`        // folder or .zip under custom/postinstall/tools/ (e.g. SDIO) fetched via HTTP in Windows
	Scripts          []string          `json:"scripts,omitempty"`            // ordered filenames under custom/postinstall/scripts/ (.msi, .ps1, .cmd, .bat)
	WingetPackages   []string          `json:"winget_packages,omitempty"`    // ordered winget package IDs (e.g. Google.Chrome) installed silently online
	OnlineInstallers []OnlineInstaller `json:"online_installers,omitempty"`  // direct HTTP/HTTPS .msi/.exe silent installers (works on stripped Win Lite without Store/winget)
	BuiltinTasks     []string          `json:"builtin_tasks,omitempty"`      // ordered native Go task IDs executed inside lan-deploy.exe postinstall
	Office365        *Office365Config  `json:"office365,omitempty"`          // optional Office 365 / Office Suite LAN deployment via ODT
	SkipOOBE         bool              `json:"skip_oobe,omitempty"`          // inject C:\Windows\Panther\unattend.xml to bypass Windows OOBE & disable OOBE privacy/telemetry
	OOBEUsername     string            `json:"oobe_username,omitempty"`      // local Administrator username created by unattend.xml (default: Admin)
	InstallWinAgent  bool              `json:"install_win_agent,omitempty"`  // opt-in: install LanDeployAgent Windows service after post-install (default false)
	WinAgentToken    string            `json:"win_agent_token,omitempty"`    // runtime-only cluster token injected into DeployTask when InstallWinAgent is true
	RebootAfter      bool              `json:"reboot_after"`
	KeepStagedFiles  bool              `json:"keep_staged_files"`
}

// PostInstallItem describes a single driver pack, tool pack, or script discovered under postinstall/.
type PostInstallItem struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"` // drivers, tools, scripts
	IsArchive bool   `json:"is_archive"`
	SizeBytes int64  `json:"size_bytes"`
	Available bool   `json:"available"`
	Notes     string `json:"notes,omitempty"`
}

// PostInstallCatalog summarizes locally staged Windows post-install assets on the server.
type PostInstallCatalog struct {
	Drivers       []PostInstallItem  `json:"drivers"`
	Tools         []PostInstallItem  `json:"tools"`
	Scripts       []PostInstallItem  `json:"scripts"`
	BuiltinTasks  []BuiltinTaskSpec  `json:"builtin_tasks"`
	WingetPresets []WingetPresetSpec `json:"winget_presets"`
}

// DiskPartitionInfo describes an existing partition currently present on a detected disk.
type DiskPartitionInfo struct {
	Path      string `json:"path"`              // e.g. /dev/sda1, /dev/nvme0n1p3
	SizeBytes uint64 `json:"size_bytes"`        // partition size in bytes
	FSType    string `json:"fs_type,omitempty"` // e.g. ntfs, vfat, ext4
	Label     string `json:"label,omitempty"`   // existing volume label
}

// DiskInfo describes a single storage device detected on a client.
type DiskInfo struct {
	Path       string              `json:"path"`                 // e.g. /dev/sda, /dev/nvme0n1
	Model      string              `json:"model"`                // e.g. WDC WD2500AAKX
	Serial     string              `json:"serial,omitempty"`     // drive serial number
	SizeBytes  uint64              `json:"size_bytes"`           // total capacity in bytes
	Transport  string              `json:"transport"`            // sata, nvme, usb, virtio, scsi
	MediaType  string              `json:"media_type,omitempty"` // ssd, hdd, unknown
	Removable  bool                `json:"removable"`            // true for USB flash / SD cards (locked by default)
	PartTable  string              `json:"part_table"`           // mbr, gpt, unknown
	Partitions []DiskPartitionInfo `json:"partitions,omitempty"` // existing partitions discovered on boot
}

// GPUInfo describes a PCI display controller detected on the client.
type GPUInfo struct {
	VendorID string `json:"vendor_id,omitempty"` // 4-hex lowercase PCI vendor ID
	DeviceID string `json:"device_id,omitempty"` // 4-hex lowercase PCI device ID
	Name     string `json:"name,omitempty"`      // human-readable GPU name resolved server-side
}

// NICInfo describes the client's active boot network interface.
type NICInfo struct {
	Name       string `json:"name,omitempty"`        // e.g. eth0, enp3s0
	SpeedMbps  int    `json:"speed_mbps,omitempty"`  // negotiated link speed in Mbps (e.g. 1000)
	Duplex     string `json:"duplex,omitempty"`      // full, half, or empty if unknown
	MTU        int    `json:"mtu,omitempty"`         // interface MTU (typically 1500)
	LinkUp     bool   `json:"link_up,omitempty"`     // carrier / operstate up
	IsWireless bool   `json:"is_wireless,omitempty"` // true for Wi-Fi adapters
	Driver     string `json:"driver,omitempty"`      // kernel driver name (e.g. r8169, e1000e)
	RXErrors   uint64 `json:"rx_errors,omitempty"`
	TXErrors   uint64 `json:"tx_errors,omitempty"`
	RXDropped  uint64 `json:"rx_dropped,omitempty"`
	TXDropped  uint64 `json:"tx_dropped,omitempty"`
}

// ClientNetworkProbe stores active RTT and HTTP burst throughput measurements for a client.
type ClientNetworkProbe struct {
	MeasuredAt     time.Time `json:"measured_at,omitempty"`
	RTTMs          float64   `json:"rtt_ms,omitempty"`
	ThroughputMbps float64   `json:"throughput_mbps,omitempty"`
	ProbeBytes     int64     `json:"probe_bytes,omitempty"`
	Error          string    `json:"error,omitempty"`
}

// NetworkProbeDirective instructs an idle pending client to run a lightweight active network probe.
type NetworkProbeDirective struct {
	Type      string         `json:"type"` // "http" or "multicast"
	ProbeID   string         `json:"probe_id"`
	URL       string         `json:"url,omitempty"`
	Bytes     int64          `json:"bytes,omitempty"`
	Multicast *MulticastTask `json:"multicast,omitempty"`
}

// ServerNetworkInfo reports the server's active deployment NIC health and link attributes.
type ServerNetworkInfo struct {
	InterfaceName string `json:"interface_name,omitempty"`
	IP            string `json:"ip,omitempty"`
	SpeedMbps     int    `json:"speed_mbps,omitempty"`
	Duplex        string `json:"duplex,omitempty"`
	MTU           int    `json:"mtu,omitempty"`
	LinkUp        bool   `json:"link_up,omitempty"`
	IsWireless    bool   `json:"is_wireless,omitempty"`
	Driver        string `json:"driver,omitempty"`
	RXErrors      uint64 `json:"rx_errors,omitempty"`
	TXErrors      uint64 `json:"tx_errors,omitempty"`
	RXDropped     uint64 `json:"rx_dropped,omitempty"`
	TXDropped     uint64 `json:"tx_dropped,omitempty"`
}

// MulticastProbeClientResult records one client's outcome in a multicast mini-burst readiness check.
type MulticastProbeClientResult struct {
	ProbeID         string  `json:"probe_id,omitempty"`
	ClientID        string  `json:"client_id"`
	DisplayName     string  `json:"display_name,omitempty"`
	LinkSpeedMbps   int     `json:"link_speed_mbps,omitempty"`
	PacketsSent     int     `json:"packets_sent,omitempty"`
	PacketsReceived int     `json:"packets_received,omitempty"`
	NackChunks      int     `json:"nack_chunks,omitempty"`
	LossPercent     float64 `json:"loss_percent"`
	ThroughputMbps  float64 `json:"throughput_mbps,omitempty"`
	RTTMs           float64 `json:"rtt_ms,omitempty"`
	Status          string  `json:"status,omitempty"` // good, degraded, unsupported
	Error           string  `json:"error,omitempty"`
}

// MulticastProbeReport summarizes server static socket readiness and the latest mini-burst test.
type MulticastProbeReport struct {
	Status            string                       `json:"status"` // unknown, running, good, degraded, unsupported
	SocketOK          bool                         `json:"socket_ok"`
	SocketError       string                       `json:"socket_error,omitempty"`
	CheckedAt         *time.Time                   `json:"checked_at,omitempty"`
	Summary           string                       `json:"summary,omitempty"`
	Recommendation    string                       `json:"recommendation,omitempty"`
	TotalClients      int                          `json:"total_clients,omitempty"`
	ReachableClients  int                          `json:"reachable_clients,omitempty"`
	AvgLossPercent    float64                      `json:"avg_loss_percent,omitempty"`
	MinThroughputMbps float64                      `json:"min_throughput_mbps,omitempty"`
	Clients           []MulticastProbeClientResult `json:"clients,omitempty"`
}

// NetworkAlert represents a prioritized, actionable network health warning for operators.
type NetworkAlert struct {
	Severity   string `json:"severity"` // error, warn, info
	Code       string `json:"code"`
	ClientID   string `json:"client_id,omitempty"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion,omitempty"`
}

// NetworkHealthSnapshot carries live server/LAN telemetry, auto-tune status, multicast readiness, and alerts.
type NetworkHealthSnapshot struct {
	Server                    ServerNetworkInfo    `json:"server"`
	AutoTuneEnabled           bool                 `json:"auto_tune_enabled"`
	TotalThroughputMBps       float64              `json:"total_throughput_mbps"`
	LinkUtilizationPct        float64              `json:"link_utilization_pct"`
	ConcurrencyThrottled      bool                 `json:"concurrency_throttled,omitempty"`
	ConcurrencyThrottleReason string               `json:"concurrency_throttle_reason,omitempty"`
	ActiveProbeClientID       string               `json:"active_probe_client_id,omitempty"`
	MulticastProbe            MulticastProbeReport `json:"multicast_probe"`
	Alerts                    []NetworkAlert       `json:"alerts"`
}

// MachineIdentity is a persistent, human-readable server-side record keyed by canonical MAC.
type MachineIdentity struct {
	Label           string    `json:"label,omitempty"`            // display name / desk label (<=64 chars)
	DefaultHostname string    `json:"default_hostname,omitempty"` // optional NetBIOS Windows ComputerName (<=15 chars)
	Notes           string    `json:"notes,omitempty"`            // optional admin note
	UpdatedAt       time.Time `json:"updated_at,omitempty"`
}

// CapturePartition describes a Windows/NTFS/BitLocker partition discovered read-only in capture mode.
type CapturePartition struct {
	Path       string `json:"path"`
	FSType     string `json:"fs_type,omitempty"`
	Size       string `json:"size,omitempty"`
	Label      string `json:"label,omitempty"`
	HasKernel  bool   `json:"has_kernel,omitempty"`
	BitLocker  bool   `json:"bitlocker,omitempty"`
	Hibernated bool   `json:"hibernated,omitempty"`
}

// ClientRegistration is sent by the Linux client agent upon boot.
type ClientRegistration struct {
	MAC               string             `json:"mac"`
	IP                string             `json:"ip"`
	Model             string             `json:"model"`                       // from DMI product_name (e.g. HP Compaq 6000 Pro AiO)
	Vendor            string             `json:"vendor"`                      // from DMI sys_vendor
	Serial            string             `json:"serial"`                      // from DMI product_serial
	AssetTag          string             `json:"asset_tag,omitempty"`         // from DMI chassis_asset_tag
	BoardVendor       string             `json:"board_vendor,omitempty"`      // from DMI board_vendor
	BoardName         string             `json:"board_name,omitempty"`        // from DMI board_name
	BIOSVersion       string             `json:"bios_version,omitempty"`      // from DMI bios_version
	CPUModel          string             `json:"cpu_model,omitempty"`         // from /proc/cpuinfo
	CPUCores          int                `json:"cpu_cores,omitempty"`         // physical cores
	CPUThreads        int                `json:"cpu_threads,omitempty"`       // logical CPU threads
	CPUHasAVX         *bool              `json:"cpu_has_avx,omitempty"`       // true when /proc/cpuinfo flags contain avx
	GPUs              []GPUInfo          `json:"gpus,omitempty"`              // PCI VGA/3D controllers
	NIC               *NICInfo           `json:"nic,omitempty"`               // active boot NIC details
	ExistingHostname  string             `json:"existing_hostname,omitempty"` // read-only probe from existing Windows SYSTEM hive
	RAMBytes          uint64             `json:"ram_bytes"`
	Firmware          FirmwareMode       `json:"firmware"`
	SecureBoot        bool               `json:"secure_boot"`
	CIFSSupported     bool               `json:"cifs_supported,omitempty"` // true when Linux kernel /proc/filesystems supports cifs
	Arch              string             `json:"arch"`                     // amd64, 386
	Mode              AgentMode          `json:"mode,omitempty"`
	CapturePartitions []CapturePartition `json:"capture_partitions,omitempty"`
	Disks             []DiskInfo         `json:"disks"`
}

// ImageFile describes a deployable disk/partition image discovered in images/.
type ImageFile struct {
	Name        string     `json:"name"` // relative filename e.g. NVT.TBI
	SizeBytes   int64      `json:"size_bytes"`
	Engine      EngineType `json:"engine"`       // terabyte, partclone, wimlib
	EngineReady bool       `json:"engine_ready"` // true if required plugin/tool is present
	ModTime     time.Time  `json:"mod_time"`
}

// DeployConfig holds the active deployment settings selected on the Web UI.
type DeployConfig struct {
	ImageName           string                `json:"image_name"`
	Engine              EngineType            `json:"engine"`
	LayoutMode          PartitionLayoutMode   `json:"layout_mode"`
	CSizeGB             int                   `json:"c_size_gb"`                   // default 100
	CustomPartitions    []PartitionSpec       `json:"custom_partitions,omitempty"` // used when LayoutMode == custom
	AllowScaleDown      bool                  `json:"allow_scale_down"`            // auto scale/resize for 120GB SSDs
	MaxConcurrency      int                   `json:"max_concurrency"`             // Smart Concurrency Queue slots (default 4)
	AutoApprove         bool                  `json:"auto_approve"`                // ONLY allowed when DHCPMode == standalone
	SyncRTC             bool                  `json:"sync_rtc"`                    // sync server clock to client RTC
	AssignHostname      bool                  `json:"assign_hostname"`             // patch Windows ComputerName offline
	HostnamePrefix      string                `json:"hostname_prefix"`             // e.g. "PC-"
	HostnameStartNum    int                   `json:"hostname_start_num"`          // e.g. 1 -> PC-01
	PostAction          PostAction            `json:"post_action"`                 // reboot, shutdown, idle
	TBIImagePartID      string                `json:"tbi_image_part_id"`           // e.g. "0x1" for single-partition C: .tbi
	SMBShareURL         string                `json:"smb_share_url"`               // optional SMB share path if used instead of HTTP
	SMBUsername         string                `json:"smb_username,omitempty"`      // optional SMB username (supports DOMAIN\user)
	SMBPassword         string                `json:"smb_password,omitempty"`      // optional SMB password (masked in API snapshots)
	HasSMBPassword      bool                  `json:"has_smb_password,omitempty"`  // read-only indicator in API/SSE snapshots
	ClearSMBPassword    bool                  `json:"clear_smb_password,omitempty"`
	MulticastEnabled    bool                  `json:"multicast_enabled"`               // use built-in native Go multicast wave delivery
	MulticastMinClients int                   `json:"multicast_min_clients"`           // minimum queued clients to auto-start a wave (default 2)
	MulticastWaitSec    int                   `json:"multicast_wait_sec"`              // max seconds sender waits for late joiners (default 30)
	MulticastPortBase   int                   `json:"multicast_port_base"`             // even UDP port base for native multicast (default 9000)
	MulticastMaxBitrate string                `json:"multicast_max_bitrate,omitempty"` // optional rate cap e.g. "80m" or "800m"
	NetworkAutoTune     bool                  `json:"network_auto_tune"`               // enable AIMD multicast pacing & smart unicast concurrency throttle (default true)
	PostInstall         PostInstallConfig     `json:"post_install"`                    // optional Windows first-boot driver/tool/script runner
	Network             *RuntimeNetworkConfig `json:"network,omitempty"`               // persisted server NIC/DHCP/PXE runtime settings
	AgentToken          string                `json:"agent_token,omitempty"`           // shared cluster token for Windows Lab Agents
	AdminPINHash        string                `json:"admin_pin_hash,omitempty"`        // salted SHA-256 hash of Admin PIN for LAN Web UI login
	AdminPIN            string                `json:"admin_pin,omitempty"`             // write-only plaintext Admin PIN accepted by POST/PUT /api/config
	HasAdminPIN         bool                  `json:"has_admin_pin,omitempty"`         // read-only indicator in masked config responses
}

// DefaultDeployConfig returns safe, production defaults aligned with the Final Decision Spec.
func DefaultDeployConfig() DeployConfig {
	return DeployConfig{
		Engine:              EngineTeraByte,
		LayoutMode:          LayoutSplitCD,
		CSizeGB:             100,
		AllowScaleDown:      true,
		MaxConcurrency:      4,
		AutoApprove:         false,
		SyncRTC:             true,
		AssignHostname:      true,
		HostnamePrefix:      "PC-",
		HostnameStartNum:    1,
		PostAction:          PostActionReboot,
		TBIImagePartID:      "",
		MulticastMinClients: 2,
		MulticastWaitSec:    30,
		MulticastPortBase:   9000,
		NetworkAutoTune:     true,
		PostInstall: PostInstallConfig{
			Enabled:         false,
			Hook:            PostInstallHookRunOnce,
			RebootAfter:     false,
			KeepStagedFiles: false,
		},
	}
}

// DeployTask is the concrete assignment returned to a client agent once approved and granted a queue slot.
type DeployTask struct {
	TaskID             string              `json:"task_id"`
	ImageURL           string              `json:"image_url"`
	ImageName          string              `json:"image_name"`
	ImageSizeBytes     int64               `json:"image_size_bytes"`
	Engine             EngineType          `json:"engine"`
	PluginURL          string              `json:"plugin_url,omitempty"` // e.g. /plugins/imagel64 or /plugins/imagel32
	TargetDisk         string              `json:"target_disk"`          // e.g. /dev/sda
	AllowRemovableDisk bool                `json:"allow_removable_disk,omitempty"`
	Firmware           FirmwareMode        `json:"firmware"`
	LayoutMode         PartitionLayoutMode `json:"layout_mode"`
	CSizeGB            int                 `json:"c_size_gb"`
	CustomPartitions   []PartitionSpec     `json:"custom_partitions,omitempty"`
	AllowScaleDown     bool                `json:"allow_scale_down"`
	TBIImagePartID     string              `json:"tbi_image_part_id"`
	SyncRTC            bool                `json:"sync_rtc"`
	AssignedHostname   string              `json:"assigned_hostname,omitempty"`
	PostAction         PostAction          `json:"post_action"`
	BCDTemplateURL     string              `json:"bcd_template_url,omitempty"`
	SMBShareURL        string              `json:"smb_share_url,omitempty"`
	SMBUsername        string              `json:"smb_username,omitempty"`
	SMBPassword        string              `json:"smb_password,omitempty"`
	Multicast          *MulticastTask      `json:"multicast,omitempty"`
	PostInstall        PostInstallConfig   `json:"post_install"`
}

// MulticastTask carries built-in native Go multicast wave parameters dispatched to all clients in a batch.
type MulticastTask struct {
	SessionID      string `json:"session_id"`
	ServerIP       string `json:"server_ip"`
	GroupAddr      string `json:"group_addr,omitempty"`
	PortBase       int    `json:"port_base"`
	StreamToEngine bool   `json:"stream_to_engine"` // true for partclone direct pipe; false for seekable .tbi/.wim/.esd
}

// ClientStatus represents the server's live state for a registered client.
type ClientStatus struct {
	ID                      string                `json:"id"`
	DisplayName             string                `json:"display_name,omitempty"`
	MachineLabel            string                `json:"machine_label,omitempty"`
	DefaultHostname         string                `json:"default_hostname,omitempty"`
	MachineNotes            string                `json:"machine_notes,omitempty"`
	ShortCode               string                `json:"short_code,omitempty"`
	Registration            ClientRegistration    `json:"registration"`
	State                   ClientState           `json:"state"`
	TargetDisk              string                `json:"target_disk"`
	AllowRemovableDisk      bool                  `json:"allow_removable_disk,omitempty"`
	LayoutOverride          *ClientLayoutOverride `json:"layout_override,omitempty"`
	CapacityError           string                `json:"capacity_error,omitempty"`
	UsableDiskGiB           float64               `json:"usable_disk_gib,omitempty"`
	AssignedHostname        string                `json:"assigned_hostname"`
	QueuePosition           int                   `json:"queue_position"` // 0 if not queued, 1..N when waiting
	ProgressPercent         float64               `json:"progress_percent"`
	SpeedMBps               float64               `json:"speed_mbps"`
	CurrentStep             string                `json:"current_step"`
	ErrorMessage            string                `json:"error_message,omitempty"`
	Warnings                []string              `json:"warnings,omitempty"`
	NetworkProbe            *ClientNetworkProbe   `json:"network_probe,omitempty"`
	NetworkWarnings         []string              `json:"network_warnings,omitempty"`
	Bottleneck              string                `json:"bottleneck,omitempty"` // "", "network", "disk"
	ForceUnicast            bool                  `json:"force_unicast,omitempty"`
	MulticastKicked         bool                  `json:"multicast_kicked,omitempty"`
	FirstSeen               time.Time             `json:"first_seen"`
	LastSeen                time.Time             `json:"last_seen"`
	StartedAt               *time.Time            `json:"started_at,omitempty"`
	FinishedAt              *time.Time            `json:"finished_at,omitempty"`
	CaptureOutputName       string                `json:"capture_output_name,omitempty"`
	TBIPartitions           []TBIImagePartition   `json:"tbi_partitions,omitempty"`
	HasPostInstallLog       bool                  `json:"has_postinstall_log,omitempty"`
	PostInstallLogUpdatedAt *time.Time            `json:"postinstall_log_updated_at,omitempty"`
}

// ApproveClientRequest carries per-client approval parameters sent by the Web UI.
type ApproveClientRequest struct {
	TargetDisk         string                `json:"target_disk,omitempty"`
	Hostname           string                `json:"hostname,omitempty"`
	AllowRemovableDisk bool                  `json:"allow_removable_disk,omitempty"`
	LayoutOverride     *ClientLayoutOverride `json:"layout_override,omitempty"`
	ForceUnicast       bool                  `json:"force_unicast,omitempty"`
}

// ApproveAllResult reports partial-approve outcomes when approving all pending clients.
type ApproveAllResult struct {
	Approved       int               `json:"approved"`
	Skipped        int               `json:"skipped"`
	SkippedReasons map[string]string `json:"skipped_reasons,omitempty"`
}

// ClientLogResponse is returned by GET /api/clients/{id}/logs for on-demand Web UI inspection.
type ClientLogResponse struct {
	ClientID  string    `json:"client_id"`
	Log       string    `json:"log"`
	SizeBytes int       `json:"size_bytes"`
	Truncated bool      `json:"truncated"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ProgressUpdate is sent periodically by the client agent to the server.
type ProgressUpdate struct {
	ClientID        string      `json:"client_id"`
	State           ClientState `json:"state"`
	ProgressPercent float64     `json:"progress_percent"`
	SpeedMBps       float64     `json:"speed_mbps"`
	CurrentStep     string      `json:"current_step"`
	ErrorMessage    string      `json:"error_message,omitempty"`
	NIC             *NICInfo    `json:"nic,omitempty"`
}

// StartCaptureRequest carries operator parameters for POST /api/clients/{id}/capture.
type StartCaptureRequest struct {
	OutputName      string     `json:"output_name"`
	ImageName       string     `json:"image_name,omitempty"`
	Engine          EngineType `json:"engine,omitempty"` // wimlib (default) or terabyte (.tbi, requires custom/plugins/imagel64 or imagel32)
	SourcePartition string     `json:"source_partition,omitempty"`
	Compression     string     `json:"compression,omitempty"`
	PostAction      PostAction `json:"post_action,omitempty"`
}

// CaptureTask instructs a lan_mode=capture PXE agent to capture a Windows NTFS partition to .wim/.esd/.tbi over SMB.
type CaptureTask struct {
	TaskID          string     `json:"task_id"`
	Engine          EngineType `json:"engine,omitempty"`
	PluginURL       string     `json:"plugin_url,omitempty"`
	SourcePartition string     `json:"source_partition,omitempty"`
	OutputName      string     `json:"output_name"`
	ImageName       string     `json:"image_name,omitempty"`
	Compression     string     `json:"compression"`
	CaptureSMBURL   string     `json:"capture_smb_url"`
	CaptureSMBUser  string     `json:"capture_smb_user,omitempty"`
	CaptureSMBPass  string     `json:"capture_smb_pass,omitempty"`
	StreamUploadURL string     `json:"stream_upload_url,omitempty"`
	PostAction      PostAction `json:"post_action"`
}

// TBIImagePartition describes a partition discovered inside a TeraByte .tbi image via `imagel --L --ALL`.
type TBIImagePartition struct {
	ID      string `json:"id"`
	Label   string `json:"label,omitempty"`
	FSType  string `json:"fs_type,omitempty"`
	Size    string `json:"size,omitempty"`
	RawLine string `json:"raw_line,omitempty"`
}

// PollResponse is returned to the client agent when polling for approval and queue slot.
type PollResponse struct {
	State             ClientState            `json:"state"`
	QueuePosition     int                    `json:"queue_position"`
	ServerUnixTime    int64                  `json:"server_unix_time"`
	Task              *DeployTask            `json:"task,omitempty"`
	CaptureTask       *CaptureTask           `json:"capture_task,omitempty"`
	ProbeRequest      *NetworkProbeDirective `json:"probe_request,omitempty"`
	PowerAction       PostAction             `json:"power_action,omitempty"`
	TBISelectedPartID string                 `json:"tbi_selected_part_id,omitempty"`
}

// PluginStatus reports whether an external plugin binary is installed on the server.
type PluginStatus struct {
	Engine      EngineType `json:"engine"`
	DisplayName string     `json:"display_name"`
	Available   bool       `json:"available"`
	BinaryPath  string     `json:"binary_path,omitempty"`
	Notes       string     `json:"notes"`
}

// ServerSnapshot is pushed to the Web UI via REST and SSE.
type ServerSnapshot struct {
	Rev             uint64                `json:"rev"`
	DHCPMode        DHCPMode              `json:"dhcp_mode"`
	ServerIP        string                `json:"server_ip"`
	InterfaceName   string                `json:"interface_name"`
	HTTPPort        int                   `json:"http_port"`
	PXEActive       bool                  `json:"pxe_active"`
	Config          DeployConfig          `json:"config"`
	Images          []ImageFile           `json:"images"`
	WinPEISOs       []string              `json:"winpe_isos"`
	Plugins         []PluginStatus        `json:"plugins"`
	PostInstall     PostInstallCatalog    `json:"post_install"`
	Office365       *Office365Status      `json:"office365,omitempty"`
	WindowsRunner   RunnerArtifactMeta    `json:"windows_runner"`
	Clients         []ClientStatus        `json:"clients"`
	ActiveSlots     int                   `json:"active_slots"`
	MaxSlots        int                   `json:"max_slots"`
	SMBDetection    SMBDetectionInfo      `json:"smb_detection"`
	Multicast       MulticastStatus       `json:"multicast"`
	Network         NetworkHealthSnapshot `json:"network"`
	LANScan         *LANScanReport        `json:"lan_scan,omitempty"`
	RuntimeNetwork  *RuntimeNetworkStatus `json:"runtime_network,omitempty"`
	WinAgents       []WinAgentStatus      `json:"win_agents,omitempty"`
	WinAgent        *WinAgentServerInfo   `json:"win_agent,omitempty"`
	ServerUpdate    *ServerUpdateStatus   `json:"server_update,omitempty"`
	ConfigPersisted bool                  `json:"config_persisted,omitempty"`
	ConfigRestored  bool                  `json:"config_restored,omitempty"`
	ServerTime      time.Time             `json:"server_time"`
}

// ClientDelta is a compact incremental SSE update carrying only changed/removed clients
// and changed fast-moving top-level fields relative to BaseRev.
type ClientDelta struct {
	BaseRev     uint64                 `json:"base_rev"`
	Rev         uint64                 `json:"rev"`
	Clients     []ClientStatus         `json:"clients,omitempty"`
	RemovedIDs  []string               `json:"removed_ids,omitempty"`
	ActiveSlots *int                   `json:"active_slots,omitempty"`
	MaxSlots    *int                   `json:"max_slots,omitempty"`
	Multicast   *MulticastStatus       `json:"multicast,omitempty"`
	Network     *NetworkHealthSnapshot `json:"network,omitempty"`
	ServerTime  time.Time              `json:"server_time"`
}

// SMBDetectionInfo reports any locally shared SMB folder covering images/ and captures/ plus a ready-to-use setup command.
type SMBDetectionInfo struct {
	DetectedURL         string `json:"detected_url,omitempty"`
	SuggestedURL        string `json:"suggested_url,omitempty"`
	ShareName           string `json:"share_name,omitempty"`
	ImagesDir           string `json:"images_dir,omitempty"`
	SetupCommand        string `json:"setup_command,omitempty"`
	CapturesDetectedURL string `json:"captures_detected_url,omitempty"`
	CapturesDir         string `json:"captures_dir,omitempty"`
}

// MulticastStatus reports built-in native Go multicast availability and active/waiting wave state.
type MulticastStatus struct {
	Available          bool    `json:"available"`
	BinaryPath         string  `json:"binary_path,omitempty"`
	Notes              string  `json:"notes,omitempty"`
	Active             bool    `json:"active"`
	SessionID          string  `json:"session_id,omitempty"`
	ImageName          string  `json:"image_name,omitempty"`
	WaitingClients     int     `json:"waiting_clients"`
	ActiveClients      int     `json:"active_clients"`
	PortBase           int     `json:"port_base,omitempty"`
	LastError          string  `json:"last_error,omitempty"`
	SpeedMBps          float64 `json:"speed_mbps,omitempty"`
	TargetBitrateMbps  float64 `json:"target_bitrate_mbps,omitempty"`
	CeilingBitrateMbps float64 `json:"ceiling_bitrate_mbps,omitempty"`
	AdaptiveEnabled    bool    `json:"adaptive_enabled,omitempty"`
	RetransmitRatePct  float64 `json:"retransmit_rate_pct,omitempty"`
	Retransmissions    int64   `json:"retransmissions,omitempty"`
	BytesSent          int64   `json:"bytes_sent,omitempty"`
	TotalBytes         int64   `json:"total_bytes,omitempty"`
	EvictedClients     int     `json:"evicted_clients,omitempty"`
	TopNackClientID    string  `json:"top_nack_client_id,omitempty"`
	TopNackClientName  string  `json:"top_nack_client_name,omitempty"`
	TopNackCount       int64   `json:"top_nack_count,omitempty"`
}

// LANScanHost represents a single machine discovered on the local LAN subnet via ARP/ping/port scan.
type LANScanHost struct {
	IP                string      `json:"ip"`
	MAC               string      `json:"mac,omitempty"`
	Hostname          string      `json:"hostname,omitempty"`
	KnownName         string      `json:"known_name,omitempty"`
	KnownModel        string      `json:"known_model,omitempty"`
	KnownPXEState     ClientState `json:"known_pxe_state,omitempty"`
	PingOK            bool        `json:"ping_ok"`
	PingRTTMs         float64     `json:"ping_rtt_ms,omitempty"`
	SMBOpen           bool        `json:"smb_open"`
	RDPOpen           bool        `json:"rdp_open"`
	FirewallSuspected bool        `json:"firewall_suspected,omitempty"`
	IsServer          bool        `json:"is_server,omitempty"`
}

// LANScanReport summarizes the latest local subnet scan across powered-on lab machines.
type LANScanReport struct {
	Scanning               bool          `json:"scanning"`
	Subnet                 string        `json:"subnet,omitempty"`
	ScannedHosts           int           `json:"scanned_hosts"`
	OnlineCount            int           `json:"online_count"`
	KnownCount             int           `json:"known_count"`
	FirewallSuspectedCount int           `json:"firewall_suspected_count"`
	StartedAt              *time.Time    `json:"started_at,omitempty"`
	CompletedAt            *time.Time    `json:"completed_at,omitempty"`
	Error                  string        `json:"error,omitempty"`
	FixCmdURL              string        `json:"fix_cmd_url,omitempty"`
	Hosts                  []LANScanHost `json:"hosts"`
}

// RuntimeNetworkConfig stores persisted server NIC, DHCP mode, pool, and PXE toggle settings in config.json.
type RuntimeNetworkConfig struct {
	Mode       DHCPMode `json:"mode,omitempty"`
	Interface  string   `json:"interface,omitempty"`
	IP         string   `json:"ip,omitempty"`
	PoolStart  string   `json:"pool_start,omitempty"`
	PoolEnd    string   `json:"pool_end,omitempty"`
	Mask       string   `json:"mask,omitempty"`
	PXEEnabled *bool    `json:"pxe_enabled,omitempty"`
}

// NetworkInterfaceOption describes an active IPv4 NIC selectable on the Control Server.
type NetworkInterfaceOption struct {
	Name               string `json:"name"`
	IP                 string `json:"ip"`
	Netmask            string `json:"netmask,omitempty"`
	MAC                string `json:"mac,omitempty"`
	SuggestedPoolStart string `json:"suggested_pool_start,omitempty"`
	SuggestedPoolEnd   string `json:"suggested_pool_end,omitempty"`
}

// RuntimeNetworkStatus reports live server NIC, DHCP/PXE state, and available interfaces for Web UI control.
type RuntimeNetworkStatus struct {
	Mode          DHCPMode                 `json:"mode"`
	Interface     string                   `json:"interface"`
	IP            string                   `json:"ip"`
	PoolStart     string                   `json:"pool_start,omitempty"`
	PoolEnd       string                   `json:"pool_end,omitempty"`
	Mask          string                   `json:"mask,omitempty"`
	HTTPPort      int                      `json:"http_port"`
	RootDir       string                   `json:"root_dir,omitempty"`
	PXEEnabled    bool                     `json:"pxe_enabled"`
	PXEActive     bool                     `json:"pxe_active"`
	PXEState      string                   `json:"pxe_state"` // "running", "standby", "disabled", "error"
	PXEError      string                   `json:"pxe_error,omitempty"`
	StandbyReason string                   `json:"standby_reason,omitempty"`
	CLIOverridden bool                     `json:"cli_overridden,omitempty"`
	Busy          bool                     `json:"busy,omitempty"`
	BusyReason    string                   `json:"busy_reason,omitempty"`
	Interfaces    []NetworkInterfaceOption `json:"interfaces"`
}

// RuntimeNetworkUpdateRequest is sent by POST /api/runtime/network to hot-restart PXE/NIC settings.
type RuntimeNetworkUpdateRequest struct {
	Mode       DHCPMode `json:"mode"`
	Interface  string   `json:"interface"`
	IP         string   `json:"ip"`
	PoolStart  string   `json:"pool_start"`
	PoolEnd    string   `json:"pool_end"`
	Mask       string   `json:"mask"`
	PXEEnabled bool     `json:"pxe_enabled"`
	Persist    *bool    `json:"persist,omitempty"`
}

// ServerUpdateComponent describes one tracked release artifact (server binary or PXE boot asset).
type ServerUpdateComponent struct {
	Name            string `json:"name"`
	TargetRelPath   string `json:"target_rel_path,omitempty"`
	SizeBytes       int64  `json:"size_bytes,omitempty"`
	LocalSHA256     string `json:"local_sha256,omitempty"`
	RemoteSHA256    string `json:"remote_sha256,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	Updated         bool   `json:"updated,omitempty"`
	MissingLocally  bool   `json:"missing_locally,omitempty"`
}

// ServerUpdateStatus reports the server's self-update check and apply state against GitHub Releases.
type ServerUpdateStatus struct {
	CurrentVersion  string                  `json:"current_version"`
	CurrentSHA256   string                  `json:"current_sha256,omitempty"`
	LatestVersion   string                  `json:"latest_version,omitempty"`
	LatestSHA256    string                  `json:"latest_sha256,omitempty"`
	ReleaseName     string                  `json:"release_name,omitempty"`
	ReleaseURL      string                  `json:"release_url,omitempty"`
	PublishedAt     *time.Time              `json:"published_at,omitempty"`
	AssetName       string                  `json:"asset_name,omitempty"`
	AssetSizeBytes  int64                   `json:"asset_size_bytes,omitempty"`
	Components      []ServerUpdateComponent `json:"components,omitempty"`
	UpdateAvailable bool                    `json:"update_available"`
	State           string                  `json:"state"` // idle, checking, available, up_to_date, updating, updated, error
	Message         string                  `json:"message,omitempty"`
	LastError       string                  `json:"last_error,omitempty"`
	LastCheckedAt   *time.Time              `json:"last_checked_at,omitempty"`
	RestartRequired bool                    `json:"restart_required,omitempty"`
}

// Core Admin, Auth, Snapshot, Config, and Server Update HTTP API routes.
const (
	APIPathAuthStatus        = "/api/auth/status"
	APIPathAuthLogin         = "/api/auth/login"
	APIPathAuthLogout        = "/api/auth/logout"
	APIPathEvents            = "/api/events"
	APIPathConsoleLogs       = "/api/console/logs"
	APIPathConsoleClear      = "/api/console/clear"
	APIPathConfig            = "/api/config"
	APIPathSMBAutoShare      = "/api/smb/auto-share"
	APIPathClientsApproveAll = "/api/clients/approve-all"
	APIPathServerUpdate      = "/api/server/update"
	APIPathServerUpdateCheck = "/api/server/update/check"
	APIPathServerUpdateApply = "/api/server/update/apply"
)

// AuthStatus reports the caller's admin session and PIN configuration state.
type AuthStatus struct {
	Authenticated  bool `json:"authenticated"`
	IsLoopback     bool `json:"is_loopback"`
	HasAdminPIN    bool `json:"has_admin_pin"`
	Office365Ready bool `json:"office365_ready,omitempty"`
}

// AutoShareSMBResponse reports the provisioned SMB share details and optional updated config.
type AutoShareSMBResponse struct {
	ShareURL  string        `json:"share_url"`
	Username  string        `json:"username,omitempty"`
	ShareName string        `json:"share_name,omitempty"`
	Config    *DeployConfig `json:"config,omitempty"`
}

// ConsoleLogEntry represents a single captured server console log line.
type ConsoleLogEntry struct {
	Seq       uint64 `json:"seq"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Message   string `json:"message"`
}

// TeraByteDownloadResponse summarizes a TeraByte imagel download or import result.
type TeraByteDownloadResponse struct {
	OK                  bool           `json:"ok"`
	BinaryPath          string         `json:"binary_path"`
	SizeBytes           int64          `json:"size_bytes"`
	SourceEntry         string         `json:"source_entry"`
	Arch                string         `json:"arch,omitempty"`
	UsedRange           bool           `json:"used_range"`
	FallbackBinaryPath  string         `json:"fallback_binary_path,omitempty"`
	FallbackSizeBytes   int64          `json:"fallback_size_bytes,omitempty"`
	FallbackSourceEntry string         `json:"fallback_source_entry,omitempty"`
	FallbackWarning     string         `json:"fallback_warning,omitempty"`
	Plugins             []PluginStatus `json:"plugins,omitempty"`
}
