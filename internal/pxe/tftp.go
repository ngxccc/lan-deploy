package pxe

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lan-deploy/internal/contract"
)

// TFTP opcodes (RFC 1350 & RFC 2347).
const (
	tftpOpRRQ   uint16 = 1
	tftpOpWRQ   uint16 = 2
	tftpOpDATA  uint16 = 3
	tftpOpACK   uint16 = 4
	tftpOpERROR uint16 = 5
	tftpOpOACK  uint16 = 6
)

// TFTP error codes (RFC 1350 & RFC 2347).
const (
	tftpErrUndefined       uint16 = 0
	tftpErrFileNotFound    uint16 = 1
	tftpErrAccessViolation uint16 = 2
	tftpErrIllegalOp       uint16 = 4
	tftpErrUnknownTID      uint16 = 5
)

const (
	tftpDefaultBlksize          = 512
	tftpMinBlksize              = 8
	tftpMaxBlksize              = 65464
	tftpDefaultWindowSize       = 1
	tftpMaxWindowSize           = 16
	tftpDefaultTimeout          = 2 * time.Second
	tftpMaxRetries              = 5
	tftpMaxConcurrentTransfers  = 128
	tftpMaxNegotiatedTimeoutSec = 10
)

type tftpRRQ struct {
	Filename string
	Mode     string
	Options  map[string]string
	OptOrder []string
}

func (s *Service) serveTFTPConn(ctx context.Context, conn net.PacketConn) {
	defer s.wg.Done()
	sem := make(chan struct{}, tftpMaxConcurrentTransfers)
	buf := make([]byte, 2048)

	for {
		n, remoteAddr, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}

		if n < 4 {
			continue
		}

		opcode := binary.BigEndian.Uint16(buf[:2])
		if opcode != tftpOpRRQ {
			if opcode == tftpOpWRQ {
				_, _ = conn.WriteTo(buildTFTPError(tftpErrAccessViolation, "write requests are not supported"), remoteAddr)
			}
			continue
		}

		select {
		case sem <- struct{}{}:
		default:
			_, _ = conn.WriteTo(buildTFTPError(tftpErrUndefined, "tftp server busy"), remoteAddr)
			continue
		}

		rrq, err := parseTFTPRRQ(buf[:n])
		if err != nil {
			<-sem
			_, _ = conn.WriteTo(buildTFTPError(tftpErrIllegalOp, err.Error()), remoteAddr)
			continue
		}

		atomic.AddUint64(&s.tftpRequests, 1)

		s.wg.Add(1)
		go func(req *tftpRRQ, peer net.Addr) {
			defer func() {
				<-sem
				s.wg.Done()
			}()
			s.handleTFTPRRQ(ctx, req, peer)
		}(rrq, remoteAddr)
	}
}

func parseTFTPRRQ(data []byte) (*tftpRRQ, error) {
	if len(data) < 4 {
		return nil, errors.New("rrq packet too short")
	}
	if binary.BigEndian.Uint16(data[:2]) != tftpOpRRQ {
		return nil, errors.New("unexpected opcode")
	}

	rest := data[2:]
	fnEnd := bytes.IndexByte(rest, 0)
	if fnEnd < 0 {
		return nil, errors.New("malformed rrq packet")
	}
	filename := string(rest[:fnEnd])
	rest = rest[fnEnd+1:]
	modeEnd := bytes.IndexByte(rest, 0)
	if modeEnd < 0 {
		return nil, errors.New("malformed rrq packet")
	}
	mode := strings.ToLower(string(rest[:modeEnd]))
	rest = rest[modeEnd+1:]
	if filename == "" {
		return nil, errors.New("empty filename")
	}
	if mode != "octet" {
		return nil, fmt.Errorf("unsupported transfer mode %q (octet required)", mode)
	}

	rrq := &tftpRRQ{
		Filename: filename,
		Mode:     mode,
		Options:  make(map[string]string),
	}

	// RFC 2347 option pairs follow mode NUL.
	for len(rest) > 0 {
		kEnd := bytes.IndexByte(rest, 0)
		if kEnd <= 0 {
			break
		}
		key := strings.ToLower(string(rest[:kEnd]))
		rest = rest[kEnd+1:]
		vEnd := bytes.IndexByte(rest, 0)
		var val string
		if vEnd < 0 {
			val = string(rest)
			rest = nil
		} else {
			val = string(rest[:vEnd])
			rest = rest[vEnd+1:]
		}
		if _, exists := rrq.Options[key]; !exists {
			rrq.OptOrder = append(rrq.OptOrder, key)
		}
		rrq.Options[key] = val
	}

	return rrq, nil
}

