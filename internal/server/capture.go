package server

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/imager"
)

func captureOutputExt(name string) string {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".img.zst") {
		return ".img.zst"
	}
	return strings.ToLower(filepath.Ext(name))
}

// ValidateCaptureOutputName normalizes and validates a requested WIM/ESD/TBI/IMG.ZST/PARTCLONE output filename.
// Rejects path traversal, path separators, or empty names; defaults missing extension to .wim.
func ValidateCaptureOutputName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("tên file đầu ra không được để trống")
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) || strings.Contains(name, "..") {
		return "", fmt.Errorf("tên file capture không hợp lệ (không được chứa ký tự đường dẫn hoặc đặc biệt): %q", raw)
	}
	ext := captureOutputExt(name)
	if ext == "" {
		name += ".wim"
		ext = ".wim"
	}
	if ext != ".wim" && ext != ".esd" && ext != ".tbi" && ext != ".img.zst" && ext != ".partclone" {
		return "", fmt.Errorf("định dạng file capture không hỗ trợ %q (chỉ hỗ trợ .wim, .esd, .tbi, .img.zst hoặc .partclone)", ext)
	}
	return name, nil
}

// ValidateCaptureEngineOutput resolves the capture engine and validates filename extension
// against engine capabilities and TeraByte imagel plugin availability.
func ValidateCaptureEngineOutput(engine contract.EngineType, rawName string, terabyteAvailable bool) (contract.EngineType, string, error) {
	name := strings.TrimSpace(rawName)
	if name == "" {
		return "", "", errors.New("tên file đầu ra không được để trống")
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) || strings.Contains(name, "..") {
		return "", "", fmt.Errorf("tên file capture không hợp lệ (không được chứa ký tự đường dẫn hoặc đặc biệt): %q", rawName)
	}
	ext := captureOutputExt(name)
	eng := contract.EngineType(strings.ToLower(strings.TrimSpace(string(engine))))
	if eng == "" {
		switch ext {
		case ".tbi":
			eng = contract.EngineTeraByte
		case ".img.zst", ".partclone":
			eng = contract.EnginePartclone
		default:
			eng = contract.EngineWimlib
		}
	}
	switch eng {
	case contract.EngineTeraByte:
		if !terabyteAvailable {
			return "", "", errors.New("chưa có plugin TeraByte imagel (plugins/terabyte/imagel), không thể capture định dạng .tbi")
		}
		if ext == "" {
			name += ".tbi"
			ext = ".tbi"
		}
		if ext != ".tbi" {
			return "", "", fmt.Errorf("engine TeraByte chỉ hỗ trợ file .tbi (nhận được %q)", ext)
		}
		return contract.EngineTeraByte, name, nil
	case contract.EnginePartclone:
		if ext == "" {
			name += ".img.zst"
			ext = ".img.zst"
		}
		if ext != ".img.zst" && ext != ".partclone" {
			return "", "", fmt.Errorf("engine partclone chỉ hỗ trợ file .img.zst hoặc .partclone (nhận được %q)", ext)
		}
		return contract.EnginePartclone, name, nil
	case contract.EngineWimlib:
		if ext == "" {
			name += ".wim"
			ext = ".wim"
		}
		if ext != ".wim" && ext != ".esd" {
			return "", "", fmt.Errorf("engine wimlib chỉ hỗ trợ file .wim hoặc .esd (nhận được %q)", ext)
		}
		return contract.EngineWimlib, name, nil
	default:
		return "", "", fmt.Errorf("engine capture không được hỗ trợ: %q", engine)
	}
}

// PromoteCapturedWIM validates a captured WIM/ESD inside capturesDir and moves it into imagesDir
// without overwriting any existing production image.
func PromoteCapturedWIM(capturesDir, imagesDir, outputName string) (string, error) {
	cleanName, err := ValidateCaptureOutputName(outputName)
	if err != nil {
		return "", err
	}
	src := filepath.Join(capturesDir, cleanName)
	dst := filepath.Join(imagesDir, cleanName)

	info, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("không tìm thấy file đã capture %s: %w", cleanName, err)
	}
	if info.IsDir() || info.Size() == 0 {
		return "", fmt.Errorf("file capture %s rỗng hoặc không hợp lệ", cleanName)
	}
	if _, err := os.Stat(dst); err == nil {
		return "", fmt.Errorf("image %s đã tồn tại trong thư mục images/, giữ nguyên file gốc tại captures/", cleanName)
	}
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		return "", fmt.Errorf("không thể tạo thư mục images/: %w", err)
	}
	if err := os.Rename(src, dst); err == nil {
		return dst, nil
	}

	// Cross-device fallback: copy to temp file in imagesDir then atomic rename + remove source.
	tmpDst := dst + ".promoting"
	in, err := os.Open(src)
	if err != nil {
		return "", fmt.Errorf("mở file capture %s thất bại: %w", src, err)
	}
	out, err := os.OpenFile(tmpDst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		_ = in.Close()
		return "", fmt.Errorf("tạo file đích %s thất bại: %w", tmpDst, err)
	}
	_, copyErr := io.Copy(out, in)
	closeOutErr := out.Close()
	_ = in.Close()
	if copyErr != nil {
		_ = os.Remove(tmpDst)
		return "", fmt.Errorf("sao chép file capture sang images/ thất bại: %w", copyErr)
	}
	if closeOutErr != nil {
		_ = os.Remove(tmpDst)
		return "", fmt.Errorf("ghi file đích %s thất bại: %w", tmpDst, closeOutErr)
	}
	if err := os.Rename(tmpDst, dst); err != nil {
		_ = os.Remove(tmpDst)
		return "", fmt.Errorf("đổi tên file capture vào images/ thất bại: %w", err)
	}
	_ = os.Remove(src)
	return dst, nil
}

