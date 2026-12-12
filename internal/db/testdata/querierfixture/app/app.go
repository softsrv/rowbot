// Package app is the consumer side of the fixture.
package app

import "example.com/querierfixture/db"

// Fetcher is an interface *db.Queries implements.
type Fetcher interface {
	ViaIface() error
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

func Use(q *db.Queries, s Store, f Fetcher, h Handler, w Wrapper) {
	_ = q.Direct()
	_ = s.ViaEmbed()
	_ = f.ViaIface()
	_ = h.HandlerOnly(1)
	_ = w.SameName()
}
