package scripts_test

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/softsrv/rowbot/internal/http/names"
)

// guardedValues maps each value that must have one owner to the name of the
// constant that owns it. Later guards add their values here.
var guardedValues = map[string]string{
	names.AccessTokenCookie:  "names.AccessTokenCookie",
	names.RefreshTokenCookie: "names.RefreshTokenCookie",
	names.EventTokenExpired:  "names.EventTokenExpired",
	names.PathAuthRefresh:    "names.PathAuthRefresh",
}

// providerValues are the provider names and the Discord slash-command name.
// Each has one declaration (see allowedDecls); every other spelling is a
// violation, in every non-test Go file: internal/oauth and cmd/mockc2 are not
// exempt from this rule.
var providerValues = map[string]string{
	"discord":    "discordProvider (internal/app) or discord.CommandSetChannel",
	"concept2":   "concept2Provider (internal/app)",
	"setchannel": "discord.CommandSetChannel",
}

// declKey names one constant declaration whose value may spell a provider
// value: the file it lives in, the constant's name and the value it declares.
type declKey struct{ File, Name, Value string }

// allowedDecls are the only places that spell a providerValues value.
var allowedDecls = map[declKey]bool{
	{"internal/discord/commands.go", "CommandSetChannel", "setchannel"}: true,
	{"internal/app/oauth_service.go", "discordProvider", "discord"}:     true,
	{"internal/app/oauth_service.go", "concept2Provider", "concept2"}:   true,
}

// guardRule is one value rule: the values it guards, the files it exempts
// and the constant declarations it allows to spell them.
type guardRule struct {
	values   map[string]string
	excluded func(rel string) bool
	allowed  map[declKey]bool
}

var guardRules = []guardRule{
	{values: guardedValues, excluded: isExcluded},
	{values: providerValues, excluded: func(string) bool { return false }, allowed: allowedDecls},
}

// constSpec is one constant name with the expression that defines it.
type constSpec struct {
	Name *ast.Ident
	Val  ast.Expr
}

// constSpecs lists the constants a const declaration defines. A spec with no
// values repeats the previous spec's values, as Go does.
func constSpecs(gd *ast.GenDecl) []constSpec {
	var out []constSpec
	var last []ast.Expr
	for _, sp := range gd.Specs {
		vs, ok := sp.(*ast.ValueSpec)
		if !ok {
			continue
		}
		vals := vs.Values
		if len(vals) == 0 {
			vals = last
		} else {
			last = vals
		}
		if len(vals) != len(vs.Names) {
			continue
		}
		for i, n := range vs.Names {
			out = append(out, constSpec{n, vals[i]})
		}
	}
	return out
}

// allowedConsts returns, for the file at rel, the positions of the literals
// that are the value of an allowed top-level constant declaration and the
// identifiers those constants are declared by. Only a single plain or raw
// string literal as the value counts; a concatenation is never allowed.
func allowedConsts(rel string, file *ast.File, allowed map[declKey]bool) (map[token.Pos]bool, []*ast.Ident) {
	skip := map[token.Pos]bool{}
	var ids []*ast.Ident
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, cs := range constSpecs(gd) {
			if v, ok := stringLit(cs.Val); ok && allowed[declKey{rel, cs.Name.Name, v}] {
				skip[cs.Val.Pos()] = true
				ids = append(ids, cs.Name)
			}
		}
	}
	return skip, ids
}

// modulePath is the import path of the module the guard scans; a package's
// module-relative directory is its import path without this prefix.
const modulePath = "github.com/softsrv/rowbot"

// moduleRoot is the directory of go.mod: tests run in scripts/.
func moduleRoot() (string, error) { return filepath.Abs("..") }

// exports maps import paths to the compiler export data go list reports for
// them, built from the module root so that both standard-library and module
// packages resolve. It is filled once for every dependency of the module and
// then per path for any import outside that set (a fixture's, or a file
// excluded from the build).
var exports struct {
	once  sync.Once
	mu    sync.Mutex
	files map[string]string
	err   error
}

// goListExports runs go list -export from the module root over args and
// returns import path -> export data file.
func goListExports(args ...string) (map[string]string, error) {
	root, err := moduleRoot()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("go", append([]string{"list", "-export", "-f", "{{.ImportPath}}\t{{.Export}}"}, args...)...)
	cmd.Dir = root
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -export %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	m := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if p, f, ok := strings.Cut(line, "\t"); ok && f != "" {
			m[p] = f
		}
	}
	return m, nil
}

// openExport opens the export data of the package at import path p.
func openExport(p string) (io.ReadCloser, error) {
	exports.once.Do(func() { exports.files, exports.err = goListExports("-deps", "./...") })
	exports.mu.Lock()
	defer exports.mu.Unlock()
	if exports.err != nil {
		return nil, exports.err
	}
	f, ok := exports.files[p]
	if !ok {
		m, err := goListExports(p)
		if err != nil {
			return nil, err
		}
		if f, ok = m[p]; !ok {
			return nil, fmt.Errorf("go list reports no export data for %q", p)
		}
		exports.files[p] = f
	}
	return os.Open(f)
}

// checkedPackage is one package as go/types decided it: info holds every
// binding and constant value, errs every error that kept go/types from
// deciding something. A package with any error is not fully evaluated.
type checkedPackage struct {
	info *types.Info
	errs []types.Error
}

