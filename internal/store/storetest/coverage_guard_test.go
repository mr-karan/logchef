package storetest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mr-karan/logchef/internal/store"
)

const storeImportPath = "github.com/mr-karan/logchef/internal/store"

// uncoveredStoreOpsAllowlist records StoreOps methods that predate this guard
// and are not yet invoked from a registered shared storetest entry point.
//
// New StoreOps methods must be exercised in storetest instead of being added
// here. When a listed method gains a storetest call, the guard fails until it
// is deleted from this allowlist so conformance coverage can only increase.
var uncoveredStoreOpsAllowlist = map[string]string{
	"CompleteExportJob":               "pre-existing gap (export job lifecycle)",
	"DeleteAlertInstances":            "pre-existing gap (alert instances cleanup)",
	"DeleteClaimedJob":                "pre-existing gap (indirectly exercised via jobs.Runner)",
	"DeleteExpiredExportJobs":         "pre-existing gap (export job cleanup)",
	"DeleteUserSessions":              "pre-existing gap (session invalidation)",
	"EnqueueDelivery":                 "pre-existing gap (indirectly exercised via notify)",
	"FailExportJob":                   "pre-existing gap (export job lifecycle)",
	"GetUserForUpdate":                "pre-existing gap (row lock)",
	"HoldJob":                         "pre-existing gap (indirectly exercised via jobs.Runner)",
	"ListAPITokensForUser":            "pre-existing gap (token listing)",
	"ListAlertsForUser":               "pre-existing gap (alert listing)",
	"ListAllSavedQueries":             "pre-existing gap (saved query listing)",
	"ListCollectionMembers":           "pre-existing gap (collection membership listing)",
	"ListExpiredExportJobPaths":       "pre-existing gap (export job cleanup)",
	"ListManagedSources":              "pre-existing gap (provisioning)",
	"ListSavedQueriesForUser":         "pre-existing gap (saved query listing)",
	"ListSavedQueriesForUserBySource": "pre-existing gap (saved query listing)",
	"ListServiceAccounts":             "pre-existing gap (user listing)",
	"ListSourcesForUser":              "pre-existing gap (source listing)",
	"ListUsersForProvisioning":        "pre-existing gap (provisioning)",
	"PruneExpiredQueryShares":         "pre-existing gap (query share cleanup)",
	"ReleaseJob":                      "pre-existing gap (indirectly exercised via jobs.Runner)",
	"RemoveTeamMember":                "pre-existing gap (team membership)",
	"RemoveTeamSource":                "pre-existing gap (team sources)",
	"SetSourceManaged":                "pre-existing gap (provisioning)",
	"UpdateAPITokenLastUsed":          "pre-existing gap (token metadata)",
	"UpdateCollection":                "pre-existing gap (collection update)",
	"UpdateExportJobRunning":          "pre-existing gap (export job lifecycle)",
	"UpdateTeamMemberRole":            "pre-existing gap (team membership)",
}

func TestEveryStoreOpsMethodIsCoveredInStoretest(t *testing.T) {
	opsType := reflect.TypeFor[store.StoreOps]()
	opsMethods := make(map[string]bool, opsType.NumMethod())
	for m := range opsType.Methods() {
		opsMethods[m.Name] = true
	}

	invoked := storetestInvokedStoreOpsMethods(t, opsMethods)

	var uncovered []string
	for name := range opsMethods {
		if invoked[name] {
			continue
		}
		if _, ok := uncoveredStoreOpsAllowlist[name]; !ok {
			uncovered = append(uncovered, name)
		}
	}
	slices.Sort(uncovered)
	for _, name := range uncovered {
		t.Errorf("StoreOps.%s is not invoked from a registered shared storetest entry point: add a SQLite+Postgres conformance test for it", name)
	}

	var stale, nowCovered []string
	for name := range uncoveredStoreOpsAllowlist {
		if !opsMethods[name] {
			stale = append(stale, name)
			continue
		}
		if invoked[name] {
			nowCovered = append(nowCovered, name)
		}
	}
	slices.Sort(stale)
	for _, name := range stale {
		t.Errorf("uncoveredStoreOpsAllowlist contains %q which is no longer on store.StoreOps: delete it", name)
	}
	slices.Sort(nowCovered)
	for _, name := range nowCovered {
		t.Errorf("StoreOps.%s is now invoked in internal/store/storetest/*.go: delete it from uncoveredStoreOpsAllowlist", name)
	}
}

