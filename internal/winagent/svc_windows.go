//go:build windows

package winagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"lan-deploy/internal/contract"
)

var (
	advapi32DLL                = syscall.NewLazyDLL("advapi32.dll")
	procStartServiceCtrlDispW  = advapi32DLL.NewProc("StartServiceCtrlDispatcherW")
	procRegisterServiceCtrlExW = advapi32DLL.NewProc("RegisterServiceCtrlHandlerExW")
	procSetServiceStatus       = advapi32DLL.NewProc("SetServiceStatus")
)

const (
	serviceWin32OwnProcess = 0x00000010
	serviceStartPending    = 0x00000002
	serviceStopPending     = 0x00000003
	serviceRunning         = 0x00000004
	serviceStopped         = 0x00000001
	serviceAcceptStop      = 0x00000001
	serviceAcceptShutdown  = 0x00000004
	serviceControlStop     = 0x00000001
	serviceControlShutdown = 0x00000005
)

type serviceTableEntryW struct {
	ServiceName *uint16
	ServiceProc uintptr
}

type serviceStatus struct {
	ServiceType             uint32
	CurrentState            uint32
	ControlsAccepted        uint32
	Win32ExitCode           uint32
	ServiceSpecificExitCode uint32
	CheckPoint              uint32
	WaitHint                uint32
}

var (
	svcMu       sync.Mutex
	svcWorkerFn func(context.Context) error
	svcCancel   context.CancelFunc
	svcStatusH  uintptr
)

func setWinServiceStatus(state uint32) {
	svcMu.Lock()
	h := svcStatusH
	svcMu.Unlock()
	if h == 0 {
		return
	}
	st := serviceStatus{
		ServiceType:  serviceWin32OwnProcess,
		CurrentState: state,
	}
	if state == serviceRunning {
		st.ControlsAccepted = serviceAcceptStop | serviceAcceptShutdown
	}
	_, _, _ = procSetServiceStatus.Call(h, uintptr(unsafe.Pointer(&st)))
}

func svcCtrlHandler(control, eventType, eventData, context uintptr) uintptr {
	switch uint32(control) {
	case serviceControlStop, serviceControlShutdown:
		setWinServiceStatus(serviceStopPending)
		svcMu.Lock()
		cancel := svcCancel
		svcMu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
	return 0
}

func svcMain(argc uint32, argv **uint16) uintptr {
	namePtr, _ := syscall.UTF16PtrFromString(contract.WinAgentServiceName)
	handlerCb := syscall.NewCallback(svcCtrlHandler)
	h, _, _ := procRegisterServiceCtrlExW.Call(uintptr(unsafe.Pointer(namePtr)), handlerCb, 0)
	if h == 0 {
		return 0
	}
	svcMu.Lock()
	svcStatusH = h
	svcMu.Unlock()
	setWinServiceStatus(serviceStartPending)

	ctx, cancel := context.WithCancel(context.Background())
	svcMu.Lock()
	svcCancel = cancel
	fn := svcWorkerFn
	svcMu.Unlock()

	setWinServiceStatus(serviceRunning)
	var runErr error
	if fn != nil {
		runErr = fn(ctx)
	}
	cancel()
	// Windows SCM only executes `sc failure` restart actions on a crash/non-zero exit,
	// NOT when SERVICE_STOPPED is reported with exit code 0.
	if errors.Is(runErr, errSelfUpdated) {
		os.Exit(1)
	}
	setWinServiceStatus(serviceStopped)
	return 0
}

func runAsWindowsService(_ context.Context, worker func(context.Context) error) error {
	svcMu.Lock()
	svcWorkerFn = worker
	svcMu.Unlock()

	namePtr, err := syscall.UTF16PtrFromString(contract.WinAgentServiceName)
	if err != nil {
		return err
	}
	table := []serviceTableEntryW{
		{ServiceName: namePtr, ServiceProc: syscall.NewCallback(svcMain)},
		{ServiceName: nil, ServiceProc: 0},
	}
	r, _, callErr := procStartServiceCtrlDispW.Call(uintptr(unsafe.Pointer(&table[0])))
	if r == 0 {
		return fmt.Errorf("StartServiceCtrlDispatcherW thất bại: %w", callErr)
	}
	return nil
}

func installWindowsService(exePath, configDir string, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	binPath := fmt.Sprintf(`"%s" winagent -service -config-dir "%s"`, exePath, configDir)
	_ = exec.CommandContext(ctx, "sc.exe", "stop", contract.WinAgentServiceName).Run()
	_ = exec.CommandContext(ctx, "sc.exe", "delete", contract.WinAgentServiceName).Run()

	if out, err := exec.CommandContext(ctx, "sc.exe", "create", contract.WinAgentServiceName,
		"binPath=", binPath,
		"start=", "auto",
		"DisplayName=", contract.WinAgentServiceDisplayName,
	).CombinedOutput(); err != nil {
		return fmt.Errorf("sc create thất bại: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	// Configure SCM auto-restart on non-zero exit so self-update (os.Exit(1)) restarts on the new binary.
	_ = exec.CommandContext(ctx, "sc.exe", "failure", contract.WinAgentServiceName, "reset=", "60", "actions=", "restart/3000/restart/5000/restart/10000").Run()
	if out, err := exec.CommandContext(ctx, "sc.exe", "start", contract.WinAgentServiceName).CombinedOutput(); err != nil {
		return fmt.Errorf("sc start thất bại: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	_, _ = fmt.Fprintf(stdout, "[OK] Đã cài đặt và khởi chạy Windows Service %s.\n", contract.WinAgentServiceName)
	return nil
}

func uninstallWindowsService(configDir string, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "sc.exe", "stop", contract.WinAgentServiceName).Run()
	_ = exec.CommandContext(ctx, "sc.exe", "delete", contract.WinAgentServiceName).Run()
	_, _ = fmt.Fprintf(stdout, "[OK] Đã gỡ Windows Service %s.\n", contract.WinAgentServiceName)
	return scheduleDetachedUninstall(configDir)
}

const (
	winDetachedProcess = 0x00000008
	winCreateNoWindow  = 0x08000000
)

func scheduleDetachedUninstall(configDir string) error {
	cmd := exec.CommandContext(context.Background(), "cmd.exe")
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: winDetachedProcess | winCreateNoWindow,
		CmdLine:       buildDetachedUninstallCmdLine(configDir),
	}
	return cmd.Start()
}

func triggerWindowsPowerAction(action string) error {
	var flag string
	switch action {
	case "reboot":
		flag = "/r"
	case "shutdown":
		flag = "/s"
	default:
		return fmt.Errorf("hành động nguồn không hợp lệ: %s", action)
	}
	cmd := exec.CommandContext(context.Background(), "shutdown.exe", flag, "/t", "5", "/f")
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}

func collectPlatformModelAndOS() (string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		`$cs = Get-CimInstance Win32_ComputerSystem -ErrorAction SilentlyContinue; $os = Get-CimInstance Win32_OperatingSystem -ErrorAction SilentlyContinue; Write-Output (($cs.Manufacturer + ' ' + $cs.Model).Trim() + '|' + ($os.Caption).Trim())`,
	).Output()
	if err != nil {
		return "", "Windows"
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "|", 2)
	model := strings.TrimSpace(parts[0])
	osVer := "Windows"
	if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
		osVer = strings.TrimSpace(parts[1])
	}
	return model, osVer
}
