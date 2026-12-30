package accountdelete

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

// Audit actions a deletion writes. The audit rows outlive the account.
const (
	AuditRequested = "studio_account.delete_requested"
	AuditCancelled = "studio_account.delete_cancelled"
	AuditDeleted   = "studio_account.deleted"
	// AuditTakenOver records a staff deletion of an account whose holder had asked: not a new request, so the
	// holder's own request row stays the one the address retention counts from.
	AuditTakenOver = "studio_account.delete_taken_over"
	// AuditDeleteNow records that the holder skipped the grace period, at the request or during the grace.
	AuditDeleteNow = "studio_account.delete_now"
	AuditResource  = "user"
)

// ErrMailUnavailable refuses a request whose cancel or confirm link cannot be mailed.
var ErrMailUnavailable = errors.New("deleting an account needs outgoing mail, which is not configured")

// Notifier mails the account holder and the owners of orgs that lose a key.
type Notifier interface {
	CanMail() bool
	DeletionRequested(ctx context.Context, address string, dueAt time.Time, cancelToken string)
	// CancelLinkRenewed sends the same mail with a new link and answers only once it was accepted.
	CancelLinkRenewed(ctx context.Context, address string, dueAt time.Time, cancelToken string) error
	DeletionConfirm(ctx context.Context, address, token string, deleteNow bool) error
	// DeletionNowConfirm mails an account with no password the link that deletes it now during its grace.
	DeletionNowConfirm(ctx context.Context, address, token string) error
	AccountDeleted(ctx context.Context, address string)
	TeamKeysRevoked(ctx context.Context, owners []string, orgName, memberEmail string, keys []Key)
}

// Auditor records what a deletion did.
type Auditor interface {
	Audit(ctx context.Context, action, actorID, userID string, details map[string]any)
}

// Deps are what the service reaches beyond its store. Forget and ForgetS3Secret may be nil.
type Deps struct {
	Store    Store
	Projects ProjectLifecycle
	Notifier Notifier
	Auditor  Auditor
	// ForgetMFA removes the account's sealed two-step secret once the account is gone.
	ForgetMFA func(ctx context.Context, userID string) error
	// ForgetS3Secret removes a revoked S3 key's secret from the vault.
	ForgetS3Secret func(projectID, accessKeyID string) error
	// Stuck, StuckMail and StuckAlerts are what a deletion that cannot finish reports to (EXC-1127). Each may be
	// nil: without Stuck nothing is read; without StuckAlerts no alert; without StuckMail the holder is not mailed.
	Stuck       StuckStore
	StuckMail   StuckNotifier
	StuckAlerts StuckAlerts
	// HandOver is staff handing the org of a stuck deletion to somebody in it (EXC-1324).
	HandOver HandOverStore
}

// Service is the one deletion path the holder's request and the admin's delete share.
type Service struct {
	deps       Deps
	now        func() time.Time
	background func(func())
	retryWait  time.Duration
}

// NewService builds the service; follow-up work runs in a goroutine.
func NewService(deps Deps) *Service {
	return &Service{deps: deps, now: time.Now, background: func(work func()) { go work() }, retryWait: defaultRetryWait}
}

// SetRetryWait replaces defaultRetryWait, the first wait before a failed release is tried again.
func (s *Service) SetRetryWait(wait time.Duration) { s.retryWait = wait }

// SetClock replaces time.Now.
func (s *Service) SetClock(now func() time.Time) { s.now = now }

// SetBackground replaces the goroutine follow-up work runs in.
func (s *Service) SetBackground(run func(func())) { s.background = run }

// Preview lists what a deletion would remove and what blocks it.
func (s *Service) Preview(ctx context.Context, userID string) (*Holdings, error) {
	return s.deps.Store.DeletionHoldings(ctx, userID)
}

// Outcome is the answer to a request.
type Outcome struct {
	DueAt time.Time
	// Deleted is true when a deletion removed the account in the call.
	Deleted bool
	// DeleteNow is true when there is no grace period and nothing to cancel: the account and its projects are going.
	DeleteNow bool
}

// Request records the holder's own deletion: the account is switched off and
// its credentials revoked now, and a cancel link is mailed for the grace period.
// With deleteNow there is no grace period and no cancel link (EXC-1111c).
func (s *Service) Request(ctx context.Context, userID string, deleteNow bool) (*Outcome, error) {
	return s.requestSelf(ctx, userID, "", deleteNow)
}

