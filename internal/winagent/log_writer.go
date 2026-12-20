package winagent

import (
	"bytes"
	"io"
	"sync"
)

// safeCaptureWriter captures job output in a thread-safe buffer and mirrors it to an
// optional writer on a best-effort basis. Under Windows Session 0 Services, os.Stdout
// and os.Stderr have invalid handles ("write /dev/stdout: The handle is invalid."), so
// mirror write errors must never abort os/exec output piping or drop captured logs.
type safeCaptureWriter struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	mirror io.Writer
}

func newSafeCaptureWriter(mirror io.Writer) *safeCaptureWriter {
	return &safeCaptureWriter{mirror: mirror}
}

func (w *safeCaptureWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.buf.Write(p)
	if w.mirror != nil && w.mirror != io.Discard {
		_, _ = w.mirror.Write(p)
	}
	return len(p), nil
}

func (w *safeCaptureWriter) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]byte, w.buf.Len())
	copy(out, w.buf.Bytes())
	return out
}

func (w *safeCaptureWriter) Len() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Len()
}
