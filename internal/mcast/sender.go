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
	PipelineWindow     int
	FECParity          int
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
	idx          int
	addr         *net.UDPAddr
	supportsW2   bool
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

	fecCtrl := newFECController(s.cfg.FECParity)
	fecParity := fecCtrl.Parity()
	fecFlags := SetFECParityFlag(0, fecParity)
	metaPayload := encodeMetaPayload(uint64(maxInt64(totalBytes, 0)), uint16(s.cfg.ChunkSize), uint16(s.cfg.BlockChunks))
	if fecParity > 0 {
		binary.BigEndian.PutUint16(metaPayload[12:14], uint16(fecParity))
	}

	// Phase 1: Rendezvous (wait for receivers to JOIN).
	receivers := make(map[string]*receiverPeer)
	nextPeerIdx := 0
	s.log("[Multicast] Đợt %s sẵn sàng trên %s:%d (ctrl :%d) — chờ tối thiểu %d máy (tối đa %v)",
		s.cfg.SessionID, s.cfg.GroupAddr, s.cfg.PortBase, s.cfg.PortBase+1, s.cfg.MinReceivers, s.cfg.MaxWait)

	rendezvousStart := time.Now()
	var minReachedAt time.Time
	announceTicker := time.NewTicker(200 * time.Millisecond)
	defer announceTicker.Stop()

	announceFlags := fecFlags | FlagPipelineW2
	_ = sendMulticast(Packet{Type: PacketAnnounce, Flags: announceFlags, Payload: metaPayload})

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
			_ = sendMulticast(Packet{Type: PacketAnnounce, Flags: announceFlags, Payload: metaPayload})
		case msg := <-ctrlCh:
			if msg.pkt.Type == PacketJoin {
				key := strings.TrimSpace(string(msg.pkt.Payload))
				if key == "" {
					key = msg.addr.String()
				}
				peerW2 := msg.pkt.Flags&FlagPipelineW2 != 0
				if existing, ok := receivers[key]; ok {
					existing.addr = msg.addr
					existing.supportsW2 = peerW2
				} else {
					receivers[key] = &receiverPeer{
						id:         key,
						idx:        nextPeerIdx,
						addr:       msg.addr,
						supportsW2: peerW2,
					}
					nextPeerIdx++
					s.log("[Multicast] Máy %s (%s) đã tham gia đợt %s (%d/%d, W2=%v)",
						key, msg.addr.String(), s.cfg.SessionID, len(receivers), s.cfg.MinReceivers, peerW2)
					if len(receivers) >= s.cfg.MinReceivers && minReachedAt.IsZero() {
						minReachedAt = time.Now()
					}
				}
				joinAckFlags := fecFlags
				if peerW2 {
					joinAckFlags |= FlagPipelineW2
				}
				sendUnicast(msg.addr, Packet{Type: PacketJoinAck, Flags: joinAckFlags, Payload: metaPayload})
			}
			releaseCtrlMsg(msg)
		}
	}
	announceTicker.Stop()

	// Enable W=2 pipelining only when every joined receiver advertised FlagPipelineW2.
	pipelineW2 := len(receivers) > 0
	for _, p := range receivers {
		if !p.supportsW2 {
			pipelineW2 = false
			break
		}
	}
	maxWindow := 1
	startFlags := fecFlags
	if pipelineW2 {
		maxWindow = 2
		startFlags |= FlagPipelineW2
	}

	s.log("[Multicast] Bắt đầu phát đợt %s cho %d máy trạm (trần %.1f MB/s, BBR=%v, FEC=%d, W=%d)",
		s.cfg.SessionID, len(receivers), float64(ceilingBytes)/(1024*1024), s.cfg.AdaptiveBitrate, fecParity, maxWindow)

	// Broadcast START 3 times for UDP reliability.
	for i := 0; i < 3; i++ {
		if err := sendMulticast(Packet{Type: PacketStart, Flags: startFlags, Payload: metaPayload}); err != nil {
			broadcastAbort(err.Error())
			return fmt.Errorf("phát tín hiệu START Multicast: %w", err)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Phase 2: Double-buffered async reader (with off-critical-path SHA-256) + W=1/W=2 sliding window
	// with generation-stamped ACK slices and adaptive block-boundary XOR FEC.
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
	streamHash := sha256.New()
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
				_, _ = streamHash.Write(buf[:n])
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

	type inFlightBlock struct {
		active      bool
		slot        int
		blockID     uint32
		n           int
		numChunks   int
		parityCount int
		flags       uint16
		endPayload  []byte
		blockStart  time.Time
		endSentAt   time.Time
		retrans     int64
		hadTimeout  bool
		blockRTT    time.Duration
		gotRTT      bool
		round       int
		gen         uint32
		roundGen    uint32
		ackedGen    []uint32
		respGen     []uint32
		ackedCount  int
		missingMask []byte
	}
	initInFlight := func() inFlightBlock {
		return inFlightBlock{
			endPayload:  make([]byte, 4),
			ackedGen:    make([]uint32, nextPeerIdx),
			respGen:     make([]uint32, nextPeerIdx),
			missingMask: make([]byte, bitmaskLen(s.cfg.BlockChunks)),
		}
	}
	inFlight := [2]inFlightBlock{initInFlight(), initInFlight()}

	ensureGenSlices := func(b *inFlightBlock) {
		if len(b.ackedGen) < nextPeerIdx {
			grown := make([]uint32, nextPeerIdx)
			copy(grown, b.ackedGen)
			b.ackedGen = grown
		}
		if len(b.respGen) < nextPeerIdx {
			grown := make([]uint32, nextPeerIdx)
			copy(grown, b.respGen)
			b.respGen = grown
		}
	}

	recomputeAckedCount := func(b *inFlightBlock) {
		cnt := 0
		for _, p := range receivers {
			if p.idx < len(b.ackedGen) && b.ackedGen[p.idx] == b.gen {
				cnt++
			}
		}
		b.ackedCount = cnt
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
		for i := range inFlight {
			if inFlight[i].active {
				recomputeAckedCount(&inFlight[i])
			}
		}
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
			PipelineWindow:     maxWindow,
			FECParity:          fecCtrl.Parity(),
			TopNackPeerID:      topID,
			TopNackCount:       topCount,
		}
	}

	findInFlight := func(id uint32) *inFlightBlock {
		for i := range inFlight {
			if inFlight[i].active && inFlight[i].blockID == id {
				return &inFlight[i]
			}
		}
		return nil
	}

	handleCtrlMsg := func(msg ctrlMsg, head *inFlightBlock) {
		switch msg.pkt.Type {
		case PacketJoin:
			// Late JOIN retry during block 0 (if JOIN_ACK was dropped): help it catch up.
			if blockID <= 1 {
				key := strings.TrimSpace(string(msg.pkt.Payload))
				if key == "" {
					key = msg.addr.String()
				}
				if peer, ok := receivers[key]; ok {
					peer.addr = msg.addr
					jf := fecFlags
					if peer.supportsW2 {
						jf |= FlagPipelineW2
					}
					sendUnicast(msg.addr, Packet{Type: PacketJoinAck, Flags: jf, Payload: metaPayload})
				}
			}
		case PacketAck:
			if reason, wasKicked := kickedByAddr[msg.addr.String()]; wasKicked {
				sendUnicast(msg.addr, Packet{Type: PacketAbort, Payload: []byte(reason)})
				return
			}
			target := findInFlight(msg.pkt.BlockID)
			if target == nil {
				return
			}
			if peer := findPeerByAddrOrID(receivers, msg.addr, string(msg.pkt.Payload)); peer != nil {
				if target.round == 0 && !target.gotRTT {
					target.blockRTT = time.Since(target.endSentAt)
					target.gotRTT = true
					recordRTT(target.blockRTT)
				}
				if target.ackedGen[peer.idx] != target.gen {
					target.ackedGen[peer.idx] = target.gen
					target.ackedCount++
				}
				if target == head {
					target.respGen[peer.idx] = target.roundGen
				}
				peer.silentRounds = 0
			}
		case PacketNack:
			if reason, wasKicked := kickedByAddr[msg.addr.String()]; wasKicked {
				sendUnicast(msg.addr, Packet{Type: PacketAbort, Payload: []byte(reason)})
				return
			}
			target := findInFlight(msg.pkt.BlockID)
			if target == nil {
				return
			}
			if peer := findPeerByAddrOrID(receivers, msg.addr, ""); peer != nil {
				if target == head {
					target.respGen[peer.idx] = target.roundGen
				}
				peer.silentRounds = 0
				peer.nackCount += int64(countBits(msg.pkt.Payload))
				mergeBitmask(target.missingMask[:bitmaskLen(target.numChunks)], msg.pkt.Payload)
			}
		}
	}

	var (
		headIdx       int
		inFlightCount int
		eofRead       bool
	)

	transmitNewBlock := func(res asyncReadResult) error {
		slotIdx := (headIdx + inFlightCount) & 1
		b := &inFlight[slotIdx]
		ensureGenSlices(b)
		b.gen++
		if b.gen == 0 {
			for i := range b.ackedGen {
				b.ackedGen[i] = 0
			}
			b.gen = 1
		}
		b.roundGen = 0
		b.active = true
		b.slot = res.slot
		b.blockID = blockID
		b.n = res.n
		b.numChunks = (res.n + s.cfg.ChunkSize - 1) / s.cfg.ChunkSize
		b.parityCount = fecCtrl.Parity()
		b.flags = SetFECParityFlag(0, b.parityCount)
		if pipelineW2 {
			b.flags |= FlagPipelineW2
		}
		binary.BigEndian.PutUint32(b.endPayload[:4], res.crc)
		b.blockStart = time.Now()
		b.retrans = 0
		b.hadTimeout = false
		b.blockRTT = 0
		b.gotRTT = false
		b.round = 0
		b.ackedCount = 0
		mm := b.missingMask[:bitmaskLen(b.numChunks)]
		for i := range mm {
			mm[i] = 0
		}

		blockData := blockBufs[res.slot][:res.n]
		if b.parityCount > 0 {
			fecEnc.Reset(b.parityCount, s.cfg.ChunkSize)
		}

		for ci := 0; ci < b.numChunks; ci++ {
			off := ci * s.cfg.ChunkSize
			end := off + s.cfg.ChunkSize
			if end > res.n {
				end = res.n
			}
			chunk := blockData[off:end]
			if b.parityCount > 0 {
				fecEnc.AddChunk(ci, chunk)
			}
			if err := limiter.Wait(ctx, HeaderSize+len(chunk)); err != nil {
				broadcastAbort("cancelled by server")
				return err
			}
			if err := sendMulticast(Packet{
				Type:     PacketData,
				Flags:    b.flags,
				BlockID:  b.blockID,
				ChunkIdx: uint16(ci),
				Payload:  chunk,
			}); err != nil {
				broadcastAbort(err.Error())
				return fmt.Errorf("phát gói DATA block %d chunk %d: %w", b.blockID, ci, err)
			}
		}

		if b.parityCount > 0 {
			for stripe := 0; stripe < b.parityCount; stripe++ {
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
					Flags:    b.flags,
					BlockID:  b.blockID,
					ChunkIdx: uint16(stripe),
					Payload:  parityPayload,
				}); err != nil {
					broadcastAbort(err.Error())
					return fmt.Errorf("phát gói FEC block %d stripe %d: %w", b.blockID, stripe, err)
				}
			}
		}

		b.endSentAt = time.Now()
		if err := sendMulticast(Packet{
			Type:     PacketBlockEnd,
			Flags:    b.flags,
			BlockID:  b.blockID,
			ChunkIdx: uint16(b.numChunks),
			Payload:  b.endPayload,
		}); err != nil {
			broadcastAbort(err.Error())
			return fmt.Errorf("phát gói BLOCK_END block %d: %w", b.blockID, err)
		}

		totalChunks += int64(b.numChunks)
		blockID++
		inFlightCount++
		return nil
	}

	completeHeadBlock := func(head *inFlightBlock) error {
		// Return buffer slot to the async reader as soon as this block finishes.
		freeSlots <- head.slot

		if head.ackedCount < len(receivers) {
			for id, peer := range receivers {
				if head.ackedGen[peer.idx] != head.gen {
					s.log("[Multicast][Cảnh báo] Loại máy trạm %s do không xác nhận block %d sau %d lần thử",
						peer.id, head.blockID, s.cfg.MaxBlockRetries)
					delete(receivers, id)
					evictedCount++
				}
			}
			if len(receivers) == 0 {
				return fmt.Errorf("hết số lần phát lại tại block %d: không có máy trạm nào xác nhận", head.blockID)
			}
			for i := range inFlight {
				if inFlight[i].active && &inFlight[i] != head {
					recomputeAckedCount(&inFlight[i])
				}
			}
		}

		// Adaptive block-boundary XOR FEC controller (M in {0, 4, 8, 16}).
		if s.cfg.FECParity > 0 || s.cfg.AdaptiveBitrate {
			newParity, changed := fecCtrl.RecordBlock(head.retrans, head.numChunks, head.hadTimeout)
			if changed {
				s.log("[Multicast][FEC] Điều chỉnh XOR FEC đợt %s: %d -> %d (block %d, retrans=%d, ewma=%.3f)",
					s.cfg.SessionID, head.parityCount, newParity, head.blockID, head.retrans, fecCtrl.LossEWMA())
			}
			fecParity = newParity
			fecFlags = SetFECParityFlag(0, fecParity)
		}

		// BBR-style min-RTT + delivery-rate controller on block boundary.
		if s.cfg.AdaptiveBitrate && head.numChunks > 0 {
			blockDur := time.Since(head.blockStart).Seconds()
			var deliveryRate int64
			if blockDur > 0 {
				deliveryRate = int64(float64(head.n) / blockDur)
			}
			blockRetPct := (float64(head.retrans) * 100.0) / float64(head.numChunks)
			rttRatio := 1.0
			if hasRTT && minRTT > 0 && head.gotRTT {
				rttRatio = float64(head.blockRTT) / float64(minRTT)
			}

			if blockRetPct > 5.0 || head.hadTimeout {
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
						s.cfg.SessionID, (float64(curRateBytes)*8.0)/1000000.0, head.blockID, blockRetPct, rttRatio)
				}
			} else if head.retrans > 0 && rttRatio > 1.5 {
				cleanBlocks = 0
				nextRate := int64(float64(curRateBytes) * 0.95)
				if nextRate < minRateBytes {
					nextRate = minRateBytes
				}
				if nextRate != curRateBytes {
					curRateBytes = nextRate
					limiter.SetRate(curRateBytes)
				}
			} else if head.retrans == 0 && rttRatio <= 1.25 {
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

		bytesSent += int64(head.n)
		head.active = false
		headIdx = (headIdx + 1) & 1
		inFlightCount--

		if s.cfg.OnProgress != nil && time.Since(lastProgress) >= 500*time.Millisecond {
			lastProgress = time.Now()
			s.cfg.OnProgress(buildStats(0))
		}
		return nil
	}

	for !eofRead || inFlightCount > 0 {
		if err := ctx.Err(); err != nil {
			broadcastAbort("cancelled by server")
			return err
		}
		drainKicks()
		if len(receivers) == 0 {
			return fmt.Errorf("tất cả máy trạm trong đợt Multicast %s đã ngắt kết nối", s.cfg.SessionID)
		}

		// Fill the sliding window (1 slot for W=1, up to 2 slots for W=2).
		for !eofRead && inFlightCount < maxWindow {
			var res asyncReadResult
			var ok bool
			if inFlightCount == 0 {
				select {
				case <-ctx.Done():
					broadcastAbort("cancelled by server")
					return ctx.Err()
				case res, ok = <-readyBlocks:
					if !ok {
						res.err = io.EOF
					}
				}
			} else {
				select {
				case <-ctx.Done():
					broadcastAbort("cancelled by server")
					return ctx.Err()
				case res, ok = <-readyBlocks:
					if !ok {
						res.err = io.EOF
					}
				default:
					// Next block not ready yet; proceed immediately to collect ACKs for head.
					goto collectHead
				}
			}

			n := res.n
			readErr := res.err
			if n == 0 {
				if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
					eofRead = true
					break
				}
				broadcastAbort(readErr.Error())
				return fmt.Errorf("đọc dữ liệu nguồn Multicast: %w", readErr)
			}
			if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
				broadcastAbort(readErr.Error())
				return fmt.Errorf("đọc dữ liệu nguồn Multicast: %w", readErr)
			}
			if err := transmitNewBlock(res); err != nil {
				return err
			}
			if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
				eofRead = true
			}
		}

	collectHead:
		if inFlightCount == 0 {
			continue
		}
		head := &inFlight[headIdx]

		// Drain any already-queued control packets first without blocking.
		for head.ackedCount < len(receivers) {
			select {
			case msg := <-ctrlCh:
				handleCtrlMsg(msg, head)
				releaseCtrlMsg(msg)
			default:
				goto maybeComplete
			}
		}

	maybeComplete:
		if head.ackedCount >= len(receivers) {
			if err := completeHeadBlock(head); err != nil {
				return err
			}
			continue
		}

		// Collect ACKs/NACKs for head until all active receivers ACK or MaxBlockRetries is reached.
		for head.round < s.cfg.MaxBlockRetries {
			drainKicks()
			if len(receivers) == 0 {
				return fmt.Errorf("tất cả máy trạm trong đợt Multicast %s đã ngắt kết nối hoặc bị loại", s.cfg.SessionID)
			}
			if head.ackedCount >= len(receivers) {
				break
			}
			head.roundGen++
			if head.roundGen == 0 {
				for i := range head.respGen {
					head.respGen[i] = 0
				}
				head.roundGen = 1
			}
			mm := head.missingMask[:bitmaskLen(head.numChunks)]

			deadline := time.NewTimer(ackTimeout)
		collectLoop:
			for head.ackedCount < len(receivers) {
				select {
				case <-ctx.Done():
					deadline.Stop()
					broadcastAbort("cancelled by server")
					return ctx.Err()
				case kr := <-s.kickCh:
					applyKick(kr)
					if len(receivers) == 0 || head.ackedCount >= len(receivers) {
						break collectLoop
					}
				case <-deadline.C:
					head.hadTimeout = true
					break collectLoop
				case msg := <-ctrlCh:
					handleCtrlMsg(msg, head)
					releaseCtrlMsg(msg)
				}
			}
			deadline.Stop()

			if head.ackedCount >= len(receivers) {
				break
			}

			// Track silent receivers and evict completely dead ones if other receivers are healthy.
			for id, peer := range receivers {
				if head.ackedGen[peer.idx] == head.gen || head.respGen[peer.idx] == head.roundGen {
					continue
				}
				peer.silentRounds++
				if peer.silentRounds >= s.cfg.MaxSilentRounds {
					s.log("[Multicast][Cảnh báo] Loại máy trạm %s (%s) do mất phản hồi liên tiếp (%d vòng) tại block %d",
						peer.id, peer.addr.String(), peer.silentRounds, head.blockID)
					delete(receivers, id)
					evictedCount++
				}
			}
			if len(receivers) == 0 {
				return fmt.Errorf("mất kết nối với toàn bộ máy trạm tại block %d", head.blockID)
			}
			recomputeAckedCount(head)
			if head.ackedCount >= len(receivers) {
				break
			}

			// Retransmit union of requested missing chunks for head.
			if anyBitSet(mm) {
				blockData := blockBufs[head.slot][:head.n]
				for ci := 0; ci < head.numChunks; ci++ {
					if !hasBit(mm, ci) {
						continue
					}
					off := ci * s.cfg.ChunkSize
					end := off + s.cfg.ChunkSize
					if end > head.n {
						end = head.n
					}
					chunk := blockData[off:end]
					if err := limiter.Wait(ctx, HeaderSize+len(chunk)); err != nil {
						broadcastAbort("cancelled by server")
						return err
					}
					_ = sendMulticast(Packet{
						Type:     PacketData,
						Flags:    head.flags,
						BlockID:  head.blockID,
						ChunkIdx: uint16(ci),
						Payload:  chunk,
					})
					retransmits++
					head.retrans++
				}
				for i := range mm {
					mm[i] = 0
				}
			}

			// Re-emit BLOCK_END to trigger ACK/NACK from remaining receivers.
			_ = sendMulticast(Packet{
				Type:     PacketBlockEnd,
				Flags:    head.flags,
				BlockID:  head.blockID,
				ChunkIdx: uint16(head.numChunks),
				Payload:  head.endPayload,
			})
			head.round++
		}

		if err := completeHeadBlock(head); err != nil {
			return err
		}
	}

	// Ensure the async reader goroutine has finished updating streamHash before finalizing digest.
	cancelAsyncReader()
	<-asyncReaderDone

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
