package server

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

const (
	maxTeraByteZipBytes    = 256 * 1024 * 1024 // 256 MiB safety cap for full-download fallback
	maxTeraByteISOBytes    = 256 * 1024 * 1024 // 256 MiB safety cap for nested iflnet.iso extraction
	maxTeraByteBinaryBytes = 32 * 1024 * 1024  // 32 MiB cap for extracted imagel ELF
	isoSectorSize          = 2048
	maxISODirBytes         = 4 * 1024 * 1024
	maxISOWalkDepth        = 8
	eocdSearchTailBytes    = 65536
	zipEOCDSignature       = 0x06054b50
	zipCentralDirSignature = 0x02014b50
	zipLocalFileSignature  = 0x04034b50
	// Cloudflare on terabyteunlimited.com blocks Go's default "Go-http-client/1.1" UA with HTTP 403.
	teraByteRequestUA      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	teraByteRequestReferer = "https://www.terabyteunlimited.com/downloads/"
)

func applyTeraByteRequestHeaders(req *http.Request) {
	req.Header.Set("User-Agent", teraByteRequestUA)
	req.Header.Set("Accept", "application/zip, application/octet-stream, */*")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Referer", teraByteRequestReferer)
}

// TeraByteDownloadResult summarizes an automated TeraByte imagel download or import.
type TeraByteDownloadResult struct {
	OK                  bool                    `json:"ok"`
	BinaryPath          string                  `json:"binary_path"`
	SizeBytes           int64                   `json:"size_bytes"`
	SourceEntry         string                  `json:"source_entry"`
	Arch                string                  `json:"arch,omitempty"`
	UsedRange           bool                    `json:"used_range"`
	FallbackBinaryPath  string                  `json:"fallback_binary_path,omitempty"`
	FallbackSizeBytes   int64                   `json:"fallback_size_bytes,omitempty"`
	FallbackSourceEntry string                  `json:"fallback_source_entry,omitempty"`
	FallbackWarning     string                  `json:"fallback_warning,omitempty"`
	Plugins             []contract.PluginStatus `json:"plugins,omitempty"`
}

type zipCDEntry struct {
	Name           string
	Method         uint16
	CompressedSize uint32
	UncompressedSz uint32
	LocalHeaderOff uint32
}

// DownloadTeraByteImagel downloads a TeraByte Image for Linux archive (ifl_en_trial_x64.zip
// or ifl_en_trial.zip), extracts the Linux ELF binary (x64/imagel64 inside x64-bin.zip,
// tbu/imagel inside iflnet.iso -> INITRMFS.GZ, or a direct imagel/imagel64 entry),
// verifies the ELF header, and atomically writes it to destPath.
// When the origin supports HTTP Range requests and the archive contains x64-bin.zip or a
// direct imagel entry, it fetches only the ~1.2 MB entry instead of the full archive.
func DownloadTeraByteImagel(ctx context.Context, client *http.Client, downloadURL, destPath string) (TeraByteDownloadResult, error) {
	if strings.TrimSpace(downloadURL) == "" {
		downloadURL = contract.TeraByteDownloadURL
	}
	if strings.TrimSpace(destPath) == "" {
		return TeraByteDownloadResult{}, errors.New("destination path is required")
	}
	if client == nil {
		client = &http.Client{Timeout: 4 * time.Minute}
	}

	var (
		binData     []byte
		sourceEntry string
		usedRange   bool
	)

	// Fast path: HTTP Range fetch of only the Central Directory + x64-bin.zip (~1.2 MB).
	if data, entry, ok := tryRangeExtractImagel(ctx, client, downloadURL); ok {
		binData = data
		sourceEntry = entry
		usedRange = true
	} else {
		// Fallback: stream the entire archive to a temporary file and extract (supports iflnet.iso too).
		data, entry, libs, err := fullDownloadExtractImagel(ctx, client, downloadURL)
		if err != nil {
			return TeraByteDownloadResult{}, err
		}
		binData = data
		sourceEntry = entry
		if len(libs) > 0 && detectImagelArch(data) == "386" {
			libsDest := filepath.Join(filepath.Dir(destPath), filepath.Base(contract.TeraBytePlugin32LibsRelPath))
			_ = writeFileAtomically(libsDest, libs, 0o644)
		}
	}

	if err := validateELFImagel(binData); err != nil {
		return TeraByteDownloadResult{}, err
	}
	arch := detectImagelArch(binData)

	if err := writeExecutableAtomically(destPath, binData); err != nil {
		return TeraByteDownloadResult{}, err
	}

	relPath := contract.TeraBytePluginRelPath
	if arch == "386" && strings.EqualFold(filepath.Base(destPath), filepath.Base(contract.TeraBytePlugin32RelPath)) {
		relPath = contract.TeraBytePlugin32RelPath
	}

	return TeraByteDownloadResult{
		OK:          true,
		BinaryPath:  relPath,
		SizeBytes:   int64(len(binData)),
		SourceEntry: sourceEntry,
		Arch:        arch,
		UsedRange:   usedRange,
	}, nil
}

