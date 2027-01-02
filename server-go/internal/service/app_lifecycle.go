package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// defaultAppStopTimeout covers the drain and the grace period of every pod of an app.
const defaultAppStopTimeout = 3 * time.Minute

const (
	defaultDeployLeaseWait = 30 * time.Second
	deployLeaseRetry       = 200 * time.Millisecond
	// defaultLifecycleLeaseWait outlasts a disk measurement, whose probe Job
	// is bounded at two minutes.
	defaultLifecycleLeaseWait = 3 * time.Minute
)

// appLeaseKey names the project too, so a caller naming another project's app id
// cannot take that app's lease; project and app ids hold neither ':' nor '/'.
func appLeaseKey(projectID, appID string) string { return "app:" + projectID + "/" + appID }

// AppSecretPurger removes every secret value stored under a prefix.
type AppSecretPurger interface {
	DeletePrefix(prefix string) (int, error)
}

// SetOperationClaimer shares the lifecycle lease across replicas; deploys,
// pauses, resumes and deletions of one app then exclude one another everywhere.
func (s *AppDeployService) SetOperationClaimer(claimer ProjectOperationClaimer) {
	s.claimer = claimer
}

func (s *AppDeployService) SetSecretPurger(purger AppSecretPurger) { s.secrets = purger }

func (s *AppDeployService) holdApp(ctx context.Context, projectID, appID string, op ProjectOperation) (func(), error) {
	release, claimed, err := s.claimer.Claim(ctx, appLeaseKey(projectID, appID), op)
	if err != nil {
		return nil, fmt.Errorf("claim app for %s: %w", op, err)
	}
	if !claimed {
		return nil, ErrProjectOperationRunning
	}
	return release, nil
}

// holdAppForDeploy waits briefly for the lease, so a deploy made while an
// earlier one is still being applied is queued behind it rather than refused.
func (s *AppDeployService) holdAppForDeploy(ctx context.Context, projectID, appID string) (func(), error) {
	return s.holdAppQueued(ctx, projectID, appID, OperationDeploy, s.deployLeaseWait)
}

