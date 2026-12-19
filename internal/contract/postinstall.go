package contract

import (
	"archive/zip"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Canonical constants shared across server, Linux PXE agent, and Windows post-install runner.
// Keeping these in one package eliminates constant/schema drift across roles.
const (
	ManifestSchemaVersion = 2

	RouteSnapshot          = "/api/snapshot"
	RouteWingetResolve     = "/api/winget/resolve"
	RouteWinRunnerMeta     = "/api/runner/windows/meta"
	RouteWinRunnerBinary   = "/runner/windows/lan-deploy.exe"
	HeaderRunnerSHA256     = "X-LanDeploy-SHA256"
	HeaderRunnerVersion    = "X-LanDeploy-Version"

	PostInstallDirName               = "LanDeploy"
	PostInstallRunOnceValueName      = "LanDeployPostInstall"
	PostInstallSetupCompleteMarker   = "REM LAN-DEPLOY-POSTINSTALL"
	PostInstallSetupCompleteOrigName = "SetupComplete.landeploy.orig.cmd"
	PostInstallWindowsBaseDir        = `C:\ProgramData\LanDeploy`
	PostInstallWindowsExeName        = "lan-deploy.exe"
	PostInstallWindowsExePath        = PostInstallWindowsBaseDir + `\` + PostInstallWindowsExeName
	PostInstallWindowsNICDriversDir  = PostInstallWindowsBaseDir + `\nic-drivers`

	DefaultMaxZipFiles                   = 2000
	DefaultMaxZipBytes             int64 = 256 << 20
	MaxPostInstallLogBytes               = 64 * 1024
	MaxPostInstallScripts                = 32
	MaxPostInstallBuiltinTasks           = 64
	MaxPostInstallWingetPackages         = 32
	MaxPostInstallOnlineInstallers       = 16
	MaxAssetNameLen                      = 128
	MaxWingetPackageIDLen                = 128
	MaxOnlineInstallerURLLen             = 2048
	MaxOnlineInstallerArgsLen            = 256


	HookRunOnce       = "runonce"
	HookSetupComplete = "setupcomplete"

	// Group 1: system (Hệ thống, Hiệu năng & Phòng máy)
	BuiltinTaskPowerLabNoSleep      = "power_lab_no_sleep"
	BuiltinTaskPowerHighPerformance = "power_high_performance"
	BuiltinTaskDisableFastStartup   = "disable_fast_startup"
	BuiltinTaskTimezoneVNNTP        = "timezone_vn_ntp"
	BuiltinTaskEnableRDP            = "enable_rdp"
	BuiltinTaskEnableLongPaths      = "enable_long_paths"
	BuiltinTaskEnableNumLockStartup = "enable_numlock_startup"
	BuiltinTaskDisableAutoPlay      = "disable_autoplay"
	BuiltinTaskCleanupTemp          = "cleanup_temp"
	BuiltinTaskLANNetworkFix        = "lan_network_fix"

	// Group 2: explorer (File Explorer & Desktop)
	BuiltinTaskExplorerShowFileExt        = "explorer_show_file_ext"
	BuiltinTaskExplorerDisableGroupByDate = "explorer_disable_group_by_date"
	BuiltinTaskExplorerShowHiddenFiles    = "explorer_show_hidden_files"
	BuiltinTaskExplorerOpenThisPC         = "explorer_open_this_pc"
	BuiltinTaskExplorerClassicContextMenu = "explorer_classic_context_menu"
	BuiltinTaskExplorerShowDesktopIcons   = "explorer_show_desktop_icons"
	BuiltinTaskExplorerCompactView        = "explorer_compact_view"
	BuiltinTaskExplorerDisableRecentFiles = "explorer_disable_recent_files"
	BuiltinTaskExplorerIconsOnly          = "explorer_icons_only"
	BuiltinTaskExplorerShowTypeOverlay    = "explorer_show_type_overlay"
	BuiltinTaskExplorerFolderSizeTips     = "explorer_folder_size_tips"
	BuiltinTaskExplorerShowFullPath       = "explorer_show_full_path"
	BuiltinTaskExplorerShowEmptyDrives          = "explorer_show_empty_drives"
	BuiltinTaskExplorerShowMergeConflicts       = "explorer_show_merge_conflicts"
	BuiltinTaskExplorerDisableSyncNotifications = "explorer_disable_sync_notifications"
	BuiltinTaskExplorerDisableSharingWizard     = "explorer_disable_sharing_wizard"
	BuiltinTaskExplorerSeparateProcess          = "explorer_separate_process"
	BuiltinTaskExplorerNavExpandCurrent         = "explorer_nav_expand_current"
	BuiltinTaskExplorerNavShowAllFolders        = "explorer_nav_show_all_folders"
	BuiltinTaskExplorerShowProtectedOSFiles     = "explorer_show_protected_os_files"
	BuiltinTaskExplorerEnableCheckboxSelect     = "explorer_enable_checkbox_select"
	BuiltinTaskExplorerRestorePreviousFolders   = "explorer_restore_previous_folders"

	// Group 3: ui_input (Taskbar, Giao diện & Chuột/Phím)
	BuiltinTaskTaskbarAlignLeft         = "taskbar_align_left"
	BuiltinTaskTaskbarCleanClutter      = "taskbar_clean_clutter"
	BuiltinTaskTaskbarEndTask           = "taskbar_end_task"
	BuiltinTaskTaskbarShowSeconds       = "taskbar_show_seconds"
	BuiltinTaskEnableDarkMode           = "enable_dark_mode"
	BuiltinTaskEnableClipboardHistory   = "enable_clipboard_history"
	BuiltinTaskDisableMouseAcceleration = "disable_mouse_acceleration"
	BuiltinTaskDisableStickyKeys        = "disable_sticky_keys"

	// Group 4: privacy (Quyền riêng tư, Gỡ quảng cáo & Tối ưu)
	BuiltinTaskDisableStartWebSearch   = "disable_start_web_search"
	BuiltinTaskDisableWindowsTelemetry = "disable_windows_telemetry"
	BuiltinTaskDisableWindowsAdsTips   = "disable_windows_ads_tips"
	BuiltinTaskDisableGameDVR          = "disable_game_dvr"
)

// BuiltinTaskSpec describes a native Go post-install task built into `lan-deploy.exe postinstall`
// so operators do not need to write boilerplate PowerShell/Batch scripts for common lab setups.
type BuiltinTaskSpec struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Category    string `json:"category"`
}

// WingetPresetSpec describes a common Windows software package selectable with one click in Web UI.
type WingetPresetSpec struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// OnlineInstaller describes a direct HTTP/HTTPS .msi or .exe installer executed silently
// without requiring Microsoft Store, winget, or Windows Update (works on stripped Windows Lite images).
type OnlineInstaller struct {
	Name       string `json:"name"`
	URL        string `json:"url"`
	SilentArgs string `json:"silent_args,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
}

var builtinTaskCatalog = []BuiltinTaskSpec{
	// Group 1: system
	{
		ID:          BuiltinTaskPowerLabNoSleep,
		Title:       "Tắt Sleep & Hibernate (Phòng máy)",
		Description: "Tắt tự ngủ (standby/hibernate) và tắt ổ cứng qua powercfg để máy phòng thực hành chạy ổn định.",
		Category:    "system",
	},
	{
		ID:          BuiltinTaskPowerHighPerformance,
		Title:       "Bật gói nguồn High Performance",
		Description: "Chuyển kế hoạch nguồn Windows sang High Performance qua powercfg để máy chạy mượt tối đa.",
		Category:    "system",
	},
	{
		ID:          BuiltinTaskDisableFastStartup,
		Title:       "Tắt Fast Startup (An toàn PXE/NTFS)",
		Description: "Đặt HiberbootEnabled=0 qua Win32 Registry để phân vùng C: tắt sạch, tránh lỗi NTFS dirty khi bung ảnh lại.",
		Category:    "system",
	},
	{
		ID:          BuiltinTaskTimezoneVNNTP,
		Title:       "Múi giờ Việt Nam (UTC+7) & đồng bộ giờ",
		Description: "Đặt múi giờ SE Asia Standard Time bằng tzutil và thử đồng bộ w32tm (không báo lỗi nếu mất mạng ngoài).",
		Category:    "system",
	},
	{
		ID:          BuiltinTaskEnableRDP,
		Title:       "Bật Remote Desktop (RDP + Firewall TCP 3389)",
		Description: "Đặt fDenyTSConnections=0 qua Win32 Registry và mở Firewall TCP 3389 (LanDeploy-RDP) để điều khiển từ xa.",
		Category:    "system",
	},
	{
		ID:          BuiltinTaskEnableLongPaths,
		Title:       "Bật đường dẫn dài >260 ký tự (Long Paths)",
		Description: "Đặt LongPathsEnabled=1 giúp Git, Node.js, Python, Java không bị lỗi MAX_PATH khi giải nén/build dự án sâu.",
		Category:    "system",
	},
	{
		ID:          BuiltinTaskEnableNumLockStartup,
		Title:       "Tự động bật NumLock khi khởi động",
		Description: "Đặt InitialKeyboardIndicators=2 để cụm phím số luôn bật sẵn khi vào Windows.",
		Category:    "system",
	},
	{
		ID:          BuiltinTaskDisableAutoPlay,
		Title:       "Tắt tự chạy USB / ổ đĩa ngoài (AutoPlay/AutoRun)",
		Description: "Đặt NoDriveTypeAutoRun=0xFF giúp hạn chế lây nhiễm virus tự chạy từ USB trong phòng máy.",
		Category:    "system",
	},
	{
		ID:          BuiltinTaskCleanupTemp,
		Title:       "Dọn tệp tạm Windows (%TEMP%)",
		Description: "Xóa tệp tạm trong C:\\Windows\\Temp và %TEMP% sau khi cài xong driver/phần mềm (bỏ qua tệp đang khóa).",
		Category:    "system",
	},
	{
		ID:          BuiltinTaskLANNetworkFix,
		Title:       "Tự sửa mạng LAN & Firewall (Private + Ping/SMB nội bộ)",
		Description: "Chuyển cấu hình mạng Public sang Private và mở Firewall Ping (ICMPv4) + SMB (TCP 445) chỉ trong mạng LAN nội bộ (LocalSubnet).",
		Category:    "system",
	},

	// Group 2: explorer
	{
		ID:          BuiltinTaskExplorerShowFileExt,
		Title:       "Bật hiện đuôi file (.exe, .txt, .docx...)",
		Description: "Đặt HideFileExt=0 trong File Explorer để hiển thị đầy đủ phần mở rộng tên tệp.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerDisableGroupByDate,
		Title:       "Bỏ nhóm theo ngày (Group by Date) trong Downloads",
		Description: "Tắt tự động gom nhóm theo ngày (Today/Last week) trong thư mục Downloads và xóa cache giao diện thư mục cũ.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerShowHiddenFiles,
		Title:       "Bật hiện file & thư mục ẩn",
		Description: "Đặt Hidden=1 trong File Explorer để nhìn thấy tệp/thư mục ẩn như AppData, .git, .env.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerOpenThisPC,
		Title:       "Mở File Explorer vào thẳng This PC",
		Description: "Đặt LaunchTo=1 để mở File Explorer vào This PC thay vì Home / Quick Access.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerClassicContextMenu,
		Title:       "Bật menu chuột phải đầy đủ (Windows 11 Classic)",
		Description: "Khôi phục menu chuột phải đầy đủ như Windows 10 trên Windows 11 (không cần bấm Show more options).",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerShowDesktopIcons,
		Title:       "Hiện icon This PC, Network, Control Panel trên Desktop",
		Description: "Bật sẵn các biểu tượng hệ thống quen thuộc trên màn hình Desktop cho người dùng mới.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerCompactView,
		Title:       "Bật chế độ thu gọn Compact View (Explorer Win 11)",
		Description: "Giảm khoảng cách thừa giữa các dòng tệp/thư mục trong File Explorer Windows 11.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerDisableRecentFiles,
		Title:       "Tắt lưu lịch sử File/Thư mục mở gần đây (Quick Access)",
		Description: "Đặt ShowRecent=0 và ShowFrequent=0 để giữ File Explorer gọn gàng, riêng tư cho máy dùng chung.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerIconsOnly,
		Title:       "Luôn hiện icon, tắt xem trước ảnh thu nhỏ (Icons Only)",
		Description: "Đặt IconsOnly=1 (Always show icons, never thumbnails) để mở thư mục ảnh/video nhanh hơn.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerShowTypeOverlay,
		Title:       "Hiện biểu tượng loại tệp trên ảnh thu nhỏ (Thumbnail Icon)",
		Description: "Đặt ShowTypeOverlay=1 (Display file icon on thumbnails) trong Folder Options.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerFolderSizeTips,
		Title:       "Hiện dung lượng tệp khi rê chuột vào thư mục (Folder Tips)",
		Description: "Đặt FolderContentsInfoTip=1 (Display file size information in folder tips).",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerShowFullPath,
		Title:       "Hiển thị đường dẫn đầy đủ trên thanh tiêu đề Explorer",
		Description: "Đặt FullPath=1 trong CabinetState (Display the full path in the title bar).",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerShowEmptyDrives,
		Title:       "Hiện cả các ổ đĩa trống (bỏ ẩn Empty Drives)",
		Description: "Đặt HideDrivesWithNoMedia=0 để luôn hiển thị đầu đọc thẻ/ổ đĩa chưa có thiết bị.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerShowMergeConflicts,
		Title:       "Hiện cảnh báo trùng lặp khi gộp thư mục (Merge Conflicts)",
		Description: "Đặt HideMergeConflicts=0 để Windows luôn hỏi xác nhận khi gộp thư mục trùng tên.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerDisableSyncNotifications,
		Title:       "Tắt thông báo / quảng cáo OneDrive trong File Explorer",
		Description: "Đặt ShowSyncProviderNotifications=0 (tắt Show sync provider notifications).",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerDisableSharingWizard,
		Title:       "Tắt Sharing Wizard (dùng chia sẻ LAN & phân quyền nâng cao)",
		Description: "Đặt SharingWizardOn=0 để mở thẳng tab Advanced Sharing & NTFS Security.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerSeparateProcess,
		Title:       "Chạy cửa sổ Explorer ở tiến trình riêng (chống treo Taskbar)",
		Description: "Đặt SeparateProcess=1 (Launch folder windows in a separate process).",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerNavExpandCurrent,
		Title:       "Tự mở rộng cây thư mục hiện tại bên thanh trái (Expand to open folder)",
		Description: "Đặt NavPaneExpandToCurrentFolder=1 trên thanh điều hướng File Explorer.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerNavShowAllFolders,
		Title:       "Hiện tất cả thư mục trên thanh điều hướng trái (Show all folders)",
		Description: "Đặt NavPaneShowAllFolders=1 để hiển thị đầy đủ cây thư mục ở Navigation pane.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerShowProtectedOSFiles,
		Title:       "Hiện file hệ thống được bảo vệ (bỏ ẩn Protected OS Files)",
		Description: "Đặt ShowSuperHidden=1 (dành cho kỹ thuật viên cần xem bootmgr, pagefile, desktop.ini).",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerEnableCheckboxSelect,
		Title:       "Bật ô tick chọn nhiều tệp (Use check boxes to select items)",
		Description: "Đặt AutoCheckSelect=1 để chọn nhiều tệp/thư mục nhanh bằng ô tích.",
		Category:    "explorer",
	},
	{
		ID:          BuiltinTaskExplorerRestorePreviousFolders,
		Title:       "Khôi phục các cửa sổ thư mục cũ khi đăng nhập lại",
		Description: "Đặt PersistBrowsers=1 (Restore previous folder windows at logon).",
		Category:    "explorer",
	},

	// Group 3: ui_input
	{
		ID:          BuiltinTaskTaskbarAlignLeft,
		Title:       "Căn lề trái thanh Taskbar (Windows 11)",
		Description: "Đặt TaskbarAl=0 để đưa nút Start và biểu tượng Taskbar về góc trái quen thuộc như Windows 10.",
		Category:    "ui_input",
	},
	{
		ID:          BuiltinTaskTaskbarCleanClutter,
		Title:       "Gọn thanh Taskbar (ẩn Search, Task View, Widgets & Chat)",
		Description: "Ẩn các biểu tượng thừa trên thanh Taskbar (SearchboxTaskbarMode=0, ShowTaskViewButton=0, TaskbarDa=0, TaskbarMn=0).",
		Category:    "ui_input",
	},
	{
		ID:          BuiltinTaskTaskbarEndTask,
		Title:       "Bật nút End Task khi chuột phải ứng dụng trên Taskbar (Win 11)",
		Description: "Đặt TaskbarEndTask=1 để đóng nhanh ứng dụng treo ngay từ thanh Taskbar không cần mở Task Manager.",
		Category:    "ui_input",
	},
	{
		ID:          BuiltinTaskTaskbarShowSeconds,
		Title:       "Hiển thị giây trên đồng hồ Taskbar",
		Description: "Đặt ShowSecondsInSystemClock=1 để xem giờ:phút:giây trực tiếp ở góc khay hệ thống.",
		Category:    "ui_input",
	},
	{
		ID:          BuiltinTaskEnableDarkMode,
		Title:       "Bật giao diện tối (Dark Mode cho Windows & ứng dụng)",
		Description: "Đặt AppsUseLightTheme=0 và SystemUsesLightTheme=0 để bật Dark Mode toàn hệ thống.",
		Category:    "ui_input",
	},
	{
		ID:          BuiltinTaskEnableClipboardHistory,
		Title:       "Bật lịch sử bộ nhớ tạm Clipboard History (Win + V)",
		Description: "Đặt EnableClipboardHistory=1 để lưu nhiều mục sao chép và dán lại nhanh bằng tổ hợp Win + V.",
		Category:    "ui_input",
	},
	{
		ID:          BuiltinTaskDisableMouseAcceleration,
		Title:       "Tắt gia tốc chuột (Enhance Pointer Precision)",
		Description: "Đặt MouseSpeed/MouseThreshold1/MouseThreshold2 về 0 để con trỏ chuột di chuyển chính xác 1:1.",
		Category:    "ui_input",
	},
	{
		ID:          BuiltinTaskDisableStickyKeys,
		Title:       "Tắt cảnh báo phím dính (Sticky Keys khi nhấn Shift 5 lần)",
		Description: "Tắt hộp thoại Sticky Keys gây phiền khi gõ phím hoặc chơi/thực hành bấm Shift liên tiếp.",
		Category:    "ui_input",
	},

	// Group 4: privacy
	{
		ID:          BuiltinTaskDisableStartWebSearch,
		Title:       "Tắt tìm kiếm web Bing trong Start Menu",
		Description: "Đặt DisableSearchBoxSuggestions=1 để Start Menu chỉ tìm app/tệp nội bộ nhanh hơn, không gợi ý Bing.",
		Category:    "privacy",
	},
	{
		ID:          BuiltinTaskDisableWindowsTelemetry,
		Title:       "Tắt Windows Telemetry & Advertising ID",
		Description: "Đặt AllowTelemetry=0 và AdvertisingInfo\\Enabled=0 để giảm thu thập dữ liệu chẩn đoán và quảng cáo.",
		Category:    "privacy",
	},
	{
		ID:          BuiltinTaskDisableWindowsAdsTips,
		Title:       "Tắt quảng cáo, ứng dụng gợi ý & mẹo phiền Windows",
		Description: "Tắt ContentDeliveryManager (ứng dụng cài ngầm, gợi ý Start/Settings, mẹo màn hình khóa).",
		Category:    "privacy",
	},
	{
		ID:          BuiltinTaskDisableGameDVR,
		Title:       "Tắt Xbox Game Bar & quay nền Game DVR",
		Description: "Đặt AppCaptureEnabled=0, GameDVR_Enabled=0 và AllowGameDVR=0 để giảm tốn RAM/GPU chạy nền.",
		Category:    "privacy",
	},
}

var wingetPresetCatalog = []WingetPresetSpec{
	{
		ID:          "Google.Chrome",
		Title:       "Google Chrome",
		Description: "Trình duyệt web Google Chrome (cài silent qua winget)",
	},
	{
		ID:          "7zip.7zip",
		Title:       "7-Zip",
		Description: "Công cụ nén và giải nén nhẹ (7z, zip, rar)",
	},
	{
		ID:          "VideoLAN.VLC",
		Title:       "VLC Media Player",
		Description: "Trình phát video/âm thanh đa định dạng",
	},
	{
		ID:          "Microsoft.VisualStudioCode",
		Title:       "Visual Studio Code",
		Description: "Trình soạn thảo mã nguồn cho phòng thực hành lập trình",
	},
	{
		ID:          "Notepad++.Notepad++",
		Title:       "Notepad++",
		Description: "Trình soạn thảo văn bản/code nhẹ cho Windows",
	},
	{
		ID:          "Git.Git",
		Title:       "Git for Windows",
		Description: "Bộ công cụ quản lý mã nguồn Git + Git Bash",
	},
}

// BuiltinPostInstallTasks returns a fresh copy of the canonical native post-install tasks catalog.
func BuiltinPostInstallTasks() []BuiltinTaskSpec {
	out := make([]BuiltinTaskSpec, len(builtinTaskCatalog))
	copy(out, builtinTaskCatalog)
	return out
}

// BuiltinWingetPresets returns a fresh copy of curated one-click winget presets for the Web UI.
func BuiltinWingetPresets() []WingetPresetSpec {
	out := make([]WingetPresetSpec, len(wingetPresetCatalog))
	copy(out, wingetPresetCatalog)
	return out
}

// IsValidBuiltinTaskID reports whether id matches a supported native post-install task.
func IsValidBuiltinTaskID(id string) bool {
	for _, spec := range builtinTaskCatalog {
		if spec.ID == id {
			return true
		}
	}
	return false
}

// IsSupportedPostInstallScriptExt reports whether ext (case-insensitive) is natively executed
// by `lan-deploy.exe postinstall`: PowerShell (.ps1), Batch (.cmd/.bat), or silent MSI (.msi).
func IsSupportedPostInstallScriptExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".ps1", ".cmd", ".bat", ".msi":
		return true
	default:
		return false
	}
}

var windowsReservedDeviceNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// RunnerArtifactMeta describes the staged or hosted Windows multi-call executable.
type RunnerArtifactMeta struct {
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	Version      string `json:"version"`
	Available    bool   `json:"available"`
	SizeBytes    int64  `json:"size_bytes"`
	SHA256       string `json:"sha256"`
	DownloadPath string `json:"download_path"`
	Source       string `json:"source,omitempty"`
}

// PostInstallManifest is the typed contract written by the Linux PXE agent to
// C:\ProgramData\LanDeploy\manifest.json and consumed by `lan-deploy.exe postinstall`.
type PostInstallManifest struct {
	SchemaVersion    int               `json:"schema_version"`
	ClientID         string            `json:"client_id"`
	ServerURL        string            `json:"server_url"`
	Hook             string            `json:"hook"`
	RunnerSHA256     string            `json:"runner_sha256,omitempty"`
	NICDriversDir    string            `json:"nic_drivers_dir,omitempty"`
	DriverPack       string            `json:"driver_pack,omitempty"`
	OnlineDrivers    bool              `json:"online_drivers,omitempty"`
	DriverTool       string            `json:"driver_tool,omitempty"`
	Scripts          []string          `json:"scripts,omitempty"`
	WingetPackages   []string          `json:"winget_packages,omitempty"`
	OnlineInstallers []OnlineInstaller `json:"online_installers,omitempty"`
	BuiltinTasks     []string          `json:"builtin_tasks,omitempty"`
	Office365        *Office365Config  `json:"office365,omitempty"`
	InstallWinAgent  bool              `json:"install_win_agent,omitempty"`
	WinAgentToken    string            `json:"win_agent_token,omitempty"`
	RebootAfter      bool              `json:"reboot_after"`
	KeepStagedFiles  bool              `json:"keep_staged_files"`
}

