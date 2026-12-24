package pxe

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"lan-deploy/internal/contract"
)

func TestDetectClientArch(t *testing.T) {
	tests := []struct {
		name   string
		opt93  []byte
		expect ClientArch
	}{
		{name: "nil defaults to BIOS", opt93: nil, expect: ArchBIOSLegacy},
		{name: "short slice defaults to BIOS", opt93: []byte{0x00}, expect: ArchBIOSLegacy},
		{name: "BIOS legacy", opt93: []byte{0x00, 0x00}, expect: ArchBIOSLegacy},
		{name: "UEFI 64-bit", opt93: []byte{0x00, 0x07}, expect: ArchUEFI64},
		{name: "UEFI BC", opt93: []byte{0x00, 0x09}, expect: ArchUEFIBCS},
		{name: "UEFI HTTP 64-bit", opt93: []byte{0x00, 0x10}, expect: ArchUEFIHTTP64},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectClientArch(tc.opt93)
			if got != tc.expect {
				t.Fatalf("DetectClientArch(%x) = %v, want %v", tc.opt93, got, tc.expect)
			}
		})
	}
}

func TestSelectBootFile(t *testing.T) {
	tests := []struct {
		name     string
		arch     ClientArch
		isIPXE   bool
		serverIP string
		httpPort int
		want     string
	}{
		{
			name:     "iPXE chainload",
			arch:     ArchBIOSLegacy,
			isIPXE:   true,
			serverIP: "192.168.1.10",
			httpPort: 8080,
			want:     "http://192.168.1.10:8080/boot/boot.ipxe",
		},
		{
			name:     "iPXE overrides UEFI64",
			arch:     ArchUEFI64,
			isIPXE:   true,
			serverIP: "10.0.0.5",
			httpPort: 9000,
			want:     "http://10.0.0.5:9000/boot/boot.ipxe",
		},
		{
			name:     "UEFI64 Secure Boot shim",
			arch:     ArchUEFI64,
			isIPXE:   false,
			serverIP: "192.168.1.10",
			httpPort: 8080,
			want:     "shimx64.efi",
		},
		{
			name:     "UEFI BC Secure Boot shim",
			arch:     ArchUEFIBCS,
			isIPXE:   false,
			serverIP: "192.168.1.10",
			httpPort: 8080,
			want:     "shimx64.efi",
		},
		{
			name:     "Legacy BIOS HP Compaq 6000 Pro",
			arch:     ArchBIOSLegacy,
			isIPXE:   false,
			serverIP: "192.168.1.10",
			httpPort: 8080,
			want:     "undionly.kpxe",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SelectBootFile(tc.arch, tc.isIPXE, tc.serverIP, tc.httpPort)
			if got != tc.want {
				t.Fatalf("SelectBootFile(%v, %v) = %q, want %q", tc.arch, tc.isIPXE, got, tc.want)
			}
		})
	}
}

func makeTestDHCPRequest(mac string, msgType byte, opts ...dhcpOption) *dhcpPacket {
	hw, _ := net.ParseMAC(mac)
	p := &dhcpPacket{
		Op:     bootpOpRequest,
		HType:  bootpHTypeEth,
		HLen:   bootpHLenEth,
		XID:    0x12345678,
		Flags:  bootpFlagBcast,
		CIAddr: net.IPv4zero.To4(),
		YIAddr: net.IPv4zero.To4(),
		SIAddr: net.IPv4zero.To4(),
		GIAddr: net.IPv4zero.To4(),
		CHAddr: hw,
	}
	allOpts := make([]dhcpOption, 0, len(opts)+1)
	allOpts = append(allOpts, dhcpOption{Code: optMessageType, Value: []byte{msgType}})
	allOpts = append(allOpts, opts...)
	raw := marshalDHCPPacket(p, allOpts)
	parsed, err := parseDHCPPacket(raw)
	if err != nil {
		panic(err)
	}
	return parsed
}

func TestDHCPPacketParseAndBuild(t *testing.T) {
	req := makeTestDHCPRequest("00:11:22:33:44:55", dhcpDiscover,
		dhcpOption{Code: optRequestedIP, Value: net.IPv4(192, 168, 10, 50).To4()},
		dhcpOption{Code: optVendorClass, Value: []byte("PXEClient:Arch:00007:UNDI:003016")},
		dhcpOption{Code: optUserClass, Value: []byte("iPXE")},
		dhcpOption{Code: optClientArch, Value: []byte{0x00, 0x07}},
	)

	if req.Op != bootpOpRequest {
		t.Fatalf("Op = %d, want %d", req.Op, bootpOpRequest)
	}
	if req.XID != 0x12345678 {
		t.Fatalf("XID = %x, want 12345678", req.XID)
	}
	if req.macKey() != "00:11:22:33:44:55" {
		t.Fatalf("macKey = %q", req.macKey())
	}
	if req.messageType() != dhcpDiscover {
		t.Fatalf("messageType = %d, want %d", req.messageType(), dhcpDiscover)
	}
	if !req.requestedIP().Equal(net.IPv4(192, 168, 10, 50)) {
		t.Fatalf("requestedIP = %v", req.requestedIP())
	}
	if !req.isPXEClient() {
		t.Fatalf("expected isPXEClient() == true")
	}
	if !req.isIPXE() {
		t.Fatalf("expected isIPXE() == true")
	}
	if req.clientArch() != ArchUEFI64 {
		t.Fatalf("clientArch = %v, want %v", req.clientArch(), ArchUEFI64)
	}

	// Reject truncated packet and bad magic cookie.
	if _, err := parseDHCPPacket(make([]byte, 100)); err == nil {
		t.Fatalf("expected error for short packet")
	}
	badCookie := make([]byte, 300)
	badCookie[236] = 1
	if _, err := parseDHCPPacket(badCookie); err == nil {
		t.Fatalf("expected error for invalid magic cookie")
	}
}

