package accountdelete

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

// The time rules of a deletion that cannot finish (EXC-1127). The platform's own law reading (Vietnam Decree 356
// Art 5, EXC-1111) is 20 days from the request to delete the personal data; a deletion that is still pending 18
// days after it was asked says so, two days before the deadline.
const (
	// StuckAfter is how long past its due date a pending deletion may run before it is called stuck: an admin is
	// alerted, and the holder of a delete-now is told. Both kinds of deletion count from their own due date: a
	// delete-now is due when it is asked, a normal one 7 days after.
	StuckAfter = 24 * time.Hour
	// PersonalDataDeadline is the time the request has to be finished in.
	PersonalDataDeadline = 20 * 24 * time.Hour
	// DeadlineWarnAfter is when a still-pending deletion starts saying the deadline is near.
	DeadlineWarnAfter = 18 * 24 * time.Hour
	// stuckListLimit bounds what one pass reads; more than this stuck at once is a platform fault the alerts say.
	stuckListLimit = 500
)

// HashAddressAfter is how long after the request a deleted account's address is hashed (owner decision
// 2026-12-23). Platform database backups are kept 10 days (platformDb.backup.retention of the platform-aio
// chart), so a backup taken before the hashing is gone by about day 20: 9 days, the 10, and one more for the
// next daily backup. That is inside PersonalDataDeadline; a longer retention needs an earlier day here.
const HashAddressAfter = 9 * 24 * time.Hour

// AuditStuckNotified records that the holder was told a delete-now could not finish yet.
const AuditStuckNotified = "studio_account.delete_stuck_notified"

// Blocker kinds: what keeps a due account from being removed.
const (
	// BlockerProject is a project (a database and what hangs on it) that is not gone.
	BlockerProject = "project"
	// BlockerContainer is a project container with no database that is not gone.
	BlockerContainer = "container"
	// BlockerSharedOrg is an org the account owned alone when it asked, which has other members now.
	BlockerSharedOrg = "shared_org"
	// BlockerSuspension is a suspension of an account that asked for its own deletion (EXC-1134).
	BlockerSuspension = "suspension"
	// BlockerCancelLink is a new cancel link that is not sent yet: the wait starts with the mail (EXC-1134).
	BlockerCancelLink = "cancel_link"
)

// maxReasonLength cuts a failure text an admin reads in a list.
const maxReasonLength = 300

// Blocker is one thing that keeps a due deletion from finishing.
type Blocker struct {
	Kind        string `json:"kind"`
	ProjectID   string `json:"projectId,omitempty"`
	ProjectName string `json:"projectName,omitempty"`
	OrgID       string `json:"orgId"`
	OrgName     string `json:"orgName"`
	Status      string `json:"status,omitempty"`
	// Failure is the last failure the platform recorded for the project, if any. For an admin only.
	Failure string `json:"failure,omitempty"`
}

// Reason is what an admin reads: why this blocker is still there, in the platform's own words.
func (b Blocker) Reason() string {
	switch {
	case b.Kind == BlockerSuspension:
		return "the account is suspended; it is removed once the suspension is lifted, and on day 20 after the request by itself"
	case b.Kind == BlockerCancelLink:
		return "the mail with a new cancel link is not sent yet; the 7 days start when it is"
	case b.Kind == BlockerSharedOrg:
		return "the org has other members now; ownership must move before the account can go"
	case b.Failure != "":
		return "removal failed: " + truncate(b.Failure, maxReasonLength)
	case b.Kind == BlockerContainer && b.Status == "DELETED":
		return "marked deleted, but apps or sites still hold it"
	case b.Status == "DELETING":
		return "its teardown is running or stopped part way"
	case b.Status == "BACKUPS_PENDING_DELETE":
		return "waiting for its backups to be purged"
	case b.Status == "PENDING_DELETION":
		return "still inside its deletion grace period"
	case b.Status == "FAILED":
		return "failed, and was never removed"
	}
	return "not scheduled for removal (status " + b.Status + ")"
}

// Label names the blocker in an alert: the project or the org, with its id.
func (b Blocker) Label() string {
	if b.Kind == BlockerSuspension {
		return "the account's suspension"
	}
	if b.Kind == BlockerCancelLink {
		return "the holder's cancel link"
	}
	if b.Kind == BlockerSharedOrg {
		return fmt.Sprintf("org %s (%s)", b.OrgName, b.OrgID)
	}
	name := b.ProjectName
	if name == "" {
		name = b.ProjectID
	}
	return fmt.Sprintf("project %s (%s) of org %s", name, b.ProjectID, b.OrgName)
}