// PostInstallFileList is returned by GET /api/postinstall/files for folder packs.
type PostInstallFileList struct {
	Kind  string   `json:"kind"`
	Name  string   `json:"name"`
	Files []string `json:"files"`
}

// ValidateSafeAssetName enforces cross-OS, HTTP, and Windows device-name safety.
func ValidateSafeAssetName(name string) error {
	if name == "" {
		return fmt.Errorf("asset name is empty")
	}
	if len(name) > MaxAssetNameLen {
		return fmt.Errorf("asset name %q exceeds %d bytes", name, MaxAssetNameLen)
	}
	if strings.TrimSpace(name) != name {
		return fmt.Errorf("asset name %q cannot have leading or trailing whitespace", name)
	}
	if strings.HasPrefix(name, ".") {
		return fmt.Errorf("asset name %q cannot start with '.'", name)
	}
	if strings.HasSuffix(name, ".") {
		return fmt.Errorf("asset name %q cannot end with '.'", name)
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("asset name %q cannot contain '..'", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("asset name %q contains control character", name)
		}
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isDigit := c >= '0' && c <= '9'
		isAllowedPunct := c == '.' || c == '-' || c == '_' || c == ' ' || c == '(' || c == ')'
		if !isAlpha && !isDigit && !isAllowedPunct {
			return fmt.Errorf("asset name %q contains illegal character %q", name, c)
		}
	}

	base := strings.ToUpper(name)
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	base = strings.TrimRight(base, " ")
	if _, reserved := windowsReservedDeviceNames[base]; reserved {
		return fmt.Errorf("asset name %q uses reserved Windows device name", name)
	}
	return nil
}

