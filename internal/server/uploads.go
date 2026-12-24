package server

import (
	"archive/zip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"lan-deploy/internal/contract"
)

const uploadIndexFileName = "index.json"

var (
	errUploadTooLarge = errors.New("tệp tải lên vượt quá giới hạn dung lượng cho phép")
	errUploadNotFound = errors.New("không tìm thấy tệp đã tải lên")
)

// UploadSaveMeta describes the provenance of an incoming client upload.
type UploadSaveMeta struct {
	Filename string
	Sender   string
	Hostname string
	ClientIP string
	ClientID string
	Source   string // web, cli, winagent
	Note     string
}

// UploadStore persists client-uploaded files on disk with metadata indexing and ZIP export.
type UploadStore struct {
	mu        sync.Mutex
	persistMu sync.Mutex
	dir       string
	maxBytes  int64
	items     map[string]contract.UploadedFile
	loaded    bool
	now       func() time.Time
}

// NewUploadStore constructs an UploadStore rooted at uploadsDir.
func NewUploadStore(uploadsDir string) *UploadStore {
	return &UploadStore{
		dir:      strings.TrimSpace(uploadsDir),
		maxBytes: contract.MaxClientUploadBytes,
		items:    make(map[string]contract.UploadedFile),
		now:      time.Now,
	}
}

// Dir returns the configured on-disk directory for client uploads.
func (s *UploadStore) Dir() string {
	return s.dir
}

func (s *UploadStore) ensureLoadedLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	if s.dir == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, uploadIndexFileName))
	if err != nil {
		return
	}
	var list []contract.UploadedFile
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	for _, it := range list {
		if it.ID == "" || it.StoredRelPath == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(s.dir, filepath.FromSlash(it.StoredRelPath))); err != nil {
			continue
		}
		s.items[it.ID] = it
	}
}

func (s *UploadStore) snapshotForPersistLocked() (string, []contract.UploadedFile) {
	list := make([]contract.UploadedFile, 0, len(s.items))
	for _, it := range s.items {
		list = append(list, it)
	}
	return s.dir, list
}

func (s *UploadStore) persistSnapshot(dir string, list []contract.UploadedFile) error {
	if dir == "" {
		return nil
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].UploadedAt.After(list[j].UploadedAt)
	})
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return writeJSONFileAtomic(filepath.Join(dir, uploadIndexFileName), ".index-*.tmp", "uploads index", list)
}

