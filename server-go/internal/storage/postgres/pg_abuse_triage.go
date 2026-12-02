package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abusetriage"
)

const (
	triageDay     = 24 * time.Hour
	triageCapLock = 7560001
)

// triageBucketSQL is PeakBucket in SQL, so the queue filters before it limits.
const triageBucketSQL = `CASE WHEN $1::float8 <= 1 THEN 0 WHEN r.peak <= 0 THEN -1000
	ELSE floor(ln(r.peak) / ln($1::float8) + 1e-9)::int END`

// Queue lists open reviews that have no report at their current peak bucket, oldest activity
// first. A review that was reported at a lower bucket comes back marked for re-triage.
func (s *Store) Queue(ctx context.Context, growth float64, limit int) ([]abusetriage.QueueItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, signal, peak, last_seen, reported IS NOT NULL FROM (
		SELECT r.id, r.signal, r.peak, r.last_seen, `+triageBucketSQL+` AS current_bucket,
			(SELECT max(t.peak_bucket) FROM abuse_triage t
				WHERE t.owner_id = r.owner_id AND t.app_id = r.app_id AND t.bucket = r.bucket AND t.signal = r.signal) AS reported
		FROM abuse_review r WHERE r.status = 'open') pending
		WHERE reported IS NULL OR reported < current_bucket ORDER BY last_seen, id LIMIT $2`, growth, limit)
	if err != nil {
		return nil, fmt.Errorf("triage queue: %w", err)
	}
	defer rows.Close()
	items := []abusetriage.QueueItem{}
	for rows.Next() {
		var item abusetriage.QueueItem
		if err := rows.Scan(&item.ID, &item.Signal, &item.Peak, &item.LastSeen, &item.Retriage); err != nil {
			return nil, err
		}
		item.LastSeen = item.LastSeen.UTC()
		items = append(items, item)
	}
	return items, rows.Err()
}

// appRecord is what the store reads of an app: names and numbers, never a variable's value.
type appRecord struct {
	Image         string   `json:"image"`
	Port          int      `json:"port"`
	InternalPorts []int    `json:"internalPorts"`
	EnvNames      []string `json:"envNames"`
}

const appRecordSQL = `SELECT jsonb_build_object(
	'image', coalesce(doc->>'image', ''),
	'port', coalesce((doc->>'port')::int, 0),
	'internalPorts', coalesce((SELECT jsonb_agg((p->>'port')::int) FROM jsonb_array_elements(coalesce(doc->'internalPorts', '[]'::jsonb)) p), '[]'::jsonb),
	'envNames', coalesce((SELECT jsonb_agg(e->>'name') FROM jsonb_array_elements(coalesce(doc->'env', '[]'::jsonb)) e), '[]'::jsonb))
	FROM apps WHERE project_id = $1 AND id = $2`

// Facts reads what BuildContext reduces for one review. The app's variables come back as names only.
func (s *Store) Facts(ctx context.Context, reviewID int64) (abusetriage.Facts, error) {
	var facts abusetriage.Facts
	var evidence []byte
	var email sql.NullString
	var created sql.NullTime
	var projectID string
	err := s.db.QueryRowContext(ctx, `SELECT r.id, r.signal, r.status, r.tier, r.peak, r.first_seen, r.last_seen, r.evidence,
		r.owner_id, r.project_id, r.project_name, r.app_id, r.app_name, u.email, u.created_at
		FROM abuse_review r LEFT JOIN users u ON u.id = r.owner_id WHERE r.id = $1`, reviewID).Scan(
		&facts.ReviewID, &facts.Signal, &facts.Status, &facts.Tier, &facts.Peak, &facts.FirstSeen, &facts.LastSeen, &evidence,
		&facts.OwnerID, &projectID, &facts.ProjectName, &facts.AppID, &facts.AppName, &email, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return abusetriage.Facts{}, abusetriage.ErrNotFound
	}
	if err != nil {
		return abusetriage.Facts{}, fmt.Errorf("triage facts: %w", err)
	}
	if err := json.Unmarshal(evidence, &facts.Evidence); err != nil {
		return abusetriage.Facts{}, fmt.Errorf("triage facts evidence: %w", err)
	}
	facts.OwnerEmail = email.String
	if created.Valid {
		at := created.Time.UTC()
		facts.OwnerCreatedAt = &at
	}
	facts.FirstSeen, facts.LastSeen = facts.FirstSeen.UTC(), facts.LastSeen.UTC()
	if facts.AppID == "" {
		return facts, nil
	}
	facts.App, err = s.appFacts(ctx, projectID, facts.AppID)
	return facts, err
}

// appFacts is nil when the app was deleted. The database extracts names, so a value never reaches this process.
func (s *Store) appFacts(ctx context.Context, projectID, appID string) (*abusetriage.AppFacts, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, appRecordSQL, projectID, appID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("triage app: %w", err)
	}
	var record appRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, fmt.Errorf("triage app record: %w", err)
	}
	app := &abusetriage.AppFacts{Image: record.Image, EnvNames: record.EnvNames}
	if record.Port > 0 {
		app.Ports = append(app.Ports, record.Port)
	}
	app.Ports = append(app.Ports, record.InternalPorts...)
	return app, nil
}

// SaveReport stores a report and writes its one-line note on the review. It reads the review under a
// lock, so a dismissal landing meanwhile is a conflict, and it never changes the review's status.
func (s *Store) SaveReport(ctx context.Context, reviewID int64, report abusetriage.Report, growth float64, now time.Time, dailyCap int) (abusetriage.Saved, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return abusetriage.Saved{}, fmt.Errorf("begin triage report: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	saved, err := saveReportIn(ctx, tx, reviewID, report, growth, now.UTC(), dailyCap)
	if err != nil {
		return abusetriage.Saved{}, err
	}
	return saved, tx.Commit()
}

type reviewKey struct {
	ownerID, appID, bucket, signal, status string
	peak                                   float64
}

func saveReportIn(ctx context.Context, tx *sql.Tx, reviewID int64, report abusetriage.Report, growth float64, now time.Time, dailyCap int) (abusetriage.Saved, error) {
	var key reviewKey
	err := tx.QueryRowContext(ctx, `SELECT owner_id, app_id, bucket, signal, status, peak FROM abuse_review WHERE id = $1 FOR UPDATE`, reviewID).
		Scan(&key.ownerID, &key.appID, &key.bucket, &key.signal, &key.status, &key.peak)
	if errors.Is(err, sql.ErrNoRows) {
		return abusetriage.Saved{}, abusetriage.ErrNotFound
	}
	if err != nil {
		return abusetriage.Saved{}, fmt.Errorf("read review: %w", err)
	}
	if key.status != "open" {
		return abusetriage.Saved{}, abusetriage.ErrNotOpen
	}
	peakBucket := abusetriage.PeakBucket(key.peak, growth)
	if existing, found, err := existingReport(ctx, tx, key, peakBucket); err != nil || found {
		return abusetriage.Saved{ID: existing, Duplicate: found, Signal: key.signal}, err
	}
	// One cap check at a time, so parallel posts on different reviews cannot all read just under it.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, triageCapLock); err != nil {
		return abusetriage.Saved{}, fmt.Errorf("lock report cap: %w", err)
	}
	var today int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM abuse_triage WHERE at > $1`, now.Add(-triageDay)).Scan(&today); err != nil {
		return abusetriage.Saved{}, fmt.Errorf("count reports: %w", err)
	}
	if today >= dailyCap {
		return abusetriage.Saved{}, abusetriage.ErrDailyCap
	}
	return insertReport(ctx, tx, reviewID, key, peakBucket, report, now)
}

