package mcast

import "sort"

const (
	stragglerEWMAAlpha    = 0.25
	stragglerLossDelta    = 0.08
	stragglerMinLoss      = 0.05
	stragglerConsecBlocks = 8
	stragglerMaxHealthy   = 0.02
)

func cohortMedianEWMA(receivers map[string]*receiverPeer) float64 {
	if len(receivers) == 0 {
		return 0
	}
	vals := make([]float64, 0, len(receivers))
	for _, p := range receivers {
		vals = append(vals, p.nackEWMA)
	}
	sort.Float64s(vals)
	mid := len(vals) / 2
	if len(vals)%2 == 1 {
		return vals[mid]
	}
	return (vals[mid-1] + vals[mid]) / 2.0
}

// updatePeerStragglerStats updates per-peer NACK EWMA at block completion and returns
// outlier peer IDs eligible for eviction (never more than half the fleet in one block,
// and never evicting the last remaining peer).
func updatePeerStragglerStats(receivers map[string]*receiverPeer, numChunks int) (outliers []string, cohortMedian float64) {
	if numChunks <= 0 {
		return nil, 0
	}
	for _, p := range receivers {
		sample := float64(p.blockNacks) / float64(numChunks)
		if sample > 1.0 {
			sample = 1.0
		}
		p.nackEWMA = (1.0-stragglerEWMAAlpha)*p.nackEWMA + stragglerEWMAAlpha*sample
		p.blockNacks = 0
	}
	cohortMedian = cohortMedianEWMA(receivers)
	if len(receivers) < 2 {
		return nil, cohortMedian
	}

	// With exactly 2 peers, only isolate an outlier if the other peer is clearly healthy,
	// and compare against that healthy baseline (not the midpoint, which hides a bad peer).
	baseline := cohortMedian
	if len(receivers) == 2 {
		healthyCount := 0
		minEWMA := 1.0
		for _, p := range receivers {
			if p.nackEWMA < minEWMA {
				minEWMA = p.nackEWMA
			}
			if p.nackEWMA <= stragglerMaxHealthy {
				healthyCount++
			}
		}
		if healthyCount != 1 {
			return nil, cohortMedian
		}
		baseline = minEWMA
	}

	maxEvict := len(receivers) / 2
	if maxEvict < 1 {
		maxEvict = 1
	}
	for id, p := range receivers {
		threshold := baseline + stragglerLossDelta
		if threshold < stragglerMinLoss {
			threshold = stragglerMinLoss
		}
		if len(receivers) == 2 && p.nackEWMA <= stragglerMaxHealthy {
			p.badBlocks = 0
			continue
		}
		if p.nackEWMA > threshold {
			p.badBlocks++
		} else if p.badBlocks > 0 {
			p.badBlocks--
		}
		if p.badBlocks >= stragglerConsecBlocks {
			outliers = append(outliers, id)
		}
	}
	sort.Strings(outliers)
	if len(outliers) > maxEvict {
		outliers = outliers[:maxEvict]
	}
	return outliers, cohortMedian
}