// holdAppToStart is holdAppForDeploy for a request that starts copies: the start
// check is asked again once the lease is held, so a suspension that stopped the
// app while the request waited still holds.
func (s *AppDeployService) holdAppToStart(ctx context.Context, projectID, appID string) (func(), error) {
	release, err := s.holdAppForDeploy(ctx, projectID, appID)
	if err != nil {
		return nil, err
	}
	if err := s.checkStart(ctx, projectID); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// holdAppForLifecycle queues a pause, resume or deletion behind whatever holds
// the app, so a short read such as a disk measurement does not refuse it.
func (s *AppDeployService) holdAppForLifecycle(ctx context.Context, projectID, appID string, op ProjectOperation) (func(), error) {
	return s.holdAppQueued(ctx, projectID, appID, op, s.lifecycleLeaseWait)
}

func (s *AppDeployService) holdAppQueued(ctx context.Context, projectID, appID string, op ProjectOperation, wait time.Duration) (func(), error) {
	deadline := time.Now().Add(wait)
	for {
		release, err := s.holdApp(ctx, projectID, appID, op)
		// A project stop takes every app's lease at once, which may be more than the lock pool holds.
		waits := errors.Is(err, ErrProjectOperationRunning) || errors.Is(err, storage.ErrPoolBusy)
		if !waits || time.Now().After(deadline) {
			return release, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(deployLeaseRetry):
		}
	}
}

// PauseApp scales the app to zero and records PAUSED only once no pod of it is
// left. A pause that stops part way stays PAUSING and is finished by pausing again.
func (s *AppDeployService) PauseApp(ctx context.Context, projectID, appID string) (paused *apphost.App, err error) {
	s.forgetDeletionMark(projectID, appID)
	return s.pause(ctx, projectID, appID, apphost.StopByOwner, pausableStatuses, nil)
}

// StopApp is PauseApp for a suspension (EXC-845): it also takes an app whose
// first deploy or resume is still rolling out, which holds pods before it
// reads ACTIVE and would converge to running after the suspension. A user's
// pause still refuses those; the rollout is not theirs to cut short. A paused
// app is taken only while a deploy of it runs or a canary of it is live: the
// stop ends that deploy or canary.
func (s *AppDeployService) StopApp(ctx context.Context, projectID, appID string) (*apphost.App, error) {
	from := append([]string{apphost.StatusCreated, apphost.StatusResuming, apphost.StatusStopped}, pausableStatuses...)
	app, err := s.pause(ctx, projectID, appID, apphost.StopBySuspension, from, func(app *apphost.App) error {
		if app.Status == apphost.StatusStopped {
			latest, err := s.deploys.GetLatest(projectID, appID)
			if err != nil {
				return fmt.Errorf("look up the newest deploy: %w", err)
			}
			if latest == nil || (!isUnfinished(latest.Status) && latest.Status != apphost.DeployStatusCanary) {
				s.endLeftRecord(app) // suspended is a reason of its own to stay paused
				return errNothingToStop
			}
		}
		s.forgetDeletionMark(projectID, appID)
		return nil
	})
	if errors.Is(err, errNothingToStop) {
		return app, nil
	}
	if errors.Is(err, k8s.ErrAppNotDeployed) {
		return s.stoppedWithoutWorkload(projectID, appID)
	}
	return app, err
}

// stoppedWithoutWorkload ends the stop of an app that never got a workload: nothing of it runs. A stop that died before
// it asked the cluster left it PAUSING, which would refuse its owner's next start.
func (s *AppDeployService) stoppedWithoutWorkload(projectID, appID string) (*apphost.App, error) {
	app, err := s.lookupApp(projectID, appID)
	if err != nil || app.Status != apphost.StatusPausing {
		return app, err
	}
	return s.apps.Transition(projectID, appID, []string{apphost.StatusPausing}, apphost.StatusStopped)
}

// errNothingToStop: the app is paused and no deploy of it runs, so its record is left as it is.
var errNothingToStop = errors.New("the app is paused and no deploy of it runs")

var pausableStatuses = []string{apphost.StatusRunning, apphost.StatusFailed, apphost.StatusPausing}

// ErrAppNotRunning is a pause for credit finding the app not running: stopped by its
// owner, still starting, or failed. Credit stops only what is running, so it did nothing.
var ErrAppNotRunning = errors.New("the app is not running")

// PauseAppForCredit stops a running app for used-up credit. It acts only on an app
// running under its lease, runs admitted once just before, and never takes an app
// its owner stopped or one mid-rollout, so credit cannot later restart what it did
// not stop. A refusal is ErrAppNotRunning, and nothing has changed.
func (s *AppDeployService) PauseAppForCredit(ctx context.Context, projectID, appID string, admitted func() error) (*apphost.App, error) {
	app, err := s.pause(ctx, projectID, appID, apphost.StopByCredit, []string{apphost.StatusRunning}, func(app *apphost.App) error {
		if app.Status != apphost.StatusRunning {
			return fmt.Errorf("%w: %s is %s", ErrAppNotRunning, appID, app.Status)
		}
		return admitted()
	})
	if errors.Is(err, apphost.ErrAppStatusConflict) {
		return nil, fmt.Errorf("%w: %v", ErrAppNotRunning, err)
	}
	if err == nil {
		s.forgetDeletionMark(projectID, appID)
	}
	return app, err
}

// pause stops an app in the name of by. admit, when set, runs on the app as read under the lease,
// before anything changes, and refuses the pause by returning an error.
func (s *AppDeployService) pause(ctx context.Context, projectID, appID string, by apphost.StoppedBy, from []string, admit func(*apphost.App) error) (paused *apphost.App, err error) {
	defer func() { s.settleLifecycle(projectID, appID, OperationPause, err) }()
	ctx = context.WithoutCancel(ctx)
	if !holdsLease(ctx) {
		ctx = watchLease(ctx)
	}
	release, err := s.holdAppForLifecycle(ctx, projectID, appID, OperationPause)
	if err != nil {
		return nil, err
	}
	defer release()

	app, err := s.lookupApp(projectID, appID)
	if err == nil && admit != nil {
		err = admit(app)
	}
	if err != nil {
		return app, err
	}
	if app.Status == apphost.StatusStopped && !slices.Contains(from, app.Status) {
		if by != apphost.StopByOwner {
			return app, nil
		}
		named, again, err := s.nameThePaused(projectID, appID, by)
		if again == nil {
			return named, err
		}
		app = again
	}
	return s.stopHeld(ctx, app, by, from)
}

// stopHeld is the stop itself, for a caller that holds the app's lease and read the app under it. One that lost the lease
// on the way asks the cluster nothing and writes nothing: another server may have ended the stop and started the app again.
func (s *AppDeployService) stopHeld(ctx context.Context, app *apphost.App, by apphost.StoppedBy, from []string) (*apphost.App, error) {
	projectID, appID := app.ProjectID, app.ID
	namespace, err := s.namespaceFor(projectID)
	if err != nil {
		return nil, s.noWorkload(err)
	}
	s.abortCanaryForStop(ctx, app)
	if _, err := s.apps.Stop(projectID, appID, from, by); err != nil {
		return nil, err
	}
	s.cancelActive(appID)
	if err := leaseLost(ctx); err != nil {
		return nil, err
	}
	if err := s.runtime.PauseAppWorkload(ctx, namespace, appID); err != nil {
		return nil, s.putBack(projectID, appID, apphost.StatusPausing, app.Status, err, k8s.ErrAppNotDeployed)
	}
	// The pause is asked for, so the warm copies stop being billed even if the pods are slow to go: billing never runs long.
	s.closeSurge(ctx, projectID, appID)
	err = s.runtime.WaitForAppPodsGone(ctx, namespace, appID, s.stopTimeout)
	if lost := leaseLost(ctx); lost != nil {
		return nil, lost
	}
	if err != nil {
		return nil, err
	}
	return s.apps.Transition(projectID, appID, []string{apphost.StatusPausing}, apphost.StatusStopped)
}

// nameThePaused writes the name on a paused app, so a release does not start what its owner wants paused. again is the
// app as it now is when its deploy ended since it was read: it is no longer paused and is stopped like any other.
func (s *AppDeployService) nameThePaused(projectID, appID string, by apphost.StoppedBy) (named, again *apphost.App, err error) {
	named, err = s.apps.Stop(projectID, appID, nil, by)
	if !errors.Is(err, apphost.ErrAppStatusConflict) {
		return named, nil, err
	}
	if again, err = s.lookupApp(projectID, appID); err != nil {
		return nil, nil, err
	}
	return nil, again, nil
}

// ResumeApp restores what the pause stopped and records ACTIVE once it is
// ready. A rollout that fails leaves the app FAILED; any other failure leaves
// it RESUMING, for a retry.
func (s *AppDeployService) ResumeApp(ctx context.Context, projectID, appID, actor string) (resumed *apphost.App, err error) {
	defer func() {
		if err == nil {
			s.forgetDeletionMark(projectID, appID)
		}
	}()
	if err := s.checkStart(ctx, projectID); err != nil {
		return nil, err
	}
	defer func() { err = markFailedStart(ctx, err) }()
	defer func() { s.settleLifecycle(projectID, appID, OperationResume, err) }()
	ctx = context.WithoutCancel(ctx)
	release, err := s.holdAppForLifecycle(ctx, projectID, appID, OperationResume)
	if err != nil {
		return nil, err
	}
	defer release()
	// Asked again under the lease: a suspension that stopped this app meanwhile must hold.
	if err := s.checkStart(ctx, projectID); err != nil {
		return nil, err
	}

	// The owner's own resume is refused by the route; a release's has only this.
	if err := s.refuseReleaseStart(ctx, projectID); err != nil {
		return nil, err
	}

	app, err := s.lookupApp(projectID, appID)
	if err != nil || app.Status == apphost.StatusRunning {
		return app, err
	}
	if app.LeftAloneBy(ctx) {
		return app, apphost.ErrStoppedByAnother
	}
	wait := s.rolloutWait(ctx, app.Status)
	namespace, err := s.namespaceFor(projectID)
	if err != nil {
		return nil, s.noWorkload(err)
	}
	stored := app
	app, serving, err := s.deployToResume(ctx, namespace, stored)
	if err != nil {
		return nil, err
	}
	if err := s.refuseProxyOnResume(ctx, namespace, stored, app.Name, actor); err != nil {
		return nil, err
	}
	if _, err := s.apps.Transition(projectID, appID,
		[]string{apphost.StatusStopped, apphost.StatusFailed, apphost.StatusResuming}, apphost.StatusResuming); err != nil {
		return nil, err
	}
	size, err := s.admitResume(ctx, namespace, app)
	if err != nil {
		return nil, s.putBack(projectID, appID, apphost.StatusResuming, app.Status, err, resumeRefusals...)
	}
	// A disk above the plan is lowered before the app comes back, or the resume is refused.
	// It writes the whole app, so it gets the stored one: the name its copies carry must not undo a rename.
	fitted, err := s.fitDiskToPlan(ctx, namespace, stored)
	if err != nil {
		return nil, s.putBack(projectID, appID, apphost.StatusResuming, app.Status, err, diskRefusals...)
	}
	app.Disk = fitted.Disk
	if app.Disk != nil {
		if err := s.runtime.RepointAppDisk(ctx, namespace, appID, k8s.AppDiskClaimName(appID, app.Disk.Generation)); err != nil {
			return nil, err
		}
	}
	if err := s.recordResize(app, serving, size, actor); err != nil {
		return nil, err
	}
	err = s.runtime.ResumeAppWorkload(ctx, namespace, appID, app.Name, size.tier, wait)
	switch {
	case err == nil:
		if err := s.restoreRoutes(ctx, namespace, servedApp(app, serving)); err != nil {
			return nil, err
		}
		s.clearSuspension(projectID, appID)
		return s.apps.Resumed(projectID, appID, servingID(serving))
	case errors.Is(err, k8s.ErrAppRollout):
		if _, failErr := s.apps.Transition(projectID, appID, []string{apphost.StatusResuming}, apphost.StatusFailed); failErr != nil {
			return nil, errors.Join(err, failErr)
		}
		return nil, err
	default:
		return nil, s.putBack(projectID, appID, apphost.StatusResuming, app.Status, err, k8s.ErrAppNotPaused, k8s.ErrAppNotDeployed)
	}
}

// DeleteApp tears the workload down, waits until none of its pods is left,
// removes its disk and secret values and only then forgets the app. An app
// with a disk is deleted only when confirmDeleteDisk says its data may go.
// Anything that fails leaves it DELETING, and deleting again carries on from there.
func (s *AppDeployService) DeleteApp(ctx context.Context, projectID, appID string, confirmDeleteDisk bool) (err error) {
	defer func() { s.settleLifecycle(projectID, appID, OperationDeletion, err) }()
	ctx = context.WithoutCancel(ctx)
	if !holdsLease(ctx) {
		ctx = watchLease(ctx) // the apps of its previews take leases of their own
	}
	release, err := s.holdAppForLifecycle(ctx, projectID, appID, OperationDeletion)
	if err != nil {
		return err
	}
	defer release()

	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return err
	}
	if app.Disk != nil && !confirmDeleteDisk {
		return ErrAppDiskDeleteUnconfirmed
	}
	if _, err := s.apps.Transition(projectID, appID, apphost.AllStatuses(), apphost.StatusDeleting); err != nil {
		return err
	}
	// DELETING first: a pull request that opens now finds the app going and gets no preview. A preview's app
	// refers to its parent, so the previews go before the workload; one that stays leaves the delete to retry.
	if err := s.removePreviewsOf(ctx, projectID, appID, app); err != nil {
		return err
	}
	s.cancelActive(appID)
	if err := s.deleteWorkload(ctx, projectID, appID); err != nil {
		return err
	}
	if err := s.releaseAppReferences(ctx, projectID, appID); err != nil {
		return err
	}
	return s.apps.Delete(projectID, appID)
}

