package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"lan-deploy/internal/protocol"
	"lan-deploy/internal/pxe"
	"lan-deploy/internal/server"
)

func main() {
	modeFlag := flag.String("mode", string(protocol.DHCPModeProxy), "Chế độ DHCP: proxy (mạng LAN có sẵn router) hoặc standalone (mạng phòng máy cô lập)")
	ipFlag := flag.String("ip", "", "Địa chỉ IPv4 máy chủ (để trống để tự động nhận diện)")
	ifaceFlag := flag.String("iface", "", "Tên card mạng (ví dụ: eth0, enp3s0)")
	httpPortFlag := flag.Int("http-port", 8080, "Cổng HTTP cho Web UI và tải ảnh")
	dirFlag := flag.String("dir", ".", "Thư mục gốc chứa images/, plugins/, bootassets/")
	configFlag := flag.String("config", "", "Đường dẫn file lưu cấu hình JSON (mặc định: <dir>/config.json)")
	poolStartFlag := flag.String("pool-start", "", "IP đầu dải cấp phát (chỉ dùng cho chế độ standalone)")
	poolEndFlag := flag.String("pool-end", "", "IP cuối dải cấp phát (chỉ dùng cho chế độ standalone)")
	maskFlag := flag.String("mask", "255.255.255.0", "Subnet mask (chỉ dùng cho chế độ standalone)")
	noPXEFlag := flag.Bool("no-pxe", false, "Không khởi chạy dịch vụ PXE/DHCP/TFTP (dùng để test Web UI/HTTP không cần quyền root)")
	noFirewallFlag := flag.Bool("no-firewall", false, "Bỏ qua bước tự động mở rule firewall")
	flag.Parse()

	dhcpMode := protocol.DHCPMode(strings.ToLower(strings.TrimSpace(*modeFlag)))
	if dhcpMode != protocol.DHCPModeProxy && dhcpMode != protocol.DHCPModeStandalone {
		log.Fatalf("Chế độ -mode không hợp lệ (%q): chỉ hỗ trợ 'proxy' hoặc 'standalone'", *modeFlag)
	}

	serverIPStr, ifaceName, err := resolveServerNetwork(*ipFlag, *ifaceFlag)
	if err != nil {
		log.Fatalf("Không thể xác định địa chỉ IP máy chủ: %v", err)
	}
	serverIP := net.ParseIP(serverIPStr).To4()
	if serverIP == nil {
		log.Fatalf("Địa chỉ IPv4 không hợp lệ: %s", serverIPStr)
	}

	rootDir, err := filepath.Abs(*dirFlag)
	if err != nil {
		log.Fatalf("Đường dẫn thư mục -dir không hợp lệ: %v", err)
	}

	scanner := server.NewScanner(rootDir)
	configPath := strings.TrimSpace(*configFlag)
	if configPath == "" {
		configPath = scanner.ConfigPath()
	}

	cfg, configRestored, cfgWarnings, err := server.LoadConfig(configPath, dhcpMode)
	if err != nil {
		log.Printf("[Cảnh báo] Không thể khôi phục cấu hình từ %s (%v) — dùng cấu hình mặc định (giữ nguyên file cũ).", configPath, err)
		cfg = protocol.DefaultDeployConfig()
		configRestored = false
	} else if configRestored {
		log.Printf("[Config] Đã khôi phục cấu hình triển khai từ %s.", configPath)
	}
	for _, w := range cfgWarnings {
		log.Printf("[Cảnh báo] %s", w)
	}

	// Auto-select an image only when none is configured or the persisted image no longer exists.
	needAutoImage := cfg.ImageName == ""
	if !needAutoImage {
		if img, ok := scanner.FindImage(cfg.ImageName); ok {
			cfg.Engine = img.Engine
		} else {
			needAutoImage = true
		}
	}
	if needAutoImage {
		images := scanner.ScanImages()
		cfg.ImageName = ""
		for _, img := range images {
			if img.EngineReady {
				cfg.ImageName = img.Name
				cfg.Engine = img.Engine
				break
			}
		}
		if cfg.ImageName == "" && len(images) > 0 {
			cfg.ImageName = images[0].Name
			cfg.Engine = images[0].Engine
		}
	}

	queueMgr := server.NewQueueManager(dhcpMode, cfg, scanner)
	queueMgr.SetNetworkIdentity(serverIP.String(), ifaceName)
	multicastMgr := server.NewMulticastManager(scanner, log.Printf)
	queueMgr.SetMulticastManager(multicastMgr)
	defer multicastMgr.Cancel()
	queueMgr.SetConfigSaver(func(nextCfg protocol.DeployConfig) error {
		return server.SaveConfigAtomic(configPath, dhcpMode, nextCfg)
	})
	queueMgr.SetConfigStatus(true, configRestored)

	// Setup firewall rules unless disabled.
	firewallApplied := false
	if !*noFirewallFlag {
		if err := pxe.EnsureFirewallRules(*httpPortFlag); err != nil {
			log.Printf("[Cảnh báo] Không thể tự động cấu hình firewall (cần quyền root/Administrator): %v", err)
		} else {
			firewallApplied = true
			log.Printf("[Firewall] Đã mở các cổng PXE/TFTP/HTTP (%d).", *httpPortFlag)
		}
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	go queueMgr.StartStaleReaper(ctx, server.DefaultClientReapInterval, server.DefaultClientStaleTimeout)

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
		if err := pxeSvc.Start(ctx); err != nil {
			if firewallApplied {
				_ = pxe.RemoveFirewallRules()
			}
			log.Fatalf("Không thể khởi chạy dịch vụ PXE: %v (gợi ý: chạy với quyền root/Administrator hoặc dùng -no-pxe để test Web UI)", err)
		}
	}

	httpHandler := server.NewHTTPHandler(queueMgr, scanner, server.HTTPOptions{
		ServerIP:      serverIP.String(),
		InterfaceName: ifaceName,
		HTTPPort:      *httpPortFlag,
		IPXEGenerator: func() string {
			return pxe.GenerateIPXEScript(serverIP.String(), *httpPortFlag, scanner.ScanWinPEISOs())
		},
		GRUBGenerator: func() string {
			return pxe.GenerateGRUBConfig(serverIP.String(), *httpPortFlag, scanner.ScanWinPEISOs())
		},
		PXEActive: func() bool {
			return pxeSvc != nil && pxeSvc.IsRunning()
		},
	})

	defer httpHandler.Close()

	httpSrv := &http.Server{
		Addr:              fmt.Sprintf(":%d", *httpPortFlag),
		Handler:           httpHandler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	printBanner(serverIP.String(), ifaceName, *httpPortFlag, dhcpMode, rootDir, pxeSvc != nil && pxeSvc.IsRunning(), scanner)

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		log.Println("\nĐang dừng máy chủ LAN Deploy...")
	case err := <-errCh:
		if err != nil {
			log.Printf("Lỗi máy chủ HTTP: %v", err)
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
		if err := pxe.RemoveFirewallRules(); err != nil {
			log.Printf("Cảnh báo dọn dẹp firewall: %v", err)
		} else {
			log.Println("[Firewall] Đã gỡ bỏ các rule tạm thời.")
		}
	}

	log.Println("LAN Deploy đã dừng an toàn.")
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

func printBanner(ip, iface string, port int, mode protocol.DHCPMode, rootDir string, pxeRunning bool, scanner *server.Scanner) {
	modeLabel := "ProxyDHCP (An toàn mạng LAN trường học — Bắt buộc duyệt tay)"
	if mode == protocol.DHCPModeStandalone {
		modeLabel = "Standalone DHCP (Mạng phòng máy cô lập — Hỗ trợ Auto-Approve)"
	}

	pxeLabel := "ĐANG CHẠY"
	if !pxeRunning {
		pxeLabel = "TẮT (-no-pxe)"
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

	fmt.Println("==================================================================")
	fmt.Println("   LAN DEPLOY — GHOST PXE 1-CLICK CONTROL SERVER")
	fmt.Println("==================================================================")
	fmt.Printf("  Bảng điều khiển (Web UI) : http://%s:%d\n", ip, port)
	fmt.Printf("  Card mạng / IP           : %s (%s)\n", iface, ip)
	fmt.Printf("  Chế độ DHCP              : %s\n", modeLabel)
	fmt.Printf("  Dịch vụ PXE/DHCP/TFTP    : %s\n", pxeLabel)
	fmt.Printf("  Thư mục dữ liệu          : %s\n", rootDir)
	fmt.Printf("  File ảnh phát hiện       : %d file trong images/\n", len(imgs))
	fmt.Printf("  Plugin TeraByte (imagel) : %s\n", tbStatus)
	fmt.Printf("  WinPE Rescue ISO         : %d file trong bootassets/winpe/\n", len(isos))
	fmt.Println("------------------------------------------------------------------")
	fmt.Println("  Nhấn Ctrl+C để dừng máy chủ an toàn.")
	fmt.Println("==================================================================")
}
