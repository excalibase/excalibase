package config

import "time"

// BackupCredentialsRenewWithin is how much life a login must have left to be left alone; once
// less is left a new one is minted, so the old one still works for that long after the new one
// arrives (EXC-1061). BackupKeyDir is a mounted Secret holding access-key-id and secret-access-key
// files, which Kubernetes keeps current: a rotated key is followed without a restart.

// BackupRenewWithin is the life a backup login must have left to be left alone: the configured
// window, else the lifetime less two days, else half of a short lifetime.
func (c AppConfig) BackupRenewWithin() time.Duration {
	const twoDays = 48 * time.Hour
	switch {
	case c.BackupCredentialsRenewWithin > 0:
		return c.BackupCredentialsRenewWithin
	case c.BackupCredentialsTTL > 2*twoDays:
		return c.BackupCredentialsTTL - twoDays
	default:
		return c.BackupCredentialsTTL / 2
	}
}
