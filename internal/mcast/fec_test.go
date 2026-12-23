package mcast

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestFECBurstLossRecovery(t *testing.T) {
	const (
		chunkSize   = DefaultChunkSize
		blockChunks = DefaultBlockChunks
		parity      = DefaultFECParity
	)
	// Include a partial final chunk to verify exact length recovery.
	totalLen := (blockChunks-1)*chunkSize + 731
	orig := make([]byte, totalLen)
	if _, err := rand.Read(orig); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	numChunks := (totalLen + chunkSize - 1) / chunkSize

	enc := newFECEncoder(parity, chunkSize)
	for ci := 0; ci < numChunks; ci++ {
		off := ci * chunkSize
		end := off + chunkSize
		if end > totalLen {
			end = totalLen
		}
		enc.AddChunk(ci, orig[off:end])
	}

	starts := []int{0, 13, 64, numChunks - parity}
	for dropLen := 1; dropLen <= parity; dropLen++ {
		for _, start := range starts {
			if start+dropLen > numChunks {
				start = numChunks - dropLen
			}
			blockData := make([]byte, blockChunks*chunkSize)
			received := make([]bool, blockChunks)
			chunkLens := make([]int, blockChunks)

			for ci := 0; ci < numChunks; ci++ {
				if ci >= start && ci < start+dropLen {
					continue
				}
				off := ci * chunkSize
				end := off + chunkSize
				if end > totalLen {
					end = totalLen
				}
				copy(blockData[off:end], orig[off:end])
				chunkLens[ci] = end - off
				received[ci] = true
			}

			dec := newFECDecoder(parity, chunkSize)
			for s := 0; s < parity; s++ {
				if p := enc.Parity(s); p != nil {
					dec.AddParity(s, p)
				}
			}

			recovered := dec.Recover(blockData, received, chunkLens, numChunks)
			if recovered != dropLen {
				t.Fatalf("dropLen=%d start=%d: recovered=%d, want %d", dropLen, start, recovered, dropLen)
			}

			var assembledLen int
			for ci := 0; ci < numChunks; ci++ {
				if !received[ci] {
					t.Fatalf("dropLen=%d start=%d: chunk %d still missing", dropLen, start, ci)
				}
				if ci < numChunks-1 && chunkLens[ci] != chunkSize {
					t.Fatalf("dropLen=%d start=%d: chunk %d len=%d, want %d", dropLen, start, ci, chunkLens[ci], chunkSize)
				}
				assembledLen += chunkLens[ci]
			}
			if assembledLen != totalLen {
				t.Fatalf("dropLen=%d start=%d: assembledLen=%d, want %d", dropLen, start, assembledLen, totalLen)
			}
			if !bytes.Equal(blockData[:assembledLen], orig) {
				t.Fatalf("dropLen=%d start=%d: recovered bytes differ from original", dropLen, start)
			}
		}
	}
}

