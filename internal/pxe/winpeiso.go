package pxe

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"unicode/utf16"
)

const (
	isoSectorSize   = 2048
	isoMaxDepth     = 16
	isoMaxEntries   = 50000
	isoMaxBCDBytes  = 4 * 1024 * 1024
	isoMaxDirBytes  = 16 * 1024 * 1024
	isoMaxVDSectors = 64
)

// ISOExtent represents a contiguous byte range inside an ISO image.
type ISOExtent struct {
	Offset int64
	Size   int64
}

// WinPEISOFile describes a single file located inside a WinPE ISO image.
type WinPEISOFile struct {
	ISOPath string      // normalized lowercase slash-separated path (no leading slash)
	Name    string      // original basename (e.g. "BCD", "boot.sdi", "W11x64.wim")
	Size    int64       // total byte size across all extents
	Extents []ISOExtent // one or more byte extents inside the ISO
}

// WinPEISOPlan holds the resolved boot files inside a WinPE ISO for wimboot.
type WinPEISOPlan struct {
	ISOName        string
	UEFIBCD        *WinPEISOFile
	LegacyBCD      *WinPEISOFile
	BootSDI        *WinPEISOFile
	UEFIWIM        *WinPEISOFile
	LegacyWIM      *WinPEISOFile
	UEFIBootMgr    *WinPEISOFile
	LegacyBootMgr  *WinPEISOFile
	IsWindowsSetup bool
	InstallImage   *WinPEISOFile            // sources/install.wim, install.esd, or install.swm
	AllFiles       map[string]*WinPEISOFile // keyed by lowercase ISOPath
}

// SelectForPlatform returns the BCD, boot.sdi, and WIM file for the requested iPXE platform ("efi" or "pcbios").
func (p *WinPEISOPlan) SelectForPlatform(platform string) (bcd, sdi, wim *WinPEISOFile) {
	if p == nil {
		return nil, nil, nil
	}
	isBIOS := strings.EqualFold(strings.TrimSpace(platform), "pcbios") || strings.EqualFold(strings.TrimSpace(platform), "bios")
	if isBIOS {
		bcd = p.LegacyBCD
		if bcd == nil {
			bcd = p.UEFIBCD
		}
		wim = p.LegacyWIM
		if wim == nil {
			wim = p.UEFIWIM
		}
	} else {
		bcd = p.UEFIBCD
		if bcd == nil {
			bcd = p.LegacyBCD
		}
		wim = p.UEFIWIM
		if wim == nil {
			wim = p.LegacyWIM
		}
	}
	return bcd, p.BootSDI, wim
}

// SelectBootMgrForPlatform returns the Windows Boot Manager binary (bootmgfw.efi on UEFI,
// bootmgr/bootmgr.exe on BIOS) if present inside the ISO. Passing it explicitly to wimboot
// allows stripped WinPE WIMs (which omit \Windows\Boot\EFI\bootmgfw.efi) to boot cleanly.
func (p *WinPEISOPlan) SelectBootMgrForPlatform(platform string) *WinPEISOFile {
	if p == nil {
		return nil
	}
	isBIOS := strings.EqualFold(strings.TrimSpace(platform), "pcbios") || strings.EqualFold(strings.TrimSpace(platform), "bios")
	if isBIOS {
		return p.LegacyBootMgr
	}
	return p.UEFIBootMgr
}

// InspectWinPEISO parses an ISO9660 (with Joliet/Rock Ridge) or UDF 1.02+ image
// and resolves the boot files required to boot WinPE via iPXE wimboot.
func InspectWinPEISO(isoPath string) (*WinPEISOPlan, error) {
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, fmt.Errorf("open winpe iso: %w", err)
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat winpe iso: %w", err)
	}
	if st.IsDir() {
		return nil, errors.New("winpe iso path is a directory")
	}
	return InspectWinPEISOReader(f, st.Size(), path.Base(strings.ReplaceAll(isoPath, "\\", "/")))
}