// storetestInvokedStoreOpsMethods type-checks the build-matched non-test files
// of package storetest (from `go list`, honouring build tags and platform
// suffixes) and collects StoreOps methods that are actually invoked on a store
// interface receiver within functions/methods/tables reachable from exported
// Run*/Check* conformance entry points.
func storetestInvokedStoreOpsMethods(t *testing.T, opsMethods map[string]bool) map[string]bool {
	t.Helper()

	fset := token.NewFileSet()
	goFiles, imp := loadPackageBuildInfo(t, fset)
	files := parsePackageFiles(t, fset, goFiles)

	info := &types.Info{
		Types:      make(map[ast.Expr]types.TypeAndValue),
		Defs:       make(map[*ast.Ident]types.Object),
		Uses:       make(map[*ast.Ident]types.Object),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
	}
	conf := types.Config{Importer: imp}
	pkg, err := conf.Check("storetest", fset, files, info)
	if err != nil {
		t.Fatalf("type-check internal/store/storetest: %v", err)
	}

	funcDecls := make(map[types.Object]*ast.FuncDecl)
	varSpecs := make(map[types.Object]*ast.ValueSpec)
	var roots []ast.Node
	for _, file := range files {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				if obj := info.Defs[d.Name]; obj != nil {
					funcDecls[obj] = d
				}
				if d.Recv == nil && (strings.HasPrefix(d.Name.Name, "Run") || strings.HasPrefix(d.Name.Name, "Check")) {
					roots = append(roots, d.Body)
				}
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, name := range vs.Names {
						if obj := info.Defs[name]; obj != nil {
							varSpecs[obj] = vs
						}
					}
				}
			}
		}
	}
	if len(roots) == 0 {
		t.Fatal("found no exported Run*/Check* entry points in internal/store/storetest")
	}

	// Traverse package-local functions, helper methods, and package-level var
	// tables (e.g. forUpdateKinds) reachable from exported Run*/Check* entry points.
	reachable := make(map[ast.Node]bool, len(roots))
	queue := slices.Clone(roots)
	for _, r := range roots {
		reachable[r] = true
	}
	enqueueObj := func(obj types.Object) {
		if obj == nil || obj.Pkg() != pkg {
			return
		}
		if fn, ok := funcDecls[obj]; ok && !reachable[fn.Body] {
			reachable[fn.Body] = true
			queue = append(queue, fn.Body)
		}
		if vs, ok := varSpecs[obj]; ok && !reachable[vs] {
			reachable[vs] = true
			queue = append(queue, vs)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		ast.Inspect(cur, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.Ident:
				enqueueObj(info.Uses[node])
			case *ast.SelectorExpr:
				if sel, ok := info.Selections[node]; ok {
					enqueueObj(sel.Obj())
				}
			}
			return true
		})
	}

	// Collect all struct fields, variables, and container variables whose
	// function values are actually invoked in reachable code.
	targets := collectInvokedFuncTargets(reachable, info)

	invoked := make(map[string]bool)
	for node := range reachable {
		localClosures := collectLocalClosures(node, info)
		collectInvokedStoreMethods(node, info, opsMethods, funcDecls, localClosures, targets, invoked)
	}
	return invoked
}

type invokedFuncTargets struct {
	structFields map[types.Object]bool
	vars         map[types.Object]bool
	containers   map[types.Object]bool
}

func collectInvokedFuncTargets(reachable map[ast.Node]bool, info *types.Info) invokedFuncTargets {
	t := invokedFuncTargets{
		structFields: make(map[types.Object]bool),
		vars:         make(map[types.Object]bool),
		containers:   make(map[types.Object]bool),
	}

	// Pass 1: record directly invoked variables (`fn(...)`), struct fields
	// (`tc.run(...)`), and indexed containers (`fns[i](...)`).
	for node := range reachable {
		ast.Inspect(node, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				if obj := info.Uses[fun]; obj != nil {
					t.vars[obj] = true
				}
			case *ast.SelectorExpr:
				if sel, ok := info.Selections[fun]; ok && sel.Kind() == types.FieldVal {
					t.structFields[sel.Obj()] = true
				}
			case *ast.IndexExpr:
				if id, ok := fun.X.(*ast.Ident); ok {
					if obj := info.Uses[id]; obj != nil {
						t.containers[obj] = true
					}
				}
			}
			return true
		})
	}

	// Pass 2: if a range loop's value variable is invoked (`for _, fn := range fns { fn(...) }`),
	// mark the ranged container as invoked.
	for node := range reachable {
		ast.Inspect(node, func(n ast.Node) bool {
			rng, ok := n.(*ast.RangeStmt)
			if !ok || rng.Value == nil {
				return true
			}
			valID, ok := rng.Value.(*ast.Ident)
			if !ok {
				return true
			}
			valObj := info.Defs[valID]
			if valObj == nil {
				valObj = info.Uses[valID]
			}
			if valObj == nil || !t.vars[valObj] {
				return true
			}
			if xID, ok := rng.X.(*ast.Ident); ok {
				if obj := info.Uses[xID]; obj != nil {
					t.containers[obj] = true
				}
			}
			return true
		})
	}

	return t
}

