package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

func TestSplitPartitionDeviceAndBuildTeraByteCaptureCommand(t *testing.T) {
	cases := []struct {
		in   string
		disk string
		idx  int
	}{
		{"/dev/sda3", "/dev/sda", 3},
		{"/dev/vda1", "/dev/vda", 1},
		{"/dev/nvme0n1p3", "/dev/nvme0n1", 3},
		{"/dev/mmcblk0p2", "/dev/mmcblk0", 2},
	}
	for _, tc := range cases {
		d, idx, err := SplitPartitionDevice(tc.in)
		if err != nil || d != tc.disk || idx != tc.idx {
			t.Fatalf("SplitPartitionDevice(%q) = (%q, %d, %v), want (%q, %d, nil)", tc.in, d, idx, err, tc.disk, tc.idx)
		}
	}
	if _, _, err := SplitPartitionDevice("/dev/sda"); err == nil {
		t.Fatal("expected error for disk without partition index")
	}

	spec, err := BuildTeraByteCaptureCommand("/tmp/bin/imagel", "/dev/nvme0n1p3", "/mnt/cap/win10.tbi", []contract.DiskInfo{{Path: "/dev/nvme0n1"}})
	if err != nil {
		t.Fatalf("BuildTeraByteCaptureCommand failed: %v", err)
	}
	joined := strings.Join(spec.Args, " ")
	for _, want := range []string{"-b", "--con", "--uy", "--rb:0", "--d:/dev/nvme0n1@0x3", "--f:/mnt/cap/win10.tbi", "--comp:1", "--max:64GiB"} {
		if !strings.Contains(joined, want) {
			t.Errorf("imagel capture args %q missing %q", joined, want)
		}
	}
	if strings.Contains(" "+joined+" ", " -o ") {
		t.Errorf("imagel backup args %q must not include restore-only flag -o", joined)
	}

	wholeSpec, err := BuildTeraByteCaptureCommand("/tmp/bin/imagel", "/dev/sda", "/mnt/cap/full.tbi", []contract.DiskInfo{{Path: "/dev/sda"}})
	if err != nil {
		t.Fatalf("BuildTeraByteCaptureCommand whole disk failed: %v", err)
	}
	wholeJoined := strings.Join(wholeSpec.Args, " ")
	if !strings.Contains(wholeJoined, "--d:/dev/sda") || strings.Contains(wholeJoined, "--d:/dev/sda@") {
		t.Errorf("expected whole-disk arg --d:/dev/sda without partition suffix, got %q", wholeJoined)
	}
}

