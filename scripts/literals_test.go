package scripts_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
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
// names of those constants. Only a single plain or raw string literal as the
// value counts; a concatenation is never allowed.
func allowedConsts(rel string, file *ast.File, allowed map[declKey]bool) (map[token.Pos]bool, map[string]bool) {
	skip := map[token.Pos]bool{}
	names := map[string]bool{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, cs := range constSpecs(gd) {
			if v, ok := stringLit(cs.Val); ok && allowed[declKey{rel, cs.Name.Name, v}] {
				skip[cs.Val.Pos()] = true
				names[cs.Name.Name] = true
			}
		}
	}
	return skip, names
}

// constEnv maps a constant's name to the expression that defines it.
type constEnv map[string]ast.Expr

// packageConstEnv collects the top-level constants of every file of one
// package (rel path to file), except the allowed declarations: those are the
// canonical constants, which stay opaque so that a reference to one is legal.
func packageConstEnv(pkg map[string]*ast.File, allowed map[declKey]bool) constEnv {
	env := constEnv{}
	for rel, file := range pkg {
		_, canonical := allowedConsts(rel, file, allowed)
		for _, d := range file.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, cs := range constSpecs(gd) {
				if cs.Name.Name != "_" && !canonical[cs.Name.Name] {
					env[cs.Name.Name] = cs.Val
				}
			}
		}
	}
	return env
}

// declConstEnv adds the constants declared inside d (a function body or a
// function literal in a package variable) to env.
func declConstEnv(env constEnv, d ast.Decl) constEnv {
	var local []constSpec
	if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.CONST {
		return env // top-level constants are already in env
	}
	ast.Inspect(d, func(n ast.Node) bool {
		if gd, ok := n.(*ast.GenDecl); ok && gd.Tok == token.CONST {
			local = append(local, constSpecs(gd)...)
		}
		return true
	})
	if len(local) == 0 {
		return env
	}
	out := constEnv{}
	for k, v := range env {
		out[k] = v
	}
	for _, cs := range local {
		if cs.Name.Name != "_" {
			out[cs.Name.Name] = cs.Val
		}
	}
	return out
}

// maxConstDepth bounds the constants followed through one another.
const maxConstDepth = 16

// constString evaluates e as a compile-time string expression: string
// literals, parentheses, "+", string(...) and references to constants in env.
func constString(e ast.Expr, env constEnv, depth int) (string, bool) {
	var sb strings.Builder
	for _, op := range flattenConcat(e, nil) {
		v, ok := operandValue(op, env, depth)
		if !ok {
			return "", false
		}
		sb.WriteString(v)
	}
	return sb.String(), true
}

// operandValue evaluates one operand of a "+" chain.
func operandValue(e ast.Expr, env constEnv, depth int) (string, bool) {
	if depth > maxConstDepth {
		return "", false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		return stringLit(x)
	case *ast.Ident:
		if def, ok := env[x.Name]; ok {
			return constString(def, env, depth+1)
		}
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "string" && len(x.Args) == 1 {
			return constString(x.Args[0], env, depth+1)
		}
	}
	return "", false
}

