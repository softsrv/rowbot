package names_test

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/softsrv/rowbot/internal/http/names"
	"github.com/softsrv/rowbot/web"
)

// The browser cannot import Go constants, so this file is the guard for the
// three places where first-party JS talks to the server by name: the htmx
// event the server fires, the refresh endpoint, and the page the user is sent
// to when the refresh fails. It reads the JS that web.FS ships and compares it
// with the constants the middleware and router use.

const (
	jsRoot = "static/js"
	// The vendored htmx build is third-party code that cannot be edited and
	// legitimately holds fetch(e.request.action, ...) and location.href = ...;
	// it is the one pinned exception to the scan.
	vendoredHTMX = "static/js/htmx.min.js"
	appJS        = "static/js/app.js"
)

// A shape is one call form that carries a server-contract name.
type shape struct {
	name string
	re   *regexp.Regexp
	want string
	// assignment shapes must not be followed by a second "=" (a comparison).
	assignment bool
}

var jsShapes = []shape{
	{name: "fetch", re: regexp.MustCompile(`(?:^|[^\w$])fetch\s*\(\s*`), want: names.PathAuthRefresh},
	{name: "window.location.href", re: regexp.MustCompile(`window\s*\.\s*location\s*\.\s*href\s*=\s*`), want: names.PathDashboard, assignment: true},
	{name: "document.body.addEventListener", re: regexp.MustCompile(`document\s*\.\s*body\s*\.\s*addEventListener\s*\(\s*`), want: names.EventTokenExpired},
}

// A jsCall is one occurrence of a shape: its name argument when that is a
// plain string literal, and whether it was one.
type jsCall struct {
	shape   string
	want    string
	value   string
	literal bool
	// post is false only for a fetch whose options do not set method: 'POST'.
	post bool
	line int
}

func (c jsCall) ok() bool { return c.literal && c.value == c.want && c.post }

// postOnly reports whether the text after a fetch call's first argument (from
// its closing quote on) is exactly ", { ...properties } )": a second argument
// that is an object literal whose properties hold one method property, equal
// to 'POST' or "POST", and no spread, computed key, shorthand method or other
// method property. The router registers the refresh route for POST only, and
// anything this cannot decide from the literal text (no options, a variable,
// a spread, a second method) is refused rather than guessed at.
func postOnly(rest string) bool {
	rest = strings.TrimLeft(rest, " \t\r\n")
	if !strings.HasPrefix(rest, ",") {
		return false
	}
	rest = strings.TrimLeft(rest[1:], " \t\r\n")
	if !strings.HasPrefix(rest, "{") {
		return false
	}
	end := strings.IndexByte(rest, '}')
	if end < 0 {
		return false
	}
	body := rest[1:end]
	tail := strings.TrimLeft(rest[end+1:], " \t\r\n")
	tail = strings.TrimLeft(strings.TrimPrefix(tail, ","), " \t\r\n")
	if !strings.HasPrefix(tail, ")") {
		return false
	}
	// A nested object, array, call or template would hide a "}" or ","; only
	// flat options are accepted.
	if strings.ContainsAny(body, "{}[]()`") {
		return false
	}
	methods := 0
	for _, prop := range strings.Split(body, ",") {
		prop = strings.TrimSpace(prop)
		if prop == "" {
			continue
		}
		if strings.HasPrefix(prop, "...") {
			return false
		}
		key, val, hasColon := strings.Cut(prop, ":")
		key = strings.Trim(strings.TrimSpace(key), `'"`)
		if key != "method" {
			continue
		}
		methods++
		val = strings.TrimSpace(val)
		if !hasColon || (val != "'POST'" && val != `"POST"`) {
			return false
		}
	}
	return methods == 1
}

