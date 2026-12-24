package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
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
// them: how each one ends is on the app. The mark goes once a resume has finished.
func (s *AppDeployService) ResumeAppsStoppedForDeletion(ctx context.Context, projectID string) error {
	marked, err := s.appsStoppedByDeletion(projectID)
	if err != nil || len(marked) == 0 {
		return err
	}
	if err := s.checkStart(ctx, projectID); err != nil {
		return err
	}
	detached := context.WithoutCancel(ctx)
	for _, app := range marked {
		appID := app.ID
		s.async(func() { s.startAgain(detached, projectID, appID) })
	}
	return nil
}

// startAgain pauses first: a stop cut part way leaves an app half paused, or reading running with no copies,
// and a resume takes neither.
func (s *AppDeployService) startAgain(ctx context.Context, projectID, appID string) {
	_, err := s.pause(ctx, projectID, appID, pausableStatuses, nil)
	if err == nil {
		_, err = s.ResumeApp(ctx, projectID, appID, "")
	}
	if err != nil {
		log.Printf("ERROR: start app %s/%s again after its project's deletion was given up: %v", projectID, appID, err)
	}
}

// ForgetAppsStoppedForDeletion drops the record of a deletion that went through.
func (s *AppDeployService) ForgetAppsStoppedForDeletion(_ context.Context, projectID string) error {
	marked, err := s.appsStoppedByDeletion(projectID)
	if err != nil {
		return err
	}
	var errs []error
	for _, app := range marked {
		errs = append(errs, s.dropDeletionMark(projectID, app.ID))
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

// forgetDeletionMark is dropDeletionMark after somebody else paused or resumed the app: from then on what it
// should do is their choice. Best effort, and nothing to say about an app that is not there.
func (s *AppDeployService) forgetDeletionMark(projectID, appID string) {
	if err := s.dropDeletionMark(projectID, appID); err != nil && !errors.Is(err, apphost.ErrAppNotFound) {
		log.Printf("app %s/%s: %v", projectID, appID, err)
	}
}
