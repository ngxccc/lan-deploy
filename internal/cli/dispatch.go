package cli

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
)

// CommandFunc executes a subcommand with parsed trailing args and injected I/O streams.
type CommandFunc func(ctx context.Context, args []string, stdout, stderr io.Writer) error

// CommandSpec defines a single subcommand in the unified multi-call binary.
type CommandSpec struct {
	Name      string
	Summary   string
	AllowedOS []string // empty means cross-platform (e.g. server, doctor, version)
	Run       CommandFunc
}

// Dispatcher routes subcommands for the unified `lan-deploy` binary:
//  1. Explicit subcommand (`lan-deploy server`, `lan-deploy agent`, `lan-deploy bcdgen`, `lan-deploy doctor`, `lan-deploy version`)
//  2. Zero-arg double-click (`lan-deploy.exe`) or server flags (`lan-deploy.exe -mode proxy`) -> defaults to "server"
type Dispatcher struct {
	BinaryName string
	Version    string
	GOOS       string
	DefaultCmd string
	commands   map[string]CommandSpec
}

// NewDispatcher constructs a Dispatcher for the given target GOOS.
func NewDispatcher(binaryName, version, goos string) *Dispatcher {
	return &Dispatcher{
		BinaryName: binaryName,
		Version:    version,
		GOOS:       goos,
		DefaultCmd: "server",
		commands:   make(map[string]CommandSpec),
	}
}

// Register adds a subcommand to the dispatch table.
func (d *Dispatcher) Register(spec CommandSpec) error {
	name := strings.ToLower(strings.TrimSpace(spec.Name))
	if name == "" || spec.Run == nil {
		return fmt.Errorf("cli register: name and Run are required")
	}
	if _, exists := d.commands[name]; exists {
		return fmt.Errorf("cli register: duplicate command %q", name)
	}
	spec.Name = name
	d.commands[name] = spec
	return nil
}

// Resolve selects the target subcommand and remaining args from os.Args-style argv.
func (d *Dispatcher) Resolve(argv []string) (cmdName string, cmdArgs []string, showHelp bool) {
	if len(argv) <= 1 {
		return d.DefaultCmd, nil, false
	}

	first := argv[1]
	switch first {
	case "-h", "--help", "help":
		return "", nil, true
	}

	lowerFirst := strings.ToLower(first)
	if _, ok := d.commands[lowerFirst]; ok {
		return lowerFirst, argv[2:], false
	}

	if strings.HasPrefix(first, "-") {
		return d.DefaultCmd, argv[1:], false
	}

	return first, argv[2:], false
}

// Execute resolves argv, enforces OS compatibility, and runs the chosen subcommand.
func (d *Dispatcher) Execute(ctx context.Context, argv []string, stdout, stderr io.Writer) error {
	cmdName, cmdArgs, showHelp := d.Resolve(argv)
	if showHelp {
		d.PrintUsage(stdout)
		return nil
	}

	spec, ok := d.commands[cmdName]
	if !ok {
		d.PrintUsage(stderr)
		return fmt.Errorf("unknown subcommand %q", cmdName)
	}

	if len(spec.AllowedOS) > 0 && !containsString(spec.AllowedOS, d.GOOS) {
		return fmt.Errorf("subcommand %q is only supported on [%s] (current OS: %s)",
			spec.Name, strings.Join(spec.AllowedOS, ", "), d.GOOS)
	}

	return spec.Run(ctx, cmdArgs, stdout, stderr)
}

// PrintUsage writes deterministic multi-call help text.
func (d *Dispatcher) PrintUsage(w io.Writer) {
	_, _ = fmt.Fprintf(w, "%s (%s, %s) — Unified Multi-Call Binary\n\n", d.BinaryName, d.Version, d.GOOS)
	_, _ = fmt.Fprintf(w, "Usage:\n  %s <command> [flags]\n  %s [server-flags]   (defaults to '%s')\n\nCommands:\n",
		d.BinaryName, d.BinaryName, d.DefaultCmd)

	names := make([]string, 0, len(d.commands))
	for k := range d.commands {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, n := range names {
		spec := d.commands[n]
		osTag := "cross-platform"
		if len(spec.AllowedOS) > 0 {
			osTag = strings.Join(spec.AllowedOS, "/")
		}
		_, _ = fmt.Fprintf(w, "  %-14s %s [%s]\n", spec.Name, spec.Summary, osTag)
	}
}

func containsString(list []string, target string) bool {
	for _, v := range list {
		if strings.EqualFold(v, target) {
			return true
		}
	}
	return false
}
