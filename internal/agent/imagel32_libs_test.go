package agent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractImagel32LibsTarGz_SafeAndSymlinks(t *testing.T) {
	tmp := t.TempDir()
	archive := filepath.Join(tmp, "imagel32-libs.tar.gz")

	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)

	writeReg := func(name string, content []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Size: int64(len(content)), Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	writeReg("ld-2.31.so", []byte("mock-ld"))
	writeReg("libc-2.31.so", []byte("mock-libc"))
	writeReg("../evil.so", []byte("should-be-skipped"))
	if err := tw.WriteHeader(&tar.Header{Name: "ld-linux.so.2", Typeflag: tar.TypeSymlink, Linkname: "ld-2.31.so", Mode: 0o777}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(tmp, "lib32")
	n, err := extractImagel32LibsTarGz(archive, dest)
	if err != nil {
		t.Fatalf("extractImagel32LibsTarGz: %v", err)
	}
	if n != 3 {
		t.Fatalf("expected 3 extracted entries (skipping traversal), got %d", n)
	}
	if _, err := os.Stat(filepath.Join(tmp, "evil.so")); !os.IsNotExist(err) {
		t.Fatalf("path traversal entry must not be extracted")
	}
	linkTarget, err := os.Readlink(filepath.Join(dest, "ld-linux.so.2"))
	if err != nil || linkTarget != "ld-2.31.so" {
		t.Fatalf("unexpected symlink target: %q (err=%v)", linkTarget, err)
	}

	// Verify applyImagelEnvWithLibDir sets and restores LD_LIBRARY_PATH cleanly.
	restore := applyImagelEnvWithLibDir(dest)
	if got := os.Getenv("LD_LIBRARY_PATH"); !strings.Contains(got, dest) {
		t.Fatalf("expected LD_LIBRARY_PATH to contain %s, got %q", dest, got)
	}
	restore()
}

func TestPrepareImagel32Runtime_UsesBuiltinGlibc(t *testing.T) {
	tmp := t.TempDir()
	loader := filepath.Join(tmp, "ld-linux.so.2")
	libDir := filepath.Join(tmp, "i386-linux-gnu")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loader, []byte("mock-ld32"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libDir, "libc.so.6"), []byte("mock-libc32"), 0o755); err != nil {
		t.Fatal(err)
	}

	origLoader, origDir := builtinImagel32LoaderPath, builtinImagel32LibDir
	builtinImagel32LoaderPath = loader
	builtinImagel32LibDir = libDir
	t.Cleanup(func() {
		builtinImagel32LoaderPath = origLoader
		builtinImagel32LibDir = origDir
	})

	runner := &AgentRunner{workDir: tmp}
	// transport is nil: if prepareImagel32Runtime attempted an HTTP download, this would panic.
	runner.prepareImagel32Runtime(context.Background(), "http://127.0.0.1:8080/plugins/imagel32", "/tmp/bin/imagel32")
	if runner.imagel32LibDir != libDir {
		t.Fatalf("expected imagel32LibDir=%q, got %q", libDir, runner.imagel32LibDir)
	}
}

func TestSanitizeEngineOutputLine_StripsANSI(t *testing.T) {
	raw := "\x1b)0\x1b[1;24r\x1b[m\x1b[39;49mProgram exiting with error code 12\x1b[K"
	got := sanitizeEngineOutputLine(raw)
	if got != "Program exiting with error code 12" {
		t.Fatalf("unexpected sanitized output: %q", got)
	}
}
