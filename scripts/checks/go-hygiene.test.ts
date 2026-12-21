import { describe, expect, it } from "bun:test";
import { evaluateGoHygiene } from "./go-hygiene.ts";

describe("go hygiene guardrails", () => {
  it("rejects direct token comparison on either side and accepts subtle.ConstantTimeCompare", () => {
    const badLHS = 'if expectedToken == gotToken { return true }\n';
    expect(
      evaluateGoHygiene("internal/server/http_winagent.go", badLHS).some(
        (h) => h.rule === "go-constant-time-token",
      ),
    ).toBe(true);

    const badRHS = 'if gotToken == expectedToken { return true }\n';
    expect(
      evaluateGoHygiene("internal/server/http_winagent.go", badRHS).some(
        (h) => h.rule === "go-constant-time-token",
      ),
    ).toBe(true);

    const good = [
      'if expectedToken == "" || "" == agentToken { return false }',
      'return subtle.ConstantTimeCompare([]byte(got), []byte(expectedToken)) == 1',
    ].join("\n");
    expect(evaluateGoHygiene("internal/server/http_winagent.go", good)).toEqual([]);
  });

  it("rejects unbounded hostops firewall calls with context.Background()", () => {
    const badRemove = 'fwErr = hostops.RemoveWindowsFirewallRules(context.Background(), nil, rules)\n';
    expect(
      evaluateGoHygiene("internal/app/server.go", badRemove).some(
        (h) => h.rule === "go-bounded-firewall-cleanup",
      ),
    ).toBe(true);

    const badEnsure = 'fwErr = hostops.EnsureSMBFirewallRule(context.Background())\n';
    expect(
      evaluateGoHygiene("internal/server/queue.go", badEnsure).some(
        (h) => h.rule === "go-bounded-firewall-cleanup",
      ),
    ).toBe(true);

    const good = [
      "fwCtx, fwCancel := context.WithTimeout(context.Background(), 10*time.Second)",
      "fwErr = hostops.RemoveWindowsFirewallRules(fwCtx, nil, rules)",
      "fwErr = hostops.EnsureSMBFirewallRule(fwCtx)",
      "fwCancel()",
    ].join("\n");
    expect(evaluateGoHygiene("internal/app/server.go", good)).toEqual([]);
  });

  it("rejects *Locked() called immediately after non-deferred Unlock(), while allowing defer Unlock() and early-return unlocks", () => {
    const bad = [
      "q.mu.Unlock()",
      "if needPostInstall {",
      "  resp.Task.PostInstall = q.resolveClientPostInstallLocked(model, base, cfg)",
      "}",
    ].join("\n");
    const hits = evaluateGoHygiene("internal/server/queue_task.go", bad);
    expect(hits.some((h) => h.rule === "go-unlocked-locked-suffix")).toBe(true);

    const good = [
      "q.mu.Lock()",
      "defer q.mu.Unlock()",
      "q.snapshotObserversLocked()",
      "if !ok {",
      "  q.mu.Unlock()",
      "  return",
      "}",
      "q.snapshotObserversLocked()",
    ].join("\n");
    expect(evaluateGoHygiene("internal/server/queue.go", good)).toEqual([]);
  });

  it("requires empty-string guard after contract.SanitizeRelPath()", () => {
    const bad = [
      "cleanRel, err := contract.SanitizeRelPath(rel)",
      "if err != nil {",
      "  return err",
      "}",
    ].join("\n");
    const hits = evaluateGoHygiene("internal/postinstall/office365.go", bad);
    expect(hits.some((h) => h.rule === "go-sanitize-relpath-empty-guard")).toBe(true);

    const good = [
      "cleanRel, err := contract.SanitizeRelPath(trimmed)",
      'if err != nil || cleanRel == "" {',
      "  return err",
      "}",
    ].join("\n");
    expect(evaluateGoHygiene("internal/postinstall/office365.go", good)).toEqual([]);
  });

  it("rejects strings.Split(cleanRel, \"/\") without filepath.ToSlash after contract.SanitizeRelPath()", () => {
    const bad = [
      "cleanRel, err := contract.SanitizeRelPath(trimmed)",
      'if err != nil || cleanRel == "" { return err }',
      'segs := strings.Split(cleanRel, "/")',
    ].join("\n");
    const hits = evaluateGoHygiene("internal/postinstall/office365.go", bad);
    expect(hits.some((h) => h.rule === "go-sanitize-relpath-slash-split")).toBe(true);

    const good = [
      "cleanRel, err := contract.SanitizeRelPath(trimmed)",
      'if err != nil || cleanRel == "" { return err }',
      'segs := strings.Split(filepath.ToSlash(cleanRel), "/")',
    ].join("\n");
    expect(evaluateGoHygiene("internal/postinstall/office365.go", good)).toEqual([]);
  });

  it("rejects legacy HookRunOnce / HookSetupComplete duplicate constants", () => {
    const bad = 'm.Hook = HookRunOnce\n';
    const hits = evaluateGoHygiene("internal/contract/postinstall.go", bad);
    expect(hits.some((h) => h.rule === "go-no-legacy-hook-constants")).toBe(true);

    const good = 'm.Hook = PostInstallHookRunOnce\n';
    expect(evaluateGoHygiene("internal/contract/postinstall.go", good)).toEqual([]);
  });
});
