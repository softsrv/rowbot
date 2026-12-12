// Package broken does not type-check: the guard must fail on it, not pass
// with no findings.
package broken

var x int = "not an int"
