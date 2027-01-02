// Package adminconsole is the platform admin's view of every account, org and
// project, and the one operation that acts on abuse: suspending an account
// together with everything it runs (EXC-757).
package adminconsole

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/duework"
)

const (
	AuditActionSuspend     = "user.suspend"
	AuditActionUnsuspend   = "user.unsuspend"
	AuditActionProjectOpen = "admin.project.open"
	auditResourceUser      = "user"
	maxReasonLength        = 500
	platformRolePrefix     = "platform_"
)

var (
	ErrUserNotFound     = errors.New("user not found")
	ErrReasonRequired   = errors.New("a reason is required to suspend an account")
	ErrReasonTooLong    = errors.New("the reason is too long")
	ErrProtectedAccount = errors.New("platform accounts and your own account cannot be suspended")
)

// Actor is the admin acting, for the audit entry.
type Actor struct {
	ID string
	IP string
}

// UserRef is what suspension needs to know about an account.
type UserRef struct {
	ID        string
	Email     string
	Role      string
	Active    bool
	Suspended bool
	// MailSent is set once the suspension mail is settled: sent, or not owed.
	MailSent bool
	// DeletionOn is the last day a deletion the holder asked for waits under a suspension, and DeletingNow is a
	// delete-now of theirs under way (EXC-1134).
	DeletionOn  *time.Time
	DeletingNow bool
}

// OwnedApp is an app in a project the account owns.
type OwnedApp struct {
	ProjectID string
	AppID     string
	Name      string
	Status    string
	Replicas  int
	// ProjectName is what the owner sees the project called.
	ProjectName string
}

// Suspension is the abuse_suspensions row.
type Suspension struct {
	UserID string
	Email  string
	Reason string
	Code   ReasonCode
	At     time.Time
	// DeleteOrg is the organisation to delete with it, "" for none. A release drops the order with the row.
	DeleteOrg string
}

// SuspendedApp is an app a suspension stopped and the replicas it ran, so an
// unsuspend restores exactly those and leaves an app the user paused alone.
type SuspendedApp struct {
	ProjectID        string `json:"projectId"`
	AppID            string `json:"appId"`
	AppName          string `json:"appName"`
	PreviousReplicas int    `json:"previousReplicas"`
	// ProjectName only feeds the account holder's mail; it is not stored.
	ProjectName string `json:"-"`
	// Rest is how long a release leaves the app alone after a start that came to nothing.
	Rest time.Duration `json:"-"`
	// Failed and Refused are its release's starts so far that came to nothing.
	Failed, Refused int `json:"-"`
}

// SuspensionStore persists a suspension. Suspend and Unsuspend each change the
// account and its records in one transaction.
type SuspensionStore interface {
	FindUser(ctx context.Context, id string) (*UserRef, error)
	OwnedApps(ctx context.Context, userID string) ([]OwnedApp, error)
	// OwnedProjects lists the ids of the projects of the orgs the account owns, and those it created.
	OwnedProjects(ctx context.Context, userID string) ([]string, error)
	Suspend(ctx context.Context, suspension Suspension, apps []SuspendedApp) error
	// RecordSuspendedApps keeps the apps a suspension stopped, for the unsuspend to resume.
	RecordSuspendedApps(ctx context.Context, userID string, apps []SuspendedApp) error
	Unsuspend(ctx context.Context, userID string) error
	SuspendedApps(ctx context.Context, userID string) ([]SuspendedApp, error)
	// ClaimMail settles the suspension mail for one caller: true only for the
	// one that found it unsettled, so concurrent suspends send one mail.
	ClaimMail(ctx context.Context, userID string) (bool, error)
	// ReleaseMail gives the claim back after a send that failed, so a retry sends it.
	ReleaseMail(ctx context.Context, userID string) error
	ForgetSuspendedApp(ctx context.Context, userID, projectID, appID string) error
	// NoteStop records that a stop landed on a released account.
	NoteStop(ctx context.Context, userID string) error
	// NoteOpening records that an opening landed on an account suspended meanwhile.
	NoteOpening(ctx context.Context, userID string) error
	// CountFailedStart counts a release's start that came to nothing; givenUp says the release makes no more of them.
	CountFailedStart(ctx context.Context, userID, projectID, appID string, refused bool) (givenUp bool, err error)
	// HandOver notes the work the account's standing asks for, for a row made for the other standing.
	HandOver(ctx context.Context, userID string) error
	// FinishWork removes a row its holder has done; one noted again meanwhile, or that must stay, is due at again.
	FinishWork(ctx context.Context, kind, userID, owner string) (done bool, again time.Time, err error)
	// ClaimClosureMail settles the closure mail of one org for one caller: true
	// only for the one that found it unsent, so concurrent revokes send one mail.
	ClaimClosureMail(ctx context.Context, userID, orgID string) (bool, error)
	// ReleaseClosureMail gives the claim back after a send that failed.
	ReleaseClosureMail(ctx context.Context, userID, orgID string) error
	// MarkClosureMailSent records that the claimed mail went out.
	MarkClosureMailSent(ctx context.Context, userID, orgID string) error
	// ClosureMailSent says whether the claimed mail went out; false for a
	// claim still being sent.
	ClosureMailSent(ctx context.Context, userID, orgID string) (bool, error)
}

