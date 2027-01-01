package creditzero

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/metrics"
)

// Enforcer pauses and releases services for credit. Run it on the leading replica only.
type Enforcer struct {
	store     Store
	work      Workloads
	allowance Allowance
	grace     time.Duration

	// The pass's own: how long it waits, the org it served last and the turns under way.
	turnWait   time.Duration
	lastServed string
	turns      map[string]*turn
	slots      chan struct{}

	// mu guards what the turns share with each other and with the pass.
	mu      sync.Mutex
	backoff map[string]pauseBackoff
	// pausing names the services whose pause is under way: recorded, and still running for a moment.
	pausing map[string]bool
}

// pauseBackoff is how long a service that failed to pause is left alone.
type pauseBackoff struct {
	failures int
	retryAt  time.Time
	// atCap is true once the wait has reached its longest: the service is stuck.
	atCap bool
}

const (
	creditPauseBackoffBase = time.Minute
	creditPauseBackoffMax  = time.Hour
)

func New(store Store, work Workloads, allowance Allowance, grace time.Duration) *Enforcer {
	e := &Enforcer{store: store, work: work, allowance: allowance, grace: grace, turnWait: turnWait,
		turns: map[string]*turn{}, backoff: map[string]pauseBackoff{}, pausing: map[string]bool{}}
	return e.WithTurns(1)
}

// Pass looks at every org once. A failure for one service is reported at the end
// and never stops the others.
func (e *Enforcer) Pass(ctx context.Context) error { return e.enforce(ctx, always) }

func (e *Enforcer) enforce(ctx context.Context, may standing) error {
	now, err := e.store.Now(ctx)
	if err != nil {
		return fmt.Errorf("read the database clock: %w", err)
	}
	return e.eachOrg(ctx, func(org OrgState) (func(context.Context) error, error) {
		if !org.AtZero {
			return e.settle(ctx, org, may, false)
		}
		return e.overdue(ctx, org, now, may)
	})
}

// overdue keeps the books of an org at $0 and returns the pauses it is due, nil when it is due none.
func (e *Enforcer) overdue(ctx context.Context, org OrgState, now time.Time, may standing) (func(context.Context) error, error) {
	since := org.Since
	if since == nil {
		if err := e.store.MarkZero(ctx, org.OrgID); err != nil {
			return nil, fmt.Errorf("org %s: start the grace period: %w", org.OrgID, err)
		}
		since = &now
	}
	_, stale := e.dropStaleRows(ctx, org.OrgID)
	if org.OwnerSuspended || now.Before(since.Add(e.grace)) {
		return nil, stale
	}
	warned, err := e.warnedLongEnough(ctx, org.OrgID, *since, now)
	if err != nil || !warned {
		return nil, errors.Join(stale, err)
	}
	return func(ctx context.Context) error { return e.pauseAboveAllowance(ctx, org, now, may) }, stale
}

// due reads the org again: at $0, past its grace, owner not suspended, and the turn may still act.
// The state a pass read at its start can be minutes old by the time a pause runs.
func (e *Enforcer) due(ctx context.Context, orgID string, may standing) error {
	if !may(ctx) {
		return ErrNoLongerDue
	}
	now, err := e.store.Now(ctx)
	if err != nil {
		return fmt.Errorf("read the database clock: %w", err)
	}
	org, err := e.store.Org(ctx, orgID)
	if err != nil {
		return fmt.Errorf("read org %s again: %w", orgID, err)
	}
	if !org.AtZero || org.OwnerSuspended || org.Since == nil || now.Before(org.Since.Add(e.grace)) {
		return ErrNoLongerDue
	}
	warned, err := e.warnedLongEnough(ctx, orgID, *org.Since, now)
	if err != nil {
		return err
	}
	if !warned {
		return ErrNoLongerDue
	}
	return nil
}

