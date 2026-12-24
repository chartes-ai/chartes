package main

import "testing"

func TestIsPlaceholderToken(t *testing.T) {
	for _, tok := range []string{
		"change-me-access-code", "replace-with-strong-token", "replace-with-strong-random-token",
		"replace-with-token", "admin-only-secret", "your-token", " Change-Me ", "changeme",
	} {
		if !isPlaceholderToken(tok) {
			t.Errorf("%q should be refused as a placeholder", tok)
		}
	}
	for _, tok := range []string{"", "dev-secret", "ci-test", "9f2c4e1ab07d55c3a1e6b8f0d2c47a91"} {
		if isPlaceholderToken(tok) {
			t.Errorf("%q should be accepted", tok)
		}
	}
}