// AppControl stops and restarts an app through the app lifecycle, which scales
// the workload and records the replicas it ran.
type AppControl interface {
	// StopApp pauses an app, including one still rolling out.
	StopApp(ctx context.Context, projectID, appID string) (*apphost.App, error)
	ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error)
}

// ServingStep stops one thing a suspended account's project still serves
// besides its apps (sites, functions, public database ports), and brings it
// back on an unsuspend. A step must be safe to repeat.
type ServingStep interface {
	Name() string
	Stop(ctx context.Context, projectID string) error
	Restore(ctx context.Context, projectID string) error
}

// ServingFailure names a step that could not stop or restore a project, and why.
type ServingFailure struct {
	ProjectID string `json:"projectId"`
	Step      string `json:"step"`
	Reason    string `json:"reason"`
}

// CreditHold says whether an app is kept stopped because its org's credit is used
// up. An unsuspend never starts such an app: it comes back when credit does.
type CreditHold interface {
	HeldForCredit(ctx context.Context, projectID, appID string) (bool, error)
}

// SetCreditHold wires the credit rule into the unsuspend; with none, every app a suspension stopped is resumed.
func (s *SuspensionService) SetCreditHold(hold CreditHold) { s.creditHold = hold }

// AuditWriter records the admin's action.
type AuditWriter interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

// AppFailure names an app an operation could not move, and why.
type AppFailure struct {
	ProjectID string `json:"projectId"`
	AppID     string `json:"appId"`
	AppName   string `json:"appName"`
	Reason    string `json:"reason"`
}

// Result says what a suspend or unsuspend did to the account's apps.
type Result struct {
	UserID       string         `json:"userId"`
	Status       string         `json:"status"`
	AppsStopped  []SuspendedApp `json:"appsStopped"`
	AppsRestored []SuspendedApp `json:"appsRestored"`
	AppsFailed   []AppFailure   `json:"appsFailed"`
	// AppsHeldForCredit are apps the unsuspend left stopped because their org's credit is used up (EXC-866).
	AppsHeldForCredit []SuspendedApp `json:"appsHeldForCredit,omitempty"`
	// ServingFailed lists what could not be stopped or restored beyond the apps (EXC-845).
	ServingFailed []ServingFailure `json:"servingFailed,omitempty"`

	// startsFailed are the AppsFailed that count as a try; startsWait are apps whose next try is not due.
	startsFailed, startsWait int
}

// SuspensionService suspends and unsuspends accounts.
type SuspensionService struct {
	store   SuspensionStore
	apps    AppControl
	audit   AuditWriter
	now     func() time.Time
	history SuspensionHistory

	steps       []ServingStep
	creditHold  CreditHold
	announcer   ProjectAnnouncer
	notifier    SuspensionNotifier
	notStarted  func(ctx context.Context, projectID, appID string, refused bool)
	mailEnabled func(context.Context) bool

	// closing and opening take the accounts to finish from the shared table, each with places of its own: a slow
	// release never keeps a suspended account waiting.
	closing, opening *duework.Dispatcher
}

