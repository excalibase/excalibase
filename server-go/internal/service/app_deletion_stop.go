package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const errListProjectApps = "list the project's apps: %w"

var _ deletionAppRestorer = (*AppDeployService)(nil)

// MarkAppsForDeletion records the apps that run, before a deletion stops anything of the project (EXC-1241):
// the stop scales them down before their status says so. A later stop of the same deletion finds them paused
// and leaves the record of the first one. Stops that are no deletion's record nothing.
func (s *AppDeployService) MarkAppsForDeletion(_ context.Context, projectID string) error {
	recorder, ok := s.apps.(apphost.DeletionStopRecorder)
	if !ok {
		return nil
	}
	apps, err := s.apps.List(projectID)
	if err != nil {
		return fmt.Errorf(errListProjectApps, err)
	}
	for _, app := range apps {
		if app.Status != apphost.StatusRunning {
			continue
		}
		if err := recorder.RecordStoppedByDeletion(projectID, app.ID, true); err != nil {
			return fmt.Errorf("record that app %s ran before the deletion: %w", app.ID, err)
		}
	}
	return nil
}

// ResumeAppsStoppedForDeletion starts the apps a deletion stopped, once it is given up. It does not wait for
// them: how each one ends is on the app. The mark goes once a resume has finished. An app left from an
// earlier deletion that was scheduled is its owner's to start.
func (s *AppDeployService) ResumeAppsStoppedForDeletion(ctx context.Context, projectID string) error {
	marked, err := s.appsStoppedByDeletion(projectID)
	marked = slices.DeleteFunc(marked, func(app *apphost.App) bool { return app.LeftForOwner })
	if err != nil || len(marked) == 0 {
		return err
	}
	if err := s.checkStart(ctx, projectID); err != nil {
		return err
	}
	detached := context.WithoutCancel(ctx)
	for _, app := range marked {
		appID := app.ID
		// A run of its own: the lease of the one that gave the deletion up is gone before the copies are.
		s.async(func() { s.startAgain(watchLease(detached), projectID, appID) })
	}
	return nil
}

// startAgain pauses first: a stop cut part way leaves an app half paused, or reading running with no copies,
// and a resume takes neither.
func (s *AppDeployService) startAgain(ctx context.Context, projectID, appID string) {
	_, err := s.pause(ctx, projectID, appID, apphost.StopByDeletion, pausableStatuses, nil)
	if err == nil {
		_, err = s.ResumeApp(ctx, projectID, appID, "")
	}
	if err != nil {
		log.Printf("ERROR: start app %s/%s again after its project's deletion was given up: %v", projectID, appID, err)
	}
}

// LeaveAppsToTheirOwner keeps the record of a deletion that was scheduled, so that an undone one can say which
// apps ran (EXC-1373). The platform does not start them after this.
func (s *AppDeployService) LeaveAppsToTheirOwner(_ context.Context, projectID string) error {
	recorder, ok := s.apps.(apphost.DeletionStopRecorder)
	if !ok {
		return nil
	}
	marked, err := s.appsStoppedByDeletion(projectID)
	if err != nil {
		return err
	}
	var errs []error
	for _, app := range marked {
		if err := recorder.LeaveStoppedForOwner(projectID, app.ID); err != nil {
			errs = append(errs, fmt.Errorf("keep the deletion's record of app %s: %w", app.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *AppDeployService) appsStoppedByDeletion(projectID string) ([]*apphost.App, error) {
	apps, err := s.apps.List(projectID)
	if err != nil {
		return nil, fmt.Errorf(errListProjectApps, err)
	}
	marked := make([]*apphost.App, 0, len(apps))
	for _, app := range apps {
		if app.StoppedByDeletion {
			marked = append(marked, app)
		}
	}
	return marked, nil
}

func (s *AppDeployService) dropDeletionMark(projectID, appID string) error {
	recorder, ok := s.apps.(apphost.DeletionStopRecorder)
	if !ok {
		return nil
	}
	if err := recorder.RecordStoppedByDeletion(projectID, appID, false); err != nil {
		return fmt.Errorf("drop the deletion's record of app %s: %w", appID, err)
	}
	return nil
}

// forgetDeletionMark is dropDeletionMark after somebody else paused, resumed or deployed the app: from then on what it
// should do is their choice. Best effort, and nothing to say about an app that is not there.
func (s *AppDeployService) forgetDeletionMark(projectID, appID string) {
	if err := s.dropDeletionMark(projectID, appID); err != nil && !errors.Is(err, apphost.ErrAppNotFound) {
		log.Printf("app %s/%s: %v", projectID, appID, err)
	}
}

// KeepAppPaused ends the record of a deletion on an app that is still paused (EXC-1373). It never stops one:
// the page that asks may be old, and somebody may have started the app since.
func (s *AppDeployService) KeepAppPaused(_ context.Context, projectID, appID string) (*apphost.App, error) {
	if recorder, ok := s.apps.(apphost.DeletionStopRecorder); ok {
		if err := recorder.KeepStopped(projectID, appID); err != nil {
			return nil, fmt.Errorf("end the deletion's record of app %s: %w", appID, err)
		}
	}
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return nil, err
	}
	if app.Status != apphost.StatusStopped {
		return nil, domain.Refuse(apphost.ErrAppStatusConflict, "it is %s now and was left as it is", app.Status)
	}
	return app, nil
}

// endLeftRecord ends the record of a scheduled deletion on an app that is deployed again or stopped for a reason
// of its own. The record of a deletion still under way stays: that one can be given up.
func (s *AppDeployService) endLeftRecord(app *apphost.App) {
	if app.LeftForOwner {
		s.forgetDeletionMark(app.ProjectID, app.ID)
	}
}

// createDeploy records a deploy of the app; an app that is deployed again is not the undone deletion's any more.
func (s *AppDeployService) createDeploy(app *apphost.App, deploy *apphost.Deploy) error {
	if err := s.deploys.Create(deploy); err != nil {
		return err
	}
	s.endLeftRecord(app)
	return nil
}
