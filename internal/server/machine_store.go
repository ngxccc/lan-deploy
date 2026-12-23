package server

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"lan-deploy/internal/contract"
)

const (
	maxMachinesFileBytes           = 2 << 20 // 2 MiB safety cap for machines.json
	defaultMachinePersistDebounce  = 250 * time.Millisecond
)

// ErrMachinePersist is returned when atomic persistence of machines.json fails.
var ErrMachinePersist = errors.New("failed to persist machine directory")

// MachinePersistFunc writes a snapshot of the machine directory durably to disk.
type MachinePersistFunc func(map[string]contract.MachineIdentity) error

type machineDirectoryFile struct {
	Machines map[string]contract.MachineIdentity `json:"machines"`
}

// MachineStore stores human-readable machine labels and default NetBIOS hostnames keyed by canonical MAC.
// Disk writes are coalesced with a debounce timer and always execute without holding mu.
type MachineStore struct {
	mu               sync.RWMutex
	machines         map[string]contract.MachineIdentity
	persistFn        MachinePersistFunc
	debounceInterval time.Duration
	dirty            bool
	timer            *time.Timer
	closed           bool

	flushMu sync.Mutex // serializes disk persistFn calls without holding mu
}

// NewMachineStore creates a thread-safe in-memory or custom-persisted MachineStore.
func NewMachineStore(persistFn MachinePersistFunc) *MachineStore {
	return &MachineStore{
		machines:         make(map[string]contract.MachineIdentity),
		persistFn:        persistFn,
		debounceInterval: defaultMachinePersistDebounce,
	}
}

// OpenMachineStore loads machines.json from path and binds atomic persistence to path.
// Missing files return an empty store with err=nil. Corrupt files are left untouched on disk.
func OpenMachineStore(path string) (*MachineStore, error) {
	path = strings.TrimSpace(path)
	var persistFn MachinePersistFunc
	if path != "" {
		persistFn = func(next map[string]contract.MachineIdentity) error {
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
func (s *MachineStore) Get(mac string) (contract.MachineIdentity, bool) {
	if s == nil {
		return contract.MachineIdentity{}, false
	}
	key := normalizeClientID(mac)
	if key == "" {
		return contract.MachineIdentity{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.machines[key]
	return id, ok
}

// List returns a defensive copy of all persisted machine identities keyed by canonical MAC.
func (s *MachineStore) List() map[string]contract.MachineIdentity {
	if s == nil {
		return map[string]contract.MachineIdentity{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]contract.MachineIdentity, len(s.machines))
	for k, v := range s.machines {
		out[k] = v
	}
	return out
}

// Set validates, normalizes, updates in memory, and schedules a coalesced disk persist.
// Passing all empty fields removes the saved record for that MAC.
func (s *MachineStore) Set(mac string, input contract.MachineIdentity) (contract.MachineIdentity, error) {
	if s == nil {
		return contract.MachineIdentity{}, errors.New("machine store is nil")
	}
	key := normalizeClientID(mac)
	if key == "" {
		return contract.MachineIdentity{}, errors.New("địa chỉ MAC không hợp lệ")
	}

	cleaned, err := normalizeAndValidateMachineIdentity(input)
	if err != nil {
		return contract.MachineIdentity{}, err
	}

	isEmpty := cleaned.Label == "" && cleaned.DefaultHostname == "" && cleaned.Notes == ""
	if !isEmpty {
		cleaned.UpdatedAt = time.Now().UTC()
	}

	s.mu.Lock()
	if isEmpty {
		delete(s.machines, key)
	} else {
		s.machines[key] = cleaned
	}
	s.dirty = true
	if s.persistFn != nil && !s.closed && s.timer == nil {
		wait := s.debounceInterval
		if wait <= 0 {
			wait = defaultMachinePersistDebounce
		}
		s.timer = time.AfterFunc(wait, func() {
			_ = s.Flush()
		})
	}
	s.mu.Unlock()

	if isEmpty {
		return contract.MachineIdentity{}, nil
	}
	return cleaned, nil
}

// Flush immediately persists any pending dirty state to disk without holding mu during I/O.
func (s *MachineStore) Flush() error {
	if s == nil {
		return nil
	}
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if !s.dirty || s.persistFn == nil {
		s.mu.Unlock()
		return nil
	}
	snap := make(map[string]contract.MachineIdentity, len(s.machines))
	for k, v := range s.machines {
		snap[k] = v
	}
	s.dirty = false
	persistFn := s.persistFn
	s.mu.Unlock()

	if err := persistFn(snap); err != nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		return fmt.Errorf("%w: %w", ErrMachinePersist, err)
	}
	return nil
}

// Close stops future debounce timers and flushes any pending changes to disk.
func (s *MachineStore) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	return s.Flush()
}

func normalizeAndValidateMachineIdentity(in contract.MachineIdentity) (contract.MachineIdentity, error) {
	label := strings.TrimSpace(in.Label)
	if utf8.RuneCountInString(label) > contract.MaxMachineLabelRunes {
		return contract.MachineIdentity{}, fmt.Errorf("tên nhận diện tối đa %d ký tự", contract.MaxMachineLabelRunes)
	}
	for _, r := range label {
		if r < 0x20 || r == 0x7f {
			return contract.MachineIdentity{}, errors.New("tên nhận diện chứa ký tự điều khiển không hợp lệ")
		}
	}

	host := strings.TrimSpace(in.DefaultHostname)
	if err := contract.ValidateNetBIOSHostname(host); err != nil {
		return contract.MachineIdentity{}, err
	}

	notes := strings.TrimSpace(in.Notes)
	if utf8.RuneCountInString(notes) > contract.MaxMachineNotesRunes {
		return contract.MachineIdentity{}, fmt.Errorf("ghi chú tối đa %d ký tự", contract.MaxMachineNotesRunes)
	}
	for _, r := range notes {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return contract.MachineIdentity{}, errors.New("ghi chú chứa ký tự điều khiển không hợp lệ")
		}
	}

	return contract.MachineIdentity{
		Label:           label,
		DefaultHostname: host,
		Notes:           notes,
	}, nil
}

func readMachinesFile(path string) (map[string]contract.MachineIdentity, error) {
	var parsed machineDirectoryFile
	exists, err := readJSONFileBounded(path, maxMachinesFileBytes, "danh bạ máy", &parsed)
	if err != nil || !exists {
		return make(map[string]contract.MachineIdentity), err
	}

	out := make(map[string]contract.MachineIdentity, len(parsed.Machines))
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

func writeMachinesAtomic(path string, machines map[string]contract.MachineIdentity) error {
	if path == "" {
		return errors.New("machines path is empty")
	}
	payload := machineDirectoryFile{
		Machines: machines,
	}
	return writeJSONFileAtomic(path, ".machines-*.json.tmp", "machines", payload)
}
