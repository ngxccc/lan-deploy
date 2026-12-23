package server

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	defaultBroadcastSlotSize        = 4 << 20   // 4 MiB per ring slot
	defaultBroadcastRingSlots       = 8         // 8 slots * 4 MiB = 32 MiB per cohort
	defaultBroadcastGlobalCap       = 128 << 20 // 128 MiB global cap across all cohorts
	defaultBroadcastMaxCohorts      = 2         // max 2 active cohorts per file
	defaultBroadcastMinFileSize     = 16 << 20  // bypass broadcast hub for files < 16 MiB
	defaultBroadcastSlowClientGrace = 2 * time.Second
	defaultBroadcastFallbackMax     = 2 // max concurrent fallback seek readers
)

// ImageBroadcastHub fans out sequential reads of large image files to multiple
// concurrent full-GET HTTP clients through bounded per-cohort circular ring buffers.
// Range requests, non-GET requests, and small files bypass straight to http.ServeFile.
type ImageBroadcastHub struct {
	slotSize        int
	ringSlots       int
	globalCapBytes  int64
	maxCohorts      int
	minFileSize     int64
	slowClientGrace time.Duration
	openFile        func(string) (*os.File, error)

	fallbackSem chan struct{}

	mu          sync.Mutex
	cohorts     map[string][]*broadcastCohort
	globalBytes int64
}

// NewImageBroadcastHub constructs an ImageBroadcastHub with production defaults.
func NewImageBroadcastHub() *ImageBroadcastHub {
	return &ImageBroadcastHub{
		slotSize:        defaultBroadcastSlotSize,
		ringSlots:       defaultBroadcastRingSlots,
		globalCapBytes:  defaultBroadcastGlobalCap,
		maxCohorts:      defaultBroadcastMaxCohorts,
		minFileSize:     defaultBroadcastMinFileSize,
		slowClientGrace: defaultBroadcastSlowClientGrace,
		openFile:        os.Open,
		fallbackSem:     make(chan struct{}, defaultBroadcastFallbackMax),
		cohorts:         make(map[string][]*broadcastCohort),
	}
}

type broadcastSlot struct {
	seq  uint64
	off  int64
	data []byte
}

type broadcastSubscriber struct {
	nextSeq     uint64
	offset      int64
	behindSince time.Time
	detached    bool
	detachOff   int64
}

type broadcastCohort struct {
	hub       *ImageBroadcastHub
	path      string
	size      int64
	modTime   time.Time
	ring      []broadcastSlot
	ringSlots int
	slotSize  int
	memBytes  int64

	mu         sync.Mutex
	cond       *sync.Cond
	headSeq    uint64 // next sequence number to produce; valid slots are [tailSeq, headSeq)
	tailSeq    uint64 // oldest sequence number retained in ring
	done       bool
	err        error
	cancel     bool
	r          io.ReadCloser
	f          *os.File // non-nil only when r is an *os.File (for fadvise)
	lastAdvise int64
	subs       map[*broadcastSubscriber]struct{}
	closed     bool
}

// ServeFile serves target using the broadcast hub when eligible, otherwise delegating to http.ServeFile.
func (h *ImageBroadcastHub) ServeFile(w http.ResponseWriter, r *http.Request, target string) {
	if h == nil || r.Method != http.MethodGet || r.Header.Get("Range") != "" {
		http.ServeFile(w, r, target)
		return
	}

	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() || info.Size() < h.minFileSize {
		http.ServeFile(w, r, target)
		return
	}

	openFn := h.openFile
	if openFn == nil {
		openFn = os.Open
	}
	openReader := func() (io.ReadCloser, error) {
		return openFn(target)
	}
	h.ServeReaderCohort(w, r, target, target, info.Size(), info.ModTime(), openReader, func() {
		http.ServeFile(w, r, target)
	})
}

// ServeReaderCohort fans out sequential reads of a large reader/extent (such as boot.wim inside a WinPE ISO)
// to concurrent full-GET HTTP clients through the bounded ring buffer and global memory cap.
// Range requests, non-GET requests, and files smaller than minFileSize invoke fallback.
func (h *ImageBroadcastHub) ServeReaderCohort(
	w http.ResponseWriter,
	r *http.Request,
	key string,
	name string,
	size int64,
	modTime time.Time,
	openReader func() (io.ReadCloser, error),
	fallback func(),
) {
	if h == nil || r.Method != http.MethodGet || r.Header.Get("Range") != "" || size < h.minFileSize || openReader == nil {
		if fallback != nil {
			fallback()
		}
		return
	}

	cohort, sub := h.joinOrCreateReaderCohort(key, size, modTime, openReader)
	if cohort == nil {
		if fallback != nil {
			fallback()
		}
		return
	}

	ctype := mime.TypeByExtension(filepath.Ext(name))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Last-Modified", modTime.UTC().Format(http.TimeFormat))
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusOK)

	ctx := r.Context()
	buf := make([]byte, cohort.slotSize)

	detached, detachOff := cohort.streamSubscriber(ctx, sub, w, buf)
	cohort.removeSubscriber(sub)

	if detached && detachOff < size && ctx.Err() == nil {
		h.serveFallbackReaderSeek(ctx, openReader, detachOff, size, w, buf)
	}
}

