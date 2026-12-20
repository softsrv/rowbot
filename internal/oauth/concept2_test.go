package oauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestConcept2Client(t *testing.T, status int, body string) *Concept2Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != concept2TokenPath {
			t.Errorf("request = %s %s; want POST %s", r.Method, r.URL.Path, concept2TokenPath)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if got := r.PostForm.Get("grant_type"); got != "refresh_token" {
			t.Errorf("grant_type = %q; want refresh_token", got)
		}
		if got := r.PostForm.Get("refresh_token"); got != "old-refresh" {
			t.Errorf("refresh_token = %q; want old-refresh", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return NewConcept2Client("id", "secret", "http://localhost/cb", srv.URL, nil)
}

func TestConcept2RefreshToken_Success(t *testing.T) {
	// New-format tokens are long JWTs; make sure nothing truncates them.
	access := strings.Repeat("a", 1100)
	refresh := strings.Repeat("r", 850)
	c := newTestConcept2Client(t, http.StatusOK,
		`{"access_token":"`+access+`","refresh_token":"`+refresh+`","token_type":"Bearer","expires_in":3600,"scope":"user:read,results:read"}`)

	tok, err := c.RefreshToken(context.Background(), "old-refresh")
	if err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
	if tok.AccessToken != access || tok.RefreshToken != refresh {
		t.Fatalf("tokens truncated or wrong: access len %d, refresh len %d", len(tok.AccessToken), len(tok.RefreshToken))
	}
	if tok.ExpiresIn != 3600 {
		t.Errorf("ExpiresIn = %d; want 3600", tok.ExpiresIn)
	}
}

func TestConcept2RefreshToken_Errors(t *testing.T) {
	tests := []struct {
		name             string
		status           int
		body             string
		wantInvalidGrant bool
	}{
		{"invalid_grant", http.StatusBadRequest, `{"error":"invalid_grant","error_description":"refresh token expired"}`, true},
		{"invalid_request", http.StatusBadRequest, `{"error":"invalid_request"}`, false},
		{"400 non-JSON body", http.StatusBadRequest, `bad request`, false},
		{"invalid_grant with other status", http.StatusUnauthorized, `{"error":"invalid_grant"}`, false},
		{"server error", http.StatusInternalServerError, `{"error":"server_error"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestConcept2Client(t, tt.status, tt.body)
			_, err := c.RefreshToken(context.Background(), "old-refresh")
			if err == nil {
				t.Fatal("RefreshToken: want error, got nil")
			}
			if got := errors.Is(err, ErrConcept2InvalidGrant); got != tt.wantInvalidGrant {
				t.Fatalf("errors.Is(err, ErrConcept2InvalidGrant) = %v; want %v (err: %v)", got, tt.wantInvalidGrant, err)
			}
		})
	}
}
