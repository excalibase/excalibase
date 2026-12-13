package postgres

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// meterSlot is the credit meter's sample slot; stretchRound is what an awake
// stretch of a serverless database is rounded up to.
const (
	stateAsleep  = "asleep"
	meterSlot    = 5 * time.Minute
	stretchRound = time.Minute
)

// stateEvent is one recorded change of a serverless database's sleep state.
// Only 'asleep' stops the compute meter: sleeping, awake and a dropped route
// (recorded as awake) all count.
type stateEvent struct {
	state string
	at    time.Time
}

type stretch struct {
	start, end time.Time
	known      bool // the start was recorded, so the stretch rounds up
	open       bool
}

// awakeShare is how long the database is billed as awake inside [from, to):
// each awake stretch is rounded up to a whole minute, an open one runs to the
// end of the window, and the slot cuts it without counting any part twice.
// events are ordered by time; none at all means awake throughout.
func awakeShare(events []stateEvent, from, to time.Time) time.Duration {
	stretches := awakeStretches(events)
	var total time.Duration
	for i, s := range stretches {
		end := s.end
		switch {
		case s.open:
			end = to
		case s.known:
			end = s.start.Add(roundUp(s.end.Sub(s.start), stretchRound))
		}
		if i+1 < len(stretches) && end.After(stretches[i+1].start) {
			end = stretches[i+1].start
		}
		total += overlap(s.start, end, from, to)
	}
	return total
}

func awakeStretches(events []stateEvent) []stretch {
	if len(events) == 0 {
		return []stretch{{open: true}}
	}
	var stretches []stretch
	current := stretch{open: true} // awake before the first record, from an unknown moment
	if events[0].state != stateAsleep {
		current.start, current.known = events[0].at, true
	}
	awake := true
	for _, e := range events {
		switch {
		case e.state == stateAsleep && awake:
			current.end, current.open, awake = e.at, false, false
			stretches = append(stretches, current)
		case e.state != stateAsleep && !awake:
			current, awake = stretch{start: e.at, known: true, open: true}, true
		}
	}
	if awake {
		stretches = append(stretches, current)
	}
	return stretches
}

func roundUp(d, unit time.Duration) time.Duration {
	return (d + unit - 1) / unit * unit
}

func overlap(start, end, from, to time.Time) time.Duration {
	if start.Before(from) {
		start = from
	}
	if end.After(to) {
		end = to
	}
	if !end.After(start) {
		return 0
	}
	return end.Sub(start)
}

// scaleCompute bills CPU and memory for the awake share of the slot, rounded up
// so the share is never under-billed; the disk is billed in full.
func scaleCompute(size planbudget.Size, awake time.Duration) planbudget.Size {
	if awake >= meterSlot {
		return size
	}
	size.CPUMilli = scaleUp(size.CPUMilli, awake)
	size.MemoryBytes = scaleUp(size.MemoryBytes, awake)
	return size
}

func scaleUp(value int64, awake time.Duration) int64 {
	slot := int64(meterSlot / time.Second)
	return (value*int64(awake/time.Second) + slot - 1) / slot
}

// billAwakeMinutes bills each database that has recorded state changes for the
// minutes it was awake in the slot. Any other database, and any app, is left as
// it is: an always-on database has no record.
func billAwakeMinutes(services []planbudget.ServiceUse, events map[string][]stateEvent, from, to time.Time) []planbudget.ServiceUse {
	for i, service := range services {
		recorded, serverless := events[service.ProjectID]
		if service.Kind == planbudget.KindDatabase && serverless {
			services[i].Size = scaleCompute(service.Size, awakeShare(recorded, from, to))
		}
	}
	return services
}

// stateEvents reads the state changes that touch [from-1min, to): those whose
// state still held at the start of that window, and those after it. The extra
// minute lets a stretch that ended just before the slot round up into it.
func stateEvents(ctx context.Context, q planbudget.Querier, orgID string, from, to time.Time) (map[string][]stateEvent, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT project_id, state, at FROM (
			SELECT l.project_id, l.state, l.at, l.id,
			       lead(l.at) OVER (PARTITION BY l.project_id ORDER BY l.at, l.id) AS next_at
			FROM serverless_state_log l JOIN database_instances d ON d.project_id = l.project_id
			WHERE d.org_id = $1) e
		WHERE e.at < $3 AND COALESCE(e.next_at, 'infinity') > $2
		ORDER BY project_id, at, id`, orgID, from.Add(-stretchRound), to)
	if err != nil {
		return nil, fmt.Errorf("read the serverless state changes: %w", err)
	}
	defer rows.Close()
	events := map[string][]stateEvent{}
	for rows.Next() {
		var projectID string
		var e stateEvent
		if err := rows.Scan(&projectID, &e.state, &e.at); err != nil {
			return nil, fmt.Errorf("scan a serverless state change: %w", err)
		}
		events[projectID] = append(events[projectID], e)
	}
	return events, rows.Err()
}

func currentSlot(ctx context.Context, q planbudget.Querier) (time.Time, error) {
	var from time.Time
	err := q.QueryRowContext(ctx, `SELECT date_bin('5 minutes', now(), TIMESTAMPTZ '2000-01-01')`).Scan(&from)
	return from, err
}

// applyAsleep bills a serverless database's compute by the minutes it was awake
// in the sample's slot. A state that cannot be read bills the whole slot at full
// size: an error never under-bills. The read runs under a savepoint, so a failed
// read cannot abort the sample's transaction.
func applyAsleep(ctx context.Context, q planbudget.Querier, orgID string, services []planbudget.ServiceUse) []planbudget.ServiceUse {
	if _, err := q.ExecContext(ctx, `SAVEPOINT serverless_state`); err != nil {
		log.Printf("WARN: credit meter: %v; every database of %s is counted in full", err, orgID)
		return services
	}
	from, err := currentSlot(ctx, q)
	var events map[string][]stateEvent
	if err == nil {
		events, err = stateEvents(ctx, q, orgID, from, from.Add(meterSlot))
	}
	if err != nil {
		log.Printf("WARN: credit meter: %v; every database of %s is counted in full", err, orgID)
		if _, rollbackErr := q.ExecContext(ctx, `ROLLBACK TO SAVEPOINT serverless_state`); rollbackErr != nil {
			log.Printf("WARN: credit meter: roll back the state read for %s: %v", orgID, rollbackErr)
		}
		return services
	}
	if _, err := q.ExecContext(ctx, `RELEASE SAVEPOINT serverless_state`); err != nil {
		log.Printf("WARN: credit meter: release the state read for %s: %v", orgID, err)
	}
	return billAwakeMinutes(services, events, from, from.Add(meterSlot))
}
