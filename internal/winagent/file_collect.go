package winagent

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

type collectedEntry struct {
	FullPath string
	ZipPath  string
	Size     int64
	ModTime  time.Time
}

var windowsEnvVarPattern = regexp.MustCompile(`%([A-Za-z0-9_]+)%`)

func expandPathEnvVars(raw string) string {
	expanded := windowsEnvVarPattern.ReplaceAllStringFunc(raw, func(match string) string {
		key := match[1 : len(match)-1]
		if v, ok := os.LookupEnv(key); ok {
			return v
		}
		return match
	})
	return os.ExpandEnv(expanded)
}

func collectAndUploadFiles(
	ctx context.Context,
	baseClient *http.Client,
	serverURL, token, agentID, hostname string,
	payload *contract.WinAgentCollectPayload,
	logOut io.Writer,
) (int, int64, error) {
	if payload == nil || len(payload.Paths) == 0 {
		return 0, 0, errors.New("thiếu danh sách đường dẫn cần thu thập")
	}

	maxMB := payload.MaxSizeMB
	if maxMB <= 0 {
		maxMB = contract.DefaultWinAgentCollectMaxMB
	}
	if maxMB > contract.MaxWinAgentCollectMaxMB {
		maxMB = contract.MaxWinAgentCollectMaxMB
	}
	maxBytes := int64(maxMB) * 1024 * 1024

	maxFiles := payload.MaxFiles
	if maxFiles <= 0 {
		maxFiles = contract.DefaultWinAgentCollectMaxFiles
	}
	if maxFiles > contract.MaxWinAgentCollectMaxFiles {
		maxFiles = contract.MaxWinAgentCollectMaxFiles
	}

	entries, fromDir, totalBytes, err := gatherFilesToCollect(payload.Paths, maxFiles, maxBytes, logOut)
	if err != nil {
		return 0, 0, err
	}
	if len(entries) == 0 {
		return 0, 0, fmt.Errorf("không tìm thấy tệp nào khớp với đường dẫn: %s", strings.Join(payload.Paths, ", "))
	}

	if logOut != nil {
		_, _ = fmt.Fprintf(logOut, "[Collect] Tìm thấy %d tệp (tổng %d bytes)\n", len(entries), totalBytes)
	}

	uploadPath := ""
	uploadFilename := ""
	cleanupDir := ""
	if len(entries) == 1 && !fromDir {
		uploadPath = entries[0].FullPath
		uploadFilename = filepath.Base(entries[0].FullPath)
	} else {
		tmpDir, err := os.MkdirTemp("", "landeploy-collect-*")
		if err != nil {
			return 0, 0, fmt.Errorf("không thể tạo thư mục tạm đóng gói: %w", err)
		}
		cleanupDir = tmpDir
		defer func() { _ = os.RemoveAll(cleanupDir) }()

		tag := sanitizeZipTag(payload.Label)
		if tag == "" {
			tag = "collected"
		}
		hostTag := sanitizeZipTag(hostname)
		if hostTag == "" {
			hostTag = "client"
		}
		uploadFilename = fmt.Sprintf("%s_%s_%s.zip", hostTag, tag, time.Now().Format("20060102-150405"))
		uploadPath = filepath.Join(tmpDir, uploadFilename)
		if err := createCollectZip(uploadPath, entries); err != nil {
			return 0, 0, fmt.Errorf("không thể nén tệp thu thập: %w", err)
		}
	}

	noteParts := []string{}
	if l := strings.TrimSpace(payload.Label); l != "" {
		noteParts = append(noteParts, l)
	}
	noteParts = append(noteParts, fmt.Sprintf("%d file(s): %s", len(entries), strings.Join(payload.Paths, "; ")))
	note := strings.Join(noteParts, " — ")

	if err := streamFileToServer(ctx, baseClient, serverURL, token, agentID, hostname, uploadFilename, note, uploadPath); err != nil {
		return 0, 0, err
	}
	if logOut != nil {
		_, _ = fmt.Fprintf(logOut, "[Collect] Đã gửi thành công %s lên Server\n", uploadFilename)
	}
	return len(entries), totalBytes, nil
}

