package http_test

import (
	"bytes"
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/rowbot/internal/auth"
	httpapp "github.com/softsrv/rowbot/internal/http"
	"github.com/softsrv/rowbot/internal/http/handlers"
)

const routerTestJWTSecret = "router-test-secret-that-is-at-least-32-bytes!!"

var routerTestTemplateFS = fstest.MapFS{
	"templates/base.html": &fstest.MapFile{Data: []byte(
		`{{define "base.html"}}<!doctype html><html><body>{{block "content" .}}{{end}}</body></html>{{end}}`,
	)},
	"templates/landing.html": &fstest.MapFile{Data: []byte(
		`{{define "content"}}landing{{end}}`,
	)},
	"templates/terms.html": &fstest.MapFile{Data: []byte(
		`{{define "content"}}terms{{end}}`,
	)},
	"templates/privacy.html": &fstest.MapFile{Data: []byte(
		`{{define "content"}}privacy{{end}}`,
	)},
	"templates/pricing.html": &fstest.MapFile{Data: []byte(
		`{{define "content"}}pricing{{end}}`,
	)},
}

func newRouterTestRenderer(t *testing.T) *handlers.TemplateRenderer {
	t.Helper()
	base, err := template.ParseFS(routerTestTemplateFS, "templates/base.html")
	if err != nil {
		t.Fatalf("parse base template: %v", err)
	}
	return handlers.NewTemplateRenderer(base, routerTestTemplateFS, "templates")
}

func newRouterTestToken(t *testing.T, expiry time.Duration) string {
	t.Helper()
	tp, err := auth.IssueAccessToken(uuid.New(), "test@example.com", routerTestJWTSecret, expiry)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}
	return tp.AccessToken
}

// TestLandingPage_MissingTokenWithRefreshCookieAttemptsSilentRefresh guards
// against the landing page ("/") stranding a visitor with an expired access
// token: unlike every route behind authMW, "/" does its own inline check for
// a valid access_token cookie rather than going through
// middleware.Authenticate, so it must independently mirror that middleware's
// refresh-token recovery path or a session that expired while sitting on "/"
// never gets a chance to recover.
func TestLandingPage_MissingTokenWithRefreshCookieAttemptsSilentRefresh(t *testing.T) {
	t.Parallel()
	router := httpapp.NewRouter(context.Background(), httpapp.RouterConfig{
		Renderer:  newRouterTestRenderer(t),
		JWTSecret: routerTestJWTSecret,
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "refresh_token", Value: "rt-123"})
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	if rr.Code != http.StatusFound {
		t.Errorf("got %d, want 302", rr.Code)
	}
	if got := rr.Header().Get("Location"); got != "/auth/silent-refresh?next=/dashboard" {
		t.Errorf("redirect = %q, want silent-refresh with next=/dashboard", got)
	}
}

func TestLandingPage_NoCookiesShowsLandingPage(t *testing.T) {
	t.Parallel()
	router := httpapp.NewRouter(context.Background(), httpapp.RouterConfig{
		Renderer:  newRouterTestRenderer(t),
		JWTSecret: routerTestJWTSecret,
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("got %d, want 200", rr.Code)
	}
}

func TestLandingPage_ValidAccessTokenRedirectsToDashboard(t *testing.T) {
	t.Parallel()
	router := httpapp.NewRouter(context.Background(), httpapp.RouterConfig{
		Renderer:  newRouterTestRenderer(t),
		JWTSecret: routerTestJWTSecret,
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "access_token", Value: newRouterTestToken(t, 15*time.Minute)})
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	if rr.Code != http.StatusFound {
		t.Errorf("got %d, want 302", rr.Code)
	}
	if got := rr.Header().Get("Location"); got != "/dashboard" {
		t.Errorf("redirect = %q, want /dashboard", got)
	}
}

// TestUnmatchedPathReturns404 guards against "GET /" silently reverting to a
// net/http ServeMux subtree match (matching every unmatched path, not just
// "/") — without the "{$}" exact-path anchor, bot-scan noise like
// /wp-admin/install.php would run the full landing-page handler (including
// its cookie/JWT checks) instead of getting a plain 404.
func TestUnmatchedPathReturns404(t *testing.T) {
	t.Parallel()
	router := httpapp.NewRouter(context.Background(), httpapp.RouterConfig{
		Renderer:  newRouterTestRenderer(t),
		JWTSecret: routerTestJWTSecret,
	})

	req := httptest.NewRequest(http.MethodGet, "/wp-admin/install.php", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("got %d, want 404", rr.Code)
	}
}

// TestRobotsTxt guards it being served at the root path (not just under
// /static/, which crawlers don't look at) with the correct content type.
func TestRobotsTxt(t *testing.T) {
	t.Parallel()
	router := httpapp.NewRouter(context.Background(), httpapp.RouterConfig{
		Renderer:  newRouterTestRenderer(t),
		JWTSecret: routerTestJWTSecret,
	})

	req := httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("got %d, want 200", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/plain; charset=utf-8", ct)
	}
	if !strings.Contains(rr.Body.String(), "User-agent: *") {
		t.Errorf("body missing expected content, got: %s", rr.Body.String())
	}
}

func TestDashboardServerChannelDeleteRouteIsRegistered(t *testing.T) {
	t.Parallel()
	router := httpapp.NewRouter(context.Background(), httpapp.RouterConfig{
		Renderer:  newRouterTestRenderer(t),
		JWTSecret: routerTestJWTSecret,
	})

	req := httptest.NewRequest(http.MethodDelete, "/dashboard/servers/guild-1/channel", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	if rr.Code == http.StatusNotFound || rr.Code == http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /dashboard/servers/{guildID}/channel was not routed, status = %d", rr.Code)
	}
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want auth redirect from registered protected route", rr.Code)
	}
}

func TestPublicInformationalPagesArePublic(t *testing.T) {
	t.Parallel()
	router := httpapp.NewRouter(context.Background(), httpapp.RouterConfig{
		Renderer:  newRouterTestRenderer(t),
		JWTSecret: routerTestJWTSecret,
	})

	for _, path := range []string{"/terms", "/privacy", "/pricing"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Errorf("%s: got %d, want 200", path, rr.Code)
		}
	}
}

// TestConcept2WebhookWithoutRowingService guards the router passing a nil
// *app.RowingService to the webhook handler as a typed nil: the handler's
// "no rowing service configured" branch would be skipped and the delivery
// would panic on the nil receiver instead. Not parallel: it swaps the
// process-global default logger.
func TestConcept2WebhookWithoutRowingService(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	router := httpapp.NewRouter(context.Background(), httpapp.RouterConfig{
		Renderer:  newRouterTestRenderer(t),
		JWTSecret: routerTestJWTSecret,
	})

	req := httptest.NewRequest(http.MethodPost, "/webhooks/concept2",
		strings.NewReader(`{"type":"result-added","result":{"id":3,"user_id":1}}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("got %d, want 200", rr.Code)
	}
	if !strings.Contains(logs.String(), "no rowing service configured") {
		t.Errorf("want a no-rowing-service log, got:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "panic") {
		t.Errorf("handler panicked on a nil service:\n%s", logs.String())
	}
}
