package mcast

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func allocateEvenPortPair(t *testing.T) int {
	t.Helper()
	for port := 22000; port < 60000; port += 2 {
		c1, err1 := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: port})
		if err1 != nil {
			continue
		}
		c2, err2 := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: port + 1})
		_ = c1.Close()
		if err2 != nil {
			continue
		}
		_ = c2.Close()
		return port
	}
	t.Fatal("failed to allocate free even UDP port pair")
	return 0
}

// resolveTestTransport picks a working local IPv4 + multicast group address for the current host/CI runner.
// Prefers real IPv4 multicast (239.255.100.x); falls back to 127.0.0.1 only if the host kernel lacks multicast routing.
func resolveTestTransport(t *testing.T, portBase int) (serverIP, groupAddr, ifaceName string, isMulticast bool) {
	t.Helper()
	group := GroupAddrForPort(portBase)

	// Try non-loopback active multicast-capable IPv4 interface first, then loopback.
	ifaces, _ := net.Interfaces()
	type cand struct {
		ip   string
		name string
	}
	var cands []cand
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil {
				continue
			}
			if iface.Flags&net.FlagLoopback == 0 {
				cands = append([]cand{{ip: ip4.String(), name: iface.Name}}, cands...)
			} else {
				cands = append(cands, cand{ip: ip4.String(), name: iface.Name})
			}
		}
	}

	for _, c := range cands {
		if probeMulticastLoop(c.ip, group, c.name, portBase) {
			return c.ip, group, c.name, true
		}
	}
	// Try OS default multicast interface on 127.0.0.1
	if probeMulticastLoop("127.0.0.1", group, "", portBase) {
		return "127.0.0.1", group, "", true
	}
	return "127.0.0.1", "127.0.0.1", "", false
}

func probeMulticastLoop(serverIP, groupAddr, ifaceName string, port int) bool {
	groupUDP := &net.UDPAddr{IP: net.ParseIP(groupAddr).To4(), Port: port}
	var iface *net.Interface
	if ifaceName != "" {
		iface = resolveInterfaceByNameOrIP(ifaceName, "")
	}
	ln, err := net.ListenMulticastUDP("udp4", iface, groupUDP)
	if err != nil {
		ln, err = net.ListenMulticastUDP("udp4", nil, groupUDP)
		if err != nil {
			return false
		}
	}
	defer ln.Close()

	var localAddr *net.UDPAddr
	if ip := net.ParseIP(serverIP).To4(); ip != nil {
		localAddr = &net.UDPAddr{IP: ip, Port: 0}
	}
	sender, err := net.DialUDP("udp4", localAddr, groupUDP)
	if err != nil {
		return false
	}
	defer sender.Close()

	_ = ln.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	msg := []byte("LDMC-PROBE")
	if _, err := sender.Write(msg); err != nil {
		return false
	}
	buf := make([]byte, 32)
	n, err := ln.Read(buf)
	return err == nil && string(buf[:n]) == string(msg)
}

