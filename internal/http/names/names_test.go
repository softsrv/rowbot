package names_test

import (
	"testing"

	"github.com/softsrv/rowbot/internal/http/names"
)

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
