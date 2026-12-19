package pxe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"lan-deploy/internal/contract"
)

// Config configures the PXE network service (DHCP/ProxyDHCP + TFTP).
type Config struct {
	Mode          contract.DHCPMode
	ServerIP      net.IP
	HTTPPort      int
	BootAssetsDir string
	PoolStart     net.IP
	PoolEnd       net.IP
	SubnetMask    net.IP
	Gateway       net.IP
	DNS           net.IP
	WinPEISOs     func() []string
}

// Stats reports live runtime counters for the PXE service.
type Stats struct {
	DHCPRequests uint64
	TFTPRequests uint64
	ActiveLeases int
}

// Service manages the DHCP/ProxyDHCP and TFTP UDP listeners for PXE booting.
type Service struct {
	cfg    Config
	logger func(string)

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	conns   []net.PacketConn
	pool    *leasePool
	engine  *dhcpEngine

	dhcpRequests uint64
	tftpRequests uint64

	// Unexported listener overrides for isolated unit testing.
	bindHost  string
	dhcpPort  int
	proxyPort int
	tftpPort  int
}

// NewService creates a new PXE Service with the provided configuration and optional logger.
func NewService(cfg Config, logger func(string)) *Service {
	if cfg.Mode == "" {
		cfg.Mode = contract.DHCPModeProxy
	}
	if cfg.HTTPPort <= 0 {
		cfg.HTTPPort = defaultHTTPPort
	}
	s := &Service{
		cfg:       cfg,
		logger:    logger,
		dhcpPort:  defaultDHCPPort,
		proxyPort: defaultProxyPort,
		tftpPort:  defaultTFTPPort,
	}
	s.engine = newDHCPEngine(s.cfg, nil, s.logf)
	return s
}

func (s *Service) logf(format string, args ...interface{}) {
	if s.logger != nil {
		s.logger(fmt.Sprintf(format, args...))
	}
}

func (s *Service) getWinPEISOs() []string {
	if s.cfg.WinPEISOs == nil {
		return nil
	}
	return s.cfg.WinPEISOs()
}

// Start opens the required DHCP/ProxyDHCP and TFTP UDP sockets and starts serving requests.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return errors.New("pxe service already running")
	}

	serverIP := s.cfg.ServerIP.To4()
	if serverIP == nil {
		s.mu.Unlock()
		return errors.New("pxe service requires a valid IPv4 ServerIP")
	}
	s.cfg.ServerIP = serverIP

	if s.cfg.Mode == contract.DHCPModeStandalone {
		pool, err := newLeasePool(s.cfg.PoolStart, s.cfg.PoolEnd, serverIP, time.Duration(defaultLeaseSec)*time.Second)
		if err != nil {
			s.mu.Unlock()
			return fmt.Errorf("standalone dhcp pool: %w", err)
		}
		s.pool = pool
	} else {
		s.pool = nil
	}
	s.engine = newDHCPEngine(s.cfg, s.pool, s.logf)

	var opened []net.PacketConn
	cleanup := func() {
		for _, c := range opened {
			_ = c.Close()
		}
	}

	var serverIface *net.Interface
	if s.bindHost == "" {
		serverIface = findInterfaceByIPv4(serverIP)
	}

	dhcpAddr := fmt.Sprintf("%s:%d", s.bindHost, s.dhcpPort)
	dhcpConn, err := listenDHCPPacketConn(ctx, dhcpAddr, serverIface, s.logf)
	if err != nil {
		cleanup()
		s.mu.Unlock()
		return fmt.Errorf("listen dhcp %s: %w", dhcpAddr, err)
	}
	opened = append(opened, dhcpConn)

	var proxyConn net.PacketConn
	if s.cfg.Mode == contract.DHCPModeProxy {
		proxyAddr := fmt.Sprintf("%s:%d", s.bindHost, s.proxyPort)
		proxyConn, err = listenDHCPPacketConn(ctx, proxyAddr, serverIface, s.logf)
		if err != nil {
			cleanup()
			s.mu.Unlock()
			return fmt.Errorf("listen proxydhcp %s: %w", proxyAddr, err)
		}
		opened = append(opened, proxyConn)
	}

	tftpAddr := fmt.Sprintf("%s:%d", s.bindHost, s.tftpPort)
	tftpConn, err := net.ListenPacket("udp4", tftpAddr)
	if err != nil {
		cleanup()
		s.mu.Unlock()
		return fmt.Errorf("listen tftp %s: %w", tftpAddr, err)
	}
	opened = append(opened, tftpConn)

	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.conns = opened
	s.running = true

	engine := s.engine
	s.wg.Add(1)
	go s.serveDHCPConn(runCtx, dhcpConn, engine, false)

	if proxyConn != nil {
		s.wg.Add(1)
		go s.serveDHCPConn(runCtx, proxyConn, engine, true)
	}

	s.wg.Add(1)
	go s.serveTFTPConn(runCtx, tftpConn)

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		<-runCtx.Done()
		s.mu.Lock()
		s.running = false
		s.cancel = nil
		s.mu.Unlock()
		s.closeConns()
	}()

	s.mu.Unlock()

	s.logf("PXE service started (mode=%s, server=%s, dhcp=%s, tftp=%s)",
		s.cfg.Mode, serverIP.String(), dhcpConn.LocalAddr().String(), tftpConn.LocalAddr().String())
	return nil
}

func (s *Service) closeConns() {
	s.mu.Lock()
	conns := s.conns
	s.conns = nil
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// Stop shuts down all PXE listeners and waits for active goroutines to exit.
func (s *Service) Stop() error {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return nil
	}
	cancel := s.cancel
	conns := s.conns
	s.conns = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	s.wg.Wait()

	s.mu.Lock()
	s.running = false
	s.cancel = nil
	s.mu.Unlock()

	s.logf("PXE service stopped")
	return nil
}

// IsRunning reports whether the PXE service is currently active.
func (s *Service) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// Stats returns current DHCP/TFTP request counts and active lease count.
func (s *Service) Stats() Stats {
	s.mu.Lock()
	pool := s.pool
	s.mu.Unlock()

	active := 0
	if pool != nil {
		active = pool.activeCount()
	}
	return Stats{
		DHCPRequests: atomic.LoadUint64(&s.dhcpRequests),
		TFTPRequests: atomic.LoadUint64(&s.tftpRequests),
		ActiveLeases: active,
	}
}

func (s *Service) serveDHCPConn(ctx context.Context, conn net.PacketConn, engine *dhcpEngine, isProxyPort bool) {
	defer s.wg.Done()
	buf := make([]byte, 2048)

	for {
		n, remoteAddr, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}

		req, err := parseDHCPPacket(buf[:n])
		if err != nil {
			continue
		}
		reply := engine.handlePacket(req, isProxyPort)
		if len(reply) == 0 {
			continue
		}

		atomic.AddUint64(&s.dhcpRequests, 1)

		dst := resolveDHCPDestination(req, remoteAddr, isProxyPort)
		if _, err := conn.WriteTo(reply, dst); err != nil && ctx.Err() == nil {
			s.logf("DHCP write to %s failed: %v", dst.String(), err)
		}
	}
}
