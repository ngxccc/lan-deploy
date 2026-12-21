package contract

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

const (
	WinAgentDiscoveryPort      = 18088
	WinAgentDiscoveryMagic     = "LANDEPLOY-DISCOVER-v1"
	WinAgentServiceName        = "LanDeployAgent"
	WinAgentServiceDisplayName = "LAN Deploy Windows Lab Agent"
	HeaderAgentToken           = "X-LanDeploy-Agent-Token"

	RouteWinAgents                = "/api/win-agents"
	RouteWinAgentsRegister        = "/api/win-agents/register"
	RouteWinAgentsDispatch        = "/api/win-agents/dispatch"
	RouteWinAgentsOneShotManifest = "/api/win-agents/oneshot-manifest"
	RouteWinAgentsPrefix          = "/api/win-agents"
	RouteWinRunCmd                = "/win/run.cmd"
	RouteWinInstallAgentCmd       = "/win/install-agent.cmd"
	RouteWinUninstallAgentCmd     = "/win/uninstall-agent.cmd"
)

// WinAgentState tracks the live connectivity/execution state of an existing Windows lab PC.
type WinAgentState string

const (
	WinAgentStateOnline       WinAgentState = "online"
	WinAgentStateBusy         WinAgentState = "busy"
	WinAgentStateOffline      WinAgentState = "offline"
	WinAgentStateUninstalling WinAgentState = "uninstalling"
)

// WinAgentAction defines the type of remote operation dispatched to a Windows agent.
const (
	WinAgentActionRunManifest  = "run_manifest"
	WinAgentActionReboot       = "reboot"
	WinAgentActionShutdown     = "shutdown"
	WinAgentActionUninstall    = "uninstall"
	WinAgentActionUWFFreeze    = "uwf_freeze"
	WinAgentActionUWFUnfreeze  = "uwf_unfreeze"
	WinAgentActionRunScript    = "run_script"
	WinAgentActionCollectFiles = "collect_files"

	MaxWinAgentInlineScriptBytes   = 64 * 1024
	DefaultWinAgentCollectMaxMB    = 256
	MaxWinAgentCollectMaxMB        = 2048
	DefaultWinAgentCollectMaxFiles = 2000
	MaxWinAgentCollectMaxFiles     = 10000
)

// WinAgentScriptPayload carries an ad-hoc inline PowerShell or CMD script pushed from Web UI.
type WinAgentScriptPayload struct {
	Shell          string `json:"shell"`                     // "powershell" (default) or "cmd"
	Content        string `json:"content"`                   // inline script text (<= 64 KiB)
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"` // default 300s (max 1800s)
}

// WinAgentCollectPayload specifies files, directories, or glob patterns to collect from a Windows client back to the server.
type WinAgentCollectPayload struct {
	Paths     []string `json:"paths"`
	Label     string   `json:"label,omitempty"`
	MaxSizeMB int      `json:"max_size_mb,omitempty"`
	MaxFiles  int      `json:"max_files,omitempty"`
}

// Unified Write Filter (UWF) protection states reported by Windows Lab Agent.
const (
	UWFStateUnknown        = ""
	UWFStateUnsupported    = "unsupported"
	UWFStateNotInstalled   = "not_installed"
	UWFStateDisabled       = "disabled"
	UWFStateEnabled        = "enabled"
	UWFStatePendingEnable  = "pending_enable"
	UWFStatePendingDisable = "pending_disable"
)

// WinAgentTaskGroup identifies selectable post-install groups for existing Windows PCs.
const (
	WinAgentGroupDrivers   = "drivers"
	WinAgentGroupApps      = "apps"
	WinAgentGroupUtilities = "utilities"
	WinAgentGroupLANFix    = "lan_fix"
)

// GenerateAgentToken returns a cryptographically random 48-character hex cluster token.
func GenerateAgentToken() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		sum := sha256.Sum256([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
		return hex.EncodeToString(sum[:24])
	}
	return hex.EncodeToString(b[:])
}

// HashAgentToken returns a short SHA-256 fingerprint of the cluster token so UDP broadcast
// discovery packets never transmit the raw shared secret on the LAN.
func HashAgentToken(token string) string {
	t := strings.TrimSpace(token)
	if t == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("landeploy-agent-token:" + t))
	return hex.EncodeToString(sum[:8])
}

// WinAgentDiscoveryRequest is broadcast over UDP to locate the active LAN Deploy server.
type WinAgentDiscoveryRequest struct {
	Magic     string `json:"magic"`
	TokenHash string `json:"token_hash"`
}

// WinAgentDiscoveryResponse is sent back via unicast UDP by the LAN Deploy server.
type WinAgentDiscoveryResponse struct {
	Magic     string `json:"magic"`
	ServerURL string `json:"server_url"`
	ServerIP  string `json:"server_ip"`
	HTTPPort  int    `json:"http_port"`
	Version   string `json:"version,omitempty"`
}

// WinAgentRegistration reports hardware/OS identity of an already-installed Windows machine.
type WinAgentRegistration struct {
	ID                  string `json:"id"` // normalized MAC address
	Hostname            string `json:"hostname"`
	IP                  string `json:"ip"`
	Model               string `json:"model,omitempty"`
	OSVersion           string `json:"os_version,omitempty"`
	Arch                string `json:"arch,omitempty"`
	AgentVersion        string `json:"agent_version,omitempty"`
	AgentSHA256         string `json:"agent_sha256,omitempty"`
	RunningAsService    bool   `json:"running_as_service"`
	MissingDriversCount int    `json:"missing_drivers_count,omitempty"`
	UWFState            string `json:"uwf_state,omitempty"`
}