func truncate(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

// Stuck is a pending deletion that is more than StuckAfter past its due date, with what blocks it. Ages are read
// from the database's clock, the clock the purge reads.
type Stuck struct {
	UserID string
	// Email is for the one mail to the holder and the admin list; it never goes into an alert, which outlives the account.
	Email       string
	DeleteNow   bool
	RequestedAt time.Time
	DueAt       time.Time
	// PastDue is how long ago the deletion was due, and Age how long ago it was asked.
	PastDue time.Duration
	Age     time.Duration
	// Notified is true once the holder was told (delete-now only).
	Notified bool
	// LinkOwed is a waiting deletion whose new cancel link is not sent: it has no due date yet.
	LinkOwed bool
	// Suspended is an account a suspension stands on: it is sent no notice.
	Suspended bool
	Blockers  []Blocker
}

// Phase says how close the 20-day deadline is.
type Phase int

const (
	// PhaseStuck is past due by more than StuckAfter and still under 18 days old.
	PhaseStuck Phase = iota
	// PhaseDeadlineNear is 18 days or more since the request.
	PhaseDeadlineNear
	// PhaseDeadlinePassed is 20 days or more since the request.
	PhaseDeadlinePassed
)

// Phase is the deadline phase of the deletion's age.
func (s Stuck) Phase() Phase {
	switch {
	case s.Age >= PersonalDataDeadline:
		return PhaseDeadlinePassed
	case s.Age >= DeadlineWarnAfter:
		return PhaseDeadlineNear
	}
	return PhaseStuck
}

// DeadlineAt is when the 20 days since the request end.
func (s Stuck) DeadlineAt() time.Time { return s.RequestedAt.Add(PersonalDataDeadline) }

// DaysLeft is the whole days until the deadline, rounded up; 0 once it has passed.
func (s Stuck) DaysLeft() int {
	left := PersonalDataDeadline - s.Age
	if left <= 0 {
		return 0
	}
	return int((left + 24*time.Hour - 1) / (24 * time.Hour))
}

// BlockerLabels joins what blocks the deletion for an alert.
func (s Stuck) BlockerLabels() string {
	if len(s.Blockers) == 0 {
		return "nothing the platform can name; the purge itself fails (see the sweep log)"
	}
	parts := make([]string, 0, len(s.Blockers))
	for _, b := range s.Blockers {
		parts = append(parts, b.Label()+": "+b.Reason())
	}
	return strings.Join(parts, "; ")
}

// StuckStore reads the deletions that cannot finish and settles the one mail to a holder.
type StuckStore interface {
	// StuckDeletions lists the pending deletions more than after past their due date, oldest due first, each with
	// what blocks it. The database's clock judges the time.
	StuckDeletions(ctx context.Context, after time.Duration) ([]Stuck, error)
	// ClaimStuckNotice settles the holder's mail for the one caller that finds it unsettled, and answers the
	// address to send it to. Only a delete-now past due by more than after has one; claimed is false otherwise.
	ClaimStuckNotice(ctx context.Context, userID string, after time.Duration) (address string, claimed bool, err error)
	// ReleaseStuckNotice makes the mail owed again after a send that failed.
	ReleaseStuckNotice(ctx context.Context, userID string) error
}

// StuckNotice is what the holder is told blocks the deletion, in the holder's own words: the names of their
// projects and orgs, nothing of how the platform removes them.
type StuckNotice struct {
	Projects []string
	Orgs     []string
}

// StuckNotifier mails the holder of a delete-now that cannot finish.
type StuckNotifier interface {
	CanMail() bool
	DeletionStuck(ctx context.Context, address string, notice StuckNotice) error
}

// StuckAlerts keeps the platform alerts of stuck deletions in step with the list: one is raised for each phase a
// deletion reaches, and every alert of a deletion that is not in the list (it finished) is closed.
type StuckAlerts interface {
	SyncStuck(ctx context.Context, stuck []Stuck)
}

// reportStuck runs at the end of a sweep pass. A list that cannot be read changes nothing: it says nothing about
// whether the deletions are stuck, so no alert is closed on it.
func (s *Service) reportStuck(ctx context.Context, report *Report) {
	if s.deps.Stuck == nil {
		return
	}
	stuck, err := s.deps.Stuck.StuckDeletions(ctx, StuckAfter)
	if err != nil {
		log.Printf("account deletion sweep: list stuck deletions: %v", err)
		report.Failed++
		return
	}
	report.Stuck = len(stuck)
	if s.deps.StuckAlerts != nil {
		s.deps.StuckAlerts.SyncStuck(ctx, stuck)
	}
	for i := range stuck {
		s.tellHolder(ctx, &stuck[i])
	}
}

// tellHolder mails the holder of a delete-now once. The mail is claimed before it is sent, so two replicas send
// one, and given back when the send fails so the next pass tries again. Without outgoing mail nothing is claimed.
func (s *Service) tellHolder(ctx context.Context, stuck *Stuck) {
	if !stuck.DeleteNow || stuck.Notified || stuck.Suspended || s.deps.StuckMail == nil || !s.deps.StuckMail.CanMail() {
		return
	}
	address, claimed, err := s.deps.Stuck.ClaimStuckNotice(ctx, stuck.UserID, StuckAfter)
	if err != nil {
		log.Printf("account deletion sweep: claim the stuck notice of %s: %v", stuck.UserID, err)
		return
	}
	if !claimed || address == "" || emailhash.IsHashed(address) {
		return
	}
	notice := holderNotice(stuck.Blockers)
	if err := s.deps.StuckMail.DeletionStuck(ctx, address, notice); err != nil {
		log.Printf("account deletion sweep: mail the stuck notice of %s: %v", stuck.UserID, err)
		if err := s.deps.Stuck.ReleaseStuckNotice(ctx, stuck.UserID); err != nil {
			log.Printf("account deletion sweep: give back the stuck notice of %s: %v", stuck.UserID, err)
		}
		return
	}
	s.audit(ctx, AuditStuckNotified, "", stuck.UserID, map[string]any{"blockers": len(stuck.Blockers)})
}

// holderNotice names what blocks the deletion as the holder knows it.
func holderNotice(blockers []Blocker) StuckNotice {
	var notice StuckNotice
	for _, b := range blockers {
		if b.Kind == BlockerSuspension || b.Kind == BlockerCancelLink {
			continue
		}
		if b.Kind == BlockerSharedOrg {
			notice.Orgs = append(notice.Orgs, b.OrgName)
			continue
		}
		name := b.ProjectName
		if name == "" {
			name = b.ProjectID
		}
		notice.Projects = append(notice.Projects, name)
	}
	return notice
}