// parseStringLiteral reads a single- or double-quoted literal without escapes
// at src[i:], and requires it to be the whole argument: what follows must end
// the argument or statement. Anything else (a variable, a template literal, a
// concatenation, an escape) is reported as not literal.
func parseStringLiteral(src string, i int) (string, bool) {
	if i >= len(src) || (src[i] != '\'' && src[i] != '"') {
		return "", false
	}
	quote := src[i]
	j := i + 1
	for j < len(src) && src[j] != quote {
		if src[j] == '\\' || src[j] == '\n' {
			return "", false
		}
		j++
	}
	if j >= len(src) {
		return "", false
	}
	rest := strings.TrimLeft(src[j+1:], " \t")
	if rest != "" && !strings.ContainsRune(",;)}\r\n", rune(rest[0])) &&
		!strings.HasPrefix(rest, "//") && !strings.HasPrefix(rest, "/*") {
		return "", false
	}
	return src[i+1 : j], true
}

// scanJS finds every occurrence of the three shapes in src. It has no
// JavaScript lexer and strips nothing: a shape inside a comment or a string is
// scanned like live code, which can only add problems, never hide one.
func scanJS(src string) []jsCall {
	var calls []jsCall
	for _, s := range jsShapes {
		for _, m := range s.re.FindAllStringIndex(src, -1) {
			end := m[1]
			if s.assignment && end < len(src) && src[end] == '=' {
				continue // "href == x" is a comparison, not an assignment
			}
			val, ok := parseStringLiteral(src, end)
			post := true
			if s.name == "fetch" && ok {
				post = postOnly(src[end+len(val)+2:])
			}
			calls = append(calls, jsCall{
				shape: s.name, want: s.want, value: val, literal: ok, post: post,
				line: strings.Count(src[:end], "\n") + 1,
			})
		}
	}
	return calls
}

// problems reports every call that is not exactly the Go constant.
func problems(file string, calls []jsCall) []string {
	var out []string
	for _, c := range calls {
		switch {
		case !c.literal:
			out = append(out, fmt.Sprintf("%s:%d: %s argument is not a plain string literal; it must be %q", file, c.line, c.shape, c.want))
		case c.value != c.want:
			out = append(out, fmt.Sprintf("%s:%d: %s uses %q; it must be %q (names constant)", file, c.line, c.shape, c.value, c.want))
		case !c.post:
			out = append(out, fmt.Sprintf("%s:%d: %s %q must pass a flat object literal whose only method is method: 'POST' (no spread); the router registers it for POST only", file, c.line, c.shape, c.value))
		}
	}
	return out
}

// missingShapes reports each shape that has no call carrying exactly its
// constant, so deleting the listener, the fetch or the redirect also fails,
// and a fetch of the refresh path that occurs more than once (a second one,
// commented out or not), since the contract is the one refresh request.
func missingShapes(calls []jsCall) []string {
	var out []string
	for _, s := range jsShapes {
		found := false
		for _, c := range calls {
			if c.shape == s.name && c.ok() {
				found = true
			}
		}
		if !found {
			out = append(out, fmt.Sprintf("no %s call with %q", s.name, s.want))
		}
	}
	refresh := 0
	for _, c := range calls {
		if c.shape == "fetch" && c.literal && c.value == names.PathAuthRefresh {
			refresh++
		}
	}
	if refresh > 1 {
		out = append(out, fmt.Sprintf("%d fetch calls of %q; want exactly one", refresh, names.PathAuthRefresh))
	}
	return out
}

// scanJSTree scans every .js file under jsRoot except the excluded ones and
// returns the scanned files and the problems. A stale exclusion (a file that
// is no longer in the tree) is itself a problem.
func scanJSTree(fsys fs.FS, excluded ...string) (scanned, probs []string, err error) {
	skip := map[string]bool{}
	for _, e := range excluded {
		skip[e] = true
		if _, statErr := fs.Stat(fsys, e); statErr != nil {
			probs = append(probs, fmt.Sprintf("excluded file %s is not in the tree: remove the stale exclusion", e))
		}
	}
	err = fs.WalkDir(fsys, jsRoot, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() || path.Ext(p) != ".js" || skip[p] {
			return nil
		}
		b, rerr := fs.ReadFile(fsys, p)
		if rerr != nil {
			return rerr
		}
		scanned = append(scanned, p)
		probs = append(probs, problems(p, scanJS(string(b)))...)
		return nil
	})
	return scanned, probs, err
}

