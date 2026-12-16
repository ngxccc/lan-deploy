package pxe

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lan-deploy/internal/protocol"
)

const (
	bootpHeaderLen    = 236
	dhcpMinPacketLen  = 240 // 236-byte BOOTP header + 4-byte magic cookie
	dhcpMinReplyLen   = 300 // Standard RFC 2131 minimum packet size
	defaultLeaseSec   = 3600
	pendingOfferTTL   = 60 * time.Second
	defaultDHCPPort   = 67
	defaultProxyPort  = 4011
	defaultTFTPPort   = 69
	defaultHTTPPort   = 8080
	dhcpClientPort    = 68
	bootpOpRequest    = 1
	bootpOpReply      = 2
	bootpHTypeEth     = 1
	bootpHLenEth      = 6
	bootpFlagBcast    = 0x8000
)

// DHCP message types (Option 53).
const (
	dhcpDiscover byte = 1
	dhcpOffer    byte = 2
	dhcpRequest  byte = 3
	dhcpDecline  byte = 4
	dhcpAck      byte = 5
	dhcpNak      byte = 6
	dhcpRelease  byte = 7
	dhcpInform   byte = 8
)

// DHCP option codes (RFC 2132 / RFC 4578 / PXE 2.1).
const (
	optPad            byte = 0
	optSubnetMask     byte = 1
	optRouter         byte = 3
	optDNS            byte = 6
	optVendorSpecific byte = 43
	optRequestedIP    byte = 50
	optLeaseTime      byte = 51
	optMessageType    byte = 53
	optServerID       byte = 54
	optParamReqList   byte = 55
	optVendorClass    byte = 60
	optClientID       byte = 61
	optTFTPServerName byte = 66
	optBootfileName   byte = 67
	optUserClass      byte = 77
	optClientArch     byte = 93
	optClientNDI      byte = 94
	optClientGUID     byte = 97
	optIPXEEncap      byte = 175
	optEnd            byte = 255
)

var dhcpMagicCookie = [4]byte{99, 130, 83, 99}

