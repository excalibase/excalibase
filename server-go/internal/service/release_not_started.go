package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

type notStartedApps interface {
	apphost.NotStartedRecorder
	Get(projectID, id string) (*apphost.App, error)
}

const (
	// toldAgainAfter: a release tries for longer than this before it gives an app up again.
	toldAgainAfter = 23 * time.Hour
	// tellingEnds is when a server that began to tell the owners and never said how it went is taken for dead. The
	// mail itself ends within adminMailTimeout, and a dead server's account is not taken over sooner.
	tellingEnds = time.Minute
)

// NotStartedNotice tells an app's owners once that a release gave it up, and notes on the app that they know, so the
// crash guard does not write to them about the same crash. A mail that did not go out is logged and not noted.
type NotStartedNotice struct {
	Apps    notStartedApps
	Project func(projectID string) (*domain.DatabaseInstance, error)
	Mail    *CrashStopMail // nil without a mail sender
}

func (n NotStartedNotice) Tell(ctx context.Context, projectID, appID string, refused bool) {
	if n.Mail == nil {
		return
	}
	untold := func(why string, err error) {
		log.Printf("ERROR: release: app %s/%s was given up and its owners are not told: %s: %v", projectID, appID, why, err)
	}
	app, err := n.Apps.Get(projectID, appID)
	if err != nil || app == nil {
		untold("read the app", err)
		return
	}
	inst, err := n.Project(projectID)
	if err != nil || inst == nil {
		untold("read the project", err)
		return
	}
	if domain.IsDeletionStatus(inst.Status) || inst.Status == string(domain.StatusPendingDeletion) {
		return // its owner is deleting it: nobody waits for the app
	}
	now := time.Now().UTC()
	mine, err := n.Apps.ClaimNotStarted(projectID, appID, now, now.Add(-toldAgainAfter), now.Add(-tellingEnds))
	if err != nil {
		untold("note it", err)
		return
	}
	if !mine {
		return // they know, or another server is telling them
	}
	told := n.Mail.AppNotStarted(ctx, inst, app, refused)
	if err := n.Apps.EndNotStarted(projectID, appID, told); err != nil {
		log.Printf("release: note whether the owners of app %s/%s know (%v): %v", projectID, appID, told, err)
	}
}

// ownersKnow says whether a release told the app's owners lately that it does not start.
func ownersKnow(app *apphost.App, now time.Time) bool {
	known := app.Suspension
	return known != nil && known.Kind == apphost.SuspensionNotStarted && now.Sub(known.At) < toldAgainAfter
}
