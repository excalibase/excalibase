package adminconsole

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// A suspension goes on after the admin's request, so the account may be released while it runs. It then stops
// nothing more, and what a stop closes after the release is opened again.

// askLimit bounds one question about the account, so a database that hangs does not use up a stop's own time.
const askLimit = 10 * time.Second

var errReleased = errors.New("not stopped: the account was released meanwhile")

// standing says whether the account is suspended now; known is false when that cannot be read. An account that
// cannot be read, or is gone, is stopped all the same: a suspend and release reverses a stop, nothing undoes abuse.
func (s *SuspensionService) standing(ctx context.Context, userID string) (suspended, known bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), askLimit)
	defer cancel()
	user, err := s.store.FindUser(ctx, userID)
	if err != nil {
		log.Printf("ERROR: suspension: read whether %s is still suspended: %v", userID, err)
		return false, false
	}
	if user == nil {
		return false, false
	}
	return user.Suspended, true
}

func (s *SuspensionService) released(ctx context.Context, userID string) bool {
	suspended, known := s.standing(ctx, userID)
	return known && !suspended
}

// openAgain undoes a stop that ended on a released account. A suspension made while it did so is stopped again,
// whatever the reopen managed: that suspension may also be what refused it. That stop asks about a release too.
func (s *SuspensionService) openAgain(ctx context.Context, userID string, stop, reopen func(context.Context) error) error {
	opening, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopLimit)
	defer cancel()
	err := reopen(opening)
	if suspended, known := s.standing(ctx, userID); known && suspended {
		s.noteLate(ctx, userID, s.store.NoteOpening)
		return s.within(opening, userID, stop, reopen)
	}
	if err != nil {
		log.Printf("ERROR: suspension: open again what %s had stopped after its release: %v", userID, err)
		return fmt.Errorf("the account was released meanwhile and what was stopped could not be started again: %w", err)
	}
	return errReleased
}

// startAgain is the unsuspend's restart of one app, also when the stop left it half stopped. The release may
// already have dropped the app's row, so it is written again first: a start that fails is then repeated by
// unsuspending again. A row that cannot be written does not keep the app from starting.
func (s *SuspensionService) startAgain(ctx context.Context, actor Actor, userID string, app SuspendedApp) error {
	recordErr := s.store.RecordSuspendedApps(ctx, userID, []SuspendedApp{app})
	held, err := s.heldForCredit(ctx, app)
	if err == nil && !held {
		err = s.startOwed(ctx, actor, userID, app)
	}
	if errors.Is(err, apphost.ErrProjectNotServable) {
		return nil
	}
	if err != nil && !owedNothing(err) {
		return errors.Join(err, recordErr)
	}
	return s.store.ForgetSuspendedApp(ctx, userID, app.ProjectID, app.AppID)
}

// resume starts an app; one left half stopped is stopped to the end first, since a resume refuses it.
func (s *SuspensionService) resume(ctx context.Context, actor Actor, app SuspendedApp) error {
	ctx = apphost.ForRelease(ctx)
	_, err := s.apps.ResumeApp(ctx, app.ProjectID, app.AppID, actor.ID)
	if !errors.Is(err, apphost.ErrAppStatusConflict) {
		return err
	}
	stopped, err := s.apps.StopApp(ctx, app.ProjectID, app.AppID)
	if err != nil {
		return err
	}
	if stopped != nil && stopped.Status == apphost.StatusCreated {
		return apphost.ErrNothingToStart
	}
	_, err = s.apps.ResumeApp(ctx, app.ProjectID, app.AppID, actor.ID)
	return err
}

// stopOwed stops an app a release has to start again. Its row is written again once the stop has landed: a release
// that ran while the stop was on its way found the app running and dropped the row.
func (s *SuspensionService) stopOwed(ctx context.Context, actor Actor, userID string, app SuspendedApp) error {
	return s.within(ctx, userID, func(ctx context.Context) error {
		if _, err := s.apps.StopApp(ctx, app.ProjectID, app.AppID); err != nil {
			return err
		}
		if err := s.store.RecordSuspendedApps(ctx, userID, []SuspendedApp{app}); err != nil {
			return fmt.Errorf("stopped, but not noted to be started again, resume it after the release: %w", err)
		}
		return nil
	}, func(ctx context.Context) error { return s.startAgain(ctx, actor, userID, app) })
}

// closeStep stops one project's step, which may pause the apps in it: their rows are written again once it has
// landed, as in stopOwed, and they are started again with the step if the account was released meanwhile.
func (s *SuspensionService) closeStep(ctx context.Context, actor Actor, userID, projectID string, step ServingStep, apps []SuspendedApp) error {
	mine := slices.DeleteFunc(slices.Clone(apps), func(app SuspendedApp) bool { return app.ProjectID != projectID })
	return s.within(ctx, userID, func(ctx context.Context) error {
		stopErr := step.Stop(ctx, projectID)
		if err := s.store.RecordSuspendedApps(ctx, userID, mine); err != nil {
			return errors.Join(stopErr, fmt.Errorf("apps not noted to be started again, resume them after the release: %w", err))
		}
		return stopErr
	}, func(ctx context.Context) error { return s.restore(ctx, actor, userID, projectID, step, mine) })
}

// openStep opens one project's step for a release. A suspension made while it did so closes it again, through
// closeStep, so that a release of that one opens it once more. ctx must not carry the admin's override: an app
// started from here has to be refused while the account is suspended.
func (s *SuspensionService) openStep(ctx context.Context, actor Actor, userID, projectID string, step ServingStep) error {
	err := step.Restore(orgguard.WithPlatformOverride(ctx), projectID)
	suspended, known := s.standing(ctx, userID)
	if !known {
		return errors.Join(err, errors.New("opened, but whether the account was suspended again meanwhile could not be read: check the account"))
	}
	if !suspended {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	s.noteLate(ctx, userID, s.store.NoteOpening)
	apps, listErr := s.owedApps(ctx, userID)
	closed := s.closeStep(ctx, actor, userID, projectID, step, apps)
	if errors.Is(closed, errReleased) {
		closed = nil
	}
	return errors.Join(listErr, closed)
}

// owedApps are the apps a release of a suspended account has to start: those with a row, and those still running,
// which the new suspension may not have recorded yet. What could be read is returned also with an error.
func (s *SuspensionService) owedApps(ctx context.Context, userID string) ([]SuspendedApp, error) {
	ctx, cancel := context.WithTimeout(ctx, stopLimit)
	defer cancel()
	owned, ownedErr := s.store.OwnedApps(ctx, userID)
	running := appsThatMayRun(owned)
	recordErr := s.store.RecordSuspendedApps(ctx, userID, running)
	apps, rowsErr := s.store.SuspendedApps(ctx, userID)
	for _, app := range running {
		if !includes(apps, app.ProjectID, app.AppID) {
			apps = append(apps, app)
		}
	}
	return apps, errors.Join(ownedErr, recordErr, rowsErr)
}

// restore undoes one project's step. The step may have stopped apps itself, so the project's are started again.
func (s *SuspensionService) restore(ctx context.Context, actor Actor, userID, projectID string, step ServingStep, apps []SuspendedApp) error {
	failed := []error{step.Restore(orgguard.WithPlatformOverride(ctx), projectID)}
	for _, app := range apps {
		if app.ProjectID != projectID {
			continue
		}
		if err := s.startAgain(ctx, actor, userID, app); err != nil {
			failed = append(failed, fmt.Errorf("start %s: %w", app.AppName, err))
		}
	}
	return errors.Join(failed...)
}
