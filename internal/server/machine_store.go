package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"lan-deploy/internal/protocol"
)

const maxMachinesFileBytes = 2 << 20 // 2 MiB safety cap for machines.json

// ErrMachinePersist is returned when atomic persistence of machines.json fails.
var ErrMachinePersist = errors.New("failed to persist machine directory")

// MachinePersistFunc writes a snapshot of the machine directory durably before in-memory commit.
type MachinePersistFunc func(map[string]protocol.MachineIdentity) error

type machineDirectoryFile struct {
	Machines map[string]protocol.MachineIdentity `json:"machines"`
}

// MachineStore stores human-readable machine labels and default NetBIOS hostnames keyed by canonical MAC.
type MachineStore struct {
	mu        sync.RWMutex
	machines  map[string]protocol.MachineIdentity
	persistFn MachinePersistFunc
}

// NewMachineStore creates a thread-safe in-memory or custom-persisted MachineStore.
func NewMachineStore(persistFn MachinePersistFunc) *MachineStore {
	return &MachineStore{
		machines:  make(map[string]protocol.MachineIdentity),
		persistFn: persistFn,
	}
}

// OpenMachineStore loads machines.json from path and binds atomic persistence to path.
// Missing files return an empty store with err=nil. Corrupt files are left untouched on disk.
func OpenMachineStore(path string) (*MachineStore, error) {
	path = strings.TrimSpace(path)
	var persistFn MachinePersistFunc
	if path != "" {
		persistFn = func(next map[string]protocol.MachineIdentity) error {
			return writeMachinesAtomic(path, next)
		}
	}
	store := NewMachineStore(persistFn)
	if path == "" {
		return store, nil
	}

	loaded, err := readMachinesFile(path)
	if err != nil {
		return store, err
	}
	store.mu.Lock()
	store.machines = loaded
	store.mu.Unlock()
	return store, nil
}

// Get retrieves the saved MachineIdentity for a MAC address (or canonical client ID).
func (s *MachineStore) Get(mac string) (protocol.MachineIdentity, bool) {
	if s == nil {
		return protocol.MachineIdentity{}, false
	}
	key := normalizeClientID(mac)
	if key == "" {
		return protocol.MachineIdentity{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.machines[key]
	return id, ok
}

// List returns a defensive copy of all persisted machine identities keyed by canonical MAC.
func (s *MachineStore) List() map[string]protocol.MachineIdentity {
	if s == nil {
		return map[string]protocol.MachineIdentity{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]protocol.MachineIdentity, len(s.machines))
	for k, v := range s.machines {
		out[k] = v
	}
	return out
}

// Set validates, normalizes, atomically persists, and stores the identity for a MAC address.
// Passing all empty fields removes the saved record for that MAC.
func (s *MachineStore) Set(mac string, input protocol.MachineIdentity) (protocol.MachineIdentity, error) {
	if s == nil {
		return protocol.MachineIdentity{}, errors.New("machine store is nil")
	}
	key := normalizeClientID(mac)
	if key == "" {
		return protocol.MachineIdentity{}, errors.New("địa chỉ MAC không hợp lệ")
	}

	cleaned, err := normalizeAndValidateMachineIdentity(input)
	if err != nil {
		return protocol.MachineIdentity{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	next := make(map[string]protocol.MachineIdentity, len(s.machines)+1)
	for k, v := range s.machines {
		next[k] = v
	}

	isEmpty := cleaned.Label == "" && cleaned.DefaultHostname == "" && cleaned.Notes == ""
	if isEmpty {
		delete(next, key)
	} else {
		cleaned.UpdatedAt = time.Now().UTC()
		next[key] = cleaned
	}

	if s.persistFn != nil {
		if err := s.persistFn(next); err != nil {
			return protocol.MachineIdentity{}, fmt.Errorf("%w: %v", ErrMachinePersist, err)
		}
	}

	s.machines = next
	if isEmpty {
		return protocol.MachineIdentity{}, nil
	}
	return cleaned, nil
}

func normalizeAndValidateMachineIdentity(in protocol.MachineIdentity) (protocol.MachineIdentity, error) {
	label := strings.TrimSpace(in.Label)
	if utf8.RuneCountInString(label) > protocol.MaxMachineLabelRunes {
		return protocol.MachineIdentity{}, fmt.Errorf("tên nhận diện tối đa %d ký tự", protocol.MaxMachineLabelRunes)
	}
	for _, r := range label {
		if r < 0x20 || r == 0x7f {
			return protocol.MachineIdentity{}, errors.New("tên nhận diện chứa ký tự điều khiển không hợp lệ")
		}
	}

	host := strings.TrimSpace(in.DefaultHostname)
	if err := protocol.ValidateNetBIOSHostname(host); err != nil {
		return protocol.MachineIdentity{}, err
	}

	notes := strings.TrimSpace(in.Notes)
	if utf8.RuneCountInString(notes) > protocol.MaxMachineNotesRunes {
		return protocol.MachineIdentity{}, fmt.Errorf("ghi chú tối đa %d ký tự", protocol.MaxMachineNotesRunes)
	}
	for _, r := range notes {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return protocol.MachineIdentity{}, errors.New("ghi chú chứa ký tự điều khiển không hợp lệ")
		}
	}

	return protocol.MachineIdentity{
		Label:           label,
		DefaultHostname: host,
		Notes:           notes,
	}, nil
}

func readMachinesFile(path string) (map[string]protocol.MachineIdentity, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return make(map[string]protocol.MachineIdentity), nil
		}
		return make(map[string]protocol.MachineIdentity), fmt.Errorf("mở file danh bạ máy %q: %w", path, err)
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, maxMachinesFileBytes+1))
	if err != nil {
		return make(map[string]protocol.MachineIdentity), fmt.Errorf("đọc file danh bạ máy %q: %w", path, err)
	}
	if len(raw) > maxMachinesFileBytes {
		return make(map[string]protocol.MachineIdentity), fmt.Errorf("file danh bạ máy %q vượt quá giới hạn %d bytes", path, maxMachinesFileBytes)
	}

	var parsed machineDirectoryFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return make(map[string]protocol.MachineIdentity), fmt.Errorf("parse JSON %q: %w", path, err)
	}

	out := make(map[string]protocol.MachineIdentity, len(parsed.Machines))
	for rawMAC, item := range parsed.Machines {
		key := normalizeClientID(rawMAC)
		if key == "" {
			continue
		}
		cleaned, err := normalizeAndValidateMachineIdentity(item)
		if err != nil {
			continue
		}
		cleaned.UpdatedAt = item.UpdatedAt
		if cleaned.Label != "" || cleaned.DefaultHostname != "" || cleaned.Notes != "" {
			out[key] = cleaned
		}
	}
	return out, nil
}

func writeMachinesAtomic(path string, machines map[string]protocol.MachineIdentity) error {
	if path == "" {
		return errors.New("machines path is empty")
	}
	payload := machineDirectoryFile{
		Machines: machines,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal machines: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create machines dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".machines-*.json.tmp")
	if err != nil {
		return fmt.Errorf("create temp machines file: %w", err)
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
		return fmt.Errorf("write temp machines file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp machines file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp machines file: %w", err)
	}
	_ = os.Chmod(tmpPath, 0o600)

	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename machines file into place: %w", err)
	}
	cleanupTmp = false
	return nil
}