// warnedLongEnough says whether the org was told, and has had the whole grace period since. Without
// this an owner suspended through the grace, or a notifier that was down, would see a pause with no
// warning. The warning is a recorded row, not a delivered mail, so a mail that cannot be sent never
// holds a pause back. A grace of zero days is a pause at once and needs no warning.
func (e *Enforcer) warnedLongEnough(ctx context.Context, orgID string, since, now time.Time) (bool, error) {
	if e.grace == 0 {
		return true, nil
	}
	warned, err := e.store.Warned(ctx, orgID, since)
	if err != nil {
		return false, fmt.Errorf("org %s: read when it was warned: %w", orgID, err)
	}
	return warned != nil && !now.Before(warned.Add(e.grace)), nil
}

// ReleaseAll resumes every service the credit paused and ends every grace period,
// whatever the balances: it is what turning the metering off does.
func (e *Enforcer) ReleaseAll(ctx context.Context) error { return e.releaseAll(ctx, always) }

func (e *Enforcer) releaseAll(ctx context.Context, may standing) error {
	return e.eachOrg(ctx, func(org OrgState) (func(context.Context) error, error) { return e.settle(ctx, org, may, true) })
}

// settle ends the grace period and returns the resumes of what the credit paused, nil when there is none.
// A suspended owner's services wait: the suspension outranks credit, and their unsuspend runs the same on
// the next pass.
func (e *Enforcer) settle(ctx context.Context, org OrgState, may standing, atZeroToo bool) (func(context.Context) error, error) {
	if org.Since != nil {
		if err := e.store.ClearZero(ctx, org.OrgID); err != nil {
			return nil, fmt.Errorf("org %s: end the grace period: %w", org.OrgID, err)
		}
	}
	if org.OwnerSuspended {
		return nil, nil
	}
	held, err := e.dropStaleRows(ctx, org.OrgID)
	if !held {
		return nil, err
	}
	return func(ctx context.Context) error { return e.release(ctx, org.OrgID, may, atZeroToo) }, err
}

// release resumes what the credit paused. The org may have waited for its turn, so it is read again before each.
func (e *Enforcer) release(ctx context.Context, orgID string, may standing, atZeroToo bool) error {
	rows, err := e.store.Paused(ctx, orgID)
	if err != nil {
		return fmt.Errorf("org %s: list paused services: %w", orgID, err)
	}
	var failures []error
	for _, row := range rows {
		if row.State != HoldPaused {
			continue
		}
		if !may(ctx) {
			break
		}
		org, err := e.store.Org(ctx, orgID)
		if err != nil {
			return errors.Join(append(failures, fmt.Errorf("read org %s again: %w", orgID, err))...)
		}
		if org.OwnerSuspended || (org.AtZero && !atZeroToo) {
			break
		}
		if err := e.releaseOne(ctx, orgID, row); err != nil {
			failures = append(failures, fmt.Errorf("org %s: resume %s: %w", orgID, row.Key(), err))
		}
	}
	return errors.Join(failures...)
}

func (e *Enforcer) releaseOne(ctx context.Context, orgID string, row Paused) error {
	err := e.work.Resume(ctx, row)
	if errors.Is(err, ErrNoPlace) {
		logNoPlace(orgID, row)
		return nil
	}
	if err != nil {
		return err
	}
	return e.store.ForgetPause(ctx, orgID, row)
}

func logNoPlace(orgID string, row Paused) {
	log.Printf("credit zero: org %s: no place is free for %s; the next pass tries again", orgID, row.Key())
}

// dropStaleRows forgets rows of services that are gone or that the user has since
// resumed or paused themselves, so credit never starts what is not its to start.
// held says whether a service the credit paused is left to resume.
func (e *Enforcer) dropStaleRows(ctx context.Context, orgID string) (held bool, err error) {
	rows, err := e.store.Paused(ctx, orgID)
	if err != nil {
		return false, fmt.Errorf("org %s: list paused services: %w", orgID, err)
	}
	var failures []error
	for _, row := range rows {
		held = held || row.State == HoldPaused
		if row.stale() && !e.isPausing(row.Key()) {
			failures = append(failures, e.store.ForgetPause(ctx, orgID, row))
		}
	}
	return held, errors.Join(failures...)
}

