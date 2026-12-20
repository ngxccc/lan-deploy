import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import type * as TS from "typescript";
import { type ArchitectureViolation, relPath, walkFiles } from "./shared.ts";
import { lineOf, parseTsSource, ts, walkTsAst } from "./ts-ast.ts";

const ICON_BUTTON_SIZE_RE = /^icon(?:-sm|-xs|-lg)?$/;

export function evaluateNoUntypedApiRecords(
  location: string,
  source: string,
): ArchitectureViolation[] {
  const sf = parseTsSource(location, source);
  const violations: ArchitectureViolation[] = [];
  walkTsAst(sf, (node) => {
    if (!ts.isTypeReferenceNode(node)) {
      return;
    }
    if (node.typeName.getText(sf) !== "Record") {
      return;
    }
    const args = node.typeArguments;
    if (
      args &&
      args.length === 2 &&
      args[0]?.kind === ts.SyntaxKind.StringKeyword &&
      args[1]?.kind === ts.SyntaxKind.UnknownKeyword
    ) {
      violations.push({
        rule: "webui-no-untyped-api-record",
        location: `${location}:${lineOf(sf, node)}`,
        message:
          "untyped `Record<string, unknown>` in API types; define a typed interface and add it to `internal/contract/ts_parity_test.go`",
      });
    }
  });
  return violations;
}

export function checkNoUntypedApiRecords(repoRoot: string): ArchitectureViolation[] {
  const apiTs = path.join(repoRoot, "webui", "src", "types", "api.ts");
  if (!existsSync(apiTs)) {
    return [];
  }
  return evaluateNoUntypedApiRecords("webui/src/types/api.ts", readFileSync(apiTs, "utf8"));
}

export function evaluateNoDeadSseSnapshotListener(
  location: string,
  source: string,
): ArchitectureViolation[] {
  const sf = parseTsSource(location, source);
  const violations: ArchitectureViolation[] = [];
  walkTsAst(sf, (node) => {
    if (!ts.isCallExpression(node)) {
      return;
    }
    if (
      ts.isPropertyAccessExpression(node.expression) &&
      node.expression.name.text === "addEventListener" &&
      node.arguments.length >= 1
    ) {
      const first = node.arguments[0];
      if (first && ts.isStringLiteral(first) && first.text === "snapshot") {
        violations.push({
          rule: "webui-no-dead-sse-snapshot",
          location: `${location}:${lineOf(sf, node)}`,
          message:
            'dead SSE `"snapshot"` listener; server sends snapshots on unnamed default `"message"` frames',
        });
      }
    }
  });
  return violations;
}

export function checkNoDeadSseSnapshotListener(repoRoot: string): ArchitectureViolation[] {
  const appTsx = path.join(repoRoot, "webui", "src", "app.tsx");
  if (!existsSync(appTsx)) {
    return [];
  }
  return evaluateNoDeadSseSnapshotListener("webui/src/app.tsx", readFileSync(appTsx, "utf8"));
}

function getJsxAttrStringValue(attr: TS.JsxAttribute): string | null {
  if (!attr.initializer) {
    return null;
  }
  if (ts.isStringLiteral(attr.initializer)) {
    return attr.initializer.text;
  }
  if (
    ts.isJsxExpression(attr.initializer) &&
    attr.initializer.expression &&
    ts.isStringLiteral(attr.initializer.expression)
  ) {
    return attr.initializer.expression.text;
  }
  return null;
}

export function evaluateIconButtonAccessibility(
  location: string,
  source: string,
): ArchitectureViolation[] {
  const sf = parseTsSource(location, source);
  const violations: ArchitectureViolation[] = [];

  walkTsAst(sf, (node) => {
    let opening: TS.JsxOpeningLikeElement | null = null;
    let elementText = "";

    if (ts.isJsxElement(node)) {
      opening = node.openingElement;
      elementText = node.getText(sf);
    } else if (ts.isJsxSelfClosingElement(node)) {
      opening = node;
      elementText = node.getText(sf);
    }
    if (!opening || opening.tagName.getText(sf) !== "Button") {
      return;
    }

    let isIconSize = false;
    let hasAccessibleName = false;
    for (const prop of opening.attributes.properties) {
      if (!ts.isJsxAttribute(prop)) {
        continue;
      }
      const name = prop.name.getText(sf);
      if (name === "size") {
        const val = getJsxAttrStringValue(prop);
        if (val && ICON_BUTTON_SIZE_RE.test(val)) {
          isIconSize = true;
        }
      } else if (name === "aria-label" || name === "aria-labelledby" || name === "title") {
        hasAccessibleName = true;
      }
    }

    if (isIconSize && !hasAccessibleName && !elementText.includes("sr-only")) {
      violations.push({
        rule: "webui-icon-button-a11y",
        location: `${location}:${lineOf(sf, opening)}`,
        message: "icon-only `<Button>` missing `aria-label`, `title`, or `sr-only` text",
      });
    }
  });

  return violations;
}

export function checkIconButtonAccessibility(repoRoot: string): ArchitectureViolation[] {
  const webuiSrc = path.join(repoRoot, "webui", "src");
  const violations: ArchitectureViolation[] = [];
  for (const file of walkFiles(webuiSrc, (p) => p.endsWith(".tsx"))) {
    const rel = relPath(repoRoot, file);
    if (rel.startsWith("webui/src/components/ui/")) {
      continue;
    }
    violations.push(...evaluateIconButtonAccessibility(rel, readFileSync(file, "utf8")));
  }
  return violations;
}

export function evaluateNoUnusedComponentProps(
  location: string,
  source: string,
): ArchitectureViolation[] {
  const sf = parseTsSource(location, source);
  const violations: ArchitectureViolation[] = [];

  for (const stmt of sf.statements) {
    if (!ts.isInterfaceDeclaration(stmt) || !stmt.name.text.endsWith("Props")) {
      continue;
    }
    const ifaceName = stmt.name.text;
    const ifaceStart = stmt.getStart(sf);
    const ifaceEnd = stmt.getEnd();

    const referencedIds = new Set<string>();
    walkTsAst(sf, (node) => {
      if (node.getStart(sf) >= ifaceStart && node.getEnd() <= ifaceEnd) {
        return false;
      }
      if (ts.isIdentifier(node)) {
        referencedIds.add(node.text);
      }
    });

    for (const member of stmt.members) {
      if (!ts.isPropertySignature(member) || !member.name) {
        continue;
      }
      const propName = ts.isIdentifier(member.name)
        ? member.name.text
        : ts.isStringLiteral(member.name)
          ? member.name.text
          : null;
      if (propName && !referencedIds.has(propName)) {
        violations.push({
          rule: "webui-no-unused-props",
          location: `${location}:${lineOf(sf, member)}`,
          message: `unused prop \`${propName}\` in \`${ifaceName}\`; remove dead props and update callers`,
        });
      }
    }
  }

  return violations;
}

export function checkNoUnusedPxeComponentProps(repoRoot: string): ArchitectureViolation[] {
  const pxeDir = path.join(repoRoot, "webui", "src", "views", "pxe");
  const violations: ArchitectureViolation[] = [];
  for (const file of walkFiles(pxeDir, (p) => p.endsWith(".tsx"))) {
    violations.push(
      ...evaluateNoUnusedComponentProps(relPath(repoRoot, file), readFileSync(file, "utf8")),
    );
  }
  return violations;
}