func NewSuspensionService(store SuspensionStore, apps AppControl, audit AuditWriter) *SuspensionService {
	return &SuspensionService{store: store, apps: apps, audit: audit, now: time.Now}
}

// Suspend blocks the account, writes the suspension, stops the apps it runs
// and, while the mail flag is on, tells the account holder which rule it broke. The block comes first and stands whatever happens to the apps: an app
// that will not stop is reported, never a reason to leave the account usable.
func (s *SuspensionService) Suspend(ctx context.Context, actor Actor, userID string, why Reason) (*Result, error) {
	reason, err := cleanReason(why.Text)
	if err != nil {
		return nil, err
	}
	code, err := ParseReasonCode(string(why.Code))
	if err != nil {
		return nil, err
	}
	user, err := s.store.FindUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("look up user: %w", err)
	}
	if user == nil {
		return nil, ErrUserNotFound
	}
	if user.ID == actor.ID || strings.HasPrefix(user.Role, platformRolePrefix) {
		return nil, ErrProtectedAccount
	}
	// The suspension is written first: it is what refuses the org's other
	// members, so an app created while the list is read is refused too. A
	// failure after it leaves the account suspended; suspending again retries.
	suspension := Suspension{UserID: userID, Email: user.Email, Reason: reason, Code: code, At: s.now().UTC(), DeleteOrg: why.DeleteOrg}
	if err := s.store.Suspend(ctx, suspension, nil); err != nil {
		return nil, fmt.Errorf("suspend account: %w", err)
	}
	// The account is suspended from here on, so what it runs is stopped even when the admin's request has
	// ended. Nothing below waits without end: each part has stopLimit of its own.
	ctx = context.WithoutCancel(ctx)
	result, err := s.closeAll(ctx, actor, userID, reason)
	if err != nil {
		return nil, err
	}
	last, cancel := context.WithTimeout(ctx, stopLimit)
	defer cancel()
	s.notify(last, user, why, code, result.AppsFailed)
	return result, nil
}

// closeAll stops everything a suspended account runs. It is safe to repeat: the pass calls it with no reason,
// for a suspension that was already audited.
func (s *SuspensionService) closeAll(ctx context.Context, actor Actor, userID, reason string) (*Result, error) {
	announceFailed, owned, toStop, toReopen, err := s.listAndRecord(ctx, actor, userID, reason)
	if err != nil {
		return nil, err
	}
	result := &Result{UserID: userID, Status: StatusSuspended, AppsStopped: []SuspendedApp{}, AppsRestored: []SuspendedApp{}, AppsFailed: []AppFailure{}}
	for _, app := range toStop {
		if err := s.stopOwed(ctx, actor, userID, app); err != nil {
			result.AppsFailed = append(result.AppsFailed, failure(app, err))
			continue
		}
		result.AppsStopped = append(result.AppsStopped, app)
	}
	s.endDeploysOfPaused(ctx, actor, userID, owned, toReopen, result)
	listing, stopListing := context.WithTimeout(ctx, stopLimit)
	defer stopListing()
	result.ServingFailed = append(announceFailed, s.runSteps(listing, userID, "stop", func(step ServingStep, projectID string) error {
		return s.closeStep(ctx, actor, userID, projectID, step, toReopen)
	})...)
	return result, nil
}

