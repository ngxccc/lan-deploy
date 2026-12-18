package app

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"lan-deploy/internal/agent"
)

// RunAgent parses PXE Linux Agent CLI flags and runs the deployment loop.
func RunAgent(ctx context.Context, args []string, _ io.Writer, stderr io.Writer) error {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	if stderr != nil {
		fs.SetOutput(stderr)
	}
	serverFlag := fs.String("server", "", "LAN Deploy server base URL (e.g. http://192.168.10.1:8080); falls back to server=... in /proc/cmdline")
	dryRunFlag := fs.Bool("dry-run", false, "Run full register -> poll -> simulated deploy -> progress reporting without modifying any disk")
	mockFWFlag := fs.String("mock-firmware", "", "Override detected firmware for dry-run testing (legacy or uefi)")
	mockMACFlag := fs.String("mock-mac", "", "Override detected MAC address for dry-run multi-client testing")
	workDirFlag := fs.String("work-dir", "/tmp/lan-deploy", "Working directory for downloaded plugins, images, and mount points")
	if err := fs.Parse(args); err != nil {
		return err
	}

	serverURL := agent.NormalizeServerURL(*serverFlag)
	if serverURL == "" {
		if raw, err := os.ReadFile("/proc/cmdline"); err == nil {
			serverURL = agent.NormalizeServerURL(agent.ParseServerFromCmdline(string(raw)))
		}
	}
	if serverURL == "" {
		return fmt.Errorf("server URL is required: pass -server http://<ip>:<port> or kernel cmdline server=<url>")
	}

	if err := os.MkdirAll(*workDirFlag, 0o755); err != nil {
		return fmt.Errorf("create work dir %s: %w", *workDirFlag, err)
	}

	httpClient := &http.Client{Timeout: 30 * time.Second}
	var (
		host      agent.HostAdapter
		transport agent.ArtifactTransport
	)
	if *dryRunFlag {
		host = &agent.DryRunHost{
			MockMAC:   *mockMACFlag,
			StepDelay: 300 * time.Millisecond,
			Logf:      log.Printf,
		}
		transport = &agent.DryRunTransport{
			HTTPClient: httpClient,
			Logf:       log.Printf,
		}
	} else {
		host = &agent.LiveHost{
			Logf: log.Printf,
		}
		transport = &agent.HTTPArtifactTransport{
			HTTPClient: httpClient,
		}
	}

	runner, err := agent.NewRunner(agent.RunnerConfig{
		ServerURL:    serverURL,
		WorkDir:      *workDirFlag,
		MockFirmware: *mockFWFlag,
		DryRun:       *dryRunFlag,
		HTTPClient:   httpClient,
		Logf:         log.Printf,
	}, host, transport)
	if err != nil {
		return fmt.Errorf("[AGENT] Init failed: %w", err)
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if err := runner.RunLoop(ctx); err != nil {
		return fmt.Errorf("[AGENT] Terminated with error: %w", err)
	}
	return nil
}
