package agent

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"lan-deploy/internal/deploy"
)

func TestDeployTelemetrySamplerDeltasAndFormat(t *testing.T) {
	statCalls := 0
	procStats := []string{
		// Baseline: 2 cores
		"cpu  100 0 50 800 50 0 0 0\n" +
			"cpu0 80 0 20 380 20 0 0 0\n" +
			"cpu1 20 0 30 420 30 0 0 0\n",
		// After 5s: core0 pinned (~95% busy), core1 mostly idle+iowait
		"cpu  200 0 60 880 110 0 0 0\n" +
			"cpu0 175 0 20 385 20 0 0 0\n" +
			"cpu1 25 0 40 495 90 0 0 0\n",
	}
	diskCalls := 0
	diskStats := []string{
		"   8       0 sda 100 0 2000 50 500 0 100000 200 0 1000 1000\n",
		// +2000 writes, +1048576 sectors (512 MiB) in 5s => 102.4 MB/s, 400 iops, +4500ms IO => 90% util
		"   8       0 sda 100 0 2000 50 2500 0 1148576 200 0 5500 5500\n",
	}
	nicCalls := 0
	nicRx := []uint64{
		10 * 1024 * 1024,
		// +350 MiB in 5s => 70.0 MB/s
		360 * 1024 * 1024,
	}

	s := &deployTelemetrySampler{
		diskDev: "sda",
		readProcStat: func() (string, error) {
			v := procStats[statCalls]
			statCalls++
			return v, nil
		},
		readDiskStats: func() (string, error) {
			v := diskStats[diskCalls]
			diskCalls++
			return v, nil
		},
		readNICRxBytes: func() (uint64, error) {
			v := nicRx[nicCalls]
			nicCalls++
			return v, nil
		},
	}

	t0 := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	if _, ok := s.Sample(t0); ok {
		t.Fatalf("first Sample() should establish baseline and return ok=false")
	}

	snap, ok := s.Sample(t0.Add(5 * time.Second))
	if !ok {
		t.Fatalf("second Sample() returned ok=false")
	}
	if !snap.HasCPU || !snap.HasDisk || !snap.HasNICRx {
		t.Fatalf("expected all telemetry fields populated, got %+v", snap)
	}
	// Aggregate CPU delta: total=250, busy=110 (44%), iowait=60 (24%)
	if math.Abs(snap.CPUBusyPct-44.0) > 0.1 {
		t.Errorf("CPUBusyPct = %.2f, want 44.0", snap.CPUBusyPct)
	}
	if math.Abs(snap.IOWaitPct-24.0) > 0.1 {
		t.Errorf("IOWaitPct = %.2f, want 24.0", snap.IOWaitPct)
	}
	// core0 delta: total=100, busy=95 (95%)
	if math.Abs(snap.MaxCoreBusyPct-95.0) > 0.1 {
		t.Errorf("MaxCoreBusyPct = %.2f, want 95.0", snap.MaxCoreBusyPct)
	}
	if math.Abs(snap.DiskWriteMBps-102.4) > 0.1 {
		t.Errorf("DiskWriteMBps = %.2f, want 102.4", snap.DiskWriteMBps)
	}
	if math.Abs(snap.DiskWriteIOPS-400.0) > 0.1 {
		t.Errorf("DiskWriteIOPS = %.2f, want 400.0", snap.DiskWriteIOPS)
	}
	if math.Abs(snap.DiskUtilPct-90.0) > 0.1 {
		t.Errorf("DiskUtilPct = %.2f, want 90.0", snap.DiskUtilPct)
	}
	if math.Abs(snap.NICRxMBps-70.0) > 0.1 {
		t.Errorf("NICRxMBps = %.2f, want 70.0", snap.NICRxMBps)
	}

	formattedWithNIC := snap.Format(true)
	for _, want := range []string{
		"wr 102.4 MB/s (util 90%, 400 iops)",
		"cpu 44% (max_core 95%, iowait 24%)",
		"nic_rx 70.0 MB/s",
	} {
		if !strings.Contains(formattedWithNIC, want) {
			t.Errorf("Format(true) = %q, missing %q", formattedWithNIC, want)
		}
	}
	formattedNoNIC := snap.Format(false)
	if strings.Contains(formattedNoNIC, "nic_rx") {
		t.Errorf("Format(false) should omit nic_rx, got %q", formattedNoNIC)
	}
}