// checkPackage type-checks the files of one package against the real
// packages they import (compiler export data, standard library and module
// alike), so that every constant declared in it, at top level or in a
// function at any nesting, has the binding and value go/types gives it at each
// use, whatever package its type comes from. Every error is kept: a file with
// one is reported as unevaluated by scanFile, never scanned as clean.
func checkPackage(fset *token.FileSet, pkg map[string]*ast.File) *checkedPackage {
	rels := make([]string, 0, len(pkg))
	for rel := range pkg {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	files := make([]*ast.File, 0, len(rels))
	for _, rel := range rels {
		files = append(files, pkg[rel])
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}
	c := &checkedPackage{info: info}
	conf := types.Config{
		Importer: importer.ForCompiler(fset, "gc", openExport),
		Error: func(err error) {
			te, ok := err.(types.Error)
			if !ok {
				te = types.Error{Fset: fset, Msg: err.Error()}
			}
			c.errs = append(c.errs, te)
		},
	}
	_, _ = conf.Check("guarded", fset, files, info)
	return c
}

// canonicalConsts returns a test for the canonical constants of rule r: the
// allowed declarations in pkg, matched by their object, and, among constants
// imported from another package of the module, each declared in a file the
// rule exempts (names.go) or by an allowed declaration (file, name and
// value). A canonical constant stays opaque, so that a reference to one is
// legal; every other imported constant has its real value, like a local one.
func canonicalConsts(fset *token.FileSet, pkg map[string]*ast.File, r guardRule, info *types.Info) func(types.Object) bool {
	local := map[types.Object]bool{}
	for rel, f := range pkg {
		_, ids := allowedConsts(rel, f, r.allowed)
		for _, id := range ids {
			if obj := info.Defs[id]; obj != nil {
				local[obj] = true
			}
		}
	}
	return func(obj types.Object) bool {
		if obj == nil {
			return false
		}
		if local[obj] {
			return true
		}
		c, ok := obj.(*types.Const)
		if !ok || c.Pkg() == nil || c.Val().Kind() != constant.String {
			return false
		}
		dir, ok := strings.CutPrefix(c.Pkg().Path(), modulePath+"/")
		if !ok {
			return false
		}
		file := fset.Position(c.Pos()).Filename
		if file == "" {
			return false
		}
		rel := dir + "/" + filepath.Base(file)
		return r.excluded(rel) || r.allowed[declKey{rel, c.Name(), constant.StringVal(c.Val())}]
	}
}

// scanFile applies every rule to file, the module-relative path rel. pkg holds
// every non-test file of file's package (rel path to file), file included, and
// checked is checkPackage's result over pkg. Each type error positioned in
// file (or with no position) is reported first: the file was not fully
// evaluated, so its scan cannot count as clean.
func scanFile(fset *token.FileSet, rel string, file *ast.File, pkg map[string]*ast.File, checked *checkedPackage) []literalViolation {
	var out []literalViolation
	name := fset.File(file.Pos()).Name()
	for _, e := range checked.errs {
		pos := fset.Position(e.Pos)
		if !e.Pos.IsValid() {
			pos = token.Position{Filename: name, Line: 1}
		}
		if pos.Filename == name {
			out = append(out, literalViolation{Pos: pos, Err: e.Msg})
		}
	}
	for _, r := range guardRules {
		if r.excluded(rel) {
			continue
		}
		skip, _ := allowedConsts(rel, file, r.allowed)
		out = append(out, findGuardedLiterals(fset, file, r.values, skip, checked.info, canonicalConsts(fset, pkg, r, checked.info))...)
	}
	return out
}

// isToken reports whether s is an HTTP token, the grammar of a method name.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// patternPath returns the path of s read as a net/http ServeMux pattern,
// "[METHOD] [HOST]/[PATH]": a method is any token and is separated from the
// rest by any run of spaces and tabs; the host is everything before the first
// "/" and may not contain "{". ok is false when s is not a pattern.
func patternPath(s string) (path string, ok bool) {
	rest := s
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		if method := s[:i]; method != "" && !isToken(method) {
			return "", false
		}
		rest = strings.TrimLeft(s[i+1:], " \t")
	}
	i := strings.IndexByte(rest, '/')
	if i < 0 || strings.ContainsAny(rest[:i], "{ \t") {
		return "", false
	}
	return rest[i:], true
}

// guardedName returns the constant that owns v when v is a guarded value, or
// a ServeMux pattern whose path is a guarded value.
func guardedName(guarded map[string]string, v string) (string, bool) {
	if name, ok := guarded[v]; ok {
		return name, true
	}
	if p, ok := patternPath(v); ok {
		name, hit := guarded[p]
		return name, hit
	}
	return "", false
}

// excludedFiles are the exact files that may spell a guarded value.
var excludedFiles = []string{
	"internal/http/names/names.go",
}

// excludedDirs are directory prefixes (slash form, trailing slash) whose files
// may spell a guarded value: OAuth2 protocol fields and the mock server.
var excludedDirs = []string{
	"internal/oauth/",
	"cmd/mockc2/",
}

// skippedDirNames are directory names the walk never enters because what they
// hold is not this module's own code: git's object store, and third-party trees
// vendored for Go or for the CSS build. Nothing else is skipped silently:
// testdata packages are module code (make test compiles them). A directory
// holding its own go.mod (a nested module) is not read but refused: the guard
// resolves imports and constants only in the root module, so it could give a
// nested module's file a value its own build does not have. guardedGoFiles
// returns each nested go.mod, and scanTree reports it as a violation.
var skippedDirNames = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
}

// guardedGoFiles returns the slash-separated paths of every non-test Go file of
// the root module in the tree rooted at fsys, in walk order, and the path of
// every nested go.mod (any go.mod but the root's). A nested module's directory
// is not entered: its files are never scanned against the root module's
// imports. It applies only skippedDirNames; the guard's exclusions are
// isExcluded's.
func guardedGoFiles(fsys fs.FS) (files, nestedModules []string, err error) {
	err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == "." {
				return nil
			}
			if skippedDirNames[d.Name()] {
				return fs.SkipDir
			}
			mod := p + "/go.mod"
			if _, statErr := fs.Stat(fsys, mod); statErr == nil {
				nestedModules = append(nestedModules, mod)
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
			files = append(files, p)
		}
		return nil
	})
	return files, nestedModules, err
}

// literalViolation is a guarded value spelled at Pos (Value, and the constant
// Name that owns it), or, when Err is set, a type error at Pos that left the
// file not fully evaluated.
type literalViolation struct {
	Pos   token.Position
	Value string
	Name  string
	Err   string
}

// isExcluded reports whether the slash-separated, module-relative path of a
// non-test Go file is exempt from the guard.
func isExcluded(rel string) bool {
	for _, f := range excludedFiles {
		if rel == f {
			return true
		}
	}
	for _, d := range excludedDirs {
		if strings.HasPrefix(rel, d) {
			return true
		}
	}
	return false
}

