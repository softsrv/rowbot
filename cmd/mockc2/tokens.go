package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"time"
)

// Concept2's tokens are JWTs of varying length since January 2027: about
// 1,100 characters for access tokens and about 850 for refresh tokens
// (previously 40). mockc2 issues opaque tokens of that shape and size, with a
// random spread so nothing in the app can come to rely on one exact length.
const (
	mockAccessTokenLen  = 1100
	mockRefreshTokenLen = 850
	mockTokenLenSpread  = 64
)

// mockJWT returns a fresh, unsigned-but-JWT-shaped token (header.payload.sig,
// each base64url) of roughly approxLen characters. The app treats tokens as
// opaque strings, so the contents only need to look plausible.
func mockJWT(kind string, approxLen int) string {
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"RS256"}`))
	sig := enc.EncodeToString(randomBytes(256)) // an RS256 signature is 256 bytes

	now := time.Now()
	claims := map[string]any{
		"iss":    "mockc2",
		"aud":    "rowbot",
		"sub":    "mockuser",
		"typ":    kind,
		"iat":    now.Unix(),
		"exp":    now.Add(24 * time.Hour).Unix(),
		"jti":    enc.EncodeToString(randomBytes(16)),
		"scopes": []string{"user:read", "results:read"},
	}

	// Pad the payload so the whole token lands near approxLen (+ spread).
	target := approxLen + int(randomInt(mockTokenLenSpread))
	base, _ := json.Marshal(claims)
	used := len(header) + len(sig) + 2 + enc.EncodedLen(len(base)+len(`,"pad":""`))
	if pad := (target - used) * 3 / 4; pad > 0 {
		claims["pad"] = strings.Repeat("x", pad)
	}
	payload, _ := json.Marshal(claims)
	return header + "." + enc.EncodeToString(payload) + "." + sig
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return b
}

func randomInt(n int64) int64 {
	v, err := rand.Int(rand.Reader, big.NewInt(n))
	if err != nil {
		return 0
	}
	return v.Int64()
}
