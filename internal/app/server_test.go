package app

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunServerRejectsInvalidModeFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := RunServer(context.Background(), "test", []string{"-mode", "invalid"}, &stdout, &stderr)
	if err == nil {
		t.Fatalf("expected error for invalid -mode flag")
	}
	if !strings.Contains(err.Error(), "-mode") {
		t.Fatalf("expected -mode in error, got %v", err)
	}
}
