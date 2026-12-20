import { readFileSync } from "node:fs";
import path from "node:path";
import { type ArchitectureViolation, relPath, walkFiles } from "./shared.ts";

const DIRECT_TOKEN_COMPARE_RE = /\b(expectedToken|agentToken|clusterToken)\s*[!=]=\s*(?!\s*"")\S/;
const UNLOCK_LINE_RE = /\.Unlock\(\)\s*$/;
const LOCK_OR_BOUNDARY_RE = /\.Lock\(\)|\.RLock\(\)/;
const LOCKED_CALL_RE = /\b(\w+Locked)\s*\(/;
const SANITIZE_REL_CALL_RE = /(\w+),\s*err\s*:=\s*contract\.SanitizeRelPath\(/;
const LEGACY_HOOK_CONST_RE = /\b(HookRunOnce|HookSetupComplete)\b/;

export function evaluateGoHygiene(location: string, source: string): ArchitectureViolation[] {
  const violations: ArchitectureViolation[] = [];
  const lines = source.split(/\r?\n/);

  for (let i = 0; i < lines.length; i += 1) {
    const lineNum = i + 1;
    const stripped = (lines[i] ?? "").trim();
    if (stripped.startsWith("//")) {
      continue;
    }

    if (DIRECT_TOKEN_COMPARE_RE.test(stripped)) {
      violations.push({
        rule: "go-constant-time-token",
        location: `${location}:${lineNum}`,
        message: "direct token equality comparison; use `subtle.ConstantTimeCompare` instead",
      });
    }

    if (stripped.includes("RemoveWindowsFirewallRules(context.Background()")) {
      violations.push({
        rule: "go-bounded-firewall-cleanup",
        location: `${location}:${lineNum}`,
        message:
          "`RemoveWindowsFirewallRules` called with unbounded `context.Background()`; wrap with `context.WithTimeout`",
      });
    }

    if (!stripped.startsWith("defer ") && UNLOCK_LINE_RE.test(stripped)) {
      for (let j = i + 1; j < Math.min(i + 5, lines.length); j += 1) {
        const nxt = (lines[j] ?? "").trim();
        if (nxt.startsWith("//")) {
          continue;
        }
        if (
          LOCK_OR_BOUNDARY_RE.test(nxt) ||
          nxt.startsWith("func ") ||
          nxt.startsWith("return") ||
          nxt.startsWith("}")
        ) {
          break;
        }
        const m = LOCKED_CALL_RE.exec(nxt);
        if (m) {
          violations.push({
            rule: "go-unlocked-locked-suffix",
            location: `${location}:${j + 1}`,
            message: `${m[1]}() called after Unlock() at line ${lineNum}; rename without *Locked suffix or move inside lock`,
          });
        }
      }
    }

    const sanitizeMatch = SANITIZE_REL_CALL_RE.exec(stripped);
    if (sanitizeMatch) {
      const varName = sanitizeMatch[1];
      const window = lines.slice(i + 1, Math.min(i + 5, lines.length)).join("\n");
      if (
        varName &&
        !window.includes(`${varName} == ""`) &&
        !window.includes(`len(${varName}) == 0`)
      ) {
        violations.push({
          rule: "go-sanitize-relpath-empty-guard",
          location: `${location}:${lineNum}`,
          message: `contract.SanitizeRelPath() returns ("", nil) for "." / "./" / ""; guard \`err != nil || ${varName} == ""\``,
        });
      }
      if (varName) {
        const splitWindow = lines.slice(i + 1, Math.min(i + 20, lines.length));
        for (let k = 0; k < splitWindow.length; k += 1) {
          const splitLine = (splitWindow[k] ?? "").trim();
          if (splitLine.includes(`strings.Split(${varName}, "/")`)) {
            violations.push({
              rule: "go-sanitize-relpath-slash-split",
              location: `${location}:${i + 2 + k}`,
              message: `contract.SanitizeRelPath() returns OS-native filepath.Join() separators (backslashes on Windows); use \`strings.Split(filepath.ToSlash(${varName}), "/")\``,
            });
          }
        }
      }
    }

    if (LEGACY_HOOK_CONST_RE.test(stripped)) {
      violations.push({
        rule: "go-no-legacy-hook-constants",
        location: `${location}:${lineNum}`,
        message:
          "legacy duplicate constant; use `contract.PostInstallHookRunOnce` / `contract.PostInstallHookSetupComplete`",
      });
    }
  }

  return violations;
}

export function checkGoHygiene(repoRoot: string): ArchitectureViolation[] {
  const internalDir = path.join(repoRoot, "internal");
  const violations: ArchitectureViolation[] = [];
  for (const file of walkFiles(
    internalDir,
    (p) => p.endsWith(".go") && !p.endsWith("_test.go"),
    new Set(["webui"]),
  )) {
    violations.push(...evaluateGoHygiene(relPath(repoRoot, file), readFileSync(file, "utf8")));
  }
  return violations;
}