func (s *Service) handleTFTPRRQ(ctx context.Context, req *tftpRRQ, peer net.Addr) {
	var transferLC net.ListenConfig
	bindAddr := ":0"
	if s.cfg.ServerIP != nil {
		if ip4 := s.cfg.ServerIP.To4(); ip4 != nil && !ip4.IsUnspecified() {
			bindAddr = net.JoinHostPort(ip4.String(), "0")
		}
	}
	transferConn, err := transferLC.ListenPacket(ctx, "udp4", bindAddr)
	if err != nil && bindAddr != ":0" {
		transferConn, err = transferLC.ListenPacket(ctx, "udp4", ":0")
	}
	if err != nil {
		s.logf("TFTP transfer socket error: %v", err)
		return
	}
	defer func() { _ = transferConn.Close() }()

	// Cancel transfer cleanly if Service stops.
	stopCh := make(chan struct{})
	defer close(stopCh)
	go func() {
		select {
		case <-ctx.Done():
			_ = transferConn.Close()
		case <-stopCh:
		}
	}()

	reader, totalSize, errCode, errMsg := s.openTFTPTarget(req.Filename)
	if errCode != 0 || reader == nil {
		_, _ = transferConn.WriteTo(buildTFTPError(errCode, errMsg), peer)
		if errCode != tftpErrFileNotFound || !isOptionalBootProbe(req.Filename) {
			s.logf("TFTP RRQ %q from %s rejected (%d: %s)", req.Filename, peer.String(), errCode, errMsg)
		}
		return
	}
	defer func() { _ = reader.Close() }()

	blksize := tftpDefaultBlksize
	windowsize := tftpDefaultWindowSize
	timeout := tftpDefaultTimeout
	var oackPairs [][2]string

	for _, key := range req.OptOrder {
		val := req.Options[key]
		switch key {
		case "blksize":
			n, err := strconv.Atoi(val)
			if err != nil || n < tftpMinBlksize {
				continue
			}
			if n > tftpMaxBlksize {
				n = tftpMaxBlksize
			}
			blksize = n
			oackPairs = append(oackPairs, [2]string{"blksize", strconv.Itoa(blksize)})
		case "tsize":
			oackPairs = append(oackPairs, [2]string{"tsize", strconv.FormatInt(totalSize, 10)})
		case "timeout":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 || n > 255 {
				continue
			}
			if n > tftpMaxNegotiatedTimeoutSec {
				n = tftpMaxNegotiatedTimeoutSec
			}
			timeout = time.Duration(n) * time.Second
			oackPairs = append(oackPairs, [2]string{"timeout", strconv.Itoa(n)})
		case "windowsize":
			// RFC 7440: echo windowsize in OACK ONLY when explicitly requested by the client.
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 {
				continue
			}
			if n > tftpMaxWindowSize {
				n = tftpMaxWindowSize
			}
			windowsize = n
			oackPairs = append(oackPairs, [2]string{"windowsize", strconv.Itoa(windowsize)})
		}
	}

	s.logf("TFTP RRQ %q from %s (size=%d, blksize=%d, windowsize=%d)", req.Filename, peer.String(), totalSize, blksize, windowsize)

	var ackBuf [516]byte

	// RFC 2347: Send OACK and await ACK(0) before transmitting DATA block 1.
	if len(oackPairs) > 0 {
		oackPkt := buildTFTPOACK(oackPairs)
		if err := sendAndAwaitACK(ctx, transferConn, peer, oackPkt, 0, timeout, ackBuf[:]); err != nil {
			// PXE ROMs frequently send RRQ with tsize=0 and abort with ERROR after OACK.
			if !errors.Is(err, errTFTPClientAborted) {
				s.logf("TFTP OACK failed for %q to %s: %v", req.Filename, peer.String(), err)
			}
			return
		}
	}

	if windowsize > 1 {
		if err := sendWindowedTFTP(ctx, transferConn, peer, reader, 1, blksize, windowsize, timeout, ackBuf[:]); err != nil {
			if errors.Is(err, errTFTPReadFailure) {
				_, _ = transferConn.WriteTo(buildTFTPError(tftpErrUndefined, "read error"), peer)
			}
			if !errors.Is(err, errTFTPClientAborted) && ctx.Err() == nil {
				s.logf("TFTP windowed transfer %q to %s failed: %v", req.Filename, peer.String(), err)
			}
		}
		return
	}

	dataPkt := make([]byte, 4+blksize)
	var blockNum uint16 = 1

	for {
		n, readErr := readFullBlock(reader, dataPkt[4:4+blksize])
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			_, _ = transferConn.WriteTo(buildTFTPError(tftpErrUndefined, "read error"), peer)
			s.logf("TFTP read error for %q: %v", req.Filename, readErr)
			return
		}

		binary.BigEndian.PutUint16(dataPkt[0:2], tftpOpDATA)
		binary.BigEndian.PutUint16(dataPkt[2:4], blockNum)

		if err := sendAndAwaitACK(ctx, transferConn, peer, dataPkt[:4+n], blockNum, timeout, ackBuf[:]); err != nil {
			if !errors.Is(err, errTFTPClientAborted) && ctx.Err() == nil {
				s.logf("TFTP transfer %q to %s failed at block %d: %v", req.Filename, peer.String(), blockNum, err)
			}
			return
		}

		// Per RFC 1350, a block smaller than blksize terminates the transfer
		// (including a 0-byte DATA block when file size is an exact multiple of blksize).
		if n < blksize {
			return
		}

		blockNum++
	}
}

