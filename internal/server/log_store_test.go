package server

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestPostInstallLogStoreBOMTruncationAndDelete(t *testing.T) {
	store := NewPostInstallLogStore(128)
	now := time.Now().UTC().Truncate(time.Second)

	// UTF-8 BOM is stripped cleanly without marking truncated.
	raw := append([]byte{0xEF, 0xBB, 0xBF}, []byte("Xin chào Windows Post-Install\n")...)
	sz, trunc := store.Put("aa-bb-cc-dd-ee-01", raw, now)
	if trunc {
		t.Fatalf("expected short log not truncated")
	}
	got, ok := store.Get("aa-bb-cc-dd-ee-01")
	if !ok || got.SizeBytes != sz || got.Truncated || got.Log != "Xin chào Windows Post-Install\n" {
		t.Fatalf("unexpected stored log: ok=%v got=%+v", ok, got)
	}

	// Oversized multi-byte UTF-8 input truncates cleanly on a valid UTF-8 rune boundary.
	big := []byte(strings.Repeat("Cài đặt driver Tiếng Việt thành công!\n", 10))
	sz2, trunc2 := store.Put("aa-bb-cc-dd-ee-01", big, now.Add(time.Second))
	if !trunc2 {
		t.Fatalf("expected oversized log to truncate")
	}
	if sz2 > 128 {
		t.Fatalf("truncated log exceeded maxBytes=128: got %d", sz2)
	}
	got2, ok := store.Get("aa-bb-cc-dd-ee-01")
	if !ok || !got2.Truncated || !strings.HasPrefix(got2.Log, clientLogTruncatedBanner) {
		t.Fatalf("expected truncated banner, got %+v", got2)
	}
	if !utf8.ValidString(got2.Log) {
		t.Fatalf("truncated log split a UTF-8 rune: %q", got2.Log)
	}

	// Delete clears stored entry.
	store.Delete("aa-bb-cc-dd-ee-01")
	if _, exists := store.Get("aa-bb-cc-dd-ee-01"); exists {
		t.Fatalf("expected log deleted")
	}
}
