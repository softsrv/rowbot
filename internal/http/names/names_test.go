package names_test

import (
	"testing"

	"github.com/softsrv/rowbot/internal/http/names"
)

// The refresh-contract values are what the browser and the server exchange:
// a changed value must be a deliberate edit here, not a side effect.
func TestWireValues(t *testing.T) {
	for _, c := range []struct{ name, got, want string }{
		{"EventTokenExpired", names.EventTokenExpired, "token-expired"},
		{"PathAuthRefresh", names.PathAuthRefresh, "/auth/refresh"},
		{"PathDashboard", names.PathDashboard, "/dashboard"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
}

// The values are the wire contract with browsers already holding cookies:
// changing one logs every user out and orphans the legacy-path cleanup.
func TestSessionCookieWireValues(t *testing.T) {
	if names.AccessTokenCookie != "access_token" {
		t.Errorf("AccessTokenCookie = %q, want access_token", names.AccessTokenCookie)
	}
	if names.RefreshTokenCookie != "refresh_token" {
		t.Errorf("RefreshTokenCookie = %q, want refresh_token", names.RefreshTokenCookie)
	}
}
