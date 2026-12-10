package sitebuilds

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/trust"
)

// ErrAppPreviewsOff is an install where previews of apps are not switched on (flag apppreviews).
var ErrAppPreviewsOff = errors.New("previews of apps are not available on this install")

var errAppForkPreviews = &InputError{Reason: "pull requests from forks never get an app preview"}

// appPreviewAllowed is whether settings preview this kind of trigger for an app. Unlike a site, an
// app preview is a running process, so a fork pull request is refused whatever the opt-ins say.
func appPreviewAllowed(settings PreviewSettings, source string, fromFork bool) bool {
	if fromFork {
		return false
	}
	return settings.normalised().Mode == PreviewModePullRequests && source == sites.PreviewSourcePullRequest
}

func (s *Service) appPreviewsOn(ctx context.Context) bool {
	return s.appsOn(ctx) && features.Enabled(ctx, s.apps.Flags, features.AppPreviews)
}

// previewApp answers the app's connection once previews of apps are on and the app exists.
func (s *Service) previewApp(ctx context.Context, projectID, appID string) (*AppConnection, error) {
	if err := s.mustApp(ctx, projectID, appID); err != nil {
		return nil, err
	}
	if !s.appPreviewsOn(ctx) {
		return nil, ErrAppPreviewsOff
	}
	connection, err := s.store.GetAppConnection(ctx, projectID, appID)
	if err != nil {
		return nil, err
	}
	if connection == nil {
		return nil, ErrNotConnected
	}
	return connection, nil
}

// AppPreviewSettings answers the app's preview mode and opt-ins.
func (s *Service) AppPreviewSettings(ctx context.Context, projectID, appID string) (PreviewSettings, error) {
	connection, err := s.previewApp(ctx, projectID, appID)
	if err != nil {
		return PreviewSettings{}, err
	}
	return connection.Previews.normalised(), nil
}

// AppPreviewOverview is an app's preview settings with its previews and the project's use of its plan.
type AppPreviewOverview struct {
	PreviewSettings
	Previews []*apppreviews.Preview `json:"previews"`
	Used     int                    `json:"used"`
	Max      int                    `json:"max"`
}

// previewsOnFor answers once previews of apps are on and the app exists, connected or not: a preview outlives
// a disconnect until it is removed, so it must stay listable and removable.
func (s *Service) previewsOnFor(ctx context.Context, projectID, appID string) error {
	if err := s.mustApp(ctx, projectID, appID); err != nil {
		return err
	}
	if !s.appPreviewsOn(ctx) {
		return ErrAppPreviewsOff
	}
	return nil
}

// AppPreviewOverview is the settings, the previews and the plan's use, for the app's previews card.
func (s *Service) AppPreviewOverview(ctx context.Context, projectID, appID string) (*AppPreviewOverview, error) {
	if err := s.previewsOnFor(ctx, projectID, appID); err != nil {
		return nil, err
	}
	overview := &AppPreviewOverview{PreviewSettings: PreviewSettings{Mode: PreviewModeOff}, Previews: []*apppreviews.Preview{}}
	connection, err := s.store.GetAppConnection(ctx, projectID, appID)
	if err != nil {
		return nil, err
	}
	if connection != nil {
		overview.PreviewSettings = connection.Previews.normalised()
	}
	if !s.appPreviewsWired() {
		return overview, nil
	}
	if overview.Previews, err = s.apps.Previews.List(ctx, projectID, appID); err != nil {
		return nil, err
	}
	if overview.Previews == nil {
		overview.Previews = []*apppreviews.Preview{}
	}
	overview.Used, overview.Max, err = s.apps.Previews.Usage(ctx, projectID)
	return overview, err
}

// RemoveAppPreview takes one preview of the app down now; a later push to its pull request makes it again.
func (s *Service) RemoveAppPreview(ctx context.Context, projectID, appID, previewID string) error {
	if err := s.previewsOnFor(ctx, projectID, appID); err != nil {
		return err
	}
	if !s.appPreviewsWired() {
		return ErrAppPreviewsOff
	}
	return s.apps.Previews.RemoveOnRequest(ctx, projectID, appID, previewID)
}