func TestProxyDHCPOfferAndPort4011Ack(t *testing.T) {
	srvIP := net.IPv4(192, 168, 1, 20).To4()
	svc := NewService(Config{
		Mode:     contract.DHCPModeProxy,
		ServerIP: srvIP,
		HTTPPort: 8080,
	}, nil)

	// Non-PXE client must be ignored so we never conflict with an existing router.
	nonPXE := makeTestDHCPRequest("aa:bb:cc:dd:ee:01", dhcpDiscover)
	if reply := svc.engine.handleProxyDHCP67(nonPXE); reply != nil {
		t.Fatalf("expected nil reply for non-PXE client in ProxyDHCP mode, got %d bytes", len(reply))
	}

	// Legacy BIOS PXEClient DISCOVER on UDP 67 -> ProxyDHCPOFFER with yiaddr=0.0.0.0.
	biosDiscover := makeTestDHCPRequest("aa:bb:cc:dd:ee:02", dhcpDiscover,
		dhcpOption{Code: optVendorClass, Value: []byte("PXEClient:Arch:00000:UNDI:002001")},
		dhcpOption{Code: optClientArch, Value: []byte{0x00, 0x00}},
	)
	rawOffer := svc.engine.handleProxyDHCP67(biosDiscover)
	if rawOffer == nil {
		t.Fatalf("expected ProxyDHCPOFFER, got nil")
	}
	offer, err := parseDHCPPacket(rawOffer)
	if err != nil {
		t.Fatalf("parse ProxyDHCPOFFER: %v", err)
	}
	if offer.Op != bootpOpReply {
		t.Fatalf("Op = %d, want reply", offer.Op)
	}
	if !offer.YIAddr.Equal(net.IPv4zero) {
		t.Fatalf("ProxyDHCP MUST keep yiaddr=0.0.0.0, got %s", offer.YIAddr.String())
	}
	if !offer.SIAddr.Equal(srvIP) {
		t.Fatalf("siaddr = %s, want %s", offer.SIAddr.String(), srvIP.String())
	}
	if offer.messageType() != dhcpOffer {
		t.Fatalf("Option 53 = %d, want DHCPOFFER", offer.messageType())
	}
	if !offer.serverID().Equal(srvIP) {
		t.Fatalf("Option 54 = %v, want %s", offer.serverID(), srvIP.String())
	}
	if offer.vendorClass() != "PXEClient" {
		t.Fatalf("Option 60 = %q, want PXEClient", offer.vendorClass())
	}
	if len(offer.Options[optVendorSpecific]) == 0 {
		t.Fatalf("expected Option 43 PXE vendor options")
	}
	if string(offer.Options[optTFTPServerName]) != srvIP.String() {
		t.Fatalf("Option 66 = %q, want %q", string(offer.Options[optTFTPServerName]), srvIP.String())
	}
	if string(offer.Options[optBootfileName]) != "undionly.kpxe" || offer.File != "undionly.kpxe" {
		t.Fatalf("bootfile mismatch: opt67=%q file=%q", string(offer.Options[optBootfileName]), offer.File)
	}

	// UEFI64 PXE DHCPREQUEST on UDP 4011 -> PXE ACK with yiaddr=0.0.0.0, siaddr=ServerIP, bootfile=shimx64.efi.
	uefiReq := makeTestDHCPRequest("aa:bb:cc:dd:ee:03", dhcpRequest,
		dhcpOption{Code: optVendorClass, Value: []byte("PXEClient:Arch:00007:UNDI:003016")},
		dhcpOption{Code: optClientArch, Value: []byte{0x00, 0x07}},
	)
	rawAck := svc.engine.handleProxyPort4011(uefiReq)
	if rawAck == nil {
		t.Fatalf("expected ProxyDHCP:4011 ACK, got nil")
	}
	ack, err := parseDHCPPacket(rawAck)
	if err != nil {
		t.Fatalf("parse port 4011 ACK: %v", err)
	}
	if !ack.YIAddr.Equal(net.IPv4zero) {
		t.Fatalf("port 4011 ACK yiaddr = %s, want 0.0.0.0", ack.YIAddr.String())
	}
	if !ack.SIAddr.Equal(srvIP) {
		t.Fatalf("port 4011 ACK siaddr = %s, want %s", ack.SIAddr.String(), srvIP.String())
	}
	if ack.messageType() != dhcpAck {
		t.Fatalf("port 4011 Option 53 = %d, want DHCPACK", ack.messageType())
	}
	if ack.File != "shimx64.efi" || string(ack.Options[optBootfileName]) != "shimx64.efi" {
		t.Fatalf("port 4011 bootfile = %q / opt67=%q, want shimx64.efi", ack.File, string(ack.Options[optBootfileName]))
	}
}

func TestStandaloneDHCPLeaseAllocation(t *testing.T) {
	srvIP := net.IPv4(192, 168, 50, 1).To4()
	poolStart := net.IPv4(192, 168, 50, 100).To4()
	poolEnd := net.IPv4(192, 168, 50, 101).To4()
	mask := net.IPv4(255, 255, 255, 0).To4()
	gw := net.IPv4(192, 168, 50, 1).To4()
	dns := net.IPv4(8, 8, 8, 8).To4()

	svc := NewService(Config{
		Mode:       contract.DHCPModeStandalone,
		ServerIP:   srvIP,
		HTTPPort:   8080,
		PoolStart:  poolStart,
		PoolEnd:    poolEnd,
		SubnetMask: mask,
		Gateway:    gw,
		DNS:        dns,
	}, nil)

	pool, err := newLeasePool(poolStart, poolEnd, srvIP)
	if err != nil {
		t.Fatalf("newLeasePool: %v", err)
	}
	svc.pool = pool
	svc.engine = newDHCPEngine(svc.cfg, pool, nil)

	// Client 1: DISCOVER -> OFFER -> REQUEST -> ACK.
	disc1 := makeTestDHCPRequest("10:20:30:40:50:01", dhcpDiscover,
		dhcpOption{Code: optVendorClass, Value: []byte("PXEClient:Arch:00000:UNDI:002001")},
		dhcpOption{Code: optUserClass, Value: []byte("iPXE")},
		dhcpOption{Code: optClientArch, Value: []byte{0x00, 0x00}},
	)
	offer1, err := parseDHCPPacket(svc.engine.handleStandaloneDHCP(disc1))
	if err != nil {
		t.Fatalf("parse offer1: %v", err)
	}
	if offer1.messageType() != dhcpOffer {
		t.Fatalf("offer1 type = %d, want OFFER", offer1.messageType())
	}
	if !offer1.YIAddr.Equal(net.IPv4(192, 168, 50, 100)) {
		t.Fatalf("offer1 yiaddr = %s, want 192.168.50.100", offer1.YIAddr.String())
	}
	if !net.IP(offer1.Options[optSubnetMask]).Equal(mask) {
		t.Fatalf("subnet mask mismatch")
	}
	if !net.IP(offer1.Options[optRouter]).Equal(gw) {
		t.Fatalf("router mismatch")
	}
	if !net.IP(offer1.Options[optDNS]).Equal(dns) {
		t.Fatalf("dns mismatch")
	}
	if binary.BigEndian.Uint32(offer1.Options[optLeaseTime]) != defaultLeaseSec {
		t.Fatalf("lease time mismatch")
	}
	if offer1.File != "http://192.168.50.1:8080/boot/boot.ipxe" {
		t.Fatalf("iPXE bootfile = %q", offer1.File)
	}

	req1 := makeTestDHCPRequest("10:20:30:40:50:01", dhcpRequest,
		dhcpOption{Code: optRequestedIP, Value: offer1.YIAddr.To4()},
		dhcpOption{Code: optServerID, Value: srvIP},
		dhcpOption{Code: optVendorClass, Value: []byte("PXEClient:Arch:00000:UNDI:002001")},
		dhcpOption{Code: optUserClass, Value: []byte("iPXE")},
	)
	ack1, err := parseDHCPPacket(svc.engine.handleStandaloneDHCP(req1))
	if err != nil {
		t.Fatalf("parse ack1: %v", err)
	}
	if ack1.messageType() != dhcpAck || !ack1.YIAddr.Equal(net.IPv4(192, 168, 50, 100)) {
		t.Fatalf("unexpected ack1: type=%d yiaddr=%s", ack1.messageType(), ack1.YIAddr.String())
	}
	if svc.Stats().ActiveLeases != 1 {
		t.Fatalf("ActiveLeases = %d, want 1", svc.Stats().ActiveLeases)
	}

	// Client 2 requests IP already owned by Client 1 -> NAK.
	conflictReq := makeTestDHCPRequest("10:20:30:40:50:02", dhcpRequest,
		dhcpOption{Code: optRequestedIP, Value: net.IPv4(192, 168, 50, 100).To4()},
		dhcpOption{Code: optServerID, Value: srvIP},
	)
	nak, err := parseDHCPPacket(svc.engine.handleStandaloneDHCP(conflictReq))
	if err != nil {
		t.Fatalf("parse nak: %v", err)
	}
	if nak.messageType() != dhcpNak {
		t.Fatalf("expected DHCPNAK for conflicting IP, got %d", nak.messageType())
	}

	// Client 2 DISCOVER -> receives second IP 192.168.50.101.
	disc2 := makeTestDHCPRequest("10:20:30:40:50:02", dhcpDiscover)
	offer2, err := parseDHCPPacket(svc.engine.handleStandaloneDHCP(disc2))
	if err != nil {
		t.Fatalf("parse offer2: %v", err)
	}
	if !offer2.YIAddr.Equal(net.IPv4(192, 168, 50, 101)) {
		t.Fatalf("offer2 yiaddr = %s, want 192.168.50.101", offer2.YIAddr.String())
	}

	// Client 3 DISCOVER -> pool exhausted (only 2 IPs in range).
	disc3 := makeTestDHCPRequest("10:20:30:40:50:03", dhcpDiscover)
	if reply3 := svc.engine.handleStandaloneDHCP(disc3); reply3 != nil {
		t.Fatalf("expected nil when pool is exhausted")
	}

	// Client 1 RELEASE frees lease.
	rel1 := makeTestDHCPRequest("10:20:30:40:50:01", dhcpRelease)
	svc.engine.handleStandaloneDHCP(rel1)
	if svc.Stats().ActiveLeases != 0 {
		t.Fatalf("ActiveLeases after release = %d, want 0", svc.Stats().ActiveLeases)
	}
}