// ValidateBuiltinTasks enforces the allowlist, cap, and uniqueness of native built-in task IDs.
func ValidateBuiltinTasks(tasks []string) error {
	if len(tasks) > MaxPostInstallBuiltinTasks {
		return fmt.Errorf("too many builtin_tasks (%d > %d)", len(tasks), MaxPostInstallBuiltinTasks)
	}
	seen := make(map[string]struct{}, len(tasks))
	for _, id := range tasks {
		if !IsValidBuiltinTaskID(id) {
			return fmt.Errorf("unsupported builtin_task %q", id)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("duplicate builtin_task %q", id)
		}
		seen[id] = struct{}{}
	}
	return nil
}

// ValidateWingetPackageID validates a canonical winget package identifier (e.g. "Google.Chrome", "Notepad++.Notepad++").
func ValidateWingetPackageID(id string) error {
	if id == "" {
		return fmt.Errorf("winget package id is empty")
	}
	if len(id) > MaxWingetPackageIDLen {
		return fmt.Errorf("winget package id %q exceeds %d bytes", id, MaxWingetPackageIDLen)
	}
	if strings.TrimSpace(id) != id {
		return fmt.Errorf("winget package id %q cannot have leading or trailing whitespace", id)
	}
	if strings.HasPrefix(id, "-") || strings.HasPrefix(id, ".") || strings.HasSuffix(id, ".") || strings.Contains(id, "..") {
		return fmt.Errorf("winget package id %q has invalid format", id)
	}
	if !strings.Contains(id, ".") {
		return fmt.Errorf("winget package id %q must use Publisher.Package format (e.g. Google.Chrome)", id)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isDigit := c >= '0' && c <= '9'
		isAllowed := c == '.' || c == '-' || c == '_' || c == '+'
		if !isAlpha && !isDigit && !isAllowed {
			return fmt.Errorf("winget package id %q contains illegal character %q", id, c)
		}
	}
	return nil
}

