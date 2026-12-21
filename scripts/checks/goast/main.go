package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Violation matches the JSON shape consumed by scripts/checks/go-hygiene.ts.
type Violation struct {
	Rule     string `json:"rule"`
	Location string `json:"location"`
	Message  string `json:"message"`
}

var (
	tokenIdentifiers = map[string]bool{
		"expectedToken": true,
		"agentToken":    true,
		"clusterToken":  true,
	}
	legacyHookConstants = map[string]bool{
		"HookRunOnce":       true,
		"HookSetupComplete": true,
	}
)

func main() {
	rootDir := flag.String("root", "", "Repository root to scan cmd/ and internal/ non-test Go files")
	useStdin := flag.Bool("stdin", false, "Read a single Go source snippet or file from stdin")
	virtualFile := flag.String("file", "snippet.go", "Virtual location label when using -stdin")
	flag.Parse()

	var (
		violations []Violation
		err        error
	)

	switch {
	case *useStdin:
		raw, readErr := io.ReadAll(os.Stdin)
		if readErr != nil {
			fmt.Fprintf(os.Stderr, "read stdin: %v\n", readErr)
			os.Exit(1)
		}
		violations, err = CheckSource(*virtualFile, string(raw))
	case *rootDir != "":
		violations, err = CheckRepo(*rootDir)
	default:
		fmt.Fprintln(os.Stderr, "usage: goast -root <repo> | -stdin [-file <path>]")
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "goast error: %v\n", err)
		os.Exit(1)
	}
	if violations == nil {
		violations = []Violation{}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(violations); err != nil {
		fmt.Fprintf(os.Stderr, "encode json: %v\n", err)
		os.Exit(1)
	}
}

// CheckRepo scans all non-test Go files under cmd/ and internal/ (excluding internal/server/webui).
func CheckRepo(repoRoot string) ([]Violation, error) {
	var files []string
	for _, sub := range []string{"cmd", "internal"} {
		base := filepath.Join(repoRoot, sub)
		if _, err := os.Stat(base); err != nil {
			continue
		}
		walkErr := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "webui" || d.Name() == "node_modules" || d.Name() == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(d.Name(), ".go") && !strings.HasSuffix(d.Name(), "_test.go") {
				files = append(files, p)
			}
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
	}
	sort.Strings(files)

	var all []Violation
	for _, f := range files {
		rel, err := filepath.Rel(repoRoot, f)
		if err != nil {
			rel = f
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		v, err := CheckSource(filepath.ToSlash(rel), string(raw))
		if err != nil {
			return nil, err
		}
		all = append(all, v...)
	}
	return all, nil
}

// CheckSource parses Go source (full file or statement snippet for unit tests) and runs all AST checks.
func CheckSource(location, source string) ([]Violation, error) {
	fset := token.NewFileSet()
	lineOffset := 0
	file, err := parser.ParseFile(fset, location, source, 0)
	if err != nil {
		// Support bare statement snippets in unit tests by wrapping in a dummy function.
		wrapped := "package p\nfunc _() {\n" + source + "\n}\n"
		lineOffset = 2
		fset = token.NewFileSet()
		file, err = parser.ParseFile(fset, location, wrapped, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", location, err)
		}
	}

	lineOf := func(pos token.Pos) int {
		ln := fset.Position(pos).Line - lineOffset
		if ln < 1 {
			return 1
		}
		return ln
	}

	var violations []Violation
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.BinaryExpr:
			if node.Op == token.EQL || node.Op == token.NEQ {
				if isDirectTokenCompare(node) {
					violations = append(violations, Violation{
						Rule:     "go-constant-time-token",
						Location: fmt.Sprintf("%s:%d", location, lineOf(node.Pos())),
						Message:  "direct token equality comparison; use `subtle.ConstantTimeCompare` instead",
					})
				}
			}

		case *ast.CallExpr:
			if isUnboundedFirewallCall(node) {
				violations = append(violations, Violation{
					Rule:     "go-bounded-firewall-cleanup",
					Location: fmt.Sprintf("%s:%d", location, lineOf(node.Pos())),
					Message:  "hostops firewall call uses unbounded `context.Background()`; wrap with `context.WithTimeout`",
				})
			}

		case *ast.Ident:
			if legacyHookConstants[node.Name] {
				violations = append(violations, Violation{
					Rule:     "go-no-legacy-hook-constants",
					Location: fmt.Sprintf("%s:%d", location, lineOf(node.Pos())),
					Message:  "legacy duplicate constant; use `contract.PostInstallHookRunOnce` / `contract.PostInstallHookSetupComplete`",
				})
			}

		case *ast.BlockStmt:
			violations = append(violations, checkBlockUnlockAndSanitize(node, location, lineOf)...)
		}
		return true
	})

	return violations, nil
}

func isEmptyStringLit(expr ast.Expr) bool {
	lit, ok := expr.(*ast.BasicLit)
	return ok && lit.Kind == token.STRING && (lit.Value == `""` || lit.Value == "``")
}

func isTokenIdent(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && tokenIdentifiers[id.Name]
}

func isDirectTokenCompare(b *ast.BinaryExpr) bool {
	if isTokenIdent(b.X) && !isEmptyStringLit(b.Y) {
		return true
	}
	if isTokenIdent(b.Y) && !isEmptyStringLit(b.X) {
		return true
	}
	return false
}

func isSelectorCall(call *ast.CallExpr, pkgName, funcName string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkgName && sel.Sel.Name == funcName
}

func isUnboundedFirewallCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Name != "hostops" || !strings.Contains(sel.Sel.Name, "Firewall") {
		return false
	}
	for _, arg := range call.Args {
		if argCall, ok := arg.(*ast.CallExpr); ok && isSelectorCall(argCall, "context", "Background") {
			return true
		}
	}
	return false
}

