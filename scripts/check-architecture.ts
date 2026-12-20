#!/usr/bin/env bun
import path from "node:path";
import {
  checkIconButtonAccessibility,
  checkNoDeadSseSnapshotListener,
  checkNoUntypedApiRecords,
  checkNoUnusedPxeComponentProps,
} from "./checks/frontend-hygiene.ts";
import { checkGoHygiene } from "./checks/go-hygiene.ts";
import {
  checkCommentAndSuppressionHygiene,
  checkFlatInternalServer,
  checkGoModStdlibOnly,
  checkShellAndCiHygiene,
} from "./checks/repo-hygiene.ts";
import type { ArchitectureViolation } from "./checks/shared.ts";

const REPO_ROOT = path.resolve(import.meta.dir, "..");

const ARCHITECTURE_CHECKS: readonly ((repoRoot: string) => ArchitectureViolation[])[] = [
  checkGoModStdlibOnly,
  checkFlatInternalServer,
  checkShellAndCiHygiene,
  checkCommentAndSuppressionHygiene,
  checkGoHygiene,
  checkNoUntypedApiRecords,
  checkNoDeadSseSnapshotListener,
  checkIconButtonAccessibility,
  checkNoUnusedPxeComponentProps,
];

export function runAllArchitectureChecks(repoRoot: string): ArchitectureViolation[] {
  return ARCHITECTURE_CHECKS.flatMap((check) => check(repoRoot));
}

if (import.meta.main) {
  const violations = runAllArchitectureChecks(REPO_ROOT);
  if (violations.length > 0) {
    console.error(`❌ Architecture guardrails failed (${violations.length} violation(s)):`);
    for (const v of violations) {
      console.error(`  [${v.rule}] ${v.location}: ${v.message}`);
    }
    process.exit(1);
  }
  console.log(`✓ Architecture guardrails passed (${ARCHITECTURE_CHECKS.length} rules verified).`);
}
