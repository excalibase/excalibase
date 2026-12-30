// Package accountdelete deletes a Studio account (EXC-989). One service serves
// the account holder's own request and the platform admin's delete: the
// account is switched off and every credential it holds or made is revoked at
// once, the projects of orgs it owns alone get the project grace period, and
// once the grace ends a sweep removes the account. Audit rows, abuse records
// and the credit-grant claim are kept, so a re-sign-up gets no second grant.
package accountdelete

import (
	"context"
	"errors"
	"time"
)

// GracePeriod is how long a self-requested deletion can be cancelled, the
// same as a project's deletion grace (owner decision 2026-12-11).
const GracePeriod = 7 * 24 * time.Hour

// DeleteNowWords are the words a person types to skip the wait: with the address, they say the deletion cannot be undone.
const DeleteNowWords = "delete now"

// ConfirmWindow is how long the link mailed to an account with no password stays good.
const ConfirmWindow = 30 * time.Minute

// RequestedBySelf marks a deletion the account holder asked for; an admin's
// deletion records the admin's id instead.
const RequestedBySelf = "self"

var (
	// ErrSuspended refuses a suspended account's own deletion and its cancel.
	ErrSuspended = errors.New("a suspended account cannot be deleted or restored by its holder; contact support")
	// ErrLastAdmin refuses deleting the install's last platform admin.
	ErrLastAdmin = errors.New("this is the last platform admin; make another admin first")
	// ErrAlreadyPending answers a second request while one is pending.
	ErrAlreadyPending = errors.New("the account is already scheduled for deletion")
	// ErrEmailUndoOpen refuses the holder's own deletion while a change of address can still be undone:
	// the cancel link would go to the moved-to address.
	ErrEmailUndoOpen = errors.New("your sign-in email changed recently and the change can still be undone; delete the account after the undo window ends")
	// ErrNotFound means the account does not exist.
	ErrNotFound = errors.New("account not found")
	// ErrTokenInvalid is every refused cancel or confirm token: unknown, used, expired or another account's.
	ErrTokenInvalid = errors.New("the link is invalid or has expired")
	// ErrProjectsRemain holds a due purge until the projects of the orgs it owned alone are gone.
	ErrProjectsRemain = errors.New("the account's projects are still being deleted")
	// ErrOrgShared holds a due purge whose org gained a member during the grace period.
	ErrOrgShared = errors.New("an org the account owned alone has other members now")
	// ErrNotDue means the purge found nothing due for the account.
	ErrNotDue = errors.New("the account's deletion is not due")
	// ErrBusy answers a cancel while a project of the deletion is being stopped; the link stays good.
	ErrBusy = errors.New("the deletion is stopping a project right now; open the link again in a minute")
	// ErrRestoring refuses a request while a cancel is still bringing the projects back.
	ErrRestoring = errors.New("a cancelled deletion is still restoring your projects; try again in a minute")
	// ErrRestoreRunning holds a due purge while a restore into a new project of an org it would delete runs.
	ErrRestoreRunning = errors.New("a restore into one of the account's organizations is still running")
	// ErrProjectStopFailed marks a schedule whose own stop began and failed part way: the project may be left
	// stopping, so the deletion keeps it as queued and a cancel looks at it.
	ErrProjectStopFailed = errors.New("the project's stop for deletion failed part way")
)

// SharedOrgsError refuses a deletion while the account is the accountable
// owner of an org with other members: ownership must be transferred first.
type SharedOrgsError struct {
	Orgs []Org
	// DuringGrace says the account is already switched off: the way on is the mailed cancel link.
	DuringGrace bool
}

func (e *SharedOrgsError) Error() string {
	if e.DuringGrace {
		return "someone else has access to an organization you own, so it cannot be deleted now; open the cancel link " +
			"to keep your account, then hand the organization over or remove them"
	}
	return "transfer ownership of your shared organizations first"
}

