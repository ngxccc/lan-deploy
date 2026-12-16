package protocol

import "time"

// Shared HTTP route prefixes and plugin paths coordinated across server and agent.
const (
	RouteImagesPrefix     = "/images/"
	RoutePluginsPrefix    = "/plugins/"
	RouteBootAssetsPrefix = "/boot/assets/"
	RouteWinPEPrefix      = "/winpe/"
	RouteBootBCDPrefix    = "/boot/bcd/"
	RouteBootBCDLegacy    = "/boot/bcd/legacy"
	RouteBootBCDUEFI      = "/boot/bcd/uefi"
	RouteClientsRegister  = "/api/clients/register"
	RouteClientsPrefix    = "/api/clients"
	TeraBytePluginRelPath = "plugins/terabyte/imagel"
	TeraBytePluginRoute   = "/plugins/terabyte/imagel"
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

// DiskInfo describes a single storage device detected on a client.
type DiskInfo struct {
	Path       string `json:"path"`        // e.g. /dev/sda, /dev/nvme0n1
	Model      string `json:"model"`       // e.g. WDC WD2500AAKX
	SizeBytes  uint64 `json:"size_bytes"`  // total capacity in bytes
	Transport  string `json:"transport"`   // sata, nvme, usb, virtio, scsi
	Removable  bool   `json:"removable"`   // true for USB flash / SD cards (filtered out by default)
	PartTable  string `json:"part_table"`  // mbr, gpt, unknown
}

// ClientRegistration is sent by the Linux client agent upon boot.
type ClientRegistration struct {
	MAC          string       `json:"mac"`
	IP           string       `json:"ip"`
	Model        string       `json:"model"`         // from DMI product_name (e.g. HP Compaq 6000 Pro AiO)
	Vendor       string       `json:"vendor"`        // from DMI sys_vendor
	Serial       string       `json:"serial"`        // from DMI product_serial
	RAMBytes     uint64       `json:"ram_bytes"`
	Firmware     FirmwareMode `json:"firmware"`
	SecureBoot   bool         `json:"secure_boot"`
	Arch         string       `json:"arch"`          // amd64, 386
	Disks        []DiskInfo   `json:"disks"`
}

// ImageFile describes a deployable disk/partition image discovered in images/.
type ImageFile struct {
	Name          string     `json:"name"`           // relative filename e.g. NVT.TBI
	SizeBytes     int64      `json:"size_bytes"`
	Engine        EngineType `json:"engine"`         // terabyte, partclone, wimlib
	EngineReady   bool       `json:"engine_ready"`   // true if required plugin/tool is present
	ModTime       time.Time  `json:"mod_time"`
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
	TBIImagePartID   string              `json:"tbi_image_part_id"`  // e.g. "0x1" for single-partition C: .tbi
	SMBShareURL      string              `json:"smb_share_url"`      // optional SMB share path if used instead of HTTP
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
		PostAction:       PostActionReboot,
		TBIImagePartID:   "0x1",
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
	StartedAt        *time.Time         `json:"started_at,omitempty"`
	FinishedAt       *time.Time         `json:"finished_at,omitempty"`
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
	DHCPMode       DHCPMode        `json:"dhcp_mode"`
	ServerIP       string          `json:"server_ip"`
	InterfaceName  string          `json:"interface_name"`
	HTTPPort       int             `json:"http_port"`
	PXEActive      bool            `json:"pxe_active"`
	Config         DeployConfig    `json:"config"`
	Images         []ImageFile     `json:"images"`
	WinPEISOs      []string        `json:"winpe_isos"`
	Plugins        []PluginStatus  `json:"plugins"`
	Clients        []ClientStatus  `json:"clients"`
	ActiveSlots    int             `json:"active_slots"`
	MaxSlots       int             `json:"max_slots"`
	ServerTime     time.Time       `json:"server_time"`
}
