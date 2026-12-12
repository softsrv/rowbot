package deadexports

import (
	"errors"
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// moduleAllowlist names exported funcs and methods that are deliberately
// unreached, full name (types.Func.FullName) -> reason. It must stay empty
// unless a reason is written here; an entry that is not a finding of an
// allowlist-free run (gone, used or exempt) or has no reason fails the test.
var moduleAllowlist = map[string]string{}

// excludedDirs are module-relative package directories the guard skips as
// candidates: internal/db is sqlc output, guarded by its own test.
var excludedDirs = []string{"internal/db"}

// finding is one exported func or method nothing live reaches.
type finding struct{ Name, Pos string }

// result is what analyze decided: every candidate it examined and the
// subset no live code reaches. Both are sorted by name.
type result struct {
	Candidates []string
	Findings   []finding
}

// cand is one exported func or method declared in the module.
type cand struct {
	fn     *types.Func
	pos    string
	exempt bool // reached from outside the module, so a live root
	live   bool
	out    []*types.Func // candidates its body uses
}

// analyze type-checks the module at dir (the packages matching patterns,
// minus the module-relative directories in exclude) and decides which
// exported funcs and methods no live code reaches. Live code is anything
// outside a candidate in a handwritten file: unexported declarations,
// package-level initializers, excluded packages and exempt methods. A
// generated file is neither a candidate nor a caller. A candidate is
// live when some live code uses it, or a live candidate does; uses inside
// dead candidates, including calls to itself, count for nothing. Test files
// are never loaded, so they do not count as uses.
//
// A selector on an interface (named, inline, embedded in a struct, or a type
// parameter's constraint) is a use of the method on every module named type
// that implements that interface (package-level, function-local or a generic
// instantiation), found by method lookup so a promoted method is credited to
// the type that declares it. A method is exempt when its type implements an
// interface declared outside the module (the universe error, or any
// interface a loaded dependency declares or spells, exported or not) that
// has the method, or when it has the signature of an errors.Is/As/Unwrap hook.
//
// Not covered: build-tagged files, reflection and string dispatch other than
// through a dependency's interface, and exported struct fields.
// A load or type error, or zero candidates, is an error, never "no findings".
func analyze(dir string, patterns, exclude []string) (*result, error) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
			packages.NeedImports | packages.NeedDeps | packages.NeedTypes |
			packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedModule,
		Dir:   dir,
		Tests: false,
		Env:   append(os.Environ(), "GOWORK=off"),
	}
	roots, err := packages.Load(cfg, patterns...)
	if err != nil {
		return nil, fmt.Errorf("load %v: %w", patterns, err)
	}
	var errs []string
	packages.Visit(roots, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			errs = append(errs, fmt.Sprintf("%s: %v", p.PkgPath, e))
		}
	})
	if len(errs) > 0 {
		sort.Strings(errs)
		return nil, errors.New("load or type errors: " + strings.Join(errs, "; "))
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("no packages match %v", patterns)
	}

	a := &analysis{implCache: map[*types.Interface][]types.Type{}, cands: map[*types.Func]*cand{}}
	a.index(roots)

	excluded := map[string]bool{}
	for _, e := range exclude {
		excluded[e] = true
	}
	for _, p := range roots {
		if !excluded[relDir(p)] {
			a.collect(p)
		}
	}
	if len(a.cands) == 0 {
		return nil, fmt.Errorf("no exported funcs or methods examined in %v", patterns)
	}
	a.exemptions()
	live := map[*types.Func]bool{}
	for _, p := range roots {
		a.walk(p, live)
	}
	return a.decide(live), nil
}

type analysis struct {
	external  []*types.Interface // interfaces declared or spelled outside the module
	named     []types.Type       // *N for each module named non-interface type or instance
	cands     map[*types.Func]*cand
	implCache map[*types.Interface][]types.Type
}

// relDir is the package directory relative to its module, "." for the root.
func relDir(p *packages.Package) string {
	if p.Module == nil {
		return p.PkgPath
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(p.PkgPath, p.Module.Path), "/")
	if rel == "" {
		return "."
	}
	return rel
}

