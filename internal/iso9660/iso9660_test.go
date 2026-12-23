package iso9660

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
)

func buildMinimalISO(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	const (
		rootLBA = 18
		fileLBA = 19
	)
	fileSectors := (len(content) + SectorSize - 1) / SectorSize
	if fileSectors == 0 {
		fileSectors = 1
	}
	totalSectors := fileLBA + fileSectors
	img := make([]byte, totalSectors*SectorSize)

	// Sector 16: Primary Volume Descriptor.
	pvd := img[16*SectorSize : 17*SectorSize]
	pvd[0] = 1
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	binary.LittleEndian.PutUint16(pvd[128:130], SectorSize)
	rootRec := pvd[156:190]
	rootRec[0] = 34
	binary.LittleEndian.PutUint32(rootRec[2:6], rootLBA)
	binary.LittleEndian.PutUint32(rootRec[10:14], SectorSize)
	rootRec[25] = 0x02
	rootRec[32] = 1
	rootRec[33] = 0x00

	// Sector 17: Volume Descriptor Set Terminator.
	term := img[17*SectorSize : 18*SectorSize]
	term[0] = 0xFF
	copy(term[1:6], "CD001")
	term[6] = 1

	// Sector 18: Root directory containing the file entry.
	dir := img[rootLBA*SectorSize : (rootLBA+1)*SectorSize]
	recName := []byte(name + ";1")
	recLen := 33 + len(recName)
	if recLen%2 == 1 {
		recLen++
	}
	dir[0] = byte(recLen)
	binary.LittleEndian.PutUint32(dir[2:6], fileLBA)
	binary.LittleEndian.PutUint32(dir[10:14], uint32(len(content)))
	dir[25] = 0x00
	dir[32] = byte(len(recName))
	copy(dir[33:], recName)

	copy(img[fileLBA*SectorSize:], content)
	return img
}

func TestIsISO9660AndIndex(t *testing.T) {
	payload := []byte("hello iso9660 payload")
	img := buildMinimalISO(t, "INITRMFS.GZ", payload)
	r := bytes.NewReader(img)

	if !IsISO9660(r) {
		t.Fatal("expected IsISO9660 to return true")
	}
	if IsISO9660(bytes.NewReader([]byte("not an iso"))) {
		t.Fatal("expected IsISO9660 to return false for short non-ISO data")
	}

	files, err := Index(r, int64(len(img)))
	if err != nil {
		t.Fatalf("Index failed: %v", err)
	}
	f, ok := files["initrmfs.gz"]
	if !ok {
		t.Fatalf("expected initrmfs.gz in indexed files, got %v", files)
	}
	if f.Name != "INITRMFS.GZ" || f.Size != int64(len(payload)) {
		t.Fatalf("unexpected file metadata: %+v", f)
	}

	got, err := io.ReadAll(OpenReader(r, f.Extents, f.Size))
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("content mismatch: got %q, want %q", got, payload)
	}
}

func TestOpenReaderMultiExtentSeek(t *testing.T) {
	backing := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	extents := []Extent{
		{Offset: 2, Size: 5},  // "23456"
		{Offset: 10, Size: 6}, // "ABCDEF"
	}
	rs := OpenReader(bytes.NewReader(backing), extents, 11)

	got, err := io.ReadAll(rs)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != "23456ABCDEF" {
		t.Fatalf("got %q, want %q", string(got), "23456ABCDEF")
	}

	if _, err := rs.Seek(3, io.SeekStart); err != nil {
		t.Fatalf("SeekStart: %v", err)
	}
	part := make([]byte, 5)
	if _, err := io.ReadFull(rs, part); err != nil {
		t.Fatalf("ReadFull: %v", err)
	}
	if string(part) != "56ABC" {
		t.Fatalf("got %q, want %q", string(part), "56ABC")
	}
}