// ValidateWingetPackages enforces bounds, character safety, and case-insensitive uniqueness on winget package IDs.
func ValidateWingetPackages(pkgs []string) error {
	if len(pkgs) > MaxPostInstallWingetPackages {
		return fmt.Errorf("too many winget_packages (%d > %d)", len(pkgs), MaxPostInstallWingetPackages)
	}
	seen := make(map[string]struct{}, len(pkgs))
	for _, id := range pkgs {
		if err := ValidateWingetPackageID(id); err != nil {
			return err
		}
		k := strings.ToLower(id)
		if _, dup := seen[k]; dup {
			return fmt.Errorf("duplicate winget package %q", id)
		}
		seen[k] = struct{}{}
	}
	return nil
}

// ValidateOnlineInstallers validates direct HTTP/HTTPS silent installer entries.
func ValidateOnlineInstallers(items []OnlineInstaller) error {
	if len(items) > MaxPostInstallOnlineInstallers {
		return fmt.Errorf("too many online_installers (%d > %d)", len(items), MaxPostInstallOnlineInstallers)
	}
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if err := ValidateSafeAssetName(item.Name); err != nil {
			return fmt.Errorf("invalid online_installer name %q: %w", item.Name, err)
		}
		k := strings.ToLower(item.Name)
		if _, dup := seen[k]; dup {
			return fmt.Errorf("duplicate online_installer name %q", item.Name)
		}
		seen[k] = struct{}{}

		rawURL := strings.TrimSpace(item.URL)
		if rawURL == "" || len(rawURL) > MaxOnlineInstallerURLLen {
			return fmt.Errorf("invalid online_installer %q URL length", item.Name)
		}
		for i := 0; i < len(rawURL); i++ {
			if rawURL[i] < 0x20 || rawURL[i] == 0x7f {
				return fmt.Errorf("online_installer %q URL contains control character", item.Name)
			}
		}
		u, err := url.Parse(rawURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("online_installer %q URL %q must be a valid http:// or https:// URL", item.Name, item.URL)
		}

		if len(item.SilentArgs) > MaxOnlineInstallerArgsLen {
			return fmt.Errorf("online_installer %q silent_args exceeds %d bytes", item.Name, MaxOnlineInstallerArgsLen)
		}
		for i := 0; i < len(item.SilentArgs); i++ {
			if item.SilentArgs[i] < 0x20 || item.SilentArgs[i] == 0x7f {
				return fmt.Errorf("online_installer %q silent_args contains control character", item.Name)
			}
		}
		if _, err := SplitCommandArgs(item.SilentArgs); err != nil {
			return fmt.Errorf("online_installer %q silent_args: %w", item.Name, err)
		}

		if sha := strings.TrimSpace(item.SHA256); sha != "" {
			if len(sha) != 64 {
				return fmt.Errorf("online_installer %q sha256 must be 64 hex characters", item.Name)
			}
			if _, err := hex.DecodeString(sha); err != nil {
				return fmt.Errorf("online_installer %q sha256 is not valid hex", item.Name)
			}
		}
	}
	return nil
}

