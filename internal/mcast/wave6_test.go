package mcast

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFECParityFlagEncoding(t *testing.T) {
	for _, p := range []int{0, 1, 4, 8, 12, 16} {
		// Preserve FlagPipelineW2 across encode/decode round-trip.
		flags := SetFECParityFlag(FlagPipelineW2, p)
		if flags&FlagPipelineW2 == 0 {
			t.Fatalf("parity %d clobbered FlagPipelineW2 (flags=0x%x)", p, flags)
		}
		if p == 0 {
			if flags&FlagFECEnabled != 0 {
				t.Fatalf("parity 0 should clear FlagFECEnabled (flags=0x%x)", flags)
			}
		} else {
			if flags&FlagFECEnabled == 0 {
				t.Fatalf("parity %d should set FlagFECEnabled (flags=0x%x)", p, flags)
			}
		}
		if got := GetFECParityFlag(flags); got != p {
			t.Fatalf("GetFECParityFlag(SetFECParityFlag(_, %d)) = %d, want %d", p, got, p)
		}
	}

	// Clearing parity preserves unrelated bits.
	cleared := SetFECParityFlag(SetFECParityFlag(FlagPipelineW2, 16), 0)
	if cleared != FlagPipelineW2 {
		t.Fatalf("expected only FlagPipelineW2 after clearing parity, got 0x%x", cleared)
	}
}

func TestAdaptiveFECControllerStepUpAndCooldown(t *testing.T) {
	ctrl := newFECController(0)
	if ctrl.Parity() != 0 {
		t.Fatalf("initial parity = %d, want 0", ctrl.Parity())
	}

	// Immediate step-up on loss/NACK: 0 -> 4 -> 8 -> 16.
	wantUp := []int{4, 8, 16}
	for _, want := range wantUp {
		got, changed := ctrl.RecordBlock(1, 16, false)
		if !changed || got != want {
			t.Fatalf("step-up got (%d, %v), want (%d, true)", got, changed, want)
		}
	}
	if ctrl.LossEWMA() <= 0 {
		t.Fatalf("expected positive LossEWMA after loss, got %f", ctrl.LossEWMA())
	}
	// Clamped at 16.
	if got, changed := ctrl.RecordBlock(2, 16, true); changed || got != 16 {
		t.Fatalf("clamped step-up got (%d, %v), want (16, false)", got, changed)
	}

	// Step-down requires AdaptiveFECCooldown (16) consecutive clean blocks per tier: 16 -> 8 -> 4 -> 0.
	wantDown := []int{8, 4, 0}
	for _, want := range wantDown {
		for i := 0; i < AdaptiveFECCooldown-1; i++ {
			got, changed := ctrl.RecordBlock(0, 16, false)
			if changed {
				t.Fatalf("stepped down early on clean block %d/%d: parity=%d", i+1, AdaptiveFECCooldown, got)
			}
		}
		got, changed := ctrl.RecordBlock(0, 16, false)
		if !changed || got != want {
			t.Fatalf("step-down got (%d, %v), want (%d, true)", got, changed, want)
		}
	}
	// Clamped at 0.
	for i := 0; i < AdaptiveFECCooldown; i++ {
		if got, changed := ctrl.RecordBlock(0, 16, false); changed || got != 0 {
			t.Fatalf("expected parity to stay at 0, got (%d, %v)", got, changed)
		}
	}
}

func TestFECDecoderSetParityCountPreservesStripes(t *testing.T) {
	dec := newFECDecoder(4, 32)
	payload := []byte{0x00, 0x04, 0xAA, 0xBB, 0xCC, 0xDD}
	dec.AddParity(1, payload)

	dec.SetParityCount(8, 32)
	if !dec.hasStripe[1] {
		t.Fatal("SetParityCount wiped existing stripe 1")
	}
	if !bytes.Equal(dec.stripes[1][:len(payload)], payload) {
		t.Fatalf("stripe 1 data corrupted after SetParityCount: got %x, want %x", dec.stripes[1][:len(payload)], payload)
	}
}

func allocateWave6PortBase(t *testing.T) int {
	t.Helper()
	for base := 21400; base < 24000; base += 2 {
		dConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: base})
		if err != nil {
			continue
		}
		cConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: base + 1})
		_ = dConn.Close()
		if err != nil {
			continue
		}
		_ = cConn.Close()
		return base
	}
	t.Fatal("failed to allocate free even UDP port pair")
	return 0
}

