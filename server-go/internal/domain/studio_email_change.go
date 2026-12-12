package domain

import "time"

// A Studio account moves to a new address in two steps (EXC-988): a link to
// the new address, valid for StudioEmailChangeTTL and only for the account that
// asked, then a notice to the old address whose undo link lasts StudioEmailRevertTTL.
const (
	StudioEmailChangeTTL = time.Hour
	StudioEmailRevertTTL = 72 * time.Hour
)

// An undo hands its SDK keys to excalibase-auth to revoke. Each stays on the
// ledger until auth revokes it; the sweep leaves a key alone for
// SDKKeyRevokeLease while the undo or another sweep tries it, and after a
// failure waits SDKKeyRevokeFirstBackoff, doubling up to SDKKeyRevokeMaxBackoff.
const (
	SDKKeyRevokeLease        = 2 * time.Minute
	SDKKeyRevokeFirstBackoff = 30 * time.Second
	SDKKeyRevokeMaxBackoff   = time.Hour
)

// StudioEmailChange is one asked-for change of a Studio account's address.
type StudioEmailChange struct {
	ID              int64
	UserID          string
	OldEmail        string
	NewEmail        string
	RequestedAt     time.Time
	ExpiresAt       time.Time
	ConfirmedAt     *time.Time
	RevertExpiresAt *time.Time
}

// StudioEmailRevert is an undone change and every way back in the undo took
// from the account: its sessions and access tokens, every key and token it made,
// and the invites and second step it set up since the request.
type StudioEmailRevert struct {
	Change                    StudioEmailChange
	TokensEnded               int
	SSHKeysRevoked            int
	ServiceAccountKeysRevoked int
	StorageKeysRevoked        int
	DeployTokensRevoked       int
	InvitesDropped            int
	MembersRemoved            int
	LogDrainsRemoved          int
	SecondStepRemoved         bool
	// SDKKeys are the account's SDK keys and those of the members it removed; the auth service holds them,
	// so they are revoked there after the commit. Each stays on the ledger, pending, until auth revokes it.
	SDKKeys []SDKKeyMade
	// SDKKeysNotRevoked counts the SDK keys the auth service did not revoke.
	SDKKeysNotRevoked int
}

// SDKKeyMade is an SDK key a Studio account made; excalibase-auth mints and keeps the key.
type SDKKeyMade struct {
	ProjectID string
	OrgSlug   string
	KeyID     int64
	CreatedBy string
}
