package sitebuilds

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sites"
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
	return s.AppPreviewSettings(ctx, projectID, appID)
}
