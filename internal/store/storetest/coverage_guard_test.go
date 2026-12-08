package storetest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mr-karan/logchef/internal/store"
)

// uncoveredStoreOpsAllowlist records StoreOps methods that predate this guard
// and do not yet have a direct call or method-value reference in
// internal/store/storetest/*.go.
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

	referenced := storetestReferencedMethods(t)

	var uncovered []string
	for name := range opsMethods {
		if referenced[name] {
			continue
		}
		if _, ok := uncoveredStoreOpsAllowlist[name]; !ok {
			uncovered = append(uncovered, name)
		}
	}
	slices.Sort(uncovered)
	for _, name := range uncovered {
		t.Errorf("StoreOps.%s is not exercised in internal/store/storetest/*.go: add a SQLite+Postgres conformance test for it", name)
	}

	var stale, nowCovered []string
	for name := range uncoveredStoreOpsAllowlist {
		if !opsMethods[name] {
			stale = append(stale, name)
			continue
		}
		if referenced[name] {
			nowCovered = append(nowCovered, name)
		}
	}
	slices.Sort(stale)
	for _, name := range stale {
		t.Errorf("uncoveredStoreOpsAllowlist contains %q which is no longer on store.StoreOps: delete it", name)
	}
	slices.Sort(nowCovered)
	for _, name := range nowCovered {
		t.Errorf("StoreOps.%s is now exercised in internal/store/storetest/*.go: delete it from uncoveredStoreOpsAllowlist", name)
	}
}

func storetestReferencedMethods(t *testing.T) map[string]bool {
	t.Helper()

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read storetest dir: %v", err)
	}

	fset := token.NewFileSet()
	referenced := make(map[string]bool)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				referenced[sel.Sel.Name] = true
			}
			return true
		})
	}
	return referenced
}
