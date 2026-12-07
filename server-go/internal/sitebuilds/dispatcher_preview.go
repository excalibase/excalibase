package sitebuilds

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
	"github.com/excalibase/provisioning-poc/internal/sites"
)

// narrowPreview reads the repository's visibility into a preview build and keeps only the opt-ins the
// site's connection still grants; it answers why the build may not go on at all, or "".
func (e *execution) narrowPreview(connection connected) string {
	if e.build.Preview == nil {
		return ""
	}
	e.build.Preview.privateRepo = connection.source().private
	if app, isApp := connection.(*AppConnection); isApp {
		return e.build.Preview.narrowTo(app.Previews, appPreviewAllowed)
	}
	site, isSite := connection.(*Connection)
	if !isSite {
		return ""
	}
	return e.build.Preview.narrow(site.Previews)
}

// previewStillDeployable is why a preview build may not deploy after its run, or "".
func (e *execution) previewStillDeployable(connection connected) string {
	if e.build.Preview == nil {
		return ""
	}
	if app, isApp := connection.(*AppConnection); isApp {
		return e.build.Preview.narrowTo(app.Previews, appPreviewAllowed)
	}
	if e.dispatcher.service.options.Previews == nil {
		return "previews were turned off while this build ran; nothing was deployed"
	}
	site, isSite := connection.(*Connection)
	if !isSite {
		return ""
	}
	return e.build.Preview.narrow(site.Previews)
}

// deployPreview publishes the output to the build's preview, retrying while another deploy of the project runs.
func (e *execution) deployPreview(ctx context.Context, spool *os.File) outcome {
	service, build, options := e.dispatcher.service, e.build, e.dispatcher.options
	if service.options.Previews == nil {
		return failedWith(FailPlatform, "previews were turned off while this build ran; nothing was deployed")
	}
	request := sites.PreviewDeployRequest{ProjectID: build.ProjectID, SiteID: build.SiteID, PreviewID: build.PreviewID,
		CommitSHA: build.CommitSHA, APIAccess: build.Preview.APIAccess && !build.Preview.FromFork}
	var lastErr error
	for try := 0; try < options.DeployTries; try++ {
		if _, err := spool.Seek(0, 0); err != nil {
			return failedWith(FailPlatform, userMessage(err))
		}
		request.Body = spool
		preview, err := service.options.Previews.DeployPreview(ctx, request)
		if err == nil {
			return outcome{status: StatusSucceeded, previewURL: preview.URL()}
		}
		if !busy(err) {
			return failedWith(FailDeploy, previewMessage(err))
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return failedWith(FailDeploy, userMessage(ctx.Err()))
		case <-time.After(options.DeployRetry):
		}
	}
	return failedWith(FailDeploy, userMessage(lastErr))
}

func previewMessage(err error) string {
	if errors.Is(err, sites.ErrPreviewNotFound) {
		return "the preview was removed while this build ran; nothing was deployed"
	}
	return userMessage(err)
}

// reportPreview records a failed preview build on the preview and posts the outcome on the commit.
func (e *execution) reportPreview(ctx context.Context, result outcome) {
	service, build := e.dispatcher.service, e.build
	if build.Preview != nil && build.Kind == KindApp {
		e.reportAppPreview(ctx, result)
		return
	}
	if build.Preview == nil || service.options.Previews == nil {
		return
	}
	if result.status == StatusSucceeded {
		service.postStatus(ctx, build, gitprovider.StatusSuccess, result.previewURL, "Preview ready")
		return
	}
	if err := service.options.Previews.RecordPreviewFailure(ctx, build.ProjectID, build.SiteID, build.PreviewID, result.reason); err != nil {
		log.Printf("site build %s: record the failed preview: %v", build.ID, err)
	}
	service.postStatus(ctx, build, gitprovider.StatusFailure, "", publicFailure(result.kind))
}

// publicFailure is what a failed preview says on its commit, which anyone who reads a public
// repository sees: the kind of failure only, never the runner's or Cloudflare's own words.
func publicFailure(kind FailureKind) string {
	switch kind {
	case FailInstall:
		return "The install command failed; see the build log in Studio"
	case FailBuild:
		return "The build command failed; see the build log in Studio"
	case FailTimeout, FailOutOfMemory, FailDisk:
		return "The build ran past its plan's limits; see Studio"
	case FailFramework:
		return "The app cannot run as a server-rendered site; see Studio"
	case FailNoOutput, FailRootDir:
		return "The build settings do not match the repository; see Studio"
	}
	return "The preview could not be built or deployed; see Studio"
}

// reportAppPreview records an app preview build's outcome on the preview and posts it on the commit. A refused
// build never opened a preview (no id), and the commit already carries its refusal.
func (e *execution) reportAppPreview(ctx context.Context, result outcome) {
	service, build := e.dispatcher.service, e.build
	if build.PreviewID == "" || !service.appPreviewsWired() {
		return
	}
	previews := service.apps.Previews
	if result.status == StatusSucceeded {
		if !e.previewDeployHealthy(ctx, result.deployID) {
			return
		}
		preview, err := previews.Ready(ctx, build.ProjectID, build.AppID, build.PreviewID, build.CommitSHA)
		if err != nil {
			log.Printf("app build %s: record the preview ready: %v", build.ID, err)
			return
		}
		description := "Preview deployed"
		if err := service.grantAppPreviewAccess(ctx, build); err != nil {
			log.Printf("app build %s: set the preview's API access: %v", build.ID, err)
			if !errors.Is(err, apppreviews.ErrRemoving) && !errors.Is(err, apppreviews.ErrNotFound) {
				description = apiAccessNotApplied
			}
		}
		service.postAppStatus(ctx, build, gitprovider.StatusSuccess, preview.URL(), description)
		return
	}
	if service.dropPreviewOfDisconnectedApp(ctx, build) {
		service.postAppStatus(ctx, build, gitprovider.StatusFailure, "", publicFailure(result.kind))
		return
	}
	if err := previews.Fail(ctx, build.ProjectID, build.PreviewID, result.reason); err != nil {
		log.Printf("app build %s: record the failed preview: %v", build.ID, err)
	}
	service.postAppStatus(ctx, build, gitprovider.StatusFailure, "", publicFailure(result.kind))
}

