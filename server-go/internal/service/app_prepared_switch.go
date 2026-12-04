package service

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// preparePullTimeout bounds the wait for the new image to be on the node; past it the switch goes on without the saving.
const preparePullTimeout = 2 * time.Minute

// preparesSwitch is whether this deploy gets ready before the old copy stops: an app with a disk, that runs
// at least one copy, with the flag on.
func (s *AppDeployService) preparesSwitch(ctx context.Context, target *apphost.App) bool {
	return target.Disk != nil && target.Replicas > 0 && features.Enabled(ctx, s.flags, features.AppDiskPreparedSwitch)
}

// preparer gets the app ready for its switch while the old copy still serves (EXC-917): the runtime pulls the
// new image onto the node, or makes the new containers first. An image that cannot be pulled fails the deploy
// here, before the old copy is stopped. It does nothing when the deploy is not prepared.
func (s *AppDeployService) preparer(target *apphost.App, workload *k8s.AppWorkload, namespace string) func(context.Context) error {
	return func(ctx context.Context) error {
		if !s.preparesSwitch(ctx, target) {
			return nil
		}
		workload.PreparedSwitch = true
		if err := s.runtime.PrepareAppSwitch(ctx, namespace, k8s.AppObjectName(target.Name), workload, min(s.timeout, preparePullTimeout)); err != nil {
			return fmt.Errorf("get the new version ready before the switch: %w", err)
		}
		return nil
	}
}

// startPrepared hands the preparation, then the switch, to the watch: the wait for the pull can take minutes
// and must not sit inside the deploy request, where it would hold the app's lease and the caller's connection.
func (s *AppDeployService) startPrepared(ctx context.Context, deploy *apphost.Deploy, target *apphost.App,
	prepare, commit func(context.Context) error, namespace, name string) (*apphost.Deploy, func(), error) {
	watched := *deploy
	before := func(ctx context.Context, d *apphost.Deploy) bool {
		// Saved once the watch holds the claim, so no other replica's sweeper can take a live deploy for a lost one.
		// A restart while the image is pulled finds this stage and fails the deploy without a rollback.
		s.saveReport(d, &apphost.DeployReport{Stage: apphost.StagePrepare})
		if err := prepare(ctx); err != nil {
			if ctx.Err() == nil {
				s.fail(ctx, d, err, namespace, name)
			}
			return false
		}
		return s.switchUnderLease(ctx, d, commit, namespace, name)
	}
	return deploy, func() { s.watchAfter(ctx, watched, namespace, target.Name, before) }, nil
}
