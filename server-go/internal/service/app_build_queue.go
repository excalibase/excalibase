package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/appbuilds"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

// appImagePublisher is AppBuildPublisher as the queue adapter uses it.
type appImagePublisher interface {
	Publish(ctx context.Context, result AppBuildResult) (*apphost.Deploy, error)
	CheckCapacity(maxImage int64) error
}

// AppGetter finds a project's app; nil for one it does not hold.
type AppGetter interface {
	Get(projectID, id string) (*apphost.App, error)
}

// appBuildQueuePublisher hands the build queue's finished app builds to the publisher. It lives here,
// not in sitebuilds, because sitebuilds may not import service: the refusals are named for it as kinds.
type appBuildQueuePublisher struct {
	publisher appImagePublisher
	apps      AppGetter
}

// NewAppBuildQueuePublisher is the build dispatcher's AppPublisher over an AppBuildPublisher.
func NewAppBuildQueuePublisher(publisher *AppBuildPublisher, apps AppGetter) sitebuilds.AppPublisher {
	return newAppBuildQueuePublisher(publisher, apps)
}

func newAppBuildQueuePublisher(publisher appImagePublisher, apps AppGetter) *appBuildQueuePublisher {
	return &appBuildQueuePublisher{publisher: publisher, apps: apps}
}

var errAppGoneMidBuild = errors.New("the app was deleted while it built; nothing was deployed")

func (p *appBuildQueuePublisher) PublishBuild(ctx context.Context, publish sitebuilds.AppPublish) (string, error) {
	app, err := p.apps.Get(publish.ProjectID, deployTarget(publish))
	if err != nil {
		return "", err
	}
	if app == nil {
		return "", &sitebuilds.BuildFailure{Kind: sitebuilds.FailDeploy, Err: errAppGoneMidBuild}
	}
	deploy, err := p.publisher.Publish(ctx, AppBuildResult{BuildID: cmp.Or(publish.RunID, publish.BuildID), ProjectID: publish.ProjectID,
		CommitSHA: publish.CommitSHA, App: app, MaxImage: publish.MaxImageBytes})
	if err != nil {
		return "", namedFailure(err)
	}
	return deploy.ID, nil
}

// CheckCapacity logs the volume's numbers for the operator and tells the customer only what happened.
// deployTarget is the app a build's image goes to: the preview's own app for a pull request, else the app itself.
func deployTarget(publish sitebuilds.AppPublish) string {
	if publish.PreviewID != "" {
		return apphost.PreviewAppID(publish.PreviewID)
	}
	return publish.AppID
}

func (p *appBuildQueuePublisher) CheckCapacity(_ context.Context, maxImageBytes int64) error {
	err := p.publisher.CheckCapacity(maxImageBytes)
	if errors.Is(err, ErrSpoolTooSmall) {
		log.Printf("WARN: app builds refused: %v", err)
		return &sitebuilds.BuildFailure{Kind: sitebuilds.FailPlatform, Err: ErrSpoolTooSmall}
	}
	return err
}

// namedFailure gives each refusal the user can act on its own failure kind; anything else stays unnamed.
func namedFailure(err error) error {
	if errors.Is(err, ErrSpoolFull) {
		return fmt.Errorf("%w: %w", sitebuilds.ErrTryLater, err)
	}
	if full := (*RegistryFullError)(nil); errors.As(err, &full) {
		shown := appbuilds.RegistryFullStatus(full.Used, full.Incoming, full.Quota).Detail
		return &sitebuilds.BuildFailure{Kind: appbuilds.FailRegistryFull, Err: &shownError{shown: shown, err: err}}
	}
	kinds := []struct {
		cause error
		kind  sitebuilds.FailureKind
	}{
		{ErrImageTooLarge, appbuilds.FailImageTooLarge},
		{ErrRegistryFull, appbuilds.FailRegistryFull},
		{appregistry.ErrBadArchive, appbuilds.FailBadImage},
	}
	for _, named := range kinds {
		if errors.Is(err, named.cause) {
			return &sitebuilds.BuildFailure{Kind: named.kind, Err: err}
		}
	}
	return err
}

// shownError is err worded for the user; errors.Is still reaches err.
type shownError struct {
	shown string
	err   error
}

func (e *shownError) Error() string { return e.shown }
func (e *shownError) Unwrap() error { return e.err }
