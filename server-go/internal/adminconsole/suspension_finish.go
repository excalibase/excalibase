package adminconsole

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A suspension or a release is a list of steps in one server's memory. The store names every account whose steps
// may be unfinished, and a regular pass brings each to what its standing asks for.

const (
	// FinishQuiet leaves an account alone while a request is likely still working on it.
	FinishQuiet = 2 * time.Minute
	// SettleAfter is how long after the last stop a release is forgotten: none begun before it can still land.
	SettleAfter = stopLimit + time.Minute
	// startLimit is how long a release waits for one app to start: its turn, then its rollout.
	startLimit = 14 * time.Minute
	// closeAtOnce and openAtOnce bound the suspended and the released accounts one server works on at the same time.
	closeAtOnce, openAtOnce = 8, 3
	// finisherActor is who the pass stops and resumes as.
	finisherActor = "system:suspension"
	// restoreVerb names the opening direction in logs and announcements.
	restoreVerb = "restore"
)

// UseQueue takes the accounts to finish from the shared table, as owner. Each direction claims under a name of its
// own: a failed claim is given back by its name alone.
func (s *SuspensionService) UseQueue(due storage.DueWorkStore, owner string) {
	lane := func(kind string, atOnce int) *duework.Dispatcher {
		return duework.New(duework.Config{Store: due, Owner: owner + "/" + kind, Concurrency: atOnce, Handlers: map[string]duework.Handler{kind: accountWork{s}}})
	}
	s.closing, s.opening = lane(storage.DueAccountClose, closeAtOnce), lane(storage.DueAccountOpen, openAtOnce)
}

// RunQueue finishes accounts until the context ends.
func (s *SuspensionService) RunQueue(ctx context.Context, every time.Duration) {
	go s.closing.Run(ctx, every)
	s.opening.Run(ctx, every)
}

// FinishUnsettled starts what is due now and returns at once.
func (s *SuspensionService) FinishUnsettled(ctx context.Context) {
	s.closing.Dispatch(ctx)
	s.opening.Dispatch(ctx)
}

// startsOwed is a release that lacks nothing but starts to make again, the first of them in that time.
type startsOwed time.Duration

func (s startsOwed) Error() string {
	return fmt.Sprintf("some apps did not start, see the lines above; tried again in %s", time.Duration(s).Round(time.Second))
}

type accountWork struct{ s *SuspensionService }

// Handle brings one account to what its standing asks. A row made for the other standing does nothing itself.
func (h accountWork) Handle(ctx context.Context, work storage.DueWork) duework.Outcome {
	userID := work.ProjectID
	user, err := h.s.store.FindUser(ctx, userID)
	if err != nil {
		return duework.Outcome{Err: err}
	}
	if user != nil && user.Suspended != (work.Kind == storage.DueAccountClose) {
		err = h.s.store.HandOver(ctx, userID)
	} else if user != nil {
		err = h.s.fit(ctx, userID, user.Suspended)
	}
	if owed := startsOwed(0); errors.As(err, &owed) {
		log.Printf("suspension pass: %s: %v", userID, err)
		return duework.Outcome{Next: h.s.now().Add(time.Duration(owed))}
	}
	if err != nil {
		log.Printf("ERROR: suspension pass: %s is not finished, tried again: %v", userID, err)
		return duework.Outcome{Err: err}
	}
	done, again, err := h.s.store.FinishWork(ctx, work.Kind, userID, work.Owner)
	return duework.Outcome{Settled: done, Next: again, Err: err}
}

func (s *SuspensionService) fit(ctx context.Context, userID string, suspended bool) error {
	actor := Actor{ID: finisherActor}
	var result *Result
	var err error
	if suspended {
		result, err = s.closeAll(ctx, actor, userID, "")
	} else {
		// Not announced again: the engine closes every live connection of a project at each announcement, and forgets a
		// refusal by itself within a minute. The click has told it.
		result, err = s.openAll(ctx, actor, userID, nil)
	}
	if err != nil {
		return err
	}
	if len(result.AppsFailed)+len(result.ServingFailed) > result.startsFailed {
		return errors.New("some apps or services could not be stopped or started, see the lines above")
	}
	if suspended {
		return nil
	}
	return s.stillOwed(ctx, userID, result)
}

// stillOwed is nil when every app is up or given up, else when the next start is due.
func (s *SuspensionService) stillOwed(ctx context.Context, userID string, result *Result) error {
	if result.startsFailed+result.startsWait == 0 {
		return nil
	}
	apps, err := s.store.SuspendedApps(ctx, userID)
	if err != nil {
		return errListStopped(err)
	}
	next := lastGap
	for _, app := range apps {
		if app.Rest > 0 {
			next = min(next, app.Rest)
		}
	}
	if !slices.ContainsFunc(apps, func(app SuspendedApp) bool { return app.Rest > 0 }) {
		return nil
	}
	return startsOwed(next)
}

