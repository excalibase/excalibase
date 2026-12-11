package domain

import "time"

// A Studio account moves to a new address in two steps (EXC-988): a link to
// the new address, valid for StudioEmailChangeTTL and only for the account that
// asked, then a notice to the old address whose undo link lasts StudioEmailRevertTTL.
const (
	StudioEmailChangeTTL = time.Hour
	StudioEmailRevertTTL = 72 * time.Hour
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
	SecondStepRemoved         bool
}