func collectInvokedStoreMethods(
	root ast.Node,
	info *types.Info,
	opsMethods map[string]bool,
	funcDecls map[types.Object]*ast.FuncDecl,
	localClosures map[types.Object]*ast.FuncLit,
	targets invokedFuncTargets,
	invoked map[string]bool,
) {
	ast.Inspect(root, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			// Case 1: direct invocation s.Method(...)
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && isStoreOpsMethodVal(sel, info, opsMethods) {
				invoked[sel.Sel.Name] = true
			}
			// Case 2: method value passed to a helper that calls that parameter
			for argIdx, arg := range node.Args {
				sel, ok := arg.(*ast.SelectorExpr)
				if !ok || !isStoreOpsMethodVal(sel, info, opsMethods) {
					continue
				}
				if calleeCallsParam(node.Fun, argIdx, info, funcDecls, localClosures) {
					invoked[sel.Sel.Name] = true
				}
			}

		case *ast.CompositeLit:
			// Case 3: method value stored in a struct field that is invoked (`tc.run(...)`).
			typ := info.Types[node].Type
			if typ == nil {
				return true
			}
			if ptr, ok := types.Unalias(typ).(*types.Pointer); ok {
				typ = ptr.Elem()
			}
			st, isStruct := typ.Underlying().(*types.Struct)
			if !isStruct {
				return true
			}
			for i, elt := range node.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					sel, ok := kv.Value.(*ast.SelectorExpr)
					if !ok || !isStoreOpsMethodVal(sel, info, opsMethods) {
						continue
					}
					if keyID, ok := kv.Key.(*ast.Ident); ok {
						if obj := info.Uses[keyID]; obj != nil && targets.structFields[obj] {
							invoked[sel.Sel.Name] = true
						}
					}
				} else if i < st.NumFields() {
					sel, ok := elt.(*ast.SelectorExpr)
					if ok && isStoreOpsMethodVal(sel, info, opsMethods) && targets.structFields[st.Field(i)] {
						invoked[sel.Sel.Name] = true
					}
				}
			}

		case *ast.AssignStmt:
			if len(node.Lhs) != len(node.Rhs) {
				return true
			}
			for i := range node.Lhs {
				recordAssignedMethodValue(node.Lhs[i], node.Rhs[i], info, opsMethods, targets, invoked)
			}

		case *ast.ValueSpec:
			if len(node.Names) != len(node.Values) {
				return true
			}
			for i := range node.Names {
				recordAssignedMethodValue(node.Names[i], node.Values[i], info, opsMethods, targets, invoked)
			}
		}
		return true
	})
}

func recordAssignedMethodValue(
	lhs, rhs ast.Expr,
	info *types.Info,
	opsMethods map[string]bool,
	targets invokedFuncTargets,
	invoked map[string]bool,
) {
	// Direct method value assignment: `fn := s.Method` or `tc.run = s.Method`.
	if sel, ok := rhs.(*ast.SelectorExpr); ok && isStoreOpsMethodVal(sel, info, opsMethods) {
		switch target := lhs.(type) {
		case *ast.Ident:
			if target.Name == "_" {
				return
			}
			obj := info.Defs[target]
			if obj == nil {
				obj = info.Uses[target]
			}
			if obj != nil && targets.vars[obj] {
				invoked[sel.Sel.Name] = true
			}
		case *ast.SelectorExpr:
			if lhsSel, ok := info.Selections[target]; ok && lhsSel.Kind() == types.FieldVal && targets.structFields[lhsSel.Obj()] {
				invoked[sel.Sel.Name] = true
			}
		}
		return
	}

	// Slice/array/map literal of bound store methods assigned to an invoked container:
	// e.g. `fns := []func(...){s.Method}; for _, fn := range fns { fn(...) }`.
	lit, ok := rhs.(*ast.CompositeLit)
	if !ok {
		return
	}
	id, ok := lhs.(*ast.Ident)
	if !ok || id.Name == "_" {
		return
	}
	obj := info.Defs[id]
	if obj == nil {
		obj = info.Uses[id]
	}
	if obj == nil || !targets.containers[obj] {
		return
	}
	for _, elt := range lit.Elts {
		val := elt
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			val = kv.Value
		}
		if sel, ok := val.(*ast.SelectorExpr); ok && isStoreOpsMethodVal(sel, info, opsMethods) {
			invoked[sel.Sel.Name] = true
		}
	}
}

