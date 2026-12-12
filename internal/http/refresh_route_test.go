package http_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	httpapp "github.com/softsrv/rowbot/internal/http"
	"github.com/softsrv/rowbot/internal/http/names"
)

// TestRefreshRouteIsPostOnly pins the route app.js calls: POST at
// names.PathAuthRefresh reaches the refresh handler (with no cookies it
// answers its own 401, not the mux's 404 or 405), and any other method is
// refused by the mux with Allow: POST, so the handler is not reachable by GET.
func TestRefreshRouteIsPostOnly(t *testing.T) {
	t.Parallel()
	router := httpapp.NewRouter(context.Background(), httpapp.RouterConfig{
		Renderer:  newRouterTestRenderer(t),
		JWTSecret: routerTestJWTSecret,
	})

	t.Run("POST reaches the handler", func(t *testing.T) {
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, names.PathAuthRefresh, nil))

		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("POST %s = %d, want 401 from the refresh handler", names.PathAuthRefresh, rr.Code)
		}
		if !strings.Contains(rr.Body.String(), "Unauthorized") {
			t.Errorf("body = %q, want the handler's Unauthorized response", rr.Body.String())
		}
	})

	t.Run("GET is refused with Allow: POST", func(t *testing.T) {
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, names.PathAuthRefresh, nil))

		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s = %d, want 405", names.PathAuthRefresh, rr.Code)
		}
		if allow := rr.Header().Get("Allow"); !strings.Contains(allow, http.MethodPost) {
			t.Errorf("Allow = %q, want it to list POST", allow)
		}
	})
}