// index gathers every named non-interface type declared in the module and
// every interface declared outside it.
//
// Module types are every concrete named type declared in a module package
// that the type checker recorded anywhere in a module package: the type of
// every expression (types.Info.Types), of every defined and used object, and
// of every instance, each unwrapped through the types it is spelled from
// (parts). So a function-local wrapper, Wrap[int] spelled out, and Wrap[int]
// that exists only as the inferred result of a generic call are all
// implementers. A generic origin, or an instance whose arguments hold type
// parameters, is skipped: its concrete instances stand for it.
//
// External interfaces are discovered by method set, never by name: the
// universe error plus every interface type a dependency declares or spells
// (named, unexported such as encoding/json's isZeroer, function-local, or an
// inline literal), deduplicated by identity.
func (a *analysis) index(roots []*packages.Package) {
	a.external = append(a.external, types.Universe.Lookup("error").Type().Underlying().(*types.Interface))
	modPath := ""
	for _, p := range roots {
		if p.Module != nil {
			modPath = p.Module.Path
			break
		}
	}
	inModule := func(p *packages.Package) bool {
		if p.Module != nil {
			return p.Module.Path == modPath
		}
		for _, r := range roots {
			if r == p {
				return true
			}
		}
		return false
	}
	ix := &implIndex{module: map[*types.Package]bool{}, seen: map[types.Type]bool{}}
	packages.Visit(roots, nil, func(p *packages.Package) {
		if p.Types != nil && inModule(p) {
			ix.module[p.Types] = true
		}
	})
	seenIface := map[string][]*types.Interface{}
	addIface := func(t types.Type) {
		if t == nil {
			return
		}
		it, ok := t.Underlying().(*types.Interface)
		if !ok || it.NumMethods() == 0 {
			return
		}
		var key []string
		for i := 0; i < it.NumMethods(); i++ {
			key = append(key, it.Method(i).Id())
		}
		k := strings.Join(key, ",")
		for _, prev := range seenIface[k] {
			if types.Identical(prev, it) {
				return
			}
		}
		seenIface[k] = append(seenIface[k], it)
		a.external = append(a.external, it)
	}
	packages.Visit(roots, nil, func(p *packages.Package) {
		if p.Types == nil {
			return
		}
		if inModule(p) {
			if p.TypesInfo == nil {
				return
			}
			for _, tv := range p.TypesInfo.Types {
				ix.add(tv.Type)
			}
			for _, obj := range p.TypesInfo.Defs {
				if obj != nil {
					ix.add(obj.Type())
				}
			}
			for _, obj := range p.TypesInfo.Uses {
				ix.add(obj.Type())
			}
			for _, inst := range p.TypesInfo.Instances {
				ix.add(inst.Type)
			}
			return
		}
		for _, name := range p.Types.Scope().Names() {
			if tn, ok := p.Types.Scope().Lookup(name).(*types.TypeName); ok {
				addIface(tn.Type())
			}
		}
		if p.TypesInfo == nil {
			return
		}
		for _, obj := range p.TypesInfo.Defs {
			if tn, ok := obj.(*types.TypeName); ok {
				addIface(tn.Type())
			}
		}
		for _, tv := range p.TypesInfo.Types {
			addIface(tv.Type)
		}
	})
	a.named = ix.named
}

// implIndex collects every concrete named non-interface type declared in a
// module package that occurs anywhere inside the types it is handed.
type implIndex struct {
	module map[*types.Package]bool
	seen   map[types.Type]bool
	named  []types.Type // *N for each collected named type
}

