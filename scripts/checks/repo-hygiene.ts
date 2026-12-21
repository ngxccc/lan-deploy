import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { type ArchitectureViolation, relPath, walkFiles } from "./shared.ts";

const AUDIT_SWALLOW_RE = /(?:bun audit|govulncheck).*\|\|\s*true/;
const PREDICTABLE_TMP_LOG_RE = /\btee\s+\/tmp\/[a-zA-Z0-9_.-]+\.log\b/;
const COMMENT_MARKER_RE = /(?:\/\/|\/\*|\*)\s*(TODO|FIXME)\b(?:\s*\(([^)]*)\))?/;
const SUPPRESSION_RE = /(?:\/\/\s*nolint\b|@ts-ignore\b|@ts-expect-error\b|eslint-disable\b)/;

export function evaluateGoModStdlibOnly(location: string, source: string): ArchitectureViolation[] {
  const violations: ArchitectureViolation[] = [];
  const lines = source.split(/\r?\n/);
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i] ?? "";
    if (/^\s*require\b/.test(line)) {
      violations.push({
        rule: "go-mod-stdlib-only",
        location: `${location}:${i + 1}`,
        message:
          "external Go dependency detected in go.mod; lan-deploy must stay Go 1.27+ stdlib-only (CGO_ENABLED=0)",
      });
    }
  }
  return violations;
}

export function checkGoModStdlibOnly(repoRoot: string): ArchitectureViolation[] {
  const goModPath = path.join(repoRoot, "go.mod");
  if (!existsSync(goModPath)) {
    return [];
  }
  return evaluateGoModStdlibOnly("go.mod", readFileSync(goModPath, "utf8"));
}

export function checkFlatInternalServer(repoRoot: string): ArchitectureViolation[] {
  const serverDir = path.join(repoRoot, "internal", "server");
  if (!existsSync(serverDir)) {
    return [];
  }
  const violations: ArchitectureViolation[] = [];
  for (const file of walkFiles(serverDir, (p) => p.endsWith(".go"))) {
    const rel = relPath(repoRoot, file);
    const sub = rel.slice("internal/server/".length);
    if (sub.includes("/") && !sub.startsWith("webui/")) {
      violations.push({
        rule: "adr-0001-flat-server",
        location: rel,
        message:
          "Go file inside internal/server/ subdirectory violates docs/adr/0001-keep-internal-server-flat.md (only internal/server/webui is permitted)",
      });
    }
  }
  return violations;
}

export function evaluateWorkflowSecurityHygiene(
  location: string,
  source: string,
): ArchitectureViolation[] {
  const violations: ArchitectureViolation[] = [];
  try {
    Bun.YAML.parse(source);
  } catch (error) {
    violations.push({
      rule: "github-yaml-hygiene",
      location,
      message: `invalid YAML: ${error instanceof Error ? error.message : String(error)}`,
    });
    return violations;
  }

  const lines = source.split(/\r?\n/);
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i] ?? "";
    if (line.trim().startsWith("#")) {
      continue;
    }
    if (AUDIT_SWALLOW_RE.test(line)) {
      violations.push({
        rule: "ci-security-audit-strict",
        location: `${location}:${i + 1}`,
        message:
          "security audit command swallows failures with `|| true`; remove `|| true` so high-severity findings fail CI",
      });
    }
  }
  return violations;
}

export function evaluateShellHygiene(location: string, source: string): ArchitectureViolation[] {
  const violations: ArchitectureViolation[] = [];
  const lines = source.split(/\r?\n/);
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i] ?? "";
    if (line.trim().startsWith("#")) {
      continue;
    }
    if (PREDICTABLE_TMP_LOG_RE.test(line)) {
      violations.push({
        rule: "shell-temp-path-hygiene",
        location: `${location}:${i + 1}`,
        message: "predictable `/tmp/*.log` path; use `mktemp` or a private temp workdir instead",
      });
    }
  }
  return violations;
}

