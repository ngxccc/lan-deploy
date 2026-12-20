package app

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"lan-deploy/internal/agent"
	"lan-deploy/internal/contract"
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
	modeFlag := fs.String("mode", "", "Agent mode (deploy or capture); falls back to lan_mode=... in /proc/cmdline")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cmdlineRaw, _ := os.ReadFile("/proc/cmdline")
	serverURL := agent.NormalizeServerURL(*serverFlag)
	if serverURL == "" {
		serverURL = agent.NormalizeServerURL(agent.ParseServerFromCmdline(string(cmdlineRaw)))
	}
	agentMode := agent.ParseModeFromCmdline(string(cmdlineRaw))
	if *modeFlag == string(contract.AgentModeCapture) {
		agentMode = contract.AgentModeCapture
	} else if *modeFlag == string(contract.AgentModeDeploy) {
		agentMode = contract.AgentModeDeploy
	}
	if serverURL == "" {
		return fmt.Errorf("server URL is required: pass -server http://<ip>:<port> or kernel cmdline server=<url>")
	}

	if err := os.MkdirAll(*workDirFlag, 0o755); err != nil {
		return fmt.Errorf("create work dir %s: %w", *workDirFlag, err)
	}

	primaryOut := stderr
	if primaryOut == nil {
		primaryOut = os.Stderr
	}
	consoleOpts := agent.ConsoleLoggerOptions{
		Primary:        primaryOut,
		MaxBufferBytes: agent.MaxConsoleLogBufferBytes,
	}
	if !*dryRunFlag {
		consoleOpts.AutoOpenTTYs = true
		consoleOpts.LogFilePath = "/var/log/lan-deploy.log"
		consoleOpts.InitLogPath = "/var/log/lan-deploy-init.log"
	}
	consoleLog := agent.NewConsoleLogger(consoleOpts)
	defer func() { _ = consoleLog.Close() }()

	httpClient := &http.Client{Timeout: 30 * time.Second}
	var (
		host      agent.HostAdapter
		transport agent.ArtifactTransport
	)
	if *dryRunFlag {
		host = &agent.DryRunHost{
			MockMAC:   *mockMACFlag,
			StepDelay: 300 * time.Millisecond,
			Logf:      consoleLog.Logf,
		}
		transport = &agent.DryRunTransport{
			HTTPClient: httpClient,
			Logf:       consoleLog.Logf,
		}
	} else {
		host = &agent.LiveHost{
			Logf: consoleLog.Logf,
		}
		transport = &agent.HTTPArtifactTransport{
			HTTPClient: httpClient,
		}
	}

	runner, err := agent.NewRunner(agent.RunnerConfig{
		ServerURL:    serverURL,
		WorkDir:      *workDirFlag,
		Mode:         agentMode,
		MockFirmware: *mockFWFlag,
		DryRun:       *dryRunFlag,
		HTTPClient:   httpClient,
		Logf:         consoleLog.Logf,
		Console:      consoleLog,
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