// DownloadTeraByteImagelDual downloads both the 64-bit (custom/plugins/imagel64) and 32-bit
// (custom/plugins/imagel32, for legacy non-AVX CPUs) TeraByte imagel binaries side-by-side.
// If url32 is empty, only url64 is downloaded. If one succeeds and the other fails,
// the succeeded binary is kept and FallbackWarning describes the partial failure.
func DownloadTeraByteImagelDual(ctx context.Context, client *http.Client, url64, url32, rootDir string) (TeraByteDownloadResult, error) {
	if strings.TrimSpace(rootDir) == "" {
		return TeraByteDownloadResult{}, errors.New("root directory is required")
	}
	dest64 := filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePluginRelPath))
	dest32 := filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePlugin32RelPath))

	res64, err64 := DownloadTeraByteImagel(ctx, client, url64, dest64)
	if strings.TrimSpace(url32) == "" {
		return res64, err64
	}

	res32, err32 := DownloadTeraByteImagel(ctx, client, url32, dest32)
	if err64 != nil && err32 != nil {
		return TeraByteDownloadResult{}, fmt.Errorf("64-bit: %w; 32-bit: %w", err64, err32)
	}
	if err64 != nil {
		res32.FallbackWarning = fmt.Sprintf("không tải được bản 64-bit (%v); đã cài bản 32-bit tương thích mọi CPU", err64)
		return res32, nil
	}
	if err32 != nil {
		res64.FallbackWarning = fmt.Sprintf("đã cài bản 64-bit nhưng không tải được bản 32-bit cho CPU cũ (%v)", err32)
		return res64, nil
	}

	res64.FallbackBinaryPath = res32.BinaryPath
	res64.FallbackSizeBytes = res32.SizeBytes
	res64.FallbackSourceEntry = res32.SourceEntry
	return res64, nil
}

// ImportTeraByteImagel imports a user-supplied TeraByte archive (.zip) or raw Linux ELF binary
// (imagel / imagel64), validates the ELF header, and atomically writes it to destPath.
func ImportTeraByteImagel(r io.Reader, filename, destPath string) (TeraByteDownloadResult, error) {
	if strings.TrimSpace(destPath) == "" {
		return TeraByteDownloadResult{}, errors.New("destination path is required")
	}
	binData, sourceEntry, err := readAndExtractUploadedImagel(r, filename)
	if err != nil {
		return TeraByteDownloadResult{}, err
	}
	if err := writeExecutableAtomically(destPath, binData); err != nil {
		return TeraByteDownloadResult{}, err
	}
	return TeraByteDownloadResult{
		OK:          true,
		BinaryPath:  contract.TeraBytePluginRelPath,
		SizeBytes:   int64(len(binData)),
		SourceEntry: sourceEntry,
		Arch:        detectImagelArch(binData),
	}, nil
}

type extractedImagel struct {
	Data        []byte
	SourceEntry string
	Arch        string
	LibsTarGz   []byte
}

// ImportTeraByteImagelDual imports a TeraByte archive (.zip, including ifl_en_trial_x64.zip
// and ifl_en_trial.zip), .iso, or raw Linux ELF binary and routes each discovered binary by
// ELF architecture without clobbering the other architecture:
//   - ELF64 -> custom/plugins/imagel64
//   - ELF32 -> custom/plugins/imagel32
//
// If a single uploaded .zip contains both ELF64 and ELF32 binaries (for example a combined zip
// or an archive with both x64-bin.zip and a 32-bit iflnet.iso), both are extracted and saved.
func ImportTeraByteImagelDual(r io.Reader, filename, rootDir string) (TeraByteDownloadResult, error) {
	if strings.TrimSpace(rootDir) == "" {
		return TeraByteDownloadResult{}, errors.New("root directory is required")
	}
	bin64, bin32, err := readAndExtractUploadedImagelDual(r, filename)
	if err != nil {
		return TeraByteDownloadResult{}, err
	}

	if bin64 != nil {
		dest64 := filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePluginRelPath))
		if err := writeExecutableAtomically(dest64, bin64.Data); err != nil {
			return TeraByteDownloadResult{}, err
		}
	}
	if bin32 != nil {
		dest32 := filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePlugin32RelPath))
		if err := writeExecutableAtomically(dest32, bin32.Data); err != nil {
			return TeraByteDownloadResult{}, err
		}
		if len(bin32.LibsTarGz) > 0 {
			libsDest := filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePlugin32LibsRelPath))
			if err := writeFileAtomically(libsDest, bin32.LibsTarGz, 0o644); err != nil {
				return TeraByteDownloadResult{}, err
			}
		}
	}

	if bin64 != nil {
		res := TeraByteDownloadResult{
			OK:          true,
			BinaryPath:  contract.TeraBytePluginRelPath,
			SizeBytes:   int64(len(bin64.Data)),
			SourceEntry: bin64.SourceEntry,
			Arch:        "amd64",
		}
		if bin32 != nil {
			res.FallbackBinaryPath = contract.TeraBytePlugin32RelPath
			res.FallbackSizeBytes = int64(len(bin32.Data))
			res.FallbackSourceEntry = bin32.SourceEntry
		}
		return res, nil
	}
	return TeraByteDownloadResult{
		OK:          true,
		BinaryPath:  contract.TeraBytePlugin32RelPath,
		SizeBytes:   int64(len(bin32.Data)),
		SourceEntry: bin32.SourceEntry,
		Arch:        "386",
	}, nil
}

