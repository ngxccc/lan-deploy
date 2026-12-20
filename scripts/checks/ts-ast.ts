import { createRequire } from "node:module";
import path from "node:path";
import type * as TS from "typescript";

const require = createRequire(import.meta.url);
const webuiTsPath = path.resolve(import.meta.dir, "../../webui/node_modules/typescript");

function loadTypeScript(): typeof TS {
  try {
    return require(webuiTsPath) as typeof TS;
  } catch {
    return require("typescript") as typeof TS;
  }
}

export const ts: typeof TS = loadTypeScript();

const MAX_TS_CACHE_ENTRIES = 512;
const TS_PARSE_CACHE = new Map<string, TS.SourceFile>();

export function parseTsSource(filePath: string, source: string): TS.SourceFile {
  const lower = filePath.toLowerCase();
  const scriptKind =
    lower.endsWith(".tsx") || lower.endsWith(".jsx")
      ? ts.ScriptKind.TSX
      : lower.endsWith(".js") || lower.endsWith(".mjs") || lower.endsWith(".cjs")
        ? ts.ScriptKind.JS
        : ts.ScriptKind.TS;
  const cacheKey = `${scriptKind}:${source}`;
  const cached = TS_PARSE_CACHE.get(cacheKey);
  if (cached) {
    return cached;
  }
  const sf = ts.createSourceFile(filePath, source, ts.ScriptTarget.Latest, true, scriptKind);
  if (TS_PARSE_CACHE.size >= MAX_TS_CACHE_ENTRIES) {
    TS_PARSE_CACHE.clear();
  }
  TS_PARSE_CACHE.set(cacheKey, sf);
  return sf;
}

export function lineOf(sf: TS.SourceFile, node: TS.Node): number {
  return sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
}

export function walkTsAst(node: TS.Node, visitor: (node: TS.Node) => boolean | void): void {
  if (visitor(node) === false) {
    return;
  }
  ts.forEachChild(node, (child) => {
    walkTsAst(child, visitor);
  });
}
