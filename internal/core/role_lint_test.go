package core

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// roleComparisonAllowlist lists every non-test location in internal/core and
// internal/server permitted to compare a `.Role` selector directly against
// UserRoleAdmin (or "admin"). Every other authorization check must accept an
// access.Principal and call p.RequireGlobalAdmin() == nil so delegated
// credentials (OAuth, Ask Chef, scheduled reports) never inherit admin bypass.
type roleAllowEntry struct {
	relPath string // slash-separated path relative to internal/
	funcSet map[string]bool
	reason  string
}

var roleComparisonAllowlist = []roleAllowEntry{
	{
		relPath: "core/access/access.go",
		funcSet: map[string]bool{"RequireGlobalAdmin": true},
		reason:  "canonical principal global-admin check that refuses delegated methods first",
	},
	{
		relPath: "core/users.go",
		funcSet: nil, // file-wide: role validation, last-active-admin guard, and bootstrap admin setup
		reason:  "user role validation, last-active-admin invariants, and admin bootstrap",
	},
	{
		relPath: "server/middleware.go",
		funcSet: map[string]bool{"requireAdmin": true},
		reason:  "HTTP middleware that explicitly refuses auth_method==oauth before checking user.Role",
	},
}

func isAllowedRoleComparison(relPath, funcName string) (int, bool) {
	for i, entry := range roleComparisonAllowlist {
		if entry.relPath != relPath {
			continue
		}
		if entry.funcSet == nil || entry.funcSet[funcName] {
			return i, true
		}
	}
	return -1, false
}

func isRoleSelector(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel != nil && sel.Sel.Name == "Role"
}

func isAdminRoleConst(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name == "UserRoleAdmin"
	case *ast.SelectorExpr:
		return e.Sel != nil && e.Sel.Name == "UserRoleAdmin"
	case *ast.BasicLit:
		return e.Kind == token.STRING && e.Value == `"admin"`
	default:
		return false
	}
}

func findDisallowedRoleChecks(fset *token.FileSet, relPath string, file *ast.File, matchedAllow []bool) []string {
	var violations []string
	var curFunc string

	checkExpr := func(pos token.Pos, desc string) {
		if idx, ok := isAllowedRoleComparison(relPath, curFunc); ok {
			if matchedAllow != nil {
				matchedAllow[idx] = true
			}
			return
		}
		p := fset.Position(pos)
		violations = append(violations, fmt.Sprintf("%s:%d (%s): disallowed .Role admin comparison (%s); use access.Principal.RequireGlobalAdmin() == nil", relPath, p.Line, curFunc, desc))
	}

	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		if n == nil {
			return
		}
		switch node := n.(type) {
		case *ast.FuncDecl:
			prev := curFunc
			curFunc = node.Name.Name
			ast.Inspect(node.Body, func(child ast.Node) bool {
				switch c := child.(type) {
				case *ast.BinaryExpr:
					if c.Op == token.EQL || c.Op == token.NEQ {
						if (isRoleSelector(c.X) && isAdminRoleConst(c.Y)) || (isAdminRoleConst(c.X) && isRoleSelector(c.Y)) {
							checkExpr(c.Pos(), c.Op.String())
						}
					}
				case *ast.SwitchStmt:
					if isRoleSelector(c.Tag) && c.Body != nil {
						for _, stmt := range c.Body.List {
							cc, ok := stmt.(*ast.CaseClause)
							if !ok {
								continue
							}
							for _, expr := range cc.List {
								if isAdminRoleConst(expr) {
									checkExpr(expr.Pos(), "switch case")
								}
							}
						}
					}
				}
				return true
			})
			curFunc = prev
		default:
			ast.Inspect(n, func(child ast.Node) bool {
				if child == n {
					return true
				}
				if fd, ok := child.(*ast.FuncDecl); ok {
					walk(fd)
					return false
				}
				return true
			})
		}
	}

	for _, decl := range file.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok {
			walk(fd)
		}
	}
	return violations
}

// TestNoRawAdminRoleChecks enforces RFC 0012 S1 across internal/core and
// internal/server: no non-test file may compare `.Role` against UserRoleAdmin
// outside roleComparisonAllowlist.
func TestNoRawAdminRoleChecks(t *testing.T) {
	t.Parallel()
	internalRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("resolve internal dir: %v", err)
	}
	fset := token.NewFileSet()
	matchedAllow := make([]bool, len(roleComparisonAllowlist))
	scanned := 0

	for _, sub := range []string{"core", "server"} {
		dir := filepath.Join(internalRoot, sub)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(internalRoot, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			parsed, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return fmt.Errorf("parse %s: %w", rel, err)
			}
			scanned++
			for _, v := range findDisallowedRoleChecks(fset, rel, parsed, matchedAllow) {
				t.Error(v)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if scanned == 0 {
		t.Fatal("scanned 0 Go files")
	}
	for i, entry := range roleComparisonAllowlist {
		if !matchedAllow[i] {
			t.Errorf("allowlist entry %s (%v) matched no .Role comparison; remove stale entry", entry.relPath, entry.funcSet)
		}
	}
}

func TestRoleLintCatchesViolations(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		relPath string
		src     string
		wantHit bool
	}{
		{
			name:    "direct equality in core",
			relPath: "core/alerts.go",
			src:     `package core; func f(u any) bool { return u.Role == models.UserRoleAdmin }`,
			wantHit: true,
		},
		{
			name:    "reversed inequality in server",
			relPath: "server/alert_handlers.go",
			src:     `package server; func f(u any) bool { return models.UserRoleAdmin != u.Role }`,
			wantHit: true,
		},
		{
			name:    "switch on role",
			relPath: "core/dashboards.go",
			src:     `package core; func f(u any) bool { switch u.Role { case models.UserRoleAdmin: return true }; return false }`,
			wantHit: true,
		},
		{
			name:    "other function in middleware.go is rejected",
			relPath: "server/middleware.go",
			src:     `package server; func other(u any) bool { return u.Role == models.UserRoleAdmin }`,
			wantHit: true,
		},
		{
			name:    "requireAdmin in middleware.go is allowlisted",
			relPath: "server/middleware.go",
			src:     `package server; func (s *Server) requireAdmin(u any) bool { return u.Role != models.UserRoleAdmin }`,
			wantHit: false,
		},
		{
			name:    "team role comparison is not flagged",
			relPath: "core/teams.go",
			src:     `package core; func f(m any) bool { return m.Role == models.TeamRoleAdmin }`,
			wantHit: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, tc.relPath, tc.src, 0)
			if err != nil {
				t.Fatalf("parse snippet: %v", err)
			}
			got := findDisallowedRoleChecks(fset, tc.relPath, file, nil)
			if tc.wantHit && len(got) == 0 {
				t.Errorf("expected violation for %s, got none", tc.src)
			}
			if !tc.wantHit && len(got) > 0 {
				t.Errorf("unexpected violation for %s: %v", tc.src, got)
			}
		})
	}
}