func TestParseSMBMountOptions(t *testing.T) {
	mounts := strings.Join([]string{
		"tmpfs /tmp tmpfs rw,nosuid,nodev 0 0",
		"//192.168.10.1/images /tmp/lan-deploy/mnt-smb cifs ro,relatime,vers=3.0,cache=strict,username=lan-deploy-smb,rsize=4194304,wsize=4194304,bsize=1048576 0 0",
	}, "\n")

	got := parseSMBMountOptions(mounts, "/tmp/lan-deploy/mnt-smb")
	want := "vers=3.0 rsize=4194304 wsize=4194304 cache=strict"
	if got != want {
		t.Fatalf("parseSMBMountOptions = %q, want %q", got, want)
	}
	if missing := parseSMBMountOptions(mounts, "/tmp/other"); missing != "" {
		t.Fatalf("expected empty for unmatched mountpoint, got %q", missing)
	}
}

func TestRunEngineWithProgressEmitsTelemetrySuffix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cur := time.Date(2026, 12, 24, 14, 10, 0, 0, time.UTC)
	statIdx := 0
	stats := []string{
		"cpu  100 0 0 900 0 0 0 0\ncpu0 50 0 0 450 0 0 0 0\ncpu1 50 0 0 450 0 0 0 0\n",
		"cpu  200 0 0 980 20 0 0 0\ncpu0 140 0 0 460 0 0 0 0\ncpu1 60 0 0 520 20 0 0 0\n",
	}
	diskIdx := 0
	disks := []string{
		"   8       0 sda 0 0 0 0 100 0 10000 0 0 1000 1000\n",
		"   8       0 sda 0 0 0 0 1100 0 1058576 0 0 5500 5500\n",
	}
	nicIdx := 0
	nicBytes := []uint64{0, 250 * 1024 * 1024}

	sampler := &deployTelemetrySampler{
		diskDev: "sda",
		readProcStat: func() (string, error) {
			i := statIdx
			if i >= len(stats) {
				i = len(stats) - 1
			}
			statIdx++
			return stats[i], nil
		},
		readDiskStats: func() (string, error) {
			i := diskIdx
			if i >= len(disks) {
				i = len(disks) - 1
			}
			diskIdx++
			return disks[i], nil
		},
		readNICRxBytes: func() (uint64, error) {
			i := nicIdx
			if i >= len(nicBytes) {
				i = len(nicBytes) - 1
			}
			nicIdx++
			return nicBytes[i], nil
		},
	}

	host := &streamLinesHost{
		DryRunHost: &DryRunHost{},
		lines: []string{
			"Restoring partition 1: 42% complete (105.0 MB/s)",
		},
		onLine: func(_ int) {
			cur = cur.Add(5 * time.Second)
		},
	}

	var logs []string
	r, err := NewRunner(RunnerConfig{
		ServerURL:  srv.URL,
		HTTPClient: srv.Client(),
		Logf: func(format string, args ...interface{}) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	}, host, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	r.now = func() time.Time { return cur }

	if err := r.runEngineWithProgress(context.Background(), "client-telem", deploy.CommandSpec{Name: "imagel64"}, 30, "Restoring image", nil, sampler); err != nil {
		t.Fatalf("runEngineWithProgress: %v", err)
	}

	joined := strings.Join(logs, "\n")
	for _, want := range []string{
		"[DEPLOY] Restoring image: 42.0% | disk 105.0 MB/s | wr 102.4 MB/s (util 90%, 200 iops)",
		"cpu 50% (max_core 90%, iowait 10%)",
		"nic_rx 50.0 MB/s",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("logs missing %q:\n%s", want, joined)
		}
	}
}