// Save streams r to disk under <dir>/<sender>/<timestamp>_<id>_<filename> while computing SHA-256.
func (s *UploadStore) Save(meta UploadSaveMeta, r io.Reader) (contract.UploadedFile, error) {
	if strings.TrimSpace(s.dir) == "" {
		return contract.UploadedFile{}, errors.New("chưa cấu hình thư mục lưu tệp tải lên")
	}
	if r == nil {
		return contract.UploadedFile{}, errors.New("luồng dữ liệu rỗng")
	}

	safeName := sanitizeUploadFilename(meta.Filename)
	folderSlug := sanitizeUploadFolder(firstNonEmpty(meta.Sender, meta.Hostname, meta.ClientIP, "unknown"))

	now := s.now().UTC()
	id := newUploadID()
	storedName := fmt.Sprintf("%s_%s_%s", now.Format("20060102-150405"), id[:8], safeName)
	relPath := filepath.ToSlash(filepath.Join(folderSlug, storedName))
	destDir := filepath.Join(s.dir, folderSlug)
	destPath := filepath.Join(destDir, storedName)

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return contract.UploadedFile{}, fmt.Errorf("không thể tạo thư mục uploads: %w", err)
	}

	tmpFile, err := os.CreateTemp(destDir, ".upload-*.part")
	if err != nil {
		return contract.UploadedFile{}, fmt.Errorf("không thể tạo tệp tạm: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	maxBytes := s.maxBytes
	if maxBytes <= 0 {
		maxBytes = contract.MaxClientUploadBytes
	}
	limited := io.LimitReader(r, maxBytes+1)
	written, copyErr := copyWithPool(io.MultiWriter(tmpFile, hasher), limited)
	var syncErr error
	if copyErr == nil {
		syncErr = tmpFile.Sync()
	}
	closeErr := tmpFile.Close()
	if copyErr != nil {
		return contract.UploadedFile{}, fmt.Errorf("lỗi đọc dữ liệu tải lên: %w", copyErr)
	}
	if syncErr != nil {
		return contract.UploadedFile{}, fmt.Errorf("lỗi đồng bộ tệp tải lên: %w", syncErr)
	}
	if closeErr != nil {
		return contract.UploadedFile{}, fmt.Errorf("lỗi ghi tệp tải lên: %w", closeErr)
	}
	if written > maxBytes {
		return contract.UploadedFile{}, fmt.Errorf("%w (tối đa %d MB)", errUploadTooLarge, maxBytes/(1024*1024))
	}

	if err := os.Rename(tmpPath, destPath); err != nil {
		return contract.UploadedFile{}, fmt.Errorf("không thể lưu tệp tải lên: %w", err)
	}
	cleanup = false

	source := strings.ToLower(strings.TrimSpace(meta.Source))
	if source == "" {
		source = contract.UploadSourceWeb
	}

	item := contract.UploadedFile{
		ID:            id,
		Filename:      safeName,
		StoredRelPath: relPath,
		SizeBytes:     written,
		SHA256:        hex.EncodeToString(hasher.Sum(nil)),
		Sender:        trimMax(meta.Sender, 120),
		Hostname:      trimMax(meta.Hostname, 120),
		ClientIP:      trimMax(meta.ClientIP, 64),
		ClientID:      trimMax(meta.ClientID, 64),
		Source:        source,
		Note:          trimMax(meta.Note, 300),
		UploadedAt:    now,
	}

	s.mu.Lock()
	s.ensureLoadedLocked()
	s.items[item.ID] = item
	persistDir, persistList := s.snapshotForPersistLocked()
	s.mu.Unlock()
	if err := s.persistSnapshot(persistDir, persistList); err != nil {
		log.Printf("[UPLOADS] WARN: lưu metadata uploads thất bại: %v", err)
	}
	return item, nil
}

// List returns all existing uploaded files sorted newest-first along with their combined size.
func (s *UploadStore) List() ([]contract.UploadedFile, int64) {
	s.mu.Lock()
	s.ensureLoadedLocked()
	dir := s.dir
	snapshot := make([]contract.UploadedFile, 0, len(s.items))
	for _, it := range s.items {
		snapshot = append(snapshot, it)
	}
	s.mu.Unlock()

	out := make([]contract.UploadedFile, 0, len(snapshot))
	missing := make([]contract.UploadedFile, 0)
	var total int64
	for _, it := range snapshot {
		fullPath := filepath.Join(dir, filepath.FromSlash(it.StoredRelPath))
		if info, err := os.Stat(fullPath); err != nil || info.IsDir() {
			missing = append(missing, it)
			continue
		}
		out = append(out, it)
		total += it.SizeBytes
	}

	if len(missing) > 0 {
		s.mu.Lock()
		changed := false
		for _, it := range missing {
			if cur, ok := s.items[it.ID]; ok && cur.StoredRelPath == it.StoredRelPath {
				delete(s.items, it.ID)
				changed = true
			}
		}
		var persistDir string
		var persistList []contract.UploadedFile
		if changed {
			persistDir, persistList = s.snapshotForPersistLocked()
		}
		s.mu.Unlock()
		if changed {
			if err := s.persistSnapshot(persistDir, persistList); err != nil {
				log.Printf("[UPLOADS] WARN: lưu metadata uploads sau khi dọn tệp thiếu thất bại: %v", err)
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].UploadedAt.Equal(out[j].UploadedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].UploadedAt.After(out[j].UploadedAt)
	})
	return out, total
}

func (s *UploadStore) pruneIfSame(it contract.UploadedFile) {
	s.mu.Lock()
	changed := false
	if cur, ok := s.items[it.ID]; ok && cur.StoredRelPath == it.StoredRelPath {
		delete(s.items, it.ID)
		changed = true
	}
	var persistDir string
	var persistList []contract.UploadedFile
	if changed {
		persistDir, persistList = s.snapshotForPersistLocked()
	}
	s.mu.Unlock()
	if changed {
		if err := s.persistSnapshot(persistDir, persistList); err != nil {
			log.Printf("[UPLOADS] WARN: lưu metadata uploads sau khi xóa mục thất bại: %v", err)
		}
	}
}

// Get returns metadata and the verified absolute on-disk path for an uploaded file ID.
func (s *UploadStore) Get(id string) (contract.UploadedFile, string, bool) {
	s.mu.Lock()
	s.ensureLoadedLocked()
	dir := s.dir
	it, ok := s.items[strings.TrimSpace(id)]
	s.mu.Unlock()
	if !ok {
		return contract.UploadedFile{}, "", false
	}
	fullPath, err := resolveUploadSafePath(dir, it.StoredRelPath)
	if err != nil {
		if errors.Is(err, errPathNotFound) || os.IsNotExist(err) {
			s.pruneIfSame(it)
		}
		return contract.UploadedFile{}, "", false
	}
	if info, err := os.Stat(fullPath); err != nil || info.IsDir() {
		s.pruneIfSame(it)
		return contract.UploadedFile{}, "", false
	}
	return it, fullPath, true
}

// Delete removes one uploaded file from disk and metadata index.
func (s *UploadStore) Delete(id string) error {
	s.mu.Lock()
	s.ensureLoadedLocked()

	id = strings.TrimSpace(id)
	it, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return errUploadNotFound
	}
	delete(s.items, id)
	persistDir, persistList := s.snapshotForPersistLocked()
	s.mu.Unlock()

	if fullPath, err := resolveUploadSafePath(persistDir, it.StoredRelPath); err == nil {
		_ = os.Remove(fullPath)
		parent := filepath.Dir(fullPath)
		if parent != persistDir {
			_ = os.Remove(parent) // only removes if empty
		}
	}
	return s.persistSnapshot(persistDir, persistList)
}

