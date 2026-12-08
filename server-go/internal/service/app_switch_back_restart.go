package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// restartable is a refusal a redeploy of that version gets round: its copies are no longer warm (the window ended or
// they were removed), it differs in shape from the one that serves, or the window holds its limit of switches. The
// others (blue-green off, a deploy running, a stale read, the budget) are not about the copies and stay refusals.
func restartable(err error) bool {
	return errors.Is(err, ErrSwitchBackExpired) || errors.Is(err, ErrSwitchBackNoStandby) ||
		errors.Is(err, ErrSwitchBackShapeDiffers) || errors.Is(err, ErrSwitchBackTooOften)
}

// restartVersion runs the version a switch back could not flip to as a new deploy of its frozen config, through the
// normal deploy path (lease, admission, checks, and the strategy of that config): slower than a flip, since it boots
// the copies. The app record is not edited; the deploy history shows it as a redeploy of the target. The version
// that serves is never redeployed over itself.
func (s *AppDeployService) restartVersion(ctx context.Context, projectID, appID, targetID string, expectedVersion int, origin apphost.DeployOrigin, refusal error) (SwitchBackResult, error) {
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return SwitchBackResult{}, err
	}
	serving, err := s.lastSucceededDeploy(app)
	if err != nil {
		return SwitchBackResult{}, err
	}
	if serving != nil && serving.SlotDeployID() == targetID {
		return SwitchBackResult{}, refusal
	}
	deploy, err := s.redeployAt(ctx, projectID, appID, targetID, origin, &expectedVersion)
	if err != nil {
		return SwitchBackResult{}, err
	}
	return SwitchBackResult{Deploy: deploy, Restarted: true}, nil
}

// RedeployAppAs rolls a deploy's frozen config out again as a new deploy. It
// never touches the app record — the source deploy's config is what runs,
// even if the app has since been edited. A pinned source runs its digest
// again, so this is also the rollback; the commit stays the source's.
func (s *AppDeployService) RedeployAppAs(ctx context.Context, projectID, appID, deployID string, origin apphost.DeployOrigin) (*apphost.Deploy, error) {
	return s.redeployAt(ctx, projectID, appID, deployID, origin, nil)
}

// redeployAt is RedeployAppAs that, given the app version the caller read, refuses once the lease shows another.
func (s *AppDeployService) redeployAt(ctx context.Context, projectID, appID, deployID string, origin apphost.DeployOrigin, expectedVersion *int) (*apphost.Deploy, error) {
	return s.underLease(ctx, projectID, appID, func(app *apphost.App) (*apphost.Deploy, func(), error) {
		if expectedVersion != nil && app.Version != *expectedVersion {
			return nil, nil, fmt.Errorf("%w: it is at version %d, not %d", apphost.ErrAppVersionConflict, app.Version, *expectedVersion)
		}
		source, err := s.deploys.Get(projectID, appID, deployID)
		if err != nil {
			return nil, nil, fmt.Errorf("look up deploy: %w", err)
		}
		if source == nil {
			return nil, nil, apphost.ErrDeployNotFound
		}
		if err := s.refuseSweptImage(app, source); err != nil {
			return nil, nil, err
		}
		origin.CommitSHA = source.CommitSHA
		meta := deployMeta{origin: origin, imageRef: source.ImageRef, digest: source.Digest, redeployOf: source.ID}
		return s.rollout(context.WithoutCancel(ctx), app, source.Config, meta)
	})
}
