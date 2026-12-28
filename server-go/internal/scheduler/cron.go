package scheduler

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/robfig/cron/v3"
)

// CronRunnerConfig wires the cron runner's collaborators.
type CronRunnerConfig struct {
	DB *sql.DB
	// ProjectID is the project whose database the sweep opened. The registry
	// is tenant-written, so this — not a row's project_id — is the identity
	// every enqueued task carries.
	ProjectID string
	// MinInterval is the finest cadence the platform honours. A schedule
	// asking for less is clipped up to it. Default 1 minute.
	MinInterval time.Duration
	// MaxJobs caps how many registry rows one tick reads. Default 100.
	MaxJobs int
	// MaxArgsBytes caps a registry row's args and schedule. Default matches
	// the public invoke body limit.
	MaxArgsBytes int
	// Functions is the platform's registry of deployed functions. A registry
	// row may only enqueue a module the platform itself deployed for this
	// project; without it nothing is enqueued.
	Functions FunctionChecker
	// Logger is optional; defaults to the std log package.
	Logger *log.Logger
	// IDGen overrides the scheduled-task id generator (tests use a
	// deterministic stub; production uses base32Rand).
	IDGen func() (string, error)
	// Now overrides the clock (tests); production uses time.Now.
	Now func() time.Time
}

// DefaultCronMinInterval is the finest cron cadence the platform runs.
const DefaultCronMinInterval = time.Minute

// DefaultCronMaxJobs caps the registry rows read per project per tick.
const DefaultCronMaxJobs = 100

// CronRunner walks the cron registry and enqueues the next due
// excalibase.excalibase_scheduled_functions row per job. One CronRunner per replica;
// the per-row update to `last_enqueued_at` is the idempotency lock that
// keeps concurrent runners from double-enqueuing.
type CronRunner struct {
	db           *sql.DB
	projectID    string
	minInterval  time.Duration
	maxJobs      int
	maxArgsBytes int
	functions    FunctionChecker
	logger       *log.Logger
	idGen        func() (string, error)
	now          func() time.Time
	parser       cron.Parser
}

func NewCronRunner(c CronRunnerConfig) *CronRunner {
	logger := c.Logger
	if logger == nil {
		logger = log.Default()
	}
	idGen := c.IDGen
	if idGen == nil {
		idGen = base32RandID
	}
	minInterval := c.MinInterval
	if minInterval <= 0 {
		minInterval = DefaultCronMinInterval
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	maxJobs := c.MaxJobs
	if maxJobs <= 0 {
		maxJobs = DefaultCronMaxJobs
	}
	maxArgs := c.MaxArgsBytes
	if maxArgs <= 0 {
		maxArgs = DefaultMaxArgsBytes
	}
	return &CronRunner{
		db:           c.DB,
		projectID:    c.ProjectID,
		minInterval:  minInterval,
		maxJobs:      maxJobs,
		maxArgsBytes: maxArgs,
		functions:    c.Functions,
		logger:       logger,
		idGen:        idGen,
		now:          now,
		// The deploy-time check parses with the same parser, so every
		// schedule a deploy accepts is one the runner can run.
		parser: cronExpressionParser,
	}
}

// Run polls every minute (matches the typical cron granularity) until the
// context is cancelled. The per-iteration cadence is intentionally fixed
// at 60s because that's the smallest granularity the standard 5-field
// cron expression can express anyway.
func (cr *CronRunner) Run(ctx context.Context) error {
	t := time.NewTicker(60 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if err := cr.Tick(ctx); err != nil {
				cr.logger.Printf("scheduler.CronRunner tick: %v", err)
			}
		}
	}
}

// cronListSQL reads one project's registry. Every column it returns is
// tenant-written, so the bounds are in the WHERE clause: a row that would
// not pass the Go-side checks anyway is never read into memory, and neither
// is an enormous args or schedule payload. The registry has no status
// column, so an out-of-bounds row is simply not walked — the next deploy
// rewrites it.
const cronListSQL = `
		SELECT name, project_id, module_name, export_name, args, schedule, last_enqueued_at
		  FROM excalibase.excalibase_cron_jobs
		 WHERE project_id = $1
		   AND octet_length(args::text) <= $3
		   AND octet_length(schedule::text) <= $3
		   AND length(name) <= $4
		   AND length(module_name) <= $5
		   AND length(export_name) <= $6
		 ORDER BY name
		 LIMIT $2
	`

