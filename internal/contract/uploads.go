package contract

import "time"

const (
	RouteUploadPage     = "/upload"
	RouteUploads        = "/api/uploads"
	RouteUploadsArchive = "/api/uploads/archive"
	RouteUploadsPrefix  = "/api/uploads"

	// MaxClientUploadBytes caps a single file upload stream from a client or agent (2 GiB).
	MaxClientUploadBytes int64 = 2 << 30

	UploadSourceWeb      = "web"
	UploadSourceCLI      = "cli"
	UploadSourceWinAgent = "winagent"
)

// UploadedFile describes one file received by the LAN Deploy Server from a client or Windows agent.
type UploadedFile struct {
	ID            string    `json:"id"`
	Filename      string    `json:"filename"`
	StoredRelPath string    `json:"stored_rel_path,omitempty"`
	SizeBytes     int64     `json:"size_bytes"`
	SHA256        string    `json:"sha256,omitempty"`
	Sender        string    `json:"sender,omitempty"`
	Hostname      string    `json:"hostname,omitempty"`
	ClientIP      string    `json:"client_ip,omitempty"`
	ClientID      string    `json:"client_id,omitempty"`
	Source        string    `json:"source,omitempty"`
	Note          string    `json:"note,omitempty"`
	UploadedAt    time.Time `json:"uploaded_at"`
}

// UploadsListResponse is returned by GET /api/uploads.
type UploadsListResponse struct {
	Items      []UploadedFile `json:"items"`
	TotalBytes int64          `json:"total_bytes"`
	UploadURL  string         `json:"upload_url,omitempty"`
	UploadsDir string         `json:"uploads_dir,omitempty"`
}

// UploadCreateResponse is returned by POST /api/uploads and POST /api/win-agents/{id}/uploads.
type UploadCreateResponse struct {
	Items []UploadedFile `json:"items"`
	Count int            `json:"count"`
}
