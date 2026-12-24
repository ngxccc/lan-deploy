package server

import (
	"bytes"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

const (
	clientLogTruncatedBanner = "[... log truncated to last 64 KiB ...]\n"
	pxeLogSectionHeader      = "=== [1/2] NHẬT KÝ BUNG ẢNH (PXE CLIENT) ===\n"
	postInstallSectionHeader = "=== [2/2] NHẬT KÝ WINDOWS POST-INSTALL ===\n"
)

type clientLogEntry struct {
	pxeText              string
	pxeTruncated         bool
	postInstallText      string
	postInstallTruncated bool
	updatedAt            time.Time
}

// PostInstallLogStore holds bounded, UTF-8-safe client log tails per client,
// keeping Linux PXE deploy logs and Windows Post-Install logs separated so
// Post-Install uploads do not overwrite the PXE deploy trace.
type PostInstallLogStore struct {
	mu       sync.RWMutex
	maxBytes int
	entries  map[string]clientLogEntry
}

// NewPostInstallLogStore constructs a log store bounded to maxBytes per log stream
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

func (s *PostInstallLogStore) normalizePayload(raw []byte) (string, bool) {
	// Strip optional leading UTF-8 BOM from uploaded Windows log files.
	cleaned := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	truncated := false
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
	return text, truncated
}

// Put stores the bounded UTF-8-safe tail of raw for clientID under the default
// Post-Install log stream, stripping any leading UTF-8 BOM.
func (s *PostInstallLogStore) Put(clientID string, raw []byte, now time.Time) (sizeBytes int, truncated bool) {
	return s.PutWithSource(clientID, "", raw, now)
}

// PutWithSource stores the bounded UTF-8-safe tail of raw for clientID in the
// stream matching source ("pxe" vs "postinstall"/default).
func (s *PostInstallLogStore) PutWithSource(clientID, source string, raw []byte, now time.Time) (sizeBytes int, truncated bool) {
	text, truncated := s.normalizePayload(raw)
	normalizedSource := strings.ToLower(strings.TrimSpace(source))

	s.mu.Lock()
	entry := s.entries[clientID]
	if normalizedSource == contract.ClientLogSourcePXE {
		entry.pxeText = text
		entry.pxeTruncated = truncated
	} else {
		entry.postInstallText = text
		entry.postInstallTruncated = truncated
	}
	entry.updatedAt = now
	s.entries[clientID] = entry
	s.mu.Unlock()
	return len(text), truncated
}

// Get returns the stored log response for clientID, combining PXE and
// Post-Install logs with clear section headers when both are present.
func (s *PostInstallLogStore) Get(clientID string) (contract.ClientLogResponse, bool) {
	s.mu.RLock()
	entry, ok := s.entries[clientID]
	s.mu.RUnlock()
	if !ok {
		return contract.ClientLogResponse{}, false
	}
	var text string
	switch {
	case entry.pxeText != "" && entry.postInstallText != "":
		text = pxeLogSectionHeader + strings.TrimRight(entry.pxeText, "\n") + "\n\n" + postInstallSectionHeader + entry.postInstallText
	case entry.pxeText != "":
		text = entry.pxeText
	default:
		text = entry.postInstallText
	}
	return contract.ClientLogResponse{
		ClientID:  clientID,
		Log:       text,
		SizeBytes: len(text),
		Truncated: entry.pxeTruncated || entry.postInstallTruncated,
		UpdatedAt: entry.updatedAt,
	}, true
}

// Delete removes any stored log entry for clientID.
func (s *PostInstallLogStore) Delete(clientID string) {
	s.mu.Lock()
	delete(s.entries, clientID)
	s.mu.Unlock()
}