func buildTestTFTPRRQ(filename, mode string, opts ...[2]string) []byte {
	var b bytes.Buffer
	b.Write([]byte{0, byte(tftpOpRRQ)})
	b.WriteString(filename)
	b.WriteByte(0)
	b.WriteString(mode)
	b.WriteByte(0)
	for _, opt := range opts {
		b.WriteString(opt[0])
		b.WriteByte(0)
		b.WriteString(opt[1])
		b.WriteByte(0)
	}
	return b.Bytes()
}

func tftpClientFetch(t *testing.T, serverAddr *net.UDPAddr, filename string, opts [][2]string) ([]byte, map[string]string, uint16) {
	t.Helper()

	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("client ListenUDP: %v", err)
	}
	defer conn.Close()

	rrq := buildTestTFTPRRQ(filename, "octet", opts...)
	if _, err := conn.WriteToUDP(rrq, serverAddr); err != nil {
		t.Fatalf("client WriteToUDP RRQ: %v", err)
	}

	blksize := tftpDefaultBlksize
	oackOpts := make(map[string]string)
	var data bytes.Buffer
	buf := make([]byte, 4+tftpMaxBlksize)
	var expectedBlock uint16 = 1

	for {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, peer, err := conn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("client ReadFromUDP (%s): %v", filename, err)
		}
		if n < 4 {
			t.Fatalf("short TFTP packet: %d bytes", n)
		}

		op := binary.BigEndian.Uint16(buf[0:2])
		switch op {
		case tftpOpERROR:
			errCode := binary.BigEndian.Uint16(buf[2:4])
			return nil, oackOpts, errCode

		case tftpOpOACK:
			tokens := bytes.Split(buf[2:n], []byte{0})
			for i := 0; i+1 < len(tokens); i += 2 {
				k := strings.ToLower(string(tokens[i]))
				if k == "" {
					break
				}
				v := string(tokens[i+1])
				oackOpts[k] = v
				if k == "blksize" {
					if parsed, err := strconv.Atoi(v); err == nil {
						blksize = parsed
					}
				}
			}
			// Send ACK(0) to transfer TID.
			ack0 := []byte{0, byte(tftpOpACK), 0, 0}
			if _, err := conn.WriteToUDP(ack0, peer); err != nil {
				t.Fatalf("client send ACK(0): %v", err)
			}

		case tftpOpDATA:
			block := binary.BigEndian.Uint16(buf[2:4])
			if block != expectedBlock {
				t.Fatalf("received block %d, want %d", block, expectedBlock)
			}
			payload := buf[4:n]
			data.Write(payload)

			ack := []byte{0, byte(tftpOpACK), byte(block >> 8), byte(block & 0xff)}
			if _, err := conn.WriteToUDP(ack, peer); err != nil {
				t.Fatalf("client send ACK(%d): %v", block, err)
			}

			if len(payload) < blksize {
				return data.Bytes(), oackOpts, 0
			}
			expectedBlock++

		default:
			t.Fatalf("unexpected TFTP opcode %d", op)
		}
	}
}

