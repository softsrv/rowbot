package scripts_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/softsrv/rowbot/internal/http/names"
)

// guardedValues maps each value that must have one owner to the name of the
// constant that owns it. Later guards add their values here.
var guardedValues = map[string]string{
	names.AccessTokenCookie:  "names.AccessTokenCookie",
	names.RefreshTokenCookie: "names.RefreshTokenCookie",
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

// skippedDirNames are directory names the walk never enters.
var skippedDirNames = map[string]bool{
	"testdata":     true,
	".git":         true,
	"node_modules": true,
	"vendor":       true,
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

// foldStringLiterals returns the value of an expression made only of string
// literals joined by "+" (parentheses allowed).
func foldStringLiterals(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(x.Value)
		return v, err == nil
	case *ast.ParenExpr:
		return foldStringLiterals(x.X)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		l, ok := foldStringLiterals(x.X)
		if !ok {
			return "", false
		}
		r, ok := foldStringLiterals(x.Y)
		if !ok {
			return "", false
		}
		return l + r, true
	}
	return "", false
}

// findGuardedLiterals reports every string literal in file (plain, raw-quoted,
// or a concatenation of literals) whose value is a guarded value.
func findGuardedLiterals(fset *token.FileSet, file *ast.File, guarded map[string]string) []literalViolation {
	var out []literalViolation
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if v, ok := foldStringLiterals(x); ok {
				if name, hit := guarded[v]; hit {
					out = append(out, literalViolation{fset.Position(x.Pos()), v, name})
				}
				return false
			}
		case *ast.BasicLit:
			if v, ok := foldStringLiterals(x); ok {
				if name, hit := guarded[v]; hit {
					out = append(out, literalViolation{fset.Position(x.Pos()), v, name})
				}
			}
		}
		return true
	})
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
	visited := map[string]bool{}
	var found []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skippedDirNames[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		visited[rel] = true
		if isExcluded(rel) {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, v := range findGuardedLiterals(fset, f, guardedValues) {
			found = append(found, rel+":"+strconv.Itoa(v.Pos.Line)+": literal "+strconv.Quote(v.Value)+" must be "+v.Name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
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
		{"in a path not excluded", "package x\nvar n = \"access_token\"\n", []int{2}},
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
		{"comment", "package x\n// access_token\nvar n = 1\n"},
		{"integer", "package x\nvar n = 1 + 2\n"},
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
