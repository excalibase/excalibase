package postgres

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.RouteStore = (*Store)(nil)

// ErrRouteBusy says another route of the project is under way.
var ErrRouteBusy = errors.New("another change of this project is under way")

const (
	claimRoutesFailed = "claim routes: %w"
	saveRouteFailed   = "save route: %w"
	routeDataFailed   = "route data: %w"
)

// endIdleTx lets the database end this transaction when its server stands still in the middle of it. Otherwise a frozen
// server would keep its locks: all servers wait for the claim's, a customer's click for the row's.
const endIdleTx = `SET LOCAL idle_in_transaction_session_timeout = '10s'`

// startRoute saves a new job, or takes over an open one that is replaced or was taken back. It holds takenBack and storage.RestoreRoute word for word.
const startRoute = `
		INSERT INTO due_work (kind, project_id, route, org_id, steps, data, due_at, begun_at, moved_at, number, said_at)
		VALUES ('project', $1, $2, $3, $4, COALESCE($5::jsonb, '{}'), clock_timestamp(), GREATEST(clock_timestamp(), (SELECT stopped_at + interval '1 microsecond' FROM route_noted)), clock_timestamp(), nextval('route_number'),
			GREATEST(now(), (SELECT state_since FROM database_instances WHERE project_id = $1)))
		ON CONFLICT (kind, project_id) DO UPDATE SET
			route = EXCLUDED.route, org_id = EXCLUDED.org_id, steps = EXCLUDED.steps, data = CASE WHEN '*' = ANY($6) THEN COALESCE((SELECT jsonb_object_agg('was.' || key, value) FROM jsonb_each(due_work.data)), '{}') ELSE '{}' END || EXCLUDED.data, done = '{}', hung = FALSE,
			undoing = FALSE, attempts = 0, failures = 0, looks = 0, moved_at = EXCLUDED.moved_at, last_error = '', lease_owner = NULL, lease_expires_at = NULL,
			due_at = EXCLUDED.due_at, begun_at = EXCLUDED.begun_at, number = EXCLUDED.number, said_at = EXCLUDED.said_at
		WHERE due_work.route <> EXCLUDED.route AND (due_work.route = ANY($6) OR '*' = ANY($6) AND due_work.route <> 'restore') OR EXISTS (SELECT 1 FROM database_instances i WHERE i.project_id = due_work.project_id AND i.state_since > due_work.said_at)
		RETURNING xmin = pg_current_xact_id()::xid`

// StartRouteTx saves the job in the caller's transaction, before the caller writes the project's status (lockJob says why). The same order again joins the open one; another order of the same route (a restore of another
// backup), or one that is being undone, is busy; ChangeRouteTx in the same transaction then changes it. replaces names the
// open routes it takes the row over from; "*" is all but a restore (storage.RestoreRoute), and only that one (a delete) sees their data, each name as "was.name":
// a last backup of the job before it is never its own. A job that was taken back beside the queue (takenBack) is nobody's any
// more: every click of a kind on the queue begins anew over it. started: the click writes the project's state in this same transaction, or it is not its
// word. Not started, it joined: the state is the job's by now, so the click writes none. It would put a project whose database is
// gone back among those that can be kept, and it could hide a take-back that is just being written.
func StartRouteTx(ctx context.Context, tx *sql.Tx, job storage.RouteJob, replaces ...string) (started bool, err error) {
	if err := lockJob(ctx, tx, job.ProjectID); err != nil {
		return false, err
	}
	return startLocked(ctx, tx, job, replaces...)
}