// add records the module named types in t and in every type it is built
// from (see parts). A generic type whose arguments are or hold type
// parameters is not concrete: it is walked but not recorded.
func (ix *implIndex) add(t types.Type) {
	if t == nil || ix.seen[t] {
		return
	}
	ix.seen[t] = true
	for _, c := range parts(t) {
		ix.add(c)
	}
	n, ok := t.(*types.Named)
	if !ok || !ix.module[n.Obj().Pkg()] || hasTypeParam(n, map[types.Type]bool{}) {
		return
	}
	if n.TypeParams().Len() > 0 && n.TypeArgs().Len() == 0 {
		return // an uninstantiated generic type; its instances stand for it
	}
	ix.add(n.Underlying())
	if _, isIface := n.Underlying().(*types.Interface); !isIface {
		ix.named = append(ix.named, types.NewPointer(n))
	}
}

// parts returns the types t is spelled from: the element of a pointer,
// slice, array or chan, a map's key and element, a signature's params and
// results, a tuple's or struct's member types, an interface's method
// signatures, an alias's target and a named type's type arguments.
func parts(t types.Type) []types.Type {
	var out []types.Type
	switch t := t.(type) {
	case *types.Alias:
		out = append(out, types.Unalias(t))
	case *types.Pointer:
		out = append(out, t.Elem())
	case *types.Slice:
		out = append(out, t.Elem())
	case *types.Array:
		out = append(out, t.Elem())
	case *types.Chan:
		out = append(out, t.Elem())
	case *types.Map:
		out = append(out, t.Key(), t.Elem())
	case *types.Signature:
		out = append(out, t.Params(), t.Results())
	case *types.Tuple:
		for i := 0; i < t.Len(); i++ {
			out = append(out, t.At(i).Type())
		}
	case *types.Struct:
		for i := 0; i < t.NumFields(); i++ {
			out = append(out, t.Field(i).Type())
		}
	case *types.Interface:
		for i := 0; i < t.NumMethods(); i++ {
			out = append(out, t.Method(i).Type())
		}
	case *types.Named:
		for i := 0; i < t.TypeArgs().Len(); i++ {
			out = append(out, t.TypeArgs().At(i))
		}
	}
	return out
}