func isDirectUnlockStmt(stmt ast.Stmt) bool {
	exprStmt, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := exprStmt.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "Unlock" || sel.Sel.Name == "RUnlock") && len(call.Args) == 0
}

func stmtAcquiresLockOrReturns(stmt ast.Stmt) bool {
	if _, ok := stmt.(*ast.ReturnStmt); ok {
		return true
	}
	found := false
	ast.Inspect(stmt, func(n ast.Node) bool {
		if found {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Lock" || sel.Sel.Name == "RLock") {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func findLockedCalls(node ast.Node) []*ast.CallExpr {
	var hits []*ast.CallExpr
	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			if strings.HasSuffix(fn.Sel.Name, "Locked") {
				hits = append(hits, call)
			}
		case *ast.Ident:
			if strings.HasSuffix(fn.Name, "Locked") {
				hits = append(hits, call)
			}
		}
		return true
	})
	return hits
}

func calledName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fn.Sel.Name
	case *ast.Ident:
		return fn.Name
	default:
		return "unknownLocked"
	}
}

func sanitizeRelPathVar(stmt ast.Stmt) string {
	assign, ok := stmt.(*ast.AssignStmt)
	if !ok || len(assign.Lhs) < 1 || len(assign.Rhs) != 1 {
		return ""
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	if !ok || !isSelectorCall(call, "contract", "SanitizeRelPath") {
		return ""
	}
	id, ok := assign.Lhs[0].(*ast.Ident)
	if !ok || id.Name == "_" {
		return ""
	}
	return id.Name
}

func hasEmptyStringGuard(stmts []ast.Stmt, varName string) bool {
	found := false
	for _, st := range stmts {
		ast.Inspect(st, func(n ast.Node) bool {
			if found {
				return false
			}
			b, ok := n.(*ast.BinaryExpr)
			if !ok || (b.Op != token.EQL && b.Op != token.NEQ) {
				return true
			}
			// varName == "" / "" == varName
			if id, ok := b.X.(*ast.Ident); ok && id.Name == varName && isEmptyStringLit(b.Y) {
				found = true
				return false
			}
			if id, ok := b.Y.(*ast.Ident); ok && id.Name == varName && isEmptyStringLit(b.X) {
				found = true
				return false
			}
			// len(varName) == 0
			if isLenOf(b.X, varName) && isZeroLit(b.Y) {
				found = true
				return false
			}
			if isLenOf(b.Y, varName) && isZeroLit(b.X) {
				found = true
				return false
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

func isLenOf(expr ast.Expr, varName string) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	fn, ok := call.Fun.(*ast.Ident)
	if !ok || fn.Name != "len" {
		return false
	}
	arg, ok := call.Args[0].(*ast.Ident)
	return ok && arg.Name == varName
}

func isZeroLit(expr ast.Expr) bool {
	lit, ok := expr.(*ast.BasicLit)
	return ok && lit.Kind == token.INT && lit.Value == "0"
}

func isRawSlashSplit(call *ast.CallExpr, varName string) bool {
	if !isSelectorCall(call, "strings", "Split") || len(call.Args) != 2 {
		return false
	}
	arg0, ok := call.Args[0].(*ast.Ident)
	if !ok || arg0.Name != varName {
		return false
	}
	lit, ok := call.Args[1].(*ast.BasicLit)
	return ok && lit.Kind == token.STRING && lit.Value == `"/"`
}

func checkBlockUnlockAndSanitize(block *ast.BlockStmt, location string, lineOf func(token.Pos) int) []Violation {
	var violations []Violation
	stmts := block.List

	for i, stmt := range stmts {
		// Rule: go-unlocked-locked-suffix
		if isDirectUnlockStmt(stmt) {
			unlockLine := lineOf(stmt.Pos())
			for j := i + 1; j < len(stmts); j++ {
				nxt := stmts[j]
				if stmtAcquiresLockOrReturns(nxt) {
					break
				}
				for _, call := range findLockedCalls(nxt) {
					violations = append(violations, Violation{
						Rule:     "go-unlocked-locked-suffix",
						Location: fmt.Sprintf("%s:%d", location, lineOf(call.Pos())),
						Message:  fmt.Sprintf("%s() called after Unlock() at line %d; rename without *Locked suffix or move inside lock", calledName(call), unlockLine),
					})
				}
			}
		}

		// Rules: go-sanitize-relpath-empty-guard & go-sanitize-relpath-slash-split
		if varName := sanitizeRelPathVar(stmt); varName != "" {
			after := stmts[i+1:]
			guardWindow := after
			if len(guardWindow) > 3 {
				guardWindow = guardWindow[:3]
			}
			if !hasEmptyStringGuard(guardWindow, varName) {
				violations = append(violations, Violation{
					Rule:     "go-sanitize-relpath-empty-guard",
					Location: fmt.Sprintf("%s:%d", location, lineOf(stmt.Pos())),
					Message:  fmt.Sprintf(`contract.SanitizeRelPath() returns ("", nil) for "." / "./" / ""; guard `+"`err != nil || %s == \"\"`", varName),
				})
			}
			for _, st := range after {
				ast.Inspect(st, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok && isRawSlashSplit(call, varName) {
						violations = append(violations, Violation{
							Rule:     "go-sanitize-relpath-slash-split",
							Location: fmt.Sprintf("%s:%d", location, lineOf(call.Pos())),
							Message:  fmt.Sprintf(`contract.SanitizeRelPath() returns OS-native filepath.Join() separators (backslashes on Windows); use `+"`strings.Split(filepath.ToSlash(%s), \"/\")`", varName),
						})
					}
					return true
				})
			}
		}
	}

	return violations
}