// CronSweep is what one walk of a project's registry found.
type CronSweep struct {
	// Enqueued is the earliest due time of a task this walk added; zero when none.
	Enqueued time.Time
	// Next is when a job next needs enqueuing again: the earliest last_enqueued_at
	// still ahead among the jobs the platform accepts; zero when there are none.
	Next time.Time
	// Failures counts jobs whose enqueue failed; the caller should look again soon.
	Failures int
}

// Tick walks the registry once. Exported so tests can drive a deterministic
// cycle without waiting for the 60s ticker.
func (cr *CronRunner) Tick(ctx context.Context) error {
	_, err := cr.Sweep(ctx)
	return err
}

// Sweep walks the registry and enqueues each job whose next due time has
// arrived since `last_enqueued_at`, and reports what it did.
func (cr *CronRunner) Sweep(ctx context.Context) (CronSweep, error) {
	var sweep CronSweep
	rows, err := cr.db.QueryContext(ctx, cronListSQL,
		cr.projectID, cr.maxJobs,
		cr.maxArgsBytes, maxCronNameLen, maxModuleNameLen, maxExportNameLen)
	if err != nil {
		return sweep, fmt.Errorf("list cron jobs: %w", err)
	}
	defer rows.Close()
	now := cr.now()
	for rows.Next() {
		var (
			name, projectID, moduleName, exportName string
			args, scheduleRaw                       []byte
			lastEnqueued                            sql.NullTime
		)
		if err := rows.Scan(&name, &projectID, &moduleName, &exportName, &args, &scheduleRaw, &lastEnqueued); err != nil {
			return sweep, fmt.Errorf("scan cron row: %w", err)
		}
		admitted, err := cr.admissible(name, projectID, moduleName, exportName)
		if err != nil {
			cr.logger.Printf("scheduler: cron %s of %s, function %s, waits: %v", name, cr.projectID, moduleName, err)
			if errors.Is(err, ErrRecordUnreadable) {
				// Not a failed walk, which due work answers with a growing wait for every job.
				sweep.Next = earlierOf(sweep.Next, now.Add(cr.minInterval))
				continue
			}
			sweep.Failures++
			break // the jobs left are read on the sweep this one asks for
		}
		if !admitted {
			continue
		}
		// A run is already queued for the future: the next one is computed
		// only after it passes, or a moving "now" re-enqueues every tick.
		// One due within a moment counts as passed: a sweep a little early must not cost the job a period.
		if lastEnqueued.Valid && lastEnqueued.Time.After(now.Add(cr.sweepSlack())) {
			sweep.Next = earlierOf(sweep.Next, lastEnqueued.Time)
			continue
		}
		nextDue, ok := cr.nextEnqueue(projectID, name, scheduleRaw, cr.countFrom(lastEnqueued, now), lastEnqueued)
		if !ok {
			continue
		}
		cr.enqueueDue(ctx, &sweep, cronJob{name: name, moduleName: moduleName, exportName: exportName, args: args, lastRead: lastEnqueued}, nextDue)
	}
	return sweep, rows.Err()
}

// enqueueDue queues one job's next run and records it in the sweep.
func (cr *CronRunner) enqueueDue(ctx context.Context, sweep *CronSweep, job cronJob, nextDue time.Time) {
	enqueued, err := cr.enqueue(ctx, job, nextDue)
	if err != nil {
		cr.logger.Printf("scheduler: cron %s/%s enqueue: %v", cr.projectID, job.name, err)
		sweep.Failures++
		return
	}
	if enqueued {
		sweep.Enqueued = earlierOf(sweep.Enqueued, nextDue)
		sweep.Next = earlierOf(sweep.Next, nextDue)
	}
}