// hasTypeParam reports whether t is or is spelled from a type parameter.
func hasTypeParam(t types.Type, seen map[types.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	if _, ok := t.(*types.TypeParam); ok {
		return true
	}
	for _, c := range parts(t) {
		if c != nil && hasTypeParam(c, seen) {
			return true
		}
	}
	return false
}

// collect records p's exported funcs and methods outside generated files.
func (a *analysis) collect(p *packages.Package) {
	for _, f := range p.Syntax {
		if ast.IsGenerated(f) {
			continue
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || !fd.Name.IsExported() {
				continue
			}
			fn, ok := p.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			pos := p.Fset.Position(fd.Name.Pos())
			a.cands[fn] = &cand{fn: fn, pos: fmt.Sprintf("%s:%d", filepath.Base(pos.Filename), pos.Line)}
		}
	}
}

// implementers returns the module types (as pointers) whose method set
// satisfies iface.
func (a *analysis) implementers(iface *types.Interface) []types.Type {
	if got, ok := a.implCache[iface]; ok {
		return got
	}
	var out []types.Type
	for _, t := range a.named {
		if types.Implements(t, iface) {
			out = append(out, t)
		}
	}
	a.implCache[iface] = out
	return out
}

// lookup finds the method named like fn on t, which may be promoted from an
// embedded field: the result is the declaring method.
func lookup(t types.Type, fn *types.Func) *types.Func {
	obj, _, _ := types.LookupFieldOrMethod(t, true, fn.Pkg(), fn.Name())
	if m, ok := obj.(*types.Func); ok {
		return m.Origin()
	}
	return nil
}

// exemptions marks methods reached from outside the module.
func (a *analysis) exemptions() {
	for _, it := range a.external {
		for _, impl := range a.implementers(it) {
			for i := 0; i < it.NumMethods(); i++ {
				if m := lookup(impl, it.Method(i)); m != nil {
					if c := a.cands[m]; c != nil {
						c.exempt = true
					}
				}
			}
		}
	}
	for _, c := range a.cands {
		if isErrorsHook(c.fn) {
			c.exempt = true
		}
	}
}

// isErrorsHook reports whether fn is a method with the signature of an
// errors.Is, errors.As or errors.Unwrap hook.
func isErrorsHook(fn *types.Func) bool {
	sig := fn.Type().(*types.Signature)
	if sig.Recv() == nil {
		return false
	}
	errT := types.Universe.Lookup("error").Type()
	anyT := types.Universe.Lookup("any").Type()
	params, results := sig.Params(), sig.Results()
	switch fn.Name() {
	case "Is":
		return params.Len() == 1 && types.Identical(params.At(0).Type(), errT) &&
			results.Len() == 1 && types.Identical(results.At(0).Type(), types.Typ[types.Bool])
	case "As":
		return params.Len() == 1 && types.Identical(params.At(0).Type(), anyT) &&
			results.Len() == 1 && types.Identical(results.At(0).Type(), types.Typ[types.Bool])
	case "Unwrap":
		if params.Len() != 0 || results.Len() != 1 {
			return false
		}
		rt := results.At(0).Type()
		return types.Identical(rt, errT) || types.Identical(rt, types.NewSlice(errT))
	}
	return false
}

// walk records, for every use of a candidate in p, who uses it: a live root
// (an unexported declaration, an initializer, an exempt method) or the
// candidate whose body holds the use. Generated files are skipped whole: a
// reference from generated code is not a caller.
func (a *analysis) walk(p *packages.Package, live map[*types.Func]bool) {
	for _, f := range p.Syntax {
		if ast.IsGenerated(f) {
			continue
		}
		for _, d := range f.Decls {
			var owner *cand
			if fd, ok := d.(*ast.FuncDecl); ok {
				if fn, ok := p.TypesInfo.Defs[fd.Name].(*types.Func); ok {
					if c := a.cands[fn]; c != nil && !c.exempt {
						owner = c
					}
				}
			}
			use := func(target *types.Func) {
				if a.cands[target] == nil {
					return
				}
				if owner == nil {
					live[target] = true
				} else {
					owner.out = append(owner.out, target)
				}
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if sel := p.TypesInfo.Selections[n]; sel != nil {
						a.selection(sel, use)
					}
				case *ast.Ident:
					if fn, ok := p.TypesInfo.Uses[n].(*types.Func); ok && fn.Type().(*types.Signature).Recv() == nil {
						use(fn.Origin())
					}
				}
				return true
			})
		}
	}
}

// selection reports the method uses a selector stands for: the method
// itself, or, on an interface, the method on each module type implementing it.
func (a *analysis) selection(sel *types.Selection, use func(*types.Func)) {
	fn, ok := sel.Obj().(*types.Func)
	if !ok {
		return
	}
	holder := methodHolder(sel)
	if holder != nil {
		if iface, ok := holder.Underlying().(*types.Interface); ok {
			for _, impl := range a.implementers(iface) {
				if m := lookup(impl, fn); m != nil {
					use(m)
				}
			}
			return
		}
	}
	use(fn.Origin())
}

// methodHolder follows the selection's embedding path from the receiver at
// the use site to the type that holds the method; nil if it cannot.
func methodHolder(sel *types.Selection) types.Type {
	t := sel.Recv()
	idx := sel.Index()
	for _, i := range idx[:len(idx)-1] {
		if p, ok := types.Unalias(t).(*types.Pointer); ok {
			t = p.Elem()
		}
		st, ok := t.Underlying().(*types.Struct)
		if !ok || i >= st.NumFields() {
			return nil
		}
		t = st.Field(i).Type()
	}
	return t
}

// decide propagates liveness from the live roots and returns the rest.
func (a *analysis) decide(live map[*types.Func]bool) *result {
	var queue []*types.Func
	for fn := range live {
		queue = append(queue, fn)
	}
	for _, c := range a.cands {
		if c.exempt {
			c.live = true
		}
	}
	for len(queue) > 0 {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		c := a.cands[fn]
		if c.live && !live[fn] {
			continue
		}
		c.live = true
		for _, next := range c.out {
			if !a.cands[next].live {
				queue = append(queue, next)
			}
		}
	}
	res := &result{}
	for _, c := range a.cands {
		res.Candidates = append(res.Candidates, c.fn.FullName())
		if !c.live {
			res.Findings = append(res.Findings, finding{Name: c.fn.FullName(), Pos: c.pos})
		}
	}
	sort.Strings(res.Candidates)
	sort.Slice(res.Findings, func(i, j int) bool { return res.Findings[i].Name < res.Findings[j].Name })
	return res
}

