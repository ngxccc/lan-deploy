package pxe

import (
	"encoding/binary"
	"net"
	"strings"

	"lan-deploy/internal/contract"
)

// dhcpEngine implements pure, socket-free ProxyDHCP (ports 67 & 4011) and Standalone DHCP packet handling.
type dhcpEngine struct {
	cfg  Config
	pool *leasePool
	logf func(string, ...interface{})
}

func newDHCPEngine(cfg Config, pool *leasePool, logf func(string, ...interface{})) *dhcpEngine {
	return &dhcpEngine{
		cfg:  cfg,
		pool: pool,
		logf: logf,
	}
}

func (e *dhcpEngine) log(format string, args ...interface{}) {
	if e.logf != nil {
		e.logf(format, args...)
	}
}

func (e *dhcpEngine) handlePacket(req *dhcpPacket, isProxyPort bool) []byte {
	if req == nil || req.Op != bootpOpRequest {
		return nil
	}
	if isProxyPort {
		return e.handleProxyPort4011(req)
	}
	if e.cfg.Mode == contract.DHCPModeStandalone {
		return e.handleStandaloneDHCP(req)
	}
	return e.handleProxyDHCP67(req)
}

// handleProxyDHCP67 handles ProxyDHCP packets arriving on UDP port 67.
// It strictly leaves yiaddr = 0.0.0.0 so it never conflicts with an existing router DHCP server.
func (e *dhcpEngine) handleProxyDHCP67(req *dhcpPacket) []byte {
	if !req.isPXEClient() {
		return nil
	}

	msgType := req.messageType()
	serverIP := e.cfg.ServerIP.To4()
	serverIPStr := serverIP.String()
	arch := req.clientArch()
	isIPXE := req.isIPXE()
	bootFile := SelectBootFile(arch, isIPXE, serverIPStr, e.cfg.HTTPPort)

	switch msgType {
	case dhcpDiscover:
		e.log("ProxyDHCP DISCOVER from %s (arch=%s, ipxe=%v) -> OFFER %s",
			req.macKey(), arch.String(), isIPXE, bootFile)
		return e.buildProxyReply(req, dhcpOffer, bootFile)
	case dhcpRequest:
		// Only answer DHCPREQUEST on port 67 when Option 54 explicitly targets our ProxyDHCP
		// ServerIP (some legacy Realtek/Broadcom PXE ROMs send ProxyDHCP REQUEST to port 67
		// instead of port 4011). Never reply to requests targeting the LAN router DHCP server.
		sid := req.serverID()
		if sid == nil || !sid.Equal(serverIP) {
			return nil
		}
		e.log("ProxyDHCP:67 REQUEST from %s (arch=%s, ipxe=%v) -> ACK %s",
			req.macKey(), arch.String(), isIPXE, bootFile)
		return e.buildProxyReply(req, dhcpAck, bootFile)
	default:
		return nil
	}
}

// handleProxyPort4011 handles PXE-specific DHCPREQUEST/DHCPINFORM packets on UDP port 4011.
func (e *dhcpEngine) handleProxyPort4011(req *dhcpPacket) []byte {
	msgType := req.messageType()
	if msgType != dhcpRequest && msgType != dhcpInform && msgType != dhcpDiscover {
		return nil
	}

	arch := req.clientArch()
	isIPXE := req.isIPXE()
	serverIPStr := e.cfg.ServerIP.To4().String()
	bootFile := SelectBootFile(arch, isIPXE, serverIPStr, e.cfg.HTTPPort)

	e.log("ProxyDHCP:4011 REQUEST from %s (arch=%s, ipxe=%v) -> ACK %s",
		req.macKey(), arch.String(), isIPXE, bootFile)

	return e.buildProxyReply(req, dhcpAck, bootFile)
}

func (e *dhcpEngine) buildProxyReply(req *dhcpPacket, replyType byte, bootFile string) []byte {
	serverIP := e.cfg.ServerIP.To4()
	serverIPStr := serverIP.String()

	vendorClassReply := pxeVendorClassReply(req)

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
	}
	// Omit Option 43 for UEFI clients so EDK2 / AMI Aptio V (e.g. ASUS UEFI) classifies
	// the ProxyDHCP offer as PxeOfferTypeProxyBinl (direct UDP 4011 REQUEST -> ACK -> TFTP)
	// instead of PxeOfferTypeProxyPxe10 (which triggers PXE-E21: Remote boot canceled on
	// firmware expecting PXE_BOOT_MENU / PXE_MENU_PROMPT when Option 43 is present).
	// Keep Option 43 (0x0b) for Legacy BIOS PXE ROMs.
	if req.clientArch() == ArchBIOSLegacy {
		opts = append(opts, dhcpOption{Code: optVendorSpecific, Value: buildPXEVendorOptions()})
	}
	if guid, ok := req.Options[optClientGUID]; ok && len(guid) > 0 {
		opts = append(opts, dhcpOption{Code: optClientGUID, Value: guid})
	}
	opts = append(opts,
		dhcpOption{Code: optTFTPServerName, Value: []byte(serverIPStr)},
		dhcpOption{Code: optBootfileName, Value: []byte(bootFile)},
	)

	return marshalDHCPPacket(reply, opts)
}

