// Package main is the fixture module of the deadexports guard tests. Each
// exported func and method is named for the case it stands for.
package main

import (
	"encoding/json"
	"io"
	"net/http"
)

// registry is set by a package-level initializer: a use there is live.
var registry = FromVarInit()

func FromVarInit() int { return 1 }

func main() {
	LiveFromMain()
	_ = registry

	var c Counter
	viaValue := c.ViaValue // a method value is a use
	_ = viaValue

	var s Speaker = Dog{}
	s.Speak()

	// Puppy is function-local: only it implements Walker, by embedding Base
	// (Walk) and Fetcher (Fetch).
	type Puppy struct {
		Base
		Fetcher
	}
	var w Walker = Puppy{}
	w.Walk()
	w.Fetch()

	// Only Wrap[int] implements Runner, and it is never spelled: it exists
	// only as the inferred result of newWrap(1).
	var r Runner = newWrap(1)
	r.Run()
	r.Stop(1)

	// encoding/json calls IsZero through its unexported isZeroer interface.
	_, _ = json.Marshal(optPayload{})

	var p interface{ Ping() } = LiveInline{}
	p.Ping()

	var m Mixed = MixImpl{}
	m.Called()

	useInline(InlineDead{})
	var _ PromoIface = PromoOuter{}
	var _ io.Closer = (*Resource)(nil)
	var _ io.ByteScanner = ScanOuter{}
	var _ http.Handler = Router{}
}

func LiveFromMain() {}

// ---- dead cases ----

// ChainA is dead; ChainB has a use, but only inside the dead ChainA.
func ChainA() { ChainB() }
func ChainB() {}

// SelfOnly is used only by itself.
func SelfOnly() { SelfOnly() }

// Used only by fixture_test.go.
func TestOnlyFunc() {}

type TestOnlyT struct{}

func (TestOnlyT) TestOnlyMethod() {}

// Resource implements io.Closer; Close is exempt, Extra is dead.
type Resource struct{}

func (*Resource) Close() error { return nil }
func (*Resource) Extra()       {}

// Mixed has one called and one uncalled method.
type Mixed interface {
	Called()
	Uncalled()
}
type MixImpl struct{}

func (MixImpl) Called()   {}
func (MixImpl) Uncalled() {}

// DeadIface's only call is inside the dead DeadCaller.
type DeadIface interface{ Dead() }
type DeadImpl struct{}

func (DeadImpl) Dead()       {}
func DeadCaller(d DeadIface) { d.Dead() }

// PromoInner.Promo is promoted into PromoOuter, which implements PromoIface;
// nobody calls PromoIface.Promo.
type PromoIface interface{ Promo() }
type PromoInner struct{}

func (PromoInner) Promo() {}

type PromoOuter struct{ PromoInner }

// InlineDead.Hidden is reached only through an inline interface nobody calls.
type InlineDead struct{}

func (InlineDead) Hidden() {}

func useInline(h interface{ Hidden() }) { _ = h }

// WrongIs is named like an errors.Is hook but has the wrong signature.
type WrongIs struct{}

func (WrongIs) Is(x int) bool { return x > 0 }

// ---- live and exempt cases ----

type Counter struct{}

func (Counter) ViaValue() {}

type Speaker interface{ Speak() }
type Dog struct{}

func (Dog) Speak() {}

// Base.Walk is promoted into the function-local Puppy in main and reached
// through a live Walker call; Base alone does not implement Walker.
type Walker interface {
	Walk()
	Fetch()
}
type Base struct{}

func (Base) Walk() {}

type Fetcher struct{}

func (Fetcher) Fetch() {}

// Runner is implemented only by the instantiation Wrap[int]: Run is promoted
// from RunBase, Stop(T) is declared on the generic type.
type Runner interface {
	Run()
	Stop(int)
}
type RunBase struct{}

func (RunBase) Run() {}

type Wrap[T any] struct {
	RunBase
	v T
}

func (Wrap[T]) Stop(T) {}

func newWrap[T any](v T) Wrap[T] { return Wrap[T]{v: v} }

// Opt satisfies encoding/json's unexported isZeroer; omitzero calls IsZero.
type Opt struct{ set bool }

func (o Opt) IsZero() bool { return !o.set }

type optPayload struct {
	O Opt `json:"o,omitzero"`
}

type LiveInline struct{}

func (LiveInline) Ping() {}

// ErrType implements the universe error and the errors hooks; nothing calls
// any of them.
type ErrType struct{}

func (ErrType) Error() string        { return "e" }
func (ErrType) Is(target error) bool { return target == nil }
func (ErrType) As(target any) bool   { return target == nil }
func (ErrType) Unwrap() error        { return nil }

type MultiErr struct{}

func (MultiErr) Error() string   { return "m" }
func (MultiErr) Unwrap() []error { return nil }

type Named struct{}

func (Named) String() string { return "n" }

// ScanInner alone implements no out-of-module interface; ScanOuter completes
// io.ByteScanner by promotion, which exempts ScanInner.UnreadByte.
type ScanInner struct{}

func (ScanInner) UnreadByte() error { return nil }

type ScanOuter struct{ ScanInner }

func (ScanOuter) ReadByte() (byte, error) { return 0, nil }

// Router implements http.Handler, declared outside the module.
type Router struct{}

func (Router) ServeHTTP(http.ResponseWriter, *http.Request) {}

// helper is unexported and never called, yet a use inside it counts as live.
func helper() { UsedByUnexported() }

func UsedByUnexported() {}

// OnlyFromGenerated is handwritten; its only reference is in gen.go, which
// does not count as a caller.
func OnlyFromGenerated() {}