// StartConfirm mails an account with no password the link its request needs; deleteNow is the choice the
// request that link ends in will carry.
func (s *Service) StartConfirm(ctx context.Context, user *domain.User, deleteNow bool) error {
	if !s.canMail() {
		return ErrMailUnavailable
	}
	holdings, err := s.deps.Store.DeletionHoldings(ctx, user.ID)
	if err != nil {
		return err
	}
	if err := refuseHoldings(holdings, true); err != nil {
		return err
	}
	token, hash, err := mintToken()
	if err != nil {
		return err
	}
	if err := s.deps.Store.SaveDeletionConfirm(ctx, user.ID, hash, s.now().UTC().Add(ConfirmWindow), deleteNow); err != nil {
		return err
	}
	return s.deps.Notifier.DeletionConfirm(ctx, user.Email, token, deleteNow)
}

// Confirm records the deletion of an account with no password, with the mailed token.
func (s *Service) Confirm(ctx context.Context, userID, token string) (*Outcome, error) {
	if token == "" {
		return nil, ErrTokenInvalid
	}
	return s.requestSelf(ctx, userID, HashToken(token), false)
}

func (s *Service) requestSelf(ctx context.Context, userID, confirmHash string, deleteNow bool) (*Outcome, error) {
	if !s.canMail() {
		return nil, ErrMailUnavailable
	}
	token, hash, err := mintToken()
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	req := Request{UserID: userID, RequestedBy: RequestedBySelf, Now: now, DueAt: now.Add(GracePeriod),
		CancelHash: hash, ConfirmHash: confirmHash, RefuseSuspended: true, DeleteNow: deleteNow}
	// The store makes it due now and drops the cancel link when the request, or the confirmation it spends, says delete now.
	revoked, err := s.deps.Store.RequestDeletion(ctx, req)
	if err != nil {
		return nil, err
	}
	if revoked.DeleteNow {
		return s.afterDeleteNow(ctx, userID, revoked, now), nil
	}
	s.afterRequest(ctx, userID, userID, revoked, req.DueAt)
	s.deps.Notifier.DeletionRequested(context.WithoutCancel(ctx), revoked.Email, req.DueAt, token)
	return &Outcome{DueAt: req.DueAt}, nil
}

// afterDeleteNow does what follows a request with no grace period: the same notices as any request, then every
// project is deleted at once, and the account goes with the last of them. No cancel link is mailed.
func (s *Service) afterDeleteNow(ctx context.Context, userID string, revoked *Revoked, now time.Time) *Outcome {
	s.afterRequest(ctx, userID, userID, revoked, now)
	s.audit(ctx, AuditDeleteNow, userID, userID, map[string]any{"projects": revoked.Scheduled})
	return &Outcome{DueAt: now, DeleteNow: true}
}

// AdminDelete is the platform admin's delete: no grace for the account and no
// cancel link. Projects of orgs it owned alone still get the project grace
// period; the account goes with the call when it has none, else once they are gone.
func (s *Service) AdminDelete(ctx context.Context, userID, adminID string) (*Outcome, error) {
	now := s.now().UTC()
	revoked, err := s.deps.Store.RequestDeletion(ctx, Request{UserID: userID, RequestedBy: adminID, Now: now, DueAt: now})
	if err != nil {
		return nil, err
	}
	s.afterRequest(ctx, adminID, userID, revoked, now)
	if len(revoked.Scheduled) > 0 {
		return &Outcome{DueAt: now}, nil
	}
	// The request has acted by now: a purge that must wait is left to the sweep, not answered as a failure.
	err = s.purge(ctx, userID)
	switch {
	case err == nil:
		return &Outcome{DueAt: now, Deleted: true}, nil
	case purgeWaits(err):
		return &Outcome{DueAt: now}, nil
	}
	return nil, err
}