// InspectWinPEISOReader inspects an ISO image from an io.ReaderAt.
func InspectWinPEISOReader(r io.ReaderAt, totalSize int64, isoName string) (*WinPEISOPlan, error) {
	files, isoErr := indexISO9660(r, totalSize)
	if isoErr != nil || !hasWIMFile(files) {
		if udfFiles, udfErr := indexUDF(r, totalSize); udfErr == nil && len(udfFiles) > 0 {
			if len(files) == 0 || hasWIMFile(udfFiles) {
				files = udfFiles
				isoErr = nil
			}
		}
	}
	if isoErr != nil && len(files) == 0 {
		return nil, isoErr
	}

	plan := &WinPEISOPlan{
		ISOName:  isoName,
		AllFiles: files,
	}

	plan.UEFIBCD = findFirstFile(files,
		"efi/microsoft/boot/bcd",
		"efi/boot/bcd",
	)
	if plan.UEFIBCD == nil {
		plan.UEFIBCD = findEFIBCDHive(r, files)
	}
	if plan.UEFIBCD == nil {
		plan.UEFIBCD = findFirstFile(files, "boot/bcd", "sboot/bcd")
	}
	if plan.UEFIBCD == nil {
		plan.UEFIBCD = findFileBySuffix(files, "/bcd", true)
	}

	plan.LegacyBCD = findFirstFile(files,
		"boot/bcd",
		"sboot/bcd",
		"efi/microsoft/boot/bcd",
	)
	if plan.LegacyBCD == nil {
		plan.LegacyBCD = findFileBySuffix(files, "/bcd", false)
	}

	plan.BootSDI = findBootSDI(r, files)

	plan.UEFIWIM = resolveWIMForBCD(r, files, plan.UEFIBCD, true)
	plan.LegacyWIM = resolveWIMForBCD(r, files, plan.LegacyBCD, false)
	if plan.LegacyWIM == nil {
		plan.LegacyWIM = plan.UEFIWIM
	}
	if plan.UEFIWIM == nil {
		plan.UEFIWIM = plan.LegacyWIM
	}

	plan.UEFIBootMgr = findUEFIBootMgr(r, files)
	plan.LegacyBootMgr = findLegacyBootMgr(r, files)

	plan.InstallImage = findFirstFile(files,
		"sources/install.wim",
		"sources/install.esd",
		"sources/install.swm",
	)
	if plan.InstallImage != nil && (plan.UEFIWIM != nil || plan.LegacyWIM != nil) {
		plan.IsWindowsSetup = true
	}

	return plan, nil
}

// OpenISOFileReader returns an io.ReadSeeker over the given ISO file extents.
func OpenISOFileReader(r io.ReaderAt, file *WinPEISOFile) io.ReadSeeker {
	if file == nil || len(file.Extents) == 0 {
		return bytes.NewReader(nil)
	}
	if len(file.Extents) == 1 {
		return io.NewSectionReader(r, file.Extents[0].Offset, file.Extents[0].Size)
	}
	return &multiExtentReader{
		r:       r,
		extents: file.Extents,
		total:   file.Size,
	}
}

type multiExtentReader struct {
	r       io.ReaderAt
	extents []ISOExtent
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

func isBootImagePath(p string) bool {
	return strings.HasSuffix(p, ".wim") || strings.HasSuffix(p, ".esd")
}

func hasWIMFile(files map[string]*WinPEISOFile) bool {
	for p := range files {
		if isBootImagePath(p) {
			return true
		}
	}
	return false
}

func findFirstFile(files map[string]*WinPEISOFile, candidates ...string) *WinPEISOFile {
	for _, c := range candidates {
		if f, ok := files[strings.ToLower(c)]; ok {
			return f
		}
	}
	return nil
}

func findFileBySuffix(files map[string]*WinPEISOFile, suffix string, preferEFI bool) *WinPEISOFile {
	var matches []*WinPEISOFile
	base := strings.TrimPrefix(suffix, "/")
	for p, f := range files {
		if p == base || strings.HasSuffix(p, suffix) {
			matches = append(matches, f)
		}
	}
	if len(matches) == 0 {
		return nil
	}
	sort.Slice(matches, func(i, j int) bool {
		if preferEFI {
			ie := strings.Contains(matches[i].ISOPath, "efi")
			je := strings.Contains(matches[j].ISOPath, "efi")
			if ie != je {
				return ie
			}
		}
		return matches[i].ISOPath < matches[j].ISOPath
	})
	return matches[0]
}

func resolveWIMForBCD(r io.ReaderAt, files map[string]*WinPEISOFile, bcd *WinPEISOFile, preferX64 bool) *WinPEISOFile {
	// 1. Scan BCD binary for UTF-16LE .wim references so multi-WIM ISOs (e.g. Anhdv Boot)
	// load the exact WIM filename referenced by their BCD hive.
	if bcd != nil && bcd.Size > 0 && bcd.Size <= isoMaxBCDBytes {
		bcdBytes, err := io.ReadAll(OpenISOFileReader(r, bcd))
		if err == nil {
			refs := extractBCDWIMRefs(bcdBytes)
			var matched []*WinPEISOFile
			seen := make(map[string]struct{})
			for _, ref := range refs {
				if f := matchISOPathOrBase(files, ref); f != nil {
					if _, dup := seen[f.ISOPath]; !dup {
						seen[f.ISOPath] = struct{}{}
						matched = append(matched, f)
					}
				}
			}
			if len(matched) > 0 {
				return pickBestWIM(matched, preferX64)
			}
		}
	}

	// 2. Standard Windows / WinPE path.
	if f, ok := files["sources/boot.wim"]; ok {
		return f
	}
	if f, ok := files["sources/boot.esd"]; ok {
		return f
	}

	// 3. Fallback across all .wim / .esd boot images in the ISO (excluding install.wim/install.esd).
	var allWIMs []*WinPEISOFile
	for p, f := range files {
		if !isBootImagePath(p) {
			continue
		}
		if strings.HasSuffix(p, "/install.wim") || strings.HasSuffix(p, "/install.esd") || p == "install.wim" || p == "install.esd" {
			continue
		}
		allWIMs = append(allWIMs, f)
	}
	if len(allWIMs) == 0 {
		return nil
	}
	return pickBestWIM(allWIMs, preferX64)
}

func matchISOPathOrBase(files map[string]*WinPEISOFile, ref string) *WinPEISOFile {
	norm := strings.ToLower(strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(ref), "\\", "/"), "/"))
	if norm == "" {
		return nil
	}
	if f, ok := files[norm]; ok {
		return f
	}
	base := path.Base(norm)
	for _, f := range files {
		if strings.EqualFold(f.Name, base) {
			return f
		}
	}
	return nil
}

