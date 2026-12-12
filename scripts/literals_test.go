package scripts_test

import (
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

// httpMethods are the methods a net/http mux pattern may put before its path
// ("POST /auth/refresh"). A pattern is "[METHOD ][HOST]/PATH".
var httpMethods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "CONNECT", "OPTIONS", "TRACE"}

// guardedName returns the constant that owns v when v is a guarded value, or
// is a guarded value after one leading HTTP method and a single space.
func guardedName(guarded map[string]string, v string) (string, bool) {
	if name, ok := guarded[v]; ok {
		return name, true
	}
	for _, m := range httpMethods {
		if rest, ok := strings.CutPrefix(v, m+" "); ok {
			if name, ok := guarded[rest]; ok {
				return name, true
			}
		}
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

// findGuardedLiterals reports every string literal in file (plain, raw-quoted,
// or any contiguous run of literal operands of a "+" chain, however long the
// chain and wherever it sits) whose value is a guarded value. Each run that
// spells a guarded value is reported once, at its first literal.
func findGuardedLiterals(fset *token.FileSet, file *ast.File, guarded map[string]string) []literalViolation {
	var out []literalViolation
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if x.Op != token.ADD {
				return true
			}
			ops := flattenConcat(x, nil)
			for i := 0; i < len(ops); i++ {
				if _, ok := stringLit(ops[i]); !ok {
					ast.Inspect(ops[i], visit)
					continue
				}
				acc := ""
				for j := i; j < len(ops); j++ {
					v, ok := stringLit(ops[j])
					if !ok {
						break
					}
					acc += v
					if name, hit := guardedName(guarded, acc); hit {
						out = append(out, literalViolation{fset.Position(ops[i].Pos()), acc, name})
						i = j
						break
					}
				}
			}
			return false
		case *ast.BasicLit:
			if v, ok := stringLit(x); ok {
				if name, hit := guardedName(guarded, v); hit {
					out = append(out, literalViolation{fset.Position(x.Pos()), v, name})
				}
			}
		}
		return true
	}
	ast.Inspect(file, visit)
	return out
}

// scanSource parses src as file name and returns its violations, or none when
// the path is excluded.
func scanSource(t *testing.T, name, src string) []literalViolation {
	t.Helper()
	if isExcluded(name) {
		return nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return findGuardedLiterals(fset, f, guardedValues)
}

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
	for _, rel := range files {
		visited[rel] = true
		if isExcluded(rel) {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(rel)), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range findGuardedLiterals(fset, f, guardedValues) {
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
		{"unknown method before the path", "package x\nvar p = \"FETCH /auth/refresh\"\n"},
		{"method with no space", "package x\nvar p = \"POST/auth/refresh\"\n"},
		{"method with two spaces", "package x\nvar p = \"POST  /auth/refresh\"\n"},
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
