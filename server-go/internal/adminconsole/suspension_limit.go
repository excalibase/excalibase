package adminconsole

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"
)

// stopLimit is how long a suspension waits for one stop. A healthy stop of an app can take 3 minutes
// to get its turn and 3 more for its pods to go, so only a stop that is stuck reaches it.
const stopLimit = 7 * time.Minute

var errStillStopping = errors.New("the stop did not end in time")

// within runs one stop and waits for it at most stopLimit, also when the stop does not look at its context,
// as an app's lifecycle does not. What did not end is reported, and the suspension goes on with the rest.
// An account released meanwhile is not stopped; reopen, when set, undoes a stop that ended after the release.
func (s *SuspensionService) within(ctx context.Context, userID string, stop, reopen func(context.Context) error) error {
	if s.released(ctx, userID) {
		return errReleased
	}
	ctx, cancel := context.WithTimeout(ctx, stopLimit)
	defer cancel()
	done, landed := make(chan error, 1), make(chan struct{})
	go s.noteUnderWay(ctx, userID, landed)
	go func() {
		// Outside the request's goroutine a panic would end the server, not just this request.
		defer func() {
			if crash := recover(); crash != nil {
				log.Printf("ERROR: suspension: a stop crashed: %v", crash)
				done <- fmt.Errorf("the stop crashed: %v", crash)
			}
		}()
		err := func() error { defer close(landed); return stop(ctx) }()
		// Noted again once it has landed: a release may have been finished and forgotten while it was on its way.
		s.noteLate(ctx, userID, s.store.NoteStop)
		if reopen != nil && s.released(ctx, userID) {
			err = s.openAgain(ctx, userID, stop, reopen)
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if reopen != nil && s.released(ctx, userID) {
			return fmt.Errorf("%w; a stop still under way is undone when it ends", errReleased)
		}
		return fmt.Errorf("%w (%s) and may still be under way", errStillStopping, stopLimit)
	}
}

func (s *SuspensionService) stopApp(ctx context.Context, userID, projectID, appID string, reopen func(context.Context) error) error {
	return s.within(ctx, userID, func(ctx context.Context) error {
		_, err := s.apps.StopApp(ctx, projectID, appID)
		return err
	}, reopen)
}

// noteUnderWay keeps a released account noted while a stop that does not end is under way: it may land long after
// SettleAfter, on a server that dies at that moment.
func (s *SuspensionService) noteUnderWay(ctx context.Context, userID string, landed <-chan struct{}) {
	again := time.NewTicker(stopLimit / 2)
	defer again.Stop()
	for {
		select {
		case <-landed:
			return
		case <-again.C:
			s.noteLate(ctx, userID, s.store.NoteStop)
		}
	}
}
