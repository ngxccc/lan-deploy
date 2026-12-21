import path from "node:path";
import { type ArchitectureViolation, relPath, walkFiles } from "./shared.ts";

const REPO_ROOT = path.resolve(import.meta.dir, "..", "..");

function runGoAST(args: string[], stdin?: string): ArchitectureViolation[] {
  const proc = Bun.spawnSync(["go", "run", "./scripts/checks/goast", ...args], {
    cwd: REPO_ROOT,
    stdin: stdin !== undefined ? new TextEncoder().encode(stdin) : undefined,
    stdout: "pipe",
    stderr: "pipe",
  });
  if (proc.exitCode !== 0) {
    const stderr = new TextDecoder().decode(proc.stderr).trim();
    throw new Error(`goast failed (exit ${proc.exitCode}): ${stderr}`);
  }
  const stdout = new TextDecoder().decode(proc.stdout).trim();
  if (!stdout) {
    return [];
  }
  return JSON.parse(stdout) as ArchitectureViolation[];
}

export function evaluateGoHygiene(location: string, source: string): ArchitectureViolation[] {
  return runGoAST(["-stdin", "-file", location], source);
}

export function checkGoHygiene(repoRoot: string): ArchitectureViolation[] {
  const violations = runGoAST(["-root", repoRoot]);

  const allGoFiles: string[] = [];
  for (const dirName of ["cmd", "internal", "scripts/checks/goast"]) {
    const dir = path.join(repoRoot, dirName);
    for (const file of walkFiles(dir, (p) => p.endsWith(".go"), new Set(["webui"]))) {
      allGoFiles.push(file);
    }
  }

  if (allGoFiles.length > 0 && Bun.which("gofmt")) {
    const proc = Bun.spawnSync(["gofmt", "-s", "-l", ...allGoFiles], {
      cwd: repoRoot,
      stdout: "pipe",
      stderr: "pipe",
    });
    const out = new TextDecoder().decode(proc.stdout).trim();
    if (out.length > 0) {
      for (const unformatted of out.split(/\r?\n/)) {
        const trimmed = unformatted.trim();
        if (trimmed) {
          violations.push({
            rule: "go-gofmt",
            location: relPath(repoRoot, trimmed),
            message: "Go file is not formatted with `gofmt -s`; run `make fmt`",
          });
        }
      }
    }
  }

  return violations;
}
