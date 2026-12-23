package mcast

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// SenderConfig configures a native Go reliable multicast wave sender.
type SenderConfig struct {
	SessionID                 string
	GroupAddr                 string // defaults to GroupAddrForPort(PortBase)
	ServerIP                  string // optional local bind IPv4 for selecting outbound LAN NIC
	InterfaceName             string // optional NIC name (logging/fallback)
	PortBase                  int    // even UDP port base: data=PortBase, control=PortBase+1 (default 9000)
	MinReceivers              int    // minimum receivers before starting after MinWait (default 1)
	MinWait                   time.Duration
	MaxWait                   time.Duration
	MaxBitrate                string // optional user bitrate cap e.g. "80m", "800m"
	InitialBitrateBytesPerSec int64  // optional auto-computed ceiling when MaxBitrate is empty
	MinBitrateBytesPerSec     int64  // optional AIMD floor in bytes/sec
	AdaptiveBitrate           bool   // enable BBR-style dynamic bitrate control
	FECParity                 int    // interleaved XOR parity packets per block (0=auto: DefaultFECParity if AdaptiveBitrate else off; <0=disable)
	ChunkSize                 int
	BlockChunks               int
	AckTimeout                time.Duration
	MaxBlockRetries           int
	MaxSilentRounds           int
	OnProgress                func(SenderStats)
	Logf                      func(string, ...interface{})

	// DataHook is an optional test hook invoked before each outbound data/control multicast packet.
	// Returning false drops that datagram (used for deterministic packet-loss unit tests).
	DataHook func(pkt Packet, raw []byte) bool
}

// SenderStats reports live multicast wave transmission metrics.
type SenderStats struct {
	SessionID          string
	BytesSent          int64
	TotalBytes         int64
	BlocksSent         uint32
	TotalChunksSent    int64
	Retransmissions    int64
	RetransmitRatePct  float64
	ActiveReceivers    int
	EvictedReceivers   int
	SpeedMBps          float64
	TargetBitrateMbps  float64
	CeilingBitrateMbps float64
	AdaptiveEnabled    bool
	TopNackPeerID      string
	TopNackCount       int64
}

type kickRequest struct {
	peerID string
	reason string
}

// Sender streams an image over reliable UDP multicast to one or more receivers.
type Sender struct {
	cfg       SenderConfig
	startNow  chan struct{}
	startOnce sync.Once
	kickCh    chan kickRequest
}

// NewSender validates cfg and constructs a Sender.
func NewSender(cfg SenderConfig) (*Sender, error) {
	cfg.SessionID = strings.TrimSpace(cfg.SessionID)
	if cfg.SessionID == "" {
		return nil, errors.New("multicast session ID is required")
	}
	if cfg.PortBase == 0 {
		cfg.PortBase = DefaultPortBase
	}
	if err := ValidatePortBase(cfg.PortBase); err != nil {
		return nil, err
	}
	if _, err := ParseBitrate(cfg.MaxBitrate); err != nil {
		return nil, err
	}
	cfg.GroupAddr = strings.TrimSpace(cfg.GroupAddr)
	if cfg.GroupAddr == "" {
		cfg.GroupAddr = GroupAddrForPort(cfg.PortBase)
	}
	if net.ParseIP(cfg.GroupAddr).To4() == nil {
		return nil, fmt.Errorf("địa chỉ nhóm Multicast IPv4 không hợp lệ: %q", cfg.GroupAddr)
	}
	if cfg.MinReceivers < 1 {
		cfg.MinReceivers = 1
	}
	if cfg.MinWait <= 0 {
		cfg.MinWait = 2 * time.Second
	}
	if cfg.MaxWait <= 0 {
		cfg.MaxWait = 30 * time.Second
	}
	if cfg.MaxWait < cfg.MinWait {
		cfg.MaxWait = cfg.MinWait
	}
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = DefaultChunkSize
	}
	if cfg.ChunkSize > MaxChunkSize {
		cfg.ChunkSize = MaxChunkSize
	}
	if cfg.BlockChunks <= 0 {
		cfg.BlockChunks = DefaultBlockChunks
	}
	if cfg.BlockChunks > MaxBlockChunks {
		cfg.BlockChunks = MaxBlockChunks
	}
	if cfg.AckTimeout <= 0 {
		cfg.AckTimeout = 250 * time.Millisecond
	}
	if cfg.MaxBlockRetries <= 0 {
		cfg.MaxBlockRetries = 60
	}
	if cfg.MaxSilentRounds <= 0 {
		cfg.MaxSilentRounds = 40
	}
	if cfg.FECParity < 0 {
		cfg.FECParity = 0
	} else if cfg.FECParity == 0 && cfg.AdaptiveBitrate {
		cfg.FECParity = DefaultFECParity
	} else if cfg.FECParity > MaxFECParity {
		cfg.FECParity = MaxFECParity
	}
	return &Sender{
		cfg:      cfg,
		startNow: make(chan struct{}),
		kickCh:   make(chan kickRequest, 32),
	}, nil
}