// stringLit returns the value of a string literal (plain or raw-quoted).
func stringLit(e ast.Expr) (string, bool) {
	x, ok := e.(*ast.BasicLit)
	if !ok || x.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(x.Value)
	return v, err == nil
}

// flattenConcat appends the operands of a "+" chain in source order, looking
// through parentheses and nested "+" (string concatenation is associative, so
// ("a"+"b")+"c" and "a"+("b"+"c") spell the same operand list).
func flattenConcat(e ast.Expr, out []ast.Expr) []ast.Expr {
	switch x := e.(type) {
	case *ast.ParenExpr:
		if _, ok := ast.Unparen(x).(*ast.BinaryExpr); ok {
			return flattenConcat(ast.Unparen(x), out)
		}
		if _, ok := stringLit(ast.Unparen(x)); ok {
			return append(out, ast.Unparen(x))
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return flattenConcat(x.Y, flattenConcat(x.X, out))
		}
	}
	return append(out, e)
}

// findGuardedLiterals reports, in file, two things, at most once per position:
//   - every string literal (plain or raw-quoted) whose value is guarded. Every
//     node of the file is visited, always: no fold ever stops the walk, so a
//     literal inside a conversion, a call or a longer chain is still seen;
//   - every contiguous run of two or more operands of a "+" chain whose
//     constant values, as go/types decides them through info (so each name is
//     resolved by its real binding, scope and shadowing included), spell a
//     guarded value; it is reported at the run's first operand.
//
// An operand that uses a canonical constant is opaque, and a lone reference
// to a constant is never reported (its declaration is). Literals at a
// position in skip are never reported.
func findGuardedLiterals(fset *token.FileSet, file *ast.File, guarded map[string]string, skip map[token.Pos]bool, info *types.Info, canonical func(types.Object) bool) []literalViolation {
	var out []literalViolation
	seen := map[token.Pos]bool{}
	report := func(at token.Pos, v, name string) {
		if !seen[at] {
			seen[at] = true
			out = append(out, literalViolation{Pos: fset.Position(at), Value: v, Name: name})
		}
	}
	value := func(e ast.Expr) (string, bool) {
		opaque := false
		ast.Inspect(e, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && canonical(info.Uses[id]) {
				opaque = true
			}
			return !opaque
		})
		tv, ok := info.Types[e]
		if opaque || !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
			return "", false
		}
		return constant.StringVal(tv.Value), true
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			if v, ok := stringLit(x); ok && !skip[x.Pos()] {
				if name, hit := guardedName(guarded, v); hit {
					report(x.Pos(), v, name)
				}
			}
		case *ast.BinaryExpr:
			if x.Op != token.ADD {
				break
			}
			ops := flattenConcat(x, nil)
			for i := 0; i < len(ops); i++ {
				acc := ""
				for j := i; j < len(ops); j++ {
					v, ok := value(ops[j])
					if !ok {
						break
					}
					acc += v
					if name, hit := guardedName(guarded, acc); hit && j > i {
						report(ops[i].Pos(), acc, name)
						i = j
						break
					}
				}
			}
		}
		return true
	})
	return out
}

// fixturePrelude declares the stand-in types the inline fixtures use (a
// request with Cookie, a writer with Header().Set, a mux, two composite
// types, a handler value and a call), so that every fixture is complete Go:
// a fixture with a type error is reported as unevaluated, like a real file.
// A name the fixture declares itself is left out.
var fixturePrelude = []struct{ name, decl string }{
	{"R", "type R struct{}\nfunc (R) Cookie(string) string { return \"\" }\n"},
	{"W", "type W struct{}\ntype hdr struct{}\nfunc (hdr) Set(string, string) {}\nfunc (W) Header() hdr { return hdr{} }\n"},
	{"M", "type M struct{}\nfunc (M) Handle(string, any) {}\nfunc (M) HandleFunc(string, any) {}\n"},
	{"C", "type C struct{ Name string }\n"},
	{"Q", "type Q struct{ Provider, N string }\n"},
	{"h", "var h any\n"},
	{"g", "func g(s string) string { return s }\n"},
}

// withPrelude adds to pkg, beside the fixture files, one file of the same
// package declaring every fixturePrelude name no fixture file declares.
func withPrelude(t *testing.T, fset *token.FileSet, pkg map[string]*ast.File) {
	t.Helper()
	var name string
	declared := map[string]bool{}
	for _, f := range pkg {
		name = f.Name.Name
		for n := range f.Scope.Objects {
			declared[n] = true
		}
	}
	src := "package " + name + "\n"
	for _, p := range fixturePrelude {
		if !declared[p.name] {
			src += p.decl
		}
	}
	f, err := parser.ParseFile(fset, "fixture_prelude.go", src, 0)
	if err != nil {
		t.Fatalf("parse prelude: %v", err)
	}
	pkg["fixture_prelude.go"] = f
}

// scanSource parses src as file name and returns its violations under every
// rule, each rule applying its own path exclusions.
func scanSource(t *testing.T, name, src string) []literalViolation {
	t.Helper()
	return scanSources(t, name, map[string]string{name: src})
}

// scanSources parses srcs (file name to source, all one package) and returns
// the violations of the file target under every rule.
func scanSources(t *testing.T, target string, srcs map[string]string) []literalViolation {
	t.Helper()
	fset := token.NewFileSet()
	pkg := map[string]*ast.File{}
	for name, src := range srcs {
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		pkg[name] = f
	}
	withPrelude(t, fset, pkg)
	return scanFile(fset, target, pkg[target], pkg, checkPackage(fset, pkg))
}

// nestedModuleViolation is the violation scanTree reports for a nested go.mod.
const nestedModuleViolation = ": nested Go module is not checked by this guard (it resolves names only in the root module): join the root module or extend the guard"

