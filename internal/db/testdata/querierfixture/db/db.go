// Package db stands in for internal/db: a Queries type and the Querier
// interface sqlc would emit for it.
package db

type Queries struct{}

type Querier interface {
	Direct() error
	ViaEmbed() error
	ViaIface() error
	SameName() error
	HandlerOnly() error
	TestOnly() error
	Allowed() error
}

var _ Querier = (*Queries)(nil)

func (*Queries) Direct() error      { return nil }
func (*Queries) ViaEmbed() error    { return nil }
func (*Queries) ViaIface() error    { return nil }
func (*Queries) SameName() error    { return nil }
func (*Queries) HandlerOnly() error { return nil }
func (*Queries) TestOnly() error    { return nil }
func (*Queries) Allowed() error     { return nil }
