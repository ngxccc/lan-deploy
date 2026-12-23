package contract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestTypeScriptWireKeyParity enforces strict BIDIRECTIONAL parity between Go wire
// structs in internal/contract and TypeScript interfaces in webui/src/types/api.ts:
//   - Every Go JSON field must exist in the TS interface (no missing backend fields).
//   - Every TS interface field must exist in the Go struct (no phantom/invented TS fields
//     that silently evaluate to undefined at runtime).
func TestTypeScriptWireKeyParity(t *testing.T) {
	tsPath := filepath.Join("..", "..", "webui", "src", "types", "api.ts")
	raw, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatalf("failed to read %s: %v", tsPath, err)
	}
	tsSource := string(raw)

	pairs := []struct {
		tsInterface  string
		goType       reflect.Type
		ignoreGoKeys map[string]bool
	}{
		{tsInterface: "CustomPartitionSpec", goType: reflect.TypeOf(PartitionSpec{})},
		{tsInterface: "ModelDriverRule", goType: reflect.TypeOf(ModelDriverRule{})},
		{tsInterface: "OnlineInstaller", goType: reflect.TypeOf(OnlineInstaller{})},
		{tsInterface: "Office365Config", goType: reflect.TypeOf(Office365Config{})},
		{tsInterface: "PostInstallConfig", goType: reflect.TypeOf(PostInstallConfig{})},
		{tsInterface: "RuntimeNetworkConfig", goType: reflect.TypeOf(RuntimeNetworkConfig{})},
		{
			tsInterface:  "DeployConfig",
			goType:       reflect.TypeOf(DeployConfig{}),
			ignoreGoKeys: map[string]bool{"admin_pin_hash": true}, // never exposed over HTTP
		},
		{tsInterface: "ImageFile", goType: reflect.TypeOf(ImageFile{})},
		{tsInterface: "PluginStatus", goType: reflect.TypeOf(PluginStatus{})},
		{tsInterface: "PostInstallItem", goType: reflect.TypeOf(PostInstallItem{})},
		{tsInterface: "BuiltinTaskSpec", goType: reflect.TypeOf(BuiltinTaskSpec{})},
		{tsInterface: "WingetPresetSpec", goType: reflect.TypeOf(WingetPresetSpec{})},
		{tsInterface: "PostInstallCatalog", goType: reflect.TypeOf(PostInstallCatalog{})},
		{tsInterface: "DiskPartitionInfo", goType: reflect.TypeOf(DiskPartitionInfo{})},
		{tsInterface: "DiskInfo", goType: reflect.TypeOf(DiskInfo{})},
		{tsInterface: "GPUInfo", goType: reflect.TypeOf(GPUInfo{})},
		{tsInterface: "NICInfo", goType: reflect.TypeOf(NICInfo{})},
		{tsInterface: "ClientRegistration", goType: reflect.TypeOf(ClientRegistration{})},
		{tsInterface: "ClientLayoutOverride", goType: reflect.TypeOf(ClientLayoutOverride{})},
		{tsInterface: "ClientNetworkProbe", goType: reflect.TypeOf(ClientNetworkProbe{})},
		{tsInterface: "ClientStatus", goType: reflect.TypeOf(ClientStatus{})},
		{tsInterface: "SMBDetectionInfo", goType: reflect.TypeOf(SMBDetectionInfo{})},
		{tsInterface: "MulticastStatus", goType: reflect.TypeOf(MulticastStatus{})},
		{tsInterface: "MulticastProbeClientResult", goType: reflect.TypeOf(MulticastProbeClientResult{})},
		{tsInterface: "MulticastProbeReport", goType: reflect.TypeOf(MulticastProbeReport{})},
		{tsInterface: "ClientLogResponse", goType: reflect.TypeOf(ClientLogResponse{})},
		{tsInterface: "NetworkHealthSnapshot", goType: reflect.TypeOf(NetworkHealthSnapshot{})},
		{tsInterface: "LANScanHost", goType: reflect.TypeOf(LANScanHost{})},
		{tsInterface: "LANScanReport", goType: reflect.TypeOf(LANScanReport{})},
		{tsInterface: "NetworkInterfaceOption", goType: reflect.TypeOf(NetworkInterfaceOption{})},
		{tsInterface: "RuntimeNetworkStatus", goType: reflect.TypeOf(RuntimeNetworkStatus{})},
		{tsInterface: "WinAgentRegistration", goType: reflect.TypeOf(WinAgentRegistration{})},
		{tsInterface: "WinAgentStatus", goType: reflect.TypeOf(WinAgentStatus{})},
		{tsInterface: "WinAgentCustomSelection", goType: reflect.TypeOf(WinAgentCustomSelection{})},
		{tsInterface: "WinAgentServerInfo", goType: reflect.TypeOf(WinAgentServerInfo{})},
		{tsInterface: "WinAgentDispatchRequest", goType: reflect.TypeOf(WinAgentDispatchRequest{})},
		{tsInterface: "WinAgentDispatchResponse", goType: reflect.TypeOf(WinAgentDispatchResponse{})},
		{tsInterface: "ServerUpdateComponent", goType: reflect.TypeOf(ServerUpdateComponent{})},
		{tsInterface: "ServerUpdateStatus", goType: reflect.TypeOf(ServerUpdateStatus{})},
		{tsInterface: "Office365Status", goType: reflect.TypeOf(Office365Status{})},
		{tsInterface: "RunnerArtifactMeta", goType: reflect.TypeOf(RunnerArtifactMeta{})},
		{tsInterface: "ServerSnapshot", goType: reflect.TypeOf(ServerSnapshot{})},
		{tsInterface: "ServerNetworkInfo", goType: reflect.TypeOf(ServerNetworkInfo{})},
		{tsInterface: "NetworkAlert", goType: reflect.TypeOf(NetworkAlert{})},
		{tsInterface: "CapturePartition", goType: reflect.TypeOf(CapturePartition{})},
		{tsInterface: "TBIImagePartition", goType: reflect.TypeOf(TBIImagePartition{})},
		{tsInterface: "AutoShareSMBResponse", goType: reflect.TypeOf(AutoShareSMBResponse{})},
		{tsInterface: "AuthStatus", goType: reflect.TypeOf(AuthStatus{})},
		{tsInterface: "ConsoleLogEntry", goType: reflect.TypeOf(ConsoleLogEntry{})},
		{tsInterface: "StartCaptureRequest", goType: reflect.TypeOf(StartCaptureRequest{})},
		{tsInterface: "RuntimeNetworkUpdateRequest", goType: reflect.TypeOf(RuntimeNetworkUpdateRequest{})},
		{tsInterface: "TeraByteDownloadResponse", goType: reflect.TypeOf(TeraByteDownloadResponse{})},
	}

	for _, pair := range pairs {
		t.Run(pair.tsInterface, func(t *testing.T) {
			block := extractTSInterfaceBlock(t, tsSource, pair.tsInterface)
			tsKeys := extractTSKeys(block)
			goKeyList := extractGoJSONKeys(pair.goType)
			goKeySet := make(map[string]bool, len(goKeyList))

			for _, key := range goKeyList {
				goKeySet[key] = true
				if pair.ignoreGoKeys[key] {
					continue
				}
				if !tsKeys[key] {
					t.Errorf("Go struct %s has JSON field %q missing from TS interface %s in webui/src/types/api.ts",
						pair.goType.Name(), key, pair.tsInterface)
				}
			}

			for tsKey := range tsKeys {
				if !goKeySet[tsKey] {
					t.Errorf("TS interface %s has phantom field %q that does NOT exist on Go struct %s",
						pair.tsInterface, tsKey, pair.goType.Name())
				}
			}
		})
	}
}

