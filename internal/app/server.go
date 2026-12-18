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
	"syscall"
	"time"

	"lan-deploy/internal/desktop"
	"lan-deploy/internal/hostops"
	"lan-deploy/internal/protocol"
	"lan-deploy/internal/pxe"
	"lan-deploy/internal/server"
)

// RunServer parses Control Server CLI flags and runs the HTTP/WebUI + PXE server until interrupted.
func RunServer(ctx context.Context, version string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	if stderr != nil {
		fs.SetOutput(stderr)
	}
	modeFlag := fs.String("mode", string(protocol.DHCPModeProxy), "Chế độ DHCP: proxy (mạng LAN có sẵn router) hoặc standalone (mạng phòng máy cô lập)")
	ipFlag := fs.String("ip", "", "Địa chỉ IPv4 máy chủ (để trống để tự động nhận diện)")
	ifaceFlag := fs.String("iface", "", "Tên card mạng (ví dụ: eth0, enp3s0)")
	httpPortFlag := fs.Int("http-port", 8080, "Cổng HTTP cho Web UI và tải ảnh")
	dirFlag := fs.String("dir", ".", "Thư mục gốc chứa images/, plugins/, bootassets/")
	configFlag := fs.String("config", "", "Đường dẫn file lưu cấu hình JSON (mặc định: <dir>/config.json)")
	poolStartFlag := fs.String("pool-start", "", "IP đầu dải cấp phát (chỉ dùng cho chế độ standalone)")
	poolEndFlag := fs.String("pool-end", "", "IP cuối dải cấp phát (chỉ dùng cho chế độ standalone)")
	maskFlag := fs.String("mask", "255.255.255.0", "Subnet mask (chỉ dùng cho chế độ standalone)")
	noPXEFlag := fs.Bool("no-pxe", false, "Không khởi chạy dịch vụ PXE/DHCP/TFTP (dùng để test Web UI/HTTP không cần quyền root)")
	noFirewallFlag := fs.Bool("no-firewall", false, "Bỏ qua bước tự động mở rule firewall")
	winRunnerFlag := fs.String("win-runner", "", "Đường dẫn binary Windows lan-deploy.exe cho Post-Install (tự tìm nếu để trống)")
	uiFlag := fs.String("ui", string(desktop.UIModeAuto), "Chế độ Desktop UI: auto (tự mở App + System Tray khi bấm đúp trên Windows), app, browser hoặc none")
	if err := fs.Parse(args); err != nil {
		return err
	}

	dhcpMode := protocol.DHCPMode(strings.ToLower(strings.TrimSpace(*modeFlag)))
	if dhcpMode != protocol.DHCPModeProxy && dhcpMode != protocol.DHCPModeStandalone {
		return fmt.Errorf("chế độ -mode không hợp lệ (%q): chỉ hỗ trợ 'proxy' hoặc 'standalone'", *modeFlag)
	}

	uiPlan, err := desktop.ResolveUIPlan(*uiFlag, runtime.GOOS, desktop.LaunchedByDoubleClick(), desktop.IsCIEnv())
	if err != nil {
		return err
	}

	serverIPStr, ifaceName, err := resolveServerNetwork(*ipFlag, *ifaceFlag)
	if err != nil {
		return fmt.Errorf("không thể xác định địa chỉ IP máy chủ: %w", err)
	}
	serverIP := net.ParseIP(serverIPStr).To4()
	if serverIP == nil {
		return fmt.Errorf("địa chỉ IPv4 không hợp lệ: %s", serverIPStr)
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
	configPath := strings.TrimSpace(*configFlag)
	if configPath == "" {
		configPath = scanner.ConfigPath()
	}

	cfgStore, cfgWarnings, err := server.OpenConfigStore(configPath, dhcpMode)
	if err != nil {
		log.Printf("[Cảnh báo] Không thể khôi phục cấu hình từ %s (%v) — dùng cấu hình mặc định (giữ nguyên file cũ).", configPath, err)
	} else if _, restored := cfgStore.Status(); restored {
		log.Printf("[Config] Đã khôi phục cấu hình triển khai từ %s.", configPath)
	}
	for _, w := range cfgWarnings {
		log.Printf("[Cảnh báo] %s", w)
	}
	cfgStore.InitImageFromScanner(scanner)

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
		ServerIP:      serverIP.String(),
		InterfaceName: ifaceName,
	})
	defer queueMgr.CancelMulticast()

	// Setup firewall rules unless disabled.
	firewallApplied := false
	if !*noFirewallFlag {
		if err := hostops.EnsurePXEFirewallRules(context.Background(), *httpPortFlag); err != nil {
			log.Printf("[Cảnh báo] Không thể tự động cấu hình firewall (cần quyền root/Administrator): %v", err)
		} else {
			firewallApplied = true
			log.Printf("[Firewall] Đã mở các cổng PXE/TFTP/HTTP (%d).", *httpPortFlag)
		}
		if strings.TrimSpace(queueMgr.Config().SMBShareURL) != "" {
			if err := hostops.EnsureSMBFirewallRule(context.Background()); err != nil {
				log.Printf("[Cảnh báo] Không thể tự động mở Firewall TCP 445 cho SMB: %v", err)
			} else {
				log.Printf("[Firewall] Đã mở cổng SMB (TCP 445).")
			}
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

	var pxeSvc *pxe.Service
	if !*noPXEFlag {
		poolStart, poolEnd := resolveStandalonePool(serverIP, *poolStartFlag, *poolEndFlag)
		subnetMask := net.ParseIP(*maskFlag).To4()
		if subnetMask == nil {
			subnetMask = net.IPv4(255, 255, 255, 0)
		}

		pxeCfg := pxe.Config{
			Mode:          dhcpMode,
			ServerIP:      serverIP,
			HTTPPort:      *httpPortFlag,
			BootAssetsDir: scanner.BootAssetsDir(),
			PoolStart:     poolStart,
			PoolEnd:       poolEnd,
			SubnetMask:    subnetMask,
			Gateway:       serverIP,
			DNS:           serverIP,
			WinPEISOs:     scanner.ScanWinPEISOs,
		}
		pxeSvc = pxe.NewService(pxeCfg, func(msg string) {
			log.Printf("[PXE] %s", msg)
		})
		if err := pxeSvc.Start(runCtx); err != nil {
			if firewallApplied {
				_ = hostops.RemoveAllFirewallRules(context.Background(), *httpPortFlag)
			}
			return fmt.Errorf("không thể khởi chạy dịch vụ PXE: %w (gợi ý: chạy với quyền root/Administrator hoặc dùng -no-pxe để test Web UI)", err)
		}
	}

	httpHandler := server.NewHTTPHandler(queueMgr, scanner, server.HTTPOptions{
		ServerIP:          serverIP.String(),
		InterfaceName:     ifaceName,
		HTTPPort:          *httpPortFlag,
		Version:           version,
		WindowsRunnerPath: strings.TrimSpace(*winRunnerFlag),
		IPXEGenerator: func() string {
			return pxe.GenerateIPXEScript(serverIP.String(), *httpPortFlag, scanner.ScanWinPEISOs())
		},
		GRUBGenerator: func() string {
			return pxe.GenerateGRUBConfig(serverIP.String(), *httpPortFlag, scanner.ScanWinPEISOs())
		},
		PXEActive: func() bool {
			return pxeSvc != nil && pxeSvc.IsRunning()
		},
		ConsoleLogs: consoleLogs,
	})
	defer httpHandler.Close()

	httpSrv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *httpPortFlag),
		Handler:           httpHandler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	ln, err := net.Listen("tcp", httpSrv.Addr)
	if err != nil {
		if pxeSvc != nil {
			_ = pxeSvc.Stop()
		}
		if firewallApplied {
			_ = hostops.RemoveAllFirewallRules(context.Background(), *httpPortFlag)
		}
		return fmt.Errorf("không thể mở cổng HTTP :%d: %w", *httpPortFlag, err)
	}

	if stdout == nil {
		stdout = os.Stdout
	}
	pxeRunning := pxeSvc != nil && pxeSvc.IsRunning()
	printBanner(io.MultiWriter(stdout, consoleLogs), serverIP.String(), ifaceName, *httpPortFlag, dhcpMode, rootDir, pxeRunning, uiPlan, scanner)

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	localURL := fmt.Sprintf("http://127.0.0.1:%d", *httpPortFlag)
	lanURL := fmt.Sprintf("http://%s:%d", serverIP.String(), *httpPortFlag)
	modeShort := "ProxyDHCP"
	if dhcpMode == protocol.DHCPModeStandalone {
		modeShort = "Standalone DHCP"
	}

	var trayDone <-chan struct{}
	if uiPlan.StartTray {
		doneCh, trayErr := desktop.StartTray(runCtx, desktop.TrayConfig{
			LocalURL:    localURL,
			LANURL:      lanURL,
			ServerAddr:  fmt.Sprintf("%s:%d", serverIP.String(), *httpPortFlag),
			ModeLabel:   modeShort,
			PXEActive:   pxeRunning,
			HideConsole: uiPlan.HideConsole,
			OnOpenApp: func() {
				if _, err := desktop.OpenAppWindow(localURL); err != nil {
					log.Printf("[Desktop] Không thể mở cửa sổ App: %v", err)
				}
			},
			OnOpenWeb: func() {
				if err := desktop.OpenDefaultBrowser(localURL); err != nil {
					log.Printf("[Desktop] Không thể mở trình duyệt mặc định: %v", err)
				}
			},
			OnQuit: func() {
				log.Println("[Tray] Người dùng chọn dừng máy chủ từ System Tray.")
				cancelRun()
			},
			Logf: log.Printf,
		})
		if trayErr != nil {
			log.Printf("[Tray] Bỏ qua biểu tượng khay hệ thống: %v", trayErr)
		} else {
			trayDone = doneCh
			log.Println("[Tray] Đã gắn biểu tượng LAN Deploy trên khay hệ thống Windows.")
		}
	}

	if uiPlan.OpenAppWindow {
		if via, err := desktop.OpenAppWindow(localURL); err != nil {
			log.Printf("[Desktop] Không thể mở cửa sổ App (%s): %v", localURL, err)
		} else {
			log.Printf("[Desktop] Đã mở giao diện qua %s (%s).", via, localURL)
		}
	} else if uiPlan.OpenBrowser {
		if err := desktop.OpenDefaultBrowser(localURL); err != nil {
			log.Printf("[Desktop] Không thể mở trình duyệt (%s): %v", localURL, err)
		} else {
			log.Printf("[Desktop] Đã mở trình duyệt mặc định (%s).", localURL)
		}
	}

	select {
	case <-runCtx.Done():
		log.Println("\nĐang dừng máy chủ LAN Deploy...")
	case err := <-errCh:
		if err != nil {
			log.Printf("Lỗi máy chủ HTTP: %v", err)
		}
	}

	cancelRun()
	if trayDone != nil {
		select {
		case <-trayDone:
		case <-time.After(2 * time.Second):
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("Lỗi tắt HTTP server: %v", err)
	}

	if pxeSvc != nil {
		if err := pxeSvc.Stop(); err != nil {
			log.Printf("Lỗi tắt dịch vụ PXE: %v", err)
		}
	}

	if firewallApplied {
		if err := hostops.RemoveAllFirewallRules(context.Background(), *httpPortFlag); err != nil {
			log.Printf("Cảnh báo dọn dẹp firewall: %v", err)
		} else {
			log.Println("[Firewall] Đã gỡ bỏ các rule tạm thời.")
		}
	}

	log.Println("LAN Deploy đã dừng an toàn.")
	return nil
}

func resolveServerNetwork(ipFlag, ifaceFlag string) (string, string, error) {
	ipFlag = strings.TrimSpace(ipFlag)
	ifaceFlag = strings.TrimSpace(ifaceFlag)

	nics, _ := pxe.ListActiveIPv4Interfaces()

	if ipFlag != "" {
		if net.ParseIP(ipFlag).To4() == nil {
			return "", "", fmt.Errorf("địa chỉ -ip không phải IPv4 hợp lệ: %s", ipFlag)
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

	if len(nics) > 0 {
		return nics[0].IP, nics[0].Name, nil
	}

	// Fallback for isolated test environments without non-loopback NICs.
	return "127.0.0.1", "lo", nil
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

func printBanner(w io.Writer, ip, iface string, port int, mode protocol.DHCPMode, rootDir string, pxeRunning bool, uiPlan desktop.UIPlan, scanner *server.Scanner) {
	modeLabel := "ProxyDHCP (An toàn mạng LAN trường học — Bắt buộc duyệt tay)"
	if mode == protocol.DHCPModeStandalone {
		modeLabel = "Standalone DHCP (Mạng phòng máy cô lập — Hỗ trợ Auto-Approve)"
	}

	pxeLabel := "ĐANG CHẠY"
	if !pxeRunning {
		pxeLabel = "TẮT (-no-pxe)"
	}

	uiLabel := "CLI / Web UI (thêm -ui app hoặc bấm đúp lan-deploy.exe để mở App + Tray)"
	switch {
	case uiPlan.OpenAppWindow && uiPlan.StartTray:
		uiLabel = "Cửa sổ App (--app) + Biểu tượng System Tray Windows"
	case uiPlan.OpenAppWindow:
		uiLabel = "Cửa sổ App (--app)"
	case uiPlan.OpenBrowser:
		uiLabel = "Tự mở trình duyệt mặc định"
	case uiPlan.Mode == desktop.UIModeNone:
		uiLabel = "Tắt (-ui none)"
	}

	imgs := scanner.ScanImages()
	plugins := scanner.ScanPlugins()
	isos := scanner.ScanWinPEISOs()

	tbStatus := "CHƯA CÓ (chép vào plugins/terabyte/imagel)"
	for _, p := range plugins {
		if p.Engine == protocol.EngineTeraByte && p.Available {
			tbStatus = "SẴN SÀNG"
		}
	}

	_, _ = fmt.Fprintln(w, "==================================================================")
	_, _ = fmt.Fprintln(w, "   LAN DEPLOY — GHOST PXE 1-CLICK CONTROL SERVER")
	_, _ = fmt.Fprintln(w, "==================================================================")
	_, _ = fmt.Fprintf(w, "  Bảng điều khiển (Web UI) : http://%s:%d\n", ip, port)
	_, _ = fmt.Fprintf(w, "  Giao diện Desktop        : %s\n", uiLabel)
	_, _ = fmt.Fprintf(w, "  Card mạng / IP           : %s (%s)\n", iface, ip)
	_, _ = fmt.Fprintf(w, "  Chế độ DHCP              : %s\n", modeLabel)
	_, _ = fmt.Fprintf(w, "  Dịch vụ PXE/DHCP/TFTP    : %s\n", pxeLabel)
	_, _ = fmt.Fprintf(w, "  Thư mục dữ liệu          : %s\n", rootDir)
	_, _ = fmt.Fprintf(w, "  File ảnh phát hiện       : %d file trong images/\n", len(imgs))
	_, _ = fmt.Fprintf(w, "  Plugin TeraByte (imagel) : %s\n", tbStatus)
	_, _ = fmt.Fprintf(w, "  Multicast (Native Go)    : SẴN SÀNG (tích hợp sẵn)\n")
	_, _ = fmt.Fprintf(w, "  WinPE Rescue ISO         : %d file trong bootassets/winpe/\n", len(isos))
	_, _ = fmt.Fprintln(w, "------------------------------------------------------------------")
	_, _ = fmt.Fprintln(w, "  Nhấn Ctrl+C (hoặc chọn Thoát ở System Tray) để dừng an toàn.")
	_, _ = fmt.Fprintln(w, "==================================================================")
}