// afterRequest does what follows a recorded request: the vault forgets the
// revoked S3 secrets, the projects are scheduled, the teams are told.
func (s *Service) afterRequest(ctx context.Context, actorID, userID string, revoked *Revoked, dueAt time.Time) {
	for _, key := range revoked.Keys {
		if key.Kind == KeyS3 && s.deps.ForgetS3Secret != nil && key.AccessKeyID != "" {
			if err := s.deps.ForgetS3Secret(key.ProjectID, key.AccessKeyID); err != nil {
				log.Printf("account deletion: S3 key %s is revoked but its secret stays in the vault: %v", key.ID, err)
			}
		}
	}
	action := AuditRequested
	if revoked.TakenOver {
		action = AuditTakenOver
	}
	s.audit(ctx, action, actorID, userID, map[string]any{
		"dueAt": dueAt, "sessionsEnded": revoked.Sessions, "sshKeysRevoked": revoked.SSHKeys,
		"keysRevoked": len(revoked.Keys), "projectsScheduled": revoked.Scheduled,
	})
	s.mailTeams(context.WithoutCancel(ctx), revoked)
	scheduled, deleteNow := revoked.Scheduled, revoked.DeleteNow
	detached := context.WithoutCancel(ctx)
	s.background(func() {
		s.schedule(detached, userID, scheduled, deleteNow)
		if deleteNow {
			s.purgeAfterDeleteNow(detached, userID)
		}
	})
}

// purgeAfterDeleteNow removes the account as soon as its projects are gone; while one is still being deleted the
// sweep's next pass does it.
func (s *Service) purgeAfterDeleteNow(ctx context.Context, userID string) {
	if err := s.purge(ctx, userID); err != nil && !purgeWaits(err) {
		log.Printf("account deletion: %s: %v", userID, err)
	}
}

func (s *Service) mailTeams(ctx context.Context, revoked *Revoked) {
	byOrg := map[string][]Key{}
	for _, key := range revoked.Keys {
		byOrg[key.OrgID] = append(byOrg[key.OrgID], key)
	}
	for orgID, owners := range revoked.OrgOwners {
		if len(owners) > 0 && len(byOrg[orgID]) > 0 {
			s.deps.Notifier.TeamKeysRevoked(ctx, owners, revoked.OrgNames[orgID], revoked.Email, byOrg[orgID])
		}
	}
}

// schedule gives each project the deletion grace period; one that is already
// going is left as it is, and a failure is retried by the sweep. Each project
// is scheduled under a lease on the pending deletion, which a cancel waits
// out: once a cancel is through, nothing more is scheduled.
func (s *Service) schedule(ctx context.Context, userID string, projects []string, deleteNow bool) {
	for _, projectID := range projects {
		if !s.scheduleOne(ctx, userID, projectID, deleteNow) {
			return
		}
	}
}

// scheduleOne reports false when the deletion is no longer pending, is leased by another schedule, or
// cannot be read, so the rest stop until the sweep's next pass.
func (s *Service) scheduleOne(ctx context.Context, userID, projectID string, deleteNow bool) bool {
	claim, err := s.deps.Store.ClaimScheduling(ctx, userID)
	if err != nil {
		log.Printf("account deletion: lease the deletion of %s: %v", userID, err)
		return false
	}
	if claim == nil {
		return false
	}
	queued := Queued{}
	switch {
	case !s.stillOwns(ctx, userID, projectID):
	case deleteNow:
		s.deleteProjectNow(ctx, projectID)
	default:
		queued = s.queue(ctx, claim, projectID)
	}
	pending, err := s.release(context.WithoutCancel(ctx), claim, queued)
	if err != nil {
		log.Printf("account deletion: end the lease on the deletion of %s: %v", userID, err)
		return false
	}
	return pending
}

// stillOwns says the project's organization is still the account's alone. One an undo gave back to someone else
// (EXC-1301), or one somebody else uses, is not this deletion's to touch; when it cannot be read, the sweep tries again.
func (s *Service) stillOwns(ctx context.Context, userID, projectID string) bool {
	owns, err := s.deps.Store.OwnsProject(ctx, userID, projectID)
	if err != nil {
		log.Printf("account deletion: read the owner of project %s: %v", projectID, err)
		return false
	}
	return owns
}

// deleteProjectNow deletes one project of a deletion with no grace period. One that is gone, or whose teardown
// is already running, is left alone; a failure is logged and the sweep tries again.
func (s *Service) deleteProjectNow(ctx context.Context, projectID string) {
	status, err := s.deps.Projects.ProjectStatus(ctx, projectID)
	if err != nil {
		log.Printf("account deletion: read project %s: %v", projectID, err)
		return
	}
	if status == "" || domain.IsDeletionStatus(status) {
		return
	}
	if err := s.deps.Projects.DeleteProjectNow(ctx, projectID); err != nil {
		log.Printf("account deletion: delete project %s now: %v", projectID, err)
	}
}

