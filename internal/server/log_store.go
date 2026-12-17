package server

import (
	"bytes"
	"sync"
	"time"
	"unicode/utf8"

	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
)

const clientLogTruncatedBanner = "[... log truncated to last 64 KiB ...]\n"

type clientLogEntry struct {
	text      string
	sizeBytes int
	truncated bool
	updatedAt time.Time
}

// PostInstallLogStore holds bounded, UTF-8-safe Windows Post-Install log tails per client.
type PostInstallLogStore struct {
	mu       sync.RWMutex
	maxBytes int
	entries  map[string]clientLogEntry
}

// NewPostInstallLogStore constructs a log store bounded to maxBytes per client
// (defaulting to deploy.MaxPostInstallLogBytes when maxBytes <= 0).
func NewPostInstallLogStore(maxBytes int) *PostInstallLogStore {
	if maxBytes <= 0 {
		maxBytes = deploy.MaxPostInstallLogBytes
	}
	return &PostInstallLogStore{
		maxBytes: maxBytes,
		entries:  make(map[string]clientLogEntry),
	}
}

// Put stores the bounded UTF-8-safe tail of raw for clientID, stripping any leading UTF-8 BOM.
func (s *PostInstallLogStore) Put(clientID string, raw []byte, now time.Time) (sizeBytes int, truncated bool) {
	// Strip optional UTF-8 BOM produced by Windows PowerShell 5.1 Add-Content -Encoding UTF8.
	cleaned := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if len(cleaned) > s.maxBytes {
		tailBudget := s.maxBytes - len(clientLogTruncatedBanner)
		if tailBudget < 0 {
			tailBudget = 0
		}
		start := len(cleaned) - tailBudget
		for start < len(cleaned) && !utf8.RuneStart(cleaned[start]) {
			start++
		}
		cleaned = cleaned[start:]
		truncated = true
	}
	text := string(cleaned)
	if truncated {
		text = clientLogTruncatedBanner + text
	}

	s.mu.Lock()
	s.entries[clientID] = clientLogEntry{
		text:      text,
		sizeBytes: len(text),
		truncated: truncated,
		updatedAt: now,
	}
	s.mu.Unlock()
	return len(text), truncated
}

// Get returns the stored log response for clientID.
func (s *PostInstallLogStore) Get(clientID string) (protocol.ClientLogResponse, bool) {
	s.mu.RLock()
	entry, ok := s.entries[clientID]
	s.mu.RUnlock()
	if !ok {
		return protocol.ClientLogResponse{}, false
	}
	return protocol.ClientLogResponse{
		ClientID:  clientID,
		Log:       entry.text,
		SizeBytes: entry.sizeBytes,
		Truncated: entry.truncated,
		UpdatedAt: entry.updatedAt,
	}, true
}

// Delete removes any stored log entry for clientID.
func (s *PostInstallLogStore) Delete(clientID string) {
	s.mu.Lock()
	delete(s.entries, clientID)
	s.mu.Unlock()
}
