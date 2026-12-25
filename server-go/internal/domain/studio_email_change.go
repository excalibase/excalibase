package domain

import "time"

// A Studio account moves to a new address in two steps (EXC-988): a link to
// the new address, valid for StudioEmailChangeTTL and only for the account that
// asked, then a notice to the old address whose undo link lasts StudioEmailRevertTTL.
const (
	StudioEmailChangeTTL = time.Hour
	StudioEmailRevertTTL = 72 * time.Hour
	// StudioSessionTTL is how long a Studio sign-in session lives. An undo's cut-off is the request
	// minus this: a session the mover stole before asking was made no earlier.
	StudioSessionTTL = 12 * time.Hour
	// StudioUndoReviewTTL is how long Studio shows the access changes an undo listed.
	StudioUndoReviewTTL = 30 * 24 * time.Hour
	// OwnershipHold is how long after a change of password, address or second step an account cannot hand an
	// organization over: someone who took the account could otherwise give it away before the holder notices.
	OwnershipHold = 7 * 24 * time.Hour
)

// The access changes an undo lists for review instead of rolling back.
const (
	// AccessChangeMemberKept is a member the account added that the undo kept because they were the org's last owner.
	AccessChangeMemberKept             = "member_kept"
	AccessChangeOrgAccess              = "org_access"
	AccessChangeProjectMember          = "project_member"
	AccessChangeProjectRole            = "project_role"
	AccessChangePolicyEdit             = "policy_edit"
	AccessChangeServiceAccountEnabled  = "service_account_enabled"
	AccessChangeServiceAccountDisabled = "service_account_disabled"
)

// AccessChangeListed is one access change the account, or a service account it keyed, made since the cut-off.
type AccessChangeListed struct {
	Kind    string `json:"kind"`
	OrgID   string `json:"orgId"`
	OrgName string `json:"orgName"`
	// Subject is the person's address, or the policy's or service account's name.
	Subject string    `json:"subject"`
	At      time.Time `json:"at"`
}

// StudioEmailUndoReview is one page of the access changes the account's last undo listed, for the owner to
// review. The undo records the list when it runs, so it stays as it was whatever changes afterwards.
type StudioEmailUndoReview struct {
	RevertedAt time.Time `json:"revertedAt"`
	Since      time.Time `json:"since"`
	// Total and Counts, by kind, cover every change the undo listed; Changes is the page asked for, newest first.
	Total   int                  `json:"total"`
	Counts  map[string]int       `json:"counts"`
	Offset  int                  `json:"offset"`
	Limit   int                  `json:"limit"`
	Changes []AccessChangeListed `json:"changes"`
}

// The undo review is read a page at a time.
const (
	UndoReviewPageSize    = 50
	UndoReviewMaxPageSize = 200
)

// UndoReviewPage is the part of an undo review asked for: Limit changes from Offset, newest first.
type UndoReviewPage struct {
	Offset, Limit int
}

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
	// OwnershipReturned names the organizations the account had handed over, which are its own again.
	OwnershipReturned []string
	// DatabasesRestoring says another account's deletion had scheduled databases of those organizations,
	// which are being brought back.
	DatabasesRestoring bool
	// OwnershipTaken names who each of those organizations was taken back from, to be told.
	OwnershipTaken []TakenOwnership
	// SDKKeys are the account's SDK keys and those of the members it removed; the auth service holds them,
	// so they are revoked there after the commit. Each stays on the ledger, pending, until auth revokes it.
	SDKKeys []SDKKeyMade
	// SDKKeysNotRevoked counts the SDK keys the auth service did not revoke.
	SDKKeysNotRevoked int
	// Listed counts, by kind, the access changes the undo recorded for review instead of rolling back.
	Listed map[string]int
}

// TakenOwnership is an organization an undo took back, and the address of the account that owned it until then.
type TakenOwnership struct {
	OrgName string
	Email   string
}

// SDKKeyMade is an SDK key a Studio account made; excalibase-auth mints and keeps the key.
type SDKKeyMade struct {
	ProjectID string
	OrgSlug   string
	KeyID     int64
	CreatedBy string
}