// guard runs analyze and applies allow: findings not allowlisted are
// reported, and so is every allowlist entry that is stale (not a finding of
// the allowlist-free run) or has no reason.
func guard(dir string, patterns, exclude []string, allow map[string]string) ([]string, error) {
	res, err := analyze(dir, patterns, exclude)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	var out []string
	for _, f := range res.Findings {
		found[f.Name] = true
		if reason, ok := allow[f.Name]; ok && reason != "" {
			continue
		}
		out = append(out, fmt.Sprintf("unreached exported %s (%s)", f.Name, f.Pos))
	}
	for name, reason := range allow {
		switch {
		case reason == "":
			out = append(out, fmt.Sprintf("stale allowlist entry %s: empty reason", name))
		case !found[name]:
			out = append(out, fmt.Sprintf("stale allowlist entry %s: not an unreached export (gone, used or exempt)", name))
		}
	}
	sort.Strings(out)
	return out, nil
}

// TestModuleHasNoUnreachedExports is claim 2.1: the real module, with its
// allowlist, has no exported func or method that only tests, itself, other
// dead declarations or an uncalled interface method reach.
func TestModuleHasNoUnreachedExports(t *testing.T) {
	res, err := analyze("../..", []string{"./..."}, excludedDirs)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Candidates) == 0 {
		t.Fatal("examined zero candidates")
	}
	findings, err := guard("../..", []string{"./..."}, excludedDirs, moduleAllowlist)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		t.Error(f)
	}
}

func TestModuleAllowlistEmpty(t *testing.T) {
	if len(moduleAllowlist) != 0 {
		t.Fatalf("moduleAllowlist must be empty, has %d entries", len(moduleAllowlist))
	}
}

const fx = "example.com/deadfixture."