// 2.1, 2.2: the shipped app.js listens for, fetches and redirects to exactly
// the names the Go side uses.
func TestAppJSMatchesNames(t *testing.T) {
	b, err := fs.ReadFile(web.FS, appJS)
	if err != nil {
		t.Fatalf("read %s: %v", appJS, err)
	}
	calls := scanJS(string(b))
	for _, m := range missingShapes(calls) {
		t.Errorf("%s: %s", appJS, m)
	}
	for _, p := range problems(appJS, calls) {
		t.Error(p)
	}
}

// 2.3: no first-party JS file may name the server by anything but the
// constants, and the scan cannot pass vacuously.
func TestFirstPartyJSOnlyUsesNames(t *testing.T) {
	scanned, probs, err := scanJSTree(web.FS, vendoredHTMX)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	for _, p := range probs {
		t.Error(p)
	}
	hasApp := false
	for _, s := range scanned {
		if s == appJS {
			hasApp = true
		}
		if s == vendoredHTMX {
			t.Errorf("%s was scanned but is the pinned exclusion", s)
		}
	}
	if !hasApp {
		t.Errorf("%s is not among the scanned files %v", appJS, scanned)
	}
}

const goodJS = `
document.body.addEventListener('token-expired', async function () {
  var res = await fetch('/auth/refresh', { method: 'POST' });
  window.location.href = '/dashboard';
});
document.addEventListener('click', function () {});
window.addEventListener('pageshow', function () {});
`