// releaseAttempts bounds the retries of a failed release; the claim's token keeps a late one from ending a
// later lease. One that never lands leaves no due date, which the restore bounds by the claim's time instead.
const releaseAttempts = 5

// defaultRetryWait is the first wait before a failed release is tried again; each wait doubles it.
const defaultRetryWait = time.Second

// release records what the schedule did, trying again when it fails: the due date it carries is what lets a
// cancel's restore tell the account deletion's own from a deletion the user asked for.
func (s *Service) release(ctx context.Context, claim *SchedulingClaim, queued Queued) (bool, error) {
	wait := s.retryWait
	for attempt := 1; ; attempt++ {
		pending, err := s.deps.Store.ReleaseScheduling(ctx, claim, queued)
		if err == nil || attempt == releaseAttempts {
			return pending, err
		}
		log.Printf("account deletion: end the lease on the deletion of %s, trying again: %v", claim.UserID, err)
		time.Sleep(wait)
		wait *= 2
	}
}

// queue schedules one project under the claim and answers it, with the due date the schedule set, when the
// deletion moved it toward deletion. The project is recorded as queued before the schedule, so a stop that
// dies part way is still a cancel's to look at, and taken back when the schedule did not act on it: a project
// someone else is deleting stays theirs.
func (s *Service) queue(ctx context.Context, claim *SchedulingClaim, projectID string) Queued {
	status, err := s.deps.Projects.ProjectStatus(ctx, projectID)
	if err != nil {
		log.Printf("account deletion: read project %s: %v", projectID, err)
		return Queued{}
	}
	if status == "" || deletionUnderway(status) {
		return Queued{}
	}
	if err := s.deps.Store.SetQueued(ctx, claim, projectID, true); err != nil {
		log.Printf("account deletion: record project %s as queued: %v", projectID, err)
		return Queued{}
	}
	due, err := s.deps.Projects.ScheduleProjectDeletion(ctx, projectID)
	if err == nil || errors.Is(err, ErrProjectStopFailed) {
		if err != nil {
			log.Printf("account deletion: schedule project %s: %v", projectID, err)
		}
		return Queued{ProjectID: projectID, DueAt: due}
	}
	log.Printf("account deletion: schedule project %s: %v", projectID, err)
	if slices.Contains(claim.Queued, projectID) {
		// An earlier stop of this deletion left it part way: still this deletion's.
		return Queued{ProjectID: projectID}
	}
	if err := s.deps.Store.SetQueued(ctx, claim, projectID, false); err != nil {
		log.Printf("account deletion: take project %s back off the queued list: %v", projectID, err)
		return Queued{ProjectID: projectID}
	}
	return Queued{}
}

// Cancel takes a deletion back inside its grace period with the mailed token.
// The account is switched on again and its projects restored; the revoked
// credentials stay revoked.
func (s *Service) Cancel(ctx context.Context, token string) (*Cancelled, error) {
	if token == "" {
		return nil, ErrTokenInvalid
	}
	cancelled, err := s.deps.Store.CancelDeletion(ctx, HashToken(token), s.now().UTC())
	if err != nil {
		return nil, err
	}
	notRestored := s.restoreAll(ctx, cancelled)
	s.audit(ctx, AuditCancelled, cancelled.UserID, cancelled.UserID, map[string]any{
		"projectsRestored": len(cancelled.Queued) - len(notRestored), "projectsNotRestored": notRestored,
	})
	return cancelled, nil
}

// restoreAll is the one path every project a cancel must bring back goes through: the cancel's own pass and
// each sweep retry. What came back, or never can, is settled; the rest keeps the restore open for the next
// pass, and until it ends the account takes no new request.
func (s *Service) restoreAll(ctx context.Context, cancelled *Cancelled) []string {
	var notRestored, settled []string
	for _, projectID := range cancelled.Queued {
		err := s.restore(ctx, cancelled, projectID)
		if err != nil {
			log.Printf("account deletion: cancel the deletion of project %s: %v", projectID, err)
			notRestored = append(notRestored, projectID)
		}
		if err == nil || errors.Is(err, errNotRestorable) {
			settled = append(settled, projectID)
		}
	}
	if _, err := s.deps.Store.EndRestore(ctx, cancelled.UserID, settled); err != nil {
		log.Printf("account deletion: end the restore of %s, the sweep retries it: %v", cancelled.UserID, err)
	}
	return notRestored
}