func existingReport(ctx context.Context, tx *sql.Tx, key reviewKey, peakBucket int) (int64, bool, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM abuse_triage WHERE owner_id = $1 AND app_id = $2 AND bucket = $3 AND signal = $4 AND peak_bucket = $5`,
		key.ownerID, key.appID, key.bucket, key.signal, peakBucket).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read report: %w", err)
	}
	return id, true, nil
}

func insertReport(ctx context.Context, tx *sql.Tx, reviewID int64, key reviewKey, peakBucket int, report abusetriage.Report, now time.Time) (abusetriage.Saved, error) {
	sources, err := json.Marshal(report.Sources)
	if err != nil {
		return abusetriage.Saved{}, fmt.Errorf("report sources: %w", err)
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO abuse_triage (review_id, owner_id, app_id, bucket, signal, peak_bucket, at, model, verdict, family, confidence, basis, summary, sources)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) RETURNING id`,
		reviewID, key.ownerID, key.appID, key.bucket, key.signal, peakBucket, now, report.Model, report.Verdict, report.Family,
		report.Confidence, report.Basis, report.Summary, sources).Scan(&id)
	if err != nil {
		return abusetriage.Saved{}, fmt.Errorf("insert report: %w", err)
	}
	note := fmt.Sprintf("%s (%s confidence, %s)\n%s", report.Verdict, report.Confidence, report.Family, report.Summary)
	if _, err := tx.ExecContext(ctx, `UPDATE abuse_review SET triage_note = $2 WHERE id = $1`, reviewID, note); err != nil {
		return abusetriage.Saved{}, fmt.Errorf("write review note: %w", err)
	}
	return abusetriage.Saved{ID: id, Signal: key.signal}, nil
}

// RecordTriageRun stores one heartbeat of the agent's job.
func (s *Store) RecordTriageRun(ctx context.Context, run abusetriage.Run) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO abuse_triage_runs (started_at, finished_at, seen, reported, errors, outcome, error)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, run.StartedAt.UTC(), run.FinishedAt.UTC(), run.Seen, run.Reported, run.Errors, run.Outcome, run.Error); err != nil {
		return fmt.Errorf("record triage run: %w", err)
	}
	return nil
}