func (s *AppDeployService) removePreviewsOf(ctx context.Context, projectID, appID string, app *apphost.App) error {
	if s.previews == nil || app.PreviewOf != "" {
		return nil
	}
	if err := s.previews.RemoveAllOf(ctx, projectID, appID); err != nil {
		return fmt.Errorf("remove the app's previews: %w", err)
	}
	return nil
}

// releaseAppReferences drops what outlives the workload: secret values and CORS origins.
func (s *AppDeployService) releaseAppReferences(ctx context.Context, projectID, appID string) error {
	if s.secrets != nil {
		if _, err := s.secrets.DeletePrefix(apphost.AppSecretPrefix(projectID, appID)); err != nil {
			return fmt.Errorf("delete the app's secret values: %w", err)
		}
	}
	return s.releaseAllOrigins(ctx, projectID, appID)
}

// deleteWorkload treats a project with no namespace, or one confirmed gone, as holding no workload.
func (s *AppDeployService) deleteWorkload(ctx context.Context, projectID, appID string) error {
	namespace, err := s.namespaceForTeardown(ctx, projectID)
	if errors.Is(err, errNoAppNamespace) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.runtime.DeleteAppWorkload(ctx, namespace, appID, s.stopTimeout); err != nil {
		return err
	}
	s.closeSurge(ctx, projectID, appID)
	return nil
}

func (s *AppDeployService) lookupApp(projectID, appID string) (*apphost.App, error) {
	app, err := s.apps.Get(projectID, appID)
	if err != nil {
		return nil, fmt.Errorf("look up app: %w", err)
	}
	if app == nil {
		return nil, apphost.ErrAppNotFound
	}
	return app, nil
}

func (s *AppDeployService) noWorkload(err error) error {
	if errors.Is(err, errNoAppNamespace) {
		return k8s.ErrAppNotDeployed
	}
	return err
}

// putBack returns the app to the status it had when the cluster showed there
// was nothing to do; any other failure keeps the in-progress status for a retry.
func (s *AppDeployService) putBack(projectID, appID, current, previous string, cause error, nothingToDo ...error) error {
	for _, target := range nothingToDo {
		if errors.Is(cause, target) {
			if _, err := s.apps.Transition(projectID, appID, []string{current}, previous); err != nil {
				return errors.Join(cause, err)
			}
			return cause
		}
	}
	return cause
}