// TestTypeScriptEnumUnionParity ensures strict TS string-literal union types match
// every Go wire enum constant in internal/contract so typos like "pending" or "single_c"
// fail tsc --noEmit at compile time.
func TestTypeScriptEnumUnionParity(t *testing.T) {
	tsPath := filepath.Join("..", "..", "webui", "src", "types", "api.ts")
	raw, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatalf("failed to read %s: %v", tsPath, err)
	}
	tsSource := string(raw)

	enums := []struct {
		tsType string
		values []string
	}{
		{
			tsType: "DHCPMode",
			values: []string{string(DHCPModeProxy), string(DHCPModeStandalone)},
		},
		{
			tsType: "LayoutMode",
			values: []string{string(LayoutSplitCD), string(LayoutFullC), string(LayoutCustom)},
		},
		{
			tsType: "PostAction",
			values: []string{string(PostActionReboot), string(PostActionShutdown), string(PostActionIdle)},
		},
		{
			tsType: "PostInstallHook",
			values: []string{string(PostInstallHookRunOnce), string(PostInstallHookSetupComplete)},
		},
		{
			tsType: "FirmwareMode",
			values: []string{string(FirmwareLegacy), string(FirmwareUEFI)},
		},
		{
			tsType: "EngineType",
			values: []string{string(EngineTeraByte), string(EnginePartclone), string(EngineWimlib)},
		},
		{
			tsType: "ClientState",
			values: []string{
				string(StatePendingApproval),
				string(StateQueued),
				string(StateDeploying),
				string(StatePostDeploy),
				string(StatePostInstall),
				string(StateCompleted),
				string(StateFailed),
				string(StateRejected),
			},
		},
		{
			tsType: "WinAgentState",
			values: []string{
				string(WinAgentStateOnline),
				string(WinAgentStateBusy),
				string(WinAgentStateOffline),
				string(WinAgentStateUninstalling),
			},
		},
		{
			tsType: "WinAgentAction",
			values: []string{
				WinAgentActionRunManifest,
				WinAgentActionReboot,
				WinAgentActionShutdown,
				WinAgentActionUninstall,
				WinAgentActionUWFFreeze,
				WinAgentActionUWFUnfreeze,
				WinAgentActionRunScript,
				WinAgentActionCollectFiles,
			},
		},
		{
			tsType: "UWFState",
			values: []string{
				UWFStateUnknown,
				UWFStateUnsupported,
				UWFStateNotInstalled,
				UWFStateDisabled,
				UWFStateEnabled,
				UWFStatePendingEnable,
				UWFStatePendingDisable,
			},
		},
	}

	for _, e := range enums {
		t.Run(e.tsType, func(t *testing.T) {
			tsVals := extractTSStringUnion(t, tsSource, e.tsType)
			goSet := make(map[string]bool, len(e.values))
			for _, v := range e.values {
				goSet[v] = true
				if !tsVals[v] {
					t.Errorf("Go enum value %q missing from TS union %s", v, e.tsType)
				}
			}
			for v := range tsVals {
				if !goSet[v] {
					t.Errorf("TS union %s has phantom enum value %q not in Go contract", e.tsType, v)
				}
			}
		})
	}
}

