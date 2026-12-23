package server

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestConsoleLogHubRingBufferAndClassification(t *testing.T) {
	hub := NewConsoleLogHub(3)
	ch, unsub := hub.Subscribe()
	defer unsub()

	_, _ = hub.Write([]byte("2026/12/18 10:11:12 [Firewall] Đã mở các cổng PXE/TFTP/HTTP (8080).\n"))
	_, _ = hub.Write([]byte("2026/12/18 10:11:13 [Cảnh báo] Thiếu plugin imagel"))
	_, _ = hub.Write([]byte(" trên máy chủ.\n"))
	_, _ = hub.Write([]byte("2026/12/18 10:11:14 [PXE] Lỗi mở socket UDP 67\n"))
	_, _ = hub.Write([]byte("2026/12/18 10:11:15 [PXE] Client booted\n"))

	entries := hub.Entries()
	if len(entries) != 3 {
		t.Fatalf("expected 3 bounded entries, got %d: %+v", len(entries), entries)
	}
	if entries[0].Timestamp != "10:11:13" || entries[0].Level != "warn" || !strings.Contains(entries[0].Message, "Thiếu plugin imagel trên máy chủ.") {
		t.Fatalf("unexpected entry[0]: %+v", entries[0])
	}
	if entries[1].Timestamp != "10:11:14" || entries[1].Level != "err" {
		t.Fatalf("unexpected entry[1]: %+v", entries[1])
	}
	if entries[2].Timestamp != "10:11:15" || entries[2].Level != "info" {
		t.Fatalf("unexpected entry[2]: %+v", entries[2])
	}

	// Subscriber received all 4 live entries in order.
	var got []ConsoleLogEntry
	for i := 0; i < 4; i++ {
		select {
		case e := <-ch:
			got = append(got, e)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for live entry #%d", i+1)
		}
	}
	if got[0].Level != "ok" || got[3].Seq != 4 {
		t.Fatalf("unexpected streamed entries: %+v", got)
	}

	hub.Clear()
	if len(hub.Entries()) != 0 {
		t.Fatalf("expected 0 entries after Clear, got %d", len(hub.Entries()))
	}
}

func TestConsoleLogHTTPAPIs(t *testing.T) {
	hub := NewConsoleLogHub(50)
	_, _ = hub.Write([]byte("2026/12/18 10:20:00 [PXE] ProxyDHCP ready\n"))

	scanner := NewScanner(t.TempDir())
	qm := NewQueueManager(QueueOptions{Scanner: scanner, ServerIP: "127.0.0.1"})
	h := NewHTTPHandler(qm, scanner, HTTPOptions{
		ServerIP:    "127.0.0.1",
		HTTPPort:    8080,
		ConsoleLogs: hub,
	})
	defer h.Close()

	// GET /api/console/logs
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newAdminTestRequest(http.MethodGet, "/api/console/logs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/console/logs status = %d, want 200", rec.Code)
	}
	var resp struct {
		Entries    []ConsoleLogEntry `json:"entries"`
		MaxEntries int               `json:"max_entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode /api/console/logs: %v", err)
	}
	if len(resp.Entries) != 1 || resp.Entries[0].Message != "[PXE] ProxyDHCP ready" || resp.MaxEntries != 50 {
		t.Fatalf("unexpected /api/console/logs response: %+v", resp)
	}

	// POST /api/console/clear
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, newAdminTestRequest(http.MethodPost, "/api/console/clear", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/console/clear status = %d, want 200", rec.Code)
	}
	if len(hub.Entries()) != 0 {
		t.Fatalf("expected cleared hub, got %d entries", len(hub.Entries()))
	}
}

func TestConsoleLogSSEStreaming(t *testing.T) {
	hub := NewConsoleLogHub(50)
	scanner := NewScanner(t.TempDir())
	qm := NewQueueManager(QueueOptions{Scanner: scanner, ServerIP: "127.0.0.1"})
	h := NewHTTPHandler(qm, scanner, HTTPOptions{
		ServerIP:    "127.0.0.1",
		HTTPPort:    8080,
		ConsoleLogs: hub,
	})
	defer h.Close()

	ts := httptest.NewServer(h)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/events")
	if err != nil {
		t.Fatalf("GET /api/events failed: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)

	// First frame is the initial snapshot (named event: snapshot).
	firstLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read initial SSE line: %v", err)
	}
	if strings.HasPrefix(firstLine, "event: snapshot") {
		firstLine, err = reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read initial SSE data line: %v", err)
		}
	}
	if !strings.HasPrefix(firstLine, "data: ") {
		t.Fatalf("expected initial snapshot data frame, got %q", firstLine)
	}
	_, _ = reader.ReadString('\n') // blank separator line

	// Emit a live server log line and verify named "event: console" SSE frame.
	_, _ = hub.Write([]byte("2026/12/18 11:22:33 [Tray] Đã gắn biểu tượng\n"))

	done := make(chan ConsoleLogEntry, 1)
	errCh := make(chan error, 1)
	go func() {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				errCh <- err
				return
			}
			if strings.TrimSpace(line) == "event: console" {
				dataLine, err := reader.ReadString('\n')
				if err != nil {
					errCh <- err
					return
				}
				payload := strings.TrimPrefix(strings.TrimSpace(dataLine), "data: ")
				var entry ConsoleLogEntry
				if err := json.Unmarshal([]byte(payload), &entry); err != nil {
					errCh <- err
					return
				}
				done <- entry
				return
			}
		}
	}()

	select {
	case entry := <-done:
		if entry.Timestamp != "11:22:33" || entry.Level != "ok" || entry.Message != "[Tray] Đã gắn biểu tượng" {
			t.Fatalf("unexpected SSE console entry: %+v", entry)
		}
	case err := <-errCh:
		t.Fatalf("error reading SSE console event: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for SSE console event")
	}
}