// noteLate records a step that landed after a newer click asked for the opposite, so the pass looks at the account
// even if this server dies or cannot undo the step. A note that cannot be written never keeps a step from being undone.
func (s *SuspensionService) noteLate(ctx context.Context, userID string, note func(context.Context, string) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), askLimit)
	defer cancel()
	if err := note(ctx, userID); err != nil {
		log.Printf("ERROR: suspension: note a late step of %s: %v", userID, err)
	}
}

// startOwed is start, waited for at most startLimit, also when the start does not look at its context. One that
// ends later is found by the next pass.
func (s *SuspensionService) startOwed(ctx context.Context, actor Actor, userID string, app SuspendedApp) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if crash := recover(); crash != nil {
				log.Printf("ERROR: suspension: a start crashed: %v", crash)
				done <- fmt.Errorf("the start crashed: %v", crash)
			}
		}()
		done <- s.start(context.WithoutCancel(ctx), actor, userID, app)
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(startLimit):
		return fmt.Errorf("the start did not end in time (%s) and may still be under way", startLimit)
	}
}

// start starts an app a release owes. An app that is gone is owed nothing; one somebody else stopped is
// ErrStoppedByAnother, read under the app's own lease.
func (s *SuspensionService) start(ctx context.Context, actor Actor, userID string, app SuspendedApp) error {
	err := s.resume(ctx, actor, app)
	if errors.Is(err, apphost.ErrAppNotFound) {
		return nil
	}
	if !errors.Is(err, apphost.ErrStartFailed) {
		return err
	}
	refused := errors.Is(err, apphost.ErrStartRefused)
	// The owners are told before the last start is counted: a server that dies between the two tells them again.
	last := app.lastStart(refused) && s.released(ctx, userID)
	if last {
		s.tellNotStarted(ctx, app, refused)
	}
	givenUp, countErr := s.store.CountFailedStart(ctx, userID, app.ProjectID, app.AppID, refused)
	if givenUp {
		log.Printf("ERROR: suspension: %s of %s is not started again by itself; a click on release or its owner starts it", app.AppID, userID)
		if !last {
			s.tellNotStarted(ctx, app, refused)
		}
	}
	if countErr != nil {
		// Not marked as counted: what is not written down is made again soon and never taken as done.
		return fmt.Errorf("%v; count it: %w", err, countErr)
	}
	return err
}

// owedNothing says that a start was not made and none will be: somebody else stopped the app, or it was never deployed.
func owedNothing(err error) bool {
	return errors.Is(err, apphost.ErrStoppedByAnother) || errors.Is(err, apphost.ErrNothingToStart)
}

// lastStart says whether one more failed start is the one after which the app is given up.
func (a SuspendedApp) lastStart(refused bool) bool {
	refusals := a.Refused
	if refused {
		refusals++
	}
	_, owed := NextStart(a.Failed+1, refusals)
	return !owed
}

// SetNotStarted wires what tells an app's owners that a release gave it up.
func (s *SuspensionService) SetNotStarted(tell func(ctx context.Context, projectID, appID string, refused bool)) {
	s.notStarted = tell
}

func (s *SuspensionService) tellNotStarted(ctx context.Context, app SuspendedApp, refused bool) {
	if s.notStarted != nil {
		s.notStarted(ctx, app.ProjectID, app.AppID, refused)
	}
}

// openAll restores what the account's projects serve and starts the apps the suspension stopped. Each
// restore ends within stopLimit, so none lands after a newer suspension's row is gone.
func (s *SuspensionService) openAll(ctx context.Context, actor Actor, userID string, announceFailed []ServingFailure) (*Result, error) {
	stopped, err := s.store.SuspendedApps(ctx, userID)
	if err != nil {
		return nil, errListStopped(err)
	}
	result := &Result{UserID: userID, Status: StatusActive, AppsStopped: []SuspendedApp{}, AppsRestored: []SuspendedApp{}, AppsFailed: []AppFailure{}}
	// The admin lifting a suspension may serve the account's projects at once,
	// before the guard's short cache has seen the unsuspend.
	restoreCtx := orgguard.WithPlatformOverride(ctx)
	result.ServingFailed = append(announceFailed, s.runSteps(restoreCtx, userID, restoreVerb, func(step ServingStep, projectID string) error {
		bounded, cancel := context.WithTimeout(ctx, stopLimit)
		defer cancel()
		return s.openStep(bounded, actor, userID, projectID, step)
	})...)
	for _, app := range stopped {
		if app.Rest > 0 {
			result.startsWait++
			continue
		}
		if err := s.openApp(ctx, actor, userID, app, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}
