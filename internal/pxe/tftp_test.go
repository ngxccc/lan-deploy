package pxe

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTFTPAssetCacheHitAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ipxe.efi")
	initial := []byte("EFI-V1-PAYLOAD")
	if err := os.WriteFile(path, initial, 0o644); err != nil {
		t.Fatal(err)
	}
	info1, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	cache := newTFTPAssetCache(tftpAssetCacheMaxTotalBytes)
	key1 := tftpAssetCacheKey{path: path, size: info1.Size(), modTimeNano: info1.ModTime().UnixNano()}
	if _, ok := cache.get(key1); ok {
		t.Fatal("expected cache miss on empty cache")
	}

	cache.put(key1, initial)
	got, ok := cache.get(key1)
	if !ok || !bytes.Equal(got, initial) {
		t.Fatalf("expected cache hit with %q, got ok=%v data=%q", initial, ok, got)
	}

	// Changing mtime invalidates cache key.
	later := info1.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	info2, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	key2 := tftpAssetCacheKey{path: path, size: info2.Size(), modTimeNano: info2.ModTime().UnixNano()}
	if _, ok := cache.get(key2); ok {
		t.Fatal("expected cache miss after mtime change")
	}

	// Changing size invalidates cache key.
	updated := []byte("EFI-V2-LONGER-PAYLOAD")
	if err := os.WriteFile(path, updated, 0o644); err != nil {
		t.Fatal(err)
	}
	info3, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	key3 := tftpAssetCacheKey{path: path, size: info3.Size(), modTimeNano: info3.ModTime().UnixNano()}
	if _, ok := cache.get(key3); ok {
		t.Fatal("expected cache miss after size change")
	}

	// Verify openTFTPTarget serves cached content and updates on rewrite.
	pxeDir := filepath.Join(dir, "pxe")
	if err := os.MkdirAll(pxeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pxeDir, "ipxe.efi"), updated, 0o644); err != nil {
		t.Fatal(err)
	}
	svc := &Service{cfg: Config{BootAssetsDir: dir}}
	rc, size, errCode, errMsg := svc.openTFTPTarget("ipxe.efi")
	if errCode != 0 || rc == nil {
		t.Fatalf("openTFTPTarget failed: %d %s", errCode, errMsg)
	}
	body, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || size != int64(len(updated)) || !bytes.Equal(body, updated) {
		t.Fatalf("unexpected openTFTPTarget result: size=%d body=%q err=%v", size, body, err)
	}
}