func TestProtocolEncodeDecodeAndValidation(t *testing.T) {
	pkt := Packet{
		Type:        PacketData,
		Flags:       3,
		SessionHash: SessionHash("wave-42"),
		BlockID:     17,
		ChunkIdx:    99,
		Payload:     []byte("hello reliable multicast"),
	}
	raw, err := EncodePacket(nil, pkt)
	if err != nil {
		t.Fatalf("EncodePacket: %v", err)
	}
	got, err := DecodePacket(raw)
	if err != nil {
		t.Fatalf("DecodePacket: %v", err)
	}
	if got.Type != pkt.Type || got.Flags != pkt.Flags || got.SessionHash != pkt.SessionHash ||
		got.BlockID != pkt.BlockID || got.ChunkIdx != pkt.ChunkIdx || !bytes.Equal(got.Payload, pkt.Payload) {
		t.Fatalf("decoded packet mismatch: got=%+v want=%+v", got, pkt)
	}

	// Flip 1 bit in payload -> must fail CRC32 check.
	corrupted := append([]byte(nil), raw...)
	corrupted[len(corrupted)-1] ^= 0x01
	if _, err := DecodePacket(corrupted); err == nil {
		t.Fatal("expected CRC32 mismatch on corrupted payload")
	}

	// Validate port base & group derivation.
	if err := ValidatePortBase(9000); err != nil {
		t.Fatalf("ValidatePortBase(9000): %v", err)
	}
	if err := ValidatePortBase(9001); err == nil {
		t.Fatal("expected odd portBase 9001 to fail")
	}
	if gotGroup := GroupAddrForPort(9000); gotGroup != "239.255.100.1" {
		t.Fatalf("GroupAddrForPort(9000) = %q, want 239.255.100.1", gotGroup)
	}

	// Validate bitrate parsing.
	for _, tc := range []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"", 0, false},
		{"80m", 10_000_000, false},
		{"800M", 100_000_000, false},
		{"1g", 125_000_000, false},
		{"8000k", 1_000_000, false},
		{"0m", 0, true},
		{"-10m", 0, true},
		{"80mbps", 0, true},
	} {
		got, err := ParseBitrate(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseBitrate(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("ParseBitrate(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}

	// Validate NACK bitmask helpers.
	m1 := make([]byte, bitmaskLen(128))
	m2 := make([]byte, bitmaskLen(128))
	if anyBitSet(m1) {
		t.Fatal("fresh bitmask should be empty")
	}
	setBit(m1, 0)
	setBit(m1, 63)
	setBit(m2, 127)
	mergeBitmask(m1, m2)
	if !hasBit(m1, 0) || !hasBit(m1, 63) || !hasBit(m1, 127) || hasBit(m1, 64) {
		t.Fatalf("unexpected bitmask state after merge")
	}
}

func TestMulticastLoopbackE2E(t *testing.T) {
	portBase := allocateEvenPortPair(t)
	serverIP, groupAddr, ifaceName, isMulticast := resolveTestTransport(t, portBase)
	t.Logf("transport: serverIP=%s groupAddr=%s iface=%q multicast=%v port=%d", serverIP, groupAddr, ifaceName, isMulticast, portBase)

	// 1.5 MiB random payload (crosses ~9 blocks at default 128x1400).
	payload := make([]byte, 1536*1024+317)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	wantSHA := sha256.Sum256(payload)

	srcFile := filepath.Join(t.TempDir(), "image.bin")
	if err := os.WriteFile(srcFile, payload, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	numReceivers := 3
	if !isMulticast {
		// Unicast fallback on hosts without multicast routing supports 1 listener per port.
		numReceivers = 1
	}

	sender, err := NewSender(SenderConfig{
		SessionID:     "e2e-wave-1",
		ServerIP:      serverIP,
		GroupAddr:     groupAddr,
		InterfaceName: ifaceName,
		PortBase:      portBase,
		MinReceivers:  numReceivers,
		MinWait:       150 * time.Millisecond,
		MaxWait:       10 * time.Second,
		AckTimeout:    100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	senderErrCh := make(chan error, 1)
	go func() {
		senderErrCh <- sender.SendFile(ctx, srcFile)
	}()

	time.Sleep(50 * time.Millisecond)

	var wg sync.WaitGroup
	recvErrs := make([]error, numReceivers)
	dstFiles := make([]string, numReceivers)
	outDir := t.TempDir()

	for i := 0; i < numReceivers; i++ {
		wg.Add(1)
		idx := i
		dstFiles[idx] = filepath.Join(outDir, fmt.Sprintf("recv-%d.bin", idx))
		go func() {
			defer wg.Done()
			recvErrs[idx] = ReceiveFile(ctx, ReceiverConfig{
				SessionID:      "e2e-wave-1",
				ClientID:       fmt.Sprintf("pc-%02d", idx+1),
				ServerIP:       serverIP,
				GroupAddr:      groupAddr,
				PortBase:       portBase,
				InterfaceName:  ifaceName,
				StartTimeout:   10 * time.Second,
				ReceiveTimeout: 10 * time.Second,
			}, dstFiles[idx])
		}()
	}

	wg.Wait()
	if err := <-senderErrCh; err != nil {
		t.Fatalf("Sender.SendFile failed: %v", err)
	}
	for i, rerr := range recvErrs {
		if rerr != nil {
			t.Fatalf("receiver %d failed: %v", i, rerr)
		}
		gotBytes, err := os.ReadFile(dstFiles[i])
		if err != nil {
			t.Fatalf("read receiver %d output: %v", i, err)
		}
		if sha256.Sum256(gotBytes) != wantSHA {
			t.Fatalf("receiver %d SHA-256 mismatch (len=%d want=%d)", i, len(gotBytes), len(payload))
		}
	}
}

func TestMulticastPacketLossRecoveryAndOpenStream(t *testing.T) {
	portBase := allocateEvenPortPair(t)
	serverIP, groupAddr, ifaceName, _ := resolveTestTransport(t, portBase)

	payload := make([]byte, 512*1024+77)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	wantSHA := sha256.Sum256(payload)

	// Deterministically drop 20% of first-attempt DATA packets and every 5th BLOCK_END.
	var dataSeq int64
	var endSeq int64
	var droppedCount int64
	sender, err := NewSender(SenderConfig{
		SessionID:     "loss-stream-wave",
		ServerIP:      serverIP,
		GroupAddr:     groupAddr,
		InterfaceName: ifaceName,
		PortBase:      portBase,
		MinReceivers:  1,
		MinWait:       100 * time.Millisecond,
		MaxWait:       10 * time.Second,
		ChunkSize:     1024,
		BlockChunks:   64,
		AckTimeout:    80 * time.Millisecond,
		DataHook: func(pkt Packet, _ []byte) bool {
			switch pkt.Type {
			case PacketData:
				n := atomic.AddInt64(&dataSeq, 1)
				if n%5 == 0 && n <= 200 {
					atomic.AddInt64(&droppedCount, 1)
					return false
				}
			case PacketBlockEnd:
				n := atomic.AddInt64(&endSeq, 1)
				if n%4 == 1 && n <= 16 {
					atomic.AddInt64(&droppedCount, 1)
					return false
				}
			}
			return true
		},
	})
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var progressCalled int32
	senderErrCh := make(chan error, 1)
	go func() {
		senderErrCh <- sender.SendReader(ctx, bytes.NewReader(payload), int64(len(payload)))
	}()

	time.Sleep(40 * time.Millisecond)

	rc, err := OpenStream(ctx, ReceiverConfig{
		SessionID:      "loss-stream-wave",
		ClientID:       "stream-pc-01",
		ServerIP:       serverIP,
		GroupAddr:      groupAddr,
		PortBase:       portBase,
		InterfaceName:  ifaceName,
		StartTimeout:   10 * time.Second,
		ReceiveTimeout: 10 * time.Second,
		OnProgress: func(written, total int64, mbps float64) {
			atomic.StoreInt32(&progressCalled, 1)
		},
	})
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	got, readErr := io.ReadAll(rc)
	closeErr := rc.Close()

	if readErr != nil {
		t.Fatalf("io.ReadAll(OpenStream): %v", readErr)
	}
	if closeErr != nil {
		t.Fatalf("stream Close: %v", closeErr)
	}
	if err := <-senderErrCh; err != nil {
		t.Fatalf("Sender.SendReader: %v", err)
	}
	if sha256.Sum256(got) != wantSHA {
		t.Fatalf("stream SHA-256 mismatch: len=%d want=%d", len(got), len(payload))
	}
	if atomic.LoadInt64(&droppedCount) == 0 {
		t.Fatal("expected simulated packet drops to occur")
	}
	if atomic.LoadInt32(&progressCalled) == 0 {
		t.Fatal("expected OnProgress callback to fire on EOF")
	}
}

func TestMulticastEvictsDeadReceiverAndContinues(t *testing.T) {
	portBase := allocateEvenPortPair(t)
	serverIP, groupAddr, ifaceName, isMulticast := resolveTestTransport(t, portBase)
	if !isMulticast {
		t.Skip("host lacks multicast routing for multi-receiver eviction test")
	}

	payload := make([]byte, 384*1024)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	wantSHA := sha256.Sum256(payload)

	var evicted int32
	sender, err := NewSender(SenderConfig{
		SessionID:       "evict-wave",
		ServerIP:        serverIP,
		GroupAddr:       groupAddr,
		InterfaceName:   ifaceName,
		PortBase:        portBase,
		MinReceivers:    2,
		MinWait:         100 * time.Millisecond,
		MaxWait:         10 * time.Second,
		ChunkSize:       1024,
		BlockChunks:     64,
		AckTimeout:      50 * time.Millisecond,
		MaxSilentRounds: 4,
		MaxBlockRetries: 12,
		OnProgress: func(st SenderStats) {
			if st.EvictedReceivers > 0 {
				atomic.StoreInt32(&evicted, int32(st.EvictedReceivers))
			}
		},
	})
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	senderErrCh := make(chan error, 1)
	go func() {
		senderErrCh <- sender.SendReader(ctx, bytes.NewReader(payload), int64(len(payload)))
	}()

	time.Sleep(40 * time.Millisecond)

	// Receiver 1: healthy receiver runs to completion.
	var healthyBuf bytes.Buffer
	healthyErrCh := make(chan error, 1)
	go func() {
		healthyErrCh <- ReceiveToWriter(ctx, ReceiverConfig{
			SessionID:      "evict-wave",
			ClientID:       "healthy-pc",
			ServerIP:       serverIP,
			GroupAddr:      groupAddr,
			PortBase:       portBase,
			InterfaceName:  ifaceName,
			StartTimeout:   10 * time.Second,
			ReceiveTimeout: 10 * time.Second,
		}, &healthyBuf)
	}()

	// Receiver 2: joins the wave, then immediately cancels after first write (simulating crashed PC).
	deadCtx, deadCancel := context.WithCancel(ctx)
	go func() {
		_ = ReceiveToWriter(deadCtx, ReceiverConfig{
			SessionID:      "evict-wave",
			ClientID:       "dead-pc",
			ServerIP:       serverIP,
			GroupAddr:      groupAddr,
			PortBase:       portBase,
			InterfaceName:  ifaceName,
			StartTimeout:   10 * time.Second,
			ReceiveTimeout: 10 * time.Second,
		}, &cancelOnFirstWriteWriter{cancel: deadCancel})
	}()

	if err := <-healthyErrCh; err != nil {
		t.Fatalf("healthy receiver failed: %v", err)
	}
	if err := <-senderErrCh; err != nil {
		t.Fatalf("sender failed despite healthy receiver: %v", err)
	}
	if sha256.Sum256(healthyBuf.Bytes()) != wantSHA {
		t.Fatal("healthy receiver SHA-256 mismatch")
	}
	if atomic.LoadInt32(&evicted) < 1 {
		t.Fatal("expected dead receiver to be evicted")
	}
}

type cancelOnFirstWriteWriter struct {
	cancel context.CancelFunc
}

func (w *cancelOnFirstWriteWriter) Write(p []byte) (int, error) {
	w.cancel()
	return 0, context.Canceled
}

func TestMulticastCancelBroadcastsAbortAndTriggerStart(t *testing.T) {
	t.Run("cancel broadcasts ABORT to waiting receiver", func(t *testing.T) {
		portBase := allocateEvenPortPair(t)
		serverIP, groupAddr, ifaceName, _ := resolveTestTransport(t, portBase)

		sender, err := NewSender(SenderConfig{
			SessionID:     "abort-wave",
			ServerIP:      serverIP,
			GroupAddr:     groupAddr,
			InterfaceName: ifaceName,
			PortBase:      portBase,
			MinReceivers:  5, // never reached
			MinWait:       2 * time.Second,
			MaxWait:       30 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewSender: %v", err)
		}

		senderCtx, cancelSender := context.WithCancel(context.Background())
		senderErrCh := make(chan error, 1)
		go func() {
			senderErrCh <- sender.SendReader(senderCtx, bytes.NewReader([]byte("test")), 4)
		}()

		time.Sleep(40 * time.Millisecond)

		recvErrCh := make(chan error, 1)
		go func() {
			var buf bytes.Buffer
			recvErrCh <- ReceiveToWriter(context.Background(), ReceiverConfig{
				SessionID:      "abort-wave",
				ClientID:       "wait-pc",
				ServerIP:       serverIP,
				GroupAddr:      groupAddr,
				PortBase:       portBase,
				InterfaceName:  ifaceName,
				StartTimeout:   10 * time.Second,
				ReceiveTimeout: 10 * time.Second,
			}, &buf)
		}()

		time.Sleep(250 * time.Millisecond)
		cancelSender()

		if err := <-senderErrCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("sender err = %v, want context.Canceled", err)
		}
		select {
		case rerr := <-recvErrCh:
			if rerr == nil {
				t.Fatal("expected receiver to fail on ABORT")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for receiver to exit on ABORT")
		}
	})

	t.Run("TriggerStart launches wave before MinReceivers", func(t *testing.T) {
		portBase := allocateEvenPortPair(t)
		serverIP, groupAddr, ifaceName, _ := resolveTestTransport(t, portBase)

		payload := []byte("manual-trigger-payload-1234567890")
		sender, err := NewSender(SenderConfig{
			SessionID:     "trigger-wave",
			ServerIP:      serverIP,
			GroupAddr:     groupAddr,
			InterfaceName: ifaceName,
			PortBase:      portBase,
			MinReceivers:  5,
			MinWait:       10 * time.Second,
			MaxWait:       30 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewSender: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		senderErrCh := make(chan error, 1)
		go func() {
			senderErrCh <- sender.SendReader(ctx, bytes.NewReader(payload), int64(len(payload)))
		}()

		time.Sleep(40 * time.Millisecond)

		var out bytes.Buffer
		recvErrCh := make(chan error, 1)
		go func() {
			recvErrCh <- ReceiveToWriter(ctx, ReceiverConfig{
				SessionID:      "trigger-wave",
				ClientID:       "pc-01",
				ServerIP:       serverIP,
				GroupAddr:      groupAddr,
				PortBase:       portBase,
				InterfaceName:  ifaceName,
				StartTimeout:   10 * time.Second,
				ReceiveTimeout: 10 * time.Second,
			}, &out)
		}()

		time.Sleep(250 * time.Millisecond)
		sender.TriggerStart()

		if err := <-recvErrCh; err != nil {
			t.Fatalf("receiver failed: %v", err)
		}
		if err := <-senderErrCh; err != nil {
			t.Fatalf("sender failed: %v", err)
		}
		if !bytes.Equal(out.Bytes(), payload) {
			t.Fatalf("payload mismatch: got %q want %q", out.String(), string(payload))
		}
	})
}

func TestAIMDAdaptiveBitrateAndTopNackAndReceiverStats(t *testing.T) {
	portBase := allocateEvenPortPair(t)
	serverIP, groupAddr, iface, _ := resolveTestTransport(t, portBase)
	payload := make([]byte, 512*1024)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}

	var dropCounter int32
	var lastStats SenderStats
	var statsMu sync.Mutex

	sender, err := NewSender(SenderConfig{
		SessionID:                 "test-aimd-nack",
		GroupAddr:                 groupAddr,
		ServerIP:                  serverIP,
		InterfaceName:             iface,
		PortBase:                  portBase,
		MinReceivers:              1,
		MinWait:                   100 * time.Millisecond,
		MaxWait:                   4 * time.Second,
		InitialBitrateBytesPerSec: 80 * 1024 * 1024,
		MinBitrateBytesPerSec:     10 * 1024 * 1024,
		AdaptiveBitrate:           true,
		AckTimeout:                120 * time.Millisecond,
		OnProgress: func(st SenderStats) {
			statsMu.Lock()
			lastStats = st
			statsMu.Unlock()
		},
		DataHook: func(pkt Packet, raw []byte) bool {
			if pkt.Type == PacketData && pkt.BlockID < 2 {
				n := atomic.AddInt32(&dropCounter, 1)
				if n%7 == 0 {
					return false
				}
			}
			return true
		},
	})
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var recvStats ReceiverStats
	var recvBuf bytes.Buffer
	recvErrCh := make(chan error, 1)
	go func() {
		recvErrCh <- ReceiveToWriter(ctx, ReceiverConfig{
			SessionID:      "test-aimd-nack",
			ClientID:       "pc-noisy-01",
			ServerIP:       serverIP,
			GroupAddr:      groupAddr,
			InterfaceName:  iface,
			PortBase:       portBase,
			StartTimeout:   5 * time.Second,
			ReceiveTimeout: 5 * time.Second,
			OnStats: func(st ReceiverStats) {
				recvStats = st
			},
		}, &recvBuf)
	}()

	if err := sender.SendReader(ctx, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("SendReader: %v", err)
	}
	if err := <-recvErrCh; err != nil {
		t.Fatalf("ReceiveToWriter: %v", err)
	}
	if !bytes.Equal(recvBuf.Bytes(), payload) {
		t.Fatalf("payload mismatch")
	}

	statsMu.Lock()
	st := lastStats
	statsMu.Unlock()
	if !st.AdaptiveEnabled {
		t.Fatalf("expected AdaptiveEnabled=true")
	}
	if st.TargetBitrateMbps >= st.CeilingBitrateMbps {
		t.Fatalf("expected AIMD to step down below ceiling %.1f Mbps, got %.1f Mbps", st.CeilingBitrateMbps, st.TargetBitrateMbps)
	}
	if st.TopNackPeerID != "pc-noisy-01" || st.TopNackCount == 0 {
		t.Fatalf("expected TopNackPeerID=pc-noisy-01 with count>0, got %q (%d)", st.TopNackPeerID, st.TopNackCount)
	}
	if recvStats.BytesReceived != int64(len(payload)) || recvStats.NackChunks == 0 || recvStats.DataPacketsReceived == 0 {
		t.Fatalf("unexpected receiver stats: %+v", recvStats)
	}
}

func TestKickReceiverAbortsOnlyTargetPeer(t *testing.T) {
	portBase := allocateEvenPortPair(t)
	serverIP, groupAddr, iface, isMulticast := resolveTestTransport(t, portBase)
	if !isMulticast {
		t.Skip("host lacks multicast routing for multi-receiver kick test")
	}
	payload := make([]byte, 1024*1024)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}

	var kickedOnce sync.Once
	var sender *Sender
	var err error
	sender, err = NewSender(SenderConfig{
		SessionID:     "test-kick",
		GroupAddr:     groupAddr,
		ServerIP:      serverIP,
		InterfaceName: iface,
		PortBase:      portBase,
		MinReceivers:  2,
		MinWait:       150 * time.Millisecond,
		MaxWait:       5 * time.Second,
		ChunkSize:     1024,
		BlockChunks:   64,
		MaxBitrate:    "40m",
		AckTimeout:    120 * time.Millisecond,
		DataHook: func(pkt Packet, raw []byte) bool {
			if pkt.Type == PacketBlockEnd && pkt.BlockID == 1 {
				kickedOnce.Do(func() {
					sender.KickReceiver("peer-bad", "too slow")
					time.Sleep(25 * time.Millisecond)
				})
			}
			return true
		},
	})
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var goodBuf, badBuf bytes.Buffer
	goodErrCh := make(chan error, 1)
	badErrCh := make(chan error, 1)

	go func() {
		goodErrCh <- ReceiveToWriter(ctx, ReceiverConfig{
			SessionID:      "test-kick",
			ClientID:       "peer-good",
			ServerIP:       serverIP,
			GroupAddr:      groupAddr,
			InterfaceName:  iface,
			PortBase:       portBase,
			StartTimeout:   5 * time.Second,
			ReceiveTimeout: 5 * time.Second,
		}, &goodBuf)
	}()
	go func() {
		badErrCh <- ReceiveToWriter(ctx, ReceiverConfig{
			SessionID:      "test-kick",
			ClientID:       "peer-bad",
			ServerIP:       serverIP,
			GroupAddr:      groupAddr,
			InterfaceName:  iface,
			PortBase:       portBase,
			StartTimeout:   5 * time.Second,
			ReceiveTimeout: 5 * time.Second,
		}, &badBuf)
	}()

	if err := sender.SendReader(ctx, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("SendReader should succeed for healthy peer: %v", err)
	}
	if err := <-goodErrCh; err != nil {
		t.Fatalf("peer-good should complete cleanly, got: %v", err)
	}
	if !bytes.Equal(goodBuf.Bytes(), payload) {
		t.Fatalf("peer-good payload mismatch")
	}
	badErr := <-badErrCh
	if badErr == nil || !strings.Contains(badErr.Error(), "too slow") {
		t.Fatalf("expected peer-bad to receive unicast ABORT with 'too slow', got: %v", badErr)
	}
}

func TestCheckMulticastSocket(t *testing.T) {
	if err := CheckMulticastSocket("", "", DefaultPortBase); err != nil {
		t.Fatalf("CheckMulticastSocket default failed: %v", err)
	}
	if err := CheckMulticastSocket("192.168.1.10", "", DefaultPortBase); err == nil {
		t.Fatalf("expected non-multicast IP to fail CheckMulticastSocket")
	}
}

func TestEncodeDecodePacketZeroAllocAndBurstCap(t *testing.T) {
	pkt := Packet{
		Type:        PacketData,
		SessionHash: 0x11223344,
		BlockID:     7,
		ChunkIdx:    3,
		Payload:     bytes.Repeat([]byte("A"), DefaultChunkSize),
	}
	dst := make([]byte, HeaderSize+DefaultChunkSize)
	encAllocs := testing.AllocsPerRun(100, func() {
		raw, err := EncodePacket(dst, pkt)
		if err != nil {
			t.Fatalf("EncodePacket: %v", err)
		}
		if _, err := DecodePacket(raw); err != nil {
			t.Fatalf("DecodePacket: %v", err)
		}
	})
	if encAllocs != 0 {
		t.Fatalf("expected 0 allocs/op for EncodePacket+DecodePacket, got %.1f", encAllocs)
	}

	rl := NewRateLimiter(DefaultMaxBitrateBytesPerSec)
	if rl.burst > maxPacingBurstBytes {
		t.Fatalf("expected RateLimiter burst <= %d, got %.0f", maxPacingBurstBytes, rl.burst)
	}
}

func TestPipeRingBackpressureAndError(t *testing.T) {
	// 1. Burst write within capacity must not block even with no reader yet.
	ring := newPipeRing(1024)
	burst := bytes.Repeat([]byte("X"), 512)
	if n, err := ring.Write(burst); err != nil || n != len(burst) {
		t.Fatalf("burst write failed: n=%d err=%v", n, err)
	}

	// 2. Concurrent write larger than capacity must drain accurately with backpressure.
	ring2 := newPipeRing(16 * 1024)
	payload := make([]byte, 256*1024)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	wantSHA := sha256.Sum256(payload)

	writeErrCh := make(chan error, 1)
	go func() {
		defer func() { _ = ring2.CloseWithError(nil) }()
		const step = 7777
		for off := 0; off < len(payload); off += step {
			end := off + step
			if end > len(payload) {
				end = len(payload)
			}
			if _, err := ring2.Write(payload[off:end]); err != nil {
				writeErrCh <- err
				return
			}
		}
		writeErrCh <- nil
	}()

	got, readErr := io.ReadAll(ring2)
	if readErr != nil {
		t.Fatalf("ReadAll: %v", readErr)
	}
	if err := <-writeErrCh; err != nil {
		t.Fatalf("writer error: %v", err)
	}
	if sha256.Sum256(got) != wantSHA {
		t.Fatalf("SHA-256 mismatch: got %d bytes want %d", len(got), len(payload))
	}

	// 3. CloseWithError propagates error after buffered bytes are drained.
	ring3 := newPipeRing(1024)
	sentinel := errors.New("boom-multicast")
	if _, err := ring3.Write([]byte("abc")); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = ring3.CloseWithError(sentinel)
	buf := make([]byte, 16)
	n, err := ring3.Read(buf)
	if n != 3 || string(buf[:n]) != "abc" || err != nil {
		t.Fatalf("expected buffered bytes before error, got n=%d data=%q err=%v", n, buf[:n], err)
	}
	_, err = ring3.Read(buf)
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error %v, got %v", sentinel, err)
	}

	// 4. Close() from reader side unblocks pending Write with io.ErrClosedPipe.
	ring4 := newPipeRing(64)
	if _, err := ring4.Write(make([]byte, 64)); err != nil {
		t.Fatalf("fill write: %v", err)
	}
	wErrCh := make(chan error, 1)
	go func() {
		_, err := ring4.Write([]byte("overflow"))
		wErrCh <- err
	}()
	time.Sleep(10 * time.Millisecond)
	_ = ring4.Close()
	select {
	case err := <-wErrCh:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("expected io.ErrClosedPipe after reader Close, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("pending Write did not unblock on Close")
	}
}
