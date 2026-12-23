package agent

import "testing"

func TestEffectiveStagingFreeBytes(t *testing.T) {
	const mib = 1024 * 1024
	const gib = 1024 * mib

	// Non-Linux / unavailable /proc/meminfo preserves statfs value unchanged.
	if got := effectiveStagingFreeBytes(4*gib, 0); got != 4*gib {
		t.Fatalf("memAvail=0: got %d, want %d", got, 4*gib)
	}

	// 2 GiB PC where tmpfs reports 1 GiB free but MemAvailable is only 900 MiB ->
	// after reserving 512 MiB headroom, effective free is 388 MiB (forcing D: staging).
	if got := effectiveStagingFreeBytes(1*gib, 900*mib); got != 388*mib {
		t.Fatalf("low RAM clamp: got %d MiB, want 388 MiB", got/mib)
	}

	// MemAvailable below 512 MiB headroom clamps to 0.
	if got := effectiveStagingFreeBytes(1*gib, 400*mib); got != 0 {
		t.Fatalf("critical low RAM: got %d, want 0", got)
	}

	// High RAM (16 GiB available) stays bounded by statfsFree (2 GiB).
	if got := effectiveStagingFreeBytes(2*gib, 16*gib); got != 2*gib {
		t.Fatalf("statfs bound: got %d, want %d", got, 2*gib)
	}
}