// earlierOf is the sooner of two times, where a zero time means none.
func earlierOf(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

// admissible applies the rules for tenant-written registry rows: the row may
// only speak for the project whose database this is, through plain
// identifiers, and only name a module the platform deployed for it (anything
// else fills the queue with rows the worker must refuse, at the tenant's
// chosen cadence).
func (cr *CronRunner) admissible(name, projectID, moduleName, exportName string) (bool, error) {
	if projectID != cr.projectID {
		cr.logger.Printf("scheduler: cron %s refused: names another project", name)
		return false, nil
	}
	if !validModuleName(moduleName) || !validExportName(exportName) {
		cr.logger.Printf("scheduler: cron %s refused: module or export is not an identifier", name)
		return false, nil
	}
	return cr.deployed(name, moduleName)
}

// maxSweepSlack is how early a sweep may come and still queue the next run.
const maxSweepSlack = 10 * time.Second

func (cr *CronRunner) sweepSlack() time.Duration {
	return min(maxSweepSlack, cr.minInterval/4)
}

// countFrom is the moment the next run is counted from: the last queued run while the runs keep their beat,
// so a sweep's own lateness does not add up, and now once a whole minimum interval has been missed.
func (cr *CronRunner) countFrom(lastEnqueued sql.NullTime, now time.Time) time.Time {
	if lastEnqueued.Valid && now.Sub(lastEnqueued.Time) < cr.minInterval {
		return lastEnqueued.Time
	}
	return now
}

// kindInterval is the schedule counted from a moment; every other kind has its own times.
const kindInterval = "interval"

// nextEnqueue parses a registry schedule and returns the due time after from,
// clipped to the platform minimum cadence.
func (cr *CronRunner) nextEnqueue(projectID, name string, scheduleRaw []byte, from time.Time, lastRun sql.NullTime) (time.Time, bool) {
	var schedule struct {
		Kind       string `json:"kind"`
		Expression string `json:"expression,omitempty"`
		Hours      int    `json:"hours,omitempty"`
		Minutes    int    `json:"minutes,omitempty"`
		Seconds    int    `json:"seconds,omitempty"`
		HourUTC    int    `json:"hourUTC,omitempty"`
		MinuteUTC  int    `json:"minuteUTC,omitempty"`
	}
	if err := json.Unmarshal(scheduleRaw, &schedule); err != nil {
		cr.logger.Printf("scheduler: cron %s/%s bad schedule: %v", projectID, name, err)
		return time.Time{}, false
	}
	nextDue, ok := nextDueAt(schedule, from, cr.parser)
	if !ok {
		cr.logger.Printf("scheduler: cron %s/%s unsupported schedule kind=%q", projectID, name, schedule.Kind)
		return time.Time{}, false
	}
	// A schedule finer than the platform minimum is clipped: the cadence
	// a tenant asks for cannot set the platform's load.
	// An interval is counted from "from". A calendar schedule has its own times, so only two runs are kept
	// apart: after a gap it returns to them.
	earliest := from.Add(cr.minInterval)
	if schedule.Kind != kindInterval {
		earliest = time.Time{}
		if lastRun.Valid {
			earliest = lastRun.Time.Add(cr.minInterval)
		}
	}
	if nextDue.Before(earliest) {
		nextDue = earliest
	}
	// The database keeps microseconds; report the time the row will hold.
	return nextDue.Round(time.Microsecond), true
}

// deployed asks the platform registry whether this project has the module.
// A registry that is absent means no; one that cannot answer is the error.
func (cr *CronRunner) deployed(name, moduleName string) (bool, error) {
	if cr.functions == nil {
		cr.logger.Printf("scheduler: cron %s refused: no function registry wired", name)
		return false, nil
	}
	known, err := cr.functions.HasFunction(cr.projectID, moduleName)
	if err != nil {
		return false, err
	}
	if !known {
		cr.logger.Printf("scheduler: cron %s refused: no such function is deployed", name)
	}
	return known, nil
}

// cronJob is one registry row being enqueued, with the last_enqueued_at it was read at.
type cronJob struct {
	name, moduleName, exportName string
	args                         json.RawMessage
	lastRead                     sql.NullTime
}

// enqueue adds the job's next task, but only if no other runner has advanced
// last_enqueued_at since this one read it: the compare-and-set on that column is
// what keeps two runners from both enqueuing one due job. It reports whether
// this runner won.
func (cr *CronRunner) enqueue(ctx context.Context, job cronJob, nextDue time.Time) (bool, error) {
	projectID := cr.projectID
	tx, err := cr.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
		UPDATE excalibase.excalibase_cron_jobs
		   SET last_enqueued_at = $3
		 WHERE project_id = $1 AND name = $2
		   AND last_enqueued_at IS NOT DISTINCT FROM $4
	`, projectID, job.name, nextDue, job.lastRead)
	if err != nil {
		return false, fmt.Errorf("bump last_enqueued_at: %w", err)
	}
	if won, err := res.RowsAffected(); err != nil || won == 0 {
		return false, err
	}
	id, err := cr.idGen()
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO excalibase.excalibase_scheduled_functions
		  (id, project_id, module_name, export_name, args, scheduled_for, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'pending')
	`, id, projectID, job.moduleName, job.exportName, job.args, nextDue); err != nil {
		return false, fmt.Errorf("insert task: %w", err)
	}
	return true, tx.Commit()
}

