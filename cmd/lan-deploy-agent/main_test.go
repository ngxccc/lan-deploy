package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunAgentCLIZeroArgsDoesNotStartServer(t *testing.T) {
	var out, errBuf bytes.Buffer
	if err := runAgentCLI(context.Background(), []string{"lan-deploy-agent.exe"}, &out, &errBuf); err != nil {
		t.Fatalf("zero-arg invocation should exit cleanly with usage, got err: %v", err)
	}
	if !strings.Contains(out.String(), "LAN Deploy Windows Agent") {
		t.Fatalf("expected agent usage output, got: %q", out.String())
	}
}

func TestRunAgentCLIVersion(t *testing.T) {
	var out, errBuf bytes.Buffer
	if err := runAgentCLI(context.Background(), []string{"lan-deploy-agent.exe", "version"}, &out, &errBuf); err != nil {
		t.Fatalf("version command failed: %v", err)
	}
	if !strings.Contains(out.String(), "lan-deploy-agent") {
		t.Fatalf("unexpected version output: %q", out.String())
	}
}

func TestRunAgentCLIRejectsServerCommand(t *testing.T) {
	var out, errBuf bytes.Buffer
	if err := runAgentCLI(context.Background(), []string{"lan-deploy-agent.exe", "server"}, &out, &errBuf); err == nil {
		t.Fatal("expected server command to be rejected by lan-deploy-agent")
	}
}