func readAndExtractUploadedImagelDual(r io.Reader, filename string) (bin64 *extractedImagel, bin32 *extractedImagel, err error) {
	if r == nil {
		return nil, nil, errors.New("file rỗng")
	}

	tmpFile, err := os.CreateTemp("", "lan-deploy-terabyte-import-*")
	if err != nil {
		return nil, nil, fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	written, err := io.Copy(tmpFile, io.LimitReader(r, maxTeraByteZipBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("đọc file tải lên: %w", err)
	}
	if written == 0 {
		return nil, nil, errors.New("file tải lên rỗng")
	}
	if written > maxTeraByteZipBytes {
		return nil, nil, fmt.Errorf("file vượt quá giới hạn %d MB", maxTeraByteZipBytes/(1024*1024))
	}

	var magic [4]byte
	if _, err := tmpFile.ReadAt(magic[:], 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, fmt.Errorf("đọc header file: %w", err)
	}

	lowerName := strings.ToLower(strings.TrimSpace(filename))
	if bytes.Equal(magic[:], []byte{'P', 'K', 0x03, 0x04}) || strings.HasSuffix(lowerName, ".zip") {
		b64, b32, err := extractDualImagelFromZipReader(tmpFile, written)
		if err != nil {
			return nil, nil, fmt.Errorf("không tìm thấy binary imagel trong file zip: %w", err)
		}
		return b64, b32, nil
	}

	var binData []byte
	var sourceEntry string
	var libsTarGz []byte
	if strings.HasSuffix(lowerName, ".iso") || isISO9660File(tmpFile) {
		data, entry, libs, err := extractImagelFromISOReader(tmpFile, written)
		if err != nil {
			return nil, nil, fmt.Errorf("không tìm thấy binary imagel trong file ISO: %w", err)
		}
		binData = data
		sourceEntry = entry
		libsTarGz = libs
	} else if bytes.Equal(magic[:], []byte{0x7f, 'E', 'L', 'F'}) {
		if written > maxTeraByteBinaryBytes {
			return nil, nil, fmt.Errorf("file imagel vượt quá giới hạn %d MB", maxTeraByteBinaryBytes/(1024*1024))
		}
		if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
			return nil, nil, err
		}
		binData, err = io.ReadAll(io.LimitReader(tmpFile, maxTeraByteBinaryBytes+1))
		if err != nil {
			return nil, nil, err
		}
		sourceEntry = filepath.Base(strings.TrimSpace(filename))
		if sourceEntry == "" || sourceEntry == "." || sourceEntry == "/" {
			sourceEntry = "imagel"
		}
	} else {
		return nil, nil, errors.New("chỉ hỗ trợ file .zip / .iso của TeraByte hoặc binary Linux ELF (imagel)")
	}

	if err := validateELFImagel(binData); err != nil {
		return nil, nil, err
	}
	item := &extractedImagel{Data: binData, SourceEntry: sourceEntry, Arch: detectImagelArch(binData), LibsTarGz: libsTarGz}
	if item.Arch == "386" {
		return nil, item, nil
	}
	return item, nil, nil
}

func extractDualImagelFromZipReader(r io.ReaderAt, size int64) (bin64 *extractedImagel, bin32 *extractedImagel, err error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, nil, fmt.Errorf("open zip archive: %w", err)
	}

	record := func(data []byte, entry string) {
		if validateELFImagel(data) != nil {
			return
		}
		arch := detectImagelArch(data)
		if arch == "386" {
			if bin32 == nil {
				bin32 = &extractedImagel{Data: data, SourceEntry: entry, Arch: "386"}
			}
		} else if bin64 == nil {
			bin64 = &extractedImagel{Data: data, SourceEntry: entry, Arch: "amd64"}
		}
	}

	// Pass 1: direct imagel64 / imagel entries.
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !isImagelEntryName(f.Name) {
			continue
		}
		if data, rErr := readZipFileLimited(f); rErr == nil {
			record(data, f.Name)
		}
	}

	// Pass 2: nested x64-bin.zip inside TeraByte's ifl_en_trial_x64.zip.
	for _, f := range zr.File {
		if bin64 != nil && bin32 != nil {
			break
		}
		if f.FileInfo().IsDir() || !strings.EqualFold(path.Base(f.Name), "x64-bin.zip") {
			continue
		}
		if innerZip, rErr := readZipFileLimited(f); rErr == nil {
			if b64, b32, subErr := extractDualImagelFromZipReader(bytes.NewReader(innerZip), int64(len(innerZip))); subErr == nil {
				if b64 != nil && bin64 == nil {
					b64.SourceEntry = f.Name + " -> " + b64.SourceEntry
					bin64 = b64
				}
				if b32 != nil && bin32 == nil {
					b32.SourceEntry = f.Name + " -> " + b32.SourceEntry
					bin32 = b32
				}
			}
		}
	}

	// Pass 3: nested iflnet.iso inside ifl_en_trial.zip (or combined zip) if either arch is still missing.
	for _, f := range zr.File {
		if bin64 != nil && bin32 != nil {
			break
		}
		if f.FileInfo().IsDir() || !strings.HasSuffix(strings.ToLower(path.Base(f.Name)), ".iso") {
			continue
		}
		if data, innerName, libsTarGz, isoErr := extractImagelFromZippedISO(f); isoErr == nil {
			record(data, f.Name+" -> "+innerName)
			if bin32 != nil && len(bin32.LibsTarGz) == 0 && len(libsTarGz) > 0 {
				bin32.LibsTarGz = libsTarGz
			}
		}
	}

	if bin64 == nil && bin32 == nil {
		return nil, nil, errors.New("không tìm thấy binary imagel / imagel64 trong gói zip TeraByte")
	}
	return bin64, bin32, nil
}