var (
	errTFTPClientAborted = errors.New("client aborted transfer")
	errTFTPReadFailure   = errors.New("read error")
)

type tftpWindowSlot struct {
	block uint16
	len   int
	pkt   []byte
}

// tftpAckInWindow reports whether ack falls within the half-open 16-bit sequence
// range [base, next) using modular arithmetic so block numbers wrap cleanly past 65535.
func tftpAckInWindow(ack, base, next uint16) bool {
	inFlight := next - base
	if inFlight == 0 {
		return false
	}
	return (ack - base) < inFlight
}

func sendWindowedTFTP(
	ctx context.Context,
	conn net.PacketConn,
	peer net.Addr,
	reader io.Reader,
	startBlock uint16,
	blksize int,
	windowsize int,
	timeout time.Duration,
	ackBuf []byte,
) error {
	if windowsize < 1 {
		windowsize = 1
	}
	if windowsize > tftpMaxWindowSize {
		windowsize = tftpMaxWindowSize
	}

	slots := make([]tftpWindowSlot, windowsize)
	for i := range slots {
		slots[i].pkt = make([]byte, 4+blksize)
	}

	base := startBlock
	next := startBlock
	eofQueued := false
	attempt := 0

	fillAndSend := func(sendFrom uint16) error {
		// Queue new blocks until window is full or EOF block is queued.
		for !eofQueued && int(next-base) < windowsize {
			slot := &slots[int(next)%windowsize]
			n, readErr := readFullBlock(reader, slot.pkt[4:4+blksize])
			if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
				return fmt.Errorf("%w: %w", errTFTPReadFailure, readErr)
			}
			binary.BigEndian.PutUint16(slot.pkt[0:2], tftpOpDATA)
			binary.BigEndian.PutUint16(slot.pkt[2:4], next)
			slot.block = next
			slot.len = 4 + n
			next++
			if n < blksize {
				eofQueued = true
			}
		}

		// Transmit all blocks in [sendFrom, next).
		for b := sendFrom; b != next; b++ {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slot := &slots[int(b)%windowsize]
			if _, err := conn.WriteTo(slot.pkt[:slot.len], peer); err != nil {
				return err
			}
		}
		return nil
	}

	if err := fillAndSend(base); err != nil {
		return err
	}

	for {
		if eofQueued && base == next {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			return err
		}

		n, from, err := conn.ReadFrom(ackBuf)
		if err != nil {
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				attempt++
				if attempt >= tftpMaxRetries {
					return fmt.Errorf("timed out waiting for ACK %d after %d attempts", base, tftpMaxRetries)
				}
				// Retransmit all unACKed blocks currently in the window.
				if sendErr := fillAndSend(base); sendErr != nil {
					return sendErr
				}
				continue
			}
			return err
		}

		if !sameTFTPPeer(from, peer) {
			_, _ = conn.WriteTo(buildTFTPError(tftpErrUnknownTID, "unknown transfer ID"), from)
			continue
		}
		if n < 4 {
			continue
		}

		op := binary.BigEndian.Uint16(ackBuf[0:2])
		switch op {
		case tftpOpACK:
			ackBlock := binary.BigEndian.Uint16(ackBuf[2:4])
			if tftpAckInWindow(ackBlock, base, next) {
				oldNext := next
				base = ackBlock + 1
				attempt = 0
				if eofQueued && base == next {
					return nil
				}
				if err := fillAndSend(oldNext); err != nil {
					return err
				}
			}
		case tftpOpERROR:
			return errTFTPClientAborted
		default:
			_, _ = conn.WriteTo(buildTFTPError(tftpErrIllegalOp, "unexpected opcode"), peer)
			return fmt.Errorf("unexpected opcode %d", op)
		}
	}
}

