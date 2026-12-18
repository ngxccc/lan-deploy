package cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

func newTestDispatcher(t *testing.T, goos string, calls *[]string) *Dispatcher {
	t.Helper()
	d := NewDispatcher("lan-deploy", "test", goos)
	record := func(name string) CommandFunc {
		return func(_ context.Context, args []string, _, _ io.Writer) error {
			*calls = append(*calls, name+":"+strings.Join(args, ","))
			return nil
		}
	}
	specs := []CommandSpec{
		{Name: "server", Aliases: []string{"lan-deploy-server"}, Summary: "Run Control Server", Run: record("server")},
		{Name: "agent", Aliases: []string{"lan-deploy-agent"}, Summary: "Run PXE Agent", AllowedOS: []string{"linux"}, Run: record("agent")},
		{Name: "bcdgen", Aliases: []string{"bcdgen"}, Summary: "Generate BCD templates", AllowedOS: []string{"windows"}, Run: record("bcdgen")},
		{Name: "doctor", Summary: "Run diagnostics", Run: record("doctor")},
		{Name: "version", Summary: "Show version", Run: record("version")},
	}
	for _, s := range specs {
		if err := d.Register(s); err != nil {
			t.Fatalf("Register(%s): %v", s.Name, err)
		}
	}
	return d
}

func TestDispatcherRoutingAndCompat(t *testing.T) {
	var calls []string
	winDisp := newTestDispatcher(t, "windows", &calls)

	var out, errBuf bytes.Buffer
	// 1. Zero-arg double-click -> server.
	if err := winDisp.Execute(context.Background(), []string{`C:\Lab\lan-deploy.exe`}, &out, &errBuf); err != nil {
		t.Fatalf("zero-arg execute: %v", err)
	}
	// 2. Legacy flags without subcommand -> server.
	if err := winDisp.Execute(context.Background(), []string{`lan-deploy.exe`, `-mode`, `proxy`, `-http-port`, `8080`}, &out, &errBuf); err != nil {
		t.Fatalf("legacy flags execute: %v", err)
	}
	// 3. Explicit Windows-only subcommand -> bcdgen.
	if err := winDisp.Execute(context.Background(), []string{`lan-deploy.exe`, `bcdgen`, `-out`, `bootassets/bcd`}, &out, &errBuf); err != nil {
		t.Fatalf("bcdgen execute: %v", err)
	}
	// 4. Linux-only subcommand rejected on Windows.
	if err := winDisp.Execute(context.Background(), []string{`lan-deploy.exe`, `agent`}, &out, &errBuf); err == nil {
		t.Fatal("expected error running linux-only 'agent' on windows")
	}

	wantWin := []string{
		"server:",
		"server:-mode,proxy,-http-port,8080",
		"bcdgen:-out,bootassets/bcd",
	}
	if strings.Join(calls, "|") != strings.Join(wantWin, "|") {
		t.Fatalf("windows calls = %v, want %v", calls, wantWin)
	}

	// 5. BusyBox argv[0] symlink dispatch on Linux.
	calls = nil
	linDisp := newTestDispatcher(t, "linux", &calls)
	if err := linDisp.Execute(context.Background(), []string{"/usr/local/bin/lan-deploy-agent", "-server", "http://192.168.1.1:8080"}, &out, &errBuf); err != nil {
		t.Fatalf("argv0 agent execute: %v", err)
	}
	if len(calls) != 1 || calls[0] != "agent:-server,http://192.168.1.1:8080" {
		t.Fatalf("linux argv0 calls = %v", calls)
	}

	// 6. Help flag prints usage cleanly.
	out.Reset()
	if err := linDisp.Execute(context.Background(), []string{"lan-deploy", "--help"}, &out, &errBuf); err != nil {
		t.Fatalf("--help execute: %v", err)
	}
	if !strings.Contains(out.String(), "Unified Multi-Call Binary") {
		t.Fatalf("expected usage header in help output, got: %q", out.String())
	}

	// 7. Unknown subcommand returns error.
	if err := linDisp.Execute(context.Background(), []string{"lan-deploy", "nonexistent"}, &out, &errBuf); err == nil {
		t.Fatal("expected error for unknown subcommand")
	}
}
