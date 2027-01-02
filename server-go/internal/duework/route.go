package duework

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/ours"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Step is one named part of a route. A step may run again at any point, whole or half done, on any server. An internal error
// in it is a failure of its job, but not in a goroutine the step starts itself: that one has to recover on its own.
type Step struct {
	Name string
	// Do starts or checks work outside and returns; what is not ready yet is Later, never a wait of minutes. Its error is
	// saved with the job and staff read it: it may not carry a password in plain words (logins in addresses are taken out).
	Do func(ctx context.Context, job *storage.RouteJob) error
	// Save writes our own tables in the same transaction as the step's end.
	Save func(ctx context.Context, tx *sql.Tx, job *storage.RouteJob) error
	// Undo takes back a step that ran whole, half or not at all; nil when there is nothing to take back.
	Undo func(ctx context.Context, job *storage.RouteJob) error
	// Limit ends a Do or Undo that does not answer, as a failure; zero is stepLimit. One that does not even listen to its
	// context is left behind a moment later: it is then like a server that stood still, and its number is refused.
	// A step with a longer limit is a long copy: it says Moving as it goes, or is ended after Still (zero is stepLimit), and
	// only longPlaces of them run on one server.
	Limit, Still time.Duration
	// Looks is how often the step may say Later before that counts as "it will not come"; zero is maxLooks.
	Looks int
}

const (
	// stepLimit is short: when a service of ours is away, a customer who does not need it waits this long, once for each route.
	stepLimit = 20 * time.Second
	// maxLooks times the usual 10 s is a quarter of an hour for a database to start.
	maxLooks = 90
	// longExcuses is how often a long copy is begun again because a service of ours, or its command in a pod, broke it off: each
	// try may take hours. Its own "not ready yet" uses up the same counter, so a step that only waits should be a short one.
	longExcuses = 6
	// tryRest is the pause after the first failure of a route that turns round; the second is four times as long.
	tryRest = 30 * time.Second
	// backLimit is how long a server tries to give a row back while our database does not answer.
	backLimit = 2 * time.Minute
	// stepGrace is how long a step whose time is up may take to say so.
	stepGrace = 10 * time.Second
	// takenBackRest is longer than the queue's watch needs to end a job nobody wants any more.
	takenBackRest = 5 * time.Minute
	// askLimit ends a question to our own database, the project's lease or the account.
	askLimit = 20 * time.Second
)

// Route is the order of steps for one kind of work.
type Route struct {
	Name  string
	Steps []Step
	// Retired names steps an earlier version had; they count as done and are never taken back. A step that made something
	// stays in Steps instead, without its Do and with its Undo.
	Retired []string
	// Tries is how many failures turn the route round; zero never does (a delete only goes forward).
	Tries int
	// Opens says the route makes something run, so it waits while its organization is suspended.
	Opens bool
	// GoesOn says no step of the route, going forward, removes or replaces data of a customer: a new click on it runs also
	// while the database may be older than the work done. Its undo waits. Left out, the route waits.
	GoesOn bool
	// Ended writes the end in the transaction that removes the job.
	Ended func(ctx context.Context, tx *sql.Tx, job *storage.RouteJob, undone bool) error
	// After tells the others once the end is saved; it has askLimit. A server that dies just then tells nobody, so nothing may
	// depend on it alone.
	After func(ctx context.Context, job *storage.RouteJob, undone bool)
}

// Names are the steps to plan when a job starts.
func (r Route) Names() []string {
	names := make([]string, 0, len(r.Steps))
	for _, s := range r.Steps {
		names = append(names, s.Name)
	}
	return names
}

type later struct {
	in     time.Duration
	why    string
	counts bool
	asleep bool
	hung   bool // a service of ours was silent: such a job gets one of the few places for those that hang
	broke  bool // a command in a pod broke off: ours or the customer's fault, nobody can tell
}

func (l later) Error() string { return l.why }

// Later puts the job back without counting a failure: what was asked for is still starting. Said Step.Looks times over,
// it is a failure that trying again does not help.
func Later(in time.Duration, why string) error { return later{in: in, why: why, counts: true} }

// Away puts the job back for as long as it takes: the machine, the cluster or another service of ours does not answer.
func Away(in time.Duration, why string) error { return later{in: in, why: why} }