// SplitCommandArgs splits a command-line argument string into tokens, respecting double quotes,
// without invoking cmd.exe or a shell interpreter.
func SplitCommandArgs(raw string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inQuote := false
	tokenStarted := false

	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '"':
			inQuote = !inQuote
			tokenStarted = true
		case (c == ' ' || c == '\t') && !inQuote:
			if tokenStarted {
				args = append(args, cur.String())
				cur.Reset()
				tokenStarted = false
			}
		default:
			cur.WriteByte(c)
			tokenStarted = true
		}
	}
	if inQuote {
		return nil, fmt.Errorf("unterminated double quote in arguments")
	}
	if tokenStarted {
		args = append(args, cur.String())
	}
	return args, nil
}

// ValidateManifest validates a PostInstallManifest on both the staging agent and Windows runner.
func ValidateManifest(m PostInstallManifest) error {
	if m.SchemaVersion < 1 || m.SchemaVersion > ManifestSchemaVersion {
		return fmt.Errorf("unsupported manifest schema_version %d", m.SchemaVersion)
	}
	if strings.TrimSpace(m.ClientID) == "" {
		return fmt.Errorf("manifest client_id is required")
	}
	u, err := url.Parse(strings.TrimSpace(m.ServerURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid manifest server_url %q", m.ServerURL)
	}
	if m.Hook != "" && m.Hook != HookRunOnce && m.Hook != HookSetupComplete {
		return fmt.Errorf("invalid manifest hook %q", m.Hook)
	}
	if m.DriverPack != "" {
		if err := ValidateSafeAssetName(m.DriverPack); err != nil {
			return fmt.Errorf("invalid driver_pack: %w", err)
		}
	}
	if m.DriverTool != "" {
		if err := ValidateSafeAssetName(m.DriverTool); err != nil {
			return fmt.Errorf("invalid driver_tool: %w", err)
		}
	}
	if len(m.Scripts) > MaxPostInstallScripts {
		return fmt.Errorf("too many scripts (%d > %d)", len(m.Scripts), MaxPostInstallScripts)
	}
	seen := make(map[string]struct{}, len(m.Scripts))
	for _, s := range m.Scripts {
		if err := ValidateSafeAssetName(s); err != nil {
			return fmt.Errorf("invalid script %q: %w", s, err)
		}
		if !IsSupportedPostInstallScriptExt(filepath.Ext(s)) {
			return fmt.Errorf("script %q must end with .msi, .ps1, .cmd, or .bat", s)
		}
		k := strings.ToLower(s)
		if _, dup := seen[k]; dup {
			return fmt.Errorf("duplicate script %q", s)
		}
		seen[k] = struct{}{}
	}
	if err := ValidateWingetPackages(m.WingetPackages); err != nil {
		return err
	}
	if err := ValidateOnlineInstallers(m.OnlineInstallers); err != nil {
		return err
	}
	if err := ValidateBuiltinTasks(m.BuiltinTasks); err != nil {
		return err
	}
	if m.Office365 != nil && m.Office365.Enabled {
		if err := ValidateOffice365Config(m.Office365); err != nil {
			return fmt.Errorf("office365: %w", err)
		}
	}
	return nil
}

// MarshalManifest validates and encodes m as deterministic CRLF-terminated UTF-8 JSON.
func MarshalManifest(m PostInstallManifest) ([]byte, error) {
	if m.SchemaVersion == 0 {
		m.SchemaVersion = ManifestSchemaVersion
	}
	if m.Hook == "" {
		m.Hook = HookRunOnce
	}
	m.ServerURL = strings.TrimRight(strings.TrimSpace(m.ServerURL), "/")
	if err := ValidateManifest(m); err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\r', '\n'), nil
}

// ParseManifest decodes and validates a manifest.json payload.
func ParseManifest(raw []byte) (PostInstallManifest, error) {
	// Strip optional UTF-8 BOM for compatibility with tools that emit BOM.
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		raw = raw[3:]
	}
	var m PostInstallManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return PostInstallManifest{}, fmt.Errorf("decode manifest.json: %w", err)
	}
	if err := ValidateManifest(m); err != nil {
		return PostInstallManifest{}, err
	}
	return m, nil
}

