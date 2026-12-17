package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"lan-deploy/internal/agent"
)

func main() {
	serverFlag := flag.String("server", "", "LAN Deploy server base URL (e.g. http://192.168.10.1:8080); falls back to server=... in /proc/cmdline")
	dryRunFlag := flag.Bool("dry-run", false, "Run full register -> poll -> simulated deploy -> progress reporting without modifying any disk")
	mockFWFlag := flag.String("mock-firmware", "", "Override detected firmware for dry-run testing (legacy or uefi)")
	mockMACFlag := flag.String("mock-mac", "", "Override detected MAC address for dry-run multi-client testing")
	workDirFlag := flag.String("work-dir", "/tmp/lan-deploy", "Working directory for downloaded plugins, images, and mount points")
	flag.Parse()

	serverURL := agent.NormalizeServerURL(*serverFlag)
	if serverURL == "" {
		if raw, err := os.ReadFile("/proc/cmdline"); err == nil {
			serverURL = agent.NormalizeServerURL(agent.ParseServerFromCmdline(string(raw)))
		}
	}
	if serverURL == "" {
		log.Fatal("server URL is required: pass -server http://<ip>:<port> or kernel cmdline server=<url>")
	}

	if err := os.MkdirAll(*workDirFlag, 0755); err != nil {
		log.Fatalf("create work dir %s: %v", *workDirFlag, err)
	}

	httpClient := &http.Client{Timeout: 30 * time.Second}
	var sys agent.SystemAdapter
	if *dryRunFlag {
		sys = &agent.DryRunAdapter{
			HTTPClient: httpClient,
			MockMAC:    *mockMACFlag,
			StepDelay:  300 * time.Millisecond,
			Logf:       log.Printf,
		}
	} else {
		sys = &agent.LiveAdapter{
			HTTPClient: httpClient,
			Logf:       log.Printf,
		}
	}

	runner, err := agent.NewRunner(agent.RunnerConfig{
		ServerURL:    serverURL,
		WorkDir:      *workDirFlag,
		MockFirmware: *mockFWFlag,
		HTTPClient:   httpClient,
		Logf:         log.Printf,
	}, sys)
	if err != nil {
		log.Fatalf("[AGENT] Init failed: %v", err)
	}

	if err := runner.RunLoop(context.Background()); err != nil {
		log.Fatalf("[AGENT] Terminated with error: %v", err)
	}
}