func buildGoldenServerSnapshot() ServerSnapshot {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	return ServerSnapshot{
		DHCPMode:      DHCPModeProxy,
		ServerIP:      "192.168.1.126",
		InterfaceName: "Ethernet",
		HTTPPort:      8080,
		PXEActive:     true,
		Config: DeployConfig{
			ImageName:        "Win11_Lab.wim",
			Engine:           EngineWimlib,
			LayoutMode:       LayoutFullC,
			CSizeGB:          120,
			MaxConcurrency:   4,
			AutoApprove:      false,
			HostnamePrefix:   "PC",
			HostnameStartNum: 1,
			PostAction:       PostActionReboot,
			PostInstall: PostInstallConfig{
				Enabled:         true,
				Hook:            PostInstallHookRunOnce,
				InstallWinAgent: true,
				OnlineDrivers:   true,
				RebootAfter:     true,
				Office365: &Office365Config{
					Enabled: true,
				},
				WingetPackages: []string{"Google.Chrome"},
				BuiltinTasks:   []string{BuiltinTaskEnableRDP, BuiltinTaskDisableFastStartup},
			},
		},
		Images: []ImageFile{
			{
				Name:      "Win11_Lab.wim",
				SizeBytes: 8 * 1024 * 1024 * 1024,
				Engine:    EngineWimlib,
				ModTime:   now,
			},
		},
		WinPEISOs: []string{"WinPE_x64.iso"},
		Plugins: []PluginStatus{
			{
				Engine:      EngineWimlib,
				DisplayName: "wimlib-imagex",
				Available:   true,
				Notes:       "Native WIM/ESD apply",
			},
		},
		PostInstall: PostInstallCatalog{
			BuiltinTasks:  BuiltinPostInstallTasks(),
			WingetPresets: BuiltinWingetPresets(),
			Scripts: []PostInstallItem{
				{Name: "activate-lab.ps1", Kind: "script", SizeBytes: 2048, Available: true},
			},
			Drivers: []PostInstallItem{
				{Name: "realtek-lan.zip", Kind: "driver", IsArchive: true, SizeBytes: 15 * 1024 * 1024, Available: true},
			},
		},
		Office365: &Office365Status{
			Ready:           true,
			HasSetupExe:     true,
			HasOfficeData:   true,
			FileCount:       42,
			TotalBytes:      3 * 1024 * 1024 * 1024,
			CanAutoDownload: true,
			Downloading:     false,
		},
		WindowsRunner: RunnerArtifactMeta{
			Available: true,
			SizeBytes: 12 * 1024 * 1024,
		},
		Clients: []ClientStatus{
			{
				ID:               "client-pending-1",
				DisplayName:      "PC-01",
				AssignedHostname: "PC-01",
				State:            StatePendingApproval,
				TargetDisk:       "/dev/nvme0n1",
				Registration: ClientRegistration{
					MAC:       "04:d9:f5:ca:cf:01",
					IP:        "192.168.1.181",
					Firmware:  FirmwareUEFI,
					Model:     "ASUS PRIME H610M-K",
					BoardName: "PRIME H610M-K D4",
					CPUModel:  "Intel Core i5-12400",
					RAMBytes:  16 * 1024 * 1024 * 1024,
					NIC:       &NICInfo{Name: "eth0", SpeedMbps: 1000},
					Disks: []DiskInfo{
						{Path: "/dev/nvme0n1", SizeBytes: 512 * 1024 * 1024 * 1024, Model: "Samsung SSD 980", Transport: "nvme", PartTable: "gpt"},
					},
				},
			},
			{
				ID:                "client-failed-2",
				DisplayName:       "PC-29",
				AssignedHostname:  "PC-29",
				State:             StateFailed,
				TargetDisk:        "/dev/sda",
				CurrentStep:       "Failed",
				ErrorMessage:      "image restore failed: stage 1 (/tmp/lan-deploy/bin/imagel): exit status 127",
				HasPostInstallLog: true,
				Registration: ClientRegistration{
					MAC:       "04:d9:f5:ca:cf:09",
					IP:        "192.168.1.189",
					Firmware:  FirmwareUEFI,
					Model:     "Gigabyte H510M",
					BoardName: "H510M H",
					CPUModel:  "Intel Core i3-10105",
					RAMBytes:  8 * 1024 * 1024 * 1024,
					NIC:       &NICInfo{Name: "eth0", SpeedMbps: 1000},
					Disks: []DiskInfo{
						{Path: "/dev/sda", SizeBytes: 500 * 1024 * 1024 * 1024, Model: "WDC WD5000AAKX", Transport: "sata", PartTable: "gpt"},
					},
				},
			},
		},
		ActiveSlots: 0,
		MaxSlots:    4,
		Multicast: MulticastStatus{
			Available:      true,
			Active:         false,
			ImageName:      "Win11_Lab.wim",
			WaitingClients: 3,
			ActiveClients:  0,
			SpeedMBps:      0,
		},
		LANScan: &LANScanReport{
			Scanning:               false,
			Subnet:                 "192.168.1.0/24",
			ScannedHosts:           2,
			OnlineCount:            2,
			FirewallSuspectedCount: 1,
			Hosts: []LANScanHost{
				{
					IP:        "192.168.1.126",
					MAC:       "aa:bb:cc:dd:ee:01",
					Hostname:  "SERVER-LAB",
					KnownName: "May-Chu",
					PingOK:    true,
					PingRTTMs: 1.2,
					SMBOpen:   true,
					RDPOpen:   true,
					IsServer:  true,
				},
				{
					IP:                "192.168.1.150",
					MAC:               "aa:bb:cc:dd:ee:50",
					Hostname:          "PC-15",
					KnownName:         "PC-15",
					PingOK:            false,
					SMBOpen:           false,
					RDPOpen:           false,
					FirewallSuspected: true,
				},
			},
		},
		WinAgents: []WinAgentStatus{
			{
				ID:              "agent-1",
				DisplayName:     "PC-10",
				State:           WinAgentStateBusy,
				CurrentStep:     "Installing Google.Chrome",
				ProgressPercent: 65,
				HasLog:          true,
				Registration: WinAgentRegistration{
					Hostname:  "PC-10",
					IP:        "192.168.1.110",
					ID:        "11:22:33:44:55:10",
					OSVersion: "Windows 11 Pro 24H2",
					UWFState:  "enabled",
				},
			},
		},
		ServerUpdate: &ServerUpdateStatus{
			CurrentVersion:  "v1.0.0",
			LatestVersion:   "LAN Deploy Latest Bundle (8e37f71)",
			UpdateAvailable: true,
			Components: []ServerUpdateComponent{
				{Name: "lan-deploy.exe", LocalSHA256: "abc", RemoteSHA256: "abc", UpdateAvailable: false},
				{Name: "bootassets/initramfs.cpio.zst", LocalSHA256: "old", RemoteSHA256: "new", UpdateAvailable: true},
			},
		},
		ServerTime: now,
	}
}