// scanTree walks fsys with guardedGoFiles, type-checks each package and
// applies every rule to every file. It returns the files it visited and one
// "rel:line: ..." line per violation, unsorted, plus one "path/go.mod: ..."
// line per nested module, which is refused rather than scanned. The real-tree
// scan and the scope fixtures share it, so a file the walk hands over is a
// file every rule reads.
func scanTree(t *testing.T, fsys fs.FS) (map[string]bool, []string) {
	t.Helper()
	files, nested, err := guardedGoFiles(fsys)
	if err != nil {
		t.Fatal(err)
	}
	visited := map[string]bool{}
	var found []string
	for _, mod := range nested {
		found = append(found, mod+nestedModuleViolation)
	}
	fset := token.NewFileSet()
	parsed := map[string]*ast.File{}
	pkgs := map[string]map[string]*ast.File{} // directory + package name -> files
	pkgOf := map[string]string{}
	for _, rel := range files {
		visited[rel] = true
		src, err := fs.ReadFile(fsys, rel)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, rel, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed[rel] = f
		key := path.Dir(rel) + "\x00" + f.Name.Name
		pkgOf[rel] = key
		if pkgs[key] == nil {
			pkgs[key] = map[string]*ast.File{}
		}
		pkgs[key][rel] = f
	}
	infos := map[string]*checkedPackage{}
	for key, pkg := range pkgs {
		infos[key] = checkPackage(fset, pkg)
	}
	for _, rel := range files {
		for _, v := range scanFile(fset, rel, parsed[rel], pkgs[pkgOf[rel]], infos[pkgOf[rel]]) {
			if v.Err != "" {
				found = append(found, rel+":"+strconv.Itoa(v.Pos.Line)+": not fully evaluated, so not scanned: "+v.Err)
				continue
			}
			found = append(found, rel+":"+strconv.Itoa(v.Pos.Line)+": literal "+strconv.Quote(v.Value)+" must be "+v.Name)
		}
	}
	return visited, found
}

// TestNoSessionCookieNameLiterals scans the real tree under every value rule
// (cookies, refresh contract, providers and the setchannel command).
func TestNoSessionCookieNameLiterals(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	visited, found := scanTree(t, os.DirFS(root))
	for _, dir := range []string{"internal/http/", "internal/http/handlers/", "internal/http/middleware/"} {
		seen := false
		for rel := range visited {
			if strings.HasPrefix(rel, dir) && !strings.Contains(strings.TrimPrefix(rel, dir), "/") {
				seen = true
				break
			}
		}
		if !seen {
			t.Errorf("walk visited no Go files directly under %s: the guard would pass vacuously", dir)
		}
	}
	sort.Strings(found)
	for _, f := range found {
		t.Error(f)
	}
}