// Each fixture is run through the same scan as the real tree: a gate that
// cannot fail proves nothing.
func TestJSScanDetectsDrift(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int // number of problems
	}{
		{"real shapes are accepted", goodJS, 0},
		{"refresh fetched with GET (no options)", `fetch('/auth/refresh')`, 1},
		{"refresh fetched with an explicit GET", `fetch('/auth/refresh', { method: 'GET' })`, 1},
		{"refresh fetched with another method", `fetch('/auth/refresh', {method:"PUT"})`, 1},
		{"POST on another property is not the method", `fetch('/auth/refresh', { headers: { x: 'method: POST' }, mode: 'POST' })`, 1},
		{"refresh fetched with POST, double quotes", `fetch('/auth/refresh', {method:"POST"})`, 0},
		{"refresh fetched with POST and other flat options", `fetch('/auth/refresh', { credentials: 'same-origin', method: 'POST', })`, 0},
		{"quoted method key", `fetch('/auth/refresh', { 'method': 'POST' })`, 0},
		{"POST then a spread of options", `fetch('/auth/refresh', { method: 'POST', ...opts })`, 1},
		{"POST then a literal spread overriding it", `fetch('/auth/refresh', { method: 'POST', ...{ method: 'GET' } })`, 1},
		{"spread before POST", `fetch('/auth/refresh', { ...opts, method: 'POST' })`, 1},
		{"POST then a later GET override", `fetch('/auth/refresh', { method: 'POST', method: 'GET' })`, 1},
		{"POST twice", `fetch('/auth/refresh', { method: 'POST', method: 'POST' })`, 1},
		{"shorthand method property", `fetch('/auth/refresh', { method })`, 1},
		{"computed method key", `fetch('/auth/refresh', { ['method']: 'POST' })`, 1},
		{"lower-case post", `fetch('/auth/refresh', { method: 'post' })`, 1},
		{"options in a variable", `fetch('/auth/refresh', opts)`, 1},
		{"options built by a call", `fetch('/auth/refresh', Object.assign({ method: 'POST' }, opts))`, 1},
		{"nested object in options", `fetch('/auth/refresh', { method: 'POST', headers: { a: 'b' } })`, 1},
		{"third argument after options", `fetch('/auth/refresh', { method: 'POST' }, extra)`, 1},
		{"commented-out fetch is scanned like code", "// fetch('/other')\n/* window.location.href = '/x'; */\n" + goodJS, 2},
		{"commented-out GET refresh is scanned like code", "// fetch('/auth/refresh')\n" + goodJS, 1},
		{"trailing comment after a call is scanned like code", "fetch('/auth/refresh', { method: 'POST' }); // fetch('/other')", 1},
		{"regex literal with /* does not hide a later fetch", "const delim = /[/*]/;\nfetch('/other');\n", 1},
		{"regex literal with // does not hide a later fetch", "const re = /\\/\\//;\nfetch('/other');\n", 1},
		{"string with /* does not hide a later fetch", "var s = '/*'; fetch('/other');", 1},
		{"URL with slashes in a string is not a comment", "var u = 'http://x'; fetch('/other')", 1},
		{"fetch path typo", `fetch('/auth/refreshh', {method:'POST'});`, 1},
		{"second fetch to another path", goodJS + "\nfetch('/other');\n", 1},
		{"fetch with spaces before the paren", `fetch ( '/other' )`, 1},
		{"fetch argument on the next line", "fetch(\n  '/other'\n)", 1},
		{"double-quoted fetch", `fetch("/other")`, 1},
		{"fetch of a variable", `fetch(url, {})`, 1},
		{"fetch of a template literal", "fetch(`/auth/refresh`)", 1},
		{"fetch of a concatenation", `fetch('/auth/refresh' + q)`, 1},
		{"method call on fetch", `e.fetch(e.request.action, {})`, 1},
		{"href to another page", `window.location.href = '/other';`, 1},
		{"href without spaces", `window.location.href='/other';`, 1},
		{"href from a variable", `window.location.href = next;`, 1},
		{"href comparison is not an assignment", `if (window.location.href == '/other') {}`, 0},
		{"href assigned the right page", `window.location.href = '/dashboard'`, 0},
		{"renamed body listener", `document.body.addEventListener('token-expiredd', f);`, 1},
		{"body listener with a variable event", `document.body.addEventListener(evt, f);`, 1},
		{"body listener with spacing", `document . body . addEventListener ( 'x-other' , f)`, 1},
		{"DOM-only events are out of scope", `document.addEventListener('submit', f); window.addEventListener('pageshow', f);`, 0},
		{"two drifts are two problems", `fetch('/a'); window.location.href = '/b';`, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := problems("fixture.js", scanJS(c.src))
			if len(got) != c.want {
				t.Errorf("got %d problems %v, want %d", len(got), got, c.want)
			}
		})
	}
}

func TestJSScanRefreshFetchExactlyOnce(t *testing.T) {
	// The contract is one refresh request: a second fetch of the refresh
	// path, live or commented out, fails even when both are well-formed.
	for name, src := range map[string]string{
		"second live refresh fetch":      goodJS + "\nfetch('/auth/refresh', { method: 'POST' });\n",
		"second commented refresh fetch": goodJS + "\n// fetch('/auth/refresh', { method: 'POST' });\n",
	} {
		if got := missingShapes(scanJS(src)); len(got) != 1 || !strings.Contains(got[0], "want exactly one") {
			t.Errorf("%s: got %v, want one exactly-one problem", name, got)
		}
	}
	// A GET refresh does not satisfy the fetch shape.
	src := "document.body.addEventListener('token-expired', f); fetch('/auth/refresh'); window.location.href = '/dashboard';"
	if got := missingShapes(scanJS(src)); len(got) != 1 {
		t.Errorf("GET refresh: got %d missing %v, want 1", len(got), got)
	}
	// Nor does a POST overridden by a spread.
	src = "document.body.addEventListener('token-expired', f); fetch('/auth/refresh', { method: 'POST', ...{ method: 'GET' } }); window.location.href = '/dashboard';"
	if got := missingShapes(scanJS(src)); len(got) != 1 {
		t.Errorf("spread override: got %d missing %v, want 1", len(got), got)
	}
}