// pauseAboveAllowance pauses the newest services until CPU and memory both fit
// the plan's free allowance.
func (e *Enforcer) pauseAboveAllowance(ctx context.Context, org OrgState, now time.Time, may standing) error {
	var failures []error
	tried := map[string]bool{}
	for {
		row, err := e.nextToPause(ctx, org, tried)
		if err != nil {
			failures = append(failures, fmt.Errorf("org %s: read what it reserves: %w", org.OrgID, err))
		}
		if row == nil {
			return errors.Join(failures...)
		}
		tried[row.Key()] = true
		err = e.pauseOne(ctx, org.OrgID, *row, now, may)
		switch {
		case err == nil:
		case errors.Is(err, ErrNoLongerDue), errors.Is(err, errWaiting), errors.Is(err, ErrNoPlace):
			return errors.Join(failures...)
		case errors.Is(err, ErrNotCredits), errors.Is(err, errStuck):
		default:
			failures = append(failures, fmt.Errorf("org %s: pause %s: %w", org.OrgID, row.ServiceID, err))
			if !e.backoffOf(row.Key()).atCap {
				return errors.Join(failures...)
			}
		}
	}
}

// nextToPause is the newest service not tried yet, nil once the org fits its allowance. What the org
// reserves is read each time: a pause takes minutes, and somebody else may have made the room meanwhile.
// An org with a service in transition waits: its numbers are not settled, and nothing is paused to make
// room for them.
func (e *Enforcer) nextToPause(ctx context.Context, org OrgState, tried map[string]bool) (*Paused, error) {
	cpuAllowed, memoryAllowed, ok := e.allowance(org.Tier)
	if !ok {
		return nil, nil
	}
	held, err := e.store.Holdings(ctx, org.OrgID)
	if err != nil || held.Transitioning {
		return nil, err
	}
	held.Pausable = slices.DeleteFunc(slices.Clone(held.Pausable), func(s Service) bool { return tried[s.row().Key()] })
	picked := WouldPause(held, cpuAllowed, memoryAllowed)
	if len(picked) == 0 {
		return nil, nil
	}
	row := picked[0].row()
	return &row, nil
}

// WouldPause lists the services a pass would pause for these holdings, newest first: the
// same order and the same stop as the pass, without touching anything. A mail that warns of
// a pause names exactly these.
func WouldPause(held Holdings, cpuAllowed, memoryAllowed int64) []Service {
	candidates := slices.Clone(held.Pausable)
	slices.SortFunc(candidates, newestFirst)
	var picked []Service
	cpu, memory := held.Running()
	for _, service := range candidates {
		if cpu <= cpuAllowed && memory <= memoryAllowed {
			break
		}
		picked = append(picked, service)
		cpu -= service.CPUMilli
		memory -= service.MemoryBytes
	}
	return picked
}

// Unsettled is true while what runs is above the allowance and nothing of it can be paused now: a
// database that resumes, restores or upgrades is counted before it can be picked. Nobody is told
// then that nothing pauses.
func Unsettled(held Holdings, cpuAllowed, memoryAllowed int64) bool {
	cpu, memory := held.Running()
	return (cpu > cpuAllowed || memory > memoryAllowed) && len(held.Pausable) == 0
}

var (
	// errWaiting: the service failed to pause and is waiting out its backoff. The org's
	// pass stops: pausing older services in its place would turn our failure into an outage.
	errWaiting = errors.New("waiting to retry a failed pause")
	// errStuck: the service still fails after the longest backoff, so the pass moves past it.
	errStuck = errors.New("a pause that stays stuck")
)