func readAndExtractUploadedImagel(r io.Reader, filename string) ([]byte, string, error) {
	if r == nil {
		return nil, "", errors.New("file rỗng")
	}

	tmpFile, err := os.CreateTemp("", "lan-deploy-terabyte-import-*")
	if err != nil {
		return nil, "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	written, err := io.Copy(tmpFile, io.LimitReader(r, maxTeraByteZipBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("đọc file tải lên: %w", err)
	}
	if written == 0 {
		return nil, "", errors.New("file tải lên rỗng")
	}
	if written > maxTeraByteZipBytes {
		return nil, "", fmt.Errorf("file vượt quá giới hạn %d MB", maxTeraByteZipBytes/(1024*1024))
	}

	var magic [4]byte
	if _, err := tmpFile.ReadAt(magic[:], 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, "", fmt.Errorf("đọc header file: %w", err)
	}

	var (
		binData     []byte
		sourceEntry string
	)
	lowerName := strings.ToLower(strings.TrimSpace(filename))
	if bytes.Equal(magic[:], []byte{'P', 'K', 0x03, 0x04}) || strings.HasSuffix(lowerName, ".zip") {
		data, entry, err := extractImagelFromZipReader(tmpFile, written)
		if err != nil {
			return nil, "", fmt.Errorf("không tìm thấy binary imagel trong file zip: %w", err)
		}
		binData = data
		sourceEntry = entry
	} else if strings.HasSuffix(lowerName, ".iso") || isISO9660File(tmpFile) {
		data, entry, _, err := extractImagelFromISOReader(tmpFile, written)
		if err != nil {
			return nil, "", fmt.Errorf("không tìm thấy binary imagel trong file ISO: %w", err)
		}
		binData = data
		sourceEntry = entry
	} else if bytes.Equal(magic[:], []byte{0x7f, 'E', 'L', 'F'}) {
		if written > maxTeraByteBinaryBytes {
			return nil, "", fmt.Errorf("file imagel vượt quá giới hạn %d MB", maxTeraByteBinaryBytes/(1024*1024))
		}
		if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
			return nil, "", err
		}
		binData, err = io.ReadAll(io.LimitReader(tmpFile, maxTeraByteBinaryBytes+1))
		if err != nil {
			return nil, "", err
		}
		sourceEntry = filepath.Base(strings.TrimSpace(filename))
		if sourceEntry == "" || sourceEntry == "." || sourceEntry == "/" {
			sourceEntry = "imagel"
		}
	} else {
		return nil, "", errors.New("chỉ hỗ trợ file .zip / .iso của TeraByte hoặc binary Linux ELF (imagel)")
	}

	if err := validateELFImagel(binData); err != nil {
		return nil, "", err
	}
	return binData, sourceEntry, nil
}

