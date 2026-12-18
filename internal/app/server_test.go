package app

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunServerRejectsInvalidUIFlag(t *testing.T) {
	var out, errBuf bytes.Buffer
	err := RunServer(context.Background(), "test", []string{"-no-pxe", "-no-firewall", "-ui", "invalid"}, &out, &errBuf)
	if err == nil {
		t.Fatal("expected error for invalid -ui flag")
	}
	if !strings.Contains(err.Error(), "-ui") {
		t.Fatalf("unexpected error: %v", err)
	}
}
