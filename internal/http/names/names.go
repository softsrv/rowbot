// Package names is the single owner of names that several packages, or Go and
// the browser, must agree on. It imports nothing from this module so that
// handlers, middleware and the router can all depend on it without a cycle.
package names

// Session cookie names. These are the wire values browsers store and send.
const (
	AccessTokenCookie  = "access_token"
	RefreshTokenCookie = "refresh_token"
)

// The Go/JS refresh contract. web/static/js/app.js cannot import these, so
// jscontract_test.go reads the shipped file and checks it against them.
const (
	// EventTokenExpired is the htmx event the server fires (HX-Trigger) on an
	// expired session; app.js listens for it on document.body.
	EventTokenExpired = "token-expired"
	// PathAuthRefresh is the route app.js POSTs to for a silent refresh.
	PathAuthRefresh = "/auth/refresh"
	// PathDashboard is where app.js sends the user when the refresh fails.
	PathDashboard = "/dashboard"
)