func gatherFilesToCollect(patterns []string, maxFiles int, maxBytes int64, logOut io.Writer) ([]collectedEntry, bool, int64, error) {
	seen := make(map[string]bool)
	var entries []collectedEntry
	var totalBytes int64
	fromDir := false

	addFile := func(fullPath, zipRel string, info os.FileInfo) error {
		clean := filepath.Clean(fullPath)
		if seen[clean] {
			return nil
		}
		if len(entries) >= maxFiles {
			return fmt.Errorf("vượt quá giới hạn %d tệp cho phép", maxFiles)
		}
		if totalBytes+info.Size() > maxBytes {
			return fmt.Errorf("tổng dung lượng vượt quá giới hạn %d MB", maxBytes/(1024*1024))
		}
		seen[clean] = true
		entries = append(entries, collectedEntry{
			FullPath: clean,
			ZipPath:  normalizeZipEntryPath(zipRel),
			Size:     info.Size(),
			ModTime:  info.ModTime(),
		})
		totalBytes += info.Size()
		return nil
	}

	for _, rawPattern := range patterns {
		pat := expandPathEnvVars(strings.TrimSpace(rawPattern))
		if pat == "" {
			continue
		}

		var matches []string
		if strings.ContainsAny(pat, "*?[") {
			m, err := filepath.Glob(pat)
			if err != nil {
				if logOut != nil {
					_, _ = fmt.Fprintf(logOut, "[Collect] Mẫu không hợp lệ %q: %v\n", rawPattern, err)
				}
				continue
			}
			matches = m
		} else {
			if _, err := os.Stat(pat); err == nil {
				matches = []string{pat}
			}
		}

		if len(matches) == 0 && logOut != nil {
			_, _ = fmt.Fprintf(logOut, "[Collect] Không khớp: %s\n", pat)
		}

		for _, match := range matches {
			info, err := os.Stat(match)
			if err != nil {
				continue
			}
			if !info.IsDir() {
				if !info.Mode().IsRegular() {
					continue
				}
				zipRel := stripVolumePrefix(match)
				if err := addFile(match, zipRel, info); err != nil {
					return nil, fromDir, totalBytes, err
				}
				continue
			}

			fromDir = true
			walkErr := filepath.Walk(match, func(p string, fi os.FileInfo, wErr error) error {
				if wErr != nil {
					return nil // skip unreadable files/dirs cleanly
				}
				if fi.IsDir() || !fi.Mode().IsRegular() {
					return nil
				}
				zipRel := stripVolumePrefix(p)
				return addFile(p, zipRel, fi)
			})
			if walkErr != nil {
				return nil, fromDir, totalBytes, walkErr
			}
		}
	}

	return entries, fromDir, totalBytes, nil
}

func createCollectZip(destZipPath string, entries []collectedEntry) error {
	f, err := os.Create(destZipPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	zw := zip.NewWriter(f)
	used := make(map[string]int, len(entries))
	for _, e := range entries {
		name := e.ZipPath
		if c := used[strings.ToLower(name)]; c > 0 {
			ext := filepath.Ext(name)
			base := strings.TrimSuffix(name, ext)
			name = fmt.Sprintf("%s_%d%s", base, c+1, ext)
		}
		used[strings.ToLower(name)]++

		src, err := os.Open(e.FullPath)
		if err != nil {
			continue
		}
		hdr := &zip.FileHeader{
			Name:     name,
			Method:   zip.Deflate,
			Modified: e.ModTime,
		}
		ew, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = src.Close()
			_ = zw.Close()
			return err
		}
		if _, err := io.Copy(ew, src); err != nil {
			_ = src.Close()
			_ = zw.Close()
			return err
		}
		_ = src.Close()
	}
	return zw.Close()
}

func streamFileToServer(
	ctx context.Context,
	baseClient *http.Client,
	serverURL, token, agentID, hostname, filename, note, filePath string,
) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("không thể mở tệp để gửi: %w", err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return err
	}

	q := url.Values{}
	q.Set("filename", filename)
	if hostname != "" {
		q.Set("hostname", hostname)
	}
	if note != "" {
		q.Set("note", note)
	}
	uploadURL := fmt.Sprintf("%s%s/%s/uploads?%s", strings.TrimRight(serverURL, "/"), contract.RouteWinAgentsPrefix, url.PathEscape(agentID), q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, f)
	if err != nil {
		return err
	}
	req.ContentLength = info.Size()
	req.Header.Set("Content-Type", "application/octet-stream")
	if token != "" {
		req.Header.Set(contract.HeaderAgentToken, token)
	}

	uploadClient := &http.Client{Timeout: 15 * time.Minute}
	if baseClient != nil && baseClient.Transport != nil {
		uploadClient.Transport = baseClient.Transport
	}

	resp, err := uploadClient.Do(req)
	if err != nil {
		return fmt.Errorf("gửi tệp lên Server thất bại: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errObj) == nil && strings.TrimSpace(errObj.Error) != "" {
			return fmt.Errorf("Server từ chối tệp (HTTP %d): %s", resp.StatusCode, errObj.Error)
		}
		return fmt.Errorf("Server từ chối tệp (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func stripVolumePrefix(p string) string {
	cleaned := filepath.ToSlash(filepath.Clean(p))
	if len(cleaned) >= 2 && cleaned[1] == ':' {
		cleaned = cleaned[2:]
	}
	cleaned = strings.TrimLeft(cleaned, "/")
	if cleaned == "" {
		return "file.bin"
	}
	return cleaned
}

func normalizeZipEntryPath(p string) string {
	s := strings.TrimLeft(filepath.ToSlash(filepath.Clean(p)), "/")
	parts := strings.Split(s, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			continue
		}
		out = append(out, part)
	}
	if len(out) == 0 {
		return "file.bin"
	}
	return strings.Join(out, "/")
}

func sanitizeZipTag(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteByte('_')
		}
	}
	res := strings.Trim(b.String(), "_-")
	if len(res) > 40 {
		res = res[:40]
	}
	return res
}
