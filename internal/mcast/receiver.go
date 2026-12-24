package mcast

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ReceiverConfig configures a native Go reliable multicast receiver.
type ReceiverConfig struct {
	SessionID      string
	ClientID       string
	ServerIP       string
	GroupAddr      string // defaults to GroupAddrForPort(PortBase)
	PortBase       int    // even UDP port base: data=PortBase, control=PortBase+1 (default 9000)
	InterfaceName  string // optional NIC name; auto-resolved from ServerIP route when empty
	StartTimeout   time.Duration
	ReceiveTimeout time.Duration
	OnProgress     func(written, total int64, mbps float64)
	OnStats        func(ReceiverStats)
	Logf           func(string, ...interface{})
}

// ReceiverStats summarizes multicast link quality metrics observed by a receiver.
type ReceiverStats struct {
	BytesReceived       int64
	DataPacketsReceived int
	NackChunks          int
	Duration            time.Duration
	ThroughputMbps      float64
	RTTMs               float64
}

func normalizeReceiverConfig(cfg ReceiverConfig) (ReceiverConfig, error) {
	cfg.SessionID = strings.TrimSpace(cfg.SessionID)
	if cfg.SessionID == "" {
		return cfg, errors.New("multicast session ID is required")
	}
	cfg.ServerIP = strings.TrimSpace(cfg.ServerIP)
	if net.ParseIP(cfg.ServerIP).To4() == nil {
		return cfg, fmt.Errorf("địa chỉ IP máy chủ Multicast không hợp lệ: %q", cfg.ServerIP)
	}
	if cfg.PortBase == 0 {
		cfg.PortBase = DefaultPortBase
	}
	if err := ValidatePortBase(cfg.PortBase); err != nil {
		return cfg, err
	}
	cfg.GroupAddr = strings.TrimSpace(cfg.GroupAddr)
	if cfg.GroupAddr == "" {
		cfg.GroupAddr = GroupAddrForPort(cfg.PortBase)
	}
	if net.ParseIP(cfg.GroupAddr).To4() == nil {
		return cfg, fmt.Errorf("địa chỉ nhóm Multicast IPv4 không hợp lệ: %q", cfg.GroupAddr)
	}
	cfg.ClientID = strings.TrimSpace(cfg.ClientID)
	if cfg.ClientID == "" {
		if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
			cfg.ClientID = strings.TrimSpace(h)
		} else {
			cfg.ClientID = fmt.Sprintf("client-%d", time.Now().UnixNano()%100000)
		}
	}
	if len(cfg.ClientID) > 64 {
		cfg.ClientID = cfg.ClientID[:64]
	}
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = 180 * time.Second
	}
	if cfg.ReceiveTimeout <= 0 {
		cfg.ReceiveTimeout = 30 * time.Second
	}
	return cfg, nil
}

// ReceiveFile receives a complete verified multicast wave into destPath using an
// asynchronous bounded ring buffer so disk flushes stay off the PacketAck RTT critical path.
func ReceiveFile(ctx context.Context, cfg ReceiverConfig, destPath string) error {
	if strings.TrimSpace(destPath) == "" {
		return errors.New("multicast destination path is required")
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	f, err := os.Create(destPath)
	if err != nil {
		return err
	}

	ring := newPipeRing(8 << 20)
	recvCtx, cancelRecv := context.WithCancel(ctx)
	defer cancelRecv()

	diskErrCh := make(chan error, 1)
	go func() {
		bw := bufio.NewWriterSize(f, 1<<20)
		_, copyErr := io.Copy(bw, ring)
		if copyErr != nil {
			_ = ring.Close()
			cancelRecv()
			diskErrCh <- copyErr
			return
		}
		if flushErr := bw.Flush(); flushErr != nil {
			_ = ring.Close()
			diskErrCh <- flushErr
			return
		}
		if syncErr := f.Sync(); syncErr != nil {
			diskErrCh <- syncErr
			return
		}
		diskErrCh <- nil
	}()

	recvErr := ReceiveToWriter(recvCtx, cfg, ring)
	_ = ring.CloseWithError(recvErr)
	diskErr := <-diskErrCh

	if recvErr != nil {
		_ = f.Close()
		_ = os.Remove(destPath)
		if diskErr != nil {
			return diskErr
		}
		return recvErr
	}
	if diskErr != nil {
		_ = f.Close()
		_ = os.Remove(destPath)
		return diskErr
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(destPath)
		return err
	}
	return nil
}

type streamReadCloser struct {
	pr     *pipeRing
	cancel context.CancelFunc
	done   <-chan struct{}
}

func (s *streamReadCloser) Read(p []byte) (int, error) {
	return s.pr.Read(p)
}

func (s *streamReadCloser) Close() error {
	s.cancel()
	err := s.pr.Close()
	<-s.done
	return err
}

// OpenStream opens a reliable ordered multicast stream as an io.ReadCloser suitable for
// piping directly into streaming imaging engines (such as zstd -dc | partclone.ntfs).
func OpenStream(ctx context.Context, cfg ReceiverConfig) (io.ReadCloser, error) {
	normCfg, err := normalizeReceiverConfig(cfg)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	childCtx, cancel := context.WithCancel(ctx)
	ring := newPipeRing(4 << 20)
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := ReceiveToWriter(childCtx, normCfg, ring)
		_ = ring.CloseWithError(err)
	}()
	return &streamReadCloser{pr: ring, cancel: cancel, done: done}, nil
}

