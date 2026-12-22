package winagent

import (
	"io"
	"sync"
)

const defaultMaxCaptureLogBytes = 2 << 20 // 2 MiB tail cap per job log

// safeCaptureWriter captures job output in a bounded thread-safe tail buffer and mirrors it to an
// optional writer on a best-effort basis. Under Windows Session 0 Services, os.Stdout
// and os.Stderr have invalid handles ("write /dev/stdout: The handle is invalid."), so
// mirror write errors must never abort os/exec output piping or drop captured logs.
type safeCaptureWriter struct {
	mu       sync.Mutex
	maxBytes int
	buf      []byte
	mirror   io.Writer
}

func newSafeCaptureWriter(mirror io.Writer) *safeCaptureWriter {
	return &safeCaptureWriter{
		maxBytes: defaultMaxCaptureLogBytes,
		mirror:   mirror,
	}
}

func (w *safeCaptureWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.maxBytes <= 0 {
		w.buf = append(w.buf, p...)
	} else if len(p) >= w.maxBytes {
		w.buf = append(w.buf[:0], p[len(p)-w.maxBytes:]...)
	} else {
		if overflow := len(w.buf) + len(p) - w.maxBytes; overflow > 0 {
			copy(w.buf, w.buf[overflow:])
			w.buf = w.buf[:len(w.buf)-overflow]
		}
		w.buf = append(w.buf, p...)
	}
	if w.mirror != nil && w.mirror != io.Discard {
		_, _ = w.mirror.Write(p)
	}
	return len(p), nil
}

func (w *safeCaptureWriter) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]byte, len(w.buf))
	copy(out, w.buf)
	return out
}