func pickBestWIM(wims []*WinPEISOFile, preferX64 bool) *WinPEISOFile {
	if len(wims) == 1 {
		return wims[0]
	}
	score := func(f *WinPEISOFile) int {
		p := strings.ToLower(f.ISOPath)
		s := 0
		if p == "sources/boot.wim" {
			s += 100
		}
		if strings.HasSuffix(p, "/boot.wim") || p == "boot.wim" {
			s += 40
		}
		if preferX64 {
			if strings.Contains(p, "x64") || strings.Contains(p, "64") {
				s += 60
			}
			if strings.Contains(p, "x86") || strings.Contains(p, "32") {
				s -= 40
			}
		}
		if strings.Contains(p, "w11") || strings.Contains(p, "win11") {
			s += 25
		} else if strings.Contains(p, "w10") || strings.Contains(p, "win10") {
			s += 15
		}
		return s
	}
	best := wims[0]
	bestScore := score(best)
	for _, cand := range wims[1:] {
		sc := score(cand)
		if sc > bestScore || (sc == bestScore && cand.ISOPath < best.ISOPath) {
			best = cand
			bestScore = sc
		}
	}
	return best
}

// extractBCDWIMRefs scans a Windows BCD registry hive for UTF-16LE strings ending in ".wim".
func extractBCDWIMRefs(data []byte) []string {
	if len(data) < 8 {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	// Scan both even and odd alignments because registry values can start at any offset.
	for align := 0; align < 2; align++ {
		var cur []uint16
		for i := align; i+1 < len(data); i += 2 {
			u := binary.LittleEndian.Uint16(data[i : i+2])
			if isValidWIMPathChar(u) {
				cur = append(cur, u)
				if len(cur) > 260 {
					cur = cur[len(cur)-260:]
				}
				continue
			}
			if len(cur) >= 5 {
				s := string(utf16.Decode(cur))
				lowerS := strings.ToLower(s)
				idx := strings.Index(lowerS, ".wim")
				if idx < 0 {
					idx = strings.Index(lowerS, ".esd")
				}
				if idx >= 0 {
					cand := strings.TrimSpace(s[:idx+4])
					if slash := strings.IndexAny(cand, "\\/"); slash >= 0 {
						cand = cand[slash:]
					}
					key := strings.ToLower(cand)
					if _, ok := seen[key]; !ok && len(cand) >= 5 {
						seen[key] = struct{}{}
						out = append(out, cand)
					}
				}
			}
			cur = cur[:0]
		}
	}
	return out
}

func isValidWIMPathChar(u uint16) bool {
	if u < 0x20 || u > 0x7E {
		return false
	}
	switch u {
	case '<', '>', '"', '|', '?', '*', ':':
		return false
	default:
		return true
	}
}

// --- ISO9660 (+ Joliet + Rock Ridge NM) Reader ---

type isoRootDesc struct {
	lba       uint32
	size      uint32
	blockSize uint32
	joliet    bool
}

func indexISO9660(r io.ReaderAt, totalSize int64) (map[string]*WinPEISOFile, error) {
	if totalSize < 17*isoSectorSize {
		return nil, errors.New("file too small to be ISO9660")
	}

	var pvd, svd *isoRootDesc
	buf := make([]byte, isoSectorSize)

	for sec := int64(16); sec < 16+isoMaxVDSectors; sec++ {
		off := sec * isoSectorSize
		if off+isoSectorSize > totalSize {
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
			blockSize = isoSectorSize
		}
		rootRec := buf[156:190]
		if rootRec[0] < 34 {
			continue
		}
		desc := &isoRootDesc{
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

	files := make(map[string]*WinPEISOFile)
	entries := 0
	if err := walkISO9660Dir(r, totalSize, root, root.lba, root.size, "", 0, &entries, files); err != nil {
		return nil, err
	}
	return files, nil
}

func isJolietEscape(esc []byte) bool {
	return bytes.Contains(esc, []byte("%/@")) ||
		bytes.Contains(esc, []byte("%/C")) ||
		bytes.Contains(esc, []byte("%/E"))
}

func walkISO9660Dir(
	r io.ReaderAt,
	totalSize int64,
	root *isoRootDesc,
	dirLBA uint32,
	dirSize uint32,
	prefix string,
	depth int,
	entries *int,
	files map[string]*WinPEISOFile,
) error {
	if depth > isoMaxDepth || dirSize == 0 || dirSize > isoMaxDirBytes {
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
		if *entries > isoMaxEntries {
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

		name := decodeISO9660Name(rec, rawName, root.joliet)
		if name == "" || name == "." || name == ".." {
			continue
		}

		relPath := name
		if prefix != "" {
			relPath = prefix + "/" + name
		}
		lowerPath := strings.ToLower(relPath)

		if isDir {
			if err := walkISO9660Dir(r, totalSize, root, lba, size, relPath, depth+1, entries, files); err != nil {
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
			existing.Extents = append(existing.Extents, ISOExtent{Offset: extOff, Size: extSize})
			existing.Size += extSize
		} else {
			files[lowerPath] = &WinPEISOFile{
				ISOPath: lowerPath,
				Name:    name,
				Size:    extSize,
				Extents: []ISOExtent{{Offset: extOff, Size: extSize}},
			}
		}
	}
	return nil
}

func decodeISO9660Name(rec, rawName []byte, joliet bool) string {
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

// --- Minimal UDF 1.02+ (ECMA-167) Reader for pure-UDF Windows ISOs ---

func indexUDF(r io.ReaderAt, totalSize int64) (map[string]*WinPEISOFile, error) {
	if totalSize < 257*isoSectorSize {
		return nil, errors.New("file too small for UDF")
	}
	avdp := make([]byte, isoSectorSize)
	if _, err := r.ReadAt(avdp, 256*isoSectorSize); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint16(avdp[0:2]) != 2 {
		return nil, errors.New("UDF AVDP not found at sector 256")
	}

	vdsLen := binary.LittleEndian.Uint32(avdp[16:20])
	vdsLoc := binary.LittleEndian.Uint32(avdp[20:24])
	if vdsLen == 0 || vdsLen > 1024*1024 {
		return nil, errors.New("invalid UDF VDS extent")
	}

	var partStart uint32
	var hasPart bool
	var fsdLBA uint32
	var hasFSD bool
	blockSize := uint32(isoSectorSize)

	secCount := int(vdsLen / isoSectorSize)
	buf := make([]byte, isoSectorSize)
	for i := 0; i < secCount; i++ {
		off := int64(vdsLoc+uint32(i)) * isoSectorSize
		if off+isoSectorSize > totalSize {
			break
		}
		if _, err := r.ReadAt(buf, off); err != nil {
			break
		}
		tagID := binary.LittleEndian.Uint16(buf[0:2])
		switch tagID {
		case 5: // Partition Descriptor
			partStart = binary.LittleEndian.Uint32(buf[188:192])
			hasPart = true
		case 6: // Logical Volume Descriptor
			bs := binary.LittleEndian.Uint32(buf[212:216])
			if bs >= 512 && bs <= 8192 {
				blockSize = bs
			}
			// LogicalVolumeContentsUse (long_ad at offset 248): len(4), lba(4), partRef(2)
			fsdLBA = binary.LittleEndian.Uint32(buf[252:256])
			hasFSD = true
		case 8: // Terminating Descriptor
			i = secCount
		}
	}
	if !hasPart || !hasFSD {
		return nil, errors.New("incomplete UDF volume descriptors")
	}

	fsdBuf := make([]byte, blockSize)
	fsdOff := int64(partStart+fsdLBA) * int64(blockSize)
	if fsdOff+int64(blockSize) > totalSize {
		return nil, errors.New("UDF FSD out of range")
	}
	if _, err := r.ReadAt(fsdBuf, fsdOff); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint16(fsdBuf[0:2]) != 256 {
		return nil, errors.New("invalid UDF File Set Descriptor")
	}
	// RootDirectoryICB is a long_ad at offset 400: len(4), lba(4), partRef(2)
	rootICBLBA := binary.LittleEndian.Uint32(fsdBuf[404:408])

	files := make(map[string]*WinPEISOFile)
	entries := 0
	if err := walkUDFDir(r, totalSize, partStart, blockSize, rootICBLBA, "", 0, &entries, files); err != nil {
		return nil, err
	}
	return files, nil
}

func readUDFICB(r io.ReaderAt, totalSize int64, partStart, blockSize, icbLBA uint32) (fileType uint8, size int64, extents []ISOExtent, embedded []byte, ok bool) {
	buf := make([]byte, blockSize)
	off := int64(partStart+icbLBA) * int64(blockSize)
	if off < 0 || off+int64(blockSize) > totalSize {
		return 0, 0, nil, nil, false
	}
	if _, err := r.ReadAt(buf, off); err != nil {
		return 0, 0, nil, nil, false
	}
	tagID := binary.LittleEndian.Uint16(buf[0:2])
	var eaLen, adLen uint32
	var baseOff int
	var icbFlags uint16
	switch tagID {
	case 261: // File Entry
		fileType = buf[27]
		icbFlags = binary.LittleEndian.Uint16(buf[34:36])
		size = int64(binary.LittleEndian.Uint64(buf[56:64]))
		eaLen = binary.LittleEndian.Uint32(buf[168:172])
		adLen = binary.LittleEndian.Uint32(buf[172:176])
		baseOff = 176
	case 266: // Extended File Entry
		fileType = buf[27]
		icbFlags = binary.LittleEndian.Uint16(buf[34:36])
		size = int64(binary.LittleEndian.Uint64(buf[56:64]))
		eaLen = binary.LittleEndian.Uint32(buf[208:212])
		adLen = binary.LittleEndian.Uint32(buf[212:216])
		baseOff = 216
	default:
		return 0, 0, nil, nil, false
	}

	adStart := baseOff + int(eaLen)
	adEnd := adStart + int(adLen)
	if adStart < baseOff || adEnd > len(buf) {
		return 0, 0, nil, nil, false
	}
	adBytes := buf[adStart:adEnd]
	adType := icbFlags & 0x07
	switch adType {
	case 0: // Short Allocation Descriptors (8 bytes each: len(4), pos(4))
		for i := 0; i+8 <= len(adBytes); i += 8 {
			rawLen := binary.LittleEndian.Uint32(adBytes[i : i+4])
			extLen := int64(rawLen & 0x3FFFFFFF)
			extPos := binary.LittleEndian.Uint32(adBytes[i+4 : i+8])
			if extLen == 0 {
				continue
			}
			extOff := int64(partStart+extPos) * int64(blockSize)
			if extOff >= 0 && extOff+extLen <= totalSize {
				extents = append(extents, ISOExtent{Offset: extOff, Size: extLen})
			}
		}
	case 1: // Long Allocation Descriptors (16 bytes each: len(4), lba(4), part(2), impl(6))
		for i := 0; i+16 <= len(adBytes); i += 16 {
			rawLen := binary.LittleEndian.Uint32(adBytes[i : i+4])
			extLen := int64(rawLen & 0x3FFFFFFF)
			extPos := binary.LittleEndian.Uint32(adBytes[i+4 : i+8])
			if extLen == 0 {
				continue
			}
			extOff := int64(partStart+extPos) * int64(blockSize)
			if extOff >= 0 && extOff+extLen <= totalSize {
				extents = append(extents, ISOExtent{Offset: extOff, Size: extLen})
			}
		}
	case 3: // Embedded in ICB
		embedded = append([]byte(nil), adBytes...)
		if int64(len(embedded)) > size {
			embedded = embedded[:size]
		}
		extents = []ISOExtent{{Offset: off + int64(adStart), Size: int64(len(embedded))}}
	}
	return fileType, size, extents, embedded, true
}

func walkUDFDir(
	r io.ReaderAt,
	totalSize int64,
	partStart, blockSize, dirICBLBA uint32,
	prefix string,
	depth int,
	entries *int,
	files map[string]*WinPEISOFile,
) error {
	if depth > isoMaxDepth {
		return nil
	}
	fileType, dirSize, extents, embedded, ok := readUDFICB(r, totalSize, partStart, blockSize, dirICBLBA)
	if !ok || fileType != 4 || dirSize <= 0 || dirSize > isoMaxDirBytes {
		return nil
	}
	var dirData []byte
	if embedded != nil {
		dirData = embedded
	} else {
		f := &WinPEISOFile{Size: dirSize, Extents: extents}
		var err error
		dirData, err = io.ReadAll(OpenISOFileReader(r, f))
		if err != nil {
			return err
		}
	}

	pos := 0
	for pos+38 <= len(dirData) {
		if binary.LittleEndian.Uint16(dirData[pos:pos+2]) != 257 {
			break
		}
		chars := dirData[pos+18]
		lFI := int(dirData[pos+19])
		icbLBA := binary.LittleEndian.Uint32(dirData[pos+24 : pos+28])
		lIU := int(binary.LittleEndian.Uint16(dirData[pos+36 : pos+38]))
		nameStart := pos + 38 + lIU
		nameEnd := nameStart + lFI
		if nameEnd > len(dirData) {
			break
		}
		recLen := 38 + lIU + lFI
		if rem := recLen % 4; rem != 0 {
			recLen += 4 - rem
		}
		pos += recLen

		*entries++
		if *entries > isoMaxEntries {
			return nil
		}
		// Skip deleted (0x04) or parent (0x08) entries.
		if chars&0x0C != 0 || lFI == 0 {
			continue
		}
		name := decodeUDFString(dirData[nameStart:nameEnd])
		if name == "" || name == "." || name == ".." {
			continue
		}
		relPath := name
		if prefix != "" {
			relPath = prefix + "/" + name
		}
		lowerPath := strings.ToLower(relPath)

		isDir := (chars & 0x02) != 0
		if isDir {
			if err := walkUDFDir(r, totalSize, partStart, blockSize, icbLBA, relPath, depth+1, entries, files); err != nil {
				return err
			}
			continue
		}
		ft, fsize, fext, _, fok := readUDFICB(r, totalSize, partStart, blockSize, icbLBA)
		if !fok || ft != 5 || len(fext) == 0 {
			continue
		}
		files[lowerPath] = &WinPEISOFile{
			ISOPath: lowerPath,
			Name:    name,
			Size:    fsize,
			Extents: fext,
		}
	}
	return nil
}

func decodeUDFString(b []byte) string {
	if len(b) < 2 {
		return ""
	}
	switch b[0] {
	case 8:
		return strings.TrimSpace(string(b[1:]))
	case 16:
		raw := b[1:]
		if len(raw)%2 == 1 {
			raw = raw[:len(raw)-1]
		}
		u16 := make([]uint16, len(raw)/2)
		for i := range u16 {
			u16[i] = binary.BigEndian.Uint16(raw[2*i : 2*i+2])
		}
		return strings.TrimSpace(string(utf16.Decode(u16)))
	default:
		return strings.TrimSpace(string(b))
	}
}

// findEFIBCDHive searches under efi/ for Windows BCD registry hives ("regf")
// that use non-standard names on multi-boot rescue ISOs (e.g. efi/microsoft/boot/b64, b11, bcdu).
func findEFIBCDHive(r io.ReaderAt, files map[string]*WinPEISOFile) *WinPEISOFile {
	var cands []*WinPEISOFile
	for p, f := range files {
		if !strings.HasPrefix(p, "efi/") || f == nil || f.Size < 4096 || f.Size > isoMaxBCDBytes {
			continue
		}
		base := strings.ToLower(f.Name)
		if !strings.HasPrefix(base, "b") || strings.Contains(base, ".") {
			continue
		}
		cands = append(cands, f)
	}
	if len(cands) == 0 {
		return nil
	}
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].ISOPath < cands[j].ISOPath
	})

	var fallback *WinPEISOFile
	var hdr [4]byte
	for _, f := range cands {
		rs := OpenISOFileReader(r, f)
		if _, err := io.ReadFull(rs, hdr[:]); err != nil || string(hdr[:]) != "regf" {
			continue
		}
		if fallback == nil {
			fallback = f
		}
		// Prefer hives that already reference winload.efi
		if _, err := rs.Seek(0, io.SeekStart); err == nil {
			if raw, err := io.ReadAll(rs); err == nil && containsUTF16LEFold(raw, "winload.efi") {
				return f
			}
		}
	}
	return fallback
}

// isStandardWimbootDir reports whether dir is one of the built-in virtual directories
// exposed by iPXE wimboot (root, \Boot, \Sources, \EFI\Microsoft\Boot).
func isStandardWimbootDir(dir string) bool {
	switch strings.ToLower(strings.Trim(strings.ReplaceAll(dir, "\\", "/"), "/")) {
	case "", ".", "boot", "sources", "efi/microsoft/boot":
		return true
	default:
		return false
	}
}

// wimbootInitrdName returns the initrd filename to pass to wimboot for an ISO file.
// Files in standard wimboot directories keep their basename; files in custom folders
// (e.g. "wim/w11pe64.wim", "sboot/boot.sdi") are flattened to root ("wim_w11pe64.wim")
// to match the length-preserving path rewrite performed by PatchBCDForWimboot.
func wimbootInitrdName(f *WinPEISOFile, fallback string) string {
	if f == nil {
		return fallback
	}
	dir := path.Dir(f.ISOPath)
	if isStandardWimbootDir(dir) {
		return sanitizeInitrdName(f.Name, fallback)
	}
	return sanitizeInitrdName(strings.ReplaceAll(f.ISOPath, "/", "_"), fallback)
}

// PatchBCDForWimboot patches a Windows BCD registry hive in-place (preserving exact byte
// lengths) so WinPE ISOs boot cleanly via iPXE wimboot:
//   - When uefi is true, replaces UTF-16LE "winload.exe" / "winresume.exe" with ".efi".
//   - Flattens non-standard directory paths for .wim/.esd/.sdi entries (e.g.
//     "\WIM\W11PE64.wim" -> "\WIM_W11PE64.wim") because wimboot only creates virtual
//     directories for \, \Boot, \Sources, and \EFI\Microsoft\Boot.
func PatchBCDForWimboot(data []byte, uefi bool) ([]byte, bool) {
	if len(data) < 4096 || string(data[:4]) != "regf" {
		return data, false
	}
	out := append([]byte(nil), data...)
	changed := false
	if uefi {
		if replaceUTF16LEFold(out, "winload.exe", "winload.efi") {
			changed = true
		}
		if replaceUTF16LEFold(out, "winresume.exe", "winresume.efi") {
			changed = true
		}
	}
	if flattenBCDWimbootPaths(out) {
		changed = true
	}
	return out, changed
}

// flattenBCDWimbootPaths rewrites internal backslashes to underscores in UTF-16LE BCD paths
// pointing to .wim/.esd/.sdi files inside non-standard directories (preserving exact length).
func flattenBCDWimbootPaths(data []byte) bool {
	if len(data) < 12 {
		return false
	}
	changed := false
	for align := 0; align < 2; align++ {
		var cur []uint16
		runStart := align
		flush := func() {
			if len(cur) >= 5 {
				s := string(utf16.Decode(cur))
				lowerS := strings.ToLower(s)
				if strings.HasSuffix(lowerS, ".wim") || strings.HasSuffix(lowerS, ".esd") || strings.HasSuffix(lowerS, ".sdi") {
					if slash := strings.IndexByte(s, '\\'); slash >= 0 {
						relPath := s[slash:]
						if lastSlash := strings.LastIndexByte(relPath, '\\'); lastSlash > 0 {
							dir := relPath[1:lastSlash]
							if !isStandardWimbootDir(dir) {
								for k := 1; k <= lastSlash; k++ {
									if relPath[k] == '\\' {
										byteOff := runStart + (slash+k)*2
										data[byteOff] = '_'
										data[byteOff+1] = 0
										changed = true
									}
								}
							}
						}
					}
				}
			}
			cur = cur[:0]
		}
		for i := align; i+1 < len(data); i += 2 {
			u := binary.LittleEndian.Uint16(data[i : i+2])
			if isValidWIMPathChar(u) {
				if len(cur) == 0 {
					runStart = i
				}
				cur = append(cur, u)
				if len(cur) > 260 {
					drop := len(cur) - 260
					cur = cur[drop:]
					runStart += drop * 2
				}
				continue
			}
			flush()
		}
		flush()
	}
	return changed
}

func containsUTF16LEFold(data []byte, needle string) bool {
	nLen := len(needle) * 2
	if len(data) < nLen || nLen == 0 {
		return false
	}
	lower := strings.ToLower(needle)
	for i := 0; i+nLen <= len(data); i++ {
		if matchUTF16LEASCIIFold(data[i:i+nLen], lower) {
			return true
		}
	}
	return false
}

func replaceUTF16LEFold(data []byte, oldASCII, newASCII string) bool {
	if len(oldASCII) != len(newASCII) || len(oldASCII) == 0 {
		return false
	}
	nLen := len(oldASCII) * 2
	if len(data) < nLen {
		return false
	}
	lowerOld := strings.ToLower(oldASCII)
	changed := false
	for i := 0; i+nLen <= len(data); i++ {
		if matchUTF16LEASCIIFold(data[i:i+nLen], lowerOld) {
			for j := 0; j < len(newASCII); j++ {
				data[i+2*j] = newASCII[j]
				data[i+2*j+1] = 0
			}
			changed = true
			i += nLen - 1
		}
	}
	return changed
}

func matchUTF16LEASCIIFold(slice []byte, lowerASCII string) bool {
	for j := 0; j < len(lowerASCII); j++ {
		if slice[2*j+1] != 0 {
			return false
		}
		c := slice[2*j]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerASCII[j] {
			return false
		}
	}
	return true
}

const isoMaxBootMgrBytes = 8 * 1024 * 1024

// findUEFIBootMgr locates a Microsoft Windows UEFI Boot Manager (bootmgfw.efi) inside the ISO.
// Multiboot rescue ISOs (e.g. Anhdv Boot) often place GRUB2 or rEFInd at efi/boot/bootx64.efi,
// so generic .efi candidates are verified by PE header and Windows Boot Manager signatures.
func findUEFIBootMgr(r io.ReaderAt, files map[string]*WinPEISOFile) *WinPEISOFile {
	if f := findFirstFile(files,
		"efi/microsoft/boot/bootmgfw.efi",
		"efi/microsoft/boot/bootmgfw_ex.efi",
		"efi/boot/bootmgfw.efi",
		"efi/boot/bootmgfw_ex.efi",
	); f != nil {
		return f
	}
	if f := findFirstFile(files, "efi/boot/bootx64.efi"); f != nil && isWindowsBootMgrEFI(r, f) {
		return f
	}

	var cands []*WinPEISOFile
	for p, f := range files {
		if !strings.HasPrefix(p, "efi/") || !strings.HasSuffix(p, ".efi") || f == nil {
			continue
		}
		if f.Size < 64*1024 || f.Size > isoMaxBootMgrBytes {
			continue
		}
		cands = append(cands, f)
	}
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].ISOPath < cands[j].ISOPath
	})
	for _, f := range cands {
		if isWindowsBootMgrEFI(r, f) {
			return f
		}
	}
	return nil
}

