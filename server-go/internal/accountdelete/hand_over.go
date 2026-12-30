package accountdelete

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A deletion that stopped because somebody else uses the account's org (EXC-1324): after the end of the cancel
// link only staff can move it on, by handing the org to an Owner or Admin in it. Nothing does it by itself.

var (
	// ErrNotStuck refuses a hand over for an account that is not in the list of stuck deletions.
	ErrNotStuck = errors.New("this account's deletion is not stuck: its holder may still keep the account, or it has finished")
	// ErrHandOverToSelf refuses staff who name themselves as the new owner.
	ErrHandOverToSelf = errors.New("you cannot hand an organization to yourself; another member of staff has to do it")
	// ErrOwnerSuspended holds the org of a suspended account, as its own hand over is held.
	ErrOwnerSuspended = errors.New("the leaving account is suspended; its organization cannot change hands while it is")
	// ErrProjectsNotBack means a project the deletion scheduled could not be brought back yet; the org did not move.
	ErrProjectsNotBack = errors.New("a project of the organization could not be brought back yet, so nothing was handed over; try again in a few minutes")
)

// PlanFullError means the org's plan has no room for a project the deletion stopped; Reason names what holds it.
type PlanFullError struct{ Reason string }

func (e *PlanFullError) Error() string { return e.Reason }

// ProjectNotBackError names the project that could not be brought back.
type ProjectNotBackError struct {
	Project string
	Err     error
}

func (e *ProjectNotBackError) Error() string { return "project " + e.Project + ": " + e.Err.Error() }

func (e *ProjectNotBackError) Unwrap() error { return e.Err }

// StillScheduledError means projects of the org are scheduled for deletion by somebody other than the account's
// deletion; DueAt is when the last of them is due.
type StillScheduledError struct {
	Projects []string
	DueAt    time.Time
}

func (e *StillScheduledError) Error() string {
	return "projects still scheduled for deletion: " + strings.Join(e.Projects, ", ")
}

// HandOverChoice is what staff see before they hand an org over.
type HandOverChoice struct {
	OrgName string          `json:"orgName"`
	Plan    string          `json:"plan"`
	People  []HandOverTaker `json:"people"`
}

// HandOverTaker is a person who can take the org.
type HandOverTaker struct {
	UserID string `json:"userId"`
	Email  string `json:"email"`
	Role   string `json:"role"`
}

// Held is the deletion's own list of what it scheduled in one org.
type Held struct {
	Queued           []string
	Names            map[string]string
	RestoreDue       map[string]time.Time
	UnrecordedBefore time.Time
}

// HandOverStore is the platform database's side of a staff hand over.
type HandOverStore interface {
	// HandOverChoice refuses whatever a hand over would refuse whoever takes the org, and lists who can.
	HandOverChoice(ctx context.Context, userID, orgID string) (*HandOverChoice, error)
	// HeldProjects reads what the deletion scheduled in the org, under the caller's lease on the deletion.
	HeldProjects(ctx context.Context, userID, orgID string) (*Held, error)
	// HandOverStuck moves the org and takes its projects off the deletion, in one transaction.
	HandOverStuck(ctx context.Context, claim *SchedulingClaim, staffID, orgID, toUserID string) (*Transfer, error)
}

// HandOverChoice lists who can take the org of a stuck deletion.
func (s *Service) HandOverChoice(ctx context.Context, userID, orgID string) (*HandOverChoice, error) {
	if s.deps.HandOver == nil {
		return nil, errors.New("hand over is not wired")
	}
	return s.deps.HandOver.HandOverChoice(ctx, userID, orgID)
}

// HandOverStuck brings back what the deletion scheduled in the org, as a cancel does, then hands the org to
// toUserID and removes the leaving account if nothing else blocks it. The org moves last: until then it is
// shared, so nothing of it is torn down, and a hand over that stops half way is asked again. What it brings
// back stays unprotected until the org has moved, so the deletion can still take it if the org is left alone.
func (s *Service) HandOverStuck(ctx context.Context, staffID, userID, orgID, toUserID string) (*Transfer, error) {
	if toUserID == staffID {
		return nil, ErrHandOverToSelf
	}
	choice, err := s.HandOverChoice(ctx, userID, orgID)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(choice.People, func(p HandOverTaker) bool { return p.UserID == toUserID }) {
		return nil, ErrTargetNotEligible
	}
	claim, err := s.deps.Store.ClaimScheduling(ctx, userID)
	if err != nil {
		return nil, err
	}
	if claim == nil {
		return nil, ErrBusy
	}
	// A request that goes away must not leave the projects half brought back under the lease.
	ctx = context.WithoutCancel(ctx)
	moved, err := s.handOverLeased(ctx, claim, staffID, orgID, toUserID)
	if _, releaseErr := s.release(ctx, claim, Queued{}); releaseErr != nil {
		log.Printf("account deletion: end the lease on the deletion of %s: %v", userID, releaseErr)
	}
	if err != nil {
		return nil, err
	}
	s.background(func() { s.purgeAfterDeleteNow(ctx, userID) })
	return moved, nil
}

func (s *Service) handOverLeased(ctx context.Context, claim *SchedulingClaim, staffID, orgID, toUserID string) (*Transfer, error) {
	held, err := s.deps.HandOver.HeldProjects(ctx, claim.UserID, orgID)
	if err != nil {
		return nil, err
	}
	asCancel := &Cancelled{UserID: claim.UserID, RequestedAt: claim.RequestedAt, Queued: held.Queued,
		RestoreDue: held.RestoreDue, UnrecordedBefore: held.UnrecordedBefore, LeaveUnprotected: true}
	for _, projectID := range held.Queued {
		if err := s.bringBackHeld(ctx, asCancel, projectID); err != nil {
			var full *PlanFullError
			if !errors.As(err, &full) {
				err = fmt.Errorf("%w: %w", ErrProjectsNotBack, err)
			}
			return nil, &ProjectNotBackError{Project: held.Names[projectID], Err: err}
		}
	}
	return s.deps.HandOver.HandOverStuck(ctx, claim, staffID, orgID, toUserID)
}

// bringBackHeld restores a project the deletion holds. One still scheduled with another date than the recorded
// one is brought back too: its teardown is held while the org is shared, so nothing else would end it. One that
// is gone or being deleted stays as it is.
func (s *Service) bringBackHeld(ctx context.Context, asCancel *Cancelled, projectID string) error {
	err := s.restore(ctx, asCancel, projectID)
	if !errors.Is(err, errNotRestorable) {
		return err
	}
	status, err := s.deps.Projects.ProjectStatus(ctx, projectID)
	if err != nil || status != string(domain.StatusPendingDeletion) {
		return err
	}
	return s.takeBack(ctx, asCancel, projectID)
}