// optionalBootProbes lists standard UEFI shimx64.efi and Ubuntu grubx64.efi
// optional TFTP probes that routinely return RFC 1350 Error 1 (file not found)
// during normal network boots. We still send the TFTP ERROR packet to the client
// while suppressing noisy console rejection logs.
var optionalBootProbes = map[string]struct{}{
	"revocations.efi":              {},
	"grub/x86_64-efi/command.lst":  {},
	"grub/x86_64-efi/fs.lst":       {},
	"grub/x86_64-efi/crypto.lst":   {},
	"grub/x86_64-efi/terminal.lst": {},
}

func isOptionalBootProbe(rawName string) bool {
	normalized := strings.ReplaceAll(strings.TrimSpace(rawName), "\\", "/")
	trimmed := strings.TrimLeft(normalized, "/")
	cleaned := strings.ToLower(path.Clean(trimmed))
	_, ok := optionalBootProbes[cleaned]
	return ok
}

func sameTFTPPeer(a, b net.Addr) bool {
	if ua, ok := a.(*net.UDPAddr); ok {
		if ub, ok := b.(*net.UDPAddr); ok {
			return ua.Port == ub.Port && ua.IP.Equal(ub.IP)
		}
	}
	return a.String() == b.String()
}

func sendAndAwaitACK(
	ctx context.Context,
	conn net.PacketConn,
	peer net.Addr,
	packet []byte,
	expectedBlock uint16,
	timeout time.Duration,
	ackBuf []byte,
) error {
	for attempt := 0; attempt < tftpMaxRetries; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := conn.WriteTo(packet, peer); err != nil {
			return err
		}

		if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			return err
		}
		for {
			n, from, err := conn.ReadFrom(ackBuf)
			if err != nil {
				var netErr net.Error
				if errors.As(err, &netErr) && netErr.Timeout() {
					break // Retry sending packet.
				}
				return err
			}

			if !sameTFTPPeer(from, peer) {
				_, _ = conn.WriteTo(buildTFTPError(tftpErrUnknownTID, "unknown transfer ID"), from)
				continue
			}

			if n < 4 {
				continue
			}

			op := binary.BigEndian.Uint16(ackBuf[0:2])
			switch op {
			case tftpOpACK:
				ackBlock := binary.BigEndian.Uint16(ackBuf[2:4])
				if ackBlock == expectedBlock {
					return nil
				}
				// Ignore duplicate ACKs for earlier blocks (RFC 1123 Sorcerer's Apprentice fix).
			case tftpOpERROR:
				return errTFTPClientAborted
			default:
				_, _ = conn.WriteTo(buildTFTPError(tftpErrIllegalOp, "unexpected opcode"), peer)
				return fmt.Errorf("unexpected opcode %d", op)
			}
		}
	}

	return fmt.Errorf("timed out waiting for ACK %d after %d attempts", expectedBlock, tftpMaxRetries)
}