// nextDueAt translates a registry schedule into the absolute timestamp
// at which the next enqueue must fire. Returns (time, true) on a known
// schedule kind; (zero, false) otherwise.
//
// The 4 supported kinds mirror the lib's `cronJobs()` registry:
//
//   - cron       — 5-field expression, parsed by robfig/cron;
//   - interval   — fixed period in (hours, minutes, seconds);
//   - daily      — fires once a day at (hourUTC, minuteUTC);
//   - hourly     — fires every hour at (minuteUTC).
//
// All times are UTC.
func nextDueAt(s struct {
	Kind       string `json:"kind"`
	Expression string `json:"expression,omitempty"`
	Hours      int    `json:"hours,omitempty"`
	Minutes    int    `json:"minutes,omitempty"`
	Seconds    int    `json:"seconds,omitempty"`
	HourUTC    int    `json:"hourUTC,omitempty"`
	MinuteUTC  int    `json:"minuteUTC,omitempty"`
}, now time.Time, parser cron.Parser) (time.Time, bool) {
	switch s.Kind {
	case "cron":
		sched, err := parser.Parse(s.Expression)
		if err != nil {
			return time.Time{}, false
		}
		return sched.Next(now), true
	case kindInterval:
		d := time.Duration(s.Hours)*time.Hour +
			time.Duration(s.Minutes)*time.Minute +
			time.Duration(s.Seconds)*time.Second
		if d <= 0 {
			return time.Time{}, false
		}
		return now.Add(d), true
	case "daily":
		next := nextDailyUTC(now, s.HourUTC, s.MinuteUTC)
		return next, true
	case "hourly":
		next := nextHourlyUTC(now, s.MinuteUTC)
		return next, true
	default:
		return time.Time{}, false
	}
}

// nextDailyUTC returns the next time today (or tomorrow if already past)
// at which (hourUTC, minuteUTC) occurs. UTC always.
func nextDailyUTC(now time.Time, hourUTC, minuteUTC int) time.Time {
	utc := now.UTC()
	candidate := time.Date(utc.Year(), utc.Month(), utc.Day(), hourUTC, minuteUTC, 0, 0, time.UTC)
	if !candidate.After(utc) {
		candidate = candidate.Add(24 * time.Hour)
	}
	return candidate
}

// nextHourlyUTC returns the next time within the next hour at which
// minute=minuteUTC occurs.
func nextHourlyUTC(now time.Time, minuteUTC int) time.Time {
	utc := now.UTC()
	candidate := time.Date(utc.Year(), utc.Month(), utc.Day(), utc.Hour(), minuteUTC, 0, 0, time.UTC)
	if !candidate.After(utc) {
		candidate = candidate.Add(1 * time.Hour)
	}
	return candidate
}

// base32RandID produces a 30-character base32 token (matches the runtime's
// runtime/ids.ts shape exactly).
const base32Alphabet = "abcdefghijklmnopqrstuvwxyz234567"

// randRead is the entropy source, replaceable in tests.
var randRead = rand.Read

func base32RandID() (string, error) {
	var buf [30]byte
	if _, err := randRead(buf[:]); err != nil {
		// A guessable task id is worse than no task: refuse rather than
		// fall back to anything derived from the clock.
		return "", fmt.Errorf("generate task id: %w", err)
	}
	for i, b := range buf {
		buf[i] = base32Alphabet[int(b)&31]
	}
	return string(buf[:]), nil
}