func tryRangeExtractImagel(ctx context.Context, client *http.Client, downloadURL string) ([]byte, string, bool) {
	headReq, err := http.NewRequestWithContext(ctx, http.MethodHead, downloadURL, nil)
	if err != nil {
		return nil, "", false
	}
	applyTeraByteRequestHeaders(headReq)
	headReq.Header.Set("Accept-Encoding", "identity")
	headResp, err := client.Do(headReq)
	if err != nil {
		return nil, "", false
	}
	_ = headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK {
		return nil, "", false
	}
	if !strings.Contains(strings.ToLower(headResp.Header.Get("Accept-Ranges")), "bytes") {
		return nil, "", false
	}
	totalSize, err := strconv.ParseInt(headResp.Header.Get("Content-Length"), 10, 64)
	if err != nil || totalSize < 64 {
		return nil, "", false
	}

	tailStart := totalSize - eocdSearchTailBytes
	if tailStart < 0 {
		tailStart = 0
	}
	tail, err := fetchByteRange(ctx, client, downloadURL, tailStart, totalSize-1)
	if err != nil {
		return nil, "", false
	}

	cdOffset, cdSize, ok := parseZipEOCD(tail)
	if !ok || cdSize == 0 || int64(cdOffset)+int64(cdSize) > totalSize {
		return nil, "", false
	}

	cdBytes, err := fetchByteRange(ctx, client, downloadURL, int64(cdOffset), int64(cdOffset)+int64(cdSize)-1)
	if err != nil {
		return nil, "", false
	}
	entries := parseZipCentralDir(cdBytes)

	// Prefer direct imagel/imagel64 entry if present, otherwise x64-bin.zip nested archive.
	var target *zipCDEntry
	isNestedZip := false
	for i := range entries {
		if isImagelEntryName(entries[i].Name) {
			target = &entries[i]
			break
		}
	}
	if target == nil {
		for i := range entries {
			if strings.EqualFold(path.Base(entries[i].Name), "x64-bin.zip") {
				target = &entries[i]
				isNestedZip = true
				break
			}
		}
	}
	if target == nil || target.CompressedSize == 0 || target.UncompressedSz > maxTeraByteBinaryBytes {
		return nil, "", false
	}

	// Fetch local file header (30 bytes + up to 512 bytes filename/extra) + compressed payload.
	fetchStart := int64(target.LocalHeaderOff)
	fetchEnd := fetchStart + 30 + int64(len(target.Name)) + 512 + int64(target.CompressedSize)
	if fetchEnd >= totalSize {
		fetchEnd = totalSize - 1
	}
	raw, err := fetchByteRange(ctx, client, downloadURL, fetchStart, fetchEnd)
	if err != nil || len(raw) < 30 {
		return nil, "", false
	}
	if binary.LittleEndian.Uint32(raw[0:4]) != zipLocalFileSignature {
		return nil, "", false
	}
	fnLen := int(binary.LittleEndian.Uint16(raw[26:28]))
	exLen := int(binary.LittleEndian.Uint16(raw[28:30]))
	dataStart := 30 + fnLen + exLen
	dataEnd := dataStart + int(target.CompressedSize)
	if dataEnd > len(raw) {
		return nil, "", false
	}

	payload, err := decompressZipEntry(raw[dataStart:dataEnd], target.Method, int64(target.UncompressedSz))
	if err != nil {
		return nil, "", false
	}

	if !isNestedZip {
		return payload, target.Name, true
	}

	innerBin, innerName, err := extractImagelFromZipReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		return nil, "", false
	}
	return innerBin, target.Name + " -> " + innerName, true
}

func fullDownloadExtractImagel(ctx context.Context, client *http.Client, downloadURL string) ([]byte, string, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, "", nil, fmt.Errorf("create download request: %w", err)
	}
	applyTeraByteRequestHeaders(req)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", nil, fmt.Errorf("download TeraByte archive: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", nil, fmt.Errorf("download TeraByte archive: HTTP %d", resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp("", "lan-deploy-terabyte-*.zip")
	if err != nil {
		return nil, "", nil, fmt.Errorf("create temp zip file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	written, err := io.Copy(tmpFile, io.LimitReader(resp.Body, maxTeraByteZipBytes+1))
	if err != nil {
		return nil, "", nil, fmt.Errorf("save TeraByte archive: %w", err)
	}
	if written > maxTeraByteZipBytes {
		return nil, "", nil, fmt.Errorf("TeraByte archive exceeds %d MiB limit", maxTeraByteZipBytes/(1024*1024))
	}

	b64, b32, err := extractDualImagelFromZipReader(tmpFile, written)
	if err != nil {
		return nil, "", nil, err
	}
	if b64 != nil {
		return b64.Data, b64.SourceEntry, nil, nil
	}
	return b32.Data, b32.SourceEntry, b32.LibsTarGz, nil
}

func extractImagelFromZipReader(r io.ReaderAt, size int64) ([]byte, string, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, "", fmt.Errorf("open zip archive: %w", err)
	}

	// Pass 1: direct imagel64 / imagel entry.
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if isImagelEntryName(f.Name) {
			data, err := readZipFileLimited(f)
			if err != nil {
				return nil, "", err
			}
			return data, f.Name, nil
		}
	}

	// Pass 2: nested x64-bin.zip inside TeraByte's ifl_en_trial_x64.zip.
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if strings.EqualFold(path.Base(f.Name), "x64-bin.zip") {
			innerZip, err := readZipFileLimited(f)
			if err != nil {
				return nil, "", err
			}
			data, innerName, err := extractImagelFromZipReader(bytes.NewReader(innerZip), int64(len(innerZip)))
			if err != nil {
				return nil, "", err
			}
			return data, f.Name + " -> " + innerName, nil
		}
	}

	// Pass 3: nested iflnet.iso inside TeraByte's 32-bit ifl_en_trial.zip (686).
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if strings.HasSuffix(strings.ToLower(path.Base(f.Name)), ".iso") {
			data, innerName, _, err := extractImagelFromZippedISO(f)
			if err == nil {
				return data, f.Name + " -> " + innerName, nil
			}
		}
	}

	return nil, "", errors.New("không tìm thấy binary imagel / imagel64 trong gói zip TeraByte")
}

func extractImagelFromZippedISO(f *zip.File) ([]byte, string, []byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, "", nil, fmt.Errorf("open iso entry %s: %w", f.Name, err)
	}
	defer func() { _ = rc.Close() }()

	tmpISO, err := os.CreateTemp("", "lan-deploy-iflnet-*.iso")
	if err != nil {
		return nil, "", nil, fmt.Errorf("create temp iso: %w", err)
	}
	tmpPath := tmpISO.Name()
	defer func() {
		_ = tmpISO.Close()
		_ = os.Remove(tmpPath)
	}()

	written, err := io.Copy(tmpISO, io.LimitReader(rc, maxTeraByteISOBytes+1))
	if err != nil {
		return nil, "", nil, fmt.Errorf("extract iso entry %s: %w", f.Name, err)
	}
	if written > maxTeraByteISOBytes {
		return nil, "", nil, fmt.Errorf("iso entry %s exceeds size limit", f.Name)
	}
	return extractImagelFromISOReader(tmpISO, written)
}