func newestFirst(a, b Service) int {
	if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
		return c
	}
	return -compareStrings(a.ServiceID, b.ServiceID)
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// pauseOne writes the row first and pauses second: a crash between the two leaves
// a row for a running service, which the next pass drops, never a paused service
// nobody remembers. The row is written under the service's lease, so a pause that
// never got that far leaves none. A pause that fails keeps its row, since it may have
// stopped part of the service and be finished later by the retry that finishes any
// stuck pause; the next pass drops the row if the service is running after all.
// A pause that changed nothing, because the service was not running, the org
// is no longer due or no place was free, loses its row.
func (e *Enforcer) pauseOne(ctx context.Context, orgID string, row Paused, now time.Time, may standing) error {
	if waiting := e.backoffOf(row.Key()); now.Before(waiting.retryAt) {
		if waiting.atCap {
			metrics.CountCreditMeterEvent(metrics.CreditMeterPauseStuck)
			return errStuck
		}
		return errWaiting
	}
	if err := e.due(ctx, orgID, may); err != nil {
		return err
	}
	e.setPausing(row.Key(), true)
	defer e.setPausing(row.Key(), false)
	recorded := false
	err := e.work.Pause(ctx, row, func() error {
		if err := e.due(ctx, orgID, may); err != nil {
			return err
		}
		recorded = true
		return e.store.RecordPause(ctx, orgID, row)
	})
	switch {
	case err == nil:
		e.forgetBackoff(row.Key())
	case errors.Is(err, ErrNoPlace):
		logNoPlace(orgID, row)
	case !errors.Is(err, ErrNotCredits):
		e.backOff(row.Key(), now)
		metrics.CountCreditMeterEvent(metrics.CreditMeterPauseFailed)
	}
	if !recorded {
		return err
	}
	if errors.Is(err, ErrNotCredits) {
		// Somebody else changed the service first, perhaps its owner who stopped it: it is not credit's to start.
		return errors.Join(err, e.store.ForgetPause(ctx, orgID, row))
	}
	return errors.Join(err, e.settleRow(ctx, orgID, row, errors.Is(err, ErrNoPlace)))
}

// settleRow makes the row match how its pause ended. A second server that led for a moment may have paused the
// same service, or dropped the row just before the service stopped, so the row that stands is read first.
func (e *Enforcer) settleRow(ctx context.Context, orgID string, row Paused, changedNothing bool) error {
	rows, err := e.store.Paused(ctx, orgID)
	if err != nil {
		return fmt.Errorf("read the row of its pause: %w", err)
	}
	at := slices.IndexFunc(rows, func(p Paused) bool { return p.Key() == row.Key() })
	switch {
	case at < 0 && !changedNothing:
		return e.store.RecordPause(ctx, orgID, row)
	case at >= 0 && changedNothing && rows[at].stale():
		return e.store.ForgetPause(ctx, orgID, row)
	}
	return nil
}

// backOff makes a service that failed to pause wait twice as long after each failure.
func (e *Enforcer) backOff(key string, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	failures := e.backoff[key].failures + 1
	wait := creditPauseBackoffBase << (failures - 1)
	if wait > creditPauseBackoffMax || wait <= 0 {
		wait = creditPauseBackoffMax
	}
	e.backoff[key] = pauseBackoff{failures: failures, retryAt: now.Add(wait), atCap: wait == creditPauseBackoffMax}
}

func (e *Enforcer) backoffOf(key string) pauseBackoff {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.backoff[key]
}

func (e *Enforcer) forgetBackoff(key string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.backoff, key)
}

func (e *Enforcer) setPausing(key string, now bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if now {
		e.pausing[key] = true
		return
	}
	delete(e.pausing, key)
}

func (e *Enforcer) isPausing(key string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pausing[key]
}

// Leader says whether this replica is the one that enforces.
type Leader interface {
	IsLeader(ctx context.Context) (bool, error)
}

// Tick is one round on the leading replica: enforce while credit is metered, and
// release everything while it is not, so turning the flag off lets every service run.
func (e *Enforcer) Tick(ctx context.Context, leader Leader, metered func(context.Context) bool) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("credit zero: leadership check: %v", err)
		return
	}
	if !leading {
		return
	}
	enforcing := metered(ctx)
	may := func(ctx context.Context) bool {
		leading, err := leader.IsLeader(ctx)
		return err == nil && leading && metered(ctx) == enforcing
	}
	pass := e.releaseAll
	if enforcing {
		pass = e.enforce
	}
	if err := pass(ctx, may); err != nil {
		log.Printf("credit zero: %v", err)
	}
}

// Start runs Tick every interval and returns the function that stops it.
func (e *Enforcer) Start(ctx context.Context, leader Leader, every time.Duration, metered func(context.Context) bool) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			e.Tick(ctx, leader, metered)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}
