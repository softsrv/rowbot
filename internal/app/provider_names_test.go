package app

import "testing"

// TestProviderWireValues pins the provider names stored in oauth_identities.provider.
func TestProviderWireValues(t *testing.T) {
	if discordProvider != "discord" {
		t.Errorf("discordProvider = %q, want %q", discordProvider, "discord")
	}
	if concept2Provider != "concept2" {
		t.Errorf("concept2Provider = %q, want %q", concept2Provider, "concept2")
	}
}
