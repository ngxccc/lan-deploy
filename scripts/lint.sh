#!/usr/bin/env bash
# scripts/lint.sh — Deterministic repo guardrails for lan-deploy.
# Enforces architecture invariants, Go concurrency/security hygiene, WebUI contract/a11y rules,
# and shell/CI hardening derived from real past regressions.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

FAIL=0
fail() {
  echo "[FAIL] $*" >&2
  FAIL=1
}

echo "==> [1/5] Checking go.mod zero-external-dependencies invariant..."
if grep -Eq '^[[:space:]]*require[[:space:]]' go.mod; then
  fail "go.mod: external Go dependency detected. lan-deploy must stay Go 1.19+ stdlib-only (CGO_ENABLED=0)."
fi

echo "==> [2/5] Checking ADR-0001 flat internal/server layout..."
while IFS= read -r gofile; do
  [[ -z "${gofile}" ]] && continue
  fail "${gofile}: Go file inside internal/server/ subdirectory violates docs/adr/0001-keep-internal-server-flat.md (only internal/server/webui is permitted)."
done < <(find internal/server -mindepth 2 -name '*.go' ! -path 'internal/server/webui/*' 2>/dev/null)

echo "==> [3/5] Checking shell scripts syntax & CI security hygiene..."
while IFS= read -r shfile; do
  [[ -z "${shfile}" ]] && continue
  if ! bash -n "${shfile}"; then
    fail "${shfile}: bash -n syntax error."
  fi
done < <(find scripts -name '*.sh' | sort)

if [[ -f scripts/initramfs/init ]]; then
  if ! sh -n scripts/initramfs/init; then
    fail "scripts/initramfs/init: POSIX sh -n syntax error."
  fi
fi

if [[ -d .github/workflows ]]; then
  if grep -rnE '(bun audit|govulncheck).*\|\|[[:space:]]*true' .github/workflows/; then
    fail ".github/workflows: security audit command swallows failures with '|| true'. Remove '|| true' so high-severity findings fail CI."
  fi
fi

if [[ -f scripts/vm-testbed/verify-transports.sh ]]; then
  if grep -nE 'tee[[:space:]]+/tmp/[a-zA-Z0-9_.-]+\.log' scripts/vm-testbed/verify-transports.sh; then
    fail "scripts/vm-testbed/verify-transports.sh: predictable /tmp/*.log path; use mktemp or SMB_WORK_DIR instead."
  fi
fi

echo "==> [4/5] Checking Go security, concurrency & contract hygiene..."
if ! python3 - << 'PYEOF'
import pathlib, re, sys

root = pathlib.Path(".")
errors = []

for path in sorted(root.rglob("*.go")):
    rel = path.as_posix()
    if rel.startswith("webui/") or rel.endswith("_test.go"):
        continue
    lines = path.read_text(encoding="utf-8").splitlines()
    for i, line in enumerate(lines, 1):
        stripped = line.strip()
        if stripped.startswith("//"):
            continue

        # 4a. Non-constant-time token comparison (exclude empty-string checks)
        if re.search(r'\b(expectedToken|agentToken|clusterToken)\s*[!=]=\s*(?!""\b)', stripped):
            errors.append(f"{rel}:{i}: direct token equality comparison; use subtle.ConstantTimeCompare instead.")

        # 4b. Unbounded RemoveWindowsFirewallRules(context.Background(), ...)
        if "RemoveWindowsFirewallRules(context.Background()" in stripped:
            errors.append(f"{rel}:{i}: RemoveWindowsFirewallRules called with unbounded context.Background(); wrap with context.WithTimeout.")

        # 4c. *Locked( called shortly after non-deferred .Unlock()
        if not stripped.startswith("defer ") and re.search(r'\.Unlock\(\)\s*$', stripped):
            for j in range(i, min(i + 5, len(lines))):
                nxt = lines[j].strip()
                if nxt.startswith("//"):
                    continue
                if re.search(r'\.Lock\(\)|\.RLock\(\)', nxt) or nxt.startswith(("func ", "return", "}")):
                    break
                m = re.search(r'\b(\w+Locked)\s*\(', nxt)
                if m:
                    errors.append(f"{rel}:{j+1}: {m.group(1)}() called after Unlock() at line {i}; rename without *Locked suffix or move inside lock.")

        # 4d. contract.SanitizeRelPath without empty-result guard
        m = re.search(r'(\w+),\s*err\s*:=\s*contract\.SanitizeRelPath\(', stripped)
        if m:
            var = m.group(1)
            window = "\n".join(lines[i:min(i + 4, len(lines))])
            if f'{var} == ""' not in window and f'len({var}) == 0' not in window:
                errors.append(f"{rel}:{i}: contract.SanitizeRelPath() returns (\"\", nil) for '.' / './' / ''; guard `err != nil || {var} == \"\"`.")

        # 4e. Duplicate HookRunOnce / HookSetupComplete constants
        if re.search(r'\b(HookRunOnce|HookSetupComplete)\b', stripped):
            errors.append(f"{rel}:{i}: legacy duplicate constant; use contract.PostInstallHookRunOnce / contract.PostInstallHookSetupComplete.")

