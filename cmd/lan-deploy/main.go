package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"

	"lan-deploy/internal/app"
	"lan-deploy/internal/bcdgen"
	"lan-deploy/internal/cli"
	"lan-deploy/internal/hostops"
	"lan-deploy/internal/imager"
	"lan-deploy/internal/postinstall"
	"lan-deploy/internal/winagent"
)

// Version may be overridden at build time via -ldflags "-X main.Version=...".
var Version = "dev"

func buildDispatcher(goos string) *cli.Dispatcher {
	d := cli.NewDispatcher("lan-deploy", Version, goos)

	mustRegister := func(spec cli.CommandSpec) {
		if err := d.Register(spec); err != nil {
			panic(err)
		}
	}

	mustRegister(cli.CommandSpec{
		Name:    "server",
		Summary: "Run LAN Deploy PXE/HTTP/WebUI Control Server (default)",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			return app.RunServer(ctx, Version, args, stdout, stderr)
		},
	})

	mustRegister(cli.CommandSpec{
		Name:      "agent",
		Summary:   "Run Linux PXE imaging & post-deploy agent",
		AllowedOS: []string{"linux"},
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			return app.RunAgent(ctx, args, stdout, stderr)
		},
	})

	mustRegister(cli.CommandSpec{
		Name:      "postinstall",
		Summary:   "Run native Windows first-boot Post-Install driver & script runner (Windows Admin)",
		AllowedOS: []string{"windows"},
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			return postinstall.Run(ctx, args, stdout, stderr)
		},
	})

	mustRegister(cli.CommandSpec{
		Name:      "winagent",
		Summary:   "Run Windows Lab Agent (one-shot or Windows Service) for already-installed Windows PCs",
		AllowedOS: []string{"windows"},
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			return winagent.Run(ctx, Version, args, stdout, stderr)
		},
	})

	mustRegister(cli.CommandSpec{
		Name:      "prep-image",
		Summary:   "Clean Windows junk, strip safe OEM drivers, pre-flight Sysprep, and shut down for WIM capture (Windows Admin)",
		AllowedOS: []string{"windows"},
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			return imager.RunPrepImageCLI(ctx, args, stdout, stderr)
		},
	})

	mustRegister(cli.CommandSpec{
		Name:      "capture-wim",
		Summary:   "Auto-detect Windows partition and capture a clean .wim/.esd image via DISM (WinPE/Windows Admin)",
		AllowedOS: []string{"windows"},
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			return imager.RunCaptureWIMCLI(ctx, args, stdout, stderr)
		},
	})

	mustRegister(cli.CommandSpec{
		Name:      "bcdgen",
		Summary:   "Generate verified UEFI/Legacy BCD templates (Windows Admin)",
		AllowedOS: []string{"windows"},
		Run: func(_ context.Context, args []string, stdout, stderr io.Writer) error {
			return bcdgen.Run(args, stdout, stderr)
		},
	})

	mustRegister(cli.CommandSpec{
		Name:    "doctor",
		Summary: "Run read-only preflight host diagnostics",
		Run: func(_ context.Context, args []string, stdout, stderr io.Writer) error {
			return runDoctor(args, stdout, stderr, goos)
		},
	})

	mustRegister(cli.CommandSpec{
		Name:    "version",
		Summary: "Print build version and runtime info",
		Run: func(_ context.Context, _ []string, stdout, _ io.Writer) error {
			_, err := fmt.Fprintf(stdout, "lan-deploy %s (%s/%s, %s)\n", Version, goos, runtime.GOARCH, runtime.Version())
			return err
		},
	})

	return d
}

func runDoctor(args []string, stdout, stderr io.Writer, goos string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	if stderr != nil {
		fs.SetOutput(stderr)
	}
	dirFlag := fs.String("dir", ".", "Workspace root containing images/ and bootassets/")
	httpPortFlag := fs.Int("http-port", 8080, "Configured HTTP port")
	smbFlag := fs.Bool("smb", true, "Include SMB TCP 445 firewall contract check")
	jsonFlag := fs.Bool("json", false, "Emit JSON report")
	if err := fs.Parse(args); err != nil {
		return err
	}

	rep := hostops.RunDoctor(hostops.DoctorOptions{
		RootDir:    *dirFlag,
		HTTPPort:   *httpPortFlag,
		IncludeSMB: *smbFlag,
		GOOS:       goos,
		GOARCH:     runtime.GOARCH,
	})

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}

	_, _ = fmt.Fprintf(stdout, "LAN Deploy Doctor (%s/%s) — %s\n", rep.GOOS, rep.GOARCH, rep.RootDir)
	for _, c := range rep.Checks {
		_, _ = fmt.Fprintf(stdout, "  [%s] %-20s %s\n", c.Status, c.Name, c.Detail)
	}
	return nil
}

func main() {
	d := buildDispatcher(runtime.GOOS)
	if err := d.Execute(context.Background(), os.Args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "lan-deploy: %v\n", err)
		os.Exit(1)
	}
}
