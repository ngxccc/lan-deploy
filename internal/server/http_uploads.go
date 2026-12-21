package server

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

func (h *HTTPHandler) handleUploadPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.WriteString(w, RenderClientUploadPage(h.serverBaseURL(r)))
}

func (h *HTTPHandler) handleUploads(w http.ResponseWriter, r *http.Request) {
	if h.uploads == nil {
		writeJSONError(w, http.StatusInternalServerError, "chưa khởi tạo kho lưu trữ tệp tải lên")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if !h.requireAdmin(w, r) {
			return
		}
		items, total := h.uploads.List()
		writeJSON(w, http.StatusOK, contract.UploadsListResponse{
			Items:      items,
			TotalBytes: total,
			UploadURL:  h.serverBaseURL(r) + contract.RouteUploadPage,
			UploadsDir: h.uploads.Dir(),
		})

	case http.MethodPost:
		defaultSource := contract.UploadSourceCLI
		if strings.Contains(strings.ToLower(r.Header.Get("User-Agent")), "mozilla") {
			defaultSource = contract.UploadSourceWeb
		}
		h.saveIncomingUpload(w, r, UploadSaveMeta{
			Source: defaultSource,
		})

	case http.MethodDelete:
		if !h.requireAdmin(w, r) {
			return
		}
		removed, err := h.uploads.ClearAll()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": removed})

	default:
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodPost+", "+http.MethodDelete)
	}
}

func (h *HTTPHandler) handleUploadsArchive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if h.uploads == nil {
		writeJSONError(w, http.StatusInternalServerError, "chưa khởi tạo kho lưu trữ tệp tải lên")
		return
	}
	filter := strings.TrimSpace(r.URL.Query().Get("q"))
	filename := fmt.Sprintf("lan-deploy-uploads-%s.zip", time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = h.uploads.WriteZipArchive(w, filter)
}

func (h *HTTPHandler) handleUploadSubroute(w http.ResponseWriter, r *http.Request) {
	if h.uploads == nil {
		writeJSONError(w, http.StatusInternalServerError, "chưa khởi tạo kho lưu trữ tệp tải lên")
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, contract.RouteUploadsPrefix+"/"), "/")
	if id == "" || strings.Contains(id, "/") {
		writeJSONError(w, http.StatusNotFound, "đường dẫn tệp tải lên không hợp lệ")
		return
	}

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		item, fullPath, ok := h.uploads.Get(id)
		if !ok {
			writeJSONError(w, http.StatusNotFound, errUploadNotFound.Error())
			return
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, sanitizeUploadFilename(item.Filename)))
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFile(w, r, fullPath)

	case http.MethodDelete:
		if err := h.uploads.Delete(id); err != nil {
			if errors.Is(err, errUploadNotFound) {
				writeJSONError(w, http.StatusNotFound, err.Error())
				return
			}
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})

	default:
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodDelete)
	}
}

// saveIncomingUpload handles both streaming multipart/form-data (1 or many files) and raw body uploads.
func (h *HTTPHandler) saveIncomingUpload(w http.ResponseWriter, r *http.Request, base UploadSaveMeta) {
	if base.ClientIP == "" {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			base.ClientIP = host
		} else {
			base.ClientIP = r.RemoteAddr
		}
	}
	if v := strings.TrimSpace(r.URL.Query().Get("sender")); v != "" {
		base.Sender = v
	}
	if v := strings.TrimSpace(r.URL.Query().Get("hostname")); v != "" {
		base.Hostname = v
	}
	if v := strings.TrimSpace(r.URL.Query().Get("note")); v != "" {
		base.Note = v
	}
	if v := strings.TrimSpace(r.URL.Query().Get("source")); v != "" && base.Source != contract.UploadSourceWinAgent {
		base.Source = v
	}

	mediaType, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			writeJSONError(w, http.StatusBadRequest, "thiếu boundary multipart")
			return
		}
		mr := multipart.NewReader(r.Body, boundary)
		var saved []contract.UploadedFile
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("lỗi đọc dữ liệu multipart: %v", err))
				return
			}
			fieldName := strings.ToLower(strings.TrimSpace(part.FormName()))
			fileName := strings.TrimSpace(part.FileName())
			if fileName == "" {
				valBytes, _ := io.ReadAll(io.LimitReader(part, 4096))
				_ = part.Close()
				val := strings.TrimSpace(string(valBytes))
				switch fieldName {
				case "sender":
					if val != "" {
						base.Sender = val
					}
				case "hostname":
					if val != "" {
						base.Hostname = val
					}
				case "note":
					if val != "" {
						base.Note = val
					}
				case "source":
					if val != "" && base.Source != contract.UploadSourceWinAgent {
						base.Source = val
					}
				}
				continue
			}

			meta := base
			meta.Filename = fileName
			item, saveErr := h.uploads.Save(meta, part)
			_ = part.Close()
			if saveErr != nil {
				status := http.StatusInternalServerError
				if errors.Is(saveErr, errUploadTooLarge) {
					status = http.StatusRequestEntityTooLarge
				}
				writeJSONError(w, status, saveErr.Error())
				return
			}
			saved = append(saved, item)
		}
		if len(saved) == 0 {
			writeJSONError(w, http.StatusBadRequest, "không có tệp nào trong yêu cầu tải lên")
			return
		}
		writeJSON(w, http.StatusCreated, contract.UploadCreateResponse{
			Items: saved,
			Count: len(saved),
		})
		return
	}

	// Raw binary stream upload (e.g., curl --data-binary @file "http://server/api/uploads?filename=test.zip")
	filename := strings.TrimSpace(r.URL.Query().Get("filename"))
	if filename == "" {
		filename = strings.TrimSpace(r.Header.Get("X-Filename"))
	}
	if filename == "" {
		filename = "upload.bin"
	}
	base.Filename = filename
	item, err := h.uploads.Save(base, r.Body)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errUploadTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		writeJSONError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, contract.UploadCreateResponse{
		Items: []contract.UploadedFile{item},
		Count: 1,
	})
}