// Sleep puts the job back on purpose (the days before a delete, a suspended account): nobody is alarmed.
func Sleep(in time.Duration, why string) error { return later{in: in, why: why, asleep: true} }

// ErrRefused turns the route round at once: trying again cannot help.
var ErrRefused = errors.New("refused")

var secretName = regexp.MustCompile(`(?i)pass|secret|token|key|credential|dsn|url`)

// mayNotBeSaved says that an entry may be a secret, or is no name of something a step made.
func mayNotBeSaved(name, value string) bool {
	return secretName.MatchString(name) || len(value) > 200 || !utf8.ValidString(name+value) || strings.ContainsRune(name+value, 0)
}

// checkData refuses a job that would save a secret or a big value.
func checkData(data map[string]string) error {
	for name, value := range data {
		if mayNotBeSaved(name, value) {
			return fmt.Errorf("%w: %q may not be saved with a job", ErrRefused, name)
		}
	}
	return nil
}

// Runner carries routes on, step by step.
type Runner struct {
	Store  storage.RouteStore
	Routes map[string]Route
	// Lock is the project's lease, which the old way of a kind and an older server take too. busy: somebody has it.
	// held says whether the lease still stands: it is a session of our database and ends with an outage of it.
	Lock func(ctx context.Context, projectID string) (release func(), held func(context.Context) bool, busy bool, err error)
	// Ours are questions to what we run ourselves (cluster, vault, object storage). They are asked after a failure: when one
	// does not answer, the failure is ours and not the job's.
	Ours []func(ctx context.Context) error
	// Rest replaces tryRest in tests.
	Rest time.Duration
	// long are the places for long copies here.
	long longCopies
	// Suspended answers for an organization.
	Suspended func(ctx context.Context, orgID string) (bool, error)
}

// Known lists what this server can carry on.
func (r *Runner) Known() map[string][]string {
	known := map[string][]string{}
	for name, route := range r.Routes {
		known[name] = append(route.Names(), route.Retired...)
	}
	return known
}

func (r *Runner) goOn() []string {
	names := []string{}
	for name, route := range r.Routes {
		if route.GoesOn {
			names = append(names, name)
		}
	}
	return names
}

// safely makes an internal error in do an ordinary one. Without it the whole server would end, and every other one that
// takes the job after it.
func safely(do func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("stopped on an internal error: %v", p)
		}
	}()
	return do()
}

// Run carries one claimed job as far as it goes and gives the row back or removes it. An internal error in any of a kind's own
// pieces (a step, its save, the end, a question to a service) is a failure of this job.
func (r *Runner) Run(ctx context.Context, job storage.RouteJob) error {
	var done error
	if broke := safely(func() error { done = r.carry(ctx, &job); return nil }); broke != nil {
		return r.again(ctx, r.Routes[job.Route], job, broke)
	}
	return done
}

func (r *Runner) carry(ctx context.Context, at *storage.RouteJob) error {
	job := *at
	defer func() { *at = job }() // how far it came, also when it broke
	route, known := r.Routes[job.Route]
	if !known {
		// Without its steps the route would look finished, and its row would be removed.
		return r.putBack(ctx, job, 2*time.Second, "this server does not know the work")
	}
	lockCtx, cancel := context.WithTimeout(ctx, askLimit)
	release, held, busy, err := r.Lock(lockCtx, job.ProjectID)
	cancel()
	if err != nil {
		return r.putBack(ctx, job, 2*time.Second, "the project's lease could not be asked for: "+err.Error())
	}
	if busy {
		return r.putBack(ctx, job, 2*time.Second, "another change of this project is still running")
	}
	defer release()
	// Under the lease, so nobody of today's way is just changing the project.
	askCtx, asked := context.WithTimeout(ctx, askLimit)
	back, err := r.Store.TakenBack(askCtx, job)
	asked()
	switch {
	case err != nil:
		return r.putBack(ctx, job, 5*time.Second, "our database could not be asked whether the job is still wanted")
	case back:
		return r.failed(ctx, route, job, storage.ErrTakenBack)
	}
	for ctx.Err() == nil {
		if !held(ctx) {
			return r.putBack(ctx, job, 0, "the project's lease was lost")
		}
		step := nextStep(route, job)
		if step == nil {
			return r.end(ctx, route, job)
		}
		if err := r.one(ctx, route, *step, &job); err != nil {
			return r.failed(ctx, route, job, err)
		}
		if step.Name == storage.CloseStep && !job.Undoing {
			return r.putBack(ctx, job, 0, "")
		}
	}
	return r.putBack(ctx, job, 0, "the server stopped")
}

