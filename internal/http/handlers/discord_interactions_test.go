package handlers_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/softsrv/rowbot/internal/discord"
	"github.com/softsrv/rowbot/internal/http/handlers"
)

// postSignedInteraction sends an Ed25519-signed interaction body to the real
// Interactions endpoint and returns the decoded response.
func postSignedInteraction(t *testing.T, body string) discord.InteractionResponse {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	h := handlers.NewDiscordHandler(pub, "", nil, nil)

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sig := ed25519.Sign(priv, []byte(ts+body))

	req := httptest.NewRequest(http.MethodPost, "/discord/interactions", strings.NewReader(body))
	req.Header.Set("X-Signature-Timestamp", ts)
	req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(sig))
	rec := httptest.NewRecorder()
	h.Interactions(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var resp discord.InteractionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Data == nil {
		t.Fatalf("response has no data: %s", rec.Body.String())
	}
	return resp
}

func TestInteractions_SetChannelDispatch(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		wantContent string
	}{
		{
			name:        "setchannel reaches the set-channel handler",
			body:        `{"type":2,"data":{"name":"setchannel"}}`,
			wantContent: "This command can only be used in a server.",
		},
		{
			name:        "unknown command name hits the fallback",
			body:        `{"type":2,"data":{"name":"nope"}}`,
			wantContent: "unknown command",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := postSignedInteraction(t, tc.body)
			if resp.Data.Content != tc.wantContent {
				t.Errorf("content: got %q, want %q", resp.Data.Content, tc.wantContent)
			}
			if resp.Data.Flags != discord.FlagEphemeral {
				t.Errorf("flags: got %d, want ephemeral %d", resp.Data.Flags, discord.FlagEphemeral)
			}
		})
	}
}
