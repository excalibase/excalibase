// Package apppreviews keeps the previews of apps (EXC-660): one per open pull request of an app's
// repository, each at its own unguessable hostname, counted against the project's plan.
package apppreviews

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/trust"
)

// Preview statuses. REMOVING is a removal that has not finished; the sweep retries it.
const (
	StatusBuilding = "BUILDING"
	StatusReady    = "READY"
	StatusFailed   = "FAILED"
	StatusRemoving = "REMOVING"
)

const (
	randomBytes = 16
	// DefaultLifetime is how long a preview lives without a push before the sweep removes it.
	DefaultLifetime = 14 * 24 * time.Hour
	// RemovalGrace is how long a removal may take before the sweep takes it over: a removal in progress is not
	// retried underneath its caller.
	RemovalGrace = 10 * time.Minute
	sweepBatch   = 50
)

var (
	ErrLimitReached = errors.New("the project already has as many live previews as its plan allows; close a pull request or remove a preview")
	ErrInstallFull  = errors.New("this install has no room for another preview right now; try again later or ask its operator")
	ErrRemoving     = errors.New("this preview is being removed; push again once it is gone")
	ErrNotFound     = errors.New("preview not found")
	// ErrNotBuilding: the preview was settled, or moved on to another commit, by someone else first.
	ErrNotBuilding = errors.New("the preview is no longer building this commit")
	// ErrProjectNotServing: the project is suspended or going away, so it runs no new preview.
	ErrProjectNotServing = errors.New("the project is suspended or being deleted, so it runs no previews")
	// ErrNoContainer: the app has no container, so a preview of it could not be placed in one.
	ErrNoContainer = errors.New("the app has no container")
	// ErrForkPreview: an app preview is a running process, so a fork's code never gets one.
	ErrForkPreview = errors.New("pull requests from forks never get an app preview")
)

// InputError is a request refused for what it names.
type InputError struct{ Reason string }

// ErrAppDeleting is the refusal to open a preview of an app that is being deleted.
var ErrAppDeleting = &InputError{Reason: "the app is being deleted"}

func (e *InputError) Error() string { return e.Reason }

