package service

import (
	"context"
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// StartStopFinisher ends the stops of apps a stopped server left half done (EXC-1622, EXC-1628), as InterruptedWork does for
// databases. It runs on every server: the app's lease keeps out a stop that is alive and lets one server work.
func (s *AppDeployService) StartStopFinisher(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	go every(ctx, func() { s.FinishCutOffStops(ctx) })
	return cancel
}

// FinishCutOffStops looks once at every app that is pausing, the one written longest ago first.
func (s *AppDeployService) FinishCutOffStops(ctx context.Context) {
	lister, ok := s.apps.(apphost.PausingLister)
	if !ok {
		return
	}
	apps, err := lister.ListPausing()
	if err != nil {
		log.Printf("cut-off app stops: %v", err)
		return
	}
	for _, app := range apps {
		if ctx.Err() != nil {
			return
		}
		if err := s.finishStop(ctx, app.ProjectID, app.ID); err != nil {
			log.Printf("cut-off app stops: app %s/%s: %v", app.ProjectID, app.ID, err)
		}
	}
}

// finishStop ends the stop in the name of whoever began it, so that only they start the app again.
func (s *AppDeployService) finishStop(ctx context.Context, projectID, appID string) error {
	ctx = watchLease(ctx)
	release, err := s.holdApp(ctx, projectID, appID, OperationPause)
	if errors.Is(err, ErrProjectOperationRunning) || errors.Is(err, storage.ErrPoolBusy) {
		return nil // somebody is at it, or the places are needed for people
	}
	if err != nil {
		return err
	}
	defer release()
	app, err := s.lookupApp(projectID, appID)
	if errors.Is(err, apphost.ErrAppNotFound) || err == nil && app.Status != apphost.StatusPausing {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = s.namespaceForTeardown(ctx, projectID); err == nil {
		_, err = s.stopHeld(ctx, app, app.StoppedBy, []string{apphost.StatusPausing})
	}
	if errors.Is(err, errNoAppNamespace) || errors.Is(err, k8s.ErrAppNotDeployed) {
		_, err = s.stoppedWithoutWorkload(projectID, appID)
	}
	s.settleLifecycle(projectID, appID, OperationPause, err)
	return err
}