func readFullBlock(r io.Reader, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := r.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// openTFTPTarget resolves either a virtual boot config (grub.cfg / boot.ipxe) or a file
// inside BootAssetsDir with strict path traversal protection.
func (s *Service) openTFTPTarget(rawName string) (io.ReadCloser, int64, uint16, string) {
	if strings.ContainsRune(rawName, 0) {
		return nil, 0, tftpErrAccessViolation, "invalid filename"
	}

	normalized := strings.ReplaceAll(rawName, "\\", "/")
	// Reject any explicit traversal segments before path.Clean can collapse them.
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return nil, 0, tftpErrAccessViolation, "path traversal denied"
		}
	}

	trimmed := strings.TrimLeft(normalized, "/")
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == "" || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return nil, 0, tftpErrAccessViolation, "invalid file path"
	}

	serverIPStr := ""
	if s.cfg.ServerIP != nil {
		serverIPStr = s.cfg.ServerIP.String()
	}

	// Dynamic virtual boot files.
	switch strings.ToLower(cleaned) {
	case "grub/grub.cfg", "grub.cfg", "efi/ubuntu/grub.cfg":
		content := GenerateGRUBConfig(serverIPStr, s.cfg.HTTPPort, s.getWinPEISOs())
		data := []byte(content)
		return io.NopCloser(bytes.NewReader(data)), int64(len(data)), 0, ""
	case "boot.ipxe", "boot/boot.ipxe":
		content := GenerateIPXEScript(serverIPStr, s.cfg.HTTPPort, s.getWinPEISOs())
		data := []byte(content)
		return io.NopCloser(bytes.NewReader(data)), int64(len(data)), 0, ""
	}

	if strings.TrimSpace(s.cfg.BootAssetsDir) == "" {
		return nil, 0, tftpErrFileNotFound, "file not found"
	}

	baseAbs, err := filepath.Abs(s.cfg.BootAssetsDir)
	if err != nil {
		return nil, 0, tftpErrFileNotFound, "file not found"
	}

	resolvedRel := contract.ResolveBootAssetRelPath(cleaned)
	targetPath := filepath.Join(baseAbs, filepath.FromSlash(resolvedRel))
	rel, err := filepath.Rel(baseAbs, targetPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return nil, 0, tftpErrAccessViolation, "path traversal denied"
	}

	// Fast path: serve recently validated hot assets directly without EvalSymlinks + Stat syscalls.
	hotKey := baseAbs + "\x00" + resolvedRel
	if data, ok := defaultTFTPAssetCache.getHot(hotKey, time.Now()); ok {
		return io.NopCloser(bytes.NewReader(data)), int64(len(data)), 0, ""
	}

	// Guard against symlinks escaping BootAssetsDir without silently skipping errors.
	resolvedBase, err := filepath.EvalSymlinks(baseAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, tftpErrFileNotFound, "file not found"
		}
		return nil, 0, tftpErrAccessViolation, "access denied"
	}
	resolvedTarget, err := filepath.EvalSymlinks(targetPath)
	if err != nil && os.IsNotExist(err) {
		if ciPath, found := findTFTPPathCaseInsensitive(resolvedBase, strings.Split(resolvedRel, "/")); found {
			resolvedTarget, err = filepath.EvalSymlinks(ciPath)
		}
	}
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, tftpErrFileNotFound, "file not found"
		}
		return nil, 0, tftpErrAccessViolation, "access denied"
	}
	relResolved, err := filepath.Rel(resolvedBase, resolvedTarget)
	if err != nil || relResolved == ".." || strings.HasPrefix(relResolved, ".."+string(filepath.Separator)) || filepath.IsAbs(relResolved) {
		return nil, 0, tftpErrAccessViolation, "path traversal denied"
	}

	info, err := os.Stat(resolvedTarget)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, tftpErrFileNotFound, "file not found"
		}
		return nil, 0, tftpErrAccessViolation, "access denied"
	}
	if !info.Mode().IsRegular() {
		return nil, 0, tftpErrAccessViolation, "access denied"
	}

	if info.Size() <= tftpAssetCacheMaxFileBytes {
		key := tftpAssetCacheKey{
			path:        resolvedTarget,
			size:        info.Size(),
			modTimeNano: info.ModTime().UnixNano(),
		}
		if data, ok := defaultTFTPAssetCache.get(key); ok {
			defaultTFTPAssetCache.putHot(hotKey, key, data, time.Now())
			return io.NopCloser(bytes.NewReader(data)), info.Size(), 0, ""
		}
		data, err := defaultTFTPAssetCache.loadSingleflight(hotKey, key, func() ([]byte, error) {
			return os.ReadFile(resolvedTarget)
		})
		if err != nil {
			if os.IsNotExist(err) {
				return nil, 0, tftpErrFileNotFound, "file not found"
			}
			return nil, 0, tftpErrAccessViolation, "access denied"
		}
		return io.NopCloser(bytes.NewReader(data)), int64(len(data)), 0, ""
	}

	f, err := os.Open(resolvedTarget)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, tftpErrFileNotFound, "file not found"
		}
		return nil, 0, tftpErrAccessViolation, "access denied"
	}

	fInfo, err := f.Stat()
	if err != nil || !fInfo.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, tftpErrAccessViolation, "access denied"
	}

	return &bufferedFileReadCloser{
		r: bufio.NewReaderSize(f, tftpLargeFileBufSize),
		f: f,
	}, fInfo.Size(), 0, ""
}