// isWindowsBootMgrEFI checks whether an EFI binary inside the ISO is Microsoft's Windows Boot Manager
// (bootmgfw.efi) rather than GRUB2, rEFInd, shim, or another third-party bootloader.
func containsASCIIFold(data []byte, needle string) bool {
	n := len(needle)
	if n == 0 || len(data) < n {
		return false
	}
	firstLo := needle[0]
	if firstLo >= 'A' && firstLo <= 'Z' {
		firstLo += 'a' - 'A'
	}
	firstHi := firstLo
	if firstHi >= 'a' && firstHi <= 'z' {
		firstHi -= 'a' - 'A'
	}
	limit := len(data) - n
	for i := 0; i <= limit; i++ {
		b0 := data[i]
		if b0 != firstLo && b0 != firstHi {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			c := data[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			nc := needle[j]
			if nc >= 'A' && nc <= 'Z' {
				nc += 'a' - 'A'
			}
			if c != nc {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func isWindowsBootMgrEFI(r io.ReaderAt, f *WinPEISOFile) bool {
	if r == nil || f == nil || f.Size < 2 || f.Size > isoMaxBootMgrBytes {
		return false
	}
	var hdr [2]byte
	if _, err := io.ReadFull(OpenISOFileReader(r, f), hdr[:]); err != nil || hdr[0] != 'M' || hdr[1] != 'Z' {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(OpenISOFileReader(r, f), isoMaxBootMgrBytes))
	if err != nil || len(raw) < 2 {
		return false
	}
	if containsASCIIFold(raw, "bootmgfw.pdb") ||
		containsASCIIFold(raw, "bootmgfw.efi") ||
		containsASCIIFold(raw, "windows boot manager") ||
		containsUTF16LEFold(raw, "Windows Boot Manager") ||
		containsUTF16LEFold(raw, "bootmgfw.efi") {
		return true
	}
	return false
}

const (
	isoMinSDIBytes = 4 * 1024
	isoMaxSDIBytes = 16 * 1024 * 1024
	sdiMagicHeader = "$SDI0001"
)

// findBootSDI locates the Windows System Deployment Image (boot.sdi) inside an ISO.
// Rescue ISOs such as NHV-BOOT rename boot.sdi without a ".sdi" extension (e.g. Boot/nhvboot),
// so after standard path/suffix lookups we scan candidate files for the "$SDI0001" magic header.
func findBootSDI(r io.ReaderAt, files map[string]*WinPEISOFile) *WinPEISOFile {
	if f := findFirstFile(files,
		"boot/boot.sdi",
		"sboot/boot.sdi",
		"efi/microsoft/boot/boot.sdi",
	); f != nil {
		return f
	}
	if f := findFileBySuffix(files, "/boot.sdi", false); f != nil {
		return f
	}
	if f := findFileBySuffix(files, ".sdi", false); f != nil {
		return f
	}
	if r == nil {
		return nil
	}

	var cands []*WinPEISOFile
	for _, f := range files {
		if f == nil || f.Size < isoMinSDIBytes || f.Size > isoMaxSDIBytes {
			continue
		}
		if isBootImagePath(f.ISOPath) {
			continue
		}
		cands = append(cands, f)
	}
	sort.Slice(cands, func(i, j int) bool {
		pi := sdiCandidatePriority(cands[i].ISOPath)
		pj := sdiCandidatePriority(cands[j].ISOPath)
		if pi != pj {
			return pi < pj
		}
		return cands[i].ISOPath < cands[j].ISOPath
	})

	var hdr [8]byte
	for _, f := range cands {
		rs := OpenISOFileReader(r, f)
		if _, err := io.ReadFull(rs, hdr[:]); err == nil && string(hdr[:]) == sdiMagicHeader {
			return f
		}
	}
	return nil
}

func sdiCandidatePriority(isoPath string) int {
	switch {
	case strings.HasPrefix(isoPath, "boot/"):
		return 0
	case strings.HasPrefix(isoPath, "sboot/"):
		return 1
	case strings.HasPrefix(isoPath, "efi/"):
		return 2
	default:
		return 3
	}
}

// findLegacyBootMgr locates a Microsoft Legacy BIOS Windows Boot Manager (bootmgr or bootmgr.exe)
// inside the ISO, falling back to binary signature inspection for renamed bootmgr files.
func findLegacyBootMgr(r io.ReaderAt, files map[string]*WinPEISOFile) *WinPEISOFile {
	if f := findFirstFile(files,
		"bootmgr.exe",
		"boot/bootmgr.exe",
		"bootmgr",
		"boot/bootmgr",
	); f != nil {
		return f
	}
	if r == nil {
		return nil
	}

	var cands []*WinPEISOFile
	for p, f := range files {
		if f == nil || f.Size < 64*1024 || f.Size > 4*1024*1024 {
			continue
		}
		// Only inspect root, boot/, or sboot/ files to avoid scanning hundreds of unrelated app/driver binaries.
		if strings.Contains(p, "/") && !strings.HasPrefix(p, "boot/") && !strings.HasPrefix(p, "sboot/") {
			continue
		}
		if isBootImagePath(p) || strings.HasSuffix(p, ".efi") || strings.HasSuffix(p, ".sdi") || strings.HasSuffix(p, ".ttf") || strings.HasSuffix(p, ".dll") || strings.HasSuffix(p, ".sys") {
			continue
		}
		cands = append(cands, f)
	}
	sort.Slice(cands, func(i, j int) bool {
		pi := sdiCandidatePriority(cands[i].ISOPath)
		pj := sdiCandidatePriority(cands[j].ISOPath)
		if pi != pj {
			return pi < pj
		}
		return cands[i].ISOPath < cands[j].ISOPath
	})
	for _, f := range cands {
		if isWindowsLegacyBootMgr(r, f) {
			return f
		}
	}
	return nil
}

func isWindowsLegacyBootMgr(r io.ReaderAt, f *WinPEISOFile) bool {
	if r == nil || f == nil || f.Size < 64*1024 || f.Size > 4*1024*1024 {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(OpenISOFileReader(r, f), 4*1024*1024))
	if err != nil || len(raw) < 64*1024 {
		return false
	}
	if bytes.Contains(raw, []byte("BMXH")) && containsASCIIFold(raw, "BOOTMGR") {
		return true
	}
	if raw[0] == 'M' && raw[1] == 'Z' {
		if containsASCIIFold(raw, "bootmgr.pdb") ||
			containsASCIIFold(raw, "bootmgr.exe") ||
			containsUTF16LEFold(raw, "bootmgr.exe") {
			return true
		}
	}
	return false
}