// ReceiveToWriter joins a multicast wave and writes verified in-order bytes into dst,
// validating every block CRC32 and the final full-stream SHA-256 digest before returning nil.

type pooledPacket struct {
	pkt Packet
	buf *[]byte
}

var rxPayloadPool = sync.Pool{
	New: func() any {
		b := make([]byte, MaxChunkSize+64)
		return &b
	},
}

func releasePooledPacket(pp pooledPacket) {
	if pp.buf != nil {
		rxPayloadPool.Put(pp.buf)
	}
}

func ReceiveToWriter(ctx context.Context, cfg ReceiverConfig, dst io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if dst == nil {
		return errors.New("multicast destination writer is required")
	}
	cfg, err := normalizeReceiverConfig(cfg)
	if err != nil {
		return err
	}

	groupIP := net.ParseIP(cfg.GroupAddr).To4()
	groupUDPAddr := &net.UDPAddr{IP: groupIP, Port: cfg.PortBase}

	var dataConn *net.UDPConn
	if groupIP.IsMulticast() {
		var iface *net.Interface
		if cfg.InterfaceName != "" {
			iface = resolveInterfaceByNameOrIP(cfg.InterfaceName, "")
		}
		if iface == nil {
			iface = resolveInterfaceForPeer(cfg.ServerIP, cfg.PortBase)
		}
		dataConn, err = net.ListenMulticastUDP("udp4", iface, groupUDPAddr)
		if err != nil && iface != nil {
			// Retry with OS-selected default multicast interface if explicit iface failed.
			dataConn, err = net.ListenMulticastUDP("udp4", nil, groupUDPAddr)
		}
		if err != nil {
			return fmt.Errorf("tham gia nhóm Multicast %s:%d: %w", cfg.GroupAddr, cfg.PortBase, err)
		}
	} else {
		dataConn, err = net.ListenUDP("udp4", groupUDPAddr)
		if err != nil {
			return fmt.Errorf("mở cổng nhận UDP %s:%d: %w", cfg.GroupAddr, cfg.PortBase, err)
		}
	}
	dataActualBuf, dataClamped, dataBufErr := setAndVerifyUDPBuffer(dataConn, true, 4<<20)
	if dataBufErr != nil && cfg.Logf != nil {
		cfg.Logf("[Multicast][Cảnh báo] SetReadBuffer(4 MiB) trên dataConn thất bại: %v", dataBufErr)
	} else if dataClamped && cfg.Logf != nil {
		cfg.Logf("[Multicast][Cảnh báo] SO_RCVBUF trên dataConn bị kernel giới hạn: yêu cầu 4096 KiB, thực tế %d KiB (hãy tăng sysctl -w net.core.rmem_max=16777216)", dataActualBuf/1024)
	}

	ctrlDst := &net.UDPAddr{IP: net.ParseIP(cfg.ServerIP).To4(), Port: cfg.PortBase + 1}
	ctrlConn, err := net.DialUDP("udp4", nil, ctrlDst)
	if err != nil {
		_ = dataConn.Close()
		return fmt.Errorf("kết nối cổng điều khiển Multicast %s:%d: %w", cfg.ServerIP, cfg.PortBase+1, err)
	}
	if actual, clamped, err := setAndVerifyUDPBuffer(ctrlConn, true, 256<<10); err != nil && cfg.Logf != nil {
		cfg.Logf("[Multicast][Cảnh báo] SetReadBuffer(256 KiB) trên ctrlConn thất bại: %v", err)
	} else if clamped && cfg.Logf != nil {
		cfg.Logf("[Multicast][Cảnh báo] SO_RCVBUF trên ctrlConn bị kernel giới hạn: yêu cầu 256 KiB, thực tế %d KiB (hãy tăng sysctl -w net.core.rmem_max=16777216)", actual/1024)
	}
	if actual, clamped, err := setAndVerifyUDPBuffer(ctrlConn, false, 256<<10); err != nil && cfg.Logf != nil {
		cfg.Logf("[Multicast][Cảnh báo] SetWriteBuffer(256 KiB) trên ctrlConn thất bại: %v", err)
	} else if clamped && cfg.Logf != nil {
		cfg.Logf("[Multicast][Cảnh báo] SO_SNDBUF trên ctrlConn bị kernel giới hạn: yêu cầu 256 KiB, thực tế %d KiB (hãy tăng sysctl -w net.core.wmem_max=16777216)", actual/1024)
	}

	sessHash := SessionHash(cfg.SessionID)
	ctrlEncodeBuf := make([]byte, 0, HeaderSize+512)
	sendCtrl := func(pkt Packet) {
		pkt.SessionHash = sessHash
		var encErr error
		ctrlEncodeBuf, encErr = EncodePacket(ctrlEncodeBuf, pkt)
		if encErr != nil {
			return
		}
		_, _ = ctrlConn.Write(ctrlEncodeBuf)
	}

	readerCtx, cancelReaders := context.WithCancel(ctx)
	pktCh := make(chan pooledPacket, 512)
	abortCh := make(chan string, 4)
	readerDone := make(chan struct{})
	startReader := func(conn *net.UDPConn, doneCh chan struct{}) {
		defer close(doneCh)
		buf := make([]byte, HeaderSize+MaxChunkSize+64)
		for {
			n, rerr := conn.Read(buf)
			if rerr != nil {
				return
			}
			pkt, derr := DecodePacket(buf[:n])
			if derr != nil || pkt.SessionHash != sessHash {
				continue
			}
			var bp *[]byte
			if len(pkt.Payload) > 0 {
				if len(pkt.Payload) <= MaxChunkSize+64 {
					if pooled, ok := rxPayloadPool.Get().(*[]byte); ok && pooled != nil && cap(*pooled) >= len(pkt.Payload) {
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
			if pkt.Type == PacketAbort {
				reason := strings.TrimSpace(string(pkt.Payload))
				select {
				case abortCh <- reason:
				default:
				}
			}
			pp := pooledPacket{pkt: pkt, buf: bp}
			select {
			case pktCh <- pp:
			case <-readerCtx.Done():
				releasePooledPacket(pp)
				return
			}
		}
	}

	ctrlReaderDone := make(chan struct{})
	go startReader(dataConn, readerDone)
	go startReader(ctrlConn, ctrlReaderDone)
	defer func() {
		cancelReaders()
		_ = dataConn.Close()
		_ = ctrlConn.Close()
		<-readerDone
		<-ctrlReaderDone
	}()

	chunkSize := DefaultChunkSize
	blockChunks := DefaultBlockChunks
	var totalBytes int64
	var fecParity int
	applyMeta := func(pkt Packet) {
		if tb, cs, bc, derr := decodeMetaPayload(pkt.Payload); derr == nil {
			if tb > 0 {
				totalBytes = int64(tb)
			}
			if cs > 0 && int(cs) <= MaxChunkSize {
				chunkSize = int(cs)
			}
			if bc > 0 && int(bc) <= MaxBlockChunks {
				blockChunks = int(bc)
			}
		}
		if pkt.Flags&FlagFECEnabled != 0 && len(pkt.Payload) >= 14 {
			fp := int(binary.BigEndian.Uint16(pkt.Payload[12:14]))
			if fp > 0 && fp <= MaxFECParity {
				fecParity = fp
			}
		}
	}

	// Phase 1: Send JOIN periodically until JOIN_ACK, START, or block 0 DATA arrives.
	joinPayload := []byte(cfg.ClientID)
	var joinFlags uint16 = FlagPipelineW2
	if dataClamped && dataActualBuf < 350*1024 {
		joinFlags = 0
		if cfg.Logf != nil {
			cfg.Logf("[Multicast][Cảnh báo] Tắt pipeline W=2 do SO_RCVBUF thực tế (%d KiB) < 350 KiB", dataActualBuf/1024)
		}
	}
	joinSentAt := time.Now()
	var rttMs float64
	sendCtrl(Packet{Type: PacketJoin, Flags: joinFlags, Payload: joinPayload})

	joined := false
	started := false
	startDeadline := time.NewTimer(cfg.StartTimeout)
	defer startDeadline.Stop()
	joinTicker := time.NewTicker(250 * time.Millisecond)
	defer joinTicker.Stop()

	var bufferedFirst []pooledPacket

	for !started {
		select {
		case reason := <-abortCh:
			return fmt.Errorf("đợt Multicast %s bị hủy: %s", cfg.SessionID, reason)
		case <-ctx.Done():
			return ctx.Err()
		case <-startDeadline.C:
			return fmt.Errorf("hết thời gian chờ đợt phát Multicast %s (%v)", cfg.SessionID, cfg.StartTimeout)
		case <-joinTicker.C:
			if !joined {
				sendCtrl(Packet{Type: PacketJoin, Flags: joinFlags, Payload: joinPayload})
			}
		case pp := <-pktCh:
			pkt := pp.pkt
			keepBuf := false
			switch pkt.Type {
			case PacketAbort:
				return fmt.Errorf("đợt Multicast %s bị hủy: %s", cfg.SessionID, strings.TrimSpace(string(pkt.Payload)))
			case PacketAnnounce:
				applyMeta(pkt)
				if !joined {
					sendCtrl(Packet{Type: PacketJoin, Flags: joinFlags, Payload: joinPayload})
				}
			case PacketJoinAck:
				if !joined {
					rttMs = float64(time.Since(joinSentAt).Microseconds()) / 1000.0
				}
				joined = true
				applyMeta(pkt)
			case PacketStart:
				applyMeta(pkt)
				if !joined {
					sendCtrl(Packet{Type: PacketJoin, Flags: joinFlags, Payload: joinPayload})
				}
				started = true
			case PacketData, PacketFEC, PacketBlockEnd, PacketEOF:
				if !joined {
					sendCtrl(Packet{Type: PacketJoin, Flags: joinFlags, Payload: joinPayload})
				}
				bufferedFirst = append(bufferedFirst, pp)
				keepBuf = true
				started = true
			}
			if !keepBuf {
				releasePooledPacket(pp)
			}
		}
	}
	joinTicker.Stop()
	startDeadline.Stop()

	// Phase 2: Receive blocks with a 2-slot sliding window (W=2), recover via XOR FEC,
	// verify CRC32, write to dst in order, send ACK immediately, then update stream SHA-256.
	type rxBlockState struct {
		active        bool
		blockID       uint32
		parityCount   int
		data          []byte
		received      []bool
		fecRecovered  []bool
		chunkLens     []int
		fecDec        *fecDecoder
		hasEnd        bool
		endNumChunks  int
		endCRC        uint32
		endFlags      uint16
		crcMismatches uint8
		lastNackAt    time.Time
	}
	newRXBlock := func() rxBlockState {
		return rxBlockState{
			data:         make([]byte, blockChunks*chunkSize),
			received:     make([]bool, blockChunks),
			fecRecovered: make([]bool, blockChunks),
			chunkLens:    make([]int, blockChunks),
			fecDec:       newFECDecoder(fecParity, chunkSize),
		}
	}
	rxBlocks := [2]rxBlockState{newRXBlock(), newRXBlock()}
	nackMaskBuf := make([]byte, bitmaskLen(blockChunks))
	var (
		expectedBlock       uint32
		bytesWritten        int64
		dataPacketsReceived int
		nackChunks          int
		streamHash          = sha256.New()
		transferStart       = time.Now()
		lastProgress        = transferStart
	)
	emitStats := func() {
		if cfg.OnStats == nil {
			return
		}
		dur := time.Since(transferStart)
		var thrMbps float64
		if dur > 0 && bytesWritten > 0 {
			thrMbps = (float64(bytesWritten) * 8.0) / (dur.Seconds() * 1000000.0)
		}
		cfg.OnStats(ReceiverStats{
			BytesReceived:       bytesWritten,
			DataPacketsReceived: dataPacketsReceived,
			NackChunks:          nackChunks,
			Duration:            dur,
			ThroughputMbps:      thrMbps,
			RTTMs:               rttMs,
		})
	}

	resetRXBlock := func(slot *rxBlockState, blockID uint32, parityCount int) {
		for i := range slot.received {
			slot.received[i] = false
			slot.fecRecovered[i] = false
			slot.chunkLens[i] = 0
		}
		slot.fecDec.Reset(parityCount, chunkSize)
		slot.active = true
		slot.blockID = blockID
		slot.parityCount = parityCount
		slot.hasEnd = false
		slot.endNumChunks = 0
		slot.endCRC = 0
		slot.endFlags = 0
		slot.crcMismatches = 0
		slot.lastNackAt = time.Time{}
	}

	inWindow := func(blockID uint32) bool {
		return blockID == expectedBlock || blockID == expectedBlock+1
	}

	blockParityFromFlags := func(flags uint16) int {
		if flags&FlagFECEnabled == 0 {
			return 0
		}
		if p := GetFECParityFlag(flags); p > 0 {
			return p
		}
		return fecParity
	}

	prepareSlot := func(blockID uint32, flags uint16) *rxBlockState {
		slot := &rxBlocks[blockID&1]
		if !slot.active || slot.blockID != blockID {
			resetRXBlock(slot, blockID, blockParityFromFlags(flags))
		}
		return slot
	}

	tryFinalizeExpected := func(numChunks int, wantCRC uint32, endFlags uint16) error {
		slot := &rxBlocks[expectedBlock&1]
		if !slot.active || slot.blockID != expectedBlock {
			resetRXBlock(slot, expectedBlock, blockParityFromFlags(endFlags))
		}
		// Attempt local XOR FEC reconstruction before emitting any NACK.
		if endFlags&FlagFECEnabled != 0 || slot.fecDec.parityCount > 0 {
			slot.fecDec.RecoverMark(slot.data, slot.received, slot.chunkLens, slot.fecRecovered, numChunks)
		}

		nackMask := nackMaskBuf[:bitmaskLen(numChunks)]
		for i := range nackMask {
			nackMask[i] = 0
		}
		missing := false
		blockByteLen := 0
		for ci := 0; ci < numChunks; ci++ {
			if !slot.received[ci] {
				setBit(nackMask, ci)
				missing = true
				continue
			}
			if ci < numChunks-1 {
				blockByteLen += chunkSize
			} else {
				blockByteLen += slot.chunkLens[ci]
			}
		}
		if missing {
			slot.hasEnd = false
			now := time.Now()
			if !slot.lastNackAt.IsZero() && now.Sub(slot.lastNackAt) < 5*time.Millisecond {
				return nil
			}
			slot.lastNackAt = now
			nackChunks += countBits(nackMask)
			sendCtrl(Packet{Type: PacketNack, BlockID: expectedBlock, Payload: nackMask})
			return nil
		}

		// Verify full-block CRC32 before committing to dst.
		// On first mismatch with FEC-recovered chunks, re-request only those chunks first.
		assembled := slot.data[:blockByteLen]
		if crc32.ChecksumIEEE(assembled) != wantCRC {
			hasFECRecovered := false
			for ci := 0; ci < numChunks && ci < len(slot.fecRecovered); ci++ {
				if slot.fecRecovered[ci] {
					hasFECRecovered = true
					break
				}
			}
			if slot.crcMismatches == 0 && hasFECRecovered {
				slot.crcMismatches++
				slot.hasEnd = false
				for ci := 0; ci < numChunks && ci < len(slot.fecRecovered); ci++ {
					if slot.fecRecovered[ci] {
						slot.received[ci] = false
						slot.fecRecovered[ci] = false
						slot.chunkLens[ci] = 0
						setBit(nackMask, ci)
					}
				}
				slot.lastNackAt = time.Now()
				nackChunks += countBits(nackMask)
				sendCtrl(Packet{Type: PacketNack, BlockID: expectedBlock, Payload: nackMask})
				return nil
			}
			resetRXBlock(slot, expectedBlock, blockParityFromFlags(endFlags))
			for ci := 0; ci < numChunks; ci++ {
				setBit(nackMask, ci)
			}
			slot.lastNackAt = time.Now()
			nackChunks += numChunks
			sendCtrl(Packet{Type: PacketNack, BlockID: expectedBlock, Payload: nackMask})
			return nil
		}

		if _, werr := dst.Write(assembled); werr != nil {
			return fmt.Errorf("ghi dữ liệu Multicast block %d: %w", expectedBlock, werr)
		}
		bytesWritten += int64(blockByteLen)
		// ACK/hash decoupling: send 2x ACK before computing SHA-256 so hashing is off the ACK critical path.
		ackPkt := Packet{Type: PacketAck, BlockID: expectedBlock, Payload: joinPayload}
		sendCtrl(ackPkt)
		sendCtrl(ackPkt)
		_, _ = streamHash.Write(assembled)

		slot.active = false
		slot.hasEnd = false
		expectedBlock++

		if cfg.OnProgress != nil && time.Since(lastProgress) >= 500*time.Millisecond {
			lastProgress = time.Now()
			elapsed := lastProgress.Sub(transferStart).Seconds()
			var mbps float64
			if elapsed > 0 {
				mbps = (float64(bytesWritten) / (1024 * 1024)) / elapsed
			}
			cfg.OnProgress(bytesWritten, totalBytes, mbps)
		}
		return nil
	}

	drainReadyStashed := func() error {
		for {
			nextSlot := &rxBlocks[expectedBlock&1]
			if !nextSlot.active || nextSlot.blockID != expectedBlock || !nextSlot.hasEnd {
				return nil
			}
			nc, wc, ef := nextSlot.endNumChunks, nextSlot.endCRC, nextSlot.endFlags
			nextSlot.hasEnd = false
			prevBlock := expectedBlock
			if err := tryFinalizeExpected(nc, wc, ef); err != nil {
				return err
			}
			if expectedBlock == prevBlock {
				return nil
			}
		}
	}

	handlePacket := func(pkt Packet) (finished bool, err error) {
		switch pkt.Type {
		case PacketAbort:
			return false, fmt.Errorf("đợt Multicast %s bị hủy: %s", cfg.SessionID, strings.TrimSpace(string(pkt.Payload)))

		case PacketData:
			if !inWindow(pkt.BlockID) {
				return false, nil
			}
			ci := int(pkt.ChunkIdx)
			if ci < 0 || ci >= blockChunks {
				return false, nil
			}
			slot := prepareSlot(pkt.BlockID, pkt.Flags)
			if !slot.received[ci] {
				off := ci * chunkSize
				if off+len(pkt.Payload) > len(slot.data) {
					return false, nil
				}
				copy(slot.data[off:off+len(pkt.Payload)], pkt.Payload)
				slot.chunkLens[ci] = len(pkt.Payload)
				slot.received[ci] = true
				dataPacketsReceived++
			}
			return false, nil

		case PacketFEC:
			if !inWindow(pkt.BlockID) {
				return false, nil
			}
			stripe := int(pkt.ChunkIdx)
			if stripe < 0 || stripe >= MaxFECParity {
				return false, nil
			}
			slot := prepareSlot(pkt.BlockID, pkt.Flags)
			// Only grow parity table without wiping in-progress stripes; block-boundary parity
			// count is already set when the slot is prepared.
			if p := GetFECParityFlag(pkt.Flags); p > 0 && slot.fecDec.parityCount != p && slot.fecDec.parityCount == 0 {
				slot.fecDec.SetParityCount(p, chunkSize)
			}
			slot.fecDec.AddParity(stripe, pkt.Payload)
			return false, nil

		case PacketBlockEnd:
			if pkt.BlockID < expectedBlock {
				// Sender missed our previous ACK; re-ACK immediately.
				sendCtrl(Packet{Type: PacketAck, BlockID: pkt.BlockID, Payload: joinPayload})
				return false, nil
			}
			if !inWindow(pkt.BlockID) {
				return false, nil
			}
			numChunks := int(pkt.ChunkIdx)
			if numChunks <= 0 || numChunks > blockChunks {
				return false, nil
			}
			wantCRC, derr := decodeBlockEndPayload(pkt.Payload)
			if derr != nil {
				return false, nil
			}
			if pkt.BlockID == expectedBlock+1 {
				// Stash out-of-order BLOCK_END until expectedBlock finishes so we never write
				// or ACK blocks out of order.
				slot := prepareSlot(pkt.BlockID, pkt.Flags)
				slot.hasEnd = true
				slot.endNumChunks = numChunks
				slot.endCRC = wantCRC
				slot.endFlags = pkt.Flags
				return false, nil
			}
			if err := tryFinalizeExpected(numChunks, wantCRC, pkt.Flags); err != nil {
				return false, err
			}
			if err := drainReadyStashed(); err != nil {
				return false, err
			}
			return false, nil

		case PacketEOF:
			if err := drainReadyStashed(); err != nil {
				return false, err
			}
			if pkt.BlockID != expectedBlock {
				return false, fmt.Errorf("nhận EOF ở block %d nhưng máy trạm mới ở block %d (thiếu dữ liệu)", pkt.BlockID, expectedBlock)
			}
			wantBytes, wantSHA, derr := decodeEOFPayload(pkt.Payload)
			if derr != nil {
				return false, derr
			}
			if uint64(bytesWritten) != wantBytes {
				return false, fmt.Errorf("kích thước dữ liệu Multicast không khớp: nhận %d bytes, mong đợi %d bytes", bytesWritten, wantBytes)
			}
			var gotSHA [32]byte
			copy(gotSHA[:], streamHash.Sum(nil))
			if gotSHA != wantSHA {
				return false, fmt.Errorf("mã kiểm tra SHA-256 dữ liệu Multicast không khớp (nhận %x, mong đợi %x)", gotSHA[:8], wantSHA[:8])
			}
			for i := 0; i < 3; i++ {
				sendCtrl(Packet{Type: PacketDone, BlockID: expectedBlock, Payload: joinPayload})
				time.Sleep(10 * time.Millisecond)
			}
			if cfg.OnProgress != nil {
				elapsed := time.Since(transferStart).Seconds()
				var mbps float64
				if elapsed > 0 {
					mbps = (float64(bytesWritten) / (1024 * 1024)) / elapsed
				}
				cfg.OnProgress(bytesWritten, int64(wantBytes), mbps)
			}
			emitStats()
			return true, nil
		}
		return false, nil
	}

	for _, pp := range bufferedFirst {
		done, herr := handlePacket(pp.pkt)
		releasePooledPacket(pp)
		if herr != nil {
			return herr
		}
		if done {
			return nil
		}
	}

	idleTimer := time.NewTimer(cfg.ReceiveTimeout)
	defer idleTimer.Stop()

	for {
		select {
		case reason := <-abortCh:
			return fmt.Errorf("đợt Multicast %s bị hủy: %s", cfg.SessionID, reason)
		default:
		}
		select {
		case reason := <-abortCh:
			return fmt.Errorf("đợt Multicast %s bị hủy: %s", cfg.SessionID, reason)
		case <-ctx.Done():
			return ctx.Err()
		case <-idleTimer.C:
			return fmt.Errorf("hết thời gian chờ gói dữ liệu Multicast (%v) tại block %d", cfg.ReceiveTimeout, expectedBlock)
		case pp := <-pktCh:
			select {
			case reason := <-abortCh:
				releasePooledPacket(pp)
				return fmt.Errorf("đợt Multicast %s bị hủy: %s", cfg.SessionID, reason)
			default:
			}
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(cfg.ReceiveTimeout)

			done, herr := handlePacket(pp.pkt)
			releasePooledPacket(pp)
			if herr != nil {
				return herr
			}
			if done {
				return nil
			}
		}
	}
}
