package server

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func createTestImageFile(t *testing.T, dir, name string, size int) (string, [32]byte) {
	t.Helper()
	path := filepath.Join(dir, name)
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*31 + 17) & 0xff)
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatalf("write test image: %v", err)
	}
	return path, sha256.Sum256(buf)
}

func TestImageBroadcastHubConcurrentClients(t *testing.T) {
	dir := t.TempDir()
	const fileSize = 2 << 20 // 2 MiB
	path, wantSum := createTestImageFile(t, dir, "win11.wim", fileSize)

	hub := NewImageBroadcastHub()
	hub.slotSize = 128 << 10 // 128 KiB
	hub.ringSlots = 8
	hub.minFileSize = 64 << 10
	hub.slowClientGrace = 2 * time.Second

	var opens atomic.Int32
	hub.openFile = func(p string) (*os.File, error) {
		opens.Add(1)
		return os.Open(p)
	}

	const numClients = 8
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	// Join all 8 clients onto the cohort while verifying a single producer open.
	type clientSub struct {
		cohort *broadcastCohort
		sub    *broadcastSubscriber
		rec    *httptest.ResponseRecorder
	}
	openFn := func() (io.ReadCloser, error) { return hub.openFile(path) }
	subs := make([]clientSub, numClients)
	for i := 0; i < numClients; i++ {
		c, s := hub.joinOrCreateReaderCohort(path, info.Size(), info.ModTime(), openFn)
		if c == nil || s == nil {
			t.Fatalf("client %d failed to join cohort", i)
		}
		subs[i] = clientSub{cohort: c, sub: s, rec: httptest.NewRecorder()}
	}

	if got := opens.Load(); got != 1 {
		t.Fatalf("expected 1 producer file open for %d clients, got %d", numClients, got)
	}

	var wg sync.WaitGroup
	errs := make(chan error, numClients)
	for i := 0; i < numClients; i++ {
		cs := subs[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, cs.cohort.slotSize)
			req := httptest.NewRequest(http.MethodGet, "/images/win11.wim", nil)
			detached, detachOff := cs.cohort.streamSubscriber(req.Context(), cs.sub, cs.rec, buf)
			cs.cohort.removeSubscriber(cs.sub)
			if detached {
				hub.serveFallbackReaderSeek(req.Context(), openFn, detachOff, info.Size(), cs.rec, buf)
			}
			gotSum := sha256.Sum256(cs.rec.Body.Bytes())
			if gotSum != wantSum {
				errs <- io.ErrShortBuffer
			}
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("client SHA-256 mismatch: %v", err)
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("expected total 1 file open across all clients, got %d", got)
	}

	// Verify cohort is retired and file is closed promptly.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		hub.mu.Lock()
		n := len(hub.cohorts)
		mem := hub.globalBytes
		hub.mu.Unlock()
		if n == 0 && mem == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected cohort to retire and release globalBytes")
}

type blockingWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	blockAt int
	blocked chan struct{}
	release chan struct{}
	once    sync.Once
}

func (bw *blockingWriter) Write(p []byte) (int, error) {
	bw.mu.Lock()
	shouldBlock := bw.blockAt >= 0 && bw.buf.Len() >= bw.blockAt
	bw.mu.Unlock()
	if shouldBlock {
		bw.once.Do(func() { close(bw.blocked) })
		<-bw.release
	}
	bw.mu.Lock()
	defer bw.mu.Unlock()
	return bw.buf.Write(p)
}

func (bw *blockingWriter) Bytes() []byte {
	bw.mu.Lock()
	defer bw.mu.Unlock()
	return append([]byte(nil), bw.buf.Bytes()...)
}

