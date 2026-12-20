package deploy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopyDirContentsSkipsDanglingSymlink(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()

	if err := os.WriteFile(filepath.Join(src, "bootmgfw.efi"), []byte("efi-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(src, "missing-target.efi"), filepath.Join(src, "SecureBootRecovery.efi")); err != nil {
		t.Fatal(err)
	}

	if err := copyDirContents(src, dst); err != nil {
		t.Fatalf("copyDirContents failed on dangling symlink: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dst, "bootmgfw.efi"))
	if err != nil || string(got) != "efi-payload" {
		t.Fatalf("expected bootmgfw.efi copied, got %q (err=%v)", string(got), err)
	}
	if _, err := os.Stat(filepath.Join(dst, "SecureBootRecovery.efi")); !os.IsNotExist(err) {
		t.Fatalf("expected dangling symlink SecureBootRecovery.efi to be skipped")
	}
}
