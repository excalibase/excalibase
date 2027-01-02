package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// DueProject is the kind of every route of steps; its key is a project, so a project has one open route.
const DueProject = "project"

// CloseStep is the first step of every route that takes a database away. It is short and may not wait for the customer's
// share, or a machine that comes back would open the database meanwhile; after it the row is given back to wait in turn.
const CloseStep = "close"

// RestoreRoute is the restore into the same project. No other click takes its job over, a delete included: the database may be
// gone while it runs, and the customer reads that the project is busy.
const RestoreRoute = "restore"

// NoReturnStep is the step of a delete after which nothing can be taken back. Its Save writes that the project is being deleted.
const NoReturnStep = "no_return"

// ErrOldNumber says a newer claim has been at this place; nothing was changed.
var ErrOldNumber = errors.New("a newer claim has been here")

// RouteJob is a route under way. Owner is a name used for one claim only, so it also fences off a late writer.
type RouteJob struct {
	ProjectID, OrgID, Route, Owner string
	Steps, Done                    []string
	Undoing                        bool
	// Data holds names the steps made up; never a password or a key.
	Data map[string]string
	// Attempts counts claims since the last saved progress, so it counts servers that died; Failures counts errors.
	Attempts, Failures int
	// Looks counts how often the step found what it waits for not ready.
	Looks int
	// Asleep is set when a job is put back on purpose for a while; it is then not open too long.
	Asleep bool
	// Hung: the last step had to be ended, or failed while a service of ours was silent. Such jobs take only some places.
	Hung    bool
	BegunAt time.Time
	// Number grows with each claim; a step shows it where it changes something, and an older one is refused there.
	Number int64
}

// RouteClaim is what a server asks for.
type RouteClaim struct {
	Owner         string
	Lease         time.Duration
	Limit, PerOrg int
	// Known are the steps this server has, by route.
	Known map[string][]string
	// SecondDeath and ThirdDeath are how long a job rests when two, or more, servers died in the same step: it may be
	// what kills them. Of all such jobs one runs at a time over all servers, so the bad one cannot take the same others
	// down again and again. A death is never a failure: it may be another job's fault.
	SecondDeath, ThirdDeath time.Duration
	// Closings is how many first steps "close" one organization may have running, beside PerOrg; Spare how many places
	// of this server closings and jobs that have failed may take together, so work that hangs in an outage leaves room.
	Closings, Spare int
	// Stopped: the database may be older than the work done. Only a new click on a route in GoOn is handed out, forward.
	Stopped bool
	GoOn    []string
}

// RouteStore keeps the routes in due_work.
type RouteStore interface {
	// ClaimRoutes leases open routes this server knows (every planned step is in Known). An organization
	// holds at most PerOrg of them over all servers, and one that holds fewer goes first.
	ClaimRoutes(ctx context.Context, claim RouteClaim) ([]RouteJob, error)
	// FreeClaim gives back the rows of a claim whose answer was lost.
	FreeClaim(ctx context.Context, owner string) error
	// TakenBack says whether somebody else wrote the project's state since the click, or since the job's own last write.
	// SaveRoute and EndRoute ask the same in their transaction and answer ErrTakenBack.
	TakenBack(ctx context.Context, job RouteJob) (bool, error)
	// SaveRoute writes the job's progress and gives work the same transaction. False: the row is no longer this holder's.
	SaveRoute(ctx context.Context, job RouteJob, work func(tx *sql.Tx) error) (bool, error)
	// EndRoute removes the row together with work's writes.
	EndRoute(ctx context.Context, job RouteJob, work func(tx *sql.Tx) error) (bool, error)
	// PutBackRoute frees the row until in has passed.
	PutBackRoute(ctx context.Context, job RouteJob, in time.Duration, note string) (bool, error)
	// Numbers are the highest one given out and the highest one noted outside; NoteNumber writes the second.
	Numbers(ctx context.Context) (last, noted int64, err error)
	NoteNumber(ctx context.Context, number int64) error
	// Accepted ends the stop: the next number is higher than any shown before, whatever backup this database came from.
	Accepted(ctx context.Context) error
	// OpenTooLong lists the jobs without a finished step for longer than than, those asleep on purpose left out.
	OpenTooLong(ctx context.Context, than time.Duration) ([]string, error)
	ExtendRoute(ctx context.Context, job RouteJob, lease time.Duration) (bool, error)
}
