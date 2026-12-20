package winagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

const (
	defaultInlineScriptTimeout = 300 * time.Second
	maxInlineScriptTimeout     = 1800 * time.Second
)

// scriptRunnerFn executes an external shell binary and streams combined output to out.
// Overridden in unit tests so script staging/timeout/logging can be tested on Linux CI.
var scriptRunnerFn = defaultRunExternalCommand

func defaultRunExternalCommand(ctx context.Context, name string, args []string, out io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), err
	}
	return -1, err
}

// executeInlineScript stages an inline PowerShell or CMD script into an isolated temporary
// directory, runs it with a bounded timeout, writes combined output + timing metadata to out,
// and cleans up the temp file on exit.
func executeInlineScript(ctx context.Context, payload *contract.WinAgentScriptPayload, out io.Writer) (int, error) {
	if payload == nil || strings.TrimSpace(payload.Content) == "" {
		return -1, errors.New("nội dung script trống")
	}
	if len(payload.Content) > contract.MaxWinAgentInlineScriptBytes {
		return -1, fmt.Errorf("script vượt quá giới hạn %d KiB", contract.MaxWinAgentInlineScriptBytes/1024)
	}

	shell := strings.ToLower(strings.TrimSpace(payload.Shell))
	if shell == "" {
		shell = "powershell"
	}
	if shell != "powershell" && shell != "cmd" {
		return -1, fmt.Errorf("shell không hỗ trợ: %q (chỉ hỗ trợ powershell hoặc cmd)", payload.Shell)
	}

	timeout := defaultInlineScriptTimeout
	if payload.TimeoutSeconds > 0 {
		timeout = time.Duration(payload.TimeoutSeconds) * time.Second
		if timeout > maxInlineScriptTimeout {
			timeout = maxInlineScriptTimeout
		}
	}

	workDir, err := os.MkdirTemp("", "landeploy-script-*")
	if err != nil {
		return -1, fmt.Errorf("không thể tạo thư mục tạm: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	var (
		scriptPath string
		exeName    string
		exeArgs    []string
		rawBytes   []byte
	)
	if shell == "cmd" {
		scriptPath = filepath.Join(workDir, "inline.cmd")
		// Normalize LF -> CRLF for cmd.exe compatibility.
		normalized := strings.ReplaceAll(strings.ReplaceAll(payload.Content, "\r\n", "\n"), "\n", "\r\n")
		rawBytes = []byte(normalized)
		exeName = "cmd.exe"
		exeArgs = []string{"/d", "/c", scriptPath}
	} else {
		scriptPath = filepath.Join(workDir, "inline.ps1")
		// Prepend UTF-8 BOM so Windows PowerShell 5.1 parses UTF-8/Vietnamese cleanly.
		rawBytes = append([]byte{0xEF, 0xBB, 0xBF}, []byte(payload.Content)...)
		exeName = "powershell.exe"
		exeArgs = []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", scriptPath}
	}

	if err := os.WriteFile(scriptPath, rawBytes, 0o600); err != nil {
		return -1, fmt.Errorf("không thể ghi file script tạm: %w", err)
	}

	started := time.Now()
	if out != nil {
		_, _ = fmt.Fprintf(out, "=== LAN Deploy Inline Script (%s) | Started: %s | Timeout: %s ===\n",
			strings.ToUpper(shell), started.Format(time.RFC3339), timeout)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	exitCode, runErr := scriptRunnerFn(runCtx, exeName, exeArgs, out)
	elapsed := time.Since(started).Round(10 * time.Millisecond)

	if runCtx.Err() == context.DeadlineExceeded {
		if out != nil {
			_, _ = fmt.Fprintf(out, "\n=== TIMED OUT after %s ===\n", elapsed)
		}
		return exitCode, fmt.Errorf("script quá thời gian chờ (%s)", timeout)
	}
	if out != nil {
		_, _ = fmt.Fprintf(out, "\n=== Finished in %s | ExitCode: %d ===\n", elapsed, exitCode)
	}
	if runErr != nil {
		return exitCode, fmt.Errorf("script thoát với mã lỗi %d: %w", exitCode, runErr)
	}
	return 0, nil
}
