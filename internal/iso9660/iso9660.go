package iso9660

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"unicode/utf16"
)

const (
	// SectorSize is the standard ISO9660 logical sector size in bytes.
	SectorSize = 2048

	maxDepth     = 16
	maxEntries   = 50000
	maxDirBytes  = 16 * 1024 * 1024
	maxVDSectors = 64
)

// Extent represents a contiguous byte range inside an ISO image.
type Extent struct {
	Offset int64
	Size   int64
}

// File describes a regular file indexed from an ISO9660 filesystem.
type File struct {
	Path    string   // normalized lowercase slash-separated path (no leading slash)
	Name    string   // original basename (e.g. "BCD", "INITRMFS.GZ")
	Size    int64    // total byte size across all extents
	Extents []Extent // one or more byte extents inside the ISO
}

type rootDesc struct {
	lba       uint32
	size      uint32
	blockSize uint32
	joliet    bool
}

// IsISO9660 reports whether r contains an ISO9660 Primary Volume Descriptor
// ("CD001") in its volume descriptor sequence starting at sector 16.
func IsISO9660(r io.ReaderAt) bool {
	if r == nil {
		return false
	}
	var hdr [6]byte
	for sec := int64(16); sec < 16+maxVDSectors; sec++ {
		if _, err := r.ReadAt(hdr[:], sec*SectorSize); err != nil {
			return false
		}
		if string(hdr[1:6]) != "CD001" {
			return false
		}
		if hdr[0] == 1 {
			return true
		}
		if hdr[0] == 0xFF {
			return false
		}
	}
	return false
}

// Index parses an ISO9660 filesystem (supporting Joliet UTF-16BE, Rock Ridge NM,
// and multi-extent files) and returns all regular files keyed by lowercase slash path.
func Index(r io.ReaderAt, totalSize int64) (map[string]*File, error) {
	if totalSize < 17*SectorSize {
		return nil, errors.New("file too small to be ISO9660")
	}

	var pvd, svd *rootDesc
	buf := make([]byte, SectorSize)

	for sec := int64(16); sec < 16+maxVDSectors; sec++ {
		off := sec * SectorSize
		if off+SectorSize > totalSize {
			break
		}
		if _, err := r.ReadAt(buf, off); err != nil {
			break
		}
		if string(buf[1:6]) != "CD001" {
			break
		}
		vdType := buf[0]
		if vdType == 0xFF {
			break
		}
		if vdType != 1 && vdType != 2 {
			continue
		}
		blockSize := uint32(binary.LittleEndian.Uint16(buf[128:130]))
		if blockSize == 0 {
			blockSize = SectorSize
		}
		rootRec := buf[156:190]
		if rootRec[0] < 34 {
			continue
		}
		desc := &rootDesc{
			lba:       binary.LittleEndian.Uint32(rootRec[2:6]),
			size:      binary.LittleEndian.Uint32(rootRec[10:14]),
			blockSize: blockSize,
		}
		if vdType == 1 && pvd == nil {
			pvd = desc
		} else if vdType == 2 && isJolietEscape(buf[88:120]) && svd == nil {
			desc.joliet = true
			svd = desc
		}
	}

	root := svd
	if root == nil {
		root = pvd
	}
	if root == nil {
		return nil, errors.New("ISO9660 primary volume descriptor not found")
	}

	files := make(map[string]*File)
	entries := 0
	if err := walkDir(r, totalSize, root, root.lba, root.size, "", 0, &entries, files); err != nil {
		return nil, err
	}
	return files, nil
}

// OpenReader returns an io.ReadSeeker spanning the given ISO extents.
func OpenReader(r io.ReaderAt, extents []Extent, totalSize int64) io.ReadSeeker {
	if r == nil || len(extents) == 0 {
		return bytes.NewReader(nil)
	}
	if len(extents) == 1 {
		return io.NewSectionReader(r, extents[0].Offset, extents[0].Size)
	}
	return &multiExtentReader{
		r:       r,
		extents: extents,
		total:   totalSize,
	}
}

type multiExtentReader struct {
	r       io.ReaderAt
	extents []Extent
	total   int64
	pos     int64
}

func (m *multiExtentReader) Read(p []byte) (int, error) {
	if m.pos >= m.total {
		return 0, io.EOF
	}
	remaining := m.pos
	for _, ext := range m.extents {
		if remaining >= ext.Size {
			remaining -= ext.Size
			continue
		}
		avail := ext.Size - remaining
		toRead := int64(len(p))
		if toRead > avail {
			toRead = avail
		}
		n, err := m.r.ReadAt(p[:toRead], ext.Offset+remaining)
		m.pos += int64(n)
		if err == io.EOF && m.pos < m.total {
			err = nil
		}
		return n, err
	}
	return 0, io.EOF
}

