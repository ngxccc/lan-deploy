package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"lan-deploy/internal/postinstall"
	"lan-deploy/internal/winagent"
)

// Version may be overridden at build time via -ldflags "-X main.Version=...".
var Version = "dev"

func runAgentCLI(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) < 2 {
		_, _ = fmt.Fprintf(stdout,
			"LAN Deploy Windows Agent %s (%s/%s)\n"+
				"Đây là tệp Agent chạy trên máy trạm Windows — KHÔNG phải máy chủ LAN Deploy.\n\n"+
				"Cách dùng:\n"+
				"  lan-deploy-agent.exe winagent -install -server <URL> -token <TOKEN>\n"+
				"  lan-deploy-agent.exe winagent -oneshot -server <URL> -token <TOKEN>\n"+
				"  lan-deploy-agent.exe winagent -uninstall\n"+
				"  lan-deploy-agent.exe postinstall -base-dir <DIR>\n"+
				"  lan-deploy-agent.exe version\n",
			Version, runtime.GOOS, runtime.GOARCH)
		return nil
	}

	cmd := strings.ToLower(strings.TrimSpace(args[1]))
	subArgs := args[2:]

	switch cmd {
	case "winagent":
		return winagent.Run(ctx, Version, subArgs, stdout, stderr)
	case "postinstall":
		return postinstall.Run(ctx, subArgs, stdout, stderr)
	case "version", "-v", "--version":
		_, err := fmt.Fprintf(stdout, "lan-deploy-agent %s (%s/%s, %s)\n", Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return err
	case "help", "-h", "--help":
		return runAgentCLI(ctx, args[:1], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "Lệnh không hỗ trợ: %q (chỉ hỗ trợ: winagent, postinstall, version)\n", args[1])
		return fmt.Errorf("unknown command %q", args[1])
	}
}

func main() {
	if err := runAgentCLI(context.Background(), os.Args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}
