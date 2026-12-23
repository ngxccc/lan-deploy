package agent

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/mcast"
)

// HTTPStatusError captures a non-2xx HTTP status response so callers can distinguish
// missing optional assets (HTTP 404) from server or network errors.
type HTTPStatusError struct {
	URL        string
	StatusCode int
	Body       string
}

func (e *HTTPStatusError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("GET %s returned HTTP %d: %s", e.URL, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("GET %s returned HTTP %d", e.URL, e.StatusCode)
}

// ArtifactTransport isolates network artifact retrieval (file downloads, image streaming,
// and small metadata fetches such as BCD templates) from AgentRunner.
type ArtifactTransport interface {
	DownloadFile(ctx context.Context, rawURL, destPath string, mode os.FileMode, onProgress func(written, total int64, mbps float64)) error
	OpenStream(ctx context.Context, rawURL string) (body io.ReadCloser, contentLength int64, err error)
	OpenMulticastStream(ctx context.Context, clientID string, task *contract.MulticastTask) (io.ReadCloser, error)
	ReceiveMulticastFile(ctx context.Context, clientID string, task *contract.MulticastTask, destPath string, onProgress func(written, total int64, mbps float64)) error
	ReceiveMulticastProbe(ctx context.Context, clientID string, task *contract.MulticastTask) (mcast.ReceiverStats, error)
	FetchBytes(ctx context.Context, rawURL string) ([]byte, error)
}

// HTTPArtifactTransport performs real HTTP downloads, streams, and byte fetches against the server.
type HTTPArtifactTransport struct {
	HTTPClient *http.Client
}

func (t *HTTPArtifactTransport) DownloadFile(
	ctx context.Context,
	rawURL, destPath string,
	mode os.FileMode,
	onProgress func(written, total int64, mbps float64),
) error {
	if err := downloadHTTPFile(ctx, t.HTTPClient, rawURL, destPath, onProgress); err != nil {
		_ = os.Remove(destPath)
		return err
	}
	if mode != 0 {
		if err := os.Chmod(destPath, mode); err != nil {
			_ = os.Remove(destPath)
			return err
		}
	}
	return nil
}

func (t *HTTPArtifactTransport) OpenStream(ctx context.Context, rawURL string) (io.ReadCloser, int64, error) {
	return openHTTPStream(ctx, t.HTTPClient, rawURL)
}

func (t *HTTPArtifactTransport) OpenMulticastStream(ctx context.Context, clientID string, task *contract.MulticastTask) (io.ReadCloser, error) {
	if task == nil {
		return nil, fmt.Errorf("multicast task is required")
	}
	return mcast.OpenStream(ctx, mcast.ReceiverConfig{
		SessionID: task.SessionID,
		ClientID:  clientID,
		ServerIP:  task.ServerIP,
		GroupAddr: task.GroupAddr,
		PortBase:  task.PortBase,
	})
}

func (t *HTTPArtifactTransport) ReceiveMulticastFile(
	ctx context.Context,
	clientID string,
	task *contract.MulticastTask,
	destPath string,
	onProgress func(written, total int64, mbps float64),
) error {
	if task == nil {
		return fmt.Errorf("multicast task is required")
	}
	return mcast.ReceiveFile(ctx, mcast.ReceiverConfig{
		SessionID:  task.SessionID,
		ClientID:   clientID,
		ServerIP:   task.ServerIP,
		GroupAddr:  task.GroupAddr,
		PortBase:   task.PortBase,
		OnProgress: onProgress,
	}, destPath)
}

func (t *HTTPArtifactTransport) ReceiveMulticastProbe(ctx context.Context, clientID string, task *contract.MulticastTask) (mcast.ReceiverStats, error) {
	if task == nil {
		return mcast.ReceiverStats{}, fmt.Errorf("multicast probe task is required")
	}
	var stats mcast.ReceiverStats
	err := mcast.ReceiveToWriter(ctx, mcast.ReceiverConfig{
		SessionID:      task.SessionID,
		ClientID:       clientID,
		ServerIP:       task.ServerIP,
		GroupAddr:      task.GroupAddr,
		PortBase:       task.PortBase,
		StartTimeout:   8 * time.Second,
		ReceiveTimeout: 6 * time.Second,
		OnStats: func(st mcast.ReceiverStats) {
			stats = st
		},
	}, io.Discard)
	return stats, err
}

func (t *HTTPArtifactTransport) FetchBytes(ctx context.Context, rawURL string) ([]byte, error) {
	return fetchHTTPBytes(ctx, t.HTTPClient, rawURL)
}

// DryRunTransport simulates bulk image/plugin downloads and streams while still performing
// real HTTP metadata fetches (such as BCD templates) to verify server responses.
type DryRunTransport struct {
	HTTPClient *http.Client
	Logf       func(string, ...interface{})
}

func (d *DryRunTransport) log(format string, args ...interface{}) {
	if d.Logf != nil {
		d.Logf(format, args...)
	}
}

func (d *DryRunTransport) DownloadFile(
	_ context.Context,
	rawURL, destPath string,
	_ os.FileMode,
	onProgress func(written, total int64, mbps float64),
) error {
	d.log("[DRY-RUN] download %s -> %s", rawURL, destPath)
	if onProgress != nil {
		onProgress(100, 100, 110.0)
	}
	return nil
}

func (d *DryRunTransport) OpenStream(_ context.Context, rawURL string) (io.ReadCloser, int64, error) {
	d.log("[DRY-RUN] open HTTP image stream %s", rawURL)
	payload := "DRYRUN-IMAGE-STREAM"
	return io.NopCloser(strings.NewReader(payload)), int64(len(payload)), nil
}

func (d *DryRunTransport) OpenMulticastStream(_ context.Context, _ string, task *contract.MulticastTask) (io.ReadCloser, error) {
	if task == nil {
		return nil, fmt.Errorf("multicast task is required")
	}
	d.log("[DRY-RUN] open native Multicast stream wave=%s (%s:%d)", task.SessionID, task.GroupAddr, task.PortBase)
	return io.NopCloser(strings.NewReader("DRYRUN-MULTICAST-STREAM")), nil
}

func (d *DryRunTransport) ReceiveMulticastFile(
	_ context.Context,
	_ string,
	task *contract.MulticastTask,
	destPath string,
	onProgress func(written, total int64, mbps float64),
) error {
	if task == nil {
		return fmt.Errorf("multicast task is required")
	}
	d.log("[DRY-RUN] receive native Multicast wave=%s (%s:%d) -> %s", task.SessionID, task.GroupAddr, task.PortBase, destPath)
	if onProgress != nil {
		onProgress(100, 100, 110.0)
	}
	return nil
}

func (d *DryRunTransport) ReceiveMulticastProbe(_ context.Context, _ string, task *contract.MulticastTask) (mcast.ReceiverStats, error) {
	if task == nil {
		return mcast.ReceiverStats{}, fmt.Errorf("multicast probe task is required")
	}
	d.log("[DRY-RUN] receive native Multicast probe session=%s (%s:%d)", task.SessionID, task.GroupAddr, task.PortBase)
	return mcast.ReceiverStats{
		BytesReceived:       1536 * 1024,
		DataPacketsReceived: 1124,
		NackChunks:          0,
		Duration:            20 * time.Millisecond,
		ThroughputMbps:      614.4,
		RTTMs:               0.5,
	}, nil
}

func (d *DryRunTransport) FetchBytes(ctx context.Context, rawURL string) ([]byte, error) {
	return fetchHTTPBytes(ctx, d.HTTPClient, rawURL)
}

func fetchHTTPBytes(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxControlResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 256 {
			snippet = snippet[:256]
		}
		return nil, &HTTPStatusError{URL: rawURL, StatusCode: resp.StatusCode, Body: snippet}
	}
	if readErr != nil {
		return nil, readErr
	}
	return body, nil
}