// TestGoldenServerSnapshotFixtureValid ensures the Web UI render test fixture
// unmarshals cleanly into a real Go contract.ServerSnapshot with zero unknown fields.
// Run with UPDATE_GOLDEN_SNAPSHOT=1 to regenerate the fixture from live Go structs.
func TestGoldenServerSnapshotFixtureValid(t *testing.T) {
	fixturePath := filepath.Join("..", "..", "webui", "src", "test-fixtures", "server-snapshot.json")
	if os.Getenv("UPDATE_GOLDEN_SNAPSHOT") == "1" {
		b, err := json.MarshalIndent(buildGoldenServerSnapshot(), "", "  ")
		if err != nil {
			t.Fatalf("marshal golden snapshot: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(fixturePath), 0o755); err != nil {
			t.Fatalf("mkdir golden fixture dir: %v", err)
		}
		if err := os.WriteFile(fixturePath, append(b, '\n'), 0o644); err != nil {
			t.Fatalf("write golden fixture: %v", err)
		}
	}
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("failed to read golden fixture %s: %v", fixturePath, err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var snap ServerSnapshot
	if err := dec.Decode(&snap); err != nil {
		t.Fatalf("golden fixture %s contains invalid/unknown ServerSnapshot fields: %v", fixturePath, err)
	}
	if len(snap.Clients) == 0 || len(snap.WinAgents) == 0 || len(snap.PostInstall.BuiltinTasks) == 0 || len(snap.PostInstall.WingetPresets) == 0 {
		t.Fatalf("golden fixture must populate clients, win_agents, post_install.builtin_tasks, and winget_presets")
	}
}

func extractTSInterfaceBlock(t *testing.T, src, name string) string {
	t.Helper()
	header := "export interface " + name + " {"
	idx := strings.Index(src, header)
	if idx < 0 {
		t.Fatalf("TS interface %q not found in webui/src/types/api.ts", name)
	}
	rest := src[idx+len(header):]
	depth := 1
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return rest[:i]
			}
		}
	}
	t.Fatalf("unterminated TS interface %q", name)
	return ""
}

func extractTSStringUnion(t *testing.T, src, name string) map[string]bool {
	t.Helper()
	re := regexp.MustCompile(`(?s)export type ` + regexp.QuoteMeta(name) + `\s*=\s*([^;]+);`)
	m := re.FindStringSubmatch(src)
	if len(m) < 2 {
		t.Fatalf("TS union type %q not found in webui/src/types/api.ts", name)
	}
	out := make(map[string]bool)
	litRe := regexp.MustCompile(`"([^"]*)"`)
	for _, lm := range litRe.FindAllStringSubmatch(m[1], -1) {
		out[lm[1]] = true
	}
	return out
}

var tsKeyLineRe = regexp.MustCompile(`(?m)^\s*([a-zA-Z0-9_]+)\??\s*:`)

func extractTSKeys(block string) map[string]bool {
	out := make(map[string]bool)
	for _, m := range tsKeyLineRe.FindAllStringSubmatch(block, -1) {
		out[m[1]] = true
	}
	return out
}

func extractGoJSONKeys(rt reflect.Type) []string {
	var keys []string
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" || tag == "" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name == "" || name == "-" {
			continue
		}
		keys = append(keys, name)
	}
	return keys
}
