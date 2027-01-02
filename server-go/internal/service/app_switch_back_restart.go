package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ErrSwitchBackRestartRefused: allowRestart runs again only the version the serving entry's standby held, and never the
// one that serves; any other deploy is redeployed with the redeploy route.
var ErrSwitchBackRestartRefused = errors.New("only the previous version the standby held can be run again from here, and not the one that serves: use the redeploy route for another deploy")

// restartable is a refusal a redeploy of that version gets round: its copies are no longer warm (the window ended or
// they were removed), it differs in shape from the one that serves, or the window holds its limit of switches. The
// others (blue-green off, a deploy running, a stale read, the budget) are not about the copies and stay refusals.
func restartable(err error) bool {
	return errors.Is(err, ErrSwitchBackExpired) || errors.Is(err, ErrSwitchBackNoStandby) ||
		errors.Is(err, ErrSwitchBackShapeDiffers) || errors.Is(err, ErrSwitchBackTooOften)
}

// restartVersion runs the version a switch back could not flip to as a new deploy of its frozen config, through the
// normal deploy path (lease, admission, checks, and the strategy of that config): slower than a flip, since it boots
// the copies. The app record is not edited; the deploy history shows it as a redeploy of the target.
func (s *AppDeployService) restartVersion(ctx context.Context, projectID, appID, targetID string, expectedVersion int, origin apphost.DeployOrigin) (SwitchBackResult, error) {
	deploy, err := s.redeployWith(ctx, projectID, appID, targetID, origin, &expectedVersion, s.refuseUnlessStandby)
	if err != nil {
		return SwitchBackResult{}, err
	}
	return SwitchBackResult{Deploy: deploy, Restarted: true}, nil
}

// refuseUnlessStandby holds allowRestart to the version the serving entry kept as its standby: the deploy named by its
// report, which is not the serving one, nor the one it redeployed (SlotDeployID is one or the other). It runs under the app's lease, so what serves cannot
// change between the check and the deploy.
func (s *AppDeployService) refuseUnlessStandby(app *apphost.App, source *apphost.Deploy) error {
	serving, err := s.lastSucceededDeploy(app)
	if err != nil {
		return err
	}
	if serving == nil || serving.Spec.Report == nil || serving.Spec.Report.Strategy == nil {
		return ErrSwitchBackRestartRefused
	}
	standby := serving.Spec.Report.Strategy.StandbyDeployID
	if standby != source.ID || source.ID == serving.ID || source.ID == serving.RedeployOf {
		return ErrSwitchBackRestartRefused
	}
	return nil
}

// RedeployAppAs rolls a deploy's frozen config out again as a new deploy. It
// never touches the app record — the source deploy's config is what runs,
// even if the app has since been edited. A pinned source runs its digest
// again, so this is also the rollback; the commit stays the source's.
func (s *AppDeployService) RedeployAppAs(ctx context.Context, projectID, appID, deployID string, origin apphost.DeployOrigin) (*apphost.Deploy, error) {
	return s.redeployWith(ctx, projectID, appID, deployID, origin, nil, nil)
}

// redeployWith is RedeployAppAs that, given the app version the caller read, refuses once the lease shows another,
// and that runs check on the source under the lease.
func (s *AppDeployService) redeployWith(ctx context.Context, projectID, appID, deployID string, origin apphost.DeployOrigin,
	expectedVersion *int, check func(*apphost.App, *apphost.Deploy) error) (*apphost.Deploy, error) {
	return s.underLease(ctx, projectID, appID, func(app *apphost.App) (*apphost.Deploy, func(), error) {
		if expectedVersion != nil && app.Version != *expectedVersion {
			return nil, nil, domain.Refuse(apphost.ErrAppVersionConflict, msgAppVersionAt, app.Version, *expectedVersion)
		}
		source, err := s.deploys.Get(projectID, appID, deployID)
		if err != nil {
			return nil, nil, fmt.Errorf(errLookUpDeploy, err)
		}
		if source == nil {
			return nil, nil, apphost.ErrDeployNotFound
		}
		if check != nil {
			if err := check(app, source); err != nil {
				return nil, nil, err
			}
		}
		if err := s.refuseSweptImage(app, source); err != nil {
			return nil, nil, err
		}
		if err := s.refuseGoneSecrets(source); err != nil {
			return nil, nil, err
		}
		origin.CommitSHA = source.CommitSHA
		meta := deployMeta{origin: origin, imageRef: source.ImageRef, digest: source.Digest, redeployOf: source.ID}
		deploy, watch, err := s.rollout(context.WithoutCancel(ctx), app, source.Config, meta)
		if deploy != nil {
			deploy.SettingsNote = s.settingsNote(app, deploy)
		}
		return deploy, watch, err
	})
}