func TestParseBlkidExportAndCaseInsensitiveKernel(t *testing.T) {
	raw := `DEVNAME=/dev/sda1
UUID=1234-ABCD
TYPE=vfat
LABEL=ESP

DEVNAME=/dev/sda3
UUID=0123456789ABCDEF
LABEL=Win10
TYPE=ntfs
`
	meta := deploy.ParseBlkidExport(raw)
	if meta["/dev/sda3"].FSType != "ntfs" || meta["/dev/sda3"].Label != "Win10" {
		t.Fatalf("unexpected blkid parse result: %+v", meta["/dev/sda3"])
	}
	if meta["/dev/sda1"].FSType != "vfat" {
		t.Fatalf("expected vfat for /dev/sda1, got %+v", meta["/dev/sda1"])
	}

	root := t.TempDir()
	winDir := filepath.Join(root, "WINDOWS", "system32")
	if err := os.MkdirAll(winDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(winDir, "NTOSKRNL.EXE"), []byte("mz"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !hasPathCaseInsensitive(root, "Windows", "System32", "ntoskrnl.exe") {
		t.Fatal("expected case-insensitive kernel detection to match WINDOWS/system32/NTOSKRNL.EXE")
	}
	if hasPathCaseInsensitive(root, "hiberfil.sys") {
		t.Fatal("did not expect hiberfil.sys to exist")
	}
}

func TestParseModeFromCmdline(t *testing.T) {
	if got := ParseModeFromCmdline("server=http://192.168.50.1:8080 lan_mode=capture quiet"); got != contract.AgentModeCapture {
		t.Fatalf("expected capture mode, got %q", got)
	}
	if got := ParseModeFromCmdline("server=http://192.168.50.1:8080 quiet"); got != contract.AgentModeDeploy {
		t.Fatalf("expected default deploy mode, got %q", got)
	}
}

func TestParseLSBLKPairsAndSelectLinuxWindowsPartition(t *testing.T) {
	raw := `NAME="sda1" PATH="/dev/sda1" FSTYPE="vfat" SIZE="100M" LABEL="ESP"
NAME="sda3" PATH="/dev/sda3" FSTYPE="ntfs" SIZE="100G" LABEL="Windows"
NAME="sdb1" PATH="/dev/sdb1" FSTYPE="BitLocker" SIZE="200G" LABEL=""
`
	cands := ParseLSBLKPairs(raw)
	if len(cands) != 3 {
		t.Fatalf("expected 3 parsed partitions, got %d", len(cands))
	}
	if !cands[2].BitLocker {
		t.Fatal("expected sdb1 to be flagged as BitLocker")
	}

	cands[1].HasKernel = true
	// With both clean Windows (sda3) and BitLocker (sdb1), auto-select fails fast.
	if _, err := SelectLinuxWindowsPartition(cands, ""); err == nil || !strings.Contains(err.Error(), "multiple Windows") {
		t.Fatalf("expected multi-candidate fail-fast, got: %v", err)
	}

	// Single clean Windows partition succeeds.
	got, err := SelectLinuxWindowsPartition(cands[:2], "")
	if err != nil || got.Path != "/dev/sda3" {
		t.Fatalf("expected /dev/sda3, got %+v err=%v", got, err)
	}

	// Explicit BitLocker partition fails fast.
	if _, err := SelectLinuxWindowsPartition(cands, "/dev/sdb1"); err == nil || !strings.Contains(err.Error(), "BitLocker") {
		t.Fatalf("expected BitLocker fail-fast, got: %v", err)
	}

	// Hibernated NTFS fails fast.
	cands[1].Hibernated = true
	if _, err := SelectLinuxWindowsPartition(cands[:2], ""); err == nil || !strings.Contains(err.Error(), "hiberfil.sys") {
		t.Fatalf("expected hibernated fail-fast, got: %v", err)
	}
}

func TestAgentCaptureDryRunEndToEnd(t *testing.T) {
	var registeredMode contract.AgentMode
	var finalState contract.ClientState

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == contract.RouteClientsRegister:
			var reg contract.ClientRegistration
			_ = json.NewDecoder(r.Body).Decode(&reg)
			registeredMode = reg.Mode
			_ = json.NewEncoder(w).Encode(contract.ClientStatus{ID: "cap-client-1", Registration: reg, State: contract.StatePendingApproval})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/poll"):
			_ = json.NewEncoder(w).Encode(contract.PollResponse{
				State: contract.StateDeploying,
				CaptureTask: &contract.CaptureTask{
					TaskID:        "capture-1",
					OutputName:    "win11-golden.wim",
					ImageName:     "Windows 11 Pro",
					Compression:   "lzx",
					CaptureSMBURL: "//192.168.50.1/captures",
					PostAction:    contract.PostActionIdle,
				},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/progress"):
			var upd contract.ProgressUpdate
			_ = json.NewDecoder(r.Body).Decode(&upd)
			finalState = upd.State
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	host := &DryRunHost{MockMAC: "aa:bb:cc:dd:ee:99"}
	runner, err := NewRunner(RunnerConfig{
		ServerURL:     ts.URL,
		WorkDir:       t.TempDir(),
		Mode:          contract.AgentModeCapture,
		DryRun:        true,
		PollInterval:  10 * time.Millisecond,
		RetryInterval: 10 * time.Millisecond,
	}, host, nil)
	if err != nil {
		t.Fatalf("NewRunner failed: %v", err)
	}

	if err := runner.Run(context.Background()); err != nil {
		t.Fatalf("capture runner.Run failed: %v", err)
	}
	if registeredMode != contract.AgentModeCapture {
		t.Fatalf("expected registered mode=capture, got %q", registeredMode)
	}
	if finalState != contract.StateCompleted {
		t.Fatalf("expected final progress state=completed, got %q", finalState)
	}
}

func TestBuildPartcloneCaptureCommand(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	specZst, err := BuildPartcloneCaptureCommand("/dev/sda3", "/mnt/captures/win11.img.zst", "xpress", 8*gib)
	if err != nil {
		t.Fatalf("BuildPartcloneCaptureCommand(.img.zst): %v", err)
	}
	if specZst.Name != "zstd" || specZst.PipeFrom == nil || specZst.PipeFrom.Name != "partclone.ntfs" {
		t.Fatalf("expected partclone.ntfs | zstd pipeline, got %+v", specZst)
	}
	if strings.Join(specZst.PipeFrom.Args, " ") != "-c -s /dev/sda3 -o -" {
		t.Fatalf("unexpected partclone args: %v", specZst.PipeFrom.Args)
	}
	if strings.Join(specZst.Args, " ") != "-T0 -1 -f -o /mnt/captures/win11.img.zst" {
		t.Fatalf("unexpected zstd args: %v", specZst.Args)
	}

	specRaw, err := BuildPartcloneCaptureCommand("/dev/nvme0n1p3", "/mnt/captures/win11.partclone", "", 8*gib)
	if err != nil {
		t.Fatalf("BuildPartcloneCaptureCommand(.partclone): %v", err)
	}
	if specRaw.PipeFrom != nil || specRaw.Name != "partclone.ntfs" {
		t.Fatalf("expected direct partclone.ntfs command, got %+v", specRaw)
	}
	if strings.Join(specRaw.Args, " ") != "-c -s /dev/nvme0n1p3 -o /mnt/captures/win11.partclone" {
		t.Fatalf("unexpected raw partclone args: %v", specRaw.Args)
	}
}

func TestCaptureLowRAMThreadCapAndStreamProgress(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	// <= 2 GiB: always cap to 1 thread.
	if got := captureWorkerThreads(2*gib, "xpress"); got != 1 {
		t.Fatalf("expected 1 thread on 2 GiB host, got %d", got)
	}
	// 4 GiB: XPRESS auto (0), LZX 2 threads, LZMS 1 thread.
	if got := captureWorkerThreads(4*gib, "xpress"); got != 0 {
		t.Fatalf("expected auto threads for xpress on 4 GiB host, got %d", got)
	}
	if got := captureWorkerThreads(4*gib, "lzx"); got != 2 {
		t.Fatalf("expected 2 threads for lzx on 4 GiB host, got %d", got)
	}
	if got := captureWorkerThreads(4*gib, "lzms"); got != 1 {
		t.Fatalf("expected 1 thread for lzms on 4 GiB host, got %d", got)
	}
	// > 4 GiB or unknown (0): auto (0).
	if got := captureWorkerThreads(8*gib, "lzms"); got != 0 {
		t.Fatalf("expected auto threads on 8 GiB host, got %d", got)
	}
	if got := captureWorkerThreads(0, "lzx"); got != 0 {
		t.Fatalf("expected auto threads when RAM unknown, got %d", got)
	}

	// zstd thread cap is decoupled from memory-heavy wimlib LZMS: 4 GiB gets -T2 even for max (-9).
	if got := zstdCaptureWorkerThreads(2*gib, "max"); got != 1 {
		t.Fatalf("expected 1 zstd thread on 2 GiB host, got %d", got)
	}
	if got := zstdCaptureWorkerThreads(4*gib, "max"); got != 2 {
		t.Fatalf("expected 2 zstd threads for max on 4 GiB host, got %d", got)
	}
	if got := zstdCaptureWorkerThreads(4*gib, "lzx"); got != 2 {
		t.Fatalf("expected 2 zstd threads for lzx on 4 GiB host, got %d", got)
	}
	if got := zstdCaptureWorkerThreads(4*gib, "xpress"); got != 0 {
		t.Fatalf("expected auto zstd threads for xpress on 4 GiB host, got %d", got)
	}
	if got := zstdCaptureWorkerThreads(8*gib, "max"); got != 0 {
		t.Fatalf("expected auto zstd threads on 8 GiB host, got %d", got)
	}

	specMid, err := BuildPartcloneCaptureCommand("/dev/sda1", "/mnt/captures/nec.img.zst", "lzx", 4*gib)
	if err != nil {
		t.Fatalf("BuildPartcloneCaptureCommand(4GiB lzx): %v", err)
	}
	if got := strings.Join(specMid.Args, " "); got != "-T2 -3 -f -o /mnt/captures/nec.img.zst" {
		t.Fatalf("expected -T2 -3 on 4 GiB partclone lzx, got %q", got)
	}
	specMax, err := BuildPartcloneCaptureCommand("/dev/sda1", "/mnt/captures/nec.img.zst", "max", 4*gib)
	if err != nil {
		t.Fatalf("BuildPartcloneCaptureCommand(4GiB max): %v", err)
	}
	if got := strings.Join(specMax.Args, " "); got != "-T2 -9 -f -o /mnt/captures/nec.img.zst" {
		t.Fatalf("expected -T2 -9 on 4 GiB partclone max, got %q", got)
	}

	// Default compression is XPRESS without forced --check.
	wimDefault := BuildWimlibCaptureArgs("/dev/sda1", "/mnt/captures/pc.wim", "Win10", "/tmp/w.cfg", "", 4*gib)
	joinedDefault := strings.Join(wimDefault, " ")
	if !strings.Contains(joinedDefault, "--compress=XPRESS") {
		t.Fatalf("expected default --compress=XPRESS, got %v", wimDefault)
	}
	if strings.Contains(joinedDefault, "--check") {
		t.Fatalf("did not expect forced --check, got %v", wimDefault)
	}
	if strings.Contains(joinedDefault, "--threads=") {
		t.Fatalf("did not expect thread cap for XPRESS on 4 GiB host, got %v", wimDefault)
	}

	wimLZX4G := BuildWimlibCaptureArgs("/dev/sda1", "/mnt/captures/nec.wim", "Win10", "/tmp/w.cfg", "lzx", 4*gib)
	if !strings.Contains(strings.Join(wimLZX4G, " "), "--threads=2") {
		t.Fatalf("expected --threads=2 for LZX on 4 GiB host, got %v", wimLZX4G)
	}
	wimLZMS4G := BuildWimlibCaptureArgs("/dev/sda1", "/mnt/captures/nec.esd", "Win10", "/tmp/w.cfg", "lzms", 4*gib)
	if !strings.Contains(strings.Join(wimLZMS4G, " "), "--threads=1") {
		t.Fatalf("expected --threads=1 for LZMS on 4 GiB host, got %v", wimLZMS4G)
	}
}

type mockCaptureStreamHost struct {
	DryRunHost
	lines []string
	err   error
}

func (m *mockCaptureStreamHost) RunStream(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error {
	for _, l := range m.lines {
		if onLine != nil {
			onLine(l)
		}
	}
	return m.err
}

func TestRunCaptureStreamProgressAndErrorTail(t *testing.T) {
	var updates []contract.ProgressUpdate
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/progress") {
			var upd contract.ProgressUpdate
			_ = json.NewDecoder(r.Body).Decode(&upd)
			updates = append(updates, upd)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	// 1. Wimlib Scanning + Archiving progress streams monotonically past 25%.
	hostOK := &mockCaptureStreamHost{
		lines: []string{
			`Scanning "/dev/sda1"`,
			`Archiving file data: 2048 MiB of 4096 MiB (50%) done`,
			`Archiving file data: 4096 MiB of 4096 MiB (100%) done`,
		},
	}
	runner, err := NewRunner(RunnerConfig{ServerURL: ts.URL, WorkDir: t.TempDir(), Mode: contract.AgentModeCapture}, hostOK, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if err := runner.runCaptureStream(context.Background(), "cid-1", deploy.CommandSpec{Name: "wimlib-imagex"}, "WIMLIB", "Đang capture /dev/sda1 -> win.wim"); err != nil {
		t.Fatalf("runCaptureStream(wimlib) unexpected error: %v", err)
	}
	if len(updates) < 3 {
		t.Fatalf("expected >= 3 progress updates (scanning, 50%%, 100%%), got %d: %+v", len(updates), updates)
	}
	if !strings.Contains(updates[0].CurrentStep, "đang quét file nguồn") {
		t.Fatalf("expected scanning notice first, got %q", updates[0].CurrentStep)
	}
	if updates[1].ProgressPercent <= 25.0 || updates[2].ProgressPercent < updates[1].ProgressPercent {
		t.Fatalf("expected monotonic progress > 25%%, got %+v", updates)
	}

	// 2. Failure appends last lines as [output: ...] so WebUI displays the root cause.
	hostFail := &mockCaptureStreamHost{
		lines: []string{
			"Elapsed: 00:01:00, Completed: 12.00%, Rate: 1.20GB/min,",
			"ERROR: Input/output error reading sector 123456",
		},
		err: errors.New("exit status 1"),
	}
	runnerFail, err := NewRunner(RunnerConfig{ServerURL: ts.URL, WorkDir: t.TempDir(), Mode: contract.AgentModeCapture}, hostFail, nil)
	if err != nil {
		t.Fatalf("NewRunner fail: %v", err)
	}
	gotErr := runnerFail.runCaptureStream(context.Background(), "cid-1", deploy.CommandSpec{Name: "partclone.ntfs"}, "PARTCLONE", "Đang capture /dev/sda1 -> win.img.zst")
	if gotErr == nil || !strings.Contains(gotErr.Error(), "Input/output error reading sector 123456") {
		t.Fatalf("expected error to include output tail, got %v", gotErr)
	}
}

func TestRunCaptureStreamSuppressesRepeatedProgressLogs(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	lines := []string{
		`Scanning "/dev/sda1"`,
		`Scanning "/dev/sda1"`,
	}
	for i := 0; i < 20; i++ {
		lines = append(lines, `Archiving file data: 13 GiB of 30 GiB (44%) done`)
	}
	lines = append(lines,
		`Warning: skipped pagefile.sys`,
		`Archiving file data: 30 GiB of 30 GiB (100%) done`,
	)

	var out bytes.Buffer
	cl := NewConsoleLogger(ConsoleLoggerOptions{Primary: &out})
	runner, err := NewRunner(RunnerConfig{
		ServerURL: ts.URL,
		WorkDir:   t.TempDir(),
		Mode:      contract.AgentModeCapture,
		Console:   cl,
	}, &mockCaptureStreamHost{lines: lines}, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if err := runner.runCaptureStream(context.Background(), "cid-1", deploy.CommandSpec{Name: "wimlib-imagex"}, "WIMLIB", "Đang capture /dev/sda1 -> TVL.wim"); err != nil {
		t.Fatalf("runCaptureStream unexpected error: %v", err)
	}

	logged := out.String()
	if strings.Contains(logged, "[WIMLIB] Archiving file data:") {
		t.Fatalf("expected raw [WIMLIB] progress lines to be suppressed, got:\n%s", logged)
	}
	if got := strings.Count(logged, `[WIMLIB] Scanning "/dev/sda1"`); got != 1 {
		t.Fatalf("expected deduplicated Scanning log count 1, got %d:\n%s", got, logged)
	}
	if !strings.Contains(logged, "[WIMLIB] Warning: skipped pagefile.sys") {
		t.Fatalf("expected non-progress warning line to be logged, got:\n%s", logged)
	}
}

func TestRunCaptureStreamPartcloneBitmapPhaseDoesNotPin99(t *testing.T) {
	var (
		mu      sync.Mutex
		updates []contract.ProgressUpdate
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var upd contract.ProgressUpdate
		if err := json.NewDecoder(r.Body).Decode(&upd); err == nil {
			mu.Lock()
			updates = append(updates, upd)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	lines := []string{
		"Partclone v0.3.55 http://partclone.org",
		"Starting to clone device (/dev/sda3) to image (-)",
		"Reading Super Block",
		"Calculating bitmap... Please wait...",
		"Elapsed: 00:00:01, Remaining: 00:00:00, Completed:   1.00%",
		"Elapsed: 00:00:01, Remaining: 00:00:00, Completed: 100.00%",
		"done!",
		"File system:  NTFS",
		"Device size:  107.4 GB = 26214400 Blocks",
		"Elapsed: 00:00:02, Remaining: 00:01:00, Completed:   3.20%, Rate: 135.9MB/s",
		"Elapsed: 00:00:10, Remaining: 00:00:40, Completed:  21.00%, Rate:  79.9MB/s",
		"Elapsed: 00:00:30, Remaining: 00:00:15, Completed:  50.40%, Rate:  67.9MB/s",
		"Elapsed: 00:01:00, Remaining: 00:00:00, Completed: 100.00%, Rate:  72.0MB/s",
	}

	runner, err := NewRunner(RunnerConfig{
		ServerURL: ts.URL,
		WorkDir:   t.TempDir(),
		Mode:      contract.AgentModeCapture,
	}, &mockCaptureStreamHost{lines: lines}, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if err := runner.runCaptureStream(context.Background(), "cid-pc", deploy.CommandSpec{Name: "partclone.ntfs"}, "PARTCLONE", "Đang capture /dev/sda3 -> windows-golden.img.zst"); err != nil {
		t.Fatalf("runCaptureStream: %v", err)
	}

	mu.Lock()
	got := append([]contract.ProgressUpdate(nil), updates...)
	mu.Unlock()
	if len(got) < 4 {
		t.Fatalf("expected >=4 progress updates, got %d: %+v", len(got), got)
	}
	// Bitmap 100% must stay <= 30%, never jumping to 99%.
	for _, u := range got {
		if strings.Contains(u.CurrentStep, "đang tính bitmap") && u.ProgressPercent > 30.1 {
			t.Errorf("bitmap phase jumped too high: %.1f%% (%s)", u.ProgressPercent, u.CurrentStep)
		}
		if strings.Contains(u.CurrentStep, "(21.0%)") && (u.ProgressPercent < 40 || u.ProgressPercent > 50) {
			t.Errorf("capture 21.0%% reported %.1f%%, want ~44.5%% (not pinned at 99%%)", u.ProgressPercent)
		}
		if strings.Contains(u.CurrentStep, "(50.4%)") && (u.ProgressPercent < 60 || u.ProgressPercent > 70) {
			t.Errorf("capture 50.4%% reported %.1f%%, want ~64.8%% (not pinned at 99%%)", u.ProgressPercent)
		}
	}
	last := got[len(got)-1]
	if last.ProgressPercent < 98.9 || last.ProgressPercent > 99.1 {
		t.Errorf("final capture progress = %.1f%%, want 99.0%%", last.ProgressPercent)
	}
}

type swapCleanMockHost struct {
	streamCaptureMockHost
	runFn func(ctx context.Context, spec deploy.CommandSpec) ([]byte, error)
}

func (m *swapCleanMockHost) Run(ctx context.Context, spec deploy.CommandSpec) ([]byte, error) {
	if m.runFn != nil {
		return m.runFn(ctx, spec)
	}
	return nil, nil
}

func TestCleanPartcloneSwapFiles(t *testing.T) {
	t.Run("removes case-insensitive pagefile and swapfile without remove_hiberfile", func(t *testing.T) {
		var cmds []string
		var mountedDir string
		host := &swapCleanMockHost{
			runFn: func(_ context.Context, spec deploy.CommandSpec) ([]byte, error) {
				cmds = append(cmds, spec.Name+" "+strings.Join(spec.Args, " "))
				if spec.Name == "ntfs-3g" {
					mountedDir = spec.Args[len(spec.Args)-1]
					if err := os.WriteFile(filepath.Join(mountedDir, "Pagefile.sys"), []byte("page"), 0o600); err != nil {
						return nil, err
					}
					if err := os.WriteFile(filepath.Join(mountedDir, "swapfile.SYS"), []byte("swap"), 0o600); err != nil {
						return nil, err
					}
					if err := os.WriteFile(filepath.Join(mountedDir, "keep.txt"), []byte("keep"), 0o600); err != nil {
						return nil, err
					}
					for _, dir := range []string{
						"WiNdOwS/SoftwareDistribution/download/nested",
						"WiNdOwS/temp/sub",
						"WiNdOwS/Prefetch",
						"WiNdOwS/Logs/WindowsUpdate",
						"programdata/usoshared/logs",
						"$Recycle.Bin",
					} {
						full := filepath.Join(mountedDir, filepath.FromSlash(dir))
						if err := os.MkdirAll(full, 0o755); err != nil {
							return nil, err
						}
						if err := os.WriteFile(filepath.Join(full, "junk.dat"), []byte("junk"), 0o600); err != nil {
							return nil, err
						}
					}
				}
				if spec.Name == "umount" {
					for _, gone := range []string{"Pagefile.sys", "swapfile.SYS"} {
						if _, err := os.Stat(filepath.Join(mountedDir, gone)); !os.IsNotExist(err) {
							t.Errorf("expected %s to be deleted before umount", gone)
						}
					}
					for _, dir := range []string{
						"WiNdOwS/SoftwareDistribution/download",
						"WiNdOwS/temp",
						"WiNdOwS/Prefetch",
						"WiNdOwS/Logs/WindowsUpdate",
						"programdata/usoshared/logs",
						"$Recycle.Bin",
					} {
						full := filepath.Join(mountedDir, filepath.FromSlash(dir))
						entries, err := os.ReadDir(full)
						if err != nil {
							t.Errorf("expected parent dir %s to remain intact: %v", dir, err)
						} else if len(entries) != 0 {
							t.Errorf("expected %s to be emptied, found %d entries", dir, len(entries))
						}
					}
					if _, err := os.Stat(filepath.Join(mountedDir, "keep.txt")); err != nil {
						t.Errorf("expected keep.txt to remain untouched: %v", err)
					}
				}
				return nil, nil
			},
		}
		runner, err := NewRunner(RunnerConfig{ServerURL: "http://127.0.0.1:8080", WorkDir: t.TempDir(), Mode: contract.AgentModeCapture}, host, nil)
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		if err := runner.cleanPartcloneSwapFiles(context.Background(), "/dev/sda3"); err != nil {
			t.Fatalf("cleanPartcloneSwapFiles: %v", err)
		}
		if len(cmds) != 2 {
			t.Fatalf("expected [ntfs-3g, umount], got %v", cmds)
		}
		if strings.Contains(cmds[0], "remove_hiberfile") {
			t.Fatalf("must not pass remove_hiberfile: %s", cmds[0])
		}
		if !strings.HasPrefix(cmds[0], "ntfs-3g -o rw /dev/sda3 ") {
			t.Fatalf("unexpected mount command: %s", cmds[0])
		}
		if !strings.HasPrefix(cmds[1], "umount ") {
			t.Fatalf("unexpected umount command: %s", cmds[1])
		}
	})

	t.Run("rw mount failure logs warning and skips without aborting", func(t *testing.T) {
		host := &swapCleanMockHost{
			runFn: func(_ context.Context, spec deploy.CommandSpec) ([]byte, error) {
				if spec.Name == "ntfs-3g" {
					return []byte("ntfs dirty"), os.ErrPermission
				}
				t.Fatalf("unexpected command after mount failure: %s", spec.Name)
				return nil, nil
			},
		}
		runner, err := NewRunner(RunnerConfig{ServerURL: "http://127.0.0.1:8080", WorkDir: t.TempDir(), Mode: contract.AgentModeCapture}, host, nil)
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		if err := runner.cleanPartcloneSwapFiles(context.Background(), "/dev/sda3"); err != nil {
			t.Fatalf("expected nil on mount failure, got %v", err)
		}
	})

	t.Run("umount failure aborts capture", func(t *testing.T) {
		host := &swapCleanMockHost{
			runFn: func(_ context.Context, spec deploy.CommandSpec) ([]byte, error) {
				if spec.Name == "umount" {
					return []byte("target is busy"), os.ErrInvalid
				}
				return nil, nil
			},
		}
		runner, err := NewRunner(RunnerConfig{ServerURL: "http://127.0.0.1:8080", WorkDir: t.TempDir(), Mode: contract.AgentModeCapture}, host, nil)
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		if err := runner.cleanPartcloneSwapFiles(context.Background(), "/dev/sda3"); err == nil {
			t.Fatal("expected error when umount fails")
		}
	})
}
