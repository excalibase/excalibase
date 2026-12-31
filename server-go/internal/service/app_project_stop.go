package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// StopProjectWorkloads is what a project deletion does to what the project
// serves besides its database (EXC-567): every app route and custom domain
// is withdrawn at once, then each app that was serving is paused and waited
// on until none of its pods is left. The function runtime is stopped with
// them. The project's previews are removed after, so one that stays never keeps the rest serving. Disks,
// variables and domain records stay for a cancelled deletion.
func (s *AppDeployService) StopProjectWorkloads(ctx context.Context, projectID string) error {
	return s.stopWorkloads(ctx, projectID, apphost.StopByDeletion)
}

// SuspendProjectWorkloads is StopProjectWorkloads for a suspension: its release starts the apps again.
func (s *AppDeployService) SuspendProjectWorkloads(ctx context.Context, projectID string) error {
	return s.stopWorkloads(ctx, projectID, apphost.StopBySuspension)
}

func (s *AppDeployService) stopWorkloads(ctx context.Context, projectID string, by apphost.StoppedBy) error {
	stopErr := s.stopServing(ctx, projectID, by)
	// The previews go whatever happened above, and the stop fails if either part did, so it is retried whole.
	if s.previews == nil {
		return stopErr
	}
	if err := s.previews.RemoveAllInProject(ctx, projectID); err != nil {
		return errors.Join(stopErr, fmt.Errorf("remove the project's previews: %w", err))
	}
	return stopErr
}

func (s *AppDeployService) stopServing(ctx context.Context, projectID string, by apphost.StoppedBy) error {
	namespace, err := s.namespaceForTeardown(ctx, projectID)
	if errors.Is(err, errNoAppNamespace) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.runtime.WithdrawProjectWorkloads(ctx, namespace, k8s.WithdrawOptions{AppRoutes: s.appRoutes}); err != nil {
		return fmt.Errorf("withdraw the project's apps: %w", err)
	}
	apps, err := s.apps.List(projectID)
	if err != nil {
		return fmt.Errorf(errListProjectApps, err)
	}
	return s.pauseServing(ctx, projectID, namespace, apps, by)
}

// SetAppRoutes says whether app hosting is on: only then are there app routes
// to withdraw, and only then is provisioning allowed to read them.
func (s *AppDeployService) SetAppRoutes(managed bool) { s.appRoutes = managed }

// pauseServing pauses every app, or waits for the pods of one PauseApp does
// not take, all at once so a project with many apps stops within one drain period.
func (s *AppDeployService) pauseServing(ctx context.Context, projectID, namespace string, apps []*apphost.App, by apphost.StoppedBy) error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, app := range apps {
		wg.Add(1)
		go func(appID, status string) {
			defer wg.Done()
			var err error
			if mayHavePods(status) {
				_, err = s.pause(ctx, projectID, appID, by, pausableStatuses, nil)
			} else {
				// Not ACTIVE yet (a first rollout) or already stopped: the
				// withdrawal scaled it to zero; wait for any pods it still has.
				s.closeSurge(ctx, projectID, appID)
				err = s.runtime.WaitForAppPodsGone(ctx, namespace, appID, s.stopTimeout)
			}
			if err != nil && !errors.Is(err, k8s.ErrAppNotDeployed) {
				mu.Lock()
				errs = append(errs, fmt.Errorf("pause app %s: %w", appID, err))
				mu.Unlock()
			}
		}(app.ID, app.Status)
	}
	wg.Wait()
	return errors.Join(errs...)
}

// mayHavePods lists the statuses PauseApp stops and records STOPPED.
func mayHavePods(status string) bool {
	return status == apphost.StatusRunning || status == apphost.StatusFailed || status == apphost.StatusPausing
}

// RestartFunctionRuntime brings back the function runtime a project deletion stopped.
func (s *AppDeployService) RestartFunctionRuntime(ctx context.Context, projectID string) error {
	namespace, err := s.namespaceFor(projectID)
	if errors.Is(err, errNoAppNamespace) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.runtime.RestartFunctionRuntime(ctx, namespace)
}

// restoreRoutes serves a resumed app at its URL and custom domains again,
// which a project deletion took away. The app given is the one its copies run (servedApp),
// as a deploy routes it: a redeploy of an older config may differ from the record.
func (s *AppDeployService) restoreRoutes(ctx context.Context, namespace string, app *apphost.App) error {
	if err := s.runtime.RestoreAppRoute(ctx, namespace, app, s.routeOptions(ctx, app.ProjectID)); err != nil {
		return fmt.Errorf("restore the app's route: %w", err)
	}
	if s.domainSync == nil {
		return nil
	}
	if err := s.domainSync(ctx, namespace, app); err != nil {
		return fmt.Errorf(errRouteDomains, err)
	}
	return nil
}

// servedApp is the app as its running version was deployed.
func servedApp(app *apphost.App, serving *apphost.Deploy) *apphost.App {
	if serving == nil {
		return app
	}
	served := serving.Config.ToAppOf(app, app.Name)
	served.Disk = app.Disk
	return served
}

// ErrServingUnread refuses a resume while nothing says which version its copies are.
var ErrServingUnread = errors.New("which version of the app would start could not be read, so it was not started; try again in a minute")

const historyUnread = "read the app's deploy history: %w"

// servingDeploy is the deploy the app's copies run, as the workload itself names it: the newest entry may be a deploy
// that failed and left the earlier copies, or a canary. A workload that names no deploy of the history runs the last
// one that succeeded. Nil for an app of which no deploy ever succeeded.
func (s *AppDeployService) servingDeploy(ctx context.Context, namespace string, app *apphost.App) (*apphost.Deploy, error) {
	id, err := s.runtime.LiveAppDeploy(ctx, namespace, app)
	if err != nil {
		return nil, fmt.Errorf(wrappedPair, ErrServingUnread, err)
	}
	var deploy *apphost.Deploy
	if id != "" {
		deploy, err = s.deploys.Get(app.ProjectID, app.ID, id)
	}
	if err == nil && deploy == nil {
		log.Printf("app %s/%s: its workload names deploy %q, which its history does not hold; its last good deploy is taken for it", app.ProjectID, app.ID, id)
		deploy, err = s.lastSucceededDeploy(app)
	}
	if err == nil && deploy == nil {
		// No deploy in the recent history: an older one, or a resize, which keeps the settings of the deploy it resized.
		deploy, err = s.deploys.GetLastSucceeded(app.ProjectID, app.ID)
	}
	if err != nil {
		return nil, fmt.Errorf(historyUnread, err)
	}
	return deploy, nil
}
