package protocol

import (
	"time"

	"lan-deploy/internal/contract"
)

// Shared HTTP route prefixes and plugin paths coordinated across server and agent.
const (
	RouteImagesPrefix      = "/images/"
	RoutePluginsPrefix     = "/plugins/"
	RouteBootAssetsPrefix  = "/boot/assets/"
	RouteWinPEPrefix       = "/winpe/"
	RoutePostInstallPrefix = "/postinstall/"
	RoutePostInstallFiles  = "/api/postinstall/files"
	RouteBootBCDPrefix     = "/boot/bcd/"
	RouteBootBCDLegacy     = "/boot/bcd/legacy"
	RouteBootBCDUEFI       = "/boot/bcd/uefi"
	RouteClientsRegister   = "/api/clients/register"
	RouteClientsPrefix     = "/api/clients"
	RouteMulticastStart    = "/api/multicast/start"
	RouteMulticastCancel   = "/api/multicast/cancel"
	TeraBytePluginRelPath  = "plugins/terabyte/imagel"
	TeraBytePluginRoute    = "/plugins/terabyte/imagel"
	MulticastPluginRelPath = "plugins/multicast/udp-sender"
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

// PartitionLayoutMode controls how Clean Disk lays out C: and optional D: on the target disk.
type PartitionLayoutMode string

const (
	LayoutSplitCD PartitionLayoutMode = "split_cd" // C: = ImageSize (e.g. 100GB) + D: = remaining NTFS
	LayoutFullC   PartitionLayoutMode = "full_c"   // C: expands across entire disk
)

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

// PostInstallHook chooses how Windows triggers the first-boot post-install runner.
type PostInstallHook string

const (
	PostInstallHookRunOnce       PostInstallHook = "runonce"
	PostInstallHookSetupComplete PostInstallHook = "setupcomplete"
)

// ModelDriverRule maps a client DMI product_name pattern to a driver pack under postinstall/drivers/.
type ModelDriverRule struct {
	ModelPattern string `json:"model_pattern"` // case-insensitive exact or substring match on DMI product_name
	DriverPack   string `json:"driver_pack"`   // folder or .zip under postinstall/drivers/
}

// PostInstallConfig controls Windows first-boot driver, tool, and script automation.
type PostInstallConfig struct {
	Enabled          bool                       `json:"enabled"`
	Hook             PostInstallHook            `json:"hook"`                         // runonce (default) or setupcomplete
	NICDriverPack    string                     `json:"nic_driver_pack,omitempty"`    // .zip under postinstall/drivers/ staged offline onto C:
	DriverPack       string                     `json:"driver_pack,omitempty"`        // default folder or .zip under postinstall/drivers/ fetched via HTTP in Windows
	DriverModelRules []ModelDriverRule          `json:"driver_model_rules,omitempty"` // optional DMI product_name -> driver_pack overrides
	OnlineDrivers    bool                       `json:"online_drivers,omitempty"`     // auto-detect hardware & install drivers via Windows Update (temporary wuauserv resume, falls back to local pack/SDIO if stripped)
	DriverTool       string                     `json:"driver_tool,omitempty"`        // folder or .zip under postinstall/tools/ (e.g. SDIO) fetched via HTTP in Windows
	Scripts          []string                   `json:"scripts,omitempty"`            // ordered filenames under postinstall/scripts/ (.msi, .ps1, .cmd, .bat)
	WingetPackages   []string                   `json:"winget_packages,omitempty"`    // ordered winget package IDs (e.g. Google.Chrome) installed silently online
	OnlineInstallers []contract.OnlineInstaller `json:"online_installers,omitempty"`  // direct HTTP/HTTPS .msi/.exe silent installers (works on stripped Win Lite without Store/winget)
	BuiltinTasks     []string                   `json:"builtin_tasks,omitempty"`      // ordered native Go task IDs executed inside lan-deploy.exe postinstall
	RebootAfter      bool                       `json:"reboot_after"`
	KeepStagedFiles  bool                       `json:"keep_staged_files"`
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
	Drivers       []PostInstallItem           `json:"drivers"`
	Tools         []PostInstallItem           `json:"tools"`
	Scripts       []PostInstallItem           `json:"scripts"`
	BuiltinTasks  []contract.BuiltinTaskSpec  `json:"builtin_tasks"`
	WingetPresets []contract.WingetPresetSpec `json:"winget_presets"`
}

// PostInstallFileList is returned by GET /api/postinstall/files for mirroring folder packs on Windows.
type PostInstallFileList struct {
	Kind  string   `json:"kind"`
	Name  string   `json:"name"`
	Files []string `json:"files"`
}

// DiskInfo describes a single storage device detected on a client.
type DiskInfo struct {
	Path      string `json:"path"`       // e.g. /dev/sda, /dev/nvme0n1
	Model     string `json:"model"`      // e.g. WDC WD2500AAKX
	SizeBytes uint64 `json:"size_bytes"` // total capacity in bytes
	Transport string `json:"transport"`  // sata, nvme, usb, virtio, scsi
	Removable bool   `json:"removable"`  // true for USB flash / SD cards (filtered out by default)
	PartTable string `json:"part_table"` // mbr, gpt, unknown
}

// ClientRegistration is sent by the Linux client agent upon boot.
type ClientRegistration struct {
	MAC        string       `json:"mac"`
	IP         string       `json:"ip"`
	Model      string       `json:"model"`  // from DMI product_name (e.g. HP Compaq 6000 Pro AiO)
	Vendor     string       `json:"vendor"` // from DMI sys_vendor
	Serial     string       `json:"serial"` // from DMI product_serial
	RAMBytes   uint64       `json:"ram_bytes"`
	Firmware   FirmwareMode `json:"firmware"`
	SecureBoot    bool         `json:"secure_boot"`
	CIFSSupported bool         `json:"cifs_supported,omitempty"` // true when Linux kernel /proc/filesystems supports cifs
	Arch          string       `json:"arch"` // amd64, 386
	Disks      []DiskInfo   `json:"disks"`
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
	ImageName        string              `json:"image_name"`
	Engine           EngineType          `json:"engine"`
	LayoutMode       PartitionLayoutMode `json:"layout_mode"`
	CSizeGB          int                 `json:"c_size_gb"`          // default 100
	AllowScaleDown   bool                `json:"allow_scale_down"`   // auto scale/resize for 120GB SSDs
	MaxConcurrency   int                 `json:"max_concurrency"`    // Smart Concurrency Queue slots (default 4)
	AutoApprove      bool                `json:"auto_approve"`       // ONLY allowed when DHCPMode == standalone
	SyncRTC          bool                `json:"sync_rtc"`           // sync server clock to client RTC
	AssignHostname   bool                `json:"assign_hostname"`    // patch Windows ComputerName offline
	HostnamePrefix   string              `json:"hostname_prefix"`    // e.g. "PC-"
	HostnameStartNum int                 `json:"hostname_start_num"` // e.g. 1 -> PC-01
	PostAction       PostAction          `json:"post_action"`        // reboot, shutdown, idle
	TBIImagePartID      string              `json:"tbi_image_part_id"`               // e.g. "0x1" for single-partition C: .tbi
	SMBShareURL         string              `json:"smb_share_url"`                   // optional SMB share path if used instead of HTTP
	SMBUsername         string              `json:"smb_username,omitempty"`          // optional SMB username (supports DOMAIN\user)
	SMBPassword         string              `json:"smb_password,omitempty"`          // optional SMB password (masked in API snapshots)
	HasSMBPassword      bool                `json:"has_smb_password,omitempty"`      // read-only indicator in API/SSE snapshots
	ClearSMBPassword    bool                `json:"clear_smb_password,omitempty"`    // request-only flag to clear saved SMB password
	MulticastEnabled    bool                `json:"multicast_enabled"`               // use udpcast wave delivery instead of unicast
	MulticastMinClients int                 `json:"multicast_min_clients"`           // minimum queued clients to auto-start a wave (default 2)
	MulticastWaitSec    int                 `json:"multicast_wait_sec"`              // max seconds udp-sender waits for late joiners (default 30)
	MulticastPortBase   int                 `json:"multicast_port_base"`             // even UDP port base for udpcast (default 9000)
	MulticastMaxBitrate string              `json:"multicast_max_bitrate,omitempty"` // optional rate cap e.g. "80m" or "800m"
	PostInstall         PostInstallConfig   `json:"post_install"`                    // optional Windows first-boot driver/tool/script runner
}

// DefaultDeployConfig returns safe, production defaults aligned with the Final Decision Spec.
func DefaultDeployConfig() DeployConfig {
	return DeployConfig{
		Engine:           EngineTeraByte,
		LayoutMode:       LayoutSplitCD,
		CSizeGB:          100,
		AllowScaleDown:   true,
		MaxConcurrency:   4,
		AutoApprove:      false,
		SyncRTC:          true,
		AssignHostname:   true,
		HostnamePrefix:   "PC-",
		HostnameStartNum: 1,
		PostAction:          PostActionReboot,
		TBIImagePartID:      "0x1",
		MulticastMinClients: 2,
		MulticastWaitSec:    30,
		MulticastPortBase:   9000,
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
	TaskID           string              `json:"task_id"`
	ImageURL         string              `json:"image_url"`
	ImageName        string              `json:"image_name"`
	ImageSizeBytes   int64               `json:"image_size_bytes"`
	Engine           EngineType          `json:"engine"`
	PluginURL        string              `json:"plugin_url,omitempty"` // e.g. /plugins/terabyte/imagel
	TargetDisk       string              `json:"target_disk"`          // e.g. /dev/sda
	Firmware         FirmwareMode        `json:"firmware"`
	LayoutMode       PartitionLayoutMode `json:"layout_mode"`
	CSizeGB          int                 `json:"c_size_gb"`
	AllowScaleDown   bool                `json:"allow_scale_down"`
	TBIImagePartID   string              `json:"tbi_image_part_id"`
	SyncRTC          bool                `json:"sync_rtc"`
	AssignedHostname string              `json:"assigned_hostname,omitempty"`
	PostAction       PostAction          `json:"post_action"`
	BCDTemplateURL   string              `json:"bcd_template_url,omitempty"`
	SMBShareURL      string              `json:"smb_share_url,omitempty"`
	SMBUsername      string              `json:"smb_username,omitempty"`
	SMBPassword      string              `json:"smb_password,omitempty"`
	Multicast        *MulticastTask      `json:"multicast,omitempty"`
	PostInstall      PostInstallConfig   `json:"post_install"`
}

// MulticastTask carries udpcast wave parameters dispatched to all clients in a multicast batch.
type MulticastTask struct {
	SessionID      string `json:"session_id"`
	ServerIP       string `json:"server_ip"`
	PortBase       int    `json:"port_base"`
	StreamToEngine bool   `json:"stream_to_engine"` // true for partclone direct pipe; false for seekable .tbi/.wim/.esd
}

// ClientStatus represents the server's live state for a registered client.
type ClientStatus struct {
	ID               string             `json:"id"`
	Registration     ClientRegistration `json:"registration"`
	State            ClientState        `json:"state"`
	TargetDisk       string             `json:"target_disk"`
	AssignedHostname string             `json:"assigned_hostname"`
	QueuePosition    int                `json:"queue_position"` // 0 if not queued, 1..N when waiting
	ProgressPercent  float64            `json:"progress_percent"`
	SpeedMBps        float64            `json:"speed_mbps"`
	CurrentStep      string             `json:"current_step"`
	ErrorMessage     string             `json:"error_message,omitempty"`
	Warnings         []string           `json:"warnings,omitempty"`
	FirstSeen        time.Time          `json:"first_seen"`
	LastSeen         time.Time          `json:"last_seen"`
	StartedAt               *time.Time         `json:"started_at,omitempty"`
	FinishedAt              *time.Time         `json:"finished_at,omitempty"`
	HasPostInstallLog       bool               `json:"has_postinstall_log,omitempty"`
	PostInstallLogUpdatedAt *time.Time         `json:"postinstall_log_updated_at,omitempty"`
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
}

// PollResponse is returned to the client agent when polling for approval and queue slot.
type PollResponse struct {
	State          ClientState `json:"state"`
	QueuePosition  int         `json:"queue_position"`
	ServerUnixTime int64       `json:"server_unix_time"`
	Task           *DeployTask `json:"task,omitempty"`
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
	DHCPMode      DHCPMode           `json:"dhcp_mode"`
	ServerIP      string             `json:"server_ip"`
	InterfaceName string             `json:"interface_name"`
	HTTPPort      int                `json:"http_port"`
	PXEActive     bool               `json:"pxe_active"`
	Config        DeployConfig       `json:"config"`
	Images        []ImageFile        `json:"images"`
	WinPEISOs     []string           `json:"winpe_isos"`
	Plugins       []PluginStatus     `json:"plugins"`
	PostInstall   PostInstallCatalog          `json:"post_install"`
	WindowsRunner contract.RunnerArtifactMeta `json:"windows_runner"`
	Clients       []ClientStatus     `json:"clients"`
	ActiveSlots     int                `json:"active_slots"`
	MaxSlots        int                `json:"max_slots"`
	SMBDetection    SMBDetectionInfo   `json:"smb_detection"`
	Multicast       MulticastStatus    `json:"multicast"`
	ConfigPersisted bool               `json:"config_persisted,omitempty"`
	ConfigRestored  bool               `json:"config_restored,omitempty"`
	ServerTime      time.Time          `json:"server_time"`
}

// SMBDetectionInfo reports any locally shared SMB folder covering images/ plus a ready-to-use setup command.
type SMBDetectionInfo struct {
	DetectedURL  string `json:"detected_url,omitempty"`
	SuggestedURL string `json:"suggested_url,omitempty"`
	ShareName    string `json:"share_name,omitempty"`
	ImagesDir    string `json:"images_dir,omitempty"`
	SetupCommand string `json:"setup_command,omitempty"`
}

// MulticastStatus reports udp-sender availability and active/waiting multicast wave state.
type MulticastStatus struct {
	Available      bool   `json:"available"`
	BinaryPath     string `json:"binary_path,omitempty"`
	Notes          string `json:"notes,omitempty"`
	Active         bool   `json:"active"`
	SessionID      string `json:"session_id,omitempty"`
	ImageName      string `json:"image_name,omitempty"`
	WaitingClients int    `json:"waiting_clients"`
	ActiveClients  int    `json:"active_clients"`
	PortBase       int    `json:"port_base,omitempty"`
	LastError      string `json:"last_error,omitempty"`
}