func parsePackageFiles(t *testing.T, fset *token.FileSet, goFiles []string) []*ast.File {
	t.Helper()
	files := make([]*ast.File, 0, len(goFiles))
	for _, name := range goFiles {
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, file)
	}
	return files
}

func isStoreOpsMethodVal(sel *ast.SelectorExpr, info *types.Info, opsMethods map[string]bool) bool {
	if !opsMethods[sel.Sel.Name] {
		return false
	}
	selection, ok := info.Selections[sel]
	if !ok || selection.Kind() != types.MethodVal {
		return false
	}
	return isStoreInterfaceType(selection.Recv())
}

func isStoreInterfaceType(typ types.Type) bool {
	if typ == nil {
		return false
	}
	named, ok := types.Unalias(typ).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	if named.Obj().Pkg().Path() != storeImportPath {
		return false
	}
	_, isIface := named.Underlying().(*types.Interface)
	return isIface
}

func collectLocalClosures(root ast.Node, info *types.Info) map[types.Object]*ast.FuncLit {
	closures := make(map[types.Object]*ast.FuncLit)
	ast.Inspect(root, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return true
		}
		for i := range assign.Lhs {
			id, okL := assign.Lhs[i].(*ast.Ident)
			lit, okR := assign.Rhs[i].(*ast.FuncLit)
			if !okL || !okR {
				continue
			}
			if obj := info.Defs[id]; obj != nil {
				closures[obj] = lit
			} else if obj := info.Uses[id]; obj != nil {
				closures[obj] = lit
			}
		}
		return true
	})
	return closures
}

func calleeCallsParam(
	fun ast.Expr,
	argIdx int,
	info *types.Info,
	funcDecls map[types.Object]*ast.FuncDecl,
	localClosures map[types.Object]*ast.FuncLit,
) bool {
	var params *ast.FieldList
	var body *ast.BlockStmt
	switch f := fun.(type) {
	case *ast.Ident:
		obj := info.Uses[f]
		if obj == nil {
			return false
		}
		if decl, ok := funcDecls[obj]; ok {
			params, body = decl.Type.Params, decl.Body
		} else if lit, ok := localClosures[obj]; ok {
			params, body = lit.Type.Params, lit.Body
		}
	case *ast.FuncLit:
		params, body = f.Type.Params, f.Body
	}
	if params == nil || body == nil {
		return false
	}

	paramObj := nthParamObject(params, argIdx, info)
	if paramObj == nil {
		return false
	}

	called := false
	ast.Inspect(body, func(n ast.Node) bool {
		if called {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && info.Uses[id] == paramObj {
			called = true
			return false
		}
		return true
	})
	return called
}

func nthParamObject(params *ast.FieldList, targetIdx int, info *types.Info) types.Object {
	idx := 0
	for _, field := range params.List {
		if len(field.Names) == 0 {
			idx++
			continue
		}
		for _, name := range field.Names {
			if idx == targetIdx {
				return info.Defs[name]
			}
			idx++
		}
	}
	return nil
}

// loadPackageBuildInfo runs `go list -export -json -deps .` to obtain both the
// current build's GoFiles (respecting build tags and platform suffixes) and
// compiled export data for `go/types` without adding external dependencies.
func loadPackageBuildInfo(t *testing.T, fset *token.FileSet) ([]string, types.Importer) {
	t.Helper()

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	cmd := exec.Command("go", "list", "-export", "-json", "-deps", ".")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -export -json -deps .: %v", err)
	}

	var goFiles []string
	exportFiles := make(map[string]string)
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg struct {
			Dir        string   `json:"Dir"`
			ImportPath string   `json:"ImportPath"`
			Export     string   `json:"Export"`
			GoFiles    []string `json:"GoFiles"`
		}
		if err := dec.Decode(&pkg); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatalf("decode go list output: %v", err)
		}
		if pkg.Dir == wd {
			goFiles = pkg.GoFiles
		}
		if pkg.ImportPath != "" && pkg.Export != "" {
			exportFiles[pkg.ImportPath] = pkg.Export
		}
	}
	if len(goFiles) == 0 {
		t.Fatal("go list returned no GoFiles for internal/store/storetest")
	}

	lookup := func(path string) (io.ReadCloser, error) {
		exportPath, ok := exportFiles[path]
		if !ok {
			return nil, fmt.Errorf("no export file for package %q", path)
		}
		return os.Open(exportPath)
	}
	return goFiles, importer.ForCompiler(fset, "gc", lookup)
}
