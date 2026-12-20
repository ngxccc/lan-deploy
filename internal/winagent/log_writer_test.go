package winagent

import (
	"errors"
	"strings"
	"testing"
)

type errWriter struct {
	err error
}

func (e errWriter) Write(_ []byte) (int, error) {
	return 0, e.err
}

func TestSafeCaptureWriterIgnoresBrokenStdoutHandle(t *testing.T) {
	w := newSafeCaptureWriter(errWriter{err: errors.New("write /dev/stdout: The handle is invalid.")})
	n, err := w.Write([]byte("hello from SYSTEM\n"))
	if err != nil {
		t.Fatalf("expected nil error even with broken mirror handle, got: %v", err)
	}
	if n != len("hello from SYSTEM\n") {
		t.Fatalf("unexpected written byte count: %d", n)
	}
	if got := string(w.Bytes()); !strings.Contains(got, "hello from SYSTEM") {
		t.Fatalf("captured buffer missing output: %q", got)
	}
}