func TestTFTPEndToEndTransfer(t *testing.T) {
	tmpDir := t.TempDir()
	assetsDir := filepath.Join(tmpDir, "bootassets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}

	// Secret file outside BootAssetsDir to verify path traversal protection.
	secretPath := filepath.Join(tmpDir, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("TOP_SECRET"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	// Multi-block file (3072 bytes = exact multiple of 1024 to test zero-length trailing block!).
	exactMultiple := bytes.Repeat([]byte("LAN-DEPLOY-PXE-BLOCK-DATA-012345"), 96) // 32 * 96 = 3072 bytes
	if err := os.MkdirAll(filepath.Join(assetsDir, "pxe"), 0o755); err != nil {
		t.Fatalf("mkdir pxe: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "pxe", "undionly.kpxe"), exactMultiple, 0o644); err != nil {
		t.Fatalf("write undionly.kpxe: %v", err)
	}

	// Standard non-multiple file (1500 bytes).
	nonMultiple := bytes.Repeat([]byte("A"), 1500)
	if err := os.WriteFile(filepath.Join(assetsDir, "pxe", "shimx64.efi"), nonMultiple, 0o644); err != nil {
		t.Fatalf("write shimx64.efi: %v", err)
	}

	svc := NewService(Config{
		Mode:          contract.DHCPModeProxy,
		ServerIP:      net.IPv4(127, 0, 0, 1).To4(),
		HTTPPort:      8080,
		BootAssetsDir: assetsDir,
		WinPEISOs: func() []string {
			return []string{"Win10PE_x64.iso"}
		},
	}, nil)

	tftpConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket tftp: %v", err)
	}
	serverAddr := tftpConn.LocalAddr().(*net.UDPAddr)

	ctx, cancel := context.WithCancel(context.Background())
	svc.wg.Add(1)
	go svc.serveTFTPConn(ctx, tftpConn)
	defer func() {
		cancel()
		_ = tftpConn.Close()
		svc.wg.Wait()
	}()

	// 1. OACK transfer with blksize=1024 and tsize=0 on exact-multiple file.
	got, oack, errCode := tftpClientFetch(t, serverAddr, "undionly.kpxe", [][2]string{
		{"blksize", "1024"},
		{"tsize", "0"},
	})
	if errCode != 0 {
		t.Fatalf("unexpected TFTP error code %d", errCode)
	}
	if oack["blksize"] != "1024" {
		t.Fatalf("OACK blksize = %q, want 1024", oack["blksize"])
	}
	if oack["tsize"] != strconv.Itoa(len(exactMultiple)) {
		t.Fatalf("OACK tsize = %q, want %d", oack["tsize"], len(exactMultiple))
	}
	if !bytes.Equal(got, exactMultiple) {
		t.Fatalf("downloaded bytes mismatch: got %d bytes, want %d", len(got), len(exactMultiple))
	}

	// 2. Classic RFC 1350 transfer (no options, 512-byte blocks).
	got2, _, errCode2 := tftpClientFetch(t, serverAddr, "/shimx64.efi", nil)
	if errCode2 != 0 || !bytes.Equal(got2, nonMultiple) {
		t.Fatalf("classic transfer failed: errCode=%d len=%d", errCode2, len(got2))
	}

	// 3. Dynamic virtual grub/grub.cfg.
	grubBytes, grubOACK, grubErr := tftpClientFetch(t, serverAddr, "grub/grub.cfg", [][2]string{{"tsize", "0"}})
	if grubErr != 0 {
		t.Fatalf("virtual grub/grub.cfg error code %d", grubErr)
	}
	wantGrub := GenerateGRUBConfig("127.0.0.1", 8080, []string{"Win10PE_x64.iso"})
	if string(grubBytes) != wantGrub {
		t.Fatalf("virtual grub.cfg mismatch:\ngot:\n%s\nwant:\n%s", string(grubBytes), wantGrub)
	}
	if grubOACK["tsize"] != strconv.Itoa(len(wantGrub)) {
		t.Fatalf("virtual grub.cfg tsize = %q, want %d", grubOACK["tsize"], len(wantGrub))
	}

	// 4. Dynamic virtual boot.ipxe.
	ipxeBytes, _, ipxeErr := tftpClientFetch(t, serverAddr, "boot.ipxe", nil)
	if ipxeErr != 0 {
		t.Fatalf("virtual boot.ipxe error code %d", ipxeErr)
	}
	wantIPXE := GenerateIPXEScript("127.0.0.1", 8080, []string{"Win10PE_x64.iso"})
	if string(ipxeBytes) != wantIPXE {
		t.Fatalf("virtual boot.ipxe mismatch")
	}

	// 5. Path traversal attempts must be denied.
	for _, malicious := range []string{"../secret.txt", "..\\secret.txt", "/../secret.txt", "sub/../../secret.txt"} {
		_, _, code := tftpClientFetch(t, serverAddr, malicious, nil)
		if code != tftpErrAccessViolation {
			t.Fatalf("expected AccessViolation (%d) for %q, got %d", tftpErrAccessViolation, malicious, code)
		}
	}

	// 6. Missing file returns File Not Found.
	_, _, nfCode := tftpClientFetch(t, serverAddr, "nonexistent.efi", nil)
	if nfCode != tftpErrFileNotFound {
		t.Fatalf("expected FileNotFound (%d), got %d", tftpErrFileNotFound, nfCode)
	}

	if svc.Stats().TFTPRequests < 9 {
		t.Fatalf("expected TFTPRequests >= 9, got %d", svc.Stats().TFTPRequests)
	}
}

func TestGenerateIPXEScript(t *testing.T) {
	script := GenerateIPXEScript("192.168.1.50", 8080, []string{"Win10PE.iso", "Hirens Boot.iso"})

	expectedSnippets := []string{
		"#!ipxe",
		"timeout",
		"Linux Deploy Agent",
		"http://192.168.1.50:8080/boot/assets/linux/vmlinuz server=http://192.168.1.50:8080 quiet",
		"initrd --name initramfs.cpio.zst http://192.168.1.50:8080/boot/assets/linux/initramfs.cpio.zst",
		"Win10PE.iso",
		"Hirens%20Boot.iso",
		"sanboot",
		"wimboot",
		"Boot Local Disk",
	}

	for _, s := range expectedSnippets {
		if !strings.Contains(script, s) {
			t.Errorf("GenerateIPXEScript missing expected snippet %q\nfull script:\n%s", s, script)
		}
	}
}

func TestGenerateGRUBConfig(t *testing.T) {
	cfg := GenerateGRUBConfig("192.168.1.50", 8080, []string{"Win10PE.iso"})

	expectedSnippets := []string{
		"if serial --unit=0 --speed=115200; then",
		"terminal_output --append serial",
		"insmod all_video",
		"insmod efi_gop",
		"set gfxmode=auto",
		"set gfxpayload=keep",
		"set timeout=5",
		"linux (http,192.168.1.50:8080)/boot/assets/linux/vmlinuz server=http://192.168.1.50:8080 quiet",
		"initrd (http,192.168.1.50:8080)/boot/assets/linux/initramfs.cpio.zst",
		"Win10PE.iso",
		"chainloader (http,192.168.1.50:8080)/boot/winpe-uefi/Win10PE.iso/ipxe.efi",
		"Boot Local Disk",
	}

	for _, s := range expectedSnippets {
		if !strings.Contains(cfg, s) {
			t.Errorf("GenerateGRUBConfig missing expected snippet %q\nfull config:\n%s", s, cfg)
		}
	}
	if strings.Contains(cfg, "loopback ") {
		t.Errorf("GenerateGRUBConfig must not use loopback for WinPE ISOs\nfull config:\n%s", cfg)
	}
}

func TestServiceLifecycle(t *testing.T) {
	svc := NewService(Config{
		Mode:          contract.DHCPModeProxy,
		ServerIP:      net.IPv4(127, 0, 0, 1).To4(),
		HTTPPort:      8080,
		BootAssetsDir: t.TempDir(),
	}, nil)
	// Use ephemeral loopback ports so tests require zero root privileges.
	svc.bindHost = "127.0.0.1"
	svc.dhcpPort = 0
	svc.proxyPort = 0
	svc.tftpPort = 0

	if svc.IsRunning() {
		t.Fatalf("expected IsRunning() == false before Start")
	}

	ctx := context.Background()
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if !svc.IsRunning() {
		t.Fatalf("expected IsRunning() == true after Start")
	}

	// Second Start should error cleanly.
	if err := svc.Start(ctx); err == nil {
		t.Fatalf("expected error on duplicate Start")
	}

	if err := svc.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if svc.IsRunning() {
		t.Fatalf("expected IsRunning() == false after Stop")
	}

	// Idempotent Stop.
	if err := svc.Stop(); err != nil {
		t.Fatalf("second Stop failed: %v", err)
	}
}

func TestLeasePoolExpiryAndReclaimWithFakeClock(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	pool, err := newLeasePoolWithClock(
		net.IPv4(192, 168, 50, 100),
		net.IPv4(192, 168, 50, 100), // single-IP pool to prove reclamation
		net.IPv4(192, 168, 50, 1),
		10*time.Minute,
		clock,
	)
	if err != nil {
		t.Fatalf("newLeasePoolWithClock: %v", err)
	}

	// 1. Pending offer blocks other MACs until pendingOfferTTL elapses
	ip1, ok := pool.offer("aa:00:00:00:00:01", nil)
	if !ok || !ip1.Equal(net.IPv4(192, 168, 50, 100)) {
		t.Fatalf("offer mac1 failed: %v, %v", ip1, ok)
	}
	if _, ok := pool.offer("aa:00:00:00:00:02", nil); ok {
		t.Fatalf("expected pool exhaustion while offer is pending")
	}

	// Advance clock to exact pendingOfferTTL boundary -> expired and reclaimed
	now = now.Add(pendingOfferTTL)
	ip2, ok := pool.offer("aa:00:00:00:00:02", nil)
	if !ok || !ip2.Equal(net.IPv4(192, 168, 50, 100)) {
		t.Fatalf("expected mac2 to reclaim expired offer, got %v, %v", ip2, ok)
	}

	// 2. Commit lease for mac2 and verify activeCount + exact leaseDuration expiration
	committed, ok := pool.commit("aa:00:00:00:00:02", ip2)
	if !ok || !committed.Equal(ip2) {
		t.Fatalf("commit mac2 failed: %v, %v", committed, ok)
	}
	if pool.activeCount() != 1 {
		t.Fatalf("activeCount = %d, want 1", pool.activeCount())
	}

	now = now.Add(9*time.Minute + 59*time.Second)
	if pool.activeCount() != 1 {
		t.Fatalf("lease expired prematurely at 9m59s")
	}

	now = now.Add(1 * time.Second)
	if pool.activeCount() != 0 {
		t.Fatalf("expected activeCount=0 at exact leaseDuration boundary, got %d", pool.activeCount())
	}
	ip3, ok := pool.offer("aa:00:00:00:00:03", nil)
	if !ok || !ip3.Equal(net.IPv4(192, 168, 50, 100)) {
		t.Fatalf("expected mac3 to reclaim expired committed lease, got %v, %v", ip3, ok)
	}
}

func TestStandaloneDHCPInformReply(t *testing.T) {
	srvIP := net.IPv4(192, 168, 50, 1).To4()
	pool, err := newLeasePool(net.IPv4(192, 168, 50, 100), net.IPv4(192, 168, 50, 110), srvIP)
	if err != nil {
		t.Fatalf("newLeasePool: %v", err)
	}
	eng := newDHCPEngine(Config{
		Mode:       contract.DHCPModeStandalone,
		ServerIP:   srvIP,
		HTTPPort:   8080,
		SubnetMask: net.IPv4(255, 255, 255, 0),
		Gateway:    srvIP,
		DNS:        net.IPv4(1, 1, 1, 1),
	}, pool, nil)

	clientIP := net.IPv4(192, 168, 50, 42).To4()
	hw, _ := net.ParseMAC("aa:bb:cc:dd:ee:99")
	pkt := &dhcpPacket{
		Op:     bootpOpRequest,
		HType:  bootpHTypeEth,
		HLen:   bootpHLenEth,
		XID:    0xAABBCCDD,
		CIAddr: clientIP,
		YIAddr: net.IPv4zero.To4(),
		SIAddr: net.IPv4zero.To4(),
		GIAddr: net.IPv4zero.To4(),
		CHAddr: hw,
	}
	raw := marshalDHCPPacket(pkt, []dhcpOption{
		{Code: optMessageType, Value: []byte{dhcpInform}},
	})
	req, err := parseDHCPPacket(raw)
	if err != nil {
		t.Fatalf("parseDHCPPacket: %v", err)
	}

	replyRaw := eng.handlePacket(req, false)
	if len(replyRaw) == 0 {
		t.Fatalf("expected DHCPACK for DHCPINFORM")
	}
	ack, err := parseDHCPPacket(replyRaw)
	if err != nil {
		t.Fatalf("parseDHCPPacket reply: %v", err)
	}
	if ack.messageType() != dhcpAck {
		t.Fatalf("reply type = %d, want DHCPACK", ack.messageType())
	}
	if !ack.YIAddr.Equal(net.IPv4zero) {
		t.Fatalf("DHCPINFORM ACK must leave YIAddr=0.0.0.0, got %s", ack.YIAddr)
	}
	if !ack.CIAddr.Equal(clientIP) {
		t.Fatalf("DHCPINFORM ACK must preserve CIAddr=%s, got %s", clientIP, ack.CIAddr)
	}
	if _, hasLease := ack.Options[optLeaseTime]; hasLease {
		t.Fatalf("DHCPINFORM ACK must not include Option 51 (lease time)")
	}
	if pool.activeCount() != 0 {
		t.Fatalf("DHCPINFORM must not allocate a lease, got activeCount=%d", pool.activeCount())
	}
}

func TestTFTPSymlinkEscapeAndWRQRejection(t *testing.T) {
	tmpDir := t.TempDir()
	assetsDir := filepath.Join(tmpDir, "bootassets")
	subDir := filepath.Join(assetsDir, "subdir")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	outsideFile := filepath.Join(tmpDir, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("SECRET"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	escapeLink := filepath.Join(assetsDir, "escape.efi")
	if err := os.Symlink(outsideFile, escapeLink); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	danglingLink := filepath.Join(assetsDir, "dangling.efi")
	_ = os.Symlink(filepath.Join(assetsDir, "missing-target"), danglingLink)

	svc := NewService(Config{
		Mode:          contract.DHCPModeProxy,
		ServerIP:      net.IPv4(127, 0, 0, 1).To4(),
		HTTPPort:      8080,
		BootAssetsDir: assetsDir,
	}, nil)

	tftpConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	serverAddr := tftpConn.LocalAddr().(*net.UDPAddr)
	ctx, cancel := context.WithCancel(context.Background())
	svc.wg.Add(1)
	go svc.serveTFTPConn(ctx, tftpConn)
	defer func() {
		cancel()
		_ = tftpConn.Close()
		svc.wg.Wait()
	}()

	// 1. Symlink escaping BootAssetsDir -> AccessViolation
	if _, _, code := tftpClientFetch(t, serverAddr, "escape.efi", nil); code != tftpErrAccessViolation {
		t.Fatalf("symlink escape code = %d, want AccessViolation (%d)", code, tftpErrAccessViolation)
	}
	// 2. Dangling symlink -> FileNotFound
	if _, _, code := tftpClientFetch(t, serverAddr, "dangling.efi", nil); code != tftpErrFileNotFound {
		t.Fatalf("dangling symlink code = %d, want FileNotFound (%d)", code, tftpErrFileNotFound)
	}
	// 3. Directory request -> AccessViolation
	if _, _, code := tftpClientFetch(t, serverAddr, "subdir", nil); code != tftpErrAccessViolation {
		t.Fatalf("directory code = %d, want AccessViolation (%d)", code, tftpErrAccessViolation)
	}
	// 4. WRQ (write request) -> AccessViolation
	clientConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("client ListenUDP: %v", err)
	}
	defer clientConn.Close()
	var wrq bytes.Buffer
	wrq.Write([]byte{0, byte(tftpOpWRQ)})
	wrq.WriteString("evil.efi")
	wrq.WriteByte(0)
	wrq.WriteString("octet")
	wrq.WriteByte(0)
	if _, err := clientConn.WriteToUDP(wrq.Bytes(), serverAddr); err != nil {
		t.Fatalf("send WRQ: %v", err)
	}
	_ = clientConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	resp := make([]byte, 512)
	n, _, err := clientConn.ReadFromUDP(resp)
	if err != nil {
		t.Fatalf("read WRQ error response: %v", err)
	}
	if n < 4 || binary.BigEndian.Uint16(resp[0:2]) != tftpOpERROR || binary.BigEndian.Uint16(resp[2:4]) != tftpErrAccessViolation {
		t.Fatalf("expected TFTP ERROR AccessViolation for WRQ, got %x", resp[:n])
	}
}

func TestServiceContextCancelClearsIsRunning(t *testing.T) {
	allocPort := func() int {
		c, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("alloc udp port: %v", err)
		}
		port := c.LocalAddr().(*net.UDPAddr).Port
		_ = c.Close()
		return port
	}

	svc := NewService(Config{
		Mode:          contract.DHCPModeStandalone,
		ServerIP:      net.IPv4(127, 0, 0, 1).To4(),
		SubnetMask:    net.IPv4(255, 255, 255, 0).To4(),
		PoolStart:     net.IPv4(127, 0, 0, 50).To4(),
		PoolEnd:       net.IPv4(127, 0, 0, 60).To4(),
		HTTPPort:      8080,
		BootAssetsDir: t.TempDir(),
	}, nil)
	svc.bindHost = "127.0.0.1"
	svc.dhcpPort = allocPort()
	svc.tftpPort = allocPort()

	ctx, cancel := context.WithCancel(context.Background())
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("svc.Start: %v", err)
	}
	if !svc.IsRunning() {
		t.Fatalf("expected IsRunning() == true after Start")
	}

	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !svc.IsRunning() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected IsRunning() == false after parent context cancellation")
}

func TestStandaloneDHCPUEFIPXEAndHTTPClient(t *testing.T) {
	srvIP := net.IPv4(192, 168, 55, 1).To4()
	poolStart := net.IPv4(192, 168, 55, 50).To4()
	poolEnd := net.IPv4(192, 168, 55, 60).To4()

	svc := NewService(Config{
		Mode:       contract.DHCPModeStandalone,
		ServerIP:   srvIP,
		HTTPPort:   8080,
		PoolStart:  poolStart,
		PoolEnd:    poolEnd,
		SubnetMask: net.IPv4(255, 255, 255, 0).To4(),
		Gateway:    srvIP,
		DNS:        srvIP,
	}, nil)
	pool, err := newLeasePool(poolStart, poolEnd, srvIP)
	if err != nil {
		t.Fatalf("newLeasePool: %v", err)
	}
	svc.pool = pool
	svc.engine = newDHCPEngine(svc.cfg, pool, nil)

	// 1. Standalone DHCP for UEFI-x64 (arch=7, PXEClient): must OMIT Option 60 so EDK2
	// treats it as PxeOfferTypeDhcpOnly instead of BINL (PXE-E16), while setting siaddr/file/Opt66/Opt67.
	uefiDisc := makeTestDHCPRequest("52:54:00:12:34:57", dhcpDiscover,
		dhcpOption{Code: optVendorClass, Value: []byte("PXEClient:Arch:00007:UNDI:003016")},
		dhcpOption{Code: optClientArch, Value: []byte{0x00, 0x07}},
	)
	uefiOffer, err := parseDHCPPacket(svc.engine.handleStandaloneDHCP(uefiDisc))
	if err != nil {
		t.Fatalf("parse uefiOffer: %v", err)
	}
	if _, hasOpt60 := uefiOffer.Options[optVendorClass]; hasOpt60 {
		t.Fatalf("standalone UEFI PXE OFFER must omit Option 60, got %q", string(uefiOffer.Options[optVendorClass]))
	}
	if !uefiOffer.SIAddr.Equal(srvIP) {
		t.Fatalf("uefiOffer siaddr = %s, want %s", uefiOffer.SIAddr, srvIP)
	}
	if uefiOffer.File != "shimx64.efi" || string(uefiOffer.Options[optBootfileName]) != "shimx64.efi" {
		t.Fatalf("uefiOffer bootfile = %q / opt67=%q, want shimx64.efi", uefiOffer.File, string(uefiOffer.Options[optBootfileName]))
	}
	if string(uefiOffer.Options[optTFTPServerName]) != srvIP.String() {
		t.Fatalf("uefiOffer opt66 = %q, want %q", string(uefiOffer.Options[optTFTPServerName]), srvIP.String())
	}

	uefiReq := makeTestDHCPRequest("52:54:00:12:34:57", dhcpRequest,
		dhcpOption{Code: optRequestedIP, Value: uefiOffer.YIAddr.To4()},
		dhcpOption{Code: optServerID, Value: srvIP},
		dhcpOption{Code: optVendorClass, Value: []byte("PXEClient:Arch:00007:UNDI:003016")},
		dhcpOption{Code: optClientArch, Value: []byte{0x00, 0x07}},
	)
	uefiAck, err := parseDHCPPacket(svc.engine.handleStandaloneDHCP(uefiReq))
	if err != nil {
		t.Fatalf("parse uefiAck: %v", err)
	}
	if _, hasOpt60 := uefiAck.Options[optVendorClass]; hasOpt60 {
		t.Fatalf("standalone UEFI PXE ACK must omit Option 60, got %q", string(uefiAck.Options[optVendorClass]))
	}
	if uefiAck.File != "shimx64.efi" || string(uefiAck.Options[optBootfileName]) != "shimx64.efi" {
		t.Fatalf("uefiAck bootfile = %q / opt67=%q, want shimx64.efi", uefiAck.File, string(uefiAck.Options[optBootfileName]))
	}

	// 2. Standalone DHCP for UEFI-HTTP-x64 (arch=16, HTTPClient): MUST include Option 60 = "HTTPClient".
	httpDisc := makeTestDHCPRequest("52:54:00:12:34:58", dhcpDiscover,
		dhcpOption{Code: optVendorClass, Value: []byte("HTTPClient:Arch:00016:UNDI:003001")},
		dhcpOption{Code: optClientArch, Value: []byte{0x00, 0x10}},
	)
	httpOffer, err := parseDHCPPacket(svc.engine.handleStandaloneDHCP(httpDisc))
	if err != nil {
		t.Fatalf("parse httpOffer: %v", err)
	}
	if got := string(httpOffer.Options[optVendorClass]); got != "HTTPClient" {
		t.Fatalf("standalone UEFI HTTP OFFER Option 60 = %q, want HTTPClient", got)
	}
	wantURL := "http://192.168.55.1:8080/boot/assets/pxe/shimx64.efi"
	if httpOffer.File != wantURL || string(httpOffer.Options[optBootfileName]) != wantURL {
		t.Fatalf("httpOffer bootfile = %q / opt67=%q, want %q", httpOffer.File, string(httpOffer.Options[optBootfileName]), wantURL)
	}

	// 3. ProxyDHCP (buildProxyReply) still includes Option 60 "PXEClient" and Option 43 (USE_BOOTFILE).
	proxyEngine := newDHCPEngine(Config{
		Mode:     contract.DHCPModeProxy,
		ServerIP: srvIP,
		HTTPPort: 8080,
	}, nil, nil)
	proxyOffer, err := parseDHCPPacket(proxyEngine.handleProxyDHCP67(uefiDisc))
	if err != nil {
		t.Fatalf("parse proxyOffer: %v", err)
	}
	if got := string(proxyOffer.Options[optVendorClass]); got != "PXEClient" {
		t.Fatalf("proxyOffer Option 60 = %q, want PXEClient", got)
	}
	if _, hasOpt43 := proxyOffer.Options[optVendorSpecific]; hasOpt43 {
		t.Fatalf("UEFI proxyOffer must omit Option 43 (got %x) to avoid AMI/ASUS UEFI PXE-E21", proxyOffer.Options[optVendorSpecific])
	}
	biosDisc := makeTestDHCPRequest("52:54:00:11:22:35", dhcpDiscover,
		dhcpOption{Code: optVendorClass, Value: []byte("PXEClient:Arch:00000:UNDI:002001")},
		dhcpOption{Code: optClientArch, Value: []byte{0x00, 0x00}},
	)
	biosProxyOffer, err := parseDHCPPacket(proxyEngine.handleProxyDHCP67(biosDisc))
	if err != nil {
		t.Fatalf("parse biosProxyOffer: %v", err)
	}
	if !bytes.Equal(biosProxyOffer.Options[optVendorSpecific], buildPXEVendorOptions()) {
		t.Fatalf("BIOS proxyOffer Option 43 = %x, want %x", biosProxyOffer.Options[optVendorSpecific], buildPXEVendorOptions())
	}
}

func TestTFTPSuppressesOptionalBootProbeLogs(t *testing.T) {
	assetsDir := t.TempDir()

	var logMu sync.Mutex
	var logs []string
	captureLog := func(msg string) {
		logMu.Lock()
		defer logMu.Unlock()
		logs = append(logs, msg)
	}

	svc := NewService(Config{
		Mode:          contract.DHCPModeProxy,
		ServerIP:      net.IPv4(127, 0, 0, 1).To4(),
		HTTPPort:      8080,
		BootAssetsDir: assetsDir,
	}, captureLog)

	tftpConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket tftp: %v", err)
	}
	serverAddr := tftpConn.LocalAddr().(*net.UDPAddr)

	ctx, cancel := context.WithCancel(context.Background())
	svc.wg.Add(1)
	go svc.serveTFTPConn(ctx, tftpConn)
	defer func() {
		cancel()
		_ = tftpConn.Close()
		svc.wg.Wait()
	}()

	// All 5 standard UEFI shim/GRUB optional probes (including slash/backslash/case variants)
	// must still receive RFC 1350 Error 1 (File Not Found) while suppressing noisy console logs.
	probes := []string{
		"revocations.efi",
		"/revocations.efi",
		"/grub/x86_64-efi/command.lst",
		"/grub/x86_64-efi/fs.lst",
		"/grub/x86_64-efi/crypto.lst",
		"/grub/x86_64-efi/terminal.lst",
		`\GRUB\x86_64-efi\command.lst`,
	}
	for _, name := range probes {
		_, _, code := tftpClientFetch(t, serverAddr, name, nil)
		if code != tftpErrFileNotFound {
			t.Fatalf("probe %q returned error code %d, want FileNotFound (%d)", name, code, tftpErrFileNotFound)
		}
	}

	logMu.Lock()
	if len(logs) != 0 {
		got := append([]string(nil), logs...)
		logMu.Unlock()
		t.Fatalf("expected zero console logs for optional boot probes, got %v", got)
	}
	logMu.Unlock()

	// Real missing boot files MUST still log rejected.
	_, _, codeMissing := tftpClientFetch(t, serverAddr, "grubx64.efi", nil)
	if codeMissing != tftpErrFileNotFound {
		t.Fatalf("grubx64.efi returned error code %d, want FileNotFound (%d)", codeMissing, tftpErrFileNotFound)
	}

	// Traversal attempts targeting a probe filename MUST return AccessViolation AND still log rejected.
	_, _, codeTraversal := tftpClientFetch(t, serverAddr, "../revocations.efi", nil)
	if codeTraversal != tftpErrAccessViolation {
		t.Fatalf("../revocations.efi returned error code %d, want AccessViolation (%d)", codeTraversal, tftpErrAccessViolation)
	}

	// Wait for in-flight TFTP handler goroutines to finish logging before inspecting logs.
	cancel()
	_ = tftpConn.Close()
	svc.wg.Wait()

	logMu.Lock()
	defer logMu.Unlock()
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, `"grubx64.efi"`) || !strings.Contains(joined, "rejected (1: file not found)") {
		t.Fatalf("expected missing grubx64.efi rejection to be logged, got: %v", logs)
	}
	if !strings.Contains(joined, `"../revocations.efi"`) || !strings.Contains(joined, "rejected (2:") {
		t.Fatalf("expected traversal rejection to be logged, got: %v", logs)
	}
}