if errors:
    for e in errors:
        print(f"[FAIL] {e}", file=sys.stderr)
    sys.exit(1)
PYEOF
then
  FAIL=1
fi

echo "==> [5/5] Checking WebUI contract, a11y & dead-prop hygiene..."
if ! python3 - << 'PYEOF'
import pathlib, re, sys

root = pathlib.Path("webui/src")
errors = []

if not root.exists():
    sys.exit(0)

# 5a. No Record<string, unknown> in webui/src/types/api.ts
api_ts = root / "types" / "api.ts"
if api_ts.exists():
    for i, line in enumerate(api_ts.read_text(encoding="utf-8").splitlines(), 1):
        if "Record<string, unknown>" in line:
            errors.append(f"webui/src/types/api.ts:{i}: untyped Record<string, unknown>; define a typed interface and add it to internal/contract/ts_parity_test.go.")

# 5b. No dead SSE "snapshot" listener in webui/src/app.tsx
app_tsx = root / "app.tsx"
if app_tsx.exists():
    for i, line in enumerate(app_tsx.read_text(encoding="utf-8").splitlines(), 1):
        if 'addEventListener("snapshot"' in line or "addEventListener('snapshot'" in line:
            errors.append(f"webui/src/app.tsx:{i}: dead SSE 'snapshot' listener; server sends snapshots on unnamed default 'message' frames.")

# 5c. Icon-only <Button size="icon..."> in app/views must expose aria-label, title, or sr-only text
def extract_jsx_open_tag(text: str, start: int) -> tuple[str, int]:
    depth = 0
    in_str = None
    i = start
    n = len(text)
    while i < n:
        ch = text[i]
        if in_str:
            if ch == "\\" and i + 1 < n:
                i += 2
                continue
            if ch == in_str:
                in_str = None
        else:
            if ch in ('"', "'", "`"):
                in_str = ch
            elif ch == "{":
                depth += 1
            elif ch == "}":
                depth = max(0, depth - 1)
            elif ch == ">" and depth == 0:
                return text[start:i + 1], i + 1
        i += 1
    return text[start:], n

for path in sorted(root.rglob("*.tsx")):
    rel = path.as_posix()
    if rel.startswith("webui/src/components/ui/"):
        continue
    text = path.read_text(encoding="utf-8")
    for m in re.finditer(r'<Button\b', text):
        tag, end = extract_jsx_open_tag(text, m.start())
        if re.search(r'size=["\']icon(?:-sm|-xs|-lg)?["\']', tag):
            tail = text[end:end + 200]
            if "aria-label=" not in tag and "title=" not in tag and "sr-only" not in tail:
                line_no = text[:m.start()].count("\n") + 1
                errors.append(f"{rel}:{line_no}: icon-only <Button> missing aria-label or title.")

# 5d. Every top-level prop declared in interface *Props in webui/src/views/pxe/*.tsx must be referenced in that file
pxe_dir = root / "views" / "pxe"
if pxe_dir.exists():
    for path in sorted(pxe_dir.glob("*.tsx")):
        text = path.read_text(encoding="utf-8")
        for m in re.finditer(r'interface\s+(\w+Props)\s*\{([^}]*)\}', text, re.DOTALL):
            iface_name = m.group(1)
            body = m.group(2)
            rest = text[:m.start()] + text[m.end():]
            for prop_m in re.finditer(r'^  ([a-zA-Z_]\w*)\??\s*:', body, re.MULTILINE):
                prop = prop_m.group(1)
                if not re.search(rf'\b{re.escape(prop)}\b', rest):
                    line_no = text[:m.start() + prop_m.start()].count("\n") + 1
                    errors.append(f"{path.as_posix()}:{line_no}: unused prop '{prop}' in {iface_name}; remove dead props and update callers.")

if errors:
    for e in errors:
        print(f"[FAIL] {e}", file=sys.stderr)
    sys.exit(1)
PYEOF
then
  FAIL=1
fi

if [[ "${FAIL}" -ne 0 ]]; then
  echo "Repo lint FAILED." >&2
  exit 1
fi
echo "All repo lint guardrails PASSED."