func fixture(t *testing.T) *result {
	t.Helper()
	res, err := analyze("testdata/fixture", []string{"./..."}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func names(fs []finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Name)
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// TestFixtureFindings is claim 2.2: the guard reports exactly the dead set.
func TestFixtureFindings(t *testing.T) {
	want := []string{
		fx + "ChainA",
		fx + "ChainB",
		fx + "DeadCaller",
		fx + "OnlyFromGenerated",
		fx + "SelfOnly",
		fx + "TestOnlyFunc",
		"(" + fx + "DeadImpl).Dead",
		"(" + fx + "InlineDead).Hidden",
		"(" + fx + "MixImpl).Uncalled",
		"(" + fx + "PromoInner).Promo",
		"(" + fx + "TestOnlyT).TestOnlyMethod",
		"(" + fx + "WrongIs).Is",
		"(*" + fx + "Resource).Extra",
	}
	sort.Strings(want)
	got := names(fixture(t).Findings)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("findings:\n got  %q\n want %q", got, want)
	}
}

// TestFixtureNotReported is the other half of claim 2.2: each live or
// exempt case is a candidate the guard examined and did not report.
func TestFixtureNotReported(t *testing.T) {
	res := fixture(t)
	got := names(res.Findings)
	for _, name := range []string{
		fx + "LiveFromMain",            // used from main
		fx + "FromVarInit",             // only a package-level var initializer
		fx + "UsedByUnexported",        // used from an unexported func
		"(" + fx + "Counter).ViaValue", // method value
		"(" + fx + "Dog).Speak",        // implementer of a live interface call
		"(" + fx + "Base).Walk",        // promoted into a function-local implementer
		"(" + fx + "Fetcher).Fetch",    // promoted into a function-local implementer
		"(" + fx + "RunBase).Run",      // promoted into Wrap[int], an inferred call result
		"(" + fx + "Wrap[T]).Stop",     // declared on a generic, live via inferred Wrap[int]
		"(" + fx + "LiveInline).Ping",  // live inline interface call
		"(" + fx + "MixImpl).Called",
	} {
		if !contains(res.Candidates, name) {
			t.Errorf("%s is not a candidate", name)
		}
		if contains(got, name) {
			t.Errorf("%s reported although live", name)
		}
	}
	if contains(res.Candidates, fx+"GeneratedFunc") {
		t.Error("GeneratedFunc in a generated file is a candidate")
	}
}

// TestFixtureExemptions is claim 2.3: out-of-module interface implementers
// and errors hooks are candidates the guard does not report.
func TestFixtureExemptions(t *testing.T) {
	res := fixture(t)
	got := names(res.Findings)
	for _, name := range []string{
		"(" + fx + "ErrType).Error", // universe error
		"(" + fx + "ErrType).Is",
		"(" + fx + "ErrType).As",
		"(" + fx + "ErrType).Unwrap",
		"(" + fx + "MultiErr).Error",
		"(" + fx + "MultiErr).Unwrap",  // Unwrap() []error
		"(" + fx + "Named).String",     // fmt.Stringer
		"(*" + fx + "Resource).Close",  // io.Closer
		"(" + fx + "Router).ServeHTTP", // http.Handler
		"(" + fx + "ScanOuter).ReadByte",
		"(" + fx + "ScanInner).UnreadByte", // io.ByteScanner reached by promotion
		"(" + fx + "Opt).IsZero",           // encoding/json's unexported isZeroer
	} {
		if !contains(res.Candidates, name) {
			t.Errorf("%s is not a candidate", name)
		}
		if contains(got, name) {
			t.Errorf("%s reported although exempt", name)
		}
	}
}

// TestFixtureAllowlist is claim 2.4 on the fixture.
func TestFixtureAllowlist(t *testing.T) {
	allow := map[string]string{
		fx + "ChainA":           "fixture: deliberately dead",
		fx + "LiveFromMain":     "stale: used",
		fx + "Missing":          "stale: gone",
		fx + "SelfOnly":         "",
		"(" + fx + "Dog).Speak": "stale: used",
	}
	got, err := guard("testdata/fixture", []string{"./..."}, nil, allow)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range got {
		if strings.Contains(f, "ChainA") && strings.HasPrefix(f, "unreached") {
			t.Errorf("allowlisted ChainA reported: %s", f)
		}
	}
	for _, want := range []string{
		"stale allowlist entry " + fx + "LiveFromMain: not an unreached export",
		"stale allowlist entry " + fx + "Missing: not an unreached export",
		"stale allowlist entry " + fx + "SelfOnly: empty reason",
		"stale allowlist entry (" + fx + "Dog).Speak: not an unreached export",
		"unreached exported " + fx + "SelfOnly (",
		"unreached exported " + fx + "ChainB (",
	} {
		if !anyPrefix(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	// 4 stale lines, plus every fixture finding except the suppressed ChainA.
	if want := 4 + len(fixture(t).Findings) - 1; len(got) != want {
		t.Errorf("got %d lines, want %d: %q", len(got), want, got)
	}
}

func anyPrefix(list []string, prefix string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// TestBrokenModuleFails is claim 2.5: a type error is an error, never a pass
// with no findings, and so is a run that examines nothing.
func TestBrokenModuleFails(t *testing.T) {
	res, err := analyze("testdata/broken", []string{"./..."}, nil)
	if err == nil {
		t.Fatalf("broken module analyzed without error: %+v", res)
	}
	if !strings.Contains(err.Error(), "not an int") && !strings.Contains(err.Error(), "cannot use") {
		t.Errorf("error does not name the type error: %v", err)
	}
	if _, err := analyze("testdata/fixture", []string{"./..."}, []string{"."}); err == nil {
		t.Error("a run with every package excluded examined zero candidates without error")
	}
}
