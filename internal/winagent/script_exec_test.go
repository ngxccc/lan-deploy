package winagent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
)

func TestExecuteInlineScriptPowerShellAndCMD(t *testing.T) {
	origRunner := scriptRunnerFn
	t.Cleanup(func() { scriptRunnerFn = origRunner })

	var (
		gotName    string
		gotArgs    []string
		gotContent []byte
	)
	scriptRunnerFn = func(_ context.Context, name string, args []string, out io.Writer) (int, error) {
		gotName = name
		gotArgs = append([]string(nil), args...)
		scriptFile := args[len(args)-1]
		data, err := os.ReadFile(scriptFile)
		if err != nil {
			return -1, err
		}
		gotContent = data
		_, _ = io.WriteString(out, "hello from remote agent\n")
		return 0, nil
	}

	// 1. PowerShell default writes UTF-8 BOM and invokes powershell.exe -File.
	var psBuf bytes.Buffer
	code, err := executeInlineScript(context.Background(), &contract.WinAgentScriptPayload{
		Shell:   "powershell",
		Content: "Write-Output 'Xin chào'",
	}, &psBuf)
	if err != nil || code != 0 {
		t.Fatalf("powershell script failed: code=%d err=%v", code, err)
	}
	if gotName != "powershell.exe" {
		t.Errorf("exe = %q, want powershell.exe", gotName)
	}
	if !bytes.HasPrefix(gotContent, []byte{0xEF, 0xBB, 0xBF}) {
		t.Errorf("expected UTF-8 BOM prefix for PowerShell script")
	}
	if !strings.Contains(psBuf.String(), "hello from remote agent") || !strings.Contains(psBuf.String(), "ExitCode: 0") {
		t.Errorf("unexpected output log:\n%s", psBuf.String())
	}

	// 2. CMD normalizes LF -> CRLF and invokes cmd.exe /d /c.
	var cmdBuf bytes.Buffer
	code, err = executeInlineScript(context.Background(), &contract.WinAgentScriptPayload{
		Shell:   "cmd",
		Content: "@echo off\necho ok\n",
	}, &cmdBuf)
	if err != nil || code != 0 {
		t.Fatalf("cmd script failed: code=%d err=%v", code, err)
	}
	if gotName != "cmd.exe" || len(gotArgs) < 3 || gotArgs[0] != "/d" || gotArgs[1] != "/c" {
		t.Errorf("unexpected cmd invocation: %q %v", gotName, gotArgs)
	}
	if !bytes.Contains(gotContent, []byte("\r\n")) {
		t.Errorf("expected CRLF line endings for cmd script")
	}

	// 3. Non-zero exit code is surfaced cleanly.
	scriptRunnerFn = func(_ context.Context, _ string, _ []string, out io.Writer) (int, error) {
		_, _ = io.WriteString(out, "boom\n")
		return 42, errors.New("exit status 42")
	}
	var errBuf bytes.Buffer
	code, err = executeInlineScript(context.Background(), &contract.WinAgentScriptPayload{
		Content: "exit 42",
	}, &errBuf)
	if err == nil || code != 42 {
		t.Fatalf("expected exit 42 error, got code=%d err=%v", code, err)
	}
	if !strings.Contains(errBuf.String(), "ExitCode: 42") {
		t.Errorf("expected ExitCode: 42 in log:\n%s", errBuf.String())
	}
}
