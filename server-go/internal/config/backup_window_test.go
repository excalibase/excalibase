package config

import (
	"testing"
	"time"
)

// EXC-1061: an install that sets only a short lifetime keeps the old half-life window and boots.
func TestBackupRenewWithinFollowsTheLifetimeWhenUnset(t *testing.T) {
	for ttl, want := range map[time.Duration]time.Duration{
		7 * 24 * time.Hour: 5 * 24 * time.Hour,
		12 * time.Hour:     6 * time.Hour,
		4 * 24 * time.Hour: 2 * 24 * time.Hour,
	} {
		if got := (AppConfig{BackupCredentialsTTL: ttl}).BackupRenewWithin(); got != want {
			t.Errorf("ttl %s: window %s, want %s", ttl, got, want)
		}
	}
	if got := (AppConfig{BackupCredentialsTTL: 7 * 24 * time.Hour, BackupCredentialsRenewWithin: 36 * time.Hour}).BackupRenewWithin(); got != 36*time.Hour {
		t.Errorf("explicit window ignored: %s", got)
	}
}
