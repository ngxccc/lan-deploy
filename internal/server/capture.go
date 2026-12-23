package server

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/imager"
)

var copyBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 1<<20) // 1 MiB
		return &b
	},
}

func copyWithPool(dst io.Writer, src io.Reader) (int64, error) {
	bp, ok := copyBufPool.Get().(*[]byte)
	if !ok || bp == nil {
		b := make([]byte, 1<<20)
		bp = &b
	}
	defer copyBufPool.Put(bp)
	return io.CopyBuffer(dst, src, *bp)
}

// ValidateCaptureOutputName delegates to contract.ValidateCaptureOutputName.
func ValidateCaptureOutputName(raw string) (string, error) {
	return contract.ValidateCaptureOutputName(raw)
}

// ValidateCaptureEngineOutput delegates to contract.ValidateCaptureEngineOutput.
func ValidateCaptureEngineOutput(engine contract.EngineType, rawName string, terabyteAvailable bool) (contract.EngineType, string, error) {
	return contract.ValidateCaptureEngineOutput(engine, rawName, terabyteAvailable)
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
	_, copyErr := copyWithPool(out, in)
	syncErr := out.Sync()
	closeOutErr := out.Close()
	_ = in.Close()
	if copyErr != nil {
		_ = os.Remove(tmpDst)
		return "", fmt.Errorf("sao chép file capture sang images/ thất bại: %w", copyErr)
	}
	if syncErr != nil {
		_ = os.Remove(tmpDst)
		return "", fmt.Errorf("đồng bộ file đích %s thất bại: %w", tmpDst, syncErr)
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
	normComp := "fast"
	pluginURL := ""
	switch engine {
	case contract.EngineWimlib:
		rawComp := strings.TrimSpace(req.Compression)
		if rawComp == "" {
			rawComp = "xpress"
		}
		var cErr error
		normComp, _, cErr = imager.NormalizeCompression(rawComp)
		if cErr != nil {
			return contract.ClientStatus{}, cErr
		}
	case contract.EnginePartclone:
		rawComp := strings.TrimSpace(req.Compression)
		if rawComp == "" {
			rawComp = "fast"
		}
		normComp = contract.NormalizeCaptureCompression(rawComp)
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

	if engine == contract.EngineTeraByte && q.scanner != nil {
		pluginURL = q.scanner.ResolveTeraBytePluginRoute(c.Registration.CPUHasAVX)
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