// SetAppPreviewMode chooses which pull requests of the app's repository get a preview. Pull requests
// is the only mode an app offers besides off: a preview is a running container, never one per branch.
func (s *Service) SetAppPreviewMode(ctx context.Context, projectID, appID, mode string) (PreviewSettings, error) {
	if mode != PreviewModeOff && mode != PreviewModePullRequests {
		return PreviewSettings{}, &InputError{Reason: "previews of an app are off or pull-requests"}
	}
	if _, err := s.previewApp(ctx, projectID, appID); err != nil {
		return PreviewSettings{}, err
	}
	if err := s.store.SaveAppPreviewMode(ctx, projectID, appID, mode); err != nil {
		return PreviewSettings{}, err
	}
	return s.AppPreviewSettings(ctx, projectID, appID)
}

// SetAppPreviewAccess records the Admin's opt-ins; an app never takes the forks one.
func (s *Service) SetAppPreviewAccess(ctx context.Context, projectID, appID string, access PreviewAccess) (PreviewSettings, error) {
	if access.Forks {
		return PreviewSettings{}, errAppForkPreviews
	}
	if _, err := s.previewApp(ctx, projectID, appID); err != nil {
		return PreviewSettings{}, err
	}
	if err := s.store.SaveAppPreviewAccess(ctx, projectID, appID, access); err != nil {
		return PreviewSettings{}, err
	}
	// Saved first, so no later build claims what is withdrawn here. Granting waits for a preview's next deploy.
	if !access.APIAccess && s.appPreviewsWired() {
		if err := s.apps.Previews.WithdrawAPIAccess(ctx, projectID, appID); err != nil {
			return PreviewSettings{}, fmt.Errorf("the setting is saved, but API access could not be withdrawn from the previews: %w", err)
		}
	}
	return s.AppPreviewSettings(ctx, projectID, appID)
}

// AppPreviews keeps the previews of apps (apppreviews.Service).
type AppPreviews interface {
	Open(ctx context.Context, request apppreviews.Request) (*apppreviews.Preview, error)
	RemoveByNumber(ctx context.Context, projectID, appID string, number int) error
	// Ready and Fail record a preview build's outcome on its row.
	Ready(ctx context.Context, projectID, appID, id, deployedSHA, buildID string) (*apppreviews.Preview, error)
	Fail(ctx context.Context, projectID, id, reason string) error
	// FailBuilding fails the preview only while it still builds sha; apppreviews.ErrNotBuilding when another replica settled it.
	FailBuilding(ctx context.Context, projectID, id, sha, buildID, reason string) error
	// List, Usage and Remove are what the app's previews card shows and does: the previews, the project's use of
	// its plan, and one removal.
	List(ctx context.Context, projectID, appID string) ([]*apppreviews.Preview, error)
	Usage(ctx context.Context, projectID string) (used, allowed int, err error)
	RemoveOnRequest(ctx context.Context, projectID, appID, id string) error
	// AllowAPIAccess lists a preview's origin on the project's CORS list, or takes it off; WithdrawAPIAccess takes every
	// preview of the app off it. RemoveAllOnDisconnect removes every preview of the app, its hidden apps included.
	AllowAPIAccess(ctx context.Context, projectID, appID, id string, allow bool) error
	WithdrawAPIAccess(ctx context.Context, projectID, appID string) error
	RemoveAllOnDisconnect(ctx context.Context, projectID, appID string) error
}

// appPreviewsWired is whether this service can make and remove previews of apps at all.
func (s *Service) appPreviewsWired() bool {
	return s.apps != nil && s.apps.Previews != nil
}

