package server

import (
	"fmt"
	"math"
	"time"
)

const (
	admissionEWMAAlpha       = 0.25
	admissionPeakDecayPerSec = 0.995
	admissionCollapseRatio   = 0.72
	admissionMinTransferAge  = 5 * time.Second
	admissionMinAdmitSpacing = 3 * time.Second
	admissionRecoveryStable  = 20 * time.Second
)

// dualResourceController tracks aggregate unicast throughput (EWMA + decayed peak)
// to detect HDD seek-thrashing collapse at higher concurrency and pace admissions.
type dualResourceController struct {
	ewmaTotalMBps float64
	peakTotalMBps float64
	peakAtActive  int
	effectiveMax  int
	lastAdmitAt   time.Time
	lastSampleAt  time.Time
	stableSince   time.Time
	collapsed     bool
}

func (c *dualResourceController) ensureInit(maxConc int) int {
	if maxConc < 1 {
		maxConc = 1
	}
	if c.effectiveMax < 1 {
		c.effectiveMax = maxConc
	} else if c.effectiveMax > maxConc {
		c.effectiveMax = maxConc
	}
	return maxConc
}

// observe records a live throughput sample from actively transferring clients
// (SpeedMBps > 0 and elapsed >= admissionMinTransferAge). Zero-MB/s format phases
// are ignored so they never trigger a false HDD collapse.
func (c *dualResourceController) observe(now time.Time, active, transferring int, totalMBps float64, maxConc int) {
	maxConc = c.ensureInit(maxConc)
	if transferring <= 0 || totalMBps <= 0 {
		if c.lastSampleAt.IsZero() {
			c.lastSampleAt = now
		}
		return
	}

	if !c.lastSampleAt.IsZero() && now.After(c.lastSampleAt) && c.peakTotalMBps > 0 {
		dt := now.Sub(c.lastSampleAt).Seconds()
		c.peakTotalMBps *= math.Pow(admissionPeakDecayPerSec, dt)
	}
	c.lastSampleAt = now

	if c.ewmaTotalMBps <= 0 {
		c.ewmaTotalMBps = totalMBps
	} else {
		c.ewmaTotalMBps = admissionEWMAAlpha*totalMBps + (1.0-admissionEWMAAlpha)*c.ewmaTotalMBps
	}

	if c.ewmaTotalMBps >= c.peakTotalMBps {
		c.peakTotalMBps = c.ewmaTotalMBps
		if c.peakAtActive == 0 || active <= c.peakAtActive {
			c.peakAtActive = active
		} else if c.ewmaTotalMBps >= c.peakTotalMBps {
			c.peakAtActive = active
		}
		if c.stableSince.IsZero() {
			c.stableSince = now
		}
	}

	// HDD collapse detector: throughput fell below 72% of peak after raising concurrency above peakAtActive.
	if active >= 2 &&
		transferring >= 1 &&
		c.peakAtActive > 0 &&
		active > c.peakAtActive &&
		c.peakTotalMBps > 0 &&
		c.ewmaTotalMBps < admissionCollapseRatio*c.peakTotalMBps &&
		(!c.collapsed || active > c.effectiveMax) {
		target := active - 1
		if target < 1 {
			target = 1
		}
		if target < c.effectiveMax {
			c.effectiveMax = target
		}
		c.collapsed = true
		c.stableSince = now
		return
	}

	// Recovery: increase effectiveMax by +1 after 20s of stability.
	if c.effectiveMax < maxConc {
		if c.stableSince.IsZero() {
			c.stableSince = now
		} else if now.Sub(c.stableSince) >= admissionRecoveryStable &&
			(c.peakTotalMBps <= 0 || c.ewmaTotalMBps >= admissionCollapseRatio*c.peakTotalMBps) {
			c.effectiveMax++
			c.stableSince = now
			if c.effectiveMax >= maxConc {
				c.collapsed = false
			}
		}
	} else {
		c.collapsed = false
	}
}

func (c *dualResourceController) recordAdmit(now time.Time) {
	c.lastAdmitAt = now
}

func (c *dualResourceController) shouldThrottle(now time.Time, active, maxConc int, enforceSpacing bool) (bool, string) {
	maxConc = c.ensureInit(maxConc)
	// Hard floor: always allow at least 1 active client so the queue never deadlocks.
	if active < 1 {
		return false, ""
	}
	if active >= c.effectiveMax && c.effectiveMax < maxConc {
		return true, fmt.Sprintf("Tạm giữ slot mới: phát hiện sụt giảm băng thông HDD (giới hạn %d/%d máy, EWMA %.1f / đỉnh %.1f MB/s)",
			c.effectiveMax, maxConc, c.ewmaTotalMBps, c.peakTotalMBps)
	}
	if (enforceSpacing || c.collapsed) && !c.lastAdmitAt.IsZero() && now.Sub(c.lastAdmitAt) < admissionMinAdmitSpacing {
		return true, fmt.Sprintf("Tạm giữ slot mới: giãn cách cấp phát %ds để ổn định ổ cứng & mạng", int(admissionMinAdmitSpacing.Seconds()))
	}
	return false, ""
}