// startLocked is StartRouteTx without the locks before it.
func startLocked(ctx context.Context, tx *sql.Tx, job storage.RouteJob, replaces ...string) (started bool, err error) {
	if job.ProjectID == "" || job.OrgID == "" || job.Route == "" || len(job.Steps) == 0 {
		return false, errors.New("a route needs a project, an organization and its steps")
	}
	data, err := json.Marshal(job.Data)
	if err != nil {
		return false, fmt.Errorf(routeDataFailed, err)
	}
	var own bool
	err = tx.QueryRowContext(ctx, startRoute, job.ProjectID, job.Route, job.OrgID, pq.Array(job.Steps), nullJSON(data), pq.Array(append([]string{}, replaces...))).Scan(&own)
	switch {
	case err == nil && !own: // the trigger of state_since knows the click's own row by the number of its whole transaction
		return false, errors.New("a route may not start inside a savepoint")
	case err == nil:
		return true, nil
	case !errors.Is(err, sql.ErrNoRows):
		return false, fmt.Errorf("start route: %w", err)
	}
	var same bool
	if err := tx.QueryRowContext(ctx, `SELECT route = $2 AND NOT undoing AND data @> COALESCE($3::jsonb, '{}') FROM due_work
		WHERE kind = 'project' AND project_id = $1`, job.ProjectID, job.Route, nullJSON(data)).Scan(&same); err != nil {
		return false, fmt.Errorf("read open route: %w", err)
	}
	if !same {
		return false, ErrRouteBusy
	}
	return false, nil
}

func nullJSON(b []byte) any {
	if string(b) == "null" {
		return nil
	}
	return string(b)
}

// lockClaims is one short lock over all servers.
const lockClaims = `SELECT pg_advisory_xact_lock(hashtext('claim routes'))`

// fromTheClock makes the next number at least the milliseconds since 1970, far above what claims count up to.
const fromTheClock = `SELECT setval('route_number', greatest((extract(epoch FROM clock_timestamp()) * 1000)::bigint, (SELECT last_value FROM route_number)))`

// claimRoutes, in order: who holds how much; what is due and known here; what has a place; the best first.
const claimRoutes = `
	WITH open AS (SELECT *, steps[1] = $6 AND done = '{}' AS closing, lease_expires_at > clock_timestamp() AS leased FROM due_work WHERE kind = 'project'),
	-- jobs of several customers hang in this route: a service it needs is away, so the next one would hang too
	sick AS (SELECT route FROM open WHERE hung AND updated_at > clock_timestamp() - interval '5 minutes' GROUP BY route HAVING count(DISTINCT org_id) >= 3),
	-- a closing counts apart: it does not wait for its customer's share, and has a small one of its own
	held AS (SELECT org_id, closing, count(*) AS n FROM open WHERE leased GROUP BY org_id, closing),
	waiting AS (SELECT w.project_id, w.number, w.org_id, w.due_at, w.closing, w.failures > 0 OR w.hung AS failing, w.route IN (SELECT route FROM sick) AS sick, COALESCE(h.n, 0) AS held, w.attempts >= 2 AS suspect,
			CASE WHEN w.closing THEN $7::int ELSE $2::int END AS share, row_number() OVER (PARTITION BY w.attempts >= 2 ORDER BY w.lease_expires_at) AS turn
		FROM open w LEFT JOIN held h USING (org_id, closing)
		WHERE NOT w.on_hold AND w.due_at <= clock_timestamp() AND COALESCE(h.n, 0) < CASE WHEN w.closing THEN $7::int ELSE $2::int END
		  AND (w.lease_expires_at IS NULL OR w.lease_expires_at
			+ make_interval(secs => CASE WHEN w.attempts >= 3 THEN $5 WHEN w.attempts = 2 THEN $4 ELSE 0 END) <= clock_timestamp())
		  -- done too: a newer server may have added a step this one could not take back
		  AND $1::jsonb ? w.route AND to_jsonb(w.steps || w.done) <@ ($1::jsonb -> w.route)
		  AND (NOT $10::boolean OR NOT w.undoing AND w.route = ANY($11) AND w.begun_at > (SELECT stopped_at FROM route_noted))),
	-- what may not run now takes no place from its customer's other jobs; a suspect that has lived this long kills nobody
	may AS (SELECT project_id, number, due_at, failing, failing OR sick OR closing AS spare, share, held + row_number() OVER (PARTITION BY org_id, closing ORDER BY failing, due_at, project_id) AS place FROM waiting
		WHERE NOT suspect OR turn = 1 AND NOT EXISTS (SELECT 1 FROM open WHERE attempts >= 3 AND leased AND updated_at > clock_timestamp() - make_interval(secs => $4))),
	-- closings, jobs that failed or hung, and routes that are sick have only a part of this server's places
	best AS (SELECT *, row_number() OVER (PARTITION BY spare ORDER BY failing, place, due_at, project_id) AS nth FROM may WHERE place <= share)
	SELECT d.project_id, d.org_id, d.route, d.steps, d.done, d.undoing, d.data, d.attempts + 1, d.failures, d.looks, d.hung, d.begun_at
	-- on hold again, and the number: only what stands here is asked of a row that staff or a click changed since this claim
	-- began. A click may have made another route of it, one this server does not know or that may not run now
	FROM due_work d JOIN best USING (project_id) WHERE d.kind = 'project' AND NOT d.on_hold AND d.number = best.number AND (NOT spare OR nth + (SELECT count(*) FROM open
		WHERE leased AND (failures > 0 OR hung OR closing OR route IN (SELECT route FROM sick)) AND split_part(lease_owner, '#', 1) = split_part($9, '#', 1)) <= $8)
	ORDER BY failing, place, best.due_at, project_id LIMIT $3 FOR UPDATE OF d SKIP LOCKED`

