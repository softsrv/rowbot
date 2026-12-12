// Package names is the single owner of names that several packages, or Go and
// the browser, must agree on. It imports nothing from this module so that
// handlers, middleware and the router can all depend on it without a cycle.
package names

// Session cookie names. These are the wire values browsers store and send.
const (
	AccessTokenCookie  = "access_token"
	RefreshTokenCookie = "refresh_token"
)
