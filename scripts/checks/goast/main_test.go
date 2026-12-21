package main

import (
	"testing"
)

func hasRule(violations []Violation, rule string) bool {
	for _, v := range violations {
		if v.Rule == rule {
			return true
		}
	}
	return false
}

func TestASTConstantTimeToken(t *testing.T) {
	for _, bad := range []string{
		`if expectedToken == gotToken { return }`,
		`if gotToken != agentToken { return }`,
		"if (gotToken ==\n\tclusterToken) {\n\treturn\n}",
	} {
		v, err := CheckSource("test.go", bad)
		if err != nil {
			t.Fatalf("CheckSource(%q): %v", bad, err)
		}
		if !hasRule(v, "go-constant-time-token") {
			t.Fatalf("expected go-constant-time-token for %q, got %+v", bad, v)
		}
	}

	good := `
if expectedToken == "" || "" == agentToken { return }
_ = subtle.ConstantTimeCompare([]byte(got), []byte(expectedToken)) == 1
`
	v, err := CheckSource("test.go", good)
	if err != nil {
		t.Fatalf("CheckSource(good): %v", err)
	}
	if len(v) != 0 {
		t.Fatalf("expected 0 violations, got %+v", v)
	}
}

func TestASTBoundedFirewallCall(t *testing.T) {
	bad := `
_ = hostops.EnsureSMBFirewallRule(
	context.Background(),
)
`
	v, err := CheckSource("test.go", bad)
	if err != nil {
		t.Fatalf("CheckSource: %v", err)
	}
	if !hasRule(v, "go-bounded-firewall-cleanup") {
		t.Fatalf("expected go-bounded-firewall-cleanup, got %+v", v)
	}

	good := `
ctx, cancel := context.WithTimeout(context.Background(), time.Second)
defer cancel()
_ = hostops.EnsureSMBFirewallRule(ctx)
`
	v, err = CheckSource("test.go", good)
	if err != nil {
		t.Fatalf("CheckSource(good): %v", err)
	}
	if len(v) != 0 {
		t.Fatalf("expected 0 violations, got %+v", v)
	}
}

func TestASTUnlockedLockedSuffix(t *testing.T) {
	bad := `
q.mu.Unlock()
if needPostInstall {
	q.resolveClientPostInstallLocked(model, base, cfg)
}
`
	v, err := CheckSource("test.go", bad)
	if err != nil {
		t.Fatalf("CheckSource: %v", err)
	}
	if !hasRule(v, "go-unlocked-locked-suffix") {
		t.Fatalf("expected go-unlocked-locked-suffix, got %+v", v)
	}

	good := `
q.mu.Lock()
defer q.mu.Unlock()
q.snapshotObserversLocked()
if !ok {
	q.mu.Unlock()
	return
}
q.snapshotObserversLocked()
`
	v, err = CheckSource("test.go", good)
	if err != nil {
		t.Fatalf("CheckSource(good): %v", err)
	}
	if len(v) != 0 {
		t.Fatalf("expected 0 violations, got %+v", v)
	}
}

func TestASTSanitizeRelPathGuards(t *testing.T) {
	badEmpty := `
cleanRel, err := contract.SanitizeRelPath(rel)
if err != nil {
	return
}
`
	v, err := CheckSource("test.go", badEmpty)
	if err != nil {
		t.Fatalf("CheckSource: %v", err)
	}
	if !hasRule(v, "go-sanitize-relpath-empty-guard") {
		t.Fatalf("expected go-sanitize-relpath-empty-guard, got %+v", v)
	}

	badSplit := `
cleanRel, err := contract.SanitizeRelPath(rel)
if err != nil || cleanRel == "" {
	return
}
segs := strings.Split(cleanRel, "/")
_ = segs
`
	v, err = CheckSource("test.go", badSplit)
	if err != nil {
		t.Fatalf("CheckSource: %v", err)
	}
	if !hasRule(v, "go-sanitize-relpath-slash-split") {
		t.Fatalf("expected go-sanitize-relpath-slash-split, got %+v", v)
	}

	good := `
cleanRel, err := contract.SanitizeRelPath(rel)
if err != nil || cleanRel == "" {
	return
}
segs := strings.Split(filepath.ToSlash(cleanRel), "/")
_ = segs
`
	v, err = CheckSource("test.go", good)
	if err != nil {
		t.Fatalf("CheckSource(good): %v", err)
	}
	if len(v) != 0 {
		t.Fatalf("expected 0 violations, got %+v", v)
	}
}

func TestASTLegacyHookConstantsIgnoresCommentsAndStrings(t *testing.T) {
	bad := `m.Hook = HookRunOnce`
	v, err := CheckSource("test.go", bad)
	if err != nil {
		t.Fatalf("CheckSource: %v", err)
	}
	if !hasRule(v, "go-no-legacy-hook-constants") {
		t.Fatalf("expected go-no-legacy-hook-constants, got %+v", v)
	}

	good := `
// HookRunOnce is mentioned only in a comment and string literal
s := "HookSetupComplete"
_ = s
`
	v, err = CheckSource("test.go", good)
	if err != nil {
		t.Fatalf("CheckSource(good): %v", err)
	}
	if len(v) != 0 {
		t.Fatalf("expected 0 violations for comment/string mentions, got %+v", v)
	}
}
