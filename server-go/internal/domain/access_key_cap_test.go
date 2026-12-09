package domain

import (
	"testing"
	"time"
)

func TestCountsAgainstKeyCap(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	cases := []struct {
		name  string
		token AccessToken
		want  bool
	}{
		{"active key", AccessToken{KeyID: "EXCKA", Status: TokenStatusActive, ExpiresAt: &future}, true},
		{"key without a status reads as active", AccessToken{KeyID: "EXCKA", ExpiresAt: &future}, true},
		{"revoked key frees its slot", AccessToken{KeyID: "EXCKA", Status: TokenStatusRevoked, ExpiresAt: &future}, false},
		{"expired key frees its slot", AccessToken{KeyID: "EXCKA", Status: TokenStatusActive, ExpiresAt: &past}, false},
		{"legacy token is never counted", AccessToken{TokenHash: "h", ExpiresAt: &future}, false},
	}
	for _, c := range cases {
		if got := c.token.CountsAgainstKeyCap(now); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestKeyCapIsTwo(t *testing.T) {
	if MaxActiveAccessKeys != 2 {
		t.Fatalf("cap = %d, the plan says 2 active keys per person", MaxActiveAccessKeys)
	}
}