func TestFindInterfaceByIPv4(t *testing.T) {
	if got := findInterfaceByIPv4(nil); got != nil {
		t.Fatalf("expected nil for nil IP, got %+v", got)
	}
	if got := findInterfaceByIPv4(net.IPv4(192, 0, 2, 254)); got != nil {
		t.Fatalf("expected nil for unassigned TEST-NET-1 IP, got %+v", got)
	}

	lo := findInterfaceByIPv4(net.IPv4(127, 0, 0, 1))
	if lo == nil {
		t.Fatal("expected loopback interface for 127.0.0.1, got nil")
	}
	if lo.Index <= 0 || lo.Name == "" {
		t.Fatalf("invalid loopback interface metadata: %+v", lo)
	}
}

func TestEncodeInterfaceIndexBE(t *testing.T) {
	v := encodeInterfaceIndexBE(25)
	raw := (*[4]byte)(unsafe.Pointer(&v))[:]
	want := []byte{0, 0, 0, 25}
	if !bytes.Equal(raw, want) {
		t.Fatalf("encodeInterfaceIndexBE(25) memory bytes = %v, want %v", raw, want)
	}
}

func TestListenDHCPPacketConn(t *testing.T) {
	lo := findInterfaceByIPv4(net.IPv4(127, 0, 0, 1))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srvConn, err := listenDHCPPacketConn(ctx, "127.0.0.1:0", lo, nil)
	if err != nil {
		t.Fatalf("listenDHCPPacketConn failed: %v", err)
	}
	defer srvConn.Close()

	cliConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("client ListenPacket failed: %v", err)
	}
	defer cliConn.Close()

	payload := []byte("dhcp-probe")
	if _, err := cliConn.WriteTo(payload, srvConn.LocalAddr()); err != nil {
		t.Fatalf("WriteTo failed: %v", err)
	}

	buf := make([]byte, 64)
	_ = srvConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := srvConn.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ReadFrom failed: %v", err)
	}
	if string(buf[:n]) != string(payload) {
		t.Fatalf("received %q, want %q", string(buf[:n]), string(payload))
	}
}

