import { describe, expect, it } from "bun:test";
import { evaluateGoHygiene } from "./go-hygiene.ts";

describe("go hygiene guardrails", () => {
  it("rejects direct token comparison and accepts subtle.ConstantTimeCompare", () => {
    const bad = 'if expectedToken == gotToken { return true }\n';
    const hits = evaluateGoHygiene("internal/server/http_winagent.go", bad);
    expect(hits.some((h) => h.rule === "go-constant-time-token")).toBe(true);

    const good = [
      'if expectedToken == "" { return false }',
      'return subtle.ConstantTimeCompare([]byte(got), []byte(expectedToken)) == 1',
    ].join("\n");
    expect(evaluateGoHygiene("internal/server/http_winagent.go", good)).toEqual([]);
  });

  it("rejects unbounded RemoveWindowsFirewallRules(context.Background())", () => {
    const bad = 'fwErr = hostops.RemoveWindowsFirewallRules(context.Background(), nil, rules)\n';
    const hits = evaluateGoHygiene("internal/app/server.go", bad);
    expect(hits.some((h) => h.rule === "go-bounded-firewall-cleanup")).toBe(true);

    const good = [
      "fwCtx, fwCancel := context.WithTimeout(context.Background(), 10*time.Second)",
      "fwErr = hostops.RemoveWindowsFirewallRules(fwCtx, nil, rules)",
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
