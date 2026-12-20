package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestMockJWT(t *testing.T) {
	for _, tt := range []struct {
		kind string
		size int
	}{{"access", mockAccessTokenLen}, {"refresh", mockRefreshTokenLen}} {
		tok := mockJWT(tt.kind, tt.size)
		if n := len(tok); n < tt.size-8 || n > tt.size+mockTokenLenSpread+8 {
			t.Errorf("%s token length = %d; want about %d..%d", tt.kind, n, tt.size, tt.size+mockTokenLenSpread)
		}
		parts := strings.Split(tok, ".")
		if len(parts) != 3 {
			t.Fatalf("%s token has %d parts; want 3", tt.kind, len(parts))
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			t.Fatalf("%s payload not base64url: %v", tt.kind, err)
		}
		var claims map[string]any
		if err := json.Unmarshal(payload, &claims); err != nil {
			t.Fatalf("%s payload not JSON: %v", tt.kind, err)
		}
		if claims["typ"] != tt.kind {
			t.Errorf("%s token typ = %v", tt.kind, claims["typ"])
		}
	}
	if first, second := mockJWT("access", mockAccessTokenLen), mockJWT("access", mockAccessTokenLen); first == second {
		t.Error("two mock tokens are identical; want a fresh token each time")
	}
}