// end removes the job together with what its end writes.
func (r *Runner) end(ctx context.Context, route Route, job storage.RouteJob) error {
	saveCtx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	ended, err := r.Store.EndRoute(saveCtx, job, func(tx *sql.Tx) error {
		if route.Ended == nil {
			return nil
		}
		return route.Ended(saveCtx, tx, &job, job.Undoing)
	})
	if err != nil {
		return r.failed(ctx, route, job, notSaved(saveCtx, err))
	}
	if ended && route.After != nil {
		tellAfter(ctx, route, job)
	}
	return nil
}

// tellAfter runs what comes after a saved end. Nothing in it can bring the job back, so an internal error is only written down.
func tellAfter(ctx context.Context, route Route, job storage.RouteJob) {
	tellCtx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	if err := safely(func() error { route.After(tellCtx, &job, job.Undoing); return nil }); err != nil {
		log.Printf("route %s of %s has ended, telling the others: %s", job.Route, job.ProjectID, logsafe.Note(err.Error()))
	}
}

// nextStep is the first one not done, or while undoing the last one done.
func nextStep(route Route, job storage.RouteJob) *Step {
	steps := slices.Clone(route.Steps)
	if job.Undoing {
		slices.Reverse(steps)
	}
	for i := range steps {
		if slices.Contains(job.Done, steps[i].Name) == job.Undoing {
			return &steps[i]
		}
	}
	return nil
}

var errLost = errors.New("another server has the job")

// limited runs do on a copy of the job, so one that is left behind cannot touch the job that goes on.
func limited(ctx context.Context, step Step, do func(context.Context, *storage.RouteJob) error, job *storage.RouteJob) error {
	limit := cmp.Or(step.Limit, stepLimit)
	still := min(limit, cmp.Or(step.Still, stepLimit))
	doCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	quiet := time.AfterFunc(still, cancel)
	defer quiet.Stop()
	doCtx = context.WithValue(doCtx, movingKey{}, func() { quiet.Reset(still) })
	doCtx, heard := ours.Watch(doCtx)
	theirs := *job
	theirs.Data = maps.Clone(job.Data)
	ended := make(chan error, 1)
	go func() {
		ended <- safely(func() error { return do(doCtx, &theirs) })
	}()
	var err error
	select {
	case err = <-ended:
	case <-doCtx.Done():
		select {
		case err = <-ended:
		case <-time.After(min(still, stepGrace)):
			return unanswered(heard, fmt.Errorf("%w: %s", errHung, step.Name))
		}
	}
	*job = theirs
	if err != nil && doCtx.Err() != nil && ctx.Err() == nil {
		err = fmt.Errorf("%w: %s: %w", errHung, step.Name, err)
	}
	return unanswered(heard, err)
}

// unanswered makes the error of a step Away when a service of ours gave it no answer, whatever the step says of it: that is
// known here also when the service is back. An outright no and a wait the step asked for itself stay what they are.
func unanswered(heard *ours.Record, err error) error {
	var wait later
	if err == nil || errors.Is(err, ErrRefused) || errors.Is(err, storage.ErrOldNumber) || errors.As(err, &wait) && !wait.counts {
		return err
	}
	if what := heard.Lost(); what != "" {
		return later{in: 10 * time.Second, why: "a service of ours does not answer: " + what + ": " + err.Error(), hung: true}
	}
	if what := heard.Broken(); what != "" {
		return later{in: 10 * time.Second, why: what + " broke off: " + err.Error(), counts: true, broke: true}
	}
	return err
}

// errHung says a step had to be ended.
var errHung = errors.New("the step does not answer")

type movingKey struct{}

// Moving says that a long copy got on; without it for Step.Still the step is ended.
func Moving(ctx context.Context) {
	if moved, ok := ctx.Value(movingKey{}).(func()); ok {
		moved()
	}
}

// one runs the job's next step and saves that it is done.
func (r *Runner) one(ctx context.Context, route Route, step Step, job *storage.RouteJob) error {
	if route.Opens && !job.Undoing {
		if err := r.suspended(ctx, job.OrgID); err != nil {
			return err
		}
	}
	if err := r.outside(ctx, step, job); err != nil {
		return err
	}
	if err := checkData(job.Data); err != nil {
		return err
	}
	return r.save(ctx, step, job)
}