func wave6PatternBytes(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*31 + 17) & 0xFF)
	}
	return b
}

func TestMulticastPipelineW2WithPacketLoss(t *testing.T) {
	portBase := allocateWave6PortBase(t)
	payload := wave6PatternBytes(1024*128 + 321) // ~9 blocks at 16 chunks * 1024 bytes
	wantHash := sha256.Sum256(payload)

	var (
		droppedCount   int32
		sawW2DataFlags int32
		lastWindow     int32
	)
	sender, err := NewSender(SenderConfig{
		SessionID:       "wave6-w2-loss",
		GroupAddr:       "127.0.0.1",
		ServerIP:        "127.0.0.1",
		PortBase:        portBase,
		MinReceivers:    1,
		MinWait:         50 * time.Millisecond,
		MaxWait:         3 * time.Second,
		AdaptiveBitrate: true,
		FECParity:       4,
		ChunkSize:       1024,
		BlockChunks:     16,
		AckTimeout:      80 * time.Millisecond,
		MaxBlockRetries: 30,
		OnProgress: func(st SenderStats) {
			atomic.StoreInt32(&lastWindow, int32(st.PipelineWindow))
		},
		DataHook: func(pkt Packet, _ []byte) bool {
			if pkt.Type == PacketData {
				if pkt.Flags&FlagPipelineW2 != 0 {
					atomic.StoreInt32(&sawW2DataFlags, 1)
				}
				// Drop chunk 2 of block 1 and chunk 5 of block 3 deterministically once each.
				if (pkt.BlockID == 1 && pkt.ChunkIdx == 2 && atomic.CompareAndSwapInt32(&droppedCount, 0, 1)) ||
					(pkt.BlockID == 3 && pkt.ChunkIdx == 5 && atomic.CompareAndSwapInt32(&droppedCount, 1, 2)) {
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

	var recvBuf bytes.Buffer
	var wg sync.WaitGroup
	var recvErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		recvErr = ReceiveToWriter(ctx, ReceiverConfig{
			SessionID:      "wave6-w2-loss",
			ClientID:       "rx-w2-1",
			ServerIP:       "127.0.0.1",
			GroupAddr:      "127.0.0.1",
			PortBase:       portBase,
			StartTimeout:   5 * time.Second,
			ReceiveTimeout: 5 * time.Second,
		}, &recvBuf)
	}()

	time.Sleep(40 * time.Millisecond)
	sendErr := sender.SendReader(ctx, bytes.NewReader(payload), int64(len(payload)))
	wg.Wait()

	if sendErr != nil {
		t.Fatalf("SendReader failed: %v", sendErr)
	}
	if recvErr != nil {
		t.Fatalf("ReceiveToWriter failed: %v", recvErr)
	}
	if got := atomic.LoadInt32(&lastWindow); got != 2 {
		t.Fatalf("expected sender PipelineWindow == 2, got %d", got)
	}
	if atomic.LoadInt32(&sawW2DataFlags) == 0 {
		t.Fatal("expected PacketData to carry FlagPipelineW2")
	}
	if atomic.LoadInt32(&droppedCount) != 2 {
		t.Fatalf("expected 2 deterministic drops, got %d", atomic.LoadInt32(&droppedCount))
	}
	if gotHash := sha256.Sum256(recvBuf.Bytes()); gotHash != wantHash {
		t.Fatalf("received payload SHA-256 mismatch (got %d bytes, want %d bytes)", recvBuf.Len(), len(payload))
	}
}

func TestMulticastLegacyReceiverFallsBackToW1(t *testing.T) {
	portBase := allocateWave6PortBase(t)
	payload := wave6PatternBytes(48 * 1024)
	wantHash := sha256.Sum256(payload)

	var (
		lastWindow     int32
		sawW2DataFlags int32
	)
	sender, err := NewSender(SenderConfig{
		SessionID:       "wave6-w1-fallback",
		GroupAddr:       "127.0.0.1",
		ServerIP:        "127.0.0.1",
		PortBase:        portBase,
		MinReceivers:    1,
		MinWait:         50 * time.Millisecond,
		MaxWait:         3 * time.Second,
		FECParity:       -1,
		ChunkSize:       1024,
		BlockChunks:     16,
		AckTimeout:      80 * time.Millisecond,
		MaxBlockRetries: 20,
		OnProgress: func(st SenderStats) {
			atomic.StoreInt32(&lastWindow, int32(st.PipelineWindow))
		},
		DataHook: func(pkt Packet, _ []byte) bool {
			if pkt.Type == PacketData && pkt.Flags&FlagPipelineW2 != 0 {
				atomic.StoreInt32(&sawW2DataFlags, 1)
			}
			return true
		},
	})
	if err != nil {
		t.Fatalf("NewSender: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Minimal legacy receiver that sends PacketJoin WITHOUT FlagPipelineW2.
	dataConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: portBase})
	if err != nil {
		t.Fatalf("ListenUDP data: %v", err)
	}
	defer func() { _ = dataConn.Close() }()

	ctrlDst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: portBase + 1}
	ctrlConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP ctrl: %v", err)
	}
	defer func() { _ = ctrlConn.Close() }()

	sessHash := SessionHash("wave6-w1-fallback")
	clientID := []byte("legacy-rx")
	var wg sync.WaitGroup
	var rxBuf bytes.Buffer
	var rxErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		var enc []byte
		sendCtrl := func(pkt Packet) {
			pkt.SessionHash = sessHash
			var e error
			enc, e = EncodePacket(enc, pkt)
			if e != nil {
				return
			}
			_, _ = ctrlConn.WriteToUDP(enc, ctrlDst)
		}
		// Reply to PacketAnnounce (and retry on 50ms timeout) with legacy JOIN (Flags=0,
		// no FlagPipelineW2) until PacketData arrives, avoiding any startup race on Windows.
		deadline := time.Now().Add(5 * time.Second)
		gotData := false
		buf := make([]byte, HeaderSize+MaxChunkSize+64)
		blockData := make([]byte, 16*1024)
		blockLen := 0
		chunkSize := 1024
		for {
			if !gotData {
				_ = dataConn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			} else {
				_ = dataConn.SetReadDeadline(deadline)
			}
			n, rerr := dataConn.Read(buf)
			if rerr != nil {
				if !gotData && time.Now().Before(deadline) {
					sendCtrl(Packet{Type: PacketJoin, Flags: 0, Payload: clientID})
					continue
				}
				rxErr = rerr
				return
			}
			pkt, derr := DecodePacket(buf[:n])
			if derr != nil || pkt.SessionHash != sessHash {
				continue
			}
			switch pkt.Type {
			case PacketAnnounce:
				sendCtrl(Packet{Type: PacketJoin, Flags: 0, Payload: clientID})
			case PacketData:
				gotData = true
				off := int(pkt.ChunkIdx) * chunkSize
				copy(blockData[off:off+len(pkt.Payload)], pkt.Payload)
				if off+len(pkt.Payload) > blockLen {
					blockLen = off + len(pkt.Payload)
				}
			case PacketBlockEnd:
				rxBuf.Write(blockData[:blockLen])
				blockLen = 0
				sendCtrl(Packet{Type: PacketAck, BlockID: pkt.BlockID, Payload: clientID})
			case PacketEOF:
				sendCtrl(Packet{Type: PacketDone, BlockID: pkt.BlockID, Payload: clientID})
				return
			}
		}
	}()

	sendErr := sender.SendReader(ctx, bytes.NewReader(payload), int64(len(payload)))
	wg.Wait()

	if sendErr != nil {
		t.Fatalf("SendReader failed: %v", sendErr)
	}
	if rxErr != nil {
		t.Fatalf("legacy receiver failed: %v", rxErr)
	}
	if got := atomic.LoadInt32(&lastWindow); got != 1 {
		t.Fatalf("expected W=1 fallback for legacy receiver, got PipelineWindow=%d", got)
	}
	if atomic.LoadInt32(&sawW2DataFlags) != 0 {
		t.Fatal("legacy receiver must not receive FlagPipelineW2 on PacketData")
	}
	if gotHash := sha256.Sum256(rxBuf.Bytes()); gotHash != wantHash {
		t.Fatalf("legacy receiver SHA-256 mismatch (got %d bytes, want %d bytes)", rxBuf.Len(), len(payload))
	}
}
