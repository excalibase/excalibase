package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/netmeter"
)

// ErrReviewNotOpen is a dismissal of a review that is unknown or already closed.
var ErrReviewNotOpen = behaviour.ErrReviewNotOpen

// RecordFinding stores a finding by these rules: one open review per owner,
// app and signal, whose repeats only move its last-seen time, peak and
// evidence; a finding inside a dismissal's mute is dropped unless it has grown
// GrowthFactor times past the dismissed peak; anything else opens a review.
func (s *Store) RecordFinding(ctx context.Context, f behaviour.Finding, now time.Time, rules behaviour.Rules) (behaviour.Outcome, error) {
	if !behaviour.ValidEvidence(f.Evidence) {
		return "", errors.New("review evidence may carry only the fixed numeric keys")
	}
	evidence, err := json.Marshal(f.Evidence)
	if err != nil {
		return "", fmt.Errorf("review evidence: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin review: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	outcome, err := recordFindingIn(ctx, tx, f, evidence, now.UTC(), rules)
	if err != nil {
		return "", err
	}
	return outcome, tx.Commit()
}

const touchOpenReviewSQL = `UPDATE abuse_review SET last_seen = $4, peak = GREATEST(peak, $5), evidence = $6,
	org_id = $7, project_id = $8, project_name = $9, app_name = $10, tier = $11
	WHERE owner_id = $1 AND app_id = $2 AND signal = $3 AND bucket = $12 AND status = 'open'`

const insertReviewSQL = `INSERT INTO abuse_review (owner_id, org_id, project_id, project_name, app_id, app_name, tier, signal, first_seen, last_seen, peak, evidence, bucket)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$9,$10,$11,$12)
	ON CONFLICT (owner_id, app_id, bucket, signal) WHERE status = 'open' DO UPDATE SET last_seen = EXCLUDED.last_seen,
		peak = GREATEST(abuse_review.peak, EXCLUDED.peak), evidence = EXCLUDED.evidence
	RETURNING (xmax = 0), id`

// reviewBucket is the tier an owner-level finding was judged on; an app's finding has none, so an upgrade does not split it.
func reviewBucket(f behaviour.Finding) string {
	if f.AppID != "" {
		return ""
	}
	return f.Tier
}

func recordFindingIn(ctx context.Context, tx *sql.Tx, f behaviour.Finding, evidence []byte, now time.Time, rules behaviour.Rules) (behaviour.Outcome, error) {
	touched, err := tx.ExecContext(ctx, touchOpenReviewSQL, f.OwnerID, f.AppID, f.Signal, now, f.Magnitude, evidence,
		f.OrgID, f.ProjectID, f.ProjectName, f.AppName, f.Tier, reviewBucket(f))
	if err != nil {
		return "", fmt.Errorf("update review: %w", err)
	}
	if rows, _ := touched.RowsAffected(); rows > 0 {
		return behaviour.OutcomeUpdated, nil
	}
	var dismissedPeak float64
	var muteUntil sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT dismissed_peak, mute_until FROM abuse_review
		WHERE owner_id = $1 AND app_id = $2 AND signal = $3 AND bucket = $4 AND status = 'dismissed'
		ORDER BY dismissed_at DESC LIMIT 1`, f.OwnerID, f.AppID, f.Signal, reviewBucket(f)).Scan(&dismissedPeak, &muteUntil)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("read dismissal: %w", err)
	}
	if err == nil && muteUntil.Valid && now.Before(muteUntil.Time) && f.Magnitude < dismissedPeak*rules.GrowthFactor {
		return behaviour.OutcomeSuppressed, nil
	}
	var inserted bool
	var reviewID int64
	if err := tx.QueryRowContext(ctx, insertReviewSQL, f.OwnerID, f.OrgID, f.ProjectID, f.ProjectName, f.AppID, f.AppName, f.Tier,
		f.Signal, now, f.Magnitude, evidence, reviewBucket(f)).Scan(&inserted, &reviewID); err != nil {
		return "", fmt.Errorf("insert review: %w", err)
	}
	if !inserted {
		return behaviour.OutcomeUpdated, nil
	}
	if err := appendReviewEvent(ctx, tx, reviewEntry{reviewID: reviewID, at: now, action: behaviour.EventOpened, evidence: evidence}); err != nil {
		return "", err
	}
	return behaviour.OutcomeOpened, nil
}

// DismissReviews closes open reviews and mutes each key for the mute days, or until
// the finding grows past the peak it had when dismissed. All of them or none:
// a review that is not open refuses the lot. The reviews are locked in id order, so two
// overlapping dismissals cannot deadlock, and each event row and audit row is written in
// the same transaction.
func (s *Store) DismissReviews(ctx context.Context, d behaviour.Dismissal) error {
	now := d.Now.UTC()
	ids := slices.Sorted(slices.Values(d.IDs))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin dismiss: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		if err := dismissOne(ctx, tx, id, d, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func dismissOne(ctx context.Context, tx *sql.Tx, id int64, d behaviour.Dismissal, now time.Time) error {
	var evidence []byte
	err := tx.QueryRowContext(ctx, `UPDATE abuse_review SET status = 'dismissed', dismissed_at = $2, dismissed_by = $3,
		dismissed_peak = peak, mute_until = $4 WHERE id = $1 AND status = 'open' RETURNING evidence`,
		id, now, d.Actor, now.Add(time.Duration(d.MuteDays)*24*time.Hour)).Scan(&evidence)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrReviewNotOpen
	}
	if err != nil {
		return fmt.Errorf("dismiss review: %w", err)
	}
	if err := appendReviewEvent(ctx, tx, reviewEntry{reviewID: id, at: now, actor: d.Actor, action: behaviour.EventDismissed, note: d.Reason, evidence: evidence}); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_log (user_id, action, resource, resource_id, details, ip_address, timestamp)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		d.Actor, behaviour.AuditActionDismiss, behaviour.AuditResourceReview, strconv.FormatInt(id, 10), d.Reason, d.ActorIP, now)
	if err != nil {
		return fmt.Errorf("audit dismiss: %w", err)
	}
	return nil
}

// reviewEntry is one row of a review's audit trail.
type reviewEntry struct {
	reviewID            int64
	at                  time.Time
	actor, action, note string
	evidence            []byte
}

func appendReviewEvent(ctx context.Context, tx *sql.Tx, entry reviewEntry) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO abuse_review_events (review_id, at, actor, action, note, evidence)
		VALUES ($1, $2, $3, $4, $5, $6)`, entry.reviewID, entry.at, entry.actor, entry.action, entry.note, entry.evidence); err != nil {
		return fmt.Errorf("record review event: %w", err)
	}
	return nil
}

// ListReviewEvents reads a review's audit trail, oldest first.
func (s *Store) ListReviewEvents(ctx context.Context, reviewID int64) ([]behaviour.ReviewEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, review_id, at, actor, action, note, evidence
		FROM abuse_review_events WHERE review_id = $1 ORDER BY id`, reviewID)
	if err != nil {
		return nil, fmt.Errorf("list review events: %w", err)
	}
	defer rows.Close()
	var out []behaviour.ReviewEvent
	for rows.Next() {
		var event behaviour.ReviewEvent
		var evidence []byte
		if err := rows.Scan(&event.ID, &event.ReviewID, &event.At, &event.Actor, &event.Action, &event.Note, &evidence); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(evidence, &event.Evidence); err != nil {
			return nil, fmt.Errorf("review event %d evidence: %w", event.ID, err)
		}
		event.At = event.At.UTC()
		out = append(out, event)
	}
	return out, rows.Err()
}

// ListReviews reads up to limit reviews (0 reads every one), newest activity first, and how many match in all;
// an empty status reads every status, and untriaged keeps only those with no triage note.
func (s *Store) ListReviews(ctx context.Context, status string, untriaged bool, limit int) ([]behaviour.Review, int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.owner_id, COALESCE(u.email, ''), r.org_id, r.project_id, r.project_name, r.app_id, r.app_name, r.tier, r.signal, r.status,
		r.first_seen, r.last_seen, r.peak, r.evidence, r.triage_note, r.dismissed_at, r.dismissed_by, r.dismissed_peak, r.mute_until, COUNT(*) OVER()
		FROM abuse_review r LEFT JOIN users u ON u.id = r.owner_id
		WHERE ($1 = '' OR r.status = $1) AND (NOT $2 OR r.triage_note IS NULL) ORDER BY r.last_seen DESC, r.id DESC LIMIT NULLIF($3, 0)`, status, untriaged, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("list reviews: %w", err)
	}
	defer rows.Close()
	var out []behaviour.Review
	total := 0
	for rows.Next() {
		var r behaviour.Review
		var evidence []byte
		var dismissedAt, muteUntil sql.NullTime
		if err := rows.Scan(&r.ID, &r.OwnerID, &r.OwnerEmail, &r.OrgID, &r.ProjectID, &r.ProjectName, &r.AppID, &r.AppName, &r.Tier, &r.Signal, &r.Status,
			&r.FirstSeen, &r.LastSeen, &r.Peak, &evidence, &r.TriageNote, &dismissedAt, &r.DismissedBy, &r.DismissedPeak, &muteUntil, &total); err != nil {
			return nil, 0, err
		}
		if err := json.Unmarshal(evidence, &r.Evidence); err != nil {
			return nil, 0, fmt.Errorf("review %d evidence: %w", r.ID, err)
		}
		r.FirstSeen, r.LastSeen = r.FirstSeen.UTC(), r.LastSeen.UTC()
		if dismissedAt.Valid {
			at := dismissedAt.Time.UTC()
			r.DismissedAt = &at
		}
		if muteUntil.Valid {
			until := muteUntil.Time.UTC()
			r.MuteUntil = &until
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// PruneReviews drops dismissed reviews older than the retention. Open and
// actioned ones stay: an actioned review is the record of why an account was acted on.
func (s *Store) PruneReviews(ctx context.Context, now time.Time, dismissedRetentionDays int) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM abuse_review WHERE status = 'dismissed' AND dismissed_at < $1`,
		now.UTC().Add(-time.Duration(dismissedRetentionDays)*24*time.Hour))
	if err != nil {
		return fmt.Errorf("prune reviews: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM behaviour_runs WHERE started_at < $1`, now.UTC().Add(-runRetention)); err != nil {
		return fmt.Errorf("prune runs: %w", err)
	}
	return nil
}

// RecentNetMinutes reads every app's minute rows since a time, oldest first.
func (s *Store) RecentNetMinutes(ctx context.Context, since time.Time) ([]netmeter.Sample, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ts, project_id, app_id, instances, rx_bps, tx_bps, max_instance_tx_bps, owner_id, tier
		FROM app_net_samples WHERE ts >= $1 ORDER BY ts`, since.UTC())
	if err != nil {
		return nil, fmt.Errorf("recent net minutes: %w", err)
	}
	defer rows.Close()
	var out []netmeter.Sample
	for rows.Next() {
		var sample netmeter.Sample
		if err := rows.Scan(&sample.At, &sample.ProjectID, &sample.AppID, &sample.Instances, &sample.RxBps, &sample.TxBps, &sample.MaxInstanceTxBps, &sample.OwnerID, &sample.Tier); err != nil {
			return nil, err
		}
		sample.At = sample.At.UTC()
		out = append(out, sample)
	}
	return out, rows.Err()
}

// RecentNetHours folds the minute rows since a time into one row per app and
// hour, each the average of the minutes that exist in it.
func (s *Store) RecentNetHours(ctx context.Context, since time.Time) ([]netmeter.Hourly, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT date_trunc('hour', ts AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', project_id, app_id,
		COUNT(*), AVG(rx_bps), AVG(tx_bps), MAX(tx_bps), MAX(max_instance_tx_bps), MAX(owner_id), MAX(tier)
		FROM app_net_samples WHERE ts >= $1 GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, since.UTC())
	if err != nil {
		return nil, fmt.Errorf("recent net hours: %w", err)
	}
	defer rows.Close()
	var out []netmeter.Hourly
	for rows.Next() {
		var hour netmeter.Hourly
		if err := rows.Scan(&hour.Hour, &hour.ProjectID, &hour.AppID, &hour.Samples, &hour.AvgRxBps, &hour.AvgTxBps,
			&hour.MaxTxBps, &hour.MaxInstanceTxBps, &hour.OwnerID, &hour.Tier); err != nil {
			return nil, err
		}
		hour.Hour = hour.Hour.UTC()
		out = append(out, hour)
	}
	return out, rows.Err()
}

// volumeSQL adds up bytes per app from the minute rows (24 hours) and from
// the hourly rows plus the minutes of hours not rolled up yet (30 days). The
// two parts of the month never overlap: an hour is rolled up whole, and only
// minutes after the last rolled hour are counted from the minute table.
const volumeSQL = `
	SELECT project_id, app_id, 'day', SUM(tx_bps * 60), SUM(rx_bps * 60), MAX(owner_id), MAX(tier)
	FROM app_net_samples WHERE ts >= $1 GROUP BY project_id, app_id
	UNION ALL
	SELECT project_id, app_id, 'month', SUM(avg_tx_bps * samples * 60), SUM(avg_rx_bps * samples * 60), MAX(owner_id), MAX(tier)
	FROM app_net_hourly WHERE hour >= $2 GROUP BY project_id, app_id
	UNION ALL
	SELECT project_id, app_id, 'month', SUM(tx_bps * 60), SUM(rx_bps * 60), MAX(owner_id), MAX(tier)
	FROM app_net_samples
	WHERE ts >= $2 AND ts >= COALESCE((SELECT MAX(hour) + INTERVAL '1 hour' FROM app_net_hourly), '-infinity'::timestamptz)
	GROUP BY project_id, app_id`

// NetVolumes is each app's bytes sent and received over the last 24 hours and 30 days.
func (s *Store) NetVolumes(ctx context.Context, now time.Time) ([]behaviour.AppVolume, error) {
	rows, err := s.db.QueryContext(ctx, volumeSQL, now.UTC().Add(-24*time.Hour), now.UTC().Add(-30*24*time.Hour))
	if err != nil {
		return nil, fmt.Errorf("net volumes: %w", err)
	}
	defer rows.Close()
	type key struct{ project, app string }
	byApp := map[key]*behaviour.AppVolume{}
	var order []key
	for rows.Next() {
		var project, app, period, owner, tier string
		var tx, rx float64
		if err := rows.Scan(&project, &app, &period, &tx, &rx, &owner, &tier); err != nil {
			return nil, err
		}
		id := key{project, app}
		volume := byApp[id]
		if volume == nil {
			volume = &behaviour.AppVolume{ProjectID: project, AppID: app}
			byApp[id] = volume
			order = append(order, id)
		}
		if volume.OwnerID == "" {
			volume.OwnerID, volume.Tier = owner, tier
		}
		if period == "day" {
			volume.TxDay, volume.RxDay = tx, rx
		} else {
			volume.Tx30d += tx
			volume.Rx30d += rx
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]behaviour.AppVolume, 0, len(order))
	for _, id := range order {
		out = append(out, *byApp[id])
	}
	return out, nil
}

// projectOwnersSQL reads the owner of every project id an app or a database uses, a project
// container with no database included.
const projectOwnersSQL = `SELECT x.project_id, o.owner_id, o.tier
	FROM (SELECT project_id, org_id FROM database_instances
	      UNION
	      SELECT a.project_id, COALESCE(pc.org_id, d.org_id) FROM apps a
	LEFT JOIN projects pc ON pc.id = COALESCE(a.container_id, a.project_id)
	LEFT JOIN database_instances d ON d.project_id = a.project_id) x
	JOIN orgs o ON o.id = x.org_id`

// directoryAppsSQL reads every app with its org through its container, else its database.
const directoryAppsSQL = `SELECT a.project_id, a.id, a.name, a.status, a.updated_at, COALESCE(d.project_name, pc.name, ''), o.id, o.owner_id, o.tier
	FROM apps a
	LEFT JOIN projects pc ON pc.id = COALESCE(a.container_id, a.project_id)
	LEFT JOIN database_instances d ON d.project_id = a.project_id JOIN orgs o ON o.id = COALESCE(pc.org_id, d.org_id) ORDER BY a.project_id, a.id`

// ProjectOwners is each project's owner and tier now, for the meter to stamp on its samples.
func (s *Store) ProjectOwners(ctx context.Context) (map[string]netmeter.Owner, error) {
	rows, err := s.db.QueryContext(ctx, projectOwnersSQL)
	if err != nil {
		return nil, fmt.Errorf("project owners: %w", err)
	}
	defer rows.Close()
	owners := map[string]netmeter.Owner{}
	for rows.Next() {
		var project string
		var owner netmeter.Owner
		if err := rows.Scan(&project, &owner.ID, &owner.Tier); err != nil {
			return nil, err
		}
		owner.Tier = strings.ToLower(owner.Tier)
		owners[project] = owner
	}
	return owners, rows.Err()
}

// ReviewDirectory names every live app and every project with its owner, org
// and tier, as the detector needs to attribute traffic. A project the owner
// has deleted is not here; its past findings keep their own snapshot.
func (s *Store) ReviewDirectory(ctx context.Context) ([]behaviour.Subject, map[string]behaviour.Subject, error) {
	projects := map[string]behaviour.Subject{}
	rows, err := s.db.QueryContext(ctx, `SELECT di.project_id, COALESCE(di.project_name, ''), di.org_id, o.owner_id, o.tier
		FROM database_instances di JOIN orgs o ON o.id = di.org_id`)
	if err != nil {
		return nil, nil, fmt.Errorf("directory projects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var subject behaviour.Subject
		if err := rows.Scan(&subject.ProjectID, &subject.ProjectName, &subject.OrgID, &subject.OwnerID, &subject.Tier); err != nil {
			return nil, nil, err
		}
		subject.Tier = strings.ToLower(subject.Tier)
		projects[subject.ProjectID] = subject
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	appRows, err := s.db.QueryContext(ctx, directoryAppsSQL)
	if err != nil {
		return nil, nil, fmt.Errorf("directory apps: %w", err)
	}
	defer appRows.Close()
	var apps []behaviour.Subject
	for appRows.Next() {
		var subject behaviour.Subject
		var status string
		var updatedAt time.Time
		if err := appRows.Scan(&subject.ProjectID, &subject.AppID, &subject.AppName, &status, &updatedAt,
			&subject.ProjectName, &subject.OrgID, &subject.OwnerID, &subject.Tier); err != nil {
			return nil, nil, err
		}
		subject.Tier = strings.ToLower(subject.Tier)
		if _, ok := projects[subject.ProjectID]; !ok {
			project := subject
			project.AppID, project.AppName = "", ""
			projects[subject.ProjectID] = project
		}
		if status == string(domain.StatusActive) {
			subject.RunningSince = updatedAt.UTC()
		}
		apps = append(apps, subject)
	}
	return apps, projects, appRows.Err()
}

// ProjectSubject is one project with its org, owner and tier now, for a review row about it.
func (s *Store) ProjectSubject(ctx context.Context, projectID string) (behaviour.Subject, bool, error) {
	var subject behaviour.Subject
	err := s.db.QueryRowContext(ctx, `SELECT x.project_id, x.name, x.org_id, o.owner_id, o.tier FROM (
			SELECT project_id, COALESCE(project_name, '') AS name, org_id, 1 AS rank FROM database_instances WHERE project_id = $1
			UNION ALL
			SELECT id, name, org_id, 2 FROM projects WHERE id = $1
			UNION ALL
			SELECT a.project_id, pc.name, pc.org_id, 3 FROM apps a JOIN projects pc ON pc.id = COALESCE(a.container_id, a.project_id) WHERE a.project_id = $1
			ORDER BY rank LIMIT 1) x JOIN orgs o ON o.id = x.org_id`, projectID).
		Scan(&subject.ProjectID, &subject.ProjectName, &subject.OrgID, &subject.OwnerID, &subject.Tier)
	if errors.Is(err, sql.ErrNoRows) {
		return subject, false, nil
	}
	if err != nil {
		return subject, false, fmt.Errorf("project subject: %w", err)
	}
	subject.Tier = strings.ToLower(subject.Tier)
	return subject, true, nil
}

// runRetention is how long the run ledger is kept.
const runRetention = 14 * 24 * time.Hour

// RecordRun writes one detection run to the ledger.
func (s *Store) RecordRun(ctx context.Context, run behaviour.Run) error {
	unmeasured := run.Unmeasured
	if unmeasured == nil {
		unmeasured = []behaviour.Unmeasured{}
	}
	listed, err := json.Marshal(unmeasured)
	if err != nil {
		return fmt.Errorf("run ledger: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO behaviour_runs (started_at, ended_at, outcome, stage, error, unmeasured_count, unmeasured)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, run.StartedAt.UTC(), run.EndedAt.UTC(), run.Outcome, run.Stage, run.Error, run.UnmeasuredCount, listed); err != nil {
		return fmt.Errorf("record run: %w", err)
	}
	return nil
}

// LatestRunState reads the newest run and, when it failed, when the unbroken
// streak of failures began (the first failure after the last ok run).
func (s *Store) LatestRunState(ctx context.Context) (behaviour.RunState, error) {
	var state behaviour.RunState
	var run behaviour.Run
	var listed []byte
	err := s.db.QueryRowContext(ctx, `SELECT started_at, ended_at, outcome, stage, error, unmeasured_count, unmeasured
		FROM behaviour_runs ORDER BY id DESC LIMIT 1`).Scan(&run.StartedAt, &run.EndedAt, &run.Outcome, &run.Stage, &run.Error, &run.UnmeasuredCount, &listed)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("latest run: %w", err)
	}
	if err := json.Unmarshal(listed, &run.Unmeasured); err != nil {
		return state, fmt.Errorf("latest run unmeasured: %w", err)
	}
	run.StartedAt, run.EndedAt = run.StartedAt.UTC(), run.EndedAt.UTC()
	state.Latest = &run
	if run.Outcome != behaviour.RunFailed {
		return state, nil
	}
	var since sql.NullTime
	if err := s.db.QueryRowContext(ctx, `SELECT MIN(started_at) FROM behaviour_runs
		WHERE id > COALESCE((SELECT MAX(id) FROM behaviour_runs WHERE outcome = 'ok'), 0)`).Scan(&since); err != nil {
		return state, fmt.Errorf("failing since: %w", err)
	}
	if since.Valid {
		at := since.Time.UTC()
		state.FailingSince = &at
	}
	return state, nil
}