// suspended puts a route that makes something run to sleep while its organization is suspended.
func (r *Runner) suspended(ctx context.Context, orgID string) error {
	askCtx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	isSuspended, err := r.Suspended(askCtx, orgID)
	if err != nil {
		return Away(5*time.Second, "the account could not be read")
	}
	if isSuspended {
		return Sleep(5*time.Minute, "the account is suspended")
	}
	return nil
}

// outside does the step's work, or takes it back.
func (r *Runner) outside(ctx context.Context, step Step, job *storage.RouteJob) error {
	do := step.Do
	if job.Undoing {
		do = step.Undo
	}
	if do == nil {
		return nil
	}
	if step.Limit > stepLimit {
		leave, why := r.long.enter(job.OrgID, time.Now())
		if leave == nil {
			return Away(5*time.Second, why)
		}
		defer leave()
	}
	return limited(ctx, step, do, job)
}

// save marks the step done, or taken back, in one transaction with the step's own writes.
func (r *Runner) save(ctx context.Context, step Step, job *storage.RouteJob) error {
	moved := *job
	moved.Failures, moved.Looks, moved.Hung = 0, 0, false // the next step has its own tries
	var own func(tx *sql.Tx) error
	if job.Undoing {
		moved.Done = slices.DeleteFunc(slices.Clone(job.Done), func(n string) bool { return n == step.Name })
	} else {
		moved.Done = append(slices.Clone(job.Done), step.Name)
		if step.Save != nil {
			own = func(tx *sql.Tx) error { return step.Save(ctx, tx, job) }
		}
	}
	saveCtx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	ok, err := r.Store.SaveRoute(saveCtx, moved, own)
	if err != nil {
		return notSaved(saveCtx, err)
	}
	if !ok {
		return errLost
	}
	*job = moved
	return nil
}

// mostLooks is how often the step may be looked at again after this answer.
func (r *Runner) mostLooks(ctx context.Context, wait *later, step *Step) int {
	most := looksOf(step)
	if wait.hung && r.away(ctx) == nil {
		// It is well again. A no that only this job gets would be excused for ever, so that has an end too.
		// A later kind of work that sets its own Looks must be seen against this: excuses use up the same counter.
		wait.counts, most = true, max(most, maxLooks)
	}
	if (wait.hung || wait.broke) && step != nil && step.Limit > stepLimit {
		most = longExcuses
	}
	return most
}

// failed decides between again, later and round.
func (r *Runner) failed(ctx context.Context, route Route, job storage.RouteJob, cause error) error {
	var wait later
	spent := false
	switch {
	case errors.Is(cause, errLost):
		return cause
	case errors.Is(cause, storage.ErrTakenBack):
		// Neither a failure nor an undo: the customer goes on with what is there. The queue's watch ends it and tells staff.
		return errors.Join(cause, r.putBack(ctx, job, takenBackRest, cause.Error()))
	case errors.Is(cause, storage.ErrOldNumber):
		// Another claim was there. When the row is still ours the next claim brings a higher number; no failure.
		return errors.Join(cause, r.putBack(ctx, job, time.Second, "somebody with a newer number was here"))
	case errors.As(cause, &wait):
		job.Hung = wait.hung // the others answered
		most := r.mostLooks(ctx, &wait, nextStep(route, job))
		if wait.counts {
			job.Looks++
		}
		if !wait.counts || job.Looks <= most {
			job.Asleep = wait.asleep
			return r.putBack(ctx, job, wait.in, wait.why)
		}
		spent, cause = true, fmt.Errorf("%w: not ready after all this time: %s", ErrRefused, wait.why)
	case ctx.Err() != nil:
		return r.putBack(ctx, job, 0, "the server stopped")
	}
	job.Hung = errors.Is(cause, errHung)
	if err := r.ownDatabase(ctx); err != nil {
		return errors.Join(cause, r.putBack(ctx, job, 5*time.Second, "our database does not answer: "+err.Error()))
	}
	if why := r.away(ctx); why != nil {
		job.Hung = true
		return errors.Join(cause, r.putBack(ctx, job, 10*time.Second, "a service of ours does not answer: "+why.Error()))
	}
	if spent {
		job.Looks = 0 // only now: an outage just at the last look would give all of them again
	}
	return r.again(ctx, route, job, cause)
}