// ProtectedProjectsError refuses a deletion while a project it would delete has deletion protection on.
type ProtectedProjectsError struct{ Projects []Project }

func (e *ProtectedProjectsError) Error() string {
	return "turn deletion protection off on these projects first"
}

// UnscheduledProjectsError refuses a deletion while an org it would delete holds a project the
// deletion cannot schedule: one with no database of its own, or one that outlives its databases.
type UnscheduledProjectsError struct{ Projects []Project }

func (e *UnscheduledProjectsError) Error() string {
	return "delete these projects first"
}

// Org is an org the account is the accountable owner of.
type Org struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// OtherMembers counts the people besides the account who are members or hold a policy; zero makes the org solo.
	OtherMembers int `json:"otherMembers"`
}

// Project is a project of an org the account owns alone.
type Project struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	OrgID     string `json:"orgId"`
	Status    string `json:"status"`
	Protected bool   `json:"deletionProtection"`
	// PauseReason is "deletion" while a delete the user asked for is stopping the project.
	PauseReason string `json:"-"`
}

// Key kinds a deletion revokes that teammates may depend on.
const (
	KeyS3             = "s3"
	KeySiteDeploy     = "site_deploy"
	KeyServiceAccount = "service_account"
)

// Key is a key the account made that acts in an org.
type Key struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	ProjectID string `json:"projectId,omitempty"`
	OrgID     string `json:"orgId,omitempty"`
	// AccessKeyID names an S3 key's secret in the vault; never shown.
	AccessKeyID string `json:"-"`
}

// Holdings is what the account owns and made, read in one place for the
// preview and, under locks, for the request.
type Holdings struct {
	Orgs     []Org
	Projects []Project
	// Unscheduled are the projects of solo orgs the deletion cannot schedule; they block it.
	Unscheduled []Project
	Keys        []Key
	Suspended   bool
	LastAdmin   bool
	// PendingDue is set while a deletion is pending.
	PendingDue *time.Time
	// PendingSelf says the holder asked for the pending deletion; a staff deletion takes it over while suspended.
	PendingSelf bool
	// Restoring is set while a cancelled deletion is still restoring its projects.
	Restoring bool
}

// SoloOrgs are the orgs deleted with the account.
func (h Holdings) SoloOrgs() []Org {
	return h.orgsWhere(func(o Org) bool { return o.OtherMembers == 0 })
}

// SharedOrgs are the orgs that block the deletion until ownership moves.
func (h Holdings) SharedOrgs() []Org {
	return h.orgsWhere(func(o Org) bool { return o.OtherMembers > 0 })
}

func (h Holdings) orgsWhere(keep func(Org) bool) []Org {
	out := []Org{}
	for _, org := range h.Orgs {
		if keep(org) {
			out = append(out, org)
		}
	}
	return out
}

// ProtectedProjects are the projects whose deletion protection blocks the request.
func (h Holdings) ProtectedProjects() []Project {
	out := []Project{}
	for _, project := range h.Projects {
		if project.Protected {
			out = append(out, project)
		}
	}
	return out
}

// TeamKeys are the keys that act in orgs the account does not own alone:
// revoking them can break a teammate's work, so the preview names them.
func (h Holdings) TeamKeys() []Key {
	solo := map[string]bool{}
	for _, org := range h.SoloOrgs() {
		solo[org.ID] = true
	}
	out := []Key{}
	for _, key := range h.Keys {
		if key.OrgID == "" || !solo[key.OrgID] {
			out = append(out, key)
		}
	}
	return out
}

// Request is one deletion to record.
type Request struct {
	UserID string
	// RequestedBy is RequestedBySelf or the admin's id.
	RequestedBy string
	Now         time.Time
	DueAt       time.Time
	// CancelHash is the digest of the mailed cancel token; empty for an admin's deletion.
	CancelHash string
	// ConfirmHash, when set, must match the account's open confirmation, which the request spends.
	ConfirmHash string
	// RefuseSuspended refuses a suspended account (the holder's own request).
	RefuseSuspended bool
	// DeleteNow asks for no grace period (EXC-1111c): the deletion is due at once and has no cancel link.
	// An open confirmation that carries the choice makes it so as well.
	DeleteNow bool
}