// listAndRecord is the bookkeeping before the stops: tell the gateways, list the apps, keep the ones an
// unsuspend starts again, and audit.
func (s *SuspensionService) listAndRecord(ctx context.Context, actor Actor, userID, reason string) ([]ServingFailure, []OwnedApp, []SuspendedApp, []SuspendedApp, error) {
	ctx, cancel := context.WithTimeout(ctx, stopLimit)
	defer cancel()
	announceFailed := s.announce(ctx, userID, "stop")
	owned, err := s.store.OwnedApps(ctx, userID)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("list the account's apps: %w", err)
	}
	toStop := appsThatMayRun(owned)
	if err := s.store.RecordSuspendedApps(ctx, userID, toStop); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("record the apps to stop: %w", err)
	}
	// An app an earlier suspension stopped reads as paused now, but a release starts it all the same.
	toReopen, err := s.store.SuspendedApps(ctx, userID)
	if err != nil {
		log.Printf("ERROR: suspension: read the apps a release of %s starts again: %v", userID, err)
	}
	for _, app := range toStop {
		if !includes(toReopen, app.ProjectID, app.AppID) {
			toReopen = append(toReopen, app)
		}
	}
	if reason != "" {
		s.record(ctx, actor, AuditActionSuspend, userID, reason)
	}
	return announceFailed, owned, toStop, toReopen, nil
}

// endDeploysOfPaused stops the paused apps too: a deploy still rolling on one
// would end with it running. None is recorded for the unsuspend, which leaves a
// paused app paused; only a stop that fails is reported, and a release starts none of them.
func (s *SuspensionService) endDeploysOfPaused(ctx context.Context, actor Actor, userID string, owned []OwnedApp, toReopen []SuspendedApp, result *Result) {
	for _, app := range owned {
		if app.Status != apphost.StatusStopped {
			continue
		}
		var err error
		if includes(toReopen, app.ProjectID, app.AppID) {
			err = s.stopOwed(ctx, actor, userID, SuspendedApp{ProjectID: app.ProjectID, AppID: app.AppID, AppName: app.Name, PreviousReplicas: app.Replicas, ProjectName: app.ProjectName})
		} else {
			err = s.stopApp(ctx, userID, app.ProjectID, app.AppID, nil)
		}
		if err != nil {
			result.AppsFailed = append(result.AppsFailed, AppFailure{ProjectID: app.ProjectID, AppID: app.AppID, AppName: app.Name, Reason: err.Error()})
		}
	}
}

// AddServingSteps wires what a suspension stops besides apps, and an unsuspend restores.
func (s *SuspensionService) AddServingSteps(steps ...ServingStep) {
	s.steps = append(s.steps, steps...)
}

// runSteps applies a step to every project the account owns. Each failure is
// logged and reported, never a reason to stop the rest or undo the suspension.
func (s *SuspensionService) runSteps(ctx context.Context, userID, verb string, apply func(ServingStep, string) error) []ServingFailure {
	if len(s.steps) == 0 {
		return nil
	}
	projects, err := s.store.OwnedProjects(ctx, userID)
	if err != nil {
		log.Printf("ERROR: suspension %s: list the projects of %s: %v", verb, userID, err)
		return []ServingFailure{{Step: "list projects", Reason: err.Error()}}
	}
	var failed []ServingFailure
	for _, projectID := range projects {
		for _, step := range s.steps {
			if err := apply(step, projectID); err != nil {
				log.Printf("ERROR: suspension %s %s of %s: %v", verb, step.Name(), projectID, err)
				failed = append(failed, ServingFailure{ProjectID: projectID, Step: step.Name(), Reason: err.Error()})
			}
		}
	}
	return failed
}

// Unsuspend reactivates the account and resumes the apps the suspension
// stopped. An app that cannot resume keeps its record, so unsuspending again retries it.
func (s *SuspensionService) Unsuspend(ctx context.Context, actor Actor, userID, reason string) (*Result, error) {
	reason, err := cleanReason(reason)
	if err != nil {
		return nil, err
	}
	user, err := s.store.FindUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("look up user: %w", err)
	}
	if user == nil {
		return nil, ErrUserNotFound
	}
	if err := s.store.Unsuspend(ctx, userID); err != nil {
		return nil, fmt.Errorf("unsuspend account: %w", err)
	}
	s.record(ctx, actor, AuditActionUnsuspend, userID, reason)
	return s.openAll(ctx, actor, userID, s.announce(ctx, userID, restoreVerb))
}