// noteStop writes when the stop began, under the lock of the claims, and takes it away at the first ordinary claim: a look
// that met the staff's accept may have written it again, and left there it would let old rows run in the next stop.
func noteStop(ctx context.Context, tx *sql.Tx, stopped bool) error {
	if !stopped {
		_, err := tx.ExecContext(ctx, `UPDATE route_noted SET stopped_at = NULL WHERE stopped_at IS NOT NULL`)
		return err
	}
	// Numbers go on from the clock, above all that the lost part may have shown.
	if _, err := tx.ExecContext(ctx, fromTheClock); err != nil {
		return err
	}
	// every job there now was begun before the stop, every click from now on after it
	_, err := tx.ExecContext(ctx, `UPDATE route_noted SET stopped_at = GREATEST(clock_timestamp(), (SELECT max(begun_at) FROM due_work WHERE kind = 'project')) WHERE stopped_at IS NULL`)
	return err
}

// ClaimRoutes takes a short lock over all servers, so two of them cannot both give an organization its last place.
func (s *Store) ClaimRoutes(ctx context.Context, claim storage.RouteClaim) ([]storage.RouteJob, error) {
	names, err := json.Marshal(claim.Known)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf(claimRoutesFailed, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, endIdleTx); err != nil {
		return nil, fmt.Errorf(claimRoutesFailed, err)
	}
	if _, err := tx.ExecContext(ctx, lockClaims); err != nil {
		return nil, fmt.Errorf(claimRoutesFailed, err)
	}
	if err := noteStop(ctx, tx, claim.Stopped); err != nil {
		return nil, fmt.Errorf(claimRoutesFailed, err)
	}
	rows, err := tx.QueryContext(ctx, claimRoutes, string(names), claim.PerOrg, claim.Limit, claim.SecondDeath.Seconds(), claim.ThirdDeath.Seconds(), storage.CloseStep,
		cmp.Or(claim.Closings, 2), cmp.Or(claim.Spare, claim.Limit), claim.Owner, claim.Stopped, pq.Array(append([]string{}, claim.GoOn...)))
	if err != nil {
		return nil, fmt.Errorf(claimRoutesFailed, err)
	}
	jobs, err := scanRoutes(rows)
	if err != nil {
		return nil, err
	}
	for i := range jobs {
		jobs[i].Owner = claim.Owner
		if err := tx.QueryRowContext(ctx, `UPDATE due_work SET lease_owner = $2, attempts = $3, updated_at = clock_timestamp(), number = nextval('route_number'),
			lease_expires_at = clock_timestamp() + make_interval(secs => $4) WHERE kind = 'project' AND project_id = $1 RETURNING number`,
			jobs[i].ProjectID, jobs[i].Owner, jobs[i].Attempts, claim.Lease.Seconds()).Scan(&jobs[i].Number); err != nil {
			return nil, fmt.Errorf("claim route: %w", err)
		}
	}
	return jobs, tx.Commit()
}

