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
	f          *os.File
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

	cohort, sub := h.joinOrCreateCohort(target, info)
	if cohort == nil {
		http.ServeFile(w, r, target)
		return
	}

	ctype := mime.TypeByExtension(filepath.Ext(target))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Last-Modified", info.ModTime().UTC().Format(http.TimeFormat))
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusOK)

	ctx := r.Context()
	buf := make([]byte, cohort.slotSize)

	detached, detachOff := cohort.streamSubscriber(ctx, sub, w, buf)
	cohort.removeSubscriber(sub)

	if detached && detachOff < info.Size() && ctx.Err() == nil {
		h.serveFallbackSeek(ctx, target, detachOff, info.Size(), w, buf)
	}
}

func (h *ImageBroadcastHub) cohortMemBytes() int64 {
	return int64(h.ringSlots) * int64(h.slotSize)
}

func (h *ImageBroadcastHub) joinOrCreateCohort(target string, info os.FileInfo) (*broadcastCohort, *broadcastSubscriber) {
	h.mu.Lock()
	list := h.cohorts[target]

	// Try to join an existing cohort that still retains slot 0 (full file from start).
	for _, c := range list {
		if !c.modTime.Equal(info.ModTime()) || c.size != info.Size() {
			continue
		}
		c.mu.Lock()
		canJoin := !c.done && !c.cancel && c.tailSeq == 0 && len(c.subs) > 0
		if canJoin {
			sub := &broadcastSubscriber{}
			c.subs[sub] = struct{}{}
			c.mu.Unlock()
			h.mu.Unlock()
			return c, sub
		}
		c.mu.Unlock()
	}

	memBytes := h.cohortMemBytes()
	if len(list) >= h.maxCohorts || h.globalBytes+memBytes > h.globalCapBytes {
		h.mu.Unlock()
		return nil, nil
	}

	openFn := h.openFile
	if openFn == nil {
		openFn = os.Open
	}
	f, err := openFn(target)
	if err != nil {
		h.mu.Unlock()
		return nil, nil
	}
	adviseSequential(f)

	ring := make([]broadcastSlot, h.ringSlots)
	for i := range ring {
		ring[i].data = make([]byte, 0, h.slotSize)
	}

	sub := &broadcastSubscriber{}
	c := &broadcastCohort{
		hub:       h,
		path:      target,
		size:      info.Size(),
		modTime:   info.ModTime(),
		ring:      ring,
		ringSlots: h.ringSlots,
		slotSize:  h.slotSize,
		memBytes:  memBytes,
		f:         f,
		subs:      map[*broadcastSubscriber]struct{}{sub: {}},
	}
	c.cond = sync.NewCond(&c.mu)

	h.cohorts[target] = append(list, c)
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
		if c.f != nil {
			_ = c.f.Close()
			c.f = nil
		}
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
		f := c.f
		c.mu.Unlock()

		if f == nil {
			return
		}

		n, err := io.ReadFull(f, tmp)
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

func (h *ImageBroadcastHub) serveFallbackSeek(ctx interface{ Done() <-chan struct{} }, target string, offset, size int64, w io.Writer, buf []byte) {
	if offset >= size {
		return
	}
	select {
	case h.fallbackSem <- struct{}{}:
		defer func() { <-h.fallbackSem }()
	case <-ctx.Done():
		return
	}

	openFn := h.openFile
	if openFn == nil {
		openFn = os.Open
	}
	f, err := openFn(target)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return
	}
	adviseSequential(f)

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
		n, err := f.Read(buf[:toRead])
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