func TestImageBroadcastHubSlowClientDetach(t *testing.T) {
	dir := t.TempDir()
	const fileSize = 512 << 10 // 512 KiB
	path, wantSum := createTestImageFile(t, dir, "slow.wim", fileSize)

	hub := NewImageBroadcastHub()
	hub.slotSize = 32 << 10 // 32 KiB
	hub.ringSlots = 4       // 128 KiB ring -> forces wrap/detach on 512 KiB file
	hub.minFileSize = 16 << 10
	hub.slowClientGrace = 80 * time.Millisecond

	var opens atomic.Int32
	hub.openFile = func(p string) (*os.File, error) {
		opens.Add(1)
		return os.Open(p)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	openFn := func() (io.ReadCloser, error) { return hub.openFile(path) }
	cFast, sFast := hub.joinOrCreateReaderCohort(path, info.Size(), info.ModTime(), openFn)
	cSlow, sSlow := hub.joinOrCreateReaderCohort(path, info.Size(), info.ModTime(), openFn)
	if cFast != cSlow {
		t.Fatalf("expected fast and slow clients to share the same cohort")
	}

	slowW := &blockingWriter{
		blockAt: 32 << 10,
		blocked: make(chan struct{}),
		release: make(chan struct{}),
	}
	fastW := &bytes.Buffer{}

	var wg sync.WaitGroup
	fastDone := make(chan struct{})
	slowDetached := make(chan bool, 1)

	req := httptest.NewRequest(http.MethodGet, "/images/slow.wim", nil)

	wg.Add(2)
	go func() {
		defer wg.Done()
		buf := make([]byte, cFast.slotSize)
		detached, detachOff := cFast.streamSubscriber(req.Context(), sFast, fastW, buf)
		cFast.removeSubscriber(sFast)
		if detached {
			hub.serveFallbackReaderSeek(req.Context(), openFn, detachOff, info.Size(), fastW, buf)
		}
		close(fastDone)
	}()

	go func() {
		defer wg.Done()
		buf := make([]byte, cSlow.slotSize)
		detached, detachOff := cSlow.streamSubscriber(req.Context(), sSlow, slowW, buf)
		cSlow.removeSubscriber(sSlow)
		slowDetached <- detached
		if detached {
			hub.serveFallbackReaderSeek(req.Context(), openFn, detachOff, info.Size(), slowW, buf)
		}
	}()

	// Fast client must finish even while slow client is still blocked.
	select {
	case <-fastDone:
	case <-time.After(3 * time.Second):
		close(slowW.release)
		t.Fatal("fast client was blocked by slow client")
	}

	close(slowW.release)
	wg.Wait()

	if !<-slowDetached {
		t.Fatalf("expected slow client to be detached after slowClientGrace")
	}
	if opens.Load() < 2 {
		t.Fatalf("expected fallback seek reader to open file again, opens=%d", opens.Load())
	}
	if sha256.Sum256(fastW.Bytes()) != wantSum {
		t.Fatalf("fast client SHA-256 mismatch (len=%d)", fastW.Len())
	}
	if sha256.Sum256(slowW.Bytes()) != wantSum {
		t.Fatalf("slow client SHA-256 mismatch (len=%d)", len(slowW.Bytes()))
	}
}

func TestImageBroadcastHubRangeBypass(t *testing.T) {
	dir := t.TempDir()
	const fileSize = 256 << 10
	path, _ := createTestImageFile(t, dir, "range.wim", fileSize)

	hub := NewImageBroadcastHub()
	hub.minFileSize = 16 << 10

	var opens atomic.Int32
	hub.openFile = func(p string) (*os.File, error) {
		opens.Add(1)
		return os.Open(p)
	}

	req := httptest.NewRequest(http.MethodGet, "/images/range.wim", nil)
	req.Header.Set("Range", "bytes=0-1023")
	rec := httptest.NewRecorder()

	hub.ServeFile(rec, req, path)

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", rec.Code)
	}
	if rec.Body.Len() != 1024 {
		t.Fatalf("expected 1024 bytes, got %d", rec.Body.Len())
	}
	if got := opens.Load(); got != 0 {
		t.Fatalf("expected Range request to bypass broadcast hub (0 hub opens), got %d", got)
	}
}

func TestServeReaderCohortConcurrentClients(t *testing.T) {
	payload := bytes.Repeat([]byte("WINPE-BOOT-WIM-"), 16*1024) // ~240 KiB
	wantSum := sha256.Sum256(payload)
	modTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	hub := NewImageBroadcastHub()
	hub.slotSize = 32 << 10
	hub.ringSlots = 16
	hub.globalCapBytes = 4 << 20
	hub.minFileSize = 16 << 10

	var opens atomic.Int32
	openReader := func() (io.ReadCloser, error) {
		opens.Add(1)
		return io.NopCloser(bytes.NewReader(payload)), nil
	}

	const numClients = 6
	var wg sync.WaitGroup
	errs := make(chan error, numClients)

	// Join all clients on the cohort first (simulating boot storm) and stream concurrently.
	subs := make([]struct {
		c *broadcastCohort
		s *broadcastSubscriber
	}, numClients)
	for i := 0; i < numClients; i++ {
		c, s := hub.joinOrCreateReaderCohort("winpe.iso#sources/boot.wim", int64(len(payload)), modTime, openReader)
		if c == nil || s == nil {
			t.Fatalf("client %d failed to join reader cohort", i)
		}
		subs[i].c = c
		subs[i].s = s
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("expected 1 underlying reader open for %d cohort clients, got %d", numClients, got)
	}

	for i := 0; i < numClients; i++ {
		cs := subs[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, cs.c.slotSize)
			var out bytes.Buffer
			req := httptest.NewRequest(http.MethodGet, "/winpe/file?path=sources/boot.wim", nil)
			detached, detachOff := cs.c.streamSubscriber(req.Context(), cs.s, &out, buf)
			cs.c.removeSubscriber(cs.s)
			if detached {
				hub.serveFallbackReaderSeek(req.Context(), openReader, detachOff, int64(len(payload)), &out, buf)
			}
			if sha256.Sum256(out.Bytes()) != wantSum {
				errs <- io.ErrShortBuffer
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("reader cohort client mismatch: %v", err)
	}
}
