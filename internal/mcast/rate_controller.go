package mcast

import "time"

// rateController encapsulates the multicast sender's RFC 6298 RTT/RTO estimator,
// BBR-style min-RTT + delivery-rate bitrate controller, and adaptive block-boundary
// XOR FEC controller so pacing decisions can be unit-tested independently of UDP I/O.
type rateController struct {
	adaptive     bool
	fecEnabled   bool
	minRateBytes int64
	ceilingBytes int64
	curRateBytes int64

	minRTT       time.Duration
	minRTTAt     time.Time
	srtt         time.Duration
	rttvar       time.Duration
	hasRTT       bool
	ackTimeout   time.Duration
	minRTTWindow time.Duration

	cleanBlocks    int
	lossEWMA       float64
	consecTimeouts int
	fecCtrl        *fecController
	fecParity      int
	fecFlags       uint16
}

type blockControlOutcome struct {
	RateChanged bool
	NewRate     int64
	BackoffLog  bool
	RetPct      float64
	RTTRatio    float64
	FECChanged  bool
	OldParity   int
	NewParity   int
	LossEWMA    float64
}

func newRateController(cfg SenderConfig, curRateBytes, minRateBytes, ceilingBytes int64, fecCtrl *fecController) *rateController {
	parity := 0
	if fecCtrl != nil {
		parity = fecCtrl.Parity()
	}
	return &rateController{
		adaptive:     cfg.AdaptiveBitrate,
		fecEnabled:   cfg.FECParity > 0 || cfg.AdaptiveBitrate,
		minRateBytes: minRateBytes,
		ceilingBytes: ceilingBytes,
		curRateBytes: curRateBytes,
		ackTimeout:   cfg.AckTimeout,
		minRTTWindow: 10 * time.Second,
		fecCtrl:      fecCtrl,
		fecParity:    parity,
		fecFlags:     SetFECParityFlag(0, parity),
	}
}

// RecordRTT updates the RFC 6298 SRTT/RTTVAR estimator, the 10-second min-RTT window,
// and the dynamic ACK timeout when adaptive bitrate is enabled.
func (c *rateController) RecordRTT(sample time.Duration, now time.Time) {
	if sample <= 0 {
		return
	}
	if !c.hasRTT {
		c.hasRTT = true
		c.srtt = sample
		c.rttvar = sample / 2
		c.minRTT = sample
		c.minRTTAt = now
	} else {
		diff := sample - c.srtt
		if diff < 0 {
			diff = -diff
		}
		c.rttvar = (3*c.rttvar + diff) / 4
		c.srtt = (7*c.srtt + sample) / 8
		if sample < c.minRTT || now.Sub(c.minRTTAt) > c.minRTTWindow {
			c.minRTT = sample
			c.minRTTAt = now
		}
	}
	if c.adaptive {
		dyn := 3*c.srtt + 4*c.rttvar
		if dyn < 20*time.Millisecond {
			dyn = 20 * time.Millisecond
		}
		if dyn > 120*time.Millisecond {
			dyn = 120 * time.Millisecond
		}
		c.ackTimeout = dyn
	}
}

func (c *rateController) AckTimeout() time.Duration { return c.ackTimeout }
func (c *rateController) CurRateBytes() int64       { return c.curRateBytes }
func (c *rateController) CeilingBytes() int64       { return c.ceilingBytes }
func (c *rateController) FECParity() int {
	if c.fecCtrl != nil {
		return c.fecCtrl.Parity()
	}
	return c.fecParity
}
func (c *rateController) FECFlags() uint16 { return c.fecFlags }

// OnBlockComplete updates adaptive XOR FEC and BBR pacing at a completed block boundary.
func (c *rateController) OnBlockComplete(
	blockBytes int,
	numChunks int,
	parityCount int,
	retrans int64,
	hadTimeout bool,
	blockDur time.Duration,
	blockRTT time.Duration,
	gotRTT bool,
) blockControlOutcome {
	var out blockControlOutcome
	out.OldParity = parityCount
	out.NewParity = c.fecParity

	if c.fecEnabled && c.fecCtrl != nil {
		newParity, changed := c.fecCtrl.RecordBlock(retrans, numChunks, hadTimeout)
		c.fecParity = newParity
		c.fecFlags = SetFECParityFlag(0, newParity)
		out.FECChanged = changed
		out.NewParity = newParity
		out.LossEWMA = c.fecCtrl.LossEWMA()
	}

	if !c.adaptive || numChunks <= 0 {
		return out
	}

	var deliveryRate int64
	if !hadTimeout && retrans == 0 && blockDur > 0 {
		deliveryRate = int64(float64(blockBytes) / blockDur.Seconds())
	}
	blockLoss := float64(retrans) / float64(numChunks)
	c.lossEWMA = 0.8*c.lossEWMA + 0.2*blockLoss
	blockRetPct := blockLoss * 100.0
	rttRatio := 1.0
	if c.hasRTT && c.minRTT > 0 && gotRTT {
		rttRatio = float64(blockRTT) / float64(c.minRTT)
	}
	out.RetPct = blockRetPct
	out.RTTRatio = rttRatio
	if out.LossEWMA == 0 {
		out.LossEWMA = c.lossEWMA
	}

	if hadTimeout && retrans == 0 {
		c.consecTimeouts++
	} else {
		c.consecTimeouts = 0
	}

	if c.lossEWMA > 0.05 || blockRetPct > 10.0 || c.consecTimeouts >= 3 {
		c.cleanBlocks = 0
		if c.consecTimeouts >= 3 {
			c.consecTimeouts = 0
		}
		nextRate := int64(float64(c.curRateBytes) * 0.90)
		if nextRate < c.minRateBytes {
			nextRate = c.minRateBytes
		}
		if nextRate != c.curRateBytes {
			c.curRateBytes = nextRate
			out.RateChanged = true
			out.NewRate = nextRate
			out.BackoffLog = true
		}
	} else if c.lossEWMA > 0.02 && rttRatio > 1.5 {
		c.cleanBlocks = 0
		nextRate := int64(float64(c.curRateBytes) * 0.95)
		if nextRate < c.minRateBytes {
			nextRate = c.minRateBytes
		}
		if nextRate != c.curRateBytes {
			c.curRateBytes = nextRate
			out.RateChanged = true
			out.NewRate = nextRate
		}
	} else if blockRetPct <= 2.0 && rttRatio <= 1.35 && !hadTimeout {
		c.cleanBlocks++
		if c.cleanBlocks >= 4 && c.curRateBytes < c.ceilingBytes {
			c.cleanBlocks = 0
			nextRate := (c.curRateBytes * 105) / 100
			if deliveryRate > 0 && retrans == 0 {
				probeTarget := int64(float64(deliveryRate) * 1.10)
				if probeTarget > nextRate {
					nextRate = probeTarget
				}
			}
			if nextRate <= c.curRateBytes {
				nextRate = c.curRateBytes + 256*1024
			}
			if nextRate > c.ceilingBytes {
				nextRate = c.ceilingBytes
			}
			c.curRateBytes = nextRate
			out.RateChanged = true
			out.NewRate = nextRate
		}
	}
	return out
}
