package sitebuilds

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
)

// EnableApps wires git builds of apps; the appgitbuilds flag still decides, per call, whether they are used. Call it before serving.
func (s *Service) EnableApps(support AppSupport) {
	s.apps = &support
}

// AppsWired answers whether EnableApps wired app support, whatever the flag says now.
func (s *Service) AppsWired() bool {
	return s != nil && s.apps != nil
}

// appsOn answers whether app builds are wired here and switched on now.
func (s *Service) appsOn(ctx context.Context) bool {
	return s != nil && s.apps != nil && features.Enabled(ctx, s.apps.Flags, features.AppGitBuilds)
}

func (s *Service) mustApp(ctx context.Context, projectID, appID string) error {
	if err := s.Available(); err != nil {
		return err
	}
	if !s.appsOn(ctx) {
		return ErrAppBuildsOff
	}
	app, err := s.apps.Apps.Get(projectID, appID)
	if err == nil && app == nil {
		return apphost.ErrAppNotFound
	}
	return err
}

func appTarget(projectID, appID string) Target {
	return Target{Kind: KindApp, ProjectID: projectID, ID: appID}
}

// StartAppSignIn is StartSignIn for a user connecting an app; the callback returns them to the app.
func (s *Service) StartAppSignIn(ctx context.Context, userID, projectID, appID string, install bool) (StartedSignIn, error) {
	if err := s.mustApp(ctx, projectID, appID); err != nil {
		return StartedSignIn{}, err
	}
	return s.startSignIn(ctx, SignIn{UserID: userID, ProjectID: projectID, AppID: appID}, install)
}

// AppRepositories is what the user's latest sign-in showed they may connect to the app.
func (s *Service) AppRepositories(ctx context.Context, userID, projectID, appID string) ([]gitprovider.Access, error) {
	if err := s.mustApp(ctx, projectID, appID); err != nil {
		return nil, err
	}
	return s.grantedTo(ctx, userID)
}

// AppConnectRequest connects a repository, named by id or by owner/name, to an app.
type AppConnectRequest struct {
	ProjectID    string
	AppID        string
	UserID       string
	RepositoryID int64
	Repository   string
	Settings     AppSettings
}

// AppConnectResult is the saved connection and the first build it queued.
type AppConnectResult struct {
	Connection *AppConnection `json:"connection"`
	Build      *Build         `json:"build,omitempty"`
	// BuildError says why no first build was queued; the connection is saved regardless.
	BuildError string `json:"buildError,omitempty"`
}

// ConnectApp checks the user's own sign-in shows them the repository and the App still reaches it,
// saves the connection, and queues a first build.
func (s *Service) ConnectApp(ctx context.Context, request AppConnectRequest) (*AppConnectResult, error) {
	if err := s.mustApp(ctx, request.ProjectID, request.AppID); err != nil {
		return nil, err
	}
	if err := s.mayConnect(ctx, request.UserID, request.ProjectID); err != nil {
		return nil, err
	}
	installation, repository, err := s.resolveRepository(ctx, request.UserID, request.RepositoryID, request.Repository)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(request.Settings.Branch) == "" {
		request.Settings.Branch = repository.DefaultBranch
	}
	settings, err := request.Settings.Normalise()
	if err != nil {
		return nil, err
	}
	connection := &AppConnection{AppID: request.AppID, GitSource: s.newSource(request.ProjectID, request.UserID, installation, repository),
		Settings: settings}
	if err := s.store.SaveAppConnection(ctx, connection); err != nil {
		return nil, err
	}
	result := &AppConnectResult{Connection: connection}
	build, err := s.buildHead(ctx, connection, request.UserID)
	if err != nil {
		result.BuildError = userMessage(err)
	}
	result.Build = build
	return result, nil
}

// AppConnection answers the app's connection, or nil when none.
func (s *Service) AppConnection(ctx context.Context, projectID, appID string) (*AppConnection, error) {
	if err := s.mustApp(ctx, projectID, appID); err != nil {
		return nil, err
	}
	connection, err := s.store.GetAppConnection(ctx, projectID, appID)
	if err != nil || connection == nil {
		return connection, err
	}
	if err := s.checkConnector(ctx, connection); err != nil && !errors.Is(err, ErrConnectionInactive) {
		return nil, err
	}
	return connection, nil
}

// DisconnectApp forgets the repository and cancels the app's queued and running builds. Neither the
// flag nor what the install offers blocks it; the store scopes it by project.
func (s *Service) DisconnectApp(ctx context.Context, projectID, appID string) error {
	if s == nil || s.store == nil {
		return ErrUnavailable
	}
	// The previews go first: one that cannot be removed stops the disconnect, so a retry still finds the connection.
	if err := s.removeAppPreviews(ctx, projectID, appID); err != nil {
		return err
	}
	if err := s.store.DeleteAppConnection(ctx, projectID, appID); err != nil {
		return err
	}
	if err := s.store.CancelBuilds(ctx, appTarget(projectID, appID), disconnectedReason); err != nil {
		return err
	}
	// A pull request event that opened a preview while the others were going finds no connection now; take it too.
	return s.removeAppPreviews(ctx, projectID, appID)
}

// removeAppPreviews removes every preview of the app, through the same teardown as the app's own delete.
func (s *Service) removeAppPreviews(ctx context.Context, projectID, appID string) error {
	if !s.appPreviewsWired() {
		return nil
	}
	return s.apps.Previews.RemoveAllOnDisconnect(ctx, projectID, appID)
}

// RebuildApp queues a build of the connected branch's head.
func (s *Service) RebuildApp(ctx context.Context, projectID, appID, actor string) (*Build, error) {
	if err := s.mustApp(ctx, projectID, appID); err != nil {
		return nil, err
	}
	connection, err := s.store.GetAppConnection(ctx, projectID, appID)
	if err != nil {
		return nil, err
	}
	if connection == nil {
		return nil, ErrNotConnected
	}
	return s.buildHead(ctx, connection, actor)
}

func (s *Service) ListAppBuilds(ctx context.Context, projectID, appID string) ([]*Build, error) {
	if err := s.mustApp(ctx, projectID, appID); err != nil {
		return nil, err
	}
	return s.store.ListBuilds(ctx, appTarget(projectID, appID), buildsListLimit)
}

func (s *Service) GetAppBuild(ctx context.Context, projectID, appID, id string) (*Build, error) {
	if err := s.mustApp(ctx, projectID, appID); err != nil {
		return nil, err
	}
	return s.oneBuild(ctx, appTarget(projectID, appID), id)
}

// sizedAppBuild snapshots the app's settings and the plan's app build limits, image cap included.
func (s *Service) sizedAppBuild(ctx context.Context, connection *AppConnection) (*Build, error) {
	if !s.appsOn(ctx) {
		return nil, ErrAppBuildsOff
	}
	limits, err := s.apps.Limits.AppBuildLimits(ctx, connection.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("read the plan's app build limits: %w", err)
	}
	return &Build{Kind: KindApp, AppID: connection.AppID, Settings: Settings{Branch: connection.Settings.Branch},
		Limits: limits.Limits, App: &AppBuild{AppSettings: connection.Settings, MaxImageBytes: limits.MaxImageBytes,
			MaxBuildsPerHour: limits.MaxBuildsPerHour}}, nil
}