func TestJSScanRequiresEachShape(t *testing.T) {
	if got := missingShapes(scanJS(goodJS)); len(got) != 0 {
		t.Errorf("good source reported missing: %v", got)
	}
	for name, src := range map[string]string{
		"no listener":        "fetch('/auth/refresh', {method:'POST'}); window.location.href = '/dashboard';",
		"no fetch":           "document.body.addEventListener('token-expired', f); window.location.href = '/dashboard';",
		"no redirect":        "document.body.addEventListener('token-expired', f); fetch('/auth/refresh', {method:'POST'});",
		"listener renamed":   "document.body.addEventListener('expired', f); fetch('/auth/refresh', {method:'POST'}); window.location.href = '/dashboard';",
		"listener on window": "window.addEventListener('token-expired', f); fetch('/auth/refresh', {method:'POST'}); window.location.href = '/dashboard';",
	} {
		if got := missingShapes(scanJS(src)); len(got) != 1 {
			t.Errorf("%s: got %d missing %v, want exactly 1", name, len(got), got)
		}
	}
}

func TestJSScanTreeScopeAndExclusion(t *testing.T) {
	htmx := &fstest.MapFile{Data: []byte(`e.fetch(e.request.action, {}); location.href = e.hx.redirect; fetch(e.request.action)`)}
	tree := func(extra map[string]string, withHTMX bool) fstest.MapFS {
		m := fstest.MapFS{appJS: &fstest.MapFile{Data: []byte(goodJS)}}
		if withHTMX {
			m[vendoredHTMX] = htmx
		}
		for p, src := range extra {
			m[p] = &fstest.MapFile{Data: []byte(src)}
		}
		return m
	}

	t.Run("clean tree with the exclusion passes", func(t *testing.T) {
		scanned, probs, err := scanJSTree(tree(nil, true), vendoredHTMX)
		if err != nil || len(probs) != 0 {
			t.Fatalf("err=%v problems=%v", err, probs)
		}
		if len(scanned) != 1 || scanned[0] != appJS {
			t.Errorf("scanned = %v, want only %s", scanned, appJS)
		}
	})
	t.Run("the same text is reported when the file is not the excluded one", func(t *testing.T) {
		_, probs, _ := scanJSTree(tree(map[string]string{"static/js/other.js": string(htmx.Data)}, true), vendoredHTMX)
		if len(probs) == 0 {
			t.Fatal("non-excluded file with htmx text was not reported")
		}
		for _, p := range probs {
			if !strings.HasPrefix(p, "static/js/other.js:") {
				t.Errorf("unexpected problem %q", p)
			}
		}
	})
	t.Run("without the exclusion the vendored file is reported", func(t *testing.T) {
		_, probs, _ := scanJSTree(tree(nil, true))
		if len(probs) == 0 {
			t.Fatal("vendored htmx text passed the scan with no exclusion")
		}
	})
	t.Run("a new first-party file with a stray fetch fails", func(t *testing.T) {
		_, probs, _ := scanJSTree(tree(map[string]string{"static/js/new.js": "fetch('/other')"}, true), vendoredHTMX)
		if len(probs) != 1 || !strings.HasPrefix(probs[0], "static/js/new.js:1:") {
			t.Errorf("problems = %v", probs)
		}
	})
	t.Run("a file in a subdirectory is scanned", func(t *testing.T) {
		_, probs, _ := scanJSTree(tree(map[string]string{"static/js/lib/x.js": "fetch('/other')"}, true), vendoredHTMX)
		if len(probs) != 1 {
			t.Errorf("problems = %v", probs)
		}
	})
	t.Run("a stale exclusion fails", func(t *testing.T) {
		_, probs, _ := scanJSTree(tree(nil, false), vendoredHTMX)
		if len(probs) != 1 || !strings.Contains(probs[0], "stale exclusion") {
			t.Errorf("problems = %v", probs)
		}
	})
}
