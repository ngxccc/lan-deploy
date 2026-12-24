package mcast

import "encoding/binary"

const fecLengthHeaderSize = 2

// xorBytes XORs src into dst word-wise using uint64 chunks for pure-Go throughput.
// It operates over min(len(dst), len(src)) bytes.
func xorBytes(dst, src []byte) {
	n := len(dst)
	if len(src) < n {
		n = len(src)
	}
	i := 0
	for ; i+8 <= n; i += 8 {
		d := binary.LittleEndian.Uint64(dst[i : i+8])
		s := binary.LittleEndian.Uint64(src[i : i+8])
		binary.LittleEndian.PutUint64(dst[i:i+8], d^s)
	}
	for ; i < n; i++ {
		dst[i] ^= src[i]
	}
}

// fecEncoder computes M interleaved XOR parity stripes across a multicast block.
// Each stripe covers chunk indices ci where ci % M == stripe, tolerating up to M
// consecutive burst packet drops per block with zero NACKs.
type fecEncoder struct {
	parityCount int
	chunkSize   int
	stripes     [][]byte
	stripeLens  []uint16
	stripeUsed  []bool
	outLens     []int
}

func newFECEncoder(parityCount, chunkSize int) *fecEncoder {
	e := &fecEncoder{}
	e.Reset(parityCount, chunkSize)
	return e
}

// Reset prepares the encoder for a new block with parityCount stripes and max chunkSize bytes.
func (e *fecEncoder) Reset(parityCount, chunkSize int) {
	if parityCount <= 0 {
		e.parityCount = 0
		return
	}
	if parityCount > MaxFECParity {
		parityCount = MaxFECParity
	}
	e.parityCount = parityCount
	e.chunkSize = chunkSize
	needBuf := fecLengthHeaderSize + chunkSize

	if cap(e.stripes) < parityCount {
		e.stripes = make([][]byte, parityCount)
		e.stripeLens = make([]uint16, parityCount)
		e.stripeUsed = make([]bool, parityCount)
		e.outLens = make([]int, parityCount)
	} else {
		e.stripes = e.stripes[:parityCount]
		e.stripeLens = e.stripeLens[:parityCount]
		e.stripeUsed = e.stripeUsed[:parityCount]
		e.outLens = e.outLens[:parityCount]
	}

	for s := 0; s < parityCount; s++ {
		if cap(e.stripes[s]) < needBuf {
			e.stripes[s] = make([]byte, needBuf)
		} else {
			buf := e.stripes[s][:needBuf]
			for i := range buf {
				buf[i] = 0
			}
			e.stripes[s] = buf
		}
		e.stripeLens[s] = 0
		e.stripeUsed[s] = false
		e.outLens[s] = 0
	}
}

// AddChunk XORs chunkIdx's payload and length into its interleaved parity stripe.
func (e *fecEncoder) AddChunk(chunkIdx int, data []byte) {
	if e.parityCount <= 0 || chunkIdx < 0 || len(data) > e.chunkSize {
		return
	}
	s := chunkIdx % e.parityCount
	buf := e.stripes[s][fecLengthHeaderSize : fecLengthHeaderSize+len(data)]
	xorBytes(buf, data)
	e.stripeLens[s] ^= uint16(len(data))
	e.stripeUsed[s] = true
	if len(data) > e.outLens[s] {
		e.outLens[s] = len(data)
	}
}

// Parity returns the wire payload for stripe (2-byte XORed length header followed by parity data),
// or nil if no chunks were added to that stripe.
func (e *fecEncoder) Parity(stripe int) []byte {
	if e.parityCount <= 0 || stripe < 0 || stripe >= e.parityCount || !e.stripeUsed[stripe] {
		return nil
	}
	binary.BigEndian.PutUint16(e.stripes[stripe][:fecLengthHeaderSize], e.stripeLens[stripe])
	return e.stripes[stripe][:fecLengthHeaderSize+e.outLens[stripe]]
}

// fecDecoder reconstructs up to one missing chunk per interleaved stripe using received parity packets.
type fecDecoder struct {
	parityCount int
	chunkSize   int
	stripes     [][]byte
	stripeLens  []int
	hasStripe   []bool
}

func newFECDecoder(parityCount, chunkSize int) *fecDecoder {
	d := &fecDecoder{}
	d.Reset(parityCount, chunkSize)
	return d
}

