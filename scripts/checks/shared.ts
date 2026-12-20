import { existsSync, readdirSync } from "node:fs";
import path from "node:path";

export interface ArchitectureViolation {
  readonly rule: string;
  readonly location: string;
  readonly message: string;
}

export function relPath(repoRoot: string, fullPath: string): string {
  return path.relative(repoRoot, fullPath).replaceAll("\\", "/");
}

export function walkFiles(
  dir: string,
  predicate: (filePath: string) => boolean,
  skipDirNames?: ReadonlySet<string>,
): string[] {
  if (!existsSync(dir)) {
    return [];
  }
  const results: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    if (entry.isDirectory() && skipDirNames?.has(entry.name)) {
      continue;
    }
    const fullPath = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      results.push(...walkFiles(fullPath, predicate, skipDirNames));
    } else if (entry.isFile() && predicate(fullPath)) {
      results.push(fullPath);
    }
  }
  return results.toSorted();
}

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
