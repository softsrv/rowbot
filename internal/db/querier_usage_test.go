package db

import (
	"fmt"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// querierAllowlist names Querier methods that are deliberately uncalled,
// method -> reason. It must stay empty unless a reason is written here; an
// entry whose method is gone from Querier, or is now called, fails the test.
var querierAllowlist = map[string]string{}

// TestQuerierMethodsUsed fails, naming the method, when a method of the
// Querier interface (every sqlc query, since emit_interface is on) has no
// caller outside internal/db, or when a "-- name:" query under the queries
// path of db/sqlc.yaml is missing from Querier (or the reverse): generated
// code that was not regenerated from its SQL. Test files do not count as
// callers.
func TestQuerierMethodsUsed(t *testing.T) {
	dbPath := reflect.TypeOf(Queries{}).PkgPath()
	findings := unusedQuerierMethods("../..", []string{"./..."}, dbPath, "db/sqlc.yaml", querierAllowlist)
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
// type-check, a SQL query (read from the queries path of the sqlc config at
// sqlcConfig, relative to dir unless absolute) absent from Querier or a
// Querier method no SQL query names, a Querier method with no caller outside
// the db package, or a stale allowlist entry. Findings are sorted.
//
// A selector is a caller only by the receiver at the call site: following
// the selection's embedding path from sel.Recv() to the type that holds the
// method, that type must be Queries (or *Queries), or an interface that
// *Queries implements itself (Querier, or one such as middleware.UserFetcher).
// The method's declaring interface or package never decides it, so a
// same-named method on another type, or a call through an interface that
// embeds a db-compatible one but adds a method *Queries lacks, is not a
// caller. Not covered: reflection or string dispatch, and whether the
// calling code is itself reachable.
func unusedQuerierMethods(dir string, patterns []string, dbPath, sqlcConfig string, allow map[string]string) []string {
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

	if !filepath.IsAbs(sqlcConfig) {
		sqlcConfig = filepath.Join(dir, sqlcConfig)
	}
	sqlNames, err := sqlcQueryNames(sqlcConfig)
	if err != nil {
		return []string{fmt.Sprintf("problem: %v", err)}
	}
	out := querierSQLDrift(sqlNames, methods)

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
			if landsOnQueries(methodHolder(sel), queriesObj, queriesPtr) {
				methods[fn.Name()] = true
			}
		}
	}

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

// methodHolder follows sel's embedding path from the receiver at the call
// site to the type whose method set holds the selected method: for
// o.M() with M promoted through embedded fields, the last embedded field's
// type. It returns nil when the path cannot be followed.
func methodHolder(sel *types.Selection) types.Type {
	t := sel.Recv()
	idx := sel.Index()
	for _, i := range idx[:len(idx)-1] {
		st, ok := deref(t).Underlying().(*types.Struct)
		if !ok || i >= st.NumFields() {
			return nil
		}
		t = st.Field(i).Type()
	}
	return t
}

// landsOnQueries reports whether a method selected on holder lands on
// Queries: holder is Queries or *Queries, or an interface *Queries
// implements in whole.
func landsOnQueries(holder types.Type, queriesObj *types.TypeName, queriesPtr types.Type) bool {
	if holder == nil {
		return false
	}
	if named, ok := deref(holder).(*types.Named); ok && named.Obj() == queriesObj {
		return true
	}
	iface, ok := holder.Underlying().(*types.Interface)
	return ok && types.Implements(queriesPtr, iface)
}

func deref(t types.Type) types.Type {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		return types.Unalias(p.Elem())
	}
	return t
}

// sqlcQueriesRe finds each queries path in an sqlc config; sqlcNameRe finds
// each query's name annotation, in either comment form sqlc accepts.
var (
	sqlcQueriesRe = regexp.MustCompile(`(?m)^[ \t]*(?:-[ \t]*)?queries:[ \t]*["']?([^"'\s#]+)`)
	sqlcNameRe    = regexp.MustCompile(`(?m)^[ \t]*(?:--|/\*)[ \t]*name:[ \t]*(\S+)[ \t]+:\w+`)
)

// sqlcQueryNames reads the sqlc config at configPath and returns every query
// name in the .sql files of its queries paths (a directory or a file,
// relative to the config), mapped to the files that name it.
func sqlcQueryNames(configPath string) (map[string][]string, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("read sqlc config: %w", err)
	}
	matches := sqlcQueriesRe.FindAllSubmatch(raw, -1)
	if len(matches) == 0 {
		return nil, fmt.Errorf("sqlc config %s names no queries path", configPath)
	}
	names := map[string][]string{}
	for _, m := range matches {
		qpath := filepath.Join(filepath.Dir(configPath), string(m[1]))
		info, err := os.Stat(qpath)
		if err != nil {
			return nil, fmt.Errorf("sqlc queries path: %w", err)
		}
		files := []string{qpath}
		if info.IsDir() {
			if files, err = filepath.Glob(filepath.Join(qpath, "*.sql")); err != nil {
				return nil, fmt.Errorf("list %s: %w", qpath, err)
			}
		}
		for _, f := range files {
			body, err := os.ReadFile(f)
			if err != nil {
				return nil, fmt.Errorf("read query file: %w", err)
			}
			for _, nm := range sqlcNameRe.FindAllSubmatch(body, -1) {
				names[string(nm[1])] = append(names[string(nm[1])], filepath.Base(f))
			}
		}
	}
	return names, nil
}