// WinAgentJob represents one remote task queued for a Windows agent.
type WinAgentJob struct {
	JobID     string                  `json:"job_id"`
	Action    string                  `json:"action"` // run_manifest, reboot, shutdown, uninstall
	Groups    []string                `json:"groups,omitempty"`
	Manifest  *PostInstallManifest    `json:"manifest,omitempty"`
	Script    *WinAgentScriptPayload  `json:"script,omitempty"`
	Collect   *WinAgentCollectPayload `json:"collect,omitempty"`
	CreatedAt time.Time               `json:"created_at"`
}

// WinAgentPollResponse is returned by GET /api/win-agents/{id}/poll.
type WinAgentPollResponse struct {
	ServerTime         int64        `json:"server_time"`
	Job                *WinAgentJob `json:"job,omitempty"`
	ServerBinarySHA256 string       `json:"server_binary_sha256,omitempty"`
}

// WinAgentProgressUpdate is posted by a Windows agent while executing a job.
type WinAgentProgressUpdate struct {
	JobID               string   `json:"job_id"`
	State               string   `json:"state"` // running, completed, failed
	ProgressPercent     float64  `json:"progress_percent"`
	CurrentStep         string   `json:"current_step"`
	ErrorMessage        string   `json:"error_message,omitempty"`
	Warnings            []string `json:"warnings,omitempty"`
	MissingDriversCount *int     `json:"missing_drivers_count,omitempty"`
	UWFState            string   `json:"uwf_state,omitempty"`
}

// WinAgentStatus is included in ServerSnapshot for the Web UI "Máy Windows (Online)" tab.
type WinAgentStatus struct {
	ID              string               `json:"id"`
	DisplayName     string               `json:"display_name,omitempty"`
	Registration    WinAgentRegistration `json:"registration"`
	State           WinAgentState        `json:"state"`
	CurrentJobID    string               `json:"current_job_id,omitempty"`
	CurrentAction   string               `json:"current_action,omitempty"`
	ProgressPercent float64              `json:"progress_percent,omitempty"`
	CurrentStep     string               `json:"current_step,omitempty"`
	LastError       string               `json:"last_error,omitempty"`
	Warnings        []string             `json:"warnings,omitempty"`
	HasLog          bool                 `json:"has_log,omitempty"`
	FirstSeen       time.Time            `json:"first_seen"`
	LastSeen        time.Time            `json:"last_seen"`
}

// WinAgentCustomSelection lets the Web UI pick exact ad-hoc items to push to online Windows PCs
// without modifying the saved PXE post-install configuration.
type WinAgentCustomSelection struct {
	OnlineDrivers    bool     `json:"online_drivers,omitempty"`
	UseConfigDrivers bool     `json:"use_config_drivers,omitempty"`
	DriverPack       string   `json:"driver_pack,omitempty"`
	WingetPackages   []string `json:"winget_packages,omitempty"`
	Scripts          []string `json:"scripts,omitempty"`
	IncludeOffice365 bool     `json:"include_office365,omitempty"`
	BuiltinTasks     []string `json:"builtin_tasks,omitempty"`
	LANFix           bool     `json:"lan_fix,omitempty"`
}

// HasItems reports whether at least one concrete task is selected.
func (s *WinAgentCustomSelection) HasItems() bool {
	if s == nil {
		return false
	}
	if s.OnlineDrivers || s.UseConfigDrivers || strings.TrimSpace(s.DriverPack) != "" || s.IncludeOffice365 || s.LANFix {
		return true
	}
	for _, w := range s.WingetPackages {
		if strings.TrimSpace(w) != "" {
			return true
		}
	}
	for _, sc := range s.Scripts {
		if strings.TrimSpace(sc) != "" {
			return true
		}
	}
	for _, t := range s.BuiltinTasks {
		if strings.TrimSpace(t) != "" {
			return true
		}
	}
	return false
}

// WinAgentDispatchRequest dispatches a batch action or post-install groups/custom items to selected Windows agents.
type WinAgentDispatchRequest struct {
	AgentIDs []string                 `json:"agent_ids"`
	Action   string                   `json:"action"`            // run_manifest (default), reboot, shutdown, uninstall
	Groups   []string                 `json:"groups,omitempty"`  // drivers, apps, utilities, lan_fix
	Custom   *WinAgentCustomSelection `json:"custom,omitempty"`  // explicit per-item selection from Web UI
	Script   *WinAgentScriptPayload   `json:"script,omitempty"`  // inline PowerShell/CMD script for run_script
	Collect  *WinAgentCollectPayload  `json:"collect,omitempty"` // paths/globs to pull back to server for collect_files
}

// WinAgentDispatchResponse summarizes a batch dispatch call.
type WinAgentDispatchResponse struct {
	Dispatched int      `json:"dispatched"`
	Skipped    []string `json:"skipped,omitempty"`
}

// WinAgentServerInfo exposes helper script URLs, discovery status, and cluster token to the Web UI.
type WinAgentServerInfo struct {
	ClusterToken         string `json:"cluster_token"`
	DiscoveryPort        int    `json:"discovery_port"`
	DiscoveryActive      bool   `json:"discovery_active"`
	OneShotCmdURL        string `json:"oneshot_cmd_url,omitempty"`
	InstallAgentCmdURL   string `json:"install_agent_cmd_url,omitempty"`
	UninstallAgentCmdURL string `json:"uninstall_agent_cmd_url,omitempty"`
	OnlineCount          int    `json:"online_count"`
	BusyCount            int    `json:"busy_count"`
}
