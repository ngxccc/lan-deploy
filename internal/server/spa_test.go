package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPAHandlerFallbackAndReservedPrefixes(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<!doctype html><html><body>SPA</body></html>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('ok');")},
	}
	h := newSPAHandler(fsys)

	tests := []struct {
		name           string
		method         string
		path           string
		wantStatus     int
		wantBodySubstr string
	}{
		{
			name:           "root serves index.html",
			method:         http.MethodGet,
			path:           "/",
			wantStatus:     http.StatusOK,
			wantBodySubstr: "SPA",
		},
		{
			name:           "deep SPA route falls back to index.html",
			method:         http.MethodGet,
			path:           "/system/logs",
			wantStatus:     http.StatusOK,
			wantBodySubstr: "SPA",
		},
		{
			name:           "existing static asset served directly",
			method:         http.MethodGet,
			path:           "/assets/app.js",
			wantStatus:     http.StatusOK,
			wantBodySubstr: "console.log",
		},
		{
			name:       "missing static asset returns 404",
			method:     http.MethodGet,
			path:       "/assets/missing.js",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "unknown API path returns 404",
			method:     http.MethodGet,
			path:       "/api/nonexistent",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "unknown boot path returns 404",
			method:     http.MethodGet,
			path:       "/boot/missing",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "missing file with extension returns 404",
			method:     http.MethodGet,
			path:       "/favicon.ico",
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("GET %s status = %d, want %d (body=%q)", tc.path, rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantBodySubstr != "" && !strings.Contains(rec.Body.String(), tc.wantBodySubstr) {
				t.Fatalf("GET %s body = %q, want substring %q", tc.path, rec.Body.String(), tc.wantBodySubstr)
			}
		})
	}
}
