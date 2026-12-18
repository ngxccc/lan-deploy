package server

import (
	"bytes"
	"strings"
	"sync"
	"time"
)

const defaultConsoleLogCapacity = 500

// ConsoleLogEntry represents a single captured server console log line.
type ConsoleLogEntry struct {
	Seq       uint64 `json:"seq"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Message   string `json:"message"`
}

// ConsoleLogHub captures server stdout/log lines into a bounded ring buffer and fans them
// out non-blockingly to live SSE subscribers.
type ConsoleLogHub struct {
	mu      sync.Mutex
	maxSize int
	nextSeq uint64
	entries []ConsoleLogEntry
	partial bytes.Buffer
	subs    map[chan ConsoleLogEntry]struct{}
}

// NewConsoleLogHub creates a bounded thread-safe console log capture hub.
func NewConsoleLogHub(maxEntries int) *ConsoleLogHub {
	if maxEntries <= 0 {
		maxEntries = defaultConsoleLogCapacity
	}
	return &ConsoleLogHub{
		maxSize: maxEntries,
		entries: make([]ConsoleLogEntry, 0, minInt(maxEntries, 128)),
		subs:    make(map[chan ConsoleLogEntry]struct{}),
	}
}

// Write implements io.Writer so ConsoleLogHub can be plugged directly into log.SetOutput / io.MultiWriter.
func (h *ConsoleLogHub) Write(p []byte) (int, error) {
	if h == nil || len(p) == 0 {
		return len(p), nil
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.partial.Write(p)
	for {
		buf := h.partial.Bytes()
		idx := bytes.IndexByte(buf, '\n')
		if idx < 0 {
			// Guard against pathological unbounded lines without newlines.
			if h.partial.Len() > 8192 {
				line := string(h.partial.Next(h.partial.Len()))
				h.appendLocked(line)
			}
			break
		}
		raw := string(h.partial.Next(idx + 1))
		h.appendLocked(raw)
	}
	return len(p), nil
}

func (h *ConsoleLogHub) appendLocked(rawLine string) {
	line := strings.TrimRight(rawLine, "\r\n")
	if strings.TrimSpace(line) == "" {
		return
	}

	ts, msg := parseConsoleLogLine(line, time.Now())
	h.nextSeq++
	entry := ConsoleLogEntry{
		Seq:       h.nextSeq,
		Timestamp: ts,
		Level:     classifyConsoleLevel(msg),
		Message:   msg,
	}

	if len(h.entries) >= h.maxSize {
		copy(h.entries, h.entries[1:])
		h.entries[len(h.entries)-1] = entry
	} else {
		h.entries = append(h.entries, entry)
	}

	for ch := range h.subs {
		select {
		case ch <- entry:
		default:
			// Drop oldest queued line for slow subscriber so server logging never blocks.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- entry:
			default:
			}
		}
	}
}

// Entries returns a snapshot copy of all buffered console log entries.
func (h *ConsoleLogHub) Entries() []ConsoleLogEntry {
	if h == nil {
		return []ConsoleLogEntry{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]ConsoleLogEntry, len(h.entries))
	copy(out, h.entries)
	return out
}

// MaxEntries returns the configured ring buffer capacity.
func (h *ConsoleLogHub) MaxEntries() int {
	if h == nil {
		return 0
	}
	return h.maxSize
}

// Clear empties the buffered console history.
func (h *ConsoleLogHub) Clear() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries = h.entries[:0]
	h.partial.Reset()
}

// Subscribe registers a live console log listener and returns a channel plus an unsubscribe function.
func (h *ConsoleLogHub) Subscribe() (<-chan ConsoleLogEntry, func()) {
	ch := make(chan ConsoleLogEntry, 64)
	if h == nil {
		return ch, func() {}
	}
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs, ch)
			h.mu.Unlock()
		})
	}
}

// parseConsoleLogLine extracts Go's standard "YYYY/MM/DD HH:MM:SS " prefix if present.
func parseConsoleLogLine(line string, now time.Time) (string, string) {
	// Go log.LstdFlags prefix: "2026/12/18 10:55:01 message..." (20 bytes)
	if len(line) >= 20 &&
		line[4] == '/' && line[7] == '/' && line[10] == ' ' &&
		line[13] == ':' && line[16] == ':' && line[19] == ' ' {
		return line[11:19], strings.TrimSpace(line[20:])
	}
	return now.Format("15:04:05"), line
}

func classifyConsoleLevel(msg string) string {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "lỗi") ||
		strings.Contains(lower, "error") ||
		strings.Contains(lower, "thất bại") ||
		strings.Contains(lower, "failed"):
		return "err"
	case strings.Contains(lower, "[cảnh báo]") ||
		strings.Contains(lower, "cảnh báo") ||
		strings.Contains(lower, "warn") ||
		strings.Contains(lower, "bỏ qua"):
		return "warn"
	case strings.Contains(lower, "đã mở") ||
		strings.Contains(lower, "đã gắn") ||
		strings.Contains(lower, "đã khôi phục") ||
		strings.Contains(lower, "sẵn sàng") ||
		strings.Contains(lower, "đã dừng an toàn"):
		return "ok"
	default:
		return "info"
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