// commitName is a git object name, SHA-1 or SHA-256, as the host reports it.
var commitName = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// encoding is lowercase RFC 4648 base32 without padding: DNS-safe, 26 characters for 16 bytes.
var encoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// Preview is one pull request of an app served at its own hostname.
type Preview struct {
	ID        string `json:"id"`
	AppID     string `json:"appId"`
	ProjectID string `json:"projectId"`
	// Number is the pull request's number.
	Number   int    `json:"number"`
	Hostname string `json:"hostname"`
	Status   string `json:"status"`
	// CommitSHA is the commit last asked for; DeployedSHA the one now served.
	CommitSHA     string    `json:"commitSha"`
	DeployedSHA   string    `json:"deployedSha,omitempty"`
	FailureReason string    `json:"failureReason,omitempty"`
	CreatedBy     string    `json:"createdBy"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
	// ExpiresAt is when the sweep removes the preview if nothing is pushed first; set when listed, never stored, and
	// absent for a preview already being removed.
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// APIAccess says whether the preview's origin is on the project's CORS list now: applied or not applied. Set when
	// listed, never stored; empty when the list could not be read, so nothing is guessed.
	APIAccess string `json:"apiAccess,omitempty"`
}

// What a listed preview's APIAccess says.
const (
	APIAccessApplied    = "applied"
	APIAccessNotApplied = "not applied"
)

// PreviewAppID is the hidden app that runs the preview; its id follows from the preview's, so a retry finds it.
func (p *Preview) PreviewAppID() string { return apphost.PreviewAppID(p.ID) }

// FailureStart is what a preview says when its app could not be made for a reason that is not the plan's.
const FailureStart = "the preview could not be started; push again to try once more"

// FailureNoRoom is what a preview says when the plan's budget has no room for its container. It names
// no number: the budget's figures belong to the account page.
const FailureNoRoom = "no room in your plan for another running preview; remove a preview or upgrade"

// URL is where the preview is served.
func (p *Preview) URL() string { return "https://" + p.Hostname }

// Store keeps previews. Every method is scoped by project; a hostname is unique across the install.
type Store interface {
	// Open answers the app's preview for the pull request, marking it BUILDING at its commit; it creates
	// preview as given when none exists, refusing with ErrLimitReached past maxPerProject live previews in
	// the project and ErrInstallFull past maxInstall across the install, and with ErrRemoving while the held
	// one is being removed.
	Open(ctx context.Context, preview *Preview, maxPerProject, maxInstall int) (*Preview, error)
	// Get answers nil, no error, when the app holds no such preview.
	Get(ctx context.Context, projectID, appID, id string) (*Preview, error)
	// FindByNumber answers nil, no error, when the app holds no preview of that pull request.
	FindByNumber(ctx context.Context, projectID, appID string, number int) (*Preview, error)
	// MarkReady records the commit now served and that the preview runs, unless it is being removed.
	MarkReady(ctx context.Context, projectID, id, deployedSHA string) error
	// Fail records why the preview could not run, unless it is already being removed.
	Fail(ctx context.Context, projectID, id, reason string) error
	// FailBuilding is Fail for a preview that must still be building sha: ErrNotBuilding when another replica settled it
	// or a newer commit took it over, ErrNotFound when it is gone or being removed.
	FailBuilding(ctx context.Context, projectID, id, sha, reason string) error
	List(ctx context.Context, projectID, appID string) ([]*Preview, error)
	// Count answers the project's previews, REMOVING ones included: they still hold a container.
	Count(ctx context.Context, projectID string) (int, error)
	MarkRemoving(ctx context.Context, projectID, id string) error
	// ClaimRemoval marks the preview REMOVING for one person's removal, in the same locked step that checks it is not
	// already being removed inside grace (ErrRemoving), and answers what it replaced. ErrNotFound when it is gone.
	ClaimRemoval(ctx context.Context, projectID, id string, grace time.Duration) (*RemovalClaim, error)
	// ReleaseRemoval puts the status back after a failed teardown, but only while the row is still the claim's own:
	// a row another remover has since taken, or deleted, is left alone.
	ReleaseRemoval(ctx context.Context, projectID, id string, claim *RemovalClaim) error
	// ExpireRemoval ages a still-claimed REMOVING row past the grace, so the next removal or the sweep takes it over
	// at once. Conditional on the claim's mark, like ReleaseRemoval.
	ExpireRemoval(ctx context.Context, projectID, id string, claim *RemovalClaim, grace time.Duration) error
	// Projects answers the projects that hold a preview.
	Projects(ctx context.Context) ([]string, error)
	// ListProject answers every preview of every app of the project.
	ListProject(ctx context.Context, projectID string) ([]*Preview, error)
	// Due answers previews to sweep, oldest first: those not pushed to for idleFor and removals stuck for stuckFor.
	Due(ctx context.Context, idleFor, stuckFor time.Duration, limit int) ([]*Preview, error)
	// Claim takes a due preview for one remover, answering ErrNotFound when it is no longer due (a push, or another
	// remover, got there first). A claimed preview is REMOVING and not due again until RemovalGrace has passed.
	Claim(ctx context.Context, projectID, id string, idleFor, stuckFor time.Duration) error
	Delete(ctx context.Context, projectID, id string) error
}

// RemovalClaim is what a user's removal replaced on the row, so a failed teardown can put it back.
type RemovalClaim struct {
	PreviousStatus    string
	PreviousUpdatedAt time.Time
	// ClaimedAt is the row's updated_at as the claim wrote it.
	ClaimedAt time.Time
}

// Apps finds a project's apps and makes the hidden app a preview runs in.
type Apps interface {
	// Get answers nil, or apphost.ErrAppNotFound, for an app the project does not hold.
	Get(projectID, id string) (*apphost.App, error)
	apphost.PreviewCreator
}

// Teardown stops and deletes a project's app, workload and route included (service.AppDeployService).
type Teardown interface {
	DeleteApp(ctx context.Context, projectID, appID string, confirmDeleteDisk bool) error
	// PreviewRemoverWired says whether deleting an app removes its previews first. Without it a preview would
	// outlive its parent, so no preview is opened.
	PreviewRemoverWired() bool
}

// Standing says whether a project may run previews now: not while it is suspended, in its deletion grace or being
// removed. Fail closed: an error refuses.
type Standing interface {
	Serving(ctx context.Context, projectID string) (bool, error)
}

// Limits answers how many live previews a project's plan allows; zero offers none.
type Limits interface {
	MaxAppPreviews(ctx context.Context, projectID string) (int, error)
}

// Origins is the project's CORS list, where an owner key marks the origins a preview added (storage.ProjectCorsEditor).
type Origins interface {
	AddCorsOrigin(ctx context.Context, projectID, origin, owner string) (bool, []string, error)
	ReleaseAppCorsOrigins(ctx context.Context, projectID, owner string) ([]string, error)
	// ListOwners answers every owner key on any project's CORS list that starts with prefix, for the sweep's backstop.
	ListOwners(ctx context.Context, prefix string) ([]OriginOwner, error)
	// GetCorsOrigins is the project's whole list, read once to tell which previews' origins are on it.
	GetCorsOrigins(ctx context.Context, projectID string) ([]string, error)
}

// OriginOwner is one owner key holding origins on a project's CORS list.
type OriginOwner = storage.CorsOwner

// Options are the install's settings.
type Options struct {
	// Route is where apps are served; a preview's address is its app's, so it follows from the app's name.
	Route apphost.Route
	// MaxInstall is how many live previews the whole install holds; zero refuses every preview.
	MaxInstall int
	// Gate refuses a limited (unverified) account: a preview runs code from a pull request. Nil allows all.
	Gate *trust.Gate
	// Origins is where a preview with API access has its address listed; without it no preview may take API access.
	Origins Origins
	// Standing refuses a preview of a project that is suspended or going away. Nil allows all.
	Standing Standing
	// Lifetime is how long a preview may go without a push; zero is DefaultLifetime.
	Lifetime time.Duration
	Now      func() time.Time
}

// Service opens and removes previews within the plan's caps.
type Service struct {
	store    Store
	apps     Apps
	teardown Teardown
	limits   Limits
	options  Options
}

func NewService(store Store, apps Apps, teardown Teardown, limits Limits, options Options) *Service {
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Lifetime <= 0 {
		options.Lifetime = DefaultLifetime
	}
	return &Service{store: store, apps: apps, teardown: teardown, limits: limits, options: options}
}

// Request opens an app's preview for a pull request.
type Request struct {
	ProjectID string
	AppID     string
	Number    int
	CommitSHA string
	Actor     string
	FromFork  bool
}

func (r Request) validate() error {
	if r.FromFork {
		return ErrForkPreview
	}
	if r.Number <= 0 {
		return &InputError{Reason: "an app preview needs the pull request's number"}
	}
	if !commitName.MatchString(r.CommitSHA) {
		return &InputError{Reason: "that is not a commit"}
	}
	return nil
}

// Open answers the app's preview for the pull request, creating it within the caps and the hidden app
// that runs it. A plan with no room for that app gives a FAILED preview that says so, not an error.
func (s *Service) Open(ctx context.Context, request Request) (*Preview, error) {
	if err := request.validate(); err != nil {
		return nil, err
	}
	if err := s.options.Gate.CheckProject(ctx, request.ProjectID); err != nil {
		return nil, err
	}
	if err := s.requireServing(ctx, request.ProjectID); err != nil {
		return nil, err
	}
	app, err := s.apps.Get(request.ProjectID, request.AppID)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, apphost.ErrAppNotFound
	}
	if domain.IsDeletionStatus(app.Status) {
		return nil, ErrAppDeleting
	}
	if !s.teardown.PreviewRemoverWired() {
		return nil, errors.New("previews are not wired to be removed with their app")
	}
	allowed, err := s.limits.MaxAppPreviews(ctx, request.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("read the plan's preview cap: %w", err)
	}
	if allowed <= 0 {
		return nil, ErrLimitReached
	}
	label, err := newLabel()
	if err != nil {
		return nil, err
	}
	hostname, err := s.options.Route.Hostname(previewName(label), app.ProjectID)
	if err != nil {
		return nil, err
	}
	now := s.options.Now().UTC()
	candidate := &Preview{ID: uuid.NewString(), AppID: app.ID, ProjectID: app.ProjectID, Number: request.Number, Hostname: hostname,
		Status: StatusBuilding, CommitSHA: request.CommitSHA, CreatedBy: request.Actor, CreatedAt: now, UpdatedAt: now}
	if _, err := apphost.NewPreviewApp(app, candidate.ID, label); err != nil {
		return nil, &InputError{Reason: err.Error()}
	}
	preview, err := s.store.Open(ctx, candidate, allowed, s.options.MaxInstall)
	if err != nil {
		return nil, err
	}
	if err := s.stillServing(ctx, preview); err != nil {
		return nil, err
	}
	return s.ensureSibling(ctx, app, preview)
}

// stillServing asks about the project again now the preview's row exists: a stop that began before this open removes
// every row it lists, so the row must be there before the last look. One that lists the row sweeps it; one that began
// earlier shows here, and this open takes its own row back.
func (s *Service) stillServing(ctx context.Context, preview *Preview) error {
	err := s.requireServing(ctx, preview.ProjectID)
	if !errors.Is(err, ErrProjectNotServing) {
		return err // served, or unread: an unread look judges nothing, and the sweep removes what a stopped project holds
	}
	if removeErr := s.Remove(ctx, preview.ProjectID, preview.AppID, preview.ID); removeErr != nil && !errors.Is(removeErr, ErrNotFound) {
		return errors.Join(err, fmt.Errorf("take back the preview: %w", removeErr))
	}
	return err
}

func (s *Service) requireServing(ctx context.Context, projectID string) error {
	if s.options.Standing == nil {
		return nil
	}
	serving, err := s.options.Standing.Serving(ctx, projectID)
	if err != nil {
		return fmt.Errorf("read the project's standing: %w", err)
	}
	if !serving {
		return ErrProjectNotServing
	}
	return nil
}

func previewName(label string) string { return "pv-" + label }

// newLabel is 128 random bits as 26 base32 characters.
func newLabel() (string, error) {
	random := make([]byte, randomBytes)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("make a preview address: %w", err)
	}
	return encoding.EncodeToString(random), nil
}

// labelOf is the random part of a preview's address, which is the first label of its hostname.
func (p *Preview) labelOf() string {
	first, _, _ := strings.Cut(p.Hostname, ".")
	label := strings.TrimPrefix(first, "pv-")
	if len(label) < labelLength {
		return "" // NewPreviewApp refuses it, rather than this panicking on a malformed row
	}
	return label[:labelLength]
}

const labelLength = 26

// ensureSibling makes the preview's hidden app unless an earlier open already did. The row is read again once
// the app exists: a removal that came in between must not leave an app no row owns.
func (s *Service) ensureSibling(ctx context.Context, parent *apphost.App, preview *Preview) (*Preview, error) {
	held, err := s.apps.Get(preview.ProjectID, preview.PreviewAppID())
	if err != nil {
		return nil, err
	}
	if held != nil {
		return s.stillWanted(ctx, preview)
	}
	sibling, err := apphost.NewPreviewApp(parent, preview.ID, preview.labelOf())
	if err != nil {
		return nil, &InputError{Reason: err.Error()}
	}
	var refusal *planbudget.Refusal
	switch err = s.apps.CreatePreview(sibling); {
	case err == nil, errors.Is(err, apphost.ErrAppNameTaken):
		// A taken id is the other open of this pull request having made it.
	case errors.As(err, &refusal):
		return s.failed(ctx, preview, FailureNoRoom)
	case errors.Is(err, apphost.ErrPreviewParentGone):
		// The parent began its delete after Open read it; the delete's sweep takes this preview row with it.
		return nil, ErrRemoving
	default:
		if _, failErr := s.failed(ctx, preview, FailureStart); failErr != nil {
			return nil, failErr
		}
		return nil, fmt.Errorf("make the preview's app: %w", err)
	}
	return s.stillWanted(ctx, preview)
}

// failed records why the preview cannot run and answers it as FAILED.
func (s *Service) failed(ctx context.Context, preview *Preview, reason string) (*Preview, error) {
	if err := s.store.Fail(ctx, preview.ProjectID, preview.ID, reason); err != nil {
		return nil, err
	}
	preview.Status, preview.FailureReason = StatusFailed, reason
	return preview, nil
}

// stillWanted answers the preview while its row is held and not being removed; otherwise it takes the app it
// just made away again.
func (s *Service) stillWanted(ctx context.Context, preview *Preview) (*Preview, error) {
	row, err := s.store.Get(ctx, preview.ProjectID, preview.AppID, preview.ID)
	if err != nil {
		return nil, err
	}
	if row != nil && row.Status != StatusRemoving {
		return preview, nil
	}
	if err := s.teardown.DeleteApp(ctx, preview.ProjectID, preview.PreviewAppID(), true); err != nil && !errors.Is(err, apphost.ErrAppNotFound) {
		return nil, fmt.Errorf("take back the preview's app: %w", err)
	}
	return nil, ErrRemoving
}

// List answers the previews of an app the project holds, newest first as the store orders them.
func (s *Service) List(ctx context.Context, projectID, appID string) ([]*Preview, error) {
	app, err := s.apps.Get(projectID, appID)
	if errors.Is(err, apphost.ErrAppNotFound) || (err == nil && app == nil) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	previews, err := s.store.List(ctx, projectID, appID)
	if err != nil {
		return nil, err
	}
	for _, preview := range previews {
		s.setExpiry(preview)
	}
	s.setAPIAccess(ctx, projectID, previews)
	return previews, nil
}

// setAPIAccess marks each preview by whether its origin is on the project's CORS list, from one read of that list. A
// list that cannot be read leaves the field empty: a guess would tell an Admin something untrue.
func (s *Service) setAPIAccess(ctx context.Context, projectID string, previews []*Preview) {
	if s.options.Origins == nil || len(previews) == 0 {
		return
	}
	listed, err := s.options.Origins.GetCorsOrigins(ctx, projectID)
	if err != nil {
		log.Printf("app previews: read the CORS list of project %s: %v", projectID, err)
		return
	}
	for _, preview := range previews {
		preview.APIAccess = APIAccessNotApplied
		if slices.Contains(listed, preview.URL()) {
			preview.APIAccess = APIAccessApplied
		}
	}
}

// setExpiry says when the sweep would remove a live preview. One that is being removed has no such time: its
// removal is already under way, and the push that would have kept it can no longer do so.
func (s *Service) setExpiry(preview *Preview) {
	if preview.Status == StatusRemoving {
		preview.ExpiresAt = nil
		return
	}
	expires := preview.UpdatedAt.Add(s.options.Lifetime)
	preview.ExpiresAt = &expires
}

// corsOwner keys the origin a preview adds to the project's CORS list, so the origin is released with the preview.
func corsOwner(preview *Preview) string { return CorsOwnerPrefix + preview.ID }

// CorsOwnerPrefix starts every owner key a preview adds an origin under; no caller may claim one for itself.
const CorsOwnerPrefix = "app-preview-"

// ErrNoCorsList is an install that cannot list a preview's address, so it never grants API access.
var ErrNoCorsList = errors.New("API access for previews is not available: the project's CORS list is not wired")

// AllowAPIAccess lists the preview's exact origin (never a wildcard) on the project's CORS list when allow, and takes
// it off when not. A preview being removed never takes one, and one that starts to go while the origin is added
// gives it back, so the origin cannot outlive the preview.
func (s *Service) AllowAPIAccess(ctx context.Context, projectID, appID, id string, allow bool) error {
	preview, err := s.store.Get(ctx, projectID, appID, id)
	if err != nil {
		return err
	}
	if preview == nil {
		return ErrNotFound
	}
	if !allow {
		return s.releaseOrigin(ctx, preview)
	}
	if s.options.Origins == nil {
		return ErrNoCorsList
	}
	if preview.Status == StatusRemoving {
		return ErrRemoving
	}
	if _, _, err := s.options.Origins.AddCorsOrigin(ctx, projectID, preview.URL(), corsOwner(preview)); err != nil {
		return fmt.Errorf("list the preview's origin on the project's CORS list: %w", err)
	}
	again, err := s.store.Get(ctx, projectID, appID, id)
	if err == nil && again != nil && again.Status != StatusRemoving {
		return nil
	}
	if releaseErr := s.releaseOrigin(ctx, preview); releaseErr != nil {
		return errors.Join(err, releaseErr)
	}
	if err != nil {
		return err
	}
	if again == nil {
		return ErrNotFound
	}
	return ErrRemoving
}

// WithdrawAPIAccess takes every preview of the app off the project's CORS list now, as an Admin turning API access off
// expects; the previews stay served. Every one is tried, and a failure is told.
func (s *Service) WithdrawAPIAccess(ctx context.Context, projectID, appID string) error {
	previews, err := s.store.List(ctx, projectID, appID)
	if err != nil {
		return err
	}
	var failures []error
	for _, preview := range previews {
		failures = append(failures, s.releaseOrigin(ctx, preview))
	}
	return errors.Join(failures...)
}

// releaseOrigin takes the preview's origin off the CORS list; one never listed is nothing to release.
func (s *Service) releaseOrigin(ctx context.Context, preview *Preview) error {
	if s.options.Origins == nil {
		return nil
	}
	if _, err := s.options.Origins.ReleaseAppCorsOrigins(ctx, preview.ProjectID, corsOwner(preview)); err != nil {
		return fmt.Errorf("release the preview's CORS origin: %w", err)
	}
	return nil
}

// Usage is how many previews the project holds, those being removed included, and how many its plan allows.
func (s *Service) Usage(ctx context.Context, projectID string) (used, allowed int, err error) {
	if used, err = s.store.Count(ctx, projectID); err != nil {
		return 0, 0, err
	}
	allowed, err = s.limits.MaxAppPreviews(ctx, projectID)
	return used, allowed, err
}

// RemoveOnRequest is a person's removal of one preview. The store claims the row under its lock and refuses with
// ErrRemoving while another removal of it is inside RemovalGrace, so of two clicks one tears down and one is told.
// A teardown that fails gives the row its old status back, so the retry the message invites works at once; Remove
// itself keeps a failed teardown REMOVING, for the sweep and an app's own removal to finish.
func (s *Service) RemoveOnRequest(ctx context.Context, projectID, appID, id string) error {
	preview, err := s.store.Get(ctx, projectID, appID, id)
	if err != nil {
		return err
	}
	if preview == nil {
		return ErrNotFound
	}
	claim, err := s.store.ClaimRemoval(ctx, projectID, id, RemovalGrace)
	if err != nil {
		return err
	}
	if err := s.finishRemoval(ctx, preview); err != nil {
		s.settleFailedRemoval(ctx, projectID, id, claim, err)
		return err
	}
	return nil
}

// settleFailedRemoval leaves the row so the next attempt can proceed. A busy app means nothing was started, so the row
// gets its old status back. Any other failure may have started the teardown (the app marked deleting, or gone with
// its row left), so the row stays REMOVING but is aged past the grace: a retry claims it at once and the sweep takes
// it over, instead of the row waiting out its idle lifetime as a READY preview with nothing behind it.
func (s *Service) settleFailedRemoval(ctx context.Context, projectID, id string, claim *RemovalClaim, cause error) {
	if errors.Is(cause, apphost.ErrAppBusy) {
		if err := s.store.ReleaseRemoval(context.WithoutCancel(ctx), projectID, id, claim); err != nil {
			log.Printf("app previews: give back the removal claim on %s: %v", id, err)
		}
		return
	}
	// Not the request's context: a client that went away is why the teardown may have failed, and the claim must still age.
	if err := s.store.ExpireRemoval(context.WithoutCancel(ctx), projectID, id, claim, RemovalGrace); err != nil {
		log.Printf("app previews: leave the removal of %s due: %v", id, err)
	}
}

// Remove takes a preview away: its hidden app, workload and route first, then its row. A teardown that
// fails leaves the row REMOVING, never dropped while a container may still run; a later removal finishes it.
func (s *Service) Remove(ctx context.Context, projectID, appID, id string) error {
	preview, err := s.store.Get(ctx, projectID, appID, id)
	if err != nil {
		return err
	}
	if preview == nil {
		return ErrNotFound
	}
	if err := s.store.MarkRemoving(ctx, projectID, id); err != nil {
		return err
	}
	return s.finishRemoval(ctx, preview)
}

// finishRemoval deletes the preview's app, then its row and builds. Each step is safe to repeat: an app that is
// gone and a row another remover deleted are what this wanted. The app is deleted only if it is this preview's.
func (s *Service) finishRemoval(ctx context.Context, preview *Preview) error {
	sibling, err := s.apps.Get(preview.ProjectID, preview.PreviewAppID())
	if err != nil {
		return err
	}
	if sibling != nil {
		if sibling.PreviewOf != preview.AppID {
			// No container of this preview exists, and the app that holds its name is not ours to delete: the row goes alone.
			log.Printf("app previews: the app %s is not a preview of %s; left alone, preview %s dropped", sibling.ID, preview.AppID, preview.ID)
		} else if err := s.teardown.DeleteApp(ctx, preview.ProjectID, sibling.ID, true); err != nil && !errors.Is(err, apphost.ErrAppNotFound) {
			return fmt.Errorf("remove the preview's app: %w", err)
		}
	}
	if err := s.releaseOrigin(ctx, preview); err != nil {
		return err
	}
	if err := s.store.Delete(ctx, preview.ProjectID, preview.ID); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

// SweepReport is what one pass over previews did.
type SweepReport struct {
	Removed int
	Failed  int
}

// Sweep removes previews idle past the lifetime and finishes removals that were left half done. A preview
// that was pushed to, or taken by another remover, since it was listed is left alone.
func (s *Service) Sweep(ctx context.Context) SweepReport {
	var report SweepReport
	due, err := s.store.Due(ctx, s.options.Lifetime, RemovalGrace, sweepBatch)
	if err != nil {
		log.Printf("app previews: list previews due removal: %v", err)
		report.Failed++
		return report
	}
	report.merge(s.sweepStoppedProjects(ctx))
	report.merge(s.sweepOrphanOrigins(ctx))
	for _, preview := range due {
		if ctx.Err() != nil {
			break // leadership went with the context; the next leader takes the rest
		}
		err := s.store.Claim(ctx, preview.ProjectID, preview.ID, s.options.Lifetime, RemovalGrace)
		if err == nil {
			err = s.finishRemoval(ctx, preview)
		}
		switch {
		case err == nil:
			report.Removed++
		case errors.Is(err, ErrNotFound):
			// A push, or another remover, got to the preview first.
		default:
			log.Printf("app previews: remove preview %s: %v", preview.ID, err)
			report.Failed++
		}
	}
	return report
}

// sweepOrphanOrigins is the backstop for the origin that outlived its preview: a release that failed after the row went,
// or a grant that raced the removal. An owner whose preview has a row, even a REMOVING one, is left to that row's removal.
func (s *Service) sweepOrphanOrigins(ctx context.Context) SweepReport {
	var report SweepReport
	if s.options.Origins == nil {
		return report
	}
	owners, err := s.options.Origins.ListOwners(ctx, CorsOwnerPrefix)
	if err != nil {
		log.Printf("app previews: list the CORS owners of previews: %v", err)
		report.Failed++
		return report
	}
	rows := map[string]map[string]bool{}
	for _, owner := range owners {
		if ctx.Err() != nil || !strings.HasPrefix(owner.Owner, CorsOwnerPrefix) {
			continue
		}
		known, err := s.ownersWithRows(ctx, owner.ProjectID, rows)
		if err != nil {
			log.Printf("app previews: list the previews of project %s: %v", owner.ProjectID, err)
			report.Failed++
			continue
		}
		if known[owner.Owner] {
			continue
		}
		if _, err := s.options.Origins.ReleaseAppCorsOrigins(ctx, owner.ProjectID, owner.Owner); err != nil {
			log.Printf("app previews: release the origin of the missing preview %s: %v", owner.Owner, err)
			report.Failed++
			continue
		}
		report.Removed++
	}
	return report
}

// ownersWithRows are the owner keys of the project's preview rows, read once per pass into cache.
func (s *Service) ownersWithRows(ctx context.Context, projectID string, cache map[string]map[string]bool) (map[string]bool, error) {
	if known, ok := cache[projectID]; ok {
		return known, nil
	}
	previews, err := s.store.ListProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, preview := range previews {
		known[CorsOwnerPrefix+preview.ID] = true
	}
	cache[projectID] = known
	return known, nil
}

func (r *SweepReport) merge(other SweepReport) {
	r.Removed += other.Removed
	r.Failed += other.Failed
}

// sweepStoppedProjects removes the previews of projects that are suspended or going away: a backstop for a stop that
// failed, or one that listed its rows before a late open made its own. A project whose standing cannot be read is left.
func (s *Service) sweepStoppedProjects(ctx context.Context) SweepReport {
	var report SweepReport
	if s.options.Standing == nil {
		return report
	}
	projects, err := s.store.Projects(ctx)
	if err != nil {
		log.Printf("app previews: list the projects holding previews: %v", err)
		report.Failed++
		return report
	}
	for _, projectID := range projects {
		if ctx.Err() != nil {
			break // leadership went with the context
		}
		serving, err := s.options.Standing.Serving(ctx, projectID)
		if err != nil || serving {
			continue
		}
		removed, err := s.removeAllInProject(ctx, projectID)
		report.Removed += removed
		if err != nil {
			log.Printf("app previews: remove the previews of stopped project %s: %v", projectID, err)
			report.Failed++
		}
	}
	return report
}

// RemoveAllInProject removes every preview of the project, for its deletion or suspension: a preview is a
// running container, so none may outlive the project's serving. Every preview is tried; the failures are joined.
func (s *Service) RemoveAllInProject(ctx context.Context, projectID string) error {
	_, err := s.removeAllInProject(ctx, projectID)
	return err
}

// removeAllInProject is RemoveAllInProject that also says how many previews it took away.
func (s *Service) removeAllInProject(ctx context.Context, projectID string) (int, error) {
	previews, err := s.store.ListProject(ctx, projectID)
	if err != nil {
		return 0, err
	}
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		failures []error
	)
	for _, preview := range previews {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Remove(ctx, projectID, preview.AppID, preview.ID); err != nil && !errors.Is(err, ErrNotFound) {
				mu.Lock()
				failures = append(failures, fmt.Errorf("remove the preview of pull request #%d: %w", preview.Number, err))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return len(previews) - len(failures), errors.Join(failures...)
}

// RemoveAllOf removes every preview of an app, for the app's own delete: its previews go first, because a
// preview's app refers to it. It stops at the first one that cannot be removed, so the delete is refused rather
// than leaving a container nothing owns.
func (s *Service) RemoveAllOf(ctx context.Context, projectID, appID string) error {
	previews, err := s.store.List(ctx, projectID, appID)
	if err != nil {
		return err
	}
	for _, preview := range previews {
		if err := s.Remove(ctx, projectID, appID, preview.ID); err != nil && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("remove the preview of pull request #%d: %w", preview.Number, err)
		}
	}
	return nil
}

// RemoveByNumber removes the preview of a closed pull request; a pull request with none is nothing to remove.
func (s *Service) RemoveByNumber(ctx context.Context, projectID, appID string, number int) error {
	preview, err := s.store.FindByNumber(ctx, projectID, appID, number)
	if err != nil || preview == nil {
		return err
	}
	return s.Remove(ctx, projectID, appID, preview.ID)
}

// Ready records that the preview now serves deployedSHA and answers it, for its link.
func (s *Service) Ready(ctx context.Context, projectID, appID, id, deployedSHA string) (*Preview, error) {
	if err := s.store.MarkReady(ctx, projectID, id, deployedSHA); err != nil {
		return nil, err
	}
	preview, err := s.store.Get(ctx, projectID, appID, id)
	if err != nil {
		return nil, err
	}
	if preview == nil {
		return nil, ErrNotFound
	}
	return preview, nil
}

// Fail records why a preview could not be built or run.
func (s *Service) Fail(ctx context.Context, projectID, id, reason string) error {
	return s.store.Fail(ctx, projectID, id, reason)
}

// FailBuilding records a failed deploy of the commit the preview is still building; ErrNotBuilding when it no longer is.
func (s *Service) FailBuilding(ctx context.Context, projectID, id, sha, reason string) error {
	return s.store.FailBuilding(ctx, projectID, id, sha, reason)
}