// SanitizeRelPath validates a relative archive or HTTP file-list entry against traversal.
func SanitizeRelPath(raw string) (string, error) {
	norm := strings.ReplaceAll(raw, `\`, "/")
	if strings.HasPrefix(norm, "/") {
		return "", fmt.Errorf("absolute path not allowed: %q", raw)
	}
	parts := strings.Split(norm, "/")
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", fmt.Errorf("path traversal '..' not allowed: %q", raw)
		}
		if strings.ContainsRune(p, ':') || strings.ContainsRune(p, 0) {
			return "", fmt.Errorf("illegal character in path segment %q", p)
		}
		clean = append(clean, p)
	}
	return filepath.Join(clean...), nil
}

// ExtractZipSafely extracts zipPath into destDir enforcing Zip-Slip protection,
// symlink skipping, file count bounds, and uncompressed byte bounds identically
// on both Linux (agent staging) and Windows (postinstall runner).
func ExtractZipSafely(zipPath, destDir string, maxFiles int, maxBytes int64) (int, int64, error) {
	if maxFiles <= 0 {
		maxFiles = DefaultMaxZipFiles
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxZipBytes
	}
	if strings.TrimSpace(zipPath) == "" || strings.TrimSpace(destDir) == "" {
		return 0, 0, fmt.Errorf("extract zip: zipPath and destDir are required")
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return 0, 0, fmt.Errorf("extract zip: create destDir: %w", err)
	}
	destAbs, err := filepath.Abs(destDir)
	if err != nil {
		return 0, 0, fmt.Errorf("extract zip: abs destDir: %w", err)
	}
	destReal, err := filepath.EvalSymlinks(destAbs)
	if err != nil {
		return 0, 0, fmt.Errorf("extract zip: eval destDir symlinks: %w", err)
	}
	destPrefix := destReal + string(os.PathSeparator)

	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, 0, fmt.Errorf("extract zip: open archive: %w", err)
	}
	defer r.Close()

	fileCount := 0
	var totalBytes int64
	for _, f := range r.File {
		if f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		rel, err := SanitizeRelPath(f.Name)
		if err != nil {
			return fileCount, totalBytes, fmt.Errorf("extract zip: unsafe entry %q: %w", f.Name, err)
		}
		if rel == "" {
			continue
		}
		targetPath := filepath.Clean(filepath.Join(destReal, rel))
		if targetPath != destReal && !strings.HasPrefix(targetPath, destPrefix) {
			return fileCount, totalBytes, fmt.Errorf("extract zip: entry %q escapes destination", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return fileCount, totalBytes, err
			}
			continue
		}

		fileCount++
		if fileCount > maxFiles {
			return fileCount, totalBytes, fmt.Errorf("extract zip: file count exceeds limit of %d", maxFiles)
		}

		parentDir := filepath.Dir(targetPath)
		if err := os.MkdirAll(parentDir, 0o755); err != nil {
			return fileCount, totalBytes, err
		}
		parentReal, err := filepath.EvalSymlinks(parentDir)
		if err != nil {
			return fileCount, totalBytes, err
		}
		if parentReal != destReal && !strings.HasPrefix(parentReal, destPrefix) {
			return fileCount, totalBytes, fmt.Errorf("extract zip: parent for %q escapes destination", f.Name)
		}

		n, err := extractOne(f, targetPath, maxBytes-totalBytes)
		totalBytes += n
		if err != nil {
			return fileCount, totalBytes, err
		}
	}
	return fileCount, totalBytes, nil
}

func extractOne(f *zip.File, targetPath string, remaining int64) (int64, error) {
	if remaining < 0 {
		return 0, fmt.Errorf("extract zip: total size exceeds byte limit")
	}
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()

	out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	defer out.Close()

	n, err := io.Copy(out, io.LimitReader(rc, remaining+1))
	if err != nil {
		return n, err
	}
	if n > remaining {
		_ = out.Close()
		_ = os.Remove(targetPath)
		return n, fmt.Errorf("extract zip: total extracted size exceeds byte limit")
	}
	return n, out.Close()
}

// TrimUTF8Tail returns the last maxBytes of b without splitting a multi-byte UTF-8 rune.
// Enforces a single consistent cap (MaxPostInstallLogBytes) across server and Windows runner.
func TrimUTF8Tail(b []byte, maxBytes int) []byte {
	if maxBytes <= 0 {
		maxBytes = MaxPostInstallLogBytes
	}
	if len(b) <= maxBytes {
		return append([]byte(nil), b...)
	}
	start := len(b) - maxBytes
	for start < len(b) && (b[start]&0xC0) == 0x80 {
		start++
	}
	out := make([]byte, len(b)-start)
	copy(out, b[start:])
	return out
}

// IsValidPEHeader checks that header starts with the DOS "MZ" signature, and when
// at least 64 bytes with an in-bounds e_lfanew are present, also validates the "PE\0\0" marker.
func IsValidPEHeader(header []byte) bool {
	if len(header) < 2 || header[0] != 'M' || header[1] != 'Z' {
		return false
	}
	if len(header) >= 64 {
		peOff := int(binary.LittleEndian.Uint32(header[0x3C:0x40]))
		if peOff > 0 && peOff+4 <= len(header) {
			return header[peOff] == 'P' && header[peOff+1] == 'E' && header[peOff+2] == 0 && header[peOff+3] == 0
		}
	}
	return true
}

// BuildDirectRunOnceCommand returns the Windows RunOnce command invoking the native
// multi-call executable directly without a cmd.exe -> powershell.exe wrapper chain.
func BuildDirectRunOnceCommand(exePath, baseDir string) string {
	return fmt.Sprintf(`"%s" postinstall -base-dir "%s"`, exePath, baseDir)
}