// handleStandaloneDHCP handles full RFC 2131 DHCP allocation + PXE boot options on UDP port 67.
func (e *dhcpEngine) handleStandaloneDHCP(req *dhcpPacket) []byte {
	if e.pool == nil {
		return nil
	}

	msgType := req.messageType()
	mac := req.macKey()
	serverIP := e.cfg.ServerIP.To4()
	serverIPStr := serverIP.String()
	arch := req.clientArch()
	isIPXE := req.isIPXE()
	bootFile := SelectBootFile(arch, isIPXE, serverIPStr, e.cfg.HTTPPort)

	switch msgType {
	case dhcpDiscover:
		offeredIP, ok := e.pool.offer(mac, req.requestedIP())
		if !ok {
			e.log("Standalone DHCP pool exhausted for %s", mac)
			return nil
		}
		e.log("Standalone DHCP DISCOVER from %s (arch=%s, ipxe=%v) -> OFFER %s (%s)",
			mac, arch.String(), isIPXE, offeredIP.String(), bootFile)
		return e.buildStandaloneReply(req, dhcpOffer, offeredIP, bootFile, true)

	case dhcpRequest:
		if sid := req.serverID(); sid != nil && !sid.Equal(serverIP) {
			// Client selected another DHCP server; ignore.
			return nil
		}
		reqIP := req.requestedIP()
		if reqIP == nil && req.CIAddr != nil && !req.CIAddr.Equal(net.IPv4zero) {
			reqIP = req.CIAddr
		}
		assignedIP, ok := e.pool.commit(mac, reqIP)
		if !ok {
			e.log("Standalone DHCP REQUEST from %s for %v -> NAK", mac, reqIP)
			return e.buildDHCPNAK(req)
		}
		e.log("Standalone DHCP REQUEST from %s (arch=%s, ipxe=%v) -> ACK %s (%s)",
			mac, arch.String(), isIPXE, assignedIP.String(), bootFile)
		return e.buildStandaloneReply(req, dhcpAck, assignedIP, bootFile, true)

	case dhcpRelease, dhcpDecline:
		e.pool.release(mac)
		e.log("Standalone DHCP RELEASE/DECLINE from %s", mac)
		return nil

	case dhcpInform:
		return e.buildStandaloneReply(req, dhcpAck, net.IPv4zero.To4(), bootFile, false)

	default:
		return nil
	}
}

func (e *dhcpEngine) buildStandaloneReply(req *dhcpPacket, replyType byte, yiaddr net.IP, bootFile string, includeLease bool) []byte {
	serverIP := e.cfg.ServerIP.To4()
	serverIPStr := serverIP.String()

	subnetMask := e.cfg.SubnetMask.To4()
	if subnetMask == nil {
		subnetMask = net.IPv4(255, 255, 255, 0).To4()
	}
	gateway := e.cfg.Gateway.To4()
	if gateway == nil {
		gateway = serverIP
	}
	dns := e.cfg.DNS.To4()
	if dns == nil {
		dns = serverIP
	}

	ciaddr := net.IPv4zero.To4()
	if !includeLease {
		// RFC 2131 §4.3.5: DHCPINFORM ACK keeps client's CIAddr and leaves YIAddr = 0.0.0.0.
		ciaddr = req.CIAddr
	}

	reply := &dhcpPacket{
		Op:        bootpOpReply,
		HType:     req.HType,
		HLen:      req.HLen,
		Hops:      0,
		XID:       req.XID,
		Secs:      0,
		Flags:     req.Flags,
		CIAddr:    ciaddr,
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
	}
	if includeLease {
		leaseBytes := make([]byte, 4)
		binary.BigEndian.PutUint32(leaseBytes, defaultLeaseSec)
		opts = append(opts, dhcpOption{Code: optLeaseTime, Value: leaseBytes})
	}
	opts = append(opts,
		dhcpOption{Code: optSubnetMask, Value: subnetMask},
		dhcpOption{Code: optRouter, Value: gateway},
		dhcpOption{Code: optDNS, Value: dns},
	)

	if includeLease {
		// Only send Option 60 ("HTTPClient") for UEFI HTTP Boot (required by UEFI 2.5+).
		// Omit Option 60 ("PXEClient") in Standalone DHCP replies so EDK2 UefiPxeBcDxe
		// classifies the reply as PxeOfferTypeDhcpOnly (direct TFTP boot of siaddr + file)
		// instead of PxeOfferTypeDhcpBinl waiting for port 4011 (PXE-E16).
		if req.isHTTPClient() {
			opts = append(opts, dhcpOption{Code: optVendorClass, Value: []byte("HTTPClient")})
		}
		if guid, ok := req.Options[optClientGUID]; ok && len(guid) > 0 {
			opts = append(opts, dhcpOption{Code: optClientGUID, Value: guid})
		}
	}

	opts = append(opts,
		dhcpOption{Code: optTFTPServerName, Value: []byte(serverIPStr)},
		dhcpOption{Code: optBootfileName, Value: []byte(bootFile)},
	)

	return marshalDHCPPacket(reply, opts)
}

func pxeVendorClassReply(req *dhcpPacket) string {
	if strings.HasPrefix(req.vendorClass(), "HTTPClient") {
		return "HTTPClient"
	}
	return "PXEClient"
}

func (e *dhcpEngine) buildDHCPNAK(req *dhcpPacket) []byte {
	serverIP := e.cfg.ServerIP.To4()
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
