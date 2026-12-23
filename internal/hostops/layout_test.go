package hostops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitRuntimeDirs(t *testing.T) {
	root := t.TempDir()
	subdirs, err := InitRuntimeDirs(root)
	if err != nil {
		t.Fatalf("InitRuntimeDirs failed: %v", err)
	}
	if len(subdirs) != len(RuntimeSubdirs()) {
		t.Fatalf("expected %d subdirs, got %d", len(RuntimeSubdirs()), len(subdirs))
	}
	for _, rel := range subdirs {
		fi, err := os.Stat(filepath.Join(root, rel))
		if err != nil || !fi.IsDir() {
			t.Errorf("expected directory %s to exist", rel)
		}
	}
	// Idempotent second call must succeed.
	if _, err := InitRuntimeDirs(root); err != nil {
		t.Fatalf("second InitRuntimeDirs failed: %v", err)
	}
}

func TestDetectLegacyPathsAndDoctorWarning(t *testing.T) {
	root := t.TempDir()
	if hints := DetectLegacyPaths(root); len(hints) != 0 {
		t.Fatalf("expected no legacy hints in clean dir, got %v", hints)
	}

	if err := os.MkdirAll(filepath.Join(root, "plugins", "terabyte"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "plugins", "terabyte", "imagel"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "postinstall"), 0o755); err != nil {
		t.Fatal(err)
	}

	hints := DetectLegacyPaths(root)
	if len(hints) != 2 {
		t.Fatalf("expected 2 legacy hints, got %v", hints)
	}

	rep := RunDoctor(DoctorOptions{RootDir: root, HTTPPort: 8080, GOOS: "linux", GOARCH: "amd64"})
	found := false
	for _, c := range rep.Checks {
		if c.Name == "legacy_paths" && c.Status == "warn" && strings.Contains(c.Detail, "custom/plugins/imagel64") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected legacy_paths warn check in doctor report, got %+v", rep.Checks)
	}
}