func (m *multiExtentReader) Seek(offset int64, whence int) (int64, error) {
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = m.pos + offset
	case io.SeekEnd:
		target = m.total + offset
	default:
		return 0, errors.New("invalid whence")
	}
	if target < 0 {
		return 0, errors.New("negative seek position")
	}
	m.pos = target
	return m.pos, nil
}

func isJolietEscape(esc []byte) bool {
	return bytes.Contains(esc, []byte("%/@")) ||
		bytes.Contains(esc, []byte("%/C")) ||
		bytes.Contains(esc, []byte("%/E"))
}

func walkDir(
	r io.ReaderAt,
	totalSize int64,
	root *rootDesc,
	dirLBA uint32,
	dirSize uint32,
	prefix string,
	depth int,
	entries *int,
	files map[string]*File,
) error {
	if depth > maxDepth || dirSize == 0 || dirSize > maxDirBytes {
		return nil
	}
	dirOff := int64(dirLBA) * int64(root.blockSize)
	if dirOff < 0 || dirOff+int64(dirSize) > totalSize {
		return nil
	}
	data := make([]byte, dirSize)
	if _, err := r.ReadAt(data, dirOff); err != nil {
		return err
	}

	blockSize := int(root.blockSize)
	pos := 0
	for pos < len(data) {
		recLen := int(data[pos])
		if recLen == 0 {
			nextSec := ((pos / blockSize) + 1) * blockSize
			if nextSec <= pos || nextSec >= len(data) {
				break
			}
			pos = nextSec
			continue
		}
		if pos+recLen > len(data) || recLen < 34 {
			break
		}
		rec := data[pos : pos+recLen]
		pos += recLen

		*entries++
		if *entries > maxEntries {
			return nil
		}

		nameLen := int(rec[32])
		if 33+nameLen > len(rec) || nameLen == 0 {
			continue
		}
		rawName := rec[33 : 33+nameLen]
		if nameLen == 1 && (rawName[0] == 0x00 || rawName[0] == 0x01) {
			continue
		}

		flags := rec[25]
		isDir := (flags & 0x02) != 0
		lba := binary.LittleEndian.Uint32(rec[2:6])
		size := binary.LittleEndian.Uint32(rec[10:14])

		name := decodeName(rec, rawName, root.joliet)
		if name == "" || name == "." || name == ".." {
			continue
		}

		relPath := name
		if prefix != "" {
			relPath = prefix + "/" + name
		}
		lowerPath := strings.ToLower(relPath)

		if isDir {
			if err := walkDir(r, totalSize, root, lba, size, relPath, depth+1, entries, files); err != nil {
				return err
			}
			continue
		}

		extOff := int64(lba) * int64(root.blockSize)
		extSize := int64(size)
		if extOff < 0 || extOff+extSize > totalSize {
			continue
		}
		if existing, ok := files[lowerPath]; ok {
			existing.Extents = append(existing.Extents, Extent{Offset: extOff, Size: extSize})
			existing.Size += extSize
		} else {
			files[lowerPath] = &File{
				Path:    lowerPath,
				Name:    name,
				Size:    extSize,
				Extents: []Extent{{Offset: extOff, Size: extSize}},
			}
		}
	}
	return nil
}

func decodeName(rec, rawName []byte, joliet bool) string {
	var name string
	if joliet {
		if len(rawName)%2 == 1 {
			rawName = rawName[:len(rawName)-1]
		}
		u16 := make([]uint16, len(rawName)/2)
		for i := range u16 {
			u16[i] = binary.BigEndian.Uint16(rawName[2*i : 2*i+2])
		}
		name = string(utf16.Decode(u16))
	} else {
		// Check Rock Ridge NM (Alternate Name) entries in System Use area.
		suStart := 33 + len(rawName)
		if len(rawName)%2 == 0 {
			suStart++
		}
		if suStart < len(rec) {
			if rrName := parseRockRidgeNM(rec[suStart:]); rrName != "" {
				return rrName
			}
		}
		name = string(rawName)
	}
	if semi := strings.IndexByte(name, ';'); semi >= 0 {
		name = name[:semi]
	}
	name = strings.TrimSuffix(name, ".")
	return strings.TrimSpace(name)
}

func parseRockRidgeNM(su []byte) string {
	var b strings.Builder
	pos := 0
	for pos+4 <= len(su) {
		sig := string(su[pos : pos+2])
		slen := int(su[pos+2])
		if slen < 4 || pos+slen > len(su) {
			break
		}
		if sig == "NM" && slen > 5 {
			flags := su[pos+4]
			// Ignore CURRENT/PARENT/HOST special flags.
			if flags&0x0E == 0 {
				b.Write(su[pos+5 : pos+slen])
			}
		}
		pos += slen
	}
	return b.String()
}
