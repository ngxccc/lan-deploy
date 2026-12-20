package postinstall

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
)

func TestMirrorOffice365HTTPRejectsUnsafePaths(t *testing.T) {
	badPaths := []string{"", "   ", ".", "./", " /etc/passwd", "../escape.exe", "a/../../b"}
	for _, bad := range badPaths {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == contract.RoutePostInstallOffice365List {
				_ = json.NewEncoder(w).Encode(contract.Office365FilesResponse{
					Available: true,
					Files:     []string{bad},
				})
				return
			}
			t.Errorf("unexpected file download attempt for unsafe path %q: %s", bad, r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
		}))
		r := &Runner{HTTPClient: srv.Client()}
		err := r.mirrorOffice365HTTP(context.Background(), srv.URL, t.TempDir())
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), "unsafe office365 relative path") {
			t.Fatalf("path %q: expected unsafe path error, got %v", bad, err)
		}
	}
}