func isISO9660File(r io.ReaderAt) bool {
	var sig [6]byte
	if _, err := r.ReadAt(sig[:], 16*isoSectorSize); err != nil {
		return false
	}
	return sig[0] == 1 && string(sig[1:6]) == "CD001"
}

// extractImagelFromISOReader parses an ISO9660 filesystem (pure Go stdlib) to locate
// INITRMFS.GZ and stream-extracts tbu/imagel plus its 32-bit glibc runtime .so libraries
// (packed as a gzipped tar archive) in a single pass.
func extractImagelFromISOReader(r io.ReaderAt, isoSize int64) ([]byte, string, []byte, error) {
	var pvd [isoSectorSize]byte
	if _, err := r.ReadAt(pvd[:], 16*isoSectorSize); err != nil {
		return nil, "", nil, fmt.Errorf("đọc ISO9660 PVD: %w", err)
	}
	if pvd[0] != 1 || string(pvd[1:6]) != "CD001" {
		return nil, "", nil, errors.New("không phải ảnh đĩa ISO9660 hợp lệ")
	}

	rootLBA := binary.LittleEndian.Uint32(pvd[156+2 : 156+6])
	rootSize := binary.LittleEndian.Uint32(pvd[156+10 : 156+14])

	initrdName, initrdLBA, initrdSize, found := findISOFile(r, isoSize, rootLBA, rootSize, 0, func(name string) bool {
		upper := strings.ToUpper(name)
		return upper == "INITRMFS.GZ" || upper == "INITRD.GZ" || upper == "INITRAMFS.GZ"
	})
	if !found {
		return nil, "", nil, errors.New("không tìm thấy INITRMFS.GZ trong iflnet.iso")
	}

	offset := int64(initrdLBA) * isoSectorSize
	if offset < 0 || offset+int64(initrdSize) > isoSize {
		return nil, "", nil, errors.New("vị trí INITRMFS.GZ trong ISO vượt ngoài kích thước file")
	}

	sr := io.NewSectionReader(r, offset, int64(initrdSize))
	gz, err := gzip.NewReader(sr)
	if err != nil {
		return nil, "", nil, fmt.Errorf("giải nén gzip %s: %w", initrdName, err)
	}
	defer func() { _ = gz.Close() }()

	data, cpioName, libsTarGz, err := extractImagelFromNewcCPIO(gz)
	if err != nil {
		return nil, "", nil, err
	}
	return data, initrdName + " -> " + cpioName, libsTarGz, nil
}

func findISOFile(r io.ReaderAt, isoSize int64, dirLBA, dirSize uint32, depth int, match func(string) bool) (string, uint32, uint32, bool) {
	if depth > maxISOWalkDepth || dirSize == 0 || dirSize > maxISODirBytes {
		return "", 0, 0, false
	}
	dirOff := int64(dirLBA) * isoSectorSize
	if dirOff < 0 || dirOff+int64(dirSize) > isoSize {
		return "", 0, 0, false
	}
	buf := make([]byte, dirSize)
	if _, err := r.ReadAt(buf, dirOff); err != nil {
		return "", 0, 0, false
	}

	pos := 0
	for pos < len(buf) {
		recLen := int(buf[pos])
		if recLen == 0 {
			// Advance to next 2048-byte sector boundary.
			pos = ((pos / isoSectorSize) + 1) * isoSectorSize
			continue
		}
		if recLen < 33 || pos+recLen > len(buf) {
			break
		}
		entryLBA := binary.LittleEndian.Uint32(buf[pos+2 : pos+6])
		entrySize := binary.LittleEndian.Uint32(buf[pos+10 : pos+14])
		flags := buf[pos+25]
		nameLen := int(buf[pos+32])
		if 33+nameLen > recLen {
			pos += recLen
			continue
		}
		rawName := string(buf[pos+33 : pos+33+nameLen])
		pos += recLen
		if rawName == "\x00" || rawName == "\x01" {
			continue
		}
		cleanName := rawName
		if idx := strings.IndexByte(cleanName, ';'); idx >= 0 {
			cleanName = cleanName[:idx]
		}
		cleanName = strings.TrimSuffix(cleanName, ".")
		isDir := (flags & 0x02) != 0
		if !isDir && match(cleanName) {
			return cleanName, entryLBA, entrySize, true
		}
		if isDir {
			if foundName, lba, sz, ok := findISOFile(r, isoSize, entryLBA, entrySize, depth+1, match); ok {
				return cleanName + "/" + foundName, lba, sz, true
			}
		}
	}
	return "", 0, 0, false
}