// Config configures the PXE network service (DHCP/ProxyDHCP + TFTP).
type Config struct {
	Mode          protocol.DHCPMode
	ServerIP      net.IP
	InterfaceName string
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

// Service manages the DHCP/ProxyDHCP and TFTP listeners for PXE booting.
type Service struct {
	cfg    Config
	logger func(string)

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	conns   []net.PacketConn
	pool    *leasePool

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
		cfg.Mode = protocol.DHCPModeProxy
	}
	if cfg.HTTPPort <= 0 {
		cfg.HTTPPort = defaultHTTPPort
	}
	return &Service{
		cfg:       cfg,
		logger:    logger,
		dhcpPort:  defaultDHCPPort,
		proxyPort: defaultProxyPort,
		tftpPort:  defaultTFTPPort,
	}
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

	if s.cfg.Mode == protocol.DHCPModeStandalone {
		pool, err := newLeasePool(s.cfg.PoolStart, s.cfg.PoolEnd, serverIP, time.Duration(defaultLeaseSec)*time.Second)
		if err != nil {
			s.mu.Unlock()
			return fmt.Errorf("standalone dhcp pool: %w", err)
		}
		s.pool = pool
	} else {
		s.pool = nil
	}

	var opened []net.PacketConn
	cleanup := func() {
		for _, c := range opened {
			_ = c.Close()
		}
	}

	dhcpAddr := fmt.Sprintf("%s:%d", s.bindHost, s.dhcpPort)
	dhcpConn, err := net.ListenPacket("udp4", dhcpAddr)
	if err != nil {
		cleanup()
		s.mu.Unlock()
		return fmt.Errorf("listen dhcp %s: %w", dhcpAddr, err)
	}
	opened = append(opened, dhcpConn)

	var proxyConn net.PacketConn
	if s.cfg.Mode == protocol.DHCPModeProxy {
		proxyAddr := fmt.Sprintf("%s:%d", s.bindHost, s.proxyPort)
		proxyConn, err = net.ListenPacket("udp4", proxyAddr)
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

	s.wg.Add(1)
	go s.serveDHCPConn(runCtx, dhcpConn, false)

	if proxyConn != nil {
		s.wg.Add(1)
		go s.serveDHCPConn(runCtx, proxyConn, true)
	}

	s.wg.Add(1)
	go s.serveTFTPConn(runCtx, tftpConn)

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		<-runCtx.Done()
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

func (s *Service) serveDHCPConn(ctx context.Context, conn net.PacketConn, isProxyPort bool) {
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
		if req.Op != bootpOpRequest {
			continue
		}

		var reply []byte
		if isProxyPort {
			reply = s.handleProxyPort4011(req)
		} else if s.cfg.Mode == protocol.DHCPModeStandalone {
			reply = s.handleStandaloneDHCP(req)
		} else {
			reply = s.handleProxyDHCP67(req)
		}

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

func resolveDHCPDestination(req *dhcpPacket, remoteAddr net.Addr, isProxyPort bool) net.Addr {
	if isProxyPort {
		return remoteAddr
	}
	if req.GIAddr != nil && !req.GIAddr.Equal(net.IPv4zero) {
		return &net.UDPAddr{IP: req.GIAddr, Port: defaultDHCPPort}
	}
	if (req.Flags&bootpFlagBcast) != 0 || req.CIAddr == nil || req.CIAddr.Equal(net.IPv4zero) {
		return &net.UDPAddr{IP: net.IPv4bcast, Port: dhcpClientPort}
	}
	return &net.UDPAddr{IP: req.CIAddr, Port: dhcpClientPort}
}

// dhcpOption represents an ordered DHCP TLV option for wire serialization.
type dhcpOption struct {
	Code  byte
	Value []byte
}

// dhcpPacket represents a parsed RFC 2131 BOOTP/DHCP packet.
type dhcpPacket struct {
	Op         byte
	HType      byte
	HLen       byte
	Hops       byte
	XID        uint32
	Secs       uint16
	Flags      uint16
	CIAddr     net.IP
	YIAddr     net.IP
	SIAddr     net.IP
	GIAddr     net.IP
	CHAddr     net.HardwareAddr
	CHAddrRaw  [16]byte
	SName      string
	File       string
	Options    map[byte][]byte
}

func parseDHCPPacket(data []byte) (*dhcpPacket, error) {
	if len(data) < dhcpMinPacketLen {
		return nil, fmt.Errorf("dhcp packet too short: %d bytes", len(data))
	}
	if data[236] != dhcpMagicCookie[0] ||
		data[237] != dhcpMagicCookie[1] ||
		data[238] != dhcpMagicCookie[2] ||
		data[239] != dhcpMagicCookie[3] {
		return nil, errors.New("invalid dhcp magic cookie")
	}

	p := &dhcpPacket{
		Op:      data[0],
		HType:   data[1],
		HLen:    data[2],
		Hops:    data[3],
		XID:     binary.BigEndian.Uint32(data[4:8]),
		Secs:    binary.BigEndian.Uint16(data[8:10]),
		Flags:   binary.BigEndian.Uint16(data[10:12]),
		CIAddr:  net.IPv4(data[12], data[13], data[14], data[15]).To4(),
		YIAddr:  net.IPv4(data[16], data[17], data[18], data[19]).To4(),
		SIAddr:  net.IPv4(data[20], data[21], data[22], data[23]).To4(),
		GIAddr:  net.IPv4(data[24], data[25], data[26], data[27]).To4(),
		SName:   trimNullString(data[44:108]),
		File:    trimNullString(data[108:236]),
		Options: make(map[byte][]byte),
	}

	copy(p.CHAddrRaw[:], data[28:44])
	hlen := int(p.HLen)
	if hlen > 16 {
		hlen = 16
	}
	if hlen > 0 {
		mac := make([]byte, hlen)
		copy(mac, p.CHAddrRaw[:hlen])
		p.CHAddr = net.HardwareAddr(mac)
	}

	// Parse RFC 2132 TLV options.
	offset := dhcpMinPacketLen
	for offset < len(data) {
		code := data[offset]
		offset++
		if code == optPad {
			continue
		}
		if code == optEnd {
			break
		}
		if offset >= len(data) {
			return nil, fmt.Errorf("truncated dhcp option %d length", code)
		}
		optLen := int(data[offset])
		offset++
		if offset+optLen > len(data) {
			return nil, fmt.Errorf("truncated dhcp option %d payload (need %d, have %d)", code, optLen, len(data)-offset)
		}
		val := make([]byte, optLen)
		copy(val, data[offset:offset+optLen])
		if existing, ok := p.Options[code]; ok {
			// RFC 3396 option concatenation if an option appears multiple times.
			p.Options[code] = append(existing, val...)
		} else {
			p.Options[code] = val
		}
		offset += optLen
	}

	return p, nil
}

func marshalDHCPPacket(p *dhcpPacket, opts []dhcpOption) []byte {
	var buf bytes.Buffer
	header := make([]byte, bootpHeaderLen)
	header[0] = p.Op
	header[1] = p.HType
	header[2] = p.HLen
	header[3] = p.Hops
	binary.BigEndian.PutUint32(header[4:8], p.XID)
	binary.BigEndian.PutUint16(header[8:10], p.Secs)
	binary.BigEndian.PutUint16(header[10:12], p.Flags)

	copyIP4(header[12:16], p.CIAddr)
	copyIP4(header[16:20], p.YIAddr)
	copyIP4(header[20:24], p.SIAddr)
	copyIP4(header[24:28], p.GIAddr)

	if len(p.CHAddr) > 0 {
		copy(header[28:44], p.CHAddr)
	} else {
		copy(header[28:44], p.CHAddrRaw[:])
	}

	copyCString(header[44:108], p.SName)
	copyCString(header[108:236], p.File)

	buf.Write(header)
	buf.Write(dhcpMagicCookie[:])

	for _, opt := range opts {
		if opt.Code == optPad || opt.Code == optEnd {
			continue
		}
		val := opt.Value
		for len(val) > 255 {
			buf.WriteByte(opt.Code)
			buf.WriteByte(255)
			buf.Write(val[:255])
			val = val[255:]
		}
		buf.WriteByte(opt.Code)
		buf.WriteByte(byte(len(val)))
		buf.Write(val)
	}
	buf.WriteByte(optEnd)

	for buf.Len() < dhcpMinReplyLen {
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func (p *dhcpPacket) messageType() byte {
	if v := p.Options[optMessageType]; len(v) == 1 {
		return v[0]
	}
	return 0
}

func (p *dhcpPacket) requestedIP() net.IP {
	if v := p.Options[optRequestedIP]; len(v) == 4 {
		return net.IPv4(v[0], v[1], v[2], v[3]).To4()
	}
	return nil
}

func (p *dhcpPacket) serverID() net.IP {
	if v := p.Options[optServerID]; len(v) == 4 {
		return net.IPv4(v[0], v[1], v[2], v[3]).To4()
	}
	return nil
}

func (p *dhcpPacket) paramRequestList() []byte {
	return p.Options[optParamReqList]
}

func (p *dhcpPacket) vendorClass() string {
	return string(p.Options[optVendorClass])
}

func (p *dhcpPacket) isPXEClient() bool {
	vc := p.vendorClass()
	return strings.HasPrefix(vc, "PXEClient") || strings.HasPrefix(vc, "HTTPClient")
}

func (p *dhcpPacket) isIPXE() bool {
	if uc, ok := p.Options[optUserClass]; ok && bytes.Contains(uc, []byte("iPXE")) {
		return true
	}
	if _, ok := p.Options[optIPXEEncap]; ok {
		return true
	}
	return false
}

func (p *dhcpPacket) clientArch() ClientArch {
	return DetectClientArch(p.Options[optClientArch])
}

func (p *dhcpPacket) macKey() string {
	if len(p.CHAddr) > 0 {
		return strings.ToLower(p.CHAddr.String())
	}
	return fmt.Sprintf("%x", p.CHAddrRaw[:6])
}

// buildPXEVendorOptions builds DHCP Option 43 sub-options for PXE 2.1 clients.
// Sub-option 6 (PXE_DISCOVERY_CONTROL) = 0x08 instructs the client to use the
// bootfile provided in the reply while still accepting port 4011 PXE requests.
func buildPXEVendorOptions() []byte {
	return []byte{
		6, 1, 0x08, // PXE_DISCOVERY_CONTROL: USE_BOOTFILE
		255,        // PXE_END
	}
}

// handleProxyDHCP67 handles ProxyDHCP packets arriving on UDP port 67.
// It strictly leaves yiaddr = 0.0.0.0 so it never conflicts with an existing router DHCP server.
func (s *Service) handleProxyDHCP67(req *dhcpPacket) []byte {
	if !req.isPXEClient() {
		return nil
	}

	msgType := req.messageType()
	if msgType != dhcpDiscover {
		return nil
	}

	arch := req.clientArch()
	isIPXE := req.isIPXE()
	serverIPStr := s.cfg.ServerIP.To4().String()
	bootFile := SelectBootFile(arch, isIPXE, serverIPStr, s.cfg.HTTPPort)

	s.logf("ProxyDHCP DISCOVER from %s (arch=%s, ipxe=%v) -> OFFER %s",
		req.macKey(), arch.String(), isIPXE, bootFile)

	return s.buildProxyReply(req, dhcpOffer, bootFile)
}

// handleProxyPort4011 handles PXE-specific DHCPREQUEST/DHCPINFORM packets on UDP port 4011.
func (s *Service) handleProxyPort4011(req *dhcpPacket) []byte {
	msgType := req.messageType()
	if msgType != dhcpRequest && msgType != dhcpInform && msgType != dhcpDiscover {
		return nil
	}

	arch := req.clientArch()
	isIPXE := req.isIPXE()
	serverIPStr := s.cfg.ServerIP.To4().String()
	bootFile := SelectBootFile(arch, isIPXE, serverIPStr, s.cfg.HTTPPort)

	s.logf("ProxyDHCP:4011 REQUEST from %s (arch=%s, ipxe=%v) -> ACK %s",
		req.macKey(), arch.String(), isIPXE, bootFile)

	return s.buildProxyReply(req, dhcpAck, bootFile)
}

func (s *Service) buildProxyReply(req *dhcpPacket, replyType byte, bootFile string) []byte {
	serverIP := s.cfg.ServerIP.To4()
	serverIPStr := serverIP.String()

	vendorClassReply := "PXEClient"
	if strings.HasPrefix(req.vendorClass(), "HTTPClient") {
		vendorClassReply = "HTTPClient"
	}

	reply := &dhcpPacket{
		Op:        bootpOpReply,
		HType:     req.HType,
		HLen:      req.HLen,
		Hops:      0,
		XID:       req.XID,
		Secs:      0,
		Flags:     req.Flags,
		CIAddr:    req.CIAddr,
		YIAddr:    net.IPv4zero.To4(), // ProxyDHCP MUST NOT assign an IP address.
		SIAddr:    serverIP,
		GIAddr:    req.GIAddr,
		CHAddr:    req.CHAddr,
		CHAddrRaw: req.CHAddrRaw,
		SName:     serverIPStr,
		File:      bootFile,
	}

	opts := []dhcpOption{
		{Code: optMessageType, Value: []byte{replyType}},
		{Code: optServerID, Value: serverIP},
		{Code: optVendorClass, Value: []byte(vendorClassReply)},
		{Code: optVendorSpecific, Value: buildPXEVendorOptions()},
		{Code: optTFTPServerName, Value: []byte(serverIPStr)},
		{Code: optBootfileName, Value: []byte(bootFile)},
	}
	if guid, ok := req.Options[optClientGUID]; ok && len(guid) > 0 {
		opts = append(opts, dhcpOption{Code: optClientGUID, Value: guid})
	}

	return marshalDHCPPacket(reply, opts)
}

// handleStandaloneDHCP handles full RFC 2131 DHCP allocation + PXE boot options on UDP port 67.
func (s *Service) handleStandaloneDHCP(req *dhcpPacket) []byte {
	if s.pool == nil {
		return nil
	}

	msgType := req.messageType()
	mac := req.macKey()
	serverIP := s.cfg.ServerIP.To4()
	serverIPStr := serverIP.String()
	arch := req.clientArch()
	isIPXE := req.isIPXE()
	bootFile := SelectBootFile(arch, isIPXE, serverIPStr, s.cfg.HTTPPort)

	switch msgType {
	case dhcpDiscover:
		offeredIP, ok := s.pool.offer(mac, req.requestedIP())
		if !ok {
			s.logf("Standalone DHCP pool exhausted for %s", mac)
			return nil
		}
		s.logf("Standalone DHCP DISCOVER from %s (arch=%s, ipxe=%v) -> OFFER %s (%s)",
			mac, arch.String(), isIPXE, offeredIP.String(), bootFile)
		return s.buildStandaloneReply(req, dhcpOffer, offeredIP, bootFile)

	case dhcpRequest:
		if sid := req.serverID(); sid != nil && !sid.Equal(serverIP) {
			// Client selected another DHCP server; ignore.
			return nil
		}
		reqIP := req.requestedIP()
		if reqIP == nil && req.CIAddr != nil && !req.CIAddr.Equal(net.IPv4zero) {
			reqIP = req.CIAddr
		}
		assignedIP, ok := s.pool.commit(mac, reqIP)
		if !ok {
			s.logf("Standalone DHCP REQUEST from %s for %v -> NAK", mac, reqIP)
			return s.buildDHCPNAK(req)
		}
		s.logf("Standalone DHCP REQUEST from %s (arch=%s, ipxe=%v) -> ACK %s (%s)",
			mac, arch.String(), isIPXE, assignedIP.String(), bootFile)
		return s.buildStandaloneReply(req, dhcpAck, assignedIP, bootFile)

	case dhcpRelease, dhcpDecline:
		s.pool.release(mac)
		s.logf("Standalone DHCP RELEASE/DECLINE from %s", mac)
		return nil

	case dhcpInform:
		return s.buildStandaloneInformAck(req, bootFile)

	default:
		return nil
	}
}

func (s *Service) buildStandaloneReply(req *dhcpPacket, replyType byte, yiaddr net.IP, bootFile string) []byte {
	serverIP := s.cfg.ServerIP.To4()
	serverIPStr := serverIP.String()

	subnetMask := s.cfg.SubnetMask.To4()
	if subnetMask == nil {
		subnetMask = net.IPv4(255, 255, 255, 0).To4()
	}
	gateway := s.cfg.Gateway.To4()
	if gateway == nil {
		gateway = serverIP
	}
	dns := s.cfg.DNS.To4()
	if dns == nil {
		dns = serverIP
	}

	leaseBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(leaseBytes, defaultLeaseSec)

	reply := &dhcpPacket{
		Op:        bootpOpReply,
		HType:     req.HType,
		HLen:      req.HLen,
		Hops:      0,
		XID:       req.XID,
		Secs:      0,
		Flags:     req.Flags,
		CIAddr:    net.IPv4zero.To4(),
		YIAddr:    yiaddr.To4(),
		SIAddr:    serverIP,
		GIAddr:    req.GIAddr,
		CHAddr:    req.CHAddr,
		CHAddrRaw: req.CHAddrRaw,
		SName:     serverIPStr,
		File:      bootFile,
	}

	opts := []dhcpOption{
		{Code: optMessageType, Value: []byte{replyType}},
		{Code: optServerID, Value: serverIP},
		{Code: optLeaseTime, Value: leaseBytes},
		{Code: optSubnetMask, Value: subnetMask},
		{Code: optRouter, Value: gateway},
		{Code: optDNS, Value: dns},
		{Code: optTFTPServerName, Value: []byte(serverIPStr)},
		{Code: optBootfileName, Value: []byte(bootFile)},
	}

	if req.isPXEClient() {
		vendorReply := "PXEClient"
		if strings.HasPrefix(req.vendorClass(), "HTTPClient") {
			vendorReply = "HTTPClient"
		}
		opts = append(opts, dhcpOption{Code: optVendorClass, Value: []byte(vendorReply)})
	}
	if guid, ok := req.Options[optClientGUID]; ok && len(guid) > 0 {
		opts = append(opts, dhcpOption{Code: optClientGUID, Value: guid})
	}

	return marshalDHCPPacket(reply, opts)
}

func (s *Service) buildStandaloneInformAck(req *dhcpPacket, bootFile string) []byte {
	serverIP := s.cfg.ServerIP.To4()
	serverIPStr := serverIP.String()

	subnetMask := s.cfg.SubnetMask.To4()
	if subnetMask == nil {
		subnetMask = net.IPv4(255, 255, 255, 0).To4()
	}
	gateway := s.cfg.Gateway.To4()
	if gateway == nil {
		gateway = serverIP
	}
	dns := s.cfg.DNS.To4()
	if dns == nil {
		dns = serverIP
	}

	reply := &dhcpPacket{
		Op:        bootpOpReply,
		HType:     req.HType,
		HLen:      req.HLen,
		XID:       req.XID,
		Flags:     req.Flags,
		CIAddr:    req.CIAddr,
		YIAddr:    net.IPv4zero.To4(),
		SIAddr:    serverIP,
		GIAddr:    req.GIAddr,
		CHAddr:    req.CHAddr,
		CHAddrRaw: req.CHAddrRaw,
		SName:     serverIPStr,
		File:      bootFile,
	}

	opts := []dhcpOption{
		{Code: optMessageType, Value: []byte{dhcpAck}},
		{Code: optServerID, Value: serverIP},
		{Code: optSubnetMask, Value: subnetMask},
		{Code: optRouter, Value: gateway},
		{Code: optDNS, Value: dns},
		{Code: optTFTPServerName, Value: []byte(serverIPStr)},
		{Code: optBootfileName, Value: []byte(bootFile)},
	}
	return marshalDHCPPacket(reply, opts)
}

func (s *Service) buildDHCPNAK(req *dhcpPacket) []byte {
	serverIP := s.cfg.ServerIP.To4()
	reply := &dhcpPacket{
		Op:        bootpOpReply,
		HType:     req.HType,
		HLen:      req.HLen,
		XID:       req.XID,
		Flags:     req.Flags,
		CIAddr:    net.IPv4zero.To4(),
		YIAddr:    net.IPv4zero.To4(),
		SIAddr:    net.IPv4zero.To4(),
		GIAddr:    req.GIAddr,
		CHAddr:    req.CHAddr,
		CHAddrRaw: req.CHAddrRaw,
	}
	opts := []dhcpOption{
		{Code: optMessageType, Value: []byte{dhcpNak}},
		{Code: optServerID, Value: serverIP},
	}
	return marshalDHCPPacket(reply, opts)
}

// leasePool manages an in-memory IPv4 lease pool for Standalone DHCP mode.
type dhcpLease struct {
	ip        uint32
	mac       string
	expiresAt time.Time
	committed bool
}

type leasePool struct {
	mu            sync.Mutex
	start         uint32
	end           uint32
	serverIP      uint32
	leaseDuration time.Duration
	byMAC         map[string]*dhcpLease
	byIP          map[uint32]string
}

func newLeasePool(startIP, endIP, serverIP net.IP, leaseDuration time.Duration) (*leasePool, error) {
	s4 := startIP.To4()
	e4 := endIP.To4()
	if s4 == nil || e4 == nil {
		return nil, errors.New("valid IPv4 PoolStart and PoolEnd are required")
	}
	start := ipToUint32(s4)
	end := ipToUint32(e4)
	if start > end {
		return nil, fmt.Errorf("PoolStart (%s) must be <= PoolEnd (%s)", s4.String(), e4.String())
	}
	var srv uint32
	if srv4 := serverIP.To4(); srv4 != nil {
		srv = ipToUint32(srv4)
	}
	return &leasePool{
		start:         start,
		end:           end,
		serverIP:      srv,
		leaseDuration: leaseDuration,
		byMAC:         make(map[string]*dhcpLease),
		byIP:          make(map[uint32]string),
	}, nil
}

func (p *leasePool) purgeExpiredLocked(now time.Time) {
	for mac, lease := range p.byMAC {
		if now.After(lease.expiresAt) {
			delete(p.byIP, lease.ip)
			delete(p.byMAC, mac)
		}
	}
}

func (p *leasePool) offer(mac string, requestedIP net.IP) (net.IP, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	p.purgeExpiredLocked(now)

	// Reuse existing lease for this MAC if present.
	if existing, ok := p.byMAC[mac]; ok {
		if !existing.committed {
			existing.expiresAt = now.Add(pendingOfferTTL)
		}
		return uint32ToIP(existing.ip), true
	}

	// Honor client's requested IP if valid and available.
	if req4 := requestedIP.To4(); req4 != nil {
		reqU := ipToUint32(req4)
		if reqU >= p.start && reqU <= p.end && reqU != p.serverIP {
			if owner, taken := p.byIP[reqU]; !taken || owner == mac {
				lease := &dhcpLease{
					ip:        reqU,
					mac:       mac,
					expiresAt: now.Add(pendingOfferTTL),
					committed: false,
				}
				p.byMAC[mac] = lease
				p.byIP[reqU] = mac
				return uint32ToIP(reqU), true
			}
		}
	}

	// Scan for first available IP in pool.
	for candidate := p.start; candidate <= p.end; candidate++ {
		if candidate == p.serverIP {
			continue
		}
		if _, taken := p.byIP[candidate]; !taken {
			lease := &dhcpLease{
				ip:        candidate,
				mac:       mac,
				expiresAt: now.Add(pendingOfferTTL),
				committed: false,
			}
			p.byMAC[mac] = lease
			p.byIP[candidate] = mac
			return uint32ToIP(candidate), true
		}
		if candidate == 0xFFFFFFFF {
			break
		}
	}

	return nil, false
}

func (p *leasePool) commit(mac string, requestedIP net.IP) (net.IP, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	p.purgeExpiredLocked(now)

	var target uint32
	if req4 := requestedIP.To4(); req4 != nil && !req4.Equal(net.IPv4zero) {
		target = ipToUint32(req4)
	} else if existing, ok := p.byMAC[mac]; ok {
		target = existing.ip
	} else {
		return nil, false
	}

	if target < p.start || target > p.end || target == p.serverIP {
		return nil, false
	}

	if owner, taken := p.byIP[target]; taken && owner != mac {
		return nil, false
	}

	// If MAC previously held a different IP, release the old one.
	if prev, ok := p.byMAC[mac]; ok && prev.ip != target {
		delete(p.byIP, prev.ip)
	}

	lease := &dhcpLease{
		ip:        target,
		mac:       mac,
		expiresAt: now.Add(p.leaseDuration),
		committed: true,
	}
	p.byMAC[mac] = lease
	p.byIP[target] = mac
	return uint32ToIP(target), true
}

func (p *leasePool) release(mac string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if lease, ok := p.byMAC[mac]; ok {
		delete(p.byIP, lease.ip)
		delete(p.byMAC, mac)
	}
}

func (p *leasePool) activeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	p.purgeExpiredLocked(now)
	count := 0
	for _, lease := range p.byMAC {
		if lease.committed {
			count++
		}
	}
	return count
}

func ipToUint32(ip net.IP) uint32 {
	ip4 := ip.To4()
	if ip4 == nil {
		return 0
	}
	return binary.BigEndian.Uint32(ip4)
}

func uint32ToIP(v uint32) net.IP {
	ip := make(net.IP, 4)
	binary.BigEndian.PutUint32(ip, v)
	return ip
}

func copyIP4(dst []byte, ip net.IP) {
	if ip4 := ip.To4(); ip4 != nil {
		copy(dst, ip4)
	}
}

func copyCString(dst []byte, s string) {
	if len(s) >= len(dst) {
		copy(dst, s[:len(dst)-1])
		return
	}
	copy(dst, s)
}

func trimNullString(b []byte) string {
	if idx := bytes.IndexByte(b, 0); idx >= 0 {
		return string(b[:idx])
	}
	return string(b)
}
