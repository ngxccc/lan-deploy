//go:build windows

package netdiag

import (
	"testing"
	"unsafe"
)

func TestWindowsMibIfRow2Layout(t *testing.T) {
	if got := unsafe.Sizeof(mibIfRow2{}); got != 1352 {
		t.Fatalf("expected MIB_IF_ROW2 size 1352 bytes, got %d", got)
	}
	var row mibIfRow2
	if got := unsafe.Offsetof(row.TransmitLinkSpeed); got != 1192 {
		t.Fatalf("expected TransmitLinkSpeed offset 1192, got %d", got)
	}
	if got := unsafe.Offsetof(row.InErrors); got != 1240 {
		t.Fatalf("expected InErrors offset 1240, got %d", got)
	}
}