func TestSessionCookieLiteralDetector(t *testing.T) {
	const path = "internal/http/x.go"
	reported := []struct {
		name, src string
		lines     []int
	}{
		{"call argument", "package x\nfunc f(r R) { r.Cookie(\"access_token\") }\n", []int{2}},
		{"struct field", "package x\nvar c = C{\n\tName: \"refresh_token\",\n}\n", []int{3}},
		{"comparison", "package x\nfunc f(n string) bool { return n == \"refresh_token\" }\n", []int{2}},
		{"variable assignment", "package x\nfunc f() { n := \"access_token\"; _ = n }\n", []int{2}},
		{"package var", "package x\nvar n = \"access_token\"\n", []int{2}},
		{"raw string", "package x\nvar n = `refresh_token`\n", []int{2}},
		{"concatenated literals", "package x\nvar n = \"access_\" + \"token\"\n", []int{2}},
		{"three-part concatenation", "package x\nvar n = \"re\" + \"fresh_\" + \"token\"\n", []int{2}},
		{"parenthesised concatenation", "package x\nvar n = (\"refresh\" + \"_token\")\n", []int{2}},
		{"escaped literal", "package x\nvar n = \"access\\x5ftoken\"\n", []int{2}},
		{"two in one file", "package x\nvar a = \"access_token\"\nvar b = \"refresh_token\"\n", []int{2, 3}},
		{"guarded literal inside a longer concatenation", "package x\nvar n = \"refresh_token\" + \": missing\"\n", []int{2}},
		{"guarded literal after a prefix", "package x\nvar n = \"cookie \" + \"access_token\"\n", []int{2}},
		{"guarded sub-concatenation inside a longer one", "package x\nvar n = (\"refresh_\" + \"token\") + \": missing\"\n", []int{2}},
		{"guarded run in the middle of a left-associative chain", "package x\nvar n = \"x\" + \"access_\" + \"token\" + \"y\"\n", []int{2}},
		{"guarded literal beside a variable", "package x\nfunc f(s string) string { return s + \"refresh_token\" + s }\n", []int{2}},
		{"guarded literal in a call inside a concatenation", "package x\nfunc f(r R) string { return \"a\" + r.Cookie(\"access_token\") }\n", []int{2}},
		{"two guarded runs in one chain", "package x\nvar n = \"access_token\" + \",\" + \"refresh_\" + \"token\"\n", []int{2, 2}},
		{"in a path not excluded", "package x\nvar n = \"access_token\"\n", []int{2}},
		{"event name in a Header().Set call", "package x\nfunc f(w W) { w.Header().Set(\"HX-Trigger\", \"token-expired\") }\n", []int{2}},
		{"bare refresh path", "package x\nvar p = \"/auth/refresh\"\n", []int{2}},
		{"POST mux pattern", "package x\nfunc f(m M) { m.HandleFunc(\"POST /auth/refresh\", h) }\n", []int{2}},
		{"GET mux pattern", "package x\nfunc f(m M) { m.Handle(\"GET /auth/refresh\", h) }\n", []int{2}},
		{"split refresh path", "package x\nvar p = \"/auth/\" + \"refresh\"\n", []int{2}},
		{"split method pattern", "package x\nvar p = \"POST \" + \"/auth/\" + \"refresh\"\n", []int{2}},
		{"split event name", "package x\nvar e = \"token-\" + \"expired\"\n", []int{2}},
		{"custom method PURGE", "package x\nfunc f(m M) { m.Handle(\"PURGE /auth/refresh\", h) }\n", []int{2}},
		{"unregistered method FETCH", "package x\nvar p = \"FETCH /auth/refresh\"\n", []int{2}},
		{"extra spaces after the method", "package x\nvar p = \"POST  /auth/refresh\"\n", []int{2}},
		{"tab after the method", "package x\nvar p = \"POST\\t/auth/refresh\"\n", []int{2}},
		{"mixed spaces and tabs", "package x\nvar p = \"POST \\t /auth/refresh\"\n", []int{2}},
		{"host-qualified pattern", "package x\nvar p = \"example.com/auth/refresh\"\n", []int{2}},
		{"host-qualified pattern with a method", "package x\nvar p = \"POST example.com/auth/refresh\"\n", []int{2}},
		{"host-qualified pattern with a custom method and extra spaces", "package x\nvar p = \"PURGE   example.com/auth/refresh\"\n", []int{2}},
		{"split custom method pattern", "package x\nvar p = \"PUR\" + \"GE  \" + \"/auth/\" + \"refresh\"\n", []int{2}},
		{"method with no space is a host", "package x\nvar p = \"POST/auth/refresh\"\n", []int{2}},
		{"named fragments spelling a cookie name", "package x\nconst pre = \"access_\"\nvar n = pre + \"token\"\n", []int{3}},
		{"named fragments spelling the refresh path", "package x\nconst a = \"/auth/\"\nconst b = \"refresh\"\nvar p = a + b\n", []int{4}},
		{"named fragments spelling a method pattern", "package x\nconst m = \"PURGE \"\nvar p = m + \"/auth/\" + \"refresh\"\n", []int{3}},
		{"constant defined by a concatenation of constants", "package x\nconst a = \"token-\"\nconst full = a + \"expired\"\n", []int{3}},
		{"constant chain through another constant", "package x\nconst a = \"refresh_\"\nconst b = a\nvar n = b + \"token\"\n", []int{4}},
		{"local named fragment", "package x\nfunc f() string {\n\tconst p = \"access_\"\n\treturn p + \"token\"\n}\n", []int{4}},
		{"parenthesised named fragment", "package x\nconst p = \"access_\"\nvar n = (p) + (\"to\" + \"ken\")\n", []int{3}},
		{"string conversion of a named fragment", "package x\nconst p = \"access_\"\nvar n = string(p) + \"token\"\n", []int{3}},
		{"fragment in a const block", "package x\nconst (\n\ta = \"refresh_\"\n)\nvar n = a + \"token\"\n", []int{5}},
		{"refresh path inside a longer chain", "package x\nfunc f(s string) string { return s + \"/auth/refresh\" + \"?next=\" + s }\n", []int{2}},
		{"guarded literal in a conversion inside a longer expression", "package x\nfunc f(query string) string { return string(\"/auth/refresh\") + query }\n", []int{2}},
		{"guarded literal in a conversion inside a call in a chain", "package x\nfunc f(q string) string { return q + g(string(\"token-expired\")) + q }\n", []int{2}},
		{"guarded literal in a nested conversion beside a constant", "package x\nconst s = \"?x\"\nfunc f(q string) string { return string(string(\"/auth/refresh\")) + s + q }\n", []int{3}},
		{"outer local constant used after a shadowing inner block", "package x\nfunc refreshPath() string {\n\tconst p = \"/auth/\"\n\t{\n\t\tconst p = \"/other/\"\n\t\t_ = p\n\t}\n\treturn p + \"refresh\"\n}\n", []int{8}},
		{"inner local constant used inside its block", "package x\nfunc f() string {\n\tconst p = \"/other/\"\n\t{\n\t\tconst p = \"/auth/\"\n\t\treturn p + \"refresh\"\n\t}\n}\n", []int{6}},
		{"local constant shadowing a package constant", "package x\nconst p = \"/other/\"\nfunc f() string {\n\tconst p = \"/auth/\"\n\treturn p + \"refresh\"\n}\n", []int{5}},
		{"local constants in two functions with one name", "package x\nfunc f() string {\n\tconst p = \"/auth/\"\n\treturn p + \"refresh\"\n}\nfunc g() string {\n\tconst p = \"/other/\"\n\treturn p + \"refresh\"\n}\n", []int{4}},
	}
	for _, tc := range reported {
		t.Run("reports "+tc.name, func(t *testing.T) {
			got := scanSource(t, path, tc.src)
			var lines []int
			for _, v := range got {
				lines = append(lines, v.Pos.Line)
				if v.Name == "" {
					t.Errorf("violation without constant name: %+v", v)
				}
			}
			if len(lines) != len(tc.lines) {
				t.Fatalf("violations at lines %v, want %v", lines, tc.lines)
			}
			for i := range lines {
				if lines[i] != tc.lines[i] {
					t.Fatalf("violations at lines %v, want %v", lines, tc.lines)
				}
			}
		})
	}

	clean := []struct{ name, src string }{
		{"other string", "package x\nvar n = \"session\"\n"},
		{"near miss", "package x\nvar n = \"access_tokens\"\n"},
		{"prefix only", "package x\nvar n = \"access_\"\n"},
		{"partial concatenation", "package x\nvar n = \"access_\" + \"tok\"\n"},
		{"concatenation with a variable", "package x\nfunc f(s string) string { return \"access_\" + s }\n"},
		{"constant reference", "package x\nimport \"github.com/softsrv/rowbot/internal/http/names\"\nvar n = names.AccessTokenCookie\n"},
		{"clean longer concatenation", "package x\nvar n = \"session\" + \": \" + (\"miss\" + \"ing\")\n"},
		{"guarded name split across a literal boundary", "package x\nvar n = \"refresh_\" + \"token: missing\"\n"},
		{"comment", "package x\n// access_token\nvar n = 1\n"},
		{"integer", "package x\nvar n = 1 + 2\n"},
		{"auth prefix only", "package x\nvar p = \"/auth/\"\n"},
		{"refresh path with a suffix", "package x\nvar p = \"/auth/refresh/x\"\n"},
		{"silent refresh path", "package x\nvar p = \"/auth/silent-refresh\"\n"},
		{"path inside prose", "package x\nvar p = \"see /auth/refresh now\"\n"},
		{"prose before the path", "package x\nvar p = \"POST to /auth/refresh\"\n"},
		{"host with a wildcard brace", "package x\nvar p = \"{x}/auth/refresh\"\n"},
		{"method containing a separator", "package x\nvar p = \"PO(ST /auth/refresh\"\n"},
		{"a URL with a scheme", "package x\nvar p = \"http://h/auth/refresh/x\"\n"},
		{"named fragment spelling a near miss", "package x\nconst pre = \"access_\"\nvar n = pre + \"tokens\"\n"},
		{"named fragment with a variable", "package x\nconst pre = \"access_\"\nfunc f(s string) string { return pre + s }\n"},
		{"lone constant reference", "package x\nconst a = \"session\"\nvar n = a\n"},
		{"names constants", "package x\nimport \"github.com/softsrv/rowbot/internal/http/names\"\nvar p = \"POST \" + names.PathAuthRefresh\nvar e = names.EventTokenExpired\n"},
		{"inner shadowing constant does not leak out of its block", "package x\nfunc f() string {\n\tconst p = \"/other/\"\n\t{\n\t\tconst p = \"/auth/\"\n\t\t_ = p\n\t}\n\treturn p + \"refresh\"\n}\n"},
		{"local constant shadowing a guarded package fragment", "package x\nconst p = \"/auth/\"\nfunc f() string {\n\tconst p = \"/other/\"\n\treturn p + \"refresh\"\n}\n"},
		{"a variable named like a constant fragment", "package x\nconst p = \"/auth/\"\nfunc f() string {\n\tp := \"/other/\"\n\treturn p + \"refresh\"\n}\n"},
	}
	for _, tc := range clean {
		t.Run("ignores "+tc.name, func(t *testing.T) {
			if got := scanSource(t, path, tc.src); len(got) != 0 {
				t.Fatalf("unexpected violations: %+v", got)
			}
		})
	}

	const offending = "package x\nvar n = \"access_token\"\n"
	for _, p := range []string{
		"internal/http/names/names.go",
		"internal/oauth/concept2.go",
		"internal/oauth/sub/x.go",
		"cmd/mockc2/main.go",
		"cmd/mockc2/ui.go",
	} {
		t.Run("excludes "+p, func(t *testing.T) {
			if !isExcluded(p) {
				t.Fatalf("%s must be excluded", p)
			}
			if got := scanSource(t, p, offending); len(got) != 0 {
				t.Fatalf("excluded path reported: %+v", got)
			}
		})
	}
	for _, p := range []string{
		"internal/http/names/other.go",
		"internal/oauthx/x.go",
		"cmd/mockc2x/main.go",
		"cmd/app/main.go",
		"internal/http/handlers/cookies.go",
		"internal/http/middleware/auth.go",
		"internal/http/router.go",
	} {
		t.Run("includes "+p, func(t *testing.T) {
			if isExcluded(p) {
				t.Fatalf("%s must not be excluded", p)
			}
			if got := scanSource(t, p, offending); len(got) != 1 {
				t.Fatalf("want 1 violation, got %+v", got)
			}
		})
	}
}

