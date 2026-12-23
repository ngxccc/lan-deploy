package deploy

import (
	"bytes"
	"context"
	"runtime"
	"strings"
	"testing"
)

func TestCommandSpecStdoutWriter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh test")
	}

	// Upstream stage must reject StdoutWriter.
	badSpec := CommandSpec{
		Name: "cat",
		PipeFrom: &CommandSpec{
			Name:         "echo",
			Args:         []string{"hi"},
			StdoutWriter: &bytes.Buffer{},
		},
	}
	if err := badSpec.Validate(); err == nil {
		t.Fatal("expected Validate to reject StdoutWriter on upstream pipeline stage")
	}

	// RunCommand routes stdout to StdoutWriter and keeps stderr separate.
	var outBuf bytes.Buffer
	combined, err := RunCommand(context.Background(), CommandSpec{
		Name:         "sh",
		Args:         []string{"-c", "printf 'stream-data'; echo 'err-line' >&2"},
		StdoutWriter: &outBuf,
	})
	if err != nil {
		t.Fatalf("RunCommand failed: %v", err)
	}
	if outBuf.String() != "stream-data" {
		t.Fatalf("StdoutWriter got %q, want %q", outBuf.String(), "stream-data")
	}
	if !strings.Contains(string(combined), "err-line") {
		t.Fatalf("expected stderr in returned buffer, got %q", string(combined))
	}
	if strings.Contains(string(combined), "stream-data") {
		t.Fatalf("stdout leaked into returned stderr buffer: %q", string(combined))
	}

	// RunCommandStream routes stdout directly to StdoutWriter and streams stderr lines to onLine.
	outBuf.Reset()
	var lines []string
	err = RunCommandStream(context.Background(), CommandSpec{
		Name:         "sh",
		Args:         []string{"-c", "printf 'raw\\000bytes\\n'; echo 'progress 50%' >&2"},
		StdoutWriter: &outBuf,
	}, func(line string) {
		lines = append(lines, line)
	})
	if err != nil {
		t.Fatalf("RunCommandStream failed: %v", err)
	}
	wantRaw := "raw\x00bytes\n"
	if outBuf.String() != wantRaw {
		t.Fatalf("RunCommandStream StdoutWriter got %q, want %q", outBuf.String(), wantRaw)
	}
	if len(lines) != 1 || lines[0] != "progress 50%" {
		t.Fatalf("RunCommandStream stderr lines = %v, want [progress 50%%]", lines)
	}
}