func openHTTPStream(ctx context.Context, baseClient *http.Client, rawURL string) (io.ReadCloser, int64, error) {
	dlClient := &http.Client{Timeout: 0} // large images may take many minutes
	if baseClient != nil {
		cloned := *baseClient
		cloned.Timeout = 0
		dlClient = &cloned
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := dlClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		_ = resp.Body.Close()
		return nil, 0, &HTTPStatusError{URL: rawURL, StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	return resp.Body, resp.ContentLength, nil
}

var downloadBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 256*1024)
		return &b
	},
}

func downloadHTTPFile(
	ctx context.Context,
	baseClient *http.Client,
	rawURL, destPath string,
	onProgress func(written, total int64, mbps float64),
) error {
	body, contentLength, err := openHTTPStream(ctx, baseClient, rawURL)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()

	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	out, err := os.Create(destPath)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = out.Close()
		}
	}()

	bw := bufio.NewWriterSize(out, 1<<20)
	bp, ok := downloadBufPool.Get().(*[]byte)
	if !ok || bp == nil {
		b := make([]byte, 256*1024)
		bp = &b
	}
	buf := *bp
	defer downloadBufPool.Put(bp)

	var written int64
	start := time.Now()
	var lastProgress time.Time
	emitProgress := func() {
		if onProgress == nil {
			return
		}
		elapsed := time.Since(start).Seconds()
		var mbps float64
		if elapsed > 0 {
			mbps = (float64(written) / (1024 * 1024)) / elapsed
		}
		onProgress(written, contentLength, mbps)
	}

	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			if _, wErr := bw.Write(buf[:n]); wErr != nil {
				return wErr
			}
			written += int64(n)
			if onProgress != nil && time.Since(lastProgress) >= 250*time.Millisecond {
				lastProgress = time.Now()
				emitProgress()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	emitProgress()
	if err := out.Sync(); err != nil {
		return err
	}
	closed = true
	return out.Close()
}
