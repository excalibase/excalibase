package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const errListProjectApps = "list the project's apps: %w"

var _ deletionAppRestorer = (*AppDeployService)(nil)

// markStoppedByDeletion records the apps that run before a deletion pauses them (EXC-1241). A later stop of
// the same deletion finds them paused and leaves the record of the first one.
func (s *AppDeployService) markStoppedByDeletion(projectID string, apps []*apphost.App) error {
	recorder, ok := s.apps.(apphost.DeletionStopRecorder)
	if !ok {
		return nil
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

// ResumeAppsStoppedForDeletion starts the apps a deletion paused, once it is given up. It does not wait for
// them: how each one ends is on the app. One refused at once keeps its mark, and the others still start.
func (s *AppDeployService) ResumeAppsStoppedForDeletion(ctx context.Context, projectID string) error {
	return s.eachStoppedByDeletion(projectID, func(app *apphost.App) error {
		if app.Status != apphost.StatusStopped && app.Status != apphost.StatusPausing {
			return nil
		}
		_, err := s.ResumeAppInBackground(ctx, projectID, app.ID, "")
		return err
	})
}

// ForgetAppsStoppedForDeletion drops the record of a deletion that went through.
func (s *AppDeployService) ForgetAppsStoppedForDeletion(_ context.Context, projectID string) error {
	return s.eachStoppedByDeletion(projectID, func(*apphost.App) error { return nil })
}

// eachStoppedByDeletion runs act on every marked app and clears the mark of those it succeeded on.
func (s *AppDeployService) eachStoppedByDeletion(projectID string, act func(*apphost.App) error) error {
	recorder, ok := s.apps.(apphost.DeletionStopRecorder)
	if !ok {
		return nil
	}
	apps, err := s.apps.List(projectID)
	if err != nil {
		return fmt.Errorf(errListProjectApps, err)
	}
	var errs []error
	for _, app := range apps {
		if !app.StoppedByDeletion {
			continue
		}
		err := act(app)
		if err == nil {
			err = recorder.RecordStoppedByDeletion(projectID, app.ID, false)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("app %s: %w", app.ID, err))
		}
	}
	return errors.Join(errs...)
}
