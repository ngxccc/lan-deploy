package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
)

// CommandFunc executes a subcommand with parsed trailing args and injected I/O streams.
type CommandFunc func(ctx context.Context, args []string, stdout, stderr io.Writer) error

// CommandSpec defines a single subcommand in the unified multi-call binary.
type CommandSpec struct {
	Name      string
	Aliases   []string // BusyBox-style argv[0] basenames (without .exe)
	Summary   string
	AllowedOS []string // empty means cross-platform (e.g. server, doctor, version)
	Run       CommandFunc
}

// Dispatcher implements unified multi-call dispatch supporting:
//  1. BusyBox-style argv[0] symlink invocation (e.g. lan-deploy-agent, lan-deploy-server, bcdgen.exe)
//  2. Explicit subcommand invocation (e.g. `lan-deploy doctor`, `lan-deploy bcdgen -out ...`)
//  3. Backward-compatible default dispatch to "server" for zero-arg double-click or legacy flags (`-mode`, `-http-port`, etc.)
type Dispatcher struct {
	BinaryName string
	Version    string
	GOOS       string
	DefaultCmd string
	commands   map[string]CommandSpec
	argv0Map   map[string]string
}

// NewDispatcher constructs a Dispatcher for the given target GOOS.
func NewDispatcher(binaryName, version, goos string) *Dispatcher {
	return &Dispatcher{
		BinaryName: binaryName,
		Version:    version,
		GOOS:       goos,
		DefaultCmd: "server",
		commands:   make(map[string]CommandSpec),
		argv0Map:   make(map[string]string),
	}
}

// Register adds a subcommand and its argv[0] aliases to the multi-call table.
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
	for _, alias := range spec.Aliases {
		a := normalizeArgv0(alias)
		if a != "" {
			d.argv0Map[a] = name
		}
	}
	return nil
}

// Resolve selects the target subcommand and remaining args from os.Args-style argv.
func (d *Dispatcher) Resolve(argv []string) (cmdName string, cmdArgs []string, showHelp bool) {
	if len(argv) == 0 {
		return d.DefaultCmd, nil, false
	}

	// 1. Check BusyBox-style argv[0] symlink/rename alias (e.g. lan-deploy-agent -> agent).
	base0 := normalizeArgv0(argv[0])
	if mapped, ok := d.argv0Map[base0]; ok {
		return mapped, argv[1:], false
	}

	// 2. Zero extra arguments -> backward-compatible default (double-click lan-deploy.exe -> server).
	if len(argv) == 1 {
		return d.DefaultCmd, nil, false
	}

	first := argv[1]
	switch first {
	case "-h", "--help", "help":
		return "", nil, true
	}

	// 3. Explicit subcommand match.
	lowerFirst := strings.ToLower(first)
	if _, ok := d.commands[lowerFirst]; ok {
		return lowerFirst, argv[2:], false
	}

	// 4. Legacy flag invocation (`lan-deploy.exe -mode proxy -http-port 8080`) -> route to DefaultCmd ("server").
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

func normalizeArgv0(arg0 string) string {
	// Handle both Unix and Windows separators regardless of host OS.
	norm := strings.ReplaceAll(strings.TrimSpace(arg0), `\`, "/")
	base := strings.ToLower(filepath.Base(norm))
	base = strings.TrimSuffix(base, ".exe")
	return base
}

func containsString(list []string, target string) bool {
	for _, v := range list {
		if strings.EqualFold(v, target) {
			return true
		}
	}
	return false
}