// apiAccessNow is whether the app's connection, as it stands now, gives this build's preview API access. The snapshot the
// build was queued with only says whether it came from a fork: an Admin who switched the option off since must win.
func (s *Service) apiAccessNow(ctx context.Context, build *Build) (bool, error) {
	connection, err := s.store.GetAppConnection(ctx, build.ProjectID, build.AppID)
	if err != nil {
		return false, err
	}
	return connection != nil && connection.Previews.APIAccess && build.Preview != nil && !build.Preview.FromFork, nil
}

// grantAppPreviewAccess lists the deployed preview's origin on the project's CORS list when the connection says so now,
// and takes it off when not. The setting is read again after the add: one switched off meanwhile has its grant taken
// back, so a deploy already in flight cannot outlive the Admin's choice. An error means the preview serves without it.
func (s *Service) grantAppPreviewAccess(ctx context.Context, build *Build) error {
	previews := s.apps.Previews
	allow, err := s.apiAccessNow(ctx, build)
	if err != nil {
		return fmt.Errorf("read the app's preview settings: %w", err)
	}
	if err := previews.AllowAPIAccess(ctx, build.ProjectID, build.AppID, build.PreviewID, allow); err != nil || !allow {
		return err
	}
	still, err := s.apiAccessNow(ctx, build)
	if err == nil && still {
		return nil
	}
	return errors.Join(err, previews.AllowAPIAccess(ctx, build.ProjectID, build.AppID, build.PreviewID, false))
}

// apiAccessNotApplied is what a deployed preview's commit says when its API access could not be set: the class, never
// the store's own words.
const apiAccessNotApplied = "Preview deployed; API access was not applied, see the project's CORS list"

// dropPreviewOfDisconnectedApp removes the app's previews when its connection is gone: a build refused for that has no app
// to serve, and a failed row would sit until the sweep. It says whether they are gone; if not, the preview is failed as any other.
func (s *Service) dropPreviewOfDisconnectedApp(ctx context.Context, build *Build) bool {
	connection, err := s.store.GetAppConnection(ctx, build.ProjectID, build.AppID)
	if err != nil || connection != nil {
		return false
	}
	if err := s.apps.Previews.RemoveAllOf(ctx, build.ProjectID, build.AppID); err != nil {
		log.Printf("app build %s: remove the preview of a disconnected app: %v", build.ID, err)
		return false
	}
	return true
}

// previewDeployHealthy waits for the preview's deploy to end, and answers whether it is healthy: only then is the preview
// ready, with its link on the commit. A deploy that fails, or that no replica finishes in time, fails the preview with the
// reason; one a newer push replaced is left to that push's build.
func (e *execution) previewDeployHealthy(ctx context.Context, deployID string) bool {
	dispatcher, build := e.dispatcher, e.build
	if dispatcher.service.apps.Deploys == nil {
		e.failPreviewDeploy(ctx, "this install cannot tell when a preview's deploy is healthy, so the preview was not made ready")
		return false
	}
	waitCtx, cancel := context.WithTimeout(ctx, dispatcher.options.PreviewDeployWait)
	defer cancel()
	go func() {
		select {
		case <-dispatcher.interrupted:
			cancel()
		case <-waitCtx.Done():
		}
	}()
	target := apphost.PreviewAppID(build.PreviewID)
	for {
		deploy, err := dispatcher.service.apps.Deploys.GetDeploy(build.ProjectID, target, deployID)
		switch {
		case errors.Is(err, apphost.ErrAppNotFound) || errors.Is(err, apphost.ErrDeployNotFound):
			return false
		case err != nil:
			log.Printf("app build %s: read the preview's deploy: %v", build.ID, err)
		case deploy.Status == apphost.DeployStatusSucceeded:
			return true
		case deploy.Status == apphost.DeployStatusSuperseded:
			return false
		case deploy.Status == apphost.DeployStatusFailed:
			e.failPreviewDeploy(ctx, cmp.Or(deploy.FailureReason, "the preview's deploy failed"))
			return false
		}
		select {
		case <-waitCtx.Done():
			e.failPreviewDeploy(ctx, previewDeployUnfinished(dispatcher))
			return false
		case <-time.After(dispatcher.options.StatusPoll):
		}
	}
}

// previewDeployUnfinished says why the wait ended: this replica was stopping, or the deploy never ended.
func previewDeployUnfinished(dispatcher *Dispatcher) string {
	select {
	case <-dispatcher.interrupted:
		return "the platform restarted before the preview's deploy ended; push again to try it again"
	default:
		return "the preview's deploy did not end in time"
	}
}

func (e *execution) failPreviewDeploy(ctx context.Context, reason string) {
	service, build := e.dispatcher.service, e.build
	if service.dropPreviewOfDisconnectedApp(ctx, build) {
		service.postAppStatus(ctx, build, gitprovider.StatusFailure, "", publicFailure(FailDeploy))
		return
	}
	if err := service.apps.Previews.Fail(ctx, build.ProjectID, build.PreviewID, reason); err != nil {
		log.Printf("app build %s: record the preview's failed deploy: %v", build.ID, err)
	}
	service.postAppStatus(ctx, build, gitprovider.StatusFailure, "", publicFailure(FailDeploy))
}