const (
	tftpAssetCacheMaxFileBytes  = 8 << 20  // 8 MiB
	tftpAssetCacheMaxTotalBytes = 32 << 20 // 32 MiB
	tftpAssetHotPathTTL         = 2 * time.Second
	tftpLargeFileBufSize        = 64 * 1024
)

type tftpAssetCacheKey struct {
	path        string
	size        int64
	modTimeNano int64
}

type tftpAssetCacheEntry struct {
	key  tftpAssetCacheKey
	data []byte
	elem *list.Element
}

type tftpHotPathEntry struct {
	key       tftpAssetCacheKey
	expiresAt time.Time
}

type tftpAssetFlight struct {
	done chan struct{}
	data []byte
	err  error
}

const tftpAssetMaxHotPaths = 512

type tftpAssetCache struct {
	mu       sync.RWMutex
	entries  map[string]*tftpAssetCacheEntry
	hotPaths map[string]tftpHotPathEntry
	order    *list.List
	curBytes int64
	maxBytes int64

	flightMu sync.Mutex
	flights  map[string]*tftpAssetFlight
}

var defaultTFTPAssetCache = newTFTPAssetCache(tftpAssetCacheMaxTotalBytes)

func newTFTPAssetCache(maxBytes int64) *tftpAssetCache {
	return &tftpAssetCache{
		entries:  make(map[string]*tftpAssetCacheEntry),
		hotPaths: make(map[string]tftpHotPathEntry),
		order:    list.New(),
		flights:  make(map[string]*tftpAssetFlight),
		maxBytes: maxBytes,
	}
}

func (c *tftpAssetCache) getHot(hotKey string, now time.Time) ([]byte, bool) {
	c.mu.RLock()
	hot, ok := c.hotPaths[hotKey]
	if !ok || now.After(hot.expiresAt) {
		c.mu.RUnlock()
		return nil, false
	}
	ent, ok := c.entries[hot.key.path]
	c.mu.RUnlock()
	if !ok || ent.key != hot.key {
		return nil, false
	}
	return ent.data, true
}

func (c *tftpAssetCache) putHot(hotKey string, key tftpAssetCacheKey, data []byte, now time.Time) {
	if hotKey == "" || int64(len(data)) > tftpAssetCacheMaxFileBytes {
		return
	}
	c.mu.Lock()
	if len(c.hotPaths) >= tftpAssetMaxHotPaths {
		for k, v := range c.hotPaths {
			if now.After(v.expiresAt) {
				delete(c.hotPaths, k)
			}
		}
		if len(c.hotPaths) >= tftpAssetMaxHotPaths {
			clear(c.hotPaths)
		}
	}
	c.hotPaths[hotKey] = tftpHotPathEntry{
		key:       key,
		expiresAt: now.Add(tftpAssetHotPathTTL),
	}
	c.mu.Unlock()
}