// isImagel32RuntimeLib matches the essential 32-bit glibc/C++/ncurses/zstd/TLS shared libraries
// inside TeraByte's INITRMFS.GZ needed to run the dynamically linked UPX-packed tbu/imagel
// on Alpine x86_64 (musl) PXE initramfs.
func isImagel32RuntimeLib(cpioName string) bool {
	clean := strings.TrimPrefix(strings.ReplaceAll(cpioName, "\\", "/"), "./")
	dir, base := path.Split(clean)
	if dir != "lib/" && dir != "usr/lib/" {
		return false
	}
	if !strings.Contains(base, ".so") {
		return false
	}
	prefixes := []string{
		"ld-",
		"libc-", "libc.so",
		"libm-", "libm.so",
		"libdl-", "libdl.so",
		"libpthread-", "libpthread.so",
		"librt-", "librt.so",
		"libgcc_s.so",
		"libstdc++.so",
		"libncurses", "libtinfo",
		"libz.so", "libzstd.so",
		"libresolv-", "libresolv.so",
		"libnss_files", "libnss_dns",
		"libssl.so", "libcrypto.so",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(base, p) {
			return true
		}
	}
	return false
}

// extractImagelFromNewcCPIO stream-parses an SVR4 newc ("070701") CPIO archive in a single pass,
// extracting both the imagel binary and a gzipped tar bundle of its 32-bit runtime .so libraries.
func extractImagelFromNewcCPIO(r io.Reader) ([]byte, string, []byte, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	var (
		hdr        [110]byte
		imagelData []byte
		imagelName string
		libsBuf    bytes.Buffer
		libsCount  int
		seenLibs   = make(map[string]struct{})
	)
	libsGZ := gzip.NewWriter(&libsBuf)
	libsTar := tar.NewWriter(libsGZ)

	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return nil, "", nil, fmt.Errorf("đọc header CPIO: %w", err)
		}
		magic := string(hdr[0:6])
		if magic != "070701" && magic != "070702" {
			return nil, "", nil, fmt.Errorf("định dạng CPIO không hỗ trợ (magic=%q)", magic)
		}
		mode, err := strconv.ParseUint(string(hdr[14:22]), 16, 64)
		if err != nil {
			return nil, "", nil, fmt.Errorf("parse CPIO mode: %w", err)
		}
		fileSize, err := strconv.ParseUint(string(hdr[54:62]), 16, 64)
		if err != nil {
			return nil, "", nil, fmt.Errorf("parse CPIO filesize: %w", err)
		}
		nameSize, err := strconv.ParseUint(string(hdr[94:102]), 16, 64)
		if err != nil {
			return nil, "", nil, fmt.Errorf("parse CPIO namesize: %w", err)
		}
		if nameSize == 0 || nameSize > 4096 {
			return nil, "", nil, fmt.Errorf("CPIO namesize không hợp lệ (%d)", nameSize)
		}

		nameBuf := make([]byte, nameSize)
		if _, err := io.ReadFull(br, nameBuf); err != nil {
			return nil, "", nil, fmt.Errorf("đọc tên file CPIO: %w", err)
		}
		name := strings.TrimRight(string(nameBuf), "\x00")

		// Header (110) + nameSize is padded to 4-byte boundary.
		namePad := (4 - ((110 + int(nameSize)) % 4)) % 4
		if namePad > 0 {
			if _, err := io.CopyN(io.Discard, br, int64(namePad)); err != nil {
				return nil, "", nil, err
			}
		}

		if name == "TRAILER!!!" {
			break
		}

		dataPad := (4 - (fileSize % 4)) % 4
		if imagelData == nil && isImagelEntryName(name) && fileSize >= 64 && fileSize <= maxTeraByteBinaryBytes {
			imagelData = make([]byte, fileSize)
			if _, err := io.ReadFull(br, imagelData); err != nil {
				return nil, "", nil, fmt.Errorf("đọc %s từ CPIO: %w", name, err)
			}
			imagelName = name
			if dataPad > 0 {
				if _, err := io.CopyN(io.Discard, br, int64(dataPad)); err != nil {
					return nil, "", nil, err
				}
			}
			continue
		}

		fileType := mode & 0o170000
		baseName := path.Base(strings.ReplaceAll(name, "\\", "/"))
		if isImagel32RuntimeLib(name) && (fileType == 0o100000 || fileType == 0o120000) && fileSize <= 16*1024*1024 {
			if _, dup := seenLibs[baseName]; !dup {
				seenLibs[baseName] = struct{}{}
				payload := make([]byte, fileSize)
				if _, err := io.ReadFull(br, payload); err != nil {
					return nil, "", nil, fmt.Errorf("đọc lib %s từ CPIO: %w", name, err)
				}
				if fileType == 0o120000 {
					linkTarget := path.Base(strings.TrimRight(string(payload), "\x00"))
					if linkTarget != "" && linkTarget != "." && linkTarget != "/" {
						_ = libsTar.WriteHeader(&tar.Header{
							Name:     baseName,
							Typeflag: tar.TypeSymlink,
							Linkname: linkTarget,
							Mode:     0o777,
						})
						libsCount++
					}
				} else {
					if err := libsTar.WriteHeader(&tar.Header{
						Name:     baseName,
						Typeflag: tar.TypeReg,
						Size:     int64(len(payload)),
						Mode:     0o755,
					}); err == nil {
						_, _ = libsTar.Write(payload)
						libsCount++
					}
				}
				if dataPad > 0 {
					if _, err := io.CopyN(io.Discard, br, int64(dataPad)); err != nil {
						return nil, "", nil, err
					}
				}
				continue
			}
		}

		if skip := int64(fileSize + dataPad); skip > 0 {
			if _, err := io.CopyN(io.Discard, br, skip); err != nil {
				return nil, "", nil, fmt.Errorf("bỏ qua %s trong CPIO: %w", name, err)
			}
		}
	}

	if imagelData == nil {
		return nil, "", nil, errors.New("không tìm thấy tbu/imagel trong INITRMFS.GZ")
	}
	var libsTarGz []byte
	if libsCount > 0 {
		if err := libsTar.Close(); err == nil {
			if err := libsGZ.Close(); err == nil {
				libsTarGz = libsBuf.Bytes()
			}
		}
	}
	return imagelData, imagelName, libsTarGz, nil
}