// restore cancels a project's scheduled deletion. A live project needs nothing; one that is gone,
// being deleted or still being stopped is an error, so the cancel never counts it as restored. Only gone
// and being deleted are final: a stop still running, or a failed cancel, is retried.
func (s *Service) restore(ctx context.Context, cancelled *Cancelled, projectID string) error {
	status, err := s.deps.Projects.ProjectStatus(ctx, projectID)
	switch {
	case err != nil:
		return err
	case status == string(domain.StatusPendingDeletion):
		return s.cancelProjectDeletion(ctx, cancelled, projectID)
	case status == "":
		return fmt.Errorf("%w: it is gone", errNotRestorable)
	case domain.IsDeletionStatus(status):
		return fmt.Errorf("%w: it is %s", errNotRestorable, status)
	case status == string(domain.StatusPausing), status == string(domain.StatusPaused):
		return s.dropUnscheduled(ctx, cancelled, projectID, status)
	}
	return nil
}

// dropUnscheduled takes back a deletion of the account's that has not been scheduled yet, stopped or stopping. A
// stop still running holds the project, so the drop fails and is retried; the store refuses its schedule meanwhile.
func (s *Service) dropUnscheduled(ctx context.Context, cancelled *Cancelled, projectID, status string) error {
	asked, _, err := s.deps.Projects.ProjectDeletion(ctx, projectID)
	if err != nil {
		return err
	}
	if cancelled.askedByTheDeletion(asked) {
		return s.takeBack(ctx, cancelled, projectID)
	}
	if status == string(domain.StatusPausing) {
		return fmt.Errorf("project is %s", status)
	}
	return nil
}

func (c *Cancelled) askedByTheDeletion(asked *time.Time) bool {
	return asked != nil && !c.RequestedAt.IsZero() && !asked.Before(c.RequestedAt) &&
		(c.RestoredAt.IsZero() || !asked.After(c.RestoredAt))
}

// cancelProjectDeletion cancels only the deletion the account deletion set. Any other is a deletion the user
// asked for once the account was back on.
func (s *Service) cancelProjectDeletion(ctx context.Context, cancelled *Cancelled, projectID string) error {
	scheduledAt, due, err := s.deps.Projects.ProjectDeletion(ctx, projectID)
	if err != nil {
		return err
	}
	if !cancelled.setByTheDeletion(projectID, scheduledAt, due) {
		return fmt.Errorf("%w: it was deleted again after the account came back", errNotRestorable)
	}
	return s.takeBack(ctx, cancelled, projectID)
}

// takeBack cancels the project's deletion; a cancel turns its deletion protection on, a hand over not yet.
func (s *Service) takeBack(ctx context.Context, cancelled *Cancelled, projectID string) error {
	if cancelled.LeaveUnprotected {
		return s.deps.Projects.ReturnProjectUnprotected(ctx, projectID)
	}
	return s.deps.Projects.CancelProjectDeletion(ctx, projectID)
}

// setByTheDeletion matches the due date the schedule or the cancel recorded. With none recorded, the schedule
// died before its release, and a deletion scheduled by UnrecordedBefore is taken as its: when unsure, the
// project is kept, never lost.
func (c *Cancelled) setByTheDeletion(projectID string, scheduledAt, due *time.Time) bool {
	if want, recorded := c.RestoreDue[projectID]; recorded {
		return due != nil && want.Equal(*due)
	}
	return scheduledAt != nil && !scheduledAt.After(c.UnrecordedBefore)
}

// errNotRestorable is a project no retry can bring back.
var errNotRestorable = errors.New("project cannot be restored")

// PauseReasonDeletion is the pause reason a project's own delete records while it stops the project.
const PauseReasonDeletion = "deletion"

// deletionUnderway says a project is already scheduled for deletion or being deleted.
func deletionUnderway(status string) bool {
	return status == string(domain.StatusPendingDeletion) || domain.IsDeletionStatus(status)
}

// ownDeletionUnderway says, at the request, that the project is already going by a delete the user asked for,
// including one still stopping it: not the request's to schedule nor a cancel's to bring back.
func ownDeletionUnderway(project Project) bool {
	return deletionUnderway(project.Status) || project.PauseReason == PauseReasonDeletion
}

// Report is what one pass of RunDue did.
type Report struct {
	Purged  int
	Waiting int
	Failed  int
	// Stuck is the deletions more than StuckAfter past due.
	Stuck int
}

