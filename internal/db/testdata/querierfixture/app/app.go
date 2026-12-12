// Package app is the consumer side of the fixture.
package app

import "example.com/querierfixture/db"

// Fetcher is an interface *db.Queries implements.
type Fetcher interface {
	ViaIface() error
	ViaFetcherHandler() error
	ViaWideFetcher() error
}

// WideFetcher embeds Fetcher and adds nothing, so *db.Queries implements it.
type WideFetcher interface {
	Fetcher
}

// FetcherHandler embeds Fetcher plus a method *db.Queries lacks, so
// *db.Queries does not implement it: a call through it is not a caller.
type FetcherHandler interface {
	Fetcher
	Extra() error
}

// QuerierHandler embeds db.Querier plus a method *db.Queries lacks.
type QuerierHandler interface {
	db.Querier
	Extra() error
}

// Handler is handler-style: HandlerOnly takes an argument, so *db.Queries
// does not implement it.
type Handler interface {
	HandlerOnly(n int) error
}

// Wrapper has a method named like a Querier method but is not typed from db.
type Wrapper struct{}

func (Wrapper) SameName() error { return nil }

// Store embeds db.Queries, so ViaEmbed is promoted onto it.
type Store struct{ *db.Queries }

// Outer embeds Store, so ViaDeepEmbed is promoted through two levels.
type Outer struct{ Store }

// HandlerHolder embeds FetcherHandler: its promoted ViaFetcherHandler still
// lands on an interface *db.Queries does not implement.
type HandlerHolder struct{ FetcherHandler }

func Use(q *db.Queries, s Store, f Fetcher, h Handler, w Wrapper) {
	_ = q.Direct()
	_ = s.ViaEmbed()
	_ = f.ViaIface()
	_ = h.HandlerOnly(1)
	_ = w.SameName()
}

func UseEmbedded(o *Outer, wf WideFetcher, fh FetcherHandler, qh QuerierHandler, hh HandlerHolder) {
	_ = o.ViaDeepEmbed()
	_ = wf.ViaWideFetcher()
	_ = fh.ViaFetcherHandler()
	_ = hh.ViaFetcherHandler()
	_ = qh.ViaQuerierHandler()
}