// TriggerStart signals the sender to begin transmitting immediately once at least 1 receiver has joined.
func (s *Sender) TriggerStart() {
	if s == nil {
		return
	}
	s.startOnce.Do(func() {
		close(s.startNow)
	})
}

// KickReceiver removes peerID from an in-flight wave and sends it a unicast ABORT
// so healthy receivers continue uninterrupted.
func (s *Sender) KickReceiver(peerID, reason string) bool {
	if s == nil || s.kickCh == nil {
		return false
	}
	peerID = strings.TrimSpace(peerID)
	if peerID == "" {
		return false
	}
	select {
	case s.kickCh <- kickRequest{peerID: peerID, reason: strings.TrimSpace(reason)}:
		return true
	default:
		return false
	}
}

// CheckMulticastSocket verifies the host can open an outbound IPv4 UDP multicast socket
// on the configured server IP and multicast group/port.
func CheckMulticastSocket(groupAddr, serverIP string, portBase int) error {
	if portBase == 0 {
		portBase = DefaultPortBase
	}
	if err := ValidatePortBase(portBase); err != nil {
		return err
	}
	groupAddr = strings.TrimSpace(groupAddr)
	if groupAddr == "" {
		groupAddr = GroupAddrForPort(portBase)
	}
	groupIP := net.ParseIP(groupAddr).To4()
	if groupIP == nil || !groupIP.IsMulticast() {
		return fmt.Errorf("địa chỉ nhóm Multicast IPv4 không hợp lệ: %q", groupAddr)
	}
	var localAddr *net.UDPAddr
	if sip := net.ParseIP(strings.TrimSpace(serverIP)).To4(); sip != nil {
		localAddr = &net.UDPAddr{IP: sip, Port: 0}
	}
	conn, err := net.DialUDP("udp4", localAddr, &net.UDPAddr{IP: groupIP, Port: portBase})
	if err != nil {
		return fmt.Errorf("mở socket kiểm tra Multicast (%s:%d): %w", groupAddr, portBase, err)
	}
	_ = conn.Close()
	return nil
}

func (s *Sender) log(format string, args ...interface{}) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, args...)
	}
}

// SendFile opens path and transmits its contents to all joined multicast receivers.
func (s *Sender) SendFile(ctx context.Context, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("mở file ảnh Multicast %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("đọc kích thước file ảnh Multicast %q: %w", path, err)
	}
	return s.SendReader(ctx, f, info.Size())
}

type ctrlMsg struct {
	pkt  Packet
	addr *net.UDPAddr
	buf  *[]byte
}

var txCtrlPayloadPool = sync.Pool{
	New: func() any {
		b := make([]byte, MaxChunkSize+64)
		return &b
	},
}

func releaseCtrlMsg(msg ctrlMsg) {
	if msg.buf != nil {
		txCtrlPayloadPool.Put(msg.buf)
	}
}

type receiverPeer struct {
	id           string
	addr         *net.UDPAddr
	silentRounds int
	nackCount    int64
}

