package pxe

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func buildTestRRQ(filename string, opts [][2]string) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0, byte(tftpOpRRQ)})
	buf.WriteString(filename)
	buf.WriteByte(0)
	buf.WriteString("octet")
	buf.WriteByte(0)
	for _, opt := range opts {
		buf.WriteString(opt[0])
		buf.WriteByte(0)
		buf.WriteString(opt[1])
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func parseTestOACK(pkt []byte) map[string]string {
	out := make(map[string]string)
	if len(pkt) < 2 || binary.BigEndian.Uint16(pkt[0:2]) != tftpOpOACK {
		return out
	}
	parts := bytes.Split(pkt[2:], []byte{0})
	for i := 0; i+1 < len(parts); i += 2 {
		if len(parts[i]) == 0 {
			break
		}
		out[strings.ToLower(string(parts[i]))] = string(parts[i+1])
	}
	return out
}

func TestTFTPWindowSizeNegotiationAndLegacyOmission(t *testing.T) {
	dir := t.TempDir()
	payload := bytes.Repeat([]byte("W"), 5*512+17)
	if err := os.WriteFile(filepath.Join(dir, "boot.efi"), payload, 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewService(Config{BootAssetsDir: dir}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Helper to run one RRQ transfer against handleTFTPRRQ via loopback UDP.
	runRRQ := func(t *testing.T, opts [][2]string, expectedOACKHasWindow bool, wantWindow string) []byte {
		t.Helper()
		clientConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = clientConn.Close() }()

		rrqBytes := buildTestRRQ("boot.efi", opts)
		req, err := parseTFTPRRQ(rrqBytes)
		if err != nil {
			t.Fatalf("parseTFTPRRQ: %v", err)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			svc.handleTFTPRRQ(ctx, req, clientConn.LocalAddr())
		}()

		var received bytes.Buffer
		buf := make([]byte, 2048)
		var serverAddr net.Addr
		oackSeen := false

		for {
			_ = clientConn.SetReadDeadline(time.Now().Add(3 * time.Second))
			n, from, err := clientConn.ReadFrom(buf)
			if err != nil {
				t.Fatalf("client ReadFrom: %v", err)
			}
			if serverAddr == nil {
				serverAddr = from
			}
			op := binary.BigEndian.Uint16(buf[0:2])
			switch op {
			case tftpOpOACK:
				oackSeen = true
				parsed := parseTestOACK(buf[:n])
				gotWin, hasWin := parsed["windowsize"]
				if hasWin != expectedOACKHasWindow {
					t.Fatalf("OACK has windowsize=%v (val=%q), want %v (all=%v)", hasWin, gotWin, expectedOACKHasWindow, parsed)
				}
				if hasWin && gotWin != wantWindow {
					t.Fatalf("OACK windowsize=%q, want %q", gotWin, wantWindow)
				}
				ack := []byte{0, byte(tftpOpACK), 0, 0}
				if _, err := clientConn.WriteTo(ack, serverAddr); err != nil {
					t.Fatal(err)
				}
			case tftpOpDATA:
				blk := binary.BigEndian.Uint16(buf[2:4])
				data := buf[4:n]
				received.Write(data)
				ack := []byte{0, byte(tftpOpACK), byte(blk >> 8), byte(blk & 0xff)}
				if _, err := clientConn.WriteTo(ack, serverAddr); err != nil {
					t.Fatal(err)
				}
				if len(data) < 512 {
					<-done
					if !oackSeen {
						t.Fatalf("expected OACK packet before DATA transfer")
					}
					return received.Bytes()
				}
			case tftpOpERROR:
				t.Fatalf("unexpected TFTP ERROR: %s", string(buf[4:n]))
			}
		}
	}

	// Legacy client requesting only blksize/tsize MUST NOT receive windowsize in OACK.
	gotLegacy := runRRQ(t, [][2]string{{"blksize", "512"}, {"tsize", "0"}}, false, "")
	if !bytes.Equal(gotLegacy, payload) {
		t.Fatalf("legacy transfer mismatch: got %d bytes, want %d", len(gotLegacy), len(payload))
	}

	// Modern client requesting windowsize=4 receives windowsize=4.
	gotWin4 := runRRQ(t, [][2]string{{"blksize", "512"}, {"windowsize", "4"}}, true, "4")
	if !bytes.Equal(gotWin4, payload) {
		t.Fatalf("windowsize=4 transfer mismatch: got %d bytes, want %d", len(gotWin4), len(payload))
	}

	// Client requesting windowsize=64 is clamped to 16.
	gotWin16 := runRRQ(t, [][2]string{{"blksize", "512"}, {"windowsize", "64"}}, true, strconv.Itoa(tftpMaxWindowSize))
	if !bytes.Equal(gotWin16, payload) {
		t.Fatalf("windowsize=64 clamped transfer mismatch: got %d bytes, want %d", len(gotWin16), len(payload))
	}
}

func TestTFTPAckInWindowWraparound(t *testing.T) {
	// Window [65534, 2) spans 4 blocks across the 16-bit wrap boundary: 65534, 65535, 0, 1.
	base := uint16(65534)
	next := uint16(2)
	for _, valid := range []uint16{65534, 65535, 0, 1} {
		if !tftpAckInWindow(valid, base, next) {
			t.Errorf("expected ACK %d to be inside [%d, %d)", valid, base, next)
		}
	}
	for _, invalid := range []uint16{65533, 2, 3, 100} {
		if tftpAckInWindow(invalid, base, next) {
			t.Errorf("expected ACK %d to be outside [%d, %d)", invalid, base, next)
		}
	}
}

func TestSendWindowedTFTPWraparoundTransfer(t *testing.T) {
	blksize := 8
	payload := bytes.Repeat([]byte("01234567"), 5)
	payload = append(payload, []byte("end")...) // 5 full blocks + 1 short block = 6 blocks

	serverConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = serverConn.Close() }()

	clientConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = clientConn.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var serverErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		var ackBuf [516]byte
		// Start at block 65534 so sequence numbers wrap 65534 -> 65535 -> 0 -> 1 -> 2 -> 3.
		serverErr = sendWindowedTFTP(ctx, serverConn, clientConn.LocalAddr(), bytes.NewReader(payload), 65534, blksize, 4, 250*time.Millisecond, ackBuf[:])
	}()

	var got bytes.Buffer
	buf := make([]byte, 516)
	expectedBlk := uint16(65534)
	for {
		_ = clientConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, err := clientConn.ReadFrom(buf)
		if err != nil {
			t.Fatalf("client ReadFrom: %v", err)
		}
		if binary.BigEndian.Uint16(buf[0:2]) != tftpOpDATA {
			continue
		}
		blk := binary.BigEndian.Uint16(buf[2:4])
		if blk != expectedBlk {
			continue
		}
		data := buf[4:n]
		got.Write(data)
		expectedBlk++
		// Send cumulative ACK for each block (or last received).
		ack := []byte{0, byte(tftpOpACK), byte(blk >> 8), byte(blk & 0xff)}
		if _, err := clientConn.WriteTo(ack, serverConn.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		if len(data) < blksize {
			break
		}
	}

	<-done
	if serverErr != nil {
		t.Fatalf("sendWindowedTFTP failed: %v", serverErr)
	}
	if !bytes.Equal(got.Bytes(), payload) {
		t.Fatalf("wraparound payload mismatch: got %q, want %q", got.String(), string(payload))
	}
}

func TestTFTPAssetCacheSingleflightAndHotPath(t *testing.T) {
	cache := newTFTPAssetCache(tftpAssetCacheMaxTotalBytes)
	key := tftpAssetCacheKey{path: "/tmp/test-asset.efi", size: 16, modTimeNano: 12345}
	hotKey := "/tmp\x00test-asset.efi"
	want := []byte("0123456789abcdef")

	var loads atomic.Int32
	var wg sync.WaitGroup
	const callers = 16
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := cache.loadSingleflight(hotKey, key, func() ([]byte, error) {
				loads.Add(1)
				time.Sleep(30 * time.Millisecond)
				return want, nil
			})
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(got, want) {
				errs <- errors.New("payload mismatch")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := loads.Load(); got != 1 {
		t.Fatalf("expected singleflight to read disk once for %d concurrent misses, got %d", callers, got)
	}

	// Hot-path lookup must succeed without re-reading disk.
	gotHot, ok := cache.getHot(hotKey, time.Now())
	if !ok || !bytes.Equal(gotHot, want) {
		t.Fatalf("expected hot-path cache hit, ok=%v len=%d", ok, len(gotHot))
	}
	if _, ok := cache.getHot(hotKey, time.Now().Add(tftpAssetHotPathTTL+time.Second)); ok {
		t.Fatalf("expected hot-path cache entry to expire after TTL")
	}
}