// RunDue keeps each pending deletion's projects scheduled and removes every
// account whose grace period is over and whose projects are gone.
func (s *Service) RunDue(ctx context.Context) Report {
	var report Report
	s.finishStaleRestores(ctx, &report)
	s.expireHolds(ctx, &report)
	s.mailOwedCancelLinks(ctx, &report)
	pending, err := s.deps.Store.PendingDeletions(ctx)
	if err != nil {
		log.Printf("account deletion sweep: list: %v", err)
		report.Failed++
		return report
	}
	now := s.now().UTC()
	for _, due := range pending {
		s.schedule(ctx, due.UserID, due.Scheduled, due.DeleteNow)
		if due.DueAt.After(now) {
			continue
		}
		err := s.purge(ctx, due.UserID)
		switch {
		case err == nil:
			report.Purged++
		case purgeWaits(err):
			report.Waiting++
		default:
			log.Printf("account deletion sweep: %s: %v", due.UserID, err)
			report.Failed++
		}
	}
	s.reportStuck(ctx, &report)
	return report
}

// finishStaleRestores ends the restores a cancel left unfinished, so the accounts take a request again.
func (s *Service) finishStaleRestores(ctx context.Context, report *Report) {
	stale, err := s.deps.Store.StaleRestores(ctx)
	if err != nil {
		log.Printf("account deletion sweep: list unfinished restores: %v", err)
		report.Failed++
		return
	}
	for i := range stale {
		notRestored := s.restoreAll(ctx, &stale[i])
		if len(notRestored) > 0 {
			log.Printf("account deletion sweep: %s: projects not restored: %v", stale[i].UserID, notRestored)
		}
	}
}

// purgeWaits says the purge refused for now and the sweep tries again.
func purgeWaits(err error) bool {
	return errors.Is(err, ErrProjectsRemain) || errors.Is(err, ErrRestoreRunning) || errors.Is(err, ErrOrgShared) ||
		errors.Is(err, ErrNotDue) || errors.Is(err, ErrSuspended)
}

func (s *Service) purge(ctx context.Context, userID string) error {
	purged, err := s.deps.Store.PurgeAccount(ctx, userID)
	if err != nil {
		return err
	}
	if s.deps.ForgetMFA != nil {
		if err := s.deps.ForgetMFA(ctx, userID); err != nil {
			log.Printf("account deletion: sealed two-step secret of deleted %s not removed: %v", userID, err)
		}
	}
	// The address stays in the audit details only: the account row is gone.
	s.audit(ctx, AuditDeleted, "", userID, map[string]any{"email": purged.Email, "orgsDeleted": purged.Orgs})
	// A deletion that finishes after its address was hashed has only the address's digest left, and no one to mail.
	if !emailhash.IsHashed(purged.Email) {
		s.deps.Notifier.AccountDeleted(context.WithoutCancel(ctx), purged.Email)
	}
	return nil
}

func (s *Service) audit(ctx context.Context, action, actorID, userID string, details map[string]any) {
	if s.deps.Auditor != nil {
		s.deps.Auditor.Audit(ctx, action, actorID, userID, details)
	}
}

func (s *Service) canMail() bool { return s.deps.Notifier != nil && s.deps.Notifier.CanMail() }

// refuseHoldings is the early answer; the store decides again under its locks.
func refuseHoldings(h *Holdings, self bool) error {
	switch {
	case h == nil:
		return ErrNotFound
	case h.Restoring:
		return ErrRestoring
	case self && h.Suspended:
		return ErrSuspended
	// Staff take over the pending deletion of a suspended holder, which the suspension would otherwise hold.
	case h.PendingDue != nil && (self || !h.PendingSelf || !h.Suspended):
		return ErrAlreadyPending
	case h.LastAdmin:
		return ErrLastAdmin
	}
	if shared := h.SharedOrgs(); len(shared) > 0 {
		return &SharedOrgsError{Orgs: shared}
	}
	if protected := h.ProtectedProjects(); len(protected) > 0 {
		return &ProtectedProjectsError{Projects: protected}
	}
	if len(h.Unscheduled) > 0 {
		return &UnscheduledProjectsError{Projects: h.Unscheduled}
	}
	return nil
}

// Refuse is the refusal the store applies, for the store's own use.
func Refuse(h *Holdings, self bool) error { return refuseHoldings(h, self) }

// HashToken is the digest a mailed token is stored as.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func mintToken() (token, hash string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("mint token: %w", err)
	}
	token = hex.EncodeToString(raw)
	return token, HashToken(token), nil
}