// StartCapture dispatches a protected WIM CaptureTask to a client booted with lan_mode=capture.
func (q *QueueManager) StartCapture(
	clientID string,
	req contract.StartCaptureRequest,
	captureSMBURL, captureSMBUser, captureSMBPass string,
) (contract.ClientStatus, error) {
	terabyteAvailable := false
	if q.scanner != nil {
		for _, p := range q.scanner.ScanPlugins() {
			if p.Engine == contract.EngineTeraByte && p.Available {
				terabyteAvailable = true
				break
			}
		}
	}
	engine, cleanName, err := ValidateCaptureEngineOutput(req.Engine, req.OutputName, terabyteAvailable)
	if err != nil {
		return contract.ClientStatus{}, err
	}
	normComp := "std"
	pluginURL := ""
	switch engine {
	case contract.EngineWimlib:
		var cErr error
		normComp, _, cErr = imager.NormalizeCompression(req.Compression)
		if cErr != nil {
			return contract.ClientStatus{}, cErr
		}
	case contract.EnginePartclone:
		switch strings.ToLower(strings.TrimSpace(req.Compression)) {
		case "xpress", "fast":
			normComp = "fast"
		case "lzms", "max":
			normComp = "max"
		case "none":
			normComp = "none"
		default:
			normComp = "std"
		}
	case contract.EngineTeraByte:
		pluginURL = contract.TeraBytePluginRoute
	}
	if strings.TrimSpace(captureSMBURL) == "" {
		return contract.ClientStatus{}, errors.New("chưa có SMB share captures/ có quyền ghi (hãy bấm Tạo share captures/ hoặc cấu hình SMB trước)")
	}
	postAction := req.PostAction
	if postAction == "" {
		postAction = contract.PostActionShutdown
	}

	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return contract.ClientStatus{}, fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	if c.Registration.Mode != contract.AgentModeCapture {
		q.mu.Unlock()
		return contract.ClientStatus{}, fmt.Errorf("máy trạm %s không boot ở chế độ Capture (lan_mode=capture); hãy chọn dòng 'Capture Windows Image' trong menu PXE", c.ID)
	}
	if c.State != contract.StatePendingApproval && c.State != contract.StateFailed && c.State != contract.StateRejected {
		q.mu.Unlock()
		return contract.ClientStatus{}, fmt.Errorf("máy trạm %s đang ở trạng thái %s, không thể bắt đầu capture mới", c.ID, c.State)
	}
	if q.scanner != nil {
		if _, exists := q.scanner.FindImage(cleanName); exists {
			q.mu.Unlock()
			return contract.ClientStatus{}, fmt.Errorf("file image %s đã tồn tại trong thư mục images/, vui lòng chọn tên khác", cleanName)
		}
	}

	q.taskSeq++
	taskID := fmt.Sprintf("capture-%d-%s", q.taskSeq, c.ID)
	imgMetaName := strings.TrimSpace(req.ImageName)
	if imgMetaName == "" {
		imgMetaName = strings.TrimSuffix(cleanName, filepath.Ext(cleanName))
	}

	now := time.Now()
	q.captureTasks[c.ID] = &contract.CaptureTask{
		TaskID:          taskID,
		Engine:          engine,
		PluginURL:       pluginURL,
		SourcePartition: strings.TrimSpace(req.SourcePartition),
		OutputName:      cleanName,
		ImageName:       imgMetaName,
		Compression:     normComp,
		CaptureSMBURL:   contract.NormalizeSMBShareURL(captureSMBURL),
		CaptureSMBUser:  strings.TrimSpace(captureSMBUser),
		CaptureSMBPass:  captureSMBPass,
		PostAction:      postAction,
	}

	c.State = contract.StateDeploying
	c.CaptureOutputName = cleanName
	c.ProgressPercent = 0
	c.SpeedMBps = 0
	c.ErrorMessage = ""
	c.CurrentStep = fmt.Sprintf("Đang chờ máy trạm capture %s (%s)", cleanName, strings.ToUpper(normComp))
	c.StartedAt = &now
	c.FinishedAt = nil

	out := cloneClientStatus(c)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return out, nil
}