func TestProviderLiteralDetector(t *testing.T) {
	const (
		oauthSvc = "internal/app/oauth_service.go"
		commands = "internal/discord/commands.go"
	)
	realDecls := "package app\nconst discordProvider = \"discord\"\nconst concept2Provider = \"concept2\"\n"
	reported := []struct {
		name, path, src string
		lines           []int
	}{
		{"Provider field in oauth_service.go", oauthSvc, realDecls + "var q = Q{Provider: \"discord\"}\n", []int{4}},
		{"Provider field elsewhere in internal/app", "internal/app/discord_service.go", "package app\nvar q = Q{Provider: \"discord\"}\n", []int{2}},
		{"Name field in commands.go outside the const", commands, "package discord\nconst CommandSetChannel = \"setchannel\"\nvar c = C{Name: \"setchannel\"}\n", []int{3}},
		{"case in a handler", "internal/http/handlers/discord_interactions.go", "package h\nfunc f(n string) {\n\tswitch n {\n\tcase \"setchannel\":\n\t}\n}\n", []int{4}},
		{"call argument", "internal/app/x.go", "package app\nfunc f() { g(\"concept2\") }\n", []int{2}},
		{"raw string", "internal/app/x.go", "package app\nvar p = `concept2`\n", []int{2}},
		{"discord under internal/oauth", "internal/oauth/discord.go", "package oauth\nvar p = \"discord\"\n", []int{2}},
		{"concept2 under internal/oauth", "internal/oauth/concept2.go", "package oauth\nvar p = \"concept2\"\n", []int{2}},
		{"discord under cmd/mockc2", "cmd/mockc2/main.go", "package main\nvar p = \"discord\"\n", []int{2}},
		{"split set+channel", "internal/app/x.go", "package app\nvar c = \"set\" + \"channel\"\n", []int{2}},
		{"split conc+ept2", "internal/app/x.go", "package app\nvar c = \"conc\" + \"ept2\"\n", []int{2}},
		{"discordProvider declared in another file", "internal/app/other.go", realDecls, []int{2, 3}},
		{"discordProvider with another value", oauthSvc, "package app\nconst discordProvider = \"concept2\"\n", []int{2}},
		{"const with the wrong name", oauthSvc, "package app\nconst otherProvider = \"discord\"\n", []int{2}},
		{"allowed name declared as a var", oauthSvc, "package app\nvar discordProvider = \"discord\"\n", []int{2}},
		{"allowed value declared as a split concatenation", oauthSvc, "package app\nconst discordProvider = \"disc\" + \"ord\"\n", []int{2}},
		{"CommandSetChannel in another file", "internal/discord/other.go", "package discord\nconst CommandSetChannel = \"setchannel\"\n", []int{2}},
		{"named fragment spelling discord", "internal/app/discord_service.go", "package app\nconst providerPrefix = \"dis\"\nvar q = Q{Provider: providerPrefix + \"cord\"}\n", []int{3}},
		{"parenthesised named fragments spelling concept2", "internal/app/x.go", "package app\nconst a = \"conc\"\nconst b = \"ept\"\nvar p = (a + b) + \"2\"\n", []int{4}},
		{"local named fragment spelling setchannel", "internal/http/handlers/x.go", "package h\nfunc f() string {\n\tconst p = \"set\"\n\treturn p + \"channel\"\n}\n", []int{4}},
		{"named fragments spelling a provider under internal/oauth", "internal/oauth/x.go", "package oauth\nconst p = \"dis\"\nvar n = p + \"cord\"\n", []int{3}},
		{"constant built from a fragment in the oauth_service file", oauthSvc, "package app\nconst p = \"dis\"\nconst other = p + \"cord\"\n", []int{3}},
		{"const in a function body", oauthSvc, "package app\nfunc f() {\n\tconst discordProvider = \"discord\"\n}\n", []int{3}},
	}
	for _, tc := range reported {
		t.Run("reports "+tc.name, func(t *testing.T) {
			got := scanSource(t, tc.path, tc.src)
			var lines []int
			for _, v := range got {
				lines = append(lines, v.Pos.Line)
				if v.Name == "" {
					t.Errorf("violation without constant name: %+v", v)
				}
			}
			if fmt.Sprint(lines) != fmt.Sprint(tc.lines) {
				t.Fatalf("violations at lines %v, want %v", lines, tc.lines)
			}
		})
	}

	clean := []struct{ name, path, src string }{
		{"the two provider declarations", oauthSvc, realDecls},
		{"the provider declarations in a const block", oauthSvc, "package app\nconst (\n\tdiscordProvider = \"discord\"\n\tconcept2Provider = \"concept2\"\n)\n"},
		{"the command declaration", commands, "package discord\nconst CommandSetChannel = \"setchannel\"\n"},
		{"the command declaration in a const block", commands, "package discord\nconst (\n\tCommandSetChannel = \"setchannel\"\n)\n"},
		{"a log string", "internal/http/handlers/discord_interactions.go", "package h\nvar m = \"setchannel permission denied\"\n"},
		{"a near miss", "internal/app/x.go", "package app\nvar m = \"discords\"\n"},
		{"a partial concatenation", "internal/app/x.go", "package app\nvar m = \"set\" + \"chan\"\n"},
		{"a plain reference to the canonical constant", "internal/app/discord_service.go", "package app\nvar q = Q{Provider: discordProvider}\n"},
		{"the canonical constants joined with a literal", "internal/app/discord_service.go", "package app\nvar q = discordProvider + \":x\"\n"},
		{"a fragment that is not a provider value", "internal/app/x.go", "package app\nconst p = \"dis\"\nvar n = p + \"tance\"\n"},
		{"constant references", "internal/app/x.go", "package app\nvar q = Q{Provider: discordProvider, N: concept2Provider}\n"},
		{"the literals in a test file", "internal/app/x_test.go", "package app\nvar q = Q{Provider: \"discord\"}\nvar c = \"concept2\"\nvar s = \"setchannel\"\n"},
	}
	for _, tc := range clean {
		t.Run("ignores "+tc.name, func(t *testing.T) {
			if tc.path != "" && strings.HasSuffix(tc.path, "_test.go") {
				// Test files are never handed to the scan: the walk drops them.
				files, _, err := guardedGoFiles(fstest.MapFS{tc.path: {Data: []byte(tc.src)}})
				if err != nil || len(files) != 0 {
					t.Fatalf("guardedGoFiles = %v, %v; want no files", files, err)
				}
				return
			}
			srcs := map[string]string{tc.path: tc.src}
			if strings.HasPrefix(tc.path, "internal/app/") && tc.path != oauthSvc {
				// The canonical constants are declared where they really are.
				srcs[oauthSvc] = realDecls
			}
			if got := scanSources(t, tc.path, srcs); len(got) != 0 {
				t.Fatalf("unexpected violations: %+v", got)
			}
		})
	}
}

