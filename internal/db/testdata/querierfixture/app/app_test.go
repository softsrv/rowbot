package app

import (
	"testing"

	"example.com/querierfixture/db"
)

// TestOnly is called here and nowhere else: tests are not callers.
func TestUse(t *testing.T) {
	_ = (&db.Queries{}).TestOnly()
}