func TestDHCPWireOption66And67FollowedByNULPad(t *testing.T) {
	srvIP := net.IPv4(192, 168, 20, 121).To4()
	mac := net.HardwareAddr{0x08, 0xbf, 0xb8, 0x86, 0xc4, 0x71}
	guid := append([]byte{0x00}, make([]byte, 16)...)
	for i := 1; i < len(guid); i++ {
		guid[i] = byte(i)
	}

	req := &dhcpPacket{
		Op:     bootpOpRequest,
		HType:  1,
		HLen:   6,
		XID:    0xdeadbeef,
		CHAddr: mac,
		Options: map[byte][]byte{
			optMessageType: {dhcpRequest},
			optVendorClass: []byte("PXEClient:Arch:00007:UNDI:003016"),
			optClientArch:  {0x00, 0x07},
			optClientGUID:  guid,
		},
	}

	readCStringAtOpt := func(wire []byte, targetCode byte) string {
		t.Helper()
		off := dhcpMinPacketLen
		for off < len(wire) {
			code := wire[off]
			off++
			if code == optPad {
				continue
			}
			if code == optEnd {
				break
			}
			optLen := int(wire[off])
			off++
			if code == targetCode {
				// Simulate buggy UEFI firmware reading Option 66/67 as a C-string directly
				// from the wire buffer without bounding by optLen.
				nul := bytes.IndexByte(wire[off:], 0)
				if nul < 0 {
					t.Fatalf("option %d has no NUL terminator in wire packet", targetCode)
				}
				return string(wire[off : off+nul])
			}
			off += optLen
		}
		t.Fatalf("option %d not found in wire packet", targetCode)
		return ""
	}

	t.Run("ProxyDHCP ACK", func(t *testing.T) {
		eng := newDHCPEngine(Config{
			Mode:     contract.DHCPModeProxy,
			ServerIP: srvIP,
			HTTPPort: 8080,
		}, nil, nil)
		wire := eng.handleProxyPort4011(req)
		if len(wire) == 0 {
			t.Fatal("expected non-empty ProxyDHCP ACK")
		}
		if got := readCStringAtOpt(wire, optTFTPServerName); got != "192.168.20.121" {
			t.Fatalf("wire C-string Option 66 = %q, want %q", got, "192.168.20.121")
		}
		if got := readCStringAtOpt(wire, optBootfileName); got != "shimx64.efi" {
			t.Fatalf("wire C-string Option 67 = %q, want %q", got, "shimx64.efi")
		}
		parsed, err := parseDHCPPacket(wire)
		if err != nil {
			t.Fatalf("parseDHCPPacket failed: %v", err)
		}
		if string(parsed.Options[optBootfileName]) != "shimx64.efi" {
			t.Fatalf("parsed Option 67 = %q, want shimx64.efi", string(parsed.Options[optBootfileName]))
		}
		if !bytes.Equal(parsed.Options[optClientGUID], guid) {
			t.Fatalf("parsed Option 97 mismatch")
		}
	})

	t.Run("Standalone DHCP OFFER", func(t *testing.T) {
		pool, err := newLeasePool(net.IPv4(192, 168, 20, 50), net.IPv4(192, 168, 20, 200), srvIP)
		if err != nil {
			t.Fatalf("newLeasePool: %v", err)
		}
		eng := newDHCPEngine(Config{
			Mode:     contract.DHCPModeStandalone,
			ServerIP: srvIP,
			HTTPPort: 8080,
		}, pool, nil)
		disc := *req
		disc.Options = map[byte][]byte{
			optMessageType: {dhcpDiscover},
			optVendorClass: []byte("PXEClient:Arch:00007:UNDI:003016"),
			optClientArch:  {0x00, 0x07},
			optClientGUID:  guid,
		}
		wire := eng.handleStandaloneDHCP(&disc)
		if len(wire) == 0 {
			t.Fatal("expected non-empty Standalone OFFER")
		}
		if got := readCStringAtOpt(wire, optBootfileName); got != "shimx64.efi" {
			t.Fatalf("wire C-string Option 67 = %q, want %q", got, "shimx64.efi")
		}
		parsed, err := parseDHCPPacket(wire)
		if err != nil {
			t.Fatalf("parseDHCPPacket failed: %v", err)
		}
		if string(parsed.Options[optBootfileName]) != "shimx64.efi" {
			t.Fatalf("parsed Option 67 = %q, want shimx64.efi", string(parsed.Options[optBootfileName]))
		}
		if !bytes.Equal(parsed.Options[optClientGUID], guid) {
			t.Fatalf("parsed Option 97 mismatch")
		}
	})
}

