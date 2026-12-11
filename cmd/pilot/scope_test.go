package main

import (
	"go/ast"
	"testing"
)

func TestScopedProjectPath(t *testing.T) {
	const path = "/home/user/myproject"
	tests := []struct {
		scope string
		want  string
	}{
		{"project", path},
		{"all", ""},
		{"", path},
	}
	for _, tt := range tests {
		got := scopedProjectPath(tt.scope, path)
		if got != tt.want {
			t.Errorf("scopedProjectPath(%q, %q) = %q, want %q", tt.scope, path, got, tt.want)
		}
	}
}

// dashboardProjectPathArgs returns the argument of every SetDashboardProjectPath
// call in body.
func dashboardProjectPathArgs(body *ast.BlockStmt) []ast.Expr {
	var args []ast.Expr
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SetDashboardProjectPath" && len(call.Args) == 1 {
			args = append(args, call.Args[0])
		}
		return true
	})
	return args
}

// isScopedProjectPathCall reports whether expr is
// scopedProjectPath(dashboardScope, projectPath).
func isScopedProjectPathCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 2 {
		return false
	}
	fn, ok := call.Fun.(*ast.Ident)
	if !ok || fn.Name != "scopedProjectPath" {
		return false
	}
	scope, ok := call.Args[0].(*ast.Ident)
	return ok && scope.Name == "dashboardScope"
}

// TestDashboardScopeBothModes is GH-7004: both start sites (gateway mode in
// newStartCmd, polling mode in runPollingMode) give their gateway server the
// path that scopedProjectPath maps from --dashboard-scope. Before the fix,
// polling mode always passed the project path, so the value "all" had no
// effect there.
//
// mutation pin: give the gateway server of polling mode the project path with no call of the scope function -> this test fails
func TestDashboardScopeBothModes(t *testing.T) {
	const path = "/home/user/myproject"
	sites := []string{"newStartCmd", "runPollingMode"}
	scopes := []struct {
		scope string
		want  string
	}{
		{"all", ""},
		{"project", path},
		{"", path},
	}

	for _, site := range sites {
		t.Run(site, func(t *testing.T) {
			args := dashboardProjectPathArgs(mainGoFunc(t, site))
			if len(args) == 0 {
				t.Fatalf("%s never calls SetDashboardProjectPath", site)
			}
			for i, arg := range args {
				if !isScopedProjectPathCall(arg) {
					t.Errorf("%s: SetDashboardProjectPath call %d does not pass scopedProjectPath(dashboardScope, ...): --dashboard-scope has no effect in this start mode", site, i)
				}
			}
			for _, sc := range scopes {
				if got := scopedProjectPath(sc.scope, path); got != sc.want {
					t.Errorf("%s: scope %q gives path %q, want %q", site, sc.scope, got, sc.want)
				}
			}
		})
	}
}
