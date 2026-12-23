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

// ReceiveFile receives a complete verified multicast wave directly into destPath.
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
	bw := bufio.NewWriterSize(f, 1<<20)
	recvErr := ReceiveToWriter(ctx, cfg, bw)
	if recvErr != nil {
		_ = f.Close()
		_ = os.Remove(destPath)
		return recvErr
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		_ = os.Remove(destPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(destPath)
		return err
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
	if err := dataConn.SetReadBuffer(4 << 20); err != nil && cfg.Logf != nil {
		cfg.Logf("[Multicast][Cảnh báo] SetReadBuffer(4 MiB) trên dataConn thất bại: %v", err)
	}

	ctrlDst := &net.UDPAddr{IP: net.ParseIP(cfg.ServerIP).To4(), Port: cfg.PortBase + 1}
	ctrlConn, err := net.DialUDP("udp4", nil, ctrlDst)
	if err != nil {
		_ = dataConn.Close()
		return fmt.Errorf("kết nối cổng điều khiển Multicast %s:%d: %w", cfg.ServerIP, cfg.PortBase+1, err)
	}
	if err := ctrlConn.SetReadBuffer(256 << 10); err != nil && cfg.Logf != nil {
		cfg.Logf("[Multicast][Cảnh báo] SetReadBuffer(256 KiB) trên ctrlConn thất bại: %v", err)
	}
	if err := ctrlConn.SetWriteBuffer(256 << 10); err != nil && cfg.Logf != nil {
		cfg.Logf("[Multicast][Cảnh báo] SetWriteBuffer(256 KiB) trên ctrlConn thất bại: %v", err)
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
	joinSentAt := time.Now()
	var rttMs float64
	sendCtrl(Packet{Type: PacketJoin, Payload: joinPayload})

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
				sendCtrl(Packet{Type: PacketJoin, Payload: joinPayload})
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
					sendCtrl(Packet{Type: PacketJoin, Payload: joinPayload})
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
					sendCtrl(Packet{Type: PacketJoin, Payload: joinPayload})
				}
				started = true
			case PacketData, PacketFEC, PacketBlockEnd, PacketEOF:
				if !joined {
					sendCtrl(Packet{Type: PacketJoin, Payload: joinPayload})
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

	// Phase 2: Receive blocks in order, recover via XOR FEC, verify CRC32, write to dst, and ACK/NACK.
	blockData := make([]byte, blockChunks*chunkSize)
	chunkReceived := make([]bool, blockChunks)
	chunkLens := make([]int, blockChunks)
	nackMaskBuf := make([]byte, bitmaskLen(blockChunks))
	fecDec := newFECDecoder(fecParity, chunkSize)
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

	resetBlock := func() {
		for i := range chunkReceived {
			chunkReceived[i] = false
			chunkLens[i] = 0
		}
		if fecParity > 0 || fecDec.parityCount > 0 {
			resetCount := fecParity
			if fecDec.parityCount > resetCount {
				resetCount = fecDec.parityCount
			}
			fecDec.Reset(resetCount, chunkSize)
		}
	}

	handlePacket := func(pkt Packet) (finished bool, err error) {
		switch pkt.Type {
		case PacketAbort:
			return false, fmt.Errorf("đợt Multicast %s bị hủy: %s", cfg.SessionID, strings.TrimSpace(string(pkt.Payload)))

		case PacketData:
			if pkt.BlockID != expectedBlock {
				return false, nil
			}
			ci := int(pkt.ChunkIdx)
			if ci < 0 || ci >= blockChunks {
				return false, nil
			}
			if !chunkReceived[ci] {
				off := ci * chunkSize
				if off+len(pkt.Payload) > len(blockData) {
					return false, nil
				}
				copy(blockData[off:off+len(pkt.Payload)], pkt.Payload)
				chunkLens[ci] = len(pkt.Payload)
				chunkReceived[ci] = true
				dataPacketsReceived++
			}
			return false, nil

		case PacketFEC:
			if pkt.BlockID != expectedBlock {
				return false, nil
			}
			stripe := int(pkt.ChunkIdx)
			if stripe < 0 || stripe >= MaxFECParity {
				return false, nil
			}
			if fecParity > 0 && fecDec.parityCount != fecParity {
				fecDec.SetParityCount(fecParity, chunkSize)
			}
			fecDec.AddParity(stripe, pkt.Payload)
			return false, nil

		case PacketBlockEnd:
			if pkt.BlockID < expectedBlock {
				// Sender missed our previous ACK; re-ACK immediately.
				sendCtrl(Packet{Type: PacketAck, BlockID: pkt.BlockID, Payload: joinPayload})
				return false, nil
			}
			if pkt.BlockID != expectedBlock {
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

			// Attempt local XOR FEC reconstruction before emitting any NACK.
			if pkt.Flags&FlagFECEnabled != 0 || fecDec.parityCount > 0 {
				fecDec.Recover(blockData, chunkReceived, chunkLens, numChunks)
			}

			nackMask := nackMaskBuf[:bitmaskLen(numChunks)]
			for i := range nackMask {
				nackMask[i] = 0
			}
			missing := false
			blockByteLen := 0
			for ci := 0; ci < numChunks; ci++ {
				if !chunkReceived[ci] {
					setBit(nackMask, ci)
					missing = true
					continue
				}
				if ci < numChunks-1 {
					blockByteLen += chunkSize
				} else {
					blockByteLen += chunkLens[ci]
				}
			}
			if missing {
				nackChunks += countBits(nackMask)
				sendCtrl(Packet{Type: PacketNack, BlockID: expectedBlock, Payload: nackMask})
				return false, nil
			}

			// Verify full-block CRC32 before committing to dst.
			assembled := blockData[:blockByteLen]
			if crc32.ChecksumIEEE(assembled) != wantCRC {
				resetBlock()
				for ci := 0; ci < numChunks; ci++ {
					setBit(nackMask, ci)
				}
				nackChunks += numChunks
				sendCtrl(Packet{Type: PacketNack, BlockID: expectedBlock, Payload: nackMask})
				return false, nil
			}

			if _, werr := dst.Write(assembled); werr != nil {
				return false, fmt.Errorf("ghi dữ liệu Multicast block %d: %w", expectedBlock, werr)
			}
			_, _ = streamHash.Write(assembled)
			bytesWritten += int64(blockByteLen)
			sendCtrl(Packet{Type: PacketAck, BlockID: expectedBlock, Payload: joinPayload})
			expectedBlock++
			resetBlock()

			if cfg.OnProgress != nil && time.Since(lastProgress) >= 500*time.Millisecond {
				lastProgress = time.Now()
				elapsed := lastProgress.Sub(transferStart).Seconds()
				var mbps float64
				if elapsed > 0 {
					mbps = (float64(bytesWritten) / (1024 * 1024)) / elapsed
				}
				cfg.OnProgress(bytesWritten, totalBytes, mbps)
			}
			return false, nil

		case PacketEOF:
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