func errListStopped(err error) error {
	return fmt.Errorf("list the apps the suspension stopped: %w", err)
}

// openApp starts one app the suspension stopped, or leaves it to the credit that holds it.
func (s *SuspensionService) openApp(ctx context.Context, actor Actor, userID string, app SuspendedApp, result *Result) error {
	held, err := s.heldForCredit(ctx, app)
	if err != nil {
		result.AppsFailed = append(result.AppsFailed, failure(app, err))
		return nil
	}
	if held {
		if err := s.store.ForgetSuspendedApp(ctx, userID, app.ProjectID, app.AppID); err != nil {
			return fmt.Errorf("forget held app: %w", err)
		}
		result.AppsHeldForCredit = append(result.AppsHeldForCredit, app)
		return nil
	}
	if err := s.startOwed(ctx, actor, userID, app); errors.Is(err, apphost.ErrProjectNotServable) {
		return nil // nothing is owed to a project that is being deleted or restored, and nothing was started
	} else if owedNothing(err) {
		return s.store.ForgetSuspendedApp(ctx, userID, app.ProjectID, app.AppID)
	} else if err != nil {
		result.AppsFailed = append(result.AppsFailed, failure(app, err))
		if errors.Is(err, apphost.ErrStartFailed) {
			result.startsFailed++
		}
		return nil
	}
	if err := s.store.ForgetSuspendedApp(ctx, userID, app.ProjectID, app.AppID); err != nil {
		return fmt.Errorf("forget restored app: %w", err)
	}
	result.AppsRestored = append(result.AppsRestored, app)
	return nil
}

// heldForCredit asks whether credit keeps the app stopped. An answer that cannot be read counts as a
// failure for that app, never as permission to start it.
func (s *SuspensionService) heldForCredit(ctx context.Context, app SuspendedApp) (bool, error) {
	if s.creditHold == nil {
		return false, nil
	}
	held, err := s.creditHold.HeldForCredit(ctx, app.ProjectID, app.AppID)
	if err != nil {
		return false, fmt.Errorf("read whether credit holds the app: %w", err)
	}
	return held, nil
}

// cleanReason trims the written reason every admin action carries and refuses
// a blank or oversized one.
func cleanReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", ErrReasonRequired
	}
	if len(reason) > maxReasonLength {
		return "", ErrReasonTooLong
	}
	return reason, nil
}

// appsThatMayRun picks the apps a pause would stop: the ones with pods, which
// is also what a later resume brings back. An app whose deploy or resume is
// still rolling out holds pods before it reads ACTIVE, and would converge to
// running after the suspension if it were left (EXC-845).
func appsThatMayRun(owned []OwnedApp) []SuspendedApp {
	out := []SuspendedApp{}
	for _, app := range owned {
		switch app.Status {
		case apphost.StatusRunning, apphost.StatusFailed, apphost.StatusPausing, apphost.StatusCreated, apphost.StatusResuming:
			out = append(out, SuspendedApp{ProjectID: app.ProjectID, AppID: app.AppID, AppName: app.Name, PreviousReplicas: app.Replicas, ProjectName: app.ProjectName})
		}
	}
	return out
}

func failure(app SuspendedApp, err error) AppFailure {
	return AppFailure{ProjectID: app.ProjectID, AppID: app.AppID, AppName: app.AppName, Reason: err.Error()}
}

// record audits the action; a failed audit write is logged, never a reason to
// undo a suspension the admin already made.
func (s *SuspensionService) record(ctx context.Context, actor Actor, action, userID, details string) {
	entry := &domain.AuditEntry{UserID: actor.ID, Action: action, Resource: auditResourceUser, ResourceID: userID, Details: details, IPAddress: actor.IP}
	if err := s.audit.LogAudit(ctx, entry); err != nil {
		log.Printf("ERROR: audit %s %s: %v", action, userID, err)
	}
}

func includes(apps []SuspendedApp, projectID, appID string) bool {
	return slices.ContainsFunc(apps, func(app SuspendedApp) bool { return app.ProjectID == projectID && app.AppID == appID })
}