func scanRoutes(rows *sql.Rows) ([]storage.RouteJob, error) {
	defer rows.Close()
	var jobs []storage.RouteJob
	for rows.Next() {
		var j storage.RouteJob
		var data []byte
		if err := rows.Scan(&j.ProjectID, &j.OrgID, &j.Route, pq.Array(&j.Steps), pq.Array(&j.Done), &j.Undoing, &data, &j.Attempts, &j.Failures, &j.Looks, &j.Hung, &j.BegunAt); err != nil {
			return nil, fmt.Errorf("scan route: %w", err)
		}
		if err := json.Unmarshal(data, &j.Data); err != nil {
			return nil, fmt.Errorf(routeDataFailed, err)
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// ownRoute writes to the holder's own row and does work with it; first, when given, is asked before anything is written.
func (s *Store) ownRoute(ctx context.Context, first, work func(tx *sql.Tx) error, query string, args ...any) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf(saveRouteFailed, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, endIdleTx); err != nil {
		return false, fmt.Errorf(saveRouteFailed, err)
	}
	if first != nil {
		if err := first(tx); err != nil {
			return false, err
		}
	}
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf(saveRouteFailed, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if work != nil {
		if err := work(tx); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf(saveRouteFailed, err)
	}
	return true, nil
}

// SaveRoute writes progress; attempts starts again, because the job moved.
func (s *Store) SaveRoute(ctx context.Context, job storage.RouteJob, work func(tx *sql.Tx) error) (bool, error) {
	data, err := json.Marshal(job.Data)
	if err != nil {
		return false, err
	}
	return s.ownRoute(ctx, func(tx *sql.Tx) error { return lockWanted(ctx, tx, job) }, afterStep(ctx, job, work), `UPDATE due_work SET done = $3, undoing = $4, data = COALESCE($5::jsonb, '{}'), failures = $6, looks = 0, hung = FALSE, attempts = 1, moved_at = clock_timestamp(), updated_at = clock_timestamp()
		WHERE kind = 'project' AND project_id = $1 AND lease_owner = $2`, job.ProjectID, job.Owner, pq.Array(job.Done), job.Undoing, nullJSON(data), job.Failures)
}

// afterStep looks at what a step's own writes left. A step may not remove its own job with the project's rows: what comes after
// it would never be done; they go in the route's end, with EndRoute. And from the step without return on, the project says that
// it is being deleted, also to an older server that knows no job: nobody may read "taken back" of a database that is gone.
func afterStep(ctx context.Context, job storage.RouteJob, work func(tx *sql.Tx) error) func(tx *sql.Tx) error {
	noReturn := !job.Undoing && slices.Contains(job.Done, storage.NoReturnStep)
	if work == nil && !noReturn {
		return nil
	}
	return func(tx *sql.Tx) error {
		if work != nil {
			if err := work(tx); err != nil {
				return err
			}
		}
		var there bool
		var status string
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM due_work WHERE kind = 'project' AND project_id = $1),
			COALESCE((SELECT status FROM database_instances WHERE project_id = $1), '')`, job.ProjectID).Scan(&there, &status); err != nil {
			return err
		}
		if !there {
			return errors.New("the step removed its own job")
		}
		if noReturn && status != "" && !domain.IsDeletionStatus(status) {
			return fmt.Errorf("the step %s has to write that the project is being deleted, it says %s", storage.NoReturnStep, status)
		}
		return saidAgain(ctx, tx, job.ProjectID)
	}
}

// EndRoute removes the row and writes the end in one transaction.
func (s *Store) EndRoute(ctx context.Context, job storage.RouteJob, work func(tx *sql.Tx) error) (bool, error) {
	return s.ownRoute(ctx, func(tx *sql.Tx) error { return lockWanted(ctx, tx, job) }, work, `DELETE FROM due_work WHERE kind = 'project' AND project_id = $1 AND lease_owner = $2`, job.ProjectID, job.Owner)
}

// PutBackRoute frees the row.
func (s *Store) PutBackRoute(ctx context.Context, job storage.RouteJob, in time.Duration, note string) (bool, error) {
	return s.ownRoute(ctx, nil, nil, `UPDATE due_work SET lease_owner = NULL, lease_expires_at = NULL, attempts = 0, failures = $3, hung = $8, looks = $6, last_error = $4,
		moved_at = CASE WHEN $7 THEN clock_timestamp() + make_interval(secs => $5) ELSE moved_at END,
		due_at = clock_timestamp() + make_interval(secs => $5), updated_at = clock_timestamp()
		WHERE kind = 'project' AND project_id = $1 AND lease_owner = $2`, job.ProjectID, job.Owner, job.Failures, note, in.Seconds(), job.Looks, job.Asleep, job.Hung)
}

// FreeClaim gives back every row that carries this claim's name, as if it had not been claimed.
func (s *Store) FreeClaim(ctx context.Context, owner string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE due_work SET lease_owner = NULL, lease_expires_at = NULL, attempts = attempts - 1
		WHERE kind = 'project' AND lease_owner = $1`, owner)
	return err
}

// ExtendRoute renews the lease.
func (s *Store) ExtendRoute(ctx context.Context, job storage.RouteJob, lease time.Duration) (bool, error) {
	return s.ownRoute(ctx, nil, nil, `UPDATE due_work SET lease_expires_at = clock_timestamp() + make_interval(secs => $3)
		WHERE kind = 'project' AND project_id = $1 AND lease_owner = $2 AND lease_expires_at > clock_timestamp()`, job.ProjectID, job.Owner, lease.Seconds())
}

// Numbers reads the highest number given out and the highest one noted outside. A sequence nobody has asked yet says 1,
// as it does after its first number: it has given out none.
func (s *Store) Numbers(ctx context.Context) (last, noted int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT (SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM route_number), (SELECT number FROM route_noted)`).Scan(&last, &noted)
	return last, noted, err
}

// NoteNumber never goes down.
func (s *Store) NoteNumber(ctx context.Context, number int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE route_noted SET number = $1 WHERE number < $1`, number)
	return err
}

// Accepted takes the present state as right: numbers go on from the clock.
func (s *Store) Accepted(ctx context.Context) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, lockClaims); err != nil {
			return err
		}
		return acceptTx(ctx, tx)
	})
}