// appPullRequestConnections are the repository's app connections a pull request event concerns: those with
// previews on, and for a close every one, so a preview outlives neither its pull request nor a switch to off.
func (s *Service) appPullRequestConnections(ctx context.Context, installationID, repositoryID int64, closed bool) ([]*AppConnection, error) {
	if !s.appPreviewsWired() || !s.appsOn(ctx) {
		return nil, nil
	}
	all, err := s.store.AppConnectionsForRepository(ctx, s.provider.Name(), installationID, repositoryID)
	if err != nil {
		return nil, err
	}
	var concerned []*AppConnection
	for _, connection := range all {
		if closed || connection.Previews.normalised().Mode != PreviewModeOff {
			concerned = append(concerned, connection)
		}
	}
	return concerned, nil
}

// actOnAppPullRequest previews an open pull request for each app connection that allows it, or removes
// the previews of one that reads closed.
func (s *Service) actOnAppPullRequest(ctx context.Context, event gitprovider.Event, state gitprovider.PullRequestState, connections []*AppConnection) (int, error) {
	pr := event.PullRequest
	var failures []error
	if pr.Action == gitprovider.PullRequestClosed {
		if state.Open {
			return 0, nil
		}
		for _, connection := range connections {
			failures = append(failures, s.apps.Previews.RemoveByNumber(ctx, connection.ProjectID, connection.AppID, pr.Number))
		}
		return 0, errors.Join(failures...)
	}
	if !s.appPreviewsOn(ctx) || !state.Open || state.HeadSHA != pr.Commit.SHA {
		return 0, nil
	}
	queued := 0
	for _, connection := range connections {
		if !appPreviewAllowed(connection.Previews, sites.PreviewSourcePullRequest, state.FromFork) {
			continue
		}
		created, err := s.queueAppPreview(ctx, connection, pr, event.DeliveryID, state.FromFork)
		if err != nil {
			failures = append(failures, err)
		} else if created {
			queued++
		}
	}
	return queued, errors.Join(failures...)
}

// queueAppPreview opens the pull request's preview within the caps and queues its build. A refusal, or a
// preview that found no room, is recorded as a failed build and on the commit, so it is never silent.
func (s *Service) queueAppPreview(ctx context.Context, connection *AppConnection, pr *gitprovider.PullRequest, delivery string, fromFork bool) (bool, error) {
	if proceed, err := s.previewWanted(ctx, connection, delivery); !proceed {
		return false, err
	}
	preview, openErr := s.apps.Previews.Open(ctx, apppreviews.Request{ProjectID: connection.ProjectID, AppID: connection.AppID,
		Number: pr.Number, CommitSHA: pr.Commit.SHA, Actor: connection.ConnectedBy})
	if appGone(openErr) {
		return false, nil // the app is gone or being deleted: nothing to preview, and nothing to retry
	}
	if openErr != nil && !refusedAppPreview(openErr) {
		return false, openErr
	}
	settings := connection.Previews.normalised()
	snapshot := &PreviewBuild{Source: sites.PreviewSourcePullRequest, Ref: strconv.Itoa(pr.Number), Secrets: settings.Secrets,
		APIAccess: settings.APIAccess, PublicLinks: settings.PublicLinks, FromFork: fromFork}
	noRoom := preview != nil && preview.Status == apppreviews.StatusFailed
	build, created, err := s.enqueue(ctx, connection, pr.Commit, TriggerPreview, delivery, connection.ConnectedBy,
		previewBuildSetup(snapshot, preview, openErr, noRoom))
	if err != nil && preview != nil && !noRoom {
		s.failPreviewRow(ctx, connection.ProjectID, preview.ID, userMessage(err), "record the unqueued preview")
	}
	if err == nil && created && build.Status == StatusFailed {
		// A refusal the preview did not make itself (a suspended org) leaves its row BUILDING and holding a slot.
		if build.PreviewID != "" && !noRoom {
			s.failPreviewRow(ctx, build.ProjectID, build.PreviewID, build.FailureReason, "record the refused preview")
		}
		s.postAppStatus(ctx, build, gitprovider.StatusFailure, "", refusedStatus(build))
		return false, nil
	}
	return created, err
}

