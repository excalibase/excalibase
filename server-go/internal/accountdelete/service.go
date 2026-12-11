package accountdelete

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Audit actions a deletion writes. The audit rows outlive the account.
const (
	AuditRequested = "studio_account.delete_requested"
	AuditCancelled = "studio_account.delete_cancelled"
	AuditDeleted   = "studio_account.deleted"
	AuditResource  = "user"
)

// ErrMailUnavailable refuses a request whose cancel or confirm link cannot be mailed.
var ErrMailUnavailable = errors.New("deleting an account needs outgoing mail, which is not configured")

// Notifier mails the account holder and the owners of orgs that lose a key.
type Notifier interface {
	CanMail() bool
	DeletionRequested(ctx context.Context, address string, dueAt time.Time, cancelToken string)
	DeletionConfirm(ctx context.Context, address, token string) error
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
}

// Service is the one deletion path the holder's request and the admin's delete share.
type Service struct {
	deps       Deps
	now        func() time.Time
	background func(func())
}

// NewService builds the service; follow-up work runs in a goroutine.
func NewService(deps Deps) *Service {
	return &Service{deps: deps, now: time.Now, background: func(work func()) { go work() }}
}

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
	// Deleted is true when an admin's deletion removed the account in the call.
	Deleted bool
}

// Request records the holder's own deletion: the account is switched off and
// its credentials revoked now, and a cancel link is mailed for the grace period.
func (s *Service) Request(ctx context.Context, userID string) (*Outcome, error) {
	return s.requestSelf(ctx, userID, "")
}

// StartConfirm mails an account with no password the link its request needs.
func (s *Service) StartConfirm(ctx context.Context, user *domain.User) error {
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
	if err := s.deps.Store.SaveDeletionConfirm(ctx, user.ID, hash, s.now().UTC().Add(ConfirmWindow)); err != nil {
		return err
	}
	return s.deps.Notifier.DeletionConfirm(ctx, user.Email, token)
}

// Confirm records the deletion of an account with no password, with the mailed token.
func (s *Service) Confirm(ctx context.Context, userID, token string) (*Outcome, error) {
	if token == "" {
		return nil, ErrTokenInvalid
	}
	return s.requestSelf(ctx, userID, HashToken(token))
}

func (s *Service) requestSelf(ctx context.Context, userID, confirmHash string) (*Outcome, error) {
	if !s.canMail() {
		return nil, ErrMailUnavailable
	}
	token, hash, err := mintToken()
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	req := Request{UserID: userID, RequestedBy: RequestedBySelf, Now: now, DueAt: now.Add(GracePeriod),
		CancelHash: hash, ConfirmHash: confirmHash, RefuseSuspended: true}
	revoked, err := s.deps.Store.RequestDeletion(ctx, req)
	if err != nil {
		return nil, err
	}
	s.afterRequest(ctx, userID, userID, revoked, req.DueAt)
	s.deps.Notifier.DeletionRequested(context.WithoutCancel(ctx), revoked.Email, req.DueAt, token)
	return &Outcome{DueAt: req.DueAt}, nil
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
	err = s.purge(ctx, userID, now)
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
	s.audit(ctx, AuditRequested, actorID, userID, map[string]any{
		"dueAt": dueAt, "sessionsEnded": revoked.Sessions, "sshKeysRevoked": revoked.SSHKeys,
		"keysRevoked": len(revoked.Keys), "projectsScheduled": revoked.Scheduled,
	})
	s.mailTeams(context.WithoutCancel(ctx), revoked)
	scheduled := revoked.Scheduled
	detached := context.WithoutCancel(ctx)
	s.background(func() { s.schedule(detached, userID, scheduled) })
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
// is scheduled under a hold on the pending deletion, which a cancel waits for:
// once a cancel is through, nothing more is scheduled.
func (s *Service) schedule(ctx context.Context, userID string, projects []string) {
	for _, projectID := range projects {
		if !s.scheduleOne(ctx, userID, projectID) {
			return
		}
	}
}

// scheduleOne reports false when the deletion is no longer pending, or cannot be read, so the rest stop.
func (s *Service) scheduleOne(ctx context.Context, userID, projectID string) bool {
	pending, release, err := s.deps.Store.HoldPending(ctx, userID)
	if err != nil {
		log.Printf("account deletion: hold the deletion of %s: %v", userID, err)
		return false
	}
	if !pending {
		return false
	}
	defer release()
	status, err := s.deps.Projects.ProjectStatus(ctx, projectID)
	if err != nil {
		log.Printf("account deletion: read project %s: %v", projectID, err)
		return true
	}
	if status == "" || deletionUnderway(status) {
		return true
	}
	if err := s.deps.Projects.ScheduleProjectDeletion(ctx, projectID); err != nil {
		log.Printf("account deletion: schedule project %s: %v", projectID, err)
	}
	return true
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
	var notRestored []string
	for _, projectID := range cancelled.Scheduled {
		if err := s.restore(ctx, projectID); err != nil {
			log.Printf("account deletion: cancel the deletion of project %s: %v", projectID, err)
			notRestored = append(notRestored, projectID)
		}
	}
	s.audit(ctx, AuditCancelled, cancelled.UserID, cancelled.UserID, map[string]any{
		"projectsRestored": len(cancelled.Scheduled) - len(notRestored), "projectsNotRestored": notRestored,
	})
	return cancelled, nil
}

// restore cancels a project's scheduled deletion. A live project needs nothing; one that is gone,
// being deleted or still being stopped is an error, so the cancel never counts it as restored.
func (s *Service) restore(ctx context.Context, projectID string) error {
	status, err := s.deps.Projects.ProjectStatus(ctx, projectID)
	switch {
	case err != nil:
		return err
	case status == string(domain.StatusPendingDeletion):
		return s.deps.Projects.CancelProjectDeletion(ctx, projectID)
	case status == "":
		return errProjectGone
	case status == string(domain.StatusPausing) || domain.IsDeletionStatus(status):
		return fmt.Errorf("project is %s", status)
	}
	return nil
}

var errProjectGone = errors.New("project is gone")

// deletionUnderway says a project is already scheduled for deletion or being deleted.
func deletionUnderway(status string) bool {
	return status == string(domain.StatusPendingDeletion) || domain.IsDeletionStatus(status)
}

// Report is what one pass of RunDue did.
type Report struct {
	Purged  int
	Waiting int
	Failed  int
}

// RunDue keeps each pending deletion's projects scheduled and removes every
// account whose grace period is over and whose projects are gone.
func (s *Service) RunDue(ctx context.Context) Report {
	var report Report
	pending, err := s.deps.Store.PendingDeletions(ctx)
	if err != nil {
		log.Printf("account deletion sweep: list: %v", err)
		report.Failed++
		return report
	}
	now := s.now().UTC()
	for _, due := range pending {
		s.schedule(ctx, due.UserID, due.Scheduled)
		if due.DueAt.After(now) {
			continue
		}
		err := s.purge(ctx, due.UserID, now)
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
	return report
}

// purgeWaits says the purge refused for now and the sweep tries again.
func purgeWaits(err error) bool {
	return errors.Is(err, ErrProjectsRemain) || errors.Is(err, ErrOrgShared) || errors.Is(err, ErrNotDue)
}

func (s *Service) purge(ctx context.Context, userID string, now time.Time) error {
	purged, err := s.deps.Store.PurgeAccount(ctx, userID, now)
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
	s.deps.Notifier.AccountDeleted(context.WithoutCancel(ctx), purged.Email)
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
	case self && h.Suspended:
		return ErrSuspended
	case h.PendingDue != nil:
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