func acceptTx(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, fromTheClock); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE route_noted SET number = (SELECT last_value FROM route_number), stopped_at = NULL`)
	return err
}

// changeRoute adds to an open job that nobody has taken back. It holds takenBack word for word.
const changeRoute = `WITH open AS (SELECT data @> COALESCE($3::jsonb, '{}') AS same, COALESCE(lease_expires_at > clock_timestamp(), FALSE) AS alive FROM due_work
			WHERE kind = 'project' AND project_id = $1 AND route = $2 AND NOT undoing AND NOT $4 = ANY(done) AND NOT EXISTS (SELECT 1 FROM database_instances i WHERE i.project_id = due_work.project_id AND i.state_since > due_work.said_at) FOR UPDATE),
		changed AS (UPDATE due_work SET data = data || COALESCE($3::jsonb, '{}'), due_at = clock_timestamp(), moved_at = clock_timestamp(), number = nextval('route_number'),
			attempts = CASE WHEN open.alive THEN GREATEST(attempts - 1, 0) ELSE attempts END,
			lease_owner = NULL, lease_expires_at = CASE WHEN open.alive THEN NULL ELSE lease_expires_at END
			FROM open WHERE kind = 'project' AND project_id = $1 AND NOT open.same)
		SELECT EXISTS (SELECT 1 FROM open)`

// ChangeRouteTx adds to the data of an open route and makes it due now: "delete now" while the seven days run, another choice
// for the backups, another day. Not once its step until is done, while it is undone, or when it was taken back beside the queue:
// false, nothing changed, and the caller starts anew. It is no new word of the job (said_at): a take-back that is just being
// written must stay the newer one. A server that is at the job loses it, also one whose lease has run out while it could not
// reach us, so it can neither save what it read before nor put the job back to sleep. Saying the same again changes nothing. A
// death stays counted, and the rest after it stands: only a living server's claim is taken back.
func ChangeRouteTx(ctx context.Context, tx *sql.Tx, projectID, route, until string, data map[string]string) (bool, error) {
	more, err := json.Marshal(data)
	if err != nil {
		return false, fmt.Errorf(routeDataFailed, err)
	}
	if err := lockJob(ctx, tx, projectID); err != nil {
		return false, err
	}
	var changed bool
	err = tx.QueryRowContext(ctx, changeRoute, projectID, route, nullJSON(more), until).Scan(&changed)
	return changed, err
}

// OpenTooLong lists the jobs without a finished step for longer than than.
func (s *Store) OpenTooLong(ctx context.Context, than time.Duration) (projects []string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(array_agg(project_id ORDER BY moved_at), '{}') FROM due_work
		WHERE kind = 'project' AND moved_at < clock_timestamp() - make_interval(secs => $1)`, than.Seconds()).Scan(pq.Array(&projects))
	return projects, err
}