func TestTFTPCaseInsensitiveAssetLookupAndTraversalGuard(t *testing.T) {
	assetsDir := t.TempDir()
	wantPayload := []byte("UEFI-SHIM-BINARY")
	if err := os.MkdirAll(filepath.Join(assetsDir, "pxe"), 0o755); err != nil {
		t.Fatalf("mkdir pxe: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "pxe", "shimx64.efi"), wantPayload, 0o644); err != nil {
		t.Fatalf("write shimx64.efi: %v", err)
	}
	subDir := filepath.Join(assetsDir, "efi", "boot")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir efi/boot: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "grubx64.efi"), []byte("GRUB"), 0o644); err != nil {
		t.Fatalf("write grubx64.efi: %v", err)
	}

	svc := &Service{
		cfg: Config{
			ServerIP:      net.IPv4(127, 0, 0, 1).To4(),
			HTTPPort:      8080,
			BootAssetsDir: assetsDir,
		},
	}

	// Uppercase filename on case-sensitive Linux filesystem must resolve cleanly.
	rc, size, errCode, errMsg := svc.openTFTPTarget("SHIMX64.EFI")
	if errCode != 0 || rc == nil {
		t.Fatalf("openTFTPTarget(SHIMX64.EFI) failed: code=%d msg=%q", errCode, errMsg)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if int(size) != len(wantPayload) || !bytes.Equal(got, wantPayload) {
		t.Fatalf("SHIMX64.EFI payload mismatch: got %q size=%d", string(got), size)
	}

	// Mixed-case nested path with backslashes must also resolve cleanly.
	rc2, _, errCode2, errMsg2 := svc.openTFTPTarget(`\EFI\BOOT\GRUBX64.EFI`)
	if errCode2 != 0 || rc2 == nil {
		t.Fatalf("openTFTPTarget(EFI/BOOT/GRUBX64.EFI) failed: code=%d msg=%q", errCode2, errMsg2)
	}
	_ = rc2.Close()

	// Traversal must still be rejected.
	if _, _, code, _ := svc.openTFTPTarget("../SHIMX64.EFI"); code != tftpErrAccessViolation {
		t.Fatalf("expected access violation for traversal, got %d", code)
	}
}