// querierSQLDrift returns one line per query named twice in SQL, per SQL
// query missing from Querier, and per Querier method no SQL query names.
func querierSQLDrift(sqlNames map[string][]string, methods map[string]bool) []string {
	var out []string
	for name, files := range sqlNames {
		if len(files) > 1 {
			out = append(out, fmt.Sprintf("SQL query %s is named more than once (%s)", name, strings.Join(files, ", ")))
		}
		if _, ok := methods[name]; !ok {
			out = append(out, fmt.Sprintf("SQL query %s (%s) is not in Querier: regenerate internal/db", name, files[0]))
		}
	}
	for name := range methods {
		if _, ok := sqlNames[name]; !ok {
			out = append(out, fmt.Sprintf("Querier method %s is named by no SQL query: regenerate internal/db", name))
		}
	}
	return out
}

func TestUnusedQuerierMethodsFixtures(t *testing.T) {
	const dbPath = "example.com/querierfixture/db"
	const none = "Querier method %s has no caller outside " + dbPath
	dir := "testdata/querierfixture"
	unused := func(names ...string) []string {
		var out []string
		for _, n := range names {
			out = append(out, fmt.Sprintf(none, n))
		}
		return out
	}
	allUnused := map[string]string{
		"Allowed": "x", "HandlerOnly": "x", "SameName": "x", "TestOnly": "x",
		"ViaFetcherHandler": "x", "ViaQuerierHandler": "x",
	}

	// driftConfig writes an sqlc config whose queries drop Allowed, name
	// Direct twice and add NotGenerated, which the fixture Querier lacks.
	driftDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(driftDir, "queries"), 0o755); err != nil {
		t.Fatal(err)
	}
	var sql strings.Builder
	for _, n := range []string{"Direct", "ViaEmbed", "ViaDeepEmbed", "ViaIface", "ViaWideFetcher",
		"ViaFetcherHandler", "ViaQuerierHandler", "SameName", "HandlerOnly", "TestOnly", "NotGenerated"} {
		fmt.Fprintf(&sql, "-- name: %s :exec\nSELECT 1;\n\n", n)
	}
	files := map[string]string{
		"sqlc.yaml":           "version: \"2\"\nsql:\n  - engine: \"postgresql\"\n    queries: \"queries/\"\n",
		"queries/a.sql":       sql.String(),
		"queries/dup.sql":     "-- name: Direct :one\nSELECT 1;\n",
		"queries/ignored.txt": "-- name: Ignored :one\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(driftDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name     string
		patterns []string
		config   string
		allow    map[string]string
		want     []string
	}{
		{
			name:     "reports same-name wrapper, handler interfaces (incl. ones embedding a db-compatible interface or Querier) and test-only use; spares direct, embedded and implemented-interface calls",
			patterns: []string{"./db", "./app"},
			allow:    nil,
			want:     unused("Allowed", "HandlerOnly", "SameName", "TestOnly", "ViaFetcherHandler", "ViaQuerierHandler"),
		},
		{
			name:     "allowlisted unused method is suppressed",
			patterns: []string{"./db", "./app"},
			allow:    map[string]string{"Allowed": "fixture: deliberately uncalled"},
			want:     unused("HandlerOnly", "SameName", "TestOnly", "ViaFetcherHandler", "ViaQuerierHandler"),
		},
		{
			name:     "stale allowlist entries are reported by name",
			patterns: []string{"./db", "./app"},
			allow: func() map[string]string {
				m := map[string]string{"Gone": "x", "Direct": "x"}
				for k, v := range allUnused {
					m[k] = v
				}
				return m
			}(),
			want: []string{
				"stale allowlist entry Direct: now has a caller",
				"stale allowlist entry Gone: not a Querier method",
			},
		},
		{
			name:     "SQL out of step with Querier is reported both ways, by name",
			patterns: []string{"./db", "./app"},
			config:   filepath.Join(driftDir, "sqlc.yaml"),
			allow:    allUnused,
			want: []string{
				"Querier method Allowed is named by no SQL query: regenerate internal/db",
				"SQL query Direct is named more than once (",
				"SQL query NotGenerated (a.sql) is not in Querier: regenerate internal/db",
			},
		},
		{
			name:     "a missing sqlc config yields a problem line",
			patterns: []string{"./db", "./app"},
			config:   "no-such-sqlc.yaml",
			want:     []string{"problem: read sqlc config: "},
		},
		{
			name:     "a package with a type error yields a problem line",
			patterns: []string{"./db", "./broken"},
			want:     []string{"problem: example.com/querierfixture/broken: "},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			config := tc.config
			if config == "" {
				config = "sqlc.yaml"
			}
			got := unusedQuerierMethods(dir, tc.patterns, dbPath, config, tc.allow)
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
