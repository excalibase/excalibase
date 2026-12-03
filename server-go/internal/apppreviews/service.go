// Package apppreviews keeps the previews of apps (EXC-660): one per open pull request of an app's
// repository, each at its own unguessable hostname, counted against the project's plan.
package apppreviews

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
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
)

var (
	ErrLimitReached = errors.New("the project already has as many live previews as its plan allows; close a pull request or remove a preview")
	ErrInstallFull  = errors.New("this install has no room for another preview right now; try again later or ask its operator")
	ErrRemoving     = errors.New("this preview is being removed; push again once it is gone")
	ErrNotFound     = errors.New("preview not found")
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
}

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
	List(ctx context.Context, projectID, appID string) ([]*Preview, error)
	// Count answers the project's previews, REMOVING ones included: they still hold a container.
	Count(ctx context.Context, projectID string) (int, error)
	MarkRemoving(ctx context.Context, projectID, id string) error
	Delete(ctx context.Context, projectID, id string) error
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

// Limits answers how many live previews a project's plan allows; zero offers none.
type Limits interface {
	MaxAppPreviews(ctx context.Context, projectID string) (int, error)
}

// Options are the install's settings.
type Options struct {
	// Route is where apps are served; a preview's address is its app's, so it follows from the app's name.
	Route apphost.Route
	// MaxInstall is how many live previews the whole install holds; zero refuses every preview.
	MaxInstall int
	// Gate refuses a limited (unverified) account: a preview runs code from a pull request. Nil allows all.
	Gate *trust.Gate
	Now  func() time.Time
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
	return s.ensureSibling(ctx, app, preview)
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
	sibling, err := s.apps.Get(projectID, preview.PreviewAppID())
	if err != nil {
		return err
	}
	if sibling != nil {
		if err := s.teardown.DeleteApp(ctx, projectID, sibling.ID, true); err != nil && !errors.Is(err, apphost.ErrAppNotFound) {
			return fmt.Errorf("remove the preview's app: %w", err)
		}
	}
	return s.store.Delete(ctx, projectID, id)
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