// Reset clears stored parity state for the next block.
func (d *fecDecoder) Reset(parityCount, chunkSize int) {
	if parityCount <= 0 {
		for s := range d.hasStripe {
			d.hasStripe[s] = false
			d.stripeLens[s] = 0
		}
		d.parityCount = 0
		return
	}
	if parityCount > MaxFECParity {
		parityCount = MaxFECParity
	}
	d.parityCount = parityCount
	d.chunkSize = chunkSize
	needBuf := fecLengthHeaderSize + chunkSize

	if cap(d.stripes) < parityCount {
		d.stripes = make([][]byte, parityCount)
		d.stripeLens = make([]int, parityCount)
		d.hasStripe = make([]bool, parityCount)
	} else {
		d.stripes = d.stripes[:parityCount]
		d.stripeLens = d.stripeLens[:parityCount]
		d.hasStripe = d.hasStripe[:parityCount]
	}

	for s := 0; s < parityCount; s++ {
		if cap(d.stripes[s]) < needBuf {
			d.stripes[s] = make([]byte, needBuf)
		} else {
			d.stripes[s] = d.stripes[s][:needBuf]
		}
		d.stripeLens[s] = 0
		d.hasStripe[s] = false
	}
}

// SetParityCount updates the active parity stripe count while preserving any already-received
// parity payloads. Callers should update parity counts at block boundaries whenever possible.
func (d *fecDecoder) SetParityCount(parityCount, chunkSize int) {
	if parityCount <= 0 {
		return
	}
	if parityCount > MaxFECParity {
		parityCount = MaxFECParity
	}
	if d.parityCount == parityCount && d.chunkSize == chunkSize {
		return
	}
	if chunkSize > d.chunkSize {
		d.chunkSize = chunkSize
	}
	oldCount := d.parityCount
	needBuf := fecLengthHeaderSize + d.chunkSize
	if parityCount > oldCount {
		if cap(d.stripes) < parityCount {
			newStripes := make([][]byte, parityCount)
			newLens := make([]int, parityCount)
			newHas := make([]bool, parityCount)
			copy(newStripes, d.stripes[:oldCount])
			copy(newLens, d.stripeLens[:oldCount])
			copy(newHas, d.hasStripe[:oldCount])
			d.stripes = newStripes
			d.stripeLens = newLens
			d.hasStripe = newHas
		} else {
			d.stripes = d.stripes[:parityCount]
			d.stripeLens = d.stripeLens[:parityCount]
			d.hasStripe = d.hasStripe[:parityCount]
		}
		for s := oldCount; s < parityCount; s++ {
			if cap(d.stripes[s]) < needBuf {
				d.stripes[s] = make([]byte, needBuf)
			} else {
				d.stripes[s] = d.stripes[s][:needBuf]
			}
			d.stripeLens[s] = 0
			d.hasStripe[s] = false
		}
	} else if parityCount < oldCount {
		d.stripes = d.stripes[:parityCount]
		d.stripeLens = d.stripeLens[:parityCount]
		d.hasStripe = d.hasStripe[:parityCount]
	}
	d.parityCount = parityCount
}

// AdaptiveFECCooldown is the number of consecutive clean blocks required before
// stepping down XOR FEC parity (16 -> 8 -> 4 -> 0).
const AdaptiveFECCooldown = 16

var adaptiveFECSteps = [...]int{0, 4, 8, 16}

// fecController adapts block-boundary XOR FEC parity (M in {0, 4, 8, 16}) using an EWMA
// loss estimate with immediate step-up on loss/NACK/timeout and cooldown hysteresis on step-down.
type fecController struct {
	levelIdx    int
	cleanBlocks int
	lossEWMA    float64
}

func newFECController(initialParity int) *fecController {
	idx := 0
	for i, step := range adaptiveFECSteps {
		if initialParity >= step {
			idx = i
		}
	}
	return &fecController{levelIdx: idx}
}

// Parity returns the current active parity stripe count for the next block boundary.
func (c *fecController) Parity() int {
	return adaptiveFECSteps[c.levelIdx]
}

// LossEWMA returns the current exponentially weighted moving average block loss ratio.
func (c *fecController) LossEWMA() float64 {
	return c.lossEWMA
}

// RecordBlock updates the EWMA loss controller after a completed block.
// Parity steps up only on sustained (>2% EWMA) or heavy (>5% block) data loss rather than
// single random chunk drops or pure control-packet timeouts.
// After AdaptiveFECCooldown consecutive clean blocks, parity steps down (16 -> 8 -> 4 -> 0).
func (c *fecController) RecordBlock(retransmits int64, numChunks int, hadTimeout bool) (newParity int, changed bool) {
	sample := 0.0
	if numChunks > 0 && retransmits > 0 {
		sample = float64(retransmits) / float64(numChunks)
	}
	c.lossEWMA = 0.7*c.lossEWMA + 0.3*sample

	if retransmits > 0 && (c.lossEWMA > 0.02 || sample > 0.05) {
		c.cleanBlocks = 0
		if c.levelIdx < len(adaptiveFECSteps)-1 {
			c.levelIdx++
			changed = true
		}
	} else if retransmits == 0 && !hadTimeout {
		c.cleanBlocks++
		if c.cleanBlocks >= AdaptiveFECCooldown && c.levelIdx > 0 {
			c.cleanBlocks = 0
			c.levelIdx--
			changed = true
		}
	}
	return adaptiveFECSteps[c.levelIdx], changed
}