// ClearAll removes all stored upload files and resets the metadata index.
func (s *UploadStore) ClearAll() (int, error) {
	s.mu.Lock()
	s.ensureLoadedLocked()

	toRemove := make([]contract.UploadedFile, 0, len(s.items))
	for id, it := range s.items {
		toRemove = append(toRemove, it)
		delete(s.items, id)
	}
	persistDir, persistList := s.snapshotForPersistLocked()
	s.mu.Unlock()

	for _, it := range toRemove {
		if fullPath, err := resolveUploadSafePath(persistDir, it.StoredRelPath); err == nil {
			_ = os.Remove(fullPath)
			parent := filepath.Dir(fullPath)
			if parent != persistDir {
				_ = os.Remove(parent)
			}
		}
	}
	if err := s.persistSnapshot(persistDir, persistList); err != nil {
		return len(toRemove), err
	}
	return len(toRemove), nil
}

// WriteZipArchive streams all matching uploaded files into w as a ZIP archive.
func (s *UploadStore) WriteZipArchive(w io.Writer, filterSender string) (int, error) {
	items, _ := s.List()
	filter := strings.ToLower(strings.TrimSpace(filterSender))

	zw := zip.NewWriter(w)
	usedNames := make(map[string]int)
	added := 0

	for _, it := range items {
		if filter != "" {
			hay := strings.ToLower(it.Sender + " " + it.Hostname + " " + it.ClientIP + " " + it.Note)
			if !strings.Contains(hay, filter) {
				continue
			}
		}
		fullPath, err := resolveUploadSafePath(s.dir, it.StoredRelPath)
		if err != nil {
			continue
		}
		f, err := os.Open(fullPath)
		if err != nil {
			continue
		}
		folder := sanitizeUploadFolder(firstNonEmpty(it.Sender, it.Hostname, it.ClientIP, "unknown"))
		entryName := folder + "/" + it.Filename
		if count := usedNames[strings.ToLower(entryName)]; count > 0 {
			ext := filepath.Ext(it.Filename)
			base := strings.TrimSuffix(it.Filename, ext)
			entryName = fmt.Sprintf("%s/%s_%d%s", folder, base, count+1, ext)
		}
		usedNames[strings.ToLower(entryName)]++

		method := zip.Deflate
		switch strings.ToLower(filepath.Ext(it.Filename)) {
		case ".zip", ".wim", ".esd", ".zst", ".gz", ".7z", ".iso":
			method = zip.Store
		}
		hdr := &zip.FileHeader{
			Name:     entryName,
			Method:   method,
			Modified: it.UploadedAt,
		}
		ew, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = f.Close()
			_ = zw.Close()
			return added, err
		}
		if _, err := copyWithPool(ew, f); err != nil {
			_ = f.Close()
			_ = zw.Close()
			return added, err
		}
		_ = f.Close()
		added++
	}
	if err := zw.Close(); err != nil {
		return added, err
	}
	return added, nil
}

func resolveUploadSafePath(dir, relPath string) (string, error) {
	if dir == "" || relPath == "" {
		return "", errUploadNotFound
	}
	full, _, err := resolveSafePath(dir, relPath)
	return full, err
}

func newUploadID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		sum := sha256.Sum256([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
		return hex.EncodeToString(sum[:8])
	}
	return hex.EncodeToString(b[:])
}

func sanitizeUploadFilename(raw string) string {
	name := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	var b strings.Builder
	for _, r := range name {
		if r < 32 || r == 127 || strings.ContainsRune(`<>:"/\|?*`, r) {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(strings.Trim(b.String(), "."))
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "upload.bin"
	}
	if len(cleaned) > 160 {
		ext := filepath.Ext(cleaned)
		if len(ext) > 20 {
			ext = ""
		}
		base := strings.TrimSuffix(cleaned, ext)
		maxBase := 160 - len(ext)
		if maxBase < 1 {
			maxBase = 1
		}
		if len(base) > maxBase {
			base = base[:maxBase]
		}
		cleaned = base + ext
	}
	return cleaned
}

func sanitizeUploadFolder(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "unknown"
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('_')
		default:
			b.WriteByte('_')
		}
	}
	cleaned := strings.Trim(b.String(), "._")
	if cleaned == "" {
		return "unknown"
	}
	if len(cleaned) > 64 {
		cleaned = cleaned[:64]
	}
	return cleaned
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func trimMax(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max]
}
