package agent

import (
	"math"
	"testing"
)

func TestResolveRestoreProgressPhase(t *testing.T) {
	cases := []struct {
		name      string
		line      string
		wantPhase string
		wantLabel string
		wantStart float64
		wantEnd   float64
	}{
		{
			name:      "wimlib creating files pass maps to 30..40",
			line:      "Creating files: 10000 of 20000 (50%) done",
			wantPhase: "creating",
			wantLabel: "Creating files",
			wantStart: 30,
			wantEnd:   40,
		},
		{
			name:      "wimlib extracting file data pass maps to 40..90",
			line:      "Extracting file data: 2048 MiB of 4096 MiB (50%) done",
			wantPhase: "extracting",
			wantLabel: "Extracting file data",
			wantStart: 40,
			wantEnd:   90,
		},
		{
			name:      "other engines keep full 30..90 range",
			line:      "Elapsed: 00:01:12, Remaining: 00:01:28, Completed:  45.20%, Rate:   3.60GB/min,",
			wantPhase: "",
			wantLabel: "Restoring image",
			wantStart: 30,
			wantEnd:   90,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			phase, label, pStart, pSpan := resolveRestoreProgressPhase(tc.line, "Restoring image", 30, 60)
			if phase != tc.wantPhase || label != tc.wantLabel {
				t.Fatalf("got (%q, %q), want (%q, %q)", phase, label, tc.wantPhase, tc.wantLabel)
			}
			if math.Abs(pStart-tc.wantStart) > 0.001 || math.Abs((pStart+pSpan)-tc.wantEnd) > 0.001 {
				t.Fatalf("got range [%.2f, %.2f], want [%.2f, %.2f]", pStart, pStart+pSpan, tc.wantStart, tc.wantEnd)
			}
		})
	}
}
