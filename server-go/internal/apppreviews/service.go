// Package apppreviews keeps the previews of apps (EXC-660): one per open pull request of an app's
// repository, each at its own unguessable hostname, counted against the project's plan.
package apppreviews

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/excalibase/provisioning-poc/internal/apphost"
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
	randomBytes   = 16
	prefixMax     = 30
	maxCommitSize = 255
)

var (
	ErrLimitReached = errors.New("the project already has as many live previews as its plan allows; close a pull request or remove a preview")
	ErrInstallFull  = errors.New("this install has no room for another preview right now; try again later or ask its operator")
	ErrRemoving     = errors.New("this preview is being removed; push again once it is gone")
	ErrNotFound     = errors.New("preview not found")
	// ErrForkPreview: an app preview is a running process, so a fork's code never gets one.
	ErrForkPreview = errors.New("pull requests from forks never get an app preview")
)

// InputError is a request refused for what it names.
type InputError struct{ Reason string }

func (e *InputError) Error() string { return e.Reason }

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
}

// Limits answers how many live previews a project's plan allows; zero offers none.
type Limits interface {
	MaxAppPreviews(ctx context.Context, projectID string) (int, error)
}

// Options are the install's settings.
type Options struct {
	// Domain is the apps' base domain a preview hostname sits under.
	Domain string
	// MaxInstall is how many live previews the whole install holds.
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
	if len(r.CommitSHA) > maxCommitSize {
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
	allowed, err := s.limits.MaxAppPreviews(ctx, request.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("read the plan's preview cap: %w", err)
	}
	if allowed <= 0 {
		return nil, ErrLimitReached
	}
	hostname, err := s.hostname(app)
	if err != nil {
		return nil, err
	}
	now := s.options.Now().UTC()
	candidate := &Preview{ID: uuid.NewString(), AppID: app.ID, ProjectID: app.ProjectID, Number: request.Number, Hostname: hostname,
		Status: StatusBuilding, CommitSHA: request.CommitSHA, CreatedBy: request.Actor, CreatedAt: now, UpdatedAt: now}
	if _, err := apphost.NewPreviewApp(app, candidate.ID); err != nil {
		return nil, &InputError{Reason: err.Error()}
	}
	preview, err := s.store.Open(ctx, candidate, allowed, s.options.MaxInstall)
	if err != nil {
		return nil, err
	}
	return s.ensureSibling(ctx, app, preview)
}

// ensureSibling makes the preview's hidden app unless an earlier open already did.
func (s *Service) ensureSibling(ctx context.Context, parent *apphost.App, preview *Preview) (*Preview, error) {
	held, err := s.apps.Get(preview.ProjectID, preview.PreviewAppID())
	if err != nil {
		return nil, err
	}
	if held != nil {
		return preview, nil
	}
	sibling, err := apphost.NewPreviewApp(parent, preview.ID)
	if err != nil {
		return nil, &InputError{Reason: err.Error()}
	}
	err = s.apps.CreatePreview(sibling)
	var refusal *planbudget.Refusal
	switch {
	case err == nil:
		return preview, nil
	case errors.As(err, &refusal):
		if failErr := s.store.Fail(ctx, preview.ProjectID, preview.ID, FailureNoRoom); failErr != nil {
			return nil, failErr
		}
		preview.Status, preview.FailureReason = StatusFailed, FailureNoRoom
		return preview, nil
	default:
		return nil, fmt.Errorf("make the preview's app: %w", err)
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
	sibling, err := s.apps.Get(projectID, preview.PreviewAppID())
	if err != nil {
		return err
	}
	if sibling != nil {
		if err := s.teardown.DeleteApp(ctx, projectID, sibling.ID, true); err != nil {
			return fmt.Errorf("remove the preview's app: %w", err)
		}
	}
	return s.store.Delete(ctx, projectID, id)
}

// hostname is <app name, at most 30>--<128 random bits>; the random part alone makes it unique and unguessable.
func (s *Service) hostname(app *apphost.App) (string, error) {
	random := make([]byte, randomBytes)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("make a preview hostname: %w", err)
	}
	prefix := app.Name
	if len(prefix) > prefixMax {
		prefix = strings.TrimRight(prefix[:prefixMax], "-")
	}
	return prefix + "--" + encoding.EncodeToString(random) + "." + s.options.Domain, nil
}
