package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/hostops"
)

func TestMultiCallVersionAndDoctorJSON(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "images"), 0o755); err != nil {
		t.Fatal(err)
	}

	d := buildDispatcher("linux")
	var out, errBuf bytes.Buffer
	if err := d.Execute(context.Background(), []string{"lan-deploy", "version"}, &out, &errBuf); err != nil {
		t.Fatalf("version: %v", err)
	}
	if !strings.Contains(out.String(), "lan-deploy ") {
		t.Fatalf("unexpected version output: %q", out.String())
	}

	out.Reset()
	if err := d.Execute(context.Background(), []string{"lan-deploy", "doctor", "-dir", root, "-json"}, &out, &errBuf); err != nil {
		t.Fatalf("doctor -json: %v", err)
	}
	var rep hostops.DoctorReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode doctor JSON: %v\nraw: %s", err, out.String())
	}
	if rep.GOOS != "linux" || len(rep.Checks) < 5 {
		t.Fatalf("unexpected doctor report: %+v", rep)
	}

	// Windows-only bcdgen and postinstall subcommands are rejected cleanly on Linux.
	if err := d.Execute(context.Background(), []string{"lan-deploy", "bcdgen"}, &out, &errBuf); err == nil {
		t.Fatal("expected bcdgen to be rejected on linux")
	}
	if err := d.Execute(context.Background(), []string{"lan-deploy", "postinstall"}, &out, &errBuf); err == nil {
		t.Fatal("expected postinstall to be rejected on linux")
	}
	if err := d.Execute(context.Background(), []string{"lan-deploy", "prep-image"}, &out, &errBuf); err == nil {
		t.Fatal("expected prep-image to be rejected on linux")
	}
	if err := d.Execute(context.Background(), []string{"lan-deploy", "capture-wim"}, &out, &errBuf); err == nil {
		t.Fatal("expected capture-wim to be rejected on linux")
	}

	// Linux-only agent subcommand is rejected cleanly on Windows.
	winDisp := buildDispatcher("windows")
	if err := winDisp.Execute(context.Background(), []string{"lan-deploy.exe", "agent"}, &out, &errBuf); err == nil {
		t.Fatal("expected agent to be rejected on windows")
	}
}
