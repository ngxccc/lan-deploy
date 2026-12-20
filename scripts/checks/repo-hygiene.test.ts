import { describe, expect, it } from "bun:test";
import {
  evaluateGoModStdlibOnly,
  evaluateShellHygiene,
  evaluateWorkflowSecurityHygiene,
} from "./repo-hygiene.ts";

describe("repo hygiene guardrails", () => {
  it("rejects external require directives in go.mod and accepts stdlib-only go.mod", () => {
    const bad = "module lan-deploy\n\ngo 1.19\n\nrequire github.com/pkg/errors v0.9.1\n";
    const hits = evaluateGoModStdlibOnly("go.mod", bad);
    expect(hits).toHaveLength(1);
    expect(hits[0]?.rule).toBe("go-mod-stdlib-only");

    const good = "module lan-deploy\n\ngo 1.19\n";
    expect(evaluateGoModStdlibOnly("go.mod", good)).toEqual([]);
  });

  it("rejects security audit commands that swallow errors with || true", () => {
    const bad = `
name: Security
jobs:
  audit:
    runs-on: ubuntu-latest
    steps:
      - run: bun audit --audit-level=high || true
`;
    const hits = evaluateWorkflowSecurityHygiene(".github/workflows/security.yml", bad);
    expect(hits).toHaveLength(1);
    expect(hits[0]?.rule).toBe("ci-security-audit-strict");

    const good = `
name: Security
jobs:
  audit:
    runs-on: ubuntu-latest
    steps:
      - run: bun audit --audit-level=high
`;
    expect(evaluateWorkflowSecurityHygiene(".github/workflows/security.yml", good)).toEqual([]);
  });

  it("rejects predictable /tmp/*.log paths in shell scripts and accepts mktemp/workdir logs", () => {
    const bad = 'go test ./... | tee /tmp/mcast-e2e.log\n';
    const hits = evaluateShellHygiene("scripts/vm-testbed/verify-transports.sh", bad);
    expect(hits).toHaveLength(1);
    expect(hits[0]?.rule).toBe("shell-temp-path-hygiene");

    const good = 'mcast_log="$(mktemp /tmp/mcast-e2e.XXXXXX.log)"\ngo test ./... | tee "${mcast_log}"\n';
    expect(evaluateShellHygiene("scripts/vm-testbed/verify-transports.sh", good)).toEqual([]);
  });
});
