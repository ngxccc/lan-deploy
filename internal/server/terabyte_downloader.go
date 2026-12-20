package server

import (
	"archive/zip"
	"bytes"
	"compress/flate"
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
	maxTeraByteBinaryBytes = 32 * 1024 * 1024  // 32 MiB cap for extracted imagel ELF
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

// TeraByteDownloadResult summarizes an automated TeraByte imagel download and extraction.
type TeraByteDownloadResult struct {
	OK          bool                    `json:"ok"`
	BinaryPath  string                  `json:"binary_path"`
	SizeBytes   int64                   `json:"size_bytes"`
	SourceEntry string                  `json:"source_entry"`
	UsedRange   bool                    `json:"used_range"`
	Plugins     []contract.PluginStatus `json:"plugins,omitempty"`
}

type zipCDEntry struct {
	Name            string
	Method          uint16
	CompressedSize  uint32
	UncompressedSz  uint32
	LocalHeaderOff  uint32
}

// DownloadTeraByteImagel downloads TeraByte Image for Linux (ifl_en_trial_x64.zip),
// extracts the 64-bit Linux ELF binary (x64/imagel64 inside x64-bin.zip or a direct
// imagel/imagel64 entry), verifies the ELF header, and atomically writes it to destPath.
// When the origin supports HTTP Range requests (as terabyteunlimited.com does), it fetches
// only the ~1.2 MB x64-bin.zip entry instead of downloading the full ~97 MB archive.
func DownloadTeraByteImagel(ctx context.Context, client *http.Client, downloadURL, destPath string) (TeraByteDownloadResult, error) {
	if strings.TrimSpace(downloadURL) == "" {
		downloadURL = contract.TeraByteDownloadURL
	}
	if strings.TrimSpace(destPath) == "" {
		return TeraByteDownloadResult{}, errors.New("destination path is required")
	}
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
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
		// Fallback: stream the entire archive to a temporary file and extract.
		data, entry, err := fullDownloadExtractImagel(ctx, client, downloadURL)
		if err != nil {
			return TeraByteDownloadResult{}, err
		}
		binData = data
		sourceEntry = entry
	}

	if err := validateELFImagel(binData); err != nil {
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
		UsedRange:   usedRange,
	}, nil
}

// ImportTeraByteImagel imports a user-supplied TeraByte archive (.zip) or raw Linux ELF binary
// (imagel / imagel64), validates the ELF header, and atomically writes it to destPath.
func ImportTeraByteImagel(r io.Reader, filename, destPath string) (TeraByteDownloadResult, error) {
	if r == nil {
		return TeraByteDownloadResult{}, errors.New("file rỗng")
	}
	if strings.TrimSpace(destPath) == "" {
		return TeraByteDownloadResult{}, errors.New("destination path is required")
	}

	tmpFile, err := os.CreateTemp("", "lan-deploy-terabyte-import-*")
	if err != nil {
		return TeraByteDownloadResult{}, fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	written, err := io.Copy(tmpFile, io.LimitReader(r, maxTeraByteZipBytes+1))
	if err != nil {
		return TeraByteDownloadResult{}, fmt.Errorf("đọc file tải lên: %w", err)
	}
	if written == 0 {
		return TeraByteDownloadResult{}, errors.New("file tải lên rỗng")
	}
	if written > maxTeraByteZipBytes {
		return TeraByteDownloadResult{}, fmt.Errorf("file vượt quá giới hạn %d MB", maxTeraByteZipBytes/(1024*1024))
	}

	var magic [4]byte
	if _, err := tmpFile.ReadAt(magic[:], 0); err != nil && !errors.Is(err, io.EOF) {
		return TeraByteDownloadResult{}, fmt.Errorf("đọc header file: %w", err)
	}

	var (
		binData     []byte
		sourceEntry string
	)
	if bytes.Equal(magic[:], []byte{'P', 'K', 0x03, 0x04}) || strings.HasSuffix(strings.ToLower(strings.TrimSpace(filename)), ".zip") {
		data, entry, err := extractImagelFromZipReader(tmpFile, written)
		if err != nil {
			return TeraByteDownloadResult{}, fmt.Errorf("không tìm thấy binary imagel trong file zip: %w", err)
		}
		binData = data
		sourceEntry = entry
	} else if bytes.Equal(magic[:], []byte{0x7f, 'E', 'L', 'F'}) {
		if written > maxTeraByteBinaryBytes {
			return TeraByteDownloadResult{}, fmt.Errorf("file imagel vượt quá giới hạn %d MB", maxTeraByteBinaryBytes/(1024*1024))
		}
		if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
			return TeraByteDownloadResult{}, err
		}
		binData, err = io.ReadAll(io.LimitReader(tmpFile, maxTeraByteBinaryBytes+1))
		if err != nil {
			return TeraByteDownloadResult{}, err
		}
		sourceEntry = filepath.Base(strings.TrimSpace(filename))
		if sourceEntry == "" || sourceEntry == "." || sourceEntry == "/" {
			sourceEntry = "imagel"
		}
	} else {
		return TeraByteDownloadResult{}, errors.New("chỉ hỗ trợ file .zip của TeraByte hoặc binary Linux ELF (imagel)")
	}

	if err := validateELFImagel(binData); err != nil {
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
	}, nil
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

func fullDownloadExtractImagel(ctx context.Context, client *http.Client, downloadURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("create download request: %w", err)
	}
	applyTeraByteRequestHeaders(req)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("download TeraByte archive: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("download TeraByte archive: HTTP %d", resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp("", "lan-deploy-terabyte-*.zip")
	if err != nil {
		return nil, "", fmt.Errorf("create temp zip file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	written, err := io.Copy(tmpFile, io.LimitReader(resp.Body, maxTeraByteZipBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("save TeraByte archive: %w", err)
	}
	if written > maxTeraByteZipBytes {
		return nil, "", fmt.Errorf("TeraByte archive exceeds %d MiB limit", maxTeraByteZipBytes/(1024*1024))
	}

	return extractImagelFromZipReader(tmpFile, written)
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
			data, err := readZipFileLimited(f, maxTeraByteBinaryBytes)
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
			innerZip, err := readZipFileLimited(f, maxTeraByteBinaryBytes)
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

	return nil, "", errors.New("không tìm thấy binary imagel / imagel64 trong gói zip TeraByte")
}

func isImagelEntryName(name string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(name, "\\", "/")))
	return base == "imagel64" || base == "imagel"
}

func readZipFileLimited(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("open zip entry %s: %w", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read zip entry %s: %w", f.Name, err)
	}
	if int64(len(data)) > limit {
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

func writeExecutableAtomically(destPath string, data []byte) error {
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
		return fmt.Errorf("ghi file imagel: %w", err)
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("cấp quyền thực thi imagel: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("đóng file tạm imagel: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("lưu file imagel vào %s: %w", destPath, err)
	}
	cleanup = false
	return nil
}