export function checkShellAndCiHygiene(repoRoot: string): ArchitectureViolation[] {
  const violations: ArchitectureViolation[] = [];

  const workflowDir = path.join(repoRoot, ".github", "workflows");
  for (const file of walkFiles(workflowDir, (p) => p.endsWith(".yml") || p.endsWith(".yaml"))) {
    const rel = relPath(repoRoot, file);
    const src = readFileSync(file, "utf8");
    violations.push(...evaluateWorkflowSecurityHygiene(rel, src));
    violations.push(...evaluateShellHygiene(rel, src));
  }

  const scriptsDir = path.join(repoRoot, "scripts");
  for (const file of walkFiles(scriptsDir, (p) => p.endsWith(".sh"))) {
    const rel = relPath(repoRoot, file);
    violations.push(...evaluateShellHygiene(rel, readFileSync(file, "utf8")));
    if (process.platform !== "win32") {
      const proc = Bun.spawnSync(["bash", "-n", file], { stderr: "pipe" });
      if (proc.exitCode !== 0) {
        const stderr = new TextDecoder().decode(proc.stderr).trim();
        violations.push({
          rule: "shell-syntax",
          location: rel,
          message: `bash -n failed: ${stderr || `exit ${proc.exitCode}`}`,
        });
      }
    }
  }

  const initScript = path.join(repoRoot, "scripts", "initramfs", "init");
  if (existsSync(initScript) && process.platform !== "win32") {
    const proc = Bun.spawnSync(["sh", "-n", initScript], { stderr: "pipe" });
    if (proc.exitCode !== 0) {
      const stderr = new TextDecoder().decode(proc.stderr).trim();
      violations.push({
        rule: "shell-syntax",
        location: "scripts/initramfs/init",
        message: `sh -n failed: ${stderr || `exit ${proc.exitCode}`}`,
      });
    }
  }

  return violations;
}

export function evaluateCommentAndSuppressionHygiene(
  location: string,
  source: string,
): ArchitectureViolation[] {
  const violations: ArchitectureViolation[] = [];
  const lines = source.split(/\r?\n/);
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i] ?? "";
    const markerMatch = COMMENT_MARKER_RE.exec(line);
    if (markerMatch) {
      const ctx = (markerMatch[2] ?? "").trim();
      if (ctx.length === 0) {
        violations.push({
          rule: "bare-todo-fixme",
          location: `${location}:${i + 1}`,
          message: `bare ${markerMatch[1]} without context; use ${markerMatch[1]}(#issue-or-context): <action>`,
        });
      }
    }
    if (SUPPRESSION_RE.test(line)) {
      violations.push({
        rule: "no-inline-suppression",
        location: `${location}:${i + 1}`,
        message:
          "inline linter/type suppression (`//nolint`, `@ts-ignore`, `@ts-expect-error`, `eslint-disable`) is banned; fix the root cause instead",
      });
    }
  }
  return violations;
}

export function checkCommentAndSuppressionHygiene(repoRoot: string): ArchitectureViolation[] {
  const violations: ArchitectureViolation[] = [];
  const goDirs = [path.join(repoRoot, "cmd"), path.join(repoRoot, "internal")];
  for (const dir of goDirs) {
    for (const file of walkFiles(dir, (p) => p.endsWith(".go"))) {
      violations.push(
        ...evaluateCommentAndSuppressionHygiene(
          relPath(repoRoot, file),
          readFileSync(file, "utf8"),
        ),
      );
    }
  }

  const tsDirs = [path.join(repoRoot, "webui", "src"), path.join(repoRoot, "scripts")];
  for (const dir of tsDirs) {
    for (const file of walkFiles(
      dir,
      (p) =>
        (p.endsWith(".ts") || p.endsWith(".tsx")) &&
        !p.endsWith(".test.ts") &&
        !p.endsWith(".test.tsx"),
      new Set(["checks", "node_modules", "dist"]),
    )) {
      violations.push(
        ...evaluateCommentAndSuppressionHygiene(
          relPath(repoRoot, file),
          readFileSync(file, "utf8"),
        ),
      );
    }
  }

  return violations;
}