func TestProxyDHCP67RequestAddressedToServerIPOnly(t *testing.T) {
	srvIP := net.IPv4(192, 168, 20, 121).To4()
	routerIP := net.IPv4(192, 168, 20, 1).To4()
	mac := net.HardwareAddr{0xaa, 0xbb, 0xcc, 0x11, 0x22, 0x33}
	eng := newDHCPEngine(Config{
		Mode:     contract.DHCPModeProxy,
		ServerIP: srvIP,
		HTTPPort: 8080,
	}, nil, nil)

	// DHCPREQUEST targeting router DHCP server -> MUST be ignored (nil).
	toRouter := &dhcpPacket{
		Op:     bootpOpRequest,
		HType:  1,
		HLen:   6,
		XID:    0x11223344,
		CHAddr: mac,
		Options: map[byte][]byte{
			optMessageType: {dhcpRequest},
			optServerID:    routerIP,
			optVendorClass: []byte("PXEClient:Arch:00000:UNDI:002001"),
			optClientArch:  {0x00, 0x00},
		},
	}
	if reply := eng.handlePacket(toRouter, false); reply != nil {
		t.Fatalf("expected nil reply for ProxyDHCP:67 REQUEST targeting router, got %d bytes", len(reply))
	}

	// DHCPREQUEST without Option 54 -> MUST be ignored (nil).
	noSID := &dhcpPacket{
		Op:     bootpOpRequest,
		HType:  1,
		HLen:   6,
		XID:    0x11223345,
		CHAddr: mac,
		Options: map[byte][]byte{
			optMessageType: {dhcpRequest},
			optVendorClass: []byte("PXEClient:Arch:00000:UNDI:002001"),
			optClientArch:  {0x00, 0x00},
		},
	}
	if reply := eng.handlePacket(noSID, false); reply != nil {
		t.Fatalf("expected nil reply for ProxyDHCP:67 REQUEST without ServerID, got %d bytes", len(reply))
	}

	// DHCPREQUEST explicitly targeting our ProxyDHCP ServerIP -> MUST return ProxyDHCP ACK (yiaddr=0.0.0.0).
	toUs := &dhcpPacket{
		Op:     bootpOpRequest,
		HType:  1,
		HLen:   6,
		XID:    0x11223346,
		CHAddr: mac,
		Options: map[byte][]byte{
			optMessageType: {dhcpRequest},
			optServerID:    srvIP,
			optVendorClass: []byte("PXEClient:Arch:00007:UNDI:003016"),
			optClientArch:  {0x00, 0x07},
		},
	}
	reply := eng.handlePacket(toUs, false)
	if len(reply) == 0 {
		t.Fatal("expected ProxyDHCP ACK for port-67 REQUEST targeting our ServerIP")
	}
	ack, err := parseDHCPPacket(reply)
	if err != nil {
		t.Fatalf("parseDHCPPacket: %v", err)
	}
	if ack.messageType() != dhcpAck {
		t.Fatalf("messageType = %d, want DHCPACK (%d)", ack.messageType(), dhcpAck)
	}
	if !ack.YIAddr.Equal(net.IPv4zero.To4()) {
		t.Fatalf("ProxyDHCP ACK YIAddr = %v, want 0.0.0.0", ack.YIAddr)
	}
	if ack.File != "shimx64.efi" {
		t.Fatalf("ProxyDHCP ACK File = %q, want shimx64.efi", ack.File)
	}
}