// previewWanted says whether a pull request event still wants a build: not when the connection is off or the delivery was queued.
func (s *Service) previewWanted(ctx context.Context, connection *AppConnection, delivery string) (bool, error) {
	if err := s.checkConnector(ctx, connection); errors.Is(err, ErrConnectionInactive) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if delivery == "" {
		return true, nil
	}
	queued, err := s.store.DeliveryQueued(ctx, connection.target(), delivery)
	return !queued && err == nil, err
}

// previewBuildSetup names the preview on the build, or the refusal that makes the build a failed one.
func previewBuildSetup(snapshot *PreviewBuild, preview *apppreviews.Preview, openErr error, noRoom bool) func(*Build) {
	return func(build *Build) {
		build.Preview = snapshot
		switch {
		case openErr != nil:
			build.Status, build.FailureKind, build.FailureReason = StatusFailed, FailPreviewLimit, refusalText(openErr)
		case noRoom:
			build.PreviewID = preview.ID
			build.Status, build.FailureKind, build.FailureReason = StatusFailed, FailPreviewLimit, preview.FailureReason
		default:
			build.PreviewID = preview.ID
		}
	}
}

// failPreviewRow records why a preview cannot build; failing to is logged, as the build's own outcome is already told.
func (s *Service) failPreviewRow(ctx context.Context, projectID, previewID, reason, doing string) {
	if err := s.apps.Previews.Fail(ctx, projectID, previewID, reason); err != nil {
		log.Printf("app builds: %s %s: %v", doing, previewID, err)
	}
}

// appGone is an open refused because the app is missing, being deleted, or went while the preview was made, or its
// project is suspended or going away: a late push opens nothing the project's stop would never see.
func appGone(err error) bool {
	return errors.Is(err, apppreviews.ErrNotFound) || errors.Is(err, apphost.ErrAppNotFound) || errors.Is(err, apppreviews.ErrAppDeleting) ||
		errors.Is(err, apppreviews.ErrProjectNotServing)
}

// refusedAppPreview is a refusal the pull request is told about instead of an error to retry.
func refusedAppPreview(err error) bool {
	return errors.Is(err, apppreviews.ErrLimitReached) || errors.Is(err, apppreviews.ErrInstallFull) ||
		errors.Is(err, apppreviews.ErrRemoving) || errors.Is(err, apppreviews.ErrNoContainer) || errors.Is(err, trust.ErrVerificationRequired)
}

// refusalText is a refusal in words that are safe on a commit, which anyone who reads a public repository sees.
func refusalText(err error) string {
	if errors.Is(err, trust.ErrVerificationRequired) {
		return "previews need a verified account; see Studio"
	}
	return err.Error()
}

// postAppStatus puts the preview's outcome on its commit; failing to is logged, never a build failure.
func (s *Service) postAppStatus(ctx context.Context, build *Build, state, link, description string) {
	if build.Preview == nil || !s.appsOn(ctx) {
		return
	}
	app, err := s.apps.Apps.Get(build.ProjectID, build.AppID)
	if err != nil || app == nil {
		log.Printf("app build %s: read the app for its status: %v", build.ID, err)
		return
	}
	if !build.Preview.privateRepo && !build.Preview.PublicLinks {
		link = ""
	}
	if runes := []rune(description); len(runes) > maxStatusDescription {
		description = string(runes[:maxStatusDescription-1]) + "…"
	}
	statusCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
	defer cancel()
	repository := gitprovider.Repository{ID: build.RepositoryID, FullName: build.Repository}
	status := gitprovider.CommitStatus{State: state, TargetURL: link, Description: description, Context: statusContext + ": " + app.Name}
	if err := s.provider.SetCommitStatus(statusCtx, build.InstallationID, repository, build.CommitSHA, status); err != nil {
		log.Printf("app build %s: post the preview status: %v", build.ID, err)
	}
}