// scanFile applies every rule to file, the module-relative path rel. pkg holds
// every non-test file of file's package (rel path to file), file included, so
// constants declared in a sibling file are known.
func scanFile(fset *token.FileSet, rel string, file *ast.File, pkg map[string]*ast.File) []literalViolation {
	var out []literalViolation
	for _, r := range guardRules {
		if r.excluded(rel) {
			continue
		}
		skip, _ := allowedConsts(rel, file, r.allowed)
		out = append(out, findGuardedLiterals(fset, file, r.values, skip, packageConstEnv(pkg, r.allowed))...)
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
// vendored for Go or for the CSS build. A directory holding its own go.mod is a
// separate module and is skipped too (see guardedGoFiles). Nothing else is
// skipped: testdata packages are module code (make test compiles them), so the
// guard reads them like any other directory.
var skippedDirNames = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
}

// guardedGoFiles returns the slash-separated paths of every non-test Go file in
// the module rooted at fsys, in walk order. It applies only skippedDirNames and
// nested-module pruning; the guard's exclusions are isExcluded's.
func guardedGoFiles(fsys fs.FS) ([]string, error) {
	var out []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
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
			if _, err := fs.Stat(fsys, path.Join(p, "go.mod")); err == nil {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

type literalViolation struct {
	Pos   token.Position
	Value string
	Name  string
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

// findGuardedLiterals reports every compile-time string expression in file
// whose value is a guarded value: a string literal (plain or raw-quoted), or
// any contiguous run of operands of a "+" chain, however long the chain and
// wherever it sits, where each operand is a literal, a parenthesised operand,
// string(...) of one, or a reference to a constant of env or declared in the
// enclosing function. Each run that spells a guarded value is reported once,
// at its first operand. A lone reference to a constant is never reported (its
// declaration is). Literals at a position in skip are never reported.
func findGuardedLiterals(fset *token.FileSet, file *ast.File, guarded map[string]string, skip map[token.Pos]bool, env constEnv) []literalViolation {
	var out []literalViolation
	for _, d := range file.Decls {
		denv := declConstEnv(env, d)
		var visit func(n ast.Node) bool
		visit = func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				if x.Op != token.ADD {
					return true
				}
				ops := flattenConcat(x, nil)
				for i := 0; i < len(ops); i++ {
					if _, ok := operandValue(ops[i], denv, 0); !ok {
						ast.Inspect(ops[i], visit)
						continue
					}
					acc := ""
					for j := i; j < len(ops); j++ {
						v, ok := operandValue(ops[j], denv, 0)
						if !ok {
							break
						}
						acc += v
						if name, hit := guardedName(guarded, acc); hit {
							if _, lit := stringLit(ops[i]); j > i || lit {
								out = append(out, literalViolation{fset.Position(ops[i].Pos()), acc, name})
							}
							i = j
							break
						}
					}
				}
				return false
			case *ast.BasicLit:
				if v, ok := stringLit(x); ok && !skip[x.Pos()] {
					if name, hit := guardedName(guarded, v); hit {
						out = append(out, literalViolation{fset.Position(x.Pos()), v, name})
					}
				}
			}
			return true
		}
		ast.Inspect(d, visit)
	}
	return out
}

// scanSource parses src as file name and returns its violations under every
// rule, each rule applying its own path exclusions.
func scanSource(t *testing.T, name, src string) []literalViolation {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return scanFile(fset, name, f, map[string]*ast.File{name: f})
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
	return scanFile(fset, target, pkg[target], pkg)
}

// TestNoSessionCookieNameLiterals scans the real tree under every value rule
// (cookies, refresh contract, providers and the setchannel command).
func TestNoSessionCookieNameLiterals(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	files, err := guardedGoFiles(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	visited := map[string]bool{}
	var found []string
	fset := token.NewFileSet()
	parsed := map[string]*ast.File{}
	pkgs := map[string]map[string]*ast.File{} // directory + package name -> files
	pkgOf := map[string]string{}
	for _, rel := range files {
		visited[rel] = true
		f, err := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(rel)), nil, 0)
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
	for _, rel := range files {
		for _, v := range scanFile(fset, rel, parsed[rel], pkgs[pkgOf[rel]]) {
			found = append(found, rel+":"+strconv.Itoa(v.Pos.Line)+": literal "+strconv.Quote(v.Value)+" must be "+v.Name)
		}
	}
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
				files, err := guardedGoFiles(fstest.MapFS{tc.path: {Data: []byte(tc.src)}})
				if err != nil || len(files) != 0 {
					t.Fatalf("guardedGoFiles = %v, %v; want no files", files, err)
				}
				return
			}
			if got := scanSource(t, tc.path, tc.src); len(got) != 0 {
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
	// The same fragment declared in another package is not in scope.
	srcs["internal/app/other.go"] = "package app\nconst other = \"x\"\n"
	if got := scanSources(t, target, srcs); len(got) != 0 {
		t.Fatalf("unexpected violations: %+v", got)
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
	got, err := guardedGoFiles(fsys)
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
}