func (h *ImageBroadcastHub) cohortMemBytes() int64 {
	return int64(h.ringSlots) * int64(h.slotSize)
}

func (h *ImageBroadcastHub) joinExistingCohortLocked(key string, size int64, modTime time.Time) (*broadcastCohort, *broadcastSubscriber) {
	list := h.cohorts[key]
	for _, c := range list {
		if !c.modTime.Equal(modTime) || c.size != size {
			continue
		}
		c.mu.Lock()
		canJoin := !c.done && !c.cancel && c.tailSeq == 0 && len(c.subs) > 0
		if canJoin {
			sub := &broadcastSubscriber{}
			c.subs[sub] = struct{}{}
			c.mu.Unlock()
			return c, sub
		}
		c.mu.Unlock()
	}
	return nil, nil
}

func (h *ImageBroadcastHub) joinOrCreateReaderCohort(
	key string,
	size int64,
	modTime time.Time,
	openReader func() (io.ReadCloser, error),
) (*broadcastCohort, *broadcastSubscriber) {
	h.mu.Lock()
	if c, sub := h.joinExistingCohortLocked(key, size, modTime); c != nil {
		h.mu.Unlock()
		return c, sub
	}
	memBytes := h.cohortMemBytes()
	if len(h.cohorts[key]) >= h.maxCohorts || h.globalBytes+memBytes > h.globalCapBytes {
		h.mu.Unlock()
		return nil, nil
	}
	h.mu.Unlock()

	// Open the underlying reader outside h.mu so disk I/O never blocks other cohorts.
	rc, err := openReader()
	if err != nil {
		return nil, nil
	}

	h.mu.Lock()
	// Re-check after unlocked open: join a peer cohort if one started in the meantime.
	if c, sub := h.joinExistingCohortLocked(key, size, modTime); c != nil {
		h.mu.Unlock()
		_ = rc.Close()
		return c, sub
	}
	list := h.cohorts[key]
	if len(list) >= h.maxCohorts || h.globalBytes+memBytes > h.globalCapBytes {
		h.mu.Unlock()
		_ = rc.Close()
		return nil, nil
	}

	var osFile *os.File
	if f, ok := rc.(*os.File); ok {
		osFile = f
		adviseSequential(f)
	}

	ring := make([]broadcastSlot, h.ringSlots)
	for i := range ring {
		ring[i].data = make([]byte, 0, h.slotSize)
	}

	sub := &broadcastSubscriber{}
	c := &broadcastCohort{
		hub:       h,
		path:      key,
		size:      size,
		modTime:   modTime,
		ring:      ring,
		ringSlots: h.ringSlots,
		slotSize:  h.slotSize,
		memBytes:  memBytes,
		r:         rc,
		f:         osFile,
		subs:      map[*broadcastSubscriber]struct{}{sub: {}},
	}
	c.cond = sync.NewCond(&c.mu)

	h.cohorts[key] = append(list, c)
	h.globalBytes += memBytes
	h.mu.Unlock()

	go c.runProducer()
	return c, sub
}

func (h *ImageBroadcastHub) retireCohort(c *broadcastCohort) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.cohorts[c.path]
	for i, existing := range list {
		if existing == c {
			list = append(list[:i], list[i+1:]...)
			if len(list) == 0 {
				delete(h.cohorts, c.path)
			} else {
				h.cohorts[c.path] = list
			}
			h.globalBytes -= c.memBytes
			if h.globalBytes < 0 {
				h.globalBytes = 0
			}
			return
		}
	}
}

func (c *broadcastCohort) runProducer() {
	defer func() {
		c.mu.Lock()
		c.done = true
		if c.r != nil {
			_ = c.r.Close()
			c.r = nil
		}
		c.f = nil
		c.closed = true
		c.cond.Broadcast()
		c.mu.Unlock()
		c.hub.retireCohort(c)
	}()

	var seq uint64
	var off int64
	tmp := make([]byte, c.slotSize)

	for {
		c.mu.Lock()
		for {
			if c.cancel || len(c.subs) == 0 {
				c.cancel = true
				c.mu.Unlock()
				return
			}
			c.advanceTailLocked()
			if c.headSeq-c.tailSeq < uint64(c.ringSlots) {
				break
			}
			earliest, detachedAny := c.checkSlowSubscribersLocked(time.Now())
			if detachedAny {
				c.cond.Broadcast()
				continue
			}
			if !earliest.IsZero() {
				wait := time.Until(earliest)
				if wait <= 0 {
					continue
				}
				timer := time.AfterFunc(wait, func() {
					c.mu.Lock()
					c.cond.Broadcast()
					c.mu.Unlock()
				})
				c.cond.Wait()
				timer.Stop()
			} else {
				c.cond.Wait()
			}
		}
		r := c.r
		c.mu.Unlock()

		if r == nil {
			return
		}

		n, err := io.ReadFull(r, tmp)
		if n > 0 {
			c.mu.Lock()
			if c.cancel || len(c.subs) == 0 {
				c.cancel = true
				c.mu.Unlock()
				return
			}
			slotIdx := int(seq % uint64(c.ringSlots))
			slot := &c.ring[slotIdx]
			slot.seq = seq
			slot.off = off
			slot.data = append(slot.data[:0], tmp[:n]...)
			seq++
			off += int64(n)
			c.headSeq = seq
			c.cond.Broadcast()
			c.mu.Unlock()
		}

		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return
			}
			c.mu.Lock()
			c.err = err
			c.mu.Unlock()
			return
		}
	}
}