func (c *tftpAssetCache) loadSingleflight(hotKey string, key tftpAssetCacheKey, loadFn func() ([]byte, error)) ([]byte, error) {
	c.flightMu.Lock()
	if f, ok := c.flights[key.path]; ok {
		c.flightMu.Unlock()
		<-f.done
		return f.data, f.err
	}
	f := &tftpAssetFlight{done: make(chan struct{})}
	c.flights[key.path] = f
	c.flightMu.Unlock()

	data, err := loadFn()
	if err == nil && int64(len(data)) <= tftpAssetCacheMaxFileBytes {
		c.put(key, data)
		c.putHot(hotKey, key, data, time.Now())
	}
	f.data = data
	f.err = err

	c.flightMu.Lock()
	delete(c.flights, key.path)
	close(f.done)
	c.flightMu.Unlock()
	return data, err
}

func (c *tftpAssetCache) get(key tftpAssetCacheKey) ([]byte, bool) {
	c.mu.RLock()
	ent, ok := c.entries[key.path]
	c.mu.RUnlock()
	if !ok || ent.key != key {
		return nil, false
	}
	return ent.data, true
}

func (c *tftpAssetCache) put(key tftpAssetCacheKey, data []byte) {
	if int64(len(data)) > c.maxBytes || int64(len(data)) > tftpAssetCacheMaxFileBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if prev, ok := c.entries[key.path]; ok {
		c.curBytes -= int64(len(prev.data))
		if prev.elem != nil {
			c.order.Remove(prev.elem)
		}
		delete(c.entries, key.path)
	}

	for c.order.Len() > 0 && c.curBytes+int64(len(data)) > c.maxBytes {
		front := c.order.Front()
		c.order.Remove(front)
		oldest, ok := front.Value.(string)
		if !ok {
			continue
		}
		if ent, ok := c.entries[oldest]; ok {
			c.curBytes -= int64(len(ent.data))
			delete(c.entries, oldest)
		}
		for hk, hv := range c.hotPaths {
			if hv.key.path == oldest {
				delete(c.hotPaths, hk)
			}
		}
	}

	elem := c.order.PushBack(key.path)
	c.entries[key.path] = &tftpAssetCacheEntry{key: key, data: data, elem: elem}
	c.curBytes += int64(len(data))
}

type bufferedFileReadCloser struct {
	r *bufio.Reader
	f *os.File
}

func (b *bufferedFileReadCloser) Read(p []byte) (int, error) {
	return b.r.Read(p)
}

func (b *bufferedFileReadCloser) Close() error {
	return b.f.Close()
}

func buildTFTPOACK(pairs [][2]string) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{byte(tftpOpOACK >> 8), byte(tftpOpOACK & 0xff)})
	for _, pair := range pairs {
		buf.WriteString(pair[0])
		buf.WriteByte(0)
		buf.WriteString(pair[1])
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func buildTFTPError(code uint16, msg string) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{byte(tftpOpERROR >> 8), byte(tftpOpERROR & 0xff)})
	buf.Write([]byte{byte(code >> 8), byte(code & 0xff)})
	buf.WriteString(msg)
	buf.WriteByte(0)
	return buf.Bytes()
}

func findTFTPPathCaseInsensitive(baseDir string, segments []string) (string, bool) {
	curr := baseDir
	for _, seg := range segments {
		entries, err := os.ReadDir(curr)
		if err != nil {
			return "", false
		}
		matched := ""
		for _, e := range entries {
			if e.Name() == seg {
				matched = e.Name()
				break
			}
		}
		if matched == "" {
			for _, e := range entries {
				if strings.EqualFold(e.Name(), seg) {
					matched = e.Name()
					break
				}
			}
		}
		if matched == "" {
			return "", false
		}
		curr = filepath.Join(curr, matched)
	}
	return curr, true
}
