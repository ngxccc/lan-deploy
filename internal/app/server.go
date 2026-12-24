package app

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/desktop"
	"lan-deploy/internal/hostops"
	"lan-deploy/internal/iscsi"
	"lan-deploy/internal/pxe"
	"lan-deploy/internal/server"
)

// RunServer parses Control Server CLI flags and runs the HTTP/WebUI + PXE server until interrupted.
func RunServer(ctx context.Context, version string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	if stderr != nil {
		fs.SetOutput(stderr)
	}
	modeFlag := fs.String("mode", string(contract.DHCPModeProxy), "Chế độ DHCP: proxy (mạng LAN có sẵn router) hoặc standalone (mạng phòng máy cô lập)")
	ipFlag := fs.String("ip", "", "Địa chỉ IPv4 máy chủ (để trống để tự động nhận diện hoặc đọc từ config.json)")
	ifaceFlag := fs.String("iface", "", "Tên card mạng (ví dụ: eth0, Ethernet)")
	httpPortFlag := fs.Int("http-port", 8080, "Cổng HTTP cho Web UI và tải ảnh")
	iscsiPortFlag := fs.Int("iscsi-port", iscsi.DefaultPort, "Cổng TCP iSCSI read-only để mount WinPE ISO qua sanhook (0 = tắt)")
	dirFlag := fs.String("dir", ".", "Thư mục gốc chứa bin/, bootassets/, state/, data/")
	configFlag := fs.String("config", "", "Đường dẫn file lưu cấu hình JSON (mặc định: <dir>/state/config.json)")
	poolStartFlag := fs.String("pool-start", "", "IP đầu dải cấp phát (chỉ dùng cho chế độ standalone)")
	poolEndFlag := fs.String("pool-end", "", "IP cuối dải cấp phát (chỉ dùng cho chế độ standalone)")
	maskFlag := fs.String("mask", "255.255.255.0", "Subnet mask (chỉ dùng cho chế độ standalone)")
	noPXEFlag := fs.Bool("no-pxe", false, "Không khởi chạy dịch vụ PXE/DHCP/TFTP lúc khởi động")
	noFirewallFlag := fs.Bool("no-firewall", false, "Bỏ qua bước tự động mở rule firewall")
	winRunnerFlag := fs.String("win-runner", "", "Đường dẫn binary Windows lan-deploy-agent.exe cho Post-Install (tự tìm nếu để trống)")
	noBrowserFlag := fs.Bool("no-browser", false, "Không tự mở trình duyệt web khi khởi động")
	if err := fs.Parse(args); err != nil {
		return err
	}

	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})

	dhcpMode := contract.DHCPMode(strings.ToLower(strings.TrimSpace(*modeFlag)))
	if visited["mode"] && dhcpMode != contract.DHCPModeProxy && dhcpMode != contract.DHCPModeStandalone {
		return fmt.Errorf("chế độ -mode không hợp lệ (%q): chỉ hỗ trợ 'proxy' hoặc 'standalone'", *modeFlag)
	}

	rootDir, err := filepath.Abs(*dirFlag)
	if err != nil {
		return fmt.Errorf("đường dẫn thư mục -dir không hợp lệ: %w", err)
	}

	consoleLogs := server.NewConsoleLogHub(500)
	origLogOut := log.Writer()
	log.SetOutput(io.MultiWriter(origLogOut, consoleLogs))
	defer log.SetOutput(origLogOut)

	scanner := server.NewScanner(rootDir)
	_, _ = hostops.InitRuntimeDirs(rootDir)
	configPath := strings.TrimSpace(*configFlag)
	if configPath == "" {
		configPath = scanner.ConfigPath()
	}

	// Open ConfigStore using initial mode (re-synced once RuntimeNetworkManager resolves saved vs CLI mode).
	initialStoreMode := contract.DHCPModeProxy
	if visited["mode"] {
		initialStoreMode = dhcpMode
	}
	cfgStore, cfgWarnings, err := server.OpenConfigStore(configPath, initialStoreMode)
	if err != nil {
		log.Printf("[Cảnh báo] Không thể khôi phục cấu hình từ %s (%v) — dùng cấu hình mặc định (giữ nguyên file cũ).", configPath, err)
	} else if _, restored := cfgStore.Status(); restored {
		log.Printf("[Config] Đã khôi phục cấu hình triển khai từ %s.", configPath)
	}
	for _, w := range cfgWarnings {
		log.Printf("[Cảnh báo] %s", w)
	}
	if initPIN := cfgStore.InitialAdminPIN(); initPIN != "" {
		log.Printf("[Auth] Mã PIN Admin khởi tạo lần đầu: %s — dùng để đăng nhập Web UI từ máy khác trên LAN (truy cập localhost tự động có quyền Admin; đổi PIN trong tab Cấu hình).", initPIN)
	}
	cfgStore.InitImageFromScanner(scanner)

	cliNet := CLIStartupNetwork{
		Mode:         dhcpMode,
		IP:           *ipFlag,
		Interface:    *ifaceFlag,
		PoolStart:    *poolStartFlag,
		PoolEnd:      *poolEndFlag,
		Mask:         *maskFlag,
		NoPXE:        *noPXEFlag,
		SetMode:      visited["mode"],
		SetIP:        visited["ip"],
		SetInterface: visited["iface"],
		SetPoolStart: visited["pool-start"],
		SetPoolEnd:   visited["pool-end"],
		SetMask:      visited["mask"],
		SetNoPXE:     visited["no-pxe"],
	}

	rtNet, err := NewRuntimeNetworkManager(cliNet, RuntimeNetworkOptions{
		HTTPPort:      *httpPortFlag,
		RootDir:       rootDir,
		BootAssetsDir: scanner.BootAssetsDir(),
		WinPEISOs:     scanner.ScanWinPEISOs,
		ConfigStore:   cfgStore,
		Logf:          log.Printf,
	})
	if err != nil {
		return fmt.Errorf("không thể xác định cấu hình mạng máy chủ: %w", err)
	}

	// Sync ConfigStore mode with the resolved runtime mode (e.g. saved Standalone restored on matching NIC).
	cfgStore.SetMode(rtNet.CurrentMode())

	machinesPath := filepath.Join(filepath.Dir(configPath), "machines.json")
	machineStore, mErr := server.OpenMachineStore(machinesPath)
	if mErr != nil {
		log.Printf("[Cảnh báo] Không thể đọc danh bạ máy từ %s (%v) — dùng danh bạ trống (giữ nguyên file cũ).", machinesPath, mErr)
	}

	queueMgr := server.NewQueueManager(server.QueueOptions{
		ConfigStore:   cfgStore,
		MachineStore:  machineStore,
		Scanner:       scanner,
		Multicast:     server.NewNativeMulticastService(nil, log.Printf),
		ServerIP:      rtNet.CurrentServerIP(),
		InterfaceName: rtNet.CurrentInterface(),
	})
	defer queueMgr.CancelMulticast()
	rtNet.opts.QueueManager = queueMgr

	// Setup firewall rules unless disabled.
	firewallApplied := false
	smbFirewallApplied := false
	if !*noFirewallFlag {
		fwCtx, fwCancel := context.WithTimeout(context.Background(), 15*time.Second)
		if err := hostops.EnsurePXEFirewallRules(fwCtx, *httpPortFlag); err != nil {
			log.Printf("[Cảnh báo] Không thể tự động cấu hình firewall (cần quyền root/Administrator): %v", err)
		} else {
			firewallApplied = true
			log.Printf("[Firewall] Đã mở các cổng PXE/TFTP/HTTP (%d).", *httpPortFlag)
		}
		fwCancel()
		if strings.TrimSpace(queueMgr.Config().SMBShareURL) != "" {
			smbCtx, smbCancel := context.WithTimeout(context.Background(), 15*time.Second)
			if err := hostops.EnsureSMBFirewallRule(smbCtx); err != nil {
				log.Printf("[Cảnh báo] Không thể tự động mở Firewall TCP 445 cho SMB: %v", err)
			} else {
				smbFirewallApplied = true
				log.Printf("[Firewall] Đã mở cổng SMB (TCP 445).")
			}
			smbCancel()
		}
	}

	if ctx == nil {
		ctx = context.Background()
	}
	baseCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	runCtx, stopSignals := signal.NotifyContext(baseCtx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	go queueMgr.StartStaleReaper(runCtx, server.DefaultClientReapInterval, server.DefaultClientStaleTimeout)

	// Start PXE gracefully (on error/standby, HTTP Web UI still opens so user can inspect and adjust NIC/mode).
	rtNet.Start(runCtx)

	discSvc := server.NewWinAgentDiscoveryServer(server.WinAgentDiscoveryOptions{
		GetServerIP:     rtNet.CurrentServerIP,
		HTTPPort:        *httpPortFlag,
		Version:         version,
		GetClusterToken: cfgStore.AgentToken,
		Logf:            log.Printf,
	})
	if err := discSvc.Start(runCtx); err != nil {
		log.Printf("[Discovery] Không thể mở UDP discovery cổng %d: %v (Windows Agent vẫn kết nối trực tiếp qua IP)", 18088, err)
	} else {
		log.Printf("[Discovery] Đã mở UDP Auto-Discovery cho Windows Agent (cổng 18088).")
	}
	defer discSvc.Stop()

	startupExePath := ""
	if exePath, err := os.Executable(); err == nil && strings.TrimSpace(exePath) != "" {
		if resolved, rErr := filepath.EvalSymlinks(exePath); rErr == nil && resolved != "" {
			exePath = resolved
		}
		startupExePath = exePath
		server.CleanupStaleOldBinary(exePath)
		server.CleanupStaleOldBinary(filepath.Join(filepath.Dir(exePath), contract.PostInstallWindowsExeName))
	}

	var restartRequested atomic.Bool
	var httpHandler *server.HTTPHandler
	srvUpdater := server.NewServerUpdater(server.ServerUpdaterOptions{
		CurrentVersion: version,
		BootAssetsDir:  scanner.BootAssetsDir(),
		RuntimeDir:     rootDir,
		ExecutablePath: func() (string, error) {
			if startupExePath != "" {
				return startupExePath, nil
			}
			return os.Executable()
		},
		IsBusy:      queueMgr.ActiveImagingBusyReason,
		AutoRestart: startupExePath != "",
		OnChange: func() {
			if httpHandler != nil {
				httpHandler.NotifyStateChange()
			}
		},
	})

	var iscsiSrv *iscsi.Server
	activeISCSIPort := 0
	if *iscsiPortFlag > 0 {
		iscsiSrv = iscsi.NewServer(fmt.Sprintf(":%d", *iscsiPortFlag), server.NewWinPEISOTargetResolver(scanner))
		if boundPort, ierr := iscsiSrv.ListenAndStart(runCtx); ierr != nil {
			log.Printf("[iSCSI] Cảnh báo không thể mở cổng :%d (%v) — tiếp tục chạy WinPE wimboot không kèm sanhook.", *iscsiPortFlag, ierr)
			iscsiSrv = nil
		} else {
			activeISCSIPort = boundPort
			log.Printf("[iSCSI] Đang phục vụ WinPE ISO read-only trên TCP :%d (sanhook tự động).", activeISCSIPort)
		}
	}

	httpHandler = server.NewHTTPHandler(queueMgr, scanner, server.HTTPOptions{
		ISCSIPort:         activeISCSIPort,
		ServerIP:          rtNet.CurrentServerIP(),
		InterfaceName:     rtNet.CurrentInterface(),
		HTTPPort:          *httpPortFlag,
		Version:           version,
		WindowsRunnerPath: strings.TrimSpace(*winRunnerFlag),
		IPXEGenerator: func() string {
			return pxe.GenerateIPXEScript(rtNet.CurrentServerIP(), *httpPortFlag, scanner.ScanWinPEISOs())
		},
		GRUBGenerator: func() string {
			return pxe.GenerateGRUBConfig(rtNet.CurrentServerIP(), *httpPortFlag, scanner.ScanWinPEISOs())
		},
		PXEActive:       rtNet.IsPXEActive,
		RuntimeNetwork:  rtNet,
		DiscoveryActive: discSvc.IsRunning,
		ServerUpdater:   srvUpdater,
		OnRestartRequested: func() {
			if startupExePath == "" {
				return
			}
			if restartRequested.CompareAndSwap(false, true) {
				log.Println("[Update] Đang khởi động lại LAN Deploy để áp dụng phiên bản mới...")
				cancelRun()
			}
		},
		ConsoleLogs: consoleLogs,
	})
	defer httpHandler.Close()

	// Non-blocking startup bootstrap for missing bin/ or bootassets/ files, plus update check.
	// Never overwrites existing local files and fails quietly on air-gapped LANs.
	go func() {
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-runCtx.Done():
			return
		}
		bootCtx, cancel := context.WithTimeout(runCtx, 10*time.Second)
		defer cancel()
		if st, err := srvUpdater.BootstrapMissing(bootCtx); err == nil && st.UpdateAvailable {
			log.Printf("[Update] Phát hiện bản cập nhật mới: %s (mở Web UI để cập nhật 1-click).", st.ReleaseName)
		}
	}()

	httpSrv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *httpPortFlag),
		Handler:           httpHandler,
		BaseContext:       func(net.Listener) context.Context { return runCtx },
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       0,
		WriteTimeout:      0,
		IdleTimeout:       60 * time.Second,
	}

	ln, err := listenTCPWithRetry(ctx, httpSrv.Addr, 15, 200*time.Millisecond)
	if err != nil {
		_ = rtNet.Stop()
		if firewallApplied {
			fwCtx, fwCancel := context.WithTimeout(context.Background(), 15*time.Second)
			_ = hostops.RemoveAllFirewallRules(fwCtx, *httpPortFlag)
			fwCancel()
		}
		return fmt.Errorf("không thể mở cổng HTTP :%d: %w", *httpPortFlag, err)
	}

	if stdout == nil {
		stdout = os.Stdout
	}
	openBrowser := desktop.ShouldOpenBrowser(*noBrowserFlag, runtime.GOOS, desktop.IsCIEnv())
	printBanner(io.MultiWriter(stdout, consoleLogs), rtNet.Status(), rootDir, openBrowser, scanner)

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	localURL := fmt.Sprintf("http://127.0.0.1:%d", *httpPortFlag)
	if openBrowser {
		if err := desktop.OpenDefaultBrowser(localURL); err != nil {
			log.Printf("[Desktop] Không thể tự mở trình duyệt (%s): %v", localURL, err)
		} else {
			log.Printf("[Desktop] Đã mở trình duyệt mặc định (%s).", localURL)
		}
	}

	var serveErr error
	select {
	case <-runCtx.Done():
		log.Println("\nĐang dừng máy chủ LAN Deploy...")
	case err := <-errCh:
		if err != nil {
			serveErr = err
			log.Printf("Lỗi máy chủ HTTP: %v", err)
		}
	}

	cancelRun()

	httpHandler.Close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("Lỗi tắt HTTP server: %v", err)
		_ = httpSrv.Close()
	}

	if err := rtNet.Stop(); err != nil {
		log.Printf("Lỗi tắt dịch vụ PXE: %v", err)
	}

	discSvc.Stop()
	if iscsiSrv != nil {
		if err := iscsiSrv.Close(); err != nil {
			log.Printf("Lỗi tắt iSCSI server: %v", err)
		}
	}
	queueMgr.CancelMulticast()
	if machineStore != nil {
		if err := machineStore.Close(); err != nil {
			log.Printf("Cảnh báo flush danh bạ máy khi tắt server: %v", err)
		}
	}

	if restartRequested.Load() && startupExePath != "" {
		relaunchArgs := buildRestartArgs(os.Args[1:])
		log.Printf("[Update] Khởi chạy lại %s %s", startupExePath, strings.Join(relaunchArgs, " "))
		if err := relaunchSelf(startupExePath, relaunchArgs); err != nil {
			return fmt.Errorf("không thể tự khởi động lại server: %w", err)
		}
		return nil
	}

	if firewallApplied {
		fwCtx, fwCancel := context.WithTimeout(context.Background(), 10*time.Second)
		var fwErr error
		if smbFirewallApplied || runtime.GOOS != "windows" {
			fwErr = hostops.RemoveAllFirewallRules(fwCtx, *httpPortFlag)
		} else {
			fwErr = hostops.RemoveWindowsFirewallRules(fwCtx, nil, hostops.StandardFirewallRules(*httpPortFlag, false))
		}
		fwCancel()
		if fwErr != nil {
			log.Printf("Cảnh báo dọn dẹp firewall: %v", fwErr)
		} else {
			log.Println("[Firewall] Đã gỡ bỏ các rule tạm thời.")
		}
	}

	if serveErr != nil {
		return fmt.Errorf("máy chủ HTTP dừng bất thường: %w", serveErr)
	}

	log.Println("LAN Deploy đã dừng an toàn.")
	return nil
}

