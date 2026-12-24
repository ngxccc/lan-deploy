package mcast

import "testing"

func TestUpdatePeerStragglerStats(t *testing.T) {
	t.Run("isolates single bad peer among healthy fleet", func(t *testing.T) {
		peers := map[string]*receiverPeer{
			"p1": {id: "p1"},
			"p2": {id: "p2"},
			"p3": {id: "p3"},
			"bad": {
				id: "bad",
			},
		}
		var outliers []string
		for i := 0; i < stragglerConsecBlocks+4; i++ {
			peers["bad"].blockNacks = 24 // 18.75% of 128 chunks
			outliers, _ = updatePeerStragglerStats(peers, 128)
		}
		if len(outliers) != 1 || outliers[0] != "bad" {
			t.Fatalf("expected only [bad] outlier, got %v", outliers)
		}
	})

	t.Run("zero false evictions when entire fleet sees equal loss", func(t *testing.T) {
		peers := map[string]*receiverPeer{
			"p1": {id: "p1"},
			"p2": {id: "p2"},
			"p3": {id: "p3"},
			"p4": {id: "p4"},
		}
		for i := 0; i < 20; i++ {
			for _, p := range peers {
				p.blockNacks = 18 // ~14% across all peers
			}
			outliers, _ := updatePeerStragglerStats(peers, 128)
			if len(outliers) != 0 {
				t.Fatalf("unexpected false eviction during uniform storm at block %d: %v", i, outliers)
			}
		}
	})

	t.Run("two peers isolate bad only when other is healthy", func(t *testing.T) {
		peers := map[string]*receiverPeer{
			"good": {id: "good"},
			"bad":  {id: "bad"},
		}
		var outliers []string
		for i := 0; i < stragglerConsecBlocks+4; i++ {
			peers["bad"].blockNacks = 24
			outliers, _ = updatePeerStragglerStats(peers, 128)
		}
		if len(outliers) != 1 || outliers[0] != "bad" {
			t.Fatalf("expected [bad] outlier in 1-good/1-bad pair, got %v", outliers)
		}

		bothBad := map[string]*receiverPeer{
			"b1": {id: "b1"},
			"b2": {id: "b2"},
		}
		for i := 0; i < 20; i++ {
			bothBad["b1"].blockNacks = 24
			bothBad["b2"].blockNacks = 24
			outliers, _ := updatePeerStragglerStats(bothBad, 128)
			if len(outliers) != 0 {
				t.Fatalf("expected zero evictions when both peers are equally bad, got %v", outliers)
			}
		}
	})
}