// AddParity stores a received PacketFEC payload for the given stripe index.
func (d *fecDecoder) AddParity(stripe int, payload []byte) {
	if stripe < 0 || stripe >= MaxFECParity || len(payload) < fecLengthHeaderSize {
		return
	}
	if d.parityCount <= stripe {
		// Dynamically grow parity table if a receiver learned parity count from PacketFEC.
		oldCount := d.parityCount
		newCount := stripe + 1
		if newCount > MaxFECParity {
			newCount = MaxFECParity
		}
		needBuf := fecLengthHeaderSize + d.chunkSize
		if len(payload) > needBuf {
			needBuf = len(payload)
		}
		for cap(d.stripes) < newCount {
			d.stripes = append(d.stripes, nil)
			d.stripeLens = append(d.stripeLens, 0)
			d.hasStripe = append(d.hasStripe, false)
		}
		d.stripes = d.stripes[:newCount]
		d.stripeLens = d.stripeLens[:newCount]
		d.hasStripe = d.hasStripe[:newCount]
		for s := oldCount; s < newCount; s++ {
			if cap(d.stripes[s]) < needBuf {
				d.stripes[s] = make([]byte, needBuf)
			} else {
				d.stripes[s] = d.stripes[s][:needBuf]
			}
			d.stripeLens[s] = 0
			d.hasStripe[s] = false
		}
		d.parityCount = newCount
	}
	if cap(d.stripes[stripe]) < len(payload) {
		d.stripes[stripe] = make([]byte, len(payload))
	} else {
		d.stripes[stripe] = d.stripes[stripe][:len(payload)]
	}
	copy(d.stripes[stripe], payload)
	d.stripeLens[stripe] = len(payload)
	d.hasStripe[stripe] = true
}

// Recover reconstructs any single missing chunk per parity stripe directly into blockData,
// updating received and chunkLens in place. Returns the number of chunks recovered.
func (d *fecDecoder) Recover(blockData []byte, received []bool, chunkLens []int, numChunks int) int {
	return d.RecoverMark(blockData, received, chunkLens, nil, numChunks)
}

// RecoverMark is identical to Recover and also marks recovered chunk indices in fecRecovered
// when non-nil so CRC mismatch handling can invalidate only parity-reconstructed chunks first.
func (d *fecDecoder) RecoverMark(blockData []byte, received []bool, chunkLens []int, fecRecovered []bool, numChunks int) int {
	if d.parityCount <= 0 || numChunks <= 0 {
		return 0
	}
	recovered := 0
	limit := d.parityCount
	if numChunks < limit {
		limit = numChunks
	}
	for s := 0; s < limit; s++ {
		if !d.hasStripe[s] || d.stripeLens[s] < fecLengthHeaderSize {
			continue
		}
		missingCount := 0
		missingIdx := -1
		for ci := s; ci < numChunks; ci += d.parityCount {
			if !received[ci] {
				missingCount++
				missingIdx = ci
				if missingCount > 1 {
					break
				}
			}
		}
		if missingCount != 1 {
			continue
		}

		// Recover exact chunk length using the XORed length header.
		xorLen := binary.BigEndian.Uint16(d.stripes[s][:fecLengthHeaderSize])
		for ci := s; ci < numChunks; ci += d.parityCount {
			if ci == missingIdx {
				continue
			}
			xorLen ^= uint16(chunkLens[ci])
		}
		origLen := int(xorLen)
		if origLen < 0 || origLen > d.chunkSize {
			continue
		}
		off := missingIdx * d.chunkSize
		if off+origLen > len(blockData) {
			continue
		}

		dst := blockData[off : off+origLen]
		parityData := d.stripes[s][fecLengthHeaderSize:d.stripeLens[s]]
		if len(parityData) >= origLen {
			copy(dst, parityData[:origLen])
		} else {
			copy(dst, parityData)
			for i := len(parityData); i < origLen; i++ {
				dst[i] = 0
			}
		}
		for ci := s; ci < numChunks; ci += d.parityCount {
			if ci == missingIdx {
				continue
			}
			cOff := ci * d.chunkSize
			cLen := chunkLens[ci]
			if cLen <= 0 || cOff+cLen > len(blockData) {
				continue
			}
			xorBytes(dst, blockData[cOff:cOff+cLen])
		}

		chunkLens[missingIdx] = origLen
		received[missingIdx] = true
		if missingIdx < len(fecRecovered) {
			fecRecovered[missingIdx] = true
		}
		recovered++
	}
	return recovered
}