func BenchmarkXORFEC(b *testing.B) {
	const (
		chunkSize   = DefaultChunkSize
		blockChunks = DefaultBlockChunks
		parity      = DefaultFECParity
	)
	orig := make([]byte, blockChunks*chunkSize)
	for i := range orig {
		orig[i] = byte(i*31 + 7)
	}
	enc := newFECEncoder(parity, chunkSize)
	dec := newFECDecoder(parity, chunkSize)
	recvBuf := make([]byte, len(orig))
	received := make([]bool, blockChunks)
	chunkLens := make([]int, blockChunks)

	b.SetBytes(int64(len(orig)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		enc.Reset(parity, chunkSize)
		for ci := 0; ci < blockChunks; ci++ {
			off := ci * chunkSize
			enc.AddChunk(ci, orig[off:off+chunkSize])
		}

		copy(recvBuf, orig)
		for ci := 0; ci < blockChunks; ci++ {
			received[ci] = ci < 16 || ci >= 16+parity
			chunkLens[ci] = chunkSize
		}
		dec.Reset(parity, chunkSize)
		for s := 0; s < parity; s++ {
			dec.AddParity(s, enc.Parity(s))
		}
		if rec := dec.Recover(recvBuf, received, chunkLens, blockChunks); rec != parity {
			b.Fatalf("recovered=%d, want %d", rec, parity)
		}
	}
}

func TestFECBurstLossEndToEnd(t *testing.T) {
	for dropLen := 1; dropLen <= DefaultFECParity; dropLen++ {
		dropLen := dropLen
		t.Run(fmt.Sprintf("Drop%d", dropLen), func(t *testing.T) {
			portBase := allocateEvenPortPair(t)
			serverIP, groupAddr, ifaceName, _ := resolveTestTransport(t, portBase)
			sessionID := fmt.Sprintf("fec-burst-%d-%d", dropLen, time.Now().UnixNano())

			// 3 blocks so double-buffer reader exercises multiple blocks + short final chunk.
			payloadSize := 2*DefaultBlockChunks*DefaultChunkSize + 37*DefaultChunkSize + 512
			payload := make([]byte, payloadSize)
			if _, err := rand.Read(payload); err != nil {
				t.Fatalf("rand.Read: %v", err)
			}
			wantSHA := sha256.Sum256(payload)

			var (
				dropMu  sync.Mutex
				dropped int
			)
			sender, err := NewSender(SenderConfig{
				SessionID:       sessionID,
				ServerIP:        serverIP,
				GroupAddr:       groupAddr,
				InterfaceName:   ifaceName,
				PortBase:        portBase,
				MinReceivers:    1,
				MinWait:         150 * time.Millisecond,
				MaxWait:         5 * time.Second,
				MaxBitrate:      "200m",
				AdaptiveBitrate: true,
				FECParity:       DefaultFECParity,
				AckTimeout:      120 * time.Millisecond,
				DataHook: func(pkt Packet, raw []byte) bool {
					if pkt.Type == PacketData && pkt.BlockID == 1 {
						ci := int(pkt.ChunkIdx)
						if ci >= 10 && ci < 10+dropLen {
							dropMu.Lock()
							dropped++
							dropMu.Unlock()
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

			var (
				rxBuf   bytes.Buffer
				rxStats ReceiverStats
				rxErrCh = make(chan error, 1)
				txErrCh = make(chan error, 1)
			)

			go func() {
				txErrCh <- sender.SendReader(ctx, bytes.NewReader(payload), int64(len(payload)))
			}()
			go func() {
				rxErrCh <- ReceiveToWriter(ctx, ReceiverConfig{
					SessionID:      sessionID,
					ClientID:       "fec-rx-1",
					ServerIP:       serverIP,
					GroupAddr:      groupAddr,
					PortBase:       portBase,
					InterfaceName:  ifaceName,
					StartTimeout:   5 * time.Second,
					ReceiveTimeout: 5 * time.Second,
					OnStats: func(st ReceiverStats) {
						rxStats = st
					},
				}, &rxBuf)
			}()

			if txErr := <-txErrCh; txErr != nil {
				t.Fatalf("sender failed: %v", txErr)
			}
			if rxErr := <-rxErrCh; rxErr != nil {
				t.Fatalf("receiver failed: %v", rxErr)
			}

			dropMu.Lock()
			gotDropped := dropped
			dropMu.Unlock()
			if gotDropped != dropLen {
				t.Fatalf("expected %d dropped PacketData chunks, got %d", dropLen, gotDropped)
			}
			if rxStats.NackChunks != 0 {
				t.Fatalf("expected 0 NACKs with FEC parity=%d and burst drop=%d, got %d",
					DefaultFECParity, dropLen, rxStats.NackChunks)
			}
			gotSHA := sha256.Sum256(rxBuf.Bytes())
			if gotSHA != wantSHA {
				t.Fatalf("SHA-256 mismatch: got %x, want %x", gotSHA, wantSHA)
			}
		})
	}
}