func TestConstantsAcrossPackageFiles(t *testing.T) {
	const target = "internal/app/discord_service.go"
	srcs := map[string]string{
		target:                  "package app\nvar q = Q{Provider: providerPrefix + \"cord\"}\n",
		"internal/app/other.go": "package app\nconst providerPrefix = \"dis\"\n",
	}
	got := scanSources(t, target, srcs)
	if len(got) != 1 || got[0].Pos.Line != 2 || got[0].Value != "discord" {
		t.Fatalf("violations = %+v, want one \"discord\" at line 2", got)
	}
	// The same fragment declared in another package is not in scope: the
	// target does not type-check, so it is reported as unevaluated, never as
	// clean, and no literal is reported.
	srcs["internal/app/other.go"] = "package app\nconst other = \"x\"\n"
	got = scanSources(t, target, srcs)
	if len(got) != 1 || got[0].Err == "" || got[0].Pos.Line != 2 {
		t.Fatalf("violations = %+v, want one unevaluated-file error at line 2", got)
	}
}

// TestImportedConstantTypes proves that constants typed or valued by imported
// packages (standard library and module) are evaluated in full, and that a
// file the guard cannot fully evaluate is reported, naming the file, never
// passed as clean.
func TestImportedConstantTypes(t *testing.T) {
	const path = "internal/http/handlers/x.go"
	reported := []struct {
		name, src string
		lines     []int
	}{
		{"split route through a constant of an imported string type", "package h\nimport \"html/template\"\nconst prefix template.URL = \"/auth/\"\nconst refresh = prefix + \"refresh\"\n", []int{4}},
		{"split route through a typed fragment used in a function", "package h\nimport \"html/template\"\nconst prefix template.URL = \"/auth/\"\nfunc f() template.URL { return prefix + \"refresh\" }\n", []int{4}},
		{"split cookie name through an imported string type", "package h\nimport \"html/template\"\nconst p template.HTML = \"access_\"\nvar n = p + \"token\"\n", []int{4}},
		{"method pattern through an imported standard-library constant", "package h\nimport \"net/http\"\nvar p = http.MethodPost + \" /auth/\" + \"refresh\"\n", []int{3}},
	}
	for _, tc := range reported {
		t.Run("reports "+tc.name, func(t *testing.T) {
			var lines []int
			for _, v := range scanSource(t, path, tc.src) {
				if v.Err != "" {
					t.Fatalf("fixture did not type-check: %+v", v)
				}
				lines = append(lines, v.Pos.Line)
			}
			if fmt.Sprint(lines) != fmt.Sprint(tc.lines) {
				t.Fatalf("violations at lines %v, want %v", lines, tc.lines)
			}
		})
	}

	clean := []struct{ name, src string }{
		{"a clean constant of an imported string type", "package h\nimport \"html/template\"\nconst home template.URL = \"/home\"\nvar u = home + \"/x\"\n"},
		{"names constants joined with an imported typed constant", "package h\nimport (\n\t\"html/template\"\n\t\"net/http\"\n\n\t\"github.com/softsrv/rowbot/internal/http/names\"\n)\nvar u = template.URL(http.MethodPost + \" \" + names.PathAuthRefresh)\n"},
	}
	for _, tc := range clean {
		t.Run("ignores "+tc.name, func(t *testing.T) {
			if got := scanSource(t, path, tc.src); len(got) != 0 {
				t.Fatalf("unexpected violations: %+v", got)
			}
		})
	}

	unevaluated := []struct{ name, src string }{
		{"an import that cannot be loaded", "package h\nimport nope \"example.invalid/nope\"\nconst prefix nope.URL = \"/auth/\"\nconst refresh = prefix + \"refresh\"\n"},
		{"an undefined type on a fragment", "package h\nconst prefix Undefined = \"/auth/\"\nconst refresh = prefix + \"refresh\"\n"},
		{"an undefined identifier", "package h\nvar p = missing + \"refresh\"\n"},
	}
	for _, tc := range unevaluated {
		t.Run("fails closed on "+tc.name, func(t *testing.T) {
			got := scanSource(t, path, tc.src)
			errs := 0
			for _, v := range got {
				if v.Err != "" {
					errs++
					if v.Pos.Filename != path {
						t.Errorf("error names %q, want %q: %+v", v.Pos.Filename, path, v)
					}
				}
			}
			if errs == 0 {
				t.Fatalf("file not fully evaluated was scanned as clean: %+v", got)
			}
		})
	}
}

