package db

import (
	"fmt"
	"go/types"
	"os"
	"reflect"
	"sort"
	"testing"

	"golang.org/x/tools/go/packages"
)

// querierAllowlist names Querier methods that are deliberately uncalled,
// method -> reason. It must stay empty unless a reason is written here; an
// entry whose method is gone from Querier, or is now called, fails the test.
var querierAllowlist = map[string]string{}

// TestQuerierMethodsUsed fails, naming the method, when a method of the
// Querier interface (every sqlc query, since emit_interface is on) has no
// caller outside internal/db. Test files do not count as callers.
func TestQuerierMethodsUsed(t *testing.T) {
	dbPath := reflect.TypeOf(Queries{}).PkgPath()
	findings := unusedQuerierMethods("../..", []string{"./..."}, dbPath, querierAllowlist)
	for _, f := range findings {
		t.Error(f)
	}
}

func TestQuerierAllowlistEmpty(t *testing.T) {
	if len(querierAllowlist) != 0 {
		t.Fatalf("querierAllowlist must be empty, has %d entries", len(querierAllowlist))
	}
}

// unusedQuerierMethods type-checks the packages matching patterns in the
// module at dir and returns one line per problem: a package that does not
// type-check, a Querier method with no caller outside the db package, or a
// stale allowlist entry. Findings are sorted.
//
// A selector is a caller only when its receiver is typed from the db package
// (a *Queries, a Querier, a struct embedding Queries: the method's own package
// is the db package) or when it is a method of an interface that *Queries
// implements. A same-named method on any other type is not a caller.
func unusedQuerierMethods(dir string, patterns []string, dbPath string, allow map[string]string) []string {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
			packages.NeedImports | packages.NeedDeps | packages.NeedTypes |
			packages.NeedSyntax | packages.NeedTypesInfo,
		Dir:   dir,
		Tests: false,
		Env:   append(os.Environ(), "GOWORK=off"),
	}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		return []string{fmt.Sprintf("problem: load %v: %v", patterns, err)}
	}

	var problems []string
	var dbPkg *types.Package
	for _, p := range pkgs {
		for _, e := range p.Errors {
			problems = append(problems, fmt.Sprintf("problem: %s: %v", p.PkgPath, e))
		}
		if p.PkgPath == dbPath {
			dbPkg = p.Types
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return problems
	}
	if dbPkg == nil {
		return []string{fmt.Sprintf("problem: package %s not among %v", dbPath, patterns)}
	}

	querierObj, _ := dbPkg.Scope().Lookup("Querier").(*types.TypeName)
	queriesObj, _ := dbPkg.Scope().Lookup("Queries").(*types.TypeName)
	if querierObj == nil || queriesObj == nil {
		return []string{fmt.Sprintf("problem: %s has no Querier interface or Queries type", dbPath)}
	}
	querier, ok := querierObj.Type().Underlying().(*types.Interface)
	if !ok {
		return []string{fmt.Sprintf("problem: %s.Querier is not an interface", dbPath)}
	}
	queriesPtr := types.NewPointer(queriesObj.Type())

	methods := map[string]bool{}
	for i := 0; i < querier.NumMethods(); i++ {
		methods[querier.Method(i).Name()] = false
	}

	for _, p := range pkgs {
		if p.PkgPath == dbPath {
			continue
		}
		for _, sel := range p.TypesInfo.Selections {
			fn, ok := sel.Obj().(*types.Func)
			if !ok {
				continue
			}
			if _, isQuery := methods[fn.Name()]; !isQuery {
				continue
			}
			if fn.Pkg() == dbPkg || callsViaQueriesInterface(sel, fn, queriesPtr) {
				methods[fn.Name()] = true
			}
		}
	}

	var out []string
	for name, used := range methods {
		if _, allowed := allow[name]; allowed {
			if used {
				out = append(out, fmt.Sprintf("stale allowlist entry %s: now has a caller", name))
			}
			continue
		}
		if !used {
			out = append(out, fmt.Sprintf("Querier method %s has no caller outside %s", name, dbPath))
		}
	}
	for name := range allow {
		if _, ok := methods[name]; !ok {
			out = append(out, fmt.Sprintf("stale allowlist entry %s: not a Querier method", name))
		}
	}
	sort.Strings(out)
	return out
}

// callsViaQueriesInterface reports whether sel selects a method of an
// interface that *Queries implements, so the call lands on Queries.
func callsViaQueriesInterface(sel *types.Selection, fn *types.Func, queriesPtr types.Type) bool {
	candidates := []types.Type{sel.Recv()}
	if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
		candidates = append(candidates, sig.Recv().Type())
	}
	for _, c := range candidates {
		if iface, ok := c.Underlying().(*types.Interface); ok && types.Implements(queriesPtr, iface) {
			return true
		}
	}
	return false
}

func TestUnusedQuerierMethodsFixtures(t *testing.T) {
	const dbPath = "example.com/querierfixture/db"
	dir := "testdata/querierfixture"
	allowed := map[string]string{"Allowed": "fixture: deliberately uncalled"}

	tests := []struct {
		name     string
		patterns []string
		allow    map[string]string
		want     []string
	}{
		{
			name:     "reports same-name wrapper, handler interface and test-only use; spares the rest",
			patterns: []string{"./db", "./app"},
			allow:    nil,
			want: []string{
				"Querier method Allowed has no caller outside " + dbPath,
				"Querier method HandlerOnly has no caller outside " + dbPath,
				"Querier method SameName has no caller outside " + dbPath,
				"Querier method TestOnly has no caller outside " + dbPath,
			},
		},
		{
			name:     "allowlisted unused method is suppressed",
			patterns: []string{"./db", "./app"},
			allow:    allowed,
			want: []string{
				"Querier method HandlerOnly has no caller outside " + dbPath,
				"Querier method SameName has no caller outside " + dbPath,
				"Querier method TestOnly has no caller outside " + dbPath,
			},
		},
		{
			name:     "stale allowlist entries are reported by name",
			patterns: []string{"./db", "./app"},
			allow:    map[string]string{"Gone": "x", "Direct": "x", "Allowed": "x", "TestOnly": "x", "HandlerOnly": "x", "SameName": "x"},
			want: []string{
				"stale allowlist entry Direct: now has a caller",
				"stale allowlist entry Gone: not a Querier method",
			},
		},
		{
			name:     "a package with a type error yields a problem line",
			patterns: []string{"./db", "./broken"},
			want:     []string{"problem: example.com/querierfixture/broken: "},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := unusedQuerierMethods(dir, tc.patterns, dbPath, tc.allow)
			if len(got) != len(tc.want) {
				t.Fatalf("got %q, want prefixes %q", got, tc.want)
			}
			for i := range got {
				if !hasPrefix(got[i], tc.want[i]) {
					t.Errorf("finding %d = %q, want prefix %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}