// Revoked is what a request switched off at once.
type Revoked struct {
	// TakenOver is set by a staff deletion of an account whose holder had asked for one.
	TakenOver bool
	Email     string
	Sessions  int
	SSHKeys   int
	Keys      []Key
	// Scheduled are the projects of the orgs owned alone, to be given the project grace period.
	Scheduled []string
	// OrgOwners maps an org one of the revoked keys acted in to its other owners' addresses.
	OrgOwners map[string][]string
	OrgNames  map[string]string
	// DeleteNow is true when the recorded deletion has no grace period and no cancel link (EXC-1111c).
	DeleteNow bool
}

// Cancelled is what a cancel gives back: Queued are the projects the deletion moved toward deletion.
type Cancelled struct {
	UserID string
	Email  string
	Queued []string
	// RestoreDue is, per project, the due date the account deletion set: the only deletion a restore cancels.
	RestoreDue map[string]time.Time
	// UnrecordedBefore bounds a project with no recorded date, whose schedule died before its release: a deletion
	// scheduled by then is the account deletion's. It is the cancel's time, or later while a schedule could still run.
	UnrecordedBefore time.Time
	// RequestedAt and RestoredAt bound what the account deletion asked for: a deletion recorded between them and
	// not yet scheduled is its, and is dropped. One asked for before is the customer's own and stays.
	RequestedAt time.Time
	RestoredAt  time.Time
	// LeaveUnprotected keeps deletion protection off on what is brought back.
	LeaveUnprotected bool
}

// Queued is the project a schedule moved toward deletion, if any, and the due date it set.
type Queued struct {
	ProjectID string
	DueAt     *time.Time
}

// SchedulingClaim is the lease on a pending deletion while one of its projects is scheduled.
type SchedulingClaim struct {
	UserID string
	// RequestedAt names the deletion the claim is for, so a later request's row is never taken for it.
	RequestedAt time.Time
	Queued      []string
	// Token names this claim's lease, so a schedule that outlived it never ends a later one.
	Token string
}

// Due is a pending deletion the sweep looks at.
type Due struct {
	UserID      string
	RequestedBy string
	DueAt       time.Time
	Scheduled   []string
	// DeleteNow marks a deletion with no grace period: its projects are deleted at once, not scheduled.
	DeleteNow bool
}

// Purged is an account the sweep removed.
type Purged struct {
	UserID string
	Email  string
	Orgs   []string
}