func listenTCPWithRetry(ctx context.Context, addr string, attempts int, delay time.Duration) (net.Listener, error) {
	if attempts < 1 {
		attempts = 1
	}
	var lc net.ListenConfig
	var lastErr error
	for i := 0; i < attempts; i++ {
		ln, err := lc.Listen(ctx, "tcp", addr)
		if err == nil {
			return ln, nil
		}
		lastErr = err
		if i == attempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
	return nil, lastErr
}

func resolveStandalonePool(serverIP net.IP, startFlag, endFlag string) (net.IP, net.IP) {
	ip4 := serverIP.To4()
	var startIP, endIP net.IP
	if strings.TrimSpace(startFlag) != "" {
		startIP = net.ParseIP(strings.TrimSpace(startFlag)).To4()
	}
	if strings.TrimSpace(endFlag) != "" {
		endIP = net.ParseIP(strings.TrimSpace(endFlag)).To4()
	}
	if startIP == nil && ip4 != nil {
		startIP = net.IPv4(ip4[0], ip4[1], ip4[2], 100)
	}
	if endIP == nil && ip4 != nil {
		endIP = net.IPv4(ip4[0], ip4[1], ip4[2], 200)
	}
	return startIP, endIP
}

func printBanner(w io.Writer, st contract.RuntimeNetworkStatus, rootDir string, openBrowser bool, scanner *server.Scanner) {
	modeLabel := "ProxyDHCP (An toàn mạng LAN trường học — Bắt buộc duyệt tay)"
	if st.Mode == contract.DHCPModeStandalone {
		modeLabel = fmt.Sprintf("Standalone DHCP (Phòng máy cô lập — Dải %s - %s)", st.PoolStart, st.PoolEnd)
	}

	pxeLabel := "ĐANG CHẠY"
	switch st.PXEState {
	case "standby":
		pxeLabel = "TẠM DỪNG (Standby — mở Web UI -> Mạng & PXE để chọn card mạng)"
	case "error":
		pxeLabel = "LỖI KHỞI CHẠY (" + st.PXEError + ")"
	case "disabled":
		pxeLabel = "TẮT (có thể bật lại trong Web UI -> Mạng & PXE)"
	}

	browserLabel := "Tắt (-no-browser / headless)"
	if openBrowser {
		browserLabel = "Tự mở trình duyệt mặc định"
	}

	imgs := scanner.ScanImages()
	plugins := scanner.ScanPlugins()
	isos := scanner.ScanWinPEISOs()

	tbStatus := "CHƯA CÓ (tải tự động trên WebUI hoặc chép vào custom/plugins/imagel64)"
	for _, p := range plugins {
		if p.Engine == contract.EngineTeraByte && p.Available {
			tbStatus = "SẴN SÀNG"
		}
	}

	_, _ = fmt.Fprintln(w, "==================================================================")
	_, _ = fmt.Fprintln(w, "   LAN DEPLOY — GHOST PXE 1-CLICK CONTROL SERVER")
	_, _ = fmt.Fprintln(w, "==================================================================")
	_, _ = fmt.Fprintf(w, "  Bảng điều khiển (Web UI) : http://127.0.0.1:%d  (LAN: http://%s:%d)\n", st.HTTPPort, st.IP, st.HTTPPort)
	_, _ = fmt.Fprintf(w, "  Trình duyệt              : %s\n", browserLabel)
	_, _ = fmt.Fprintf(w, "  Card mạng / IP           : %s (%s)\n", st.Interface, st.IP)
	_, _ = fmt.Fprintf(w, "  Chế độ DHCP              : %s\n", modeLabel)
	_, _ = fmt.Fprintf(w, "  Dịch vụ PXE/DHCP/TFTP    : %s\n", pxeLabel)
	_, _ = fmt.Fprintf(w, "  Thư mục dữ liệu          : %s\n", rootDir)
	_, _ = fmt.Fprintf(w, "  File ảnh phát hiện       : %d file trong images/\n", len(imgs))
	_, _ = fmt.Fprintf(w, "  Plugin TeraByte (imagel) : %s\n", tbStatus)
	_, _ = fmt.Fprintf(w, "  Multicast (Native Go)    : SẴN SÀNG (tích hợp sẵn)\n")
	_, _ = fmt.Fprintf(w, "  WinPE Rescue ISO         : %d file trong custom/winpe/\n", len(isos))
	_, _ = fmt.Fprintln(w, "------------------------------------------------------------------")
	_, _ = fmt.Fprintln(w, "  Nhấn Ctrl+C hoặc đóng cửa sổ này để dừng máy chủ an toàn.")
	_, _ = fmt.Fprintln(w, "==================================================================")
}