// SendReader streams src (of expected size totalBytes, or 0 if unknown) over reliable UDP multicast.
func (s *Sender) SendReader(ctx context.Context, src io.Reader, totalBytes int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if src == nil {
		return errors.New("multicast source reader is required")
	}

	ceilingBytes, err := ParseBitrate(s.cfg.MaxBitrate)
	if err != nil {
		return err
	}
	if ceilingBytes == 0 {
		if s.cfg.InitialBitrateBytesPerSec > 0 {
			ceilingBytes = s.cfg.InitialBitrateBytesPerSec
		} else {
			ceilingBytes = DefaultMaxBitrateBytesPerSec
		}
	}
	minRateBytes := s.cfg.MinBitrateBytesPerSec
	if minRateBytes <= 0 {
		minRateBytes = ceilingBytes / 8
		if minRateBytes < 1*1024*1024 {
			minRateBytes = 1 * 1024 * 1024
		}
		if minRateBytes > 10*1024*1024 {
			minRateBytes = 10 * 1024 * 1024
		}
	}
	if minRateBytes > ceilingBytes {
		minRateBytes = ceilingBytes
	}
	curRateBytes := ceilingBytes
	limiter := NewRateLimiter(curRateBytes)

	groupIP := net.ParseIP(s.cfg.GroupAddr).To4()
	dataDst := &net.UDPAddr{IP: groupIP, Port: s.cfg.PortBase}

	var localDataAddr *net.UDPAddr
	ctrlBindAddr := &net.UDPAddr{IP: net.IPv4zero, Port: s.cfg.PortBase + 1}
	if serverIP := net.ParseIP(strings.TrimSpace(s.cfg.ServerIP)).To4(); serverIP != nil {
		localDataAddr = &net.UDPAddr{IP: serverIP, Port: 0}
		ctrlBindAddr.IP = serverIP
	}

	dataConn, err := net.DialUDP("udp4", localDataAddr, dataDst)
	if err != nil {
		return fmt.Errorf("mở socket phát Multicast (%s:%d): %w", s.cfg.GroupAddr, s.cfg.PortBase, err)
	}
	defer func() { _ = dataConn.Close() }()
	if err := dataConn.SetWriteBuffer(4 << 20); err != nil {
		s.log("[Multicast][Cảnh báo] SetWriteBuffer(4 MiB) trên dataConn thất bại: %v", err)
	}

	ctrlConn, err := net.ListenUDP("udp4", ctrlBindAddr)
	if err != nil {
		return fmt.Errorf("mở cổng điều khiển Multicast UDP :%d: %w", s.cfg.PortBase+1, err)
	}
	defer func() { _ = ctrlConn.Close() }()
	if err := ctrlConn.SetReadBuffer(256 << 10); err != nil {
		s.log("[Multicast][Cảnh báo] SetReadBuffer(256 KiB) trên ctrlConn thất bại: %v", err)
	}
	if err := ctrlConn.SetWriteBuffer(256 << 10); err != nil {
		s.log("[Multicast][Cảnh báo] SetWriteBuffer(256 KiB) trên ctrlConn thất bại: %v", err)
	}

	sessHash := SessionHash(s.cfg.SessionID)
	ctrlCh := make(chan ctrlMsg, 1024)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		buf := make([]byte, HeaderSize+MaxChunkSize+64)
		for {
			n, raddr, rerr := ctrlConn.ReadFromUDP(buf)
			if rerr != nil {
				return
			}
			pkt, derr := DecodePacket(buf[:n])
			if derr != nil || pkt.SessionHash != sessHash {
				continue
			}
			// Copy payload into a pooled buffer so buf can be reused safely.
			var bp *[]byte
			if len(pkt.Payload) > 0 {
				if len(pkt.Payload) <= MaxChunkSize+64 {
					if pooled, ok := txCtrlPayloadPool.Get().(*[]byte); ok && pooled != nil && cap(*pooled) >= len(pkt.Payload) {
						bp = pooled
					} else {
						b := make([]byte, MaxChunkSize+64)
						bp = &b
					}
					dst := (*bp)[:len(pkt.Payload)]
					copy(dst, pkt.Payload)
					pkt.Payload = dst
				} else {
					pkt.Payload = append([]byte(nil), pkt.Payload...)
				}
			}
			msg := ctrlMsg{pkt: pkt, addr: raddr, buf: bp}
			select {
			case ctrlCh <- msg:
			default:
				releaseCtrlMsg(msg)
			}
		}
	}()
	defer func() {
		_ = ctrlConn.Close()
		<-readerDone
		// Drain any unread pooled buffers.
		for {
			select {
			case msg := <-ctrlCh:
				releaseCtrlMsg(msg)
			default:
				return
			}
		}
	}()

	var encodeBuf []byte
	sendMulticast := func(pkt Packet) error {
		pkt.SessionHash = sessHash
		var encErr error
		encodeBuf, encErr = EncodePacket(encodeBuf, pkt)
		if encErr != nil {
			return encErr
		}
		if s.cfg.DataHook != nil && !s.cfg.DataHook(pkt, encodeBuf) {
			return nil
		}
		_, werr := dataConn.Write(encodeBuf)
		return werr
	}

	ctrlEncodeBuf := make([]byte, 0, HeaderSize+512)
	sendUnicast := func(dst *net.UDPAddr, pkt Packet) {
		pkt.SessionHash = sessHash
		var encErr error
		ctrlEncodeBuf, encErr = EncodePacket(ctrlEncodeBuf, pkt)
		if encErr != nil {
			return
		}
		_, _ = ctrlConn.WriteToUDP(ctrlEncodeBuf, dst)
	}

	broadcastAbort := func(reason string) {
		if len(reason) > 256 {
			reason = reason[:256]
		}
		for i := 0; i < 3; i++ {
			_ = sendMulticast(Packet{Type: PacketAbort, Payload: []byte(reason)})
			time.Sleep(10 * time.Millisecond)
		}
	}

	fecParity := s.cfg.FECParity
	var fecFlags uint16
	if fecParity > 0 {
		fecFlags = FlagFECEnabled
	}
	metaPayload := encodeMetaPayload(uint64(maxInt64(totalBytes, 0)), uint16(s.cfg.ChunkSize), uint16(s.cfg.BlockChunks))
	if fecParity > 0 {
		binary.BigEndian.PutUint16(metaPayload[12:14], uint16(fecParity))
	}

	// Phase 1: Rendezvous (wait for receivers to JOIN).
	receivers := make(map[string]*receiverPeer)
	s.log("[Multicast] Đợt %s sẵn sàng trên %s:%d (ctrl :%d) — chờ tối thiểu %d máy (tối đa %v)",
		s.cfg.SessionID, s.cfg.GroupAddr, s.cfg.PortBase, s.cfg.PortBase+1, s.cfg.MinReceivers, s.cfg.MaxWait)

	rendezvousStart := time.Now()
	var minReachedAt time.Time
	announceTicker := time.NewTicker(200 * time.Millisecond)
	defer announceTicker.Stop()

	_ = sendMulticast(Packet{Type: PacketAnnounce, Flags: fecFlags, Payload: metaPayload})