// looksOf is how often a step, or the route's end, may say Later.
func looksOf(step *Step) int {
	if step == nil {
		return maxLooks
	}
	return cmp.Or(step.Looks, maxLooks)
}

// ownDatabase asks our own database after a failure: a step that needed it in an outage has done nothing wrong, and three of
// those may not take a good restore back.
func (r *Runner) ownDatabase(ctx context.Context) error {
	askCtx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	_, _, err := r.Store.Numbers(askCtx)
	return err
}

// again counts the failure, and tries the step once more or turns the route round.
func (r *Runner) again(ctx context.Context, route Route, job storage.RouteJob, cause error) error {
	job.Failures++
	turnsRound := route.Tries > 0 && !job.Undoing
	if turnsRound && (job.Failures >= route.Tries || errors.Is(cause, ErrRefused)) {
		return r.turnRound(ctx, route, job, cause)
	}
	rest := backoff(job.Failures)
	if turnsRound {
		rest = cmp.Or(r.Rest, tryRest) << (2 * min(job.Failures-1, 3))
	}
	return r.putBack(ctx, job, rest, cause.Error())
}

// turnRound begins the undo. When that cannot be saved the job goes back as it was, and its step is tried again.
func (r *Runner) turnRound(ctx context.Context, route Route, job storage.RouteJob, cause error) error {
	before := job
	before.Failures--
	// The step that failed may have landed in part, so it is taken back too.
	if step := nextStep(route, job); step != nil {
		job.Done = append(slices.Clone(job.Done), step.Name)
	}
	job.Undoing, job.Failures = true, 0
	// Only what may not be saved is left out: the undo needs the names of what the steps before have made.
	job.Data = maps.Clone(job.Data)
	maps.DeleteFunc(job.Data, mayNotBeSaved)
	saveCtx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	ok, err := r.Store.SaveRoute(saveCtx, job, nil)
	if err != nil {
		return errors.Join(cause, err, r.putBack(ctx, before, 5*time.Second, cause.Error()))
	}
	if !ok {
		return cause
	}
	return r.putBack(ctx, job, 0, cause.Error())
}

// away is the first service of ours that does not answer.
func (r *Runner) away(ctx context.Context) error {
	for _, ask := range r.Ours {
		askCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := ask(askCtx)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

// tookTooLong is what our database says when it ended the statement itself.
const tookTooLong = "57014"

// notSaved is what a save that failed means. A save that is too slow each time counts as "not ready": it comes again, but not
// for ever.
func notSaved(saveCtx context.Context, err error) error {
	var said *pq.Error
	if errors.Is(saveCtx.Err(), context.DeadlineExceeded) || errors.As(err, &said) && said.Code == tookTooLong {
		return Later(5*time.Second, "saving takes too long: "+err.Error())
	}
	return ownDatabaseAway(err)
}

// ownDatabaseAway is for an error of a question to our own database: an outage of it becomes Away, what the statement itself
// did wrong stays a failure. Around the error of a customer's database it would hide every failure of the job.
func ownDatabaseAway(err error) error {
	var said *pq.Error
	var network net.Error
	switch {
	case errors.As(err, &said) && slices.Contains([]pq.ErrorClass{"08", "25", "53", "57", "58"}, said.Code.Class()):
	case errors.As(err, &network), errors.Is(err, driver.ErrBadConn), errors.Is(err, io.EOF), errors.Is(err, sql.ErrConnDone), errors.Is(err, sql.ErrTxDone):
	default:
		return err
	}
	return Away(5*time.Second, "our database does not answer: "+err.Error())
}

// putBack gives the row back with a note, which is made safe to save here and nowhere else.
func (r *Runner) putBack(ctx context.Context, job storage.RouteJob, in time.Duration, note string) error {
	// An outage of our database is no death of this server: it keeps trying, and the row is still its own by name even when
	// the lease has run out meanwhile. A server that is told to stop tries once.
	note = logsafe.Note(note)
	for end := time.Now().Add(backLimit); ; {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		_, err := r.Store.PutBackRoute(saveCtx, job, in, note)
		cancel()
		if err == nil || time.Now().After(end) || ctx.Err() != nil && !errors.Is(context.Cause(ctx), errLeaseLost) {
			return err
		}
		time.Sleep(500 * time.Millisecond)
	}
}