// Store keeps the deletions. Every write is one transaction.
type Store interface {
	DeletionHoldings(ctx context.Context, userID string) (*Holdings, error)
	// SaveDeletionConfirm opens the mailed confirmation of an account with no password.
	// deleteNow is the choice the confirmation carries to the request it ends in.
	SaveDeletionConfirm(ctx context.Context, userID, confirmHash string, confirmBy time.Time, deleteNow bool) error
	// RequestDeletion re-reads the holdings under locks, refuses as the errors above say, and otherwise
	// switches the account off, revokes its credentials and keys and records the deletion.
	RequestDeletion(ctx context.Context, req Request) (*Revoked, error)
	// CancelDeletion switches the account on and leaves the deletion restoring, which refuses a new request
	// until EndRestore ends it; a project being scheduled refuses it with ErrBusy.
	CancelDeletion(ctx context.Context, cancelHash string, now time.Time) (*Cancelled, error)
	// EndRestore takes the settled projects off the restore; ended is true once nothing is left to bring back
	// and no schedule of the cancelled deletion may still run. Until then the sweep retries it.
	EndRestore(ctx context.Context, userID string, settled []string) (ended bool, err error)
	// StaleRestores claims the restores still open, for the sweep to retry.
	StaleRestores(ctx context.Context) ([]Cancelled, error)
	// ClaimScheduling leases the pending deletion for one project's schedule; nil when it is no longer
	// pending or another schedule holds it. Each step is a short transaction: no connection is kept.
	ClaimScheduling(ctx context.Context, userID string) (*SchedulingClaim, error)
	// OwnsProject is false for a project whose organization belongs to another account or has other people in it.
	OwnsProject(ctx context.Context, userID, projectID string) (bool, error)
	// SetQueued records, or takes back, that the deletion moved the project toward deletion.
	SetQueued(ctx context.Context, claim *SchedulingClaim, projectID string, queued bool) error
	// ReleaseScheduling ends the claim's own lease and records the due date the schedule set; pending is false
	// when its deletion is no longer pending, and then the queued project (if any) goes to the restore, or to a
	// later pending deletion of the account.
	ReleaseScheduling(ctx context.Context, claim *SchedulingClaim, queued Queued) (pending bool, err error)
	// PendingAccount names the account whose pending deletion the mailed cancel token belongs to, within its grace.
	PendingAccount(ctx context.Context, cancelHash string) (string, error)
	// SaveExpediteConfirm opens the second mailed link an account with no password needs to delete now during its
	// grace, and answers the address to mail it to.
	SaveExpediteConfirm(ctx context.Context, cancelHash, confirmHash string, confirmBy time.Time) (email string, err error)
	// ExpediteDeletion makes a pending deletion due at once, with no cancel link left and every project of the
	// orgs it owned alone listed for deletion. The key is the cancel token's digest, or the confirm link's.
	ExpediteDeletion(ctx context.Context, key ExpediteKey) (*Expedited, error)
	PendingDeletions(ctx context.Context) ([]Due, error)
	// ExpireHolds turns every deletion held longer than after since its request into a delete-now.
	ExpireHolds(ctx context.Context, after time.Duration) ([]string, error)
	// OwedCancelLinks lists the waiting deletions that need a new cancel link mailed.
	OwedCancelLinks(ctx context.Context) ([]OwedLink, error)
	// RecordCancelLink keeps a link that was mailed and starts its wait.
	RecordCancelLink(ctx context.Context, userID, cancelHash string, dueAt time.Time) (recorded bool, err error)
	// PurgeAccount removes an account due by the database's clock and the orgs it owned alone, once their
	// projects are gone.
	PurgeAccount(ctx context.Context, userID string) (*Purged, error)
}

// ExpediteKey names the pending deletion to expedite by the digest of one of its two mailed tokens.
type ExpediteKey struct {
	// CancelHash is the cancel token's digest; the holder's password has been checked for it.
	CancelHash string
	// ConfirmHash is the digest of the second link mailed to an account with no password.
	ConfirmHash string
}

// Expedited is a deletion made due at once: the projects to delete now, with the account's address.
type Expedited struct {
	UserID   string
	Email    string
	Projects []string
}

// ProjectLifecycle gives a project the deletion grace period and takes it back.
type ProjectLifecycle interface {
	// ScheduleProjectDeletion answers the due date the schedule set; nil when it set none.
	ScheduleProjectDeletion(ctx context.Context, projectID string) (*time.Time, error)
	CancelProjectDeletion(ctx context.Context, projectID string) error
	// ReturnProjectUnprotected is CancelProjectDeletion with deletion protection left off (EXC-1324).
	ReturnProjectUnprotected(ctx context.Context, projectID string) error
	// DeleteProjectNow deletes the project at once, backups included, whatever its grace period was (EXC-1111b).
	DeleteProjectNow(ctx context.Context, projectID string) error
	// ProjectStatus is "" for a project that is gone.
	ProjectStatus(ctx context.Context, projectID string) (string, error)
	// ProjectDeletion is when the project's deletion was scheduled and its due date; nil when none is scheduled.
	ProjectDeletion(ctx context.Context, projectID string) (scheduledAt, dueAt *time.Time, err error)
}
