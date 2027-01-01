package apphost

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Store is the persistence contract for customer applications.
var (
	// ErrAppNotFound is returned by writes that name an app the project does
	// not hold. Reads report absence as a nil app instead, so a caller never
	// has to tell "gone" from "failed" by parsing an error.
	ErrAppNotFound = errors.New("app not found")
	// ErrAppLimitReached is returned, as an AppLimitError, when the project
	// already holds as many apps as its plan allows. It is decided inside the
	// writing transaction, never by a read the caller made first.
	ErrAppLimitReached = errors.New("the project holds as many apps as its plan allows")
	// ErrAppNameTaken is returned when the project already holds an app of
	// that name. Names are unique per project only.
	ErrAppNameTaken = errors.New("app name already used in this project")
	// ErrAppVersionConflict is returned when an update states a version the
	// stored app has moved past. Two developers editing the same app then
	// find out, instead of one of the two changes disappearing.
	ErrAppVersionConflict = errors.New("app was changed by someone else")
	// ErrAppStatusConflict is returned when the app is not in a status the
	// requested lifecycle step may start from.
	ErrAppStatusConflict = errors.New("the app is not in a state that allows this")
	// ErrAppBusy is returned when a pause, resume or deletion owns the app.
	// ErrProjectLeaving refuses an app created under a database that is scheduled for deletion or being deleted.
	ErrProjectLeaving = errors.New("the project is being deleted, so it takes no new apps")

	ErrAppBusy = errors.New("the app is being paused, resumed or deleted")
)

// Store persists apps. Every method is scoped by project id: an app is only
// ever reachable through the project that owns it, so a caller holding one
// project's id can never read or write another's row.
type Store interface {
	// Create stores a new app, refusing when the project already holds
	// maxApps apps (its plan's limit, EXC-524) or the name is already used.
	Create(app *App, maxApps int) error
	// Get returns nil (no error) when the project holds no such app.
	Get(projectID, id string) (*App, error)
	// List returns every app of the project, previews included (empty slice, not nil, when none).
	List(projectID string) ([]*App, error)
	// ListOwn returns the apps a person made: List without the previews. What a person is shown or counted by.
	ListOwn(projectID string) ([]*App, error)
	// Update replaces the stored record and bumps its version. expectedVersion
	// is the version the caller read: the write applies only while the stored
	// row still holds it, and otherwise reports ErrAppVersionConflict without
	// writing. Reports ErrAppNotFound when the project holds no such app.
	// The stored status is kept: only a finished deploy or a lifecycle
	// transition moves it. Refused with ErrAppBusy while the app is deleting.
	Update(app *App, expectedVersion int) error
	// Transition moves the status to `to` only from one of `from`, and
	// ends any unfinished deploy in the same write, so a rollout still
	// being watched can no longer speak for the app.
	Transition(projectID, id string, from []string, to string) (*App, error)
	// Stop is Transition to StatusPausing and writes who asks for it in the same write. A stop already begun or done
	// keeps its name, but the owner's always counts: on a paused app that is not in from, it writes only the name.
	Stop(projectID, id string, from []string, by StoppedBy) (*App, error)
	// Resumed is the end of a start: RESUMING becomes RUNNING, and the deploy whose copies came up, when serving names
	// one, is recorded as the one that succeeded, in the same write. A pause or a failure may have ended it before.
	Resumed(projectID, id, serving string) (*App, error)
	// Delete removes the app and its deploy history, only once its status is
	// StatusDeleting: the row outlives the workload, never the other way round.
	Delete(projectID, id string) error
	// RecordLifecycleFailure records why the last pause, resume or deletion
	// did not complete, or clears it with nil. Reports ErrAppNotFound when
	// the project holds no such app.
	RecordLifecycleFailure(projectID, id string, failure *LifecycleFailure) error
}

// ErrPreviewAppPath is a preview app made through the ordinary create, or an ordinary app through the preview one.
var ErrPreviewAppPath = errors.New("a preview app is made only by the preview path")

// ErrPreviewsRemain is a parent app that cannot be forgotten while an app that runs a preview of it exists.
var ErrPreviewsRemain = errors.New("the app still has previews running")

// ErrPreviewParentGone is a preview app whose parent is not there, or is being deleted.
var ErrPreviewParentGone = errors.New("the app a preview belongs to is gone or being deleted")

// PreviewCreator makes the hidden app that runs a pull request's preview (EXC-660).
type PreviewCreator interface {
	// CreatePreview stores app, which names its parent in PreviewOf. It takes no slot of the app cap and is
	// admitted by the plan budget like any app.
	CreatePreview(app *App) error
}

// Compile-time check.
var (
	_ Store          = (*PostgresAppStore)(nil)
	_ PreviewCreator = (*PostgresAppStore)(nil)
)

// AppsCountedNote says what the plan's app limit counts (EXC-1063); every refusal for that limit ends with it.
const AppsCountedNote = "Only this project's apps count: its database, its function runtime and previews are not apps."

// AppLimitError names the plan's limit the create ran into and the apps holding its slots.
type AppLimitError struct {
	Limit   int
	Holders []SlotHolder
}

// SlotHolder is one app counted against the plan's limit; Deployed is false until a deploy has succeeded.
type SlotHolder struct {
	Name     string
	Deployed bool
}

func (e AppLimitError) Error() string {
	message := fmt.Sprintf("the project already has %d apps, the most its plan allows", e.Limit)
	if len(e.Holders) > 0 {
		names := make([]string, 0, len(e.Holders))
		for _, holder := range e.Holders {
			if holder.Deployed {
				names = append(names, holder.Name)
			} else {
				names = append(names, holder.Name+" (never deployed)")
			}
		}
		message += ": " + strings.Join(names, ", ") + ". An app holds a slot from creation, deployed or not"
	}
	return message + "; delete one or move the organisation to a larger plan. " + AppsCountedNote
}

func (e AppLimitError) Is(target error) bool { return target == ErrAppLimitReached }

// AppLimits answers how many apps a project may hold under its organisation's
// current plan (EXC-524). A downgrade never deletes apps; it refuses new ones.
type AppLimits interface {
	MaxApps(ctx context.Context, projectID string) (int, error)
}
