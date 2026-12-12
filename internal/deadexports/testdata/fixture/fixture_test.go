package main

import "testing"

// A use from a test file does not make a declaration live.
func TestOnly(t *testing.T) {
	TestOnlyFunc()
	TestOnlyT{}.TestOnlyMethod()
}
