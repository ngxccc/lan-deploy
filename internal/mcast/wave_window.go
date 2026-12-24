package mcast

import (
	"encoding/binary"
	"time"
)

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
	txDur       time.Duration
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

// waveWindow manages the 1-slot (W=1) or 2-slot (W=2) sliding pipeline of in-flight
// multicast blocks, ACK/NACK generation counters, and peer-eviction recomputation.
type waveWindow struct {
	slots      [2]inFlightBlock
	headIdx    int
	count      int
	maxWindow  int
	peerCapIdx int
}

func newWaveWindow(maxWindow, blockChunks, peerCapIdx int) *waveWindow {
	if maxWindow < 1 {
		maxWindow = 1
	}
	if maxWindow > 2 {
		maxWindow = 2
	}
	initSlot := func() inFlightBlock {
		return inFlightBlock{
			endPayload:  make([]byte, 4),
			ackedGen:    make([]uint32, peerCapIdx),
			respGen:     make([]uint32, peerCapIdx),
			missingMask: make([]byte, bitmaskLen(blockChunks)),
		}
	}
	return &waveWindow{
		slots:      [2]inFlightBlock{initSlot(), initSlot()},
		maxWindow:  maxWindow,
		peerCapIdx: peerCapIdx,
	}
}

func (w *waveWindow) Count() int    { return w.count }
func (w *waveWindow) CanPush() bool { return w.count < w.maxWindow }

func (w *waveWindow) Head() *inFlightBlock {
	if w.count == 0 {
		return nil
	}
	return &w.slots[w.headIdx]
}

// Tail returns the second in-flight block (N+1) when W=2 has two active blocks.
func (w *waveWindow) Tail() *inFlightBlock {
	if w.count < 2 {
		return nil
	}
	tail := &w.slots[(w.headIdx+1)&1]
	if !tail.active {
		return nil
	}
	return tail
}

func (w *waveWindow) FindByBlockID(id uint32) *inFlightBlock {
	for i := range w.slots {
		if w.slots[i].active && w.slots[i].blockID == id {
			return &w.slots[i]
		}
	}
	return nil
}

func (w *waveWindow) ensureGenSlices(b *inFlightBlock, peerCapIdx int) {
	if peerCapIdx > w.peerCapIdx {
		w.peerCapIdx = peerCapIdx
	}
	if len(b.ackedGen) < w.peerCapIdx {
		grown := make([]uint32, w.peerCapIdx)
		copy(grown, b.ackedGen)
		b.ackedGen = grown
	}
	if len(b.respGen) < w.peerCapIdx {
		grown := make([]uint32, w.peerCapIdx)
		copy(grown, b.respGen)
		b.respGen = grown
	}
}

// Push allocates and initializes the next in-flight block slot.
func (w *waveWindow) Push(
	blockID uint32,
	bufSlot int,
	n int,
	chunkSize int,
	parityCount int,
	pipelineW2 bool,
	crc uint32,
	now time.Time,
	peerCapIdx int,
) *inFlightBlock {
	slotIdx := (w.headIdx + w.count) & 1
	b := &w.slots[slotIdx]
	w.ensureGenSlices(b, peerCapIdx)
	b.gen++
	if b.gen == 0 {
		for i := range b.ackedGen {
			b.ackedGen[i] = 0
		}
		b.gen = 1
	}
	b.roundGen = 0
	b.active = true
	b.slot = bufSlot
	b.blockID = blockID
	b.n = n
	b.numChunks = (n + chunkSize - 1) / chunkSize
	b.parityCount = parityCount
	b.flags = SetFECParityFlag(0, parityCount)
	if pipelineW2 {
		b.flags |= FlagPipelineW2
	}
	binary.BigEndian.PutUint32(b.endPayload[:4], crc)
	b.blockStart = now
	b.endSentAt = time.Time{}
	b.txDur = 0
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
	w.count++
	return b
}

// PopHead marks the head slot inactive and advances the ring head.
func (w *waveWindow) PopHead() {
	if w.count == 0 {
		return
	}
	w.slots[w.headIdx].active = false
	w.headIdx = (w.headIdx + 1) & 1
	w.count--
}

func (w *waveWindow) RecomputeAckedCount(b *inFlightBlock, receivers map[string]*receiverPeer) {
	cnt := 0
	for _, p := range receivers {
		if p.idx < len(b.ackedGen) && b.ackedGen[p.idx] == b.gen {
			cnt++
		}
	}
	b.ackedCount = cnt
}

func (w *waveWindow) RecomputeAllAcked(receivers map[string]*receiverPeer, skip *inFlightBlock) {
	for i := range w.slots {
		if w.slots[i].active && &w.slots[i] != skip {
			w.RecomputeAckedCount(&w.slots[i], receivers)
		}
	}
}

// RecordBlockEndSent freezes endSentAt and pure first-pass transmit duration before W=2 tail overlap.
func RecordBlockEndSent(b *inFlightBlock, now time.Time) {
	b.endSentAt = now
	b.txDur = now.Sub(b.blockStart)
}

// RecordAck registers a peer ACK for blockID and returns the first-round RTT sample when applicable
// (Karn's rule: skips samples from retried or timed-out blocks).
func (w *waveWindow) RecordAck(blockID uint32, peerIdx int, now time.Time) (rttSample time.Duration, gotRTT bool, matched bool) {
	target := w.FindByBlockID(blockID)
	if target == nil {
		return 0, false, false
	}
	if target.round == 0 && !target.hadTimeout && !target.gotRTT && !target.endSentAt.IsZero() {
		target.blockRTT = now.Sub(target.endSentAt)
		target.gotRTT = true
		rttSample = target.blockRTT
		gotRTT = true
	}
	if peerIdx < len(target.ackedGen) && target.ackedGen[peerIdx] != target.gen {
		target.ackedGen[peerIdx] = target.gen
		target.ackedCount++
	}
	if target == w.Head() && peerIdx < len(target.respGen) {
		target.respGen[peerIdx] = target.roundGen
	}
	return rttSample, gotRTT, true
}

// RecordNack merges a peer's missing-chunk bitmask into the matching in-flight slot.
func (w *waveWindow) RecordNack(blockID uint32, peerIdx int, mask []byte) bool {
	target := w.FindByBlockID(blockID)
	if target == nil {
		return false
	}
	if target == w.Head() && peerIdx < len(target.respGen) {
		target.respGen[peerIdx] = target.roundGen
	}
	mergeBitmask(target.missingMask[:bitmaskLen(target.numChunks)], mask)
	return true
}

// NextRound advances head's response generation counter for a new ACK/NACK collection round.
func (w *waveWindow) NextRound(head *inFlightBlock) {
	head.roundGen++
	if head.roundGen == 0 {
		for i := range head.respGen {
			head.respGen[i] = 0
		}
		head.roundGen = 1
	}
}

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}
