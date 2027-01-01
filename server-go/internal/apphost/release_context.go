package apphost

import (
	"context"
	"errors"
	"fmt"
)

// ErrProjectNotServable refuses a release's start in a project that is being deleted.
var ErrProjectNotServable = errors.New("not started: the project is being deleted")

// ErrProjectNotYet is "later", not "never": a restore, an upgrade or a pause is under way, and what a release opens is tried again.
var ErrProjectNotYet = errors.New("not opened yet: the project is being restored or changed; it opens by itself afterwards")

// ErrStartFailed marks a release's start that was made and came to nothing: the app's rollout failed, or the start was
// refused. "Later" and a cluster that does not answer are not marked.
var ErrStartFailed = errors.New("the app did not start")

// ErrNothingToStart is a release's start of an app that has no workload, as one never deployed: only a deploy starts it.
var ErrNothingToStart = errors.New("not started: the app was never deployed")

// ErrStartRefused is an ErrStartFailed that only a change of the plan or of the disk ends.
var ErrStartRefused = fmt.Errorf("%w: the plan or the disk is too small", ErrStartFailed)

type releaseKey struct{}

// ForRelease marks a resume as the lifting of a suspension, not the owner starting the app.
func ForRelease(ctx context.Context) context.Context {
	return context.WithValue(ctx, releaseKey{}, true)
}

// IsForRelease says whether ForRelease marked the context.
func IsForRelease(ctx context.Context) bool {
	marked, _ := ctx.Value(releaseKey{}).(bool)
	return marked
}

type creditKey struct{}

// ForCredit marks a resume as credit starting again what it stopped. It is a release like a suspension's, of other apps.
func ForCredit(ctx context.Context) context.Context {
	return context.WithValue(ForRelease(ctx), creditKey{}, true)
}

// LeftAloneBy says that the start the context marks must not start the app: somebody else stopped it. An owner's own
// start is held back by nothing.
func (a *App) LeftAloneBy(ctx context.Context) bool {
	if credit, _ := ctx.Value(creditKey{}).(bool); credit {
		return (a.Status == StatusStopped || a.Status == StatusPausing) && a.StoppedBy != "" && a.StoppedBy != StopByCredit
	}
	return IsForRelease(ctx) && a.LeftAlone()
}