func TestGuardedGoFilesScope(t *testing.T) {
	fsys := fstest.MapFS{
		"go.mod":                               {Data: []byte("module m\n")},
		"internal/http/router.go":              {Data: []byte("package http\n")},
		"internal/http/router_test.go":         {Data: []byte("package http\n")},
		"scripts/testdata/tailwind/helpers.go": {Data: []byte("package tailwind\n")},
		"cmd/mockc2/testdata/x.go":             {Data: []byte("package testdata\n")},
		"internal/oauth/discord.go":            {Data: []byte("package oauth\n")},
		"web/static/notgo.js":                  {Data: []byte("")},
		"vendor/example.com/v/v.go":            {Data: []byte("package v\n")},
		"web/node_modules/p/p.go":              {Data: []byte("package p\n")},
		".git/hooks/h.go":                      {Data: []byte("package h\n")},
		"tools/sub/go.mod":                     {Data: []byte("module sub\n")},
		"tools/sub/main.go":                    {Data: []byte("package main\n")},
		"tools/own.go":                         {Data: []byte("package tools\n")},
	}
	got, nested, err := guardedGoFiles(fsys)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	want := []string{
		"cmd/mockc2/testdata/x.go",
		"internal/http/router.go",
		"internal/oauth/discord.go",
		"scripts/testdata/tailwind/helpers.go",
		"tools/own.go",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("guardedGoFiles = %v, want %v", got, want)
	}
	if strings.Join(nested, ",") != "tools/sub/go.mod" {
		t.Fatalf("nested modules = %v, want [tools/sub/go.mod]", nested)
	}
}

// TestNestedModulesRefused proves a directory holding its own go.mod anywhere
// the walk covers (under cmd/, internal/, cmd/mockc2/, deeper, or elsewhere) is
// refused with exactly one violation naming that go.mod, and that none of its
// files is scanned against the root module's imports: the guard resolves names
// only in the root module, so a nested module with its own replace could
// assemble a forbidden name the scan would miss (providers 4.4, cookies 1.2,
// refresh contract 2.4 share the walk).
func TestNestedModulesRefused(t *testing.T) {
	// A file in the nested module that the root module's resolution would
	// misjudge: its own build may see a different names package.
	const nestedSrc = "package main\nimport \"" + modulePath + "/internal/http/names\"\nvar p = names.AccessTokenCookie + \"cord\"\nvar q = \"discord\"\nfunc main() { _, _ = p, q }\n"
	cases := []struct {
		name string
		dirs []string
	}{
		{"nested module under cmd/", []string{"cmd/tool"}},
		{"nested module under internal/", []string{"internal/ext"}},
		{"nested module under cmd/mockc2", []string{"cmd/mockc2/sub"}},
		{"deeper nested module under internal/", []string{"internal/a/b"}},
		{"nested module outside internal/ and cmd/", []string{"tools/sub"}},
		{"nested modules under cmd/ and internal/ together", []string{"cmd/tool", "internal/ext"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsys := fstest.MapFS{
				"go.mod":                {Data: []byte("module " + modulePath + "\n")},
				"internal/root/root.go": {Data: []byte("package root\nvar n = 1\n")},
			}
			var want []string
			for _, dir := range tc.dirs {
				fsys[dir+"/go.mod"] = &fstest.MapFile{Data: []byte("module example.com/nested\nreplace " + modulePath + " => ./fork\n")}
				fsys[dir+"/main.go"] = &fstest.MapFile{Data: []byte(nestedSrc)}
				fsys[dir+"/main_test.go"] = &fstest.MapFile{Data: []byte("package main\nvar q = \"discord\"\n")}
				want = append(want, dir+"/go.mod"+nestedModuleViolation)
			}
			visited, found := scanTree(t, fsys)
			if !visited["internal/root/root.go"] {
				t.Fatalf("root module file not visited: %v", visited)
			}
			for _, dir := range tc.dirs {
				if visited[dir+"/main.go"] {
					t.Fatalf("nested module file %s/main.go was scanned against the root module", dir)
				}
			}
			sort.Strings(found)
			sort.Strings(want)
			if strings.Join(found, "\n") != strings.Join(want, "\n") {
				t.Fatalf("violations = %q, want exactly %q", found, want)
			}
		})
	}
	t.Run("no nested module, no violation", func(t *testing.T) {
		fsys := fstest.MapFS{
			"go.mod":                {Data: []byte("module " + modulePath + "\n")},
			"internal/root/root.go": {Data: []byte("package root\nvar n = 1\n")},
		}
		if _, found := scanTree(t, fsys); len(found) != 0 {
			t.Fatalf("violations = %q, want none", found)
		}
	})
}