func isImagelEntryName(name string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(name, "\\", "/")))
	return base == "imagel64" || base == "imagel"
}

func readZipFileLimited(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("open zip entry %s: %w", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, maxTeraByteBinaryBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read zip entry %s: %w", f.Name, err)
	}
	if int64(len(data)) > maxTeraByteBinaryBytes {
		return nil, fmt.Errorf("zip entry %s exceeds size limit", f.Name)
	}
	return data, nil
}

func fetchByteRange(ctx context.Context, client *http.Client, downloadURL string, start, end int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, err
	}
	applyTeraByteRequestHeaders(req)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("unexpected status %d for range request", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, (end-start)+2))
}

func parseZipEOCD(tail []byte) (cdOffset uint32, cdSize uint32, ok bool) {
	for i := len(tail) - 22; i >= 0; i-- {
		if binary.LittleEndian.Uint32(tail[i:i+4]) == zipEOCDSignature {
			cdSize = binary.LittleEndian.Uint32(tail[i+12 : i+16])
			cdOffset = binary.LittleEndian.Uint32(tail[i+16 : i+20])
			if cdOffset != 0xFFFFFFFF && cdSize != 0xFFFFFFFF {
				return cdOffset, cdSize, true
			}
		}
	}
	return 0, 0, false
}

func parseZipCentralDir(cd []byte) []zipCDEntry {
	var out []zipCDEntry
	pos := 0
	for pos+46 <= len(cd) {
		if binary.LittleEndian.Uint32(cd[pos:pos+4]) != zipCentralDirSignature {
			break
		}
		method := binary.LittleEndian.Uint16(cd[pos+10 : pos+12])
		compSize := binary.LittleEndian.Uint32(cd[pos+20 : pos+24])
		uncompSize := binary.LittleEndian.Uint32(cd[pos+24 : pos+28])
		fnLen := int(binary.LittleEndian.Uint16(cd[pos+28 : pos+30]))
		exLen := int(binary.LittleEndian.Uint16(cd[pos+30 : pos+32]))
		cmLen := int(binary.LittleEndian.Uint16(cd[pos+32 : pos+34]))
		lhOff := binary.LittleEndian.Uint32(cd[pos+42 : pos+46])
		pos += 46
		if pos+fnLen+exLen+cmLen > len(cd) {
			break
		}
		name := string(cd[pos : pos+fnLen])
		pos += fnLen + exLen + cmLen
		out = append(out, zipCDEntry{
			Name:           name,
			Method:         method,
			CompressedSize: compSize,
			UncompressedSz: uncompSize,
			LocalHeaderOff: lhOff,
		})
	}
	return out
}

func decompressZipEntry(raw []byte, method uint16, maxOut int64) ([]byte, error) {
	switch method {
	case zip.Store:
		return raw, nil
	case zip.Deflate:
		fr := flate.NewReader(bytes.NewReader(raw))
		defer func() { _ = fr.Close() }()
		if maxOut <= 0 || maxOut > maxTeraByteBinaryBytes {
			maxOut = maxTeraByteBinaryBytes
		}
		return io.ReadAll(io.LimitReader(fr, maxOut+1))
	default:
		return nil, fmt.Errorf("unsupported zip compression method %d", method)
	}
}

func validateELFImagel(data []byte) error {
	if len(data) < 64 {
		return errors.New("file imagel giải nén quá nhỏ hoặc bị hỏng")
	}
	if !bytes.Equal(data[:4], []byte{0x7f, 'E', 'L', 'F'}) {
		return errors.New("file giải nén không phải binary Linux ELF hợp lệ")
	}
	return nil
}

// detectImagelArch returns "386" for ELF32 binaries and "amd64" for ELF64 binaries.
func detectImagelArch(data []byte) string {
	if len(data) >= 5 && data[4] == 1 {
		return "386"
	}
	return "amd64"
}

func writeExecutableAtomically(destPath string, data []byte) error {
	return writeFileAtomically(destPath, data, 0o755)
}

func writeFileAtomically(destPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("tạo thư mục %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".imagel-*.tmp")
	if err != nil {
		return fmt.Errorf("tạo file tạm: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("ghi file %s: %w", filepath.Base(destPath), err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("cấp quyền file %s: %w", filepath.Base(destPath), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("đóng file tạm %s: %w", filepath.Base(destPath), err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("lưu file vào %s: %w", destPath, err)
	}
	cleanup = false
	return nil
}