func (c *broadcastCohort) advanceTailLocked() {
	if len(c.subs) == 0 {
		return
	}
	var minSeq uint64
	first := true
	for sub := range c.subs {
		if sub.detached {
			continue
		}
		if first || sub.nextSeq < minSeq {
			minSeq = sub.nextSeq
			first = false
		}
	}
	if first || minSeq <= c.tailSeq {
		return
	}
	c.tailSeq = minSeq
	newMinOff := int64(minSeq) * int64(c.slotSize)
	if c.f != nil && newMinOff > c.lastAdvise {
		adviseDontNeed(c.f, c.lastAdvise, newMinOff-c.lastAdvise)
		c.lastAdvise = newMinOff
	}
}

func (c *broadcastCohort) checkSlowSubscribersLocked(now time.Time) (earliest time.Time, detachedAny bool) {
	grace := c.hub.slowClientGrace
	for sub := range c.subs {
		if sub.detached || sub.nextSeq > c.tailSeq {
			sub.behindSince = time.Time{}
			continue
		}
		if sub.behindSince.IsZero() {
			sub.behindSince = now
		}
		deadline := sub.behindSince.Add(grace)
		if !now.Before(deadline) {
			sub.detached = true
			sub.detachOff = sub.offset
			delete(c.subs, sub)
			detachedAny = true
			continue
		}
		if earliest.IsZero() || deadline.Before(earliest) {
			earliest = deadline
		}
	}
	return earliest, detachedAny
}

func (c *broadcastCohort) streamSubscriber(ctx interface{ Done() <-chan struct{} }, sub *broadcastSubscriber, w io.Writer, buf []byte) (detached bool, detachOff int64) {
	stopCancel := make(chan struct{})
	defer close(stopCancel)

	go func() {
		select {
		case <-ctx.Done():
			c.mu.Lock()
			c.cond.Broadcast()
			c.mu.Unlock()
		case <-stopCancel:
		}
	}()

	for {
		c.mu.Lock()
		for {
			if sub.detached {
				off := sub.detachOff
				c.mu.Unlock()
				return true, off
			}
			if err := ctx.Done(); err != nil {
				select {
				case <-err:
					c.mu.Unlock()
					return false, sub.offset
				default:
				}
			}
			if sub.nextSeq < c.headSeq {
				if sub.nextSeq < c.tailSeq {
					sub.detached = true
					sub.detachOff = sub.offset
					delete(c.subs, sub)
					c.cond.Broadcast()
					c.mu.Unlock()
					return true, sub.detachOff
				}
				break
			}
			if c.done {
				c.mu.Unlock()
				return false, sub.offset
			}
			c.cond.Wait()
		}

		slot := &c.ring[int(sub.nextSeq%uint64(c.ringSlots))]
		n := copy(buf, slot.data)
		sub.nextSeq++
		sub.offset += int64(n)
		sub.behindSince = time.Time{}
		c.advanceTailLocked()
		c.cond.Broadcast()
		c.mu.Unlock()

		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return false, sub.offset
			}
		}
	}
}

func (c *broadcastCohort) removeSubscriber(sub *broadcastSubscriber) {
	c.mu.Lock()
	delete(c.subs, sub)
	if len(c.subs) == 0 {
		c.cancel = true
	}
	c.advanceTailLocked()
	c.cond.Broadcast()
	c.mu.Unlock()
}

func (h *ImageBroadcastHub) serveFallbackReaderSeek(
	ctx interface{ Done() <-chan struct{} },
	openReader func() (io.ReadCloser, error),
	offset, size int64,
	w io.Writer,
	buf []byte,
) {
	if offset >= size || openReader == nil {
		return
	}
	select {
	case h.fallbackSem <- struct{}{}:
		defer func() { <-h.fallbackSem }()
	case <-ctx.Done():
		return
	}

	rc, err := openReader()
	if err != nil {
		return
	}
	defer func() { _ = rc.Close() }()

	if seeker, ok := rc.(io.Seeker); ok {
		if _, err := seeker.Seek(offset, io.SeekStart); err != nil {
			return
		}
	} else if offset > 0 {
		if _, err := io.CopyN(io.Discard, rc, offset); err != nil {
			return
		}
	}
	if f, ok := rc.(*os.File); ok {
		adviseSequential(f)
	}

	remaining := size - offset
	for remaining > 0 {
		select {
		case <-ctx.Done():
			return
		default:
		}
		toRead := int64(len(buf))
		if toRead > remaining {
			toRead = remaining
		}
		n, err := rc.Read(buf[:toRead])
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			remaining -= int64(n)
		}
		if err != nil {
			return
		}
	}
}