rendezvousLoop:
	for {
		if len(receivers) >= s.cfg.MinReceivers && !minReachedAt.IsZero() && time.Since(minReachedAt) >= s.cfg.MinWait {
			break
		}
		if time.Since(rendezvousStart) >= s.cfg.MaxWait {
			if len(receivers) == 0 {
				broadcastAbort("no receivers joined before timeout")
				return fmt.Errorf("hết thời gian chờ Multicast (%v): chưa có máy trạm nào kết nối vào đợt %s", s.cfg.MaxWait, s.cfg.SessionID)
			}
			break
		}

		select {
		case <-ctx.Done():
			broadcastAbort("cancelled by server")
			return ctx.Err()
		case <-s.startNow:
			if len(receivers) > 0 {
				break rendezvousLoop
			}
		case <-announceTicker.C:
			_ = sendMulticast(Packet{Type: PacketAnnounce, Flags: fecFlags, Payload: metaPayload})
		case msg := <-ctrlCh:
			if msg.pkt.Type == PacketJoin {
				key := strings.TrimSpace(string(msg.pkt.Payload))
				if key == "" {
					key = msg.addr.String()
				}
				if existing, ok := receivers[key]; ok {
					existing.addr = msg.addr
				} else {
					receivers[key] = &receiverPeer{id: key, addr: msg.addr}
					s.log("[Multicast] Máy %s (%s) đã tham gia đợt %s (%d/%d)",
						key, msg.addr.String(), s.cfg.SessionID, len(receivers), s.cfg.MinReceivers)
					if len(receivers) >= s.cfg.MinReceivers && minReachedAt.IsZero() {
						minReachedAt = time.Now()
					}
				}
				sendUnicast(msg.addr, Packet{Type: PacketJoinAck, Flags: fecFlags, Payload: metaPayload})
			}
			releaseCtrlMsg(msg)
		}
	}
	announceTicker.Stop()

	s.log("[Multicast] Bắt đầu phát đợt %s cho %d máy trạm (trần %.1f MB/s, BBR=%v, FEC=%d)",
		s.cfg.SessionID, len(receivers), float64(ceilingBytes)/(1024*1024), s.cfg.AdaptiveBitrate, fecParity)

	// Broadcast START 3 times for UDP reliability.
	for i := 0; i < 3; i++ {
		if err := sendMulticast(Packet{Type: PacketStart, Flags: fecFlags, Payload: metaPayload}); err != nil {
			broadcastAbort(err.Error())
			return fmt.Errorf("phát tín hiệu START Multicast: %w", err)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Phase 2: Double-buffered async reader + block-by-block reliable streaming with inline XOR FEC.
	blockCapacity := s.cfg.BlockChunks * s.cfg.ChunkSize
	blockBufs := [2][]byte{
		make([]byte, blockCapacity),
		make([]byte, blockCapacity),
	}
	type asyncReadResult struct {
		slot int
		n    int
		crc  uint32
		err  error
	}
	readerCtx, cancelAsyncReader := context.WithCancel(ctx)
	freeSlots := make(chan int, 2)
	freeSlots <- 0
	freeSlots <- 1
	readyBlocks := make(chan asyncReadResult, 2)
	asyncReaderDone := make(chan struct{})
	go func() {
		defer close(asyncReaderDone)
		defer close(readyBlocks)
		for {
			var slot int
			select {
			case <-readerCtx.Done():
				return
			case slot = <-freeSlots:
			}
			buf := blockBufs[slot]
			n, rerr := io.ReadFull(src, buf)
			var blockCRC uint32
			if n > 0 {
				blockCRC = crc32.ChecksumIEEE(buf[:n])
			}
			select {
			case <-readerCtx.Done():
				return
			case readyBlocks <- asyncReadResult{slot: slot, n: n, crc: blockCRC, err: rerr}:
			}
			if n == 0 || rerr != nil {
				return
			}
		}
	}()
	defer func() {
		cancelAsyncReader()
		<-asyncReaderDone
	}()

	fecEnc := newFECEncoder(fecParity, s.cfg.ChunkSize)
	streamHash := sha256.New()
	var (
		blockID       uint32
		bytesSent     int64
		totalChunks   int64
		retransmits   int64
		evictedCount  int
		cleanBlocks   int
		transferStart = time.Now()
		lastProgress  = transferStart
		// BBR-style min-RTT (10s window) and RFC 6298 RTT estimator state.
		minRTT       time.Duration
		minRTTAt     time.Time
		srtt         time.Duration
		rttvar       time.Duration
		hasRTT       bool
		ackTimeout   = s.cfg.AckTimeout
		minRTTWindow = 10 * time.Second
	)
	recordRTT := func(sample time.Duration) {
		if sample <= 0 {
			return
		}
		now := time.Now()
		if !hasRTT {
			hasRTT = true
			srtt = sample
			rttvar = sample / 2
			minRTT = sample
			minRTTAt = now
		} else {
			diff := sample - srtt
			if diff < 0 {
				diff = -diff
			}
			rttvar = (3*rttvar + diff) / 4
			srtt = (7*srtt + sample) / 8
			if sample < minRTT || now.Sub(minRTTAt) > minRTTWindow {
				minRTT = sample
				minRTTAt = now
			}
		}
		if s.cfg.AdaptiveBitrate {
			dyn := 3*srtt + 4*rttvar
			if dyn < 35*time.Millisecond {
				dyn = 35 * time.Millisecond
			}
			if dyn > 250*time.Millisecond {
				dyn = 250 * time.Millisecond
			}
			ackTimeout = dyn
		}
	}

	kickedByAddr := make(map[string]string)
	applyKick := func(kr kickRequest) {
		peer, ok := receivers[kr.peerID]
		if !ok {
			return
		}
		reason := kr.reason
		if reason == "" {
			reason = "kicked by administrator"
		}
		if len(reason) > 256 {
			reason = reason[:256]
		}
		if peer.addr != nil {
			kickedByAddr[peer.addr.String()] = reason
		}
		for i := 0; i < 3; i++ {
			sendUnicast(peer.addr, Packet{Type: PacketAbort, Payload: []byte(reason)})
			if i < 2 {
				time.Sleep(5 * time.Millisecond)
			}
		}
		delete(receivers, kr.peerID)
		evictedCount++
		s.log("[Multicast] Đã loại máy trạm %s (%s) khỏi đợt %s: %s", peer.id, peer.addr.String(), s.cfg.SessionID, reason)
	}

	drainKicks := func() {
		for {
			select {
			case kr := <-s.kickCh:
				applyKick(kr)
			default:
				return
			}
		}
	}

	buildStats := func(finalBytes int64) SenderStats {
		elapsed := time.Since(transferStart).Seconds()
		var mbps float64
		if elapsed > 0 {
			mbps = (float64(bytesSent) / (1024 * 1024)) / elapsed
		}
		var retPct float64
		if totalChunks > 0 {
			retPct = (float64(retransmits) * 100.0) / float64(totalChunks)
		}
		var topID string
		var topCount int64
		for _, p := range receivers {
			if p.nackCount > topCount || (p.nackCount == topCount && p.nackCount > 0 && p.id < topID) {
				topID = p.id
				topCount = p.nackCount
			}
		}
		tot := totalBytes
		if finalBytes > 0 {
			tot = finalBytes
		}
		return SenderStats{
			SessionID:          s.cfg.SessionID,
			BytesSent:          bytesSent,
			TotalBytes:         tot,
			BlocksSent:         blockID,
			TotalChunksSent:    totalChunks,
			Retransmissions:    retransmits,
			RetransmitRatePct:  retPct,
			ActiveReceivers:    len(receivers),
			EvictedReceivers:   evictedCount,
			SpeedMBps:          mbps,
			TargetBitrateMbps:  (float64(curRateBytes) * 8.0) / 1000000.0,
			CeilingBitrateMbps: (float64(ceilingBytes) * 8.0) / 1000000.0,
			AdaptiveEnabled:    s.cfg.AdaptiveBitrate,
			TopNackPeerID:      topID,
			TopNackCount:       topCount,
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			broadcastAbort("cancelled by server")
			return err
		}
		drainKicks()
		if len(receivers) == 0 {
			return fmt.Errorf("tất cả máy trạm trong đợt Multicast %s đã ngắt kết nối", s.cfg.SessionID)
		}

		var res asyncReadResult
		var ok bool
		select {
		case <-ctx.Done():
			broadcastAbort("cancelled by server")
			return ctx.Err()
		case res, ok = <-readyBlocks:
			if !ok {
				res.err = io.EOF
			}
		}

		n := res.n
		readErr := res.err
		if n == 0 {
			if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
				break
			}
			broadcastAbort(readErr.Error())
			return fmt.Errorf("đọc dữ liệu nguồn Multicast: %w", readErr)
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			broadcastAbort(readErr.Error())
			return fmt.Errorf("đọc dữ liệu nguồn Multicast: %w", readErr)
		}

		blockData := blockBufs[res.slot][:n]
		_, _ = streamHash.Write(blockData)
		blockCRC := res.crc
		numChunks := (n + s.cfg.ChunkSize - 1) / s.cfg.ChunkSize
		endPayload := encodeBlockEndPayload(blockCRC)
		blockStart := time.Now()

		if fecParity > 0 {
			fecEnc.Reset(fecParity, s.cfg.ChunkSize)
		}

		// Transmit all chunks in this block.
		for ci := 0; ci < numChunks; ci++ {
			off := ci * s.cfg.ChunkSize
			end := off + s.cfg.ChunkSize
			if end > n {
				end = n
			}
			chunk := blockData[off:end]
			if fecParity > 0 {
				fecEnc.AddChunk(ci, chunk)
			}
			if err := limiter.Wait(ctx, HeaderSize+len(chunk)); err != nil {
				broadcastAbort("cancelled by server")
				return err
			}
			if err := sendMulticast(Packet{
				Type:     PacketData,
				Flags:    fecFlags,
				BlockID:  blockID,
				ChunkIdx: uint16(ci),
				Payload:  chunk,
			}); err != nil {
				broadcastAbort(err.Error())
				return fmt.Errorf("phát gói DATA block %d chunk %d: %w", blockID, ci, err)
			}
		}

		// Emit inline XOR FEC parity packets before BLOCK_END.
		if fecParity > 0 {
			for stripe := 0; stripe < fecParity; stripe++ {
				parityPayload := fecEnc.Parity(stripe)
				if len(parityPayload) == 0 {
					continue
				}
				if err := limiter.Wait(ctx, HeaderSize+len(parityPayload)); err != nil {
					broadcastAbort("cancelled by server")
					return err
				}
				if err := sendMulticast(Packet{
					Type:     PacketFEC,
					Flags:    fecFlags,
					BlockID:  blockID,
					ChunkIdx: uint16(stripe),
					Payload:  parityPayload,
				}); err != nil {
					broadcastAbort(err.Error())
					return fmt.Errorf("phát gói FEC block %d stripe %d: %w", blockID, stripe, err)
				}
			}
		}

		blockEndSentAt := time.Now()
		if err := sendMulticast(Packet{
			Type:     PacketBlockEnd,
			Flags:    fecFlags,
			BlockID:  blockID,
			ChunkIdx: uint16(numChunks),
			Payload:  endPayload,
		}); err != nil {
			broadcastAbort(err.Error())
			return fmt.Errorf("phát gói BLOCK_END block %d: %w", blockID, err)
		}

		totalChunks += int64(numChunks)

		// Collect ACKs and NACKs for this block until all active receivers ACK.
		acked := make(map[string]bool, len(receivers))
		missingMask := make([]byte, bitmaskLen(numChunks))
		var (
			blockRetrans    int64
			hadTimeoutRound bool
			blockRTT        time.Duration
			gotBlockRTT     bool
		)

		for round := 0; round < s.cfg.MaxBlockRetries; round++ {
			drainKicks()
			for id := range acked {
				if _, still := receivers[id]; !still {
					delete(acked, id)
				}
			}
			if len(receivers) == 0 {
				return fmt.Errorf("tất cả máy trạm trong đợt Multicast %s đã ngắt kết nối hoặc bị loại", s.cfg.SessionID)
			}
			if len(acked) >= len(receivers) {
				break
			}
			for i := range missingMask {
				missingMask[i] = 0
			}
			respondedThisRound := make(map[string]bool, len(receivers))

			deadline := time.NewTimer(ackTimeout)
		collectLoop:
			for len(acked) < len(receivers) {
				select {
				case <-ctx.Done():
					deadline.Stop()
					broadcastAbort("cancelled by server")
					return ctx.Err()
				case kr := <-s.kickCh:
					applyKick(kr)
					delete(acked, kr.peerID)
					if len(receivers) == 0 || len(acked) >= len(receivers) {
						break collectLoop
					}
				case <-deadline.C:
					hadTimeoutRound = true
					break collectLoop
				case msg := <-ctrlCh:
					switch msg.pkt.Type {
					case PacketJoin:
						// Late JOIN retry during block 0 (if JOIN_ACK was dropped): help it catch up.
						if blockID == 0 {
							key := strings.TrimSpace(string(msg.pkt.Payload))
							if key == "" {
								key = msg.addr.String()
							}
							if peer, ok := receivers[key]; ok {
								peer.addr = msg.addr
								sendUnicast(msg.addr, Packet{Type: PacketJoinAck, Flags: fecFlags, Payload: metaPayload})
							}
						}
					case PacketAck:
						if reason, wasKicked := kickedByAddr[msg.addr.String()]; wasKicked {
							sendUnicast(msg.addr, Packet{Type: PacketAbort, Payload: []byte(reason)})
							releaseCtrlMsg(msg)
							continue
						}
						if msg.pkt.BlockID != blockID {
							releaseCtrlMsg(msg)
							continue
						}
						if peer := findPeerByAddrOrID(receivers, msg.addr, string(msg.pkt.Payload)); peer != nil {
							if round == 0 && !gotBlockRTT {
								blockRTT = time.Since(blockEndSentAt)
								gotBlockRTT = true
								recordRTT(blockRTT)
							}
							acked[peer.id] = true
							respondedThisRound[peer.id] = true
							peer.silentRounds = 0
						}
					case PacketNack:
						if reason, wasKicked := kickedByAddr[msg.addr.String()]; wasKicked {
							sendUnicast(msg.addr, Packet{Type: PacketAbort, Payload: []byte(reason)})
							releaseCtrlMsg(msg)
							continue
						}
						if msg.pkt.BlockID != blockID {
							releaseCtrlMsg(msg)
							continue
						}
						if peer := findPeerByAddrOrID(receivers, msg.addr, ""); peer != nil {
							respondedThisRound[peer.id] = true
							peer.silentRounds = 0
							peer.nackCount += int64(countBits(msg.pkt.Payload))
							mergeBitmask(missingMask, msg.pkt.Payload)
						}
					}
					releaseCtrlMsg(msg)
				}
			}
			deadline.Stop()

			if len(acked) >= len(receivers) {
				break
			}

			// Track silent receivers and evict completely dead ones if other receivers are healthy.
			for id, peer := range receivers {
				if acked[id] || respondedThisRound[id] {
					continue
				}
				peer.silentRounds++
				if peer.silentRounds >= s.cfg.MaxSilentRounds {
					s.log("[Multicast][Cảnh báo] Loại máy trạm %s (%s) do mất phản hồi liên tiếp (%d vòng) tại block %d",
						peer.id, peer.addr.String(), peer.silentRounds, blockID)
					delete(receivers, id)
					evictedCount++
				}
			}
			if len(receivers) == 0 {
				return fmt.Errorf("mất kết nối với toàn bộ máy trạm tại block %d", blockID)
			}
			if len(acked) >= len(receivers) {
				break
			}

			// Retransmit union of requested missing chunks.
			if anyBitSet(missingMask) {
				for ci := 0; ci < numChunks; ci++ {
					if !hasBit(missingMask, ci) {
						continue
					}
					off := ci * s.cfg.ChunkSize
					end := off + s.cfg.ChunkSize
					if end > n {
						end = n
					}
					chunk := blockData[off:end]
					if err := limiter.Wait(ctx, HeaderSize+len(chunk)); err != nil {
						broadcastAbort("cancelled by server")
						return err
					}
					_ = sendMulticast(Packet{
						Type:     PacketData,
						Flags:    fecFlags,
						BlockID:  blockID,
						ChunkIdx: uint16(ci),
						Payload:  chunk,
					})
					retransmits++
					blockRetrans++
				}
			}

			// Re-emit BLOCK_END to trigger ACK/NACK from remaining receivers.
			_ = sendMulticast(Packet{
				Type:     PacketBlockEnd,
				Flags:    fecFlags,
				BlockID:  blockID,
				ChunkIdx: uint16(numChunks),
				Payload:  endPayload,
			})
		}

		// Return buffer slot to the async reader as soon as this block finishes.
		freeSlots <- res.slot

		if len(acked) < len(receivers) {
			// Evict any remaining stuck peers so healthy peers can proceed if any exist.
			for id, peer := range receivers {
				if !acked[id] {
					s.log("[Multicast][Cảnh báo] Loại máy trạm %s do không xác nhận block %d sau %d lần thử",
						peer.id, blockID, s.cfg.MaxBlockRetries)
					delete(receivers, id)
					evictedCount++
				}
			}
			if len(receivers) == 0 {
				return fmt.Errorf("hết số lần phát lại tại block %d: không có máy trạm nào xác nhận", blockID)
			}
		}

		// BBR-style min-RTT + delivery-rate controller on block boundary.
		if s.cfg.AdaptiveBitrate && numChunks > 0 {
			blockDur := time.Since(blockStart).Seconds()
			var deliveryRate int64
			if blockDur > 0 {
				deliveryRate = int64(float64(n) / blockDur)
			}
			blockRetPct := (float64(blockRetrans) * 100.0) / float64(numChunks)
			rttRatio := 1.0
			if hasRTT && minRTT > 0 && gotBlockRTT {
				rttRatio = float64(blockRTT) / float64(minRTT)
			}

			if blockRetPct > 5.0 || hadTimeoutRound {
				cleanBlocks = 0
				nextRate := int64(float64(curRateBytes) * 0.88)
				if deliveryRate > 0 {
					drainTarget := int64(float64(deliveryRate) * 0.90)
					if drainTarget > nextRate && drainTarget < curRateBytes {
						nextRate = drainTarget
					}
				}
				if nextRate < minRateBytes {
					nextRate = minRateBytes
				}
				if nextRate != curRateBytes {
					curRateBytes = nextRate
					limiter.SetRate(curRateBytes)
					s.log("[Multicast][BBR] Điều chỉnh tốc độ phát đợt %s xuống %.0f Mbps (NACK block %d: %.1f%%, rttRatio=%.2f)",
						s.cfg.SessionID, (float64(curRateBytes)*8.0)/1000000.0, blockID, blockRetPct, rttRatio)
				}
			} else if blockRetrans > 0 && rttRatio > 1.5 {
				cleanBlocks = 0
				nextRate := int64(float64(curRateBytes) * 0.95)
				if nextRate < minRateBytes {
					nextRate = minRateBytes
				}
				if nextRate != curRateBytes {
					curRateBytes = nextRate
					limiter.SetRate(curRateBytes)
				}
			} else if blockRetrans == 0 && rttRatio <= 1.25 {
				cleanBlocks++
				if cleanBlocks >= 4 && curRateBytes < ceilingBytes {
					cleanBlocks = 0
					nextRate := (curRateBytes * 105) / 100
					if deliveryRate > 0 {
						probeTarget := int64(float64(deliveryRate) * 1.10)
						if probeTarget > nextRate {
							nextRate = probeTarget
						}
					}
					if nextRate <= curRateBytes {
						nextRate = curRateBytes + 256*1024
					}
					if nextRate > ceilingBytes {
						nextRate = ceilingBytes
					}
					curRateBytes = nextRate
					limiter.SetRate(curRateBytes)
				}
			}
		}

		bytesSent += int64(n)
		blockID++

		if s.cfg.OnProgress != nil && time.Since(lastProgress) >= 500*time.Millisecond {
			lastProgress = time.Now()
			s.cfg.OnProgress(buildStats(0))
		}

		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			break
		}
	}

	// Phase 3: EOF + full-stream SHA-256 verification handshake.
	var finalDigest [32]byte
	copy(finalDigest[:], streamHash.Sum(nil))
	eofPayload := encodeEOFPayload(uint64(bytesSent), finalDigest)

	donePeers := make(map[string]bool, len(receivers))
	for round := 0; round < 15 && len(donePeers) < len(receivers); round++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		_ = sendMulticast(Packet{
			Type:    PacketEOF,
			BlockID: blockID,
			Payload: eofPayload,
		})
		timer := time.NewTimer(ackTimeout)
	eofWait:
		for len(donePeers) < len(receivers) {
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
				break eofWait
			case msg := <-ctrlCh:
				if msg.pkt.Type == PacketDone {
					if peer := findPeerByAddrOrID(receivers, msg.addr, string(msg.pkt.Payload)); peer != nil {
						donePeers[peer.id] = true
					}
				}
				releaseCtrlMsg(msg)
			}
		}
		timer.Stop()
	}

	elapsed := time.Since(transferStart).Seconds()
	var avgMBps float64
	if elapsed > 0 {
		avgMBps = (float64(bytesSent) / (1024 * 1024)) / elapsed
	}
	if s.cfg.OnProgress != nil {
		s.cfg.OnProgress(buildStats(bytesSent))
	}
	s.log("[Multicast] Hoàn tất đợt %s: %d bytes (%d blocks, %d gói phát lại, %.1f MB/s, %d/%d máy xác nhận SHA-256)",
		s.cfg.SessionID, bytesSent, blockID, retransmits, avgMBps, len(donePeers), len(receivers))
	return nil
}

func findPeerByAddrOrID(peers map[string]*receiverPeer, addr *net.UDPAddr, idHint string) *receiverPeer {
	if hint := strings.TrimSpace(idHint); hint != "" {
		if p, ok := peers[hint]; ok {
			return p
		}
	}
	if addr != nil {
		addrStr := addr.String()
		for _, p := range peers {
			if p.addr != nil && p.addr.String() == addrStr {
				return p
			}
		}
		// Fallback match by IP when port changed or only one peer on IP.
		var ipMatch *receiverPeer
		matches := 0
		for _, p := range peers {
			if p.addr != nil && p.addr.IP.Equal(addr.IP) {
				ipMatch = p
				matches++
			}
		}
		if matches == 1 {
			return ipMatch
		}
	}
	return nil
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