// TakeBackRouteTx removes an open route unless its step noReturn is done. A server that is just doing that step can then
// not save it, and what comes after it never begins. The caller starts the way back in the same transaction.
func TakeBackRouteTx(ctx context.Context, tx *sql.Tx, projectID, route, noReturn string) (bool, error) {
	if err := lockJob(ctx, tx, projectID); err != nil {
		return false, err
	}
	var number int64
	var fresh bool
	// What staff hold stays held: the row stays as one taken back, so a new click takes it over and nobody claims it.
	// A second take-back of a held job answers false, as for a job nobody holds.
	err := tx.QueryRowContext(ctx, `WITH held AS (SELECT project_id, said_at > '-infinity' AS fresh FROM due_work
			WHERE kind = 'project' AND project_id = $1 AND route = $2 AND NOT $3 = ANY(done) AND on_hold FOR UPDATE)
		UPDATE due_work d SET said_at = '-infinity' FROM held WHERE d.kind = 'project' AND d.project_id = held.project_id
		RETURNING held.fresh, nextval('route_number')`, projectID, route, noReturn).Scan(&fresh, &number)
	if !errors.Is(err, sql.ErrNoRows) {
		return err == nil && fresh, err
	}
	err = tx.QueryRowContext(ctx, `DELETE FROM due_work WHERE kind = 'project' AND project_id = $1 AND route = $2 AND NOT $3 = ANY(done)
		RETURNING nextval('route_number')`, projectID, route, noReturn).Scan(&number)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// lockJob is the one order of the locks: the organization, then the project's open job. The project's own row comes after them.
// Every click, every save and the removal of a project begin with it, so none of them waits for another that waits for it. A
// transaction that has the project's row already may not come here.
func lockJob(ctx context.Context, tx *sql.Tx, projectID string) error {
	if err := lockOrgOfDatabase(ctx, tx, projectID); err != nil {
		return fmt.Errorf("lock the org of %s: %w", projectID, err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM due_work WHERE kind = 'project' AND project_id = $1 FOR UPDATE`, projectID); err != nil {
		return fmt.Errorf("lock the open job of %s: %w", projectID, err)
	}
	return nil
}

// lockForDelete locks what a delete of the project removes and answers the row's container.
func lockForDelete(tx *sql.Tx, projectID string) (container sql.NullString, err error) {
	if err := lockJob(context.Background(), tx, projectID); err != nil {
		return container, err
	}
	err = tx.QueryRow(`SELECT container_id FROM database_instances WHERE project_id = $1 FOR UPDATE`, projectID).Scan(&container)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return container, fmt.Errorf("lock the database row of %s: %w", projectID, err)
	}
	return container, nil
}
