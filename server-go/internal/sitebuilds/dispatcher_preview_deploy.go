package sitebuilds

import (
	"cmp"
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
)

// A preview is ready only once its deploy is healthy (EXC-660). The deploy's id is on the finished build, so a replica
// that restarts mid-wait loses nothing: ResumePreviewDeploys picks the wait up again, counted from when the build finished.

// previewDeployHealthy waits for the preview's deploy to end, and answers whether it is healthy: only then is the preview
// ready, with its link on the commit. A deploy that fails, or that no replica finishes in time, fails the preview with the
// reason; one a newer push replaced, a preview another replica settled, or a replica stopping, leaves the preview as it is.
func (e *execution) previewDeployHealthy(ctx context.Context, deployID string) bool {
	dispatcher, build := e.dispatcher, e.build
	dispatcher.waiting.Store(build.ID, true)
	defer dispatcher.waiting.Delete(build.ID)
	return e.awaitPreviewDeploy(ctx, deployID)
}

// awaitPreviewDeploy is the wait itself. The deadline is counted from when the build finished.
func (e *execution) awaitPreviewDeploy(ctx context.Context, deployID string) bool {
	dispatcher, build := e.dispatcher, e.build
	if dispatcher.service.apps.Deploys == nil {
		e.failPreviewDeploy(ctx, "this install cannot tell when a preview's deploy is healthy, so the preview was not made ready")
		return false
	}
	if deployID == "" {
		e.failPreviewDeploy(ctx, "the build finished without a deploy to wait for")
		return false
	}
	since := time.Now()
	if build.FinishedAt != nil {
		since = *build.FinishedAt
	}
	deadline := since.Add(dispatcher.options.PreviewDeployWait)
	waitCtx, cancel := context.WithDeadline(ctx, deadline)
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
			e.failPreviewPastDeadline(ctx, deadline, "the preview's deploy can no longer be found")
			return false
		case err != nil:
			log.Printf("app build %s: read the preview's deploy: %v", build.ID, err)
		case deploy.Status == apphost.DeployStatusSucceeded:
			return true
		case deploy.Status == apphost.DeployStatusSuperseded:
			e.failPreviewPastDeadline(ctx, deadline, "the preview's deploy was replaced and no newer deploy made it ready")
			return false
		case deploy.Status == apphost.DeployStatusAborted:
			e.failPreviewPastDeadline(ctx, deadline, "the preview was paused before its deploy was finished")
			return false
		case deploy.Status == apphost.DeployStatusFailed:
			e.failPreviewDeploy(ctx, cmp.Or(deploy.FailureReason, "the preview's deploy failed"))
			return false
		}
		select {
		case <-waitCtx.Done():
			if !dispatcher.stopping() {
				e.failPreviewDeploy(ctx, "the preview's deploy did not end in time")
			}
			return false
		case <-time.After(dispatcher.options.StatusPoll):
		}
	}
}

// stopping is whether this dispatcher's shutdown grace has run out: a wait it cuts short is the next replica's to resume.
func (d *Dispatcher) stopping() bool {
	select {
	case <-d.interrupted:
		return true
	default:
		return false
	}
}

// failPreviewPastDeadline fails the preview of a deploy that ended without making it ready, once the wait's time is up: until
// then a newer build may still settle it, after it nobody will.
func (e *execution) failPreviewPastDeadline(ctx context.Context, deadline time.Time, reason string) {
	if time.Now().After(deadline) && !e.dispatcher.stopping() {
		e.failPreviewDeploy(ctx, reason)
	}
}

// failPreviewDeploy fails the preview the deploy was for, if it still builds this build's commit, and says so on the commit.
func (e *execution) failPreviewDeploy(ctx context.Context, reason string) {
	service, build := e.dispatcher.service, e.build
	if service.dropPreviewOfDisconnectedApp(ctx, build) {
		service.postAppStatus(ctx, build, gitprovider.StatusFailure, "", publicFailure(FailDeploy))
		return
	}
	err := service.apps.Previews.FailBuilding(ctx, build.ProjectID, build.PreviewID, build.CommitSHA, build.ID, reason)
	if errors.Is(err, apppreviews.ErrNotBuilding) || errors.Is(err, apppreviews.ErrNotFound) {
		return
	}
	if err != nil {
		log.Printf("app build %s: record the preview's failed deploy: %v", build.ID, err)
	}
	service.postAppStatus(ctx, build, gitprovider.StatusFailure, "", publicFailure(FailDeploy))
}

// ResumePreviewDeploys picks up the waits a restart cut: every app preview build finished at least minAge ago whose preview
// still builds its commit, and answers how many it took. It returns once those waits end. A build this replica already
// waits on is skipped; another replica waiting too is harmless, since the preview is settled by a conditional update.
func (d *Dispatcher) ResumePreviewDeploys(ctx context.Context, minAge time.Duration) int {
	if !d.service.appPreviewsWired() || d.service.apps.Deploys == nil {
		return 0
	}
	builds, err := d.service.store.PreviewDeploysWaiting(ctx, d.service.now().Add(-minAge))
	if err != nil {
		log.Printf("app previews: list the deploys still waited on: %v", err)
		return 0
	}
	var wg sync.WaitGroup
	taken := 0
	for _, build := range builds {
		if _, busy := d.waiting.LoadOrStore(build.ID, true); busy {
			continue
		}
		taken++
		wg.Add(1)
		d.running.Add(1)
		go func() {
			defer d.running.Done()
			defer wg.Done()
			defer d.waiting.Delete(build.ID)
			d.resumeOne(ctx, build)
		}()
	}
	wg.Wait()
	return taken
}

// resumeOne reads the connection back as a build of it would, and finishes the wait as the build's own run would have.
func (d *Dispatcher) resumeOne(ctx context.Context, build *Build) {
	if build.Preview == nil {
		return
	}
	connection, err := d.service.store.GetAppConnection(ctx, build.ProjectID, build.AppID)
	if err != nil || connection == nil {
		if err != nil {
			log.Printf("app build %s: resume the preview's deploy: read the connection: %v", build.ID, err)
		}
		return
	}
	// The link is withheld unless the repository is known to be private or the Admin allowed public links.
	repository, err := d.service.provider.Repository(ctx, connection.InstallationID, connection.RepositoryID)
	build.Preview.privateRepo = err == nil && repository.Private
	// The deploy is already there, so previews switched off since do not stop it: only the opt-ins narrow to what the Admin allows now.
	build.Preview.narrowTo(connection.Previews, func(PreviewSettings, string, bool) bool { return true })
	newExecution(d, build).awaitedReport(ctx)
}

// awaitedReport reports the build as succeeded, as its run did before the restart.
func (e *execution) awaitedReport(ctx context.Context) {
	e.reportAppPreview(ctx, outcome{status: StatusSucceeded, deployID: e.build.DeployID})
}

// resumeInBackground runs a resume pass on the dispatcher's own count of running work, so a shutdown waits for it.
func (d *Dispatcher) resumeInBackground(ctx context.Context, atBoot bool) {
	minAge := d.options.PreviewResumeEvery
	if atBoot {
		minAge = 0
	}
	d.running.Add(1)
	go func() {
		defer d.running.Done()
		d.ResumePreviewDeploys(ctx, minAge)
	}()
}
