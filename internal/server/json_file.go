package server

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// readJSONFileBounded reads and unmarshals a JSON file capped at maxBytes.
// Returns (false, nil) when the file does not exist.
func readJSONFileBounded(path string, maxBytes int64, label string, dst any) (exists bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("mở file %s %q: %w", label, path, err)
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return false, fmt.Errorf("đọc file %s %q: %w", label, path, err)
	}
	if int64(len(raw)) > maxBytes {
		return false, fmt.Errorf("file %s %q vượt quá giới hạn %d bytes", label, path, maxBytes)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false, fmt.Errorf("parse JSON %q: %w", path, err)
	}
	return true, nil
}

const atomicRenameMaxRetries = 3

// writeJSONFileAtomic marshals v as indented JSON and atomically replaces path via temp file + fsync + chmod 0600 + rename.
// Retries rename up to 3 times with short backoff for transient Windows file locks (AV/indexer).
func writeJSONFileAtomic(path, tempPattern, label string, v any) error {
	if path == "" {
		return fmt.Errorf("%s path is empty", label)
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", label, err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s dir: %w", label, err)
	}

	tmp, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return fmt.Errorf("create temp %s: %w", label, err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp %s: %w", label, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp %s: %w", label, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp %s: %w", label, err)
	}
	_ = os.Chmod(tmpPath, 0o600)

	var renameErr error
	backoff := 10 * time.Millisecond
	for attempt := 0; attempt <= atomicRenameMaxRetries; attempt++ {
		renameErr = os.Rename(tmpPath, path)
		if renameErr == nil {
			cleanupTmp = false
			return nil
		}
		if attempt < atomicRenameMaxRetries {
			time.Sleep(backoff)
			backoff *= 2
		}
	}
	return fmt.Errorf("rename %s into place: %w", label, renameErr)
}
